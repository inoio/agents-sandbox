package transfer

// gomutants:disable-regexp ^\s*return\sundecided$ RETURN_ZERO reason="undecided is the zero settingEffect, so RETURN_ZERO compiles to the identical value"

import (
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretshape"
)

var (
	objectRow = valueRow(objectOnly)
	boolRow   = valueRow(boolOnly)
	excluded  = refuseRow(ReasonExcludedPath)
	// credentialHelper refuses a command that yields a credential: it is never
	// imported or saved.
	credentialHelper = valueRow(func(*configdecode.TransferValue) Decision {
		decision := refuse(ReasonExcludedPath)
		decision.CredentialHelper = true
		return decision
	})
	outsideDomain = refuseRow(ReasonValueOutsideDomain)
)

// opencode2RuleDefault is what opencode2 does without a matching rule: its
// agents start with every action allowed and ask before reading a .env file.
const opencode2RuleDefault = "opencode2 allows it, and asks before it reads a .env file"

// opencode2ExplicitActionDefault is what opencode2 does for an action an allow
// rule alone grants: without a rule naming the action, the blanket default
// never granted it.
const opencode2ExplicitActionDefault = "opencode2 grants it only when an allow rule names it"

// opencode2ExplicitActions are the permission actions opencode2 grants only by
// an allow rule naming them (explicitActions in its permission policy), so its
// blanket default never grants them.
var opencode2ExplicitActions = []string{"artifact_publish", "handoff"}

// opencode2RuleEffectsWith are the effects of a permission rule value. The last
// matching rule wins, so an import takes over or leaves out only the whole
// block; appliesWithout says what opencode2 does without a rule.
func opencode2RuleEffectsWith(appliesWithout string) map[string]settingEffect {
	return map[string]settingEffect{
		"allow": loosensByChoice(
			"the agent does what this allows without asking",
		).otherwise(appliesWithout),
		claudePermissionAsk:  restricts("the agent asks first").otherwise(appliesWithout),
		claudePermissionDeny: restricts("the agent may not do this").otherwise(appliesWithout),
	}
}

var (
	opencode2RuleEffects         = opencode2RuleEffectsWith(opencode2RuleDefault)
	opencode2ExplicitRuleEffects = opencode2RuleEffectsWith(opencode2ExplicitActionDefault)
)

// opencode2RuleEffectsFor returns the rule effects for action: the explicit
// ones carry the default their own allow rule must grant.
func opencode2RuleEffectsFor(action string) map[string]settingEffect {
	if slices.Contains(opencode2ExplicitActions, action) {
		return opencode2ExplicitRuleEffects
	}
	return opencode2RuleEffects
}

// opencode2RuleValueEffect is the effect of the rule value opencode2 reads for
// action: the value's effect, with the unknown-word asking for an off-list
// plain string and otherwise for every other value.
func opencode2RuleValueEffect(action string, node *configdecode.TransferValue, otherwise settingEffect) settingEffect {
	effects := opencode2RuleEffectsFor(action)
	if node.Kind == configdecode.TransferString {
		if effect, known := effects[node.Scalar]; known {
			return effect
		}
		if !holdsReference(node.Scalar) {
			return unknownWordEffect()
		}
	}
	return otherwise
}

// opencode2V1RuleValueEffect is the effect of a v1 permission rule for the
// action at keyPath[1]; a per-resource table decides below it.
func opencode2V1RuleValueEffect(otherwise settingEffect) rowEffect {
	return func(keyPath []string, node *configdecode.TransferValue, _ *configdecode.TransferDocument) settingEffect {
		return opencode2RuleValueEffect(keyPath[1], node, otherwise)
	}
}

// opencode2PermissionRuleEffect is the effect of one v2 rule: the rule's
// effect value for the action the rule names. A rule whose shape the rows
// refuse still needs a neutral effect, so its refusal alone describes it.
func opencode2PermissionRuleEffect(rule *configdecode.TransferValue) settingEffect {
	action := lookupChild(rule, keyAction)
	effect := lookupChild(rule, keyEffect)
	switch {
	case action == nil || action.Kind != configdecode.TransferString:
		return harmless
	case effect == nil:
		return undecided
	}
	return opencode2RuleValueEffect(action.Scalar, effect, undecided)
}

// opencode2PermissionListEffect is the effect of the v2 rule list and of one
// rule: the list states the strongest rule effect, and says what opencode2 does
// without the rules for the actions they name.
func opencode2PermissionListEffect(
	_ []string, node *configdecode.TransferValue, _ *configdecode.TransferDocument,
) settingEffect {
	switch node.Kind {
	case configdecode.TransferObject:
		return opencode2PermissionRuleEffect(node)
	case configdecode.TransferArray:
		return opencode2PermissionRulesEffect(node)
	case configdecode.TransferNumber, configdecode.TransferString, configdecode.TransferBool, configdecode.TransferNull:
	}
	return harmless
}

// opencode2PermissionRulesEffect is the effect of the v2 rule list: its
// strongest rule effect, saying what opencode2 does without the rules for every
// action they name.
func opencode2PermissionRulesEffect(list *configdecode.TransferValue) settingEffect {
	var effects []settingEffect
	for _, rule := range list.Elements {
		effects = append(effects, opencode2PermissionRuleEffect(rule))
	}
	if len(effects) == 0 {
		return harmless
	}
	effect := strongestEffect(effects)
	if without := opencode2RuleListWithout(list.Elements); without != "" {
		effect.without = without
	}
	return effect
}

// opencode2RuleListWithout says what opencode2 does without the rules: the
// blanket default for the actions its blanket grants, and, for the explicit
// ones the rules name, the grant that only an allow rule stands up.
func opencode2RuleListWithout(rules []*configdecode.TransferValue) string {
	var explicit []string
	var granted bool
	for _, rule := range rules {
		action := lookupChild(rule, keyAction)
		if action == nil || action.Kind != configdecode.TransferString {
			continue
		}
		if slices.Contains(opencode2ExplicitActions, action.Scalar) {
			if !slices.Contains(explicit, action.Scalar) {
				explicit = append(explicit, action.Scalar)
			}
			continue
		}
		granted = true
	}
	switch {
	case len(explicit) == 0:
		return ""
	case !granted:
		return opencode2ExplicitActionDefault
	default:
		return opencode2RuleDefault + "; it grants " + opencode2ActionList(explicit) +
			" only when an allow rule names " + opencode2ActionPronoun(explicit)
	}
}

// opencode2ActionList renders the named actions, backquoted, " and "-joined.
func opencode2ActionList(actions []string) string {
	names := make([]string, len(actions))
	for index, action := range actions {
		names[index] = "`" + action + "`"
	}
	return strings.Join(names, " and ")
}

// opencode2ActionPronoun is the pronoun the named actions take in the default
// clause, singular for one.
func opencode2ActionPronoun(actions []string) string {
	if len(actions) > 1 {
		return "them"
	}
	return "it"
}

// reviewedEntryEffect is harmless for the reviewed entry of server. Another
// entry under the name is judged like any other server.
func reviewedEntryEffect(server reviewedServer) rowEffect {
	return func(
		_ []string, node *configdecode.TransferValue, document *configdecode.TransferDocument,
	) settingEffect {
		if server.reviews(node) {
			return harmless
		}
		return mcpServerEffect(nil, node, document)
	}
}

// onlyHarmless is harmless for the named scalars and has no effect otherwise.
func onlyHarmless(scalars ...string) map[string]settingEffect {
	effects := make(map[string]settingEffect, len(scalars))
	for _, scalar := range scalars {
		effects[scalar] = harmless
	}
	return effects
}

var opencode2AgentEffects = map[string]settingEffect{
	agentBuild: harmless,
	agentPlan:  restricts("the agent plans and does not edit files").otherwise("the `build` agent"),
}

// opencode2FormatterEffects: without the setting no formatter runs, and false
// also switches off what an earlier file turned on.
var opencode2FormatterEffects = map[string]settingEffect{
	jsonTrue: runsProgram("runs formatters on edited files"),
	jsonFalse: restricts("switches formatters off").
		otherwise("no formatter runs unless another config switches them on"),
}

// opencode2AutomationEffects: automations default to on; false switches them
// off, and true runs prompts, shell commands or code on timers or MCP events.
var opencode2AutomationEffects = map[string]settingEffect{
	jsonTrue: runsProgram("runs prompts, shell commands or code on timers or MCP events"),
	jsonFalse: restricts("switches automations off").
		otherwise("automations run unless another config switches them off"),
}

// opencode2Rows is the reviewed opencode2 policy, checked against the reviewed
// v2.7.0 release: the first row that matches a path decides it, and a path no
// row matches is unreviewed.
var opencode2Rows = func() []policyRow {
	provider := named(providerKey())
	options := []segment{provider, anyKey, named(keyOptions)}
	model := []segment{provider, anyKey, named(keyModels), anyKey}
	under := func(prefix []segment, rest ...segment) []segment { return append(slices.Clone(prefix), rest...) }
	rows := []policyRow{
		rowAndBelow(inSetRow(opencode2SchemaURLs), named(keySchema)).saved().having(harmless),

		row(objectRow, provider).saved().having(harmless),
		row(opencode2Policy.providerIDOK, provider, anyKey).saved().consenting(providerConsent).having(harmless).
			asOnePart(),
		row(opencode2Policy.npmMatchesProvider, provider, anyKey, named(keyNPM)).comparingExactly().having(harmless),
		row(pathRow(displayNameAllowed), provider, anyKey, named(keyName)).saved().having(harmless),
		row(objectRow, options...).saved().having(harmless),
		row(opencode2Policy.pathedBaseURLAllowed, under(options, named(keyBaseURL))...).comparingEndpoint().
			havingEffect(endpointEffect(entryProvider, cataloguedBasePath)),
		row(opencode2Policy.apiKeyDecision, under(options, named(keyAPIKey))...).
			comparingExactly().consenting(apiKeyConsent).having(harmless),
		row(boolRow, under(options, named("setCacheKey"))...).saved().having(harmless),
		row(excluded, under(options, named(keyHeaders))...).leftOut(),
		row(excluded, under(options, matching(secretshape.NamesAStoredSecret))...).leftOut(),
		// A legacy provider's identity names an `identities` entry like the
		// native `providers.<id>` one, so it refuses wherever it appears
		// instead of deciding unreviewed.
		rowAndBelow(credentialHelper, provider, anyKey, named(keyIdentity)).leftOut(),
		row(objectRow, provider, anyKey, named(keyModels)).saved().having(harmless),
		row(pathRow(modelIDDecision), model...).saved().having(harmless),
		rowAndBelow(excluded, under(model, named(keyHeaders))...).leftOut(),
		row(objectRow, under(model, named(keyOptions))...).saved().having(harmless),
		rowAndBelow(excluded, under(model, named(keyOptions), matching(secretshape.NamesAStoredSecret))...).leftOut(),
		row(pathRow(displayNameAllowed), under(model, named(keyName))...).saved().having(harmless),
		row(boolRow, under(model, named("attachment", keyReasoning, "tool_call"))...).saved().having(harmless),
		row(objectRow, under(model, named(keyCost, keyLimit, keyModalities))...).saved().having(harmless),
		row(opencode2Policy.familyDecision, under(model, named("family"))...).saved().
			havingWordKnown(func(word string, _ *configdecode.TransferDocument) bool { return knownFamily(word) }, harmless),
		row(valueRow(interleavedDecision), under(model, named(keyInterleaved))...).saved().having(harmless),
		row(
			numberRow(0, maxModelCost, false),
			under(model, named(keyCost), named(opencode2CostKeys...))...).saved().having(harmless),
		row(
			numberRow(0, maxModelLimit, true),
			under(model, named(keyLimit), named(opencode2LimitKeys...))...).saved().having(harmless),
		row(
			pathRow(modalityListDecision),
			under(model, named(keyModalities), named(keyInput, keyOutput))...).saved().
			havingWordList(opencode2Modality, harmless),
		row(
			wordRow(opencode2Reasoning...),
			under(model, named(keyInterleaved), named(keyField))...).saved().
			havingWordList(opencode2Reasoning, harmless),

		rowAndBelow(
			opencode2Policy.modelReferenceOK,
			named(keyModel, keySmallModel),
		).saved().consenting(modelConsent).
			havingEffect(modelEffect),
		row(opencode2Policy.providerListDecision, named(keyEnabledProviders, keyDisabledProviders)).
			comparingBelow(CompareExact).havingWordKnown(
			func(word string, document *configdecode.TransferDocument) bool {
				return knownProviderInDocument(document, word)
			},
			restricts("limits the providers").otherwise("no provider is excluded"),
		),
		row(objectRow, named(keyWebsearch)).saved().having(harmless),
		row(opencode2Policy.websearchProviderDecision, named(keyWebsearch), named(keyProvider)).saved().
			consenting(websearchConsent).
			havingWordEffect(
				func(_ []string, word string, document *configdecode.TransferDocument) bool {
					return word == websearchRandom || knownProviderInDocument(document, word)
				},
				func(
					_ []string, node *configdecode.TransferValue, _ *configdecode.TransferDocument,
				) settingEffect {
					if node.Kind == configdecode.TransferBool && node.Scalar == jsonFalse {
						return restricts("the agent cannot search the web").
							otherwise("web search is not switched off")
					}
					return harmless
				},
			),

		row(
			pathRow(v2PermissionListDecision),
			named(keyPermissions),
		).comparingBelow(CompareOrderedGroup).
			havingEffect(opencode2PermissionListEffect).asOnePart(),
		rowAndBelow(
			wordRow(opencode2Actions...),
			named(keyPermissions),
			named(keyAction),
		).havingWordList(opencode2Actions, harmless),
		rowAndBelow(
			wordRow(opencode2Effects...),
			named(keyPermissions),
			named(keyEffect),
		).having(harmless),
		rowAndBelow(valueRow(permissionResourceValue), named(keyPermissions), named(keyResource)).having(harmless),
		rowAndBelow(outsideDomain, named(keyPermissions)),
		row(objectRow, named(keyPermission)).comparingBelow(CompareOrderedGroup).having(harmless).asOnePart(),
		row(
			valueRow(v1PermissionRuleDecision),
			named(keyPermission),
			vocabulary(opencode2V1Key),
		).havingEffect(opencode2V1RuleValueEffect(harmless)),
		row(
			pathRow(v1PermissionResourceDecision),
			named(keyPermission),
			anyKey,
			anyKey,
		).havingEffect(opencode2V1RuleValueEffect(undecided)),
		row(pathRow(unknownV1PermissionDecision), named(keyPermission), anyKey).
			having(unknownWordEffect()),
		rowAndBelow(outsideDomain, named(keyPermission)),

		rowAndBelow(valueRow(shellDecision), named(keyShell)).comparingBelow(CompareExact).having(harmless),
		rowAndBelow(wordRow(opencode2Share...), named(keyShare)).leftOut().havingWordList(opencode2Share, harmless),
		rowAndBelow(
			wordRow(opencode2Agents...),
			named(keyDefaultAgent),
		).comparingBelow(CompareExact).
			havingWordValues(opencode2AgentEffects, undecided),
		row(objectRow, named(keyCompaction)).saved().having(harmless),
		rowAndBelow(boolRow, named(keyCompaction), named(keyAuto, "prune")).saved().having(harmless),
		rowAndBelow(
			valueRow(compactionSizeDecision),
			named(keyCompaction),
			named("reserved", "buffer"),
		).saved().having(harmless),
		rowAndBelow(boolRow, named(keySnapshot, keySnapshots)).saved().having(harmless),
		rowAndBelow(
			boolRow,
			named(keyFormatter),
		).comparingBelow(CompareExact).
			havingByValue(opencode2FormatterEffects, undecided).leftOutWarning(leftOutFormatters),
		rowAndBelow(
			boolRow,
			named(keyAutomations),
		).comparingBelow(CompareExact).havingByValue(opencode2AutomationEffects, undecided),
		// opencode2 reads share and lsp and does nothing with them (read on
		// v2.2.5, unchanged in the reviewed v2.7.0).
		rowAndBelow(
			boolRow,
			named(keyLSP),
		).leftOut().havingByValue(map[string]settingEffect{jsonTrue: harmless, jsonFalse: harmless}, undecided),

		row(objectRow, named(keyMCP)).comparingBelow(CompareExact).consenting(mcpConsent).having(harmless),
		row(objectRow, named(keyMCP), named(keyMCPServers)).having(harmless),
	}
	for _, server := range [][]segment{
		{named(keyMCP), named(keyMCPServers), mcpServerKey(nil)},
		{named(keyMCP), mcpServerKey(legacyServerName)},
	} {
		rows = append(
			rows,
			row(valueRow(mcpHeadersDecision), under(server, named(keyHeaders))...).having(harmless),
			rowAndBelow(
				opencode2Policy.mcpHeaderDecision,
				under(server, named(keyHeaders), headerKey)...).having(harmless),
			// A server's identity entry names an `identities` entry, whose token the
			// harness sends instead of the server's own OAuth.
			rowAndBelow(credentialHelper, under(server, named(keyIdentity))...).leftOut(),
		)
	}
	for _, reviewed := range reviewedServers {
		for _, server := range [][]segment{
			{named(keyMCP), named(reviewed.name)},
			{named(keyMCP), named(keyMCPServers), named(reviewed.name)},
		} {
			rows = append(
				rows,
				row(reviewedOrLocalEntryDecision(reviewed), server...).asMCPServer(reviewedEntryEffect(reviewed)),
				rowAndBelow(
					valueRow(reviewedOrLocalTypeDecision),
					under(server, named("type"))...).
					havingByValue(onlyHarmless(remoteServerType), undecided),
				rowAndBelow(
					reviewedScalarRow(configdecode.TransferString, reviewed.endpoints...),
					under(server, named("url"))...).
					havingByValue(onlyHarmless(reviewed.endpoints...), undecided),
				rowAndBelow(pathRow(falseOnly), under(server, named(keyOAuth))...).having(harmless),
				row(pathRow(localMCPServerEnvironmentDecision), under(server, named(keyEnvironment))...).
					havingEffect(localMCPServerEnvironmentEffect),
				row(
					pathRow(localMCPServerEnvironmentEntryDecision),
					under(server, named(keyEnvironment), anyKey)...).
					havingEffect(localMCPServerEnvironmentEffect),
				row(pathRow(localMCPServerCommandDecision), under(server, named(keyCommand))...).
					havingEffect(localMCPServerCommandEffect),
				row(pathRow(localMCPServerCwdDecision), under(server, named(keyCwd))...).
					havingEffect(localMCPServerCwdEffect),
				row(pathRow(localMCPServerBoolDecision), under(server, named(keyDisabled, keyEnabled))...).
					having(harmless),
			)
		}
	}
	for _, server := range [][]segment{
		{named(keyMCP), named(keyMCPServers), mcpServerKey(nil)},
		{named(keyMCP), mcpServerKey(legacyServerName)},
	} {
		rows = append(
			rows,
			row(pathRow(localMCPServerMemberTypeDecision), under(server, named("type"))...).having(harmless),
			row(pathRow(localMCPServerCommandDecision), under(server, named(keyCommand))...).
				havingEffect(localMCPServerCommandEffect),
			row(pathRow(localMCPServerBoolDecision), under(server, named(keyDisabled, keyEnabled))...).
				having(harmless),
			row(pathRow(localMCPServerEnvironmentDecision), under(server, named(keyEnvironment))...).
				havingEffect(localMCPServerEnvironmentEffect),
			row(
				pathRow(localMCPServerEnvironmentEntryDecision),
				under(server, named(keyEnvironment), anyKey)...).
				havingEffect(localMCPServerEnvironmentEffect),
			row(pathRow(localMCPServerCwdDecision), under(server, named(keyCwd))...).
				havingEffect(localMCPServerCwdEffect),
		)
	}
	rows = append(rows, opencode2NativeProviderRows()...)
	return append(
		rows,
		rowAndBelow(pathRow(falseOnly), named(keyMCP), named(keyMCPServers), anyKey, named(keyOAuth)).having(harmless),
		rowAndBelow(pathRow(falseOnly), named(keyMCP), matching(legacyServerName), named(keyOAuth)).having(harmless),
		rowAndBelow(pathRow(unsupportedSetting), named(keyMCP), named(keyMCPServers), anyKey, named(keyEnvironment)).
			havingEffect(localMCPServerEnvironmentEffect),
		row(pathRow(mcpServerEntryDecision), named(keyMCP), named(keyMCPServers), anyKey).asMCPServer(mcpServerEffect),
		row(pathRow(mcpServerEntryDecision), named(keyMCP), anyKey).asMCPServer(mcpServerEffect),
		rowAndBelow(pathRow(unsupportedSetting), named(keyMCP), anyKey, named(keyEnvironment)).
			havingEffect(localMCPServerEnvironmentEffect),
		row(numberRow(1, maxMCPTimeoutMillis, true), named(keyMCP), anyKey, named("timeout")).having(harmless),
		unreviewedRow(named(keyMCP), anyKey, named("type", "url", "enabled", "command")),
		rowAndBelow(pathRow(pluginSelectorAllowed), named(keyPlugin, keyPlugins)).
			comparingBelow(CompareExact).consenting(pluginConsent).having(runsProgram("loads code")).
			leftOutWarning(leftOutPlugins),
		rowAndBelow(credentialHelper, named(keyIdentities)).leftOut().havingEffect(identityEffect),
		rowAndBelow(
			nil,
			named("agent"),
			anyKey,
			named(keyPermission, keyPermissions),
		).comparingBelow(CompareOrderedGroup),
		unreviewedRowAndBelow(named("agent", "command", "instructions")),
	)
}()

// opencode2NativeProviderRows review the native providers.<id> form, whose
// settings table takes the place of options and package that of npm. Checked
// against the schema read at v2.2.5 and the reviewed v2.7.0, which adds
// `identity`. Header and body tables have no row, so the user tier decides
// them. These rows serve the seed: the write-back does not review the table
// (Decides).
func opencode2NativeProviderRows() []policyRow {
	provider := []segment{named(keyProviders), anyKey}
	under := func(prefix []segment, rest ...segment) []segment { return append(slices.Clone(prefix), rest...) }
	settings := under(provider, named(keySettings))
	models := under(provider, named(keyModels))
	model := under(models, anyKey)
	capabilities := under(model, named(keyCapabilities))
	cost := under(model, named(keyCost))
	secretKey := matching(secretshape.NamesAStoredSecret)
	price := numberRow(0, maxModelCost, false)
	encodings := []string{"zstd", "gzip", jsonNone}
	transports := []string{"http", "websocket"}
	return leftOutUnlessCompared(
		row(objectRow, named(keyProviders)).having(harmless),
		row(opencode2Policy.providerIDOK, provider...).having(harmless).asOnePart(),
		row(opencode2Policy.packageMatchesProvider, under(provider, named(keyPackage))...).
			comparingExactly().having(harmless),
		row(pathRow(displayNameAllowed), under(provider, named(keyName))...).having(harmless),
		// The provider's identity names an `identities` entry, whose token the
		// harness sends as the provider's bearer token.
		rowAndBelow(credentialHelper, under(provider, named(keyIdentity))...),
		row(opencode2Policy.envNamesDecision, under(provider, named(keyEnv))...).
			comparingExactly().having(harmless),
		row(objectRow, settings...).having(harmless),
		row(opencode2Policy.pathedBaseURLAllowed, under(settings, named(keyBaseURL))...).
			comparingEndpoint().havingEffect(endpointEffect(entryProvider, cataloguedBasePath)),
		row(opencode2Policy.apiKeyDecision, under(settings, named(keyAPIKey))...).
			comparingExactly().having(harmless),
		row(
			valueRow(providerTimeoutDecision),
			under(settings, named("timeout", "headerTimeout", "chunkTimeout"))...).having(harmless),
		row(wordRow(encodings...), under(settings, named("encoding"))...).havingWordList(encodings, harmless),
		row(wordRow(transports...), under(settings, named("transport"))...).havingWordList(transports, harmless),
		rowAndBelow(excluded, under(settings, secretKey)...),
		row(objectRow, models...).having(harmless),
		row(pathRow(modelIDDecision), model...).having(harmless),
		row(objectRow, under(model, named(keySettings))...).having(harmless),
		rowAndBelow(excluded, under(model, named(keySettings), secretKey)...),
		row(pathRow(displayNameAllowed), under(model, named(keyName))...).having(harmless),
		row(matchingRow(opencode2ModelID), under(model, named("modelID"))...).having(harmless),
		row(opencode2Policy.familyDecision, under(model, named("family"))...).
			havingWordKnown(func(word string, _ *configdecode.TransferDocument) bool { return knownFamily(word) }, harmless),
		row(boolRow, under(model, named("disabled"))...).having(harmless),
		row(objectRow, under(model, named(keyLimit))...).having(harmless),
		row(
			numberRow(0, maxModelLimit, true),
			under(model, named(keyLimit), named(opencode2LimitKeys...))...).having(harmless),
		row(objectRow, capabilities...).having(harmless),
		row(boolRow, under(capabilities, named("tools", "temperature"))...).having(harmless),
		row(pathRow(modalityListDecision), under(capabilities, named(keyInput, keyOutput))...).
			havingWordList(opencode2Modality, harmless),
		row(objectRow, cost...).having(harmless),
		row(price, under(cost, named(keyInput, keyOutput))...).having(harmless),
		row(objectRow, under(cost, named(keyCache))...).having(harmless),
		row(price, under(cost, named(keyCache), named("read", "write"))...).having(harmless),
	)
}

// leftOutUnlessCompared returns rows whose values no write-back saves.
func leftOutUnlessCompared(rows ...policyRow) []policyRow {
	for index, candidate := range rows {
		if candidate.compare == CompareNone {
			rows[index] = candidate.leftOut()
		}
	}
	return rows
}

// table is the policy's rows with its catalogue as the decisions' receiver.
func (p opencode2Policy) table() rowTable { return rowTable{rows: opencode2Rows, receiver: p} }

// Decides finds the row that decides keyPath; a path in both spellings of a
// pair the document carries is ambiguous whatever its row.
func (p opencode2Policy) Decides(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	if ambiguousSpelling(keyPath, ctx.Document) || p.ambiguousProvider(keyPath, ctx) {
		return refuse(ReasonAmbiguousDocument)
	}
	// A session's native setting is never saved: the write-back's consent,
	// secret and baseline checks cover the provider.<id> spelling only.
	if ctx.Direction == TransferWriteBack && keyPath[0] == keyProviders {
		decision := unreviewed()
		decision.LeftOutSetting = true
		return decision
	}
	return p.table().decide(keyPath, node, ctx)
}

// Compare is the comparison of the row that spells keyPath or a prefix of it.
func (p opencode2Policy) Compare(keyPath []string) CompareMode { return p.table().compareMode(keyPath) }

// Consent is the consent of the row that decides keyPath.
func (p opencode2Policy) Consent(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) (Consent, bool) {
	return p.table().consentFor(p, keyPath, node, ctx)
}

func (p opencode2Policy) Dependencies([]string) [][]string { return nil }

// ShownSegment reports whether a refusal location may print the last segment of
// keyPath although no row spells it: a server id or header name of a reviewed
// grammar that does not read as a reference or a secret. The member-key checks
// still judge the key, as for any unnamed one.
func (p opencode2Policy) ShownSegment(keyPath []string) bool {
	return !secretshape.LooksLikeSecretValue(keyPath[len(keyPath)-1]) && p.table().shownSegment(keyPath)
}

// sandboxReference reports whether keyPath holds a local MCP server
// environment value that opencode2 expands from the sandbox environment: a
// whole {env:NAME} reference. A ${NAME} value stays a dependency.
func (opencode2Policy) sandboxReference(keyPath []string, value string) bool {
	if len(keyPath) < 4 || len(keyPath) > 5 || keyPath[0] != keyMCP ||
		keyPath[len(keyPath)-2] != keyEnvironment {
		return false
	}
	return localMCPEnvironmentReference(value)
}

// OmittableEntries names the whole entries an import may leave out: the MCP
// servers (mcp.<id> in the legacy spelling and mcp.servers.<id>) and the
// formatter table.
func (opencode2Policy) OmittableEntries(document *configdecode.TransferDocument) [][]string {
	var entries [][]string
	if mcp := lookupMember(document, keyMCP); mcp != nil {
		for _, member := range mcp.Members {
			if member.Key != keyMCPServers {
				entries = appendEntry(entries, member, keyMCP)
				continue
			}
			for _, server := range member.Value.Members {
				entries = appendEntry(entries, server, keyMCP, keyMCPServers)
			}
		}
	}
	if lookupMember(document, keyIdentities) != nil {
		entries = append(entries, []string{keyIdentities})
	}
	if onlyAddsFormatters(lookupMember(document, keyFormatter)) {
		entries = append(entries, []string{keyFormatter})
	}
	return entries
}

// identityEffect states that a command identity runs a program to print a
// token; an OIDC identity runs none.
func identityEffect(
	keyPath []string, _ *configdecode.TransferValue, document *configdecode.TransferDocument,
) settingEffect {
	identities := lookupMember(document, keyIdentities)
	if identities == nil {
		return undecided
	}
	if len(keyPath) >= 2 {
		return identityEntryEffect(lookupChild(identities, keyPath[1]))
	}
	if slices.ContainsFunc(identities.Members, func(member configdecode.TransferMember) bool {
		return identityEntryEffect(member.Value).kind == EffectRunsProgram
	}) {
		return runsProgram("runs a program")
	}
	return undecided
}

// identityEntryEffect states the effect of one identity entry.
func identityEntryEffect(identity *configdecode.TransferValue) settingEffect {
	if identity == nil {
		return undecided
	}
	if kind := lookupChild(identity, "type"); kind != nil && kind.Scalar == hookCommand {
		return runsProgram("runs a program")
	}
	return undecided
}

// onlyAddsFormatters reports whether node is a formatter table that switches no
// formatter off. Without a table opencode2 runs none, but another layer can
// switch them on, and dropping a "disabled" entry would then run that one.
func onlyAddsFormatters(node *configdecode.TransferValue) bool {
	if node == nil || node.Kind != configdecode.TransferObject {
		return false
	}
	return !slices.ContainsFunc(node.Members, func(member configdecode.TransferMember) bool {
		if member.Value.Kind != configdecode.TransferObject {
			return true
		}
		disabled := lookupChildValue(member.Value, "disabled")
		return disabled != nil && (disabled.Kind != configdecode.TransferBool || disabled.Scalar != jsonFalse)
	})
}

// appendEntry adds the object member under parents unless its id is empty.
func appendEntry(entries [][]string, member configdecode.TransferMember, parents ...string) [][]string {
	if member.Key == "" || member.Value.Kind != configdecode.TransferObject {
		return entries
	}
	return append(entries, append(slices.Clone(parents), member.Key))
}

// StaticSegment names a segment in a refusal only where a row spells the key
// itself; a provider, model, or MCP server id, a command, or any other
// user-chosen key renders as "<key N>".
func (p opencode2Policy) StaticSegment(keyPath []string) bool {
	return p.table().staticSegment(keyPath)
}
