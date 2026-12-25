package transfer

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

// opencode2Rows is the reviewed opencode2 policy, checked against v2.2.5: the
// first row that matches a path decides it, and a path no row matches is
// unreviewed.
var opencode2Rows = func() []policyRow {
	provider := named(providerKey())
	options := []segment{provider, anyKey, named(keyOptions)}
	model := []segment{provider, anyKey, named(keyModels), anyKey}
	under := func(prefix []segment, rest ...segment) []segment { return append(slices.Clone(prefix), rest...) }
	rows := []policyRow{
		rowAndBelow(inSetRow(opencode2SchemaURLs), named("$schema")),

		row(objectRow, provider),
		row(opencode2Policy.providerIDOK, provider, anyKey).consenting(providerConsent),
		row(opencode2Policy.npmMatchesProvider, provider, anyKey, named(keyNPM)).comparingExactly(),
		row(pathRow(displayNameAllowed), provider, anyKey, named(keyName)),
		row(objectRow, options...),
		row(opencode2Policy.baseURLAllowed, under(options, named(keyBaseURL))...).comparingExactly(),
		row(opencode2Policy.apiKeyDecision, under(options, named(keyAPIKey))...).
			comparingExactly().consenting(apiKeyConsent),
		row(boolRow, under(options, named("setCacheKey"))...),
		row(excluded, under(options, named(keyHeaders))...),
		row(excluded, under(options, matching(secretshape.NamesAStoredSecret))...),
		row(objectRow, provider, anyKey, named(keyModels)),
		row(pathRow(modelIDDecision), model...),
		rowAndBelow(excluded, under(model, named(keyHeaders))...),
		row(objectRow, under(model, named(keyOptions))...),
		rowAndBelow(excluded, under(model, named(keyOptions), matching(secretshape.NamesAStoredSecret))...),
		row(pathRow(displayNameAllowed), under(model, named(keyName))...),
		row(boolRow, under(model, named("attachment", keyReasoning, "tool_call"))...),
		row(objectRow, under(model, named(keyCost, keyLimit, keyModalities))...),
		row(opencode2Policy.familyDecision, under(model, named("family"))...),
		row(valueRow(interleavedDecision), under(model, named(keyInterleaved))...),
		row(numberRow(0, maxModelCost, false), under(model, named(keyCost), named(opencode2CostKeys...))...),
		row(numberRow(0, maxModelLimit, true), under(model, named(keyLimit), named(opencode2LimitKeys...))...),
		row(pathRow(modalityListDecision), under(model, named(keyModalities), named(keyInput, keyOutput))...),
		row(inSetRow(opencode2Reasoning), under(model, named(keyInterleaved), named(keyField))...),

		rowAndBelow(opencode2Policy.modelReferenceOK, named(keyModel, keySmallModel)).consenting(modelConsent),
		row(opencode2Policy.providerListDecision, named(keyEnabledProviders, keyDisabledProviders)).
			comparingBelow(CompareExact),
		row(objectRow, named(keyWebsearch)),
		row(opencode2Policy.websearchProviderDecision, named(keyWebsearch), named(keyProvider)).
			consenting(websearchConsent),

		row(pathRow(v2PermissionListDecision), named(keyPermissions)).comparingBelow(CompareOrderedGroup),
		rowAndBelow(inSetRow(opencode2Actions), named(keyPermissions), named(keyAction)),
		rowAndBelow(inSetRow(opencode2Effects), named(keyPermissions), named(keyEffect)),
		rowAndBelow(valueRow(permissionResourceValue), named(keyPermissions), named(keyResource)),
		rowAndBelow(outsideDomain, named(keyPermissions)),
		row(objectRow, named(keyPermission)).comparingBelow(CompareOrderedGroup),
		row(valueRow(v1PermissionRuleDecision), named(keyPermission), vocabulary(opencode2V1Key)),
		row(pathRow(v1PermissionResourceDecision), named(keyPermission), anyKey, anyKey),
		rowAndBelow(outsideDomain, named(keyPermission)),

		rowAndBelow(valueRow(shellDecision), named(keyShell)).comparingBelow(CompareExact),
		rowAndBelow(inSetRow(opencode2Share), named(keyShare)).comparingBelow(CompareExact),
		rowAndBelow(inSetRow(opencode2Agents), named(keyDefaultAgent)).comparingBelow(CompareExact),
		row(objectRow, named(keyCompaction)),
		rowAndBelow(boolRow, named(keyCompaction), named(keyAuto, "prune")),
		rowAndBelow(valueRow(compactionSizeDecision), named(keyCompaction), named("reserved", "buffer")),
		rowAndBelow(boolRow, named(keySnapshot, keySnapshots)),
		rowAndBelow(boolRow, named(keyFormatter, keyLSP)).comparingBelow(CompareExact),

		row(objectRow, named(keyMCP)).comparingBelow(CompareExact).consenting(mcpConsent),
		row(objectRow, named(keyMCP), named(keyMCPServers)),
	}
	for _, server := range [][]segment{
		{named(keyMCP), named(keyMCPServers), mcpServerKey(nil)},
		{named(keyMCP), mcpServerKey(legacyServerName)},
	} {
		rows = append(rows,
			row(valueRow(mcpHeadersDecision), under(server, named(keyHeaders))...),
			rowAndBelow(opencode2Policy.mcpHeaderDecision, under(server, named(keyHeaders), headerKey)...),
		)
	}
	for _, reviewed := range reviewedServers {
		for _, server := range [][]segment{
			{named(keyMCP), named(reviewed.name)},
			{named(keyMCP), named(keyMCPServers), named(reviewed.name)},
		} {
			rows = append(
				rows,
				row(valueRow(reviewed.decision), server...),
				rowAndBelow(
					reviewedScalarRow(configdecode.TransferString, remoteServerType),
					under(server, named("type"))...),
				rowAndBelow(
					reviewedScalarRow(configdecode.TransferString, reviewed.endpoints...),
					under(server, named("url"))...),
				rowAndBelow(pathRow(oauthDisabled), under(server, named(keyOAuth))...),
				rowAndBelow(pathRow(unsupportedMCPSetting), under(server, named(keyEnvironment))...),
				// Spelled so a refusal below them can name them.
				rowAndBelow(nil, under(server, named("command", "cwd"))...),
			)
		}
	}
	return append(
		rows,
		rowAndBelow(pathRow(oauthDisabled), named(keyMCP), named(keyMCPServers), anyKey, named(keyOAuth)),
		rowAndBelow(pathRow(oauthDisabled), named(keyMCP), matching(legacyServerName), named(keyOAuth)),
		rowAndBelow(pathRow(unsupportedMCPSetting), named(keyMCP), named(keyMCPServers), anyKey, named(keyEnvironment)),
		row(pathRow(mcpNameDecision), named(keyMCP), named(keyMCPServers), anyKey),
		row(pathRow(mcpNameDecision), named(keyMCP), anyKey),
		rowAndBelow(pathRow(unsupportedMCPSetting), named(keyMCP), anyKey, named(keyEnvironment)),
		row(numberRow(1, maxMCPTimeoutMillis, true), named(keyMCP), anyKey, named("timeout")),
		row(nil, named(keyMCP), anyKey, named("type", "url", "enabled", "command")),
		rowAndBelow(pathRow(pluginSelectorAllowed), named(keyPlugin, keyPlugins)).
			comparingBelow(CompareExact).consenting(pluginConsent),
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
