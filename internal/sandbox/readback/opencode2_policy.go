package readback

// gomutants:disable-regexp ^\s*return\s(allow\(\)|CompareNone)$ RETURN_ZERO reason="allow() is the zero Decision and CompareNone the zero CompareMode, so RETURN_ZERO compiles to the identical value"

import (
	"math"
	"net"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/Masterminds/semver/v3"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/modelsdev"
)

// opencode2ReviewedVersion is the opencode2 release the policy rows were
// probed against.
const opencode2ReviewedVersion = "v2.2.5"

// opencode2HostGateway is the name under which a sandbox reaches the host.
const opencode2HostGateway = "host.microsandbox.internal"

// openAICompatibleNPM is the provider package of a provider outside the
// catalogue.
const openAICompatibleNPM = "@ai-sdk/openai-compatible"

const (
	maxDisplayNameRunes   = 64
	maxPermissionResource = 256
	maxModelCost          = 1000
	maxModelLimit         = 100_000_000
	maxCompactionBuffer   = 1_000_000
	maxMCPTimeoutMillis   = 600_000
)

// Member names and values the rows match.
const (
	keySnapshot     = "snapshot"
	keySnapshots    = "snapshots"
	agentPlan       = "plan"
	agentBuild      = "build"
	keyShare        = "share"
	keyModalities   = "modalities"
	keyReasoning    = "reasoning"
	keySmallModel   = "small_model"
	keyDefaultAgent = "default_agent"
	keyNPM          = "npm"
	keyInterleaved  = "interleaved"
	keyField        = "field"
	keyShell        = "shell"
	keyWebsearch    = "websearch"
	keyAuto         = "auto"
	keyInput        = "input"
	keyModel        = "model"
	keyCompaction   = "compaction"
	keyFormatter    = "formatter"
	keyModels       = "models"
	keyAPIKey       = "apiKey"
	keyCost         = "cost"
	keyEnvironment  = "environment"
	keyAction       = "action"
	keyHeaders      = "headers"
	jsonTrue        = "true"
	keyProvider     = "provider"
	keyOptions      = "options"
	keyPermission   = "permission"
	keyPermissions  = "permissions"
	keyOutput       = "output"
	keyLimit        = "limit"
	keyBaseURL      = "baseURL"
	keyName         = "name"
	keyResource     = "resource"
	keyEffect       = "effect"
	websearchRandom = "random"
	keyLSP          = "lsp"
	keyMCP          = "mcp"
	keyPlugin       = "plugin"
	keyPlugins      = "plugins"
)

var (
	opencode2ProviderID = regexp.MustCompile(`^[a-z][a-z0-9.-]{0,63}$`)
	opencode2ModelID    = regexp.MustCompile(`^[A-Za-z0-9~][A-Za-z0-9._:@/~-]{0,127}$`)
	opencode2MCPName    = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	compactionPercent   = regexp.MustCompile(`^([1-9][0-9]?)%$`)
	npmPackageName      = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*$`)
)

var (
	opencode2SchemaURLs = []string{"https://opencode.ai/config.json", "https://v2.opencode.ai/config.json"}
	opencode2Effects    = []string{"allow", "ask", "deny"}
	// opencode2Actions are the permission actions observed in v2.2.5, minus
	// mcp.use, plugin.use, and integration.connect, which may belong to the
	// separate policies vocabulary.
	opencode2Actions = []string{
		"browser", "edit", "execute", "external_directory", "glob", "grep", "opencode_list_mcp_resources",
		"opencode_read_mcp_resource", "provider.use", "question", "read", keyShell, "skill", "skill.use",
		"subagent", "tool.use", "webfetch", keyWebsearch, "*",
	}
	// opencode2V1Aliases are the v1 permission keys opencode2 translates.
	opencode2V1Aliases = []string{"bash", "write", "patch", "task"}
	opencode2Shells    = []string{"bash", "zsh", "sh", "fish", "dash", "ksh"}
	opencode2Modality  = []string{"text", "image", "audio", "video", "pdf"}
	opencode2Share     = []string{"manual", keyAuto, "disabled"}
	opencode2Agents    = []string{agentBuild, agentPlan}
	opencode2Reasoning = []string{"reasoning_content", "reasoning_details"}
	opencode2CostKeys  = []string{
		keyInput, keyOutput, "cache_read", "cache_write", "input_audio", "output_audio", keyReasoning,
	}
	opencode2LimitKeys = []string{"context", keyOutput, keyInput}
	// opencode2TopLevel are the top-level keys a row names.
	opencode2TopLevel = []string{
		"$schema", keyProvider, keyModel, keySmallModel, "enabled_providers", "disabled_providers", keyWebsearch,
		keyPermission, keyPermissions, keyShell, keyShare, keyDefaultAgent, keyCompaction, keySnapshot, keySnapshots,
		keyFormatter, keyLSP, keyMCP, keyPlugin, keyPlugins, "agent", "command", "instructions",
	}
	opencode2ProviderMembers = []string{keyNPM, keyName, keyOptions, keyModels}
	opencode2OptionMembers   = []string{keyBaseURL, keyAPIKey, "setCacheKey", keyHeaders}
	opencode2ModelMembers    = []string{
		keyName, "attachment", keyReasoning, "tool_call", keyCost, keyLimit, keyModalities, "family", keyInterleaved,
		keyHeaders, keyOptions,
	}
	opencode2MCPMembers = []string{"type", "url", "enabled", "timeout", keyHeaders, "oauth", keyEnvironment, "command"}
	// opencode2SpellingPairs pairs each v1 spelling with the v2 spelling
	// opencode2 normalizes it to.
	opencode2SpellingPairs = [][2]string{
		{keyPermission, keyPermissions},
		{keyPlugin, keyPlugins},
		{keySnapshot, keySnapshots},
		{"compaction.reserved", "compaction.buffer"},
	}
	// opencode2Exact are the paths G4 holds at their managed value.
	opencode2Exact = []string{keyPlugin, keyPlugins, keyShell, keyShare, keyDefaultAgent, keyFormatter, keyLSP, keyMCP}
)

// catalogueBasePaths is the set of API paths the pinned catalogue publishes,
// trailing slash removed.
var catalogueBasePaths = sync.OnceValue(func() map[string]bool {
	paths := map[string]bool{"": true}
	for _, provider := range modelsdev.Pin().Providers {
		paths[strings.TrimSuffix(provider.APIPath, "/")] = true
	}
	return paths
})

// opencode2Policy is the reviewed transfer policy for opencode2.
type opencode2Policy struct {
	catalogue *modelsdev.Catalogue
	// providers caches, per document, the provider ids its unit declares and
	// how many of its own derive each <ID>_API_KEY name, so the collision and
	// membership checks stay linear.
	providers *providerIndex
}

// providerIndex indexes one document's provider ids.
type providerIndex struct {
	document *configdecode.TransferDocument
	unitIDs  map[string]bool
	counts   map[string]int
}

func opencode2TransferPolicy() TransferPolicy {
	return opencode2Policy{
		catalogue: modelsdev.Pin(),
		providers: &providerIndex{document: nil, unitIDs: nil, counts: nil},
	}
}

func (opencode2Policy) Name() string           { return "opencode2" }
func (opencode2Policy) HarnessVersion() string { return opencode2ReviewedVersion }

// FileSupported admits the two config files opencode2 reads that the seed
// copies; config.json and every other opencode*.json* name are outside.
func (opencode2Policy) FileSupported(filePath string) bool {
	base := path.Base(filePath)
	return base == "opencode.json" || base == "opencode.jsonc"
}

// UnitMember admits the three files opencode2 reads: config.json is in the
// unit though the seed never copies it.
func (p opencode2Policy) UnitMember(filePath string) bool {
	return p.FileSupported(filePath) || path.Base(filePath) == "config.json"
}

// SpellingPairs names each v1/v2 spelling pair, v1 first.
func (opencode2Policy) SpellingPairs() [][2]string { return slices.Clone(opencode2SpellingPairs) }

// opencode2Spelling maps a path under either spelling of a pair to its v2
// spelling; ok is false for a path outside every pair.
//
//deadcode:ignore reason="the write-back comparison (Slice C Task 8) folds spellings; until then only tests call it"
func opencode2Spelling(keyPath []string) ([]string, bool) {
	for _, pair := range opencode2SpellingPairs {
		for _, spelling := range pair {
			prefix := strings.Split(spelling, ".")
			if len(keyPath) >= len(prefix) && slices.Equal(keyPath[:len(prefix)], prefix) {
				return append(strings.Split(pair[1], "."), keyPath[len(prefix):]...), true
			}
		}
	}
	return nil, false
}

// StaticSegment names a segment in a refusal only where a row spells the key
// itself; a provider, model, or MCP server id, a command, or any other
// user-chosen key renders as "<key N>".
func (opencode2Policy) StaticSegment(keyPath []string) bool {
	last := keyPath[len(keyPath)-1]
	if len(keyPath) == 1 {
		return slices.Contains(opencode2TopLevel, last)
	}
	switch keyPath[0] {
	case keyProvider:
		return staticProviderSegment(keyPath)
	case keyMCP:
		return len(keyPath) == 3 && slices.Contains(opencode2MCPMembers, last)
	case keyPermissions:
		return len(keyPath) == 2 && slices.Contains([]string{keyAction, keyResource, keyEffect}, last)
	case keyPermission:
		return len(keyPath) == 2 && opencode2V1Key(last)
	case keyWebsearch:
		return len(keyPath) == 2 && last == keyProvider
	case keyCompaction:
		return len(keyPath) == 2 && slices.Contains([]string{keyAuto, "prune", "reserved", "buffer"}, last)
	}
	return false
}

func staticProviderSegment(keyPath []string) bool {
	last := keyPath[len(keyPath)-1]
	switch len(keyPath) {
	case 3:
		return slices.Contains(opencode2ProviderMembers, last)
	case 4:
		return keyPath[2] == keyOptions && slices.Contains(opencode2OptionMembers, last)
	case 5:
		return keyPath[2] == keyModels && slices.Contains(opencode2ModelMembers, last)
	case 6:
		return keyPath[2] == keyModels && (keyPath[4] == keyCost && slices.Contains(opencode2CostKeys, last) ||
			keyPath[4] == keyLimit && slices.Contains(opencode2LimitKeys, last) ||
			keyPath[4] == keyModalities && (last == keyInput || last == keyOutput) ||
			keyPath[4] == keyInterleaved && last == keyField)
	}
	return false
}

func (p opencode2Policy) DecidesContainer(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	return p.Decides(keyPath, node, ctx)
}

func (p opencode2Policy) Decides(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	if ambiguousSpelling(keyPath, ctx.Document) {
		return refuse(ReasonAmbiguousDocument)
	}
	switch keyPath[0] {
	case "$schema":
		return inSet(node, opencode2SchemaURLs)
	case keyProvider:
		return p.providerDecision(keyPath, node, ctx)
	case keyModel, keySmallModel:
		return p.modelReferenceOK(keyPath, node, ctx)
	case "enabled_providers", "disabled_providers":
		return p.providerListDecision(keyPath, node, ctx)
	case keyWebsearch:
		return p.websearchDecision(keyPath, node, ctx)
	case keyPermission, keyPermissions:
		return permissionRuleAllowed(keyPath, node, ctx)
	case keyShell:
		return shellDecision(node)
	case keyShare:
		return inSet(node, opencode2Share)
	case keyDefaultAgent:
		return inSet(node, opencode2Agents)
	case keyCompaction:
		return compactionDecision(keyPath, node)
	case keySnapshot, keySnapshots, keyFormatter, keyLSP:
		return boolOnly(keyPath, node)
	case keyMCP:
		return mcpEntryAllowed(keyPath, node, ctx)
	case keyPlugin, keyPlugins:
		return pluginSelectorAllowed(keyPath, node, ctx)
	}
	return unreviewed()
}

func (p opencode2Policy) providerDecision(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	switch {
	case len(keyPath) == 1:
		return objectOnly(node)
	case len(keyPath) == 2:
		return p.providerIDOK(keyPath, node, ctx)
	case keyPath[2] == keyNPM && len(keyPath) == 3:
		return p.npmMatchesProvider(keyPath, node, ctx)
	case keyPath[2] == keyName && len(keyPath) == 3:
		return displayNameAllowed(keyPath, node, ctx)
	case keyPath[2] == keyOptions:
		return p.providerOptionDecision(keyPath, node, ctx)
	case keyPath[2] == keyModels:
		return p.modelDecision(keyPath, node, ctx)
	}
	return unreviewed()
}

func (p opencode2Policy) providerOptionDecision(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	if len(keyPath) == 3 {
		return objectOnly(node)
	}
	switch member := keyPath[3]; {
	case len(keyPath) > 4:
		// gomutants:disable-next-line BRANCH_CASE reason="the switch falls out to the same unreviewed()"
		return unreviewed()
	case member == keyBaseURL:
		return p.baseURLAllowed(keyPath, node, ctx)
	case member == keyAPIKey:
		return p.apiKeyDecision(keyPath, node, ctx)
	case member == "setCacheKey":
		return boolOnly(keyPath, node)
	case member == keyHeaders, namesAStoredSecret(member):
		return refuse(ReasonExcludedPath)
	}
	return unreviewed()
}

func (p opencode2Policy) modelDecision(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	switch len(keyPath) {
	case 3:
		return objectOnly(node)
	case 4:
		if !opencode2ModelID.MatchString(keyPath[3]) {
			return refuse(ReasonValueOutsideDomain)
		}
		return objectOnly(node)
	}
	member := keyPath[4]
	switch {
	case member == keyHeaders:
		return refuse(ReasonExcludedPath)
	case member == keyOptions:
		if len(keyPath) > 5 && namesAStoredSecret(keyPath[5]) {
			return refuse(ReasonExcludedPath)
		}
		if len(keyPath) == 5 {
			return objectOnly(node)
		}
		return unreviewed()
	case len(keyPath) == 5:
		return p.modelMemberDecision(keyPath, node, ctx)
	case len(keyPath) == 6:
		return modelFieldDecision(keyPath, node, ctx)
	}
	return unreviewed()
}

func (p opencode2Policy) modelMemberDecision(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	switch keyPath[4] {
	case keyName:
		return displayNameAllowed(keyPath, node, ctx)
	case "attachment", keyReasoning, "tool_call":
		return boolOnly(keyPath, node)
	case keyCost, keyLimit:
		return objectOnly(node)
	case keyModalities:
		return objectOnly(node)
	case "family":
		// gomutants:disable-next-line EXPRESSION_REMOVE reason="a number, boolean, or null scalar names no catalogue family"
		if node.Kind == configdecode.TransferString && p.catalogue.HasFamily(node.Scalar) {
			return allow()
		}
		return refuse(ReasonValueOutsideDomain)
	case keyInterleaved:
		if lookupChild(node, keyField) != nil ||
			node.Kind == configdecode.TransferBool && node.Scalar == jsonTrue {
			return allow()
		}
		return refuse(ReasonValueOutsideDomain)
	}
	return unreviewed()
}

// modelFieldDecision decides a member of a model's cost, limit, modalities,
// or interleaved object.
func modelFieldDecision(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	group, field := keyPath[4], keyPath[5]
	switch {
	case group == keyCost && slices.Contains(opencode2CostKeys, field):
		return numberIn(node, 0, maxModelCost, false)
	case group == keyLimit && slices.Contains(opencode2LimitKeys, field):
		return numberIn(node, 0, maxModelLimit, true)
	case group == keyModalities && (field == keyInput || field == keyOutput):
		return flatListItem(keyPath, node, ctx, allow(), func(item *configdecode.TransferValue) Decision {
			return inSet(item, opencode2Modality)
		})
	case group == keyInterleaved && field == keyField:
		return inSet(node, opencode2Reasoning)
	}
	return unreviewed()
}

// providerIDOK checks a provider id against the G3 grammar and refuses two
// ids that derive the same <ID>_API_KEY.
func (p opencode2Policy) providerIDOK(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	id := keyPath[1]
	if !opencode2ProviderID.MatchString(id) {
		return refuse(ReasonValueOutsideDomain)
	}
	if p.derivedNameCount(ctx, derivedEnvVarName(id)) > 1 {
		return refuse(ReasonCredentialConflict)
	}
	return objectOnly(node)
}

// derivedNameCount returns how many of the document's provider ids derive
// name; ids are unique keys, so a count above one is a collision.
func (p opencode2Policy) derivedNameCount(ctx *PolicyContext, name string) int {
	return p.providerIndexFor(ctx).counts[name]
}

// providerIndexFor returns the index of the walked document's provider ids,
// building it on the first lookup for that document.
func (p opencode2Policy) providerIndexFor(ctx *PolicyContext) *providerIndex {
	index := p.providers
	if index.document != ctx.Document {
		index.document = ctx.Document
		index.unitIDs = map[string]bool{}
		index.counts = map[string]int{}
		for _, id := range documentProviderIDs(ctx.Document) {
			index.counts[derivedEnvVarName(id)]++
		}
		for _, document := range append([]*configdecode.TransferDocument{ctx.Document}, ctx.UnitDocuments...) {
			for _, id := range documentProviderIDs(document) {
				index.unitIDs[id] = true
			}
		}
	}
	return index
}

// npmMatchesProvider admits the provider's own catalogue npm value, or the
// OpenAI-compatible package for a provider outside the catalogue.
func (p opencode2Policy) npmMatchesProvider(
	keyPath []string, node *configdecode.TransferValue, _ *PolicyContext,
) Decision {
	want := openAICompatibleNPM
	if known, ok := p.catalogue.ProviderFor(keyPath[1]); ok {
		want = known.NPM
	}
	return inSet(node, []string{want})
}

// baseURLAllowed admits an http(s) URL without userinfo, query, or fragment
// whose path is empty, "/", or a catalogue API path. A provider with an
// apiKey needs https unless the host is loopback or the host gateway.
func (p opencode2Policy) baseURLAllowed(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	// gomutants:disable-next-line EXPRESSION_REMOVE reason="a number, boolean, or null scalar parses to a URL without a host, which refuses below"
	if node.Kind != configdecode.TransferString || holdsReference(node.Scalar) {
		return refuseNonString(node)
	}
	endpoint, err := url.Parse(node.Scalar)
	if err != nil || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.RawQuery != "" ||
		endpoint.ForceQuery || strings.Contains(node.Scalar, "#") ||
		!catalogueBasePaths()[strings.TrimSuffix(endpoint.EscapedPath(), "/")] {
		return refuse(ReasonValueOutsideDomain)
	}
	switch endpoint.Scheme {
	case "https":
		return allow()
	case "http":
		if localEndpointHost(endpoint.Hostname()) || !providerHasAPIKey(ctx.Document, keyPath[1]) {
			return allow()
		}
	}
	return refuse(ReasonValueOutsideDomain)
}

// httpsHostGateway reports whether the provider's baseURL is an https URL on
// the host gateway.
func httpsHostGateway(document *configdecode.TransferDocument, provider string) bool {
	baseURL := lookupMember(document, keyProvider, provider, keyOptions, keyBaseURL)
	if baseURL == nil {
		return false
	}
	endpoint, err := url.Parse(baseURL.Scalar)
	return err == nil && endpoint.Scheme == "https" && strings.EqualFold(endpoint.Hostname(), opencode2HostGateway)
}

// localEndpointHost reports whether host is loopback or the host gateway.
func localEndpointHost(host string) bool {
	if strings.EqualFold(host, "localhost") || strings.EqualFold(host, opencode2HostGateway) {
		return true
	}
	return net.ParseIP(host).IsLoopback()
}

// apiKeyDecision classifies a provider's apiKey: a literal string is a static
// credential, a ${NAME} or {env:NAME} reference is authorized only when NAME
// is declared with a host scope covering the provider's endpoint host, and a
// ${NAME} reference only when that declaration's placeholder is ${NAME}. Any
// other value, a number or an enum-looking literal included, never matches a
// finite domain (G2).
func (p opencode2Policy) apiKeyDecision(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	if node.Kind != configdecode.TransferString {
		return refuse(ReasonCredentialUnclassified)
	}
	if node.Scalar == "" {
		// An empty key, common for a local endpoint, holds no credential.
		return allow()
	}
	host, hasHost := hostsForProvider(ctx.Document, keyPath[1], p.catalogue)
	form, name, isReference := authorizableReference(node.Scalar)
	switch {
	case !isReference && holdsReference(node.Scalar):
		return refuse(ReasonUnauthorizedReference)
	case !hasHost:
		return refuse(ReasonCredentialUnclassified)
	case !isReference && httpsHostGateway(ctx.Document, keyPath[1]):
		// The host-gateway HTTPS route delivers the placeholder unsubstituted,
		// so a migrated key would never authenticate there.
		return refuse(ReasonCredentialUnclassified)
	case !isReference:
		return Decision{Disposition: StaticCredential, Reason: "", Binding: &CredentialBinding{
			Provider: keyPath[1], EnvVar: derivedEnvVarName(keyPath[1]), Hosts: []string{host},
		}}
	}
	scopes, declared := ctx.DeclaredEnvVars[name]
	covering := slices.DeleteFunc(
		slices.Clone(scopes),
		func(scope string) bool { return !hostScopeCovers(scope, host) },
	)
	switch {
	case !declared:
		return refuse(ReasonDependencyMissing)
	case form == ReferenceDollar && !ctx.LiteralPlaceholders[name]:
		return refuse(ReasonUnauthorizedReference)
	case len(covering) == 0:
		if ctx.Direction == TransferWriteBack {
			return refuse(ReasonWriteBackChanged)
		}
		return refuse(ReasonCredentialConflict)
	}
	return Decision{Disposition: AuthorizedReference, Reason: "", Binding: &CredentialBinding{
		Provider: keyPath[1], EnvVar: name, Hosts: covering,
	}}
}

// authorizableReference returns the form and name of a whole-value ${NAME}
// or {env:NAME} reference.
func authorizableReference(value string) (ReferenceForm, string, bool) {
	// A value that is no reference yields no form and no name.
	form, name, _ := referenceName(value)
	if (form == ReferenceDollar || form == ReferenceEnv) && isEnvVarName(name) {
		return form, name, true
	}
	// gomutants:disable-next-line RETURN_ZERO reason="the caller reads the form only of an authorizable reference"
	return form, "", false
}

func isEnvVarName(name string) bool {
	if name == "" || unicode.IsDigit(rune(name[0])) {
		return false
	}
	return !strings.ContainsFunc(name, func(r rune) bool {
		// gomutants:disable-next-line CONDITIONALS_BOUNDARY reason="MaxASCII is DEL, which is neither a letter nor a digit"
		return r != '_' && (r > unicode.MaxASCII || !unicode.IsLetter(r) && !unicode.IsDigit(r))
	})
}

// hostScopeCovers reports whether a declared host scope covers host: the same
// host, or a "*." pattern matching it as a subdomain.
func hostScopeCovers(scope, host string) bool {
	if suffix, wildcard := strings.CutPrefix(scope, "*."); wildcard {
		return strings.HasSuffix(strings.ToLower(host), "."+strings.ToLower(suffix))
	}
	return strings.EqualFold(scope, host)
}

// hostsForProvider returns a provider's endpoint host: its baseURL's host,
// else the catalogue's API host, else the catalogue's reviewed SDK default
// host.
func hostsForProvider(
	document *configdecode.TransferDocument, provider string, catalogue *modelsdev.Catalogue,
) (string, bool) {
	if baseURL := lookupMember(document, keyProvider, provider, keyOptions, keyBaseURL); baseURL != nil &&
		baseURL.Kind == configdecode.TransferString {
		if endpoint, err := url.Parse(baseURL.Scalar); err == nil && endpoint.Hostname() != "" {
			return strings.ToLower(endpoint.Hostname()), true
		}
		return "", false
	}
	known, _ := catalogue.ProviderFor(provider)
	if known.APIHost == "" {
		return modelsdev.DefaultHost(provider)
	}
	host := strings.ToLower(known.APIHost)
	if hostname, _, err := net.SplitHostPort(host); err == nil {
		host = hostname
	}
	return host, true
}

// modelReferenceOK admits "<provider>/<model>", split at the first "/", whose
// provider and model the unit or the catalogue declares.
func (p opencode2Policy) modelReferenceOK(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	// gomutants:disable-next-line EXPRESSION_REMOVE reason="a number, boolean, or null scalar holds no slash, so its model id is empty and refuses below"
	if len(keyPath) != 1 || node.Kind != configdecode.TransferString || holdsReference(node.Scalar) {
		return refuseNonString(node)
	}
	provider, model, _ := strings.Cut(node.Scalar, "/")
	if !opencode2ProviderID.MatchString(provider) || !opencode2ModelID.MatchString(model) {
		return refuse(ReasonValueOutsideDomain)
	}
	if unitDeclares(ctx, keyProvider, provider, keyModels, model) || p.catalogue.HasModel(provider, model) {
		return allow()
	}
	return refuse(ReasonValueOutsideDomain)
}

func (p opencode2Policy) providerListDecision(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	if len(keyPath) != 1 {
		return unreviewed()
	}
	return flatListItem(keyPath, node, ctx, allow(), func(item *configdecode.TransferValue) Decision {
		if item.Kind == configdecode.TransferString && p.knownProvider(ctx, item.Scalar) {
			return allow()
		}
		return refuseNonString(item)
	})
}

func (p opencode2Policy) websearchDecision(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	switch {
	case len(keyPath) == 1:
		return objectOnly(node)
	case len(keyPath) == 2 && keyPath[1] == keyProvider:
		if node.Kind == configdecode.TransferBool && node.Scalar == "false" ||
			node.Kind == configdecode.TransferString &&
				(node.Scalar == websearchRandom || p.knownProvider(ctx, node.Scalar)) {
			return allow()
		}
		return refuse(ReasonValueOutsideDomain)
	}
	return unreviewed()
}

// knownProvider reports whether id is a provider the unit or the catalogue
// declares.
func (p opencode2Policy) knownProvider(ctx *PolicyContext, id string) bool {
	if !opencode2ProviderID.MatchString(id) {
		return false
	}
	_, catalogued := p.catalogue.ProviderFor(id)
	return catalogued || p.providerIndexFor(ctx).unitIDs[id]
}

// unitDeclares reports whether the document or another document of its unit
// holds the member path: the harness merges them, so a name either declares
// resolves in both.
func unitDeclares(ctx *PolicyContext, names ...string) bool {
	documents := append([]*configdecode.TransferDocument{ctx.Document}, ctx.UnitDocuments...)
	return slices.ContainsFunc(documents, func(document *configdecode.TransferDocument) bool {
		return lookupMember(document, names...) != nil
	})
}

// permissionRuleAllowed admits the v1 permission object and the v2 rule list:
// effects allow/ask/deny, the reviewed action names, and a resource or pattern
// from the bounded alphabet.
func permissionRuleAllowed(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	if keyPath[0] == keyPermissions {
		return v2PermissionDecision(keyPath, node, ctx)
	}
	switch len(keyPath) {
	case 1:
		return objectOnly(node)
	case 2:
		if !opencode2V1Key(keyPath[1]) {
			return refuse(ReasonValueOutsideDomain)
		}
		if node.Kind == configdecode.TransferObject {
			return allow()
		}
		return inSet(node, opencode2Effects)
	case 3:
		if !permissionResourceOK(keyPath[2]) {
			return refuse(ReasonValueOutsideDomain)
		}
		return inSet(node, opencode2Effects)
	}
	return refuse(ReasonValueOutsideDomain)
}

func v2PermissionDecision(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	if len(keyPath) == 1 {
		return flatListItem(keyPath, node, ctx, allow(), v2RuleShape)
	}
	switch keyPath[1] {
	case keyAction:
		return inSet(node, opencode2Actions)
	case keyEffect:
		return inSet(node, opencode2Effects)
	case keyResource:
		if node.Kind == configdecode.TransferString && permissionResourceOK(node.Scalar) {
			return allow()
		}
	}
	return refuse(ReasonValueOutsideDomain)
}

// v2RuleShape admits a rule object with exactly action, resource, and effect.
func v2RuleShape(node *configdecode.TransferValue) Decision {
	// A value that is no object has no members, so it never has the three.
	names := make([]string, 0, len(node.Members))
	for _, member := range node.Members {
		names = append(names, member.Key)
	}
	slices.Sort(names)
	if slices.Equal(names, []string{keyAction, keyEffect, keyResource}) {
		return allow()
	}
	return refuse(ReasonValueOutsideDomain)
}

func opencode2V1Key(key string) bool {
	return slices.Contains(opencode2Actions, key) || slices.Contains(opencode2V1Aliases, key)
}

// permissionResourceOK admits a glob or command pattern of printable ASCII
// without the reference characters "{", "}", and "$".
func permissionResourceOK(resource string) bool {
	if resource == "" || len(resource) > maxPermissionResource {
		return false
	}
	return !strings.ContainsFunc(resource, func(r rune) bool {
		return r < ' ' || r > '~' || strings.ContainsRune("{}$`\\", r)
	})
}

func shellDecision(node *configdecode.TransferValue) Decision {
	// A number, boolean, or null scalar names no shell.
	name := node.Scalar
	for _, prefix := range []string{"/bin/", "/usr/bin/"} {
		if trimmed, found := strings.CutPrefix(name, prefix); found {
			name = trimmed
			break
		}
	}
	if slices.Contains(opencode2Shells, name) {
		return allow()
	}
	return refuse(ReasonValueOutsideDomain)
}

func compactionDecision(keyPath []string, node *configdecode.TransferValue) Decision {
	if len(keyPath) == 1 {
		return objectOnly(node)
	}
	switch keyPath[1] {
	case keyAuto, "prune":
		return boolOnly(keyPath, node)
	case "reserved", "buffer":
		// gomutants:disable-next-line EXPRESSION_REMOVE reason="a number, boolean, or null scalar holds no percent sign"
		if node.Kind == configdecode.TransferString && compactionPercent.MatchString(node.Scalar) {
			return allow()
		}
		return numberIn(node, 0, maxCompactionBuffer, true)
	}
	return unreviewed()
}

// mcpEntryAllowed leaves every MCP server unreviewed until the D7 endpoint
// path list exists; a server's credential-bearing members never transfer.
func mcpEntryAllowed(keyPath []string, node *configdecode.TransferValue, _ *PolicyContext) Decision {
	switch len(keyPath) {
	case 1:
		return objectOnly(node)
	case 2:
		if !opencode2MCPName.MatchString(keyPath[1]) {
			return refuse(ReasonValueOutsideDomain)
		}
		return unreviewed()
	}
	if slices.Contains([]string{keyHeaders, "oauth", keyEnvironment}, keyPath[2]) {
		return refuse(ReasonExcludedPath)
	}
	if len(keyPath) == 3 && keyPath[2] == "timeout" {
		return numberIn(node, 1, maxMCPTimeoutMillis, true)
	}
	return unreviewed()
}

// pluginSelectorAllowed leaves plugins to the user tier and refuses any
// selector that is not an npm registry name with an optional exact version.
func pluginSelectorAllowed(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	return flatListItem(keyPath, node, ctx, unreviewed(), func(item *configdecode.TransferValue) Decision {
		if invalidPluginSelector(item) {
			return refuse(ReasonValueOutsideDomain)
		}
		return unreviewed()
	})
}

func invalidPluginSelector(item *configdecode.TransferValue) bool {
	return item.Kind != configdecode.TransferString || !npmRegistrySelector(item.Scalar)
}

// flatListItem decides a list row: the field at keyPath must be an array,
// which takes list, and each element is decided by item. The walker visits an
// array's elements under the array's own path, so a node is the field when it
// is the value the document holds at keyPath, else an element.
func flatListItem(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext, list Decision,
	item func(*configdecode.TransferValue) Decision,
) Decision {
	if node != lookupMember(ctx.Document, keyPath...) {
		return item(node)
	}
	if node.Kind != configdecode.TransferArray {
		return refuse(ReasonValueOutsideDomain)
	}
	return list
}

// npmRegistrySelector admits "name" or "name@x.y.z", scoped names included.
func npmRegistrySelector(selector string) bool {
	name := selector
	if at := strings.LastIndex(selector, "@"); at > 0 {
		if _, err := semver.StrictNewVersion(selector[at+1:]); err != nil {
			return false
		}
		name = selector[:at]
	}
	return npmPackageName.MatchString(name)
}

// displayNameAllowed admits a printable name of at most 64 characters.
func displayNameAllowed(_ []string, node *configdecode.TransferValue, _ *PolicyContext) Decision {
	if node.Kind != configdecode.TransferString || utf8.RuneCountInString(node.Scalar) > maxDisplayNameRunes ||
		strings.ContainsFunc(node.Scalar, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return refuseNonString(node)
	}
	return allow()
}

// ambiguousSpelling reports whether keyPath is either spelling of a pair the
// document carries both of.
func ambiguousSpelling(keyPath []string, document *configdecode.TransferDocument) bool {
	for _, pair := range opencode2SpellingPairs {
		first, second := strings.Split(pair[0], "."), strings.Split(pair[1], ".")
		if (slices.Equal(keyPath, first) || slices.Equal(keyPath, second)) &&
			lookupMember(document, first...) != nil && lookupMember(document, second...) != nil {
			return true
		}
	}
	return false
}

func (opencode2Policy) Compare(keyPath []string) CompareMode {
	switch {
	case keyPath[0] == keyPermission || keyPath[0] == keyPermissions:
		return CompareOrderedGroup
	case len(keyPath) >= 3 && keyPath[0] == "agent" &&
		(keyPath[2] == keyPermission || keyPath[2] == keyPermissions):
		return CompareOrderedGroup
	case slices.Contains(opencode2Exact, keyPath[0]):
		return CompareExact
	case len(keyPath) == 3 && keyPath[0] == keyProvider && keyPath[2] == keyNPM:
		return CompareExact
	case len(keyPath) == 4 && keyPath[0] == keyProvider && keyPath[2] == keyOptions &&
		(keyPath[3] == keyBaseURL || keyPath[3] == keyAPIKey):
		return CompareExact
	}
	return CompareNone
}

// Consent reports the individual consent a write-back addition at keyPath
// needs when the baseline lacks it: a provider entry, a model or websearch
// target naming a provider, or a provider's apiKey. It leaves EnvVar to the
// write-back comparison, which knows the candidate's binding.
func (p opencode2Policy) Consent(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) (Consent, bool) {
	var provider string
	kind := ConsentProvider
	switch {
	case len(keyPath) == 2 && keyPath[0] == keyProvider:
		provider = keyPath[1]
	case len(keyPath) == 4 && keyPath[0] == keyProvider && keyPath[2] == keyOptions && keyPath[3] == keyAPIKey:
		provider, kind = keyPath[1], ConsentAPIKey
	case len(keyPath) == 1 && (keyPath[0] == keyModel || keyPath[0] == keySmallModel):
		if node.Kind != configdecode.TransferString {
			return Consent{}, false
		}
		provider, _, _ = strings.Cut(node.Scalar, "/")
	case slices.Equal(keyPath, []string{keyWebsearch, keyProvider}):
		if node.Kind != configdecode.TransferString || node.Scalar == websearchRandom {
			return Consent{}, false
		}
		provider = node.Scalar
	default:
		return Consent{}, false
	}
	host, _ := hostsForProvider(ctx.Document, provider, p.catalogue)
	return Consent{Kind: kind, Provider: provider, Host: host, EnvVar: ""}, true
}

// providerHasAPIKey reports whether the document gives provider an apiKey
// other than the empty one, which holds no credential.
func providerHasAPIKey(document *configdecode.TransferDocument, provider string) bool {
	apiKey := lookupMember(document, keyProvider, provider, keyOptions, keyAPIKey)
	return apiKey != nil && (apiKey.Kind != configdecode.TransferString || apiKey.Scalar != "")
}

// documentProviderIDs lists the provider ids the document declares.
func documentProviderIDs(document *configdecode.TransferDocument) []string {
	providers := lookupMember(document, keyProvider)
	if providers == nil || providers.Kind != configdecode.TransferObject {
		return nil
	}
	ids := make([]string, 0, len(providers.Members))
	for _, member := range providers.Members {
		ids = append(ids, member.Key)
	}
	return ids
}

// lookupMember follows member names from the document root; nil when a step
// is missing or not an object.
func lookupMember(document *configdecode.TransferDocument, names ...string) *configdecode.TransferValue {
	if document == nil {
		return nil
	}
	node := document.Root
	for _, name := range names {
		if node = lookupChild(node, name); node == nil {
			return nil
		}
	}
	return node
}

// lookupChild returns node's member value named name; nil when it has none.
func lookupChild(node *configdecode.TransferValue, name string) *configdecode.TransferValue {
	index := slices.IndexFunc(node.Members, func(member configdecode.TransferMember) bool {
		return member.Key == name
	})
	if index < 0 {
		return nil
	}
	return node.Members[index].Value
}

// gomutants:disable-next-line RETURN_ZERO reason="Allow is the zero Disposition, so allow() is the zero Decision"
func allow() Decision { return Decision{Disposition: Allow, Reason: "", Binding: nil} }

func unreviewed() Decision {
	return Decision{Disposition: Unreviewed, Reason: ReasonUnsupportedPath, Binding: nil}
}

func refuse(reason TransferReason) Decision {
	return Decision{Disposition: Refuse, Reason: reason, Binding: nil}
}

// refuseNonString refuses a value outside a string row's domain; a reference
// refuses as one.
func refuseNonString(node *configdecode.TransferValue) Decision {
	// gomutants:disable-next-line EXPRESSION_REMOVE reason="a number, boolean, or null scalar holds no reference"
	if node.Kind == configdecode.TransferString && holdsReference(node.Scalar) {
		return refuse(ReasonUnauthorizedReference)
	}
	return refuse(ReasonValueOutsideDomain)
}

func inSet(node *configdecode.TransferValue, values []string) Decision {
	// gomutants:disable-next-line EXPRESSION_REMOVE reason="no reviewed value set holds a number, true, false, or null"
	if node.Kind == configdecode.TransferString && slices.Contains(values, node.Scalar) {
		return allow()
	}
	return refuseNonString(node)
}

func objectOnly(node *configdecode.TransferValue) Decision {
	if node.Kind == configdecode.TransferObject {
		return allow()
	}
	return refuse(ReasonValueOutsideDomain)
}

func boolOnly(_ []string, node *configdecode.TransferValue) Decision {
	if node.Kind == configdecode.TransferBool {
		return allow()
	}
	return refuse(ReasonValueOutsideDomain)
}

// numberIn admits a number from low to high, and only an integral one when
// integer.
func numberIn(node *configdecode.TransferValue, low, high float64, integer bool) Decision {
	if node.Kind != configdecode.TransferNumber {
		return refuse(ReasonValueOutsideDomain)
	}
	// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT reason="ParseFloat treats every bit size but 32 as 64"
	number, err := strconv.ParseFloat(node.Scalar, 64)
	// gomutants:disable-next-line EXPRESSION_REMOVE reason="a JSON number fails to parse only out of range, where ParseFloat returns an infinity or zero that the bounds or the integer check refuse"
	if err != nil || number < low || number > high || integer && number != math.Trunc(number) {
		return refuse(ReasonValueOutsideDomain)
	}
	return allow()
}
