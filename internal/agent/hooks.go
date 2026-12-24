package agent

import (
	"encoding/json"

	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
)

// HookFile is a settings file baked into an agent's runner image.
type HookFile struct {
	Path    string
	Content []byte
}

// HookReporter is implemented by an agent without an event stream whose hooks
// report turn events to the launcher through the guest helper.
type HookReporter interface {
	ReportingHooks() HookFile
}

// AsHookReporter returns a as a HookReporter, if it is one.
func AsHookReporter(a Agent) (HookReporter, bool) {
	reporter, ok := a.(HookReporter)
	return reporter, ok
}

// claudeCodeHooksPath is a drop-in of claude-code's managed settings: its hooks
// merge with the user's and the project's, and neither can turn them off.
const claudeCodeHooksPath = "/etc/claude-code/managed-settings.d/50-agents-sandbox.json"

// ReportingHooks reports the end of a turn, a failed turn, and a request for
// input. The idle notification is left out: it repeats a finished turn.
func (claudeCodeProfile) ReportingHooks() HookFile {
	report := func(event, matcher string) []any {
		group := map[string]any{"hooks": []any{map[string]any{
			"type": "command", "command": guest.HelperPath + " notify-hook " + event, "timeout": 10,
		}}}
		if matcher != "" {
			group["matcher"] = matcher
		}
		return []any{group}
	}
	// Marshalling maps of strings and ints cannot fail.
	content, _ := json.MarshalIndent(map[string]any{"hooks": map[string]any{
		"Stop":        report("done", ""),
		"StopFailure": report("error", ""),
		// The permission notification waits seconds, this event does not. It
		// covers the question tool too, also without permission prompts.
		"PermissionRequest": report("input", ""),
		"Notification":      report("input", "elicitation_dialog"),
	}}, "", "  ")
	return HookFile{Path: claudeCodeHooksPath, Content: append(content, '\n')}
}
