package analyser

import (
	"slices"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// ManagedConfigFacts is a finished session's home and its read-back.
type ManagedConfigFacts struct {
	// Paths is the config-path resolver. It is carried for callers that resolve
	// a scope's directory; the finder itself only names the per-slug scope.
	Paths configpaths.ConfigPaths
	Slug  string
	// Home is the home-volume host path the read-back was taken against.
	Home string
	// Agent is the canonical agent name, which selects the harness's reviewed
	// transfer policy, if one exists.
	Agent    string
	ReadBack readback.ReadBack
	// Patterns is the user-authorized path tier. It admits a path the reviewed
	// policy leaves unreviewed and, on the write-back, holds that path at its
	// managed value.
	Patterns []keypattern.Pattern
	// Effect is the managed comparison. Production always supplies one; a nil
	// Effect fails closed rather than falling back to a heuristic write.
	Effect ManagedEffect
	// Logger reports a candidate the write-back could not transfer or read. It
	// may be nil.
	Logger termio.Logger
}

// ManagedConfigFindings returns one finding per changed, non-credential agent
// config file, whose single write is the strict transfer's per-slug delta. The
// strict transfer is the only write-back: a harness with no reviewed policy runs
// tier-only, reports once that automatic transfer is unavailable, and installs
// only a path the user declared. A nil Effect fails closed: production always
// supplies the managed comparison, and no heuristic write substitutes for it.
func ManagedConfigFindings(f ManagedConfigFacts) []Finding {
	policy, _ := readback.PolicyFor(f.Agent)
	if f.Effect == nil {
		f.warnf(failClosedNoEffect, f.Agent)
		return nil
	}
	return f.managedConfigFindingsStrict(policy)
}

// failClosedNoEffect is the value-free warning for a write-back with no managed
// comparison.
const failClosedNoEffect = "skipping the managed agent config write-back for %s: no managed comparison is available"

// changed reports whether the read-back saw configPath change since baseline.
func (f ManagedConfigFacts) changed(configPath string) bool {
	return slices.Contains(f.ReadBack.Changed, configPath)
}

// warnf logs a skipped candidate when a logger is present.
func (f ManagedConfigFacts) warnf(format string, args ...any) {
	if f.Logger != nil {
		f.Logger.Warnf(format, args...)
	}
}
