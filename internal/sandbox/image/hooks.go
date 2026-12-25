package image

import (
	"fmt"
	"path"

	"github.com/inoio/agents-sandbox/internal/agent"
)

// hookAsset names the build-context file of an agent's reporting hooks.
func hookAsset(name string, file agent.HookFile) string { return "hooks-" + name + path.Ext(file.Path) }

// hookFiles are the reporting hooks of every agent that has some, so they are
// part of the content identity like the other build-context files.
func hookFiles() []buildContextFile {
	var files []buildContextFile
	for _, name := range agent.Names() {
		profile, _ := agent.Lookup(name)
		if reporter, ok := agent.AsHookReporter(profile); ok {
			file := reporter.ReportingHooks()
			files = append(files, buildContextFile{
				name: hookAsset(name, file), content: file.Content, mode: dockerfileMode,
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
	file := reporter.ReportingHooks()
	return fmt.Sprintf("COPY %s %s\n", hookAsset(a.Name(), file), file.Path)
}
