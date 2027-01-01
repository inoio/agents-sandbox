package firstrun

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

func TestStrictSeedListsASettingTheSummaryLeftOutWithItsReasonAndFile(t *testing.T) {
	slugDir, result, err := claudeCodeStrictSeedWith(t, `{"statusLine":{"type":"command","command":"x"}}`,
		SeedOptions{ChooseSettings: func(offer SummaryOffer) SummaryAnswer {
			answer := leaveOutSettings(new([]SummaryOffer), "statusLine")(offer)
			answer.Reasons = map[int]string{answer.LeftOut[0]: "runs a program"}
			return answer
		}})

	require.NoError(t, err)
	require.Equal(t, []NotImported{{
		Item: "statusLine", Reason: "runs a program",
		File: filepath.Join(slugDir, "claude", "settings.json"),
	}}, result.NotImported)
}

// TestStrictSeedLeavesOutTheClaudeMCPServersItDoesNotRead pins #1800: the
// claude-code import never offers or takes over the mcpServers table of
// settings.json, lists its servers as not imported with the reason the summary
// gives, and imports the rest of the file.
func TestStrictSeedLeavesOutTheClaudeMCPServersItDoesNotRead(t *testing.T) {
	const reason = "cannot be taken over: claude-code does not read servers from settings.json"
	slugDir, result, err := claudeCodeStrictSeedWith(t,
		`{"model":"claude-sonnet-4-5","mcpServers":{"jira":{"command":"npx"}}}`,
		SeedOptions{ChooseSettings: func(offer SummaryOffer) SummaryAnswer {
			answer := takeEverySetting(offer)
			for index, setting := range offer.Review(answer.LeftOut, nil).Settings {
				if setting.Name == "mcpServers.jira" {
					answer.Reasons = map[int]string{index: reason}
				}
			}
			return answer
		}})

	require.NoError(t, err)
	require.Equal(t, []string{"mcpServers.jira"}, result.LeftOutSettings)
	require.Equal(t, []NotImported{{
		Item:   "mcpServers.jira",
		Reason: reason,
		File:   filepath.Join(slugDir, "claude", "settings.json"),
	}}, result.NotImported)
	managed, err := os.ReadFile(filepath.Join(slugDir, "claude", "settings.json"))
	require.NoError(t, err)
	require.Contains(t, string(managed), "claude-sonnet-4-5")
	require.NotContains(t, string(managed), "mcpServers")
	require.NotContains(t, string(managed), "npx")
}

// A saved mcpServers pattern must not turn the entries the import does not read
// into a refusal of the whole unit when nobody is there to ask.
func TestStrictSeedWithoutATerminalLeavesOutTheClaudeMCPServers(t *testing.T) {
	slugDir, result, err := claudeCodeStrictSeedWith(t,
		`{"model":"claude-sonnet-4-5","mcpServers":{"jira":{"command":"npx"}}}`, SeedOptions{})

	require.NoError(t, err)
	require.Equal(t, []string{"mcpServers.jira"}, result.LeftOutSettings)
	require.Len(t, result.NotImported, 1)
	require.Contains(t, result.NotImported[0].Reason, "does not read servers from settings.json")
	managed, err := os.ReadFile(filepath.Join(slugDir, "claude", "settings.json"))
	require.NoError(t, err)
	require.Contains(t, string(managed), "claude-sonnet-4-5")
	require.NotContains(t, string(managed), "mcpServers")
}

func TestStrictSeedListsEveryHookTheUserDeclinedBesideTheBlockedOnes(t *testing.T) {
	slugDir, result, err := claudeCodeStrictSeedWith(t, mixedHooks, SeedOptions{
		SelectHooks:    importNoHooks,
		ChooseSettings: takeEverySetting,
	})

	require.NoError(t, err)
	file := filepath.Join(slugDir, "claude", "settings.json")
	require.Equal(t, []NotImported{
		{Item: "Notification hook", Reason: "osascript drives the host desktop", File: file},
		{Item: "Stop hook", Reason: notSelectedReason, File: file},
	}, result.NotImported)
}

func TestStrictSeedListsTheLocalMCPServersLeftOut(t *testing.T) {
	slugDir, result, err := opencode2Seed(t, map[string]string{"opencode.jsonc": `{"share":"manual",` +
		`"mcp":{"servers":{"declined":{"type":"local","command":["npx","-y","declined-mcp"]},` +
		`"kept":{"type":"local","command":["npx","-y","kept-mcp"]}}}}`},
		SeedOptions{
			SelectCommands: func(offer CommandOffer) ([]transfer.Command, bool) {
				return offer.Runnable[1:], true
			},
			ChooseSettings: takeEverySetting,
		})

	require.NoError(t, err)
	require.Equal(t, []NotImported{{
		Item: "mcp.servers.declined", Reason: notSelectedReason,
		File: filepath.Join(slugDir, "opencode2", "opencode.jsonc"),
	}}, result.NotImported)
}

func TestStrictSeedListsThePluginsLeftOut(t *testing.T) {
	var asked []string
	slugDir, result, err := opencode2Seed(t,
		map[string]string{"opencode.jsonc": `{"share":"manual","plugins":["unwanted","./local.ts"]}`},
		SeedOptions{SelectPlugin: decidePlugins(&asked, nil)})

	require.NoError(t, err)
	file := filepath.Join(slugDir, "opencode2", "opencode.jsonc")
	require.Equal(t, []NotImported{
		{Item: "plugin `unwanted`", Reason: notSelectedReason, File: file},
		{
			Item:   "plugin `./local.ts`",
			Reason: PluginKindReason(transfer.PluginLocalPath) + "; copy the plugin file into this directory",
			File:   filepath.Join(slugDir, "opencode2", "plugins"),
		},
	}, result.NotImported)
}

func TestStrictSeedWithholdsACredentialAHookCommandHolds(t *testing.T) {
	const settings = `{"env":{"ANTHROPIC_API_KEY":"plainvalue42"},"hooks":{` +
		`"Stop":[{"hooks":[{"type":"command","command":"say plainvalue42"}]}],` +
		`"Notification":[{"hooks":[{"type":"command","command":"echo plainvalue42"}]}]}}`
	var offered []transfer.Hook

	slugDir, result, err := claudeCodeStrictSeedWith(t, settings, SeedOptions{
		SelectHooks: func(offer HookOffer) ([]transfer.Hook, bool) {
			offered = append(append(offered, offer.Runnable...), offer.Blocked...)
			return offer.Runnable, true
		},
		ChooseSettings: takeEverySetting,
	})

	require.NoError(t, err)
	file := filepath.Join(slugDir, "claude", "settings.json")
	require.NotEmpty(t, offered)
	for _, hook := range offered {
		require.NotContains(t, hook.Shown, "plainvalue42")
	}
	require.Equal(t, []NotImported{
		{Item: "Stop hook", Reason: "holds a credential of your config", File: file},
		{Item: "Notification hook", Reason: "holds a credential of your config", File: file},
	}, result.NotImported)
}

func TestCodexSeedListsTheSettingsLeftOutOfAConfigNothingRemainsOf(t *testing.T) {
	host := newCodexHost(t, map[string]string{".codex/config.toml": "approval_policy = \"never\"\n"})

	result, err := host.seed(
		t,
		true,
		SeedOptions{ChooseSettings: leaveOutSettings(new([]SummaryOffer), "approval_policy")},
	)

	require.NoError(t, err)
	require.NoFileExists(t, host.managed("config.toml"))
	require.Len(t, result.NotImported, 1)
	require.Equal(t, "approval_policy", result.NotImported[0].Item)
}

func TestCodexSeedListsTheHooksOfARefusedInstall(t *testing.T) {
	host := newCodexHost(t, map[string]string{
		".codex/hooks.json": `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"say done"},` +
			`{"type":"command","command":"echo finished"},{"type":"command","command":"echo plainvalue42"}]}]}}`,
	})

	result, err := host.seed(t, true, SeedOptions{SelectHooks: func(offer HookOffer) ([]transfer.Hook, bool) {
		writeHostFile(t, host.home, ".codex/config.toml",
			"[model_providers.corp]\nexperimental_bearer_token = \"plainvalue42\"\n")
		return importAllHooks(offer)
	}})

	require.ErrorContains(t, err, "config changed")
	require.Zero(t, result.CodexHooks.Imported)
	require.Equal(t, []NotImported{
		{Item: "Stop hook", Reason: "say drives the host desktop", File: host.managed("hooks.json")},
		{Item: "Stop hooks (2)", Reason: notInstalledReason, File: host.managed("hooks.json")},
	}, result.NotImported)
}

func TestStrictSeedListsNothingWhenTheUserImportsNothing(t *testing.T) {
	var asked []string
	_, result, err := opencode2Seed(
		t,
		map[string]string{"opencode.jsonc": `{"share":"disabled","plugins":["unwanted"]}`},
		SeedOptions{
			SelectPlugin: decidePlugins(&asked, nil),
			ChooseSettings: func(SummaryOffer) SummaryAnswer {
				return SummaryAnswer{LeftOut: nil, ImportNothing: true, Refusal: ""}
			},
		},
	)

	require.NoError(t, err)
	require.True(t, result.ImportDeclined)
	require.Empty(t, result.NotImported)
}
