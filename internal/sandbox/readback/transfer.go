package readback

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/modelsdev"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
)

// Direction selects the seed or the write-back wording and, for a policy, the
// decision context.
type Direction int

const (
	TransferSeed Direction = iota
	TransferWriteBack
)

// Disposition is a policy's verdict for one decoded path.
type Disposition int

const (
	Allow Disposition = iota
	Refuse
	Unreviewed
	StaticCredential
	AuthorizedReference
)

// Decision is the policy's answer for one path. Reason is set only for Refuse.
type Decision struct {
	Disposition Disposition
	Reason      TransferRefusalReason
}

// PolicyContext carries the document and direction a policy may consult, plus
// the env-var declarations that scope a reference.
type PolicyContext struct {
	Direction       Direction
	Document        *configdecode.TransferDocument
	DeclaredEnvVars map[string][]string
}

// CompareMode names how a write-back compares a path against the baseline.
type CompareMode int

const (
	CompareNone CompareMode = iota
	CompareExact
	CompareOrderedGroup
)

// ConsentKind names the individual consent a write-back needs.
type ConsentKind int

const (
	ConsentProvider ConsentKind = iota
	ConsentAPIKey
)

// Consent is one write-back approval the policy names for a path.
type Consent struct {
	Kind     ConsentKind
	Provider string
	Host     string
	EnvVar   string
}

// TransferPolicy is the reviewed, per-harness authorization table.
type TransferPolicy interface {
	Name() string
	Revision() string
	FileSupported(path string) bool
	DecidesContainer(path []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision
	Decides(path []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision
	Compare(path []string) CompareMode
	Consent(path []string, node *configdecode.TransferValue) (Consent, bool)
	SpellingPairs() [][2]string
	// StaticSegment reports whether path's final segment is a name the policy
	// itself defines, so a diagnostic may render it literally. A segment the
	// candidate controls — a provider, model, MCP server, or agent id, a
	// permission resource, or a plugin selector — is never static.
	StaticSegment(path []string) bool
}

// TransferRequest is one file to walk.
type TransferRequest struct {
	Path            string
	Content         []byte
	Agent           string
	Direction       Direction
	UserPatterns    []keypattern.Pattern
	DeclaredEnvVars map[string][]string
	// AllCredentials is the known-credential set every caller supplies, so a
	// member key equal to a credential value classified elsewhere can be
	// refused. Task 5 consumes it.
	AllCredentials []Credential
	// InspectUnitMember parses a policy-unsupported merged-unit member, runs
	// the policy over it, and never seeds it. A fixed-group path refuses the
	// unit as unit-member-fixed. Content is nil.
	InspectUnitMember bool
}

// TransferRefusal is one value-free refusal. Location is the rendered path the
// diagnostics show (an unnamed segment is <key N>); Path is the decoded key path
// the declare offer needs, and is empty when the refusal names no document path.
type TransferRefusal struct {
	Reason   TransferRefusalReason
	Location []string
	Path     []string
}

// CredentialReference is a declared, host-scope-checked reference the walker
// accepted at a credential path.
type CredentialReference struct {
	Path     []string
	Provider string
	EnvVar   string
	Hosts    []string
}

// TransferResult is the walk's outcome.
type TransferResult struct {
	Content []byte
	// Original is the parsed document before any credential replacement.
	Original *configdecode.TransferDocument
	// Credentials and References are the candidate bindings Task 5 fills.
	Credentials  []Credential
	References   []CredentialReference
	Dependencies []string
	Refusals     []TransferRefusal
	// Approved holds the rendered locations the user tier admitted in place of
	// an unsupported-path refusal. It never holds an excluded-path or
	// credential-* location.
	Approved [][]string
	// Automatic is false when the harness has no reviewed policy: the walk ran
	// tier-only, so only user-declared paths could be authorized.
	Automatic bool
}

// ReferenceForm names the reference forms referenceName recognizes.
// ReferenceUnterminated marks an opener with no closing brace.
type ReferenceForm int

const (
	ReferenceNone ReferenceForm = iota
	ReferencePlaceholder
	ReferenceEnv
	ReferenceFile
	ReferenceUnterminated
)

// transferReference is one reference occurrence inside a decoded string.
type transferReference struct {
	Form       ReferenceForm
	Name       string
	Terminated bool
}

type transferReferenceOpener struct {
	prefix string
	form   ReferenceForm
}

var transferReferenceOpeners = [...]transferReferenceOpener{
	{prefix: "${", form: ReferencePlaceholder},
	{prefix: "{env:", form: ReferenceEnv},
	{prefix: "{file:", form: ReferenceFile},
}

// referencesIn returns every reference occurrence in value, not only the first
// one: ${...}, {env:...}, {file:...}, and an unterminated opener anywhere inside
// an ordinary string. An unterminated opener ends the scan because there is no
// closing brace to resume after.
func referencesIn(value string) []transferReference {
	var references []transferReference
	remaining := value
	for {
		index, opener, ok := earliestTransferReferenceOpener(remaining)
		if !ok {
			return references
		}
		rest := remaining[index+len(opener.prefix):]
		name, after, terminated := strings.Cut(rest, "}")
		if !terminated {
			references = append(references, transferReference{
				Form:       opener.form,
				Name:       rest,
				Terminated: false,
			})
			return references
		}
		references = append(references, transferReference{
			Form:       opener.form,
			Name:       name,
			Terminated: true,
		})
		remaining = after
	}
}

func earliestTransferReferenceOpener(value string) (int, transferReferenceOpener, bool) {
	bestIndex := -1
	best := transferReferenceOpener{prefix: "", form: ReferenceNone}
	for _, candidate := range transferReferenceOpeners {
		index := strings.Index(value, candidate.prefix)
		if index < 0 || (bestIndex >= 0 && index >= bestIndex) {
			continue
		}
		bestIndex = index
		best = candidate
	}
	return bestIndex, best, bestIndex >= 0
}

// referenceName reports the first reference form and name when value contains a
// reference anywhere inside the string. An unterminated opener reports
// ReferenceUnterminated; callers that need every occurrence use referencesIn.
func referenceName(value string) (ReferenceForm, string, bool) {
	references := referencesIn(value)
	if len(references) == 0 {
		return ReferenceNone, "", false
	}
	first := references[0]
	if !first.Terminated {
		return ReferenceUnterminated, first.Name, true
	}
	return first.Form, first.Name, true
}

// spellingConflictDetector is a policy's own v1/v2 ambiguity scan. The pairs are
// only ambiguous where the policy allows both spellings, so the policy decides
// which structural parents to inspect. SpellingHolders names the decoded paths
// of the conflicting pair a document actually holds, v2 first, so a unit pass
// can attribute the conflict to the member that holds one of them.
type spellingConflictDetector interface {
	SpellingConflict(document *configdecode.TransferDocument) bool
	SpellingHolders(document *configdecode.TransferDocument) [][]string
}

// SpellingUnitDocument is one merged-unit member's parsed document and its
// path, in the order the harness merges them.
type SpellingUnitDocument struct {
	Path     string
	Document *configdecode.TransferDocument
}

// SpellingConflictAcross merges a unit's documents the way the harness reads
// them and reports whether the merged unit holds both spellings of one policy
// pair at a structural parent. It returns the path of the member that holds one
// of the conflicting spellings — the last merged member holding the v2 spelling
// when one does — and whether a conflict was found; a member that holds neither
// spelling is never named. A policy without a structural scan has no cross-file
// conflicts.
func SpellingConflictAcross(policy TransferPolicy, documents []SpellingUnitDocument) (string, bool) {
	detector, ok := policy.(spellingConflictDetector)
	if !ok {
		return "", false
	}
	merged := mergeUnitDocuments(documents)
	if merged == nil || !detector.SpellingConflict(merged) {
		return "", false
	}
	for _, held := range detector.SpellingHolders(merged) {
		if path, found := lastDocumentHolding(documents, held); found {
			return path, true
		}
	}
	return "", false
}

// lastDocumentHolding returns the path of the last document that holds the
// decoded path held.
func lastDocumentHolding(documents []SpellingUnitDocument, held []string) (string, bool) {
	path, found := "", false
	for _, document := range documents {
		if document.Document == nil || !transferPathExists(document.Document.Root, held) {
			continue
		}
		path, found = document.Path, true
	}
	return path, found
}

// transferPathExists reports whether node holds the dotted decoded path.
func transferPathExists(node *configdecode.TransferValue, held []string) bool {
	current := node
	for _, segment := range held {
		current = transferMemberValue(current, segment)
		if current == nil {
			return false
		}
	}
	return current != nil
}

// mergeUnitDocuments folds the members into one document, unioning objects and
// letting a later member replace a non-object value. Member order is not
// significant to the structural scan.
func mergeUnitDocuments(documents []SpellingUnitDocument) *configdecode.TransferDocument {
	var merged *configdecode.TransferDocument
	for _, document := range documents {
		if document.Document == nil || document.Document.Root == nil {
			continue
		}
		if merged == nil {
			merged = &configdecode.TransferDocument{
				Format: document.Document.Format,
				Root:   copyTransferValue(document.Document.Root),
			}
			continue
		}
		mergeTransferObject(merged.Root, document.Document.Root)
	}
	return merged
}

// mergeTransferObject adds source's members to target, recursing into an object
// both sides hold and replacing a non-object member with source's value.
func mergeTransferObject(target, source *configdecode.TransferValue) {
	if target == nil || source == nil ||
		target.Kind != configdecode.TransferObject || source.Kind != configdecode.TransferObject {
		return
	}
	for _, sourceMember := range source.Members {
		existing := transferMemberValue(target, sourceMember.Key)
		if existing != nil && sourceMember.Value != nil &&
			existing.Kind == configdecode.TransferObject &&
			sourceMember.Value.Kind == configdecode.TransferObject {
			mergeTransferObject(existing, sourceMember.Value)
			continue
		}
		if existing != nil {
			if sourceMember.Value == nil {
				continue
			}
			*existing = *copyTransferValue(sourceMember.Value)
			continue
		}
		target.Members = append(target.Members, configdecode.TransferMember{
			Key:       sourceMember.Key,
			KeyOffset: sourceMember.KeyOffset,
			Value:     copyTransferValue(sourceMember.Value),
		})
	}
}

// transferMemberValue returns the value an object holds for key, or nil.
func transferMemberValue(object *configdecode.TransferValue, key string) *configdecode.TransferValue {
	if object == nil || object.Kind != configdecode.TransferObject {
		return nil
	}
	for _, member := range object.Members {
		if member.Key == key {
			return member.Value
		}
	}
	return nil
}

// transferPolicyFactories is where each reviewed harness policy registers.
// Task 4 adds the opencode2 entry; a harness with no entry runs tier-only.
var transferPolicyFactories = map[string]func() TransferPolicy{
	"opencode2": opencode2TransferPolicy,
}

// PolicyFor returns the reviewed policy for agentName, if one is registered.
func PolicyFor(agentName string) (TransferPolicy, bool) {
	factory, ok := transferPolicyFactories[agentName]
	if !ok {
		return nil, false
	}
	return factory(), true
}

// policyLookup is the package seam a test replaces to drive a fixture policy.
// A mutex keeps the swap race-free even though other tests in this package call
// t.Parallel; the transfer tests themselves do not run in parallel, so a swap
// cannot leak into one of them logically.
var (
	policyLookupMu sync.RWMutex
	policyLookup   = PolicyFor
)

func resolveTransferPolicy(agentName string) (TransferPolicy, bool) {
	policyLookupMu.RLock()
	lookup := policyLookup
	policyLookupMu.RUnlock()
	return lookup(agentName)
}

// swapPolicyLookup installs lookup and returns a function restoring the
// previous seam. It is the test-only seam used by transferWithPolicy.
func swapPolicyLookup(lookup func(string) (TransferPolicy, bool)) func() {
	policyLookupMu.Lock()
	previous := policyLookup
	policyLookup = lookup
	policyLookupMu.Unlock()
	return func() {
		policyLookupMu.Lock()
		policyLookup = previous
		policyLookupMu.Unlock()
	}
}

// Transfer walks one file against the harness policy and the user path tier.
// It collects every refusal, applies the tier during the walk, and encodes the
// result only when nothing refused.
func Transfer(request TransferRequest) TransferResult {
	policy, hasPolicy := resolveTransferPolicy(request.Agent)
	result := TransferResult{ //nolint:exhaustruct_v5 // the zero values are the empty result
		Automatic: hasPolicy,
	}

	format, formatOK := configdecode.FormatFor(request.Path)
	if !formatOK {
		return refuseTransfer(result, ReasonUnsupportedFormat)
	}
	if hasPolicy && !request.InspectUnitMember && !policy.FileSupported(request.Path) {
		return refuseTransfer(result, ReasonUnsupportedFile)
	}

	document, err := configdecode.ParseTransfer(format, request.Content, MaxHashedBytes)
	if err != nil {
		return refuseTransfer(result, transferParseReason(err))
	}
	result.Original = copyTransferDocument(document)

	if hasPolicy {
		if detector, ok := policy.(spellingConflictDetector); ok && detector.SpellingConflict(document) {
			return refuseTransfer(result, ReasonAmbiguousDocument)
		}
	}

	walker := transferWalker{ //nolint:exhaustruct_v5 // the derived record maps start empty
		request:   request,
		policy:    policy,
		hasPolicy: hasPolicy,
		ctx: &PolicyContext{
			Direction:       request.Direction,
			Document:        document,
			DeclaredEnvVars: request.DeclaredEnvVars,
		},
		inspect:           request.InspectUnitMember,
		credentialsByPath: map[string]Credential{},
		credentialValues:  map[string]struct{}{},
		referenceKeys:     map[string]struct{}{},
	}
	walker.collectStaticCredentialValues(document.Root)
	walker.walkRoot(document.Root)

	result.Refusals = walker.refusals
	result.Approved = walker.approved
	result.Credentials = walker.credentials
	result.References = walker.references
	if request.InspectUnitMember || len(result.Refusals) > 0 {
		return result
	}
	result.Dependencies = transferDependencies(document.Root)
	encoded, err := configdecode.Encode(document)
	if err != nil {
		result.Refusals = append(result.Refusals, TransferRefusal{
			Reason:   transferParseReason(err),
			Location: nil,
			Path:     nil,
		})
		return result
	}
	result.Content = encoded
	return result
}

func refuseTransfer(result TransferResult, reason TransferRefusalReason) TransferResult {
	result.Refusals = []TransferRefusal{{Reason: reason, Location: nil, Path: nil}}
	return result
}

// copyTransferDocument deep-copies a parsed document so TransferResult.Original
// stays the pre-replacement tree: the walker mutates the parsed tree in place,
// and Original must not alias it. Member order, tags, and offsets are preserved
// so the copy is indistinguishable from the parse.
func copyTransferDocument(document *configdecode.TransferDocument) *configdecode.TransferDocument {
	if document == nil {
		return nil
	}
	return &configdecode.TransferDocument{
		Format: document.Format,
		Root:   copyTransferValue(document.Root),
	}
}

func copyTransferValue(node *configdecode.TransferValue) *configdecode.TransferValue {
	if node == nil {
		return nil
	}
	copied := &configdecode.TransferValue{
		Kind:     node.Kind,
		Scalar:   node.Scalar,
		Tag:      node.Tag,
		Members:  nil,
		Elements: nil,
		Offset:   node.Offset,
	}
	if node.Kind == configdecode.TransferObject {
		copied.Members = make([]configdecode.TransferMember, len(node.Members))
		for index, member := range node.Members {
			copied.Members[index] = configdecode.TransferMember{
				Key:       member.Key,
				KeyOffset: member.KeyOffset,
				Value:     copyTransferValue(member.Value),
			}
		}
	}
	if node.Kind == configdecode.TransferArray {
		copied.Elements = make([]*configdecode.TransferValue, len(node.Elements))
		for index, element := range node.Elements {
			copied.Elements[index] = copyTransferValue(element)
		}
	}
	return copied
}

// transferParseReason maps the parser's four reason codes onto the walker's
// reason space without colliding the two types.
func transferParseReason(err error) TransferRefusalReason {
	var parseError *configdecode.TransferError
	if !errors.As(err, &parseError) {
		return ReasonInvalidSyntax
	}
	switch parseError.Reason {
	case configdecode.TransferInvalidSyntax:
		return ReasonInvalidSyntax
	case configdecode.TransferAmbiguousDocument:
		return ReasonAmbiguousDocument
	case configdecode.TransferLimitExceeded:
		return ReasonLimitExceeded
	case configdecode.TransferUnsupportedFormat:
		return ReasonUnsupportedFormat
	default:
		return ReasonInvalidSyntax
	}
}

type transferWalker struct {
	request   TransferRequest
	policy    TransferPolicy
	hasPolicy bool
	ctx       *PolicyContext
	inspect   bool

	refusals    []TransferRefusal
	approved    [][]string
	credentials []Credential
	references  []CredentialReference
	keyCounter  int

	// credentialsByPath coalesces the decisions for one path; credentialValues
	// is every literal they replace, so a member key equal to one is refused;
	// referenceKeys dedupes the bindings by name, provider, and host scope.
	credentialsByPath map[string]Credential
	credentialValues  map[string]struct{}
	referenceKeys     map[string]struct{}
}

func (w *transferWalker) walkRoot(root *configdecode.TransferValue) {
	if root.Kind == configdecode.TransferObject || root.Kind == configdecode.TransferArray {
		w.walkContainer(root, nil, nil, "")
		return
	}
	if w.refuseScalarRoot(root) {
		return
	}
	if root.Kind == configdecode.TransferString && w.credentialValueLeaks(root.Scalar) {
		w.refuse(ReasonCredentialUnclassified, nil, nil)
		return
	}
	decision := w.decide(nil, root)
	if decision.Disposition == StaticCredential {
		w.refuse(ReasonCredentialUnclassified, nil, nil)
		return
	}
	if decision.Disposition == Refuse || decision.Disposition == Unreviewed {
		w.refuse(ReasonUnsupportedPath, nil, nil)
	}
}

// refuseScalarRoot applies the reference and shape rules to a non-container
// root, which has no member key to carry them. A reference-shaped or
// credential-shaped scalar root is refused value-free rather than walked past.
func (w *transferWalker) refuseScalarRoot(root *configdecode.TransferValue) bool {
	if root.Kind == configdecode.TransferString && len(referencesIn(root.Scalar)) > 0 {
		w.refuse(ReasonUnauthorizedReference, nil, nil)
		return true
	}
	if transferMemberLeaksSecret("", root, "") {
		w.refuse(ReasonExcludedPath, nil, nil)
		return true
	}
	return false
}

func (w *transferWalker) walkContainer(
	node *configdecode.TransferValue,
	path, renderedPath []string,
	table string,
) {
	if node.Kind == configdecode.TransferObject {
		for _, member := range node.Members {
			childPath := appendTransferPath(path, member.Key)
			decision := w.decide(childPath, member.Value)
			childRendered := appendTransferPath(renderedPath, w.renderSegment(childPath, member.Key))
			w.visitMember(member.Key, member.Value, childPath, childRendered, decision, table)
		}
		return
	}
	for index, element := range node.Elements {
		childPath := appendTransferPath(path, strconv.Itoa(index))
		decision := w.decide(childPath, element)
		childRendered := appendTransferPath(renderedPath, strconv.Itoa(index))
		w.visitMember(strconv.Itoa(index), element, childPath, childRendered, decision, table)
	}
}

// renderSegment keeps a segment the policy names statically and renders every
// other segment as <key N>, numbered in document order across the whole
// document. A named segment is sanitized as a backstop, so a control byte never
// reaches the output even when a policy calls it static.
func (w *transferWalker) renderSegment(path []string, key string) string {
	if w.hasPolicy && w.policy.StaticSegment(path) {
		return sanitizeRenderedSegment(key)
	}
	w.keyCounter++
	return fmt.Sprintf("<key %d>", w.keyCounter)
}

// sanitizeRenderedSegment replaces every control character with the Unicode
// replacement character. A diagnostic must never carry bytes that a terminal
// would interpret as an escape sequence.
func sanitizeRenderedSegment(segment string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return '\uFFFD'
		}
		return r
	}, segment)
}

func (w *transferWalker) visitMember(
	key string,
	node *configdecode.TransferValue,
	path, renderedPath []string,
	decision Decision,
	table string,
) {
	if w.inspect && w.hasPolicy && w.policy.Compare(path) != CompareNone {
		w.refuse(ReasonUnitMemberFixed, path, renderedPath)
		return
	}
	if !w.memberKeyAllowed(key, decision, path, renderedPath) {
		return
	}
	if node.Kind == configdecode.TransferString && w.stringValueHandled(node, decision, path, renderedPath) {
		return
	}
	// A known credential value may survive only at the leaf it replaced: every
	// other value leaf holding it refuses, because replacing it document-wide
	// would rewrite settings the policy did not classify as credentials. The
	// check precedes the shape rules, so an equal value refuses as an
	// unclassified credential whatever shape it has. The replaced leaf is the
	// one survivor, and it is exempt here rather than skipped because its own
	// replacement runs below.
	if node.Kind == configdecode.TransferString && w.credentialValueLeaks(node.Scalar) &&
		decision.Disposition != StaticCredential {
		w.refuse(ReasonCredentialUnclassified, path, renderedPath)
		return
	}
	// The shape rules run on every value leaf before the tier sees it, so an
	// unmatched or policy-refused path cannot hide a recognizable credential.
	if !w.shapeAllows(key, node, decision, table, path, renderedPath) {
		return
	}
	if decision.Disposition == StaticCredential {
		w.replaceStaticCredential(node, path, renderedPath)
		return
	}
	isContainer := node.Kind == configdecode.TransferObject || node.Kind == configdecode.TransferArray
	admittedByTier, ok := w.tierAdmits(decision, path, renderedPath, isContainer)
	if !ok {
		if isContainer {
			w.walkSubtreeShapeOnly(node, path, renderedPath, table)
		}
		return
	}
	if admittedByTier {
		w.approved = append(w.approved, append([]string(nil), renderedPath...))
	}
	if !isContainer {
		return
	}
	childTable := table
	if node.Kind == configdecode.TransferObject && transferTableNamesKey(key) {
		childTable = key
	}
	w.walkContainer(node, path, renderedPath, childTable)
}

// walkSubtreeShapeOnly checks the shape rules under a container that was not
// authorized. It never applies the tier and never records an approval.
func (w *transferWalker) walkSubtreeShapeOnly(
	node *configdecode.TransferValue,
	path, renderedPath []string,
	table string,
) {
	if node.Kind == configdecode.TransferObject {
		for _, member := range node.Members {
			childPath := appendTransferPath(path, member.Key)
			decision := w.decide(childPath, member.Value)
			childRendered := appendTransferPath(renderedPath, w.renderSegment(childPath, member.Key))
			if !w.memberKeyAllowed(member.Key, decision, childPath, childRendered) {
				continue
			}
			if !w.shapeAllows(member.Key, member.Value, decision, table, childPath, childRendered) {
				continue
			}
			childTable := table
			if member.Value.Kind == configdecode.TransferObject && transferTableNamesKey(member.Key) {
				childTable = member.Key
			}
			w.walkSubtreeShapeOnly(member.Value, childPath, childRendered, childTable)
		}
		return
	}
	for index, element := range node.Elements {
		childPath := appendTransferPath(path, strconv.Itoa(index))
		decision := w.decide(childPath, element)
		childRendered := appendTransferPath(renderedPath, strconv.Itoa(index))
		if !w.shapeAllows(strconv.Itoa(index), element, decision, table, childPath, childRendered) {
			continue
		}
		w.walkSubtreeShapeOnly(element, childPath, childRendered, table)
	}
}

// memberKeyAllowed checks a member key for a known credential value and, when
// the policy does not name the key as a credential path, for a reference and a
// secret shape. The known-credential check runs on every key, policy-named
// included, because a key is identity and cannot be replaced.
func (w *transferWalker) memberKeyAllowed(key string, decision Decision, path, renderedPath []string) bool {
	if w.knownCredentialValue(key) {
		w.refuse(ReasonCredentialUnclassified, path, renderedPath)
		return false
	}
	if decision.Disposition == StaticCredential || decision.Disposition == AuthorizedReference {
		return true
	}
	if _, _, isReference := referenceName(key); isReference {
		w.refuse(ReasonUnauthorizedReference, path, renderedPath)
		return false
	}
	if looksLikeSecretShapedKey(key) {
		w.refuse(ReasonExcludedPath, path, renderedPath)
		return false
	}
	return true
}

// knownCredentialValue reports whether a member key's decoded text equals a
// known credential value. A key is identity, not a replaceable location, so it
// is refused instead of being rewritten. The set is the caller-supplied one
// plus every literal this walk replaces, collected before the walk so a key
// visited before its credential still refuses.
func (w *transferWalker) knownCredentialValue(key string) bool {
	if key == "" {
		return false
	}
	return w.credentialValueLeaks(key)
}

// credentialValueLeaks reports whether value equals a known credential value:
// one this walk replaces, or one the caller supplied through AllCredentials.
// The empty value is never a credential match.
func (w *transferWalker) credentialValueLeaks(value string) bool {
	if value == "" {
		return false
	}
	if _, known := w.credentialValues[value]; known {
		return true
	}
	for _, credential := range w.request.AllCredentials {
		if credential.Value != "" && credential.Value == value {
			return true
		}
	}
	return false
}

// stringValueHandled applies the reference rules to a string leaf. It reports
// true when the leaf is terminal: refused, or accepted as an authorized
// reference. Every occurrence is validated, not only the first.
func (w *transferWalker) stringValueHandled(
	node *configdecode.TransferValue,
	decision Decision,
	path, renderedPath []string,
) bool {
	references := referencesIn(node.Scalar)
	if len(references) == 0 {
		return false
	}
	if decision.Disposition != AuthorizedReference {
		w.refuse(ReasonUnauthorizedReference, path, renderedPath)
		return true
	}
	w.acceptReferences(references, path, renderedPath)
	return true
}

// tierAdmits applies the user path tier to an Unreviewed path. It reports
// whether the entry was admitted by a pattern and whether the walk continues.
func (w *transferWalker) tierAdmits(
	decision Decision,
	path, renderedPath []string,
	isContainer bool,
) (bool, bool) {
	switch decision.Disposition { //nolint:exhaustive // the other dispositions continue unmodified below
	case Refuse:
		w.refuse(transferDecisionReason(decision), path, renderedPath)
		return false, false
	case Unreviewed:
		if w.inspect {
			if isContainer {
				return false, true
			}
			w.refuse(ReasonUnsupportedPath, path, renderedPath)
			return false, false
		}
		if !w.patternMatches(path) {
			w.refuse(ReasonUnsupportedPath, path, renderedPath)
			return false, false
		}
		return true, true
	}
	return false, true
}

func transferDecisionReason(decision Decision) TransferRefusalReason {
	if decision.Reason != "" {
		return decision.Reason
	}
	return ReasonUnsupportedPath
}

// collectStaticCredentialValues records every literal a StaticCredential
// decision will replace, before the walk visits any member key. A key that
// spells one of these values is then refused as a key even when it appears
// before its credential in document order. A literal the replacement will not
// happen for is not a known credential: the walk refuses its leaf instead, and
// the same text elsewhere is not a second, spurious leak.
func (w *transferWalker) collectStaticCredentialValues(root *configdecode.TransferValue) {
	var walk func(node *configdecode.TransferValue, path []string)
	walk = func(node *configdecode.TransferValue, path []string) {
		switch node.Kind {
		case configdecode.TransferObject:
			for _, member := range node.Members {
				childPath := appendTransferPath(path, member.Key)
				w.collectStaticCredentialValue(childPath, member.Value)
				walk(member.Value, childPath)
			}
		case configdecode.TransferArray:
			for index, element := range node.Elements {
				childPath := appendTransferPath(path, strconv.Itoa(index))
				w.collectStaticCredentialValue(childPath, element)
				walk(element, childPath)
			}
		case configdecode.TransferString, configdecode.TransferNumber,
			configdecode.TransferBool, configdecode.TransferNull:
		}
	}
	walk(root, nil)
}

func (w *transferWalker) collectStaticCredentialValue(path []string, node *configdecode.TransferValue) {
	if node.Kind != configdecode.TransferString || w.decide(path, node).Disposition != StaticCredential {
		return
	}
	if _, _, replaceable := w.staticCredentialScope(path, node); !replaceable {
		return
	}
	w.credentialValues[node.Scalar] = struct{}{}
}

// staticCredentialScope resolves what must hold for a StaticCredential leaf at
// path to be replaced: the provider whose env var names the secret and the
// endpoint hosts that scope it. It reports false when the leaf is not a string,
// names no provider, or its provider's endpoint resolves to no host; the walk
// then refuses the leaf as unclassified.
func (w *transferWalker) staticCredentialScope(
	path []string,
	node *configdecode.TransferValue,
) (string, []string, bool) {
	if node.Kind != configdecode.TransferString {
		return "", nil, false
	}
	provider := transferProviderID(path)
	if provider == "" {
		return "", nil, false
	}
	hosts := hostsForProvider(w.documentProviderEntry(provider), provider, modelsdev.Pin())
	if len(hosts) == 0 {
		return "", nil, false
	}
	return provider, hosts, true
}

// replaceStaticCredential turns a StaticCredential leaf into its env-var
// placeholder, records the credential, and refuses a leaf it cannot scope: a
// non-string value, a path outside a provider, or a provider whose endpoint no
// baseURL or catalogue entry resolves. The literal is replaced in place, so
// member order survives.
func (w *transferWalker) replaceStaticCredential(
	node *configdecode.TransferValue,
	path, renderedPath []string,
) {
	provider, hosts, replaceable := w.staticCredentialScope(path, node)
	if !replaceable {
		w.refuse(ReasonCredentialUnclassified, path, renderedPath)
		return
	}

	credential := credentialForNode(path, node, provider, hosts)
	credential.Source = w.request.Path
	placeholder := envsecret.PlaceholderFor(credential.EnvVar)
	if !replaceTransferNode(w.ctx.Document.Root, path, placeholder) {
		w.refuse(ReasonCredentialUnclassified, path, renderedPath)
		return
	}
	w.recordCredential(credential, renderedPath)
}

// recordCredential coalesces a repeated decision for one path and refuses a
// second, different record for it: two identities cannot share a location.
func (w *transferWalker) recordCredential(credential Credential, renderedPath []string) {
	key := credentialPathKey(credential.Path)
	if existing, recorded := w.credentialsByPath[key]; recorded {
		if !equalCredentials(existing, credential) {
			w.refuse(ReasonCredentialConflict, credential.Path, renderedPath)
		}
		return
	}
	w.credentialsByPath[key] = credential
	w.credentials = append(w.credentials, credential)
}

// documentProviderEntry returns the provider entry the document declares, which
// carries the baseURL its credential is scoped by.
func (w *transferWalker) documentProviderEntry(provider string) *configdecode.TransferValue {
	if provider == "" || w.ctx == nil || w.ctx.Document == nil {
		return nil
	}
	providers := transferObjectMember(w.ctx.Document.Root, "provider")
	return transferObjectMember(providers, provider)
}

// acceptReferences validates every reference occurrence at an
// AuthorizedReference path. A file reference or an unterminated opener is never
// authorized; an env reference needs its declaration, and that declaration's
// hosts must cover the provider endpoint the reference travels to. Each
// accepted occurrence is recorded once per provider and host scope as the
// binding the write-back consent names.
func (w *transferWalker) acceptReferences(
	references []transferReference,
	path, renderedPath []string,
) {
	provider := transferProviderID(path)
	providerHosts := hostsForProvider(w.documentProviderEntry(provider), provider, modelsdev.Pin())
	for _, reference := range references {
		if !reference.Terminated || reference.Form == ReferenceFile ||
			reference.Form == ReferenceNone || reference.Name == "" {
			w.refuse(ReasonUnauthorizedReference, path, renderedPath)
			continue
		}
		hosts, declared := w.request.DeclaredEnvVars[reference.Name]
		if !declared {
			w.refuse(ReasonUnauthorizedReference, path, renderedPath)
			continue
		}
		if len(providerHosts) == 0 {
			w.refuse(ReasonCredentialUnclassified, path, renderedPath)
			continue
		}
		if !hostScopeCovers(hosts, providerHosts) {
			w.refuse(w.referenceScopeRefusal(), path, renderedPath)
			continue
		}
		w.addReference(CredentialReference{
			Path:     append([]string(nil), path...),
			Provider: normalizeToken(provider),
			EnvVar:   reference.Name,
			Hosts:    append([]string(nil), hosts...),
		})
	}
}

// referenceScopeRefusal is D6a's direction-aware reason for a declaration whose
// host scope does not cover the provider endpoint: on the seed it is a
// credential conflict, on the write-back it is a change to a fixed setting.
func (w *transferWalker) referenceScopeRefusal() TransferRefusalReason {
	if w.request.Direction == TransferWriteBack {
		return ReasonWriteBackChanged
	}
	return ReasonCredentialConflict
}

// addReference records one candidate binding, deduplicated by name, provider,
// and host scope so two occurrences of one binding do not duplicate it.
func (w *transferWalker) addReference(reference CredentialReference) {
	key := referenceKey(reference)
	if _, duplicate := w.referenceKeys[key]; duplicate {
		return
	}
	w.referenceKeys[key] = struct{}{}
	w.references = append(w.references, reference)
}

func transferProviderID(path []string) string {
	if len(path) >= 2 && path[0] == "provider" {
		return path[1]
	}
	return ""
}

// shapeAllows applies the shared secret-shape rules before any authorization.
// A value leaf the policy classifies as StaticCredential is exempt: Task 5
// replaces that leaf, so a credential-shaped literal there must reach the
// replacement. An AuthorizedReference string is handled as a reference before
// this runs; a non-string there is still shape-checked.
func (w *transferWalker) shapeAllows(
	key string,
	node *configdecode.TransferValue,
	decision Decision,
	table string,
	path, renderedPath []string,
) bool {
	if decision.Disposition == StaticCredential {
		return true
	}
	if node.Kind == configdecode.TransferObject {
		if transferTableNamesKey(key) && tableLeaksValue(key, transferValueAny(node)) {
			w.refuse(ReasonExcludedPath, path, renderedPath)
			return false
		}
		// The {name,value} list form is an env entry whose value the env-table
		// rule judges; its container carries the entry, so the rule must run
		// here as well as inside an env table.
		if pair, ok := transferValueAny(node).(map[string]any); ok && nameValuePairLeaksValue(pair) {
			w.refuse(ReasonExcludedPath, path, renderedPath)
			return false
		}
		return true
	}
	if transferMemberLeaksSecret(key, node, table) {
		w.refuse(ReasonExcludedPath, path, renderedPath)
		return false
	}
	return true
}

// transferMemberLeaksSecret reuses the read-back's shape rules for one value.
// A table entry is judged by its table's rule rather than as a plain value.
func transferMemberLeaksSecret(key string, node *configdecode.TransferValue, table string) bool {
	value := transferValueAny(node)
	if table != "" {
		if text, isString := value.(string); isString {
			return !transferTableEntryIsSafe(table, key, text)
		}
		return holdsBareLiteralSecret(value)
	}
	return entryLeaksValue(key, value)
}

func transferTableEntryIsSafe(table, key, value string) bool {
	switch {
	case keyIsOneOf(table, envTableKeys):
		return envEntryIsSafe(key, value)
	case keyIsOneOf(table, headerTableKeys):
		return headerEntryIsSafe(key, value)
	case keyIsOneOf(table, queryTableKeys):
		return queryEntryIsSafe(key, value)
	}
	return true
}

func transferTableNamesKey(key string) bool {
	return keyIsOneOf(key, envTableKeys) || keyIsOneOf(key, headerTableKeys) ||
		keyIsOneOf(key, queryTableKeys)
}

// transferValueAny projects a transfer node into the decoded shapes the
// existing shape-rule helpers consume.
func transferValueAny(node *configdecode.TransferValue) any {
	switch node.Kind {
	case configdecode.TransferObject:
		object := make(map[string]any, len(node.Members))
		for _, member := range node.Members {
			object[member.Key] = transferValueAny(member.Value)
		}
		return object
	case configdecode.TransferArray:
		elements := make([]any, 0, len(node.Elements))
		for _, element := range node.Elements {
			elements = append(elements, transferValueAny(element))
		}
		return elements
	case configdecode.TransferString:
		return node.Scalar
	case configdecode.TransferNumber:
		if number, err := strconv.ParseFloat(node.Scalar, 64); err == nil {
			return number
		}
		return node.Scalar
	case configdecode.TransferBool:
		return node.Scalar == "true"
	case configdecode.TransferNull:
		return nil
	}
	return nil
}

func (w *transferWalker) decide(path []string, node *configdecode.TransferValue) Decision {
	if !w.hasPolicy {
		return Decision{Disposition: Unreviewed, Reason: ""}
	}
	if node.Kind == configdecode.TransferObject || node.Kind == configdecode.TransferArray {
		containerDecision := w.policy.DecidesContainer(path, node, w.ctx)
		if containerDecision.Disposition != Unreviewed {
			return containerDecision
		}
		valueDecision := w.policy.Decides(path, node, w.ctx)
		if valueDecision.Disposition != Unreviewed {
			return valueDecision
		}
		return containerDecision
	}
	return w.policy.Decides(path, node, w.ctx)
}

func (w *transferWalker) patternMatches(path []string) bool {
	for _, pattern := range w.request.UserPatterns {
		if pattern.Match(path) {
			return true
		}
	}
	return false
}

func (w *transferWalker) refuse(reason TransferRefusalReason, path, location []string) {
	w.refusals = append(w.refusals, TransferRefusal{
		Reason:   reason,
		Location: append([]string(nil), location...),
		Path:     append([]string(nil), path...),
	})
}

// transferDependencies returns every env-var reference in the document in
// first-seen order, introduced or pre-existing. The encoded content and the
// parsed tree carry the same references because Task 3 does not rewrite them.
func transferDependencies(root *configdecode.TransferValue) []string {
	seen := map[string]struct{}{}
	var dependencies []string
	var walk func(node *configdecode.TransferValue)
	walk = func(node *configdecode.TransferValue) {
		if node.Kind == configdecode.TransferObject {
			for _, member := range node.Members {
				appendTransferDependencies(&dependencies, seen, referencesIn(member.Key))
				walk(member.Value)
			}
			return
		}
		if node.Kind == configdecode.TransferArray {
			for _, element := range node.Elements {
				walk(element)
			}
			return
		}
		if node.Kind == configdecode.TransferString {
			appendTransferDependencies(&dependencies, seen, referencesIn(node.Scalar))
		}
	}
	walk(root)
	return dependencies
}

// ReferenceNames returns the env-var names value references through a
// terminated ${...} or {env:...} occurrence, in first-seen order. It is the
// lexer the transfer walk uses for its D6 dependencies, exported so a caller
// that re-encodes a document does not reimplement (and drift from) it.
func ReferenceNames(value string) []string {
	references := referencesIn(value)
	names := make([]string, 0, len(references))
	for _, reference := range references {
		if !reference.Terminated || reference.Name == "" || reference.Form == ReferenceFile {
			continue
		}
		names = append(names, reference.Name)
	}
	return names
}

func appendTransferDependencies(
	dependencies *[]string,
	seen map[string]struct{},
	references []transferReference,
) {
	for _, reference := range references {
		if !reference.Terminated || reference.Name == "" || reference.Form == ReferenceFile {
			continue
		}
		if _, duplicate := seen[reference.Name]; duplicate {
			continue
		}
		seen[reference.Name] = struct{}{}
		*dependencies = append(*dependencies, reference.Name)
	}
}

func appendTransferPath(path []string, segment string) []string {
	result := make([]string, len(path)+1)
	copy(result, path)
	result[len(path)] = segment
	return result
}
