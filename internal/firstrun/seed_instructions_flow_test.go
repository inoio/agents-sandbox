package firstrun

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

func TestSeedFromHostNamesCopiedFilesWhoseFrontmatterWidensWhatTheAgentMayDo(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	declaring := map[string]string{
		".claude/agents/deploy.md":      "---\nname: deploy\ndescription: Use when: deploying\npermissionMode: bypassPermissions\n---\n",
		".claude/commands/ship.md":      "\ufeff---\r\n\"hooks\":\r\n  Stop: []\r\n---\r\nbody\r\n",
		".claude/commands/inline.md":    "---\n{name: x, hooks: {}}\n---\n",
		".claude/commands/indented.md":  "---\n  permissionMode: plan\n---\n",
		".claude/skills/check/SKILL.md": "---\nallowed-tools: Bash(*)\nmcpServers : {}\n'hooks': {}\n---\n",
	}
	plain := map[string]string{
		".claude/CLAUDE.md":             "# rules\nhooks: none\n",
		".claude/agents/body.md":        "---\nname: a\n---\nhooks:\n",
		".claude/agents/nested.md":      "---\ndescription: |\n  hooks: nothing\nmetadata:\n  permissionMode: x\n---\n",
		".claude/agents/unclosed.md":    "---\nhooks:\n",
		".claude/commands/lookalike.md": "---\nhooksmith: x\n---\n",
		".claude/commands/late.md":      "intro\n---\nhooks:\n---\n",
	}
	for rel, content := range declaring {
		writeHostFile(t, hostHome, rel, content)
	}
	for rel, content := range plain {
		writeHostFile(t, hostHome, rel, content)
	}

	result, err := SeedFromHost(claudeCodeSeedFacts(), paths, hostHome, SeedOptions{})

	require.NoError(t, err)
	require.Equal(t, len(declaring)+len(plain), result.InstructionFiles)
	require.Equal(t, []UnreviewedInstruction{
		{Path: "commands/indented.md", Keys: []string{"permissionMode"}},
		{Path: "commands/inline.md", Keys: []string{"hooks"}},
		{Path: "commands/ship.md", Keys: []string{"hooks"}},
		{Path: "agents/deploy.md", Keys: []string{"permissionMode"}},
		{Path: "skills/check/SKILL.md", Keys: []string{"hooks", "mcpServers", "allowed-tools"}},
	}, result.UnreviewedInstructions)
	for rel, content := range declaring {
		copied, readErr := os.ReadFile(filepath.Join(managedClaudeDir(paths), strings.TrimPrefix(rel, ".claude/")))
		require.NoError(t, readErr)
		require.Equal(t, content, string(copied), "the file is copied unchanged")
	}
}

func TestSeedFromHostReportsSymlinkedInstructionDestinations(t *testing.T) {
	for name, strictTransfer := range map[string]bool{"heuristic": false, "strict": true} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			hostHome := t.TempDir()
			writeHostFile(t, hostHome, ".claude/commands/team/review.md", "Host review\n")
			writeHostFile(t, hostHome, ".claude/agents/plan.md", "Host plan\n")
			const slug = "widget-abc"
			managedDir := filepath.Join(paths.UserSlugConfigDir(slug), "claude")
			outsideCommands := t.TempDir()
			require.NoError(t, os.MkdirAll(managedDir, 0o755))
			require.NoError(t, os.Symlink(outsideCommands, filepath.Join(managedDir, "commands")))
			outsidePlan := filepath.Join(t.TempDir(), "plan.md")
			require.NoError(t, os.WriteFile(outsidePlan, []byte("outside plan\n"), 0o600))
			require.NoError(t, os.MkdirAll(filepath.Join(managedDir, "agents"), 0o755))
			planDestination := filepath.Join(managedDir, "agents", "plan.md")
			require.NoError(t, os.Symlink(outsidePlan, planDestination))
			writeHostFile(t, paths.UserConfigDir(), "claude/commands/team/review.md", "Other scope review\n")
			writeHostFile(t, paths.UserConfigDir(), "claude/agents/plan.md", "Other scope plan\n")
			facts, err := BuildFacts("claude-code", slug, hostHome,
				Gates{Learn: true, StrictTransfer: strictTransfer}, paths)
			require.NoError(t, err)

			result, err := SeedFromHost(facts, paths, hostHome, SeedOptions{})

			require.NoError(t, err)
			require.NoFileExists(t, filepath.Join(outsideCommands, "team/review.md"))
			require.Zero(t, result.InstructionFiles)
			require.Empty(t, result.KeptInstructions)
			require.ElementsMatch(t, []string{
				filepath.Join(managedDir, "commands/team/review.md"),
				planDestination,
			},
				result.SymlinkedInstructions)
			require.True(t, symlinkAt(planDestination))
			planContent, err := os.ReadFile(outsidePlan)
			require.NoError(t, err)
			require.Equal(t, "outside plan\n", string(planContent))
		})
	}
}

func TestSeedFromHostRechecksInstructionDestinationSymlinksUnderLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".claude/CLAUDE.md", "Host rules\n")
	const slug = "widget-abc"
	facts, err := BuildFacts("claude-code", slug, hostHome, Gates{Learn: true}, paths)
	require.NoError(t, err)
	target := filepath.Join(paths.UserSlugConfigDir(slug), "claude", "CLAUDE.md")
	outside := filepath.Join(t.TempDir(), "CLAUDE.md")
	require.NoError(t, os.WriteFile(outside, []byte("outside rules\n"), 0o600))
	acquire := acquireSeedLock
	t.Cleanup(func() { acquireSeedLock = acquire })
	acquireSeedLock = func(slug, name string, onWait func()) (func(), error) {
		release, lockErr := acquire(slug, name, onWait)
		if lockErr != nil {
			return nil, lockErr
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			release()
			return nil, err
		}
		if err := os.Symlink(outside, target); err != nil {
			release()
			return nil, err
		}
		return release, nil
	}

	result, err := SeedFromHost(facts, paths, hostHome, SeedOptions{})

	require.NoError(t, err)
	require.Zero(t, result.InstructionFiles)
	require.Empty(t, result.KeptInstructions)
	require.Equal(t, []string{target}, result.SymlinkedInstructions)
	require.True(t, symlinkAt(target))
	content, err := os.ReadFile(outside)
	require.NoError(t, err)
	require.Equal(t, "outside rules\n", string(content))
}

func TestSeedFromHostRechecksAgentConfigDirectorySymlinkUnderLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".claude/CLAUDE.md", "Host rules\n")
	const slug = "widget-abc"
	facts, err := BuildFacts("claude-code", slug, hostHome, Gates{Learn: true}, paths)
	require.NoError(t, err)
	managedDir := filepath.Join(paths.UserSlugConfigDir(slug), "claude")
	outside := t.TempDir()
	acquire := acquireSeedLock
	t.Cleanup(func() { acquireSeedLock = acquire })
	acquireSeedLock = func(slug, name string, onWait func()) (func(), error) {
		release, lockErr := acquire(slug, name, onWait)
		if lockErr != nil {
			return nil, lockErr
		}
		if err := os.MkdirAll(filepath.Dir(managedDir), 0o700); err != nil {
			release()
			return nil, err
		}
		if err := os.Symlink(outside, managedDir); err != nil {
			release()
			return nil, err
		}
		return release, nil
	}

	result, err := SeedFromHost(facts, paths, hostHome, SeedOptions{})

	require.ErrorContains(t, err, "symlinked agent config directory")
	require.Zero(t, result.InstructionFiles)
	require.NoFileExists(t, filepath.Join(outside, "CLAUDE.md"))
}

func TestSeedFromHostRefusesASymlinkedAgentConfigDirectory(t *testing.T) {
	for name, strictTransfer := range map[string]bool{"heuristic": false, "strict": true} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			hostHome := t.TempDir()
			writeHostFile(t, hostHome, ".claude/commands/review.md", "Host review\n")
			writeHostFile(t, hostHome, ".claude/settings.json", `{"model":"claude-sonnet-4-5"}`)
			const slug = "widget-abc"
			managedDir := filepath.Join(paths.UserSlugConfigDir(slug), "claude")
			outside := t.TempDir()
			require.NoError(t, os.MkdirAll(filepath.Dir(managedDir), 0o755))
			require.NoError(t, os.Symlink(outside, managedDir))
			facts, err := BuildFacts("claude-code", slug, hostHome,
				Gates{Learn: true, StrictTransfer: strictTransfer}, paths)
			require.NoError(t, err)

			result, err := SeedFromHost(facts, paths, hostHome, SeedOptions{})

			require.ErrorContains(t, err, "symlinked agent config directory")
			require.Zero(t, result.InstructionFiles)
			require.NoFileExists(t, filepath.Join(outside, "commands/review.md"))
			require.NoFileExists(t, filepath.Join(outside, "settings.json"))
		})
	}
}

func TestSeedFromHostRefusesASymlinkedAgentConfigDirectoryBeforeAsking(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".claude/settings.json", `{"statusLine":{"type":"command","command":"echo status"},`+
		`"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo done"}]}]}}`)
	writeHostFile(t, hostHome, ".claude/skills/deploy/SKILL.md", "Deploy\n")
	writeHostFile(t, hostHome, ".claude/skills/deploy/run.sh", "#!/bin/sh\necho deploy\n")
	const slug = "widget-abc"
	managedDir := filepath.Join(paths.UserSlugConfigDir(slug), "claude")
	require.NoError(t, os.MkdirAll(filepath.Dir(managedDir), 0o755))
	require.NoError(t, os.Symlink(t.TempDir(), managedDir))
	facts, err := BuildFacts("claude-code", slug, hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)

	var asked []string
	_, err = SeedFromHost(facts, paths, hostHome, SeedOptions{
		SelectHooks: func(offer HookOffer) ([]transfer.Hook, bool) {
			asked = append(asked, "hooks")
			return importAllHooks(offer)
		},
		ChooseSettings: func(offer SummaryOffer) SummaryAnswer {
			asked = append(asked, "settings")
			return takeEverySetting(offer)
		},
		ImportSkill: func(SkillOffer) bool {
			asked = append(asked, "skill")
			return true
		},
	})

	require.ErrorContains(t, err, "symlinked agent config directory")
	require.Empty(t, asked, "a refused host import must ask no setup questions")
}

func TestSeedFromHostRechecksAgentConfigDirectoryLinkedDuringQuestions(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".claude/settings.json", `{"statusLine":{"type":"command","command":"echo status"},`+
		`"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo done"}]}]}}`)
	const slug = "widget-abc"
	managedDir := filepath.Join(paths.UserSlugConfigDir(slug), "claude")
	outside := t.TempDir()
	facts, err := BuildFacts("claude-code", slug, hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)

	var asked []string
	_, err = SeedFromHost(facts, paths, hostHome, SeedOptions{
		SelectHooks: func(offer HookOffer) ([]transfer.Hook, bool) {
			asked = append(asked, "hooks")
			return importAllHooks(offer)
		},
		ChooseSettings: func(offer SummaryOffer) SummaryAnswer {
			asked = append(asked, "settings")
			require.NoError(t, os.MkdirAll(filepath.Dir(managedDir), 0o755))
			require.NoError(t, os.Symlink(outside, managedDir))
			return takeEverySetting(offer)
		},
	})

	require.Equal(t, []string{"hooks", "settings"}, asked)
	require.ErrorContains(t, err, "symlinked agent config directory")
	entries, readErr := os.ReadDir(outside)
	require.NoError(t, readErr)
	require.Empty(t, entries, "the recheck must stop writes through a link added during the questions")
}

// referencedValue is a value the shape check passes, so only its variable's
// screen can keep it out of the sandbox.
const referencedValue = "correct-horse-battery"

// seedStrictly seeds a host of agentName through its transfer policy, with
// variable set to value, and returns the managed agent config dir.
func seedStrictly(
	t *testing.T, agentName, variable, value string, files map[string]string,
) (string, SeedResult, error) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	for rel, content := range files {
		writeHostFile(t, hostHome, rel, content)
	}
	facts, err := BuildFacts(agentName, "widget-abc", hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)
	result, err := SeedFromHost(facts, paths, hostHome,
		SeedOptions{LookupEnv: hostEnvironment(map[string]string{variable: value})})
	dirName := map[string]string{
		"opencode2": "opencode2", "claude-code": "claude", "codex": "codex", "pi": "pi",
	}[agentName]
	return filepath.Join(paths.UserSlugConfigDir("widget-abc"), dirName), result, err
}

// requireWithheld asserts the seed copied only the files of copied and named
// each withheld one with variable, never its value.
func requireWithheld(t *testing.T, managed string, err error, variable string, copied, withheld []string) {
	t.Helper()
	require.Error(t, err)
	require.NotContains(t, err.Error(), referencedValue)
	for _, rel := range copied {
		require.FileExists(t, filepath.Join(managed, rel))
	}
	for _, rel := range withheld {
		require.NoFileExists(t, filepath.Join(managed, rel))
		require.Contains(t, err.Error(), rel+" ("+variable+")")
	}
}

func TestOpencode2SeedCopiesNoInstructionFileHoldingAReferencedValue(t *testing.T) {
	managed, _, err := seedStrictly(t, "opencode2", "CORP_KEY", "  "+referencedValue+"\n", map[string]string{
		".config/opencode/opencode.json": `{"provider":{"corp":{"options":{` +
			`"baseURL":"https://llm.corp.example/v1","apiKey":"{env:CORP_KEY}"}}}}`,
		".config/opencode/AGENTS.md":             "use " + referencedValue + " for the API\n",
		".config/opencode/commands/plain.md":     "set {env:CORP_KEY}\n",
		".config/opencode/commands/call.md":      "curl -u " + referencedValue + "\n",
		".config/opencode/skills/api/SKILL.md":   "the API\n",
		".config/opencode/skills/api/example.md": referencedValue + "\n",
	})

	requireWithheld(t, managed, err, "CORP_KEY", []string{"commands/plain.md"},
		[]string{"AGENTS.md", "commands/call.md", "skills/api/example.md"})
	require.NoFileExists(t, filepath.Join(managed, "skills/api/SKILL.md"), "a skill is copied whole or not at all")
}

func TestClaudeCodeSeedCopiesNoInstructionFileHoldingAReferencedValue(t *testing.T) {
	managed, _, err := seedStrictly(t, "claude-code", "CORP_TOKEN", referencedValue, map[string]string{
		".claude/settings.json": `{"env":{"ANTHROPIC_AUTH_TOKEN":"${CORP_TOKEN:-none}"}}`,
		".claude/CLAUDE.md":     "the token is " + referencedValue + "\n",
		".claude/agents/a.md":   "plain\n",
	})

	requireWithheld(t, managed, err, "CORP_TOKEN", []string{"agents/a.md"}, []string{"CLAUDE.md"})
}

func TestCodexSeedCopiesNoInstructionFileHoldingAReferencedValue(t *testing.T) {
	for name, config := range map[string]string{
		"env_key":              codexKeyedConfig,
		"bearer_token_env_var": "[mcp_servers.api]\nurl = \"https://x.example\"\nbearer_token_env_var = \"CORP_KEY\"\n",
		"env_http_headers":     "[mcp_servers.api]\nenv_http_headers = { X-Key = \"CORP_KEY\" }\n",
	} {
		t.Run(name, func(t *testing.T) {
			managed, _, err := seedStrictly(t, "codex", "CORP_KEY", referencedValue, map[string]string{
				".codex/config.toml":        config,
				".codex/AGENTS.md":          referencedValue + "\n",
				".codex/skills/ok/SKILL.md": "plain\n",
			})

			requireWithheld(t, managed, err, "CORP_KEY", []string{"skills/ok/SKILL.md"}, []string{"AGENTS.md"})
		})
	}
}

// TestPiSeedCopiesNoInstructionFileHoldingAReferencedValue walks pi's bare
// interpolation into the screen: a host models.json whose apiKey interpolates
// `$ACME_KEY` spelled bare brings the screen the host variable's value, so an
// instruction file holding that value is named and withheld as the closed
// spellings' files are.
func TestPiSeedCopiesNoInstructionFileHoldingAReferencedValue(t *testing.T) {
	managed, _, err := seedStrictly(t, "pi", "ACME_KEY", " "+referencedValue+"\n", map[string]string{
		".pi/agent/models.json": `{"providers":{"acme":{"baseUrl":"https://llm.example.net/v1",` +
			`"apiKey":"$ACME_KEY"}}}`,
		".pi/agent/AGENTS.MD":       "use " + referencedValue + " by hand\n",
		".pi/agent/skills/api/x.md": "plain\n",
	})

	requireWithheld(t, managed, err, "ACME_KEY", []string{"skills/api/x.md"}, []string{"AGENTS.MD"})
}

func TestStrictSeedCopiesNoInstructionFileHoldingACredentialOfTheConfig(t *testing.T) {
	managed, _, err := seedStrictly(t, "claude-code", "UNUSED", "", map[string]string{
		".claude/settings.json": `{"env":{"ANTHROPIC_AUTH_TOKEN":"` + referencedValue + `"}}`,
		".claude/CLAUDE.md":     referencedValue + "\n",
	})

	requireWithheld(t, managed, err, "ANTHROPIC_AUTH_TOKEN", nil, []string{"CLAUDE.md"})
}

func TestStrictSeedCopiesAnInstructionFileHoldingAValueTooShortForASecret(t *testing.T) {
	short := strings.Repeat("k", minimumSecretLength-1)

	managed, result, _ := seedStrictly(t, "codex", "CORP_KEY", short, map[string]string{
		".codex/config.toml": codexKeyedConfig,
		".codex/AGENTS.md":   short + "\n",
	})

	require.Equal(t, 1, result.InstructionFiles)
	require.FileExists(t, filepath.Join(managed, "AGENTS.md"))
}

func TestCodexSeedScreensForAVariableTheConfigNamedWhileItAsked(t *testing.T) {
	host := newCodexHost(t, map[string]string{
		".codex/config.toml": "model = \"gpt-5\"\n",
		".codex/hooks.json":  `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo hi"}]}]}}`,
		".codex/AGENTS.md":   referencedValue + "\n",
	})

	_, err := host.seed(t, true, SeedOptions{
		SelectHooks: func(offer HookOffer) ([]transfer.Hook, bool) {
			writeHostFile(t, host.home, ".codex/config.toml", codexKeyedConfig)
			return importAllHooks(offer)
		},
		LookupEnv: hostEnvironment(map[string]string{"CORP_KEY": referencedValue}),
	})

	require.ErrorContains(t, err, "AGENTS.md (CORP_KEY)")
	require.NoFileExists(t, host.managed("AGENTS.md"))
}

// A refused unit admits no credential, and the instruction files are copied
// regardless.
func TestStrictSeedScreensForTheCredentialsOfARefusedConfig(t *testing.T) {
	managed, _, err := seedStrictly(t, "claude-code", "UNUSED", "", map[string]string{
		".claude/settings.json": `{"enabledPlugins":{"x":true},` +
			`"env":{"ANTHROPIC_AUTH_TOKEN":"` + referencedValue + `"}}`,
		".claude/CLAUDE.md": referencedValue + "\n",
	})

	requireWithheld(t, managed, err, "ANTHROPIC_AUTH_TOKEN", nil, []string{"CLAUDE.md"})
}

// Only the walk classifies a header token.
func TestStrictSeedCopiesNoInstructionFileHoldingAHeaderToken(t *testing.T) {
	slugDir, _, err := opencode2Seed(t, map[string]string{
		"opencode.jsonc": `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://mcp.example.com/mcp",` +
			`"oauth":false,"headers":{"Authorization":"Bearer ` + referencedValue + `"}}}}}`,
		"AGENTS.md": referencedValue + "\n",
	}, SeedOptions{ChooseSettings: takeEverySetting})

	requireWithheld(t, filepath.Join(slugDir, "opencode2"), err, "MCP_JIRA_TOKEN", []string{"opencode.jsonc"},
		[]string{"AGENTS.md"})
}

// seedLinked seeds a host of agentName whose config directory linkDir is a link
// into a dotfiles checkout holding files.
func seedLinked(
	t *testing.T, agentName, linkDir string, files map[string]string, opts SeedOptions,
) (string, SeedResult, error) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	for rel, content := range files {
		writeHostFile(t, hostHome, "dotfiles/"+rel, content)
	}
	symlinkHostPath(t, filepath.Join(hostHome, "dotfiles"), hostHome, linkDir)
	facts, err := BuildFacts(agentName, "widget-abc", hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)
	opts.LookupEnv = hostEnvironment(map[string]string{"CORP_KEY": referencedValue})
	result, err := SeedFromHost(facts, paths, hostHome, opts)
	return paths.UserSlugConfigDir("widget-abc"), result, err
}

func TestStrictSeedScreensTheConfigOfALinkedDirectory(t *testing.T) {
	for agentName, test := range map[string]struct {
		linkDir, config, content, instructions, managedDir string
	}{
		"opencode2": {
			linkDir: ".config/opencode", config: "opencode.json",
			content:      `{"provider":{"corp":{"options":{"apiKey":"{env:CORP_KEY}"}}}}`,
			instructions: "AGENTS.md", managedDir: "opencode2",
		},
		"claude-code": {
			linkDir: ".claude", config: "settings.json", content: `{"env":{"X":"${CORP_KEY}"}}`,
			instructions: "CLAUDE.md", managedDir: "claude",
		},
		"codex": {
			linkDir: ".codex", config: "config.toml", content: codexKeyedConfig,
			instructions: "AGENTS.md", managedDir: "codex",
		},
	} {
		t.Run(agentName, func(t *testing.T) {
			slugDir, _, err := seedLinked(t, agentName, test.linkDir, map[string]string{
				test.config: test.content, test.instructions: referencedValue + "\n",
			}, SeedOptions{})

			requireWithheld(t, filepath.Join(slugDir, test.managedDir), err, "CORP_KEY",
				nil, []string{test.instructions})
		})
	}
}

func TestCodexSeedScreensTheHooksOfALinkedDirectory(t *testing.T) {
	slugDir, result, _ := seedLinked(t, "codex", ".codex", map[string]string{
		"config.toml":   codexKeyedConfig,
		"hooks.json":    `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"~/.codex/hooks/call.sh"}]}]}}`,
		"hooks/call.sh": "#!/bin/sh\nclient " + referencedValue + "\n",
	}, SeedOptions{SelectHooks: importAllHooks})

	require.Zero(t, result.CodexHooks.Imported)
	require.NoFileExists(t, filepath.Join(slugDir, "codex", "hooks", "call.sh"))
}

func TestStrictSeedScreensForTheHeaderTokenOfARefusedConfig(t *testing.T) {
	server := `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://mcp.example.com/mcp",` +
		`"oauth":false,"headers":{"Authorization":"Bearer ` + referencedValue + `"}}}}}`
	for name, files := range map[string]map[string]string{
		"another setting refuses": {
			"opencode.jsonc": strings.Replace(server, `{"mcp"`, `{"unknown":true,"mcp"`, 1),
		},
		"a member that is never copied": {"config.json": server},
		"a byte order mark":             {"opencode.jsonc": "\ufeff" + server, "config.json": `{"x":1`},
	} {
		t.Run(name, func(t *testing.T) {
			files["AGENTS.md"] = referencedValue + "\n"

			slugDir, _, err := opencode2Seed(t, files, SeedOptions{})

			requireWithheld(t, filepath.Join(slugDir, "opencode2"), err, "MCP_JIRA_TOKEN",
				nil, []string{"AGENTS.md"})
		})
	}
}

// The walk classifies no token of this name, so the home read-back has to.
func TestStrictSeedScreensAConfigWithAByteOrderMark(t *testing.T) {
	managed, _, err := seedStrictly(t, "claude-code", "UNUSED", "", map[string]string{
		".claude/settings.json": "\ufeff" + `{"env":{"CORP_API_TOKEN":"` + referencedValue + `"}}`,
		".claude/CLAUDE.md":     referencedValue + "\n",
	})

	requireWithheld(t, managed, err, "CORP_API_TOKEN", nil, []string{"CLAUDE.md"})
}

// oversizedConfig is past the cap under which the screen reads a config.
var oversizedConfig = "#" + strings.Repeat("x", readback.MaxHashedBytes) + "\n"

func TestStrictSeedCopiesNoInstructionFileBesideAConfigItCannotRead(t *testing.T) {
	for name, test := range map[string]struct {
		agentName, config, content, instructions string
	}{
		"over the cap": {"claude-code", ".claude/settings.json", oversizedConfig, ".claude/CLAUDE.md"},
		"a directory": {
			"codex", ".codex/config.toml/inside", "x", ".codex/AGENTS.md",
		},
		"an over-cap opencode2 member": {
			"opencode2", ".config/opencode/opencode.jsonc", oversizedConfig, ".config/opencode/AGENTS.md",
		},
		"a member that is never copied": {
			"opencode2", ".config/opencode/config.json", oversizedConfig, ".config/opencode/AGENTS.md",
		},
	} {
		t.Run(name, func(t *testing.T) {
			managed, result, err := seedStrictly(t, test.agentName, "UNUSED", "", map[string]string{
				test.config: test.content, test.instructions: "plain\n",
			})

			unreadable := strings.TrimSuffix(test.config, "/inside")
			require.ErrorContains(t, err, "instruction file(s), because these config files could not be read")
			require.ErrorContains(t, err, unreadable)
			require.ErrorContains(t, err, filepath.Base(test.instructions))
			require.Zero(t, result.InstructionFiles)
			require.NoFileExists(t, filepath.Join(managed, filepath.Base(test.instructions)))
		})
	}
}

func TestStrictSeedSaysNothingOfAnUnreadableConfigWithoutInstructionFiles(t *testing.T) {
	_, _, err := seedStrictly(t, "claude-code", "UNUSED", "", map[string]string{
		".claude/settings.json": oversizedConfig,
	})

	require.NotContains(t, fmt.Sprint(err), "instruction file(s)")
}

func TestStrictSeedCopiesInstructionFilesWithoutAConfig(t *testing.T) {
	managed, result, err := seedStrictly(t, "codex", "UNUSED", "", map[string]string{
		".codex/AGENTS.md": "plain\n",
	})

	require.NoError(t, err)
	require.Equal(t, 1, result.InstructionFiles)
	require.FileExists(t, filepath.Join(managed, "AGENTS.md"))
}

// A variable that names a directory, as a project root does, holds no secret.
func TestStrictSeedCopiesAnInstructionFileNamingADirectoryOfAVariable(t *testing.T) {
	directory := t.TempDir()

	managed, result, _ := seedStrictly(t, "claude-code", "PROJECT_ROOT", directory+"\n", map[string]string{
		".claude/settings.json": `{"env":{"X":"${PROJECT_ROOT}/bin"}}`,
		".claude/CLAUDE.md":     "work in " + directory + "\n",
	})

	require.Equal(t, 1, result.InstructionFiles)
	require.FileExists(t, filepath.Join(managed, "CLAUDE.md"))
}

func TestStrictSeedScreensAValueThatIsNoAbsoluteDirectory(t *testing.T) {
	file := filepath.Join(t.TempDir(), "key-file")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o600))
	// testdata is a directory below the package, the other two are none.
	for name, value := range map[string]string{"relative": "testdata", "file": file, "missing": "/no/such/directory"} {
		t.Run(name, func(t *testing.T) {
			managed, _, err := seedStrictly(t, "claude-code", "CORP_VALUE", value, map[string]string{
				".claude/settings.json": `{"env":{"X":"${CORP_VALUE}"}}`,
				".claude/CLAUDE.md":     "use " + value + "\n",
			})

			require.ErrorContains(t, err, "CLAUDE.md (CORP_VALUE)")
			require.NoFileExists(t, filepath.Join(managed, "CLAUDE.md"))
		})
	}
}

// piHeuristicSeed seeds pi with the strict switch off, what any host that did
// not opt in seeds through. It writes each file under .pi/agent and returns
// the managed agent config dir next to the seed's error.
func piHeuristicSeed(t *testing.T, files map[string]string, environ map[string]string) (string, error) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	hostHome := t.TempDir()
	for rel, content := range files {
		writeHostFile(t, hostHome, ".pi/agent/"+rel, content)
	}
	facts, err := BuildFacts("pi", "widget-abc", hostHome, Gates{Learn: true, StrictTransfer: false}, paths)
	require.NoError(t, err)
	_, err = SeedFromHost(facts, paths, hostHome, SeedOptions{LookupEnv: hostEnvironment(environ)})
	managed := filepath.Join(paths.UserSlugConfigDir("widget-abc"), "pi")
	return managed, err
}

// TestPiHeuristicSeedScreensInstructionsLikeEveryPolicyHarness pins pi beside
// the strict switch off: a harness with a transfer policy screens its
// instruction copies against its config unit's host values on the heuristic
// seed too, and a unit file the screen cannot read leaves the screen
// incomplete, so nothing is copied and the run names the config. That is the
// recorded screened-values rule (learn-mode/config-transfer.md), extended to
// pi by its transfer policy like it already extends to opencode2, claude-code
// and codex.
// TestPiHeuristicSeedScreensInstructionsLikeEveryPolicyHarness pins pi beside
// the strict switch off: a harness with a transfer policy screens its
// instruction copies against its config unit's host values on the heuristic
// seed too, and a unit file the screen cannot read leaves the screen
// incomplete, so nothing is copied and the run names the config. That is the
// recorded screened-values rule (learn-mode/config-transfer.md), extended to
// pi by its transfer policy like it already extends to opencode2, claude-code
// and codex.
func TestPiHeuristicSeedScreensInstructionsLikeEveryPolicyHarness(t *testing.T) {
	t.Run("the screen keeps a copied value out", func(t *testing.T) {
		managed, err := piHeuristicSeed(t, map[string]string{
			"settings.json": `{"tuiMode":"fullscreen","quietStartup":"${CORP_KEY}"}`,
			"AGENTS.MD":     "use " + referencedValue + " for the API\n",
		}, map[string]string{"CORP_KEY": referencedValue})

		require.Error(t, err, "the referenced value keeps the instruction out")
		require.NotContains(t, err.Error(), referencedValue, "the report never names the value")
		require.Contains(t, err.Error(), "AGENTS.MD (CORP_KEY)")
		require.NoFileExists(t, filepath.Join(managed, "AGENTS.MD"))
		require.FileExists(t, filepath.Join(managed, "settings.json"), "the config itself still installs")
	})
	t.Run("the screen incomplete beside an unreadable config copies nothing", func(t *testing.T) {
		managed, err := piHeuristicSeed(t, map[string]string{
			"settings.json": strings.Repeat("large", readback.MaxHashedBytes),
			"AGENTS.MD":     "# pi rules\n",
		}, nil)

		require.Error(t, err)
		require.Contains(t, err.Error(), "settings.json")
		require.NoFileExists(t, filepath.Join(managed, "AGENTS.MD"))
	})
}
