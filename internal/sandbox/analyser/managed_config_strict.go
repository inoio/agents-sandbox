package analyser

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// The write-back's merged-unit membership: the harness merges these files as
// one config, so one member's fixed group refuses the whole unit. config.json is
// parsed and inspected but never installed.
const (
	managedUnitInspectName = "config.json"
	managedUnitJSONName    = "opencode.json"
	managedUnitJSONCName   = "opencode.jsonc"
)

// managedCandidate is one changed merged-unit member to inspect or transfer.
type managedCandidate struct {
	path string
	base string
}

// managedConfigFindingsStrict derives the write-back from the strict transfer:
// it authorizes and replaces each candidate through readback.Transfer, compares
// the candidate's merged effect against the recorded baseline, and installs only
// the per-slug delta. A nil policy is a harness with no reviewed transfer
// policy: the walk runs tier-only, the run reports once that automatic transfer
// is unavailable, and only a user-declared path installs.
func (f ManagedConfigFacts) managedConfigFindingsStrict(policy readback.TransferPolicy) []Finding {
	if policy == nil {
		f.warnf("%s", readback.RenderHarnessUnsupported(f.Agent))
	}
	inspect, candidates := f.classifyManagedCandidates(policy != nil)
	declared, err := f.declaredWriteBackEnvVars()
	if err != nil {
		f.warnf("skipping the managed agent config write-back: the declared secret scopes cannot be read: %v", err)
		return nil
	}
	refused, inspectedOnly := f.refuseUnitInspection(policy, inspect, declared)
	if refused {
		return nil
	}
	baseline, baselineState, err := f.Effect.Baseline()
	if err != nil {
		f.warnf("skipping the managed agent config write-back: the recorded baseline cannot be read: %v", err)
		return nil
	}
	// The harness report precedes the baseline condition and never suppresses
	// it: a missing or unrecordable baseline still refuses the write-back.
	if such := baselineRefusal(baselineState); such != "" {
		f.warnf("%s", readback.RenderBaseline(f.Agent, such))
		return nil
	}

	patterns := f.Patterns
	allCredentials := f.ReadBack.Static
	var findings []Finding
	written := false
	for _, candidate := range candidates {
		content, ok := readback.ReadHomeFile(f.Home, candidate.path, readback.MaxHashedBytes)
		if !ok {
			f.warnf(
				"skipping managed agent config %s: unreadable or over the %d-byte cap",
				candidate.path,
				readback.MaxHashedBytes,
			)
			continue
		}
		result := readback.Transfer(readback.TransferRequest{
			Path:              candidate.path,
			Content:           content,
			Agent:             f.Agent,
			Direction:         readback.TransferWriteBack,
			UserPatterns:      patterns,
			DeclaredEnvVars:   declared,
			AllCredentials:    allCredentials,
			InspectUnitMember: false,
		})
		if len(result.Refusals) > 0 {
			if reported := readback.ReportableRefusals(result.Refusals, policy, patterns); len(reported) > 0 {
				f.warnRefusal(candidate.path, reported, policy)
			}
			continue
		}
		candidateFindings := f.strictCandidateFindings(candidate, baseline, baselineState, result, policy)
		findings = append(findings, candidateFindings...)
		written = written || len(candidateFindings) > 0
	}
	if written {
		f.warnInspectedOnly(inspectedOnly)
	}
	return findings
}

// classifyManagedCandidates splits the changed read-back paths into the
// inspect-only config.json member and the seedable members. With a reviewed
// policy the write-back's unit is the intersection with the three opencode2
// names; without one there is no unit, so every changed file the agent's merger
// reads is a tier-only candidate. A credential store and a file the merger never
// reads are skipped in both cases.
func (f ManagedConfigFacts) classifyManagedCandidates(hasPolicy bool) ([]managedCandidate, []managedCandidate) {
	var inspect, candidates []managedCandidate
	for _, configPath := range f.ReadBack.ConfigPaths {
		if !f.changed(configPath) || readback.IsCredentialStorePath(configPath) {
			continue
		}
		base := filepath.Base(configPath)
		candidate := managedCandidate{path: configPath, base: base}
		if !hasPolicy {
			if agent.MergesSnippetName(f.Agent, configPath) {
				candidates = append(candidates, candidate)
			}
			continue
		}
		switch base {
		case managedUnitInspectName:
			inspect = append(inspect, candidate)
		case managedUnitJSONName, managedUnitJSONCName:
			candidates = append(candidates, candidate)
		}
	}
	return inspect, candidates
}

// refuseUnitInspection walks every inspect-only member through the policy. A
// fixed-group path (or another blocking refusal) refuses the whole unit; a
// benign member is collected so the caller can report it as inspected but not
// installed. It returns true when the unit is refused.
func (f ManagedConfigFacts) refuseUnitInspection(
	policy readback.TransferPolicy,
	inspect []managedCandidate,
	declared map[string][]string,
) (bool, []managedCandidate) {
	var notices []managedCandidate
	for _, member := range inspect {
		content, ok := readback.ReadHomeFile(f.Home, member.path, readback.MaxHashedBytes)
		if !ok {
			f.warnf(
				"skipping managed agent config %s: unreadable or over the %d-byte cap",
				member.path,
				readback.MaxHashedBytes,
			)
			return true, nil
		}
		result := readback.Transfer(readback.TransferRequest{
			Path:              member.path,
			Content:           content,
			Agent:             f.Agent,
			Direction:         readback.TransferWriteBack,
			UserPatterns:      f.Patterns,
			DeclaredEnvVars:   declared,
			AllCredentials:    f.ReadBack.Static,
			InspectUnitMember: true,
		})
		blocking := blockingRefusals(result.Refusals)
		if len(blocking) > 0 {
			f.warnf(
				"skipping the managed agent config unit: %s",
				readback.Render(member.path, readback.TransferWriteBack, blocking, policyRevision(policy)),
			)
			return true, nil
		}
		notices = append(notices, member)
	}
	return false, notices
}

// warnInspectedOnly reports each benign inspect-only member as inspected but
// not installed, which is true only once a sibling candidate is written.
func (f ManagedConfigFacts) warnInspectedOnly(members []managedCandidate) {
	for _, member := range members {
		f.warnf(
			"managed agent config %s is part of the merged unit but is not written; it was inspected only",
			member.path,
		)
	}
}

// strictCandidateFindings compares one transferred candidate against the
// baseline, prunes its effect to the per-slug delta, and builds the consent
// findings before the main finding.
func (f ManagedConfigFacts) strictCandidateFindings(
	candidate managedCandidate,
	baseline []byte,
	baselineState state.LearnBaselineState,
	result readback.TransferResult,
	policy readback.TransferPolicy,
) []Finding {
	format, ok := configdecode.FormatFor(candidate.path)
	if !ok {
		f.warnf("skipping managed agent config %s: the file format has no strict transfer parser", candidate.path)
		return nil
	}
	baselineDocument, err := parseManagedEffect(baseline, baselineState, format)
	if err != nil {
		f.warnf("skipping managed agent config %s: the recorded baseline cannot be compared", candidate.path)
		return nil
	}
	merged, owned, err := f.Effect.Proposed(candidate.base, result.Content)
	if err != nil {
		f.warnf("skipping managed agent config %s: the merged effect cannot be built", candidate.path)
		return nil
	}
	proposed, err := configdecode.ParseTransfer(format, merged, readback.MaxHashedBytes)
	if err != nil {
		f.warnf("skipping managed agent config %s: the merged effect cannot be parsed", candidate.path)
		return nil
	}
	// The delta is pruned from the documents as the candidate spells them, so
	// the written content keeps the agent's own spelling. The comparison then
	// folds the v1/v2 aliases in all three documents, so an alias edit compares
	// as one held path.
	pruned, kept := pruneToCandidate(proposed, owned)
	var content []byte
	if kept {
		content, err = configdecode.Encode(&configdecode.TransferDocument{Format: format, Root: pruned})
		if err != nil {
			f.warnf("skipping managed agent config %s: the per-slug delta cannot be encoded", candidate.path)
			return nil
		}
	}
	foldSpellings(policy, baselineDocument, result.Original, proposed)

	refusals, consents := readback.CompareManagedEffect(
		baselineDocument,
		result.Original,
		proposed,
		baselineState,
		result.Credentials,
		result.References,
		policy,
		f.Patterns,
	)
	if len(refusals) > 0 {
		f.warnRefusal(candidate.path, refusals, policy)
		return nil
	}
	consents = candidateConsents(consents, owned, result)
	if !kept {
		f.warnf(
			"skipping managed agent config %s: every change it makes is already set by a higher layer's config",
			candidate.path,
		)
		return nil
	}
	requiresEnvVars, err := dependencyNames(content, format)
	if err != nil {
		f.warnf(
			"skipping managed agent config %s: the per-slug delta cannot be re-parsed for its secret references",
			candidate.path,
		)
		return nil
	}

	findings := consentFindings(consents, candidate.path)
	main := newStrictManagedConfigFinding(candidate.path, content, requiresEnvVars)
	main.ConsentKeys = consentKeys(consents, candidate.path)
	if omitsCandidateLeaves(result.Original, pruned, format, policy) {
		main.Writes[0].Text += " Keys a higher layer's config sets are omitted from the per-slug delta."
	}
	findings = append(findings, main)
	if approved := readback.RenderApproved(candidate.path, result.Approved); approved != "" && f.Logger != nil {
		f.Logger.Infof("%s", approved)
	}
	return findings
}

// warnRefusal reports a candidate's refusals value-free. Render already opens
// with the file it did not write and the strongest reason, so the warning does
// not name the file or repeat the reason.
func (f ManagedConfigFacts) warnRefusal(
	configPath string,
	refusals []readback.TransferRefusal,
	policy readback.TransferPolicy,
) {
	f.warnf(
		"skipping managed agent config: %s",
		readback.Render(configPath, readback.TransferWriteBack, refusals, policyRevision(policy)),
	)
}

// policyRevision names the reviewed policy revision, or "" without a policy.
func policyRevision(policy readback.TransferPolicy) string {
	if policy == nil {
		return ""
	}
	return policy.Revision()
}

// baselineRefusal returns the session-level refusal a recorded baseline state
// requires, or "" when the baseline can be compared.
func baselineRefusal(baselineState state.LearnBaselineState) readback.TransferRefusalReason {
	switch baselineState {
	case state.LearnBaselineEmpty, state.LearnBaselinePresent:
		return ""
	case state.LearnBaselineUnrecordable:
		return readback.ReasonBaselineUnrecordable
	case state.LearnBaselineMissing:
		fallthrough
	default:
		return readback.ReasonBaselineMissing
	}
}

// parseManagedEffect parses the recorded baseline. A verified empty baseline is
// an empty object: the first write-back adds consents rather than refusing.
func parseManagedEffect(
	baseline []byte,
	baselineState state.LearnBaselineState,
	format configdecode.Format,
) (*configdecode.TransferDocument, error) {
	if baselineState == state.LearnBaselineEmpty {
		return &configdecode.TransferDocument{
			Format: format,
			Root: &configdecode.TransferValue{
				Kind:     configdecode.TransferObject,
				Scalar:   "",
				Tag:      "",
				Members:  nil,
				Elements: nil,
				Offset:   0,
			},
		}, nil
	}
	return configdecode.ParseTransfer(format, baseline, readback.MaxHashedBytes)
}

// blockingRefusals drops an inspect-only member's unsupported-path refusals,
// which are benign: only a fixed group, a syntax failure, or another blocking
// reason refuses the unit.
func blockingRefusals(refusals []readback.TransferRefusal) []readback.TransferRefusal {
	blocking := make([]readback.TransferRefusal, 0, len(refusals))
	for _, refusal := range refusals {
		if refusal.Reason != readback.ReasonUnsupportedPath {
			blocking = append(blocking, refusal)
		}
	}
	return blocking
}

// declaredWriteBackEnvVars merges the host secret declarations a seeded
// reference may name with the read-back's static bindings. The declarations are
// read from the generic-user and per-slug-user scopes, exactly as the seed reads
// them: the project layer is not an authority a reference declaration may come
// from. A name both sources carry takes the host declaration's hosts, because
// that is the scope the seed authorized.
func (f ManagedConfigFacts) declaredWriteBackEnvVars() (map[string][]string, error) {
	declared := declaredSecretHosts(f.ReadBack.Static)
	if f.Paths == nil {
		return declared, nil
	}
	scopes := []configpaths.ConfigScope{
		{Kind: configpaths.ScopeGenericUser, Dir: f.Paths.UserConfigDir()},
	}
	if f.Slug != "" {
		scopes = append(scopes, configpaths.ConfigScope{
			Kind: configpaths.ScopePerSlugUser,
			Dir:  f.Paths.UserSlugConfigDir(f.Slug),
		})
	}
	hostDeclared, err := envsecret.DeclaredEnvVars(scopes)
	if err != nil {
		return nil, err
	}
	for name, hosts := range hostDeclared {
		declared[name] = append([]string(nil), hosts...)
	}
	return declared, nil
}

// declaredSecretHosts indexes the host scope of every declared secret by its
// env-var name, so a candidate reference is authorized only against what the
// user already declared.
func declaredSecretHosts(credentials []readback.Credential) map[string][]string {
	declared := make(map[string][]string)
	for _, credential := range credentials {
		if credential.EnvVar == "" {
			continue
		}
		declared[credential.EnvVar] = appendUniqueStrings(declared[credential.EnvVar], credential.Hosts...)
	}
	return declared
}

// appendUniqueStrings appends values this slice does not already hold.
func appendUniqueStrings(existing []string, values ...string) []string {
	for _, value := range values {
		if !slices.Contains(existing, value) {
			existing = append(existing, value)
		}
	}
	return existing
}

// pruneToCandidate keeps only the members candidateOwnedPaths names, dropping a
// container with no candidate-owned descendant. An array is one unit: its
// owning layer decided the whole value. It reports whether anything survived.
func pruneToCandidate(document *configdecode.TransferDocument, owned [][]string) (*configdecode.TransferValue, bool) {
	if document == nil || document.Root == nil {
		return nil, false
	}
	ownedSet := make(map[string]bool, len(owned))
	for _, path := range owned {
		ownedSet[ownedPathKey(path)] = true
	}
	return pruneValue(document.Root, nil, ownedSet)
}

// pruneValue filters node to the candidate-owned paths below prefix.
func pruneValue(
	node *configdecode.TransferValue,
	prefix []string,
	owned map[string]bool,
) (*configdecode.TransferValue, bool) {
	if node == nil {
		return nil, false
	}
	if node.Kind != configdecode.TransferObject {
		if !owned[ownedPathKey(prefix)] {
			return nil, false
		}
		return node, true
	}
	pruned := &configdecode.TransferValue{
		Kind:     configdecode.TransferObject,
		Scalar:   "",
		Tag:      "",
		Members:  nil,
		Elements: nil,
		Offset:   node.Offset,
	}
	for _, member := range node.Members {
		child, kept := pruneValue(member.Value, appendPath(prefix, member.Key), owned)
		if !kept {
			continue
		}
		pruned.Members = append(pruned.Members, configdecode.TransferMember{
			Key:       member.Key,
			KeyOffset: member.KeyOffset,
			Value:     child,
		})
	}
	if len(pruned.Members) > 0 {
		return pruned, true
	}
	return nil, false
}

// candidatePaths returns every decoded path the document holds, so a candidate's
// dropped keys can be told from the ones it keeps.
func candidatePaths(document *configdecode.TransferDocument) [][]string {
	var paths [][]string
	if document == nil || document.Root == nil {
		return nil
	}
	var walk func(node *configdecode.TransferValue, prefix []string)
	walk = func(node *configdecode.TransferValue, prefix []string) {
		if node.Kind != configdecode.TransferObject {
			paths = append(paths, append([]string(nil), prefix...))
			return
		}
		for _, member := range node.Members {
			walk(member.Value, appendPath(prefix, member.Key))
		}
	}
	walk(document.Root, nil)
	return paths
}

// appendPath returns path with segment appended, without aliasing path.
func appendPath(path []string, segment string) []string {
	appended := make([]string, len(path)+1)
	copy(appended, path)
	appended[len(path)] = segment
	return appended
}

// dependencyNames returns the env-var names the pruned content references, in
// first-seen order. It reads the encoded delta, not the pre-prune candidate, so
// a reference in a higher-layer-owned key is not a dependency of this write. A
// delta that cannot be re-parsed fails closed instead of installing a
// placeholder without its declaration.
func dependencyNames(content []byte, format configdecode.Format) ([]string, error) {
	document, err := configdecode.ParseTransfer(format, content, readback.MaxHashedBytes)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	var names []string
	var walk func(node *configdecode.TransferValue)
	walk = func(node *configdecode.TransferValue) {
		switch node.Kind {
		case configdecode.TransferObject:
			for _, member := range node.Members {
				appendDependencyNames(&names, seen, member.Key)
				walk(member.Value)
			}
		case configdecode.TransferArray:
			for _, element := range node.Elements {
				walk(element)
			}
		case configdecode.TransferString:
			appendDependencyNames(&names, seen, node.Scalar)
		case configdecode.TransferNumber, configdecode.TransferBool, configdecode.TransferNull:
		}
	}
	walk(document.Root)
	return names, nil
}

// appendDependencyNames records every reference in value, deduplicated in
// first-seen order.
func appendDependencyNames(names *[]string, seen map[string]bool, value string) {
	for _, name := range readback.ReferenceNames(value) {
		if seen[name] {
			continue
		}
		seen[name] = true
		*names = append(*names, name)
	}
}

// foldSpellings renames a policy's v1 spellings to their v2 form across the
// compared documents, so an alias edit compares as one held path rather than a
// removal plus an addition.
func foldSpellings(
	policy readback.TransferPolicy,
	documents ...*configdecode.TransferDocument,
) {
	if policy == nil {
		return
	}
	for _, document := range documents {
		if document == nil || document.Root == nil {
			continue
		}
		for _, pair := range policy.SpellingPairs() {
			foldSpellingPair(document.Root, strings.Split(pair[0], "."), strings.Split(pair[1], "."))
		}
	}
}

// foldSpellingPair renames a v1 path to its v2 spelling at the root, and for the
// permission/plugin/snapshot pairs also under every agent entry, where the
// harness accepts the same alias.
func foldSpellingPair(root *configdecode.TransferValue, v1, v2 []string) {
	renameSpellingPath(root, v1, v2)
	agents := transferObjectMember(root, "agent")
	if agents == nil || agents.Kind != configdecode.TransferObject {
		return
	}
	for _, agent := range agents.Members {
		if agent.Value.Kind != configdecode.TransferObject {
			continue
		}
		renameSpellingPath(agent.Value, v1, v2)
	}
}

// renameSpellingPath renames the member at v1's path to v2's last segment when
// the parent holds the v1 spelling and not the v2 one.
func renameSpellingPath(root *configdecode.TransferValue, v1, v2 []string) {
	if len(v1) == 0 || len(v2) == 0 {
		return
	}
	parent := root
	for _, segment := range v1[:len(v1)-1] {
		parent = transferObjectMember(parent, segment)
		if parent == nil || parent.Kind != configdecode.TransferObject {
			return
		}
	}
	if transferObjectMember(parent, v2[len(v2)-1]) != nil {
		return
	}
	for index := range parent.Members {
		if parent.Members[index].Key != v1[len(v1)-1] {
			continue
		}
		parent.Members[index].Key = v2[len(v2)-1]
		return
	}
}

// transferObjectMember returns the value an object holds for key, or nil.
func transferObjectMember(object *configdecode.TransferValue, key string) *configdecode.TransferValue {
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

// consentKeys returns the batch keys a candidate's consents are recorded under.
func consentKeys(consents []readback.Consent, configPath string) []string {
	keys := make([]string, 0, len(consents))
	for _, consent := range consents {
		keys = append(keys, consentPathKey(configPath, consent))
	}
	return keys
}

// candidateConsents drops a consent whose triggering path the candidate does
// not own. A provider set only by a higher layer must not prompt, and an apiKey
// binding must be one of the candidate's own written paths.
func candidateConsents(
	consents []readback.Consent,
	owned [][]string,
	result readback.TransferResult,
) []readback.Consent {
	ownedSet := make(map[string]bool, len(owned))
	for _, path := range owned {
		ownedSet[ownedPathKey(path)] = true
	}
	bindingPaths := candidateBindingPaths(result)
	kept := make([]readback.Consent, 0, len(consents))
	for _, consent := range consents {
		if consentOwnedByCandidate(consent, ownedSet, bindingPaths, result.Original) {
			kept = append(kept, consent)
		}
	}
	return kept
}

// candidateBindingPaths indexes the candidate's credential paths by provider and
// env-var name, so an apiKey consent can be checked against the path it writes.
func candidateBindingPaths(result readback.TransferResult) map[string][]string {
	paths := make(map[string][]string)
	for _, credential := range result.Credentials {
		paths[bindingKey(credential.Provider, credential.EnvVar)] = credential.Path
	}
	for _, reference := range result.References {
		paths[bindingKey(reference.Provider, reference.EnvVar)] = reference.Path
	}
	return paths
}

// bindingKey identifies one provider/credential binding.
func bindingKey(provider, envVar string) string {
	return provider + "\x00" + envVar
}

// consentOwnedByCandidate reports whether the candidate layer owns the path a
// consent authorizes. A provider consent is kept when any candidate path that
// introduces or targets it is owned.
func consentOwnedByCandidate(
	consent readback.Consent,
	owned map[string]bool,
	bindingPaths map[string][]string,
	candidate *configdecode.TransferDocument,
) bool {
	if consent.Kind == readback.ConsentAPIKey {
		path, ok := bindingPaths[bindingKey(consent.Provider, consent.EnvVar)]
		return ok && owned[ownedPathKey(path)]
	}
	if owned[ownedPathKey([]string{"provider", consent.Provider})] {
		return true
	}
	for _, path := range [][]string{{"model"}, {"small_model"}} {
		if owned[ownedPathKey(path)] && modelProvider(candidate, path) == consent.Provider {
			return true
		}
	}
	websearchPath := []string{"websearch", "provider"}
	return owned[ownedPathKey(websearchPath)] && stringAt(candidate, websearchPath) == consent.Provider
}

// modelProvider returns the provider a model or small_model value names, or "".
func modelProvider(document *configdecode.TransferDocument, path []string) string {
	value := stringAt(document, path)
	provider, _, found := strings.Cut(value, "/")
	if !found {
		return ""
	}
	return provider
}

// stringAt returns the string value at path, or "".
func stringAt(document *configdecode.TransferDocument, path []string) string {
	if document == nil || document.Root == nil || len(path) == 0 {
		return ""
	}
	node := document.Root
	for _, segment := range path {
		node = transferObjectMember(node, segment)
		if node == nil {
			return ""
		}
	}
	if node.Kind != configdecode.TransferString {
		return ""
	}
	return node.Scalar
}

// omitsCandidateLeaves reports whether the pruned delta drops a leaf the
// candidate set, because a higher layer owns it. It compares the actual leaf
// paths of the folded documents rather than member counts, so an owned container
// cannot mask a pruned leaf.
func omitsCandidateLeaves(
	candidate *configdecode.TransferDocument,
	pruned *configdecode.TransferValue,
	format configdecode.Format,
	policy readback.TransferPolicy,
) bool {
	candidateLeaves := candidatePaths(candidate)
	if len(candidateLeaves) == 0 {
		return false
	}
	prunedDocument := &configdecode.TransferDocument{Format: format, Root: pruned}
	foldSpellings(policy, prunedDocument)
	kept := make(map[string]bool)
	for _, path := range candidatePaths(prunedDocument) {
		kept[ownedPathKey(path)] = true
	}
	for _, path := range candidateLeaves {
		if !kept[ownedPathKey(path)] {
			return true
		}
	}
	return false
}

// consentFindings renders one individual D8 consent per comparison consent, so
// Apply prompts for it before the dependent managed config.
func consentFindings(consents []readback.Consent, configPath string) []Finding {
	findings := make([]Finding, 0, len(consents))
	for _, consent := range consents {
		findings = append(findings, newConsentFinding(configPath, consent))
	}
	return findings
}

// newConsentFinding builds the value-free consent prompt for one consent. It
// makes no machine write: its only effect is the batch grant or decline that
// gates the dependent managed config. Its evidence names the candidate file, so
// the decline memory re-arms for one file without suppressing a sibling that
// routes the same provider.
func newConsentFinding(configPath string, consent readback.Consent) Finding {
	summary, text := consentWording(consent)
	//exhaustruct:ignore // a consent names no config key, secret, file, or managed config
	write := Write{Scope: ScopePerSlugUser, Text: text}
	//exhaustruct:ignore // EvidenceHash is stamped here
	finding := Finding{
		Evidence: Evidence{
			Summary: summary + " (" + configPath + ")",
			Channel: evidenceChannelReadback,
		},
		Writes:                    []Write{write},
		Kind:                      KindObservation,
		RequiresIndividualConsent: true,
		consentKey:                consentPathKey(configPath, consent),
	}
	return finding.withEvidenceHash()
}

// consentWording renders a consent's summary and prompt text, naming the
// provider, env var, and host it reaches, never a value.
func consentWording(consent readback.Consent) (string, string) {
	host := consent.Host
	if host == "" {
		host = "an endpoint your managed config does not name"
	}
	if consent.Kind == readback.ConsentAPIKey {
		return fmt.Sprintf(
				"The agent config binds the secret %s to provider %s.",
				consent.EnvVar,
				consent.Provider,
			),
			fmt.Sprintf(
				"Send %s to provider %s at %s. The provider was not configured in your managed config; "+
					"approve only if you intend this connection.",
				consent.EnvVar,
				consent.Provider,
				host,
			)
	}
	return fmt.Sprintf("The agent config routes traffic to a new provider %s.", consent.Provider),
		fmt.Sprintf(
			"Route this agent's traffic to provider %s at %s. The provider was not configured in your "+
				"managed config, so its use can redirect data; approve only if you intend this connection.",
			consent.Provider,
			host,
		)
}

// consentPathKey keys a consent's grant or decline by the file whose write it
// authorizes and the consent's identity, so a grant in one candidate cannot
// satisfy a sibling candidate that routes the same provider. The path leads, so
// a key never begins with a consent kind.
func consentPathKey(configPath string, consent readback.Consent) string {
	if consent.Kind == readback.ConsentAPIKey {
		return configPath + "\x00apikey\x00" + consent.Provider + "\x00" + consent.EnvVar + "\x00" + consent.Host
	}
	return configPath + "\x00provider\x00" + consent.Provider
}

// newStrictManagedConfigFinding builds the main managed-config finding for the
// pruned per-slug delta.
func newStrictManagedConfigFinding(configPath string, content []byte, requiresEnvVars []string) Finding {
	//exhaustruct:ignore // a managed-config finding carries no destinations or header names
	evidence := Evidence{
		Summary: "the session authored " + configPath,
		Channel: evidenceChannelReadback,
	}
	//exhaustruct:ignore // a managed-config write names no config key and never removes
	write := Write{
		Scope: ScopePerSlugUser,
		//exhaustruct:ignore // the sanitized content already holds placeholders, never a value
		ManagedConfig: &ManagedConfigWrite{
			Name:            filepath.Base(configPath),
			Content:         content,
			RequiresEnvVars: requiresEnvVars,
		},
		Text: "The per-slug user config scopes this agent config file, keyed by the repo slug, so it applies to every clone of the remote.",
	}
	//exhaustruct:ignore // EvidenceHash is stamped here
	return Finding{Evidence: evidence, Writes: []Write{write}, Kind: KindObservation}.withEvidenceHash()
}
