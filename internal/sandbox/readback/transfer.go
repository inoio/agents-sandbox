package readback

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/keypattern"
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
	Consent(path []string) (Consent, bool)
	SpellingPairs() [][2]string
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

// TransferRefusal is one value-free refusal at an already-rendered location.
type TransferRefusal struct {
	Reason   TransferRefusalReason
	Location []string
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
	result.Original = document

	if hasPolicy {
		if _, conflict := transferSpellingConflict(document.Root, policy.SpellingPairs()); conflict {
			return refuseTransfer(result, ReasonAmbiguousDocument)
		}
	}

	walker := transferWalker{ //nolint:exhaustruct_v5 // the slices and counter start empty
		request:   request,
		policy:    policy,
		hasPolicy: hasPolicy,
		ctx: &PolicyContext{
			Direction:       request.Direction,
			Document:        document,
			DeclaredEnvVars: request.DeclaredEnvVars,
		},
		inspect: request.InspectUnitMember,
	}
	walker.walkRoot(document.Root)

	result.Refusals = walker.refusals
	result.Approved = walker.approved
	result.References = walker.references
	result.Dependencies = transferDependencies(document.Root)
	if request.InspectUnitMember || len(result.Refusals) > 0 {
		return result
	}
	encoded, err := configdecode.Encode(document)
	if err != nil {
		result.Refusals = append(result.Refusals, TransferRefusal{
			Reason:   transferParseReason(err),
			Location: nil,
		})
		return result
	}
	result.Content = encoded
	return result
}

func refuseTransfer(result TransferResult, reason TransferRefusalReason) TransferResult {
	result.Refusals = []TransferRefusal{{Reason: reason, Location: nil}}
	return result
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

	refusals   []TransferRefusal
	approved   [][]string
	references []CredentialReference
	keyCounter int
}

func (w *transferWalker) walkRoot(root *configdecode.TransferValue) {
	if root.Kind == configdecode.TransferObject || root.Kind == configdecode.TransferArray {
		w.walkContainer(root, nil, nil, "")
		return
	}
	decision := w.decide(nil, root)
	if decision.Disposition == Refuse || decision.Disposition == Unreviewed {
		w.refuse(ReasonUnsupportedPath, nil)
	}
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
			childRendered := appendTransferPath(renderedPath, w.renderSegment(member.Key, decision))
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

// renderSegment keeps a policy-named segment literal and renders any unnamed
// segment as <key N>, numbered in document order across the whole document.
func (w *transferWalker) renderSegment(key string, decision Decision) string {
	if decision.Disposition != Unreviewed {
		return key
	}
	w.keyCounter++
	return fmt.Sprintf("<key %d>", w.keyCounter)
}

func (w *transferWalker) visitMember(
	key string,
	node *configdecode.TransferValue,
	path, renderedPath []string,
	decision Decision,
	table string,
) {
	if w.inspect && w.hasPolicy && w.policy.Compare(path) != CompareNone {
		w.refuse(ReasonUnitMemberFixed, renderedPath)
		return
	}
	if !w.memberKeyAllowed(key, decision, renderedPath) {
		return
	}
	if node.Kind == configdecode.TransferString && w.stringValueHandled(node, decision, path, renderedPath) {
		return
	}
	// The shape rules run on every value leaf before the tier sees it, so an
	// unmatched or policy-refused path cannot hide a recognizable credential.
	if !w.shapeAllows(key, node, decision, table, renderedPath) {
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
			childRendered := appendTransferPath(renderedPath, w.renderSegment(member.Key, decision))
			if !w.memberKeyAllowed(member.Key, decision, childRendered) {
				continue
			}
			if !w.shapeAllows(member.Key, member.Value, decision, table, childRendered) {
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
		if !w.shapeAllows(strconv.Itoa(index), element, decision, table, childRendered) {
			continue
		}
		w.walkSubtreeShapeOnly(element, childPath, childRendered, table)
	}
}

// memberKeyAllowed checks a member key for a known credential value and, when
// the policy does not name the key as a credential path, for a reference and a
// secret shape. The known-credential check runs on every key, policy-named
// included, because a key is identity and cannot be replaced.
func (w *transferWalker) memberKeyAllowed(key string, decision Decision, renderedPath []string) bool {
	if w.knownCredentialValue(key) {
		w.refuse(ReasonCredentialUnclassified, renderedPath)
		return false
	}
	if decision.Disposition == StaticCredential || decision.Disposition == AuthorizedReference {
		return true
	}
	if _, _, isReference := referenceName(key); isReference {
		w.refuse(ReasonUnauthorizedReference, renderedPath)
		return false
	}
	if looksLikeSecretShapedKey(key) {
		w.refuse(ReasonExcludedPath, renderedPath)
		return false
	}
	return true
}

// knownCredentialValue reports whether a member key's decoded text equals a
// known credential value. A key is identity, not a replaceable location, so it
// is refused instead of being rewritten. Task 5 extends the candidate set with
// the literals it replaces; Task 3 checks the caller-supplied set.
func (w *transferWalker) knownCredentialValue(key string) bool {
	for _, credential := range w.request.AllCredentials {
		if credential.Value != "" && credential.Value == key {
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
		w.refuse(ReasonUnauthorizedReference, renderedPath)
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
		w.refuse(transferDecisionReason(decision), renderedPath)
		return false, false
	case Unreviewed:
		if w.inspect {
			if isContainer {
				return false, true
			}
			w.refuse(ReasonUnsupportedPath, renderedPath)
			return false, false
		}
		if !w.patternMatches(path) {
			w.refuse(ReasonUnsupportedPath, renderedPath)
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

// acceptReferences validates every reference occurrence at an
// AuthorizedReference path. A file reference or an unterminated opener is never
// authorized; an env reference needs its declaration. The tier never admits a
// reference, and each accepted one is recorded as the binding the write-back
// consent names.
func (w *transferWalker) acceptReferences(
	references []transferReference,
	path, renderedPath []string,
) {
	for _, reference := range references {
		if !reference.Terminated || reference.Form == ReferenceFile ||
			reference.Form == ReferenceNone || reference.Name == "" {
			w.refuse(ReasonUnauthorizedReference, renderedPath)
			continue
		}
		hosts, declared := w.request.DeclaredEnvVars[reference.Name]
		if !declared {
			w.refuse(ReasonUnauthorizedReference, renderedPath)
			continue
		}
		w.references = append(w.references, CredentialReference{
			Path:     append([]string(nil), path...),
			Provider: transferProviderID(path),
			EnvVar:   reference.Name,
			Hosts:    append([]string(nil), hosts...),
		})
	}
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
	renderedPath []string,
) bool {
	if decision.Disposition == StaticCredential {
		return true
	}
	if node.Kind == configdecode.TransferObject {
		if transferTableNamesKey(key) && tableLeaksValue(key, transferValueAny(node)) {
			w.refuse(ReasonExcludedPath, renderedPath)
			return false
		}
		return true
	}
	if transferMemberLeaksSecret(key, node, table) {
		w.refuse(ReasonExcludedPath, renderedPath)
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

func (w *transferWalker) refuse(reason TransferRefusalReason, location []string) {
	w.refusals = append(w.refusals, TransferRefusal{
		Reason:   reason,
		Location: append([]string(nil), location...),
	})
}

// transferSpellingConflict reports the path at which one object holds both
// spellings of a policy's v1/v2 pair. The scan is per object, so a pair under
// agent.<name> or compaction is detected there as well as at the root.
func transferSpellingConflict(
	root *configdecode.TransferValue,
	pairs [][2]string,
) ([]string, bool) {
	if len(pairs) == 0 {
		return nil, false
	}
	var visit func(node *configdecode.TransferValue, path []string) ([]string, bool)
	visit = func(node *configdecode.TransferValue, path []string) ([]string, bool) {
		switch node.Kind {
		case configdecode.TransferObject:
			if transferObjectHoldsSpellingPair(node, pairs) {
				return path, true
			}
			for _, member := range node.Members {
				if conflict, ok := visit(member.Value, appendTransferPath(path, member.Key)); ok {
					return conflict, true
				}
			}
		case configdecode.TransferArray:
			for index, element := range node.Elements {
				if conflict, ok := visit(element, appendTransferPath(path, strconv.Itoa(index))); ok {
					return conflict, true
				}
			}
		case configdecode.TransferString, configdecode.TransferNumber,
			configdecode.TransferBool, configdecode.TransferNull:
			return nil, false
		}
		return nil, false
	}
	return visit(root, nil)
}

// transferObjectHoldsSpellingPair reports whether one object resolves both
// spellings of any pair.
func transferObjectHoldsSpellingPair(
	node *configdecode.TransferValue, pairs [][2]string,
) bool {
	for _, pair := range pairs {
		if transferMemberPathExists(node, pair[0]) && transferMemberPathExists(node, pair[1]) {
			return true
		}
	}
	return false
}

// transferMemberPathExists reports whether node holds an object chain named by
// the dotted spelling.
func transferMemberPathExists(node *configdecode.TransferValue, spelling string) bool {
	current := node
	for segment := range strings.SplitSeq(spelling, ".") {
		if current == nil || current.Kind != configdecode.TransferObject {
			return false
		}
		var next *configdecode.TransferValue
		for _, member := range current.Members {
			if member.Key == segment {
				next = member.Value
				break
			}
		}
		if next == nil {
			return false
		}
		current = next
	}
	return true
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
