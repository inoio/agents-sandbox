package main

import (
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// warnUnchangedHostConfig warns when provisioning copies a host config file into
// the VM unchanged, which brings back what an import left out.
func warnUnchangedHostConfig(ui termio.Logger, agentName, configSlug, hostHome string, provisionHostConfig bool) {
	hostFiles, err := reprovision.UnchangedHostConfig(agentName, configSlug, hostHome, provisionHostConfig)
	if err != nil {
		ui.Warnf("first-run setup: could not check whether your host config is copied unchanged: %v", err)
		return
	}
	if len(hostFiles) > 0 {
		ui.Warnf("first-run setup: provision-host-config is on, so %s copied into the sandbox unchanged, "+
			"including anything the import left out", termio.EscapeControl(withVerb(hostFiles)))
	}
}

// withVerb lists the files followed by "is" or "are".
func withVerb(files []string) string {
	last := len(files) - 1
	if last == 0 {
		return files[0] + " is"
	}
	return strings.Join(files[:last], ", ") + " and " + files[last] + " are"
}
