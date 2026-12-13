package driver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/projecttrust"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
)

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
	project := t.TempDir()

	configDir, err := writeTestProjectDockerfile(project)
	if err != nil {
		t.Fatalf("writeTestProjectDockerfile: %v", err)
	}
	if want := filepath.Join(project, configpaths.ProjectConfigDir); configDir != want {
		t.Errorf("config dir = %q, want %q", configDir, want)
	}
	data, err := os.ReadFile(filepath.Join(configDir, configpaths.DockerFileName))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	if string(data) != string(testProjectDockerfile) {
		t.Errorf("fixture = %q, want %q", data, testProjectDockerfile)
	}
}

func TestRemoveTestProjectDockerfileKeepsAPopulatedConfigDir(t *testing.T) {
	project := t.TempDir()
	configDir, err := writeTestProjectDockerfile(project)
	if err != nil {
		t.Fatalf("writeTestProjectDockerfile: %v", err)
	}
	other := filepath.Join(configDir, "env")
	if err := os.WriteFile(other, []byte("KEEP=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	removeTestProjectDockerfile(configDir)

	if _, err := os.Stat(filepath.Join(configDir, configpaths.DockerFileName)); !os.IsNotExist(err) {
		t.Errorf("fixture Dockerfile still present (stat error %v)", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("another project file was removed: %v", err)
	}
}

func TestApproveTestProjectRecordsTheIsolatedApproval(t *testing.T) {
	root := t.TempDir()
	project := ProjectDir(root, "runner")
	if err := os.MkdirAll(project, 0o750); err != nil {
		t.Fatal(err)
	}
	if _, err := writeTestProjectDockerfile(project); err != nil {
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
