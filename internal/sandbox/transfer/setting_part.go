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
}

// parts divides document into its parts, in document order.
func (t rowTable) parts(document *configdecode.TransferDocument) []settingPart {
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
			part := t.partAt(decisive, memberPath, member.Value, document)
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
// meaning.
func writeBackParts(policy WriteBackPolicy, document *configdecode.TransferDocument) []settingPart {
	tabled, ok := policy.(tabledPolicy)
	if !ok {
		return nil
	}
	parts := tabled.table().parts(document)
	switch policy.Name() {
	case opencode2PolicyName:
		return groupOpenCode2MCP(parts, document)
	case codexPolicyName:
		return groupCodexSecurityParts(parts)
	default:
		return parts
	}
}

func mergeSettingPart(target *settingPart, addition settingPart) {
	target.effect = strongestEffect([]settingEffect{target.effect, addition.effect})
	target.paths = append(target.paths, addition.paths...)
	target.nodes = append(target.nodes, addition.nodes...)
	target.effects = append(target.effects, addition.effects...)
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
	decisive policyRow, keyPath []string, node *configdecode.TransferValue, document *configdecode.TransferDocument,
) settingPart {
	effects := []settingEffect{t.effectOf(keyPath, node, document)}
	if decisive.part.whole {
		effects = t.effectsWithin(keyPath, node, document)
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
	keyPath []string, node *configdecode.TransferValue, document *configdecode.TransferDocument,
) []settingEffect {
	effects := []settingEffect{t.effectOf(keyPath, node, document)}
	for _, member := range node.Members {
		effects = append(effects, t.effectsWithin(append(slices.Clone(keyPath), member.Key), member.Value, document)...)
	}
	for _, element := range node.Elements {
		effects = append(effects, t.effectsWithin(keyPath, element, document)...)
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
