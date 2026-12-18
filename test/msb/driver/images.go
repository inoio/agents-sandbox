package driver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
)

// projectsDirName is the suite root's subdirectory holding one throwaway project
// dir per harness.
const projectsDirName = "projects"

// DockerStorageProject is the throwaway project directory the docker-storage
// subtest runs from; it builds the opencode agent.
const DockerStorageProject = "docker-storage"

// ProjectDir is the throwaway project directory a harness runs in. It fixes the
// project slug the runner image is keyed by, so the prebuild's image matches the
// one the subtest's `run` loads.
func ProjectDir(root, name string) string {
	return filepath.Join(root, projectsDirName, name)
}

// suiteProject is a validated project directory under the suite root and the
// checkout identity the launcher derives for it.
type suiteProject struct {
	Dir      string
	Identity git.Identity
}

// runnerImageTag is the runner-image tag the launcher builds for the project
// and agentName.
func (project suiteProject) runnerImageTag(agentName string) string {
	return naming.DockerImageRef(project.Identity.CheckoutSlug, agentName)
}

func projectWithinRoot(root, name string, create bool) (suiteProject, error) {
	if err := validateProjectName(name); err != nil {
		return suiteProject{}, err
	}
	if err := validateSuiteRootOutsideCheckout(root); err != nil {
		return suiteProject{}, err
	}
	projectsRoot, err := openProjectsDirectory(root, create)
	if err != nil {
		return suiteProject{}, err
	}
	defer func() { _ = projectsRoot.Close() }()
	projectsPath := filepath.Join(root, projectsDirName)
	if err = requireNonRepositoryDirectory(projectsPath, "suite projects directory"); err != nil {
		return suiteProject{}, err
	}
	if err = ensureProjectDirectory(projectsRoot, name, create); err != nil {
		return suiteProject{}, err
	}
	projectDir := ProjectDir(root, name)
	identity, err := requireOwnProjectIdentity(projectDir)
	if err != nil {
		return suiteProject{}, err
	}
	return suiteProject{Dir: projectDir, Identity: identity}, nil
}

// requireOwnProjectIdentity returns the checkout identity of a project dir below
// a verified non-Git projects directory. The project is either outside any
// repository or the root of its own checkout with a real .git directory, so
// its identity never comes from an enclosing, linked, or bare repository.
func requireOwnProjectIdentity(projectDir string) (git.Identity, error) {
	const description = "suite project directory"
	identity, err := resolveSuiteDirectoryIdentity(projectDir, description)
	// gomutants:disable-next-line EXPRESSION_REMOVE reason="resolveSuiteDirectoryIdentity fails only with an empty WorktreeRoot, so the second operand returns the error too"
	if err != nil || identity.WorktreeRoot == "" {
		return identity, err
	}
	gitEntry, err := os.Lstat(filepath.Join(identity.BindRoot, ".git"))
	// gomutants:disable-next-line BRANCH_IF reason="the resolver just found this .git entry, so only a concurrent removal fails here"
	if err != nil {
		return git.Identity{}, fmt.Errorf("inspect %s Git entry for %s: %w", description, projectDir, err)
	}
	if !gitEntry.IsDir() {
		return git.Identity{}, fmt.Errorf("%s %s is inside a Git repository it does not own", description, projectDir)
	}
	return identity, nil
}

func validateProjectName(name string) error {
	if name == "." || name == ".." || filepath.Base(name) != name {
		return fmt.Errorf("project name %q is not a local directory name", name)
	}
	return nil
}

func openProjectsDirectory(root string, create bool) (*os.Root, error) {
	rootDirectory, err := os.OpenRoot(root)
	if err != nil {
		return nil, fmt.Errorf("open suite root %s: %w", root, err)
	}
	defer func() { _ = rootDirectory.Close() }()
	if create {
		if mkdirErr := rootDirectory.Mkdir(
			projectsDirName,
			0o750,
		); mkdirErr != nil &&
			!errors.Is(mkdirErr, os.ErrExist) {
			return nil, fmt.Errorf("create projects directory: %w", mkdirErr)
		}
	}
	projectsInfo, err := rootDirectory.Lstat(projectsDirName)
	if err != nil {
		return nil, fmt.Errorf("inspect projects directory: %w", err)
	}
	if !projectsInfo.IsDir() {
		return nil, fmt.Errorf("suite projects path %q is not a real directory", projectsDirName)
	}
	projectsRoot, err := rootDirectory.OpenRoot(projectsDirName)
	if err != nil {
		return nil, fmt.Errorf("open projects directory: %w", err)
	}
	return projectsRoot, nil
}

func ensureProjectDirectory(projectsRoot *os.Root, name string, create bool) error {
	if create {
		if mkdirErr := projectsRoot.Mkdir(name, 0o750); mkdirErr != nil && !errors.Is(mkdirErr, os.ErrExist) {
			return fmt.Errorf("create project directory %q: %w", name, mkdirErr)
		}
	}
	projectInfo, err := projectsRoot.Lstat(name)
	if err != nil {
		return fmt.Errorf("inspect project directory %q: %w", name, err)
	}
	if !projectInfo.IsDir() {
		return fmt.Errorf("project path %q is not a real directory", name)
	}
	return nil
}

// requireNonRepositoryDirectory requires that dir is neither inside a Git
// repository nor below unresolved Git metadata.
func requireNonRepositoryDirectory(dir, description string) error {
	identity, err := resolveSuiteDirectoryIdentity(dir, description)
	if err != nil {
		return err
	}
	if identity.WorktreeRoot != "" {
		return fmt.Errorf("%s %s is inside a Git repository", description, dir)
	}
	return nil
}

// resolveSuiteDirectoryIdentity returns dir's checkout identity. Outside a
// repository it also refuses Git metadata the resolver did not recognize, in dir
// or any ancestor.
func resolveSuiteDirectoryIdentity(dir, description string) (git.Identity, error) {
	identity, err := git.ResolveIdentity(dir)
	if err != nil {
		return git.Identity{}, fmt.Errorf("resolve %s identity for %s: %w", description, dir, err)
	}
	if identity.WorktreeRoot != "" {
		return identity, nil
	}
	return identity, rejectGitMetadata(identity.BindRoot, func(metadataDirectory string) error {
		return fmt.Errorf("%s %s has unresolved Git metadata at %s", description, dir, metadataDirectory)
	})
}

// ProjectAgent is one project dir and the agent its runner image is built for.
// Docker marks the image built with `--docker` (a docker-enabled VM).
type ProjectAgent struct {
	Project string
	Agent   string
	Docker  bool
}

// SuiteProjectAgents lists the runner images the suite builds: every registered
// harness in its own project dir, plus the docker-storage project's
// docker-enabled opencode image. It is the single source the prebuild and the
// cleanup both read, so they cannot drift.
func SuiteProjectAgents() []ProjectAgent {
	names := agent.Names()
	var pairs []ProjectAgent
	for _, name := range names {
		pairs = append(pairs, ProjectAgent{Project: name, Agent: name, Docker: false})
	}
	return append(pairs, ProjectAgent{Project: DockerStorageProject, Agent: dockerStorageAgentName, Docker: true})
}

// HarnessRunnerImageTags returns the Docker runner-image tags the suite built,
// deriving each project's slug the way the launcher does so no tag is guessed.
// A project dir that does not resolve (a prebuild that failed before creating
// it) skips only that tag: the resolvable tags come back with the skips joined
// into the error, so a partway-failed run still cleans the images it built.
func HarnessRunnerImageTags(root string) ([]string, error) {
	return runnerImageTags(root, SuiteProjectAgents())
}

// RunnerImageTagForProject derives the runner-image tag from a project's
// checkout identity and the agent built for it.
func RunnerImageTagForProject(projectDir, agentName string) (string, error) {
	identity, err := git.ResolveIdentity(projectDir)
	if err != nil {
		return "", fmt.Errorf("resolve identity for %s: %w", projectDir, err)
	}
	return naming.DockerImageRef(identity.CheckoutSlug, agentName), nil
}

// runnerImageTags derives the runner-image tag of each pair's project dir.
func runnerImageTags(root string, pairs []ProjectAgent) ([]string, error) {
	tags := make([]string, 0, len(pairs))
	var failures []error
	for _, pair := range pairs {
		tag, err := RunnerImageTag(root, pair.Project, pair.Agent)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		tags = append(tags, tag)
	}
	return tags, errors.Join(failures...)
}

// RunnerImageTag returns the runner-image tag BuildProjectImage or a prebuild
// uses for project and agent.
func RunnerImageTag(root, project, agentName string) (string, error) {
	suiteProject, err := projectWithinRoot(root, project, false)
	if err != nil {
		return "", fmt.Errorf("resolve project directory for %s: %w", project, err)
	}
	return suiteProject.runnerImageTag(agentName), nil
}

// runnerImageRemoveTimeout bounds one docker rmi so a wedged daemon cannot hang
// cleanup.
const runnerImageRemoveTimeout = 30 * time.Second

// removeDockerImage is the seam CleanupRunnerImages removes a tag through; a
// test replaces it to assert the attempt set without a docker daemon.
var removeDockerImage = func(env []string, tag string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), runnerImageRemoveTimeout)
	defer cancel()
	//testenv:allow the smoke suite removes real runner images
	cmd := exec.CommandContext(ctx, "docker", "rmi", "--no-prune", tag)
	cmd.Env = env
	return cmd.CombinedOutput()
}

// CleanupRunnerImages best-effort removes the runner-image tags a fresh smoke
// run built, so a cold run leaves no docker residue. A tag that cannot be
// removed (absent, or a docker failure) is logged, never fatal: cleanup must not
// mask a test result.
func CleanupRunnerImages(tb TB, root string) {
	// gomutants:disable-next-line STATEMENT_REMOVE reason="Helper only shifts the location a cleanup log reports; no behaviour depends on it"
	tb.Helper()
	CleanupRunnerImagesFor(tb, root, SuiteProjectAgents())
}

// CleanupRunnerImagesFor removes the runner images of pairs, the set a suite
// prebuilt with PrebuildImagesFor.
func CleanupRunnerImagesFor(tb TB, root string, pairs []ProjectAgent) {
	// gomutants:disable-next-line STATEMENT_REMOVE reason="Helper only shifts the location a cleanup log reports; no behaviour depends on it"
	tb.Helper()

	tags, err := runnerImageTags(root, pairs)
	if err != nil {
		tb.Logf("cleanup: some runner image tags could not be derived: %v", err)
	}
	CleanupRunnerImageTags(tb, root, tags)
}

// CleanupRunnerImageTags best-effort removes captured runner-image tags without
// rereading project identities.
func CleanupRunnerImageTags(tb TB, root string, tags []string) {
	//testenv:allow cleanup builds the isolated env from the suite's own
	env := IsolatedEnv(root, root, os.Environ())
	for _, tag := range tags {
		if out, err := removeDockerImage(env, tag); err != nil {
			tb.Logf("cleanup: remove runner image %s: %v\n%s", tag, err, out)
		}
	}
}
