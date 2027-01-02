package firstrun

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// documentedHostFiles is where each harness reads the fixtures' config.
var documentedHostFiles = map[string]string{
	"claude-code": ".claude/settings.json",
	"codex":       ".codex/config.toml",
	"opencode2":   ".config/opencode/opencode.jsonc",
	"pi":          ".pi/agent/settings.json",
}

// documentedOutcome is what a user gets who accepts every question of the seed.
type documentedOutcome string

const (
	// documentedImported is a config the seed takes without a question.
	documentedImported documentedOutcome = "imported"
	// documentedAsked is a config the seed takes after questions.
	documentedAsked documentedOutcome = "asked"
	// documentedRefused is a config no answer gets into the sandbox.
	documentedRefused documentedOutcome = "refused"
)

// documentedConfig is one config of a vendor's public documentation, copied
// verbatim to testdata/documented (read 2026-12-26; none of the pages is
// versioned), and what the strict transfer does with it today. A change that
// moves a row, for better or worse, edits it here.
type documentedConfig struct {
	fixture string
	source  string
	outcome documentedOutcome
	// refused are the settings the policy does not take by itself, as
	// "<setting>: <reason>".
	refused []string
	// asked are the questions put to the user and the settings of the import
	// summary that are not recommended to take over. The user accepts all of
	// them and imports each plugin entry that can be imported.
	asked []string
	// takes are the settings of the managed config the seed writes.
	takes []string
	// plugins are the plugin entries of the managed config.
	plugins []any
	// secrets are the secrets the seed stores; the managed config holds their
	// placeholders instead of the values.
	secrets map[string]envsecret.SecretSpec
	// leftOutHooks are the events of the hooks that cannot run in the sandbox.
	leftOutHooks []string
}

var documentedConfigs = []documentedConfig{
	{
		fixture: "claude-code/api-key-helper.json",
		source:  "https://code.claude.com/docs/en/settings-reference",
		outcome: documentedAsked,
		refused: []string{
			"apiKeyHelper: excluded-path",
		},
		asked: []string{
			"leave out apiKeyHelper",
		},
	},
	{
		fixture: "claude-code/default-mode.json",
		source:  "https://code.claude.com/docs/en/settings-reference",
		outcome: documentedImported,
		takes: []string{
			"permissions.allow",
			"permissions.ask",
			"permissions.defaultMode",
			"permissions.deny",
		},
	},
	{
		fixture: "claude-code/effort-level.json",
		source:  "https://code.claude.com/docs/en/settings-reference",
		outcome: documentedImported,
		takes: []string{
			"effortLevel",
		},
	},
	{
		fixture: "claude-code/env-timeouts.json",
		source:  "https://code.claude.com/docs/en/env-vars",
		outcome: documentedAsked,
		refused: []string{
			"env.API_TIMEOUT_MS: unsupported-path",
			"env.BASH_DEFAULT_TIMEOUT_MS: unsupported-path",
		},
		asked: []string{
			"decide env.API_TIMEOUT_MS",
			"decide env.BASH_DEFAULT_TIMEOUT_MS",
		},
		takes: []string{
			"env.API_TIMEOUT_MS",
			"env.BASH_DEFAULT_TIMEOUT_MS",
		},
	},
	{
		fixture: "claude-code/format-hook.json",
		source:  "https://code.claude.com/docs/en/hooks-guide",
		outcome: documentedAsked,
		refused: []string{
			"hooks: unsupported-path",
		},
		asked: []string{
			"import hook PostToolUse",
			"leave out blocked hook Notification",
		},
		takes: []string{
			"hooks.PostToolUse",
		},
		leftOutHooks: []string{
			"Notification",
		},
	},
	{
		fixture: "claude-code/llm-gateway.json",
		source:  "https://code.claude.com/docs/en/llm-gateway-connect",
		outcome: documentedAsked,
		asked:   []string{"decide env.ANTHROPIC_BASE_URL, env.ANTHROPIC_AUTH_TOKEN"},
		takes: []string{
			"env.ANTHROPIC_AUTH_TOKEN",
			"env.ANTHROPIC_BASE_URL",
		},
		secrets: map[string]envsecret.SecretSpec{
			"ANTHROPIC_AUTH_TOKEN": {
				Value:        "sk-gateway-key",
				Hosts:        []string{"llm-gateway.example.com"},
				HeaderFields: []string{"authorization"},
				Placeholder:  "${ANTHROPIC_AUTH_TOKEN}",
			},
		},
	},
	{
		fixture: "claude-code/model.json",
		source:  "https://code.claude.com/docs/en/model-config",
		outcome: documentedImported,
		takes: []string{
			"model",
			"permissions.allow",
		},
	},
	{
		fixture: "claude-code/permission-rules.json",
		source:  "https://code.claude.com/docs/en/settings",
		outcome: documentedImported,
		takes: []string{
			"$schema",
			"permissions.allow",
			"permissions.deny",
		},
	},
	{
		fixture: "claude-code/personal-settings.json",
		source:  "https://code.claude.com/docs/en/settings-example",
		outcome: documentedAsked,
		refused: []string{
			"statusLine: unsupported-path",
			"autoUpdatesChannel: unsupported-path",
		},
		asked: []string{
			"decide statusLine",
			"decide autoUpdatesChannel",
		},
		takes: []string{
			"autoUpdatesChannel",
			"cleanupPeriodDays",
			"editorMode",
			"model",
			"modelSettings.claude-sonnet-5.effortLevel",
			"permissions.allow",
			"preferredNotifChannel",
			"spinnerTipsEnabled",
			"statusLine.command",
			"statusLine.padding",
			"statusLine.type",
			"theme",
		},
	},
	{
		fixture: "claude-code/status-line-script.json",
		source:  "https://code.claude.com/docs/en/statusline",
		outcome: documentedAsked,
		refused: []string{
			"statusLine: unsupported-path",
		},
		asked: []string{
			"decide statusLine",
		},
		takes: []string{
			"statusLine.command",
			"statusLine.padding",
			"statusLine.type",
		},
	},
	{
		fixture: "claude-code/team-settings.json",
		source:  "https://code.claude.com/docs/en/settings-example",
		outcome: documentedAsked,
		refused: []string{
			"hooks.PreToolUse.hooks.command: unauthorized-reference",
			"extraKnownMarketplaces: unsupported-path",
			"enabledPlugins: unsupported-path",
			"sandbox: unsupported-path",
			"plansDirectory: unsupported-path",
		},
		asked: []string{
			"leave out blocked hook PreToolUse",
			"decide extraKnownMarketplaces",
			"decide enabledPlugins",
			"decide sandbox",
			"decide plansDirectory",
		},
		takes: []string{
			"enabledPlugins.code-formatter@acme-tools",
			"extraKnownMarketplaces.acme-tools.source.repo",
			"extraKnownMarketplaces.acme-tools.source.source",
			"permissions.allow",
			"permissions.ask",
			"permissions.deny",
			"plansDirectory",
			"sandbox.enabled",
			"sandbox.filesystem.allowWrite",
			"sandbox.network.allowedDomains",
		},
		leftOutHooks: []string{
			"PreToolUse",
		},
	},
	{
		fixture: "codex/approvals-and-sandbox.toml",
		source:  "https://learn.chatgpt.com/docs/config-file/config-advanced",
		outcome: documentedAsked,
		refused: []string{
			"allow_login_shell: unsupported-path",
			"approvals_reviewer: unsupported-path",
			"sandbox_mode: value-outside-domain",
			"sandbox_workspace_write: unsupported-path",
		},
		asked: []string{
			"decide allow_login_shell",
			"decide approvals_reviewer",
			"leave out sandbox_mode",
			"decide sandbox_workspace_write",
		},
		takes: []string{
			"allow_login_shell",
			"approval_policy",
			"approvals_reviewer",
			"sandbox_workspace_write.exclude_slash_tmp",
			"sandbox_workspace_write.exclude_tmpdir_env_var",
			"sandbox_workspace_write.network_access",
			"sandbox_workspace_write.writable_roots",
		},
	},
	{
		fixture: "codex/azure-provider.toml",
		source:  "https://learn.chatgpt.com/docs/config-file/config-advanced",
		outcome: documentedAsked,
		refused: []string{
			"model_providers.azure.base_url: value-outside-domain",
			"model_providers.azure.env_key: credential-unclassified",
		},
		asked: []string{
			"leave out model_providers.azure",
		},
	},
	{
		fixture: "codex/command-auth-provider.toml",
		source:  "https://learn.chatgpt.com/docs/config-file/config-advanced",
		outcome: documentedAsked,
		refused: []string{
			"model_providers.proxy.auth: value-outside-domain",
		},
		asked: []string{
			"leave out model_providers.proxy",
		},
	},
	{
		fixture: "codex/hook.toml",
		source:  "https://learn.chatgpt.com/docs/config-file/config-advanced",
		outcome: documentedImported,
		leftOutHooks: []string{
			"PreToolUse",
		},
	},
	{
		fixture: "codex/mcp-http.toml",
		source:  "https://learn.chatgpt.com/docs/extend/mcp",
		outcome: documentedAsked,
		refused: []string{
			"mcp_servers.figma.bearer_token_env_var: dependency-missing",
			"mcp_servers.figma.http_headers: excluded-path",
		},
		asked: []string{
			"leave out mcp_servers.figma",
		},
	},
	{
		fixture: "codex/mcp-stdio.toml",
		source:  "https://learn.chatgpt.com/docs/extend/mcp",
		outcome: documentedAsked,
		refused: []string{
			"mcp_servers.context7.env: excluded-path",
		},
		asked: []string{
			"leave out mcp_servers.context7",
		},
	},
	{
		fixture: "codex/notify.toml",
		source:  "https://learn.chatgpt.com/docs/config-file/config-advanced",
		outcome: documentedAsked,
		refused: []string{
			"notify: unsupported-path",
		},
		asked: []string{
			"decide notify",
		},
		takes: []string{
			"notify",
		},
	},
	{
		fixture: "codex/otel.toml",
		source:  "https://learn.chatgpt.com/docs/config-file/config-advanced",
		outcome: documentedAsked,
		refused: []string{
			"otel: unsupported-path",
		},
		asked: []string{
			"decide otel",
		},
		takes: []string{
			"otel.environment",
			"otel.exporter",
			"otel.log_user_prompt",
		},
	},
	{
		fixture: "codex/personality.toml",
		source:  "https://learn.chatgpt.com/docs/config-file/config-basic",
		outcome: documentedAsked,
		refused: []string{
			"personality: unsupported-path",
		},
		asked: []string{
			"decide personality",
		},
		takes: []string{
			"personality",
		},
	},
	{
		fixture: "codex/proxy-providers.toml",
		source:  "https://learn.chatgpt.com/docs/config-file/config-advanced",
		outcome: documentedAsked,
		refused: []string{
			"model_providers.mistral.env_key: dependency-missing",
			"model_providers.proxy.base_url: value-outside-domain",
			"model_providers.proxy.env_key: credential-unclassified",
		},
		asked: []string{
			"create secret MISTRAL_API_KEY for api.mistral.ai",
			"leave out model_provider",
			"decide model_providers.local_ollama",
			"leave out model_providers.proxy",
		},
		takes: []string{
			"model",
			"model_providers.local_ollama.base_url",
			"model_providers.local_ollama.name",
			"model_providers.mistral.base_url",
			"model_providers.mistral.env_key",
			"model_providers.mistral.name",
		},
	},
	{
		fixture: "codex/reasoning-and-limits.toml",
		source:  "https://learn.chatgpt.com/docs/config-file/config-advanced",
		outcome: documentedImported,
		takes: []string{
			"model_context_window",
			"model_reasoning_summary",
			"model_verbosity",
		},
	},
	{
		fixture: "codex/shell-environment.toml",
		source:  "https://learn.chatgpt.com/docs/config-file/config-advanced",
		outcome: documentedAsked,
		refused: []string{
			"shell_environment_policy: unsupported-path",
		},
		asked: []string{
			"decide shell_environment_policy",
		},
		takes: []string{
			"shell_environment_policy.filters.AWS_*",
			"shell_environment_policy.filters.AZURE_*",
			"shell_environment_policy.ignore_default_excludes",
			"shell_environment_policy.inherit",
			"shell_environment_policy.set.MY_FLAG",
		},
	},
	{
		fixture: "opencode2/agent.jsonc",
		source:  "https://opencode.ai/docs/agents",
		outcome: documentedAsked,
		refused: []string{
			"agents: unsupported-path",
		},
		asked: []string{
			"decide agents",
		},
		takes: []string{
			"$schema",
			"agents.reviewer.description",
			"agents.reviewer.mode",
			"agents.reviewer.permissions",
			"agents.reviewer.system",
		},
	},
	{
		fixture: "opencode2/api-key-env-reference.jsonc",
		source:  "https://opencode.ai/docs/config",
		outcome: documentedAsked,
		refused: []string{
			"model: unauthorized-reference",
			"providers.anthropic.settings.apiKey: dependency-missing",
		},
		asked: []string{
			"create secret ANTHROPIC_API_KEY for api.anthropic.com",
			"leave out model",
		},
		takes: []string{
			"$schema",
			"providers.anthropic.settings.apiKey",
		},
	},
	{
		fixture: "opencode2/commands.jsonc",
		source:  "https://opencode.ai/docs/commands",
		outcome: documentedAsked,
		refused: []string{
			"commands: unsupported-path",
		},
		asked: []string{
			"decide commands",
		},
		takes: []string{
			"$schema",
			"commands.review.description",
			"commands.review.template",
		},
	},
	{
		fixture: "opencode2/custom-provider.jsonc",
		source:  "https://opencode.ai/docs/providers",
		outcome: documentedAsked,
		refused: []string{
			"providers.acme.env: dependency-missing",
		},
		asked: []string{
			"create secret ACME_API_KEY for llm.acme.example",
			"decide providers.acme",
		},
		takes: []string{
			"$schema",
			"providers.acme.env",
			"providers.acme.models.qwen3-coder.name",
			"providers.acme.name",
			"providers.acme.package",
			"providers.acme.settings.baseURL",
		},
	},
	{
		fixture: "opencode2/formatter.jsonc",
		source:  "https://opencode.ai/docs/formatters",
		outcome: documentedAsked,
		asked: []string{
			"decide formatter",
		},
		takes: []string{
			"$schema",
			"formatter",
		},
	},
	{
		fixture: "opencode2/mcp-local.jsonc",
		source:  "https://opencode.ai/docs/mcp-servers",
		outcome: documentedAsked,
		asked: []string{
			"import command mcp.servers.everything",
		},
		takes: []string{
			"$schema",
			"mcp.servers.everything.command",
			"mcp.servers.everything.cwd",
			"mcp.servers.everything.environment.LOG_LEVEL",
			"mcp.servers.everything.environment.MCP_API_KEY",
			"mcp.servers.everything.type",
		},
	},
	{
		fixture: "opencode2/mcp-remote-header.jsonc",
		source:  "https://opencode.ai/docs/mcp-servers",
		outcome: documentedAsked,
		refused: []string{
			"mcp.servers.context7.headers.CONTEXT7_API_KEY: dependency-missing",
		},
		asked: []string{
			"create secret CONTEXT7_API_KEY for mcp.context7.com",
			"decide mcp.servers.context7",
		},
		takes: []string{
			"$schema",
			"mcp.servers.context7.headers.CONTEXT7_API_KEY",
			"mcp.servers.context7.oauth",
			"mcp.servers.context7.type",
			"mcp.servers.context7.url",
		},
	},
	{
		fixture: "opencode2/model.jsonc",
		source:  "https://opencode.ai/docs/config",
		outcome: documentedImported,
		takes: []string{
			"$schema",
			"model",
		},
	},
	{
		fixture: "opencode2/permissions.jsonc",
		source:  "https://opencode.ai/docs/permissions",
		outcome: documentedImported,
		takes: []string{
			"$schema",
			"permissions",
		},
	},
	{
		fixture: "opencode2/plugins.jsonc",
		source:  "https://opencode.ai/docs/config",
		outcome: documentedAsked,
		refused: []string{
			"plugins: value-outside-domain",
		},
		asked: []string{
			"plugin opencode-example-plugin",
			"plugin ./plugins/local",
		},
		takes: []string{
			"plugins",
		},
		plugins: []any{"opencode-example-plugin"},
	},
	{
		fixture: "opencode2/provider-endpoint.jsonc",
		source:  "https://opencode.ai/docs/providers",
		outcome: documentedAsked,
		refused: []string{
			"providers.anthropic.settings.baseURL: unsupported-path",
		},
		asked: []string{
			"decide providers.anthropic",
		},
		takes: []string{
			"$schema",
			"providers.anthropic.settings.baseURL",
		},
	},
	{
		fixture: "pi/settings.json",
		source:  "https://pi.dev/docs/latest/settings",
		outcome: documentedAsked,
		refused: []string{
			"queueMode: unsupported-path",
			"showCacheMissNotices: unsupported-path",
			"sessionShareDestination: excluded-path",
			"packages: value-outside-domain",
			"httpProxy: value-outside-domain",
		},
		asked: []string{
			"decide queueMode",
			"decide showCacheMissNotices",
			"leave out sessionShareDestination",
			"leave out packages",
			"leave out httpProxy",
		},
		takes: []string{
			"cacheWarming",
			"codemode.inlineBudget",
			"codemode.mode",
			"compaction.enabled",
			"compaction.reserveTokens",
			"defaultModel",
			"defaultProjectTrust",
			"defaultThinkingLevel",
			"defaultTools",
			"images.autoResize",
			"images.blockImages",
			"notices.cacheMisses",
			"queueMode",
			"quietStartup",
			"showCacheMissNotices",
			"theme",
			"thinkingBudgets.low",
			"transport",
			"warnings.anthropicExtraUsage",
		},
	},
}

// TestSeedOfDocumentedConfigs runs each harness's documented configs through
// the strict seed.
func TestSeedOfDocumentedConfigs(t *testing.T) {
	for _, config := range documentedConfigs {
		t.Run(config.fixture, func(t *testing.T) {
			agentName, _, _ := strings.Cut(config.fixture, "/")
			content, err := os.ReadFile(filepath.Join("testdata", "documented", filepath.FromSlash(config.fixture)))
			require.NoError(t, err)

			actual := seedDocumentedConfig(t, agentName, content)
			actual.fixture, actual.source = config.fixture, config.source
			actual.refused = refusedSettings(t, agentName, content)

			require.Equal(t, config, actual, "documented at %s", config.source)
		})
	}
}

func TestEveryDocumentedFixtureHasARow(t *testing.T) {
	fixtures, err := filepath.Glob(filepath.Join("testdata", "documented", "*", "*"))
	require.NoError(t, err)
	var rows []string
	for _, config := range documentedConfigs {
		rows = append(rows, filepath.Join("testdata", "documented", filepath.FromSlash(config.fixture)))
	}

	require.ElementsMatch(t, fixtures, rows)
}

// refusedSettings walks the config with no pattern, declaration, or omission.
func refusedSettings(t *testing.T, agentName string, content []byte) []string {
	t.Helper()
	policy, ok := transfer.PolicyFor(agentName)
	require.True(t, ok)

	result := transfer.Transfer(transfer.TransferRequest{
		Path: documentedHostFiles[agentName], Content: content, Policy: policy, Direction: transfer.TransferSeed,
	})

	var refused []string
	for _, refusal := range result.Refusals {
		// A refusal's own location hides the names the policy does not spell.
		setting, found := settingAt(result.Original.Root, refusal.Offset)
		require.True(t, found, "no setting at offset %d", refusal.Offset)
		refused = append(refused, setting+": "+string(refusal.Reason))
	}
	return refused
}

// settingAt returns the dotted path of the outermost member below node whose
// name or value starts at offset; an array element goes by its array's path.
func settingAt(node *configdecode.TransferValue, offset int) (string, bool) {
	for _, member := range node.Members {
		if member.KeyOffset == offset || member.Value.Offset == offset {
			return member.Key, true
		}
		if below, found := settingAt(member.Value, offset); found {
			return strings.TrimSuffix(member.Key+"."+below, "."), true
		}
	}
	for _, element := range node.Elements {
		if element.Offset == offset {
			return "", true
		}
		if below, found := settingAt(element, offset); found {
			return below, true
		}
	}
	return "", false
}

// seedDocumentedConfig seeds a repository from a host that holds only content,
// with every environment variable set.
func seedDocumentedConfig(t *testing.T, agentName string, content []byte) documentedConfig {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	home := t.TempDir()
	hostFile := documentedHostFiles[agentName]
	writeHostFile(t, home, hostFile, string(content))
	facts, err := BuildFacts(agentName, "widget-abc", home, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)
	profile, ok := agent.Lookup(agentName)
	require.True(t, ok)

	var outcome documentedConfig
	result, err := SeedFromHost(facts, paths, home, acceptingEveryQuestion(&outcome.asked))

	for _, hook := range result.LeftOutHooks {
		outcome.leftOutHooks = append(outcome.leftOutHooks, hook.Event)
	}
	switch {
	case err != nil:
		require.ErrorContains(t, err, "Did not copy")
		requireNoFiles(t, paths.UserConfigDir())
		outcome.outcome = documentedRefused
		return outcome
	case len(outcome.asked) > 0:
		outcome.outcome = documentedAsked
	default:
		outcome.outcome = documentedImported
	}
	managed := filepath.Join(paths.UserSlugConfigDir("widget-abc"), profile.ConfigDirName(), filepath.Base(hostFile))
	installed, err := os.ReadFile(managed)
	if errors.Is(err, fs.ErrNotExist) {
		return outcome
	}
	require.NoError(t, err)
	format, ok := configdecode.FormatFor(filepath.Base(managed))
	require.True(t, ok)
	settings, err := configdecode.Decode(format, installed)
	require.NoError(t, err)
	outcome.takes = leafSettings("", settings)
	slices.Sort(outcome.takes)
	outcome.plugins, _ = settings["plugins"].([]any)
	if result.Secrets > 0 {
		outcome.secrets = readSeedSecrets(t, paths.UserSlugConfigDir("widget-abc"))
		for name, secret := range outcome.secrets {
			require.Contains(t, string(installed), secret.Placeholder, name)
			require.NotContains(t, string(installed), secret.Value, name)
		}
	}
	return outcome
}

// requireNoFiles fails when dir, which need not exist, holds a file.
func requireNoFiles(t *testing.T, dir string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		require.NoError(t, err)
		require.True(t, entry.IsDir(), "a refused seed wrote %s", path)
		return nil
	})
	require.NoError(t, err)
}

// leafSettings returns the dotted paths of the values below settings; an empty
// table holds none.
func leafSettings(prefix string, settings map[string]any) []string {
	var leaves []string
	for key, value := range settings {
		if table, ok := value.(map[string]any); ok {
			leaves = append(leaves, leafSettings(prefix+key+".", table)...)
			continue
		}
		leaves = append(leaves, prefix+key)
	}
	return leaves
}

// acceptingEveryQuestion answers the way a user who wants as much of the config
// as possible does, and records each question.
func acceptingEveryQuestion(asked *[]string) SeedOptions {
	record := func(question ...string) {
		if line := strings.Join(question, " "); !slices.Contains(*asked, line) {
			*asked = append(*asked, line)
		}
	}
	return SeedOptions{
		LookupEnv: func(string) (string, bool) { return "not-a-real-value", true },
		CreateSecrets: func(offer SecretOffer) bool {
			for _, secret := range offer.Secrets {
				record("create secret", secret.EnvVar, "for", secret.Host)
			}
			return true
		},
		ChooseSettings: func(offer SummaryOffer) SummaryAnswer {
			answer := takeEverySetting(offer)
			review := offer.Review(answer.LeftOut, answer.PlainTextApprovals)
			for index, setting := range review.Settings {
				switch {
				case offer.Hidden[index]:
				case leftOutOf(review, setting):
					record("leave out", setting.Name)
				case setting.Advice != transfer.AdviseTakeOver:
					record("decide", setting.Name)
				}
			}
			return answer
		},
		SelectCommands: func(offer CommandOffer) ([]transfer.Command, bool) {
			for _, command := range offer.Runnable {
				record("import command", command.Slot)
			}
			for _, command := range offer.Blocked {
				record("leave out blocked command", command.Slot)
			}
			return offer.Runnable, true
		},
		SelectHooks: func(offer HookOffer) ([]transfer.Hook, bool) {
			for _, hook := range offer.Runnable {
				record("import hook", hook.Event)
			}
			// Accepting also confirms the import without the blocked hooks.
			for _, hook := range offer.Blocked {
				record("leave out blocked hook", hook.Event)
			}
			return offer.Runnable, true
		},
		SelectPlugin: func(offer PluginOffer) PluginDecision {
			record("plugin", offer.Plugin.Shown)
			if offer.Plugin.Kind == transfer.PluginImportable {
				return PluginImport
			}
			return PluginLeaveOut
		},
	}
}
