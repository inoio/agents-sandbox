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
