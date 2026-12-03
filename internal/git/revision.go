package git

import (
	"errors"
	"fmt"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
)

// ErrRevisionNotFound reports a revision that does not resolve to a commit
// among the repository's local refs.
var ErrRevisionNotFound = errors.New("revision not found")

// ResolveCommit verifies that revision resolves to a commit in the local
// repository rooted at or above root. It never fetches: the ref must already be
// present locally.
func ResolveCommit(root, revision string) error {
	repo, err := gogit.PlainOpenWithOptions(root, &gogit.PlainOpenOptions{
		DetectDotGit:          true,
		EnableDotGitCommonDir: true,
	})
	if err != nil {
		return err
	}
	resolved := revision
	if isBareUpstreamRevision(revision) {
		upstream, err := currentBranchUpstream(repo)
		if err != nil {
			return fmt.Errorf("%w: %s", ErrRevisionNotFound, revision)
		}
		resolved = upstream.String()
	}
	if _, err := repo.ResolveRevision(plumbing.Revision(resolved)); err != nil {
		return fmt.Errorf("%w: %s", ErrRevisionNotFound, revision)
	}
	return nil
}

// isBareUpstreamRevision reports whether revision is the shorthand for the
// current branch's configured upstream, which go-git's revision parser does not
// recognize.
func isBareUpstreamRevision(revision string) bool {
	return strings.EqualFold(revision, "@{u}") || strings.EqualFold(revision, "@{upstream}")
}

// currentBranchUpstream returns the reference the current branch tracks. It
// reads only the local configuration; a missing branch entry or an unset
// remote/merge pair is an error, matching git's response to a branch without an
// upstream.
func currentBranchUpstream(repo *gogit.Repository) (plumbing.ReferenceName, error) {
	head, err := repo.Head()
	if err != nil {
		return "", err
	}
	if !head.Name().IsBranch() {
		return "", fmt.Errorf("%s is not a branch", head.Name())
	}
	cfg, err := repo.Config()
	if err != nil {
		return "", err
	}
	branch, ok := cfg.Branches[head.Name().Short()]
	if !ok || branch.Remote == "" || branch.Merge == "" {
		return "", fmt.Errorf("branch %s has no upstream", head.Name().Short())
	}
	if branch.Remote == "." {
		return branch.Merge, nil
	}
	return plumbing.NewRemoteReferenceName(branch.Remote, branch.Merge.Short()), nil
}
