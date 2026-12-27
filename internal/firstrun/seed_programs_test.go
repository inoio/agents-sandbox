package firstrun

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// takePrograms takes over the settings named besides the recommended ones and
// records each offer.
func takePrograms(offers *[]SummaryOffer, names ...string) func(SummaryOffer) SummaryAnswer {
	return func(offer SummaryOffer) SummaryAnswer {
		*offers = append(*offers, offer)
		answer := takeEverySetting(offer)
		for index, setting := range offer.Review(nil).Settings {
			if len(setting.Commands) > 0 && !slices.Contains(names, setting.Name) {
				answer.LeftOut = append(answer.LeftOut, index)
			}
		}
		return answer
	}
}

// programCheck is the check of the setting named in the one recorded offer.
func programCheck(t *testing.T, offers []SummaryOffer, name string) ProgramCheck {
	t.Helper()
	require.Len(t, offers, 1)
	for index, setting := range offers[0].Review(nil).Settings {
		if setting.Name == name {
			return offers[0].Programs[index]
		}
	}
	require.FailNow(t, "no setting "+name)
	return ProgramCheck{}
}

func statusLine(command string) string {
	return `{"statusLine":{"type":"command","command":"` + command + `"}}`
}

func TestSeedCopiesTheScriptOfAStatusLineThatIsTakenOver(t *testing.T) {
	var offers []SummaryOffer

	slugDir, result, err := claudeCodeStrictSeedIn(t, statusLine("~/.claude/hooks/status.sh"),
		map[string]string{".claude/hooks/status.sh": "#!/bin/sh\nnode -v\n"},
		SeedOptions{ChooseSettings: takePrograms(&offers, "statusLine")})

	require.NoError(t, err)
	check := programCheck(t, offers, "statusLine")
	require.Equal(t, []string{"status.sh"}, check.Scripts)
	require.Equal(t, []string{
		"copies its script ~/.claude/hooks/status.sh",
		"needs node, which the sandbox image lacks",
	}, check.Notes)
	require.True(t, check.NeedsNode)
	script, err := os.ReadFile(filepath.Join(slugDir, "claude", "hooks", "status.sh"))
	require.NoError(t, err)
	require.Equal(t, "#!/bin/sh\nnode -v\n", string(script))
	require.Equal(t, []string{"`statusLine`: ~/.claude/hooks/status.sh"}, result.NodeSettings)
}

func TestSeedCopiesNoScriptOfAStatusLineThatIsLeftOut(t *testing.T) {
	var offers []SummaryOffer

	slugDir, _, err := claudeCodeStrictSeedIn(t, `{"model":"claude-sonnet-4-5","statusLine":`+
		`{"type":"command","command":"sh ~/.claude/hooks/status.sh"}}`,
		map[string]string{".claude/hooks/status.sh": "echo\n"},
		SeedOptions{ChooseSettings: takePrograms(&offers)})

	require.NoError(t, err)
	require.NoFileExists(t, filepath.Join(slugDir, "claude", "hooks", "status.sh"))
	require.NotContains(t, managedClaudeSettings(t, slugDir), "statusLine")
}

func TestSeedSaysWhyTheScriptOfAProgramIsNotCopied(t *testing.T) {
	const token = "ghp_0123456789abcdefghijklmnopqrstuvwxyz"
	for name, test := range map[string]struct {
		command string
		files   map[string]string
		note    string
	}{
		"outside the hooks directory": {
			command: "~/bin/status.sh",
			note:    "names a file that is not copied; it fails in the sandbox if the file is not there",
		},
		"a secret in it": {
			command: "~/.claude/hooks/status.sh",
			files:   map[string]string{".claude/hooks/status.sh": "#!/bin/sh\nTOKEN=" + token + "\n"},
			note:    "its script is not copied: the script looks like it holds a secret",
		},
		"the value of a referenced variable": {
			command: "~/.claude/hooks/status.sh",
			files: map[string]string{
				".claude/hooks/status.sh": "#!/bin/sh\necho referenced-value-1234\n",
			},
			note: "its script is not copied: the script holds the value of STATUS_TOKEN",
		},
	} {
		t.Run(name, func(t *testing.T) {
			var offers []SummaryOffer

			settings := `{"mcpServers":{"t":{"url":"https://x.example","headers":{"A":"${STATUS_TOKEN}"}}},` +
				strings.TrimPrefix(statusLine(test.command), "{")

			slugDir, _, _ := claudeCodeStrictSeedIn(t, settings, test.files, SeedOptions{
				ChooseSettings: takePrograms(&offers, "statusLine"),
				LookupEnv:      func(string) (string, bool) { return "referenced-value-1234", true },
			})

			check := programCheck(t, offers, "statusLine")
			require.Equal(t, []string{test.note}, check.Notes)
			require.Empty(t, check.Scripts)
			require.NoFileExists(t, filepath.Join(slugDir, "claude", "hooks", "status.sh"))
		})
	}
}

func TestSeedNamesTheProgramsAServerNeedsThatTheImageLacks(t *testing.T) {
	var offers []SummaryOffer

	_, _, _ = claudeCodeStrictSeedWith(t,
		`{"mcpServers":{"tool":{"command":"uvx","args":["x"]}}}`,
		SeedOptions{ChooseSettings: takePrograms(&offers)})

	check := programCheck(t, offers, "mcpServers.tool")
	require.Equal(t, []string{"`uvx` is not in the sandbox image"}, check.Notes)
	require.Empty(t, check.Scripts)
	require.False(t, check.NeedsNode)
}

func TestSeedLeavesOutAProgramThatNeedsNodeWhenNodeIsTurnedDown(t *testing.T) {
	var offers []SummaryOffer
	var asked [][]string

	slugDir, result, err := claudeCodeStrictSeedIn(t,
		`{"model":"claude-sonnet-4-5","statusLine":{"type":"command","command":"node ~/.claude/hooks/s.js"}}`,
		map[string]string{".claude/hooks/s.js": "\n"},
		SeedOptions{
			ChooseSettings: takePrograms(&offers, "statusLine"),
			ImportNodeSettings: func(settings []string) bool {
				asked = append(asked, settings)
				return false
			},
		})

	require.NoError(t, err)
	require.Equal(t, [][]string{{"`statusLine`: node ~/.claude/hooks/s.js"}}, asked)
	require.Empty(t, result.NodeSettings)
	require.Equal(t, []string{"statusLine"}, result.LeftOutSettings)
	require.NotContains(t, managedClaudeSettings(t, slugDir), "statusLine")
	require.NoFileExists(t, filepath.Join(slugDir, "claude", "hooks", "s.js"))
}

func TestSeedRefusesAProgramWhoseCommandHoldsASecret(t *testing.T) {
	var offers []SummaryOffer

	slugDir, _, _ := claudeCodeStrictSeedWith(t,
		statusLine("status --token=ghp_0123456789abcdefghijklmnopqrstuvwxyz"),
		SeedOptions{ChooseSettings: takePrograms(&offers, "statusLine")})

	require.NotNil(t, offers[0].Review(nil).Settings[0].Refusal)
	require.Equal(t, "{}", strings.TrimSpace(managedClaudeSettings(t, slugDir)))
}

func TestNoScriptOfAProgramIsCopiedBesideAnUnreadableConfig(t *testing.T) {
	scripts := newHookScripts(t.TempDir(), t.TempDir(), nil)
	scripts.unreadableConfigs = []string{"settings.json"}

	problem := seedRun{hookScripts: scripts}.scriptProblem(hookcheck.ScriptCall{Path: "status.sh"})

	require.Equal(t, "a config file cannot be read, so it cannot be checked for your secrets", problem)
}

func TestProgramsAreCheckedOnlyForListedSettingsWithACommand(t *testing.T) {
	run := programRun(t, "claude-code")
	review := transfer.ImportReview{
		Settings: []transfer.ImportSetting{
			{Name: "hidden", Commands: []string{"jq ."}},
			{Name: "model"},
			{Name: "tool", Commands: []string{"jq ."}},
		},
		LeftOutPaths: nil, Refusals: nil,
	}

	checks := run.checkPrograms(review, map[int]bool{0: true})

	require.Equal(t, map[int]ProgramCheck{2: {}}, checks)
}

func TestNodeIsNeededOnlyWhereTheImageLacksIt(t *testing.T) {
	for agentName, needed := range map[string]bool{"claude-code": true, "pi": false} {
		t.Run(agentName, func(t *testing.T) {
			run := programRun(t, agentName)
			var check ProgramCheck

			run.checkCommand(&check, "node server.js", false)
			run.checkCommand(&check, "node ~/.claude/hooks/s.js", true)
			run.checkCommand(&check, "~/.claude/hooks/plain.sh", true)
			run.checkCommand(&check, "jq .", false)

			require.Equal(t, needed, check.NeedsNode)
		})
	}
}

func TestNoScriptIsCopiedForACommandNoShellReads(t *testing.T) {
	run := programRun(t, "claude-code")
	run.hookScripts = newHookScripts(scriptsHome(t, map[string]string{"s.sh": "#!/bin/sh\n"}), t.TempDir(), nil)
	var check ProgramCheck

	run.checkCommand(&check, "~/.claude/hooks/s.sh", false)

	require.Equal(t, ProgramCheck{Notes: []string{fileNotCopiedNote}, Scripts: nil, NeedsNode: false}, check)
}

func programRun(t *testing.T, agentName string) seedRun {
	t.Helper()
	profile, known := agent.Lookup(agentName)
	require.True(t, known)
	return seedRun{profile: profile, hookScripts: newHookScripts(t.TempDir(), t.TempDir(), nil)}
}

func TestSeedDoesNotAskAboutNodeWhenNothingNeedsIt(t *testing.T) {
	var offers []SummaryOffer
	asked := 0

	_, _, err := claudeCodeStrictSeedWith(t, statusLine("jq ."), SeedOptions{
		ChooseSettings:     takePrograms(&offers, "statusLine"),
		ImportNodeSettings: func([]string) bool { asked++; return true },
	})

	require.NoError(t, err)
	require.Zero(t, asked)
}
