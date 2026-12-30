package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/firstrun"
	"github.com/inoio/agents-sandbox/internal/sandbox/learn"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// copyGateQuestionMark is the marker every confirmed copy-off question must
// carry, so an unrelated confirm never satisfies these tests.
const copyGateQuestionMark = "Set provision-host-config: false in the per-repository agents-sandbox config?"

// enableRawHostCopy turns provision-host-config on in the isolated launcher
// config, mirroring a user who opted the raw host-config copy in on the
// generic user layer. A learning run then asks the copy-off question first.
func enableRawHostCopy(t *testing.T) {
	t.Helper()
	testutil.WriteFile(t, configpaths.Get().UserConfigDir(), "config.yaml", "provision-host-config: true\n")
}

// writtenProvisionValue resolves the provision-host-config value the per-slug
// user config wrote: it owns the key, and the resolution skips the project
// layer, so a test never mistakes a project- or generic-user copy for the
// gate's write.
func writtenProvisionValue(t *testing.T, slug string) (any, bool) {
	t.Helper()
	paths := configpaths.Get()
	dir := paths.UserSlugConfigDir(slug)
	owner, owned := viperconfig.LayerSettingOwner(paths, slug, "provision-host-config")
	if !owned || owner != dir {
		return nil, false
	}
	value, _ := viperconfig.SettingValue(paths, slug, "provision-host-config")
	return value, true
}

// requiresNoCopyQuestion asserts the run asked no copy-off question.
func requiresNoCopyQuestion(t *testing.T, ui *termiotest.Mock) {
	t.Helper()
	if len(ui.ConfirmCalls) != 0 {
		t.Errorf("questions = %q, want no copy-off question", ui.ConfirmCalls)
	}
}

// requireNoLearning pins the session options a run reaches with learning off:
// the flag cleared, and the raw copy still on, which the gate leaves where the
// config resolved it.
func requireNoLearning(t *testing.T, opts options.RunOptions) {
	t.Helper()
	if opts.Learn {
		t.Error("session.Run saw a learning run where the gate kept learning off")
	}
	if opts.ProvisionHostConfig == nil || !*opts.ProvisionHostConfig {
		t.Errorf("session.Run saw ProvisionHostConfig %v, want the pointer to true", opts.ProvisionHostConfig)
	}
}

// confirmsTheCopyGateYes answers the copy-off question yes, so a stray
// confirm fails the test.
func confirmsTheCopyGateYes(t *testing.T, ui *termiotest.Mock) {
	t.Helper()
	ui.ConfirmFn = func(prompt string) bool {
		if !strings.Contains(prompt, copyGateQuestionMark) {
			t.Errorf("unexpected question %q", prompt)
			return false
		}
		return true
	}
}

// stubsNoLearningMenu records whether the first-run menu opened, and answers
// every call with nothing, so a learning-gate refusal is the only way a
// learning run stays off behind it.
func stubsNoLearningMenu(t *testing.T) *bool {
	t.Helper()
	reached := false
	original := firstRunMenu
	firstRunMenu = func(loggerPrompterUI, *options.RunOptions, string, string) (learn.SetupReservation, error) {
		reached = true
		return learn.SetupReservation{}, nil
	}
	t.Cleanup(func() { firstRunMenu = original })
	return &reached
}

// TestRunLearnAsksAndSwitchesTheRawCopyOffOnAYes pins the run-level gate's
// yes: one default-no question, provision-host-config written false at the
// per-slug layer, the learning run kept, and the raw copy off for this run.
func TestRunLearnAsksAndSwitchesTheRawCopyOffOnAYes(t *testing.T) {
	initTestProjectDir(t)
	root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{},
		cmdRun, "--agent", defaultAgentName, "--learn")
	enableRawHostCopy(t)
	ui.IsInteractiveResult = true
	confirmsTheCopyGateYes(t, ui)
	captured := captureSessionRun(t)
	slug := effectiveConfigSlugForTest(t, mustIdentity(t, "."))

	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}

	got := captured()
	if !got.Learn {
		t.Error("the session did not see the learning run")
	}
	if got.ProvisionHostConfig == nil || *got.ProvisionHostConfig {
		t.Error("session.Run saw the raw copy on after the gate's yes")
	}
	if len(ui.ConfirmCalls) != 1 {
		t.Fatalf("questions = %q, want the one copy-off question", ui.ConfirmCalls)
	}
	if value, owned := writtenProvisionValue(t, slug); !owned || value != false {
		t.Errorf("per-slug provision-host-config = %v (owned %v), want false", value, owned)
	}
	wantLine := "Wrote provision-host-config: false to " +
		filepath.Join(configpaths.Get().UserSlugConfigDir(slug), "config.yaml")
	if !containsSubstring(ui.InfoCalls, wantLine) {
		t.Errorf("info lines = %q, want the written-setting line %q", ui.InfoCalls, wantLine)
	}
}

// TestRunLearnKeepsLearningOffOnANo pins that a no keeps learning off for the
// run, leaves the copy on, writes nothing, and returns before the first-run
// menu, which would otherwise re-offer a learning choice and re-ask.
func TestRunLearnKeepsLearningOffOnANo(t *testing.T) {
	initTestProjectDir(t)
	root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{},
		cmdRun, "--agent", defaultAgentName, "--learn")
	enableRawHostCopy(t)
	ui.IsInteractiveResult = true
	ui.ConfirmResult = false
	menuReached := stubsNoLearningMenu(t)
	captured := captureSessionRun(t)
	slug := effectiveConfigSlugForTest(t, mustIdentity(t, "."))

	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}

	requireNoLearning(t, captured())
	if *menuReached {
		t.Error("the refused run must not carry learning into the first-run menu")
	}
	if _, owned := writtenProvisionValue(t, slug); owned {
		t.Error("the no answer must not write the per-slug setting")
	}
	assertWarnContains(t, ui, "provision-host-config stays on deliberately")
	assertWarnContains(t, ui, "agents-sandbox run --agent "+defaultAgentName+" --setup")
}

// TestRunLearnWithoutATerminalIsNotAsked pins that a learning run whose copy
// is on and whose terminal cannot answer keeps learning off without a
// question, so a CI run neither hangs nor rides the copy.
func TestRunLearnWithoutATerminalIsNotAsked(t *testing.T) {
	initTestProjectDir(t)
	root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{},
		cmdRun, "--agent", defaultAgentName, "--learn")
	enableRawHostCopy(t)
	captured := captureSessionRun(t)
	slug := effectiveConfigSlugForTest(t, mustIdentity(t, "."))

	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}

	requireNoLearning(t, captured())
	requiresNoCopyQuestion(t, ui)
	if _, owned := writtenProvisionValue(t, slug); owned {
		t.Error("the non-interactive run must not write the per-slug setting")
	}
	assertWarnContains(t, ui, "cannot be asked")
}

// TestRunLearnUnderYesIsNotAsked pins that --yes does not answer the copy-off
// question: it clears the terminal, so the no branch holds and learning stays
// off.
func TestRunLearnUnderYesIsNotAsked(t *testing.T) {
	initTestProjectDir(t)
	root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{},
		cmdRun, "--agent", defaultAgentName, "--learn", "--yes")
	enableRawHostCopy(t)
	captured := captureSessionRun(t)

	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}

	requireNoLearning(t, captured())
	requiresNoCopyQuestion(t, ui)
	assertWarnContains(t, ui, "cannot be asked")
}

// TestRunLearnPreviewIsNotAsked pins that a preview that cannot start the
// session never asks the copy-off question: a dry run keeps today's no-op.
func TestRunLearnPreviewIsNotAsked(t *testing.T) {
	initTestProjectDir(t)
	root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{},
		cmdRun, "--agent", defaultAgentName, "--learn", "--dry-run")
	enableRawHostCopy(t)
	captured := captureSessionRun(t)

	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}

	got := captured()
	if !got.Learn {
		t.Error("the preview keeps the learning flag the run requested")
	}
	if got.ProvisionHostConfig == nil || !*got.ProvisionHostConfig {
		t.Error("the preview keeps the resolved raw copy")
	}
	requiresNoCopyQuestion(t, ui)
	if _, owned := writtenProvisionValue(t, effectiveConfigSlugForTest(t, mustIdentity(t, "."))); owned {
		t.Error("a preview must not write the per-slug setting")
	}
}

// TestRunLearnServeOnlyIsRefusedBeforeTheGate pins that serve-only learning
// keeps its combination refusal, before any copy question is asked.
func TestRunLearnServeOnlyIsRefusedBeforeTheGate(t *testing.T) {
	initTestProjectDir(t)
	root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{},
		cmdRun, "--agent", defaultAgentName, "--learn", "--serve-only")
	enableRawHostCopy(t)

	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "cannot be combined") {
		t.Fatalf("run error = %v, want the combination refusal", err)
	}
	requiresNoCopyQuestion(t, ui)
}

// TestRunLearnRefusedWhileTheEnvSetsTheRawCopy pins that an environment-set
// copy refuses learning without asking and names the layer: unsetting the
// variable is the way back.
func TestRunLearnRefusedWhileTheEnvSetsTheRawCopy(t *testing.T) {
	initTestProjectDir(t)
	t.Setenv("AGENTS_SANDBOX_PROVISION_HOST_CONFIG", "true")
	root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{},
		cmdRun, "--agent", defaultAgentName, "--learn")
	ui.ConfirmResult = true
	captured := captureSessionRun(t)
	slug := effectiveConfigSlugForTest(t, mustIdentity(t, "."))

	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}

	requireNoLearning(t, captured())
	requiresNoCopyQuestion(t, ui)
	if _, owned := writtenProvisionValue(t, slug); owned {
		t.Error("the layered refusal must not write the per-slug setting")
	}
	assertWarnContains(t, ui, "AGENTS_SANDBOX_PROVISION_HOST_CONFIG environment variable")
}

// TestRunSetupLearningChoiceSwitchesTheRawCopyOffOnAYes pins the menu-level
// gate's yes: after the learning choice, the copy-off question's yes writes
// the per-slug setting, records the decision, and starts the learning run
// with the raw copy off.
func TestRunSetupLearningChoiceSwitchesTheRawCopyOffOnAYes(t *testing.T) {
	initTestProjectDir(t)
	enableLearnMode(t)
	root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--setup")
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		return string(firstrun.ChoiceLearnByUsing), nil
	}
	confirmsTheCopyGateYes(t, ui)
	enableRawHostCopy(t)
	captured := captureSessionRun(t)
	identity := mustIdentity(t, ".")
	slug := effectiveConfigSlugForTest(t, identity)

	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}

	got := captured()
	if !got.Learn {
		t.Error("the confirmed menu choice should start the learning session")
	}
	if got.ProvisionHostConfig == nil || *got.ProvisionHostConfig {
		t.Error("session.Run saw the raw copy on after the gate's yes")
	}
	if value, owned := writtenProvisionValue(t, slug); !owned || value != false {
		t.Errorf("per-slug provision-host-config = %v (owned %v), want false", value, owned)
	}
	record, decided, err := firstrun.ReadFirstRun(slug, defaultAgentName)
	if err != nil || !decided || record.Choice != state.FirstRunLearned {
		t.Errorf("first-run decision = %+v (decided %v, err %v), want the learning choice recorded",
			record, decided, err)
	}
}

// TestRunSetupLearningChoiceRunsPlainOnANoToTheRawCopy pins the menu-level
// gate's no: the choice is not applied at all — no decision, no seed — and the
// run goes on as a plain run with the copy the config resolved.
func TestRunSetupLearningChoiceRunsPlainOnANoToTheRawCopy(t *testing.T) {
	initTestProjectDir(t)
	enableLearnMode(t)
	root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--setup")
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		return string(firstrun.ChoiceLearnByUsing), nil
	}
	ui.ConfirmResult = false
	captured := captureSessionRun(t)
	enableRawHostCopy(t)
	identity := mustIdentity(t, ".")
	slug := effectiveConfigSlugForTest(t, identity)

	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}

	requireNoLearning(t, captured())
	if _, decided, err := firstrun.ReadFirstRun(slug, defaultAgentName); err != nil || decided {
		t.Errorf("first-run decision = decided %v, err %v, want nothing recorded", decided, err)
	}
	if _, owned := writtenProvisionValue(t, slug); owned {
		t.Error("the no answer must not write the per-slug setting")
	}
	assertWarnContains(t, ui, "provision-host-config stays on deliberately")
	assertWarnContains(t, ui, "agents-sandbox run --agent "+defaultAgentName+" --setup")
}

// TestRunSetupLearningChoiceRefusedWhileTheProjectOwnsTheRawCopy pins that a
// project-owned copy refuses the menu's learning choice without asking and
// names the layer: `config harden` stays the deliberate channel there.
func TestRunSetupLearningChoiceRefusedWhileTheProjectOwnsTheRawCopy(t *testing.T) {
	initTestProjectDir(t)
	root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--setup")
	enableLearnMode(t)
	testutil.WriteFile(t, configpaths.Get().ProjectConfigDir(), "config.yaml", "provision-host-config: true\n")
	approveProjectConfig(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		return string(firstrun.ChoiceLearnByUsing), nil
	}
	captured := captureSessionRun(t)
	identity := mustIdentity(t, ".")
	slug := effectiveConfigSlugForTest(t, identity)

	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}

	requireNoLearning(t, captured())
	requiresNoCopyQuestion(t, ui)
	if _, decided, err := firstrun.ReadFirstRun(slug, defaultAgentName); err != nil || decided {
		t.Errorf("first-run decision = decided %v, err %v, want nothing recorded", decided, err)
	}
	if _, owned := writtenProvisionValue(t, slug); owned {
		t.Error("the layered refusal must not write the per-slug setting")
	}
	assertWarnContains(t, ui, "provision-host-config is set in the project config")
}

// TestRunContinuedSessionAsksAboutTheRawCopy pins the resume entry: the
// continue answer turns learning on, so the run-level gate asks about the raw
// copy; a yes keeps the session riding.
func TestRunContinuedSessionAsksAboutTheRawCopy(t *testing.T) {
	initTestProjectDir(t)
	root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--agent", "codex")
	enableLearnMode(t)
	enableRawHostCopy(t)
	stubFirstRunMenu(t)
	stubOfferUnfinishedLearn(t, true)
	ui.IsInteractiveResult = true
	confirmsTheCopyGateYes(t, ui)
	captured := captureSessionRun(t)
	slug := effectiveConfigSlugForTest(t, mustIdentity(t, "."))

	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}

	got := captured()
	if !got.Learn {
		t.Error("the continued session should survive the gate's yes")
	}
	if got.ProvisionHostConfig == nil || *got.ProvisionHostConfig {
		t.Error("the continued session should ride with the raw copy off")
	}
	if value, owned := writtenProvisionValue(t, slug); !owned || value != false {
		t.Errorf("per-slug provision-host-config = %v (owned %v), want false", value, owned)
	}
}

// TestRunContinuedSessionStaysOffOnANoToTheRawCopy pins the resume entry's
// no: learning stays off and the pending-session pointer names the review
// first, since a pending record keeps --setup from reopening.
func TestRunContinuedSessionStaysOffOnANoToTheRawCopy(t *testing.T) {
	initTestProjectDir(t)
	root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--agent", "codex")
	enableLearnMode(t)
	enableRawHostCopy(t)
	stubFirstRunMenu(t)
	stubOfferUnfinishedLearn(t, true)
	key := state.Key{Slug: mustIdentity(t, ".").CheckoutSlug, Agent: "codex"}
	seedLearnState(t, key, state.LearnSession{HomeVolume: "vol-continued"})
	ui.IsInteractiveResult = true
	ui.ConfirmResult = false
	captured := captureSessionRun(t)

	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}

	requireNoLearning(t, captured())
	assertWarnContains(t, ui, "config learn --agent codex")
	assertWarnContains(t, ui, "provision-host-config stays on deliberately")
}

// TestRunFirstRunMenuChoiceAsksAboutTheRawCopy pins the first-run entry: the
// menu's learning choice reaches the gate, which asks while the copy is on,
// and a yes lets the session start on the switched-off copy.
func TestRunFirstRunMenuChoiceAsksAboutTheRawCopy(t *testing.T) {
	initTestProjectDir(t)
	enableLearnMode(t)
	root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		return string(firstrun.ChoiceLearnByUsing), nil
	}
	confirmsTheCopyGateYes(t, ui)
	enableRawHostCopy(t)
	captured := captureSessionRun(t)
	slug := effectiveConfigSlugForTest(t, mustIdentity(t, "."))

	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}

	if !captured().Learn {
		t.Error("the gate's yes should let the menu choice start the learning session")
	}
	if value, owned := writtenProvisionValue(t, slug); !owned || value != false {
		t.Errorf("per-slug provision-host-config = %v (owned %v), want false", value, owned)
	}
}

// TestRunPlainRunKeepsTheRawCopyOnAndAsksNothing pins that a run that does
// not ask for learning is never asked about the raw copy: its copy stays the
// one the config resolved, and nothing is written.
func TestRunPlainRunKeepsTheRawCopyOnAndAsksNothing(t *testing.T) {
	initTestProjectDir(t)
	root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun)
	enableRawHostCopy(t)
	ui.IsInteractiveResult = true
	slug := effectiveConfigSlugForTest(t, mustIdentity(t, "."))

	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}

	requiresNoCopyQuestion(t, ui)
	if _, owned := writtenProvisionValue(t, slug); owned {
		t.Error("a plain run must not write the per-slug setting")
	}
}
