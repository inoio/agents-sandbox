package readback

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
)

// TestRetainsCredentialValueUnknownFormat pins the fallback for a path whose
// extension configdecode does not know: only the literal check runs, so a
// value-free file is reported as retaining nothing.
func TestRetainsCredentialValueUnknownFormat(t *testing.T) {
	credentials := []Credential{{EnvVar: "OPENAI_API_KEY", Value: "sk-x"}}

	require.False(t, retainsCredentialValue(".config/opencode/notes.txt", "no secret here\n", credentials))
}

// TestDecodedHoldsCredentialValueFindsAKey pins the decoded walk's key check
// directly: a value held as a document key is found, and one absent from every
// key and leaf is not.
func TestDecodedHoldsCredentialValueFindsAKey(t *testing.T) {
	credentials := []Credential{{Value: `sk-a"b`}}
	document := map[string]any{`sk-a"b`: "x"}

	require.True(t, decodedHoldsCredentialValue(document, credentials))
	require.False(t, decodedHoldsCredentialValue(map[string]any{"other": "x"}, credentials))
}

// TestDecodedHoldsCredentialValueWalksAnyMap pins the map[any]any walk directly:
// a string key holding the value is found, a non-string key is not a value, and
// a map without the value is not reported (so the fix does not over-refuse).
func TestDecodedHoldsCredentialValueWalksAnyMap(t *testing.T) {
	credentials := []Credential{{Value: "sk-x"}}

	require.True(t, decodedHoldsCredentialValue(map[any]any{"sk-x": "y"}, credentials))
	require.False(t, decodedHoldsCredentialValue(map[any]any{1: "y", "other": "z"}, credentials))
}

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

// TestHoldsLaterYAMLDocument pins the multi-document decision directly: the
// marker is a document start only when nothing but blank lines and comments
// precedes it, and lines are split on every break go-yaml honours, not LF alone.
func TestHoldsLaterYAMLDocument(t *testing.T) {
	for name, tc := range map[string]struct {
		content string
		want    bool
	}{
		"one document":                     {"model: x\n", false},
		"comment then a document start":    {"# agent config\n---\nmodel: x\n", false},
		"blank lines then a start":         {"\n\n---\nmodel: x\n", false},
		"a start alone":                    {"---\nmodel: x\n", false},
		"a document start without content": {"---\n", false},
		"no content":                       {"", false},
		"comment only":                     {"# agent config\n", false},
		"second document":                  {"model: x\n---\nnote: y\n", true},
		"second start only":                {"model: x\n---\n", true},
		"document after a comment":         {"model: x\n# note\n---\nnote: y\n", true},
		"document end marker":              {"model: x\n...\n", true},
		"second document start":            {"---\n---\nnote: y\n", true},
		"second document start after header": {
			"# header\n---\n---\nnote: y\n",
			true,
		},
		// A stream whose lines end in a non-LF break is split the way go-yaml
		// splits it, so its later document marker is seen.
		"second document, CR-only breaks":     {"model: x\r---\rnote: y\r", true},
		"second document, NEL breaks":         {"model: x\u0085---\u0085note: y\u0085", true},
		"second document, LS breaks":          {"model: x\u2028---\u2028note: y\u2028", true},
		"second document, PS breaks":          {"model: x\u2029---\u2029note: y\u2029", true},
		"document end marker, CR-only":        {"model: x\r...\r", true},
		"start then second document, CR-only": {"---\r---\rnote: y\r", true},
		"single document, CR-only breaks":     {"model: x\rnote: y\r", false},
	} {
		if got := holdsLaterYAMLDocument(tc.content); got != tc.want {
			t.Errorf("%s: holdsLaterYAMLDocument(%q) = %v, want %v", name, tc.content, got, tc.want)
		}
	}
}

// TestHoldsUndeclaredSecretValueUnknownFormat pins the unknown-format fallback:
// a path configdecode does not know cannot be decoded, so nothing is reported.
func TestHoldsUndeclaredSecretValueUnknownFormat(t *testing.T) {
	require.False(t, holdsUndeclaredSecretValue("notes.txt", "anything: raw\n"))
}

// TestHoldsUndeclaredSecretValueUndecodableIsARefusal pins that a known format
// that does not parse reports true, so a secret cannot hide behind an
// undecodable document.
func TestHoldsUndeclaredSecretValueUndecodableIsARefusal(t *testing.T) {
	require.True(t, holdsUndeclaredSecretValue("opencode.jsonc", "not json"))
}

// TestRetainsCredentialValueUndecodableIsARetention pins that a known format
// that does not parse is reported as retaining a value: the decoded walk cannot
// run, so an escaped form cannot be ruled out.
func TestRetainsCredentialValueUndecodableIsARetention(t *testing.T) {
	require.True(t, retainsCredentialValue(
		"opencode.jsonc",
		"not json",
		[]Credential{{Value: "sk-x"}},
	))
}

// TestDecodedHoldsCredentialValueWalksArrays pins the array branch of the
// decoded walk: a value held inside an array is found.
func TestDecodedHoldsCredentialValueWalksArrays(t *testing.T) {
	require.True(t, decodedHoldsCredentialValue(
		[]any{"other", "sk-x"},
		[]Credential{{Value: "sk-x"}},
	))
}

// TestAnyMapHoldsCredentialValueWalksNonStringKeyChildren pins that a mapping
// with a non-string key still has its descendant values walked.
func TestAnyMapHoldsCredentialValueWalksNonStringKeyChildren(t *testing.T) {
	require.True(t, anyMapHoldsCredentialValue(
		map[any]any{1: "sk-x"},
		[]Credential{{Value: "sk-x"}},
	))
}

// TestDecodedHoldsUndeclaredSecretValueWalksAnyMap pins the map[any]any branch:
// a secret-shaped string key with a raw value is a leak, and a non-string key
// whose descendant holds one is a leak too.
func TestDecodedHoldsUndeclaredSecretValueWalksAnyMap(t *testing.T) {
	require.True(t, decodedHoldsUndeclaredSecretValue(map[any]any{"apiKey": "sk-raw"}))
	require.True(t, decodedHoldsUndeclaredSecretValue(map[any]any{
		1: map[string]any{"apiKey": "sk-raw"},
	}))
	require.False(t, decodedHoldsUndeclaredSecretValue(map[any]any{1: "ordinary"}))
}

// TestHoldsRawSecretStringWalksAnyMap pins the map[any]any branch of the raw
// secret walk: a non-string key's descendant string is still inspected.
func TestHoldsRawSecretStringWalksAnyMap(t *testing.T) {
	require.True(t, holdsRawSecretString(map[any]any{1: "sk-raw"}, false))
	require.False(t, holdsRawSecretString(map[any]any{1: map[string]any{"a": "${REF}"}}, false))
}

// TestHoldsUndeclaredSecretValueUnknownFormatIgnoresSecretShapedContent pins
// the unknown-format fallback: a path configdecode does not know cannot be
// decoded, so a secret-shaped key in its text is not reported (the caller
// decides the format policy).
func TestHoldsUndeclaredSecretValueUnknownFormatIgnoresSecretShapedContent(t *testing.T) {
	require.False(t, holdsUndeclaredSecretValue("notes.txt", `{"apiKey":"sk-raw"}`))
}

// TestRetainsCredentialValueFindsALiteralInAComment pins the literal half of the
// retention check: a value left in text the decoder discards (a comment) is
// still caught, because the literal content is searched as well.
func TestRetainsCredentialValueFindsALiteralInAComment(t *testing.T) {
	require.True(t, retainsCredentialValue(
		".hermes/config.yaml",
		"# sk-x\nmodel: y\n",
		[]Credential{{Value: "sk-x"}},
	))
}

// TestRetainsCredentialValueFindsAnEscapedDecodedValue pins the decoded half:
// a value stored in its escaped form (JSON's \") is missed by the literal search
// but found in the decoded document, so the file is still refused.
func TestRetainsCredentialValueFindsAnEscapedDecodedValue(t *testing.T) {
	require.True(t, retainsCredentialValue(
		"opencode.jsonc",
		`{"note":"sk-\"x"}`,
		[]Credential{{Value: `sk-"x`}},
	))
}

// TestDecodedHoldsCredentialValueWalksNestedChildren pins that a value nested
// below a non-credential key is found, not only a value at the top level.
func TestDecodedHoldsCredentialValueWalksNestedChildren(t *testing.T) {
	require.True(t, decodedHoldsCredentialValue(
		map[string]any{"outer": map[string]any{"inner": "sk-x"}},
		[]Credential{{Value: "sk-x"}},
	))
}

// TestContainsCredentialValueIgnoresAnEmptyValue pins the guard against the
// empty string: an empty value would otherwise match every text.
func TestContainsCredentialValueIgnoresAnEmptyValue(t *testing.T) {
	require.False(t, containsCredentialValue("anything", []Credential{{Value: ""}}))
}

// TestDecodedHoldsUndeclaredSecretValueWalksTopLevelArrays pins the []any branch
// of the undeclared-secret walk: a secret-shaped key inside a top-level array
// element is a leak.
func TestDecodedHoldsUndeclaredSecretValueWalksTopLevelArrays(t *testing.T) {
	require.True(t, decodedHoldsUndeclaredSecretValue(
		[]any{map[string]any{"apiKey": "sk-raw"}},
	))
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

// TestDecodedHoldsUndeclaredSecretValueAnyMapIgnoresOrdinaryKeys pins the
// map[any]any branch's key test: a string key that is not secret-shaped does not
// leak even when it holds a raw string.
func TestDecodedHoldsUndeclaredSecretValueAnyMapIgnoresOrdinaryKeys(t *testing.T) {
	require.False(t, decodedHoldsUndeclaredSecretValue(map[any]any{"model": "raw"}))
}

func TestNamesAStoredSecret(t *testing.T) {
	for key, want := range map[string]bool{
		"tokens": false, "MAX_TOKENS": false, "token": false, "pass": true, "passwords": true, "dbPass": true,
		"pin": true, "apiKey": true, "model": false,
		"access_token": true, "apiToken": true, "refresh_tokens": false, "MAX_THINKING_TOKENS": false,
		"tokenCount": false, "max_output_tokens": false,
	} {
		if got := namesAStoredSecret(key); got != want {
			t.Errorf("namesAStoredSecret(%q) = %v, want %v", key, got, want)
		}
	}
}

// TestYAMLStreamIsEmptyReportsContent pins that a stream holding a document is
// not reported empty.
func TestYAMLStreamIsEmptyReportsContent(t *testing.T) {
	require.True(t, yamlStreamIsEmpty("# comment\n---\n"))
	require.False(t, yamlStreamIsEmpty("a: 1\n"))
}

// TestHoldsUndeclaredSecretValueRefusesAnUndecodableTOML pins the decoder-error
// branch for a format the strict transfer parse does not cover.
func TestHoldsUndeclaredSecretValueRefusesAnUndecodableTOML(t *testing.T) {
	require.True(t, holdsUndeclaredSecretValue("config.toml", "not = toml ["))
}

// TestTransferKeepsADenyEffectBesideADenyKey pins that a permission effect is
// never mistaken for a credential: the mapping's key "deny" and the "git *"
// rule's effect "deny" are the same word, and the strict walk accepts both
// unchanged. The shape rules see no secret in either.
func TestTransferKeepsADenyEffectBesideADenyKey(t *testing.T) {
	const content = `{"permission":{"deny":"allow","git *":"deny"}}`

	result := transferWithPolicy(matrixTransferPolicy{}, TransferRequest{
		Path:    "opencode.jsonc",
		Content: []byte(content),
		Agent:   "matrix",
	})
	require.Empty(t, result.Refusals)
	require.False(t, holdsUndeclaredSecretValue("opencode.jsonc", content))

	decoded, err := configdecode.Decode(configdecode.FormatJSON, result.Content)
	require.NoError(t, err)
	permission, ok := decoded["permission"].(map[string]any)
	require.True(t, ok, "the permission mapping survives")
	require.Equal(t, "allow", permission["deny"], "the deny key's effect is not rewritten")
	require.Equal(t, "deny", permission["git *"], "the git rule's effect is not rewritten")
}

// TestShapeRuleRefusesUnprovenSecretSpellings pins the #897 spellings a secret
// can be written under without a secret-shaped key: a run-together compound
// key, an unquoted access_token= assignment, a quoted -e environment token, and
// a case-variant {name, value} pair. The read-back's shape rule refuses each and
// still accepts an ordinary PORT entry.
func TestShapeRuleRefusesUnprovenSecretSpellings(t *testing.T) {
	refused := map[string]struct{ path, content string }{
		"run-together access token":  {"opencode.json", `{"x":{"accesstoken":"hunter2pass"}}`},
		"run-together client secret": {"opencode.json", `{"x":{"clientsecret":"hunter2pass"}}`},
		"run-together secret key":    {"opencode.json", `{"x":{"secretkey":"hunter2pass"}}`},
		"access token assignment":    {"config.yaml", "note: access_token=hunter2pass\n"},
		"quoted -e assignment": {
			"opencode.json",
			`{"hooks":{"type":"command","command":"docker run -e \"TOKEN=hunter2pass\" img"}}`,
		},
		"case-variant name and value": {"opencode.json", `{"env":[{"Name":"TOKEN","Value":"hunter2pass"}]}`},
	}
	for name, tc := range refused {
		t.Run("refuses "+name, func(t *testing.T) {
			require.Truef(t, holdsUndeclaredSecretValue(tc.path, tc.content),
				"the shape rule accepted %s", tc.content)
		})
	}

	require.False(t,
		holdsUndeclaredSecretValue("opencode.json", `{"env":[{"name":"PORT","value":"8080"}]}`),
		"a non-secret name/value entry stays configuration")
}
