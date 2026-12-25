package hookcheck

import "strings"

// Agent is what the check knows of the agent that runs a hook.
type Agent struct {
	// ScriptsDir is the home-relative directory whose scripts a hook may call.
	ScriptsDir string
	// variables are those the agent sets for a hook, prefixes begin the names of
	// further ones.
	variables []string
	prefixes  []string
}

// ClaudeCode is claude-code (https://code.claude.com/docs/en/hooks).
var ClaudeCode = Agent{
	ScriptsDir: ".claude/hooks",
	variables: strings.Fields(`
		CLAUDECODE CLAUDE_CODE_BRIDGE_SESSION_ID CLAUDE_CODE_REMOTE CLAUDE_EFFORT CLAUDE_ENV_FILE CLAUDE_PLUGIN_DATA
		CLAUDE_PLUGIN_ROOT CLAUDE_PROJECT_DIR
	`),
	prefixes: []string{"CLAUDE_PLUGIN_OPTION_"},
}
