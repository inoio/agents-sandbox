package image

import (
	"fmt"

	"github.com/inoio/agents-sandbox/internal/agent"
)

// hookAsset names the build-context file of an agent's reporting hooks.
func hookAsset(name string) string { return "hooks-" + name + ".json" }

// hookFiles are the reporting hooks of every agent that has some, so they are
// part of the content identity like the other build-context files.
func hookFiles() []buildContextFile {
	var files []buildContextFile
	for _, name := range agent.Names() {
		profile, _ := agent.Lookup(name)
		if reporter, ok := agent.AsHookReporter(profile); ok {
			files = append(files, buildContextFile{
				name: hookAsset(name), content: reporter.ReportingHooks().Content, mode: dockerfileMode,
			})
		}
	}
	return files
}

// hookBlock copies the agent's reporting hooks into the runner image.
func hookBlock(a agent.Agent) string {
	reporter, ok := agent.AsHookReporter(a)
	if !ok {
		return ""
	}
	return fmt.Sprintf("COPY %s %s\n", hookAsset(a.Name()), reporter.ReportingHooks().Path)
}
