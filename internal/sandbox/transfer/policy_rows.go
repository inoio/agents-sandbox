package transfer

// gomutants:disable-regexp ^\s*return\s(allow\(\)|CompareNone)$ RETURN_ZERO reason="allow() is the zero Decision and CompareNone the zero CompareMode, so RETURN_ZERO compiles to the identical value"

import (
	"regexp"
	"slices"

	"github.com/inoio/agents-sandbox/internal/configdecode"
)

// segment matches one segment of a row's key path: a member name the row
// spells, a name from a reviewed vocabulary or grammar, or any
// candidate-controlled name.
type segment struct {
	names []string
	match func(string) bool
	// static marks a name the policy itself spells, so a refusal may show it.
	static bool
	// shown marks a name of a reviewed grammar, which a refusal may show too.
	shown func(string) bool
}

// shows reports whether a refusal location may print name.
func (s segment) shows(name string) bool {
	return s.shown != nil && s.shown(name)
}

// named matches the member names the row spells.
func named(names ...string) segment {
	return segment{names: names, match: nil, static: true, shown: nil}
}

// vocabulary matches a name from a reviewed vocabulary, which a refusal may show.
func vocabulary(match func(string) bool) segment {
	return segment{names: nil, match: match, static: true, shown: nil}
}

// mcpServerKey matches any MCP server id, showing it in a refusal when it
// fits the server-name grammar, and applies accept to the ids it matches.
func mcpServerKey(accept func(string) bool) segment {
	return segment{names: nil, match: accept, static: false, shown: opencode2MCPName.MatchString}
}

// matching matches a candidate-controlled name of a reviewed shape.
func matching(match func(string) bool) segment {
	return segment{names: nil, match: match, static: false, shown: nil}
}

// headerKey matches any header name, showing it in a refusal when it is a plain
// token name.
var headerKey = segment{names: nil, match: nil, static: false, shown: httpHeaderName.MatchString}

// anyKey matches any candidate-controlled name: a provider, model, or MCP
// server id.
var anyKey = segment{names: nil, match: nil, static: false, shown: nil}

func (s segment) matches(name string) bool {
	switch {
	case s.names != nil:
		return slices.Contains(s.names, name)
	case s.match != nil:
		return s.match(name)
	}
	return true
}

// rowDecision decides the value a row matched.
type rowDecision func(
	p opencode2Policy, keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision

// rowConsent reports the individual consent a write-back addition at a row's
// path needs.
type rowConsent func(p opencode2Policy, keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) (Consent, bool)

// saveRule is what a write-back does with a value the session changed at a
// row's path; how a value is compared is the row's compare.
type saveRule int

const (
	// saveUnreviewed marks a row that names its path but does not decide its values.
	saveUnreviewed saveRule = iota
	// saveFixed refuses the whole save for a change or a removal.
	saveFixed
	// saveLeftOut lets an admitted value be named and left out of the save; a
	// policy refusal still refuses the unit.
	saveLeftOut
	// saveSaved saves a changed value, within what the row's compare allows.
	saveSaved
)

// policyRow is one reviewed path of a policy. A row decides the path its
// segments spell; a deeper row also decides every path below it. A nil decision
// leaves the path unreviewed while naming its segments. The row also carries the
// write-back rules for its path, so authorization, comparison, consent, dependencies, and
// effect are one definition: rule says what a change does to the save, compare holds the path
// (and, for compareBelow, everything below it) at the baseline's value, consent names what an
// addition at the path needs, dependencies name other paths a saved change relies on, and
// effect says what the setting does for the user who chooses.
type policyRow struct {
	path    []segment
	deeper  bool
	decide  rowDecision
	rule    saveRule
	compare CompareMode
	// compareBelow extends compare to every path below the row's.
	compareBelow bool
	consent      rowConsent
	// dependencies are paths whose baseline values a saved change depends on.
	dependencies [][]string
	// effect says what a value at the path changes for the user; nil for a row
	// nobody classified, which gets no recommendation.
	effect rowEffect
	// part says how an import divides what the row matches.
	part partRule
}

// comparingExactly returns the row with an exact write-back comparison of its
// path alone.
func (r policyRow) comparingExactly() policyRow { return r.comparing(CompareExact) }

// comparingEndpoint returns the row with an exact comparison that cannot be
// bypassed by leaving an unreviewed endpoint out of the save.
func (r policyRow) comparingEndpoint() policyRow { return r.comparing(CompareEndpoint) }

// comparing returns the row with the write-back comparison mode of its path
// alone.
func (r policyRow) comparing(mode CompareMode) policyRow {
	r.compare = mode
	return r
}

// comparingBelow returns the row with the write-back comparison of its path and
// everything below it.
func (r policyRow) comparingBelow(mode CompareMode) policyRow {
	r.compare, r.compareBelow = mode, true
	return r
}

// saved returns the row with a value the write-back saves.
func (r policyRow) saved() policyRow {
	r.rule = saveSaved
	return r
}

// uncompared returns the row with a decision the write-back does not compare at
// its own path; the rows below carry their comparisons.
func (r policyRow) uncompared() policyRow {
	r.rule = saveUnreviewed
	return r
}

// leftOut returns the row with a value the write-back holds at no baseline.
func (r policyRow) leftOut() policyRow {
	r.rule = saveLeftOut
	return r
}

// consenting returns the row with the consent an addition at its path needs.
func (r policyRow) consenting(consent rowConsent) policyRow {
	r.consent = consent
	return r
}

// dependingOn returns the row with the other paths its saved change depends on.
func (r policyRow) dependingOn(paths ...[]string) policyRow {
	r.dependencies = make([][]string, len(paths))
	for index, path := range paths {
		r.dependencies[index] = slices.Clone(path)
	}
	return r
}

// matches reports whether the row decides keyPath.
func (r policyRow) matches(keyPath []string) bool {
	if len(keyPath) < len(r.path) || len(keyPath) > len(r.path) && !r.deeper {
		return false
	}
	return r.spells(keyPath)
}

// spells reports whether the row's segments match keyPath's, as far as both go.
func (r policyRow) spells(keyPath []string) bool {
	for index, step := range r.path[:min(len(r.path), len(keyPath))] {
		if !step.matches(keyPath[index]) {
			return false
		}
	}
	return true
}

func row(decide rowDecision, path ...segment) policyRow {
	return newPolicyRow(decide, false, path...)
}

func rowAndBelow(decide rowDecision, path ...segment) policyRow {
	return newPolicyRow(decide, true, path...)
}

func unreviewedRow(path ...segment) policyRow {
	return newPolicyRow(nil, false, path...)
}

func unreviewedRowAndBelow(path ...segment) policyRow {
	return newPolicyRow(nil, true, path...)
}

func newPolicyRow(decide rowDecision, deeper bool, path ...segment) policyRow {
	rule := saveUnreviewed
	if decide != nil {
		rule = saveFixed
	}
	return policyRow{
		path:         path,
		deeper:       deeper,
		decide:       decide,
		rule:         rule,
		compare:      CompareNone,
		compareBelow: false,
		consent:      nil,
		dependencies: nil,
		effect:       nil,
		part:         dividedByRows,
	}
}

// Decisions that read only the value.
func valueRow(decide func(*configdecode.TransferValue) Decision) rowDecision {
	return func(_ opencode2Policy, _ []string, node *configdecode.TransferValue, _ *PolicyContext) Decision {
		return decide(node)
	}
}

// reviewedScalarRow admits the one reviewed value and leaves any other to the
// user tier.
func reviewedScalarRow(kind configdecode.TransferKind, scalars ...string) rowDecision {
	return valueRow(func(node *configdecode.TransferValue) Decision {
		if node.Kind == kind && slices.Contains(scalars, node.Scalar) {
			return allow()
		}
		return unreviewed()
	})
}

// pathRow adapts a decision that needs the key path and the context.
func pathRow(decide func([]string, *configdecode.TransferValue, *PolicyContext) Decision) rowDecision {
	return func(_ opencode2Policy, keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
		return decide(keyPath, node, ctx)
	}
}

func inSetRow(values []string) rowDecision {
	return valueRow(func(node *configdecode.TransferValue) Decision { return inSet(node, values) })
}

// wordRow admits a word from a reviewed vocabulary and leaves any other plain
// string to the user tier; wrong kinds and references still refuse.
func wordRow(values ...string) rowDecision {
	return valueRow(func(node *configdecode.TransferValue) Decision {
		return wordIn(node, slices.Contains(values, node.Scalar))
	})
}

func matchingRow(pattern *regexp.Regexp) rowDecision {
	return valueRow(func(node *configdecode.TransferValue) Decision { return matches(node, pattern) })
}

func numberRow(low, high float64, integer bool) rowDecision {
	return valueRow(func(node *configdecode.TransferValue) Decision { return numberIn(node, low, high, integer) })
}

func refuseRow(reason TransferReason) rowDecision {
	return valueRow(func(*configdecode.TransferValue) Decision { return refuse(reason) })
}

// rowTable is a policy's ordered rows with the lookups every row-based policy
// shares: the first row that matches a path decides it.
type rowTable struct {
	rows []policyRow
	// receiver is passed to every decision; the rows a policy shares with
	// opencode2 read nothing from it.
	receiver opencode2Policy
}

// decide runs the first matching row; a path no row matches is unreviewed.
func (t rowTable) decide(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	deciding := t.decidingRow(keyPath)
	if deciding.decide == nil {
		return unreviewed()
	}
	decision := deciding.decide(t.receiver, keyPath, node, ctx)
	if ctx == nil || ctx.Direction != TransferWriteBack {
		return decision
	}
	// Only an admitted setting can be left out; a credential or unsupported
	// value the policy refuses must still refuse the whole unit.
	if deciding.rule == saveLeftOut {
		switch decision.Disposition {
		case Allow:
			leftOut := unreviewed()
			leftOut.ChildrenDecided = decision.ChildrenDecided
			leftOut.LeftOutSetting = true
			return leftOut
		case Unreviewed:
			decision.LeftOutSetting = true
			return decision
		case Refuse, StaticCredential, AuthorizedReference:
		}
	}
	// An unreviewed endpoint is still security-sensitive when its row
	// requires an exact write-back comparison.
	if deciding.rule == saveFixed && decision.Disposition == Unreviewed &&
		t.compareMode(keyPath) == CompareEndpoint {
		allowed := allow()
		allowed.ChildrenDecided = decision.ChildrenDecided
		return allowed
	}
	return decision
}

// reviews reports whether the row that decides keyPath has a decision of its
// own, rather than only naming it.
func (t rowTable) reviews(keyPath []string) bool {
	return t.decidingRow(keyPath).decide != nil
}

// compareMode is the comparison of the first row that carries one and covers
// keyPath: it spells keyPath, or a prefix of it for a row that compares below.
// Without one, a path whose deciding row is fixed is compared exactly.
func (t rowTable) compareMode(keyPath []string) CompareMode {
	for _, candidate := range t.rows {
		if candidate.compare == CompareNone || !candidate.spells(keyPath) {
			continue
		}
		if len(candidate.path) <= len(keyPath) && (candidate.compareBelow || len(candidate.path) == len(keyPath)) {
			return candidate.compare
		}
	}
	if deciding := t.decidingRow(keyPath); deciding.decide != nil && deciding.rule == saveFixed {
		return CompareExact
	}
	return CompareNone
}

// decidingRow is the first row that matches keyPath. Its no-match fallback is
// marked deeper so part selection keeps an unreviewed subtree together.
func (t rowTable) decidingRow(keyPath []string) policyRow {
	for _, candidate := range t.rows {
		if candidate.matches(keyPath) {
			return candidate
		}
	}
	return unreviewedRowAndBelow()
}

// consentFor is the consent of the row that decides keyPath, when it has one.
func (t rowTable) consentFor(
	p opencode2Policy, keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) (Consent, bool) {
	deciding := t.decidingRow(keyPath)
	if deciding.consent == nil {
		return Consent{}, false
	}
	return deciding.consent(p, keyPath, node, ctx)
}

func (t rowTable) dependencies(keyPath []string) [][]string {
	dependencies := t.decidingRow(keyPath).dependencies
	cloned := make([][]string, len(dependencies))
	for index, path := range dependencies {
		cloned[index] = slices.Clone(path)
	}
	return cloned
}

// staticSegment reports whether a row spells the last segment of keyPath itself.
func (t rowTable) staticSegment(keyPath []string) bool {
	last := len(keyPath) - 1
	for _, candidate := range t.rows {
		if len(candidate.path) > last && candidate.path[last].static && candidate.spells(keyPath) {
			return true
		}
	}
	return false
}

// shownSegment reports whether a row's grammar lets a refusal print the last
// segment of keyPath although no row spells it.
func (t rowTable) shownSegment(keyPath []string) bool {
	last := len(keyPath) - 1
	for _, candidate := range t.rows {
		if len(candidate.path) > last && candidate.path[last].shows(keyPath[last]) && candidate.spells(keyPath) {
			return true
		}
	}
	return false
}
