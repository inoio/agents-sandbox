package journeys

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestProjectFileProblem(t *testing.T) {
	t.Parallel()
	suiteRoot := t.TempDir()
	dir := filepath.Join(suiteRoot, "project")
	if err := os.Mkdir(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "journey.txt")

	if problem := projectFileProblem(suiteRoot, dir, "journey.txt", "hello"); problem == nil ||
		!strings.Contains(problem.Error(), "not") {
		t.Errorf("a missing file: problem = %v, want one", problem)
	}
	if err := os.WriteFile(path, []byte("other"), 0o600); err != nil {
		t.Fatal(err)
	}
	if problem := projectFileProblem(suiteRoot, dir, "journey.txt", "hello"); problem == nil ||
		!strings.Contains(problem.Error(), "other") {
		t.Errorf("wrong content: problem = %v, want one naming the content", problem)
	}
	if err := os.WriteFile(path, []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if problem := projectFileProblem(suiteRoot, dir, "journey.txt", "hello"); problem != nil {
		t.Errorf("the written file, owned by this user: problem = %v", problem)
	}
}

func TestStepAssertProjectFileReadsTheJourneysProject(t *testing.T) {
	t.Parallel()
	suiteRoot := t.TempDir()
	project := filepath.Join(suiteRoot, "project")
	if err := os.Mkdir(project, 0o750); err != nil {
		t.Fatal(err)
	}
	ctx := &Context{TB: t, Root: suiteRoot, Project: project}
	if err := os.WriteFile(filepath.Join(ctx.Project, "written.txt"), []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := stepAssertProjectFile("written.txt", "hi", time.Millisecond).Run(ctx); err != nil {
		t.Fatalf("a written file: %v", err)
	}
	err := stepAssertProjectFile("never.txt", "hi", 50*time.Millisecond).Run(ctx)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a file never written: error = %v, want the missing-file cause preserved", err)
	}
}

func TestExperimentalNoticeProblem(t *testing.T) {
	t.Parallel()
	const notice = "hermes is experimental — not well tested with agents-sandbox"
	cases := []struct {
		name    string
		agent   string
		output  string
		problem bool
	}{
		{name: "experimental with notice", agent: "hermes", output: notice},
		{name: "experimental without notice", agent: "hermes", output: "ready", problem: true},
		{name: "stable without notice", agent: "opencode2", output: "ready"},
		{name: "stable with notice", agent: "opencode2", output: "opencode2 is experimental — x", problem: true},
		{name: "unknown agent", agent: "nope", output: "", problem: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := experimentalNoticeProblem(tc.agent, tc.output); (got != nil) != tc.problem {
				t.Errorf("problem = %v, want problem %v", got, tc.problem)
			}
		})
	}
}

func TestReconfigPromptProblem(t *testing.T) {
	t.Parallel()
	if reconfigPromptProblem("ready") != nil {
		t.Error("no prompt: got a problem")
	}
	prompt := "agent config changed\nApplying requires restarting the server; 1 active client(s) should reconnect"
	if reconfigPromptProblem(prompt) == nil {
		t.Error("the restart prompt: got no problem")
	}
}

func TestStepUseClientSwitchesTheActiveClient(t *testing.T) {
	t.Parallel()
	ctx := &Context{TB: t}
	if err := StepUseClient(1).Run(ctx); err == nil {
		t.Fatal("no clients: got nil error")
	}
}

func TestStepScriptWriteFileArmsTheAdaptersCall(t *testing.T) {
	t.Parallel()
	stub := &armingStub{}
	project := t.TempDir()
	ctx := &Context{TB: t, Root: project, Stub: stub, Harness: opencode2Harness, Project: project}

	if err := StepScriptWriteFile("journey.txt", "hi").Run(ctx); err != nil {
		t.Fatalf("StepScriptWriteFile: %v", err)
	}
	if stub.call.Name != "write" || !strings.Contains(stub.call.Arguments, `"/workspace/journey.txt"`) {
		t.Errorf("armed call = %+v, want opencode's write of /workspace/journey.txt", stub.call)
	}
	if err := StepScriptWriteFile("x", "y").Run(&Context{TB: t, Stub: stub}); err == nil {
		t.Error("an adapter without WriteFileCall: got nil error")
	}
}

func TestStepScriptWriteFileCannotPassOnAStaleFixture(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	path := filepath.Join(project, "journey.txt")
	if err := os.WriteFile(path, []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := &Context{TB: t, Root: project, Project: project, Stub: &armingStub{}, Harness: opencode2Harness}
	if err := StepScriptWriteFile("journey.txt", "hi").Run(ctx); err != nil {
		t.Fatal(err)
	}
	if err := stepAssertProjectFile("journey.txt", "hi", time.Millisecond).Run(ctx); err == nil {
		t.Fatal("the file check passed without a new tool write")
	}
}

func TestStepScriptWriteFileKeepsFixtureCleanupInsideTheProject(t *testing.T) {
	t.Parallel()
	outer := t.TempDir()
	project := filepath.Join(outer, "project")
	if err := os.Mkdir(project, 0o750); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(outer, "outside.txt")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outer, filepath.Join(project, "outside")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../outside.txt", outside, "outside/outside.txt"} {
		stub := &armingStub{}
		ctx := &Context{TB: t, Root: outer, Project: project, Stub: stub, Harness: opencode2Harness}
		err := StepScriptWriteFile(name, "hi").Run(ctx)
		if err == nil {
			t.Errorf("the cleanup accepted an outside path %q", name)
		} else if errors.Unwrap(err) == nil && !strings.Contains(err.Error(), "cannot") {
			t.Errorf("the cleanup error for %q does not preserve its cause: %v", name, err)
		}
		if stub.call.Name != "" {
			t.Error("the tool call was armed after a failed cleanup")
		}
	}
	if content, err := os.ReadFile(outside); err != nil || string(content) != "keep" {
		t.Fatalf("the cleanup touched a file outside the project: %q, %v", content, err)
	}
}

func TestClearProjectFixtureReportsAMissingProjectAndAnUnremovableEntry(t *testing.T) {
	t.Parallel()
	suiteRoot := t.TempDir()
	missingProject := filepath.Join(suiteRoot, "absent")
	if err := clearProjectFixture(suiteRoot, missingProject, "a.txt"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing project: error = %v, want the not-exist cause preserved", err)
	}
	project := t.TempDir()
	if err := os.Mkdir(filepath.Join(project, "dir"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "dir", "child"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := clearProjectFixture(project, project, "dir")
	if err == nil || !strings.Contains(err.Error(), "clear the previous project fixture") {
		t.Fatalf("a non-empty directory: error = %v, want the fixture named", err)
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("the fixture error does not preserve its cause: %v", err)
	}
}

func TestWriteProjectFixtureCreatesAPrivateFile(t *testing.T) {
	// Not parallel: syscall.Umask changes the process-wide umask until cleanup.
	project := t.TempDir()
	previousUmask := syscall.Umask(0)
	t.Cleanup(func() { syscall.Umask(previousUmask) })

	content := []byte("fixture contents")
	if err := writeProjectFixture(project, project, "fixture", content); err != nil {
		t.Fatalf("writeProjectFixture: %v", err)
	}
	path := filepath.Join(project, "fixture")
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(content) {
		t.Errorf("fixture contents = %q, want %q", got, content)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("fixture mode = %#o, want %#o", got, os.FileMode(0o600))
	}
}

func TestWriteProjectFixtureReportsOpenAndCreateFailures(t *testing.T) {
	t.Parallel()
	suiteRoot := t.TempDir()
	missingProject := filepath.Join(suiteRoot, "missing")
	if err := writeProjectFixture(
		suiteRoot,
		missingProject,
		"fixture",
		[]byte("contents"),
	); !errors.Is(
		err,
		fs.ErrNotExist,
	) {
		t.Errorf("missing project error = %v, want the open cause preserved", err)
	}

	project := t.TempDir()
	err := writeProjectFixture(project, project, filepath.Join("missing", "fixture"), []byte("contents"))
	if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "create project fixture") {
		t.Errorf("missing parent error = %v, want the create cause and context", err)
	}
}

type armingStub struct {
	fakeStubProvider

	call ToolCall
}

func (a *armingStub) ScriptToolCall(call ToolCall) { a.call = call }

func TestVMRestartProblem(t *testing.T) {
	t.Parallel()
	if vmRestartProblem("Starting project VM ✓\nstarted existing project VM: x") != nil {
		t.Error("a restarted VM: got a problem")
	}
	if vmRestartProblem("connected to existing project VM: x") == nil {
		t.Error("an attach to a running VM: got no problem")
	}
}

func TestStepConfigureLauncherEnvWritesTheMarkerAndTheAdaptersEnv(t *testing.T) {
	t.Parallel()
	ctx := &Context{
		TB:   t,
		Home: t.TempDir(),
		Stub: fakeStubProvider{},
		Harness: Harness{
			Stub: StubSetup{Env: func(addr string) map[string]string { return map[string]string{"BASE": addr} }},
		},
	}

	if err := StepConfigureLauncherEnv().Run(ctx); err != nil {
		t.Fatalf("StepConfigureLauncherEnv: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(ctx.Home, "config", "agents-sandbox", "env"))
	if err != nil {
		t.Fatalf("read env file: %v", err)
	}
	for _, line := range []string{journeyEnvMarker + "=1", "BASE=http://stub.invalid"} {
		if !strings.Contains(string(data), line+"\n") {
			t.Errorf("env file = %q, want a line %q", data, line)
		}
	}
	if err := StepConfigureLauncherEnv().Run(&Context{TB: t, Home: t.TempDir()}); err == nil {
		t.Error("no stub on the context: got nil error")
	}
}

func TestProjectFileProblemReadsUpToTheFixtureLimit(t *testing.T) {
	t.Parallel()
	suiteRoot := t.TempDir()
	const fixtureLimit = 1 << 20
	content := strings.Repeat("x", fixtureLimit)
	if err := os.WriteFile(filepath.Join(suiteRoot, "large.txt"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if problem := projectFileProblem(suiteRoot, suiteRoot, "large.txt", content); problem != nil {
		t.Errorf("a file at the read limit: problem = %v, want none", problem)
	}
	if err := os.WriteFile(filepath.Join(suiteRoot, "large.txt"), []byte(content+"x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if problem := projectFileProblem(suiteRoot, suiteRoot, "large.txt", content+"x"); problem == nil ||
		!strings.Contains(problem.Error(), "exceeds") {
		t.Errorf("a file past the read limit: problem = %v, want the read limit to refuse it", problem)
	}
}

func TestReadProjectFixtureRejectsSymlinksAndOversizedFiles(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	project := filepath.Join(root, "project")
	if err := os.Mkdir(project, 0o750); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readProjectFixture(root, t.TempDir(), dockerBuildResultFile, dockerBuildResultLimit); err == nil {
		t.Fatal("readProjectFixture accepted a project outside the suite root")
	}
	outside := filepath.Join(t.TempDir(), "outside-marker")
	validMarker := []byte(dockerTestRunID + "\nDocker version 29.7.2, build unit-test\n")
	if err := os.WriteFile(outside, validMarker, 0o600); err != nil {
		t.Fatal(err)
	}
	resultPath := filepath.Join(project, dockerBuildResultFile)
	if err := os.Symlink(outside, resultPath); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readProjectFixture(root, project, dockerBuildResultFile, dockerBuildResultLimit); err == nil ||
		!strings.Contains(err.Error(), "regular file") {
		t.Fatalf("symlink result error = %v, want the non-regular-file refusal", err)
	}
	if content, err := os.ReadFile(outside); err != nil || string(content) != string(validMarker) {
		t.Fatalf("outside marker = %q, %v; want unchanged content", content, err)
	}
	if err := os.Remove(resultPath); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(resultPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readProjectFixture(root, project, dockerBuildResultFile, dockerBuildResultLimit); err == nil ||
		!strings.Contains(err.Error(), "regular file") {
		t.Fatalf("FIFO result error = %v, want the non-regular-file refusal", err)
	}
	if err := os.Remove(resultPath); err != nil {
		t.Fatal(err)
	}
	oversized := bytes.Repeat([]byte("x"), dockerBuildResultLimit+1)
	if err := os.WriteFile(resultPath, oversized, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readProjectFixture(root, project, dockerBuildResultFile, dockerBuildResultLimit); err == nil ||
		!strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversized result error = %v, want the bounded-read refusal", err)
	}
}

func TestReadProjectFixtureRefusesNonLocalAndUnopenableFixtures(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	if _, _, err := readProjectFixture(project, project, "../outside", 1); err == nil ||
		!strings.Contains(err.Error(), "is not local") {
		t.Errorf("a non-local fixture: error = %v, want the path refused", err)
	}

	if os.Geteuid() == 0 {
		t.Skip("running as root: file modes do not restrict access")
	}
	if err := os.WriteFile(filepath.Join(project, "locked"), []byte("x"), 0o000); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readProjectFixture(project, project, "locked", 1); !errors.Is(err, fs.ErrPermission) ||
		!strings.Contains(err.Error(), "open project fixture") {
		t.Errorf("an unreadable fixture: error = %v, want the wrapped open failure", err)
	}
}

func TestReadProjectFixtureReturnsAFixtureAtItsLimit(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	if err := os.WriteFile(filepath.Join(project, "fixture"), []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	content, _, err := readProjectFixture(project, project, "fixture", 5)
	if err != nil || string(content) != "12345" {
		t.Errorf("readProjectFixture = (%q, %v), want the whole fixture", content, err)
	}
	if _, _, err := readProjectFixture(project, project, "fixture", 4); err == nil ||
		!strings.Contains(err.Error(), "exceeds the 4-byte read limit") {
		t.Errorf("a fixture past the limit: error = %v, want the read limit to refuse it", err)
	}
}

func TestOpenJourneyProjectRootRefusesProjectsItCannotConfine(t *testing.T) {
	t.Parallel()
	suiteRoot := t.TempDir()
	realProject := filepath.Join(suiteRoot, "real", "project")
	if err := os.MkdirAll(realProject, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(suiteRoot, "parent"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realProject, filepath.Join(suiteRoot, "parent", "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(suiteRoot, "real"), filepath.Join(suiteRoot, "toplink")); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name        string
		suiteRoot   string
		project     string
		wantText    string
		wantWrapped bool
	}{
		{name: "missing suite root", suiteRoot: filepath.Join(suiteRoot, "absent"), project: realProject, wantText: "open suite root", wantWrapped: true},
		{name: "relative suite root", suiteRoot: ".", project: realProject, wantText: "relate journey project", wantWrapped: true},
		{name: "outside the suite root", suiteRoot: suiteRoot, project: t.TempDir(), wantText: "is outside suite root"},
		{
			name:      "symlinked first component",
			suiteRoot: suiteRoot,
			project:   filepath.Join(suiteRoot, "toplink", "project"),
			wantText:  "is not a real directory",
		},
		{
			name:      "symlinked later component",
			suiteRoot: suiteRoot,
			project:   filepath.Join(suiteRoot, "parent", "link"),
			wantText:  "is not a real directory",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			root, err := openJourneyProjectRoot(test.suiteRoot, test.project)
			if err == nil {
				_ = root.Close()
			}
			if err == nil || !strings.Contains(err.Error(), test.wantText) {
				t.Errorf("openJourneyProjectRoot error = %v, want it to contain %q", err, test.wantText)
			}
			if test.wantWrapped && errors.Unwrap(err) == nil {
				t.Errorf("openJourneyProjectRoot error = %v, want its cause preserved", err)
			}
		})
	}
}

func TestOpenJourneyProjectRootReportsAnUnopenableProject(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("running as root: directory modes do not restrict access")
	}
	suiteRoot := t.TempDir()
	project := filepath.Join(suiteRoot, "project")
	if err := os.Mkdir(project, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(project, 0o700) })

	root, err := openJourneyProjectRoot(suiteRoot, project)
	if err == nil {
		_ = root.Close()
	}
	if !errors.Is(err, fs.ErrPermission) || !strings.Contains(err.Error(), "open journey project") {
		t.Errorf("openJourneyProjectRoot error = %v, want the wrapped open failure", err)
	}
}

func TestWriteProjectFixtureWrapsAnUnremovablePreviousEntry(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	if err := os.MkdirAll(filepath.Join(project, "fixture", "child"), 0o750); err != nil {
		t.Fatal(err)
	}
	err := writeProjectFixture(project, project, "fixture", []byte("contents"))
	if err == nil || !strings.Contains(err.Error(), "remove previous project fixture") || errors.Unwrap(err) == nil {
		t.Errorf("a non-empty directory in the way: error = %v, want the wrapped removal failure", err)
	}
}

// sentStub is a stub whose turns held exactly the text it names.
type sentStub struct {
	fakeStubProvider

	sent string
}

func (s sentStub) SentToModel(text string) bool { return text == s.sent }

func TestStepScriptShellCommandArmsTheHarnesssShellCall(t *testing.T) {
	t.Parallel()
	for agentName, want := range map[string]ToolCall{
		claudeCodeAgentName: {Name: "Bash", Arguments: `{"command":"touch x"}`},
		codexAgentName:      {Name: "exec_command", Arguments: `{"cmd":"touch x"}`},
	} {
		stub := &armingStub{}
		c := &Context{TB: t, Stub: stub, Harness: Harnesses[agentName]}
		if err := StepScriptShellCommand("touch x").Run(c); err != nil {
			t.Fatal(err)
		}
		if stub.call != want {
			t.Errorf("%s: call = %+v, want %+v", agentName, stub.call, want)
		}
	}
	for name, c := range map[string]*Context{
		"no stub":       {TB: t, Harness: claudeCodeHarness},
		"no shell call": {TB: t, Stub: &armingStub{}},
	} {
		if err := StepScriptShellCommand("touch x").Run(c); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestStepAssertSentToModel(t *testing.T) {
	t.Parallel()
	c := &Context{TB: t, Stub: sentStub{sent: "seen"}}
	if err := stepAssertSentToModel("it", "seen", time.Millisecond).Run(c); err != nil {
		t.Errorf("sent text: %v", err)
	}
	if err := stepAssertSentToModel("it", "unseen", time.Millisecond).Run(c); err == nil {
		t.Error("unsent text: want an error")
	}
	if err := stepAssertSentToModel("it", "seen", time.Millisecond).Run(&Context{TB: t}); err == nil {
		t.Error("without a stub: want an error")
	}
}
