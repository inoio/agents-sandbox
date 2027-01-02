package projecttrust

import (
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/homeconfig"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// ComputeGroup reads the project-group inputs consumed in this slice — its
// launcher config file and home: manifest, env, env.secret, env.secret.yaml,
// every file under each registered agent's config dir tree, and each
// guest-writable home: source inside the group root or workspace root — and
// returns their projection. Secret values are never included in the projection,
// only their names and substitution structure. Missing dirs contribute nothing;
// a missing group config dir yields an empty projection.
func ComputeGroup(groupDir, workspaceRoot string) (Projection, error) {
	if groupDir == "" {
		return Projection{}, nil
	}
	identity := projectguard.CaptureGroupDir(groupDir)
	collector := inputCollector{byKey: map[string]Input{}, reads: map[string]projectguard.Approval{}}
	scope := configpaths.ConfigScope{Kind: configpaths.ScopeGroup, Dir: resolvedPath(groupDir)}
	manifest, err := collector.addGroupLauncherConfigFile(scope.Dir)
	if err != nil {
		return Projection{}, err
	}
	for _, name := range agent.RegisteredConfigDirNames() {
		if err := collector.addTree(scope.AgentConfigDir(name)); err != nil {
			return Projection{}, err
		}
	}
	workspaceScope := configpaths.ConfigScope{
		Kind: configpaths.ScopeProject,
		Dir:  filepath.Join(workspaceRoot, configpaths.ProjectConfigDir),
	}
	secretFiles := []string{
		scope.EnvSecretFile(), scope.EnvSecretYAMLFile(),
		workspaceScope.EnvSecretFile(), workspaceScope.EnvSecretYAMLFile(),
	}
	paths := []string{scope.EnvFile(), scope.EnvSecretFile(), scope.EnvSecretYAMLFile()}
	adders := map[string]func(string, []byte){
		paths[0]: collector.addEnv,
		paths[1]: collector.addSecrets(legacySecretSpecs),
		paths[2]: collector.addSecrets(yamlSecretSpecs),
	}
	for _, path := range paths {
		if err := collector.addParsedFile(path, adders[path]); err != nil {
			return Projection{}, err
		}
	}
	groupRoot := filepath.Dir(scope.Dir)
	var groupHomeSources []string
	var groupWorkspaceSources []string
	groupHomeLocations := make(map[string]projectguard.ExactFileRoot)
	for _, target := range slices.Sorted(maps.Keys(manifest)) {
		source := homeconfig.ResolveManifestSource(target, manifest[target].Source, scope.Dir)
		inGroupRoot := guestWritable(source, groupRoot)
		inWorkspace := guestWritable(source, workspaceRoot)
		if !inGroupRoot && !inWorkspace {
			continue
		}
		if _, captured := groupHomeLocations[source]; !captured {
			groupHomeLocations[source] = projectguard.CaptureExactFileRoot(source)
		}
		if err := collector.addHomeSource(source, isSecretHomeSource(source, secretFiles...)); err != nil {
			return Projection{}, err
		}
		groupHomeSources = append(groupHomeSources, source)
		if !inGroupRoot && inWorkspace {
			groupWorkspaceSources = append(groupWorkspaceSources, source)
		}
	}
	slices.Sort(groupHomeSources)
	groupHomeSources = slices.Compact(groupHomeSources)
	slices.Sort(groupWorkspaceSources)
	groupWorkspaceSources = slices.Compact(groupWorkspaceSources)
	projection := collector.projection()
	projection.groupDirIdentity = &identity
	projection.groupHomeSources = groupHomeSources
	projection.groupWorkspaceSources = groupWorkspaceSources
	projection.groupHomeLocations = groupHomeLocations
	return projection, nil
}

// SplitGroup separates the group projection into the shared part keyed by the
// canonical group config dir and the workspace-only part keyed by both the
// group dir and the current workspace root. Workspace-only inputs are the home:
// sources guest-writable through the workspace root but not the group root, so
// approving one project does not overwrite another's approval.
func (p Projection) SplitGroup() (Projection, Projection) {
	workspacePaths := make(map[string]bool, len(p.groupWorkspaceSources))
	for _, source := range p.groupWorkspaceSources {
		workspacePaths[filepath.Clean(source)] = true
	}
	shared := emptyProjection()
	workspace := emptyProjection()
	shared.groupDirIdentity = p.groupDirIdentity
	shared.Inputs, workspace.Inputs = splitByWorkspace(p.Inputs, workspacePaths, func(input Input) string {
		return input.Path
	})
	shared.reads, workspace.reads = splitReadsByWorkspace(p.reads, workspacePaths)
	shared.groupHomeSources, workspace.groupHomeSources = splitByWorkspace(
		p.groupHomeSources, workspacePaths, func(source string) string { return source },
	)
	shared.groupHomeLocations, workspace.groupHomeLocations = splitLocationsByWorkspace(
		p.groupHomeLocations, workspacePaths,
	)
	workspace.groupWorkspaceSources = slices.Clone(p.groupWorkspaceSources)
	return shared, workspace
}

func emptyProjection() Projection {
	return Projection{
		Inputs: nil, reads: map[string]projectguard.Approval{}, groupDirIdentity: nil,
		groupHomeSources: nil, groupWorkspaceSources: nil, groupHomeLocations: nil,
	}
}

func splitByWorkspace[T any](
	items []T, workspacePaths map[string]bool, path func(T) string,
) ([]T, []T) {
	var shared, workspace []T
	for _, item := range items {
		if workspacePaths[filepath.Clean(path(item))] {
			workspace = append(workspace, item)
		} else {
			shared = append(shared, item)
		}
	}
	return shared, workspace
}

func splitReadsByWorkspace(
	reads map[string]projectguard.Approval, workspacePaths map[string]bool,
) (map[string]projectguard.Approval, map[string]projectguard.Approval) {
	shared := make(map[string]projectguard.Approval)
	workspace := make(map[string]projectguard.Approval)
	for path, approval := range reads {
		if workspacePaths[filepath.Clean(path)] {
			workspace[path] = approval
		} else {
			shared[path] = approval
		}
	}
	return shared, workspace
}

func splitLocationsByWorkspace(
	locations map[string]projectguard.ExactFileRoot, workspacePaths map[string]bool,
) (map[string]projectguard.ExactFileRoot, map[string]projectguard.ExactFileRoot) {
	var shared, workspace map[string]projectguard.ExactFileRoot
	for source, location := range locations {
		if workspacePaths[filepath.Clean(source)] {
			if workspace == nil {
				workspace = make(map[string]projectguard.ExactFileRoot)
			}
			workspace[source] = location
		} else {
			if shared == nil {
				shared = make(map[string]projectguard.ExactFileRoot)
			}
			shared[source] = location
		}
	}
	return shared, workspace
}

// addGroupLauncherConfigFile adds the keys of the group's first existing
// config file as one launcher config input and its home: manifest, both parsed
// from one read. A group without a config file adds nothing; read and parse
// errors are returned unchanged.
func (c inputCollector) addGroupLauncherConfigFile(groupDir string) (homeconfig.Manifest, error) {
	return c.addConfigFileWith(groupDir, viperconfig.ParseGroupLayerSettings, groupSettingEntries)
}

// groupSettingEntries renders a group launcher config projection: its resolved
// values and explicit nulls plus one raw-key entry per leaf of the decoded
// document, keyed by its JSON-encoded key-segment path. Every raw leaf,
// shadowed values and nulls included, is bound into the approval digest, and a
// literal dotted key stays distinct from the nested path with the same spelling.
func groupSettingEntries(settings viperconfig.LayerSettings) []string {
	entries := settingEntries(settings)
	for _, leaf := range settings.RawLeaves {
		keyPath, _ := json.Marshal(leaf.KeyPath)
		value, _ := json.Marshal(leaf.Value)
		entries = append(entries, fmt.Sprintf("raw-key %s: %s", keyPath, value))
	}
	slices.Sort(entries)
	return entries
}

// GroupGuardLayer guards the group inputs ComputeGroup consumes: the launcher
// config, home sources, env, and secret files through exact-file roots, and
// each registered agent's config dir as an exact subtree root. The whole group
// directory is not a root, so another scope sharing the directory keeps its
// unrelated files readable. Roots use the spelled group dir so the guard
// records the location the readers will name; Install adds the symlink-resolved
// form beside it. An empty group dir yields the projection with no roots.
func GroupGuardLayer(groupDir string, projection Projection) GuardLayer {
	if groupDir == "" {
		return GuardLayer{
			Projection:         projection,
			Roots:              nil,
			ExactFileRoots:     nil,
			GroupDirs:          nil,
			GroupLocations:     nil,
			ExactFileLocations: nil,
		}
	}
	scope := configpaths.ConfigScope{Kind: configpaths.ScopeGroup, Dir: groupDir}
	var groupLocations []projectguard.GroupDir
	if groupDir != "" {
		identity := projection.groupDirIdentity
		if identity == nil {
			captured := projectguard.CaptureGroupDir(groupDir)
			identity = &captured
		}
		groupLocations = []projectguard.GroupDir{*identity}
	}
	var roots []string
	for _, name := range agent.RegisteredConfigDirNames() {
		roots = append(roots, scope.AgentConfigDir(name))
	}
	exactFileRoots := configpaths.ConfigFileCandidates(scope.Dir)
	exactFileRoots = append(exactFileRoots, scope.EnvFile(), scope.EnvSecretFile(), scope.EnvSecretYAMLFile())
	exactFileRoots = append(exactFileRoots, projection.groupHomeSources...)
	var exactFileLocations []projectguard.ExactFileRoot
	for _, source := range projection.groupHomeSources {
		if captured, ok := projection.groupHomeLocations[source]; ok {
			exactFileLocations = append(exactFileLocations, captured)
		} else {
			exactFileLocations = append(exactFileLocations, projectguard.CaptureExactFileRoot(source))
		}
	}
	return GuardLayer{
		Projection:         projection,
		Roots:              roots,
		ExactFileRoots:     exactFileRoots,
		GroupDirs:          nil,
		GroupLocations:     groupLocations,
		ExactFileLocations: exactFileLocations,
	}
}
