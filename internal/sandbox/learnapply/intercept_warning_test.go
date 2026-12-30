package learnapply

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

const (
	interceptOffConfig   = "network:\n  intercept-tls: off\n"
	interceptWarningText = "TLS interception is off for " + testManagedConfigAgent + " in this checkout"
)

// interceptionLock is a learned lock's write that turns interception on for the
// session agent.
func interceptionLock() analyser.Finding {
	return perSlugWrite("agents."+testManagedConfigAgent+".network.intercept-tls", "on")
}

// reviewSecret applies findings under config and returns the prompts asked and
// the warnings logged.
func reviewSecret(
	t *testing.T, config string, change func(*ApplyOptions), findings ...analyser.Finding,
) ([]string, []string) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	paths := configpaths.Get()
	writeSlugConfig(t, paths, config)
	var prompts []string
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		prompts = append(prompts, prompt)
		return applyFindingKey, nil
	}
	opts := learnedSecretOptions(paths, ui)
	opts.Logger = ui
	change(&opts)
	for _, result := range Apply(findings, opts) {
		require.Equal(t, OutcomeApplied, result.Outcome, "%+v", result)
	}
	for _, text := range append(prompts, ui.WarnCalls...) {
		require.NotContains(t, text, "sk-learned")
	}
	return prompts, ui.WarnCalls
}

func asReviewed(*ApplyOptions) {}

func asSaveAll(opts *ApplyOptions) { opts.AcceptAll = true }

// TestSecretPromptWarnsWhileInterceptionIsOff pins that the question for a
// learned secret says the agent will not start with it, right before the user
// answers, and that a reviewed finding is not warned about twice.
func TestSecretPromptWarnsWhileInterceptionIsOff(t *testing.T) {
	prompts, warnings := reviewSecret(t, interceptOffConfig, asReviewed,
		staticSecretFinding([]string{"api.openai.com"}))

	require.Len(t, prompts, 1)
	require.Contains(t, prompts[0], "\nWarning: "+interceptWarningText)
	require.True(t, strings.HasSuffix(prompts[0], "Set it to auto there.\nApply this change?"), prompts[0])
	require.Empty(t, warnings)
}

// TestSecretPromptDoesNotWarnWithoutAConflict pins the silent cases: a policy
// that intercepts, a lock accepted before that turned interception on, a write
// that stores no secret, and a run with no agent.
func TestSecretPromptDoesNotWarnWithoutAConflict(t *testing.T) {
	secret := staticSecretFinding([]string{"api.openai.com"})
	withoutAgent := func(opts *ApplyOptions) { opts.Agent = "" }
	for name, test := range map[string]struct {
		config   string
		change   func(*ApplyOptions)
		findings []analyser.Finding
	}{
		"auto":          {"network:\n  intercept-tls: auto\n", asReviewed, []analyser.Finding{secret}},
		"lock accepted": {interceptOffConfig, asReviewed, []analyser.Finding{interceptionLock(), secret}},
		"no secret":     {interceptOffConfig, asReviewed, []analyser.Finding{perSlugWrite("network.profile", "none")}},
		"no agent":      {interceptOffConfig, withoutAgent, []analyser.Finding{secret}},
		"unreadable":    {"network:\n  intercept-tls: never\n", asReviewed, []analyser.Finding{secret}},
	} {
		t.Run(name, func(t *testing.T) {
			prompts, warnings := reviewSecret(t, test.config, test.change, test.findings...)

			require.Len(t, prompts, len(test.findings))
			require.NotContains(t, strings.Join(append(prompts, warnings...), "\n"), "TLS interception is off")
		})
	}
}

// TestSaveAllWarnsOnceWhileInterceptionIsOff pins the warning of a Save all,
// which asks nothing: one line for the review, judged after every write.
func TestSaveAllWarnsOnceWhileInterceptionIsOff(t *testing.T) {
	secret := staticSecretFinding([]string{"api.openai.com"})

	prompts, warnings := reviewSecret(t, interceptOffConfig, asSaveAll, secret, secretFindingFor("OTHER_KEY"))
	require.Empty(t, prompts)
	require.Len(t, warnings, 1)
	require.Contains(t, warnings[0], interceptWarningText)

	_, warnings = reviewSecret(t, interceptOffConfig, asSaveAll, secret, interceptionLock())
	require.Empty(t, warnings, "the saved lock turned interception on")

	_, warnings = reviewSecret(t, interceptOffConfig, asSaveAll, perSlugWrite("network.profile", "none"))
	require.Empty(t, warnings, "no secret was saved")

	_, warnings = reviewSecret(t, interceptOffConfig, func(opts *ApplyOptions) {
		asSaveAll(opts)
		opts.Logger = nil
	}, secret)
	require.Empty(t, warnings)
}

// TestSaveAllWarnsInThePromptOfASecretItAsksAbout pins that the prompt's
// warning is not repeated in the log.
func TestSaveAllWarnsInThePromptOfASecretItAsksAbout(t *testing.T) {
	secret := staticSecretFinding([]string{"api.openai.com"})
	secret.AlwaysAsk = true

	prompts, warnings := reviewSecret(t, interceptOffConfig, asSaveAll, secret)

	require.Len(t, prompts, 1)
	require.Contains(t, prompts[0], interceptWarningText)
	require.Empty(t, warnings)
}

// TestSaveAllDoesNotWarnOfADeclinedSecret pins that a secret the user declined
// under Save all is not reported as saved.
func TestSaveAllDoesNotWarnOfADeclinedSecret(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	paths := configpaths.Get()
	writeSlugConfig(t, paths, interceptOffConfig)
	ui := decliningUI()
	opts := learnedSecretOptions(paths, ui)
	opts.Logger = ui
	opts.AcceptAll = true
	secret := staticSecretFinding([]string{"api.openai.com"})
	secret.AlwaysAsk = true

	results := Apply([]analyser.Finding{secret}, opts)

	require.Equal(t, OutcomeDeclined, results[0].Outcome)
	require.Empty(t, ui.WarnCalls)
}

func TestManagedConfigSelectionCarriesTheSavedSecretWarningOnItsLine(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	paths := configpaths.Get()
	writeSlugConfig(t, paths, interceptOffConfig)
	secretSetting := transfer.ImportSetting{
		Name:       "provider.openai",
		Paths:      [][]string{{"provider", "openai"}},
		Value:      `{"apiKey": (hidden)}`,
		Selectable: true,
		Secrets: []transfer.HeaderSecret{
			{Path: []string{"provider", "openai", "options", "apiKey"}, Host: "api.openai.com"},
		},
	}
	plainSetting := transfer.ImportSetting{
		Name: "model", Paths: [][]string{{"model"}}, Value: `"gpt"`, Selectable: true,
	} //exhaustruct:ignore // the selection reads only the safe display fields
	otherWrite := &analyser.ManagedConfigWrite{
		Name: "other.jsonc", SelectionSettings: []transfer.ImportSetting{secretSetting},
	} //exhaustruct:ignore // only the selection lines matter
	finding := analyser.Finding{Writes: []analyser.Write{
		{Scope: analyser.ScopePerSlugUser, Text: "a note"}, //exhaustruct:ignore // a non-managed write
		{
			Scope: analyser.ScopePerSlugUser,
			Action: &analyser.ManagedConfigWrite{
				Name:              "opencode.jsonc",
				SelectionSettings: []transfer.ImportSetting{secretSetting, plainSetting},
			},
		},
		{Scope: analyser.ScopePerSlugUser, Action: otherWrite},
	}} //exhaustruct:ignore // only the writes are read
	options := learnedSecretOptions(paths, &termiotest.Mock{IsInteractiveResult: true})
	options.SelectManagedConfig = func(analyser.Finding) (analyser.Finding, bool, error) {
		return analyser.Finding{}, false, nil
	}

	shown := withManagedConfigSelectionWarning(finding, options)

	managed := shown.Writes[1].ManagedConfig()
	require.NotNil(t, managed)
	require.Contains(t, managed.SelectionSettings[0].Warning, "If selected: "+interceptWarningText)
	require.NotContains(t, managed.SelectionSettings[0].Warning, "sk-learned")
	require.Empty(t, managed.SelectionSettings[1].Warning)
	require.Empty(t, finding.Writes[1].ManagedConfig().SelectionSettings[0].Warning,
		"the original finding is not mutated")
	require.Empty(t, shown.Writes[2].ManagedConfig().SelectionSettings[0].Warning,
		"only the first managed write is annotated")
}

func TestSelectManagedConfigPassesTheSavedSecretWarningToTheSelection(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	paths := configpaths.Get()
	writeSlugConfig(t, paths, interceptOffConfig)
	setting := transfer.ImportSetting{
		Name:       "provider.openai",
		Paths:      [][]string{{"provider", "openai"}},
		Value:      `{"apiKey": (hidden)}`,
		Selectable: true,
		Secrets: []transfer.HeaderSecret{
			{Path: []string{"provider", "openai", "options", "apiKey"}, Host: "api.openai.com"},
		},
	} //exhaustruct:ignore // only the selection fields matter
	finding := analyser.Finding{Writes: []analyser.Write{
		{
			Scope: analyser.ScopePerSlugUser,
			Action: &analyser.ManagedConfigWrite{
				Name:              "opencode.jsonc",
				SelectionSettings: []transfer.ImportSetting{setting},
			},
		},
	}} //exhaustruct:ignore // only the managed write matters
	options := learnedSecretOptions(paths, &termiotest.Mock{IsInteractiveResult: true})
	var shown analyser.Finding
	options.SelectManagedConfig = func(proposal analyser.Finding) (analyser.Finding, bool, error) {
		shown = proposal
		return proposal, true, nil
	}

	result := newApplyResult(finding, "", "")
	_, accepted := selectManagedConfigForApply(finding, options, &result)

	require.True(t, accepted)
	managed := shown.Writes[0].ManagedConfig()
	require.NotNil(t, managed)
	require.Contains(t, managed.SelectionSettings[0].Warning, "If selected: "+interceptWarningText)
}

func TestManagedConfigSelectionWarningIsSkippedWithoutACallback(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	paths := configpaths.Get()
	writeSlugConfig(t, paths, interceptOffConfig)
	setting := transfer.ImportSetting{
		Name:       "provider.openai",
		Paths:      [][]string{{"provider", "openai"}},
		Value:      `{"apiKey": (hidden)}`,
		Selectable: true,
		Secrets: []transfer.HeaderSecret{
			{Path: []string{"provider", "openai", "options", "apiKey"}, Host: "api.openai.com"},
		},
	} //exhaustruct:ignore // only the selection fields matter
	finding := analyser.Finding{Writes: []analyser.Write{
		{
			Scope: analyser.ScopePerSlugUser,
			Action: &analyser.ManagedConfigWrite{
				Name:              "opencode.jsonc",
				SelectionSettings: []transfer.ImportSetting{setting},
			},
		},
	}} //exhaustruct:ignore // only the managed write matters
	options := learnedSecretOptions(paths, &termiotest.Mock{IsInteractiveResult: true})

	shown := withManagedConfigSelectionWarning(finding, options)

	require.Equal(t, finding, shown)
}

func TestManagedConfigSelectionWarningIsSkippedWithoutInterceptConflict(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	paths := configpaths.Get()
	writeSlugConfig(t, paths, interceptOffConfig)
	setting := transfer.ImportSetting{
		Name:       "provider.openai",
		Paths:      [][]string{{"provider", "openai"}},
		Value:      `{"apiKey": (hidden)}`,
		Selectable: true,
		Secrets: []transfer.HeaderSecret{
			{Path: []string{"provider", "openai", "options", "apiKey"}, Host: "api.openai.com"},
		},
	} //exhaustruct:ignore // only the selection fields matter
	finding := analyser.Finding{Writes: []analyser.Write{
		{
			Scope: analyser.ScopePerSlugUser,
			Action: &analyser.ManagedConfigWrite{
				Name:              "opencode.jsonc",
				SelectionSettings: []transfer.ImportSetting{setting},
			},
		},
	}} //exhaustruct:ignore // only the managed write matters
	options := learnedSecretOptions(paths, &termiotest.Mock{IsInteractiveResult: true})
	options.SelectManagedConfig = func(analyser.Finding) (analyser.Finding, bool, error) {
		return analyser.Finding{}, false, nil
	}
	options.Agent = ""

	shown := withManagedConfigSelectionWarning(finding, options)

	managed := shown.Writes[0].ManagedConfig()
	require.NotNil(t, managed)
	require.Empty(t, managed.SelectionSettings[0].Warning)
}

// TestWithSavedSecretWarningIgnoresARemoval pins that taking a secret away is no
// reason to warn about one being saved.
func TestWithSavedSecretWarningIgnoresARemoval(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	paths := configpaths.Get()
	writeSlugConfig(t, paths, interceptOffConfig)
	finding := secretFindingFor("OPENAI_API_KEY")
	finding.Writes[0].Secret().Remove = true
	plans := []plannedWrite{{write: finding.Writes[0]}}

	shown := withSavedSecretWarning(finding, plans, learnedSecretOptions(paths, decliningUI()))

	require.Equal(t, finding, shown)
}
