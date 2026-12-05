package journeys

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/go-git/go-git/v5"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

func TestWorktreeSessionJourneyCreatesWritesAndReuses(t *testing.T) {
	var names []string
	for _, step := range worktreeSessionJourney.Steps {
		names = append(names, step.Name)
	}
	steps := strings.Join(names, "\n")
	for _, want := range []string{
		"git checkout with a commit",
		"relative to the agent's directory",
		"--worktree <name>",
		"reports it created the worktree",
		"registers the guest worktree",
		"is in the agent's worktree and not in the host project",
		"reports it reuses the worktree",
		"removes the worktree from a shell in the VM",
		"no longer registers the worktree",
	} {
		if !strings.Contains(steps, want) {
			t.Errorf("no step naming %q in:\n%s", want, steps)
		}
	}
	if len(worktreeSessionJourney.Harnesses) != 1 || worktreeSessionJourney.Harnesses[0] != opencode2AgentName {
		t.Fatalf("harnesses = %v, want opencode2 only", worktreeSessionJourney.Harnesses)
	}
	name := newWorktreeName()
	if !strings.HasPrefix(name, "journey-wt-") || len(name) == len("journey-wt-") ||
		strings.ContainsAny(name, "/_ ") || name != strings.ToLower(name) {
		t.Errorf("worktree name %q is no slug", name)
	}
}

func TestEnsureGitCheckoutCommitsOnceAndKeepsAnExistingCheckout(t *testing.T) {
	dir := t.TempDir()

	if err := ensureGitCheckout(dir); err != nil {
		t.Fatal(err)
	}
	repository, err := git.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	first, err := repository.Head()
	if err != nil {
		t.Fatalf("no HEAD after the first call: %v", err)
	}

	if err := ensureGitCheckout(dir); err != nil {
		t.Fatal(err)
	}
	again, err := repository.Head()
	if err != nil || again.Hash() != first.Hash() {
		t.Fatalf("HEAD = %v (%v), want the first commit %v kept", again, err, first.Hash())
	}

	if err := ensureGitCheckout(filepath.Join(dir, worktreeSeedFile)); err == nil {
		t.Error("a file as the project: got nil error")
	}
}

func TestWorktreeDirInReadsTheReportedDirectory(t *testing.T) {
	output := "reusing existing worktree \"only-reused\": /guest/r\n" +
		"\x1b[32mcreated worktree \"other\": /guest/other\x1b[0m\n" +
		"created worktree \"wt\": /guest/wt (detached HEAD)\n" +
		"reusing existing worktree \"wt\": /guest/wt-reused\n"

	for verb, want := range map[string]string{"created": "/guest/wt", "reusing existing": "/guest/wt-reused"} {
		if got, err := worktreeDirIn(output, verb, "wt"); err != nil || got != want {
			t.Errorf("%s: dir = %q (%v), want %q", verb, got, err, want)
		}
	}
	if _, err := worktreeDirIn(output, "created", "missing"); err == nil {
		t.Error("an unreported name: got nil error")
	}
	if _, err := worktreeDirIn(output, "created", "only-reused"); err == nil {
		t.Error("a name reported with another verb: got nil error")
	}
	if _, err := worktreeDirIn(`created worktree "wt": /work`, "created", "wt"); err == nil {
		t.Error("a line still being written: got nil error")
	}
}

// worktreeLauncher starts a fake launcher printing line, as the real one
// reports its worktree.
func worktreeLauncher(t *testing.T, line string) *driver.Session {
	t.Helper()
	ses := driver.MustStartUnderPTY(t, "", nil, "/bin/sh", "-c", "printf '%s\\n' "+shellQuote(line)+"; sleep 30")
	t.Cleanup(ses.Close)
	return ses
}

func TestStepWaitWorktreeStoresAndPinsTheDirectory(t *testing.T) {
	const name = "journey-wt-test"
	created := worktreeLauncher(t, `created worktree "`+name+`": /guest/wt`)
	c := &Context{TB: t, Session: created, WorktreeName: name}

	if err := StepWaitWorktree(worktreeCreated).Run(c); err != nil || c.WorktreeDir != "/guest/wt" {
		t.Fatalf("created: dir = %q (%v), want /guest/wt", c.WorktreeDir, err)
	}

	c.Session = worktreeLauncher(t, `reusing existing worktree "`+name+`": /guest/wt`)
	if err := StepWaitWorktree(worktreeReused).Run(c); err != nil {
		t.Fatalf("a reuse at the created directory: %v", err)
	}
	c.Session = worktreeLauncher(t, `reusing existing worktree "`+name+`": /guest/elsewhere`)
	err := StepWaitWorktree(worktreeReused).Run(c)
	if err == nil || !strings.Contains(err.Error(), "want the created /guest/wt") {
		t.Errorf("a reuse at another directory: %v", err)
	}
	if err := StepWaitWorktree(worktreeCreated).Run(&Context{TB: t, WorktreeName: name}); err == nil ||
		!strings.Contains(err.Error(), "no session") {
		t.Errorf("no session: %v", err)
	}
	if err := StepWaitWorktree(worktreeCreated).Run(&Context{TB: t, Session: created}); err == nil {
		t.Error("no worktree name: got nil error")
	}
	exited := driver.MustStartUnderPTY(t, "", nil, "/bin/sh", "-c", "exit 0")
	t.Cleanup(exited.Close)
	err = StepWaitWorktree(worktreeCreated).Run(&Context{TB: t, Session: exited, WorktreeName: name})
	if err == nil || !strings.Contains(err.Error(), "did not report it created the worktree") {
		t.Errorf("a launcher that exited without a report: %v", err)
	}
}

func TestHostRegistersWorktreeFindsTheGuestWorktree(t *testing.T) {
	gitDir := t.TempDir()
	register := func(name, gitdir string) {
		t.Helper()
		dir := filepath.Join(gitDir, "worktrees", name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "gitdir"), []byte(gitdir+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if registered, err := hostRegistersWorktree(gitDir, "/guest/wt"); err != nil || registered {
		t.Errorf("no worktrees dir: registered %v (%v), want false", registered, err)
	}
	register("other", "/guest/other/.git")
	if err := os.MkdirAll(filepath.Join(gitDir, "worktrees", "no-gitdir"), 0o700); err != nil {
		t.Fatal(err)
	}
	if registered, err := hostRegistersWorktree(gitDir, "/guest/wt"); err != nil || registered {
		t.Errorf("only another worktree: registered %v (%v), want false", registered, err)
	}

	register("wt", "/guest/wt/.git")

	if registered, err := hostRegistersWorktree(gitDir, "/guest/wt"); err != nil || !registered {
		t.Errorf("the worktree registered: registered %v (%v), want true", registered, err)
	}
	if _, err := hostRegistersWorktree(
		gitDir,
		"",
	); err == nil ||
		!strings.Contains(err.Error(), "no worktree directory") {
		t.Errorf("no worktree directory: %v", err)
	}
}

func TestHostRegistersWorktreeReportsAnUnreadableRegistration(t *testing.T) {
	notADir := t.TempDir()
	if err := os.WriteFile(filepath.Join(notADir, "worktrees"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := hostRegistersWorktree(notADir, "/guest/wt"); !errors.Is(err, syscall.ENOTDIR) {
		t.Errorf("a worktrees file: %v, want the wrapped ENOTDIR", err)
	}

	gitdirIsDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(gitdirIsDir, "worktrees", "wt", "gitdir"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := hostRegistersWorktree(
		gitdirIsDir,
		"/guest/wt",
	); err == nil ||
		!strings.Contains(err.Error(), "read the host worktree registration") {
		t.Errorf("an unreadable gitdir: %v", err)
	}
	project := t.TempDir()
	if err := os.MkdirAll(filepath.Join(project, ".git", "worktrees", "wt", "gitdir"), 0o700); err != nil {
		t.Fatal(err)
	}
	err := StepAssertWorktreeUnregisteredOnHost().Run(&Context{TB: t, Project: project, WorktreeDir: "/guest/wt"})
	if err == nil {
		t.Error("the cleanup check passed on an unreadable registration")
	}
}

// scriptedStub records the tool calls a step scripts.
type scriptedStub struct {
	fakeStubProvider

	calls *[]ToolCall
}

func (s scriptedStub) ScriptToolCall(call ToolCall) { *s.calls = append(*s.calls, call) }

func TestStepScriptWriteRelativeFileScriptsARelativePath(t *testing.T) {
	project := t.TempDir()
	stale := filepath.Join(project, worktreeFile)
	if err := os.WriteFile(stale, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	var calls []ToolCall
	c := &Context{
		TB: t, Project: project, Agent: opencode2AgentName, Harness: Harnesses[opencode2AgentName],
		Stub: scriptedStub{calls: &calls},
	}

	if err := StepScriptWriteRelativeFile(worktreeFile, worktreeFileContent).Run(c); err != nil {
		t.Fatal(err)
	}

	want := c.Harness.Drive.WriteFileCall(worktreeFile, worktreeFileContent)
	if len(calls) != 1 || calls[0] != want {
		t.Fatalf("scripted %v, want %v", calls, want)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("the stale host fixture survived: %v", err)
	}
	if err := StepScriptWriteRelativeFile(worktreeFile, "x").Run(&Context{TB: t}); err == nil ||
		!strings.Contains(err.Error(), "no stub provider") {
		t.Errorf("no stub: %v", err)
	}
	if err := StepScriptWriteRelativeFile(worktreeFile, "x").Run(&Context{
		TB: t, Project: filepath.Join(project, "missing"), Harness: Harnesses[opencode2AgentName],
		Stub: scriptedStub{calls: &calls},
	}); err == nil || !strings.Contains(err.Error(), "open the journey project") {
		t.Errorf("a project that cannot be opened: %v", err)
	}
	if err := StepScriptWriteRelativeFile(worktreeFile, "x").Run(
		&Context{TB: t, Project: project, Stub: scriptedStub{calls: &calls}}); err == nil {
		t.Error("no WriteFileCall: got nil error")
	}
}

func TestStepAssertWorktreeFileRefusesAWriteThatReachedTheHost(t *testing.T) {
	project := t.TempDir()
	if err := os.WriteFile(filepath.Join(project, worktreeFile), []byte(worktreeFileContent), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &Context{TB: t, Project: project, WorktreeDir: "/guest/wt"}

	err := StepAssertWorktreeFile(worktreeFile, worktreeFileContent).Run(c)
	if err == nil || !strings.Contains(err.Error(), "reached the host project") {
		t.Errorf("a write in the host project: %v", err)
	}
	c.WorktreeDir = ""
	if err := StepAssertWorktreeFile(worktreeFile, worktreeFileContent).Run(c); err == nil ||
		!strings.Contains(err.Error(), "no worktree directory") {
		t.Errorf("no worktree directory: %v", err)
	}
	notADir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notADir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err = StepAssertWorktreeFile(worktreeFile, worktreeFileContent).Run(
		&Context{TB: t, Project: notADir, WorktreeDir: "/guest/wt"})
	if err == nil || !strings.Contains(err.Error(), "check the host project") {
		t.Errorf("a host project that cannot be checked: %v", err)
	}
}

// worktreeShellContext is a Context whose launcher is a fake `shell` that
// expects to read the worktree file and prints output.
func worktreeShellContext(t *testing.T, output string) *Context {
	t.Helper()
	c := shellLoginContext(t, opencode2AgentName, "cat "+shellQuote("/guest/wt/"+worktreeFile))
	script, err := os.ReadFile(c.Binary)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		c.Binary,
		append(script, []byte("printf '%s\\n' "+shellQuote(output)+"\n")...),
		0o700,
	); err != nil {
		t.Fatal(err)
	}
	c.Project = t.TempDir()
	c.WorktreeDir = "/guest/wt"
	return c
}

func TestStepAssertWorktreeFileReadsTheGuestWorktree(t *testing.T) {
	if err := StepAssertWorktreeFile(worktreeFile, worktreeFileContent).Run(
		worktreeShellContext(t, worktreeFileContent)); err != nil {
		t.Fatalf("the file in the worktree: %v", err)
	}
	err := StepAssertWorktreeFile(worktreeFile, worktreeFileContent).Run(worktreeShellContext(t, "other"))
	if err == nil || !strings.Contains(err.Error(), "does not hold") {
		t.Errorf("another content in the worktree: %v", err)
	}
	failing := worktreeShellContext(t, worktreeFileContent)
	script, readErr := os.ReadFile(failing.Binary)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if writeErr := os.WriteFile(failing.Binary, append(script, []byte("exit 4\n")...), 0o700); writeErr != nil {
		t.Fatal(writeErr)
	}
	err = StepAssertWorktreeFile(worktreeFile, worktreeFileContent).Run(failing)
	if err == nil || !strings.Contains(err.Error(), "exit 4") {
		t.Errorf("a read that printed the content but failed: %v", err)
	}
}

func TestStepAssertWorktreeFileKeepsTheActiveClient(t *testing.T) {
	c := worktreeShellContext(t, worktreeFileContent)
	active := worktreeLauncher(t, "the harness")
	c.Session, c.Clients = active, []*driver.Session{active}

	if err := StepAssertWorktreeFile(worktreeFile, worktreeFileContent).Run(c); err != nil {
		t.Fatal(err)
	}

	if c.Session != active || len(c.Clients) != 1 {
		t.Errorf("active client %p of %d, want the harness %p alone", c.Session, len(c.Clients), active)
	}
}

func TestStepAssertWorktreeUnregisteredOnHost(t *testing.T) {
	project := t.TempDir()
	registration := filepath.Join(project, ".git", "worktrees", "wt")
	if err := os.MkdirAll(registration, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(registration, "gitdir"), []byte("/guest/wt/.git\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &Context{TB: t, Project: project, WorktreeDir: "/guest/wt"}

	err := StepAssertWorktreeUnregisteredOnHost().Run(c)
	if err == nil || !strings.Contains(err.Error(), "still registers") {
		t.Errorf("a registration left: %v", err)
	}

	if err := os.RemoveAll(registration); err != nil {
		t.Fatal(err)
	}

	if err := StepAssertWorktreeUnregisteredOnHost().Run(c); err != nil {
		t.Errorf("the registration removed: %v", err)
	}
	if err := StepAssertWorktreeUnregisteredOnHost().Run(&Context{TB: t, Project: project}); err == nil {
		t.Error("no worktree directory: got nil error")
	}
}

func TestStepRemoveWorktreeInGuestRunsTheGuestRemoval(t *testing.T) {
	removal := func(t *testing.T, tail string) *Context {
		t.Helper()
		c := shellLoginContext(
			t,
			opencode2AgentName,
			"git -C /workspace worktree remove --force "+shellQuote("/guest/wt"),
		)
		script, err := os.ReadFile(c.Binary)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(c.Binary, append(script, []byte(tail)...), 0o700); err != nil {
			t.Fatal(err)
		}
		c.WorktreeDir = "/guest/wt"
		return c
	}

	if err := StepRemoveWorktreeInGuest().Run(removal(t, "")); err != nil {
		t.Fatalf("a removal that succeeds: %v", err)
	}
	err := StepRemoveWorktreeInGuest().Run(removal(t, "exit 4\n"))
	if err == nil || !strings.Contains(err.Error(), "exited 4") {
		t.Errorf("a removal that fails: %v", err)
	}
	if err := StepRemoveWorktreeInGuest().Run(&Context{TB: t}); err == nil {
		t.Error("no worktree directory: got nil error")
	}
}

func TestEnsureGitCheckoutReportsACheckoutItCannotCommitIn(t *testing.T) {
	readmeIsDir := t.TempDir()
	if _, err := git.PlainInit(readmeIsDir, false); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(readmeIsDir, worktreeSeedFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := ensureGitCheckout(
		readmeIsDir,
	); err == nil ||
		!strings.Contains(err.Error(), "write the checkout's first file") {
		t.Errorf("a first file that cannot be written: %v", err)
	}

	bare := t.TempDir()
	if _, err := git.PlainInit(bare, true); err != nil {
		t.Fatal(err)
	}
	if err := ensureGitCheckout(
		bare,
	); err == nil ||
		!strings.Contains(err.Error(), "open the checkout's working tree") {
		t.Errorf("a bare repository: %v", err)
	}
}
