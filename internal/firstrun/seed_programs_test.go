package firstrun

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/hookcheck"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// takePrograms takes over the settings named besides the recommended ones and
// records each offer.
func takePrograms(offers *[]SummaryOffer, names ...string) func(SummaryOffer) SummaryAnswer {
	return func(offer SummaryOffer) SummaryAnswer {
		*offers = append(*offers, offer)
		answer := takeEverySetting(offer)
		for index, setting := range offer.Review(nil, nil).Settings {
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
	for index, setting := range offers[0].Review(nil, nil).Settings {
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
	require.Equal(t, []string{"copies its script ~/.claude/hooks/status.sh"}, check.Notes)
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

func TestSeedCopiesNoDeclinedScriptForTheStatusLine(t *testing.T) {
	settings := `{"hooks":{"Stop":[{"hooks":[` +
		`{"type":"command","command":"echo done"},` +
		`{"type":"command","command":"bash ~/.claude/hooks/check.sh"}]}]},` +
		`"statusLine":{"type":"command","command":"~/.claude/hooks/check.sh"}}`
	var offers []SummaryOffer
	var hookOffers []HookOffer

	slugDir, _, err := claudeCodeStrictSeedIn(t, settings,
		map[string]string{".claude/hooks/check.sh": fallbackHookScript},
		SeedOptions{
			SelectHooks:    answerUnsureScripts(&hookOffers, map[string]bool{"check.sh": false}),
			ChooseSettings: takePrograms(&offers, "statusLine"),
		})

	require.NoError(t, err)
	require.Len(t, hookOffers, 1)
	require.Equal(t, []string{
		"its script is not copied: line 2 of the script may contain a secret; the copy was declined",
	}, programCheck(t, offers, "statusLine").Notes)
	require.NoFileExists(t, filepath.Join(slugDir, "claude", "hooks", "check.sh"))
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
			note:    "its script is not copied: the script looks like it holds a secret from line 2",
		},
		"a line the screen is unsure of": {
			command: "~/.claude/hooks/status.sh",
			files: map[string]string{".claude/hooks/status.sh": "#!/bin/sh\n" +
				`echo "${CORP_TOKEN:+$CORP_TOKEN}"; sha256sum README.md` + "\n"},
			note: "its script is not copied: the script looks like it holds a secret from line 2",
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

func TestSeedNamesTheProgramsAStatusLineNeedsThatTheImageLacks(t *testing.T) {
	var offers []SummaryOffer

	_, _, _ = claudeCodeStrictSeedWith(t, statusLine("uvx x"),
		SeedOptions{ChooseSettings: takePrograms(&offers, "statusLine")})

	check := programCheck(t, offers, "statusLine")
	require.Equal(t, []string{"`uvx` is not in the sandbox image"}, check.Notes)
	require.Empty(t, check.Scripts)
	require.False(t, check.NeedsNode)
}

// TestSeedDoesNotAskAboutNodeForTheClaudeMCPServers pins #1800: the import
// never offers node for an mcpServers entry of settings.json, because it never
// takes the table over.
func TestSeedDoesNotAskAboutNodeForTheClaudeMCPServers(t *testing.T) {
	var asked [][]string

	_, _, err := claudeCodeStrictSeedWith(t, `{"mcpServers":{"tool":{"command":"npx","args":["x"]}}}`,
		SeedOptions{
			ChooseSettings:     takeEverySetting,
			ImportNodeSettings: func(settings []string) bool { asked = append(asked, settings); return true },
		})

	require.NoError(t, err)
	require.Empty(t, asked)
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

	require.NotNil(t, offers[0].Review(nil, nil).Settings[0].Refusal)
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

// namedSecretServers hold credentials the walk refuses and only their key or
// flag names.
const namedSecretServers = `"mcpServers":{` +
	`"flag":{"command":"tool","args":["--api-key","plainlookingvalue1"]},` +
	`"env":{"command":"tool","env":{"API_KEY":"plainlookingvalue2"}},` +
	`"header":{"url":"http://localhost:1","headers":{"X-Api-Key":"plainlookingvalue3"}}},`

func TestSeedCopiesNoFileThatHoldsACredentialItsKeyNames(t *testing.T) {
	for _, value := range []string{"plainlookingvalue1", "plainlookingvalue2", "plainlookingvalue3"} {
		t.Run(value, func(t *testing.T) {
			var offers []SummaryOffer
			content := "#!/bin/sh\necho " + value + "\n"

			slugDir, result, _ := claudeCodeStrictSeedIn(t,
				"{"+namedSecretServers+
					`"hooks":{"Stop":[{"hooks":[{"type":"command","command":"sh ~/.claude/hooks/hook.sh"}]}]},`+
					strings.TrimPrefix(statusLine("~/.claude/hooks/status.sh"), "{"),
				map[string]string{
					".claude/hooks/status.sh": content, ".claude/hooks/hook.sh": content,
					".claude/CLAUDE.md": "use " + value + "\n",
				},
				SeedOptions{ChooseSettings: takePrograms(&offers, "statusLine"), SelectHooks: importAllHooks})

			require.Equal(t,
				[]string{"its script is not copied: the script holds the value of a credential of your settings"},
				programCheck(t, offers, "statusLine").Notes)
			require.NoFileExists(t, filepath.Join(slugDir, "claude", "hooks", "status.sh"))
			require.NoFileExists(t, filepath.Join(slugDir, "claude", "hooks", "hook.sh"))
			require.NoFileExists(t, filepath.Join(slugDir, "claude", "CLAUDE.md"))
			require.Empty(t, result.InstructionFiles)
		})
	}
}

func TestSeedScreensNoSwitchPathNumberOrShortValueOfASecretNamedKey(t *testing.T) {
	var offers []SummaryOffer
	script := "#!/bin/sh\necho true /home/me/keys/api.key 12000000 short ~/.ssh/id_ed25519 production my-project\n"

	_, _, err := claudeCodeStrictSeedIn(t,
		`{"mcpServers":{"t":{"command":"tool","args":["--api-key","/home/me/keys/api.key","--token","short"],`+
			`"env":{"API_KEY_FILE":"~/.ssh/id_ed25519","USE_TOKEN":"true","MAX_THINKING_TOKENS":"12000000",`+
			`"APP_ENV":"production"},"inputs":[{"name":"project","value":"my-project"}]}},`+
			strings.TrimPrefix(statusLine("~/.claude/hooks/status.sh"), "{"),
		map[string]string{".claude/hooks/status.sh": script},
		SeedOptions{ChooseSettings: takePrograms(&offers, "statusLine")})

	require.NoError(t, err)
	require.Equal(t, []string{"status.sh"}, programCheck(t, offers, "statusLine").Scripts)
}

func TestSeedSaysThatAProgramRunsTheFileAlreadyAtItsScript(t *testing.T) {
	const runsThere = "; the command then runs the file already there"
	for name, test := range map[string]struct {
		existing      string
		home          bool
		symlinkedDir  bool
		symlinkedFile bool
		files         map[string]string
		note          string
	}{
		"managed": {
			existing: "claude/hooks/status.sh",
			files:    map[string]string{".claude/hooks/status.sh": "#!/bin/sh\nPASSWORD=hunter2hunter2\n"},
			note:     "its script is not copied: the script looks like it holds a secret from line 2" + runsThere,
		},
		"project": {
			existing: "project",
			files:    map[string]string{},
			note:     "its script is not copied: the script is missing" + runsThere,
		},
		"home entry": {
			home:  true,
			files: map[string]string{},
			note:  "its script is not copied: the script is missing" + runsThere,
		},
		"another file there": {
			existing: "other project file",
			files:    map[string]string{},
			note:     "its script is not copied: the script is missing",
		},
		"nothing there": {
			files: map[string]string{},
			note:  "its script is not copied: the script is missing",
		},
		"below a symlinked managed directory": {
			existing:     "project",
			symlinkedDir: true,
			files:        map[string]string{".claude/hooks/status.sh": "#!/bin/sh\n"},
			note:         "its script is not copied: the managed destination path goes through a symlink",
		},
		"at a symlinked managed script file": {
			existing:      "project",
			symlinkedFile: true,
			files:         map[string]string{".claude/hooks/status.sh": "#!/bin/sh\n"},
			note:          "its script is not copied: the managed destination path goes through a symlink",
		},
	} {
		t.Run(name, func(t *testing.T) {
			home := scriptsHome(t, nil)
			for path, content := range test.files {
				writeScriptFile(t, filepath.Join(home, path), content)
			}
			targetDir := filepath.Join(t.TempDir(), "claude")
			if test.symlinkedDir {
				outside := t.TempDir()
				writeScriptFile(t, filepath.Join(outside, "status.sh"), "#!/bin/sh\n")
				require.NoError(t, os.MkdirAll(targetDir, 0o700))
				require.NoError(t, os.Symlink(outside, filepath.Join(targetDir, "hooks")))
			}
			if test.symlinkedFile {
				outside := filepath.Join(t.TempDir(), "status.sh")
				writeScriptFile(t, outside, "#!/bin/sh\n")
				require.NoError(t, os.MkdirAll(filepath.Join(targetDir, "hooks"), 0o700))
				require.NoError(t, os.Symlink(outside, filepath.Join(targetDir, "hooks", "status.sh")))
			}
			scopeDir := t.TempDir()
			scopes := []configpaths.ConfigScope{{Kind: configpaths.ScopeProject, Dir: scopeDir}}
			switch {
			case test.existing == "claude/hooks/status.sh":
				writeScriptFile(t, filepath.Join(targetDir, "hooks", "status.sh"), "#!/bin/sh\n")
			case test.existing == "project":
				writeScriptFile(
					t,
					filepath.Join(scopes[0].AgentConfigDir("claude"), "hooks", "status.sh"),
					"#!/bin/sh\n",
				)
			case test.existing == "other project file":
				writeScriptFile(
					t,
					filepath.Join(scopes[0].AgentConfigDir("claude"), "hooks", "other.sh"),
					"#!/bin/sh\n",
				)
			case test.home:
				writeScriptFile(t, filepath.Join(scopeDir, "other"), "#!/bin/sh\n")
				writeScriptFile(t, filepath.Join(scopeDir, "config.yaml"),
					"home:\n  .claude/hooks/status.sh: other\n")
			}
			run := programRun(t, "claude-code")
			run.hookScripts = newHookScripts(home, targetDir, scopes)
			var check ProgramCheck

			run.checkCommand(&check, "~/.claude/hooks/status.sh", true)

			require.Equal(t, []string{test.note}, check.Notes)
		})
	}
}

func writeScriptFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

func TestSeedSaysThatACommandItCannotShowWasNotChecked(t *testing.T) {
	var offers []SummaryOffer

	_, _, _ = claudeCodeStrictSeedWith(t, statusLine(`jq .\njq .`),
		SeedOptions{ChooseSettings: takePrograms(&offers)})

	require.Equal(t, []string{"the command is not shown and was not checked; see Show values"},
		programCheck(t, offers, "statusLine").Notes)
}

func TestNodejsNeedsNode(t *testing.T) {
	run := programRun(t, "claude-code")
	var check ProgramCheck

	run.checkCommand(&check, "nodejs server.js", false)

	require.Equal(t, ProgramCheck{Notes: nil, Scripts: nil, NeedsNode: true}, check)
}

func TestSeedReadsNoShellSyntaxInTheArgumentsOfAServer(t *testing.T) {
	var offers []SummaryOffer

	_, _, _ = claudeCodeStrictSeedWith(t,
		`{"mcpServers":{"tool":{"command":"python3","args":["x;npm","$(node --version)"]}}}`,
		SeedOptions{ChooseSettings: takePrograms(&offers)})

	require.Equal(t, ProgramCheck{Notes: nil, Scripts: nil, NeedsNode: false},
		programCheck(t, offers, "mcpServers.tool"))
}

func TestARejectedScriptCopyNeedsNodeOnlyWhereTheCommandCallsIt(t *testing.T) {
	for command, needed := range map[string]bool{
		"~/.claude/hooks/s.js":      false,
		"node ~/.claude/hooks/s.js": true,
	} {
		t.Run(command, func(t *testing.T) {
			scopeDir := t.TempDir()
			scopes := []configpaths.ConfigScope{{Kind: configpaths.ScopeProject, Dir: scopeDir}}
			writeScriptFile(t, filepath.Join(scopes[0].AgentConfigDir("claude"), "hooks", "s.js"), "#!/bin/sh\n")
			home := scriptsHome(t, map[string]string{"s.js": "#!/usr/bin/env node\n"})
			run := programRun(t, "claude-code")
			run.hookScripts = newHookScripts(home, filepath.Join(t.TempDir(), "claude"), scopes)
			var check ProgramCheck

			run.checkCommand(&check, command, true)

			require.Empty(t, check.Scripts)
			require.Equal(t, needed, check.NeedsNode)
		})
	}
}

func TestACopiedScriptNeedsNodeOnlyWhereNodeRunsItAndTheImageLacksIt(t *testing.T) {
	for name, test := range map[string]struct {
		agent, script string
		before, want  bool
	}{
		"a node script":            {agent: "claude-code", script: "#!/usr/bin/env node\n", want: true},
		"a shell script":           {agent: "claude-code", script: "#!/bin/sh\n"},
		"node in the image":        {agent: "pi", script: "#!/usr/bin/env node\n"},
		"needed by an earlier one": {agent: "claude-code", script: "#!/bin/sh\n", before: true, want: true},
	} {
		t.Run(name, func(t *testing.T) {
			run := programRun(t, test.agent)
			run.hookScripts = newHookScripts(
				scriptsHome(t, map[string]string{"s": test.script}), t.TempDir(), nil)
			check := ProgramCheck{Notes: nil, Scripts: nil, NeedsNode: test.before}

			run.checkCommand(&check, "~/.claude/hooks/s", true)

			require.Equal(t, []string{"s"}, check.Scripts)
			require.Equal(t, test.want, check.NeedsNode)
		})
	}
}

// TestSeedCopiesAStatusLineScriptWhoseCommandIsAFallback pins the plain screen
// where no question can be asked: the fallback of a key-like variable that is a
// command stays a pass, as yesterday, and the script copies.
func TestSeedCopiesAStatusLineScriptWhoseCommandIsAFallback(t *testing.T) {
	var offers []SummaryOffer

	slugDir, _, err := claudeCodeStrictSeedIn(
		t,
		statusLine("sh ~/.claude/hooks/status.sh"),
		map[string]string{
			".claude/hooks/status.sh": "#!/bin/sh\n" + `echo ${API_TOKEN:-$(cat secrets-v2/token)}` + "\n",
		},
		SeedOptions{ChooseSettings: takePrograms(&offers, "statusLine")},
	)

	require.NoError(t, err)
	check := programCheck(t, offers, "statusLine")
	require.Equal(t, []string{"copies its script ~/.claude/hooks/status.sh"}, check.Notes)
	require.FileExists(t, filepath.Join(slugDir, "claude", "hooks", "status.sh"))
}
