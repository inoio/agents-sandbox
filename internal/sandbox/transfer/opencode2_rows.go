package transfer

// gomutants:disable-regexp ^\s*return\sundecided$ RETURN_ZERO reason="undecided is the zero settingEffect, so RETURN_ZERO compiles to the identical value"

import (
	"slices"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretshape"
)

var (
	objectRow     = valueRow(objectOnly)
	boolRow       = valueRow(boolOnly)
	excluded      = refuseRow(ReasonExcludedPath)
	outsideDomain = refuseRow(ReasonValueOutsideDomain)
)

// opencode2RuleEffects are the effects of a permission rule. Rules are ordered,
// so what a whole block does depends on more than one rule.
var opencode2RuleEffects = map[string]settingEffect{
	"allow":              loosensByChoice("the agent does this without asking"),
	claudePermissionAsk:  restricts("the agent asks first"),
	claudePermissionDeny: restricts("the agent may not do this"),
}

// opencode2RuleEffect is the effect of one rule, and otherwise for a value that
// is not a rule. The last matching rule wins, so beside a deny an ask can reopen
// what the deny closed and has no effect of its own.
func opencode2RuleEffect(otherwise settingEffect) rowEffect {
	return func(node *configdecode.TransferValue, document *configdecode.TransferDocument) settingEffect {
		if node.Scalar == claudePermissionAsk && (holdsDeny(lookupMember(document, keyPermissions)) ||
			holdsDeny(lookupMember(document, keyPermission))) {
			return undecided
		}
		if effect, ok := opencode2RuleEffects[node.Scalar]; ok {
			return effect
		}
		return otherwise
	}
}

// holdsDeny reports whether any string below node is "deny".
func holdsDeny(node *configdecode.TransferValue) bool {
	if node == nil {
		return false
	}
	return node.Scalar == claudePermissionDeny || slices.ContainsFunc(node.Elements, holdsDeny) ||
		slices.ContainsFunc(node.Members, func(member configdecode.TransferMember) bool {
			return holdsDeny(member.Value)
		})
}

// reviewedEntryEffect is harmless for the reviewed entry of server. Another
// entry under the name may start a process, so it has no effect.
func reviewedEntryEffect(server reviewedServer) rowEffect {
	return func(node *configdecode.TransferValue, _ *configdecode.TransferDocument) settingEffect {
		if server.reviews(node) {
			return harmless
		}
		return undecided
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
	agentPlan:  restricts("the agent plans and does not edit files"),
}

// opencode2FormatterEffects: without the setting no formatter runs, and false
// also switches off what an earlier file turned on.
var opencode2FormatterEffects = map[string]settingEffect{
	jsonTrue:  runsProgram("runs formatters on edited files"),
	jsonFalse: restricts("switches formatters off"),
}

// opencode2Rows is the reviewed opencode2 policy, checked against v2.2.5: the
// first row that matches a path decides it, and a path no row matches is
// unreviewed.
var opencode2Rows = func() []policyRow {
	provider := named(providerKey())
	options := []segment{provider, anyKey, named(keyOptions)}
	model := []segment{provider, anyKey, named(keyModels), anyKey}
	under := func(prefix []segment, rest ...segment) []segment { return append(slices.Clone(prefix), rest...) }
	rows := []policyRow{
		rowAndBelow(inSetRow(opencode2SchemaURLs), named("$schema")).having(harmless),

		row(objectRow, provider).having(harmless),
		row(opencode2Policy.providerIDOK, provider, anyKey).consenting(providerConsent).having(harmless),
		row(opencode2Policy.npmMatchesProvider, provider, anyKey, named(keyNPM)).comparingExactly().having(harmless),
		row(pathRow(displayNameAllowed), provider, anyKey, named(keyName)).having(harmless),
		row(objectRow, options...).having(harmless),
		row(opencode2Policy.baseURLAllowed, under(options, named(keyBaseURL))...).comparingExactly().having(harmless),
		row(opencode2Policy.apiKeyDecision, under(options, named(keyAPIKey))...).
			comparingExactly().consenting(apiKeyConsent).having(harmless),
		row(boolRow, under(options, named("setCacheKey"))...).having(harmless),
		row(excluded, under(options, named(keyHeaders))...),
		row(excluded, under(options, matching(secretshape.NamesAStoredSecret))...),
		row(objectRow, provider, anyKey, named(keyModels)).having(harmless),
		row(pathRow(modelIDDecision), model...).having(harmless),
		rowAndBelow(excluded, under(model, named(keyHeaders))...),
		row(objectRow, under(model, named(keyOptions))...).having(harmless),
		rowAndBelow(excluded, under(model, named(keyOptions), matching(secretshape.NamesAStoredSecret))...),
		row(pathRow(displayNameAllowed), under(model, named(keyName))...).having(harmless),
		row(boolRow, under(model, named("attachment", keyReasoning, "tool_call"))...).having(harmless),
		row(objectRow, under(model, named(keyCost, keyLimit, keyModalities))...).having(harmless),
		row(opencode2Policy.familyDecision, under(model, named("family"))...).having(harmless),
		row(valueRow(interleavedDecision), under(model, named(keyInterleaved))...).having(harmless),
		row(
			numberRow(0, maxModelCost, false),
			under(model, named(keyCost), named(opencode2CostKeys...))...).having(harmless),
		row(
			numberRow(0, maxModelLimit, true),
			under(model, named(keyLimit), named(opencode2LimitKeys...))...).having(harmless),
		row(
			pathRow(modalityListDecision),
			under(model, named(keyModalities), named(keyInput, keyOutput))...).having(harmless),
		row(inSetRow(opencode2Reasoning), under(model, named(keyInterleaved), named(keyField))...).having(harmless),

		rowAndBelow(
			opencode2Policy.modelReferenceOK,
			named(keyModel, keySmallModel),
		).consenting(modelConsent).
			having(harmless),
		row(opencode2Policy.providerListDecision, named(keyEnabledProviders, keyDisabledProviders)).
			comparingBelow(CompareExact).having(restricts("limits the providers")),
		row(objectRow, named(keyWebsearch)).having(harmless),
		row(opencode2Policy.websearchProviderDecision, named(keyWebsearch), named(keyProvider)).
			consenting(websearchConsent).
			havingByValue(map[string]settingEffect{jsonFalse: restricts("the agent cannot search the web")}, harmless),

		row(
			pathRow(v2PermissionListDecision),
			named(keyPermissions),
		).comparingBelow(CompareOrderedGroup).
			having(harmless),
		rowAndBelow(inSetRow(opencode2Actions), named(keyPermissions), named(keyAction)).having(harmless),
		rowAndBelow(
			inSetRow(opencode2Effects),
			named(keyPermissions),
			named(keyEffect),
		).havingEffect(opencode2RuleEffect(undecided)),
		rowAndBelow(valueRow(permissionResourceValue), named(keyPermissions), named(keyResource)).having(harmless),
		rowAndBelow(outsideDomain, named(keyPermissions)),
		row(objectRow, named(keyPermission)).comparingBelow(CompareOrderedGroup).having(harmless),
		row(
			valueRow(v1PermissionRuleDecision),
			named(keyPermission),
			vocabulary(opencode2V1Key),
		).havingEffect(opencode2RuleEffect(harmless)),
		row(
			pathRow(v1PermissionResourceDecision),
			named(keyPermission),
			anyKey,
			anyKey,
		).havingEffect(opencode2RuleEffect(undecided)),
		rowAndBelow(outsideDomain, named(keyPermission)),

		rowAndBelow(valueRow(shellDecision), named(keyShell)).comparingBelow(CompareExact).having(harmless),
		rowAndBelow(inSetRow(opencode2Share), named(keyShare)).comparingBelow(CompareExact).having(harmless),
		rowAndBelow(
			inSetRow(opencode2Agents),
			named(keyDefaultAgent),
		).comparingBelow(CompareExact).
			havingByValue(opencode2AgentEffects, undecided),
		row(objectRow, named(keyCompaction)).having(harmless),
		rowAndBelow(boolRow, named(keyCompaction), named(keyAuto, "prune")).having(harmless),
		rowAndBelow(
			valueRow(compactionSizeDecision),
			named(keyCompaction),
			named("reserved", "buffer"),
		).having(harmless),
		rowAndBelow(boolRow, named(keySnapshot, keySnapshots)).having(harmless),
		rowAndBelow(
			boolRow,
			named(keyFormatter),
		).comparingBelow(CompareExact).
			havingByValue(opencode2FormatterEffects, undecided),
		// opencode2 reads share and lsp and does nothing with them (v2.2.5).
		rowAndBelow(
			boolRow,
			named(keyLSP),
		).comparingBelow(CompareExact).
			havingByValue(map[string]settingEffect{jsonTrue: harmless, jsonFalse: harmless}, undecided),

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
		)
	}
	for _, reviewed := range reviewedServers {
		for _, server := range [][]segment{
			{named(keyMCP), named(reviewed.name)},
			{named(keyMCP), named(keyMCPServers), named(reviewed.name)},
		} {
			rows = append(
				rows,
				row(valueRow(reviewed.decision), server...).havingEffect(reviewedEntryEffect(reviewed)),
				rowAndBelow(
					reviewedScalarRow(configdecode.TransferString, remoteServerType),
					under(server, named("type"))...).
					havingByValue(onlyHarmless(remoteServerType), undecided),
				rowAndBelow(
					reviewedScalarRow(configdecode.TransferString, reviewed.endpoints...),
					under(server, named("url"))...).
					havingByValue(onlyHarmless(reviewed.endpoints...), undecided),
				rowAndBelow(pathRow(falseOnly), under(server, named(keyOAuth))...).having(harmless),
				rowAndBelow(pathRow(unsupportedSetting), under(server, named(keyEnvironment))...),
				// Spelled so a refusal below them can name them.
				rowAndBelow(nil, under(server, named("command", "cwd"))...),
			)
		}
	}
	return append(
		rows,
		rowAndBelow(pathRow(falseOnly), named(keyMCP), named(keyMCPServers), anyKey, named(keyOAuth)).having(harmless),
		rowAndBelow(pathRow(falseOnly), named(keyMCP), matching(legacyServerName), named(keyOAuth)).having(harmless),
		rowAndBelow(pathRow(unsupportedSetting), named(keyMCP), named(keyMCPServers), anyKey, named(keyEnvironment)),
		row(pathRow(mcpNameDecision), named(keyMCP), named(keyMCPServers), anyKey),
		row(pathRow(mcpNameDecision), named(keyMCP), anyKey),
		rowAndBelow(pathRow(unsupportedSetting), named(keyMCP), anyKey, named(keyEnvironment)),
		row(numberRow(1, maxMCPTimeoutMillis, true), named(keyMCP), anyKey, named("timeout")).having(harmless),
		row(nil, named(keyMCP), anyKey, named("type", "url", "enabled", "command")),
		rowAndBelow(pathRow(pluginSelectorAllowed), named(keyPlugin, keyPlugins)).
			comparingBelow(CompareExact).consenting(pluginConsent).having(runsProgram("loads code")),
		rowAndBelow(
			nil,
			named("agent"),
			anyKey,
			named(keyPermission, keyPermissions),
		).comparingBelow(CompareOrderedGroup),
		rowAndBelow(nil, named("agent", "command", "instructions")),
	)
}()

// table is the policy's rows with its catalogue as the decisions' receiver.
func (p opencode2Policy) table() rowTable { return rowTable{rows: opencode2Rows, receiver: p} }

// Decides finds the row that decides keyPath; a path in both spellings of a
// pair the document carries is ambiguous whatever its row.
func (p opencode2Policy) Decides(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	if ambiguousSpelling(keyPath, ctx.Document) {
		return refuse(ReasonAmbiguousDocument)
	}
	return p.table().decide(keyPath, node, ctx)
}

func (p opencode2Policy) DecidesContainer(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	return p.Decides(keyPath, node, ctx)
}

// Compare is the comparison of the row that spells keyPath or a prefix of it.
func (p opencode2Policy) Compare(keyPath []string) CompareMode { return p.table().compareMode(keyPath) }

// Consent is the consent of the row that decides keyPath.
func (p opencode2Policy) Consent(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) (Consent, bool) {
	return p.table().consentFor(p, keyPath, node, ctx)
}

// ShownSegment reports whether a refusal location may print the last segment of
// keyPath although no row spells it: a server id or header name of a reviewed
// grammar that does not read as a reference or a secret. The member-key checks
// still judge the key, as for any unnamed one.
func (p opencode2Policy) ShownSegment(keyPath []string) bool {
	return !secretshape.LooksLikeSecretValue(keyPath[len(keyPath)-1]) && p.table().shownSegment(keyPath)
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
	if onlyAddsFormatters(lookupMember(document, keyFormatter)) {
		entries = append(entries, []string{keyFormatter})
	}
	return entries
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
