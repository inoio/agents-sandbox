package secretshape

import (
	"slices"
	"testing"
	"time"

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

// TestLeafSecretKeyLeaksValue pins the leaf-only markers: auth, cookie and
// session hold a credential only as a direct raw string.
func TestLeafSecretKeyLeaksValue(t *testing.T) {
	require.True(t, leafSecretKeyLeaksValue("auth", "sk-live-abcdefgh"))
	require.True(t, leafSecretKeyLeaksValue("sessionCookie", "abc123"))
	require.False(t, leafSecretKeyLeaksValue("auth", "${AUTH_REF}"))
	require.False(t, leafSecretKeyLeaksValue("auth", ""))
	require.False(t, leafSecretKeyLeaksValue("auth", map[string]any{"selectedType": "oauth"}))
	require.False(t, leafSecretKeyLeaksValue("model", "gpt-5"))
}

// TestEntryLeaksValueJudgesASecretTableByItsOwnRule pins that an env, header,
// or query table is judged by its table rule alone, not by the key walks.
func TestEntryLeaksValueJudgesASecretTableByItsOwnRule(t *testing.T) {
	require.True(t, EntryLeaksValue("headers", map[string]any{"X-Api-Token": "sk-live-abcdefgh"}))
	require.False(t, EntryLeaksValue("headers", map[string]any{"Accept": "application/json"}))
	require.True(t, EntryLeaksValue("query_params", map[string]any{"sig": "abcdef0123456789"}))
	require.False(t, EntryLeaksValue("query_params", map[string]any{"api-version": "2024-02-01"}))
}

// TestTableLeaksValueJudgesQueryParams pins the query-table rule: a parameter
// is a credential under any name unless it is a known safe one or a placeholder.
func TestTableLeaksValueJudgesQueryParams(t *testing.T) {
	require.True(t, TableLeaksValue("query_params", map[string]any{"sig": "abcdef0123456789"}))
	require.False(t, TableLeaksValue("query_params", map[string]any{"format": "json", "version": "2"}))
	require.False(t, TableLeaksValue("query_params", map[string]any{"sig": "${SIG}"}))
	require.True(t, IsSecretTable("query_params", map[string]any{"sig": "x"}))
	require.False(t, IsSecretTable("query_params", "not a table"))
}

// TestHoldsRawSecretStringTreatsAnUnquotedTimestampAsRaw pins that a non-number
// scalar such as a parsed date is a raw value even where numbers are allowed,
// while a number is exempt only when allowed.
func TestHoldsRawSecretStringTreatsAnUnquotedTimestampAsRaw(t *testing.T) {
	timestamp := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	require.True(t, holdsRawSecretString(timestamp, true))
	require.True(t, holdsRawSecretString(timestamp, false))
	require.True(t, holdsRawSecretString(42, false))
	require.False(t, holdsRawSecretString(42, true))
	require.False(t, holdsRawSecretString(true, false))
	require.False(t, holdsRawSecretString(nil, false))
}

// TestIsUndeclaredSecretValue pins the value rule: blank and references are not
// secrets, a number word is exempt only with allowNumbers.
func TestIsUndeclaredSecretValue(t *testing.T) {
	require.False(t, isUndeclaredSecretValue("   ", false))
	require.False(t, isUndeclaredSecretValue("", true))
	require.False(t, isUndeclaredSecretValue("31999", true))
	require.True(t, isUndeclaredSecretValue("31999", false))
	require.False(t, isUndeclaredSecretValue("${REF}", false))
	require.True(t, isUndeclaredSecretValue("sk-raw", true))
}

// TestLooksLikeSecretShapedKeyMatchesAMarkerEndingInS pins that a marker whose
// own spelling ends in S (pass) matches, and that a run-together apikey and its
// plural match as markers.
func TestLooksLikeSecretShapedKeyMatchesAMarkerEndingInS(t *testing.T) {
	for _, key := range []string{"pass", "dbPass", "apikey", "apikeys", "ApiKeys"} {
		require.Truef(t, looksLikeSecretShapedKey(key), "%q is secret-shaped", key)
	}
}

// TestNamesAStoredSecretSkipsLeadingNonMarkerSegments pins that the walk goes on
// past a non-marker segment and that a lone token beside MAX or COUNT is a count.
func TestNamesAStoredSecretSkipsLeadingNonMarkerSegments(t *testing.T) {
	for key, want := range map[string]bool{
		"model_api_key": true, "my_password": true, "max_token": false, "maxToken": false,
		"token_count": false, "count_token": false, "user_access_token": true,
	} {
		require.Equalf(t, want, NamesAStoredSecret(key), "NamesAStoredSecret(%q)", key)
	}
}

// TestDecodedHoldsUndeclaredSecretValueWalksArrayAndStringForms pins each way a
// decoded array or string leaks: a secret-named flag and its value, a NAME=value
// assignment, a nested leaf, and a secret-shaped string.
func TestDecodedHoldsUndeclaredSecretValueWalksArrayAndStringForms(t *testing.T) {
	require.True(t, DecodedHoldsUndeclaredSecretValue([]any{"--api-key", "sk-raw-abcdefgh"}))
	require.True(t, DecodedHoldsUndeclaredSecretValue([]any{"ordinary", "API_KEY=sk-live-abcdefgh"}))
	require.True(t, DecodedHoldsUndeclaredSecretValue([]any{"ordinary", []any{map[string]any{"password": "hunter2"}}}))
	require.False(t, DecodedHoldsUndeclaredSecretValue([]any{"ordinary", "--verbose"}))
	require.True(t, DecodedHoldsUndeclaredSecretValue("sk-ant-api03-abcdefghijkl"))
	require.False(t, DecodedHoldsUndeclaredSecretValue("ordinary text"))
}

// TestEntryLeaksValueTableRuleOverridesTheKeyWalks pins that a header table is
// judged by its own rule alone: a placeholder-only Authorization value is safe
// there although the same value under a plain key would leak.
func TestEntryLeaksValueTableRuleOverridesTheKeyWalks(t *testing.T) {
	require.False(t, EntryLeaksValue("headers", map[string]any{"Authorization": "Bearer ${TOKEN}"}))
	require.True(t, EntryLeaksValue("auth", "hunter2hunter"))
	require.False(t, EntryLeaksValue("auth", "${AUTH_REF}"))
}

// TestSecretKeyLeaksValueThreadsNumberContext pins that a number is cleared only
// under a key that names a count, never under one that names a stored secret.
func TestSecretKeyLeaksValueThreadsNumberContext(t *testing.T) {
	require.False(t, secretKeyLeaksValue("maxTokens", 4096))
	require.False(t, secretKeyLeaksValue("MAX_THINKING_TOKENS", "31999"))
	require.True(t, secretKeyLeaksValue("api_key", 4096))
	require.True(t, secretKeyLeaksValue("access_token", "31999"))
}

// TestHoldsRawSecretStringWalksLists pins the list walk: any raw element makes
// the list a leak, an all-reference list is not one.
func TestHoldsRawSecretStringWalksLists(t *testing.T) {
	require.True(t, holdsRawSecretString([]any{"sk-raw"}, false))
	require.True(t, holdsRawSecretString([]any{"${A}", "sk-raw"}, false))
	require.False(t, holdsRawSecretString([]any{"${A}", "${B}"}, false))
	require.False(t, holdsRawSecretString([]any{}, false))
	require.False(t, holdsRawSecretString(1.5, true))
	require.False(t, holdsRawSecretString(int64(7), true))
}

// TestNamesAStoredSecretFindsASecretMarkerAfterACountToken pins that a count
// token does not end the walk: max_token_password still names a stored secret.
func TestNamesAStoredSecretFindsASecretMarkerAfterACountToken(t *testing.T) {
	require.True(t, NamesAStoredSecret("max_token_password"))
}

// TestDecodedHoldsUndeclaredSecretValueFlagsAnAssignmentElement pins that an
// array element NAME=value leaks by the env rule although neither the command
// scan nor the string rule flags it.
func TestDecodedHoldsUndeclaredSecretValueFlagsAnAssignmentElement(t *testing.T) {
	require.True(t, DecodedHoldsUndeclaredSecretValue([]any{"DB_PASSWORD=abc"}))
	require.False(t, DecodedHoldsUndeclaredSecretValue([]any{"DB_HOST=db.internal"}))
}

// TestLooksLikeSecretShapedKeyMatchesAnApiKeyThatSegmentsApart pins the
// whole-key match on the normalized form: a spelling whose camelCase or
// separator segmentation splits apikey apart is still an API key.
func TestLooksLikeSecretShapedKeyMatchesAnApiKeyThatSegmentsApart(t *testing.T) {
	for _, key := range []string{"apiKeY", "a-p-i-k-e-y", "a_p_i_k_e_y_s", "API-KEY"} {
		require.Truef(t, looksLikeSecretShapedKey(key), "%q is secret-shaped", key)
	}
	require.True(t, EntryLeaksValue("apiKeY", "hunter2hunter"))
	require.True(t, EntryLeaksValue("a-p-i-k-e-y", "hunter2hunter"))
}

func TestCredentialStoreSelectionIsNoLeak(t *testing.T) {
	t.Parallel()
	for key, stores := range map[string][]string{
		CredentialStoreKey:    {"file", "keyring", "auto", "ephemeral"},
		MCPCredentialStoreKey: {"auto", "file", "keyring"},
	} {
		for _, store := range stores {
			if !slices.Contains(CredentialStores(key), store) {
				t.Errorf("CredentialStores(%q) lacks %q", key, store)
			}
			if EntryLeaksValue(key, store) {
				t.Errorf("EntryLeaksValue(%q, %q) = true", key, store)
			}
		}
	}
	for key, value := range map[string]any{
		CredentialStoreKey:    "hunter2hunter2",
		MCPCredentialStoreKey: "ephemeral",
		"credentials_store":   "file",
	} {
		if !EntryLeaksValue(key, value) {
			t.Errorf("EntryLeaksValue(%q, %v) = false", key, value)
		}
	}
}
