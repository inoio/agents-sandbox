package modelsdev

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// fixture is a small catalogue: one provider with a base path, one on a bare
// host.
const fixture = `{
  "source": "https://models.dev/api.json",
  "fetchedAt": "2026-12-12T10:00:00Z",
  "sourceSha256": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
  "providers": {
    "pathed": {"npm": "@ai-sdk/pathed", "apiHost": "api.pathed.example", "apiPath": "/v1",
      "models": ["p-1"], "families": ["pfam"]},
    "bare": {"npm": "@ai-sdk/bare", "apiHost": "bare.example", "apiPath": "",
      "models": ["b-1"], "families": ["bfam"]}
  }
}`

func parsedFixture(t *testing.T) *Catalogue {
	t.Helper()
	catalogue, err := Parse([]byte(fixture))
	require.NoError(t, err)
	return catalogue
}

func TestParseRejectsMissingProvenance(t *testing.T) {
	t.Parallel()
	const providers = `"providers":{"bare":{"npm":"@ai-sdk/bare","models":["b-1"]}}`
	for name, document := range map[string]string{
		"no digest":     `{"fetchedAt":"2026-12-12T10:00:00Z",` + providers + `}`,
		"no fetch time": `{"sourceSha256":"00",` + providers + `}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := Parse([]byte(document))

			require.ErrorContains(t, err, "records no source digest or fetch time")
		})
	}
}

func TestParseRejectsAnEmptyProviderRecord(t *testing.T) {
	t.Parallel()
	for name, record := range map[string]string{
		"null":  `null`,
		"empty": `{}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			document := `{"sourceSha256":"00","fetchedAt":"2026-12-12T10:00:00Z","providers":{"gone":` + record + `}}`

			_, err := Parse([]byte(document))

			require.ErrorContains(t, err, "provider gone has an empty record")
		})
	}
}

func TestParseAcceptsAHostlessProvider(t *testing.T) {
	t.Parallel()
	document := `{"sourceSha256":"00","fetchedAt":"2026-12-12T10:00:00Z",` +
		`"providers":{"hostless":{"npm":"@ai-sdk/openai-compatible","models":["m-1"]}}}`

	catalogue, err := Parse([]byte(document))

	require.NoError(t, err)
	require.Contains(t, catalogue.Providers, "hostless")
}

func TestPinLoadsTheCheckedInCatalogue(t *testing.T) {
	t.Parallel()

	catalogue := Pin()

	require.NotEmpty(t, catalogue.Providers)
	require.False(t, catalogue.FetchedAt.IsZero())
	require.Regexp(t, `^[0-9a-f]{64}$`, catalogue.SourceSHA256)
	require.Same(t, catalogue, Pin(), "the catalogue is parsed once")
}

func TestProviderLookups(t *testing.T) {
	t.Parallel()
	catalogue := parsedFixture(t)

	provider, ok := catalogue.ProviderFor("pathed")
	require.True(t, ok)
	require.Equal(t, "@ai-sdk/pathed", provider.NPM)
	_, ok = catalogue.ProviderFor("unknown")
	require.False(t, ok)

	require.True(t, catalogue.HasModel("pathed", "p-1"))
	require.False(t, catalogue.HasModel("pathed", "b-1"), "another provider's model")
	require.False(t, catalogue.HasModel("unknown", "p-1"))

	require.True(t, catalogue.HasFamily("bfam"))
	require.False(t, catalogue.HasFamily("nofam"))
}

func TestParseRejectsMalformedJSON(t *testing.T) {
	t.Parallel()

	_, err := Parse([]byte(`{"providers":`))
	require.ErrorContains(t, err, "decode the models.dev catalogue")
	var syntaxErr *json.SyntaxError
	require.ErrorAs(t, err, &syntaxErr)
}

func TestMustParsePinnedPanicsOnABrokenCatalogue(t *testing.T) {
	t.Parallel()

	require.NotNil(t, mustParsePinned(pinned))
	require.PanicsWithValue(
		t,
		"modelsdev: the checked-in catalogue does not parse: the models.dev catalogue records no source digest or fetch time",
		func() { mustParsePinned([]byte(`{}`)) },
	)
}

func TestParseRejectsACatalogueWithoutProviders(t *testing.T) {
	t.Parallel()

	_, err := Parse([]byte(`{"sourceSha256":"abc","fetchedAt":"2026-12-01T00:00:00Z","providers":{}}`))

	require.ErrorContains(t, err, "no provider")
}

func TestParseAcceptsAProviderRecordNamingAnyOneField(t *testing.T) {
	t.Parallel()
	for name, record := range map[string]string{
		"npm":      `{"npm":"@ai-sdk/x"}`,
		"apiHost":  `{"apiHost":"api.x.example"}`,
		"apiPath":  `{"apiPath":"/v1"}`,
		"models":   `{"models":["m-1"]}`,
		"families": `{"families":["fam"]}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			document := `{"sourceSha256":"00","fetchedAt":"2026-12-12T10:00:00Z","providers":{"x":` + record + `}}`

			_, err := Parse([]byte(document))

			require.NoError(t, err)
		})
	}
}

// TestKeyHeadersForCoversOnlyReviewedPackages pins which providers' imported
// keys are limited to authentication headers: an unreviewed package may send
// its key elsewhere, so its secret stays unlimited.
func TestKeyHeadersForCoversOnlyReviewedPackages(t *testing.T) {
	t.Parallel()
	catalogue := Pin()

	for _, provider := range []string{"openai", "anthropic", "google", "azure", "openrouter", "opencode", "minimax", "local"} {
		require.Equal(t, []string{"api-key", "authorization", "x-api-key", "x-goog-api-key"},
			catalogue.KeyHeadersFor(provider), provider)
	}
	for _, provider := range []string{
		"amazon-bedrock", "perplexity", "cloudflare-ai-gateway", "venice", "amazonbedrock",
		"cloudflareaigateway",
	} {
		require.Empty(t, catalogue.KeyHeadersFor(provider), provider)
	}
}

func TestListedKeyHeadersForLimitsAProviderAtItsOwnHostOnly(t *testing.T) {
	t.Parallel()
	catalogue := Pin()
	openrouter, ok := catalogue.ProviderFor("openrouter")
	require.True(t, ok)

	for provider, host := range map[string]string{
		"openai": "API.openai.com", "anthropic": "api.anthropic.com", "openrouter": openrouter.APIHost,
	} {
		require.Equal(t, KeyHeaders(), catalogue.ListedKeyHeadersFor(provider, []string{host}), provider)
	}
	for name, test := range map[string]struct {
		provider string
		hosts    []string
	}{
		"gateway":                {"openai", []string{"gw.example"}},
		"own host and a gateway": {"openai", []string{"api.openai.com", "gw.example"}},
		"no host":                {"openai", nil},
		"no fixed host":          {"azure", []string{"corp.openai.azure.com"}},
		"unlisted":               {"corp", []string{"api.openai.com"}},
		"not spelled as listed":  {"open-ai", []string{"api.openai.com"}},
		"no provider":            {"", []string{"api.openai.com"}},
	} {
		require.Empty(t, catalogue.ListedKeyHeadersFor(test.provider, test.hosts), name)
	}
}

func TestListedKeyHeadersForIgnoresOneTrailingDotOnTheHost(t *testing.T) {
	t.Parallel()
	catalogue := Pin()

	for _, test := range []struct {
		name string
		host string
		want []string
	}{
		{name: "absolute DNS name", host: "api.openai.com.", want: KeyHeaders()},
		{name: "multiple trailing dots", host: "api.openai.com.."},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got := catalogue.ListedKeyHeadersFor("openai", []string{test.host})

			require.Equal(t, test.want, got)
		})
	}
}

func TestOwnHostDropsTheCataloguePortAndCase(t *testing.T) {
	t.Parallel()
	catalogue := &Catalogue{Providers: map[string]Provider{"corp": {APIHost: "API.corp.example:8443"}}}

	host, fixed := catalogue.OwnHost("corp")

	require.True(t, fixed)
	require.Equal(t, "api.corp.example", host)
}
