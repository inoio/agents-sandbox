package transfer

// gomutants:disable-regexp ^\s*return\sundecided$ RETURN_ZERO reason="undecided is the zero settingEffect, so RETURN_ZERO compiles to the identical value"

import (
	"slices"

	"github.com/inoio/agents-sandbox/internal/configdecode"
)

// What leaving a part out changes, as a warning beside the choice.
const (
	restrictionMissing      = "the restriction is then missing in the sandbox"
	restrictionMaybeMissing = "if it restricts the agent, that restriction is then missing in the sandbox"
	formatterMayRun         = "a formatter it switches off then runs if another config switches formatters on"
	pluginMayRun            = "a plugin it switches off can then be on again"
)

// LeftOutMaybeMissing is the generic warning an undecided part carries: what it
// does for the agent is not judged, so its restriction may be missing when the
// part is left out. It is the one left-out warning the dialog may treat as
// boilerplate and drop.
const LeftOutMaybeMissing = restrictionMaybeMissing

// partRule says how an import divides what a row matches.
type partRule struct {
	// whole keeps everything below the row's path in one part.
	whole bool
	// joint puts the row's path into one part with the other joint rows' paths.
	joint bool
	// mcpServer marks the entry of an MCP server, which other settings may name.
	mcpServer bool
	// warning is what leaving the value out changes, empty for the general one.
	warning func(node *configdecode.TransferValue) string
}

// PartSelection names one setting part by all of its paths, or by the changed
// paths a selection line shows of a joint part.
type PartSelection struct {
	Paths [][]string
}

// WriteBackSelection is the parts a write-back accepts. A nil selection keeps
// every eligible changed part; a non-nil selection with no parts keeps none.
type WriteBackSelection struct {
	//exhaustruct:optional
	Parts []PartSelection
}

// dividedByRows is the rule of a row that states none: what it matches is
// divided further where the table has rows below it.
var dividedByRows = partRule{whole: false, joint: false, mcpServer: false, warning: nil}

// asOnePart returns the row as one part with everything below its path.
func (r policyRow) asOnePart() policyRow {
	r.part.whole = true
	return r
}

// asJointPart returns the row as one part with the table's other joint rows.
func (r policyRow) asJointPart() policyRow {
	r.part.joint = true
	return r
}

// asMCPServer returns the row as the one part of an MCP server's entry.
func (r policyRow) asMCPServer(effect rowEffect) policyRow {
	r.part.mcpServer = true
	return r.asOnePart().havingEffect(effect)
}

// leftOutWarning returns the row with its own warning for leaving a value out.
func (r policyRow) leftOutWarning(warning func(node *configdecode.TransferValue) string) policyRow {
	r.part.warning = warning
	return r
}

// settingPart is the smallest piece of a config that is valid alone, which an
// import takes over or leaves out and a write-back selects as a whole.
type settingPart struct {
	// paths are the members to remove when the part is left out.
	paths [][]string
	nodes []*configdecode.TransferValue
	// effects are the effect of each path and node, aligned with them.
	effects []settingEffect
	// effect is the strongest effect of anything the part holds.
	effect settingEffect
	// leftOut warns what leaving the part out changes; empty when there is
	// nothing to warn about.
	leftOut string
	// mcpServer is the name of the MCP server the part configures, or empty.
	mcpServer string
	// savedTogether is whether a write-back writes every changed member of the
	// part or none.
	savedTogether bool
	// unreviewed marks a write-back part the policy has not reviewed, whose
	// changed value is offered as an asked line.
	unreviewed bool
}

// parts divides document into its parts, in document order.
func (t rowTable) parts(document *configdecode.TransferDocument) []settingPart {
	return t.partsWithEffect(document, document)
}

// partsWithEffect divides document into its parts, judging each setting's
// effect against effectDocument, which may hold the other files of its unit.
func (t rowTable) partsWithEffect(
	document, effectDocument *configdecode.TransferDocument,
) []settingPart {
	var parts []settingPart
	joint := -1 // gomutants:disable INTEGER_INCREMENT reason="any negative index means there is no joint part yet"
	var divide func(keyPath []string, node *configdecode.TransferValue)
	divide = func(keyPath []string, node *configdecode.TransferValue) {
		for _, member := range node.Members {
			memberPath := append(slices.Clone(keyPath), member.Key)
			decisive := t.decidingRow(memberPath)
			if t.dividesBelow(decisive, memberPath) && len(member.Value.Members) > 0 {
				divide(memberPath, member.Value)
				continue
			}
			part := t.partAt(decisive, memberPath, member.Value, effectDocument)
			switch {
			case !decisive.part.joint:
				parts = append(parts, part)
			case joint < 0:
				joint = len(parts)
				parts = append(parts, part)
			default:
				mergeSettingPart(&parts[joint], part)
			}
		}
	}
	divide(nil, document.Root)
	return parts
}

// writeBackParts returns the policy's setting parts for a save. OpenCode 2's
// MCP configuration is one save part, even though import reviews each server;
// codex's security settings are one save part, since they change each other's
// meaning; a new provider is grouped with the model that uses it.
func writeBackParts(
	policy WriteBackPolicy, document *configdecode.TransferDocument,
	baseline EffectFingerprint, current *configdecode.TransferDocument,
) []settingPart {
	tabled, ok := policy.(tabledPolicy)
	if !ok {
		return nil
	}
	parts := tabled.table().parts(document)
	switch policy.Name() {
	case opencode2PolicyName:
		return groupOpenCode2MCP(parts, document)
	case codexPolicyName:
		return groupCodexModelSwitchParts(
			groupCodexNewProviderParts(groupCodexSecurityParts(parts), document, baseline, current),
			baseline,
		)
	case claudeCodePolicyName:
		return groupClaudeNewProviderParts(parts, document, baseline, current)
	default:
		return parts
	}
}

// groupNewProviderParts returns parts with primary replaced by merged and every
// consumed part left out.
func groupNewProviderParts(
	parts []settingPart, primary int, merged settingPart, consumed map[int]bool,
) []settingPart {
	merged.savedTogether = true
	// gomutants:disable-next-line ARITHMETIC_BASE,INVERT_NEGATIVES,INTEGER_INCREMENT reason="only the capacity hint of the result slice changes"
	grouped := make([]settingPart, 0, len(parts)-len(consumed))
	for index, part := range parts {
		if consumed[index] {
			continue
		}
		if index == primary {
			part = merged
		}
		grouped = append(grouped, part)
	}
	return grouped
}

// groupClaudeNewProviderParts puts a new claude-code provider's endpoint, key
// and model into one save part, saved together.
func groupClaudeNewProviderParts(
	parts []settingPart, document *configdecode.TransferDocument,
	baseline EffectFingerprint, current *configdecode.TransferDocument,
) []settingPart {
	if !claudeProviderIsNew(baseline, current) || !claudeProviderCredentialPresent(document) {
		return parts
	}
	provider := -1 // gomutants:disable INTEGER_DECREMENT,INTEGER_INCREMENT reason="any negative index means there is no provider part yet"
	model := -1    // gomutants:disable INTEGER_DECREMENT,INTEGER_INCREMENT reason="any negative index means there is no model part yet"
	for index, part := range parts {
		if claudeProviderPart(part) {
			provider = index
		}
		if len(part.paths) == 1 && slices.Equal(part.paths[0], []string{keyModel}) {
			model = index
		}
	}
	if provider < 0 {
		return parts
	}
	merged := parts[provider] //nolint:gosec // provider is an index from range parts, checked against -1
	consumed := map[int]bool{}
	// gomutants:disable-next-line EXPRESSION_REMOVE reason="a part cannot be both the provider part and the model part, so model != provider holds whenever model >= 0"
	if model >= 0 && model != provider {
		mergeSettingPart(&merged, parts[model]) //nolint:gosec // model is an index from range parts, checked against 0
		consumed[model] = true
	}
	return groupNewProviderParts(parts, provider, merged, consumed)
}

func claudeProviderPart(part settingPart) bool {
	for _, path := range part.paths {
		if len(path) == 2 && path[0] == keyEnv &&
			slices.Contains([]string{keyAnthropicAPIKey, keyAnthropicAuthToken, keyAnthropicBaseURL}, path[1]) {
			return true
		}
	}
	return false
}

// groupCodexNewProviderParts puts a new codex provider's entry, the
// model_provider that uses it and its model into one save part, saved together.
func groupCodexNewProviderParts(
	parts []settingPart, document *configdecode.TransferDocument,
	baseline EffectFingerprint, current *configdecode.TransferDocument,
) []settingPart {
	primary := codexNewProviderPrimary(parts, document, baseline, current)
	if primary < 0 {
		return parts
	}
	merged, consumed := codexMergedProviderPart(parts, primary)
	return groupNewProviderParts(parts, primary, merged, consumed)
}

func codexNewProviderPrimary(
	parts []settingPart, document *configdecode.TransferDocument,
	baseline EffectFingerprint, current *configdecode.TransferDocument,
) int {
	providerKey := codexConfigUnit().ProviderKey
	selected := ""
	if configured := lookupMember(document, keyCodexModelProvider); configured != nil &&
		configured.Kind == configdecode.TransferString {
		selected = configured.Scalar
	}
	primary := -1
	for index, part := range parts {
		if len(part.paths) != 1 || len(part.paths[0]) != 2 || part.paths[0][0] != providerKey ||
			!codexProviderIsNew(baseline, current, part.paths[0][1]) {
			continue
		}
		parts[index].savedTogether = true
		if part.paths[0][1] == selected {
			primary = index
		}
	}
	return primary
}

func codexMergedProviderPart(parts []settingPart, primary int) (settingPart, map[int]bool) {
	consumed := map[int]bool{}
	merged := parts[primary]
	for index, candidate := range parts {
		if !codexModelUsingProvider(candidate) {
			continue
		}
		mergeSettingPart(&merged, candidate)
		consumed[index] = true
	}
	return merged, consumed
}

func codexModelUsingProvider(part settingPart) bool {
	if len(part.paths[0]) != 1 {
		return false
	}
	name := part.paths[0][0]
	return name == keyCodexModelProvider || name == keyModel || name == "review_model"
}

func mergeSettingPart(target *settingPart, addition settingPart) {
	target.effect = strongestEffect([]settingEffect{target.effect, addition.effect})
	target.paths = append(target.paths, addition.paths...)
	target.nodes = append(target.nodes, addition.nodes...)
	target.effects = append(target.effects, addition.effects...)
	target.unreviewed = target.unreviewed || addition.unreviewed
}

// groupCodexSecurityParts puts codex's sandbox mode, approval policy and web
// search into one save part, saved together.
func groupCodexSecurityParts(parts []settingPart) []settingPart {
	var first int
	hasFirst := false
	grouped := make([]settingPart, 0, len(parts))
	for _, part := range parts {
		if !isCodexSecurityPart(part) {
			grouped = append(grouped, part)
			continue
		}
		part.savedTogether = true
		if !hasFirst {
			first = len(grouped)
			hasFirst = true
			grouped = append(grouped, part)
			continue
		}
		mergeSettingPart(&grouped[first], part)
	}
	return grouped
}

// groupCodexModelSwitchParts puts a switched model_provider into one save part
// with the models and review models the session changed, saved together: the
// model id names the provider that serves it, so neither saves alone.
func groupCodexModelSwitchParts(parts []settingPart, baseline EffectFingerprint) []settingPart {
	switched := -1 // gomutants:disable INTEGER_DECREMENT,INTEGER_INCREMENT reason="any negative index means there is no switch part yet"
	for index, part := range parts {
		if len(part.paths) == 1 && slices.Equal(part.paths[0], []string{keyCodexModelProvider}) {
			// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="an earlier index is the same part; the later one is the one the group sees"
			switched = index
		}
	}
	if switched < 0 || !codexPartChanged(parts[switched], baseline) {
		return parts
	}
	switchedPart := parts[switched]
	consumed := map[int]bool{}
	for index, candidate := range parts {
		if index == switched || !codexModelUsingProvider(candidate) || !codexPartChanged(candidate, baseline) {
			continue
		}
		mergeSettingPart(&switchedPart, candidate)
		consumed[index] = true
	}
	switchedPart.savedTogether = true
	return groupNewProviderParts(parts, switched, switchedPart, consumed)
}

// codexPartChanged reports whether a part's first path differs from what the
// baseline records.
func codexPartChanged(part settingPart, baseline EffectFingerprint) bool {
	if len(part.paths) == 0 || len(part.nodes) == 0 {
		return false
	}
	comparison, _ := baseline.Compare(part.paths[0], part.nodes[0])
	return comparison != NodeEqual
}

func isCodexSecurityPart(part settingPart) bool {
	if len(part.paths) != 1 || len(part.paths[0]) != 1 {
		return false
	}
	return slices.Contains(
		[]string{keyCodexSandboxMode, keyCodexApprovalPolicy, keyCodexWebSearch}, part.paths[0][0],
	)
}

func groupOpenCode2MCP(parts []settingPart, document *configdecode.TransferDocument) []settingPart {
	var mcpParts []settingPart
	for _, part := range parts {
		if part.underMCP() {
			mcpParts = append(mcpParts, part)
		}
	}
	if len(mcpParts) == 0 {
		return parts
	}

	effects := make([]settingEffect, 0, len(mcpParts))
	for _, part := range mcpParts {
		effects = append(effects, part.effect)
	}
	effect := strongestEffect(effects)
	mcp := settingPart{
		paths: [][]string{{keyMCP}}, nodes: []*configdecode.TransferValue{lookupMember(document, keyMCP)},
		effects: []settingEffect{effect}, effect: effect, leftOut: "", mcpServer: "", savedTogether: false,
		unreviewed: false,
	}

	var grouped []settingPart
	inserted := false
	for _, part := range parts {
		if part.underMCP() {
			if !inserted {
				grouped = append(grouped, mcp)
				inserted = true
			}
			continue
		}
		grouped = append(grouped, part)
	}
	return grouped
}

func (part settingPart) underMCP() bool {
	return slices.ContainsFunc(part.paths, func(path []string) bool { return PathWithin(path, []string{keyMCP}) })
}

func (part settingPart) containsChange(change []string) bool {
	return slices.ContainsFunc(part.paths, func(path []string) bool {
		return PathWithin(change, path)
	})
}

func (selection WriteBackSelection) selects(part settingPart, changes [][]string) bool {
	offered := offeredPartPaths(part, changes)
	if len(offered) == 0 {
		return false
	}
	return slices.ContainsFunc(selection.Parts, func(selected PartSelection) bool {
		return samePathSet(selected.Paths, part.paths) || samePathSet(selected.Paths, offered)
	})
}

func samePathSet(first, second [][]string) bool {
	orderedFirst := slices.Clone(first)
	slices.SortFunc(orderedFirst, slices.Compare)
	orderedSecond := slices.Clone(second)
	slices.SortFunc(orderedSecond, slices.Compare)
	return slices.EqualFunc(orderedFirst, orderedSecond, slices.Equal[[]string])
}

func offeredPartPaths(part settingPart, changes [][]string) [][]string {
	var offered [][]string
	for _, path := range part.paths {
		if slices.ContainsFunc(changes, func(change []string) bool { return PathWithin(change, path) }) {
			offered = append(offered, path)
		}
	}
	return offered
}

func selectedWriteBackChanges(
	selection *WriteBackSelection, parts []settingPart, changes [][]string,
) [][]string {
	if selection == nil {
		return changes
	}
	return slices.DeleteFunc(slices.Clone(changes), func(change []string) bool {
		return !slices.ContainsFunc(parts, func(part settingPart) bool {
			return part.containsChange(change) && selection.selects(part, changes)
		})
	})
}

// dividesBelow reports whether the members below keyPath, which decisive
// matches, are parts of their own.
func (t rowTable) dividesBelow(decisive policyRow, keyPath []string) bool {
	return !decisive.deeper && !decisive.part.whole && slices.ContainsFunc(t.rows, func(candidate policyRow) bool {
		return len(candidate.path) > len(keyPath) && candidate.spells(keyPath)
	})
}

func (t rowTable) partAt(
	decisive policyRow, keyPath []string, node *configdecode.TransferValue,
	effectDocument *configdecode.TransferDocument,
) settingPart {
	effects := []settingEffect{t.effectOf(keyPath, node, effectDocument)}
	if decisive.part.whole {
		effects = t.effectsWithin(keyPath, node, effectDocument)
	}
	effect := strongestEffect(effects)
	part := settingPart{
		paths:         [][]string{keyPath},
		nodes:         []*configdecode.TransferValue{node},
		effects:       []settingEffect{effect},
		effect:        effect,
		leftOut:       "",
		mcpServer:     "",
		savedTogether: false,
		unreviewed:    false,
	}
	if decisive.part.mcpServer {
		part.mcpServer = keyPath[len(keyPath)-1]
	}
	if decisive.part.warning != nil {
		part.leftOut = decisive.part.warning(node)
	}
	switch {
	case part.leftOut != "":
	case slices.ContainsFunc(effects, func(effect settingEffect) bool { return effect.kind == EffectRestricts }):
		part.leftOut = restrictionMissing
	case part.effect.kind == EffectUndecided && !part.effect.askAlways:
		part.leftOut = restrictionMaybeMissing
	}
	return part
}

// effectsWithin are the effects of the value at keyPath and of everything below
// it. An array's elements share its path, as in the walk.
func (t rowTable) effectsWithin(
	keyPath []string, node *configdecode.TransferValue, effectDocument *configdecode.TransferDocument,
) []settingEffect {
	effects := []settingEffect{t.effectOf(keyPath, node, effectDocument)}
	for _, member := range node.Members {
		effects = append(effects, t.effectsWithin(
			append(slices.Clone(keyPath), member.Key), member.Value, effectDocument)...)
	}
	for _, element := range node.Elements {
		effects = append(effects, t.effectsWithin(keyPath, element, effectDocument)...)
	}
	return effects
}

// effectStrength orders the effects by what decides about a part that has
// several, strongest first.
var effectStrength = []EffectKind{
	EffectRunsProgram, EffectUndecided, EffectLoosens, EffectRestricts, EffectHarmless,
}

// strongestEffect returns the effect that decides about a part; a warning the
// user has to read wins over every other.
func strongestEffect(effects []settingEffect) settingEffect {
	for _, effect := range effects {
		if effect.askAlways {
			return effect
		}
	}
	rank := func(effect settingEffect) int { return slices.Index(effectStrength, effect.kind) }
	return slices.MinFunc(effects, func(first, second settingEffect) int { return rank(first) - rank(second) })
}

// mentionedBy returns the parts, of any file of the unit, that refer to the MCP
// server p configures and stay when p is left out; none for a part that is no
// server. What refers to a server is what the reference check says
// (ReferencesOmittedEntry).
func (p settingPart) mentionedBy(policy TransferPolicy, parts []settingPart) []int {
	if p.mcpServer == "" {
		return nil
	}
	var mentioning []int
	for index, other := range parts {
		if other.mcpServer != p.mcpServer && ReferencesOmittedEntry(policy, other.document(), p.paths) {
			mentioning = append(mentioning, index)
		}
	}
	return mentioning
}

// document holds the part and the tables above it, nothing else.
func (p settingPart) document() *configdecode.TransferDocument {
	root := objectValue()
	for index, path := range p.paths {
		table := root
		for _, key := range path[:len(path)-1] {
			child := lookupChild(table, key)
			if child == nil {
				child = objectValue()
				table.Members = append(table.Members, memberOf(key, child))
			}
			table = child
		}
		table.Members = append(table.Members, memberOf(path[len(path)-1], p.nodes[index]))
	}
	//exhaustruct:ignore // the check reads the tree only
	return &configdecode.TransferDocument{Root: root}
}

func objectValue() *configdecode.TransferValue {
	//exhaustruct:ignore // an empty table holds nothing else
	return &configdecode.TransferValue{Kind: configdecode.TransferObject}
}

func memberOf(key string, value *configdecode.TransferValue) configdecode.TransferMember {
	//exhaustruct:ignore // the check reads no offset
	return configdecode.TransferMember{Key: key, Value: value}
}

// mcpServerCommands are the members of an MCP server's entry that name a
// command: the server itself, or one that prints the headers of a remote server
// (claude-code, codex).
var mcpServerCommands = []string{"command", "headersHelper", "http_headers_helper"}

// mcpServerEffect judges an MCP server by its entry. A remote one runs nothing
// here, but nobody reviewed what it offers the agent.
func mcpServerEffect(
	_ []string, node *configdecode.TransferValue, _ *configdecode.TransferDocument,
) settingEffect {
	if slices.ContainsFunc(mcpServerCommands, func(name string) bool { return lookupChild(node, name) != nil }) {
		return runsProgram("runs a program")
	}
	return undecided
}

func leftOutFormatters(node *configdecode.TransferValue) string {
	if node.Kind == configdecode.TransferObject && !onlyAddsFormatters(node) {
		return formatterMayRun
	}
	return ""
}

func leftOutPlugins(node *configdecode.TransferValue) string {
	if slices.ContainsFunc(node.Elements, mayDisablePlugins) {
		return pluginMayRun
	}
	return ""
}
