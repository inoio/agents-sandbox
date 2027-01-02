package reprovision

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/inoio/agents-sandbox/internal/agent"
	config "github.com/inoio/agents-sandbox/internal/configmerge"
	cp "github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/homeconfig"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// evalProvisionRules is indirect because a direct call cannot fail (the copy
// callback only records files in memory), so only a substitute reaches the
// provisioning-error path.
var evalProvisionRules = agent.EvalProvisionRules

// VMHomeDir is the sandbox home mount point. It is fixed by the project VM
// layout regardless of the configured runtime user.
const VMHomeDir = mounts.VMHomeDir

// ConfigSource is the resolved launcher config dirs for an agent. UserDirs holds
// every user scope's config dir in precedence order (generic, project groups
// outer to inner, per-slug), and UserDirKinds carries the matching scope kind
// for each entry in order. ProjectDir holds the project scope's. Fallback is the
// legacy dir name actually in use, or "" when the primary dirs are used.
// PrimaryUserDirs/PrimaryUserDirKinds/PrimaryProjectDir are the primary
// (non-fallback) dirs the agent migrates to, carried from resolution so a caller
// need not re-derive (and re-validate) them.
type ConfigSource struct {
	UserDirs            []string
	UserDirKinds        []cp.ScopeKind
	ProjectDir          string
	Fallback            string
	PrimaryUserDirs     []string
	PrimaryUserDirKinds []cp.ScopeKind
	PrimaryProjectDir   string
}

// ResolveConfigSource picks the agent's launcher config dirs from the ordered
// config scopes. Every non-project scope (generic user, project groups, and
// per-slug user) is a user scope in order and contributes its kind parallel to
// its dir. The primary namespace wins when its dir exists in any scope;
// otherwise the first alias whose dir exists in any scope is used for every scope.
// When nothing exists the primary dirs are returned and Fallback is empty. The
// choice is one global decision: a group or per-slug primary dir drops a generic
// legacy dir rather than letting each scope choose independently.
func ResolveConfigSource(a agent.Agent, scopes []cp.ConfigScope) (ConfigSource, error) {
	names, err := agent.ConfigDirNames(a)
	if err != nil {
		return ConfigSource{}, err
	}
	userScopes, projectScope, hasProject := splitConfigScopes(scopes)
	userKinds := make([]cp.ScopeKind, len(userScopes))
	for i, scope := range userScopes {
		userKinds[i] = scope.Kind
	}
	userCandidates := make([][]string, len(names))
	projectCandidates := make([]string, len(names))
	for i, name := range names {
		for _, scope := range userScopes {
			userCandidates[i] = append(userCandidates[i], absoluteAgentConfigDir(scope, name))
		}
		if hasProject {
			projectCandidates[i] = absoluteAgentConfigDir(projectScope, name)
		}
	}
	src := ConfigSource{
		UserDirs:            userCandidates[0],
		UserDirKinds:        userKinds,
		ProjectDir:          projectCandidates[0],
		Fallback:            "",
		PrimaryUserDirs:     userCandidates[0],
		PrimaryUserDirKinds: userKinds,
		PrimaryProjectDir:   projectCandidates[0],
	}
	primaryExists, err := anyDirExists(candidateDirs(userCandidates[0], projectCandidates[0])...)
	if err != nil {
		return ConfigSource{}, err
	}
	if primaryExists {
		return src, nil
	}
	// gomutants:disable-next-line INTEGER_DECREMENT reason="starting at 0 re-checks the primary pair, which was just found absent without an error, so the result is the same"
	for i := 1; i < len(userCandidates); i++ {
		exists, err := anyDirExists(candidateDirs(userCandidates[i], projectCandidates[i])...)
		if err != nil {
			return ConfigSource{}, err
		}
		if exists {
			src.UserDirs = userCandidates[i]
			src.ProjectDir = projectCandidates[i]
			src.Fallback = names[i]
			return src, nil
		}
	}
	return src, nil
}

// splitConfigScopes separates the project scope from the user scopes. The project
// scope is the last one ConfigScopes emits, but it is found by kind so a caller
// passing a subset still gets the user dirs in order.
func splitConfigScopes(scopes []cp.ConfigScope) ([]cp.ConfigScope, cp.ConfigScope, bool) {
	userScopes := make([]cp.ConfigScope, 0, len(scopes))
	var projectScope cp.ConfigScope
	hasProject := false
	for _, scope := range scopes {
		if scope.Kind == cp.ScopeProject {
			projectScope = scope
			hasProject = true
		} else {
			userScopes = append(userScopes, scope)
		}
	}
	return userScopes, projectScope, hasProject
}

// absoluteAgentConfigDir returns the agent's config dir under scope as an
// absolute path. The project scope's dir may be relative to the CWD, while
// candidate rendering and stats need absolute paths. filepath.Abs only fails
// when the CWD cannot be read, which can only affect a relative project scope
// dir; that degrades to the relative candidate, mirroring ProjectConfigDirAbs.
func absoluteAgentConfigDir(scope cp.ConfigScope, name string) string {
	dir := scope.AgentConfigDir(name)
	abs, err := filepath.Abs(dir)
	if err != nil {
		return dir
	}
	return abs
}

// candidateDirs returns the user candidates followed by the project candidate.
func candidateDirs(userDirs []string, projectDir string) []string {
	var dirs []string
	dirs = append(dirs, userDirs...)
	if projectDir != "" {
		dirs = append(dirs, projectDir)
	}
	return dirs
}

// anyDirExists reports whether any path names an existing directory. Every
// candidate is tried, so an unreadable candidate in one scope does not hide a
// usable one in another; a stat error other than "not exist" is remembered
// and surfaced only when no candidate exists, rather than being treated as
// absent or aborting the search.
func anyDirExists(dirs ...string) (bool, error) {
	var statErr error
	for _, d := range dirs {
		info, err := os.Stat(d)
		switch {
		case err == nil:
			if info.IsDir() {
				return true, nil
			}
		case errors.Is(err, fs.ErrNotExist):
			// absent in this scope; try the next
		default:
			if statErr == nil {
				statErr = fmt.Errorf("stat config dir %q: %w", d, err)
			}
		}
	}
	return false, statErr
}

// describeConfigScopes renders every user scope dir and the project dir. Each
// user dir is labelled group when its parallel scope kind is ScopeGroup and user
// otherwise. When onlyExisting is set, scopes whose dir is absent are omitted
// rather than named as if read.
func describeConfigScopes(
	userDirs []string,
	userKinds []cp.ScopeKind,
	projectDir string,
	onlyExisting bool,
) string {
	var parts []string
	for i, dir := range userDirs {
		if onlyExisting && !IsDir(dir) {
			continue
		}
		label := "user"
		if i < len(userKinds) && userKinds[i] == cp.ScopeGroup {
			label = "group"
		}
		parts = append(parts, fmt.Sprintf("%s: %q", label, dir))
	}
	if projectDir != "" && (!onlyExisting || IsDir(projectDir)) {
		parts = append(parts, fmt.Sprintf("project: %q", projectDir))
	}
	if len(parts) == 0 {
		return "(none)"
	}
	return strings.Join(parts, ", ")
}

// SourceDirs returns the user and project config dirs actually read for the
// resolved source. They come straight from the source so display can never
// diverge from what was read; the seam builds candidates absolute, so all are
// absolute.
func SourceDirs(src ConfigSource) ([]string, string) {
	return src.UserDirs, src.ProjectDir
}

// noLauncherConfigDir reports whether the agent has no launcher config dir in any
// scope: no primary dir exists and no legacy fallback was found.
func noLauncherConfigDir(src ConfigSource) bool {
	if src.Fallback != "" {
		return false
	}
	if slices.ContainsFunc(src.PrimaryUserDirs, IsDir) {
		return false
	}
	return !IsDir(src.PrimaryProjectDir)
}

// suggestedSnippetDir returns the generic user config dir, home-relative, when
// the agent has no launcher config dir yet, so a new user learns where agent
// settings go; "" otherwise.
func suggestedSnippetDir(src ConfigSource, hostHome string) string {
	if !noLauncherConfigDir(src) || len(src.PrimaryUserDirs) == 0 {
		return ""
	}
	dir := src.PrimaryUserDirs[0]
	// A failed Rel returns "", which is not local either.
	if rel, _ := filepath.Rel(hostHome, dir); filepath.IsLocal(rel) {
		return filepath.Join("~", rel)
	}
	return dir
}

// IsDir reports whether path names an existing directory.
func IsDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// HomeDeclaration names the home: entry and config file that declared a home
// file.
type HomeDeclaration struct {
	Key        string
	ConfigFile string
}

// ConfigFiles holds the merged agent config, the set of home files to
// provision into the VM, the default drop-in copy from the host, and the VM
// paths to remove so stale host config cannot shadow the merged config.
type ConfigFiles struct {
	HasSnippets bool   // whether any agent snippet existed
	Merged      []byte // merged agent config content
	MergedPath  string // VM path of the agent's main config ("" without a config merger)
	// MergedBasePath records the launcher's content last written to MergedPath,
	// the base of the next reconciliation ("" without a config merger).
	MergedBasePath string
	Sources        []string                // host snippet paths merged into Merged
	Skipped        []config.SkippedSnippet // matching snippets skipped on read or parse
	Source         ConfigSource            // resolved launcher config-dir pair (with legacy fallback marker)
	HomeFiles      map[string][]byte       // VM absolute path -> content (from the home: key)
	// HomeDeclarations maps each home file's VM path to the home: entry that
	// declared it.
	HomeDeclarations map[string]HomeDeclaration
	// KeepLogin marks the home files written only while their target holds no
	// renewing login (the home: entry's keep-login).
	KeepLogin       map[string]bool
	Provisioned     map[string][]byte      // VM absolute path -> content (drop-in copy)
	Mirror          map[string][]byte      // VM absolute path -> content (verbatim <agent> mirror)
	MirrorHostPaths map[string]string      // VM absolute path -> host source path (verbatim <agent> mirror)
	Modes           map[string]os.FileMode // VM absolute path -> ordinary file permission bits
	Remove          []string               // VM absolute paths to delete before writing
	// BindMounts are the configured guest bind mounts. Main-config
	// reconciliation and stale-file cleanup skip paths that resolve at or
	// beneath their guest targets, and the mount-conflict errors name the
	// mount as its declaring details. The prepare stage sets them.
	BindMounts mounts.Mounts
	// Retired are VM absolute paths earlier drop-in rules copied into the VM.
	// Provision deletes them; Materialize does not, because its target is a
	// machine where the agent itself may write them.
	Retired []string
	Hooks   []homeconfig.HookSpec // home hooks (all phases) to run at vm.SetUpSandbox
	// HostHome is the host home the drop-in copies from. Materialize never
	// deletes a file in it.
	HostHome string
	// StateDefaults are keys merged into the agent's own state files.
	StateDefaults []StateDefault
	// SuggestedSnippetDir is the generic user config dir for the agent, shown
	// home-relative, when the agent has no launcher config dir in any scope yet;
	// "" otherwise.
	SuggestedSnippetDir string
	Keys                []string // merged config path first (when snippets exist), then the remaining VM paths sorted
}

// configSubject materializes the agent facts the config pipeline needs, derived
// once from the agent instead of re-asserted and re-derived per builder: the
// merger's VM config path, snippet pattern and config-file family, and the
// provisioner's drop-in rules. The builders consume this value, so the merged
// config path and the mirror's base directory cannot diverge between them.
type configSubject struct {
	merger         agent.ConfigMerger    // nil when the agent does not merge snippets
	provisioner    agent.Provisioner     // nil when the agent does not provision host config
	vmHome         string                // VM home the paths below were derived against
	vmConfigPath   string                // merged config's VM path ("" without a merger)
	snippetPattern string                // host snippet glob ("" without a merger)
	familyNames    []string              // config filenames the merged config supersedes
	provisionRules []agent.ProvisionRule // drop-in copy rules
	retiredPaths   []string              // home-relative files earlier drop-in rules copied
}

// resolveConfigSubject reads the agent's config capabilities once: the merger's
// VM config path (against vmHome), snippet pattern and config-file family, and
// the provisioner's rules. An agent with neither capability yields the zero
// subject, so the builders keep their no-merger/no-provisioner behavior.
func resolveConfigSubject(a agent.Resolved, vmHome string) configSubject {
	var subject configSubject
	subject.vmHome = vmHome
	if a.ConfigMerger != nil {
		subject.merger = a.ConfigMerger
		subject.vmConfigPath = a.ConfigMerger.VMConfigPath(vmHome)
		subject.snippetPattern = a.ConfigMerger.SnippetPattern()
		subject.familyNames = a.ConfigMerger.ConfigFileNames()
	}
	if a.Provisioner != nil {
		subject.provisioner = a.Provisioner
		subject.provisionRules = a.Provisioner.ProvisionRules()
		if retirer, ok := a.Provisioner.(agent.ProvisionRetirer); ok {
			subject.retiredPaths = retirer.RetiredProvisionPaths()
		}
	}
	return subject
}

// LoadConfigFiles builds the desired VM state for the given agent using the
// host home from the config-paths seam. The agent determines its own config
// directories. It warns once per agent config snippet skipped on read or parse,
// naming the file, and does not fail.
func LoadConfigFiles(
	a agent.Resolved,
	configSlug string,
	ui termio.Logger,
	provisionHostConfig bool,
) (*ConfigFiles, error) {
	hostHome, _ := cp.Get().UserHomeDir()
	cf, err := LoadConfigFilesForHost(a, configSlug, hostHome, VMHomeDir, ui, provisionHostConfig)
	if err != nil {
		return nil, err
	}
	for _, s := range cf.Skipped {
		ui.Warnf("skipping agent config snippet %s: %v", s.Path, s.Err)
	}
	return cf, nil
}

// LoadConfigFilesForHost builds the desired VM state for the given agent with
// explicit host and VM home directories: the merged agent config, the home
// files (from the home: key of the config files), and the default drop-in copy of the
// agent's host config (per its provision rules, unless host config provisioning
// is disabled). The merged agent config is read from every config scope in
// precedence order (generic user, project groups outer to inner, per-slug user
// when configSlug is set, then project), with later scopes overriding earlier
// ones. Home files and hooks remain group-free in this slice: they are read from
// the group-free config scopes (generic user, per-slug user when configSlug is
// set, then project). It warns about any home source that does not exist on the
// host and about malformed provision rules. Home files and the merged config
// override provisioned defaults for the same VM path. The agent's merged-config
// path is reserved: a home target colliding with it is rejected.
func LoadConfigFilesForHost(
	a agent.Resolved,
	configSlug string,
	hostHome, vmHome string,
	ui termio.Logger,
	provisionHostConfig bool,
) (*ConfigFiles, error) {
	paths := cp.Get()
	scopes := cp.ConfigScopesWithGroups(paths, configSlug)
	src, err := ResolveConfigSource(a.Profile, scopes)
	if err != nil {
		return nil, err
	}
	scopeDirs := cp.ScopeDirs(cp.ConfigScopes(paths, configSlug))
	subject := resolveConfigSubject(a, vmHome)
	merged, err := subject.buildMergedConfig(src, nil)
	if err != nil {
		return nil, err
	}
	reserved, err := reservedHomeTargets(merged.path, vmHome)
	if err != nil {
		return nil, err
	}
	hooks, err := loadHooks(scopeDirs, vmHome, reserved)
	if err != nil {
		return nil, err
	}
	homeFiles, homeModes, keepLogin, homeDeclarations, err := loadHomeFiles(scopeDirs, vmHome, reserved, ui)
	if err != nil {
		return nil, err
	}
	provisioned, modes, err := subject.loadProvisioned(hostHome, ui, provisionHostConfig)
	if err != nil {
		return nil, err
	}
	stateDefaults := stateDefaultsFor(a.Profile, vmHome)
	loadLauncherTables(stateDefaults, orderedSourceDirs(src), ui)

	mirrorEntries := subject.buildMirror(src, stateOwnedFiles(stateDefaults)...)
	mirror, mirrorModes := mirrorMaps(mirrorEntries)
	mirrorHostPaths := make(map[string]string, len(mirrorEntries))
	for path, entry := range mirrorEntries {
		mirrorHostPaths[path] = entry.HostPath
	}
	subject.applyPrecedence(provisioned, homeFiles, mirror, modes, mirrorModes, homeModes, merged.hasSnippets)
	for path := range mirrorHostPaths {
		if _, ok := mirror[path]; !ok {
			delete(mirrorHostPaths, path)
		}
	}
	ensureHookExecutable(modes, hooks)
	// Remove the main config's siblings so a stale one cannot shadow it. The
	// main config itself is reconciled, not removed: the launcher owns only the
	// keys it writes, so the agent's own settings survive.
	remove := configFileFamilyPaths(merged.path, subject.familyNames)
	// A home target is never removed: an attach does not write it again, and its
	// keep-login check reads the current content.
	remove = slices.DeleteFunc(withoutPath(remove, merged.path), func(path string) bool {
		return isExplicitTarget(path, []map[string][]byte{homeFiles})
	})
	keys := configKeys(merged.path, merged.hasSnippets, homeFiles, mirror, provisioned)
	if src.Fallback != "" {
		legacyUserDirs, legacyProject := SourceDirs(src)
		ui.Warnf(
			"agent %s is reading launcher config from the legacy %q dir (%s); "+
				"a %q dir in any user or project scope switches all scopes, so copy everything you need in one go into the %q namespace (%s): "+
				"a partial copy will not fall back for the rest. The guest ~/.config/opencode path is unchanged.",
			a.Profile.Name(),
			src.Fallback,
			describeConfigScopes(legacyUserDirs, src.UserDirKinds, legacyProject, true),
			a.Profile.ConfigDirName(),
			a.Profile.ConfigDirName(),
			describeConfigScopes(src.PrimaryUserDirs, src.PrimaryUserDirKinds, src.PrimaryProjectDir, false),
		)
	}
	// A reader that tolerates a failed guarded read (the merge records a
	// skipped snippet) cannot return partial config as success: callers such as
	// `config provision --target` materialize it.
	if violation := projectguard.Violation(); violation != nil {
		return nil, violation
	}
	return &ConfigFiles{
		HasSnippets:         merged.hasSnippets,
		Merged:              merged.content,
		MergedPath:          merged.path,
		MergedBasePath:      mainConfigBasePath(vmHome, merged.path),
		Sources:             merged.sources,
		Skipped:             merged.skipped,
		Source:              src,
		HomeFiles:           homeFiles,
		HomeDeclarations:    homeDeclarations,
		KeepLogin:           keepLogin,
		Provisioned:         provisioned,
		Mirror:              mirror,
		MirrorHostPaths:     mirrorHostPaths,
		Modes:               modes,
		Remove:              remove,
		BindMounts:          nil,
		Retired:             subject.retiredDestinations(homeFiles, mirror),
		Hooks:               hooks,
		HostHome:            hostHome,
		Keys:                keys,
		StateDefaults:       stateDefaults,
		SuggestedSnippetDir: suggestedSnippetDir(src, hostHome),
	}, nil
}

// reservedHomeTargets returns the VM-relative merged-config path, if any, that
// home targets may not collide with.
func reservedHomeTargets(mergedPath, vmHome string) ([]string, error) {
	if mergedPath == "" {
		return nil, nil
	}
	rel, err := filepath.Rel(vmHome, mergedPath)
	if err != nil {
		return nil, fmt.Errorf("derive reserved home target: %w", err)
	}
	return []string{rel}, nil
}

// loadHomeFiles builds the home files and their modes from the ordered config
// scope dirs, warning about any home source missing on the host.
func loadHomeFiles(
	dirs []string,
	vmHome string,
	reserved []string,
	ui termio.Logger,
) (map[string][]byte, map[string]os.FileMode, map[string]bool, map[string]HomeDeclaration, error) {
	homeSources, missing, _, err := homeconfig.BuildHomeFilesWithModes(
		dirs,
		vmHome,
		reserved,
	)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("build home files: %w", err)
	}
	for _, src := range missing {
		ui.Warnf("home source %q does not exist on the host; skipping", src)
	}
	homeFiles := make(map[string][]byte, len(homeSources))
	homeModes := make(map[string]os.FileMode, len(homeSources))
	keepLogin := map[string]bool{}
	declarations := make(map[string]HomeDeclaration, len(homeSources))
	for path, source := range homeSources {
		homeFiles[path] = source.Data
		homeModes[path] = source.Mode
		declarations[path] = HomeDeclaration{Key: source.Key, ConfigFile: source.ConfigFile}
		if source.KeepLogin {
			keepLogin[path] = true
		}
	}
	return homeFiles, homeModes, keepLogin, declarations, nil
}

// loadHooks builds the merged home hooks from the ordered config scope dirs.
func loadHooks(dirs []string, vmHome string, reserved []string) ([]homeconfig.HookSpec, error) {
	hooks, err := homeconfig.BuildHooks(
		dirs,
		vmHome,
		reserved,
	)
	if err != nil {
		return nil, fmt.Errorf("build hooks: %w", err)
	}
	return hooks, nil
}

// ensureHookExecutable adds the owner-execute bit to every home-hook target
// so the VM can execute it directly (the kernel applies the script's shebang)
// even when the host source is not marked executable.
func ensureHookExecutable(modes map[string]os.FileMode, hooks []homeconfig.HookSpec) {
	for _, h := range hooks {
		mode := modes[h.Target]
		if mode == 0 {
			mode = 0o600
		}
		modes[h.Target] = mode | 0o100
	}
}

// loadProvisioned evaluates the subject's provision rules into the drop-in copy
// maps, unless host config provisioning is disabled.
func (s configSubject) loadProvisioned(
	hostHome string,
	ui termio.Logger,
	enabled bool,
) (map[string][]byte, map[string]os.FileMode, error) {
	provisioned := make(map[string][]byte)
	modes := make(map[string]os.FileMode)
	if !enabled || s.provisioner == nil {
		// gomutants:disable-next-line RETURN_ZERO reason="callers only range over, index and delete from the map, so an empty and a nil map behave the same"
		return provisioned, modes, nil
	}
	for _, w := range agent.ValidateProvisionRules(s.provisionRules) {
		ui.Warnf("provision rule: %s", w)
	}
	onCopy := func(dst string, data []byte, mode os.FileMode) error {
		provisioned[dst] = data
		modes[dst] = mode
		return nil
	}
	if _, err := evalProvisionRules(s.provisionRules, hostHome, s.vmHome, onCopy); err != nil {
		return nil, nil, fmt.Errorf("eval provision rules: %w", err)
	}
	return provisioned, modes, nil
}

// applyPrecedence resolves the config sources that can supply the same VM path
// so the precedence contract holds, highest priority first:
//
//	merged config, home files  >  mirror  >  drop-in copy
//
// The merged config and a home file cannot collide: a home target at the
// merged-config path is rejected as reserved. The subject's merged-config path
// is the one the merge builder wrote to, so this is the single statement of
// which source wins. It is the only place the mirror and home file modes are
// installed.
func (s configSubject) applyPrecedence(
	provisioned, homeFiles, mirror map[string][]byte,
	modes, mirrorModes, homeModes map[string]os.FileMode,
	hasSnippets bool,
) {
	// Home files override the drop-in copy.
	for path := range homeFiles {
		delete(provisioned, path)
	}
	// The harness reads its config-file family together, so with snippets a
	// copied host file of any of those names would add to the merged config.
	if hasSnippets {
		for _, path := range configFileFamilyPaths(s.vmConfigPath, s.familyNames) {
			delete(provisioned, path)
			delete(modes, path)
		}
	}
	// The mirror's modes take effect, then the home files' modes are applied
	// last so they win over both the drop-in copy and the mirror.
	maps.Copy(modes, mirrorModes)
	// The mirror overrides the drop-in copy.
	for path := range mirror {
		delete(provisioned, path)
	}
	// Home files and the merged config override the mirror.
	for path := range homeFiles {
		delete(mirror, path)
	}
	if hasSnippets {
		delete(mirror, s.vmConfigPath)
		delete(modes, s.vmConfigPath)
	}
	maps.Copy(modes, homeModes)
}

// configKeys returns the VM paths to provision and compare: the merged config
// (when snippets exist) first, then the home/mirror/drop-in paths sorted. It is
// the sole ordering authority for ConfigFiles.Keys — callers must not re-sort,
// or the merged config would no longer lead. The map-backed inputs are
// unordered, so the remainder must be sorted to keep Keys stable across runs.
func configKeys(mergedPath string, hasSnippets bool, homeFiles, mirror, provisioned map[string][]byte) []string {
	rest := make([]string, 0, len(homeFiles)+len(provisioned)+len(mirror))
	for p := range homeFiles {
		rest = append(rest, p)
	}
	for p := range mirror {
		rest = append(rest, p)
	}
	for p := range provisioned {
		rest = append(rest, p)
	}
	sort.Strings(rest)
	if hasSnippets {
		return append([]string{mergedPath}, rest...)
	}
	return rest
}

// configFileFamilyPaths returns the VM paths of the config files in the merged
// config's directory (the given names) that would otherwise merge into (or
// shadow) it.
func configFileFamilyPaths(mergedPath string, names []string) []string {
	dir := filepath.Dir(mergedPath)
	paths := make([]string, 0, len(names))
	for _, name := range names {
		paths = append(paths, filepath.Join(dir, name))
	}
	return paths
}

// mergedConfig is the outcome of merging an agent's snippet files: the
// destination VM path, the merged content, the snippet source paths, and
// whether any snippet existed.
type mergedConfig struct {
	path        string
	content     []byte
	sources     []string
	skipped     []config.SkippedSnippet
	hasSnippets bool
}

// orderedSourceDirs returns the source's dirs lowest precedence first: every
// user scope dir, then the project dir. It is candidateDirs over the source's
// fields, so the "user dirs then project" ordering rule has one home.
func orderedSourceDirs(src ConfigSource) []string {
	return candidateDirs(src.UserDirs, src.ProjectDir)
}

// buildMergedConfig merges the subject's snippet files into a single config.
// Every agent in the registry implements ConfigMerger, so a non-merger subject
// produces an empty mergedConfig.
func (s configSubject) buildMergedConfig(src ConfigSource, overrides map[string][]byte) (mergedConfig, error) {
	if s.merger == nil {
		return mergedConfig{}, nil
	}
	built, err := config.BuildMergedOverriding(
		s.vmConfigPath,
		s.snippetPattern,
		orderedSourceDirs(src),
		"", overrides,
	)
	if err != nil {
		return mergedConfig{}, fmt.Errorf("merge agent config: %w", err)
	}
	return mergedConfig{
		path:        s.vmConfigPath,
		content:     built.Content,
		sources:     built.Sources,
		skipped:     built.Skipped,
		hasSnippets: built.HasSnippets,
	}, nil
}

// buildMirror returns the verbatim mirror files for the subject: every file in
// the user and project <agent> config dirs that is neither a top-level snippet
// match nor a top-level config-family name, keyed by VM path under the agent's
// VM config directory. A subject without a merger has no mirror.
func (s configSubject) buildMirror(src ConfigSource, excludedFiles ...string) map[string]config.MirrorEntry {
	if s.merger == nil {
		// gomutants:disable-next-line RETURN_ZERO reason="the caller only ranges over the map, so an empty and a nil map read the same"
		return map[string]config.MirrorEntry{}
	}
	entries := config.ScanMirror(
		s.snippetPattern,
		slices.Concat(s.familyNames, excludedFiles),
		orderedSourceDirs(src),
		filepath.Dir(s.vmConfigPath),
	)
	mirror := make(map[string]config.MirrorEntry, len(entries))
	for _, e := range entries {
		mirror[e.VMPath] = e
	}
	return mirror
}

func mirrorMaps(entries map[string]config.MirrorEntry) (map[string][]byte, map[string]os.FileMode) {
	mirror := make(map[string][]byte, len(entries))
	modes := make(map[string]os.FileMode, len(entries))
	for path, entry := range entries {
		mirror[path] = entry.Data
		modes[path] = entry.Mode
	}
	return mirror, modes
}

// retiredDestinations returns the VM paths of the files earlier drop-in rules
// copied and the current ones no longer select. A path a home: entry or the
// mirror writes is left to that explicit target, so a keep-login check still
// sees its current content.
func (s configSubject) retiredDestinations(explicitTargets ...map[string][]byte) []string {
	destinations := make([]string, 0, len(s.retiredPaths))
	for _, retiredPath := range s.retiredPaths {
		destination := filepath.Join(s.vmHome, retiredPath)
		if !isExplicitTarget(destination, explicitTargets) {
			destinations = append(destinations, destination)
		}
	}
	return destinations
}

func isExplicitTarget(destination string, explicitTargets []map[string][]byte) bool {
	for _, targets := range explicitTargets {
		if _, ok := targets[destination]; ok {
			return true
		}
	}
	return false
}

// HostFile is one host file the drop-in provisioning would copy.
type HostFile struct {
	HostPath string
	VMPath   string
	Merged   bool // reconciled as the agent's main config
	Skipped  bool // not copied, because snippets supply the config
}

// MirrorFile is one host file the verbatim config-dir mirror would provision.
type MirrorFile struct {
	HostPath string
	VMPath   string
}

// Describe returns the merged config, the snippet sources, the host drop-in
// files, the verbatim mirror files (host path → VM path), the matching snippets
// skipped on read or parse, and the resolved config source for agent a, without
// touching a VM.
func Describe(
	a agent.Agent,
	configSlug, hostHome, vmHome string,
	ui termio.Logger,
	provisionHostConfig bool,
) ([]byte, []string, []HostFile, []MirrorFile, []config.SkippedSnippet, ConfigSource, error) {
	resolved := agent.Resolve(a)
	cf, err := LoadConfigFilesForHost(resolved, configSlug, hostHome, vmHome, ui, provisionHostConfig)
	if err != nil {
		return nil, nil, nil, nil, nil, ConfigSource{}, err
	}
	subject := resolveConfigSubject(resolved, vmHome)
	hostFiles := subject.hostFilesFromProvisioner(hostHome, cf)
	return cf.Merged, cf.Sources, hostFiles,
		subject.mirrorFilesFromConfig(cf.Source, stateOwnedFiles(cf.StateDefaults)...),
		cf.Skipped, cf.Source, nil
}

// mirrorFilesFromConfig returns the mirror display records for the subject.
func (s configSubject) mirrorFilesFromConfig(src ConfigSource, excludedFiles ...string) []MirrorFile {
	if s.merger == nil {
		return nil
	}
	entries := config.ScanMirror(
		s.snippetPattern,
		slices.Concat(s.familyNames, excludedFiles),
		orderedSourceDirs(src),
		filepath.Dir(s.vmConfigPath),
	)
	files := make([]MirrorFile, 0, len(entries))
	for _, e := range entries {
		files = append(files, MirrorFile{HostPath: e.HostPath, VMPath: e.VMPath})
	}
	return files
}

// hostFilesFromProvisioner walks the subject's provision rules against hostHome
// and records each host file they select, marking the agent's main config
// (reconciled with the agent's own settings) and, with snippets, the skipped
// config-file family. Every other file is copied verbatim. It never modifies any
// state.
func (s configSubject) hostFilesFromProvisioner(hostHome string, cf *ConfigFiles) []HostFile {
	if s.provisioner == nil {
		return nil
	}
	var skipped []string
	if cf.HasSnippets {
		skipped = configFileFamilyPaths(cf.MergedPath, s.familyNames)
	}
	var files []HostFile
	_, _ = agent.EvalProvisionRules(
		s.provisionRules,
		hostHome,
		s.vmHome,
		func(dst string, _ []byte, _ os.FileMode) error {
			isSkipped := slices.Contains(skipped, dst)
			files = append(files, HostFile{
				HostPath: hostPathForDst(dst, hostHome, s.vmHome),
				VMPath:   dst,
				Merged:   !isSkipped && dst == cf.MergedPath,
				Skipped:  isSkipped,
			})
			return nil
		},
	)
	return files
}

// hostPathForDst reverses a VM destination path to the corresponding host path,
// since provision rules copy host → VM at the same relative path.
func hostPathForDst(dst, hostHome, vmHome string) string {
	rel := strings.TrimPrefix(dst, vmHome)
	return filepath.Join(hostHome, strings.TrimPrefix(rel, string(filepath.Separator)))
}

// ReadVMConfig reads the given absolute VM paths, returning a map of path to
// content for files that exist.
func ReadVMConfig(ctx context.Context, sb msb.SandboxExecutor, paths []string, ui termio.Logger) map[string][]byte {
	result := make(map[string][]byte)
	for _, p := range paths {
		data, err := sb.FS().Read(ctx, p)
		if err != nil {
			ui.Verbosef("read %s failed: %v", p, err)
			continue
		}
		result[p] = data
		ui.Verbosef("OK: %s (%d bytes)", p, len(data))
	}
	return result
}

// ComparedPaths returns the VM paths ChangedAgentConfigPaths reads: Keys, and
// the main config's recorded base when there is one.
func (cf *ConfigFiles) ComparedPaths() []string {
	if cf.MergedBasePath == "" {
		return cf.Keys
	}
	return append(slices.Clone(cf.Keys), cf.MergedBasePath)
}

// ChangedAgentConfigPaths returns the guest paths whose agent config differs
// from the VM state: the merged config first (compared semantically), then the
// verbatim mirror files that differ or are missing (byte-for-byte), sorted. Any
// returned path triggers a daemon restart. Home and drop-in files are
// intentionally ignored and never restart the daemon: home files apply at the
// next VM start, drop-in files are written on every run. The merged config is compared with the launcher's
// recorded base (vmData[cf.MergedBasePath]), so the agent's own writes to its
// main config are not a change; a VM with no recorded base compares the file
// itself, except for a keyless launcher document, which owns nothing and so is
// a change only when a base was recorded (see changedMergedPath).
func ChangedAgentConfigPaths(cf *ConfigFiles, vmData map[string][]byte) []string {
	var changed []string
	if cf.HasSnippets {
		changed = append(changed, changedMergedPath(cf, vmData)...)
	}
	var mirrorChanged []string
	for path, want := range cf.Mirror {
		got, ok := vmData[path]
		if !ok || !bytes.Equal(want, got) {
			mirrorChanged = append(mirrorChanged, path)
		}
	}
	sort.Strings(mirrorChanged)
	return append(changed, mirrorChanged...)
}

// changedMergedPath reports the merged config path when it differs from the VM
// state, using the shared keyless rule. A launcher document with no keys owns
// nothing (configmerge.LauncherContent) and is not recorded as a base, so it
// reports a change only when a base exists (the launcher dropped keys it
// previously wrote); otherwise the agent's own writes to the file are not a
// change. A launcher with content is compared with its recorded base, or with
// the VM file when no base exists.
func changedMergedPath(cf *ConfigFiles, vmData map[string][]byte) []string {
	if launcher, err := config.LauncherContent(cf.MergedPath, cf.Merged); err == nil && len(launcher) == 0 {
		if _, recorded := vmData[cf.MergedBasePath]; recorded {
			return []string{cf.MergedPath}
		}
		return nil
	}
	vm, ok := vmData[cf.MergedBasePath]
	if !ok {
		vm, ok = vmData[cf.MergedPath]
	}
	// gomutants:disable-next-line BRANCH_IF,EXPRESSION_REMOVE reason="DocumentsEqual fails to parse a missing (nil) VM document against any non-empty merged one, so it already reports the difference"
	if !ok || !config.DocumentsEqual(cf.MergedPath, cf.Merged, vm) {
		return []string{cf.MergedPath}
	}
	// gomutants:disable-next-line RETURN_ZERO reason="no change is an empty result"
	return nil
}

// withoutPath returns paths without path.
func withoutPath(paths []string, path string) []string {
	return slices.DeleteFunc(paths, func(candidate string) bool { return candidate == path })
}
