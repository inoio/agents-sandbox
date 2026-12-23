package agent

import (
	"encoding/json"
	"path/filepath"
	"slices"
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

func (opencodeConfig) ConfigDirName() string { return opencodeConfigDirName }

func (opencodeConfig) SnippetPattern() string { return "opencode*.json*" }

// ConfigUnit returns the files opencode2 reads together.
func (opencodeConfig) ConfigUnit() ConfigUnit { return opencodeConfigUnit }

func (opencodeConfig) VMConfigPath(home string) string {
	return filepath.Join(home, filepath.FromSlash(opencodeConfigUnit.ManagedPath()))
}

// opencodeUncopiedConfig is the lowest-precedence config file, which the
// transfer reads but never copies.
const (
	opencodeUncopiedConfig = "config.json"
	opencodeManagedConfig  = "opencode.jsonc"
)

// opencodeConfigUnit is the config opencode2 reads from its global config
// directory, lowest precedence first. The transfer never copies config.json,
// and the launcher merges its config into opencode.jsonc.
var opencodeConfigUnit = ConfigUnit{
	Dir:      ".config/opencode",
	Files:    []string{opencodeUncopiedConfig, "opencode.json", opencodeManagedConfig},
	Uncopied: []string{opencodeUncopiedConfig},
	Managed:  opencodeManagedConfig,
}

// ConfigFileNames are the config files opencode2 reads from its global
// config directory (config.json < opencode.json < opencode.jsonc), plus the
// opencode.* variants it may gain support for. The merged config is written to
// the last-loaded filename so it wins over the others.
func (opencodeConfig) ConfigFileNames() []string {
	return append(slices.Clone(opencodeConfigUnit.Files), "opencode.json5", "opencode.yaml", "opencode.yml")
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
