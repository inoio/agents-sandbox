package firstrun

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

func TestSecretScreenNamesEachVariableOnceInOrder(t *testing.T) {
	t.Parallel()
	screen := secretScreen(nil).
		with("ZED", "first-value").
		with("ABLE", " second-value\n").
		with("SHORT", strings.Repeat("s", minimumSecretLength-1)).
		with("ZED", "third-value")

	require.Equal(t, []string{"ABLE", "ZED"},
		screen.variablesIn([]byte("first-value second-value third-value sssssss")))
	require.Empty(t, screen.variablesIn([]byte("sssssss")))
}

// TestSecretScreenIncludesTheClaudeMCPProjectionCredentials pins that the
// literal credentials of claude-code's projected MCP servers join the screen,
// also for a server the import leaves out, while the rest of the state file is
// not read for the screen.
func TestSecretScreenIncludesTheClaudeMCPProjectionCredentials(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := claudeMCPPaths{ConfigPaths: configpaths.Get(), root: "/home/you/work/widget"}
	hostHome := t.TempDir()
	writeClaudeState(t, hostHome, `{"mcpServers":{"docs":{"type":"http","url":"https://docs.example/mcp",`+
		`"headers":{"Authorization":"Bearer opaque-token-value"}},`+
		`"tools":{"command":"npx","env":{"GITHUB_TOKEN":"ghp_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}},`+
		`"primaryApiKey":"sk-untold-value"}`)
	policy, ok := transfer.PolicyFor("claude-code")
	require.True(t, ok)
	run := seedRun{
		agentName: claudeCodeName, paths: paths, hostHome: hostHome, strict: true,
		profile: nil, slug: "widget-abc", scopeDir: "", targetDir: "", conflicted: nil,
		reopenSetup: false, managedCopyOf: nil, plannedSources: nil, skillAnswers: nil,
		setupSnippets: nil, leftOut: nil, hooks: nil, plugins: nil, commands: nil,
		hookScripts: nil, lookupEnv: nil,
	}

	screen, unreadable := run.secretScreenOf(hostHome, policy)

	require.Empty(t, unreadable)
	require.Contains(t, screen.variablesIn([]byte("Bearer opaque-token-value")), unnamedSource)
	require.Contains(t, screen.variablesIn([]byte("ghp_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")), unnamedSource)
	require.Empty(t, screen.variablesIn([]byte("sk-untold-value")),
		"the rest of the state file is not screened")
}

func TestSecretScreenScreensAResolvedProjectionVariableAndIgnoresAnUnsetRun(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := claudeMCPPaths{ConfigPaths: configpaths.Get(), root: "/home/you/work/widget"}
	hostHome := t.TempDir()
	t.Setenv("PROJECT_TOKEN", "project-token-value")
	writeClaudeState(t, hostHome, `{"mcpServers":{"docs":{"type":"http","url":"https://docs.example/mcp",`+
		`"env":{"TOKEN":"${PROJECT_TOKEN}"}}}}`)
	policy, ok := transfer.PolicyFor("claude-code")
	require.True(t, ok)
	run := seedRun{
		agentName: claudeCodeName, paths: paths, hostHome: hostHome, strict: true,
		profile: nil, slug: "widget-abc", scopeDir: "", targetDir: "", conflicted: nil,
		reopenSetup: false, managedCopyOf: nil, plannedSources: nil, skillAnswers: nil,
		setupSnippets: nil, leftOut: nil, hooks: nil, plugins: nil, commands: nil,
		hookScripts: nil, lookupEnv: nil,
	}

	screen, unreadable := run.secretScreenOf(hostHome, policy)

	require.Empty(t, unreadable)
	require.Contains(t, screen.variablesIn([]byte("project-token-value")), "PROJECT_TOKEN")
	require.Equal(t, secretScreen(nil),
		(seedRun{}).screenClaudeMCPProjection(secretScreen(nil), hostHome),
		"a run without paths screens nothing")
}

func claudeProjectionScreenRun(agentName string, strict bool, paths configpaths.ConfigPaths, hostHome string) seedRun {
	return seedRun{
		agentName: agentName, paths: paths, hostHome: hostHome, strict: strict,
		profile: nil, slug: "widget-abc", scopeDir: "", targetDir: "", conflicted: nil,
		reopenSetup: false, managedCopyOf: nil, plannedSources: nil, skillAnswers: nil,
		setupSnippets: nil, leftOut: nil, hooks: nil, plugins: nil, commands: nil,
		hookScripts: nil, lookupEnv: nil,
	}
}

func TestSecretScreenOfScreensTheClaudeMCPProjectionOnlyForStrictClaude(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := claudeMCPPaths{ConfigPaths: configpaths.Get(), root: "/home/you/work/widget"}
	const credential = "ghp_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	hostHome := t.TempDir()
	writeClaudeState(t, hostHome, `{"mcpServers":{"tools":{"command":"npx",`+
		`"env":{"GITHUB_TOKEN":"`+credential+`"}}}}`)
	policy, ok := transfer.PolicyFor("claude-code")
	require.True(t, ok)

	for name, test := range map[string]struct {
		agentName string
		strict    bool
		want      bool
	}{
		"strict claude-code":    {claudeCodeName, true, true},
		"heuristic claude-code": {claudeCodeName, false, false},
		"another agent":         {"opencode2", true, false},
	} {
		t.Run(name, func(t *testing.T) {
			run := claudeProjectionScreenRun(test.agentName, test.strict, paths, hostHome)

			screen, unreadable := run.secretScreenOf(hostHome, policy)

			require.Empty(t, unreadable)
			require.Equal(t, test.want,
				len(screen.variablesIn([]byte(credential))) > 0)
		})
	}
}

func TestSecretScreenClaudeMCPProjectionKeepsItsIncomingScreenAndGuards(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := claudeMCPPaths{ConfigPaths: configpaths.Get(), root: "/home/you/work/widget"}
	incoming := secretScreen{{variable: "KEEP", value: "keep-value"}}

	require.Equal(t, incoming,
		(seedRun{}).screenClaudeMCPProjection(incoming, t.TempDir()))

	const credential = "ghp_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	hostHome := t.TempDir()
	t.Chdir(hostHome)
	writeClaudeState(t, hostHome, `{"mcpServers":{"tools":{"command":"npx",`+
		`"env":{"GITHUB_TOKEN":"`+credential+`"}}}}`)
	run := claudeProjectionScreenRun(claudeCodeName, true, paths, "")
	require.Equal(t, incoming, run.screenClaudeMCPProjection(incoming, ""))
}

func TestSecretScreenClaudeMCPProjectionScreensNamedAndSearchedCredentials(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := claudeMCPPaths{ConfigPaths: configpaths.Get(), root: "/home/you/work/widget"}
	policy, ok := transfer.PolicyFor("claude-code")
	require.True(t, ok)
	for name, test := range map[string]struct {
		state string
		value string
	}{
		"named value under a secret-shaped key": {
			`{"mcpServers":{"tools":{"command":"npx","apiKey":{"value":"plainliteralvalue"}}}}`,
			"plainliteralvalue",
		},
		"searched value under a safe env key": {
			`{"mcpServers":{"tools":{"command":"npx","env":{"FOO":"abcdefgh123"}}}}`,
			"abcdefgh123",
		},
	} {
		t.Run(name, func(t *testing.T) {
			hostHome := t.TempDir()
			writeClaudeState(t, hostHome, test.state)
			run := claudeProjectionScreenRun(claudeCodeName, true, paths, hostHome)

			screen, unreadable := run.secretScreenOf(hostHome, policy)

			require.Empty(t, unreadable)
			require.Contains(t, screen.variablesIn([]byte(test.value)), unnamedSource)
		})
	}
}
