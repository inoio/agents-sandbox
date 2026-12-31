package transfer

// gomutants:disable-regexp ^\s*return\s(allow\(\)|CompareNone)$ RETURN_ZERO reason="allow() is the zero Decision and CompareNone the zero CompareMode, so RETURN_ZERO compiles to the identical value"

import (
	"net"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/Masterminds/semver/v3"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/modelsdev"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretshape"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer/versions"
)

// opencode2HostGateway is the name under which a sandbox reaches the host.
const opencode2HostGateway = "host.microsandbox.internal"

// openAICompatibleNPM is the provider package of a provider outside the
// catalogue.
const openAICompatibleNPM = "@ai-sdk/openai-compatible"

// openAICompatibleRoute is opencode2's own package for the same endpoints.
const openAICompatibleRoute = "@opencode/ai/providers/openai-compatible"

const (
	maxDisplayNameRunes   = 64
	maxPermissionResource = 256
	maxModelCost          = 1000
	maxModelLimit         = 100_000_000
	maxCompactionBuffer   = 1_000_000
	maxMCPTimeoutMillis   = 600_000
	maxProviderTimeout    = 86_400_000
)

// Member names and values the rows match.
const (
	keySnapshot          = "snapshot"
	keySnapshots         = "snapshots"
	agentPlan            = "plan"
	agentBuild           = "build"
	keyShare             = "share"
	keyModalities        = "modalities"
	keyReasoning         = "reasoning"
	keySmallModel        = "small_model"
	keyDefaultAgent      = "default_agent"
	keyNPM               = "npm"
	keyInterleaved       = "interleaved"
	keyField             = "field"
	keyShell             = "shell"
	keyWebsearch         = "websearch"
	keyEnabledProviders  = "enabled_providers"
	keyDisabledProviders = "disabled_providers"
	keyAuto              = "auto"
	keyInput             = "input"
	keyModel             = "model"
	keyCompaction        = "compaction"
	keyFormatter         = "formatter"
	keyModels            = "models"
	keyAPIKey            = "apiKey"
	keyCost              = "cost"
	keyEnvironment       = "environment"
	keyAction            = "action"
	keyHeaders           = "headers"
	jsonTrue             = "true"
	keyProvider          = "provider"
	keyOptions           = "options"
	keyIdentities        = "identities"
	keyProviders         = "providers"
	keySettings          = "settings"
	keyPackage           = "package"
	keyCapabilities      = "capabilities"
	keyCache             = "cache"
	keyPermission        = "permission"
	keyPermissions       = "permissions"
	keyOutput            = "output"
	keyLimit             = "limit"
	keyBaseURL           = "baseURL"
	keyName              = "name"
	keyResource          = "resource"
	keyEffect            = "effect"
	websearchRandom      = "random"
	keyLSP               = "lsp"
	keyMCP               = "mcp"
	keyPlugin            = "plugin"
	keyPlugins           = "plugins"
	keyMCPServers        = "servers"
	keyOAuth             = "oauth"
	context7             = "context7"
	context7Endpoint     = "https://mcp.context7.com/mcp"
	githubServerName     = "github"
	githubEndpoint       = "https://api.githubcopilot.com/mcp/"
	githubReadonlyURL    = "https://api.githubcopilot.com/mcp/readonly"
	remoteServerType     = "remote"
	jsonNone             = "none"
	jsonFalse            = "false"
	froBotPlugin         = "@fro.bot/opencode-plugin@0.1.0"
)

var (
	opencode2ProviderID = regexp.MustCompile(`^[a-z][a-z0-9.-]{0,63}$`)
	opencode2ModelID    = regexp.MustCompile(`^[A-Za-z0-9~][A-Za-z0-9._:@/~-]{0,127}$`)
	opencode2MCPName    = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	httpHeaderName      = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,63}$`)
	compactionPercent   = regexp.MustCompile(`^([1-9][0-9]?)%$`)
	npmPackageName      = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*$`)
)

var (
	opencode2SchemaURLs = []string{"https://opencode.ai/config.json", "https://v2.opencode.ai/config.json"}
	opencode2Effects    = []string{"allow", claudePermissionAsk, claudePermissionDeny}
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
	// opencode2SpellingPairs pairs each v1 spelling with the v2 spelling
	// opencode2 normalizes it to.
	opencode2SpellingPairs = [][2]string{
		{keyPermission, keyPermissions},
		{keyPlugin, keyPlugins},
		{keyMCP + "." + context7, keyMCP + "." + keyMCPServers + "." + context7},
		{keyMCP + "." + githubServerName, keyMCP + "." + keyMCPServers + "." + githubServerName},
		{keySnapshot, keySnapshots},
		{"compaction.reserved", "compaction.buffer"},
	}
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

func cataloguedBasePath(urlPath string) bool { return catalogueBasePaths()[urlPath] }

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
	// declared and canonical hold each provider table's ids, as written and
	// as canonicalProviderID names them.
	declared  map[providerID]bool
	canonical map[providerID]bool
}

type providerID struct{ table, id string }

func opencode2TransferPolicy() TransferPolicy {
	return opencode2Policy{
		catalogue: modelsdev.Pin(),
		providers: &providerIndex{document: nil, unitIDs: nil, counts: nil, declared: nil, canonical: nil},
	}
}

func (opencode2Policy) Name() string           { return "opencode2" }
func (opencode2Policy) HarnessVersion() string { return versions.Reviewed["opencode2"] }

// opencode2ConfigUnit is the profile's statement of the files opencode2 reads
// together; the policy only decides what to do with each.
var opencode2ConfigUnit = sync.OnceValue(func() agent.ConfigUnit { return configUnitOf(opencode2PolicyName) })

const opencode2PolicyName = "opencode2"

// FileSupported admits the config files the profile's unit says the transfer
// copies (opencode.json and opencode.jsonc); every other opencode*.json* name,
// config.json included, is outside.
func (opencode2Policy) FileSupported(filePath string) bool {
	return opencode2ConfigUnit().Reads(path.Base(filePath))
}

// UnitMember admits every file the profile's unit names: the files opencode2
// reads together.
func (opencode2Policy) UnitMember(filePath string) bool {
	return opencode2ConfigUnit().Reads(path.Base(filePath))
}

// UnitFiles lists the files opencode2 reads, in its config directory.
func (opencode2Policy) UnitFiles() []string {
	return opencode2ConfigUnit().HomePaths()
}

// ManagedFile is the file the launcher merges its config into.
func (opencode2Policy) ManagedFile() string {
	return opencode2ConfigUnit().ManagedPath()
}

// ProviderEntry is provider.<id>.
func (opencode2Policy) ProviderEntry(provider string) []string {
	return []string{providerKey(), provider}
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

// providerIDOK checks a provider id against the G3 grammar and refuses two
// ids that derive the same <ID>_API_KEY.
func (p opencode2Policy) providerIDOK(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	id := keyPath[1]
	if !opencode2ProviderID.MatchString(id) {
		return refuse(ReasonValueOutsideDomain)
	}
	if p.derivedNameCount(ctx, readback.DerivedEnvVarName(id)) > 1 {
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
		index.declared = map[providerID]bool{}
		index.canonical = map[providerID]bool{}
		for _, table := range []string{providerKey(), keyProviders} {
			// Only an object has members.
			if providers := lookupMember(ctx.Document, table); providers != nil {
				for _, member := range providers.Members {
					index.declared[providerID{table, member.Key}] = true
					index.canonical[providerID{table, canonicalProviderID(member.Key)}] = true
				}
			}
		}
		for _, id := range documentProviderIDs(ctx.Document) {
			index.counts[readback.DerivedEnvVarName(id)]++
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

// packageMatchesProvider admits the native form's spellings of the npm value
// npmMatchesProvider admits: the AI SDK specifier, or opencode2's own route for
// the OpenAI-compatible one. Any other package loads code nobody reviewed.
func (p opencode2Policy) packageMatchesProvider(
	keyPath []string, node *configdecode.TransferValue, _ *PolicyContext,
) Decision {
	npm := openAICompatibleNPM
	if known, ok := p.catalogue.ProviderFor(keyPath[1]); ok {
		npm = known.NPM
	}
	want := []string{"aisdk:" + npm}
	if npm == openAICompatibleNPM {
		want = append(want, openAICompatibleRoute)
	}
	return inSet(node, want)
}

// envNamesDecision admits the native env list: each name is a reference to the
// secret that supplies the provider's key, like {env:NAME}, so a declaration
// must cover the provider's host and key headers.
func (p opencode2Policy) envNamesDecision(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	return flatListItem(keyPath, node, ctx, allow(), func(item *configdecode.TransferValue) Decision {
		if item.Kind != configdecode.TransferString || !isEnvVarName(item.Scalar) {
			return refuse(ReasonValueOutsideDomain)
		}
		host, hasHost := hostsForProvider(ctx.Document, keyPath[1], p.catalogue)
		if !hasHost {
			return refuse(ReasonCredentialUnclassified)
		}
		keyHeaders := p.configKeyHeaders(keyPath[1], host)
		_, declared := scopesFor(ctx.DeclaredEnvVars, ctx.HeaderScopes, item.Scalar, keyHeaders)
		if !declared && ctx.Direction == TransferSeed &&
			uninterceptedPortEndpoint(ctx.Document, keyProviders, keyPath[1], keySettings, keyBaseURL) {
			return refuse(ReasonCredentialEndpointPort)
		}
		return declaredReference(ctx, CredentialBinding{
			Provider: keyPath[1], EnvVar: item.Scalar, Hosts: []string{host}, Host: host,
			Form: ReferenceEnv, KeyHeaders: keyHeaders,
		})
	})
}

// providerTimeoutDecision admits a duration in milliseconds, or false for none.
func providerTimeoutDecision(node *configdecode.TransferValue) Decision {
	if node.Kind == configdecode.TransferBool && node.Scalar == jsonFalse {
		return allow()
	}
	return numberIn(node, 0, maxProviderTimeout, false)
}

// providerOption is a provider's setting under either spelling of its entry:
// provider.<id>.options or providers.<id>.settings. A document holding both for
// one provider refuses, so the first found is the only one.
func providerOption(document *configdecode.TransferDocument, provider, name string) *configdecode.TransferValue {
	if option := lookupMember(document, providerKey(), provider, keyOptions, name); option != nil {
		return option
	}
	return lookupMember(document, keyProviders, provider, keySettings, name)
}

// canonicalProviderID is the id opencode2 files a provider under: it renames two
// retired v1 ids.
func canonicalProviderID(id string) string {
	switch id {
	case "azure-cognitive-services":
		return "azure"
	case "google-vertex-anthropic":
		return "google-vertex"
	}
	return id
}

// ambiguousProvider reports whether keyPath is a provider entry whose provider
// the document declares under both spellings, or one of a retired id that its
// table holds beside the successor.
func (p opencode2Policy) ambiguousProvider(keyPath []string, ctx *PolicyContext) bool {
	if len(keyPath) != 2 || !slices.Contains([]string{providerKey(), keyProviders}, keyPath[0]) {
		return false
	}
	index := p.providerIndexFor(ctx)
	id := canonicalProviderID(keyPath[1])
	if id != keyPath[1] && index.declared[providerID{keyPath[0], id}] {
		return true
	}
	return index.canonical[providerID{providerKey(), id}] && index.canonical[providerID{keyProviders, id}]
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
		!cataloguedBasePath(strings.TrimSuffix(endpoint.EscapedPath(), "/")) {
		return refuse(ReasonValueOutsideDomain)
	}
	switch endpoint.Scheme {
	case schemeHTTPS:
		return allow()
	case schemeHTTP:
		if localEndpointHost(endpoint.Hostname()) || !providerHasAPIKey(ctx.Document, keyPath[1]) {
			return allow()
		}
	}
	return refuse(ReasonValueOutsideDomain)
}

// pathedBaseURLAllowed is baseURLAllowed, except that a URL refused for its path
// alone is left to the user tier. A path under providers may hold an account id
// its owner declares, so only a known key shape refuses there; under provider
// any path that may carry a token does.
func (p opencode2Policy) pathedBaseURLAllowed(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	decision := p.baseURLAllowed(keyPath, node, ctx)
	// A value that is no string has no host, so it refuses again below.
	if decision.Disposition != Refuse || holdsReference(node.Scalar) {
		return decision
	}
	carriesToken := mayHoldToken
	if keyPath[0] == keyProviders {
		carriesToken = secretshape.LooksLikeSecretValue
	}
	bare := *node
	bare.Scalar = withoutPath(node.Scalar, carriesToken)
	if p.baseURLAllowed(keyPath, &bare, ctx).Disposition == Refuse {
		return decision
	}
	return unreviewed()
}

// providerBaseURLRefused reports whether the provider's baseURL is one the
// policy refuses, so the unit cannot install and no secret should be offered.
// A missing baseURL takes the catalogue default and is not refused.
func (p opencode2Policy) providerBaseURLRefused(keyPath []string, ctx *PolicyContext) bool {
	baseURL := providerOption(ctx.Document, keyPath[1], keyBaseURL)
	return baseURL != nil && p.pathedBaseURLAllowed(keyPath, baseURL, ctx).Disposition == Refuse
}

// httpsHostGateway reports whether the provider's baseURL is an https URL on
// the host gateway.
func httpsHostGateway(document *configdecode.TransferDocument, provider string) bool {
	baseURL := providerOption(document, provider, keyBaseURL)
	if baseURL == nil {
		return false
	}
	endpoint, err := url.Parse(baseURL.Scalar)
	return err == nil && endpoint.Scheme == schemeHTTPS && strings.EqualFold(endpoint.Hostname(), opencode2HostGateway)
}

// uninterceptedPortEndpoint reports whether the URL at the member path is an
// https one with an explicit port other than 443. The runtime intercepts only
// port 443, so it substitutes no secret there. A local host is exempt, since
// port 443 would not help there either.
func uninterceptedPortEndpoint(document *configdecode.TransferDocument, path ...string) bool {
	address := lookupMember(document, path...)
	if address == nil {
		return false
	}
	endpoint, err := url.Parse(address.Scalar)
	// gomutants:disable-next-line EXPRESSION_REMOVE reason="every caller refuses a URL that does not parse before it asks"
	return err == nil && endpoint.Scheme == schemeHTTPS && endpoint.Port() != "" &&
		strings.TrimLeft(endpoint.Port(), "0") != "443" &&
		!localEndpointHost(endpoint.Hostname())
}

// refusesUninterceptedPortCredential reports whether the transfer must refuse
// the credential node at credentialPath because its endpoint URL at addressPath
// is on a port where the runtime substitutes no secret. The seed has no
// baseline and refuses every such credential; a write-back refuses only a new
// or changed one, since a literal the user keeps unchanged in the managed config
// must not block saving other settings.
func refusesUninterceptedPortCredential(
	ctx *PolicyContext, credentialPath []string, node *configdecode.TransferValue, addressPath ...string,
) bool {
	if !uninterceptedPortEndpoint(ctx.Document, addressPath...) {
		return false
	}
	comparison, _ := ctx.Baseline.Compare(credentialPath, node)
	return comparison != NodeEqual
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
	keyHeaders := p.configKeyHeaders(keyPath[1], host)
	// A literal yields no name, which nothing declares.
	_, declared := scopesFor(ctx.DeclaredEnvVars, ctx.HeaderScopes, name, keyHeaders)
	baseURL := append(slices.Clone(keyPath[:3]), keyBaseURL)
	switch {
	case !isReference && holdsReference(node.Scalar):
		return refuse(ReasonUnauthorizedReference)
	case !hasHost:
		return refuse(ReasonCredentialUnclassified)
	case !isReference && httpsHostGateway(ctx.Document, keyPath[1]):
		// The host-gateway HTTPS route delivers the placeholder unsubstituted,
		// so a migrated key would never authenticate there.
		return refuse(ReasonCredentialUnclassified)
	case !isReference && refusesUninterceptedPortCredential(ctx, keyPath, node, baseURL...):
		return refuse(ReasonCredentialEndpointPort)
	case !declared && ctx.Direction == TransferSeed && uninterceptedPortEndpoint(ctx.Document, baseURL...):
		return refuse(ReasonCredentialEndpointPort)
	case !isReference:
		return Decision{Disposition: StaticCredential, Reason: "", Binding: &CredentialBinding{
			Provider: keyPath[1], EnvVar: readback.DerivedEnvVarName(keyPath[1]), Hosts: []string{host}, Host: host,
			KeyHeaders: keyHeaders,
		}}
	}
	if !declared && p.providerBaseURLRefused(keyPath, ctx) {
		// The unit refuses on its baseURL (a key over http to a remote host, a
		// pattern, userinfo, query, or path outside the catalogue), so creating a
		// secret would not help.
		return refuse(ReasonDependencyMissing)
	}
	decision := declaredReference(ctx, CredentialBinding{
		Provider: keyPath[1], EnvVar: name, Hosts: []string{host}, Host: host, Form: form, KeyHeaders: keyHeaders,
	})
	if _, headerBound := ctx.HeaderScopes[name]; headerBound && !declared {
		decision.Meaning = headerLimitMeaning(keyHeaders)
	}
	return decision
}

// configKeyHeaders are the headers the key of the config provider id is
// limited to: only when the catalogue lists the id and the key goes to that
// provider's own host.
func (p opencode2Policy) configKeyHeaders(id, host string) []string {
	return p.catalogue.ListedKeyHeadersFor(id, []string{host})
}

// headerLimitMeaning states why a declaration limited to header fields does not
// cover a provider key sent in keyHeaders, empty for any header.
func headerLimitMeaning(keyHeaders []string) string {
	const subject = "it references a secret whose `header_fields` must "
	if len(keyHeaders) == 0 {
		return subject + "be removed"
	}
	return subject + "cover `" + strings.Join(keyHeaders, "`, `") + "`, or be removed"
}

// hostsForProvider returns a provider's endpoint host: its baseURL's host,
// else the catalogue's API host, else the catalogue's reviewed SDK default
// host.
func hostsForProvider(
	document *configdecode.TransferDocument, provider string, catalogue *modelsdev.Catalogue,
) (string, bool) {
	if baseURL := providerOption(document, provider, keyBaseURL); baseURL != nil &&
		baseURL.Kind == configdecode.TransferString {
		// A host that is a pattern would scope the secret to every host it matches.
		if endpoint, err := url.Parse(baseURL.Scalar); err == nil && secretHostName.MatchString(endpoint.Hostname()) {
			return strings.ToLower(endpoint.Hostname()), true
		}
		return "", false
	}
	return catalogue.OwnHost(provider)
}

// modelReferenceOK admits "<provider>/<model>", split at the first "/", whose
// provider and model the unit or the catalogue declares, or whose provider the
// catalogue declares and whose model reads as no token.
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
	if unitDeclares(ctx, providerKey(), provider, keyModels, model) ||
		unitDeclares(ctx, keyProviders, provider, keyModels, model) || p.catalogue.HasModel(provider, model) {
		return allow()
	}
	// A catalogued provider may have released the model after the catalogue.
	if _, catalogued := p.catalogue.ProviderFor(provider); catalogued && !mayHoldToken(model) {
		return allow()
	}
	return refuse(ReasonValueOutsideDomain)
}

// modelEffect names a model the catalogue does not know, so that an import
// shows which one it takes over.
func modelEffect(
	_ []string, node *configdecode.TransferValue, _ *configdecode.TransferDocument,
) settingEffect {
	provider, model, _ := strings.Cut(node.Scalar, "/")
	if modelsdev.Pin().HasModel(provider, model) {
		return harmless
	}
	return settingEffect{
		kind:           EffectHarmless,
		reason:         "a model the built-in catalogue does not list",
		ownChoice:      false,
		without:        "",
		askAlways:      false,
		withholdsValue: mayHoldToken(model),
		shellCommand:   false,
		copiesScript:   false,
		quoted:         "",
	}
}

func (p opencode2Policy) providerListDecision(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	return flatListItem(keyPath, node, ctx, allow(), func(item *configdecode.TransferValue) Decision {
		return wordIn(item, p.knownProvider(ctx, item.Scalar))
	})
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

// knownProviderInDocument reports whether a document alone declares id or the
// catalogue knows it, for the effect a provider list states.
func knownProviderInDocument(document *configdecode.TransferDocument, id string) bool {
	if !opencode2ProviderID.MatchString(id) {
		return false
	}
	if _, ok := modelsdev.Pin().ProviderFor(id); ok {
		return true
	}
	return slices.Contains(documentProviderIDs(document), id)
}

// knownFamily reports whether the catalogue publishes family.
func knownFamily(family string) bool { return modelsdev.Pin().HasFamily(family) }

// unitDeclares reports whether the document or another document of its unit
// holds the member path: the harness merges them, so a name either declares
// resolves in both.
func unitDeclares(ctx *PolicyContext, names ...string) bool {
	documents := append([]*configdecode.TransferDocument{ctx.Document}, ctx.UnitDocuments...)
	return slices.ContainsFunc(documents, func(document *configdecode.TransferDocument) bool {
		return lookupMember(document, names...) != nil
	})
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

// pluginSelectorAllowed admits a reviewed singleton and leaves other registry
// selectors to the user tier.
func pluginSelectorAllowed(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	list := unreviewed()
	if reviewedPluginList(lookupMember(ctx.Document, keyPath...)) {
		list = allow()
	}
	return flatListItem(keyPath, node, ctx, list, func(item *configdecode.TransferValue) Decision {
		if invalidPluginSelector(item) {
			return refuse(ReasonValueOutsideDomain)
		}
		return list
	})
}

func reviewedPluginList(node *configdecode.TransferValue) bool {
	// The path is present and only an array has elements.
	return len(node.Elements) == 1 && reviewedPlugin(node.Elements[0])
}

func reviewedPlugin(item *configdecode.TransferValue) bool {
	return inSet(item, []string{froBotPlugin}).Disposition == Allow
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

// mcpConsent is the consent an addition of the mcp group needs, once its
// reviewed endpoints are all the group holds; its row spells the group alone.
func mcpConsent(
	_ opencode2Policy, _ []string, node *configdecode.TransferValue, _ *PolicyContext,
) (Consent, bool) {
	return Consent{
		Kind: ConsentMCP, Provider: "", Host: "", EnvVar: "", Integration: reviewedMCPEndpoints(node),
	}, reviewedMCP(node)
}

// pluginConsent is the consent an addition of the plugin list needs.
func pluginConsent(
	_ opencode2Policy, keyPath []string, node *configdecode.TransferValue, _ *PolicyContext,
) (Consent, bool) {
	if len(keyPath) != 1 {
		return Consent{}, false
	}
	return Consent{Kind: ConsentPlugin, Provider: "", Host: "", EnvVar: "", Integration: froBotPlugin},
		reviewedPluginList(node)
}

// providerConsent is the consent a new provider entry needs.
func providerConsent(
	p opencode2Policy, keyPath []string, _ *configdecode.TransferValue, ctx *PolicyContext,
) (Consent, bool) {
	return providerConsentFor(p, ConsentProvider, keyPath[1], ctx), true
}

// apiKeyConsent is the consent a provider's API key needs.
func apiKeyConsent(
	p opencode2Policy, keyPath []string, _ *configdecode.TransferValue, ctx *PolicyContext,
) (Consent, bool) {
	return providerConsentFor(p, ConsentAPIKey, keyPath[1], ctx), true
}

// modelConsent is the consent a model target needs: the provider its id names,
// or both providers when the model moves to another one.
func modelConsent(
	_ opencode2Policy, keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) (Consent, bool) {
	if len(keyPath) != 1 || node.Kind != configdecode.TransferString {
		return Consent{}, false
	}
	provider, _, _ := strings.Cut(node.Scalar, "/")
	if previous, ok := previousModelProvider(keyPath, ctx); ok && previous != provider {
		return Consent{
			Kind: ConsentModelMove, Provider: provider, Host: "", EnvVar: "", Integration: previous,
		}, true
	}
	return providerTargetConsent(provider), true
}

// previousModelProvider is the provider of the model the launch config holds
// at keyPath, which the session may have moved.
func previousModelProvider(keyPath []string, ctx *PolicyContext) (string, bool) {
	if ctx == nil {
		return "", false
	}
	previous := lookupMember(ctx.Current, keyPath...)
	if previous == nil || previous.Kind != configdecode.TransferString {
		return "", false
	}
	provider, _, _ := strings.Cut(previous.Scalar, "/")
	return provider, provider != ""
}

// websearchConsent is the consent a web-search provider needs, unless it is
// the random one. Its endpoint may come from another config snippet.
func websearchConsent(
	_ opencode2Policy, _ []string, node *configdecode.TransferValue, _ *PolicyContext,
) (Consent, bool) {
	if node.Kind != configdecode.TransferString || node.Scalar == websearchRandom {
		return Consent{}, false
	}
	return providerTargetConsent(node.Scalar), true
}

// providerTargetConsent names a provider selected by model or web search,
// without claiming an endpoint the final config merge may supply elsewhere.
func providerTargetConsent(provider string) Consent {
	return Consent{Kind: ConsentProvider, Provider: provider, Host: "", EnvVar: "", Integration: ""}
}

func providerConsentFor(p opencode2Policy, kind ConsentKind, provider string, ctx *PolicyContext) Consent {
	host, _ := hostsForProvider(ctx.Document, provider, p.catalogue)
	return Consent{Kind: kind, Provider: provider, Host: host, EnvVar: "", Integration: ""}
}

// providerHasAPIKey reports whether the document gives provider a key: an
// apiKey other than the empty one, which holds no credential, or an env list.
func providerHasAPIKey(document *configdecode.TransferDocument, provider string) bool {
	if lookupMember(document, keyProviders, provider, keyEnv) != nil {
		return true
	}
	apiKey := providerOption(document, provider, keyAPIKey)
	return apiKey != nil && (apiKey.Kind != configdecode.TransferString || apiKey.Scalar != "")
}

// SplitProviderMember returns the index of the first document that declares a
// provider an earlier one declares. The harness merges a unit's documents, so
// one member's baseURL would redirect the other's key away from the host its
// secret is scoped to.
func SplitProviderMember(documents []*configdecode.TransferDocument) (int, bool) {
	declared := map[string]bool{}
	for index, document := range documents {
		ids := documentProviderIDs(document)
		for i, id := range ids {
			ids[i] = canonicalProviderID(id)
		}
		// One document naming a provider twice is not a split between two.
		slices.Sort(ids)
		for _, id := range slices.Compact(ids) {
			if declared[id] {
				return index, true
			}
			declared[id] = true
		}
	}
	return 0, false // gomutants:disable INTEGER_DECREMENT,INTEGER_INCREMENT reason="callers read the index only of a split"
}

// SplitMCPServerMember returns the index of the first document that gives an
// MCP server an endpoint an earlier one already gives it, in either spelling.
// The write-back cannot merge the two, and a header token would be scoped to
// one endpoint while the harness contacts the other.
func SplitMCPServerMember(documents []*configdecode.TransferDocument) (int, bool) {
	declared := map[string]bool{}
	for index, document := range documents {
		for _, id := range documentMCPEndpoints(document) {
			if declared[id] {
				return index, true
			}
			declared[id] = true
		}
	}
	return 0, false // gomutants:disable INTEGER_DECREMENT,INTEGER_INCREMENT reason="callers read the index only of a split"
}

// documentMCPEndpoints lists the ids of the MCP servers the document gives a
// type or url. A document holds one spelling of a server.
func documentMCPEndpoints(document *configdecode.TransferDocument) []string {
	var ids []string
	for _, container := range [][]string{{keyMCP}, {keyMCP, keyMCPServers}} {
		servers := lookupMember(document, container...)
		if servers == nil {
			// gomutants:disable-next-line INVERT_LOOP_CTRL reason="no mcp group means no mcp.servers group either, so stopping at the first absent container finds the same servers"
			continue
		}
		for _, server := range servers.Members {
			// Under mcp, "servers" is the native container, not a legacy server.
			if len(container) == 1 && server.Key == keyMCPServers {
				continue
			}
			if lookupChild(server.Value, "type") != nil || lookupChild(server.Value, "url") != nil {
				ids = append(ids, server.Key)
			}
		}
	}
	return ids
}

// documentProviderIDs lists the provider ids of both provider tables.
func documentProviderIDs(document *configdecode.TransferDocument) []string {
	var ids []string
	for _, table := range []string{providerKey(), keyProviders} {
		providers := lookupMember(document, table)
		if providers == nil {
			continue
		}
		// Only an object has members.
		for _, member := range providers.Members {
			ids = append(ids, member.Key)
		}
	}
	return ids
}

// modelIDDecision admits a model entry whose id the model grammar admits.
func modelIDDecision(keyPath []string, node *configdecode.TransferValue, _ *PolicyContext) Decision {
	if !opencode2ModelID.MatchString(keyPath[3]) {
		return refuse(ReasonValueOutsideDomain)
	}
	return objectOnly(node)
}

// familyDecision admits a model family the catalogue publishes.
func (p opencode2Policy) familyDecision(
	_ []string, node *configdecode.TransferValue, _ *PolicyContext,
) Decision {
	return wordIn(node, p.catalogue.HasFamily(node.Scalar))
}

// interleavedDecision admits true or an object naming the reasoning field.
func interleavedDecision(node *configdecode.TransferValue) Decision {
	if lookupChild(node, keyField) != nil ||
		node.Kind == configdecode.TransferBool && node.Scalar == jsonTrue {
		return allow()
	}
	return refuse(ReasonValueOutsideDomain)
}

// modalityListDecision admits a list of reviewed modalities.
func modalityListDecision(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	return flatListItem(keyPath, node, ctx, allow(), func(item *configdecode.TransferValue) Decision {
		return wordIn(item, slices.Contains(opencode2Modality, item.Scalar))
	})
}

// websearchProviderDecision admits false, "random", or a known provider.
func (p opencode2Policy) websearchProviderDecision(
	_ []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	if node.Kind == configdecode.TransferBool && node.Scalar == jsonFalse {
		return allow()
	}
	return wordIn(node, node.Scalar == websearchRandom || p.knownProvider(ctx, node.Scalar))
}

// v2PermissionListDecision admits the v2 rule list: each rule an object with
// exactly action, resource, and effect.
func v2PermissionListDecision(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	return flatListItem(keyPath, node, ctx, allow(), v2RuleShape)
}

// v2ActionOnlyDenies reports whether every permissions rule for action word
// has effect deny, with at least one rule naming it.
func v2ActionOnlyDenies(document *configdecode.TransferDocument, word string) bool {
	rules := lookupMember(document, keyPermissions)
	if rules == nil || rules.Kind != configdecode.TransferArray {
		return false
	}
	found := false
	for _, rule := range rules.Elements {
		action := lookupChild(rule, keyAction)
		if action == nil || action.Kind != configdecode.TransferString || action.Scalar != word {
			continue
		}
		effect := lookupChild(rule, keyEffect)
		if effect == nil || effect.Kind != configdecode.TransferString || effect.Scalar != claudePermissionDeny {
			return false
		}
		found = true
	}
	return found
}

// v2PermissionActionDecision admits a reviewed action word, or an off-list word
// in a rule whose effect is deny, and leaves other off-list words to the user.
func v2PermissionActionDecision(_ []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	if node.Kind != configdecode.TransferString || holdsReference(node.Scalar) {
		return refuseNonString(node)
	}
	if slices.Contains(opencode2Actions, node.Scalar) || ctx != nil && v2ActionOnlyDenies(ctx.Document, node.Scalar) {
		return allow()
	}
	return unreviewed()
}

// v2PermissionActionEffect is harmless for a reviewed action word and for an
// off-list word that appears only in deny rules, and asks for any other word.
func v2PermissionActionEffect(
	_ []string, node *configdecode.TransferValue, document *configdecode.TransferDocument,
) settingEffect {
	if hasUnknownWord(node, func(word string) bool {
		return slices.Contains(opencode2Actions, word) || v2ActionOnlyDenies(document, word)
	}) {
		return unknownWordEffect()
	}
	return harmless
}

// permissionResourceValue admits a v2 rule's resource from the bounded alphabet.
func permissionResourceValue(node *configdecode.TransferValue) Decision {
	if node.Kind == configdecode.TransferString && permissionResourceOK(node.Scalar) {
		return allow()
	}
	return refuse(ReasonValueOutsideDomain)
}

// v1PermissionRuleDecision admits a v1 action's effect, or its object of
// per-resource effects.
func v1PermissionRuleDecision(node *configdecode.TransferValue) Decision {
	if node.Kind == configdecode.TransferObject {
		return allow()
	}
	return wordIn(node, slices.Contains(opencode2Effects, node.Scalar))
}

// v1PermissionResourceDecision admits one per-resource effect of a v1 action.
func v1PermissionResourceDecision(keyPath []string, node *configdecode.TransferValue, _ *PolicyContext) Decision {
	if !permissionResourceOK(keyPath[2]) {
		return refuse(ReasonValueOutsideDomain)
	}
	return wordIn(node, slices.Contains(opencode2Effects, node.Scalar))
}

// v1UnknownActionDenies reports whether an unknown v1 action is not refused by
// its key's wording and its value is deny, or a non-empty object whose every
// per-resource effect is deny.
func v1UnknownActionDenies(keyPath []string, node *configdecode.TransferValue) bool {
	key := keyPath[1]
	if holdsReference(key) || secretshape.LooksLikeSecretValue(key) || secretshape.NamesAStoredSecret(key) {
		return false
	}
	if node.Kind == configdecode.TransferString {
		return node.Scalar == claudePermissionDeny
	}
	if node.Kind != configdecode.TransferObject || len(node.Members) == 0 {
		return false
	}
	for _, member := range node.Members {
		if member.Value.Kind != configdecode.TransferString || member.Value.Scalar != claudePermissionDeny {
			return false
		}
	}
	return true
}

// unknownV1PermissionDecision admits an unknown v1 action whose rule only
// denies, and leaves other unknown actions to the user tier while keeping their
// value's shape.
func unknownV1PermissionDecision(keyPath []string, node *configdecode.TransferValue, _ *PolicyContext) Decision {
	if node.Kind == configdecode.TransferObject ||
		node.Kind == configdecode.TransferString && !holdsReference(node.Scalar) {
		if v1UnknownActionDenies(keyPath, node) {
			return allow()
		}
		return unreviewed()
	}
	return refuseNonString(node)
}

// v1PermissionActionEffect states a deny-only unknown v1 action like a reviewed
// one, and asks for every other unknown action.
func v1PermissionActionEffect(
	keyPath []string, node *configdecode.TransferValue, _ *configdecode.TransferDocument,
) settingEffect {
	if v1UnknownActionDenies(keyPath, node) {
		if effect, ok := opencode2RuleEffects[node.Scalar]; ok {
			return effect
		}
		return harmless
	}
	return unknownWordEffect()
}

// compactionSizeDecision admits a percent of 1 to 99 or a token count.
func compactionSizeDecision(node *configdecode.TransferValue) Decision {
	// gomutants:disable-next-line EXPRESSION_REMOVE reason="a number, boolean, or null scalar holds no percent sign"
	if node.Kind == configdecode.TransferString && compactionPercent.MatchString(node.Scalar) {
		return allow()
	}
	return numberIn(node, 0, maxCompactionBuffer, true)
}

// mcpNameDecision leaves other MCP servers to the user tier, refusing names
// outside the grammar.
func mcpNameDecision(keyPath []string, _ *configdecode.TransferValue, _ *PolicyContext) Decision {
	if !opencode2MCPName.MatchString(keyPath[len(keyPath)-1]) {
		return refuse(ReasonValueOutsideDomain)
	}
	return unreviewed()
}

// reviewedServer is a remote MCP server the policy admits as written: its
// entry has exactly the fields below. Any other entry under the name is the
// user tier's, like other MCP servers.
type reviewedServer struct {
	name string
	// endpoints are the exact URLs the entry may name.
	endpoints []string
	// tokenHeader requires a headers table holding the Authorization header
	// alone; the header's value is decided by the header rows. Without it the
	// entry has no headers.
	tokenHeader bool
}

var reviewedServers = []reviewedServer{
	{name: context7, endpoints: []string{context7Endpoint}, tokenHeader: false},
	{name: githubServerName, endpoints: []string{githubEndpoint, githubReadonlyURL}, tokenHeader: true},
}

// ReviewedServerHosts returns the hosts of the reviewed remote MCP servers of
// the policy, which only opencode2's has.
func ReviewedServerHosts(policyName string) []string {
	if policyName != opencode2PolicyName {
		return nil
	}
	var hosts []string
	for _, server := range reviewedServers {
		for _, endpoint := range server.endpoints {
			// The endpoints are constants of this package, so they parse.
			address, _ := url.Parse(endpoint)
			hosts = append(hosts, address.Hostname())
		}
	}
	return hosts
}

// decision admits exactly the reviewed entry.
func (server reviewedServer) decision(node *configdecode.TransferValue) Decision {
	if server.reviews(node) {
		return allow()
	}
	return unreviewed()
}

func (server reviewedServer) reviews(node *configdecode.TransferValue) bool {
	// Only an object has members, so this refuses every other kind too.
	fieldCount := 3
	if server.tokenHeader {
		fieldCount++
	}
	if len(node.Members) != fieldCount {
		return false
	}
	kind, address, oauth := lookupChild(node, "type"), lookupChild(node, "url"), lookupChild(node, keyOAuth)
	// Only a string holds one of these scalars, so no kind check is needed.
	if kind == nil || kind.Scalar != remoteServerType || address == nil ||
		!slices.Contains(server.endpoints, address.Scalar) ||
		oauth == nil ||
		oauth.Kind != configdecode.TransferBool ||
		oauth.Scalar != jsonFalse {
		return false
	}
	if !server.tokenHeader {
		return true
	}
	headers := lookupChild(node, keyHeaders)
	return headers != nil && len(headers.Members) == 1 && strings.EqualFold(headers.Members[0].Key, "authorization")
}

func reviewedServerNamed(name string) (reviewedServer, bool) {
	index := slices.IndexFunc(reviewedServers, func(server reviewedServer) bool { return server.name == name })
	if index < 0 {
		return reviewedServer{}, false
	}
	return reviewedServers[index], true
}

func falseOnly(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	if node.Kind == configdecode.TransferBool && node.Scalar == jsonFalse {
		return allow()
	}
	return unsupportedSetting(keyPath, node, ctx)
}

// Unsupported integration fields stay refused even when their shape carries
// no credential. The shape check only selects the diagnostic.
func unsupportedSetting(keyPath []string, node *configdecode.TransferValue, _ *PolicyContext) Decision {
	if secretshape.EntryLeaksValue(keyPath[len(keyPath)-1], transferToAny(node)) {
		return refuse(ReasonExcludedPath)
	}
	return refuse(ReasonValueOutsideDomain)
}

// reviewedMCP reports whether the MCP group holds reviewed servers alone, in
// either spelling. A user-declared entry or sibling takes no consent here.
func reviewedMCP(node *configdecode.TransferValue) bool {
	members := reviewedMCPMembers(node)
	for _, member := range members {
		if !reviewedMCPMember(member) {
			return false
		}
	}
	return len(members) > 0
}

func reviewedMCPMember(member configdecode.TransferMember) bool {
	server, found := reviewedServerNamed(member.Key)
	return found && server.reviews(member.Value)
}

// reviewedMCPMembers are the server entries of the group, whichever spelling.
func reviewedMCPMembers(node *configdecode.TransferValue) []configdecode.TransferMember {
	if len(node.Members) == 1 && node.Members[0].Key == keyMCPServers {
		return node.Members[0].Value.Members
	}
	return node.Members
}

// reviewedMCPEndpoints names the URL of each server in the group, for the
// consent text.
func reviewedMCPEndpoints(node *configdecode.TransferValue) string {
	var endpoints []string
	for _, member := range reviewedMCPMembers(node) {
		if address := lookupChild(member.Value, "url"); address != nil {
			endpoints = append(endpoints, address.Scalar)
		}
	}
	return strings.Join(endpoints, ", ")
}

// mcpHeaderSecrets are the request headers whose credential the transfer can
// hold as a secret, by lower-cased name, with the suffix of the secret's env-var
// name.
var mcpHeaderEnvSuffixes = map[string]string{"authorization": "_TOKEN", "x-api-key": "_API_KEY"}

// mcpNeverCopiedHeaders are never copied, whatever the user authorizes: they
// carry a session or steer the request to another host or proxy.
var mcpNeverCopiedHeaders = []string{"cookie", "set-cookie", "proxy-authorization", "host"}

const (
	schemeHTTP  = "http"
	schemeHTTPS = "https"
)

// ambiguousHostSpelling reports a host the secret scope could not name exactly
// or that names no remote machine: an unspecified address, a trailing dot, a number, decimal or hexadecimal, that is not a dotted-quad
// address but that resolvers read as one, and a name below localhost.
func ambiguousHostSpelling(host string) bool {
	// A host that is no address parses to nil, which is not unspecified.
	if net.ParseIP(host).IsUnspecified() {
		return true
	}
	return strings.HasSuffix(host, ".") || strings.HasSuffix(strings.ToLower(host), ".localhost") ||
		(numericHost.MatchString(host) && net.ParseIP(host) == nil)
}

// numericHost matches a host whose every label is decimal or 0x-hexadecimal.
var numericHost = regexp.MustCompile(`^(0[xX][0-9a-fA-F]*|[0-9]+)(\.(0[xX][0-9a-fA-F]*|[0-9]+))*$`)

var secretHostName = regexp.MustCompile(`^[A-Za-z0-9.:-]+$`)

// legacyServerName matches a server id in the legacy spelling, where "servers"
// is the native spelling's container.
func legacyServerName(name string) bool { return name != keyMCPServers }

// mcpHeadersDecision admits a header table; each header is decided by its own
// row.
func mcpHeadersDecision(node *configdecode.TransferValue) Decision {
	// Only an object has members, so this refuses every other kind too.
	if len(node.Members) == 0 {
		return refuse(ReasonValueOutsideDomain)
	}
	decision := allow()
	decision.ChildrenDecided = true
	return decision
}

// mcpHeaderDecision treats a remote server's credential header like a
// provider's apiKey, scoped to the server's host and to that header: a literal
// is a static credential on the host seed, and a declared reference is
// authorized. Every other header is refused.
func (opencode2Policy) mcpHeaderDecision(
	keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext,
) Decision {
	header := keyPath[len(keyPath)-1]
	lowered := strings.ToLower(header)
	switch {
	case !httpHeaderName.MatchString(header), slices.Contains(mcpNeverCopiedHeaders, lowered):
		return refuse(ReasonMCPHeaderUnsupported)
	case !mcpCredentialHeader(header):
		// An ordinary setting of the server: the user tier authorizes it and
		// the shape rules judge its value.
		return unreviewed()
	}
	server := keyPath[:len(keyPath)-2]
	host, reachable := mcpSecretHost(ctx.Document, server)
	if !reachable || node.Kind != configdecode.TransferString {
		return refuse(ReasonMCPHeaderUnsupported)
	}
	prefix, token := mcpSplitScheme(node.Scalar)
	name := server[len(server)-1]
	binding := CredentialBinding{
		Provider: "mcp-" + name, EnvVar: "", Hosts: []string{host}, Host: host,
		Prefix: prefix, HeaderField: strings.ToLower(header),
	}
	neverSubstituted := ctx.Direction == TransferSeed &&
		uninterceptedPortEndpoint(ctx.Document, append(slices.Clone(server), "url")...)
	form, envVar, isReference := authorizableReference(token)
	switch {
	case isReference:
		_, declared := scopesFor(ctx.DeclaredEnvVars, ctx.HeaderScopes, envVar, binding.HeaderFields())
		if !declared && neverSubstituted {
			return refuse(ReasonCredentialEndpointPort)
		}
		binding.EnvVar, binding.Form = envVar, form
		return declaredReference(ctx, binding)
	case ctx.Direction != TransferSeed, token == "", holdsReference(token),
		strings.ContainsFunc(token, unicode.IsSpace):
		return refuse(ReasonMCPHeaderUnsupported)
	case neverSubstituted:
		return refuse(ReasonCredentialEndpointPort)
	}
	binding.EnvVar = mcpHeaderEnvVar(name, header)
	return Decision{Disposition: StaticCredential, Reason: "", Binding: &binding, ChildrenDecided: false}
}

// mcpCredentialHeader reports whether the header's name marks its value as a
// credential.
func mcpCredentialHeader(header string) bool {
	// The camelCase spelling and the separator-only spelling split differently:
	// XAuthToken only in the first, PRIVATE-ToKeN only in the second.
	return secretshape.NamesAStoredSecret(header) || secretshape.NamesAStoredSecret(strings.ToUpper(header))
}

// mcpHeaderEnvVar names the secret of a server's credential header:
// MCP_<SERVER>_TOKEN for Authorization, _API_KEY for X-API-Key, else the
// header's own name.
func mcpHeaderEnvVar(server, header string) string {
	suffix, known := mcpHeaderEnvSuffixes[strings.ToLower(header)]
	if !known {
		suffix = "_" + header
	}
	return "MCP_" + envVarSegment(server) + envVarSegment(suffix)
}

// envVarSegment upper-cases text and turns every character that is no letter or
// digit into an underscore.
func envVarSegment(text string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z':
			return r - 'a' + 'A'
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		}
		return '_'
	}, text)
}

// The DNS and environment-name limits: a longer host or variable name is no
// real endpoint or variable, and the offer's prompt prints both.
const (
	maximumSecretHostLength = 253
	maximumSecretNameLength = 255
)

// missingSecret refuses a reference nothing declares. A seeded {env:NAME}
// reference also names the secret that would satisfy it, so the seed can offer
// to create it; a ${NAME} reference needs the literal placeholder declared by
// hand. A bare variable name is offered by codex's own policy.
func missingSecret(ctx *PolicyContext, binding CredentialBinding) Decision {
	if binding.Form != ReferenceEnv || !offerableSecretBinding(ctx.Direction, binding) {
		return refuse(ReasonDependencyMissing)
	}
	return Decision{Disposition: Refuse, Reason: ReasonDependencyMissing, Binding: &binding, ChildrenDecided: false}
}

// offerableSecretBinding reports whether the seed may offer to create the
// secret binding lacks. A write-back never creates one, and a pattern or local
// host takes no substituted secret.
func offerableSecretBinding(direction Direction, binding CredentialBinding) bool {
	return direction == TransferSeed && secretHostName.MatchString(binding.Host) &&
		!localEndpointHost(binding.Host) && !ambiguousHostSpelling(binding.Host) &&
		!systemVariableName(binding.EnvVar) && len(binding.Host) <= maximumSecretHostLength &&
		len(binding.EnvVar) <= maximumSecretNameLength
}

// systemVariableNames are the variables the sandbox and its tools own: a secret
// of the same name would replace one inside the VM, so none is ever offered.
var systemVariableNames = []string{
	"PATH",
	"HOME",
	"USER",
	"LOGNAME",
	"SHELL",
	"PWD",
	"OLDPWD",
	"TERM",
	"TMPDIR",
	"HOSTNAME",
	"LANG",
	"LANGUAGE",
	"IFS",
	"EDITOR",
	"VISUAL",
	"PAGER",
	"DISPLAY",
	"TZ",
	"SHLVL",
	"PS1",
	"HTTP_PROXY",
	"HTTPS_PROXY",
	"ALL_PROXY",
	"NO_PROXY",
	"NODE_OPTIONS",
	"NODE_EXTRA_CA_CERTS",
	"PYTHONPATH",
	"CURL_CA_BUNDLE",
	"REQUESTS_CA_BUNDLE",
	"SSH_AUTH_SOCK",
	"SSH_ASKPASS",
	"ENV",
	"PROMPT_COMMAND",
	"CDPATH",
	"ZDOTDIR",
	"BROWSER",
	"UV_NATIVE_TLS",
	"FTP_PROXY",
	"RUBYOPT",
	"PERL5OPT",
	"GOFLAGS",
	"GOPATH",
	"GOROOT",
	"GOPROXY",
	"CI",
	"DISABLE_AUTOUPDATER",
	"GROK_DISABLE_AUTOUPDATER",
	"HERMES_HOME",
	"CODEX_HOME",
	"KIMI_CODE_NO_AUTO_UPDATE",
	"VIBE_ENABLE_UPDATE_CHECKS",
	"VIBE_ENABLE_SYSTEM_TRUST_STORE",
	"PI_SKIP_VERSION_CHECK",
	"QWEN_CODE_SYSTEM_SETTINGS_PATH",
}

// systemVariablePrefixes are the families of such variables.
var systemVariablePrefixes = []string{
	"LC_",
	"LD_",
	"XDG_",
	"SSL_",
	"MSB_",
	"BASH_",
	"DYLD_",
	"GIT_",
	"AGENTS_SANDBOX_",
	"NPM_CONFIG_",
	"OPENCODE_",
	"DOCKER_",
	"NODE_",
	"PYTHON",
	"JAVA_",
}

func systemVariableName(name string) bool {
	name = strings.ToUpper(name)
	return slices.Contains(systemVariableNames, name) ||
		slices.ContainsFunc(systemVariablePrefixes, func(prefix string) bool { return strings.HasPrefix(name, prefix) })
}

// mcpSecretHost is the host a remote server's secret is scoped to. Only an
// HTTPS request gets the placeholder substituted, and not one to this machine.
func mcpSecretHost(document *configdecode.TransferDocument, server []string) (string, bool) {
	kind := lookupMember(document, append(slices.Clone(server), "type")...)
	address := lookupMember(document, append(slices.Clone(server), "url")...)
	if kind == nil || kind.Scalar != remoteServerType || address == nil {
		return "", false
	}
	endpoint, err := url.Parse(address.Scalar)
	// The host becomes a secret scope and is shown to the user, so a wildcard
	// or a character that reorders the text is refused.
	if err != nil || endpoint.Scheme != schemeHTTPS || endpoint.User != nil ||
		!secretHostName.MatchString(endpoint.Hostname()) || localEndpointHost(endpoint.Hostname()) ||
		ambiguousHostSpelling(endpoint.Hostname()) {
		return "", false
	}
	return strings.ToLower(endpoint.Hostname()), true
}

// providerKey is the config key whose entries declare opencode2's model
// providers, as the profile's config unit names it.
func providerKey() string { return opencode2ConfigUnit().ProviderKey }
