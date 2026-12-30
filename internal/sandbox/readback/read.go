package readback

import (
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"unicode"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/modelsdev"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretshape"
)

// CredentialKind classifies a credential the read-back found: a static secret
// whose value is extracted into memory, or a login whose value is never read.
type CredentialKind int

const (
	// CredentialStatic is a secret written as a literal (a dotenv entry, an
	// inline API key). Its value is read into Credential.Value, in memory only.
	CredentialStatic CredentialKind = iota
	// CredentialLogin is an OAuth or session credential. Its presence, source,
	// and provider are recorded; its value is never read out of the store.
	CredentialLogin
)

// Credential is one credential the read-back found in the home volume. Value is
// set for a static credential only, stays in memory, and never reaches a
// manifest or a persisted artefact.
//
//exhaustruct:ignore
type Credential struct {
	Kind     CredentialKind
	Source   string // sandbox-home-relative path, or "<agent>:<probe>"
	Provider string
	// EnvVar is the configured secret's env-var name — a dotenv key or the
	// derived <PROVIDER>_API_KEY of an inline provider key — set for a static
	// credential only. It scopes a proposed secret write; empty means the
	// credential cannot be scoped.
	EnvVar string
	Field  string // header-field hint, optional
	// HeaderFields are the headers an imported credential's secret is limited
	// to, empty for any.
	HeaderFields []string
	Hosts        []string // endpoints named for the entry, optional
	// EndpointWithoutHost reports that a credential stays hostless: its entry
	// names an endpoint whose value yields no host, or a session dotenv names an
	// endpoint variable the scan cannot tie to a provider.
	EndpointWithoutHost bool
	Value               string // static only; never in a Manifest
	// Path is the decoded key path from the document root to the classified
	// value, so a sanitizer can replace it in place. It is empty for a
	// credential that does not come from a config document (a dotenv, a login
	// store, a text probe).
	Path []string
}

// ReadBack is the result of reading one agent's home back: the declared config
// paths that exist, the credentials found, the keys changed since the baseline
// manifest, and the credential probes whose store could not be read this run.
type ReadBack struct {
	ConfigPaths []string
	Static      []Credential
	Login       []Credential
	Changed     []string
	// Unreadable names the probe sources (e.g. "opencode2:opencode2-sqlite")
	// whose read failed this run and the glob declared paths whose directory was
	// over the listing bound now or at the baseline (SourcePath names either for
	// a user). A non-empty entry means the absence of that
	// source's credentials is undetermined, not a confirmed "no credentials".
	Unreadable []string
	// Exposed names the login stores holding a plain-text API key.
	Exposed []ExposedKey
}

// Read inspects the agent's declared config and credential paths under home and
// reports what it found, comparing the current manifest against baseline. An
// agent without a ReadBackDescriber (unknown, or not yet verified) yields an
// empty ReadBack, never an error.
func Read(home, agentName string, baseline Manifest) (ReadBack, error) {
	// An unknown agent yields the nil Agent, for which AsReadBackDescriber is
	// false, so no separate lookup guard is needed.
	a, _ := agent.Lookup(agentName)
	if _, ok := agent.AsReadBackDescriber(a); !ok {
		return ReadBack{}, nil
	}

	collection := collectReadBack(home, agentName)

	readBack := ReadBack{
		ConfigPaths: nil,
		Static:      nil,
		Login:       nil,
		Changed:     collection.manifest.Changed(baseline),
		Unreadable:  nil,
		Exposed:     exposedKeys(home, agentName),
	}
	dotenvEndpoint := false
	for _, entry := range collection.manifest.Entries {
		if isProbe(entry) {
			// A credential probe's entry carries no path: its outcome supplies
			// the credentials below.
			//
			// gomutants:disable-next-line INVERT_LOOP_CTRL reason="a probe entry is always the last (its key '<agent>:<probe>' sorts after every '.'-prefixed path), so continuing past it and breaking on it are the same"
			continue
		}
		loginStore, isLogin := loginStoreFor(entry.Key)
		if isLogin && loginStore.appliesTo(agentName) {
			readBack.Login = append(readBack.Login, loginStore.logins(home, entry.Key)...)
		}
		if filepath.Base(entry.Key) == dotenvFileName {
			if content, ok := ReadHomeFile(home, entry.Key, MaxHashedBytes); ok {
				if dotenvNamesEndpoint(content) {
					dotenvEndpoint = true
				}
				readBack.Static = append(readBack.Static, staticCredentials(entry.Key, content)...)
			}
			continue
		}
		// A login store is also a config fact: it appears in ConfigPaths too.
		readBack.ConfigPaths = append(readBack.ConfigPaths, entry.Key)
	}
	readBack.appendProbeCredentials(collection.probes)
	readBack.Unreadable = append(readBack.Unreadable, collection.unreadableGlobs...)
	for _, glob := range overfullGlobPaths(baseline.Entries) {
		if !slices.Contains(readBack.Unreadable, glob) {
			readBack.Unreadable = append(readBack.Unreadable, glob)
		}
	}
	readBack.Static = append(readBack.Static, configInlineCredentials(home, collection.manifest)...)
	readBack.fillStaticCredentialHosts(home, collection.manifest, dotenvEndpoint)
	// The manifest entries are already sorted by key, so appending the
	// config paths in this loop is order-preserving.
	//
	// gomutants:disable-next-line STATEMENT_REMOVE reason="the manifest entries are already sorted by key, so appending ConfigPaths in this loop is order-preserving"
	sort.Strings(readBack.ConfigPaths)
	sort.Strings(readBack.Unreadable)
	return readBack, nil
}

// appendProbeCredentials reports the credentials each credential probe found and
// names the probe sources whose store was unreadable. The outcomes come from the
// same pass that produced the manifest digest, so the two cannot disagree.
func (r *ReadBack) appendProbeCredentials(probes []probeOutcome) {
	for _, probe := range probes {
		if probe.unreadable {
			r.Unreadable = append(r.Unreadable, probe.source)
		}
		for _, credential := range probe.credentials {
			if credential.Kind == CredentialLogin {
				r.Login = append(r.Login, credential)
				continue
			}
			r.Static = append(r.Static, credential)
		}
	}
}

// dotenvFileName is the static-secret file name: a declared path with this base
// is parsed as KEY=VALUE lines whose values are static credentials.
const dotenvFileName = ".env"

// fillStaticCredentialHosts sets each static credential's Hosts from the
// endpoint the agent's config entry for its provider declares: the spec's
// "endpoint in the same config entry" attribution fallback for a session the
// observation channel did not see. A credential that already carries hosts (an
// inline credential takes its own entry's) keeps them; a credential whose
// provider no entry names keeps empty Hosts, and stays hostless when
// dotenvEndpoint reports a session dotenv naming an endpoint variable.
func (r *ReadBack) fillStaticCredentialHosts(home string, manifest Manifest, dotenvEndpoint bool) {
	endpointsByProvider := configProviderEndpoints(home, manifest)
	for i := range r.Static {
		if len(r.Static[i].Hosts) > 0 || r.Static[i].EndpointWithoutHost {
			continue
		}
		endpoints := endpointsByProvider[secretshape.NormalizeToken(r.Static[i].Provider)]
		r.Static[i].Hosts = endpoints.hosts
		r.Static[i].EndpointWithoutHost = len(endpoints.hosts) == 0 &&
			(endpoints.endpointWithoutHost || dotenvEndpoint)
	}
}

// providerEndpoints is the endpoint host set and hostless-endpoint presence
// one provider entry or node declares.
type providerEndpoints struct {
	hosts               []string
	endpointWithoutHost bool
}

// configProviderEndpoints reads the agent's declared config files and maps each
// provider they name to the endpoint hosts its entries declare, and whether an
// entry names an endpoint whose value yields no host. A probe entry and the
// dotenv carry no endpoint; an opaque (over-cap) or unparsable file is skipped,
// never guessed at.
func configProviderEndpoints(home string, manifest Manifest) map[string]providerEndpoints {
	endpointsByProvider := map[string]providerEndpoints{}
	for _, entry := range manifest.Entries {
		if isProbe(entry) || entry.Hash == "" {
			continue
		}
		format, ok := configdecode.FormatFor(entry.Key)
		if !ok {
			continue
		}
		// A failed read yields nil content, which decodes to no hosts, so it
		// needs no separate skip.
		content, _ := ReadHomeFile(home, entry.Key, MaxHashedBytes)
		document, err := configdecode.Decode(format, content)
		if err != nil {
			continue
		}
		collectProviderEndpoints(document, endpointsByProvider)
	}
	for provider, endpoints := range endpointsByProvider {
		endpoints.hosts = slices.Compact(slices.Sorted(slices.Values(endpoints.hosts)))
		endpointsByProvider[provider] = endpoints
	}
	return endpointsByProvider
}

// walkProviderEntries calls visit for every node the document positively
// presents as a provider entry, with the provider token that entry declares. A
// node is a provider entry when it sits inside a provider container (keyed by
// the provider id, opencode's "provider.<id>" / "models.providers.<id>") or
// names its provider through an explicit "provider" field (hermes'
// "model.provider"). A node that merely carries an endpoint under some other key
// (an MCP server's "url", a tool's "endpoint") is not a provider entry, so an
// unrecognised shape is never a guess. It factors the traversal the endpoint
// walk uses, so both walks agree on what a provider entry is. path is the
// decoded key path from the document root to the entry; visit receives it so a
// classified credential can record its exact location.
func walkProviderEntries(node any, visit func(entry map[string]any, provider string, path []string)) {
	walkProviderNode(node, "", "", nil, false, visit)
}

// walkProviderNode is walkProviderEntries' recursion. key is the node's key in
// its parent; entryKey is the provider id the node's enclosing provider
// container gives it, or "" outside a container. path is the decoded key path
// from the document root to the node, an array element contributing its decimal
// index. inModelCatalog is set once the walk enters a model catalog (see
// isModelCatalog): such a node is never a provider entry, even when it names a
// provider explicitly, and its keys are never a provider container. The child
// keys are visited in sorted order, so the whole traversal — and therefore the
// credentials it yields — does not depend on map iteration order.
func walkProviderNode(
	node any,
	key, entryKey string,
	path []string,
	inModelCatalog bool,
	visit func(entry map[string]any, provider string, path []string),
) {
	switch typed := node.(type) {
	case map[string]any:
		if !inModelCatalog {
			if provider, ok := providerNamedByEntry(typed, entryKey); ok {
				visit(typed, provider, path)
			}
		}
		container := !inModelCatalog && isProviderContainer(key)
		for _, childKey := range slices.Sorted(maps.Keys(typed)) {
			child := typed[childKey]
			childEntryKey := ""
			if container {
				childEntryKey = childKey
			}
			walkProviderNode(
				child,
				childKey,
				childEntryKey,
				appendPathSegment(path, childKey),
				inModelCatalog || isModelCatalog(childKey, child),
				visit,
			)
		}
	case []any:
		// entryKey is carried into the elements, so a provider container whose
		// value is a list of provider definitions (Qwen Code's
		// modelProviders.<type>[i]) names its provider like a keyed entry.
		for index, child := range typed {
			walkProviderNode(child, "", entryKey, appendPathSegment(path, strconv.Itoa(index)), inModelCatalog, visit)
		}
	}
}

// appendPathSegment returns a new path with segment appended, never aliasing the
// parent's backing array.
func appendPathSegment(path []string, segment string) []string {
	result := make([]string, len(path)+1)
	copy(result, path)
	result[len(path)] = segment
	return result
}

// collectProviderEndpoints records, per provider a decoded config document
// names, the endpoint hosts its entries declare and any endpoint field whose
// value yields no host. An entry that names a provider but declares no endpoint
// adds nothing.
func collectProviderEndpoints(node any, endpointsByProvider map[string]providerEndpoints) {
	walkProviderEntries(node, func(entry map[string]any, provider string, _ []string) {
		if !entryHasEndpoint(entry) {
			return
		}
		hosts := entryEndpointHosts(entry)
		normalized := secretshape.NormalizeToken(provider)
		endpoints := endpointsByProvider[normalized]
		endpoints.hosts = append(endpoints.hosts, hosts...)
		if len(hosts) == 0 {
			endpoints.endpointWithoutHost = true
		}
		endpointsByProvider[normalized] = endpoints
	})
}

// providerNamedByEntry returns the provider an entry names, verbatim: the id its
// enclosing provider container gave it, or an explicit "provider" field. It
// reports false for a node that names no provider either way, so a generic
// "name"/"id" field on a non-provider entry (an MCP server, a tool) never claims
// a provider. A name that normalizes to empty (e.g. "___") names no provider
// either.
func providerNamedByEntry(entry map[string]any, entryKey string) (string, bool) {
	if provider, _ := entry["provider"].(string); provider != "" {
		if secretshape.NormalizeToken(provider) == "" {
			return "", false
		}
		return provider, true
	}
	if secretshape.NormalizeToken(entryKey) != "" {
		return entryKey, true
	}
	return "", false
}

// providerContainers are the config keys whose value is keyed by provider id, so
// a child entry names its provider through its container-relative key
// (opencode's "provider.<id>" shape, codex's "model_providers.<id>", and the
// "models.providers.<id>" wrapper). A bare "models" map is a model catalog, not
// a container: only the "models.providers.<id>" wrapper is one (see
// isModelCatalog).
var providerContainers = []string{"provider", "providers", "modelproviders", "models"}

// isProviderContainer reports whether a config key holds provider-keyed entries.
func isProviderContainer(key string) bool {
	return slices.Contains(providerContainers, secretshape.NormalizeToken(key))
}

// isModelCatalog reports whether the child under key is a model catalog rather
// than provider-keyed entries. A "models" key holds models — opencode's
// provider.<id>.models.<model> — except the documented models.providers.<id>
// wrapper, whose value holds a "providers" key. A catalog's descendants are
// never provider entries.
func isModelCatalog(key string, child any) bool {
	if secretshape.NormalizeToken(key) != "models" {
		return false
	}
	entry, ok := child.(map[string]any)
	if !ok {
		return true
	}
	_, isWrapper := entry["providers"]
	return !isWrapper
}

// entryEndpointHosts returns the hosts an entry's endpoint fields name, looking
// directly at the entry and at its nested "options" object, which is where
// opencode keeps a provider's baseURL.
func entryEndpointHosts(entry map[string]any) []string {
	hosts := endpointHosts(entry)
	for _, key := range providerOptionKeys {
		if options, ok := entry[key].(map[string]any); ok {
			hosts = append(hosts, endpointHosts(options)...)
		}
	}
	return hosts
}

// entryHasEndpoint reports whether a provider entry names an endpoint field
// directly or in its options object, whatever the value holds.
func entryHasEndpoint(entry map[string]any) bool {
	if nodeHasEndpoint(entry) {
		return true
	}
	for _, key := range providerOptionKeys {
		options, _ := entry[key].(map[string]any)
		if nodeHasEndpoint(options) {
			return true
		}
	}
	return false
}

// nodeHasEndpoint reports whether any key of node names an endpoint URL.
func nodeHasEndpoint(node map[string]any) bool {
	for key := range node {
		if isEndpointKey(key) {
			return true
		}
	}
	return false
}

// providerOptionKeys name the object of a provider entry that holds its key and
// endpoint: opencode's "options" and opencode2's native "settings".
var providerOptionKeys = []string{"options", "settings"}

// EndpointHost returns the host an endpoint field names, or "" when key names
// no endpoint or value holds no host.
func EndpointHost(key, value string) string {
	if !isEndpointKey(key) {
		return ""
	}
	return endpointHost(value)
}

// endpointHosts returns the host each endpoint field of node names. A value that
// is not a string, or is not an absolute URL with a host, contributes nothing:
// an unknown shape yields no host rather than a guess.
func endpointHosts(node map[string]any) []string {
	var hosts []string
	for key, value := range node {
		if !isEndpointKey(key) {
			continue
		}
		raw, _ := value.(string)
		if host := endpointHost(raw); host != "" {
			hosts = append(hosts, host)
		}
	}
	return hosts
}

// isEndpointKey reports whether a config key names an endpoint URL. It matches
// case-insensitively and treats '_' and '-' as separators, so baseURL,
// base_url, and BASE-URL all name the endpoint.
func isEndpointKey(key string) bool {
	normalized := secretshape.NormalizeToken(key)
	return slices.Contains(endpointKeys, normalized)
}

// endpointKeys are the normalized config keys that name a provider endpoint
// (specs/onboarding/onboarding.md §curl: baseURL / endpoint / url).
var endpointKeys = []string{"baseurl", "endpoint", "url"}

// endpointHost normalizes an endpoint value to its host, dropping the scheme,
// port, and path. A value that is not an absolute URL with a host, or whose host
// is a pattern rather than a name, yields "".
func endpointHost(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !plainHostName.MatchString(parsed.Hostname()) {
		return ""
	}
	return parsed.Hostname()
}

// plainHostName is a host written with ASCII letters, digits, '.', '-', and ':'.
var plainHostName = regexp.MustCompile(`^[A-Za-z0-9.:-]+$`)

// loginCredentialStore classifies a declared login store: the provider its
// credential authenticates, and the agents the store applies to (nil = every
// agent that declares the path). A login store's value is never read: the
// read-back records that the store exists, and of a per-provider store only
// each entry's key and type.
//
//exhaustruct:ignore
type loginCredentialStore struct {
	// pattern is an exact sandbox-home-relative path or a glob matched with
	// filepath.Match.
	pattern  string
	provider string
	agents   []string
	// perProviderEntries marks a store that keeps every provider's login as a
	// top-level entry keyed by the provider (pi's auth.json): the read-back names
	// each OAuth entry's provider, reading only its key and type.
	perProviderEntries bool
}

// oauthEntryType is the type a per-provider store gives an OAuth entry.
const oauthEntryType = "oauth"

// logins returns the logins the store at source holds: one per OAuth entry of a
// per-provider store, or the store itself under its provider when it is not
// one, or when its entries cannot be named (an undecodable store), so a login's
// presence is never lost. A per-provider store that decodes without an OAuth
// entry (API keys only) holds no login.
func (s loginCredentialStore) logins(home, source string) []Credential {
	storeLogin := []Credential{{Kind: CredentialLogin, Source: source, Provider: s.provider}}
	if !s.perProviderEntries {
		return storeLogin
	}
	document, ok := decodeStore(home, source)
	if !ok {
		return storeLogin
	}
	var logins []Credential
	for _, provider := range slices.Sorted(maps.Keys(document)) {
		entry, _ := document[provider].(map[string]any)
		if entryType, _ := entry["type"].(string); entryType == oauthEntryType {
			logins = append(logins, Credential{Kind: CredentialLogin, Source: source, Provider: provider})
		}
	}
	return logins
}

// appliesTo reports whether the store classifies as a login for agentName.
func (s loginCredentialStore) appliesTo(agentName string) bool {
	return s.agents == nil || slices.Contains(s.agents, agentName)
}

// claudeCodeAgent is claude-code's registered agent name.
const claudeCodeAgent = "claude-code"

// loginCredentialStores gives each declared login store's pattern its rule. An
// exact path is a pattern without metacharacters; a directory store is a glob
// whose files each classify individually. The shared opencode auth.json is
// classified as a login for no agent: opencode2 keeps credentials in its SQLite
// database and never imports the file, so the path is only a credential store
// for inline-scan skipping.
var loginCredentialStores = []loginCredentialStore{
	{pattern: ".claude/.credentials.json", provider: claudeCodeAgent},
	{pattern: ".config/anthropic/credentials/*.json", provider: claudeCodeAgent},
	{pattern: codexAuthPath, provider: "codex"},
	{pattern: opencodeAuthPath(), provider: "opencode", agents: []string{}},
	{pattern: ".pi/agent/auth.json", provider: "pi", perProviderEntries: true},
	{pattern: ".kimi-code/credentials/*.json", provider: "kimi-code"},
	{pattern: ".qwen/oauth_creds.json", provider: "qwen-code"},
	{pattern: ".qwen/mcp-oauth-tokens.json", provider: "qwen-code-mcp"},
	{pattern: ".qwen/subscription_credentials.json", provider: "qwen-code-subscription"},
	{pattern: ".grok/auth.json", provider: "grok-build"},
}

// opencodeAuthPath is opencode's shared auth store, as opencode2's config unit
// names it.
func opencodeAuthPath() string {
	profile, _ := agent.Lookup("opencode2")
	unit, _ := agent.ConfigUnitOf(profile)
	return unit.CredentialStores[0]
}

// loginStoreFor returns the login-store rule matching a manifest entry key, if
// a pattern matches it. A pattern with no metacharacter matches its exact path.
func loginStoreFor(key string) (loginCredentialStore, bool) {
	for _, store := range loginCredentialStores {
		// A malformed pattern cannot match any key, so its error needs no
		// separate branch: it is a non-match.
		if matched, _ := filepath.Match(store.pattern, key); matched {
			return store, true
		}
	}
	return loginCredentialStore{}, false
}

// SkipsInlineCredentials reports whether the declared config file at path is
// excluded from the inline-credential walk: it is the dotenv (a value store,
// not a provider config), an unclassified config file, or a declared login
// credential store, whose
// value is never read even when the store is shaped like a provider entry and
// would otherwise be classified. path is matched as either a
// sandbox-home-relative key (the read-back's spelling) or a host path under a
// launcher config scope: a login store is recognized by its trailing elements,
// with a leading dot on the pattern's first element (and on the matched path
// element) ignored, so `.codex/auth.json` and a scope's `.../codex/auth.json`
// both match. It is the one exclusion both the read-back and the config finder
// consult.
func SkipsInlineCredentials(path string) bool {
	if filepath.Base(path) == dotenvFileName || isUnclassifiedConfigFile(path) {
		return true
	}
	_, isStore := credentialStoreForPath(path)
	return isStore
}

// unclassifiedConfigFiles are agent config files that can hold credentials in
// shapes the inline walk does not classify, so they are never seeded from the
// host and never walked: claude-code's settings.json carries API keys in its
// env table and in values with no secret-looking key (custom auth headers, a
// proxy URL with userinfo, hook commands, apiKeyHelper). It is configuration,
// not a login store, but a missed shape would reach managed config verbatim.
var unclassifiedConfigFiles = []string{".claude/settings.json"}

// isUnclassifiedConfigFile reports whether path is an unclassified config file,
// matched by its trailing elements like a login store.
func isUnclassifiedConfigFile(path string) bool {
	segments := strings.Split(filepath.ToSlash(path), "/")
	for _, file := range unclassifiedConfigFiles {
		if matchesStoreTail(strings.Split(strings.TrimPrefix(file, "."), "/"), segments) {
			return true
		}
	}
	return false
}

// credentialStoreForPath returns the login store whose pattern matches path,
// matched either as an exact or glob key (the read-back's sandbox-home-relative
// spelling) or by the path's trailing elements (a host path under a launcher
// config scope). It is the store-aware form of the SkipsInlineCredentials
// exclusion.
func credentialStoreForPath(path string) (loginCredentialStore, bool) {
	// gomutants:disable-next-line BRANCH_IF reason="the tail matcher below covers every path loginStoreFor matches: the pattern's leading dot is stripped on both the pattern and the path's first tail element, so a match through the exact/glob form is also a tail match"
	if store, ok := loginStoreFor(path); ok {
		return store, true
	}
	segments := strings.Split(filepath.ToSlash(path), "/")
	for _, store := range loginCredentialStores {
		pattern := strings.Split(strings.TrimPrefix(store.pattern, "."), "/")
		if matchesStoreTail(pattern, segments) {
			return store, true
		}
	}
	return loginCredentialStore{}, false
}

// matchesStoreTail reports whether pathSegments' trailing elements match pattern.
// The pattern's leading dot is already stripped and a literal '.' separator
// never appears, so a store dir (.codex) matches the launcher config dir it is
// provisioned from (codex); the matched path element's own leading dot is
// ignored for the same reason. A pattern's final element may be a glob.
func matchesStoreTail(pattern, pathSegments []string) bool {
	if len(pattern) > len(pathSegments) {
		return false
	}
	tail := pathSegments[len(pathSegments)-len(pattern):]
	for i, element := range pattern {
		candidate := tail[i]
		if i == 0 {
			candidate = strings.TrimPrefix(candidate, ".")
		}
		// A malformed pattern cannot match, so its error needs no separate
		// branch: it is a non-match.
		if matched, _ := filepath.Match(element, candidate); !matched {
			return false
		}
	}
	return true
}

// IsCredentialStorePath reports whether path matches a declared credential-store
// (login-store) pattern. It is agent-independent: a store declared for one agent
// still lives at that path for another agent whose read-back reaches it, so a
// caller copying a home file out must refuse the path regardless of which agent
// the store is scoped to. The Read login classification applies the store's
// agents filter on top of the pattern; this predicate deliberately does not, so
// it also refuses a path the caller's agent does not classify as a login.
func IsCredentialStorePath(path string) bool {
	_, isStore := loginStoreFor(path)
	return isStore
}

// secretKeyMarkers are the whole key segments that mark a dotenv key as a
// secret. A key without one is ordinary configuration, not a credential.
var secretKeyMarkers = []string{"KEY", "TOKEN", "SECRET", "PASSWORD"}

// looksLikeSecretKey reports whether a dotenv key names a secret, matching the
// markers against the key's segments rather than its substrings: MAX_TOKENS is
// a token count, while OPENAI_API_KEY carries a KEY segment. Obvious
// non-secrets (DEBUG, LOG_LEVEL) stay out of the static credentials.
func looksLikeSecretKey(key string) bool {
	for segment := range strings.FieldsFuncSeq(strings.ToUpper(key), isSecretKeySeparator) {
		if slices.Contains(secretKeyMarkers, segment) {
			return true
		}
	}
	return false
}

// isSecretKeySeparator reports whether r separates two segments of a dotenv key,
// so a marker is matched as a whole segment (MAX_TOKENS) rather than a substring
// (TOKENS).
func isSecretKeySeparator(r rune) bool {
	return r == '_' || r == '-'
}

// inlineCredentialKeys are the normalized keys whose value inside a provider
// entry is that provider's own static credential (codex's provider entry keeps
// it as experimental_bearer_token).
var inlineCredentialKeys = []string{"apikey", "key", "token", "experimentalbearertoken"}

// ClassifyConfigContent splits path's credential-bearing entries into static
// (provider/host/env-var) and login classifications. No credential value is
// returned: a static classification names the entry (provider, host, env-var)
// but carries no value, and a login classification carries presence only, so
// the caller that needs a value re-reads it with InlineCredentialsIn. path may
// be a sandbox-home-relative key or a host path under a launcher config scope. A
// file the inline walk excludes (the dotenv, or a login store the agent does not
// own) yields no inline static, while a login store the agent owns yields one
// login. An unknown format or a document the decoder cannot parse is an error,
// never a guess.
//
//nolint:nonamedreturns // the documented (static, login, err) signature is the contract
func ClassifyConfigContent(
	path string,
	content []byte,
	agentName string,
) (static, login []Credential, err error) {
	if store, ok := credentialStoreForPath(path); ok {
		if !store.appliesTo(agentName) {
			return nil, nil, nil
		}
		return nil, []Credential{{Kind: CredentialLogin, Source: path, Provider: store.provider}}, nil
	}
	if SkipsInlineCredentials(path) {
		return nil, nil, nil
	}
	format, ok := configdecode.FormatFor(path)
	if !ok {
		return nil, nil, fmt.Errorf("classify config %s: unsupported extension %q", path, filepath.Ext(path))
	}
	if _, err := configdecode.Decode(format, withoutByteOrderMark(path, content)); err != nil {
		return nil, nil, fmt.Errorf("classify config %s: %w", path, err)
	}
	return withoutCredentialValues(InlineCredentialsIn(path, content)), nil, nil
}

// withoutCredentialValues clears each credential's value, so a classification
// exposes the entry, not the secret: a caller that needs the value re-reads the
// document through InlineCredentialsIn, threading it to the writer in memory.
func withoutCredentialValues(credentials []Credential) []Credential {
	for i := range credentials {
		credentials[i].Value = ""
	}
	return credentials
}

// InlineCredentialsIn returns each inline static credential the config document
// in data holds: a credential-bearing key inside a provider entry, with the
// provider, host, and env-var name taken from that entry, and a marker-shaped
// entry of the document's top-level env table, named by that table key. source names the
// document so its format is chosen and the credential's Source records it. A
// format the decoder does not know, or a document it cannot decode, yields
// nothing, never a guess. The value stays in memory on Credential.Value; it is
// never persisted.
func InlineCredentialsIn(source string, data []byte) []Credential {
	format, ok := configdecode.FormatFor(source)
	if !ok {
		return nil
	}
	document, err := configdecode.Decode(format, withoutByteOrderMark(source, data))
	if err != nil {
		return nil
	}
	file, isPiFamily := piFamilyFileFor(source)
	if !isPiFamily {
		return providerWalkCredentials(document, source)
	}
	found := piFamilyCredentials(file, source, document)
	if file.keepsProviderWalk {
		found = appendUnclassifiedPaths(found, providerWalkCredentials(document, source))
	}
	return found
}

// appendUnclassifiedPaths adds the credentials at paths found has none for.
func appendUnclassifiedPaths(found, more []Credential) []Credential {
	for _, credential := range more {
		if !slices.ContainsFunc(
			found,
			func(known Credential) bool { return slices.Equal(known.Path, credential.Path) },
		) {
			found = append(found, credential)
		}
	}
	return found
}

// providerWalkCredentials returns what the provider entries and env tables of a
// decoded config document hold.
func providerWalkCredentials(document map[string]any, source string) []Credential {
	var credentials []Credential
	walkProviderEntries(document, func(providerEntry map[string]any, provider string, path []string) {
		credentials = append(credentials, entryCredentials(providerEntry, provider, path, source)...)
	})
	return append(credentials, documentEnvCredentials(document, source, envKeyDestinations(document))...)
}

// envKeyBinding is the provider and endpoints one config entry's explicit envKey
// field binds an environment-variable name to.
type envKeyBinding struct {
	provider string
	hosts    []string
	// headerFields is the limit every naming entry's provider agrees on.
	headerFields []string
}

// envKeyDestinations maps an environment-variable name to the provider and
// endpoints of the provider entries whose explicit envKey field names it. Qwen
// Code's settings.json keeps a provider definition under
// modelProviders.<type>[i] and names the variable it reads through envKey, so the
// entry states which endpoint a key of that name is sent to. The name is matched
// exactly as the entry spells it, because the harness looks the variable up by
// that exact string. An entry that names no endpoint contributes no destination;
// a name two entries bind to different endpoint sets stays unbound rather than
// being scoped to one of them.
func envKeyDestinations(document map[string]any) map[string]envKeyBinding {
	bindingsByName := map[string][]envKeyBinding{}
	walkProviderEntries(document, func(entry map[string]any, provider string, _ []string) {
		envVar, _ := entry["envKey"].(string)
		if envVar == "" { // gomutants:disable BRANCH_IF reason="an empty envKey binds nothing either way: the callers only look up a non-empty table key, so recording the empty binding changes no result"
			return
		}
		hosts := slices.Compact(slices.Sorted(slices.Values(entryEndpointHosts(entry))))
		if len(hosts) == 0 {
			return
		}
		bindingsByName[envVar] = append(bindingsByName[envVar], envKeyBinding{
			provider:     provider,
			hosts:        hosts,
			headerFields: modelsdev.Pin().ListedKeyHeadersFor(provider, hosts),
		})
	})
	destinations := make(map[string]envKeyBinding, len(bindingsByName))
	for envVar, bindings := range bindingsByName {
		if binding, ok := agreedEnvKeyBinding(bindings); ok {
			destinations[envVar] = binding
		}
	}
	return destinations
}

// agreedEnvKeyBinding returns the first binding when a name's entries name the
// same endpoint sets, or false when they disagree: scoping the credential to
// either would widen or narrow it beyond what the document states.
func agreedEnvKeyBinding(bindings []envKeyBinding) (envKeyBinding, bool) {
	first := bindings[0]
	// gomutants:disable-next-line INTEGER_DECREMENT reason="starting the scan at the first binding compares it with itself, which always agrees, so the result is the same and the decrement is equivalent"
	for _, other := range bindings[1:] {
		if !slices.Equal(other.hosts, first.hosts) {
			// gomutants:disable-next-line RETURN_TRUE reason="returning the zero binding with ok=true is equivalent: envKeyDestinations then maps the name to an empty provider and no hosts, which documentEnvCredentials leaves hostless just as an absent entry does"
			return envKeyBinding{}, false
		}
		// Entries that spell the provider differently name none, so no
		// catalogue host is claimed.
		if other.provider != first.provider {
			first.provider = ""
		}
		if !slices.Equal(other.headerFields, first.headerFields) {
			first.headerFields = nil
		}
	}
	return first, true
}

// documentEnvCredentials returns the static credentials a config document's
// top-level env table holds, each named by its own table key. Qwen Code's /auth
// saves an API key there; an entry whose key carries no secret marker (a base
// URL, a model) and a reference value stay configuration. A provider entry that
// names the key through its explicit envKey field and declares an endpoint binds
// the credential to that provider and host; a key no entry binds stays hostless
// rather than being derived from the key name. The keys are visited in sorted
// order, so the output does not depend on map iteration order.
func documentEnvCredentials(
	document map[string]any,
	source string,
	destinations map[string]envKeyBinding,
) []Credential {
	env := secretshape.StringKeyedEntries(document[secretshape.EnvTableKey])
	var credentials []Credential
	for _, key := range slices.Sorted(maps.Keys(env)) {
		if !looksLikeSecretKey(key) {
			continue
		}
		value, ok := inlineCredentialValue(env[key])
		if !ok {
			continue
		}
		destination := destinations[key]
		credentials = append(credentials, Credential{
			Kind:         CredentialStatic,
			Source:       source,
			Provider:     destination.provider,
			EnvVar:       key,
			HeaderFields: destination.headerFields,
			Hosts:        destination.hosts,
			Value:        value,
			Path:         []string{secretshape.EnvTableKey, key},
		})
	}
	return credentials
}

// configInlineCredentials returns each inline static credential a declared
// config file holds, via InlineCredentialsIn. A probe, the dotenv, and a login
// store are skipped (the login store's value is never read); a file the reader
// cannot decode yields nothing, never a guess.
func configInlineCredentials(home string, manifest Manifest) []Credential {
	var credentials []Credential
	for _, entry := range manifest.Entries {
		if isProbe(entry) || entry.Hash == "" || SkipsInlineCredentials(entry.Key) {
			continue
		}
		// gomutants:disable-next-line BRANCH_IF reason="InlineCredentialsIn refuses an unknown format itself, so this guard duplicates the callee and its removal changes nothing"
		if _, ok := configdecode.FormatFor(entry.Key); !ok {
			continue
		}
		// A failed read yields nil content, which decodes to an empty
		// document, so it needs no separate skip.
		content, _ := ReadHomeFile(home, entry.Key, MaxHashedBytes)
		credentials = append(credentials, InlineCredentialsIn(entry.Key, content)...)
	}
	return credentials
}

// entryCredentials returns the static credentials one provider entry holds: its
// own credential key (api_key/apiKey/key/token), the credential keys of its
// nested "options" object (opencode keeps a provider's apiKey beside its
// baseURL there), and the secret-looking keys of its "env" sub-table, each
// scoped by an env-var name. A non-string value (a token count) and a value that
// is a reference are not credentials; the header field is left to the harness.
// The keys are visited in sorted order, so the output does not depend on map
// iteration order. provider is the entry's provider ID as spelled, which
// Credential.Provider keeps, so no folded spelling claims a catalogue host. path is the entry's decoded location, which
// each credential extends by its own key, options.<key>, or env.<key>.
func entryCredentials(entry map[string]any, provider string, path []string, source string) []Credential {
	hosts := entryEndpointHosts(entry)
	endpoints := providerEndpoints{hosts: hosts, endpointWithoutHost: len(hosts) == 0 && entryHasEndpoint(entry)}
	credentials := inlineKeyCredentials(entry, provider, path, source, endpoints)
	for _, key := range providerOptionKeys {
		if options, ok := entry[key].(map[string]any); ok {
			optionsPath := appendPathSegment(path, key)
			credentials = append(credentials,
				inlineKeyCredentials(options, provider, optionsPath, source, endpoints)...)
		}
	}
	env, _ := entry["env"].(map[string]any)
	for _, key := range slices.Sorted(maps.Keys(env)) {
		if !looksLikeSecretKey(key) {
			continue
		}
		if value, ok := inlineCredentialValue(env[key]); ok {
			// Only the provider's own key variable is known to be sent in its
			// key headers.
			var headerFields []string
			if key == DerivedEnvVarName(provider) {
				headerFields = modelsdev.Pin().ListedKeyHeadersFor(provider, endpoints.hosts)
			}
			credentials = append(credentials, Credential{
				Kind:     CredentialStatic,
				Source:   source,
				Provider: provider,
				// A key the entry declares is the env-var name it scopes by,
				// and it wins over the derived one.
				EnvVar:              key,
				HeaderFields:        headerFields,
				Hosts:               endpoints.hosts,
				EndpointWithoutHost: endpoints.endpointWithoutHost,
				Value:               value,
				Path:                appendPathSegment(appendPathSegment(path, "env"), key),
			})
		}
	}
	return credentials
}

// inlineKeyCredentials returns the credentials an entry's (or its "options"
// object's) own credential keys hold. The keys are visited in sorted order, so
// the output does not depend on map iteration order. path is the node's decoded
// location, which a credential extends by its own key.
func inlineKeyCredentials(
	node map[string]any,
	provider string,
	path []string,
	source string,
	endpoints providerEndpoints,
) []Credential {
	var credentials []Credential
	for _, key := range slices.Sorted(maps.Keys(node)) {
		if !slices.Contains(inlineCredentialKeys, secretshape.NormalizeToken(key)) {
			continue
		}
		if value, ok := inlineCredentialValue(node[key]); ok {
			credentials = append(credentials, Credential{
				Kind:                CredentialStatic,
				Source:              source,
				Provider:            provider,
				EnvVar:              DerivedEnvVarName(provider),
				HeaderFields:        modelsdev.Pin().ListedKeyHeadersFor(provider, endpoints.hosts),
				Hosts:               endpoints.hosts,
				EndpointWithoutHost: endpoints.endpointWithoutHost,
				Value:               value,
				Path:                appendPathSegment(path, key),
			})
		}
	}
	return credentials
}

// inlineCredentialValue returns a config value as a static secret's value, and
// whether it is one: a non-string value (a token count) and a value that is a
// reference rather than a literal are not. The value stays in memory; this
// predicate returns only the classification.
func inlineCredentialValue(raw any) (string, bool) {
	value, ok := raw.(string)
	if !ok || secretshape.IsReferenceValue(value) {
		return "", false
	}
	return value, true
}

// DerivedEnvVarName returns the env-var name an inline credential is scoped by
// when its entry names none: <PROVIDER>_API_KEY, uppercased with
// non-alphanumerics folded to '_'.
func DerivedEnvVarName(provider string) string {
	return envVarSegment(provider) + "_API_KEY"
}

// envVarSegment uppercases text for an env-var name, folding what is neither a
// letter nor a digit to '_'.
func envVarSegment(text string) string {
	var name strings.Builder
	for _, r := range strings.ToUpper(text) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			name.WriteRune(r)
			continue
		}
		name.WriteRune('_')
	}
	return name.String()
}

// credentialProviders maps a provider token in a secret's key name to the
// request header field that carries it. An unrecognised provider contributes no
// field hint.
var credentialProviders = []struct {
	token    string
	provider string
	field    string
}{
	{token: "OPENAI", provider: "openai", field: "authorization"},
	{token: "ANTHROPIC", provider: "anthropic", field: "x-api-key"},
	{token: "GEMINI", provider: "gemini", field: "x-goog-api-key"},
}

// staticCredentials parses a dotenv file's KEY=VALUE lines into static
// credentials. Blank lines, # comments, and keys that do not look like secrets
// are skipped; the value comes from the right-hand side, and Provider/Field are
// derived from a recognisable provider name in the key.
func staticCredentials(source string, content []byte) []Credential {
	var credentials []Credential
	for line := range strings.SplitSeq(string(content), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		if !looksLikeSecretKey(key) {
			continue
		}
		provider, field := staticCredentialProviderField(key)
		credentials = append(credentials, Credential{
			Kind:     CredentialStatic,
			Source:   source,
			Provider: provider,
			EnvVar:   key,
			Field:    field,
			Value:    strings.TrimSpace(value),
		})
	}
	return credentials
}

// staticCredentialProviderField derives a provider and header-field hint from a
// dotenv key when the key names a known provider (OPENAI_API_KEY → provider
// "openai", field "authorization"). Both are empty for an unrecognised key.
func staticCredentialProviderField(key string) (string, string) {
	upper := strings.ToUpper(key)
	for _, known := range credentialProviders {
		if strings.HasPrefix(upper, known.token) {
			return known.provider, known.field
		}
	}
	return "", ""
}

// dotenvNamesEndpoint reports whether a dotenv file names an endpoint variable:
// any key ending in BASE_URL or API_BASE. The scan cannot tell which provider
// reads it, so a hostless key in the session gets no catalogue host.
func dotenvNamesEndpoint(content []byte) bool {
	for line := range strings.SplitSeq(string(content), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#") {
			continue
		}
		key, _, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		upper := strings.ToUpper(strings.TrimSpace(key))
		if strings.HasSuffix(upper, "BASE_URL") || strings.HasSuffix(upper, "API_BASE") {
			return true
		}
	}
	return false
}

// ReadCappedFile reads path's contents, bounded by maxBytes. ok is false when
// the file cannot be read or exceeds the cap: a secret file larger than the cap
// is not parsed whole into host memory. It is exported so a consumer that reads
// a declared file under the same cap (the analyser's write-back) shares one
// bounded-read implementation. Only a regular file is read: the open does not
// block, so a FIFO or a device at path is refused rather than waited on.
func ReadCappedFile(path string, maxBytes int64) ([]byte, bool) {
	// gomutants:disable-next-line INTEGER_INCREMENT reason="the permission applies only to a created file, and a read-only open creates none"
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	// gomutants:disable-next-line EXPRESSION_REMOVE reason="fstat of a descriptor the open just returned does not fail, so only the regular-file operand decides"
	if err != nil ||
		!info.Mode().IsRegular() {
		return nil, false
	}
	return readCapped(file, maxBytes)
}

// readCapped reads reader whole when it holds at most maxBytes, and reports
// false for a longer or failing read.
func readCapped(reader io.Reader, maxBytes int64) ([]byte, bool) {
	// gomutants:disable-next-line INTEGER_INCREMENT reason="io.LimitReader with maxBytes+2 returns the same bytes as maxBytes+1 for any file at or below maxBytes+1, and a longer file is rejected by the cap check below either way"
	data, err := io.ReadAll(io.LimitReader(reader, maxBytes+1))
	if err != nil {
		return nil, false
	}
	if int64(len(data)) > maxBytes {
		return nil, false
	}
	return data, true
}
