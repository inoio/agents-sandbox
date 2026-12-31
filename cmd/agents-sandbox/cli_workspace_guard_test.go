package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/session"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
	launcherconfig "github.com/inoio/agents-sandbox/internal/viperconfig"
	"github.com/inoio/agents-sandbox/internal/workspaceguard"
)

func TestCommandBindsWorkspaceNamesRunAndShellCommands(t *testing.T) {
	if commandBindsWorkspace(nil) {
		t.Error("commandBindsWorkspace(nil) = true, want false")
	}
	want := []string{
		"agents-sandbox",
		"agents-sandbox run",
		"agents-sandbox sandbox run",
		"agents-sandbox sandbox shell",
		"agents-sandbox shell",
	}
	var got []string
	var walk func(*cobra.Command)
	walk = func(cmd *cobra.Command) {
		if commandBindsWorkspace(cmd) {
			got = append(got, cmd.CommandPath())
		}
		for _, child := range cmd.Commands() {
			walk(child)
		}
	}
	walk(buildRootCmd(&termiotest.Mock{}))
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(want, got) {
		t.Errorf("commands binding workspace = %q, want %q", got, want)
	}
}

// workspaceGuardAssessedEnv lists every environment variable workspaceguard
// reads through protectedSources, excluding the config paths the fixture mocks.
var workspaceGuardAssessedEnv = []string{
	"TMPDIR",
	"XDG_RUNTIME_DIR",
	"GNUPGHOME",
	"DOCKER_CONFIG",
	"AZURE_CONFIG_DIR",
	"SSH_AUTH_SOCK",
	"DOCKER_HOST",
	"KUBECONFIG",
	"AWS_SHARED_CREDENTIALS_FILE",
	"AWS_CONFIG_FILE",
	"AWS_WEB_IDENTITY_TOKEN_FILE",
	"GOOGLE_APPLICATION_CREDENTIALS",
	"GIT_CONFIG_GLOBAL",
}

// isolateWorkspaceGuardEnv clears every host variable the sensitive-bind
// assessment reads, so preflight never inspects the developer's real sockets,
// configs, or credential paths.
func isolateWorkspaceGuardEnv(t *testing.T) {
	t.Helper()
	for _, name := range workspaceGuardAssessedEnv {
		testutil.UnsetEnv(t, name)
	}
}

func TestWorkspaceGuardFixtureClearsHostAssessmentEnv(t *testing.T) {
	hostEnvNames := []string{
		"TMPDIR",
		"XDG_RUNTIME_DIR",
		"GNUPGHOME",
		"DOCKER_CONFIG",
		"AZURE_CONFIG_DIR",
		"SSH_AUTH_SOCK",
		"DOCKER_HOST",
		"KUBECONFIG",
		"AWS_SHARED_CREDENTIALS_FILE",
		"AWS_CONFIG_FILE",
		"AWS_WEB_IDENTITY_TOKEN_FILE",
		"GOOGLE_APPLICATION_CREDENTIALS",
		"GIT_CONFIG_GLOBAL",
	}
	if !slices.Equal(workspaceGuardAssessedEnv, hostEnvNames) {
		t.Fatalf("workspaceGuardAssessedEnv = %q, want %q", workspaceGuardAssessedEnv, hostEnvNames)
	}
	for _, name := range hostEnvNames {
		t.Setenv(name, filepath.Join(t.TempDir(), name))
	}
	workspaceGuardFixture(t, &termiotest.Mock{}, cmdRun)
	for _, name := range hostEnvNames {
		//testenv:allow asserts the fixture cleared the host variable
		if _, ok := os.LookupEnv(name); ok {
			t.Errorf("%s is still set after workspaceGuardFixture", name)
		}
	}
}

func TestWorkspaceBindFromContextWithoutAssessment(t *testing.T) {
	if got := workspaceBindFromContext(nil); got != nil { //nolint:staticcheck // exercises the nil-context guard
		t.Errorf("workspaceBindFromContext(nil) = %+v, want nil", got)
	}
	if got := workspaceBindFromContext(context.Background()); got != nil {
		t.Errorf("workspaceBindFromContext(empty) = %+v, want nil", got)
	}
}

func TestWorkspaceGuardPreflightAssessmentReachesRunAndShellOptions(t *testing.T) {
	for _, command := range []string{cmdRun, cmdShell} {
		t.Run(command, func(t *testing.T) {
			initTestProjectDir(t)
			isolateLauncherEnv(t)
			stubFirstRunMenu(t)
			assessed := workspaceguard.Assessment{BindRoot: "/assessed/workspace"}
			origAssess := assessWorkspaceBind
			assessWorkspaceBind = func(git.Identity, configpaths.ConfigPaths, func(string) string) workspaceguard.Assessment {
				return assessed
			}
			t.Cleanup(func() { assessWorkspaceBind = origAssess })
			origPrepare := prepareMSBRuntime
			prepareMSBRuntime = func(context.Context, termio.Logger, string) error { return nil }
			t.Cleanup(func() { prepareMSBRuntime = origPrepare })

			var captured options.RunOptions
			originalRun, originalShell := sessionRun, sessionShell
			capture := func(_ context.Context, opts options.RunOptions, _ options.Mode, _ session.UI) error {
				captured = opts
				return nil
			}
			if command == cmdRun {
				sessionRun = capture
			} else {
				sessionShell = capture
			}
			t.Cleanup(func() {
				sessionRun = originalRun
				sessionShell = originalShell
			})

			root, _ := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, command)
			if err := root.Execute(); err != nil {
				t.Fatalf("execute %s: %v", command, err)
			}
			if captured.WorkspaceBind == nil {
				t.Fatal("RunOptions.WorkspaceBind = nil, want preflight assessment")
			}
			if captured.WorkspaceBind.BindRoot != assessed.BindRoot {
				t.Errorf(
					"RunOptions.WorkspaceBind = %+v, want BindRoot %q",
					*captured.WorkspaceBind, assessed.BindRoot,
				)
			}
		})
	}
}

// workspaceGuardFixture installs mock paths, a fake identity rooted at home,
// and a runtime-preparation seam that fails if reached. Callers stub the
// seams they expect to pass through (prepareMSBRuntime, applyPreviewHome).
func workspaceGuardFixture(
	t *testing.T,
	ui termio.UI,
	args ...string,
) (configpaths.ConfigPaths, func() error) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	isolateLauncherEnv(t)
	isolateWorkspaceGuardEnv(t)
	paths := configpaths.Get()
	home, err := paths.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	identity := git.Identity{BindRoot: home, RepoSlug: "repo-slug", CheckoutSlug: "checkout-slug"}
	origIdentity := resolveIdentity
	resolveIdentity = func(string) (git.Identity, error) { return identity, nil }
	t.Cleanup(func() { resolveIdentity = origIdentity })
	origAssess := assessWorkspaceBind
	assessWorkspaceBind = workspaceguard.Assess
	t.Cleanup(func() { assessWorkspaceBind = origAssess })

	root := buildRootCmd(ui)
	cmd, flags, err := root.Find(args)
	if err != nil {
		t.Fatalf("find %v: %v", args, err)
	}
	if err := cmd.ParseFlags(flags); err != nil {
		t.Fatalf("parse flags %v: %v", flags, err)
	}
	cmd.SetContext(context.Background())
	run := func() error {
		return runRootPreflight(cmd, nil, ui, configpaths.Get)
	}
	return paths, run
}

func TestWorkspaceGuardRefusesHomeBindBeforeRuntime(t *testing.T) {
	ui := &termiotest.Mock{}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("non-interactive run must not prompt")
		return "", nil
	}
	_, run := workspaceGuardFixture(t, ui, cmdRun)
	origPrepare := prepareMSBRuntime
	prepareMSBRuntime = func(context.Context, termio.Logger, string) error {
		t.Fatal("runtime preparation reached after guard refusal")
		return nil
	}
	t.Cleanup(func() { prepareMSBRuntime = origPrepare })

	err := run()
	if !errors.Is(err, workspaceguard.ErrConfirmationRequired) {
		t.Fatalf("preflight error = %v, want ErrConfirmationRequired", err)
	}
}

func TestWorkspaceGuardDryRunWarnsWithoutPrompt(t *testing.T) {
	ui := &termiotest.Mock{}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("dry-run must not prompt")
		return "", nil
	}
	_, run := workspaceGuardFixture(t, ui, cmdRun, "--dry-run")
	origPreview := applyPreviewHome
	applyPreviewHome = func() error { return nil }
	t.Cleanup(func() { applyPreviewHome = origPreview })

	if err := run(); err != nil {
		t.Fatalf("preflight: %v", err)
	}
	if len(ui.WarnCalls) == 0 || !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "home directory") {
		t.Errorf("warnings = %v, want home-directory warning", ui.WarnCalls)
	}
}

// assumeYesAwareUI models the real terminal's IsInteractive: assume-yes clears
// it, so a test that passes --yes/yes:true must observe a non-interactive UI.
type assumeYesAwareUI struct {
	*termiotest.Mock
}

func (u assumeYesAwareUI) IsInteractive() bool {
	return u.Mock.IsInteractive() && !u.Mock.AssumeYes()
}

func TestWorkspaceGuardYesDoesNotApprove(t *testing.T) {
	for _, tc := range []struct {
		name      string
		args      []string
		configYes bool
	}{
		{name: "--yes flag", args: []string{cmdRun, "--yes"}},
		{name: "yes: true config", args: []string{cmdRun}, configYes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ui := assumeYesAwareUI{Mock: &termiotest.Mock{IsInteractiveResult: true}}
			ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
				t.Fatal("assume-yes must not reach the prompt")
				return "", nil
			}
			paths, run := workspaceGuardFixture(t, ui, tc.args...)
			if tc.configYes {
				if err := os.MkdirAll(paths.UserConfigDir(), 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(
					filepath.Join(paths.UserConfigDir(), "config.yaml"),
					[]byte("workspace:\n  on-sensitive-bind: ask\nyes: true\n"),
					0o600,
				); err != nil {
					t.Fatal(err)
				}
			}
			origPrepare := prepareMSBRuntime
			prepareMSBRuntime = func(context.Context, termio.Logger, string) error {
				t.Fatal("runtime preparation reached after assume-yes refusal")
				return nil
			}
			t.Cleanup(func() { prepareMSBRuntime = origPrepare })

			err := run()
			if !errors.Is(err, workspaceguard.ErrConfirmationRequired) {
				t.Fatalf("preflight error = %v, want ErrConfirmationRequired", err)
			}
		})
	}
}

func TestWorkspaceGuardConfiguredDenyRefuses(t *testing.T) {
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("configured deny must not prompt")
		return "", nil
	}
	paths, run := workspaceGuardFixture(t, ui, cmdRun)
	if err := os.MkdirAll(paths.UserConfigDir(), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(paths.UserConfigDir(), "config.yaml"),
		[]byte("workspace:\n  on-sensitive-bind: deny\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	origPrepare := prepareMSBRuntime
	prepareMSBRuntime = func(context.Context, termio.Logger, string) error {
		t.Fatal("runtime preparation reached after deny")
		return nil
	}
	t.Cleanup(func() { prepareMSBRuntime = origPrepare })

	err := run()
	if err == nil || !strings.Contains(err.Error(), launcherconfig.KeyWorkspaceOnSensitiveBind) {
		t.Fatalf("preflight error = %v, want deny error naming key", err)
	}
}

func TestWorkspaceGuardInteractiveDeclineCancels(t *testing.T) {
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return "n", nil }
	_, run := workspaceGuardFixture(t, ui, cmdRun)
	origPrepare := prepareMSBRuntime
	prepareMSBRuntime = func(context.Context, termio.Logger, string) error {
		t.Fatal("runtime preparation reached after decline")
		return nil
	}
	t.Cleanup(func() { prepareMSBRuntime = origPrepare })

	err := run()
	if !errors.Is(err, workspaceguard.ErrDeclined) || !errors.Is(err, termio.ErrCancelled) {
		t.Fatalf("preflight error = %v, want ErrDeclined wrapping ErrCancelled", err)
	}
}

func TestWorkspaceGuardDryRunVMObeysPolicy(t *testing.T) {
	ui := &termiotest.Mock{}
	_, run := workspaceGuardFixture(t, ui, cmdRun, "--dry-run-vm")
	origPrepare := prepareMSBRuntime
	prepareMSBRuntime = func(context.Context, termio.Logger, string) error {
		t.Fatal("runtime preparation reached after guard refusal")
		return nil
	}
	t.Cleanup(func() { prepareMSBRuntime = origPrepare })

	err := run()
	if !errors.Is(err, workspaceguard.ErrConfirmationRequired) {
		t.Fatalf("preflight error = %v, want ErrConfirmationRequired", err)
	}
}

func TestWorkspaceGuardConfiguredAllowProceedsWithInfo(t *testing.T) {
	ui := &termiotest.Mock{}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("configured allow must not prompt")
		return "", nil
	}
	paths, run := workspaceGuardFixture(t, ui, cmdRun)
	if err := os.MkdirAll(paths.UserConfigDir(), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(paths.UserConfigDir(), "config.yaml"),
		[]byte("workspace:\n  on-sensitive-bind: allow\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	sentinel := errors.New("runtime prepared")
	origPrepare := prepareMSBRuntime
	prepareMSBRuntime = func(context.Context, termio.Logger, string) error { return sentinel }
	t.Cleanup(func() { prepareMSBRuntime = origPrepare })

	err := run()
	if !errors.Is(err, sentinel) {
		t.Fatalf("preflight error = %v, want sentinel after guard allowed the run", err)
	}
	joined := strings.Join(ui.InfoCalls, "\n")
	for _, part := range []string{launcherconfig.KeyWorkspaceOnSensitiveBind, "allow", "home directory"} {
		if !strings.Contains(joined, part) {
			t.Errorf("info calls %q missing %q", joined, part)
		}
	}
}

func TestWorkspaceGuardDryRunVMDoesNotOfferRemember(t *testing.T) {
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return "y", nil }
	ui.ConfirmFn = func(string) bool {
		t.Fatal("dry-run-vm must not offer to remember the answer")
		return false
	}
	paths, run := workspaceGuardFixture(t, ui, cmdRun, "--dry-run-vm")
	sentinel := errors.New("runtime prepared")
	origPrepare := prepareMSBRuntime
	prepareMSBRuntime = func(context.Context, termio.Logger, string) error { return sentinel }
	t.Cleanup(func() { prepareMSBRuntime = origPrepare })

	err := run()
	if !errors.Is(err, sentinel) {
		t.Fatalf("preflight error = %v, want sentinel after confirmation", err)
	}
	if len(ui.ConfirmCalls) != 0 {
		t.Errorf("confirm calls = %v, want no remember prompt", ui.ConfirmCalls)
	}
	if value, ok := launcherconfig.SettingValue(paths, "repo-slug", launcherconfig.KeyWorkspaceOnSensitiveBind); ok {
		t.Errorf("dry-run-vm wrote remembered value %q, want no config write", value)
	}
}

func TestWorkspaceGuardInteractiveAcceptRemembersAllow(t *testing.T) {
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return "y", nil }
	ui.ConfirmFn = func(string) bool { return true }
	paths, run := workspaceGuardFixture(t, ui, cmdRun)
	sentinel := errors.New("runtime prepared")
	origPrepare := prepareMSBRuntime
	prepareMSBRuntime = func(context.Context, termio.Logger, string) error { return sentinel }
	t.Cleanup(func() { prepareMSBRuntime = origPrepare })

	err := run()
	if !errors.Is(err, sentinel) {
		t.Fatalf("preflight error = %v, want sentinel after confirmation", err)
	}
	value, ok := launcherconfig.SettingValue(paths, "repo-slug", launcherconfig.KeyWorkspaceOnSensitiveBind)
	if !ok || value != "allow" {
		t.Errorf("remembered value = %v (ok %v), want allow", value, ok)
	}
	if !strings.Contains(strings.Join(ui.InfoCalls, "\n"), "saved") {
		t.Errorf("info calls %v missing save confirmation", ui.InfoCalls)
	}
}
