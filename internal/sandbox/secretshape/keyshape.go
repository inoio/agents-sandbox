package secretshape

import (
	"slices"
	"strings"
	"unicode"
)

// secretShapedKeyMarkers are the whole key segments that mark a value as a
// secret, so a non-reference string under one is refused as an undeclared
// secret. Each marker matches both the singular and the plural segment, because
// a secret list is routinely spelled in the plural (tokens, apiKeys).
var secretShapedKeyMarkers = []string{
	"KEY", tokenCountMarker, "SECRET", "PASSWORD", "PASS", "PASSWD", "PWD", "AUTHORIZATION", "CREDENTIAL",
	"APIKEY", "ACCESSKEY", "PRIVATEKEY", "AUTHTOKEN", "PIN",
}

// tokenCountMarker is the one marker that also names a count (max tokens), so a
// number under it is not a secret.
const tokenCountMarker = "TOKEN"

// CredentialStoreKey and MCPCredentialStoreKey are codex's settings for where
// it keeps its login and its MCP logins. Their names say credentials, but each
// value of CredentialStores only selects a store.
//
//nolint:gosec // G101: setting names, not credentials
const (
	CredentialStoreKey    = "cli_auth_credentials_store"
	MCPCredentialStoreKey = "mcp_oauth_credentials_store"
)

// CredentialStores are the values codex accepts under key, none for any other.
func CredentialStores(key string) []string {
	switch key {
	case CredentialStoreKey:
		return []string{"file", "keyring", "auto", "ephemeral"}
	case MCPCredentialStoreKey:
		return []string{"auto", "file", "keyring"}
	default:
		return nil
	}
}

// selectsCredentialStore reports whether the entry only says where a credential
// is kept.
func selectsCredentialStore(key string, value any) bool {
	text, _ := value.(string)
	return slices.Contains(CredentialStores(key), text)
}

// leafSecretKeyMarkers mark a key as secret only when it holds a string
// directly: "auth", "cookie" or "session" also name tables of settings (Qwen
// Code's security.auth.selectedType), whose values are not credentials.
var leafSecretKeyMarkers = []string{"AUTH", "COOKIE", "SESSION"}

// NamesAStoredSecret reports whether key names a secret that can be a number
// (a token, password, PIN, or key) rather than only a token count: every secret
// marker except TOKEN, and a TOKEN marker only when it does not name a count.
// An access_token or apiToken names a stored secret, so a number under it is not
// cleared; a maxTokens, MAX_THINKING_TOKENS, tokenCount, or max_output_tokens
// names a count.
func NamesAStoredSecret(key string) bool {
	segments := keySegments(key)
	for _, segment := range segments {
		singular := strings.TrimSuffix(segment, "S")
		if !slices.Contains(secretShapedKeyMarkers, segment) &&
			!slices.Contains(secretShapedKeyMarkers, singular) {
			continue
		}
		if singular == tokenCountMarker && tokenSegmentNamesACount(segments, segment) {
			continue
		}
		return true
	}
	return false
}

// tokenSegmentNamesACount reports whether a TOKEN/TOKENS segment names a count
// rather than a token credential: a plural TOKENS (maxTokens, max_tokens,
// tokens) names a count, and a singular TOKEN does only when it is the bare key
// or sits beside a MAX or COUNT word (token, tokenCount). A singular TOKEN with
// any other qualifier (access_token, apiToken) names a stored secret.
func tokenSegmentNamesACount(segments []string, segment string) bool {
	if segment != tokenCountMarker {
		return true
	}
	return len(segments) == 1 || slices.ContainsFunc(segments, isTokenCountWord)
}

// isTokenCountWord reports whether a key segment names a count of tokens.
func isTokenCountWord(segment string) bool {
	return segment == "MAX" || segment == "COUNT"
}

// leafSecretKeyLeaksValue reports whether a key with a leaf-only marker holds a
// raw string directly.
func leafSecretKeyLeaksValue(key string, value any) bool {
	text, _ := value.(string)
	if !slices.ContainsFunc(keySegments(key), func(segment string) bool {
		return slices.Contains(leafSecretKeyMarkers, segment)
	}) {
		return false
	}
	return isUndeclaredSecretValue(text, false)
}

// looksLikeSecretShapedKey reports whether key names a secret, matching the
// markers against the key's camelCase- and separator-aware segments: accessToken
// matches TOKEN, apiKey matches KEY, and apiKeys matches the plural KEYS. A key
// with no marker segment, such as maxSize, is not secret-shaped. A key whose
// segmentation splits apikey apart (apiKeY, a-p-i-k-e-y) is matched as a whole
// once normalized.
func looksLikeSecretShapedKey(key string) bool {
	switch NormalizeToken(key) {
	case "apikey", "apikeys":
		return true
	}
	return slices.ContainsFunc(keySegments(key), isSecretShapedSegment)
}

// isSecretShapedSegment reports whether an uppercased key segment is a marker,
// accepting the plural form as well: TOKENS matches TOKEN, so a plural secret
// list key such as tokens or refresh_tokens is secret-shaped. Trimming one
// trailing S folds the plural to its marker; the singular markers carry no
// trailing S, so a singular segment is unchanged.
func isSecretShapedSegment(segment string) bool {
	return slices.Contains(secretShapedKeyMarkers, segment) ||
		slices.Contains(secretShapedKeyMarkers, strings.TrimSuffix(segment, "S"))
}

// keySegments splits key into its uppercased word segments on separators and
// camelCase boundaries, so accessToken yields ACCESS and TOKEN and api_key
// yields API and KEY.
func keySegments(key string) []string {
	var segments []string
	var current strings.Builder
	flush := func() {
		if current.Len() > 0 {
			segments = append(segments, current.String())
			current.Reset()
		}
	}
	var previous rune
	for _, r := range key {
		switch {
		case !unicode.IsLetter(r) && !unicode.IsDigit(r):
			flush()
		case unicode.IsUpper(r) && unicode.IsLower(previous):
			flush()
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			current.WriteRune(unicode.ToUpper(r))
		}
		previous = r
	}
	flush()
	return segments
}

// DecodedHoldsUndeclaredSecretValue reports whether a decoded document holds a
// secret-shaped key whose string value is neither empty nor a reference: a
// secret the credential walk did not name, which would otherwise be copied
// verbatim. A numeric value (a token count) and a reference (`${…}`, a leading
// `!` command, or a bare env-var identifier) are not leaks.
func DecodedHoldsUndeclaredSecretValue(node any) bool {
	switch typed := node.(type) {
	case map[string]any:
		if NameValuePairLeaksValue(typed) {
			return true
		}
		for key, child := range typed {
			if EntryLeaksValue(key, child) {
				return true
			}
		}
	case map[any]any:
		for key, child := range typed {
			keyString, _ := key.(string)
			if EntryLeaksValue(keyString, child) {
				return true
			}
		}
	case []any:
		return ArgumentsLeakValue(typed) || slices.ContainsFunc(typed, AssignmentLeaksValue) ||
			slices.ContainsFunc(typed, DecodedHoldsUndeclaredSecretValue)
	case string:
		return LooksLikeSecretValue(typed)
	}
	return false
}

// EntryLeaksValue reports whether one mapping entry leaks a raw secret: a
// secret-shaped key holding one, an env table holding an entry not known to be
// configuration, or a secret-shaped value anywhere below it.
func EntryLeaksValue(key string, child any) bool {
	if selectsCredentialStore(key, child) {
		return false
	}
	if IsSecretTable(key, child) {
		// An env or header table's entries are judged by its own rule alone.
		return TableLeaksValue(key, child)
	}
	return secretKeyLeaksValue(key, child) || leafSecretKeyLeaksValue(key, child) ||
		DecodedHoldsUndeclaredSecretValue(child)
}

// secretKeyLeaksValue reports whether a secret-shaped key holds a raw secret
// value rather than a placeholder, a reference, an empty string, or a non-string
// scalar. An array or object under the key leaks when any descendant string is a
// raw secret, so a list such as {"apiKeys":["sk-raw"]} is refused.
func secretKeyLeaksValue(key string, value any) bool {
	return looksLikeSecretShapedKey(key) && holdsRawSecretString(value, !NamesAStoredSecret(key))
}

// holdsRawSecretString reports whether node is, or contains at any depth, a raw
// secret rather than a reference: a non-empty string, or any other decoded
// scalar (a number, or a timestamp the parser resolved from an unquoted date).
// It threads the secret-shaped key's context through its descendants so a
// collection under the key is inspected, not only a direct string value. A
// boolean or a null is never a secret.
func holdsRawSecretString(node any, allowNumbers bool) bool {
	return holdsRawSecret(
		node,
		allowNumbers,
		func(value string) bool { return isUndeclaredSecretValue(value, allowNumbers) },
	)
}

// holdsBareLiteralSecret reports whether node is, or contains at any depth, a
// raw secret, judging every string as a bare literal: only an explicit
// placeholder or reference (`${…}`, `{env:…}`, `{file:…}`, a leading `!`) is
// cleared, never a bare upper-case word. A nested table or list under an env or
// header table holds no configuration names, so a bare word there is a value,
// not a variable name.
func holdsBareLiteralSecret(node any) bool {
	return holdsRawSecret(node, false, isBareLiteralSecretValue)
}

// holdsRawSecret reports whether node is, or contains at any depth, a leaf the
// predicate judges a raw secret. It recurses through every decoded collection
// shape; a non-string scalar (a number, or a timestamp the parser resolved from
// an unquoted date) is a raw value unless allowNumbers, and a boolean or a null
// never is.
func holdsRawSecret(node any, allowNumbers bool, leafIsRawSecret func(value string) bool) bool {
	switch typed := node.(type) {
	case []any:
		return slices.ContainsFunc(
			typed,
			func(child any) bool { return holdsRawSecret(child, allowNumbers, leafIsRawSecret) },
		)
	case map[string]any:
		for _, child := range typed {
			if holdsRawSecret(child, allowNumbers, leafIsRawSecret) {
				return true
			}
		}
		return false
	case map[any]any:
		for _, child := range typed {
			if holdsRawSecret(child, allowNumbers, leafIsRawSecret) {
				return true
			}
		}
		return false
	case string:
		return leafIsRawSecret(typed)
	case bool, nil:
		// A switch or a bare key is never a secret.
		return false
	}
	// A non-string scalar that is not a number — a timestamp the parser
	// resolved from an unquoted date (time.Time, toml.LocalDate and its
	// siblings) — is always a raw value, so the numeric exemption cannot
	// swallow it. A numeric scalar is a raw value unless allowNumbers. Every
	// container shape is handled above, so this recurses into nothing.
	if !isNumericScalar(node) {
		return true
	}
	return !allowNumbers
}

// isNumericScalar reports whether node is a decoded number. A decoded document
// holds numbers as int or float64 (and their sized variants across the decoders),
// so a scalar that is none of these — a timestamp in particular — is not a number.
func isNumericScalar(node any) bool {
	switch node.(type) {
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return true
	}
	return false
}

// isUndeclaredSecretValue reports whether value is a non-empty string that is
// not a reference, so it would be a raw secret under a secret-shaped key. With
// allowNumbers, a number or boolean word is not one either: under a token count
// (MAX_THINKING_TOKENS: "31999"), never under a password, PIN, or key.
func isUndeclaredSecretValue(value string, allowNumbers bool) bool {
	if strings.TrimSpace(value) == "" || (allowNumbers && IsNonSecretScalar(value)) {
		return false
	}
	return !IsReferenceValue(value)
}

// isBareLiteralSecretValue reports whether value is a non-empty string that is
// not an explicit placeholder or reference: a bare upper-case word counts,
// because a table that sets variables holds literals, not variable names.
func isBareLiteralSecretValue(value string) bool {
	if strings.TrimSpace(value) == "" {
		return false
	}
	return !IsExplicitReference(value)
}
