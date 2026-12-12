package readback

import (
	"fmt"
	"strings"

	"github.com/inoio/agents-sandbox/internal/keypattern"
)

// TransferRefusalReason is the walker's value-free reason code. It is distinct
// from configdecode.TransferReason, whose four parse codes map onto
// invalid-syntax, limit-exceeded, ambiguous-document, and unsupported-format at
// this boundary.
type TransferRefusalReason string

const (
	ReasonUnsupportedFormat  TransferRefusalReason = "unsupported-format"
	ReasonInvalidSyntax      TransferRefusalReason = "invalid-syntax"
	ReasonAmbiguousDocument  TransferRefusalReason = "ambiguous-document"
	ReasonUnsupportedFile    TransferRefusalReason = "unsupported-file"
	ReasonUnsupportedPath    TransferRefusalReason = "unsupported-path"
	ReasonUnitMemberFixed    TransferRefusalReason = "unit-member-fixed"
	ReasonExcludedPath       TransferRefusalReason = "excluded-path"
	ReasonValueOutsideDomain TransferRefusalReason = "value-outside-domain"
	//nolint:gosec // a reason-code constant, not a credential
	ReasonCredentialUnclassified TransferRefusalReason = "credential-unclassified"
	//nolint:gosec // a reason-code constant, not a credential
	ReasonCredentialConflict    TransferRefusalReason = "credential-conflict"
	ReasonDependencyMissing     TransferRefusalReason = "dependency-missing"
	ReasonUnauthorizedReference TransferRefusalReason = "unauthorized-reference"
	ReasonWriteBackChanged      TransferRefusalReason = "writeback-changed"
	ReasonBaselineMissing       TransferRefusalReason = "baseline-missing"
	ReasonBaselineUnrecordable  TransferRefusalReason = "baseline-unrecordable"
	ReasonLimitExceeded         TransferRefusalReason = "limit-exceeded"
)

// transferRefusalRanks orders the reason codes from strongest to weakest. A
// higher rank wins when one file yields several refusals.
var transferRefusalRanks = map[TransferRefusalReason]int{
	ReasonUnsupportedFormat:      9,
	ReasonInvalidSyntax:          8,
	ReasonLimitExceeded:          8,
	ReasonAmbiguousDocument:      8,
	ReasonExcludedPath:           7,
	ReasonCredentialUnclassified: 7,
	ReasonUnauthorizedReference:  7,
	ReasonCredentialConflict:     7,
	ReasonDependencyMissing:      7,
	ReasonWriteBackChanged:       6,
	ReasonBaselineMissing:        6,
	ReasonBaselineUnrecordable:   6,
	ReasonValueOutsideDomain:     5,
	ReasonUnsupportedPath:        4,
	ReasonUnitMemberFixed:        3,
	ReasonUnsupportedFile:        2,
}

// transferRefusalRank reports the precedence rank of reason. ok is false for a
// value outside the enum, so the completeness test catches a new code the
// ranking forgot.
func transferRefusalRank(reason TransferRefusalReason) (int, bool) {
	rank, ok := transferRefusalRanks[reason]
	return rank, ok
}

// Highest returns the strongest refusal, in the fixed precedence order. Two
// refusals of one rank keep document order: the first one wins.
func Highest(refusals []TransferRefusal) (TransferRefusal, bool) {
	if len(refusals) == 0 {
		return TransferRefusal{}, false
	}
	highest := refusals[0]
	highestRank, _ := transferRefusalRank(highest.Reason)
	for _, refusal := range refusals[1:] {
		rank, _ := transferRefusalRank(refusal.Reason)
		if rank > highestRank {
			highest = refusal
			highestRank = rank
		}
	}
	return highest, true
}

// renderTransferLocation renders a refusal's already-value-free location as the
// dotted path the diagnostics show. An empty location renders nothing.
func renderTransferLocation(location []string) string {
	return strings.Join(location, ".")
}

// Render renders the per-file refusal, choosing the strongest reason. It never
// receives content, a raw key, or a value: the location is already rendered
// before it reaches here. policyRevision, when non-empty, is named once at the
// end.
func Render(file string, direction Direction, refusals []TransferRefusal, policyRevision string) string {
	highest, ok := Highest(refusals)
	if !ok {
		return ""
	}

	var builder strings.Builder
	if direction == TransferWriteBack {
		fmt.Fprintf(&builder, "Did not write back `%s`: %s", file, transferRefusalMeaning(highest.Reason))
	} else {
		fmt.Fprintf(&builder, "Did not copy `%s`: %s", file, transferRefusalMeaning(highest.Reason))
	}
	if location := renderTransferLocation(highest.Location); location != "" {
		fmt.Fprintf(&builder, " (at `%s`)", location)
	}
	builder.WriteString(transferRefusalAdvice(highest.Reason, direction))
	if policyRevision != "" {
		fmt.Fprintf(&builder, " (policy %s)", policyRevision)
	}
	return builder.String()
}

// transferRefusalMeaning is the one-line meaning of a reason code, without a
// location or user input.
func transferRefusalMeaning(reason TransferRefusalReason) string {
	switch reason {
	case ReasonUnsupportedFormat:
		return "the file format has no strict transfer parser yet"
	case ReasonInvalidSyntax:
		return "the file could not be parsed strictly"
	case ReasonAmbiguousDocument:
		return "the file is ambiguous (a duplicate key, trailing or second document, or an unsupported YAML construct)"
	case ReasonLimitExceeded:
		return "the file exceeds the transfer size, depth, or node limit"
	case ReasonUnsupportedFile:
		return "the file is outside the transfer file set"
	case ReasonUnsupportedPath:
		return "it holds settings outside the reviewed transfer policy"
	case ReasonUnitMemberFixed:
		return "it is part of the merged unit but is not copied, and the fixed settings it holds refuse the whole unit"
	case ReasonExcludedPath:
		return "it holds a credential outside the reviewed transfer policy"
	case ReasonValueOutsideDomain:
		return "a value is outside the policy's allowed domain"
	case ReasonCredentialUnclassified:
		return "a credential-bearing value could not be classified"
	case ReasonCredentialConflict:
		return "it holds conflicting credential identities"
	case ReasonDependencyMissing:
		return "a referenced secret is not declared or applied"
	case ReasonUnauthorizedReference:
		return "it uses a reference the policy does not authorize"
	case ReasonWriteBackChanged:
		return "it changes a setting the write-back holds fixed"
	case ReasonBaselineMissing:
		return "the launch baseline was not recorded"
	case ReasonBaselineUnrecordable:
		return "the launch content held a credential that could not be recorded"
	}
	return "the file was refused"
}

// transferRefusalAdvice states the next step. A write-back never suggests a
// user path pattern and says the managed file stays as it was.
func transferRefusalAdvice(reason TransferRefusalReason, direction Direction) string {
	if direction == TransferWriteBack {
		return " The managed file stays as it was."
	}
	switch reason { //nolint:exhaustive // every other code falls through to the generic advice
	case ReasonUnsupportedPath:
		return " Your host file is unchanged. Copy the settings you need into your user config, or allow the paths with `learn.safe-key-patterns`."
	case ReasonExcludedPath, ReasonCredentialUnclassified:
		return " Credentials reach the VM only as secrets (`env.secret.yaml`), and no path pattern can admit this one. Your host file is unchanged."
	case ReasonUnauthorizedReference:
		return " Remove the reference or move the value into a secret (`env.secret.yaml`); no path pattern admits a reference. Your host file is unchanged."
	}
	return " Your host file is unchanged."
}

// RenderApproved renders one user-approved line per admitted location. It is a
// successful-transfer diagnostic: it is called only after a transfer with a
// non-empty Approved, so it never accompanies a refusal and never marks an
// excluded-path or credential-* location.
func RenderApproved(file string, approved [][]string) string {
	lines := make([]string, 0, len(approved))
	for _, location := range approved {
		lines = append(lines, fmt.Sprintf("%s: user-approved path %s", file, renderTransferLocation(location)))
	}
	return strings.Join(lines, "\n")
}

// RenderHarnessUnsupported renders the per-run report for a harness with no
// reviewed transfer policy. It is not a refusal reason: the tier-only walk still
// runs, so a user-authorized path can transfer, and the report states that
// automatic transfer is unavailable rather than naming a file.
func RenderHarnessUnsupported(agentName string) string {
	return fmt.Sprintf(
		"automatic config transfer is not available for %s: it has no reviewed transfer policy, "+
			"so only a path you authorized yourself can transfer",
		agentName,
	)
}

// ReportableRefusals returns the refusals a caller reports per file. A harness
// with no reviewed policy and no user-declared path is reported once at the
// harness level, so the per-file unsupported path, file, and format reasons are
// dropped: the missing policy is the only reason. Once the user declared a path,
// an unsupported reason reports the location that declaration did not admit, so
// it stays visible. A reviewed policy reports every refusal.
func ReportableRefusals(
	refusals []TransferRefusal,
	policy TransferPolicy,
	patterns []keypattern.Pattern,
) []TransferRefusal {
	if policy != nil || len(patterns) > 0 {
		return refusals
	}
	var reportable []TransferRefusal
	for _, refusal := range refusals {
		switch refusal.Reason { //nolint:exhaustive // only the harness-reported reasons are dropped
		case ReasonUnsupportedPath, ReasonUnsupportedFile, ReasonUnsupportedFormat:
			continue
		}
		reportable = append(reportable, refusal)
	}
	return reportable
}

// RenderBaseline renders a baseline condition once per agent. It is
// session-level, so it takes no file and no location.
func RenderBaseline(agent string, reason TransferRefusalReason) string {
	switch reason { //nolint:exhaustive // only the two baseline conditions have session-level text
	case ReasonBaselineMissing:
		return fmt.Sprintf(
			"Did not write back %s's config: the launch baseline was not recorded, so no new managed version is installed. Start %s again with learn mode to record one.",
			agent,
			agent,
		)
	case ReasonBaselineUnrecordable:
		return fmt.Sprintf(
			"Did not write back %s's config: nothing was recorded because the launch content held a credential that could not be replaced by a secret placeholder, so no new managed version is installed. Move the value into env.secret.yaml and start %s again.",
			agent,
			agent,
		)
	}
	return ""
}
