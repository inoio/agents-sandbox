package git

import (
	"os"
	"path/filepath"
	"testing"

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
