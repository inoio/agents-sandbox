package journeys

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"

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

	err = ensureGitCheckout(filepath.Join(dir, worktreeSeedFile))
	if !errors.Is(err, syscall.ENOTDIR) || !strings.Contains(err.Error(), "open the project as a git checkout") {
		t.Errorf("a file as the project: %v, want the wrapped ENOTDIR", err)
	}
}

func TestCommitInitialCheckoutPreservesCommitError(t *testing.T) {
	cause := errors.New("commit failed")
	err := commitInitialCheckout(
		func(string, *git.CommitOptions) (plumbing.Hash, error) { return plumbing.Hash{}, cause },
		&git.CommitOptions{},
	)
	if !errors.Is(err, cause) || !strings.Contains(err.Error(), "commit the checkout's first file") {
		t.Errorf("commit error = %v, want the wrapped cause", err)
	}
}

func TestEnsureGitCheckoutRejectsSeedSymlinkWithoutChangingItsTarget(t *testing.T) {
	project := t.TempDir()
	if _, err := git.PlainInit(project, false); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(t.TempDir(), "outside-sentinel")
	const sentinelContents = "leave this outside file unchanged"
	if err := os.WriteFile(sentinel, []byte(sentinelContents), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sentinel, filepath.Join(project, worktreeSeedFile)); err != nil {
		t.Fatal(err)
	}

	err := ensureGitCheckout(project)
	if err == nil || !strings.Contains(err.Error(), "write the checkout's first file") || errors.Unwrap(err) == nil {
		t.Fatalf("seed symlink error = %v, want wrapped write context", err)
	}
	got, err := os.ReadFile(sentinel)
	if err != nil || string(got) != sentinelContents {
		t.Errorf("outside sentinel = %q (%v), want its original contents", got, err)
	}
}

func TestEnsureGitCheckoutPreservesAndCommitsExistingRegularSeedFile(t *testing.T) {
	project := t.TempDir()
	if _, err := git.PlainInit(project, false); err != nil {
		t.Fatal(err)
	}
	const contents = "preserve this existing README"
	if err := os.WriteFile(filepath.Join(project, worktreeSeedFile), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := ensureGitCheckout(project); err != nil {
		t.Fatalf("create the initial commit: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(project, worktreeSeedFile))
	if err != nil || string(got) != contents {
		t.Fatalf("README = %q (%v), want the existing contents", got, err)
	}
	repository, err := git.PlainOpen(project)
	if err != nil {
		t.Fatal(err)
	}
	head, err := repository.Head()
	if err != nil {
		t.Fatal(err)
	}
	commit, err := repository.CommitObject(head.Hash())
	if err != nil {
		t.Fatal(err)
	}
	tree, err := commit.Tree()
	if err != nil {
		t.Fatal(err)
	}
	committedFile, err := tree.File(worktreeSeedFile)
	if err != nil {
		t.Fatal(err)
	}
	committedContents, err := committedFile.Contents()
	if err != nil || committedContents != contents {
		t.Errorf("committed README = %q (%v), want the existing contents", committedContents, err)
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
	return worktreeLauncherScript(t, "printf '%s\\n' "+shellQuote(line)+"; sleep 30")
}

func worktreeLauncherScript(t *testing.T, script string) *driver.Session {
	t.Helper()
	ses := driver.MustStartUnderPTY(t, "", nil, "/bin/sh", "-c", script)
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
	if err == nil || !strings.Contains(err.Error(), "did not report it created the worktree") ||
		errors.Unwrap(err) == nil {
		t.Errorf("a launcher that exited without a report: %v", err)
	}
}

func TestWaitForWorktreeLineWaitsForTheRestOfAPartialLine(t *testing.T) {
	const partial = `created worktree "wt": `
	var outputReads int
	dir, err := waitForWorktreeLineWithOutput(func() []byte {
		outputReads++
		if outputReads == 1 {
			return []byte(partial)
		}
		return []byte(partial + "/guest/wt\n")
	}, "created", "wt", time.Second, time.Millisecond)
	if err != nil || dir != "/guest/wt" {
		t.Fatalf("directory = %q (%v), want /guest/wt", dir, err)
	}
	if outputReads < 2 {
		t.Errorf("read output %d times, want a later read after the partial line", outputReads)
	}
}

func TestWaitForWorktreeLineKeepsDirectoryFoundAtTimeout(t *testing.T) {
	const partial = `created worktree "wt": `
	var outputReads int
	dir, err := waitForWorktreeLineWithOutput(func() []byte {
		outputReads++
		if outputReads == 1 {
			return []byte(partial)
		}
		return []byte(partial + "/guest/wt\n")
	}, "created", "wt", 0, time.Millisecond)
	if err != nil || dir != "/guest/wt" {
		t.Fatalf("directory completed at timeout = %q (%v), want /guest/wt", dir, err)
	}
	if outputReads != 2 {
		t.Errorf("read output %d times, want one check and one timeout check", outputReads)
	}
}

func TestStepWaitWorktreeReturnsAnIncompleteLineError(t *testing.T) {
	const name = "journey-wt-test"
	partial := `created worktree "` + name + `": `
	ses := worktreeLauncherScript(t, "printf '%s' "+shellQuote(partial)+"; sleep 30")
	c := &Context{TB: t, Session: ses, WorktreeName: name}
	if err := ses.WaitForMarker(`created worktree "`+name+`"`, scaled(time.Second)); err != nil {
		t.Fatalf("wait for the partial report marker: %v", err)
	}

	err := stepWaitWorktree(worktreeCreated, 0).Run(c)
	if err == nil || !strings.Contains(err.Error(), "no created worktree") {
		t.Errorf("an incomplete report line: %v", err)
	}
	if c.WorktreeDir != "" {
		t.Errorf("incomplete report stored directory %q", c.WorktreeDir)
	}
}

func TestRemainingWorktreeWaitBudgetClampsExpiredDeadlines(t *testing.T) {
	deadline := time.Unix(1, 0)
	for _, test := range []struct {
		name string
		now  time.Time
		want time.Duration
	}{
		{name: "future", now: deadline.Add(-time.Second), want: time.Second},
		{name: "at deadline", now: deadline, want: 0},
		{name: "expired", now: deadline.Add(time.Second), want: 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := remainingWorktreeWaitBudget(deadline, test.now); got != test.want {
				t.Errorf("remaining budget = %s, want %s", got, test.want)
			}
		})
	}
}

func TestHostRegistersWorktreeFindsTheGuestWorktree(t *testing.T) {
	project := t.TempDir()
	gitDir := filepath.Join(project, ".git")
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

	if registered, err := hostRegistersWorktree(project, "/guest/wt"); err != nil || registered {
		t.Errorf("no .git directory: registered %v (%v), want false", registered, err)
	}
	if err := os.MkdirAll(gitDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if registered, err := hostRegistersWorktree(project, "/guest/wt"); err != nil || registered {
		t.Errorf("no worktrees directory: registered %v (%v), want false", registered, err)
	}
	register("other", "/guest/other/.git")
	if err := os.MkdirAll(filepath.Join(gitDir, "worktrees", "no-gitdir"), 0o700); err != nil {
		t.Fatal(err)
	}
	if registered, err := hostRegistersWorktree(project, "/guest/wt"); err != nil || registered {
		t.Errorf("only another worktree: registered %v (%v), want false", registered, err)
	}

	register("wt", "/guest/wt/.git")

	if registered, err := hostRegistersWorktree(project, "/guest/wt"); err != nil || !registered {
		t.Errorf("the worktree registered: registered %v (%v), want true", registered, err)
	}
	registered, err := hostRegistersWorktree(project, "")
	if registered || err == nil || !strings.Contains(err.Error(), "no worktree directory") {
		t.Errorf("no worktree directory: %v", err)
	}
}

func TestHostRegistersWorktreeReportsAnUnreadableRegistration(t *testing.T) {
	projectFile := filepath.Join(t.TempDir(), "project")
	if err := os.WriteFile(projectFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	registered, err := hostRegistersWorktree(projectFile, "/guest/wt")
	if registered || err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Errorf("a regular file as project root: registered %v (%v), want a not-directory error", registered, err)
	}

	// OpenRoot(file) reports a generic not-a-directory error. Opening a child
	// beneath the regular file exercises its wrapped ENOTDIR path.
	registered, err = hostRegistersWorktree(filepath.Join(projectFile, "child"), "/guest/wt")
	if registered || !errors.Is(err, syscall.ENOTDIR) ||
		!strings.Contains(err.Error(), "open the host project for worktree registrations") {
		t.Errorf("a project path below a regular file: registered %v (%v), want the wrapped ENOTDIR", registered, err)
	}

	projectNotADir := t.TempDir()
	gitDir := filepath.Join(projectNotADir, ".git")
	if err := os.MkdirAll(gitDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "worktrees"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	registered, err = hostRegistersWorktree(projectNotADir, "/guest/wt")
	if registered || err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Errorf("a worktrees file: registered %v (%v), want a non-directory error", registered, err)
	}
	projectGitIsFile := t.TempDir()
	if err := os.WriteFile(filepath.Join(projectGitIsFile, ".git"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	registered, err = hostRegistersWorktree(projectGitIsFile, "/guest/wt")
	if registered || err == nil || !strings.Contains(err.Error(), ".git path is not a directory") {
		t.Errorf("a regular file as .git: registered %v (%v), want a .git directory error", registered, err)
	}
	root, err := os.OpenRoot(projectGitIsFile)
	if err != nil {
		t.Fatal(err)
	}
	directory, present, err := openWorktreeRegistrationsDirectory(root, defaultWorktreeRegistrationOperations())
	_ = root.Close()
	if directory != nil || present || err == nil || !strings.Contains(err.Error(), ".git path is not a directory") {
		t.Errorf("a regular file as .git helper result: directory %v, present %v, error %v", directory, present, err)
	}
	gitdirIsDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(gitdirIsDir, ".git", "worktrees", "wt", "gitdir"), 0o700); err != nil {
		t.Fatal(err)
	}
	registered, err = hostRegistersWorktree(gitdirIsDir, "/guest/wt")
	if registered || err == nil ||
		!strings.Contains(err.Error(), "read the host worktree registration") {
		t.Errorf("an unreadable gitdir: %v", err)
	}
	project := t.TempDir()
	if err := os.MkdirAll(filepath.Join(project, ".git", "worktrees", "wt", "gitdir"), 0o700); err != nil {
		t.Fatal(err)
	}
	err = StepAssertWorktreeUnregisteredOnHost().Run(&Context{TB: t, Project: project, WorktreeDir: "/guest/wt"})
	if err == nil {
		t.Error("the cleanup check passed on an unreadable registration")
	}
}

func TestHostRegistersWorktreeReturnsLstatErrors(t *testing.T) {
	for _, target := range []string{".git", filepath.Join(".git", "worktrees")} {
		t.Run(target, func(t *testing.T) {
			project := t.TempDir()
			registration := filepath.Join(project, ".git", "worktrees", "wt")
			if err := os.MkdirAll(registration, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(
				filepath.Join(registration, "gitdir"),
				[]byte("/guest/wt/.git\n"),
				0o600,
			); err != nil {
				t.Fatal(err)
			}
			cause := errors.New("lstat failed")
			operations := defaultWorktreeRegistrationOperations()
			originalLstat := operations.lstat
			operations.lstat = func(root *os.Root, name string) (os.FileInfo, error) {
				info, err := originalLstat(root, name)
				if name == target && err == nil {
					return info, cause
				}
				return info, err
			}

			root, err := os.OpenRoot(project)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = root.Close() })
			directory, present, err := openWorktreeRegistrationsDirectory(root, operations)
			if directory != nil || present || !errors.Is(err, cause) {
				t.Errorf(
					"Lstat of %s: directory %v, present %v, error %v; want absent with the cause",
					target,
					directory,
					present,
					err,
				)
			}
		})
	}
}

func TestOpenWorktreeRegistrationsDirectoryHandlesOpenAndStatErrors(t *testing.T) {
	newRoot := func(t *testing.T) *os.Root {
		t.Helper()
		project := t.TempDir()
		if err := os.MkdirAll(filepath.Join(project, ".git", "worktrees"), 0o700); err != nil {
			t.Fatal(err)
		}
		root, err := os.OpenRoot(project)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = root.Close() })
		return root
	}

	t.Run("open not-exist is absent", func(t *testing.T) {
		root := newRoot(t)
		operations := defaultWorktreeRegistrationOperations()
		operations.openFile = func(*os.Root, string, int, os.FileMode) (*os.File, error) {
			return nil, os.ErrNotExist
		}
		directory, present, err := openWorktreeRegistrationsDirectory(root, operations)
		if directory != nil || present || err != nil {
			t.Errorf("directory %v, present %v, error %v; want nil, false, nil", directory, present, err)
		}
	})

	t.Run("gitdir file is rejected with a false presence result", func(t *testing.T) {
		project := t.TempDir()
		if err := os.WriteFile(filepath.Join(project, ".git"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		root, err := os.OpenRoot(project)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = root.Close() })
		directory, present, err := openWorktreeRegistrationsDirectory(root, defaultWorktreeRegistrationOperations())
		if directory != nil || present || err == nil || !strings.Contains(err.Error(), ".git path is not a directory") {
			t.Errorf(
				"directory %v, present %v, error %v; want false presence and a .git type error",
				directory,
				present,
				err,
			)
		}
	})

	t.Run("open error is returned", func(t *testing.T) {
		root := newRoot(t)
		cause := errors.New("open failed")
		operations := defaultWorktreeRegistrationOperations()
		operations.openFile = func(*os.Root, string, int, os.FileMode) (*os.File, error) {
			return nil, cause
		}
		directory, present, err := openWorktreeRegistrationsDirectory(root, operations)
		if directory != nil || present || !errors.Is(err, cause) {
			t.Errorf("directory %v, present %v, error %v; want nil, false, wrapped cause", directory, present, err)
		}
	})

	t.Run("stat error is returned", func(t *testing.T) {
		root := newRoot(t)
		cause := errors.New("stat failed")
		operations := defaultWorktreeRegistrationOperations()
		operations.stat = func(file *os.File) (os.FileInfo, error) {
			info, err := file.Stat()
			if err != nil {
				return nil, err
			}
			return info, cause
		}
		directory, present, err := openWorktreeRegistrationsDirectory(root, operations)
		if directory != nil || present || !errors.Is(err, cause) {
			t.Errorf("directory %v, present %v, error %v; want nil, false, wrapped cause", directory, present, err)
		}
	})

	t.Run("replacement directory is rejected", func(t *testing.T) {
		root := newRoot(t)
		if err := root.Mkdir(".git/other", 0o700); err != nil {
			t.Fatal(err)
		}
		operations := defaultWorktreeRegistrationOperations()
		openFile := operations.openFile
		operations.openFile = func(root *os.Root, name string, flags int, perm os.FileMode) (*os.File, error) {
			if name == filepath.Join(".git", "worktrees") {
				name = filepath.Join(".git", "other")
			}
			return openFile(root, name, flags, perm)
		}
		directory, present, err := openWorktreeRegistrationsDirectory(root, operations)
		if directory != nil || present || err == nil ||
			!strings.Contains(err.Error(), "changed while opening") {
			t.Errorf("directory %v, present %v, error %v; want a changed-directory refusal", directory, present, err)
		}
	})
}

func TestReadRegularWorktreeMetadataHandlesOpenAndStatErrors(t *testing.T) {
	project := t.TempDir()
	metadataPath := filepath.Join(".git", "worktrees", "wt", "gitdir")
	if err := os.MkdirAll(filepath.Dir(filepath.Join(project, metadataPath)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, metadataPath), []byte("/guest/wt/.git\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "replacement"), []byte("/guest/wt/.git\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(project)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })

	t.Run("lstat error is propagated", func(t *testing.T) {
		cause := errors.New("metadata lstat failed")
		operations := defaultWorktreeRegistrationOperations()
		lstat := operations.lstat
		operations.lstat = func(root *os.Root, name string) (os.FileInfo, error) {
			info, err := lstat(root, name)
			if name == metadataPath && err == nil {
				return info, cause
			}
			return info, err
		}
		data, err := readRegularWorktreeMetadata(root, metadataPath, operations)
		if data != nil || !errors.Is(err, cause) {
			t.Errorf("metadata = %q, error = %v; want the lstat cause", data, err)
		}
	})

	t.Run("open error is propagated", func(t *testing.T) {
		cause := errors.New("metadata open failed")
		operations := defaultWorktreeRegistrationOperations()
		openFile := operations.openFile
		operations.openFile = func(root *os.Root, name string, flags int, perm os.FileMode) (*os.File, error) {
			if name == metadataPath {
				return nil, cause
			}
			return openFile(root, name, flags, perm)
		}
		data, err := readRegularWorktreeMetadata(root, metadataPath, operations)
		if data != nil || !errors.Is(err, cause) {
			t.Errorf("metadata = %q, error = %v; want the open cause", data, err)
		}
	})

	t.Run("stat error is propagated", func(t *testing.T) {
		cause := errors.New("metadata stat failed")
		operations := defaultWorktreeRegistrationOperations()
		operations.stat = func(file *os.File) (os.FileInfo, error) {
			info, err := file.Stat()
			if err != nil {
				return nil, err
			}
			return info, cause
		}
		data, err := readRegularWorktreeMetadata(root, metadataPath, operations)
		if data != nil || !errors.Is(err, cause) {
			t.Errorf("metadata = %q, error = %v; want the stat cause", data, err)
		}
	})

	t.Run("opened descriptor must match the lstat inode", func(t *testing.T) {
		operations := defaultWorktreeRegistrationOperations()
		openFile := operations.openFile
		operations.openFile = func(root *os.Root, name string, flags int, perm os.FileMode) (*os.File, error) {
			if name == metadataPath {
				name = "replacement"
			}
			return openFile(root, name, flags, perm)
		}
		data, err := readRegularWorktreeMetadata(root, metadataPath, operations)
		if data != nil || err == nil || !strings.Contains(err.Error(), "metadata changed while opening") {
			t.Errorf("metadata = %q, error = %v; want an inode replacement refusal", data, err)
		}
	})
}

func TestHostRegistersWorktreeReportsARegistrationDirectoryReadError(t *testing.T) {
	project := t.TempDir()
	if err := os.MkdirAll(filepath.Join(project, ".git", "worktrees"), 0o700); err != nil {
		t.Fatal(err)
	}
	missingReadOperations := defaultWorktreeRegistrationOperations()
	missingReadOperations.readDir = func(*os.File, int) ([]os.DirEntry, error) {
		return nil, os.ErrNotExist
	}
	if registered, err := hostRegistersWorktreeWithOperations(
		project,
		"/guest/wt",
		missingReadOperations,
	); registered || err != nil {
		t.Errorf("missing registration listing: registered %v (%v), want false, nil", registered, err)
	}

	cause := errors.New("directory read failed")
	operations := defaultWorktreeRegistrationOperations()
	operations.readDir = func(*os.File, int) ([]os.DirEntry, error) { return nil, cause }
	registered, err := hostRegistersWorktreeWithOperations(project, "/guest/wt", operations)
	if registered || !errors.Is(err, cause) {
		t.Errorf("a registration directory read error: registered %v (%v), want the wrapped cause", registered, err)
	}
}

type fixedWorktreeDirEntry struct {
	name  string
	isDir bool
}

func (entry fixedWorktreeDirEntry) Name() string { return entry.name }

func (entry fixedWorktreeDirEntry) IsDir() bool { return entry.isDir }

func (entry fixedWorktreeDirEntry) Type() os.FileMode {
	if entry.isDir {
		return os.ModeDir
	}
	return 0
}

func (entry fixedWorktreeDirEntry) Info() (os.FileInfo, error) {
	return nil, errors.New("directory entry info is not used")
}

func TestHostRegistersWorktreeContinuesAfterRegistrationWithoutGitdir(t *testing.T) {
	project := t.TempDir()
	worktreesDir := filepath.Join(project, ".git", "worktrees")
	missingGitdir := filepath.Join(worktreesDir, "a-missing")
	matchingRegistration := filepath.Join(worktreesDir, "b-matching")
	if err := os.MkdirAll(missingGitdir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(matchingRegistration, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(matchingRegistration, "gitdir"),
		[]byte("/guest/wt/.git\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	operations := defaultWorktreeRegistrationOperations()
	operations.readDir = func(*os.File, int) ([]os.DirEntry, error) {
		return []os.DirEntry{
			fixedWorktreeDirEntry{name: "a-missing", isDir: true},
			fixedWorktreeDirEntry{name: "b-matching", isDir: true},
		}, nil
	}
	registered, err := hostRegistersWorktreeWithOperations(project, "/guest/wt", operations)
	if err != nil || !registered {
		t.Errorf("a missing metadata entry before the match: registered %v (%v), want true", registered, err)
	}
}

func TestHostRegistersWorktreeRejectsSymlinkedRegistrationDirectory(t *testing.T) {
	project := t.TempDir()
	worktreesDir := filepath.Join(project, ".git", "worktrees")
	if err := os.MkdirAll(worktreesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	registrationTarget := filepath.Join(project, "actual-registration")
	if err := os.MkdirAll(registrationTarget, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(registrationTarget, "gitdir"), []byte("/guest/wt/.git\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(registrationTarget, filepath.Join(worktreesDir, "linked")); err != nil {
		t.Fatal(err)
	}

	registered, err := hostRegistersWorktree(project, "/guest/wt")
	if registered || err == nil || !strings.Contains(err.Error(), "is not a directory") {
		t.Errorf("symlinked registration directory: registered %v (%v), want a closed failure", registered, err)
	}
}

func TestHostRegistersWorktreeReadsFromOpenedDirectory(t *testing.T) {
	project := t.TempDir()
	registration := filepath.Join(project, ".git", "worktrees", "wt")
	if err := os.MkdirAll(registration, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(registration, "gitdir"), []byte("/guest/wt/.git\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, requiredFlag := range []struct {
		name string
		flag int
	}{
		{name: "directory", flag: syscall.O_DIRECTORY},
		{name: "nonblocking", flag: syscall.O_NONBLOCK},
		{name: "no-follow", flag: syscall.O_NOFOLLOW},
	} {
		if worktreeDirectoryOpenFlags&requiredFlag.flag == 0 {
			t.Errorf("worktree directory open flags omit %s", requiredFlag.name)
		}
	}
	for _, requiredFlag := range []struct {
		name string
		flag int
	}{
		{name: "nonblocking metadata", flag: syscall.O_NONBLOCK},
		{name: "no-follow metadata", flag: syscall.O_NOFOLLOW},
	} {
		if worktreeMetadataOpenFlags&requiredFlag.flag == 0 {
			t.Errorf("worktree metadata open flags omit %s", requiredFlag.name)
		}
	}
	if worktreeMetadataOpenFlags&syscall.O_ACCMODE != os.O_RDONLY {
		t.Errorf("worktree metadata open flags are not read-only: %#x", worktreeMetadataOpenFlags)
	}

	readOpenedDirectory := false
	operations := defaultWorktreeRegistrationOperations()
	operations.readDir = func(directory *os.File, limit int) ([]os.DirEntry, error) {
		info, err := directory.Stat()
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, errors.New("opened worktree registrations are not a directory")
		}
		readOpenedDirectory = true
		return directory.ReadDir(limit)
	}
	registered, err := hostRegistersWorktreeWithOperations(project, "/guest/wt", operations)
	if err != nil || !registered || !readOpenedDirectory {
		t.Errorf(
			"registered %v (%v), read opened directory %v; want a registered worktree",
			registered,
			err,
			readOpenedDirectory,
		)
	}
}

type worktreeMetadataErrorReader struct{ err error }

func (reader worktreeMetadataErrorReader) Read([]byte) (int, error) { return 0, reader.err }

func TestReadBoundedWorktreeMetadataReturnsReadErrors(t *testing.T) {
	cause := errors.New("metadata read failed")
	data, err := readBoundedWorktreeMetadata(worktreeMetadataErrorReader{err: cause})
	if data != nil || !errors.Is(err, cause) {
		t.Errorf("metadata = %q, error = %v; want the read cause", data, err)
	}
}

func TestReadWorktreeDirectoryEntriesCapsRegistrationCount(t *testing.T) {
	if worktreeRegistrationMaxEntries != 1024 {
		t.Fatalf("registration limit = %d, want 1024", worktreeRegistrationMaxEntries)
	}
	directoryPath := t.TempDir()
	readEntries := func() ([]os.DirEntry, error) {
		directory, err := os.Open(directoryPath)
		if err != nil {
			return nil, err
		}
		defer func() { _ = directory.Close() }()
		return readWorktreeDirectoryEntriesWith(directory, (*os.File).ReadDir)
	}

	entries, err := readEntries()
	if err != nil || len(entries) != 0 {
		t.Fatalf("empty directory entries = %d (%v), want 0", len(entries), err)
	}
	for index := range worktreeRegistrationMaxEntries {
		name := filepath.Join(directoryPath, "registration-"+strconv.Itoa(index))
		if err := os.Mkdir(name, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	entries, err = readEntries()
	if err != nil || len(entries) != worktreeRegistrationMaxEntries {
		t.Fatalf("at-limit entries = %d (%v), want %d", len(entries), err, worktreeRegistrationMaxEntries)
	}

	tooMany := filepath.Join(directoryPath, "registration-"+strconv.Itoa(worktreeRegistrationMaxEntries))
	if err := os.Mkdir(tooMany, 0o700); err != nil {
		t.Fatal(err)
	}
	entries, err = readEntries()
	if len(entries) != 0 || err == nil || !strings.Contains(err.Error(), "exceeds the 1024-entry limit") {
		t.Errorf("over-limit entries = %d (%v), want a 1024-entry limit error", len(entries), err)
	}
}

func TestHostRegistersWorktreeRejectsOversizeMetadata(t *testing.T) {
	if worktreeMetadataMaxBytes != 16*1024 {
		t.Fatalf("metadata limit = %d bytes, want 16 KiB", worktreeMetadataMaxBytes)
	}
	project := t.TempDir()
	registration := filepath.Join(project, ".git", "worktrees", "wt")
	if err := os.MkdirAll(registration, 0o700); err != nil {
		t.Fatal(err)
	}
	validMetadata := []byte("/guest/wt/.git\n")
	validMetadata = append(validMetadata, []byte(strings.Repeat(" ", worktreeMetadataMaxBytes-len(validMetadata)))...)
	if len(validMetadata) != worktreeMetadataMaxBytes {
		t.Fatalf("boundary metadata size = %d, want %d", len(validMetadata), worktreeMetadataMaxBytes)
	}
	if err := os.WriteFile(filepath.Join(registration, "gitdir"), validMetadata, 0o600); err != nil {
		t.Fatal(err)
	}
	if registered, err := hostRegistersWorktree(project, "/guest/wt"); err != nil || !registered {
		t.Fatalf("metadata exactly at limit: registered %v (%v), want true", registered, err)
	}
	if err := os.WriteFile(
		filepath.Join(registration, "gitdir"),
		[]byte(strings.Repeat("x", worktreeMetadataMaxBytes+1)),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	registered, err := hostRegistersWorktree(project, "/guest/wt")
	if registered || err == nil || !strings.Contains(err.Error(), "metadata exceeds the 16384-byte limit") {
		t.Errorf("oversize metadata: registered %v (%v), want a 16 KiB limit error", registered, err)
	}
}

func TestHostRegistersWorktreeRejectsSymlinkToRegularMetadataInsideProject(t *testing.T) {
	project := t.TempDir()
	registration := filepath.Join(project, ".git", "worktrees", "wt")
	if err := os.MkdirAll(registration, 0o700); err != nil {
		t.Fatal(err)
	}
	insideGitdir := filepath.Join(project, "other-gitdir")
	if err := os.WriteFile(insideGitdir, []byte("/guest/wt/.git\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(insideGitdir, filepath.Join(registration, "gitdir")); err != nil {
		t.Fatal(err)
	}

	registered, err := hostRegistersWorktree(project, "/guest/wt")
	if registered || err == nil || !strings.Contains(err.Error(), "metadata is not a regular file") {
		t.Errorf("in-project metadata symlink: registered %v (%v), want a non-regular file error", registered, err)
	}
}

func TestHostRegistersWorktreeRejectsAMetadataSymlinkOutsideTheProject(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "project")
	registration := filepath.Join(project, ".git", "worktrees", "wt")
	if err := os.MkdirAll(registration, 0o700); err != nil {
		t.Fatal(err)
	}

	outsideGitdir := filepath.Join(root, "outside", "gitdir")
	if err := os.MkdirAll(filepath.Dir(outsideGitdir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outsideGitdir, []byte("/guest/wt/.git\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideGitdir, filepath.Join(registration, "gitdir")); err != nil {
		t.Fatal(err)
	}

	registered, err := hostRegistersWorktree(project, "/guest/wt")
	if registered || err == nil || errors.Unwrap(err) == nil {
		t.Errorf("an external metadata symlink: registered %v (%v), want a closed failure", registered, err)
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
	if err == nil || !strings.Contains(err.Error(), "check the host project") || !errors.Is(err, syscall.ENOTDIR) {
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

type recordingWorktreeOutput struct {
	calls         []string
	output        []byte
	flushedOutput []byte
	grace         time.Duration
}

func (s *recordingWorktreeOutput) DrainOutput(grace time.Duration) {
	s.calls = append(s.calls, "drain")
	s.grace = grace
	s.output = s.flushedOutput
}

func (s *recordingWorktreeOutput) Output() []byte {
	s.calls = append(s.calls, "output")
	return append([]byte(nil), s.output...)
}

func TestDrainAndReadWorktreeOutputFlushesBeforeReading(t *testing.T) {
	ses := &recordingWorktreeOutput{
		output:        []byte("partial"),
		flushedOutput: []byte("complete"),
	}
	got := drainAndReadOutput(ses, 3*time.Second)
	if string(got) != "complete" {
		t.Errorf("output = %q, want complete", got)
	}
	if strings.Join(ses.calls, ",") != "drain,output" {
		t.Errorf("calls = %v, want drain before output", ses.calls)
	}
	if ses.grace != 3*time.Second {
		t.Errorf("drain grace = %s, want 3s", ses.grace)
	}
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
	err := ensureGitCheckout(readmeIsDir)
	if err == nil || errors.Unwrap(err) == nil ||
		!strings.Contains(err.Error(), "write the checkout's first file") ||
		!strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("a directory at the seed path: %v, want wrapped non-regular-file error", err)
	}

	bare := t.TempDir()
	if _, err := git.PlainInit(bare, true); err != nil {
		t.Fatal(err)
	}
	err = ensureGitCheckout(bare)
	if !errors.Is(err, git.ErrIsBareRepository) || !strings.Contains(err.Error(), "open the checkout's working tree") {
		t.Errorf("a bare repository: %v", err)
	}
}
