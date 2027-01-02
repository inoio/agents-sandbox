package transfer

// gomutants:disable-regexp ^\s*return\s(allow\(\)|undecided|CompareNone)$ RETURN_ZERO reason="allow() is the zero Decision, undecided the zero settingEffect, and CompareNone the zero CompareMode, so RETURN_ZERO compiles to the identical value"

import (
	"math"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer/versions"
)

// piPolicyName is pi's registry name in the transfer policy table.
const piPolicyName = "pi"

// The words pi's lists carry beside the other policies' lists, so the rows
// share one spelling and the tables stay data.
const (
	piLevelHigh    = "high"
	piLevelLow     = "low"
	piLevelMedium  = "medium"
	piLevelOff     = "off"
	piToolBash     = "bash"
	piToolCodemode = "codemode"
	piToolSearch   = "tool_search"
	piAsk          = "ask"
	piAlways       = "always"
	piNever        = "never"
	piIDOpenAI     = "openai"
)

// piBuiltinProviders pins getBuiltinProviders()'s sorted ids at
// @earendil-works/pi-ai@1.12.0: the keys of MODELS in its dist/models.generated.js.
// A settings row that names any other id asks about the import, never refuses.
var piBuiltinProviders = []string{
	"amazon-bedrock", "ant-ling", "anthropic", azureProvider, "baseten", "cerebras",
	"cloudflare-ai-gateway", "cloudflare-workers-ai", "deepseek", "fireworks",
	"github-copilot", "google", "google-ai-ultra", "google-vertex", "groq",
	"huggingface", "kimi-coding", "meta", "minimax", "minimax-cn", "mistral",
	"moonshotai", "moonshotai-cn", "nvidia", piIDOpenAI, "openai-codex", "opencode",
	"opencode-go", "openrouter", "qwen-token-plan", "qwen-token-plan-cn",
	"qwen-token-plan-individual", "qwen-token-plan-individual-cn", "radius",
	"together", "typesafe", "vercel-ai-gateway", "xai", "xiaomi",
	"xiaomi-token-plan-ams", "xiaomi-token-plan-cn", "xiaomi-token-plan-sgp",
	"zai", "zai-coding-cn",
}

// maxPiJSONInt is 2^53-1, the largest integer value the pinned pi schema bounds
// the compaction tables carry.
const maxPiJSONInt = 9_007_199_254_740_991.0

var (
	// piThinkingLevels is $defs/ModelThinkingLevel from the pinned pi schema,
	// sorted.
	piThinkingLevels = []string{piLevelOff, "minimal", piLevelLow, piLevelMedium, piLevelHigh, "xhigh", "max"}
	// piBuiltinExtensions are pi's built-in extension ids (pi's customization
	// docs: builtin:mcp, builtin:llama.cpp, builtin:codemode,
	// builtin:tool-search), sorted.
	piBuiltinExtensions = []string{
		"builtin:codemode", "builtin:llama.cpp", "builtin:mcp", "builtin:tool-search",
	}
	// piBuiltInToolNames are pi's own tools plus the tool names its built-in
	// extensions register inactive: allToolNames in pi-coding-agent 1.12.0
	// dist/core/tools/index.js (bash, powershell, edit, write, grep, find, ls,
	// read), CODEMODE_TOOL_NAME (dist/extensions/codemode/tool.js) and
	// TOOL_SEARCH_TOOL_NAME (dist/extensions/tool-search/tool.js), sorted.
	piBuiltInToolNames = []string{
		piToolBash, piToolCodemode, "edit", "find", "grep", "ls", "powershell", "read", piToolSearch, "write",
	}
)

// piModelTerm matches the model reference pi starts up with: the id or glob
// shapes --models bears (exact ids, fuzzy matches, case-insensitive globs),
// behind a thinking suffix when one stands there. The colon itself is part of
// the ids, so the grammar is piProviderModelID's beside the glob characters,
// and a suffix of one id adds no second form.
var piModelTermPattern = regexp.MustCompile(`^[A-Za-z0-9.?*~][A-Za-z0-9._~*/:?-]{0,127}$`)

// piModelGlob reports whether a term carries the glob characters pi's model
// patterns resolve with (minimatch `*` and `?` case-insensitively,
// resolveModelScopeFromModels): no id pi matches exact carries one, so a glob
// defaultModel refuses and a glob list entry asks instead of being taken over.
func piModelGlob(term string) bool {
	return strings.ContainsAny(term, "*?")
}

// piReviewModelKey matches a per-model key: a model id with no glob and no
// token run, of the shape pi matches when it resolves a thinking-level key.
// Whether the provider behind it is reviewed decides the piModelThinking
// rows, so the setting follows the providers import.
func piReviewModelKey(key string) bool {
	return piProviderModelID.MatchString(key) && !piTokenShapedModel(key)
}

// piModelThinkingDecision judges a per-model thinking-level key by the value
// and by the provider the key names: pi's thinking levels on a provider the
// import takes over, unreviewed for one it does not.
func piModelThinkingDecision(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	provider, _, qualified := piModelProviderOf(keyPath[1])
	if qualified && !piProviderReviewed(ctx, provider) {
		return unreviewed()
	}
	return wordIn(node, slices.Contains(piThinkingLevels, node.Scalar))
}

// piModelThinkingEffect names what an unreviewed per-model key does: which
// provider the models import does not carry, or which value nobody reviewed.
func piModelThinkingEffect(
	keyPath []string, node *configdecode.TransferValue, document *configdecode.TransferDocument,
) settingEffect {
	if node.Kind != configdecode.TransferString {
		return undecided
	}
	provider, _, qualified := piModelProviderOf(keyPath[1])
	if qualified && !piProviderKnownInDocument(document, provider) {
		return piCustomProviderNote()
	}
	if !slices.Contains(piThinkingLevels, node.Scalar) {
		return unknownWordEffect()
	}
	return harmless
}

// piThemeName matches a theme id pi may startup with: the built-in system,
// dark, and light themes and the custom theme files of the user tree spell it
// the same way.
var piThemeName = regexp.MustCompile(`^[a-z][a-z0-9._-]{0,63}$`)

// piNonNegativeNumber admits whole and fractional non-negative numbers, the
// schema's unbounded number without a meaningful boun.
var piNonNegativeNumber = numberRow(0, math.MaxFloat64, false)

// piBuiltinTool reports whether name names a reviewed tool pi registers itself,
// as defaultTools carries it: the built-in name unchanged, or behind +name.
func piBuiltinTool(name string) bool {
	return slices.Contains(piBuiltInToolNames, strings.TrimPrefix(name, "+"))
}

// piBuiltinExtension reports whether name loads a built-in extension in the
// +builtin:<id> form pi's resources carry.
func piBuiltinExtension(name string) bool {
	id, added := strings.CutPrefix(name, "+")
	return added && slices.Contains(piBuiltinExtensions, id)
}

// piRemovesTool reports whether an entry of the tools or resources list removes
// or excludes instead of adding: a -name or a !pattern.
func piRemovesTool(entry string) bool {
	return strings.HasPrefix(entry, "-") || strings.HasPrefix(entry, "!")
}

// piCustomProviderNote is the warning a provider outside the pinned allowlist
// brings when no unit member declares it either: the import only reviews
// providers pi builds in or its provider file declares. It carries no value:
// the provider's own spelling decides what an import may show, and the value
// may be a token.
func piCustomProviderNote() settingEffect {
	return chosenEveryTime("names a provider pi does not build in and the models import never adds")
}

// piBoolOrWordRow admits a boolean or one of words, leaves any other plain
// string to the user tier, and refuses wrong kinds and references.
func piBoolOrWordRow(words ...string) rowDecision {
	return valueRow(func(node *configdecode.TransferValue) Decision {
		if node.Kind == configdecode.TransferBool {
			return allow()
		}
		if node.Kind == configdecode.TransferString {
			return wordIn(node, slices.Contains(words, node.Scalar))
		}
		return refuseNonString(node)
	})
}

// piBoolFalseOrWordRow admits only the boolean false or one of words, for the
// settings pi reads as either kind.
func piBoolFalseOrWordRow(words ...string) rowDecision {
	return valueRow(func(node *configdecode.TransferValue) Decision {
		if node.Kind == configdecode.TransferBool {
			if node.Scalar == jsonFalse {
				return allow()
			}
			return refuse(ReasonValueOutsideDomain)
		}
		if node.Kind == configdecode.TransferString {
			return wordIn(node, slices.Contains(words, node.Scalar))
		}
		return refuseNonString(node)
	})
}

// piNumberOrWordRow admits a number in low..high, or one of words, leaves any
// other plain string to the user tier, and refuses wrong kinds and references.
func piNumberOrWordRow(low, high float64, integer bool, words ...string) rowDecision {
	return valueRow(func(node *configdecode.TransferValue) Decision {
		if node.Kind == configdecode.TransferNumber {
			return numberIn(node, low, high, integer)
		}
		if node.Kind == configdecode.TransferString {
			return wordIn(node, slices.Contains(words, node.Scalar))
		}
		return refuseNonString(node)
	})
}

// piPlainStringRow admits one plain string without a reference that is no
// opaque run, for settings whose domain is the string itself and carries no
// meaning pi reads beyond it: an opaque run the row copies wordlessly could be
// a credential, so it stays with the user tier.
var piPlainStringRow = valueRow(func(node *configdecode.TransferValue) Decision {
	return wordIn(node, piReviewedPlainString(node.Scalar))
})

// piReviewedPlainString reports whether text is no opaque run that reads as a
// token, around 32 reference-free characters the walk's reference and
// unknown-word rules share: an opaque run the row copies wordlessly could be
// a credential, so it stays with the user tier.
func piReviewedPlainString(text string) bool {
	return !opaqueModelName.MatchString(text)
}

// piProviderDecision admits the pinned built-in provider ids and the ones the
// unit's provider file declares, so a selector follows the providers import.
func piProviderDecision(_ []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	if node.Kind != configdecode.TransferString {
		return refuseNonString(node)
	}
	if piProviderReviewed(ctx, node.Scalar) {
		return allow()
	}
	return unreviewed()
}

// piProviderEffect asks about a provider pi does not build in and takes pi's
// own ones over.
func piProviderEffect(
	_ []string, node *configdecode.TransferValue, document *configdecode.TransferDocument,
) settingEffect {
	if node.Kind != configdecode.TransferString || piProviderKnownInDocument(document, node.Scalar) {
		return undecided
	}
	return piCustomProviderNote()
}

// piModelProviderOf splits a model reference into its provider prefix and the
// term after it; qualified reports a slash.
func piModelProviderOf(reference string) (string, string, bool) {
	before, after, has := strings.Cut(reference, "/")
	if !has {
		return "", reference, false
	}
	return before, after, true
}

// piTokenShapedModel reports whether any segment of term is a long
// separator-free run, a raw credential rather than a model id, whatever
// punctuation the id carries around it; "/" and ":" already end such a run.
func piTokenShapedModel(term string) bool {
	return holdsOpaqueRun(term)
}

// piDefaultModelDecision judges a defaultModel value: the id pi reads as one
// exact term beside defaultProvider.
func piDefaultModelDecision(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	if node.Kind != configdecode.TransferString {
		return refuseNonString(node)
	}
	return piDefaultModelTerm(node.Scalar, piUnitModelsReviewed(ctx, node.Scalar))
}

// piPairProviderOf is the provider pi pairs a defaultModel value with, and
// whether the document names it in defaultProvider: defaultProvider's value
// when the document holds one, and the value's own leading segment when it
// does not. pi restores the pair by exact provider and id
// (model-runtime.getModel), and pi's model ids carry slashes, so the slash
// inside an id never names the provider.
func piPairProviderOf(document *configdecode.TransferDocument, reference string) (string, bool) {
	if sibling := lookupMember(document, "defaultProvider"); sibling != nil &&
		sibling.Kind == configdecode.TransferString {
		return sibling.Scalar, true
	}
	provider, _, _ := piModelProviderOf(reference)
	return provider, false
}

// piUnitModelsReviewed reports whether the pair pi restores a defaultModel
// value into uses a provider whose models the import reviews: the sibling
// defaultProvider decides when the document names one, and the value's own
// leading segment does when it does not (pi restores an unpaired plain term
// inside its provider default). The provider pi's own catalogue supplies or
// the unit's provider file imports counts.
func piUnitModelsReviewed(ctx *PolicyContext, reference string) bool {
	provider, sibling := piPairProviderOf(ctx.Document, reference)
	if !sibling {
		if _, _, qualified := piModelProviderOf(reference); !qualified {
			return true
		}
	}
	return piProviderReviewed(ctx, provider)
}

// piDefaultModelTerm decides one defaultModel value. pi 1.12.0 restores the
// setting as one exact id beside defaultProvider only (model-runtime
// .getModel), and pi's model ids carry slashes
// (meta-llama/llama-3.3-70b-instruct), so the pair's provider decides and the
// value itself is one term of pi's model grammar: no glob and no token-shaped
// piece, which no id pi matches exact carries.
func piDefaultModelTerm(reference string, reviewed bool) Decision {
	if !piModelTermPattern.MatchString(reference) || piTokenShapedModel(reference) {
		return refuse(ReasonValueOutsideDomain)
	}
	if piModelGlob(reference) {
		decision := refuse(ReasonValueOutsideDomain)
		decision.Meaning = "pi reads defaultModel as one exact model id, never a pattern"
		return decision
	}
	if !reviewed {
		return unreviewed()
	}
	return allow()
}

// piDefaultModelEffect asks about a defaultModel whose pair names a provider
// pi does not build in and the models import never adds, and takes pi's exact
// ids over.
func piDefaultModelEffect(
	_ []string,
	node *configdecode.TransferValue,
	document *configdecode.TransferDocument,
) settingEffect {
	if node.Kind != configdecode.TransferString {
		return harmless
	}
	provider, sibling := piPairProviderOf(document, node.Scalar)
	// Without a sibling provider pi restores an unpaired plain term in its own
	// provider: the id itself names no second provider, so it stays harmless.
	if !sibling {
		if _, _, qualified := piModelProviderOf(node.Scalar); !qualified {
			return harmless
		}
	}
	if piProviderKnownInDocument(document, provider) {
		return harmless
	}
	return piCustomProviderNote()
}

// piModelTerm decides one model-reference entry of pi's lists. pi resolves the
// list against every provider it has, its built-in catalog and its provider
// file together (resolveModelScopeFromModels): a provider-qualified entry
// matches inside the provider it names, an unqualified term matches ids of
// every provider, fuzzily and case-insensitively by glob, and the first match
// becomes the startup model — so an unqualified term asks, whatever it
// spells, and a provider the import takes over names pi or the provider file
// imports.
func piModelTerm(ctx *PolicyContext, reference string) Decision {
	provider, term, qualified := piModelProviderOf(reference)
	if !piModelTermPattern.MatchString(term) || piTokenShapedModel(term) || (qualified && provider == "") {
		return refuse(ReasonValueOutsideDomain)
	}
	if piProviderReviewed(ctx, provider) {
		return allow()
	}
	return unreviewed()
}

// piModelTermEntry is piModelTerm for a list's entry.
func piModelTermEntry(entry string, ctx *PolicyContext) Decision { return piModelTerm(ctx, entry) }

// piModelsDecision judges pi's model lists: the list entry by entry, one of
// its entries alone. One refused or asked entry takes the list with it.
func piModelsDecision(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	return piListDecision(keyPath, node, ctx, piModelTermEntry)
}

// piEnabledModelsEffect asks about a model list pi resolves wider than one
// provider, and takes pi's provider-qualified entries over.
func piEnabledModelsEffect(
	_ []string,
	node *configdecode.TransferValue,
	document *configdecode.TransferDocument,
) settingEffect {
	if node.Kind == configdecode.TransferArray {
		if _, providerElement := piUnnamedProviderOf(node, document); providerElement {
			return piCustomProviderNote()
		}
		if piAsksUnqualifiedOf(node) {
			return piUnqualifiedModelNote()
		}
	}
	return harmless
}

// piUnnamedProviderOf is the first provider an element names that pi does not
// build in and the document does not declare, and whether one exists.
func piUnnamedProviderOf(node *configdecode.TransferValue, document *configdecode.TransferDocument) (string, bool) {
	for _, element := range node.Elements {
		if element.Kind != configdecode.TransferString {
			continue
		}
		provider, _, qualified := piModelProviderOf(element.Scalar)
		if qualified && !piProviderKnownInDocument(document, provider) {
			return provider, true
		}
	}
	return "", false // gomutants:disable-next-line RETURN_ZERO reason="none exists, which the caller reads as the zero pair"
}

// piUnqualifiedModelNote is the warning a list with an unqualified term
// brings: pi matches it against every provider it has, so the import does not
// review the models the match picks.
func piUnqualifiedModelNote() settingEffect {
	return chosenEveryTime(
		"pi resolves it against every provider it has, so agents-sandbox does not review the models it picks",
	)
}

// piAsksUnqualifiedOf reports whether any element of the list names no
// provider, which pi matches against every provider it has.
func piAsksUnqualifiedOf(node *configdecode.TransferValue) bool {
	return slices.ContainsFunc(node.Elements, func(element *configdecode.TransferValue) bool {
		if element.Kind != configdecode.TransferString {
			return false
		}
		_, _, qualified := piModelProviderOf(element.Scalar)
		return !qualified
	})
}

// piEntryList judges every entry of a list with decide, refusing or asking the
// whole list at its first question, and refuses wrong kinds. The whole decision
// travels unchanged, so its reason and meaning hold. enabledModels' elements
// share one part.
func piEntryList(
	node *configdecode.TransferValue, ctx *PolicyContext, decide func(string, *PolicyContext) Decision,
) Decision {
	if node.Kind != configdecode.TransferArray {
		return refuseNonString(node)
	}
	for _, element := range node.Elements {
		if element.Kind != configdecode.TransferString {
			return refuse(ReasonValueOutsideDomain)
		}
		if decision := decide(element.Scalar, ctx); decision.Disposition != Allow {
			return decision
		}
	}
	return allow()
}

// piDefaultToolsEntry judges one defaultTools entry: a reviewed tool name keeps
// or adds it, a removal only drops one, a name without a reviewed owner asks.
func piDefaultToolsEntry(entry string, _ *PolicyContext) Decision {
	if piRemovesTool(entry) || piBuiltinTool(entry) {
		return allow()
	}
	return unreviewed()
}

// piDefaultToolsDecision judges pi's initial tool selection: the list entry by
// entry, one of its entries alone.
func piDefaultToolsDecision(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	return piListDecision(keyPath, node, ctx, piDefaultToolsEntry)
}

// piListDecision decides a reviewed list and, walking, one of its elements,
// which shares the list's path: a value that is the document's own string
// refuses as a wrong type, a leaf element decides as an entry.
func piListDecision(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
	entry func(string, *PolicyContext) Decision,
) Decision {
	if node != lookupMember(ctx.Document, keyPath...) {
		if node.Kind != configdecode.TransferString {
			return refuse(ReasonValueOutsideDomain)
		}
		return entry(node.Scalar, ctx)
	}
	return piEntryList(node, ctx, entry)
}

// piStartupTools are the tools pi starts with: its own active tools
// (piBuiltInToolNames) without the two pi's built-in extensions register
// inactive, which defaultTools switches on instead of replacing.
var piStartupTools = slices.DeleteFunc(slices.Clone(piBuiltInToolNames), func(name string) bool {
	return name == piToolCodemode || name == piToolSearch
})

// piDefaultToolsEffect restricts the import when pi drops startup tools or
// replaces the set it starts with by a narrower one, is harmless when it keeps
// or adds pi's own active ones, and leaves a list out by default when it
// activates a tool pi's built-in extensions register inactive:
// resolveDefaultTools replaces the startup set with plain entries or adds to
// it with +name (settings-manager.ts), and codemode and tool_search answer to
// that activation (extensions/codemode/index.ts,
// extensions/tool-search/index.ts), so a plain list of some of pi's tools
// starts pi narrower, and + entries of both widen what pi runs inside the
// sandbox.
func piDefaultToolsEffect(
	_ []string,
	node *configdecode.TransferValue,
	_ *configdecode.TransferDocument,
) settingEffect {
	if node.Kind == configdecode.TransferArray {
		if reason := piInactiveToolReason(node); reason != "" {
			return loosens(reason)
		}
		if piDropsEntries(node) {
			return restricts("pi drops tools from the set it starts with")
		}
		if piNarrowsStartupTools(node) {
			return restricts("pi starts with only the tools the list names")
		}
	}
	return harmless
}

// piNamedInactiveTool reports whether the tools list names one of pi's
// inactive tools in the plain or added form its activation carries; a
// wrong-kind entry is the walk's to refuse, so it names none.
func piNamedInactiveTool(node *configdecode.TransferValue, tool string) bool {
	return slices.ContainsFunc(node.Elements, func(element *configdecode.TransferValue) bool {
		return element.Kind == configdecode.TransferString &&
			strings.TrimPrefix(element.Scalar, "+") == tool
	})
}

// piNarrowsStartupTools reports whether a tools list of plain names replaces
// the set pi starts with without one of its tools: resolveDefaultTools
// rebuilds the starting set from the list's plain names and only adds to it
// for a + entry, so a list that adds names pi's own set again and a plain list
// of some of pi's tools starts pi narrower.
func piNarrowsStartupTools(node *configdecode.TransferValue) bool {
	if slices.ContainsFunc(node.Elements, piNotAPlainTool) {
		return false
	}
	return slices.ContainsFunc(piStartupTools, func(tool string) bool {
		return !slices.ContainsFunc(node.Elements, piNamesTool(tool))
	})
}

// piNotAPlainTool reports whether an entry is none of the plain names
// resolveDefaultTools rebuilds the startup set from: a + entry adds to the set
// it names, and a wrong-kind entry is the walk's to refuse, so both leave the
// set un-narrowed.
func piNotAPlainTool(element *configdecode.TransferValue) bool {
	return element.Kind != configdecode.TransferString || strings.HasPrefix(element.Scalar, "+")
}

// piNamesTool is the entries test of the tool a plain list entry names.
func piNamesTool(tool string) func(*configdecode.TransferValue) bool {
	return func(element *configdecode.TransferValue) bool { return element.Scalar == tool }
}

// piInactiveToolReason is the widening reason when the list names an inactive
// tool, or empty when it names none. codemode names the tools first, since
// execution is the wider of the two.
func piInactiveToolReason(node *configdecode.TransferValue) string {
	codemode, toolSearch := piNamedInactiveTool(node, piToolCodemode), piNamedInactiveTool(node, piToolSearch)
	switch {
	case codemode && toolSearch:
		return "switches on pi's JavaScript code-execution tool and its tool-search tool"
	case codemode:
		return "switches on pi's JavaScript code-execution tool"
	case toolSearch:
		return "switches on pi's tool-search tool"
	default:
		// No named tool widens the startup set, so empty is the reason marker.
		return ""
	}
}

// piExtensionEntry judges one extensions entry: the +builtin:<id> form loads
// one extension pi ships itself — pi enables every built-in extension by
// default (package-manager.ts), so the + form only re-enables one a removal
// excluded and never loads new code — removals only disable or exclude, and
// any other form loads code nobody reviewed, so the entry refuses the list.
func piExtensionEntry(entry string, _ *PolicyContext) Decision {
	if piBuiltinExtension(entry) || piRemovesTool(entry) {
		return allow()
	}
	decision := refuse(ReasonValueOutsideDomain)
	decision.Meaning = "loads extension code nobody reviewed; add it in the sandbox"
	return decision
}

// piExtensionsDecision judges pi's extensions list: the list entry by entry,
// one of its entries alone.
func piExtensionsDecision(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	return piListDecision(keyPath, node, ctx, piExtensionEntry)
}

// piExtensionsEffect restricts the import when pi switches one of its resource
// entries out, and is harmless when it only adds pi's own ones.
func piExtensionsEffect(_ []string, node *configdecode.TransferValue, _ *configdecode.TransferDocument) settingEffect {
	if node.Kind != configdecode.TransferArray || !piDropsEntries(node) {
		return harmless
	}
	return restricts("pi leaves out built-in extensions it would otherwise load")
}

// piDropsEntries reports whether any element of the list removes or excludes.
func piDropsEntries(node *configdecode.TransferValue) bool {
	if len(node.Elements) == 0 {
		return true
	}
	return slices.ContainsFunc(node.Elements, func(element *configdecode.TransferValue) bool {
		return element.Kind == configdecode.TransferString && piRemovesTool(element.Scalar)
	})
}

// piSkillsDecision judges pi's skills setting: the legacy table form asks, the
// array names host skill paths, and anything else has no reviewed shape. On a
// write-back the array is the user tier's value the save leaves out and names,
// so a change pi cannot take over never blocks the reviewed settings.
func piSkillsDecision(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	if ctx != nil && ctx.Direction == TransferWriteBack {
		// gomutants:disable-next-line RETURN_ZERO reason="rowTable.decide rewrites an Allow at this saveLeftOut row into the same unreviewed left-out decision"
		return unreviewed()
	}
	//exhaustive:ignore
	switch node.Kind {
	case configdecode.TransferObject:
		return unreviewed()
	case configdecode.TransferArray:
		decision := refuse(ReasonValueOutsideDomain)
		decision.Meaning = "names host skill paths; agents-sandbox copies the skill tree itself"
		return decision
	default:
		return refuseNonString(node)
	}
}

// piSkillsEffect leaves the legacy table to the user; the refused array sorts
// out without an effect.
func piSkillsEffect(_ []string, node *configdecode.TransferValue, _ *configdecode.TransferDocument) settingEffect {
	if node.Kind != configdecode.TransferObject {
		return undecided
	}
	return chosenEveryTime("is the legacy table pi still reads")
}

// The write-back consents pi's rows carry: pi's provider targets, its tool
// activation, and the values whose baseline record decides a change. Services
// a save covers the same rows the import answers, so no setting needs a
// blanket question.

// piDefaultProviderConsent is the consent a changed defaultProvider needs: pi
// starts from the provider it names, and the save introduces it when the
// baseline holds no provider-file entry for it, the way a new model target
// does.
func piDefaultProviderConsent(
	_ opencode2Policy, _ []string, node *configdecode.TransferValue, _ *PolicyContext,
) (Consent, bool) {
	if node.Kind != configdecode.TransferString {
		return Consent{}, false
	}
	return piSelectorConsent(node.Scalar)
}

// piDefaultModelConsent is the consent a changed defaultModel needs: pi
// restores the pair whose provider the value or the sibling defaultProvider
// names, so the save introduces that provider when the baseline holds no
// entry for it.
func piDefaultModelConsent(
	_ opencode2Policy, _ []string, node *configdecode.TransferValue, ctx *PolicyContext,
) (Consent, bool) {
	if node.Kind != configdecode.TransferString || ctx == nil || ctx.Document == nil {
		return Consent{}, false
	}
	provider, paired := piPairProviderOf(ctx.Document, node.Scalar)
	if _, _, qualified := piModelProviderOf(node.Scalar); !qualified && !paired {
		// pi restores an unpaired plain term in its own provider, which the
		// value itself names no provider of.
		return Consent{}, false
	}
	return piSelectorConsent(provider)
}

// piEnabledModelsConsent is the consent a changed enabledModels needs: the
// provider a qualified entry names is the provider pi matches it inside, so
// the save introduces that provider when the baseline holds no entry for it.
// An unqualified entry pi matches against every provider it has is the user's
// choice already.
func piEnabledModelsConsent(
	_ opencode2Policy, _ []string, node *configdecode.TransferValue, ctx *PolicyContext,
) (Consent, bool) {
	// A wrong-kind element carries no reference pi's own shapes encode, so
	// the walk hands it with no provider to name, and the loop skips it.
	for _, element := range node.Elements {
		// piModelProviderOf leaves the provider empty for an unqualified term
		// and a slash-leading one, and both are the user's choice already.
		provider, term, _ := piModelProviderOf(element.Scalar)
		if provider == "" || !piModelTermPattern.MatchString(term) {
			continue
		}
		if ctx != nil && ctx.Baseline.Holds([]string{piUnitProviderKey, provider}) {
			continue
		}
		return piSelectorConsent(provider)
	}
	return Consent{}, false
}

// piThinkingLevelConsent is the consent a modelThinkingLevels key needs: a
// provider-qualified key names the provider pi resolves it inside, so the
// save introduces that provider when the baseline holds no entry for it.
func piThinkingLevelConsent(
	_ opencode2Policy, keyPath []string, _ *configdecode.TransferValue, _ *PolicyContext,
) (Consent, bool) {
	provider, _, _ := piModelProviderOf(keyPath[len(keyPath)-1])
	if provider == "" {
		return Consent{}, false
	}
	return piSelectorConsent(provider)
}

// piSelectorConsent names a provider the save introduces, with no host: pi's
// endpoint comes from its provider file, which the baseline or another
// snippet supplies. The rows pick a provider of pi's own grammar before
// they call this.
func piSelectorConsent(provider string) (Consent, bool) {
	return Consent{Kind: ConsentProvider, Provider: provider, Host: "", EnvVar: "", Integration: ""}, true
}

// piDefaultToolsConsent is the consent a tools change needs when pi would not
// start from the tool set the baseline's list resolves to: resolveDefaultTools
// replaces the set pi starts with by the list's plain names and applies +name
// and -name in order, so an entry the baseline's list does not hold beside it —
// a plain or +name entry that rewrites the narrow set the import installed or
// widens what pi runs, in a held list or a fresh one — and a reordering the
// fold answers differently, as ["+bash","-bash"] re-spelled to ["-bash","+bash"],
// ask as one consent. A list that holds the baseline's entries and only runs
// removals after them, or a fresh one that holds only removals, starts pi from
// that set minus the named tools and saves itself; against the baseline's empty
// list, which pi resolves to its empty start, appended removals instead
// re-ground pi to its default and ask. The consent row asks once for the whole
// change.
func piDefaultToolsConsent(
	_ opencode2Policy, keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) (Consent, bool) {
	if ctx == nil {
		return Consent{}, false
	}
	held := ctx.Baseline.HeldElements(keyPath)
	// The walk hands the whole list at the row's path and one entry beside the
	// list's, so both shapes decide as entries do.
	entries := node.Elements
	if node.Kind == configdecode.TransferString {
		entries = []*configdecode.TransferValue{node}
	}
	// An element was encoded with its list, so it encodes alone.
	digests := make([]string, len(entries))
	for index, entry := range entries {
		digests[index], _ = valueDigest(entry)
	}
	for index, entry := range entries {
		if entry.Kind != configdecode.TransferString || piRemovesTool(entry.Scalar) {
			// A wrong kind is the walk's to refuse, a removal only drops.
			continue
		}
		if !slices.Contains(held, digests[index]) {
			return piDefaultToolsChangeConsent(), true
		}
	}
	if node.Kind != configdecode.TransferArray {
		// An entry beside its list holds no list of its own to re-ground pi with.
		return Consent{}, false
	}
	comparison, _ := ctx.Baseline.Compare(keyPath, node)
	if comparison == NodeEqual {
		// The unchanged list saves itself.
		return Consent{}, false
	}
	if piReorderedToolEntries(digests, held) {
		return piDefaultToolsChangeConsent(), true
	}
	if ctx.Baseline.Holds(keyPath) && len(held) == 0 {
		return piDefaultToolsChangeConsent(), true
	}
	return Consent{}, false
}

// piDefaultToolsChangeConsent is the consent of a tools change: the save
// installs a start set pi did not start from at the baseline.
func piDefaultToolsChangeConsent() Consent {
	return Consent{Kind: ConsentSecurity, Provider: "", Host: "", EnvVar: "", Integration: "defaultTools"}
}

// piReorderedToolEntries reports whether digests and held hold the same element
// digests, so the list reorders entries pi folds in order: a reordered +name and
// -name pair answers the fold differently.
func piReorderedToolEntries(digests, held []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(digests)), held)
}

// piImageBlockingConsent is the consent a blockImages change needs when the
// save would switch pi's image blocking off: the change loosens what the
// import restricts, so the save asks about it individually. An added or
// kept value saves itself; a removal refuses at the row.
func piImageBlockingConsent(
	_ opencode2Policy, _ []string, node *configdecode.TransferValue, ctx *PolicyContext,
) (Consent, bool) {
	if node.Kind != configdecode.TransferBool || node.Scalar != jsonFalse || ctx == nil {
		return Consent{}, false
	}
	comparison, _ := ctx.Baseline.Compare([]string{"images", "blockImages"}, node)
	if comparison != NodeChanged {
		return Consent{}, false
	}
	return Consent{
		Kind: ConsentSecurity, Provider: "", Host: "", EnvVar: "", Integration: "images.blockImages",
	}, true
}

// piNewProviderConsent is the consent a provider entry the baseline holds no
// entry for needs: the save introduces the provider, so it asks about it, no
// host. A provider the baseline holds stays covered by its own rows.
func piNewProviderConsent(
	_ opencode2Policy, keyPath []string, _ *configdecode.TransferValue, _ *PolicyContext,
) (Consent, bool) {
	if len(keyPath) != 2 || keyPath[0] != piUnitProviderKey {
		return Consent{}, false
	}
	return piSelectorConsent(keyPath[1])
}

// piNewKeyConsent is the consent a credential the baseline holds no key for
// needs, for a provider and an MCP server header alike: the save stores a
// secret of the derived name for the entry's endpoint host, so it asks about
// it, naming that host. A key the baseline holds is held by the save; its
// change refuses at the row.
func piNewKeyConsent(
	_ opencode2Policy, keyPath []string, _ *configdecode.TransferValue, ctx *PolicyContext,
) (Consent, bool) {
	if len(keyPath) != 3 || keyPath[0] != piUnitProviderKey || keyPath[2] != keyAPIKey {
		return Consent{}, false
	}
	return piCredentialConsent(ctx, keyPath[1], false)
}

// piHeaderConsent is the consent a header credential the baseline lacks needs,
// for a provider and an MCP server header alike: the save stores a secret of
// the derived name for the endpoint host, so it asks about it, naming that
// host.
func piHeaderConsent(
	_ opencode2Policy, keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) (Consent, bool) {
	if _, kind := piHeaderValueOf(keyPath[len(keyPath)-1], node); kind != piHeaderCredential {
		return Consent{}, false
	}
	return piCredentialConsent(ctx, keyPath[1], keyPath[0] == piMCPServersKey)
}

// piCredentialConsent names the credential the save introduces for owner, one
// the rules scope to owner's reviewed endpoint host. A host the rules refuse
// stays off the consent: the consent names the owner alone.
func piCredentialConsent(ctx *PolicyContext, owner string, mcp bool) (Consent, bool) {
	var endpoint piCredentialEndpoint
	var refusal *Decision
	if mcp {
		endpoint, refusal = piMCPEndpointOf(ctx, owner)
	} else {
		endpoint, refusal = piCredentialEndpointOf(ctx, owner)
	}
	host := ""
	if refusal == nil && endpoint.kind == piEndpointRemote {
		host = strings.ToLower(endpoint.url.Hostname())
	}
	return Consent{Kind: ConsentAPIKey, Provider: owner, Host: host, EnvVar: "", Integration: ""}, true
}

// piMCPServerConsent is the consent a remote MCP server entry the baseline
// lacks needs: the save introduces the server, so it asks about the endpoint
// it reaches. A server the baseline holds stays covered by its own rows.
func piMCPServerConsent(
	_ opencode2Policy, keyPath []string, node *configdecode.TransferValue, _ *PolicyContext,
) (Consent, bool) {
	if len(keyPath) != 2 || keyPath[0] != piMCPServersKey {
		return Consent{}, false
	}
	integration := ""
	if endpoint := lookupChild(
		node,
		piMCPEndpointKey,
	); endpoint != nil &&
		endpoint.Kind == configdecode.TransferString {
		integration = inASCII(endpoint.Scalar)
	}
	return Consent{Kind: ConsentMCP, Provider: "", Host: "", EnvVar: "", Integration: integration}, true
}

// piThemeDecision admits a theme id and leaves any other plain string to the
// user tier, with the value withheld on the off-list ones, which may be a
// credential rather than a theme id; wrong kinds and references refuse.
func piThemeDecision(node *configdecode.TransferValue) Decision {
	if node.Kind == configdecode.TransferString {
		return wordIn(node, piReviewedTheme(node.Scalar))
	}
	return refuseNonString(node)
}

// piFixedOutRow is a fixed row at a top-level setting that a host copy may run
// or read a host path through: on a seed it refuses with its meaning, so the
// import lists the setting; on a write-back it is the user tier's value the
// save leaves out and names.
func piFixedOutRow(meaning string, names ...string) policyRow {
	return row(func(_ opencode2Policy, _ []string, _ *configdecode.TransferValue, ctx *PolicyContext) Decision {
		if ctx != nil && ctx.Direction == TransferWriteBack {
			// gomutants:disable-next-line RETURN_ZERO reason="rowTable.decide rewrites an Allow at this saveLeftOut row into the same unreviewed left-out decision"
			return unreviewed()
		}
		decision := refuse(ReasonValueOutsideDomain)
		decision.Meaning = meaning
		return decision
	}, named(names...)).leftOut()
}

// piReviewedTheme reports whether name is a theme id that is no opaque run,
// whose value that row's import would otherwise copy silently.
func piReviewedTheme(name string) bool {
	return piThemeName.MatchString(name) && !opaqueModelName.MatchString(name)
}

// piProjectTrustEffect judges pi's fallback project-trust value against pi's
// own default, ask.
var piProjectTrustEffect = map[string]settingEffect{
	piAsk: harmless,
	piAlways: loosens("project extensions and packages load without asking").
		otherwise("pi asks before it trusts a project directory"),
	piNever: restricts("pi never trusts a project directory").
		otherwise("pi asks before it trusts a project directory"),
}

// piProjectTrustWords are the values of defaultProjectTrust pi's own settings
// carry; pi reads any other word as its default, ask.
var piProjectTrustWords = []string{piAsk, piAlways, piNever}

// piProjectTrustDecision judges pi's fallback project-trust value: pi's own
// words, and, when the baseline holds the setting, every other word — pi reads
// an unknown word as ask, so a session's word beside the trust value the import
// installed would move what pi trusts a project directory for out of the row's
// value, and the save refuses rather than leaving the word to the user tier.
func piProjectTrustDecision(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	if slices.Contains(piProjectTrustWords, node.Scalar) {
		return allow()
	}
	if node.Kind != configdecode.TransferString || holdsReference(node.Scalar) {
		return refuseNonString(node)
	}
	if ctx == nil || !ctx.Baseline.Holds(keyPath) {
		return unreviewed()
	}
	if comparison, _ := ctx.Baseline.Compare(keyPath, node); comparison == NodeEqual {
		return unreviewed()
	}
	decision := refuse(ReasonValueOutsideDomain)
	decision.Meaning = "pi reads an unknown project-trust word as ask"
	return decision
}

// piUnit is the profile's statement of the file pi reads together; the policy
// only decides what to do with each.
var piUnit = sync.OnceValue(func() agent.ConfigUnit { return configUnitOf(piPolicyName) })

// piPolicy is the reviewed strict-transfer policy for pi's
// ~/.pi/agent/{settings,models,mcp}.json: the rows admit the host seed and the
// write-back, and remove pi's own state from the unit. The save changes
// settings.json only; the provider and MCP files stay in the unit, where a
// changed endpoint, key or header refuses the save and every other change is
// named and left out.
type piPolicy struct{}

func piTransferPolicy() TransferPolicy { return piPolicy{} }

func (piPolicy) Name() string           { return piPolicyName }
func (piPolicy) HarnessVersion() string { return versions.Reviewed[piPolicyName] }

// piForeignSettingsTable reports whether keyPath names one of the tables pi
// reads from its provider and MCP files alone; pi's settings.json declares
// neither.
func piForeignSettingsTable(keyPath []string) bool {
	return len(keyPath) == 1 && (keyPath[0] == piUnitProviderKey || keyPath[0] == piMCPServersKey)
}

// piRefusesForeignSettingsTable reports whether a write-back refuses its save
// at the providers or mcpServers table the managed settings.json holds, because
// it differs from the baseline's: pi reads these tables from its provider and
// MCP files alone, so a table set aside out of the merged document would walk
// the changed key and header checks of their entries' rows past its own files
// as well, and the save no longer holds nothing pi runs. A table the baseline
// carries unchanged keeps its rows below.
func piRefusesForeignSettingsTable(ctx *PolicyContext, keyPath []string, node *configdecode.TransferValue) bool {
	if ctx == nil || ctx.Direction != TransferWriteBack || !piForeignSettingsTable(keyPath) ||
		ctx.Path != piUnit().ManagedPath() {
		return false
	}
	comparison, _ := ctx.Baseline.Compare(keyPath, node)
	return comparison != NodeEqual
}

// FileSupported admits the file the profile's unit says the transfer copies.
func (piPolicy) FileSupported(filePath string) bool {
	return piUnit().Reads(path.Base(filePath))
}

// UnitMember admits the same files: settings.json, models.json and mcp.json.
func (piPolicy) UnitMember(filePath string) bool {
	return piUnit().Reads(path.Base(filePath))
}

// SpellingPairs is empty: settings.json has no second spelling of a setting.
func (piPolicy) SpellingPairs() [][2]string { return nil }

// Compare is the row's comparison of keyPath.
func (piPolicy) Compare(keyPath []string) CompareMode { return piTable.compareMode(keyPath) }

// StaticSegment reports whether a row spells the last segment of keyPath.
func (piPolicy) StaticSegment(keyPath []string) bool { return piTable.staticSegment(keyPath) }

// UnitFiles lists the files pi reads: settings.json, models.json and mcp.json.
// The save keeps the provider and MCP files in the unit, so a member the
// session changed but did not leave is reported rather than treated as
// deleted.
func (piPolicy) UnitFiles() []string { return piUnit().HomePaths() }

// ManagedFile is the file the launcher merges its config into; the save
// changes settings.json alone.
func (piPolicy) ManagedFile() string { return piUnit().ManagedPath() }

// ProviderEntry is providers.<id>, the entry pi's provider file carries.
func (piPolicy) ProviderEntry(provider string) []string {
	return []string{piUnitProviderKey, provider}
}

// Dependencies is empty: pi names no other path a saved change depends on.
func (piPolicy) Dependencies([]string) [][]string { return nil }

// Consent is the consent of the row that decides keyPath, when it has one.
func (piPolicy) Consent(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) (Consent, bool) {
	return piTable.consentFor(piTable.receiver, keyPath, node, ctx)
}

// Decides finds the first row that decides keyPath; a path no row matches is
// unreviewed. On a write-back, a providers or mcpServers table the managed
// settings.json holds that differs from the baseline refuses the save ahead of
// its rows: pi reads these tables from its provider and MCP files alone, and a
// table walked out of the merged document would keep the changed key and header
// checks of those files' rows from deciding beside it.
func (piPolicy) Decides(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	if piRefusesForeignSettingsTable(ctx, keyPath, node) {
		return refuse(ReasonWriteBackChanged)
	}
	return piTable.decide(keyPath, node, ctx)
}

// DropState removes pi's analytics and state from the unit first and reports
// the state the walk dropped; the schema link stays off the copy without being
// reported, since it is no setting pi reads. The state keys are the read-back's
// PiSettingsStateKeys, so the seed's copy and the digest that judges the
// session hold one idea of pi's bookkeeping.
func (piPolicy) DropState(document *configdecode.TransferDocument) [][]string {
	removeMember(document, []string{keySchema})
	var dropped [][]string
	for _, key := range readback.PiSettingsStateKeys {
		if removeMember(document, []string{key}) {
			dropped = append(dropped, []string{key})
		}
	}
	return dropped
}

// piRows is the reviewed pi policy: model selectors, restrictions, the
// preferences of pi's own docs, the legacy keys pi migrates, and the settings a
// host copy may run code or leak keys through, which stay out. Every path no
// row decides stays unreviewed.
var piRows = []policyRow{
	// Model selectors: a selector pi resolves inside one summarised provider
	// stays pi's own choice, and anything pi resolves wider — a provider
	// outside the pinned allowlist, an unqualified list entry, a pattern in
	// a place pi reads exact — asks about the import or refuses it. On a save
	// a selector changed to a provider the baseline holds no entry for asks
	// about the introduction; the other changes save themselves.
	row(pathRow(piProviderDecision), named("defaultProvider")).saved().
		consenting(piDefaultProviderConsent).havingEffect(piProviderEffect),
	row(wordRow(piThinkingLevels...), named("defaultThinkingLevel")).
		saved().havingWordList(piThinkingLevels, harmless),
	row(pathRow(piDefaultModelDecision), named("defaultModel")).
		saved().consenting(piDefaultModelConsent).havingEffect(piDefaultModelEffect),
	row(pathRow(piModelsDecision), named("enabledModels")).
		saved().consenting(piEnabledModelsConsent).havingEffect(piEnabledModelsEffect),
	row(objectRow, named("modelThinkingLevels")).saved().having(harmless),
	row(pathRow(piModelThinkingDecision), named("modelThinkingLevels"), matching(piReviewModelKey)).
		saved().consenting(piThinkingLevelConsent).havingEffect(piModelThinkingEffect),

	// Restrictions: what narrows pi travels with the copy, and on a save an
	// added entry beside the baseline's list — which resolves the set pi starts
	// with anew, narrow or wide — asks as one consent while a removal only
	// drops, so the session cannot install the narrow set back. The word whose
	// change pi's own trust and analytics answer is the save's to refuse at the
	// row, and the extensions list is one the save never writes.
	row(pathRow(piProjectTrustDecision), named("defaultProjectTrust")).
		comparingExactly().havingWordValues(piProjectTrustEffect, undecided),
	row(pathRow(piDefaultToolsDecision), named("defaultTools")).
		saved().comparing(CompareAppend).consenting(piDefaultToolsConsent).havingEffect(piDefaultToolsEffect),
	row(pathRow(piExtensionsDecision), named("extensions")).
		leftOut().havingEffect(piExtensionsEffect),
	row(boolRow, named("images"), named("blockImages")).
		saved().comparing(CompareHeld).consenting(piImageBlockingConsent).havingByValue(map[string]settingEffect{
		jsonTrue:  restricts("pi sends no images to the models"),
		jsonFalse: harmless,
	}, undecided),

	// Harmless preferences from pi's own settings reference. A session change
	// at one of them saves itself.
	row(piBoolOrWordRow("header"), named("quietStartup")).saved().havingWordList([]string{"header"}, harmless),
	row(boolRow, named(
		"hideThinkingBlock", "collapseChangelog", "enableSkillCommands", "showHardwareCursor",
		"fullscreenCopyOnSelect",
	)).saved().having(harmless),
	row(piBoolOrWordRow("regular", "fullscreen"), named("tuiMode")).
		saved().havingWordList([]string{"regular", "fullscreen"}, harmless),
	row(piBoolOrWordRow("transcript", "resume-hint"), named("fullscreenExitOutput")).
		saved().havingWordList([]string{"transcript", "resume-hint"}, harmless),
	row(piBoolOrWordRow(claudeAutoMode, piAlways, "hidden"), named("fullscreenScrollbar")).
		saved().havingWordList([]string{claudeAutoMode, piAlways, "hidden"}, harmless),
	row(numberRow(0, 1, true), named("outputPad")).saved().having(harmless),
	row(numberRow(0, 3, false), named("editorPaddingX")).saved().having(harmless),
	row(numberRow(3, 20, false), named("autocompleteMaxVisible")).saved().having(harmless),
	row(piNumberOrWordRow(1, 100, false, claudeAutoMode), named("fullscreenWheelScrollLines")).
		saved().havingWordList([]string{claudeAutoMode}, harmless),
	row(piNumberOrWordRow(0, math.MaxFloat64, false, "disabled"),
		named("httpIdleTimeoutMs", "websocketConnectTimeoutMs")).
		saved().havingWordList([]string{"disabled"}, harmless),
	row(wordRow(claudeAutoMode, "sse", "websocket", "websocket-cached"), named("transport")).
		saved().havingWordList([]string{claudeAutoMode, "sse", "websocket", "websocket-cached"}, harmless),
	row(wordRow("off", "streaming", "idle"), named("cacheWarming")).
		saved().havingWordList([]string{"off", "streaming", "idle"}, harmless),
	row(boolRow, named("enableAnalytics")).saved().comparingExactly().havingByValue(map[string]settingEffect{
		jsonTrue:  loosens("sends pi's usage data"),
		jsonFalse: harmless,
	}, undecided),
	row(valueRow(piThemeDecision), named("theme")).saved().havingWordKnown(
		func(word string, _ *configdecode.TransferDocument) bool {
			return piReviewedTheme(word)
		}, harmless),

	row(objectRow, named("images")).saved().having(harmless),
	row(boolRow, named("images"), named("autoResize")).saved().having(harmless),

	row(objectRow, named("compaction")).saved().having(harmless),
	row(boolRow, named("compaction"), named("enabled")).saved().having(harmless),
	row(numberRow(0, maxPiJSONInt, true),
		named("compaction"), named("reserveTokens", "keepRecentTokens")).saved().having(harmless),
	row(objectRow, named("compaction"), named("modelOverrides")).saved().having(harmless),
	row(objectRow, named("compaction"), named("modelOverrides"), matching(piReviewModelKey)).
		saved().having(harmless),
	row(numberRow(0, maxPiJSONInt, true), named("compaction"), named("modelOverrides"),
		matching(piReviewModelKey), named("reserveTokens", "keepRecentTokens")).saved().having(harmless),

	row(objectRow, named("branchSummary")).saved().having(harmless),
	row(piNonNegativeNumber, named("branchSummary"), named("reserveTokens")).saved().having(harmless),
	row(boolRow, named("branchSummary"), named("skipPrompt")).saved().having(harmless),

	row(objectRow, named("retry")).saved().having(harmless),
	row(boolRow, named("retry"), named("enabled")).saved().having(harmless),
	row(piNonNegativeNumber,
		named("retry"), named("maxRetries", "baseDelayMs", "maxAgentDelayMs")).saved().having(harmless),
	row(objectRow, named("retry"), named("provider")).saved().having(harmless),
	row(piNonNegativeNumber, named("retry"), named("provider"),
		named("timeoutMs", "maxRetries", "maxRetryDelayMs")).saved().having(harmless),

	row(objectRow, named("terminal")).saved().having(harmless),
	row(boolRow,
		named("terminal"), named("showImages", "clearOnShrink", "showTerminalProgress")).saved().having(harmless),
	row(piNonNegativeNumber, named("terminal"), named("imageWidthCells")).saved().having(harmless),
	row(piBoolFalseOrWordRow("kitty", "iterm2", claudeAutoMode), named("terminal"), named("images")).
		saved().havingWordList([]string{"kitty", "iterm2", claudeAutoMode}, harmless),
	row(piBoolOrWordRow(claudeAutoMode), named("terminal"), named("hyperlinks", "trueColor")).
		saved().havingWordList([]string{claudeAutoMode}, harmless),

	row(objectRow, named("markdown")).saved().having(harmless),
	row(piPlainStringRow, named("markdown"), named("codeBlockIndent")).saved().havingWordKnown(
		func(word string, _ *configdecode.TransferDocument) bool {
			return piReviewedPlainString(word)
		}, harmless),
	row(wordRow("off", "final", "streaming"), named("markdown"), named("mermaid")).
		saved().havingWordList([]string{"off", "final", "streaming"}, harmless),
	row(boolRow, named("markdown"), named("showLinkUrls")).saved().having(harmless),

	// codemode.mode never switches the codemode tool on: pi registers the tool
	// inactive and only defaultTools/--tools/setActiveTools activate it
	// (extensions/codemode/index.ts), so either admitted value is the pinned
	// default spelling or the section spell of a tool that is not running.
	row(objectRow, named("codemode")).saved().having(harmless),
	row(wordRow("on", "only"), named("codemode"), named("mode")).
		saved().havingWordList([]string{"on", "only"}, harmless),
	row(piNonNegativeNumber, named("codemode"), named("inlineBudget")).saved().having(harmless),

	row(objectRow, named("notices", "warnings")).saved().having(harmless),
	row(boolRow,
		named("notices"), named("cacheMisses", "cacheWarming", "compactionCosts", "reasoningDrops")).
		saved().having(harmless),
	row(boolRow, named("warnings"), named("anthropicExtraUsage")).saved().having(harmless),

	row(objectRow, named("thinkingBudgets")).saved().having(harmless),
	row(piNonNegativeNumber, named("thinkingBudgets"), named("minimal", "low", "medium", "high")).
		saved().having(harmless),

	// The keys pi migrates on load stay their pi 1.12.0 spellings: asked, and
	// never taken by a decision the user did not make.
	unreviewedRow(named("queueMode")).having(chosenEveryTime("turns into steeringMode when pi loads it")),
	unreviewedRow(named("websockets")).having(chosenEveryTime("turns into transport when pi loads it")),
	unreviewedRow(named("showCacheMissNotices")).having(chosenEveryTime("turns into notices when pi loads it")),
	unreviewedRow(named("retry"), named("maxDelayMs")).
		having(chosenEveryTime("turns into retry.provider.maxRetryDelayMs when pi loads it")),
	// /share stays unreviewed until a run pins where pi sends its sessions.
	unreviewedRow(named("sessionShareDestination")).having(unknownWordEffect()),

	row(pathRow(piSkillsDecision), named("skills")).leftOut().havingEffect(piSkillsEffect),
	// The settings the import fixed out are the write-back's own left-out
	// values, named and never written.
	piFixedOutRow("runs pi packages; install them in the sandbox", "packages"),
	piFixedOutRow("sends model requests and keys through a proxy", "httpProxy"),
	piFixedOutRow("store keys as secrets, not in settings", "apiKeys"),
	piFixedOutRow("points sessions at a host path", "sessionDir"),
	piFixedOutRow("opens an editor on your host; set it in the sandbox", "externalEditor"),
	piFixedOutRow("runs a host shell binary; set it in the sandbox", "shellPath"),
	piFixedOutRow("prepends it to every shell command; set it in the sandbox", "shellCommandPrefix"),
	piFixedOutRow("runs a host npm program; set it in the sandbox", "npmCommand", "selfUpdateCommand"),
	piFixedOutRow("names host paths; agents-sandbox copies the prompt tree itself", "prompts"),
	piFixedOutRow("names host paths; agents-sandbox copies the theme tree itself", "themes"),
}

// table is pi's rows; the decisions read nothing from the opencode2 policy
// value a row decision is called with.
func (piPolicy) table() rowTable { return piTable }

// piTable is pi's rows: the settings rows, the provider rows of its model file
// and the server rows of its MCP file.
var piTable = rowTable{
	rows:     slices.Concat(piRows, piModelRows, piMCPRows),
	receiver: opencode2Policy{catalogue: nil, providers: nil},
}
