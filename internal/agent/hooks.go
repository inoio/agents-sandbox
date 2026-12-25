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

// hookTimeoutSeconds keeps a hanging hook from holding the agent for its
// default timeout.
const hookTimeoutSeconds = 10

// hooksKey is the key a claude-style hooks document lists its hooks under.
const hooksKey = "hooks"

// Hook events the claude-style agents share.
const (
	hookStop              = "Stop"
	hookStopFailure       = "StopFailure"
	hookPermissionRequest = "PermissionRequest"
	hookPreToolUse        = "PreToolUse"
)

// reportCommand is the hook command that reports event to the launcher.
func reportCommand(event string) string { return guest.HelperPath + " notify-hook " + event }

// reportGroup is the matcher group of a claude-style hooks file that reports
// event; an empty matcher selects every occurrence.
func reportGroup(event, matcher string) []any {
	group := map[string]any{hooksKey: []any{map[string]any{
		"type": "command", "command": reportCommand(event), "timeout": hookTimeoutSeconds,
	}}}
	if matcher != "" {
		group["matcher"] = matcher
	}
	return []any{group}
}

// jsonHookFile is a JSON settings file at path.
func jsonHookFile(path string, settings map[string]any) HookFile {
	// Marshalling maps of strings, booleans and ints cannot fail.
	content, _ := json.MarshalIndent(settings, "", "  ")
	return HookFile{Path: path, Content: append(content, '\n')}
}
