package envsecret

import (
	"maps"
	"slices"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// TransferDeclarations are the secrets the config scopes declare, resolved the
// way the runtime resolves them, as the strict config transfer reads them.
type TransferDeclarations struct {
	// Hosts maps each declared name to its host scopes.
	Hosts map[string][]string
	// HeaderBound maps each declared name limited to named header fields. It
	// authorizes a reference in one of those headers only.
	HeaderBound map[string]HeaderScope
	// LiteralPlaceholders names the declarations whose placeholder is
	// PlaceholderFor(name), the only ones a ${NAME} reference reaches.
	LiteralPlaceholders map[string]bool
	// ProjectOwned names the secrets the project's env.secret.yaml declares:
	// it overrides any user-scope secret the seed writes.
	ProjectOwned map[string]bool
	// GroupOwned names the secrets a project-group scope wins: the seed may
	// not reuse a broader declaration or write a per-slug secret under the
	// name, because a descendant clone would launch with the group's value.
	GroupOwned map[string]bool
	// AnyHost names the user-scope secrets that allow any host: they authorize
	// no reference, and no secret may be created under their name.
	AnyHost map[string]bool
}

// HeaderScope is where a secret limited to header fields is substituted.
type HeaderScope struct {
	Hosts  []string
	Fields []string
}

// DeclaredForTransfer maps each secret the user scopes declare to its host
// scopes, resolved the way the runtime resolves it: every scope's legacy
// env.secret loads before every scope's env.secret.yaml, and a later one wins.
// A winner from the project or a project-group scope, or one that allows any
// host, authorizes no reference: the per-slug target is shared more broadly
// than either scope, so its name is left out (a group winner does not fall back
// to a generic declaration it overrode). Project winners are recorded in
// ProjectOwned and group winners in GroupOwned so the caller refuses to admit
// an imported credential under a name those scopes would shadow. One limited to
// named header fields is reported apart: which header a provider sends its key
// in is not known to the transfer.
func DeclaredForTransfer(paths configpaths.ConfigPaths, slug string) TransferDeclarations {
	type declaration struct {
		spec    SecretSpec
		project bool
		group   bool
		legacy  bool
	}
	effective := map[string]declaration{}
	scopes := configpaths.ConfigScopesWithGroups(paths, slug)
	for _, legacy := range []bool{true, false} {
		for _, scope := range scopes {
			for name, spec := range scopeSecretSpecs(scope, legacy) {
				effective[name] = declaration{
					spec:    spec,
					project: scope.Kind == configpaths.ScopeProject,
					group:   scope.Kind == configpaths.ScopeGroup,
					legacy:  legacy,
				}
			}
		}
	}
	declared := TransferDeclarations{
		Hosts: map[string][]string{}, HeaderBound: map[string]HeaderScope{},
		LiteralPlaceholders: map[string]bool{}, ProjectOwned: map[string]bool{},
		GroupOwned: map[string]bool{}, AnyHost: map[string]bool{},
	}
	for _, name := range slices.Sorted(maps.Keys(effective)) {
		winner := effective[name]
		if winner.project {
			// The seed writes the per-slug env.secret.yaml, which only the
			// project's own env.secret.yaml outranks.
			declared.ProjectOwned[name] = !winner.legacy
			continue
		}
		if winner.spec.AllowAnyHostDangerous {
			declared.AnyHost[name] = true
			continue
		}
		if winner.group {
			declared.GroupOwned[name] = true
			continue
		}
		hosts := slices.DeleteFunc(append([]string{winner.spec.Host}, winner.spec.Hosts...),
			func(host string) bool { return host == "" })
		if len(winner.spec.HeaderFields) > 0 {
			declared.HeaderBound[name] = HeaderScope{Hosts: hosts, Fields: winner.spec.HeaderFields}
		} else {
			declared.Hosts[name] = hosts
		}
		if winner.spec.Placeholder == PlaceholderFor(name) {
			declared.LiteralPlaceholders[name] = true
		}
	}
	return declared
}

// scopeSecretSpecs reads one scope's legacy or YAML secret declarations; an
// unreadable or malformed file declares nothing, as at runtime.
func scopeSecretSpecs(scope configpaths.ConfigScope, legacy bool) map[string]SecretSpec {
	if legacy {
		return ParseSecretSpecLegacy(scope.EnvSecretFile(), termio.DiscardLogger())
	}
	return ParseSecretSpecYAML(scope.EnvSecretYAMLFile(), termio.DiscardLogger())
}
