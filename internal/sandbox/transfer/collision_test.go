package transfer

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

type shownNamePolicy struct{ TransferPolicy }

func (shownNamePolicy) ShownSegment([]string) bool { return true }

type staticNamePolicy struct{ TransferPolicy }

func (staticNamePolicy) StaticSegment([]string) bool { return true }

func TestProviderNameNoteNamesTheProviderAndTheClearTextValue(t *testing.T) {
	t.Parallel()

	note := ProviderNameNote("lm-studio")

	require.Contains(t, note, "lm-studio")
	require.Contains(t, note, "clear text")
	require.NotContains(t, ProviderNameNote("bad\x1bname"), "\x1b")
}

// A name with control characters that the report can print is escaped; a name
// holding the credential itself stays numbered as other refusal locations do.
func TestCollisionPathsEscapeAndHideNames(t *testing.T) {
	t.Parallel()
	policy := shownNamePolicy{TransferPolicy: tierOnlyPolicy{}}
	render := func(path []string) string {
		return strings.Join(renderCollisionPath(policy, []string{"plainvalue42"}, path), ".")
	}

	require.Equal(t, `bad\x1bname`, render([]string{"bad\x1bname"}))
	require.Equal(t, "<key 1>", render([]string{"plainvalue42"}))
}

func TestCollisionPathShowsStaticAndPlainNamesAndHidesUnshownOrOpaqueOnes(t *testing.T) {
	t.Parallel()
	render := func(policy TransferPolicy, segment string) string {
		return strings.Join(renderCollisionPath(policy, nil, []string{segment}), ".")
	}

	require.Equal(t, "safeName", render(nil, "safeName"))
	require.Equal(t, "<key 1>", render(nil, "deadbeefcafebabe"))
	require.Equal(t, "<key 1>", render(tierOnlyPolicy{}, "bad\x1bname"))
	require.Equal(t, "<key 1>", render(shownNamePolicy{TransferPolicy: tierOnlyPolicy{}}, "deadbeefcafebabe"))
	require.Equal(t,
		"deadbeefcafebabe",
		render(staticNamePolicy{TransferPolicy: tierOnlyPolicy{}}, "deadbeefcafebabe"))
}
