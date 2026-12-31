//go:build integration

package prepare

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/docslink"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// TestPrepareSandboxReadsBareRootLegacyConfigWithoutMigration pins that a bare
// root's pre-split per-slug config directory still feeds the run: the CLI
// boundary resolves it as the effective config slug, and the launcher never
// renames it. The per-slug env file is the observable: it feeds the env
// fingerprint persisted on VM creation.
func TestPrepareSandboxReadsBareRootLegacyConfigWithoutMigration(t *testing.T) {
	origin := testutil.InitRepo(t)
	root := t.TempDir()
	testutil.RunGit(t, root, "clone", "--bare", origin, ".git")
	testutil.RunGit(t, filepath.Join(root, ".git"), "worktree", "add", filepath.Join(root, "main"))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	configpathstest.WithRealConfigPaths(t)
	t.Chdir(root)

	identity := mustIdentity(t, ".")
	if len(identity.LegacyRepoSlugs) == 0 {
		t.Fatal("bare root must record a legacy config slug")
	}
	// Only the legacy dir holds inputs, so the CLI passes the legacy slug into
	// the run.
	legacySlug := identity.LegacyRepoSlugs[0]
	legacyDir := configpaths.Get().UserSlugConfigDir(legacySlug)
	if err := os.MkdirAll(legacyDir, 0o700); err != nil {
		t.Fatalf("mkdir legacy config dir: %v", err)
	}
	testutil.WriteFile(t, legacyDir, configpaths.EnvFileName, "FOO=bar\n")

	installPrepareSandboxDockerMock(t)
	installPrepareSandboxMSBMock(t)

	ui := termiotest.NewTestMock(t)
	sess, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2", ConfigSlug: legacySlug}),
		false,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox: %v", err)
	}
	defer sess.Cleanup()

	hs, err := state.ReadState(state.Key{Slug: identity.CheckoutSlug, Agent: "opencode2"})
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if !slices.Contains(hs.EnvState.Entries, "FOO") {
		t.Errorf(
			"env fingerprint entries = %v, want FOO read from the legacy per-slug config dir",
			hs.EnvState.Entries,
		)
	}
}

// TestPrepareSandboxRefusesOutsideWorktreeWithRealGit pins that a real linked
// worktree outside its checkout is refused before any VM work, pointing at the
// bare-worktree layout recipe.
func TestPrepareSandboxRefusesOutsideWorktreeWithRealGit(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	repo := testutil.InitRepo(t)
	worktree := filepath.Join(t.TempDir(), "wt")
	testutil.RunGit(t, repo, "worktree", "add", worktree)
	repo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", repo, err)
	}
	worktree, err = filepath.EvalSymlinks(worktree)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", worktree, err)
	}
	t.Chdir(worktree)

	ui := termiotest.NewTestMock(t)
	session, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		false,
		&ui,
	)
	if err == nil {
		t.Fatal("PrepareSandbox succeeded in an outside worktree, want a refusal")
	}
	if session != nil {
		t.Fatalf("PrepareSandbox returned a session %+v alongside its refusal", session)
	}
	want := []string{"outside its checkout", worktree, repo, docslink.PageURL("recipes/bare-worktrees")}
	for _, part := range want {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("PrepareSandbox error = %v, want it to name %q", err, part)
		}
	}
}
