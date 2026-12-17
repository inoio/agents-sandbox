package modelsdev

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestEveryHostlessProviderIsClassified fails a catalogue refresh that adds a
// provider without an API URL until a reviewer decides whether its SDK has one
// fixed default host (sdkDefaultHosts) or not (providersWithoutDefaultHost).
func TestEveryHostlessProviderIsClassified(t *testing.T) {
	t.Parallel()
	catalogue := Pin()
	for id, provider := range catalogue.Providers {
		if provider.APIHost != "" {
			continue
		}
		_, hasDefault := sdkDefaultHosts[id]
		withoutDefault := slices.Contains(providersWithoutDefaultHost, id)
		require.NotEqual(t, hasDefault, withoutDefault,
			"provider %q has no API host in the catalogue: add it to exactly one of sdkDefaultHosts "+
				"(after reading its SDK's default base URL) or providersWithoutDefaultHost", id)
	}
}

// TestEveryClassifiedProviderIsAHostlessCatalogueEntry fails when a refresh
// drops a provider or gives it an API URL, so no stale entry stays reviewed.
func TestEveryClassifiedProviderIsAHostlessCatalogueEntry(t *testing.T) {
	t.Parallel()
	catalogue := Pin()
	classified := slices.Clone(providersWithoutDefaultHost)
	for id, host := range sdkDefaultHosts {
		classified = append(classified, id)
		require.Equal(t, strings.ToLower(host), host, id)
		require.NotContains(t, host, ":", id)
		require.NotContains(t, host, "/", id)
	}
	for _, id := range classified {
		provider, ok := catalogue.ProviderFor(id)
		require.True(t, ok, "%q is classified but not in the pinned catalogue", id)
		require.Empty(t, provider.APIHost, "%q has a catalogue API host now: remove its classification", id)
	}
}

func TestDefaultHost(t *testing.T) {
	t.Parallel()

	host, ok := DefaultHost("anthropic")
	require.True(t, ok)
	require.Equal(t, "api.anthropic.com", host)
	for _, id := range []string{"azure", "openrouter", "no-such-provider"} {
		_, ok := DefaultHost(id)
		require.False(t, ok, id)
	}
}
