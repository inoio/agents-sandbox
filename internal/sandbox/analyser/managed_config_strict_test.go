package analyser

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configmerge"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/modelsdev"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

const (
	strictSlug       = "widget-abc"
	codexSettingsRel = ".codex/config.toml"
)

// groupWorkspacePaths reports a workspace root so group discovery finds an
// ancestor project-group config while every other path stays mocked.
type groupWorkspacePaths struct {
	configpaths.ConfigPaths

	root string
}

func (p groupWorkspacePaths) WorkspaceRoot() string { return p.root }

// strictFacts builds the facts of an opencode2 session whose home holds
// candidate as opencode.jsonc, started from baseline.
func strictFacts(t *testing.T, baseline, candidate string) (ManagedConfigFacts, *termiotest.Mock) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	home := t.TempDir()
	writeManagedConfig(t, home, managedConfigTestPath, candidate)
	ui := &termiotest.Mock{}
	return ManagedConfigFacts{
		Paths: configpaths.Get(), Slug: strictSlug, Home: home, Agent: "opencode2",
		ReadBack: changedConfigBack(managedConfigTestPath), Logger: ui, StrictTransfer: true,
		Baseline: strictBaseline(t, baseline), BaselineMembers: []string{},
	}, ui
}

func strictBaseline(t *testing.T, content string) transfer.EffectFingerprint {
	t.Helper()
	policy, ok := transfer.WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(content), readback.MaxHashedBytes)
	require.NoError(t, err)
	fingerprint, err := transfer.FingerprintEffect(policy, document)
	require.NoError(t, err)
	return fingerprint
}

func perSlugAgentDir(paths configpaths.ConfigPaths) string {
	scope := configpaths.ConfigScope{Kind: configpaths.ScopePerSlugUser, Dir: paths.UserSlugConfigDir(strictSlug)}
	return scope.AgentConfigDir("opencode2")
}

func writePerSlugConfig(t *testing.T, paths configpaths.ConfigPaths, content string) {
	t.Helper()
	dir := perSlugAgentDir(paths)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "opencode.jsonc"), []byte(content), 0o600))
}

func codexStrictFacts(t *testing.T, baseline, candidate string) (ManagedConfigFacts, *termiotest.Mock) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	home := t.TempDir()
	writeManagedConfig(t, home, codexSettingsRel, candidate)
	policy, ok := transfer.WriteBackPolicyFor("codex")
	require.True(t, ok)
	effect, refusal := transfer.UnitEffect(policy, []transfer.UnitFile{{
		Path: codexSettingsRel, Content: []byte(baseline),
	}})
	require.Nil(t, refusal)
	fingerprint, err := transfer.FingerprintEffect(policy, effect)
	require.NoError(t, err)
	ui := &termiotest.Mock{}
	return ManagedConfigFacts{
		Paths: configpaths.Get(), Slug: strictSlug, Home: home, Agent: "codex",
		ReadBack: changedConfigBack(codexSettingsRel), Logger: ui, StrictTransfer: true,
		Baseline: fingerprint, BaselineMembers: []string{codexSettingsRel},
	}, ui
}

func writeCodexManagedSnippet(t *testing.T, paths configpaths.ConfigPaths, content string) string {
	t.Helper()
	dir := configpaths.ConfigScope{Kind: configpaths.ScopePerSlugUser, Dir: paths.UserSlugConfigDir(strictSlug)}.
		AgentConfigDir("codex")
	path := filepath.Join(dir, "config.toml")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func codexManagedContent(t *testing.T, findings []Finding) string {
	t.Helper()
	require.Len(t, findings, 1)
	require.Len(t, findings[0].Writes, 1)
	managed := findings[0].Writes[0].ManagedConfig()
	require.NotNil(t, managed)
	require.Equal(t, "config.toml", managed.Name)
	return string(managed.Content)
}

func TestStrictCodexWriteBackSavesPlainSettingsAndKeepsManagedState(t *testing.T) {
	const baseline = `model = "gpt-5"
model_provider = "openai"
[projects."/workspace"]
trust_level = "trusted"
[notice]
hide_full_access_warning = true
[tui.model_availability_nux]
gpt_5 = 1
[hooks.state."/workspace:session_start:0:0"]
trusted_hash = "sha256:managed"
`
	const candidate = `model = "gpt-5.6"
model_provider = "openai"
[projects."/workspace"]
trust_level = "untrusted"
[notice]
hide_full_access_warning = false
[tui.model_availability_nux]
gpt_5 = 2
[hooks.state."/workspace:session_start:0:0"]
trusted_hash = "sha256:guest"
`
	facts, ui := codexStrictFacts(t, baseline, candidate)
	writeCodexManagedSnippet(t, facts.Paths, baseline)

	findings := managedConfigFindings(t, facts)

	content := codexManagedContent(t, findings)
	saved, err := configdecode.Decode(configdecode.FormatTOML, []byte(content))
	require.NoError(t, err)
	require.Equal(t, "gpt-5.6", saved["model"])
	require.Equal(t, map[string]any{
		"/workspace": map[string]any{"trust_level": "trusted"},
	}, saved["projects"])
	require.Equal(t, map[string]any{"hide_full_access_warning": true}, saved["notice"])
	require.Contains(t, content, "sha256:managed")
	require.NotContains(t, content, "sha256:guest")
	require.NotEqual(t, "untrusted", saved["projects"].(map[string]any)["/workspace"].(map[string]any)["trust_level"])
	require.Equal(t, ScopePerSlugUser, findings[0].Writes[0].Scope)
	require.Empty(t, ui.WarnCalls)
}

func TestStrictCodexWriteBackIgnoresStateOnlyChanges(t *testing.T) {
	const baseline = `model = "gpt-5"
[projects."/workspace"]
trust_level = "trusted"
[hooks.state."/workspace:session_start:0:0"]
trusted_hash = "sha256:old"
`
	const candidate = `model = "gpt-5"
[projects."/workspace"]
trust_level = "untrusted"
[hooks.state."/workspace:session_start:0:0"]
trusted_hash = "sha256:new"
`
	facts, ui := codexStrictFacts(t, baseline, candidate)
	writeCodexManagedSnippet(t, facts.Paths, baseline)

	findings := managedConfigFindings(t, facts)

	require.Empty(t, findings)
	require.Empty(t, ui.WarnCalls)
}

func TestStrictCodexWriteBackAsksForSecuritySettingsAsOnePart(t *testing.T) {
	const baseline = `model = "gpt-5"
sandbox_mode = "danger-full-access"
web_search = "cached"
`
	const candidate = `model = "gpt-5"
sandbox_mode = "workspace-write"
approval_policy = "on-request"
web_search = "live"
`
	facts, ui := codexStrictFacts(t, baseline, candidate)
	writeCodexManagedSnippet(t, facts.Paths, baseline)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1)
	require.True(t, findings[0].AlwaysAsk)
	settings := findings[0].Writes[0].ManagedConfig().SelectionSettings
	require.Len(t, settings, 1)
	require.True(t, settings[0].Asked)
	require.Equal(t, [][]string{
		{"approval_policy"}, {"sandbox_mode"}, {"web_search"},
	}, settings[0].Paths)
	require.Equal(t, "approval_policy, sandbox_mode, web_search", settings[0].Name)
	require.Contains(t, settings[0].ConsentDescription, "sandbox_mode")
	require.Contains(t, settings[0].ConsentDescription, "approval_policy")
	require.Contains(t, settings[0].ConsentDescription, "web_search")
	saved, err := configdecode.Decode(configdecode.FormatTOML, []byte(codexManagedContent(t, findings)))
	require.NoError(t, err)
	require.Equal(t, "workspace-write", saved["sandbox_mode"])
	require.Equal(t, "on-request", saved["approval_policy"])
	require.Equal(t, "live", saved["web_search"])
	require.Empty(t, ui.WarnCalls)
}

func TestStrictCodexWriteBackAsksBeforeApprovalPolicyNever(t *testing.T) {
	for name, baseline := range map[string]string{
		"added":   `model = "gpt-5"`,
		"changed": "model = \"gpt-5\"\napproval_policy = \"on-request\"",
	} {
		t.Run(name, func(t *testing.T) {
			const candidate = "model = \"gpt-5\"\napproval_policy = \"never\"\n"
			facts, ui := codexStrictFacts(t, baseline, candidate)
			writeCodexManagedSnippet(t, facts.Paths, baseline)

			findings := managedConfigFindings(t, facts)

			require.Len(t, findings, 1)
			require.True(t, findings[0].AlwaysAsk)
			settings := findings[0].Writes[len(findings[0].Writes)-1].ManagedConfig().SelectionSettings
			require.Len(t, settings, 1)
			if diff := cmp.Diff("approval_policy", settings[0].Name); diff != "" {
				t.Fatalf("selection line name (-want +got):\n%s", diff)
			}
			require.True(t, settings[0].Asked)
			if diff := cmp.Diff(
				"the security setting approval_policy (codex then runs commands without asking)",
				settings[0].ConsentDescription,
			); diff != "" {
				t.Fatalf("consent description (-want +got):\n%s", diff)
			}
			require.Contains(t, findings[0].Evidence.Summary, settings[0].ConsentDescription)
			saved, err := configdecode.Decode(configdecode.FormatTOML, []byte(codexManagedContent(t, findings)))
			require.NoError(t, err)
			require.Equal(t, "never", saved["approval_policy"])
			require.Empty(t, ui.WarnCalls)
		})
	}
}

func TestStrictCodexWriteBackKeepsTheSecurityPartWhole(t *testing.T) {
	const baseline = `model = "gpt-5"
sandbox_mode = "danger-full-access"
web_search = "cached"
`
	for name, test := range map[string]struct {
		candidate string
		filter    func(t *testing.T, facts ManagedConfigFacts)
		cause     string
	}{
		"snippet changed since the baseline": {
			candidate: "model = \"gpt-5.6\"\nsandbox_mode = \"read-only\"\nweb_search = \"live\"\n",
			filter: func(t *testing.T, facts ManagedConfigFacts) {
				writeCodexManagedSnippet(t, facts.Paths,
					strings.Replace(baseline, "danger-full-access", "workspace-write", 1))
			},
			cause: "no longer holds",
		},
		"project config sets one": {
			candidate: "model = \"gpt-5.6\"\nsandbox_mode = \"read-only\"\nweb_search = \"live\"\n",
			filter: func(t *testing.T, facts ManagedConfigFacts) {
				writeCodexManagedSnippet(t, facts.Paths, baseline)
				dir := configpaths.ConfigScope{
					Kind: configpaths.ScopeProject, Dir: facts.Paths.ProjectConfigDir(),
				}.AgentConfigDir("codex")
				require.NoError(t, os.MkdirAll(dir, 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "config.toml"),
					[]byte("sandbox_mode = \"workspace-write\"\n"), 0o600))
			},
			cause: "project's agent config",
		},
		"unreviewed approval policy value": {
			candidate: "model = \"gpt-5.6\"\nsandbox_mode = \"read-only\"\nweb_search = \"live\"\n" +
				"approval_policy = \"sometimes\"\n",
			filter: func(t *testing.T, facts ManagedConfigFacts) {
				writeCodexManagedSnippet(t, facts.Paths, baseline)
			},
			cause: "`approval_policy`",
		},
	} {
		t.Run(name, func(t *testing.T) {
			facts, ui := codexStrictFacts(t, baseline, test.candidate)
			test.filter(t, facts)

			findings := managedConfigFindings(t, facts)

			saved, err := configdecode.Decode(configdecode.FormatTOML, []byte(codexManagedContent(t, findings)))
			require.NoError(t, err)
			require.Equal(t, "gpt-5.6", saved["model"])
			require.NotEqual(t, "read-only", saved["sandbox_mode"])
			require.Equal(t, "cached", saved["web_search"])
			require.NotContains(t, saved, "approval_policy")
			settings := findings[0].Writes[0].ManagedConfig().SelectionSettings
			require.Len(t, settings, 1)
			require.Equal(t, [][]string{{"model"}}, settings[0].Paths)
			require.False(t, findings[0].AlwaysAsk)
			warnings := strings.Join(ui.WarnCalls, "\n")
			require.Contains(t, warnings, test.cause)
			require.Contains(t, warnings, "saved only together")
		})
	}
}

func TestStrictCodexModelWriteBackRequiresTheLaunchProviderToStayAtBaseline(t *testing.T) {
	const baseline = `model = "gpt-5"
model_provider = "corp"
[model_providers.corp]
base_url = "https://llm.corp.example/v1"
`
	const candidate = `model = "gpt-5.6"
model_provider = "corp"
[model_providers.corp]
base_url = "https://llm.corp.example/v1"
`
	const current = `model = "gpt-5"
model_provider = "corp"
[model_providers.corp]
base_url = "https://new.corp.example/v1"
`
	facts, ui := codexStrictFacts(t, baseline, candidate)
	managedPath := writeCodexManagedSnippet(t, facts.Paths, current)

	findings := managedConfigFindings(t, facts)

	require.Empty(t, findings)
	require.NotEmpty(t, ui.WarnCalls)
	require.Contains(t, strings.Join(ui.WarnCalls, "\n"), "model")
	content, err := os.ReadFile(managedPath)
	require.NoError(t, err)
	require.Equal(t, current, string(content))
}

func TestStrictCodexModelWriteBackRequiresProfileRoutingToStayAtBaseline(t *testing.T) {
	policy, ok := transfer.WriteBackPolicyFor("codex")
	require.True(t, ok)
	const baseline = `model = "gpt-5"
profile = "work"
model_provider = "corp"
[model_providers.corp]
base_url = "https://top.corp.example/v1"
[profiles.work]
model_provider = "work-corp"
openai_base_url = "https://openai.good.example/v1"
chatgpt_base_url = "https://chatgpt.good.example/v1"
[profiles.work.model_providers.work-corp]
base_url = "https://profile.good.example/v1"
[profiles.work.model_providers.work-corp.auth]
command = "/bin/profile-token"
[profiles.work.mcp_servers.docs]
headers_helper = "/bin/profile-mcp-token"
[profiles.work.otel]
headers_helper = "/bin/profile-otel-token"
`
	for name, current := range map[string]string{
		"active profile": strings.Replace(baseline, `profile = "work"`, `profile = "other"`, 1),
		"profile provider": strings.Replace(
			baseline, `model_provider = "work-corp"`, `model_provider = "openai"`, 1),
		"profile provider endpoint": strings.Replace(
			baseline, `https://profile.good.example/v1`, `https://profile.changed.example/v1`, 1),
		"profile OpenAI endpoint": strings.Replace(
			baseline, `https://openai.good.example/v1`, `https://openai.changed.example/v1`, 1),
		"profile ChatGPT endpoint": strings.Replace(
			baseline, `https://chatgpt.good.example/v1`, `https://chatgpt.changed.example/v1`, 1),
		"profile provider auth": strings.Replace(
			baseline, `command = "/bin/profile-token"`, `command = "/bin/changed-token"`, 1),
		"profile MCP helper": strings.Replace(
			baseline, `headers_helper = "/bin/profile-mcp-token"`, `headers_helper = "/bin/changed-mcp-token"`, 1),
		"profile telemetry helper": strings.Replace(
			baseline, `headers_helper = "/bin/profile-otel-token"`, `headers_helper = "/bin/changed-otel-token"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			facts, _ := codexStrictFacts(t, baseline, baseline)
			currentDocument, err := configdecode.ParseTransfer(
				configdecode.FormatTOML, []byte(current), readback.MaxHashedBytes,
			)
			require.NoError(t, err)

			require.False(t, facts.holdsDependenciesAtBaseline(
				currentDocument, policy.Dependencies([]string{"model"}),
			))
		})
	}
}

func TestStrictCodexModelWriteBackDoesNotSaveAfterProfileProviderChange(t *testing.T) {
	const baseline = `model = "gpt-5"
profile = "work"
[profiles.work]
model_provider = "corp"
[profiles.work.model_providers.corp]
base_url = "https://llm.corp.example/v1"
`
	const candidate = `model = "gpt-5.6"
profile = "work"
[profiles.work]
model_provider = "corp"
[profiles.work.model_providers.corp]
base_url = "https://llm.corp.example/v1"
`
	const current = `model = "gpt-5"
profile = "work"
[profiles.work]
model_provider = "openai"
[profiles.work.model_providers.corp]
base_url = "https://llm.corp.example/v1"
`
	facts, ui := codexStrictFacts(t, baseline, candidate)
	managedPath := writeCodexManagedSnippet(t, facts.Paths, current)

	findings := managedConfigFindings(t, facts)

	require.Empty(t, findings)
	require.NotEmpty(t, ui.WarnCalls)
	require.Contains(t, strings.Join(ui.WarnCalls, "\n"), "model")
	content, err := os.ReadFile(managedPath)
	require.NoError(t, err)
	require.Equal(t, current, string(content))
}

func TestStrictCodexModelWriteBackSavesWhenProfileRoutingIsUnchanged(t *testing.T) {
	const baseline = `model = "gpt-5"
profile = "work"
[profiles.work]
model_provider = "corp"
[profiles.work.model_providers.corp]
base_url = "https://llm.corp.example/v1"
`
	const candidate = `model = "gpt-5.6"
profile = "work"
[profiles.work]
model_provider = "corp"
[profiles.work.model_providers.corp]
base_url = "https://llm.corp.example/v1"
`
	facts, ui := codexStrictFacts(t, baseline, candidate)
	writeCodexManagedSnippet(t, facts.Paths, baseline)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1)
	saved, err := configdecode.Decode(configdecode.FormatTOML, []byte(codexManagedContent(t, findings)))
	require.NoError(t, err)
	require.Equal(t, "gpt-5.6", saved["model"])
	require.Empty(t, ui.WarnCalls)
}

func TestCodexModelProviderBaselineDecision(t *testing.T) {
	const customProvider = `model = "gpt-5"
model_provider = "corp"
[model_providers.corp]
base_url = "https://llm.corp.example/v1"
`
	const changedProvider = `model = "gpt-5"
model_provider = "openai"
`
	for _, test := range []struct {
		name     string
		agent    string
		baseline string
		current  string
		change   []string
		want     bool
	}{
		{
			name: "another harness does not use the Codex provider guard", agent: "opencode2",
			baseline: customProvider, current: changedProvider, change: []string{"model"}, want: true,
		},
		{
			name: "unrelated Codex setting does not use the provider guard", agent: "codex",
			baseline: customProvider, current: changedProvider, change: []string{"model_reasoning_effort"}, want: true,
		},
		{
			name: "model change requires the launch provider", agent: "codex",
			baseline: customProvider, current: changedProvider, change: []string{"model"}, want: false,
		},
		{
			name: "review model change requires the launch provider", agent: "codex",
			baseline: customProvider, current: changedProvider, change: []string{"review_model"}, want: false,
		},
		{
			name: "default provider has no user entry", agent: "codex",
			baseline: `model = "gpt-5"`, current: `model = "gpt-5"`, change: []string{"model"}, want: true,
		},
		{
			name: "built-in provider has no user entry", agent: "codex",
			baseline: `model_provider = "openai"`, current: `model_provider = "openai"`,
			change: []string{"model"}, want: true,
		},
		{
			name: "configured provider remains at baseline", agent: "codex",
			baseline: customProvider, current: customProvider, change: []string{"model"}, want: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			facts, _ := codexStrictFacts(t, test.baseline, test.baseline)
			facts.Agent = test.agent
			current, err := configdecode.ParseTransfer(
				configdecode.FormatTOML, []byte(test.current), readback.MaxHashedBytes,
			)
			require.NoError(t, err)

			policy, ok := transfer.WriteBackPolicyFor(test.agent)
			require.True(t, ok)
			require.Equal(t, test.want, facts.holdsDependenciesAtBaseline(
				current, policy.Dependencies(test.change),
			))
		})
	}
}

func managedContent(t *testing.T, findings []Finding) string {
	t.Helper()
	require.Len(t, findings, 1)
	// The managed config is written last, after the secrets of its settings.
	managed := findings[0].Writes[len(findings[0].Writes)-1].ManagedConfig()
	require.NotNil(t, managed)
	require.Equal(t, "opencode.jsonc", managed.Name)
	return string(managed.Content)
}

func TestStrictWriteBackPatchesTheChangedSettingsIntoThePerSlugConfig(t *testing.T) {
	facts, ui := strictFacts(t,
		`{"share":"manual","compaction":{"buffer":"1%"}}`,
		`{"share":"manual","compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{"lsp":false,"compaction":{"auto":true,"buffer":"1%"}}`)

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, `{"lsp":false,"compaction":{"auto":true,"buffer":"2%"}}`, managedContent(t, findings))
	require.Equal(t, ScopePerSlugUser, findings[0].Writes[0].Scope)
	require.False(t, findings[0].AlwaysAsk)
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackWritesOnlySelectedParts(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"auto":true,"buffer":"2%"}}`)
	facts.SelectedParts = &transfer.WriteBackSelection{Parts: []transfer.PartSelection{{
		Paths: [][]string{{"compaction", "buffer"}},
	}}}
	writePerSlugConfig(t, facts.Paths, `{"snapshot":false}`)

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, `{"snapshot":false,"compaction":{"buffer":"2%"}}`, managedContent(t, findings))
	require.Contains(t, findings[0].Evidence.Summary, "Changed settings:\n  compaction.buffer: 2%")
	require.NotContains(t, findings[0].Evidence.Summary, "compaction.auto")
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackDoesNotStoreASecretForAnUnselectedPart(t *testing.T) {
	const secret = "sk-ant-unique-unselected-123456"
	facts, _ := strictFacts(t, `{}`, `{"provider":{"anthropic":{"options":{"apiKey":"`+secret+`"}}},`+
		`"compaction":{"auto":true}}`)
	facts.SelectedParts = &transfer.WriteBackSelection{Parts: []transfer.PartSelection{{
		Paths: [][]string{{"compaction", "auto"}},
	}}}

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1)
	require.Len(t, findings[0].Writes, 1)
	require.Nil(t, findings[0].Writes[0].Secret())
	require.JSONEq(t, `{"compaction":{"auto":true}}`, managedContent(t, findings))
	require.NotContains(t, findings[0].Evidence.Summary, secret)
}

func TestStrictWriteBackSummaryDoesNotNameAnUnchangedCredentialHost(t *testing.T) {
	const credential = "zqxwvutsrqp"
	baseline := `{"provider":{"p":{"options":{"apiKey":"` + credential +
		`","baseURL":"https://api.example.com"}}}}`
	candidate := `{"provider":{"p":{"options":{"apiKey":"` + credential +
		`","baseURL":"https://api.example.com"},"models":{"m":{"name":"Model"}}}}}`
	facts, _ := strictFacts(t, baseline, candidate)
	writePerSlugConfig(t, facts.Paths, baseline)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1)
	require.Len(t, findings[0].Writes, 1, "the unchanged credential is not written")
	require.Contains(t, findings[0].Evidence.Summary, "Changed settings:\n  provider.p")
	require.NotContains(t, findings[0].Evidence.Summary, "stored as a secret for api.example.com")
}

func TestStrictWriteBackRevalidatesTheSelectedSubset(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"provider":{"custom":{"models":{"mymodel":{}}}},`+
		`"model":"custom/mymodel","compaction":{"auto":true}}`)
	facts.SelectedParts = &transfer.WriteBackSelection{Parts: []transfer.PartSelection{
		{Paths: [][]string{{"model"}}},
		{Paths: [][]string{{"compaction", "auto"}}},
	}}

	findings := managedConfigFindings(t, facts)

	require.Empty(t, findings, "the selected model cannot be written without its new provider")
	require.NotEmpty(t, ui.WarnCalls)
	_, err := os.Stat(filepath.Join(perSlugAgentDir(facts.Paths), "opencode.jsonc"))
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestStrictWriteBackWithNoSelectedPartsWritesNothing(t *testing.T) {
	const secret = "sk-ant-unique-never-write-123456"
	facts, _ := strictFacts(t, `{}`, `{"provider":{"anthropic":{"options":{"apiKey":"`+secret+`"}}},`+
		`"compaction":{"auto":true}}`)
	facts.SelectedParts = &transfer.WriteBackSelection{}

	findings := managedConfigFindings(t, facts)

	require.Empty(t, findings)
	_, err := os.Stat(filepath.Join(perSlugAgentDir(facts.Paths), "opencode.jsonc"))
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = os.Stat(filepath.Join(facts.Paths.UserSlugConfigDir(facts.Slug), "env.secret.yaml"))
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestStrictWriteBackSelectionLinesMarkOnlyConsentedPartsAsked(t *testing.T) {
	const secret = "sk-ant-unique-never-display-123456"
	facts, _ := strictFacts(t, `{}`, `{"provider":{"anthropic":{"options":{"apiKey":"`+secret+
		`"}}},"compaction":{"buffer":"2%"}}`)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1)
	require.True(t, findings[0].AlwaysAsk)
	require.NotEmpty(t, findings[0].Evidence.Digest)
	settings := findings[0].Writes[len(findings[0].Writes)-1].ManagedConfig().SelectionSettings
	require.Len(t, settings, 2)
	require.Equal(t, "compaction.buffer", settings[0].Name)
	require.Equal(t, "provider.anthropic", settings[1].Name)
	var asked, preselected *transfer.ImportSetting
	for index := range settings {
		switch settings[index].Name {
		case "provider.anthropic":
			asked = &settings[index]
		case "compaction.buffer":
			preselected = &settings[index]
		}
	}
	require.NotNil(t, asked)
	require.NotNil(t, preselected)
	require.True(t, asked.Asked)
	require.NotEmpty(t, asked.ConsentDescription)
	require.False(t, preselected.Asked)
	require.True(t, asked.Selectable)
	require.NotContains(t, asked.Value, secret)
}

func TestStrictWriteBackSelectionLineShowsOnlyTheLeavesItWrites(t *testing.T) {
	const candidate = `{"provider":{"p":{"name":"P","options":{"baseURL":"https://llm.example.com/v1"}}}}`
	const survivingValue = `{"options": {"baseURL": "https://llm.example.com/v1"}}`
	for name, test := range map[string]struct {
		baseline, candidate string
		setup               func(t *testing.T, facts ManagedConfigFacts)
		wantContent         string
		cause               string
	}{
		"project config sets a leaf": {
			baseline: `{}`, candidate: candidate,
			setup: func(t *testing.T, facts ManagedConfigFacts) {
				dir := configpaths.ConfigScope{
					Kind: configpaths.ScopeProject, Dir: facts.Paths.ProjectConfigDir(),
				}.AgentConfigDir("opencode2")
				require.NoError(t, os.MkdirAll(dir, 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "opencode.jsonc"),
					[]byte(`{"provider":{"p":{"name":"Other"}}}`), 0o600))
			},
			wantContent: `{"provider":{"p":{"options":{"baseURL":"https://llm.example.com/v1"}}}}`,
			cause:       "the project config overrides",
		},
		"managed config changed since the baseline": {
			baseline: `{}`, candidate: candidate,
			setup: func(t *testing.T, facts ManagedConfigFacts) {
				writePerSlugConfig(t, facts.Paths, `{"provider":{"p":{"name":"Old"}}}`)
			},
			wantContent: `{"provider":{"p":{"name":"Old","options":{"baseURL":"https://llm.example.com/v1"}}}}`,
			cause:       "no longer holds",
		},
	} {
		t.Run(name, func(t *testing.T) {
			facts, ui := strictFacts(t, test.baseline, test.candidate)
			test.setup(t, facts)

			findings := managedConfigFindings(t, facts)

			require.Len(t, findings, 1)
			settings := findings[0].Writes[len(findings[0].Writes)-1].ManagedConfig().SelectionSettings
			require.Len(t, settings, 1)
			if diff := cmp.Diff(survivingValue, settings[0].Value); diff != "" {
				t.Errorf("selection line value (-want +got):\n%s", diff)
			}
			if diff := cmp.Diff([][]string{{"provider", "p"}}, settings[0].Paths); diff != "" {
				t.Errorf("selection line paths (-want +got):\n%s", diff)
			}
			require.JSONEq(t, test.wantContent, managedContent(t, findings))
			require.True(t, settings[0].Asked, "the new provider still needs its consent")
			require.Contains(t, settings[0].ConsentDescription, "the provider p")
			require.Contains(t, strings.Join(ui.WarnCalls, "\n"), test.cause)
		})
	}
}

func TestStrictWriteBackSelectionMarksASingleConsentAsked(t *testing.T) {
	facts, _ := strictFacts(t, `{}`, `{"plugins":["@fro.bot/opencode-plugin@0.1.0"]}`)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1)
	settings := findings[0].Writes[len(findings[0].Writes)-1].ManagedConfig().SelectionSettings
	require.Len(t, settings, 1)
	require.True(t, settings[0].Asked)
	require.Contains(t, settings[0].ConsentDescription, "@fro.bot/opencode-plugin@0.1.0")
}

func TestSelectableWriteBackChangesLeaveOutPartsThatCannotBeShownWhole(t *testing.T) {
	settings := []transfer.ImportSetting{
		{Name: "model", Paths: [][]string{{"model"}}, Selectable: true},
		{Name: "provider.p", Paths: [][]string{{"provider", "p"}}, Selectable: false},
		{Name: "unchanged", Paths: [][]string{{"other"}}, Selectable: false},
	} //exhaustruct:ignore // only the paths and selectability decide
	changes := [][]string{{"model"}, {"provider", "p", "options", "apiKey"}}

	got, unselectable := selectableWriteBackChanges(settings, changes)

	require.Equal(t, [][]string{{"model"}}, got)
	require.Len(t, unselectable, 1)
	require.Equal(t, "provider.p", unselectable[0].Name)
}

func TestWarnUnselectableSettingsFallsBackForUnnamedSettings(t *testing.T) {
	ui := &termiotest.Mock{}
	facts := ManagedConfigFacts{Logger: ui}

	facts.warnUnselectableSettings([]transfer.ImportSetting{{Name: ""}}) //exhaustruct:ignore // only the name is read

	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "`setting`")
}

func TestWarnUnselectableSettingsUsesThePluralPronounForTooLargeValues(t *testing.T) {
	ui := &termiotest.Mock{}
	facts := ManagedConfigFacts{Logger: ui}

	facts.warnUnselectableSettings([]transfer.ImportSetting{
		{Name: "first", TooLarge: true},  //exhaustruct:ignore // only the name and size matter
		{Name: "second", TooLarge: true}, //exhaustruct:ignore // only the name and size matter
	})

	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "2 changed setting(s)")
	require.Contains(t, ui.WarnCalls[0], "`first`")
	require.Contains(t, ui.WarnCalls[0], "`second`")
	require.Contains(t, ui.WarnCalls[0], "Add them to the per-slug config by hand.")
}

func TestStrictWriteBackOffersALargeChangedSettingByItsSize(t *testing.T) {
	rules := make([]string, 0, 151)
	for index := range 150 {
		rules = append(rules, fmt.Sprintf(`"Read(/very/long/path/number-%03d/do-not-leak.txt)"`, index))
	}
	baseline := `{"permissions":{"deny":[` + strings.Join(rules, ",") + `]}}`
	candidate := `{"permissions":{"deny":[` + strings.Join(
		append(rules, `"Read(/new/do-not-leak-secret.txt)"`),
		",",
	) + `]}}`
	facts, ui := claudeStrictFacts(t, baseline, candidate)
	writeClaudeSnippet(t, configpaths.ScopePerSlugUser, facts.Paths.UserSlugConfigDir(strictSlug), baseline)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1)
	settings := findings[0].Writes[len(findings[0].Writes)-1].ManagedConfig().SelectionSettings
	require.Len(t, settings, 1)
	require.Equal(t, "permissions.deny", settings[0].Name)
	require.True(t, settings[0].Large)
	require.False(t, settings[0].TooLarge)
	require.True(t, settings[0].Selectable)
	require.False(t, settings[0].Asked, "a large line is not preselected")
	require.Equal(t, "151 entries", settings[0].Shown)
	require.Contains(t, settings[0].Value, "\n  \"Read(/new/do-not-leak-secret.txt)\"\n]")
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackWarnsForAValueOverTheHighBound(t *testing.T) {
	rules := make([]string, 0, 800)
	for index := range 800 {
		rules = append(rules, fmt.Sprintf(
			`"Read(/very/long/path/number-%03d/%sdo-not-leak.txt)"`, index, strings.Repeat("segment/", 10)))
	}
	baseline := `{"permissions":{"deny":[]}}`
	candidate := `{"permissions":{"deny":[` + strings.Join(rules, ",") + `]}}`
	facts, ui := claudeStrictFacts(t, baseline, candidate)
	writeClaudeSnippet(t, configpaths.ScopePerSlugUser, facts.Paths.UserSlugConfigDir(strictSlug), baseline)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "too large")
	require.Contains(t, ui.WarnCalls[0], "per-slug config by hand")
	require.Contains(t, ui.WarnCalls[0], "permissions.deny")
	require.NotContains(t, ui.WarnCalls[0], "Read(")
	require.NotContains(t, ui.WarnCalls[0], "do-not-leak")
}

func TestWarnUnselectableSettingsSeparatesTooLargeValuesFromUnsafeOnes(t *testing.T) {
	ui := &termiotest.Mock{}
	facts := ManagedConfigFacts{Logger: ui}

	facts.warnUnselectableSettings([]transfer.ImportSetting{
		{Name: "big"},                     //exhaustruct:ignore // only the name is read
		{Name: "too-big", TooLarge: true}, //exhaustruct:ignore // only the name and size matter
	})

	require.Len(t, ui.WarnCalls, 2)
	require.Contains(t, ui.WarnCalls[0], "cannot be shown safely")
	require.Contains(t, ui.WarnCalls[0], "`big`")
	require.Contains(t, ui.WarnCalls[1], "value is too large")
	require.Contains(t, ui.WarnCalls[1], "`too-big`")
	require.Contains(t, ui.WarnCalls[1], "Add it to the per-slug config by hand.")
}

func TestManagedConfigProposalDigestCoversSecretNamesHostsAndHeadersButNotValues(t *testing.T) {
	secret := func(name, value string, hosts, headers []string) Write {
		return Write{Action: &SecretWrite{EnvVar: name, Value: value, Hosts: hosts, HeaderFields: headers}}
	}
	base := managedConfigProposalDigest("managed config", []Write{
		secret(
			"TOKEN",
			"first secret value",
			[]string{"api.example.com", "auth.example.com"},
			[]string{"authorization"},
		),
	})

	require.Equal(t, base, managedConfigProposalDigest("managed config", []Write{
		secret(
			"TOKEN",
			"rotated secret value",
			[]string{"auth.example.com", "api.example.com"},
			[]string{"authorization"},
		),
	}), "a secret value is never part of the decline key")
	require.NotEqual(t, base, managedConfigProposalDigest("managed config", []Write{
		secret(
			"OTHER_TOKEN",
			"first secret value",
			[]string{"api.example.com", "auth.example.com"},
			[]string{"authorization"},
		),
	}))
	require.NotEqual(t, base, managedConfigProposalDigest("managed config", []Write{
		secret("TOKEN", "first secret value", []string{"other.example.com"}, []string{"authorization"}),
	}))
	require.NotEqual(t, base, managedConfigProposalDigest("managed config", []Write{
		secret("TOKEN", "first secret value", []string{"api.example.com", "auth.example.com"}, []string{"x-api-key"}),
	}))
	require.Equal(t, base, managedConfigProposalDigest("managed config", []Write{
		{Text: "not a secret"}, //exhaustruct:ignore // a non-secret write carries no binding
		{Action: &SecretWrite{EnvVar: "REMOVED", Remove: true}}, //exhaustruct:ignore // only the removal matters
		secret(
			"TOKEN",
			"first secret value",
			[]string{"api.example.com", "auth.example.com"},
			[]string{"authorization"},
		),
	}), "non-secret and removal writes do not contribute a binding")
	firstBinding := secret(
		"TOKEN",
		"first secret value",
		[]string{"api.example.com", "auth.example.com"},
		[]string{"authorization", "x-api-key"},
	)
	secondBinding := secret(
		"OTHER",
		"another value",
		[]string{"other.example.com"},
		[]string{"authorization"},
	)
	require.Equal(t,
		managedConfigProposalDigest("managed config", []Write{firstBinding, secondBinding}),
		managedConfigProposalDigest("managed config", []Write{
			secret(
				"OTHER",
				"another value",
				[]string{"other.example.com"},
				[]string{"authorization"},
			),
			secret(
				"TOKEN",
				"first secret value",
				[]string{"auth.example.com", "api.example.com"},
				[]string{"x-api-key", "authorization"},
			),
		}),
		"header-field and binding order are canonicalized",
	)
	sameScope := []string{"api.example.com"}
	sameNameDifferentHosts := []Write{
		secret("TOKEN", "first", []string{"a.example.com"}, []string{"authorization"}),
		secret("TOKEN", "second", []string{"b.example.com"}, []string{"authorization"}),
	}
	require.Equal(t,
		managedConfigProposalDigest("managed config", sameNameDifferentHosts),
		managedConfigProposalDigest("managed config", []Write{sameNameDifferentHosts[1], sameNameDifferentHosts[0]}),
		"bindings with the same name are ordered by host",
	)
	sameNameDifferentHeaders := []Write{
		secret("TOKEN", "first", sameScope, []string{"authorization"}),
		secret("TOKEN", "second", sameScope, []string{"x-api-key"}),
	}
	require.Equal(t,
		managedConfigProposalDigest("managed config", sameNameDifferentHeaders),
		managedConfigProposalDigest("managed config", []Write{
			sameNameDifferentHeaders[1], sameNameDifferentHeaders[0],
		}),
		"bindings with the same name and hosts are ordered by header field",
	)
	sameHeaders := []string{"authorization"}
	require.Equal(t,
		managedConfigProposalDigest("managed config", []Write{
			secret("AAA", "first", sameScope, sameHeaders),
			secret("BBB", "second", sameScope, sameHeaders),
		}),
		managedConfigProposalDigest("managed config", []Write{
			secret("BBB", "second", sameScope, sameHeaders),
			secret("AAA", "first", sameScope, sameHeaders),
		}),
		"bindings with the same scope are ordered by name",
	)
}

func TestChangedSettingsSummaryRedactsAndDeduplicatesSecretHosts(t *testing.T) {
	t.Parallel()
	credentialSetting := transfer.ImportSetting{
		Name: "provider.anthropic", Shown: "a table with 1 entry",
		Secrets: []transfer.HeaderSecret{
			{Path: []string{"provider", "anthropic", "options", "apiKey"}, Host: "api.anthropic.com"},
			{Path: []string{"provider", "other", "options", "apiKey"}, Host: "api.anthropic.com"},
			{Path: []string{"provider", "local", "options", "apiKey"}, Host: ""},
		},
	} //exhaustruct:ignore // the summary reads only the setting name, shown line, and secret hosts
	hiddenHostSetting := transfer.ImportSetting{
		Name:    "provider.local",
		Secrets: []transfer.HeaderSecret{{Path: []string{"provider", "local", "options", "apiKey"}, Host: ""}},
	} //exhaustruct:ignore // only the name and redacted secret host are rendered
	valueLessSetting := transfer.ImportSetting{Name: "permission"} //exhaustruct:ignore // only the name is rendered

	require.Equal(t, "the session authored settings.json\nChanged settings:\n"+
		"  permission\n"+
		"  provider.anthropic: stored as a secret for api.anthropic.com, a table with 1 entry\n"+
		"  provider.local: stored as a secret", changedSettingsSummary("the session authored settings.json",
		[]transfer.ImportSetting{credentialSetting, hiddenHostSetting, valueLessSetting}))
	require.Equal(
		t,
		"the session authored settings.json",
		changedSettingsSummary("the session authored settings.json", nil),
	)
}

func TestChangedSettingsSummaryOrdersSettingsByCanonicalPaths(t *testing.T) {
	t.Parallel()
	setting := func(name string, paths ...[]string) transfer.ImportSetting {
		//exhaustruct:ignore // only the name and paths are ordered
		return transfer.ImportSetting{Name: name, Paths: paths}
	}
	for _, test := range []struct {
		name          string
		first, second transfer.ImportSetting
		want          int
	}{
		{"path before name", setting("a", []string{"b"}), setting("z", []string{"a"}), 1},
		{
			"second path decides", setting("a", []string{"d"}, []string{"b"}),
			setting("z", []string{"d"}, []string{"a"}), 1,
		},
		{"shorter path list first", setting("z", []string{"a"}), setting("a", []string{"a"}, []string{"b"}), -1},
		{"longer path list last", setting("a", []string{"a"}, []string{"b"}), setting("z", []string{"a"}), 1},
		{"name breaks path tie", setting("b", []string{"a"}), setting("a", []string{"a"}), 1},
	} {
		require.Equal(t, test.want, compareSettingPaths(test.first, test.second), test.name)
	}
}

func TestStrictWriteBackWritesANewPerSlugConfig(t *testing.T) {
	facts, _ := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)

	require.JSONEq(t, `{"compaction":{"buffer":"2%"}}`, managedContent(t, managedConfigFindings(t, facts)))
}

func TestStrictWriteBackProposesNothingForAnUnchangedUnit(t *testing.T) {
	facts, ui := strictFacts(t, `{"share":"manual"}`, `{"share":"manual"}`)

	require.Empty(t, managedConfigFindings(t, facts), "an equal effect changes nothing")
	facts.ReadBack.Changed = nil
	facts.Baseline = nil
	require.Empty(t, managedConfigFindings(t, facts), "a missing baseline is not reported for an unchanged unit")
	require.Empty(t, ui.WarnCalls)
}

// TestStrictWriteBackProposesAnEditAnEarlierSessionLeft pins that the
// comparison does not depend on this session changing the unit: a setting an
// earlier session left in the home differs from the launcher's baseline.
func TestStrictWriteBackProposesAnEditAnEarlierSessionLeft(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"auto":true}}`)
	facts.ReadBack.Changed = nil

	require.JSONEq(t, `{"compaction":{"auto":true}}`, managedContent(t, managedConfigFindings(t, facts)))
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackRefusesWithoutABaseline(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	facts.Baseline = nil

	require.Empty(t, managedConfigFindings(t, facts))
	require.Equal(t, []string{transfer.RenderBaseline("opencode2", transfer.ReasonBaselineMissing)}, ui.WarnCalls)
}

func TestStrictWriteBackRefusesAChangedFixedSettingByLocation(t *testing.T) {
	facts, ui := strictFacts(t, `{"shell":"bash"}`, `{"shell":"zsh"}`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "(at `shell`)")
	require.NotContains(t, ui.WarnCalls[0], "zsh")
}

func TestStrictWriteBackAsksIndividuallyForANewProviderKey(t *testing.T) {
	const secret = "sk-ant-abc123def456"
	facts, ui := strictFacts(t, `{}`, `{"provider":{"anthropic":{"options":{"apiKey":"`+secret+`"}}}}`)

	findings := managedConfigFindings(t, facts)

	content := managedContent(t, findings)
	require.NotContains(t, content, secret)
	require.Contains(t, content, "${ANTHROPIC_API_KEY}")
	require.True(t, findings[0].AlwaysAsk, "a new provider and key are never saved by Save all")
	require.Equal(t, secret, findings[0].Writes[0].Secret().Value)
	require.Equal(t, []string{"ANTHROPIC_API_KEY"}, findings[0].Writes[1].ManagedConfig().RequiresEnvVars)
	require.Contains(t, findings[0].Evidence.Summary, "an API key for anthropic (secret ANTHROPIC_API_KEY)")
	require.Contains(t, findings[0].Evidence.Summary, "Changed settings:")
	require.Contains(t, findings[0].Evidence.Summary, "provider.anthropic")
	require.Contains(t, findings[0].Evidence.Summary, "stored as a secret for api.anthropic.com")
	require.NotContains(t, findings[0].Evidence.Summary, secret)
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackKeepsConsentForMCPBesideAnEmptyObject(t *testing.T) {
	const mcp = `{"servers":{"context7":{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false}}}`
	const candidate = `{"mcp":` + mcp + `}`
	t.Run("empty object in another unit member", func(t *testing.T) {
		for _, sibling := range []string{`{"mcp":{}}`, `{"mcp":{"servers":{}}}`} {
			t.Run(sibling, func(t *testing.T) {
				facts, ui := strictFacts(t, sibling, candidate)
				writeManagedConfig(t, facts.Home, ".config/opencode/opencode.json", sibling)
				genericSnippet(t, facts, "opencode.jsonc", `{}`)

				findings := managedConfigFindings(t, facts)
				require.JSONEq(t, candidate, managedContent(t, findings))
				require.True(t, findings[0].AlwaysAsk)
				require.Contains(t, findings[0].Evidence.Summary, "https://mcp.context7.com/mcp")
				require.Empty(t, ui.WarnCalls)
			})
		}
	})
	t.Run("empty object in project snippet", func(t *testing.T) {
		facts, ui := strictFacts(t, `{"mcp":{"servers":{}}}`, candidate)
		project := filepath.Join(facts.Paths.ProjectConfigDir(), "opencode2")
		require.NoError(t, os.MkdirAll(project, 0o700))
		require.NoError(
			t,
			os.WriteFile(filepath.Join(project, "opencode.jsonc"), []byte(`{"mcp":{"servers":{}}}`), 0o600),
		)

		findings := managedConfigFindings(t, facts)
		require.JSONEq(t, candidate, managedContent(t, findings))
		require.True(t, findings[0].AlwaysAsk)
		require.Empty(t, ui.WarnCalls)
	})
}

func TestStrictWriteBackDoesNotAskForAnIntegrationOnlyAnotherMemberHolds(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"auto":true}}`)
	writeManagedConfig(
		t,
		facts.Home,
		".config/opencode/opencode.json",
		`{"plugins":["@fro.bot/opencode-plugin@0.1.0"]}`,
	)

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, `{"compaction":{"auto":true}}`, managedContent(t, findings))
	require.False(t, findings[0].AlwaysAsk)
	require.NotContains(t, findings[0].Evidence.Summary, "plugin")
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "only settings in `opencode.jsonc` are saved")
}

func TestStrictWriteBackReportsACompetingIntegrationWithoutItsValue(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"plugins":["@fro.bot/opencode-plugin@0.1.0"],"compaction":{"auto":true}}`)
	const existing = "// locally configured\n" + `{"plugin":["existing@1.2.3"]}`
	writePerSlugConfig(t, facts.Paths, existing)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Equal(t, []string{"Did not update the managed config: current agent config already sets `plugin`. " +
		"Start a new learning session to review the current configuration."}, ui.WarnCalls)
	content, err := os.ReadFile(filepath.Join(perSlugAgentDir(facts.Paths), "opencode.jsonc"))
	require.NoError(t, err)
	require.Equal(t, []byte(existing), content)
}

func TestStrictWriteBackStoresTheSecretsOnlyOfTheWrittenSettings(t *testing.T) {
	const literal = `"provider":{"anthropic":{"options":{"apiKey":"sk-ant-abc123def456"}}}`
	facts, ui := strictFacts(t, `{`+literal+`}`, `{`+literal+`,"compaction":{"buffer":"2%"}}`)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1)
	require.Len(t, findings[0].Writes, 1, "%v", ui.WarnCalls)
}

func TestStrictWriteBackLeavesOutASettingTheProjectSets(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%","auto":true}}`)
	projectDir := configpaths.ConfigScope{Kind: configpaths.ScopeProject, Dir: facts.Paths.ProjectConfigDir()}.
		AgentConfigDir("opencode2")
	require.NoError(t, os.MkdirAll(projectDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(projectDir, "opencode.jsonc"),
		[]byte(`{"compaction":{"buffer":"5%"}}`), 0o600))

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, `{"compaction":{"auto":true}}`, managedContent(t, findings))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "the project config overrides")
}

// TestStrictWriteBackNamesTheChangesAnotherRefusalDrops pins the dropped
// changes of a refused unit: a member the write-back refuses saves none of the
// config unit, so the piece its own refusal message names is one the other
// changed members' is not left unmentioned by. Setting nothing of a member that
// changed beside it adds the note, and a refusal with nothing changed beside it
// names only the refused member.
func TestStrictWriteBackNamesTheChangesAnotherRefusalDrops(t *testing.T) {
	t.Run("a changed member whose changes the refusal drops", func(t *testing.T) {
		facts, ui := strictFacts(t, `{"shell":"bash"}`, `{"shell":"zsh"}`)
		writeManagedConfig(t, facts.Home, ".config/opencode/opencode.json", `{"compaction":{"auto":true}}`)
		facts.ReadBack.Changed = append(facts.ReadBack.Changed, ".config/opencode/opencode.json")

		require.Empty(t, managedConfigFindings(t, facts))
		require.Len(t, ui.WarnCalls, 2)
		require.Contains(t, ui.WarnCalls[0], "Did not update the managed")
		require.Contains(t, ui.WarnCalls[1], "Did not save the session's changes to "+
			"`.config/opencode/opencode.json`: the write-back refused "+
			"`.config/opencode/opencode.jsonc`, which saves none of the config unit")
	})
	t.Run("a refusal beside nothing the session changed", func(t *testing.T) {
		facts, ui := strictFacts(t, `{"shell":"bash"}`, `{"shell":"zsh"}`)

		require.Empty(t, managedConfigFindings(t, facts))
		require.Len(t, ui.WarnCalls, 1, ui.WarnCalls)
		require.NotContains(t, ui.WarnCalls[0], "saves none of the config unit")
	})
}

func TestStrictWriteBackRefusesAPerSlugConfigItCannotUpdate(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{"lsp":`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "is not a JSON object")
}

// errManagedContentRead is the read failure failManagedContentReads injects.
var errManagedContentRead = errors.New("read fault")

// failManagedContentReads makes every read of an opened managed config fail.
func failManagedContentReads(t *testing.T) {
	t.Helper()
	orig := readManagedContent
	readManagedContent = func(io.Reader) ([]byte, error) { return nil, errManagedContentRead }
	t.Cleanup(func() { readManagedContent = orig })
}

// TestStrictWriteBackRefusesWhileTheProjectConfigIsInTheLegacyDir pins that
// the legacy directory is one decision for every scope: a project config there
// keeps the user scopes on it too, so a new per-slug primary file would
// displace it.
func TestStrictWriteBackRefusesWhileTheProjectConfigIsInTheLegacyDir(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%","auto":true}}`)
	fallbackDir := configpaths.ConfigScope{Kind: configpaths.ScopeProject, Dir: facts.Paths.ProjectConfigDir()}.
		AgentConfigDir("opencode")
	require.NoError(t, os.MkdirAll(fallbackDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(fallbackDir, "opencode.jsonc"),
		[]byte(`{"compaction":{"buffer":"5%"}}`), 0o600))

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "legacy `opencode` directory")
}

func TestStrictWriteBackNeedsNoSecretForAnUnchangedLiteral(t *testing.T) {
	const config = `{"provider":{"anthropic":{"options":{"apiKey":"sk-ant-abc123def456"}}}}`
	facts, ui := strictFacts(t, config,
		`{"provider":{"anthropic":{"options":{"apiKey":"sk-ant-abc123def456"}}},"compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{"lsp":false}`)

	content := managedContent(t, managedConfigFindings(t, facts))

	require.JSONEq(t, `{"lsp":false,"compaction":{"buffer":"2%"}}`, content)
	require.Empty(t, ui.WarnCalls)
}

// The seed refuses a literal key for an endpoint on another port, but one the
// user keeps in the managed config must not block saving an unrelated change.
func TestStrictWriteBackSavesAChangeBesideALiteralKeyForAnotherPort(t *testing.T) {
	const provider = `"provider":{"p":{"options":{"baseURL":"https://llm.example.com:8443/v1",` +
		`"apiKey":"sk-literal-abc123def456"}}}`
	facts, ui := strictFacts(t, `{`+provider+`}`, `{`+provider+`,"compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{`+provider+`}`)

	content := managedContent(t, managedConfigFindings(t, facts))

	require.JSONEq(t, `{`+provider+`,"compaction":{"buffer":"2%"}}`, content)
	require.Empty(t, ui.WarnCalls)
}

// otherMemberFacts is strictFacts for a unit that also holds opencode.json,
// as a launcher home: entry or the agent writes it.
func otherMemberFacts(t *testing.T, other, managed string) (ManagedConfigFacts, *termiotest.Mock) {
	t.Helper()
	facts, ui := strictFacts(t, `{"share":"manual","compaction":{"auto":false}}`, managed)
	writeManagedConfig(t, facts.Home, ".config/opencode/opencode.json", other)
	return facts, ui
}

func TestStrictWriteBackSkipsAChangeInAnotherUnitFile(t *testing.T) {
	facts, ui := otherMemberFacts(t, `{"compaction":{"auto":true}}`, `{"share":"manual","compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{"share":"manual"}`)

	content := managedContent(t, managedConfigFindings(t, facts))

	require.JSONEq(t, `{"share":"manual","compaction":{"buffer":"2%"}}`, content)
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "Did not save 1 changed setting(s) in `.config/opencode/opencode.json`")
	require.NotContains(t, ui.WarnCalls[0], "true")
}

func TestStrictWriteBackWritesNothingWhenOnlyAnotherUnitFileChanged(t *testing.T) {
	facts, ui := otherMemberFacts(t, `{"compaction":{"auto":true}}`, `{"share":"manual"}`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
}

func TestStrictWriteBackRefusesWhileTheConfigIsInTheLegacyDir(t *testing.T) {
	facts, ui := strictFacts(t, `{"share":"manual"}`, `{"share":"manual","compaction":{"buffer":"2%"}}`)
	legacy := filepath.Join(facts.Paths.UserConfigDir(), "opencode")
	require.NoError(t, os.MkdirAll(legacy, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(legacy, "opencode.jsonc"), []byte(`{"lsp":false}`), 0o600))

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "legacy `opencode` directory")
	_, err := os.Stat(perSlugAgentDir(facts.Paths))
	require.ErrorIs(t, err, os.ErrNotExist, "no primary directory may displace the legacy one")
}

func TestStrictWriteBackRefusesAPerSlugSnippetThatMergesLater(t *testing.T) {
	facts, ui := strictFacts(t, `{"share":"manual"}`, `{"share":"manual","compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{}`)
	require.NoError(t, os.WriteFile(filepath.Join(perSlugAgentDir(facts.Paths), "opencode.local.jsonc"),
		[]byte(`{"compaction":{"buffer":"1%"}}`), 0o600))

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "`opencode.local.jsonc` merges after `opencode.jsonc`")
}

// TestStrictWriteBackNamesOnlyTheConsentsOfWrittenChanges pins that a
// provider added in a file the write-back leaves out asks for no consent.
func TestStrictWriteBackNamesOnlyTheConsentsOfWrittenChanges(t *testing.T) {
	facts, ui := otherMemberFacts(t,
		`{"provider":{"anthropic":{"options":{"baseURL":"https://api.anthropic.com/v1"}}}}`,
		`{"share":"manual","compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{}`)

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, `{"compaction":{"buffer":"2%"}}`, managedContent(t, findings))
	require.False(t, findings[0].AlwaysAsk)
	require.NotContains(t, findings[0].Evidence.Summary, "adds")
	require.Len(t, ui.WarnCalls, 1)
}

func TestStrictWriteBackRestampsTheEvidenceOfAConsent(t *testing.T) {
	facts, _ := strictFacts(t, `{"share":"manual"}`,
		`{"share":"manual","provider":{"anthropic":{"options":{"apiKey":"sk-ant-abc123def456"}}}}`)
	facts.SecretEnvVars = []string{"ANTHROPIC_API_KEY"}

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1)
	require.Equal(t, findings[0].withEvidenceHash().EvidenceHash, findings[0].EvidenceHash)
}

func TestStrictWriteBackRequiresTheSecretAWrittenReferenceNames(t *testing.T) {
	facts, _ := strictFacts(t, `{"share":"manual"}`,
		`{"share":"manual","provider":{"anthropic":{"options":{"apiKey":"{env:ANTHROPIC_API_KEY}"}}}}`)
	require.NoError(t, envsecret.WriteSecretSpec(facts.Paths.UserConfigDir(), "ANTHROPIC_API_KEY",
		envsecret.SecretSpec{Value: "v", Hosts: []string{"api.anthropic.com"}}))
	writePerSlugConfig(t, facts.Paths, `{}`)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1)
	managed := findings[0].Writes[0].ManagedConfig()
	require.Equal(t, []string{"ANTHROPIC_API_KEY"}, managed.RequiresEnvVars)
	require.Equal(t, []transfer.CredentialReference{{
		Path: []string{"provider", "anthropic", "options", "apiKey"}, Provider: "anthropic",
		EnvVar: "ANTHROPIC_API_KEY", Hosts: []string{"api.anthropic.com"}, Host: "api.anthropic.com",
		Form: transfer.ReferenceEnv, HeaderFields: modelsdev.KeyHeaders(),
	}}, managed.References)
}

// TestStrictWriteBackCarriesOnlyTheReferencesItWrites: a reference under a
// setting the session left unchanged is not written, so the commit does not
// check its binding.
func TestStrictWriteBackCarriesOnlyTheReferencesItWrites(t *testing.T) {
	const anthropic = `"provider":{"anthropic":{"options":{"apiKey":"{env:ANTHROPIC_API_KEY}"}}}`
	facts, ui := strictFacts(t, `{"compaction":{"buffer":"1%"},`+anthropic+`}`,
		`{"compaction":{"buffer":"2%"},`+anthropic+`}`)
	require.NoError(t, envsecret.WriteSecretSpec(facts.Paths.UserConfigDir(), "ANTHROPIC_API_KEY",
		envsecret.SecretSpec{Value: "v", Hosts: []string{"api.anthropic.com"}}))
	writePerSlugConfig(t, facts.Paths, `{"compaction":{"buffer":"1%"}}`)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1, "%v", ui.WarnCalls)
	require.Empty(t, findings[0].Writes[0].ManagedConfig().References)
}

// TestStrictWriteBackKeysTheDeclineMemoryByTheWrittenContent pins that a
// decline holds only for the same write: every strict write-back of the agent
// shares the summary, so two sessions with different changes must not share an
// evidence hash.
func TestStrictWriteBackKeysTheDeclineMemoryByTheWrittenContent(t *testing.T) {
	hashOf := func(candidate string) string {
		facts, _ := strictFacts(t, `{"share":"manual"}`, candidate)
		findings := managedConfigFindings(t, facts)
		require.Len(t, findings, 1)
		require.Equal(t, findings[0].withEvidenceHash().EvidenceHash, findings[0].EvidenceHash)
		return findings[0].EvidenceHash
	}

	first := hashOf(`{"share":"manual","compaction":{"buffer":"2%"}}`)

	require.Equal(t, first, hashOf(`{"share":"manual","compaction":{"buffer":"2%"}}`))
	require.NotEqual(t, first, hashOf(`{"share":"manual","compaction":{"buffer":"3%"}}`))
}

func TestOfferedValueDigestMarksAMissingValueAbsent(t *testing.T) {
	require.Equal(t, "absent", offeredValueDigest(nil))
}

func TestStrictWriteBackKeysAnUnreviewedDeclineByTheOfferedValue(t *testing.T) {
	digestOf := func(candidate string) (string, string, transfer.ImportSetting) {
		facts, _ := strictFacts(t, `{}`, candidate)
		findings := managedConfigFindings(t, facts)
		require.Len(t, findings, 1)
		settings := findings[0].Writes[len(findings[0].Writes)-1].ManagedConfig().SelectionSettings
		require.Len(t, settings, 1)
		return findings[0].Evidence.Digest, findings[0].EvidenceHash, settings[0]
	}

	firstDigest, firstHash, first := digestOf(`{"fooPolicy":{"a":1}}`)
	changedDigest, changedHash, changed := digestOf(`{"fooPolicy":{"a":2}}`)
	sameDigest, sameHash, _ := digestOf(`{"fooPolicy":{"a":1}}`)

	require.Equal(t, first.Name, changed.Name)
	require.Equal(t, first.Shown, changed.Shown)
	require.Equal(t, first.Paths, changed.Paths)
	require.NotEqual(t, firstDigest, changedDigest)
	require.NotEqual(t, firstHash, changedHash)
	require.Equal(t, firstDigest, sameDigest)
	require.Equal(t, firstHash, sameHash)
}

func TestStrictWriteBackDeclineHashIgnoresSettingOrder(t *testing.T) {
	const baseline = `{"snapshot":false,"compaction":{"auto":false}}`
	findingOf := func(candidate string) Finding {
		facts, _ := strictFacts(t, baseline, candidate)
		writePerSlugConfig(t, facts.Paths, baseline)
		findings := managedConfigFindings(t, facts)
		require.Len(t, findings, 1)
		return findings[0]
	}

	first := findingOf(`{"snapshot":true,"compaction":{"auto":true}}`)
	second := findingOf(`{"compaction":{"auto":true},"snapshot":true}`)

	require.Equal(t, managedContent(t, []Finding{first}), managedContent(t, []Finding{second}))
	require.Equal(t, first.Evidence.Digest, second.Evidence.Digest)
	require.Equal(t, first.Evidence.Summary, second.Evidence.Summary)
	require.Equal(t, first.EvidenceHash, second.EvidenceHash)
}

func TestStrictWriteBackWritesNothingForARemovalAlone(t *testing.T) {
	facts, ui := strictFacts(t, `{"share":"manual","compaction":{"auto":true}}`, `{"share":"manual"}`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackSavesNoRemovalAloneBesideAnotherMember(t *testing.T) {
	facts, ui := strictFacts(t, `{"share":"manual","compaction":{"auto":true}}`, `{}`)
	writeManagedConfig(t, facts.Home, ".config/opencode/opencode.json", `{"share":"manual"}`)

	require.Empty(t, managedConfigFindings(t, facts), "the removed setting may have been the other member's")
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackKeepsASnippetSettingTheSessionRemoved(t *testing.T) {
	facts, _ := strictFacts(t, `{"share":"manual","compaction":{"auto":true}}`, `{"share":"manual"}`)
	writePerSlugConfig(t, facts.Paths, `{"compaction":{"auto":true}}`)

	require.Empty(t, managedConfigFindings(t, facts), "a snippet is patched leaf by leaf")
}

// TestStrictWriteBackReplacesTheOtherSpellingOfASetting pins that a session
// switching a setting's spelling leaves one spelling in the per-slug file:
// both would make the next strict transfer refuse it as ambiguous.
func TestStrictWriteBackReplacesTheOtherSpellingOfASetting(t *testing.T) {
	facts, _ := strictFacts(t, `{"compaction":{"reserved":1000}}`, `{"compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{"compaction":{"reserved":1000,"auto":true}}`)

	require.JSONEq(t, `{"compaction":{"auto":true,"buffer":"2%"}}`, managedContent(t, managedConfigFindings(t, facts)))
}

func TestStrictWriteBackLeavesOutASettingBelowAValueTheProjectSets(t *testing.T) {
	const interleaved = `{"provider":{"openrouter":{"models":{"m":{"interleaved":%s}}}}`
	facts, ui := strictFacts(t, `{}`,
		fmt.Sprintf(interleaved, `{"field":"reasoning_content"}`)+`,"model":"openai/gpt-4o"}`)
	projectDir := configpaths.ConfigScope{Kind: configpaths.ScopeProject, Dir: facts.Paths.ProjectConfigDir()}.
		AgentConfigDir("opencode2")
	require.NoError(t, os.MkdirAll(projectDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(projectDir, "opencode.jsonc"),
		[]byte(fmt.Sprintf(interleaved, `true`)+`}`), 0o600))

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, `{"model":"openai/gpt-4o"}`, managedContent(t, findings))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "the project config overrides")
}

func TestStrictWriteBackRefusesAUnitItCannotRead(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"`+strings.Repeat("x", readback.MaxHashedBytes)+`"}}`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.NotContains(t, ui.WarnCalls[0], "xxx")
}

func TestSnippetLayersRefuseAnUnknownAgent(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{}`)
	facts.Agent = "unknown"

	require.Nil(t, facts.snippetLayers("opencode.jsonc"))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "cannot be read")
}

func TestStrictWriteBackRefusesAPerSlugConfigOverTheCap(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{"username":"`+strings.Repeat("x", readback.MaxHashedBytes)+`"}`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "byte cap")
}

func TestStrictWriteBackReplacesAPerSlugValueTheChangeNestsUnder(t *testing.T) {
	facts, _ := strictFacts(t, `{"compaction":true}`, `{"compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{"compaction":true}`)

	require.JSONEq(t, `{"compaction":{"buffer":"2%"}}`, managedContent(t, managedConfigFindings(t, facts)))
}

func TestEncodedConfigReportsAConfigItCannotEncode(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{}`)

	_, ok := encodedConfig(
		facts,
		&configdecode.TransferDocument{Format: configdecode.Format(-1), Root: newTransferObject()},
	)

	require.False(t, ok)
	require.Equal(t, []string{"Did not update the managed config: it could not be encoded."}, ui.WarnCalls)
}

func TestStrictWriteBackKeepsTheSettingsOfAnObjectTheSessionEmptied(t *testing.T) {
	facts, ui := strictFacts(t, `{"compaction":{"auto":true}}`, `{"compaction":{}}`)
	writePerSlugConfig(t, facts.Paths, `{"compaction":{"auto":true}}`)

	require.Empty(t, managedConfigFindings(t, facts), "a snippet is patched leaf by leaf")
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackRefusesASpellingAnotherSnippetStillSets(t *testing.T) {
	for name, tc := range map[string]struct{ start, end, replaced, kept string }{
		"to buffer":   {`{"compaction":{"reserved":1000}}`, `{"compaction":{"buffer":"2%"}}`, "reserved", "buffer"},
		"to reserved": {`{"compaction":{"buffer":"2%"}}`, `{"compaction":{"reserved":1000}}`, "buffer", "reserved"},
	} {
		t.Run(name, func(t *testing.T) {
			facts, ui := strictFacts(t, tc.start, tc.end)
			generic := configpaths.ConfigScope{Kind: configpaths.ScopeGenericUser, Dir: facts.Paths.UserConfigDir()}.
				AgentConfigDir("opencode2")
			require.NoError(t, os.MkdirAll(generic, 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(generic, "opencode.jsonc"), []byte(tc.start), 0o600))

			require.Empty(t, managedConfigFindings(t, facts))
			require.Len(t, ui.WarnCalls, 1)
			require.Contains(t, ui.WarnCalls[0],
				"replaced `compaction."+tc.replaced+"` with `compaction."+tc.kept+"`")
			require.Contains(t, ui.WarnCalls[0], "which another config snippet of the agent still sets")
		})
	}
}

func TestEncodedConfigRefusesAConfigOverTheCap(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{}`)
	big := &configdecode.TransferValue{
		Kind:   configdecode.TransferString,
		Scalar: strings.Repeat("x", readback.MaxHashedBytes),
	}
	root := newTransferObject()
	root.Members = []configdecode.TransferMember{{Key: "username", Value: big}}

	_, ok := encodedConfig(facts, &configdecode.TransferDocument{Format: configdecode.FormatJSON, Root: root})

	require.False(t, ok)
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "byte cap")
}

func TestStrictWriteBackRecordsTheFileItPatched(t *testing.T) {
	facts, _ := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	newFile := managedConfigFindings(t, facts)
	const existing = `{"lsp":false}`
	writePerSlugConfig(t, facts.Paths, existing)
	patched := managedConfigFindings(t, facts)

	require.Len(t, newFile, 1)
	require.Equal(t, ManagedConfigAbsent, newFile[0].Writes[0].ManagedConfig().Replaces)
	require.Len(t, patched, 1)
	require.Equal(t, ManagedConfigDigest([]byte(existing)), patched[0].Writes[0].ManagedConfig().Replaces)
}

func TestStrictWriteBackReplacesAPerSlugValueTheSessionChanged(t *testing.T) {
	facts, _ := strictFacts(t, `{"compaction":{"buffer":"1%"}}`, `{"compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{"compaction":{"buffer":"1%"}}`)

	require.JSONEq(t, `{"compaction":{"buffer":"2%"}}`, managedContent(t, managedConfigFindings(t, facts)))
}

func TestStrictWriteBackBuildsTheObjectsAboveANewEmptyObject(t *testing.T) {
	facts, _ := strictFacts(t, `{"provider":{"openrouter":{"name":"OR"}}}`,
		`{"provider":{"openrouter":{"name":"OR","models":{}}}}`)
	writePerSlugConfig(t, facts.Paths, `{}`)

	require.JSONEq(t, `{"provider":{"openrouter":{"models":{}}}}`, managedContent(t, managedConfigFindings(t, facts)))
}

func TestStrictWriteBackPatchesAnEmptiedObjectTheFileHoldsEmpty(t *testing.T) {
	facts, ui := strictFacts(t, `{"compaction":{"auto":true}}`, `{"compaction":{}}`)
	writePerSlugConfig(t, facts.Paths, `{"compaction":{}}`)

	genericSnippet(t, facts, "opencode.jsonc", `{"compaction":{"auto":true}}`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "another config snippet of the agent overrides")
}

func TestStrictWriteBackPatchesTheChangesAfterAnEmptiedObjectItKeeps(t *testing.T) {
	facts, _ := strictFacts(t, `{"compaction":{"auto":true}}`,
		`{"compaction":{},"model":"anthropic/claude-fable-5"}`)
	writePerSlugConfig(t, facts.Paths, `{"compaction":{"auto":true}}`)

	require.JSONEq(t, `{"compaction":{"auto":true},"model":"anthropic/claude-fable-5"}`,
		managedContent(t, managedConfigFindings(t, facts)))
}

func TestStrictWriteBackPatchesANewEmptyObject(t *testing.T) {
	facts, _ := strictFacts(t, `{}`, `{"compaction":{}}`)
	writePerSlugConfig(t, facts.Paths, `{}`)

	require.JSONEq(t, `{"compaction":{}}`, managedContent(t, managedConfigFindings(t, facts)))
}

func TestStrictWriteBackRefusesAPerSlugConfigItCannotParse(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{lsp: false,}`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "is not a JSON object")
}

// genericSnippet writes a generic-user snippet of the agent named name.
func genericSnippet(t *testing.T, facts ManagedConfigFacts, name, content string) {
	t.Helper()
	dir := configpaths.ConfigScope{Kind: configpaths.ScopeGenericUser, Dir: facts.Paths.UserConfigDir()}.
		AgentConfigDir("opencode2")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
}

func TestStrictWriteBackChecksOnlyTheSpellingTheSessionReplaced(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"model":"anthropic/claude-fable-5"}`)
	genericSnippet(t, facts, "opencode.jsonc", `{"compaction":{"reserved":1000}}`)

	require.Len(t, managedConfigFindings(t, facts), 1, "a pair the effect holds neither spelling of is no switch")
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackLooksForAReplacedSpellingOnlyInSnippets(t *testing.T) {
	facts, ui := strictFacts(t, `{"compaction":{"reserved":1000}}`, `{"compaction":{"buffer":"2%"}}`)
	genericSnippet(t, facts, "aaa.txt", `{"compaction":{"reserved":1000}}`)
	writePerSlugConfig(t, facts.Paths, `{"compaction":{"reserved":1000}}`)

	require.Len(t, managedConfigFindings(t, facts), 1)
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackFindsAReplacedSpellingAfterAnotherFile(t *testing.T) {
	facts, ui := strictFacts(t, `{"compaction":{"reserved":1000}}`, `{"compaction":{"buffer":"2%"}}`)
	genericSnippet(t, facts, "aaa.txt", `{}`)
	genericSnippet(t, facts, "opencode.jsonc", `{"compaction":{"reserved":1000}}`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "still sets")
}

func TestStrictWriteBackIgnoresWhatIsNoLaterSnippet(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{}`)
	require.NoError(t, os.MkdirAll(filepath.Join(perSlugAgentDir(facts.Paths), "opencode.zz.jsonc"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(perSlugAgentDir(facts.Paths), "zz-notes.txt"), nil, 0o600))

	require.Len(t, managedConfigFindings(t, facts), 1)
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackRefusesASnippetDirItCannotResolve(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	slugDir := facts.Paths.UserSlugConfigDir(strictSlug)
	require.NoError(t, os.RemoveAll(slugDir))
	require.NoError(t, os.MkdirAll(filepath.Dir(slugDir), 0o700))
	require.NoError(t, os.WriteFile(slugDir, nil, 0o600))

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "cannot be read")
}

func TestStrictWriteBackRefusesAProjectConfigOverTheCap(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	projectDir := filepath.Join(facts.Paths.ProjectConfigDir(), "opencode2")
	require.NoError(t, os.MkdirAll(projectDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(projectDir, "opencode.jsonc"),
		[]byte(`{"username":"`+strings.Repeat("x", readback.MaxHashedBytes)+`"}`), 0o600))

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "cannot be read")
}

func TestStrictWriteBackWithoutAProjectChangeReportsNothingDropped(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	projectDir := filepath.Join(facts.Paths.ProjectConfigDir(), "opencode2")
	require.NoError(t, os.MkdirAll(projectDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(projectDir, "opencode.jsonc"), []byte(`{"lsp":false}`), 0o600))

	require.Len(t, managedConfigFindings(t, facts), 1)
	require.Empty(t, ui.WarnCalls)
}

func TestWithoutLayerOwnedCountsWhatItDrops(t *testing.T) {
	ui := &termiotest.Mock{}
	//exhaustruct:ignore // only the logger matters here
	facts := ManagedConfigFacts{Logger: ui}
	project, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(`{"lsp":false,"share":"manual"}`),
		readback.MaxHashedBytes)
	require.NoError(t, err)

	kept := withoutLayerOwned(facts, project, [][]string{{"lsp"}, {"model"}, {"share"}})

	require.Equal(t, [][]string{{"model"}}, kept)
	require.Equal(t, []string{"Did not save 2 changed setting(s) the project's agent config sets: the project " +
		"config overrides the managed one."}, ui.WarnCalls)
}

func TestWrittenCredentialsKeepsTheLiteralsUnderAChange(t *testing.T) {
	first := readback.Credential{Path: []string{"provider", "a", "options", "apiKey"}, EnvVar: "A"}
	second := readback.Credential{Path: []string{"provider", "b", "options", "apiKey"}, EnvVar: "B"}
	credentials := []readback.Credential{first, second}

	result := transfer.WriteBackResult{Credentials: credentials}
	require.Equal(t, []readback.Credential{second}, result.WrittenCredentials([][]string{{"provider", "b"}}))
	require.Equal(t, []readback.Credential{first},
		result.WrittenCredentials([][]string{{"provider", "a", "options", "apiKey"}}))
	require.Empty(t, result.WrittenCredentials([][]string{{"provider", "a", "options", "apiKey", "x"}}))
	require.Empty(t, result.WrittenCredentials([][]string{{"model"}}))
}

func TestSecretWritesStoresEachNameOnceWithTheValueReadThere(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{}`)
	policy, ok := transfer.WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	credential := readback.Credential{EnvVar: "B", Value: "sk-b", Hosts: []string{"b.example"}}
	other := readback.Credential{EnvVar: "A", Value: "sk-a", Hosts: []string{"a.example"}}

	writes, ok := facts.secretWrites(policy, []readback.Credential{credential, other, credential})

	require.True(t, ok)
	require.Empty(t, ui.WarnCalls)
	require.Len(t, writes, 2)
	require.Equal(t, []string{"B", "A"}, []string{writes[0].Secret().EnvVar, writes[1].Secret().EnvVar})
	require.Equal(t, []string{"sk-b", "sk-a"}, []string{writes[0].Secret().Value, writes[1].Secret().Value})
	require.Equal(t, []string{"b.example"}, writes[0].Secret().Hosts)
	require.Contains(t, writes[0].Text, "B becomes an env secret for b.example")
}

func TestSecretWritesRefusesANameItCannotStoreWithoutItsValue(t *testing.T) {
	for name, credentials := range map[string][]readback.Credential{
		"another value": {
			{EnvVar: "A", Value: "sk-one", Hosts: []string{"a.example"}},
			{EnvVar: "A", Value: "sk-two", Hosts: []string{"a.example"}},
		},
		"another host": {
			{EnvVar: "A", Value: "sk-one", Hosts: []string{"a.example"}},
			{EnvVar: "A", Value: "sk-one", Hosts: []string{"b.example"}},
		},
		"no host": {{EnvVar: "A", Value: "sk-one"}},
	} {
		t.Run(name, func(t *testing.T) {
			facts, ui := strictFacts(t, `{}`, `{}`)
			policy, ok := transfer.WriteBackPolicyFor("opencode2")
			require.True(t, ok)

			writes, ok := facts.secretWrites(policy, credentials)

			require.False(t, ok)
			require.Empty(t, writes)
			require.Len(t, ui.WarnCalls, 1)
			require.NotContains(t, ui.WarnCalls[0], "sk-")
		})
	}
}

func TestSecretWritesRefusesANameAnotherSourceHoldsDifferently(t *testing.T) {
	credential := readback.Credential{
		Source: ".config/opencode/opencode.jsonc", EnvVar: "A", Value: "sk-one", Hosts: []string{"a.example"},
	}
	for name, other := range map[string]readback.ReadBack{
		"a dotenv entry": {Static: []readback.Credential{{
			Source: ".config/opencode/.env", EnvVar: "A", Value: "sk-two", Hosts: []string{"a.example"},
		}}},
		"two config files": {Static: []readback.Credential{
			{Source: ".config/opencode/opencode.json", EnvVar: "A", Value: "sk-one", Hosts: []string{"a.example"}},
			{Source: ".config/opencode/opencode.jsonc", EnvVar: "A", Value: "sk-two", Hosts: []string{"a.example"}},
		}},
		"a login key": {Exposed: []readback.ExposedKey{{EnvVar: "A", Value: "sk-two", Hosts: []string{"a.example"}}}},
	} {
		t.Run(name, func(t *testing.T) {
			facts, ui := strictFacts(t, `{}`, `{}`)
			facts.ReadBack = other
			policy, ok := transfer.WriteBackPolicyFor("opencode2")
			require.True(t, ok)

			_, ok = facts.secretWrites(policy, []readback.Credential{credential})

			require.False(t, ok)
			require.Len(t, ui.WarnCalls, 1)
		})
	}
}

func TestDescribeConsentsNamesEachConsent(t *testing.T) {
	require.Equal(
		t,
		"the provider custom reaching proxy.example, an API key for anthropic (secret ANTHROPIC_API_KEY) reaching api.anthropic.com, "+
			"the executable plugin @fro.bot/opencode-plugin@0.1.0 (provides session-history tools), "+
			"moving the model from openai to anthropic; prompts and code then go to anthropic",
		describeConsents([]transfer.Consent{
			{Kind: transfer.ConsentProvider, Provider: "custom", Host: "proxy.example"},
			{
				Kind:     transfer.ConsentAPIKey,
				Provider: "anthropic",
				Host:     "api.anthropic.com",
				EnvVar:   "ANTHROPIC_API_KEY",
			},
			{Kind: transfer.ConsentPlugin, Integration: "@fro.bot/opencode-plugin@0.1.0"},
			{Kind: transfer.ConsentModelMove, Provider: "anthropic", Integration: "openai"},
		}),
	)
	require.Equal(
		t,
		"switching the active profile from work to home, "+
			"selecting home as the active profile (none was active before), "+
			"the profiles table: work: model",
		describeConsents([]transfer.Consent{
			{Kind: transfer.ConsentProfileMove, Provider: "home", Integration: "work"},
			{Kind: transfer.ConsentProfileMove, Provider: "home", Integration: ""},
			{Kind: transfer.ConsentProfiles, Profiles: "work: model"},
		}),
	)
}

// TestStrictCodexWriteBackAsksAboutAModelProviderSwitch pins the asked line of
// a codex model_provider switch in the selection, naming old and new target.
func TestStrictCodexWriteBackAsksAboutAModelProviderSwitch(t *testing.T) {
	const baseline = codexProviderSwitchFactsBaseline
	candidate := strings.Replace(codexProviderSwitchFactsBaseline,
		`model_provider = "corp"`, `model_provider = "dove"`, 1)
	facts, ui := codexStrictFacts(t, baseline, candidate)
	writeCodexManagedSnippet(t, facts.Paths, baseline)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1)
	require.True(t, findings[0].AlwaysAsk)
	managed := findings[0].Writes[len(findings[0].Writes)-1].ManagedConfig()
	require.NotNil(t, managed)
	require.Len(t, managed.SelectionSettings, 1)
	setting := managed.SelectionSettings[0]
	require.True(t, setting.Asked)
	require.Contains(t, setting.Name, "model_provider")
	require.Equal(t,
		"moving the model from corp to dove; prompts and code then go to dove", setting.ConsentDescription)
	require.Contains(t, findings[0].Evidence.Summary, setting.ConsentDescription)
	require.Empty(t, ui.WarnCalls)
}

const codexProviderSwitchFactsBaseline = `model = "gpt-5"
model_provider = "corp"
[model_providers.corp]
base_url = "https://llm.corp.example/v1"
[model_providers.dove]
base_url = "https://dove.example/v1"
`

// TestStrictCodexWriteBackAsksAboutAnActiveProfileSwitch pins the asked line of
// a codex profile switch, naming old and new target.
func TestStrictCodexWriteBackAsksAboutAnActiveProfileSwitch(t *testing.T) {
	const baseline = `model = "gpt-5"
profile = "work"
[profiles.work]
model = "gpt-5"
`
	candidate := strings.Replace(baseline, `profile = "work"`, `profile = "home"`, 1)
	facts, ui := codexStrictFacts(t, baseline, candidate)
	writeCodexManagedSnippet(t, facts.Paths, baseline)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1)
	require.True(t, findings[0].AlwaysAsk)
	managed := findings[0].Writes[len(findings[0].Writes)-1].ManagedConfig()
	require.NotNil(t, managed)
	require.Len(t, managed.SelectionSettings, 1)
	setting := managed.SelectionSettings[0]
	require.True(t, setting.Asked)
	require.Equal(t, "profile", setting.Name)
	require.Equal(t, "switching the active profile from work to home", setting.ConsentDescription)
	require.Contains(t, findings[0].Evidence.Summary, setting.ConsentDescription)
	require.Empty(t, ui.WarnCalls)
}

// TestStrictCodexWriteBackAsksAboutAChangedProfilesTable pins the asked line of
// a changed profiles table in the selection.
func TestStrictCodexWriteBackAsksAboutAChangedProfilesTable(t *testing.T) {
	const baseline = `model = "gpt-5"
profile = "work"
[profiles.work]
model = "gpt-5"
`
	candidate := strings.Replace(baseline,
		"[profiles.work]\nmodel = \"gpt-5\"", "[profiles.work]\nmodel = \"gpt-5.6\"", 1)
	facts, ui := codexStrictFacts(t, baseline, candidate)
	writeCodexManagedSnippet(t, facts.Paths, baseline)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1)
	require.True(t, findings[0].AlwaysAsk)
	managed := findings[0].Writes[len(findings[0].Writes)-1].ManagedConfig()
	require.NotNil(t, managed)
	require.Len(t, managed.SelectionSettings, 1)
	setting := managed.SelectionSettings[0]
	require.True(t, setting.Asked)
	require.Contains(t, setting.Name, "profiles")
	require.Equal(t, "the profiles table: work: model", setting.ConsentDescription)
	require.Empty(t, ui.WarnCalls)
}

// TestStrictCodexWriteBackAsksTheProfilesTableNamesTheSecurityValuesAndEffects
// pins the asked line of a profiles table that gained reviewed security
// settings: the ask names the value and the effect the top rows word, under
// the sandbox the profile itself sets.
func TestStrictCodexWriteBackAsksTheProfilesTableNamesTheSecurityValuesAndEffects(t *testing.T) {
	const baseline = `model = "gpt-5"
profile = "work"
[profiles.work]
model = "gpt-5"
`
	candidate := `model = "gpt-5"
profile = "work"
[profiles.work]
model = "gpt-5"
sandbox_mode = "workspace-write"
approval_policy = "never"
`
	facts, ui := codexStrictFacts(t, baseline, candidate)
	writeCodexManagedSnippet(t, facts.Paths, baseline)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1)
	require.True(t, findings[0].AlwaysAsk)
	managed := findings[0].Writes[len(findings[0].Writes)-1].ManagedConfig()
	require.NotNil(t, managed)
	require.Len(t, managed.SelectionSettings, 1)
	setting := managed.SelectionSettings[0]
	require.True(t, setting.Asked)
	require.Contains(t, setting.Name, "profiles")
	require.Equal(t,
		"the profiles table: work: approval_policy never (the agent never asks), "+
			"sandbox_mode workspace-write (codex limits where its commands write)",
		setting.ConsentDescription)
	require.Contains(t, findings[0].Evidence.Summary, setting.ConsentDescription)
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackAsksBeforeMovingAModelToAnExistingProvider(t *testing.T) {
	const baseline = `{"provider":{"openai":{},"anthropic":{}},"model":"openai/gpt-4o"}`
	facts, _ := strictFacts(t, baseline,
		`{"provider":{"openai":{},"anthropic":{}},"model":"anthropic/claude-fable-5"}`)
	writePerSlugConfig(t, facts.Paths, baseline)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1)
	require.True(t, findings[0].AlwaysAsk)
	managed := findings[0].Writes[len(findings[0].Writes)-1].ManagedConfig()
	require.NotNil(t, managed)
	require.Len(t, managed.SelectionSettings, 1)
	setting := managed.SelectionSettings[0]
	require.Equal(t, "model", setting.Name)
	require.True(t, setting.Asked)
	require.Contains(t, setting.ConsentDescription, "moving the model from openai to anthropic")
	require.Contains(t, setting.ConsentDescription, "prompts and code then go to anthropic")
	require.Contains(t, findings[0].Evidence.Summary, setting.ConsentDescription)
}

func TestStrictWriteBackNeedsNoAskForAModelChangeWithinAnExistingProvider(t *testing.T) {
	const baseline = `{"provider":{"openai":{}},"model":"openai/gpt-4o"}`
	facts, _ := strictFacts(t, baseline, `{"provider":{"openai":{}},"model":"openai/gpt-4o-mini"}`)
	writePerSlugConfig(t, facts.Paths, baseline)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1)
	require.False(t, findings[0].AlwaysAsk)
	managed := findings[0].Writes[len(findings[0].Writes)-1].ManagedConfig()
	require.NotNil(t, managed)
	require.Len(t, managed.SelectionSettings, 1)
	require.False(t, managed.SelectionSettings[0].Asked)
	require.JSONEq(t, `{"provider":{"openai":{}},"model":"openai/gpt-4o-mini"}`, string(managed.Content))
}

func TestStrictWriteBackAsksForASingleConsent(t *testing.T) {
	facts, _ := strictFacts(t, `{"model":"openai/gpt-4o"}`, `{"model":"anthropic/claude-fable-5"}`)
	writePerSlugConfig(t, facts.Paths, `{"model":"openai/gpt-4o"}`)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1)
	require.True(t, findings[0].AlwaysAsk)
	require.Equal(t, "the session authored .config/opencode/opencode.jsonc; it includes moving the model from "+
		"openai to anthropic; prompts and code then go to anthropic\n"+
		"Changed settings:\n  model: anthropic/claude-fable-5", findings[0].Evidence.Summary)
}

func TestStrictWriteBackModelConsentDoesNotClaimAnInheritedEndpoint(t *testing.T) {
	const model = "openrouter/anthropic/claude-fable-5"
	facts, _ := strictFacts(t, `{"model":"openai/gpt-4o"}`, `{"model":"`+model+`"}`)
	genericSnippet(t, facts, "opencode.jsonc",
		`{"model":"openai/gpt-4o",`+
			`"provider":{"openrouter":{"options":{"baseURL":"https://proxy.example/api/v1"}}}}`)

	findings := managedConfigFindings(t, facts)
	require.Len(t, findings, 1)
	require.True(t, findings[0].AlwaysAsk)

	layers := facts.snippetLayers("opencode.jsonc")
	provisioned := facts.provisionedWith(layers, managedContent(t, findings))
	endpoint := transfer.LookupTransferPath(provisioned, []string{"provider", "openrouter", "options", "baseURL"})
	require.NotNil(t, endpoint)
	require.Equal(t, "https://proxy.example/api/v1", endpoint.Scalar)
	require.Contains(t, findings[0].Evidence.Summary, "moving the model from openai to openrouter")
	require.Contains(t, findings[0].Evidence.Summary, "prompts and code then go to openrouter")
	require.NotContains(t, findings[0].Evidence.Summary, "openrouter.ai")
	require.NotContains(t, findings[0].Evidence.Summary, "proxy.example")
}

func TestStrictWriteBackProviderEntryConsentNamesItsEndpoint(t *testing.T) {
	facts, _ := strictFacts(t, `{}`, `{"provider":{"custom":{"options":{"baseURL":"https://proxy.example/v1"}}}}`)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1)
	require.True(t, findings[0].AlwaysAsk)
	require.Contains(t, findings[0].Evidence.Summary, "the provider custom reaching proxy.example")
}

func TestStrictWriteBackStoresTheSecretOfALiteralBesideAnotherUnitFile(t *testing.T) {
	facts, _ := otherMemberFacts(t, `{"compaction":{"auto":false}}`,
		`{"share":"manual","provider":{"anthropic":{"options":{"apiKey":"sk-ant-abc123def456"}}}}`)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1)
	require.Equal(t, "ANTHROPIC_API_KEY", findings[0].Writes[0].Secret().EnvVar)
}

func TestStrictWriteBackLeavesAStaleConfigJSONOutOfTheOtherFiles(t *testing.T) {
	facts, ui := strictFacts(t, `{"compaction":{"buffer":"1%","auto":false}}`, `{"compaction":{"buffer":"2%"}}`)
	writeManagedConfig(t, facts.Home, ".config/opencode/config.json", `{"compaction":{"buffer":"1%"}}`)
	writeManagedConfig(t, facts.Home, ".config/opencode/opencode.json", `{"compaction":{"auto":false}}`)
	writePerSlugConfig(t, facts.Paths, `{"compaction":{"buffer":"1%"}}`)

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, `{"compaction":{"buffer":"2%"}}`, managedContent(t, findings))
	require.Empty(t, ui.WarnCalls)
}

func TestEncodedConfigWritesAConfigAtTheCap(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{}`)
	encode := func(length int) (string, bool) {
		root := newTransferObject()
		root.Members = []configdecode.TransferMember{{Key: "username", Value: &configdecode.TransferValue{
			Kind: configdecode.TransferString, Scalar: strings.Repeat("x", length),
		}}}
		return encodedConfig(facts, &configdecode.TransferDocument{Format: configdecode.FormatJSON, Root: root})
	}
	empty, ok := encode(0)
	require.True(t, ok)

	atTheCap, ok := encode(readback.MaxHashedBytes - len(empty))

	require.True(t, ok)
	require.Len(t, atTheCap, readback.MaxHashedBytes)
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackSkipsAChangeInAnotherUnitFileBesideAStaleConfigJSON(t *testing.T) {
	facts, ui := otherMemberFacts(t, `{"compaction":{"auto":true}}`, `{"share":"manual","compaction":{"buffer":"2%"}}`)
	writeManagedConfig(t, facts.Home, ".config/opencode/config.json", `{"theme":"x"}`)
	writePerSlugConfig(t, facts.Paths, `{"share":"manual"}`)

	content := managedContent(t, managedConfigFindings(t, facts))

	require.JSONEq(t, `{"share":"manual","compaction":{"buffer":"2%"}}`, content)
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "Did not save 1 changed setting(s) in `.config/opencode/opencode.json`")
}

func TestStrictWriteBackRefusesAMalformedSnippet(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	genericSnippet(t, facts, "opencode.jsonc", `{`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "cannot be read")
}

func TestStrictWriteBackRefusesAPatchedConfigOverTheCap(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{"username":"`+strings.Repeat("x", readback.MaxHashedBytes-30)+`"}`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "byte cap")
}

func TestStrictWriteBackRecordsAnAbsentPerSlugFileBesideAnotherSnippet(t *testing.T) {
	facts, _ := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	genericSnippet(t, facts, "opencode.jsonc", `{"lsp":false}`)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1)
	require.Equal(t, ManagedConfigAbsent, findings[0].Writes[0].ManagedConfig().Replaces)
}

func TestStrictWriteBackRefusesAMalformedProjectSnippet(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	projectDir := filepath.Join(facts.Paths.ProjectConfigDir(), "opencode2")
	require.NoError(t, os.MkdirAll(projectDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(projectDir, "opencode.jsonc"), []byte(`{`), 0o600))

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "cannot be read")
}

func TestStrictWriteBackKeepsASpellingThePatchDoesNotReplace(t *testing.T) {
	facts, ui := strictFacts(t, `{"compaction":{"buffer":"2%"}}`,
		`{"compaction":{"buffer":"2%"},"model":"anthropic/claude-fable-5"}`)
	writePerSlugConfig(t, facts.Paths, `{"compaction":{"reserved":1000}}`)
	genericSnippet(t, facts, "opencode.jsonc", `{"compaction":{"reserved":1000}}`)

	content := managedContent(t, managedConfigFindings(t, facts))

	require.JSONEq(t, `{"compaction":{"reserved":1000},"model":"anthropic/claude-fable-5"}`, content)
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackRefusesAPerSlugConfigThatIsNoObject(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `null`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "is not a JSON object")
}

func TestStrictWriteBackSeesTheSpellingASnippetOverTheReadCapSets(t *testing.T) {
	facts, ui := strictFacts(t, `{"compaction":{"reserved":1000}}`, `{"compaction":{"buffer":"2%"}}`)
	genericSnippet(t, facts, "opencode.jsonc",
		`{"compaction":{"reserved":1000}}`+strings.Repeat(" ", readback.MaxHashedBytes))

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "which another config snippet of the agent still sets")
}

// TestStrictWriteBackFailsOnAPerSlugConfigItCannotRead pins that a per-slug
// managed config the analysis cannot read is an error, which keeps a replayed
// session for a retry, rather than a refusal.
func TestStrictWriteBackFailsOnAPerSlugConfigItCannotRead(t *testing.T) {
	for name, tc := range map[string]struct {
		block func(t *testing.T, path string)
		cause error
	}{
		"a symlink loop": {cause: syscall.ELOOP, block: func(t *testing.T, path string) {
			t.Helper()
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
			require.NoError(t, os.Symlink("opencode.jsonc", path))
		}},
		"a read that fails": {cause: errManagedContentRead, block: func(t *testing.T, path string) {
			t.Helper()
			writeAt(`{}`)(t, path)
			failManagedContentReads(t)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			facts, _ := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
			tc.block(t, filepath.Join(perSlugAgentDir(facts.Paths), "opencode.jsonc"))

			findings, err := ManagedConfigFindings(facts)

			require.ErrorContains(t, err, "read the managed agent config")
			require.ErrorIs(t, err, tc.cause)
			require.Empty(t, findings)
		})
	}
}

// writeAt writes content at the path a test is given, creating its directory.
func writeAt(content string) func(t *testing.T, path string) {
	return func(t *testing.T, path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func projectSnippet(t *testing.T, facts ManagedConfigFacts, name, content string) {
	t.Helper()
	dir := configpaths.ConfigScope{Kind: configpaths.ScopeProject, Dir: facts.Paths.ProjectConfigDir()}.
		AgentConfigDir("opencode2")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
}

func TestStrictWriteBackLeavesOutASettingALaterSnippetReplacesTheObjectOf(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"auto":true,"buffer":"2%"}}`)
	projectSnippet(t, facts, "opencode-a.jsonc", `{"compaction":true}`)
	projectSnippet(t, facts, "opencode-b.jsonc", `{"compaction":{"auto":true}}`)

	findings := managedConfigFindings(t, facts)

	require.Empty(t, findings, "the project merge holds compaction.auto and replaces the rest")
	require.NotEmpty(t, ui.WarnCalls)
}

func TestStrictWriteBackReportsASettingTheProvisioningMergeOverrides(t *testing.T) {
	facts, ui := strictFacts(
		t,
		`{}`,
		`{"$schema":"https://opencode.ai/config.json","compaction":{"auto":true,"buffer":"2%"}}`,
	)
	projectSnippet(t, facts, "opencode-a.jsonc", `{"compaction":true}`)
	projectSnippet(t, facts, "opencode-b.jsonc", `{"compaction":{"auto":true}}`)

	content := managedContent(t, managedConfigFindings(t, facts))

	require.JSONEq(t, `{"$schema":"https://opencode.ai/config.json"}`, content)
	require.Len(t, ui.WarnCalls, 2)
	require.Contains(t, ui.WarnCalls[1], "`compaction.buffer`")
	require.NotContains(t, ui.WarnCalls[1], "2%")
}

func TestStrictWriteBackKeepsEverySettingTheProvisioningMergeKeeps(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"$schema":"https://opencode.ai/config.json","compaction":{"buffer":"2%"}}`)
	genericSnippet(t, facts, "opencode.jsonc", `{"compaction":{"auto":true}}`)

	content := managedContent(t, managedConfigFindings(t, facts))

	require.JSONEq(t, `{"$schema":"https://opencode.ai/config.json","compaction":{"buffer":"2%"}}`, content)
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackCarriesTheDigestOfTheOtherSnippets(t *testing.T) {
	facts, _ := strictFacts(t, `{}`, `{"$schema":"https://opencode.ai/config.json"}`)
	genericSnippet(t, facts, "opencode.jsonc", `{"compaction":{"auto":true}}`)

	findings := managedConfigFindings(t, facts)
	digest, ok := ManagedConfigLayersDigest(facts, "opencode.jsonc")

	require.True(t, ok)
	require.NotEmpty(t, digest)
	require.Equal(t, digest, findings[0].Writes[0].ManagedConfig().Layers)

	genericSnippet(t, facts, "opencode0.jsonc", `{"compaction":{"auto":false}}`)
	changed, ok := ManagedConfigLayersDigest(facts, "opencode.jsonc")
	require.True(t, ok)
	require.NotEqual(t, digest, changed)
}

func TestManagedConfigLayersDigestOfNoSnippetsIsNone(t *testing.T) {
	facts, _ := strictFacts(t, `{}`, `{"share":"manual"}`)

	digest, ok := ManagedConfigLayersDigest(facts, "opencode.jsonc")

	require.True(t, ok)
	require.Equal(t, "none", digest)
}

func TestManagedConfigLayersDigestIsNotKnownForAnUnknownAgent(t *testing.T) {
	facts, _ := strictFacts(t, `{}`, `{"share":"manual"}`)
	facts.Agent = "no-such-agent"

	_, ok := ManagedConfigLayersDigest(facts, "opencode.jsonc")

	require.False(t, ok)
}

func TestStrictWriteBackIgnoresIntegrationConsentForAnOmittedSibling(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"auto":true}}`)
	writeManagedConfig(
		t,
		facts.Home,
		".config/opencode/opencode.json",
		`{"mcp":{"servers":{"context7":{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false}}}}`,
	)
	genericSnippet(t, facts, "opencode.jsonc", `{"mcp":{"servers":{"existing":{"command":["npx","x"]}}}}`)

	findings := managedConfigFindings(t, facts)
	require.JSONEq(t, `{"compaction":{"auto":true}}`, managedContent(t, findings))
	require.False(t, findings[0].AlwaysAsk)
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "only settings in `opencode.jsonc` are saved")
}

func TestStrictWriteBackRequiresVerifiableIntegrationProvisioning(t *testing.T) {
	const candidate = `{"plugins":["@fro.bot/opencode-plugin@0.1.0"]}`
	t.Run("separately provisioned config", func(t *testing.T) {
		facts, ui := strictFacts(t, `{}`, candidate)
		writePerSlugConfig(t, facts.Paths, `{}`)
		configDir := facts.Paths.UserConfigDir()
		writeManagedConfig(t, configDir, "config.yaml",
			"home:\n  .config/opencode/opencode.json:\n    source: sibling.json\n")
		writeManagedConfig(t, configDir, "sibling.json", `{}`)

		require.Empty(t, managedConfigFindings(t, facts))
		require.Len(t, ui.WarnCalls, 1)
		require.Contains(t, ui.WarnCalls[0], "separately provisioned `opencode.json`")
	})
	t.Run("bad provisioning manifest", func(t *testing.T) {
		facts, ui := strictFacts(t, `{}`, candidate)
		writePerSlugConfig(t, facts.Paths, `{}`)
		writeManagedConfig(t, facts.Paths.UserConfigDir(), "config.yaml", `home: [broken`)

		require.Empty(t, managedConfigFindings(t, facts))
		require.Len(t, ui.WarnCalls, 1)
		require.Contains(t, ui.WarnCalls[0], "next agent config could not be verified")
	})
	t.Run("inline override supplied as a secret", func(t *testing.T) {
		facts, ui := strictFacts(t, `{}`, candidate)
		writePerSlugConfig(t, facts.Paths, `{}`)
		writeManagedConfig(t, facts.Paths.UserSlugConfigDir(facts.Slug), "env.secret.yaml",
			"OPENCODE_CONFIG_CONTENT:\n  value: hidden-value\n  hosts: [example.com]\n")

		require.Empty(t, managedConfigFindings(t, facts))
		require.Len(t, ui.WarnCalls, 1)
		require.Contains(t, ui.WarnCalls[0], "config override `OPENCODE_CONFIG_CONTENT`")
		require.NotContains(t, ui.WarnCalls[0], "hidden-value")
	})
	t.Run("unapproved project environment change", func(t *testing.T) {
		facts, ui := strictFacts(t, `{}`, candidate)
		writePerSlugConfig(t, facts.Paths, `{}`)
		projectDir := facts.Paths.ProjectConfigDir()
		envFile := filepath.Join(projectDir, "env")
		t.Cleanup(projectguard.Install([]string{projectDir}, map[string]projectguard.Approval{
			envFile: projectguard.ApprovalOf([]byte("OTHER=value\n")),
		}))
		writeManagedConfig(t, projectDir, "env", "OPENCODE_CONFIG=/home/dev/alternate.json\n")

		require.Empty(t, managedConfigFindings(t, facts))
		require.Len(t, ui.WarnCalls, 1)
		require.Contains(t, ui.WarnCalls[0], "next agent environment could not be verified")
	})
	t.Run("group environment override", func(t *testing.T) {
		facts, ui := strictFacts(t, `{}`, candidate)
		writePerSlugConfig(t, facts.Paths, `{}`)
		home, err := facts.Paths.UserHomeDir()
		require.NoError(t, err)
		groupConfig := filepath.Join(home, "group", configpaths.ProjectConfigDir)
		projectRoot := filepath.Join(home, "group", "proj")
		require.NoError(t, os.MkdirAll(groupConfig, 0o750))
		require.NoError(t, os.MkdirAll(projectRoot, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(groupConfig, configpaths.EnvFileName),
			[]byte("OPENCODE_CONFIG_DIR=/home/dev/alternate\n"), 0o600))
		facts.Paths = groupWorkspacePaths{ConfigPaths: facts.Paths, root: projectRoot}

		require.Empty(t, managedConfigFindings(t, facts))
		require.Len(t, ui.WarnCalls, 1)
		require.Contains(t, ui.WarnCalls[0], "config override `OPENCODE_CONFIG_DIR`")
	})
	t.Run("host home unknown", func(t *testing.T) {
		facts, ui := strictFacts(t, `{}`, candidate)
		configpathstest.WithMockConfigPathsHomeError(t, errors.New("home unavailable"))
		facts.Paths = configpaths.Get()
		writePerSlugConfig(t, facts.Paths, `{}`)

		require.Empty(t, managedConfigFindings(t, facts))
		require.Len(t, ui.WarnCalls, 1)
		require.Contains(t, ui.WarnCalls[0], "host config directory could not be resolved")
	})
}

func TestCurrentIntegrationProvisioningChecksTheFinalPatch(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"plugins":["@fro.bot/opencode-plugin@0.1.0"]}`)
	writePerSlugConfig(t, facts.Paths, `{}`)
	findings := managedConfigFindings(t, facts)
	require.Len(t, findings, 1)
	managed := findings[0].Writes[0].ManagedConfig()
	require.NotEmpty(t, managed.IntegrationProvisioning)
	require.Equal(t, managed.IntegrationProvisioning, CurrentIntegrationProvisioning(facts, managed))

	projectSnippet(t, facts, "opencode.jsonc", `{"plugins":[]}`)
	require.NotEqual(t, managed.IntegrationProvisioning, CurrentIntegrationProvisioning(facts, managed))
	effect, ok := managedConfigObjectWithinCap(managed.Name, managed.Content)
	require.True(t, ok)
	require.Empty(t, facts.reviewedProvisioningDigest(facts.snippetLayers(managed.Name),
		&strictWrite{content: string(managed.Content), changes: [][]string{{"plugins"}}}, effect))
	require.Contains(t, ui.WarnCalls[0], "overrides: `plugins`")

	managed.Content = []byte(`{"share":"` + strings.Repeat("a", readback.MaxHashedBytes) + `"}`)
	require.Empty(t, CurrentIntegrationProvisioning(facts, managed))
	require.Contains(t, ui.WarnCalls[1], "next agent config could not be verified")

	facts.Agent = "no-such-agent"
	require.Empty(t, CurrentIntegrationProvisioning(facts, managed))
}

func TestStrictWriteBackLeavesOutAProvisionedSettingWhoseMemberTheSessionDeleted(t *testing.T) {
	facts, ui := strictFacts(t, `{"compaction":{"auto":false}}`, `{"compaction":{"auto":true,"buffer":"2%"}}`)
	facts.BaselineMembers = []string{".config/opencode/opencode.json", ".config/opencode/opencode.jsonc"}
	genericSnippet(t, facts, "opencode.jsonc", `{"lsp":false}`)

	content := managedContent(t, managedConfigFindings(t, facts))

	require.JSONEq(t, `{"compaction":{"buffer":"2%"}}`, content)
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], ".config/opencode/opencode.json")
	require.Contains(t, ui.WarnCalls[0], "`compaction.auto`")
}

func TestStrictWriteBackSavesNoRemovalAloneWhenAProvisionedMemberIsMissing(t *testing.T) {
	facts, _ := strictFacts(t, `{"share":"manual","compaction":{"auto":false}}`, `{"compaction":{"auto":false}}`)
	genericSnippet(t, facts, "opencode.jsonc", `{"lsp":false}`)
	facts.BaselineMembers = []string{".config/opencode/opencode.json", ".config/opencode/opencode.jsonc"}

	require.Empty(t, managedConfigFindings(t, facts))
}

func TestMissingMembersNamesTheProvisionedMembersWithoutAFile(t *testing.T) {
	files := []transfer.UnitFile{{Path: "a.json"}}

	require.Equal(t, []string{"b.json"}, missingMembers([]string{"a.json", "b.json"}, files))
	require.Empty(t, missingMembers(nil, files))
}

func substituteProvisionedMerge(t *testing.T, merged configmerge.MergedConfig, err error) {
	t.Helper()
	original := mergeProvisioned
	t.Cleanup(func() { mergeProvisioned = original })
	mergeProvisioned = func(string, string, []string, string, map[string][]byte) (configmerge.MergedConfig, error) {
		return merged, err
	}
}

func TestStrictWriteBackRefusesWhenTheProvisionedMergeCannotBeRead(t *testing.T) {
	for name, tc := range map[string]struct {
		merged configmerge.MergedConfig
		err    error
	}{
		"a merge error": {
			merged: configmerge.MergedConfig{Content: []byte(`{"compaction":{"buffer":"2%"}}`)}, err: errors.New("merge failed"),
		},
		"a skipped snippet": {merged: configmerge.MergedConfig{
			Content: []byte(`{"compaction":{"buffer":"2%"}}`), Skipped: []configmerge.SkippedSnippet{{Path: "x"}},
		}},
		"a non-object merge": {merged: configmerge.MergedConfig{Content: []byte(`[]`), HasSnippets: true}},
	} {
		t.Run(name, func(t *testing.T) {
			facts, ui := strictFacts(t, `{}`, `{"compaction":{"buffer":"2%"}}`)
			genericSnippet(t, facts, "opencode.jsonc", `{"compaction":{"auto":true}}`)
			substituteProvisionedMerge(t, tc.merged, tc.err)

			require.Empty(t, managedConfigFindings(t, facts))
			require.Len(t, ui.WarnCalls, 1)
			require.Contains(t, ui.WarnCalls[0], "a config snippet of the agent cannot be read")
		})
	}
}

func TestSameTransferValueNeedsBothValues(t *testing.T) {
	value := newTransferObject()

	require.True(t, sameTransferValue(value, newTransferObject()))
	require.False(
		t,
		sameTransferValue(value, &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "x"}),
	)
	require.False(t, sameTransferValue(
		&configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "a"},
		&configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "b"}))
	require.False(t, sameTransferValue(value, nil))
	require.False(t, sameTransferValue(nil, value))
}

func TestStrictWriteBackSaysNothingAboutAMissingMemberWhenNoProvisionedSettingChanged(t *testing.T) {
	facts, ui := strictFacts(t, `{"compaction":{"auto":false}}`, `{"compaction":{"auto":false,"buffer":"2%"}}`)
	facts.BaselineMembers = []string{".config/opencode/opencode.json", ".config/opencode/opencode.jsonc"}
	genericSnippet(t, facts, "opencode.jsonc", `{"lsp":false}`)

	content := managedContent(t, managedConfigFindings(t, facts))

	require.JSONEq(t, `{"compaction":{"buffer":"2%"}}`, content)
	require.Empty(t, ui.WarnCalls)
}

func TestIsIntegrationConsentNamesOnlyMCPAndPlugins(t *testing.T) {
	require.True(t, isIntegrationConsent(transfer.Consent{Kind: transfer.ConsentMCP}))
	require.True(t, isIntegrationConsent(transfer.Consent{Kind: transfer.ConsentMCPCommand}))
	require.True(t, isIntegrationConsent(transfer.Consent{Kind: transfer.ConsentPlugin}))
	require.False(t, isIntegrationConsent(transfer.Consent{}))
}

func TestDescribeConsentsNamesALocalMCPCommandWithinBounds(t *testing.T) {
	t.Parallel()
	require.Equal(t, "the local MCP server command npx -y pkg",
		describeConsents([]transfer.Consent{{Kind: transfer.ConsentMCPCommand, Integration: "npx -y pkg"}}))
	exact := strings.Repeat("a", 200)
	require.Equal(t, "the local MCP server command "+exact,
		describeConsents([]transfer.Consent{{Kind: transfer.ConsentMCPCommand, Integration: exact}}))
	long := describeConsents([]transfer.Consent{{
		Kind: transfer.ConsentMCPCommand, Integration: strings.Repeat("a", 300),
	}})
	require.Equal(t, "the local MCP server command "+strings.Repeat("a", 199)+"…", long)
	require.Len(t, []rune(strings.TrimPrefix(long, "the local MCP server command ")), 200)
	control := describeConsents([]transfer.Consent{{
		Kind: transfer.ConsentMCPCommand, Integration: "echo \x1b[31m",
	}})
	require.NotContains(t, control, "\x1b")
	require.Contains(t, control, `\x1b`)
}

func TestStrictWriteBackAsksForALocalMCPCommandWithItsCommand(t *testing.T) {
	const baseline = `{}`
	const candidate = `{"mcp":{"servers":{"everything":{"type":"local",` +
		`"command":["npx","-y","@modelcontextprotocol/server-everything"]}}}}`
	facts, _ := strictFacts(t, baseline, candidate)
	writePerSlugConfig(t, facts.Paths, baseline)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1)
	require.True(t, findings[0].AlwaysAsk)
	managed := findings[0].Writes[len(findings[0].Writes)-1].ManagedConfig()
	require.NotNil(t, managed)
	require.NotEmpty(t, managed.IntegrationProvisioning)
	require.Len(t, managed.SelectionSettings, 1)
	require.True(t, managed.SelectionSettings[0].Asked)
	require.Contains(t, managed.SelectionSettings[0].ConsentDescription,
		"the local MCP server command npx -y @modelcontextprotocol/server-everything")
}

func TestOwnsSettingIgnoresAnEmptyMCPContainer(t *testing.T) {
	for content, owned := range map[string]bool{
		`{"mcp":{}}`:                     false,
		`{"mcp":{"servers":{}}}`:         false,
		`{"mcp":{"servers":{"one":{}}}}`: true,
	} {
		document, ok := managedConfigObjectWithinCap("opencode.jsonc", []byte(content))
		require.True(t, ok)
		require.Equal(t, owned, ownsSetting(document, []string{"mcp"}), content)
	}
}

func TestOpencode2ConfigOverrideNamesVariablesAndSecrets(t *testing.T) {
	require.Equal(t, "HOME", opencode2ConfigOverride(envsecret.EnvSecrets{Vars: map[string]string{"HOME": "/x"}}))
	require.Equal(t, "OPENCODE_CONFIG_DIR", opencode2ConfigOverride(envsecret.EnvSecrets{
		Secrets: []msb.SecretEntry{{EnvVar: "OPENCODE_CONFIG_DIR"}},
	}))
	require.Empty(t, opencode2ConfigOverride(envsecret.EnvSecrets{
		Vars:    map[string]string{"OTHER": "x"},
		Secrets: []msb.SecretEntry{{EnvVar: "TOKEN"}},
	}))
}

func TestCurrentIntegrationProvisioningRefusesAnUnverifiableNextLaunch(t *testing.T) {
	for name, testCase := range map[string]struct {
		breakLaunch func(t *testing.T, facts ManagedConfigFacts, write *ManagedConfigWrite)
		warning     string
	}{
		"the reviewed write no longer parses": {
			breakLaunch: func(_ *testing.T, _ ManagedConfigFacts, write *ManagedConfigWrite) {
				write.Content = []byte(`{broken`)
			},
			warning: "next agent config could not be verified",
		},
		"environment secrets are unreadable": {
			breakLaunch: func(t *testing.T, facts ManagedConfigFacts, _ *ManagedConfigWrite) {
				writeManagedConfig(t, facts.Paths.UserSlugConfigDir(facts.Slug), "env.secret.yaml", `[broken`)
			},
			warning: "next agent environment could not be verified",
		},
	} {
		t.Run(name, func(t *testing.T) {
			facts, ui := strictFacts(t, `{}`, `{"plugins":["@fro.bot/opencode-plugin@0.1.0"]}`)
			writePerSlugConfig(t, facts.Paths, `{}`)
			findings := managedConfigFindings(t, facts)
			require.Len(t, findings, 1)
			write := findings[0].Writes[0].ManagedConfig()
			testCase.breakLaunch(t, facts, write)

			require.Empty(t, CurrentIntegrationProvisioning(facts, write))
			require.Len(t, ui.WarnCalls, 1)
			require.Contains(t, ui.WarnCalls[0], testCase.warning)
		})
	}
}

// A snippet can break between the analysis reading the layers and previewing
// the next launch, so the preview is checked on its own.
func TestIntegrationProvisioningRefusesAPlanThatDroppedASnippet(t *testing.T) {
	const candidate = `{"plugins":["@fro.bot/opencode-plugin@0.1.0"]}`
	for name, breakPlan := range map[string]func(t *testing.T, facts ManagedConfigFacts, layers *snippetLayers){
		"another snippet no longer parses": func(t *testing.T, facts ManagedConfigFacts, _ *snippetLayers) {
			projectSnippet(t, facts, "opencode.jsonc", `{broken`)
		},
		// The merge records a snippet gone since approval and carries on, so
		// only the guard check after the preview refuses it.
		"a project snippet is gone since approval": func(t *testing.T, facts ManagedConfigFacts, _ *snippetLayers) {
			dir := configpaths.ConfigScope{Kind: configpaths.ScopeProject, Dir: facts.Paths.ProjectConfigDir()}.
				AgentConfigDir("opencode2")
			require.NoError(t, os.MkdirAll(dir, 0o700))
			t.Cleanup(projectguard.Install([]string{facts.Paths.ProjectConfigDir()}, map[string]projectguard.Approval{
				filepath.Join(dir, "opencode-extra.jsonc"): projectguard.ApprovalOf([]byte(`{}`)),
			}))
		},
		"the managed file is not merged": func(_ *testing.T, _ ManagedConfigFacts, layers *snippetLayers) {
			layers.perSlugFile = filepath.Join(filepath.Dir(layers.perSlugFile), "not-a-snippet.txt")
		},
	} {
		t.Run(name, func(t *testing.T) {
			facts, ui := strictFacts(t, `{}`, candidate)
			writePerSlugConfig(t, facts.Paths, `{}`)
			layers := facts.snippetLayers("opencode.jsonc")
			require.NotNil(t, layers)
			breakPlan(t, facts, layers)

			planned, digest := facts.integrationProvisioning(layers, []byte(candidate))

			require.Nil(t, planned)
			require.Empty(t, digest)
			require.Len(t, ui.WarnCalls, 1)
			require.Contains(t, ui.WarnCalls[0], "next agent config could not be verified")
		})
	}
}

func TestPatchPerSlugConfigWritesAnObjectThatHasMembers(t *testing.T) {
	existing, ok := managedConfigObjectWithinCap("opencode.jsonc", []byte(`{"compaction":{"auto":true}}`))
	require.True(t, ok)
	effect, ok := managedConfigObjectWithinCap("opencode.jsonc", []byte(`{"compaction":{"buffer":"2%"}}`))
	require.True(t, ok)

	content, ok := ManagedConfigFacts{}.patchPerSlugConfig(
		&snippetLayers{}, existing, effect, [][]string{{"compaction"}}, nil)

	require.True(t, ok)
	require.JSONEq(t, `{"compaction":{"buffer":"2%"}}`, content)
}

// An integration the next launch cannot be verified for is left out on its own;
// the session's other settings are still offered.
func TestStrictWriteBackSavesTheRestWhenAnIntegrationCannotBeProvisioned(t *testing.T) {
	const candidate = `{"compaction":{"auto":true},"plugins":["@fro.bot/opencode-plugin@0.1.0"]}`
	facts, ui := strictFacts(t, `{}`, candidate)
	writePerSlugConfig(t, facts.Paths, `{}`)
	writeManagedConfig(t, facts.Paths.UserSlugConfigDir(facts.Slug), "env", "XDG_CONFIG_HOME=/x\n")

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, `{"compaction":{"auto":true}}`, managedContent(t, findings))
	require.Empty(t, findings[0].Writes[0].ManagedConfig().IntegrationProvisioning)
	require.False(t, findings[0].AlwaysAsk)
	require.NotContains(t, findings[0].Evidence.Summary, "it includes")
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "Did not add the integration")
}

// Only an integration waits for a verified next launch; other settings are
// written without asking what that launch looks like.
func TestStrictWriteBackDoesNotVerifyTheLaunchWithoutAnIntegration(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"auto":true}}`)
	writePerSlugConfig(t, facts.Paths, `{}`)
	writeManagedConfig(t, facts.Paths.UserSlugConfigDir(facts.Slug), "env", "XDG_CONFIG_HOME=/x\n")

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, `{"compaction":{"auto":true}}`, managedContent(t, findings))
	require.Empty(t, ui.WarnCalls)
}

// warnHook runs onWarn at each warning, the one point a test reaches between
// the two times the write-back reads the per-slug config.
type warnHook struct {
	*termiotest.Mock

	onWarn func()
}

func (h warnHook) Warnf(format string, args ...any) {
	h.Mock.Warnf(format, args...)
	h.onWarn()
}

func TestStrictWriteBackReportsAConfigThatBreaksWhileDroppingTheIntegration(t *testing.T) {
	const candidate = `{"compaction":{"auto":true},"plugins":["@fro.bot/opencode-plugin@0.1.0"]}`
	facts, ui := strictFacts(t, `{}`, candidate)
	writePerSlugConfig(t, facts.Paths, `{}`)
	writeManagedConfig(t, facts.Paths.UserSlugConfigDir(facts.Slug), "env", "XDG_CONFIG_HOME=/x\n")
	perSlug := filepath.Join(perSlugAgentDir(facts.Paths), "opencode.jsonc")
	facts.Logger = warnHook{Mock: ui, onWarn: func() {
		require.NoError(t, os.Remove(perSlug))
		require.NoError(t, os.Symlink("opencode.jsonc", perSlug))
	}}

	findings, err := ManagedConfigFindings(facts)

	require.ErrorContains(t, err, "read the managed agent config")
	require.Empty(t, findings)
}

const claudeSettingsRel = ".claude/settings.json"

// claudeStrictFacts builds the facts of a claude-code session whose home holds
// candidate as settings.json, started from baseline.
func claudeStrictFacts(t *testing.T, baseline, candidate string) (ManagedConfigFacts, *termiotest.Mock) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	home := t.TempDir()
	writeManagedConfig(t, home, claudeSettingsRel, candidate)
	policy, ok := transfer.WriteBackPolicyFor("claude-code")
	require.True(t, ok)
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(baseline), readback.MaxHashedBytes)
	require.NoError(t, err)
	fingerprint, err := transfer.FingerprintEffect(policy, document)
	require.NoError(t, err)
	ui := &termiotest.Mock{}
	return ManagedConfigFacts{
		Paths: configpaths.Get(), Slug: strictSlug, Home: home, Agent: "claude-code",
		ReadBack: changedConfigBack(claudeSettingsRel), Logger: ui, StrictTransfer: true, Baseline: fingerprint,
		BaselineMembers: []string{},
	}, ui
}

func claudeManagedContent(t *testing.T, findings []Finding) string {
	t.Helper()
	require.Len(t, findings, 1)
	require.Len(t, findings[0].Writes, 1)
	managed := findings[0].Writes[0].ManagedConfig()
	require.NotNil(t, managed)
	require.Equal(t, "settings.json", managed.Name)
	return string(managed.Content)
}

func TestStrictWriteBackCarriesAClaudeCodeSettingChange(t *testing.T) {
	facts, ui := claudeStrictFacts(t, `{"model":"sonnet","theme":"dark"}`, `{"model":"opus","theme":"dark"}`)
	writeClaudeSnippet(t, configpaths.ScopePerSlugUser, facts.Paths.UserSlugConfigDir(strictSlug),
		`{"model":"sonnet","theme":"dark"}`)

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, `{"model":"opus","theme":"dark"}`, claudeManagedContent(t, findings))
	require.False(t, findings[0].AlwaysAsk)
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackPatchesAClaudeCodeSettingIntoTheSnippet(t *testing.T) {
	facts, ui := claudeStrictFacts(t,
		`{"model":"sonnet","permissions":{"allow":["Bash(ls)"]}}`,
		`{"model":"opus","permissions":{"allow":["Bash(ls)","Edit(src/**)"]}}`)
	scope := configpaths.ConfigScope{Kind: configpaths.ScopePerSlugUser, Dir: facts.Paths.UserSlugConfigDir(strictSlug)}
	dir := scope.AgentConfigDir("claude")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "settings.json"),
		[]byte(`{"theme":"dark","model":"sonnet","permissions":{"allow":["Bash(ls)"]}}`), 0o600))

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, `{"theme":"dark","model":"opus","permissions":{"allow":["Bash(ls)","Edit(src/**)"]}}`,
		claudeManagedContent(t, findings))
	require.True(t, findings[0].AlwaysAsk)
	require.Contains(t, findings[0].Evidence.Summary, "the permission rule Edit(src/**)")
	require.Contains(t, findings[0].Evidence.Summary, "permissions.allow: Bash(ls), Edit(src/**)")
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackNamesTheClaudeCodePermissionsASessionWidened(t *testing.T) {
	facts, ui := claudeStrictFacts(t,
		`{"permissions":{"allow":["Bash(ls)"],"defaultMode":"default"}}`,
		`{"permissions":{"allow":["Bash(ls)","Bash(curl:*)"],"defaultMode":"acceptEdits"}}`)
	writeClaudeSnippet(t, configpaths.ScopePerSlugUser, facts.Paths.UserSlugConfigDir(strictSlug),
		`{"permissions":{"allow":["Bash(ls)"],"defaultMode":"default"}}`)

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, `{"permissions":{"allow":["Bash(ls)","Bash(curl:*)"],"defaultMode":"acceptEdits"}}`,
		claudeManagedContent(t, findings))
	require.True(t, findings[0].AlwaysAsk)
	require.Contains(t, findings[0].Evidence.Summary,
		"the permission rule Bash(curl:*) (the agent may use it without asking)")
	require.Contains(t, findings[0].Evidence.Summary,
		"the default permission mode acceptEdits (the agent edits files without asking)")
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackSaysWhatClaudeCodesDontAskModeDoes(t *testing.T) {
	facts, ui := claudeStrictFacts(t,
		`{"permissions":{"defaultMode":"plan"}}`, `{"permissions":{"defaultMode":"dontAsk"}}`)
	writeClaudeSnippet(t, configpaths.ScopePerSlugUser, facts.Paths.UserSlugConfigDir(strictSlug),
		`{"permissions":{"defaultMode":"plan"}}`)

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, `{"permissions":{"defaultMode":"dontAsk"}}`, claudeManagedContent(t, findings))
	require.True(t, findings[0].AlwaysAsk)
	require.Contains(t, findings[0].Evidence.Summary, "the default permission mode dontAsk "+
		"(whatever would ask is denied)")
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackAsksBeforeClaudeCodeLoosensItsDefaultMode(t *testing.T) {
	for _, mode := range []string{"auto", "bypassPermissions"} {
		t.Run(mode, func(t *testing.T) {
			facts, ui := claudeStrictFacts(t,
				`{"permissions":{"defaultMode":"plan"}}`, `{"permissions":{"defaultMode":"`+mode+`"}}`)
			writeClaudeSnippet(t, configpaths.ScopePerSlugUser, facts.Paths.UserSlugConfigDir(strictSlug),
				`{"permissions":{"defaultMode":"plan"}}`)

			findings := managedConfigFindings(t, facts)

			require.Len(t, findings, 1)
			require.True(t, findings[0].AlwaysAsk)
			require.JSONEq(t, `{"permissions":{"defaultMode":"`+mode+`"}}`, claudeManagedContent(t, findings))
			settings := findings[0].Writes[len(findings[0].Writes)-1].ManagedConfig().SelectionSettings
			require.Len(t, settings, 1)
			require.True(t, settings[0].Asked)
			if diff := cmp.Diff("permissions.defaultMode", settings[0].Name); diff != "" {
				t.Errorf("selection line name (-want +got):\n%s", diff)
			}
			require.Contains(t, settings[0].ConsentDescription,
				"the default permission mode "+mode+" (the agent hardly ever asks)")
			require.Contains(t, findings[0].Evidence.Summary, settings[0].ConsentDescription)
			require.Empty(t, ui.WarnCalls)
		})
	}
}

func TestStrictWriteBackRefusesAClaudeCodeSessionThatDroppedARestriction(t *testing.T) {
	facts, ui := claudeStrictFacts(
		t,
		`{"permissions":{"deny":["Read(.env)"]}}`,
		`{"model":"opus","permissions":{"deny":[]}}`,
	)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "(at `permissions.deny`)")
}

func writeClaudeSnippet(t *testing.T, kind configpaths.ScopeKind, dir, content string) {
	t.Helper()
	snippetDir := configpaths.ConfigScope{Kind: kind, Dir: dir}.AgentConfigDir("claude")
	require.NoError(t, os.MkdirAll(snippetDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(snippetDir, "settings.json"), []byte(content), 0o600))
}

func tomlManagedConfigFacts(t *testing.T) (ManagedConfigFacts, *termiotest.Mock) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	logger := &termiotest.Mock{}
	return ManagedConfigFacts{
		Paths: configpaths.Get(), Slug: strictSlug, Agent: "codex", Logger: logger,
	}, logger
}

func writeCodexSnippet(t *testing.T, scope configpaths.ConfigScope, name, content string) string {
	t.Helper()
	directory := scope.AgentConfigDir("codex")
	require.NoError(t, os.MkdirAll(directory, 0o700))
	file := filepath.Join(directory, name)
	require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
	return file
}

func TestManagedConfigPatchAndPreviewUseTheTOMLManagedFilename(t *testing.T) {
	facts, logger := tomlManagedConfigFacts(t)
	writeCodexSnippet(t,
		configpaths.ConfigScope{Kind: configpaths.ScopeGenericUser, Dir: facts.Paths.UserConfigDir()},
		"config-extra.toml", "model = 'generic'\nprofile = 'generic-only'\n")

	layers := facts.snippetLayers("config.toml")
	require.NotNil(t, layers)
	require.NotNil(t, layers.others)
	require.Equal(t, configdecode.FormatTOML, layers.others.Format)
	existing, replaces, ok, err := facts.perSlugConfig(layers.perSlugFile)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, configdecode.FormatTOML, existing.Format)
	require.Equal(t, ManagedConfigAbsent, replaces)
	effect, err := configdecode.ParseTransfer(configdecode.FormatTOML, []byte("model = 'from-session'\n"),
		readback.MaxHashedBytes)
	require.NoError(t, err)

	content, ok := facts.patchPerSlugConfig(layers, existing, effect, [][]string{{"model"}}, nil)
	require.True(t, ok)
	provisioned := facts.provisionedWith(layers, content)
	require.NotNil(t, provisioned)
	require.Equal(t, configdecode.FormatTOML, provisioned.Format)
	require.Equal(t, "from-session", transfer.LookupTransferPath(provisioned, []string{"model"}).Scalar)
	require.Equal(t, "generic-only", transfer.LookupTransferPath(provisioned, []string{"profile"}).Scalar)
	require.Empty(t, logger.WarnCalls)
}

func TestSnippetLayersRefuseTOMLValueTheTransferDecoderCannotRepresent(t *testing.T) {
	facts, logger := tomlManagedConfigFacts(t)
	scope := configpaths.ConfigScope{Kind: configpaths.ScopeGenericUser, Dir: facts.Paths.UserConfigDir()}
	configDir := scope.AgentConfigDir("codex")
	writeCodexSnippet(t, scope, "config-extra.toml", "created = 2026-01-02T03:04:05Z\n")
	merged, err := configmerge.BuildMergedWithout("config.toml", "config*.toml", []string{configDir}, "")
	require.NoError(t, err)
	require.True(t, merged.HasSnippets)
	require.Empty(t, merged.Skipped)
	_, parsed := parseManagedConfig("config.toml", merged.Content)
	require.False(t, parsed)

	document, ok := facts.mergedSnippets("config.toml", "config*.toml", []string{configDir}, "")

	require.Nil(t, document)
	require.False(t, ok)
	require.Equal(t, []string{
		"Did not update the managed config: a config snippet of the agent cannot be read.",
	}, logger.WarnCalls)
}

func TestManagedConfigRefusesTOMLValueItCannotEncodeWithoutChangingFile(t *testing.T) {
	facts, logger := tomlManagedConfigFacts(t)
	const existingContent = "model = 'existing'\n"
	file := writeCodexSnippet(t,
		configpaths.ConfigScope{Kind: configpaths.ScopePerSlugUser, Dir: facts.Paths.UserSlugConfigDir(facts.Slug)},
		"config.toml", existingContent)
	existing, _, ok, err := facts.perSlugConfig(file)
	require.NoError(t, err)
	require.True(t, ok)
	effect, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(`{"model":null}`),
		readback.MaxHashedBytes)
	require.NoError(t, err)
	effect.Format = configdecode.FormatTOML

	content, ok := facts.patchPerSlugConfig(&snippetLayers{}, existing, effect, [][]string{{"model"}}, nil)

	require.False(t, ok)
	require.Empty(t, content)
	actual, err := os.ReadFile(file)
	require.NoError(t, err)
	require.Equal(t, existingContent, string(actual))
	require.Equal(t, []string{"Did not update the managed config: it could not be encoded."}, logger.WarnCalls)
}

func TestManagedConfigFormatName(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		format configdecode.Format
		want   string
	}{
		{name: "JSON", format: configdecode.FormatJSON, want: "JSON"},
		{name: "TOML", format: configdecode.FormatTOML, want: "TOML"},
		{name: "YAML", format: configdecode.FormatYAML, want: "YAML"},
		{name: "unknown", format: configdecode.Format(-1), want: "config"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			require.Equal(t, testCase.want, managedConfigFormatName(testCase.format))
		})
	}
}

func TestManagedConfigObjectRejectsAnUnsupportedExtension(t *testing.T) {
	document, ok := managedConfigObjectWithinCap("config.ini", []byte("model: existing\n"))

	require.Nil(t, document)
	require.False(t, ok)
}

func TestPerSlugConfigRefusesAnUnsupportedFormat(t *testing.T) {
	facts, logger := tomlManagedConfigFacts(t)
	file := filepath.Join(t.TempDir(), "config.ini")

	document, replaces, ok, err := facts.perSlugConfig(file)

	require.NoError(t, err)
	require.Nil(t, document)
	require.Empty(t, replaces)
	require.False(t, ok)
	require.Equal(t, []string{
		"Did not update the managed `" + file + "`: it has an unsupported config format.",
	}, logger.WarnCalls)
}

// TestStrictWriteBackKeepsAListChangedSinceTheSessionStarted pins that a list,
// saved as one value, never drops a rule added to the snippets meanwhile.
func TestStrictWriteBackKeepsAListChangedSinceTheSessionStarted(t *testing.T) {
	const (
		baseline  = `{"model":"sonnet","permissions":{"deny":["Read(.env)"]}}`
		candidate = `{"model":"opus","permissions":{"deny":["Read(.env)","Read(session)"]}}`
		added     = `{"model":"sonnet","permissions":{"deny":["Read(.env)","Read(host)"]}}`
	)
	for name, tc := range map[string]struct {
		addRule func(t *testing.T, paths configpaths.ConfigPaths)
		saved   string
	}{
		"in the per-slug file": {
			addRule: func(t *testing.T, paths configpaths.ConfigPaths) {
				t.Helper()
				writeClaudeSnippet(t, configpaths.ScopePerSlugUser, paths.UserSlugConfigDir(strictSlug), added)
			},
			saved: `{"model":"opus","permissions":{"deny":["Read(.env)","Read(host)"]}}`,
		},
		"in another snippet": {
			addRule: func(t *testing.T, paths configpaths.ConfigPaths) {
				t.Helper()
				writeClaudeSnippet(t, configpaths.ScopeGenericUser, paths.UserConfigDir(), added)
			},
			saved: `{"model":"opus"}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			facts, ui := claudeStrictFacts(t, baseline, candidate)
			tc.addRule(t, facts.Paths)

			findings := managedConfigFindings(t, facts)

			require.JSONEq(t, tc.saved, claudeManagedContent(t, findings))
			require.Len(t, ui.WarnCalls, 1)
			require.Contains(t, ui.WarnCalls[0], "`permissions.deny`")
			require.Contains(t, ui.WarnCalls[0], "Start a new learning session")
			require.NotContains(t, ui.WarnCalls[0], "Read(")
		})
	}
}

// TestStrictWriteBackKeepsASettingAddedSinceTheSessionStarted pins that a
// session's value never replaces one added to the snippets meanwhile.
func TestStrictWriteBackKeepsASettingAddedSinceTheSessionStarted(t *testing.T) {
	t.Run("claude-code permission mode", func(t *testing.T) {
		facts, ui := claudeStrictFacts(t,
			`{"model":"sonnet"}`, `{"model":"opus","permissions":{"defaultMode":"default"}}`)
		writeClaudeSnippet(t, configpaths.ScopePerSlugUser, facts.Paths.UserSlugConfigDir(strictSlug),
			`{"model":"sonnet","permissions":{"defaultMode":"plan"}}`)

		findings := managedConfigFindings(t, facts)

		require.JSONEq(t, `{"model":"opus","permissions":{"defaultMode":"plan"}}`,
			claudeManagedContent(t, findings))
		require.Len(t, ui.WarnCalls, 1)
		require.Contains(t, ui.WarnCalls[0], "`permissions.defaultMode`")
	})
	for name, tc := range map[string]struct{ candidate, added, path string }{
		"opencode2 websearch provider": {
			candidate: `{"websearch":{"provider":"exa"}}`,
			added:     `{"websearch":{"provider":false}}`,
			path:      "`websearch.provider`",
		},
		"a plain value above the setting": {
			candidate: `{"compaction":{"buffer":"2%"}}`,
			added:     `{"compaction":false}`,
			path:      "`compaction.buffer`",
		},
	} {
		t.Run(name, func(t *testing.T) {
			facts, ui := strictFacts(t, `{}`, tc.candidate)
			genericSnippet(t, facts, "opencode.jsonc", tc.added)

			require.Empty(t, managedConfigFindings(t, facts))
			require.Len(t, ui.WarnCalls, 1)
			require.Contains(t, ui.WarnCalls[0], tc.path)
		})
	}
}

func TestStrictWriteBackDoesNotRestoreASettingRemovedSinceTheSessionStarted(t *testing.T) {
	facts, ui := strictFacts(t, `{"compaction":{"buffer":"1%"}}`, `{"compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{}`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "`compaction.buffer`")
}

// Writing one spelling of a pair removes the other, so that one must be as the
// session started too.
func TestStrictWriteBackKeepsASpellingChangedSinceTheSessionStarted(t *testing.T) {
	facts, ui := strictFacts(t, `{"compaction":{"reserved":1000}}`, `{"compaction":{"buffer":"2%"}}`)
	writePerSlugConfig(t, facts.Paths, `{"compaction":{"reserved":2000}}`)

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "`compaction.buffer`")
}

func TestStrictWriteBackSavesNothingWhenTheSnippetsCannotBeMerged(t *testing.T) {
	facts, ui := claudeStrictFacts(t, `{}`, `{"permissions":{"deny":["Read(session)"]}}`)
	writeClaudeSnippet(t, configpaths.ScopeGenericUser, facts.Paths.UserConfigDir(), `{"theme":"dark"}`)
	substituteProvisionedMerge(t, configmerge.MergedConfig{}, errors.New("merge failed"))

	require.Empty(t, managedConfigFindings(t, facts))
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "cannot be read")
}

func TestStrictWriteBackSavesAListTheSnippetsStillHoldAsTheSessionStarted(t *testing.T) {
	facts, ui := claudeStrictFacts(t,
		`{"permissions":{"deny":["Read(.env)"]}}`,
		`{"permissions":{"deny":["Read(.env)","Read(session)"]}}`)
	writeClaudeSnippet(t, configpaths.ScopePerSlugUser, facts.Paths.UserSlugConfigDir(strictSlug),
		`{"permissions":{"deny":["Read(.env)"]}}`)

	findings := managedConfigFindings(t, facts)

	require.JSONEq(t, `{"permissions":{"deny":["Read(.env)","Read(session)"]}}`,
		claudeManagedContent(t, findings))
	require.Empty(t, ui.WarnCalls)
}

func TestHeuristicWriteBackNeverCopiesClaudeCodeSettings(t *testing.T) {
	facts, ui := claudeStrictFacts(t, `{}`, `{"model":"opus","env":{"X_TOKEN":"abcdefghijklmnopqrstuvwxyz0123"}}`)
	facts.StrictTransfer = false

	require.Empty(t, managedConfigFindings(t, facts))
	require.Empty(t, ui.WarnCalls, "the file is not a candidate, so there is nothing to report")
}

func TestStrictWriteBackPlansACodexNewProviderSecretAndSettingTogether(t *testing.T) {
	const token = "opaque-gateway-value-without-a-shape"
	const baseline = `model = "gpt-5"`
	const candidate = `model = "gpt-5.6"
model_provider = "corp"

[model_providers.corp]
name = "Corp"
base_url = "https://llm.corp.example/v1"
experimental_bearer_token = "` + token + `"
`
	facts, ui := codexStrictFacts(t, baseline, candidate)
	writeCodexManagedSnippet(t, facts.Paths, baseline)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1)
	require.Len(t, findings[0].Writes, 2, "the secret is written with the setting")
	secret := findings[0].Writes[0].Secret()
	require.NotNil(t, secret)
	require.Equal(t, "CORP_API_KEY", secret.EnvVar)
	require.Equal(t, token, secret.Value)
	require.Equal(t, []string{"llm.corp.example"}, secret.Hosts)
	require.Equal(t, []string{"authorization"}, secret.HeaderFields)
	managed := findings[0].Writes[1].ManagedConfig()
	require.NotNil(t, managed)
	require.Equal(t, []string{"CORP_API_KEY"}, managed.RequiresEnvVars)
	require.NotContains(t, string(managed.Content), token)
	saved, err := configdecode.Decode(configdecode.FormatTOML, managed.Content)
	require.NoError(t, err)
	require.Equal(t, "gpt-5.6", saved["model"])
	require.Equal(t, "corp", saved["model_provider"])
	require.Equal(t, "CORP_API_KEY",
		saved["model_providers"].(map[string]any)["corp"].(map[string]any)["env_key"])
	require.True(t, findings[0].AlwaysAsk)
	require.Len(t, managed.SelectionSettings, 1)
	require.True(t, managed.SelectionSettings[0].Asked)
	require.Contains(t, managed.SelectionSettings[0].Name, "model_providers.corp")
	require.Contains(t, managed.SelectionSettings[0].Name, "model_provider")
	require.Contains(t, managed.SelectionSettings[0].Name, "model")
	require.NotContains(t, managed.SelectionSettings[0].Value, token)
	require.Contains(t, managed.SelectionSettings[0].ConsentDescription, "the provider corp")
	require.Contains(t, managed.SelectionSettings[0].ConsentDescription, "CORP_API_KEY")
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackPlansAClaudeCodeNewProviderSecretAndSettingTogether(t *testing.T) {
	const secret = "sk-ant-api03-abcdefghijklmnopqrstuvwxyz"
	facts, ui := claudeStrictFacts(t, `{"model":"sonnet"}`,
		`{"model":"opus","env":{"ANTHROPIC_API_KEY":"`+secret+`",`+
			`"ANTHROPIC_BASE_URL":"https://llm.example.com"}}`)
	writeClaudeSnippet(t, configpaths.ScopePerSlugUser, facts.Paths.UserSlugConfigDir(strictSlug),
		`{"model":"sonnet"}`)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1, "%v", ui.WarnCalls)
	require.Len(t, findings[0].Writes, 2, "the secret is written with the setting")
	secretWrite := findings[0].Writes[0].Secret()
	require.NotNil(t, secretWrite)
	require.Equal(t, "ANTHROPIC_API_KEY", secretWrite.EnvVar)
	require.Equal(t, secret, secretWrite.Value)
	require.Equal(t, []string{"llm.example.com"}, secretWrite.Hosts)
	require.Equal(t, []string{"x-api-key"}, secretWrite.HeaderFields)
	managed := findings[0].Writes[1].ManagedConfig()
	require.NotNil(t, managed)
	require.Equal(t, []string{"ANTHROPIC_API_KEY"}, managed.RequiresEnvVars)
	require.NotContains(t, string(managed.Content), secret)
	require.JSONEq(t, `{"model":"opus","env":{"ANTHROPIC_API_KEY":"${ANTHROPIC_API_KEY}",`+
		`"ANTHROPIC_BASE_URL":"https://llm.example.com"}}`, string(managed.Content))
	require.True(t, findings[0].AlwaysAsk)
	require.Len(t, managed.SelectionSettings, 1)
	require.True(t, managed.SelectionSettings[0].Asked)
	require.Contains(t, managed.SelectionSettings[0].Name, "env.ANTHROPIC_API_KEY")
	require.Contains(t, managed.SelectionSettings[0].Name, "env.ANTHROPIC_BASE_URL")
	require.Contains(t, managed.SelectionSettings[0].Name, "model")
	require.NotContains(t, managed.SelectionSettings[0].Value, secret)
	require.Contains(t, managed.SelectionSettings[0].ConsentDescription, "ANTHROPIC_API_KEY")
	require.Empty(t, ui.WarnCalls)
}

func TestStrictWriteBackRefusesANewProviderTheCurrentLaunchConfigAlreadySets(t *testing.T) {
	t.Run("claude-code", func(t *testing.T) {
		facts, ui := claudeStrictFacts(t, `{"model":"sonnet"}`,
			`{"model":"opus","env":{"ANTHROPIC_API_KEY":"sk-ant-api03-abcdefghijklmnopqrstuvwxyz",`+
				`"ANTHROPIC_BASE_URL":"https://llm.example.com"}}`)
		writeClaudeSnippet(t, configpaths.ScopeGenericUser, facts.Paths.UserConfigDir(),
			`{"env":{"ANTHROPIC_API_KEY":"existing"}}`)

		require.Empty(t, managedConfigFindings(t, facts))
		require.NotEmpty(t, ui.WarnCalls)
	})
	t.Run("codex", func(t *testing.T) {
		const candidate = `model = "gpt-5.6"
model_provider = "corp"

[model_providers.corp]
name = "Corp"
base_url = "https://llm.corp.example/v1"
experimental_bearer_token = "opaque-gateway-value"
`
		facts, ui := codexStrictFacts(t, `model = "gpt-5"`, candidate)
		scope := configpaths.ConfigScope{Kind: configpaths.ScopeGenericUser, Dir: facts.Paths.UserConfigDir()}
		writeCodexSnippet(t, scope, "config-extra.toml",
			"[model_providers.corp]\nname = \"Corp\"\nbase_url = \"https://llm.corp.example/v1\"\n")

		require.Empty(t, managedConfigFindings(t, facts))
		require.NotEmpty(t, ui.WarnCalls)
	})
}

func TestStrictWriteBackRequiresTheSecretsOfNewCodexProviderReferences(t *testing.T) {
	const candidate = `model = "gpt-5.6"
model_provider = "corp"

[model_providers.corp]
base_url = "https://llm.corp.example/v1"
env_key = "CORP_KEY"

[model_providers.other]
base_url = "https://llm.other.example/v1"
env_key = "OTHER_KEY"
`
	facts, ui := codexStrictFacts(t, `model = "gpt-5"`, candidate)
	writeCodexManagedSnippet(t, facts.Paths, `model = "gpt-5"
`)
	for name, host := range map[string]string{"CORP_KEY": "llm.corp.example", "OTHER_KEY": "llm.other.example"} {
		require.NoError(t, envsecret.WriteSecretSpec(facts.Paths.UserConfigDir(), name, envsecret.SecretSpec{
			Value: "v", Hosts: []string{host}, HeaderFields: []string{"authorization"},
		}))
	}

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1, "%v", ui.WarnCalls)
	managed := findings[0].Writes[len(findings[0].Writes)-1].ManagedConfig()
	require.NotNil(t, managed)
	require.ElementsMatch(t, []string{"CORP_KEY", "OTHER_KEY"}, managed.RequiresEnvVars)
	require.Len(t, managed.References, 2)
}

func TestStrictWriteBackOffersSelectionLinesWhenSnippetWriteKeepsNoChange(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"compaction":{"auto":true},"fooPolicy":{"a":1}}`)
	writePerSlugConfig(t, facts.Paths, `{"compaction":{"auto":false}}`)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1, "%v", ui.WarnCalls)
	settings := findings[0].Writes[len(findings[0].Writes)-1].ManagedConfig().SelectionSettings
	require.Len(t, settings, 1)
	require.Equal(t, "fooPolicy", settings[0].Name)
	require.True(t, settings[0].Unreviewed)
	require.Contains(t, strings.Join(ui.WarnCalls, "\n"), "no longer holds")
}

func TestStrictWriteBackDoesNotOfferAnUnreviewedSettingWithALiteralCredential(t *testing.T) {
	const secret = "sk-ant-api03-hidden-unselectable-123456"
	facts, _ := strictFacts(t, `{}`, `{"fooPolicy":{"apiKey":"`+secret+`"}}`)

	require.Empty(t, managedConfigFindings(t, facts))
}

func TestStrictWriteBackStillOffersAnUnreviewedLineWhenAProviderChangeIsRefused(t *testing.T) {
	const sibling = ".config/opencode/opencode.json"
	facts, ui := strictFacts(t, `{}`, `{"model":"openai/gpt-4o","fooPolicy":{"a":1}}`)
	facts.BaselineMembers = []string{sibling}
	writeManagedConfig(t, facts.Home, sibling, `{}`)
	facts.ReadBack.Changed = append(facts.ReadBack.Changed, sibling)
	writePerSlugConfig(t, facts.Paths, `{}`)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1, "%v", ui.WarnCalls)
	settings := findings[0].Writes[0].ManagedConfig().SelectionSettings
	require.Len(t, settings, 1)
	require.Equal(t, "fooPolicy", settings[0].Name)
	require.Contains(t, strings.Join(ui.WarnCalls, "\n"), "`"+sibling+"`")
}

func TestStrictWriteBackKeepsTheConsentOfAReviewedLineAfterAnUnreviewedLine(t *testing.T) {
	facts, ui := strictFacts(t, `{}`, `{"fooPolicy":{"a":1},"model":"anthropic/claude-fable-5"}`)
	facts.SelectedParts = &transfer.WriteBackSelection{Parts: []transfer.PartSelection{
		{Paths: [][]string{{"fooPolicy"}}},
		{Paths: [][]string{{"model"}}},
	}}

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1, "%v", ui.WarnCalls)
	settings := findings[0].Writes[len(findings[0].Writes)-1].ManagedConfig().SelectionSettings
	require.Len(t, settings, 2)
	require.Equal(t, "fooPolicy", settings[0].Name)
	require.True(t, settings[0].Asked)
	require.Equal(t, "model", settings[1].Name)
	require.True(t, settings[1].Asked)
	require.Contains(t, settings[1].ConsentDescription, "anthropic")
}

func TestDescribeConsentsNamesALocalMCPCwdAndEnvironment(t *testing.T) {
	t.Parallel()
	const integration = "npx -y pkg (cwd: .; environment: LOG_LEVEL=info, MCP_API_KEY from {env:MCP_API_KEY})"
	require.Equal(t, "the local MCP server command "+integration,
		describeConsents([]transfer.Consent{{Kind: transfer.ConsentMCPCommand, Integration: integration}}))
}

func TestStrictWriteBackAsksForALocalMCPCwdAndEnvironment(t *testing.T) {
	const baseline = `{}`
	const candidate = `{"mcp":{"servers":{"everything":{"type":"local",` +
		`"command":["npx","-y","@modelcontextprotocol/server-everything"],` +
		`"cwd":".","environment":{"LOG_LEVEL":"info","MCP_API_KEY":"{env:MCP_API_KEY}"}}}}}`
	facts, _ := strictFacts(t, baseline, candidate)
	writePerSlugConfig(t, facts.Paths, baseline)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1)
	require.True(t, findings[0].AlwaysAsk)
	managed := findings[0].Writes[len(findings[0].Writes)-1].ManagedConfig()
	require.NotNil(t, managed)
	require.Len(t, managed.SelectionSettings, 1)
	const detail = "(cwd: .; environment: LOG_LEVEL=info, MCP_API_KEY from {env:MCP_API_KEY})"
	require.Contains(t, managed.SelectionSettings[0].ConsentDescription, detail)
	require.Contains(t, findings[0].Evidence.Summary, detail)
}

func TestStrictWriteBackLocalMCPEnvironmentReferenceNeedsNoSecretDeclaration(t *testing.T) {
	const candidate = `{"mcp":{"servers":{"everything":{"type":"local",` +
		`"command":["echo"],"cwd":".",` +
		`"environment":{"LOG_LEVEL":"info","MCP_API_KEY":"{env:MCP_API_KEY}"}}}}}`
	facts, _ := strictFacts(t, `{}`, candidate)
	writePerSlugConfig(t, facts.Paths, `{}`)

	findings := managedConfigFindings(t, facts)

	require.Len(t, findings, 1)
	managed := findings[0].Writes[len(findings[0].Writes)-1].ManagedConfig()
	require.NotNil(t, managed)
	require.NotContains(t, managed.RequiresEnvVars, "MCP_API_KEY")
	require.NotContains(t, managed.RequiresEnvVars, "LOG_LEVEL")
}

func TestReferencedNamesKeepsEveryReferenceExceptASandboxEnvironmentOne(t *testing.T) {
	t.Parallel()
	policy, ok := transfer.WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	changes := [][]string{
		{"mcp", "servers", "tool", "environment", "MCP_API_KEY"},
		{"provider", "p", "options", "apiKey"},
	}
	written := []*configdecode.TransferValue{
		{Kind: configdecode.TransferString, Scalar: "{env:MCP_API_KEY}"},
		{Kind: configdecode.TransferString, Scalar: "${OTHER_KEY}"},
	}

	require.Equal(t, []string{"OTHER_KEY"}, referencedNames(policy, changes, written))
}

const (
	piSettingsRel        = ".pi/agent/settings.json"
	piModelsRel          = ".pi/agent/models.json"
	piMCPRel             = ".pi/agent/mcp.json"
	piStrictSettingsBase = `{"radiusIntroShown":true,"quietStartup":true}`
	piStrictModelsBase   = `{"providers":{"acme":{"name":"Acme","baseUrl":"https://llm.example.net/v1",` +
		`"apiKey":"sk-acme-key"}}}`
	piStrictMCPBase = `{"mcpServers":{"docs":{"type":"http","url":"https://mcp.example.net/mcp","enabled":false}}}`
)

// piStrictFacts builds the facts of a pi session whose home holds each member
// of candidate it names, started from the unit baseline named in baseline. It
// records every member of the unit as provisioned, so a present-but-changed
// member is not a missing one.
func piStrictFacts(t *testing.T, baseline, candidate map[string]string) (ManagedConfigFacts, *termiotest.Mock) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	home := t.TempDir()
	for rel, content := range candidate {
		writeManagedConfig(t, home, rel, content)
	}
	policy, ok := transfer.WriteBackPolicyFor("pi")
	require.True(t, ok)
	files := make([]transfer.UnitFile, 0, len(baseline))
	members := make([]string, 0, len(baseline))
	for _, member := range policy.UnitFiles() {
		if content, held := baseline[member]; held {
			files = append(files, transfer.UnitFile{Path: member, Content: []byte(content)})
			members = append(members, member)
		}
	}
	effect, refusal := transfer.UnitEffect(policy, files)
	require.Nil(t, refusal)
	fingerprint, err := transfer.FingerprintEffect(policy, effect)
	require.NoError(t, err)
	var changed []string
	for _, member := range members {
		if candidate[member] != "" {
			changed = append(changed, member)
		}
	}
	ui := &termiotest.Mock{}
	return ManagedConfigFacts{
		Paths: configpaths.Get(), Slug: strictSlug, Home: home, Agent: "pi",
		ReadBack: readback.ReadBack{ConfigPaths: members, Changed: changed},
		Logger:   ui, StrictTransfer: true,
		Baseline: fingerprint, BaselineMembers: members,
	}, ui
}

func writePerSlugPiSettings(t *testing.T, paths configpaths.ConfigPaths, content string) {
	t.Helper()
	dir := configpaths.ConfigScope{Kind: configpaths.ScopePerSlugUser, Dir: paths.UserSlugConfigDir(strictSlug)}.
		AgentConfigDir("pi")
	path := filepath.Join(dir, "settings.json")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

func piManagedContent(t *testing.T, findings []Finding) string {
	t.Helper()
	require.Len(t, findings, 1)
	require.Len(t, findings[0].Writes, 1)
	managed := findings[0].Writes[0].ManagedConfig()
	require.NotNil(t, managed)
	require.Equal(t, "settings.json", managed.Name)
	return string(managed.Content)
}

// The uncompared changes of pi's provider and MCP files are named, per file,
// with the save-to-settings warning, and the saved config carries the settings
// change alone.
func TestStrictPiWriteBackSavesAChangedSettingBesideOtherMembers(t *testing.T) {
	facts, ui := piStrictFacts(t, map[string]string{
		piSettingsRel: piStrictSettingsBase, piModelsRel: piStrictModelsBase, piMCPRel: piStrictMCPBase,
	}, map[string]string{
		piSettingsRel: `{"radiusIntroShown":true,"quietStartup":true,"theme":"light"}`,
		piModelsRel:   `{"providers":{"acme":{"name":"Acme2","baseUrl":"https://llm.example.net/v1",` + `"apiKey":"sk-acme-key"}}}`,
		piMCPRel:      `{"mcpServers":{"docs":{"type":"http","url":"https://mcp.example.net/mcp","enabled":true}}}`,
	})
	writePerSlugPiSettings(t, facts.Paths, piStrictSettingsBase)

	findings := managedConfigFindings(t, facts)

	content := piManagedContent(t, findings)
	saved, err := configdecode.Decode(configdecode.FormatJSON, []byte(content))
	require.NoError(t, err)
	require.Equal(t, "light", saved["theme"])
	require.Equal(t, true, saved["quietStartup"])
	require.NotContains(t, content, "Acme2")
	require.NotContains(t, content, "providers")
	require.Equal(t, ScopePerSlugUser, findings[0].Writes[0].Scope)
	require.Equal(t, []string{
		"Did not save 1 changed setting(s) in `.pi/agent/models.json`: only settings in `settings.json` are saved. " +
			"Set them there, or in your agents-sandbox config when it provides that file.",
		"Did not save 1 changed setting(s) in `.pi/agent/mcp.json`: only settings in `settings.json` are saved. " +
			"Set them there, or in your agents-sandbox config when it provides that file.",
	}, ui.WarnCalls, "each changed member is named once, per file, and never a value")
}

// A pi member present and unchanged beside a settings change is no missing
// member: the save reports nothing beside its write, and the per-slug file
// gains nothing of the other members.
func TestStrictPiWriteBackTreatsPresentMembersAsPresent(t *testing.T) {
	facts, ui := piStrictFacts(t, map[string]string{
		piSettingsRel: piStrictSettingsBase, piModelsRel: piStrictModelsBase, piMCPRel: piStrictMCPBase,
	}, map[string]string{
		piSettingsRel: `{"radiusIntroShown":true,"quietStartup":true,"theme":"light"}`,
		piModelsRel:   piStrictModelsBase,
		piMCPRel:      piStrictMCPBase,
	})
	writePerSlugPiSettings(t, facts.Paths, piStrictSettingsBase)

	findings := managedConfigFindings(t, facts)

	saved, err := configdecode.Decode(configdecode.FormatJSON, []byte(piManagedContent(t, findings)))
	require.NoError(t, err)
	require.Equal(t, "light", saved["theme"])
	require.Empty(t, ui.WarnCalls)
}

// A boolean under a credential-shaped key, such as a provider's authHeader, is
// no credential: it must not hide every other `true` and keep a changed
// boolean setting from being saved.
func TestStrictPiWriteBackSavesABooleanBesideAProviderAuthHeader(t *testing.T) {
	const models = `{"providers":{"acme":{"name":"Acme","baseUrl":"https://llm.example.net/v1",` +
		`"authHeader":true,"apiKey":"sk-acme-key"}}}`
	const settings = `{"radiusIntroShown":true,"quietStartup":false,"theme":"dark"}`
	facts, ui := piStrictFacts(t, map[string]string{piSettingsRel: settings, piModelsRel: models},
		map[string]string{
			piSettingsRel: `{"radiusIntroShown":true,"quietStartup":true,"theme":"dark"}`,
			piModelsRel:   models,
		})
	writePerSlugPiSettings(t, facts.Paths, settings)

	findings := managedConfigFindings(t, facts)

	require.Empty(t, ui.WarnCalls)
	saved, err := configdecode.Decode(configdecode.FormatJSON, []byte(piManagedContent(t, findings)))
	require.NoError(t, err)
	require.Equal(t, true, saved["quietStartup"])
}
