package git

// BindRoot reports the host directory cwd binds at /workspace: the enclosing
// checkout root or bare root, the outside worktree's own root (deprecated
// compatibility for non-launch commands, eligible for removal in 0.10.0), or
// the resolved directory when cwd is not in a repository. It reports false when
// cwd cannot be resolved.
func BindRoot(cwd string) (string, bool) {
	identity, err := ResolveIdentity(cwd)
	if err != nil {
		return "", false
	}
	return identity.BindRoot, true
}
