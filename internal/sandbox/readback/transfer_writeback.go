package readback

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/modelsdev"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// The comparison reads these document keys directly rather than through a
// harness table: a model target and the websearch provider selector are shared
// opencode2 spellings, and the policy validates their values separately.
const (
	writeBackModelKey       = "model"
	writeBackSmallModelKey  = "small_model"
	writeBackWebsearchKey   = "websearch"
	writeBackRandomProvider = "random"
)

// CompareManagedEffect compares the candidate's original document (before
// credential replacement, for D6a), the proposed merged effect, and the
// recorded baseline. patterns identify D9 paths the policy does not name.
// baselineState tells a missing, unrecordable, or unrecognized baseline (refuse)
// from a verified empty one (O1 consent); an unrecognized value refuses as
// missing rather than falling through to a comparison. credentials and
// references are the candidate bindings (TransferResult.Credentials/.References):
// each carries the env-var name and host scope D8 consent names.
//
// The comparison keys paths literally, so a v1 alias in one document and its v2
// spelling in another are two paths that each compare absent. No caller
// normalizes the documents today; a write-back caller must fold the policy's
// v1/v2 pairs through Policy.SpellingPairs() before comparing, or an alias edit
// reads as a removal plus an addition rather than one held path.
func CompareManagedEffect(
	baseline, candidateOriginal, proposed *configdecode.TransferDocument,
	baselineState state.LearnBaselineState,
	credentials []Credential,
	references []CredentialReference,
	policy TransferPolicy,
	patterns []keypattern.Pattern,
) ([]TransferRefusal, []Consent) {
	switch baselineState {
	case state.LearnBaselineEmpty, state.LearnBaselinePresent:
	case state.LearnBaselineUnrecordable:
		return []TransferRefusal{{Reason: ReasonBaselineUnrecordable, Location: nil, Path: nil}}, nil
	case state.LearnBaselineMissing:
		fallthrough
	default:
		// A missing baseline and an unrecognized state cannot be compared, so
		// both refuse rather than fall through to a comparison.
		return []TransferRefusal{{Reason: ReasonBaselineMissing, Location: nil, Path: nil}}, nil
	}

	comparison := managedEffectComparison{
		baseline:          baseline,
		candidateOriginal: candidateOriginal,
		proposed:          proposed,
		policy:            policy,
		patterns:          patterns,
		renderer: writeBackRenderer{
			policy:     policy,
			documents:  []*configdecode.TransferDocument{proposed, baseline, candidateOriginal},
			keyCounter: 0,
		},
		providerConsentsSeen: map[string]struct{}{},
		refusals:             nil,
		consents:             nil,
	}
	comparison.compareAt(
		nil,
		transferDocumentRoot(baseline),
		transferDocumentRoot(candidateOriginal),
		transferDocumentRoot(proposed),
	)
	comparison.collectProviderConsents()
	comparison.collectAPIKeyConsents(credentials, references)
	if len(comparison.refusals) > 0 {
		// A refusal blocks the install, so a consent must not survive it: a
		// caller that prompted and wrote a secret for this config would leave
		// the secret behind a config that never installs (D8).
		return comparison.refusals, nil
	}
	return comparison.refusals, comparison.consents
}

// managedEffectComparison carries one write-back comparison's state: the three
// documents, the reviewed comparison table, the user paths compared by D9, and
// the refusals and consents it derives.
type managedEffectComparison struct {
	baseline          *configdecode.TransferDocument
	candidateOriginal *configdecode.TransferDocument
	proposed          *configdecode.TransferDocument
	policy            TransferPolicy
	patterns          []keypattern.Pattern
	refusals          []TransferRefusal
	consents          []Consent
	renderer          writeBackRenderer
	// providerConsentsSeen coalesces a provider-entry consent and a model-target
	// consent for the same provider into one consent.
	providerConsentsSeen map[string]struct{}
}

// compareAt compares one path in the baseline, the candidate's original, and the
// proposed merged effect. A credential path compares the candidate's original
// value, so a literal where the baseline holds a reference refuses (D6a). A
// policy comparison group or a D9 pattern compares the merged effect; a differing
// group refuses and is not descended into.
func (c *managedEffectComparison) compareAt(
	path []string,
	baseline, candidate, proposed *configdecode.TransferValue,
) {
	if c.isCredentialPath(path, firstTransferValue(baseline, candidate, proposed)) {
		if baseline != nil && !transferValuesEqual(baseline, candidate, true) {
			c.refuse(ReasonWriteBackChanged, path)
		}
		return
	}

	mode := CompareNone
	if c.policy != nil {
		mode = c.policy.Compare(path)
		if mode != CompareNone && c.isNewProviderSubtree(path) {
			// G4 holds a managed value fixed against the baseline. A provider
			// the baseline never held has no value to hold: its entry and keys
			// follow D8 consent (Task 0 G4), not this rule.
			return
		}
	}
	if mode == CompareNone && c.matchesPattern(path) {
		mode = CompareExact
	}
	if mode != CompareNone {
		if !transferValuesEqual(baseline, proposed, mode == CompareOrderedGroup) {
			c.refuse(ReasonWriteBackChanged, path)
		}
		return
	}

	c.recurse(path, baseline, candidate, proposed)
}

// isNewProviderSubtree reports whether path lies under provider.<id> and the
// baseline neither holds that provider entry nor targets it through a model or
// websearch row. A baseline that already reaches the provider is a redirect the
// G4 rule keeps refusing; one that does not is an addition D8 consent covers.
func (c *managedEffectComparison) isNewProviderSubtree(path []string) bool {
	return len(path) >= 2 && path[0] == opencode2KeyProvider && !c.baselineHoldsProvider(path[1])
}

// isCredentialPath reports whether the policy classifies the path as a
// credential or an authorized reference, which the write-back must compare
// before replacement.
func (c *managedEffectComparison) isCredentialPath(
	path []string, node *configdecode.TransferValue,
) bool {
	if c.policy == nil || node == nil {
		return false
	}
	decision := c.policy.Decides(path, node, c.policyContext())
	return decision.Disposition == StaticCredential || decision.Disposition == AuthorizedReference
}

func (c *managedEffectComparison) policyContext() *PolicyContext {
	return &PolicyContext{
		Direction:       TransferWriteBack,
		Document:        c.proposed,
		DeclaredEnvVars: nil,
	}
}

func (c *managedEffectComparison) matchesPattern(path []string) bool {
	for _, pattern := range c.patterns {
		if pattern.Match(path) {
			return true
		}
	}
	return false
}

// recurse walks the union of the three documents so a path present in only one
// of them is still compared: a removed D9 path and a newly added comparison path
// both reach the same rule.
func (c *managedEffectComparison) recurse(
	path []string,
	baseline, candidate, proposed *configdecode.TransferValue,
) {
	switch {
	case transferValueHasKind(baseline, configdecode.TransferObject),
		transferValueHasKind(candidate, configdecode.TransferObject),
		transferValueHasKind(proposed, configdecode.TransferObject):
		for _, key := range transferUnionKeys(baseline, candidate, proposed) {
			childPath := appendTransferPath(path, key)
			c.compareAt(
				childPath,
				transferObjectMember(baseline, key),
				transferObjectMember(candidate, key),
				transferObjectMember(proposed, key),
			)
		}
	case transferValueHasKind(baseline, configdecode.TransferArray),
		transferValueHasKind(candidate, configdecode.TransferArray),
		transferValueHasKind(proposed, configdecode.TransferArray):
		length := maxTransferArrayLength(baseline, candidate, proposed)
		for index := range length {
			childPath := appendTransferPath(path, strconv.Itoa(index))
			c.compareAt(
				childPath,
				transferArrayElement(baseline, index),
				transferArrayElement(candidate, index),
				transferArrayElement(proposed, index),
			)
		}
	}
}

func (c *managedEffectComparison) refuse(reason TransferRefusalReason, path []string) {
	c.refusals = append(c.refusals, TransferRefusal{
		Reason:   reason,
		Location: c.renderer.location(path),
		Path:     append([]string(nil), path...),
	})
}

// collectProviderConsents emits one ConsentProvider per provider the candidate
// declares or targets that the baseline does not hold, coalescing the entry and
// model-target rules so a provider added and targeted yields one consent (O7).
func (c *managedEffectComparison) collectProviderConsents() {
	if c.policy == nil {
		return
	}
	for _, member := range transferObjectMembers(transferDocumentRoot(c.candidateOriginal), opencode2KeyProvider) {
		if !c.baselineHoldsProvider(member.Key) {
			c.addProviderConsent(member.Key)
		}
	}
	for _, path := range [][]string{{writeBackModelKey}, {writeBackSmallModelKey}} {
		if provider := providerTarget(transferDocumentRoot(c.candidateOriginal), path); provider != "" &&
			!c.baselineHoldsProvider(provider) {
			c.addProviderConsent(provider)
		}
	}
	if provider := providerTarget(
		transferDocumentRoot(c.candidateOriginal), []string{writeBackWebsearchKey, opencode2KeyProvider},
	); provider != "" &&
		!c.baselineHoldsProvider(provider) {
		c.addProviderConsent(provider)
	}
}

func (c *managedEffectComparison) addProviderConsent(provider string) {
	if _, seen := c.providerConsentsSeen[provider]; seen {
		return
	}
	c.providerConsentsSeen[provider] = struct{}{}
	c.consents = append(c.consents, Consent{
		Kind:     ConsentProvider,
		Provider: provider,
		Host:     c.mergedEndpointHost(provider),
		EnvVar:   "",
	})
}

// baselineHoldsProvider reports whether the baseline already routes data to
// provider, either through a provider entry or a model target it names.
func (c *managedEffectComparison) baselineHoldsProvider(provider string) bool {
	root := transferDocumentRoot(c.baseline)
	if transferObjectMember(transferObjectMember(root, opencode2KeyProvider), provider) != nil {
		return true
	}
	for _, path := range [][]string{
		{writeBackModelKey}, {writeBackSmallModelKey}, {writeBackWebsearchKey, opencode2KeyProvider},
	} {
		if providerTarget(root, path) == provider {
			return true
		}
	}
	return false
}

// collectAPIKeyConsents emits one ConsentAPIKey per candidate binding at an
// apiKey path the baseline does not already hold. A binding whose host scope
// misses the merged endpoint refuses as writeback-changed instead (D6a).
func (c *managedEffectComparison) collectAPIKeyConsents(
	credentials []Credential,
	references []CredentialReference,
) {
	if c.policy == nil {
		return
	}
	seen := map[string]struct{}{}
	for _, credential := range credentials {
		c.addAPIKeyConsent(
			credential.Provider, credential.EnvVar, credential.Hosts, credential.Path, seen)
	}
	for _, reference := range references {
		c.addAPIKeyConsent(
			reference.Provider, reference.EnvVar, reference.Hosts, reference.Path, seen)
	}
}

func (c *managedEffectComparison) addAPIKeyConsent(
	provider, envVar string, hosts, path []string, seen map[string]struct{},
) {
	if len(path) == 0 {
		return
	}
	if transferNodeAt(transferDocumentRoot(c.baseline), path) != nil {
		return
	}
	host := c.mergedEndpointHost(provider)
	if !hostScopeCovers(hosts, []string{host}) {
		c.refuse(ReasonWriteBackChanged, path)
		return
	}
	if envVar == "" {
		envVar = derivedEnvVarName(provider)
	}
	key := strings.Join([]string{provider, envVar, host}, "\x00")
	if _, duplicate := seen[key]; duplicate {
		return
	}
	seen[key] = struct{}{}
	c.consents = append(c.consents, Consent{
		Kind:     ConsentAPIKey,
		Provider: provider,
		Host:     host,
		EnvVar:   envVar,
	})
}

// mergedEndpointHost resolves where a provider's traffic reaches in the proposed
// merged effect: the entry's own baseURL host, else the snapshot catalogue's
// published API host, else no host.
func (c *managedEffectComparison) mergedEndpointHost(provider string) string {
	entry := transferObjectMember(
		transferObjectMember(transferDocumentRoot(c.proposed), opencode2KeyProvider), provider)
	hosts := hostsForProvider(entry, provider, modelsdev.Pin())
	if len(hosts) == 0 {
		return ""
	}
	return hosts[0]
}

// providerTarget reports the provider a model/small_model or websearch.provider
// value names. A model splits at the first slash; false, "false", "random", and
// an empty value name none.
func providerTarget(root *configdecode.TransferValue, path []string) string {
	node := transferNodeAt(root, path)
	if node == nil {
		return ""
	}
	if path[0] == writeBackWebsearchKey {
		if node.Kind != configdecode.TransferString {
			return ""
		}
		switch node.Scalar {
		case "", "false", writeBackRandomProvider:
			return ""
		}
		return node.Scalar
	}
	if node.Kind != configdecode.TransferString {
		return ""
	}
	provider, _, found := strings.Cut(node.Scalar, "/")
	if !found || provider == "" {
		return ""
	}
	return provider
}

// writeBackRenderer renders a refusal location with the walker's convention: a
// policy-named static segment stays literal, an array index stays literal, and
// every unnamed segment becomes <key N>, numbered per comparison in traversal
// order. It never renders a value, and it sanitizes a literal segment as a
// backstop against control bytes.
type writeBackRenderer struct {
	policy     TransferPolicy
	documents  []*configdecode.TransferDocument
	keyCounter int
}

func (r *writeBackRenderer) location(path []string) []string {
	rendered := make([]string, 0, len(path))
	for index := range path {
		prefix := path[:index+1]
		if r.staticSegment(prefix) {
			rendered = append(rendered, sanitizeRenderedSegment(path[index]))
			continue
		}
		r.keyCounter++
		rendered = append(rendered, fmt.Sprintf("<key %d>", r.keyCounter))
	}
	return rendered
}

// staticSegment reports whether the final segment of path may render literally:
// an array index is generated by the walker, and any other segment must be one
// the policy names statically.
func (r *writeBackRenderer) staticSegment(path []string) bool {
	if len(path) == 0 {
		return false
	}
	if parent := r.nodeAt(path[:len(path)-1]); parent != nil && parent.Kind == configdecode.TransferArray {
		return true
	}
	return r.policy != nil && r.policy.StaticSegment(path)
}

func (r *writeBackRenderer) nodeAt(path []string) *configdecode.TransferValue {
	for _, document := range r.documents {
		if node := transferNodeAt(transferDocumentRoot(document), path); node != nil {
			return node
		}
	}
	return nil
}

func transferDocumentRoot(document *configdecode.TransferDocument) *configdecode.TransferValue {
	if document == nil {
		return nil
	}
	return document.Root
}

func firstTransferValue(values ...*configdecode.TransferValue) *configdecode.TransferValue {
	for _, value := range values {
		if value != nil {
			return value
		}
	}
	return nil
}

func transferValueHasKind(node *configdecode.TransferValue, kind configdecode.TransferKind) bool {
	return node != nil && node.Kind == kind
}

func transferUnionKeys(nodes ...*configdecode.TransferValue) []string {
	seen := map[string]struct{}{}
	var keys []string
	for _, node := range nodes {
		if node == nil || node.Kind != configdecode.TransferObject {
			continue
		}
		for _, member := range node.Members {
			if _, duplicate := seen[member.Key]; duplicate {
				continue
			}
			seen[member.Key] = struct{}{}
			keys = append(keys, member.Key)
		}
	}
	return keys
}

func transferArrayElement(node *configdecode.TransferValue, index int) *configdecode.TransferValue {
	if node == nil || node.Kind != configdecode.TransferArray || index >= len(node.Elements) {
		return nil
	}
	return node.Elements[index]
}

func maxTransferArrayLength(nodes ...*configdecode.TransferValue) int {
	length := 0
	for _, node := range nodes {
		if node != nil && node.Kind == configdecode.TransferArray && len(node.Elements) > length {
			length = len(node.Elements)
		}
	}
	return length
}

func transferObjectMembers(node *configdecode.TransferValue, key string) []configdecode.TransferMember {
	members := transferObjectMember(node, key)
	if members == nil || members.Kind != configdecode.TransferObject {
		return nil
	}
	return members.Members
}

// transferValuesEqual compares two decoded values. An ordered comparison keeps
// object member and array element order, which is what a permission group's
// semantics depend on; an exact comparison ignores object member order because
// only the value matters, while arrays stay order-sensitive.
func transferValuesEqual(first, second *configdecode.TransferValue, ordered bool) bool {
	if first == nil || second == nil {
		return first == nil && second == nil
	}
	if first.Kind != second.Kind {
		return false
	}
	switch first.Kind { //nolint:exhaustive // every other kind falls through to the scalar comparison
	case configdecode.TransferObject:
		return transferObjectsEqual(first, second, ordered)
	case configdecode.TransferArray:
		return transferArraysEqual(first, second, ordered)
	case configdecode.TransferNumber:
		return transferNumbersEqual(first, second)
	default:
		return first.Scalar == second.Scalar
	}
}

func transferObjectsEqual(first, second *configdecode.TransferValue, ordered bool) bool {
	if len(first.Members) != len(second.Members) {
		return false
	}
	if ordered {
		for index, member := range first.Members {
			if member.Key != second.Members[index].Key ||
				!transferValuesEqual(member.Value, second.Members[index].Value, true) {
				return false
			}
		}
		return true
	}
	for _, member := range first.Members {
		if !transferValuesEqual(member.Value, transferObjectMember(second, member.Key), false) {
			return false
		}
	}
	return true
}

func transferArraysEqual(first, second *configdecode.TransferValue, ordered bool) bool {
	if len(first.Elements) != len(second.Elements) {
		return false
	}
	for index, element := range first.Elements {
		if !transferValuesEqual(element, second.Elements[index], ordered) {
			return false
		}
	}
	return true
}

func transferNumbersEqual(first, second *configdecode.TransferValue) bool {
	firstNumber, firstErr := strconv.ParseFloat(first.Scalar, 64)
	secondNumber, secondErr := strconv.ParseFloat(second.Scalar, 64)
	if firstErr == nil && secondErr == nil {
		return firstNumber == secondNumber
	}
	return first.Scalar == second.Scalar
}
