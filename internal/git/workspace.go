package git

import (
	"os"
	"path/filepath"
	"strings"
)

// findWorktreeRoot returns the nearest directory at or above cwd that contains a
// .git entry (a directory for a normal checkout, a file for a linked worktree or
// a bare layout's worktree) or is itself a bare git dir (a bare clone into
// "<name>.git"), or "" when none is found.
func findWorktreeRoot(cwd string) string {
	dir := cwd
	for {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		if isNamedBareGitDir(dir) {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// within reports whether child is parent or under it. Existing components
// compare by filesystem identity so a case-insensitive volume matches a
// differently-spelled alias of the same directory; unresolved components compare
// lexically.
func within(parent, child string) bool {
	if child == parent {
		return true
	}
	if !filepath.IsAbs(parent) || !filepath.IsAbs(child) {
		prefix := parent
		if !strings.HasSuffix(prefix, string(filepath.Separator)) {
			prefix += string(filepath.Separator)
		}
		return strings.HasPrefix(child, prefix)
	}
	parentParts := pathComponents(parent)
	childParts := pathComponents(child)
	for i, parentPart := range parentParts {
		if i >= len(childParts) {
			return false
		}
		if parentPart == childParts[i] {
			continue
		}
		parentInfo, parentErr := os.Stat(componentPrefix(parentParts[:i+1]))
		childInfo, childErr := os.Stat(componentPrefix(childParts[:i+1]))
		if parentErr != nil || childErr != nil || !os.SameFile(parentInfo, childInfo) {
			return false
		}
	}
	return true
}

func pathComponents(path string) []string {
	return strings.FieldsFunc(filepath.Clean(path), func(r rune) bool {
		return r == rune(filepath.Separator)
	})
}

func componentPrefix(parts []string) string {
	all := make([]string, 0, len(parts)+1)
	all = append(all, string(filepath.Separator))
	all = append(all, parts...)
	return filepath.Join(all...)
}

// isNamedBareGitDir reports whether dir is a bare repository's git dir under a
// name other than ".git". A bare ".git" dir is skipped: it belongs to the
// project around it, which the walk reaches next through its .git entry. The
// HEAD file keeps a stray "config" with core.bare from passing as a repository.
func isNamedBareGitDir(dir string) bool {
	if filepath.Base(dir) == ".git" {
		return false
	}
	if _, err := os.Stat(filepath.Join(dir, "HEAD")); err != nil {
		return false
	}
	return isBare(dir)
}

// HasCheckoutChild reports whether dir contains an immediate child directory
// that is a checkout (a .git entry) or a bare git dir. It inspects one level
// only and never recurses.
func HasCheckoutChild(dir string) bool {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		child, resolveErr := filepath.EvalSymlinks(filepath.Join(root, entry.Name()))
		if resolveErr != nil || !within(root, child) {
			continue
		}
		info, statErr := os.Stat(child)
		if statErr != nil || !info.IsDir() {
			continue
		}
		if _, err := os.Lstat(filepath.Join(child, ".git")); err == nil {
			return true
		}
		if isNamedBareGitDir(child) {
			return true
		}
	}
	return false
}
