package firstrun

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

const (
	commandEverything = `"everything":{"type":"local","command":["npx","-y","@modelcontextprotocol/server-everything"]}`
	commandDeno       = `"fixall":{"type":"local","command":["deno","fmt"]}`
	commandDeclined   = `"declined":{"type":"local","command":["echo","no"]}`
	commandRemote     = `"context7":{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false}`
)

// The command dry run keeps the plugin answer already given, so the commands
// offer and the summary are reached whichever way the plugin question was
// answered.
func TestSeedReachesCommandsAndSummaryAfterThePluginQuestion(t *testing.T) {
	const plugin = "@nearnorth/opencode-lint@1.2.0"
	document := `{"share":"manual","plugin":["` + plugin + `"],` +
		`"mcp":{"servers":{"local":{"type":"local","command":["echo","hi"]}}}}`

	for _, testCase := range []struct {
		name     string
		decision PluginDecision
		leftOut  []string
	}{
		{name: "left out", decision: PluginLeaveOut, leftOut: []string{plugin}},
		{name: "imported", decision: PluginImport, leftOut: nil},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			var askedPlugins []string
			commandOffers, summaries := 0, 0
			slugDir, result, err := opencode2Seed(t, map[string]string{"opencode.jsonc": document}, SeedOptions{
				SelectPlugin: decidePlugins(&askedPlugins, map[string]PluginDecision{plugin: testCase.decision}),
				SelectCommands: func(offer CommandOffer) ([]transfer.Command, bool) {
					commandOffers++
					return offer.Runnable, true
				},
				ChooseSettings: func(offer SummaryOffer) SummaryAnswer {
					summaries++
					return takeEverySetting(offer)
				},
			})

			require.NoError(t, err)
			observed := struct {
				AskedPlugins   []string
				CommandOffers  int
				Summaries      int
				LeftOutPlugins []string
			}{
				AskedPlugins:   askedPlugins,
				CommandOffers:  commandOffers,
				Summaries:      summaries,
				LeftOutPlugins: result.LeftOutPlugins,
			}
			want := struct {
				AskedPlugins   []string
				CommandOffers  int
				Summaries      int
				LeftOutPlugins []string
			}{
				AskedPlugins:   []string{plugin},
				CommandOffers:  1,
				Summaries:      1,
				LeftOutPlugins: testCase.leftOut,
			}
			if diff := cmp.Diff(want, observed); diff != "" {
				t.Fatalf("unexpected offers (-want +got):\n%s", diff)
			}
			managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
			require.True(t, ok)
			require.Contains(t, managed, "echo")
			require.Equal(t, testCase.decision == PluginImport, strings.Contains(managed, plugin))
		})
	}
}

func TestSeedOffersCommandsBeforeTheLockAndKeepsDeclinedAndBlockedOut(t *testing.T) {
	restore := acquireSeedLock
	t.Cleanup(func() { acquireSeedLock = restore })
	locked := false
	acquireSeedLock = func(slug, name string, onWait func()) (func(), error) {
		release, err := restore(slug, name, onWait)
		locked = err == nil
		return func() { locked = false; release() }, err
	}
	var offers []CommandOffer
	askedUnderLock := false
	var summaries []SummaryOffer
	slugDir, result, err := opencode2Seed(t, map[string]string{
		"opencode.jsonc": `{"share":"disabled","mcp":{"servers":{` +
			commandEverything + `,` + commandDeno + `,` + commandDeclined + `,` + commandRemote + `}}}`,
	}, SeedOptions{
		SelectCommands: func(offer CommandOffer) ([]transfer.Command, bool) {
			askedUnderLock = locked
			offers = append(offers, offer)
			for _, command := range offer.Runnable {
				if command.Slot == "mcp.servers.everything" {
					return []transfer.Command{command}, true
				}
			}
			return nil, false
		},
		ChooseSettings: func(offer SummaryOffer) SummaryAnswer {
			summaries = append(summaries, offer)
			return takeEverySetting(offer)
		},
	})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.False(t, askedUnderLock, "no lock is held across the command question")
	offer := offers[0]
	require.Len(t, offer.Runnable, 2)
	require.Len(t, offer.Blocked, 1)
	require.Equal(t, "mcp.servers.fixall", offer.Blocked[0].Slot)
	require.Equal(t, "deno is not in the sandbox image", offer.Blocked[0].Reason)
	require.Equal(t, []transfer.Command{offer.Runnable[0]}, offer.NeedsNode)
	require.Equal(t, "mcp.servers.everything", offer.Runnable[0].Slot)

	managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
	require.Contains(t, managed, "server-everything")
	require.Contains(t, managed, "share")
	require.NotContains(t, managed, "deno")
	require.NotContains(t, managed, "echo")
	require.ElementsMatch(t, []string{"mcp.servers.declined", "mcp.servers.fixall"}, result.LeftOutSettings)
	require.Equal(t, []string{"`mcp.servers.everything`: npx -y @modelcontextprotocol/server-everything"},
		result.NodeSettings)

	require.Len(t, summaries, 1)
	review := summaries[0].Review(nil, nil)
	for index, setting := range review.Settings {
		switch setting.Name {
		case "mcp.servers.everything":
			require.True(t, summaries[0].Hidden[index], "the command question decided it")
		case "mcp.servers.context7":
			require.False(t, summaries[0].Hidden[index],
				"a reviewed remote server under the same mcp key stays listed")
		}
	}
}

func TestSeedDeclinedCommandsStayOut(t *testing.T) {
	var summaries []SummaryOffer
	slugDir, result, err := opencode2Seed(t, map[string]string{
		"opencode.jsonc": `{"share":"disabled","mcp":{"servers":{` + commandEverything + `}}}`,
	}, SeedOptions{
		SelectCommands: func(CommandOffer) ([]transfer.Command, bool) { return nil, false },
		ChooseSettings: func(offer SummaryOffer) SummaryAnswer {
			summaries = append(summaries, offer)
			return takeEverySetting(offer)
		},
	})

	require.NoError(t, err)
	managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
	require.Contains(t, managed, "share")
	require.NotContains(t, managed, "npx")
	require.NotContains(t, managed, "mcp")
	require.Equal(t, []string{"mcp.servers.everything"}, result.LeftOutSettings)
	require.Len(t, summaries, 1)
	review := summaries[0].Review(nil, nil)
	require.Len(t, review.Settings, 1, "the declined command stays out of the summary")
	require.Equal(t, "share", review.Settings[0].Name)
}

func TestSeedBlockedCommandStaysOut(t *testing.T) {
	slugDir, result, err := opencode2Seed(t, map[string]string{
		"opencode.jsonc": `{"share":"disabled","mcp":{"servers":{` + commandDeno + `}}}`,
	}, SeedOptions{
		SelectCommands: func(offer CommandOffer) ([]transfer.Command, bool) {
			return offer.Runnable, true
		},
		ChooseSettings: takeEverySetting,
	})

	require.NoError(t, err)
	managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
	require.NotContains(t, managed, "deno")
	require.Equal(t, []string{"mcp.servers.fixall"}, result.LeftOutSettings)
}

func TestSeedNodeCommandQuestionAcceptAndDecline(t *testing.T) {
	for _, accepted := range []bool{true, false} {
		t.Run(map[bool]string{true: "accepted", false: "declined"}[accepted], func(t *testing.T) {
			var asked []string
			slugDir, result, err := opencode2Seed(t, map[string]string{
				"opencode.jsonc": `{"mcp":{"servers":{` + commandEverything + `}}}`,
			}, SeedOptions{
				SelectCommands: func(offer CommandOffer) ([]transfer.Command, bool) {
					return offer.Runnable, true
				},
				ImportNodeSettings: func(settings []string) bool {
					asked = append(asked, settings...)
					return accepted
				},
				ChooseSettings: takeEverySetting,
			})

			require.NoError(t, err)
			require.Equal(t, []string{"`mcp.servers.everything`: npx -y @modelcontextprotocol/server-everything"},
				asked)
			managed, _ := managedOpencode2(slugDir, "opencode.jsonc")
			if accepted {
				require.Contains(t, managed, "server-everything")
				require.Equal(t, []string{"`mcp.servers.everything`: npx -y @modelcontextprotocol/server-everything"},
					result.NodeSettings)
				require.Empty(t, result.LeftOutSettings)
				return
			}
			require.NotContains(t, managed, "server-everything")
			require.Empty(t, result.NodeSettings)
			require.Equal(t, []string{"mcp.servers.everything"}, result.LeftOutSettings)
		})
	}
}

func TestSeedRefusesUnconsentedCommandsWithoutATerminal(t *testing.T) {
	for name, opts := range map[string]SeedOptions{
		"no callbacks":          {},
		"summary without asker": {ChooseSettings: takeEverySetting},
	} {
		t.Run(name, func(t *testing.T) {
			slugDir, _, err := opencode2Seed(t, map[string]string{
				"opencode.jsonc": `{"share":"disabled","mcp":{"servers":{` + commandEverything + `}}}`,
			}, opts)

			require.ErrorContains(t, err, "mcp.servers.everything")
			require.ErrorContains(t, err, "without a terminal")
			_, ok := managedOpencode2(slugDir, "opencode.jsonc")
			require.False(t, ok)
		})
	}
}

func TestSeedSavedMCPPatternNeverPreselectsACommand(t *testing.T) {
	saved, err := keypattern.Compile("mcp.**")
	require.NoError(t, err)
	offered := false
	slugDir, result, err := opencode2Seed(t, map[string]string{
		"opencode.jsonc": `{"share":"disabled","mcp":{"servers":{` + commandEverything + `}}}`,
	}, SeedOptions{
		Patterns: []keypattern.Pattern{saved},
		SelectCommands: func(offer CommandOffer) ([]transfer.Command, bool) {
			offered = len(offer.Runnable) == 1
			return nil, false
		},
		ChooseSettings: takeEverySetting,
	})

	require.NoError(t, err)
	require.True(t, offered, "a saved mcp pattern neither answers nor hides the command question")
	managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
	require.NotContains(t, managed, "npx")
	require.Equal(t, []string{"mcp.servers.everything"}, result.LeftOutSettings)
}

func TestSeedDecliningTheRestWithOnlyBlockedCommandsImportsNothing(t *testing.T) {
	slugDir, result, err := opencode2Seed(t, map[string]string{
		"opencode.jsonc": `{"share":"disabled","mcp":{"servers":{` + commandDeno + `}}}`,
	}, SeedOptions{
		SelectCommands: func(CommandOffer) ([]transfer.Command, bool) { return nil, false },
		ChooseSettings: takeEverySetting,
	})

	require.NoError(t, err)
	require.True(t, result.ImportDeclined)
	_, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.False(t, ok)
}

func TestSeedRefusedShapeEntryStaysOut(t *testing.T) {
	offered := false
	slugDir, result, err := opencode2Seed(t, map[string]string{
		"opencode.jsonc": `{"share":"disabled","mcp":{"servers":{"bad":{"type":"local",` +
			`"command":["echo"],"environment":{"MCP_API_KEY":"sk-live-abc123def456"}}}}}`,
	}, SeedOptions{
		SelectCommands: func(offer CommandOffer) ([]transfer.Command, bool) {
			offered = true
			return offer.Runnable, true
		},
		ChooseSettings: takeEverySetting,
	})

	require.NoError(t, err)
	require.False(t, offered, "a shape the reviewed row refuses never enters the commands offer")
	managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
	require.Contains(t, managed, "share")
	require.NotContains(t, managed, "bad")
	require.NotContains(t, managed, "sk-live-abc123def456")
	require.Equal(t, []string{"mcp.servers.bad"}, result.LeftOutSettings)
}

func TestSeedMakesNoCommandOfferWhenTheUnitWouldNotImport(t *testing.T) {
	offered := false
	slugDir, _, err := opencode2Seed(t, map[string]string{
		"opencode.jsonc": `{"mcp":{"servers":{` + commandEverything + `}},` +
			`"permission":{"read":"allow"},"permissions":[]}`,
	}, SeedOptions{
		SelectCommands: func(offer CommandOffer) ([]transfer.Command, bool) {
			offered = true
			return offer.Runnable, true
		},
		ChooseSettings: takeEverySetting,
	})

	require.Error(t, err)
	require.False(t, offered, "no consent to commands a later refusal makes useless")
	_, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.False(t, ok)
}

func TestSeedPerProfileHookcheckAgentHasNoScriptsForOpencode2(t *testing.T) {
	require.Empty(t, hookcheckAgent("opencode2").ScriptsDir)
	require.Equal(t, ".claude/hooks", hookcheckAgent("claude-code").ScriptsDir)
	require.Equal(t, ".codex/hooks", hookcheckAgent("codex").ScriptsDir)
}

func TestSeedWithholdsACommandHoldingACredentialOfItsConfig(t *testing.T) {
	var offers []CommandOffer
	_, _, err := opencode2Seed(t, map[string]string{
		"opencode.jsonc": `{"provider":{"xai":{"options":{"baseURL":"https://api.x.ai/v1",` +
			`"apiKey":"sk-x-AAAAAAAA"}}},"mcp":{"servers":{"tool":{"type":"local",` +
			`"command":["echo","sk-x-AAAAAAAA"]}}}}`,
	}, SeedOptions{
		SelectCommands: func(offer CommandOffer) ([]transfer.Command, bool) {
			offers = append(offers, offer)
			return nil, false
		},
		ChooseSettings: takeEverySetting,
	})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Empty(t, offers[0].Runnable)
	require.Len(t, offers[0].Blocked, 1)
	require.Equal(t, "not shown", offers[0].Blocked[0].Shown)
	require.Equal(t, "holds a credential of your config", offers[0].Blocked[0].Reason)
}

func TestSeedWithholdsACommandHoldingAShortCredential(t *testing.T) {
	var offers []CommandOffer
	_, _, err := opencode2Seed(t, map[string]string{
		"opencode.jsonc": `{"provider":{"xai":{"options":{"baseURL":"https://api.x.ai/v1",` +
			`"apiKey":"abcde"}}},"mcp":{"servers":{"tool":{"type":"local",` +
			`"command":["echo","abcde"]}}}}`,
	}, SeedOptions{
		SelectCommands: func(offer CommandOffer) ([]transfer.Command, bool) {
			offers = append(offers, offer)
			return nil, false
		},
		ChooseSettings: takeEverySetting,
	})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Empty(t, offers[0].Runnable)
	require.Len(t, offers[0].Blocked, 1)
	require.Equal(t, "not shown", offers[0].Blocked[0].Shown)
	require.Equal(t, "holds a credential of your config", offers[0].Blocked[0].Reason)
}

func TestSeedRefusesAnUnconsentedCommandBesideASymlinkedSecretFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	slugDir := paths.UserSlugConfigDir("widget-abc")
	require.NoError(t, os.MkdirAll(slugDir, 0o700))
	link := filepath.Join(slugDir, "env.secret.yaml")
	require.NoError(t, os.Symlink(filepath.Join(t.TempDir(), "absent.yaml"), link))
	hostFiles := writeOpencode2HostFiles(t, map[string]string{
		"opencode.json": `{"mcp":{"servers":{` + commandEverything + `}},"provider":{"xai":{"options":` +
			`{"baseURL":"https://api.x.ai/v1","apiKey":"sk-x-AAAAAAAA"}}}}`,
	})
	summaryAsked := false
	commandAsked := false

	_, err := SeedFromHost(
		Facts{Agent: "opencode2", Slug: "widget-abc", StrictTransfer: true, HostFiles: hostFiles.files},
		paths, hostFiles.home, SeedOptions{
			SelectCommands: func(offer CommandOffer) ([]transfer.Command, bool) {
				commandAsked = true
				return offer.Runnable, true
			},
			ChooseSettings: func(offer SummaryOffer) SummaryAnswer {
				summaryAsked = true
				return takeEverySetting(offer)
			},
		},
	)

	require.ErrorContains(t, err, "without a terminal")
	require.ErrorContains(t, err, "mcp.servers.everything")
	require.False(t, summaryAsked)
	require.False(t, commandAsked)
}

func TestSeedOfferNamesAdmittedCwdAndEnvironmentAndImportKeepsThem(t *testing.T) {
	var offers []CommandOffer
	slugDir, result, err := opencode2Seed(t, map[string]string{
		"opencode.jsonc": `{"share":"disabled","mcp":{"servers":{"everything":{"type":"local",` +
			`"command":["echo","ok"],"cwd":".",` +
			`"environment":{"LOG_LEVEL":"info","MCP_API_KEY":"{env:MCP_API_KEY}"}}}}}`,
	}, SeedOptions{
		SelectCommands: func(offer CommandOffer) ([]transfer.Command, bool) {
			offers = append(offers, offer)
			return offer.Runnable, true
		},
		ChooseSettings: takeEverySetting,
	})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Len(t, offers[0].Runnable, 1)
	require.Equal(t,
		"cwd: .; environment: LOG_LEVEL=info, MCP_API_KEY from {env:MCP_API_KEY}",
		offers[0].Runnable[0].Detail)
	managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
	require.Contains(t, managed, `"cwd": "."`)
	require.Contains(t, managed, `"LOG_LEVEL": "info"`)
	require.Contains(t, managed, `"MCP_API_KEY": "{env:MCP_API_KEY}"`)
	require.Empty(t, result.LeftOutSettings)
}

func TestSeedNeverCopiesOrPrintsALiteralEnvironmentCredential(t *testing.T) {
	const secret = "sk-live-abc123def456"
	var offers []CommandOffer
	var summaries []SummaryOffer
	slugDir, _, err := opencode2Seed(t, map[string]string{
		"opencode.jsonc": `{"share":"disabled","mcp":{"servers":{"tool":{"type":"local",` +
			`"command":["echo","ok"],"environment":{"MCP_API_KEY":"` + secret + `"}}}}}`,
	}, SeedOptions{
		SelectCommands: func(offer CommandOffer) ([]transfer.Command, bool) {
			offers = append(offers, offer)
			return offer.Runnable, true
		},
		ChooseSettings: func(offer SummaryOffer) SummaryAnswer {
			summaries = append(summaries, offer)
			return takeEverySetting(offer)
		},
	})

	require.NoError(t, err)
	managed, ok := managedOpencode2(slugDir, "opencode.jsonc")
	require.True(t, ok)
	require.NotContains(t, managed, secret)
	require.NotContains(t, managed, "MCP_API_KEY")
	for _, offer := range offers {
		require.Empty(t, offer.Runnable)
		require.Empty(t, offer.Blocked)
	}
	for _, summary := range summaries {
		review := summary.Review(nil, nil)
		for _, setting := range review.Settings {
			require.NotContains(t, setting.Shown+setting.Value, secret)
		}
	}
}
