package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/projecttrust"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/doctor/doctortest"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// isolateLauncherEnv clears every AGENTS_SANDBOX_* variable so no host launcher
// setting changes the resolved value under test.
func isolateLauncherEnv(t *testing.T) {
	t.Helper()
	//testenv:allow lists the host's launcher variables only to clear them
	for _, entry := range os.Environ() {
		if name, _, _ := strings.Cut(entry, "="); strings.HasPrefix(name, "AGENTS_SANDBOX_") {
			testutil.UnsetEnv(t, name)
		}
	}
}

// withMockAgentVersion pins the agent release the command boundary resolves for
// a build and the release the run path's upgrade check resolves, restoring both
// seams when the test ends. It replaces the retired image.WithMockAgentVersion.
func withMockAgentVersion(t *testing.T, v string) {
	t.Helper()
	withMockAgentVersionResolver(t, func(_ context.Context, _ agent.Agent, requested string) (string, error) {
		if requested != "" {
			return requested, nil
		}
		return v, nil
	})
}

// withMockAgentVersionResolver installs a custom resolver on both the command
// boundary (build/volume image ensure) and the run path (prepare's build
// resolver and upgrade check).
func withMockAgentVersionResolver(t *testing.T, resolve image.AgentVersionResolver) {
	t.Helper()
	origResolver := agentVersionResolver
	agentVersionResolver = resolve
	origSeams := runSeams
	runSeams.AgentLatestVersion = func(ctx context.Context, a agent.Agent) (string, error) {
		return resolve(ctx, a, "")
	}
	t.Cleanup(func() {
		agentVersionResolver = origResolver
		runSeams = origSeams
	})
}

// buildRunnerImageFunc is the signature of the standalone build command's
// image-build seam (image.Build), named so the test helper reads clearly.
type buildRunnerImageFunc = func(
	context.Context,
	docker.Client,
	msb.ImageStore,
	configpaths.ConfigPaths,
	agent.Agent,
	string,
	[]byte,
	image.BuildOptions,
	image.BuildUI,
) (image.ImageInfo, error)

// withMockBuildRunnerImage installs a fake on the standalone build command's
// image-build seam, so a test can capture the resolved image.BuildOptions
// without a docker daemon. Production keeps image.Build.
func withMockBuildRunnerImage(t *testing.T, build buildRunnerImageFunc) {
	t.Helper()
	orig := buildRunnerImage
	buildRunnerImage = build
	t.Cleanup(func() { buildRunnerImage = orig })
}

// FlagSet is a permutation of CLI flag arguments (one variation per test run).
type FlagSet []string

// stopKillFlags contains --force/--dry-run flag variations for the stop and kill
// commands. All combinations are valid and should produce the same behavior.
var stopKillFlags = []FlagSet{
	{"--force", "--dry-run"},
	{"-f", "-n"},
}

// pruneAgeFlags contains --older-than threshold variations for the prune
// command. All represent different valid age specifications that should produce
// the same command structure (only the value differs at this layer). One
// variation is enough: TestPruneOlderThan covers the value.
var pruneAgeFlags = []FlagSet{
	{"--older-than", "7d"},
}

func setupCommandFixtures(t *testing.T, args ...string) (*cobra.Command, *termiotest.Mock) {
	t.Helper()
	ui := &termiotest.Mock{}
	cmd := setupCommandFixturesWithUI(t, ui, args...)
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{})
	return cmd, ui
}

// setupCommandFixturesWithUI builds the CLI root with the supplied UI and the
// common config/docker/doctor doubles, leaving the msb client to the caller.
func setupCommandFixturesWithUI(t *testing.T, ui termio.UI, args ...string) *cobra.Command {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	withMockAgentVersion(t, "0.0.0-test")
	dockertest.WithNoopDockerMock(t)
	doctortest.MockedCheckAll(t, true)
	doctortest.MockedCheckDocker(t, true)
	cmd := buildRootCmd(ui)
	cmd.SetArgs(args)
	return cmd
}

// originCloneURL is the shared origin URL for the identity fixtures, so two
// clones map to one repo slug while keeping distinct checkout slugs.
const originCloneURL = "https://example.com/acme/widget.git"

// newOriginClone builds a minimal origin-holding repo layout (a .git dir whose
// config names the shared origin), the same fixture shape internal/git's
// identity tests use. It returns the symlink-resolved path so assertions match
// what ResolveIdentity derives.
func newOriginClone(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}
	config := "[remote \"origin\"]\n\turl = " + originCloneURL + "\n"
	if err := os.WriteFile(filepath.Join(root, ".git", "config"), []byte(config), 0o644); err != nil {
		t.Fatalf("write git config: %v", err)
	}
	return root
}

// approveProjectConfig records the current project config layer as approved for
// the test checkout, as a user's earlier interactive approval would.
// approveGroupConfigs records every discovered project-group config layer as
// approved, as a user's earlier interactive approval would.
func approveGroupConfigs(t *testing.T) {
	t.Helper()
	for _, scope := range configpaths.ConfigScopesWithGroups(configpaths.Get(), "") {
		if scope.Kind != configpaths.ScopeGroup {
			continue
		}
		projection, err := projecttrust.ComputeGroup(scope.Dir, configpaths.Get().WorkspaceRoot())
		if err != nil {
			t.Fatalf("compute group config %s: %v", scope.Dir, err)
		}
		if err := projecttrust.RecordGroupApprovals(
			scope.Dir,
			configpaths.Get().WorkspaceRoot(),
			projection,
		); err != nil {
			t.Fatalf("record group approval %s: %v", scope.Dir, err)
		}
	}
}

func approveProjectConfig(t *testing.T) {
	t.Helper()
	identity, err := resolveIdentity(".")
	if err != nil {
		t.Fatalf("resolve identity: %v", err)
	}
	decision, err := evaluateProjectConfig(configpaths.WithProjectLayer(configpaths.Get()), identity)
	if err != nil {
		t.Fatalf("evaluate project config: %v", err)
	}
	if err := projecttrust.RecordApproval(identity.CheckoutSlug, decision.Current); err != nil {
		t.Fatalf("record approval: %v", err)
	}
}
