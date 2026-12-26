package readback

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretshape"
)

// ExposedKey is an API key a harness's own login stored in plain text in the
// sandbox home, where it bypasses the secret mechanism. It names the store, the
// env secret that replaces the key, and how the store is provisioned instead.
// Value is the key, set in memory only so the proposal can move it into the
// secret; it never reaches a manifest or an artefact.
//
//exhaustruct:ignore
type ExposedKey struct {
	Source   string // sandbox-home-relative path of the store
	Provider string
	EnvVar   string   // the env secret that replaces the key
	Hosts    []string // the API hosts that secret is scoped to
	Value    string   // the key itself; in memory only
	// ProvisionedStore is the store the launcher provisions from the host in
	// its place: a format with one %q for the secret's guest placeholder. It is
	// empty for a harness that reads the key from its environment, which needs
	// no file.
	ProvisionedStore string
	// FollowUp is a step the user takes once, inside the VM, for what the
	// launcher cannot change in an existing home volume.
	FollowUp string
}

// exposedKeyStore declares where one agent's login keeps an API key: a
// top-level string field of the JSON file at key.Source in the sandbox home.
type exposedKeyStore struct {
	agent string
	field string
	key   ExposedKey
}

// codexAuthPath is codex's login store, home-relative.
const codexAuthPath = ".codex/auth.json"

// exposedKeyStores lists the login stores that can hold a plain-text API key.
// codex's API-key login writes OPENAI_API_KEY into auth.json; its ChatGPT login
// leaves that field null. claude-code uses a key stored as primaryApiKey in
// ~/.claude.json, its global config, as its "/login managed key", and /logout
// clears it. Its subscription and Console logins store OAuth tokens, not a
// key, so their stores are login stores, not exposed-key stores. claude-code asks
// once per key whether to use an ANTHROPIC_API_KEY from its environment, with
// No preselected.
var exposedKeyStores = []exposedKeyStore{
	{
		agent: "codex",
		field: "OPENAI_API_KEY",
		key: ExposedKey{
			Source:           codexAuthPath,
			Provider:         "openai",
			EnvVar:           "OPENAI_API_KEY",
			Hosts:            []string{"api.openai.com"},
			ProvisionedStore: `{"auth_mode":"apikey","OPENAI_API_KEY":%q}` + "\n",
		},
	},
	{
		agent: claudeCodeAgent,
		field: "primaryApiKey",
		key: ExposedKey{
			Source:   ".claude.json",
			Provider: "anthropic",
			EnvVar:   "ANTHROPIC_API_KEY",
			Hosts:    []string{"api.anthropic.com"},
			FollowUp: "Run /logout once in claude-code, so it drops the stored key, and answer Yes when it asks " +
				"whether to use ANTHROPIC_API_KEY: its preselected No leaves the secret unused.",
		},
	},
}

// keptRenewingLoginFollowUp is the one-time step for a key left in a store the
// launcher keeps: keep-login preserves an existing renewing login, so the
// provisioned placeholder store is not written and the key stays where it is.
// The user fills in the secret's guest value by hand, from an environment the
// secret already applies to: the current VM may predate it, so its copy of the
// variable can still be empty. The store needs the field present, since a
// removed one leaves nothing for the substitution to replace.
func keptRenewingLoginFollowUp(source, envVar string) string {
	return "The launcher keeps an existing renewing login in ~/" + source + ", so the store with the " +
		envVar + " placeholder is not written. After accepting the secret, start again once no other client is " +
		"attached, so the next VM applies it, then in that VM set " + envVar + " in ~/" + source +
		" to the output of `printenv " + envVar + "`, keeping its other fields, and start again."
}

// maxExposedKeyStoreBytes bounds the read of a store: the sandboxed agent
// controls the file. A larger file is not inspected.
//
// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT reason="the bound's exact size is no contract; the tests pin its behaviour at and past whatever the constant is"
const maxExposedKeyStoreBytes = 4 << 20

// exposedKeys reports the agent's login stores that hold a plain-text API key,
// with the key in memory. A store holding a secret placeholder (the documented
// route and the launcher's provisioned store hold the env secret's guest
// value) is not exposed.
func exposedKeys(home, agentName string) []ExposedKey {
	var exposed []ExposedKey
	for _, store := range exposedKeyStores {
		if store.agent != agentName {
			continue
		}
		document, ok := decodeStore(home, store.key.Source)
		if !ok {
			continue
		}
		value, ok := plainTextKey(document, store.field)
		if !ok {
			continue
		}
		key := store.key
		key.Value = value
		if key.ProvisionedStore != "" && reprovision.HoldsRenewingLogin(document) {
			key.FollowUp = keptRenewingLoginFollowUp(key.Source, key.EnvVar)
		}
		exposed = append(exposed, key)
	}
	for _, store := range perProviderKeyStores {
		if store.agent == agentName {
			exposed = append(exposed, perProviderKeys(home, store.source)...)
		}
	}
	return exposed
}

// perProviderKeyStore declares a login store that keeps one entry per provider,
// each an API key as {"type":"api_key","key":...} beside other login types. It
// names no endpoint, so its keys carry no hosts: the session learns them.
type perProviderKeyStore struct {
	agent  string
	source string
}

// perProviderKeyStores lists those stores. pi's /login writes a pasted API key
// into auth.json, where it takes precedence over the provider's environment
// variable; a "!command" key is run instead, which is how pi reads the secret.
var perProviderKeyStores = []perProviderKeyStore{
	{agent: "pi", source: ".pi/agent/auth.json"},
}

// perProviderKeys reports each provider entry of the store holding a literal API
// key, in provider order, under the env var <PROVIDER>_API_KEY.
func perProviderKeys(home, source string) []ExposedKey {
	// A store that does not decode is an empty document, which holds no key.
	document, _ := decodeStore(home, source)
	var exposed []ExposedKey
	for _, provider := range slices.Sorted(maps.Keys(document)) {
		value, ok := providerAPIKey(document[provider])
		if !ok || !plainProviderID.MatchString(provider) {
			continue
		}
		envVar := DerivedEnvVarName(provider)
		// A key spelling that name holds no secret, and the proposal would print it.
		if value == envVar {
			continue
		}
		//exhaustruct:ignore // the session learns the hosts, and nothing is provisioned in the store's place
		exposed = append(exposed, ExposedKey{
			Source:   source,
			Provider: provider,
			EnvVar:   envVar,
			Value:    value,
			FollowUp: piLoginFollowUp(provider, envVar),
		})
	}
	return exposed
}

// plainProviderID matches a provider id the read-back reports. The id is the
// guest's own member name and is shown in the apply prompt, so one carrying a
// terminal escape, a line break, or other text that could forge the prompt is
// not reported.
var plainProviderID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// HomeKeyStamp names the current state of the agent's home key stores: each
// present store's size and modification time. It is empty when the agent has
// none or none is present, which holds no key. A caller that saw the same stamp
// can reuse what it read then.
func HomeKeyStamp(home, agentName string) string {
	var stamp strings.Builder
	for _, store := range perProviderKeyStores {
		if store.agent == agentName {
			stamp.WriteString(storeStamp(home, store.source))
		}
	}
	return stamp.String()
}

// storeStamp is the size and modification time of the file one store's read
// decodes, or empty when it is absent, unreadable, or outside the home.
func storeStamp(home, source string) string {
	info, err := statInHome(home, source)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d:%d;", info.Size(), info.ModTime().UnixNano())
}

// providerAPIKey returns the literal key of an api_key entry. A command, a
// reference, or a secret's placeholder is no literal key.
func providerAPIKey(entry any) (string, bool) {
	fields, _ := entry.(map[string]any)
	if kind, _ := fields["type"].(string); kind != "api_key" {
		return "", false
	}
	// A missing key and a secret's placeholder read as "", which holds no literal.
	value, _ := plainTextKey(fields, "key")
	if piIsReference(value) {
		return "", false
	}
	return value, true
}

// piLoginFollowUp is the one-time step that points pi at the secret: its stored
// key wins over the environment, and a "!command" key is run when the key is
// needed, so entering printenv makes pi read the secret's guest value.
func piLoginFollowUp(provider, envVar string) string {
	return "After accepting the secret, start again once no other client is attached, so the next VM applies it, " +
		"then in that VM run /login " + provider + ", choose the API-key method, and enter `!printenv " + envVar +
		"` as the key."
}

// LearnedHostKeys reports the agent's exposed keys whose store names no
// endpoint, with the key in memory: the keys the observation channel resolves
// lazily, since one can be stored mid-session, so the session learns their host.
func LearnedHostKeys(home, agentName string) []ExposedKey {
	var learned []ExposedKey
	for _, key := range exposedKeys(home, agentName) {
		if len(key.Hosts) == 0 {
			learned = append(learned, key)
		}
	}
	return learned
}

// decodeStore returns the JSON object at source, relative to home. The
// sandboxed agent controls the home, so the read stays inside it (a symlinked
// file or parent that leads out of it is refused), never blocks (a FIFO opens
// non-blocking), takes only a regular file, as checked on the opened file, and
// is bounded. A store that fails any of these reads, or that is not a JSON
// object, decodes to nothing.
func decodeStore(home, source string) (map[string]any, bool) {
	content, _ := ReadHomeFile(home, source, maxExposedKeyStoreBytes)
	var document map[string]any
	// A failed decode leaves document nil, which is no store.
	_ = json.Unmarshal(content, &document)
	return document, document != nil
}

// plainTextKey returns the non-empty literal string in field of a decoded store
// and whether it holds one. A secret's placeholder is no plain-text key.
func plainTextKey(document map[string]any, field string) (string, bool) {
	value, _ := document[field].(string)
	if value == "" || isSecretPlaceholder(value) {
		return "", false
	}
	return value, true
}

// isSecretPlaceholder reports whether a stored key is a secret's guest value
// rather than the key: microsandbox's default placeholder, or an explicit
// reference such as the ${ENVVAR} placeholder a managed config carries.
func isSecretPlaceholder(value string) bool {
	return strings.HasPrefix(strings.TrimSpace(value), envsecret.DefaultPlaceholderPrefix) ||
		secretshape.IsExplicitReference(value)
}
