//go:build integration

package prepare

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/vm"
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

// TestPrepareSandboxOutsideWorktreeUsesItsOwnKey pins the design change: a
// worktree outside its checkout (this repo's own
// ~/.local/share/opencode/worktree/<n>/<name> layout) is not refused; it runs as
// its own checkout by hashing its worktree root, so its state key, VM name and
// image tag carry the worktree-root-derived slug rather than the checkout's.
func TestPrepareSandboxOutsideWorktreeUsesItsOwnKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	repo := testutil.InitRepo(t)
	testutil.RunGit(t, repo, "remote", "add", "origin", cloneOrigin)
	outside := filepath.Join(t.TempDir(), "wt")
	testutil.RunGit(t, repo, "worktree", "add", outside)
	recordSharedGitDirOutsideManagedMounts(t, repo, outside)

	identity := mustIdentity(t, outside)
	checkoutIdentity := mustIdentity(t, repo)
	if !identity.OutsideWorktree {
		t.Fatalf("expected %q to resolve as an outside worktree", outside)
	}
	if identity.CheckoutSlug == checkoutIdentity.CheckoutSlug {
		t.Fatalf("outside worktree shares its checkout's slug %q", identity.CheckoutSlug)
	}
	if identity.RepoSlug != checkoutIdentity.RepoSlug {
		t.Errorf("outside worktree repo slug = %q, want the shared %q",
			identity.RepoSlug, checkoutIdentity.RepoSlug)
	}

	inspectedTag := installPrepareSandboxDockerMock(t)
	ui := termiotest.NewTestMock(t)

	t.Chdir(outside)
	key := state.Key{Slug: identity.CheckoutSlug, Agent: "opencode2"}
	seedMatchingHomeState(t, key)
	mock := installPrepareSandboxMSBMock(t)

	session, err := PrepareSandbox(
		context.Background(),
		sandboxRunOptions(t, options.RunOptions{Agent: "opencode2"}),
		false,
		&ui,
	)
	if err != nil {
		t.Fatalf("PrepareSandbox in an outside worktree: %v", err)
	}
	defer session.Cleanup()

	if got := session.Key(); got != key {
		t.Errorf("session key = %+v, want the worktree-root-derived %+v", got, key)
	}
	if got := createdProjectVMNames(mock); len(got) != 1 || got[0] != vm.ProjectVMName(key) {
		t.Errorf("created sandboxes = %v, want the worktree-root-derived %q",
			got, vm.ProjectVMName(key))
	}
	if *inspectedTag != naming.DockerImageRef(identity.CheckoutSlug, "opencode2") {
		t.Errorf("image tag = %q, want the worktree-root-derived tag", *inspectedTag)
	}
	// The slug is only half the identity: /workspace must bind the worktree
	// root — not the checkout it shares a common dir with, and not the cwd.
	worktreeRoot, err := filepath.EvalSymlinks(outside)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", outside, err)
	}
	mountConfig := createdProjectVMConfig(t, mock, vm.ProjectVMName(key))
	if got := mountConfig.Mounts[mounts.WorkspaceMountPath].Bind; got != worktreeRoot {
		t.Errorf("%s mount source = %q, want the worktree root %q", mounts.WorkspaceMountPath, got, worktreeRoot)
	}
	assertSharedGitDirMountWired(t, identity, mountConfig.Mounts)
}

// recordSharedGitDirOutsideManagedMounts rewrites the worktree's .git file to
// reach the shared git dir through a symlink under /var/tmp. t.TempDir lies
// under the managed /tmp guest mount on Linux, where the shared git dir cannot
// be mounted, so without this the test could not observe the mount (#426).
func recordSharedGitDirOutsideManagedMounts(t *testing.T, repo, worktree string) {
	t.Helper()
	//nolint:usetesting // t.TempDir lies under the managed /tmp guest mount on Linux
	linkDir, err := os.MkdirTemp("/var/tmp", "agents-sandbox-test-")
	if err != nil {
		t.Skipf("no writable /var/tmp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(linkDir) })
	link := filepath.Join(linkDir, "repo")
	if err := os.Symlink(repo, link); err != nil {
		t.Fatalf("symlink %q: %v", link, err)
	}
	gitdir := filepath.Join(link, ".git", "worktrees", filepath.Base(worktree))
	if err := os.WriteFile(filepath.Join(worktree, ".git"), []byte("gitdir: "+gitdir+"\n"), 0o644); err != nil {
		t.Fatalf("rewrite %s/.git: %v", worktree, err)
	}
}

// assertSharedGitDirMountWired checks that PrepareSandbox binds an outside
// worktree's shared git dir at the path its .git file records (#426).
func assertSharedGitDirMountWired(t *testing.T, identity git.Identity, volumes map[string]msb.MountConfig) {
	t.Helper()
	if got := volumes[identity.RecordedSharedGitDir].Bind; got != identity.SharedGitDir {
		t.Errorf("%s mount source = %q, want the shared git dir %q",
			identity.RecordedSharedGitDir, got, identity.SharedGitDir)
	}
}

func TestResolveIdentityAndMountsAddsSharedGitDirMount(t *testing.T) {
	repo := testutil.InitRepo(t)
	outside := filepath.Join(t.TempDir(), "wt")
	testutil.RunGit(
		t,
		repo,
		"worktree",
		"add",
		outside,
	) //testenv:allow fixture creates a real worktree for identity resolution

	// Move the recorded shared git dir path outside the managed /tmp guest
	// mount so the resolver accepts it as a mount target.
	//nolint:usetesting // t.TempDir lies under the managed /tmp guest mount on Linux
	linkDir, err := os.MkdirTemp("/var/tmp", "agents-sandbox-test-")
	if err != nil {
		t.Skipf("no writable /var/tmp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(linkDir) })
	link := filepath.Join(linkDir, "repo")
	if err := os.Symlink(repo, link); err != nil {
		t.Fatalf("symlink %q: %v", link, err)
	}
	gitdir := filepath.Join(link, ".git", "worktrees", filepath.Base(outside))
	if err := os.WriteFile(filepath.Join(outside, ".git"), []byte("gitdir: "+gitdir+"\n"), 0o644); err != nil {
		t.Fatalf("rewrite .git: %v", err)
	}
	t.Chdir(outside)

	opts := resolvedRunOptions(t, options.RunOptions{Agent: "opencode2"})
	ui := termiotest.NewTestMock(t)
	session, err := resolveIdentityAndMounts(&opts, &ui)
	if err != nil {
		t.Fatalf("resolveIdentityAndMounts: %v", err)
	}
	if !session.identity.OutsideWorktree {
		t.Fatal("identity.OutsideWorktree = false, want true")
	}
	mount, ok := opts.Mounts[session.identity.RecordedSharedGitDir]
	if !ok {
		t.Fatalf("opts.Mounts = %+v, want a mount at %q", opts.Mounts, session.identity.RecordedSharedGitDir)
	}
	if mount.Source != session.identity.SharedGitDir {
		t.Errorf("shared git dir mount source = %q, want %q", mount.Source, session.identity.SharedGitDir)
	}
	if mount.Readonly {
		t.Error("shared git dir mount is read-only, want read-write")
	}
}
