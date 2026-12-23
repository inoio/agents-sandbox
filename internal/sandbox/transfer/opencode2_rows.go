package transfer

import (
	"slices"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretshape"
)

// segment matches one segment of a row's key path: a member name the row
// spells, a name from a reviewed vocabulary or grammar, or any
// candidate-controlled name.
type segment struct {
	names []string
	match func(string) bool
	// static marks a name the policy itself spells, so a refusal may show it.
	static bool
	// shown marks a name of a reviewed grammar, which a refusal may show too.
	shown func(string) bool
}

// shows reports whether a refusal location may print name.
func (s segment) shows(name string) bool {
	return s.shown != nil && s.shown(name)
}

// named matches the member names the row spells.
func named(names ...string) segment {
	return segment{names: names, match: nil, static: true, shown: nil}
}

// vocabulary matches a name from a reviewed vocabulary, which a refusal may show.
func vocabulary(match func(string) bool) segment {
	return segment{names: nil, match: match, static: true, shown: nil}
}

// mcpServerKey matches any MCP server id, showing it in a refusal when it
// fits the server-name grammar, and applies accept to the ids it matches.
func mcpServerKey(accept func(string) bool) segment {
	return segment{names: nil, match: accept, static: false, shown: opencode2MCPName.MatchString}
}

// matching matches a candidate-controlled name of a reviewed shape.
func matching(match func(string) bool) segment {
	return segment{names: nil, match: match, static: false, shown: nil}
}

// headerKey matches any header name, showing it in a refusal when it is a plain
// token name.
var headerKey = segment{names: nil, match: nil, static: false, shown: httpHeaderName.MatchString}

// anyKey matches any candidate-controlled name: a provider, model, or MCP
// server id.
var anyKey = segment{names: nil, match: nil, static: false, shown: nil}

func (s segment) matches(name string) bool {
	switch {
	case s.names != nil:
		return slices.Contains(s.names, name)
	case s.match != nil:
		return s.match(name)
	}
	return true
}

// rowDecision decides the value a row matched.
type rowDecision func(
	p opencode2Policy, keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision

// policyRow is one reviewed path of the opencode2 policy. A row decides the
// path its segments spell; a deeper row also decides every path below it. A
// nil decision leaves the path unreviewed while naming its segments.
type policyRow struct {
	path   []segment
	deeper bool
	decide rowDecision
}

// matches reports whether the row decides keyPath.
func (r policyRow) matches(keyPath []string) bool {
	if len(keyPath) < len(r.path) || len(keyPath) > len(r.path) && !r.deeper {
		return false
	}
	return r.spells(keyPath)
}

// spells reports whether the row's segments match keyPath's, as far as both go.
func (r policyRow) spells(keyPath []string) bool {
	for index, step := range r.path[:min(len(r.path), len(keyPath))] {
		if !step.matches(keyPath[index]) {
			return false
		}
	}
	return true
}

func row(decide rowDecision, path ...segment) policyRow {
	return policyRow{path: path, deeper: false, decide: decide}
}

func rowAndBelow(decide rowDecision, path ...segment) policyRow {
	return policyRow{path: path, deeper: true, decide: decide}
}

// Decisions that read only the value.
func valueRow(decide func(*configdecode.TransferValue) Decision) rowDecision {
	return func(_ opencode2Policy, _ []string, node *configdecode.TransferValue, _ *PolicyContext) Decision {
		return decide(node)
	}
}

// reviewedScalarRow admits the one reviewed value and leaves any other to the
// user tier.
func reviewedScalarRow(kind configdecode.TransferKind, scalars ...string) rowDecision {
	return valueRow(func(node *configdecode.TransferValue) Decision {
		if node.Kind == kind && slices.Contains(scalars, node.Scalar) {
			return allow()
		}
		return unreviewed()
	})
}

// pathRow adapts a decision that needs the key path and the context.
func pathRow(decide func([]string, *configdecode.TransferValue, *PolicyContext) Decision) rowDecision {
	return func(_ opencode2Policy, keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
		return decide(keyPath, node, ctx)
	}
}

func inSetRow(values []string) rowDecision {
	return valueRow(func(node *configdecode.TransferValue) Decision { return inSet(node, values) })
}

func numberRow(low, high float64, integer bool) rowDecision {
	return valueRow(func(node *configdecode.TransferValue) Decision { return numberIn(node, low, high, integer) })
}

func refuseRow(reason TransferReason) rowDecision {
	return valueRow(func(*configdecode.TransferValue) Decision { return refuse(reason) })
}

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
		row(opencode2Policy.providerIDOK, provider, anyKey),
		row(opencode2Policy.npmMatchesProvider, provider, anyKey, named(keyNPM)),
		row(pathRow(displayNameAllowed), provider, anyKey, named(keyName)),
		row(objectRow, options...),
		row(opencode2Policy.baseURLAllowed, under(options, named(keyBaseURL))...),
		row(opencode2Policy.apiKeyDecision, under(options, named(keyAPIKey))...),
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

		rowAndBelow(opencode2Policy.modelReferenceOK, named(keyModel, keySmallModel)),
		row(opencode2Policy.providerListDecision, named(keyEnabledProviders, keyDisabledProviders)),
		row(objectRow, named(keyWebsearch)),
		row(opencode2Policy.websearchProviderDecision, named(keyWebsearch), named(keyProvider)),

		row(pathRow(v2PermissionListDecision), named(keyPermissions)),
		rowAndBelow(inSetRow(opencode2Actions), named(keyPermissions), named(keyAction)),
		rowAndBelow(inSetRow(opencode2Effects), named(keyPermissions), named(keyEffect)),
		rowAndBelow(valueRow(permissionResourceValue), named(keyPermissions), named(keyResource)),
		rowAndBelow(outsideDomain, named(keyPermissions)),
		row(objectRow, named(keyPermission)),
		row(valueRow(v1PermissionRuleDecision), named(keyPermission), vocabulary(opencode2V1Key)),
		row(pathRow(v1PermissionResourceDecision), named(keyPermission), anyKey, anyKey),
		rowAndBelow(outsideDomain, named(keyPermission)),

		rowAndBelow(valueRow(shellDecision), named(keyShell)),
		rowAndBelow(inSetRow(opencode2Share), named(keyShare)),
		rowAndBelow(inSetRow(opencode2Agents), named(keyDefaultAgent)),
		row(objectRow, named(keyCompaction)),
		rowAndBelow(boolRow, named(keyCompaction), named(keyAuto, "prune")),
		rowAndBelow(valueRow(compactionSizeDecision), named(keyCompaction), named("reserved", "buffer")),
		rowAndBelow(boolRow, named(keySnapshot, keySnapshots, keyFormatter, keyLSP)),

		row(objectRow, named(keyMCP)),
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
	return append(rows,
		rowAndBelow(pathRow(oauthDisabled), named(keyMCP), named(keyMCPServers), anyKey, named(keyOAuth)),
		rowAndBelow(pathRow(oauthDisabled), named(keyMCP), matching(legacyServerName), named(keyOAuth)),
		rowAndBelow(pathRow(unsupportedMCPSetting), named(keyMCP), named(keyMCPServers), anyKey, named(keyEnvironment)),
		row(pathRow(mcpNameDecision), named(keyMCP), named(keyMCPServers), anyKey),
		row(pathRow(mcpNameDecision), named(keyMCP), anyKey),
		rowAndBelow(pathRow(unsupportedMCPSetting), named(keyMCP), anyKey, named(keyEnvironment)),
		row(numberRow(1, maxMCPTimeoutMillis, true), named(keyMCP), anyKey, named("timeout")),
		row(nil, named(keyMCP), anyKey, named("type", "url", "enabled", "command")),

		rowAndBelow(pathRow(pluginSelectorAllowed), named(keyPlugin, keyPlugins)),
		rowAndBelow(nil, named("agent", "command", "instructions")),
	)
}()

// Decides finds the row that decides keyPath; a path in both spellings of a
// pair the document carries is ambiguous whatever its row.
func (p opencode2Policy) Decides(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	if ambiguousSpelling(keyPath, ctx.Document) {
		return refuse(ReasonAmbiguousDocument)
	}
	for _, candidate := range opencode2Rows {
		if candidate.matches(keyPath) {
			if candidate.decide == nil {
				return unreviewed()
			}
			return candidate.decide(p, keyPath, node, ctx)
		}
	}
	return unreviewed()
}

func (p opencode2Policy) DecidesContainer(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	return p.Decides(keyPath, node, ctx)
}

// ShownSegment reports whether a refusal location may print the last segment of
// keyPath although no row spells it: a server id or header name of a reviewed
// grammar that does not read as a reference or a secret. The member-key checks
// still judge the key, as for any unnamed one.
func (opencode2Policy) ShownSegment(keyPath []string) bool {
	last := len(keyPath) - 1
	name := keyPath[last]
	if secretshape.LooksLikeSecretValue(name) {
		return false
	}
	for _, candidate := range opencode2Rows {
		if len(candidate.path) > last && candidate.path[last].shows(name) && candidate.spells(keyPath) {
			return true
		}
	}
	return false
}

// OmittableEntries names the MCP servers of document, the whole entries an
// import may leave out: mcp.<id> in the legacy spelling and mcp.servers.<id>.
func (opencode2Policy) OmittableEntries(document *configdecode.TransferDocument) [][]string {
	mcp := lookupMember(document, keyMCP)
	if mcp == nil {
		return nil
	}
	var entries [][]string
	for _, member := range mcp.Members {
		if member.Key == keyMCPServers {
			for _, server := range member.Value.Members {
				entries = appendEntry(entries, server, keyMCP, keyMCPServers)
			}
			continue
		}
		entries = appendEntry(entries, member, keyMCP)
	}
	return entries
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
func (opencode2Policy) StaticSegment(keyPath []string) bool {
	last := len(keyPath) - 1
	for _, candidate := range opencode2Rows {
		if len(candidate.path) > last && candidate.path[last].static && candidate.spells(keyPath) {
			return true
		}
	}
	return false
}
