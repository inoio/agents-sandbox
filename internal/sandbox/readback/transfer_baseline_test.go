package readback

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestBaselineReplacesAPolicyCredentialWithItsPlaceholder pins the capture
// transform's credential step: a literal the policy classifies at a credential
// path is replaced by the env-var placeholder, so the recorded snapshot never
// carries the value.
func TestBaselineReplacesAPolicyCredentialWithItsPlaceholder(t *testing.T) {
	policy := newTransferFixturePolicy().allow("provider.demo.options.baseURL")
	policy.static["provider.demo.options.apiKey"] = true
	restore := swapPolicyLookup(func(string) (TransferPolicy, bool) { return policy, true })
	t.Cleanup(restore)

	content := []byte(`{
  "provider": {"demo": {"options": {
    "baseURL": "https://api.example",
    "apiKey": "sk_live_abcdefghijklmnop"
  }}}
}`)
	sanitized, recordable := SanitizeBaseline("opencode.json", "fixture", content)
	require.True(t, recordable)
	require.Contains(t, string(sanitized), "${DEMO_API_KEY}")
	require.NotContains(t, string(sanitized), "sk_live_abcdefghijklmnop")
}

// TestBaselineRefusesAPolicyExcludedSecret pins that a secret-shaped literal the
// policy does not classify — a path it excludes, such as an MCP header — makes
// the snapshot unrecordable rather than writing the value.
func TestBaselineRefusesAPolicyExcludedSecret(t *testing.T) {
	restore := swapPolicyLookup(func(string) (TransferPolicy, bool) {
		return newTransferFixturePolicy(), true
	})
	t.Cleanup(restore)

	content := []byte(`{
  "mcp": {"demo": {"headers": {"Authorization": "Bearer abc123def456gh"}}}
}`)
	_, recordable := SanitizeBaseline("opencode.json", "fixture", content)
	require.False(t, recordable)
}

// TestBaselineAcceptsShapeCleanContentWithoutAPolicy pins the tier-only path: a
// harness with no reviewed policy applies the shape rules alone, and shape-clean
// content is recordable.
func TestBaselineAcceptsShapeCleanContentWithoutAPolicy(t *testing.T) {
	sanitized, recordable := SanitizeBaseline(
		"config.toml",
		"no-policy",
		[]byte("model = \"demo/model\"\n"),
	)
	require.True(t, recordable)
	require.Equal(t, "model = \"demo/model\"\n", string(sanitized))
}

// TestBaselineRefusesAShapeSecretWithoutAPolicy pins that the shape rules still
// refuse a raw credential when no policy names its path.
func TestBaselineRefusesAShapeSecretWithoutAPolicy(t *testing.T) {
	_, recordable := SanitizeBaseline(
		"config.json",
		"no-policy",
		[]byte(`{"provider":{"demo":{"options":{"apiKey":"sk_live_abcdefghijklmnop"}}}}`),
	)
	require.False(t, recordable)
}

// TestBaselineRefusesContentThatCannotBeParsed pins that an undecodable
// launcher document is unrecordable: the shape rules cannot be applied to it,
// so no raw content is persisted.
func TestBaselineRefusesContentThatCannotBeParsed(t *testing.T) {
	_, recordable := SanitizeBaseline("config.json", "no-policy", []byte("{not json"))
	require.False(t, recordable)
}
