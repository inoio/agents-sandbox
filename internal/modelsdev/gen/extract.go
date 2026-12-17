package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/modelsdev"
)

// upstreamProvider is the part of a models.dev provider the catalogue keeps.
type upstreamProvider struct {
	NPM    string                   `json:"npm"`
	API    string                   `json:"api"`
	Models map[string]upstreamModel `json:"models"`
}

// empty reports whether the record is null or names no package, API URL, or
// model.
func (p *upstreamProvider) empty() bool {
	return p == nil || (p.NPM == "" && p.API == "" && len(p.Models) == 0)
}

type upstreamModel struct {
	Family string `json:"family"`
}

// Extract reduces the models.dev document to the catalogue the policies read,
// with its provenance, deterministically: providers, models, and families
// sorted, two-space indented. An API URL must be https, or http to a loopback
// host; a templated one contributes no host and no path. A null or empty
// provider record is refused, so a broken feed cannot replace the pin.
func Extract(raw []byte, sourceURL string, fetchedAt time.Time, sourceSHA256 string) ([]byte, error) {
	var upstream map[string]*upstreamProvider
	if err := json.Unmarshal(raw, &upstream); err != nil {
		return nil, fmt.Errorf("decode the models.dev document: %w", err)
	}
	catalogue := modelsdev.Catalogue{
		Source:       sourceURL,
		FetchedAt:    fetchedAt.UTC(),
		SourceSHA256: sourceSHA256,
		Providers:    make(map[string]modelsdev.Provider, len(upstream)),
	}
	for _, id := range slices.Sorted(maps.Keys(upstream)) {
		provider := upstream[id]
		if provider.empty() {
			return nil, fmt.Errorf("provider %s has an empty record", id)
		}
		host, apiPath, err := apiEndpoint(provider.API)
		if err != nil {
			return nil, fmt.Errorf("provider %s: %w", id, err)
		}
		catalogue.Providers[id] = modelsdev.Provider{
			NPM:      provider.NPM,
			APIHost:  host,
			APIPath:  apiPath,
			Models:   slices.Sorted(maps.Keys(provider.Models)),
			Families: families(provider.Models),
		}
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetIndent("", "  ")
	// A catalogue of strings, string slices, and a time always encodes, and a
	// bytes.Buffer never fails a write.
	_ = encoder.Encode(catalogue)
	return out.Bytes(), nil
}

// apiEndpoint returns the host and cleaned path of an API URL. An empty or
// templated URL yields neither.
func apiEndpoint(api string) (string, string, error) {
	if api == "" || strings.ContainsAny(api, "{}") {
		return "", "", nil
	}
	parsed, err := url.Parse(api)
	if err != nil {
		return "", "", fmt.Errorf("API URL does not parse: %w", err)
	}
	switch {
	case parsed.Scheme == "https" && parsed.Host != "":
	case parsed.Scheme == "http" && isLoopback(parsed.Hostname()):
	default:
		return "", "", fmt.Errorf("API URL %q is neither https nor http to a loopback host", api)
	}
	cleaned := ""
	if parsed.Path != "" && parsed.Path != "/" {
		cleaned = path.Clean(parsed.Path)
	}
	return parsed.Host, cleaned, nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	// A host that is no IP parses to nil, which is no loopback address.
	return net.ParseIP(host).IsLoopback()
}

// families returns the distinct model families, sorted.
func families(models map[string]upstreamModel) []string {
	var found []string
	for _, model := range models {
		if model.Family != "" && !slices.Contains(found, model.Family) {
			found = append(found, model.Family)
		}
	}
	slices.Sort(found)
	return found
}
