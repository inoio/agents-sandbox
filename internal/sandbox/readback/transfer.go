package readback

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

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
type ReferenceForm int

const (
	ReferenceNone ReferenceForm = iota
	ReferencePlaceholder
	ReferenceEnv
	ReferenceFile
)

// referenceName reports the first reference form and its name when value
// contains a reference anywhere inside the string, not only as a whole value:
// ${...}, {env:...}, {file:...}, or an unterminated opener.
func referenceName(value string) (ReferenceForm, string, bool) {
	type opener struct {
		prefix string
		form   ReferenceForm
	}
	openers := [...]opener{
		{prefix: "${", form: ReferencePlaceholder},
		{prefix: "{env:", form: ReferenceEnv},
		{prefix: "{file:", form: ReferenceFile},
	}
	bestIndex := -1
	best := opener{prefix: "", form: ReferenceNone}
	for _, candidate := range openers {
		index := strings.Index(value, candidate.prefix)
		if index < 0 || (bestIndex >= 0 && index >= bestIndex) {
			continue
		}
		bestIndex = index
		best = candidate
	}
	if bestIndex < 0 {
		return ReferenceNone, "", false
	}
	name := value[bestIndex+len(best.prefix):]
	if end := strings.IndexByte(name, '}'); end >= 0 {
		name = name[:end]
	}
	return best.form, name, true
}

// transferPolicyFactories is where each reviewed harness policy registers.
// Task 4 adds the opencode2 entry; a harness with no entry runs tier-only.
var transferPolicyFactories = map[string]func() TransferPolicy{}

// PolicyFor returns the reviewed policy for agentName, if one is registered.
func PolicyFor(agentName string) (TransferPolicy, bool) {
	factory, ok := transferPolicyFactories[agentName]
	if !ok {
		return nil, false
	}
	return factory(), true
}

// policyLookup is the package seam a test replaces to drive a fixture policy.
var policyLookup = PolicyFor

// Transfer walks one file against the harness policy and the user path tier.
// It collects every refusal, applies the tier during the walk, and encodes the
// result only when nothing refused.
func Transfer(request TransferRequest) TransferResult {
	policy, hasPolicy := policyLookup(request.Agent)
	result := TransferResult{ //nolint:exhaustruct_v5 // the zero values are the empty result
		Automatic: hasPolicy,
	}

	format, formatOK := configdecode.FormatFor(request.Path)
	if !formatOK {
		return refuseTransfer(result, ReasonUnsupportedFormat, nil)
	}
	if hasPolicy && !request.InspectUnitMember && !policy.FileSupported(request.Path) {
		return refuseTransfer(result, ReasonUnsupportedFile, nil)
	}

	document, err := configdecode.ParseTransfer(format, request.Content, MaxHashedBytes)
	if err != nil {
		return refuseTransfer(result, transferParseReason(err), nil)
	}
	result.Original = document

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

func refuseTransfer(result TransferResult, reason TransferRefusalReason, location []string) TransferResult {
	result.Refusals = []TransferRefusal{{Reason: reason, Location: location}}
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

	isContainer := node.Kind == configdecode.TransferObject || node.Kind == configdecode.TransferArray
	admittedByTier, ok := w.tierAdmits(decision, path, renderedPath, isContainer)
	if !ok || !w.shapeAllows(key, node, decision, table, renderedPath) {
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

// memberKeyAllowed checks a member key no policy names. Such a key is checked
// for a reference and for a secret shape before the value is authorized. A
// policy-named key is exempt.
func (w *transferWalker) memberKeyAllowed(key string, decision Decision, renderedPath []string) bool {
	if decision.Disposition != Unreviewed {
		return true
	}
	if _, _, isReference := referenceName(key); isReference {
		w.refuse(ReasonUnauthorizedReference, renderedPath)
		return false
	}
	if w.knownCredentialValue(key) {
		w.refuse(ReasonCredentialUnclassified, renderedPath)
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
// reference.
func (w *transferWalker) stringValueHandled(
	node *configdecode.TransferValue,
	decision Decision,
	path, renderedPath []string,
) bool {
	form, name, hasReference := referenceName(node.Scalar)
	if !hasReference {
		return false
	}
	if decision.Disposition != AuthorizedReference {
		w.refuse(ReasonUnauthorizedReference, renderedPath)
		return true
	}
	w.acceptReference(form, name, path, renderedPath)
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
		return !isContainer, true
	}
	return false, true
}

func transferDecisionReason(decision Decision) TransferRefusalReason {
	if decision.Reason != "" {
		return decision.Reason
	}
	return ReasonUnsupportedPath
}

// acceptReference validates a reference leaf at an AuthorizedReference path. A
// file reference is never authorized; an env reference needs its declaration.
// The tier never admits a reference, and an accepted one is recorded as the
// binding the write-back consent names.
func (w *transferWalker) acceptReference(
	form ReferenceForm,
	name string,
	path, renderedPath []string,
) {
	if form == ReferenceFile || form == ReferenceNone || name == "" {
		w.refuse(ReasonUnauthorizedReference, renderedPath)
		return
	}
	hosts, declared := w.request.DeclaredEnvVars[name]
	if !declared {
		w.refuse(ReasonUnauthorizedReference, renderedPath)
		return
	}
	w.references = append(w.references, CredentialReference{
		Path:     append([]string(nil), path...),
		Provider: transferProviderID(path),
		EnvVar:   name,
		Hosts:    append([]string(nil), hosts...),
	})
}

func transferProviderID(path []string) string {
	if len(path) >= 2 && path[0] == "provider" {
		return path[1]
	}
	return ""
}

// shapeAllows applies the shared secret-shape rules before any authorization.
// A value leaf the policy classifies as StaticCredential and its policy-named
// member key are exempt: Task 5 replaces that leaf, so a credential-shaped
// literal there must reach the replacement.
func (w *transferWalker) shapeAllows(
	key string,
	node *configdecode.TransferValue,
	decision Decision,
	table string,
	renderedPath []string,
) bool {
	if decision.Disposition == StaticCredential || decision.Disposition == AuthorizedReference {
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
				if form, name, ok := referenceName(member.Key); ok {
					appendTransferDependency(&dependencies, seen, form, name)
				}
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
			if form, name, ok := referenceName(node.Scalar); ok {
				appendTransferDependency(&dependencies, seen, form, name)
			}
		}
	}
	walk(root)
	return dependencies
}

func appendTransferDependency(
	dependencies *[]string,
	seen map[string]struct{},
	form ReferenceForm,
	name string,
) {
	if name == "" || form == ReferenceFile {
		return
	}
	if _, duplicate := seen[name]; duplicate {
		return
	}
	seen[name] = struct{}{}
	*dependencies = append(*dependencies, name)
}

func appendTransferPath(path []string, segment string) []string {
	result := make([]string, len(path)+1)
	copy(result, path)
	result[len(path)] = segment
	return result
}
