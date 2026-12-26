package transfer

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
)

// besideUnreviewedMeaning explains a save refused because a saved setting would
// share its entry with an unreviewed one.
const besideUnreviewedMeaning = "a setting to save depends on one agents-sandbox has not reviewed"

// CheckSaved walks the unit the next start would read once changes are saved:
// managed is the managed file's content as provisioning merges it, beside the
// session's other files. Reviewed changes that pass one by one can still
// combine with what the managed config holds now into something the policy
// refuses. An unreviewed setting there is exempt from its review alone, and
// only where no change depends on it.
func (r WriteBackResult) CheckSaved(managed []byte, changes [][]string) []UnitRefusal {
	req := r.request.saving(managed, r, changes)
	walked, refusals := walkUnit(req)
	if len(refusals) > 0 {
		return refusals
	}
	saved, refusal := MergeUnit(req.Policy, walked.originals())
	if refusal != nil {
		return []UnitRefusal{*refusal}
	}
	if refusal := walked.residue(); refusal != nil {
		return []UnitRefusal{*refusal}
	}
	if slices.ContainsFunc(changes, func(change []string) bool {
		return dependsOnUnreviewed(req.Policy, saved, change, walked)
	}) {
		refusal := FileRefusal(ReasonUnsupportedPath)
		refusal.Meaning = besideUnreviewedMeaning
		return []UnitRefusal{{File: req.Policy.ManagedFile(), Refusal: refusal}}
	}
	return nil
}

// saving returns the request with managed in place of the managed file, and
// with the secrets the changes' replaced literals are proposed as declared.
func (req WriteBackRequest) saving(managed []byte, result WriteBackResult, changes [][]string) WriteBackRequest {
	req.Files = slices.DeleteFunc(slices.Clone(req.Files), func(file UnitFile) bool {
		return file.Path == req.Policy.ManagedFile()
	})
	req.Files = append(req.Files, UnitFile{Path: req.Policy.ManagedFile(), Content: managed})
	hosts, headers, literal := map[string][]string{}, map[string]envsecret.HeaderScope{}, map[string]bool{}
	maps.Copy(hosts, req.DeclaredEnvVars)
	maps.Copy(headers, req.HeaderScopes)
	maps.Copy(literal, req.LiteralPlaceholders)
	for _, credential := range result.Credentials {
		if !slices.ContainsFunc(changes, func(change []string) bool { return pathWithin(credential.Path, change) }) {
			continue
		}
		literal[credential.EnvVar] = true
		if len(credential.HeaderFields) == 0 {
			hosts[credential.EnvVar] = credential.Hosts
			continue
		}
		headers[credential.EnvVar] = envsecret.HeaderScope{Hosts: credential.Hosts, Fields: credential.HeaderFields}
	}
	req.DeclaredEnvVars, req.HeaderScopes, req.LiteralPlaceholders = hosts, headers, literal
	return req
}

// withoutDependent returns the changes to save and those withheld, whose meaning
// rests on an unreviewed setting: one that depends on such a setting where it
// stays, one that targets a provider whose entry is not saved as the session left
// it, and one that names an entry, such as an MCP server, that is left out.
func (c *writeBackComparison) withoutDependent(changes [][]string) ([][]string, [][]string) {
	var kept, dependent, targets [][]string
	for _, change := range changes {
		if dependsOnUnreviewed(c.policy, c.effect, change, c.walked) {
			dependent = append(dependent, change)
		} else {
			targets = append(targets, change)
		}
	}
	var incomplete [][]string
	for _, path := range slices.Concat(c.leftOut, dependent) {
		if entry := providerEntryOf(c.policy, path); entry != nil {
			incomplete = append(incomplete, entry)
		}
	}
	names := c.leftOutEntryNames()
	for _, change := range targets {
		target := c.policy.ProviderEntry(targetedProvider(c.policy, c.effect, change))
		// Among the reviewed settings, only a permission rule names a server.
		if holdsPath(incomplete, target) ||
			change[0] == keyPermissions && referencesAny(lookupMember(c.effect, change...), names) {
			dependent = append(dependent, change)
		} else {
			kept = append(kept, change)
		}
	}
	return kept, dependent
}

// targetedProvider is the id of the provider a setting such as a model names;
// empty for any other setting, and for one document does not hold.
func targetedProvider(policy WriteBackPolicy, document *configdecode.TransferDocument, change []string) string {
	value := lookupMember(document, change...)
	if value == nil {
		return ""
	}
	//exhaustruct:ignore // a consent row reads only the document
	context := &PolicyContext{Direction: TransferWriteBack, Document: document}
	consent, _ := policy.Consent(change, value, context)
	return consent.Provider
}

// SetsOrTargetsProvider reports whether a change lies in a provider entry or
// names a provider, as a model does.
func (r WriteBackResult) SetsOrTargetsProvider(change []string) bool {
	return providerOf(r.request.Policy, r.Effect, change) != ""
}

// providerOf is the id of the provider a change lies in the entry of, or
// targets; empty for any other change.
func providerOf(policy WriteBackPolicy, document *configdecode.TransferDocument, change []string) string {
	if entry := providerEntryOf(policy, change); entry != nil {
		return entry[len(entry)-1]
	}
	return targetedProvider(policy, document, change)
}

// refusedInLeftOut refuses each setting the policy refuses by name or value
// inside an unreviewed one the session added or changed: leaving a setting out
// does not excuse what is in it.
func (c *writeBackComparison) refusedInLeftOut(req WriteBackRequest) []UnitRefusal {
	context := &PolicyContext{
		Direction: TransferWriteBack, Document: c.effect, DeclaredEnvVars: req.DeclaredEnvVars,
		HeaderScopes: req.HeaderScopes, LiteralPlaceholders: req.LiteralPlaceholders, UnitDocuments: nil,
	}
	var refusals []UnitRefusal
	for _, path := range c.leftOut {
		refusals = append(refusals, c.refusedBelow(path, lookupMember(c.effect, path...), context)...)
	}
	return refusals
}

func (c *writeBackComparison) refusedBelow(
	keyPath []string, node *configdecode.TransferValue, context *PolicyContext,
) []UnitRefusal {
	var refusals []UnitRefusal
	visit := func(childPath []string, child *configdecode.TransferValue) {
		decision := c.policy.Decides(childPath, child, context)
		if decision.Disposition != Refuse {
			refusals = append(refusals, c.refusedBelow(childPath, child, context)...)
			return
		}
		refusal := c.refusal(childPath)
		refusal.Refusal.Reason, refusal.Refusal.Meaning = decision.Reason, decision.Meaning
		refusals = append(refusals, refusal)
	}
	for _, member := range node.Members {
		visit(append(slices.Clone(keyPath), member.Key), member.Value)
	}
	for _, element := range node.Elements {
		visit(keyPath, element)
	}
	return refusals
}

// leftOutEntryNames are the ids of the entries, such as MCP servers, the session
// added or changed inside an unreviewed setting.
func (c *writeBackComparison) leftOutEntryNames() []string {
	var names []string
	for _, entry := range OmittableEntries(c.policy, c.effect) {
		comparison, _ := c.baseline.Compare(entry, lookupMember(c.effect, entry...))
		if len(entry) > 1 && comparison != NodeEqual &&
			slices.ContainsFunc(c.leftOut, func(path []string) bool { return pathWithin(entry, path) }) {
			names = append(names, entry[len(entry)-1])
		}
	}
	return names
}

// dependsOnUnreviewed reports whether an unreviewed setting of document can give
// change another meaning: it holds the change or lies in it, it lies in the
// provider entry the change is in, which it can redirect, or it configures the
// provider the change sets or targets under a spelling the policy does not know,
// such as opencode2's native providers table. A file the transfer never copies is
// not reviewed at all, so any mention of the provider there counts.
func dependsOnUnreviewed(
	policy WriteBackPolicy, document *configdecode.TransferDocument, change []string, walked walkedUnit,
) bool {
	provider := providerOf(policy, document, change)
	entry := providerEntryOf(policy, change)
	if provider != "" && slices.ContainsFunc(walked.walk.Members, func(member WalkedMember) bool {
		return member.Document != nil && namesMember(member.Document.Root, provider)
	}) {
		return true
	}
	return slices.ContainsFunc(walked.unreviewed, func(path []string) bool {
		return pathWithin(path, change) || pathWithin(change, path) || entry != nil && pathWithin(path, entry) ||
			provider != "" && namesMember(lookupMember(document, path...), provider)
	})
}

// namesMember reports whether an object in the tree has a member named name.
func namesMember(node *configdecode.TransferValue, name string) bool {
	return slices.ContainsFunc(node.Members, func(member configdecode.TransferMember) bool {
		return member.Key == name || namesMember(member.Value, name)
	}) || slices.ContainsFunc(node.Elements, func(element *configdecode.TransferValue) bool {
		return namesMember(element, name)
	})
}

// providerEntryOf is the provider entry keyPath names or lies in; nil outside one.
func providerEntryOf(policy WriteBackPolicy, keyPath []string) []string {
	for index := range keyPath {
		if entry := policy.ProviderEntry(keyPath[index]); pathWithin(keyPath, entry) {
			return entry
		}
	}
	return nil
}

func holdsPath(paths [][]string, keyPath []string) bool {
	return slices.ContainsFunc(paths, func(path []string) bool { return slices.Equal(path, keyPath) })
}

// holdsPathBelow reports whether one of paths lies in keyPath.
func holdsPathBelow(paths [][]string, keyPath []string) bool {
	return slices.ContainsFunc(paths, func(path []string) bool { return pathWithin(path, keyPath) })
}

// removeMembers removes the member at each path, which document holds.
func removeMembers(document *configdecode.TransferDocument, paths [][]string) {
	for _, path := range paths {
		last := len(path) - 1
		parent := lookupMember(document, path[:last]...)
		parent.Members = slices.DeleteFunc(parent.Members, func(member configdecode.TransferMember) bool {
			return member.Key == path[last]
		})
	}
}

// displayNames renders each path for a message. A segment is agent-writable, so
// it shows only when it is a plain name that neither reads as a secret nor holds
// one of the unit's credentials; any other is numbered.
func (unit walkedUnit) displayNames(paths [][]string) []string {
	var names []string
	unnamed := 0
	for _, path := range paths {
		segments := slices.Clone(path)
		for index, segment := range path {
			if !SafeEntryName(segment) || unit.holdsCredential(segment) {
				unnamed++
				segments[index] = "<key " + strconv.Itoa(unnamed) + ">"
			}
		}
		names = append(names, strings.Join(segments, "."))
	}
	return names
}

// holdsCredential reports whether name contains a literal the unit's walk
// classified as a credential.
func (unit walkedUnit) holdsCredential(name string) bool {
	return slices.ContainsFunc(unit.credentials, func(credential readback.Credential) bool {
		return strings.Contains(name, credential.Value)
	})
}
