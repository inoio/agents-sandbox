package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/firstrun"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/runoptions"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/learn"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/session"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
	launcherconfig "github.com/inoio/agents-sandbox/internal/viperconfig"
)

func TestRunCommandHasNoOpenCodeVersionFlag(t *testing.T) {
	cmd, _ := setupCommandFixtures(t, cmdRun, "--help")
	foundCmd, _, err := cmd.Find([]string{cmdRun})
	if err != nil {
		t.Fatalf("Find %q: %v", cmdRun, err)
	}
	if flag := foundCmd.Flags().Lookup("opencode-version"); flag != nil {
		t.Errorf("run command must NOT have --opencode-version flag, got %q", flag.Name)
	}
}

// The image-cache-from/image-cache-to keys are env/config-only: the derived
// bind set includes them, so binding would find a flag if one existed. Assert
// the commands that consume them register none, so the keys cannot be set via a
// CLI flag that would shadow the env/config value.
func TestChoosePluginAsksToImportOrLeaveOutNamingTheLostCheck(t *testing.T) {
	offer := firstrun.PluginOffer{
		Agent: "opencode2", HostPath: "/h/opencode.jsonc", ScopeDir: "/s/opencode2",
		Plugin: transfer.Plugin{List: "plugins", Index: 0, Shown: "a@1.0.0", Kind: transfer.PluginImportable},
	}
	for answer, want := range map[bool]firstrun.PluginDecision{true: firstrun.PluginImport, false: firstrun.PluginLeaveOut} {
		ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: answer}

		if got := choosePlugin(ui, offer); got != want {
			t.Errorf("answer %v decided %v, want %v", answer, got, want)
		}
		requireInPrompt(t, ui.ConfirmCalls[0],
			"import the plugin `a@1.0.0`?", "has not reviewed it", "No leaves it out",
			"a check it performs, such as before a tool call, is then missing there")
		if strings.Contains(ui.ConfirmCalls[0], "notification") {
			t.Errorf("prompt = %q, want no notification hint", ui.ConfirmCalls[0])
		}
	}
}

// The question about an entry that cannot be imported names its cause and the
// cost of leaving it out, and nothing else: how to use it anyway stays with the
// left-out report and the docs.
func TestChoosePluginSaysWhyAPluginCannotBeImported(t *testing.T) {
	for _, refused := range []struct {
		kind  transfer.PluginKind
		cause string
	}{
		{transfer.PluginLocalPath, "it is a local path"},
		{transfer.PluginWithOptions, "it carries options"},
		{transfer.PluginOtherSource, "an exact version"},
	} {
		offer := firstrun.PluginOffer{
			Agent: "opencode2", HostPath: "/h/opencode.json", ScopeDir: "/s/opencode2",
			Plugin: transfer.Plugin{List: "plugins", Index: 0, Shown: "p", Kind: refused.kind},
		}
		for answer, want := range map[bool]firstrun.PluginDecision{true: firstrun.PluginLeaveOut, false: firstrun.PluginStop} {
			ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: answer}

			if got := choosePlugin(ui, offer); got != want {
				t.Errorf("kind %v answer %v decided %v, want %v", refused.kind, answer, got, want)
			}
			requireInPrompt(t, ui.ConfirmCalls[0], append([]string{refused.cause},
				"the plugin `p` cannot be imported", "Import the rest without it?",
				"such as before a tool call, is then missing")...)
			for _, gone := range []string{
				"To use it, ", "learn mode then refuses to save", "learn.safe-key-patterns",
			} {
				if strings.Contains(ui.ConfirmCalls[0], gone) {
					t.Errorf("kind %v prompt = %q, want no %q", refused.kind, ui.ConfirmCalls[0], gone)
				}
			}
		}
	}
}

// An entry that cannot be imported defaults to going on without it: Enter keeps
// the rest of the import, and only an explicit no, like a prompt that fails,
// ends it. The importable entry keeps its no default, since accepting it runs
// unreviewed code.
func TestChoosePluginDefaultsToKeepingTheRestWhenTheEntryCannotBeImported(t *testing.T) {
	for _, kind := range []transfer.PluginKind{
		transfer.PluginLocalPath, transfer.PluginWithOptions, transfer.PluginOtherSource,
	} {
		ui := &defaultRecorder{Mock: &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}, defaults: nil}

		if got := choosePlugin(ui, firstrun.PluginOffer{
			Agent: "opencode2", HostPath: "/h/opencode.json", ScopeDir: "/s/opencode2",
			Plugin: transfer.Plugin{List: "plugins", Index: 0, Shown: "p", Kind: kind},
		}); got != firstrun.PluginLeaveOut {
			t.Errorf("kind %v decided %v, want leave out", kind, got)
		}
		if !slices.Equal(ui.defaults, []bool{true}) {
			t.Errorf("kind %v defaults = %v, want the rest question to default to yes", kind, ui.defaults)
		}
	}
}

func TestChoosePluginSuggestsTheLauncherAlertsForANotificationPlugin(t *testing.T) {
	ui := &termiotest.Mock{IsInteractiveResult: true}

	choosePlugin(ui, firstrun.PluginOffer{
		Agent: "opencode2", HostPath: "x", ScopeDir: "/s",
		Plugin: transfer.Plugin{
			List: "plugins", Index: 0, Shown: "n", Kind: transfer.PluginImportable, Notifier: true,
		},
	})

	requireInPrompt(t, ui.ConfirmCalls[0], "a desktop notification plugin", "agents-sandbox can alert you itself",
		"`--notify desktop`", "the `notify` setting")
}

func TestChoosePluginStopsWhenThePromptFails(t *testing.T) {
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true, ConfirmErr: errors.New("closed")}

	for _, kind := range []transfer.PluginKind{transfer.PluginImportable, transfer.PluginLocalPath} {
		offer := firstrun.PluginOffer{
			Agent: "opencode2", HostPath: "x", ScopeDir: "/s",
			Plugin: transfer.Plugin{List: "plugins", Index: 0, Shown: "p", Kind: kind},
		}
		if got := choosePlugin(ui, offer); got != firstrun.PluginStop {
			t.Errorf("a failed prompt decided %v, want stop", got)
		}
	}
}

func requireInPrompt(t *testing.T, prompt string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt = %q, want it to contain %q", prompt, want)
		}
	}
}

func TestImageCacheKeysHaveNoCLIFlag(t *testing.T) {
	for _, name := range []string{cmdRun, cmdShell, cmdBuild} {
		cmd, _ := setupCommandFixtures(t, name, "--help")
		foundCmd, _, err := cmd.Find([]string{name})
		if err != nil {
			t.Fatalf("Find %q: %v", name, err)
		}
		for _, key := range []string{"image-cache-from", "image-cache-to"} {
			if flag := foundCmd.Flags().Lookup(key); flag != nil {
				t.Errorf("%s command must NOT have --%s flag, got %q", name, key, flag.Name)
			}
		}
	}
}

func TestRunAndShellHaveDockerFlags(t *testing.T) {
	for _, name := range []string{cmdRun, cmdShell} {
		cmd, _ := setupCommandFixtures(t, name, "--help")
		foundCmd, _, err := cmd.Find([]string{name})
		if err != nil {
			t.Fatalf("Find %q: %v", name, err)
		}
		for _, flagName := range []string{flagDocker, flagDockerCompose} {
			if flag := foundCmd.Flags().Lookup(flagName); flag == nil {
				t.Errorf("%s command must have --%s flag", name, flagName)
			}
		}
	}
}

// TestRunDockerFlagOverridesConfig pins the CLI path: the parsed --docker flag
// wins over a config-file docker value and carries the explicit-source warning.
func TestRunDockerFlagOverridesConfig(t *testing.T) {
	initTestProjectDir(t)
	isolateLauncherEnv(t)
	stubFirstRunMenu(t)
	t.Setenv("AGENTS_SANDBOX_DOCKER", "")
	t.Setenv("AGENTS_SANDBOX_DOCKER_COMPOSE", "")
	captured := captureSessionRun(t)
	root, _ := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{},
		cmdRun, "--docker=false")
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{"docker": true})

	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}
	got := captured().Docker
	if got.Enabled || !got.Explicit || got.Source != "flag" {
		t.Errorf("RunOptions.Docker = %+v, want explicit flag off", got)
	}
	wantWarning := "docker: off (flag); overrides docker: on (config)"
	if diff := cmp.Diff([]string{wantWarning}, got.Warnings); diff != "" {
		t.Errorf(
			"RunOptions.Docker.Warnings = %q, want %q (-want +got):\n%s",
			got.Warnings,
			[]string{wantWarning},
			diff,
		)
	}
}

// TestRunDockerComposeFlagOverridesEnv pins the Compose capability at the CLI
// boundary: --docker-compose true beats AGENTS_SANDBOX_DOCKER=false and enables
// both capabilities with the divergence warning.
func TestRunDockerComposeFlagOverridesEnv(t *testing.T) {
	initTestProjectDir(t)
	isolateLauncherEnv(t)
	stubFirstRunMenu(t)
	t.Setenv("AGENTS_SANDBOX_DOCKER_COMPOSE", "")
	t.Setenv("AGENTS_SANDBOX_DOCKER", "false")
	captured := captureSessionRun(t)
	root, _ := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{},
		cmdRun, "--docker-compose")

	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}
	got := captured().Docker
	if !got.Enabled || !got.Explicit || got.Source != "flag" ||
		!got.Compose || !got.ComposeExplicit || got.ComposeSource != "flag" {
		t.Errorf("RunOptions.Docker = %+v, want flag-selected compose and docker", got)
	}
	wantWarning := "docker-compose: on (flag); overrides docker: off (env)"
	if diff := cmp.Diff([]string{wantWarning}, got.Warnings); diff != "" {
		t.Errorf(
			"RunOptions.Docker.Warnings = %q, want %q (-want +got):\n%s",
			got.Warnings,
			[]string{wantWarning},
			diff,
		)
	}
}

// TestRunAndShellHaveReadyTimeoutFlags pins that both VM-setup commands expose
// the readiness-timeout overrides, so the config keys are settable via a flag
// and not only via env/config.
func TestRunAndShellHaveReadyTimeoutFlags(t *testing.T) {
	for _, name := range []string{cmdRun, cmdShell} {
		t.Run(name, func(t *testing.T) {
			cmd, _ := setupCommandFixtures(t, name, "--help")
			foundCmd, _, err := cmd.Find([]string{name})
			if err != nil {
				t.Fatalf("Find %q: %v", name, err)
			}
			for _, flagName := range []string{flagDockerReadyTimeout, flagDaemonReadyTimeout} {
				if flag := foundCmd.Flags().Lookup(flagName); flag == nil {
					t.Errorf("%s command must have --%s flag", name, flagName)
				}
			}
		})
	}
}

// TestRunCommandHasLearnFlag pins the run-only --learn flag: it is a run flag
// (like --serve-only) and is absent from shell.
func TestRunCommandHasLearnFlag(t *testing.T) {
	runCmd, _ := setupCommandFixtures(t, cmdRun, "--help")
	found, _, err := runCmd.Find([]string{cmdRun})
	if err != nil {
		t.Fatalf("Find %q: %v", cmdRun, err)
	}
	if flag := found.Flags().Lookup(flagLearn); flag == nil {
		t.Errorf("run command must have --learn flag")
	}

	shellCmd, _ := setupCommandFixtures(t, cmdShell, "--help")
	foundShell, _, err := shellCmd.Find([]string{cmdShell})
	if err != nil {
		t.Fatalf("Find %q: %v", cmdShell, err)
	}
	if flag := foundShell.Flags().Lookup(flagLearn); flag != nil {
		t.Errorf("shell command must NOT have --learn flag, got %q", flag.Name)
	}
}

func TestRunAndShellHaveProxyFlag(t *testing.T) {
	for _, name := range []string{cmdRun, cmdShell} {
		cmd, _ := setupCommandFixtures(t, name, "--help")
		foundCmd, _, err := cmd.Find([]string{name})
		if err != nil {
			t.Fatalf("Find %q: %v", name, err)
		}
		if flag := foundCmd.Flags().Lookup(flagProxy); flag == nil {
			t.Errorf("%s command must have --proxy flag", name)
		}
	}
}

func TestRunAndShellHaveDNSFlag(t *testing.T) {
	for _, name := range []string{cmdRun, cmdShell} {
		cmd, _ := setupCommandFixtures(t, name, "--help")
		foundCmd, _, err := cmd.Find([]string{name})
		if err != nil {
			t.Fatalf("Find %q: %v", name, err)
		}
		if flag := foundCmd.Flags().Lookup(flagDNSServers); flag == nil {
			t.Errorf("%s command must have --dns flag", name)
		}
	}
}

func TestRunAndShellHaveComposableNetworkFlag(t *testing.T) {
	for _, name := range []string{cmdRun, cmdShell} {
		cmd, _ := setupCommandFixtures(t, name, "--help")
		foundCmd, _, err := cmd.Find([]string{name})
		if err != nil {
			t.Fatalf("Find %q: %v", name, err)
		}
		flag := foundCmd.Flags().Lookup(flagNetwork)
		if flag == nil {
			t.Fatalf("%s command must have --network flag", name)
		}
		if flag.Value.Type() != "stringSlice" {
			t.Errorf("%s --network type = %q, want stringSlice (comma-separated or repeated)", name, flag.Value.Type())
		}
	}
}

func TestRunAndShellHavePublishFlag(t *testing.T) {
	for _, name := range []string{cmdRun, cmdShell} {
		cmd, _ := setupCommandFixtures(t, name, "--help")
		foundCmd, _, err := cmd.Find([]string{name})
		if err != nil {
			t.Fatalf("Find %q: %v", name, err)
		}
		flag := foundCmd.Flags().Lookup(flagPort)
		if flag == nil {
			t.Errorf("%s command must have --port flag", name)
			continue
		}
		if flag.Shorthand != "p" {
			t.Errorf("%s --port shorthand = %q, want p", name, flag.Shorthand)
		}
	}
}

// noDaemonAgent is a minimal agent.Agent that intentionally does not implement
// DaemonProvider, so agent-support checks can be exercised without polluting
// the global agent registry.
type noDaemonAgent struct{ name string }

func (a noDaemonAgent) Name() string             { return a.name }
func (noDaemonAgent) ConfigDirName() string      { return "nod" }
func (noDaemonAgent) ImageSpec() agent.ImageSpec { return agent.ImageSpec{} }
func (noDaemonAgent) Experimental() bool         { return false }

// TestBuildInvalidNotifyFlag pins that an invalid --notify value given on the
// flag (not through the env var) is rejected with the accepted values.
func TestBuildInvalidNotifyFlag(t *testing.T) {
	ui := &termiotest.Mock{}
	cmd := buildRunCmd(ui)
	if err := cmd.Flags().Set(flagNotify, "loud"); err != nil {
		t.Fatalf("set notify: %v", err)
	}
	var r *launcherconfig.Resolver
	_, err := runoptions.Build(r.Config(), cmd, ui)
	if err == nil || !strings.Contains(err.Error(), `invalid --notify value "loud" (want on, off, desktop, or audio)`) {
		t.Fatalf("error = %v, want the invalid --notify value rejected", err)
	}
}

// --notify is accepted for an agent that reports no session events: its
// channels carry what notify-send in the sandbox sends.
func TestBuildNotifyFlagForAgentWithoutDaemon(t *testing.T) {
	t.Setenv("AGENTS_SANDBOX_NOTIFY", "")
	ui := &termiotest.Mock{}
	cmd := buildRunCmd(ui)
	if err := cmd.Flags().Set(flagAgent, "pi"); err != nil {
		t.Fatalf("set agent: %v", err)
	}
	if err := cmd.Flags().Set(flagNotify, "desktop"); err != nil {
		t.Fatalf("set notify: %v", err)
	}
	var r *launcherconfig.Resolver

	opts, err := runoptions.Build(r.Config(), cmd, ui)

	if err != nil || !opts.Notify.Desktop {
		t.Fatalf("notify = %+v, %v; want the desktop channel on", opts.Notify, err)
	}
	if !strings.Contains(strings.Join(ui.InfoCalls, "\n"), "only notify-send") {
		t.Errorf("info calls = %v, want the limit explained", ui.InfoCalls)
	}
}

// TestRunNotifySpaceFormOffDisablesWatcherAndLeaksNothing pins F18 end to end:
// the space form `--notify off` must disable the notify watcher exactly like
// `--notify=off` and must not leak the word into the agent argv. It runs
// through execute, the only path that normalizes the space form before pflag
// parses (pflag's NoOptDefVal would otherwise leave the watcher on and forward
// "off" as a positional argument).
func TestRunNotifySpaceFormOffDisablesWatcherAndLeaksNothing(t *testing.T) {
	initTestProjectDir(t)

	mock := &msbtest.MockMsbClient{}
	sb := &msbtest.MockSandbox{}
	_, ui := setupRunMocks(t, mock, sb, cmdRun)

	if err := execute([]string{cmdRun, "--notify", "off"}, ui); err != nil {
		t.Fatalf("execute run --notify off: %v", err)
	}

	watcherStayedOff := slices.ContainsFunc(ui.VerboseCalls, func(line string) bool {
		return strings.Contains(line, "not starting notify watcher") && strings.Contains(line, "active false")
	})
	if !watcherStayedOff {
		t.Errorf("expected the notify watcher to stay off; verbose calls: %q", ui.VerboseCalls)
	}
	if strings.Contains(strings.Join(sb.AttachArgs, " "), "'off'") {
		t.Errorf("AttachArgs = %q, want the space-form value not to reach the agent argv", sb.AttachArgs)
	}
}

// TestRunNotifySpaceFormInvalidValueRejected pins that a value spelling the
// flag documents is consumed from the space form and rejected with the same
// error as --notify=<invalid>. --notify OFF matches the mode case-insensitively
// and --notify false is a boolean literal: both are taken as the value, then
// rejected by ParseOverride, instead of pflag taking the implicit "on" and
// leaking the word into the agent argv.
func TestRunNotifySpaceFormInvalidValueRejected(t *testing.T) {
	for _, value := range []string{"OFF", "false"} {
		t.Run(value, func(t *testing.T) {
			initTestProjectDir(t)

			mock := &msbtest.MockMsbClient{}
			sb := &msbtest.MockSandbox{}
			_, ui := setupRunMocks(t, mock, sb, cmdRun)

			err := execute([]string{cmdRun, "--notify", value}, ui)
			if err == nil || !strings.Contains(err.Error(), `invalid --notify value "`+value+`"`) {
				t.Fatalf("execute run --notify %s error = %v, want the invalid value rejected", value, err)
			}
		})
	}
}

// stubFirstRunMenu replaces the first-run menu with a no-op for the test, so an
// interactive run/shell test is not interrupted by the first-run setup prompt.
func stubFirstRunMenu(t *testing.T) {
	t.Helper()
	original := firstRunMenu
	firstRunMenu = func(loggerPrompterUI, *options.RunOptions, string, string) (learn.SetupReservation, error) {
		return learn.SetupReservation{}, nil
	}
	t.Cleanup(func() { firstRunMenu = original })
}

// captureSessionRun replaces the session-start seam with one that records the
// options the cmd boundary hands the session, so a test can assert the menu's
// outcome reaches the options session.Run actually consumes.
func captureSessionRun(t *testing.T) func() options.RunOptions {
	t.Helper()
	var captured options.RunOptions
	original := sessionRun
	sessionRun = func(_ context.Context, opts options.RunOptions, _ options.Mode, _ session.UI) error {
		captured = opts
		return nil
	}
	t.Cleanup(func() { sessionRun = original })
	return func() options.RunOptions { return captured }
}

// TestRunRecordsTheLauncherFlagsForTheResumeCommand pins that run hands the
// session the launcher flags set on its command line, global ones included and
// --agent and --rebuild left out, so the host resume command printed after the
// session repeats them.
func TestRunRecordsTheLauncherFlagsForTheResumeCommand(t *testing.T) {
	initTestProjectDir(t)
	stubFirstRunMenu(t)
	captured := captureSessionRun(t)
	root, _ := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{},
		cmdRun, "--agent", "codex", "--nested-virt", "-p", "3000", "--rebuild", "-y", "--", "resume", "abc")

	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}

	want := []string{"--nested-virt", "--port=3000", "--yes"}
	if got := captured().RelaunchFlags; !slices.Equal(got, want) {
		t.Errorf("RelaunchFlags = %q, want %q", got, want)
	}
}

// TestRunFirstRunMenuSetsLearn pins Review Focus 6: the outcome the first-run
// menu applies reaches the very options session.Run consumes, not a copy. The
// menu is stubbed so the test needs no host config or state dir.
func TestRunFirstRunMenuSetsLearn(t *testing.T) {
	initTestProjectDir(t)

	original := firstRunMenu
	firstRunMenu = func(_ loggerPrompterUI, opts *options.RunOptions, _, _ string) (learn.SetupReservation, error) {
		opts.Learn = true
		return learn.SetupReservation{}, nil
	}
	t.Cleanup(func() { firstRunMenu = original })

	captured := captureSessionRun(t)
	root, _ := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun)
	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if !captured().Learn {
		t.Error("session.Run did not see opts.Learn set by the first-run menu")
	}
}

// TestRunFirstRunMenuSeedsFromHostAndStartsLearning drives the PRODUCTION
// first-run seam end to end for UC4: with a host config the agent's provision
// rules select, the "learn from my host setup" choice must seed the per-slug
// managed scope AND start a learning session. It is the only test covering the
// seed call inside the production seam, so dropping or reordering that call
// fails here rather than only in the manual accept.
func TestRunFirstRunMenuSeedsFromHostAndStartsLearning(t *testing.T) {
	initTestProjectDir(t)
	enableLearnMode(t)

	captured := captureSessionRun(t)
	root, ui := setupRunMocks(
		t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--agent", "codex",
	)

	paths := configpaths.Get()
	hostHome, err := paths.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	hostConfigDir := filepath.Join(hostHome, ".codex")
	if err := os.MkdirAll(hostConfigDir, 0o755); err != nil {
		t.Fatalf("create host config dir: %v", err)
	}
	testutil.WriteFile(t, hostConfigDir, "config.toml", "model = \"gpt-5\"\n")
	testutil.WriteFile(t, hostConfigDir, "AGENTS.md", "# Project rules\n")

	slug := effectiveConfigSlugForTest(t, mustIdentity(t, "."))

	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		return string(firstrun.ChoiceLearnFromHost), nil
	}

	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}

	seeded := filepath.Join(paths.UserSlugConfigDir(slug), "codex", "config.toml")
	if _, err := os.Stat(seeded); err != nil {
		t.Errorf("the host-seed choice must write the per-slug managed config %s: %v", seeded, err)
	}
	instructionNotice := "first-run setup: copied 1 instruction file(s) into " + filepath.Dir(seeded)
	if !slices.Contains(ui.InfoCalls, instructionNotice) {
		t.Errorf("info messages = %q, want %q", ui.InfoCalls, instructionNotice)
	}
	if !captured().Learn {
		t.Error("session.Run did not see opts.Learn for the host-seed choice")
	}
}

// TestRunFirstRunMenuSaysCodexMayAskForASignInWhenNoKeyWasImported pins that
// setup warns before the session when a successful import left codex without a
// key, since its login store is never imported, and stays quiet when a provider
// key was imported or the import failed.
func TestRunFirstRunMenuSaysCodexMayAskForASignInWhenNoKeyWasImported(t *testing.T) {
	const message = "first-run setup: no key was imported; codex may ask for a sign-in when it starts"
	for name, test := range map[string]struct {
		config      string
		want        bool
		wantWarning string
	}{
		"no key": {
			config: "model = \"gpt-5\"\n",
			want:   true,
		},
		"imported key": {
			config: "[model_providers.corp]\nbase_url = \"https://llm.corp.example/v1\"\n" +
				"experimental_bearer_token = \"sk-corp-secret-value\"\n",
			want: false,
		},
		"failed import": {
			config:      "model =\n",
			want:        false,
			wantWarning: "seeding from your host config was incomplete",
		},
	} {
		t.Run(name, func(t *testing.T) {
			initTestProjectDir(t)
			enableLearnMode(t)
			enableStrictConfigTransfer(t)
			captureSessionRun(t)
			root, ui := setupRunMocks(
				t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--agent", "codex",
			)
			hostHome, err := configpaths.Get().UserHomeDir()
			if err != nil {
				t.Fatalf("UserHomeDir: %v", err)
			}
			hostConfigDir := filepath.Join(hostHome, ".codex")
			if err := os.MkdirAll(hostConfigDir, 0o755); err != nil {
				t.Fatalf("create host config dir: %v", err)
			}
			testutil.WriteFile(t, hostConfigDir, "config.toml", test.config)
			ui.IsInteractiveResult = true
			ui.SelectFn = learnFromHostAndAccept

			if err := root.Execute(); err != nil {
				t.Fatalf("run: %v", err)
			}

			if got := slices.Contains(ui.InfoCalls, message); got != test.want {
				t.Errorf("info messages = %q, contains sign-in notice = %v, want %v", ui.InfoCalls, got, test.want)
			}
			if test.wantWarning != "" &&
				!strings.Contains(strings.Join(ui.WarnCalls, "\n"), test.wantWarning) {
				t.Errorf("warnings = %q, want %q", ui.WarnCalls, test.wantWarning)
			}
			if strings.Contains(strings.Join(ui.InfoCalls, "\n"), "sk-corp-secret-value") {
				t.Errorf("info messages = %q, leaked the provider key", ui.InfoCalls)
			}
		})
	}
}

// TestRunFirstRunMenuSeedsPiSettingsAndStartsLearning drives the production
// seam for pi's settings-only unit: the menu choice seeds the per-slug managed
// scope, pi's own state stays out of the copy, and the settings a host copy
// may run are named in the left-out report. The learning session starts like
// for every harness the strict transfer seeds.
func TestRunFirstRunMenuSeedsPiSettingsAndStartsLearning(t *testing.T) {
	initTestProjectDir(t)
	enableLearnMode(t)
	enableStrictConfigTransfer(t)

	captured := captureSessionRun(t)
	root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--agent", "pi")

	paths := configpaths.Get()
	hostHome, err := paths.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	hostConfigDir := filepath.Join(hostHome, ".pi", "agent")
	if err := os.MkdirAll(hostConfigDir, 0o755); err != nil {
		t.Fatalf("create host config dir: %v", err)
	}
	testutil.WriteFile(t, hostConfigDir, "settings.json", `{
		"theme": "dark",
		"quietStartup": true,
		"lastChangelogVersion": "1.12.0",
		"packages": ["npm:@example/pi-tools@1.0.0"],
		"httpProxy": "http://proxy.example:8080"
	}`)

	slug := effectiveConfigSlugForTest(t, mustIdentity(t, "."))

	ui.IsInteractiveResult = true
	ui.SelectFn = learnFromHostAndAccept

	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}

	seeded := filepath.Join(paths.UserSlugConfigDir(slug), "pi", "settings.json")
	content, err := os.ReadFile(seeded)
	if err != nil {
		t.Fatalf("the host-seed choice must write the per-slug managed config %s: %v", seeded, err)
	}
	for _, want := range []string{`"theme": "dark"`, `"quietStartup": true`} {
		if !strings.Contains(string(content), want) {
			t.Errorf("managed settings = %s, want %s", content, want)
		}
	}
	for _, absent := range []string{"lastChangelogVersion", "packages", "httpProxy"} {
		if strings.Contains(string(content), absent) {
			t.Errorf("managed settings = %s, want no %s", content, absent)
		}
	}

	report := "  " + seeded + "\n    packages: "
	wantInfos := []string{
		"first-run setup: left out what pi recorded about its own use on your host: lastChangelogVersion",
	}
	for _, want := range wantInfos {
		if !slices.Contains(ui.InfoCalls, want) {
			t.Errorf("info messages = %q, want %q", ui.InfoCalls, want)
		}
	}
	var reports []string
	for _, info := range ui.InfoCalls {
		if strings.Contains(info, report) && strings.Contains(info, "\n    httpProxy: ") {
			reports = append(reports, info)
		}
	}
	// Once at the end of setup and once more after the session.
	if len(reports) != 2 || reports[0] != reports[1] {
		t.Errorf("info messages = %q, want the not-imported list twice", ui.InfoCalls)
	}
	if !captured().Learn {
		t.Error("session.Run did not see opts.Learn for the host-seed choice")
	}
}

func TestRunLearningSkipsTheFirstRunMenu(t *testing.T) {
	for _, learningMode := range []string{"explicit", "continued"} {
		t.Run(learningMode, func(t *testing.T) {
			initTestProjectDir(t)
			enableLearnMode(t)
			args := []string{cmdRun}
			if learningMode == "explicit" {
				args = append(args, "--learn")
			}
			stubOfferUnfinishedLearn(t, learningMode == "continued")
			captured := captureSessionRun(t)
			root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, args...)
			ui.IsInteractiveResult = true
			ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
				t.Fatal("first-run setup must not interrupt a learning run")
				return "", nil
			}
			if err := root.Execute(); err != nil {
				t.Fatal(err)
			}
			if !captured().Learn || captured().Setup {
				t.Fatalf("session should run in %s learning mode without setup", learningMode)
			}
		})
	}
}

func TestRunSetupRetriesUnchangedHostSeed(t *testing.T) {
	initTestProjectDir(t)
	enableLearnMode(t)
	enableStrictConfigTransfer(t)
	captured := captureSessionRun(t)
	root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--agent", "opencode2")
	paths := configpaths.Get()
	hostHome, err := paths.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	slug := effectiveConfigSlugForTest(t, mustIdentity(t, "."))
	const source = `{"share":"disabled","mcp":{"srv":{"type":"remote"}}}`
	hostConfigDir := filepath.Join(hostHome, ".config", "opencode")
	if err := os.MkdirAll(hostConfigDir, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, hostConfigDir, "opencode.jsonc", source)
	managed := filepath.Join(paths.UserSlugConfigDir(slug), "opencode2", "opencode.jsonc")
	ui.IsInteractiveResult = true
	// An edit while the summary is open refuses the import.
	ui.SelectFn = func(prompt string, choices []termio.Choice, defaultKey string) (string, error) {
		if strings.HasPrefix(prompt, "Import `") {
			content, err := os.ReadFile(filepath.Join(hostConfigDir, "opencode.jsonc"))
			if err != nil {
				return "", err
			}
			testutil.WriteFile(t, hostConfigDir, "opencode.jsonc", string(content)+" ")
		}
		return learnFromHostAndAccept(prompt, choices, defaultKey)
	}
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(managed); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("initial refusal should leave no config: %v", err)
	}
	const retryHint = "agents-sandbox run --agent opencode2 --setup"
	assertWarnContains(t, ui, retryHint)
	if strings.Contains(strings.Join(ui.InfoCalls, "\n"), "copied 0 instruction file(s)") {
		t.Errorf("no instruction files were copied: %q", ui.InfoCalls)
	}
	root.SetArgs([]string{cmdRun, "--agent", "opencode2", "--setup"})
	ui.WarnCalls = nil
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	assertWarnContains(t, ui, "seeding from your host config was incomplete")
	assertWarnContains(t, ui, "learning session will start with the configuration in place after the import attempt")
	if strings.Contains(strings.Join(ui.WarnCalls, "\n"), retryHint) {
		t.Errorf("explicit setup should not tell the user to reopen setup: %q", ui.WarnCalls)
	}
	if !captured().Learn {
		t.Error("an incomplete import should still start learning")
	}
	// An independent user setting authorizes the previously refused path without
	// changing the source or deleting the recorded first-run choice.
	if err := os.MkdirAll(paths.UserSlugConfigDir(slug), 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(
		t,
		paths.UserSlugConfigDir(slug),
		"config.yaml",
		"learn:\n  safe-key-patterns:\n    opencode2: [mcp.srv.**]\n",
	)
	independent := filepath.Join(paths.UserConfigDir(), "opencode2")
	if err := os.MkdirAll(independent, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, independent, "opencode-extra.jsonc", `{"snapshot":false}`)
	ui.SelectFn = func(question string, choices []termio.Choice, defaultKey string) (string, error) {
		if strings.HasPrefix(question, "Import `") {
			return learnFromHostAndAccept(question, choices, defaultKey)
		}
		if !strings.Contains(question, "existing launcher configuration") {
			t.Errorf("setup prompt does not explain existing config: %q", question)
		}
		if !strings.Contains(question, "Imports are shared with other clones") ||
			!strings.Contains(question, "take precedence over a legacy directory") {
			t.Errorf("setup prompt does not explain cross-checkout config effects: %q", question)
		}
		return string(firstrun.ChoiceLearnFromHost), nil
	}
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(captured().RelaunchFlags, "--setup") {
		t.Error("the resume command must not reopen setup")
	}
	content, err := os.ReadFile(managed)
	if err != nil || !strings.Contains(string(content), `"srv"`) {
		t.Fatalf("retry should seed the same source: %q, %v", content, err)
	}
	ui.SelectFn = func(question string, choices []termio.Choice, defaultKey string) (string, error) {
		if !strings.Contains(question, managed) || defaultKey != string(firstrun.ChoiceLearnByUsing) {
			t.Errorf(
				"existing config should be named and the host import should not be the default: %q, %q",
				question,
				defaultKey,
			)
		}
		for _, choice := range choices {
			if choice.Key == string(firstrun.ChoiceLearnFromHost) {
				t.Error("the blocked host import should not be offered")
			}
		}
		return string(firstrun.ChoiceLearnByUsing), nil
	}
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	afterRetry, err := os.ReadFile(managed)
	if err != nil || string(afterRetry) != string(content) {
		t.Fatalf("setup must keep the existing config: %q, %v", afterRetry, err)
	}
}

func TestRunSetupRequiresAnInteractiveAttach(t *testing.T) {
	for _, test := range []struct {
		name        string
		args        []string
		gate        bool
		interactive bool
		hasTerminal bool
		want        string
	}{
		{name: "learn", args: []string{"--learn"}, gate: true, interactive: true, want: "cannot be combined with --learn"},
		{name: "preview", args: []string{"--dry-run"}, gate: true, interactive: true, want: "requires a run that attaches"},
		{name: "skip vm", args: []string{"--dry-run-vm"}, gate: true, interactive: true, want: "requires a run that attaches"},
		{name: "serve only", args: []string{"--serve-only"}, gate: true, interactive: true, want: "requires a run that attaches"},
		{name: "noninteractive", args: nil, gate: true, want: "requires an interactive terminal"},
		{
			name: "yes", args: []string{"--yes"}, gate: true, hasTerminal: true,
			want: "--setup cannot be combined with --yes: setup asks questions that --yes does not answer",
		},
		{name: "yes without a terminal", args: []string{"--yes"}, gate: true, want: "requires an interactive terminal"},
		{
			name: "removed agent", args: []string{"--agent", "opencode"},
			gate: true, interactive: true, want: `agent "opencode" was removed`,
		},
		{name: "unknown agent", args: []string{"--agent", "no-such-agent"}, gate: true, interactive: true, want: `unknown agent "no-such-agent"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			initTestProjectDir(t)
			t.Setenv("AGENTS_SANDBOX_EXPERIMENTAL_LEARN_MODE", strconv.FormatBool(test.gate))
			args := append([]string{cmdRun, "--agent", "opencode2", "--setup"}, test.args...)
			root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, args...)
			ui.IsInteractiveResult = test.interactive
			ui.HasTerminalResult = test.hasTerminal
			prepare := prepareMSBRuntime
			prepareMSBRuntime = func(context.Context, termio.Logger, string) error {
				t.Fatal("an invalid setup request must not prepare the runtime")
				return nil
			}
			t.Cleanup(func() { prepareMSBRuntime = prepare })
			err := root.Execute()
			if err == nil {
				t.Fatalf("run error = nil, want %q", test.want)
			}
			if !strings.Contains(err.Error(), test.want) {
				t.Errorf("run error message:\n%s", cmp.Diff(test.want, err.Error()))
			}
		})
	}
}

// TestRunSetupActivatesLearnModeForThatRun pins that asking for the setup menu
// is enough: it opens and its learning choice starts a learning session while
// experimental.learn-mode is explicitly off.
func TestRunSetupActivatesLearnModeForThatRun(t *testing.T) {
	initTestProjectDir(t)
	t.Setenv("AGENTS_SANDBOX_EXPERIMENTAL_LEARN_MODE", "false")
	root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--setup")
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		return string(firstrun.ChoiceLearnByUsing), nil
	}
	captured := captureSessionRun(t)

	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}

	if !captured().Learn {
		t.Error("the setup menu's learning choice should start a learning session")
	}
}

func TestRunSetupCopiesInstructionFilesAndNamesKeptOnes(t *testing.T) {
	initTestProjectDir(t)
	enableLearnMode(t)
	root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{},
		cmdRun, "--agent", "claude-code", "--setup")
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		return string(firstrun.ChoiceLearnFromHost), nil
	}
	writeFirstRunHostConfig(t, "claude", "CLAUDE.md", "# rules\n")
	writeFirstRunHostConfig(t, "claude/skills/deploy", "SKILL.md", "# deploy\n")
	slug := effectiveConfigSlugForTest(t, mustIdentity(t, "."))
	managedDir := filepath.Join(configpaths.Get().UserSlugConfigDir(slug), "claude")
	if err := os.MkdirAll(managedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, managedDir, "CLAUDE.md", "# managed\n")
	sessionErr := errors.New("test session finished")
	originalRun := sessionRun
	sessionRun = func(context.Context, options.RunOptions, options.Mode, session.UI) error { return sessionErr }
	t.Cleanup(func() { sessionRun = originalRun })

	if err := root.Execute(); !errors.Is(err, sessionErr) {
		t.Fatalf("run error = %v, want the session result", err)
	}

	for _, want := range []string{
		"first-run setup: copied 1 instruction file(s) into " + managedDir,
		"first-run setup: kept your managed " + filepath.Join(managedDir, "CLAUDE.md") + " instead of the host copy",
	} {
		if !slices.Contains(ui.InfoCalls, want) {
			t.Errorf("info messages = %q, want %q", ui.InfoCalls, want)
		}
	}
}

func TestRunSetupReportsInstructionFilesWithSymlinkedDestinations(t *testing.T) {
	initTestProjectDir(t)
	enableLearnMode(t)
	root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{},
		cmdRun, "--agent", "claude-code", "--setup")
	ui.IsInteractiveResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		return string(firstrun.ChoiceLearnFromHost), nil
	}
	writeFirstRunHostConfig(t, "claude/commands/team", "review.md", "Host review\n")
	writeFirstRunHostConfig(t, "claude/skills/deploy", "SKILL.md", "Host deploy\n")
	slug := effectiveConfigSlugForTest(t, mustIdentity(t, "."))
	managedDir := filepath.Join(configpaths.Get().UserSlugConfigDir(slug), "claude")
	if err := os.MkdirAll(managedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	commandsTarget, skillsTarget := t.TempDir(), t.TempDir()
	if err := os.Symlink(commandsTarget, filepath.Join(managedDir, "commands")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(skillsTarget, filepath.Join(managedDir, "skills")); err != nil {
		t.Fatal(err)
	}
	captureSessionRun(t)

	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}

	infos := strings.Join(ui.InfoCalls, "\n")
	for _, path := range []string{
		filepath.Join(managedDir, "commands", "team", "review.md"),
		filepath.Join(managedDir, "skills", "deploy"),
	} {
		want := "first-run setup: agents-sandbox did not copy the host instruction file or skill to " + path +
			" because its managed destination path goes through a symlink"
		if !strings.Contains(infos, want) {
			t.Errorf("info messages = %q, want %q", ui.InfoCalls, want)
		}
	}
	if strings.Contains(infos, "kept your managed") {
		t.Errorf("info messages call a missing mirror copy kept: %q", ui.InfoCalls)
	}
}

func TestRunSeedAsksPerSkillWithScripts(t *testing.T) {
	for name, extraArgs := range map[string][]string{"first run": nil, "reopened setup": {"--setup"}} {
		t.Run(name, func(t *testing.T) {
			initTestProjectDir(t)
			enableLearnMode(t)
			captureSessionRun(t)
			args := append([]string{cmdRun, "--agent", "claude-code"}, extraArgs...)
			root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, args...)
			ui.IsInteractiveResult = true
			ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
				return string(firstrun.ChoiceLearnFromHost), nil
			}
			ui.ConfirmFn = func(prompt string) bool { return strings.Contains(prompt, "skills/deploy") }
			for _, skill := range []string{"deploy", "release"} {
				writeFirstRunHostConfig(t, "claude/skills/"+skill, "SKILL.md", "# skill\n")
				writeFirstRunHostConfig(t, "claude/skills/"+skill+"/scripts", "run.sh", "#!/bin/sh\n")
			}
			slug := effectiveConfigSlugForTest(t, mustIdentity(t, "."))
			skillsDir := filepath.Join(configpaths.Get().UserSlugConfigDir(slug), "claude", "skills")

			if err := root.Execute(); err != nil {
				t.Fatalf("run: %v", err)
			}

			want := "Copy the skill \"skills/deploy\" from your host? It holds more than Markdown:\n" +
				"  \"SKILL.md\"\n  \"scripts/run.sh\"\n" +
				"The agent can run its scripts in the sandbox; agents-sandbox has not reviewed them. " +
				"No leaves the skill on your host."
			if len(ui.ConfirmCalls) != 2 || ui.ConfirmCalls[0] != want {
				t.Errorf("questions = %q, want one per skill, first %q", ui.ConfirmCalls, want)
			}
			if _, err := os.Stat(filepath.Join(skillsDir, "deploy", "scripts", "run.sh")); err != nil {
				t.Errorf("the accepted skill was not copied: %v", err)
			}
			if _, err := os.Stat(filepath.Join(skillsDir, "release")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the declined skill was copied: %v", err)
			}
			leftOut := "  " + filepath.Join(skillsDir, "release") + "\n    skill `skills/release`: you left it out"
			if infos := strings.Join(ui.InfoCalls, "\n"); !strings.Contains(infos, leftOut) {
				t.Errorf("info messages = %q, want %q", ui.InfoCalls, leftOut)
			}
		})
	}
}

func TestRunWithoutATerminalAsksAboutNoSkill(t *testing.T) {
	for name, extraArgs := range map[string][]string{"attach": nil, "yes": {"--yes"}, "preview": {"--dry-run"}} {
		t.Run(name, func(t *testing.T) {
			initTestProjectDir(t)
			enableLearnMode(t)
			captureSessionRun(t)
			args := append([]string{cmdRun, "--agent", "claude-code"}, extraArgs...)
			root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, args...)
			ui.ConfirmResult = true
			writeFirstRunHostConfig(t, "claude/skills/deploy", "run.sh", "#!/bin/sh\n")
			slug := effectiveConfigSlugForTest(t, mustIdentity(t, "."))

			if err := root.Execute(); err != nil {
				t.Fatalf("run: %v", err)
			}

			managed := filepath.Join(configpaths.Get().UserSlugConfigDir(slug), "claude")
			if _, err := os.Stat(managed); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("a run without a terminal imported from the host: %v", err)
			}
		})
	}
}

func TestSeedOptionsOffersSkillsOnlyInteractively(t *testing.T) {
	initTestProjectDir(t)
	setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun)
	paths := configpaths.Get()
	if seedOptions(&termiotest.Mock{}, paths, "slug", "claude-code", newNodeAddition(paths)).ImportSkill != nil {
		t.Error("a non-interactive seed must not offer skills")
	}
}

func TestImportSkillNeedsAnAnswerAndEscapesNames(t *testing.T) {
	offer := firstrun.SkillOffer{Name: "skills/a\n", Files: []string{"b\x1b[2J", "c\n", `c\n`}}
	if importSkill(
		&termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true, ConfirmErr: errors.New("no answer")},
		offer,
	) {
		t.Error("a failed question must not count as a yes")
	}
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}
	if !importSkill(ui, offer) {
		t.Error("a yes must import the skill")
	}
	for _, want := range []string{`"skills/a\n"`, "\n  \"b\\x1b[2J\"\n  \"c\\n\"\n  \"c\\\\n\"\n"} {
		if prompt := ui.ConfirmCalls[0]; !strings.Contains(prompt, want) {
			t.Errorf("prompt = %q, want %q", prompt, want)
		}
	}
}

func TestRunSetupLeavesPendingLearningForReview(t *testing.T) {
	initTestProjectDir(t)
	enableLearnMode(t)
	root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--setup")
	ui.IsInteractiveResult = true
	key := learnTestKey(t)
	seedLearnState(t, key, state.LearnSession{HomeVolume: "pending-home"})
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		t.Fatal("pending review must be reported before the menu opens")
		return "", nil
	}
	prepare := prepareMSBRuntime
	prepareMSBRuntime = func(context.Context, termio.Logger, string) error {
		t.Fatal("pending review must be reported before runtime setup")
		return nil
	}
	t.Cleanup(func() { prepareMSBRuntime = prepare })
	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "config learn --agent "+key.Agent) {
		t.Fatalf("setup should direct the user to the pending review: %v", err)
	}
	saved, err := state.ReadState(key)
	if err != nil || saved.Learn == nil || saved.Learn.HomeVolume != "pending-home" {
		t.Fatalf("setup must keep the pending session: %+v, %v", saved, err)
	}
}

func TestRunSetupRefusesAnIdentityChangeDuringTheMenu(t *testing.T) {
	for _, change := range []string{"checkout", "config scope", "unreadable"} {
		t.Run(change, func(t *testing.T) {
			initTestProjectDir(t)
			enableLearnMode(t)
			root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--setup")
			ui.IsInteractiveResult = true
			identity := mustIdentity(t, ".")
			paths := configpaths.Get()
			slug := effectiveConfigSlugForTest(t, identity)
			hostHome, err := paths.UserHomeDir()
			if err != nil {
				t.Fatal(err)
			}
			hostConfigDir := filepath.Join(hostHome, ".config", "opencode")
			if err := os.MkdirAll(hostConfigDir, 0o755); err != nil {
				t.Fatal(err)
			}
			testutil.WriteFile(t, hostConfigDir, "opencode.jsonc", `{"share":"disabled"}`)
			original := resolveIdentity
			t.Cleanup(func() { resolveIdentity = original })
			identityErr := errors.New("identity cannot be read")
			ui.SelectFn = func(_ string, choices []termio.Choice, _ string) (string, error) {
				if !slices.ContainsFunc(choices, func(choice termio.Choice) bool {
					return choice.Key == string(firstrun.ChoiceLearnFromHost)
				}) {
					t.Fatal("the setup must offer the valid host import before the identity changes")
				}
				resolveIdentity = func(string) (git.Identity, error) {
					switch change {
					case "checkout":
						identity.CheckoutSlug = "another-checkout"
					case "config scope":
						identity.RepoSlug = "another-repository"
					case "unreadable":
						return git.Identity{}, identityErr
					}
					return identity, nil
				}
				return string(firstrun.ChoiceLearnFromHost), nil
			}
			run := sessionRun
			sessionRun = func(context.Context, options.RunOptions, options.Mode, session.UI) error {
				t.Fatal("setup must not provision after the identity changes")
				return nil
			}
			t.Cleanup(func() { sessionRun = run })
			err = root.Execute()
			if change == "unreadable" {
				if !errors.Is(err, identityErr) {
					t.Fatalf("setup should report the identity error: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "project identity changed") {
				t.Fatalf("setup should refuse the changed identity: %v", err)
			}
			managed := filepath.Join(paths.UserSlugConfigDir(slug), "opencode2", "opencode.jsonc")
			if _, statErr := os.Stat(managed); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("setup must not import host config after the identity changes: %v", statErr)
			}
		})
	}
}

func TestRunSetupRechecksReviewBeforeImportAndProvisioning(t *testing.T) {
	initTestProjectDir(t)
	enableLearnMode(t)
	enableStrictConfigTransfer(t)
	root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--setup")
	ui.IsInteractiveResult = true
	paths := configpaths.Get()
	identity := mustIdentity(t, ".")
	slug := effectiveConfigSlugForTest(t, identity)
	hostHome, err := paths.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	hostConfigDir := filepath.Join(hostHome, ".config", "opencode")
	if err := os.MkdirAll(hostConfigDir, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, hostConfigDir, "opencode.jsonc", `{"share":"disabled"}`)
	key := learnTestKey(t)
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		seedLearnState(t, key, state.LearnSession{HomeVolume: "pending-home", ArtefactPath: "capture.json"})
		return string(firstrun.ChoiceLearnFromHost), nil
	}
	run := sessionRun
	sessionRun = func(context.Context, options.RunOptions, options.Mode, session.UI) error {
		t.Fatal("setup must not provision over a pending review")
		return nil
	}
	t.Cleanup(func() { sessionRun = run })
	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "config learn --agent "+key.Agent) {
		t.Fatalf("setup should direct the user to the pending review: %v", err)
	}
	managed := filepath.Join(paths.UserSlugConfigDir(slug), "opencode2", "opencode.jsonc")
	if _, err := os.Stat(managed); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("setup must not seed before reserving ownership: %v", err)
	}
	saved, err := state.ReadState(key)
	if err != nil || saved.Learn == nil || saved.Learn.ArtefactPath != "capture.json" {
		t.Fatalf("setup must keep the review it found: %+v, %v", saved, err)
	}
	assertSetupOwnerAvailable(t, key)
}

func TestRunFirstRunMenuLeavesReviewSavedWhileChoosing(t *testing.T) {
	for _, choice := range []firstrun.Choice{firstrun.ChoiceLearnFromHost, firstrun.ChoiceManual} {
		t.Run(string(choice), func(t *testing.T) {
			initTestProjectDir(t)
			enableLearnMode(t)
			enableStrictConfigTransfer(t)
			root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun)
			writeFirstRunHostConfig(t, "config/opencode", "opencode.jsonc", `{"share":"disabled"}`)
			slug := effectiveConfigSlugForTest(t, mustIdentity(t, "."))
			key := learnTestKey(t)
			review := state.LearnSession{HomeVolume: "pending-home", ArtefactPath: "capture.json"}
			ui.IsInteractiveResult = true
			ui.ConfirmResult = true
			ui.SelectFn = func(_ string, choices []termio.Choice, _ string) (string, error) {
				if !slices.ContainsFunc(choices, func(item termio.Choice) bool { return item.Key == string(choice) }) {
					t.Fatalf("menu did not offer %s", choice)
				}
				release, err := learn.ClaimSession(key)
				if err != nil {
					t.Fatal(err)
				}
				defer release()
				seedLearnState(t, key, review)
				return string(choice), nil
			}
			captured := captureSessionRun(t)
			if err := root.Execute(); err != nil {
				t.Fatal(err)
			}
			if opts := captured(); opts.Learn || (opts.ProvisionHostConfig != nil && *opts.ProvisionHostConfig) {
				t.Fatal("the run should proceed without starting setup")
			}
			if !containsSubstring(ui.WarnCalls, learn.ReviewCommand(key.Agent)) {
				t.Fatalf("warnings = %v, want a review hint", ui.WarnCalls)
			}
			managed := filepath.Join(configpaths.Get().UserSlugConfigDir(slug), "opencode2", "opencode.jsonc")
			if _, err := os.Stat(managed); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("first-run setup must not import host config: %v", err)
			}
			if _, decided, err := firstrun.ReadFirstRun(slug, key.Agent); err != nil || decided {
				t.Fatalf("first-run setup must not record a decision: decided=%v, err=%v", decided, err)
			}
			saved, found, err := learn.ReadSession(key)
			if err != nil || !found || saved.ArtefactPath != review.ArtefactPath {
				t.Fatalf("first-run setup must keep the review: %+v, %v", saved, err)
			}
			assertSetupOwnerAvailable(t, key)
		})
	}
}

// TestRunSetupKeepsAReleasedCopyAndReleasesItsReservation pins that a
// learning setup whose resolved raw copy is off starts the session on the
// resolved setting, under its own reservation, which setup keeps ownership of
// past the prepared VM.
func TestRunSetupKeepsAReleasedCopyAndReleasesItsReservation(t *testing.T) {
	t.Chdir(newOriginClone(t))
	enableLearnMode(t)
	t.Setenv("AGENTS_SANDBOX_PROVISION_HOST_CONFIG", "false")
	root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--setup")
	key := learnTestKey(t)
	asked := stubOfferUnfinishedLearn(t, true)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(question string, _ []termio.Choice, _ string) (string, error) {
		assertSetupOwnerAvailable(t, key)
		return string(firstrun.ChoiceLearnByUsing), nil
	}
	sessionErr := errors.New("test session failed")
	run := sessionRun
	sessionRun = func(ctx context.Context, opts options.RunOptions, _ options.Mode, _ session.UI) error {
		if !opts.Learn || opts.ProvisionHostConfig == nil || *opts.ProvisionHostConfig {
			t.Fatalf("setup should start learning with the resolved raw copy off, got %+v", opts)
		}
		if ctx == nil {
			t.Fatal("the session did not receive a context")
		}
		other := state.Key{Slug: "another-checkout", Agent: key.Agent}
		if err := learn.VerifySetupReservation(ctx, other); err == nil {
			t.Fatal("the session context did not carry the reservation for the selected checkout")
		}
		// Setup keeps ownership past the point the VM is prepared.
		opts.StartMaintenance(ctx)
		if release, err := learn.ClaimSession(key); !errors.Is(err, learn.ErrSessionOwned) {
			if err == nil {
				release()
			}
			t.Fatalf("setup must still own the session: %v", err)
		}
		// With the reservation, capture checks for a review instead of
		// trying to claim the owner lock held by this same invocation.
		seedLearnState(t, key, state.LearnSession{HomeVolume: "pending-home"})
		learning := learn.Passive(network.Policy{})
		defer learning.Close()
		if _, err := learning.CaptureBaseline(ctx, key, key.Agent); err == nil ||
			!strings.Contains(err.Error(), "review the pending learning session") {
			t.Fatalf("baseline capture did not reuse the setup reservation: %v", err)
		}
		return sessionErr
	}
	t.Cleanup(func() { sessionRun = run })
	if err := root.Execute(); !errors.Is(err, sessionErr) {
		t.Fatalf("run error = %v, want the session failure", err)
	}
	if len(*asked) != 0 {
		t.Errorf("setup offered to continue a learning session: %v", *asked)
	}
	assertSetupOwnerAvailable(t, key)
}

// TestRunSetupRefusesLearningWhileTheEnvOwnsTheRawCopy pins that an
// environment-set raw copy refuses the menu's learning choice without asking,
// and that the refusal leaves no question, no decision, and no reservation
// behind: unsetting the variable is the way back.
func TestRunSetupRefusesLearningWhileTheEnvOwnsTheRawCopy(t *testing.T) {
	t.Chdir(newOriginClone(t))
	enableLearnMode(t)
	t.Setenv("AGENTS_SANDBOX_PROVISION_HOST_CONFIG", "true")
	root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--setup")
	key := learnTestKey(t)
	ui.IsInteractiveResult = true
	ui.SelectFn = func(question string, _ []termio.Choice, _ string) (string, error) {
		if !strings.Contains(question, "Raw host provisioning is already enabled") {
			t.Errorf("setup prompt = %q, want the raw provisioning notice", question)
		}
		return string(firstrun.ChoiceLearnByUsing), nil
	}
	run := sessionRun
	sessionRun = func(ctx context.Context, opts options.RunOptions, _ options.Mode, _ session.UI) error {
		if opts.Learn {
			t.Fatal("a learning choice must not start a session while the env owns the raw copy")
		}
		if _, owned := ctx.Value(setupStateKey{}).(learn.SetupReservation); owned {
			t.Fatal("the refused choice must not reserve the session")
		}
		return nil
	}
	t.Cleanup(func() { sessionRun = run })
	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}
	assertWarnContains(t, ui, "AGENTS_SANDBOX_PROVISION_HOST_CONFIG environment variable")
	assertSetupOwnerAvailable(t, key)
}

func TestRunSetupDoesNotProvisionWithoutARecordedChoice(t *testing.T) {
	for _, choose := range []bool{false, true} {
		t.Run(strconv.FormatBool(choose), func(t *testing.T) {
			initTestProjectDir(t)
			enableLearnMode(t)
			root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--setup")
			key := learnTestKey(t)
			ui.IsInteractiveResult = true
			ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
				if !choose {
					return "", errors.New("terminal closed")
				}
				// Invalidate the decision store after the prompt read it, so
				// recording the choice fails after setup takes ownership.
				testutil.WriteFile(t, configpaths.Get().UserStateDir(), "state.yaml", "[")
				return string(firstrun.ChoiceLearnByUsing), nil
			}
			run := sessionRun
			sessionRun = func(context.Context, options.RunOptions, options.Mode, session.UI) error {
				t.Fatal("setup must not provision without a recorded choice")
				return nil
			}
			t.Cleanup(func() { sessionRun = run })
			err := root.Execute()
			if choose {
				if !errors.Is(err, state.ErrStateUnparsable) {
					t.Fatalf("run error = %v, want an unreadable decision store", err)
				}
			} else {
				if err == nil || !strings.Contains(err.Error(), "setup ended without a choice") {
					t.Fatalf("run error = %v, want an absent setup choice", err)
				}
				assertWarnContains(t, ui, "terminal closed")
			}
			assertSetupOwnerAvailable(t, key)
		})
	}
}

func TestRunSetupKeepsAnInstalledChoiceAndReservationAfterDurabilityFailure(t *testing.T) {
	for _, setup := range []string{"first run", "--setup"} {
		t.Run(setup, func(t *testing.T) {
			initTestProjectDir(t)
			enableLearnMode(t)
			args := []string{cmdRun}
			if setup == "--setup" {
				args = append(args, setup)
			}
			root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, args...)
			key := learnTestKey(t)
			ui.IsInteractiveResult = true
			ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
				t.Cleanup(state.OverrideStateWriteForTest(func(path string, data []byte) error {
					if err := atomicwrite.WriteFile(path, data); err != nil {
						return err
					}
					return fmt.Errorf("sync dir: %w", atomicwrite.ErrInstalled)
				}))
				return string(firstrun.ChoiceLearnByUsing), nil
			}
			originalRun := sessionRun
			sessionErr := errors.New("test session finished")
			sessionRun = func(ctx context.Context, opts options.RunOptions, _ options.Mode, _ session.UI) error {
				if !opts.Learn {
					t.Fatal("an installed setup decision must start learning")
				}
				if err := learn.VerifySetupReservation(ctx, key); err != nil {
					t.Fatalf("run did not receive the setup reservation: %v", err)
				}
				if release, err := learn.ClaimSession(key); !errors.Is(err, learn.ErrSessionOwned) {
					if err == nil {
						release()
					}
					t.Fatalf("setup must still own the session: %v", err)
				}
				return sessionErr
			}
			t.Cleanup(func() { sessionRun = originalRun })
			if err := root.Execute(); !errors.Is(err, sessionErr) {
				t.Fatalf("run error = %v, want the session result", err)
			}
			assertWarnContains(t, ui, "durability")
			assertSetupOwnerAvailable(t, key)
		})
	}
}

func assertSetupOwnerAvailable(t *testing.T, key state.Key) {
	t.Helper()
	release, err := learn.ClaimSession(key)
	if err != nil {
		t.Fatalf("the setup owner lock should be available: %v", err)
	}
	release()
}

// learnFromHostAndAccept answers the first-run menu with the host import, the
// import summary with accept, and an unreviewed setting with take over.
func learnFromHostAndAccept(prompt string, _ []termio.Choice, _ string) (string, error) {
	switch {
	case strings.HasPrefix(prompt, "Import `"):
		return summaryAccept, nil
	case strings.HasPrefix(prompt, "`"):
		return settingTake, nil
	}
	return string(firstrun.ChoiceLearnFromHost), nil
}

// answerSeed answers the first-run menu with the host import, and each later
// selection with the next of answers.
func answerSeed(ui *termiotest.Mock, summaries *[]string, answers ...string) {
	ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		if !strings.HasPrefix(prompt, "Import ") && !strings.HasPrefix(prompt, "`") {
			return string(firstrun.ChoiceLearnFromHost), nil
		}
		*summaries = append(*summaries, prompt)
		if len(answers) == 0 {
			return "", errors.New("no answer left")
		}
		answer := answers[0]
		answers = answers[1:]
		return answer, nil
	}
}

// TestRunFirstRunSeedShowsTheImportSummary drives the production seed for
// opencode2 through the import summary: it names every setting and no secret,
// an accepted summary takes what is recommended, a switched program is saved as
// a pattern, "import nothing" installs nothing, and the report says so.
func TestRunFirstRunSeedShowsTheImportSummary(t *testing.T) {
	const config = `{"share":"disabled","theme":"x","mcp":{"servers":{` +
		`"jira":{"type":"remote","url":"https://jira.example.com/m","headers":{"Cookie":"session-AAAAAAAA"}},` +
		`"docs":{"type":"remote","url":"https://mcp.example.com/mcp",` +
		`"headers":{"Authorization":"Bearer tok-AAAAAAAAAAAA"}},` +
		`"srv":{"type":"local","command":["npx","server"],"pool":"x"}}}}`
	for name, test := range map[string]struct {
		answers     []string
		numbers     string
		wantManaged []string
		wantAbsent  []string
		wantSaved   []string
		wantInfo    []string
	}{
		"accept": {
			answers:     []string{"a", "l", "l"},
			wantManaged: []string{"share"}, wantAbsent: []string{"jira", "srv", "theme"},
			wantInfo: []string{"    mcp.servers.jira: ", "    mcp.servers.srv: "},
		},
		"take everything": {
			answers:     []string{"c", "a"},
			numbers:     "2-4",
			wantManaged: []string{"theme", "docs", "npx"}, wantAbsent: []string{"jira", "tok-AAAAAAAAAAAA"},
			wantSaved: []string{"theme", "mcp.servers.srv.**"},
			wantInfo: []string{"stored the token of mcp.servers.docs.headers.Authorization as a secret for " +
				"mcp.example.com (authorization header only)"},
		},
		"nothing": {
			answers:  []string{"n"},
			wantInfo: []string{"imported nothing of your opencode2 config"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			initTestProjectDir(t)
			enableLearnMode(t)
			enableStrictConfigTransfer(t)

			captureSessionRun(t)
			root, ui := setupRunMocks(
				t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--agent", "opencode2",
			)
			paths := configpaths.Get()
			hostHome, err := paths.UserHomeDir()
			if err != nil {
				t.Fatalf("UserHomeDir: %v", err)
			}
			hostConfigDir := filepath.Join(hostHome, ".config", "opencode")
			if err := os.MkdirAll(hostConfigDir, 0o755); err != nil {
				t.Fatalf("create host config dir: %v", err)
			}
			testutil.WriteFile(t, hostConfigDir, "opencode.jsonc", config)
			if err := os.MkdirAll(paths.UserConfigDir(), 0o755); err != nil {
				t.Fatalf("create user config dir: %v", err)
			}
			testutil.WriteFile(t, paths.UserConfigDir(), "config.yaml",
				"learn:\n  safe-key-patterns:\n    opencode2: ['a/b']\n")
			slug := effectiveConfigSlugForTest(t, mustIdentity(t, "."))

			var summaries []string
			ui.IsInteractiveResult = true
			answerSeed(ui, &summaries, test.answers...)
			ui.InputFn = func(string, string) (string, error) { return test.numbers, nil }
			if err := root.Execute(); err != nil {
				t.Fatalf("run: %v", err)
			}

			if len(summaries) == 0 {
				t.Fatal("no summary asked")
			}
			requireInPrompt(t, summaries[0], "mcp.servers.jira", "mcp.servers.srv", "theme")
			if strings.Contains(strings.Join(summaries, "\n"), "tok-AAAAAAAAAAAA") {
				t.Errorf("summaries = %q, want no secret", summaries)
			}
			managed, readErr := os.ReadFile(
				filepath.Join(paths.UserSlugConfigDir(slug), "opencode2", "opencode.jsonc"))
			if (readErr == nil) != (len(test.wantManaged) > 0) {
				t.Errorf("managed config present = %v, want %v", readErr == nil, len(test.wantManaged) > 0)
			}
			for _, want := range test.wantManaged {
				if !strings.Contains(string(managed), want) {
					t.Errorf("managed config = %q, want %q", managed, want)
				}
			}
			for _, absent := range test.wantAbsent {
				if strings.Contains(string(managed), absent) {
					t.Errorf("managed config = %q, want no %q", managed, absent)
				}
			}
			saved, _ := os.ReadFile(filepath.Join(paths.UserSlugConfigDir(slug), "config.yaml"))
			if len(test.wantSaved) == 0 && strings.Contains(string(saved), "safe-key-patterns") {
				t.Errorf("per-slug config = %q, want no saved pattern", saved)
			}
			for _, want := range test.wantSaved {
				if !strings.Contains(string(saved), want) {
					t.Errorf("per-slug config = %q, want pattern %q", saved, want)
				}
			}
			requireInPrompt(t, strings.Join(ui.InfoCalls, "\n"), test.wantInfo...)
			requireInPrompt(t, strings.Join(ui.WarnCalls, "\n"), "learn.safe-key-patterns.opencode2 in the user config")
		})
	}
}

func TestRunFirstRunSeedAsksAboutACollidingValueAndCopiesPlainTextOnYes(t *testing.T) {
	initTestProjectDir(t)
	enableLearnMode(t)
	enableStrictConfigTransfer(t)
	captureSessionRun(t)
	root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--agent", "opencode2")
	paths := configpaths.Get()
	hostHome, err := paths.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	hostConfigDir := filepath.Join(hostHome, ".config", "opencode")
	if err := os.MkdirAll(hostConfigDir, 0o755); err != nil {
		t.Fatalf("create host config dir: %v", err)
	}
	testutil.WriteFile(t, hostConfigDir, "opencode.jsonc",
		`{"provider":{"lm-studio":{"name":"plainvalue42",`+
			`"options":{"baseURL":"http://localhost:1234/v1","apiKey":"plainvalue42"}}}}`)
	slug := effectiveConfigSlugForTest(t, mustIdentity(t, "."))
	ui.IsInteractiveResult = true
	ui.SelectFn = learnFromHostAndAccept
	ui.ConfirmFn = func(prompt string) bool {
		return strings.Contains(prompt, "same value as the credential")
	}

	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}

	if len(ui.ConfirmCalls) != 1 {
		t.Fatalf("Confirm calls = %q, want one collision question", ui.ConfirmCalls)
	}
	requireInPrompt(t, ui.ConfirmCalls[0], "plainvalue42", "provider.lm-studio.name",
		"provider.lm-studio.options.apiKey", "No leaves them out")
	managed, err := os.ReadFile(filepath.Join(paths.UserSlugConfigDir(slug), "opencode2", "opencode.jsonc"))
	if err != nil {
		t.Fatalf("the strict seed installed no managed config: %v (warnings %q)", err, ui.WarnCalls)
	}
	if !strings.Contains(string(managed), `"apiKey": "${LM_STUDIO_API_KEY}"`) ||
		!strings.Contains(string(managed), `"name": "plainvalue42"`) {
		t.Errorf("managed config = %s, want the placeholder and the approved plain-text value", managed)
	}
	if strings.Contains(strings.Join(ui.InfoCalls, "\n")+strings.Join(ui.WarnCalls, "\n"), "plainvalue42") {
		t.Errorf("logs = %q, want no colliding value outside the question", append(ui.InfoCalls, ui.WarnCalls...))
	}
}

func TestRunFirstRunSeedLeavesOutACollidingSettingOnNoAndHintsAtConfig(t *testing.T) {
	initTestProjectDir(t)
	enableLearnMode(t)
	enableStrictConfigTransfer(t)
	captureSessionRun(t)
	root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--agent", "opencode2")
	paths := configpaths.Get()
	hostHome, err := paths.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	hostConfigDir := filepath.Join(hostHome, ".config", "opencode")
	if err := os.MkdirAll(hostConfigDir, 0o755); err != nil {
		t.Fatalf("create host config dir: %v", err)
	}
	testutil.WriteFile(t, hostConfigDir, "opencode.jsonc",
		`{"provider":{"lm-studio":{"name":"plainvalue42",`+
			`"options":{"baseURL":"http://localhost:1234/v1","apiKey":"plainvalue42"}}}}`)
	slug := effectiveConfigSlugForTest(t, mustIdentity(t, "."))
	ui.IsInteractiveResult = true
	ui.SelectFn = learnFromHostAndAccept
	ui.ConfirmFn = func(string) bool { return false }

	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}

	if len(ui.ConfirmCalls) != 1 {
		t.Fatalf("Confirm calls = %q, want one collision question", ui.ConfirmCalls)
	}
	info := strings.Join(ui.InfoCalls, "\n")
	requireInPrompt(t, info, "Left out settings whose value collides with a secret", "env.secret.yaml",
		"${NAME}", filepath.Join(paths.UserSlugConfigDir(slug), "opencode2"))
	if strings.Contains(info+strings.Join(ui.WarnCalls, "\n"), "plainvalue42") {
		t.Errorf("logs = %q, want the colliding value only in the question", append(ui.InfoCalls, ui.WarnCalls...))
	}
	managed, readErr := os.ReadFile(filepath.Join(paths.UserSlugConfigDir(slug), "opencode2", "opencode.jsonc"))
	if readErr == nil && strings.Contains(string(managed), "plainvalue42") {
		t.Errorf("managed config = %s, want the colliding setting left out", managed)
	}
}

// TestRunFirstRunSeedUsesTheHeuristicWithoutTheStrictSwitch pins the switch's
// default: with experimental.strict-config-transfer off, opencode2 seeds
// through the heuristic transfer, so a local MCP server is copied without a
// declare offer or a saved pattern.
func TestRunFirstRunSeedUsesTheHeuristicWithoutTheStrictSwitch(t *testing.T) {
	initTestProjectDir(t)
	enableLearnMode(t)
	t.Setenv("AGENTS_SANDBOX_EXPERIMENTAL_STRICT_CONFIG_TRANSFER", "false")

	captureSessionRun(t)
	root, ui := setupRunMocks(
		t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--agent", "opencode2",
	)
	paths := configpaths.Get()
	hostHome, err := paths.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	hostConfigDir := filepath.Join(hostHome, ".config", "opencode")
	if err := os.MkdirAll(hostConfigDir, 0o755); err != nil {
		t.Fatalf("create host config dir: %v", err)
	}
	testutil.WriteFile(t, hostConfigDir, "opencode.jsonc",
		`{"share":"disabled","mcp":{"srv":{"type":"local","command":["npx","server"]}}}`)
	slug := effectiveConfigSlugForTest(t, mustIdentity(t, "."))

	ui.IsInteractiveResult = true
	ui.ConfirmResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		return string(firstrun.ChoiceLearnFromHost), nil
	}
	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}

	if len(ui.ConfirmCalls) != 0 {
		t.Errorf("Confirm calls = %q, want no declare offer on the heuristic path", ui.ConfirmCalls)
	}
	managed, err := os.ReadFile(filepath.Join(paths.UserSlugConfigDir(slug), "opencode2", "opencode.jsonc"))
	if err != nil {
		t.Fatalf("the heuristic seed installed no managed config: %v (warnings %q)", err, ui.WarnCalls)
	}
	if !strings.Contains(string(managed), `"srv"`) {
		t.Errorf("managed config = %q, want the MCP server copied by the heuristic", managed)
	}
	config, _ := os.ReadFile(filepath.Join(paths.UserSlugConfigDir(slug), "config.yaml"))
	if strings.Contains(string(config), "safe-key-patterns") {
		t.Errorf("per-slug config = %q, want no saved pattern", config)
	}
}

// TestRunFirstRunMenuManualCarriesProvisioning drives the PRODUCTION first-run
// seam end to end for the manual path: choosing "configure it myself" and
// confirming the warning must reach session.Run as the provisioning opt-in, so
// the gated warning is what enables host-config copying, not a default.
func TestRunFirstRunMenuManualCarriesProvisioning(t *testing.T) {
	initTestProjectDir(t)
	enableLearnMode(t)

	_, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun)
	key := learnTestKey(t)
	capture := sessionRun
	t.Cleanup(func() { sessionRun = capture })
	var provisioned *bool
	sessionRun = func(_ context.Context, opts options.RunOptions, _ options.Mode, _ session.UI) error {
		provisioned = opts.ProvisionHostConfig
		release, err := learn.ClaimSession(key)
		if !errors.Is(err, learn.ErrSessionOwned) {
			if err == nil {
				release()
			}
			t.Errorf("manual provisioning must hold the owner lock: %v", err)
		}
		opts.StartMaintenance(t.Context())
		assertSetupOwnerAvailable(t, key)
		return nil
	}

	ui.IsInteractiveResult = true
	ui.ConfirmResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		return string(firstrun.ChoiceManual), nil
	}

	if err := execute([]string{cmdRun}, ui); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(ui.ConfirmCalls) != 1 {
		t.Errorf("Confirm calls = %d, want the provisioning warning asked once", len(ui.ConfirmCalls))
	}
	if provisioned == nil || !*provisioned {
		t.Errorf(
			"session.Run saw ProvisionHostConfig = %v, want a pointer to true from the confirmed manual choice",
			provisioned,
		)
	}
	assertSetupOwnerAvailable(t, key)
}

// TestRunFirstRunMenuSkippedNonInteractive pins invariant 6 at the cmd boundary:
// a non-interactive run runs the production menu (against mocked config and
// state), which offers nothing and warns, so session.Run sees no learning.
func TestRunFirstRunMenuSkippedNonInteractive(t *testing.T) {
	initTestProjectDir(t)
	enableLearnMode(t)

	captured := captureSessionRun(t)
	root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun)
	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if captured().Learn {
		t.Error("a non-interactive run must not start a learning session")
	}
	if !slices.ContainsFunc(ui.WarnCalls, func(w string) bool { return strings.Contains(w, "first-run") }) {
		t.Errorf("warnings = %v, want a non-interactive first-run warning", ui.WarnCalls)
	}
}

// TestRunNotifySpaceFormPlainWordForwarded pins the reconciliation end to end:
// a plain word after --notify is not a value spelling, so it stays a positional
// argument -- the watcher keeps the bare --notify "on" and "fix the bug" reaches
// the agent argv, as docs/commands.md documents for non-flag arguments.
func TestRunNotifySpaceFormPlainWordForwarded(t *testing.T) {
	initTestProjectDir(t)

	mock := &msbtest.MockMsbClient{}
	sb := &msbtest.MockSandbox{}
	_, ui := setupRunMocks(t, mock, sb, cmdRun)

	if err := execute([]string{cmdRun, "--notify", "fix", "the", "bug"}, ui); err != nil {
		t.Fatalf("execute run --notify fix the bug: %v", err)
	}
	forwarded := strings.Join(sb.AttachArgs, " ")
	for _, word := range []string{"'fix'", "'the'", "'bug'"} {
		if !strings.Contains(forwarded, word) {
			t.Errorf("AttachArgs = %q, want the plain words forwarded to the agent", sb.AttachArgs)
		}
	}
}

// stubOfferUnfinishedLearn replaces the unfinished-session seam with one that
// records its key and whether the run already learned, and answers continue.
func stubOfferUnfinishedLearn(t *testing.T, continueLearning bool) *[]state.Key {
	t.Helper()
	var asked []state.Key
	original := offerUnfinishedLearn
	offerUnfinishedLearn = func(_ context.Context, _ learn.PromptUI, k state.Key, _ bool) bool {
		asked = append(asked, k)
		return continueLearning
	}
	t.Cleanup(func() { offerUnfinishedLearn = original })
	return &asked
}

// TestRunContinuesAnUnfinishedLearnSession pins that a run asks about this
// checkout's and agent's unfinished learning session before the session starts,
// and that continuing it reaches session.Run as a learning run.
func TestRunContinuesAnUnfinishedLearnSession(t *testing.T) {
	initTestProjectDir(t)
	enableLearnMode(t)
	stubFirstRunMenu(t)
	asked := stubOfferUnfinishedLearn(t, true)
	captured := captureSessionRun(t)
	root, _ := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--agent", "codex")

	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}

	want := state.Key{Slug: mustIdentity(t, ".").CheckoutSlug, Agent: "codex"}
	if len(*asked) != 1 || (*asked)[0] != want {
		t.Errorf("asked = %v, want once for %v", *asked, want)
	}
	if !captured().Learn {
		t.Error("session.Run did not see the continued learning run")
	}
}

// TestRunSkipsTheUnfinishedLearnSessionOffer pins that the offer is not made
// with learn mode gated off, on a preview, or on a serve-only run, the paths
// that never reach a learning after-run.
func TestRunSkipsTheUnfinishedLearnSessionOffer(t *testing.T) {
	for _, tc := range []struct {
		name   string
		enable bool
		args   []string
	}{
		{"preview", true, []string{"--dry-run"}},
		{"serve-only", true, []string{"--serve-only"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			initTestProjectDir(t)
			if tc.enable {
				enableLearnMode(t)
			}
			stubFirstRunMenu(t)
			asked := stubOfferUnfinishedLearn(t, true)
			captureSessionRun(t)
			root, _ := setupRunMocks(
				t,
				&msbtest.MockMsbClient{},
				&msbtest.MockSandbox{},
				append([]string{cmdRun}, tc.args...)...)

			_ = root.Execute()

			if len(*asked) != 0 {
				t.Errorf("the offer was made: %v", *asked)
			}
		})
	}
}

// TestRunOffersUnfinishedLearningWithoutTheSetting pins that a session recorded
// by `run --learn` can be continued while experimental.learn-mode is off.
func TestRunOffersUnfinishedLearningWithoutTheSetting(t *testing.T) {
	initTestProjectDir(t)
	t.Setenv("AGENTS_SANDBOX_EXPERIMENTAL_LEARN_MODE", "false")
	stubFirstRunMenu(t)
	asked := stubOfferUnfinishedLearn(t, true)
	captured := captureSessionRun(t)
	root, _ := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun)

	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}

	if len(*asked) != 1 || !captured().Learn {
		t.Errorf("asked = %v, Learn = %v; want the offer to turn the run into a learning run",
			*asked, captured().Learn)
	}
}

// TestRunLearnFlagActivatesLearnMode pins that --learn starts a learning run
// whatever experimental.learn-mode says, keeps the strict transfer the user set,
// and does not open the first-run menu.
func TestRunLearnFlagActivatesLearnMode(t *testing.T) {
	for _, setting := range []string{"", "false"} {
		t.Run("setting="+setting, func(t *testing.T) {
			initTestProjectDir(t)
			t.Setenv("AGENTS_SANDBOX_EXPERIMENTAL_LEARN_MODE", setting)
			enableStrictConfigTransfer(t)
			captured := captureSessionRun(t)
			root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--learn")
			ui.IsInteractiveResult = true
			ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
				t.Fatal("a learning run must not open the first-run menu")
				return "", nil
			}

			if err := root.Execute(); err != nil {
				t.Fatalf("run --learn: %v", err)
			}

			if !captured().Learn || !captured().StrictConfigTransferEnabled {
				t.Errorf("Learn = %v, StrictConfigTransferEnabled = %v; want both",
					captured().Learn, captured().StrictConfigTransferEnabled)
			}
		})
	}
}

// TestContinueUnfinishedLearningWithoutAnIdentity pins that a run whose
// identity cannot be resolved skips the offer: the run reports the real error
// later.
func TestContinueUnfinishedLearningWithoutAnIdentity(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("remove cwd: %v", err)
	}
	asked := stubOfferUnfinishedLearn(t, true)
	//exhaustruct:ignore // only the agent matters to the offer
	opts := options.RunOptions{Agent: "codex"}

	continueUnfinishedLearning(context.Background(), &termiotest.Mock{}, &opts, options.ModeRun)

	if len(*asked) != 0 || opts.Learn {
		t.Errorf("asked = %v, Learn = %v; want no offer without an identity", *asked, opts.Learn)
	}
}

// TestRunFirstRunOffersTheStrictSeedBesideOnlyASecretDeclaration pins that a
// checkout whose only managed state is the declaration a reference needs still
// gets the first-run menu, and the strict seed installs the reference.
func TestRunFirstRunOffersTheStrictSeedBesideOnlyASecretDeclaration(t *testing.T) {
	initTestProjectDir(t)
	enableLearnMode(t)
	enableStrictConfigTransfer(t)
	captureSessionRun(t)
	root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--agent", "opencode2")
	paths := configpaths.Get()
	hostHome, err := paths.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	hostConfigDir := filepath.Join(hostHome, ".config", "opencode")
	if err := os.MkdirAll(hostConfigDir, 0o755); err != nil {
		t.Fatalf("create host config dir: %v", err)
	}
	testutil.WriteFile(t, hostConfigDir, "opencode.jsonc",
		`{"provider":{"openrouter":{"options":{"apiKey":"{env:OPENROUTER_API_KEY}"}}}}`)
	slug := effectiveConfigSlugForTest(t, mustIdentity(t, "."))
	slugDir := paths.UserSlugConfigDir(slug)
	if err := envsecret.WriteSecretSpec(slugDir, "OPENROUTER_API_KEY",
		envsecret.SecretSpec{Value: "v", Hosts: []string{"openrouter.ai"}}); err != nil {
		t.Fatalf("declare the secret: %v", err)
	}
	offered := false
	ui.IsInteractiveResult = true
	ui.SelectFn = func(prompt string, choices []termio.Choice, defaultKey string) (string, error) {
		offered = true
		return learnFromHostAndAccept(prompt, choices, defaultKey)
	}

	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}

	if !offered {
		t.Fatal("the first-run menu was not offered beside a secret declaration alone")
	}
	managed, err := os.ReadFile(filepath.Join(slugDir, "opencode2", "opencode.jsonc"))
	if err != nil {
		t.Fatalf("the strict seed installed no managed config: %v (warnings %q)", err, ui.WarnCalls)
	}
	if !strings.Contains(string(managed), "{env:OPENROUTER_API_KEY}") {
		t.Errorf("managed config = %s, want the declared reference", managed)
	}
}

// TestRunFirstRunSeedOffersToCreateTheSecretAnEnvReferenceLacks pins the offer:
// the prompt names each variable and the host it would be sent to and never a
// value, an accepted offer creates the secret from the host environment and
// reports it, and a declined offer changes nothing.
func TestRunFirstRunSeedOffersToCreateTheSecretAnEnvReferenceLacks(t *testing.T) {
	const value = "host-secret-AAAAAAAAAAAA"
	for _, accept := range []bool{true, false} {
		t.Run(fmt.Sprintf("accept=%v", accept), func(t *testing.T) {
			initTestProjectDir(t)
			enableLearnMode(t)
			enableStrictConfigTransfer(t)
			t.Setenv("P_API_KEY", value)
			t.Setenv("AGENTS_SANDBOX_NETWORK_INTERCEPT_TLS", "off")

			captureSessionRun(t)
			root, ui := setupRunMocks(
				t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--agent", "opencode2", "--setup",
			)
			paths := configpaths.Get()
			hostHome, err := paths.UserHomeDir()
			if err != nil {
				t.Fatalf("UserHomeDir: %v", err)
			}
			hostConfigDir := filepath.Join(hostHome, ".config", "opencode")
			if err := os.MkdirAll(hostConfigDir, 0o755); err != nil {
				t.Fatalf("create host config dir: %v", err)
			}
			testutil.WriteFile(t, hostConfigDir, "opencode.jsonc",
				`{"provider":{"p":{"options":{"baseURL":"https://api.example.com/v1","apiKey":"{env:P_API_KEY}"}}}}`)
			projectAgentDir := filepath.Join(paths.ProjectConfigDir(), "opencode2")
			if err := os.MkdirAll(projectAgentDir, 0o755); err != nil {
				t.Fatalf("create project agent config dir: %v", err)
			}
			testutil.WriteFile(t, projectAgentDir, "opencode.jsonc", `{"username":"{env:P_API_KEY}"}`)
			approveProjectConfig(t)
			slug := effectiveConfigSlugForTest(t, mustIdentity(t, "."))

			ui.IsInteractiveResult = true
			ui.ConfirmResult = accept
			ui.SelectFn = learnFromHostAndAccept
			if err := root.Execute(); err != nil {
				t.Fatalf("run: %v", err)
			}

			if len(ui.ConfirmCalls) != 1 {
				t.Fatalf("Confirm calls = %d, want the secret offer asked once", len(ui.ConfirmCalls))
			}
			prompt := ui.ConfirmCalls[0]
			for _, want := range []string{"P_API_KEY", "api.example.com", "never copied into the VM"} {
				if !strings.Contains(prompt, want) {
					t.Errorf("prompt = %q, want it to contain %q", prompt, want)
				}
			}
			if strings.Contains(prompt, value) {
				t.Errorf("prompt = %q, want no secret value", prompt)
			}
			if warned := containsSubstring(ui.WarnCalls, "TLS interception is off for opencode2"); warned != accept {
				t.Errorf("warnings = %q, want the interception warning only for a created secret", ui.WarnCalls)
			}
			secrets, readErr := os.ReadFile(filepath.Join(paths.UserSlugConfigDir(slug), "env.secret.yaml"))
			if accept != (readErr == nil && strings.Contains(string(secrets), "P_API_KEY")) {
				t.Errorf("secret file = %q (err %v), want the secret only on acceptance", secrets, readErr)
			}
			infos := strings.Join(ui.InfoCalls, "\n")
			if accept != strings.Contains(infos, "created the secret P_API_KEY") {
				t.Errorf("info lines = %q, want the created-secret line only on acceptance", infos)
			}
			if accept != strings.Contains(infos, "seeded 1 secret(s) from your host") {
				t.Errorf(
					"info lines = %q, want the secret count to include the created secret only on acceptance",
					infos,
				)
			}
			warned := containsSubstring(ui.WarnCalls, "mentions P_API_KEY")
			if warned != accept {
				t.Errorf("warnings = %q, want the project mention warning only for a created secret", ui.WarnCalls)
			}
		})
	}
}

func TestCreateReferencedSecretsNamesTheHeaderAFieldLimitsAndNeverAValue(t *testing.T) {
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}

	accepted := createReferencedSecrets(ui, firstrun.SecretOffer{Agent: "opencode2", Secrets: []transfer.MissingSecret{
		{EnvVar: "KEY_A", Host: "a.example.com", HeaderFields: nil, Path: nil},
		{EnvVar: "KEY_C", Host: "c.example.com", HeaderFields: []string{"api-key", "authorization"}, Path: nil},
		{EnvVar: "KEY_B", Host: "b.example.com", HeaderFields: []string{"Authorization"}, Path: nil},
	}})

	if !accepted || len(ui.ConfirmCalls) != 1 {
		t.Fatalf("accepted = %v, confirm calls = %d, want one accepted prompt", accepted, len(ui.ConfirmCalls))
	}
	prompt := ui.ConfirmCalls[0]
	if !strings.Contains(prompt, "  KEY_A -> a.example.com\n") ||
		!strings.Contains(prompt, "  KEY_B -> b.example.com (Authorization header only)\n") ||
		!strings.Contains(prompt, "  KEY_C -> c.example.com (authentication headers only)\n") {
		t.Errorf("prompt = %q, want each variable with its host and only the header-limited one marked", prompt)
	}
}

// defaultRecorder keeps the default answer each Confirm offers.
type defaultRecorder struct {
	*termiotest.Mock

	defaults []bool
}

func (r *defaultRecorder) Confirm(prompt string, defaultYes bool) (bool, error) {
	r.defaults = append(r.defaults, defaultYes)
	return r.Mock.Confirm(prompt, defaultYes)
}

// The offer's explanation reads as one point per line: the tables above it list
// the secrets, and the sentences below answer one thing each.
func TestCreateReferencedSecretsSplitsItsExplanationIntoLines(t *testing.T) {
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}

	createReferencedSecrets(ui, firstrun.SecretOffer{Agent: "opencode2", Secrets: []transfer.MissingSecret{
		{EnvVar: "KEY_A", Host: "a.example.com", HeaderFields: nil, Path: nil},
	}})

	if diff := cmp.Diff([]string{
		"opencode2's host config references secrets that nothing declares:",
		"  KEY_A -> a.example.com",
		"Create them from the environment variables of the same name?",
		"They are stored as secrets for this repository and sent only to the named host; the value is never " +
			"copied into the VM.",
		"A variable of that name exists there holding a placeholder, so other tools reading it see the placeholder.",
		"Declining stores nothing; a setting that needs one of them is then left out, or the import is refused.",
	}, strings.Split(ui.ConfirmCalls[0], "\n")); diff != "" {
		t.Errorf("lines (-want +got):\n%s", diff)
	}
}

func TestCreateReferencedSecretsDefaultsToYes(t *testing.T) {
	ui := &defaultRecorder{Mock: &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}, defaults: nil}

	createReferencedSecrets(ui, firstrun.SecretOffer{Agent: "opencode2", Secrets: nil})

	if !slices.Equal(ui.defaults, []bool{true}) {
		t.Errorf("defaults = %v, want the offer to default to yes", ui.defaults)
	}
}

// Only the secret offer defaults to yes: the plugin offer does for an entry it
// cannot import, which keeps the rest without running it. Each question below
// lets the host's code or an unreviewed file into the sandbox.
func TestImportQuestionsAboutCodeDefaultToNo(t *testing.T) {
	var commands firstrun.CommandOffer
	var hooks firstrun.HookOffer
	oneCommand, oneHook := commands, hooks
	oneCommand.Runnable = make([]transfer.Command, 1)
	oneHook.Runnable = make([]transfer.Hook, 1)
	questions := map[string]func(ui *defaultRecorder){
		"skill":               func(ui *defaultRecorder) { importSkill(ui, firstrun.SkillOffer{}) },
		"plugin":              func(ui *defaultRecorder) { choosePlugin(ui, firstrun.PluginOffer{}) },
		"no runnable command": func(ui *defaultRecorder) { selectRunnableCommands(ui, commands) },
		"one command":         func(ui *defaultRecorder) { chooseEachCommand(ui, oneCommand) },
		"no runnable hook":    func(ui *defaultRecorder) { selectRunnableHooks(ui, hooks) },
		"one hook":            func(ui *defaultRecorder) { chooseEachHook(ui, oneHook) },
	}
	for name, ask := range questions {
		t.Run(name, func(t *testing.T) {
			ui := &defaultRecorder{Mock: &termiotest.Mock{IsInteractiveResult: true}, defaults: nil}

			ask(ui)

			if !slices.Equal(ui.defaults, []bool{false}) {
				t.Errorf("defaults = %v, want one question defaulting to no", ui.defaults)
			}
		})
	}
}

func TestCreateReferencedSecretsDeclinesWhenThePromptFails(t *testing.T) {
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true, ConfirmErr: errors.New("closed")}

	if createReferencedSecrets(ui, firstrun.SecretOffer{Agent: "opencode2", Secrets: nil}) {
		t.Error("a failed prompt must decline")
	}
}

func TestCreateReferencedSecretsListsEverySecretItWouldCreate(t *testing.T) {
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}
	var secrets []transfer.MissingSecret
	for index := range 14 {
		secrets = append(secrets, transfer.MissingSecret{
			EnvVar: fmt.Sprintf("KEY_%02d", index), Host: fmt.Sprintf("host%02d.example.com", index),
			HeaderFields: nil, Path: nil,
		})
	}

	createReferencedSecrets(ui, firstrun.SecretOffer{Agent: "opencode2", Secrets: secrets})

	prompt := ui.ConfirmCalls[0]
	for index := range 14 {
		for _, want := range []string{fmt.Sprintf("KEY_%02d", index), fmt.Sprintf("host%02d.example.com", index)} {
			if !strings.Contains(prompt, want) {
				t.Errorf("prompt = %q, want every secret and host disclosed, missing %q", prompt, want)
			}
		}
	}
	for _, want := range []string{"holding a placeholder", "Declining stores nothing; a setting that needs one of them is then left out, or the import is refused."} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt = %q, want it to contain %q", prompt, want)
		}
	}
}

func TestSelectRunnableHooksNamesEveryHookAndWarnsOfALostCheck(t *testing.T) {
	var prompts []string
	ui := &termiotest.Mock{IsInteractiveResult: true, SelectFn: answerHooks(&prompts, "a")}

	chosen, accepted := selectRunnableHooks(ui, firstrun.HookOffer{
		Agent: "claude-code", HostPath: "settings.json",
		Runnable: []transfer.Hook{{Event: "Stop", Matcher: "", Shown: "echo done", Reason: ""}},
		Blocked: []transfer.Hook{
			{Event: "PreToolUse", Matcher: "Bash", Shown: "~/bin/guard", Reason: "runs a file"},
		},
	})

	if !accepted || len(chosen) != 1 || len(prompts) != 1 {
		t.Fatalf("accepted = %v, chosen = %v, prompts = %d, want one accepted prompt", accepted, chosen, len(prompts))
	}
	for _, want := range []string{
		"PreToolUse [Bash]: ~/bin/guard (runs a file)", "Stop: echo done", "not active in the sandbox",
	} {
		if !strings.Contains(prompts[0], want) {
			t.Errorf("prompt = %q, want it to contain %q", prompts[0], want)
		}
	}
}

func commandOfferPrompt(t *testing.T, offer firstrun.CommandOffer) string {
	t.Helper()
	var prompts []string
	ui := &termiotest.Mock{IsInteractiveResult: true, SelectFn: answerHooks(&prompts, importAllCommands)}
	chosen, accepted := selectRunnableCommands(ui, offer)
	if !accepted || len(chosen) != len(offer.Runnable) || len(prompts) != 1 {
		t.Fatalf("accepted = %v, chosen = %v, prompts = %q, want one accepted prompt", accepted, chosen, prompts)
	}
	return prompts[0]
}

func TestSelectRunnableCommandsNamesEveryCommandAndTheServerClause(t *testing.T) {
	everything := transfer.Command{
		Slot: "mcp.servers.everything", Shown: "npx -y @modelcontextprotocol/server-everything",
		Program: "npx", NeedsNode: true,
	}
	fixall := transfer.Command{
		Slot: "mcp.servers.fixall", Shown: "deno fmt", Reason: "deno is not in the sandbox image",
	}
	localfix := transfer.Command{
		Slot: "mcp.servers.localfix", Shown: "node ~/tools/fix.js", Reason: "names a file outside the sandbox",
	}
	prompt := commandOfferPrompt(t, firstrun.CommandOffer{
		Agent:    "opencode2",
		HostPath: "/h/.config/opencode/opencode.json",
		Runnable: []transfer.Command{everything},
		Blocked:  []transfer.Command{fixall, localfix},
	})

	for _, want := range []string{
		"/h/.config/opencode/opencode.json holds commands for opencode2.\n",
		"These cannot run in the sandbox and are left out:\n" +
			"  mcp.servers.fixall: deno fmt (deno is not in the sandbox image)\n" +
			"  mcp.servers.localfix: node ~/tools/fix.js (names a file outside the sandbox)\n",
		"These can run there:\n" +
			"  mcp.servers.everything: npx -y @modelcontextprotocol/server-everything\n" +
			"    needs node, which the default sandbox image lacks – make sure your .agents-sandbox/Dockerfile installs it; an npm package installs there when the server connects\n",
		"Import these commands? The agent runs them in the sandbox without asking; opencode2 starts an imported " +
			"server and connects to it when the server connects. They see only the sandbox's environment, not your " +
			"host's variables.",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt = %q, want it to contain %q", prompt, want)
		}
	}
}

func TestSelectRunnableCommandsImportNoneNamesTheMissingServers(t *testing.T) {
	var choices []termio.Choice
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(_ string, offered []termio.Choice, _ string) (string, error) {
			choices = offered
			return importNoCommands, nil
		},
	}
	selectRunnableCommands(ui, firstrun.CommandOffer{
		Agent: "opencode2", Runnable: []transfer.Command{{Slot: "mcp.servers.x", Shown: "echo x"}},
	})

	description := ""
	for _, choice := range choices {
		if choice.Key == importNoCommands {
			description = choice.Description
		}
	}
	const want = "leave them on your host; the servers are then not available in the sandbox"
	if diff := cmp.Diff(want, description); diff != "" {
		t.Errorf("import none description mismatch (-want +got):\n%s", diff)
	}
}

func TestSelectRunnableCommandsMarksDisabledAndWarnsAnotherLayerCanSwitchItOn(t *testing.T) {
	command := transfer.Command{
		Slot: "mcp.servers.off", Shown: "echo off", Disabled: true,
	}

	prompt := commandOfferPrompt(t, firstrun.CommandOffer{
		Agent: "opencode2", Runnable: []transfer.Command{command},
	})

	for _, want := range []string{
		"  mcp.servers.off: echo off (imported switched off)\n",
		"another config layer, such as a project config in the checkout, can switch it on",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt = %q, want it to contain %q", prompt, want)
		}
	}
}

func TestSelectRunnableCommandsChooseEachAndDecline(t *testing.T) {
	first := transfer.Command{Slot: "mcp.servers.one", Shown: "echo one"}
	second := transfer.Command{Slot: "mcp.servers.two", Shown: "echo two"}
	var confirmPrompts []string
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            answerHooks(new([]string), chooseCommands),
		ConfirmFn: func(prompt string) bool {
			confirmPrompts = append(confirmPrompts, prompt)
			return len(confirmPrompts) == 1
		},
	}

	chosen, accepted := selectRunnableCommands(ui, firstrun.CommandOffer{
		Agent: "opencode2", Runnable: []transfer.Command{first, second},
	})

	if !accepted || len(chosen) != 1 || chosen[0] != first {
		t.Fatalf("accepted = %v, chosen = %v, want the first command chosen", accepted, chosen)
	}
	if len(confirmPrompts) != 2 || !strings.Contains(confirmPrompts[0], "Import this command?") ||
		!strings.Contains(confirmPrompts[0], "mcp.servers.one: echo one") {
		t.Errorf("confirm prompts = %q, want one question per command", confirmPrompts)
	}

	for name, selectFn := range map[string]func(string, []termio.Choice, string) (string, error){
		"none":           func(string, []termio.Choice, string) (string, error) { return importNoCommands, nil },
		"default":        func(string, []termio.Choice, string) (string, error) { return "", nil },
		"question fails": func(string, []termio.Choice, string) (string, error) { return "", errors.New("closed") },
		"none chosen":    func(string, []termio.Choice, string) (string, error) { return chooseCommands, nil },
	} {
		t.Run(name, func(t *testing.T) {
			ui := &termiotest.Mock{
				IsInteractiveResult: true, SelectFn: selectFn,
				ConfirmFn: func(string) bool { return false },
			}
			chosen, accepted := selectRunnableCommands(ui, firstrun.CommandOffer{
				Agent: "opencode2", Runnable: []transfer.Command{first},
			})
			if accepted || len(chosen) != 0 {
				t.Errorf("accepted = %v, chosen = %v, want declining", accepted, chosen)
			}
		})
	}
}

func TestSeedOptionsWiresTheCommandQuestionWhenInteractive(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return importNoCommands, nil },
	}

	options := seedOptions(ui, paths, "widget-abc", "opencode2", newNodeAddition(paths))

	if options.SelectCommands == nil {
		t.Fatal("the interactive seed does not offer the command question")
	}
	chosen, accepted := options.SelectCommands(firstrun.CommandOffer{
		Agent: "opencode2", HostPath: "opencode.jsonc",
		Runnable: []transfer.Command{{Slot: "mcp.servers.x", Shown: "echo x"}},
	})
	if accepted || len(chosen) != 0 {
		t.Fatalf("chosen = %v, accepted = %v, want declining", chosen, accepted)
	}
}

func TestSelectRunnableCommandsNodeWordingFollowsTheProgram(t *testing.T) {
	const base = "needs node, which the default sandbox image lacks – "
	for name, test := range map[string]struct {
		nodeAddState firstrun.NodeAddState
		need         string
	}{
		"asks next": {
			nodeAddState: firstrun.NodeAddAsksNext,
			need:         base + "you are asked next whether to add it to .agents-sandbox/Dockerfile",
		},
		"agreed": {
			nodeAddState: firstrun.NodeAddAgreed,
			need:         base + "agents-sandbox adds it to .agents-sandbox/Dockerfile",
		},
		"declined": {
			nodeAddState: firstrun.NodeAddDeclined,
			need:         base + "left out, you declined adding it",
		},
		"user adds": {
			nodeAddState: firstrun.NodeAddUserAdds,
			need:         base + "make sure your .agents-sandbox/Dockerfile installs it",
		},
	} {
		for program, want := range map[string]string{
			"npx":  "; an npm package installs there when the server connects",
			"npm":  "; its package scripts run there when the server connects",
			"node": "; the command runs there when the server connects",
		} {
			t.Run(name+"/"+program, func(t *testing.T) {
				command := transfer.Command{
					Slot: "mcp.servers.x", Shown: program + " x", Program: program, NeedsNode: true,
				}
				prompt := commandOfferPrompt(t, firstrun.CommandOffer{
					Agent: "opencode2", Runnable: []transfer.Command{command},
					NodeAddState: test.nodeAddState,
				})
				if !strings.Contains(prompt, "    "+test.need+want) {
					t.Errorf("prompt = %q, want the %s need line %q", prompt, program, test.need+want)
				}
			})
		}
	}
}

func TestSelectRunnableCommandsConfirmFailureReturnsDeclining(t *testing.T) {
	command := transfer.Command{Slot: "mcp.servers.x", Shown: "echo x"}
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return chooseCommands, nil },
		ConfirmErr:          errors.New("closed"),
	}

	chosen, accepted := selectRunnableCommands(ui, firstrun.CommandOffer{
		Agent: "opencode2", Runnable: []transfer.Command{command},
	})

	if accepted || len(chosen) != 0 {
		t.Fatalf("chosen = %v, accepted = %v, want declining", chosen, accepted)
	}
}

func TestSelectRunnableCommandsAsksAboutRestWhenNoneCanRun(t *testing.T) {
	prompt := ""
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		ConfirmFn: func(text string) bool {
			prompt = text
			return true
		},
	}

	chosen, accepted := selectRunnableCommands(ui, firstrun.CommandOffer{
		Agent: "opencode2",
		Blocked: []transfer.Command{
			{Slot: "mcp.servers.x", Shown: "deno fmt", Reason: "deno is not in the sandbox image"},
		},
	})

	if !accepted || len(chosen) != 0 {
		t.Fatalf("accepted = %v, chosen = %v, want the rest imported", accepted, chosen)
	}
	if !strings.Contains(prompt, "Import the rest of the file without them?") {
		t.Errorf("prompt = %q, want the rest question", prompt)
	}
}

// answerHooks answers the hook question with key and keeps what it showed.
func answerHooks(prompts *[]string, key string) func(string, []termio.Choice, string) (string, error) {
	return func(prompt string, _ []termio.Choice, _ string) (string, error) {
		*prompts = append(*prompts, prompt)
		return key, nil
	}
}

// hookOfferPrompt is the question selectRunnableHooks asks for offer, answered
// with a yes, or with all where hooks can run.
func hookOfferPrompt(t *testing.T, offer firstrun.HookOffer) string {
	t.Helper()
	var prompts []string
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true, SelectFn: answerHooks(&prompts, "a")}
	chosen, accepted := selectRunnableHooks(ui, offer)
	prompts = append(prompts, ui.ConfirmCalls...)
	if !accepted || len(chosen) != len(offer.Runnable) || len(prompts) != 1 {
		t.Fatalf("accepted = %v, chosen = %v, prompts = %v, want one accepted prompt", accepted, chosen, prompts)
	}
	return prompts[0]
}

func TestSelectRunnableHooksWarnsOfAGroupOnlyVariable(t *testing.T) {
	hook := transfer.Hook{Event: "Stop", Matcher: "", Shown: "echo $GROUP_TOKEN", Reason: ""}
	prompt := hookOfferPrompt(t, firstrun.HookOffer{
		Agent:              "codex",
		Runnable:           []transfer.Hook{hook},
		GroupOnlyVariables: map[transfer.Hook][]string{hook: {"GROUP_TOKEN"}},
	})

	for _, want := range []string{
		"  Stop: echo $GROUP_TOKEN\n    reads GROUP_TOKEN, which only a project group of this project supplies",
		"other projects of this repo get the same hook without it",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt = %q, want %q", prompt, want)
		}
	}
}

func TestSelectRunnableHooksNamesAGroupOnlyVariableOnlyUnderItsHook(t *testing.T) {
	groupHook := transfer.Hook{Event: "Stop", Shown: "echo $GROUP_TOKEN"}
	plainHook := transfer.Hook{Event: "Stop", Shown: "echo done"}
	offer := firstrun.HookOffer{
		Agent:              "codex",
		Runnable:           []transfer.Hook{groupHook, plainHook},
		GroupOnlyVariables: map[transfer.Hook][]string{groupHook: {"GROUP_TOKEN"}},
	}

	prompt := hookOfferPrompt(t, offer)

	if count := strings.Count(prompt, "reads GROUP_TOKEN"); count != 1 {
		t.Errorf("prompt = %q, names GROUP_TOKEN %d times, want once", prompt, count)
	}
	if !strings.Contains(prompt, "  Stop: echo $GROUP_TOKEN\n    reads GROUP_TOKEN") {
		t.Errorf("prompt = %q, want the warning under the hook that reads it", prompt)
	}
	if strings.Contains(prompt, "  Stop: echo done\n    reads") {
		t.Errorf("prompt = %q, group-only warning leaked under the plain hook", prompt)
	}

	var prompts []string
	var hookPrompts []string
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            answerHooks(&prompts, "c"),
		ConfirmFn: func(prompt string) bool {
			hookPrompts = append(hookPrompts, prompt)
			return true
		},
	}
	chosen, accepted := selectRunnableHooks(ui, offer)
	if !accepted || len(chosen) != 2 || len(hookPrompts) != 2 {
		t.Fatalf("accepted = %v, chosen = %v, prompts = %q, want both hooks chosen", accepted, chosen, hookPrompts)
	}
	if !strings.Contains(hookPrompts[0], "reads GROUP_TOKEN") {
		t.Errorf("first hook question = %q, want its group-only warning", hookPrompts[0])
	}
	if strings.Contains(hookPrompts[1], "reads GROUP_TOKEN") {
		t.Errorf("second hook question = %q, must not name the first hook's group-only variable", hookPrompts[1])
	}
}

func TestSelectRunnableHooksPromptFollowsWhatCanRun(t *testing.T) {
	const (
		leftOut  = "These cannot run in the sandbox and are left out:"
		runnable = "These can run there:"
		guard    = "not active in the sandbox"
		importQ  = "Import these hooks? The agent runs them in the sandbox without asking."
		restQ    = "Import the rest of the file without them?"
	)
	run := transfer.Hook{Event: "Stop", Matcher: "", Shown: "echo done", Reason: ""}
	blocked := func(event string) transfer.Hook {
		return transfer.Hook{Event: event, Matcher: "", Shown: "say x", Reason: "drives the host desktop"}
	}
	for name, test := range map[string]struct {
		offer       firstrun.HookOffer
		want, avoid []string
	}{
		"only runnable": {
			offer: firstrun.HookOffer{Runnable: []transfer.Hook{run}},
			want:  []string{runnable, importQ}, avoid: []string{leftOut, guard, restQ},
		},
		"only left out": {
			offer: firstrun.HookOffer{Blocked: []transfer.Hook{blocked("Stop")}},
			want:  []string{leftOut, restQ}, avoid: []string{runnable, guard, importQ},
		},
		"a lost permission check": {
			offer: firstrun.HookOffer{Blocked: []transfer.Hook{blocked("PermissionRequest"), blocked("Stop")}},
			want:  []string{guard},
		},
	} {
		prompt := hookOfferPrompt(t, test.offer)
		for _, want := range test.want {
			if !strings.Contains(prompt, want) {
				t.Errorf("%s: prompt = %q, want %q", name, prompt, want)
			}
		}
		for _, avoid := range test.avoid {
			if strings.Contains(prompt, avoid) {
				t.Errorf("%s: prompt = %q, must not hold %q", name, prompt, avoid)
			}
		}
	}
}

func TestSelectRunnableHooksImportsOnlyWhatIsAccepted(t *testing.T) {
	hook := transfer.Hook{Event: "Stop", Shown: "echo done"}
	offer := firstrun.HookOffer{Runnable: []transfer.Hook{hook}}
	answer := func(key string, err error) func(string, []termio.Choice, string) (string, error) {
		return func(string, []termio.Choice, string) (string, error) { return key, err }
	}
	for name, test := range map[string]struct {
		ui    *termiotest.Mock
		offer firstrun.HookOffer
	}{
		"none":           {ui: &termiotest.Mock{SelectFn: answer("n", nil)}, offer: offer},
		"default":        {ui: &termiotest.Mock{}, offer: offer},
		"question fails": {ui: &termiotest.Mock{SelectFn: answer("a", errors.New("closed"))}, offer: offer},
		"none chosen":    {ui: &termiotest.Mock{SelectFn: answer("c", nil)}, offer: offer},
		"rest declined":  {ui: &termiotest.Mock{IsInteractiveResult: true}, offer: firstrun.HookOffer{}},
		"rest question fails": {
			ui: &termiotest.Mock{
				IsInteractiveResult: true, ConfirmResult: true, ConfirmErr: errors.New("closed"),
			},
			offer: firstrun.HookOffer{},
		},
		"one hook's question fails": {
			ui: &termiotest.Mock{
				IsInteractiveResult: true, SelectFn: answer("c", nil),
				ConfirmResult: true, ConfirmErr: errors.New("closed"),
			},
			offer: offer,
		},
	} {
		if chosen, accepted := selectRunnableHooks(test.ui, test.offer); accepted || len(chosen) != 0 {
			t.Errorf("%s: chosen = %v, accepted = %v, want nothing", name, chosen, accepted)
		}
	}
}

func TestSelectRunnableHooksOffersAllSomeOrNone(t *testing.T) {
	var keys []string
	var defaultKey string
	ui := &termiotest.Mock{SelectFn: func(_ string, choices []termio.Choice, fallback string) (string, error) {
		for _, choice := range choices {
			keys = append(keys, choice.Key)
		}
		defaultKey = fallback
		return fallback, nil
	}}

	selectRunnableHooks(ui, firstrun.HookOffer{Runnable: []transfer.Hook{{Event: "Stop", Shown: "echo"}}})

	if diff := cmp.Diff([]string{"a", "c", "n"}, keys); diff != "" || defaultKey != "n" {
		t.Errorf("keys (-want +got):\n%s, default = %q", diff, defaultKey)
	}
}

func TestSelectRunnableHooksAsksAboutEachHookWhenChoosing(t *testing.T) {
	first := transfer.Hook{Event: "PreToolUse", Matcher: "Bash", Shown: "first", Position: 0}
	second := transfer.Hook{Event: "Stop", Shown: "second", Position: 1}
	third := transfer.Hook{Event: "Stop", Shown: "third", Position: 2}
	var prompts []string
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            answerHooks(&prompts, "c"),
		ConfirmFn:           func(prompt string) bool { return !strings.Contains(prompt, "second") },
	}

	chosen, accepted := selectRunnableHooks(ui, firstrun.HookOffer{
		Runnable:  []transfer.Hook{first, second, third},
		Needs:     map[transfer.Hook]hookcheck.Needs{first: {Programs: []string{"go"}}},
		NeedsNode: []transfer.Hook{third},
	})

	if diff := cmp.Diff([]transfer.Hook{first, third}, chosen); diff != "" || !accepted {
		t.Errorf("chosen (-want +got):\n%s, accepted = %v", diff, accepted)
	}
	want := []string{
		"Import this hook?\n  PreToolUse [Bash]: first\n    calls go, which the default sandbox image lacks\n" +
			"    If the check fails for lack of it, the tool call still runs, " +
			"unless the hook itself then exits with code 2 or denies the call.",
		"Import this hook?\n  Stop: second",
		"Import this hook?\n  Stop: third\n" +
			"    needs node, which the default sandbox image lacks – make sure your .agents-sandbox/Dockerfile installs it",
	}
	if diff := cmp.Diff(want, ui.ConfirmCalls); diff != "" {
		t.Errorf("questions = %q, want %q (-want +got):\n%s", ui.ConfirmCalls, want, diff)
	}
	if !strings.Contains(prompts[0], "needs node, which the default sandbox image lacks – make sure your "+
		".agents-sandbox/Dockerfile installs it") {
		t.Errorf("prompt = %q, want the node note in the list too", prompts[0])
	}
}

func TestSelectRunnableHooksOffersTheNodeDockerfileQuestionInTheNeedLine(t *testing.T) {
	const base = "    needs node, which the default sandbox image lacks – "
	hook := transfer.Hook{Event: "Stop", Shown: "node check.js"}
	for name, test := range map[string]struct {
		nodeAddState firstrun.NodeAddState
		want         string
	}{
		"asks next": {
			nodeAddState: firstrun.NodeAddAsksNext,
			want:         base + "you are asked next whether to add it to .agents-sandbox/Dockerfile",
		},
		"agreed": {
			nodeAddState: firstrun.NodeAddAgreed,
			want:         base + "agents-sandbox adds it to .agents-sandbox/Dockerfile",
		},
		"declined": {
			nodeAddState: firstrun.NodeAddDeclined,
			want:         base + "left out, you declined adding it",
		},
		"user adds": {
			nodeAddState: firstrun.NodeAddUserAdds,
			want:         base + "make sure your .agents-sandbox/Dockerfile installs it",
		},
	} {
		t.Run(name, func(t *testing.T) {
			var prompts []string
			ui := &termiotest.Mock{IsInteractiveResult: true, SelectFn: answerHooks(&prompts, importNoHooks)}
			selectRunnableHooks(ui, firstrun.HookOffer{
				Agent: "claude-code", Runnable: []transfer.Hook{hook}, NeedsNode: []transfer.Hook{hook},
				NodeAddState: test.nodeAddState,
			})
			if len(prompts) != 1 || !strings.Contains(prompts[0], test.want) {
				t.Errorf("prompt = %q, want %q", prompts, test.want)
			}
		})
	}
}

func TestSeedOptionsOffersHooksOnlyInteractively(t *testing.T) {
	initTestProjectDir(t)
	_, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun)
	ui.IsInteractiveResult = true
	ui.ConfirmResult = true
	options := seedOptions(ui, configpaths.Get(), "slug", "claude-code", newNodeAddition(configpaths.Get()))
	if options.SelectHooks == nil {
		t.Fatal("want the interactive seed to ask about hooks")
	}
	if _, accepted := options.SelectHooks(firstrun.HookOffer{}); !accepted || len(ui.ConfirmCalls) != 1 {
		t.Errorf("confirm calls = %d, want the interactive seed to ask about hooks", len(ui.ConfirmCalls))
	}
	if seedOptions(
		&termiotest.Mock{},
		configpaths.Get(),
		"slug",
		"claude-code",
		newNodeAddition(configpaths.Get()),
	).SelectHooks != nil {
		t.Error("a non-interactive seed must not offer hooks")
	}
}

func TestRunFirstRunSeedReportsEveryHookItLeftOut(t *testing.T) {
	initTestProjectDir(t)
	enableLearnMode(t)
	enableStrictConfigTransfer(t)

	captureSessionRun(t)
	root, ui := setupRunMocks(
		t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--agent", "claude-code",
	)
	hostHome, err := configpaths.Get().UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	hostConfigDir := filepath.Join(hostHome, ".claude")
	if err := os.MkdirAll(hostConfigDir, 0o755); err != nil {
		t.Fatalf("create host config dir: %v", err)
	}
	testutil.WriteFile(t, hostConfigDir, "settings.json", `{"hooks":{`+
		`"Stop":[{"hooks":[{"type":"command","command":"say done"}]}],`+
		`"Notification":[{"hooks":[{"type":"command","command":"osascript -e 1"}]}]}}`)
	ui.IsInteractiveResult = true
	ui.ConfirmResult = true
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		return string(firstrun.ChoiceLearnFromHost), nil
	}

	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}

	infos := strings.Join(ui.InfoCalls, "\n")
	for _, want := range []string{
		"    Stop hook: say drives the host desktop",
		"    Notification hook: osascript drives the host desktop",
	} {
		if !strings.Contains(infos, want) {
			t.Errorf("info lines = %q, want %q", infos, want)
		}
	}
}

func TestRunFirstRunSeedAsksPerPluginAndReportsTheOnesLeftOut(t *testing.T) {
	initTestProjectDir(t)
	enableLearnMode(t)
	enableStrictConfigTransfer(t)

	captureSessionRun(t)
	root, ui := setupRunMocks(
		t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--agent", "opencode2",
	)
	hostHome, err := configpaths.Get().UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	hostConfigDir := filepath.Join(hostHome, ".config", "opencode")
	if err := os.MkdirAll(hostConfigDir, 0o755); err != nil {
		t.Fatalf("create host config dir: %v", err)
	}
	testutil.WriteFile(t, hostConfigDir, "opencode.jsonc", `{"share":"disabled","plugins":["a"]}`)
	ui.IsInteractiveResult = true
	ui.ConfirmFn = func(prompt string) bool { return !strings.Contains(prompt, "import the plugin") }
	ui.SelectFn = func(_ string, choices []termio.Choice, defaultKey string) (string, error) {
		learn := string(firstrun.ChoiceLearnFromHost)
		if slices.ContainsFunc(choices, func(choice termio.Choice) bool { return choice.Key == learn }) {
			return learn, nil
		}
		return defaultKey, nil
	}

	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}

	const want = "    plugin `a`: you left it out"
	if infos := strings.Join(ui.InfoCalls, "\n"); !strings.Contains(infos, want) {
		t.Errorf("info lines = %q, want %q", infos, want)
	}
}

func TestRunFirstRunSeedAddsNodeForAnImportedNodeHook(t *testing.T) {
	for name, test := range map[string]struct{ existing, want, said string }{
		"no Dockerfile": {existing: "", want: image.NodeDockerfile, said: "added node to "},
		"a Dockerfile of the project": {
			existing: "FROM alpine\n", want: "FROM alpine\n", said: "these imported hooks need node",
		},
	} {
		t.Run(name, func(t *testing.T) {
			runFirstRunSeedWithNodeHook(t, test.existing, test.want, test.said)
		})
	}
}

func runFirstRunSeedWithNodeHook(t *testing.T, existing, want, said string) {
	t.Helper()
	initTestProjectDir(t)
	enableLearnMode(t)
	enableStrictConfigTransfer(t)

	captureSessionRun(t)
	root, ui := setupRunMocks(
		t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--agent", "claude-code",
	)
	hostHome, err := configpaths.Get().UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	hostConfigDir := filepath.Join(hostHome, ".claude")
	if err := os.MkdirAll(filepath.Join(hostConfigDir, "hooks"), 0o755); err != nil {
		t.Fatalf("create host hook dir: %v", err)
	}
	testutil.WriteFile(t, filepath.Join(hostConfigDir, "hooks"), "done.js", "process.exit(0)\n")
	testutil.WriteFile(t, hostConfigDir, "settings.json", `{"hooks":{`+
		`"Stop":[{"hooks":[{"type":"command","command":"node ~/.claude/hooks/done.js"}]}]}}`)
	chdirToConfigRoot(t)
	if existing != "" {
		path := configpaths.Get().ProjectDockerfile()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		testutil.WriteFile(t, filepath.Dir(path), filepath.Base(path), existing)
		approveProjectConfig(t)
	}
	ui.IsInteractiveResult = true
	ui.ConfirmResult = true
	ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		if strings.Contains(prompt, "Import these hooks?") {
			return importAllHooks, nil
		}
		return string(firstrun.ChoiceLearnFromHost), nil
	}

	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}

	content, err := os.ReadFile(configpaths.Get().ProjectDockerfile())
	if err != nil || string(content) != want {
		t.Errorf("Dockerfile = %q, %v, want %q", content, err, want)
	}
	if output := strings.Join(slices.Concat(ui.InfoCalls, ui.WarnCalls), "\n"); !strings.Contains(output, said) {
		t.Errorf("output = %q, want %q", output, said)
	}
	seeded, _ := filepath.Glob(filepath.Join(configpaths.Get().UserSlugConfigDir("*"), "claude", "settings.json"))
	if len(seeded) != 1 {
		t.Fatalf("managed settings = %v", seeded)
	}
	if settings, err := os.ReadFile(seeded[0]); err != nil || !strings.Contains(string(settings), "done.js") {
		t.Errorf("managed settings = %q, %v; want the node hook imported", settings, err)
	}
}

// claude-code reports its events through hooks, so --notify needs no caveat.
func TestBuildNotifyFlagForAgentReportingThroughHooks(t *testing.T) {
	t.Setenv("AGENTS_SANDBOX_NOTIFY", "")
	ui := &termiotest.Mock{}
	cmd := buildRunCmd(ui)
	if err := cmd.Flags().Set(flagAgent, "claude-code"); err != nil {
		t.Fatalf("set agent: %v", err)
	}
	if err := cmd.Flags().Set(flagNotify, "on"); err != nil {
		t.Fatalf("set notify: %v", err)
	}
	var r *launcherconfig.Resolver

	opts, err := runoptions.Build(r.Config(), cmd, ui)

	if err != nil || !opts.Notify.Desktop || strings.Contains(strings.Join(ui.InfoCalls, "\n"), "only notify-send") {
		t.Fatalf("notify = %+v, %v, info %v", opts.Notify, err, ui.InfoCalls)
	}
}

func TestHookPromptSaysThatScriptsAreCopiedUnseen(t *testing.T) {
	const note = "The scripts they call are copied from ~/.claude/hooks/."
	hook := transfer.Hook{Event: "Stop", Matcher: "", Shown: "~/.claude/hooks/done.sh", Reason: "", Script: ""}

	without := hookOfferPrompt(
		t,
		firstrun.HookOffer{Agent: "", HostPath: "", Runnable: []transfer.Hook{hook}, Blocked: nil},
	)
	hook.Script = "done.sh"
	plain := transfer.Hook{Event: "Stop", Matcher: "", Shown: "echo", Reason: "", Script: ""}
	with := hookOfferPrompt(t, firstrun.HookOffer{
		Agent: "", HostPath: "", Runnable: []transfer.Hook{hook, plain}, Blocked: nil,
	})

	if strings.Contains(without, note) || !strings.Contains(with, note) {
		t.Errorf("without = %q, with = %q", without, with)
	}
}

func TestSelectRunnableHooksWarnsOfWhatTheSandboxLacks(t *testing.T) {
	guard := transfer.Hook{Event: "PreToolUse", Matcher: "Bash", Shown: "~/.claude/hooks/check.sh", Script: "check.sh"}
	notify := transfer.Hook{Event: "Stop", Shown: "curl $URL"}
	lint := transfer.Hook{Event: "PostToolUse", Shown: "~/.claude/hooks/lint.sh", Script: "lint.sh"}

	prompt := hookOfferPrompt(t, firstrun.HookOffer{
		Runnable: []transfer.Hook{guard, notify, lint},
		Needs: map[transfer.Hook]hookcheck.Needs{
			guard:  {Variables: []string{"A", "B"}, Programs: []string{"terraform"}},
			notify: {Variables: []string{"URL"}},
			lint:   {Programs: []string{"prettier", "ruff"}},
		},
	})

	const blocks = "    If the check fails for lack of it, the tool call still runs, " +
		"unless the hook itself then exits with code 2 or denies the call.\n"
	for _, want := range []string{
		"  PreToolUse [Bash]: ~/.claude/hooks/check.sh\n    reads A, B, which the sandbox will not have\n" +
			"    calls terraform, which the default sandbox image lacks\n" + blocks,
		"  Stop: curl $URL\n    reads URL, which the sandbox will not have\n  PostToolUse",
		"    calls prettier, ruff, which the default sandbox image lacks\n" +
			"Set a variable in your project's .agents-sandbox/env, a secret in .agents-sandbox/env.secret.yaml.\n" +
			"Install a program in your project's .agents-sandbox/Dockerfile.\n",
		"no warning does not mean a script works there",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt = %q, want it to contain %q", prompt, want)
		}
	}
	if strings.Count(prompt, "exits with code 2") != 1 {
		t.Errorf("prompt = %q, want the blocking note under the PreToolUse hook only", prompt)
	}
}

func TestSelectRunnableHooksSaysNothingOfBlockingForABackgroundCheck(t *testing.T) {
	hook := transfer.Hook{
		Event: "PreToolUse", Shown: "x (in the background, cannot block)", Background: true,
	}

	prompt := hookOfferPrompt(t, firstrun.HookOffer{
		Runnable: []transfer.Hook{hook},
		Needs:    map[transfer.Hook]hookcheck.Needs{hook: {Programs: []string{"go"}}},
	})

	if !strings.Contains(prompt, "calls go") || strings.Contains(prompt, "exits with code 2") {
		t.Errorf("prompt = %q, want the warning without the blocking note", prompt)
	}
}

func TestSelectRunnableHooksHintsOnlyAtWhatIsMissing(t *testing.T) {
	const variables, programs = "Set a variable in", "Install a program in"
	hook := transfer.Hook{Event: "PreToolUse", Shown: "x"}
	for name, test := range map[string]struct {
		needs       map[transfer.Hook]hookcheck.Needs
		want, avoid []string
	}{
		"nothing": {needs: nil, avoid: []string{variables, programs, "exits with code 2"}},
		"variables": {
			needs: map[transfer.Hook]hookcheck.Needs{hook: {Variables: []string{"A"}}},
			want:  []string{variables}, avoid: []string{programs, "calls "},
		},
		"programs": {
			needs: map[transfer.Hook]hookcheck.Needs{hook: {Programs: []string{"go"}}},
			want:  []string{programs}, avoid: []string{variables, "reads "},
		},
	} {
		t.Run(name, func(t *testing.T) {
			prompt := hookOfferPrompt(t, firstrun.HookOffer{Runnable: []transfer.Hook{hook}, Needs: test.needs})
			for _, want := range test.want {
				if !strings.Contains(prompt, want) {
					t.Errorf("prompt = %q, want it to contain %q", prompt, want)
				}
			}
			for _, avoid := range test.avoid {
				if strings.Contains(prompt, avoid) {
					t.Errorf("prompt = %q, want it without %q", prompt, avoid)
				}
			}
		})
	}
}

func TestSelectRunnableHooksAcceptsASingleChosenHook(t *testing.T) {
	hook := transfer.Hook{Event: "Stop", Shown: "echo"}
	var prompts []string
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true, SelectFn: answerHooks(&prompts, "c")}

	chosen, accepted := selectRunnableHooks(ui, firstrun.HookOffer{Runnable: []transfer.Hook{hook}})

	if diff := cmp.Diff([]transfer.Hook{hook}, chosen); diff != "" || !accepted {
		t.Errorf("chosen (-want +got):\n%s, accepted = %v", diff, accepted)
	}
}

func TestSelectRunnableHooksSaysWhenCodexRunsTheHooks(t *testing.T) {
	guard := transfer.Hook{Event: "PreToolUse", Shown: "~/.codex/hooks/check.sh", Script: "check.sh"}
	blocking := transfer.Hook{Event: "PreToolUse", Shown: "go (blocks when it fails)", BlocksOnFailure: true}

	prompt := hookOfferPrompt(t, firstrun.HookOffer{
		Agent: "codex", HostPath: "/h/.codex/hooks.json", MoreHostPaths: []string{"/h/.codex/config.toml"},
		Runnable: []transfer.Hook{guard, blocking},
		Needs: map[transfer.Hook]hookcheck.Needs{
			guard: {Variables: []string{"A"}}, blocking: {Programs: []string{"go"}},
		},
	})

	for _, want := range []string{
		"`/h/.codex/hooks.json` and `/h/.codex/config.toml` define hooks for codex.\n",
		"The scripts they call are copied from ~/.codex/hooks/. ",
		"    reads A, which the sandbox will not have\n" +
			"    If the check fails for lack of it, the tool call still runs, unless the hook itself then denies the call " +
			"or exits with code 2 and a message on stderr.\n",
		"    calls go, which the default sandbox image lacks\n" +
			"    If the check fails for lack of it, codex blocks the tool call.\n",
		"Import these hooks? codex asks you to review them when it first starts in the sandbox. " +
			"They do not run until you trust them there.",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt = %q, want it to contain %q", prompt, want)
		}
	}
	if strings.Contains(prompt, "without asking") {
		t.Errorf("prompt = %q, want nothing of claude-code's behaviour", prompt)
	}
}

func TestSelectRunnableHooksSaysThatTurnedOffHooksAreImportedAsActive(t *testing.T) {
	const note = "Some hooks are turned off on your host; the import does not keep that.\n"
	for turnedOff := range map[bool]struct{}{true: {}, false: {}} {
		prompt := hookOfferPrompt(t, firstrun.HookOffer{
			Agent: "codex", Runnable: []transfer.Hook{{Event: "Stop", Shown: "true"}}, TurnedOffOnHost: turnedOff,
		})

		if strings.Contains(prompt, note) != turnedOff {
			t.Errorf("prompt = %q, turned off = %v", prompt, turnedOff)
		}
	}
}

func TestRunFirstRunSeedReportsTheCodexHooks(t *testing.T) {
	const imported = "first-run setup: imported 1 codex hook(s). When codex shows \"Hooks need review\", choose " +
		"\"Trust all and continue\", or review them with /hooks. Until then they do not run."
	const declined = "first-run setup: no codex hooks were imported; they stay in your host config. " +
		"Hooks of an earlier import still run in the sandbox: delete ~/.codex/hooks.json there or reset the " +
		"home volume."
	for answer, want := range map[string]string{importAllHooks: imported, importNoHooks: declined} {
		t.Run(answer, func(t *testing.T) {
			initTestProjectDir(t)
			enableLearnMode(t)
			enableStrictConfigTransfer(t)
			captureSessionRun(t)
			root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--agent", "codex")
			hostHome, err := configpaths.Get().UserHomeDir()
			if err != nil {
				t.Fatalf("UserHomeDir: %v", err)
			}
			hostConfigDir := filepath.Join(hostHome, ".codex")
			if err := os.MkdirAll(hostConfigDir, 0o755); err != nil {
				t.Fatalf("create host config dir: %v", err)
			}
			testutil.WriteFile(t, hostConfigDir, "hooks.json",
				`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo done"}]}]}}`)
			testutil.WriteFile(t, hostConfigDir, "config.toml", "hooks = 1\nmodel = \"gpt-5\"\n")
			ui.IsInteractiveResult = true
			ui.ConfirmResult = true
			ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
				if strings.Contains(prompt, "Import these hooks?") {
					return answer, nil
				}
				return string(firstrun.ChoiceLearnFromHost), nil
			}

			if err := root.Execute(); err != nil {
				t.Fatalf("run: %v", err)
			}

			if !slices.Contains(ui.InfoCalls, want) {
				t.Errorf("info lines = %q, want %q", ui.InfoCalls, want)
			}
			if slices.Contains(ui.InfoCalls, imported) == slices.Contains(ui.InfoCalls, declined) {
				t.Errorf("info lines = %q, want one outcome", ui.InfoCalls)
			}
			warning := "first-run setup: left out the hooks in " + filepath.Join(hostConfigDir, "config.toml") +
				": it has a form the import does not know"
			if !slices.Contains(ui.WarnCalls, warning) {
				t.Errorf("warnings = %q, want %q", ui.WarnCalls, warning)
			}
		})
	}
}

func TestRunFirstRunSeedReportsTheStateItLeavesOut(t *testing.T) {
	const report = "first-run setup: left out what codex recorded about its own use on your host: "
	for state, want := range map[string]string{
		"": "",
		"[projects.\"/w\"]\ntrust_level = \"trusted\"\n":                     report + "projects",
		"[projects.\"/w\"]\ntrust_level = \"trusted\"\n[notice]\nx = true\n": report + "projects, notice",
	} {
		t.Run(want, func(t *testing.T) {
			initTestProjectDir(t)
			enableLearnMode(t)
			enableStrictConfigTransfer(t)
			captureSessionRun(t)
			root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--agent", "codex")
			hostHome, err := configpaths.Get().UserHomeDir()
			if err != nil {
				t.Fatalf("UserHomeDir: %v", err)
			}
			hostConfigDir := filepath.Join(hostHome, ".codex")
			if err := os.MkdirAll(hostConfigDir, 0o755); err != nil {
				t.Fatalf("create host config dir: %v", err)
			}
			testutil.WriteFile(t, hostConfigDir, "config.toml",
				"model = \"gpt-5\"\n"+state)
			ui.IsInteractiveResult = true
			ui.SelectFn = learnFromHostAndAccept

			if err := root.Execute(); err != nil {
				t.Fatalf("run: %v", err)
			}

			var got string
			for _, line := range ui.InfoCalls {
				if strings.HasPrefix(line, report) {
					got = line
				}
			}
			if got != want {
				t.Errorf("state line = %q, want %q", got, want)
			}
		})
	}
}

func TestReportCodexHooksEscapesPaths(t *testing.T) {
	ui := &termiotest.Mock{}

	reportCodexHooks(ui, firstrun.HookImport{Problems: []string{"kept /a\x1b[31mb"}})

	if len(ui.WarnCalls) != 1 || strings.Contains(ui.WarnCalls[0], "\x1b") || len(ui.InfoCalls) != 0 {
		t.Errorf("warnings = %q, infos = %q", ui.WarnCalls, ui.InfoCalls)
	}
}

func TestSelectRunnableHooksNamesASingleSource(t *testing.T) {
	prompt := hookOfferPrompt(t, firstrun.HookOffer{
		Agent: "claude-code", HostPath: "/h/.claude/settings.json",
		Runnable: []transfer.Hook{{Event: "Stop", Shown: "true"}},
	})

	if want := "`/h/.claude/settings.json` defines hooks for claude-code."; !strings.Contains(prompt, want) {
		t.Errorf("prompt = %q, want it to contain %q", prompt, want)
	}
}

func TestRunFirstRunSeedLeavesTheDockerfileToTheUserForCodexNodeHooks(t *testing.T) {
	initTestProjectDir(t)
	enableLearnMode(t)
	enableStrictConfigTransfer(t)
	captureSessionRun(t)
	root, ui := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--agent", "codex")
	hostHome, err := configpaths.Get().UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	hostConfigDir := filepath.Join(hostHome, ".codex")
	if err := os.MkdirAll(filepath.Join(hostConfigDir, "hooks"), 0o755); err != nil {
		t.Fatalf("create host config dir: %v", err)
	}
	testutil.WriteFile(t, hostConfigDir, "hooks.json",
		`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"node ~/.codex/hooks/done.js"}]}]}}`)
	testutil.WriteFile(t, filepath.Join(hostConfigDir, "hooks"), "done.js", "process.exit(0)\n")
	chdirToConfigRoot(t)
	dockerfile := configpaths.Get().ProjectDockerfile()
	if err := os.MkdirAll(filepath.Dir(dockerfile), 0o700); err != nil {
		t.Fatalf("create project config dir: %v", err)
	}
	testutil.WriteFile(t, filepath.Dir(dockerfile), filepath.Base(dockerfile), "FROM alpine\n")
	approveProjectConfig(t)
	ui.IsInteractiveResult = true
	ui.ConfirmResult = true
	ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		if strings.Contains(prompt, "Import these hooks?") {
			return importAllHooks, nil
		}
		return string(firstrun.ChoiceLearnFromHost), nil
	}

	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}

	if content, err := os.ReadFile(dockerfile); err != nil || string(content) != "FROM alpine\n" {
		t.Errorf("Dockerfile = %q, %v, want it unchanged", content, err)
	}
	if warnings := strings.Join(ui.WarnCalls, "\n"); !strings.Contains(warnings, "these imported hooks need node") {
		t.Errorf("warnings = %q, want the node advice", warnings)
	}
	script := filepath.Join(configpaths.Get().UserSlugConfigDir(effectiveConfigSlugForTest(t, mustIdentity(t, "."))),
		"codex", "hooks", "done.js")
	if _, err := os.Stat(script); err != nil {
		t.Errorf("the hook must be imported with its script: %v", err)
	}
}

// unsureCheckHook is a hook the offer shows with an unsure script.
func unsureCheckHook() transfer.Hook {
	return transfer.Hook{Event: "Stop", Shown: "bash ~/.claude/hooks/check.sh", Script: "check.sh"}
}

// answerSequenced answers the first call with keys in their order, and keeps
// the prompts.
func answerSequenced(prompts *[]string, keys ...string) func(string, []termio.Choice, string) (string, error) {
	return func(prompt string, _ []termio.Choice, _ string) (string, error) {
		*prompts = append(*prompts, prompt)
		if len(*prompts) > len(keys) {
			return "n", nil
		}
		return keys[len(*prompts)-1], nil
	}
}

func unsureHookOffer() firstrun.HookOffer {
	hook := unsureCheckHook()
	return firstrun.HookOffer{
		Agent:    "claude-code",
		HostPath: "settings.json",
		Runnable: []transfer.Hook{hook},
		Unsure: map[transfer.Hook]firstrun.UnsureSecret{hook: {
			Line: 3, Text: "echo ${PLUS_KEY:+$PLUS_KEY}; sha256sum Readme", Variable: "PLUS_KEY",
		}},
		DeclinedUnsure: map[transfer.Hook]bool{},
	}
}

func TestSelectRunnableHooksAsksAboutTheScriptItIsUnsureOf(t *testing.T) {
	var prompts []string
	ui := &termiotest.Mock{IsInteractiveResult: true, SelectFn: answerSequenced(&prompts, "a", "y")}

	offer := unsureHookOffer()
	chosen, accepted := selectRunnableHooks(ui, offer)

	if diff := cmp.Diff(offer.Runnable, chosen); diff != "" || !accepted || len(prompts) != 2 {
		t.Fatalf(
			"chosen (-want +got):\n%s, accepted = %v, prompts = %q, want the hook copied by the answer",
			diff,
			accepted,
			prompts,
		)
	}
	for _, want := range []string{
		"Stop: bash ~/.claude/hooks/check.sh\n    its script `check.sh` from line 3 may contain a secret; the question below decides about it",
	} {
		if !strings.Contains(prompts[0], want) {
			t.Errorf("prompt = %q, want %q", prompts[0], want)
		}
	}
	for _, want := range []string{
		"`check.sh` from line 3 may contain a secret. Copy it anyway?",
		"The value can go into .agents-sandbox/env.secret.yaml, and the script reads it by name, $PLUS_KEY:",
	} {
		if !strings.Contains(prompts[1], want) {
			t.Errorf("prompt = %q, want %q", prompts[1], want)
		}
	}
}

func TestSelectRunnableHooksLeavesTheUnsureScriptOutOnNo(t *testing.T) {
	var prompts []string
	ui := &termiotest.Mock{IsInteractiveResult: true, SelectFn: answerSequenced(&prompts, "a", "n")}
	offer := unsureHookOffer()

	chosen, accepted := selectRunnableHooks(ui, offer)

	if accepted || len(chosen) != 0 || len(prompts) != 2 {
		t.Fatalf(
			"accepted = %v, chosen = %v, prompts = %q, want the no answer to keep it out",
			accepted,
			chosen,
			prompts,
		)
	}
	if !offer.DeclinedUnsure[offer.Runnable[0]] {
		t.Errorf("DeclinedUnsure = %v, want the no answer recorded", offer.DeclinedUnsure)
	}
}

func TestSelectRunnableHooksShowsTheUnsureLineOnlyOnRequest(t *testing.T) {
	var prompts []string
	ui := &termiotest.Mock{IsInteractiveResult: true, SelectFn: answerSequenced(&prompts, "a", "s", "y")}

	offer := unsureHookOffer()
	chosen, accepted := selectRunnableHooks(ui, offer)

	if diff := cmp.Diff(offer.Runnable, chosen); diff != "" || !accepted || len(prompts) != 3 {
		t.Fatalf(
			"chosen (-want +got):\n%s, accepted = %v, prompts = %q, want the line shown once",
			diff,
			accepted,
			prompts,
		)
	}
	const line = "echo ${PLUS_KEY:+$PLUS_KEY}; sha256sum Readme"
	if strings.Contains(prompts[1], "\n"+line) || !strings.Contains(prompts[2], "\n"+line) {
		t.Errorf("prompts = %q, want the line only after the request", prompts)
	}
}

func TestSelectRunnableHooksLeavesTheUnsureScriptOutWhenTheQuestionFails(t *testing.T) {
	var prompts []string
	plain := transfer.Hook{Event: "SessionStart", Shown: "echo done"}
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(prompt string, _ []termio.Choice, _ string) (string, error) {
			prompts = append(prompts, prompt)
			if len(prompts) == 1 {
				return "a", nil
			}
			return "", errors.New("closed")
		},
	}

	offer := unsureHookOffer()
	offer.Runnable = append(offer.Runnable, plain)
	chosen, accepted := selectRunnableHooks(ui, offer)

	if diff := cmp.Diff([]transfer.Hook{plain}, chosen); diff != "" || !accepted || len(prompts) != 2 {
		t.Fatalf(
			"chosen (-want +got):\n%s, accepted = %v, prompts = %q, want the failed question to leave the script's hook out",
			diff,
			accepted,
			prompts,
		)
	}
}

func TestSelectRunnableHooksNamesTheEnvFileForAScriptASecretFindKeepsOut(t *testing.T) {
	hook := transfer.Hook{
		Event:  "Stop",
		Shown:  "bash ~/.claude/hooks/check.sh",
		Reason: firstrun.ScriptSecretRefusal + " from line 3",
	}
	prompt := hookOfferPrompt(t, firstrun.HookOffer{
		Agent:    "claude-code",
		HostPath: "settings.json",
		Runnable: []transfer.Hook{{Event: "Stop", Shown: "echo"}},
		Blocked:  []transfer.Hook{hook},
	})

	for _, want := range []string{
		"Stop: bash ~/.claude/hooks/check.sh (" + firstrun.ScriptSecretRefusal + " from line 3)",
		"The value can go into .agents-sandbox/env.secret.yaml, and the script reads it by name, $NAME:",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt = %q, want %q", prompt, want)
		}
	}
}

func TestSelectRunnableHooksAsksOnceForTwoHooksOfOneUnsureScript(t *testing.T) {
	hook := transfer.Hook{Event: "Stop", Shown: "bash ~/.claude/hooks/check.sh", Script: "check.sh"}
	same := transfer.Hook{Event: "PostToolUse", Shown: "bash ~/.claude/hooks/check.sh", Script: "check.sh"}
	secret := firstrun.UnsureSecret{Line: 3, Text: "echo plus", Variable: "PLUS_KEY"}
	var prompts []string
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		ConfirmResult:       true,
		SelectFn:            answerSequenced(&prompts, "c", "y"),
	}

	chosen, accepted := selectRunnableHooks(ui, firstrun.HookOffer{
		Agent:    "claude-code",
		Runnable: []transfer.Hook{hook, same},
		Unsure:   map[transfer.Hook]firstrun.UnsureSecret{hook: secret, same: secret},
	})

	if !accepted || len(chosen) != 2 || len(prompts) != 2 {
		t.Fatalf(
			"accepted = %v, chosen = %v, prompts = %q, want both hooks and one question for the script",
			accepted,
			chosen,
			prompts,
		)
	}
	if count := strings.Count(prompts[1], "`check.sh` from line 3 may contain a secret"); count != 1 {
		t.Errorf("the script question = %q, asks %d times, want once", prompts[1], count)
	}
}

func TestSelectRunnableHooksAsksAboutEachUnsureScript(t *testing.T) {
	var prompts []string
	check := transfer.Hook{Event: "Stop", Shown: "bash ~/.claude/hooks/check.sh", Script: "check.sh"}
	same := transfer.Hook{Event: "Stop", Shown: "bash ~/.claude/hooks/same.sh", Script: "same.sh"}
	// The two scripts hold the same find: the questions still decide one per
	// script, so an answer copies or leaves out that script only.
	secret := firstrun.UnsureSecret{Line: 3, Text: "echo plus", Variable: "PLUS_KEY"}
	ui := &termiotest.Mock{IsInteractiveResult: true, SelectFn: answerSequenced(&prompts, "a", "y", "n")}

	chosen, accepted := selectRunnableHooks(ui, firstrun.HookOffer{
		Agent:    "claude-code",
		HostPath: "settings.json",
		Runnable: []transfer.Hook{check, same},
		Unsure:   map[transfer.Hook]firstrun.UnsureSecret{check: secret, same: secret},
	})

	if len(prompts) != 3 {
		t.Fatalf("prompts = %q, want the hook question and one question per script", prompts)
	}
	if !strings.Contains(prompts[1], "`check.sh` from line 3") ||
		!strings.Contains(prompts[2], "`same.sh` from line 3") {
		t.Errorf("prompts = %q, want one question per script", prompts)
	}
	if diff := cmp.Diff([]transfer.Hook{check}, chosen); diff != "" || !accepted {
		t.Fatalf(
			"chosen (-want +got):\n%s, accepted = %v, want the no answer to leave same.sh's hook out",
			diff,
			accepted,
		)
	}
}

func TestSelectRunnableHooksNamesTheEnvFileWhenASecretFindFollowsAnotherBlockedHook(t *testing.T) {
	refusal := transfer.Hook{
		Event:  "Stop",
		Shown:  "bash ~/.claude/hooks/check.sh",
		Reason: firstrun.ScriptSecretRefusal + " from line 3",
	}
	other := transfer.Hook{Event: "Stop", Shown: "say x", Reason: "drives the host desktop"}

	prompt := hookOfferPrompt(t, firstrun.HookOffer{
		Agent:    "claude-code",
		HostPath: "settings.json",
		Runnable: []transfer.Hook{{Event: "Stop", Shown: "echo"}},
		Blocked:  []transfer.Hook{refusal, other},
	})

	requireInPrompt(t, prompt, "The value can go into .agents-sandbox/env.secret.yaml")
}

func TestAnswersToUnsureScriptsAsksOnlyForChosenHooks(t *testing.T) {
	skipped := transfer.Hook{Event: "Stop", Shown: "skipped", Script: "skipped.sh"}
	chosen := transfer.Hook{Event: "Stop", Shown: "chosen", Script: "chosen.sh"}
	secret := firstrun.UnsureSecret{Line: 3, Text: "echo plus", Variable: "PLUS_KEY"}
	var prompts []string
	ui := &termiotest.Mock{IsInteractiveResult: true, SelectFn: answerSequenced(&prompts, "y")}
	offer := firstrun.HookOffer{
		Runnable:       []transfer.Hook{skipped, chosen},
		Unsure:         map[transfer.Hook]firstrun.UnsureSecret{skipped: secret, chosen: secret},
		DeclinedUnsure: map[transfer.Hook]bool{},
	}

	got := answersToUnsureScripts(ui, offer, []transfer.Hook{chosen})

	if diff := cmp.Diff([]transfer.Hook{chosen}, got); diff != "" {
		t.Fatalf("chosen (-want +got):\n%s", diff)
	}
	if len(prompts) != 1 {
		t.Fatalf("prompts = %q, want only the chosen hook's script asked", prompts)
	}
	if !strings.Contains(prompts[0], "`chosen.sh` from line 3") {
		t.Errorf("prompt = %q, want the chosen script asked", prompts[0])
	}
}

func TestAnswersToUnsureScriptsSkipsAHookWithoutAnUnsureFind(t *testing.T) {
	plain := transfer.Hook{Event: "Stop", Shown: "echo"}
	chosen := transfer.Hook{Event: "Stop", Shown: "chosen", Script: "chosen.sh"}
	secret := firstrun.UnsureSecret{Line: 3, Text: "echo plus", Variable: "PLUS_KEY"}
	var prompts []string
	ui := &termiotest.Mock{IsInteractiveResult: true, SelectFn: answerSequenced(&prompts, "y")}
	offer := firstrun.HookOffer{
		Runnable:       []transfer.Hook{plain, chosen},
		Unsure:         map[transfer.Hook]firstrun.UnsureSecret{chosen: secret},
		DeclinedUnsure: map[transfer.Hook]bool{},
	}

	got := answersToUnsureScripts(ui, offer, []transfer.Hook{plain, chosen})

	if diff := cmp.Diff([]transfer.Hook{plain, chosen}, got); diff != "" {
		t.Fatalf("chosen (-want +got):\n%s", diff)
	}
	if len(prompts) != 1 || !strings.Contains(prompts[0], "`chosen.sh` from line 3") {
		t.Fatalf("prompts = %q, want the chosen script asked after the plain hook", prompts)
	}
}

func TestAnswersToUnsureScriptsLeavesOnlyTheDeclinedScriptOut(t *testing.T) {
	keep := transfer.Hook{Event: "Stop", Shown: "keep", Script: "keep.sh"}
	drop := transfer.Hook{Event: "Stop", Shown: "drop", Script: "drop.sh"}
	secret := firstrun.UnsureSecret{Line: 3, Text: "echo plus", Variable: "PLUS_KEY"}
	var prompts []string
	ui := &termiotest.Mock{IsInteractiveResult: true, SelectFn: answerSequenced(&prompts, "y", "n")}
	offer := firstrun.HookOffer{
		Runnable:       []transfer.Hook{keep, drop},
		Unsure:         map[transfer.Hook]firstrun.UnsureSecret{keep: secret, drop: secret},
		DeclinedUnsure: map[transfer.Hook]bool{},
	}

	got := answersToUnsureScripts(ui, offer, []transfer.Hook{keep, drop})

	if diff := cmp.Diff([]transfer.Hook{keep}, got); diff != "" {
		t.Fatalf("chosen (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(map[transfer.Hook]bool{drop: true}, offer.DeclinedUnsure); diff != "" {
		t.Fatalf("DeclinedUnsure (-want +got):\n%s", diff)
	}
}

func TestAnswersToUnsureScriptsLeavesTheScriptOutWhenTheQuestionFailedDespiteAYes(t *testing.T) {
	var prompts []string
	promptsDone := false
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(prompt string, _ []termio.Choice, _ string) (string, error) {
			prompts = append(prompts, prompt)
			if !promptsDone {
				promptsDone = true
				return "a", nil
			}
			return "y", errors.New("closed")
		},
	}
	offer := unsureHookOffer()

	chosen, accepted := selectRunnableHooks(ui, offer)

	if accepted || len(chosen) != 0 {
		t.Fatalf(
			"accepted = %v, chosen = %v, prompts = %q, want the failed question to leave the script's hook out",
			accepted,
			chosen,
			prompts,
		)
	}
}

func TestSelectRunnableCommandsShowsTheBlockedSectionOnlyWhenSomethingIsBlocked(t *testing.T) {
	t.Run("none blocked", func(t *testing.T) {
		command := transfer.Command{Slot: "mcp.servers.x", Shown: "echo x"}
		prompt := commandOfferPrompt(t, firstrun.CommandOffer{
			Agent: "opencode2", Runnable: []transfer.Command{command},
		})
		if strings.Contains(prompt, "These cannot run in the sandbox") {
			t.Errorf("prompt = %q, want no blocked section", prompt)
		}
	})
	t.Run("one blocked", func(t *testing.T) {
		blocked := transfer.Command{
			Slot: "mcp.servers.x", Shown: "deno fmt", Reason: "deno is not in the sandbox image",
		}
		prompt := commandOfferPrompt(t, firstrun.CommandOffer{
			Agent:    "opencode2",
			Runnable: []transfer.Command{{Slot: "mcp.servers.y", Shown: "echo y"}},
			Blocked:  []transfer.Command{blocked},
		})
		const want = "These cannot run in the sandbox and are left out:\n" +
			"  mcp.servers.x: deno fmt (deno is not in the sandbox image)\n"
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt = %q, want it to contain %q", prompt, want)
		}
	})
}

func TestSelectRunnableCommandsRestAnswerRequiresAcceptanceWithoutError(t *testing.T) {
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		ConfirmFn:           func(string) bool { return false },
	}

	chosen, accepted := selectRunnableCommands(ui, firstrun.CommandOffer{
		Agent: "opencode2",
		Blocked: []transfer.Command{
			{Slot: "mcp.servers.x", Shown: "deno fmt", Reason: "deno is not in the sandbox image"},
		},
	})

	if accepted || len(chosen) != 0 {
		t.Fatalf("accepted = %v, chosen = %v, want declining", accepted, chosen)
	}

	ui = &termiotest.Mock{
		IsInteractiveResult: true,
		ConfirmFn:           func(string) bool { return true },
		ConfirmErr:          errors.New("closed"),
	}
	chosen, accepted = selectRunnableCommands(ui, firstrun.CommandOffer{
		Agent: "opencode2",
		Blocked: []transfer.Command{
			{Slot: "mcp.servers.x", Shown: "deno fmt", Reason: "deno is not in the sandbox image"},
		},
	})
	if accepted || len(chosen) != 0 {
		t.Fatalf("accepted = %v, chosen = %v, want an error to decline", accepted, chosen)
	}
}

func TestSelectRunnableCommandsWarnsSwitchedOffOnlyWhenACommandIsDisabled(t *testing.T) {
	command := transfer.Command{Slot: "mcp.servers.on", Shown: "echo on"}

	prompt := commandOfferPrompt(t, firstrun.CommandOffer{
		Agent: "opencode2", Runnable: []transfer.Command{command},
	})

	if strings.Contains(prompt, "stays off in the config") {
		t.Errorf("prompt = %q, want no switched-off warning", prompt)
	}
}

func TestSelectRunnableCommandsSelectErrorDiscardsAnAnswer(t *testing.T) {
	command := transfer.Command{Slot: "mcp.servers.x", Shown: "echo x"}
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn: func(string, []termio.Choice, string) (string, error) {
			return importAllCommands, errors.New("closed")
		},
	}

	chosen, accepted := selectRunnableCommands(ui, firstrun.CommandOffer{
		Agent: "opencode2", Runnable: []transfer.Command{command},
	})

	if accepted || len(chosen) != 0 {
		t.Fatalf("accepted = %v, chosen = %v, want an error to decline", accepted, chosen)
	}
}

func TestSelectRunnableCommandsChooseEachErrorDiscardsChosenCommands(t *testing.T) {
	command := transfer.Command{Slot: "mcp.servers.x", Shown: "echo x"}
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            func(string, []termio.Choice, string) (string, error) { return chooseCommands, nil },
		ConfirmFn:           func(string) bool { return true },
		ConfirmErr:          errors.New("closed"),
	}

	chosen, accepted := selectRunnableCommands(ui, firstrun.CommandOffer{
		Agent: "opencode2", Runnable: []transfer.Command{command},
	})

	if accepted || len(chosen) != 0 {
		t.Fatalf("accepted = %v, chosen = %v, want the error to discard the chosen command", accepted, chosen)
	}
}

func TestSelectRunnableCommandsShowsAdmittedCwdAndEnvironment(t *testing.T) {
	command := transfer.Command{
		Slot: "mcp.servers.everything", Shown: "echo ok", Program: "echo",
		Detail: "cwd: .; environment: LOG_LEVEL=info, MCP_API_KEY from {env:MCP_API_KEY}",
	}

	prompt := commandOfferPrompt(t, firstrun.CommandOffer{
		Agent: "opencode2", Runnable: []transfer.Command{command},
	})

	const detail = "    cwd: .; environment: LOG_LEVEL=info, MCP_API_KEY from {env:MCP_API_KEY}\n"
	if !strings.Contains(prompt, detail) {
		t.Errorf("prompt = %q, want detail line %q", prompt, detail)
	}
}

func TestSelectRunnableCommandsChooseEachShowsTheDetail(t *testing.T) {
	command := transfer.Command{
		Slot: "mcp.servers.everything", Shown: "echo ok", Program: "echo",
		Detail: "cwd: .; environment: LOG_LEVEL=info",
	}
	var prompts []string
	ui := &termiotest.Mock{
		IsInteractiveResult: true,
		SelectFn:            answerHooks(&prompts, chooseCommands),
		ConfirmFn: func(prompt string) bool {
			prompts = append(prompts, prompt)
			return true
		},
	}

	_, _ = selectRunnableCommands(ui, firstrun.CommandOffer{
		Agent: "opencode2", Runnable: []transfer.Command{command},
	})

	if len(prompts) != 2 {
		t.Fatalf("prompts = %q, want the select and confirm prompts", prompts)
	}
	for index, prompt := range prompts {
		if !strings.Contains(prompt, "    cwd: .; environment: LOG_LEVEL=info") {
			t.Errorf("prompt %d = %q, want the detail line", index, prompt)
		}
	}
}
