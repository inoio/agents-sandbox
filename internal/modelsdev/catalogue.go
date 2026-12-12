// Package modelsdev supplies the pinned models.dev catalogue the transfer
// policies read. The catalogue is generated into data/catalogue.json, embedded
// in the launcher, and never fetched at run time.
package modelsdev

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// Catalogue is the launcher-owned extract of https://models.dev/api.json. It
// holds only what the policies read; prices, limits, and display names are
// dropped, so a refresh widens an id domain and nothing else. The generator
// that writes data/catalogue.json sorts every list.
type Catalogue struct {
	Source       string              `json:"source"`
	FetchedAt    time.Time           `json:"fetchedAt"`
	SourceSHA256 string              `json:"sourceSha256"`
	Providers    map[string]Provider `json:"providers"`
}

// Provider is one models.dev provider as the policies see it. APIHost and
// APIPath are empty when the provider publishes no API URL or a templated one.
type Provider struct {
	NPM      string   `json:"npm"`
	APIHost  string   `json:"apiHost"`
	APIPath  string   `json:"apiPath"`
	Models   []string `json:"models"`
	Families []string `json:"families"`
}

// Parse decodes a catalogue document. The provenance fields are required: a
// catalogue that cannot name its source, its fetch time, and the source's
// digest cannot be reviewed or refreshed.
func Parse(data []byte) (*Catalogue, error) {
	var catalogue Catalogue
	if err := json.Unmarshal(data, &catalogue); err != nil {
		return nil, fmt.Errorf("decode catalogue: %w", err)
	}
	if err := catalogue.validateProvenance(); err != nil {
		return nil, err
	}
	return &catalogue, nil
}

func (c *Catalogue) validateProvenance() error {
	switch {
	case c.Source == "":
		return errors.New("decode catalogue: missing source")
	case c.SourceSHA256 == "":
		return errors.New("decode catalogue: missing sourceSha256")
	case c.FetchedAt.IsZero():
		return errors.New("decode catalogue: missing fetchedAt")
	}
	return nil
}

// Pin returns the catalogue embedded at build time. A checked-in catalogue
// that does not parse is a build-time invariant, so Pin panics rather than
// returning an error every caller would only propagate.
func Pin() *Catalogue {
	return pinnedCatalogue()
}

var pinnedCatalogue = sync.OnceValue(func() *Catalogue {
	catalogue, err := Parse(embeddedCatalogue)
	if err != nil {
		panic(fmt.Sprintf("modelsdev: the embedded catalogue does not parse: %v", err))
	}
	return catalogue
})

// ProviderFor returns the provider the catalogue publishes under id.
func (c *Catalogue) ProviderFor(id string) (Provider, bool) {
	provider, ok := c.Providers[id]
	return provider, ok
}

// HasModel reports whether the catalogue publishes model under provider.
func (c *Catalogue) HasModel(provider, model string) bool {
	entry, ok := c.ProviderFor(provider)
	if !ok {
		return false
	}
	return slices.Contains(entry.Models, model)
}

// HasFamily reports whether any provider publishes a model of family.
func (c *Catalogue) HasFamily(family string) bool {
	for _, provider := range c.Providers {
		if slices.Contains(provider.Families, family) {
			return true
		}
	}
	return false
}

// ProviderBasePath returns the path a provider's published API URL carries,
// with any trailing slash removed. ok is false for an unknown provider; a
// provider with no path (or no API URL) yields an empty path and ok.
func (c *Catalogue) ProviderBasePath(provider string) (string, bool) {
	entry, ok := c.ProviderFor(provider)
	if !ok {
		return "", false
	}
	return strings.TrimSuffix(entry.APIPath, "/"), true
}
