package configpaths

import (
	"os"
	"path/filepath"
	"strings"
)

// discoverGroupConfigDirs returns the canonical .agents-sandbox directories of
// the ancestor project groups containing workspaceRoot, ordered outer to inner.
//
// A group is a directory strictly inside home that contains an existing
// .agents-sandbox directory and is neither a git checkout root nor inside one.
// A symlinked .agents-sandbox must resolve inside home and outside
// workspaceRoot, so a project cannot redirect its group's config into its own
// checkout or out of home.
func discoverGroupConfigDirs(workspaceRoot, home string) []string {
	canonicalRoot, rootOK := canonicalGroupPath(workspaceRoot)
	canonicalHome, homeOK := canonicalGroupPath(home)
	if !rootOK || !homeOK {
		return nil
	}
	key := groupDiscoveryKey{workspaceRoot: canonicalRoot, home: canonicalHome}
	workspaceRootMutex.Lock()
	if cached, ok := groupConfigDirCache[key]; ok {
		workspaceRootMutex.Unlock()
		return append([]string(nil), cached...)
	}
	workspaceRootMutex.Unlock()

	dirs := computeGroupConfigDirs(canonicalRoot, canonicalHome)
	workspaceRootMutex.Lock()
	groupConfigDirCache[key] = append([]string(nil), dirs...)
	workspaceRootMutex.Unlock()
	return dirs
}

func computeGroupConfigDirs(workspaceRoot, home string) []string {
	if workspaceRoot == home || !pathWithin(home, workspaceRoot) {
		return nil
	}

	var innerToOuter []string
	for candidate := filepath.Dir(workspaceRoot); candidate != home; candidate = filepath.Dir(candidate) {
		if !pathWithin(home, candidate) {
			break
		}
		configDir, ok := groupConfigDir(candidate, workspaceRoot, home)
		if ok {
			innerToOuter = append(innerToOuter, configDir)
		}
	}
	dirs := make([]string, len(innerToOuter))
	for i := range innerToOuter {
		dirs[len(innerToOuter)-1-i] = innerToOuter[i]
	}
	return dirs
}

func groupConfigDir(candidate, workspaceRoot, home string) (string, bool) {
	if hasGitCheckoutAtOrAbove(candidate, home) {
		return "", false
	}
	configPath := filepath.Join(candidate, ProjectConfigDir)
	info, err := os.Stat(configPath)
	if err != nil || !info.IsDir() {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(configPath)
	if err != nil {
		return "", false
	}
	if resolved == home || !pathWithin(home, resolved) {
		return "", false
	}
	if pathWithin(workspaceRoot, resolved) {
		return "", false
	}
	return resolved, true
}

func hasGitCheckoutAtOrAbove(dir, home string) bool {
	for {
		if hasGitMarker(dir) {
			return true
		}
		if dir == home {
			return false
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false
		}
		dir = parent
	}
}

func hasGitMarker(dir string) bool {
	if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
		return true
	}
	return isBareGitDirMarker(dir)
}

func isBareGitDirMarker(dir string) bool {
	head, err := os.Stat(filepath.Join(dir, "HEAD"))
	if err != nil || head.IsDir() {
		return false
	}
	for _, name := range []string{"objects", "refs"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || !info.IsDir() {
			return false
		}
	}
	return true
}

func canonicalGroupPath(path string) (string, bool) {
	if path == "" {
		return "", false
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", false
	}
	return resolved, true
}

func pathWithin(parent, child string) bool {
	if child == parent {
		return true
	}
	prefix := parent
	if !strings.HasSuffix(prefix, string(filepath.Separator)) {
		prefix += string(filepath.Separator)
	}
	return strings.HasPrefix(child, prefix)
}
