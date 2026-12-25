package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Events the helper treats specially, mirrored from the guest package, which
// this standalone module cannot import.
const (
	eventDone  = "done"
	eventInput = "input"
)

// eventPreToolUse is the hook that reports a question tool's call.
const eventPreToolUse = "PreToolUse"

// hookInput is what of a hook's JSON input the report needs. grok-build spells
// its fields in camel case.
type hookInput struct {
	Event               string           `json:"hook_event_name"`
	AgentID             string           `json:"agent_id"`
	SubagentType        string           `json:"subagentType"`
	Reason              string           `json:"reason"`
	Cwd                 string           `json:"cwd"`
	BackgroundTasks     []backgroundTask `json:"background_tasks"`
	GrokBackgroundTasks []backgroundTask `json:"backgroundTasks"`
}

// backgroundTask is work the agent left running. qwen-code lists subagents
// only, with an agent type in place of a task type.
type backgroundTask struct {
	Type      string `json:"type"`
	AgentType string `json:"agent_type"`
	Status    string `json:"status"`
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
	event := args[0]
	if input.isUnseen(event) {
		return openExitOK
	}
	content := map[string]any{"event": event}
	if event == eventDone {
		content["subagents"], content["commands"] = input.runningWork()
	}
	spoolNotification(content)
	return openExitOK
}

// isUnseen reports whether event is one the user sees nothing of in the agent.
func (input hookInput) isUnseen(event string) bool {
	// kimi-code names its main agent too.
	isSubagent := input.AgentID != "" && input.AgentID != "main" || input.SubagentType != ""
	switch event {
	case eventInput:
		// codex and grok-build refuse a subagent's question tool, so no question
		// appears. A subagent's permission request does ask the user.
		return isSubagent && input.Event == eventPreToolUse
	case eventDone:
		// grok-build runs its Stop hooks once more when a session closes, with
		// another reason than a finished turn's.
		isSessionEnd := input.Reason != "" && input.Reason != "end_turn"
		return isSubagent || isSessionEnd || isCodexMemoryDirectory(input.Cwd)
	default:
		return isSubagent
	}
}

// runningWork counts the subagents and commands that are still running.
func (input hookInput) runningWork() (int, int) {
	subagents, commands := 0, 0
	for _, task := range slices.Concat(input.BackgroundTasks, input.GrokBackgroundTasks) {
		switch {
		case task.Status != "running":
		case task.Type == "subagent", task.AgentType != "":
			subagents++
		default:
			commands++
		}
	}
	return subagents, commands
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
