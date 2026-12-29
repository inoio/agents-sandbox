package firstrun

import (
	"slices"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// hookNeeds names, per hook, what it uses that neither the image nor the
// configured environment provides. The second map holds the variables the
// hook uses that only an approved project group supplies: the installed hooks
// live in the per-slug scope every clone of this repo slug reads, while the
// group belongs to the initiating clone.
func (run seedRun) hookNeeds(
	document *configdecode.TransferDocument, hooks []transfer.Hook,
) (map[transfer.Hook]hookcheck.Needs, map[string]bool) {
	provided, groupOnly := run.providedVariables(document)
	needed := map[transfer.Hook]hookcheck.Needs{}
	groupVars := map[string]bool{}
	for _, hook := range hooks {
		var needs hookcheck.Needs
		// The command of a script call holds literal words only.
		if hook.Script != "" {
			needs = run.hookScripts.agent.ScriptNeeds(hook.Command, run.hookScripts.load(hook.Script).content)
		} else {
			needs = run.hookScripts.agent.CommandNeeds(hook.Command)
		}
		for _, name := range needs.Variables {
			if groupOnly[name] {
				groupVars[name] = true
			}
		}
		needs.Variables = slices.DeleteFunc(needs.Variables, func(name string) bool {
			return provided[name]
		})
		if len(needs.Variables)+len(needs.Programs) > 0 {
			needed[hook] = needs
		}
	}
	return needed, groupVars
}

// providedVariables are the names the sandbox gets from the env and secret
// files of every scope (including project groups) and from the env table of
// the imported settings. The second set holds names that an approved project
// group supplies and no other scope does.
func (run seedRun) providedVariables(document *configdecode.TransferDocument) (map[string]bool, map[string]bool) {
	provided := map[string]bool{}
	groupOnly := map[string]bool{}
	for _, scope := range configpaths.ConfigScopesWithGroups(run.paths, run.slug) {
		names := run.scopeVariableNames(scope)
		for _, name := range names {
			provided[name] = true
			if scope.Kind == configpaths.ScopeGroup {
				groupOnly[name] = true
			}
		}
		if scope.Kind != configpaths.ScopeGroup {
			for _, name := range names {
				delete(groupOnly, name)
			}
		}
	}
	for _, member := range document.Root.Members {
		if member.Key == "env" {
			for _, variable := range member.Value.Members {
				provided[variable.Key] = true
				delete(groupOnly, variable.Key)
			}
		}
	}
	return provided, groupOnly
}

// scopeVariableNames are the env and secret variable names one scope provides.
// A file that does not load provides nothing, and the seed reports it.
func (run seedRun) scopeVariableNames(scope configpaths.ConfigScope) []string {
	loaded, _ := envsecret.LoadEnvAndSecrets(termio.DiscardLogger(), []configpaths.ConfigScope{scope}, nil)
	names := make([]string, 0, len(loaded.Vars)+len(loaded.Secrets))
	for name := range loaded.Vars {
		names = append(names, name)
	}
	for _, secret := range loaded.Secrets {
		names = append(names, secret.EnvVar)
	}
	return names
}
