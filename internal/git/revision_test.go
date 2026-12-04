package git

import (
	"os"
	"path/filepath"
	"testing"

	gogit "github.com/go-git/go-git/v5"
	gogitconfig "github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/testutil"
)

func TestResolveCommitFromTheRepositoryRoot(t *testing.T) {
	root := testutil.InitRepo(t)

	require.NoError(t, ResolveCommit(root, "main"))
}

func TestResolveCommitFromASubdirectory(t *testing.T) {
	root := testutil.InitRepo(t)
	sub := filepath.Join(root, "nested")
	require.NoError(t, os.MkdirAll(sub, 0o755))

	require.NoError(t, ResolveCommit(sub, "main"))
}

// TestResolveCommitResolvesTheCurrentBranchUpstream pins that the bare upstream
// shorthand maps through the branch's remote: the tracked branch is release,
// which has no local ref, so only refs/remotes/origin/release can satisfy it.
func TestResolveCommitResolvesTheCurrentBranchUpstream(t *testing.T) {
	root := testutil.InitRepo(t)
	repo, err := gogit.PlainOpen(root)
	require.NoError(t, err)
	head, err := repo.Head()
	require.NoError(t, err)
	upstream := plumbing.NewRemoteReferenceName("origin", "release")
	require.NoError(t, repo.Storer.SetReference(plumbing.NewHashReference(upstream, head.Hash())))
	require.NoError(t, repo.Storer.SetConfig(configuredBranch(t, repo, &gogitconfig.Branch{
		Name:        "main",
		Remote:      "origin",
		Merge:       plumbing.NewBranchReferenceName("release"),
		Rebase:      "",
		Description: "",
	})))

	require.NoError(t, ResolveCommit(root, "@{u}"))
	require.NoError(t, ResolveCommit(root, "@{upstream}"))
}

func TestResolveCommitResolvesALocalBranchUpstream(t *testing.T) {
	root := testutil.InitRepo(t)
	repo, err := gogit.PlainOpen(root)
	require.NoError(t, err)
	require.NoError(t, repo.Storer.SetConfig(configuredBranch(t, repo, &gogitconfig.Branch{
		Name:        "main",
		Remote:      ".",
		Merge:       plumbing.NewBranchReferenceName("main"),
		Rebase:      "",
		Description: "",
	})))

	require.NoError(t, ResolveCommit(root, "@{u}"))
}

func TestResolveCommitReportsAMissingUpstreamTrackingRef(t *testing.T) {
	root := testutil.InitRepo(t)
	repo, err := gogit.PlainOpen(root)
	require.NoError(t, err)
	require.NoError(t, repo.Storer.SetConfig(configuredBranch(t, repo, &gogitconfig.Branch{
		Name:        "main",
		Remote:      "origin",
		Merge:       plumbing.NewBranchReferenceName("release"),
		Rebase:      "",
		Description: "",
	})))

	require.ErrorIs(t, ResolveCommit(root, "@{u}"), ErrRevisionNotFound)
}

func TestResolveCommitReportsABareUpstreamOnADetachedHead(t *testing.T) {
	root := testutil.InitRepo(t)
	repo, err := gogit.PlainOpen(root)
	require.NoError(t, err)
	head, err := repo.Head()
	require.NoError(t, err)
	require.NoError(t, repo.Storer.SetReference(plumbing.NewHashReference(plumbing.HEAD, head.Hash())))

	require.ErrorIs(t, ResolveCommit(root, "@{u}"), ErrRevisionNotFound)
}

func TestResolveCommitReportsABareUpstreamWithoutConfiguration(t *testing.T) {
	root := testutil.InitRepo(t)

	err := ResolveCommit(root, "@{u}")
	require.ErrorIs(t, err, ErrRevisionNotFound)
}

// configuredBranch returns the repo's config with branch added under its own
// name.
func configuredBranch(t *testing.T, repo *gogit.Repository, branch *gogitconfig.Branch) *gogitconfig.Config {
	t.Helper()
	cfg, err := repo.Config()
	require.NoError(t, err)
	cfg.Branches[branch.Name] = branch
	return cfg
}

func TestResolveCommitReportsAnUnknownRevision(t *testing.T) {
	root := testutil.InitRepo(t)

	err := ResolveCommit(root, "nope")
	require.ErrorIs(t, err, ErrRevisionNotFound)
}

func TestResolveCommitReportsANonRepository(t *testing.T) {
	err := ResolveCommit(t.TempDir(), "main")
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrRevisionNotFound)
}
