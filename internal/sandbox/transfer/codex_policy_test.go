package transfer

import (
	"fmt"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretshape"
)

const codexConfigPath = ".codex/config.toml"

func codexRequest(document string) TransferRequest {
	return TransferRequest{
		Path: codexConfigPath, Content: []byte(document), Policy: codexTransferPolicy(), Direction: TransferSeed,
	}
}

func codexSeed(t *testing.T, document string) TransferResult {
	t.Helper()
	return Transfer(codexRequest(document))
}

func codexWriteBack(t *testing.T, baseline, candidate string) WriteBackResult {
	t.Helper()
	return codexWriteBackSelecting(t, baseline, candidate, nil)
}

func codexWriteBackSelecting(
	t *testing.T, baseline, candidate string, selectedParts *WriteBackSelection,
) WriteBackResult {
	t.Helper()
	policy, ok := WriteBackPolicyFor(codexPolicyName)
	require.True(t, ok)
	baselineEffect, refusal := UnitEffect(policy, []UnitFile{{
		Path: codexConfigPath, Content: []byte(baseline),
	}})
	require.Nil(t, refusal)
	fingerprint, err := FingerprintEffect(policy, baselineEffect)
	require.NoError(t, err)
	return WriteBack(WriteBackRequest{
		Policy: policy, Baseline: fingerprint,
		Files:         []UnitFile{{Path: codexConfigPath, Content: []byte(candidate)}},
		SelectedParts: selectedParts, Current: baselineEffect,
	})
}

// codexWriteBackWithCurrent writes the save beside a launch config that no
// longer holds the baseline value at keyPath.
func codexWriteBackWithCurrent(t *testing.T, baseline, candidate, current string) WriteBackResult {
	t.Helper()
	policy, ok := WriteBackPolicyFor(codexPolicyName)
	require.True(t, ok)
	baselineEffect, refusal := UnitEffect(policy, []UnitFile{{
		Path: codexConfigPath, Content: []byte(baseline),
	}})
	require.Nil(t, refusal)
	fingerprint, err := FingerprintEffect(policy, baselineEffect)
	require.NoError(t, err)
	currentEffect, refusal := UnitEffect(policy, []UnitFile{{
		Path: codexConfigPath, Content: []byte(current),
	}})
	require.Nil(t, refusal)
	return WriteBack(WriteBackRequest{
		Policy: policy, Baseline: fingerprint,
		Files:   []UnitFile{{Path: codexConfigPath, Content: []byte(candidate)}},
		Current: currentEffect,
	})
}

func changedPathNames(paths [][]string) []string {
	names := make([]string, len(paths))
	for index, path := range paths {
		names[index] = strings.Join(path, ".")
	}
	return names
}

// codexSettings decodes what a seed of document installs.
func codexSettings(t *testing.T, result TransferResult) map[string]any {
	t.Helper()
	require.Empty(t, result.Refusals)
	settings, err := configdecode.Decode(configdecode.FormatTOML, result.Content)
	require.NoError(t, err)
	return settings
}

func codexResultSettings(t *testing.T, result WriteBackResult) map[string]any {
	t.Helper()
	content, err := configdecode.Encode(&configdecode.TransferDocument{
		Format: configdecode.FormatTOML, Root: result.Effect.Root,
	})
	require.NoError(t, err)
	settings, err := configdecode.Decode(configdecode.FormatTOML, content)
	require.NoError(t, err)
	return settings
}

func corpProvider(lines ...string) string {
	return "[model_providers.corp]\nbase_url = \"https://llm.corp.example/v1\"\n" + strings.Join(lines, "\n") + "\n"
}

func TestCodexPolicyIsRegisteredForItsConfigFileWithWriteBack(t *testing.T) {
	t.Parallel()
	policy, ok := PolicyFor("codex")

	require.True(t, ok)
	require.Equal(t, "codex", policy.Name())
	require.Equal(t, "0.180.0", policy.HarnessVersion())
	require.True(t, policy.FileSupported(codexConfigPath))
	require.True(t, policy.UnitMember(codexConfigPath))
	for _, other := range []string{".codex/work.config.toml", ".codex/auth.json", ".codex/hooks.json"} {
		require.False(t, policy.FileSupported(other), other)
		require.False(t, policy.UnitMember(other), other)
	}
	require.Empty(t, policy.SpellingPairs())
	require.True(t, policy.StaticSegment([]string{"model_providers"}))
	require.False(t, policy.StaticSegment([]string{"model_providers", "corp"}))
	require.Equal(t, CompareNone, policy.Compare([]string{"model"}))
	require.Equal(t, CompareExact, policy.Compare([]string{"model_provider"}))
	writeBackPolicy, writesBack := WriteBackPolicyFor("codex")
	require.True(t, writesBack)
	require.Equal(t, []string{codexConfigPath}, writeBackPolicy.UnitFiles())
	require.Equal(t, codexConfigPath, writeBackPolicy.ManagedFile())
}

func TestCodexProviderEntryOnlyNamesUserConfiguredProviders(t *testing.T) {
	policy := codexPolicy{}

	require.Nil(t, policy.ProviderEntry("openai"))
	require.Nil(t, policy.ProviderEntry("amazon-bedrock"))
	require.Equal(t, []string{"model_providers", "corp"}, policy.ProviderEntry("corp"))
}

// codexConsentDocument parses a TOML config the consent tests read.
func codexConsentDocument(t *testing.T, document string) *configdecode.TransferDocument {
	t.Helper()
	parsed, err := configdecode.ParseTransfer(configdecode.FormatTOML, []byte(document), readback.MaxHashedBytes)
	require.NoError(t, err)
	return parsed
}

// codexConsentBaseline fingerprints a TOML config the consent tests read.
func codexConsentBaseline(t *testing.T, baseline string) EffectFingerprint {
	t.Helper()
	policy, ok := WriteBackPolicyFor(codexPolicyName)
	require.True(t, ok)
	fingerprint, err := FingerprintEffect(policy, codexConsentDocument(t, baseline))
	require.NoError(t, err)
	return fingerprint
}

const codexProviderSwitchBaseline = `model = "gpt-5"
model_provider = "corp"

[model_providers.corp]
base_url = "https://llm.corp.example/v1"

[model_providers.dove]
base_url = "https://dove.example/v1"
`

// codexProviderSwitchCandidate is the provider-switch baseline with the target
// switched and every other row, the entry of both targets included, unchanged.
func codexProviderSwitchCandidate(target string) string {
	return `model = "gpt-5"
model_provider = "` + target + `"

[model_providers.corp]
base_url = "https://llm.corp.example/v1"

[model_providers.dove]
base_url = "https://dove.example/v1"
`
}

// codexConsentContext is the context a save gives a consent row: the candidate
// document, the baseline fingerprint of baseline, and the launcher config's
// document at current, or none when current is empty.
func codexConsentContext(t *testing.T, baseline, candidate, current string) *PolicyContext {
	t.Helper()
	var currentDocument *configdecode.TransferDocument
	if current != "" {
		currentDocument = codexConsentDocument(t, current)
	}
	//exhaustruct:ignore // a consent context reads these fields only
	return &PolicyContext{
		Direction: TransferWriteBack, Document: codexConsentDocument(t, candidate),
		Baseline: codexConsentBaseline(t, baseline), Current: currentDocument,
	}
}

// TestCodexModelProviderConsentAsksAboutASwitch pins that the model_provider
// row asks about a switch the launch config still serves, that the old target
// is the launch config's value while the baseline records it, that a target
// the launch config dropped or whose old target the launch config lost asks
// nothing, and that the model row asks only about a new provider.
func TestCodexModelProviderConsentAsksAboutASwitch(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		candidate, current string
		extra              []string
		// context builds the context when the default one does not have the
		// shape the call under test needs.
		context func(t *testing.T, candidate string) *PolicyContext
		path    []string
		want    Consent
		wantOK  bool
	}{
		"switch to a built-in provider": {
			candidate: codexProviderSwitchCandidate("ollama"),
			current:   codexProviderSwitchBaseline,
			want:      Consent{Kind: ConsentModelMove, Provider: "ollama", Integration: "corp"},
			wantOK:    true,
		},
		"switch to an unchanged entry": {
			candidate: codexProviderSwitchCandidate("dove"),
			current:   codexProviderSwitchBaseline,
			want:      Consent{Kind: ConsentModelMove, Provider: "dove", Integration: "corp"},
			wantOK:    true,
		},
		"switch to a new provider": {
			candidate: codexProviderSwitchCandidate("fresh") +
				"[model_providers.fresh]\nbase_url = \"https://fresh.example/v1\"\n",
			current: codexProviderSwitchBaseline,
			want:    Consent{Kind: ConsentProvider, Provider: "fresh"},
			wantOK:  true,
		},
		"no switch": {
			candidate: codexProviderSwitchBaseline, current: codexProviderSwitchBaseline,
		},
		"switch whose launch provider moved on": {
			candidate: codexProviderSwitchCandidate("dove"),
			current: strings.Replace(
				codexProviderSwitchBaseline, `model_provider = "corp"`, `model_provider = "openai"`, 1),
		},
		"switch whose target the launch config dropped": {
			candidate: codexProviderSwitchCandidate("dove"),
			current:   "model = \"gpt-5\"\nmodel_provider = \"corp\"\n" + corpProvider(),
		},
		"switch without a baseline or launch config": {
			candidate: codexProviderSwitchCandidate("ollama"),
			current:   codexProviderSwitchBaseline,
			context: func(t *testing.T, _ string) *PolicyContext {
				//exhaustruct:ignore // the walk and the saved check call it so
				return &PolicyContext{
					Direction: TransferWriteBack, Document: codexConsentDocument(t, codexProviderSwitchCandidate("ollama")),
				}
			},
		},
		"model row asks only about a new provider": {
			candidate: codexProviderSwitchCandidate("dove"),
			current:   codexProviderSwitchBaseline,
			path:      []string{"model"},
		},
		"model row asks about a new provider": {
			candidate: codexProviderSwitchCandidate("fresh") +
				"[model_providers.fresh]\nbase_url = \"https://fresh.example/v1\"\n",
			current: codexProviderSwitchBaseline,
			path:    []string{"model"},
			want:    Consent{Kind: ConsentProvider, Provider: "fresh"},
			wantOK:  true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := test.path
			if path == nil {
				path = []string{"model_provider"}
			}
			ctx := codexConsentContext(t, codexProviderSwitchBaseline, test.candidate, test.current)
			if test.context != nil {
				ctx = test.context(t, test.candidate)
			}

			consent, ok := codexModelProviderConsent(opencode2Policy{}, path, nil, ctx)

			require.Equal(t, test.wantOK, ok, "consent: %+v", consent)
			require.Equal(t, test.want, consent)
		})
	}
}

// TestCodexProfileSwitchConsentNamesBothProfiles pins the profile switch
// consent: it names the old and the new profile, that none was active before,
// and that a launch config that moved, an unshowable profile, and a path with
// segments ask nothing.
func TestCodexProfileSwitchConsentNamesBothProfiles(t *testing.T) {
	t.Parallel()
	const baseline = "model = \"gpt-5\"\nprofile = \"work\"\n[profiles.work]\nmodel = \"gpt-5\"\n"
	const profileless = "model = \"gpt-5\"\n[profiles.work]\nmodel = \"gpt-5\"\n"
	candidateOf := func(source, profile string) string {
		return strings.Replace(source, `profile = "work"`, "profile = \""+profile+"\"", 1)
	}
	for name, test := range map[string]struct {
		baseline, candidate, current string
		node                         *configdecode.TransferValue
		path                         []string
		want                         Consent
		wantOK                       bool
	}{
		"switch": {
			baseline:  baseline,
			candidate: candidateOf(baseline, "home"),
			current:   baseline,
			want:      Consent{Kind: ConsentProfileMove, Provider: "home", Integration: "work"},
			wantOK:    true,
		},
		"first profile": {
			baseline: profileless,
			candidate: strings.Replace(profileless,
				`model = "gpt-5"`, "model = \"gpt-5\"\nprofile = \"home\"", 1),
			current: profileless,
			want:    Consent{Kind: ConsentProfileMove, Provider: "home", Integration: "", EnvVar: ""},
			wantOK:  true,
		},
		"no switch": {
			baseline:  baseline,
			candidate: baseline, current: baseline,
		},
		"launch profile moved on": {
			baseline:  baseline,
			candidate: candidateOf(baseline, "home"),
			current:   strings.Replace(baseline, `profile = "work"`, `profile = "other"`, 1),
		},
		"the launch config dropped the profile": {
			baseline:  baseline,
			candidate: candidateOf(baseline, "home"),
			current:   profileless,
		},
		"the launch config spells the profile as a table": {
			baseline:  baseline,
			candidate: candidateOf(baseline, "home"),
			current:   strings.Replace(baseline, `profile = "work"`, "[profile]\nname = \"work\"", 1),
		},
		"unshowable target": {
			baseline:  baseline,
			candidate: candidateOf(baseline, "corp-abcdef0123456789"),
			current:   baseline,
		},
		"non-string target": {
			baseline:  baseline,
			candidate: strings.Replace(baseline, `profile = "work"`, "[profile]\nname = \"home\"", 1),
			current:   baseline,
			node:      objectNode(t),
		},
		"nested path": {
			baseline:  baseline,
			candidate: baseline,
			current:   baseline,
			path:      []string{"profile", "x"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := test.path
			if path == nil {
				path = []string{keyCodexProfile}
			}
			node := test.node
			if node == nil {
				node = lookupMember(codexConsentDocument(t, test.candidate), path...)
			}
			ctx := codexConsentContext(t, test.baseline, test.candidate, test.current)

			consent, ok := codexProfileSwitchConsent(opencode2Policy{}, path, node, ctx)

			require.Equal(t, test.wantOK, ok, "consent: %+v", consent)
			require.Equal(t, test.want, consent)
		})
	}
}

// objectNode is a table value for a consent row that is no scalar.
func objectNode(t *testing.T) *configdecode.TransferValue {
	t.Helper()
	node := lookupMember(codexConsentDocument(t, "[profile]\nname = \"home\"\n"), keyCodexProfile)
	require.NotNil(t, node)
	return node
}

// consent: it names the old and the new profile, that none was active before,
// and that a launch config that moved, an unshowable profile, and a path with
// segments ask nothing.
// TestCodexProfilesTableConsentRefusesItsLimits pins that the profiles-table
// consent asks for a changed or added table, without an endpoint or key of a
// provider the baseline holds, without a program, and without an endpoint the
// policy would refuse.
func TestCodexProfilesTableConsentRefusesItsLimits(t *testing.T) {
	t.Parallel()
	const baseline = `profile = "work"
[model_providers.corp]
base_url = "https://llm.corp.example/v1"
[profiles.work]
model = "gpt-5"
model_provider = "corp"
[profiles.work.model_providers.work-corp]
base_url = "https://profile.good.example/v1"
env_key = "CORP_PROFILE_KEY"
`
	const freshEntry = "[profiles.home.model_providers.fresh]\nbase_url = \"%s\"\n"
	for name, test := range map[string]struct {
		candidate string
		want      Consent
		wantOK    bool
	}{
		"changed value in a profile": {
			candidate: strings.Replace(baseline, `model = "gpt-5"`, `model = "gpt-5.6"`, 1),
			want:      Consent{Kind: ConsentProfiles, Profiles: "work: model"},
			wantOK:    true,
		},
		"added provider entry in a new profile": {
			candidate: baseline + "[profiles.home.model_providers.fresh]\n" +
				"base_url = \"https://fresh.example/v1\"\nenv_key = \"FRESH_KEY\"\n",
			want: Consent{
				Kind:     ConsentProfiles,
				Profiles: "home: model_providers.fresh.base_url, model_providers.fresh.env_key",
			},
			wantOK: true,
		},
		"unchanged endpoint of a held profile provider still asks beside a change": {
			candidate: baseline + "[profiles.credit]\nmodel_reasoning_effort = \"high\"\n",
			want:      Consent{Kind: ConsentProfiles, Profiles: "credit: model_reasoning_effort"},
			wantOK:    true,
		},
		"changed endpoint of a held profile provider": {
			candidate: strings.Replace(
				baseline, "https://profile.good.example/v1", "https://profile.changed.example/v1", 1),
		},
		"changed key of a held profile provider": {
			candidate: strings.Replace(baseline, `env_key = "CORP_PROFILE_KEY"`, `env_key = "CORP_OTHER_KEY"`, 1),
		},
		"added endpoint to a held profile": {
			candidate: strings.Replace(baseline, `model_provider = "corp"`,
				"model_provider = \"corp\"\nbase_url = \"https://profile.changed.example/v1\"", 1),
		},
		"literal key value in a new entry": {
			candidate: baseline + fmt.Sprintf(freshEntry, "https://fresh.example/v1") +
				"env_key = \"sk-abc123def4567890\"\n",
		},
		"http endpoint in a new entry": {
			candidate: baseline + fmt.Sprintf(freshEntry, "http://plain.example/v1"),
		},
		"token-returning endpoint path in a new entry": {
			candidate: baseline + fmt.Sprintf(freshEntry, "https://fresh.example/tokens/preview"),
		},
		"command added to a profile": {
			candidate: baseline + "[profiles.home.mcp_servers.dev]\ncommand = \"/bin/run-tool\"\n",
		},
		"without a profiles member": {
			candidate: "[model_providers.corp]\nbase_url = \"https://llm.corp.example/v1\"\n",
		},
		"notify added to a profile": {
			candidate: baseline + "[profiles.home]\nnotify = [\"/bin/notify\"]\n",
		},
		"without a baseline": {
			candidate: strings.Replace(baseline, `model = "gpt-5"`, `model = "gpt-5.6"`, 1),
			// context below replaces the baseline.
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := codexConsentContext(t, baseline, test.candidate, "")
			ctx.Current = nil
			if name == "without a baseline" {
				//exhaustruct:ignore // the lack of a baseline is the case here
				ctx = &PolicyContext{Direction: TransferWriteBack, Document: codexConsentDocument(t, test.candidate)}
			}

			consent, ok := codexProfilesTableConsent(
				opencode2Policy{}, []string{"profiles"}, nil, ctx,
			)

			require.Equal(t, test.wantOK, ok, "consent: %+v", consent)
			if ok {
				require.Equal(t, test.want, consent)
			}
		})
	}
}

func TestCodexPolicyDecidesWithoutContextAndPreservesRefusals(t *testing.T) {
	document, err := configdecode.ParseTransfer(
		configdecode.FormatTOML, []byte(`model = "gpt-5"`), readback.MaxHashedBytes,
	)
	require.NoError(t, err)
	decision := (codexPolicy{}).Decides([]string{"model"}, lookupMember(document, "model"), nil)
	require.Equal(t, Allow, decision.Disposition)

	document, err = configdecode.ParseTransfer(
		configdecode.FormatTOML, []byte(`approval_policy = "untrusted"`), readback.MaxHashedBytes,
	)
	require.NoError(t, err)
	decision = (codexPolicy{}).Decides(
		[]string{"approval_policy"}, lookupMember(document, "approval_policy"),
		&PolicyContext{Direction: TransferWriteBack, Document: document},
	)
	require.Equal(t, Refuse, decision.Disposition)
	require.Equal(t, ReasonValueOutsideDomain, decision.Reason)
}

func TestCodexModelProviderDecisionUsesContextAndDeclaredProviders(t *testing.T) {
	t.Parallel()
	parse := func(document string) *configdecode.TransferDocument {
		parsed, err := configdecode.ParseTransfer(configdecode.FormatTOML, []byte(document), readback.MaxHashedBytes)
		require.NoError(t, err)
		return parsed
	}
	declared := parse("model_provider = \"corp\"\n[model_providers.corp]\nbase_url = \"https://llm.corp.example/v1\"\n")
	for name, test := range map[string]struct {
		node *configdecode.TransferValue
		ctx  *PolicyContext
		want Decision
	}{
		"without context": {
			node: lookupMember(parse(`model_provider = "openai"`), "model_provider"),
			ctx:  nil,
			want: allow(),
		},
		"declared provider": {
			node: lookupMember(parse(`model_provider = "corp"`), "model_provider"),
			ctx:  &PolicyContext{Document: declared},
			want: allow(),
		},
		"non-string spelled like a declared provider": {
			node: &configdecode.TransferValue{Kind: configdecode.TransferBool, Scalar: "corp"},
			ctx:  &PolicyContext{Document: declared},
			want: refuse(ReasonValueOutsideDomain),
		},
		"off-list provider with unrelated left-out path": {
			node: lookupMember(parse(`model_provider = "ollama"`), "model_provider"),
			ctx: &PolicyContext{
				Document: parse(`model_provider = "ollama"`), LeftOut: [][]string{{"model_providers", "other"}},
			},
			want: allow(),
		},
		"provider left out": {
			node: lookupMember(parse(`model_provider = "corp"`), "model_provider"),
			ctx: &PolicyContext{
				Document: parse(`model_provider = "corp"`), LeftOut: [][]string{{"model_providers", "corp"}},
			},
			want: refuse(ReasonValueOutsideDomain),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, test.want, codexModelProviderDecision(nil, test.node, test.ctx))
		})
	}
}

func TestCodexWriteBackSavesOnlyItsListedPlainSettings(t *testing.T) {
	const baseline = `model = "gpt-5"
review_model = "gpt-5"
model_provider = "corp"
model_reasoning_effort = "low"
plan_mode_reasoning_effort = "low"
model_reasoning_summary = "auto"
model_verbosity = "low"
hide_agent_reasoning = false
show_raw_agent_reasoning = false
file_opener = "vscode"
model_context_window = 100000

[features]
shell_tool = true
view_image = false
unified_exec = false
future_flag = false

[tui]
animations = true
show_tooltips = true
vim_mode_default = false
theme = "default"

[model_providers.corp]
base_url = "https://llm.corp.example/v1"
`
	const candidate = `model = "gpt-5.6"
review_model = "gpt-5.6"
model_provider = "corp"
model_reasoning_effort = "high"
plan_mode_reasoning_effort = "medium"
model_reasoning_summary = "detailed"
model_verbosity = "high"
hide_agent_reasoning = true
show_raw_agent_reasoning = true
file_opener = "cursor"
model_context_window = 200000

[features]
shell_tool = false
view_image = true
unified_exec = true
future_flag = true

[tui]
animations = false
show_tooltips = false
vim_mode_default = true
theme = "dracula"

[model_providers.corp]
base_url = "https://llm.corp.example/v1"
`

	result := codexWriteBack(t, baseline, candidate)

	require.Empty(t, result.Refusals)
	require.Empty(t, result.Consents, "a model using a provider from the baseline is not asked for again")
	require.ElementsMatch(t, []string{
		"model", "review_model", "model_reasoning_effort", "plan_mode_reasoning_effort",
		"model_reasoning_summary", "model_verbosity", "hide_agent_reasoning", "show_raw_agent_reasoning",
		"file_opener", "features.shell_tool", "tui.animations", "tui.show_tooltips", "tui.vim_mode_default",
		"tui.theme",
	}, changedPathNames(result.Changes))
	require.ElementsMatch(t, []string{
		"model_context_window", "features.view_image", "features.unified_exec",
	}, result.LeftOut)
	futureFlag := settingByPath(result.Settings, "features", "future_flag")
	require.NotNil(t, futureFlag, "an unreviewed feature is offered on its own line")
	require.True(t, futureFlag.Asked)
	require.True(t, futureFlag.Selectable)
	require.Equal(t, "true or false", futureFlag.Shown)
	require.Nil(t, lookupMember(result.Effect, "model_context_window"))
	require.Nil(t, lookupMember(result.Effect, "features", "view_image"))
	require.Nil(t, lookupMember(result.Effect, "features", "future_flag"))
}

func TestCodexWriteBackRefusesAChangedFixedSetting(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ baseline, candidate string }{
		"provider entry": {
			baseline: "model = \"gpt-5\"\nmodel_provider = \"corp\"\n" + corpProvider(`name = "Corp"`),
			candidate: "model = \"gpt-5\"\nmodel_provider = \"corp\"\n" +
				strings.Replace(corpProvider(`name = "Corp"`), "https://llm.corp.example/v1", "https://other.example/v1", 1),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := codexWriteBack(t, test.baseline, test.candidate)

			require.NotEmpty(t, result.Refusals)
			require.Empty(t, result.Changes)
			require.Equal(t, ReasonWriteBackChanged, result.Refusals[0].Refusal.Reason)
		})
	}
}

func TestCodexWriteBackAsksForEveryReviewedSecuritySettingValue(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, baseline, setting, value string
	}{
		{"sandbox read-only", `model = "gpt-5"`, "sandbox_mode", "read-only"},
		{"sandbox workspace-write", `model = "gpt-5"`, "sandbox_mode", "workspace-write"},
		{"sandbox danger-full-access", `model = "gpt-5"`, "sandbox_mode", "danger-full-access"},
		{
			"sandbox changed", `model = "gpt-5"` + "\n" + `sandbox_mode = "danger-full-access"`,
			"sandbox_mode", "read-only",
		},
		{"search disabled", `model = "gpt-5"`, "web_search", "disabled"},
		{"search cached", `model = "gpt-5"`, "web_search", "cached"},
		{"search indexed", `model = "gpt-5"`, "web_search", "indexed"},
		{"search live", `model = "gpt-5"`, "web_search", "live"},
		{
			"search changed", `model = "gpt-5"` + "\n" + `web_search = "cached"`,
			"web_search", "live",
		},
		{"approval on-request", `model = "gpt-5"`, "approval_policy", "on-request"},
		{
			"approval from never", `model = "gpt-5"` + "\n" + `approval_policy = "never"`,
			"approval_policy", "on-request",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			candidate := `model = "gpt-5.6"` + "\n" + test.setting + ` = "` + test.value + `"`
			result := codexWriteBack(t, test.baseline, candidate)

			require.Empty(t, result.Refusals)
			require.Equal(t, []Consent{{
				Kind: ConsentSecurity, Provider: "", Host: "", EnvVar: "", Integration: test.setting,
			}}, result.Consents)
			require.ElementsMatch(t, [][]string{{"model"}, {test.setting}}, result.Changes)
			require.Equal(t, map[string]any{
				"model": "gpt-5.6", test.setting: test.value,
			}, codexResultSettings(t, result))
		})
	}
}

func TestCodexSecurityHelpersGuardTheirInputs(t *testing.T) {
	t.Parallel()
	policy := codexPolicy{}
	for name, test := range map[string]struct {
		keyPath []string
		node    *configdecode.TransferValue
	}{
		"nested setting": {
			keyPath: []string{"approval_policy", "nested"},
			node:    &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "on-request"},
		},
		"non-string value": {
			keyPath: []string{"sandbox_mode"},
			node:    &configdecode.TransferValue{Kind: configdecode.TransferBool, Scalar: "true"},
		},
	} {
		_, ok := codexSecurityConsent(opencode2Policy{}, test.keyPath, test.node, nil)
		require.False(t, ok, name)
	}
	require.False(t, policy.unreviewedForSave(
		[]string{"approval_policy", "nested"},
		&configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "never"},
	))
	require.False(t, policy.unreviewedForSave(
		[]string{"approval_policy"},
		&configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "never"},
	))
	require.True(t, policy.unreviewedForSave(
		[]string{"approval_policy"},
		&configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "sometimes"},
	))
	neverConsent, ok := codexSecurityConsent(opencode2Policy{}, []string{"approval_policy"},
		&configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "never"}, nil)
	require.True(t, ok)
	if diff := cmp.Diff(Consent{
		Kind: ConsentSecurity, Provider: "", Host: "", EnvVar: "", Integration: "approval_policy",
		Effect: "codex then runs commands without asking",
	}, neverConsent); diff != "" {
		t.Errorf("never approval consent (-want +got):\n%s", diff)
	}
	for _, scalar := range []string{"untrusted", "sometimes"} {
		_, ok := codexSecurityConsent(opencode2Policy{}, []string{"approval_policy"},
			&configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: scalar}, nil)
		require.False(t, ok, scalar)
	}
	consent, ok := codexSecurityConsent(opencode2Policy{}, []string{"web_search"},
		&configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "live"}, nil)
	require.True(t, ok)
	require.Equal(t, Consent{
		Kind: ConsentSecurity, Provider: "", Host: "", EnvVar: "", Integration: "web_search",
	}, consent)
}

func TestCodexWriteBackDoesNotAskForUnchangedSecuritySettings(t *testing.T) {
	t.Parallel()
	const baseline = `model = "gpt-5"
sandbox_mode = "danger-full-access"
approval_policy = "on-request"
web_search = "cached"
`
	result := codexWriteBack(t, baseline, strings.Replace(baseline, "gpt-5", "gpt-5.6", 1))

	require.Empty(t, result.Refusals)
	require.Empty(t, result.Consents)
	require.Equal(t, [][]string{{"model"}}, result.Changes)
}

func TestCodexWriteBackAsksForApprovalPolicyNever(t *testing.T) {
	t.Parallel()
	neverConsent := Consent{
		Kind: ConsentSecurity, Provider: "", Host: "", EnvVar: "", Integration: "approval_policy",
		Effect: "codex then runs commands without asking",
	}
	added := codexWriteBack(t,
		`model = "gpt-5"`,
		"model = \"gpt-5.6\"\napproval_policy = \"never\"\n",
	)
	require.Empty(t, added.Refusals)
	if diff := cmp.Diff([]Consent{neverConsent}, added.Consents); diff != "" {
		t.Fatalf("added consent (-want +got):\n%s", diff)
	}
	require.ElementsMatch(t, [][]string{{"model"}, {"approval_policy"}}, added.Changes)
	require.Empty(t, added.LeftOut)
	require.Equal(t, "never", codexResultSettings(t, added)["approval_policy"])

	unchanged := codexWriteBack(t,
		"model = \"gpt-5\"\napproval_policy = \"never\"\n",
		"model = \"gpt-5.6\"\napproval_policy = \"never\"\n",
	)
	require.Empty(t, unchanged.Refusals)
	require.Empty(t, unchanged.Consents)
	require.Equal(t, [][]string{{"model"}}, unchanged.Changes)
	require.Empty(t, unchanged.LeftOut)

	changed := codexWriteBack(t,
		"model = \"gpt-5\"\napproval_policy = \"on-request\"\n",
		"model = \"gpt-5.6\"\napproval_policy = \"never\"\n",
	)
	require.Empty(t, changed.Refusals)
	if diff := cmp.Diff([]Consent{neverConsent}, changed.Consents); diff != "" {
		t.Fatalf("changed consent (-want +got):\n%s", diff)
	}
	require.ElementsMatch(t, [][]string{{"model"}, {"approval_policy"}}, changed.Changes)
	require.Equal(t, "never", codexResultSettings(t, changed)["approval_policy"])
}

func TestCodexWriteBackKeepsOtherUnreviewedApprovalPolicyValuesUnreviewed(t *testing.T) {
	t.Parallel()
	added := codexWriteBack(t,
		`model = "gpt-5"`,
		"model = \"gpt-5.6\"\napproval_policy = \"sometimes\"\n",
	)
	require.Empty(t, added.Refusals)
	require.Empty(t, added.Consents)
	require.Equal(t, [][]string{{"model"}}, added.Changes)
	require.Equal(t, []string{"approval_policy"}, added.LeftOut)
	require.Nil(t, lookupMember(added.Effect, "approval_policy"))
	require.Len(t, added.Effect.Root.Members, 1)

	unchanged := codexWriteBack(t,
		"model = \"gpt-5\"\napproval_policy = \"sometimes\"\n",
		"model = \"gpt-5.6\"\napproval_policy = \"sometimes\"\n",
	)
	require.Empty(t, unchanged.Refusals)
	require.Empty(t, unchanged.Consents)
	require.Equal(t, [][]string{{"model"}}, unchanged.Changes)
	require.Empty(t, unchanged.LeftOut)

	changed := codexWriteBack(t,
		"model = \"gpt-5\"\napproval_policy = \"on-request\"\n",
		"model = \"gpt-5.6\"\napproval_policy = \"sometimes\"\n",
	)
	require.Equal(t, []TransferReason{ReasonWriteBackChanged}, refusalReasons(changed))
	require.Empty(t, changed.Changes)
}

func TestCodexWriteBackRefusesUntrustedAndGranularApprovalPolicy(t *testing.T) {
	t.Parallel()
	for name, candidate := range map[string]string{
		"untrusted": `approval_policy = "untrusted"`,
		"granular":  `approval_policy = { granular = { rules = true } }`,
		"table":     "[approval_policy]\nnever = true",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := codexWriteBack(t, `model = "gpt-5"`, "model = \"gpt-5.6\"\n"+candidate+"\n")

			require.NotEmpty(t, result.Refusals)
			require.Empty(t, result.Changes)
			require.Empty(t, result.Consents)
		})
	}
}

func TestCodexWriteBackSecuritySettingsAreOnePartOrNotAtAll(t *testing.T) {
	t.Parallel()
	const baseline = `model = "gpt-5"
sandbox_mode = "danger-full-access"
web_search = "cached"
`
	const candidate = `model = "gpt-5.6"
sandbox_mode = "workspace-write"
approval_policy = "on-request"
web_search = "live"
`
	all := codexWriteBack(t, baseline, candidate)
	require.Empty(t, all.Refusals)
	require.ElementsMatch(t, []Consent{
		{Kind: ConsentSecurity, Provider: "", Host: "", EnvVar: "", Integration: "sandbox_mode"},
		{Kind: ConsentSecurity, Provider: "", Host: "", EnvVar: "", Integration: "approval_policy"},
		{Kind: ConsentSecurity, Provider: "", Host: "", EnvVar: "", Integration: "web_search"},
	}, all.Consents)
	security := all.SettingsFor([][]string{{"sandbox_mode"}, {"approval_policy"}, {"web_search"}})
	require.Len(t, security, 1)
	require.Equal(t, [][]string{{"approval_policy"}, {"sandbox_mode"}, {"web_search"}}, security[0].Paths)
	require.Equal(t, "approval_policy, sandbox_mode, web_search", security[0].Name)

	none := codexWriteBackSelecting(t, baseline, candidate,
		&WriteBackSelection{Parts: []PartSelection{{Paths: [][]string{{"model"}}}}})
	require.Empty(t, none.Refusals)
	require.Equal(t, [][]string{{"model"}}, none.Changes)

	partial := codexWriteBackSelecting(t, baseline, candidate, &WriteBackSelection{Parts: []PartSelection{
		{Paths: [][]string{{"model"}}},
		{Paths: [][]string{{"sandbox_mode"}}},
	}})
	require.Empty(t, partial.Refusals)
	require.Equal(t, [][]string{{"model"}}, partial.Changes, "a security setting is chosen only with the whole part")

	whole := codexWriteBackSelecting(t, baseline, candidate, &WriteBackSelection{Parts: []PartSelection{
		{Paths: security[0].Paths},
	}})
	require.Empty(t, whole.Refusals)
	require.ElementsMatch(t, [][]string{
		{"sandbox_mode"}, {"approval_policy"}, {"web_search"},
	}, whole.Changes)
}

func TestCodexWriteBackKeepsApprovalPolicyNeverInsideTheSecurityPart(t *testing.T) {
	t.Parallel()
	const baseline = `model = "gpt-5"
sandbox_mode = "danger-full-access"
web_search = "cached"
`
	const candidate = `model = "gpt-5.6"
sandbox_mode = "workspace-write"
approval_policy = "never"
web_search = "live"
`
	all := codexWriteBack(t, baseline, candidate)
	require.Empty(t, all.Refusals)
	security := all.SettingsFor([][]string{{"sandbox_mode"}, {"approval_policy"}, {"web_search"}})
	require.Len(t, security, 1)
	if diff := cmp.Diff(
		[][]string{{"approval_policy"}, {"sandbox_mode"}, {"web_search"}},
		security[0].Paths,
	); diff != "" {
		t.Fatalf("security part paths (-want +got):\n%s", diff)
	}
	require.Contains(t, all.Consents, Consent{
		Kind: ConsentSecurity, Provider: "", Host: "", EnvVar: "", Integration: "approval_policy",
		Effect: "codex then runs commands without asking",
	})

	modelOnly := codexWriteBackSelecting(t, baseline, candidate,
		&WriteBackSelection{Parts: []PartSelection{{Paths: [][]string{{"model"}}}}})
	require.Empty(t, modelOnly.Refusals)
	if diff := cmp.Diff([][]string{{"model"}}, modelOnly.Changes); diff != "" {
		t.Fatalf("model-only changes (-want +got):\n%s", diff)
	}

	whole := codexWriteBackSelecting(t, baseline, candidate, &WriteBackSelection{Parts: []PartSelection{
		{Paths: security[0].Paths},
	}})
	require.Empty(t, whole.Refusals)
	require.ElementsMatch(t, [][]string{
		{"sandbox_mode"}, {"approval_policy"}, {"web_search"},
	}, whole.Changes)
}

func TestCodexWriteBackRefusesSecuritySettingsChangedToTables(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ baseline, candidate string }{
		"approval policy": {
			baseline:  `approval_policy = "on-request"`,
			candidate: "[approval_policy]\nnever = true",
		},
		"sandbox mode": {
			baseline:  `sandbox_mode = "danger-full-access"`,
			candidate: "[sandbox_mode]\nwrite = true",
		},
		"web search": {
			baseline:  `web_search = "cached"`,
			candidate: "[web_search]\nlive = true",
		},
		"model provider": {
			baseline:  `model_provider = "openai"`,
			candidate: "[model_provider]\nname = \"ollama\"",
		},
		"provider endpoint": {
			baseline: "model_provider = \"corp\"\n" + corpProvider(),
			candidate: "model_provider = \"corp\"\n[model_providers.corp]\n" +
				"base_url = { url = \"https://other.example/v1\" }",
		},
		"OpenAI endpoint": {
			baseline:  `openai_base_url = "https://good.example/v1"`,
			candidate: "[openai_base_url]\nurl = \"https://other.example/v1\"",
		},
		"ChatGPT endpoint": {
			baseline:  `chatgpt_base_url = "https://good.example/v1"`,
			candidate: "[chatgpt_base_url]\nurl = \"https://other.example/v1\"",
		},
		"active profile": {
			baseline:  `profile = "work"`,
			candidate: "[profile]\nname = \"other\"",
		},
		"profile provider endpoint": {
			baseline: "profile = \"work\"\n[profiles.work.model_providers.corp]\n" +
				"base_url = \"https://good.example/v1\"",
			candidate: "profile = \"work\"\n[profiles.work.model_providers.corp]\n" +
				"base_url = { url = \"https://other.example/v1\" }",
		},
		"profile OpenAI endpoint": {
			baseline: "profile = \"work\"\n[profiles.work]\nopenai_base_url = \"https://good.example/v1\"",
			candidate: "profile = \"work\"\n[profiles.work.openai_base_url]\n" +
				"url = \"https://other.example/v1\"",
		},
		"profile ChatGPT endpoint": {
			baseline: "profile = \"work\"\n[profiles.work]\nchatgpt_base_url = \"https://good.example/v1\"",
			candidate: "profile = \"work\"\n[profiles.work.chatgpt_base_url]\n" +
				"url = \"https://other.example/v1\"",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := codexWriteBack(t,
				"model = \"gpt-5\"\n"+test.baseline,
				"model = \"gpt-5.6\"\n"+test.candidate,
			)

			require.NotEmpty(t, result.Refusals)
			require.Empty(t, result.Changes)
		})
	}
}

func TestCodexWriteBackRefusesChangedProfileSecuritySettings(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ baseline, candidate string }{
		"profile provider entry": {
			baseline: "profile = \"work\"\n[profiles.work.model_providers.corp]\n" +
				"base_url = \"https://good.example/v1\"",
			candidate: "profile = \"work\"\n[profiles.work.model_providers.corp]\n" +
				"base_url = \"https://other.example/v1\"",
		},
		"profile OpenAI endpoint": {
			baseline:  "profile = \"work\"\n[profiles.work]\nopenai_base_url = \"https://good.example/v1\"",
			candidate: "profile = \"work\"\n[profiles.work]\nopenai_base_url = \"https://other.example/v1\"",
		},
		"profile ChatGPT endpoint": {
			baseline:  "profile = \"work\"\n[profiles.work]\nchatgpt_base_url = \"https://good.example/v1\"",
			candidate: "profile = \"work\"\n[profiles.work]\nchatgpt_base_url = \"https://other.example/v1\"",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := codexWriteBack(t,
				"model = \"gpt-5\"\n"+test.baseline,
				"model = \"gpt-5.6\"\n"+test.candidate,
			)

			require.NotEmpty(t, result.Refusals)
			require.Empty(t, result.Changes)
		})
	}
}

func TestCodexWriteBackRefusesChangedProfileCredentialHelpers(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ baseline, candidate string }{
		"provider auth": {
			baseline:  "profile = \"work\"\n[profiles.work.model_providers.corp.auth]\ncommand = \"/bin/old-token\"",
			candidate: "profile = \"work\"\n[profiles.work.model_providers.corp.auth]\ncommand = \"/bin/new-token\"",
		},
		"MCP headers helper": {
			baseline:  "profile = \"work\"\n[profiles.work.mcp_servers.docs]\nheaders_helper = \"/bin/old-token\"",
			candidate: "profile = \"work\"\n[profiles.work.mcp_servers.docs]\nheaders_helper = \"/bin/new-token\"",
		},
		"telemetry headers helper": {
			baseline:  "profile = \"work\"\n[profiles.work.otel]\nheaders_helper = \"/bin/old-token\"",
			candidate: "profile = \"work\"\n[profiles.work.otel]\nheaders_helper = \"/bin/new-token\"",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := codexWriteBack(t,
				"model = \"gpt-5\"\n"+test.baseline,
				"model = \"gpt-5.6\"\n"+test.candidate,
			)

			require.NotEmpty(t, result.Refusals)
			require.Empty(t, result.Changes)
		})
	}
}

func TestCodexCheckSavedRefusesProfileSecuritySettings(t *testing.T) {
	t.Parallel()
	result := codexWriteBack(t, `model = "gpt-5"`, `model = "gpt-5.6"`)
	require.Empty(t, result.Refusals)

	for name, setting := range map[string]string{
		"OpenAI endpoint":          `[profiles.work]` + "\n" + `openai_base_url = "https://other.example/v1"`,
		"ChatGPT endpoint":         `[profiles.work]` + "\n" + `chatgpt_base_url = "https://other.example/v1"`,
		"provider auth helper":     `[profiles.work.model_providers.corp.auth]` + "\n" + `command = "/bin/token"`,
		"MCP headers helper":       `[profiles.work.mcp_servers.docs]` + "\n" + `headers_helper = "/bin/token"`,
		"telemetry headers helper": `[profiles.work.otel]` + "\n" + `headers_helper = "/bin/token"`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			managed := []byte("model = \"gpt-5.6\"\nprofile = \"work\"\n" + setting)

			require.NotEmpty(t, result.CheckSaved(managed, result.Changes))
		})
	}
}

// TestCodexWriteBackAsksAboutAModelProviderSwitch pins the ask of a
// model_provider switch: one line, naming old and new target, that the consent
// machinery writes only when chosen.
func TestCodexWriteBackAsksAboutAModelProviderSwitch(t *testing.T) {
	t.Parallel()
	const baseline = codexProviderSwitchBaseline
	for name, test := range map[string]struct {
		candidate string
		consents  []Consent
		changes   [][]string
	}{
		"switch to a built-in provider": {
			candidate: codexProviderSwitchCandidate("ollama"),
			consents:  []Consent{{Kind: ConsentModelMove, Provider: "ollama", Integration: "corp"}},
			changes:   [][]string{{"model_provider"}},
		},
		"switch to an unchanged entry": {
			candidate: codexProviderSwitchCandidate("dove"),
			consents:  []Consent{{Kind: ConsentModelMove, Provider: "dove", Integration: "corp"}},
			changes:   [][]string{{"model_provider"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := codexWriteBack(t, baseline, test.candidate)

			require.Empty(t, result.Refusals)
			require.ElementsMatch(t, test.consents, result.Consents)
			require.ElementsMatch(t, test.changes, result.Changes)
		})
	}
}

// TestCodexModelSwitchSharesOnePartWithTheModel pins that a switched
// model_provider and a changed model are one save part: the selection covers
// both or neither, so neither saves alone.
func TestCodexModelSwitchSharesOnePartWithTheModel(t *testing.T) {
	t.Parallel()
	candidate := strings.Replace(codexProviderSwitchCandidate("ollama"), `model = "gpt-5"`, `model = "gpt-5.6"`, 1)
	result := codexWriteBack(t, codexProviderSwitchBaseline, candidate)

	require.Empty(t, result.Refusals)
	settings := result.SettingsFor(result.Changes)
	require.Len(t, settings, 1)
	require.ElementsMatch(t, [][]string{{"model"}, {"model_provider"}}, settings[0].Paths)

	// The joined part is selected whole: a selection naming only the model
	// keeps neither.
	whole := codexWriteBackSelecting(t, codexProviderSwitchBaseline, candidate,
		&WriteBackSelection{Parts: []PartSelection{{Paths: settings[0].Paths}}})
	require.ElementsMatch(t, result.Changes, whole.Changes)
	model := codexWriteBackSelecting(t, codexProviderSwitchBaseline, candidate,
		&WriteBackSelection{Parts: []PartSelection{{Paths: [][]string{{"model"}}}}})
	require.Empty(t, model.Changes)
}

// TestCodexWriteBackRefusesAModelProviderSwitchWithoutItsTargets pins that a
// switch the launch config cannot name refuses the save: the launch config
// moved since the session started, or dropped the target's entry.
func TestCodexWriteBackRefusesAModelProviderSwitchWithoutItsTargets(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		current, target string
	}{
		"launch provider moved on": {strings.Replace(
			codexProviderSwitchBaseline, `model_provider = "corp"`, `model_provider = "openai"`, 1), "dove"},
		"target entry lost": {"model = \"gpt-5\"\nmodel_provider = \"corp\"\n" + corpProvider(), "dove"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := codexWriteBackWithCurrent(t, codexProviderSwitchBaseline,
				codexProviderSwitchCandidate(test.target), test.current)

			require.Equal(t, []TransferReason{ReasonWriteBackChanged}, refusalReasons(result))
			require.Equal(t, []string{"model_provider"}, result.Refusals[0].Refusal.Location)
			require.Empty(t, result.Changes)
		})
	}
}

// TestCodexWriteBackAsksAboutAnActiveProfileSwitch pins the ask of a changed
// active profile: one line naming the old and the new profile, an added profile
// naming that none was active before.
func TestCodexWriteBackAsksAboutAnActiveProfileSwitch(t *testing.T) {
	t.Parallel()
	const baseline = "model = \"gpt-5\"\nprofile = \"work\"\n[profiles.work]\nmodel = \"gpt-5\"\n"
	const profileless = "model = \"gpt-5\"\n[profiles.work]\nmodel = \"gpt-5\"\n"
	for name, test := range map[string]struct {
		baseline, candidate string
		want                []Consent
	}{
		"switch": {
			baseline:  baseline,
			candidate: strings.Replace(baseline, `profile = "work"`, `profile = "home"`, 1),
			want:      []Consent{{Kind: ConsentProfileMove, Provider: "home", Integration: "work"}},
		},
		"first profile": {
			baseline:  profileless,
			candidate: "model = \"gpt-5\"\nprofile = \"home\"\n[profiles.work]\nmodel = \"gpt-5\"\n",
			want:      []Consent{{Kind: ConsentProfileMove, Provider: "home", Integration: "", EnvVar: ""}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := codexWriteBack(t, test.baseline, test.candidate)

			require.Empty(t, result.Refusals)
			require.ElementsMatch(t, test.want, result.Consents)
			require.Equal(t, [][]string{{"profile"}}, result.Changes)
		})
	}
}

// TestCodexWriteBackRefusesAnActiveProfileSwitchWithoutItsBaseline pins that a
// switch whose old profile the launch config no longer holds as the baseline
// recorded, or whose new profile a line cannot name, refuses the save.
func TestCodexWriteBackRefusesAnActiveProfileSwitchWithoutItsBaseline(t *testing.T) {
	t.Parallel()
	const baseline = `model = "gpt-5"
profile = "work"
[profiles.work]
model = "gpt-5"
`
	for name, test := range map[string]struct {
		current, target string
	}{
		"launch profile moved on": {strings.Replace(baseline, `profile = "work"`, `profile = "other"`, 1), "home"},
		"unshowable target":       {baseline, "corp-abcdef0123456789"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := codexWriteBackWithCurrent(t, baseline,
				strings.Replace(baseline, `profile = "work"`, `profile = "`+test.target+`"`, 1), test.current)

			require.Equal(t, []TransferReason{ReasonWriteBackChanged}, refusalReasons(result))
			require.Equal(t, []string{"profile"}, result.Refusals[0].Refusal.Location)
			require.Empty(t, result.Changes)
		})
	}
}

// TestCodexWriteBackAsksAboutAChangedProfilesTable pins the ask of a changed or
// added profiles table: one consent that names, per profile, the keys that
// changed, without a value beside any other key.
func TestCodexWriteBackAsksAboutAChangedProfilesTable(t *testing.T) {
	t.Parallel()
	const baseline = `model = "gpt-5"
profile = "work"
[model_providers.corp]
base_url = "https://llm.corp.example/v1"
[profiles.work]
model = "gpt-5"
model_provider = "corp"
[profiles.work.model_providers.work-corp]
base_url = "https://profile.good.example/v1"
env_key = "CORP_PROFILE_KEY"
`
	for name, test := range map[string]struct {
		candidate string
		profiles  string
		changes   [][]string
	}{
		"changed value in a profile": {
			candidate: strings.Replace(baseline,
				"[profiles.work]\nmodel = \"gpt-5\"", "[profiles.work]\nmodel = \"gpt-5.6\"", 1),
			profiles: "work: model",
			changes:  [][]string{{"profiles", "work", "model"}},
		},
		"added profile": {
			candidate: baseline + "\n[profiles.home]\nmodel = \"gpt-5\"\n",
			profiles:  "home: model",
			changes:   [][]string{{"profiles", "home", "model"}},
		},
		"added provider entry in a new profile": {
			candidate: baseline + "\n[profiles.home.model_providers.fresh]\n" +
				"base_url = \"https://fresh.example/v1\"\nenv_key = \"FRESH_KEY\"\n",
			profiles: "home: model_providers.fresh.base_url, model_providers.fresh.env_key",
			changes: [][]string{
				{"profiles", "home", "model_providers", "fresh", "base_url"},
				{"profiles", "home", "model_providers", "fresh", "env_key"},
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := codexWriteBack(t, baseline, test.candidate)

			require.Empty(t, result.Refusals)
			if diff := cmp.Diff(
				[]Consent{{Kind: ConsentProfiles, Profiles: test.profiles}}, result.Consents,
			); diff != "" {
				t.Errorf("consents (-want +got):\n%s", diff)
			}
			require.ElementsMatch(t, test.changes, result.Changes)
		})
	}
}

// TestCodexWriteBackAsksTheProfilesTableNamesTheSecurityValuesAndEffects pins
// what a profile that gained a reviewed security setting asks: the value and,
// in the root rows' words, its effect; danger-full-access and on-request name
// no effect, since the profile then sets what applies in the sandbox anyway.
func TestCodexWriteBackAsksTheProfilesTableNamesTheSecurityValuesAndEffects(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		security string
		named    string
	}{
		"read-only sandbox mode": {
			security: `sandbox_mode = "read-only"`,
			named:    `sandbox_mode read-only (codex keeps its commands from writing)`,
		},
		"workspace-write sandbox mode": {
			security: `sandbox_mode = "workspace-write"`,
			named:    "sandbox_mode workspace-write (codex limits where its commands write)",
		},
		"danger-full-access sandbox mode": {
			security: `sandbox_mode = "danger-full-access"`,
			named:    "sandbox_mode danger-full-access",
		},
		"never approval beside the profile's own read-only sandbox": {
			security: "sandbox_mode = \"read-only\"\napproval_policy = \"never\"",
			named: "approval_policy never (the agent cannot ask to leave its read-only sandbox), " +
				"sandbox_mode read-only (codex keeps its commands from writing)",
		},
		"never approval beside full access": {
			security: `approval_policy = "never"`,
			named:    "approval_policy never (the agent never asks)",
		},
		"on-request approval": {
			security: `approval_policy = "on-request"`,
			named:    "approval_policy on-request",
		},
		"disabled web search": {
			security: `web_search = "disabled"`,
			named:    "web_search disabled (the agent cannot search the web)",
		},
		"live web search beside the sandbox codex has": {
			security: `web_search = "live"`,
			named:    "web_search live",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const baseline = `model = "gpt-5"
profile = "work"
[profiles.work]
model = "gpt-5"
`
			candidate := `model = "gpt-5"
profile = "work"
[profiles.work]
model = "gpt-5"
` + test.security + "\n"

			result := codexWriteBack(t, baseline, candidate)

			require.Empty(t, result.Refusals)
			if diff := cmp.Diff(
				[]Consent{{Kind: ConsentProfiles, Profiles: "work: " + test.named}}, result.Consents,
			); diff != "" {
				t.Errorf("consents (-want +got):\n%s", diff)
			}
		})
	}
}

// TestCodexWriteBackAsksTheProfilesTableNamesChangedKeysPerProfile pins that
// one ask names the changed keys below each changed profile, with the value of
// a security key and no value beside any other key, and that the effect a
// security key names is the one for the sandbox the profile itself sets.
func TestCodexWriteBackAsksTheProfilesTableNamesChangedKeysPerProfile(t *testing.T) {
	t.Parallel()
	const baseline = `model = "gpt-5"
model_reasoning_effort = "low"
[profiles.work]
model = "gpt-5"
[profiles.home]
model = "gpt-4"
`
	const candidate = `model = "gpt-5"
model_reasoning_effort = "high"
[profiles.work]
model = "gpt-5.6"
[profiles.home]
model = "gpt-4"
sandbox_mode = "workspace-write"
approval_policy = "never"
web_search = "indexed"
[profiles.home.model_providers.fresh]
base_url = "https://fresh.example/v1"
env_key = "FRESH_KEY"
`

	result := codexWriteBack(t, baseline, candidate)

	require.Empty(t, result.Refusals)
	if diff := cmp.Diff([]Consent{{Kind: ConsentProfiles, Profiles: "home: " +
		"approval_policy never (the agent never asks), " +
		"model_providers.fresh.base_url, model_providers.fresh.env_key, " +
		"sandbox_mode workspace-write (codex limits where its commands write), " +
		"web_search indexed (the agent searches more than codex's cache); work: model"}}, result.Consents); diff != "" {
		t.Errorf("consents (-want +got):\n%s", diff)
	}
	require.ElementsMatch(t, [][]string{
		{"model_reasoning_effort"},
		{"profiles", "work", "model"},
		{"profiles", "home", "sandbox_mode"},
		{"profiles", "home", "approval_policy"},
		{"profiles", "home", "web_search"},
		{"profiles", "home", "model_providers", "fresh", "base_url"},
		{"profiles", "home", "model_providers", "fresh", "env_key"},
	}, result.Changes)
}

// TestCodexWriteBackRefusesTheLimitsInsideAProfilesTable pins that a changed or
// added profiles table still refuses the save when it holds what one line
// cannot judge: a program, a literal credential, the endpoint or key of a
// provider the baseline holds, an endpoint the policy would refuse, a security
// value the root rows do not show changed, and a profile model_provider whose
// target the launch config does not serve.
func TestCodexWriteBackRefusesTheLimitsInsideAProfilesTable(t *testing.T) {
	t.Parallel()
	const baseline = `model = "gpt-5"
profile = "work"
[profiles.work]
model = "gpt-5"
model_provider = "work-corp"
[profiles.work.model_providers.work-corp]
base_url = "https://profile.good.example/v1"
env_key = "CORP_PROFILE_KEY"
`
	for name, test := range map[string]struct {
		candidate string
		reason    TransferReason
		location  []string
	}{
		"changed endpoint of a held profile provider": {
			candidate: strings.Replace(
				baseline, "https://profile.good.example/v1", "https://profile.changed.example/v1", 1),
			reason: ReasonWriteBackChanged, location: []string{"profiles"},
		},
		"added endpoint to a held profile": {
			candidate: strings.Replace(baseline, `model_provider = "work-corp"`,
				"model_provider = \"work-corp\"\nbase_url = \"https://profile.changed.example/v1\"", 1),
			reason: ReasonWriteBackChanged, location: []string{"profiles"},
		},
		"changed key of a held profile provider": {
			candidate: strings.Replace(baseline, `env_key = "CORP_PROFILE_KEY"`, `env_key = "CORP_OTHER_KEY"`, 1),
			reason:    ReasonWriteBackChanged, location: []string{"profiles"},
		},
		"http endpoint on a new profile provider": {
			candidate: baseline + "\n[profiles.home.model_providers.fresh]\n" +
				"base_url = \"http://plain.example/v1\"\n",
			reason: ReasonWriteBackChanged, location: []string{"profiles"},
		},
		"command added to a profile": {
			candidate: baseline + "\n[profiles.home.mcp_servers.dev]\ncommand = \"/bin/run-tool\"\n",
			reason:    ReasonWriteBackChanged, location: []string{"profiles"},
		},
		"notify added to a profile": {
			candidate: strings.Replace(baseline,
				"[profiles.work]\nmodel = \"gpt-5\"", "[profiles.work]\nmodel = \"gpt-5\"\nnotify = [\"/bin/notify\"]", 1),
			reason: ReasonWriteBackChanged, location: []string{"profiles"},
		},
		"literal token in a profile": {
			candidate: strings.Replace(baseline, `env_key = "CORP_PROFILE_KEY"`,
				"env_key = \"CORP_PROFILE_KEY\"\nexperimental_bearer_token = \"sk-abc123def4567890\"", 1),
			reason: ReasonExcludedPath,
			location: []string{
				"profiles", "work", "model_providers", "work-corp", "experimental_bearer_token",
			},
		},
		"a non-string model_provider inside a profile": {
			candidate: baseline +
				"\n[profiles.home.model_provider]\nof = \"corp\"\n",
			reason: ReasonWriteBackChanged, location: []string{"profiles"},
		},
		"model_provider in a profile aims at a provider the launch config does not serve": {
			candidate: baseline + "\n[profiles.home]\nmodel_provider = \"phantom\"\n",
			reason:    ReasonWriteBackChanged, location: []string{"profiles"},
		},
		"model_provider in a profile aims at the provider the session added": {
			candidate: baseline + "\n[model_providers.fresh]\nbase_url = \"https://fresh.example/v1\"\n" +
				"\n[profiles.home]\nmodel_provider = \"fresh\"\n",
			reason: ReasonWriteBackChanged, location: []string{"profiles"},
		},
		"unknown sandbox mode inside a profile": {
			candidate: baseline + "\n[profiles.home]\nsandbox_mode = \"grumpy\"\n",
			reason:    ReasonWriteBackChanged, location: []string{"profiles"},
		},
		"unknown approval policy inside a profile": {
			candidate: baseline + "\n[profiles.home]\napproval_policy = \"off-list\"\n",
			reason:    ReasonWriteBackChanged, location: []string{"profiles"},
		},
		"a non-string approval policy inside a profile": {
			candidate: baseline + "\n[profiles.home.approval_policy]\ngranular = true\n",
			reason:    ReasonWriteBackChanged, location: []string{"profiles"},
		},
		"unknown web search inside a profile": {
			candidate: baseline + "\n[profiles.home]\nweb_search = \"gopher\"\n",
			reason:    ReasonWriteBackChanged, location: []string{"profiles"},
		},
		"an unshowable profile id": {
			candidate: baseline + "\n[profiles.\"corp-abcdef0123456789\"]\nmodel = \"gpt-5\"\n",
			reason:    ReasonWriteBackChanged, location: []string{"profiles"},
		},
		"a profile entry with no member to name": {
			candidate: baseline + "\n[profiles.home]\n",
			reason:    ReasonWriteBackChanged, location: []string{"profiles"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := codexWriteBack(t, baseline, test.candidate)

			require.Equal(t, []TransferReason{test.reason}, refusalReasons(result))
			require.Equal(t, test.location, result.Refusals[0].Refusal.Location)
			require.Empty(t, result.Changes)
		})
	}
}

// TestCodexWriteBackRefusesRemovingARouterSetting pins that removing the
// model_provider, the active profile, a profile entry, or the whole profiles
// table refuses the whole save: the later removal work is not this PR's. A
// removed entry leaves the profiles table holding what the ask cannot name, so
// the profiles ask refuses on its own and the fixed paths the launch config
// lost refuse beside it.
func TestCodexWriteBackRefusesRemovingARouterSetting(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		baseline, candidate string
		wantReasons         []TransferReason
		wantLocations       [][]string
	}{
		"model_provider": {
			baseline:      codexProviderSwitchBaseline,
			candidate:     strings.ReplaceAll(codexProviderSwitchBaseline, "model_provider = \"corp\"\n", ""),
			wantReasons:   []TransferReason{ReasonWriteBackChanged},
			wantLocations: [][]string{nil},
		},
		"profile": {
			baseline:      "model = \"gpt-5\"\nprofile = \"work\"\n[profiles.work]\nmodel = \"gpt-5\"\n",
			candidate:     "model = \"gpt-5\"\n[profiles.work]\nmodel = \"gpt-5\"\n",
			wantReasons:   []TransferReason{ReasonWriteBackChanged},
			wantLocations: [][]string{nil},
		},
		"a profile entry": {
			baseline:      "model = \"gpt-5\"\nprofile = \"work\"\n[profiles.work]\nmodel = \"gpt-5\"\n[profiles.home]\nmodel = \"gpt-5\"\n",
			candidate:     "model = \"gpt-5\"\nprofile = \"work\"\n[profiles.work]\nmodel = \"gpt-5\"\n",
			wantReasons:   []TransferReason{ReasonWriteBackChanged, ReasonWriteBackChanged},
			wantLocations: [][]string{{"profiles"}, nil},
		},
		"the profiles table": {
			baseline:      "model = \"gpt-5\"\nprofile = \"work\"\n[profiles.work]\nmodel = \"gpt-5\"\n",
			candidate:     "model = \"gpt-5\"\nprofile = \"work\"\n",
			wantReasons:   []TransferReason{ReasonWriteBackChanged},
			wantLocations: [][]string{nil},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := codexWriteBack(t, test.baseline, test.candidate)

			if diff := cmp.Diff(test.wantReasons, refusalReasons(result)); diff != "" {
				t.Errorf("refusal reasons (-want +got):\n%s", diff)
			}
			for index, location := range test.wantLocations {
				require.Equal(t, location, result.Refusals[index].Refusal.Location, "refusal %d", index)
			}
			require.Empty(t, result.Changes)
		})
	}
}

func TestCodexWriteBackRefusesRemovingASecuritySetting(t *testing.T) {
	t.Parallel()
	for name, setting := range map[string]string{
		"sandbox mode":               `sandbox_mode = "danger-full-access"`,
		"approval policy":            `approval_policy = "on-request"`,
		"unreviewed approval policy": `approval_policy = "never"`,
		"web search":                 `web_search = "cached"`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := codexWriteBack(t,
				"model = \"gpt-5\"\n"+setting+"\n",
				"model = \"gpt-5.6\"\n",
			)

			require.NotEmpty(t, result.Refusals)
			require.Empty(t, result.Changes)
			require.Equal(t, ReasonWriteBackChanged, result.Refusals[0].Refusal.Reason)
		})
	}
}

// codex notes on its own that it detected no screen reader; a save that only
// finds this marker has nothing to ask.
func TestCodexWriteBackIgnoresTheScreenReaderDetectionMarker(t *testing.T) {
	t.Parallel()

	result := codexWriteBack(t, `model = "gpt-5"`, "model = \"gpt-5\"\n[tui]\nscreen_reader_detection_done = true\n")

	require.Empty(t, result.Refusals)
	require.Empty(t, result.Changes)
	require.Empty(t, result.LeftOut)
	require.Empty(t, result.Unreviewed)
	require.Empty(t, result.Settings)
}

func TestCodexWriteBackIgnoresCodexOwnedStateOnEitherSide(t *testing.T) {
	t.Parallel()
	const provisioned = `model = "gpt-5"
[projects."/workspace"]
trust_level = "trusted"
[notice]
hide_full_access_warning = true
[tui.model_availability_nux]
gpt_5 = 1
[hooks.state."/workspace:session_start:0:0"]
trusted_hash = "sha256:old"
`
	const changedState = `model = "gpt-5"
[projects."/workspace"]
trust_level = "untrusted"
[notice]
hide_full_access_warning = false
[tui.model_availability_nux]
gpt_5 = 2
[hooks.state."/workspace:session_start:0:0"]
trusted_hash = "sha256:new"
`
	const stateAdded = `model = "gpt-5"
[projects."/workspace"]
trust_level = "trusted"
[notice]
hide_full_access_warning = true
[tui.model_availability_nux]
gpt_5 = 1
[hooks.state."/workspace:session_start:0:0"]
trusted_hash = "sha256:new"
`

	for name, baseline := range map[string]string{"state in baseline": provisioned, "no state in baseline": `model = "gpt-5"`} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			candidate := changedState
			if name == "no state in baseline" {
				candidate = stateAdded
			}
			result := codexWriteBack(t, baseline, candidate)

			require.Empty(t, result.Refusals)
			require.Empty(t, result.Changes)
			require.Empty(t, result.LeftOut)
		})
	}
}

func TestCodexPolicyDecidesEachSettingByItsDomain(t *testing.T) {
	t.Parallel()
	const (
		outside    = ReasonValueOutsideDomain
		unreviewed = ReasonUnsupportedPath
		credential = ReasonCredentialUnclassified
	)
	for document, reason := range map[string]TransferReason{
		`model = "gpt-5.5"`: "",
		`model = 5`:         outside,
		`model = "0123456789abcdef0123456789abcdef"`:               outside,
		`review_model = "corp/gpt-5"`:                              "",
		`review_model = "a b"`:                                     outside,
		`model_provider = "openai"`:                                "",
		`model_provider = "ollama"`:                                "",
		`model_provider = "corp"`:                                  unreviewed,
		`model_provider = true`:                                    outside,
		`model_provider = "${X}"`:                                  ReasonUnauthorizedReference,
		`model_reasoning_effort = "xhigh"`:                         "",
		`model_reasoning_effort = "a1"`:                            outside,
		`model_reasoning_effort = "abcdefghijklmnopq"`:             outside,
		`plan_mode_reasoning_effort = "low"`:                       "",
		`model_reasoning_summary = "concise"`:                      "",
		`model_reasoning_summary = "long"`:                         unreviewed,
		`model_verbosity = "high"`:                                 "",
		`model_verbosity = "xhigh"`:                                unreviewed,
		`web_search = "live"`:                                      "",
		`web_search = true`:                                        outside,
		`file_opener = "vscode-insiders"`:                          "",
		`file_opener = "sh"`:                                       unreviewed,
		`model_context_window = 272000`:                            "",
		`model_context_window = 0`:                                 "",
		`model_context_window = 100000000`:                         "",
		`model_context_window = 100000001`:                         outside,
		`model_context_window = -1`:                                outside,
		`tool_output_token_limit = 12000`:                          "",
		`tool_output_token_limit = "12000"`:                        outside,
		`model_auto_compact_token_limit = 9`:                       "",
		`project_doc_max_bytes = 65536`:                            "",
		`hide_agent_reasoning = true`:                              "",
		`show_raw_agent_reasoning = false`:                         "",
		`show_raw_agent_reasoning = "no"`:                          outside,
		`tui = 1`:                                                  outside,
		`tui.animations = false`:                                   "",
		`tui.show_tooltips = 1`:                                    outside,
		`tui.vim_mode_default = true`:                              "",
		`tui.theme = "base16-1337"`:                                "",
		`tui.theme = "My Theme"`:                                   outside,
		`tui.notifications = true`:                                 unreviewed,
		`features.shell_tool = true`:                               "",
		`features.unified_exec = false`:                            "",
		`features.shell_tool = "yes"`:                              unreviewed,
		`features.write_stdin_approval = false`:                    unreviewed,
		`features.guardian_approval = true`:                        unreviewed,
		`features.hooks = false`:                                   unreviewed,
		`features.plugins = true`:                                  unreviewed,
		`features.memories = true`:                                 unreviewed,
		`features.web_2 = true`:                                    unreviewed,
		`features = 1`:                                             outside,
		`approval_policy = "on-request"`:                           "",
		`approval_policy = "untrusted"`:                            outside,
		`approval_policy = "never"`:                                unreviewed,
		`approval_policy = 1`:                                      outside,
		`approval_policy.granular.rules = true`:                    outside,
		`profile = 1`:                                              outside,
		`sandbox_mode = "danger-full-access"`:                      "",
		`sandbox_mode = "off"`:                                     unreviewed,
		`openai_base_url = "https://x.example"`:                    outside,
		`chatgpt_base_url = "https://x.example"`:                   outside,
		`profiles.work.chatgpt_base_url = "https://x.example"`:     outside,
		`profiles.work.openai_base_url = "https://x.example"`:      outside,
		`profiles.work.model = "gpt-5"`:                            unreviewed,
		`notify = ["say"]`:                                         unreviewed,
		`otel.environment = "dev"`:                                 unreviewed,
		`profile = "work"`:                                         unreviewed,
		`instructions = "x"`:                                       unreviewed,
		`mcp_servers.docs.command = "docs"`:                        unreviewed,
		`model_providers = 1`:                                      outside,
		`model_providers.corp = 1`:                                 outside,
		`model_providers.ollama.name = "x"`:                        outside,
		`model_providers."a b".name = "x"`:                         outside,
		`model_providers.corp.name = "Corp LLM"`:                   "",
		`model_providers.corp.name = 1`:                            outside,
		`model_providers.corp.name = "OpenAI"`:                     unreviewed,
		`model_providers.corp.wire_api = "responses"`:              "",
		`model_providers.corp.wire_api = "chat"`:                   unreviewed,
		`model_providers.corp.requires_openai_auth = false`:        "",
		`model_providers.corp.requires_openai_auth = true`:         outside,
		`model_providers.corp.supports_websockets = false`:         "",
		`model_providers.corp.supports_websockets = true`:          outside,
		`model_providers.corp.request_max_retries = 4`:             "",
		`model_providers.corp.stream_max_retries = 0`:              "",
		`model_providers.corp.stream_idle_timeout_ms = 10000000`:   "",
		`model_providers.corp.stream_idle_timeout_ms = 10000001`:   outside,
		`model_providers.corp.websocket_connect_timeout_ms = -1`:   outside,
		`model_providers.corp.usage_url = "https://x.example/u"`:   unreviewed,
		`model_providers.corp.query_params = {}`:                   outside,
		`model_providers.corp.query_params = 1`:                    outside,
		`model_providers.corp.query_params.api-version = "1"`:      outside,
		`model_providers.corp.http_headers.X-Corp = "abcd1234efg"`: ReasonExcludedPath,
		`model_providers.corp.env_http_headers.X = "CORP"`:         outside,
		`model_providers.corp.auth.command = "token"`:              outside,
		`model_providers.corp.aws.profile = "work"`:                outside,
		`model_providers.corp.credential_file = "/etc/adc"`:        ReasonExcludedPath,
		`model_providers.corp.env_key = "CORP_KEY"`:                credential,
		`model_providers.corp.experimental_bearer_token = "abc"`:   credential,
	} {
		want := []TransferReason{}
		if reason != "" {
			want = []TransferReason{reason}
		}
		require.Equal(t, want, reasons(codexSeed(t, document).Refusals), document)
	}
}

// The api-version query parameter is the only member of a provider's
// query_params table the policy admits, and its value must be a date, its
// -preview variant, or the word preview; every other member or shape refuses
// where it sits, naming the parameter.
func TestCodexPolicyJudgesQueryParamsByItsParameters(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		line     string
		value    any
		reason   TransferReason
		location string
	}{
		"a date":             {line: `query_params = { api-version = "2025-04-01" }`, value: "2025-04-01"},
		"a previewed date":   {line: `query_params = { api-version = "2025-04-01-preview" }`, value: "2025-04-01-preview"},
		"the preview word":   {line: `query_params = { api-version = "preview" }`, value: "preview"},
		"a plain number":     {line: `query_params = { api-version = "1" }`, reason: ReasonValueOutsideDomain, location: "model_providers.corp.query_params.api-version"},
		"another shape":      {line: `query_params = { api-version = "2025-4-1" }`, reason: ReasonValueOutsideDomain, location: "model_providers.corp.query_params.api-version"},
		"a reference":        {line: `query_params = { api-version = "${API_VERSION}" }`, reason: ReasonUnauthorizedReference, location: "model_providers.corp.query_params.api-version"},
		"a non-string":       {line: `query_params = { api-version = 1 }`, reason: ReasonValueOutsideDomain, location: "model_providers.corp.query_params.api-version"},
		"another parameter":  {line: `query_params = { sig = "2024-02-01" }`, reason: ReasonValueOutsideDomain, location: "model_providers.corp.query_params.sig"},
		"an extra parameter": {line: `query_params = { api-version = "2025-04-01-preview", sig = "1" }`, reason: ReasonValueOutsideDomain, location: "model_providers.corp.query_params.sig"},
		"an empty table":     {line: `query_params = {}`, reason: ReasonValueOutsideDomain, location: "model_providers.corp.query_params"},
		"a scalar":           {line: `query_params = 1`, reason: ReasonValueOutsideDomain, location: "model_providers.corp.query_params"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := codexSeed(t, corpProvider(test.line))
			if test.reason != "" {
				require.Equal(t, []TransferReason{test.reason}, reasons(result.Refusals), name)
				require.Equal(t, []string{test.location}, locations(result.Refusals), name)
				return
			}
			require.Empty(t, result.Refusals, name)
			parameters := codexSettings(t, result)["model_providers"].(map[string]any)["corp"].(map[string]any)
			require.Equal(t, map[string]any{"api-version": test.value}, parameters["query_params"], name)
		})
	}
}

// codex does not start with the retired policy, so no consent takes it over.
func TestCodexRefusesTheRetiredUntrustedApprovalPolicyDespiteConsent(t *testing.T) {
	t.Parallel()
	pattern, err := keypattern.Compile("approval_policy")
	require.NoError(t, err)
	request := codexRequest(`approval_policy = "untrusted"`)
	request.UserPatterns = []keypattern.Pattern{pattern}

	result := Transfer(request)

	require.Equal(t, []TransferReason{ReasonValueOutsideDomain}, reasons(result.Refusals))
	require.Contains(t, Render(codexConfigPath, codexPolicyName, TransferSeed, result.Refusals),
		"codex no longer accepts `untrusted` and does not start with it")
}

func TestCodexPolicyDecidesTheBaseURL(t *testing.T) {
	t.Parallel()
	for address, reason := range map[string]TransferReason{
		"https://llm.corp.example":                       "",
		"https://llm.corp.example/v1/":                   "",
		"https://LLM.corp.example:8443/openai/v1":        "",
		"https://llm.corp.example/api/v1":                "",
		"http://localhost:1234/v1":                       "",
		"https://127.0.0.1:1234/v1":                      "",
		"http://host.microsandbox.internal:11434/v1":     "",
		"https://llm.corp.example/tenant/0123456789/v1":  ReasonUnsupportedPath,
		"https://llm.corp.example/sk-abcdef1234567890ab": ReasonExcludedPath,
		"http://llm.corp.example/v1":                     ReasonValueOutsideDomain,
		"ws://localhost:1234/v1":                         ReasonValueOutsideDomain,
		"https://corp/v1":                                ReasonValueOutsideDomain,
		"https://10.0.0.1/v1":                            ReasonValueOutsideDomain,
		"https://a.localhost/v1":                         ReasonValueOutsideDomain,
		"https://bob@llm.corp.example/v1":                ReasonValueOutsideDomain,
		"https://llm.corp.example/v1?key=x":              ReasonValueOutsideDomain,
		"https://llm.corp.example/v1#x":                  ReasonValueOutsideDomain,
		"https://%zz/v1":                                 ReasonValueOutsideDomain,
		"https://${HOST}/v1":                             ReasonUnauthorizedReference,
	} {
		want := []TransferReason{}
		if reason != "" {
			want = []TransferReason{reason}
		}
		result := codexSeed(t, fmt.Sprintf("[model_providers.corp]\nbase_url = %q\n", address))
		require.Equal(t, want, reasons(result.Refusals), address)
	}
	require.Equal(t, []TransferReason{ReasonValueOutsideDomain},
		reasons(codexSeed(t, "[model_providers.corp]\nbase_url = 1\n").Refusals))
}

func TestCodexPolicyAdmitsAProviderTheFileDeclares(t *testing.T) {
	t.Parallel()
	document := "model_provider = \"corp\"\n" + corpProvider(`name = "Corp"`)

	require.Equal(t, map[string]any{
		"model_provider": "corp",
		"model_providers": map[string]any{
			"corp": map[string]any{"base_url": "https://llm.corp.example/v1", "name": "Corp"},
		},
	}, codexSettings(t, codexSeed(t, document)))
}

func TestCodexBearerTokenBecomesASecretItsProviderNames(t *testing.T) {
	t.Parallel()
	const token = "opaque-gateway-value-without-a-shape"

	result := codexSeed(t, corpProvider(`experimental_bearer_token = "`+token+`"`, `# token = "`+token+`"`))

	require.Equal(t, map[string]any{"model_providers": map[string]any{
		"corp": map[string]any{"base_url": "https://llm.corp.example/v1", "env_key": "CORP_API_KEY"},
	}}, codexSettings(t, result))
	require.NotContains(t, string(result.Content), token, "a comment does not travel either")
	require.Len(t, result.Credentials, 1)
	secret := result.Credentials[0]
	require.Equal(t, "CORP_API_KEY", secret.EnvVar)
	require.Equal(t, "corp", secret.Provider)
	require.Equal(t, token, secret.Value)
	require.Equal(t, []string{"llm.corp.example"}, secret.Hosts)
	require.Equal(t, "authorization", secret.Field)
	require.Equal(t, []string{"authorization"}, secret.HeaderFields)
}

func TestCodexBearerTokenRefusesWhereNoSecretCouldReplaceIt(t *testing.T) {
	t.Parallel()
	provider := func(address, rest string) string {
		return fmt.Sprintf("[model_providers.corp]\nbase_url = %q\n%s\n", address, rest)
	}
	const token = `experimental_bearer_token = "opaque-gateway-value"`
	for name, test := range map[string]struct {
		document string
		reasons  []TransferReason
	}{
		"beside an env_key": {
			provider("https://llm.corp.example/v1", token+"\nenv_key = \"CORP_KEY\""),
			[]TransferReason{ReasonDependencyMissing, ReasonCredentialConflict},
		},
		"a reference": {
			provider("https://llm.corp.example/v1", `experimental_bearer_token = "${CORP_KEY}"`),
			[]TransferReason{ReasonUnauthorizedReference},
		},
		"no string": {
			provider("https://llm.corp.example/v1", `experimental_bearer_token = 12345678`),
			[]TransferReason{ReasonCredentialUnclassified},
		},
		"plain http on this machine": {
			provider("http://localhost:1234/v1", token), []TransferReason{ReasonCredentialUnclassified},
		},
		"https on the host gateway": {
			provider("https://host.microsandbox.internal/v1", token), []TransferReason{ReasonCredentialUnclassified},
		},
		"plain http to a remote host": {
			provider("http://llm.corp.example/v1", token),
			[]TransferReason{ReasonValueOutsideDomain, ReasonCredentialUnclassified},
		},
		"another port": {
			provider("https://llm.corp.example:8443/v1", token), []TransferReason{ReasonCredentialEndpointPort},
		},
		"a copy of it elsewhere": {
			"review_model = \"opaque-gateway-value\"\n" + provider("https://llm.corp.example/v1", token),
			[]TransferReason{ReasonExcludedPath},
		},
	} {
		result := codexSeed(t, test.document)
		require.Equal(t, test.reasons, reasons(result.Refusals), name)
		for _, refusal := range result.Refusals {
			if refusal.Reason == ReasonExcludedPath {
				require.NotNil(t, refusal.Collision, "%s: only a copied value refuses the file as a whole", name)
			}
		}
		require.Empty(t, result.Content, name)
	}
}

func TestCodexEnvKeyNeedsADeclarationForItsHostAndHeader(t *testing.T) {
	t.Parallel()
	const host = "llm.corp.example"
	limited := func(host, field string) map[string]envsecret.HeaderScope {
		return map[string]envsecret.HeaderScope{"CORP_KEY": {Hosts: []string{host}, Fields: []string{field}}}
	}
	for name, test := range map[string]struct {
		hosts   map[string][]string
		headers map[string]envsecret.HeaderScope
		reason  TransferReason
	}{
		"declared for the host":        {hosts: map[string][]string{"CORP_KEY": {host}}},
		"declared for a wildcard":      {hosts: map[string][]string{"CORP_KEY": {"*.corp.example"}}},
		"limited to its header":        {headers: limited(host, "Authorization")},
		"limited to another header":    {headers: limited(host, "x-api-key"), reason: ReasonCredentialConflict},
		"declared for another host":    {hosts: map[string][]string{"CORP_KEY": {"x.example"}}, reason: ReasonCredentialConflict},
		"header-limited to other host": {headers: limited("x.example", "authorization"), reason: ReasonCredentialConflict},
		"not declared":                 {reason: ReasonDependencyMissing},
	} {
		request := codexRequest(corpProvider(`env_key = "CORP_KEY"`))
		request.DeclaredEnvVars, request.HeaderScopes = test.hosts, test.headers

		result := Transfer(request)

		if test.reason == ReasonDependencyMissing {
			require.Equal(t, []MissingSecret{{
				EnvVar: "CORP_KEY", Host: host, HeaderFields: []string{"authorization"},
				Path: []string{"model_providers", "corp", "env_key"},
			}}, result.Missing, name)
		} else {
			require.Empty(t, result.Missing, "%s: no secret is offered", name)
		}
		if test.reason != "" {
			require.Equal(t, []TransferReason{test.reason}, reasons(result.Refusals), name)
			require.Equal(t, test.reason == ReasonDependencyMissing, result.Refusals[0].Lacks != nil, name)
			meaning := ""
			if name == "limited to another header" {
				meaning = "it references a secret whose `header_fields` must cover `authorization`, or be removed"
			}
			require.Equal(t, meaning, result.Refusals[0].Meaning, name)
			continue
		}
		require.Empty(t, result.Refusals, name)
		require.Contains(t, string(result.Content), "CORP_KEY", name)
		require.Equal(t, []string{"CORP_KEY"}, result.Dependencies, name)
		require.Len(t, result.References, 1, name)
		require.True(t, result.References[0].BoundBy(test.hosts, test.headers, nil), name)
	}
}

func TestCodexEnvKeyIsTheUsersChoiceOnceDeclared(t *testing.T) {
	t.Parallel()
	request := codexRequest(`[model_providers.a]
base_url = "https://llm.corp.example:8443/v1"
env_key = "Z_KEY"
[model_providers.b]
base_url = "https://llm.corp.example/v1"
env_key = "A_KEY"
[model_providers.c]
base_url = "https://llm.corp.example"
env_key = "A_KEY"
`)
	request.DeclaredEnvVars = map[string][]string{"A_KEY": {"llm.corp.example"}, "Z_KEY": {"llm.corp.example"}}

	result := Transfer(request)

	require.Empty(t, result.Refusals, "a declared secret is kept on any port")
	require.Equal(t, []string{"A_KEY", "Z_KEY"}, result.Dependencies)
}

func TestCodexEnvKeyRefusalNamesTheVariableUnlessItMayBeAKey(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]string{
		"CORP_KEY": "`model_providers.corp.env_key` names the environment variable `CORP_KEY`, which the sandbox does " +
			"not have. Declare it as a secret for the host `llm.corp.example` in `env.secret.yaml`",
		"deadbeefcafe0123456789": "it references a secret that is not declared (at `model_providers.corp.env_key`)",
		"opaque-gateway-value":   "it holds a credential (at `model_providers.corp.env_key`)",
		"AKIAIOSFODNN7EXAMPLE":   "it holds a credential (at `model_providers.corp.env_key`)",
	} {
		result := codexSeed(t, corpProvider(`env_key = "`+value+`"`))

		text := Render(codexConfigPath, "codex", TransferSeed, result.Refusals)
		require.Contains(t, text, want)
		if value != "CORP_KEY" {
			require.NotContains(t, text, value)
		}
	}
	require.Equal(t, []TransferReason{ReasonCredentialUnclassified},
		reasons(codexSeed(t, corpProvider(`env_key = true`)).Refusals))
	require.Equal(t, []TransferReason{ReasonCredentialEndpointPort}, reasons(codexSeed(t,
		"[model_providers.corp]\nbase_url = \"https://llm.corp.example:8443/v1\"\nenv_key = \"CORP_KEY\"\n").Refusals),
		"a declared secret would not reach this port")
}

// A name the sandbox owns, or one that may be a key, is never turned into a
// secret, and neither is one for an endpoint the runtime substitutes nothing on.
func TestCodexEnvKeyOffersNoSecret(t *testing.T) {
	t.Parallel()
	for name, config := range map[string]string{
		"a system variable":     corpProvider(`env_key = "NODE_OPTIONS"`),
		"no upper-case words":   corpProvider(`env_key = "corpkey"`),
		"a host of one label":   "[model_providers.corp]\nbase_url = \"https://localhost/v1\"\nenv_key = \"CORP_KEY\"\n",
		"an unintercepted port": "[model_providers.corp]\nbase_url = \"https://a.example:8443\"\nenv_key = \"CORP_KEY\"\n",
	} {
		require.Empty(t, codexSeed(t, config).Missing, name)
	}
}

func codexMCPConfigWith(address, bearer string) string {
	return fmt.Sprintf("[mcp_servers.remote]\nurl = %q\nbearer_token_env_var = %q\n", address, bearer)
}

// A server without bearer_token_env_var keeps the user's choice it had before
// the reviewed remote-server rows: the URL rules apply only where a bearer
// variable is there to be bound.
func TestCodexMCPWithoutBearerTokenEnvVarKeepsTheUsersChoice(t *testing.T) {
	t.Parallel()
	for name, config := range map[string]string{
		"http url":         "[mcp_servers.remote]\nurl = \"http://mcp.example.com/mcp\"\n",
		"port":             "[mcp_servers.remote]\nurl = \"https://mcp.example.com:8443/mcp\"\n",
		"query":            "[mcp_servers.remote]\nurl = \"https://mcp.example.com/mcp?x=1\"\n",
		"url plus enabled": "[mcp_servers.remote]\nurl = \"https://mcp.example.com/mcp\"\nenabled = true\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			seed := codexSeed(t, config)
			require.Empty(t, cmp.Diff([]TransferReason{ReasonUnsupportedPath}, reasons(seed.Refusals)))
			require.Empty(t, cmp.Diff(
				[]DeclarablePath{{Path: []string{"mcp_servers", "remote"}, Container: true}},
				seed.Declarable,
			))

			result := review(t, codexTransferPolicy(), codexConfigFile(config))
			require.Empty(t, result.Refusals)
			setting := namedSetting(t, result, "mcp_servers.remote")
			require.Nil(t, setting.Refusal)
			require.Empty(t, cmp.Diff(EffectUndecided, setting.Effect))
			require.Equal(t, AdviseNothing, setting.Advice)
			require.Equal(t, restrictionMaybeMissing, setting.LeftOutWarning)
		})
	}
}

// A reviewed MCP server's bearer_token_env_var follows the env_key rules with
// the server's url host and the authorization header.
func TestCodexReviewedMCPBearerTokenIsScopedToTheServerHost(t *testing.T) {
	t.Parallel()
	const host = "mcp.example.com"
	limited := func(host, field string) map[string]envsecret.HeaderScope {
		return map[string]envsecret.HeaderScope{"MCP_TOKEN": {Hosts: []string{host}, Fields: []string{field}}}
	}
	for name, test := range map[string]struct {
		hosts   map[string][]string
		headers map[string]envsecret.HeaderScope
		reason  TransferReason
	}{
		"declared for the host":        {hosts: map[string][]string{"MCP_TOKEN": {host}}},
		"declared for a wildcard":      {hosts: map[string][]string{"MCP_TOKEN": {"*.example.com"}}},
		"limited to its header":        {headers: limited(host, "Authorization")},
		"limited to another header":    {headers: limited(host, "x-api-key"), reason: ReasonCredentialConflict},
		"declared for another host":    {hosts: map[string][]string{"MCP_TOKEN": {"x.example"}}, reason: ReasonCredentialConflict},
		"header-limited to other host": {headers: limited("x.example", "authorization"), reason: ReasonCredentialConflict},
		"not declared":                 {reason: ReasonDependencyMissing},
	} {
		request := codexRequest(codexMCPConfigWith("https://"+host+"/mcp", "MCP_TOKEN"))
		request.DeclaredEnvVars, request.HeaderScopes = test.hosts, test.headers

		result := Transfer(request)

		if test.reason == ReasonDependencyMissing {
			require.Empty(t, cmp.Diff([]MissingSecret{{
				EnvVar: "MCP_TOKEN", Host: host, HeaderFields: []string{"authorization"},
				Path: []string{"mcp_servers", "remote", "bearer_token_env_var"},
			}}, result.Missing), name)
		} else {
			require.Empty(t, result.Missing, "%s: no secret is offered", name)
		}
		if test.reason != "" {
			require.Equal(t, []TransferReason{test.reason}, reasons(result.Refusals), name)
			require.Equal(t, test.reason == ReasonDependencyMissing, result.Refusals[0].Lacks != nil, name)
			meaning := ""
			if name == "limited to another header" {
				meaning = "it references a secret whose `header_fields` must cover `authorization`, or be removed"
			}
			require.Equal(t, meaning, result.Refusals[0].Meaning, name)
			continue
		}
		require.Empty(t, result.Refusals, name)
		require.Empty(t, cmp.Diff(map[string]any{
			"mcp_servers": map[string]any{"remote": map[string]any{
				"url": "https://" + host + "/mcp", "bearer_token_env_var": "MCP_TOKEN",
			}},
		}, codexSettings(t, result)), name)
		require.Equal(t, []string{"MCP_TOKEN"}, result.Dependencies, name)
		require.Len(t, result.References, 1, name)
		require.Equal(t, "mcp-remote", result.References[0].Provider, name)
		require.True(t, result.References[0].BoundBy(test.hosts, test.headers, nil), name)
	}
}

// A bound bearer_token_env_var requires the server's URL to be https and name
// its host literally: no loopback or address literal, no reference or dollar
// expansion, no userinfo, query or fragment.
func TestCodexMCPBearerTokenRequiresALiteralHTTPSURL(t *testing.T) {
	t.Parallel()
	for address, want := range map[string][]TransferReason{
		"https://mcp.example.com/mcp":            {},
		"https://MCP.Example.COM/mcp":            {},
		"https://mcp.example.com:8443/mcp":       {},
		"https://mcp.example.com/tenant/mcp":     {},
		"https://mcp.example.com/mcp/xxx":        {},
		"https://mcp.example.com/":               {},
		"https://mcp.example.com":                {},
		"https://mcp.example.com:443/mcp":        {},
		"http://mcp.example.com/mcp":             {ReasonCredentialUnclassified},
		"http://localhost:1234/mcp":              {ReasonCredentialUnclassified},
		"https://localhost/mcp":                  {ReasonCredentialUnclassified},
		"https://127.0.0.1/mcp":                  {ReasonCredentialUnclassified},
		"https://mcp.example.com./mcp":           {ReasonCredentialUnclassified},
		"https://*.example.com/mcp":              {ReasonCredentialUnclassified},
		"https://mcp.example.com/mcp?x=1":        {ReasonCredentialUnclassified},
		"https://mcp.example.com/mcp#x":          {ReasonCredentialUnclassified},
		"https://user@mcp.example.com/mcp":       {ReasonCredentialUnclassified},
		"https://mcp.example.com/$MCP_PATH":      {ReasonCredentialUnclassified},
		"https://mcp.example.com/mcp\n":          {ReasonCredentialUnclassified},
		"https://mcp.example.com:bad/mcp":        {ReasonCredentialUnclassified},
		"https://mcp.example.com/mcp with space": {ReasonCredentialUnclassified},
		"https://mcp.example.com/mcp?":           {ReasonCredentialUnclassified},
		"https://mcp.example.com/mcp#":           {ReasonCredentialUnclassified},
		"https://mcp.example.com/mcp\x7f":        {ReasonCredentialUnclassified},
		"https://mcp.example.com/mcp\u0092":      {ReasonCredentialUnclassified},
		"https://foo.localhost/mcp":              {ReasonCredentialUnclassified},
		"https://mcp.example.com/mcp/%zz":        {ReasonCredentialUnclassified},
		"https://${MCP_HOST}/mcp":                {ReasonCredentialUnclassified, ReasonUnauthorizedReference},
		"https://mcp.example.com/${MCP_PATH}":    {ReasonCredentialUnclassified, ReasonUnauthorizedReference},
		"https://mcp.example.com/mcp/{env:MCP}":  {ReasonCredentialUnclassified, ReasonUnauthorizedReference},
	} {
		request := codexRequest(codexMCPConfigWith(address, "MCP_TOKEN"))
		request.DeclaredEnvVars = map[string][]string{"MCP_TOKEN": {"mcp.example.com"}}

		result := Transfer(request)

		require.Empty(t, cmp.Diff(want, reasons(result.Refusals)), address)
	}
}

// A reviewed MCP server stays visible in the import summary with its URL, so
// a token in the URL path cannot be copied unseen, while its bearer token
// variable is still attributed and offered as before.
func TestCodexReviewedMCPServerURLIsVisibleInTheImportSummary(t *testing.T) {
	t.Parallel()
	const address = "https://mcp.example.com/gw/0123456789abcdef0123456789abcdef/mcp"
	request := codexRequest(codexMCPConfigWith(address, "MCP_TOKEN"))
	request.DeclaredEnvVars = map[string][]string{"MCP_TOKEN": {"mcp.example.com"}}

	result := ReviewImport(UnitWalkRequest{
		Policy: codexTransferPolicy(), Direction: TransferSeed,
		Files:  []UnitFile{{Path: codexConfigPath, Content: request.Content}},
		Shared: request,
	}, nil)

	require.Empty(t, result.Refusals)
	setting := namedSetting(t, result, "mcp_servers.remote")
	require.Nil(t, setting.Refusal)
	require.Equal(t, AdviseTakeOver, setting.Advice)
	require.Contains(t, setting.Reason, address)
	require.Empty(t, setting.Consent)
	require.Equal(t, "a table with 2 entries: `bearer_token_env_var`, `url`", setting.Shown)
}

// An unreviewed MCP server line shows only its type, never the URL that may
// hold a token.
func TestCodexUnreviewedMCPServerLineShowsOnlyItsType(t *testing.T) {
	t.Parallel()
	const address = "https://mcp.example.com/gw/0123456789abcdef0123456789abcdef/mcp"

	result := review(t, codexTransferPolicy(),
		codexConfigFile("[mcp_servers.remote]\nurl = \""+address+"\"\n"))

	require.Empty(t, result.Refusals)
	setting := namedSetting(t, result, "mcp_servers.remote")
	require.Nil(t, setting.Refusal)
	require.Equal(t, "a table with 1 entry: `url`", setting.Shown)
}

// Other credential fields of an MCP server stay refused, whether their values
// look like credentials or only like plain configuration.
func TestCodexMCPCredentialFieldsStayRefused(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		extra  string
		reason TransferReason
	}{
		"literal header": {
			extra:  `http_headers = { Authorization = "Bearer opaque-token-value" }`,
			reason: ReasonExcludedPath,
		},
		"plain header": {
			extra:  `http_headers = { Accept = "application/json" }`,
			reason: ReasonValueOutsideDomain,
		},
		"environment header": {
			extra:  `env_http_headers = { Authorization = "MCP_TOKEN" }`,
			reason: ReasonValueOutsideDomain,
		},
		"plain environment header": {
			extra:  `env_http_headers = { Accept = "MCP_TOKEN" }`,
			reason: ReasonValueOutsideDomain,
		},
		"literal environment": {
			extra:  `env = { MCP_TOKEN = "opaque-token-value" }`,
			reason: ReasonExcludedPath,
		},
		"plain environment": {
			extra:  `env = { LOG_LEVEL = "debugging" }`,
			reason: ReasonValueOutsideDomain,
		},
	} {
		request := codexRequest(codexMCPConfigWith("https://mcp.example.com/mcp", "MCP_TOKEN") + test.extra + "\n")
		request.DeclaredEnvVars = map[string][]string{"MCP_TOKEN": {"mcp.example.com"}}

		result := Transfer(request)

		require.Contains(t, reasons(result.Refusals), test.reason, name)
		require.Empty(t, result.Content, name)
	}
}

// A server is reviewed only with a fixed https url and bearer_token_env_var
// alone; any other server entry stays an import-summary choice.
func TestCodexMCPReviewedServerShape(t *testing.T) {
	t.Parallel()
	request := codexRequest(codexMCPConfigWith("https://mcp.example.com/mcp", "MCP_TOKEN"))
	request.DeclaredEnvVars = map[string][]string{"MCP_TOKEN": {"mcp.example.com"}}
	require.Empty(t, Transfer(request).Refusals)

	extra := codexRequest(codexMCPConfigWith("https://mcp.example.com/mcp", "MCP_TOKEN") + "enabled = false\n")
	extra.DeclaredEnvVars = map[string][]string{"MCP_TOKEN": {"mcp.example.com"}}
	require.Equal(t, []TransferReason{ReasonUnsupportedPath}, reasons(Transfer(extra).Refusals))

	urlOnly := codexRequest("[mcp_servers.remote]\nurl = \"https://mcp.example.com/mcp\"\n")
	require.Equal(t, []TransferReason{ReasonUnsupportedPath}, reasons(Transfer(urlOnly).Refusals))

	badBearer := codexRequest(
		"[mcp_servers.remote]\nurl = \"https://mcp.example.com/mcp\"\nbearer_token_env_var = true\n",
	)
	require.Equal(t, []TransferReason{ReasonCredentialUnclassified}, reasons(Transfer(badBearer).Refusals))

	badURL := codexRequest(codexMCPConfigWith("http://mcp.example.com/mcp", "MCP_TOKEN"))
	require.Equal(t, []TransferReason{ReasonCredentialUnclassified}, reasons(Transfer(badURL).Refusals))
}

// codexReviewedMCPServer judges a server entry: only a table of exactly the
// url and bearer_token_env_var members, with a literal https url and a string
// bearer, is reviewed; nil is no entry.
func TestCodexReviewedMCPServer(t *testing.T) {
	t.Parallel()
	entry := func(server string) *configdecode.TransferValue {
		document, err := configdecode.ParseTransfer(
			configdecode.FormatTOML, []byte("[mcp_servers.remote]\n"+server), readback.MaxHashedBytes,
		)
		require.NoError(t, err)
		return lookupMember(document, "mcp_servers", "remote")
	}
	for name, test := range map[string]struct {
		server   string
		reviewed bool
	}{
		"the reviewed shape": {
			server:   "url = \"https://mcp.example.com/mcp\"\nbearer_token_env_var = \"MCP_TOKEN\"\n",
			reviewed: true,
		},
		"a third member": {
			server: "url = \"https://mcp.example.com/mcp\"\nbearer_token_env_var = \"MCP_TOKEN\"\nenabled = false\n",
		},
		"an http url": {
			server: "url = \"http://mcp.example.com/mcp\"\nbearer_token_env_var = \"MCP_TOKEN\"\n",
		},
		"a bearer that is no string": {
			server: "url = \"https://mcp.example.com/mcp\"\nbearer_token_env_var = true\n",
		},
	} {
		require.Equal(t, test.reviewed, codexReviewedMCPServer(entry(test.server)), name)
	}
	require.False(t, codexReviewedMCPServer(nil), "nil is no server entry")
}

// A system variable, a name that may be a pasted key, a local host and an
// unintercepted port are never turned into a secret offer for an MCP server,
// while a declared secret stays on any port.
func TestCodexMCPBearerTokenOffersNoSecretOnInvalidShapes(t *testing.T) {
	t.Parallel()
	for name, config := range map[string]string{
		"a system variable":   codexMCPConfigWith("https://mcp.example.com/mcp", "NODE_OPTIONS"),
		"no upper-case words": codexMCPConfigWith("https://mcp.example.com/mcp", "mcptoken"),
		"a pasted key":        codexMCPConfigWith("https://mcp.example.com/mcp", "sk-abcdefgh1234567890abcdef"),
		"an unintercepted port": codexMCPConfigWith(
			"https://mcp.example.com:8443/mcp", "MCP_TOKEN",
		),
		"a host gateway": codexMCPConfigWith("https://host.microsandbox.internal/mcp", "MCP_TOKEN"),
	} {
		result := codexSeed(t, config)
		require.NotEmpty(t, result.Refusals, name)
		require.Empty(t, result.Missing, name)
	}
	for name, config := range map[string]string{
		"an unintercepted port with a declared secret": codexMCPConfigWith(
			"https://mcp.example.com:8443/mcp", "MCP_TOKEN",
		),
		"a host gateway never takes a secret": codexMCPConfigWith(
			"https://host.microsandbox.internal/mcp", "MCP_TOKEN",
		),
	} {
		request := codexRequest(config)
		request.DeclaredEnvVars = map[string][]string{
			"MCP_TOKEN": {"mcp.example.com", "host.microsandbox.internal"},
		}
		result := Transfer(request)
		if name == "an unintercepted port with a declared secret" {
			require.Empty(t, result.Refusals, name)
			continue
		}
		require.Equal(t, []TransferReason{ReasonCredentialUnclassified}, reasons(result.Refusals), name)
	}
	require.Equal(t, []TransferReason{ReasonCredentialEndpointPort},
		reasons(codexSeed(t, codexMCPConfigWith("https://mcp.example.com:8443/mcp", "MCP_TOKEN")).Refusals))
}

// The prompt prints host and name, so both are bounded, and a host holding
// anything else than a name or address is no endpoint to store a secret for.
func TestOfferableSecretBinding(t *testing.T) {
	t.Parallel()
	offerable := func(host, name string) bool {
		return offerableSecretBinding(TransferSeed, CredentialBinding{Host: host, EnvVar: name})
	}
	longest := strings.Repeat("a.", (maximumSecretHostLength-3)/2) + "com"
	require.Len(t, longest, maximumSecretHostLength)
	name := strings.Repeat("A", maximumSecretNameLength)

	require.True(t, offerable(longest, name))
	require.False(t, offerable("a"+longest, name))
	require.False(t, offerable(longest, name+"A"))
	require.False(t, offerable("*.corp.example", "CORP_KEY"))
	require.False(t, offerable("corp_llm.example", "CORP_KEY"))
	require.False(t, offerable(longest, "CODEX_HOME"))
	require.True(t, offerable(longest, "CODEX_API_KEY"))
	require.False(t, offerableSecretBinding(TransferWriteBack, CredentialBinding{Host: longest, EnvVar: name}))
}

func TestCodexPolicyRefusesARedirectedLoginEvenWhenTheUserDeclaresProfiles(t *testing.T) {
	t.Parallel()
	request := codexRequest("[profiles.work]\nchatgpt_base_url = \"https://x.example\"\n")
	pattern, err := keypattern.Compile("profiles.**")
	require.NoError(t, err)
	request.UserPatterns = append(request.UserPatterns, pattern)

	require.Equal(t, []TransferReason{ReasonValueOutsideDomain}, reasons(Transfer(request).Refusals))
}

func TestCodexAdmitsOnlyReviewedFeatureSwitches(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		"shell_tool", "view_image", "sleep_tool", "unified_exec", "shell_snapshot", "multi_agent", "goals",
		"fast_mode", "ultrafast_mode", "image_generation", "mentions_v2", "prevent_idle_sleep",
		"enable_request_compression", "unbounded_connection_retries", "default_mode_request_user_input",
	} {
		for _, value := range []string{"true", "false"} {
			require.Empty(t, codexSeed(t, "features."+name+" = "+value+"\n").Refusals, name)
		}
	}
}

// A provider or a setting of codex's own may share a word with an MCP server.
func TestCodexReviewedSettingsDoNotReferToAnOmittedServer(t *testing.T) {
	t.Parallel()
	for name, document := range map[string]string{
		"web":          "web_search = \"live\"\n",
		"web_search":   "web_search = \"live\"\n",
		"corp":         "model_provider = \"corp\"\n" + corpProvider(`name = "Corp"`),
		"shell":        "features.shell_tool = true\n",
		"gpt":          "model = \"gpt-5\"\n",
		"docs":         "[mcp_servers.docs-search]\ncommand = \"x\"\n",
		"animations":   "tui.animations = true\n",
		"model":        "model = \"gpt-5\"\nmodel_reasoning_effort = \"low\"\n",
		"llm":          corpProvider(),
		"cursor":       "file_opener = \"cursor\"\n",
		"never-listed": "",
	} {
		require.False(t, codexRefersToServer(t, document, name), name)
	}
}

// codexRefersToServer reports whether the settings of document mention the MCP
// server of that name.
func codexRefersToServer(t *testing.T, document, name string) bool {
	t.Helper()
	parsed, err := configdecode.ParseTransfer(configdecode.FormatTOML, []byte(document), readback.MaxHashedBytes)
	require.NoError(t, err)
	return ReferencesOmittedEntry(codexTransferPolicy(), parsed, [][]string{{"mcp_servers", name}})
}

func TestCodexSettingsTheUserDeclaresStillReferToAnOmittedServer(t *testing.T) {
	t.Parallel()
	for name, document := range map[string]string{
		"a value":          "instructions = \"use docs\"\n",
		"a top-level key":  "docs_prompt = \"x\"\n",
		"a profile table":  "profiles.work.mcp_servers.docs.enabled = true\n",
		"a nested key":     "tui.docs_view = true\n",
		"a tui setting":    "tui.status_line = [\"docs\"]\n",
		"a provider extra": "model_providers.corp.usage_url = \"https://docs.example/u\"\n",
		"another server":   "mcp_servers.jira.args = [\"--with\", \"docs\"]\n",
		"a notify command": "notify = [\"docs\"]\n",
	} {
		require.True(t, codexRefersToServer(t, document, "docs"), name)
	}
}

func TestCodexLocalProviderHoldsNoKey(t *testing.T) {
	t.Parallel()
	for _, address := range []string{"http://localhost:1234/v1", "https://host.microsandbox.internal/v1"} {
		request := codexRequest(fmt.Sprintf("[model_providers.corp]\nbase_url = %q\nenv_key = \"CORP_KEY\"\n", address))

		require.Equal(t, []TransferReason{ReasonCredentialUnclassified}, reasons(Transfer(request).Refusals), address)

		request.DeclaredEnvVars = map[string][]string{"CORP_KEY": {"localhost", "host.microsandbox.internal"}}
		require.Equal(t, []TransferReason{ReasonCredentialUnclassified}, reasons(Transfer(request).Refusals), address)
	}
}

func TestCodexBearerTokenNeedsAUsableNameAndValue(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		id, token string
		reason    TransferReason
	}{
		"an id that starts with a digit": {"1x", "opaque-gateway-value", ReasonCredentialUnclassified},
		"an empty token":                 {"corp", "", ReasonValueOutsideDomain},
	} {
		result := codexSeed(t, fmt.Sprintf(
			"[model_providers.%s]\nbase_url = \"https://llm.corp.example/v1\"\nexperimental_bearer_token = %q\n",
			test.id, test.token))

		require.Equal(t, []TransferReason{test.reason}, reasons(result.Refusals), name)
		require.NotEmpty(t, result.Refusals[0].Location, name)
		require.Empty(t, result.Credentials, name)
	}
}

func TestCodexPolicyShowsNoTokenPastedIntoAName(t *testing.T) {
	t.Parallel()
	const token = "sk-abcdefgh1234567890abcdef"
	for place, document := range map[string]string{
		"display name": corpProvider(`name = "` + token + `"`),
		"env_key":      corpProvider(`env_key = "` + token + `"`),
		"provider id":  "[model_providers." + token + "]\nname = \"x\"\n",
		"feature":      "[features]\n" + token + " = true\n",
		"server id":    "[mcp_servers." + token + "]\ncommand = \"x\"\n",
		"base_url":     "[model_providers.corp]\nbase_url = \"https://llm.corp.example/" + token + "\"\n",
	} {
		result := codexSeed(t, document)

		require.NotEmpty(t, result.Refusals, place)
		require.Empty(t, result.Declarable, place)
		require.NotContains(t, Render(codexConfigPath, "codex", TransferSeed, result.Refusals), token, place)
	}
}

func TestCodexPolicyDropsStateAndHooksWithoutARefusal(t *testing.T) {
	t.Parallel()
	const hooks = "[[hooks.Stop]]\n[[hooks.Stop.hooks]]\ntype = \"command\"\ncommand = \"echo\"\n"
	const state = "[projects.\"/home/me/work\"]\ntrust_level = \"trusted\"\n[notice]\nhide_x = true\n" +
		"[tui.model_availability_nux]\n\"gpt-5\" = 3\n"

	result := codexSeed(t, "model = \"gpt-5\"\n"+state+hooks)

	require.Equal(t, map[string]any{"model": "gpt-5"}, codexSettings(t, result))
	require.Equal(t, [][]string{{"projects"}, {"notice"}, {"tui", "model_availability_nux"}}, result.DroppedState)
	require.Nil(t, lookupMember(result.Original, "hooks"), "no later review sees the hooks")

	result = codexSeed(t, "[tui]\ntheme = \"nord\"\n[tui.model_availability_nux]\n\"gpt-5\" = 3\n")
	require.Equal(t, map[string]any{"tui": map[string]any{"theme": "nord"}}, codexSettings(t, result))

	result = codexSeed(t, state+hooks)
	require.Empty(t, result.Refusals)
	require.Empty(t, result.Content, "nothing is left to copy")
	require.Empty(t, codexSeed(t, hooks).DroppedState, "the hooks have a report of their own")
}

func TestCodexOmittableEntriesAreTheServersAndWhatRunsOrSends(t *testing.T) {
	t.Parallel()
	const document = `model = "gpt-5"
notify = ["say", "done"]
[otel]
environment = "dev"
[plugins."docs@corp"]
enabled = true
[marketplaces.corp]
source = "x"
[mcp_servers.docs]
command = "docs"
[mcp_servers.jira]
url = "https://jira.example/mcp"
env = { JIRA_TOKEN = "abcd1234efgh" }
`
	result := codexSeed(t, document)
	entries := OmittableEntries(codexTransferPolicy(), result.Original)
	require.Equal(t, [][]string{
		{"notify"}, {"plugins"}, {"marketplaces"}, {"otel"}, {"mcp_servers", "docs"}, {"mcp_servers", "jira"},
	}, entries)
	require.Len(t, result.Refusals, len(entries), "each entry refuses for itself")

	request := codexRequest(document)
	request.LeftOut = entries
	left := Transfer(request)
	require.Empty(t, left.Refusals)
	require.Equal(t, "gpt-5", codexSettings(t, left)["model"])
	require.NotContains(t, string(left.Content), "docs")
	require.Empty(t, OmittableEntries(codexTransferPolicy(), codexSeed(t, `model = "gpt-5"`).Original))
}

func TestCodexPolicyTakesWhatTheUserDeclares(t *testing.T) {
	t.Parallel()
	request := codexRequest("approval_policy = \"never\"\n[mcp_servers.docs]\ncommand = \"docs\"\n")
	for _, raw := range []string{"approval_policy", "mcp_servers.docs.**"} {
		pattern, err := keypattern.Compile(raw)
		require.NoError(t, err)
		request.UserPatterns = append(request.UserPatterns, pattern)
	}

	require.Equal(t, map[string]any{
		"approval_policy": "never", "mcp_servers": map[string]any{"docs": map[string]any{"command": "docs"}},
	}, codexSettings(t, Transfer(request)))
}

func TestCodexRefusalNamesTheSetting(t *testing.T) {
	t.Parallel()
	result := codexSeed(t, `instructions = "x"
tui.notifications = true
mcp_servers.docs.command = "docs"
model_providers.corp.wire_api = "chat"
model_providers.corp.usage_url = "https://x.example/u"
"a b" = 1
`)

	var locations []string
	for _, refusal := range result.Refusals {
		locations = append(locations, strings.Join(refusal.Location, "."))
	}
	require.Equal(t, []string{
		"<key 1>", "instructions", "mcp_servers.docs", "model_providers.corp.usage_url",
		"model_providers.corp.wire_api", "tui.notifications",
	}, locations)
}

func TestCodexCredentialStoreDecisionOffersUnknownStores(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		node *configdecode.TransferValue
		want Disposition
	}{
		"unknown store": {&configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "bogus"}, Unreviewed},
		"known store":   {&configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "keyring"}, Unreviewed},
		"file store":    {&configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "file"}, Allow},
		"not a string":  {&configdecode.TransferValue{Kind: configdecode.TransferBool, Scalar: "file"}, Refuse},
		"secret-shaped": {
			&configdecode.TransferValue{
				Kind: configdecode.TransferString, Scalar: "sk-ant-api03-abcdefghijkl",
			},
			Refuse,
		},
	} {
		decision := codexCredentialStoreDecision([]string{secretshape.MCPCredentialStoreKey}, test.node, nil)

		require.Equal(t, test.want, decision.Disposition, name)
	}
}

func TestCodexUnknownCredentialStoreLeafSkipsTheShapeRules(t *testing.T) {
	t.Parallel()
	result := codexSeed(t, `mcp_oauth_credentials_store = "ephemeral"`+"\n")

	require.Equal(t, []TransferReason{ReasonUnsupportedPath}, reasons(result.Refusals))
	require.Equal(t,
		[]DeclarablePath{{Path: []string{"mcp_oauth_credentials_store"}, Container: false}},
		result.Declarable)
}

func TestCodexShowsTheIDOfAServerAndOfAProvider(t *testing.T) {
	t.Parallel()
	require.True(t, codexPolicy{}.ShownSegment([]string{"mcp_servers", "srv"}))
	require.True(t, codexPolicy{}.ShownSegment([]string{"model_providers", "acme"}))
}

func TestCodexPolicyRefusesAHeaderHelperWhateverTheUserAuthorizes(t *testing.T) {
	t.Parallel()
	for pattern, document := range map[string]string{
		"mcp_servers.**":      "[mcp_servers.docs]\nurl = \"https://docs.example.com\"\nhttp_headers_helper = \"/bin/h\"\n",
		"otel.**":             "[otel]\nheaders_helper = \"/bin/h\"\n",
		"mcp_servers.docs.**": "[mcp_servers.docs]\nurl = \"https://docs.example.com\"\nheaders_helper = \"/bin/h\"\n",
		"profiles.**":         "[profiles.work.otel]\nheaders_helper = \"/bin/h\"\n",
		"profiles.work.**":    "[profiles.work.mcp_servers.docs]\nhttp_headers_helper = \"/bin/h\"\n",
		"profiles.other.**":   "[profiles.other.mcp_servers.docs]\nheaders_helper = \"/bin/h\"\n",
		"profiles.acme.**":    "[profiles.acme.model_providers.gw.auth]\ncommand = \"/bin/token\"\n",
	} {
		t.Run(pattern, func(t *testing.T) {
			t.Parallel()
			request := codexRequest(document)
			request.UserPatterns = patterns(t, pattern)

			require.Equal(t, []TransferReason{ReasonExcludedPath}, claudeRefusalReasons(codexSeed(t, document)))
			require.Equal(t, []TransferReason{ReasonExcludedPath}, claudeRefusalReasons(Transfer(request)))
		})
	}
}

func TestCodexProviderIsNewChecksBaselineAndCurrent(t *testing.T) {
	t.Parallel()
	provider := "corp"
	entry := []string{"model_providers", provider}
	require.True(t, codexProviderIsNew(nil, nil, provider))
	require.True(t, codexProviderIsNew(nil, parsedEffect(t, `{}`), provider))
	require.False(
		t,
		codexProviderIsNew(EffectFingerprint{}, parsedEffect(t, `{"model_providers":{"corp":{}}}`), provider),
	)
	baseline := EffectFingerprint{}
	baseline[pathDigest(entry)] = FingerprintEntry{Value: "x"}
	require.False(t, codexProviderIsNew(baseline, nil, provider))
	ctx := &PolicyContext{Direction: TransferWriteBack}
	require.False(t, codexProviderInCurrent(nil, provider))
	require.False(t, codexProviderInCurrent(ctx, provider))
	require.False(t, codexProviderInCurrent(&PolicyContext{
		Direction: TransferWriteBack, Current: parsedEffect(t, `{}`),
	}, provider))
	require.True(t, codexProviderInCurrent(&PolicyContext{
		Direction: TransferWriteBack, Current: parsedEffect(t, `{"model_providers":{"corp":{}}}`),
	}, provider))
}

func TestCodexNewProviderConsentsGuardTheirInputsAndExistingProviders(t *testing.T) {
	t.Parallel()
	document := parsedEffect(t, `{"model_providers":{"corp":{"base_url":"https://llm.corp.example/v1"}}}`)
	valid := &PolicyContext{Direction: TransferWriteBack, Document: document}
	existing := EffectFingerprint{}
	existing[pathDigest([]string{"model_providers", "corp"})] = FingerprintEntry{Value: "x"}
	for name, test := range map[string]struct {
		keyPath []string
		ctx     *PolicyContext
	}{
		"nil context provider": {[]string{"model_providers", "corp"}, nil},
		"nil context key":      {[]string{"model_providers", "corp", "env_key"}, nil},
		"nil document provider": {
			[]string{"model_providers", "corp"}, &PolicyContext{Direction: TransferWriteBack},
		},
		"nil document key": {
			[]string{"model_providers", "corp", "env_key"}, &PolicyContext{Direction: TransferWriteBack},
		},
		"short provider path":  {[]string{"model_providers"}, valid},
		"long key path":        {[]string{"model_providers", "corp", "env_key", "x"}, valid},
		"wrong table provider": {[]string{"providers", "corp"}, valid},
		"wrong table key":      {[]string{"providers", "corp", "env_key"}, valid},
		"existing baseline provider": {
			[]string{"model_providers", "corp"},
			&PolicyContext{Direction: TransferWriteBack, Document: document, Baseline: existing},
		},
		"existing baseline key": {
			[]string{"model_providers", "corp", "env_key"},
			&PolicyContext{Direction: TransferWriteBack, Document: document, Baseline: existing},
		},
		"existing current provider": {
			[]string{"model_providers", "corp"},
			&PolicyContext{
				Direction: TransferWriteBack, Document: document,
				Current: parsedEffect(t, `{"model_providers":{"corp":{}}}`),
			},
		},
		"existing current key": {
			[]string{"model_providers", "corp", "env_key"},
			&PolicyContext{
				Direction: TransferWriteBack, Document: document,
				Current: parsedEffect(t, `{"model_providers":{"corp":{}}}`),
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, ok := codexNewProviderConsent(opencode2Policy{}, test.keyPath, nil, test.ctx)
			require.False(t, ok)
		})
	}
	providerConsent, ok := codexNewProviderConsent(
		opencode2Policy{}, []string{"model_providers", "corp"}, nil, valid,
	)
	require.True(t, ok)
	require.Equal(t, Consent{
		Kind: ConsentProvider, Provider: "corp", Host: "llm.corp.example", EnvVar: "", Integration: "",
	}, providerConsent)
	keyConsent, ok := codexNewProviderConsent(
		opencode2Policy{}, []string{"model_providers", "corp", "env_key"}, nil, valid,
	)
	require.True(t, ok)
	require.Equal(t, Consent{
		Kind: ConsentAPIKey, Provider: "corp", Host: "llm.corp.example", EnvVar: "", Integration: "",
	}, keyConsent)
	noHostDocument := parsedEffect(t, `{"model_providers":{"corp":{}}}`)
	providerConsent, ok = codexNewProviderConsent(
		opencode2Policy{}, []string{"model_providers", "corp"}, nil,
		&PolicyContext{Direction: TransferWriteBack, Document: noHostDocument},
	)
	require.True(t, ok)
	require.Empty(t, providerConsent.Host)
	keyConsent, ok = codexNewProviderConsent(
		opencode2Policy{}, []string{"model_providers", "corp", "env_key"}, nil,
		&PolicyContext{Direction: TransferWriteBack, Document: noHostDocument},
	)
	require.True(t, ok)
	require.Empty(t, keyConsent.Host)
	_, ok = codexModelProviderConsent(
		opencode2Policy{}, nil, nil,
		&PolicyContext{
			Direction: TransferWriteBack,
			Document:  parsedEffect(t, `{"model_provider":"corp","model_providers":{"corp":{}}}`),
			Current:   parsedEffect(t, `{"model_providers":{"corp":{}}}`),
		},
	)
	require.False(t, ok)
}

func TestCodexVocabularyRowsOfferOffListStrings(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ document, setting string }{
		"credential store":  {"cli_auth_credentials_store = \"somewhere\"\n", "cli_auth_credentials_store"},
		"model provider":    {"model_provider = \"corp\"\n", "model_provider"},
		"reasoning summary": {"model_reasoning_summary = \"verbose\"\n", "model_reasoning_summary"},
		"verbosity":         {"model_verbosity = \"extreme\"\n", "model_verbosity"},
		"web search":        {"web_search = \"someday\"\n", "web_search"},
		"file opener":       {"file_opener = \"emacs\"\n", "file_opener"},
		"sandbox mode":      {"sandbox_mode = \"someday\"\n", "sandbox_mode"},
		"wire api":          {"[model_providers.corp]\nwire_api = \"chat\"\n", "model_providers.corp"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := review(t, codexTransferPolicy(), codexConfigFile(test.document))

			require.Empty(t, result.Refusals)
			setting := namedSetting(t, result, test.setting)
			require.Nil(t, setting.Refusal)
			require.Equal(t, AdviseNothing, setting.Advice)
			require.NotEmpty(t, setting.Warning)
			require.Empty(t, setting.Shown, "an unknown word may be a secret")
		})
	}
}

func TestCodexVocabularyRowsRefuseWrongTypesAndReferences(t *testing.T) {
	t.Parallel()
	const (
		outside = ReasonValueOutsideDomain
		ref     = ReasonUnauthorizedReference
	)
	for name, test := range map[string]struct {
		document string
		reason   TransferReason
	}{
		"credential store type":      {"cli_auth_credentials_store = 5\n", outside},
		"credential store reference": {"cli_auth_credentials_store = \"${STORE}\"\n", ref},
		"credential store secret": {
			"cli_auth_credentials_store = \"sk-ant-api03-abcdefghijkl\"\n", ReasonExcludedPath,
		},
		"model provider type":       {"model_provider = 5\n", outside},
		"model provider reference":  {"model_provider = \"${PROVIDER}\"\n", ref},
		"summary type":              {"model_reasoning_summary = 5\n", outside},
		"summary reference":         {"model_reasoning_summary = \"${SUMMARY}\"\n", ref},
		"verbosity reference":       {"model_verbosity = \"${LEVEL}\"\n", ref},
		"web search type":           {"web_search = true\n", outside},
		"file opener type":          {"file_opener = 5\n", outside},
		"sandbox mode type":         {"sandbox_mode = true\n", outside},
		"wire api type":             {corpProvider("wire_api = 5"), outside},
		"untrusted approval policy": {"approval_policy = \"untrusted\"\n", outside},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, []TransferReason{test.reason}, reasons(codexSeed(t, test.document).Refusals))
		})
	}
}

func TestCodexNamesTheApprovalEffectOnlyForApprovalPolicy(t *testing.T) {
	t.Parallel()
	document := parsedEffect(t, `{"sandbox_mode":"never"}`)

	consent, asked := codexSecurityConsent(
		opencode2Policy{}, []string{"sandbox_mode"}, lookupMember(document, "sandbox_mode"), nil,
	)

	require.True(t, asked)
	require.Empty(t, consent.Effect)
}
