package git

import (
	"errors"
	"fmt"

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
	if _, err := repo.ResolveRevision(plumbing.Revision(revision)); err != nil {
		return fmt.Errorf("%w: %s", ErrRevisionNotFound, revision)
	}
	return nil
}
