package agent

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
)

// claudeCodeName is the canonical registry name of the claude-code agent.
const claudeCodeName = "claude-code"

const claudeCodeBinaryName = "claude"

// claudeCodeHooksPath is a drop-in of claude-code's managed settings: its hooks
// merge with the user's and the project's, and neither can turn them off.
const claudeCodeHooksPath = "/etc/claude-code/managed-settings.d/50-agents-sandbox.json"

// claudeEnvKeyVar is the env var claude-code reads a console API key from: the
// secret mechanism injects it into the VM.
const claudeEnvKeyVar = "ANTHROPIC_API_KEY"

// claudeEnvKeyPlaceholder is the value the secret mechanism injects for
// claudeEnvKeyVar: env secrets hand the VM the variable's reference form, and
// the model transport substitutes the real key into the traffic. It is 20
// characters, the length claude-code records an env-key answer by, so the form
// it stores for the injected value is the placeholder itself.
const claudeEnvKeyPlaceholder = "${" + claudeEnvKeyVar + "}"

// claudeEnvKeyDefaultRecord is how claude-code records the answer for a secret
// declared without a placeholder, whose injected value is "$MSB_" plus the
// variable name: its last 20 characters.
const claudeEnvKeyDefaultRecord = "SB_" + claudeEnvKeyVar

// claudeCodeStatePath is claude-code's global state file, home-relative.
const claudeCodeStatePath = ".claude.json"

// claudeToolBinaryPath is where the runner image bakes claude-code: the tool
// tree's bin directory, which the image puts on the VM PATH.
const claudeToolBinaryPath = "/opt/agents-sandbox/bin/claude"

// claudeInstallLink is the VM-home path claude-code's own install checks look
// for its command at; without it they report the command as missing or broken.
const claudeInstallLink = ".local/bin/claude"

// claudeCodeMCPFile is the launcher config-dir file whose mcpServers entries
// merge into claude-code's user scope in the state file.
const claudeCodeMCPFile = "mcp.json"

// claudeCodeMCPServersKey is the state file's user-scope MCP-server table.
const claudeCodeMCPServersKey = "mcpServers"

type claudeCodeProfile struct{}

func (claudeCodeProfile) Name() string          { return claudeCodeName }
func (claudeCodeProfile) ConfigDirName() string { return "claude" }
func (claudeCodeProfile) Experimental() bool    { return false }

func (claudeCodeProfile) ImageSpec() ImageSpec {
	return ImageSpec{
		BinaryName: claudeCodeBinaryName,
		VersionArg: versionArgFor(claudeCodeName),
		// claude-code self-updates at startup; the sandbox pins the baked
		// version and resolves upgrades itself, so disable the in-agent
		// auto-updater.
		AgentEnv:       map[string]string{"DISABLE_AUTOUPDATER": "1"},
		InstallCommand: `curl -fsSL https://claude.ai/install.sh | bash -s -- "$CLAUDE_CODE_VERSION" && cp -L /root/.local/bin/claude /opt/agents-sandbox/bin/claude`,
		RequiresNode:   false,
		OwnedToolPaths: nil,
		RuntimeLibs:    nil,
	}
}

func (claudeCodeProfile) LatestVersion(ctx context.Context) (string, error) {
	return latestClaudeCodeVersion(ctx)
}
func (claudeCodeProfile) NewerThan(a, b string) (bool, error) { return newerVersionThan(a, b) }

func (claudeCodeProfile) SnippetPattern() string { return settingsSnippetPattern }
func (claudeCodeProfile) VMConfigPath(home string) string {
	return filepath.Join(home, ".claude", settingsFileName)
}
func (claudeCodeProfile) ConfigFileNames() []string { return []string{settingsFileName} }

// claudeCodeConfigUnit is the one file claude-code reads from its user config
// directory. Its env table carries credentials, so the strict transfer reviews
// it; the login stores stay with the read-back.
var claudeCodeConfigUnit = ConfigUnit{
	Dir:              ".claude",
	Files:            []string{settingsFileName},
	Managed:          settingsFileName,
	ProviderKey:      "",
	CredentialStores: []string{".claude/.credentials.json"},
	Retired:          nil,
}

// ConfigUnit returns the file claude-code reads its settings from.
func (claudeCodeProfile) ConfigUnit() ConfigUnit { return claudeCodeConfigUnit }

// ProvisionRules copies settings.json and the user-authored instruction files:
// CLAUDE.md and the commands, agents, and skills trees. settings.json can hold
// keys in its env block; the drop-in is opt-in with that consent. The
// .credentials.json login and the runtime state are not copied.
func (claudeCodeProfile) ProvisionRules() []ProvisionRule {
	return []ProvisionRule{
		{Dir: ".claude", Patterns: []string{
			settingsFileName, claudeRulesPattern, commandsDirPattern, agentsDirPattern, skillsDirPattern,
		}},
	}
}

// ReadBackPaths declares claude-code's OAuth login stores, recorded and
// never copied: .credentials.json and the profile store's token files under
// ~/.config/anthropic/credentials, one per profile, where its Console /login
// keeps its tokens; a guest that sets ANTHROPIC_CONFIG_DIR or
// XDG_CONFIG_HOME moves that store elsewhere. The profile store's configs
// and active_config hold no secret. settings.json is declared so the strict
// write-back sees that a session changed it; the read-back never classifies
// it and the heuristic write-back never copies it, because it can hold
// credentials in shapes the read-back does not classify.
func (claudeCodeProfile) ReadBackPaths() []string {
	return []string{
		".claude/.credentials.json", ".config/anthropic/credentials/*.json", ".claude/" + settingsFileName,
	}
}

func (claudeCodeProfile) CredentialProbes() []string { return nil }

// LoginHosts names the host claude-code's subscription and Console logins
// renew their OAuth token at.
func (claudeCodeProfile) LoginHosts() map[string][]string {
	return map[string][]string{claudeCodeName: {anthropicLoginHost}}
}

// StateDefaults answers the questions claude-code has already asked on the
// host and the launcher must not lose. It pre-accepts Claude Code's
// folder-trust question for the workspace in ~/.claude.json, its state file:
// the user chose the directory on the host, and the VM is the isolation
// boundary. It marks onboarding completed (a key claude records itself, so a
// fresh sandbox home does not re-run its theme and security setup), records
// the install its binary is (the native install the image baked, so /status's
// install checks match what the launcher pins), and pre-approves the env
// key's placeholder, as a whole value that fills a missing key only:
// claude-code asks once whether to use an API key from its environment and
// remembers the answer by the key's last 20 characters, the placeholder is 20
// characters — the only value ANTHROPIC_API_KEY takes in the VM, and one no
// real key can match — so the recorded form is the placeholder, and the
// injected value it then finds in its environment matches it. An answer
// claude-code already recorded, a "No" included, is kept byte-for-byte.
func (claudeCodeProfile) StateDefaults() []StateDefault {
	return []StateDefault{
		{
			Path: claudeCodeStatePath,
			Keys: map[string]any{
				"hasCompletedOnboarding": true,
				"installMethod":          "native",
				"projects": map[string]any{mounts.WorkspaceMountPath: map[string]any{
					"hasTrustDialogAccepted": true,
				}},
				"customApiKeyResponses": IfAbsent{"approved": []string{
					claudeEnvKeyPlaceholder, claudeEnvKeyDefaultRecord,
				}},
			},
			LauncherTable: &LauncherTable{File: claudeCodeMCPFile, Key: claudeCodeMCPServersKey},
		},
	}
}

// GuestHomeLinks covers claude-code's own install checks, which look for its
// command at the home-relative path claudeInstallLink (claude-code 2.1.358's
// /status reports `claude command at ~/.local/bin/claude missing or broken`
// while the path is absent). The launcher's pinned binary lives at
// claudeToolBinaryPath, so the launcher lays the wrapper there; claude-code's
// checks describe exactly this launcher-managed wrapper as their own expected
// case.
func (claudeCodeProfile) GuestHomeLinks() []GuestHomeLink {
	return []GuestHomeLink{{Target: claudeToolBinaryPath, Link: claudeInstallLink}}
}

func (claudeCodeProfile) AttachCommand(_ string, args []string) string {
	parts := []string{claudeCodeBinaryName}
	parts = append(parts, shellQuoteArgs(args)...)
	return strings.Join(parts, " ")
}

// ResumeArgs continues the most recent conversation in the current directory.
func (claudeCodeProfile) ResumeArgs() []string { return []string{"--continue"} }

func (claudeCodeProfile) VersionCmd() string { return "claude --version" }
func (claudeCodeProfile) ParseVersion(stdout string) (string, error) {
	return extractSemverFromOutput(stdout)
}

// InstructionPaths declares the credential-free files the host seed copies:
// the global CLAUDE.md and the command, subagent, and skill trees.
func (claudeCodeProfile) InstructionPaths() []string {
	return []string{claudeRulesFileName, commandsDirName, agentsDirName, skillsDirName}
}

// ReportingHooks reports the end of a turn, a failed turn, and a request for
// input. The idle notification is left out: it repeats a finished turn.
func (claudeCodeProfile) ReportingHooks() HookFile {
	return jsonHookFile(claudeCodeHooksPath, map[string]any{hooksKey: map[string]any{
		hookStop:        reportGroup(guest.EventDone, ""),
		hookStopFailure: reportGroup(guest.EventError, ""),
		// The permission notification waits seconds, this event does not. It
		// covers the question tool too, also without permission prompts.
		hookPermissionRequest: reportGroup(guest.EventInput, ""),
		"Notification":        reportGroup(guest.EventInput, "elicitation_dialog"),
	}})
}
