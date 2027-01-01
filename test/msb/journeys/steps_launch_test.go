package journeys

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// TestStepSeedHostConfigDerivesFilesFromContext pins the changed step contract:
// the host files are built from the journey context at run time, so a host config
// can point at a facility an earlier step provisioned (UC4's provider baseURL is
// the stub's runtime address). It also pins where the files land: under the
// isolated HOME the first-run host probe reads.
func TestStepSeedHostConfigDerivesFilesFromContext(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	ctx := &Context{TB: t, Agent: "opencode2", Home: home}
	const rel = ".config/opencode/opencode.jsonc"
	const content = `{"provider":{"stub":{}}}`

	built := false
	step := StepSeedHostConfig(func(c *Context) (map[string]string, error) {
		built = true
		if c != ctx {
			t.Errorf("the builder got context %p, want %p", c, ctx)
		}
		return map[string]string{rel: content}, nil
	})
	if err := step.Run(ctx); err != nil {
		t.Fatalf("StepSeedHostConfig: %v", err)
	}
	if !built {
		t.Fatal("the builder was not called")
	}
	// The isolated HOME is <homeBase>/home (driver.homeDirName, unexported).
	written, err := os.ReadFile(filepath.Join(home, "home", rel))
	if err != nil {
		t.Fatalf("read the seeded host config: %v", err)
	}
	if string(written) != content {
		t.Errorf("seeded content = %q, want %q", written, content)
	}
}

func TestResumeHolderDefaultsToTheFirstClient(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ configured, want int }{{0, 1}, {1, 1}, {2, 2}, {-3, 1}} {
		if got := (Driving{ResumeHolder: tc.configured}).resumeHolder(); got != tc.want {
			t.Errorf("ResumeHolder %d resolves to %d, want %d", tc.configured, got, tc.want)
		}
	}
}

func TestResumeHolderStepsUseTheAdaptersClient(t *testing.T) {
	t.Parallel()
	first, second := &driver.Session{}, &driver.Session{}
	c := &Context{
		TB: t, Clients: []*driver.Session{first, second},
		Harness: Harness{Drive: Driving{ResumeHolder: 2}},
	}
	if err := StepUseResumeHolder().Run(c); err != nil {
		t.Fatalf("StepUseResumeHolder: %v", err)
	}
	if c.Session != second {
		t.Fatal("StepUseResumeHolder did not select the adapter's resume holder")
	}

	c.Harness.Drive.ResumeHolder = 0
	if err := StepUseResumeHolder().Run(c); err != nil {
		t.Fatalf("StepUseResumeHolder (default): %v", err)
	}
	if c.Session != first {
		t.Fatal("the default resume holder is not the first client")
	}
}

func TestResumeHolderStepsRefuseMoreClientsThanTheJourneyStarted(t *testing.T) {
	t.Parallel()
	c := &Context{
		TB: t, Agent: gooseAgentName, Clients: []*driver.Session{{}},
		Harness: Harness{Drive: Driving{ResumeHolder: 2}},
	}
	for _, step := range []Step{StepUseResumeHolder(), StepQuitOtherClients()} {
		err := step.Run(c)
		if err == nil || !strings.Contains(err.Error(), "ResumeHolder is 2") {
			t.Errorf("%s: err = %v, want the out-of-range ResumeHolder named", step.Name, err)
		}
	}
}

// TestCommandArgvNamesTheJourneyAgent pins StepLaunchCommand's arg handling: the
// built binary, the command's own arguments, and the journey's agent named with
// --agent, with none of the other run flags StepLaunch adds.
func TestCommandArgvNamesTheJourneyAgent(t *testing.T) {
	t.Parallel()
	got := commandArgv("/tmp/agents-sandbox", []string{"config", "learn"}, "pi")
	want := []string{"/tmp/agents-sandbox", "config", "learn", "--agent", "pi"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("commandArgv = %v, want %v (-want +got):\n%s", got, want, diff)
	}
}

// TestCommandEnvNamesTheJourneysAgent pins that the step names the journey's
// agent through the launcher's agent variable, last, so it wins over any
// inherited value and covers `config learn`'s zero-pending fallback.
func TestCommandEnvNamesTheJourneysAgent(t *testing.T) {
	t.Parallel()
	ctx := &Context{Agent: "pi", Root: t.TempDir(), Home: t.TempDir()}

	env := commandEnv(ctx, []string{agentEnv + "=opencode2"})

	if got := env[len(env)-1]; got != agentEnv+"=pi" {
		t.Errorf("last env entry = %q, want %s=pi", got, agentEnv)
	}
}

func TestStepAssertStubServedPassesOnceAChatCompletionArrived(t *testing.T) {
	t.Parallel()
	stub := recordingStubProvider{requests: []StubRequest{{Method: http.MethodPost, Path: "/v1/chat/completions"}}}
	ctx := &Context{TB: t, Stub: stub}

	if err := stepAssertStubServed(time.Millisecond).Run(ctx); err != nil {
		t.Fatalf("stub served a turn, step failed: %v", err)
	}
}

func TestStepAssertStubServedFailsNamingWhatTheStubSaw(t *testing.T) {
	t.Parallel()
	stub := recordingStubProvider{requests: []StubRequest{{Method: http.MethodGet, Path: "/v1/models"}}}
	ctx := &Context{TB: t, Stub: stub}

	err := stepAssertStubServed(time.Millisecond).Run(ctx)

	if err == nil || !strings.Contains(err.Error(), "/v1/models") {
		t.Fatalf("error = %v, want a failure naming the requests the stub saw", err)
	}
}

func TestStepAssertStubServedNeedsAStub(t *testing.T) {
	t.Parallel()
	if err := stepAssertStubServed(time.Millisecond).Run(&Context{TB: t}); err == nil {
		t.Fatal("step passed with no stub on the context")
	}
}

func TestStepOwnProjectKeepsReusedImageAndCleansFreshImage(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name             string
		plain            bool
		reusedRoot       bool
		buildFails       bool
		wantError        bool
		wantCleanupCount int
	}{
		{name: "fresh root", wantCleanupCount: 1},
		{name: "reused root", reusedRoot: true},
		{name: "fresh root build fails after tag creation", buildFails: true, wantError: true, wantCleanupCount: 1},
		{name: "reused root build fails", reusedRoot: true, buildFails: true, wantError: true},
		{name: "plain project on a fresh root", plain: true, wantCleanupCount: 1},
		{name: "plain project on a reused root", plain: true, reusedRoot: true},
		{name: "plain project build fails on a fresh root", plain: true, buildFails: true, wantError: true, wantCleanupCount: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			binary := filepath.Join(root, "agents-sandbox")
			buildScript := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$PWD/args\"\n"
			if test.buildFails {
				buildScript += "exit 1\n"
			}
			if err := os.WriteFile(binary, []byte(buildScript), 0o700); err != nil {
				t.Fatalf("write fake launcher: %v", err)
			}
			tb := &recordingTB{}
			ctx := &Context{
				TB: tb, Root: root, RootReused: test.reusedRoot, Binary: binary, Agent: opencode2AgentName,
			}

			step := StepOwnDockerProject("docker")
			if test.plain {
				step = StepOwnProject("docker")
			}
			err := step.Run(ctx)
			if (err != nil) != test.wantError {
				t.Fatalf("step error = %v, wantError %t", err, test.wantError)
			}
			if !test.wantError {
				if want := driver.ProjectDir(root, "opencode2-docker"); ctx.Project != want {
					t.Errorf("Project = %q, want %q", ctx.Project, want)
				}
			}
			if len(tb.cleanups) != test.wantCleanupCount {
				t.Errorf("registered cleanups = %d, want %d", len(tb.cleanups), test.wantCleanupCount)
			}
			project := driver.ProjectDir(root, "opencode2-docker")
			arguments, err := os.ReadFile(filepath.Join(project, "args"))
			if err != nil {
				t.Fatalf("read image build arguments: %v", err)
			}
			if got := slices.Contains(strings.Fields(string(arguments)), "--docker"); got == test.plain {
				t.Errorf("image build arguments = %q, want --docker %t", arguments, !test.plain)
			}
		})
	}
}

func TestBuildProjectImageUsesTheJourneyDockerfileWhenSet(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		dockerfile  []byte
		wantExact   string
		wantManaged bool
	}{
		{name: "empty dockerfile uses the managed fixture", wantManaged: true},
		{name: "one-byte dockerfile is used", dockerfile: []byte("#"), wantExact: "#"},
		{
			name:       "custom dockerfile is used",
			dockerfile: driver.CurlLessProjectDockerfile,
			wantExact:  string(driver.CurlLessProjectDockerfile),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			binary := filepath.Join(root, "agents-sandbox")
			script := "#!/bin/sh\ncp .agents-sandbox/Dockerfile \"$PWD/observed-dockerfile\"\n"
			if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
				t.Fatalf("write fake launcher: %v", err)
			}
			ctx := &Context{
				TB:                t,
				Root:              root,
				Binary:            binary,
				Agent:             opencode2AgentName,
				ProjectDockerfile: tc.dockerfile,
			}
			project := driver.ProjectDir(root, "opencode2-custom-dockerfile")
			if _, err := ctx.buildProjectImage(project, false); err != nil {
				t.Fatalf("buildProjectImage: %v", err)
			}
			observed, err := os.ReadFile(filepath.Join(project, "observed-dockerfile"))
			if err != nil {
				t.Fatalf("read the Dockerfile observed by the builder: %v", err)
			}
			if tc.wantManaged {
				label := "LABEL " + driver.TestImageLabelKey + "=" + driver.TestImageLabelValue
				if !strings.Contains(string(observed), label) {
					t.Errorf("observed Dockerfile = %q, want the managed fixture carrying %q", observed, label)
				}
				return
			}
			if string(observed) != tc.wantExact {
				t.Errorf("observed Dockerfile = %q, want %q", observed, tc.wantExact)
			}
		})
	}
}

func TestStepOwnProjectThatFailsBeforeItsTagRegistersNoCleanup(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "projects"), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	tb := &recordingTB{}
	ctx := &Context{TB: tb, Root: root, Binary: filepath.Join(root, "agents-sandbox"), Agent: opencode2AgentName}

	if err := StepOwnProject("plain").Run(ctx); err == nil {
		t.Fatal("StepOwnProject() = nil error, want the projects path refused")
	}
	if len(tb.cleanups) != 0 {
		t.Errorf("registered cleanups = %d, want none without a tag", len(tb.cleanups))
	}
}

func TestWaitForReplySinceNeedsAReplySentAfterThePrompt(t *testing.T) {
	t.Parallel()
	stub := repliesStub{replies: []string{"stub-reply-1", "stub-reply-2"}}

	if err := waitForReplySince(stub, 1, time.Millisecond); err != nil {
		t.Errorf("waitForReplySince(seen 1) = %v, want stub-reply-2 found", err)
	}
	if err := waitForReplySince(stub, 2, time.Millisecond); err == nil {
		t.Error("waitForReplySince(seen 2) found a reply although none followed the prompt")
	}
}

// Another client's background request can take a numbered reply between this
// client's prompt and its answer, so the first new reply need not be its own.
func TestWaitForAnyReplyShownAcceptsAnyReplySentSinceThePrompt(t *testing.T) {
	t.Parallel()
	terminal := &fakeTerminal{output: []byte("stub-reply-1 prompt stub-reply-6")}
	offset := len("stub-reply-1 ")

	for name, tc := range map[string]struct {
		replies []string
		want    bool
	}{
		"own reply after another client's":  {replies: []string{"stub-reply-5", "stub-reply-6"}, want: true},
		"own reply before another client's": {replies: []string{"stub-reply-6", "stub-reply-7"}, want: true},
		"only another client's reply":       {replies: []string{"stub-reply-5"}, want: false},
		"only a reply before the prompt":    {replies: []string{"stub-reply-1"}, want: false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			replies := func() []string { return tc.replies }
			if got := waitForAnyReplyShown(terminal, offset, replies, time.Millisecond); got != tc.want {
				t.Errorf("waitForAnyReplyShown = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRepliesSinceLeavesOutTheRepliesBeforeThePrompt(t *testing.T) {
	t.Parallel()
	stub := repliesStub{replies: []string{"stub-reply-1", "stub-reply-2", "stub-reply-3"}}

	if got, want := repliesSince(stub, 1), []string{"stub-reply-2", "stub-reply-3"}; !slices.Equal(got, want) {
		t.Errorf("repliesSince(seen 1) = %v, want %v", got, want)
	}
}

// The client's own reply may be sent while the wait already runs on another's.
func TestWaitForAnyReplyShownTakesRepliesSentWhileItWaits(t *testing.T) {
	t.Parallel()
	terminal := &fakeTerminal{output: []byte("prompt stub-reply-6")}
	polls := 0
	replies := func() []string {
		polls++
		if polls == 1 {
			return []string{"stub-reply-5"}
		}
		return []string{"stub-reply-5", "stub-reply-6"}
	}

	if !waitForAnyReplyShown(terminal, 0, replies, 5*time.Second) {
		t.Error("waitForAnyReplyShown = false, want the reply sent after the first poll found")
	}
}

func TestStepAssertReplyShownLogsDiagnosticsWhenStubSendsNoReply(t *testing.T) {
	t.Parallel()
	ctx := &Context{TB: t, Session: &driver.Session{}, Stub: repliesStub{}}
	diagnosticsLogged := false
	step := stepAssertReplyShown(time.Millisecond, func(got *Context) {
		diagnosticsLogged = got == ctx
	})

	err := step.Run(ctx)
	if err == nil || !strings.Contains(err.Error(), "no reply") {
		t.Fatalf("step error = %v, want a missing-reply error", err)
	}
	if !diagnosticsLogged {
		t.Error("the step did not log diagnostics when the stub sent no reply")
	}
}

func TestStepAssertReplyShownLogsDiagnosticsWhenReplyIsNotShown(t *testing.T) {
	t.Parallel()
	ctx := &Context{
		TB:      t,
		Session: &driver.Session{},
		Stub:    repliesStub{replies: []string{"stub-reply-1"}},
	}
	diagnosticsLogged := false
	step := stepAssertReplyShown(time.Millisecond, func(got *Context) {
		diagnosticsLogged = got == ctx
	})

	err := step.Run(ctx)
	if err == nil || !strings.Contains(err.Error(), "did not show any of the stub's replies") {
		t.Fatalf("step error = %v, want a missing-echo error", err)
	}
	if !diagnosticsLogged {
		t.Error("the step did not log diagnostics when it failed to show the reply")
	}
}

func TestLaunchArgvPassesTheAdaptersLaunchArgsOnlyToARun(t *testing.T) {
	t.Parallel()
	ctx := &Context{
		Binary:  "asb",
		Agent:   "claude-code",
		Harness: Harness{Drive: Driving{LaunchArgs: []string{"--mode", "x"}}},
	}

	run := launchArgv(ctx, []string{"run"}, []string{"--continue"})
	if got := run[slices.Index(run, "--")+1:]; !slices.Equal(got, []string{"--mode", "x", "--continue"}) {
		t.Errorf("run agent args = %v, want the LaunchArgs then the step's", got)
	}
	shell := launchArgv(ctx, []string{"shell"}, nil)
	if slices.Contains(shell, "--") {
		t.Errorf("shell argv = %v, want no agent args", shell)
	}
	if run[0] != "asb" || !slices.Contains(run, "--no-rebuild") ||
		run[slices.Index(run, "--agent")+1] != "claude-code" {
		t.Errorf("run argv = %v, want the binary, the agent, and --no-rebuild", run)
	}
}

func TestLauncherInvocationReturnsTheIsolatedEnvironment(t *testing.T) {
	t.Parallel()
	root, home, project := t.TempDir(), t.TempDir(), t.TempDir()
	context := &Context{
		Root: root, Home: home, Project: project, Binary: "agents-sandbox",
		Agent: opencode2AgentName, Harness: opencode2Harness,
	}

	directory, environment, _ := launcherInvocation(context, []string{"shell"}, nil)
	if directory != project {
		t.Errorf("launch directory = %q, want %q", directory, project)
	}
	for _, expected := range []string{
		"HOME=" + filepath.Join(home, "home"),
		"XDG_DATA_HOME=" + filepath.Join(root, "data"),
	} {
		if !slices.Contains(environment, expected) {
			t.Errorf("isolated environment omits %q", expected)
		}
	}
}

func TestLaunchClientAddsTheSessionToTheJourneyClients(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	binary := filepath.Join(root, "launcher")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\n[ \"$1\" = shell ] || exit 91\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	context := &Context{
		TB: t, Root: root, Home: t.TempDir(), Project: root, Binary: binary,
		Agent: opencode2AgentName, Harness: opencode2Harness,
	}

	launchClient(context, []string{"shell"}, nil)
	if context.Session == nil {
		t.Fatal("launchClient did not set the active session")
	}
	if len(context.Clients) != 1 || context.Clients[0] != context.Session {
		t.Errorf("journey clients = %v, want the launched session %p", context.Clients, context.Session)
	}
	if code, err := context.Session.WaitExit(5 * time.Second); err != nil || code != 0 {
		t.Errorf("launcher exit = %d, %v; want a clean exit from the shell subcommand", code, err)
	}
}

func TestPrebuildOwnProjectImageReportsRunnerImageTagFailure(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	projectParent := filepath.Join(root, "not-a-directory")
	if err := os.WriteFile(projectParent, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cleanupRecorder := &journeyCleanupRecorder{TB: t}
	context := &Context{
		TB: cleanupRecorder, Root: root, Home: t.TempDir(),
		Project: filepath.Join(projectParent, "project"), Agent: opencode2AgentName,
	}

	err := StepPrebuildOwnProjectImage().Run(context)
	if err == nil || !strings.Contains(err.Error(), "resolve runner image cleanup tag") ||
		!errors.Is(err, syscall.ENOTDIR) {
		t.Errorf("prebuild error = %v, want the wrapped runner-image identity failure", err)
	}
	if len(cleanupRecorder.cleanups) != 0 {
		t.Errorf("runner-image derivation failure registered %d cleanups, want none", len(cleanupRecorder.cleanups))
	}
}

// A host-config builder's error (a harness without learn facts) fails the step
// instead of seeding anything.
func TestStepSeedHostConfigReportsTheBuildersError(t *testing.T) {
	t.Parallel()
	ctx := &Context{TB: t, Agent: "codex", Home: t.TempDir(), Stub: fakeStubProvider{}}

	if err := StepSeedHostConfig(uc4HostConfig).Run(ctx); err == nil || !strings.Contains(err.Error(), "learn facts") {
		t.Errorf("error = %v, want the missing learn facts named", err)
	}
}

// The setup step decides by whichever screen shows first: the setup marker
// (then it leaves the setup) or the readiness marker (then it does nothing).
func TestFirstShownMarkerPicksTheFirstListedMarkerTheOutputShows(t *testing.T) {
	t.Parallel()
	markers := []string{"Ctrl+C exit setup", "📁 /workspace"}
	cases := map[string]struct {
		output string
		want   int
	}{
		"the setup screen":         {output: "↑/↓ select · \x1b[1mCtrl+C\x1b[0m exit setup", want: 0},
		"the editor":               {output: "status 📁  /workspace", want: 1},
		"neither yet":              {output: "booting", want: -1},
		"both, setup listed first": {output: "Ctrl+C exit setup … 📁 /workspace", want: 0},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := firstShownMarker(tc.output, markers); got != tc.want {
				t.Errorf("firstShownMarker(%q) = %d, want %d", tc.output, got, tc.want)
			}
		})
	}
	if got := firstShownMarker("anything", []string{""}); got != -1 {
		t.Errorf("an empty marker matched (%d); it must never match", got)
	}
}

func TestStepExitHarnessSetupDoesNothingForAHarnessWithoutOne(t *testing.T) {
	t.Parallel()
	if err := StepExitHarnessSetup().Run(&Context{TB: t, Agent: opencode2AgentName, Harness: opencode2Harness}); err != nil {
		t.Errorf("StepExitHarnessSetup without a setup screen = %v, want nil before touching the session", err)
	}
}

// resubmitWhileBusy presses Enter again only while the harness shows its busy
// notice and no turn arrived, and stops on a turn or a quiet screen.
func TestResubmitWhileBusyEndsOnATurnOrAQuietScreen(t *testing.T) {
	t.Parallel()
	const busy = "Startup is still in progress"
	// Each recheck shows the next screen; accepted runs first in every check,
	// so it advances the screen once per tick.
	run := func(screens []string, turnAfter int) (submits int) {
		output := ""
		next := 0
		prompt := busySubmit{
			busy:   busy,
			output: func() []byte { return []byte(output) },
			submit: func() error {
				submits++
				return nil
			},
			accepted: func() bool {
				if next < len(screens) {
					output += screens[next]
					next++
				}
				return turnAfter >= 0 && submits >= turnAfter
			},
		}
		if err := resubmitWhileBusy(prompt, time.Second, time.Millisecond); err != nil {
			t.Fatal(err)
		}
		return submits
	}
	if got := run([]string{busy, busy, "working"}, 2); got != 2 {
		t.Errorf("busy twice, then a turn: %d resubmits, want 2", got)
	}
	if got := run(nil, -1); got != 0 {
		t.Errorf("never busy: %d resubmits, want none", got)
	}
	if got := run([]string{busy, busy, busy, busy, busy}, 1); got != 1 {
		t.Errorf("a notice still drawn after the turn: %d resubmits, want 1 (the turn ends it)", got)
	}
}

// A harness that is gone before the prompt is typed never echoes it, and the
// step must fail naming the unechoed prompt instead of pressing Enter anyway.
func TestStepSendPromptFailsWhenThePromptIsNeverEchoed(t *testing.T) {
	t.Parallel()
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "true")
	if _, err := ses.WaitExit(5 * time.Second); err != nil {
		t.Fatalf("the harness did not exit: %v", err)
	}
	c := &Context{TB: t, Session: ses}

	err := StepSendPrompt("hello").Run(c)
	if err == nil || !strings.Contains(err.Error(), "exited") {
		t.Errorf("StepSendPrompt error = %v, want the exited harness named as the unechoed prompt", err)
	}
}

// A harness that rejects a prompt as too early gets Enter again also where no
// turn can reach the stub: its editor would otherwise keep the prompt.
func TestStepSendPromptResubmitsWhileBusyWithoutAReachableStub(t *testing.T) {
	t.Parallel()
	const script = `read prompt; echo "$0"; read again; : > "$1"; sleep 30`
	for name, stub := range map[string]StubProvider{"an unreachable stub": fakeStubProvider{}, "no stub": nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			accepted := filepath.Join(t.TempDir(), "accepted")
			c := &Context{
				TB: t, Stub: stub, Harness: piFamilyHarness(""),
				Spec: driver.Spec{Network: "none"}, // The step stops watching after a few quiet rechecks; 200ms
				// each leaves a loaded runner's shell time to print the notice.
				TimeoutFactor: 0.2,
				Session: driver.MustStartUnderPTY(t, t.TempDir(), nil,
					"sh", "-c", script, piStartupBusyMarker, accepted),
			}
			if err := StepSendPrompt("hello").Run(c); err != nil {
				t.Fatal(err)
			}
			// The shell creates the file only after it read the last Enter.
			err := pollUntil(5*time.Second, 10*time.Millisecond, func() (bool, error) {
				_, statErr := os.Stat(accepted)
				return statErr == nil, nil
			}, func() error { return nil })
			if _, statErr := os.Stat(accepted); err != nil || statErr != nil {
				t.Errorf("the rejected prompt was not submitted again: %v", statErr)
			}
		})
	}
}

// Only a harness with a busy notice whose Enter is safe to repeat is watched
// after an unconfirmable submit; the others are not waited on.
func TestSubmitUnconfirmedWaitsOnlyForARepeatableBusyNotice(t *testing.T) {
	t.Parallel()
	for name, drive := range map[string]Driving{
		"no busy notice":        {},
		"an interrupting Enter": {StartupBusyMarker: piStartupBusyMarker, EnterInterrupts: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sleep", "30")
			start := time.Now()
			if err := submitUnconfirmed(ses, drive, 1); err != nil {
				t.Fatal(err)
			}
			if waited := time.Since(start); waited >= scaled(busyRecheck) {
				t.Errorf("waited %s for a notice", waited)
			}
		})
	}
}

func TestSubmitUnconfirmedReportsAnEnterItCannotSend(t *testing.T) {
	t.Parallel()
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sleep", "30")
	ses.Close()
	if err := submitUnconfirmed(ses, Driving{}, 1); err == nil {
		t.Error("got nil error for a closed session")
	}
}

// confirmSubmit sends again only while no evidence of the submit arrived: Enter
// first, then a retype once, then it leaves the failure to the turn check.
func TestConfirmSubmitResendsOnlyWithoutEvidence(t *testing.T) {
	t.Parallel()
	run := func(seenAfter int) (enters, retypes int) {
		sends := 0
		prompt := unconfirmedSubmit{
			logf: t.Logf,
			seen: func() bool { return seenAfter >= 0 && sends >= seenAfter },
			enter: func() error {
				enters++
				sends++
				return nil
			},
			retype: func() error {
				retypes++
				sends++
				return nil
			},
		}
		if err := confirmSubmit(prompt, 5*time.Millisecond); err != nil {
			t.Fatal(err)
		}
		return enters, retypes
	}
	if enters, retypes := run(0); enters != 0 || retypes != 0 {
		t.Errorf("seen at once: %d enters, %d retypes; want none", enters, retypes)
	}
	if enters, retypes := run(1); enters != 1 || retypes != 0 {
		t.Errorf("seen after one Enter: %d enters, %d retypes; want 1, 0", enters, retypes)
	}
	if enters, retypes := run(3); enters != submitEnters || retypes != 1 {
		t.Errorf("seen after the retype: %d enters, %d retypes; want %d, 1", enters, retypes, submitEnters)
	}
	if enters, retypes := run(-1); enters != submitEnters || retypes != 1 {
		t.Errorf("never seen: %d enters, %d retypes; want %d, 1, then give up", enters, retypes, submitEnters)
	}
}

func TestHostEnvReachesEveryLauncherEnvironment(t *testing.T) {
	t.Parallel()
	context := &Context{Root: t.TempDir(), Home: t.TempDir(), Agent: opencode2AgentName, Harness: opencode2Harness}
	if err := StepSetHostEnv("B_NAME", "b").Run(context); err != nil {
		t.Fatalf("StepSetHostEnv: %v", err)
	}
	if err := StepSetHostEnv("A_NAME", "a").Run(context); err != nil {
		t.Fatalf("StepSetHostEnv: %v", err)
	}

	for name, environment := range map[string][]string{
		"launcher": withHostEnv(context, nil),
		"command":  commandEnv(context, nil),
	} {
		first, second := slices.Index(environment, "A_NAME=a"), slices.Index(environment, "B_NAME=b")
		if first < 0 || second < first {
			t.Errorf("%s environment = %v, want A_NAME=a before B_NAME=b", name, environment)
		}
	}
	if _, environment, _ := launcherInvocation(
		context,
		[]string{runCommand},
		nil,
	); !slices.Contains(
		environment,
		"A_NAME=a",
	) {
		t.Errorf("launcher invocation omits the host variable")
	}
}

// Only a harness that writes its provider config into the home volume leaves
// the shared project.
func TestStepOwnProjectForProviderConfigMovesOnlyHarnessesThatWriteIt(t *testing.T) {
	t.Parallel()
	shared := &Context{TB: t, Agent: opencode2AgentName, Harness: opencode2Harness, Project: "shared"}
	if err := StepOwnProjectForProviderConfig("uc1").Run(shared); err != nil || shared.Project != "shared" {
		t.Errorf("opencode2: project = %q, %v, want the shared one", shared.Project, err)
	}
	root := t.TempDir()
	own := &Context{
		TB: t, Agent: codexAgentName, Harness: codexHarness, Root: root,
		Binary: filepath.Join(root, "no-launcher"), Project: "shared",
	}
	if err := StepOwnProjectForProviderConfig("uc1").Run(own); err == nil {
		t.Error("codex: got nil error, want the image build of its own project attempted")
	}
}

// A journey that puts a provider config into a harness's home isolates it
// first: the launcher later removes only the keys it wrote, which leaves a
// provider codex refuses in the shared home volume.
func TestJourneysThatWriteAProviderConfigLeaveTheSharedProject(t *testing.T) {
	t.Parallel()
	writers := []string{StepSeedProviderInVM().Name, StepSeedHostConfig(nil).Name}
	for _, journey := range Journeys {
		if !journey.LearnMode || !slices.Contains(journey.Harnesses, codexAgentName) {
			continue
		}
		writes := slices.ContainsFunc(journey.Steps, func(s Step) bool { return slices.Contains(writers, s.Name) })
		isolates := slices.ContainsFunc(journey.Steps, func(s Step) bool {
			return strings.Contains(s.Name, "a project of its own")
		})
		if writes && !isolates {
			t.Errorf("journey %q writes a provider config into the shared codex home volume", journey.Name)
		}
	}
}
