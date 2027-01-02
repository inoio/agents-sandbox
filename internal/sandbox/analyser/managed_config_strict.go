package analyser

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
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
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// strictManagedConfigFindings is the strict write-back: the session's config
// unit passes the strict boundary, its effect is compared with the baseline
// the session started from, and its selected changed parts are written into
// the per-slug managed config, leaving every other setting there as it was.
// Without any config snippet that file is created only if it displaces no
// config the sandbox gets now. The finding stores the secrets of the literal
// credentials it writes, before the config. An
// unreviewed setting is never written, and named when the session changed it. A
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
	managedName := path.Base(policy.ManagedFile())
	layers := f.snippetLayers(managedName)
	if layers == nil {
		return nil, nil
	}
	existing, existingReplaces, ok, err := f.perSlugConfig(layers.perSlugFile)
	if !ok {
		return nil, err
	}
	encodedExisting, _ := configdecode.Encode(existing)
	current := f.provisionedWith(layers, string(encodedExisting))
	if current == nil {
		return nil, nil
	}
	declared := envsecret.DeclaredForTransfer(f.Paths, f.Slug)
	result := transfer.WriteBack(transfer.WriteBackRequest{
		Policy:   policy,
		Baseline: f.Baseline,
		Files:    files, SelectedParts: f.SelectedParts,
		UserPatterns: learnpatterns.Load(
			f.Paths,
			f.Slug,
			f.Agent,
		).Patterns,
		Held:                f.BaselineHeld,
		DeclaredEnvVars:     declared.Hosts,
		HeaderScopes:        declared.HeaderBound,
		LiteralPlaceholders: declared.LiteralPlaceholders,
		Current:             current,
	})
	if len(result.Refusals) > 0 {
		f.warnUnitRefusals(result.Refusals)
		f.warnDroppedChanges(policy, result.Refusals)
		return nil, nil
	}
	f.warnLeftOut(result)
	others := otherMembers(policy, files)
	missing := missingMembers(f.BaselineMembers, files)
	result = f.withoutDroppedUnreviewedSettings(
		policy, layers, existing, managedName, others, missing, result, policy.SpellingPairs(),
	)
	changes, unselectable := selectableWriteBackChanges(result.Settings, result.Changes)
	f.warnUnselectableSettings(unselectable)
	changes = withoutLayerOwned(f, layers.project, changes)
	changes = withoutOtherMembers(f, managedName, others, changes)
	changes = withoutMissingMemberSettings(f, missing, changes)
	hasUnknown := hasSelectableUnreviewedLines(result)
	if len(changes) == 0 && !hasUnknown {
		return nil, nil
	}
	if !layers.snippets && f.refusesFirstSnippet(policy, layers.perSlugFile) {
		return nil, nil
	}
	if f.refusesRestoredProvider(policy, result, missing, changes) {
		return f.selectionOnlyFinding(policy, layers, string(encodedExisting), existingReplaces, result), nil
	}
	write, err := f.snippetWrite(policy, layers, result, changes, policy.SpellingPairs())
	if err != nil {
		return nil, err
	}
	write, provisioning, err := f.provisionIntegrations(policy, layers, result, write, policy.SpellingPairs())
	if err != nil {
		return nil, err
	}
	if write == nil {
		return f.selectionOnlyFinding(policy, layers, string(encodedExisting), existingReplaces, result), nil
	}
	return f.strictConfigFinding(policy, layers, write, result, provisioning), nil
}

func hasSelectableUnreviewedLines(result transfer.WriteBackResult) bool {
	return slices.ContainsFunc(result.Settings, func(setting transfer.ImportSetting) bool {
		return setting.Unreviewed && setting.Selectable
	})
}

// selectionOnlyFinding offers selectable unreviewed settings when the session
// changed nothing else the write-back proposes, or reports nothing when there
// are none.
func (f ManagedConfigFacts) selectionOnlyFinding(
	policy transfer.WriteBackPolicy, layers *snippetLayers, existingContent, replaces string,
	result transfer.WriteBackResult,
) []Finding {
	if !hasSelectableUnreviewedLines(result) {
		return nil
	}
	//exhaustruct:ignore // a proposal that writes nothing until a line is chosen
	write := &strictWrite{
		content:     existingContent,
		replaces:    replaces,
		changes:     nil,
		written:     nil,
		credentials: nil,
		references:  nil,
	}
	return f.strictConfigFinding(policy, layers, write, result, "")
}

func (f ManagedConfigFacts) strictConfigFinding(
	policy transfer.WriteBackPolicy, layers *snippetLayers, write *strictWrite, result transfer.WriteBackResult,
	provisioning string,
) []Finding {
	secrets, ok := f.secretWrites(policy, write.credentials)
	if !ok {
		return nil
	}
	requires := referencedNames(policy, write.changes, write.written)
	for _, credential := range write.credentials {
		requires = append(requires, credential.EnvVar)
	}
	for _, reference := range write.references {
		requires = append(requires, reference.EnvVar)
	}
	finding := newManagedConfigFinding(policy.ManagedFile(), write.content, sortedUnique(requires))
	finding.Writes[0].ManagedConfig().Replaces = write.replaces
	finding.Writes[0].ManagedConfig().CreatesFirstSnippet = !layers.snippets
	finding.Writes[0].ManagedConfig().ProvisionHostConfig = f.ProvisionHostConfig
	finding.Writes[0].ManagedConfig().Layers = layersDigest(layers)
	finding.Writes[0].ManagedConfig().References = write.references
	// Every strict write-back of the agent shares the summary, so the decline
	// memory is keyed by the content it writes, which holds only placeholders,
	// and the hashes of the values it offers.
	finding.Writes[0].ManagedConfig().IntegrationProvisioning = provisioning
	consents := result.ConsentsFor(write.changes)
	if len(consents) > 0 {
		finding.Evidence.Summary += "; it includes " + describeConsents(consents)
		finding.AlwaysAsk = true
	}
	selectionSettings := result.SelectionSettingsFor(write.changes)
	finding.Evidence.Digest = managedConfigProposalDigest(
		write.content, secrets, offeredValueHashes(result, selectionSettings)...,
	)
	if slices.ContainsFunc(selectionSettings, func(setting transfer.ImportSetting) bool {
		return setting.Unreviewed
	}) {
		finding.AlwaysAsk = true
	}
	for index := range selectionSettings {
		if selectionSettings[index].Unreviewed {
			continue
		}
		consents := result.ConsentsFor(selectionSettings[index].Paths)
		selectionSettings[index].Asked = len(consents) > 0
		selectionSettings[index].ConsentDescription = describeConsents(consents)
	}
	slices.SortStableFunc(selectionSettings, compareSettingPaths)
	finding.Writes[0].ManagedConfig().SelectionSettings = selectionSettings
	finding.Evidence.Summary = changedSettingsSummary(finding.Evidence.Summary, selectionSettings)
	finding.Writes = append(secrets, finding.Writes...)
	return []Finding{finding.withEvidenceHash()}
}

func selectableWriteBackChanges(
	settings []transfer.ImportSetting, changes [][]string,
) ([][]string, []transfer.ImportSetting) {
	containsChange := func(setting transfer.ImportSetting, change []string) bool {
		return slices.ContainsFunc(setting.Paths, func(partPath []string) bool {
			return transfer.PathWithin(change, partPath)
		})
	}
	kept := slices.DeleteFunc(slices.Clone(changes), func(change []string) bool {
		return !slices.ContainsFunc(settings, func(setting transfer.ImportSetting) bool {
			return setting.Selectable && containsChange(setting, change)
		})
	})
	var unselectable []transfer.ImportSetting
	for _, setting := range settings {
		if setting.Selectable ||
			!slices.ContainsFunc(changes, func(change []string) bool { return containsChange(setting, change) }) {
			continue
		}
		unselectable = append(unselectable, setting)
	}
	return kept, unselectable
}

// warnUnselectableSettings names each changed setting whose complete value
// cannot be shown safely or is too large to show, never its value.
func (f ManagedConfigFacts) warnUnselectableSettings(settings []transfer.ImportSetting) {
	if len(settings) == 0 {
		return
	}
	var tooLarge, unsafe []string
	for _, setting := range settings {
		name := termio.EscapeControl(setting.Name)
		if name == "" {
			name = "setting"
		}
		quoted := "`" + name + "`"
		if setting.TooLarge {
			tooLarge = append(tooLarge, quoted)
		} else {
			unsafe = append(unsafe, quoted)
		}
	}
	if len(unsafe) > 0 {
		f.warnf("Did not save %d changed setting(s) whose complete value cannot be shown safely: %s.",
			len(unsafe), strings.Join(unsafe, ", "))
	}
	if len(tooLarge) > 0 {
		pronoun := "it"
		if len(tooLarge) > 1 {
			pronoun = "them"
		}
		f.warnf("Did not save %d changed setting(s) whose value is too large to show safely: %s. "+
			"Add %s to the per-slug config by hand.", len(tooLarge), strings.Join(tooLarge, ", "), pronoun)
	}
}

type managedConfigSecretBinding struct {
	Name         string   `json:"name"`
	Hosts        []string `json:"hosts"`
	HeaderFields []string `json:"headerFields"`
}

type managedConfigOfferedValue struct {
	Path      []string `json:"path"`
	ValueHash string   `json:"valueHash"`
}

func offeredValueHashes(
	result transfer.WriteBackResult, settings []transfer.ImportSetting,
) []managedConfigOfferedValue {
	var offered []managedConfigOfferedValue
	for _, setting := range settings {
		for _, keyPath := range setting.Paths {
			offered = append(offered, managedConfigOfferedValue{
				Path: slices.Clone(keyPath), ValueHash: offeredValueDigest(result.SettingValue(keyPath)),
			})
		}
	}
	return offered
}

func offeredValueDigest(value *configdecode.TransferValue) string {
	if value == nil {
		return "absent"
	}
	encoded, _ := configdecode.Encode(&configdecode.TransferDocument{Format: configdecode.FormatJSON, Root: value})
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func managedConfigProposalDigest(
	content string, writes []Write, offered ...managedConfigOfferedValue,
) string {
	bindings := make([]managedConfigSecretBinding, 0, len(writes))
	for _, write := range writes {
		secret := write.Secret()
		if secret == nil || secret.Remove {
			continue
		}
		hosts := slices.Clone(secret.Hosts)
		slices.Sort(hosts)
		headerFields := slices.Clone(secret.HeaderFields)
		slices.Sort(headerFields)
		bindings = append(bindings, managedConfigSecretBinding{
			Name: secret.EnvVar, Hosts: hosts, HeaderFields: headerFields,
		})
	}
	slices.SortFunc(bindings, func(first, second managedConfigSecretBinding) int {
		if order := strings.Compare(first.Name, second.Name); order != 0 {
			return order
		}
		if order := slices.Compare(first.Hosts, second.Hosts); order != 0 {
			return order
		}
		return slices.Compare(first.HeaderFields, second.HeaderFields)
	})
	offeredValues := slices.Clone(offered)
	slices.SortFunc(offeredValues, func(first, second managedConfigOfferedValue) int {
		return slices.CompareFunc(first.Path, second.Path, strings.Compare)
	})
	proposal, _ := json.Marshal(struct {
		Content string                       `json:"content"`
		Secrets []managedConfigSecretBinding `json:"secrets"`
		Offered []managedConfigOfferedValue  `json:"offered,omitempty"`
	}{Content: content, Secrets: bindings, Offered: offeredValues})
	digest := sha256.Sum256(proposal)
	return hex.EncodeToString(digest[:])
}

func changedSettingsSummary(summary string, settings []transfer.ImportSetting) string {
	if len(settings) == 0 {
		return summary
	}
	ordered := slices.Clone(settings)
	slices.SortStableFunc(ordered, compareSettingPaths)
	lines := []string{summary, "Changed settings:"}
	for _, setting := range ordered {
		var values []string
		var hosts []string
		for _, secret := range setting.Secrets {
			if secret.Host != "" && !slices.Contains(hosts, secret.Host) {
				hosts = append(hosts, secret.Host)
			}
		}
		if len(setting.Secrets) > 0 {
			stored := "stored as a secret"
			if len(hosts) > 0 {
				stored += " for " + strings.Join(hosts, ", ")
			}
			values = append(values, stored)
		}
		if setting.Shown != "" {
			values = append(values, setting.Shown)
		}
		line := "  " + setting.Name
		if len(values) > 0 {
			line += ": " + strings.Join(values, ", ")
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

func compareSettingPaths(first, second transfer.ImportSetting) int {
	order := slices.CompareFunc(first.Paths, second.Paths, slices.Compare)
	if order != 0 {
		return order
	}
	return strings.Compare(first.Name, second.Name)
}

func addsIntegration(result transfer.WriteBackResult, changes [][]string) bool {
	return slices.ContainsFunc(result.ConsentsFor(changes), isIntegrationConsent)
}

// withoutIntegrations drops the changes that add a reviewed integration.
func withoutIntegrations(result transfer.WriteBackResult, changes [][]string) [][]string {
	var rest [][]string
	for _, change := range changes {
		if !addsIntegration(result, [][]string{change}) {
			rest = append(rest, change)
		}
	}
	return rest
}

func isIntegrationConsent(consent transfer.Consent) bool {
	return consent.Kind == transfer.ConsentMCP || consent.Kind == transfer.ConsentMCPCommand ||
		consent.Kind == transfer.ConsentPlugin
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

func newStrictWrite(result transfer.WriteBackResult, changes [][]string) *strictWrite {
	return &strictWrite{
		content: "", replaces: ManagedConfigAbsent, changes: changes, written: effectAt(result.Effect, changes),
		credentials: result.WrittenCredentials(changes),
		references:  result.WrittenReferences(changes),
	}
}

// snippetWrite keeps the changes whose value survives the merge with the other
// snippets and patches them into the per-slug config. Nil after reporting, or
// without a report when nothing is left to patch; the error is a per-slug config
// it cannot read.
//
//nolint:nilnil // a refused or empty patch has no finding and is not a read error
func (f ManagedConfigFacts) snippetWrite(
	policy transfer.WriteBackPolicy, layers *snippetLayers, result transfer.WriteBackResult, changes [][]string,
	spellingPairs [][2]string,
) (*strictWrite, error) {
	existing, replaces, ok, err := f.perSlugConfig(layers.perSlugFile)
	if !ok {
		return nil, err
	}
	if conflicts := result.CurrentIntegrationConflicts(changes, existing, layers.others); len(conflicts) > 0 {
		f.warnf("Did not update the managed config: current agent config already sets %s. "+
			"Start a new learning session to review the current configuration.", joinedPaths(conflicts))
		return nil, nil
	}
	changes = f.withoutSettingsChangedSinceBaseline(policy, layers, existing, changes, spellingPairs)
	changes = f.withoutReplacedSettings(layers, existing, func(change []string) *configdecode.TransferValue {
		return transfer.LookupTransferPath(result.Effect, change)
	}, changes)
	preview := &configdecode.TransferDocument{Format: existing.Format, Root: transfer.CloneTransferValue(existing.Root)}
	patched, ok := f.patchPerSlugConfig(layers, preview, result.Effect, changes, spellingPairs)
	if !ok {
		return nil, nil
	}
	// Every filter has run: only here is it known which parts lost a member.
	surviving := f.withoutPartialParts(result, f.survivingChanges(layers, patched, result.Effect, changes))
	write := newStrictWrite(result, surviving)
	write.replaces = replaces
	write.content, ok = f.patchPerSlugConfig(layers, existing, result.Effect, surviving, spellingPairs)
	if !ok || !f.savedConfigHolds(layers, write.content, result, surviving) {
		return nil, nil
	}
	return write, nil
}

// withoutPartialParts drops, after reporting it, the changes of a part that is
// saved as a whole and lost another of its changes: writing the rest would save
// a combination the session never held.
func (f ManagedConfigFacts) withoutPartialParts(result transfer.WriteBackResult, changes [][]string) [][]string {
	split := result.WholeParts(changes)
	if len(split.Held) > 0 {
		f.warnf("Did not save %s: saved only together with %s, which is not saved.",
			joinedPaths(split.Held), joinedPaths(split.Missing))
	}
	return split.Kept
}

// provisionIntegrations returns write with the digest of the launch its
// integration additions were verified for. When that launch cannot be verified,
// it returns the write without them, or nil when nothing else is left.
func (f ManagedConfigFacts) provisionIntegrations(
	policy transfer.WriteBackPolicy, layers *snippetLayers, result transfer.WriteBackResult, write *strictWrite,
	spellingPairs [][2]string,
) (*strictWrite, string, error) {
	if write == nil || !addsIntegration(result, write.changes) {
		return write, "", nil
	}
	if digest := f.reviewedProvisioningDigest(layers, write, result.Effect); digest != "" {
		return write, digest, nil
	}
	rest := withoutIntegrations(result, write.changes)
	// gomutants:disable-next-line INTEGER_DECREMENT,BRANCH_IF reason="patching no change yields no write, so the guard only spares the read"
	if len(rest) == 0 {
		return nil, "", nil
	}
	remaining, err := f.snippetWrite(policy, layers, result, rest, spellingPairs)
	return remaining, "", err
}

// effectAt returns the effect's value at each changed path.
func effectAt(effect *configdecode.TransferDocument, changes [][]string) []*configdecode.TransferValue {
	values := make([]*configdecode.TransferValue, 0, len(changes))
	for _, change := range changes {
		values = append(values, transfer.LookupTransferPath(effect, change))
	}
	return values
}

// referencedNames returns the env-var names the written values reference, so
// the apply step checks again that a secret declares each. A sandbox
// environment entry is not such a dependency.
func referencedNames(
	policy transfer.WriteBackPolicy, changes [][]string, written []*configdecode.TransferValue,
) []string {
	var names []string
	for index, value := range written {
		names = append(names, transfer.ReferenceNamesExcept(policy, changes[index], value)...)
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

// warnDroppedChanges names the session's changed unit members that the refused
// write-back saves nothing of: a per-file refusal message alone would leave a
// changed member's save unmentioned, since the unit saves as a whole or not at
// all.
func (f ManagedConfigFacts) warnDroppedChanges(
	policy transfer.WriteBackPolicy, refusals []transfer.UnitRefusal,
) {
	refused := make(map[string]bool, len(refusals))
	for _, refusal := range refusals {
		refused[refusal.File] = true
	}
	var dropped []string
	for _, member := range policy.UnitFiles() {
		if f.changed(member) && !refused[member] {
			dropped = append(dropped, member)
		}
	}
	if len(dropped) == 0 {
		return
	}
	f.warnf("Did not save the session's changes to %s: the write-back refused %s, which saves none of the "+
		"config unit. Set them in your agents-sandbox config, or resolve the refusal and a new session can save them.",
		quotedFileNames(dropped), quotedFileNames(slices.Sorted(maps.Keys(refused))),
	)
}

// quotedFileNames is the paths back-quoted and comma-joined, for a warning that
// names unit members.
func quotedFileNames(paths []string) string {
	names := make([]string, len(paths))
	for index, path := range paths {
		names[index] = "`" + termio.EscapeControl(path) + "`"
	}
	return strings.Join(names, ", ")
}

// warnUnitRefusals reports each refused member once, with its path diagnostics.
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

// secretWrites returns one secret write per env-var name of the credentials,
// each holding the value read at its setting. False after reporting when a name
// cannot be stored: its sources disagree on value, host, or header scope, or it
// has no host.
func (f ManagedConfigFacts) secretWrites(
	policy transfer.WriteBackPolicy, credentials []readback.Credential,
) ([]Write, bool) {
	claims := f.ReadBack
	claims.Static = append(outsideUnit(policy, f.ReadBack.Static), credentials...)
	scanned, claimed := conflictedEnvVars(f.ReadBack), conflictedEnvVars(claims)
	//exhaustruct:ignore // the credentials alone, without an observation or attribution
	walked := SessionFacts{ReadBack: readback.ReadBack{Static: credentials}}
	values := map[string]string{}
	for _, credential := range credentials {
		values[credential.EnvVar] = credential.Value
	}
	var writes []Write
	for _, name := range slices.Sorted(maps.Keys(values)) {
		if scanned[name] || claimed[name] {
			f.warnf("Did not update the managed config: the credential for %s differs in value, host, or header "+
				"scope between its sources. It stays as it was.", name)
			return nil, false
		}
	}
	for _, finding := range walked.secretFindings(nil) {
		write := finding.Writes[0]
		secret := write.Secret()
		secret.Value = values[secret.EnvVar]
		write.Text = secret.EnvVar + " becomes an env secret for " + strings.Join(secret.Hosts, ", ") +
			", in the per-slug user config (every clone of the remote)."
		writes = append(writes, write)
	}
	if len(writes) != len(values) {
		f.warnf("Did not update the managed config: it holds a credential without a host to limit it to. " +
			"It stays as it was.")
		return nil, false
	}
	return writes, true
}

// withoutLayerOwned drops, after reporting it, each change at a path the
// project's agent config sets, or below a non-object value it sets: the
// project layer merges last, so the per-slug value would never take effect.
func withoutLayerOwned(
	f ManagedConfigFacts,
	project *configdecode.TransferDocument,
	changes [][]string,
) [][]string {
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
		if node := transfer.LookupTransferPath(
			layer,
			keyPath[:depth],
		); node != nil &&
			node.Kind != configdecode.TransferObject {
			return true
		}
	}
	return ownsSetting(layer, keyPath)
}

// A change at the MCP root can only be the reviewed first addition. Empty
// MCP containers in another layer or unit member do not own any server.
func ownsSetting(document *configdecode.TransferDocument, keyPath []string) bool {
	existing := transfer.LookupTransferPath(document, keyPath)
	if existing == nil {
		return false
	}
	if slices.Equal(keyPath, []string{"mcp"}) {
		return !transfer.EmptyMCP(existing)
	}
	return true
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
) [][]string {
	if len(missing) == 0 {
		return changes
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
	return kept
}

// withoutOtherMembers drops, after reporting it per file, each change another
// member of the unit holds: saved to the managed file it would be set in two
// files on the next start, which the write-back then refuses as ambiguous. A
// member the launcher provisions through home: is rewritten at every start
// anyway.
func withoutOtherMembers(
	f ManagedConfigFacts,
	managedName string,
	members []memberDocument,
	changes [][]string,
) [][]string {
	var kept [][]string
	dropped := map[string]int{}
	for _, change := range changes {
		index := slices.IndexFunc(members, func(member memberDocument) bool {
			return ownsSetting(member.document, change)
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
	document, parsed := parseManagedConfig(managedName, merged.Content)
	if !parsed {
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

// withoutSettingsChangedSinceBaseline drops, after reporting it, each change at
// a setting the snippets, existing being the per-slug one, no longer hold as the
// baseline does: writing it would discard what was set, or removed, since the
// session started. None after reporting when the merge cannot be read.
func (f ManagedConfigFacts) withoutSettingsChangedSinceBaseline(
	policy transfer.WriteBackPolicy, layers *snippetLayers, existing *configdecode.TransferDocument, changes [][]string,
	spellingPairs [][2]string,
) [][]string {
	// A document the merge parsed always encodes.
	encoded, _ := configdecode.Encode(existing)
	current := f.provisionedWith(layers, string(encoded))
	if current == nil {
		return nil
	}
	var kept, outdated [][]string
	for _, change := range changes {
		// The MCP group is added only to an empty slot, which the integration
		// conflicts check, and another unit file may hold the empty one.
		if slices.Equal(change, []string{"mcp"}) ||
			f.holdsBaseline(current, change) && f.holdsBaselineSpelling(current, change, spellingPairs) &&
				f.holdsDependenciesAtBaseline(current, policy.Dependencies(change)) {
			kept = append(kept, change)
		} else {
			outdated = append(outdated, change)
		}
	}
	if len(outdated) > 0 {
		f.warnf("Did not save %d changed setting(s) your agents-sandbox config no longer holds as when the session "+
			"started: %s. Start a new learning session to change them.", len(outdated), joinedPaths(outdated))
	}
	return kept
}

func (f ManagedConfigFacts) holdsDependenciesAtBaseline(
	current *configdecode.TransferDocument, dependencies [][]string,
) bool {
	for _, dependency := range dependencies {
		if !f.holdsBaseline(current, dependency) {
			return false
		}
	}
	return true
}

// holdsBaseline reports whether current holds keyPath, absence included, as the
// baseline does, and no plain value above it that the baseline does not.
func (f ManagedConfigFacts) holdsBaseline(current *configdecode.TransferDocument, keyPath []string) bool {
	// gomutants:disable-next-line INTEGER_DECREMENT reason="depth 0 is the root, always an object, which the loop passes over"
	for depth := 1; depth <= len(keyPath); depth++ {
		node := transfer.LookupTransferPath(current, keyPath[:depth])
		// An object or a gap above the setting says nothing about its value.
		if depth < len(keyPath) && (node == nil || node.Kind == configdecode.TransferObject) {
			continue
		}
		if comparison, _ := f.Baseline.Compare(keyPath[:depth], node); comparison != transfer.NodeEqual {
			return false
		}
	}
	return true
}

// holdsBaselineSpelling is holdsBaseline for the other spelling of keyPath,
// which writing keyPath removes.
func (f ManagedConfigFacts) holdsBaselineSpelling(
	current *configdecode.TransferDocument, keyPath []string, spellingPairs [][2]string,
) bool {
	name := strings.Join(keyPath, ".")
	for _, pair := range spellingPairs {
		for index, spelling := range pair {
			if spelling == name && !f.holdsBaseline(current, strings.Split(pair[1-index], ".")) {
				return false
			}
		}
	}
	return true
}

// survivingChanges returns the changes whose value the next provisioning keeps:
// the snippets of every scope merge in order with the patched per-slug config
// in place, and a later snippet may set a value above, or replace the object
// holding, a saved setting. A change that does not survive is reported, by
// path and never by value. None after reporting when the merge cannot be read.
func (f ManagedConfigFacts) survivingChanges(
	layers *snippetLayers, content string, effect *configdecode.TransferDocument, changes [][]string,
) [][]string {
	provisioned := f.provisionedWith(layers, content)
	if provisioned == nil {
		return nil
	}
	return f.changesKeptByProvisioning(provisioned, effect, changes)
}

// provisionedWith merges the snippets as provisioning does with content as the
// per-slug config; nil after reporting when the merge cannot be read.
func (f ManagedConfigFacts) provisionedWith(layers *snippetLayers, content string) *configdecode.TransferDocument {
	merged, err := mergeProvisioned(layers.managedName, layers.pattern, layers.dirs, "",
		map[string][]byte{layers.perSlugFile: []byte(content)})
	provisioned, isObject := managedConfigObjectWithinCap(layers.managedName, merged.Content)
	if err != nil || len(merged.Skipped) > 0 || !isObject {
		f.warnf("Did not update the managed config: a config snippet of the agent cannot be read.")
		return nil
	}
	return provisioned
}

func (f ManagedConfigFacts) changesKeptByProvisioning(
	provisioned, effect *configdecode.TransferDocument, changes [][]string,
) [][]string {
	var surviving, overridden [][]string
	for _, change := range changes {
		if sameTransferValue(
			transfer.LookupTransferPath(provisioned, change), transfer.LookupTransferPath(effect, change),
		) {
			surviving = append(surviving, change)
		} else {
			overridden = append(overridden, change)
		}
	}
	if len(overridden) > 0 {
		f.warnf("Did not save %d changed setting(s) another config snippet of the agent overrides: %s.",
			len(overridden), joinedPaths(overridden))
	}
	return surviving
}

// CurrentIntegrationProvisioning checks the next launch plan with the reviewed
// write in place. An alternate provisioned config would need its own reviewed
// merge semantics, so an integration write is confined to the launcher merge.
func CurrentIntegrationProvisioning(f ManagedConfigFacts, write *ManagedConfigWrite) string {
	layers := f.snippetLayers(write.Name)
	if layers == nil {
		return ""
	}
	_, digest := f.integrationProvisioning(layers, write.Content)
	return digest
}

func (f ManagedConfigFacts) reviewedProvisioningDigest(
	layers *snippetLayers, write *strictWrite, effect *configdecode.TransferDocument,
) string {
	planned, digest := f.integrationProvisioning(layers, []byte(write.content))
	if planned == nil || len(f.changesKeptByProvisioning(planned, effect, write.changes)) != len(write.changes) {
		return ""
	}
	return digest
}

func (f ManagedConfigFacts) integrationProvisioning(
	layers *snippetLayers, content []byte,
) (*configdecode.TransferDocument, string) {
	profile, _ := agent.Lookup(f.Agent) // snippetLayers resolved this agent's merger
	resolved := agent.Resolve(profile)
	hostHome, homeErr := f.Paths.UserHomeDir()
	if homeErr != nil {
		f.warnf("Did not add the integration to the managed config: the host config directory could not be resolved.")
		return nil, ""
	}
	environmentScopes := configpaths.ConfigScopesWithGroups(f.Paths, f.Slug)
	environment, err := envsecret.LoadEnvAndSecrets(termio.DiscardLogger(), environmentScopes, nil)
	if err != nil || projectguard.Violation() != nil {
		f.warnf("Did not add the integration to the managed config: the next agent environment could not be verified.")
		return nil, ""
	}
	if name := opencode2ConfigOverride(environment); name != "" {
		f.warnf("Did not add the integration to the managed config: launcher config override `%s` is set. "+
			"Configure the integration in the OpenCode config you use, or remove the override and start a new learning session.", name)
		return nil, ""
	}
	scopes := configpaths.ConfigScopes(f.Paths, f.Slug)
	planned, err := reprovision.PreviewManagedSnippet(resolved, scopes, hostHome, layers.perSlugFile, content)
	if err != nil || projectguard.Violation() != nil || len(planned.Skipped) > 0 ||
		!slices.Contains(planned.Sources, layers.perSlugFile) {
		f.warnf("Did not add the integration to the managed config: the next agent config could not be verified.")
		return nil, ""
	}
	document, ok := managedConfigObjectWithinCap(layers.managedName, planned.Merged)
	if !ok {
		f.warnf("Did not add the integration to the managed config: the next agent config could not be verified.")
		return nil, ""
	}
	if planned.Sibling != "" {
		f.warnf(
			"Did not add the integration to the managed config: saving an MCP server or plugin requires a launcher snippet "+
				"without a separately provisioned `%s`. Configure the integration manually, or move the sibling's "+
				"settings into the launcher snippet and remove the separate source before starting a new learning session.",
			planned.Sibling,
		)
		return nil, ""
	}
	return document, ManagedConfigDigest(planned.Merged)
}

// opencode2ConfigOverride recognizes launcher declarations that can select a
// different global root, explicit file, or inline server config. These inputs
// are outside the launcher snippet merge and are refused as declarations.
func opencode2ConfigOverride(environment envsecret.EnvSecrets) string {
	for _, name := range []string{"HOME", "XDG_CONFIG_HOME", "OPENCODE_CONFIG", "OPENCODE_CONFIG_DIR", "OPENCODE_CONFIG_CONTENT"} {
		if _, present := environment.Vars[name]; present {
			return name
		}
		for _, secret := range environment.Secrets {
			if secret.EnvVar == name {
				return name
			}
		}
	}
	return ""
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
	return layersDigest(layers), true
}

// layersDigest digests the snippets other than the per-slug managed file.
func layersDigest(layers *snippetLayers) string {
	if layers.others == nil {
		return "none"
	}
	// A document the merge parsed always encodes.
	encoded, _ := configdecode.Encode(layers.others)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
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
	// gomutants:disable-next-line EXPRESSION_REMOVE,INVERT_LOGICAL,BRANCH_IF reason="a missing value encodes to the empty string, which no set value does, so the guard only spares the encoding"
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

// patchPerSlugConfig sets each changed path in the per-slug managed config
// to the effect's value and returns the result; false after reporting when
// a spelling the session replaced stays in another snippet, and false without
// a report when nothing is left to patch. An emptied object is not patched over
// one the file holds: with a snippet, a removal is not written back.
func (f ManagedConfigFacts) patchPerSlugConfig(
	layers *snippetLayers, existing, effect *configdecode.TransferDocument, changes [][]string,
	spellingPairs [][2]string,
) (string, bool) {
	var written [][]string
	for _, change := range changes {
		value := transfer.LookupTransferPath(effect, change)
		current := transfer.LookupTransferPath(existing, change)
		if value.Kind == configdecode.TransferObject && len(value.Members) == 0 &&
			current != nil && len(current.Members) > 0 {
			continue
		}
		transfer.SetTransferPath(existing.Root, change, value)
		written = append(written, change)
	}
	if len(written) == 0 {
		return "", false
	}
	for _, pair := range spellingPairs {
		replaced, kept := strings.Split(pair[0], "."), strings.Split(pair[1], ".")
		if transfer.LookupTransferPath(effect, replaced) != nil {
			replaced, kept = kept, replaced
		}
		// Only a spelling the patch writes replaces the other one.
		if !slices.ContainsFunc(written, func(change []string) bool { return slices.Equal(change, kept) }) {
			continue
		}
		if transfer.LookupTransferPath(layers.others, replaced) != nil {
			f.warnf("Did not update the managed config: the session replaced `%s` with `%s`, which another config "+
				"snippet of the agent still sets. Update it, then start a new learning session.",
				strings.Join(replaced, "."), strings.Join(kept, "."))
			return "", false
		}
		if transfer.LookupTransferPath(existing, replaced) != nil {
			removeTransferPath(existing, replaced)
		}
	}
	return encodedConfig(f, existing)
}

// removeTransferPath removes the member at keyPath, which document holds.
func removeTransferPath(document *configdecode.TransferDocument, keyPath []string) {
	parent := transfer.LookupTransferPath(document, keyPath[:len(keyPath)-1])
	parent.Members = slices.DeleteFunc(parent.Members, func(member configdecode.TransferMember) bool {
		return member.Key == keyPath[len(keyPath)-1]
	})
}

// perSlugConfig parses the per-slug managed config file, or an empty one when
// it does not exist; false after reporting when it is not an object in its
// named format within the cap, and an error when it cannot be read.
func (f ManagedConfigFacts) perSlugConfig(file string) (*configdecode.TransferDocument, string, bool, error) {
	format, supported := configdecode.FormatFor(file)
	if !supported {
		f.warnf("Did not update the managed `%s`: it has an unsupported config format.", file)
		return nil, "", false, nil
	}
	if !fileExists(file) {
		return &configdecode.TransferDocument{Format: format, Root: newTransferObject()},
			ManagedConfigAbsent, true, nil
	}
	content, _, err := ReadManagedFile(file)
	if err != nil {
		return nil, "", false, fmt.Errorf("read the managed agent config %s: %w", file, err)
	}
	// An entry read without content parses as no object.
	document, isObject := managedConfigObjectWithinCap(file, content)
	if !isObject {
		f.warnf("Did not update the managed `%s`: it is not a %s object within the %d-byte cap the "+
			"write-back can update.", file, managedConfigFormatName(format), readback.MaxHashedBytes)
		return nil, "", false, nil
	}
	return document, ManagedConfigDigest(content), true, nil
}

// parseManagedConfig parses content in the format its managed file name calls
// for, within the cap the write-back reads.
func parseManagedConfig(name string, content []byte) (*configdecode.TransferDocument, bool) {
	format, supported := configdecode.FormatFor(name)
	if !supported {
		return nil, false
	}
	document, err := configdecode.ParseTransfer(format, content, readback.MaxHashedBytes)
	return document, err == nil
}

// managedConfigObjectWithinCap parses a managed file as an object in the format
// its name calls for, within the cap the write-back reads.
func managedConfigObjectWithinCap(name string, content []byte) (*configdecode.TransferDocument, bool) {
	document, parsed := parseManagedConfig(name, content)
	return document, parsed && document.Root.Kind == configdecode.TransferObject
}

func managedConfigFormatName(format configdecode.Format) string {
	switch format {
	case configdecode.FormatJSON:
		return "JSON"
	case configdecode.FormatTOML:
		return "TOML"
	case configdecode.FormatYAML:
		return "YAML"
	default:
		return "config"
	}
}

// describeConsents names the additions that require an explicit decision.
// Model and web-search targets name the provider only because the final merge
// can supply a different endpoint; provider-entry and API-key consent name
// their known hosts.
func describeConsents(consents []transfer.Consent) string {
	described := make([]string, 0, len(consents))
	for _, consent := range consents {
		var what string
		switch consent.Kind {
		case transfer.ConsentProvider:
			what = "the provider " + consent.Provider
		case transfer.ConsentMCP:
			what = "the remote MCP server at " + consent.Integration
		case transfer.ConsentMCPCommand:
			what = "the local MCP server command " + boundedConsentCommand(consent.Integration)
		case transfer.ConsentPlugin:
			what = "the executable plugin " + consent.Integration + " (provides session-history tools)"
		case transfer.ConsentPermission:
			what = "the permission rule " + consent.Integration + " (the agent may use it without asking)"
		case transfer.ConsentPermissionMode:
			what = "the default permission mode " + consent.Integration + " (" + permissionModeMeaning(
				consent.Integration,
			) + ")"
		case transfer.ConsentSecurity:
			what = "the security setting " + consent.Integration
			if consent.Effect != "" {
				what += " (" + consent.Effect + ")"
			}
		case transfer.ConsentModelMove:
			what = "moving the model from " + consent.Integration + " to " + consent.Provider +
				"; prompts and code then go to " + consent.Provider
		case transfer.ConsentProfileMove:
			if consent.Integration == "" {
				what = "selecting " + consent.Provider + " as the active profile (none was active before)"
			} else {
				what = "switching the active profile from " + consent.Integration + " to " + consent.Provider
			}
		case transfer.ConsentProfiles:
			what = "the profiles table: " + consent.Profiles
		case transfer.ConsentAPIKey:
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

// maxConsentCommandRunes bounds the command a consent line prints.
const maxConsentCommandRunes = 200

// boundedConsentCommand escapes control characters and bounds the command to
// the display limit.
func boundedConsentCommand(text string) string {
	escaped := []rune(termio.EscapeControl(text))
	if len(escaped) <= maxConsentCommandRunes {
		return string(escaped)
	}
	return string(escaped[:maxConsentCommandRunes-1]) + "…"
}

// permissionModeMeaning says what the agent does without asking in a mode.
func permissionModeMeaning(mode string) string {
	return transfer.ClaudeDefaultModeMeaning(mode)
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
