package git

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-git/go-billy/v5"
	"github.com/go-git/go-billy/v5/osfs"
	gogit "github.com/go-git/go-git/v5"
	gogitconfig "github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/storage"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/testutil"
)

type testStorer struct {
	storage.Storer

	config     *gogitconfig.Config
	configErr  error
	filesystem billy.Filesystem
}

func (s testStorer) Config() (*gogitconfig.Config, error) {
	return s.config, s.configErr
}

func (s testStorer) Filesystem() billy.Filesystem {
	return s.filesystem
}

type configOnlyStorer struct {
	storage.Storer

	config    *gogitconfig.Config
	configErr error
}

func (s configOnlyStorer) Config() (*gogitconfig.Config, error) {
	return s.config, s.configErr
}

type referenceErrorStorer struct {
	storage.Storer

	config *gogitconfig.Config
}

func (s referenceErrorStorer) Config() (*gogitconfig.Config, error) {
	return s.config, nil
}

func (s referenceErrorStorer) Reference(plumbing.ReferenceName) (*plumbing.Reference, error) {
	return nil, plumbing.ErrReferenceNotFound
}

func TestLocalDotGitDirLayouts(t *testing.T) {
	t.Run("git directory", func(t *testing.T) {
		root := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(root, ".git"), 0o755))

		dir, worktree, err := localDotGitDir(root)
		require.NoError(t, err)
		require.Equal(t, filepath.Join(root, ".git"), dir)
		require.NotNil(t, worktree)
	})

	t.Run("git file records an absolute directory", func(t *testing.T) {
		base := t.TempDir()
		gitDir := filepath.Join(base, "gitdir")
		worktreeRoot := filepath.Join(base, "worktree")
		require.NoError(t, os.MkdirAll(gitDir, 0o755))
		require.NoError(t, os.MkdirAll(worktreeRoot, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(worktreeRoot, ".git"), []byte("gitdir: "+gitDir), 0o600))

		dir, worktree, err := localDotGitDir(worktreeRoot)
		require.NoError(t, err)
		require.Equal(t, gitDir, dir)
		require.NotNil(t, worktree)
	})

	t.Run("git file records a relative directory", func(t *testing.T) {
		root := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(root, "gitdir"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(root, ".git"), []byte("gitdir: gitdir"), 0o600))

		dir, _, err := localDotGitDir(root)
		require.NoError(t, err)
		require.Equal(t, filepath.Join(root, "gitdir"), dir)
	})

	t.Run("malformed git file", func(t *testing.T) {
		root := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(root, ".git"), []byte("not a gitdir"), 0o600))

		_, _, err := localDotGitDir(root)
		require.Error(t, err)
	})

	t.Run("bare git directory", func(t *testing.T) {
		root := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(root, "HEAD"), []byte("ref: refs/heads/main"), 0o600))

		dir, worktree, err := localDotGitDir(root)
		require.NoError(t, err)
		require.Equal(t, root, dir)
		require.Nil(t, worktree)
	})

	t.Run("no repository", func(t *testing.T) {
		_, _, err := localDotGitDir(t.TempDir())
		require.ErrorIs(t, err, gogit.ErrRepositoryNotExists)
	})
}

func TestRepositoryCommonDir(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		require.Empty(t, repositoryCommonDir(t.TempDir()))
	})
	t.Run("empty", func(t *testing.T) {
		root := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(root, "commondir"), []byte("\n"), 0o600))
		require.Empty(t, repositoryCommonDir(root))
	})
	t.Run("relative", func(t *testing.T) {
		root := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(root, "commondir"), []byte("../shared"), 0o600))
		require.Equal(t, filepath.Join(root, "..", "shared"), repositoryCommonDir(root))
	})
	t.Run("absolute", func(t *testing.T) {
		root := t.TempDir()
		shared := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(root, "commondir"), []byte(shared), 0o600))
		require.Equal(t, shared, repositoryCommonDir(root))
	})
}

func TestOpenRepositoryToleratingNegativeFetchInALinkedWorktree(t *testing.T) {
	base := testutil.InitRepo(t)
	writeRepoConfig(t, base, `
[remote "origin"]
	url = https://example.invalid/repo.git
	fetch = +refs/heads/*:refs/remotes/origin/*
	fetch = ^refs/heads/archive/*
`)

	worktreeRoot := t.TempDir()
	worktreeGitDir := filepath.Join(base, ".git", "worktrees", "linked")
	require.NoError(t, os.MkdirAll(worktreeGitDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(worktreeGitDir, "commondir"), []byte("../.."), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(worktreeGitDir, "HEAD"), []byte("ref: refs/heads/main"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(worktreeRoot, ".git"), []byte("gitdir: "+worktreeGitDir), 0o600))

	require.NoError(t, ResolveCommit(worktreeRoot, "main"))
}

func TestOpenRepositoryToleratingNegativeFetchErrors(t *testing.T) {
	t.Run("absolute path", func(t *testing.T) {
		original := repositoryAbsolutePath
		repositoryAbsolutePath = func(string) (string, error) { return "", errors.New("abs boom") }
		t.Cleanup(func() { repositoryAbsolutePath = original })

		_, err := openRepositoryToleratingNegativeFetch(t.TempDir())
		require.Error(t, err)
	})

	t.Run("local git dir", func(t *testing.T) {
		root := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(root, ".git"), []byte("not a gitdir"), 0o600))

		_, err := openRepositoryToleratingNegativeFetch(root)
		require.Error(t, err)
	})
}

func TestTolerantConfigStorerConfig(t *testing.T) {
	t.Run("underlying config succeeds", func(t *testing.T) {
		want := gogitconfig.NewConfig()
		got, err := (tolerantConfigStorer{Storer: testStorer{config: want}}).Config()
		require.NoError(t, err)
		require.Same(t, want, got)
	})

	t.Run("no filesystem", func(t *testing.T) {
		cause := errors.New("config boom")
		_, err := (tolerantConfigStorer{Storer: configOnlyStorer{configErr: cause}}).Config()
		require.ErrorIs(t, err, cause)
	})

	t.Run("config file open failure", func(t *testing.T) {
		cause := errors.New("config boom")
		_, err := (tolerantConfigStorer{Storer: testStorer{
			configErr:  cause,
			filesystem: osfs.New(t.TempDir()),
		}}).Config()
		require.ErrorIs(t, err, cause)
	})

	t.Run("sanitized config still invalid", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(
			t,
			os.WriteFile(filepath.Join(dir, "config"), []byte("[remote \"origin\"]\n\tfetch = bad\n"), 0o600),
		)
		cause := errors.New("config boom")
		_, err := (tolerantConfigStorer{Storer: testStorer{
			configErr:  cause,
			filesystem: osfs.New(dir),
		}}).Config()
		require.ErrorIs(t, err, cause)
	})

	t.Run("sanitized config succeeds", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "config"), []byte(
			"[remote \"origin\"]\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n\tfetch = ^refs/heads/archive/*\n",
		), 0o600))
		_, err := (tolerantConfigStorer{Storer: testStorer{
			configErr:  errors.New("config boom"),
			filesystem: osfs.New(dir),
		}}).Config()
		require.NoError(t, err)
	})
}

func TestTolerantConfigStorerFilesystemWithoutProvider(t *testing.T) {
	storer := tolerantConfigStorer{Storer: configOnlyStorer{}}
	require.Nil(t, storer.Filesystem())
}

func TestRepositoryFilesystemWithoutProvider(t *testing.T) {
	repo := &gogit.Repository{Storer: configOnlyStorer{}}
	_, ok := repositoryFilesystem(repo)
	require.False(t, ok)
}
