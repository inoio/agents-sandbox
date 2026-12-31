package resourceproposal

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/autogrow"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/pressure"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// permanentRaiseKey is the project key the make-permanent tests offer for.
func permanentRaiseKey() state.Key {
	return state.Key{Slug: "permanentraisetest", Agent: "opencode"}
}

// TestOfferEnableAutogrowNamesTheCeilingSource pins the explanation of where
// the ceiling comes from: a derived ceiling, a pinned explicit one, and one
// already at the VM's boot maximum.
func TestOfferEnableAutogrowNamesTheCeilingSource(t *testing.T) {
	tests := []struct {
		name         string
		appliedMiB   uint32
		bootMaxMiB   uint32
		explicitMax  string
		wantInPrompt string
	}{
		{
			name: "derived", appliedMiB: 4096, bootMaxMiB: 16384,
			wantInPrompt: "up to 6G (50% above the applied 4G, capped at the VM's boot maximum 16G)",
		},
		{
			name: "explicit", appliedMiB: 4096, bootMaxMiB: 16384, explicitMax: "8G",
			wantInPrompt: "up to 8G (your configured memory-autogrow.max)",
		},
		{
			name: "explicit at the boot maximum", appliedMiB: 4096, bootMaxMiB: 16384, explicitMax: "16G",
			wantInPrompt: "up to 16G (the VM's boot maximum 16G)",
		},
		{
			name: "already at the boot maximum", appliedMiB: 16384, bootMaxMiB: 16384,
			wantInPrompt: "already at the VM's boot maximum 16G, so auto-grow could not raise it further",
		},
		{
			name: "explicit maximum below the memory limit", appliedMiB: 8192, bootMaxMiB: 16384, explicitMax: "4G",
			wantInPrompt: "The configured memory-autogrow.max is 4G, at or below the 8G memory limit",
		},
		{
			name: "explicit maximum equal to the memory limit", appliedMiB: 8192, bootMaxMiB: 16384, explicitMax: "8G",
			wantInPrompt: "The configured memory-autogrow.max is 8G, at or below the 8G memory limit",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED")
			ui := &termiotest.Mock{IsInteractiveResult: true}
			opts := options.RunOptions{MemoryAutogrowMax: tc.explicitMax}

			OfferEnableAutogrow(permanentRaiseKey(), opts, configpaths.Get(), tc.appliedMiB, tc.bootMaxMiB, ui)

			if len(ui.ConfirmCalls) != 1 || !strings.Contains(ui.ConfirmCalls[0], tc.wantInPrompt) {
				t.Errorf("confirm calls %q, want one containing %q", ui.ConfirmCalls, tc.wantInPrompt)
			}
		})
	}
}

// TestCeilingExplanation pins the origin text the enable prompt appends: a
// derived ceiling names the applied memory and the boot cap, an explicit one
// names the key, and any ceiling that cannot exceed the boot maximum names it.
func TestCeilingExplanation(t *testing.T) {
	tests := []struct {
		name       string
		appliedMiB uint32
		bootMaxMiB uint32
		source     autogrow.CeilingSource
		want       string
	}{
		{
			name: "derived under the boot maximum", appliedMiB: 4096, bootMaxMiB: 16384,
			source: autogrow.CeilingDerived,
			want:   "50% above the applied 4G, capped at the VM's boot maximum 16G",
		},
		{
			name: "derived with no known boot maximum", appliedMiB: 4096,
			source: autogrow.CeilingDerived,
			want:   "50% above the applied 4G",
		},
		{
			name: "derived capped at a one-MiB boot maximum", appliedMiB: 4096, bootMaxMiB: 1,
			source: autogrow.CeilingDerived,
			want:   "50% above the applied 4G, capped at the VM's boot maximum 1M",
		},
		{
			name: "explicit", appliedMiB: 4096, bootMaxMiB: 16384,
			source: autogrow.CeilingExplicit,
			want:   "your configured memory-autogrow.max",
		},
		{
			name: "at the boot maximum", appliedMiB: 4096, bootMaxMiB: 16384,
			source: autogrow.CeilingBootMax,
			want:   "the VM's boot maximum 16G",
		},
		{
			name: "unknown origin", appliedMiB: 4096, bootMaxMiB: 16384,
			source: autogrow.CeilingSource("unknown"),
			want:   "the VM's boot maximum 16G",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ceilingExplanation(tc.appliedMiB, tc.bootMaxMiB, tc.source); got != tc.want {
				t.Errorf("ceilingExplanation(%d, %d, %q) = %q; want %q",
					tc.appliedMiB, tc.bootMaxMiB, tc.source, got, tc.want)
			}
		})
	}
}

// TestOfferEnableAutogrowNonInteractive pins that a non-interactive run never
// prompts or writes.
func TestOfferEnableAutogrowNonInteractive(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED")
	ui := &termiotest.Mock{IsInteractiveResult: false}

	if OfferEnableAutogrow(permanentRaiseKey(), options.RunOptions{}, configpaths.Get(), 4096, 16384, ui) {
		t.Error("OfferEnableAutogrow = true non-interactively, want false")
	}
	if len(ui.ConfirmCalls) != 0 {
		t.Errorf("Confirm called %d times, want none non-interactively", len(ui.ConfirmCalls))
	}
	if !verboseContains(ui, "memory auto-grow is off; a later interactive run can offer to enable it") {
		t.Errorf("verbose calls %q do not report the deferred enable offer", ui.VerboseCalls)
	}
	if _, ok := viperconfig.SettingValue(
		configpaths.Get(), permanentRaiseKey().Slug, autogrowEnabledKey,
	); ok {
		t.Error("memory-autogrow.enabled written non-interactively")
	}
}

// TestOfferEnableAutogrowDeclineWritesNothing pins that declining the enable
// offer writes nothing while still dropping stale type-ahead before the prompt.
func TestOfferEnableAutogrowDeclineWritesNothing(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED")
	ui := &discardBeforeConfirmUI{
		t:    t,
		Mock: &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: false},
	}

	if OfferEnableAutogrow(permanentRaiseKey(), options.RunOptions{}, configpaths.Get(), 4096, 16384, ui) {
		t.Error("OfferEnableAutogrow = true after a decline, want false")
	}
	if len(ui.ConfirmCalls) != 1 {
		t.Errorf("Confirm called %d times, want the one declined offer", len(ui.ConfirmCalls))
	}
	if _, ok := viperconfig.SettingValue(
		configpaths.Get(), permanentRaiseKey().Slug, autogrowEnabledKey,
	); ok {
		t.Error("memory-autogrow.enabled written after a decline")
	}
}

// TestOfferEnableAutogrowNoKnownCeilingDoesNotPrompt pins the zero-ceiling
// guard: without an applied memory or explicit maximum there is no ceiling to
// promise, so the offer explains and writes nothing.
func TestOfferEnableAutogrowNoKnownCeilingDoesNotPrompt(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED")
	ui := &termiotest.Mock{IsInteractiveResult: true}

	if OfferEnableAutogrow(permanentRaiseKey(), options.RunOptions{}, configpaths.Get(), 0, 0, ui) {
		t.Error("OfferEnableAutogrow = true without a known ceiling, want false")
	}
	if len(ui.ConfirmCalls) != 0 {
		t.Errorf("Confirm called %d times, want none without a known ceiling", len(ui.ConfirmCalls))
	}
	if !verboseContains(ui, "no known ceiling") {
		t.Errorf("verbose calls %q do not explain the missing ceiling", ui.VerboseCalls)
	}
	if _, ok := viperconfig.SettingValue(
		configpaths.Get(), permanentRaiseKey().Slug, autogrowEnabledKey,
	); ok {
		t.Error("memory-autogrow.enabled written without a known ceiling")
	}
}

// TestOfferEnableAutogrowExplainsAnEnvShadow pins the shadowing rule: an
// environment source is explained instead of prompting and writing config that
// could not take effect.
func TestOfferEnableAutogrowExplainsAnEnvShadow(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED", "true")
	ui := &termiotest.Mock{IsInteractiveResult: true}

	if OfferEnableAutogrow(permanentRaiseKey(), options.RunOptions{}, configpaths.Get(), 4096, 16384, ui) {
		t.Error("OfferEnableAutogrow = true under an env shadow, want false")
	}
	if len(ui.ConfirmCalls) != 0 {
		t.Errorf("Confirm called %d times, want none under the env shadow", len(ui.ConfirmCalls))
	}
	if !warnContains(ui, "AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED") {
		t.Errorf("warnings %q do not name the shadowing environment variable", ui.WarnCalls)
	}
	if _, ok := viperconfig.SettingValue(
		configpaths.Get(), permanentRaiseKey().Slug, autogrowEnabledKey,
	); ok {
		t.Error("memory-autogrow.enabled written despite the env shadow")
	}
}

// memoryHit is the OOM signal the ceiling tests offer for.
func memoryHit() pressure.Signal {
	return pressure.Signal{
		Kind:     pressure.KindMemory,
		Evidence: pressure.EvidenceOOMLog,
		Victim:   "opencode",
	}
}

// TestPresentMemoryRaiseAtExplicitCeilingRaisesTheCeiling pins the explicit
// ceiling case: the live limit sits at a configured memory-autogrow.max below
// the boot maximum, so the offer must raise that key; raising memory instead
// would only lift a derived ceiling the config does not use.
func TestPresentMemoryRaiseAtExplicitCeilingRaisesTheCeiling(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX")
	k := permanentRaiseKey()
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "raise", nil },
		InputFn:             func(_ string, defaultValue string) (string, error) { return defaultValue, nil },
	}

	outcome := presentMemoryRaise(
		MemoryRaiseRequest{
			Key: k,
			Limits: MemoryLimits{
				CurrentMiB:         5120,
				BootMaxMiB:         8192,
				AutogrowBootMaxMiB: 8192,
				AutogrowEnabled:    true,
				AutogrowMaxMiB:     5120,
			},
			Options: options.RunOptions{MemoryAutogrowMax: "5120M"},
			Paths:   configpaths.Get(),
			UI:      ui,
		},
		memoryHit(),
		time.Now(),
	)

	if !outcome.RaisePersisted {
		t.Error("RaisePersisted = false, want true for a persisted ceiling raise")
	}
	if outcome.EnableAccepted {
		t.Error("EnableAccepted = true, want no enable offer after a ceiling raise")
	}
	if !infoContains(ui, "Set the auto-grow ceiling to 7G in the config in ") {
		t.Errorf("info calls %q do not confirm the raised 7G ceiling and its config dir", ui.InfoCalls)
	}
	raw, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, "memory-autogrow.max")
	if !ok {
		t.Fatalf("memory-autogrow.max not written; outcome = %+v", outcome)
	}
	writtenMiB, parsed := configSizeMiB(raw)
	if !parsed || writtenMiB <= 5120 || writtenMiB > 8192 {
		t.Errorf(
			"memory-autogrow.max = %v (%d MiB, parsed %v), want a size above 5120 and at most 8192",
			raw, writtenMiB, parsed,
		)
	}
	if outcome.PersistedMemorySetting != "" {
		t.Errorf(
			"PersistedMemorySetting = %q, want no memory setting for a ceiling raise",
			outcome.PersistedMemorySetting,
		)
	}
	if !outcome.CeilingAnswered {
		t.Error("CeilingAnswered = false, want the accepted ceiling raise to answer the hit")
	}
	if memory, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, memoryKey); ok {
		t.Errorf("memory = %v written at an explicit ceiling; want only memory-autogrow.max", memory)
	}
}

// TestOfferEnableAutogrowReplacesALiteralDottedKey pins the accepted enable
// against a config that spells the key with a literal dot: the owner lookup sees
// it, and the writer replaces that entry rather than adding a nested mapping the
// literal key would shadow.
func TestOfferEnableAutogrowReplacesALiteralDottedKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED")
	k := permanentRaiseKey()
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, dir, "config.yaml", "memory-autogrow.enabled: false\n")
	ui := &discardBeforeConfirmUI{
		t:    t,
		Mock: &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true},
	}

	if enabled := OfferEnableAutogrow(k, options.RunOptions{}, configpaths.Get(), 4096, 8192, ui); !enabled {
		t.Fatal("OfferEnableAutogrow = false, want the accepted enable")
	}
	if !infoContains(ui.Mock, "Enabled automatic memory growth, up to 6G, in the config in ") {
		t.Errorf("info calls %q do not confirm the enabled 6G ceiling and its config dir", ui.InfoCalls)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if !strings.Contains(string(raw), "memory-autogrow.enabled: true") {
		t.Errorf("literal dotted key not replaced:\n%s", raw)
	}
	if strings.Contains(string(raw), "memory-autogrow:") {
		t.Errorf("added a nested mapping beside the literal key:\n%s", raw)
	}
	if value, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, autogrowEnabledKey); !ok || value != true {
		t.Errorf("%s = %v, %v; want true", autogrowEnabledKey, value, ok)
	}
}

// TestOfferEnableAutogrowOverridesGroupLiteralDottedKey pins that accepting the
// enable offer on a group-owned literal dotted key persists an override the
// resolver actually reads, leaving the group file untouched.
func TestOfferEnableAutogrowOverridesGroupLiteralDottedKey(t *testing.T) {
	groupConfigDir := withGroupConfigOwner(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED")
	cp := configpaths.Get()
	const groupConfig = "memory-autogrow.enabled: false\n"
	testutil.WriteFile(t, groupConfigDir, "config.yaml", groupConfig)
	k := permanentRaiseKey()
	ui := &discardBeforeConfirmUI{
		t:    t,
		Mock: &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true},
	}

	if enabled := OfferEnableAutogrow(k, options.RunOptions{}, cp, 4096, 8192, ui); !enabled {
		t.Fatal("OfferEnableAutogrow = false, want the accepted enable")
	}
	value, ok := viperconfig.SettingValue(cp, k.Slug, autogrowEnabledKey)
	if !ok || value != true {
		t.Errorf("%s = %v, %v; want true", autogrowEnabledKey, value, ok)
	}
	got, err := os.ReadFile(filepath.Join(groupConfigDir, "config.yaml"))
	if err != nil {
		t.Fatalf("read group config: %v", err)
	}
	if string(got) != groupConfig {
		t.Errorf("group config.yaml = %q; want it unchanged %q", got, groupConfig)
	}
}

// TestPresentMemoryRaiseAtExplicitCeilingBelowLiveMemory pins the OOM repair at
// an explicit ceiling below the live memory: the offer must raise the ceiling
// above the live limit, not merely above the useless old ceiling, and reject an
// answer the live limit would still exceed.
func TestPresentMemoryRaiseAtExplicitCeilingBelowLiveMemory(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX")
	k := permanentRaiseKey()
	var prompts []string
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "raise", nil },
		InputFn: func(prompt, defaultValue string) (string, error) {
			prompts = append(prompts, prompt)
			if len(prompts) == 1 {
				return "5120M", nil
			}
			return defaultValue, nil
		},
	}

	outcome := presentMemoryRaise(
		MemoryRaiseRequest{
			Key: k,
			Limits: MemoryLimits{
				CurrentMiB:         8192,
				BootMaxMiB:         16384,
				AutogrowBootMaxMiB: 16384,
				AutogrowEnabled:    true,
				AutogrowMaxMiB:     4096,
			},
			Options: options.RunOptions{MemoryAutogrowMax: "4G"},
			Paths:   configpaths.Get(),
			UI:      ui,
		},
		memoryHit(),
		time.Now(),
	)

	if len(prompts) < 2 {
		t.Fatalf("input prompts = %q, want the below-live answer rejected and the offer re-prompted", prompts)
	}
	if !strings.Contains(prompts[1], "above the current 8G") {
		t.Errorf("re-prompt %q does not reject an answer at or below the live 8G limit", prompts[1])
	}
	if outcome.PersistedMemorySetting != "" || !outcome.RaisePersisted {
		t.Errorf(
			"presentMemoryRaise = %+v, want only a ceiling raise",
			outcome,
		)
	}
	if outcome.PersistedCeilingSetting != "10240M" {
		t.Errorf(
			"ceiling setting = %q, want 10240M above the live 8G limit",
			outcome.PersistedCeilingSetting,
		)
	}
	if raw, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, autogrowMaxKey); !ok || raw != "10240M" {
		t.Errorf("memory-autogrow.max = %v (found %v), want 10240M", raw, ok)
	}
	if memory, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, memoryKey); ok {
		t.Errorf("memory = %v written for an explicit-ceiling repair; want only memory-autogrow.max", memory)
	}
}

// TestPresentMemoryRaiseAtExplicitCeilingBoundToBootMax pins the unmovable
// explicit ceiling: when the live limit already reaches the boot maximum, no
// ceiling raise above it exists, so the offer explains which key cannot help
// instead of prompting or writing a value that leaves auto-grow blocked.
func TestPresentMemoryRaiseAtExplicitCeilingBoundToBootMax(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX")
	k := permanentRaiseKey()
	hitAt := time.Now()
	seedCeilingHit(t, k, hitAt)
	var prompted bool
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			prompted = true
			return "raise", nil
		},
		InputFn: func(string, string) (string, error) {
			prompted = true
			return "10G", nil
		},
	}

	outcome := presentMemoryRaise(
		MemoryRaiseRequest{
			Key: k,
			Limits: MemoryLimits{
				CurrentMiB:         8192,
				BootMaxMiB:         8192,
				AutogrowBootMaxMiB: 8192,
				AutogrowEnabled:    true,
				AutogrowMaxMiB:     4096,
			},
			Options: options.RunOptions{MemoryAutogrowMax: "4G"},
			Paths:   configpaths.Get(),
			UI:      ui,
		},
		memoryHit(),
		hitAt,
	)

	if prompted {
		t.Error("prompted for a ceiling raise the boot maximum cannot make useful")
	}
	if outcome.PersistedMemorySetting != "" || outcome.RaisePersisted ||
		outcome.PersistedCeilingSetting != "" {
		t.Errorf(
			"presentMemoryRaise = %+v, want no write",
			outcome,
		)
	}
	if !warnContains(ui, "memory-autogrow.max") || !warnContains(ui, "boot maximum 8G") {
		t.Errorf("warnings %q do not name the key and the boot maximum that block the raise", ui.WarnCalls)
	}
	if marker := readDetectMarker(t, k); marker == nil || marker.OfferedAt.IsZero() {
		t.Errorf("marker = %+v, want the explained hit answered", marker)
	}
	if _, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, autogrowMaxKey); ok {
		t.Error("memory-autogrow.max written although no raise can exceed the live limit")
	}
}

// TestOfferCeilingRaiseSkipsWhenConfigAlreadyHigher pins the pre-prompt
// anti-downgrade guard: a ceiling another client already raised in the config is
// not offered again and never overwritten with a lower value.
func TestOfferCeilingRaiseSkipsWhenConfigAlreadyHigher(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX")
	k := permanentRaiseKey()
	if err := viperconfig.WriteSetting(
		configpaths.Get().UserSlugConfigDir(k.Slug), autogrowMaxKey, "8192M",
	); err != nil {
		t.Fatalf("seed ceiling: %v", err)
	}
	var prompted bool
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			prompted = true
			return "raise", nil
		},
	}

	persisted, wrote, answered := offerCeilingRaise(
		k, 5120, 8192, 5120, options.RunOptions{}, configpaths.Get(), ui,
	)
	if persisted != "8192M" {
		t.Errorf("offerCeilingRaise = %q, want the configured higher ceiling for this run", persisted)
	}
	if wrote {
		t.Error("offerCeilingRaise reported a write although the config already held the higher ceiling")
	}
	if !answered {
		t.Error("offerCeilingRaise answered = false, want the already-raised ceiling to answer the hit")
	}

	if prompted {
		t.Error("prompted when the config already holds a higher ceiling")
	}
	if !verboseContains(ui, "The config already holds an auto-grow ceiling of 8G; not offering a raise.") {
		t.Errorf("verbose calls %q do not explain the already-configured ceiling", ui.VerboseCalls)
	}
	if ceiling, _ := viperconfig.SettingValue(
		configpaths.Get(), k.Slug, autogrowMaxKey,
	); ceiling != "8192M" {
		t.Errorf("memory-autogrow.max = %v, want the untouched 8192M", ceiling)
	}
}

// TestOfferCeilingRaisePrefersTheEnvShadowOverAHigherConfigFile pins the
// resolution order: an environment ceiling overrides the config file, so a
// higher file value must not become this run's effective ceiling.
func TestOfferCeilingRaisePrefersTheEnvShadowOverAHigherConfigFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX", "4096M")
	k := permanentRaiseKey()
	if err := viperconfig.WriteSetting(
		configpaths.Get().UserSlugConfigDir(k.Slug), autogrowMaxKey, "8192M",
	); err != nil {
		t.Fatalf("seed ceiling: %v", err)
	}
	var prompted bool
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			prompted = true
			return "raise", nil
		},
	}

	persisted, wrote, answered := offerCeilingRaise(
		k, 4096, 8192, 4096,
		options.RunOptions{MemoryAutogrowMax: "4096M"}, configpaths.Get(), ui,
	)
	if persisted != "" || wrote {
		t.Errorf("offerCeilingRaise = %q (wrote %v), want no write under the env shadow", persisted, wrote)
	}
	if !answered {
		t.Error("offerCeilingRaise answered = false, want the explained shadow to answer the hit")
	}
	if prompted {
		t.Error("prompted although the environment supplies the ceiling")
	}
	if !warnContains(ui, "AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX") {
		t.Errorf("warnings %q do not name the shadowing environment variable", ui.WarnCalls)
	}
	if ceiling, _ := viperconfig.SettingValue(
		configpaths.Get(), k.Slug, autogrowMaxKey,
	); ceiling != "8192M" {
		t.Errorf("memory-autogrow.max = %v, want the untouched 8192M", ceiling)
	}
}

// TestOfferCeilingRaiseSkipsWhenConfigRaisedDuringThePrompt pins the post-answer
// anti-downgrade re-check: another client raising the ceiling while the prompt is
// open must not be lowered by the answer this run collected.
func TestOfferCeilingRaiseSkipsWhenConfigRaisedDuringThePrompt(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX")
	k := permanentRaiseKey()
	dir := configpaths.Get().UserSlugConfigDir(k.Slug)
	if err := viperconfig.WriteSetting(dir, autogrowMaxKey, "5120M"); err != nil {
		t.Fatalf("seed ceiling: %v", err)
	}
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "raise", nil },
		InputFn: func(_ string, defaultValue string) (string, error) {
			if err := viperconfig.WriteSetting(dir, autogrowMaxKey, "8192M"); err != nil {
				t.Fatalf("raise the ceiling mid-prompt: %v", err)
			}
			return defaultValue, nil
		},
	}

	persisted, wrote, answered := offerCeilingRaise(
		k, 5120, 8192, 5120, options.RunOptions{}, configpaths.Get(), ui,
	)
	if persisted != "8192M" {
		t.Errorf("offerCeilingRaise = %q, want the concurrent effective ceiling 8192M for this run", persisted)
	}
	if wrote {
		t.Error("offerCeilingRaise reported a write although the concurrent higher ceiling won")
	}
	if !answered {
		t.Error("offerCeilingRaise answered = false, want the answered prompt to advance the hit")
	}
	if ceiling, _ := viperconfig.SettingValue(
		configpaths.Get(), k.Slug, autogrowMaxKey,
	); ceiling != "8192M" {
		t.Errorf("memory-autogrow.max = %v, want the concurrent 8192M preserved", ceiling)
	}
}

// TestPresentMemoryRaiseAtBootMaxExplains pins the unmovable case: the live limit
// is both the auto-grow ceiling and the offer cap, so even a recreate raise
// cannot exceed it and the offer explains that instead of prompting.
func TestPresentMemoryRaiseAtBootMaxExplains(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX")
	k := permanentRaiseKey()
	hitAt := time.Now()
	seedCeilingHit(t, k, hitAt)
	var selected bool
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			selected = true
			return "raise", nil
		},
	}

	outcome := presentMemoryRaise(
		MemoryRaiseRequest{
			Key: k,
			Limits: MemoryLimits{
				CurrentMiB:         8192,
				BootMaxMiB:         8192,
				AutogrowBootMaxMiB: 8192,
				AutogrowEnabled:    true,
				AutogrowMaxMiB:     8192,
			},
			Options: options.RunOptions{MemoryAutogrowMax: "8192M"},
			Paths:   configpaths.Get(),
			UI:      ui,
		},
		memoryHit(),
		hitAt,
	)

	if outcome.PersistedMemorySetting != "" || outcome.RaisePersisted ||
		outcome.EnableAccepted || outcome.PersistedCeilingSetting != "" {
		t.Errorf(
			"presentMemoryRaise = %+v, want no write at the boot maximum",
			outcome,
		)
	}
	if marker := readDetectMarker(t, k); marker == nil || marker.OfferedAt.IsZero() {
		t.Errorf("marker = %+v, want the explained hit answered", marker)
	}
	if selected {
		t.Error("prompted for a ceiling no config write could raise")
	}
	if !warnContains(ui, "no config change") {
		t.Errorf("warnings %q do not explain that no config change can raise the limit", ui.WarnCalls)
	}
	if warnContains(ui, "already the host maximum") {
		t.Errorf("warnings %q fell through to the memory offer at the boot maximum", ui.WarnCalls)
	}
	if memory, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, memoryKey); ok {
		t.Errorf("memory = %v written at the boot-maximum ceiling", memory)
	}
	if ceiling, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, "memory-autogrow.max"); ok {
		t.Errorf("memory-autogrow.max = %v written at the boot-maximum ceiling", ceiling)
	}
}

// TestPresentMemoryRaiseSeparatesTheLiveMaximumFromTheOfferCap pins the two
// maxima: the auto-grow ceiling and its origin clamp at the live VM's maximum,
// because no live resize can exceed it, while a raise suggestion and its bound
// use the higher offer cap the host's current RAM would honour on a recreate.
func TestPresentMemoryRaiseSeparatesTheLiveMaximumFromTheOfferCap(t *testing.T) {
	t.Run("live ceiling with a recreate raise available", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
		testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX")
		k := permanentRaiseKey()
		var inputDefault string
		ui := &termiotest.Mock{
			IsInteractiveResult: true,
			SelectFn:            func(string, []termio.Choice, string) (string, error) { return "raise", nil },
			InputFn: func(_ string, defaultValue string) (string, error) {
				inputDefault = defaultValue
				return defaultValue, nil
			},
		}

		outcome := presentMemoryRaise(
			MemoryRaiseRequest{
				Key: k,
				Limits: MemoryLimits{
					CurrentMiB: 8192, FallbackCurrentMiB: 8192,
					BootMaxMiB: 16384, AutogrowBootMaxMiB: 8192,
					AutogrowEnabled: true, AutogrowMaxMiB: 8192,
				},
				Options: options.RunOptions{MemoryAutogrowMax: "8192M"},
				Paths:   configpaths.Get(),
				UI:      ui,
			},
			memoryHit(),
			time.Now(),
		)

		if inputDefault != "10G" {
			t.Errorf(
				"Input default = %q, want the 10G recreate raise above the 8G live maximum",
				inputDefault,
			)
		}
		if outcome.PersistedMemorySetting != "10240M" || !outcome.RaisePersisted {
			t.Errorf(
				"presentMemoryRaise = %+v, want the accepted 10G memory raise",
				outcome,
			)
		}
		if warnContains(ui, "no config change") {
			t.Errorf("warnings %q claim no config change can raise the limit", ui.WarnCalls)
		}
	})

	t.Run("raise suggestion uses the offer cap", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
		testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED")
		k := permanentRaiseKey()
		var inputDefault string
		ui := &termiotest.Mock{
			IsInteractiveResult: true,
			SelectFn:            func(string, []termio.Choice, string) (string, error) { return "raise", nil },
			InputFn: func(_ string, defaultValue string) (string, error) {
				inputDefault = defaultValue
				return defaultValue, nil
			},
		}

		outcome := presentMemoryRaise(
			MemoryRaiseRequest{
				Key: k,
				Limits: MemoryLimits{
					CurrentMiB: 8192, FallbackCurrentMiB: 8192,
					BootMaxMiB: 16384, AutogrowBootMaxMiB: 8192,
				},
				Options: options.RunOptions{Memory: "8G"},
				Paths:   configpaths.Get(),
				UI:      ui,
			},
			memoryHit(),
			time.Now(),
		)

		if inputDefault != "10G" {
			t.Errorf("Input default = %q, want 10G clamped at the 16G offer cap, not the 8G live maximum", inputDefault)
		}
		if outcome.PersistedMemorySetting != "10240M" {
			t.Errorf(
				"PersistedMemorySetting = %q, want the accepted 10G raise",
				outcome.PersistedMemorySetting,
			)
		}
	})
}

// TestPresentMemoryRaiseBelowTheOfferCapStillSuggestsARaise pins the boot-max
// ceiling branch: an auto-grow ceiling clamped to the live maximum (8G) on a
// larger host (16G) must still suggest the recreate raise, because raising the
// config and recreating boots the VM with the host's current maximum. It must not
// claim that no config change can raise the limit.
func TestPresentMemoryRaiseBelowTheOfferCapStillSuggestsARaise(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX")
	k := permanentRaiseKey()
	var inputDefault string
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "raise", nil },
		InputFn: func(_ string, defaultValue string) (string, error) {
			inputDefault = defaultValue
			return defaultValue, nil
		},
	}

	outcome := presentMemoryRaise(
		MemoryRaiseRequest{
			Key: k,
			Limits: MemoryLimits{
				CurrentMiB:         8192,
				BootMaxMiB:         16384,
				AutogrowBootMaxMiB: 8192,
				AutogrowEnabled:    true,
			},
			Options: options.RunOptions{Memory: "8G"},
			Paths:   configpaths.Get(),
			UI:      ui,
		},
		memoryHit(),
		time.Now(),
	)

	if inputDefault != "10G" {
		t.Errorf("Input default = %q, want the 10G recreate raise above the 8G live maximum", inputDefault)
	}
	if outcome.PersistedMemorySetting != "10240M" || !outcome.RaisePersisted {
		t.Errorf("presentMemoryRaise = %+v, want the accepted 10G raise", outcome)
	}
	if warnContains(ui, "no config change") {
		t.Errorf("warnings %q claim no config change can raise the limit", ui.WarnCalls)
	}
}

// TestPresentMemoryRaiseAtDerivedCeilingRaisesMemory pins the derived case: the
// live limit has grown to a derived ceiling, which a memory raise lifts, so the
// normal memory offer runs and no ceiling key is written.
func TestPresentMemoryRaiseAtDerivedCeilingRaisesMemory(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX")
	k := permanentRaiseKey()
	var inputDefault string
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "raise", nil },
		InputFn: func(_ string, defaultValue string) (string, error) {
			inputDefault = defaultValue
			return defaultValue, nil
		},
	}

	outcome := presentMemoryRaise(
		MemoryRaiseRequest{
			Key: k,
			Limits: MemoryLimits{
				CurrentMiB: 6144, FallbackCurrentMiB: 4096, BootMaxMiB: 16384,
				AutogrowBootMaxMiB: 16384, AutogrowEnabled: true,
			},
			Options: options.RunOptions{Memory: "4G"},
			Paths:   configpaths.Get(),
			UI:      ui,
		},
		memoryHit(),
		time.Now(),
	)

	if inputDefault != "8G" {
		t.Errorf("Input default = %q, want the normal 8G memory raise", inputDefault)
	}
	if outcome.PersistedMemorySetting != "8192M" || !outcome.RaisePersisted {
		t.Errorf("presentMemoryRaise = %+v, want the persisted memory raise", outcome)
	}
	if ceiling, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, "memory-autogrow.max"); ok {
		t.Errorf("memory-autogrow.max = %v written for a derived ceiling", ceiling)
	}
}

// TestPresentMemoryRaiseAtAnExplicitCeilingAboveTheLiveLimitRaisesMemory pins
// that a ceiling the live limit has not reached yet leaves the normal memory
// raise in charge, rather than offering a ceiling raise that cannot help.
func TestPresentMemoryRaiseAtAnExplicitCeilingAboveTheLiveLimitRaisesMemory(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX")
	k := permanentRaiseKey()
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "raise", nil },
		InputFn:             func(_ string, defaultValue string) (string, error) { return defaultValue, nil },
	}

	outcome := presentMemoryRaise(
		MemoryRaiseRequest{
			Key: k,
			Limits: MemoryLimits{
				CurrentMiB:         4096,
				BootMaxMiB:         16384,
				AutogrowBootMaxMiB: 16384,
				AutogrowEnabled:    true,
				AutogrowMaxMiB:     8192,
			},
			Options: options.RunOptions{Memory: "4G", MemoryAutogrowMax: "8192M"},
			Paths:   configpaths.Get(),
			UI:      ui,
		},
		memoryHit(),
		time.Now(),
	)

	if outcome.PersistedMemorySetting != "5120M" || !outcome.RaisePersisted {
		t.Errorf("presentMemoryRaise = %+v, want the 5120M memory raise", outcome)
	}
	if outcome.EnableAccepted || outcome.PersistedCeilingSetting != "" {
		t.Errorf(
			"EnableAccepted = %v, PersistedCeilingSetting = %q, want no ceiling offer below the configured ceiling",
			outcome.EnableAccepted, outcome.PersistedCeilingSetting,
		)
	}
	if _, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, autogrowMaxKey); ok {
		t.Error("memory-autogrow.max written although the live limit is below the configured ceiling")
	}
}

// TestPresentMemoryRaiseAtAOneMiBBootMaximumExplains pins the smallest known
// ceiling: a one-MiB boot maximum is still a ceiling the hit cannot exceed, so
// the offer explains instead of falling through to a memory raise.
func TestPresentMemoryRaiseAtAOneMiBBootMaximumExplains(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX")
	k := permanentRaiseKey()
	var selected bool
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			selected = true
			return "raise", nil
		},
	}

	outcome := presentMemoryRaise(
		MemoryRaiseRequest{
			Key: k,
			Limits: MemoryLimits{
				CurrentMiB:         1,
				BootMaxMiB:         1,
				AutogrowBootMaxMiB: 1,
				AutogrowEnabled:    true,
			},
			Options: options.RunOptions{},
			Paths:   configpaths.Get(),
			UI:      ui,
		},
		memoryHit(),
		time.Now(),
	)

	if outcome.PersistedMemorySetting != "" || outcome.RaisePersisted ||
		outcome.EnableAccepted || outcome.PersistedCeilingSetting != "" {
		t.Errorf(
			"presentMemoryRaise = %+v, want no write at the one-MiB boot maximum",
			outcome,
		)
	}
	if selected {
		t.Error("prompted for a raise above the one-MiB boot maximum")
	}
	if !warnContains(ui, "no config change") {
		t.Errorf("warnings %q do not explain that no config change can raise the one-MiB limit", ui.WarnCalls)
	}
}

// TestPresentMemoryRaiseAtExplicitCeilingNonInteractive pins that a
// non-interactive run at an explicit ceiling prompts nothing and writes nothing.
func TestPresentMemoryRaiseAtExplicitCeilingNonInteractive(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX")
	k := permanentRaiseKey()
	var prompted bool
	ui := &termiotest.Mock{
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			prompted = true
			return "raise", nil
		},
		InputFn: func(string, string) (string, error) {
			prompted = true
			return "8192M", nil
		},
	}

	outcome := presentMemoryRaise(
		MemoryRaiseRequest{
			Key: k,
			Limits: MemoryLimits{
				CurrentMiB:         5120,
				BootMaxMiB:         8192,
				AutogrowBootMaxMiB: 8192,
				AutogrowEnabled:    true,
				AutogrowMaxMiB:     5120,
			},
			Options: options.RunOptions{MemoryAutogrowMax: "5120M"},
			Paths:   configpaths.Get(),
			UI:      ui,
		},
		memoryHit(),
		time.Now(),
	)

	if outcome.PersistedMemorySetting != "" || outcome.RaisePersisted {
		t.Errorf("presentMemoryRaise = %+v, want no write", outcome)
	}
	if prompted {
		t.Error("prompted non-interactively")
	}
	if _, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, "memory-autogrow.max"); ok {
		t.Error("memory-autogrow.max written non-interactively")
	}
	if _, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, memoryKey); ok {
		t.Error("memory written non-interactively")
	}
}

// seedCeilingHit records an unanswered OOM marker matching hitAt, so a ceiling
// offer under test can be checked for advancing it.
func seedCeilingHit(t *testing.T, k state.Key, hitAt time.Time) {
	t.Helper()
	seedDetectState(t, k, state.HomeState{ResourcePressure: &state.ResourcePressureState{
		Kind: "memory", Evidence: string(pressure.EvidenceOOMLog), Victim: "opencode", OOMSeenAt: hitAt,
	}})
}

// TestPresentMemoryRaiseAtExplicitCeilingDeclineAnswersTheHit pins a declined
// ceiling raise: nothing is written, and the decline answers the hit so it is
// not offered again.
func TestPresentMemoryRaiseAtExplicitCeilingDeclineAnswersTheHit(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX")
	k := permanentRaiseKey()
	hitAt := time.Now()
	seedCeilingHit(t, k, hitAt)
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}

	outcome := presentMemoryRaise(
		MemoryRaiseRequest{
			Key: k,
			Limits: MemoryLimits{
				CurrentMiB:         5120,
				BootMaxMiB:         8192,
				AutogrowBootMaxMiB: 8192,
				AutogrowEnabled:    true,
				AutogrowMaxMiB:     5120,
			},
			Options: options.RunOptions{MemoryAutogrowMax: "5120M"},
			Paths:   configpaths.Get(),
			UI:      ui,
		},
		memoryHit(),
		hitAt,
	)

	if outcome.PersistedMemorySetting != "" || outcome.RaisePersisted {
		t.Errorf("presentMemoryRaise = %+v, want no write after a decline", outcome)
	}
	if !outcome.CeilingAnswered {
		t.Error("CeilingAnswered = false, want the declined ceiling offer to answer the hit")
	}
	if _, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, autogrowMaxKey); ok {
		t.Error("memory-autogrow.max written after a decline")
	}
	if marker := readDetectMarker(t, k); marker == nil || marker.OfferedAt.IsZero() {
		t.Errorf("marker = %+v, want the declined hit answered", marker)
	}
	if selects != 1 {
		t.Errorf("Select called %d times, want only the ceiling offer after its decline", selects)
	}
}

// TestPresentMemoryRaiseAtExplicitCeilingPromptErrorLeavesHitUnanswered pins
// that a failed ceiling prompt writes nothing and leaves the hit unanswered, so
// a later interactive run offers it again.
func TestPresentMemoryRaiseAtExplicitCeilingPromptErrorLeavesHitUnanswered(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX")
	k := permanentRaiseKey()
	hitAt := time.Now()
	seedCeilingHit(t, k, hitAt)
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "", errors.New("prompt boom") },
	}

	outcome := presentMemoryRaise(
		MemoryRaiseRequest{
			Key: k,
			Limits: MemoryLimits{
				CurrentMiB:         5120,
				BootMaxMiB:         8192,
				AutogrowBootMaxMiB: 8192,
				AutogrowEnabled:    true,
				AutogrowMaxMiB:     5120,
			},
			Options: options.RunOptions{MemoryAutogrowMax: "5120M"},
			Paths:   configpaths.Get(),
			UI:      ui,
		},
		memoryHit(),
		hitAt,
	)

	if outcome.PersistedMemorySetting != "" || outcome.RaisePersisted {
		t.Errorf("presentMemoryRaise = %+v, want no write after a prompt error", outcome)
	}
	if outcome.CeilingAnswered {
		t.Error("CeilingAnswered = true, want an unanswered ceiling prompt to fall through")
	}
	if _, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, autogrowMaxKey); ok {
		t.Error("memory-autogrow.max written after a prompt error")
	}
	if marker := readDetectMarker(t, k); marker == nil || !marker.OfferedAt.IsZero() {
		t.Errorf("marker = %+v, want the hit left unanswered", marker)
	}
	if !verboseContains(ui, "auto-grow ceiling raise prompt failed") {
		t.Errorf("verbose calls %v do not report the prompt failure", ui.VerboseCalls)
	}
}

// TestPresentMemoryRaiseBlockedCeilingLeavesHitUnansweredWhenTheMemoryPromptFails
// pins the fallback ownership: a boot-max-bound explicit ceiling falls through
// to the recreate-based memory raise, and the memory path, not the ceiling
// explanation, marks the hit. A failed memory prompt therefore leaves the hit
// unanswered for the next launch.
func TestPresentMemoryRaiseBlockedCeilingLeavesHitUnansweredWhenTheMemoryPromptFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX")
	k := permanentRaiseKey()
	hitAt := time.Now()
	seedCeilingHit(t, k, hitAt)
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			selects++
			return "", errors.New("memory prompt boom")
		},
	}

	outcome := presentMemoryRaise(
		MemoryRaiseRequest{
			Key: k,
			Limits: MemoryLimits{
				CurrentMiB:         8192,
				BootMaxMiB:         16384,
				AutogrowBootMaxMiB: 8192,
				AutogrowEnabled:    true,
				AutogrowMaxMiB:     4096,
			},
			Options: options.RunOptions{MemoryAutogrowMax: "4G"},
			Paths:   configpaths.Get(),
			UI:      ui,
		},
		memoryHit(),
		hitAt,
	)

	if outcome.PersistedMemorySetting != "" || outcome.RaisePersisted ||
		outcome.PersistedCeilingSetting != "" {
		t.Errorf(
			"presentMemoryRaise = %+v, want no write after a memory prompt error",
			outcome,
		)
	}
	if outcome.CeilingAnswered {
		t.Error("CeilingAnswered = true, want the fallback memory path to own the unanswered hit")
	}
	if selects != 1 {
		t.Errorf("Select called %d times, want exactly one fallback memory prompt", selects)
	}
	if marker := readDetectMarker(t, k); marker == nil || !marker.OfferedAt.IsZero() {
		t.Errorf("marker = %+v, want the hit left unanswered after a failed memory prompt", marker)
	}
}

// TestPresentMemoryRaiseUnblockedCeilingPromptErrorDoesNotOfferMemory pins the
// terminal ceiling branch: when an explicit ceiling can be raised, a failed
// ceiling prompt must not fall through to a memory raise that cannot lift the
// pinned ceiling. The hit stays unanswered and memory is untouched.
func TestPresentMemoryRaiseUnblockedCeilingPromptErrorDoesNotOfferMemory(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX")
	k := permanentRaiseKey()
	hitAt := time.Now()
	seedCeilingHit(t, k, hitAt)
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			selects++
			if selects == 1 {
				return "", errors.New("ceiling prompt boom")
			}
			return "raise", nil
		},
		InputFn: func(_ string, defaultValue string) (string, error) { return defaultValue, nil },
	}

	outcome := presentMemoryRaise(
		MemoryRaiseRequest{
			Key: k,
			Limits: MemoryLimits{
				CurrentMiB:         5120,
				BootMaxMiB:         16384,
				AutogrowBootMaxMiB: 16384,
				AutogrowEnabled:    true,
				AutogrowMaxMiB:     5120,
			},
			Options: options.RunOptions{MemoryAutogrowMax: "5120M"},
			Paths:   configpaths.Get(),
			UI:      ui,
		},
		memoryHit(),
		hitAt,
	)

	if selects != 1 {
		t.Errorf("Select called %d times, want only the failed ceiling prompt", selects)
	}
	if outcome.PersistedMemorySetting != "" || outcome.RaisePersisted ||
		outcome.PersistedCeilingSetting != "" {
		t.Errorf(
			"presentMemoryRaise = %+v, want no write after a ceiling prompt error",
			outcome,
		)
	}
	if outcome.CeilingAnswered {
		t.Error("CeilingAnswered = true, want the failed ceiling prompt left unanswered")
	}
	if _, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, memoryKey); ok {
		t.Error("memory written although raising it cannot lift the pinned ceiling")
	}
	if marker := readDetectMarker(t, k); marker == nil || !marker.OfferedAt.IsZero() {
		t.Errorf("marker = %+v, want the hit left unanswered after a ceiling prompt error", marker)
	}
}

// TestOfferCeilingRaiseReportsAWriteFailure pins the ceiling path's write
// failure: the answered hit is still answered, nothing is written, and the
// failure is warned about.
func TestOfferCeilingRaiseReportsAWriteFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX")
	k := permanentRaiseKey()
	dir := configpaths.Get().UserSlugConfigDir(k.Slug)
	if err := os.Mkdir(filepath.Join(dir, "config.yaml"), 0o700); err != nil {
		t.Fatalf("create unreadable config.yaml directory: %v", err)
	}
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "raise", nil },
		InputFn:             func(_ string, defaultValue string) (string, error) { return defaultValue, nil },
	}

	persisted, wrote, answered := offerCeilingRaise(
		k, 5120, 8192, 5120, options.RunOptions{}, configpaths.Get(), ui,
	)
	if persisted != "" || wrote || !answered {
		t.Errorf(
			"offerCeilingRaise = %q (wrote %v, answered %v), want no write with the hit answered",
			persisted, wrote, answered,
		)
	}
	if !warnContains(ui, "could not persist the raised auto-grow ceiling") {
		t.Errorf("warnings %q do not report the ceiling write failure", ui.WarnCalls)
	}
}

// TestOfferCeilingRaiseNonInteractive pins the helper's own non-interactive
// contract: it prompts nothing, writes nothing, and reports the hit unanswered.
func TestOfferCeilingRaiseNonInteractive(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX")
	k := permanentRaiseKey()
	var prompted bool
	ui := &termiotest.Mock{
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			prompted = true
			return "raise", nil
		},
	}

	persisted, wrote, answered := offerCeilingRaise(
		k, 5120, 8192, 5120, options.RunOptions{}, configpaths.Get(), ui,
	)

	if persisted != "" || wrote {
		t.Errorf("offerCeilingRaise = %q (wrote %v), want no write", persisted, wrote)
	}
	if answered {
		t.Error("offerCeilingRaise answered = true, want the hit left unanswered")
	}
	if prompted {
		t.Error("prompted non-interactively")
	}
	if !verboseContains(ui, "not offering an auto-grow ceiling raise non-interactively") {
		t.Errorf("verbose calls %q do not report the deferred ceiling offer", ui.VerboseCalls)
	}
	if _, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, autogrowMaxKey); ok {
		t.Error("memory-autogrow.max written non-interactively")
	}
}

// TestOfferCeilingRaiseOffersWithoutAKnownBootMaximum pins the unknown-maximum
// case: a zero boot maximum must not be read as "the ceiling cannot exceed it",
// so the raise is still offered.
func TestOfferCeilingRaiseOffersWithoutAKnownBootMaximum(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX")
	k := permanentRaiseKey()
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { selects++; return "keep", nil },
	}

	persisted, wrote, answered := offerCeilingRaise(
		k, 5120, 0, 5120, options.RunOptions{}, configpaths.Get(), ui,
	)

	if selects != 1 {
		t.Errorf("Select called %d times, want one offer without a boot maximum to cap the ceiling", selects)
	}
	if persisted != "" || wrote || !answered {
		t.Errorf(
			"offerCeilingRaise = %q (wrote %v, answered %v), want the declined offer answered",
			persisted,
			wrote,
			answered,
		)
	}
	if warnContains(ui, "cannot exceed") {
		t.Errorf("warnings %q claim a ceiling without a boot maximum cannot exceed it", ui.WarnCalls)
	}
}

// TestOfferCeilingRaiseExplainsAOneMiBMaximum pins the boundary of the
// boot-maximum guard: a one-MiB maximum is known and cannot exceed the live
// limit, so the offer is explained rather than prompted.
func TestOfferCeilingRaiseExplainsAOneMiBMaximum(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX")
	k := permanentRaiseKey()
	var prompted bool
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			prompted = true
			return "raise", nil
		},
	}

	persisted, wrote, answered := offerCeilingRaise(
		k, 1, 1, 1, options.RunOptions{}, configpaths.Get(), ui,
	)

	if persisted != "" || wrote || !answered {
		t.Errorf(
			"offerCeilingRaise = %q (wrote %v, answered %v), want the unmovable hit answered",
			persisted,
			wrote,
			answered,
		)
	}
	if prompted {
		t.Error("prompted for a one-MiB ceiling that cannot exceed the live limit")
	}
	if !warnContains(ui, "cannot exceed") {
		t.Errorf("warnings %q do not explain the one-MiB boot maximum", ui.WarnCalls)
	}
}

// TestOfferCeilingRaiseSkipsACeilingEqualToTheSuggestion pins the pre-prompt
// boundary: a configured ceiling exactly matching the suggestion already answers
// the hit, so no second prompt is offered.
func TestOfferCeilingRaiseSkipsACeilingEqualToTheSuggestion(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX")
	k := permanentRaiseKey()
	if err := viperconfig.WriteSetting(
		configpaths.Get().UserSlugConfigDir(k.Slug), autogrowMaxKey, "7G",
	); err != nil {
		t.Fatalf("seed ceiling: %v", err)
	}
	var prompted bool
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			prompted = true
			return "raise", nil
		},
	}

	persisted, wrote, answered := offerCeilingRaise(
		k, 5120, 16384, 5120, options.RunOptions{}, configpaths.Get(), ui,
	)

	if prompted {
		t.Error("prompted although the config already holds the suggested ceiling")
	}
	if persisted != "7168M" || wrote || !answered {
		t.Errorf(
			"offerCeilingRaise = %q (wrote %v, answered %v), want the configured 7168M to answer the hit",
			persisted, wrote, answered,
		)
	}
	if !verboseContains(ui, "The config already holds an auto-grow ceiling of 7G; not offering a raise.") {
		t.Errorf("verbose calls %q do not explain the already-configured ceiling", ui.VerboseCalls)
	}
}

// TestConfigSizeMiB pins the config value shapes a size setting decodes to.
func TestConfigSizeMiB(t *testing.T) {
	tests := []struct {
		value any
		want  uint32
		ok    bool
	}{
		{value: "8G", want: 8192, ok: true},
		{value: 0, want: 0, ok: true},
		{value: 6144, want: 6144, ok: true},
		{value: int64(0), want: 0, ok: true},
		{value: int64(6144), want: 6144, ok: true},
		{value: int64(4294967295), want: 4294967295, ok: true},
		{value: int64(4294967296), ok: false},
		{value: uint64(6144), want: 6144, ok: true},
		{value: uint64(4294967295), want: 4294967295, ok: true},
		{value: float64(0), want: 0, ok: true},
		{value: float64(8192), want: 8192, ok: true},
		{value: float64(4294967295), want: 4294967295, ok: true},
		{value: float64(6144.5), ok: false},
		{value: float64(-1), ok: false},
		{value: float64(4294967296), ok: false},
		{value: uint64(^uint32(0)) + 1, ok: false},
		{value: -1, ok: false},
		{value: true, ok: false},
	}
	for _, tc := range tests {
		got, ok := configSizeMiB(tc.value)
		if got != tc.want || ok != tc.ok {
			t.Errorf("configSizeMiB(%v) = (%d, %v), want (%d, %v)", tc.value, got, ok, tc.want, tc.ok)
		}
	}
}

// TestOfferPermanentRaiseWritesMemory pins that accepting the offer persists the
// grown value as the memory setting.
func TestOfferPermanentRaiseWritesMemory(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	k := permanentRaiseKey()
	ui := &discardBeforeConfirmUI{
		t:    t,
		Mock: &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true},
	}

	persisted := OfferPermanentRaise(k, 6144, options.RunOptions{Memory: "4G"}, configpaths.Get(), ui)

	if persisted != "6144M" {
		t.Errorf("OfferPermanentRaise = %q, want the persisted 6144M", persisted)
	}
	if len(ui.ConfirmCalls) != 1 || !strings.Contains(ui.ConfirmCalls[0], "6G") {
		t.Errorf("confirm calls %q, want one naming the 6G raise", ui.ConfirmCalls)
	}
	if !infoContains(ui.Mock, "Set memory to 6G in the config in ") {
		t.Errorf("info calls %q do not confirm the written 6G memory", ui.InfoCalls)
	}
	memory, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, memoryKey)
	if !ok || memory != "6144M" {
		t.Errorf("persisted memory = %v (found %v), want 6144M", memory, ok)
	}
}

// TestOfferPermanentRaiseConcurrentWritersCannotDowngrade pins the compare-and-
// write lock: two launcher processes that both pass the pre-prompt check must
// not let the lower raise land last. Goroutines in one process exercise the
// deliberate re-read; the flock on the config directory is what serializes
// separate processes.
func TestOfferPermanentRaiseConcurrentWritersCannotDowngrade(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	k := permanentRaiseKey()
	var bothPrompting sync.WaitGroup
	bothPrompting.Add(2)
	release := make(chan struct{})
	ui := &barrierConfirmUI{
		Mock:    &termiotest.Mock{IsInteractiveResult: true},
		ready:   &bothPrompting,
		release: release,
	}

	done := make(chan string, 2)
	for _, grownMiB := range []uint32{6144, 8192} {
		go func(grownMiB uint32) {
			done <- OfferPermanentRaise(
				k, grownMiB, options.RunOptions{Memory: "4G"}, configpaths.Get(), ui,
			)
		}(grownMiB)
	}
	bothPrompting.Wait()
	close(release)
	<-done
	<-done

	if memory, _ := viperconfig.SettingValue(configpaths.Get(), k.Slug, memoryKey); memory != "8192M" {
		t.Errorf("memory = %v, want the higher 8192M raise to survive", memory)
	}
}

// barrierConfirmUI holds every offer at its confirmation until both competing
// writers have passed the pre-prompt check.
type barrierConfirmUI struct {
	*termiotest.Mock

	ready   *sync.WaitGroup
	release <-chan struct{}
}

func (u *barrierConfirmUI) Confirm(string, bool) (bool, error) {
	u.ready.Done()
	<-u.release
	return true, nil
}

// TestPresentMemoryRaiseUsesAConcurrentHigherSavedLimit pins the effective-value
// contract: another client's higher saved memory is what this launch plans with,
// even though this offer wrote nothing, and it is not reported as a new write.
func TestPresentMemoryRaiseUsesAConcurrentHigherSavedLimit(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	k := permanentRaiseKey()
	dir := configpaths.Get().UserSlugConfigDir(k.Slug)
	writeMemoryConfig(t, dir, "4G")
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "raise", nil },
		InputFn: func(_ string, defaultValue string) (string, error) {
			writeMemoryConfig(t, dir, "8G")
			return defaultValue, nil
		},
	}

	outcome := presentMemoryRaise(
		MemoryRaiseRequest{
			Key: k,
			Limits: MemoryLimits{
				CurrentMiB:         4096,
				BootMaxMiB:         16384,
				AutogrowBootMaxMiB: 16384,
				AutogrowEnabled:    true,
			},
			Options: options.RunOptions{Memory: "4G"},
			Paths:   configpaths.Get(),
			UI:      ui,
		},
		memoryHit(),
		time.Now(),
	)

	if outcome.PersistedMemorySetting != "8192M" {
		t.Errorf(
			"presentMemoryRaise = %+v, want the concurrent effective 8192M for this run",
			outcome,
		)
	}
	if outcome.RaisePersisted {
		t.Error("presentMemoryRaise reported a new write although it skipped the concurrent higher value")
	}
	if outcome.PersistedCeilingSetting != "" {
		t.Errorf(
			"PersistedCeilingSetting = %q, want none for a derived-ceiling repair",
			outcome.PersistedCeilingSetting,
		)
	}
	if memory, _ := viperconfig.SettingValue(configpaths.Get(), k.Slug, memoryKey); memory != "8G" {
		t.Errorf("memory = %v, want the concurrent 8G preserved", memory)
	}
}

// TestOfferPermanentRaiseSkipsAnEqualConfiguredValue pins the pre-prompt
// boundary: a config already holding exactly the grown value needs no prompt.
func TestOfferPermanentRaiseSkipsAnEqualConfiguredValue(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	k := permanentRaiseKey()
	writeMemoryConfig(t, configpaths.Get().UserSlugConfigDir(k.Slug), "6144M")
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}

	if persisted := OfferPermanentRaise(
		k, 6144, options.RunOptions{Memory: "4G"}, configpaths.Get(), ui,
	); persisted != "" {
		t.Errorf("OfferPermanentRaise = %q, want no write over the equal value", persisted)
	}
	if len(ui.ConfirmCalls) != 0 {
		t.Errorf(
			"Confirm called %d times, want none when the config already holds the grown value",
			len(ui.ConfirmCalls),
		)
	}
	if memory, _ := viperconfig.SettingValue(configpaths.Get(), k.Slug, memoryKey); memory != "6144M" {
		t.Errorf("memory = %v, want the untouched 6144M", memory)
	}
}

// TestOfferPermanentRaiseWritesOverALowerConfiguredValue pins that a config
// holding less than the grown value is raised, not mistaken for an
// already-configured higher value.
func TestOfferPermanentRaiseWritesOverALowerConfiguredValue(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	k := permanentRaiseKey()
	writeMemoryConfig(t, configpaths.Get().UserSlugConfigDir(k.Slug), "4G")
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}

	if persisted := OfferPermanentRaise(
		k, 6144, options.RunOptions{Memory: "4G"}, configpaths.Get(), ui,
	); persisted != "6144M" {
		t.Errorf("OfferPermanentRaise = %q, want the 6144M raise over the lower 4G", persisted)
	}
	if memory, _ := viperconfig.SettingValue(configpaths.Get(), k.Slug, memoryKey); memory != "6144M" {
		t.Errorf("memory = %v, want the raised 6144M", memory)
	}
}

// TestOfferPermanentRaiseSkipsAnEqualValueSavedDuringThePrompt pins the locked
// boundary: another client saving exactly the grown value while the prompt is
// open answers the offer without a second write.
func TestOfferPermanentRaiseSkipsAnEqualValueSavedDuringThePrompt(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	k := permanentRaiseKey()
	dir := configpaths.Get().UserSlugConfigDir(k.Slug)
	writeMemoryConfig(t, dir, "4G")
	ui := &confirmDuringPromptUI{
		Mock: &termiotest.Mock{IsInteractiveResult: true},
		onConfirm: func() {
			writeMemoryConfig(t, dir, "6144M")
		},
	}

	if persisted := OfferPermanentRaise(
		k, 6144, options.RunOptions{Memory: "4G"}, configpaths.Get(), ui,
	); persisted != "" {
		t.Errorf("OfferPermanentRaise = %q, want no write over the equal concurrent value", persisted)
	}
	if !verboseContains(ui.Mock, "The config already holds 6G; leaving it unchanged.") {
		t.Errorf("verbose calls %q do not explain the equal concurrent value", ui.VerboseCalls)
	}
}

// TestOfferPermanentRaiseSkipsWhenConfigRaisedDuringThePrompt pins the
// post-answer anti-downgrade re-check: another client raising memory while the
// prompt is open must not be lowered by the answer this run collected.
func TestOfferPermanentRaiseSkipsWhenConfigRaisedDuringThePrompt(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	k := permanentRaiseKey()
	dir := configpaths.Get().UserSlugConfigDir(k.Slug)
	writeMemoryConfig(t, dir, "4G")
	ui := &confirmDuringPromptUI{
		Mock: &termiotest.Mock{IsInteractiveResult: true},
		onConfirm: func() {
			writeMemoryConfig(t, dir, "8G")
		},
	}

	if persisted := OfferPermanentRaise(
		k, 6144, options.RunOptions{Memory: "4G"}, configpaths.Get(), ui,
	); persisted != "" {
		t.Errorf("OfferPermanentRaise = %q, want no write over the concurrent raise", persisted)
	}
	if memory, _ := viperconfig.SettingValue(configpaths.Get(), k.Slug, memoryKey); memory != "8G" {
		t.Errorf("memory = %v, want the concurrent 8G preserved", memory)
	}
}

// TestOfferPermanentRaiseFailsWhenTheConfigDirIsUnusable pins that an unusable
// config directory fails before anything is written and is reported through the
// existing persist-warning path.
func TestOfferPermanentRaiseFailsWhenTheConfigDirIsUnusable(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	k := permanentRaiseKey()
	dir := configpaths.Get().UserSlugConfigDir(k.Slug)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("remove config dir: %v", err)
	}
	if err := os.WriteFile(dir, nil, 0o600); err != nil {
		t.Fatalf("replace config dir with a file: %v", err)
	}
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}

	if persisted := OfferPermanentRaise(
		k, 6144, options.RunOptions{Memory: "4G"}, configpaths.Get(), ui,
	); persisted != "" {
		t.Errorf("OfferPermanentRaise = %q, want no write when the config dir cannot be locked", persisted)
	}
	if !warnContains(ui, "could not persist the grown memory limit") {
		t.Errorf("warnings %q do not report the persist failure", ui.WarnCalls)
	}
}

// TestOfferPermanentRaiseReportsAWriteFailure pins the write-error path inside
// the locked compare-and-write: a config file that cannot be edited writes
// nothing and is warned about.
func TestOfferPermanentRaiseReportsAWriteFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	k := permanentRaiseKey()
	dir := configpaths.Get().UserSlugConfigDir(k.Slug)
	if err := os.Mkdir(filepath.Join(dir, "config.yaml"), 0o700); err != nil {
		t.Fatalf("create unreadable config.yaml directory: %v", err)
	}
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}

	if persisted := OfferPermanentRaise(
		k, 6144, options.RunOptions{Memory: "4G"}, configpaths.Get(), ui,
	); persisted != "" {
		t.Errorf("OfferPermanentRaise = %q, want no write when the config file cannot be edited", persisted)
	}
	if !warnContains(ui, "could not persist the grown memory limit") {
		t.Errorf("warnings %q do not report the write failure", ui.WarnCalls)
	}
}

// TestOfferPermanentRaiseFailsWhenTheLockDirectoryIsUnusable pins that a lock
// that cannot be taken fails the persist before anything is written and is
// reported through the existing persist-warning path.
func TestOfferPermanentRaiseFailsWhenTheLockDirectoryIsUnusable(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	k := permanentRaiseKey()
	blocker := filepath.Join(configpaths.Get().UserStateDir(), settingLockDirName)
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatalf("replace the lock directory with a file: %v", err)
	}
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}

	if persisted := OfferPermanentRaise(
		k, 6144, options.RunOptions{Memory: "4G"}, configpaths.Get(), ui,
	); persisted != "" {
		t.Errorf("OfferPermanentRaise = %q, want no write when the lock cannot be taken", persisted)
	}
	if !warnContains(ui, "could not persist the grown memory limit") {
		t.Errorf("warnings %q do not report the lock failure", ui.WarnCalls)
	}
	if _, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, memoryKey); ok {
		t.Error("memory written although the lock could not be taken")
	}
}

// TestOfferPermanentRaiseFailsOnAnUnresolvedConfigDir pins the shared
// writable-dir guard before the lock is taken.
func TestOfferPermanentRaiseFailsOnAnUnresolvedConfigDir(t *testing.T) {
	t.Chdir(t.TempDir())
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}
	if persisted := OfferPermanentRaise(
		permanentRaiseKey(), 6144, options.RunOptions{Memory: "4G"},
		unresolvableConfigPaths{slugDir: ""}, ui,
	); persisted != "" {
		t.Errorf("OfferPermanentRaise = %q, want no write for an unresolved config dir", persisted)
	}
	if !warnContains(ui, "could not persist the grown memory limit") {
		t.Errorf("warnings %q do not report the unresolved config dir", ui.WarnCalls)
	}
}

// TestOfferPermanentRaiseSkipsWhenAlreadyConfigured pins that a config already
// holding at least the grown value is left alone: a slower client must not
// overwrite a higher value.
func TestOfferPermanentRaiseSkipsWhenAlreadyConfigured(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	k := permanentRaiseKey()
	writeMemoryConfig(t, configpaths.Get().UserSlugConfigDir(k.Slug), "8G")
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}

	if persisted := OfferPermanentRaise(
		k,
		6144,
		options.RunOptions{Memory: "4G"},
		configpaths.Get(),
		ui,
	); persisted != "" {
		t.Errorf("OfferPermanentRaise = %q, want no write", persisted)
	}

	if len(ui.ConfirmCalls) != 0 {
		t.Errorf("Confirm called %d times, want none when the config is already higher", len(ui.ConfirmCalls))
	}
	if memory, _ := viperconfig.SettingValue(configpaths.Get(), k.Slug, memoryKey); memory != "8G" {
		t.Errorf("persisted memory = %v, want the untouched 8G", memory)
	}
}

// TestOfferPermanentRaiseSkipsWithNothingToPersist pins the two earlier skip
// clauses: no growth at all, and a growth the run already applied.
func TestOfferPermanentRaiseSkipsWithNothingToPersist(t *testing.T) {
	tests := []struct {
		name     string
		grownMiB uint32
		memory   string
	}{
		{name: "no growth", grownMiB: 0, memory: "4G"},
		{name: "already applied", grownMiB: 4096, memory: "4G"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
			ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}

			if persisted := OfferPermanentRaise(
				permanentRaiseKey(), tc.grownMiB, options.RunOptions{Memory: tc.memory}, configpaths.Get(), ui,
			); persisted != "" {
				t.Errorf("OfferPermanentRaise = %q, want no write", persisted)
			}

			if len(ui.ConfirmCalls) != 0 {
				t.Errorf("Confirm called %d times, want none", len(ui.ConfirmCalls))
			}
			if _, ok := viperconfig.SettingValue(
				configpaths.Get(), permanentRaiseKey().Slug, memoryKey,
			); ok {
				t.Error("memory written despite nothing to persist")
			}
		})
	}
}

// TestOfferPermanentRaiseSkipsAJSONFamilyHigherSize pins the anti-downgrade
// guard across the JSON family: a numeric memory decoded by JSON5 is a
// float64, so a non-integral-aware parser would miss it and overwrite the
// higher value.
func TestOfferPermanentRaiseSkipsAJSONFamilyHigherSize(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	k := permanentRaiseKey()
	const json5 = "{\n  memory: 8192,\n}\n"
	testutil.WriteFile(t, configpaths.Get().UserSlugConfigDir(k.Slug), "config.json5", json5)
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}

	if persisted := OfferPermanentRaise(
		k, 6144, options.RunOptions{Memory: "4G"}, configpaths.Get(), ui,
	); persisted != "" {
		t.Errorf("OfferPermanentRaise = %q, want no write over the higher JSON5 value", persisted)
	}

	if len(ui.ConfirmCalls) != 0 {
		t.Errorf("Confirm called %d times, want none when the config is already higher", len(ui.ConfirmCalls))
	}
	data, err := os.ReadFile(filepath.Join(configpaths.Get().UserSlugConfigDir(k.Slug), "config.json5"))
	if err != nil {
		t.Fatalf("read config.json5: %v", err)
	}
	if string(data) != json5 {
		t.Errorf("config.json5 = %q, want it unchanged %q", data, json5)
	}
}

// TestOfferPermanentRaiseShadowedByEnv pins that an environment-supplied memory
// is explained instead of written, since config could not take effect.
func TestOfferPermanentRaiseShadowedByEnv(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_MEMORY", "8G")
	k := permanentRaiseKey()
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}

	if persisted := OfferPermanentRaise(
		k,
		6144,
		options.RunOptions{Memory: "4G"},
		configpaths.Get(),
		ui,
	); persisted != "" {
		t.Errorf("OfferPermanentRaise = %q, want no write under the env shadow", persisted)
	}

	if len(ui.ConfirmCalls) != 0 {
		t.Errorf("Confirm called %d times, want none under the env shadow", len(ui.ConfirmCalls))
	}
	if !warnContains(ui, "AGENTS_SANDBOX_MEMORY") {
		t.Errorf("warnings %q do not name the shadowing environment variable", ui.WarnCalls)
	}
	if _, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, memoryKey); ok {
		t.Error("memory written despite the env shadow")
	}
}

// TestOfferPermanentRaiseNonInteractive pins that a non-interactive run neither
// prompts nor writes.
func TestOfferPermanentRaiseNonInteractive(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	k := permanentRaiseKey()
	ui := &termiotest.Mock{IsInteractiveResult: false}

	if persisted := OfferPermanentRaise(
		k,
		6144,
		options.RunOptions{Memory: "4G"},
		configpaths.Get(),
		ui,
	); persisted != "" {
		t.Errorf("OfferPermanentRaise = %q, want no write", persisted)
	}

	if len(ui.ConfirmCalls) != 0 {
		t.Errorf("Confirm called %d times, want none non-interactively", len(ui.ConfirmCalls))
	}
	if !verboseContains(ui, "memory grew to 6G without being made permanent; the config is unchanged") {
		t.Errorf("verbose calls %q do not report the unpinned growth", ui.VerboseCalls)
	}
	if _, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, memoryKey); ok {
		t.Error("memory written non-interactively")
	}
}

// confirmDuringPromptUI runs onConfirm while the offer's Confirm prompt is open,
// simulating another client writing the config mid-prompt.
type confirmDuringPromptUI struct {
	*termiotest.Mock

	onConfirm func()
}

func (u *confirmDuringPromptUI) Confirm(string, bool) (bool, error) {
	u.onConfirm()
	return true, nil
}

// discardBeforeConfirmUI asserts inside Confirm that the offer dropped stale
// type-ahead first, so moving DiscardTypeAhead after Confirm fails the test.
type discardBeforeConfirmUI struct {
	*termiotest.Mock

	t *testing.T
}

func (u *discardBeforeConfirmUI) Confirm(prompt string, defaultYes bool) (bool, error) {
	u.t.Helper()
	if got := u.DiscardTypeAheadCalls; got != 1 {
		u.t.Errorf("DiscardTypeAhead called %d times before Confirm, want 1", got)
	}
	return u.Mock.Confirm(prompt, defaultYes)
}

// TestOfferEnableAutogrowPromptErrorWritesNothing pins a failed enable prompt: it
// reports the failure at verbose level and writes no switch.
func TestOfferEnableAutogrowPromptErrorWritesNothing(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED")
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmErr: errors.New("prompt boom")}

	if OfferEnableAutogrow(
		permanentRaiseKey(), options.RunOptions{}, configpaths.Get(), 4096, 16384, ui,
	) {
		t.Error("OfferEnableAutogrow = true after a prompt error, want false")
	}
	if !verboseContains(ui, "memory auto-grow offer failed") {
		t.Errorf("verbose calls %v do not report the prompt failure", ui.VerboseCalls)
	}
	if _, ok := viperconfig.SettingValue(
		configpaths.Get(), permanentRaiseKey().Slug, autogrowEnabledKey,
	); ok {
		t.Error("memory-autogrow.enabled written after a prompt error")
	}
}

// TestOfferEnableAutogrowPersistErrorWritesNothing pins a failed enable write: an
// uneditable config file reports the persist failure and writes nothing.
func TestOfferEnableAutogrowPersistErrorWritesNothing(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED")
	k := permanentRaiseKey()
	dir := configpaths.Get().UserSlugConfigDir(k.Slug)
	if err := os.Mkdir(filepath.Join(dir, "config.yaml"), 0o700); err != nil {
		t.Fatalf("create unreadable config.yaml directory: %v", err)
	}
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}

	if OfferEnableAutogrow(k, options.RunOptions{}, configpaths.Get(), 4096, 16384, ui) {
		t.Error("OfferEnableAutogrow = true after a persist error, want false")
	}
	if !warnContains(ui, "could not enable automatic memory growth") {
		t.Errorf("warnings %q do not report the enable write failure", ui.WarnCalls)
	}
}

// TestOfferCeilingRaiseExplainsAnEnvShadow pins the shadowing rule for the
// ceiling: an environment-supplied memory-autogrow.max is explained instead of
// prompting and writing config that could not take effect.
func TestOfferCeilingRaiseExplainsAnEnvShadow(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX", "8G")
	k := permanentRaiseKey()
	var prompted bool
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			prompted = true
			return "raise", nil
		},
	}

	persisted, wrote, answered := offerCeilingRaise(
		k, 4096, 16384, 4096, options.RunOptions{}, configpaths.Get(), ui,
	)
	if persisted != "" || wrote {
		t.Errorf("offerCeilingRaise = %q (wrote %v), want no write under the env shadow", persisted, wrote)
	}
	if !answered {
		t.Error("offerCeilingRaise answered = false, want the explained hit answered")
	}
	if prompted {
		t.Error("prompted under the env shadow")
	}
	if !warnContains(ui, "AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX") {
		t.Errorf("warnings %q do not name the shadowing environment variable", ui.WarnCalls)
	}
	if _, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, autogrowMaxKey); ok {
		t.Error("memory-autogrow.max written despite the env shadow")
	}
}

// TestOfferPermanentRaisePromptErrorWritesNothing pins a failed make-permanent
// prompt: it reports the failure at verbose level and writes nothing.
func TestOfferPermanentRaisePromptErrorWritesNothing(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	k := permanentRaiseKey()
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmErr: errors.New("prompt boom")}

	if persisted := OfferPermanentRaise(
		k, 6144, options.RunOptions{Memory: "4G"}, configpaths.Get(), ui,
	); persisted != "" {
		t.Errorf("OfferPermanentRaise = %q, want no write after a prompt error", persisted)
	}
	if !verboseContains(ui, "make-permanent memory offer failed") {
		t.Errorf("verbose calls %v do not report the prompt failure", ui.VerboseCalls)
	}
	if _, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, memoryKey); ok {
		t.Error("memory written after a prompt error")
	}
}

// TestOfferPermanentRaiseDeclineWritesNothing pins that declining the
// make-permanent offer leaves the config unchanged.
func TestOfferPermanentRaiseDeclineWritesNothing(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	k := permanentRaiseKey()
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: false}

	if persisted := OfferPermanentRaise(
		k, 6144, options.RunOptions{Memory: "4G"}, configpaths.Get(), ui,
	); persisted != "" {
		t.Errorf("OfferPermanentRaise = %q, want no write after a decline", persisted)
	}
	if len(ui.ConfirmCalls) != 1 {
		t.Errorf("Confirm called %d times, want the one declined offer", len(ui.ConfirmCalls))
	}
	if _, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, memoryKey); ok {
		t.Error("memory written after a decline")
	}
}

// emptyStateConfigPaths points the user state directory at nothing, modelling a
// resolver that could not resolve it.
type emptyStateConfigPaths struct{ unresolvableConfigPaths }

func (emptyStateConfigPaths) UserStateDir() string { return "" }

// TestConfiguredAutogrowMaxMiB pins the ceiling lookup: an absent key reports
// not-configured with a zero value, and a present size reports its MiB count.
func TestConfiguredAutogrowMaxMiB(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX")
	k := permanentRaiseKey()

	if got, ok := configuredAutogrowMaxMiB(configpaths.Get(), k.Slug); got != 0 || ok {
		t.Errorf("configuredAutogrowMaxMiB without a ceiling = (%d, %v), want (0, false)", got, ok)
	}
	if err := viperconfig.WriteSetting(
		configpaths.Get().UserSlugConfigDir(k.Slug), autogrowMaxKey, "8G",
	); err != nil {
		t.Fatalf("seed ceiling: %v", err)
	}
	if got, ok := configuredAutogrowMaxMiB(configpaths.Get(), k.Slug); got != 8192 || !ok {
		t.Errorf("configuredAutogrowMaxMiB = (%d, %v), want (8192, true)", got, ok)
	}
}

// TestConfiguredMemoryMiB pins the memory lookup: an absent key reports
// not-configured with a zero value, and a present size reports its MiB count.
func TestConfiguredMemoryMiB(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	k := permanentRaiseKey()

	if got, ok := configuredMemoryMiB(configpaths.Get(), k.Slug); got != 0 || ok {
		t.Errorf("configuredMemoryMiB without a memory setting = (%d, %v), want (0, false)", got, ok)
	}
	if err := viperconfig.WriteSetting(
		configpaths.Get().UserSlugConfigDir(k.Slug), memoryKey, "6G",
	); err != nil {
		t.Fatalf("seed memory: %v", err)
	}
	if got, ok := configuredMemoryMiB(configpaths.Get(), k.Slug); got != 6144 || !ok {
		t.Errorf("configuredMemoryMiB = (%d, %v), want (6144, true)", got, ok)
	}
}

// locklessConfigPaths keeps the mock config layout but resolves no user state
// directory, so the config write lock cannot be taken.
type locklessConfigPaths struct{ configpaths.ConfigPaths }

func (locklessConfigPaths) UserStateDir() string { return "" }

// TestPersistRaiseUnlessHigherReportsResolveFailure pins the resolve error path:
// it returns no directory or effective value and reports no write.
func TestPersistRaiseUnlessHigherReportsResolveFailure(t *testing.T) {
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	ui := &termiotest.Mock{}

	dir, effective, wrote, err := persistRaiseUnlessHigher(
		unresolvableConfigPaths{slugDir: ""}, permanentRaiseKey().Slug, "", memoryKey, "6144M", 6144, false,
		configuredMemoryMiB, ui,
	)
	if err == nil {
		t.Fatal("persistRaiseUnlessHigher succeeded with an unresolved config dir")
	}
	if !strings.Contains(err.Error(), "config dir is empty") {
		t.Errorf("error = %v, want the unresolved config dir rejection", err)
	}
	if dir != "" || effective != 0 || wrote {
		t.Errorf("persistRaiseUnlessHigher = (%q, %d, %v), want (\"\", 0, false)", dir, effective, wrote)
	}
}

// TestPersistRaiseUnlessHigherReportsLockFailure pins the lock error path: it
// returns no directory or effective value and reports no write.
func TestPersistRaiseUnlessHigherReportsLockFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	ui := &termiotest.Mock{}

	dir, effective, wrote, err := persistRaiseUnlessHigher(
		locklessConfigPaths{configpaths.Get()}, permanentRaiseKey().Slug, "", memoryKey, "6144M", 6144, false,
		configuredMemoryMiB, ui,
	)
	if err == nil {
		t.Fatal("persistRaiseUnlessHigher succeeded without a user state dir to lock")
	}
	if !strings.Contains(err.Error(), "user state dir is empty") {
		t.Errorf("error = %v, want the missing lock directory rejection", err)
	}
	if dir != "" || effective != 0 || wrote {
		t.Errorf("persistRaiseUnlessHigher = (%q, %d, %v), want (\"\", 0, false)", dir, effective, wrote)
	}
}

// TestPersistRaiseUnlessHigherReportsAWriteFailure pins the write error path: it
// returns no directory or effective value and reports no write.
func TestPersistRaiseUnlessHigherReportsAWriteFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	k := permanentRaiseKey()
	if err := os.Mkdir(filepath.Join(configpaths.Get().UserSlugConfigDir(k.Slug), "config.yaml"), 0o700); err != nil {
		t.Fatalf("create unreadable config.yaml directory: %v", err)
	}
	ui := &termiotest.Mock{}

	dir, effective, wrote, err := persistRaiseUnlessHigher(
		configpaths.Get(), k.Slug, k.Slug, memoryKey, "6144M", 6144, false, configuredMemoryMiB, ui,
	)
	if err == nil {
		t.Fatal("persistRaiseUnlessHigher succeeded with an uneditable config file")
	}
	if dir != "" || effective != 0 || wrote {
		t.Errorf("persistRaiseUnlessHigher = (%q, %d, %v), want (\"\", 0, false)", dir, effective, wrote)
	}
}

// TestAcquireSettingLockRejectsAnEmptyUserStateDir pins the lock's prerequisite:
// without a state directory there is nowhere to keep the lock, so it refuses
// rather than writing into a bare relative path.
func TestAcquireSettingLockRejectsAnEmptyUserStateDir(t *testing.T) {
	release, err := acquireSettingLock(emptyStateConfigPaths{}, "/config/dir")
	if err == nil {
		if release != nil {
			release()
		}
		t.Fatal("acquireSettingLock succeeded with an empty user state dir")
	}
	if release != nil {
		t.Error("acquireSettingLock returned a release function with the error")
	}
	if !strings.Contains(err.Error(), "user state dir is empty") {
		t.Errorf("error = %v, want it to name the empty user state dir", err)
	}
}

// TestPresentMemoryRaiseAtAnUnmovableExplicitCeilingFallsThroughToMemory pins
// the recreate-based fallback: when the live VM is already at its boot maximum,
// raising memory-autogrow.max cannot lift the ceiling, so the offer continues to
// the memory raise that recreates the VM with the host's larger maximum.
func TestPresentMemoryRaiseAtAnUnmovableExplicitCeilingFallsThroughToMemory(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX")
	k := permanentRaiseKey()
	var inputDefault string
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return "raise", nil },
		InputFn: func(_ string, defaultValue string) (string, error) {
			inputDefault = defaultValue
			return defaultValue, nil
		},
	}

	outcome := presentMemoryRaise(
		MemoryRaiseRequest{
			Key: k,
			Limits: MemoryLimits{
				CurrentMiB:         8192,
				BootMaxMiB:         16384,
				AutogrowBootMaxMiB: 8192,
				AutogrowEnabled:    true,
				AutogrowMaxMiB:     4096,
			},
			Options: options.RunOptions{MemoryAutogrowMax: "4096M"},
			Paths:   configpaths.Get(),
			UI:      ui,
		},
		memoryHit(),
		time.Now(),
	)

	if inputDefault != "10G" {
		t.Errorf("memory raise default = %q, want 10G from the 16G host maximum", inputDefault)
	}
	if outcome.PersistedMemorySetting != "10240M" || !outcome.RaisePersisted {
		t.Errorf(
			"presentMemoryRaise = %+v, want the 10240M memory raise",
			outcome,
		)
	}
	if outcome.PersistedCeilingSetting != "" {
		t.Errorf(
			"PersistedCeilingSetting = %q, want none when the explicit ceiling cannot move",
			outcome.PersistedCeilingSetting,
		)
	}
	if _, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, autogrowMaxKey); ok {
		t.Error("memory-autogrow.max written although the live maximum blocks a useful raise")
	}
}

// TestPresentMemoryRaiseAtAnUnmovableExplicitCeilingAtTheHostMaximumIsTerminal
// pins the terminal ceiling explanation: when the explicit ceiling is held by
// the boot maximum and the known host cap cannot exceed the live limit either,
// neither a ceiling raise nor a memory raise can help, so the warning answers
// the hit instead of prompting for a value already in effect.
func TestPresentMemoryRaiseAtAnUnmovableExplicitCeilingAtTheHostMaximumIsTerminal(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX")
	k := permanentRaiseKey()
	hitAt := time.Now()
	seedCeilingHit(t, k, hitAt)
	var selects int
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			selects++
			return "keep", nil
		},
	}

	outcome := presentMemoryRaise(
		MemoryRaiseRequest{
			Key: k,
			Limits: MemoryLimits{
				CurrentMiB:         8192,
				BootMaxMiB:         8192,
				AutogrowBootMaxMiB: 8192,
				AutogrowEnabled:    true,
				AutogrowMaxMiB:     2048,
			},
			Options: options.RunOptions{MemoryAutogrowMax: "2G"},
			Paths:   configpaths.Get(),
			UI:      ui,
		},
		memoryHit(),
		hitAt,
	)

	if outcome.PersistedMemorySetting != "" || outcome.RaisePersisted ||
		outcome.PersistedCeilingSetting != "" {
		t.Errorf(
			"presentMemoryRaise = %+v, want no write when no raise can help",
			outcome,
		)
	}
	if !outcome.CeilingAnswered {
		t.Error("CeilingAnswered = false, want the terminal explanation to answer the hit")
	}
	if selects != 0 {
		t.Errorf("Select called %d times, want no prompt when no raise can help", selects)
	}
	if marker := readDetectMarker(t, k); marker == nil || marker.OfferedAt.IsZero() {
		t.Errorf("marker = %+v, want the hit answered", marker)
	}
	if !warnContains(ui, "host maximum") {
		t.Errorf("warnings %q do not explain that the host maximum also blocks a raise", ui.WarnCalls)
	}
	for _, key := range []string{memoryKey, autogrowMaxKey} {
		if _, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, key); ok {
			t.Errorf("%s written although no raise can help", key)
		}
	}
}

// TestLockNameForUsesTheResolvedWriteTarget pins the lock identity: two config
// directories whose config.yaml links point at the same file share one lock, so
// a write through either cannot race the other.
func TestLockNameForUsesTheResolvedWriteTarget(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "shared.yaml")
	if err := os.WriteFile(target, []byte("memory: 4G\n"), 0o600); err != nil {
		t.Fatalf("seed shared config: %v", err)
	}
	first := filepath.Join(root, "first")
	second := filepath.Join(root, "second")
	for _, dir := range []string{first, second} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatalf("create config dir: %v", err)
		}
		if err := os.Symlink(target, filepath.Join(dir, "config.yaml")); err != nil {
			t.Fatalf("link config: %v", err)
		}
	}

	if firstLock, secondLock := lockNameFor(first), lockNameFor(second); firstLock != secondLock {
		t.Errorf("lock names differ for the same write target: %q vs %q", firstLock, secondLock)
	}
}

// TestLockNameForAgreesOnAbsoluteAndRelativeSpellings pins that the same
// existing config directory yields one lock name however the path is spelled.
func TestLockNameForAgreesOnAbsoluteAndRelativeSpellings(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "config")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatalf("create config dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("memory: 4G\n"), 0o600); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	t.Chdir(root)

	if relativeLock, absoluteLock := lockNameFor("config"), lockNameFor(dir); relativeLock != absoluteLock {
		t.Errorf("lock names differ for relative and absolute spellings: %q vs %q", relativeLock, absoluteLock)
	}
}

// TestLockNameForAgreesOnRelativeAndAbsoluteSpellingsWithoutAConfigFile pins
// the missing-file key: without a config file the lock names the config.yaml
// the write will create, so both spellings agree.
func TestLockNameForAgreesOnRelativeAndAbsoluteSpellingsWithoutAConfigFile(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "empty")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatalf("create config dir: %v", err)
	}
	t.Chdir(root)

	want := fmt.Sprintf("%x.lock", sha256.Sum256([]byte(filepath.Join(dir, "config.yaml"))))
	if got := lockNameFor("empty"); got != want {
		t.Errorf("lockNameFor(empty) = %q, want the missing config file's lock %q", got, want)
	}
	if relativeLock, absoluteLock := lockNameFor("empty"), lockNameFor(dir); relativeLock != absoluteLock {
		t.Errorf("lock names differ for relative and absolute spellings: %q vs %q", relativeLock, absoluteLock)
	}
}

// TestLockNameForIsStableAcrossFirstCreation pins that the lock names the same
// document before and after the first write creates config.yaml, so a writer
// holding the directory lock cannot race one that holds the file lock.
func TestLockNameForIsStableAcrossFirstCreation(t *testing.T) {
	dir := t.TempDir()
	before := lockNameFor(dir)
	if err := viperconfig.WriteSetting(dir, memoryKey, "8G"); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}
	if after := lockNameFor(dir); after != before {
		t.Errorf("lock name changed across first creation: %q -> %q", before, after)
	}
}

// TestLockNameForResolvesAMissingTargetsDirectory links pins that a symlinked
// config directory shares the missing config.yaml's lock with its real target.
func TestLockNameForResolvesAMissingTargetsDirectory(t *testing.T) {
	root := t.TempDir()
	realDir := filepath.Join(root, "real")
	if err := os.Mkdir(realDir, 0o700); err != nil {
		t.Fatalf("create real config dir: %v", err)
	}
	linkDir := filepath.Join(root, "link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatalf("link config dir: %v", err)
	}

	if linkLock, realLock := lockNameFor(linkDir), lockNameFor(realDir); linkLock != realLock {
		t.Errorf("lock names differ for a linked config dir: %q vs %q", linkLock, realLock)
	}
}

// TestLockNameForResolvesASymlinkedAncestorBeforeTheConfigDirectoryExists pins
// the first-write case: the per-slug directory is missing below a symlinked
// XDG_CONFIG_HOME, so resolving the whole path fails. The deepest existing
// ancestor is resolved instead, which gives the alias and the real path one
// lock before the write and keeps it stable once the write creates the file.
func TestLockNameForResolvesASymlinkedAncestorBeforeTheConfigDirectoryExists(t *testing.T) {
	root := t.TempDir()
	realBase := filepath.Join(root, "real-config")
	if err := os.Mkdir(realBase, 0o700); err != nil {
		t.Fatalf("create real config base: %v", err)
	}
	linkBase := filepath.Join(root, "xdg")
	if err := os.Symlink(realBase, linkBase); err != nil {
		t.Fatalf("link config base: %v", err)
	}
	realDir := filepath.Join(realBase, "agents-sandbox", "lock-slug")
	linkDir := filepath.Join(linkBase, "agents-sandbox", "lock-slug")

	before := lockNameFor(linkDir)
	if linkLock, realLock := before, lockNameFor(realDir); linkLock != realLock {
		t.Errorf("lock names differ before creation: %q vs %q", linkLock, realLock)
	}

	if err := os.MkdirAll(linkDir, 0o700); err != nil {
		t.Fatalf("create the linked config dir: %v", err)
	}
	if err := viperconfig.WriteSetting(linkDir, memoryKey, "8G"); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}

	after := lockNameFor(linkDir)
	if linkLock, realLock := after, lockNameFor(realDir); linkLock != realLock {
		t.Errorf("lock names differ after creation: %q vs %q", linkLock, realLock)
	}
	if after != before {
		t.Errorf("lock name changed across first creation: %q -> %q", before, after)
	}
}

// TestLockNameForFallsBackWhenTheWorkingDirectoryIsGone pins the relative-path
// fallback: with no working directory filepath.Abs fails, so the lock name is
// derived from the cleaned relative path rather than failing the write.
func TestLockNameForFallsBackWhenTheWorkingDirectoryIsGone(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("remove working directory: %v", err)
	}

	want := fmt.Sprintf(
		"%x.lock",
		sha256.Sum256([]byte(filepath.Join(filepath.Clean("relative"), "config.yaml"))),
	)
	if got := lockNameFor("relative"); got != want {
		t.Errorf("lockNameFor(relative) = %q, want the cleaned-path fallback %q", got, want)
	}
}

// TestPersistSettingTakesTheConfigWriteLock pins that the unlocked-looking
// PersistSetting entry point still serializes with the raise writers: an
// unusable lock directory fails the write before the config changes, so an
// accepted enable cannot race a memory raise on the same document.
func TestPersistSettingTakesTheConfigWriteLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := permanentRaiseKey()
	blocker := filepath.Join(configpaths.Get().UserStateDir(), settingLockDirName)
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatalf("replace the lock directory with a file: %v", err)
	}

	if _, err := PersistSetting(
		configpaths.Get(), k.Slug, k.Slug, autogrowEnabledKey, true, false,
	); err == nil {
		t.Fatal("PersistSetting succeeded without the config write lock")
	}
	if _, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, autogrowEnabledKey); ok {
		t.Error("memory-autogrow.enabled written although the lock could not be taken")
	}
}
