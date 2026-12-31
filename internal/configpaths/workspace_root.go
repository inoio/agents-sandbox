package configpaths

import (
	"os"
	"path/filepath"
	"sync"
)

// WorkspaceRootLocator returns the host directory a working directory binds at
// /workspace: a checkout root, a bare checkout root, an outside worktree root
// (deprecated compatibility for non-launch commands, eligible for removal in
// 0.10.0), or the resolved directory itself when it is not in a repository.
// git.BindRoot is the production implementation.
type WorkspaceRootLocator func(cwd string) (string, bool)

type workspaceRootLookup struct {
	root string
	ok   bool
}

type groupDiscoveryKey struct {
	workspaceRoot string
	home          string
}

var (
	workspaceRootMutex   sync.Mutex
	workspaceRootLocator WorkspaceRootLocator = canonicalWorkspaceRoot
	workspaceRootCache                        = map[string]workspaceRootLookup{}
	groupConfigDirCache                       = map[groupDiscoveryKey][]string{}
)

func canonicalWorkspaceRoot(cwd string) (string, bool) {
	absolute, err := filepath.Abs(cwd)
	if err != nil {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", false
	}
	return resolved, true
}

// UseWorkspaceRootLocator installs the locator the real resolver asks for the
// workspace root. The composition root installs git.BindRoot; a nil locator
// restores the default that canonicalizes the CWD. Installing a locator drops
// cached lookups and group discoveries, since both depend on it.
func UseWorkspaceRootLocator(locator WorkspaceRootLocator) {
	workspaceRootMutex.Lock()
	defer workspaceRootMutex.Unlock()
	if locator == nil {
		locator = canonicalWorkspaceRoot
	}
	workspaceRootLocator = locator
	workspaceRootCache = map[string]workspaceRootLookup{}
	groupConfigDirCache = map[groupDiscoveryKey][]string{}
}

// GetWorkspaceRootLocator returns the installed locator so a test helper can
// restore the previous one on cleanup.
//
//deadcode:ignore reason="test seam: only the configpathstest package reads the installed locator"
func GetWorkspaceRootLocator() WorkspaceRootLocator {
	workspaceRootMutex.Lock()
	defer workspaceRootMutex.Unlock()
	return workspaceRootLocator
}

func lookupWorkspaceRoot(cwd string) (string, bool) {
	workspaceRootMutex.Lock()
	defer workspaceRootMutex.Unlock()
	if lookup, cached := workspaceRootCache[cwd]; cached {
		return lookup.root, lookup.ok
	}
	root, ok := workspaceRootLocator(cwd)
	workspaceRootCache[cwd] = workspaceRootLookup{root: root, ok: ok}
	return root, ok
}

// WorkspaceRoot returns the host directory the current working directory binds
// at /workspace, or "" when the directory or locator cannot resolve it. Group
// discovery anchors on it so a bare checkout uses its bare root and an outside
// worktree its own location.
func (c *realConfigPaths) WorkspaceRoot() string {
	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}
	root, ok := lookupWorkspaceRoot(cwd)
	if !ok {
		return ""
	}
	return root
}
