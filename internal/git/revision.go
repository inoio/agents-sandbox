package git

import (
	"bufio"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	gogitconfig "github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
)

// ErrRevisionNotFound reports a revision that does not resolve to a commit
// among the repository's local refs.
var ErrRevisionNotFound = errors.New("revision not found")

// ResolveCommit verifies that revision resolves to a commit in the local
// repository rooted at or above root. It never fetches: the ref must already be
// present locally.
func ResolveCommit(root, revision string) error {
	repo, err := openRepository(root)
	if err != nil {
		return err
	}
	resolved, err := resolveRevision(repo, revision)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrRevisionNotFound, revision)
	}
	if hasNonCommitObjectSelector(resolved) {
		return fmt.Errorf("%w: %s", ErrRevisionNotFound, revision)
	}
	if _, err := repo.ResolveRevision(plumbing.Revision(resolved)); err != nil {
		return fmt.Errorf("%w: %s", ErrRevisionNotFound, revision)
	}
	return nil
}

// objectTypeSelector matches a ^{type} object selector. go-git's revision
// resolver parses it but ignores the type, returning the base commit, so an
// explicit non-commit type must be rejected before delegation. An empty type
// peels to a commit, which is what the resolver returns anyway.
var objectTypeSelector = regexp.MustCompile(`\^\{([a-zA-Z]*)\}`)

func hasNonCommitObjectSelector(revision string) bool {
	for _, match := range objectTypeSelector.FindAllStringSubmatch(revision, -1) {
		if match[1] != "" && match[1] != "commit" {
			return true
		}
	}
	return false
}

// resolveRevision maps the revision shorthands go-git cannot resolve onto a ref
// or hash it can. Every other revision passes through untouched.
func resolveRevision(repo *gogit.Repository, revision string) (string, error) {
	if branchName, ok := upstreamBranchName(revision); ok {
		return branchUpstreamRef(repo, branchName)
	}
	if selector, ok := parseReflogSelector(revision); ok {
		return resolveReflogSelector(repo, selector)
	}
	return revision, nil
}

// upstreamBranchName returns the branch named before an upstream shorthand. An
// empty branch name means the current branch.
func upstreamBranchName(revision string) (string, bool) {
	lower := strings.ToLower(revision)
	for _, suffix := range []string{"@{upstream}", "@{u}"} {
		if strings.HasSuffix(lower, suffix) {
			return revision[:len(revision)-len(suffix)], true
		}
	}
	return "", false
}

// branchUpstreamRef returns the reference a branch tracks. It reads only the
// local configuration and refspecs; a missing branch entry, unset
// remote/merge pair, or remote without a matching fetch refspec is an error,
// matching git's response to a branch without a resolvable upstream.
func branchUpstreamRef(repo *gogit.Repository, branchName string) (string, error) {
	cfg, err := repo.Config()
	if err != nil {
		return "", err
	}
	if branchName == "" || branchName == "HEAD" {
		head, err := repo.Head()
		if err != nil {
			return "", err
		}
		if !head.Name().IsBranch() {
			return "", fmt.Errorf("%s is not a branch", head.Name())
		}
		branchName = head.Name().Short()
	}
	if _, err := repo.Reference(plumbing.NewBranchReferenceName(branchName), false); err != nil {
		return "", fmt.Errorf("%s is not a branch", branchName)
	}
	branch, ok := cfg.Branches[branchName]
	if !ok || branch.Remote == "" || branch.Merge == "" {
		return "", fmt.Errorf("branch %s has no upstream", branchName)
	}
	if branch.Remote == "." {
		return branch.Merge.String(), nil
	}
	return remoteTrackingRef(cfg, branch)
}

// remoteTrackingRef maps the branch's remote-side merge ref through the
// remote's fetch refspec, so a remapped namespace resolves to the right local
// remote-tracking ref.
func remoteTrackingRef(cfg *gogitconfig.Config, branch *gogitconfig.Branch) (string, error) {
	remote, ok := cfg.Remotes[branch.Remote]
	if !ok {
		return "", fmt.Errorf("remote %s is not configured", branch.Remote)
	}
	for _, refspec := range remote.Fetch {
		if refspec.Match(branch.Merge) {
			return refspec.Dst(branch.Merge).String(), nil
		}
	}
	return "", fmt.Errorf("remote %s has no fetch refspec for %s", branch.Remote, branch.Merge)
}

// reflogSelector is a parsed @{n} (depth into the HEAD reflog) or @{-n}
// (previous branch) selector.
type reflogSelector struct {
	depth    int
	checkout bool
}

// parseReflogSelector accepts only the numeric forms go-git parses but cannot
// resolve. Garbage such as "@{x}", "@{}", "@{-}", and "@{-0}" is rejected.
func parseReflogSelector(revision string) (reflogSelector, bool) {
	if !strings.HasPrefix(revision, "@{") || !strings.HasSuffix(revision, "}") {
		return reflogSelector{}, false
	}
	inner := revision[2 : len(revision)-1]
	if inner == "" {
		return reflogSelector{}, false
	}
	if strings.HasPrefix(inner, "-") {
		depth, ok := parseReflogDepth(inner[1:], 1)
		return reflogSelector{depth: depth, checkout: true}, ok
	}
	depth, ok := parseReflogDepth(inner, 0)
	return reflogSelector{depth: depth, checkout: false}, ok
}

// parseReflogDepth accepts only a non-negative decimal integer, so a sign,
// space, or overflow cannot select an entry.
func parseReflogDepth(text string, minimum int) (int, bool) {
	if text == "" {
		return 0, false
	}
	for _, digit := range text {
		if digit < '0' || digit > '9' {
			return 0, false
		}
	}
	depth, err := strconv.Atoi(text)
	if err != nil || depth < minimum {
		return 0, false
	}
	return depth, true
}

// resolveReflogSelector resolves a selector from local reflogs. @{-n} always
// reads logs/HEAD, where checkout entries live; @{n} reads the current branch's
// reflog when attached and logs/HEAD when detached, matching git.
func resolveReflogSelector(repo *gogit.Repository, selector reflogSelector) (string, error) {
	if selector.checkout {
		entries, err := readReflog(repo, "logs/HEAD")
		if err != nil {
			return "", err
		}
		return previousBranch(entries, selector.depth)
	}
	entries, err := depthReflog(repo)
	if err != nil {
		return "", err
	}
	if selector.depth >= len(entries) {
		return "", fmt.Errorf("reflog has %d entries", len(entries))
	}
	return entries[selector.depth].newHash.String(), nil
}

// depthReflog selects the reflog @{n} indexes: the current branch's own reflog
// when attached, or the per-worktree logs/HEAD when detached.
func depthReflog(repo *gogit.Repository) ([]reflogEntry, error) {
	head, err := repo.Head()
	if err != nil {
		return nil, err
	}
	if head.Name().IsBranch() {
		return readReflog(repo, "logs/"+head.Name().String())
	}
	return readReflog(repo, "logs/HEAD")
}

// readReflog returns path newest first so a depth indexes directly. The
// repository's storage resolves the path to the linked worktree's git dir where
// that path is worktree-local.
func readReflog(repo *gogit.Repository, path string) ([]reflogEntry, error) {
	filesystem, ok := repositoryFilesystem(repo)
	if !ok {
		return nil, errors.New("repository storage cannot expose the reflog")
	}
	file, err := openRepositoryFile(filesystem, path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	var entries []reflogEntry
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		if entry, ok := parseReflogEntry(scanner.Text()); ok {
			entries = append(entries, entry)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	for left, right := 0, len(entries)-1; left < right; left, right = left+1, right-1 {
		entries[left], entries[right] = entries[right], entries[left]
	}
	return entries, nil
}

type reflogEntry struct {
	newHash plumbing.Hash
	message string
}

func parseReflogEntry(line string) (reflogEntry, bool) {
	metadata, message, _ := strings.Cut(line, "\t")
	fields := strings.Fields(metadata)
	if len(fields) < 2 || !plumbing.IsHash(fields[1]) {
		return reflogEntry{}, false
	}
	return reflogEntry{newHash: plumbing.NewHash(fields[1]), message: message}, true
}

// previousBranch returns the source of the n-th most recent checkout. Every
// checkout entry counts, including detached-HEAD hashes and since-deleted
// branches; resolution of the selected value is left to the caller, so a
// deleted ref or bad hash fails there exactly as it does in git.
func previousBranch(entries []reflogEntry, depth int) (string, error) {
	seen := 0
	for _, entry := range entries {
		from, ok := checkoutSource(entry.message)
		if !ok {
			continue
		}
		seen++
		if seen == depth {
			return from, nil
		}
	}
	return "", fmt.Errorf("HEAD reflog has no checkout at depth %d", depth)
}

func checkoutSource(message string) (string, bool) {
	const prefix = "checkout: moving from "
	if !strings.HasPrefix(message, prefix) {
		return "", false
	}
	from, _, ok := strings.Cut(strings.TrimPrefix(message, prefix), " to ")
	if !ok || from == "" {
		return "", false
	}
	return from, true
}
