package journeys

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

type journeyCleanupRecorder struct {
	driver.TB

	cleanups []func()
	logs     []string
}

func (recorder *journeyCleanupRecorder) Cleanup(cleanup func()) {
	recorder.cleanups = append(recorder.cleanups, cleanup)
}

func (recorder *journeyCleanupRecorder) Logf(format string, arguments ...any) {
	recorder.logs = append(recorder.logs, fmt.Sprintf(format, arguments...))
}

type journeyLogRecorder struct {
	driver.TB

	logs []string
}

func (recorder *journeyLogRecorder) Logf(format string, arguments ...any) {
	recorder.logs = append(recorder.logs, fmt.Sprintf(format, arguments...))
}

func TestWorktreeSessionJourneyCreatesWritesAndReuses(t *testing.T) {
	t.Parallel()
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

func TestWorktreeJourneyPrebuildRunsAfterGitCheckout(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	binary := filepath.Join(root, "launcher")
	script := "#!/bin/sh\n" +
		"[ \"$1\" = build ] || exit 91\n" +
		"[ -d .git ] || exit 92\n" +
		"printf built > image-built\n"
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	cleanupRecorder := &journeyCleanupRecorder{TB: t}
	c := &Context{TB: cleanupRecorder, Root: root, Binary: binary, Agent: opencode2AgentName}
	requiredSteps := map[string]bool{
		StepSelectOwnProject("worktree").Name: true,
		StepProjectIsGitCheckout().Name:       true,
		StepPrebuildOwnProjectImage().Name:    true,
	}
	for _, step := range worktreeSessionJourney.Steps {
		if !requiredSteps[step.Name] {
			continue
		}
		if err := step.Run(c); err != nil {
			t.Fatalf("step %q: %v", step.Name, err)
		}
		delete(requiredSteps, step.Name)
	}
	if len(requiredSteps) != 0 {
		t.Fatalf("worktree journey omitted project preparation steps: %v", requiredSteps)
	}
	expectedProject := driver.ProjectDir(root, c.Agent+"-worktree")
	if c.Project != expectedProject {
		t.Fatalf("selected project = %q, want %q", c.Project, expectedProject)
	}
	if _, err := os.Stat(filepath.Join(expectedProject, "image-built")); err != nil {
		t.Errorf("the selected project's runner image was not prebuilt: %v", err)
	}
	if len(cleanupRecorder.cleanups) != 1 {
		t.Errorf("fresh-root prebuild cleanup registrations = %d, want 1", len(cleanupRecorder.cleanups))
	}
}

func TestStepPrebuildOwnProjectImageReturnsBuildFailure(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	binary := filepath.Join(root, "launcher")
	script := "#!/bin/sh\n" +
		"[ \"$1\" = build ] || exit 91\n" +
		"printf 'image build failed\\n' >&2\n" +
		"exit 7\n"
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	cleanupRecorder := &journeyCleanupRecorder{TB: t}
	c := &Context{
		TB: cleanupRecorder, Root: root, Binary: binary,
		Project: driver.ProjectDir(root, "opencode2-selected"), Agent: opencode2AgentName,
	}
	if err := os.MkdirAll(c.Project, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := ensureGitCheckout(c.Project); err != nil {
		t.Fatal(err)
	}

	err := StepPrebuildOwnProjectImage().Run(c)
	if err == nil || !strings.Contains(err.Error(), "build opencode2 image") ||
		!strings.Contains(err.Error(), "exit status 7") || !strings.Contains(err.Error(), "image build failed") {
		t.Errorf("prebuild error = %v, want the wrapped launcher failure", err)
	}
	if len(cleanupRecorder.cleanups) != 1 {
		t.Errorf("fresh-root prebuild cleanup registrations = %d, want 1", len(cleanupRecorder.cleanups))
	}
}

func TestPrebuildOwnProjectImageCleanupUsesCapturedTagAfterGitDirectoryChanges(t *testing.T) {
	root := t.TempDir()
	project := driver.ProjectDir(root, "opencode2-worktree")
	if err := os.MkdirAll(project, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := ensureGitCheckout(project); err != nil {
		t.Fatal(err)
	}
	capturedTag, err := driver.RunnerImageTagForProject(project, opencode2AgentName)
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(root, "launcher")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\n[ \"$1\" = build ] || exit 91\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	cleanupRecorder := &journeyCleanupRecorder{TB: t}
	context := &Context{
		TB: cleanupRecorder, Root: root, Binary: binary, Project: project, Agent: opencode2AgentName,
	}
	dockerLog := filepath.Join(root, "docker.log")
	dockerScript := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> " + shellQuote(dockerLog) + "\n"
	if err := os.WriteFile(filepath.Join(root, "docker"), []byte(dockerScript), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root)
	if err := StepPrebuildOwnProjectImage().Run(context); err != nil {
		t.Fatal(err)
	}
	if len(cleanupRecorder.cleanups) != 1 {
		t.Fatalf("fresh-root prebuild cleanup registrations = %d, want 1", len(cleanupRecorder.cleanups))
	}
	if err := os.RemoveAll(filepath.Join(project, ".git")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(project, ".git-alt"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, ".git"), []byte("gitdir: .git-alt\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	changedTag, err := driver.RunnerImageTagForProject(project, opencode2AgentName)
	if err != nil {
		t.Fatal(err)
	}
	if changedTag == capturedTag {
		t.Fatalf("fixture retained tag %q after Git identity changed", capturedTag)
	}

	cleanupRecorder.cleanups[0]()
	arguments, err := os.ReadFile(dockerLog)
	if err != nil {
		t.Fatal(err)
	}
	if want := "rmi\n--no-prune\n" + capturedTag + "\n"; string(arguments) != want {
		t.Errorf("docker arguments = %q, want %q", arguments, want)
	}
}

func TestPrebuildOwnProjectImageKeepsReusedRootImage(t *testing.T) {
	t.Parallel()
	cleanupRecorder := &journeyCleanupRecorder{TB: t}
	root := t.TempDir()
	project := driver.ProjectDir(root, "opencode2-worktree")
	if err := os.MkdirAll(project, 0o750); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(root, "launcher")
	if err := os.WriteFile(
		binary,
		[]byte("#!/bin/sh\n[ \"$1\" = build ] || exit 91\nprintf built > image-built\n"),
		0o700,
	); err != nil {
		t.Fatal(err)
	}
	c := &Context{
		TB:         cleanupRecorder,
		Root:       root,
		RootReused: true,
		Binary:     binary,
		Project:    project,
		Agent:      opencode2AgentName,
	}
	if err := StepPrebuildOwnProjectImage().Run(c); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(project, "image-built")); err != nil {
		t.Errorf("the reused-root project's runner image was not prebuilt: %v", err)
	}
	if len(cleanupRecorder.cleanups) != 0 {
		t.Errorf("reused-root cleanup registrations = %d, want none", len(cleanupRecorder.cleanups))
	}
}

func TestStepSelectOwnProjectReturnsMkdirError(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "root")
	if err := os.WriteFile(root, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c := &Context{Root: root, Agent: opencode2AgentName}

	err := StepSelectOwnProject("selection-error").Run(c)
	if err == nil || errors.Unwrap(err) == nil || !strings.Contains(err.Error(), "create project dir") {
		t.Errorf("project selection error = %v, want a wrapped mkdir error", err)
	}
	if c.Project != "" {
		t.Errorf("selected project = %q after mkdir failed, want empty", c.Project)
	}
}

func TestEnsureGitCheckoutReturnsWorktreeOpenError(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if _, err := git.PlainInit(dir, false); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("checkout worktree open failed")

	err := ensureGitCheckoutWithWorktreeOpener(
		dir,
		(*os.Root).Lstat,
		func(*git.Repository) (*git.Worktree, error) { return nil, cause },
	)
	if !errors.Is(err, cause) {
		t.Errorf("checkout error = %v, want the worktree opener cause", err)
	}
}

func TestEnsureGitCheckoutCommitsOnceAndKeepsAnExistingCheckout(t *testing.T) {
	t.Parallel()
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
	if err == nil || errors.Unwrap(err) == nil || !strings.Contains(err.Error(), "open the project as a git checkout") {
		t.Errorf("a file as the project: %v, want wrapped open context", err)
	}
}

func TestEnsureGitCheckoutReturnsMalformedHeadErrorWithoutSeeding(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	repository, err := git.PlainInit(project, false)
	if err != nil {
		t.Fatal(err)
	}
	const malformedHead = "ref: not-a-reference\n"
	headPath := filepath.Join(project, ".git", "HEAD")
	if err := os.WriteFile(headPath, []byte(malformedHead), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, headErr := repository.Head(); headErr == nil || errors.Is(headErr, plumbing.ErrReferenceNotFound) {
		t.Fatalf("repository.Head() error = %v, want a malformed-reference error", headErr)
	}
	objectCountBefore := repositoryObjectCount(t, repository)

	err = ensureGitCheckout(project)
	if err == nil || errors.Unwrap(err) == nil || errors.Is(err, plumbing.ErrReferenceNotFound) ||
		!strings.Contains(err.Error(), "read the checkout's HEAD") {
		t.Fatalf("ensureGitCheckout error = %v, want a wrapped malformed-HEAD error", err)
	}
	if _, err := os.Lstat(filepath.Join(project, worktreeSeedFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("seed file after malformed HEAD: %v, want absent", err)
	}
	if got := repositoryObjectCount(t, repository); got != objectCountBefore {
		t.Errorf("repository object count = %d, want unchanged at %d", got, objectCountBefore)
	}
	if contents, err := os.ReadFile(headPath); err != nil || string(contents) != malformedHead {
		t.Errorf("HEAD after malformed-HEAD failure = %q (%v), want unchanged", contents, err)
	}
}

func TestEnsureGitCheckoutPropagatesRootLstatErrorsWithoutSideEffects(t *testing.T) {
	t.Parallel()
	for _, target := range []string{".git", "HEAD", "objects", "refs"} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			project := t.TempDir()
			if target != ".git" {
				if err := os.WriteFile(
					filepath.Join(project, "HEAD"),
					[]byte("ref: refs/heads/main\n"),
					0o600,
				); err != nil {
					t.Fatal(err)
				}
			}
			if target == "refs" || target == "objects" {
				if err := os.Mkdir(filepath.Join(project, "objects"), 0o700); err != nil {
					t.Fatal(err)
				}
			}

			cause := errors.New("root Lstat failed for " + target)
			lstat := func(root *os.Root, name string) (os.FileInfo, error) {
				if name == target {
					return nil, cause
				}
				return root.Lstat(name)
			}
			err := ensureGitCheckoutWithLstat(project, lstat)
			if !errors.Is(err, cause) || errors.Unwrap(err) == nil {
				t.Fatalf("Lstat error for %s = %v, want the wrapped cause", target, err)
			}
			for _, path := range []string{".git", worktreeSeedFile} {
				if _, statErr := os.Lstat(filepath.Join(project, path)); !errors.Is(statErr, os.ErrNotExist) {
					t.Errorf("%s after Lstat error for %s: %v, want absent", path, target, statErr)
				}
			}
		})
	}
}

func repositoryObjectCount(t *testing.T, repository *git.Repository) int {
	t.Helper()
	objects, err := repository.Objects()
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	if err := objects.ForEach(func(object.Object) error {
		count++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestCommitInitialCheckoutPreservesCommitError(t *testing.T) {
	t.Parallel()
	cause := errors.New("commit failed")
	err := commitInitialCheckout(
		func(string, *git.CommitOptions) (plumbing.Hash, error) { return plumbing.Hash{}, cause },
		&git.CommitOptions{},
	)
	if !errors.Is(err, cause) || !strings.Contains(err.Error(), "commit the checkout's first file") {
		t.Errorf("commit error = %v, want the wrapped cause", err)
	}
}

func TestStageInitialCheckoutPreservesAddError(t *testing.T) {
	t.Parallel()
	cause := errors.New("stage failed")
	err := stageInitialCheckout(func(name string) (plumbing.Hash, error) {
		if name != worktreeSeedFile {
			t.Errorf("staged %q, want %q", name, worktreeSeedFile)
		}
		return plumbing.Hash{}, cause
	})
	if !errors.Is(err, cause) || !strings.Contains(err.Error(), "stage the checkout's first file") {
		t.Errorf("stage error = %v, want the wrapped Add error", err)
	}
}

func TestEnsureGitCheckoutReturnsStagingErrorWhenIndexIsDirectory(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	if _, err := git.PlainInit(project, false); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(project, ".git", "index"), 0o700); err != nil {
		t.Fatal(err)
	}

	err := ensureGitCheckout(project)
	if err == nil || !strings.Contains(err.Error(), "stage the checkout's first file") || errors.Unwrap(err) == nil {
		t.Fatalf("ensureGitCheckout error = %v, want the wrapped staging failure", err)
	}
}

func TestEnsureGitCheckoutRejectsSeedSymlinkWithoutChangingItsTarget(t *testing.T) {
	t.Parallel()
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

func TestWriteCheckoutSeedFileReturnsOpenRootError(t *testing.T) {
	t.Parallel()
	projectFile := filepath.Join(t.TempDir(), "project")
	if err := os.WriteFile(projectFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeCheckoutSeedFile(projectFile); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Errorf("regular file as project root: %v, want a not-directory error", err)
	}
}

func TestWriteCheckoutSeedFileReturnsWriteError(t *testing.T) {
	t.Parallel()
	cause := errors.New("seed write failed")
	var closed bool
	err := writeCheckoutSeedFileWithOperations(
		t.TempDir(),
		func(*os.File) error { return cause },
		func(file *os.File) error {
			closed = true
			return file.Close()
		},
	)
	if !errors.Is(err, cause) || !closed {
		t.Errorf("write error = %v, close called %v; want the write cause and a closed file", err, closed)
	}
}

func TestWriteCheckoutSeedContentsReturnsWriteError(t *testing.T) {
	t.Parallel()
	file, err := os.CreateTemp(t.TempDir(), "closed-seed")
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	if err := writeCheckoutSeedContents(file); !errors.Is(err, os.ErrClosed) {
		t.Errorf("closed seed write error = %v, want os.ErrClosed", err)
	}
}

func TestWriteCheckoutSeedFileReturnsCloseError(t *testing.T) {
	t.Parallel()
	cause := errors.New("seed close failed")
	err := writeCheckoutSeedFileWithOperations(
		t.TempDir(),
		func(*os.File) error { return nil },
		func(file *os.File) error {
			_ = file.Close()
			return cause
		},
	)
	if !errors.Is(err, cause) {
		t.Errorf("close error = %v, want the close cause", err)
	}
}

func TestEnsureGitCheckoutPreservesAndCommitsExistingRegularSeedFile(t *testing.T) {
	t.Parallel()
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

type gitFileSnapshot struct {
	exists   bool
	contents string
}

func snapshotGitFile(t *testing.T, name string) gitFileSnapshot {
	t.Helper()
	contents, err := os.ReadFile(name)
	if errors.Is(err, os.ErrNotExist) {
		return gitFileSnapshot{}
	}
	if err != nil {
		t.Fatal(err)
	}
	return gitFileSnapshot{exists: true, contents: string(contents)}
}

func assertGitFileUnchanged(t *testing.T, name string, before gitFileSnapshot) {
	t.Helper()
	if after := snapshotGitFile(t, name); after != before {
		t.Errorf("%s changed from %+v to %+v", name, before, after)
	}
}

func newUncommittedRepository(t *testing.T) (string, gitFileSnapshot, gitFileSnapshot) {
	t.Helper()
	repositoryDir := t.TempDir()
	repository, err := git.PlainInit(repositoryDir, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repository.Head(); !errors.Is(err, plumbing.ErrReferenceNotFound) {
		t.Fatalf("HEAD before the attempted checkout = %v, want no commit", err)
	}
	gitDir := filepath.Join(repositoryDir, ".git")
	return repositoryDir,
		snapshotGitFile(t, filepath.Join(gitDir, "HEAD")),
		snapshotGitFile(t, filepath.Join(gitDir, "index"))
}

func assertUncommittedRepositoryUnchanged(
	t *testing.T,
	repositoryDir string,
	headBefore, indexBefore gitFileSnapshot,
) {
	t.Helper()
	gitDir := filepath.Join(repositoryDir, ".git")
	assertGitFileUnchanged(t, filepath.Join(gitDir, "HEAD"), headBefore)
	assertGitFileUnchanged(t, filepath.Join(gitDir, "index"), indexBefore)
	repository, err := git.PlainOpenWithOptions(repositoryDir, &git.PlainOpenOptions{DetectDotGit: false})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repository.Head(); !errors.Is(err, plumbing.ErrReferenceNotFound) {
		t.Errorf("external repository HEAD after the attempt = %v, want no commit", err)
	}
}

func TestEnsureGitCheckoutRejectsGitfileWithoutChangingExternalRepository(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	externalRepository, headBefore, indexBefore := newUncommittedRepository(t)
	gitfileContents := "gitdir: " + filepath.Join(externalRepository, ".git") + "\n"
	if err := os.WriteFile(filepath.Join(project, ".git"), []byte(gitfileContents), 0o600); err != nil {
		t.Fatal(err)
	}

	err := ensureGitCheckout(project)
	if err == nil || !strings.Contains(err.Error(), ".git path is not a directory") {
		t.Fatalf("external gitfile error = %v, want refusal before go-git opens it", err)
	}
	assertUncommittedRepositoryUnchanged(t, externalRepository, headBefore, indexBefore)
}

func TestEnsureGitCheckoutRejectsSymlinkedGitDirectoryWithoutChangingTarget(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	externalRepository, headBefore, indexBefore := newUncommittedRepository(t)
	if err := os.Symlink(filepath.Join(externalRepository, ".git"), filepath.Join(project, ".git")); err != nil {
		t.Fatal(err)
	}

	err := ensureGitCheckout(project)
	if err == nil || !strings.Contains(err.Error(), ".git path is not a directory") {
		t.Fatalf("symlinked .git error = %v, want refusal before go-git opens it", err)
	}
	assertUncommittedRepositoryUnchanged(t, externalRepository, headBefore, indexBefore)
}

func TestEnsureGitCheckoutRejectsNestedGitSymlinkBeforeWritingOutside(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	if _, err := git.PlainInit(project, false); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	sentinel := filepath.Join(outside, "sentinel")
	const sentinelContents = "external git directory sentinel"
	if err := os.WriteFile(sentinel, []byte(sentinelContents), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(project, ".git", "refs")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(project, ".git", "refs")); err != nil {
		t.Fatal(err)
	}

	err := ensureGitCheckout(project)
	if err == nil || !strings.Contains(err.Error(), ".git entry") ||
		!strings.Contains(err.Error(), "not a regular file or directory") || errors.Unwrap(errors.Unwrap(err)) == nil {
		t.Fatalf("nested .git symlink error = %v, want a wrapped refusal", err)
	}
	if contents, err := os.ReadFile(sentinel); err != nil || string(contents) != sentinelContents {
		t.Errorf("external sentinel = %q (%v), want its original contents", contents, err)
	}
	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 1 || entries[0].Name() != "sentinel" {
		t.Errorf("external git directory entries = %v (%v), want only sentinel", entries, err)
	}
}

func TestEnsureGitCheckoutRejectsObjectAlternates(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"alternates", "ALTERNATES"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			project := t.TempDir()
			if _, err := git.PlainInit(project, false); err != nil {
				t.Fatal(err)
			}
			alternates := filepath.Join(project, ".git", "objects", "info", name)
			if err := os.MkdirAll(filepath.Dir(alternates), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(alternates, []byte(filepath.Join(t.TempDir(), "objects")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := ensureGitCheckout(project); err == nil || !strings.Contains(err.Error(), "alternates") {
				t.Errorf("an object alternates file named %q: %v, want a refusal", name, err)
			}
		})
	}
}

func TestInspectGitDirectoryRejectsSpecialFiles(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	if _, err := git.PlainInit(project, false); err != nil {
		t.Fatal(err)
	}
	specialFile := filepath.Join(project, ".git", "unexpected-pipe")
	if err := syscall.Mkfifo(specialFile, 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(project)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	gitDirInfo, err := root.Lstat(".git")
	if err != nil {
		t.Fatal(err)
	}

	err = inspectGitDirectory(root, gitDirInfo, defaultWorktreeRegistrationOperations())
	if err == nil || !strings.Contains(err.Error(), "not a regular file or directory") {
		t.Errorf("special .git entry: %v, want a refusal without opening the FIFO", err)
	}
}

func TestInspectGitDirectoryReturnsItsOpenError(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	if _, err := git.PlainInit(project, false); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(project)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	gitDirectoryInfo, err := root.Lstat(".git")
	if err != nil {
		t.Fatal(err)
	}
	cause := errors.New("open git directory failed")
	operations := defaultWorktreeRegistrationOperations()
	operations.openFile = func(_ *os.Root, name string, _ int, _ os.FileMode) (*os.File, error) {
		if name == ".git" {
			return nil, cause
		}
		return nil, fmt.Errorf("unexpected directory %q", name)
	}

	if err := inspectGitDirectory(root, gitDirectoryInfo, operations); !errors.Is(err, cause) {
		t.Errorf("git directory inspection error = %v, want the open cause", err)
	}
}

func TestInspectGitDirectoryPropagatesChildLstatError(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	nestedDirectory := filepath.Join(project, ".git", "nested")
	if err := os.MkdirAll(nestedDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	const childName = "metadata"
	if err := os.WriteFile(filepath.Join(nestedDirectory, childName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(project)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	gitDirInfo, err := root.Lstat(".git")
	if err != nil {
		t.Fatal(err)
	}

	cause := errors.New("child lstat failed")
	operations := defaultWorktreeRegistrationOperations()
	lstat := operations.lstat
	operations.lstat = func(root *os.Root, name string) (os.FileInfo, error) {
		if name == filepath.Join(".git", "nested", childName) {
			return nil, cause
		}
		return lstat(root, name)
	}
	err = inspectGitDirectory(root, gitDirInfo, operations)
	if !errors.Is(err, cause) {
		t.Errorf("child Lstat error = %v, want the injected cause", err)
	}
}

func TestInspectGitDirectoryPropagatesNestedDirectoryOpenAndStatErrors(t *testing.T) {
	t.Parallel()
	for _, operationName := range []string{"open", "stat"} {
		t.Run(operationName, func(t *testing.T) {
			t.Parallel()
			project := t.TempDir()
			if err := os.MkdirAll(filepath.Join(project, ".git", "nested"), 0o700); err != nil {
				t.Fatal(err)
			}
			root, err := os.OpenRoot(project)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = root.Close() })
			gitDirInfo, err := root.Lstat(".git")
			if err != nil {
				t.Fatal(err)
			}

			cause := errors.New("nested directory " + operationName + " failed")
			operations := defaultWorktreeRegistrationOperations()
			if operationName == "open" {
				openFile := operations.openFile
				operations.openFile = func(root *os.Root, name string, flags int, perm os.FileMode) (*os.File, error) {
					if name == filepath.Join(".git", "nested") {
						return nil, cause
					}
					return openFile(root, name, flags, perm)
				}
			} else {
				statCalls := 0
				operations.stat = func(file *os.File) (os.FileInfo, error) {
					statCalls++
					if statCalls == 2 {
						return nil, cause
					}
					return file.Stat()
				}
			}

			err = inspectGitDirectory(root, gitDirInfo, operations)
			if !errors.Is(err, cause) {
				t.Errorf("nested directory %s error = %v, want the injected cause", operationName, err)
			}
		})
	}
}

func TestInspectGitDirectoryPropagatesNestedReadDirErrorAndClosesDirectories(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	if err := os.MkdirAll(filepath.Join(project, ".git", "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(project)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	gitDirInfo, err := root.Lstat(".git")
	if err != nil {
		t.Fatal(err)
	}

	cause := errors.New("nested directory read failed")
	operations := defaultWorktreeRegistrationOperations()
	originalReadDir := operations.readDir
	var scannedDirectories []*os.File
	operations.readDir = func(directory *os.File, limit int) ([]os.DirEntry, error) {
		scannedDirectories = append(scannedDirectories, directory)
		if len(scannedDirectories) == 2 {
			return nil, cause
		}
		return originalReadDir(directory, limit)
	}

	err = inspectGitDirectory(root, gitDirInfo, operations)
	if !errors.Is(err, cause) {
		t.Errorf("nested readDir error = %v, want the injected cause", err)
	}
	if len(scannedDirectories) != 2 {
		t.Fatalf("scanned %d directories, want the .git root and its nested directory", len(scannedDirectories))
	}
	for index, directory := range scannedDirectories {
		if _, statErr := directory.Stat(); !errors.Is(statErr, os.ErrClosed) {
			t.Errorf("scanned directory %d Stat error = %v, want a closed descriptor", index, statErr)
		}
	}
}

func TestInspectGitDirectoryReturnsNestedDirectoryCloseErrorAndClosesDescriptor(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	if err := os.MkdirAll(filepath.Join(project, ".git", "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(project)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	gitDirInfo, err := root.Lstat(".git")
	if err != nil {
		t.Fatal(err)
	}

	cause := errors.New("nested directory close failed")
	operations := defaultWorktreeRegistrationOperations()
	var closedDirectory *os.File
	closeCalls := 0
	operations.close = func(directory *os.File) error {
		closeCalls++
		closedDirectory = directory
		if err := directory.Close(); err != nil {
			return err
		}
		return cause
	}

	err = inspectGitDirectory(root, gitDirInfo, operations)
	if !errors.Is(err, cause) {
		t.Errorf("nested close error = %v, want the injected cause", err)
	}
	if closeCalls != 1 || closedDirectory == nil {
		t.Fatalf(
			"close calls = %d, closed directory = %v; want one closed nested directory",
			closeCalls,
			closedDirectory,
		)
	}
	if _, statErr := closedDirectory.Stat(); !errors.Is(statErr, os.ErrClosed) {
		t.Errorf("nested directory Stat error = %v, want a closed descriptor", statErr)
	}
}

func TestWorktreeDirInReadsTheReportedDirectory(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	const name = "journey-wt-test"
	created := worktreeLauncher(t, `created worktree "`+name+`": /guest/wt`)
	c := &Context{TB: t, Session: created, WorktreeName: name}

	if err := StepWaitWorktree(worktreeCreated).Run(c); err != nil || c.WorktreeDir != "/guest/wt" {
		t.Fatalf("created: dir = %q (%v), want /guest/wt", c.WorktreeDir, err)
	}
	if c.worktreeCleanupRegistered {
		t.Error("StepWaitWorktree registered a cleanup without an optional registrar")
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

func TestStepWaitWorktreeRegistersCleanupOnce(t *testing.T) {
	t.Parallel()
	const name = "journey-wt-cleanup"
	cleanupRecorder := &journeyCleanupRecorder{TB: t}
	session := worktreeLauncher(t, `created worktree "`+name+`": /guest/wt`)
	c := &Context{
		TB: t, Session: session, WorktreeName: name,
		cleanupRegistrar: cleanupRecorder.Cleanup,
	}
	if err := StepWaitWorktree(worktreeCreated).Run(c); err != nil {
		t.Fatal(err)
	}
	if len(cleanupRecorder.cleanups) != 1 || !c.worktreeCleanupRegistered {
		t.Errorf(
			"worktree cleanup registrations = %d, registered flag = %v; want one registration",
			len(cleanupRecorder.cleanups),
			c.worktreeCleanupRegistered,
		)
	}
	registerWorktreeCleanup(c)
	if len(cleanupRecorder.cleanups) != 1 {
		t.Errorf("repeated registration added a cleanup: %d total, want one", len(cleanupRecorder.cleanups))
	}
}

func TestRegisterWorktreeCleanupSkipsACompletedWorktree(t *testing.T) {
	t.Parallel()
	cleanupRecorder := &journeyCleanupRecorder{TB: t}
	context := &Context{
		cleanupRegistrar:        cleanupRecorder.Cleanup,
		worktreeCleanupComplete: true,
	}

	registerWorktreeCleanup(context)
	if len(cleanupRecorder.cleanups) != 0 || context.worktreeCleanupRegistered {
		t.Errorf(
			"completed cleanup registrations = %d, registered flag = %v; want none",
			len(cleanupRecorder.cleanups),
			context.worktreeCleanupRegistered,
		)
	}
}

func TestWorktreeDirectoryForCleanupRecoversBufferedReports(t *testing.T) {
	t.Parallel()
	const name = "journey-wt-recovery"
	for _, test := range []struct {
		name   string
		report worktreeReport
		line   string
		want   string
	}{
		{
			name: "created", report: worktreeCreated,
			line: `created worktree "journey-wt-recovery": /guest/created`, want: "/guest/created",
		},
		{
			name: "reused", report: worktreeReused,
			line: `reusing existing worktree "journey-wt-recovery": /guest/reused`, want: "/guest/reused",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			session := worktreeLauncher(t, test.line)
			waitForWorktreeReportLine(t, session, test.report, name)
			c := &Context{Session: session, WorktreeName: name}
			if got := worktreeDirectoryForCleanup(c); got != test.want {
				t.Errorf("recovered worktree directory = %q, want %q", got, test.want)
			}
		})
	}
}

// waitForWorktreeReportLine waits until the session's output holds the whole
// report line, directory included, so a split PTY read cannot leave it partial.
func waitForWorktreeReportLine(t *testing.T, session *driver.Session, report worktreeReport, name string) {
	t.Helper()
	if _, err := waitForWorktreeLineWithOutput(
		session.Output, report.verb, name, time.Second, 10*time.Millisecond,
	); err != nil {
		t.Fatal(err)
	}
}

func TestWorktreeDirectoryForCleanupChecksPreviousClients(t *testing.T) {
	t.Parallel()
	const name = "journey-wt-recovery"
	previous := worktreeLauncher(t, `created worktree "`+name+`": /guest/previous`)
	waitForWorktreeReportLine(t, previous, worktreeCreated, name)
	context := &Context{Clients: []*driver.Session{previous}, WorktreeName: name}

	if got := worktreeDirectoryForCleanup(context); got != "/guest/previous" {
		t.Errorf("previous client worktree directory = %q, want /guest/previous", got)
	}
}

func TestWorktreeDirectoryForCleanupRejectsAnEmptyName(t *testing.T) {
	t.Parallel()
	session := worktreeLauncher(t, `created worktree "journey-wt-recovery": /guest/unrelated`)
	waitForWorktreeReportLine(t, session, worktreeCreated, "journey-wt-recovery")
	context := &Context{Session: session, Clients: []*driver.Session{session}}

	if got := worktreeDirectoryForCleanup(context); got != "" {
		t.Errorf("worktree directory without a name = %q, want none", got)
	}
}

func TestWorktreeDirectoryFromListPorcelainRequiresCompleteRecord(t *testing.T) {
	t.Parallel()
	const name = "journey-wt-cleanup"
	unterminated := "worktree /guest/" + name
	if got, ok := worktreeDirectoryFromListPorcelain(unterminated, name); ok {
		t.Errorf("unterminated worktree path = %q, want it rejected", got)
	}
	if got, ok := worktreeDirectoryFromListPorcelain(unterminated+"\n", name); !ok || got != "/guest/"+name {
		t.Errorf("terminated worktree path = %q, %v; want /guest/%s", got, ok, name)
	}
}

func TestWorktreeDirectoryFromListPorcelainChecksRecordStructureAndIdentity(t *testing.T) {
	t.Parallel()
	const name = "journey-wt-cleanup"
	for _, test := range []struct {
		name      string
		output    string
		wantDir   string
		wantFound bool
	}{
		{
			name:   "status line is not a worktree record",
			output: "HEAD /guest/" + name + "\n",
		},
		{
			name:   "malformed quoted path is rejected",
			output: "worktree \"/guest/" + name + "\n",
		},
		{
			name:      "a malformed quoted path does not end the scan",
			output:    "worktree \"/guest/broken\nworktree /guest/" + name + "\n",
			wantDir:   "/guest/" + name,
			wantFound: true,
		},
		{
			name:      "duplicate record for the same path is accepted",
			output:    "worktree /guest/" + name + "\nworktree /guest/" + name + "\n",
			wantDir:   "/guest/" + name,
			wantFound: true,
		},
		{
			name:   "ambiguous duplicate basenames are rejected",
			output: "worktree /guest/one/" + name + "\nworktree /guest/two/" + name + "\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got, found := worktreeDirectoryFromListPorcelain(test.output, name)
			if got != test.wantDir || found != test.wantFound {
				t.Errorf("worktree directory = %q, %v; want %q, %v", got, found, test.wantDir, test.wantFound)
			}
		})
	}
}

func TestWaitForWorktreeLineWaitsForTheRestOfAPartialLine(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	const name = "journey-wt-test"
	partial := `created worktree "` + name + `": `
	ses := worktreeLauncherScript(t, "printf '%s' "+shellQuote(partial)+"; sleep 30")
	cleanupRecorder := &journeyCleanupRecorder{TB: t}
	c := &Context{
		TB: cleanupRecorder, Session: ses, WorktreeName: name,
		cleanupRegistrar: cleanupRecorder.Cleanup,
	}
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
	if len(cleanupRecorder.cleanups) != 1 || !c.worktreeCleanupRegistered {
		t.Errorf(
			"incomplete report registered %d cleanups, flag = %v; want cleanup registered before parsing",
			len(cleanupRecorder.cleanups),
			c.worktreeCleanupRegistered,
		)
	}
}

func TestRemainingWorktreeWaitBudgetClampsExpiredDeadlines(t *testing.T) {
	t.Parallel()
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
			t.Parallel()
			if got := remainingWorktreeWaitBudget(deadline, test.now); got != test.want {
				t.Errorf("remaining budget = %s, want %s", got, test.want)
			}
		})
	}
}

func TestWorktreeLineTimeoutIsPositive(t *testing.T) {
	t.Parallel()
	if worktreeLineTimeout <= 0 {
		t.Fatalf("worktree line timeout = %s, want a positive timeout", worktreeLineTimeout)
	}
}

func TestHostRegistersWorktreeFindsTheGuestWorktree(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	for _, target := range []string{".git", filepath.Join(".git", "worktrees")} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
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
	t.Parallel()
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

	t.Run("gitdir file is rejected with a false presence result", func(t *testing.T) {
		t.Parallel()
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
		t.Parallel()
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
		t.Parallel()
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
		t.Parallel()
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

func TestHostRegistersWorktreeReturnsPinnedDirectoryErrors(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		wantPhrase string
	}{
		{name: "stat the opened directory", wantPhrase: "stat the opened host worktree registrations directory"},
		{name: "open the pinned root", wantPhrase: "open the pinned host worktree registrations root"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			project := t.TempDir()
			registrationsPath := filepath.Join(".git", "worktrees")
			if err := os.MkdirAll(filepath.Join(project, registrationsPath), 0o700); err != nil {
				t.Fatal(err)
			}
			cause := errors.New("pinned registration directory failed")
			operations := defaultWorktreeRegistrationOperations()
			if test.name == "stat the opened directory" {
				originalStat := operations.stat
				statCalls := 0
				operations.stat = func(file *os.File) (os.FileInfo, error) {
					statCalls++
					if statCalls == 2 {
						return nil, cause
					}
					return originalStat(file)
				}
			} else {
				originalOpenRoot := operations.openRoot
				operations.openRoot = func(parent *os.Root, name string) (*os.Root, error) {
					if name == registrationsPath {
						return nil, cause
					}
					return originalOpenRoot(parent, name)
				}
			}

			registered, err := hostRegistersWorktreeWithOperations(project, "/guest/wt", operations)
			if registered || !errors.Is(err, cause) || !strings.Contains(err.Error(), test.wantPhrase) {
				t.Errorf("host registration = %v, %v; want false and %q", registered, err, test.wantPhrase)
			}
		})
	}
}

func TestOpenDirectoryMatchingInfoClosesOnStatAndSameFileErrors(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name         string
		statErr      error
		wantMismatch bool
	}{
		{name: "stat error", statErr: errors.New("directory stat failed")},
		{name: "different inode", wantMismatch: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			project := t.TempDir()
			if err := os.MkdirAll(filepath.Join(project, ".git", "nested"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(project, ".git", "replacement"), 0o700); err != nil {
				t.Fatal(err)
			}
			root, err := os.OpenRoot(project)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = root.Close() })
			const directoryPath = ".git/nested"
			expectedInfo, err := root.Lstat(directoryPath)
			if err != nil {
				t.Fatal(err)
			}

			operations := defaultWorktreeRegistrationOperations()
			if test.statErr != nil {
				operations.stat = func(*os.File) (os.FileInfo, error) { return nil, test.statErr }
			} else {
				openFile := operations.openFile
				operations.openFile = func(root *os.Root, name string, flags int, perm os.FileMode) (*os.File, error) {
					if name == directoryPath {
						name = ".git/replacement"
					}
					return openFile(root, name, flags, perm)
				}
			}
			var closedDescriptor *os.File
			closeCalls := 0
			operations.close = func(file *os.File) error {
				closeCalls++
				closedDescriptor = file
				return file.Close()
			}

			directory, err := openDirectoryMatchingInfo(root, directoryPath, expectedInfo, operations)
			if directory != nil {
				t.Errorf("opened directory = %v, want nil", directory)
				_ = directory.Close()
			}
			switch {
			case test.statErr != nil && !errors.Is(err, test.statErr):
				t.Errorf("open error = %v, want the injected Stat error %v", err, test.statErr)
			case test.wantMismatch && (err == nil || !strings.Contains(err.Error(), "changed while opening")):
				t.Errorf("open error = %v, want an inode-change refusal", err)
			}
			if closeCalls != 1 || closedDescriptor == nil {
				t.Fatalf("close calls = %d, descriptor = %v; want one closed descriptor", closeCalls, closedDescriptor)
			}
			if _, statErr := closedDescriptor.Stat(); !errors.Is(statErr, os.ErrClosed) {
				t.Errorf("closed descriptor Stat error = %v, want os.ErrClosed", statErr)
			}
		})
	}
}

func TestSamePinnedDirectoryRequiresDirectoryTypeAndIdentity(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	firstDirectory := filepath.Join(project, "first")
	secondDirectory := filepath.Join(project, "second")
	regularFile := filepath.Join(project, "file")
	symlink := filepath.Join(project, "linked")
	for _, directory := range []string{firstDirectory, secondDirectory} {
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(regularFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(firstDirectory, symlink); err != nil {
		t.Fatal(err)
	}

	firstInfo, err := os.Lstat(firstDirectory)
	if err != nil {
		t.Fatal(err)
	}
	secondInfo, err := os.Lstat(secondDirectory)
	if err != nil {
		t.Fatal(err)
	}
	fileInfo, err := os.Lstat(regularFile)
	if err != nil {
		t.Fatal(err)
	}
	symlinkInfo, err := os.Lstat(symlink)
	if err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name         string
		expectedInfo os.FileInfo
		currentInfo  os.FileInfo
		wantMatch    bool
	}{
		{name: "same directory", expectedInfo: firstInfo, currentInfo: firstInfo, wantMatch: true},
		{name: "different directory", expectedInfo: firstInfo, currentInfo: secondInfo},
		{name: "same symlink", expectedInfo: symlinkInfo, currentInfo: symlinkInfo},
		{name: "same regular file", expectedInfo: fileInfo, currentInfo: fileInfo},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := samePinnedDirectory(test.expectedInfo, test.currentInfo); got != test.wantMatch {
				t.Errorf("samePinnedDirectory = %v, want %v", got, test.wantMatch)
			}
		})
	}
}

func TestOpenRootMatchingInfoPropagatesAndClosesOnOpenAndLstatErrors(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		openErr    error
		lstatName  string
		wantClosed bool
	}{
		{name: "open error", openErr: errors.New("root open failed")},
		{name: "path lstat error", lstatName: "target", wantClosed: true},
		{name: "opened root lstat error", lstatName: ".", wantClosed: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			project := t.TempDir()
			if err := os.Mkdir(filepath.Join(project, "target"), 0o700); err != nil {
				t.Fatal(err)
			}
			root, err := os.OpenRoot(project)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = root.Close() })
			expectedInfo, err := root.Lstat("target")
			if err != nil {
				t.Fatal(err)
			}
			cause := errors.New("root identity inspection failed")
			operations := defaultWorktreeRegistrationOperations()
			if test.openErr != nil {
				operations.openRoot = func(*os.Root, string) (*os.Root, error) { return nil, test.openErr }
			} else {
				originalLstat := operations.lstat
				operations.lstat = func(candidateRoot *os.Root, name string) (os.FileInfo, error) {
					if name == test.lstatName {
						return nil, cause
					}
					return originalLstat(candidateRoot, name)
				}
			}
			closeCalls := 0
			operations.closeRoot = func(candidateRoot *os.Root) error {
				closeCalls++
				return candidateRoot.Close()
			}

			openedRoot, err := openRootMatchingInfo(root, "target", expectedInfo, operations)
			if openedRoot != nil {
				_ = openedRoot.Close()
				t.Errorf("opened root = %v, want nil", openedRoot)
			}
			wantCause := test.openErr
			if wantCause == nil {
				wantCause = cause
			}
			if !errors.Is(err, wantCause) {
				t.Errorf("open root error = %v, want %v", err, wantCause)
			}
			wantCloseCalls := 0
			if test.wantClosed {
				wantCloseCalls = 1
			}
			if closeCalls != wantCloseCalls {
				t.Errorf("root close calls = %d, want %d", closeCalls, wantCloseCalls)
			}
		})
	}
}

func TestOpenRootMatchingInfoRejectsReplacementBeforeOpen(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	if err := os.Mkdir(filepath.Join(project, "target"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(project, "replacement"), 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(project)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	expectedInfo, err := root.Lstat("target")
	if err != nil {
		t.Fatal(err)
	}

	operations := defaultWorktreeRegistrationOperations()
	originalOpenRoot := operations.openRoot
	operations.openRoot = func(parent *os.Root, name string) (*os.Root, error) {
		if name == "target" {
			if err := os.Rename(filepath.Join(project, "target"), filepath.Join(project, "original")); err != nil {
				return nil, err
			}
			if err := os.Rename(filepath.Join(project, "replacement"), filepath.Join(project, "target")); err != nil {
				return nil, err
			}
		}
		return originalOpenRoot(parent, name)
	}
	closeCalls := 0
	operations.closeRoot = func(candidateRoot *os.Root) error {
		closeCalls++
		return candidateRoot.Close()
	}

	openedRoot, err := openRootMatchingInfo(root, "target", expectedInfo, operations)
	if openedRoot != nil || err == nil || !strings.Contains(err.Error(), "target changed while opening") {
		if openedRoot != nil {
			_ = openedRoot.Close()
		}
		t.Errorf("replacement root = %v, %v; want a closed identity-change refusal", openedRoot, err)
	}
	if closeCalls != 1 {
		t.Errorf("replacement root close calls = %d, want one", closeCalls)
	}
}

func TestOpenRootMatchingInfoRejectsOpenedRootIdentityMismatch(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	if err := os.Mkdir(filepath.Join(project, "target"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(project, "other"), 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(project)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	expectedInfo, err := root.Lstat("target")
	if err != nil {
		t.Fatal(err)
	}
	otherInfo, err := root.Lstat("other")
	if err != nil {
		t.Fatal(err)
	}
	operations := defaultWorktreeRegistrationOperations()
	originalLstat := operations.lstat
	operations.lstat = func(candidateRoot *os.Root, name string) (os.FileInfo, error) {
		if candidateRoot != root && name == "." {
			return otherInfo, nil
		}
		return originalLstat(candidateRoot, name)
	}
	closeCalls := 0
	operations.closeRoot = func(candidateRoot *os.Root) error {
		closeCalls++
		return candidateRoot.Close()
	}

	openedRoot, err := openRootMatchingInfo(root, "target", expectedInfo, operations)
	if openedRoot != nil || err == nil || !strings.Contains(err.Error(), "target changed while opening") {
		if openedRoot != nil {
			_ = openedRoot.Close()
		}
		t.Errorf("opened identity mismatch = %v, %v; want a refusal", openedRoot, err)
	}
	if closeCalls != 1 {
		t.Errorf("mismatched root close calls = %d, want one", closeCalls)
	}
}

func openWorktreeRegistrationScanFiles(t *testing.T, project string) (*os.Root, *os.File) {
	t.Helper()
	projectRoot, err := os.OpenRoot(project)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = projectRoot.Close() })
	registrationsRoot, err := projectRoot.OpenRoot(filepath.Join(".git", "worktrees"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = registrationsRoot.Close() })
	registrationsDirectory, err := os.Open(filepath.Join(project, ".git", "worktrees"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = registrationsDirectory.Close() })
	return registrationsRoot, registrationsDirectory
}

func TestReadWorktreeRegistrationGitdirPropagatesIdentityAndCloseErrors(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		wantPhrase string
	}{
		{name: "registration lstat"},
		{name: "registration root open", wantPhrase: "open host worktree registration"},
		{name: "registration root close", wantPhrase: "close host worktree registration"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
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
			registrationsRoot, _ := openWorktreeRegistrationScanFiles(t, project)
			operations := defaultWorktreeRegistrationOperations()
			cause := errors.New("registration operation failed")
			switch test.name {
			case "registration lstat":
				originalLstat := operations.lstat
				operations.lstat = func(root *os.Root, name string) (os.FileInfo, error) {
					if root == registrationsRoot && name == "wt" {
						return nil, cause
					}
					return originalLstat(root, name)
				}
			case "registration root open":
				originalOpenRoot := operations.openRoot
				operations.openRoot = func(root *os.Root, name string) (*os.Root, error) {
					if name == "wt" {
						return nil, cause
					}
					return originalOpenRoot(root, name)
				}
			case "registration root close":
				operations.closeRoot = func(root *os.Root) error {
					if err := root.Close(); err != nil {
						return err
					}
					return cause
				}
			}

			data, err := readWorktreeRegistrationGitdir(
				registrationsRoot,
				"wt",
				filepath.Join(project, ".git", "worktrees", "wt"),
				operations,
			)
			if data != nil || !errors.Is(err, cause) {
				t.Errorf("registration metadata = %q, %v; want nil and the injected error", data, err)
			}
			if test.wantPhrase != "" && (err == nil || !strings.Contains(err.Error(), test.wantPhrase)) {
				t.Errorf("registration error = %v, want %q", err, test.wantPhrase)
			}
		})
	}
}

func TestWorktreeRegistrationExistsReturnsFalseWithReadErrors(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
	}{
		{name: "registration listing"},
		{name: "registration metadata"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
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
			registrationsRoot, registrationsDirectory := openWorktreeRegistrationScanFiles(t, project)
			operations := defaultWorktreeRegistrationOperations()
			cause := errors.New("registration read failed")
			if test.name == "registration listing" {
				operations.readDir = func(*os.File, int) ([]os.DirEntry, error) { return nil, cause }
			} else {
				operations.readDir = func(*os.File, int) ([]os.DirEntry, error) {
					return []os.DirEntry{fixedWorktreeDirEntry{name: "wt", isDir: true}}, nil
				}
				originalLstat := operations.lstat
				operations.lstat = func(root *os.Root, name string) (os.FileInfo, error) {
					if root == registrationsRoot && name == "wt" {
						return nil, cause
					}
					return originalLstat(root, name)
				}
			}

			registered, err := worktreeRegistrationExists(
				registrationsRoot,
				project,
				registrationsDirectory,
				"/guest/wt",
				operations,
			)
			if registered || !errors.Is(err, cause) {
				t.Errorf("registration result = %v, %v; want false and the read error", registered, err)
			}
		})
	}
}

func TestHostRegistersWorktreeRechecksPinnedChildAfterReadingMetadata(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name        string
		hasMetadata bool
		replace     bool
		wantError   string
		wantMissing bool
	}{
		{name: "disappeared", hasMetadata: true, wantError: "recheck host worktree registration", wantMissing: true},
		{name: "disappeared without metadata", wantError: "recheck host worktree registration", wantMissing: true},
		{name: "replaced", hasMetadata: true, replace: true, wantError: "changed during inspection"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			project := t.TempDir()
			registration := filepath.Join(project, ".git", "worktrees", "wt")
			if err := os.MkdirAll(registration, 0o700); err != nil {
				t.Fatal(err)
			}
			if test.hasMetadata {
				if err := os.WriteFile(
					filepath.Join(registration, "gitdir"),
					[]byte("/guest/wt/.git\n"),
					0o600,
				); err != nil {
					t.Fatal(err)
				}
			}
			operations := defaultWorktreeRegistrationOperations()
			lstat := operations.lstat
			inspectedMetadata := false
			changed := false
			operations.lstat = func(root *os.Root, name string) (os.FileInfo, error) {
				if name == "gitdir" {
					inspectedMetadata = true
				}
				if name == "wt" && inspectedMetadata {
					changed = true
					if err := os.Rename(registration, filepath.Join(project, "previous-registration")); err != nil {
						t.Fatal(err)
					}
					if test.replace {
						if err := os.Mkdir(registration, 0o700); err != nil {
							t.Fatal(err)
						}
					}
				}
				return lstat(root, name)
			}

			registered, err := hostRegistersWorktreeWithOperations(project, "/guest/wt", operations)
			if !changed || registered || err == nil || !strings.Contains(err.Error(), test.wantError) ||
				errors.Is(err, os.ErrNotExist) != test.wantMissing {
				t.Errorf(
					"registration = %v (%v), child changed = %v; want false and %q",
					registered,
					err,
					changed,
					test.wantError,
				)
			}
		})
	}
}

func TestHostRegistersWorktreeReportsDisappearanceBetweenLstatAndOpen(t *testing.T) {
	t.Parallel()
	for _, target := range []string{filepath.Join(".git", "worktrees"), "gitdir"} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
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
			operations := defaultWorktreeRegistrationOperations()
			openFile := operations.openFile
			openError := &os.PathError{Op: "open", Path: target, Err: os.ErrNotExist}
			operations.openFile = func(root *os.Root, name string, flags int, perm os.FileMode) (*os.File, error) {
				if name == target {
					return nil, openError
				}
				return openFile(root, name, flags, perm)
			}

			registered, err := hostRegistersWorktreeWithOperations(project, "/guest/wt", operations)
			if registered || !errors.Is(err, openError) {
				t.Errorf("registration = %v (%v), want false and the %s open error", registered, err, target)
			}
		})
	}
}

func TestReadRegularWorktreeMetadataHandlesOpenAndStatErrors(t *testing.T) {
	t.Parallel()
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
		t.Parallel()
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
		t.Parallel()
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
		t.Parallel()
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
		t.Parallel()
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
	t.Parallel()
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
	); registered || !errors.Is(err, os.ErrNotExist) ||
		!strings.Contains(err.Error(), "read the host checkout's worktree registrations") {
		t.Errorf("missing registration listing: registered %v (%v), want a wrapped os.ErrNotExist", registered, err)
	}

	cause := errors.New("directory read failed")
	operations := defaultWorktreeRegistrationOperations()
	operations.readDir = func(*os.File, int) ([]os.DirEntry, error) { return nil, cause }
	registered, err := hostRegistersWorktreeWithOperations(project, "/guest/wt", operations)
	if registered || !errors.Is(err, cause) {
		t.Errorf("a registration directory read error: registered %v (%v), want the wrapped cause", registered, err)
	}
}

func TestHostRegistersWorktreeRevalidatesRegistrationDirectoryAfterScan(t *testing.T) {
	t.Parallel()
	missingPathErr := os.ErrNotExist
	lstatCause := errors.New("final registration Lstat failed")
	statCause := errors.New("final registration Stat failed")
	for _, test := range []struct {
		name                 string
		afterScanLstatErr    error
		afterScanStatErr     error
		wantIdentityMismatch bool
	}{
		{name: "different inode", wantIdentityMismatch: true},
		{name: "disappeared path", afterScanLstatErr: missingPathErr},
		{name: "Lstat error", afterScanLstatErr: lstatCause},
		{name: "Stat error", afterScanStatErr: statCause},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			project := t.TempDir()
			registrationsPath := filepath.Join(".git", "worktrees")
			replacementPath := filepath.Join(".git", "replacement")
			if err := os.MkdirAll(filepath.Join(project, registrationsPath), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(project, replacementPath), 0o700); err != nil {
				t.Fatal(err)
			}

			operations := defaultWorktreeRegistrationOperations()
			originalLstat := operations.lstat
			registrationLstatCalls := 0
			operations.lstat = func(root *os.Root, name string) (os.FileInfo, error) {
				if name != registrationsPath {
					return originalLstat(root, name)
				}
				registrationLstatCalls++
				if registrationLstatCalls != 3 {
					return originalLstat(root, name)
				}
				if test.afterScanLstatErr != nil {
					return nil, test.afterScanLstatErr
				}
				return originalLstat(root, replacementPath)
			}
			originalStat := operations.stat
			statCalls := 0
			operations.stat = func(file *os.File) (os.FileInfo, error) {
				statCalls++
				if statCalls == 3 && test.afterScanStatErr != nil {
					return nil, test.afterScanStatErr
				}
				return originalStat(file)
			}
			originalReadDir := operations.readDir
			readDirCalls := 0
			operations.readDir = func(directory *os.File, limit int) ([]os.DirEntry, error) {
				readDirCalls++
				return originalReadDir(directory, limit)
			}

			registered, err := hostRegistersWorktreeWithOperations(project, "/guest/wt", operations)
			switch {
			case registered || err == nil:
				t.Errorf("registration result = %v (%v), want an error rather than false absence", registered, err)
			case test.afterScanLstatErr != nil && !errors.Is(err, test.afterScanLstatErr):
				t.Errorf("registration error = %v, want the final Lstat cause %v", err, test.afterScanLstatErr)
			case test.afterScanStatErr != nil && !errors.Is(err, test.afterScanStatErr):
				t.Errorf("registration error = %v, want the final Stat cause %v", err, test.afterScanStatErr)
			case test.wantIdentityMismatch && !strings.Contains(err.Error(), "changed during inspection"):
				t.Errorf("registration error = %v, want an identity-change error", err)
			}
			wantLstatCalls := 3
			if test.afterScanStatErr != nil {
				wantLstatCalls = 2
			}
			if readDirCalls != 1 || registrationLstatCalls != wantLstatCalls || statCalls != 3 {
				t.Errorf(
					"readDir calls = %d, registration Lstat calls = %d, Stat calls = %d; want 1, %d, 3",
					readDirCalls,
					registrationLstatCalls,
					statCalls,
					wantLstatCalls,
				)
			}
		})
	}
}

func TestHostRegistersWorktreeRejectsSymlinkReplacementAfterListing(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	worktreesPath := filepath.Join(project, ".git", "worktrees")
	originalWorktreesPath := filepath.Join(project, ".git", "worktrees-original")
	siblingPath := filepath.Join(project, ".git", "sibling")
	originalRegistration := filepath.Join(worktreesPath, "wt")
	siblingRegistration := filepath.Join(siblingPath, "wt")
	if err := os.MkdirAll(originalRegistration, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(originalRegistration, "gitdir"),
		[]byte("/guest/other/.git\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(siblingRegistration, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(siblingRegistration, "gitdir"),
		[]byte("/guest/wt/.git\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	operations := defaultWorktreeRegistrationOperations()
	var projectRoot *os.Root
	listed := false
	var projectRootLstatAfterList []string
	var projectRootOpenAfterList []string
	originalLstat := operations.lstat
	operations.lstat = func(root *os.Root, name string) (os.FileInfo, error) {
		if projectRoot == nil && name == ".git" {
			projectRoot = root
		}
		if listed && root == projectRoot {
			projectRootLstatAfterList = append(projectRootLstatAfterList, name)
		}
		return originalLstat(root, name)
	}
	originalOpenFile := operations.openFile
	operations.openFile = func(root *os.Root, name string, flags int, perm os.FileMode) (*os.File, error) {
		if listed && root == projectRoot {
			projectRootOpenAfterList = append(projectRootOpenAfterList, name)
		}
		return originalOpenFile(root, name, flags, perm)
	}
	originalReadDir := operations.readDir
	operations.readDir = func(directory *os.File, limit int) ([]os.DirEntry, error) {
		entries, err := originalReadDir(directory, limit)
		if !listed && err == nil {
			listed = true
			if err := os.Rename(worktreesPath, originalWorktreesPath); err != nil {
				return nil, err
			}
			if err := os.Symlink("sibling", worktreesPath); err != nil {
				return nil, err
			}
		}
		return entries, err
	}

	registered, err := hostRegistersWorktreeWithOperations(project, "/guest/wt", operations)
	if registered || err == nil || !strings.Contains(err.Error(), "changed during inspection") {
		t.Errorf("registration result = %v (%v), want a closed identity-change error", registered, err)
	}
	if !listed {
		t.Fatal("the readDir seam did not replace the registration directory after listing")
	}
	for _, name := range projectRootLstatAfterList {
		if name == filepath.Join(".git", "worktrees", "wt") ||
			name == filepath.Join(".git", "worktrees", "wt", "gitdir") {
			t.Errorf("resolved child path %q through the project root after listing", name)
		}
	}
	for _, name := range projectRootOpenAfterList {
		if name == filepath.Join(".git", "worktrees", "wt", "gitdir") {
			t.Errorf("opened child metadata path %q through the project root after listing", name)
		}
	}
}

type fixedWorktreeDirEntry struct {
	name  string
	isDir bool
}

func TestInspectGitDirectoryCapsRecursiveEntryCount(t *testing.T) {
	t.Parallel()
	if gitDirectoryMaxEntries != 4096 {
		t.Fatalf("git directory entry limit = %d, want 4096", gitDirectoryMaxEntries)
	}
	for _, test := range []struct {
		name        string
		filesPerDir []int
		wantErr     bool
	}{
		{name: "accepts 4096 recursive entries", filesPerDir: []int{2047, 2047}},
		{name: "rejects 4097 recursive entries", filesPerDir: []int{2047, 2048}, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			project := t.TempDir()
			for directoryIndex, fileCount := range test.filesPerDir {
				nestedDirectory := filepath.Join(project, ".git", "nested-"+strconv.Itoa(directoryIndex))
				if err := os.MkdirAll(nestedDirectory, 0o700); err != nil {
					t.Fatal(err)
				}
				for index := range fileCount {
					if err := os.WriteFile(
						filepath.Join(nestedDirectory, strconv.Itoa(index)),
						nil,
						0o600,
					); err != nil {
						t.Fatal(err)
					}
				}
			}
			root, err := os.OpenRoot(project)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = root.Close() })
			gitDirInfo, err := root.Lstat(".git")
			if err != nil {
				t.Fatal(err)
			}

			err = inspectGitDirectory(root, gitDirInfo, defaultWorktreeRegistrationOperations())
			if test.wantErr {
				if err == nil || !strings.Contains(err.Error(), "4096-entry inspection limit") {
					t.Errorf("inspection error = %v, want the recursive entry-limit refusal", err)
				}
			} else if err != nil {
				t.Errorf("inspection at 4096 recursive entries: %v", err)
			}
		})
	}
}

func TestInspectGitDirectoryCapsCumulativeFileSize(t *testing.T) {
	t.Parallel()
	if gitDirectoryMaxBytes != 16*1024*1024 {
		t.Fatalf("git directory byte limit = %d, want 16 MiB", gitDirectoryMaxBytes)
	}
	for _, test := range []struct {
		name    string
		sizes   []int64
		wantErr bool
	}{
		{name: "exact cap", sizes: []int64{16 * 1024 * 1024}},
		{name: "one byte over", sizes: []int64{16*1024*1024 + 1}, wantErr: true},
		{name: "cumulative nested total one byte over", sizes: []int64{8 * 1024 * 1024, 8 * 1024 * 1024, 1}, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			project := t.TempDir()
			nestedDirectory := filepath.Join(project, ".git", "nested")
			if err := os.MkdirAll(nestedDirectory, 0o700); err != nil {
				t.Fatal(err)
			}
			for index, size := range test.sizes {
				file, err := os.Create(filepath.Join(nestedDirectory, strconv.Itoa(index)))
				if err != nil {
					t.Fatal(err)
				}
				if err := file.Truncate(size); err != nil {
					_ = file.Close()
					t.Fatal(err)
				}
				if err := file.Close(); err != nil {
					t.Fatal(err)
				}
			}
			root, err := os.OpenRoot(project)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = root.Close() })
			gitDirectoryInfo, err := root.Lstat(".git")
			if err != nil {
				t.Fatal(err)
			}

			err = inspectGitDirectory(root, gitDirectoryInfo, defaultWorktreeRegistrationOperations())
			if test.wantErr {
				if err == nil || !strings.Contains(err.Error(), "regular files exceed") {
					t.Errorf("inspection error = %v, want the cumulative size refusal", err)
				}
			} else if err != nil {
				t.Errorf("inspection at the exact cap: %v", err)
			}
		})
	}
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	cause := errors.New("metadata read failed")
	data, err := readBoundedWorktreeMetadata(worktreeMetadataErrorReader{err: cause})
	if data != nil || !errors.Is(err, cause) {
		t.Errorf("metadata = %q, error = %v; want the read cause", data, err)
	}
}

func TestReadWorktreeDirectoryEntriesCapsRegistrationCount(t *testing.T) {
	t.Parallel()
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

func TestReadDirectoryEntriesWithinLimitDiscardsPartialResultsOnError(t *testing.T) {
	t.Parallel()
	cause := errors.New("directory listing failed")
	partialEntries := []os.DirEntry{fixedWorktreeDirEntry{name: "partial", isDir: true}}
	entries, overLimit, err := readDirectoryEntriesWithinLimit(
		nil,
		1,
		func(*os.File, int) ([]os.DirEntry, error) { return partialEntries, cause },
	)
	if entries != nil || overLimit || !errors.Is(err, cause) {
		t.Errorf(
			"entries = %v, over limit = %v, error = %v; want nil, false, and the read error",
			entries,
			overLimit,
			err,
		)
	}
}

func TestHostRegistersWorktreeRejectsOversizeMetadata(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	root := t.TempDir()
	project := driver.ProjectDir(root, "opencode2-worktree")
	if err := os.MkdirAll(project, 0o750); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(project, worktreeFile)
	if err := os.WriteFile(stale, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	var calls []ToolCall
	c := &Context{
		TB: t, Root: root, Project: project, Agent: opencode2AgentName, Harness: Harnesses[opencode2AgentName],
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
		TB: t, Root: root, Project: filepath.Join(project, "missing"), Harness: Harnesses[opencode2AgentName],
		Stub: scriptedStub{calls: &calls},
	}); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a project that cannot be opened: %v", err)
	}
	if err := StepScriptWriteRelativeFile(worktreeFile, "x").Run(
		&Context{TB: t, Project: project, Stub: scriptedStub{calls: &calls}}); err == nil {
		t.Error("no WriteFileCall: got nil error")
	}
}

func TestStepAssertWorktreeFileRefusesAWriteThatReachedTheHost(t *testing.T) {
	t.Parallel()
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

func (s *recordingWorktreeOutput) DrainOutput(grace time.Duration) bool {
	s.calls = append(s.calls, "drain")
	s.grace = grace
	s.output = s.flushedOutput
	return true
}

func (s *recordingWorktreeOutput) Output() []byte {
	s.calls = append(s.calls, "output")
	return append([]byte(nil), s.output...)
}

func TestDrainAndReadWorktreeOutputFlushesBeforeReading(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

func TestWorktreeShellStepsPropagateImmediateRunnerErrors(t *testing.T) {
	t.Parallel()
	cause := errors.New("shell runner failed immediately")
	var commands []string
	runner := func(_ *Context, command string) (int, *driver.Session, error) {
		commands = append(commands, command)
		return 0, nil, cause
	}

	assertErr := stepAssertWorktreeFileWithRunner(
		worktreeFile,
		worktreeFileContent,
		runner,
	).Run(&Context{TB: t, Project: t.TempDir(), WorktreeDir: "/guest/wt"})
	if !errors.Is(assertErr, cause) {
		t.Errorf("worktree file shell error = %v, want the immediate runner error", assertErr)
	}
	removeErr := stepRemoveWorktreeInGuestWithRunner(runner).Run(&Context{TB: t, WorktreeDir: "/guest/wt"})
	if !errors.Is(removeErr, cause) {
		t.Errorf("worktree removal shell error = %v, want the immediate runner error", removeErr)
	}
	if len(commands) != 2 {
		t.Errorf("shell runner called with %v, want both worktree commands", commands)
	}
}

func TestStepAssertWorktreeFileKeepsTheActiveClient(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

func TestStepAssertWorktreeUnregisteredOnHostAcceptsInitialAbsence(t *testing.T) {
	t.Parallel()
	for _, deepestDirectory := range []string{".git", filepath.Join(".git", "worktrees", "wt")} {
		t.Run(deepestDirectory, func(t *testing.T) {
			t.Parallel()
			project := t.TempDir()
			if err := os.MkdirAll(filepath.Join(project, deepestDirectory), 0o700); err != nil {
				t.Fatal(err)
			}
			c := &Context{TB: t, Project: project, WorktreeDir: "/guest/wt"}
			if err := StepAssertWorktreeUnregisteredOnHost().Run(c); err != nil || !c.worktreeCleanupComplete {
				t.Errorf("unregistration = %v, cleanup complete = %v; want success", err, c.worktreeCleanupComplete)
			}
		})
	}
}

func TestStepRemoveWorktreeInGuestRunsTheGuestRemoval(t *testing.T) {
	t.Parallel()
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

func worktreeCleanupTestContext(t *testing.T, scriptTail string) (*Context, string) {
	t.Helper()
	project := t.TempDir()
	registration := filepath.Join(project, ".git", "worktrees", "wt")
	if err := os.MkdirAll(registration, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(registration, "gitdir"), []byte("/guest/wt/.git\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const guestWorktree = "/guest/wt"
	removalCommand := "git -C /workspace worktree remove --force " + shellQuote(guestWorktree)
	c := shellLoginContext(t, opencode2AgentName, removalCommand)
	c.Project = project
	c.WorktreeName = "journey-wt-cleanup"
	c.WorktreeDir = guestWorktree
	script, err := os.ReadFile(c.Binary)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.Binary, append(script, []byte(scriptTail)...), 0o700); err != nil {
		t.Fatal(err)
	}
	return c, registration
}

func TestWorktreeCleanupRemovesAndVerifiesRegistration(t *testing.T) {
	t.Parallel()
	registrationPath := filepath.Join(".git", "worktrees", "wt")
	c, registration := worktreeCleanupTestContext(t, "rm -rf "+shellQuote(registrationPath)+"\n")
	activeSession := worktreeLauncher(t, `created worktree "journey-wt-cleanup": /guest/wt`)
	waitForWorktreeReportLine(t, activeSession, worktreeCreated, "journey-wt-cleanup")
	c.WorktreeDir = ""
	originalDirectory := c.WorktreeDir
	c.Session = activeSession
	c.Clients = []*driver.Session{activeSession}
	cleanupRecorder := &journeyCleanupRecorder{TB: t}
	c.TB = cleanupRecorder
	var cleanup func()
	c.cleanupRegistrar = func(register func()) { cleanup = register }

	registerWorktreeCleanup(c)
	if cleanup == nil || !c.worktreeCleanupRegistered {
		t.Fatal("the worktree journey did not register its cleanup callback")
	}
	cleanup()
	if !c.worktreeCleanupComplete {
		t.Error("cleanup did not mark the worktree complete after the host registration disappeared")
	}
	if c.WorktreeDir != originalDirectory {
		t.Errorf("worktree directory after cleanup = %q, want the original %q", c.WorktreeDir, originalDirectory)
	}
	if c.Session != activeSession || len(c.Clients) != 1 || c.Clients[0] != activeSession {
		t.Errorf(
			"cleanup left active session %v and %d clients, want the original active session %p",
			c.Session,
			len(c.Clients),
			activeSession,
		)
	}
	if len(cleanupRecorder.logs) != 0 {
		t.Errorf("successful cleanup logs = %v, want none", cleanupRecorder.logs)
	}
	if len(cleanupRecorder.cleanups) != 0 {
		t.Errorf(
			"cleanup runner registered %d TB cleanups, want it to close its session directly",
			len(cleanupRecorder.cleanups),
		)
	}
	if _, err := os.Lstat(registration); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("host registration after cleanup: %v, want absent", err)
	}
	c.Binary = filepath.Join(t.TempDir(), "missing-launcher")
	cleanup()
	if len(cleanupRecorder.logs) != 0 {
		t.Errorf("repeat cleanup logged after completion: %v", cleanupRecorder.logs)
	}
	for _, closeSession := range cleanupRecorder.cleanups {
		closeSession()
	}
}

func TestWorktreeCleanupLogsFailuresWithoutMarkingComplete(t *testing.T) {
	t.Parallel()
	c, registration := worktreeCleanupTestContext(t, "exit 4\n")
	cleanupRecorder := &journeyCleanupRecorder{TB: t}
	c.TB = cleanupRecorder
	var cleanup func()
	c.cleanupRegistrar = func(register func()) { cleanup = register }

	registerWorktreeCleanup(c)
	if cleanup == nil {
		t.Fatal("the worktree journey did not register its cleanup callback")
	}
	cleanup()
	if c.worktreeCleanupComplete {
		t.Error("failed cleanup marked the worktree complete")
	}
	if len(cleanupRecorder.logs) < 2 ||
		!strings.Contains(strings.Join(cleanupRecorder.logs, "\n"), "remove worktree") ||
		!strings.Contains(strings.Join(cleanupRecorder.logs, "\n"), "verify worktree") {
		t.Errorf("cleanup logs = %v, want removal and host-verification failures", cleanupRecorder.logs)
	}
	if _, err := os.Stat(registration); err != nil {
		t.Errorf("registration after failed cleanup: %v, want it to remain", err)
	}
	if len(cleanupRecorder.cleanups) != 0 {
		t.Errorf(
			"cleanup runner registered %d TB cleanups, want it to close its session directly",
			len(cleanupRecorder.cleanups),
		)
	}
	for _, closeSession := range cleanupRecorder.cleanups {
		closeSession()
	}
}

func TestWorktreeCleanupStartFailureStillVerifiesHostRegistration(t *testing.T) {
	t.Parallel()
	c, registration := worktreeCleanupTestContext(t, "")
	c.Binary = filepath.Join(t.TempDir(), "missing-launcher")
	cleanupRecorder := &journeyLogRecorder{TB: t}
	c.TB = cleanupRecorder
	var cleanup func()
	c.cleanupRegistrar = func(register func()) { cleanup = register }

	registerWorktreeCleanup(c)
	if cleanup == nil {
		t.Fatal("the worktree journey did not register its cleanup callback")
	}
	cleanup()
	logs := strings.Join(cleanupRecorder.logs, "\n")
	if !strings.Contains(logs, "start cleanup shell") || !strings.Contains(logs, "verify worktree") {
		t.Errorf(
			"cleanup logs = %v, want the launcher start failure and continued host verification",
			cleanupRecorder.logs,
		)
	}
	if c.worktreeCleanupComplete {
		t.Error("cleanup marked the still-registered worktree complete")
	}
	if _, err := os.Stat(registration); err != nil {
		t.Errorf("registration after cleanup launcher start failure: %v, want it to remain", err)
	}
}

func TestWorktreeCleanupSkipsLogsWhenNoTestingTBIsAvailable(t *testing.T) {
	t.Parallel()
	t.Run("removal failure", func(t *testing.T) {
		t.Parallel()
		c, registration := worktreeCleanupTestContext(t, "exit 4\n")
		c.TB = nil

		cleanupWorktreeAfterJourney(c)
		if c.worktreeCleanupComplete {
			t.Error("failed removal marked the worktree complete")
		}
		if _, err := os.Stat(registration); err != nil {
			t.Errorf("registration after failed removal: %v, want it to remain", err)
		}
	})

	t.Run("verification failure", func(t *testing.T) {
		t.Parallel()
		c, registration := worktreeCleanupTestContext(t, "")
		c.TB = nil

		cleanupWorktreeAfterJourney(c)
		if c.worktreeCleanupComplete {
			t.Error("registered worktree was marked complete")
		}
		if _, err := os.Stat(registration); err != nil {
			t.Errorf("registration after verification failure: %v, want it to remain", err)
		}
	})
}

func worktreeCleanupDiscoveryContext(
	t *testing.T,
	listOutput, reportedDirectory, registrationPath string,
	listExitStatus int,
) *Context {
	t.Helper()
	const worktreeName = "journey-wt-cleanup"
	root := t.TempDir()
	binary := filepath.Join(root, "launcher")
	listCommand := worktreeListCommandForCleanup()
	removeCommand := "git -C /workspace worktree remove --force " + shellQuote(reportedDirectory)
	script := "#!/bin/sh\n" +
		"[ \"$1\" = shell ] || exit 91\n" +
		"printf 'dev@journey $ '\n" +
		"IFS= read -r command\n" +
		"if [ \"$command\" = " + shellQuote(listCommand+"; exit") + " ]; then\n" +
		"  printf '%s' " + shellQuote(listOutput) + "\n" +
		"  exit " + strconv.Itoa(listExitStatus) + "\n" +
		"elif [ \"$command\" = " + shellQuote(removeCommand+"; exit") + " ]; then\n" +
		"  rm -rf " + shellQuote(registrationPath) + "\n" +
		"else exit 92\nfi\n"
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return &Context{
		TB: t, Root: root, Home: t.TempDir(), Binary: binary, Agent: opencode2AgentName,
		WorktreeName: worktreeName,
	}
}

func TestWorktreeCleanupRecoversFromGuestWorktreeListWhenReportWasNotRecorded(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	registrationPath := filepath.Join(project, ".git", "worktrees", "wt")
	if err := os.MkdirAll(registrationPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(registrationPath, "gitdir"), []byte("/guest/wt/.git\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const worktreeName = "journey-wt-cleanup"
	reportedDirectory := "/guest/with spaces/it's;safe/" + worktreeName
	listOutput := "worktree /workspace\nHEAD 0123456789abcdef\n\nworktree " + strconv.Quote(
		reportedDirectory,
	) + "\nHEAD fedcba9876543210\n"
	c := worktreeCleanupDiscoveryContext(
		t,
		listOutput,
		reportedDirectory,
		registrationPath,
		0,
	)
	c.Project = project
	c.TB = &journeyLogRecorder{TB: t}
	var cleanup func()
	c.cleanupRegistrar = func(register func()) { cleanup = register }

	registerWorktreeCleanup(c)
	if cleanup == nil {
		t.Fatal("the worktree journey did not register its cleanup callback")
	}
	cleanup()
	if !c.worktreeCleanupComplete {
		t.Fatal("cleanup did not verify removal after recovering the path from git worktree list")
	}
	if _, err := os.Lstat(registrationPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("host registration after fallback cleanup: %v, want absent", err)
	}
}

func TestWorktreeCleanupLogsWhenNoPathCanBeDiscovered(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	registrationPath := filepath.Join(project, ".git", "worktrees", "wt")
	if err := os.MkdirAll(registrationPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(registrationPath, "gitdir"), []byte("/guest/wt/.git\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := worktreeCleanupDiscoveryContext(
		t,
		"worktree /guest/other\nHEAD 0123456789abcdef\n",
		"/guest/other",
		registrationPath,
		0,
	)
	c.Project = project
	cleanupRecorder := &journeyLogRecorder{TB: t}
	c.TB = cleanupRecorder
	var cleanup func()
	c.cleanupRegistrar = func(register func()) { cleanup = register }

	registerWorktreeCleanup(c)
	if cleanup == nil {
		t.Fatal("the worktree journey did not register its cleanup callback")
	}
	cleanup()
	if len(cleanupRecorder.logs) != 1 || !strings.Contains(cleanupRecorder.logs[0], "discover worktree directory") {
		t.Errorf("cleanup logs = %v, want a safe discovery failure", cleanupRecorder.logs)
	}
	if c.worktreeCleanupComplete {
		t.Error("cleanup marked an undiscovered worktree complete")
	}
	if _, err := os.Stat(registrationPath); err != nil {
		t.Errorf("registration after failed discovery: %v, want it to remain", err)
	}
}

func TestQueryWorktreeDirectoryForCleanupRejectsOverLimitOutput(t *testing.T) {
	t.Parallel()
	if worktreeListOutputMaxBytes != 16*1024 {
		t.Fatalf("worktree list output limit = %d, want 16 KiB", worktreeListOutputMaxBytes)
	}
	const worktreeName = "journey-wt-cleanup"
	for _, size := range []int{worktreeListOutputMaxBytes, worktreeListOutputMaxBytes + 1} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			t.Parallel()
			c := worktreeCleanupDiscoveryContext(
				t,
				strings.Repeat("x", size),
				"/guest/"+worktreeName,
				"",
				0,
			)
			c.Project = t.TempDir()
			_, err := queryWorktreeDirectoryForCleanup(c)
			if err == nil || !strings.Contains(
				err.Error(),
				fmt.Sprintf("worktree list output reached the %d-byte limit", worktreeListOutputMaxBytes),
			) {
				t.Errorf("worktree listing with %d bytes = %v, want a bounded-output refusal", size, err)
			}
		})
	}
}

func TestCheckCleanupListingCapturedRefusesATruncatedCapture(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name           string
		output         string
		outputComplete bool
		wantErr        string
	}{
		{name: "complete capture", output: "worktree /guest/wt\n", outputComplete: true},
		{name: "stalled drain", output: "worktree /guest/wt\n", wantErr: "did not finish draining"},
		{
			name: "output at the limit", output: strings.Repeat("x", worktreeListOutputMaxBytes),
			outputComplete: true, wantErr: "reached the",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			err := checkCleanupListingCaptured(test.output, test.outputComplete)
			if test.wantErr == "" && err != nil || test.wantErr != "" &&
				(err == nil || !strings.Contains(err.Error(), test.wantErr)) {
				t.Errorf("listing check = %v, want an error containing %q", err, test.wantErr)
			}
		})
	}
}

func TestWorktreeListOutputReachedLimitAtTheBoundary(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		size int
		want bool
	}{
		{name: "below limit", size: worktreeListOutputMaxBytes - 1},
		{name: "at limit", size: worktreeListOutputMaxBytes, want: true},
		{name: "above limit", size: worktreeListOutputMaxBytes + 1, want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := worktreeListOutputReachedLimit(strings.Repeat("x", test.size)); got != test.want {
				t.Errorf("output with %d bytes reached limit = %v, want %v", test.size, got, test.want)
			}
		})
	}
}

func TestQueryWorktreeDirectoryForCleanupRequiresANameBeforeLaunching(t *testing.T) {
	t.Parallel()
	context := &Context{
		Root: t.TempDir(), Home: t.TempDir(), Project: t.TempDir(),
		Binary: filepath.Join(t.TempDir(), "missing-launcher"), Agent: opencode2AgentName,
	}

	_, err := queryWorktreeDirectoryForCleanup(context)
	if err == nil || !strings.Contains(err.Error(), "no worktree name is available") {
		t.Errorf("cleanup discovery without a name = %v, want the missing-name error", err)
	}
}

func TestQueryWorktreeDirectoryForCleanupWrapsShellStartFailure(t *testing.T) {
	t.Parallel()
	context := &Context{
		Root: t.TempDir(), Home: t.TempDir(), Project: t.TempDir(),
		Binary: filepath.Join(t.TempDir(), "missing-launcher"), Agent: opencode2AgentName,
		WorktreeName: "journey-wt-cleanup",
	}

	_, err := queryWorktreeDirectoryForCleanup(context)
	if err == nil || !errors.Is(err, os.ErrNotExist) ||
		!strings.Contains(err.Error(), "list guest worktrees for cleanup") {
		t.Errorf("cleanup discovery start error = %v, want its wrapped shell-start failure", err)
	}
}

func TestWorktreeListCommandForCleanupUsesBoundedPorcelainOutput(t *testing.T) {
	t.Parallel()
	command := worktreeListCommandForCleanup()
	for _, expected := range []string{
		"tmp=$(mktemp)",
		"trap 'rm -f \"$tmp\"' EXIT",
		"git -C /workspace worktree list --porcelain",
		fmt.Sprintf("head -c %d \"$tmp\"", worktreeListOutputMaxBytes),
		"exit \"$git_status\"",
	} {
		if !strings.Contains(command, expected) {
			t.Errorf("worktree list command omits %q: %s", expected, command)
		}
	}
}

func TestWorktreeCleanupRefusesGuestListOutputWhenCommandFails(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	registrationPath := filepath.Join(project, ".git", "worktrees", "wt")
	if err := os.MkdirAll(registrationPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(registrationPath, "gitdir"), []byte("/guest/wt/.git\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const worktreeName = "journey-wt-cleanup"
	reportedDirectory := "/guest/" + worktreeName
	listOutput := "worktree " + strconv.Quote(reportedDirectory) + "\nHEAD 0123456789abcdef\n"
	c := worktreeCleanupDiscoveryContext(
		t,
		listOutput,
		reportedDirectory,
		registrationPath,
		7,
	)
	c.Project = project
	cleanupRecorder := &journeyLogRecorder{TB: t}
	c.TB = cleanupRecorder
	var cleanup func()
	c.cleanupRegistrar = func(register func()) { cleanup = register }

	registerWorktreeCleanup(c)
	if cleanup == nil {
		t.Fatal("the worktree journey did not register its cleanup callback")
	}
	cleanup()
	if c.worktreeCleanupComplete {
		t.Error("cleanup marked a failed worktree listing complete")
	}
	if len(cleanupRecorder.logs) != 1 ||
		!strings.Contains(cleanupRecorder.logs[0], "listing guest worktrees exited 7") {
		t.Errorf("cleanup logs = %v, want the git list failure", cleanupRecorder.logs)
	}
	if _, err := os.Stat(registrationPath); err != nil {
		t.Errorf("registration after failed git list: %v, want it to remain", err)
	}
}

func TestEnsureGitCheckoutReportsACheckoutItCannotCommitIn(t *testing.T) {
	t.Parallel()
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
	bareRepository, err := git.PlainInit(bare, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := ensureGitCheckout(bare); !errors.Is(err, git.ErrIsBareRepository) {
		t.Errorf("a bare repository: %v, want ErrIsBareRepository", err)
	}
	if _, err := os.Lstat(filepath.Join(bare, ".git")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a nested .git path after refusing the bare root: %v", err)
	}
	_, err = openCheckoutWorktree(bareRepository)
	if !errors.Is(err, git.ErrIsBareRepository) || errors.Unwrap(err) == nil ||
		!strings.Contains(err.Error(), "open the checkout's working tree") {
		t.Errorf("bare worktree error = %v, want the wrapped go-git error", err)
	}
}

func TestEnsureGitCheckoutRefusesBareRepositoryRoot(t *testing.T) {
	t.Parallel()
	bare := t.TempDir()
	if _, err := git.PlainInit(bare, true); err != nil {
		t.Fatal(err)
	}
	err := ensureGitCheckout(bare)
	if !errors.Is(err, git.ErrIsBareRepository) {
		t.Errorf("a bare repository: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(bare, ".git")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a nested .git path after refusing the bare root: %v", err)
	}
}

func TestOpenCheckoutWorktreeWrapsBareRepositoryError(t *testing.T) {
	t.Parallel()
	repository, err := git.PlainInit(t.TempDir(), true)
	if err != nil {
		t.Fatal(err)
	}
	_, err = openCheckoutWorktree(repository)
	if !errors.Is(err, git.ErrIsBareRepository) || errors.Unwrap(err) == nil ||
		!strings.Contains(err.Error(), "open the checkout's working tree") {
		t.Errorf("bare worktree error = %v, want the wrapped go-git error", err)
	}
}

func TestIsBareRepositoryRootRequiresFullLayout(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		head     string
		objects  string
		refs     string
		wantBare bool
	}{
		{name: "HEAD only", head: "file"},
		{name: "HEAD and objects", head: "file", objects: "directory"},
		{name: "HEAD and refs", head: "file", refs: "directory"},
		{name: "objects is not a directory", head: "file", objects: "file", refs: "directory"},
		{name: "refs is not a directory", head: "file", objects: "directory", refs: "file"},
		{name: "HEAD is not regular", head: "directory", objects: "directory", refs: "directory"},
		{name: "complete bare layout", head: "file", objects: "directory", refs: "directory", wantBare: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			project := t.TempDir()
			createEntry := func(name, kind string) {
				t.Helper()
				switch kind {
				case "":
					return
				case "file":
					if err := os.WriteFile(filepath.Join(project, name), nil, 0o600); err != nil {
						t.Fatal(err)
					}
				case "directory":
					if err := os.Mkdir(filepath.Join(project, name), 0o700); err != nil {
						t.Fatal(err)
					}
				default:
					t.Fatalf("unsupported entry kind %q", kind)
				}
			}
			createEntry("HEAD", test.head)
			createEntry("objects", test.objects)
			createEntry("refs", test.refs)
			root, err := os.OpenRoot(project)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = root.Close() })

			got, err := isBareRepositoryRoot(root)
			if err != nil || got != test.wantBare {
				t.Errorf("bare layout = %v (%v), want %v", got, err, test.wantBare)
			}
		})
	}
}

func TestIsBareRepositoryRootReturnsFalseWhenInspectionFails(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"HEAD", "objects", "refs"} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			project := t.TempDir()
			if err := os.WriteFile(filepath.Join(project, "HEAD"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			for _, directory := range []string{"objects", "refs"} {
				if err := os.Mkdir(filepath.Join(project, directory), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			root, err := os.OpenRoot(project)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = root.Close() })
			cause := errors.New("root inspection failed")
			lstat := func(root *os.Root, name string) (os.FileInfo, error) {
				if name == target {
					return nil, cause
				}
				return root.Lstat(name)
			}

			got, err := isBareRepositoryRootWithLstat(root, lstat)
			if got || !errors.Is(err, cause) {
				t.Errorf("bare root = %v, %v; want false and the inspection error", got, err)
			}
		})
	}
}

func TestEnsureGitCheckoutOpensACheckoutAnInterruptedJourneyExtended(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	if err := ensureGitCheckout(project); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(project, ".git", "config")
	config, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	extended := string(config) + "[extensions]\n\trelativeWorktrees = true\n"
	if err := os.WriteFile(configPath, []byte(extended), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ensureGitCheckout(project); err != nil {
		t.Errorf("a checkout left with the relativeWorktrees extension: %v, want it opened", err)
	}
	if reopened, _ := os.ReadFile(
		configPath,
	); strings.Contains(
		strings.ToLower(string(reopened)),
		"relativeworktrees",
	) {
		t.Error("the extension outlived the reopen")
	}

	if err := os.Remove(configPath); err != nil {
		t.Fatal(err)
	}
	if err := ensureGitCheckout(
		project,
	); err == nil ||
		!strings.Contains(err.Error(), "read the checkout's git config") {
		t.Errorf("a checkout without a git config: error = %v, want its read named", err)
	}
}
