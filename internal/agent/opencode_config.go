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

const opencodeManagedConfig = "opencode.jsonc"

// opencodeConfigUnit is the config opencode2 reads from its global config
// directory, in load order. opencode2 (v2.6.6) reads only opencode.json and
// opencode.jsonc; its v1 name config.json stays a config-file family name (see
// ConfigFileNames) but is not a unit file the transfer checks.
var opencodeConfigUnit = ConfigUnit{
	Dir:      ".config/opencode",
	Files:    []string{"opencode.json", opencodeManagedConfig},
	Uncopied: nil,
	Managed:  opencodeManagedConfig,

	ProviderKey:      "provider",
	CredentialStores: []string{".local/share/opencode/auth.json"},
	// service.json is the password of an `opencode serve --service` on the host,
	// which the broad config-dir rule once copied. The launcher runs the in-VM
	// daemon without --service, so the VM never writes it.
	Retired: []string{"service.json"},
}

// ConfigFileNames are the config-file family names of opencode2's global
// config directory: the files it reads (opencode.json < opencode.jsonc), the
// opencode.* variants it may gain support for, and config.json. config.json,
// the v1 name opencode2 no longer reads, stays in the family so it is never
// mirrored into the VM (ProvisionRules keeps a host copy out) and a stale VM
// copy that an earlier launcher wrote is still removed on every run; the merged
// config keeps winning over the whole family.
func (opencodeConfig) ConfigFileNames() []string {
	names := append(slices.Clone(opencodeConfigUnit.Files), "opencode.json5", "opencode.yaml", "opencode.yml")
	return append([]string{"config.json"}, names...)
}

func (opencodeConfig) ProvisionRules() []ProvisionRule {
	// A host config.json is never copied: opencode2 does not read it, so a copy
	// would shadow nothing and only reach the agent's config directory.
	return opencodeConfigUnit.ProvisionRules(
		"!node_modules/", "!package*.json", "!.gitignore", "!/config.json",
	)
}

// HostOnlyConfigFiles names the config-file family member whose host copy stays
// on the host: the v1 config.json the unit no longer reads, so no transfer
// copies, imports, or reports it while the seed's secret screen still reads it,
// because no copied instruction file or hook script may carry one of its
// values.
func (opencodeConfig) HostOnlyConfigFiles() []string { return []string{"config.json"} }

// RetiredProvisionPaths names the unit's retired files.
func (opencodeConfig) RetiredProvisionPaths() []string { return opencodeConfigUnit.RetiredPaths() }

// ReadBackPaths are the config directory and the credential store.
func (opencodeConfig) ReadBackPaths() []string { return opencodeConfigUnit.ReadBackPaths() }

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
