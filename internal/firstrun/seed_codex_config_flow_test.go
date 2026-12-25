package firstrun

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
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

func leaveOutEverything(offers *[]OmitOffer) func(OmitOffer) bool {
	return func(offer OmitOffer) bool {
		*offers = append(*offers, offer)
		return true
	}
}

func TestCodexSeedImportsARealisticConfigWithoutWhatTheUserLeavesOut(t *testing.T) {
	host := newCodexHost(t, map[string]string{".codex/config.toml": codexRealisticConfig})
	var omissions []OmitOffer
	var hooks []HookOffer

	result, err := host.seed(t, true, SeedOptions{
		OmitEntries: leaveOutEverything(&omissions), SelectHooks: recordOffers(&hooks),
	})

	require.NoError(t, err)
	require.Len(t, hooks, 1, "the hooks are asked about once")
	require.Len(t, omissions, 1)
	require.Equal(t, [][]string{{"notify"}, {"mcp_servers", "docs"}, {"mcp_servers", "jira"}}, result.OmittedEntries)
	require.Equal(t, []string{"projects", "notice", "tui.model_availability_nux"}, result.DroppedState)
	require.Equal(t, 1, result.Secrets)
	require.Equal(t, HookImport{Imported: 1}, result.CodexHooks)
	managed := host.read(t, "config.toml")
	settings, err := configdecode.Decode(configdecode.FormatTOML, []byte(managed))
	require.NoError(t, err)
	require.Equal(t, map[string]any{
		"model": "gpt-5.5", "model_provider": "corp", "model_reasoning_effort": "high",
		"approval_policy": "on-request", "tool_output_token_limit": int64(12000),
		"tui": map[string]any{"theme": "nord"}, "mcp_servers": map[string]any{},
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

func TestCodexSeedKeepsAnEnvKeyItsSecretCovers(t *testing.T) {
	const config = "[model_providers.corp]\nbase_url = \"https://llm.corp.example/v1\"\nenv_key = \"CORP_KEY\"\n"
	for name, test := range map[string]struct{ secret, problem string }{
		"unrestricted":       {secret: "host: llm.corp.example"},
		"its header":         {secret: "host: llm.corp.example\n  header_fields: [Authorization]"},
		"another header":     {secret: "host: llm.corp.example\n  header_fields: [x-api-key]", problem: "cover `authorization`"},
		"another host":       {secret: "host: x.example", problem: "conflicts"},
		"no secret declared": {problem: "Declare it as a secret for the host `llm.corp.example`"},
	} {
		t.Run(name, func(t *testing.T) {
			host := newCodexHost(t, map[string]string{".codex/config.toml": config})
			if test.secret != "" {
				writeHostFile(t, host.slugDir, "env.secret.yaml", "CORP_KEY:\n  value: v\n  "+test.secret+"\n")
			}
			t.Setenv("CORP_KEY", "opaque-host-environment-value")

			_, err := host.seed(t, true, SeedOptions{CreateSecrets: func(SecretOffer) bool {
				t.Error("offered to create a secret")
				return false
			}})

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
		".codex/config.toml": "[model_providers.corp]\nbase_url = \"https://llm.corp.example/v1\"\n" +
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
