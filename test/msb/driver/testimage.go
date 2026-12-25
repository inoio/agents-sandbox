package driver

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/projecttrust"
)

// TestImageLabelKey marks every runner image the suites build, so test residue
// can be identified and removed by label instead of by tag.
const TestImageLabelKey = "org.agents-sandbox.testing"

// TestImageLabelValue is the marker value the suites write.
const TestImageLabelValue = "true"

// launcherStateDirName is the per-tool directory under XDG_STATE_HOME, matching
// configpaths.UserStateDir for the suite's isolated environment.
const launcherStateDirName = "agents-sandbox"

// testProjectDockerfile extends the managed base with the marker label. It
// references the managed base so the render uses the same base it would
// without a project Dockerfile, and the label lands in the final runner stage.
var testProjectDockerfile = []byte(
	"FROM agents-sandbox/runner-base\nLABEL " + TestImageLabelKey + "=" + TestImageLabelValue + "\n",
)

// writeTestProjectDockerfile writes the suite's marker Dockerfile into
// projectDir.
func writeTestProjectDockerfile(projectDir string) error {
	return writeProjectDockerfile(projectDir, testProjectDockerfile)
}

// writeProjectDockerfile writes content as projectDir's project Dockerfile. A
// complete fixture left by an earlier run is accepted and reused; any other
// file at the path (a truncated one included) is refused by name and left
// untouched, so an operator can delete it and rerun. Every operation goes
// through an os.Root on projectDir, so a .agents-sandbox or Dockerfile link
// cannot redirect the write outside the project.
func writeProjectDockerfile(projectDir string, content []byte) error {
	projectRoot, err := os.OpenRoot(projectDir)
	if err != nil {
		return fmt.Errorf("open test project %s: %w", projectDir, err)
	}
	defer func() { _ = projectRoot.Close() }()

	if mkdirErr := projectRoot.MkdirAll(configpaths.ProjectConfigDir, 0o750); mkdirErr != nil {
		return fmt.Errorf("create test project config dir: %w", mkdirErr)
	}
	fixturePath := filepath.Join(configpaths.ProjectConfigDir, configpaths.DockerFileName)
	fixture, err := projectRoot.OpenFile(fixturePath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return acceptExistingProjectDockerfile(
			projectRoot, fixturePath, filepath.Join(projectDir, fixturePath), content,
		)
	}
	if err != nil {
		return fmt.Errorf("create test project Dockerfile: %w", err)
	}
	defer func() { _ = fixture.Close() }()
	// gomutants:disable-next-line BRANCH_IF reason="a regular file this call just created in the project's own config dir cannot fail a 60-byte write except on a full or failing disk, which no fixture reproduces"
	if _, err := fixture.Write(content); err != nil {
		return fmt.Errorf("write test project Dockerfile: %w", err)
	}
	return nil
}

// acceptExistingProjectDockerfile accepts a fixture a crashed run left
// behind only when it still holds exactly content. Any other file at the path —
// including a link an os.Root refuses to resolve outside the project — is an
// error naming it, never a file to overwrite.
func acceptExistingProjectDockerfile(projectRoot *os.Root, fixturePath, absolutePath string, content []byte) error {
	existing, err := projectRoot.ReadFile(fixturePath)
	if err != nil {
		return fmt.Errorf("read existing test project Dockerfile %s: %w", absolutePath, err)
	}
	if !bytes.Equal(existing, content) {
		return fmt.Errorf("test project Dockerfile %s already exists with different content", absolutePath)
	}
	return nil
}

// removeTestProjectDockerfile removes the fixture Dockerfile. The config
// directory is removed only when empty, so a directory another step populated
// stays in place. The project is reached through an os.Root, so a link at either
// path cannot make removal reach outside it.
func removeTestProjectDockerfile(projectDir string) {
	projectRoot, err := os.OpenRoot(projectDir)
	if err != nil {
		return
	}
	defer func() { _ = projectRoot.Close() }()

	_ = projectRoot.Remove(filepath.Join(configpaths.ProjectConfigDir, configpaths.DockerFileName))
	_ = projectRoot.Remove(configpaths.ProjectConfigDir)
}

// projectTrustPathsLock serializes the process-global path resolver swap in
// approveTestProject; the prebuild and the journeys' per-project builds run in
// parallel.
var projectTrustPathsLock sync.Mutex

// approveTestProject records the project-config approval a build command would
// otherwise ask for interactively. The suite writes the project Dockerfile
// itself and runs the build without a terminal, so the gate would refuse
// (project config is untrusted until approved). The approval is recorded under
// the suite root's isolated state dir, which is what IsolatedEnv points the
// child's XDG_STATE_HOME at, so no host state is touched.
func approveTestProject(root, projectDir string) error {
	return approveProjectConfigUnder(root, projectDir)
}

// approveProjectConfigUnder records projectDir's config approval under
// stateRoot's isolated launcher state, which is what a child started with
// IsolatedEnv(root, stateRoot, ...) reads.
func approveProjectConfigUnder(stateRoot, projectDir string) error {
	identity, err := git.ResolveIdentity(projectDir)
	if err != nil {
		return fmt.Errorf("resolve test project identity: %w", err)
	}
	projection, err := projecttrust.Compute(projecttrust.Sources{
		ProjectConfigDir:    filepath.Join(projectDir, configpaths.ProjectConfigDir),
		CheckoutRoot:        identity.BindRoot,
		AgentConfigDirNames: allAgentConfigDirNames(),
	})
	if err != nil {
		return fmt.Errorf("compute test project config: %w", err)
	}

	projectTrustPathsLock.Lock()
	defer projectTrustPathsLock.Unlock()
	previous := configpaths.Get
	configpaths.Get = func() configpaths.ConfigPaths {
		return suiteProjectTrustPaths{
			ConfigPaths: previous(),
			stateDir:    filepath.Join(stateRoot, stateDirName, launcherStateDirName),
		}
	}
	defer func() { configpaths.Get = previous }()

	if err := projecttrust.RecordApproval(identity.CheckoutSlug, projection); err != nil {
		return fmt.Errorf("record test project approval: %w", err)
	}
	return nil
}

// suiteProjectTrustPaths redirects only the state root, so the approval write
// lands under the suite's isolated state while every other path stays the real
// resolver's.
type suiteProjectTrustPaths struct {
	configpaths.ConfigPaths

	stateDir string
}

// UserStateDir returns the suite's isolated state root.
func (p suiteProjectTrustPaths) UserStateDir() string { return p.stateDir }

// allAgentConfigDirNames lists every config dir name a registered agent reads
// from the project config dir, primary names and aliases, mirroring the CLI's
// gate input. A registered profile's names are valid by construction; an invalid
// one fails the run where the agent config is resolved.
func allAgentConfigDirNames() []string {
	var names []string
	for _, name := range agent.Names() {
		profile, _ := agent.Lookup(name)
		dirNames, _ := agent.ConfigDirNames(profile)
		names = append(names, dirNames...)
	}
	return names
}
