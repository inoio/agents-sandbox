package transfer

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/keypattern"
)

func walkOf(t *testing.T, direction Direction, files []UnitFile, shared TransferRequest) UnitWalk {
	t.Helper()
	return WalkUnit(UnitWalkRequest{
		Policy: opencode2TransferPolicy(), Direction: direction, Files: files, Shared: shared, Adjust: nil,
	})
}

func seedShared() TransferRequest {
	return TransferRequest{DeclaredEnvVars: map[string][]string{}}
}

func TestWalkUnitKeepsTheRequestsOrderAndWalksCopiedMembers(t *testing.T) {
	t.Parallel()
	walk := walkOf(t, TransferSeed, []UnitFile{
		{Path: unitConfig, Content: []byte(`{}`)},
		{Path: unitJSON, Content: []byte(`{"share":"manual"}`)},
		{Path: unitJSONC, Content: []byte(`{"snapshot":true}`)},
	}, seedShared())

	require.Len(t, walk.Members, 3)
	require.Equal(t, []string{unitConfig, unitJSON, unitJSONC}, []string{
		walk.Members[0].File.Path, walk.Members[1].File.Path, walk.Members[2].File.Path,
	})
	require.False(t, walk.Members[0].Copied)
	require.NotNil(t, walk.Members[0].Document)
	require.True(t, walk.Members[1].Copied)
	require.Empty(t, walk.Members[1].Result.Refusals)
	require.Len(t, walk.Copied(), 2)
	require.Len(t, walk.Documents(), 3, "an uncopied member's document takes part")
	require.Len(t, walk.Originals(), 2)
	require.Len(t, walk.Installed(), 2)
}

func TestWalkUnitHandsEachMemberTheOthersDocumentsButNotItsOwn(t *testing.T) {
	t.Parallel()
	seen := map[string]int{}
	WalkUnit(UnitWalkRequest{
		Policy: opencode2TransferPolicy(), Direction: TransferSeed, Shared: seedShared(),
		Files: []UnitFile{
			{Path: unitConfig, Content: []byte(`{}`)},
			{Path: unitJSON, Content: []byte(`{"share":"manual"}`)},
			{Path: unitJSONC, Content: []byte(`{"snapshot":true}`)},
		},
		Adjust: func(_ int, request *TransferRequest) { seen[request.Path] = len(request.UnitDocuments) },
	})

	require.Equal(t, map[string]int{unitJSON: 1, unitJSONC: 1}, seen,
		"each copied member sees the one other copied member, not an uncopied one or itself")
}

func TestWalkUnitLeavesAMemberThatDoesNotParseToItsOwnWalk(t *testing.T) {
	t.Parallel()
	walk := walkOf(t, TransferSeed, []UnitFile{
		{Path: unitJSON, Content: []byte(`{`)},
		{Path: unitJSONC, Content: []byte(`{"share":"manual"}`)},
	}, seedShared())

	require.Equal(t, []TransferReason{ReasonInvalidSyntax}, memberReasons(walk.Members[0]))
	require.Empty(t, walk.Members[1].Result.Refusals)
}

func memberReasons(member WalkedMember) []TransferReason {
	var reasons []TransferReason
	for _, refusal := range member.Refusals() {
		reasons = append(reasons, refusal.Refusal.Reason)
	}
	return reasons
}

func TestWalkUnitChecksAnUncopiedMember(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		content string
		reason  TransferReason
	}{
		"a path the write-back compares": {content: `{"permission":{"bash":"allow"}}`, reason: ReasonUnsupportedFile},
		"a document that does not parse": {content: `{`, reason: ReasonInvalidSyntax},
		"a root that is not an object":   {content: `[]`, reason: ReasonValueOutsideDomain},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			walk := walkOf(t, TransferSeed, []UnitFile{{Path: unitConfig, Content: []byte(test.content)}}, seedShared())

			require.Equal(t, []TransferReason{test.reason}, memberReasons(walk.Members[0]))
			require.Nil(t, walk.Members[0].Document)
			require.Empty(t, walk.Documents())
		})
	}
}

func TestWalkUnitRefusesAnUncopiedMemberOfAnUnknownFormat(t *testing.T) {
	t.Parallel()
	walk := walkOf(
		t,
		TransferWriteBack,
		[]UnitFile{{Path: ".config/opencode/config.bin", Content: []byte(`a`)}},
		seedShared(),
	)

	require.Equal(t, []TransferReason{ReasonUnsupportedFile}, memberReasons(walk.Members[0]))
}

func TestWalkUnitPassesTheSharedInputsAndTheAdjustment(t *testing.T) {
	t.Parallel()
	shared := seedShared()
	shared.UserPatterns = []keypattern.Pattern{mustPattern(t, "theme")}

	walk := WalkUnit(UnitWalkRequest{
		Policy: opencode2TransferPolicy(), Direction: TransferSeed, Shared: shared,
		Files: []UnitFile{{Path: unitJSON, Content: []byte(`{"theme":"x","share":"manual"}`)}},
		Adjust: func(_ int, request *TransferRequest) {
			request.LeftOut = nil
		},
	})

	require.Empty(t, walk.Members[0].Result.Refusals, "the user pattern in Shared authorizes theme")
}

func mustPattern(t *testing.T, raw string) keypattern.Pattern {
	t.Helper()
	pattern, err := keypattern.Compile(raw)
	require.NoError(t, err)
	return pattern
}

func TestWalkUnitResidueRefusesALiteralAnotherMemberStillHolds(t *testing.T) {
	t.Parallel()
	walk := walkOf(t, TransferSeed, []UnitFile{
		{Path: unitJSON, Content: []byte(
			`{"provider":{"x":{"options":{"baseURL":"https://api.x.example/v1","apiKey":"sk-x-AAAAAAAA"}}}}`)},
		{Path: unitJSONC, Content: []byte(`{"provider":{"y":{"name":"sk-x-AAAAAAAA"}}}`)},
	}, seedShared())

	refusal := walk.Residue()

	require.NotNil(t, refusal)
	require.Equal(t, ReasonExcludedPath, refusal.Refusal.Reason)
	require.Equal(t, []string{unitJSONC}, []string{refusal.File})
}

func TestWalkUnitResidueIsNilWhenNoMemberHoldsTheLiteral(t *testing.T) {
	t.Parallel()
	walk := walkOf(t, TransferSeed, []UnitFile{
		{Path: unitJSON, Content: []byte(
			`{"provider":{"x":{"options":{"baseURL":"https://api.x.example/v1","apiKey":"sk-x-AAAAAAAA"}}}}`)},
		{Path: unitJSONC, Content: []byte(`{"snapshot":true}`)},
	}, seedShared())

	require.Nil(t, walk.Residue())
}

// A removed setting that holds nothing but a reference beside its scheme word
// names a declared variable and leaves no credential behind, so another member
// may use the same reference.
func TestWalkUnitResidueIsNilWhenARemovedSettingHoldsOnlyAReference(t *testing.T) {
	t.Parallel()
	shared := seedShared()
	shared.DeclaredEnvVars = map[string][]string{"ACME_KEY": {"llm.example.com"}}
	shared.LiteralPlaceholders = map[string]bool{"ACME_KEY": true}

	walk := WalkUnit(UnitWalkRequest{
		Policy: opencode2TransferPolicy(), Direction: TransferSeed, Shared: shared, Adjust: nil,
		Files: []UnitFile{{Path: unitJSON, Content: []byte(
			`{"credentials":{"JIRA_TOKEN":"Bearer ${ACME_KEY}"},` +
				`"provider":{"acme":{"name":"Acme","options":{"baseURL":"https://llm.example.com/v1","apiKey":"${ACME_KEY}"}}}}`)}},
		LeftOut: map[string][][]string{unitJSON: {{"credentials"}}},
	})
	for _, member := range walk.Copied() {
		require.Empty(t, member.Result.Refusals)
	}

	require.Nil(t, walk.Residue())
}

func TestWalkedMemberRefusalsNameTheMembersFile(t *testing.T) {
	t.Parallel()
	member := WalkedMember{
		File: UnitFile{Path: unitJSON, Content: nil}, Copied: true,
		Result: TransferResult{Refusals: []TransferRefusal{FileRefusal(ReasonInvalidSyntax)}},
	}

	require.Equal(t, []UnitRefusal{{File: unitJSON, Refusal: FileRefusal(ReasonInvalidSyntax)}}, member.Refusals())
	require.Empty(t, WalkedMember{}.Refusals())
}

func TestWalkUnitAdjustsByPositionWhenTwoMembersShareAPath(t *testing.T) {
	t.Parallel()
	var positions []int
	WalkUnit(UnitWalkRequest{
		Policy: opencode2TransferPolicy(), Direction: TransferSeed, Shared: seedShared(),
		Files: []UnitFile{
			{Path: unitJSON, Content: []byte(`{"share":"manual"}`)},
			{Path: unitJSON, Content: []byte(`{"snapshot":true}`)},
		},
		Adjust: func(index int, _ *TransferRequest) { positions = append(positions, index) },
	})

	require.Equal(t, []int{0, 1}, positions)
}
