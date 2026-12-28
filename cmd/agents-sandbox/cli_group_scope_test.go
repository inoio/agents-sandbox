package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// writeFakeBareCheckout lays out root as a bare checkout with worktree root/main
// using the plain-file markers the resolver inspects, so the command tests do
// not depend on a git binary.
func writeFakeBareCheckout(t *testing.T, root string) {
	t.Helper()
	gitDir := filepath.Join(root, ".git")
	for _, dir := range []string{gitDir, filepath.Join(gitDir, "worktrees", "main"), filepath.Join(root, "main")} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("MkdirAll(%q): %v", dir, err)
		}
	}
	testutil.WritePath(t, filepath.Join(gitDir, "config"), "[core]\n\tbare = true\n")
	testutil.WritePath(t, filepath.Join(gitDir, "HEAD"), "ref: refs/heads/main\n")
	testutil.WritePath(t, filepath.Join(gitDir, "worktrees", "main", "commondir"), "../..\n")
	testutil.WritePath(t, filepath.Join(root, "main", ".git"), "gitdir: ../.git/worktrees/main\n")
}

// pinGroupCommandPaths isolates HOME and XDG dirs in home, installs the real
// resolver and main's locators, and enters cwd.
func pinGroupCommandPaths(t *testing.T, home, cwd string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("AGENTS_SANDBOX_NETWORK_INTERCEPT_TLS", "off")
	configpathstest.WithRealConfigPaths(t)
	configpathstest.WithBareCheckoutLocator(t, func(string) (string, string, bool) { return "", "", false })
	configpathstest.WithWorkspaceRootLocator(t, func(string) (string, bool) { return "", false })
	installBareCheckoutLocator()
	installWorkspaceRootLocator()
	t.Chdir(cwd)
}

// TestRunDryRunLoadsGroupSecretAboveBareRootWithoutSideEffects pins the bare
// checkout anchor and the trust boundary together: launching from bareRoot/main
// loads the group above the bare root, ignores the bare root's own unapproved
// project secret, reports the conflict without leaking the value, and creates
// no sandbox or volume.
func TestRunDryRunLoadsGroupSecretAboveBareRootWithoutSideEffects(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	groupRoot := filepath.Join(home, "group")
	groupConfigDir := filepath.Join(groupRoot, configpaths.ProjectConfigDir)
	bareRoot := filepath.Join(groupRoot, "bare")
	writeFakeBareCheckout(t, bareRoot)
	for _, dir := range []string{groupConfigDir, filepath.Join(bareRoot, configpaths.ProjectConfigDir)} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("MkdirAll(%q): %v", dir, err)
		}
	}
	const groupSecretValue = "group-sk-never-shown"
	testutil.WritePath(
		t,
		filepath.Join(groupConfigDir, "env.secret.yaml"),
		"GROUP_KEY:\n  value: "+groupSecretValue+"\n  host: api.example.com\n",
	)
	testutil.WritePath(
		t,
		filepath.Join(bareRoot, configpaths.ProjectConfigDir, "env.secret.yaml"),
		"PROJECT_KEY:\n  value: project-sk-never-shown\n  host: api.example.com\n",
	)

	mock := &msbtest.MockMsbClient{}
	cmd, _ := setupRunMocks(t, mock, &msbtest.MockSandbox{}, cmdRun, "--"+flagDryRun)
	setupAbsentImagePreviewMocks(t, mock)
	pinGroupCommandPaths(t, home, filepath.Join(bareRoot, "main"))
	approveGroupConfigs(t)

	err = cmd.Execute()
	require.ErrorIs(t, err, network.ErrInterceptOffWithSecrets)
	require.ErrorContains(t, err, "GROUP_KEY")
	require.NotContains(t, err.Error(), groupSecretValue)
	require.NotContains(t, err.Error(), "PROJECT_KEY")
	require.Empty(t, mock.CreatedSandboxCalls)
}

// TestRunDryRunIgnoresSiblingGroupSecret pins isolation between groups: a
// secret in a sibling group is not loaded for the project under another group,
// so the preview completes and still performs no side effect.
func TestRunDryRunIgnoresSiblingGroupSecret(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	projectRoot := filepath.Join(home, "projectgroup", "proj")
	if err := os.MkdirAll(projectRoot, 0o750); err != nil {
		t.Fatalf("MkdirAll(%q): %v", projectRoot, err)
	}
	siblingConfigDir := filepath.Join(home, "sibling", configpaths.ProjectConfigDir)
	if err := os.MkdirAll(siblingConfigDir, 0o750); err != nil {
		t.Fatalf("MkdirAll(%q): %v", siblingConfigDir, err)
	}
	testutil.WritePath(
		t,
		filepath.Join(siblingConfigDir, "env.secret.yaml"),
		"SIBLING_KEY:\n  value: sibling-sk-never-shown\n  host: api.example.com\n",
	)

	mock := &msbtest.MockMsbClient{}
	cmd, ui := setupRunMocks(t, mock, &msbtest.MockSandbox{}, cmdRun, "--"+flagDryRun)
	setupAbsentImagePreviewMocks(t, mock)
	pinGroupCommandPaths(t, home, projectRoot)

	require.NoError(t, cmd.Execute())
	assertPreviewInfoLines(t, ui, false)
	require.Empty(t, mock.CreatedSandboxCalls)
}
