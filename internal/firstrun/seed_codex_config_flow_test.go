package firstrun

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

const codexRealisticConfig = `# api_key = "opaque-commented-out-value"
model = "gpt-5.5"
model_provider = "corp"
model_reasoning_effort = "high"
approval_policy = "on-request"
tool_output_token_limit = 12000
notify = ["terminal-notifier", "-message", "done"]

[model_providers.corp]
name = "Corp LLM"
base_url = "https://llm.corp.example/v1"
wire_api = "responses"
experimental_bearer_token = "opaque-gateway-value" # rotated from "opaque-older-value"

[projects."/home/me/work"]
trust_level = "trusted"

[notice.model_migrations]
"gpt-5" = "gpt-5.5"

[tui]
theme = "nord"

[tui.model_availability_nux]
"gpt-5.5" = 4

[mcp_servers.docs]
command = "docs-server"

[mcp_servers.jira]
url = "https://jira.example/mcp"

[[hooks.Stop]]
[[hooks.Stop.hooks]]
type = "command"
command = "echo finished"
`

func TestCodexSeedImportsARealisticConfigWithoutWhatTheUserLeavesOut(t *testing.T) {
	host := newCodexHost(t, map[string]string{".codex/config.toml": codexRealisticConfig})
	var summaries []SummaryOffer
	var hooks []HookOffer

	result, err := host.seed(t, true, SeedOptions{
		ChooseSettings: leaveOutSettings(
			&summaries,
			"notify",
			"mcp_servers.docs",
			"mcp_servers.jira",
		),
		SelectHooks: recordOffers(&hooks),
	})

	require.NoError(t, err)
	require.Len(t, hooks, 1, "the hooks are asked about once")
	require.Len(t, summaries, 1)
	require.Equal(t, []string{"mcp_servers.docs", "mcp_servers.jira", "notify"}, result.LeftOutSettings)
	require.Equal(t, []string{"projects", "notice", "tui.model_availability_nux"}, result.DroppedState)
	require.Equal(t, 1, result.Secrets)
	require.Equal(t, HookImport{Imported: 1}, result.CodexHooks)
	managed := host.read(t, "config.toml")
	settings, err := configdecode.Decode(configdecode.FormatTOML, []byte(managed))
	require.NoError(t, err)
	require.Equal(t, map[string]any{
		"model": "gpt-5.5", "model_provider": "corp", "model_reasoning_effort": "high",
		"approval_policy": "on-request", "tool_output_token_limit": int64(12000),
		"tui": map[string]any{"theme": "nord"},
		"model_providers": map[string]any{"corp": map[string]any{
			"name": "Corp LLM", "base_url": "https://llm.corp.example/v1", "wire_api": "responses",
			"env_key": "CORP_API_KEY",
		}},
	}, settings)
	require.NotContains(t, managed, "opaque", "neither the token nor a credential in a comment travels")
	secret := readSeedSecrets(t, host.slugDir)["CORP_API_KEY"]
	require.Equal(t, "opaque-gateway-value", secret.Value)
	require.Equal(t, []string{"llm.corp.example"}, secret.Hosts)
	require.Equal(t, []string{"authorization"}, secret.HeaderFields)
}

// Hooks and config are imported or refused each on its own.
func TestCodexSeedInstallsHooksWhenTheConfigIsRefusedAndTheReverse(t *testing.T) {
	host := newCodexHost(t, map[string]string{
		".codex/config.toml": "instructions = \"x\"\n[projects.\"/w\"]\ntrust_level = \"trusted\"\n",
		".codex/hooks.json": `{"hooks":{"Stop":[{"hooks":[` +
			`{"type":"command","command":"node ~/.codex/hooks/done.js"},{"type":"command","command":"say done"}]}]}}`,
		".codex/hooks/done.js": "x\n",
	})
	result, err := host.seed(t, true, SeedOptions{SelectHooks: importAllHooks})
	require.ErrorContains(t, err, "(first: `instructions`)")
	require.Equal(t, 1, result.CodexHooks.Imported)
	require.Len(t, result.NodeHooks, 1)
	require.Len(t, result.LeftOutHooks, 1)
	require.Empty(t, result.DroppedState, "a refused config left nothing out")
	require.FileExists(t, host.managed("hooks.json"))
	require.NoFileExists(t, host.managed("config.toml"))

	host = newCodexHost(t, map[string]string{
		".codex/config.toml": "model = \"gpt-5\"\n", ".codex/hooks.json": "{",
	})
	result, err = host.seed(t, true, SeedOptions{SelectHooks: importAllHooks})
	require.NoError(t, err)
	require.Len(t, result.CodexHooks.Problems, 1)
	require.NoFileExists(t, host.managed("hooks.json"))
	require.Contains(t, host.read(t, "config.toml"), "gpt-5")
}

func TestCodexSeedCopiesNoConfigThatHoldsOnlyState(t *testing.T) {
	host := newCodexHost(t, map[string]string{
		".codex/config.toml": "[projects.\"/home/me/work\"]\ntrust_level = \"trusted\"\n",
	})

	result, err := host.seed(t, true, SeedOptions{})

	require.NoError(t, err)
	require.Equal(t, []string{"projects"}, result.DroppedState)
	require.NoDirExists(t, host.managed(""))
}

// codexAzureProviderConfig is Azure's provider shape: its key is a variable,
// and a query parameter pins the API version.
const codexAzureProviderConfig = "[model_providers.azure]\nname = \"Azure\"\n" +
	"base_url = \"https://corp.openai.azure.com/openai/v1\"\n" +
	"env_key = \"AZURE_OPENAI_API_KEY\"\n" +
	"query_params = { api-version = \"2025-04-01-preview\" }\n" +
	"wire_api = \"responses\"\n"

// Azure's provider imports beside its version parameter, and its key works as
// in any other provider: from the secret its env_key names, one the user
// declared before or one the seed offers to create from the host environment.
func TestCodexSeedImportsAnAzureProviderWhoseSecretCoversIt(t *testing.T) {
	for name, test := range map[string]struct {
		secret    func() string
		hostValue string
	}{
		"declared": {secret: func() string {
			return "AZURE_OPENAI_API_KEY:\n  value: opaque-azure-value\n  host: corp.openai.azure.com\n"
		}},
		"offered": {hostValue: "opaque-host-azure-value"},
	} {
		t.Run(name, func(t *testing.T) {
			host := newCodexHost(t, map[string]string{".codex/config.toml": codexAzureProviderConfig})
			var offers []SecretOffer
			opts := SeedOptions{CreateSecrets: acceptSecretOffers(&offers), ChooseSettings: takeEverySetting}
			if test.secret != nil {
				writeHostFile(t, host.slugDir, "env.secret.yaml", test.secret())
			}
			if test.hostValue != "" {
				opts.LookupEnv = hostEnvironment(map[string]string{"AZURE_OPENAI_API_KEY": test.hostValue})
			}

			result, err := host.seed(t, true, opts)

			require.NoError(t, err)
			managed := host.read(t, "config.toml")
			channel, err := configdecode.Decode(configdecode.FormatTOML, []byte(managed))
			require.NoError(t, err)
			require.NotContains(t, managed, "opaque", "the raw value never reaches the copy")
			provider := channel["model_providers"].(map[string]any)["azure"].(map[string]any)
			require.Equal(t, "Azure", provider["name"])
			require.Equal(t, "AZURE_OPENAI_API_KEY", provider["env_key"])
			require.Equal(t, "responses", provider["wire_api"])
			require.Equal(t, map[string]any{"api-version": "2025-04-01-preview"}, provider["query_params"],
				"the version parameter travels")
			secret := readSeedSecrets(t, host.slugDir)["AZURE_OPENAI_API_KEY"]
			if test.hostValue != "" {
				require.Equal(t, []SecretOffer{{Agent: "codex", Secrets: []transfer.MissingSecret{
					{
						EnvVar:       "AZURE_OPENAI_API_KEY",
						Host:         "corp.openai.azure.com",
						HeaderFields: []string{"authorization"},
						Path:         []string{"model_providers", "azure", "env_key"},
					},
				}}}, offers)
				require.Equal(t, []string{"AZURE_OPENAI_API_KEY"}, result.CreatedSecrets)
				require.Equal(t, []string{"corp.openai.azure.com"}, secret.Hosts)
				require.Equal(t, []string{"authorization"}, secret.HeaderFields)
				return
			}
			require.Empty(t, offers, "the declared secret asks for nothing")
			require.Empty(t, result.CreatedSecrets)
			require.Equal(t, "corp.openai.azure.com", secret.Host, "the declared secret covers the host")
			require.Empty(t, secret.HeaderFields)
		})
	}
}

// A provider with a second query parameter stays refused: the version
// parameter does not widen what else its query_params table may hold.
func TestCodexSeedRefusesAnAzureProviderWithAnotherQueryParameter(t *testing.T) {
	host := newCodexHost(t, map[string]string{".codex/config.toml": strings.ReplaceAll(
		codexAzureProviderConfig, `api-version = "2025-04-01-preview"`, `sig = "1",
  api-version = "2025-04-01-preview"`,
	)})
	writeHostFile(t, host.slugDir, "env.secret.yaml",
		"AZURE_OPENAI_API_KEY:\n  value: opaque-azure-value\n  host: corp.openai.azure.com\n")

	_, err := host.seed(t, true, SeedOptions{})

	require.ErrorContains(t, err, "model_providers.azure.query_params.sig")
	require.NoFileExists(t, host.managed("config.toml"))
}

func TestCodexSeedKeepsAnEnvKeyItsSecretCovers(t *testing.T) {
	const config = "[model_providers.openrouter]\nbase_url = \"https://openrouter.ai/v1\"\nenv_key = \"CORP_KEY\"\n"
	for name, test := range map[string]struct{ secret, problem string }{
		"unrestricted":       {secret: "host: openrouter.ai"},
		"its header":         {secret: "host: openrouter.ai\n  header_fields: [Authorization]"},
		"another header":     {secret: "host: openrouter.ai\n  header_fields: [x-api-key]", problem: "cover `authorization`"},
		"another host":       {secret: "host: x.example", problem: "conflicts"},
		"no secret declared": {problem: "Declare it as a secret for the host `openrouter.ai`"},
	} {
		t.Run(name, func(t *testing.T) {
			host := newCodexHost(t, map[string]string{".codex/config.toml": config})
			if test.secret != "" {
				writeHostFile(t, host.slugDir, "env.secret.yaml", "CORP_KEY:\n  value: v\n  "+test.secret+"\n")
			}
			t.Setenv("CORP_KEY", "opaque-host-environment-value")

			offered := false
			_, err := host.seed(t, true, SeedOptions{CreateSecrets: func(SecretOffer) bool {
				offered = true
				return false
			}})

			require.Equal(t, test.secret == "", offered, "only an undeclared variable is offered")
			if test.problem != "" {
				require.ErrorContains(t, err, test.problem)
				require.NoFileExists(t, host.managed("config.toml"))
				return
			}
			require.NoError(t, err)
			require.Contains(t, host.read(t, "config.toml"), "CORP_KEY")
		})
	}
}

func TestCodexSeedRemovesTheSecretOfAConfigItCannotWrite(t *testing.T) {
	restore := writeManagedCopy
	t.Cleanup(func() { writeManagedCopy = restore })
	writeManagedCopy = func(path string, data []byte, mode os.FileMode) error {
		if filepath.Base(path) == "config.toml" {
			return os.ErrPermission
		}
		return restore(path, data, mode)
	}
	host := newCodexHost(t, map[string]string{
		".codex/config.toml": "[model_providers.openrouter]\nbase_url = \"https://openrouter.ai/v1\"\n" +
			"experimental_bearer_token = \"opaque-gateway-value\"\n",
		".codex/hooks.json": codexStopHooks,
	})

	result, err := host.seed(t, true, SeedOptions{SelectHooks: importAllHooks})

	require.ErrorContains(t, err, "could not be seeded")
	require.Zero(t, result.Secrets)
	require.NoFileExists(t, filepath.Join(host.slugDir, "env.secret.yaml"))
	require.Equal(t, 1, result.CodexHooks.Imported)
}

// Without the switch the seed knows no codex policy.
func TestCodexSeedCopiesAnUnreviewedSettingWithoutTheStrictSwitch(t *testing.T) {
	const config = "instructions = \"x\"\n[projects.\"/w\"]\ntrust_level = \"trusted\"\n"
	host := newCodexHost(t, map[string]string{".codex/config.toml": config})

	result, err := host.seed(t, false, SeedOptions{})

	require.NoError(t, err)
	require.Equal(t, config, host.read(t, "config.toml"))
	require.Empty(t, result.DroppedState)
}

// The seed leaves codex's workspace-write sandbox out and the import summary
// names it with its reason: the VM is the boundary, so codex's own sandbox is
// redundant there. The other settings import, and the managed config holds no
// sandbox_mode, so codex runs as the launcher's system config sets.
func TestCodexSeedLeavesWorkspaceWriteSandboxOutAndNamesIt(t *testing.T) {
	host := newCodexHost(
		t,
		map[string]string{".codex/config.toml": "model = \"gpt-5\"\nsandbox_mode = \"workspace-write\"\n"},
	)
	var offers []SummaryOffer

	result, err := host.seed(t, true, SeedOptions{ChooseSettings: leaveOutSettings(&offers)})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	sandbox := namedSummarySetting(t, offers[0], "sandbox_mode")
	require.NotNil(t, sandbox.Refusal, "the summary offers the workspace-write sandbox")
	require.Equal(
		t,
		"codex's own sandbox is redundant: the VM is the boundary, and codex then searches the web live unless `web_search` is `disabled` or `indexed`",
		sandbox.Refusal.Explanation(),
	)
	require.Equal(t, []string{"sandbox_mode"}, result.LeftOutSettings)
	require.Equal(t, []NotImported{
		{
			Item:   "sandbox_mode",
			Reason: "codex's own sandbox is redundant: the VM is the boundary, and codex then searches the web live unless `web_search` is `disabled` or `indexed`",
			File:   host.managed("config.toml"),
		},
	}, result.NotImported)
	managed := host.read(t, "config.toml")
	require.NotContains(t, managed, "workspace-write")
	settings, err := configdecode.Decode(configdecode.FormatTOML, []byte(managed))
	require.NoError(t, err)
	require.Equal(t, map[string]any{"model": "gpt-5"}, settings)
}

// Without a terminal the seed decides the same: the workspace-write sandbox
// stays on the host and is named in the not-imported list.
func TestCodexSeedWithoutATerminalLeavesWorkspaceWriteSandboxOut(t *testing.T) {
	host := newCodexHost(
		t,
		map[string]string{".codex/config.toml": "model = \"gpt-5\"\nsandbox_mode = \"workspace-write\"\n"},
	)

	result, err := host.seed(t, true, SeedOptions{})

	require.NoError(t, err)
	require.Equal(t, []string{"sandbox_mode"}, result.LeftOutSettings)
	require.Equal(t, []NotImported{
		{
			Item:   "sandbox_mode",
			Reason: "codex's own sandbox is redundant: the VM is the boundary, and codex then searches the web live unless `web_search` is `disabled` or `indexed`",
			File:   host.managed("config.toml"),
		},
	}, result.NotImported)
	managed := host.read(t, "config.toml")
	require.NotContains(t, managed, "workspace-write")
	require.Contains(t, managed, "gpt-5")
}

// The hooks import of the same file is offered beside the refused sandbox
// value, since leaving it out lets the file import.
func TestCodexSeedOffersTheHooksOfAConfigHoldingWorkspaceWrite(t *testing.T) {
	host := newCodexHost(t, map[string]string{
		".codex/config.toml": "model = \"gpt-5\"\nsandbox_mode = \"workspace-write\"\n",
		".codex/hooks.json":  codexStopHooks,
	})

	result, err := host.seed(t, true, SeedOptions{
		SelectHooks:    importAllHooks,
		ChooseSettings: takeEverySetting,
	})

	require.NoError(t, err)
	require.Equal(t, []string{"sandbox_mode"}, result.LeftOutSettings)
	require.Equal(t, HookImport{Imported: 1}, result.CodexHooks)
	require.FileExists(t, host.managed("hooks.json"))
	require.NotContains(t, host.read(t, "config.toml"), "workspace-write")
}

// namedSummarySetting is the review's setting named name.
func namedSummarySetting(t *testing.T, offer SummaryOffer, name string) transfer.ImportSetting {
	t.Helper()
	for _, setting := range offer.Review(nil, nil).Settings {
		if setting.Name == name {
			return setting
		}
	}
	require.Failf(t, "no such setting", "%s", name)
	return transfer.ImportSetting{}
}
