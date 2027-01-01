package resourceproposal

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/projecttrust"
	"github.com/inoio/agents-sandbox/internal/sandbox/pressure"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

const testSlug = "widget-bbb"

// testCheckoutSlug keys the project config approval of the test checkout.
const testCheckoutSlug = "widget-bbb-checkout"

// TestSuggestRaiseRoundsUpToNextGiB pins the suggested increment: 25% over the
// current value, rounded up to the next whole GiB.
func TestSuggestRaiseRoundsUpToNextGiB(t *testing.T) {
	if got := SuggestRaise(4096, 0); got != 5120 {
		t.Errorf("SuggestRaise(4096, 0) = %d; want 5120", got)
	}
}

// TestSuggestRaiseRoundsUpFromAFractionalGiB pins the rounding direction.
func TestSuggestRaiseRoundsUpFromAFractionalGiB(t *testing.T) {
	if got := SuggestRaise(5000, 0); got != 7168 {
		t.Errorf("SuggestRaise(5000, 0) = %d; want 7168 (6250 rounded up to the next GiB)", got)
	}
}

// TestSuggestRaiseAtLeastOneGiBMore pins the floor: even when 25% and rounding
// up land below current+1GiB, the raise is at least one GiB.
func TestSuggestRaiseAtLeastOneGiBMore(t *testing.T) {
	if got := SuggestRaise(800, 0); got != 1824 {
		t.Errorf("SuggestRaise(800, 0) = %d; want 1824 (current + 1 GiB floor)", got)
	}
}

// TestSuggestRaiseClampsToBootMax pins the upper clamp against the VM's boot
// maximum.
func TestSuggestRaiseClampsToBootMax(t *testing.T) {
	if got := SuggestRaise(4096, 4096); got != 4096 {
		t.Errorf("SuggestRaise(4096, 4096) = %d; want 4096", got)
	}
}

// TestSuggestRaiseNeverBelowCurrent pins that a boot maximum below the current
// value cannot lower the suggestion.
func TestSuggestRaiseNeverBelowCurrent(t *testing.T) {
	if got := SuggestRaise(4096, 1000); got != 4096 {
		t.Errorf("SuggestRaise(4096, 1000) = %d; want 4096 (never below current)", got)
	}
}

// TestSuggestRaiseUnknownBootMaxNoClamp pins that a zero boot maximum means
// "unknown" and does not clamp.
func TestSuggestRaiseUnknownBootMaxNoClamp(t *testing.T) {
	if got := SuggestRaise(4096, 0); got == 4096 {
		t.Errorf("SuggestRaise(4096, 0) = %d; want a raise above current when the max is unknown", got)
	}
}

// TestAskNonInteractiveDeclinesWithoutPrompting pins the never-block contract:
// a non-interactive UI returns ok=false and neither Select nor Input is called.
func TestAskNonInteractiveDeclinesWithoutPrompting(t *testing.T) {
	var selectCalled, inputCalled bool
	ui := &termiotest.Mock{
		IsInteractiveResult: false,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			selectCalled = true
			return "raise", nil
		},
		InputFn: func(string, string) (string, error) {
			inputCalled = true
			return "6G", nil
		},
	}
	hit := pressure.Signal{Kind: pressure.KindMemory, Evidence: pressure.EvidenceOOMLog, Victim: "opencode"}

	got, ok, err := Ask(ui, hit, Suggestion{CurrentMiB: 4096, ProposedMiB: 5120})
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if ok {
		t.Errorf("ok = true; want false for a non-interactive UI")
	}
	if got != 0 {
		t.Errorf("newMiB = %d; want 0", got)
	}
	if selectCalled || inputCalled {
		t.Errorf("Select called=%v Input called=%v; want neither", selectCalled, inputCalled)
	}
}

// TestAskInteractiveAcceptsInput pins the accept path: Select "raise" then Input
// the new size, parsed to MiB.
func TestAskInteractiveAcceptsInput(t *testing.T) {
	var selectPrompt string
	var selectKeys []string
	var selectDefault string
	var inputPrompt, inputDefault string
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(prompt string, choices []termio.Choice, defaultKey string) (string, error) {
			selectPrompt = prompt
			selectDefault = defaultKey
			for _, c := range choices {
				selectKeys = append(selectKeys, c.Key)
			}
			return "raise", nil
		},
		InputFn: func(prompt, defaultValue string) (string, error) {
			inputPrompt = prompt
			inputDefault = defaultValue
			return "6G", nil
		},
	}
	hit := pressure.Signal{Kind: pressure.KindMemory, Evidence: pressure.EvidenceOOMLog, Victim: "opencode"}

	got, ok, err := Ask(ui, hit, Suggestion{CurrentMiB: 4096, ProposedMiB: 5120})
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if !ok {
		t.Fatal("ok = false; want true")
	}
	if got != 6144 {
		t.Errorf("newMiB = %d; want 6144", got)
	}
	if selectDefault != "raise" {
		t.Errorf("Select default = %q; want raise", selectDefault)
	}
	if len(selectKeys) != 2 || selectKeys[0] != "raise" || selectKeys[1] != "keep" {
		t.Errorf("Select keys = %v; want [raise keep]", selectKeys)
	}
	if inputDefault != "5G" {
		t.Errorf("Input default = %q; want 5G for a whole-GiB suggestion", inputDefault)
	}
	if !strings.Contains(inputPrompt, "memory") {
		t.Errorf("Input prompt = %q; want it to mention memory", inputPrompt)
	}
	if !strings.Contains(selectPrompt, "opencode") {
		t.Errorf("Select prompt = %q; want it to name the OOM victim", selectPrompt)
	}
}

// TestAskDeclineReturnsNotOk pins that a "keep" answer is a decline: ok=false
// and no value prompt.
func TestAskDeclineReturnsNotOk(t *testing.T) {
	var inputCalled bool
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			return "keep", nil
		},
		InputFn: func(string, string) (string, error) {
			inputCalled = true
			return "6G", nil
		},
	}
	got, ok, err := Ask(
		ui,
		pressure.Signal{Kind: pressure.KindMemory, Evidence: pressure.EvidenceHeadroom},
		Suggestion{CurrentMiB: 4096, ProposedMiB: 5120},
	)
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if ok || got != 0 {
		t.Errorf("Ask = (%d, %v); want (0, false) on decline", got, ok)
	}
	if inputCalled {
		t.Error("Input was called after a decline")
	}
}

// TestAskDiscardsTypeAheadBeforeOffering pins that keys typed for the agent's
// session (a frozen TUI the user tried to quit) cannot answer the raise offer:
// the offer drops them before asking.
func TestAskDiscardsTypeAheadBeforeOffering(t *testing.T) {
	ui := &termiotest.Mock{IsInteractiveResult: true}
	discardedBeforeAsking := false
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		discardedBeforeAsking = ui.DiscardTypeAheadCalls == 1
		return "keep", nil
	}

	if _, _, err := Ask(
		ui,
		pressure.Signal{Kind: pressure.KindMemory, Evidence: pressure.EvidenceHeadroom},
		Suggestion{CurrentMiB: 4096, ProposedMiB: 5120},
	); err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if !discardedBeforeAsking {
		t.Error("the raise offer asked before dropping the type-ahead")
	}
}

// TestAskRepromptsUntilAValidRaise pins the input validation: an answer that is
// not a size, does not raise the current limit, or exceeds the boot maximum is
// rejected with the reason in the next prompt, and the first valid answer wins.
func TestAskRepromptsUntilAValidRaise(t *testing.T) {
	tests := []struct {
		name       string
		rejected   string
		wantReason string
	}{
		{name: "not a size", rejected: "8GB", wantReason: `"8GB" is not a size`},
		{name: "zero", rejected: "0", wantReason: "must be above the current 8G"},
		{name: "below the current limit", rejected: "2G", wantReason: "must be above the current 8G"},
		{name: "equal to the current limit", rejected: "8G", wantReason: "must be above the current 8G"},
		{name: "above the boot maximum", rejected: "32G", wantReason: "must not exceed the host maximum 16G"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var prompts []string
			answers := []string{tc.rejected, "12G"}
			ui := &termiotest.Mock{
				IsInteractiveResult: true,
				SelectFn: func(string, []termio.Choice, string) (string, error) {
					return "raise", nil
				},
				InputFn: func(prompt, _ string) (string, error) {
					prompts = append(prompts, prompt)
					answer := answers[0]
					answers = answers[1:]
					return answer, nil
				},
			}
			got, ok, err := Ask(
				ui,
				pressure.Signal{Kind: pressure.KindMemory, Evidence: pressure.EvidenceHeadroom},
				Suggestion{CurrentMiB: 8192, ProposedMiB: 10240, BootMaxMiB: 16384},
			)
			if err != nil || !ok || got != 12288 {
				t.Fatalf("Ask = %d, %v, %v; want 12288, true, nil", got, ok, err)
			}
			if len(prompts) != 2 || !strings.Contains(prompts[1], tc.wantReason) {
				t.Errorf("prompts = %q; want a second prompt naming %q", prompts, tc.wantReason)
			}
		})
	}
}

// TestRaiseProblemHonoursEveryKnownBootMaximum pins that any known boot
// maximum, however small, bounds the raise; only zero means unknown.
func TestRaiseProblemHonoursEveryKnownBootMaximum(t *testing.T) {
	if problem := raiseProblem("2M", 2, true, Suggestion{BootMaxMiB: 1}, "the host maximum"); problem == "" {
		t.Error("a raise above a 1 MiB boot maximum was accepted")
	}
	if problem := raiseProblem("2M", 2, true, Suggestion{BootMaxMiB: 0}, "the host maximum"); problem != "" {
		t.Errorf("raise under an unknown boot maximum rejected: %q", problem)
	}
}

// TestAskRepromptInputErrorIsReturned pins that a failing read while
// re-prompting (stdin closed) ends the offer with the error instead of looping.
func TestAskRepromptInputErrorIsReturned(t *testing.T) {
	calls := 0
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			return "raise", nil
		},
		InputFn: func(string, string) (string, error) {
			calls++
			if calls == 1 {
				return "banana", nil
			}
			return "", io.EOF
		},
	}
	_, ok, err := Ask(
		ui,
		pressure.Signal{Kind: pressure.KindMemory, Evidence: pressure.EvidenceHeadroom},
		Suggestion{CurrentMiB: 8192, ProposedMiB: 10240},
	)
	if !errors.Is(err, io.EOF) || ok {
		t.Fatalf("Ask ok=%v err=%v; want the read error", ok, err)
	}
}

// TestAskInputDefaultUsesMiBForNonGiBValue pins the default formatting: a
// suggestion that is not a whole GiB is shown in MiB.
func TestAskInputDefaultUsesMiBForNonGiBValue(t *testing.T) {
	var inputDefault string
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			return "raise", nil
		},
		InputFn: func(_, defaultValue string) (string, error) {
			inputDefault = defaultValue
			return defaultValue, nil
		},
	}
	if _, _, err := Ask(
		ui,
		pressure.Signal{Kind: pressure.KindMemory, Evidence: pressure.EvidenceHeadroom},
		Suggestion{CurrentMiB: 4096, ProposedMiB: 5000},
	); err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if inputDefault != "5000M" {
		t.Errorf("Input default = %q; want 5000M", inputDefault)
	}
}

// TestAskSelectErrorPropagates pins that a prompt failure is surfaced.
func TestAskSelectErrorPropagates(t *testing.T) {
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			return "", errBoom
		},
	}
	got, ok, err := Ask(ui, pressure.Signal{}, Suggestion{})
	if err == nil {
		t.Fatal("expected the Select error to propagate")
	}
	if ok || got != 0 {
		t.Errorf("Ask = (%d, %v), want (0, false) on a Select error", got, ok)
	}
}

// TestAskInputErrorPropagates pins that an input failure is surfaced.
func TestAskInputErrorPropagates(t *testing.T) {
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			return "raise", nil
		},
		InputFn: func(string, string) (string, error) {
			return "", errBoom
		},
	}
	got, ok, err := Ask(ui, pressure.Signal{}, Suggestion{})
	if err == nil {
		t.Fatal("expected the Input error to propagate")
	}
	if ok || got != 0 {
		t.Errorf("Ask = (%d, %v), want (0, false) on an Input error", got, ok)
	}
}

// TestSuggestRaiseKeepsProposalBelowBootMax pins that a suggestion below the
// boot maximum is left alone rather than clamped up to it.
func TestSuggestRaiseKeepsProposalBelowBootMax(t *testing.T) {
	if got := SuggestRaise(4096, 8192); got != 5120 {
		t.Errorf("SuggestRaise(4096, 8192) = %d; want 5120 (below the boot max)", got)
	}
}

// TestSuggestRaiseBootMaxOfOneMiB pins the boot-max presence check: a maximum of
// exactly 1 MiB still clamps (and never lowers below the current value).
func TestSuggestRaiseBootMaxOfOneMiB(t *testing.T) {
	if got := SuggestRaise(800, 1); got != 800 {
		t.Errorf("SuggestRaise(800, 1) = %d; want 800 (never below current)", got)
	}
}

// TestRoundUpGiB pins the rounding, including the near-zero input where the
// off-by-one in the numerator matters.
func TestRoundUpGiB(t *testing.T) {
	cases := map[uint32]uint32{0: 0, 1: 1024, 1024: 1024, 1025: 2048, 4096: 4096}
	for in, want := range cases {
		if got := roundUpGiB(in); got != want {
			t.Errorf("roundUpGiB(%d) = %d; want %d", in, got, want)
		}
	}
}

// TestSelectPromptNamesVictimOnlyForOOM pins the prompt framing: only an
// OOM-log hit with a named victim uses the victim wording; a headroom hit or an
// OOM hit with no victim uses the generic low-memory wording.
func TestSelectPromptNamesVictimOnlyForOOM(t *testing.T) {
	victim := selectPrompt(pressure.Signal{Evidence: pressure.EvidenceOOMLog, Victim: "opencode"})
	if !strings.Contains(victim, "opencode") || !strings.Contains(victim, "ran out of memory") {
		t.Errorf("OOM prompt = %q; want it to name the victim", victim)
	}
	headroomWithVictim := selectPrompt(pressure.Signal{Evidence: pressure.EvidenceHeadroom, Victim: "opencode"})
	if strings.Contains(headroomWithVictim, "opencode") ||
		!strings.Contains(headroomWithVictim, "running low on memory") {
		t.Errorf("headroom prompt = %q; want the generic wording", headroomWithVictim)
	}
	oomNoVictim := selectPrompt(pressure.Signal{Evidence: pressure.EvidenceOOMLog})
	if strings.Contains(oomNoVictim, "ran out of memory") || !strings.Contains(oomNoVictim, "running low on memory") {
		t.Errorf("victimless OOM prompt = %q; want the generic wording", oomNoVictim)
	}
}

// TestPersistSettingRejectsEnvShadow pins that the AGENTS_SANDBOX_ env name
// supplying the key refuses to write a shadowed value.
func TestPersistSettingRejectsEnvShadow(t *testing.T) {
	for _, name := range []string{"AGENTS_SANDBOX_MEMORY"} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			t.Setenv(name, "8G")

			dir, err := PersistSetting(configpaths.Get(), testSlug, testCheckoutSlug, memoryKey, "6144M", false)
			if err == nil {
				t.Fatal("expected an error when the env supplies memory")
			}
			if !strings.Contains(err.Error(), name) {
				t.Errorf("err = %v; want it to name %s", err, name)
			}
			if dir != "" {
				t.Errorf("dir = %q; want empty on refusal", dir)
			}
			assertNoConfigWritten(t, configpaths.Get())
		})
	}
}

// TestPersistSettingShadowNamesTheKeysSource pins that shadowing is per key: a
// disk-size env variable or flag refuses a disk-size write and names its own
// source, while it does not shadow memory.
func TestPersistSettingShadowNamesTheKeysSource(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	t.Setenv("AGENTS_SANDBOX_DISK_SIZE", "16G")

	if _, err := PersistSetting(configpaths.Get(), testSlug, testCheckoutSlug, "disk-size", "20G", false); err == nil ||
		!strings.Contains(err.Error(), "AGENTS_SANDBOX_DISK_SIZE") {
		t.Errorf("disk-size with its env set: err = %v, want a refusal naming AGENTS_SANDBOX_DISK_SIZE", err)
	}
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_DISK_SIZE")
	if _, err := PersistSetting(configpaths.Get(), testSlug, testCheckoutSlug, "disk-size", "20G", true); err == nil ||
		!strings.Contains(err.Error(), "--disk-size") {
		t.Errorf("disk-size set by flag: err = %v, want a refusal naming --disk-size", err)
	}
	t.Setenv("AGENTS_SANDBOX_DISK_SIZE", "16G")
	if _, err := PersistSetting(configpaths.Get(), testSlug, testCheckoutSlug, memoryKey, "6144M", false); err != nil {
		t.Errorf("memory with only disk-size's env set: err = %v, want the write", err)
	}
}

// TestPersistSettingRejectsFlagShadow pins that a changed --memory flag refuses
// to write a shadowed value.
func TestPersistSettingRejectsFlagShadow(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	dir, err := PersistSetting(configpaths.Get(), testSlug, testCheckoutSlug, memoryKey, "6144M", true)
	if err == nil {
		t.Fatal("expected an error when the --memory flag supplies memory")
	}
	if !strings.Contains(err.Error(), "memory") {
		t.Errorf("err = %v; want it to name the flag", err)
	}
	if dir != "" {
		t.Errorf("dir = %q; want empty on refusal", dir)
	}
	assertNoConfigWritten(t, configpaths.Get())
}

// TestPersistSettingWritesToOwningLayer pins the success path: the value lands in
// the layer that already sets memory and a resolver re-read yields it.
func TestPersistSettingWritesToOwningLayer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	cp := configpaths.Get()
	owner := cp.UserSlugConfigDir(testSlug)
	writeMemoryConfig(t, owner, "2G")

	dir, err := PersistSetting(cp, testSlug, testCheckoutSlug, memoryKey, "6144M", false)
	if err != nil {
		t.Fatalf("PersistSetting: %v", err)
	}
	if dir != owner {
		t.Errorf("dir = %q; want the owning layer %q", dir, owner)
	}
	if got := resolveMemory(t, testSlug); got != "6144M" {
		t.Errorf("resolved memory = %q; want 6144M", got)
	}
}

// TestPersistSettingOverwritesDifferentlyCasedOwnerKey pins the end-to-end
// Greptile fix: a project config spelling the key `Memory:` already owns it, so
// the raise is written there (in place, keeping the spelling) rather than to the
// lower-precedence user config where the project's `Memory:` would still win.
func TestPersistSettingOverwritesDifferentlyCasedOwnerKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.ProjectConfigDir(), "config.yaml", "Memory: 4G\n")

	dir, err := PersistSetting(cp, testSlug, testCheckoutSlug, memoryKey, "6144M", false)
	if err != nil {
		t.Fatalf("PersistSetting: %v", err)
	}
	if dir != cp.ProjectConfigDir() {
		t.Errorf("dir = %q; want the project config dir %q", dir, cp.ProjectConfigDir())
	}
	if got := resolveMemory(t, testSlug); got != "6144M" {
		t.Errorf("resolved memory = %q; want 6144M (the project `Memory:` replaced)", got)
	}
}

// TestPersistSettingWritesBool pins that the write path carries a non-string
// value: a bool setting is stored as a YAML boolean, not a quoted string.
func TestPersistSettingWritesBool(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED")
	cp := configpaths.Get()

	dir, err := PersistSetting(cp, testSlug, testCheckoutSlug, "memory-autogrow.enabled", true, false)
	if err != nil {
		t.Fatalf("PersistSetting: %v", err)
	}
	if dir != cp.UserSlugConfigDir(testSlug) {
		t.Errorf("dir = %q; want the per-slug user config dir %q", dir, cp.UserSlugConfigDir(testSlug))
	}
	data, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	var parsed map[string]any
	if err := yaml.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("parse config: %v", err)
	}
	autogrow, ok := parsed["memory-autogrow"].(map[string]any)
	if !ok {
		t.Fatalf("memory-autogrow is %T, want a mapping", parsed["memory-autogrow"])
	}
	if enabled, ok := autogrow["enabled"].(bool); !ok || !enabled {
		t.Errorf("memory-autogrow.enabled = %v (%T), want the boolean true", autogrow["enabled"], autogrow["enabled"])
	}
}

// TestPersistSettingDefaultsToUserSlugLayer pins that with no file layer owning
// memory the raise is written to the per-project user config.
func TestPersistSettingDefaultsToUserSlugLayer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	cp := configpaths.Get()

	dir, err := PersistSetting(cp, testSlug, testCheckoutSlug, memoryKey, "8192M", false)
	if err != nil {
		t.Fatalf("PersistSetting: %v", err)
	}
	if dir != cp.UserSlugConfigDir(testSlug) {
		t.Errorf("dir = %q; want the per-slug user config dir %q", dir, cp.UserSlugConfigDir(testSlug))
	}
	if got := resolveMemory(t, testSlug); got != "8192M" {
		t.Errorf("resolved memory = %q; want 8192M", got)
	}
}

// TestPersistSettingWritesToProjectLayer pins that a project config already
// setting memory is the owner written to, so the raise is not shadowed.
func TestPersistSettingWritesToProjectLayer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	cp := configpaths.Get()
	writeMemoryConfig(t, cp.ProjectConfigDir(), "4G")

	dir, err := PersistSetting(cp, testSlug, testCheckoutSlug, memoryKey, "6144M", false)
	if err != nil {
		t.Fatalf("PersistSetting: %v", err)
	}
	if dir != cp.ProjectConfigDir() {
		t.Errorf("dir = %q; want the project config dir %q", dir, cp.ProjectConfigDir())
	}
	if got := resolveMemory(t, testSlug); got != "6144M" {
		t.Errorf("resolved memory = %q; want 6144M", got)
	}
}

// TestPersistSettingWritesPerSlugOverrideWhenGroupOwnsKey pins that a setting
// owned by a shared group layer is written to a per-slug override instead: the
// group file stays untouched and the override outranks it.
func TestPersistSettingWritesPerSlugOverrideWhenGroupOwnsKey(t *testing.T) {
	groupConfigDir := withGroupConfigOwner(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	cp := configpaths.Get()
	const groupConfig = "memory: 4G\n"
	testutil.WriteFile(t, groupConfigDir, "config.yaml", groupConfig)

	dir, err := PersistSetting(cp, testSlug, testCheckoutSlug, memoryKey, "6144M", false)
	if err != nil {
		t.Fatalf("PersistSetting: %v", err)
	}
	if dir != cp.UserSlugConfigDir(testSlug) {
		t.Errorf("dir = %q; want the per-slug override dir %q", dir, cp.UserSlugConfigDir(testSlug))
	}
	got, err := os.ReadFile(filepath.Join(groupConfigDir, "config.yaml"))
	if err != nil {
		t.Fatalf("read group config: %v", err)
	}
	if string(got) != groupConfig {
		t.Errorf("group config.yaml = %q; want it unchanged %q", got, groupConfig)
	}
	if got := resolveMemory(t, testSlug); got != "6144M" {
		t.Errorf("resolved memory = %q; want 6144M", got)
	}
}

// TestPersistSettingOverridesGroupLiteralDottedKey pins that a per-slug
// override of a group-owned literal dotted key is written as a literal dotted
// entry, so viper resolves it ahead of the group's literal key instead of
// shadowing a nested per-slug mapping.
func TestPersistSettingOverridesGroupLiteralDottedKey(t *testing.T) {
	groupConfigDir := withGroupConfigOwner(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED")
	cp := configpaths.Get()
	const groupConfig = "memory-autogrow.enabled: false\n"
	testutil.WriteFile(t, groupConfigDir, "config.yaml", groupConfig)

	dir, err := PersistSetting(cp, testSlug, testCheckoutSlug, autogrowEnabledKey, true, false)
	if err != nil {
		t.Fatalf("PersistSetting: %v", err)
	}
	if dir != cp.UserSlugConfigDir(testSlug) {
		t.Errorf("dir = %q; want the per-slug override dir %q", dir, cp.UserSlugConfigDir(testSlug))
	}
	got, err := os.ReadFile(filepath.Join(groupConfigDir, "config.yaml"))
	if err != nil {
		t.Fatalf("read group config: %v", err)
	}
	if string(got) != groupConfig {
		t.Errorf("group config.yaml = %q; want it unchanged %q", got, groupConfig)
	}
	slugRaw, err := os.ReadFile(filepath.Join(cp.UserSlugConfigDir(testSlug), "config.yaml"))
	if err != nil {
		t.Fatalf("read per-slug config: %v", err)
	}
	if !strings.Contains(string(slugRaw), "memory-autogrow.enabled: true") ||
		strings.Contains(string(slugRaw), "memory-autogrow:") {
		t.Errorf("per-slug override is not a literal dotted entry:\n%s", slugRaw)
	}
	value, ok := viperconfig.SettingValue(cp, testSlug, autogrowEnabledKey)
	if !ok || value != true {
		t.Errorf("%s = %v, %v; want true", autogrowEnabledKey, value, ok)
	}
	resolver, err := viperconfig.NewResolver(nil, cp, testSlug)
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if !resolver.Config().MemoryAutogrow.Enabled {
		t.Error("resolved memory-autogrow.enabled = false; want the persisted true")
	}
}

// TestPersistSettingWritesNestedOverrideForNestedGroupKey pins that a nested
// group-owned key is overridden by a nested per-slug write, so a
// higher-precedence project nested mapping still wins.
func TestPersistSettingWritesNestedOverrideForNestedGroupKey(t *testing.T) {
	const nestedConfig = "memory-autogrow:\n  enabled: false\n"

	t.Run("project nested override added after write wins", func(t *testing.T) {
		groupConfigDir := withGroupConfigOwner(t)
		testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED")
		cp := configpaths.Get()
		testutil.WriteFile(t, groupConfigDir, "config.yaml", nestedConfig)

		dir, err := PersistSetting(cp, testSlug, testCheckoutSlug, autogrowEnabledKey, true, false)
		if err != nil {
			t.Fatalf("PersistSetting: %v", err)
		}
		if dir != cp.UserSlugConfigDir(testSlug) {
			t.Errorf("dir = %q; want the per-slug override dir %q", dir, cp.UserSlugConfigDir(testSlug))
		}
		got, err := os.ReadFile(filepath.Join(groupConfigDir, "config.yaml"))
		if err != nil {
			t.Fatalf("read group config: %v", err)
		}
		if string(got) != nestedConfig {
			t.Errorf("group config.yaml = %q; want it unchanged %q", got, nestedConfig)
		}
		slugRaw, err := os.ReadFile(filepath.Join(cp.UserSlugConfigDir(testSlug), "config.yaml"))
		if err != nil {
			t.Fatalf("read per-slug config: %v", err)
		}
		if want := "memory-autogrow:\n  enabled: true\n"; string(slugRaw) != want {
			t.Errorf("per-slug config = %q, want nested %q", slugRaw, want)
		}
		if !resolvedAutogrowEnabled(t, cp) {
			t.Error("resolved memory-autogrow.enabled = false; want the persisted true")
		}

		testutil.WriteFile(t, cp.ProjectConfigDir(), "config.yaml", nestedConfig)
		if resolvedAutogrowEnabled(t, cp) {
			t.Error("project nested override did not win over the per-slug override")
		}
	})

	t.Run("project nested override set before per-slug write wins", func(t *testing.T) {
		withGroupConfigOwner(t)
		testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED")
		cp := configpaths.Get()
		testutil.WriteFile(t, cp.ProjectConfigDir(), "config.yaml", nestedConfig)
		if err := viperconfig.WriteSetting(
			cp.UserSlugConfigDir(testSlug), autogrowEnabledKey, true,
		); err != nil {
			t.Fatalf("WriteSetting: %v", err)
		}
		if resolvedAutogrowEnabled(t, cp) {
			t.Error("project nested override set before the write did not win")
		}
	})

	t.Run("nested project owner before PersistSetting is written", func(t *testing.T) {
		groupConfigDir := withGroupConfigOwner(t)
		testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED")
		cp := configpaths.Get()
		testutil.WriteFile(t, groupConfigDir, "config.yaml", nestedConfig)
		testutil.WriteFile(t, cp.ProjectConfigDir(), "config.yaml", nestedConfig)

		dir, err := PersistSetting(cp, testSlug, testCheckoutSlug, autogrowEnabledKey, true, false)
		if err != nil {
			t.Fatalf("PersistSetting: %v", err)
		}
		if dir != cp.ProjectConfigDir() {
			t.Errorf("dir = %q; want the project config dir %q", dir, cp.ProjectConfigDir())
		}
		got, err := os.ReadFile(filepath.Join(groupConfigDir, "config.yaml"))
		if err != nil {
			t.Fatalf("read group config: %v", err)
		}
		if string(got) != nestedConfig {
			t.Errorf("group config.yaml = %q; want it unchanged %q", got, nestedConfig)
		}
		if !resolvedAutogrowEnabled(t, cp) {
			t.Error("resolved memory-autogrow.enabled = false; want the project write true")
		}
	})
}

// TestPersistSettingRejectsGroupConfigSymlinkTarget pins that a per-slug
// config.yaml symlink pointing at a group config file cannot make an automatic
// setting raise rewrite the shared group file.
func TestPersistSettingRejectsGroupConfigSymlinkTarget(t *testing.T) {
	groupConfigDir := withGroupConfigOwner(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	cp := configpaths.Get()
	const groupConfig = "memory: 4G\n"
	testutil.WriteFile(t, groupConfigDir, "config.yaml", groupConfig)
	perSlugDir := cp.UserSlugConfigDir(testSlug)
	if err := os.MkdirAll(perSlugDir, 0o750); err != nil {
		t.Fatalf("MkdirAll(%q): %v", perSlugDir, err)
	}
	if err := os.Symlink(
		filepath.Join(groupConfigDir, "config.yaml"),
		filepath.Join(perSlugDir, "config.yaml"),
	); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	if _, err := PersistSetting(cp, testSlug, testCheckoutSlug, memoryKey, "6144M", false); err == nil {
		t.Fatal("PersistSetting succeeded through a symlink to a group config file")
	}
	got, err := os.ReadFile(filepath.Join(groupConfigDir, "config.yaml"))
	if err != nil {
		t.Fatalf("read group config: %v", err)
	}
	if string(got) != groupConfig {
		t.Errorf("group config.yaml = %q; want it unchanged %q", got, groupConfig)
	}
}

// resolvedAutogrowEnabled reports the resolver's memory-autogrow.enabled value.
func resolvedAutogrowEnabled(t *testing.T, cp configpaths.ConfigPaths) bool {
	t.Helper()
	resolver, err := viperconfig.NewResolver(nil, cp, testSlug)
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	return resolver.Config().MemoryAutogrow.Enabled
}

// TestPersistSettingProjectWriteRejectsGroupConfigSymlinkAndRestoresApproval
// pins that a project-owned automatic raise whose project config symlinks to a
// shared group config file is refused before writing, and the project approval
// staged for the write is restored rather than left ahead of the file.
func TestPersistSettingProjectWriteRejectsGroupConfigSymlinkAndRestoresApproval(t *testing.T) {
	groupConfigDir := withGroupConfigOwner(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	cp := configpaths.Get()
	const groupConfig = "memory: 4G\n"
	testutil.WriteFile(t, groupConfigDir, "config.yaml", groupConfig)
	projectDir := cp.ProjectConfigDir()
	requireProjectDir(t, projectDir)
	if err := os.Symlink(
		filepath.Join(groupConfigDir, "config.yaml"),
		filepath.Join(projectDir, "config.yaml"),
	); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	approveProjectLayer(t, cp)

	if _, err := PersistSetting(cp, testSlug, testCheckoutSlug, memoryKey, "6144M", false); err == nil {
		t.Fatal("PersistSetting succeeded through a project config symlink to a group config file")
	} else if !strings.Contains(err.Error(), "group config") {
		t.Errorf("err = %v; want an actionable group-config refusal", err)
	}
	got, err := os.ReadFile(filepath.Join(groupConfigDir, "config.yaml"))
	if err != nil {
		t.Fatalf("read group config: %v", err)
	}
	if string(got) != groupConfig {
		t.Errorf("group config.yaml = %q; want it unchanged %q", got, groupConfig)
	}
	if !projectLayerApproved(t, cp) {
		t.Error("a refused project write left the staged approval in place")
	}
}

// TestPersistSettingRejectsPerSlugDirSymlinkToEmptyGroupConfigDir pins that a
// per-slug config dir symlink into a group dir with no config file is refused
// through the resolved parent, and no config file is created in the group dir.
func TestPersistSettingRejectsPerSlugDirSymlinkToEmptyGroupConfigDir(t *testing.T) {
	groupConfigDir := withGroupConfigOwner(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	cp := configpaths.Get()
	perSlugDir := cp.UserSlugConfigDir(testSlug)
	if err := os.MkdirAll(filepath.Dir(perSlugDir), 0o750); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.Symlink(groupConfigDir, perSlugDir); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	if _, err := PersistSetting(cp, testSlug, testCheckoutSlug, memoryKey, "6144M", false); err == nil {
		t.Fatal("PersistSetting succeeded through a per-slug dir symlink to an empty group config dir")
	} else if !strings.Contains(err.Error(), "group config") {
		t.Errorf("err = %v; want an actionable group-config refusal", err)
	}
	if _, err := os.Stat(filepath.Join(groupConfigDir, "config.yaml")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("group dir config file exists or failed to stat: %v", err)
	}
}

// requireProjectDir creates the project config dir and fails on error.
func requireProjectDir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("MkdirAll(%q): %v", dir, err)
	}
}

// TestPersistSettingStillWritesProjectWhenProjectOverridesGroup pins that a
// project layer setting the key still owns the write even when a group sets it
// too: the project file is edited and the group file is left alone.
func TestPersistSettingStillWritesProjectWhenProjectOverridesGroup(t *testing.T) {
	groupConfigDir := withGroupConfigOwner(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	cp := configpaths.Get()
	const groupConfig = "memory: 4G\n"
	testutil.WriteFile(t, groupConfigDir, "config.yaml", groupConfig)
	testutil.WriteFile(t, cp.ProjectConfigDir(), "config.yaml", "memory: 5G\n")

	dir, err := PersistSetting(cp, testSlug, testCheckoutSlug, memoryKey, "6144M", false)
	if err != nil {
		t.Fatalf("PersistSetting: %v", err)
	}
	if dir != cp.ProjectConfigDir() {
		t.Errorf("dir = %q; want the project config dir %q", dir, cp.ProjectConfigDir())
	}
	got, err := os.ReadFile(filepath.Join(groupConfigDir, "config.yaml"))
	if err != nil {
		t.Fatalf("read group config: %v", err)
	}
	if string(got) != groupConfig {
		t.Errorf("group config.yaml = %q; want it unchanged %q", got, groupConfig)
	}
	if got := resolveMemory(t, testSlug); got != "6144M" {
		t.Errorf("resolved memory = %q; want 6144M", got)
	}
}

// withGroupConfigOwner builds a real-path layout with one project group
// enclosing a project whose workspace-root locator reports the project root.
// Host home and XDG dirs are pinned to temp directories. It returns the group
// config directory.
func withGroupConfigOwner(t *testing.T) (groupConfigDir string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	configpathstest.WithRealConfigPaths(t)
	homePath, err := configpaths.Get().UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	home, err := filepath.EvalSymlinks(homePath)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", homePath, err)
	}
	groupConfigDir = filepath.Join(home, "group", configpaths.ProjectConfigDir)
	projectRoot := filepath.Join(home, "group", "project")
	for _, dir := range []string{groupConfigDir, filepath.Join(projectRoot, configpaths.ProjectConfigDir)} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("MkdirAll(%q): %v", dir, err)
		}
	}
	t.Chdir(projectRoot)
	configpathstest.WithWorkspaceRootLocator(t, func(string) (string, bool) {
		return projectRoot, true
	})
	return groupConfigDir
}

// approveProjectLayer records the project config layer as the user approved it.
func approveProjectLayer(t *testing.T, cp configpaths.ConfigPaths) {
	t.Helper()
	projection, err := projecttrust.Compute(projecttrust.Sources{ProjectConfigDir: cp.ProjectConfigDirAbs()})
	if err != nil {
		t.Fatalf("compute projection: %v", err)
	}
	if err := projecttrust.RecordApproval(testCheckoutSlug, projection); err != nil {
		t.Fatalf("record approval: %v", err)
	}
}

// projectLayerApproved reports whether the current project config layer is the
// approved one.
func projectLayerApproved(t *testing.T, cp configpaths.ConfigPaths) bool {
	t.Helper()
	projection, err := projecttrust.Compute(projecttrust.Sources{ProjectConfigDir: cp.ProjectConfigDirAbs()})
	if err != nil {
		t.Fatalf("compute projection: %v", err)
	}
	approval, _, err := projecttrust.LoadApproval(testCheckoutSlug)
	if err != nil {
		t.Fatalf("load approval: %v", err)
	}
	return projecttrust.Evaluate(projection, approval).Approved
}

// TestPersistSettingKeepsAnApprovedProjectLayerApproved pins that the
// launcher's own raise into the project config does not make the next run ask
// for approval of it.
func TestPersistSettingKeepsAnApprovedProjectLayerApproved(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	cp := configpaths.Get()
	writeMemoryConfig(t, cp.ProjectConfigDir(), "4G")
	approveProjectLayer(t, cp)

	if _, err := PersistSetting(cp, testSlug, testCheckoutSlug, memoryKey, "6144M", false); err != nil {
		t.Fatalf("PersistSetting: %v", err)
	}
	if !projectLayerApproved(t, cp) {
		t.Error("the launcher's own write left the project config needing approval")
	}
}

// TestPersistSettingWritesNothingWhenTheApprovalFails pins that the write and
// its approval are one operation: when the approval cannot be recorded, the
// project config file is not touched.
func TestPersistSettingWritesNothingWhenTheApprovalFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	cp := configpaths.Get()
	writeMemoryConfig(t, cp.ProjectConfigDir(), "4G")
	configFile := filepath.Join(cp.ProjectConfigDir(), "config.yaml")
	before, err := os.ReadFile(configFile)
	if err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, cp.UserStateDir(), "state.yaml", "schema: [not-valid")

	if _, err := PersistSetting(cp, testSlug, testCheckoutSlug, memoryKey, "6144M", false); err == nil {
		t.Fatal("PersistSetting succeeded although the approval could not be recorded")
	}
	after, err := os.ReadFile(configFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Errorf("config.yaml = %q, want it unchanged %q", after, before)
	}
}

// TestPersistSettingRestoresTheApprovalWhenTheWriteFails pins the other half:
// a project config the writer refuses leaves the approval as it was.
func TestPersistSettingRestoresTheApprovalWhenTheWriteFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.ProjectConfigDir(), "config.json5", "{\n  // comment\n  memory: '2G',\n}\n")
	approveProjectLayer(t, cp)

	if _, err := PersistSetting(cp, testSlug, testCheckoutSlug, memoryKey, "8192M", false); err == nil {
		t.Fatal("expected a write error for a non-YAML project config file")
	}
	if !projectLayerApproved(t, cp) {
		t.Error("a failed write left the approval extended by a value the file does not hold")
	}
}

// TestWriteApprovedProjectSettingReturnsTheProbeErrorBeforeApproval pins that a
// pending-write probe failure is returned before the approval is extended: the
// probe must fail before the corrupt approval state is ever read.
func TestWriteApprovedProjectSettingReturnsTheProbeErrorBeforeApproval(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.ProjectConfigDir(), "config.json5", "{}\n")
	stateDir := cp.UserStateDir()
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("mkdir state root: %v", err)
	}
	testutil.WriteFile(t, stateDir, "state.yaml", "{ corrupt: [\n")

	err := writeApprovedProjectSetting(
		cp, testSlug, cp.ProjectConfigDir(), testCheckoutSlug, memoryKey, "6144M",
	)
	if !errors.Is(err, viperconfig.ErrUnsupportedConfigFormat) {
		t.Fatalf("writeApprovedProjectSetting error = %v, want ErrUnsupportedConfigFormat", err)
	}
}

// TestPersistSettingSurfacesWriteFailure pins that a writer refusal (here a
// non-YAML config file the writer cannot edit format-preservingly) is surfaced
// rather than swallowed.
func TestPersistSettingSurfacesWriteFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")
	cp := configpaths.Get()
	dir := cp.UserSlugConfigDir(testSlug)
	const json5 = "{\n  // comment\n  \"memory\": \"2G\",\n}\n"
	testutil.WriteFile(t, dir, "config.json5", json5)

	got, err := PersistSetting(cp, testSlug, testCheckoutSlug, memoryKey, "8192M", false)
	if err == nil {
		t.Fatal("expected a write error for a non-YAML config file")
	}
	if got != "" {
		t.Errorf("dir = %q; want empty on a write failure", got)
	}
	data, readErr := os.ReadFile(filepath.Join(dir, "config.json5"))
	if readErr != nil {
		t.Fatalf("read: %v", readErr)
	}
	if string(data) != json5 {
		t.Errorf("config.json5 changed:\n got %q\nwant %q", data, json5)
	}
}

var errBoom = os.ErrClosed

func writeMemoryConfig(t *testing.T, dir, value string) {
	t.Helper()
	if err := viperconfig.WriteSetting(dir, "memory", value); err != nil {
		t.Fatalf("seed %s: %v", dir, err)
	}
}

func resolveMemory(t *testing.T, slug string) string {
	t.Helper()
	r, err := viperconfig.NewResolver(nil, configpaths.Get(), slug)
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	return r.Config().Memory
}

func assertNoConfigWritten(t *testing.T, cp configpaths.ConfigPaths) {
	t.Helper()
	for _, dir := range []string{cp.UserSlugConfigDir(testSlug), cp.ProjectConfigDir()} {
		if _, err := os.Stat(filepath.Join(dir, "config.yaml")); !os.IsNotExist(err) {
			t.Errorf("config.yaml written in %s; want nothing written", dir)
		}
	}
}

// unresolvableConfigPaths is a ConfigPaths whose per-slug config dir is the
// test's chosen value, standing in for an unresolved config path: a relative or
// empty dir would make PersistSetting write into the process working directory.
type unresolvableConfigPaths struct{ slugDir string }

func (unresolvableConfigPaths) UserConfigDir() string             { return "cfg" }
func (c unresolvableConfigPaths) UserSlugConfigDir(string) string { return c.slugDir }
func (unresolvableConfigPaths) UserCacheDir() string              { return "cache" }
func (unresolvableConfigPaths) UserStateDir() string              { return "state" }
func (unresolvableConfigPaths) UserDataDir() string               { return "data" }
func (unresolvableConfigPaths) UserHomeDir() (string, error)      { return "home", nil }
func (unresolvableConfigPaths) ProjectConfigDir() string          { return ".agents-sandbox" }
func (unresolvableConfigPaths) ProjectConfigDirAbs() string       { return "" }
func (unresolvableConfigPaths) IgnoredWorktreeConfigDir() string  { return "" }
func (unresolvableConfigPaths) WorkspaceRoot() string             { return "" }

func (unresolvableConfigPaths) ProjectDockerfile() string {
	return filepath.Join(".agents-sandbox", "Dockerfile")
}

// TestRequireWritableConfigDir pins the helper's contract directly: an absolute
// dir and the legitimately relative project config base are writable, while an
// empty dir and any other relative dir are rejected, each with its own message
// so a caller can tell an unresolved root from a misresolved one.
func TestRequireWritableConfigDir(t *testing.T) {
	paths := unresolvableConfigPaths{slugDir: "widget-bbb"}
	tests := []struct {
		name    string
		dir     string
		wantErr string
	}{
		{"absolute", "/home/dev/.config/agents-sandbox/widget-bbb", ""},
		{"project config dir", paths.ProjectConfigDir(), ""},
		{"empty", "", "config dir is empty"},
		{"other relative", "widget-bbb", "neither absolute nor the project config dir"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := requireWritableConfigDir(paths, tt.dir)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("requireWritableConfigDir(%q) = %v, want nil", tt.dir, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("requireWritableConfigDir(%q) = nil, want an error", tt.dir)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("requireWritableConfigDir(%q) = %v, want it to contain %q", tt.dir, err, tt.wantErr)
			}
		})
	}
}

// TestPersistSettingRejectsAnUnresolvedConfigDir pins that a config dir which
// did not resolve — empty, or relative and not the project base — is refused
// rather than written into the process working directory (the mutation-sweep
// residue).
func TestPersistSettingRejectsAnUnresolvedConfigDir(t *testing.T) {
	for _, tc := range []struct{ name, slugDir, wantErr string }{
		{"empty", "", "config dir is empty"},
		{"relative", "widget-bbb", "neither absolute nor the project config dir"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Pin the CWD so a write made with the guard removed lands in a temp
			// tree, not the package directory.
			t.Chdir(t.TempDir())
			testutil.UnsetEnv(t, "AGENTS_SANDBOX_MEMORY")

			_, err := PersistSetting(
				unresolvableConfigPaths{slugDir: tc.slugDir}, testSlug, testCheckoutSlug, memoryKey, "8192M", false,
			)
			if err == nil {
				t.Fatal("PersistSetting with an unresolved config dir = nil error, want a rejection")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("PersistSetting error = %v, want the unresolved-dir rejection %q", err, tc.wantErr)
			}
		})
	}
}
