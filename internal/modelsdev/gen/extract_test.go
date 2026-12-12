package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/modelsdev"
)

const (
	fixtureSourceURL  = "https://models.dev/api.json"
	fixtureSourceHash = "0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c4b5a69788796a5b4c3d2e1f0"
)

func fixtureFetchedAt() time.Time {
	return time.Date(2026, time.December, 12, 9, 30, 0, 0, time.UTC)
}

// policyFeedFixture carries one provider with every field models.dev publishes
// beside the policy ones, so a test can show the extractor drops them.
const policyFeedFixture = `{
  "example": {
    "id": "example",
    "name": "Example Display Name",
    "npm": "@ai-sdk/openai-compatible",
    "api": "https://api.example.com/v1",
    "env": ["EXAMPLE_API_KEY"],
    "doc": "https://docs.example.com",
    "models": {
      "second-model": {
        "id": "second-model",
        "name": "Second Model",
        "family": "zeta",
        "cost": {"input": 1.5, "output": 7.5},
        "limit": {"context": 200000, "output": 64000}
      },
      "first-model": {
        "id": "first-model",
        "name": "First Model",
        "family": "alpha",
        "cost": {"input": 0.25},
        "limit": {"context": 128000}
      }
    }
  }
}`

func extractFixture(t *testing.T, feed string) *modelsdev.Catalogue {
	t.Helper()
	data, err := Extract([]byte(feed), fixtureSourceURL, fixtureFetchedAt(), fixtureSourceHash)
	if err != nil {
		t.Fatalf("Extract() error = %v", err)
	}
	catalogue, err := modelsdev.Parse(data)
	if err != nil {
		t.Fatalf("Parse(Extract()) error = %v", err)
	}
	return catalogue
}

func TestExtractKeepsOnlyPolicyFields(t *testing.T) {
	data, err := Extract([]byte(policyFeedFixture), fixtureSourceURL, fixtureFetchedAt(), fixtureSourceHash)
	if err != nil {
		t.Fatalf("Extract() error = %v", err)
	}
	catalogue, err := modelsdev.Parse(data)
	if err != nil {
		t.Fatalf("Parse(Extract()) error = %v", err)
	}

	provider, ok := catalogue.ProviderFor("example")
	if !ok {
		t.Fatalf("ProviderFor(%q) = not found, want the fixture provider", "example")
	}
	if provider.NPM != "@ai-sdk/openai-compatible" {
		t.Errorf("NPM = %q, want %q", provider.NPM, "@ai-sdk/openai-compatible")
	}
	if provider.APIHost != "api.example.com" {
		t.Errorf("APIHost = %q, want %q", provider.APIHost, "api.example.com")
	}
	if provider.APIPath != "/v1" {
		t.Errorf("APIPath = %q, want %q", provider.APIPath, "/v1")
	}
	if got, want := strings.Join(provider.Models, ","), "first-model,second-model"; got != want {
		t.Errorf("Models = %q, want %q (sorted)", got, want)
	}
	if got, want := strings.Join(provider.Families, ","), "alpha,zeta"; got != want {
		t.Errorf("Families = %q, want %q (sorted)", got, want)
	}

	for _, dropped := range []string{"Example Display Name", "Second Model", "\"cost\"", "1.5", "[7.5]", "\"limit\"", "200000", "EXAMPLE_API_KEY", "docs.example.com"} {
		if strings.Contains(string(data), dropped) {
			t.Errorf("output carries a non-policy field %s:\n%s", dropped, data)
		}
	}
}

func TestExtractRejectsANonLoopbackHTTPAPIURL(t *testing.T) {
	tests := map[string]string{
		"non-loopback http host": `{"relay": {"api": "http://api.relay.example/v1", "models": {}}}`,
		"public http IP":         `{"relay": {"api": "http://203.0.113.5:8080/v1", "models": {}}}`,
		"unparseable URL":        `{"relay": {"api": "https://api relay.example/v1", "models": {}}}`,
		"control byte in URL":    `{"relay": {"api": "https://api.relay.example/\u0001v1", "models": {}}}`,
	}
	for name, feed := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := Extract([]byte(feed), fixtureSourceURL, fixtureFetchedAt(), fixtureSourceHash)
			if err == nil {
				t.Fatalf("Extract() error = nil, want a refusal naming the provider")
			}
			if !strings.Contains(err.Error(), "relay") {
				t.Errorf("Extract() error = %q, want it to name the provider id %q", err, "relay")
			}
			if strings.Contains(err.Error(), "api.relay.example") {
				t.Errorf("Extract() error = %q, want it to omit the URL", err)
			}
		})
	}
}

func TestExtractAcceptsALoopbackHTTPAPIURL(t *testing.T) {
	tests := map[string]struct {
		api  string
		host string
		path string
	}{
		"localhost":     {api: "http://localhost:1234/v1", host: "localhost:1234", path: "/v1"},
		"IPv4 loopback": {api: "http://127.0.0.1:1234", host: "127.0.0.1:1234", path: ""},
		"IPv6 loopback": {api: "http://[::1]:1234", host: "[::1]:1234", path: ""},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			feed := `{"local": {"api": "` + tc.api + `", "models": {"local-model": {"family": "local"}}}}`
			catalogue := extractFixture(t, feed)
			provider, ok := catalogue.ProviderFor("local")
			if !ok {
				t.Fatalf("ProviderFor(%q) = not found, want the fixture provider", "local")
			}
			if provider.APIHost != tc.host {
				t.Errorf("APIHost = %q, want %q", provider.APIHost, tc.host)
			}
			if provider.APIPath != tc.path {
				t.Errorf("APIPath = %q, want %q", provider.APIPath, tc.path)
			}
		})
	}
}

func TestExtractKeepsAPolicyFieldFreeCatalogue(t *testing.T) {
	catalogue := extractFixture(t, `{"bare": {"models": {}}}`)
	if _, ok := catalogue.ProviderFor("bare"); !ok {
		t.Fatal("ProviderFor(bare) = not found, want a provider with no npm, api, or models kept")
	}
}

func TestExtractDropsATemplatedAPIURL(t *testing.T) {
	tests := map[string]string{
		"templated host":      "https://${HOST}/v1",
		"templated path":      "https://api.gateway.example/v1/${TENANT}",
		"bare placeholder":    "${GATEWAY_BASE_URL}/v1",
		"unclosed brace":      "https://api.gateway.example/v1/{tenant",
		"placeholder as host": "https://{host}/v1",
	}
	for name, api := range tests {
		t.Run(name, func(t *testing.T) {
			feed := `{"gateway": {"npm": "@ai-sdk/openai-compatible", "api": "` + api +
				`", "models": {"gateway-model": {"family": "gateway"}}}}`
			catalogue := extractFixture(t, feed)
			provider, ok := catalogue.ProviderFor("gateway")
			if !ok {
				t.Fatalf("ProviderFor(%q) = not found, want the provider kept", "gateway")
			}
			if provider.APIHost != "" || provider.APIPath != "" {
				t.Errorf(
					"APIHost/APIPath = %q/%q, want both empty for a templated URL",
					provider.APIHost,
					provider.APIPath,
				)
			}
			if provider.NPM != "@ai-sdk/openai-compatible" {
				t.Errorf("NPM = %q, want the provider's npm kept", provider.NPM)
			}
			if got, want := strings.Join(provider.Models, ","), "gateway-model"; got != want {
				t.Errorf("Models = %q, want %q", got, want)
			}
			if got, want := strings.Join(provider.Families, ","), "gateway"; got != want {
				t.Errorf("Families = %q, want %q", got, want)
			}
		})
	}
}

func TestExtractIsDeterministic(t *testing.T) {
	// The member order of the feed, its models, and its families is reversed in
	// the second half so a stable output cannot come from the input order.
	feed := `{
  "zulu": {"npm": "b-package", "api": "https://zulu.example/v1", "models": {
    "zz-model": {"family": "zebra"}, "aa-model": {"family": "antelope"}}},
  "alpha": {"npm": "a-package", "api": "https://alpha.example/v1/", "models": {
    "b-model": {"family": "beta"}, "a-model": {"family": "alpha"}}}
}`
	first, err := Extract([]byte(feed), fixtureSourceURL, fixtureFetchedAt(), fixtureSourceHash)
	if err != nil {
		t.Fatalf("first Extract() error = %v", err)
	}
	second, err := Extract([]byte(feed), fixtureSourceURL, fixtureFetchedAt(), fixtureSourceHash)
	if err != nil {
		t.Fatalf("second Extract() error = %v", err)
	}
	if string(first) != string(second) {
		t.Fatalf("two runs differ:\nfirst:\n%s\nsecond:\n%s", first, second)
	}

	catalogue, err := modelsdev.Parse(first)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	alpha, _ := catalogue.ProviderFor("alpha")
	if got, want := strings.Join(alpha.Models, ","), "a-model,b-model"; got != want {
		t.Errorf("alpha models = %q, want %q", got, want)
	}
	if got, want := strings.Join(alpha.Families, ","), "alpha,beta"; got != want {
		t.Errorf("alpha families = %q, want %q", got, want)
	}
	if alpha.APIPath != "/v1" {
		t.Errorf("APIPath = %q, want the trailing slash removed (%q)", alpha.APIPath, "/v1")
	}

	alphaIndex := strings.Index(string(first), `"alpha"`)
	zuluIndex := strings.Index(string(first), `"zulu"`)
	if alphaIndex < 0 || zuluIndex < 0 || alphaIndex > zuluIndex {
		t.Errorf("providers are not sorted in the output:\n%s", first)
	}
}

func TestExtractRecordsProvenance(t *testing.T) {
	data, err := Extract([]byte(policyFeedFixture), fixtureSourceURL, fixtureFetchedAt(), fixtureSourceHash)
	if err != nil {
		t.Fatalf("Extract() error = %v", err)
	}
	var document struct {
		Source       string    `json:"source"`
		FetchedAt    time.Time `json:"fetchedAt"`
		SourceSHA256 string    `json:"sourceSha256"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if document.Source != fixtureSourceURL {
		t.Errorf("source = %q, want %q", document.Source, fixtureSourceURL)
	}
	if !document.FetchedAt.Equal(fixtureFetchedAt()) {
		t.Errorf("fetchedAt = %s, want %s", document.FetchedAt, fixtureFetchedAt())
	}
	if document.SourceSHA256 != fixtureSourceHash {
		t.Errorf("sourceSha256 = %q, want %q", document.SourceSHA256, fixtureSourceHash)
	}
}

func TestExtractRejectsAMalformedFeed(t *testing.T) {
	if _, err := Extract([]byte(`{"broken": `), fixtureSourceURL, fixtureFetchedAt(), fixtureSourceHash); err == nil {
		t.Fatal("Extract() error = nil, want a refusal for a truncated feed")
	}
}
