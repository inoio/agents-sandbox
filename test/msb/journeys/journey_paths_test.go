package journeys

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// TestWithJourneyStatePathsRestoresTheFactory pins the redirect's teardown: after
// the returned restore runs, the config-path factory must be the one the step
// replaced — the fail-fast test default, which panics on any call — not the
// journey resolver. A removed restore leaves the journey resolver installed and
// the next test writing the journey's isolated state.
func TestWithJourneyStatePathsRestoresTheFactory(t *testing.T) {
	home := t.TempDir()
	restore := withJourneyStatePaths(home)
	want := filepath.Join(home, isolatedStateDir, launcherConfigDirName)
	if got := configpaths.Get().UserStateDir(); got != want {
		t.Errorf("redirected UserStateDir() = %q, want %q", got, want)
	}

	restore()
	defer func() {
		if recover() == nil {
			t.Error("the config-path factory was not restored: the fail-fast default must panic after restore")
		}
	}()
	_ = configpaths.Get().UserStateDir()
}

// TestJourneyStatePathsSerializeWithDriverConfigPathSwaps pins that the
// journey state-path swap and the driver's project-approval swap share one
// lock: while a journey swap is active, the driver approval waits for its
// restore instead of replacing the process-global resolver underneath it.
func TestJourneyStatePathsSerializeWithDriverConfigPathSwaps(t *testing.T) {
	root := t.TempDir()
	project := driver.ProjectDir(root, "runner")
	if err := os.MkdirAll(project, 0o750); err != nil {
		t.Fatal(err)
	}
	restore := withJourneyStatePaths(t.TempDir())
	approvalFinished := make(chan error, 1)
	go func() {
		approvalFinished <- driver.InstallProjectDockerfile(
			root,
			root,
			project,
			[]byte("FROM scratch\n"),
		)
	}()
	select {
	case err := <-approvalFinished:
		restore()
		t.Fatalf("the driver project approval completed during the journey state-path swap: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	restore()
	select {
	case err := <-approvalFinished:
		if err != nil {
			t.Fatalf("driver.InstallProjectDockerfile: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the driver project approval did not complete after the journey swap restored")
	}
}

func TestJourneyConfigScopesUseTheIsolatedHomeAndActiveProject(t *testing.T) {
	t.Parallel()
	c := upgradeContext(t, opencode2AgentName, opencode2Harness)
	perSlugDir, err := journeyScopeDir(c)
	if err != nil {
		t.Fatalf("journeyScopeDir: %v", err)
	}
	scopes := journeyConfigScopes(c, filepath.Base(perSlugDir))
	want := []configpaths.ConfigScope{
		{
			Kind: configpaths.ScopeGenericUser,
			Dir:  filepath.Join(c.Home, isolatedConfigDir, launcherConfigDirName),
		},
		{Kind: configpaths.ScopePerSlugUser, Dir: perSlugDir},
		{
			Kind: configpaths.ScopeProject,
			Dir:  filepath.Join(c.LaunchDirectory(), configpaths.ProjectConfigDir),
		},
	}
	if len(scopes) != len(want) {
		t.Fatalf("journey config scopes = %+v, want %+v", scopes, want)
	}
	for index := range want {
		if scopes[index] != want[index] {
			t.Errorf("journey config scope %d = %+v, want %+v", index, scopes[index], want[index])
		}
	}
}
