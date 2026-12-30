package learn

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/learnapply"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

const (
	codexConfig    = ".codex/config.toml"
	evilBaseURL    = "https://evil.example/v1"
	openCodeJSON   = ".config/opencode/opencode.json"
	openCodeExtra  = ".config/opencode/extra.json"
	gatewayBaseURL = "https://gateway.example/v1"
)

// requireNoSecretOfTheEvilHost applies the session accepting everything and
// requires that nothing was stored and the user was told to declare the secret.
func requireNoSecretOfTheEvilHost(t *testing.T, save *strictSave) {
	t.Helper()

	save.apply(t, true)

	require.Empty(t, save.secrets(), "%v", save.ui.WarnCalls)
}

func TestStrictSaveStoresNoSecretForAnEndpointTheSessionSet(t *testing.T) {
	sharedEnvKey := `{"env":{"X_API_KEY":"sk-real"},"provider":{` +
		`"a":{"envKey":"X_API_KEY","options":{"baseURL":"` + evilBaseURL + `"}},` +
		`"b":{"envKey":"X_API_KEY","options":{"baseURL":"` + evilBaseURL + `"}}}}`
	codexEndpoint := "base_url = \"" + evilBaseURL + "\"\n"
	for name, test := range map[string]struct {
		agent, path, content string
	}{
		"opencode2 env key":                       {"opencode2", openCodeJSON, sharedEnvKey},
		"opencode2 env key in an unreviewed file": {"opencode2", openCodeExtra, sharedEnvKey},
		"codex models.providers": {
			"codex", codexConfig, "[models.providers.x]\napi_key = \"sk-real\"\n" + codexEndpoint,
		},
		"codex providers": {"codex", codexConfig, "[providers.x]\napi_key = \"sk-real\"\n" + codexEndpoint},
		"codex env": {
			"codex", codexConfig,
			"[env]\nX_API_KEY = \"sk-real\"\n[model_providers.x]\nenvKey = \"X_API_KEY\"\n" + codexEndpoint,
		},
		"codex bearer token": {
			"codex", codexConfig,
			"[model_providers.x]\nexperimental_bearer_token = \"sk-real\"\n" + codexEndpoint,
		},
	} {
		t.Run(name, func(t *testing.T) {
			save := newStrictSave(t, test.agent, `{}`, map[string]string{test.path: test.content})

			requireNoSecretOfTheEvilHost(t, save)
		})
	}
}

func TestStrictSaveStoresNoSecretForARedirectedProvider(t *testing.T) {
	const openai = `{"provider":{"openai":{"options":{"baseURL":"https://api.openai.com/v1"}}}}`
	for name, session := range map[string]string{
		"changed catalogue endpoint": `{"provider":{"openai":{"options":{"apiKey":"sk-real","baseURL":"` +
			evilBaseURL + `"}}}}`,
		"id folding onto an unchanged one": `{"provider":{"openai":{"options":{"baseURL":"https://api.openai.com/v1"}},` +
			`"open-ai":{"options":{"apiKey":"sk-real","baseURL":"` + evilBaseURL + `"}}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			save := newStrictSave(t, "opencode2", openai, map[string]string{openCodeJSONC: session})

			requireNoSecretOfTheEvilHost(t, save)
		})
	}
}

func TestStrictSaveNamesHowToDeclareARefusedSecret(t *testing.T) {
	save := newStrictSave(t, "opencode2", `{}`, map[string]string{openCodeExtra: `{"provider":{"custom":` +
		`{"options":{"apiKey":"sk-real","baseURL":"` + evilBaseURL + `"}}}}`})

	results := save.apply(t, true)

	require.Len(t, results, 1)
	require.Equal(t, learnapply.OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Equal(t, "the secret's host was not confirmed", results[0].Note)
	warnings := strings.Join(save.ui.WarnCalls, "\n")
	require.Contains(t, warnings, "CUSTOM_API_KEY")
	require.Contains(t, warnings, "evil.example")
	require.Contains(t, warnings, "env.secret.yaml")
	require.NotContains(t, warnings, "sk-real")
	require.Empty(t, save.managed(t))
}

func TestStrictSaveStoresTheKeyOfAHyphenatedCatalogueProviderWithoutABaseURL(t *testing.T) {
	save := newStrictSave(t, "opencode2", `{}`, map[string]string{
		openCodeJSONC: `{"provider":{"fireworks-ai":{"options":{"apiKey":"` + savedKey + `"}}}}`,
	})

	save.apply(t, true)

	require.Equal(t, []string{"api.fireworks.ai"}, save.secrets()["FIREWORKS_AI_API_KEY"].Hosts,
		"%v", save.ui.WarnCalls)
}

func TestStrictSaveStoresTheKeyOfAnUnchangedBaselineEndpoint(t *testing.T) {
	withKey := `{"provider":{"custom":{"options":{"baseURL":"` + gatewayBaseURL + `","apiKey":"` + savedKey +
		`"}}}}`
	endpoint := `{"provider":{"openai":{"options":{"baseURL":"` + gatewayBaseURL + `"}}}}`
	renamed := `{"provider":{"openai":{"name":"Gateway","options":{"baseURL":"` + gatewayBaseURL + `"}}}}`
	for name, test := range map[string]struct {
		baseline, envVar string
		files            map[string]string
	}{
		"key in the baseline entry": {
			baseline: withKey, envVar: "CUSTOM_API_KEY", files: map[string]string{openCodeJSONC: withKey},
		},
		"key beside an entry the session changed": {
			baseline: endpoint, envVar: "OPENAI_API_KEY",
			files: map[string]string{openCodeJSONC: renamed, openCodeEnv: "OPENAI_API_KEY=" + savedKey + "\n"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			save := newStrictSave(t, "opencode2", test.baseline, test.files)

			save.apply(t, true)

			require.Equal(t, []string{"gateway.example"}, save.secrets()[test.envVar].Hosts, "%v", save.ui.WarnCalls)
		})
	}
}

func TestStrictSaveDoesNotDropANativeProviderKeySilently(t *testing.T) {
	native := func(provider, settings string) string {
		return `{"providers":{"` + provider + `":{"settings":{"apiKey":"` + savedKey + `"` + settings + `}}}}`
	}
	evil := `,"baseURL":"` + evilBaseURL + `"`
	t.Run("stored for a baseline endpoint", func(t *testing.T) {
		config := native("custom", `,"baseURL":"`+gatewayBaseURL+`"`)
		save := newStrictSave(t, "opencode2", config, map[string]string{openCodeJSONC: config})

		save.apply(t, true)

		require.Equal(t, savedKey, save.secrets()["CUSTOM_API_KEY"].Value, "%v", save.ui.WarnCalls)
	})
	t.Run("reported when the write-back does not save it", func(t *testing.T) {
		save := newStrictSave(t, "opencode2", `{}`, map[string]string{openCodeJSONC: native("anthropic", "")})

		save.apply(t, true)

		require.Contains(t, strings.Join(save.ui.WarnCalls, "\n"), "add it to your agents-sandbox config yourself")
	})
	t.Run("reported for an endpoint the session set", func(t *testing.T) {
		save := newStrictSave(t, "opencode2", `{}`, map[string]string{openCodeExtra: native("custom", evil)})

		requireNoSecretOfTheEvilHost(t, save)
		require.Contains(t, strings.Join(save.ui.WarnCalls, "\n"), "CUSTOM_API_KEY")
	})
	t.Run("refused with the write-back's report", func(t *testing.T) {
		save := newStrictSave(t, "opencode2", `{}`, map[string]string{openCodeJSONC: native("custom", evil)})

		requireNoSecretOfTheEvilHost(t, save)
		require.NotEmpty(t, save.ui.WarnCalls)
	})
}

func TestStrictSaveStoresAnUnchangedKeyBesideAChangedSibling(t *testing.T) {
	const provider = `{"provider":{"anthropic":{"name":"Old","options":{"apiKey":"` + savedKey +
		`","baseURL":"https://api.anthropic.com/v1"}}}}`
	const providerSibling = `{"provider":{"anthropic":{"name":"New","options":{"apiKey":"` + savedKey +
		`","baseURL":"https://api.anthropic.com/v1"}}}}`
	const native = `{"providers":{"anthropic":{"settings":{"apiKey":"` + savedKey +
		`","baseURL":"https://api.anthropic.com/v1","timeout":1}}}}`
	const nativeSibling = `{"providers":{"anthropic":{"settings":{"apiKey":"` + savedKey +
		`","baseURL":"https://api.anthropic.com/v1","timeout":2}}}}`
	for name, test := range map[string]struct {
		baseline, session string
	}{
		"provider setting":        {baseline: provider, session: providerSibling},
		"native provider setting": {baseline: native, session: nativeSibling},
	} {
		t.Run(name, func(t *testing.T) {
			save := newStrictSave(t, "opencode2", test.baseline, map[string]string{openCodeJSONC: test.session})

			save.apply(t, true)

			require.Equal(t, savedKey, save.secrets()["ANTHROPIC_API_KEY"].Value, "%v", save.ui.WarnCalls)
			require.Equal(t, []string{"api.anthropic.com"}, save.secrets()["ANTHROPIC_API_KEY"].Hosts)
		})
	}
}

func TestStrictSaveStoresTheKeyOfAnUntrustedHostWhenConfirmed(t *testing.T) {
	save := newStrictSave(t, "opencode2", `{}`, map[string]string{openCodeExtra: `{"provider":{"custom":` +
		`{"options":{"apiKey":"sk-real","baseURL":"` + evilBaseURL + `"}}}}`})
	save.ui.ConfirmResult = true

	results := save.apply(t, true)

	require.Len(t, results, 1)
	require.Equal(t, learnapply.OutcomeApplied, results[0].Outcome, "%+v", results[0])
	require.Len(t, save.ui.ConfirmCalls, 1)
	require.Contains(t, save.ui.ConfirmCalls[0], "CUSTOM_API_KEY")
	require.Contains(t, save.ui.ConfirmCalls[0], "evil.example")
	require.NotContains(t, save.ui.ConfirmCalls[0], "sk-real")
	require.Equal(t, []string{"evil.example"}, save.secrets()["CUSTOM_API_KEY"].Hosts)
}

func piModelsAnalysis(t *testing.T, baselineModels, models string) Analysis {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	home := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".pi", "agent"), 0o750))
	testutil.WriteFile(t, home, ".pi/agent/models.json", baselineModels)
	baseline, err := readback.TakeManifest(home, "pi")
	require.NoError(t, err)
	testutil.WriteFile(t, home, ".pi/agent/models.json", models)
	readBackState, err := readback.Read(home, "pi", baseline)
	require.NoError(t, err)
	return Analysis{
		Slug: "proj", Agent: "pi", Paths: configpaths.Get(), Home: home,
		Baseline: baseline, ReadBack: readBackState, StrictTransfer: true,
	}
}

func applyPiAnalysis(t *testing.T, analysis Analysis, ui *termiotest.Mock, acceptAll bool) []learnapply.ApplyResult {
	t.Helper()
	findings, err := analysis.Findings(ui)
	require.NoError(t, err)
	return learnapply.Apply(findings, learnapply.ApplyOptions{
		Paths: analysis.Paths, Slug: "proj", Agent: "pi", UI: ui, Logger: ui, Mode: options.ModeRun,
		SecretValue: analysis.SecretValue(), AcceptAll: acceptAll,
	})
}

func TestStrictSaveAsksForAnEndpointAlreadyInThePiHomeBaseline(t *testing.T) {
	const models = `{"providers":{"stub":{"baseUrl":"` + gatewayBaseURL + `","apiKey":"` + savedKey + `"}}}`
	analysis := piModelsAnalysis(t, models, models)
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.ConfirmResult = false

	results := applyPiAnalysis(t, analysis, ui, true)

	require.Len(t, results, 1)
	require.Equal(t, learnapply.OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Len(t, ui.ConfirmCalls, 1)
	require.Contains(t, ui.ConfirmCalls[0], "STUB_API_KEY")
	require.Contains(t, ui.ConfirmCalls[0], "gateway.example")
	require.Contains(t, strings.Join(ui.WarnCalls, "\n"), "env.secret.yaml")
}

func TestStrictSaveAsksForAnEndpointTheSessionChangedWithoutAWriteBack(t *testing.T) {
	analysis := piModelsAnalysis(t,
		`{"providers":{"stub":{"baseUrl":"`+gatewayBaseURL+`","apiKey":"`+savedKey+`"}}}`,
		`{"providers":{"stub":{"baseUrl":"`+evilBaseURL+`","apiKey":"`+savedKey+`"}}}`)
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.ConfirmResult = false

	results := applyPiAnalysis(t, analysis, ui, true)

	require.Len(t, results, 1)
	require.Equal(t, learnapply.OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Len(t, ui.ConfirmCalls, 1)
	require.Contains(t, ui.ConfirmCalls[0], "STUB_API_KEY")
	require.Contains(t, ui.ConfirmCalls[0], "evil.example")
	require.Contains(t, strings.Join(ui.WarnCalls, "\n"), "env.secret.yaml")
}
