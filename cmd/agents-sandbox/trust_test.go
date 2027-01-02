package main

import (
	"bytes"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/spf13/cobra"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/configread"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/projecttrust"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
	"github.com/inoio/agents-sandbox/internal/upgrade"
	launcherconfig "github.com/inoio/agents-sandbox/internal/viperconfig"
)

// earlyActingProjectConfig sets every key that acts before PrepareSandbox runs.
const earlyActingProjectConfig = "yes: true\nquiet: true\nlog-level: error\n" +
	"upgrade:\n  mode: auto\n  channel: canary\nauto-prune-age: 1h\n"

// writeProjectConfig writes the project layer's launcher config file.
func writeProjectConfig(t *testing.T, content string) {
	t.Helper()
	dir := configpaths.Get().ProjectConfigDir()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// gateFixture runs the gate for the named command of a real root command.
type gateFixture struct {
	root *cobra.Command
	ui   *termiotest.Mock
}

func newGateFixture(t *testing.T) gateFixture {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	return gateFixture{root: buildRootCmd(ui), ui: ui}
}

func (f gateFixture) gate(t *testing.T, args ...string) error {
	t.Helper()
	cmd, flags, err := f.root.Find(args)
	if err != nil {
		t.Fatalf("find %v: %v", args, err)
	}
	if err := cmd.ParseFlags(flags); err != nil {
		t.Fatalf("parse flags %v: %v", flags, err)
	}
	identity, err := resolveIdentity(".")
	if err != nil {
		t.Fatalf("resolve identity: %v", err)
	}
	return gateProjectConfig(cmd, f.ui, identity, configpaths.Get)
}

func projectLayerInEffect() bool {
	return configpaths.Get().ProjectConfigDir() != ""
}

func approvalRecorded(t *testing.T) bool {
	t.Helper()
	identity, err := resolveIdentity(".")
	if err != nil {
		t.Fatal(err)
	}
	_, found, err := projecttrust.LoadApproval(identity.CheckoutSlug)
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// TestCommandAppliesProjectConfigNamesTheRunAndBuildCommands walks the real
// command tree, so a new command is classified on purpose: only the commands
// that turn project input into VM or image state ask for approval.
func TestCommandAppliesProjectConfigNamesTheRunAndBuildCommands(t *testing.T) {
	want := []string{
		"agents-sandbox", "agents-sandbox build", "agents-sandbox image build", "agents-sandbox run",
		"agents-sandbox sandbox run", "agents-sandbox sandbox shell", "agents-sandbox shell",
	}
	var got []string
	var walk func(*cobra.Command)
	walk = func(cmd *cobra.Command) {
		if commandAppliesProjectConfig(cmd) {
			got = append(got, cmd.CommandPath())
		}
		for _, child := range cmd.Commands() {
			walk(child)
		}
	}
	walk(buildRootCmd(&termiotest.Mock{}))
	slices.Sort(got)
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("commands asking for approval = %q, want %q (-want +got):\n%s", got, want, diff)
	}
}

func TestGateUsesAnApprovedProjectLayerSilently(t *testing.T) {
	f := newGateFixture(t)
	writeProjectConfig(t, "memory: 8G\n")
	approveProjectConfig(t)
	f.ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("prompted for an approved project config")
		return "", nil
	}

	if err := f.gate(t, cmdRun); err != nil {
		t.Fatalf("gate: %v", err)
	}
	if !projectLayerInEffect() || len(f.ui.WarnCalls) != 0 {
		t.Errorf("approved layer: in effect %v, warnings %q; want in effect and silent",
			projectLayerInEffect(), f.ui.WarnCalls)
	}
}

func TestGateApprovesAChangedLayerInteractively(t *testing.T) {
	f := newGateFixture(t)
	writeProjectConfig(t, "memory: 8G\n")
	f.ui.IsInteractiveResult = true
	f.ui.SetAssumeYes(true)
	prompted := false
	f.ui.SelectFn = func(message string, _ []termio.Choice, _ string) (string, error) {
		prompted = true
		if !strings.Contains(message, `+ memory: "8G"`) {
			t.Errorf("prompt %q does not show the change", message)
		}
		return "a", nil
	}

	if err := f.gate(t, cmdRun, "--yes"); err != nil {
		t.Fatalf("gate: %v", err)
	}
	if !prompted {
		t.Fatal("--yes answered the approval prompt")
	}
	if !projectLayerInEffect() || !approvalRecorded(t) {
		t.Error("an approved change is not in effect or not recorded")
	}
}

// TestGateFirstApprovalNamesNewConfiguration pins the first-run wording end to
// end: a checkout with nothing approved is asked to accept new configuration,
// not told the project config changed since a previous approval.
func TestGateFirstApprovalNamesNewConfiguration(t *testing.T) {
	f := newGateFixture(t)
	writeProjectConfig(t, "memory: 8G\n")
	f.ui.IsInteractiveResult = true
	var prompt string
	f.ui.SelectFn = func(message string, _ []termio.Choice, _ string) (string, error) {
		prompt = message
		return "a", nil
	}

	if err := f.gate(t, cmdRun); err != nil {
		t.Fatalf("gate: %v", err)
	}
	if !strings.Contains(prompt, "new configuration") {
		t.Errorf("first-run prompt %q does not name the new configuration", prompt)
	}
	if strings.Contains(prompt, "changed since you last approved") {
		t.Errorf("first-run prompt %q reads as a change", prompt)
	}
}

func TestGateDeclinedChangeAborts(t *testing.T) {
	f := newGateFixture(t)
	writeProjectConfig(t, "memory: 8G\n")
	f.ui.IsInteractiveResult = true
	f.ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return "q", nil }

	err := f.gate(t, cmdShell)
	if !errors.Is(err, projecttrust.ErrDeclined) || !errors.Is(err, termio.ErrCancelled) {
		t.Fatalf("gate = %v, want a declined cancellation", err)
	}
	if approvalRecorded(t) {
		t.Error("a declined change was recorded")
	}
}

func TestGateRefusesAChangedLayerWithoutATerminal(t *testing.T) {
	f := newGateFixture(t)
	writeProjectConfig(t, "memory: 8G\n")

	for _, args := range [][]string{{cmdRun}, {cmdRun, "--serve-only"}, {cmdImage, cmdBuild}} {
		if err := f.gate(t, args...); !errors.Is(err, projecttrust.ErrApprovalRequired) {
			t.Errorf("gate %v = %v, want ErrApprovalRequired", args, err)
		}
	}
	if approvalRecorded(t) {
		t.Error("a refused change was recorded")
	}
}

// TestGateDryRunReportsWithoutPromptingOrRecording pins the preview: it shows
// that approval is needed, never asks or writes, and previews without the layer.
func TestGateDryRunReportsWithoutPromptingOrRecording(t *testing.T) {
	f := newGateFixture(t)
	writeProjectConfig(t, "memory: 8G\n")
	f.ui.IsInteractiveResult = true
	f.ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("a dry run prompted")
		return "", nil
	}

	if err := f.gate(t, cmdRun, "--dry-run"); err != nil {
		t.Fatalf("gate: %v", err)
	}
	if projectLayerInEffect() || approvalRecorded(t) {
		t.Error("a dry run used or recorded the unapproved layer")
	}
	if !strings.Contains(strings.Join(f.ui.WarnCalls, "\n"), `+ memory: "8G"`) {
		t.Errorf("warnings %q do not report the change", f.ui.WarnCalls)
	}
}

// TestGateOtherCommandsIgnoreAChangedLayer pins that a command that does not
// apply the project config runs without it after one warning, and that none of
// the keys acting before PrepareSandbox reach it.
func TestGateOtherCommandsIgnoreAChangedLayer(t *testing.T) {
	f := newGateFixture(t)
	writeProjectConfig(t, earlyActingProjectConfig)
	defaults, err := launcherconfig.NewResolver(nil, configpaths.WithoutProjectLayer(configpaths.Get()), "")
	if err != nil {
		t.Fatal(err)
	}

	if err := f.gate(t, cmdConfig, cmdPaths); err != nil {
		t.Fatalf("gate: %v", err)
	}
	if projectLayerInEffect() || len(f.ui.WarnCalls) != 1 {
		t.Fatalf("ignored layer: in effect %v, warnings %q; want excluded with one warning",
			projectLayerInEffect(), f.ui.WarnCalls)
	}
	r, err := launcherconfig.NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatal(err)
	}
	if r.Yes() || r.Quiet() || r.LogLevel() != defaults.LogLevel() ||
		r.UpgradeMode() != defaults.UpgradeMode() || r.UpgradeChannel() == upgrade.ChannelCanary ||
		r.AutoPruneAge() == time.Hour {
		t.Errorf("an unapproved project key took effect: %+v", r.Config())
	}
}

// TestGateConfigPathsWarningNamesTheConfigFileOnce pins F5: the flat warning a
// command that ignores an unapproved layer prints lists the project config file
// once, not once per projected role.
func TestGateConfigPathsWarningNamesTheConfigFileOnce(t *testing.T) {
	f := newGateFixture(t)
	writeProjectConfig(t, "memory: 8G\n")

	if err := f.gate(t, cmdConfig, cmdPaths); err != nil {
		t.Fatalf("gate: %v", err)
	}
	path := filepath.Join(configpaths.Get().ProjectConfigDir(), "config.yaml")
	warning := strings.Join(f.ui.WarnCalls, "\n")
	if got := strings.Count(warning, path); got != 1 {
		t.Errorf("warning names %q %d times, want once:\n%s", path, got, warning)
	}
}

// TestGateDecidesAfreshForEachCommand pins that an earlier exclusion does not
// outlive its command: after approval, the next command uses the layer.
func TestGateDecidesAfreshForEachCommand(t *testing.T) {
	f := newGateFixture(t)
	writeProjectConfig(t, "memory: 8G\n")
	if err := f.gate(t, cmdConfig, cmdPaths); err != nil || projectLayerInEffect() {
		t.Fatalf("first gate: err %v, in effect %v; want excluded", err, projectLayerInEffect())
	}
	approveProjectConfig(t)
	if err := f.gate(t, cmdConfig, cmdPaths); err != nil || !projectLayerInEffect() {
		t.Errorf("second gate: err %v, in effect %v; want the approved layer", err, projectLayerInEffect())
	}
}

func TestGateReportsAnUnreadableProjectConfig(t *testing.T) {
	f := newGateFixture(t)
	writeProjectConfig(t, "memory: [unclosed\n")
	if err := f.gate(t, cmdRun); err == nil || !strings.Contains(err.Error(), "config.yaml") {
		t.Errorf("gate = %v, want the project config's parse error", err)
	}
}

// TestExecuteRestoresThePathFactory pins that the gate's decision does not
// outlive the command it was made for.
func TestExecuteRestoresThePathFactory(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	writeProjectConfig(t, "memory: 8G\n")
	ui := &termiotest.Mock{}
	if err := execute([]string{cmdConfig, cmdPaths}, ui); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if !projectLayerInEffect() {
		t.Error("the exclusion outlived the command")
	}
}

// TestExecuteStopsOnAGateError pins that a command does not run when the gate
// refuses: a run without a terminal never reaches the runtime.
func TestExecuteStopsOnAGateError(t *testing.T) {
	cmd, _ := setupCommandFixtures(t, cmdRun)
	writeProjectConfig(t, "memory: 8G\n")
	if err := cmd.Execute(); !errors.Is(err, projecttrust.ErrApprovalRequired) {
		t.Errorf("run = %v, want the gate's ErrApprovalRequired", err)
	}
}

// TestAllAgentConfigDirNamesCoversEveryAgent pins that the gate reads the
// project config dirs of every registered agent, not only the selected one.
func TestAllAgentConfigDirNamesCoversEveryAgent(t *testing.T) {
	names := allAgentConfigDirNames()
	for _, name := range agent.Names() {
		profile, _ := agent.Lookup(name)
		if !slices.Contains(names, profile.ConfigDirName()) {
			t.Errorf("config dir names %q miss agent %s's %q", names, name, profile.ConfigDirName())
		}
	}
}

// TestGateGuardsTheReadsOfAnApprovedLayer pins that an approved layer, whether
// recorded before or approved now, is read only as approved: a change or a
// deletion after the gate is refused by the command's own config read.
func TestGateGuardsTheReadsOfAnApprovedLayer(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prepare func(*testing.T, gateFixture)
	}{
		{"recorded approval", func(t *testing.T, _ gateFixture) { approveProjectConfig(t) }},
		{"approved now", func(_ *testing.T, f gateFixture) {
			f.ui.IsInteractiveResult = true
			f.ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return "a", nil }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGateFixture(t)
			t.Cleanup(projectguard.Install(nil, nil))
			writeProjectConfig(t, "memory: 8G\n")
			tc.prepare(t, f)
			if err := f.gate(t, cmdRun); err != nil {
				t.Fatalf("gate: %v", err)
			}
			writeProjectConfig(t, "memory: 8G\nyes: true\n")
			if _, err := launcherconfig.NewResolver(
				nil,
				configpaths.Get(),
				"",
			); !errors.Is(
				err,
				projectguard.ErrNotApproved,
			) {
				t.Errorf("NewResolver after a change = %v, want ErrNotApproved", err)
			}
			if err := os.Remove(filepath.Join(configpaths.Get().ProjectConfigDir(), "config.yaml")); err != nil {
				t.Fatal(err)
			}
			_, err := launcherconfig.NewResolver(nil, configpaths.Get(), "")
			if !errors.Is(err, projectguard.ErrNotApproved) {
				t.Errorf("NewResolver after a deletion = %v, want ErrNotApproved", err)
			}
		})
	}
}

// newGroupGateFixture builds a real-path workspace under a project group and
// returns the gate fixture plus the group's config dir.
func newGroupGateFixture(t *testing.T) (gateFixture, string) {
	t.Helper()
	homeDir := t.TempDir()
	for _, name := range []string{"XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME"} {
		t.Setenv(name, t.TempDir())
	}
	t.Setenv("HOME", homeDir)
	home, err := filepath.EvalSymlinks(homeDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	configpathstest.WithRealConfigPaths(t)
	groupRoot := filepath.Join(home, "group")
	groupConfig := filepath.Join(groupRoot, configpaths.ProjectConfigDir)
	projectRoot := filepath.Join(groupRoot, "proj")
	if err := os.MkdirAll(groupConfig, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(projectRoot, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(groupConfig, configpaths.EnvFileName),
		[]byte("GROUP=1\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	t.Chdir(projectRoot)
	configpathstest.WithWorkspaceRootLocator(t, func(string) (string, bool) { return projectRoot, true })
	ui := &termiotest.Mock{}
	return gateFixture{root: buildRootCmd(ui), ui: ui}, groupConfig
}

func groupDirsInEffect() []string {
	var dirs []string
	for _, scope := range configpaths.ConfigScopesWithGroups(configpaths.Get(), "") {
		if scope.Kind == configpaths.ScopeGroup {
			dirs = append(dirs, scope.Dir)
		}
	}
	return dirs
}

func groupApprovalRecorded(t *testing.T, groupDir string) bool {
	t.Helper()
	_, found, err := projecttrust.LoadGroupApprovals(groupDir, configpaths.Get().WorkspaceRoot())
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestGateApprovesGroupInteractivelyAndUsesItSilentlyAfter(t *testing.T) {
	f, groupConfig := newGroupGateFixture(t)
	f.ui.IsInteractiveResult = true
	var prompt string
	f.ui.SelectFn = func(message string, _ []termio.Choice, _ string) (string, error) {
		prompt = message
		return "a", nil
	}

	if err := f.gate(t, cmdRun); err != nil {
		t.Fatalf("gate: %v", err)
	}
	for _, want := range []string{groupConfig, "project group config", "GROUP=1"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("group approval prompt %q missing %q", prompt, want)
		}
	}
	if !groupApprovalRecorded(t, groupConfig) || !slices.Equal(groupDirsInEffect(), []string{groupConfig}) {
		t.Errorf("approved group not recorded or in effect: recorded %v, dirs %v",
			groupApprovalRecorded(t, groupConfig), groupDirsInEffect())
	}
	f.ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("prompted for an approved group")
		return "", nil
	}
	if err := f.gate(t, cmdRun); err != nil {
		t.Fatalf("second gate: %v", err)
	}
}

// TestGateApprovesGroupLauncherConfigAndReapprovesOnChange pins that a group's
// launcher config takes part in group approval: an interactive applying gate
// records it, a change is refused without a terminal, and an interactive
// re-approval records the new projection.
func TestGateApprovesGroupLauncherConfigAndReapprovesOnChange(t *testing.T) {
	f, groupConfig := newGroupGateFixture(t)
	t.Cleanup(projectguard.Install(nil, nil))
	writeGroupConfig := func(content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(groupConfig, "config.yaml"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeGroupConfig("cpus: 4\n")
	f.ui.IsInteractiveResult = true
	f.ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return "a", nil }

	if err := f.gate(t, cmdRun); err != nil {
		t.Fatalf("gate: %v", err)
	}
	recorded := groupApprovalRecorded(t, groupConfig)
	if !recorded || !slices.Contains(groupDirsInEffect(), groupConfig) {
		t.Fatalf("approved group not recorded or in effect: recorded %v, dirs %v",
			recorded, groupDirsInEffect())
	}
	firstProjection := mustGroupProjection(t, groupConfig)
	firstApproval, found, err := projecttrust.LoadGroupApprovals(groupConfig, configpaths.Get().WorkspaceRoot())
	if err != nil || !found {
		t.Fatalf("load group approval: found %v, err %v", found, err)
	}
	if !projecttrust.Evaluate(firstProjection, firstApproval).Approved {
		t.Error("recorded approval does not match the cpus: 4 projection")
	}

	writeGroupConfig("cpus: 6\n")
	secondProjection := mustGroupProjection(t, groupConfig)
	if projecttrust.Evaluate(secondProjection, firstApproval).Approved {
		t.Fatal("the cpus: 6 config matched the cpus: 4 approval")
	}
	f.ui.IsInteractiveResult = false
	if err := f.gate(t, cmdRun); !errors.Is(err, projecttrust.ErrGroupApprovalRequired) {
		t.Fatalf("gate after change without terminal = %v, want ErrGroupApprovalRequired", err)
	}
	if approval, _, err := projecttrust.LoadGroupApprovals(groupConfig, configpaths.Get().WorkspaceRoot()); err != nil {
		t.Fatal(err)
	} else if diff := cmp.Diff(firstApproval, approval); diff != "" {
		t.Errorf("a refused change altered the recorded approval (-want +got):\n%s", diff)
	}

	f.ui.IsInteractiveResult = true
	prompted := false
	f.ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		prompted = true
		return "a", nil
	}
	if err := f.gate(t, cmdRun); err != nil {
		t.Fatalf("re-approval gate: %v", err)
	}
	if !prompted {
		t.Error("re-approval did not prompt")
	}
	newApproval, found, err := projecttrust.LoadGroupApprovals(groupConfig, configpaths.Get().WorkspaceRoot())
	if err != nil || !found {
		t.Fatalf("load new group approval: found %v, err %v", found, err)
	}
	if !projecttrust.Evaluate(secondProjection, newApproval).Approved {
		t.Error("re-approval did not record the new projection")
	}
}

// TestGateApprovesGroupAgentConfigAndReapprovesOnChange pins that a group's
// agent config tree takes part in group approval: an interactive applying gate
// records it, a change is refused without a terminal, and an interactive
// re-approval records the new projection.
func TestGateApprovesGroupAgentConfigAndReapprovesOnChange(t *testing.T) {
	f, groupConfig := newGroupGateFixture(t)
	t.Cleanup(projectguard.Install(nil, nil))
	writeAgentConfig := func(content string) {
		t.Helper()
		dir := filepath.Join(groupConfig, "opencode2")
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "opencode-model.json"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeAgentConfig(`{"model":"x"}` + "\n")
	f.ui.IsInteractiveResult = true
	f.ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return "a", nil }

	if err := f.gate(t, cmdRun); err != nil {
		t.Fatalf("gate: %v", err)
	}
	recorded := groupApprovalRecorded(t, groupConfig)
	if !recorded || !slices.Contains(groupDirsInEffect(), groupConfig) {
		t.Fatalf("approved group not recorded or in effect: recorded %v, dirs %v",
			recorded, groupDirsInEffect())
	}
	firstProjection := mustGroupProjection(t, groupConfig)
	firstApproval, found, err := projecttrust.LoadGroupApprovals(groupConfig, configpaths.Get().WorkspaceRoot())
	if err != nil || !found {
		t.Fatalf("load group approval: found %v, err %v", found, err)
	}
	if !projecttrust.Evaluate(firstProjection, firstApproval).Approved {
		t.Error("recorded approval does not match the agent config projection")
	}

	writeAgentConfig(`{"model":"other"}` + "\n")
	secondProjection := mustGroupProjection(t, groupConfig)
	if projecttrust.Evaluate(secondProjection, firstApproval).Approved {
		t.Fatal("the changed agent config matched the earlier approval")
	}
	f.ui.IsInteractiveResult = false
	if err := f.gate(t, cmdRun); !errors.Is(err, projecttrust.ErrGroupApprovalRequired) {
		t.Fatalf("gate after agent config change without terminal = %v, want ErrGroupApprovalRequired", err)
	}
	if approval, _, err := projecttrust.LoadGroupApprovals(groupConfig, configpaths.Get().WorkspaceRoot()); err != nil {
		t.Fatal(err)
	} else if diff := cmp.Diff(firstApproval, approval); diff != "" {
		t.Errorf("a refused change altered the recorded approval (-want +got):\n%s", diff)
	}

	f.ui.IsInteractiveResult = true
	prompted := false
	f.ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		prompted = true
		return "a", nil
	}
	if err := f.gate(t, cmdRun); err != nil {
		t.Fatalf("re-approval gate: %v", err)
	}
	if !prompted {
		t.Error("re-approval did not prompt")
	}
	newApproval, found, err := projecttrust.LoadGroupApprovals(groupConfig, configpaths.Get().WorkspaceRoot())
	if err != nil || !found {
		t.Fatalf("load new group approval: found %v, err %v", found, err)
	}
	if !projecttrust.Evaluate(secondProjection, newApproval).Approved {
		t.Error("re-approval did not record the new projection")
	}
}

func TestGateRefusesUnapprovedGroupWithoutTerminal(t *testing.T) {
	f, groupConfig := newGroupGateFixture(t)

	err := f.gate(t, cmdRun)
	if !errors.Is(err, projecttrust.ErrGroupApprovalRequired) {
		t.Fatalf("gate = %v, want ErrGroupApprovalRequired", err)
	}
	if groupApprovalRecorded(t, groupConfig) {
		t.Error("a refused group was recorded")
	}
}

func TestGateDryRunReportsUnapprovedGroupAndLeavesItOut(t *testing.T) {
	f, groupConfig := newGroupGateFixture(t)
	f.ui.IsInteractiveResult = true
	f.ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("a dry run prompted for a group")
		return "", nil
	}

	if err := f.gate(t, cmdRun, "--dry-run"); err != nil {
		t.Fatalf("gate: %v", err)
	}
	if groupApprovalRecorded(t, groupConfig) || len(groupDirsInEffect()) != 0 {
		t.Error("a dry run recorded or used an unapproved group")
	}
	warning := strings.Join(f.ui.WarnCalls, "\n")
	if !strings.Contains(warning, groupConfig) || !strings.Contains(warning, "preview leaves it out") {
		t.Errorf("group preview warning %q does not report the group change", warning)
	}
}

func groupGateFileBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func requireGroupFileUnchanged(t *testing.T, path, label string, want []byte) {
	t.Helper()
	if got := groupGateFileBytes(t, path); !bytes.Equal(want, got) {
		t.Errorf("%s bytes changed: before %q after %q", label, want, got)
	}
}

// TestGateApprovesGroupHomeManifestAndReapprovesOnChange pins that a group's
// home: manifest and its guest-writable group-local and workspace-root sources
// take part in group approval: an interactive applying gate records them, a
// source or manifest change requires re-approval, a non-interactive gate refuses
// without altering the approval, and group files stay unchanged.
func TestGateApprovesGroupHomeManifestAndReapprovesOnChange(t *testing.T) {
	f, groupConfig := newGroupGateFixture(t)
	t.Cleanup(projectguard.Install(nil, nil))
	workspaceRoot := configpaths.Get().WorkspaceRoot()
	groupConfigPath := filepath.Join(groupConfig, "config.yaml")
	groupSource := filepath.Join(groupConfig, "group-home.txt")
	workspaceSource := filepath.Join(workspaceRoot, "workspace-home.txt")
	testutil.WriteFile(t, groupConfig, "group-home.txt", "group-home-v1\n")
	testutil.WriteFile(t, workspaceRoot, "workspace-home.txt", "workspace-home-v1\n")
	writeManifest := func(extra map[string]any) {
		t.Helper()
		home := map[string]any{
			".group-home.txt":     "group-home.txt",
			".workspace-home.txt": workspaceSource,
		}
		maps.Copy(home, extra)
		testutil.WriteYAML(t, groupConfig, "config.yaml", map[string]any{"home": home})
	}
	writeManifest(nil)
	initialConfigBytes := groupGateFileBytes(t, groupConfigPath)
	initialGroupSourceBytes := groupGateFileBytes(t, groupSource)
	initialWorkspaceSourceBytes := groupGateFileBytes(t, workspaceSource)
	f.ui.IsInteractiveResult = true
	f.ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return "a", nil }

	if err := f.gate(t, cmdRun); err != nil {
		t.Fatalf("gate: %v", err)
	}
	recorded := groupApprovalRecorded(t, groupConfig)
	if !recorded || !slices.Contains(groupDirsInEffect(), groupConfig) {
		t.Fatalf(
			"approved group home not recorded or in effect: recorded %v, dirs %v",
			recorded,
			groupDirsInEffect(),
		)
	}
	firstProjection := mustGroupProjection(t, groupConfig)
	firstApproval, found, err := projecttrust.LoadGroupApprovals(groupConfig, workspaceRoot)
	if err != nil || !found {
		t.Fatalf("load group approval: found %v, err %v", found, err)
	}
	if !projecttrust.Evaluate(firstProjection, firstApproval).Approved {
		t.Error("recorded approval does not match the group home projection")
	}
	requireGroupFileUnchanged(t, groupConfigPath, "group config", initialConfigBytes)
	requireGroupFileUnchanged(t, groupSource, "group source", initialGroupSourceBytes)
	requireGroupFileUnchanged(t, workspaceSource, "workspace source", initialWorkspaceSourceBytes)

	testutil.WriteFile(t, groupConfig, "group-home.txt", "group-home-v2\n")
	groupSourceProjection := mustGroupProjection(t, groupConfig)
	if projecttrust.Evaluate(groupSourceProjection, firstApproval).Approved {
		t.Fatal("the changed group-local source matched the earlier approval")
	}
	testutil.WriteFile(t, workspaceRoot, "workspace-home.txt", "workspace-home-v2\n")
	workspaceSourceProjection := mustGroupProjection(t, groupConfig)
	if workspaceSourceProjection.Digest() == groupSourceProjection.Digest() {
		t.Error("the workspace-root source change did not change the group projection")
	}
	if projecttrust.Evaluate(workspaceSourceProjection, firstApproval).Approved {
		t.Fatal("the changed workspace-root source matched the earlier approval")
	}
	writeManifest(map[string]any{".extra-home.txt": "group-home.txt"})
	secondProjection := mustGroupProjection(t, groupConfig)
	if secondProjection.Digest() == workspaceSourceProjection.Digest() {
		t.Error("the manifest change did not change the group projection")
	}
	if projecttrust.Evaluate(secondProjection, firstApproval).Approved {
		t.Fatal("the changed home manifest matched the earlier approval")
	}
	finalConfigBytes := groupGateFileBytes(t, groupConfigPath)
	finalGroupSourceBytes := groupGateFileBytes(t, groupSource)
	finalWorkspaceSourceBytes := groupGateFileBytes(t, workspaceSource)

	f.ui.IsInteractiveResult = false
	if err := f.gate(t, cmdRun); !errors.Is(err, projecttrust.ErrGroupApprovalRequired) {
		t.Fatalf("gate after home change without terminal = %v, want ErrGroupApprovalRequired", err)
	}
	if approval, _, err := projecttrust.LoadGroupApprovals(groupConfig, workspaceRoot); err != nil {
		t.Fatal(err)
	} else if diff := cmp.Diff(firstApproval, approval); diff != "" {
		t.Errorf("a refused change altered the recorded approval (-want +got):\n%s", diff)
	}
	requireGroupFileUnchanged(t, groupConfigPath, "refused gate group config", finalConfigBytes)
	requireGroupFileUnchanged(t, groupSource, "refused gate group source", finalGroupSourceBytes)
	requireGroupFileUnchanged(t, workspaceSource, "refused gate workspace source", finalWorkspaceSourceBytes)

	f.ui.IsInteractiveResult = true
	prompted := false
	f.ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		prompted = true
		return "a", nil
	}
	if err := f.gate(t, cmdRun); err != nil {
		t.Fatalf("re-approval gate: %v", err)
	}
	if !prompted {
		t.Error("re-approval did not prompt")
	}
	newApproval, found, err := projecttrust.LoadGroupApprovals(groupConfig, workspaceRoot)
	if err != nil || !found {
		t.Fatalf("load new group approval: found %v, err %v", found, err)
	}
	if !projecttrust.Evaluate(secondProjection, newApproval).Approved {
		t.Error("re-approval did not record the new projection")
	}
	requireGroupFileUnchanged(t, groupConfigPath, "re-approval gate group config", finalConfigBytes)
	requireGroupFileUnchanged(t, groupSource, "re-approval gate group source", finalGroupSourceBytes)
	requireGroupFileUnchanged(t, workspaceSource, "re-approval gate workspace source", finalWorkspaceSourceBytes)
}

// TestGateKeepsWorkspaceOnlyGroupHomeApprovalsPerWorkspace pins that approving
// a group's workspace-only home source in one workspace does not overwrite the
// approval recorded for another workspace: approving from project A, then
// project B, then running from project A again needs no prompt.
func TestGateKeepsWorkspaceOnlyGroupHomeApprovalsPerWorkspace(t *testing.T) {
	homeDir := t.TempDir()
	for _, name := range []string{"XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME"} {
		t.Setenv(name, t.TempDir())
	}
	t.Setenv("HOME", homeDir)
	home, err := filepath.EvalSymlinks(homeDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	groupRoot := filepath.Join(home, "group")
	groupConfig := filepath.Join(groupRoot, configpaths.ProjectConfigDir)
	projectA := filepath.Join(groupRoot, "projA")
	projectB := filepath.Join(groupRoot, "projB")
	for _, dir := range []string{groupConfig, projectA, projectB} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	sourceA := filepath.Join(projectA, "a.txt")
	sourceB := filepath.Join(projectB, "b.txt")
	testutil.WriteFile(t, projectA, "a.txt", "a-v1\n")
	testutil.WriteFile(t, projectB, "b.txt", "b-v1\n")
	testutil.WriteYAML(t, groupConfig, "config.yaml", map[string]any{
		"home": map[string]any{
			".a-home": sourceA,
			".b-home": sourceB,
		},
	})
	configpathstest.WithRealConfigPaths(t)
	currentProject := ""
	configpathstest.WithWorkspaceRootLocator(t, func(string) (string, bool) { return currentProject, true })
	ui := &termiotest.Mock{IsInteractiveResult: true}
	var prompts []string
	ui.SelectFn = func(message string, _ []termio.Choice, _ string) (string, error) {
		prompts = append(prompts, message)
		return "a", nil
	}
	f := gateFixture{root: buildRootCmd(ui), ui: ui}
	t.Cleanup(projectguard.Install(nil, nil))

	runFrom := func(project string) {
		t.Helper()
		currentProject = project
		t.Chdir(project)
	}
	runFrom(projectA)
	if err := f.gate(t, cmdRun); err != nil {
		t.Fatalf("gate in project A: %v", err)
	}
	if len(prompts) != 1 || !strings.Contains(prompts[0], "a-v1") {
		t.Fatalf("project A prompts = %d %q, want one naming a-v1", len(prompts), prompts)
	}

	runFrom(projectB)
	if err := f.gate(t, cmdRun); err != nil {
		t.Fatalf("gate in project B: %v", err)
	}
	if len(prompts) != 2 || !strings.Contains(prompts[1], "b-v1") {
		t.Fatalf("project B prompts = %d %q, want one naming b-v1", len(prompts), prompts)
	}

	runFrom(projectA)
	ui.IsInteractiveResult = false
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("prompted for an already approved workspace")
		return "", nil
	}
	if err := f.gate(t, cmdRun); err != nil {
		t.Fatalf("second gate in project A: %v", err)
	}
	if !slices.Contains(groupDirsInEffect(), groupConfig) {
		t.Errorf("approved group not in effect in project A: %v", groupDirsInEffect())
	}
}

// TestGateDryRunLeavesUnapprovedGroupHomeOut pins that a dry run reports an
// unapproved group home config without prompting or recording it, leaves the
// group out of ConfigScopesWithGroups, and that a non-applying command warns and
// ignores it.
func TestGateDryRunLeavesUnapprovedGroupHomeOut(t *testing.T) {
	f, groupConfig := newGroupGateFixture(t)
	t.Cleanup(projectguard.Install(nil, nil))
	testutil.WriteFile(t, groupConfig, "group-home.txt", "group-home\n")
	testutil.WriteYAML(t, groupConfig, "config.yaml", map[string]any{
		"home": map[string]any{".group-home.txt": "group-home.txt"},
	})
	f.ui.IsInteractiveResult = true
	f.ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("a dry run prompted for a group")
		return "", nil
	}

	if err := f.gate(t, cmdRun, "--dry-run"); err != nil {
		t.Fatalf("gate: %v", err)
	}
	if groupApprovalRecorded(t, groupConfig) || len(groupDirsInEffect()) != 0 {
		t.Error("a dry run recorded or used an unapproved group home")
	}
	warning := strings.Join(f.ui.WarnCalls, "\n")
	if !strings.Contains(warning, groupConfig) || !strings.Contains(warning, "preview leaves it out") {
		t.Errorf("group preview warning %q does not report the group change", warning)
	}

	if err := f.gate(t, cmdStop); err != nil {
		t.Fatalf("non-applying gate: %v", err)
	}
	if groupApprovalRecorded(t, groupConfig) || len(groupDirsInEffect()) != 0 {
		t.Error("a non-applying command recorded or used an unapproved group home")
	}
	warning = strings.Join(f.ui.WarnCalls, "\n")
	if !strings.Contains(warning, groupConfig) || !strings.Contains(warning, "not approved yet") ||
		!strings.Contains(warning, "ignored for this command") {
		t.Errorf("non-applying group warning %q does not name and ignore the group", warning)
	}
}

func writeOversizedGroupEnv(t *testing.T, groupConfig string) {
	t.Helper()
	file, err := os.Create(filepath.Join(groupConfig, configpaths.EnvFileName))
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(configread.MaxBytes + 1); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestGateSurfacesAGroupProjectionError(t *testing.T) {
	f, groupConfig := newGroupGateFixture(t)
	writeOversizedGroupEnv(t, groupConfig)
	if err := f.gate(t, cmdRun); !errors.Is(err, configread.ErrTooLarge) {
		t.Errorf("gate = %v, want ErrTooLarge", err)
	}
}

// TestGatePropagatesAGroupStatError pins that an unsearchable group config dir
// fails applying commands and is warned about and omitted by other commands.
func TestGatePropagatesAGroupStatError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can search a directory without search permission")
	}
	f, groupConfig := newGroupGateFixture(t)
	if err := os.Chmod(groupConfig, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(groupConfig, 0o750) })

	if err := f.gate(t, cmdRun); !errors.Is(err, os.ErrPermission) {
		t.Errorf("run gate = %v, want permission error", err)
	}
	if err := f.gate(t, cmdStop); err != nil {
		t.Fatalf("stop gate = %v, want nil", err)
	}
	if len(groupDirsInEffect()) != 0 {
		t.Errorf("unreadable group stayed in effect: %v", groupDirsInEffect())
	}
	if len(f.ui.WarnCalls) != 1 || !strings.Contains(f.ui.WarnCalls[0], "could not be read") {
		t.Errorf("warnings = %q, want one unreadable-group warning", f.ui.WarnCalls)
	}
}

func TestGateIgnoresAGroupProjectionErrorForOtherCommands(t *testing.T) {
	f, groupConfig := newGroupGateFixture(t)
	writeOversizedGroupEnv(t, groupConfig)
	if err := f.gate(t, cmdStop); err != nil {
		t.Fatalf("stop gate = %v, want nil", err)
	}
	if len(groupDirsInEffect()) != 0 {
		t.Errorf("unreadable group stayed in effect: %v", groupDirsInEffect())
	}
	warning := strings.Join(f.ui.WarnCalls, "\n")
	for _, want := range []string{groupConfig, "could not be read", "ignored for this command"} {
		if !strings.Contains(warning, want) {
			t.Errorf("warning %q missing %q", warning, want)
		}
	}
	if err := f.gate(t, cmdRun); !errors.Is(err, configread.ErrTooLarge) {
		t.Errorf("run gate = %v, want ErrTooLarge", err)
	}
}

func TestGateGroupGuardLeavesGenericUserConfigReadable(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"XDG_CACHE_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME"} {
		t.Setenv(name, t.TempDir())
	}
	genericConfig := filepath.Join(home, "xdg", "agents-sandbox")
	groupRoot := filepath.Join(home, "group")
	projectRoot := filepath.Join(groupRoot, "proj")
	for _, dir := range []string{genericConfig, groupRoot, projectRoot} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(genericConfig, "config.yaml"), []byte("memory: 8G\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(genericConfig, configpaths.EnvFileName),
		[]byte("GROUP=1\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(genericConfig, filepath.Join(groupRoot, configpaths.ProjectConfigDir)); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	configpathstest.WithRealConfigPaths(t)
	t.Chdir(projectRoot)
	configpathstest.WithWorkspaceRootLocator(t, func(string) (string, bool) { return projectRoot, true })
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return "a", nil }
	f := gateFixture{root: buildRootCmd(ui), ui: ui}
	t.Cleanup(projectguard.Install(nil, nil))

	if err := f.gate(t, cmdRun); err != nil {
		t.Fatalf("gate: %v", err)
	}
	if _, err := launcherconfig.NewResolver(nil, configpaths.Get(), ""); err != nil {
		t.Errorf("NewResolver after group approval = %v, want generic config readable", err)
	}
}

func TestGateWarnsOtherCommandsAndGuardsApprovedGroupReads(t *testing.T) {
	f, _ := newGroupGateFixture(t)
	if err := f.gate(t, cmdConfig, cmdPaths); err != nil {
		t.Fatalf("gate other command: %v", err)
	}
	if len(groupDirsInEffect()) != 0 || len(f.ui.WarnCalls) != 1 {
		t.Fatalf("other command group: dirs %v, warnings %q; want excluded with one warning",
			groupDirsInEffect(), f.ui.WarnCalls)
	}

	f2, groupConfig2 := newGroupGateFixture(t)
	approveProjectConfig(t)
	if err := projecttrust.RecordGroupApprovals(
		groupConfig2, configpaths.Get().WorkspaceRoot(), mustGroupProjection(t, groupConfig2),
	); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(projectguard.Install(nil, nil))
	if err := f2.gate(t, cmdRun); err != nil {
		t.Fatalf("gate approved group: %v", err)
	}
	if err := os.WriteFile(
		filepath.Join(groupConfig2, configpaths.EnvFileName),
		[]byte("GROUP=2\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	_, err := projectguard.ReadFile(filepath.Join(groupConfig2, configpaths.EnvFileName), os.ReadFile)
	if !errors.Is(err, projectguard.ErrNotApproved) {
		t.Errorf("group read after change = %v, want ErrNotApproved", err)
	}
}

func mustGroupProjection(t *testing.T, groupConfig string) projecttrust.Projection {
	t.Helper()
	projection, err := projecttrust.ComputeGroup(groupConfig, configpaths.Get().WorkspaceRoot())
	if err != nil {
		t.Fatal(err)
	}
	return projection
}

// TestResolveGroupLayerReportsNoKeepWhenItOmitsTheGroup pins that every path
// which leaves a group out reports keep=false: an unreadable group on an
// applying command (error), the same on a non-applying command, an unapproved
// preview, and a declined or refused approval.
func TestResolveGroupLayerReportsNoKeepWhenItOmitsTheGroup(t *testing.T) {
	f, groupConfig := newGroupGateFixture(t)
	writeOversizedGroupEnv(t, groupConfig)

	runCmd, _, err := f.root.Find([]string{cmdRun})
	if err != nil {
		t.Fatal(err)
	}
	if _, keep, err := resolveGroupLayer(
		runCmd,
		f.ui,
		groupConfig,
		configpaths.Get().WorkspaceRoot(),
	); err == nil ||
		keep {
		t.Errorf("applying unreadable group = keep %v, err %v; want keep false, err set", keep, err)
	}
	stopCmd, _, err := f.root.Find([]string{cmdStop})
	if err != nil {
		t.Fatal(err)
	}
	if _, keep, err := resolveGroupLayer(
		stopCmd,
		f.ui,
		groupConfig,
		configpaths.Get().WorkspaceRoot(),
	); err != nil ||
		keep {
		t.Errorf("non-applying unreadable group = keep %v, err %v; want keep false, nil", keep, err)
	}

	f2, groupConfig2 := newGroupGateFixture(t)
	f2.ui.IsInteractiveResult = false
	if _, keep, err := resolveGroupLayer(
		runCmd,
		f2.ui,
		groupConfig2,
		configpaths.Get().WorkspaceRoot(),
	); !errors.Is(err, projecttrust.ErrGroupApprovalRequired) ||
		keep {
		t.Errorf(
			"non-interactive applying group = keep %v, err %v; want keep false, ErrGroupApprovalRequired",
			keep,
			err,
		)
	}
	f2.ui.IsInteractiveResult = true
	f2.ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return "q", nil }
	if _, keep, err := resolveGroupLayer(
		runCmd,
		f2.ui,
		groupConfig2,
		configpaths.Get().WorkspaceRoot(),
	); !errors.Is(err, projecttrust.ErrGroupDeclined) ||
		keep {
		t.Errorf("declined group = keep %v, err %v; want keep false, ErrGroupDeclined", keep, err)
	}
	dryRunCmd, _, err := f2.root.Find([]string{cmdRun, "--dry-run"})
	if err != nil {
		t.Fatal(err)
	}
	if err := dryRunCmd.Flags().Parse([]string{"--dry-run"}); err != nil {
		t.Fatal(err)
	}
	if _, keep, err := resolveGroupLayer(
		dryRunCmd,
		f2.ui,
		groupConfig2,
		configpaths.Get().WorkspaceRoot(),
	); err != nil ||
		keep {
		t.Errorf("preview group = keep %v, err %v; want keep false, nil", keep, err)
	}
}
