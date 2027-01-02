package transfer

// gomutants:disable-regexp ^\s*return\s(allow\(\)|undecided)$ RETURN_ZERO reason="allow() is the zero Decision and undecided the zero settingEffect, so RETURN_ZERO compiles to the identical value"
// gomutants:disable-regexp ^\s*return\s(nil,\spiEndpointRemote,\sfalse|piEndpointRemote)$ RETURN_ZERO reason="piEndpointRemote is the zero piEndpointKind, so RETURN_ZERO compiles to the identical value"

import (
	"encoding/json"
	"net"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
)

// piUnitProviderKey is the provider table the pi unit's provider file declares
// models under, piModelsEndpointKey the member whose URL the endpoint rules
// review, and piModalities the model input modalities pi reads.
const (
	piUnitProviderKey   = "providers"
	piModelsEndpointKey = "baseUrl"
	piModalityText      = "text"
	piModalityImage     = "image"
)

var piModalities = []string{piModalityText, piModalityImage}

// piDummyKey is the one literal credential a pi provider on the host-gateway
// route may keep as plain text: the apiKey value of the canonical Ollama
// example in pi 1.12.0 docs/models.md, whose server ignores it.
const piDummyKey = "ollama"

// piChatApis are the chat APIs pi-ai 1.12.0 registers (dist/compat.js
// BUILTIN_APIS) that a provider can run from a baseUrl plus apiKey pair,
// sorted: the vocabulary `api` reviews. Every other built-in chat API needs
// its own cloud login or a per-account configuration, so agents-sandbox never
// copies such a value silently.
var piChatApis = []string{
	"anthropic-messages", "google-generative-ai", "mistral-conversations",
	"openai-completions", "openai-responses",
}

// piBuiltinAPIHosts pins the default baseUrl host of every built-in pi-ai
// 1.12.0 provider that declares one static endpoint (dist/providers/*.js),
// sorted by id: a built-in id whose models.json baseUrl points elsewhere is a
// reroute, and its entry refuses with or without a key. The built-in ids
// without an entry (amazon-bedrock, azure, cloudflare-ai-gateway,
// cloudflare-workers-ai, google-vertex, opencode, opencode-go, radius,
// typesafe) resolve their endpoint per model, account, or login, so the
// transfer cannot name the host a reroute would move away from. openrouter
// resolves its chat endpoints per API beside the one provider default URL its
// pi 1.12.0 bundle spells, which piBuiltinAPIURLs pins instead.
var piBuiltinAPIHosts = []piBuiltinAPIHost{
	{"ant-ling", "api.ant-ling.com"},
	{"anthropic", "api.anthropic.com"},
	{"baseten", "inference.baseten.co"},
	{"cerebras", "api.cerebras.ai"},
	{"deepseek", "api.deepseek.com"},
	{"fireworks", "api.fireworks.ai"},
	{"github-copilot", "api.individual.githubcopilot.com"},
	{"google", "generativelanguage.googleapis.com"},
	{"google-ai-ultra", "generativelanguage.googleapis.com"},
	{"groq", "api.groq.com"},
	{"huggingface", "router.huggingface.co"},
	{"kimi-coding", "api.kimi.com"},
	{"meta", "api.meta.ai"},
	{"minimax", "api.minimax.io"},
	{"minimax-cn", "api.minimaxi.com"},
	{"mistral", "api.mistral.ai"},
	{"moonshotai", "api.moonshot.ai"},
	{"moonshotai-cn", "api.moonshot.cn"},
	{"nvidia", "integrate.api.nvidia.com"},
	{piIDOpenAI, "api.openai.com"},
	{"openai-codex", "chatgpt.com"},
	{"qwen-token-plan", "token-plan.maas.qwencloudapi.com"},
	{"qwen-token-plan-cn", "token-plan.maas.qianwenaiapi.com"},
	{"qwen-token-plan-individual", "token-plan.maas.qwencloudapi.com"},
	{"qwen-token-plan-individual-cn", "token-plan.maas.qianwenaiapi.com"},
	{"together", "api.together.ai"},
	{"vercel-ai-gateway", "ai-gateway.vercel.sh"},
	{"xai", "api.x.ai"},
	{"xiaomi", "api.xiaomimimo.com"},
	{"xiaomi-token-plan-ams", "token-plan-ams.xiaomimimo.com"},
	{"xiaomi-token-plan-cn", "token-plan-cn.xiaomimimo.com"},
	{"xiaomi-token-plan-sgp", "token-plan-sgp.xiaomimimo.com"},
	{"zai", "api.z.ai"},
	{"zai-coding-cn", "open.bigmodel.cn"},
}

// piBuiltinAPIHost is one built-in provider default host of the pin.
type piBuiltinAPIHost struct {
	id   string
	host string
}

// piBuiltinAPIURLs pins the default baseUrl of the built-in pi-ai 1.12.0
// providers whose bundle creates the provider on one static endpoint while its
// models resolve per API or login: pi 1.12.0 (package of the release, its
// pi-ai openrouterProvider's createProvider) spells openrouter on
// OPENROUTER_BASE_URL with an envApiKeyAuth of OPENROUTER_API_KEY. The other
// built-in ids without an entry spell no provider default, so their models'
// per-API baseUrls are no pin: a baseUrl equal to the pinned one, one trailing
// slash apart, is what pi 1.12.0 reaches itself, and an entry holding it moves
// the endpoint nowhere.
var piBuiltinAPIURLs = []piBuiltinAPIURL{
	{"openrouter", "https://openrouter.ai/api/v1"},
}

// piBuiltinAPIURL is one built-in provider default URL of the pin.
type piBuiltinAPIURL struct {
	id  string
	url string
}

// piBuiltinAPIURLOf is the built-in default URL of id when pi 1.12.0 pins one.
func piBuiltinAPIURLOf(id string) (string, bool) {
	index := slices.IndexFunc(piBuiltinAPIURLs, func(url piBuiltinAPIURL) bool { return url.id == id })
	if index < 0 {
		// gomutants:disable-next-line RETURN_ZERO reason="an unpinned built-in id names no default URL, which callers refuse"
		return "", false
	}
	return piBuiltinAPIURLs[index].url, true
}

// piProviderIDPattern is the provider id pi's own provider entries spell: a
// lowercase name of letters, digits, hyphens and underscores, which the
// reviewed key derives the secret name <ID>_API_KEY from.
var piProviderIDPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,49}$`)

// piAPIPathSegment is one segment of a reviewed API URL path: plain spelling,
// and none of the wordings the endpoint rules refuse. The path is reviewed
// when all of its segments fit the spelling and none reads as a token.
var piAPIPathSegment = regexp.MustCompile(`^[A-Za-z0-9._~-]{1,256}$`)

// piProviderModelID is the id of one pi chat model: the same spelling pi's
// model terms and per-model settings keys read, with the colon pi's own ids
// carry (qwen2.5-coder:7b), which a thinking suffix behind it renders.
var piProviderModelID = regexp.MustCompile(`^[A-Za-z0-9.~][A-Za-z0-9._~/:-]{0,127}$`)

// piEndpointKind is what a provider endpoint host names, as reached from the
// VM the provider runs in.
type piEndpointKind int

const (
	// piEndpointRemote is a plain DNS name or a dotted-quad address outside the
	// VM's loopback.
	piEndpointRemote piEndpointKind = iota
	// piEndpointLoopback is the VM itself: the provider would call itself.
	piEndpointLoopback
	// piEndpointGateway is the sandbox's gateway to the host.
	piEndpointGateway
)

// piEndpointKindOf reports what host names: the VM's loopback, the host
// gateway, or a remote endpoint.
func piEndpointKindOf(host string) piEndpointKind {
	if strings.EqualFold(host, opencode2HostGateway) {
		return piEndpointGateway
	}
	if strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback() {
		return piEndpointLoopback
	}
	return piEndpointRemote
}

// piBuiltinAPIHostOf is the built-in default host of id, known when values are
// pinned.
func piBuiltinAPIHostOf(id string) (string, bool) {
	index := slices.IndexFunc(piBuiltinAPIHosts, func(host piBuiltinAPIHost) bool { return host.id == id })
	if index < 0 {
		// gomutants:disable-next-line RETURN_ZERO reason="an unpinned built-in id names no host, which callers refuse"
		return "", false
	}
	return piBuiltinAPIHosts[index].host, true
}

// piBuiltinDefaultURL reports whether raw spells id's own default endpoint as
// pi 1.12.0 spells it, one trailing slash apart, so the copy moves the
// endpoint nowhere.
func piBuiltinDefaultURL(id, raw string) bool {
	defaultURL, pinned := piBuiltinAPIURLOf(id)
	return pinned &&
		strings.TrimSuffix(raw, "/") == strings.TrimSuffix(defaultURL, "/")
}

// piBaseURLEndpoint parses raw as a pi provider endpoint. It refuses a URL
// without the plain spelling of an endpoint host — a wildcard, a trailing dot,
// a name below .localhost, or a numeric spelling that is no dotted-quad — a
// URL that carries userinfo, a query, or a fragment, and anything but http and
// https. The kind classifies the host: the VM itself, the sandbox's gateway to
// the host, or a remote endpoint.
func piBaseURLEndpoint(raw string) (*url.URL, piEndpointKind, bool) {
	endpoint, err := url.Parse(raw)
	if err != nil || endpoint.User != nil ||
		endpoint.RawQuery != "" || endpoint.ForceQuery || strings.Contains(raw, "#") {
		return nil, piEndpointRemote, false
	}
	if endpoint.Scheme != schemeHTTP && endpoint.Scheme != schemeHTTPS {
		return nil, piEndpointRemote, false
	}
	host := endpoint.Hostname()
	if !secretHostName.MatchString(host) || ambiguousHostSpelling(host) {
		return nil, piEndpointRemote, false
	}
	kind := piEndpointKindOf(host)
	return endpoint, kind, true
}

// piReviewedURLPath reports whether a URL path is one the reviewed endpoints
// carry: empty, a trailing slash beside empty, or a path whose every segment
// is a plain spelling and that carries no token-shaped segment. An account id
// or a hash inside a path is what nobody reviewed.
func piReviewedURLPath(path string) bool {
	trimmed := strings.TrimSuffix(path, "/")
	if trimmed == "" || trimmed == "/" {
		return true
	}
	for segment := range strings.SplitSeq(strings.TrimPrefix(trimmed, "/"), "/") {
		if !piAPIPathSegment.MatchString(segment) || mayHoldToken(segment) {
			return false
		}
	}
	return true
}

// piProviderIDs are the ids the document's provider table declares.
func piProviderIDs(document *configdecode.TransferDocument) []string {
	var ids []string
	if providers := lookupMember(document, piUnitProviderKey); providers != nil {
		for _, member := range providers.Members {
			ids = append(ids, member.Key)
		}
	}
	return ids
}

// piProviderFromUnit reports whether some unit document declares id under the
// provider table: what a selector's cross-file check accepts.
func piProviderFromUnit(ctx *PolicyContext, id string) bool {
	for _, document := range append([]*configdecode.TransferDocument{ctx.Document}, ctx.UnitDocuments...) {
		if slices.Contains(piProviderIDs(document), id) {
			return true
		}
	}
	return false
}

// piProviderReviewed reports whether a selector may name id: pi builds it in,
// or the unit's provider file declares it.
func piProviderReviewed(ctx *PolicyContext, id string) bool {
	return slices.Contains(piBuiltinProviders, id) || piProviderFromUnit(ctx, id)
}

// piProviderKnownInDocument is piProviderReviewed against the merged document
// the import summary judges its effects against.
func piProviderKnownInDocument(document *configdecode.TransferDocument, id string) bool {
	return slices.Contains(piBuiltinProviders, id) || slices.Contains(piProviderIDs(document), id)
}

// piDerivedNameCount returns how many provider ids of the unit derive name,
// which is a collision when it exceeds one.
func piDerivedNameCount(ctx *PolicyContext, name string) int {
	count := 0
	for _, document := range append([]*configdecode.TransferDocument{ctx.Document}, ctx.UnitDocuments...) {
		for _, id := range piProviderIDs(document) {
			if readback.DerivedEnvVarName(id) == name {
				count++
			}
		}
	}
	return count
}

// piEndpointNotes are the texts a pi endpoint and its credential carry beside
// their refusals or choices: what the value does or where pi would send the
// request.
const (
	piRunsCommandMeaning = "pi runs the value as a shell command where it loads it"
	piUnreadableEndpoint = "sends requests and any key to an endpoint whose host cannot be read"
	piLoopbackURL        = "the URL points at the sandbox VM pi runs in, not at your host; " +
		"use an explicit http://host.microsandbox.internal:<port> URL if you meant the host"
	piLoopbackKey = "there is no endpoint to send it to: pi inside the sandbox cannot reach a localhost service"
	piHostGateway = "reaching your host needs the network profile that allows the host " +
		"(network.profile: [public, host])"
	piUnreviewedEndpoint = "sends requests and any key to an endpoint nobody reviewed"
	piReroutedBuiltin    = "moves the endpoint of a provider pi builds in; " +
		"give your service a provider id of its own"
	piUnpinnedBuiltin = "pi reaches this provider inside its own login, so agents-sandbox " +
		"cannot review a baseUrl it spells"
	piPlaintext = "sends the conversation unencrypted; use an https:// endpoint"
	piLocalKey  = "your host services get no key copied into the sandbox; " +
		"declare it yourself or point the provider at an https endpoint"
	piHostlessKey = "pi registers the provider only beside its baseUrl, " +
		"so agents-sandbox stores its key for no endpoint"
	piMixedCredential = "pi composes the value from a literal and variables; " +
		"hold one secret or one reference"
	piModelTypes  = "image and decision models are not reviewed; declare them in the sandbox"
	piModelBypass = "routes that one model to a URL nobody reviewed; " +
		"give it a provider of its own"
	piOtherModelOverrides = "changes image or decision models, which are not reviewed; set it in the sandbox"
)

// piProviderIDDecision judges a provider entry's id: the reviewed grammar, one
// derived secret name per id, and an entry container. A wrong kind or grammar
// refuses; how pi composes the entry is the file's own decision.
func piProviderIDDecision(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	if !piProviderIDPattern.MatchString(keyPath[1]) || holdsOpaqueRun(keyPath[1]) {
		return refuse(ReasonValueOutsideDomain)
	}
	if piDerivedNameCount(ctx, readback.DerivedEnvVarName(keyPath[1])) > 1 {
		return refuse(ReasonCredentialConflict)
	}
	return objectOnly(node)
}

// azureProvider is the provider id pi and the other policies spell for the
// Azure provider, for the ids whose rows name it.
const azureProvider = "azure"

// piEntryNothingToCompose, piEntryUncomposeableModels, and piEntryUnsizedModel
// are what an entry pi cannot load looks like. Each names the sandbox's own
// provider configuration as the fix.
const (
	piEntryNothingToCompose = "pi composes a provider entry only beside its baseUrl, headers, compat, " +
		"model overrides, or models, and none of it stands; pi warns about the file. Declare the provider in the sandbox"
	piEntryUncomposeableModels = "pi composes the entry's chat models from an api and an endpoint neither " +
		"the copy nor pi's own catalog carries; pi warns about the file. Declare the provider in the sandbox"
	piEntryUnsizedModel = "pi cannot compose a chat model whose contextWindow or maxTokens is not a " +
		"positive size; pi warns about the file. Declare the provider in the sandbox"
)

// piEntryCannotLoad reports why pi cannot load the entry id declares from what
// the copy keeps: an entry pi composes nothing from, and one whose chat models
// pi composes beside nothing.
func piEntryCannotLoad(id string, node *configdecode.TransferValue) (Decision, bool) {
	if !piComposesEntry(node) {
		return refuseOutsideDomain(piEntryNothingToCompose), true
	}
	if models := lookupChild(node, "models"); models != nil && len(models.Elements) > 0 {
		if meaning := piModelsCompose(id, node, models); meaning != "" {
			return refuseOutsideDomain(meaning), true
		}
	}
	return Decision{}, false
}

// piComposesEntry reports whether pi composes the provider entry at all, by the
// members the copy can hold in their own truthiness: a baseUrl or apiKey as a
// non-empty value, the others as members at all, and models and the override
// map beside one member. pi warns about the file it cannot register anything
// beside.
func piComposesEntry(node *configdecode.TransferValue) bool {
	if piHoldsStringValue(node, piModelsEndpointKey) || piHoldsStringValue(node, keyAPIKey) ||
		lookupChild(node, "headers") != nil || lookupChild(node, "authHeader") != nil {
		return true
	}
	overrides := lookupChild(node, "modelOverrides")
	models := lookupChild(node, "models")
	return (overrides != nil && len(overrides.Members) > 0) || (models != nil && len(models.Elements) > 0)
}

// piModelsCompose returns what pi composes the copied chat models beside and
// cannot carry, of a positive contextWindow and maxTokens and an api with an
// endpoint. Its own catalog supplies both on a built-in id, but not on azure,
// whose catalog models spell a baseUrl of no value, nor typesafe, whose catalog
// holds no chat models (pi-ai 1.12.0 dist/providers/data/*.json); the other
// ids resolve neither, so the copy has to spell both.
func piModelsCompose(id string, node *configdecode.TransferValue, models *configdecode.TransferValue) string {
	for _, model := range models.Elements {
		for _, name := range []string{"contextWindow", "maxTokens"} {
			if size := lookupChild(model, name); size != nil {
				// A size too large to represent parses as ±Inf, judged by its
				// sign; anything else that does not parse reads as zero.
				if value, _ := json.Number(size.Scalar).Float64(); value <= 0 {
					return piEntryUnsizedModel
				}
			}
		}
	}
	if id == azureProvider || id == "typesafe" {
		return piEntryUncomposeableModels
	}
	if slices.Contains(piBuiltinProviders, id) {
		return ""
	}
	if piHoldsStringValue(node, piModelsEndpointKey) && (piHoldsStringValue(node, "api") ||
		!slices.ContainsFunc(models.Elements, func(model *configdecode.TransferValue) bool {
			return !piHoldsStringValue(model, "api")
		})) {
		return ""
	}
	return piEntryUncomposeableModels
}

// piHoldsStringValue reports whether node's member named name is a non-empty
// string: what pi composes a value truth.
func piHoldsStringValue(node *configdecode.TransferValue, name string) bool {
	member := lookupChild(node, name)
	return member != nil && member.Kind == configdecode.TransferString && member.Scalar != ""
}

// piNameDecision judges a provider's display name: a printable name of at most
// 64 runes, not empty, since pi reads model names beside it.
func piNameDecision(node *configdecode.TransferValue) Decision {
	if node.Scalar == "" {
		return refuse(ReasonValueOutsideDomain)
	}
	return displayNameAllowed(nil, node, nil)
}

// piChatAPIRow admits the reviewed chat APIs and leaves every other word to
// the user tier, so a cloud-login API is asked about and never copied
// silently.
func piChatAPIRow(node *configdecode.TransferValue) Decision {
	return wordIn(node, slices.Contains(piChatApis, node.Scalar))
}

// piBaseURLDecision judges a provider's baseUrl: an endpoint URL the grammar
// admits, of a reviewed shape, and â on a built-in id â on the host pi's own
// release says the provider reaches by default, or on pi 1.12.0's own default
// URL of a built-in id whose models resolve beside it per API
// (piBuiltinDefaultURL). A reroute off either refuses whatever a key beside it
// holds, so the built-in models never reach an endpoint the rules did not
// review.
func piBaseURLDecision(keyPath []string, node *configdecode.TransferValue, _ *PolicyContext) Decision {
	if node.Kind != configdecode.TransferString || holdsReference(node.Scalar) {
		return refuseNonString(node)
	}
	endpoint, kind, ok := piBaseURLEndpoint(node.Scalar)
	if !ok {
		return refuseOutsideDomain(piUnreadableEndpoint)
	}
	if kind == piEndpointLoopback {
		return refuseOutsideDomain(piLoopbackURL)
	}
	if endpoint.Scheme != schemeHTTPS && kind != piEndpointGateway {
		return refuseOutsideDomain(piPlaintext)
	}
	if endpoint.Scheme == schemeHTTP && endpoint.Port() == "" {
		return refuseOutsideDomain(piUnreadableEndpoint)
	}
	if !piReviewedURLPath(endpoint.EscapedPath()) {
		return refuseOutsideDomain(piUnreviewedEndpoint)
	}
	if keyPath[0] == piUnitProviderKey {
		defaultHost, pinned := piBuiltinAPIHostOf(keyPath[1])
		if pinned && !strings.EqualFold(endpoint.Hostname(), defaultHost) {
			return refuseOutsideDomain(piReroutedBuiltin)
		}
		if !pinned && slices.Contains(piBuiltinProviders, keyPath[1]) &&
			!piBuiltinDefaultURL(keyPath[1], node.Scalar) {
			return refuseOutsideDomain(piUnpinnedBuiltin)
		}
	}
	return allow()
}

// piBaseURLEffect states what a provider's endpoint does for the user who
// takes it over: a remote endpoint pi did not review asks at every import and
// names the host, a host-gateway endpoint carries its network note, a
// same-host built-in endpoint or pi 1.12.0's own default URL of a built-in id
// is the one pi's own release reaches anyway.
func piBaseURLEffect(
	keyPath []string,
	node *configdecode.TransferValue,
	_ *configdecode.TransferDocument,
) settingEffect {
	if node.Kind != configdecode.TransferString {
		return undecided
	}
	endpoint, kind, ok := piBaseURLEndpoint(node.Scalar)
	if !ok {
		return undecided
	}
	switch kind {
	case piEndpointGateway:
		effect := chosenEveryTime("sends requests through the host gateway; " + piHostGateway)
		effect.quoted = endpoint.Host
		return effect
	case piEndpointLoopback:
		return undecided
	case piEndpointRemote:
		// The effect for a reviewed or unreviewed remote endpoint follows
		// below, where the host kind decides.
	}
	reviewedHost := true
	if keyPath[0] == piUnitProviderKey {
		reviewedHost = strings.EqualFold(strings.ToLower(endpoint.Hostname()),
			strings.ToLower(builtinHostOf(keyPath[1]))) || piBuiltinDefaultURL(keyPath[1], node.Scalar)
	}
	pathReviewed := piReviewedURLPath(endpoint.EscapedPath())
	if reviewedHost && pathReviewed {
		return harmless
	}
	return unreviewedEndpoint(endpoint.Host, reviewedHost, pathReviewed)
}

// builtinHostOf is the built-in default host of id when pi-ai 1.12.0 pins one,
// else "" which no endpoint's host equal spells.
func builtinHostOf(id string) string {
	host, _ := piBuiltinAPIHostOf(id)
	return host
}

// refuseOutsideDomain is a refusal of a value outside its row domain, with the
// meaning that names what it would do.
func refuseOutsideDomain(meaning string) Decision {
	decision := refuse(ReasonValueOutsideDomain)
	decision.Meaning = meaning
	return decision
}

// piNumberTypeRow admits any number: pi's chat-model metadata carries no
// reviewed range beyond its kind.
var piNumberTypeRow = valueRow(func(node *configdecode.TransferValue) Decision {
	if node.Kind != configdecode.TransferNumber {
		return refuse(ReasonValueOutsideDomain)
	}
	return allow()
})

// piEntryEndpoint prefers the provider entry's own baseUrl for the endpoint of
// id: a parsed URL, or absent when its entry spells none the grammar admits
// and pi's built-in default is unknown.
func piEntryEndpoint(ctx *PolicyContext, id string) (*url.URL, piEndpointKind, bool) {
	if baseURL := lookupMember(ctx.Document, piUnitProviderKey, id, piModelsEndpointKey); baseURL != nil {
		return piBaseURLEndpoint(baseURL.Scalar)
	}
	if host, pinned := piBuiltinAPIHostOf(id); pinned {
		return piBaseURLEndpoint(schemeHTTPS + "://" + host)
	}
	return nil, piEndpointRemote, false
}

// piModelEntryDecision judges the models array and one of its entries: the
// array's own member is the list, and an element the walk hands beside it
// decides as one entry. An element shares the array's path, but it is not the
// document's member at it, which tells the visit kinds apart.
func piModelEntryDecision(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	if node == lookupMember(ctx.Document, keyPath...) {
		if node.Kind != configdecode.TransferArray {
			return refuse(ReasonValueOutsideDomain)
		}
		return allow()
	}
	return piModelEntry(node)
}

// piModelEntry separates the entry kinds pi's models carry: a chat model by
// its absent or chat type, and one pi declared image or classifier, which the
// transfer leaves out whole with its reason. A chat model always carries the
// id pi sends to the API, so one without it refuses too.
func piModelEntry(node *configdecode.TransferValue) Decision {
	if node.Kind != configdecode.TransferObject {
		return refuse(ReasonValueOutsideDomain)
	}
	if lookupChild(node, "id") == nil {
		decision := refuse(ReasonValueOutsideDomain)
		decision.Meaning = piModelWithoutID
		return decision
	}
	if kind := lookupChild(node, "type"); kind != nil {
		switch kind.Scalar {
		case piModalityImage, "classifier":
			return refuseOutsideDomain(piModelTypes)
		}
	}
	return allow()
}

// piModelWithoutID is what a chat model entry without its id does: nothing pi
// could register.
const piModelWithoutID = "a chat model carries no id; name one in the sandbox"

// piModelIDDecision judges a chat model's id: pi's own model id grammar, no
// token-shaped run.
func piModelIDDecision(node *configdecode.TransferValue) Decision {
	if node.Kind != configdecode.TransferString {
		return refuseNonString(node)
	}
	if !piProviderModelID.MatchString(node.Scalar) || piTokenShapedModel(node.Scalar) {
		return refuse(ReasonValueOutsideDomain)
	}
	return allow()
}

// piModelInputsDecision judges the input modalities of a chat model or model
// override: the field's own member is a list, an element the walk hands beside it is one of the
// words pi reads, and wrong kinds on either refuse. An element shares the
// field's path, so the document's chat models name the member it is.
func piModelInputsDecision(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	if node == lookupMember(ctx.Document, keyPath...) || piModelInputField(ctx, keyPath, node) {
		if node.Kind != configdecode.TransferArray {
			return refuse(ReasonValueOutsideDomain)
		}
		return allow()
	}
	if node.Kind != configdecode.TransferString || !slices.Contains(piModalities, node.Scalar) {
		return refuse(ReasonValueOutsideDomain)
	}
	return allow()
}

// piModelInputField reports whether node is the input member of one chat model
// entry the document's models list declares, rather than an element shared
// into the same path: the list lives below the array, so its member is named
// by the entries.
func piModelInputField(
	ctx *PolicyContext, keyPath []string, node *configdecode.TransferValue,
) bool {
	models := lookupMember(ctx.Document, keyPath[:len(keyPath)-1]...)
	return models != nil && slices.ContainsFunc(models.Elements,
		func(model *configdecode.TransferValue) bool {
			return lookupChild(model, keyPath[len(keyPath)-1]) == node
		})
}

// piModelTypeRow admits the chat spelling of a models entry's type; the
// element's own decision handles the image and classifier kinds.
func piModelTypeRow(node *configdecode.TransferValue) Decision {
	return wordIn(node, node.Scalar == "chat")
}

// piLevelValueDecision judges a thinking level's provider value: pi sends a
// plain string to the provider and hides the level on null, so either kind
// travels; an opaque run is no level spelling pi reads anywhere.
func piLevelValueDecision(node *configdecode.TransferValue) Decision {
	if node.Kind == configdecode.TransferNull {
		return allow()
	}
	if node.Kind == configdecode.TransferString && !holdsOpaqueRun(node.Scalar) {
		return allow()
	}
	return refuse(ReasonValueOutsideDomain)
}

// piModelThinkingLevel matches a thinking level's key: one of the seven names
// pi reads for its thinking levels (piThinkingLevels, sorted).
func piModelThinkingLevel(name string) bool {
	return slices.Contains(piThinkingLevels, name)
}

// piSeveralVariables is what an apiKey with more than one interpolation does
// that the import does not review: pi composes the value from several
// variables together.
const piSeveralVariables = "pi composes the value from several variables; " +
	"declare each in the sandbox instead"

// piProviderKeySegment is the provider id a pi row spells below the table: any
// id, of a spelling pi's own entries carry, that a refusal may show.
var piProviderKeySegment = segment{
	names: nil, match: nil, static: false, shown: piProviderIDPattern.MatchString,
}

// piBuiltinRows are the rows for pi's provider file itself, in the order the
// table walks. A path no row matches is unreviewed.
var piModelRows = func() []policyRow {
	providers := named(piUnitProviderKey)
	id := piProviderKeySegment
	models := named("models")
	overrides := named("modelOverrides")
	overridden := matching(func(model string) bool {
		return piProviderModelID.MatchString(model) && !piTokenShapedModel(model)
	})
	headers := named("headers")
	return slices.Concat([]policyRow{
		row(objectRow, providers).saved().having(harmless),
		row(pathRow(piProviderIDDecision), providers, id).
			saved().consenting(piNewProviderConsent).having(harmless),
		row(valueRow(piNameDecision), providers, id, named("name")).saved().having(harmless),
		row(pathRow(piBaseURLDecision), providers, id, named(piModelsEndpointKey)).
			comparingEndpoint().havingEffect(piBaseURLEffect),
		row(valueRow(piChatAPIRow), providers, id, named("api")).saved().havingWordList(piChatApis, harmless),
		row(pathRow(piAPIKeyDecision), providers, id, named(keyAPIKey)).
			comparingExactly().consenting(piNewKeyConsent).having(harmless),
		row(valueRow(boolOnly), providers, id, named("authHeader")).saved().having(harmless),
		row(valueRow(mcpHeadersDecision), providers, id, headers).saved().having(harmless),
		row(pathRow(piProviderHeaderDecision), providers, id, headers, headerKey).
			comparingExactly().consenting(piHeaderConsent).having(harmless),
		// The fields pi composes or routes around are not reviewed; the user
		// configures them in the sandbox.
		piFixedOutPath("compatibility overrides nobody reviewed; add them in the sandbox",
			providers, id, named("compat")),
		piFixedOutPath("logs in through pi's Radius; sign in inside the sandbox",
			providers, id, named("oauth")),
		piFixedOutPath(piOtherModelOverrides,
			providers, id, named("imageModelOverrides", "classifierModelOverrides")),
		row(pathRow(piModelEntryDecision), providers, id, models).saved().having(harmless),
		row(objectRow, providers, id, overrides).saved().having(harmless),
		row(objectRow, providers, id, overrides, overridden).saved().having(harmless),
		// As for a models entry, a baseUrl under one override is a route the
		// rules never review.
		piFixedOutPath(piModelBypass, providers, id, overrides, overridden, named(piModelsEndpointKey)),

		// The chat model fields only a models entry has.
		row(valueRow(piModelTypeRow), providers, id, models, named("type")).saved().having(harmless),
		row(valueRow(piModelIDDecision), providers, id, models, named("id")).saved().having(harmless),
		row(valueRow(piChatAPIRow), providers, id, models, named("api")).saved().havingWordList(piChatApis, harmless),
		piFixedOutPath(piModelBypass, providers, id, models, named(piModelsEndpointKey)),
	},
		piModelMetadataRows(providers, id, models),
		piModelMetadataRows(providers, id, overrides, overridden))
}()

// piModelMetadataRows are the rows of the fields a chat model entry and a
// modelOverrides entry share, of the schema pi validates its own file against.
// A session change at a reviewed field is uncompared, so the write-back pulls
// it out of the per-slug config by hand.
func piModelMetadataRows(entry ...segment) []policyRow {
	at := func(steps ...segment) []segment { return slices.Concat(entry, steps) }
	providerNumbers := named("contextWindow", "maxTokens")
	prices := named("input", "output", "cacheRead", "cacheWrite", "imageOutput")
	counts := named("maxPerMessage", "maxPerRequest")
	sizes := named("maxWidth", "maxHeight", "maxBytes")
	cost, levels, cache := named("cost"), named("thinkingLevelMap"), named("promptCache")
	limits, images, resize := named("inputLimits"), named("images"), named("resize")
	return []policyRow{
		row(valueRow(piNameDecision), at(named("name"))...).saved().having(harmless),
		row(pathRow(piModelInputsDecision), at(named("input"))...).saved().having(harmless),
		row(valueRow(boolOnly), at(named("reasoning"))...).saved().having(harmless),
		row(piNumberTypeRow, at(providerNumbers)...).saved().having(harmless),
		row(objectRow, at(cost)...).saved().having(harmless),
		row(piNumberTypeRow, at(cost, prices)...).saved().having(harmless),
		row(objectRow, at(levels)...).saved().having(harmless),
		row(valueRow(piLevelValueDecision), at(levels, matching(piModelThinkingLevel))...).saved().having(harmless),
		row(objectRow, at(cache)...).saved().having(harmless),
		row(piNumberTypeRow, at(cache, named("short", "long"))...).saved().having(harmless),
		row(objectRow, at(limits)...).saved().having(harmless),
		row(piNumberTypeRow, at(limits, named("maxRequestBytes"))...).saved().having(harmless),
		row(objectRow, at(limits, images)...).saved().having(harmless),
		row(piNumberTypeRow, at(limits, images, counts)...).saved().having(harmless),
		row(objectRow, at(limits, images, resize)...).saved().having(harmless),
		row(piNumberTypeRow, at(limits, images, resize, sizes)...).saved().having(harmless),
		row(piNumberTypeRow, at(limits, images, resize, named("jpegQuality"))...).saved().having(harmless),
		row(valueRow(mcpHeadersDecision), at(named("headers"))...).saved().having(harmless),
		row(pathRow(piModelHeaderDecision), at(named("headers"), headerKey)...).uncompared().having(harmless),

		// Anything pi composes or routes around stays out of the copy.
		piFixedOutPath("compatibility overrides nobody reviewed; add them in the sandbox", at(named("compat"))...),
		piFixedOutPath("sets sampling values nobody reviewed; configure the model in the sandbox",
			at(named("samplingParams", "samplingParamsByThinkingLevel"))...),
		piFixedOutPath("prices each request size; agents-sandbox copies one price", at(cost, named("tiers"))...),
	}
}

// piFixedOutPath is a fixed row at a provider path that pi composes or routes
// around: on a seed it is refused with its reason, so the import lists the
// field; on a write-back it is the user tier's value the save leaves out and
// names.
func piFixedOutPath(meaning string, path ...segment) policyRow {
	return row(func(_ opencode2Policy, _ []string, _ *configdecode.TransferValue, ctx *PolicyContext) Decision {
		if ctx != nil && ctx.Direction == TransferWriteBack {
			// gomutants:disable-next-line RETURN_ZERO reason="rowTable.decide rewrites an Allow at this saveLeftOut row into the same unreviewed left-out decision"
			return unreviewed()
		}
		return refuseOutsideDomain(meaning)
	}, path...).leftOut()
}

// piCredentialEndpoint is the endpoint and its host a provider's credential is
// scoped to: parsed, of the kind the endpoint rules classify.
type piCredentialEndpoint struct {
	url  *url.URL
	kind piEndpointKind
}

// piKeyCredential is the config-value form of one provider key: what pi runs,
// interpolates, and reads as literal text when it composes the value.
type piKeyCredential struct {
	// command marks the leading "!" pi would run as a shell command.
	command bool
	// ref is the one variable pi interpolates, empty beside a literal.
	ref string
	// several is true when pi interpolates more than one variable, which no
	// binding the import offers covers.
	several bool
	// tokenPiece is true when the template pi composes a reference from holds
	// a token-shaped literal piece, which the imported copy would carry as raw
	// credential text.
	tokenPiece bool
	// literal is the value pi composes from the command's escapes, escaped
	// forms resolved and references removed: empty beside a reference.
	literal string
}

// piKeyCredentialOf lexes the key value and classifies it: a command, one
// reference, one credential composed of a literal run, or a template whose
// literal piece is token-shaped, which nothing stores as one secret or covers
// with one reference.
func piKeyCredentialOf(value string) piKeyCredential {
	return piKeyCredentialOfParsed(readback.ParsePiConfigValue(value))
}

// piKeyCredentialOfParsed classifies what one pi lexing holds, whatever read
// it came from.
func piKeyCredentialOfParsed(parsed readback.PiConfigValue) piKeyCredential {
	credential := piKeyCredential{
		command:    parsed.Command,
		several:    len(parsed.Refs) > 1,
		literal:    joinPiLiterals(parsed.Literals),
		ref:        "",
		tokenPiece: false,
	}
	if len(parsed.Refs) == 1 {
		credential.ref = parsed.Refs[0]
	}
	credential.tokenPiece = len(parsed.Refs) > 0 && holdsOpaqueRun(credential.literal)
	return credential
}

// piAPIKeyDecision judges a provider's apiKey under pi's config-value grammar
// and the endpoint's rules. A literal stores as an msb secret scoped to the
// endpoint host; a reference uses the declarations or the secret offer; and
// every other credential on a local route refuses.
func piAPIKeyDecision(keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision {
	if node.Kind != configdecode.TransferString {
		return refuseNonString(node)
	}
	if node.Scalar == "" {
		return refuse(ReasonValueOutsideDomain)
	}
	credential := piKeyCredentialOf(node.Scalar)
	switch {
	case credential.command:
		return refuseOutsideDomain(piRunsCommandMeaning)
	case credential.several:
		return refuseOutsideDomain(piSeveralVariables)
	case credential.tokenPiece:
		return refuseOutsideDomain(piMixedCredential)
	}
	provider := keyPath[1]
	endpoint, refusal := piCredentialEndpointOf(ctx, provider)
	if refusal != nil {
		return *refusal
	}
	if endpoint.kind == piEndpointRemote {
		if decision, refused := piPortRefusal(ctx, keyPath, node, nil); refused {
			return decision
		}
	}
	binding := piKeyBinding(provider, endpoint)
	switch {
	case endpoint.kind == piEndpointLoopback:
		return refuseOutsideDomain(piLoopbackKey)
	case endpoint.kind == piEndpointGateway && credential.ref == "" && credential.literal == piDummyKey:
		// The host-gateway dummy stands in the copied config as plain text: no
		// secret is stored for it and nothing else is substituted there. The
		// literal `ollama` alone keeps it: a literal beside a reference is a
		// composed value, which no local route takes over.
		//exhaustruct:ignore // the domain holds one value, so the shape rules are exempt
		return Decision{Disposition: Allow, Reason: "", Binding: nil, ChildrenDecided: true}
	case endpoint.kind == piEndpointGateway:
		return refuseOutsideDomain(piLocalKey)
	case credential.ref != "":
		binding.EnvVar, binding.Form = credential.ref, ReferenceEnv
		return piKeyReference(ctx, binding)
	default:
		// pi composes the key it sends from its $$ and $! escapes: the secret
		// holds the composed value, so the walked value is pi's own reading,
		// and the copied file carries no escape beside its placeholder.
		node.Scalar = credential.literal
		binding.EnvVar = readback.DerivedEnvVarName(provider)
		return Decision{Disposition: StaticCredential, Reason: "", Binding: &binding}
	}
}

// piCredentialEndpointOf is the endpoint a credential of provider is scoped to,
// or the refusal of a provider that names none the rules review.
func piCredentialEndpointOf(ctx *PolicyContext, provider string) (piCredentialEndpoint, *Decision) {
	endpoint, refusal, hasEndpoint := piKeyEndpoint(ctx, provider)
	if refusal != nil || hasEndpoint {
		return endpoint, refusal
	}
	decision := refuse(ReasonCredentialUnclassified)
	decision.Meaning = piHostlessKey
	if slices.Contains(piBuiltinProviders, provider) {
		decision = refuseOutsideDomain(piUnpinnedBuiltin)
	} else if lookupMember(ctx.Document, piUnitProviderKey, provider, piModelsEndpointKey) != nil {
		decision = refuseOutsideDomain(piUnreadableEndpoint)
	}
	return piCredentialEndpoint{}, &decision
}

// piKeyEndpoint is the endpoint credential below keyPath scoped to, its kind,
// and the reroute refusals the endpoint carries: the endpoint row refuses the
// moved value on its own, so the key row names it beside it and refuses with
// or without a key. ok is false when the entry names no endpoint pi's rules
// review, and refusal of nil pairs with it.
func piKeyEndpoint(ctx *PolicyContext, provider string) (piCredentialEndpoint, *Decision, bool) {
	if baseURL := lookupMember(ctx.Document, piUnitProviderKey, provider, piModelsEndpointKey); baseURL != nil {
		if decision, refused := piBuiltinRerouteKey(
			provider,
			slices.Contains(piBuiltinProviders, provider),
			baseURL.Scalar,
		); refused {
			return piCredentialEndpoint{}, &decision, false
		}
	}
	endpoint, kind, ok := piEntryEndpoint(ctx, provider)
	if !ok {
		return piCredentialEndpoint{}, nil, false
	}
	return piCredentialEndpoint{url: endpoint, kind: kind}, nil, true
}

// piKeyReference decides a key the file interpolates: the declaration that
// covers its host, else the secret the offer could create. A declaration
// limited to header fields that does not cover the value names what it must
// cover, which for a key, sent in any header, is no limit at all; a declaration
// that covers the headers but not the host leaves the host's conflict saying.
func piKeyReference(ctx *PolicyContext, binding CredentialBinding) Decision {
	decision := declaredReference(ctx, binding)
	if _, declared := scopesFor(
		ctx.DeclaredEnvVars,
		ctx.HeaderScopes,
		binding.EnvVar,
		binding.HeaderFields(),
	); declared {
		return decision
	}
	if _, headerBound := ctx.HeaderScopes[binding.EnvVar]; headerBound {
		decision.Meaning = headerLimitMeaning(binding.HeaderFields())
	}
	return decision
}

// piPortRefusal refuses a credential whose remote endpoint sits on a port the
// runtime substitutes no secret on: a literal always, an undeclared reference
// under the seed alone — the write-back side passes an unchanged literal side,
// and `refusesUninterceptedPortCredential` refuses a changed one. wanted holds
// the headers the credential travels in; a declaration has to cover them all,
// which an unlimited key requires with none. The opencode2 policy carries the
// same rule.
func piPortRefusal(
	ctx *PolicyContext, keyPath []string, node *configdecode.TransferValue, wanted []string,
) (Decision, bool) {
	endpointKey := piModelsEndpointKey
	if keyPath[0] == piMCPServersKey {
		endpointKey = piMCPEndpointKey
	}
	address := append(slices.Clone(keyPath[:2]), endpointKey)
	parsed := readback.ParsePiConfigValue(node.Scalar)
	if len(parsed.Refs) == 0 {
		if refusesUninterceptedPortCredential(ctx, keyPath, node, address...) {
			return refuse(ReasonCredentialEndpointPort), true
		}
		return Decision{}, false
	}
	if ctx.Direction != TransferSeed || !uninterceptedPortEndpoint(ctx.Document, address...) {
		return Decision{}, false
	}
	if _, declared := scopesFor(ctx.DeclaredEnvVars, ctx.HeaderScopes, parsed.Refs[0], wanted); !declared {
		return refuse(ReasonCredentialEndpointPort), true
	}
	return Decision{}, false
}

// piBuiltinRerouteKey refuses a key whose provider pi builds in and whose
// entry moves the endpoint away from the one pi's own release reaches: the
// login pi stores or its environment credential would follow it, and the base
// URL row refuses the entry wherever it stands, so the import holds with the
// latter's refusal either way. The key row names it too, so no secret is
// stored for the moved host while the value's member is in the document. An
// entry beside pi 1.12.0's own default URL (piBuiltinDefaultURL) moves no
// endpoint, and the key row decides as it does beside a same-host URL.
func piBuiltinRerouteKey(provider string, builtin bool, raw string) (Decision, bool) {
	if !builtin {
		return Decision{}, false
	}
	if piBuiltinDefaultURL(provider, raw) {
		return Decision{}, false
	}
	pinned, _ := piBuiltinAPIHostOf(provider)
	endpoint, kind, ok := piBaseURLEndpoint(raw)
	if !ok || kind != piEndpointRemote {
		return Decision{}, false
	}
	if !strings.EqualFold(endpoint.Hostname(), pinned) {
		return refuseOutsideDomain(piReroutedBuiltin), true
	}
	return Decision{}, false
}

// piKeyBinding is the credential binding a pi provider key takes: unlimited,
// since pi-ai sends the key in its API's own header beside any authHeader
// setting.
func piKeyBinding(provider string, endpoint piCredentialEndpoint) CredentialBinding {
	return CredentialBinding{
		Provider: provider, EnvVar: "",
		Hosts: []string{strings.ToLower(endpoint.url.Hostname())},
		Host:  strings.ToLower(endpoint.url.Hostname()),
	}
}

// fileDecide decides pi's models file at the file's own terms, past its
// members' rows: a provider entry pi cannot load refuses with its reason, the
// walk rendering its location beside the walked member's names, and the copy
// keeps the `providers` table pi's schema requires beside a file that holds
// nothing else of it.
func (piPolicy) fileDecide(filePath string, document *configdecode.TransferDocument) []TransferRefusal {
	if path.Base(filePath) != "models.json" {
		return nil
	}
	var refusals []TransferRefusal
	providers := lookupMember(document, piUnitProviderKey)
	if providers != nil {
		for _, entry := range providers.Members {
			decision, refused := piEntryCannotLoad(entry.Key, entry.Value)
			if refused {
				// The offset is the entry's own one, so the location names or hides
				// the id the way the members' refusals do.
				refusals = append(refusals, TransferRefusal{
					Reason: decision.Reason, Location: nil, Offset: entry.Value.Offset, Meaning: decision.Meaning,
					Collision: nil, Lacks: nil, path: []string{piUnitProviderKey, entry.Key}, keys: nil,
				})
			}
		}
	}
	if providers == nil {
		document.Root.Members = append(document.Root.Members, configdecode.TransferMember{
			// The member is written, never located, so its key offset is unused.
			Key: piUnitProviderKey, KeyOffset: -1, Value: objectValue(),
		})
	}
	return refusals
}

// joinPiLiterals composes the literal pi resolves a template to.
func joinPiLiterals(literals []string) string {
	return readback.PiUnescape(strings.Join(literals, ""))
}
