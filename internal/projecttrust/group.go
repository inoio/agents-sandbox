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
// guest-writable home: source inside the group dir or workspace root — and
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
	var groupHomeSources []string
	for _, target := range slices.Sorted(maps.Keys(manifest)) {
		source := homeconfig.ResolveManifestSource(target, manifest[target].Source, scope.Dir)
		if !guestWritable(source, scope.Dir, workspaceRoot) {
			continue
		}
		if err := collector.addHomeSource(source, isSecretHomeSource(source, secretFiles...)); err != nil {
			return Projection{}, err
		}
		groupHomeSources = append(groupHomeSources, source)
	}
	slices.Sort(groupHomeSources)
	groupHomeSources = slices.Compact(groupHomeSources)
	projection := collector.projection()
	projection.groupDirIdentity = &identity
	projection.groupHomeSources = groupHomeSources
	return projection, nil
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
			Projection:     projection,
			Roots:          nil,
			ExactFileRoots: nil,
			GroupDirs:      nil,
			GroupLocations: nil,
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
	names := agent.RegisteredConfigDirNames()
	roots := make([]string, 0, len(names))
	for _, name := range names {
		roots = append(roots, scope.AgentConfigDir(name))
	}
	exactFileRoots := configpaths.ConfigFileCandidates(scope.Dir)
	exactFileRoots = append(exactFileRoots, scope.EnvFile(), scope.EnvSecretFile(), scope.EnvSecretYAMLFile())
	exactFileRoots = append(exactFileRoots, projection.groupHomeSources...)
	return GuardLayer{
		Projection:     projection,
		Roots:          roots,
		ExactFileRoots: exactFileRoots,
		GroupDirs:      nil,
		GroupLocations: groupLocations,
	}
}
