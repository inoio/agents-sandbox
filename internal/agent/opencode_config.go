package agent

import (
	"encoding/json"
	"path/filepath"
)

// opencodeConfigDirName is the guest config directory opencode2 reads and its
// legacy launcher config directory alias.
const opencodeConfigDirName = "opencode"

// opencodeConfig carries opencode2's guest-side config behavior: the snippet
// pattern, merged config path, config file names, and provisioning rules.
// opencode2 embeds it and overrides ConfigDirName for its own launcher config
// namespace.
type opencodeConfig struct{}

// opencodeAutoupdateDisabled is the AgentEnv value opencode2 sets on
// OPENCODE_DISABLE_AUTOUPDATE to disable the agent's own auto-update checks
// inside the sandbox.
const opencodeAutoupdateDisabled = "true"

// daemonGuestTools are the in-VM tools the launcher uses to reach and control
// the opencode2 daemon: curl for the health probe, session and worktree calls,
// and the notify event stream. The daemon is launched and stopped as a
// runtime-owned job, so no guest process control tool is needed. The renderer
// checks them at image build, so a custom base missing one fails the build
// naming the tool instead of failing at runtime.
var daemonGuestTools = []string{"curl"}

func (opencodeConfig) ConfigDirName() string { return opencodeConfigDirName }

func (opencodeConfig) SnippetPattern() string { return "opencode*.json*" }

func (opencodeConfig) VMConfigPath(home string) string {
	return filepath.Join(home, ".config", "opencode", "opencode.jsonc")
}

// ConfigFileNames are the config files opencode2 reads from its global
// config directory (config.json < opencode.json < opencode.jsonc), plus the
// opencode.* variants it may gain support for. The merged config is written to
// the last-loaded filename so it wins over the others.
func (opencodeConfig) ConfigFileNames() []string {
	return []string{"config.json", "opencode.json", "opencode.jsonc", "opencode.json5", "opencode.yaml", "opencode.yml"}
}

func (opencodeConfig) ProvisionRules() []ProvisionRule {
	return []ProvisionRule{
		{
			Dir:      ".config/opencode",
			Patterns: []string{"**", "!node_modules/", "!package*.json", "!.gitignore", "!/service.json"},
		},
		{Dir: ".local/share/opencode", Patterns: []string{"auth.json"}},
	}
}

// RetiredProvisionPaths names service.json, the password of an `opencode serve
// --service` on the host, which the broad config-dir rule once copied. The
// launcher runs the in-VM daemon without --service, so the VM never writes it.
func (opencodeConfig) RetiredProvisionPaths() []string {
	return []string{".config/opencode/service.json"}
}

// opencodeReadBackPaths are the home-relative config and credential paths
// opencode2 reads back: the global config dir and the auth file.
var opencodeReadBackPaths = []string{".config/opencode/*", ".local/share/opencode/auth.json"}

func (opencodeConfig) ReadBackPaths() []string { return opencodeReadBackPaths }

// CredentialProbes is empty: opencodeConfig is the file-based guest config;
// opencode2 overrides it with its SQLite probe.
func (opencodeConfig) CredentialProbes() []string { return nil }

// parseWorktreeDirectory decodes opencode2's {"directory": string} worktree
// create response.
func parseWorktreeDirectory(stdout string) (string, bool) {
	var resp struct {
		Directory string `json:"directory"`
	}
	if err := json.Unmarshal([]byte(stdout), &resp); err != nil {
		return "", false
	}
	return resp.Directory, resp.Directory != ""
}

// InstructionPaths declares the credential-free files the host seed copies:
// the global AGENTS.md and the agent, command, and skill trees under either their singular or plural name.
func (opencodeConfig) InstructionPaths() []string {
	return []string{agentsRulesFileName, "agent/", agentsDirName, "command/", commandsDirName, "skill/", skillsDirName}
}
