package driver

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/projecttrust"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
)

// projectFixturePath is the fixture Dockerfile a build helper writes into
// projectDir and removes again.
func projectFixturePath(projectDir string) string {
	return filepath.Join(projectDir, configpaths.ProjectConfigDir, configpaths.DockerFileName)
}

// requireWrappedCause pins that a helper preserves the failure it wraps:
// gomutants' ERRORF_WRAP mutant (%w to %v) keeps the message but drops the chain.
func requireWrappedCause(t *testing.T, err error) {
	t.Helper()
	if errors.Unwrap(err) == nil {
		t.Errorf("error %q does not wrap its cause", err)
	}
}

func TestTestProjectDockerfileRendersTheMarkerOnTheManagedBase(t *testing.T) {
	profile, ok := agent.Lookup("opencode2")
	if !ok {
		t.Fatal("opencode2 agent not registered")
	}

	rendered, err := image.RenderDockerfile(profile, "1.2.3", testProjectDockerfile, options.DockerSetting{})
	if err != nil {
		t.Fatalf("render the test project Dockerfile: %v", err)
	}
	if !strings.Contains(string(rendered), "LABEL "+TestImageLabelKey+"="+TestImageLabelValue) {
		t.Errorf("rendered Dockerfile omits the test marker:\n%s", rendered)
	}
	if strings.Contains(string(rendered), "FROM agents-sandbox/runner-base") {
		t.Errorf("rendered Dockerfile builds on the managed reference instead of the embedded base:\n%s", rendered)
	}
}

func TestWriteTestProjectDockerfileCreatesTheFixture(t *testing.T) {
	setUmaskForTest(t, 0)
	project := t.TempDir()

	if err := writeTestProjectDockerfile(project); err != nil {
		t.Fatalf("writeTestProjectDockerfile: %v", err)
	}

	configDir := filepath.Join(project, configpaths.ProjectConfigDir)
	configInfo, err := os.Stat(configDir)
	if err != nil {
		t.Fatalf("stat config dir: %v", err)
	}
	if got := configInfo.Mode().Perm(); got != 0o750 {
		t.Errorf("config dir mode = %o, want 750", got)
	}
	fixturePath := projectFixturePath(project)
	fixtureInfo, err := os.Stat(fixturePath)
	if err != nil {
		t.Fatalf("stat fixture: %v", err)
	}
	if got := fixtureInfo.Mode().Perm(); got != 0o600 {
		t.Errorf("fixture mode = %o, want 600", got)
	}
	data, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	if string(data) != string(testProjectDockerfile) {
		t.Errorf("fixture = %q, want %q", data, testProjectDockerfile)
	}
}

// TestWriteTestProjectDockerfileAcceptsAnIdenticalFixture pins the rerun after a
// crashed run: the fixture is left in place rather than truncated, and cleanup
// still removes it.
func TestWriteTestProjectDockerfileAcceptsAnIdenticalFixture(t *testing.T) {
	project := t.TempDir()
	if err := writeTestProjectDockerfile(project); err != nil {
		t.Fatalf("first write: %v", err)
	}

	if err := writeTestProjectDockerfile(project); err != nil {
		t.Fatalf("rerun over an identical fixture: %v", err)
	}
	data, err := os.ReadFile(projectFixturePath(project))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	if string(data) != string(testProjectDockerfile) {
		t.Errorf("fixture = %q, want %q", data, testProjectDockerfile)
	}

	removeTestProjectDockerfile(project)
	if _, err := os.Stat(filepath.Join(project, configpaths.ProjectConfigDir)); !os.IsNotExist(err) {
		t.Errorf("config dir survived cleanup of an accepted fixture (stat error %v)", err)
	}
}

// TestWriteTestProjectDockerfileRefusesADifferentFixture pins that the fixture
// path is never truncated: a file the suite did not write is reported by path
// and left byte-identical.
func TestWriteTestProjectDockerfileRefusesADifferentFixture(t *testing.T) {
	project := t.TempDir()
	fixturePath := projectFixturePath(project)
	if err := os.MkdirAll(filepath.Dir(fixturePath), 0o750); err != nil {
		t.Fatal(err)
	}
	const foreign = "FROM scratch\n"
	if err := os.WriteFile(fixturePath, []byte(foreign), 0o600); err != nil {
		t.Fatal(err)
	}

	err := writeTestProjectDockerfile(project)
	if err == nil || !strings.Contains(err.Error(), fixturePath) {
		t.Fatalf("writeTestProjectDockerfile = %v, want an error naming %s", err, fixturePath)
	}
	data, readErr := os.ReadFile(fixturePath)
	if readErr != nil {
		t.Fatalf("read preserved fixture: %v", readErr)
	}
	if string(data) != foreign {
		t.Errorf("fixture = %q, want the foreign content %q preserved", data, foreign)
	}
}

// TestWriteTestProjectDockerfileRejectsASymlinkedConfigDir pins the rooted
// access: a .agents-sandbox link cannot redirect the fixture outside the
// project.
func TestWriteTestProjectDockerfileRejectsASymlinkedConfigDir(t *testing.T) {
	project, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(project, configpaths.ProjectConfigDir)); err != nil {
		t.Fatal(err)
	}

	err := writeTestProjectDockerfile(project)
	if err == nil {
		t.Fatal("writeTestProjectDockerfile accepted a linked config dir")
	}
	if !strings.Contains(err.Error(), "create test project config dir") {
		t.Errorf("writeTestProjectDockerfile = %v, want the config-dir creation error", err)
	}
	requireWrappedCause(t, err)
	if _, err := os.Stat(filepath.Join(outside, configpaths.DockerFileName)); !os.IsNotExist(err) {
		t.Errorf("the fixture was written outside the project (stat error %v)", err)
	}
}

// TestWriteTestProjectDockerfileRejectsASymlinkedFixture pins that a Dockerfile
// link escaping the project is refused even when its target is byte-identical:
// only a regular fixture the suite can read inside the project is accepted.
func TestWriteTestProjectDockerfileRejectsASymlinkedFixture(t *testing.T) {
	project, outside := t.TempDir(), t.TempDir()
	configDir := filepath.Join(project, configpaths.ProjectConfigDir)
	if err := os.MkdirAll(configDir, 0o750); err != nil {
		t.Fatal(err)
	}
	outsideFixture := filepath.Join(outside, configpaths.DockerFileName)
	if err := os.WriteFile(outsideFixture, testProjectDockerfile, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFixture, projectFixturePath(project)); err != nil {
		t.Fatal(err)
	}

	err := writeTestProjectDockerfile(project)
	if err == nil {
		t.Fatal("writeTestProjectDockerfile accepted a linked fixture")
	}
	if !strings.Contains(err.Error(), "read existing test project Dockerfile") {
		t.Errorf("writeTestProjectDockerfile = %v, want the read refusal", err)
	}
	requireWrappedCause(t, err)
	data, readErr := os.ReadFile(outsideFixture)
	if readErr != nil {
		t.Fatalf("read outside fixture: %v", readErr)
	}
	if string(data) != string(testProjectDockerfile) {
		t.Errorf("outside fixture = %q, want it untouched", data)
	}
}

func TestWriteTestProjectDockerfileReportsAnObstructedConfigDir(t *testing.T) {
	project := t.TempDir()
	obstruction := filepath.Join(project, configpaths.ProjectConfigDir)
	const content = "not a directory\n"
	if err := os.WriteFile(obstruction, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	err := writeTestProjectDockerfile(project)
	if err == nil || !strings.Contains(err.Error(), "create test project config dir") {
		t.Fatalf("writeTestProjectDockerfile = %v, want the config-dir creation error", err)
	}
	requireWrappedCause(t, err)
	data, readErr := os.ReadFile(obstruction)
	if readErr != nil {
		t.Fatalf("read obstruction: %v", readErr)
	}
	if string(data) != content {
		t.Errorf("obstruction = %q, want %q preserved", data, content)
	}
}

// TestWriteTestProjectDockerfileReportsAnObstructedFixture pins that a path that
// is not a regular fixture file is refused rather than replaced.
func TestWriteTestProjectDockerfileReportsAnObstructedFixture(t *testing.T) {
	project := t.TempDir()
	fixturePath := projectFixturePath(project)
	if err := os.MkdirAll(fixturePath, 0o750); err != nil {
		t.Fatal(err)
	}

	err := writeTestProjectDockerfile(project)
	if err == nil || !strings.Contains(err.Error(), fixturePath) {
		t.Fatalf("writeTestProjectDockerfile = %v, want an error naming %s", err, fixturePath)
	}
	if !strings.Contains(err.Error(), "read existing test project Dockerfile") {
		t.Errorf("writeTestProjectDockerfile = %v, want the read refusal", err)
	}
	requireWrappedCause(t, err)
	if info, statErr := os.Stat(fixturePath); statErr != nil || !info.IsDir() {
		t.Errorf("fixture path = %v/%v, want the directory preserved", info, statErr)
	}
}

func TestWriteTestProjectDockerfileReportsAMissingProject(t *testing.T) {
	err := writeTestProjectDockerfile(filepath.Join(t.TempDir(), "missing"))
	if err == nil || !strings.Contains(err.Error(), "open test project") {
		t.Fatalf("writeTestProjectDockerfile = %v, want the open error", err)
	}
	requireWrappedCause(t, err)
}

// TestWriteTestProjectDockerfileReportsAnUnwritableConfigDir pins the create
// error a path that exists but refuses a new file produces.
func TestWriteTestProjectDockerfileReportsAnUnwritableConfigDir(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write into a mode-500 directory")
	}
	project := t.TempDir()
	if err := os.MkdirAll(filepath.Join(project, configpaths.ProjectConfigDir), 0o500); err != nil {
		t.Fatal(err)
	}

	err := writeTestProjectDockerfile(project)
	if err == nil || !strings.Contains(err.Error(), "create test project Dockerfile") {
		t.Fatalf("writeTestProjectDockerfile = %v, want the create error", err)
	}
	requireWrappedCause(t, err)
}

func TestRemoveTestProjectDockerfileIgnoresAMissingProject(t *testing.T) {
	removeTestProjectDockerfile(filepath.Join(t.TempDir(), "missing"))
}

func TestRemoveTestProjectDockerfileRemovesTheEmptyConfigDir(t *testing.T) {
	project := t.TempDir()
	if err := writeTestProjectDockerfile(project); err != nil {
		t.Fatalf("writeTestProjectDockerfile: %v", err)
	}

	removeTestProjectDockerfile(project)

	if _, err := os.Stat(projectFixturePath(project)); !os.IsNotExist(err) {
		t.Errorf("fixture Dockerfile still present (stat error %v)", err)
	}
	if _, err := os.Stat(filepath.Join(project, configpaths.ProjectConfigDir)); !os.IsNotExist(err) {
		t.Errorf("empty config dir still present (stat error %v)", err)
	}
}

func TestRemoveTestProjectDockerfileKeepsAPopulatedConfigDir(t *testing.T) {
	project := t.TempDir()
	if err := writeTestProjectDockerfile(project); err != nil {
		t.Fatalf("writeTestProjectDockerfile: %v", err)
	}
	configDir := filepath.Join(project, configpaths.ProjectConfigDir)
	other := filepath.Join(configDir, "env")
	if err := os.WriteFile(other, []byte("KEEP=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	removeTestProjectDockerfile(project)

	if _, err := os.Stat(projectFixturePath(project)); !os.IsNotExist(err) {
		t.Errorf("fixture Dockerfile still present (stat error %v)", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("another project file was removed: %v", err)
	}
}

// TestRemoveTestProjectDockerfileDoesNotFollowASymlinkedFixture pins that
// cleanup removes the link, never the file it points at.
func TestRemoveTestProjectDockerfileDoesNotFollowASymlinkedFixture(t *testing.T) {
	project, outside := t.TempDir(), t.TempDir()
	configDir := filepath.Join(project, configpaths.ProjectConfigDir)
	if err := os.MkdirAll(configDir, 0o750); err != nil {
		t.Fatal(err)
	}
	outsideFixture := filepath.Join(outside, configpaths.DockerFileName)
	const content = "outside\n"
	if err := os.WriteFile(outsideFixture, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFixture, projectFixturePath(project)); err != nil {
		t.Fatal(err)
	}

	removeTestProjectDockerfile(project)

	data, err := os.ReadFile(outsideFixture)
	if err != nil {
		t.Fatalf("the outside fixture was removed: %v", err)
	}
	if string(data) != content {
		t.Errorf("outside fixture = %q, want %q", data, content)
	}
}

// TestRemoveTestProjectDockerfileDoesNotFollowASymlinkedConfigDir pins that
// cleanup cannot reach the fixture of the directory a config-dir link points at:
// the link's final component is unlinked, a file inside the target is not.
func TestRemoveTestProjectDockerfileDoesNotFollowASymlinkedConfigDir(t *testing.T) {
	project, outside := t.TempDir(), t.TempDir()
	outsideFixture := filepath.Join(outside, configpaths.DockerFileName)
	const content = "outside\n"
	if err := os.WriteFile(outsideFixture, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(project, configpaths.ProjectConfigDir)
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}

	removeTestProjectDockerfile(project)

	data, err := os.ReadFile(outsideFixture)
	if err != nil {
		t.Fatalf("the linked directory's fixture was removed: %v", err)
	}
	if string(data) != content {
		t.Errorf("outside fixture = %q, want %q", data, content)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Errorf("the config-dir link survived cleanup (stat error %v)", err)
	}
}

func TestApproveTestProjectRecordsTheIsolatedApproval(t *testing.T) {
	root := t.TempDir()
	project := ProjectDir(root, "runner")
	if err := os.MkdirAll(project, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := writeTestProjectDockerfile(project); err != nil {
		t.Fatalf("writeTestProjectDockerfile: %v", err)
	}

	if err := approveTestProject(root, project); err != nil {
		t.Fatalf("approveTestProject: %v", err)
	}

	identity, err := git.ResolveIdentity(project)
	if err != nil {
		t.Fatal(err)
	}
	previous := configpaths.Get
	configpaths.Get = func() configpaths.ConfigPaths {
		return suiteProjectTrustPaths{
			ConfigPaths: previous(),
			stateDir:    filepath.Join(root, stateDirName, launcherStateDirName),
		}
	}
	t.Cleanup(func() { configpaths.Get = previous })

	approval, found, err := projecttrust.LoadApproval(identity.CheckoutSlug)
	if err != nil {
		t.Fatalf("LoadApproval: %v", err)
	}
	if !found {
		t.Fatal("no approval recorded under the suite state")
	}
	projection, err := projecttrust.Compute(projecttrust.Sources{
		ProjectConfigDir:    filepath.Join(project, configpaths.ProjectConfigDir),
		CheckoutRoot:        identity.BindRoot,
		AgentConfigDirNames: allAgentConfigDirNames(),
	})
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	if decision := projecttrust.Evaluate(projection, approval); !decision.Approved {
		t.Errorf("fixture approval does not cover the fixture: %v", decision.Changes)
	}
}

func TestApproveTestProjectReportsAMissingProject(t *testing.T) {
	root := t.TempDir()
	err := approveTestProject(root, filepath.Join(root, "missing"))
	if err == nil || !strings.Contains(err.Error(), "resolve test project identity") {
		t.Fatalf("approveTestProject = %v, want the identity error", err)
	}
	requireWrappedCause(t, err)
}

// TestApproveTestProjectReportsAnUnreadableConfig pins that the projection
// refuses an input it could not read instead of approving an incomplete layer.
func TestApproveTestProjectReportsAnUnreadableConfig(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read a mode-000 file")
	}
	root := t.TempDir()
	project := ProjectDir(root, "runner")
	if err := os.MkdirAll(project, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := writeTestProjectDockerfile(project); err != nil {
		t.Fatalf("writeTestProjectDockerfile: %v", err)
	}
	configPath := filepath.Join(project, configpaths.ProjectConfigDir, "config.yaml")
	if err := os.WriteFile(configPath, []byte("memory: 8G\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(configPath, 0); err != nil {
		t.Fatal(err)
	}

	err := approveTestProject(root, project)
	if err == nil || !strings.Contains(err.Error(), "compute test project config") {
		t.Fatalf("approveTestProject = %v, want the projection error", err)
	}
	requireWrappedCause(t, err)
}

func TestApproveTestProjectReportsARecordFailure(t *testing.T) {
	root := t.TempDir()
	project := ProjectDir(root, "runner")
	if err := os.MkdirAll(project, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := writeTestProjectDockerfile(project); err != nil {
		t.Fatalf("writeTestProjectDockerfile: %v", err)
	}
	obstructRootState(t, root)

	err := approveTestProject(root, project)
	if err == nil || !strings.Contains(err.Error(), "record test project approval") {
		t.Fatalf("approveTestProject = %v, want the record error", err)
	}
	requireWrappedCause(t, err)
}

// TestAllAgentConfigDirNamesCoversEveryAgent pins that the approval input lists
// every registered agent's primary config dir name and each alias.
func TestAllAgentConfigDirNamesCoversEveryAgent(t *testing.T) {
	names := allAgentConfigDirNames()
	if len(names) == 0 {
		t.Fatal("allAgentConfigDirNames = nil, want every agent's config dir names")
	}
	for _, name := range agent.Names() {
		profile, ok := agent.Lookup(name)
		if !ok {
			t.Fatalf("agent.Lookup(%q) = false for a registered name", name)
		}
		dirNames, err := agent.ConfigDirNames(profile)
		if err != nil {
			t.Fatalf("agent.ConfigDirNames(%q): %v", name, err)
		}
		for _, dirName := range dirNames {
			if !slices.Contains(names, dirName) {
				t.Errorf("config dir names %q miss agent %s's %q", names, name, dirName)
			}
		}
	}
}

// TestApproveTestProjectRestoresTheGlobalResolver pins the restore on its own so
// a leaked suite resolver cannot point later tests at a removed temp root.
func TestApproveTestProjectRestoresTheGlobalResolver(t *testing.T) {
	root := t.TempDir()
	project := ProjectDir(root, "runner")
	if err := os.MkdirAll(project, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := writeTestProjectDockerfile(project); err != nil {
		t.Fatalf("writeTestProjectDockerfile: %v", err)
	}
	if err := approveTestProject(root, project); err != nil {
		t.Fatalf("approveTestProject: %v", err)
	}
	if _, suite := configpaths.Get().(suiteProjectTrustPaths); suite {
		t.Error("the suite state resolver outlived the approval")
	}
}
