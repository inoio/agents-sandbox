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
	// DeclaredEnvVars maps a declared secret's env-var name to the hosts its
	// declaration scopes.
	DeclaredEnvVars map[string][]string
	// HeaderScopes are the declarations limited to header fields.
	//exhaustruct:optional
	HeaderScopes map[string]envsecret.HeaderScope
	// LiteralPlaceholders names the declared secrets whose placeholder is
	// envsecret.PlaceholderFor(name).
	LiteralPlaceholders map[string]bool
}

// WriteBackResult is what the session changed, set only when nothing refused.
type WriteBackResult struct {
	// Effect is the session's merged effect with every accepted literal
	// credential replaced by its placeholder.
	Effect *configdecode.TransferDocument
	// Changes are the decoded paths of the values the session added or
	// changed, in effect order; a new object is reported by its leaves.
	Changes [][]string
	// RemovesSettings reports that the session removed a setting the baseline
	// held; a removal has no path left to list in Changes.
	RemovesSettings bool
	// Consents are the individual consents the changes need.
	Consents    []Consent
	Credentials []readback.Credential
	// References are the declared secrets the effect references at a
	// credential path, as the walk accepted them.
	References []CredentialReference
	Refusals   []UnitRefusal
	// consentPaths are the consents by the path each admits.
	consentPaths []consentAt
}

// ConsentsFor returns each consent whose admitted path holds a change or lies
// inside one.
func (r WriteBackResult) ConsentsFor(changes [][]string) []Consent {
	var consents []Consent
	for _, consentPath := range r.consentPaths {
		if consentPath.appliesTo(changes) && !slices.Contains(consents, consentPath.consent) {
			consents = append(consents, consentPath.consent)
		}
	}
	return consents
}

func (addition consentAt) appliesTo(changes [][]string) bool {
	return slices.ContainsFunc(changes, func(change []string) bool {
		return pathWithin(change, addition.path) || pathWithin(addition.path, change)
	})
}

// CurrentIntegrationConflicts names the configured paths that conflict with
// reviewed additions the write will make.
func (r WriteBackResult) CurrentIntegrationConflicts(
	changes [][]string,
	current ...*configdecode.TransferDocument,
) [][]string {
	var conflicts [][]string
	for _, addition := range r.consentPaths {
		if !addition.appliesTo(changes) {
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
	case ConsentMCP:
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
	case ConsentProvider, ConsentAPIKey:
	}
	return ""
}

// HasConfiguredIntegrations reports whether copying the document would carry
// an MCP configuration or plugin list with an entry, even an unchanged one.
func HasConfiguredIntegrations(document *configdecode.TransferDocument) bool {
	mcp := lookupMember(document, keyMCP)
	return mcp != nil && !EmptyMCP(mcp) ||
		configuredPluginList(document, keyPlugin) || configuredPluginList(document, keyPlugins)
}

func configuredPluginList(document *configdecode.TransferDocument, key string) bool {
	list := lookupMember(document, key)
	return list != nil && (list.Kind != configdecode.TransferArray || len(list.Elements) > 0)
}

// pathWithin reports whether keyPath equals prefix or lies below it.
func pathWithin(keyPath, prefix []string) bool {
	return len(prefix) <= len(keyPath) && slices.Equal(keyPath[:len(prefix)], prefix)
}

// WriteBack walks the session's unit through the strict boundary, merges it,
// and compares the effect with the baseline. A path the policy compares, or
// one the user tier authorized, must equal the baseline: an addition, change,
// removal, or reordering refuses unless the policy admits the addition with
// consent.
func WriteBack(req WriteBackRequest) WriteBackResult {
	walked, refusals := walkUnit(req)
	if len(refusals) > 0 {
		return refusedWriteBack(refusals)
	}
	original, refusal := mergeUnit(req.Policy, walked.originals())
	if refusal != nil {
		return refusedWriteBack([]UnitRefusal{*refusal})
	}
	if refusal := walked.residue(); refusal != nil {
		return refusedWriteBack([]UnitRefusal{*refusal})
	}
	// The installed members have the originals' shape, so their merge holds.
	installed, _ := mergeUnit(req.Policy, walked.installed())
	comparison := writeBackComparison{
		policy: req.Policy, baseline: req.Baseline, effect: original, walked: walked,
		file: walked.lastFile(), userPatterns: req.UserPatterns, held: req.Held, unnamed: 0, consents: nil,
	}
	comparison.collectConsents(nil, original.Root, installed)
	if refusals := comparison.integrity(); len(refusals) > 0 {
		return refusedWriteBack(refusals)
	}
	result := WriteBackResult{
		Effect: installed, Changes: comparison.changes(nil, original.Root),
		RemovesSettings: req.Baseline.lacksAny(original), Consents: nil,
		Credentials: walked.credentials, References: walked.references, Refusals: nil,
		consentPaths: comparison.consents,
	}
	for _, consent := range comparison.consents {
		if !slices.Contains(result.Consents, consent.consent) {
			result.Consents = append(result.Consents, consent.consent)
		}
	}
	return result
}

// refusedWriteBack is a write-back that changes nothing.
func refusedWriteBack(refusals []UnitRefusal) WriteBackResult {
	return WriteBackResult{
		Effect:          nil,
		Changes:         nil,
		RemovesSettings: false,
		Consents:        nil,
		Credentials:     nil,
		References:      nil,
		Refusals:        refusals,
		consentPaths:    nil,
	}
}

// walkedUnit is a unit whose copied members passed the strict boundary.
type walkedUnit struct {
	members     []walkedMember
	credentials []readback.Credential
	references  []CredentialReference
	approved    [][]string
}

type walkedMember struct {
	file   string
	result TransferResult
}

// walkUnit walks every copied member with the other members' documents in
// view, and checks the uncopied members hold no compared path.
func walkUnit(req WriteBackRequest) (walkedUnit, []UnitRefusal) {
	// Each walk sees every copied member that parses, its own included; one
	// that does not parse refuses on its own walk.
	var documents []*configdecode.TransferDocument
	for _, file := range req.Files {
		if !req.Policy.FileSupported(file.Path) {
			continue
		}
		format, _ := configdecode.FormatFor(file.Path)
		if document, err := configdecode.ParseTransfer(format, file.Content, readback.MaxHashedBytes); err == nil {
			documents = append(documents, document)
		}
	}
	var unit walkedUnit
	var refusals []UnitRefusal
	for _, file := range req.Files {
		if !req.Policy.FileSupported(file.Path) {
			if _, refusal := UnitEffect(req.Policy, []UnitFile{file}); refusal != nil {
				refusals = append(refusals, *refusal)
			}
			continue
		}
		result := Transfer(TransferRequest{
			Path: file.Path, Content: file.Content, Policy: req.Policy, Direction: TransferWriteBack,
			UserPatterns: req.UserPatterns, DeclaredEnvVars: req.DeclaredEnvVars, HeaderScopes: req.HeaderScopes,
			LiteralPlaceholders: req.LiteralPlaceholders, UnitDocuments: documents,
		})
		for _, refusal := range result.Refusals {
			refusals = append(refusals, UnitRefusal{File: file.Path, Refusal: refusal})
		}
		unit.members = append(unit.members, walkedMember{file: file.Path, result: result})
		unit.credentials = append(unit.credentials, result.Credentials...)
		unit.references = append(unit.references, result.References...)
		unit.approved = append(unit.approved, result.Approved...)
	}
	originals := unit.originals()
	documents = make([]*configdecode.TransferDocument, 0, len(originals))
	for _, original := range originals {
		documents = append(documents, original.document)
	}
	if index, split := SplitProviderMember(documents); split {
		refusals = append(
			refusals,
			UnitRefusal{File: originals[index].file, Refusal: FileRefusal(ReasonAmbiguousDocument)},
		)
	}
	return unit, refusals
}

func (unit walkedUnit) originals() []unitDocument {
	documents := make([]unitDocument, 0, len(unit.members))
	for _, member := range unit.members {
		documents = append(documents, unitDocument{file: member.file, document: member.result.Original})
	}
	return documents
}

func (unit walkedUnit) installed() []unitDocument {
	documents := make([]unitDocument, 0, len(unit.members))
	for _, member := range unit.members {
		documents = append(documents, unitDocument{file: member.file, document: member.result.Installed})
	}
	return documents
}

// lastFile names the unit's last copied member, which a unit-level refusal
// is reported against.
func (unit walkedUnit) lastFile() string {
	if len(unit.members) == 0 {
		return ""
	}
	return unit.members[len(unit.members)-1].file
}

// residue refuses the unit when a literal one member's walk replaced still
// appears in another member: each walk checks only its own document.
func (unit walkedUnit) residue() *UnitRefusal {
	for _, credential := range unit.credentials {
		for _, member := range unit.members {
			if DocumentContains(member.result.Installed, credential.Value) {
				return &UnitRefusal{File: member.file, Refusal: FileRefusal(ReasonExcludedPath)}
			}
		}
	}
	return nil
}

// writeBackComparison compares a candidate effect with the baseline.
type writeBackComparison struct {
	policy   WriteBackPolicy
	baseline EffectFingerprint
	effect   *configdecode.TransferDocument
	walked   walkedUnit
	file     string
	// userPatterns are the paths the user authorized, which must equal the
	// baseline like a compared path.
	userPatterns []keypattern.Pattern
	// held are the path digests the session must still hold (WriteBackRequest.Held).
	held []string
	// unnamed numbers the keys a refusal location cannot name.
	unnamed  int
	consents []consentAt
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
		Direction: TransferWriteBack, Document: installed, DeclaredEnvVars: nil, LiteralPlaceholders: nil,
		UnitDocuments: nil,
	}
	for _, member := range node.Members {
		memberPath := append(slices.Clone(keyPath), member.Key)
		if consent, ok := c.policy.Consent(
			memberPath,
			member.Value,
			context,
		); ok &&
			c.needsConsent(consent, memberPath, member.Value) {
			c.addConsent(memberPath, consent)
		}
		if member.Value.Kind == configdecode.TransferObject {
			c.collectConsents(memberPath, member.Value, installed)
		}
	}
}

// needsConsent distinguishes the first integration, a new key, and a new
// provider or target that changed to a provider outside the baseline.
func (c *writeBackComparison) needsConsent(consent Consent, keyPath []string, node *configdecode.TransferValue) bool {
	switch consent.Kind {
	case ConsentMCP, ConsentPlugin:
		// An explicit empty object or array permits the same first addition as
		// an absent field. No existing server or plugin is replaced.
		//exhaustruct:ignore // the empty value only needs a kind
		empty := &configdecode.TransferValue{Kind: node.Kind}
		comparison, _ := c.baseline.Compare(keyPath, empty)
		if comparison != NodeChanged {
			return true
		}
		if consent.Kind == ConsentMCP {
			comparison, _ = c.baseline.Compare(keyPath, emptyNativeMCP)
			return comparison == NodeEqual
		}
	case ConsentAPIKey:
		return !c.baseline.Holds(keyPath)
	case ConsentProvider:
		comparison, _ := c.baseline.Compare(keyPath, node)
		return comparison != NodeEqual && !c.baseline.Holds(c.policy.ProviderEntry(consent.Provider))
	}
	return false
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

// integrity refuses changes to compared or user-authorized paths unless
// the comparison admitted them with consent.
func (c *writeBackComparison) integrity() []UnitRefusal {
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
	if c.baseline.lacksFixed(present) || (!namedRemoval && lacksHeld(c.held, present)) {
		// A removed path has no name left to render.
		refusals = append(refusals, UnitRefusal{File: c.file, Refusal: FileRefusal(ReasonWriteBackChanged)})
	}
	return refusals
}

// comparedPaths compares each path the policy compares as a whole and
// descends only through paths it does not compare.
func (c *writeBackComparison) comparedPaths(keyPath []string, node *configdecode.TransferValue) []UnitRefusal {
	var refusals []UnitRefusal
	for _, member := range node.Members {
		memberPath := append(slices.Clone(keyPath), member.Key)
		if c.policy.Compare(memberPath) == CompareNone {
			if member.Value.Kind == configdecode.TransferObject {
				refusals = append(refusals, c.comparedPaths(memberPath, member.Value)...)
			}
			continue
		}
		comparison, _ := c.baseline.Compare(memberPath, member.Value)
		if comparison == NodeChanged && !c.consentedIntegration(memberPath) ||
			comparison == NodeAbsent && !c.consented(memberPath) {
			refusals = append(refusals, c.refusal(memberPath))
		}
	}
	return refusals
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

// refusal is a writeback-changed refusal located at keyPath, naming only the
// segments the policy names.
func (c *writeBackComparison) refusal(keyPath []string) UnitRefusal {
	location := make([]string, 0, len(keyPath))
	for index, segment := range keyPath {
		if c.policy.StaticSegment(keyPath[:index+1]) || shownSegment(c.policy, keyPath[:index+1]) {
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
// descended, every other value is one leaf.
func (c *writeBackComparison) changes(keyPath []string, node *configdecode.TransferValue) [][]string {
	var changed [][]string
	for _, member := range node.Members {
		memberPath := append(slices.Clone(keyPath), member.Key)
		comparison, _ := c.baseline.Compare(memberPath, member.Value)
		if comparison == NodeEqual {
			continue
		}
		// Only an object has members.
		// A reviewed MCP addition must survive patching as one group.
		if len(member.Value.Members) > 0 && !c.consentedIntegration(memberPath) {
			changed = append(changed, c.changes(memberPath, member.Value)...)
			continue
		}
		changed = append(changed, memberPath)
	}
	return changed
}

func (c *writeBackComparison) consentedIntegration(keyPath []string) bool {
	return slices.ContainsFunc(c.consents, func(consent consentAt) bool {
		return (consent.consent.Kind == ConsentMCP || consent.consent.Kind == ConsentPlugin) &&
			slices.Equal(consent.path, keyPath)
	})
}
