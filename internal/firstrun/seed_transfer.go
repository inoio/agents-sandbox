package firstrun

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configread"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/learnpatterns"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// DeclareOffer asks the user to authorize the unreviewed paths that refused
// one host file, so the next walk can transfer them.
type DeclareOffer struct {
	Agent    string
	HostPath string
	// Paths are display-only: the declarable refusals' rendered locations,
	// e.g. ["mcp", "<key 1>"]. Use Pattern for the pattern to append.
	Paths   [][]string
	decoded []transfer.DeclarablePath
	// HeaderSecrets are the header tokens that accepting the offer stores as
	// secrets, from every member of the unit.
	HeaderSecrets []transfer.HeaderSecret
}

// headerSecrets walks every member with patterns, so a token a pattern covers in
// a later member is named too.
func (run seedRun) headerSecrets(
	policy transfer.TransferPolicy, members []seedCandidate, patterns []keypattern.Pattern,
	declared envsecret.TransferDeclarations, unit parsedUnit,
) []transfer.HeaderSecret {
	var secrets []transfer.HeaderSecret
	for _, member := range members {
		file, _ := run.transferMember(policy, member, patterns, declared, unit)
		secrets = append(secrets, headerSecretsOf(file)...)
	}
	return secrets
}

// headerSecretsOfAdmitted returns the header tokens an install of admitted stores.
func headerSecretsOfAdmitted(admitted []admittedTransfer) []transfer.HeaderSecret {
	var secrets []transfer.HeaderSecret
	for _, file := range admitted {
		secrets = append(secrets, headerSecretsOf(file.transferredFile)...)
	}
	return secrets
}

// headerSecretsOf returns the header tokens a transfer of files stores.
func headerSecretsOf(files ...transferredFile) []transfer.HeaderSecret {
	var secrets []transfer.HeaderSecret
	for _, file := range files {
		for _, credential := range file.result.Credentials {
			if credential.Field != "" {
				secrets = append(secrets, transfer.HeaderSecret{Path: credential.Path, Host: credential.Hosts[0]})
			}
		}
	}
	return secrets
}

// Pattern returns the dot-joined key pattern the Paths entry at index would
// append, built from the decoded path; a container's pattern also names its
// descendants. ok is false for an out-of-range index and for a path with a
// key no pattern can spell (keypattern.Nameable), such as one holding "/".
func (o DeclareOffer) Pattern(index int) (string, bool) {
	if index < 0 || index >= len(o.decoded) {
		return "", false
	}
	declarable := o.decoded[index]
	if slices.ContainsFunc(declarable.Path, func(key string) bool { return !keypattern.Nameable(key) }) {
		return "", false
	}
	pattern := strings.Join(declarable.Path, ".")
	if declarable.Container {
		pattern += ".**"
	}
	return pattern, true
}

// SeedOptions are the user path tier the seed applies and its declare offer.
type SeedOptions struct {
	Patterns []keypattern.Pattern
	// Declare runs the point-of-refusal offer and returns the offered
	// patterns (from offer.Pattern) the user accepted. nil means
	// non-interactive: it writes no pattern and does not re-walk.
	Declare func(DeclareOffer) (raw []string, accepted bool)
	// OnLockWait is called once before the seed waits for the per-slug lock
	// another launcher holds, which a learn review may hold across its prompt;
	// nil waits silently.
	OnLockWait func()
	// OmitEntries offers to leave out whole entries (MCP servers) that refuse
	// an otherwise importable file, and reports whether the user accepted. nil
	// is non-interactive: nothing is left out.
	OmitEntries func(OmitOffer) bool
}

// OmitOffer asks the user to import a host file without the whole entries that
// refuse it, each named by its location and the reason it refuses. The entries
// stay in the host config; only the managed copy lacks them.
type OmitOffer struct {
	Agent    string
	HostPath string
	Entries  []OmittedEntry
}

// OmittedEntry is one entry an OmitOffer would leave out: the rendered location
// of its path (its id shows only when it fits a reviewed grammar) and why it
// refuses.
type OmittedEntry struct {
	Location []string
	Reason   string
}

// transferredFile is one transfer-unit member after its walk.
type transferredFile struct {
	seedCandidate

	result transfer.TransferResult
	// copied is false for a member the transfer never installs (config.json).
	copied bool
}

// transferUnit is the outcome of the strict seed's unit pass.
type transferUnit struct {
	declared     envsecret.TransferDeclarations
	installs     []transferredFile
	refusals     []string
	undeclarable int
	unsaved      bool
	// unconfirmed is true when the accepted patterns were saved but the save
	// could not be confirmed durable.
	unconfirmed bool
	// checkedOnly holds the members checked but never copied (config.json).
	checkedOnly []string
	// acceptedPatterns are the offered patterns the installs rely on; they are
	// saved only once the unit's bindings and destinations are admitted.
	acceptedPatterns []string
}

// declarations is what the declare offers produced before the seed takes its
// lock: the patterns the user accepted.
type declarations struct {
	// omit are the entries the accepted offers leave out, per host file;
	// omitted names them with their rendered locations.
	omit    map[string][]transfer.OmitEntry
	omitted []omittedEntry
	// headerSecrets are the header tokens the accepted offers named.
	headerSecrets []transfer.HeaderSecret
	raw           []string
	patterns      []keypattern.Pattern
	undeclarable  int
}

// collectDeclarations walks every member once and runs the declare offer for
// each whose every refusal is an unreviewed path. It writes nothing: the seed
// revalidates the accepted patterns under its lock.
func (run seedRun) collectDeclarations(
	policy transfer.TransferPolicy, members []seedCandidate, opts SeedOptions,
) declarations {
	var collected declarations
	declared := envsecret.DeclaredForTransfer(run.paths, run.slug)
	unit := parseUnit(policy, members)
	if opts.OmitEntries != nil {
		collected.omit, collected.omitted = run.offerOmissions(policy, members, opts)
		run.omit = collected.omit
	}
	if opts.Declare == nil {
		return collected
	}
	for _, member := range members {
		// A passing or unreadable member has no declarable refusal, so the
		// offer below skips it.
		file, _ := run.transferMember(policy, member, slices.Concat(opts.Patterns, collected.patterns), declared, unit)
		offer, offered, undeclarable, ok := run.declareOffer(file)
		collected.undeclarable += undeclarable
		if !ok {
			continue
		}
		patterns := slices.Concat(opts.Patterns, collected.patterns)
		for _, candidate := range offered {
			compiled, _ := keypattern.Compile(candidate.pattern)
			patterns = append(patterns, compiled)
		}
		offer.HeaderSecrets = run.headerSecrets(policy, members, patterns, declared, unit)
		raw, accepted := opts.Declare(offer)
		if !accepted {
			continue
		}
		collected.headerSecrets = append(collected.headerSecrets, offer.HeaderSecrets...)
		for _, candidate := range offered {
			// A later member's walk applies the patterns accepted so far, so it
			// never offers one of them again.
			if !slices.Contains(raw, candidate.pattern) {
				continue
			}
			// Every offered pattern compiles: Pattern checked it.
			compiled, _ := keypattern.Compile(candidate.pattern)
			collected.raw = append(collected.raw, candidate.pattern)
			collected.patterns = append(collected.patterns, compiled)
		}
	}
	return collected
}

// omittedEntry is one entry an accepted offer leaves out of a host file.
type omittedEntry struct {
	path     []string
	location []string
}

// offerOmissions offers, per member that refuses, to leave out the whole
// entries (MCP servers) whose omission lets the member import, and returns the
// accepted entries per host file. A member the omission would not fix, or one
// a remaining setting refers to a dropped entry of, is not offered.
func (run seedRun) offerOmissions(
	policy transfer.TransferPolicy, members []seedCandidate, opts SeedOptions,
) (map[string][]transfer.OmitEntry, []omittedEntry) {
	declared := envsecret.DeclaredForTransfer(run.paths, run.slug)
	unit := parseUnit(policy, members)
	omit := map[string][]transfer.OmitEntry{}
	var omitted []omittedEntry
	for _, member := range members {
		base, _ := run.transferMember(policy, member, opts.Patterns, declared, unit)
		culprits := run.refusingEntries(policy, member, base, opts.Patterns, declared, unit)
		if len(culprits) == 0 {
			continue
		}
		fixed := run
		fixed.omit = map[string][]transfer.OmitEntry{member.hostPath: entriesOf(culprits)}
		after, _ := fixed.transferMember(policy, member, opts.Patterns, declared, unit)
		if undeclarable(after) > 0 || run.unitRefersToOmitted(members, member, fixed) {
			continue
		}
		offer := OmitOffer{Agent: run.agentName, HostPath: member.hostPath, Entries: nil}
		for _, culprit := range culprits {
			offer.Entries = append(offer.Entries, OmittedEntry{Location: culprit.location, Reason: culprit.reason})
		}
		if !opts.OmitEntries(offer) {
			continue
		}
		for _, culprit := range culprits {
			omit[member.hostPath] = append(omit[member.hostPath], culprit.entry)
			omitted = append(
				omitted,
				omittedEntry{path: culprit.entry.Path, location: culprit.location},
			)
		}
	}
	return omit, omitted
}

// undeclarable counts the refusals no user-tier pattern could clear: an entry
// the seed would leave out is one whose omission reduces them, and a path the
// user may still authorize is the declare offer's, not the omission's.
func undeclarable(file transferredFile) int {
	return len(file.result.Refusals) - len(file.result.Declarable)
}

// unitRefersToOmitted reports whether a member other than omitting holds a
// setting that refers to an entry fixed leaves out: whatever else it refuses
// for, the import would still refuse after the omission.
func (run seedRun) unitRefersToOmitted(members []seedCandidate, omitting seedCandidate, fixed seedRun) bool {
	names := omittedNames(fixed.omit)
	for _, other := range members {
		if other.hostPath == omitting.hostPath {
			continue
		}
		if run.memberRefersTo(other, names) {
			return true
		}
	}
	return false
}

// memberRefersTo reports whether a unit member, copied or not, holds a setting
// that refers to one of names.
func (run seedRun) memberRefersTo(member seedCandidate, names []string) bool {
	content, _ := readback.ReadCappedFile(member.hostPath, readback.MaxHashedBytes)
	format, _ := configdecode.FormatFor(member.path)
	document, _ := configdecode.ParseTransfer(format, content, readback.MaxHashedBytes)
	return transfer.ReferencesOmittedEntry(document, names)
}

// refusingEntry is a whole entry whose omission removes refusals.
type refusingEntry struct {
	entry    transfer.OmitEntry
	location []string
	reason   string
}

// omittedNames returns the names of every entry left out, over all members.
func omittedNames(omit map[string][]transfer.OmitEntry) []string {
	var names []string
	for _, entries := range omit {
		for _, entry := range entries {
			names = append(names, entry.Path[len(entry.Path)-1])
		}
	}
	return names
}

func entriesOf(entries []refusingEntry) []transfer.OmitEntry {
	omit := make([]transfer.OmitEntry, 0, len(entries))
	for _, entry := range entries {
		omit = append(omit, entry.entry)
	}
	return omit
}

// refusingEntries returns the omittable entries of a refused member whose
// omission alone removes at least one refusal.
func (run seedRun) refusingEntries(
	policy transfer.TransferPolicy, member seedCandidate, base transferredFile,
	patterns []keypattern.Pattern, declared envsecret.TransferDeclarations, unit parsedUnit,
) []refusingEntry {
	var entries []refusingEntry
	unnamed := 0
	for _, path := range transfer.OmittableEntries(policy, base.result.Original) {
		entry := transfer.OmitEntry{Path: path, Fingerprint: transfer.EntryFingerprint(base.result.Original, path)}
		trial := run
		trial.omit = map[string][]transfer.OmitEntry{member.hostPath: {entry}}
		after, _ := trial.transferMember(policy, member, patterns, declared, unit)
		removed := removedRefusals(base.result.Refusals, after.result.Refusals)
		if len(removed) == 0 || undeclarable(after) >= undeclarable(base) {
			continue
		}
		highest, _ := transfer.Highest(removed)
		entries = append(entries, refusingEntry{
			entry: entry, location: entryLocation(path, &unnamed), reason: transfer.ReasonMeaning(highest.Reason),
		})
	}
	return entries
}

// removedRefusals returns the refusals of before that omitting an entry cleared:
// none when the omission left a setting referring to the entry, whose refusal
// stands in for the whole walk and clears nothing.
func removedRefusals(before, after []transfer.TransferRefusal) []transfer.TransferRefusal {
	if slices.ContainsFunc(after, func(refusal transfer.TransferRefusal) bool {
		return refusal.Reason == transfer.ReasonOmittedEntryReferenced
	}) {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(before), func(refusal transfer.TransferRefusal) bool {
		return slices.ContainsFunc(after, func(remaining transfer.TransferRefusal) bool {
			return remaining.Reason == refusal.Reason && remaining.Offset == refusal.Offset
		})
	})
}

// entryLocation renders an entry's path for a prompt: a segment shows when it
// is a plain name and renders as "<key N>" otherwise.
func entryLocation(path []string, unnamed *int) []string {
	location := make([]string, 0, len(path))
	for _, segment := range path {
		if transfer.SafeEntryName(segment) {
			location = append(location, segment)
			continue
		}
		*unnamed++
		location = append(location, "<key "+strconv.Itoa(*unnamed)+">")
	}
	return location
}

// offeredPattern is the pattern an offer makes for its Paths entry at index.
type offeredPattern struct {
	index   int
	pattern string
}

// declareOffer builds the offer for a member whose every refusal is an
// unreviewed path: the offered pattern of each representable path, and the
// count of paths no pattern could represent. ok is false when the member is
// not declarable.
func (run seedRun) declareOffer(file transferredFile) (DeclareOffer, []offeredPattern, int, bool) {
	// Only an unreviewed-path refusal is declarable, so equal counts mean every
	// refusal is one; a refusal no walk produced has neither.
	if len(file.result.Declarable) == 0 || len(file.result.Declarable) != len(file.result.Refusals) {
		return DeclareOffer{}, nil, 0, false
	}
	offer := DeclareOffer{
		Agent:         run.agentName,
		HostPath:      file.hostPath,
		Paths:         nil,
		decoded:       file.result.Declarable,
		HeaderSecrets: nil,
	}
	var offered []offeredPattern
	undeclarable := 0
	for index, refused := range file.result.Refusals {
		offer.Paths = append(offer.Paths, refused.Location)
		if pattern, ok := offer.Pattern(index); ok {
			offered = append(offered, offeredPattern{index: index, pattern: pattern})
		} else {
			undeclarable++
		}
	}
	return offer, offered, undeclarable, true
}

// transferSeedUnit walks every member of the harness's transfer unit through
// the strict transfer with the loaded and the accepted patterns, and returns
// what installs: every member or none. It records the accepted patterns for
// the install to save.
func (run seedRun) transferSeedUnit(
	policy transfer.TransferPolicy, members []seedCandidate, loaded []keypattern.Pattern, decl declarations,
) transferUnit {
	run.omit = decl.omit
	declared := envsecret.DeclaredForTransfer(run.paths, run.slug)
	unit := transferUnit{
		declared: declared, installs: nil, refusals: nil, undeclarable: decl.undeclarable,
		unsaved: false, unconfirmed: false, checkedOnly: nil, acceptedPatterns: nil,
	}
	patterns := slices.Concat(loaded, decl.patterns)
	parsed := parseUnit(policy, members)
	var walked []transferredFile
	for _, member := range members {
		file, refusal := run.transferMember(policy, member, patterns, declared, parsed)
		if refusal != "" {
			unit.refusals = append(unit.refusals, refusal)
			continue
		}
		walked = append(walked, file)
	}
	unit.refusals = append(unit.refusals, crossMemberRefusals(policy, walked, decl)...)
	if len(unit.refusals) > 0 {
		consequence := "No part of this config unit was imported, including any otherwise eligible settings. " +
			"Existing managed config and secrets are unchanged."
		var eligible []string
		for _, file := range walked {
			if file.copied {
				eligible = append(eligible, "`"+filepath.Base(file.path)+"`")
			}
		}
		if len(eligible) > 0 {
			consequence = "No part of this config unit was imported, including otherwise eligible settings in " +
				strings.Join(eligible, ", ") + ". Existing managed config and secrets are unchanged."
		}
		unit.refusals[0] += " " + consequence + fmt.Sprintf(
			" Configure the settings you want manually in the per-slug agent config at `%s`. "+
				"If a config override replaces it, edit the config your agent actually uses.", run.targetDir)
		return unit
	}
	for _, file := range walked {
		if file.copied {
			unit.installs = append(unit.installs, file)
		} else {
			unit.checkedOnly = append(unit.checkedOnly, file.hostPath)
		}
	}
	if len(unit.installs) > 0 {
		// A pattern no copy installs under would authorize nothing yet.
		unit.acceptedPatterns = decl.raw
	}
	return unit
}

// saveAcceptedPatterns appends the unit's accepted patterns to the per-slug
// scope as the install's last write, and reports whether the install stands:
// an unconfirmed save is in place, an unsaved one authorizes nothing, so the
// install rolls back.
func (run seedRun) saveAcceptedPatterns(unit *transferUnit) bool {
	if len(unit.acceptedPatterns) == 0 {
		return true
	}
	err := appendPatterns(run.paths, run.slug, run.agentName, unit.acceptedPatterns)
	switch {
	case errors.Is(err, atomicwrite.ErrInstalled):
		unit.unconfirmed = true
	case err != nil:
		unit.unsaved = true
		return false
	}
	return true
}

// transferMember walks one member and returns its refusal text, empty when it
// passes. A member the transfer does not copy (config.json) passes only while
// it holds no path the write-back would hold fixed.
func (run seedRun) transferMember(
	policy transfer.TransferPolicy, member seedCandidate, patterns []keypattern.Pattern,
	declared envsecret.TransferDeclarations, unit parsedUnit,
) (transferredFile, string) {
	skipped := transferredFile{seedCandidate: member, result: emptyTransferResult(), copied: false}
	content, ok := readback.ReadCappedFile(member.hostPath, readback.MaxHashedBytes)
	if !ok {
		// gomutants:disable-next-line RETURN_ZERO reason="an unreadable member's empty result has nothing a unit check reads"
		return skipped, fmt.Sprintf(
			"Did not copy `%s`: it is unreadable or over the %d-byte cap.", member.hostPath, readback.MaxHashedBytes)
	}
	request := transfer.TransferRequest{
		Path: member.path, Content: content, Policy: policy, Direction: transfer.TransferSeed,
		UserPatterns: patterns, DeclaredEnvVars: declared.Hosts, HeaderScopes: declared.HeaderBound,
		LiteralPlaceholders: declared.LiteralPlaceholders,
		UnitDocuments:       unit.besides(member),
		Omit:                run.omit[member.hostPath],
		OmitNames:           omittedNames(run.omit),
	}
	if !policy.FileSupported(member.path) {
		document, refusal := run.uncopiedMember(policy, member, request)
		// The unit checks read its document, so it is kept although never copied.
		skipped.result.Original = document
		return skipped, refusal
	}
	result := transfer.Transfer(request)
	file := transferredFile{seedCandidate: member, result: result, copied: true}
	return file, transfer.Render(member.hostPath, run.agentName, transfer.TransferSeed, result.Refusals)
}

// parsedUnit maps a unit member's host path to its parsed document.
type parsedUnit map[string]*configdecode.TransferDocument

// parseUnit parses every member the transfer copies: a name only an uncopied
// member (config.json) declares would not reach the sandbox. A member that
// does not read or parse refuses on its own walk, so it declares nothing here.
func parseUnit(policy transfer.TransferPolicy, members []seedCandidate) parsedUnit {
	unit := parsedUnit{}
	for _, member := range members {
		if policy.FileSupported(member.path) {
			// An unreadable member reads as no content, which does not parse,
			// and a failed parse returns a nil document, which declares no name.
			content, _ := readback.ReadCappedFile(member.hostPath, readback.MaxHashedBytes)
			format, _ := configdecode.FormatFor(member.path)
			unit[member.hostPath], _ = configdecode.ParseTransfer(format, content, readback.MaxHashedBytes)
		}
	}
	return unit
}

// besides returns the documents of the unit's other members.
func (unit parsedUnit) besides(member seedCandidate) []*configdecode.TransferDocument {
	var documents []*configdecode.TransferDocument
	for hostPath, document := range unit {
		if hostPath != member.hostPath {
			documents = append(documents, document)
		}
	}
	return documents
}

// uncopiedMember checks a unit member the transfer never copies and returns
// its parsed document, or its refusal text: it refuses the unit when the
// member holds a path the write-back holds fixed, since opencode2 would apply
// it beside the managed config; otherwise it is skipped.
func (run seedRun) uncopiedMember(
	policy transfer.TransferPolicy, member seedCandidate, request transfer.TransferRequest,
) (*configdecode.TransferDocument, string) {
	format, _ := configdecode.FormatFor(member.path)
	document, err := configdecode.ParseTransfer(format, request.Content, readback.MaxHashedBytes)
	if err != nil || holdsFixedGroup(policy, document.Root, nil) {
		return nil, transfer.Render(member.hostPath, run.agentName, transfer.TransferSeed,
			[]transfer.TransferRefusal{transfer.FileRefusal(transfer.ReasonUnsupportedFile)})
	}
	if transfer.ReferencesOmittedEntry(document, request.OmitNames) {
		return nil, transfer.Render(member.hostPath, run.agentName, transfer.TransferSeed,
			[]transfer.TransferRefusal{transfer.FileRefusal(transfer.ReasonOmittedEntryReferenced)})
	}
	return document, ""
}

// holdsFixedGroup reports whether any path in the tree is one the policy's
// write-back compares.
func holdsFixedGroup(policy transfer.TransferPolicy, node *configdecode.TransferValue, keyPath []string) bool {
	for _, member := range node.Members {
		childPath := append(slices.Clone(keyPath), member.Key)
		if policy.Compare(childPath) != transfer.CompareNone || holdsFixedGroup(policy, member.Value, childPath) {
			return true
		}
	}
	return false
}

// splitSpellingRefusal refuses the unit as ambiguous when the two spellings
// of one pair are split across its members.
func splitSpellingRefusal(policy transfer.TransferPolicy, walked []transferredFile) string {
	for _, pair := range policy.SpellingPairs() {
		var first, second []string
		for _, file := range walked {
			if lookupPath(file.result.Original, strings.Split(pair[0], ".")) {
				first = append(first, file.hostPath)
			}
			if lookupPath(file.result.Original, strings.Split(pair[1], ".")) {
				second = append(second, file.hostPath)
			}
		}
		if len(first) > 0 && len(second) > 0 {
			return transfer.Render(second[0], "", transfer.TransferSeed,
				[]transfer.TransferRefusal{transfer.FileRefusal(transfer.ReasonAmbiguousDocument)})
		}
	}
	return ""
}

// crossMemberResidue refuses the unit when a literal one member's transfer
// replaced by a secret still appears in another member's installed document:
// each walk checks only its own. The check reads decoded values, so an
// escaped character does not hide the literal.
func crossMemberResidue(walked []transferredFile) string {
	for _, source := range walked {
		for _, credential := range source.result.Credentials {
			for _, file := range walked {
				// An uncopied member installs no document, so it never matches.
				if transfer.DocumentContains(file.result.Installed, credential.Value) {
					return transfer.Render(file.hostPath, "", transfer.TransferSeed,
						[]transfer.TransferRefusal{transfer.FileRefusal(transfer.ReasonExcludedPath)})
				}
			}
		}
	}
	return ""
}

// splitProviderRefusal refuses the unit as ambiguous when two members declare
// the same provider: the harness merges them, so one member's baseURL would
// redirect the other's key away from the host its secret is scoped to.
func splitProviderRefusal(walked []transferredFile) string {
	originals := make([]*configdecode.TransferDocument, 0, len(walked))
	for _, file := range walked {
		originals = append(originals, file.result.Original)
	}
	index, split := transfer.SplitProviderMember(originals)
	if !split {
		return ""
	}
	return transfer.Render(walked[index].hostPath, "", transfer.TransferSeed,
		[]transfer.TransferRefusal{transfer.FileRefusal(transfer.ReasonAmbiguousDocument)})
}

// splitMCPServerRefusal refuses the unit when two members give one MCP server
// an endpoint.
func splitMCPServerRefusal(walked []transferredFile) string {
	originals := make([]*configdecode.TransferDocument, 0, len(walked))
	for _, file := range walked {
		originals = append(originals, file.result.Original)
	}
	index, split := transfer.SplitMCPServerMember(originals)
	if !split {
		return ""
	}
	return "Did not copy `" + walked[index].hostPath + "`: more than one config file gives an MCP server a " +
		"`type` or `url`; declare each server in one file. Your host file is unchanged."
}

// crossMemberRefusals are the refusals that only the walked members together
// show: a setting split across them, a token the dialog did not name, and
// residue one member leaves for another.
func crossMemberRefusals(
	policy transfer.TransferPolicy, walked []transferredFile, decl declarations,
) []string {
	var refusals []string
	for _, refusal := range []string{
		splitSpellingRefusal(policy, walked), splitProviderRefusal(walked), splitMCPServerRefusal(walked),
		unofferedHeaderSecretRefusal(walked, decl), crossMemberResidue(walked),
	} {
		if refusal != "" {
			refusals = append(refusals, refusal)
		}
	}
	return refusals
}

// unofferedHeaderSecretRefusal refuses the unit when a header token under a
// pattern accepted in this run is not one the offer named: the host config
// changed while the dialog was open, and the token would be stored for a host
// or header the user did not see.
func unofferedHeaderSecretRefusal(walked []transferredFile, decl declarations) string {
	accepted := keypattern.NewSet(decl.patterns)
	for _, file := range walked {
		for _, secret := range headerSecretsOf(file) {
			offered := slices.ContainsFunc(decl.headerSecrets, func(named transfer.HeaderSecret) bool {
				return named.Host == secret.Host && slices.Equal(named.Path, secret.Path)
			})
			if accepted.Match(secret.Path, false) && !offered {
				return "Did not copy `" + file.hostPath + "`: a header token would be stored for a host or header " +
					"the import dialog did not name, because the config changed while it was open. Run it again."
			}
		}
	}
	return ""
}

// lookupPath reports whether the member names lead from the document root to
// a value.
func lookupPath(document *configdecode.TransferDocument, names []string) bool {
	node := document.Root
	for _, name := range names {
		index := slices.IndexFunc(node.Members, func(member configdecode.TransferMember) bool {
			return member.Key == name
		})
		if index < 0 {
			return false
		}
		node = node.Members[index].Value
	}
	return true
}

// admitTransferred decides every installing member's bindings before the seed
// writes anything: a credential another member claims differently, one a user
// scope declares differently, or one whose name the project scope declares
// refuses the whole unit, and so does a dependency neither introduced nor
// declared.
func (run seedRun) admitTransferred(
	installs []transferredFile,
	declared envsecret.TransferDeclarations,
) ([]admittedTransfer, string) {
	var claimed []readback.Credential
	for _, file := range installs {
		claimed = append(claimed, file.result.Credentials...)
	}
	run.conflicted = conflictedSeedEnvVars(claimed)
	var admitted []admittedTransfer
	for _, file := range installs {
		introduced := map[string]bool{}
		for _, credential := range file.result.Credentials {
			if declared.ProjectOwned[credential.EnvVar] {
				return nil, file.hostPath + " (" + credential.EnvVar + " is declared in the project's env.secret.yaml, which overrides the seed's secret)"
			}
			introduced[credential.EnvVar] = true
		}
		for _, name := range file.result.Dependencies {
			// The walk already held a header-limited secret to its header.
			_, bound := declared.HeaderBound[name]
			if _, ok := declared.Hosts[name]; !ok && !bound && !introduced[name] {
				return nil, file.hostPath + " (" + name + " is referenced but not declared)"
			}
		}
		newBindings, err := run.bindings(file.result.Credentials)
		if err != nil {
			return nil, file.hostPath + " (" + err.Error() + ")"
		}
		admitted = append(admitted, admittedTransfer{transferredFile: file, newBindings: newBindings})
	}
	return admitted, ""
}

// admittedTransfer is a transferred member whose bindings hold, with the
// secrets the seed writes for it.
type admittedTransfer struct {
	transferredFile

	newBindings []readback.Credential
}

// writeTransferSecrets writes a member's new secrets. It is a seam so a test
// can fail it after the unit was admitted.
var writeTransferSecrets = writeSeedSecrets

// writeManagedCopy writes one managed config copy. It is a seam so a test can
// fail a write after the rename.
var writeManagedCopy = atomicwrite.WriteFileMode

// removeManagedCopy removes a copy a failed install wrote. It is a seam so a
// test can fail the rollback.
var removeManagedCopy = os.Remove

// appendPatterns saves accepted patterns to the per-slug scope. It is a seam so
// a test can fail the save after the rename.
var appendPatterns = learnpatterns.Append

// existingCopies returns the managed unit members already in the per-slug
// agent config dir, whether or not the unit would write them: one that
// appeared while the offer was open is the user's, the seed never overwrites
// it, and the harness would merge it with what the seed writes. A dir it
// cannot list is returned itself, so the seed refuses rather than guess.
func (run seedRun) existingCopies(policy transfer.TransferPolicy) []string {
	entries, err := os.ReadDir(run.targetDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return []string{run.targetDir}
	}
	var existing []string
	for _, entry := range entries {
		if policy.FileSupported(entry.Name()) {
			existing = append(existing, filepath.Join(run.targetDir, entry.Name()))
		}
	}
	return existing
}

func (run seedRun) managedTarget(file admittedTransfer) string {
	return filepath.Join(run.targetDir, filepath.Base(file.hostPath))
}

// installOutcome is what installTransferred did: the secrets it migrated and
// what a failed install's rollback could not undo.
type installOutcome struct {
	migrated int
	// leftoverCopies are managed copies the install wrote and could not remove.
	leftoverCopies []string
	// preservedCopies are copies that changed after the install wrote them.
	preservedCopies []string
	// unrestoredSecretFile is the secret file the rollback could not restore,
	// empty when it was restored or never written.
	unrestoredSecretFile string
	// unconfirmed are the files an install wrote whose durability could not be
	// confirmed: each is in place, so it is reported, never rolled back.
	unconfirmed []string
}

// installed reports whether a write's content is in place, recording path as
// unconfirmed when only a durability step after the rename failed.
func (o *installOutcome) installed(path string, err error) bool {
	if err == nil {
		// A later write that is confirmed supersedes an earlier unconfirmed one.
		o.unconfirmed = slices.DeleteFunc(o.unconfirmed, func(unconfirmed string) bool { return unconfirmed == path })
		return true
	}
	if errors.Is(err, atomicwrite.ErrInstalled) {
		if !slices.Contains(o.unconfirmed, path) {
			o.unconfirmed = append(o.unconfirmed, path)
		}
		return true
	}
	return false
}

// errPatternsUnsaved fails an install whose accepted patterns could not be saved.
var errPatternsUnsaved = errors.New("the accepted patterns could not be saved")

// writesSecrets reports whether installing admitted writes a secret.
func writesSecrets(admitted []admittedTransfer) bool {
	return slices.ContainsFunc(admitted, func(file admittedTransfer) bool { return len(file.newBindings) > 0 })
}

// secretFile is the per-slug env.secret.yaml the install writes.
func (run seedRun) secretFile() string {
	return filepath.Join(run.scopeDir, configpaths.EnvSecretFileName+".yaml")
}

// secretFileIsLink reports whether the secret file is a symbolic link, dangling
// or not: its target may be shared with another repository, whose seed the
// slug lock does not serialize, so a snapshot restore could undo that seed.
func (run seedRun) secretFileIsLink() bool {
	info, err := os.Lstat(run.secretFile())
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

// installTransferred writes every admitted member's new secrets, then every
// managed copy, then the unit's accepted patterns. It snapshots the secret file, under the config read bound,
// only when it writes a secret. A failure removes the copies this call wrote
// and restores the secret file as it was, so the unit installs whole or not at
// all and a failed seed leaves no declaration behind; the outcome names what
// that rollback could not undo.
func (run seedRun) installTransferred(admitted []admittedTransfer, unit *transferUnit) (installOutcome, error) {
	var outcome installOutcome
	var secrets *fileSnapshot
	if writesSecrets(admitted) {
		snapshot, err := snapshotFile(run.secretFile())
		if err != nil {
			return installOutcome{}, err
		}
		secrets = snapshot
	}
	var written []managedCopy
	rollBack := func(cause error) (installOutcome, error) {
		// A rolled-back write is no longer in place, so none is unconfirmed.
		return run.rollBack(written, secrets), cause
	}
	for _, file := range admitted {
		for _, credential := range file.newBindings {
			// One secret per write, so a write already in place never stops
			// the next one.
			err := writeTransferSecrets(run.scopeDir, []readback.Credential{credential})
			if !outcome.installed(secrets.path, err) {
				return rollBack(err)
			}
		}
		outcome.migrated += len(file.result.Credentials)
	}
	for _, file := range admitted {
		target := run.managedTarget(file)
		err := writeManagedCopy(target, file.result.Content, managedConfigMode)
		if !outcome.installed(target, err) {
			// gomutants:disable-next-line ERRORF_WRAP reason="the caller reports a failed install by its files and never reads the cause"
			return rollBack(fmt.Errorf("write managed config %s: %w", file.path, err))
		}
		written = append(written, managedCopy{path: target, content: file.result.Content})
	}
	if !run.saveAcceptedPatterns(unit) {
		return rollBack(errPatternsUnsaved)
	}
	return outcome, nil
}

// managedCopy is a copy this install wrote.
type managedCopy struct {
	path    string
	content []byte
}

// changed reports whether the path no longer holds the regular file the install
// wrote. A path that is gone has not changed: there is nothing left to keep.
func (c managedCopy) changed() bool {
	info, err := os.Lstat(c.path)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	// Only a regular file is read: a FIFO would block, and a link is not the copy.
	if err != nil || !info.Mode().IsRegular() {
		return true
	}
	current, err := configread.ReadFile(c.path)
	return err != nil || !bytes.Equal(current, c.content)
}

// rollBack removes the copies a failed install wrote and, when the install
// writes secrets, restores the secret file from its snapshot. A copy that
// changed in between is kept. The outcome names what was kept, what could not
// be removed, and the secret file it could not restore, which may hold the
// user's own declarations and is never offered for removal.
func (run seedRun) rollBack(written []managedCopy, secrets *fileSnapshot) installOutcome {
	var outcome installOutcome
	for _, managed := range written {
		if managed.changed() {
			outcome.preservedCopies = append(outcome.preservedCopies, managed.path)
		} else if ignoreError(removeManagedCopy(managed.path), os.ErrNotExist) != nil {
			outcome.leftoverCopies = append(outcome.leftoverCopies, managed.path)
		}
	}
	if secrets != nil && secrets.restore() != nil {
		outcome.unrestoredSecretFile = secrets.path
	}
	return outcome
}

// removeDirectory is a seam so a test can fail a directory removal.
var removeDirectory = syscall.Rmdir

// removeEmptyDirectories removes root and the directories below it, deepest
// first, keeping every one that holds something.
func removeEmptyDirectories(root string) error {
	var directories []string
	walkErr := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() {
			directories = append(directories, path)
		}
		return err
	})
	for _, directory := range slices.Backward(directories) {
		err := removeDirectory(directory)
		if err != nil && !errors.Is(err, syscall.ENOTEMPTY) && !errors.Is(err, os.ErrNotExist) {
			// Rmdir reports a bare errno, which names no directory.
			return fmt.Errorf("remove %s: %w", directory, err)
		}
	}
	return ignoreError(walkErr, os.ErrNotExist)
}

// fileSnapshot is a file's content and mode before the seed wrote it, or its
// absence.
type fileSnapshot struct {
	path    string
	existed bool
	data    []byte
	mode    os.FileMode
}

func snapshotFile(path string) (*fileSnapshot, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT reason="restore removes a file that did not exist, so its mode is never read"
		return &fileSnapshot{path: path, existed: false, data: nil, mode: 0}, nil
	}
	// gomutants:disable-next-line BRANCH_IF reason="a path stat cannot read, the read cannot open either, and it fails with the same error"
	if err != nil {
		return nil, fmt.Errorf("read %s before the seed writes it: %w", path, err)
	}
	data, err := configread.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s before the seed writes it: %w", path, err)
	}
	return &fileSnapshot{path: path, existed: true, data: data, mode: info.Mode().Perm()}, nil
}

// restore puts the file back as the snapshot found it.
func (s fileSnapshot) restore() error {
	if !s.existed {
		return ignoreError(removeManagedCopy(s.path), os.ErrNotExist)
	}
	return ignoreError(atomicwrite.WriteFileMode(s.path, s.data, s.mode), atomicwrite.ErrInstalled)
}

// ignoreError returns err unless it is ignored: a copy already gone needs no
// removal, and a write whose only failure followed the rename is in place.
func ignoreError(err, ignored error) error {
	if errors.Is(err, ignored) {
		return nil
	}
	return err
}

// emptyTransferResult is the result of a member no walk produced.
func emptyTransferResult() transfer.TransferResult {
	//exhaustruct:ignore // no walk ran, so every field is empty
	return transfer.TransferResult{}
}

// installedOmissions returns the rendered locations of the offered entries an
// admitted member's locked walk actually left out.
func installedOmissions(offered []omittedEntry, admitted []admittedTransfer) [][]string {
	var locations [][]string
	for _, entry := range offered {
		installed := slices.ContainsFunc(admitted, func(file admittedTransfer) bool {
			return slices.ContainsFunc(file.result.Omitted, func(path []string) bool {
				return slices.Equal(path, entry.path)
			})
		})
		if installed {
			locations = append(locations, entry.location)
		}
	}
	return locations
}
