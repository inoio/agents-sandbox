package main

import (
	"bytes"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

var fetchedAt = time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

const sourceURL = "https://models.dev/api.json"

const fixtureSHA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// upstreamFixture is shaped like models.dev/api.json, with fields the catalogue
// must drop (a display name, a price, a limit).
const upstreamFixture = `{
  "example": {
    "id": "example",
    "name": "Example Display Name",
    "npm": "@ai-sdk/example",
    "api": "https://api.example.com/v1/",
    "models": {
      "zeta-1": {"family": "zeta", "cost": {"input": 4.25}, "limit": {"context": 777777}},
      "alpha-1": {"family": "alpha"}
    }
  }
}`

// extractedCatalogue mirrors the output shape for assertions.
type extractedCatalogue struct {
	Source       string    `json:"source"`
	FetchedAt    time.Time `json:"fetchedAt"`
	SourceSHA256 string    `json:"sourceSha256"`
	Providers    map[string]struct {
		NPM      string   `json:"npm"`
		APIHost  string   `json:"apiHost"`
		APIPath  string   `json:"apiPath"`
		Models   []string `json:"models"`
		Families []string `json:"families"`
	} `json:"providers"`
}

func extract(t *testing.T, raw string) extractedCatalogue {
	t.Helper()
	out, err := Extract([]byte(raw), sourceURL, fetchedAt, fixtureSHA)
	require.NoError(t, err)
	var catalogue extractedCatalogue
	require.NoError(t, json.Unmarshal(out, &catalogue))
	return catalogue
}

func TestExtractKeepsOnlyPolicyFields(t *testing.T) {
	t.Parallel()
	out, err := Extract([]byte(upstreamFixture), sourceURL, fetchedAt, fixtureSHA)
	require.NoError(t, err)

	catalogue := extract(t, upstreamFixture)
	provider := catalogue.Providers["example"]
	require.Equal(t, "@ai-sdk/example", provider.NPM)
	require.Equal(t, "api.example.com", provider.APIHost)
	require.Equal(t, "/v1", provider.APIPath)
	require.Equal(t, []string{"alpha-1", "zeta-1"}, provider.Models)
	require.Equal(t, []string{"alpha", "zeta"}, provider.Families)
	for _, dropped := range []string{"Example Display Name", "4.25", "777777"} {
		require.NotContains(t, string(out), dropped)
	}
}

func TestExtractRejectsANonLoopbackHTTPAPIURL(t *testing.T) {
	t.Parallel()
	for name, api := range map[string]string{
		"plain http":  "http://api.example.com/v1",
		"unparseable": "https://exa mple.com/%zz",
		"no scheme":   "api.example.com/v1",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			raw := `{"risky-provider":{"npm":"x","api":"` + api + `","models":{}}}`

			_, err := Extract([]byte(raw), sourceURL, fetchedAt, fixtureSHA)

			require.ErrorContains(t, err, "risky-provider")
		})
	}
}

func TestExtractAcceptsALoopbackHTTPAPIURL(t *testing.T) {
	t.Parallel()
	for api, host := range map[string]string{
		"http://localhost:1234/v1": "localhost:1234",
		"http://127.0.0.1:1234":    "127.0.0.1:1234",
		"http://[::1]:1234":        "[::1]:1234",
	} {
		catalogue := extract(t, `{"local":{"npm":"x","api":"`+api+`","models":{}}}`)

		require.Equal(t, host, catalogue.Providers["local"].APIHost, api)
	}
	catalogue := extract(t, `{"local":{"npm":"x","api":"http://localhost:1234/v1","models":{}}}`)
	require.Equal(t, "/v1", catalogue.Providers["local"].APIPath)
}

func TestExtractDropsATemplatedAPIURL(t *testing.T) {
	t.Parallel()
	for _, api := range []string{"https://${HOST}/v1", "https://api.example.com/${TENANT}/v1"} {
		catalogue := extract(t,
			`{"templated":{"npm":"@ai-sdk/t","api":"`+api+`","models":{"m-1":{"family":"f"}}}}`)

		provider := catalogue.Providers["templated"]
		require.Empty(t, provider.APIHost, api)
		require.Empty(t, provider.APIPath, api)
		require.Equal(t, "@ai-sdk/t", provider.NPM)
		require.Equal(t, []string{"m-1"}, provider.Models)
		require.Equal(t, []string{"f"}, provider.Families)
	}
}

func TestExtractIsDeterministic(t *testing.T) {
	t.Parallel()
	raw := `{"b":{"models":{"y":{},"x":{}}},"a":{"models":{"z":{"family":"q"},"w":{"family":"p"}}}}`

	first, err := Extract([]byte(raw), sourceURL, fetchedAt, fixtureSHA)
	require.NoError(t, err)
	second, err := Extract([]byte(raw), sourceURL, fetchedAt, fixtureSHA)
	require.NoError(t, err)

	require.True(t, bytes.Equal(first, second))
	require.Less(t, strings.Index(string(first), `"a"`), strings.Index(string(first), `"b"`))
	require.Equal(t, []string{"w", "z"}, extract(t, raw).Providers["a"].Models)
}

func TestExtractRecordsProvenance(t *testing.T) {
	t.Parallel()

	catalogue := extract(t, upstreamFixture)

	require.Equal(t, sourceURL, catalogue.Source)
	require.True(t, fetchedAt.Equal(catalogue.FetchedAt))
	require.Equal(t, fixtureSHA, catalogue.SourceSHA256)
}

func TestExtractRejectsAnAPIURLWithoutAnHTTPSHostOrALoopbackHTTPHost(t *testing.T) {
	t.Parallel()
	for _, api := range []string{"https:///v1", "ftp://localhost/v1", "http://10.0.0.1/v1"} {
		raw := `{"p":{"npm":"x","api":"` + api + `","models":{}}}`

		_, err := Extract([]byte(raw), sourceURL, fetchedAt, fixtureSHA)

		require.Error(t, err, api)
	}
}

func TestExtractRecordsNoPathForARootAPIURL(t *testing.T) {
	t.Parallel()
	for _, api := range []string{"https://api.example.com", "https://api.example.com/"} {
		catalogue := extract(t, `{"p":{"npm":"x","api":"`+api+`","models":{}}}`)

		require.Empty(t, catalogue.Providers["p"].APIPath, api)
	}
}

func TestExtractListsEachNamedFamilyOnce(t *testing.T) {
	t.Parallel()

	catalogue := extract(t, `{"p":{"npm":"x","models":{"a":{"family":"f"},"b":{"family":"f"},"c":{}}}}`)

	require.Equal(t, []string{"f"}, catalogue.Providers["p"].Families)
}

func TestExtractIndentsAndWrapsItsErrors(t *testing.T) {
	t.Parallel()

	out, err := Extract([]byte(upstreamFixture), sourceURL, fetchedAt, fixtureSHA)
	require.NoError(t, err)
	require.Contains(t, string(out), "\n  \"source\"")
	_, err = Extract([]byte(`{`), sourceURL, fetchedAt, fixtureSHA)
	var syntaxErr *json.SyntaxError
	require.ErrorAs(t, err, &syntaxErr)
	_, err = Extract([]byte(`{"p":{"api":"https://exa mple.com/"}}`), sourceURL, fetchedAt, fixtureSHA)
	var urlErr *url.Error
	require.ErrorAs(t, err, &urlErr)
}

func TestExtractRejectsAnEmptyProviderRecord(t *testing.T) {
	t.Parallel()
	for name, record := range map[string]string{
		"null":  `null`,
		"empty": `{}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			raw := `{"gone":` + record + `,"kept":{"npm":"@ai-sdk/kept","models":{"m-1":{}}}}`

			_, err := Extract([]byte(raw), sourceURL, fetchedAt, fixtureSHA)

			require.ErrorContains(t, err, "provider gone has an empty record")
		})
	}
}

func TestExtractKeepsAHostlessProvider(t *testing.T) {
	t.Parallel()

	catalogue := extract(t, `{"hostless":{"npm":"@ai-sdk/openai-compatible","models":{"m-1":{}}}}`)

	require.Equal(t, "@ai-sdk/openai-compatible", catalogue.Providers["hostless"].NPM)
	require.Empty(t, catalogue.Providers["hostless"].APIHost)
}

func TestExtractKeepsAProviderRecordNamingAnyOneField(t *testing.T) {
	t.Parallel()
	for name, record := range map[string]string{
		"npm":    `{"npm":"@ai-sdk/x"}`,
		"api":    `{"api":"https://api.x.example/v1"}`,
		"models": `{"models":{"m-1":{}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			catalogue := extract(t, `{"x":`+record+`}`)

			require.Contains(t, catalogue.Providers, "x")
		})
	}
}
