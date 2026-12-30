package configpaths

import "path/filepath"

// ScopeKind classifies a config scope so callers can tell the generic user
// scope from the per-slug user scope and the project scope without parsing
// paths.
type ScopeKind int

const (
	// ScopeGenericUser is the plain user config dir shared by every project.
	ScopeGenericUser ScopeKind = iota
	// ScopePerSlugUser is the per-slug user config dir, keyed by the repo slug.
	ScopePerSlugUser
	// ScopeProject is the project-local config dir.
	ScopeProject
	// ScopeGroup is an ancestor project-group config dir inside the user's home.
	ScopeGroup
)

// ConfigScope is one config authority in the ordered scope chain. It holds only
// its kind and its base directory — the project scope's base may be relative to
// the CWD — and the file joins are its only behaviors.
type ConfigScope struct {
	Kind ScopeKind
	Dir  string
}

// ConfigScopes returns the ordered config-scope chain for slug: the generic
// user scope, the per-slug user scope (omitted for an empty slug, whose merged
// entries the caller must not place anywhere), then the project scope (omitted
// when paths has no project config dir, see WithoutProjectLayer). The
// order is the merge precedence every config reader follows: later scopes
// override earlier ones. It never includes group scopes; readers opt in through
// ConfigScopesWithGroups until every reader switches.
func ConfigScopes(paths ConfigPaths, slug string) []ConfigScope {
	return buildConfigScopes(paths, slug, false)
}

// ConfigScopesWithGroups is the staging switch that also includes the ancestor
// project-group scopes, ordered outer to inner between the generic user and
// per-slug user scopes. Group scopes survive WithoutProjectLayer and honor
// WithApprovedGroupDirs when paths carries an approval filter.
func ConfigScopesWithGroups(paths ConfigPaths, slug string) []ConfigScope {
	return buildConfigScopes(paths, slug, true)
}

func buildConfigScopes(paths ConfigPaths, slug string, includeGroups bool) []ConfigScope {
	scopes := []ConfigScope{{Kind: ScopeGenericUser, Dir: paths.UserConfigDir()}}
	if includeGroups {
		scopes = append(scopes, groupConfigScopes(paths)...)
	}
	if slug != "" {
		scopes = append(scopes, ConfigScope{Kind: ScopePerSlugUser, Dir: paths.UserSlugConfigDir(slug)})
	}
	if projectDir := paths.ProjectConfigDir(); projectDir != "" {
		scopes = append(scopes, ConfigScope{Kind: ScopeProject, Dir: projectDir})
	}
	return scopes
}

func groupConfigScopes(paths ConfigPaths) []ConfigScope {
	home, err := paths.UserHomeDir()
	if err != nil {
		return nil
	}
	dirs := discoverGroupConfigDirs(paths.WorkspaceRoot(), home)
	scopes := make([]ConfigScope, 0, len(dirs))
	for _, dir := range dirs {
		if !groupApprovedBy(paths, dir) {
			continue
		}
		scopes = append(scopes, ConfigScope{Kind: ScopeGroup, Dir: dir})
	}
	return scopes
}

type groupApproval interface {
	approvedGroup(dir string) bool
}

func groupApprovedBy(paths ConfigPaths, dir string) bool {
	if filter, ok := paths.(groupApproval); ok {
		return filter.approvedGroup(dir)
	}
	return true
}

// WithApprovedGroupDirs returns paths whose ConfigScopesWithGroups emits only
// the group config dirs for which approved reports true. It is how a command's
// group approval keeps unapproved group config out of every reader.
func WithApprovedGroupDirs(paths ConfigPaths, approved func(dir string) bool) ConfigPaths {
	return groupApprovedPaths{ConfigPaths: paths, approved: approved}
}

type groupApprovedPaths struct {
	ConfigPaths

	approved func(dir string) bool
}

func (p groupApprovedPaths) approvedGroup(dir string) bool { return p.approved(dir) }

func (p withoutProjectLayer) approvedGroup(dir string) bool {
	return groupApprovedBy(p.ConfigPaths, dir)
}

// ScopeDirs maps scopes to their directories, preserving order.
func ScopeDirs(scopes []ConfigScope) []string {
	dirs := make([]string, len(scopes))
	for i, scope := range scopes {
		dirs[i] = scope.Dir
	}
	return dirs
}

// EnvFile returns the environment definitions file inside the scope.
func (s ConfigScope) EnvFile() string {
	return filepath.Join(s.Dir, EnvFileName)
}

// EnvSecretFile returns the secret environment definitions file inside the scope.
func (s ConfigScope) EnvSecretFile() string {
	return filepath.Join(s.Dir, EnvSecretFileName)
}

// EnvSecretYAMLFile returns the structured secret file inside the scope.
func (s ConfigScope) EnvSecretYAMLFile() string {
	return filepath.Join(s.Dir, envSecretYAMLFileName)
}

// AgentConfigDir returns the agent's config directory inside the scope.
func (s ConfigScope) AgentConfigDir(name string) string {
	return filepath.Join(s.Dir, name)
}

// HomeFileDirName is the directory under a config scope that holds its
// provisioned home files, so a home: source stays relative to the scope.
const HomeFileDirName = "home"
