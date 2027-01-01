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

// Codex is codex, which sets no variable of its own for a user's hook (its
// hooks/src/engine/command_runner.rs, rust-v0.180.0).
var Codex = Agent{ScriptsDir: ".codex/hooks", variables: nil, prefixes: nil}

// OpenCode2 is opencode2, which runs a local MCP server's command as argv with
// no shell, sets no variable of its own for it, and reads no script directory.
var OpenCode2 = Agent{ScriptsDir: "", variables: nil, prefixes: nil}
