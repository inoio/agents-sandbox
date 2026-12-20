package secretshape

import "strings"

// IsReferenceValue reports whether a config value is a reference rather than a
// literal secret to copy: a ${...} placeholder, a leading-! command reference
// (oh-my-pi's "!op read ..."), or a bare environment-variable identifier (a
// value the read-back cannot tell apart from a bound variable name). Only the
// classification leaves this predicate; the value stays in memory.
func IsReferenceValue(value string) bool {
	return IsExplicitReference(value) || isEnvVarIdentifier(strings.TrimSpace(value))
}

// IsExplicitReference reports whether a value is an explicit reference rather
// than a literal: a ${...} placeholder, opencode's {env:...}/{file:...} form, or
// a leading-! command reference. It does not treat a bare upper-case word as a
// reference, so a caller for whom a bare word is a value (a nested table under
// an env or header table) can use it directly.
func IsExplicitReference(value string) bool {
	trimmed := strings.TrimSpace(value)
	return strings.HasPrefix(trimmed, "${") ||
		strings.HasPrefix(trimmed, "{env:") ||
		strings.HasPrefix(trimmed, "{file:") ||
		strings.HasPrefix(trimmed, "!")
}

// isEnvVarIdentifier reports whether value is a bare environment-variable name:
// at least four characters of A-Z, 0-9, and '_', starting with a letter. A value
// in that form is a variable name the read-back cannot confidently classify as a
// literal secret.
func isEnvVarIdentifier(value string) bool {
	if len(value) < 4 {
		return false
	}
	if c := value[0]; c < 'A' || c > 'Z' {
		return false
	}
	// gomutants:disable-next-line INTEGER_DECREMENT reason="the first character was already checked, so starting at it again changes nothing"
	for i := 1; i < len(value); i++ {
		c := value[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_':
		default:
			return false
		}
	}
	return true
}

// NormalizeToken folds a provider name or a config key to its comparison form:
// lowercase, with '_' and '-' dropped, so OPENAI_API_KEY matches openai and
// baseURL matches base_url.
func NormalizeToken(token string) string {
	return strings.NewReplacer("_", "", "-", "").Replace(strings.ToLower(strings.TrimSpace(token)))
}
