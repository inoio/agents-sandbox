package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/modelsdev"
)

// feedProvider is the part of a models.dev provider entry the policies read.
type feedProvider struct {
	NPM    string               `json:"npm"`
	API    string               `json:"api"`
	Models map[string]feedModel `json:"models"`
}

// feedModel carries only the model family; the feed also publishes names,
// prices, and limits, which none of the policies read.
type feedModel struct {
	Family string `json:"family"`
}

const catalogueIndent = "  "

// Extract keeps the policy fields of a models.dev feed (provider ids, npm,
// API host and path, model ids, families) and drops everything else, recording
// the feed's provenance. The output is deterministic: providers, models, and
// families are sorted, so a refresh's diff shows only real changes.
func Extract(raw []byte, sourceURL string, fetchedAt time.Time, sourceSHA256 string) ([]byte, error) {
	var feed map[string]feedProvider
	if err := json.Unmarshal(raw, &feed); err != nil {
		return nil, fmt.Errorf("decode models.dev feed: %w", err)
	}

	catalogue := &modelsdev.Catalogue{
		Source:       sourceURL,
		FetchedAt:    fetchedAt.UTC(),
		SourceSHA256: sourceSHA256,
		Providers:    make(map[string]modelsdev.Provider, len(feed)),
	}
	for id, entry := range feed {
		host, path, err := apiEndpoint(id, entry.API)
		if err != nil {
			return nil, err
		}
		catalogue.Providers[id] = modelsdev.Provider{
			NPM:      entry.NPM,
			APIHost:  host,
			APIPath:  path,
			Models:   sortedModels(entry.Models),
			Families: sortedFamilies(entry.Models),
		}
	}

	data, err := json.MarshalIndent(catalogue, "", catalogueIndent)
	if err != nil {
		return nil, fmt.Errorf("encode catalogue: %w", err)
	}
	return append(data, '\n'), nil
}

// apiEndpoint validates a provider's published API URL and returns its host
// and cleaned path. An empty URL contributes nothing. A templated URL (one
// carrying a `{` or `}` placeholder) contributes nothing either: the policies
// cannot compare a value against an unknown segment, and the feed uses such
// URLs for gateway-registered endpoints. An unparseable URL or a plaintext URL
// to a non-loopback host fails the extract with the provider id named, and
// never the URL, which the feed controls.
func apiEndpoint(providerID, api string) (string, string, error) {
	if api == "" {
		return "", "", nil
	}
	if strings.ContainsAny(api, "{}") {
		return "", "", nil
	}
	parsed, err := url.Parse(api)
	if err != nil {
		return "", "", fmt.Errorf("provider %q publishes an unparseable api URL", providerID)
	}
	switch parsed.Scheme {
	case "https":
	case "http":
		if !isLoopbackHost(parsed.Hostname()) {
			return "", "", fmt.Errorf("provider %q publishes a plaintext api URL to a non-loopback host", providerID)
		}
	default:
		return "", "", fmt.Errorf("provider %q publishes a non-HTTP api URL", providerID)
	}
	return parsed.Host, strings.TrimSuffix(parsed.Path, "/"), nil
}

// isLoopbackHost reports whether the host names this machine: `localhost` or a
// loopback IP. models.dev publishes such endpoints for local model servers
// (lmstudio and friends).
func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func sortedModels(models map[string]feedModel) []string {
	ids := make([]string, 0, len(models))
	for id := range models {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func sortedFamilies(models map[string]feedModel) []string {
	seen := make(map[string]struct{}, len(models))
	families := make([]string, 0, len(models))
	for _, model := range models {
		if model.Family == "" {
			continue
		}
		if _, ok := seen[model.Family]; ok {
			continue
		}
		seen[model.Family] = struct{}{}
		families = append(families, model.Family)
	}
	slices.Sort(families)
	return families
}
