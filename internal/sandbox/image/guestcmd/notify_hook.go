package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Events the helper treats specially, mirrored from the guest package, which
// this standalone module cannot import.
const (
	eventDone  = "done"
	eventInput = "input"
)

// hookInput is what of a hook's JSON input the report needs.
type hookInput struct {
	Event           string `json:"hook_event_name"`
	AgentID         string `json:"agent_id"`
	Cwd             string `json:"cwd"`
	BackgroundTasks []struct {
		Type      string `json:"type"`
		AgentType string `json:"agent_type"`
		Status    string `json:"status"`
	} `json:"background_tasks"`
}

// runNotifyHook reports an agent event to the launcher from a hook. It prints
// nothing and always succeeds, so the hook never changes what the agent does.
func runNotifyHook(args []string, stdin io.Reader) int {
	if len(args) != 1 {
		return openExitOK
	}
	var input hookInput
	// Input the helper cannot read still reports the event.
	_ = json.NewDecoder(stdin).Decode(&input)
	content := map[string]any{"event": args[0]}
	switch args[0] {
	case eventInput:
		// codex refuses a subagent's question tool, so no question appears. A
		// subagent's permission request does ask the user.
		if input.Event == "PreToolUse" && input.AgentID != "" {
			return openExitOK
		}
	case eventDone:
		if isCodexMemoryDirectory(input.Cwd) {
			return openExitOK
		}
		subagents, commands := 0, 0
		for _, task := range input.BackgroundTasks {
			switch {
			case task.Status != "running":
			case task.Type == "subagent", task.AgentType != "":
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

// isCodexMemoryDirectory reports whether dir lies in one of codex's memory
// directories. codex consolidates its memories in the background, in a session
// the user never sees, and runs the system config's Stop hooks for it.
func isCodexMemoryDirectory(dir string) bool {
	codexHome := os.Getenv("CODEX_HOME")
	if codexHome == "" {
		codexHome = filepath.Join(os.Getenv("HOME"), ".codex")
	}
	// A dir Rel cannot relate, such as an empty one, yields "".
	relative, _ := filepath.Rel(codexHome, dir)
	return strings.HasPrefix(relative, "memories")
}
