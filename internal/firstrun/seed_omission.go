package firstrun

import (
	"slices"
	"strconv"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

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

// omittedEntry is one entry an accepted offer leaves out of a host file.
type omittedEntry struct {
	path     []string
	location []string
}

// offerOmissions offers, per member that refuses, to leave out the whole
// entries (see transfer.OmittableEntries) whose omission lets the member import, and returns the
// accepted entries per host file. A member the omission would not fix, or one
// a remaining setting refers to a dropped entry of, is not offered.
func (run seedRun) offerOmissions(
	policy transfer.TransferPolicy, members []seedCandidate, declared envsecret.TransferDeclarations, opts SeedOptions,
) (map[string][]transfer.OmitEntry, []omittedEntry) {
	omit := map[string][]transfer.OmitEntry{}
	var omitted []omittedEntry
	for _, member := range members {
		base := run.transferMember(policy, members, member, opts.Patterns, declared)
		culprits := run.refusingEntries(policy, members, member, base, opts.Patterns, declared)
		if len(culprits) == 0 {
			continue
		}
		fixed := run
		fixed.omit = map[string][]transfer.OmitEntry{member.hostPath: entriesOf(culprits)}
		after := fixed.transferMember(policy, members, member, opts.Patterns, declared)
		if undeclarable(after) > 0 || run.unitRefersToOmitted(policy, members, member, fixed) {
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
func (run seedRun) unitRefersToOmitted(
	policy transfer.TransferPolicy, members []seedCandidate, omitting seedCandidate, fixed seedRun,
) bool {
	omitted := omittedPaths(fixed.omit)
	for _, other := range members {
		if other.hostPath == omitting.hostPath {
			continue
		}
		if run.memberRefersTo(policy, other, omitted) {
			return true
		}
	}
	return false
}

// memberRefersTo reports whether a unit member, copied or not, holds a setting
// that refers to an entry at one of the omitted paths.
func (run seedRun) memberRefersTo(
	policy transfer.TransferPolicy, member seedCandidate, omitted [][]string,
) bool {
	content, _ := readback.ReadCappedFile(member.hostPath, readback.MaxHashedBytes)
	format, _ := configdecode.FormatFor(member.path)
	document, _ := configdecode.ParseTransfer(format, content, readback.MaxHashedBytes)
	return transfer.ReferencesOmittedEntry(policy, document, omitted)
}

// refusingEntry is a whole entry whose omission removes refusals.
type refusingEntry struct {
	entry    transfer.OmitEntry
	location []string
	reason   string
}

// omittedPaths returns the path of every entry left out, over all members.
func omittedPaths(omit map[string][]transfer.OmitEntry) [][]string {
	var paths [][]string
	for _, entries := range omit {
		for _, entry := range entries {
			paths = append(paths, entry.Path)
		}
	}
	return paths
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
	policy transfer.TransferPolicy, members []seedCandidate, member seedCandidate, base transferredFile,
	patterns []keypattern.Pattern, declared envsecret.TransferDeclarations,
) []refusingEntry {
	var entries []refusingEntry
	if len(base.result.Refusals) == 0 {
		return entries
	}
	unnamed := 0
	for _, path := range transfer.OmittableEntries(policy, base.result.Original) {
		// Selected hooks stay, and their pruned table has no fingerprint of the host's.
		if run.hooks[member.hostPath].fingerprint != "" && underHooks(path) {
			continue
		}
		entry := transfer.OmitEntry{Path: path, Fingerprint: transfer.EntryFingerprint(base.result.Original, path)}
		trial := run
		trial.omit = map[string][]transfer.OmitEntry{member.hostPath: {entry}}
		after := trial.transferMember(policy, members, member, patterns, declared)
		removed := removedRefusals(base.result.Refusals, after.result.Refusals)
		if len(removed) == 0 {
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
