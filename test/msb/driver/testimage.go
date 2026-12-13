package driver

import (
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
// projectDir and returns the project config directory that now holds it.
func writeTestProjectDockerfile(projectDir string) (string, error) {
	configDir := filepath.Join(projectDir, configpaths.ProjectConfigDir)
	if err := os.MkdirAll(configDir, 0o750); err != nil {
		return "", fmt.Errorf("create test project config dir: %w", err)
	}
	if err := os.WriteFile(
		filepath.Join(configDir, configpaths.DockerFileName),
		testProjectDockerfile,
		0o600,
	); err != nil {
		return "", fmt.Errorf("write test project Dockerfile: %w", err)
	}
	return configDir, nil
}

// removeTestProjectDockerfile removes the fixture Dockerfile. The config
// directory is removed only when empty, so a directory another step populated
// stays in place.
func removeTestProjectDockerfile(configDir string) {
	_ = os.Remove(filepath.Join(configDir, configpaths.DockerFileName))
	_ = os.Remove(configDir)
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
			stateDir:    filepath.Join(root, stateDirName, launcherStateDirName),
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
// from the project config dir, mirroring the CLI's gate input. Absent dirs
// contribute nothing, but the list must match so a fixture that adds one is
// still approved.
func allAgentConfigDirNames() []string {
	var names []string
	for _, name := range agent.Names() {
		profile, ok := agent.Lookup(name)
		if !ok {
			continue
		}
		dirNames, err := agent.ConfigDirNames(profile)
		if err != nil {
			continue
		}
		names = append(names, dirNames...)
	}
	return names
}
