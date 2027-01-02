package transfer

// The consent any change of an opencode2 group the write-back compares whole
// takes: a permission ruleset group, a provider list, or the default agent.
// The question names each rule or provider the session adds, removes, or
// gives another value, and whether it reorders them, beside the old side,
// which the launch config must hold exactly as the baseline records.

import (
	"slices"
	"strconv"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configdecode"
)

// The group names a consent line puts before the changes it lists.
const (
	permissionGroupLabel   = "the permission rules"
	enabledProvidersLabel  = "the enabled providers"
	disabledProvidersLabel = "the disabled providers"
	defaultAgentLabel      = "the default agent"
)

// opencode2RulesetConsent is the consent any change of a permission ruleset
// group needs, the v2 rule list and the v1 rule map alike.
func opencode2RulesetConsent(
	_ opencode2Policy, keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) (Consent, bool) {
	effect, ok := groupConsentEffect(
		permissionGroupLabel, keyPath, node, ctx, permissionGroupChangesText,
	)
	return effect, ok
}

// opencode2ProviderListConsent is the consent any change of the
// enabled_providers or disabled_providers list needs.
func opencode2ProviderListConsent(
	_ opencode2Policy, keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) (Consent, bool) {
	label := enabledProvidersLabel
	if len(keyPath) == 1 && keyPath[0] == keyDisabledProviders {
		label = disabledProvidersLabel
	}
	effect, ok := groupConsentEffect(label, keyPath, node, ctx, providerListChangesText)
	return effect, ok
}

// opencode2DefaultAgentConsent is the consent a changed default agent needs.
func opencode2DefaultAgentConsent(
	_ opencode2Policy, keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) (Consent, bool) {
	effect, ok := groupConsentEffect(defaultAgentLabel, keyPath, node, ctx, defaultAgentChangesText)
	return effect, ok
}

// groupConsentEffect is a group consent: the change list, fed the old side and
// the session's whole value. ok is false when the launch config no longer
// holds exactly what the baseline recorded, or when the whole wording cannot
// be shown and named.
func groupConsentEffect(
	label string, keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
	changes func(old, candidate *configdecode.TransferValue) (string, bool),
) (Consent, bool) {
	old, verified := consentedGroupOldSide(keyPath, ctx)
	if !verified {
		return Consent{}, false
	}
	effectText, ok := changes(old, node)
	if !ok {
		return Consent{}, false
	}
	return Consent{
		Kind: ConsentGroup, Provider: "", Host: "", Integration: label, EnvVar: "", Effect: effectText,
	}, true
}

// consentedGroupOldSide is a group's old side for a consent: the launch
// config's value at keyPath, or nil when neither the launch config nor the
// baseline holds the group. ok is false when the launch config no longer
// holds exactly what the baseline recorded, since the change then cannot
// name the value it undoes.
func consentedGroupOldSide(keyPath []string, ctx *PolicyContext) (*configdecode.TransferValue, bool) {
	if ctx == nil {
		return nil, false
	}
	old := lookupMember(ctx.Current, keyPath...)
	comparison, _ := ctx.Baseline.Compare(keyPath, old)
	return old, comparison == NodeEqual
}

// consentShownText reports whether a consent line may print text whole: it
// passes the shown-text check and names something.
func consentShownText(text string) bool {
	return text != "" && shownText(text) == text
}

// quotedConsentValue is one VM-supplied value a consent line names: double
// quotes with the content escaped, since the verbs and separators structuring
// the line only appear outside the quotes.
func quotedConsentValue(value string) string {
	return strconv.Quote(value)
}

// namedSide is one value a consent line names: the key it sits under, its
// whole text, and the digest the two sides of a change compare.
type namedSide struct {
	key    string
	text   string
	digest string
}

// groupChangesText joins the phrases a consent line lists: each verb names its
// side's quoted values comma-joined, a changed value carries both of its
// spellings, and the reorder phrase completes the list. The old side comes
// first, so a changed rule reads as the value it was beside the value it now
// is. The sides arrive quoted (quotedConsentValue), so no value can imitate
// the separators or verbs. ok is false when the join names nothing or cannot
// be shown whole.
func groupChangesText(added, removed []string, changed []string, reorder string) (string, bool) {
	var phrases []string
	if len(removed) > 0 {
		phrases = append(phrases, "removes "+strings.Join(removed, ", "))
	}
	if len(added) > 0 {
		phrases = append(phrases, "adds "+strings.Join(added, ", "))
	}
	phrases = append(phrases, changed...)
	if reorder != "" {
		phrases = append(phrases, reorder)
	}
	text := strings.Join(phrases, ", ")
	if !consentShownText(text) {
		return "", false
	}
	return text, true
}

// permissionGroupChangesText writes a consent line's effect for a permission
// ruleset group, over the v2 rule list and the v1 rule map alike. ok is false
// when the group changed in a shape the line cannot name.
func permissionGroupChangesText(old, candidate *configdecode.TransferValue) (string, bool) {
	if candidate == nil {
		return "", false
	}
	switch candidate.Kind {
	case configdecode.TransferArray:
		return rulesetListChangesText(old, candidate)
	case configdecode.TransferObject:
		return rulesetMapChangesText(old, candidate)
	case configdecode.TransferString, configdecode.TransferNumber, configdecode.TransferBool,
		configdecode.TransferNull:
	}
	return "", false
}

// rulesetListChangesText writes the changes of a v2 rule list: each rule the
// session adds or removes, with a rule whose effect changed named on both
// sides, and reorders. ok is false when no side of the rule names the change.
func rulesetListChangesText(old, candidate *configdecode.TransferValue) (string, bool) {
	candidateRules, ok := ruleListSides(candidate)
	if !ok {
		return "", false
	}
	if old == nil {
		return groupChangesText(sideTexts(candidateRules), nil, nil, "")
	}
	if old.Kind != configdecode.TransferArray {
		return "", false
	}
	oldRules, ok := ruleListSides(old)
	if !ok {
		return "", false
	}
	added := addedSides(oldRules, candidateRules)
	removed := removedSides(oldRules, candidateRules)
	var reorder string
	if len(added) == 0 && len(removed) == 0 {
		if sameSidedValues(old, candidate) {
			return "", false
		}
		reorder = "reorders the rules"
	}
	return groupChangesText(added, removed, nil, reorder)
}

// ruleListSides names each rule of a v2 list as the consent line prints it.
// ok is false when a rule is no well-formed object the line can spell.
func ruleListSides(list *configdecode.TransferValue) ([]namedSide, bool) {
	if list == nil || list.Kind != configdecode.TransferArray {
		return nil, false
	}
	var rules []namedSide
	for _, element := range list.Elements {
		text, ok := permissionRuleText(element)
		if !ok {
			return nil, false
		}
		digest, err := valueDigest(element)
		if err != nil {
			return nil, false
		}
		rules = append(rules, namedSide{key: "", text: text, digest: digest})
	}
	return rules, true
}

// permissionRuleText is one v2 rule as a consent line names it: its effect,
// action, and resource, quoted as one value.
func permissionRuleText(rule *configdecode.TransferValue) (string, bool) {
	if rule == nil || rule.Kind != configdecode.TransferObject {
		return "", false
	}
	effect, action, resource := lookupChild(
		rule,
		keyEffect,
	), lookupChild(
		rule,
		keyAction,
	), lookupChild(
		rule,
		keyResource,
	)
	for _, side := range []*configdecode.TransferValue{effect, action, resource} {
		if side == nil || side.Kind != configdecode.TransferString {
			return "", false
		}
	}
	return quotedConsentValue(effect.Scalar + " " + action.Scalar + " " + resource.Scalar), true
}

// rulesetMapChangesText writes the changes of a v1 rule map: each rule the
// session adds or removes, each rule whose value changed by its old and new
// side, and reorders. ok is false when no side of the map names the change.
func rulesetMapChangesText(old, candidate *configdecode.TransferValue) (string, bool) {
	if (candidate == nil || candidate.Kind != configdecode.TransferObject) ||
		(old != nil && old.Kind != configdecode.TransferObject) {
		return "", false
	}
	if old == nil {
		return groupRulesAddedText(candidate)
	}
	return groupRulesDiffedText(old, candidate)
}

// groupRulesAddedText names a ruleset the session added whole: its rules only.
func groupRulesAddedText(candidate *configdecode.TransferValue) (string, bool) {
	candidateRules, ok := mapRuleSides(candidate)
	if !ok {
		return "", false
	}
	return groupChangesText(mapRuleTexts(candidateRules), nil, nil, "")
}

// groupRulesDiffedText names the changes a ruleset takes on its old side:
// each rule the candidate loses or holds with another value, each rule it
// adds, and reorders.
func groupRulesDiffedText(old, candidate *configdecode.TransferValue) (string, bool) {
	oldRules, ok := mapRuleSides(old)
	if !ok {
		return "", false
	}
	candidateRules, ok := mapRuleSides(candidate)
	if !ok {
		return "", false
	}
	removed, changed := mapRuleLosses(oldRules, candidateRules)
	added := mapRuleAdditions(oldRules, candidateRules)
	var reorder string
	if len(removed) == 0 && len(changed) == 0 && len(added) == 0 {
		if sameSidedValues(old, candidate) {
			return "", false
		}
		reorder = "reorders the rules"
	}
	return groupChangesText(added, removed, changed, reorder)
}

// mapRuleSides names each rule of a v1 ruleset map by the key it sits under,
// with each value's digest. ok is false when a value is not the shape the
// consent line spells, or when the map holds nothing to spell a value with.
func mapRuleSides(ruleset *configdecode.TransferValue) ([]namedSide, bool) {
	if ruleset == nil || ruleset.Kind != configdecode.TransferObject {
		return nil, false
	}
	var sides []namedSide
	for _, member := range ruleset.Members {
		text, ok := ruleValueSideText(member.Value)
		if !ok {
			return nil, false
		}
		digest, err := valueDigest(member.Value)
		if err != nil {
			return nil, false
		}
		sides = append(sides, namedSide{key: member.Key, text: text, digest: digest})
	}
	return sides, true
}

// mapRuleLosses names each rule the candidate lacks or holds with another
// value, in the old side's order: its key quoted, or its key and both values
// quoted around the change's words.
func mapRuleLosses(old, candidate []namedSide) ([]string, []string) {
	var removed, changed []string
	for _, side := range old {
		switch kept := mapRuleSideOf(candidate, side.key); {
		case kept == nil:
			removed = append(removed, quotedConsentValue(side.key)+": "+side.text)
		case kept.digest != side.digest:
			changed = append(changed, "changes "+quotedConsentValue(side.key)+" from "+
				side.text+" to "+kept.text)
		}
	}
	return removed, changed
}

// mapRuleAdditions names each rule the old side lacks, in the candidate's
// order: its key and value quoted.
func mapRuleAdditions(old, candidate []namedSide) []string {
	var added []string
	for _, side := range candidate {
		if mapRuleSideOf(old, side.key) == nil {
			added = append(added, quotedConsentValue(side.key)+": "+side.text)
		}
	}
	return added
}

// mapRuleTexts names each rule's key and value side, both quoted.
func mapRuleTexts(sides []namedSide) []string {
	texts := make([]string, len(sides))
	for index, side := range sides {
		texts[index] = quotedConsentValue(side.key) + ": " + side.text
	}
	return texts
}

// mapRuleSideOf is the named side side key sits under.
func mapRuleSideOf(sides []namedSide, key string) *namedSide {
	index := slices.IndexFunc(sides, func(side namedSide) bool { return side.key == key })
	if index < 0 {
		return nil
	}
	return &sides[index]
}

// addedSides names each candidate side the old side does not hold, in the
// candidate's order.
func addedSides(old, candidate []namedSide) []string {
	var added []string
	for _, side := range candidate {
		if !slices.ContainsFunc(old, func(existing namedSide) bool { return existing.digest == side.digest }) {
			added = append(added, side.text)
		}
	}
	return added
}

// removedSides names each old side the candidate does not hold, in the old
// side's order.
func removedSides(old, candidate []namedSide) []string {
	var removed []string
	for _, side := range old {
		if !slices.ContainsFunc(candidate, func(existing namedSide) bool { return existing.digest == side.digest }) {
			removed = append(removed, side.text)
		}
	}
	return removed
}

// sideTexts names each side.
func sideTexts(sides []namedSide) []string {
	texts := make([]string, len(sides))
	for index, side := range sides {
		texts[index] = side.text
	}
	return texts
}

// sameSidedValues reports whether two values encode to the same text.
func sameSidedValues(first, second *configdecode.TransferValue) bool {
	firstDigest, firstErr := valueDigest(first)
	secondDigest, secondErr := valueDigest(second)
	return firstErr == nil && secondErr == nil && firstDigest == secondDigest
}

// ruleValueSideText is a v1 rule value as a consent line names it: its effect
// word quoted, or its per-resource entries quoted and braced, so the sides
// stay readable beside one another.
func ruleValueSideText(value *configdecode.TransferValue) (string, bool) {
	if value == nil {
		return "", false
	}
	text, ok := permissionValueText(value)
	if !ok {
		return "", false
	}
	if value.Kind == configdecode.TransferObject {
		return "{" + text + "}", true
	}
	return text, true
}

// permissionValueText is a v1 rule value on a consent line: a quoted effect
// word, or, for a per-resource table, each quoted resource with its quoted
// effect. ok is false when a value is not a string under the reviewed shape,
// or the entries cannot be shown whole.
func permissionValueText(value *configdecode.TransferValue) (string, bool) {
	switch value.Kind {
	case configdecode.TransferString:
		return quotedConsentValue(value.Scalar), true
	case configdecode.TransferObject:
		var resources []string
		for _, member := range value.Members {
			if member.Value.Kind != configdecode.TransferString {
				return "", false
			}
			resources = append(resources, quotedConsentValue(member.Key)+" = "+quotedConsentValue(member.Value.Scalar))
		}
		effect := strings.Join(resources, ", ")
		if !consentShownText(effect) {
			return "", false
		}
		return effect, true
	case configdecode.TransferArray, configdecode.TransferNumber, configdecode.TransferBool,
		configdecode.TransferNull:
	}
	return "", false
}

// providerListChangesText writes the changes of an enabled_providers or
// disabled_providers list: each provider the session adds or removes, and
// reorders. ok is false when the list does not hold plain provider ids.
func providerListChangesText(old, candidate *configdecode.TransferValue) (string, bool) {
	candidateProviders, ok := providerListTexts(candidate)
	if !ok {
		return "", false
	}
	if old == nil {
		return groupChangesText(candidateProviders, nil, nil, "")
	}
	if old.Kind != configdecode.TransferArray {
		return "", false
	}
	oldProviders, ok := providerListTexts(old)
	if !ok {
		return "", false
	}
	added := addedProviders(oldProviders, candidateProviders)
	removed := removedProviders(oldProviders, candidateProviders)
	if len(added) == 0 && len(removed) == 0 {
		if sameSidedValues(old, candidate) {
			return "", false
		}
		return groupChangesText(nil, nil, nil, "reorders the providers")
	}
	return groupChangesText(added, removed, nil, "")
}

// providerListTexts spells each element of a provider list quoted, false when
// an element is not a string.
func providerListTexts(list *configdecode.TransferValue) ([]string, bool) {
	if list == nil || list.Kind != configdecode.TransferArray {
		return nil, false
	}
	var providers []string
	for _, element := range list.Elements {
		if element.Kind != configdecode.TransferString {
			return nil, false
		}
		providers = append(providers, quotedConsentValue(element.Scalar))
	}
	return providers, true
}

// addedProviders names each provider the old list does not hold, in the
// candidate's order.
func addedProviders(old, candidate []string) []string {
	var added []string
	for _, provider := range candidate {
		if !slices.Contains(old, provider) {
			added = append(added, provider)
		}
	}
	return added
}

// removedProviders names each provider the candidate lacks, in the old side's
// order.
func removedProviders(old, candidate []string) []string {
	var removed []string
	for _, provider := range old {
		if !slices.Contains(candidate, provider) {
			removed = append(removed, provider)
		}
	}
	return removed
}

// defaultAgentChangesText writes a consent line's effect for a changed
// default agent: its old and new word, quoted.
func defaultAgentChangesText(old, candidate *configdecode.TransferValue) (string, bool) {
	if candidate == nil || candidate.Kind != configdecode.TransferString {
		return "", false
	}
	if old == nil {
		return groupChangesText([]string{quotedConsentValue(candidate.Scalar) + " as the default agent"}, nil, nil, "")
	}
	if old.Kind != configdecode.TransferString || old.Scalar == candidate.Scalar {
		return "", false
	}
	changed := "changes from " + quotedConsentValue(old.Scalar) + " to " + quotedConsentValue(candidate.Scalar)
	return groupChangesText(nil, nil, []string{changed}, "")
}
