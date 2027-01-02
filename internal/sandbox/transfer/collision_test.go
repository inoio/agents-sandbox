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

func TestProviderNameNoteNamesTheProviderAndThePlainName(t *testing.T) {
	t.Parallel()

	note := ProviderNameNote("lm-studio")

	require.Contains(t, note, "lm-studio")
	require.Contains(t, note, "plain text")
	require.Contains(t, note, "credential")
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

func TestCollisionsInListsEveryScalarAndMemberNameInDocumentOrder(t *testing.T) {
	t.Parallel()
	document, refusal := parseUnitDocument(UnitFile{
		Path: unitJSON, Content: []byte(`{"plainvalue42":"x","a":["plainvalue42",{"plainvalue42":"plainvalue42"}]}`),
	})
	require.Nil(t, refusal)

	got := collisionsIn(document.Root, "plainvalue42", nil)

	want := []collisionOccurrence{
		{path: []string{"plainvalue42"}, member: true},
		{path: []string{"a"}, member: false},
		{path: []string{"a", "plainvalue42"}, member: true},
		{path: []string{"a", "plainvalue42"}, member: false},
	}
	require.Len(t, got, len(want))
	for index := range want {
		require.Equal(t, want[index], got[index])
	}

	short := collisionsIn(document.Root, "plainva", nil)
	require.Empty(t, short, "a short value only matches whole")
	whole := collisionsIn(document.Root, "x", nil)
	require.Len(t, whole, 1)
	require.Equal(t, []string{"plainvalue42"}, whole[0].path, "a short value matches the whole scalar")
	require.False(t, collisionMatches("plainvalue42", ""), "an empty value matches nothing")
	require.False(t, collisionMatches("", ""), "an empty value does not match an empty scalar")
	require.Empty(t, collisionsIn(document.Root, "", nil))
}

func TestCollisionMatchesAnEightCharacterValueAnywhere(t *testing.T) {
	t.Parallel()

	require.True(t, collisionMatches("prefix-abcdefgh-suffix", "abcdefgh"),
		"a value at the minimum secret length matches anywhere")
	require.False(t, collisionMatches("prefix-abcdefg-suffix", "abcdefg"),
		"a shorter value matches only whole")
}

func TestApprovedPlainTextRequiresTheSameFile(t *testing.T) {
	t.Parallel()
	occurrence := collisionOccurrence{path: []string{"note"}, member: false}
	approvals := []PlainTextOccurrence{{
		File: "other.json", Path: []string{"note"}, Member: false, Value: "plainvalue42",
	}}

	require.False(t, approvedPlainText(approvals, "settings.json", "plainvalue42", occurrence))

	approvals[0].File = "settings.json"
	require.True(t, approvedPlainText(approvals, "settings.json", "plainvalue42", occurrence))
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
