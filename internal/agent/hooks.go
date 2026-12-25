package agent

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/pelletier/go-toml/v2"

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

// mistralVibeHooksPath is a drop-in of vibe's managed hooks, which run for
// every session, trusted folder or not.
const mistralVibeHooksPath = "/etc/mistral-vibe/hooks.d/50-agents-sandbox.toml"

// hookTimeoutSeconds keeps a hanging hook from holding the agent for its
// default timeout.
const hookTimeoutSeconds = 10

// hooksKey is the key a claude-style hooks document lists its hooks under.
const hooksKey = "hooks"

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

// jsonHookFile is a claude-style hooks file at path, mapping hook events to
// their matcher groups.
func jsonHookFile(path string, hooks map[string]any) HookFile {
	// Marshalling maps of strings and ints cannot fail.
	content, _ := json.MarshalIndent(map[string]any{hooksKey: hooks}, "", "  ")
	return HookFile{Path: path, Content: append(content, '\n')}
}

// ReportingHooks reports the end of a turn, a failed turn, and a request for
// input. The idle notification is left out: it repeats a finished turn.
func (claudeCodeProfile) ReportingHooks() HookFile {
	return jsonHookFile(claudeCodeHooksPath, map[string]any{
		"Stop":        reportGroup("done", ""),
		"StopFailure": reportGroup("error", ""),
		// The permission notification waits seconds, this event does not. It
		// covers the question tool too, also without permission prompts.
		"PermissionRequest": reportGroup("input", ""),
		"Notification":      reportGroup("input", "elicitation_dialog"),
	})
}

// ReportingHooks is codex's system config with hooks for the end of a turn and
// a request for input, which is an approval or a question. The hooks share the
// launcher's config file, so a base image's hooks.json stays; hooks of the
// system layer merge with the user's and run without codex's trust prompt.
// codex has no hook event for a failed turn.
func (codexProfile) ReportingHooks() HookFile {
	// Marshalling maps of strings and ints cannot fail.
	hooks, _ := toml.Marshal(map[string]any{hooksKey: map[string]any{
		"Stop":              reportGroup("done", ""),
		"PermissionRequest": reportGroup("input", ""),
		// The question tool asks for no permission.
		"PreToolUse": reportGroup("input", "^request_user_input(_async)?$"),
	}})
	config := strings.Join(codexSystemConfigLines, "\n") + "\n\n" + string(hooks)
	return HookFile{Path: codexSystemConfigPath, Content: []byte(config)}
}

// ReportingHooks reports the end of a turn, a failed turn, and a request for
// input through vibe's notification hooks, matched by notification type.
func (mistralVibeProfile) ReportingHooks() HookFile {
	var content strings.Builder
	for _, hook := range []struct{ event, match string }{
		{"done", "turn_completed"},
		{"error", "turn_failed"},
		{"input", "re:approval_requested|question_asked"},
	} {
		fmt.Fprintf(
			&content,
			"[[hooks]]\nname = %q\ntype = \"notification\"\ncommand = %q\nmatch = %q\ntimeout = %d\n\n",
			"agents-sandbox-"+hook.event,
			reportCommand(hook.event),
			hook.match,
			hookTimeoutSeconds,
		)
	}
	return HookFile{Path: mistralVibeHooksPath, Content: []byte(content.String())}
}
