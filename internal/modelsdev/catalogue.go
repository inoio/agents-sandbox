// Package modelsdev holds the pinned models.dev catalogue the strict transfer
// policies read: per provider, its npm package, API host and base path, model
// ids, and model families. It is embedded and never fetched at run time.
package modelsdev

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/secretshape"
)

// Catalogue is the pinned extract of models.dev with its provenance.
type Catalogue struct {
	Source       string              `json:"source"`
	FetchedAt    time.Time           `json:"fetchedAt"`
	SourceSHA256 string              `json:"sourceSha256"`
	Providers    map[string]Provider `json:"providers"`
}

// Provider is the policy-relevant part of one models.dev provider. APIHost and
// APIPath are empty for a provider whose API URL is templated or absent.
type Provider struct {
	NPM      string   `json:"npm"`
	APIHost  string   `json:"apiHost"`
	APIPath  string   `json:"apiPath"`
	Models   []string `json:"models"`
	Families []string `json:"families"`
}

//go:embed data/catalogue.json
var pinned []byte

var pin = sync.OnceValue(func() *Catalogue { return mustParsePinned(pinned) })

// mustParsePinned parses the checked-in catalogue; one that does not parse is
// a broken build, so it panics.
func mustParsePinned(data []byte) *Catalogue {
	catalogue, err := Parse(data)
	if err != nil {
		panic(fmt.Sprintf("modelsdev: the checked-in catalogue does not parse: %v", err))
	}
	return catalogue
}

// Pin returns the checked-in catalogue.
func Pin() *Catalogue { return pin() }

// Parse decodes a catalogue and requires its provenance and at least one
// provider, none of them an empty record.
func Parse(data []byte) (*Catalogue, error) {
	var catalogue Catalogue
	if err := json.Unmarshal(data, &catalogue); err != nil {
		return nil, fmt.Errorf("decode the models.dev catalogue: %w", err)
	}
	if catalogue.SourceSHA256 == "" || catalogue.FetchedAt.IsZero() {
		return nil, errors.New("the models.dev catalogue records no source digest or fetch time")
	}
	if len(catalogue.Providers) == 0 {
		return nil, errors.New("the models.dev catalogue lists no provider")
	}
	for _, id := range slices.Sorted(maps.Keys(catalogue.Providers)) {
		if catalogue.Providers[id].empty() {
			return nil, fmt.Errorf("the models.dev catalogue's provider %s has an empty record", id)
		}
	}
	return &catalogue, nil
}

// empty reports whether the record names nothing a policy could check: a null
// or empty upstream record. A provider with no API host is still eligible.
func (p Provider) empty() bool {
	return p.NPM == "" && p.APIHost == "" && p.APIPath == "" && len(p.Models) == 0 && len(p.Families) == 0
}

// keyHeaders are the request headers opencode2's reviewed provider packages
// send an API key in. One list serves them all: a provider's models may use
// different packages against one host.
var keyHeaders = []string{"api-key", "authorization", "x-api-key", "x-goog-api-key"}

// reviewedKeyPackages are the packages reviewed to send their key in one of
// keyHeaders.
var reviewedKeyPackages = []string{
	"@ai-sdk/anthropic", "@ai-sdk/azure", "@ai-sdk/cerebras", "@ai-sdk/cohere", "@ai-sdk/deepinfra",
	"@ai-sdk/google", "@ai-sdk/groq", "@ai-sdk/mistral", "@ai-sdk/openai", "@ai-sdk/openai-compatible",
	"@ai-sdk/togetherai", "@ai-sdk/xai", "@openrouter/ai-sdk-provider",
}

// KeyHeaders returns the headers an imported API key is limited to.
func KeyHeaders() []string { return slices.Clone(keyHeaders) }

// KeyHeadersFor returns KeyHeaders for a provider whose package is reviewed,
// and nil for any other, whose key stays unlimited. A provider outside the
// catalogue uses the OpenAI-compatible package. The id may be spelled without
// "-" and "_".
func (c *Catalogue) KeyHeadersFor(provider string) []string {
	wanted := secretshape.NormalizeToken(provider)
	for id, known := range c.Providers {
		if secretshape.NormalizeToken(id) == wanted && !slices.Contains(reviewedKeyPackages, known.NPM) {
			return nil
		}
	}
	return KeyHeaders()
}

// ListedKeyHeadersFor is KeyHeadersFor for a listed provider's key that only
// that provider's own host receives, and nil otherwise: an unlisted provider or
// a gateway may take the key in a header of its own.
func (c *Catalogue) ListedKeyHeadersFor(provider string, hosts []string) []string {
	wanted := secretshape.NormalizeToken(provider)
	for id := range c.Providers {
		if secretshape.NormalizeToken(id) != wanted {
			continue
		}
		// A provider without a fixed host has no own host, so every host is foreign.
		own, _ := c.OwnHost(id)
		isForeign := func(host string) bool { return !strings.EqualFold(host, own) }
		if len(hosts) == 0 || slices.ContainsFunc(hosts, isForeign) {
			return nil
		}
		return c.KeyHeadersFor(provider)
	}
	return nil
}

// OwnHost returns the reviewed host of a provider without a base URL: the
// catalogue's API host, else the reviewed SDK default host.
func (c *Catalogue) OwnHost(provider string) (string, bool) {
	known, _ := c.ProviderFor(provider)
	if known.APIHost == "" {
		return DefaultHost(provider)
	}
	host := strings.ToLower(known.APIHost)
	if hostname, _, err := net.SplitHostPort(host); err == nil {
		host = hostname
	}
	return host, true
}

// ProviderFor returns the provider with id.
func (c *Catalogue) ProviderFor(id string) (Provider, bool) {
	provider, ok := c.Providers[id]
	return provider, ok
}

// HasModel reports whether provider lists model.
func (c *Catalogue) HasModel(provider, model string) bool {
	return slices.Contains(c.Providers[provider].Models, model)
}

// HasFamily reports whether any provider lists a model of family.
func (c *Catalogue) HasFamily(family string) bool {
	for _, provider := range c.Providers {
		if slices.Contains(provider.Families, family) {
			return true
		}
	}
	return false
}
