package reprovision

import (
	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// UnchangedHostConfig returns the host files that provisioning copies into the
// VM unchanged as config the agent reads as its own: the main config and the
// files of its family.
func UnchangedHostConfig(agentName, configSlug, hostHome string, provisionHostConfig bool) ([]string, error) {
	profile, ok := agent.Lookup(agentName)
	if !ok {
		return nil, agent.SelectionError(agentName)
	}
	resolved := agent.Resolve(profile)
	// The run's own load reports the warnings about the config files.
	cf, err := LoadConfigFilesForHost(
		resolved, configSlug, hostHome, VMHomeDir, termio.DiscardLogger(), provisionHostConfig,
	)
	if err != nil {
		return nil, err
	}
	var hostFiles []string
	familyNames := resolveConfigSubject(resolved, VMHomeDir).familyNames
	// Provisioning writes no main config for a host file without keys.
	mainConfigWritten := cf.launcherMainConfigContent() != nil
	for _, vmPath := range configFileFamilyPaths(cf.MergedPath, familyNames) {
		if _, copied := cf.Provisioned[vmPath]; copied && (vmPath != cf.MergedPath || mainConfigWritten) {
			hostFiles = append(hostFiles, hostPathForDst(vmPath, hostHome, VMHomeDir))
		}
	}
	return hostFiles, nil
}
