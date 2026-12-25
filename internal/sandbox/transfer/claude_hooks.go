package transfer

import (
	"slices"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
)

// claudeCodeHooks are claude-code's hooks (https://code.claude.com/docs/en/hooks).
var claudeCodeHooks = hookDialect{
	name:  claudeCodePolicyName,
	check: hookcheck.ClaudeCode,
	handlerKeys: map[string][]string{
		hookCommand: {hookType, hookCommand, "args", hookTimeout, hookCondition, hookStatusMessage, hookAsync},
		hookPrompt:  {hookType, hookPrompt, hookTimeout, hookCondition, hookStatusMessage},
		hookAgent:   {hookType, hookPrompt, hookTimeout, hookCondition, hookStatusMessage},
	},
	skippedTypes:    nil,
	shellReferences: false,
	neverRuns:       claudeCodeNeverRuns,
}

// conditionEvents are the events on which claude-code evaluates a handler's if.
// On any other the handler never runs.
var conditionEvents = []string{
	"PreToolUse", "PostToolUse", "PostToolUseFailure", "PermissionRequest", "PermissionDenied", "PreSkillShellCommand",
}

func claudeCodeNeverRuns(event string, handler *configdecode.TransferValue) string {
	if scalarOf(handler, hookCondition) != "" && !slices.Contains(conditionEvents, event) {
		return "never runs: claude-code supports its if condition on tool events only"
	}
	return ""
}

// ReviewHooks reviews the hooks of a claude-code settings document. ok is false
// when there is no handler or the table has a shape the review does not know,
// so nothing of it is split.
func ReviewHooks(document *configdecode.TransferDocument, scripts HookScripts) (HookReview, bool) {
	return claudeCodeHooks.review(document, scripts)
}

// pruneHooks removes the handlers of a claude-code settings document that are
// not among kept (hookDialect.prune).
func pruneHooks(document *configdecode.TransferDocument, scripts HookScripts, kept []int) bool {
	return claudeCodeHooks.prune(document, scripts, kept)
}
