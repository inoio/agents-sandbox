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
// configured environment provides. The second map holds, per hook, the
// variables it uses that only an approved project group supplies: the
// installed hooks live in the per-slug scope every clone of this repo slug
// reads, while the group belongs to the initiating clone.
func (run seedRun) hookNeeds(
	document *configdecode.TransferDocument, hooks []transfer.Hook,
) (map[transfer.Hook]hookcheck.Needs, map[transfer.Hook][]string, error) {
	provided, groupOnly, err := run.providedVariables(document)
	if err != nil {
		return nil, nil, err
	}
	needed := map[transfer.Hook]hookcheck.Needs{}
	groupVars := map[transfer.Hook][]string{}
	for _, hook := range hooks {
		var needs hookcheck.Needs
		// The command of a script call holds literal words only.
		if hook.Script != "" {
			needs = run.hookScripts.agent.ScriptNeeds(hook.Command, run.hookScripts.load(hook.Script).content)
		} else {
			needs = run.hookScripts.agent.CommandNeeds(hook.Command)
		}
		var names []string
		for _, name := range needs.Variables {
			if groupOnly[name] {
				names = append(names, name)
			}
		}
		if len(names) > 0 {
			groupVars[hook] = names
		}
		needs.Variables = slices.DeleteFunc(needs.Variables, func(name string) bool {
			return provided[name]
		})
		if len(needs.Variables)+len(needs.Programs) > 0 {
			needed[hook] = needs
		}
	}
	return needed, groupVars, nil
}

// providedVariables are the names the sandbox gets from the env and secret
// files of every scope (including project groups) and from the env table of
// the imported settings. Both sets come from merged loads so cross-scope
// precedence matches the launch loader: provided is the full scope chain, and
// groupOnly is what only that chain supplies beyond the non-group scopes and
// the imported env table.
func (run seedRun) providedVariables(
	document *configdecode.TransferDocument,
) (map[string]bool, map[string]bool, error) {
	all, err := envsecret.LoadEnvAndSecrets(
		termio.DiscardLogger(),
		configpaths.ConfigScopesWithGroups(run.paths, run.slug),
		nil,
	)
	if err != nil {
		return nil, nil, err
	}
	// The non-group scopes are a subset of the scopes loaded above, so a
	// secret file that loaded there loads here too.
	nonGroup, _ := envsecret.LoadEnvAndSecrets(
		termio.DiscardLogger(),
		configpaths.ConfigScopes(run.paths, run.slug),
		nil,
	)
	provided := variableNames(all)
	nonGroupNames := variableNames(nonGroup)
	for _, member := range document.Root.Members {
		if member.Key == "env" {
			for _, variable := range member.Value.Members {
				provided[variable.Key] = true
				nonGroupNames[variable.Key] = true
			}
		}
	}
	groupOnly := map[string]bool{}
	for name := range provided {
		if !nonGroupNames[name] {
			groupOnly[name] = true
		}
	}
	return provided, groupOnly, nil
}

// variableNames are the env and secret variable names a merged load provides.
func variableNames(loaded envsecret.EnvSecrets) map[string]bool {
	names := make(map[string]bool, len(loaded.Vars)+len(loaded.Secrets))
	for name := range loaded.Vars {
		names[name] = true
	}
	for _, secret := range loaded.Secrets {
		names[secret.EnvVar] = true
	}
	return names
}
