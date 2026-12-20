package secretshape

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestLooksLikeSecretShapedKey pins the camelCase- and separator-aware marker
// match: every singular and plural marker segment matches, a key with no marker
// segment does not, and run-together apikey is matched as a whole.
func TestLooksLikeSecretShapedKey(t *testing.T) {
	secretShaped := []string{
		"api_key", "apiKey", "APIKEY", "accessToken", "access_token",
		"Authorization", "authorization", "clientSecret", "client_secret",
		"password", "PASSWORD", "credential", "privateKey", "bearerToken",
		"tokens", "refresh_tokens", "refreshTokens", "apiKeys", "API_KEYS",
		"secrets", "clientSecrets", "passwords", "credentials",
	}
	for _, key := range secretShaped {
		require.Truef(t, looksLikeSecretShapedKey(key), "%q is secret-shaped", key)
	}

	ordinary := []string{"model", "maxSize", "baseURL", "region", "timeout", "theme", "permission"}
	for _, key := range ordinary {
		require.Falsef(t, looksLikeSecretShapedKey(key), "%q is not secret-shaped", key)
	}
}

// TestHoldsRawSecretStringWalksAnyMap pins the map[any]any branch of the raw
// secret walk: a non-string key's descendant string is still inspected.
func TestHoldsRawSecretStringWalksAnyMap(t *testing.T) {
	require.True(t, holdsRawSecretString(map[any]any{1: "sk-raw"}, false))
	require.False(t, holdsRawSecretString(map[any]any{1: map[string]any{"a": "${REF}"}}, false))
}

// TestSecretKeyLeaksValueNeedsASecretShapedKey pins that the key test gates the
// value walk: an ordinary key holding a raw string is not a leak.
func TestSecretKeyLeaksValueNeedsASecretShapedKey(t *testing.T) {
	require.False(t, secretKeyLeaksValue("model", "sk-raw"))
}

// TestLooksLikeSecretShapedKeyRejectsANonMarkerPluralSegment pins that a
// non-marker segment ending in 'S' is not treated as a plural marker: status
// must not be secret-shaped.
func TestLooksLikeSecretShapedKeyRejectsANonMarkerPluralSegment(t *testing.T) {
	require.False(t, looksLikeSecretShapedKey("status"))
}

// TestKeySegments pins the word segmentation: separators and camelCase
// boundaries split segments, an empty segment between two separators is not
// emitted, and digits stay inside a segment.
func TestKeySegments(t *testing.T) {
	tests := []struct {
		key  string
		want []string
	}{
		{key: "a__b", want: []string{"A", "B"}},
		{key: "a_b", want: []string{"A", "B"}},
		{key: "a1b", want: []string{"A1B"}},
		{key: "accessToken", want: []string{"ACCESS", "TOKEN"}},
		{key: "API_KEY", want: []string{"API", "KEY"}},
		{key: "", want: nil},
	}
	for _, test := range tests {
		require.Equal(t, test.want, keySegments(test.key), "keySegments(%q)", test.key)
	}
}

func TestNamesAStoredSecret(t *testing.T) {
	for key, want := range map[string]bool{
		"tokens": false, "MAX_TOKENS": false, "token": false, "pass": true, "passwords": true, "dbPass": true,
		"pin": true, "apiKey": true, "model": false,
		"access_token": true, "apiToken": true, "refresh_tokens": false, "MAX_THINKING_TOKENS": false,
		"tokenCount": false, "max_output_tokens": false,
	} {
		if got := NamesAStoredSecret(key); got != want {
			t.Errorf("NamesAStoredSecret(%q) = %v, want %v", key, got, want)
		}
	}
}

// TestDecodedHoldsUndeclaredSecretValueWalksAnyMap pins the map[any]any branch:
// a secret-shaped string key with a raw value is a leak, and a non-string key
// whose descendant holds one is a leak too.
func TestDecodedHoldsUndeclaredSecretValueWalksAnyMap(t *testing.T) {
	require.True(t, DecodedHoldsUndeclaredSecretValue(map[any]any{"apiKey": "sk-raw"}))
	require.True(t, DecodedHoldsUndeclaredSecretValue(map[any]any{
		1: map[string]any{"apiKey": "sk-raw"},
	}))
	require.False(t, DecodedHoldsUndeclaredSecretValue(map[any]any{1: "ordinary"}))
}

// TestDecodedHoldsUndeclaredSecretValueWalksTopLevelArrays pins the []any branch
// of the undeclared-secret walk: a secret-shaped key inside a top-level array
// element is a leak.
func TestDecodedHoldsUndeclaredSecretValueWalksTopLevelArrays(t *testing.T) {
	require.True(t, DecodedHoldsUndeclaredSecretValue(
		[]any{map[string]any{"apiKey": "sk-raw"}},
	))
}

// TestDecodedHoldsUndeclaredSecretValueAnyMapIgnoresOrdinaryKeys pins the
// map[any]any branch's key test: a string key that is not secret-shaped does not
// leak even when it holds a raw string.
func TestDecodedHoldsUndeclaredSecretValueAnyMapIgnoresOrdinaryKeys(t *testing.T) {
	require.False(t, DecodedHoldsUndeclaredSecretValue(map[any]any{"model": "raw"}))
}
