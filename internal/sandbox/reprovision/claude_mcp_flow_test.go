package reprovision

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

type claudeMCPFlow struct {
	profile    agent.Agent
	slug       string
	hostHome   string
	genericDir string
	perSlugDir string
	projectDir string
}

func setupClaudeMCPFlow(t *testing.T) claudeMCPFlow {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	profile, _ := agent.Lookup("claude-code")
	const slug = "widget-bbb"
	flow := claudeMCPFlow{
		profile:    profile,
		slug:       slug,
		hostHome:   t.TempDir(),
		genericDir: configpathstest.CreateDir(filepath.Join(cp.UserConfigDir(), profile.ConfigDirName())),
		perSlugDir: configpathstest.CreateDir(filepath.Join(cp.UserSlugConfigDir(slug), profile.ConfigDirName())),
		projectDir: configpathstest.CreateDir(filepath.Join(cp.ProjectConfigDirAbs(), profile.ConfigDirName())),
	}
	writeClaudeMCP(t, flow.genericDir, `{"mcpServers":{`+
		`"shared":{"command":"generic","args":["--generic"]},`+
		`"generic":{"url":"https://generic.example/mcp"}}}`)
	writeClaudeMCP(t, flow.perSlugDir, `{"mcpServers":{"shared":{"command":"per-slug"}}}`)
	writeClaudeMCP(t, flow.projectDir, `{"mcpServers":{"project":{"type":"http","url":"https://project.example/mcp"}}}`)
	return flow
}

func loadClaudeMCPConfig(t *testing.T, flow claudeMCPFlow, ui *termiotest.Mock) *ConfigFiles {
	t.Helper()
	cf, err := LoadConfigFilesForHost(
		agent.Resolve(flow.profile), flow.slug, flow.hostHome, VMHomeDir, ui, false,
	)
	if err != nil {
		t.Fatalf("LoadConfigFilesForHost: %v", err)
	}
	return cf
}

func provisionClaudeMCP(t *testing.T, cf *ConfigFiles, fs *msbtest.TestFS, ui *termiotest.Mock) {
	t.Helper()
	if _, err := Provision(
		context.Background(),
		&msbtest.MockSandbox{FSValue_: fs, ShellCalls: &[]string{}},
		cf,
		ui,
	); err != nil {
		t.Fatalf("Provision: %v", err)
	}
}

func writeClaudeMCP(t *testing.T, dir, content string) {
	t.Helper()
	testutil.WriteFile(t, dir, "mcp.json", content)
}

func decodeStateMap(t *testing.T, content []byte) map[string]any {
	t.Helper()
	var document map[string]any
	decoder := json.NewDecoder(strings.NewReader(string(content)))
	decoder.UseNumber()
	if err := decoder.Decode(&document); err != nil {
		t.Fatalf("decode state %q: %v", content, err)
	}
	return document
}

func claudeServers(t *testing.T, content []byte) map[string]any {
	t.Helper()
	servers, _ := decodeStateMap(t, content)["mcpServers"].(map[string]any)
	return servers
}

func assertClaudeMCPConfigLoaded(t *testing.T, cf *ConfigFiles) StateDefault {
	t.Helper()
	mirrorPath := "/home/dev/.claude/mcp.json"
	if _, mirrored := cf.Mirror[mirrorPath]; mirrored {
		t.Errorf("mcp.json was mirrored: %v", cf.Mirror)
	}
	if slices.Contains(cf.Keys, mirrorPath) || slices.Contains(cf.Remove, mirrorPath) {
		t.Errorf("Keys = %v, Remove = %v, want mcp.json neither provisioned nor removed", cf.Keys, cf.Remove)
	}
	if len(cf.StateDefaults) != 1 || cf.StateDefaults[0].VMPath != claudeState {
		t.Fatalf("StateDefaults = %+v, want one default for .claude.json", cf.StateDefaults)
	}
	stateDefault := cf.StateDefaults[0]
	if want := mainConfigBasePath(VMHomeDir, claudeState); stateDefault.BasePath != want {
		t.Errorf("BasePath = %q, want %q", stateDefault.BasePath, want)
	}
	wantOwned := decodeTestJSON(t, `{"mcpServers":{
		"shared":{"command":"per-slug"},
		"generic":{"url":"https://generic.example/mcp"},
		"project":{"type":"http","url":"https://project.example/mcp"}
	}}`)["mcpServers"]
	if diff := cmp.Diff(wantOwned, stateDefault.Owned); diff != "" {
		t.Errorf("Owned (-want +got):\n%s", diff)
	}
	return stateDefault
}

func assertFirstClaudeMCPProvision(t *testing.T, fs *msbtest.TestFS, basePath string) ([]byte, []byte) {
	t.Helper()
	stateContent := fs.Writes[claudeState+stateTempSuffix]
	if stateContent == nil {
		t.Fatal("the state file was not written")
	}
	if !strings.Contains(string(stateContent), `"numStartups": 12345678901234567`) {
		t.Errorf("state = %s, want the exact number kept", stateContent)
	}
	document := decodeStateMap(t, stateContent)
	if document["oauthAccount"] == nil {
		t.Errorf("state = %s, want the foreign key kept", stateContent)
	}
	if document["projects"] == nil || document["customApiKeyResponses"] == nil {
		t.Errorf("state = %s, want claude-code's state defaults beside the servers", stateContent)
	}
	wantServers := decodeTestJSON(t, `{
		"vm-added":{"type":"stdio","command":"guest"},
		"shared":{"command":"per-slug"},
		"generic":{"url":"https://generic.example/mcp"},
		"project":{"type":"http","url":"https://project.example/mcp"}
	}`)
	if diff := cmp.Diff(wantServers, claudeServers(t, stateContent)); diff != "" {
		t.Errorf("mcpServers (-want +got):\n%s", diff)
	}
	baseContent := fs.Writes[basePath]
	if baseContent == nil {
		t.Fatal("the base was not recorded on the home volume")
	}
	wantBase := decodeTestJSON(t, `{"mcpServers":{
		"shared":{"command":"per-slug"},
		"generic":{"url":"https://generic.example/mcp"},
		"project":{"type":"http","url":"https://project.example/mcp"}
	}}`)
	if diff := cmp.Diff(wantBase, decodeStateMap(t, baseContent)); diff != "" {
		t.Errorf("base (-want +got):\n%s", diff)
	}
	return stateContent, baseContent
}

func assertSettledClaudeMCPProvision(
	t *testing.T, flow claudeMCPFlow, stateContent, baseContent []byte, basePath string,
) {
	t.Helper()
	settledFS := newProvisionTestFS(map[string][]byte{
		claudeState: stateContent,
		basePath:    baseContent,
	})
	ui := termiotest.NewTestMock(t)
	cf := loadClaudeMCPConfig(t, flow, &ui)
	provisionClaudeMCP(t, cf, settledFS, &ui)
	if settledFS.Writes[claudeState+stateTempSuffix] != nil || settledFS.Writes[basePath] != nil {
		t.Errorf("writes = %v, want a settled state and base untouched", settledFS.Writes)
	}
	if len(settledFS.Mkdirs) != 0 {
		t.Errorf("mkdirs = %v, want none for a settled state", settledFS.Mkdirs)
	}
}

func assertChangedClaudeMCPProvision(t *testing.T, flow claudeMCPFlow, baseContent []byte, basePath string) {
	t.Helper()
	if err := os.Remove(filepath.Join(flow.projectDir, "mcp.json")); err != nil {
		t.Fatal(err)
	}
	writeClaudeMCP(
		t,
		flow.perSlugDir,
		`{"mcpServers":{"shared":{"command":"changed"},"replacement":{"command":"new"}}}`,
	)
	agentState := `{"numStartups":12345678901234567,"oauthAccount":{"email":"a@b"},` +
		`"projects":{"/workspace":{"hasTrustDialogAccepted":true}},` +
		`"customApiKeyResponses":{"approved":["${ANTHROPIC_API_KEY}","SB_ANTHROPIC_API_KEY"]},` +
		`"mcpServers":{"vm-added":{"type":"stdio","command":"guest"},` +
		`"shared":{"command":"per-slug"},"generic":{"url":"https://generic.example/mcp"},` +
		`"project":{"type":"http","url":"https://project.example/mcp"}}}`
	nextFS := newProvisionTestFS(map[string][]byte{
		claudeState: []byte(agentState),
		basePath:    baseContent,
	})
	ui := termiotest.NewTestMock(t)
	cf := loadClaudeMCPConfig(t, flow, &ui)
	provisionClaudeMCP(t, cf, nextFS, &ui)
	nextState := nextFS.Writes[claudeState+stateTempSuffix]
	if nextState == nil {
		t.Fatal("the changed state file was not written")
	}
	nextServers := claudeServers(t, nextState)
	if _, dropped := nextServers["project"]; dropped {
		t.Errorf("servers = %v, want the dropped server removed", nextServers)
	}
	if _, kept := nextServers["vm-added"]; !kept {
		t.Errorf("servers = %v, want the VM-added server kept", nextServers)
	}
	if nextServers["shared"].(map[string]any)["command"] != "changed" ||
		nextServers["replacement"] == nil {
		t.Errorf("servers = %v, want the changed and new servers", nextServers)
	}
	nextBase := nextFS.Writes[basePath]
	if nextBase == nil {
		t.Fatal("the base was not updated")
	}
	wantNextBase := decodeTestJSON(t, `{"mcpServers":{
		"shared":{"command":"changed"},
		"replacement":{"command":"new"},
		"generic":{"url":"https://generic.example/mcp"}
	}}`)
	if diff := cmp.Diff(wantNextBase, decodeStateMap(t, nextBase)); diff != "" {
		t.Errorf("base (-want +got):\n%s", diff)
	}
}

// TestClaudeMCPFlowMergesScopesAndMaintainsTheVMStateFile drives the whole
// launcher path: claude/mcp.json from every config scope merges into
// ~/.claude.json beside claude-code's state defaults, is not mirrored to
// ~/.claude/, and follows added, changed, and dropped servers through the base
// on the home volume while foreign VM keys and servers stay.
func TestClaudeMCPFlowMergesScopesAndMaintainsTheVMStateFile(t *testing.T) {
	flow := setupClaudeMCPFlow(t)
	ui := termiotest.NewTestMock(t)
	cf := loadClaudeMCPConfig(t, flow, &ui)
	assertClaudeMCPConfigLoaded(t, cf)
	basePath := mainConfigBasePath(VMHomeDir, claudeState)
	initialState := `{"numStartups":12345678901234567,"oauthAccount":{"email":"a@b"},` +
		`"mcpServers":{"vm-added":{"type":"stdio","command":"guest"}}}`
	fs := newProvisionTestFS(map[string][]byte{claudeState: []byte(initialState)})
	provisionClaudeMCP(t, cf, fs, &ui)
	stateContent, baseContent := assertFirstClaudeMCPProvision(t, fs, basePath)
	assertSettledClaudeMCPProvision(t, flow, stateContent, baseContent, basePath)
	assertChangedClaudeMCPProvision(t, flow, baseContent, basePath)
}

// TestClaudeMCPFlowKeepsServersWhenALauncherFileIsInvalid pins what the plan
// demands of the state write against a broken launcher file: an unreadable or
// invalid mcp.json must not make the next start remove servers the launcher
// wrote before, so the state file and its base stay untouched and the file is
// named in a warning.
func TestClaudeMCPFlowKeepsServersWhenALauncherFileIsInvalid(t *testing.T) {
	flow := setupClaudeMCPFlow(t)
	ui := termiotest.NewTestMock(t)
	cf := loadClaudeMCPConfig(t, flow, &ui)
	basePath := mainConfigBasePath(VMHomeDir, claudeState)
	fs := newProvisionTestFS(map[string][]byte{
		claudeState: []byte(`{"numStartups":12345678901234567,"oauthAccount":{"email":"a@b"},` +
			`"mcpServers":{"vm-added":{"type":"stdio","command":"guest"}}}`),
	})
	provisionClaudeMCP(t, cf, fs, &ui)
	stateContent, baseContent := assertFirstClaudeMCPProvision(t, fs, basePath)

	testutil.WriteFile(t, flow.perSlugDir, "mcp.json", `{not json`)
	cf = loadClaudeMCPConfig(t, flow, &ui)
	nextFS := newProvisionTestFS(map[string][]byte{
		claudeState: stateContent,
		basePath:    baseContent,
	})
	provisionClaudeMCP(t, cf, nextFS, &ui)
	if nextFS.Writes[claudeState+stateTempSuffix] != nil || nextFS.Writes[basePath] != nil {
		t.Errorf("writes = %v, want files of an unreadable launcher scope left alone", nextFS.Writes)
	}
	if !slices.ContainsFunc(ui.WarnCalls, func(warning string) bool {
		return strings.Contains(warning, filepath.Join(flow.perSlugDir, "mcp.json"))
	}) {
		t.Errorf("warnings = %v, want one naming the invalid mcp.json", ui.WarnCalls)
	}
}

// TestClaudeMCPFlowRemovesServersWhenAllLauncherFilesVanish pins the other side
// of the base: deleting every launcher mcp.json removes exactly the recorded
// servers, keeping the VM-added one, and drops the base with them.
func TestClaudeMCPFlowRemovesServersWhenAllLauncherFilesVanish(t *testing.T) {
	flow := setupClaudeMCPFlow(t)
	ui := termiotest.NewTestMock(t)
	cf := loadClaudeMCPConfig(t, flow, &ui)
	basePath := mainConfigBasePath(VMHomeDir, claudeState)
	fs := newProvisionTestFS(map[string][]byte{
		claudeState: []byte(`{"numStartups":12345678901234567,"oauthAccount":{"email":"a@b"},` +
			`"mcpServers":{"vm-added":{"type":"stdio","command":"guest"}}}`),
	})
	provisionClaudeMCP(t, cf, fs, &ui)
	stateContent, baseContent := assertFirstClaudeMCPProvision(t, fs, basePath)

	for _, dir := range []string{flow.genericDir, flow.perSlugDir, flow.projectDir} {
		if err := os.Remove(filepath.Join(dir, "mcp.json")); err != nil {
			t.Fatal(err)
		}
	}
	cf = loadClaudeMCPConfig(t, flow, &ui)
	nextFS := newProvisionTestFS(map[string][]byte{
		claudeState: stateContent,
		basePath:    baseContent,
	})
	provisionClaudeMCP(t, cf, nextFS, &ui)
	if diff := cmp.Diff(decodeTestJSON(t, `{"vm-added":{"type":"stdio","command":"guest"}}`),
		claudeServers(t, nextFS.Writes[claudeState+stateTempSuffix])); diff != "" {
		t.Errorf("mcpServers (-want +got):\n%s", diff)
	}
	if !slices.Contains(nextFS.Removed, basePath) {
		t.Errorf("removed = %v, want the vanished launcher's base removed", nextFS.Removed)
	}
}

func TestClaudeMCPFlowLeavesAnInvalidStateFileAloneWithAWarning(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	profile, _ := agent.Lookup("claude-code")
	projectDir := configpathstest.CreateDir(filepath.Join(cp.ProjectConfigDirAbs(), profile.ConfigDirName()))
	writeClaudeMCP(t, projectDir, `{"mcpServers":{"s":{"command":"x"}}}`)
	ui := termiotest.NewTestMock(t)
	cf, err := LoadConfigFilesForHost(agent.Resolve(profile), "", t.TempDir(), VMHomeDir, &ui, false)
	if err != nil {
		t.Fatalf("LoadConfigFilesForHost: %v", err)
	}
	fs := newProvisionTestFS(map[string][]byte{claudeState: []byte(`{not json`)})
	provisionClaudeMCP(t, cf, fs, &ui)
	if fs.Writes[claudeState+stateTempSuffix] != nil {
		t.Error("an invalid state file was overwritten")
	}
	if !slices.ContainsFunc(ui.WarnCalls, func(warning string) bool {
		return strings.Contains(warning, claudeState) && strings.Contains(warning, "JSON object")
	}) {
		t.Errorf("warnings = %v, want one explaining the state file is not a JSON object", ui.WarnCalls)
	}
}
