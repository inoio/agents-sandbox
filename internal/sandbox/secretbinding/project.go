package secretbinding

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
)

// ProjectWarning returns what to tell the user after a new per-slug secret
// envVar was saved for slug: that project-scope agent config or home sources
// mention the name, which no project secret file declares, so the secret
// applies there. Workspace files an agent reads on its own are not searched.
// It is "" when there is nothing to say, and says so when the project scope
// could not be read. Paths without a project layer, as for an unapproved
// project config, have nothing to say.
func ProjectWarning(paths configpaths.ConfigPaths, slug, envVar string) string {
	mentioning, err := projectMentions(paths, envVar)
	switch {
	case err != nil:
		return fmt.Sprintf("Could not check whether the project config mentions %s, which would now use "+
			"the new secret: %v", envVar, err)
	case len(mentioning) == 0:
		return ""
	}
	return fmt.Sprintf("The project config mentions %s, which the project does not declare, in %s. "+
		"The new secret also applies to that project config, so what it sends to the secret's hosts carries "+
		"the real value. If the project should not use it, rename or remove the name there. "+
		"Removing %s from %s instead leaves the imported config with an unresolved placeholder. "+
		"Only the agent config in .agents-sandbox and the sources of its home: entries were searched, "+
		"not workspace files such as opencode.json, .mcp.json, .claude/settings.json or .codex/config.toml.",
		envVar, strings.Join(mentioning, ", "), envVar,
		filepath.Join(paths.UserSlugConfigDir(slug), configpaths.EnvSecretFileName+".yaml"))
}

// projectMentions returns the project-scope files that mention envVar, or none
// when the project declares the name itself. A declaration is one the loader
// reads, so a legacy line without a host is none.
func projectMentions(paths configpaths.ConfigPaths, envVar string) ([]string, error) {
	for _, scope := range configpaths.ConfigScopes(paths, "") {
		if scope.Kind != configpaths.ScopeProject {
			continue
		}
		for _, declaredNames := range []func(string) (map[string]bool, error){
			envsecret.SecretSpecNames, envsecret.LegacySecretSpecNames,
		} {
			names, err := declaredNames(scope.Dir)
			if err != nil || names[envVar] {
				return nil, err
			}
		}
		return newReferenceScan(envVar, nil, true).scopes([]configpaths.ConfigScope{scope})
	}
	return nil, nil
}
