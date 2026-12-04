package git

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-git/go-billy/v5"
	"github.com/go-git/go-billy/v5/osfs"
	gogit "github.com/go-git/go-git/v5"
	gogitconfig "github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/storage"
	"github.com/go-git/go-git/v5/storage/filesystem"
	"github.com/go-git/go-git/v5/storage/filesystem/dotgit"
)

// Test seams for filesystem failures the default suite cannot provoke.
var (
	repositoryAbsolutePath = filepath.Abs
	openRepositoryFile     = func(filesystem billy.Filesystem, path string) (billy.File, error) {
		return filesystem.Open(path)
	}
)

// openRepository opens the repository containing root. go-git's normal opener
// always parses .git/config, and its parser rejects a valid negative fetch
// refspec (^refs/...): the file must be tolerated so a plain revision resolves
// in such a checkout. The tolerant opener is a fallback, so every repository
// go-git can open normally keeps using its opener.
func openRepository(root string) (*gogit.Repository, error) {
	repo, err := gogit.PlainOpenWithOptions(root, &gogit.PlainOpenOptions{
		DetectDotGit:          true,
		EnableDotGitCommonDir: true,
	})
	if err == nil {
		return repo, nil
	}
	tolerant, tolerantErr := openRepositoryToleratingNegativeFetch(root)
	if tolerantErr != nil {
		return nil, err
	}
	return tolerant, nil
}

func openRepositoryToleratingNegativeFetch(root string) (*gogit.Repository, error) {
	absoluteRoot, err := repositoryAbsolutePath(root)
	if err != nil {
		return nil, err
	}
	worktreeRoot := findWorktreeRoot(absoluteRoot)
	if worktreeRoot == "" {
		return nil, gogit.ErrRepositoryNotExists
	}
	dotGitDir, worktree, err := localDotGitDir(worktreeRoot)
	if err != nil {
		return nil, err
	}
	dotGitFS := osfs.New(dotGitDir)
	repositoryFS := dotGitFS
	if commonDir := repositoryCommonDir(dotGitDir); commonDir != "" {
		repositoryFS = dotgit.NewRepositoryFilesystem(dotGitFS, osfs.New(commonDir))
	}
	storer := filesystem.NewStorage(repositoryFS, cache.NewObjectLRUDefault())
	return gogit.Open(tolerantConfigStorer{Storer: storer}, worktree)
}

// localDotGitDir returns the worktree's own git dir and working-tree filesystem.
// A linked worktree's git dir is the per-worktree directory recorded in .git,
// not the shared common dir.
func localDotGitDir(worktreeRoot string) (string, billy.Filesystem, error) {
	dotGitPath := filepath.Join(worktreeRoot, ".git")
	info, err := os.Stat(dotGitPath)
	switch {
	case err == nil && info.IsDir():
		return dotGitPath, osfs.New(worktreeRoot), nil
	case err == nil:
		recorded, ok := gitdirFile(worktreeRoot)
		if !ok {
			return "", nil, fmt.Errorf("read git dir from %s", dotGitPath)
		}
		if !filepath.IsAbs(recorded) {
			recorded = filepath.Join(worktreeRoot, recorded)
		}
		return recorded, osfs.New(worktreeRoot), nil
	}
	if _, err := os.Stat(filepath.Join(worktreeRoot, "HEAD")); err == nil {
		return worktreeRoot, nil, nil
	}
	return "", nil, gogit.ErrRepositoryNotExists
}

func repositoryCommonDir(dotGitDir string) string {
	data, err := os.ReadFile(filepath.Join(dotGitDir, "commondir"))
	if err != nil {
		return ""
	}
	commonDir := strings.TrimSpace(string(data))
	if commonDir == "" {
		return ""
	}
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(dotGitDir, commonDir)
	}
	return commonDir
}

// tolerantConfigStorer parses the config again after removing negative fetch
// refspecs when the normal parser rejects it. Positive refspecs and every other
// setting are preserved.
type tolerantConfigStorer struct {
	storage.Storer
}

func (s tolerantConfigStorer) Config() (*gogitconfig.Config, error) {
	cfg, err := s.Storer.Config()
	if err == nil {
		return cfg, nil
	}
	data, readErr := s.configBytes()
	if readErr != nil {
		return nil, err
	}
	cfg = gogitconfig.NewConfig()
	if unmarshalErr := cfg.Unmarshal(stripNegativeFetchRefspecs(data)); unmarshalErr != nil {
		return nil, err
	}
	return cfg, nil
}

func (s tolerantConfigStorer) Filesystem() billy.Filesystem {
	filesystemStorer, ok := s.Storer.(interface{ Filesystem() billy.Filesystem })
	if !ok {
		return nil
	}
	return filesystemStorer.Filesystem()
}

func (s tolerantConfigStorer) configBytes() ([]byte, error) {
	filesystem := s.Filesystem()
	if filesystem == nil {
		return nil, errors.New("repository storage cannot expose its config")
	}
	file, err := openRepositoryFile(filesystem, "config")
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(file)
}

func stripNegativeFetchRefspecs(data []byte) []byte {
	lines := strings.Split(string(data), "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		key, value, ok := strings.Cut(line, "=")
		if ok && strings.EqualFold(strings.TrimSpace(key), "fetch") &&
			strings.HasPrefix(strings.TrimSpace(value), "^") {
			continue
		}
		kept = append(kept, line)
	}
	return []byte(strings.Join(kept, "\n"))
}

// repositoryFilesystem returns the storer filesystem when it exposes one.
func repositoryFilesystem(repo *gogit.Repository) (billy.Filesystem, bool) {
	filesystemStorer, ok := repo.Storer.(interface{ Filesystem() billy.Filesystem })
	if !ok {
		return nil, false
	}
	filesystem := filesystemStorer.Filesystem()
	return filesystem, filesystem != nil
}
