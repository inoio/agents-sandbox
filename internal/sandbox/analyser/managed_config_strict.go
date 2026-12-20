package analyser

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configmerge"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/learnpatterns"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// strictManagedConfigFindings is the strict write-back: the session's config
// unit passes the strict boundary, its effect is compared with the baseline
// the session started from, and the settings it changed are written into the
// per-slug managed config, leaving every other setting there as it was. A
// refused unit, a missing baseline, or a credential that will not become a
// secret is reported, by file and location and never by value, and yields no
// finding. A per-slug managed config it cannot read is an error, which a
// replayed session keeps for a retry.
func strictManagedConfigFindings(f ManagedConfigFacts, policy transfer.WriteBackPolicy) ([]Finding, error) {
	if f.Baseline == nil {
		if f.unitChanged(policy) {
			f.warnf("%s", transfer.RenderBaseline(f.Agent, transfer.ReasonBaselineMissing))
		}
		return nil, nil
	}
	files, refusal := transfer.ReadUnit(f.Home, policy)
	if refusal != nil {
		f.warnUnitRefusals([]transfer.UnitRefusal{*refusal})
		return nil, nil
	}
	declared := envsecret.DeclaredForTransfer(f.Paths, f.Slug)
	result := transfer.WriteBack(transfer.WriteBackRequest{
		Policy: policy, Baseline: f.Baseline, Files: files,
		UserPatterns: learnpatterns.Load(f.Paths, f.Slug, f.Agent).Patterns, DeclaredEnvVars: declared.Hosts,
		LiteralPlaceholders: declared.LiteralPlaceholders,
	})
	if len(result.Refusals) > 0 {
		f.warnUnitRefusals(result.Refusals)
		return nil, nil
	}
	managedName := path.Base(policy.ManagedFile())
	layers := f.snippetLayers(managedName)
	if layers == nil {
		return nil, nil
	}
	others := otherMembers(policy, files)
	changes := withoutLayerOwned(f, layers.project, result.Changes)
	changes = withoutOtherMembers(f, managedName, others, changes)
	missing := missingMembers(f.BaselineMembers, files)
	changes, undetermined := withoutMissingMemberSettings(f, missing, changes)
	// Without a snippet the whole effect is written, so a removal alone is a
	// write too; a snippet is patched leaf by leaf and keeps what it holds. The
	// baseline does not tell which member held a removed setting, so with
	// another member a removal alone writes nothing: it may not be the managed
	// file's.
	if len(changes) == 0 && (!result.RemovesSettings || len(others) > 0 || len(missing) > 0) {
		return nil, nil
	}
	var write strictWrite
	var ok bool
	if layers.snippets {
		var err error
		write, ok, err = f.snippetWrite(layers, result, changes, policy.SpellingPairs())
		if err != nil {
			return nil, err
		}
	} else {
		write, ok = f.wholeEffectWrite(result, changes, others, undetermined)
	}
	if !ok {
		return nil, nil
	}
	changes, content, replaces := write.changes, write.content, write.replaces
	written, credentials, references := write.written, write.credentials, write.references
	requires, ok := f.requiredSecrets(credentials)
	if !ok {
		return nil, nil
	}
	requires = sortedUnique(append(requires, referencedNames(written)...))
	finding := newManagedConfigFinding(policy.ManagedFile(), content, requires)
	finding.Writes[0].ManagedConfig().Replaces = replaces
	finding.Writes[0].ManagedConfig().Layers, _ = layersDigest(layers)
	finding.Writes[0].ManagedConfig().References = references
	// Every strict write-back of the agent shares the summary, so the decline
	// memory is keyed by the content it writes, which holds only placeholders.
	contentDigest := sha256.Sum256([]byte(content))
	finding.Evidence.Digest = hex.EncodeToString(contentDigest[:])
	if consents := result.ConsentsFor(changes); len(consents) > 0 {
		finding.Evidence.Summary += "; it adds " + describeConsents(consents)
		finding.AlwaysAsk = true
	}
	return []Finding{finding.withEvidenceHash()}, nil
}

// strictWrite is the per-slug managed config a strict write-back proposes, with
// what it writes: the changes it keeps, the values they hold, and the
// credentials and references among them.
type strictWrite struct {
	content, replaces string
	changes           [][]string
	written           []*configdecode.TransferValue
	credentials       []readback.Credential
	references        []transfer.CredentialReference
}

func newStrictWrite(result transfer.WriteBackResult, changes [][]string) strictWrite {
	return strictWrite{
		content: "", replaces: ManagedConfigAbsent, changes: changes, written: effectAt(result.Effect, changes),
		credentials: writtenItems(result.Credentials, credentialPath, changes),
		references:  writtenItems(result.References, referencePath, changes),
	}
}

// snippetWrite patches the changes into the per-slug config, then keeps only
// the changes whose value survives the merge with the other snippets and
// patches again without the rest. False after reporting, or without a report
// when nothing is left to patch; the error is a per-slug config it cannot read.
func (f ManagedConfigFacts) snippetWrite(
	layers *snippetLayers, result transfer.WriteBackResult, changes [][]string, spellingPairs [][2]string,
) (strictWrite, bool, error) {
	write := newStrictWrite(result, changes)
	var ok bool
	var err error
	write.content, write.replaces, ok, err = f.patchedPerSlugConfig(layers, result.Effect, changes, spellingPairs)
	if !ok || err != nil {
		return write, false, err
	}
	surviving, ok := f.survivingChanges(layers, write.content, result.Effect, changes)
	if !ok {
		return write, false, nil
	}
	if len(surviving) == len(changes) {
		return write, true, nil
	}
	write = newStrictWrite(result, surviving)
	write.content, write.replaces, ok, err = f.patchedPerSlugConfig(layers, result.Effect, surviving, spellingPairs)
	return write, ok, err
}

// wholeEffectWrite writes the whole checked effect: without a snippet the
// launcher provisioned the drop-in copy, which the written snippet replaces on
// the next run. It leaves out the settings the unit's other files hold, and the
// ones a deleted provisioned member may set again.
func (f ManagedConfigFacts) wholeEffectWrite(
	result transfer.WriteBackResult, changes [][]string, others []memberDocument, undetermined [][]string,
) (strictWrite, bool) {
	held := others
	if len(undetermined) > 0 {
		held = append(slices.Clone(others), settingsMember(result.Effect, undetermined))
	}
	effect := withoutMemberSettings(result.Effect, held)
	content, ok := encodedConfig(f, effect)
	return strictWrite{
		content: content, replaces: ManagedConfigAbsent, changes: changes,
		written:     []*configdecode.TransferValue{effect.Root},
		credentials: outsideMembers(result.Credentials, credentialPath, held),
		references:  outsideMembers(result.References, referencePath, held),
	}, ok
}

// effectAt returns the effect's value at each changed path.
func effectAt(effect *configdecode.TransferDocument, changes [][]string) []*configdecode.TransferValue {
	values := make([]*configdecode.TransferValue, 0, len(changes))
	for _, change := range changes {
		values = append(values, lookupTransferPath(effect, change))
	}
	return values
}

// referencedNames returns the env-var names the written values reference, so
// the apply step checks again that a secret declares each.
func referencedNames(written []*configdecode.TransferValue) []string {
	var names []string
	for _, value := range written {
		names = append(names, transfer.ReferenceNames(value)...)
	}
	return names
}

// unitChanged reports whether the read-back saw a unit member change in this
// session; only then is a missing baseline worth reporting. The comparison
// itself runs on every session, so an edit an earlier session left in the
// home is still proposed.
func (f ManagedConfigFacts) unitChanged(policy transfer.WriteBackPolicy) bool {
	return slices.ContainsFunc(policy.UnitFiles(), f.changed)
}

// warnUnitRefusals reports each refused member once, by its highest refusal.
func (f ManagedConfigFacts) warnUnitRefusals(refusals []transfer.UnitRefusal) {
	byFile := map[string][]transfer.TransferRefusal{}
	var files []string
	for _, refusal := range refusals {
		if _, seen := byFile[refusal.File]; !seen {
			files = append(files, refusal.File)
		}
		byFile[refusal.File] = append(byFile[refusal.File], refusal.Refusal)
	}
	for _, file := range files {
		f.warnf("%s", transfer.Render(file, f.Agent, transfer.TransferWriteBack, byFile[file]))
	}
}

// writtenItems keeps the items whose path a change holds: a credential or
// reference under a setting the session left unchanged is not written.
func writtenItems[T any](items []T, pathOf func(T) []string, changes [][]string) []T {
	var kept []T
	for _, item := range items {
		if pathWritten(pathOf(item), changes) {
			kept = append(kept, item)
		}
	}
	return kept
}

func credentialPath(credential readback.Credential) []string { return credential.Path }

func referencePath(reference transfer.CredentialReference) []string { return reference.Path }

// pathWritten reports whether a change holds keyPath.
func pathWritten(keyPath []string, changes [][]string) bool {
	return slices.ContainsFunc(changes, func(change []string) bool {
		return len(change) <= len(keyPath) && slices.Equal(change, keyPath[:len(change)])
	})
}

// requiredSecrets returns the secrets the replaced literals need, and false
// after reporting when one will not be proposed: its placeholder would reach
// the managed config with no declaration behind it.
func (f ManagedConfigFacts) requiredSecrets(credentials []readback.Credential) ([]string, bool) {
	proposed := stringSet(f.SecretEnvVars)
	var names []string
	for _, credential := range credentials {
		if !proposed[credential.EnvVar] {
			f.warnf("Did not update the managed config: it holds a credential for %s that is not proposed as a "+
				"secret. It stays as it was.", credential.EnvVar)
			return nil, false
		}
		names = append(names, credential.EnvVar)
	}
	return sortedUnique(names), true
}

// withoutLayerOwned drops, after reporting it, each change at a path the
// project's agent config sets, or below a non-object value it sets: the
// project layer merges last, so the per-slug value would never take effect.
func withoutLayerOwned(f ManagedConfigFacts, project *configdecode.TransferDocument, changes [][]string) [][]string {
	if project == nil {
		return changes
	}
	var kept [][]string
	dropped := 0
	for _, change := range changes {
		if layerSets(project, change) {
			dropped++
			continue
		}
		kept = append(kept, change)
	}
	if dropped > 0 {
		f.warnf("Did not save %d changed setting(s) the project's agent config sets: the project config "+
			"overrides the managed one.", dropped)
	}
	return kept
}

// layerSets reports whether layer sets keyPath, or a non-object value above
// it that replaces the whole setting.
func layerSets(layer *configdecode.TransferDocument, keyPath []string) bool {
	// gomutants:disable-next-line INTEGER_DECREMENT,CONDITIONALS_BOUNDARY reason="the root is always an object and the full path is checked below, so neither end of the loop decides"
	for depth := 1; depth < len(keyPath); depth++ {
		if node := lookupTransferPath(layer, keyPath[:depth]); node != nil && node.Kind != configdecode.TransferObject {
			return true
		}
	}
	return lookupTransferPath(layer, keyPath) != nil
}

// memberDocument is a parsed unit member, by its home-relative path.
type memberDocument struct {
	file     string
	document *configdecode.TransferDocument
}

// otherMembers parses the unit's copied members other than the managed file.
// The write-back's own walk parsed each of them, so none fails here.
func otherMembers(policy transfer.WriteBackPolicy, files []transfer.UnitFile) []memberDocument {
	var members []memberDocument
	for _, file := range files {
		if file.Path == policy.ManagedFile() || !policy.FileSupported(file.Path) {
			continue
		}
		format, _ := configdecode.FormatFor(path.Base(file.Path))
		if document, err := configdecode.ParseTransfer(format, file.Content, readback.MaxHashedBytes); err == nil {
			members = append(members, memberDocument{file: file.Path, document: document})
		}
	}
	return members
}

// missingMembers returns the members the launcher provisioned that the session
// left no file for.
func missingMembers(provisioned []string, files []transfer.UnitFile) []string {
	return slices.DeleteFunc(slices.Clone(provisioned), func(member string) bool {
		return slices.ContainsFunc(files, func(file transfer.UnitFile) bool { return file.Path == member })
	})
}

// withoutMissingMemberSettings drops, after reporting it, each change at a
// setting the launcher provisioned. A provisioned member the session deleted
// holds its settings no more, and the baseline does not tell which of them it
// held: a setting saved here would be set again by that member's next
// provisioning, and the write-back would refuse both as ambiguous. A setting the
// provisioning did not set is kept.
func withoutMissingMemberSettings(
	f ManagedConfigFacts, missing []string, changes [][]string,
) ([][]string, [][]string) {
	if len(missing) == 0 {
		return changes, nil
	}
	var kept, dropped [][]string
	for _, change := range changes {
		if f.Baseline.Holds(change) {
			dropped = append(dropped, change)
		} else {
			kept = append(kept, change)
		}
	}
	if len(dropped) > 0 {
		f.warnf("Did not save %d changed setting(s) the launcher provisions: the session deleted %s, which may set "+
			"them again at the next start: %s.", len(dropped), strings.Join(missing, ", "), joinedPaths(dropped))
	}
	return kept, dropped
}

// settingsMember is a pseudo member holding the effect's value at each path,
// so the settings are left out of a config written whole like a member's.
func settingsMember(effect *configdecode.TransferDocument, paths [][]string) memberDocument {
	root := newTransferObject()
	for _, keyPath := range paths {
		setTransferPath(root, keyPath, lookupTransferPath(effect, keyPath))
	}
	return memberDocument{file: "", document: &configdecode.TransferDocument{Format: effect.Format, Root: root}}
}

// withoutOtherMembers drops, after reporting it per file, each change another
// member of the unit holds: saved to the managed file it would be set in two
// files on the next start, which the write-back then refuses as ambiguous. A
// member the launcher provisions through home: is rewritten at every start
// anyway.
func withoutOtherMembers(
	f ManagedConfigFacts, managedName string, members []memberDocument, changes [][]string,
) [][]string {
	var kept [][]string
	dropped := map[string]int{}
	for _, change := range changes {
		index := slices.IndexFunc(members, func(member memberDocument) bool {
			return lookupTransferPath(member.document, change) != nil
		})
		if index >= 0 {
			dropped[members[index].file]++
			continue
		}
		kept = append(kept, change)
	}
	for _, member := range members {
		if count := dropped[member.file]; count > 0 {
			f.warnf("Did not save %d changed setting(s) in `%s`: only settings in `%s` are saved. Set them "+
				"there, or in your agents-sandbox config when it provides that file.", count, member.file, managedName)
		}
	}
	return kept
}

// withoutMemberSettings returns a copy of the effect without the settings the
// members hold, dropping a container left empty by their removal. The members
// are disjoint from the rest of the effect, which the unit merge checked.
func withoutMemberSettings(
	effect *configdecode.TransferDocument, members []memberDocument,
) *configdecode.TransferDocument {
	root := cloneTransferValue(effect.Root)
	for _, member := range members {
		removeSettings(root, member.document.Root)
	}
	return &configdecode.TransferDocument{Format: effect.Format, Root: root}
}

// removeSettings removes from target every leaf the source object holds,
// descending into objects both hold.
func removeSettings(target, source *configdecode.TransferValue) {
	for _, sourceMember := range source.Members {
		index := slices.IndexFunc(target.Members, func(member configdecode.TransferMember) bool {
			return member.Key == sourceMember.Key
		})
		if index < 0 {
			continue
		}
		child := target.Members[index].Value
		// The unit merge refused any other overlap, so a source object's
		// counterpart is an object too.
		// gomutants:disable-next-line EXPRESSION_REMOVE reason="a source scalar's counterpart is a scalar, which has no members to remove and is deleted either way"
		if sourceMember.Value.Kind == configdecode.TransferObject {
			removeSettings(child, sourceMember.Value)
			if len(child.Members) > 0 {
				continue
			}
		}
		target.Members = slices.Delete(target.Members, index, index+1)
	}
}

// cloneTransferValue deep-copies a transfer tree.
func cloneTransferValue(value *configdecode.TransferValue) *configdecode.TransferValue {
	clone := *value
	clone.Members = nil
	for _, member := range value.Members {
		clone.Members = append(clone.Members, configdecode.TransferMember{
			Key: member.Key, KeyOffset: member.KeyOffset, Value: cloneTransferValue(member.Value),
		})
	}
	clone.Elements = nil
	for _, element := range value.Elements {
		clone.Elements = append(clone.Elements, cloneTransferValue(element))
	}
	return &clone
}

// outsideMembers keeps the credentials or references no other member holds.
func outsideMembers[T any](items []T, pathOf func(T) []string, members []memberDocument) []T {
	var kept []T
	for _, item := range items {
		if !slices.ContainsFunc(members, func(member memberDocument) bool {
			return lookupTransferPath(member.document, pathOf(item)) != nil
		}) {
			kept = append(kept, item)
		}
	}
	return kept
}

// snippetLayers is what the host's snippet directories hold for the agent,
// read as provisioning reads them.
type snippetLayers struct {
	// snippets is whether any scope holds a snippet.
	snippets bool
	// project is the project scope's merged snippets, nil without one.
	project *configdecode.TransferDocument
	// others are every scope's merged snippets but the per-slug managed file,
	// nil without one.
	others *configdecode.TransferDocument
	// perSlugFile is the per-slug managed file the write-back updates.
	perSlugFile string
	// managedName and pattern are the managed file's name and the agent's
	// snippet pattern, and dirs every scope's snippet directory in merge order:
	// provisioning merges the snippets of dirs, perSlugFile among them.
	managedName, pattern string
	dirs                 []string
}

// snippetLayers reads the agent's snippet directories, merged under
// managedName; nil after reporting when they cannot be resolved, a project
// snippet cannot be read, or a write to the per-slug managed file would not
// take effect: the agent's config still lives in a legacy directory, which the
// new file would displace, or a per-slug snippet merges after it.
func (f ManagedConfigFacts) snippetLayers(managedName string) *snippetLayers {
	profile, known := agent.Lookup(f.Agent)
	var merger agent.ConfigMerger
	var source reprovision.ConfigSource
	var err error
	if known {
		merger = agent.Resolve(profile).ConfigMerger
		source, err = reprovision.ResolveConfigSource(profile, configpaths.ConfigScopes(f.Paths, f.Slug))
	}
	if merger == nil || err != nil {
		f.warnf("Did not update the managed config: a config snippet of the agent cannot be read.")
		return nil
	}
	perSlugDir := configpaths.ConfigScope{Kind: configpaths.ScopePerSlugUser, Dir: f.Paths.UserSlugConfigDir(f.Slug)}.
		AgentConfigDir(profile.ConfigDirName())
	if source.Fallback != "" {
		f.warnf("Did not update the managed config: the agent's config is in the legacy `%s` directory, which "+
			"a new per-slug file would replace. Move it to the agent's own directory, then start a new learning session.",
			source.Fallback)
		return nil
	}
	if later, ok := snippetAfter(perSlugDir, managedName, merger.SnippetPattern()); ok {
		f.warnf("Did not update the managed config: the per-slug `%s` merges after `%s` and could override "+
			"a saved setting. Merge the two, then start a new learning session.", later, managedName)
		return nil
	}
	var projectDirs []string
	if source.ProjectDir != "" {
		projectDirs = []string{source.ProjectDir}
	}
	// Each merge reads the snippets as provisioning does; one it skips would be
	// overwritten unread, or would leave a project-owned setting or a retained
	// spelling unrecognised.
	pattern := merger.SnippetPattern()
	perSlugFile := filepath.Join(perSlugDir, managedName)
	project, ok := f.mergedSnippets(managedName, pattern, projectDirs, "")
	if !ok {
		return nil
	}
	others, ok := f.mergedSnippets(managedName, pattern, append(slices.Clone(source.UserDirs), projectDirs...),
		perSlugFile)
	if !ok {
		return nil
	}
	return &snippetLayers{
		snippets: others != nil || fileExists(perSlugFile), project: project, others: others, perSlugFile: perSlugFile,
		managedName: managedName, pattern: pattern, dirs: append(slices.Clone(source.UserDirs), projectDirs...),
	}
}

// mergedSnippets merges the agent's snippets in dirs but excluded under
// managedName; nil without one, and false after reporting when a snippet
// cannot be read or the merge exceeds the cap.
func (f ManagedConfigFacts) mergedSnippets(
	managedName, pattern string, dirs []string, excluded string,
) (*configdecode.TransferDocument, bool) {
	merged, err := configmerge.BuildMergedWithout(managedName, pattern, dirs, excluded)
	// gomutants:disable-next-line EXPRESSION_REMOVE reason="the merge fails only re-encoding snippets it decoded, which a JSON snippet never makes it do"
	if err != nil || len(merged.Skipped) > 0 {
		f.warnf("Did not update the managed config: a config snippet of the agent cannot be read.")
		return nil, false
	}
	if !merged.HasSnippets {
		return nil, true
	}
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, merged.Content, readback.MaxHashedBytes)
	if err != nil {
		f.warnf("Did not update the managed config: a config snippet of the agent cannot be read.")
		return nil, false
	}
	return document, true
}

// snippetAfter returns a per-slug snippet that merges after managedName, the
// name the write-back updates.
func snippetAfter(perSlugDir, managedName, pattern string) (string, bool) {
	// A directory that cannot be read holds no snippet provisioning merges.
	entries, _ := os.ReadDir(perSlugDir)
	for _, entry := range entries {
		if !entry.IsDir() && entry.Name() > managedName && configmerge.SnippetNameMatches(pattern, entry.Name()) {
			return entry.Name(), true
		}
	}
	return "", false
}

// mergeProvisioned merges the snippets as provisioning does, with the patched
// per-slug config in place. A seam: the snippets were read once already, so a
// test substitutes a merge that fails now.
var mergeProvisioned = configmerge.BuildMergedOverriding

// survivingChanges returns the changes whose value the next provisioning keeps:
// the snippets of every scope merge in order with the patched per-slug config
// in place, and a later snippet may set a value above, or replace the object
// holding, a saved setting. A change that does not survive is reported, by
// path and never by value. False after reporting when the merge cannot be read.
func (f ManagedConfigFacts) survivingChanges(
	layers *snippetLayers, content string, effect *configdecode.TransferDocument, changes [][]string,
) ([][]string, bool) {
	merged, err := mergeProvisioned(layers.managedName, layers.pattern, layers.dirs, "",
		map[string][]byte{layers.perSlugFile: []byte(content)})
	if err != nil || len(merged.Skipped) > 0 {
		f.warnf("Did not update the managed config: a config snippet of the agent cannot be read.")
		return nil, false
	}
	provisioned, ok := jsonObjectWithinCap(merged.Content)
	if !ok {
		f.warnf("Did not update the managed config: a config snippet of the agent cannot be read.")
		return nil, false
	}
	var surviving, overridden [][]string
	for _, change := range changes {
		if sameTransferValue(lookupTransferPath(provisioned, change), lookupTransferPath(effect, change)) {
			surviving = append(surviving, change)
		} else {
			overridden = append(overridden, change)
		}
	}
	if len(overridden) > 0 {
		f.warnf("Did not save %d changed setting(s) another config snippet of the agent overrides: %s.",
			len(overridden), joinedPaths(overridden))
	}
	return surviving, true
}

// ManagedConfigLayersDigest is the ManagedConfigWrite.Layers of the agent's
// snippets as they are now: the digest of every snippet but the per-slug
// managed file, merged as provisioning merges them. False when they cannot be
// read or no longer let a write to the managed file take effect.
func ManagedConfigLayersDigest(f ManagedConfigFacts, managedName string) (string, bool) {
	f.Logger = nil
	layers := f.snippetLayers(managedName)
	if layers == nil {
		return "", false
	}
	return layersDigest(layers)
}

// layersDigest digests the snippets other than the per-slug managed file.
func layersDigest(layers *snippetLayers) (string, bool) {
	if layers.others == nil {
		return "none", true
	}
	encoded, err := configdecode.Encode(layers.others)
	if err != nil {
		return "", false
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), true
}

// joinedPaths names each path with its keys joined by dots.
func joinedPaths(paths [][]string) string {
	names := make([]string, len(paths))
	for index, keyPath := range paths {
		names[index] = "`" + strings.Join(keyPath, ".") + "`"
	}
	return strings.Join(names, ", ")
}

// sameTransferValue reports whether both values are set and encode alike.
func sameTransferValue(a, b *configdecode.TransferValue) bool {
	if a == nil || b == nil {
		return false
	}
	encode := func(value *configdecode.TransferValue) string {
		encoded, _ := configdecode.Encode(&configdecode.TransferDocument{Format: configdecode.FormatJSON, Root: value})
		return string(encoded)
	}
	return encode(a) == encode(b)
}

// encodedConfig encodes the managed config to write; false after reporting
// when it cannot be encoded.
func encodedConfig(f ManagedConfigFacts, config *configdecode.TransferDocument) (string, bool) {
	content, err := configdecode.Encode(config)
	if err != nil {
		f.warnf("Did not update the managed config: it could not be encoded.")
		return "", false
	}
	if len(content) > readback.MaxHashedBytes {
		f.warnf("Did not update the managed config: it would be over the %d-byte cap the next learning session "+
			"reads.", readback.MaxHashedBytes)
		return "", false
	}
	return string(content), true
}

// patchedPerSlugConfig sets each changed path in the per-slug managed config
// to the effect's value and returns the result; false after reporting when
// the existing file cannot be read or parsed, or a spelling the session
// replaced stays in another snippet, and false without a report when nothing
// is left to patch, and an error when the file cannot be read. The second
// result is the file's ManagedConfigWrite.Replaces. An emptied object is not
// patched over one the file holds: with a snippet, a removal is not written
// back.
func (f ManagedConfigFacts) patchedPerSlugConfig(
	layers *snippetLayers, effect *configdecode.TransferDocument, changes [][]string,
	spellingPairs [][2]string,
) (string, string, bool, error) {
	existing, replaces, ok, err := f.perSlugConfig(layers.perSlugFile)
	if !ok {
		return "", "", false, err
	}
	var written [][]string
	for _, change := range changes {
		value := lookupTransferPath(effect, change)
		// A changed object is a leaf only while it is empty.
		if current := lookupTransferPath(existing, change); value.Kind == configdecode.TransferObject &&
			current != nil && len(current.Members) > 0 {
			continue
		}
		setTransferPath(existing.Root, change, value)
		written = append(written, change)
	}
	if len(written) == 0 {
		return "", "", false, nil
	}
	for _, pair := range spellingPairs {
		replaced, kept := strings.Split(pair[0], "."), strings.Split(pair[1], ".")
		if lookupTransferPath(effect, replaced) != nil {
			replaced, kept = kept, replaced
		}
		// Only a spelling the patch writes replaces the other one.
		if !slices.ContainsFunc(written, func(change []string) bool { return slices.Equal(change, kept) }) {
			continue
		}
		if layers.others != nil && lookupTransferPath(layers.others, replaced) != nil {
			f.warnf("Did not update the managed config: the session replaced `%s` with `%s`, which another config "+
				"snippet of the agent still sets. Update it, then start a new learning session.",
				strings.Join(replaced, "."), strings.Join(kept, "."))
			return "", "", false, nil
		}
		if lookupTransferPath(existing, replaced) != nil {
			removeTransferPath(existing, replaced)
		}
	}
	content, ok := encodedConfig(f, existing)
	return content, replaces, ok, nil
}

// removeTransferPath removes the member at keyPath, which document holds.
func removeTransferPath(document *configdecode.TransferDocument, keyPath []string) {
	parent := lookupTransferPath(document, keyPath[:len(keyPath)-1])
	parent.Members = slices.DeleteFunc(parent.Members, func(member configdecode.TransferMember) bool {
		return member.Key == keyPath[len(keyPath)-1]
	})
}

// perSlugConfig parses the per-slug managed config file, or an empty one when
// it does not exist; false after reporting when it is not a JSON object
// within the cap, and an error when it cannot be read.
func (f ManagedConfigFacts) perSlugConfig(file string) (*configdecode.TransferDocument, string, bool, error) {
	if !fileExists(file) {
		return &configdecode.TransferDocument{Format: configdecode.FormatJSON, Root: newTransferObject()},
			ManagedConfigAbsent, true, nil
	}
	content, _, err := ReadManagedFile(file)
	if err != nil {
		return nil, "", false, fmt.Errorf("read the managed agent config %s: %w", file, err)
	}
	// An entry read without content parses as no object.
	document, isObject := jsonObjectWithinCap(content)
	if !isObject {
		f.warnf("Did not update the managed `%s`: it is not a JSON object within the %d-byte cap the "+
			"write-back can update.", file, readback.MaxHashedBytes)
		return nil, "", false, nil
	}
	return document, ManagedConfigDigest(content), true, nil
}

// jsonObjectWithinCap parses content as a JSON object within the cap the
// write-back reads, and reports whether it is one.
func jsonObjectWithinCap(content []byte) (*configdecode.TransferDocument, bool) {
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, content, readback.MaxHashedBytes)
	return document, err == nil && document.Root.Kind == configdecode.TransferObject
}

// describeConsents names each provider or key a write-back adds, with the host
// it reaches.
func describeConsents(consents []transfer.Consent) string {
	described := make([]string, 0, len(consents))
	for _, consent := range consents {
		what := "the provider " + consent.Provider
		if consent.Kind == transfer.ConsentAPIKey {
			what = "an API key for " + consent.Provider
			if consent.EnvVar != "" {
				what += " (secret " + consent.EnvVar + ")"
			}
		}
		if consent.Host != "" {
			what += fmt.Sprintf(" reaching %s", consent.Host)
		}
		described = append(described, what)
	}
	return strings.Join(described, ", ")
}

// fileExists reports whether path names an existing file system entry.
func fileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func newTransferObject() *configdecode.TransferValue {
	return &configdecode.TransferValue{
		// gomutants:disable-next-line INVERT_NEGATIVES,INTEGER_DECREMENT,INTEGER_INCREMENT reason="a built object is encoded, never located, so its offset is never read"
		Kind: configdecode.TransferObject, Scalar: "", Tag: "", Members: nil, Elements: nil, Offset: -1,
	}
}

// lookupTransferPath follows member names from the document root; nil when a
// step is missing or not an object.
func lookupTransferPath(document *configdecode.TransferDocument, keyPath []string) *configdecode.TransferValue {
	node := document.Root
	for _, name := range keyPath {
		// A value that is no object has no members to find.
		index := slices.IndexFunc(node.Members, func(member configdecode.TransferMember) bool {
			return member.Key == name
		})
		if index < 0 {
			return nil
		}
		node = node.Members[index].Value
	}
	return node
}

// setTransferPath sets keyPath under root to value, replacing a member in
// place and creating, or replacing a non-object with, each missing object.
func setTransferPath(root *configdecode.TransferValue, keyPath []string, value *configdecode.TransferValue) {
	node := root
	for depth, name := range keyPath {
		index := slices.IndexFunc(node.Members, func(member configdecode.TransferMember) bool {
			return member.Key == name
		})
		last := depth == len(keyPath)-1
		if index < 0 {
			child := value
			if !last {
				child = newTransferObject()
			}
			// gomutants:disable-next-line INVERT_NEGATIVES,INTEGER_DECREMENT,INTEGER_INCREMENT reason="a built member is encoded, never located, so its key offset is never read"
			node.Members = append(node.Members, configdecode.TransferMember{Key: name, KeyOffset: -1, Value: child})
			index = len(node.Members) - 1
		}
		switch {
		case last:
			node.Members[index].Value = value
		case node.Members[index].Value.Kind != configdecode.TransferObject:
			node.Members[index].Value = newTransferObject()
		}
		node = node.Members[index].Value
	}
}
