package transfer

import (
	"slices"
	"strconv"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
)

// WriteBackRequest is a session's config unit to compare with its baseline.
type WriteBackRequest struct {
	Policy   WriteBackPolicy
	Baseline EffectFingerprint
	// Held are the paths the user patterns covered when the baseline was
	// recorded (HeldPaths): the session may not remove any of them.
	Held []string
	// Files is the session home's unit, as ReadUnit read it.
	Files        []UnitFile
	UserPatterns []keypattern.Pattern
	// SelectedParts limits the write to these setting parts. Nil keeps every
	// eligible change; a non-nil selection with no parts keeps none.
	//exhaustruct:optional
	SelectedParts *WriteBackSelection
	// DeclaredEnvVars maps a declared secret's env-var name to the hosts its
	// declaration scopes.
	DeclaredEnvVars map[string][]string
	// HeaderScopes are the declarations limited to header fields.
	//exhaustruct:optional
	HeaderScopes map[string]envsecret.HeaderScope
	// LiteralPlaceholders names the declared secrets whose placeholder is
	// envsecret.PlaceholderFor(name).
	LiteralPlaceholders map[string]bool
	// Current is the launch config as it is at save time, beside the baseline;
	// a provider present in either is existing.
	//exhaustruct:optional
	Current *configdecode.TransferDocument
}

// WriteBackResult is what the session changed, set only when nothing refused.
type WriteBackResult struct {
	// Effect is the session's merged effect with every accepted literal
	// credential replaced by its placeholder.
	Effect *configdecode.TransferDocument
	// Changes are the decoded paths of the values the session added or
	// changed, in effect order; a new object is reported by its leaves.
	Changes [][]string
	// Settings are the candidate's changed parts, rendered with import's
	// redaction. SettingsFor returns only parts covered by a proposed write.
	//exhaustruct:optional
	Settings []ImportSetting
	// Consents are the individual consents the changes need.
	Consents    []Consent
	Credentials []readback.Credential
	// References are the declared secrets the effect references at a
	// credential path, as the walk accepted them.
	References []CredentialReference
	Refusals   []UnitRefusal
	// Unreviewed are the paths of the session's unreviewed settings, changed or
	// not. Effect never holds them.
	Unreviewed [][]string
	// LeftOut names, for display, each unreviewed setting the session added or
	// changed, and Dependent each change withheld from Changes because its
	// meaning depends on an unreviewed setting.
	LeftOut, Dependent []string
	// consentPaths are the consents by the path each admits.
	consentPaths []consentAt
	// savedTogether are, per part saved as a whole, the members the session
	// changed, whether or not Changes still holds them.
	savedTogether [][][]string
	// request is what the result was derived from.
	request WriteBackRequest
	// renames pairs each renamed member's candidate path with its effect path.
	renames [][2][]string
	// unreviewedChanges are the selected unreviewed settings written into
	// Effect, which CheckSaved accepts as authorized.
	unreviewedChanges [][]string
	// settingsDocument, settingsWalk, and settingsParts rendered Settings, so
	// SettingsFor can render them narrowed to the changes it is given.
	settingsDocument *configdecode.TransferDocument
	settingsWalk     UnitWalk
	settingsParts    []settingPart
}

// SettingsFor returns the changed parts that contain any of the paths to write,
// with each line narrowed to the values those writes hold and stored
// credentials limited to paths those writes contain. Write-back changes are at
// or below their row part because changed objects are divided before the
// comparison records their paths.
func (r WriteBackResult) SettingsFor(changes [][]string) []ImportSetting {
	settings := slices.DeleteFunc(slices.Clone(r.Settings), func(setting ImportSetting) bool {
		return !slices.ContainsFunc(setting.Paths, func(partPath []string) bool {
			return slices.ContainsFunc(r.pathVariants(partPath), func(path []string) bool {
				return slices.ContainsFunc(changes, func(change []string) bool {
					return PathWithin(change, path)
				})
			})
		})
	})
	if r.settingsDocument != nil {
		rendered := writeBackSettingLines(
			r.request.Policy, r.settingsDocument, r.settingsWalk, r.request.Files, r.settingsParts,
			candidateChangePaths(r.renames, changes),
		)
		settings = narrowSettingsToChanges(settings, rendered)
	}
	for index := range settings {
		settings[index].Secrets = slices.DeleteFunc(
			slices.Clone(settings[index].Secrets),
			func(secret HeaderSecret) bool {
				return !slices.ContainsFunc(r.pathVariants(secret.Path), func(path []string) bool {
					return overlaps(path, changes)
				})
			},
		)
	}
	return settings
}

// SelectionSettingsFor returns the lines for changes, plus while no selection
// is fixed, every selectable unreviewed setting offered on its own line.
func (r WriteBackResult) SelectionSettingsFor(changes [][]string) []ImportSetting {
	settings := r.SettingsFor(changes)
	if r.request.SelectedParts != nil {
		return settings
	}
	for _, setting := range r.Settings {
		if !setting.Unreviewed || !setting.Selectable ||
			slices.ContainsFunc(settings, func(existing ImportSetting) bool {
				return samePathSet(existing.Paths, setting.Paths)
			}) {
			continue
		}
		settings = append(settings, setting)
	}
	return settings
}

// SettingValue returns the session candidate's value at keyPath, unreviewed
// settings included.
func (r WriteBackResult) SettingValue(keyPath []string) *configdecode.TransferValue {
	return lookupMember(r.settingsDocument, keyPath...)
}

// narrowSettingsToChanges replaces each setting's display with the rendered
// line for its surviving changes, keeping the setting's paths as its selection
// identity.
func narrowSettingsToChanges(settings, rendered []ImportSetting) []ImportSetting {
	narrowed := make([]ImportSetting, 0, len(settings))
	for _, setting := range settings {
		index := slices.IndexFunc(rendered, func(line ImportSetting) bool {
			return slices.ContainsFunc(line.Paths, func(linePath []string) bool {
				return slices.ContainsFunc(setting.Paths, func(path []string) bool {
					return slices.Equal(path, linePath)
				})
			})
		})
		if index < 0 {
			narrowed = append(narrowed, setting)
			continue
		}
		line := rendered[index]
		line.Paths = setting.Paths
		narrowed = append(narrowed, line)
	}
	return narrowed
}

// candidateChangePaths maps effect change paths back to the candidate paths
// the setting lines are rendered from.
func candidateChangePaths(renames [][2][]string, changes [][]string) [][]string {
	candidate := make([][]string, len(changes))
	for index, change := range changes {
		candidate[index] = candidateChangePath(renames, change)
	}
	return candidate
}

func candidateChangePath(renames [][2][]string, change []string) []string {
	for _, rename := range renames {
		if PathWithin(change, rename[1]) {
			return append(slices.Clone(rename[0]), change[len(rename[1]):]...)
		}
	}
	return change
}

// pathVariants returns the candidate path and its renamed effect path.
func (r WriteBackResult) pathVariants(path []string) [][]string {
	return [][]string{path, renamedPath(r.renames, path)}
}

// PartSplit are the changes left after holding back every part that lost a
// member.
type PartSplit struct {
	Kept [][]string
	// Held are the members held back, and Missing those whose absence did it.
	Held, Missing [][]string
}

// WholeParts holds back the changes of a part saved as a whole when changes
// lacks another member of it that the session changed.
func (r WriteBackResult) WholeParts(changes [][]string) PartSplit {
	split := PartSplit{Kept: changes, Held: nil, Missing: nil}
	for _, members := range r.savedTogether {
		var present, absent [][]string
		for _, member := range members {
			within := func(change []string) bool { return PathWithin(change, member) }
			if slices.ContainsFunc(changes, within) {
				present = append(present, member)
			} else {
				absent = append(absent, member)
			}
		}
		if len(present) > 0 && len(absent) > 0 {
			split.Kept = slices.DeleteFunc(slices.Clone(split.Kept), func(change []string) bool {
				return slices.ContainsFunc(present, func(member []string) bool { return PathWithin(change, member) })
			})
			split.Held = append(split.Held, present...)
			split.Missing = append(split.Missing, absent...)
		}
	}
	return split
}

func changedMembersSavedTogether(parts []settingPart, changed [][]string) [][][]string {
	var together [][][]string
	for _, part := range parts {
		if !part.savedTogether {
			continue
		}
		var members [][]string
		for _, change := range changed {
			if part.containsChange(change) &&
				!slices.ContainsFunc(members, func(member []string) bool { return slices.Equal(member, change) }) {
				members = append(members, slices.Clone(change))
			}
		}
		if len(members) > 0 {
			together = append(together, members)
		}
	}
	return together
}

// ConsentsFor returns each consent whose admitted path holds a change or lies
// inside one.
func (r WriteBackResult) ConsentsFor(changes [][]string) []Consent {
	var consents []Consent
	for _, consentPath := range r.consentPaths {
		if consentPath.appliesTo(changes, r.renames) {
			consents = appendUniqueConsent(consents, consentPath.consent)
		}
	}
	return consents
}

// appendUniqueConsent keeps one provider consent per provider and prefers its
// known host when both a provider entry and a target need consent.
func appendUniqueConsent(consents []Consent, consent Consent) []Consent {
	for index, existing := range consents {
		if existing == consent {
			return consents
		}
		if existing.Kind == ConsentProvider && consent.Kind == ConsentProvider &&
			existing.Provider == consent.Provider {
			if existing.Host == "" {
				consents[index].Host = consent.Host
			}
			return consents
		}
	}
	return append(consents, consent)
}

func (addition consentAt) appliesTo(changes [][]string, renames [][2][]string) bool {
	for _, path := range [][]string{addition.path, renamedPath(renames, addition.path)} {
		if slices.ContainsFunc(changes, func(change []string) bool {
			return PathWithin(change, path) || PathWithin(path, change)
		}) {
			return true
		}
	}
	return false
}

// CurrentIntegrationConflicts names the configured paths that conflict with
// reviewed additions the write will make.
func (r WriteBackResult) CurrentIntegrationConflicts(
	changes [][]string,
	current ...*configdecode.TransferDocument,
) [][]string {
	var conflicts [][]string
	for _, addition := range r.consentPaths {
		if !addition.appliesTo(changes, r.renames) {
			continue
		}
		for _, document := range current {
			key := addition.conflict(document)
			if key != "" &&
				!slices.ContainsFunc(conflicts, func(conflict []string) bool { return conflict[0] == key }) {
				conflicts = append(conflicts, []string{key})
			}
		}
	}
	return conflicts
}

func (addition consentAt) conflict(document *configdecode.TransferDocument) string {
	switch addition.consent.Kind {
	case ConsentMCP, ConsentMCPCommand:
		mcp := lookupMember(document, keyMCP)
		if mcp != nil && !EmptyMCP(mcp) {
			return keyMCP
		}
	case ConsentPlugin:
		other := keyPlugin
		if addition.path[0] == keyPlugin {
			other = keyPlugins
		}
		// Even an empty list under the other spelling must not be mixed
		// with the new list.
		if lookupMember(document, other) != nil {
			return other
		}
		if configuredPluginList(document, addition.path[0]) {
			return addition.path[0]
		}
	case ConsentProvider, ConsentAPIKey, ConsentModelMove, ConsentPermission, ConsentPermissionMode,
		ConsentSecurity, ConsentGroup:
	}
	return ""
}

func configuredPluginList(document *configdecode.TransferDocument, key string) bool {
	list := lookupMember(document, key)
	return list != nil && (list.Kind != configdecode.TransferArray || len(list.Elements) > 0)
}

// PathWithin reports whether keyPath equals prefix or lies below it.
func PathWithin(keyPath, prefix []string) bool {
	return len(prefix) <= len(keyPath) && slices.Equal(keyPath[:len(prefix)], prefix)
}

// renameChangePaths replaces each changed path a member rename covers with its
// effect path.
func renameChangePaths(renames [][2][]string, changes [][]string) [][]string {
	// gomutants:disable-next-line EXPRESSION_REMOVE,INTEGER_DECREMENT,INTEGER_INCREMENT reason="an empty rename list or change list returns changes; only allocation or identity could differ"
	if len(renames) == 0 || len(changes) == 0 {
		return changes
	}
	renamed := make([][]string, 0, len(changes))
	for _, change := range changes {
		renamed = append(renamed, renamedPath(renames, change))
	}
	return renamed
}

func renamedPath(renames [][2][]string, keyPath []string) []string {
	for _, rename := range renames {
		if PathWithin(keyPath, rename[0]) {
			return append(slices.Clone(rename[1]), keyPath[len(rename[0]):]...)
		}
	}
	return keyPath
}

// selectsCredential reports whether changes covers the path of a setting with
// a credential, under its candidate path or its renamed effect path.
func (r WriteBackResult) selectsCredential(path []string, changes [][]string) bool {
	for _, candidate := range [][]string{path, renamedPath(r.renames, path)} {
		if slices.ContainsFunc(changes, func(change []string) bool { return PathWithin(candidate, change) }) {
			return true
		}
	}
	return false
}

// WrittenCredentials returns the credentials whose settings changes includes.
func (r WriteBackResult) WrittenCredentials(changes [][]string) []readback.Credential {
	var kept []readback.Credential
	for _, credential := range r.Credentials {
		if r.selectsCredential(credential.Path, changes) {
			kept = append(kept, credential)
		}
	}
	return kept
}

// WrittenReferences returns the references whose settings changes includes.
func (r WriteBackResult) WrittenReferences(changes [][]string) []CredentialReference {
	var kept []CredentialReference
	for _, reference := range r.References {
		if r.selectsCredential(reference.Path, changes) {
			kept = append(kept, reference)
		}
	}
	return kept
}

// WriteBack walks the session's unit through the strict boundary, merges it,
// and compares the effect with the baseline. An unreviewed setting is never
// written: it is left out of the effect, and named when the session changed it.
// A path the policy compares, or one the user tier authorized, must equal the
// baseline: an addition, change, removal, or reordering refuses unless the policy
// admits the addition with consent. SelectedParts filters eligible changes only
// after these whole-unit checks.
func WriteBack(req WriteBackRequest) WriteBackResult {
	walked, refusals := walkUnit(req)
	if len(refusals) > 0 {
		return refusedWriteBack(refusals)
	}
	original, refusal := MergeUnit(req.Policy, walked.originals())
	if refusal != nil {
		return refusedWriteBack([]UnitRefusal{*refusal})
	}
	if refusal := walked.residue(); refusal != nil {
		return refusedWriteBack([]UnitRefusal{*refusal})
	}
	// The installed members have the originals' shape, so their merge holds.
	installed, _ := MergeUnit(req.Policy, walked.installed())
	removeUnreviewedSaveValues(req.Policy, installed.Root)
	comparison := writeBackComparison{
		policy:       req.Policy,
		baseline:     req.Baseline,
		effect:       original,
		walked:       walked,
		file:         walked.lastFile(),
		current:      req.Current,
		userPatterns: req.UserPatterns,
		held:         req.Held,
		unnamed:      0, // gomutants:disable INTEGER_DECREMENT,INTEGER_INCREMENT reason="unnamed is incremented before its first use"
		consents:     nil,
		leftOut:      nil,
	}
	comparison.collectConsents(nil, original.Root, installed)
	if refusals := comparison.integrity(); len(refusals) > 0 {
		return refusedWriteBack(refusals)
	}
	compared := comparison.changes(nil, original.Root)
	changes, dependent := comparison.withoutDependent(compared)
	parts := writeBackParts(req.Policy, original, req.Baseline, req.Current)
	markUnreviewedParts(parts, walked.unreviewedSettings)
	savedTogether := changedMembersSavedTogether(
		parts, slices.Concat(renameChangePaths(walked.renames, compared), comparison.leftOut),
	)
	unreviewedParts := changedUnreviewedParts(req.Policy, parts, original, req.Current, req.Baseline)
	settingsChanges := slices.Concat(slices.Clone(changes), unreviewedPaths(unreviewedParts,
		func(part settingPart) [][]string { return part.paths },
		func(settingPart) bool { return true }))
	settings := writeBackSettingLines(req.Policy, original, walked.walk, req.Files, parts, settingsChanges)
	selectableUnreviewed := unreviewedPaths(settings,
		func(setting ImportSetting) [][]string { return setting.Paths },
		func(setting ImportSetting) bool { return setting.Unreviewed && setting.Selectable })
	candidateChanges := slices.Concat(slices.Clone(changes), selectableUnreviewed)
	selectedChanges := changes
	if req.SelectedParts != nil {
		selectedChanges = selectedWriteBackChanges(req.SelectedParts, parts, candidateChanges)
	}
	selectedChanges = renameChangePaths(walked.renames, selectedChanges)
	unreviewedChanges := installSelectedUnreviewed(installed, original, selectedChanges, selectableUnreviewed)
	leftOut := comparison.leftOutWithoutOffered(parts, original, selectableUnreviewed)
	result := WriteBackResult{
		Effect: installed, Changes: selectedChanges, Settings: settings,
		Consents:    nil,
		Credentials: walked.credentials, References: walked.references, Refusals: nil,
		Unreviewed: walked.unreviewed, LeftOut: walked.displayNames(leftOut),
		Dependent: walked.displayNames(dependent), consentPaths: comparison.consents, request: req,
		savedTogether: savedTogether, renames: walked.renames, unreviewedChanges: unreviewedChanges,
		settingsDocument: original, settingsWalk: walked.walk, settingsParts: parts,
	}
	for _, consent := range comparison.consents {
		result.Consents = appendUniqueConsent(result.Consents, consent.consent)
	}
	return result
}

// refusedWriteBack is a write-back that changes nothing.
func refusedWriteBack(refusals []UnitRefusal) WriteBackResult {
	//exhaustruct:ignore // a refused write-back has nothing but its refusals
	return WriteBackResult{Refusals: refusals}
}

// markUnreviewedParts marks each part whose path lies at or below an unreviewed
// setting the write-back may offer.
func markUnreviewedParts(parts []settingPart, unreviewed [][]string) {
	for index := range parts {
		if slices.ContainsFunc(parts[index].paths, func(path []string) bool {
			return slices.ContainsFunc(unreviewed, func(setting []string) bool {
				return PathWithin(path, setting)
			})
		}) {
			parts[index].unreviewed = true
		}
	}
}

// savingLosesATableEntry reports whether saving the candidate value would drop
// a table entry current holds: a member current's table holds that the
// candidate's lacks, at any depth, or a non-empty current table the candidate
// replaces with a non-table. A list is one value, so no entry comes off it.
func savingLosesATableEntry(current, candidate *configdecode.TransferValue) bool {
	// Only a table has members.
	if current == nil || len(current.Members) == 0 {
		return false
	}
	if candidate == nil {
		return true
	}
	for _, member := range current.Members {
		child := lookupChild(candidate, member.Key)
		if child == nil || savingLosesATableEntry(member.Value, child) {
			return true
		}
	}
	return false
}

// coveredBySelectableUnreviewed reports whether a selectable unreviewed setting
// covers path in either direction.
func coveredBySelectableUnreviewed(path []string, selectableUnreviewed [][]string) bool {
	return slices.ContainsFunc(selectableUnreviewed, func(partPath []string) bool {
		return PathWithin(partPath, path) || PathWithin(path, partPath)
	})
}

// leftOutWithoutOffered removes the left-out settings an offered line covers,
// keeping each changed unreviewed part under one that still cannot be offered.
func (c *writeBackComparison) leftOutWithoutOffered(
	parts []settingPart, original *configdecode.TransferDocument, selectable [][]string,
) [][]string {
	var kept [][]string
	for _, path := range c.leftOut {
		if coveredBySelectableUnreviewed(path, selectable) {
			kept = append(kept, c.leftOutPartsWithoutOffered(path, parts, original, selectable)...)
			continue
		}
		kept = append(kept, path)
	}
	return kept
}

func (c *writeBackComparison) leftOutPartsWithoutOffered(
	parent []string, parts []settingPart, original *configdecode.TransferDocument, selectable [][]string,
) [][]string {
	var kept [][]string
	for _, part := range parts {
		if !part.unreviewed || len(part.paths) != 1 {
			continue
		}
		partPath := part.paths[0]
		if !PathWithin(partPath, parent) || coveredBySelectableUnreviewed(partPath, selectable) ||
			!c.changedPart(partPath, original) {
			continue
		}
		if !slices.ContainsFunc(kept, func(existing []string) bool { return slices.Equal(existing, partPath) }) {
			kept = append(kept, slices.Clone(partPath))
		}
	}
	return kept
}

func (c *writeBackComparison) changedPart(partPath []string, original *configdecode.TransferDocument) bool {
	node := lookupMember(original, partPath...)
	if node == nil {
		return false
	}
	comparison, _ := c.baseline.Compare(partPath, node)
	return comparison != NodeEqual
}

// changedUnreviewedParts are the changed or added unreviewed parts that may be
// offered on their own line: a known program, a credential helper, and a value
// the save deliberately leaves out are excluded, and so is a change whose save
// would lose a table entry the current config holds.
func changedUnreviewedParts(
	policy WriteBackPolicy, parts []settingPart,
	original, current *configdecode.TransferDocument, baseline EffectFingerprint,
) []settingPart {
	var changed []settingPart
	for _, part := range parts {
		if !part.unreviewed || part.effect.kind == EffectRunsProgram || len(part.paths) != 1 {
			continue
		}
		path := part.paths[0]
		node := lookupMember(original, path...)
		if node == nil || unreviewedForSave(policy, path, node) ||
			partContainsCredentialHelper(policy, path, node) {
			continue
		}
		if savingLosesATableEntry(lookupMember(current, path...), node) {
			continue
		}
		// A value the baseline does not hold or holds differently was added or
		// changed in this session; a removal is not offered.
		if comparison, _ := baseline.Compare(path, node); comparison != NodeEqual {
			changed = append(changed, part)
		}
	}
	return changed
}

// partContainsCredentialHelper reports whether any node at or below part's path
// is a credential helper the policy refuses to save, matching each node against
// the helper rows at its path and at each suffix inside the offered subtree.
func partContainsCredentialHelper(
	policy WriteBackPolicy, path []string, node *configdecode.TransferValue,
) bool {
	//exhaustruct:ignore // a helper row reads only the path, value and document
	ctx := &PolicyContext{Direction: TransferWriteBack, Document: nil}
	var check func([]string, *configdecode.TransferValue) bool
	check = func(keyPath []string, value *configdecode.TransferValue) bool {
		for start := range keyPath {
			suffix := keyPath[start:]
			// A helper row matches a suffix inside the offered subtree, so the
			// policy sees a document holding that suffix at its own path.
			ctx.Document = documentAtPath(suffix, value)
			if policy.Decides(suffix, value, ctx).CredentialHelper {
				return true
			}
		}
		for _, member := range value.Members {
			if check(append(slices.Clone(keyPath), member.Key), member.Value) {
				return true
			}
		}
		for _, element := range value.Elements {
			if check(keyPath, element) {
				return true
			}
		}
		return false
	}
	return check(path, node)
}

func documentAtPath(keyPath []string, value *configdecode.TransferValue) *configdecode.TransferDocument {
	root := objectValue()
	SetTransferPath(root, keyPath, value)
	//exhaustruct:ignore // the policy reads the tree only
	return &configdecode.TransferDocument{Format: configdecode.FormatJSON, Root: root}
}

// unreviewedPaths collects the paths of the items that include says to keep.
func unreviewedPaths[T any](
	items []T, paths func(T) [][]string, include func(T) bool,
) [][]string {
	var collected [][]string
	for _, item := range items {
		if !include(item) {
			continue
		}
		for _, path := range paths(item) {
			collected = append(collected, slices.Clone(path))
		}
	}
	return collected
}

// installSelectedUnreviewed copies each selected unreviewed setting's value from
// the candidate into effect, and returns the paths it installed.
func installSelectedUnreviewed(
	effect, original *configdecode.TransferDocument, changes [][]string, selectable [][]string,
) [][]string {
	var installed [][]string
	for _, change := range changes {
		if !slices.ContainsFunc(selectable, func(path []string) bool { return slices.Equal(path, change) }) {
			continue
		}
		node := lookupMember(original, change...)
		if node == nil {
			continue
		}
		SetTransferPath(effect.Root, change, CloneTransferValue(node))
		installed = append(installed, slices.Clone(change))
	}
	return installed
}

// SetTransferPath sets keyPath under root to value, creating missing objects.
func SetTransferPath(root *configdecode.TransferValue, keyPath []string, value *configdecode.TransferValue) {
	node := root
	for depth, name := range keyPath {
		index := slices.IndexFunc(node.Members, func(member configdecode.TransferMember) bool {
			return member.Key == name
		})
		last := depth == len(keyPath)-1
		if index < 0 {
			child := value
			if !last {
				child = objectValue()
			}
			// gomutants:disable-next-line INVERT_NEGATIVES,INTEGER_DECREMENT,INTEGER_INCREMENT reason="a built member is encoded, never located, so its key offset is never read"
			node.Members = append(node.Members, configdecode.TransferMember{Key: name, KeyOffset: -1, Value: child})
			index = len(node.Members) - 1
		}
		switch {
		case last:
			node.Members[index].Value = value
		case node.Members[index].Value.Kind != configdecode.TransferObject:
			node.Members[index].Value = objectValue()
		}
		node = node.Members[index].Value
	}
}

// walkedUnit is a unit whose copied members passed the strict boundary.
type walkedUnit struct {
	walk        UnitWalk
	members     []walkedMember
	credentials []readback.Credential
	references  []CredentialReference
	approved    [][]string
	// unreviewed are the topmost paths of the unreviewed settings.
	unreviewed [][]string
	// unreviewedSettings are the unreviewed settings the write-back may offer.
	unreviewedSettings [][]string
	// documentValues are every value of the unit that may be a credential,
	// collected when a name is first printed.
	documentValues []string
	// renames pairs each renamed member's candidate path with its effect path.
	renames [][2][]string
}

type walkedMember struct {
	file   string
	result TransferResult
}

// walkUnit walks the session's unit through the shared unit walk and gathers
// what the comparison needs from the copied members.
func walkUnit(req WriteBackRequest) (walkedUnit, []UnitRefusal) {
	walk := WalkUnit(UnitWalkRequest{
		Policy: req.Policy, Direction: TransferWriteBack, Files: req.Files, Adjust: nil,
		Shared: TransferRequest{
			Path: "", Content: nil, Policy: nil, Direction: TransferWriteBack, UserPatterns: req.UserPatterns,
			DeclaredEnvVars: req.DeclaredEnvVars, HeaderScopes: req.HeaderScopes,
			LiteralPlaceholders: req.LiteralPlaceholders, UnitDocuments: nil,
			PruneHooks: "", KeptHooks: nil, HookScripts: nil, SetAsideUnreviewed: true,
			Baseline: req.Baseline,
		},
	})
	unit := walkedUnit{
		walk:               walk,
		members:            nil,
		credentials:        nil,
		references:         nil,
		approved:           nil,
		unreviewed:         nil,
		unreviewedSettings: nil,
		documentValues:     nil,
		renames:            nil,
	}
	var refusals []UnitRefusal
	for _, member := range walk.Members {
		refusals = append(refusals, member.Refusals()...)
	}
	for _, member := range walk.Copied() {
		unit.members = append(unit.members, walkedMember{file: member.File.Path, result: member.Result})
		unit.credentials = append(unit.credentials, member.Result.Credentials...)
		unit.references = append(unit.references, member.Result.References...)
		unit.approved = append(unit.approved, member.Result.Approved...)
		unit.unreviewed = append(unit.unreviewed, member.Result.SetAside...)
		unit.unreviewedSettings = append(unit.unreviewedSettings, member.Result.UnreviewedSettings...)
		unit.renames = append(unit.renames, member.Result.renamedPaths...)
	}
	if refusal := SplitRefusal(req.Policy, walk.Documents()); refusal != nil {
		refusals = append(refusals, *refusal)
	}
	return unit, refusals
}

func (unit walkedUnit) originals() []UnitDocument { return unit.walk.Originals() }

func (unit walkedUnit) installed() []UnitDocument { return unit.walk.Installed() }

// lastFile names the unit's last copied member, which a unit-level refusal
// is reported against.
func (unit walkedUnit) lastFile() string {
	if len(unit.members) == 0 {
		return ""
	}
	return unit.members[len(unit.members)-1].file
}

// residue refuses the unit when a literal one member's walk replaced still
// appears in another member.
func (unit walkedUnit) residue() *UnitRefusal { return unit.walk.Residue() }

// writeBackComparison compares a candidate effect with the baseline.
type writeBackComparison struct {
	policy   WriteBackPolicy
	baseline EffectFingerprint
	effect   *configdecode.TransferDocument
	walked   walkedUnit
	file     string
	// current is the launch config at save time, which a provider present in
	// makes existing.
	current *configdecode.TransferDocument
	// userPatterns are the paths the user authorized, which must equal the
	// baseline like a compared path.
	userPatterns []keypattern.Pattern
	// held are the path digests the session must still hold (WriteBackRequest.Held).
	held []string
	// unnamed numbers the keys a refusal location cannot name.
	unnamed  int
	consents []consentAt
	// leftOut are the paths of the unreviewed settings the session changed.
	leftOut [][]string
}

// consentAt is a consent and the path it admits, including its descendants.
type consentAt struct {
	path    []string
	consent Consent
}

// collectConsents records the paths the effect can add with consent.
func (c *writeBackComparison) collectConsents(
	keyPath []string, node *configdecode.TransferValue, installed *configdecode.TransferDocument,
) {
	context := &PolicyContext{
		Direction: TransferWriteBack, Path: "", Document: installed, DeclaredEnvVars: nil,
		LiteralPlaceholders: nil, UnitDocuments: nil, Baseline: c.baseline, Current: c.current,
	}
	for _, member := range node.Members {
		memberPath := append(slices.Clone(keyPath), member.Key)
		if consent, ok := c.policy.Consent(
			memberPath,
			member.Value,
			context,
		); ok &&
			c.needsConsent(consent, memberPath, member.Value) {
			if consent.Kind == ConsentMCPCommand &&
				!mcpCommandsReviewable(member.Value, c.walked.holdsCredential) {
				continue
			}
			c.addConsent(memberPath, consent)
		}
		if member.Value.Kind == configdecode.TransferObject {
			c.collectConsents(memberPath, member.Value, installed)
		}
		// gomutants:disable-next-line EXPRESSION_REMOVE,INVERT_LOGICAL reason="a list the policy does not compare by element holds no element a consent row names: opencode2's plugin row answers only for the whole list"
		if comparesElements(c.policy.Compare(memberPath)) {
			c.collectElementConsents(memberPath, member.Value, context)
		}
	}
}

// collectElementConsents records the consent each element the baseline lacks
// needs, at the path of the list that holds it.
func (c *writeBackComparison) collectElementConsents(
	listPath []string, list *configdecode.TransferValue, context *PolicyContext,
) {
	held := c.baseline[pathDigest(listPath)].Elements
	for _, element := range list.Elements {
		// An element was encoded with its list, so it encodes alone.
		value, _ := valueDigest(element)
		if slices.Contains(held, value) {
			continue
		}
		if consent, ok := c.policy.Consent(listPath, element, context); ok {
			c.addConsent(listPath, consent)
		}
	}
}

// needsConsent distinguishes the first integration, a new key, and a new
// provider or target that changed to a provider outside the baseline.
//
// A ConsentPermission is a list element: collectElementConsents asks for it, so
// no member reaches here with one.
//
//nolint:exhaustive // see above
func (c *writeBackComparison) needsConsent(consent Consent, keyPath []string, node *configdecode.TransferValue) bool {
	switch consent.Kind {
	case ConsentMCP, ConsentMCPCommand, ConsentPlugin:
		// An explicit empty object or array permits the same first addition as
		// an absent field. No existing server or plugin is replaced.
		//exhaustruct:ignore // the empty value only needs a kind
		empty := &configdecode.TransferValue{Kind: node.Kind}
		comparison, _ := c.baseline.Compare(keyPath, empty)
		if comparison != NodeChanged {
			return true
		}
		if consent.Kind == ConsentMCP || consent.Kind == ConsentMCPCommand {
			comparison, _ = c.baseline.Compare(keyPath, emptyNativeMCP)
			return comparison == NodeEqual
		}
	case ConsentPermissionMode:
		// A mode the baseline lacked is the agent's default, which asks first.
		comparison, _ := c.baseline.Compare(keyPath, node)
		return comparison == NodeChanged || comparison == NodeAbsent && node.Scalar != claudeDefaultMode
	case ConsentSecurity:
		comparison, _ := c.baseline.Compare(keyPath, node)
		return comparison != NodeEqual
	case ConsentAPIKey:
		return !c.baseline.Holds(keyPath)
	case ConsentModelMove:
		comparison, _ := c.baseline.Compare(keyPath, node)
		return comparison != NodeEqual
	case ConsentProvider:
		comparison, _ := c.baseline.Compare(keyPath, node)
		if comparison == NodeEqual {
			return false
		}
		entry := c.policy.ProviderEntry(consent.Provider)
		if entry == nil {
			return consent.Host != ""
		}
		return !c.baseline.Holds(entry)
	case ConsentGroup:
		// A group consent exists only when the builders named a change of the
		// value the launch config holds, which the consent verifies against the
		// baseline (consentedGroupOldSide), so its compare with the baseline is
		// a change too. A group the walk left settings out of carries no
		// consent at all: the compared paths still refuse as the fixed
		// comparison says. A consent a name cannot be shown for refuses
		// likewise.
		return !holdsPathBelow(c.walked.unreviewed, keyPath) && !holdsConsentNaming(&c.walked, consent)
	}
	return false
}

// holdsConsentNaming reports whether the wording of a group consent holds a
// value the walk classified as a credential, so the line cannot print it.
func holdsConsentNaming(unit *walkedUnit, consent Consent) bool {
	return unit.holdsCredential(consent.Integration) || unit.holdsCredential(consent.Effect)
}

//exhaustruct:ignore // these constructed values have no input locations
var emptyNativeMCP = &configdecode.TransferValue{
	Kind: configdecode.TransferObject,
	Members: []configdecode.TransferMember{{Key: keyMCPServers, Value: &configdecode.TransferValue{
		Kind: configdecode.TransferObject,
	}}},
}

// EmptyMCP reports whether an existing MCP object has no servers or other
// settings, in either of OpenCode's MCP layouts.
func EmptyMCP(node *configdecode.TransferValue) bool {
	if node.Kind != configdecode.TransferObject {
		return false
	}
	switch len(node.Members) {
	case 0:
		return true
	case 1:
		member := node.Members[0]
		return member.Key == keyMCPServers && member.Value.Kind == configdecode.TransferObject &&
			len(member.Value.Members) == 0
	default:
		return false
	}
}

func (c *writeBackComparison) addConsent(keyPath []string, consent Consent) {
	if consent.Kind == ConsentAPIKey {
		consent.EnvVar = c.walked.envVarAt(keyPath)
	}
	// Each path a consent was asked for admits its own additions; the result
	// lists each consent once.
	c.consents = append(c.consents, consentAt{path: keyPath, consent: consent})
}

// envVarAt is the secret a credential path is bound to.
func (unit walkedUnit) envVarAt(keyPath []string) string {
	for _, credential := range unit.credentials {
		if slices.Equal(credential.Path, keyPath) {
			return credential.EnvVar
		}
	}
	for _, reference := range unit.references {
		if slices.Equal(reference.Path, keyPath) {
			return reference.EnvVar
		}
	}
	return ""
}

// writeBackRefuser is the optional policy role refusing a save of a document
// as a whole, such as claude-code's two credentials.
type writeBackRefuser interface {
	writeBackRefusal(document *configdecode.TransferDocument) *TransferRefusal
}

// integrity refuses changes to compared or user-authorized paths unless
// the comparison admitted them with consent.
func (c *writeBackComparison) integrity() []UnitRefusal {
	if refuser, ok := c.policy.(writeBackRefuser); ok {
		if refusal := refuser.writeBackRefusal(c.effect); refusal != nil {
			return []UnitRefusal{{File: c.file, Refusal: *refusal}}
		}
	}
	refusals := c.comparedPaths(nil, c.effect.Root)
	for _, approved := range c.walked.approved {
		comparison, _ := c.baseline.Compare(approved, lookupMember(c.effect, approved...))
		if comparison != NodeEqual {
			refusals = append(refusals, c.refusal(approved))
		}
	}
	// A removal leaves no approved path behind, so the path of each user
	// pattern the baseline holds must still be there. A change below it is the
	// per-path checks' to judge, since a subtree pattern can cover reviewed
	// paths too.
	namedRemoval := false
	for _, pattern := range c.userPatterns {
		authorized := pattern.Path()
		if c.baseline.Holds(authorized) && lookupMember(c.effect, authorized...) == nil {
			refusals = append(refusals, c.refusal(authorized))
			namedRemoval = true
		}
	}
	present := map[string]bool{}
	c.indexPaths(nil, c.effect.Root, present)
	if c.lacksFixed(present) || (!namedRemoval && lacksHeld(c.held, present)) {
		// A removed path has no name left to render.
		refusals = append(refusals, UnitRefusal{File: c.file, Refusal: FileRefusal(ReasonWriteBackChanged)})
	}
	return refusals
}

// lacksFixed reports whether the baseline holds a path marked fixed that the
// candidate lacks besides the paths a consented compared group rewrote: its
// launch-config subtree, verified against the baseline, holds their digests,
// so a rule the session removed inside the group is the consent's to judge.
func (c *writeBackComparison) lacksFixed(present map[string]bool) bool {
	exonerated := c.consentedSubtreeDigests()
	for path, entry := range c.baseline {
		if entry.Fixed && !present[path] && !exonerated[path] {
			return true
		}
	}
	return false
}

// consentedSubtreeDigests are the path digests of each consented whole group's
// launch-config value, at and below its path. A group the launch config no
// longer holds as the baseline does, or the launch config past, exonerates
// nothing.
func (c *writeBackComparison) consentedSubtreeDigests() map[string]bool {
	digests := map[string]bool{}
	for _, consent := range c.consents {
		if consent.consent.Kind != ConsentGroup {
			continue
		}
		node := lookupMember(c.current, consent.path...)
		comparison, _ := c.baseline.Compare(consent.path, node)
		if comparison != NodeEqual || node == nil {
			continue
		}
		c.addSubtreeDigests(consent.path, node, digests)
	}
	return digests
}

// addSubtreeDigests adds each member path of node, keyPath included, whose
// digest a comparison may cite.
func (c *writeBackComparison) addSubtreeDigests(
	keyPath []string, node *configdecode.TransferValue, digests map[string]bool,
) {
	digests[pathDigest(keyPath)] = true
	for _, member := range node.Members {
		c.addSubtreeDigests(append(slices.Clone(keyPath), member.Key), member.Value, digests)
	}
}

// unreviewedValuePolicy is the optional policy role marking a value the walk
// keeps in the effect for comparison but never saves.
type unreviewedValuePolicy interface {
	unreviewedForSave(keyPath []string, node *configdecode.TransferValue) bool
}

func unreviewedForSave(
	policy WriteBackPolicy, keyPath []string, node *configdecode.TransferValue,
) bool {
	marker, ok := policy.(unreviewedValuePolicy)
	return ok && marker.unreviewedForSave(keyPath, node)
}

// removeUnreviewedSaveValues removes from the effect the top-level values the
// save never writes, keeping the walk's decision to compare them against the
// baseline.
func removeUnreviewedSaveValues(policy WriteBackPolicy, node *configdecode.TransferValue) {
	node.Members = slices.DeleteFunc(node.Members, func(member configdecode.TransferMember) bool {
		return unreviewedForSave(policy, []string{member.Key}, member.Value)
	})
}

// comparedPaths compares each path the policy compares as a whole and descends
// only through paths it does not compare, and through a changed one that holds
// an unreviewed setting: that setting is left out of the write, so it refuses
// nothing, while every other change in the group still does.
func (c *writeBackComparison) comparedPaths(keyPath []string, node *configdecode.TransferValue) []UnitRefusal {
	var refusals []UnitRefusal
	for _, member := range node.Members {
		memberPath := append(slices.Clone(keyPath), member.Key)
		comparisonMode := c.policy.Compare(memberPath)
		if holdsPath(c.walked.unreviewed, memberPath) {
			refusals = append(refusals, c.unreviewedEndpointPaths(memberPath, member.Value)...)
			continue
		}
		refusals = append(refusals, c.comparedPathRefusals(memberPath, member.Value, comparisonMode)...)
	}
	return refusals
}

func (c *writeBackComparison) comparedPathRefusals(
	keyPath []string, node *configdecode.TransferValue, mode CompareMode,
) []UnitRefusal {
	if unreviewedForSave(c.policy, keyPath, node) {
		if comparison, _ := c.baseline.Compare(keyPath, node); comparison == NodeChanged {
			return []UnitRefusal{c.refusal(keyPath)}
		}
		return nil
	}
	switch mode {
	case CompareNone, CompareElements, CompareHeld:
		if node.Kind == configdecode.TransferObject {
			return c.comparedPaths(keyPath, node)
		}
		return nil
	case CompareAppend:
		if c.dropsElement(keyPath, node) {
			return []UnitRefusal{c.refusal(keyPath)}
		}
		return nil
	case CompareExact, CompareEndpoint, CompareOrderedGroup:
	}
	comparison, _ := c.baseline.Compare(keyPath, node)
	if (comparison == NodeChanged || comparison == NodeAbsent) && !c.consented(keyPath) {
		if holdsPathBelow(c.walked.unreviewed, keyPath) {
			return c.comparedPaths(keyPath, node)
		}
		return []UnitRefusal{c.refusal(keyPath)}
	}
	return nil
}

// unreviewedEndpointPaths checks endpoint rows nested under a table the policy
// leaves out as a whole, such as opencode2's native providers table.
func (c *writeBackComparison) unreviewedEndpointPaths(
	keyPath []string, node *configdecode.TransferValue,
) []UnitRefusal {
	if c.policy.Compare(keyPath) == CompareEndpoint {
		if refusal := c.endpointRefusal(keyPath, node); refusal != nil {
			return []UnitRefusal{*refusal}
		}
		return nil
	}
	var refusals []UnitRefusal
	for _, member := range node.Members {
		memberPath := append(slices.Clone(keyPath), member.Key)
		refusals = append(refusals, c.unreviewedEndpointPaths(memberPath, member.Value)...)
	}
	return refusals
}

func (c *writeBackComparison) endpointRefusal(
	keyPath []string, node *configdecode.TransferValue,
) *UnitRefusal {
	comparison, _ := c.baseline.Compare(keyPath, node)
	if (comparison == NodeChanged || comparison == NodeAbsent) && !c.consented(keyPath) {
		refusal := c.refusal(keyPath)
		return &refusal
	}
	return nil
}

// dropsElement reports whether the candidate list lacks an element the baseline
// holds; the walk admits only a list at a path compared by append.
func (c *writeBackComparison) dropsElement(keyPath []string, node *configdecode.TransferValue) bool {
	held := c.baseline[pathDigest(keyPath)].Elements
	kept := elementDigests(node)
	return slices.ContainsFunc(held, func(value string) bool { return !slices.Contains(kept, value) })
}

// consented reports whether a consent admits an addition at keyPath.
func (c *writeBackComparison) consented(keyPath []string) bool {
	return slices.ContainsFunc(c.consents, func(consent consentAt) bool {
		return len(consent.path) <= len(keyPath) && slices.Equal(consent.path, keyPath[:len(consent.path)])
	})
}

func (c *writeBackComparison) indexPaths(keyPath []string, node *configdecode.TransferValue, present map[string]bool) {
	present[pathDigest(keyPath)] = true
	for _, member := range node.Members {
		c.indexPaths(append(slices.Clone(keyPath), member.Key), member.Value, present)
	}
}

// refusal is a writeback-changed refusal located at keyPath, naming the
// segments the policy names and those safe to print.
func (c *writeBackComparison) refusal(keyPath []string) UnitRefusal {
	location := make([]string, 0, len(keyPath))
	for index, segment := range keyPath {
		if c.policy.StaticSegment(keyPath[:index+1]) ||
			(shownSegment(c.policy, keyPath[:index+1]) && !holdsOpaqueRun(segment) || PrintableName(segment)) &&
				!c.walked.holdsCredential(segment) {
			location = append(location, segment)
			continue
		}
		c.unnamed++
		location = append(location, "<key "+strconv.Itoa(c.unnamed)+">")
	}
	return UnitRefusal{
		File:    c.file,
		Refusal: TransferRefusal{Reason: ReasonWriteBackChanged, Location: location, Offset: -1},
	}
}

// changes lists the leaves the session added or changed; an object is
// descended, every other value is one leaf. A changed unreviewed setting is
// recorded in leftOut instead.
func (c *writeBackComparison) changes(keyPath []string, node *configdecode.TransferValue) [][]string {
	var changed [][]string
	for _, member := range node.Members {
		memberPath := append(slices.Clone(keyPath), member.Key)
		comparison, _ := c.baseline.Compare(memberPath, member.Value)
		if comparison == NodeEqual {
			continue
		}
		if holdsPath(c.walked.unreviewed, memberPath) ||
			unreviewedForSave(c.policy, memberPath, member.Value) {
			c.leftOut = append(c.leftOut, memberPath)
			continue
		}
		// Only an object has members.
		// A group the consent asks for is written whole, and a reviewed MCP
		// addition must survive patching as one group.
		if len(member.Value.Members) > 0 && !c.consentedWholeGroup(memberPath) {
			changed = append(changed, c.changes(memberPath, member.Value)...)
			continue
		}
		changed = append(changed, memberPath)
	}
	return changed
}

// consentedWholeGroup reports whether the consent at keyPath asks for the
// whole value the write saves as one change: a reviewed integration with no
// member a removal could name, or a compared group the session rewrote whole.
func (c *writeBackComparison) consentedWholeGroup(keyPath []string) bool {
	return slices.ContainsFunc(c.consents, func(consent consentAt) bool {
		return wholeGroupConsent(consent.consent.Kind) && slices.Equal(consent.path, keyPath)
	})
}

func wholeGroupConsent(kind ConsentKind) bool {
	return kind == ConsentMCP || kind == ConsentMCPCommand || kind == ConsentPlugin || kind == ConsentGroup
}
