//deadcode:ignore reason="the import summary (#1458, step 2) reads the parts; until then only tests do"
package transfer

// gomutants:disable-regexp ^\s*return\sundecided$ RETURN_ZERO reason="undecided is the zero settingEffect, so RETURN_ZERO compiles to the identical value"

import (
	"regexp"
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
// import takes over or leaves out as a whole.
type settingPart struct {
	// paths are the members to remove when the part is left out.
	paths [][]string
	nodes []*configdecode.TransferValue
	// effect is the strongest effect of anything the part holds.
	effect settingEffect
	// leftOut warns what leaving the part out changes; empty when there is
	// nothing to warn about.
	leftOut string
	// mcpServer is the name of the MCP server the part configures, or empty.
	mcpServer string
}

// parts divides document into its parts, in document order.
func (t rowTable) parts(document *configdecode.TransferDocument) []settingPart {
	var parts []settingPart
	joint := -1 // gomutants:disable INTEGER_INCREMENT reason="any negative index means there is no joint part yet"
	var divide func(keyPath []string, node *configdecode.TransferValue)
	divide = func(keyPath []string, node *configdecode.TransferValue) {
		for _, member := range node.Members {
			memberPath := append(slices.Clone(keyPath), member.Key)
			decisive := t.rowFor(memberPath)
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
				// Joint rows are all harmless, so the first one's effect holds.
				parts[joint].paths = append(parts[joint].paths, part.paths...)
				parts[joint].nodes = append(parts[joint].nodes, part.nodes...)
			}
		}
	}
	divide(nil, document.Root)
	return parts
}

// rowFor is the first row that matches keyPath, or an empty one, which decides
// nothing.
func (t rowTable) rowFor(keyPath []string) policyRow {
	for _, candidate := range t.rows {
		if candidate.matches(keyPath) {
			return candidate
		}
	}
	return rowAndBelow(nil)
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
	part := settingPart{
		paths:     [][]string{keyPath},
		nodes:     []*configdecode.TransferValue{node},
		effect:    strongestEffect(effects),
		leftOut:   "",
		mcpServer: "",
	}
	if decisive.part.mcpServer {
		part.mcpServer = keyPath[len(keyPath)-1]
	}
	if decisive.part.warning != nil {
		part.leftOut = decisive.part.warning(node)
	}
	switch {
	case part.leftOut != "":
	case slices.ContainsFunc(effects, func(effect settingEffect) bool { return effect.kind == effectRestricts }):
		part.leftOut = restrictionMissing
	case part.effect.kind == effectUndecided:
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
var effectStrength = []effectKind{
	effectRunsProgram, effectUndecided, effectLoosens, effectRestricts, effectHarmless,
}

func strongestEffect(effects []settingEffect) settingEffect {
	return slices.MinFunc(effects, func(first, second settingEffect) int {
		return slices.Index(effectStrength, first.kind) - slices.Index(effectStrength, second.kind)
	})
}

// mentionedBy returns the parts, of any file of the unit, that hold the name of
// the MCP server p configures and stay when p is left out; none for a part that
// is no server, whose empty name matches nothing. A harmless setting names no
// server.
func (p settingPart) mentionedBy(parts []settingPart) []settingPart {
	words := wordVariants([]string{p.mcpServer})
	var mentioning []settingPart
	for _, other := range parts {
		if other.mcpServer != p.mcpServer && other.effect.kind != effectHarmless && other.holds(words) {
			mentioning = append(mentioning, other)
		}
	}
	return mentioning
}

// holds reports whether one of words stands in the part's values or, unless the
// part is a server and its key that server's name, in its own key.
func (p settingPart) holds(words []*regexp.Regexp) bool {
	namedByKey := p.mcpServer == "" && slices.ContainsFunc(p.paths, func(path []string) bool {
		return holdsWord(path[len(path)-1], words)
	})
	return namedByKey || slices.ContainsFunc(p.nodes, func(node *configdecode.TransferValue) bool {
		return referencesWords(node, words)
	})
}

// mcpServerCommands are the members of an MCP server's entry that name a
// command: the server itself, or one that prints the headers of a remote server
// (claude-code, codex).
var mcpServerCommands = []string{"command", "headersHelper", "http_headers_helper"}

// mcpServerEffect judges an MCP server by its entry. A remote one runs nothing
// here, but nobody reviewed what it offers the agent.
func mcpServerEffect(node *configdecode.TransferValue, _ *configdecode.TransferDocument) settingEffect {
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
