package projecttrust

import (
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/projectguard"
)

// ComputeGroup reads the project-group inputs consumed in this slice — its
// env, env.secret, and env.secret.yaml — and returns their projection. Secret
// values are never included in the projection, only their names and
// substitution structure. A missing or empty group config dir yields an empty
// projection.
func ComputeGroup(groupDir string) (Projection, error) {
	if groupDir == "" {
		return Projection{}, nil
	}
	identity := projectguard.CaptureGroupDir(groupDir)
	collector := inputCollector{byKey: map[string]Input{}, reads: map[string]projectguard.Approval{}}
	paths := groupInputPaths(groupDir)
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
	projection := collector.projection()
	projection.groupDirIdentity = &identity
	return projection, nil
}

// groupInputPaths returns the three files a project group contributes in this
// slice, under its canonical config dir.
func groupInputPaths(groupDir string) []string {
	scope := configpaths.ConfigScope{Kind: configpaths.ScopeGroup, Dir: resolvedPath(groupDir)}
	return []string{scope.EnvFile(), scope.EnvSecretFile(), scope.EnvSecretYAMLFile()}
}

// GroupGuardLayer guards only the group files ComputeGroup consumes, so another
// scope sharing the directory is not guarded as a group input. Roots use the
// spelled group dir so the guard records the location the readers will name;
// Install adds the symlink-resolved form beside it.
func GroupGuardLayer(groupDir string, projection Projection) GuardLayer {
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
	return GuardLayer{
		Projection:     projection,
		Roots:          nil,
		ExactFileRoots: []string{scope.EnvFile(), scope.EnvSecretFile(), scope.EnvSecretYAMLFile()},
		GroupDirs:      nil,
		GroupLocations: groupLocations,
	}
}
