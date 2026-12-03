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

func TestResolveCommitResolvesTheCurrentBranchUpstream(t *testing.T) {
	root := testutil.InitRepo(t)
	repo, err := gogit.PlainOpen(root)
	require.NoError(t, err)
	head, err := repo.Head()
	require.NoError(t, err)

	upstream := plumbing.NewRemoteReferenceName("origin", "main")
	require.NoError(t, repo.Storer.SetReference(plumbing.NewHashReference(upstream, head.Hash())))
	cfg, err := repo.Config()
	require.NoError(t, err)
	cfg.Branches["main"] = &gogitconfig.Branch{
		Name:        "main",
		Remote:      "origin",
		Merge:       plumbing.NewBranchReferenceName("main"),
		Rebase:      "",
		Description: "",
	}
	require.NoError(t, repo.Storer.SetConfig(cfg))

	require.NoError(t, ResolveCommit(root, "@{u}"))
	require.NoError(t, ResolveCommit(root, "@{upstream}"))
}

func TestResolveCommitReportsABareUpstreamWithoutConfiguration(t *testing.T) {
	root := testutil.InitRepo(t)

	err := ResolveCommit(root, "@{u}")
	require.ErrorIs(t, err, ErrRevisionNotFound)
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
