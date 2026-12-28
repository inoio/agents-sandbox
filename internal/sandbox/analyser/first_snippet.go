package analyser

import (
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// refusesFirstSnippet reports, after saying why, that the write-back must not
// create perSlugFile as the agent's first config snippet: the next start would
// provision it instead of a config file the launcher provisioned for the
// session, or copies from the host now. It refuses too when that is not known.
func (f ManagedConfigFacts) refusesFirstSnippet(policy transfer.WriteBackPolicy, perSlugFile string) bool {
	hostFiles, err := f.copiedHostConfig()
	switch {
	case len(hostFiles) > 0:
		f.warnf("Did not update the managed config: `provision-host-config` copies %s into the sandbox, which a "+
			"saved config would replace. Import your host config with `agents-sandbox run --agent %s --setup`, "+
			"then set `provision-host-config: false`, and start a new learning session.",
			strings.Join(hostFiles, ", "), f.Agent)
	case err != nil || f.BaselineMembers == nil ||
		slices.ContainsFunc(f.BaselineMembers, policy.FileSupported):
		f.warnf("Did not update the managed config: there is no agents-sandbox config for the agent yet, and a "+
			"saved one could replace config the sandbox gets now. Create `%s` with the settings you want to keep, "+
			"then start a new learning session.", perSlugFile)
	default:
		return false
	}
	return true
}

// FirstSnippetDisplacesHostConfig reports whether provisioning now copies a
// host config file that a first config snippet of the agent would replace, or
// that cannot be checked.
func FirstSnippetDisplacesHostConfig(f ManagedConfigFacts) bool {
	hostFiles, err := f.copiedHostConfig()
	return err != nil || len(hostFiles) > 0
}

// copiedHostConfig returns the config files provisioning copies into the VM
// unchanged.
func (f ManagedConfigFacts) copiedHostConfig() ([]string, error) {
	hostHome, err := f.Paths.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return reprovision.UnchangedHostConfig(f.Agent, f.Slug, hostHome, f.ProvisionHostConfig)
}
