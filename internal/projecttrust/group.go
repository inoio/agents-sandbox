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
	dir := resolvedPath(groupDir)
	collector := inputCollector{byKey: map[string]Input{}, reads: map[string]projectguard.Approval{}}
	scope := configpaths.ConfigScope{Kind: configpaths.ScopeGroup, Dir: dir}
	for path, add := range map[string]func(string, []byte){
		scope.EnvFile():           collector.addEnv,
		scope.EnvSecretFile():     collector.addSecrets(legacySecretSpecs),
		scope.EnvSecretYAMLFile(): collector.addSecrets(yamlSecretSpecs),
	} {
		if err := collector.addParsedFile(path, add); err != nil {
			return Projection{}, err
		}
	}
	return collector.projection(), nil
}
