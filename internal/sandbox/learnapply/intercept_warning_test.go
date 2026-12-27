package learnapply

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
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
