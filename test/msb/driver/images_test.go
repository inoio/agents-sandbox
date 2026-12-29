package driver

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
)

// seedProjectDirs creates every project dir a smoke run builds an image in, so
// HarnessRunnerImageTags can resolve all of them.
func seedProjectDirs(t *testing.T, root string) {
	t.Helper()
	for _, pair := range SuiteProjectAgents() {
		if err := os.MkdirAll(ProjectDir(root, pair.Project), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func setUmaskForTest(t *testing.T, mask int) {
	t.Helper()
	previous := syscall.Umask(mask)
	t.Cleanup(func() { syscall.Umask(previous) })
}

// expectedTags lists the tags a smoke run builds, keyed by agent: each harness's
// project dir builds its own agent, and the docker-storage project builds
// opencode.
func expectedTags(t *testing.T, root string) map[string]string {
	t.Helper()
	want := map[string]string{}
	for _, name := range agent.Names() {
		want[name] = tagFor(t, ProjectDir(root, name), name)
	}
	want[DockerStorageProject] = tagFor(t, ProjectDir(root, DockerStorageProject), dockerStorageAgentName)
	return want
}

// TestSuiteProjectAgentsCoverEveryBuiltImage pins the one list the prebuild and
// cleanup share: every harness in its own project dir, plus the docker-enabled
// docker-storage pair.
func TestSuiteProjectAgentsCoverEveryBuiltImage(t *testing.T) {
	pairs := SuiteProjectAgents()
	if len(pairs) != len(agent.Names())+1 {
		t.Fatalf("pairs = %d, want one per harness plus docker-storage (%d)", len(pairs), len(agent.Names())+1)
	}
	for _, name := range agent.Names() {
		if !slices.Contains(pairs, ProjectAgent{Project: name, Agent: name}) {
			t.Errorf("missing pair for harness %s; got %v", name, pairs)
		}
	}
	if !slices.Contains(
		pairs,
		ProjectAgent{Project: DockerStorageProject, Agent: dockerStorageAgentName, Docker: true},
	) {
		t.Errorf("missing the docker-enabled docker-storage pair; got %v", pairs)
	}
	docker := 0
	for _, pair := range pairs {
		if pair.Docker {
			docker++
		}
	}
	if docker != 1 {
		t.Errorf("docker-enabled pairs = %d, want exactly 1", docker)
	}
}

func TestProjectDirWithinRootRejectsSymlinks(t *testing.T) {
	for _, name := range []string{"projects outside root", "projects inside root", "project"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			outside := t.TempDir()
			target := outside
			switch name {
			case "projects outside root", "projects inside root":
				if name == "projects inside root" {
					target = filepath.Join(root, "other-projects")
					if err := os.Mkdir(target, 0o750); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Symlink(target, filepath.Join(root, projectsDirName)); err != nil {
					t.Fatal(err)
				}
			case "project":
				if err := os.Mkdir(filepath.Join(root, projectsDirName), 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, ProjectDir(root, "runner")); err != nil {
					t.Fatal(err)
				}
			}

			if _, err := projectWithinRoot(root, "runner", true); err == nil {
				t.Fatal("project path with a symlink was accepted")
			}
			if _, err := os.Stat(filepath.Join(target, "runner")); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("symlink target changed (stat error %v)", err)
			}
		})
	}
}

func TestProjectDirWithinRootRejectsRepositories(t *testing.T) {
	for _, name := range []string{
		"projects directory", "bare projects directory", "linked project gitdir", "symlinked project gitdir", "malformed git entry",
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			projects := filepath.Join(root, projectsDirName)
			if err := os.MkdirAll(projects, 0o750); err != nil {
				t.Fatal(err)
			}
			switch name {
			case "projects directory":
				if err := os.MkdirAll(filepath.Join(projects, ".git"), 0o750); err != nil {
					t.Fatal(err)
				}
			case "bare projects directory":
				if err := os.WriteFile(
					filepath.Join(projects, "config"),
					[]byte("[core]\n\tbare = true\n"),
					0o600,
				); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(
					filepath.Join(projects, "HEAD"),
					[]byte("ref: refs/heads/main\n"),
					0o600,
				); err != nil {
					t.Fatal(err)
				}
			case "linked project gitdir", "symlinked project gitdir":
				outsideGitDir := filepath.Join(t.TempDir(), ".git")
				if err := os.Mkdir(outsideGitDir, 0o750); err != nil {
					t.Fatal(err)
				}
				project := ProjectDir(root, "runner")
				if err := os.Mkdir(project, 0o750); err != nil {
					t.Fatal(err)
				}
				gitEntry := filepath.Join(project, ".git")
				if name == "symlinked project gitdir" {
					if err := os.Symlink(outsideGitDir, gitEntry); err != nil {
						t.Fatal(err)
					}
				} else if err := os.WriteFile(gitEntry, []byte("gitdir: "+outsideGitDir+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "malformed git entry":
				repositoryDir := ProjectDir(root, "runner")
				if err := os.MkdirAll(repositoryDir, 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(repositoryDir, ".git"),
					[]byte("not a gitdir\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			if _, err := projectWithinRoot(root, "runner", true); err == nil {
				t.Fatal("project path inside a Git repository was accepted")
			} else if name != "malformed git entry" && !strings.Contains(err.Error(), "inside a Git repository") {
				t.Errorf("error = %v, want the repository refusal", err)
			}
			if name == "projects directory" || name == "bare projects directory" {
				if _, err := os.Stat(ProjectDir(root, "runner")); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("project directory was created below a repository before rejection (stat error %v)", err)
				}
			}
		})
	}
}

func TestProjectWithinRootAcceptsAProjectThatIsItsOwnCheckout(t *testing.T) {
	root := t.TempDir()
	project := ProjectDir(root, "runner")
	if err := os.MkdirAll(filepath.Join(project, ".git"), 0o750); err != nil {
		t.Fatal(err)
	}

	got, err := projectWithinRoot(root, "runner", false)
	if err != nil {
		t.Fatalf("projectWithinRoot: %v", err)
	}
	resolvedProject, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	if got.Identity.WorktreeRoot != resolvedProject {
		t.Errorf("worktree root = %q, want the project itself %q", got.Identity.WorktreeRoot, resolvedProject)
	}
}

func TestProjectDirWithinRootRejectsASuiteRootInsideARepository(t *testing.T) {
	repository := t.TempDir()
	if err := os.Mkdir(filepath.Join(repository, ".git"), 0o750); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(repository, "suite")
	if err := os.Mkdir(root, 0o750); err != nil {
		t.Fatal(err)
	}

	if _, err := projectWithinRoot(root, "runner", true); err == nil ||
		!strings.Contains(err.Error(), "inside a Git repository") {
		t.Fatalf("projectDirWithinRoot error = %v, want suite root refused as a repository", err)
	}
	if _, err := os.Stat(filepath.Join(root, projectsDirName)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("projects directory was created below a repository before rejection (stat error %v)", err)
	}
}

func TestProjectDirWithinRootIsIdempotentAndCreatesPrivateDirectories(t *testing.T) {
	root := t.TempDir()
	setUmaskForTest(t, 0)

	first, err := projectWithinRoot(root, "runner", true)
	if err != nil {
		t.Fatalf("first projectWithinRoot: %v", err)
	}
	second, err := projectWithinRoot(root, "runner", true)
	if err != nil {
		t.Fatalf("second projectWithinRoot: %v", err)
	}
	if second.Dir != first.Dir {
		t.Errorf("projectWithinRoot paths = %q and %q, want the same path", first.Dir, second.Dir)
	}
	identity, err := git.ResolveIdentity(first.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(identity, first.Identity); diff != "" {
		t.Errorf(
			"projectWithinRoot identity = %+v, want the launcher's %+v (-want +got):\n%s",
			first.Identity,
			identity,
			diff,
		)
	}

	for _, dir := range []string{filepath.Join(root, projectsDirName), first.Dir} {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("stat %s: %v", dir, err)
		}
		if got := info.Mode().Perm(); got != 0o750 {
			t.Errorf("directory mode for %s = %#o, want %#o", dir, got, fs.FileMode(0o750))
		}
	}
}

func TestOpenProjectsDirectoryPreservesMissingDirectoryCause(t *testing.T) {
	_, err := openProjectsDirectory(t.TempDir(), false)
	if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "inspect projects directory") {
		t.Errorf("openProjectsDirectory error = %v, want a wrapped missing-projects error", err)
	}
}

func TestOpenProjectsDirectoryReportsACreateFailure(t *testing.T) {
	root := t.TempDir()
	lockDirectoryForTest(t, root, 0o500)

	_, err := openProjectsDirectory(root, true)
	if !errors.Is(err, fs.ErrPermission) || !strings.Contains(err.Error(), "create projects directory") {
		t.Errorf("openProjectsDirectory error = %v, want the wrapped create failure", err)
	}
}

func TestOpenProjectsDirectoryRejectsASymlinkToADirectoryInsideTheRoot(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "real"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(root, projectsDirName)); err != nil {
		t.Fatal(err)
	}

	_, err := openProjectsDirectory(root, false)
	if err == nil || !strings.Contains(err.Error(), "is not a real directory") {
		t.Errorf("openProjectsDirectory error = %v, want the symlinked projects path refused", err)
	}
}

func TestOpenProjectsDirectoryReportsAnUnopenableDirectory(t *testing.T) {
	root := t.TempDir()
	projects := filepath.Join(root, projectsDirName)
	if err := os.Mkdir(projects, 0o750); err != nil {
		t.Fatal(err)
	}
	lockDirectoryForTest(t, projects, 0o000)

	_, err := openProjectsDirectory(root, false)
	if !errors.Is(err, fs.ErrPermission) || !strings.Contains(err.Error(), "open projects directory") {
		t.Errorf("openProjectsDirectory error = %v, want the wrapped open failure", err)
	}
}

func TestEnsureProjectDirectoryReportsACreateFailure(t *testing.T) {
	projects := t.TempDir()
	projectsRoot, err := os.OpenRoot(projects)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = projectsRoot.Close() })
	lockDirectoryForTest(t, projects, 0o500)

	err = ensureProjectDirectory(projectsRoot, "runner", true)
	if !errors.Is(err, fs.ErrPermission) || !strings.Contains(err.Error(), "create project directory") {
		t.Errorf("ensureProjectDirectory error = %v, want the wrapped create failure", err)
	}
}

// lockDirectoryForTest sets dir's mode for the test and restores it afterwards,
// skipping as root, whom directory modes do not restrict.
func lockDirectoryForTest(t *testing.T, dir string, mode fs.FileMode) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("running as root: directory modes do not restrict access")
	}
	if err := os.Chmod(dir, mode); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
}

func TestEnsureProjectDirectoryPreservesMissingDirectoryCause(t *testing.T) {
	projectsRoot, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = projectsRoot.Close() })

	err = ensureProjectDirectory(projectsRoot, "runner", false)
	if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "inspect project directory") {
		t.Errorf("ensureProjectDirectory error = %v, want a wrapped missing-project error", err)
	}
}

func TestRequireNonRepositoryDirectoryPreservesPathResolutionFailure(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	err := requireNonRepositoryDirectory(missing, "suite project directory")
	if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "resolve suite project directory identity") {
		t.Errorf("requireNonRepositoryDirectory error = %v, want the missing-path cause preserved", err)
	}
}

func TestRequireNonRepositoryDirectoryPreservesGitDirectoryResolutionFailure(t *testing.T) {
	project := t.TempDir()
	gitPointer := "gitdir: " + filepath.Join(t.TempDir(), "missing.git") + "\n"
	if err := os.WriteFile(filepath.Join(project, ".git"), []byte(gitPointer), 0o600); err != nil {
		t.Fatal(err)
	}

	err := requireNonRepositoryDirectory(project, "suite project directory")
	if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "resolve suite project directory identity") {
		t.Errorf("requireNonRepositoryDirectory error = %v, want the missing git-dir cause preserved", err)
	}
}

func TestProjectDirWithinRootRejectsInvalidNames(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"", ".", "..", "../outside", "nested/project", filepath.Join(root, "absolute")} {
		t.Run(name, func(t *testing.T) {
			if _, err := projectWithinRoot(root, name, true); err == nil {
				t.Errorf("projectDirWithinRoot accepted invalid project name %q", name)
			}
		})
	}
	if _, err := os.Stat(filepath.Join(root, projectsDirName)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("invalid project names created the suite projects directory (stat error %v)", err)
	}
}

func TestValidateProjectName(t *testing.T) {
	for name, wantErr := range map[string]bool{
		"runner":      false,
		"":            true,
		".":           true,
		"..":          true,
		"nested/name": true,
		"/absolute":   true,
	} {
		err := validateProjectName(name)
		if (err != nil) != wantErr {
			t.Errorf("validateProjectName(%q) error = %v, wantErr %t", name, err, wantErr)
		}
	}
}

func TestProjectDirWithinRootRejectsFilesystemFiles(t *testing.T) {
	for _, name := range []string{"suite root missing", "projects path is a file", "project path is a file"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			projectName := "runner"
			switch name {
			case "suite root missing":
				root = filepath.Join(root, "missing")
			case "projects path is a file":
				if err := os.WriteFile(filepath.Join(root, projectsDirName), []byte("file"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "project path is a file":
				if err := os.Mkdir(filepath.Join(root, projectsDirName), 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(ProjectDir(root, projectName), []byte("file"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := projectWithinRoot(root, projectName, true); err == nil {
				t.Fatal("projectDirWithinRoot accepted a file where a directory is required")
			}
		})
	}
}

func tagFor(t *testing.T, dir, agentName string) string {
	t.Helper()
	identity, err := git.ResolveIdentity(dir)
	if err != nil {
		t.Fatalf("ResolveIdentity(%q): %v", dir, err)
	}
	return naming.DockerImageRef(identity.CheckoutSlug, agentName)
}

func TestHarnessRunnerImageTagsCoverEveryProject(t *testing.T) {
	root := t.TempDir()
	seedProjectDirs(t, root)
	got, err := HarnessRunnerImageTags(root)
	if err != nil {
		t.Fatalf("HarnessRunnerImageTags: %v", err)
	}
	want := expectedTags(t, root)
	if len(got) != len(want) {
		t.Fatalf("tags = %v, want %d (one per project)", got, len(want))
	}
	seen := map[string]bool{}
	for _, tag := range got {
		seen[tag] = true
	}
	for _, tag := range want {
		if !seen[tag] {
			t.Errorf("missing tag %q; got %v", tag, got)
		}
	}
}

func TestRunnerImageTagMatchesTheProjectIdentity(t *testing.T) {
	root := t.TempDir()
	if _, err := projectWithinRoot(root, "docker", true); err != nil {
		t.Fatal(err)
	}
	want := tagFor(t, ProjectDir(root, "docker"), "opencode2")
	got, err := RunnerImageTag(root, "docker", "opencode2")
	if err != nil {
		t.Fatalf("RunnerImageTag: %v", err)
	}
	if got != want {
		t.Errorf("RunnerImageTag() = %q, want %q", got, want)
	}
}

func TestHarnessRunnerImageTagsArePathScoped(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	seedProjectDirs(t, first)
	seedProjectDirs(t, second)
	firstTags, err := HarnessRunnerImageTags(first)
	if err != nil {
		t.Fatal(err)
	}
	secondTags, err := HarnessRunnerImageTags(second)
	if err != nil {
		t.Fatal(err)
	}
	for _, tag := range firstTags {
		if slices.Contains(secondTags, tag) {
			t.Errorf("two roots share the tag %q; a cold run would untag a cached one", tag)
		}
	}
}

// TestHarnessRunnerImageTagsSkipsUnresolvableProject pins the spec's failure
// mode: a project dir missing (a prebuild that failed before creating it) skips
// only that tag, so the tags that were built are still returned for cleanup.
// The missing dir is the first project, so a walk that stops on the skip is
// observable as the later tags going missing too.
func TestHarnessRunnerImageTagsSkipsUnresolvableProject(t *testing.T) {
	root := t.TempDir()
	seedProjectDirs(t, root)
	missing := agent.Names()[0]
	if err := os.RemoveAll(ProjectDir(root, missing)); err != nil {
		t.Fatal(err)
	}
	got, err := HarnessRunnerImageTags(root)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("err = %v, want it wrapping fs.ErrNotExist for the missing project dir", err)
	}
	if len(got) != len(agent.Names()) {
		t.Fatalf("tags = %d, want the resolvable projects only (%d)", len(got), len(agent.Names()))
	}
	for _, name := range agent.Names() {
		if name == missing {
			continue
		}
		if !slices.Contains(got, tagFor(t, ProjectDir(root, name), name)) {
			t.Errorf("missing tag for the resolvable project %s", name)
		}
	}
	dockerTag := tagFor(t, ProjectDir(root, DockerStorageProject), dockerStorageAgentName)
	if !slices.Contains(got, dockerTag) {
		t.Errorf("missing the docker-storage tag %q after a skip; got %v", dockerTag, got)
	}
}

func TestRunnerImageTagsRejectsSymlinkedProject(t *testing.T) {
	root := t.TempDir()
	projects := filepath.Join(root, projectsDirName)
	if err := os.Mkdir(projects, 0o750); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, ProjectDir(root, "linked-project")); err != nil {
		t.Fatal(err)
	}

	tags, err := runnerImageTags(root, []ProjectAgent{{Project: "linked-project", Agent: "opencode2"}})
	if err == nil {
		t.Fatal("runnerImageTags accepted a project symlink")
	}
	if len(tags) != 0 {
		t.Errorf("tags = %v, want none for a project symlink", tags)
	}
}

func TestRunnerImageTagsRejectsProjectsInsideARepository(t *testing.T) {
	root := t.TempDir()
	projects := filepath.Join(root, projectsDirName)
	if err := os.MkdirAll(filepath.Join(projects, ".git"), 0o750); err != nil {
		t.Fatal(err)
	}

	tags, err := runnerImageTags(root, []ProjectAgent{{Project: "project", Agent: "opencode2"}})
	if err == nil {
		t.Fatal("runnerImageTags accepted projects inside a Git repository")
	}
	if len(tags) != 0 {
		t.Errorf("tags = %v, want none for projects inside a Git repository", tags)
	}
}

func TestHarnessRunnerImageTagsAllMissing(t *testing.T) {
	tags, err := HarnessRunnerImageTags(t.TempDir())
	if err == nil {
		t.Error("no project dirs = nil error, want every skipped dir reported")
	}
	if len(tags) != 0 {
		t.Errorf("tags = %v, want none when no project dir resolves", tags)
	}
}

func TestCleanupRunnerImageTagsUsesCapturedTagAfterGitDirectoryChanges(t *testing.T) {
	root := t.TempDir()
	projectDir := ProjectDir(root, "captured-image")
	if err := os.MkdirAll(projectDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if _, err := gogit.PlainInit(projectDir, false); err != nil {
		t.Fatal(err)
	}
	capturedTag, err := RunnerImageTagForProject(projectDir, "opencode")
	if err != nil {
		t.Fatal(err)
	}
	if want := tagFor(t, projectDir, "opencode"); capturedTag != want {
		t.Fatalf("captured tag = %q, want %q", capturedTag, want)
	}
	if err := os.RemoveAll(filepath.Join(projectDir, ".git")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(projectDir, ".git-alt"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, ".git"), []byte("gitdir: .git-alt\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	changedTag, err := RunnerImageTagForProject(projectDir, "opencode")
	if err != nil {
		t.Fatal(err)
	}
	if changedTag == capturedTag {
		t.Fatalf("fixture retained tag %q after Git directory changed to %q", capturedTag, changedTag)
	}

	var removedTags []string
	originalRemoveDockerImage := removeDockerImage
	t.Cleanup(func() { removeDockerImage = originalRemoveDockerImage })
	removeDockerImage = func(_ []string, tag string) ([]byte, error) {
		removedTags = append(removedTags, tag)
		return nil, nil
	}
	CleanupRunnerImageTags(&recordingTB{TB: t}, root, []string{capturedTag})
	if diff := cmp.Diff([]string{capturedTag}, removedTags); diff != "" {
		t.Errorf("removed tags (-want +got):\n%s", diff)
	}
}

// recordingTB captures the diagnostics CleanupRunnerImages emits. Embedding
// testing.TB satisfies its private method; Logf is the recorded call.
type recordingTB struct {
	testing.TB

	logs []string
}

func (r *recordingTB) Logf(format string, args ...any) {
	r.logs = append(r.logs, fmt.Sprintf(format, args...))
}

// TestRunnerImageRemoveTimeoutIsThirtySeconds pins the literal bound: a
// one-second change is not observable through a docker stub that answers at
// once, so assert the value itself.
func TestRunnerImageRemoveTimeoutIsThirtySeconds(t *testing.T) {
	if runnerImageRemoveTimeout != 30*time.Second {
		t.Errorf("runnerImageRemoveTimeout = %v, want 30s", runnerImageRemoveTimeout)
	}
}

func TestCleanupRunnerImagesIsBestEffort(t *testing.T) {
	root := t.TempDir()
	seedProjectDirs(t, root)
	var removed []string
	restore := removeDockerImage
	t.Cleanup(func() { removeDockerImage = restore })
	removeDockerImage = func(_ []string, tag string) ([]byte, error) {
		removed = append(removed, tag)
		if len(removed) == 1 {
			return []byte("boom"), fmt.Errorf("docker rmi failed")
		}
		return nil, nil
	}
	recorder := &recordingTB{TB: t}
	CleanupRunnerImages(recorder, root) // must not fail the test or stop after the first error
	if len(removed) != len(agent.Names())+1 {
		t.Errorf("attempted %d removals, want one per project (%d)", len(removed), len(agent.Names())+1)
	}
	if len(recorder.logs) != 1 {
		t.Fatalf("logs = %q, want exactly the failed removal", recorder.logs)
	}
	if log := recorder.logs[0]; !strings.Contains(log, removed[0]) || !strings.Contains(log, "boom") {
		t.Errorf("log = %q, want the failed tag %q and docker's output", log, removed[0])
	}
}

// TestCleanupRunnerImagesRemovesNothingWithoutProjectDirs pins the derive-failure
// path: when no tag can be derived, cleanup logs and removes nothing.
func TestCleanupRunnerImagesRemovesNothingWithoutProjectDirs(t *testing.T) {
	calls := 0
	restore := removeDockerImage
	t.Cleanup(func() { removeDockerImage = restore })
	removeDockerImage = func(_ []string, _ string) ([]byte, error) {
		calls++
		return nil, nil
	}
	recorder := &recordingTB{TB: t}
	CleanupRunnerImages(recorder, t.TempDir())
	if calls != 0 {
		t.Errorf("removals attempted = %d, want 0 when no tag can be derived", calls)
	}
	if len(recorder.logs) != 1 || !strings.Contains(recorder.logs[0], "could not be derived") {
		t.Errorf("logs = %q, want one report of the underived tags", recorder.logs)
	}
}

// TestRemoveDockerImagePreservesParentLayers pins the concrete docker command:
// removing a runner tag must not delete the classic builder's untagged parent
// images, which are its layer cache (the repo's removeTestImage rule).
func TestRemoveDockerImagePreservesParentLayers(t *testing.T) {
	stubDir := t.TempDir()
	logPath := filepath.Join(stubDir, "docker.log")
	stub := filepath.Join(stubDir, "docker")
	// The absolute shebang needs no PATH entry; exec.Command resolves `docker`
	// through the process PATH, so the stub dir must be the PATH.
	if err := os.WriteFile(
		stub,
		[]byte("#!/bin/bash\nprintf '%s\\n' \"$*\" >\"$DOCKER_STUB_LOG\"\n"),
		0o755,
	); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", stubDir)
	env := []string{"DOCKER_STUB_LOG=" + logPath}
	tag := "agents-sandbox/runner-stub-aaaaaaaaaaaaaa:opencode-latest"
	if _, err := removeDockerImage(env, tag); err != nil {
		t.Fatalf("removeDockerImage: %v", err)
	}
	got, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if want := "rmi --no-prune " + tag + "\n"; string(got) != want {
		t.Errorf("docker argv = %q, want %q", string(got), want)
	}
}
