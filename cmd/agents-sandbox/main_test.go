package main

import (
	"context"
	"testing"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/testutil"
	mocks "github.com/inoio/agents-sandbox/internal/testutil/mocks"
	"github.com/inoio/agents-sandbox/internal/workspaceguard"
)

func TestMain(m *testing.M) {
	testutil.ScrubRemovedLauncherEnv()
	// The preflight resolves the same identity on every Execute; memoize it per
	// working directory so the suite walks the tree once instead of hundreds of
	// times. The memoized value is the real one, so slug/layer assertions hold.
	resolveIdentity = memoizeIdentity(git.ResolveIdentity)
	// Seal the run/shell commands off from the developer's real legacy home: the
	// boundary seam var defaults to a no-op migration offer, and the tests that
	// exercise it opt in. Keep the upgrade check off the network: any test that
	// reaches it must stub the seam explicitly (a panic, not an error, so a
	// swallowed warning cannot hide the leak).
	runSeams.RuntimeHomeMigrationOffer = func(context.Context, msb.Client, options.RuntimeHomeMigrationUI) error { return nil }
	runSeams.AgentLatestVersion = func(context.Context, agent.Agent) (string, error) {
		panic("agent latest-version lookup not stubbed in this test")
	}
	// Seal the host env defaults so a run/shell test that reaches the real
	// prepare does not read the developer's time zone, locale, or host git
	// config; a test that asserts the merge opts in explicitly.
	runSeams.HostEnvDefaults = func([]configpaths.ConfigScope) map[string]string { return nil }
	// The mock config tree places the project root beside the mocked user dirs
	// and home, so the real preflight assessment would treat every test project
	// as exposing them. CLI guard tests install workspaceguard.Assess explicitly.
	assessWorkspaceBind = func(identity git.Identity, _ configpaths.ConfigPaths, _ func(string) string) workspaceguard.Assessment {
		assessment := workspaceguard.Assessment{BindRoot: identity.BindRoot}
		if identity.OutsideWorktree && identity.SharedGitDir != "" {
			assessment.SharedGitDir = identity.SharedGitDir
		}
		return assessment
	}
	mocks.InitFailFastMocks(m)
}
