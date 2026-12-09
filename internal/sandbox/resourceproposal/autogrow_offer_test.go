package resourceproposal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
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
// already at the host maximum.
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
			wantInPrompt: "up to 6G (50% above the applied 4G, capped at the host maximum 16G)",
		},
		{
			name: "explicit", appliedMiB: 4096, bootMaxMiB: 16384, explicitMax: "8G",
			wantInPrompt: "up to 8G (your configured memory-autogrow.max)",
		},
		{
			name: "explicit at the boot maximum", appliedMiB: 4096, bootMaxMiB: 16384, explicitMax: "16G",
			wantInPrompt: "up to 16G (the host maximum 16G)",
		},
		{
			name: "already at the boot maximum", appliedMiB: 16384, bootMaxMiB: 16384,
			wantInPrompt: "already at the host maximum 16G, so auto-grow could not raise it further",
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
	if _, ok := viperconfig.SettingValue(
		configpaths.Get(), permanentRaiseKey().Slug, autogrowEnabledKey,
	); ok {
		t.Error("memory-autogrow.enabled written non-interactively")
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
		{value: 6144, want: 6144, ok: true},
		{value: int64(6144), want: 6144, ok: true},
		{value: uint64(6144), want: 6144, ok: true},
		{value: float64(8192), want: 8192, ok: true},
		{value: float64(6144.5), ok: false},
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
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}

	persisted := OfferPermanentRaise(k, 6144, options.RunOptions{Memory: "4G"}, configpaths.Get(), ui)

	if persisted != "6144M" {
		t.Errorf("OfferPermanentRaise = %q, want the persisted 6144M", persisted)
	}
	if len(ui.ConfirmCalls) != 1 || !strings.Contains(ui.ConfirmCalls[0], "6G") {
		t.Errorf("confirm calls %q, want one naming the 6G raise", ui.ConfirmCalls)
	}
	memory, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, memoryKey)
	if !ok || memory != "6144M" {
		t.Errorf("persisted memory = %v (found %v), want 6144M", memory, ok)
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
	if _, ok := viperconfig.SettingValue(configpaths.Get(), k.Slug, memoryKey); ok {
		t.Error("memory written non-interactively")
	}
}
