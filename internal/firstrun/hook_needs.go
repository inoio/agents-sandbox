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

// nodePrograms are those node in the image brings.
var nodePrograms = []string{"node", "nodejs", "npm", "npx"}

// hookNeeds names, per hook, what it uses that neither the image nor the
// configured environment provides.
func (run seedRun) hookNeeds(
	document *configdecode.TransferDocument, hooks []transfer.Hook,
) map[transfer.Hook]hookcheck.Needs {
	provided := run.providedVariables(document)
	needed := map[transfer.Hook]hookcheck.Needs{}
	for _, hook := range hooks {
		var needs hookcheck.Needs
		// The command of a script call holds literal words only.
		if hook.Script != "" {
			needs = hookcheck.ScriptNeeds(hook.Command, run.hookScripts.load(hook.Script).content)
		} else {
			needs = hookcheck.CommandNeeds(hook.Command)
		}
		needs.Variables = slices.DeleteFunc(needs.Variables, func(name string) bool {
			return provided[name]
		})
		if run.hookScripts.node {
			needs.Programs = slices.DeleteFunc(needs.Programs, func(name string) bool {
				return slices.Contains(nodePrograms, name)
			})
		}
		if len(needs.Variables)+len(needs.Programs) > 0 {
			needed[hook] = needs
		}
	}
	return needed
}

// providedVariables are the names the sandbox gets from the env and secret
// files of every scope and from the env table of the imported settings.
func (run seedRun) providedVariables(document *configdecode.TransferDocument) map[string]bool {
	provided := map[string]bool{}
	// A file that does not load provides nothing, and the seed reports it.
	loaded, _ := envsecret.LoadEnvAndSecrets(
		termio.DiscardLogger(), configpaths.ConfigScopes(run.paths, run.slug), nil)
	for name := range loaded.Vars {
		provided[name] = true
	}
	for _, secret := range loaded.Secrets {
		provided[secret.EnvVar] = true
	}
	for _, member := range document.Root.Members {
		if member.Key == "env" {
			for _, variable := range member.Value.Members {
				provided[variable.Key] = true
			}
		}
	}
	return provided
}
