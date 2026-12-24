package main

import (
	"encoding/json"
	"io"
)

// hookInput is what of a hook's JSON input the report needs.
type hookInput struct {
	BackgroundTasks []struct {
		Type   string `json:"type"`
		Status string `json:"status"`
	} `json:"background_tasks"`
}

// runNotifyHook reports an agent event to the launcher from a hook. It prints
// nothing and always succeeds, so the hook never changes what the agent does.
func runNotifyHook(args []string, stdin io.Reader) int {
	if len(args) != 1 {
		return openExitOK
	}
	content := map[string]any{"event": args[0]}
	if args[0] == "done" {
		var input hookInput
		// Input the helper cannot read still reports the finished turn.
		_ = json.NewDecoder(stdin).Decode(&input)
		subagents, commands := 0, 0
		for _, task := range input.BackgroundTasks {
			switch {
			case task.Status != "running":
			case task.Type == "subagent":
				subagents++
			default:
				commands++
			}
		}
		content["subagents"], content["commands"] = subagents, commands
	}
	spoolNotification(content)
	return openExitOK
}
