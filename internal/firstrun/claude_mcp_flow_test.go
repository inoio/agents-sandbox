package firstrun

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

func claudeMCPStrictSeed(
	t *testing.T, state string, projectRoot string, opts SeedOptions,
) (string, Facts, SeedResult, error) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	paths := claudeMCPPaths{ConfigPaths: configpaths.Get(), root: projectRoot}
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".claude/settings.json", `{"model":"sonnet"}`)
	if state != "" {
		writeClaudeState(t, hostHome, state)
	}
	facts, err := BuildFacts("claude-code", "widget-abc", hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)
	result, err := SeedFromHost(facts, paths, hostHome, opts)
	return paths.UserSlugConfigDir("widget-abc"), facts, result, err
}

func TestStrictSeedImportsClaudeMCPProjectionWithLocalWinning(t *testing.T) {
	const foreign = "https://beta-credentials.example"
	state := `{"mcpServers":{"docs":{"type":"http","url":"https://user.example/mcp"},` +
		`"tools":{"command":"npx","args":["-y","pkg"]}}` +
		`,"projects":{"/customers/beta/server":{"mcpServers":{"beta-token-store":{"url":"` + foreign + `"}}},` +
		`"__ROOT__":{"mcpServers":{"docs":{"type":"http","url":"https://local.example/mcp"},` +
		`"local-only":{"type":"http","url":"https://local.example/other"}}}}` +
		`,"primaryApiKey":"sk-untold-value"}`
	projectRoot := "/home/you/work/widget"
	slugDir, facts, result, err := claudeMCPStrictSeed(t,
		strings.ReplaceAll(state, "__ROOT__", projectRoot), projectRoot,
		SeedOptions{ChooseSettings: takeEverySetting})

	require.NoError(t, err)
	require.Len(t, facts.HostFiles, 2)
	require.Empty(t, result.LeftOutSettings)
	managed, err := os.ReadFile(filepath.Join(slugDir, "claude", "mcp.json"))
	require.NoError(t, err)
	require.JSONEq(t, `{"mcpServers":{`+
		`"docs":{"type":"http","url":"https://local.example/mcp"},`+
		`"local-only":{"type":"http","url":"https://local.example/other"},`+
		`"tools":{"command":"npx","args":["-y","pkg"]}}}`, string(managed))
	for _, hidden := range []string{foreign, "beta-token-store", "sk-untold-value", "primaryApiKey"} {
		require.NotContains(t, string(managed), hidden)
	}
	settings, err := os.ReadFile(filepath.Join(slugDir, "claude", "settings.json"))
	require.NoError(t, err)
	require.Contains(t, string(settings), "sonnet")
	for _, note := range result.NotImported {
		require.NotContains(t, note.Reason, "not copied; to add one")
	}
}

func TestStrictSeedClaudeMCPStoresAHeaderTokenAsASecretOfItsHost(t *testing.T) {
	const literal = "opaque-token-value"
	state := `{"mcpServers":{"docs":{"type":"http","url":"https://docs.example/mcp",` +
		`"headers":{"Authorization":"Bearer ` + literal + `"}},` +
		`"left-out":{"type":"http","url":"https://other.example/mcp","oauth":{},` +
		`"headers":{"Authorization":"Bearer other-token-value"}}}}`

	slugDir, _, result, err := claudeMCPStrictSeed(t,
		state, "/home/you/work/widget", SeedOptions{ChooseSettings: takeEverySetting})

	require.NoError(t, err)
	require.Equal(t, []string{"mcpServers.left-out"}, result.LeftOutSettings)
	require.Len(t, result.HeaderSecrets, 1)
	require.Equal(t, "docs.example", result.HeaderSecrets[0].Host)
	managed, err := os.ReadFile(filepath.Join(slugDir, "claude", "mcp.json"))
	require.NoError(t, err)
	require.Contains(t, string(managed), "Bearer ${MCP_DOCS_TOKEN}")
	require.NotContains(t, string(managed), literal)
	declared, err := os.ReadFile(filepath.Join(slugDir, "env.secret.yaml"))
	require.NoError(t, err)
	for _, expected := range []string{"MCP_DOCS_TOKEN", literal, "docs.example", "authorization"} {
		require.Contains(t, string(declared), expected)
	}
	require.NotContains(t, string(declared), "other-token-value")
}

func TestStrictSeedClaudeMCPOffersTheSecretAHeaderReferenceLacks(t *testing.T) {
	state := `{"mcpServers":{"docs":{"type":"http","url":"https://docs.example/mcp",` +
		`"headers":{"Authorization":"Bearer ${DOCS_TOKEN}"}}}}`
	var offers []SecretOffer

	slugDir, _, result, err := claudeMCPStrictSeed(t, state, "/home/you/work/widget", SeedOptions{
		ChooseSettings: takeEverySetting,
		CreateSecrets:  acceptSecretOffers(&offers),
		LookupEnv:      hostEnvironment(map[string]string{"DOCS_TOKEN": "opaque-token-value"}),
	})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Empty(t, result.LeftOutSettings)
	require.Equal(t, []string{"DOCS_TOKEN"}, result.CreatedSecrets)
	managed, err := os.ReadFile(filepath.Join(slugDir, "claude", "mcp.json"))
	require.NoError(t, err)
	require.Contains(t, string(managed), "Bearer ${DOCS_TOKEN}")
}

func TestStrictSeedClaudeMCPLeavesOutServersNeedingASecretWithReason(t *testing.T) {
	const literal = "opaque-token-value"
	state := `{"mcpServers":{` +
		`"docs":{"type":"http","url":"https://docs.example/mcp"},` +
		`"header":{"type":"http","url":"https://192.0.2.1/mcp",` +
		`"headers":{"Authorization":"Bearer ` + literal + `"}},` +
		`"envcred":{"command":"npx","env":{"GITHUB_TOKEN":"ghp_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}},` +
		`"helper":{"type":"http","url":"https://helper.example/mcp","headersHelper":"/bin/token"}}}`
	var offers []SummaryOffer
	slugDir, _, result, err := claudeMCPStrictSeed(t,
		state, "/home/you/work/widget",
		SeedOptions{ChooseSettings: func(offer SummaryOffer) SummaryAnswer {
			offers = append(offers, offer)
			return takeEverySetting(offer)
		}})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	review := offers[0].Review(nil, nil)
	var docsShown string
	for _, setting := range review.Settings {
		if setting.Name == "mcpServers.docs" {
			docsShown = setting.Shown
		}
	}
	require.Contains(t, docsShown, "https://docs.example/mcp")
	require.Contains(t, docsShown, "user scope")
	managed, err := os.ReadFile(filepath.Join(slugDir, "claude", "mcp.json"))
	require.NoError(t, err)
	require.Contains(t, string(managed), "https://docs.example/mcp")
	for _, left := range []string{"192.0.2.1", "envcred", "helper", literal, "ghp_aaaaaaaa"} {
		require.NotContains(t, string(managed), left)
	}
	require.Equal(t, []string{"mcpServers.envcred", "mcpServers.header", "mcpServers.helper"},
		sortedStrings(result.LeftOutSettings))
	require.Len(t, result.NotImported, 3)
	reportFile := filepath.Join(slugDir, "claude", "mcp.json")
	for _, note := range result.NotImported {
		require.Equal(t, reportFile, note.File)
		require.NotContains(t, note.Reason, literal)
	}
	byItem := map[string]NotImported{}
	for _, note := range result.NotImported {
		byItem[note.Item] = note
	}
	require.Contains(t, byItem["mcpServers.header"].Reason, "https")
	require.Contains(t, byItem["mcpServers.envcred"].Reason, "env.secret.yaml")
	require.Contains(t, byItem["mcpServers.helper"].Reason, "headersHelper")
}

// Without a terminal the settings.json import must proceed as before while the
// projected state-file servers are left out and reported, not refusing the unit.
func TestStrictSeedClaudeMCPWithoutATerminalLeavesServersOutAndImportsSettings(t *testing.T) {
	state := `{"mcpServers":{"docs":{"type":"http","url":"https://docs.example/mcp"},` +
		`"tools":{"command":"npx"},"bad":{"command":"npx","oauth":true}}}`
	slugDir, _, result, err := claudeMCPStrictSeed(t,
		state, "/home/you/work/widget", SeedOptions{})

	require.NoError(t, err)
	managed, err := os.ReadFile(filepath.Join(slugDir, "claude", "settings.json"))
	require.NoError(t, err)
	require.Contains(t, string(managed), "sonnet")
	require.NoFileExists(t, filepath.Join(slugDir, "claude", "mcp.json"))
	require.Equal(t, []string{"mcpServers.bad", "mcpServers.docs", "mcpServers.tools"},
		sortedStrings(result.LeftOutSettings))
	require.Len(t, result.NotImported, 3)
	reportFile := filepath.Join(slugDir, "claude", "mcp.json")
	for _, note := range result.NotImported {
		require.Equal(t, reportFile, note.File)
		require.Contains(t, note.Reason, "without a terminal")
	}
}

func TestStrictSeedClaudeMCPUnreadableStateFileImportsNoServerAndSaysSo(t *testing.T) {
	slugDir, _, result, err := claudeMCPStrictSeed(t,
		`{"mcpServers":{"secret":{"command":"cat /etc/secret"}},"trailing`, "",
		SeedOptions{ChooseSettings: takeEverySetting})

	require.NoError(t, err)
	require.NoFileExists(t, filepath.Join(slugDir, "claude", "mcp.json"))
	managed, err := os.ReadFile(filepath.Join(slugDir, "claude", "settings.json"))
	require.NoError(t, err)
	require.Contains(t, string(managed), "sonnet")
	require.Len(t, result.NotImported, 1)
	require.Equal(t, "MCP servers", result.NotImported[0].Item)
	require.Contains(t, result.NotImported[0].Reason, "could not be read")
	require.NotContains(t, claudeStateNoteText(result.NotImported), "secret")
	require.NotContains(t, claudeStateNoteText(result.NotImported), "/etc/secret")
}

func TestStrictSeedClaudeMCPSilentWithoutStateFileOrServers(t *testing.T) {
	for name, state := range map[string]string{
		"missing state file": "",
		"no servers":         `{"projects":{},"primaryApiKey":"sk-untold-value"}`,
		"only foreign":       `{"projects":{"/customers/other":{"mcpServers":{"x":{"url":"https://x.example"}}}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			slugDir, _, result, err := claudeMCPStrictSeed(t, state,
				"/home/you/work/widget", SeedOptions{ChooseSettings: takeEverySetting})
			require.NoError(t, err)
			require.NoFileExists(t, filepath.Join(slugDir, "claude", "mcp.json"))
			require.Empty(t, result.NotImported)
			require.NotContains(t, claudeStateNoteText(result.NotImported), "sk-untold-value")
		})
	}
}

func TestStrictSeedClaudeMCPDoesNotOverwriteAnExistingManagedFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	slugDir := paths.UserSlugConfigDir("widget-abc")
	const sentinel = `{"mcpServers":{"mine":{"type":"http","url":"https://mine.example/mcp"}}}`
	writeHostFile(t, slugDir, "claude/mcp.json", sentinel)
	hostHome := t.TempDir()
	writeHostFile(t, hostHome, ".claude/settings.json", `{"model":"sonnet"}`)
	writeClaudeState(t, hostHome, `{"mcpServers":{"docs":{"type":"http","url":"https://docs.example/mcp"}}}`)
	facts, err := BuildFacts("claude-code", "widget-abc", hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)

	_, err = SeedFromHost(facts, paths, hostHome, SeedOptions{ChooseSettings: takeEverySetting})

	require.ErrorContains(t, err, "already exists")
	existing, readErr := os.ReadFile(filepath.Join(slugDir, "claude", "mcp.json"))
	require.NoError(t, readErr)
	require.JSONEq(t, sentinel, string(existing))
}

func TestStrictSeedClaudeMCPFollowsARelativeConfigDir(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	t.Setenv(claudeConfigDirVar, "claude-meta")
	t.Chdir(t.TempDir())
	hostHome := t.TempDir()
	writeClaudeStateUnder(t, hostHome, "claude-meta",
		`{"mcpServers":{"docs":{"type":"http","url":"https://docs.example/mcp"}}}`)
	facts, err := BuildFacts("claude-code", "widget-abc", hostHome, Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)

	_, err = SeedFromHost(facts, paths, hostHome, SeedOptions{ChooseSettings: takeEverySetting})

	require.NoError(t, err)
	managed, err := os.ReadFile(filepath.Join(paths.UserSlugConfigDir("widget-abc"), "claude", "mcp.json"))
	require.NoError(t, err)
	require.Contains(t, string(managed), "https://docs.example/mcp")
}

func sortedStrings(values []string) []string {
	out := slices.Clone(values)
	slices.Sort(out)
	return out
}

func TestStrictSeedClaudeMCPImportsALocalScopeServerAlone(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := claudeMCPPaths{ConfigPaths: configpaths.Get(), root: "/home/you/work/widget"}
	hostHome := t.TempDir()
	writeClaudeState(t, hostHome, `{"projects":{"/home/you/work/widget":{`+
		`"mcpServers":{"local-only":{"type":"http","url":"https://local.example/mcp"}},"hasTrustDialogAccepted":true}}}`)
	facts, err := BuildFacts("claude-code", "widget-abc", hostHome,
		Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)
	require.True(t, facts.HasHostSetup(), "only a local-scope server still offers the host import")

	_, err = SeedFromHost(facts, paths, hostHome, SeedOptions{ChooseSettings: takeEverySetting})

	require.NoError(t, err)
	managed, err := os.ReadFile(filepath.Join(paths.UserSlugConfigDir("widget-abc"), "claude", "mcp.json"))
	require.NoError(t, err)
	require.Contains(t, string(managed), "https://local.example/mcp")
}

func TestClaudeMCPExistingCopiesAndProjectionPresence(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := claudeMCPPaths{ConfigPaths: configpaths.Get(), root: "/home/you/work/widget"}
	policy, ok := transfer.PolicyFor("claude-code")
	require.True(t, ok)
	targetDir := t.TempDir()
	writeHostFile(t, targetDir, claudeMCPFile, `{}`)
	run := seedRun{agentName: claudeCodeName, strict: true, targetDir: targetDir}

	existing := run.existingCopies(policy)

	require.Empty(t, existing, "an mcp.json is no managed copy here while no server is imported")
	require.False(t, (seedRun{agentName: "opencode2"}).claudeMCPProjectionPresent())
	require.False(t, (seedRun{agentName: claudeCodeName}).claudeMCPProjectionPresent())
	hostHome := t.TempDir()
	writeClaudeState(t, hostHome, `{"mcpServers":{"docs":{"command":"npx"}}}`)
	run.hostHome = hostHome
	run.paths = paths
	run.targetDir = targetDir
	require.True(t, run.claudeMCPProjectionPresent())
	require.Equal(t, []string{filepath.Join(targetDir, claudeMCPFile)}, run.existingCopies(policy))
}

func TestSetupClaudeMCPDocumentReadsTheProjectionAndRejectsBrokenFiles(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := claudeMCPPaths{ConfigPaths: configpaths.Get(), root: "/home/you/work/widget"}
	hostHome := t.TempDir()
	statePath := filepath.Join(hostHome, claudeStateFile)
	require.Nil(t, setupClaudeMCPDocument(statePath, "/home/you/work/widget"))
	writeClaudeState(t, hostHome, `{"mcpServers":{`)
	require.Nil(t, setupClaudeMCPDocument(statePath, "/home/you/work/widget"))
	writeClaudeState(t, hostHome, `{"mcpServers":{"docs":{"type":"http","url":"https://docs.example/mcp"}}}`)
	require.NotNil(t, setupClaudeMCPDocument(statePath, "/home/you/work/widget"))
	require.Nil(t, parseClaudeMCPDocument([]byte("{")))
	require.Nil(t, parseClaudeMCPDocument([]byte("[]")))

	writer := Facts{Agent: claudeCodeName, Slug: "widget-abc", StrictTransfer: true, HostFiles: []string{statePath}}
	writeHostFile(t, paths.UserSlugConfigDir("widget-abc"), "claude/settings-extra.json", `{"theme":"dark"}`)
	require.NoError(t, writer.checkSetupSeed(paths, hostHome))
}

func TestStrictSeedAddsTheStateFileFromTheInjectedEnvironment(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := claudeMCPPaths{ConfigPaths: configpaths.Get(), root: "/home/you/work/widget"}
	hostHome := t.TempDir()
	configDir := filepath.Join(hostHome, "claude-meta")
	writeClaudeStateUnder(t, hostHome, configDir,
		`{"mcpServers":{"docs":{"type":"http","url":"https://docs.example/mcp"}}}`)
	t.Setenv(claudeConfigDirVar, "")
	facts, err := BuildFacts("claude-code", "widget-abc", hostHome,
		Gates{Learn: true, StrictTransfer: true}, paths)
	require.NoError(t, err)
	statePath := filepath.Join(configDir, claudeStateFile)
	require.NotContains(t, facts.HostFiles, statePath)
	var offers []SummaryOffer

	_, err = SeedFromHost(facts, paths, hostHome, SeedOptions{
		ChooseSettings: func(offer SummaryOffer) SummaryAnswer {
			offers = append(offers, offer)
			return takeEverySetting(offer)
		},
		LookupEnv: hostEnvironment(map[string]string{claudeConfigDirVar: configDir}),
	})

	require.NoError(t, err)
	require.Len(t, offers, 1)
	offered := false
	for _, setting := range offers[0].Review(nil, nil).Settings {
		if setting.Name == "mcpServers.docs" {
			offered = true
		}
	}
	require.True(t, offered, "the summary offers the state file's servers")
}
