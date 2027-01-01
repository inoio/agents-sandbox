package journeys

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// TestResetCommandEnvCarriesTheGitHubToken pins that the volume-reset launcher
// step authenticates its agent-release resolution. volume reset seeds the new
// volume from a freshly resolved latest release (prepareVolumeOp), so an
// anonymous api.github.com request fails with a 403 on a shared CI host whose
// IP has exhausted the unauthenticated limit.
func TestResetCommandEnvCarriesTheGitHubToken(t *testing.T) {
	t.Parallel()
	c := &Context{Root: "/srv/root", Home: "/srv/home"}
	inherited := []string{"PATH=/usr/bin", "GH_TOKEN=ghp_x", "HOME=/host/home"}

	env := resetCommandEnv(c, inherited)

	if !slices.Contains(env, "GH_TOKEN=ghp_x") {
		t.Errorf("resetCommandEnv = %v, want it to carry the GitHub token", env)
	}
	if slices.Contains(env, "HOME=/host/home") {
		t.Errorf("resetCommandEnv = %v, want the isolated env (host HOME dropped)", env)
	}
}

func TestStepResetHomeVolumeRunsInTheJourneyProject(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	project := filepath.Join(root, "project")
	if err := driver.PrepareHome(home); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(project, 0o750); err != nil {
		t.Fatal(err)
	}

	logPath := filepath.Join(root, "reset.log")
	binary := filepath.Join(root, "agents-sandbox")
	script := "#!/bin/sh\nprintf '%s\\n' \"$PWD\" \"$*\" \"$TMPDIR\" > " + shellQuote(logPath) + "\n"
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	context := &Context{
		TB: t, Root: root, Home: home, Binary: binary, Agent: opencode2AgentName, Project: project,
	}

	if err := StepResetHomeVolume().Run(context); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(string(data)), "\n")
	want := []string{project, "volume reset --rm --agent " + opencode2AgentName, filepath.Join(home, "tmp")}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("reset invocation = %v, want %v (-want +got):\n%s", got, want, diff)
	}
}

func TestStepResetHomeVolumeReportsFailure(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	project := filepath.Join(root, "project")
	if err := driver.PrepareHome(home); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(project, 0o750); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(root, "agents-sandbox")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\necho 'reset failed' >&2\nexit 3\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	context := &Context{
		TB: t, Root: root, Home: home, Binary: binary, Agent: opencode2AgentName, Project: project,
	}

	err := StepResetHomeVolume().Run(context)
	if err == nil || !strings.Contains(err.Error(), "reset the journey home") ||
		!strings.Contains(err.Error(), "reset failed") {
		t.Fatalf("StepResetHomeVolume error = %v, want the reset failure with output", err)
	}
}

func TestStepPlantOldHomeSentinelCreatesAndVerifiesFile(t *testing.T) {
	t.Parallel()
	var command string
	step := stepPlantOldHomeSentinelWithRunner(func(_ *Context, got string) (int, *driver.Session, error) {
		command = got
		return 0, nil, nil
	})

	if err := step.Run(&Context{TB: t}); err != nil {
		t.Fatal(err)
	}
	want := "printf '%s\\n' " + shellQuote(oldHomeSentinelContent) + " > " + shellQuote(oldHomeSentinelPath) +
		" && grep -qFx " + shellQuote(oldHomeSentinelContent) + " " + shellQuote(oldHomeSentinelPath)
	if command != want {
		t.Errorf("sentinel command = %q, want %q", command, want)
	}
}

func TestStepPlantOldHomeSentinelFailsWhenFileIsNotVerified(t *testing.T) {
	t.Parallel()
	step := stepPlantOldHomeSentinelWithRunner(func(_ *Context, _ string) (int, *driver.Session, error) {
		return 1, &driver.Session{}, nil
	})
	if err := step.Run(&Context{TB: t}); err == nil {
		t.Fatal("step error = nil, want failure when the sentinel is missing")
	}
}
