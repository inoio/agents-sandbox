package journeys

import (
	"slices"
	"testing"
)

// TestResetCommandEnvCarriesTheGitHubToken pins that the volume-reset launcher
// step authenticates its agent-release resolution. volume reset seeds the new
// volume from a freshly resolved latest release (prepareVolumeOp), so an
// anonymous api.github.com request fails with a 403 on a shared CI host whose
// IP has exhausted the unauthenticated limit.
func TestResetCommandEnvCarriesTheGitHubToken(t *testing.T) {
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
