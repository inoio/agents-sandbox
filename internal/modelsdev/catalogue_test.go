package modelsdev

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

const (
	knownProvider  = "anthropic"
	knownModel     = "claude-sonnet-5"
	knownFamily    = "claude-opus"
	otherProvider  = "openai"
	sourceURL      = "https://models.dev/api.json"
	absentProvider = "no-such-provider"
)

func fixtureTime() time.Time {
	return time.Date(2026, time.December, 12, 9, 30, 0, 0, time.UTC)
}

func fixtureSHA256() string {
	return strings.Repeat("ab", sha256.Size)
}

func encodeCatalogue(t *testing.T, catalogue Catalogue) []byte {
	t.Helper()
	data, err := json.Marshal(catalogue)
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	return data
}

func documentWithout(t *testing.T, field string, value any) []byte {
	t.Helper()
	var document map[string]any
	if err := json.Unmarshal(encodeCatalogue(t, Catalogue{
		Source:       sourceURL,
		SourceSHA256: fixtureSHA256(),
		FetchedAt:    fixtureTime(),
		Providers:    map[string]Provider{},
	}), &document); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	document[field] = value
	data, err := json.Marshal(document)
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	return data
}

// documentMissingCatalogueField drops a field from a complete catalogue
// document, so the refusal cases are the field's absence and not a decode error.
func documentMissingCatalogueField(t *testing.T, field string) []byte {
	t.Helper()
	var document map[string]any
	if err := json.Unmarshal(encodeCatalogue(t, Catalogue{
		Source:       sourceURL,
		SourceSHA256: fixtureSHA256(),
		FetchedAt:    fixtureTime(),
		Providers:    map[string]Provider{},
	}), &document); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	delete(document, field)
	data, err := json.Marshal(document)
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	return data
}

func TestParseRejectsMissingProvenance(t *testing.T) {
	complete := Catalogue{
		Source:       sourceURL,
		SourceSHA256: fixtureSHA256(),
		FetchedAt:    fixtureTime(),
		Providers:    map[string]Provider{},
	}
	if _, err := Parse(encodeCatalogue(t, complete)); err != nil {
		t.Fatalf("Parse(complete document) error = %v, want nil", err)
	}

	for _, field := range []string{"source", "sourceSha256", "fetchedAt"} {
		t.Run("missing "+field, func(t *testing.T) {
			if _, err := Parse(documentMissingCatalogueField(t, field)); err == nil {
				t.Fatalf("Parse() error = nil, want a refusal for a document without %s", field)
			}
		})
	}
	for _, field := range []string{"source", "sourceSha256"} {
		t.Run("empty "+field, func(t *testing.T) {
			if _, err := Parse(documentWithout(t, field, "")); err == nil {
				t.Fatalf("Parse() error = nil, want a refusal for an empty %s", field)
			}
		})
	}
	t.Run("zero fetchedAt", func(t *testing.T) {
		if _, err := Parse(documentWithout(t, "fetchedAt", time.Time{})); err == nil {
			t.Fatal("Parse() error = nil, want a refusal for a zero fetchedAt")
		}
	})
}

func TestPinLoadsTheCheckedInCatalogue(t *testing.T) {
	catalogue := Pin()
	if len(catalogue.Providers) == 0 {
		t.Fatal("Pin() has no providers, want the checked-in catalogue")
	}
	if catalogue.FetchedAt.IsZero() {
		t.Error("Pin().FetchedAt is zero, want the recorded fetch time")
	}
	if len(catalogue.SourceSHA256) != 2*sha256.Size {
		t.Fatalf("Pin().SourceSHA256 = %q, want a 64-character hex digest", catalogue.SourceSHA256)
	}
	if _, err := hex.DecodeString(catalogue.SourceSHA256); err != nil {
		t.Errorf("Pin().SourceSHA256 = %q, want hex: %v", catalogue.SourceSHA256, err)
	}
	if !strings.HasPrefix(catalogue.Source, "https://") {
		t.Errorf("Pin().Source = %q, want the https feed URL", catalogue.Source)
	}
}

func TestPinIsStableAcrossCalls(t *testing.T) {
	first, second := Pin(), Pin()
	if first != second {
		t.Error("Pin() returned two catalogues, want the one parsed once")
	}
}

func TestProviderLookups(t *testing.T) {
	catalogue := Pin()
	provider, ok := catalogue.ProviderFor(knownProvider)
	if !ok {
		t.Fatalf("ProviderFor(%q) = not found, want the pinned provider", knownProvider)
	}
	if len(provider.Models) == 0 {
		t.Errorf("ProviderFor(%q) has no models, want the pinned model list", knownProvider)
	}
	if _, ok := catalogue.ProviderFor(absentProvider); ok {
		t.Errorf("ProviderFor(%q) = found, want not found", absentProvider)
	}
	if !catalogue.HasModel(knownProvider, knownModel) {
		t.Errorf("HasModel(%q, %q) = false, want the pinned model", knownProvider, knownModel)
	}

	other, ok := catalogue.ProviderFor(otherProvider)
	if !ok || len(other.Models) == 0 {
		t.Fatalf("ProviderFor(%q) = %v, want a provider with models", otherProvider, ok)
	}
	if catalogue.HasModel(otherProvider, knownModel) {
		t.Errorf("HasModel(%q, %q) = true, want false for another provider's model", otherProvider, knownModel)
	}
	if catalogue.HasModel(knownProvider, "no-such-model") {
		t.Errorf("HasModel(%q, no-such-model) = true, want false", knownProvider)
	}

	if !catalogue.HasFamily(knownFamily) {
		t.Errorf("HasFamily(%q) = false, want a pinned family", knownFamily)
	}
	if catalogue.HasFamily("no-such-family") {
		t.Error("HasFamily(no-such-family) = true, want false")
	}
}

func TestProviderBasePath(t *testing.T) {
	tests := map[string]struct {
		catalogue Catalogue
		provider  string
		path      string
		ok        bool
	}{
		"https path": {
			catalogue: Catalogue{
				Providers: map[string]Provider{"gateway": {APIHost: "api.example.com", APIPath: "/v1"}},
			},
			provider: "gateway",
			path:     "/v1",
			ok:       true,
		},
		"bare host": {
			catalogue: Catalogue{Providers: map[string]Provider{"bare": {APIHost: "api.example.com"}}},
			provider:  "bare",
			path:      "",
			ok:        true,
		},
		"trailing slash removed": {
			catalogue: Catalogue{Providers: map[string]Provider{"slashed": {APIPath: "/openai/v1/"}}},
			provider:  "slashed",
			path:      "/openai/v1",
			ok:        true,
		},
		"unknown provider": {
			catalogue: Catalogue{Providers: map[string]Provider{"gateway": {APIPath: "/v1"}}},
			provider:  "absent",
			ok:        false,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			path, ok := tc.catalogue.ProviderBasePath(tc.provider)
			if ok != tc.ok {
				t.Fatalf("ProviderBasePath(%q) ok = %v, want %v", tc.provider, ok, tc.ok)
			}
			if path != tc.path {
				t.Errorf("ProviderBasePath(%q) = %q, want %q", tc.provider, path, tc.path)
			}
		})
	}
}
