package secretbinding

import (
	"fmt"
	"path/filepath"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
)

// ProjectWarning returns what to tell the user after a new per-slug secret
// envVar was saved for slug: that a project-scope agent config or home source
// already references the name, which no project secret file declares, so the
// secret applies to it. It is "" when there is nothing to say, and says so when
// the project scope could not be read. Paths without a project layer, as for an
// unapproved project config, have nothing to say.
func ProjectWarning(paths configpaths.ConfigPaths, slug, envVar string) string {
	referencing, err := projectReference(paths, envVar)
	switch {
	case err != nil:
		return fmt.Sprintf("Could not check whether the project config references %s, which would now use "+
			"the new secret: %v", envVar, err)
	case referencing == "":
		return ""
	}
	return fmt.Sprintf("%s already references %s, which the project does not declare: the new secret also "+
		"applies to that project config, so what it sends to the secret's hosts carries the real value. "+
		"If the project should not use it, rename or remove the reference, or remove %s from %s.",
		referencing, envVar, envVar,
		filepath.Join(paths.UserSlugConfigDir(slug), configpaths.EnvSecretFileName+".yaml"))
}

// projectReference returns the first project-scope file that references envVar,
// or "" when none does or the project declares the name itself.
func projectReference(paths configpaths.ConfigPaths, envVar string) (string, error) {
	for _, scope := range configpaths.ConfigScopes(paths, "") {
		if scope.Kind != configpaths.ScopeProject {
			continue
		}
		specs, err := envsecret.DeclaredSecretSpecs(scope.Dir, envVar)
		if err != nil || len(specs) > 0 {
			return "", err
		}
		return referencingConfig([]configpaths.ConfigScope{scope}, envVar, nil)
	}
	return "", nil
}
