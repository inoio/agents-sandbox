package secretshape

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestIsReferenceValue pins the reference forms the read-back refuses.
func TestIsReferenceValue(t *testing.T) {
	for _, value := range []string{
		"${MOONSHOT_API_KEY}",
		"  ${VAR}  ",
		"!op read op://vault/openai/key",
		"COPILOT_GITHUB_TOKEN",
		"ABCD",
	} {
		require.True(t, IsReferenceValue(value), "%q is a reference", value)
	}
	for _, value := range []string{
		"sk-abcd1234",
		"abc.def/xyz=",
		"sk",
		"1234",
		"aB12",
		"ABC",     // one character short of a bare identifier
		"ABC.DEF", // uppercase but carries a non-identifier character
		"ABC-123", // uppercase but carries a separator
	} {
		require.False(t, IsReferenceValue(value), "%q is a literal", value)
	}
}

// TestIsReferenceValueCharacterBounds pins each end of the identifier alphabet:
// A, Z, 0, 9 and _ are accepted after the first letter, and the characters just
// outside each range are not.
func TestIsReferenceValueCharacterBounds(t *testing.T) {
	for _, value := range []string{"AAAA", "ZZZZ", "BAAA", "BZZZ", "B000", "B999", "B_AZ", "A_09"} {
		require.True(t, IsReferenceValue(value), "%q is a reference", value)
	}
	for _, value := range []string{"B@AA", "B[AA", "B/00", "B:00", "Baaa", "BZzz", "@AAA", "[AAA", "0AAA", "_AAA", "aAAA"} {
		require.False(t, IsReferenceValue(value), "%q is a literal", value)
	}
}

// TestNormalizeToken pins the comparison form: lowercase, trimmed, and without
// '_' or '-'.
func TestNormalizeToken(t *testing.T) {
	require.Equal(t, "openaiapikey", NormalizeToken("  OpenAI_API-Key "))
	require.Equal(t, "baseurl", NormalizeToken("base_url"))
}
