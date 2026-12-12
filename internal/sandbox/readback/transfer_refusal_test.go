package readback

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/keypattern"
)

// allTransferRefusalReasons keeps the precedence test exhaustive over the
// reason enum.
func allTransferRefusalReasons() []TransferRefusalReason {
	return []TransferRefusalReason{
		ReasonUnsupportedFormat,
		ReasonInvalidSyntax,
		ReasonAmbiguousDocument,
		ReasonUnsupportedFile,
		ReasonUnsupportedPath,
		ReasonUnitMemberFixed,
		ReasonExcludedPath,
		ReasonValueOutsideDomain,
		ReasonCredentialUnclassified,
		ReasonCredentialConflict,
		ReasonDependencyMissing,
		ReasonUnauthorizedReference,
		ReasonWriteBackChanged,
		ReasonBaselineMissing,
		ReasonBaselineUnrecordable,
		ReasonLimitExceeded,
	}
}

func TestRefusalPrecedence(t *testing.T) {
	t.Run("every reason is ranked", func(t *testing.T) {
		for _, reason := range allTransferRefusalReasons() {
			_, ok := transferRefusalRank(reason)
			require.True(t, ok, "reason %q has no rank", reason)
		}
	})

	full := make([]TransferRefusal, 0, len(allTransferRefusalReasons()))
	for _, reason := range allTransferRefusalReasons() {
		full = append(full, TransferRefusal{Reason: reason, Location: []string{"<key 1>"}})
	}

	highest, ok := Highest(full)
	require.True(t, ok)
	require.Equal(t, ReasonUnsupportedFormat, highest.Reason)

	withoutParse := filterTransferRefusals(full, func(reason TransferRefusalReason) bool {
		switch reason { //nolint:exhaustive // this filter drops only the parse classes
		case ReasonUnsupportedFormat, ReasonInvalidSyntax, ReasonAmbiguousDocument, ReasonLimitExceeded:
			return false
		default:
			return true
		}
	})
	highest, _ = Highest(withoutParse)
	require.Equal(t, ReasonExcludedPath, highest.Reason)

	withoutCredential := filterTransferRefusals(withoutParse, func(reason TransferRefusalReason) bool {
		switch reason { //nolint:exhaustive // this filter drops only the credential classes
		case ReasonExcludedPath, ReasonCredentialUnclassified, ReasonCredentialConflict,
			ReasonDependencyMissing, ReasonUnauthorizedReference:
			return false
		default:
			return true
		}
	})
	highest, _ = Highest(withoutCredential)
	require.Equal(t, ReasonWriteBackChanged, highest.Reason)

	highest, _ = Highest([]TransferRefusal{
		{Reason: ReasonUnsupportedFile},
		{Reason: ReasonUnitMemberFixed},
		{Reason: ReasonUnsupportedPath, Location: []string{"<key 2>"}},
	})
	require.Equal(t, ReasonUnsupportedPath, highest.Reason)
}

func filterTransferRefusals(
	refusals []TransferRefusal,
	keep func(TransferRefusalReason) bool,
) []TransferRefusal {
	var filtered []TransferRefusal
	for _, refusal := range refusals {
		if keep(refusal.Reason) {
			filtered = append(filtered, refusal)
		}
	}
	return filtered
}

func TestRenderIsValueFreeAndNamesThePolicyRevision(t *testing.T) {
	rendered := Render("opencode.jsonc", TransferSeed, []TransferRefusal{
		{Reason: ReasonUnsupportedFile},
		{Reason: ReasonExcludedPath, Location: []string{"provider", "<key 1>", "apiKey"}},
	}, "opencode2/2026-12-03")

	require.Contains(t, rendered, "opencode.jsonc")
	require.Contains(t, rendered, "provider.<key 1>.apiKey")
	require.Contains(t, rendered, "opencode2/2026-12-03")
	require.NotContains(t, rendered, "user-approved")
}

func TestRenderApprovedNeverMarksAnExcludedLocation(t *testing.T) {
	require.Empty(t, RenderApproved("opencode.jsonc", nil))

	result := transferWithPolicy(newTransferFixturePolicy(), TransferRequest{
		Path:         "config.json",
		Content:      []byte(`{"settings":{"apiKey":{}}}`),
		UserPatterns: []keypattern.Pattern{transferTestPattern(t, "settings.**")},
	})
	require.Equal(t, [][]string{{"<key 1>"}}, result.Approved)
	rendered := Render("config.json", TransferSeed, result.Refusals, "")
	require.Contains(t, rendered, "<key 1>")
	require.NotContains(t, rendered, "user-approved")

	lines := RenderApproved("opencode.jsonc", [][]string{{"mcp", "<key 1>"}, {"settings"}})
	require.Equal(t, []string{
		"opencode.jsonc: user-approved path mcp.<key 1>",
		"opencode.jsonc: user-approved path settings",
	}, strings.Split(lines, "\n"))
}

// TestReportableRefusalsPinsBothNoPolicyCases pins the one shared drop-list:
// with no policy and no declared pattern the harness report replaces the
// per-file unsupported reasons, and once a pattern exists they name the path it
// did not admit. A reviewed policy reports every refusal.
func TestReportableRefusalsPinsBothNoPolicyCases(t *testing.T) {
	refusals := []TransferRefusal{
		{Reason: ReasonUnsupportedPath, Location: []string{"<key 1>"}},
		{Reason: ReasonUnsupportedFile},
		{Reason: ReasonUnsupportedFormat},
		{Reason: ReasonExcludedPath, Location: []string{"<key 2>"}},
	}
	reasons := func(refusals []TransferRefusal) []TransferRefusalReason {
		var got []TransferRefusalReason
		for _, refusal := range refusals {
			got = append(got, refusal.Reason)
		}
		return got
	}

	require.Equal(
		t,
		[]TransferRefusalReason{ReasonExcludedPath},
		reasons(ReportableRefusals(refusals, nil, nil)),
		"no policy and no pattern reports the harness once",
	)
	require.Equal(
		t,
		reasons(refusals),
		reasons(ReportableRefusals(refusals, nil, []keypattern.Pattern{transferTestPattern(t, "model")})),
		"a declared pattern keeps the unsupported reasons it did not admit",
	)
	require.Equal(
		t,
		reasons(refusals),
		reasons(ReportableRefusals(refusals, matrixTransferPolicy{}, nil)),
		"a reviewed policy reports every refusal",
	)
}

func TestRenderBaselineIsSessionLevel(t *testing.T) {
	missing := RenderBaseline("opencode2", ReasonBaselineMissing)
	require.Contains(t, missing, "opencode2")
	require.Contains(t, missing, "baseline")
	require.Contains(t, missing, "learn mode")
	require.NotContains(t, missing, "at ")

	unrecordable := RenderBaseline("opencode2", ReasonBaselineUnrecordable)
	require.Contains(t, unrecordable, "env.secret.yaml")
	require.Contains(t, unrecordable, "no new managed version")
}
