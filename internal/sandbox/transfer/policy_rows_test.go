package transfer

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
)

func TestRowTableComparesAnExactRowAtItsPathOnly(t *testing.T) {
	t.Parallel()
	table := rowTable{
		rows:     []policyRow{row(nil, named("a"), named("b")).comparingExactly()},
		receiver: opencode2Policy{catalogue: nil, providers: nil},
	}

	require.Equal(t, CompareExact, table.compareMode([]string{"a", "b"}))
	require.Equal(t, CompareNone, table.compareMode([]string{"a"}))
	require.Equal(t, CompareNone, table.compareMode([]string{"a", "b", "c"}))
}

func TestRowTableComparesTheModeAGivenRowCarriesAtItsPathOnly(t *testing.T) {
	t.Parallel()
	table := rowTable{
		rows:     []policyRow{rowAndBelow(nil, named("a"), named("b")).comparing(CompareAppend)},
		receiver: opencode2Policy{catalogue: nil, providers: nil},
	}

	require.Equal(t, CompareAppend, table.compareMode([]string{"a", "b"}))
	require.Equal(t, CompareNone, table.compareMode([]string{"a", "b", "c"}))
	require.Equal(t, CompareNone, table.compareMode([]string{"a"}))
}

func TestRowTableComparesBelowAPathThatComparesBelow(t *testing.T) {
	t.Parallel()
	table := rowTable{
		rows:     []policyRow{row(nil, named("a")).comparingBelow(CompareOrderedGroup)},
		receiver: opencode2Policy{catalogue: nil, providers: nil},
	}

	require.Equal(t, CompareOrderedGroup, table.compareMode([]string{"a"}))
	require.Equal(t, CompareOrderedGroup, table.compareMode([]string{"a", "x", "y"}))
	require.Equal(t, CompareNone, table.compareMode([]string{"b"}))
}

func TestRowTableTakesTheFirstRowThatCarriesAComparison(t *testing.T) {
	t.Parallel()
	table := rowTable{
		rows: []policyRow{
			row(nil, named("a"), named("b")),
			rowAndBelow(nil, named("a")).comparingBelow(CompareExact),
			rowAndBelow(nil, named("a")).comparingBelow(CompareOrderedGroup),
		},
		receiver: opencode2Policy{catalogue: nil, providers: nil},
	}

	require.Equal(t, CompareExact, table.compareMode([]string{"a", "b"}))
}

func TestRowTableTakesTheConsentOfTheFirstRowThatDecidesThePath(t *testing.T) {
	t.Parallel()
	consent := func(kind ConsentKind) rowConsent {
		return func(opencode2Policy, []string, *configdecode.TransferValue, *PolicyContext) (Consent, bool) {
			return Consent{Kind: kind, Provider: "", Host: "", EnvVar: "", Integration: ""}, true
		}
	}
	table := rowTable{
		rows: []policyRow{
			row(nil, named("a")).consenting(consent(ConsentMCP)),
			rowAndBelow(nil, named("a")).consenting(consent(ConsentPlugin)),
		},
		receiver: opencode2Policy{catalogue: nil, providers: nil},
	}

	first, ok := table.consentFor(table.receiver, []string{"a"}, nil, nil)
	require.True(t, ok)
	require.Equal(t, ConsentMCP, first.Kind)
	below, ok := table.consentFor(table.receiver, []string{"a", "b"}, nil, nil)
	require.True(t, ok)
	require.Equal(t, ConsentPlugin, below.Kind)
	_, ok = table.consentFor(table.receiver, []string{"c"}, nil, nil)
	require.False(t, ok)
}

func TestRowTableReviewsOnlyAPathARowDecides(t *testing.T) {
	t.Parallel()
	table := rowTable{rows: []policyRow{row(boolRow, named("a")), row(nil, named("b"))}}

	require.True(t, table.reviews([]string{"a"}))
	require.False(t, table.reviews([]string{"b"}), "a row may only name a path")
	require.False(t, table.reviews([]string{"c"}))
}
