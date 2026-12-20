package learnapply

import (
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
)

// Outcome is what the applier did with a finding.
type Outcome string

const (
	OutcomeApplied       Outcome = "applied"
	OutcomeDeclined      Outcome = "declined"
	OutcomeSkipped       Outcome = "skipped"
	OutcomeFailed        Outcome = "failed"
	OutcomeNotApplicable Outcome = "not-applicable"
)

// ApplyResult reports one finding's outcome, the config directories it wrote
// to, and any note explaining a skip or the error that failed it.
type ApplyResult struct {
	Finding   analyser.Finding
	Outcome   Outcome
	WroteDirs []string
	Note, Err string
}

// sortedUnique returns values sorted with duplicates removed, nil for none.
func sortedUnique(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	copied := slices.Clone(values)
	slices.Sort(copied)
	return slices.Compact(copied)
}

// containsHost reports whether hosts holds host, case-insensitively.
func containsHost(hosts []string, host string) bool {
	return slices.ContainsFunc(hosts, func(candidate string) bool { return strings.EqualFold(candidate, host) })
}

// readManagedFile reads a managed config at its destination. It is a seam so a
// test can drive a read that fails.
var readManagedFile = analyser.ReadManagedFile
