package readback

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/modelsdev"
)

func TestReadClassifiesStaticAndLogin(t *testing.T) {
	home := t.TempDir()
	// claude-code: its OAuth login lives in .credentials.json → Login, value
	// never read; settings.json is withheld, so its env key is not read either.
	writeFile(t, home, ".claude/.credentials.json", `{"claudeAiOauth":{"accessToken":"never-read"}}`)
	writeFile(t, home, ".claude/settings.json", `{"env":{"ANTHROPIC_API_KEY":"sk-not-read"}}`)
	rb, err := Read(home, "claude-code", Manifest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rb.Static) != 0 || len(rb.Login) != 1 || rb.Login[0].Source != ".claude/.credentials.json" {
		t.Fatalf("want only the .credentials.json login, got %+v", rb)
	}
}

// TestReadRecordsClaudeCodeProfileLogin: claude-code's Console /login keeps its
// OAuth tokens in a profile store under ~/.config/anthropic, one credentials
// file per profile. Each is recorded as a login, its value never copied; the profile's
// configuration and the active-profile pointer hold no secret and are not
// read back.
func TestReadRecordsClaudeCodeProfileLogin(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".config/anthropic/credentials/default.json",
		`{"type":"oauth_token","access_token":"never-read","refresh_token":"never-read"}`)
	writeFile(t, home, ".config/anthropic/credentials/work.json", `{"type":"oauth_token","access_token":"never-read"}`)
	writeFile(t, home, ".config/anthropic/configs/default.json", `{"authentication":{"type":"user_oauth"}}`)
	writeFile(t, home, ".config/anthropic/active_config", "default")
	rb, err := Read(home, "claude-code", Manifest{})
	require.NoError(t, err)
	require.Empty(t, rb.Static)
	sources := make([]string, 0, len(rb.Login))
	for _, login := range rb.Login {
		sources = append(sources, login.Source)
	}
	require.ElementsMatch(t, []string{
		".config/anthropic/credentials/default.json", ".config/anthropic/credentials/work.json",
	}, sources)
	require.True(t, IsCredentialStorePath(".config/anthropic/credentials/default.json"))
	require.False(t, IsCredentialStorePath(".config/anthropic/configs/default.json"))
}

// TestReadReportsAnOverfullLoginStoreUnreadable: a glob login store over the
// directory entry bound is reported unreadable by its glob, never as a partial
// list of logins.
func TestReadReportsAnOverfullLoginStoreUnreadable(t *testing.T) {
	home := t.TempDir()
	for index := range 257 {
		writeFile(t, home, filepath.Join(".kimi-code/credentials", fmt.Sprintf("%05d.json", index)), "{}")
	}
	rb, err := Read(home, "kimi-code", Manifest{})
	require.NoError(t, err)
	require.Empty(t, rb.Login)
	require.Equal(t, []string{".kimi-code/credentials/*.json"}, rb.Unreadable)
}

// TestReadReportsAGlobOverfullAtTheBaselineUnreadable: a glob that was over
// the listing bound when the session began hides its files' changes, so it is
// undetermined even when the directory is listable now.
func TestReadReportsAGlobOverfullAtTheBaselineUnreadable(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".kimi-code/credentials/a.json", "{}")
	baseline := Manifest{Entries: []ManifestEntry{
		{Key: ".kimi-code/credentials/*.json", Size: 0, ModTime: time.Time{}, Hash: unreadableProbeHash},
		{Key: "opencode2:opencode2-sqlite", Size: 0, ModTime: time.Time{}, Hash: unreadableProbeHash},
		{Key: ".kimi-code/credentials/*", Size: 2, ModTime: time.Unix(1, 0), Hash: "a"},
	}}
	rb, err := Read(home, "kimi-code", baseline)
	require.NoError(t, err)
	require.Equal(
		t,
		[]string{".kimi-code/credentials/*.json"},
		rb.Unreadable,
		"only the baseline's overfull glob is undetermined; a probe is read in full this run, and a file named like a glob is a file",
	)
}

func TestReadNamesAGlobOverfullAtBothEndsOnce(t *testing.T) {
	home := t.TempDir()
	for index := range 257 {
		writeFile(t, home, filepath.Join(".kimi-code/credentials", fmt.Sprintf("%05d.json", index)), "{}")
	}
	baseline := Manifest{Entries: []ManifestEntry{
		{Key: ".kimi-code/credentials/*.json", Size: 0, ModTime: time.Time{}, Hash: unreadableProbeHash},
	}}
	rb, err := Read(home, "kimi-code", baseline)
	require.NoError(t, err)
	require.Equal(t, []string{".kimi-code/credentials/*.json"}, rb.Unreadable)
}

func TestSourcePathNamesAProbeByItsStore(t *testing.T) {
	require.Equal(t, ".local/share/opencode/opencode.db", SourcePath("opencode2:opencode2-sqlite"))
	require.Equal(t, ".kimi-code/credentials/*.json", SourcePath(".kimi-code/credentials/*.json"))
	require.Equal(t, "other:probe", SourcePath("other:probe"), "an unknown probe keeps its source")
}

func TestReadUnknownAgentIsEmpty(t *testing.T) {
	rb, err := Read(t.TempDir(), "no-such-agent", Manifest{})
	if err != nil || len(rb.Static)+len(rb.Login) != 0 {
		t.Fatalf("want empty, got %+v %v", rb, err)
	}
}

// TestReadClassifiesLoginStore: a declared login store is recorded as a login
// credential whose value is never read out.
func TestReadClassifiesLoginStore(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".codex/auth.json", `{"tokens":{"access_token":"super-secret"}}`)

	rb, err := Read(home, "codex", Manifest{})

	require.NoError(t, err)
	require.Empty(t, rb.Static, "a login store must not yield a static credential")
	require.Len(t, rb.Login, 1)
	require.Equal(t, CredentialLogin, rb.Login[0].Kind)
	require.Equal(t, ".codex/auth.json", rb.Login[0].Source)
	require.Equal(t, "codex", rb.Login[0].Provider)
	require.Empty(t, rb.Login[0].Value, "a login value is never read")
	require.Equal(t, []string{".codex/auth.json"}, rb.ConfigPaths,
		"a login store is also a config fact")
}

// TestReadClassifiesQwenLoginStores pins qwen's three login stores: its Qwen
// OAuth login, its MCP servers' OAuth tokens, and its Qwen subscription login.
// Each names its own provider, because each renews at different hosts.
func TestReadClassifiesQwenLoginStores(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".qwen/oauth_creds.json", `{"access_token":"secret"}`)
	writeFile(t, home, ".qwen/mcp-oauth-tokens.json", `[{"serverName":"x"}]`)
	writeFile(t, home, ".qwen/subscription_credentials.json", `{"tokens":{"refresh_token":"secret"}}`)

	rb, err := Read(home, "qwen-code", Manifest{})

	require.NoError(t, err)
	require.Empty(t, rb.Static)
	providers := map[string]string{}
	for _, credential := range rb.Login {
		require.Empty(t, credential.Value, "a login value is never read")
		providers[credential.Source] = credential.Provider
	}
	require.Equal(t, map[string]string{
		".qwen/oauth_creds.json":              "qwen-code",
		".qwen/mcp-oauth-tokens.json":         "qwen-code-mcp",
		".qwen/subscription_credentials.json": "qwen-code-subscription",
	}, providers)
}

// TestReadClassifiesQwenTopLevelEnv: qwen's /auth saves an API key as a
// top-level env entry of settings.json, so the read-back must classify it as a
// static credential named by the table key. A non-marker entry (a base URL)
// stays configuration. The provider entry names the key but no endpoint, so the
// credential stays unbound.
func TestReadClassifiesQwenTopLevelEnv(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".qwen/settings.json", `{
		"env": {"DASHSCOPE_API_KEY": "sk-dashscope-inline", "OPENAI_BASE_URL": "https://dashscope.example/v1"},
		"modelProviders": {"openai": [{"id": "qwen3-coder-plus", "envKey": "DASHSCOPE_API_KEY"}]}
	}`)

	rb, err := Read(home, "qwen-code", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 1)
	require.Equal(t, Credential{
		Kind:   CredentialStatic,
		Source: ".qwen/settings.json",
		EnvVar: "DASHSCOPE_API_KEY",
		Value:  "sk-dashscope-inline",
		Path:   []string{"env", "DASHSCOPE_API_KEY"},
	}, rb.Static[0])
	require.Contains(t, rb.ConfigPaths, ".qwen/settings.json")
}

// TestReadBindsATopLevelEnvKeyToItsProviderEntry: the provider entry whose
// explicit envKey names the top-level env table's key, and which declares an
// endpoint, establishes the provider and destination that key is sent to. The
// credential inherits them so the /auth key can be migrated.
func TestReadBindsATopLevelEnvKeyToItsProviderEntry(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".qwen/settings.json", `{
		"env": {"DASHSCOPE_API_KEY": "sk-dashscope-inline"},
		"modelProviders": {"openai": [{
			"id": "qwen3-coder-plus",
			"baseUrl": "https://dashscope.aliyuncs.com/compatible-mode/v1",
			"envKey": "DASHSCOPE_API_KEY"
		}]}
	}`)

	rb, err := Read(home, "qwen-code", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 1)
	require.Equal(t, "DASHSCOPE_API_KEY", rb.Static[0].EnvVar)
	require.Equal(t, "openai", rb.Static[0].Provider)
	require.Equal(t, []string{"dashscope.aliyuncs.com"}, rb.Static[0].Hosts)
}

func TestReadKeepsTheSpelledProviderIDOfAnEnvKeyBinding(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".qwen/settings.json", `{
		"env": {"X_API_KEY": "sk-inline"},
		"modelProviders": {"open-ai": [{"baseUrl": "https://api.openai.com/v1", "envKey": "X_API_KEY"}]}
	}`)

	rb, err := Read(home, "qwen-code", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 1)
	require.Equal(t, "open-ai", rb.Static[0].Provider)
}

func TestReadNamesNoProviderForAnEnvKeyBoundUnderTwoSpellings(t *testing.T) {
	for _, order := range [][2]string{{"openai", "open-ai"}, {"a-openai", "openai"}} {
		home := t.TempDir()
		writeFile(t, home, ".qwen/settings.json", `{
			"env": {"X_API_KEY": "sk-inline"},
			"modelProviders": {
				"`+order[0]+`": [{"baseUrl": "https://api.openai.com/v1", "envKey": "X_API_KEY"}],
				"`+order[1]+`": [{"baseUrl": "https://api.openai.com/v1", "envKey": "X_API_KEY"}]
			}
		}`)

		rb, err := Read(home, "qwen-code", Manifest{})

		require.NoError(t, err)
		require.Len(t, rb.Static, 1)
		require.Empty(t, rb.Static[0].Provider)
		require.Equal(t, []string{"api.openai.com"}, rb.Static[0].Hosts)
	}
}

// TestReadLeavesATopLevelEnvKeyUnbound: a top-level env key names no
// destination itself, and a provider entry that does not name the key only
// declares that provider's endpoint. The credential must stay hostless rather
// than inherit an endpoint it was never bound to.
func TestReadLeavesATopLevelEnvKeyUnbound(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".config/opencode/opencode.jsonc", `{
		"env": {"OPENAI_API_KEY": "sk-top-level"},
		"provider": {"openai": {"options": {"baseURL": "https://api.openai.com/v1"}}}
	}`)

	rb, err := Read(home, "opencode2", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 1)
	require.Equal(t, "OPENAI_API_KEY", rb.Static[0].EnvVar)
	require.Empty(t, rb.Static[0].Hosts, "a top-level env key names no destination of its own")
}

// TestReadLeavesAConflictingEnvKeyBindingUnbound: two provider entries may name
// the same env var while declaring different endpoints. Scoping the credential
// to either would widen or narrow it beyond what the document states, so it
// stays unbound.
func TestReadLeavesAConflictingEnvKeyBindingUnbound(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".qwen/settings.json", `{
		"env": {"DASHSCOPE_API_KEY": "sk-dashscope-inline"},
		"modelProviders": {
			"openai": [{
				"id": "qwen3-coder-plus",
				"baseUrl": "https://dashscope.aliyuncs.com/compatible-mode/v1",
				"envKey": "DASHSCOPE_API_KEY"
			}],
			"other": [{
				"id": "mirror",
				"baseUrl": "https://mirror.example/v1",
				"envKey": "DASHSCOPE_API_KEY"
			}]
		}
	}`)

	rb, err := Read(home, "qwen-code", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 1)
	require.Empty(t, rb.Static[0].Hosts, "conflicting bindings must not pick one endpoint")
}

// TestReadBindsATopLevelEnvKeyWhenTwoEntriesNameTheSameEndpoints: entries that
// name one endpoint set agree on the binding, so the key is scoped to it; an
// array element that declares an endpoint but no envKey names no variable and
// adds no binding of its own.
func TestReadBindsATopLevelEnvKeyWhenTwoEntriesNameTheSameEndpoints(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".qwen/settings.json", `{
		"env": {"DASHSCOPE_API_KEY": "sk-dashscope-inline"},
		"modelProviders": {"openai": [
			{
				"id": "qwen3-coder-plus",
				"baseUrl": "https://dashscope.aliyuncs.com/compatible-mode/v1",
				"envKey": "DASHSCOPE_API_KEY"
			},
			{"id": "qwen3-max", "baseUrl": "https://dashscope.aliyuncs.com/compatible-mode/v1"},
			{
				"id": "qwen3-coder-flash",
				"baseUrl": "https://dashscope.aliyuncs.com/compatible-mode/v1",
				"envKey": "DASHSCOPE_API_KEY"
			}
		]}
	}`)

	rb, err := Read(home, "qwen-code", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 1)
	require.Equal(t, "openai", rb.Static[0].Provider)
	require.Equal(t, []string{"dashscope.aliyuncs.com"}, rb.Static[0].Hosts)
}

// TestReadBindsAnEnvKeyOnlyToTheExactName pins that the envKey is matched as
// the entry spells it: the harness reads process.env[envKey] by that exact
// string, so a padded spelling names no key of the table and binds nothing.
func TestReadBindsAnEnvKeyOnlyToTheExactName(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".qwen/settings.json", `{
		"env": {"DASHSCOPE_API_KEY": "sk-dashscope-inline"},
		"modelProviders": {"openai": [{
			"id": "qwen3-coder-plus",
			"baseUrl": "https://dashscope.aliyuncs.com/compatible-mode/v1",
			"envKey": " DASHSCOPE_API_KEY "
		}]}
	}`)

	rb, err := Read(home, "qwen-code", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 1)
	require.Equal(t, "DASHSCOPE_API_KEY", rb.Static[0].EnvVar)
	require.Empty(t, rb.Static[0].Hosts, "a padded envKey names no variable the table holds")
}

// TestReadClassifiesGrokBuildLoginStore pins grok-build's login store to
// auth.json. config.toml is not a declared read-back path (it can hold an
// inline, as-yet-unclassified key), so it contributes no config fact.
func TestReadClassifiesGrokBuildLoginStore(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".grok/config.toml", "[ui]\nscreen_mode = \"minimal\"\n")
	writeFile(t, home, ".grok/auth.json", `{"https://auth.x.ai::x":{"key":"secret"}}`)

	rb, err := Read(home, "grok-build", Manifest{})

	require.NoError(t, err)
	require.Empty(t, rb.Static)
	require.Len(t, rb.Login, 1)
	require.Equal(t, ".grok/auth.json", rb.Login[0].Source)
	require.Equal(t, "grok-build", rb.Login[0].Provider)
	require.Empty(t, rb.Login[0].Value, "a login value is never read")
	require.NotContains(t, rb.ConfigPaths, ".grok/config.toml",
		"config.toml is withheld until its inline key is classified")
}

// TestReadClassifiesPILoginInAuthJSON pins pi's login store to auth.json, where
// pi saves its keys and OAuth logins; its settings file is configuration only.
// pi keeps every provider's login in that one store, so the read-back names each
// OAuth entry's provider (its key) and reads nothing else of it; an API-key
// entry is not a login.
func TestReadClassifiesPILoginInAuthJSON(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".pi/agent/settings.json", `{"defaultProvider":"anthropic"}`)
	writeFile(
		t,
		home,
		".pi/agent/auth.json",
		`{"anthropic":{"type":"oauth","refresh":"secret"},"xai":{"type":"oauth"},"openai":{"type":"api_key","key":"secret"}}`,
	)

	rb, err := Read(home, "pi", Manifest{})

	require.NoError(t, err)
	require.Empty(t, rb.Static)
	require.Len(t, rb.Exposed, 1, "the api_key entry is an exposed key")
	var providers []string
	for _, credential := range rb.Login {
		require.Equal(t, ".pi/agent/auth.json", credential.Source)
		require.Empty(t, credential.Value, "a login value is never read")
		providers = append(providers, credential.Provider)
	}
	require.Equal(t, []string{"anthropic", "xai"}, providers)
}

// TestReadClassifiesAnObservedPIOAuthStore pins the auth.json pi 1.10.0 wrote
// for a real `/login anthropic` OAuth flow (values replaced): one entry per
// provider holding its type, refresh and access tokens, and expiry. It reads
// as one login named after the provider, with no value and no static or
// exposed key.
func TestReadClassifiesAnObservedPIOAuthStore(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".pi/agent/settings.json",
		`{"lastChangelogVersion":"1.10.0","defaultProvider":"anthropic","defaultModel":"claude-opus-5-5"}`)
	writeFile(
		t,
		home,
		".pi/agent/auth.json",
		`{"anthropic":{"type":"oauth","refresh":"REFRESH-PLACEHOLDER","access":"ACCESS-PLACEHOLDER","expires":1700000000000}}`,
	)

	rb, err := Read(home, "pi", Manifest{})

	require.NoError(t, err)
	require.Empty(t, rb.Static)
	require.Empty(t, rb.Exposed)
	require.Len(t, rb.Login, 1)
	require.Equal(t, "anthropic", rb.Login[0].Provider)
	require.Equal(t, ".pi/agent/auth.json", rb.Login[0].Source)
	require.Empty(t, rb.Login[0].Value, "a login value is never read")
	require.ElementsMatch(t, []string{".pi/agent/settings.json", ".pi/agent/auth.json"}, rb.ConfigPaths)
	require.True(t, IsCredentialStorePath(".pi/agent/auth.json"), "the managed-config write-back skips the store")
}

// TestReadNamesPIStoreWhenItsProvidersAreUnknown: an auth.json that does not
// decode still records the store's login under pi itself, so its presence is
// never lost; one that decodes with API keys only holds no login.
func TestReadNamesPIStoreWhenItsProvidersAreUnknown(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".pi/agent/auth.json", `not json`)

	rb, err := Read(home, "pi", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Login, 1)
	require.Equal(t, "pi", rb.Login[0].Provider)
}

// TestReadReportsTheKeyInAnObservedPIAPIKeyStore pins the auth.json pi 1.10.0
// wrote for `/login openrouter` with a pasted API key (value replaced): the
// provider's entry holds only its type and the key. It reads as an exposed key
// with no hosts, since the store names no endpoint, and no login or static
// credential.
func TestReadReportsTheKeyInAnObservedPIAPIKeyStore(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".pi/agent/settings.json",
		`{"lastChangelogVersion":"1.10.0","defaultProvider":"openrouter","defaultModel":"moonshotai/kimi-k2.7-code"}`)
	writeFile(t, home, ".pi/agent/auth.json", `{"openrouter":{"type":"api_key","key":"sk-or-v1-PLACEHOLDER"}}`)

	rb, err := Read(home, "pi", Manifest{})

	require.NoError(t, err)
	require.Empty(t, rb.Login)
	require.Empty(t, rb.Static)
	require.Len(t, rb.Exposed, 1)
	require.Equal(t, "OPENROUTER_API_KEY", rb.Exposed[0].EnvVar)
	require.Empty(t, rb.Exposed[0].Hosts, "the session learns the host")
}

// TestLoginStoreForMatchesExactPath pins that a pattern with no metacharacter
// matches its exact path.
func TestLoginStoreForMatchesExactPath(t *testing.T) {
	store, ok := loginStoreFor(".codex/auth.json")

	require.True(t, ok)
	require.Equal(t, "codex", store.provider)
}

// TestLoginStoreForMatchesAGlob pins that a directory store declared as a glob
// matches the files it selects, not just the literal pattern.
func TestLoginStoreForMatchesAGlob(t *testing.T) {
	store, ok := loginStoreFor(".kimi-code/credentials/a.json")

	require.True(t, ok)
	require.Equal(t, "kimi-code", store.provider)
}

// TestLoginStoreForDoesNotCrossSeparators pins that a glob's "*" never crosses a
// separator, so a nested file is not a member of the store.
func TestLoginStoreForDoesNotCrossSeparators(t *testing.T) {
	_, ok := loginStoreFor(".kimi-code/credentials/sub/a.json")

	require.False(t, ok, "* does not cross a path separator")
}

// TestLoginStoreForUnknownIsAbsent pins that a key no patterns match reports no
// store.
func TestLoginStoreForUnknownIsAbsent(t *testing.T) {
	_, ok := loginStoreFor(".nope/x")

	require.False(t, ok)
}

// TestIsCredentialStorePath is agent-independent: it reports a store path true
// whether or not the caller's agent classifies it a login. The opencode auth
// store is classified as a login for no agent, yet its path is still a
// credential store for inline-scan skipping; an ordinary config path is not.
func TestIsCredentialStorePath(t *testing.T) {
	require.True(t, IsCredentialStorePath(".local/share/opencode/auth.json"),
		"a store scoped to another agent is still a credential-store path")
	require.True(t, IsCredentialStorePath(".kimi-code/credentials/a.json"))
	require.False(t, IsCredentialStorePath(".config/opencode/opencode.jsonc"))
	require.False(t, IsCredentialStorePath(".nope/x"))
}

// TestReadClassifiesADirectoryLoginStore: a store declared as a glob records one
// login per file it selects. kimi-code declares .kimi-code/credentials/*.json,
// so both files are logins whose values are never read.
func TestReadClassifiesADirectoryLoginStore(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".kimi-code/credentials/a.json", `{"access_token":"secret-a"}`)
	writeFile(t, home, ".kimi-code/credentials/b.json", `{"access_token":"secret-b"}`)

	rb, err := Read(home, "kimi-code", Manifest{})

	require.NoError(t, err)
	require.Empty(t, rb.Static, "a login store must not yield a static credential")
	require.Len(t, rb.Login, 2)
	for _, credential := range rb.Login {
		require.Equal(t, CredentialLogin, credential.Kind)
		require.Equal(t, "kimi-code", credential.Provider)
		require.Empty(t, credential.Value, "a login value is never read")
	}
	require.Equal(
		t,
		[]string{".kimi-code/credentials/a.json", ".kimi-code/credentials/b.json"},
		rb.ConfigPaths,
		"a login store is also a config fact",
	)
}

func TestReadDoesNotClassifySharedAuthStoreAsLogin(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".local/share/opencode/auth.json", `{"openai":{"type":"api"}}`)
	rb, err := Read(home, "opencode2", Manifest{})
	require.NoError(t, err)
	require.Empty(t, rb.Login)
	require.True(t, IsCredentialStorePath(".local/share/opencode/auth.json"),
		"the path stays a credential store so inline scanning skips it")
	store, ok := loginStoreFor(".local/share/opencode/auth.json")
	require.True(t, ok)
	require.False(t, store.appliesTo("opencode2"))
	require.False(t, store.appliesTo("opencode"), "no agent classifies the shared file as a login anymore")
}

// TestReadClassifiesStaticDotenv: a declared .env file yields one static
// credential per secret-looking KEY=VALUE line, with the value extracted in
// memory only. Obvious non-secrets are not credentials.
func TestReadClassifiesStaticDotenv(t *testing.T) {
	home := t.TempDir()
	writeFile(
		t,
		home,
		".hermes/.env",
		"# comment\n\nDEBUG=true\nOPENAI_API_KEY=sk-secret\nANTHROPIC_API_KEY=other\nLOGGING=verbose\n",
	)

	rb, err := Read(home, "hermes", Manifest{})

	require.NoError(t, err)
	require.Empty(t, rb.Login)
	require.Len(t, rb.Static, 2, "only the secret-looking KEY=VALUE lines are credentials")

	openai := rb.Static[0]
	require.Equal(t, CredentialStatic, openai.Kind)
	require.Equal(t, ".hermes/.env", openai.Source)
	require.Equal(t, "openai", openai.Provider)
	require.Equal(t, "authorization", openai.Field)
	require.Equal(t, "sk-secret", openai.Value)

	anthropic := rb.Static[1]
	require.Equal(t, "anthropic", anthropic.Provider)
	require.Equal(t, "x-api-key", anthropic.Field)
	require.Equal(t, "other", anthropic.Value)
}

// TestReadStaticCredentialsIgnoreNonSecrets: a key that does not name a secret
// (DEBUG, LOG_LEVEL) is configuration, not a static credential.
func TestReadStaticCredentialsIgnoreNonSecrets(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".hermes/.env", "DEBUG=true\nLOG_LEVEL=info\n")

	rb, err := Read(home, "hermes", Manifest{})

	require.NoError(t, err)
	require.Empty(t, rb.Static)
}

// TestReadStaticCredentialsIgnoreTokenSubstringKeys: the markers match key
// *segments*, not substrings, so a token-count configuration (MAX_TOKENS) is
// not mistaken for a token credential.
func TestReadStaticCredentialsIgnoreTokenSubstringKeys(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".hermes/.env",
		"MAX_TOKENS=4096\nMAX_OUTPUT_TOKENS=8192\nNUM_TOKENS=100\n")

	rb, err := Read(home, "hermes", Manifest{})

	require.NoError(t, err)
	require.Empty(t, rb.Static, "TOKENS is a distinct segment from the TOKEN marker")
}

// TestReadStaticCredentialsMatchKeySegments: a marker that is a whole segment of
// the key still classifies the entry as a static secret.
func TestReadStaticCredentialsMatchKeySegments(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".hermes/.env", strings.Join([]string{
		"OPENAI_API_KEY=sk-a",
		"MY_TOKEN=t",
		"AWS_SECRET_ACCESS_KEY=aws",
		"DB_PASSWORD=p",
	}, "\n")+"\n")

	rb, err := Read(home, "hermes", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 4, "KEY, TOKEN, SECRET, and PASSWORD are all whole segments")
}

// TestReadListsConfigPaths: a declared config file is a fact-1 config path, not
// a credential.
func TestReadListsConfigPaths(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".config/opencode/opencode.jsonc", "{}")
	writeFile(t, home, ".config/opencode/agent/foo.jsonc", "{}")

	rb, err := Read(home, "opencode2", Manifest{})

	require.NoError(t, err)
	require.Empty(t, rb.Static)
	require.Empty(t, rb.Login)
	require.Equal(
		t,
		[]string{".config/opencode/opencode.jsonc"},
		rb.ConfigPaths,
		"the glob selects the direct children only",
	)
}

// TestReadReportsChangedAgainstBaseline: Changed is the current manifest's
// difference from the baseline.
func TestReadReportsChangedAgainstBaseline(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".config/opencode/opencode.jsonc", "a")
	baseline, err := TakeManifest(home, "opencode2")
	require.NoError(t, err)
	writeFile(t, home, ".config/opencode/opencode.jsonc", "b")

	rb, err := Read(home, "opencode2", baseline)

	require.NoError(t, err)
	require.Equal(t, []string{".config/opencode/opencode.jsonc"}, rb.Changed)
}

// TestReadMissingDeclaredPaths: a home with none of the declared paths yields
// no facts and no error.
func TestReadMissingDeclaredPaths(t *testing.T) {
	rb, err := Read(t.TempDir(), "hermes", Manifest{})

	require.NoError(t, err)
	require.Empty(t, rb.ConfigPaths)
	require.Empty(t, rb.Static)
	require.Empty(t, rb.Login)
}

// TestReadDoesNotListAProbeAsAConfigPath: a credential probe's entry carries no
// path, so it never becomes a fact-1 config path.
func TestReadDoesNotListAProbeAsAConfigPath(t *testing.T) {
	home := t.TempDir()
	writeOpenCode2DB(t, home, [2]string{"openai", `{"type":"key","key":"sk"}`})

	rb, err := Read(home, "opencode2", Manifest{})

	require.NoError(t, err)
	require.Empty(t, rb.ConfigPaths, "a probe entry is not a config path")
}

// TestReadProcessesEntriesAfterADotenv: a config file sorted after the .env is
// still listed, so the skip at the end of the dotenv branch does not stop the
// loop.
func TestReadProcessesEntriesAfterADotenv(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".hermes/.env", "OPENAI_API_KEY=sk\n")
	writeFile(t, home, ".hermes/config.yaml", "x")

	rb, err := Read(home, "hermes", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 1)
	require.Equal(t, []string{".hermes/config.yaml"}, rb.ConfigPaths,
		"a config after the dotenv is still listed")
}

// TestReadStaticCredentialsMatchHyphenSegments: a '-' separates key segments
// too, so MY-TOKEN is a whole-segment match.
func TestReadStaticCredentialsMatchHyphenSegments(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".hermes/.env", "MY-TOKEN=t\n")

	rb, err := Read(home, "hermes", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 1, "a hyphen separates key segments")
}

// TestReadStaticCredentialsSkipWhitespaceComments: a comment line indented with
// whitespace is still a comment, not a credential whose key secret looking text.
func TestReadStaticCredentialsSkipWhitespaceComments(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".hermes/.env", "  # OPENAI_API_KEY=commented\n\tOPENAI_API_KEY=real\n")

	rb, err := Read(home, "hermes", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 1)
	require.Equal(t, "real", rb.Static[0].Value)
}

// TestReadStaticCredentialsSkipLinesWithoutValue: a line without '=' is not a
// credential, even when its text looks like a secret key.
func TestReadStaticCredentialsSkipLinesWithoutValue(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".hermes/.env", "OPENAI_API_KEY\n")

	rb, err := Read(home, "hermes", Manifest{})

	require.NoError(t, err)
	require.Empty(t, rb.Static)
}

// TestReadStaticCredentialsTrimKeyWhitespace: whitespace around the key is
// trimmed before the secret-key test, so "KEY = value" is still a credential.
func TestReadStaticCredentialsTrimKeyWhitespace(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".hermes/.env", "OPENAI_API_KEY = sk-x\n")

	rb, err := Read(home, "hermes", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 1)
	require.Equal(t, "sk-x", rb.Static[0].Value)
}

// TestAppendProbeCredentialsKeepsLoginAndStatic: a login credential in a probe's
// outcomes does not stop the loop, so a later static credential is still kept.
func TestAppendProbeCredentialsKeepsLoginAndStatic(t *testing.T) {
	var rb ReadBack

	rb.appendProbeCredentials([]probeOutcome{{credentials: []Credential{
		{Kind: CredentialLogin, Provider: "github"},
		{Kind: CredentialStatic, Provider: "openai", Value: "sk"},
	}}})

	require.Len(t, rb.Login, 1)
	require.Len(t, rb.Static, 1)
}

// TestReadFillsCredentialHosts: a static credential's Hosts come from the
// endpoint the config entry naming its provider declares, normalized to a host
// (scheme, port, and path dropped). The dotenv credential and the config
// endpoint live in different files; the provider name is what ties them.
func TestReadFillsCredentialHosts(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".hermes/.env", "OPENAI_API_KEY=sk-secret\n")
	writeFile(t, home, ".hermes/config.yaml",
		"model:\n  provider: openai\n  base_url: https://api.example:8443/v1\n")

	rb, err := Read(home, "hermes", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 1)
	require.Equal(t, "openai", rb.Static[0].Provider)
	require.Equal(t, []string{"api.example"}, rb.Static[0].Hosts,
		"the endpoint host, with scheme, port, and path dropped")
}

func TestReadDotenvKeyMarksAHostlessEndpoint(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".hermes/.env", "OPENAI_API_KEY=sk-secret\n")
	writeFile(t, home, ".hermes/config.yaml",
		"model:\n  provider: openai\n  base_url: not a url\n")

	rb, err := Read(home, "hermes", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 1)
	require.Empty(t, rb.Static[0].Hosts)
	require.True(t, rb.Static[0].EndpointWithoutHost)
}

func TestReadDotenvEndpointVariableMarksHostlessKeys(t *testing.T) {
	for name, test := range map[string]struct {
		dotenv   string
		hostless bool
	}{
		"base url":                     {"OPENAI_API_KEY=sk-secret\nOPENAI_BASE_URL=https://gateway.example/v1\n", true},
		"api base":                     {"OPENAI_API_KEY=sk-secret\nOPENAI_API_BASE=https://gateway.example/v1\n", true},
		"lowercase":                    {"OPENAI_API_KEY=sk-secret\nopenai_base_url=https://gateway.example/v1\n", true},
		"commented":                    {"OPENAI_API_KEY=sk-secret\n  # OPENAI_BASE_URL=https://gateway.example/v1\n", false},
		"comment then endpoint":        {"# OPENAI_API_BASE=https://gateway.example/v1\nOPENAI_API_KEY=sk-secret\nOPENAI_BASE_URL=https://gateway.example/v1\n", true},
		"without equals":               {"OPENAI_BASE_URL\nOPENAI_API_KEY=sk-secret\n", false},
		"without equals then endpoint": {"OPENAI_API_BASE\nOPENAI_API_KEY=sk-secret\nOPENAI_BASE_URL=https://gateway.example/v1\n", true},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			writeFile(t, home, ".hermes/.env", test.dotenv)
			writeFile(t, home, ".hermes/config.yaml", "model:\n  provider: openai\n")

			rb, err := Read(home, "hermes", Manifest{})

			require.NoError(t, err)
			require.Len(t, rb.Static, 1)
			require.Empty(t, rb.Static[0].Hosts)
			require.Equal(t, test.hostless, rb.Static[0].EndpointWithoutHost)
		})
	}
}

func TestReadDotenvKeyBesideAValidEndpointIsNotMarkedHostless(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".config/opencode/.env", "OPENAI_API_KEY=sk-secret\n")
	writeFile(t, home, ".config/opencode/opencode.json",
		`{"provider":{"openai":{"options":{"baseURL":"https://api.example/v1"}}}}`)
	writeFile(t, home, ".config/opencode/opencode.jsonc",
		`{"provider":{"openai":{"options":{"baseURL":"not a url"}}}}`)

	rb, err := Read(home, "opencode2", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 1)
	require.Equal(t, []string{"api.example"}, rb.Static[0].Hosts)
	require.False(t, rb.Static[0].EndpointWithoutHost)
}

func TestReadKeepsAHostlessInlineEndpointBesideAnotherEntry(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".config/opencode/opencode.json",
		`{"provider":{"openai":{"options":{"baseURL":"https://api.example/v1"}}}}`)
	writeFile(t, home, ".config/opencode/opencode.jsonc",
		`{"provider":{"openai":{"options":{"apiKey":"sk-secret","baseURL":"not a url"}}}}`)

	rb, err := Read(home, "opencode2", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 1)
	require.Empty(t, rb.Static[0].Hosts)
	require.True(t, rb.Static[0].EndpointWithoutHost)
}

func TestInlineCredentialsInMarksAHostlessEndpoint(t *testing.T) {
	invalid := InlineCredentialsIn(".config/opencode/opencode.jsonc",
		[]byte(`{"provider":{"openai":{"options":{"apiKey":"sk-secret","baseURL":"not a url"}}}}`))
	require.Len(t, invalid, 1)
	require.Empty(t, invalid[0].Hosts)
	require.True(t, invalid[0].EndpointWithoutHost)

	noEndpoint := InlineCredentialsIn(".config/opencode/opencode.jsonc",
		[]byte(`{"provider":{"openai":{"options":{"apiKey":"sk-secret"}}}}`))
	require.Len(t, noEndpoint, 1)
	require.Empty(t, noEndpoint[0].Hosts)
	require.False(t, noEndpoint[0].EndpointWithoutHost)
}

// TestReadCredentialHostsEmptyWithoutAnEndpoint: an entry that names the
// provider but declares no endpoint yields no hosts, never a guess.
func TestReadCredentialHostsEmptyWithoutAnEndpoint(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".hermes/.env", "OPENAI_API_KEY=sk-secret\n")
	writeFile(t, home, ".hermes/config.yaml", "model:\n  provider: openai\n")

	rb, err := Read(home, "hermes", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 1)
	require.Empty(t, rb.Static[0].Hosts)
	require.False(t, rb.Static[0].EndpointWithoutHost)
}

// TestReadCredentialHostsEmptyWhenTheEndpointNamesAnotherProvider: an endpoint
// hosted by a different provider's entry is not the credential's endpoint, so
// it yields no hosts rather than a mismatched attribution.
func TestReadCredentialHostsEmptyWhenTheEndpointNamesAnotherProvider(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".hermes/.env", "OPENAI_API_KEY=sk-secret\n")
	writeFile(t, home, ".hermes/config.yaml",
		"model:\n  provider: anthropic\n  base_url: https://api.anthropic.example/v1\n")

	rb, err := Read(home, "hermes", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 1)
	require.Empty(t, rb.Static[0].Hosts)
}

// TestReadFillsCredentialHostsFromAProvidersEntry: opencode's nested shape
// (`provider.<id>.options.baseURL`) ties the endpoint to the provider by the
// map key, so the credential found in its SQLite probe gains that host.
func TestReadFillsCredentialHostsFromAProvidersEntry(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".config/opencode/opencode.jsonc",
		`{"provider":{"openai":{"options":{"baseURL":"https://api.example/v1"}}}}`)
	writeOpenCode2DB(t, home, [2]string{"openai", `{"type":"key","key":"sk"}`})

	rb, err := Read(home, "opencode2", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 1)
	require.Equal(t, []string{"api.example"}, rb.Static[0].Hosts)
}

// TestReadCredentialHostsIgnoreUnparsableAndEndpointlessConfigs: a config the
// read cannot parse, or whose endpoint value is not an absolute URL, never
// aborts the read and never invents a host.
func TestReadCredentialHostsIgnoreUnparsableAndEndpointlessConfigs(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".hermes/.env", "OPENAI_API_KEY=sk-secret\n")
	writeFile(t, home, ".hermes/config.yaml", "model: {provider: openai, base_url: not a url\n")

	rb, err := Read(home, "hermes", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 1)
	require.Empty(t, rb.Static[0].Hosts)
}

// TestReadLoginCredentialsHaveNoHosts: a login credential is recorded, never
// read or attributed, so its Hosts stay empty.
func TestReadLoginCredentialsHaveNoHosts(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".codex/auth.json", `{"tokens":{"access_token":"super-secret"}}`)

	rb, err := Read(home, "codex", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Login, 1)
	require.Empty(t, rb.Login[0].Hosts)
}

// TestReadCredentialHostsIgnoreNonProviderEndpoints: an endpoint that sits in
// an entry the config does not present as a provider container (an MCP server's
// "url") must not be attributed to a provider of the same name; an unrecognised
// shape yields no host, never a guess.
func TestReadCredentialHostsIgnoreNonProviderEndpoints(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".config/opencode/opencode.jsonc",
		`{"mcp":{"openai":{"type":"remote","url":"https://mcp.example/sse"}}}`)
	writeOpenCode2DB(t, home, [2]string{"openai", `{"type":"key","key":"sk"}`})

	rb, err := Read(home, "opencode2", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 1)
	require.Empty(t, rb.Static[0].Hosts,
		"an MCP server's url is not the provider's endpoint")
}

// TestReadCredentialHostsIgnoreNamedNonProviderEndpoints: a node that carries a
// name/id field and an endpoint is only a provider entry when it sits in a
// provider container; a tool or agent entry that also names a url is not.
func TestReadCredentialHostsIgnoreNamedNonProviderEndpoints(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".config/opencode/opencode.jsonc",
		`{"agent":{"openai":{"name":"openai","url":"https://agent.example/x"}}}`)
	writeOpenCode2DB(t, home, [2]string{"openai", `{"type":"key","key":"sk"}`})

	rb, err := Read(home, "opencode2", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 1)
	require.Empty(t, rb.Static[0].Hosts,
		"a non-provider entry's url is not the provider's endpoint")
}

// TestReadCappedFileRejectsUnreadableAndMissing: a path that cannot be opened,
// or whose contents cannot be read (a directory), is refused.
func TestReadCappedFileRejectsUnreadableAndMissing(t *testing.T) {
	data, ok := ReadCappedFile(filepath.Join(t.TempDir(), "missing"), 16)
	require.False(t, ok, "a missing file is refused")
	require.Nil(t, data)

	data, ok = ReadCappedFile(t.TempDir(), 16)
	require.False(t, ok, "a directory is refused")
	require.Nil(t, data)
}

// TestReadCappedFileBoundary pins the cap exactly: a file at the cap is read
// whole, one byte more is refused.
func TestReadCappedFileBoundary(t *testing.T) {
	dir := t.TempDir()
	atCap := filepath.Join(dir, "at-cap")
	require.NoError(t, os.WriteFile(atCap, bytes.Repeat([]byte("a"), 16), 0o600))
	overCap := filepath.Join(dir, "over-cap")
	require.NoError(t, os.WriteFile(overCap, bytes.Repeat([]byte("a"), 17), 0o600))

	data, ok := ReadCappedFile(atCap, 16)
	require.True(t, ok)
	require.Len(t, data, 16, "a file exactly at the cap is read whole")

	_, ok = ReadCappedFile(overCap, 16)
	require.False(t, ok, "a file over the cap is refused")
}

// TestConfigProviderEndpointsSkipsEntriesItCannotRead: an entry with an unknown
// extension, no hash (an opaque over-cap file), or content that cannot be read
// contributes no endpoint: an unrecognised shape yields no host, never a guess.
func TestConfigProviderEndpointsSkipsEntriesItCannotRead(t *testing.T) {
	home := t.TempDir()
	manifest := Manifest{Entries: []ManifestEntry{
		{Key: ".hermes/notes.txt", Size: 1, Hash: "abc"},   // unknown extension
		{Key: ".hermes/config.yaml", Size: 1, Hash: "abc"}, // known extension but the file is absent
		{Key: ".hermes/opaque.yaml", Size: 1, Hash: ""},    // opaque (over-cap) entry
		{Key: ".hermes:probe", Hash: "abc"},                // a probe entry
		{Key: ".hermes/.env", Size: 1, Hash: "abc"},        // the dotenv carries no endpoint
	}}

	endpointsByProvider := configProviderEndpoints(home, manifest)

	require.Empty(t, endpointsByProvider)
}

func TestConfigProviderEndpointsRecordsAHostlessEndpoint(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".hermes/config.yaml",
		"model:\n  provider: openai\n  base_url: not a url\n")

	endpoints := configProviderEndpoints(home, Manifest{Entries: []ManifestEntry{
		configEntry(".hermes/config.yaml"),
	}})

	require.Len(t, endpoints, 1)
	require.Empty(t, endpoints["openai"].hosts)
	require.True(t, endpoints["openai"].endpointWithoutHost)
}

func TestConfigProviderEndpointsSkipsAnEntryWithoutAnEndpoint(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".hermes/config.yaml", "model:\n  provider: openai\n")

	endpoints := configProviderEndpoints(home, Manifest{Entries: []ManifestEntry{
		configEntry(".hermes/config.yaml"),
	}})

	require.Empty(t, endpoints)
}

func TestEntryHasEndpointChecksTheEntryAndItsOptions(t *testing.T) {
	for name, test := range map[string]struct {
		entry map[string]any
		want  bool
	}{
		"direct endpoint":          {map[string]any{"baseURL": "https://api.example"}, true},
		"options endpoint":         {map[string]any{"options": map[string]any{"base_url": "not a url"}}, true},
		"settings endpoint":        {map[string]any{"settings": map[string]any{"url": 123}}, true},
		"options without endpoint": {map[string]any{"options": map[string]any{"timeout": 1}}, false},
		"options not an object":    {map[string]any{"options": "x"}, false},
		"no endpoint":              {map[string]any{"name": "x"}, false},
	} {
		require.Equal(t, test.want, entryHasEndpoint(test.entry), name)
	}
}

// TestCollectProviderEndpointsWalksSequences: an endpoint declared inside a
// sequence node is still found, so a provider entry expressed as a list item
// yields its host.
func TestCollectProviderEndpointsWalksSequences(t *testing.T) {
	endpointsByProvider := map[string]providerEndpoints{}

	collectProviderEndpoints(
		[]any{map[string]any{"provider": "openai", "base_url": "https://api.example/v1"}},
		endpointsByProvider,
	)

	require.Equal(t, []string{"api.example"}, endpointsByProvider["openai"].hosts)
}

// TestEndpointHostsIgnoresNonStringValues: an endpoint key whose value is not a
// string contributes nothing rather than a guessed host.
func TestEndpointHostsIgnoresNonStringValues(t *testing.T) {
	require.Empty(t, endpointHosts(map[string]any{"url": 123}))
}

// TestEndpointHostRejectsNonURLAndHostlessValues: a value that is not an
// absolute URL with a host normalizes to the empty host.
func TestEndpointHostRejectsNonURLAndHostlessValues(t *testing.T) {
	require.Empty(t, endpointHost("not a url"))
	require.Empty(t, endpointHost("http://[::1"))
}

// A host that is a pattern would scope a secret to every host it matches, so it
// normalizes to the empty host like any other value that names no host.
func TestEndpointHostRejectsAPatternHost(t *testing.T) {
	for _, raw := range []string{"https://*/v1", "https://*.com/v1", "https://a*.example.com/v1"} {
		require.Empty(t, endpointHost(raw), raw)
	}
	require.Equal(t, "api.example.com", endpointHost("https://api.example.com:8443/v1"))
	require.Equal(t, "2001:db8::1", endpointHost("https://[2001:db8::1]/v1"))
}

// TestReadStaticCredentialCarriesDotenvKeyAsEnvVar: the dotenv key is the
// configured secret's env-var name, carried on the credential so a learn-mode
// finding can scope the secret write to the variable it replaces.
func TestReadStaticCredentialCarriesDotenvKeyAsEnvVar(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".hermes/.env", "OPENAI_API_KEY=sk-secret\n")

	rb, err := Read(home, "hermes", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 1)
	require.Equal(t, "OPENAI_API_KEY", rb.Static[0].EnvVar)
}

// TestReadLoginCredentialHasNoEnvVar: the env-var name is a static-secret fact;
// a login credential, whose value is never read, carries none.
func TestReadLoginCredentialHasNoEnvVar(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".codex/auth.json", `{"tokens":{"access_token":"super-secret"}}`)

	rb, err := Read(home, "codex", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Login, 1)
	require.Empty(t, rb.Login[0].EnvVar)
}

// TestDerivedEnvVarName pins the env-var name an inline credential is scoped by
// when its entry names none: the provider id uppercased, non-alphanumerics
// folded to '_', with an _API_KEY suffix.
func TestDerivedEnvVarName(t *testing.T) {
	require.Equal(t, "MOONSHOT_API_KEY", DerivedEnvVarName("moonshot"))
	require.Equal(t, "KIMI_API_KEY", DerivedEnvVarName("kimi"))
	require.Equal(t, "OH_MY_PI_API_KEY", DerivedEnvVarName("oh-my-pi"))
}

// TestReadClassifiesInlineConfigSecret: a credential key inline in a provider
// entry of a declared config file is a static secret, with provider, host, and
// env-var name taken from that entry.
func TestReadClassifiesInlineConfigSecret(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".hermes/config.yaml",
		"model:\n  provider: moonshot\n  api_key: sk-inline\n  base_url: https://api.moonshot.example/v1\n")

	rb, err := Read(home, "hermes", Manifest{})

	require.NoError(t, err)
	require.Empty(t, rb.Login)
	require.Len(t, rb.Static, 1)
	credential := rb.Static[0]
	require.Equal(t, CredentialStatic, credential.Kind)
	require.Equal(t, ".hermes/config.yaml", credential.Source)
	require.Equal(t, "moonshot", credential.Provider)
	require.Equal(t, "MOONSHOT_API_KEY", credential.EnvVar)
	require.Equal(t, []string{"api.moonshot.example"}, credential.Hosts)
	require.Equal(t, "sk-inline", credential.Value)
	require.Empty(t, credential.Field, "the harness owns the header")
}

// TestReadInlineSecretTakesHostFromItsEntry: the credential's Hosts come from
// its own entry's endpoint, normalized to a host.
func TestReadInlineSecretTakesHostFromItsEntry(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".hermes/config.yaml",
		"model:\n  provider: moonshot\n  api_key: sk-inline\n  base_url: https://api.moonshot.example:8443/v1\n")

	rb, err := Read(home, "hermes", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 1)
	require.Equal(t, []string{"api.moonshot.example"}, rb.Static[0].Hosts,
		"the entry's endpoint host, with scheme, port, and path dropped")
}

// TestReadInlineSecretDerivesEnvVarName: a bare api_key with no declared
// env-var name is scoped by <PROVIDER>_API_KEY, derived from the entry.
func TestReadInlineSecretDerivesEnvVarName(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".hermes/config.yaml",
		"model:\n  provider: kimi\n  api_key: sk-inline\n")

	rb, err := Read(home, "hermes", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 1)
	require.Equal(t, "KIMI_API_KEY", rb.Static[0].EnvVar)
}

// TestReadInlineSecretUsesDeclaredEnvVarName: a secret-looking key in the
// entry's env sub-table names its own env var, which wins over the derived one.
func TestReadInlineSecretUsesDeclaredEnvVarName(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".kimi-code/config.toml", strings.Join([]string{
		"[providers.x]",
		`base_url = "https://api.x.example/v1"`,
		"",
		"[providers.x.env]",
		`KIMI_API_KEY = "sk-declared"`,
		`REGION = "us"`,
		"",
	}, "\n"))

	rb, err := Read(home, "kimi-code", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 1, "only the secret-looking env key is a credential")
	require.Equal(t, "KIMI_API_KEY", rb.Static[0].EnvVar, "the declared name wins over X_API_KEY")
	require.Equal(t, "sk-declared", rb.Static[0].Value)
}

// TestReadInlineSecretSkipsPlaceholderValue: a ${...} reference is not a
// literal secret, so it yields no credential.
func TestReadInlineSecretSkipsPlaceholderValue(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".hermes/config.yaml",
		"model:\n  provider: moonshot\n  api_key: \"${MOONSHOT_API_KEY}\"\n")

	rb, err := Read(home, "hermes", Manifest{})

	require.NoError(t, err)
	require.Empty(t, rb.Static)
}

// TestReadInlineSecretSkipsApiKeyEnvOnly: an entry that names its key
// indirectly (api_key_env) holds no literal secret.
func TestReadInlineSecretSkipsApiKeyEnvOnly(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".hermes/config.yaml",
		"model:\n  provider: moonshot\n  api_key_env: MOONSHOT_API_KEY\n")

	rb, err := Read(home, "hermes", Manifest{})

	require.NoError(t, err)
	require.Empty(t, rb.Static)
}

// TestReadInlineSecretSkipsNonStringValue: a numeric token setting is a count,
// not a literal secret.
func TestReadInlineSecretSkipsNonStringValue(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".hermes/config.yaml",
		"model:\n  provider: moonshot\n  token: 4096\n")

	rb, err := Read(home, "hermes", Manifest{})

	require.NoError(t, err)
	require.Empty(t, rb.Static)
}

// TestReadInlineSecretSkipsReferenceValues: a value that is a reference rather
// than a literal secret yields no credential — a ${...} placeholder, a
// leading-! command reference, or a bare environment-variable identifier the
// read-back cannot tell apart from a bound variable name.
func TestReadInlineSecretSkipsReferenceValues(t *testing.T) {
	cases := []struct {
		name  string
		value string
	}{
		{"placeholder", "${MOONSHOT_API_KEY}"},
		{"command reference", "!op read op://vault/openai/key"},
		{"bare env-var identifier", "COPILOT_GITHUB_TOKEN"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			writeFile(t, home, ".hermes/config.yaml",
				fmt.Sprintf("model:\n  provider: moonshot\n  api_key: %q\n", tc.value))

			rb, err := Read(home, "hermes", Manifest{})

			require.NoError(t, err)
			require.Empty(t, rb.Static, "%q is a reference, not a secret", tc.value)
		})
	}
}

// TestReadInlineSecretKeepsALiteralValue: a normal key value is not an
// environment-variable identifier and stays a credential.
func TestReadInlineSecretKeepsALiteralValue(t *testing.T) {
	for _, value := range []string{"sk-abcd1234", "abc.def/xyz="} {
		home := t.TempDir()
		writeFile(t, home, ".hermes/config.yaml",
			fmt.Sprintf("model:\n  provider: moonshot\n  api_key: %q\n", value))

		rb, err := Read(home, "hermes", Manifest{})

		require.NoError(t, err)
		require.Len(t, rb.Static, 1, "%q is a literal secret", value)
		require.Equal(t, value, rb.Static[0].Value)
	}
}

// TestReadInlineSecretOrderIsDeterministic: two provider entries yield their
// credentials in a stable, sorted-by-key order across repeated reads, not in
// map iteration order.
func TestReadInlineSecretOrderIsDeterministic(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".config/opencode/opencode.jsonc",
		`{"provider":{"beta":{"apiKey":"sk-beta"},"alpha":{"apiKey":"sk-alpha"}}}`)

	for range 5 {
		rb, err := Read(home, "opencode2", Manifest{})

		require.NoError(t, err)
		require.Len(t, rb.Static, 2)
		require.Equal(t, "alpha", rb.Static[0].Provider)
		require.Equal(t, "beta", rb.Static[1].Provider)
	}
}

// TestReadInlineSecretDerivesEnvVarFromRawProvider: the derived env-var name
// keeps the raw provider token's word boundaries, so github-copilot yields
// GITHUB_COPILOT_API_KEY, and Credential.Provider keeps the ID as spelled.
func TestReadInlineSecretDerivesEnvVarFromRawProvider(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".config/opencode/opencode.jsonc",
		`{"provider":{"github-copilot":{"apiKey":"sk-inline"}}}`)

	rb, err := Read(home, "opencode2", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 1)
	require.Equal(t, "github-copilot", rb.Static[0].Provider)
	require.Equal(t, "GITHUB_COPILOT_API_KEY", rb.Static[0].EnvVar,
		"the derived name keeps the raw token's word boundaries")
}

func TestReadKeepsTheSpelledProviderID(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".config/opencode/opencode.jsonc",
		`{"provider":{"open-ai":{"options":{"apiKey":"sk-inline"}}}}`)

	rb, err := Read(home, "opencode2", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 1)
	require.Equal(t, "open-ai", rb.Static[0].Provider)
}

// TestReadClassifiesInlineSecretFromProviderOptions: opencode keeps a provider's
// credential in its nested "options" object (beside the baseURL the endpoint walk
// already reads), so the read-back classifies that key too.
func TestReadClassifiesInlineSecretFromProviderOptions(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".config/opencode/opencode.jsonc",
		`{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://api.example/v1"}}}}`)

	rb, err := Read(home, "opencode2", Manifest{})

	require.NoError(t, err)
	require.Empty(t, rb.Login)
	require.Len(t, rb.Static, 1)
	credential := rb.Static[0]
	require.Equal(t, CredentialStatic, credential.Kind)
	require.Equal(t, "openai", credential.Provider)
	require.Equal(t, "OPENAI_API_KEY", credential.EnvVar)
	require.Equal(t, []string{"api.example"}, credential.Hosts)
	require.Equal(t, "sk-inline", credential.Value)
}

// TestReadClassifiesInlineSecretFromJSON: the acceptance names JSON alongside
// TOML and YAML; a JSON/JSONC config with an inline provider key is classified.
func TestReadClassifiesInlineSecretFromJSON(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".config/opencode/opencode.jsonc",
		`{"provider":{"openai":{"api_key":"sk-json-inline"}}}`)

	rb, err := Read(home, "opencode2", Manifest{})

	require.NoError(t, err)
	require.Empty(t, rb.Login)
	require.Len(t, rb.Static, 1)
	credential := rb.Static[0]
	require.Equal(t, CredentialStatic, credential.Kind)
	require.Equal(t, ".config/opencode/opencode.jsonc", credential.Source)
	require.Equal(t, "openai", credential.Provider)
	require.Equal(t, "OPENAI_API_KEY", credential.EnvVar)
	require.Equal(t, "sk-json-inline", credential.Value)
}

// TestReadInlineSecretSkipsAProvidersModelCatalog: a provider's own "models"
// map is a model catalog, not provider-keyed entries, so a credential at that
// depth is not classified. opencode's provider.<id>.models.<model> shape would
// otherwise read gpt-4o as a provider and derive GPT_4O_API_KEY.
func TestReadInlineSecretSkipsAProvidersModelCatalog(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".config/opencode/opencode.jsonc", `{"provider":{"openai":{
		"options":{"apiKey":"sk-provider","baseURL":"https://api.openai.com/v1"},
		"models":{"gpt-4o":{"options":{"apiKey":"sk-per-model","baseURL":"https://gateway.example/v1"}}}
	}}}`)

	rb, err := Read(home, "opencode2", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 1, "only the provider entry is a credential")
	credential := rb.Static[0]
	require.Equal(t, "OPENAI_API_KEY", credential.EnvVar)
	require.Equal(t, "openai", credential.Provider)
	require.Equal(t, []string{"api.openai.com"}, credential.Hosts)
	require.Equal(t, "sk-provider", credential.Value)
	for _, c := range rb.Static {
		require.NotEqual(t, "GPT_4O_API_KEY", c.EnvVar, "a model id is not a provider")
		require.NotEqual(t, "gpt4o", c.Provider)
	}
}

// TestReadInlineSecretReadsTheModelsProvidersWrapper: the documented
// models.providers.<id> wrapper is a provider container, so its entry is still
// classified with its own endpoint host and inline key.
func TestReadInlineSecretReadsTheModelsProvidersWrapper(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".config/opencode/opencode.jsonc",
		`{"models":{"providers":{"openai":{"options":{"apiKey":"sk-wrapper","baseURL":"https://api.openai.com/v1"}}}}}`)

	rb, err := Read(home, "opencode2", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 1)
	credential := rb.Static[0]
	require.Equal(t, "openai", credential.Provider)
	require.Equal(t, "OPENAI_API_KEY", credential.EnvVar)
	require.Equal(t, []string{"api.openai.com"}, credential.Hosts,
		"the wrapper entry's own endpoint is attributed")
	require.Equal(t, "sk-wrapper", credential.Value, "an inline key in the wrapper entry is found")
}

// TestReadInlineSecretSkipsATopLevelModelCatalogEntry: a models catalog is not
// provider-keyed even when a catalog entry carries an explicit provider field
// and a credential key; the catalog rule covers the entry regardless.
func TestReadInlineSecretSkipsATopLevelModelCatalogEntry(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".config/opencode/opencode.jsonc",
		`{"models":{"gpt-4o":{"provider":"openai","key":"sk-model"}}}`)

	rb, err := Read(home, "opencode2", Manifest{})

	require.NoError(t, err)
	require.Empty(t, rb.Static, "a models catalog's entries are not provider entries")
}

// TestReadInlineSecretSkipsAnEmptyNormalizedProvider: a provider name that
// normalizes to empty (e.g. "___") names no provider, so no credential is
// reported with an empty Provider and a bogus derived env-var name.
func TestReadInlineSecretSkipsAnEmptyNormalizedProvider(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".hermes/config.yaml",
		"model:\n  provider: ___\n  api_key: sk-inline\n")

	rb, err := Read(home, "hermes", Manifest{})

	require.NoError(t, err)
	require.Empty(t, rb.Static, "a provider that normalizes to empty names no provider")
}

// TestConfigInlineCredentialsSkipsAnOpaqueEntry: an opaque (over-cap) entry has
// no content hash and is skipped before the reader opens it.
func TestConfigInlineCredentialsSkipsAnOpaqueEntry(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".hermes/config.yaml",
		"model:\n  provider: moonshot\n  api_key: sk-inline\n")

	credentials := configInlineCredentials(home, Manifest{Entries: []ManifestEntry{
		{Key: ".hermes/config.yaml", Size: 1, Hash: ""},
	}})

	require.Empty(t, credentials, "an opaque entry carries no credential")
}

// TestReadInlineSecretSkipsALoginStore: a declared login store is excluded
// from the inline walk, so a token it holds is a login, never a static secret.
func TestReadInlineSecretSkipsALoginStore(t *testing.T) {
	home := t.TempDir()
	// The store is shaped with a provider entry so the inline walk would
	// consider its token: the login-store skip is what keeps it a login.
	writeFile(t, home, ".codex/auth.json", `{"provider":"codex","token":"super-secret"}`)

	rb, err := Read(home, "codex", Manifest{})

	require.NoError(t, err)
	require.Empty(t, rb.Static, "a login store must not yield a static credential")
	require.Len(t, rb.Login, 1)
	require.Equal(t, "codex", rb.Login[0].Provider)
}

// TestReadInlineSecretKeepsDotenvHostFill: a dotenv credential, whose file
// names no host, still gets its host from the configured endpoint fill.
func TestReadInlineSecretKeepsDotenvHostFill(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".hermes/.env", "OPENAI_API_KEY=sk-secret\n")
	writeFile(t, home, ".hermes/config.yaml",
		"model:\n  provider: openai\n  base_url: https://api.example/v1\n")

	rb, err := Read(home, "hermes", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 1)
	require.Equal(t, "openai", rb.Static[0].Provider)
	require.Equal(t, []string{"api.example"}, rb.Static[0].Hosts)
}

// TestReadInlineSecretKeepsItsOwnEntryHost: when a second entry names the same
// provider with a different endpoint, the inline credential keeps its own
// entry's host, not the provider-keyed union the fill would otherwise apply.
func TestReadInlineSecretKeepsItsOwnEntryHost(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".hermes/config.yaml", strings.Join([]string{
		"model:",
		"  provider: openai",
		"  api_key: sk-inline",
		"  base_url: https://own.example/v1",
		"fallback:",
		"  provider: openai",
		"  base_url: https://other.example/v1",
		"",
	}, "\n"))

	rb, err := Read(home, "hermes", Manifest{})

	require.NoError(t, err)
	require.Len(t, rb.Static, 1)
	require.Equal(t, []string{"own.example"}, rb.Static[0].Hosts,
		"the credential's own entry host, not the provider-keyed union")
}

// TestInlineCredentialsInClassifiesAProviderKey pins the exported entry point
// the config harden finder reuses: a provider entry's inline key is classified
// with the entry's own host and derived env-var name, and an unknown format
// yields nothing.
func TestInlineCredentialsInClassifiesAProviderKey(t *testing.T) {
	credentials := InlineCredentialsIn(
		"opencode.jsonc",
		[]byte(`{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://api.openai.com/v1"}}}}`),
	)

	require.Len(t, credentials, 1)
	require.Equal(t, "openai", credentials[0].Provider)
	require.Equal(t, "OPENAI_API_KEY", credentials[0].EnvVar)
	require.Equal(t, []string{"api.openai.com"}, credentials[0].Hosts)
	require.Equal(t, "sk-inline", credentials[0].Value)

	require.Empty(t, InlineCredentialsIn("notes.txt", []byte("provider: openai\napi_key: sk\n")))
}

// TestSkipsInlineCredentialsMatchesLoginStoresByPathTail pins the shared
// exclusion the read-back and the config finder both consult: the dotenv and a
// login store are skipped, and a login store is recognized whether it is spelled
// home-relative (.codex/auth.json) or reached under a launcher config scope
// (.../codex/auth.json).
func TestSkipsInlineCredentialsMatchesLoginStoresByPathTail(t *testing.T) {
	skipped := []string{
		".codex/auth.json",
		"/scope/projectconfig/codex/auth.json",
		".claude/.credentials.json",
		"/x/.claude/.credentials.json",
		".claude/settings.json",
		"/x/claude/settings.json",
		".pi/agent/auth.json",
		"/x/kimi-code/credentials/foo.json",
		"/x/opencode/.env",
	}
	for _, path := range skipped {
		require.Truef(t, SkipsInlineCredentials(path), "%q is skipped from the inline walk", path)
	}

	kept := []string{
		"/x/opencode/opencode.jsonc",
		"/x/codex/config.toml",
		"/x/myclaude/settings.json",
		"/x/opencode/auth.json",
	}
	for _, path := range kept {
		require.Falsef(t, SkipsInlineCredentials(path), "%q is walked for inline credentials", path)
	}
}

// TestConfigInlineCredentialsSkipsAnUnknownExtension: only a config format the
// decoder knows is walked, so an unrecognised file yields no credential.
func TestConfigInlineCredentialsSkipsAnUnknownExtension(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".hermes/notes.txt", "provider: moonshot\napi_key: sk\n")

	credentials := configInlineCredentials(home, Manifest{Entries: []ManifestEntry{
		{Key: ".hermes/notes.txt", Size: 1, Hash: "abc"},
	}})

	require.Empty(t, credentials)
}

// configEntry is a readable provider entry that declares an endpoint host.
func configEntry(key string) ManifestEntry {
	return ManifestEntry{Key: key, Size: 1, ModTime: time.Now(), Hash: "abc"}
}

// TestConfigProviderEndpointsFiltersProbeAndOpaqueEntries pins that a probe
// entry and an opaque (hashless) entry contribute no endpoint even when a
// readable provider config stands behind them: only a real, hashed config file
// is considered.
func TestConfigProviderEndpointsFiltersProbeAndOpaqueEntries(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".hermes/config.yaml", "model:\n  provider: openai\n  base_url: https://api.example/v1\n")

	probe := Manifest{Entries: []ManifestEntry{{Key: ".hermes/config.yaml", Hash: "abc"}}}
	require.Empty(t, configProviderEndpoints(home, probe), "a probe entry is not a config file")

	opaque := Manifest{Entries: []ManifestEntry{{Key: ".hermes/config.yaml", Size: 1, Hash: ""}}}
	require.Empty(t, configProviderEndpoints(home, opaque), "an opaque entry carries no endpoint")
}

// TestConfigProviderEndpointsProcessesEntriesAfterSkippedOnes pins that an entry
// skipped for an unknown extension, an undecodable file, or a parse error does
// not stop the scan: a later readable provider config still supplies its host.
// The undecodable file is crafted to leave a partial, host-bearing map behind
// its error, so the parse error must discard it rather than trusting it.
func TestConfigProviderEndpointsProcessesEntriesAfterSkippedOnes(t *testing.T) {
	home := t.TempDir()
	// The error is a sibling of the provider entry, so the decoder leaves the
	// provider entry populated in the partial map its error returns.
	writeFile(t, home, ".hermes/broken.yaml",
		"model:\n  provider: openai\n  base_url: https://leak.example\nbad: !!int notanint\n")
	writeFile(t, home, ".hermes/notes.txt", "provider: openai\nbase_url: https://notes.example\n")
	writeFile(t, home, ".hermes/config.yaml", "model:\n  provider: openai\n  base_url: https://api.example/v1\n")

	manifest := Manifest{Entries: []ManifestEntry{
		// A probe entry first: skipping it must not stop the scan.
		{Key: ".hermes:probe", Hash: "abc"},
		configEntry(".hermes/broken.yaml"),
		configEntry(".hermes/notes.txt"),
		configEntry(".hermes/config.yaml"),
	}}

	endpointsByProvider := configProviderEndpoints(home, manifest)

	require.Equal(t, []string{"api.example"}, endpointsByProvider["openai"].hosts)
	require.Len(t, endpointsByProvider, 1, "only the readable, parseable provider config contributes")
}

// TestConfigProviderEndpointsCompactsEveryProvider pins that every provider's
// hosts are sorted and de-duplicated, so adding an endpoint in another config
// file does not leave an unsorted or duplicated host list.
func TestConfigProviderEndpointsCompactsEveryProvider(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".hermes/config.yaml", strings.Join([]string{
		"first:",
		"  provider: openai",
		"  base_url: https://b.example",
		"second:",
		"  provider: openai",
		"  base_url: https://b.example",
		"third:",
		"  provider: openai",
		"  base_url: https://a.example",
		"fourth:",
		"  provider: anthropic",
		"  base_url: https://d.example",
		"fifth:",
		"  provider: anthropic",
		"  base_url: https://c.example",
		"",
	}, "\n"))

	endpointsByProvider := configProviderEndpoints(
		home, Manifest{Entries: []ManifestEntry{configEntry(".hermes/config.yaml")}},
	)

	require.Equal(t, []string{"a.example", "b.example"}, endpointsByProvider["openai"].hosts)
	require.False(t, endpointsByProvider["openai"].endpointWithoutHost)
	require.Equal(t, []string{"c.example", "d.example"}, endpointsByProvider["anthropic"].hosts)
}

// TestProviderNamedByEntryNeedsAProvider pins that only an explicit non-empty
// provider field or a container key names a provider; an empty field, a
// providerless entry, or a name that normalizes to empty names none. The token
// is returned verbatim; callers normalize it for the endpoint-map and credential
// keys.
func TestProviderNamedByEntryNeedsAProvider(t *testing.T) {
	provider, ok := providerNamedByEntry(map[string]any{"url": "https://x.example"}, "")
	require.False(t, ok, "a providerless entry names no provider")
	require.Empty(t, provider)

	provider, ok = providerNamedByEntry(map[string]any{"provider": ""}, "")
	require.False(t, ok, "an empty provider field names no provider")
	require.Empty(t, provider)

	provider, ok = providerNamedByEntry(map[string]any{"provider": "OpenAI"}, "")
	require.True(t, ok)
	require.Equal(t, "OpenAI", provider, "the raw token is returned")

	provider, ok = providerNamedByEntry(map[string]any{}, "OpenAI")
	require.True(t, ok, "a provider-container key names the provider")
	require.Equal(t, "OpenAI", provider)

	provider, ok = providerNamedByEntry(map[string]any{"provider": "___"}, "")
	require.False(t, ok, "a name that normalizes to empty names no provider")
	require.Empty(t, provider)

	provider, ok = providerNamedByEntry(map[string]any{}, "___")
	require.False(t, ok, "a container key that normalizes to empty names no provider")
	require.Empty(t, provider)
}

// TestEndpointHostsIgnoresNonEndpointKeys pins that only a value under an
// endpoint key yields a host: a URL under an unrelated key is not an endpoint.
func TestEndpointHostsIgnoresNonEndpointKeys(t *testing.T) {
	require.Empty(t, endpointHosts(map[string]any{"name": "https://not-an-endpoint.example"}))
	require.Equal(t, []string{"api.example"}, endpointHosts(map[string]any{"url": "https://api.example"}))
}

// TestIsEndpointKeyMatchesEndpointNames pins the endpoint-key vocabulary.
func TestIsEndpointKeyMatchesEndpointNames(t *testing.T) {
	require.True(t, isEndpointKey("baseURL"))
	require.True(t, isEndpointKey("endpoint"))
	require.True(t, isEndpointKey("url"))
	require.False(t, isEndpointKey("name"), "a non-endpoint key is not an endpoint")
	require.False(t, isEndpointKey(""), "an empty key is not an endpoint")
}

// TestIsProviderContainerRecognizesOnlyProviderKeys pins the container
// vocabulary; a non-provider key is not a container.
func TestIsProviderContainerRecognizesOnlyProviderKeys(t *testing.T) {
	require.True(t, isProviderContainer("provider"))
	require.True(t, isProviderContainer("Providers"))
	require.False(t, isProviderContainer("mcp"))
	require.False(t, isProviderContainer(""))
}

// TestIsModelCatalog pins the catalog predicate: a "models" key is a catalog
// unless its value is the documented models.providers wrapper, and a non-models
// key is never a catalog.
func TestIsModelCatalog(t *testing.T) {
	require.True(t, isModelCatalog("models", map[string]any{"gpt-4o": map[string]any{}}))
	require.True(t, isModelCatalog("Models", map[string]any{}), "the key is normalized")
	require.True(t, isModelCatalog("models", []any{"gpt-4o"}), "a non-map value is a catalog")
	require.False(t, isModelCatalog("models", map[string]any{"providers": map[string]any{}}),
		"the models.providers wrapper is a provider container")
	require.False(t, isModelCatalog("provider", map[string]any{"gpt-4o": map[string]any{}}),
		"a non-models key is never a catalog")
}

// TestInlineCredentialsInIgnoresAnUndecodableDocument pins that a document in a
// known format that does not decode yields nothing, never a guess.
func TestInlineCredentialsInIgnoresAnUndecodableDocument(t *testing.T) {
	require.Empty(t, InlineCredentialsIn("config.json", []byte("{not json")))
}

// TestConfigInlineCredentialsSkipsAProbeEntry pins that an entry carrying no
// size and no mtime is a credential probe, not a file, so it is never read as
// one even when its key names a readable provider config.
func TestConfigInlineCredentialsSkipsAProbeEntry(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, "scope/opencode.jsonc",
		`{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://api.openai.com/v1"}}}}`)

	credentials := configInlineCredentials(home, Manifest{Entries: []ManifestEntry{
		{Key: "scope/opencode.jsonc", Size: 0, Hash: "probe-digest"},
	}})

	require.Empty(t, credentials, "an entry with no size or mtime is a probe, not a file")
}

// TestInlineCredentialsInIgnoresAnUnknownExtension pins that a file whose
// extension names no known format yields nothing, even when its bytes are valid
// YAML the decoder would accept: the format gate is what refuses it.
func TestInlineCredentialsInIgnoresAnUnknownExtension(t *testing.T) {
	data := []byte("provider:\n  openai:\n    options:\n" +
		"      apiKey: sk-inline\n      baseURL: https://api.openai.com/v1\n")

	require.Empty(t, InlineCredentialsIn("config.unknown", data))
}

// TestInlineCredentialsInIgnoresAPartiallyDecodedDocument pins that a document
// the decoder errors on yields nothing even when it has already populated a
// provider entry: the guard discards the partial state rather than scanning it.
func TestInlineCredentialsInIgnoresAPartiallyDecodedDocument(t *testing.T) {
	data := []byte("provider:\n  openai:\n    options:\n" +
		"      apiKey: sk-inline\n      baseURL: https://api.openai.com/v1\n" +
		"broken: !!int notanint\n")

	require.Empty(t, InlineCredentialsIn("config.yaml", data))
}

// TestClassifyConfigContentNeverReturnsAValue pins the split's value contract:
// neither half hands a credential value back to the caller. A static
// classification names the entry's env-var and host but carries no value; a
// login classification records that the store exists but returns no value.
func TestClassifyConfigContentNeverReturnsAValue(t *testing.T) {
	const secret = "sk-classify-secret"

	static, login, err := ClassifyConfigContent(
		".hermes/config.yaml",
		[]byte("model:\n  provider: moonshot\n  api_key: "+secret+"\n"+
			"  base_url: https://api.custom.example/v1\n"),
		"hermes",
	)

	require.NoError(t, err)
	require.Empty(t, login)
	require.Len(t, static, 1)
	require.Equal(t, CredentialStatic, static[0].Kind)
	require.Equal(t, "MOONSHOT_API_KEY", static[0].EnvVar)
	require.Equal(t, []string{"api.custom.example"}, static[0].Hosts)
	require.Empty(t, static[0].Value, "a static classification never returns the secret value")

	loginStatic, loginCreds, err := ClassifyConfigContent(
		".codex/auth.json",
		[]byte(`{"tokens":{"access_token":"`+secret+`"}}`),
		"codex",
	)

	require.NoError(t, err)
	require.Empty(t, loginStatic, "a login store yields no inline static credential")
	require.Len(t, loginCreds, 1)
	require.Equal(t, CredentialLogin, loginCreds[0].Kind)
	require.Equal(t, ".codex/auth.json", loginCreds[0].Source)
	require.Equal(t, "codex", loginCreds[0].Provider)
	require.Empty(t, loginCreds[0].Value, "a login classification never returns the store's value")
	require.NotContains(t, loginCreds[0].Provider, secret)
	require.NotContains(t, loginCreds[0].Source, secret)
}

// TestClassifyConfigContentSplitsStaticFromLogin pins the static half: an inline
// provider key is classified with its provider, entry endpoint host, and env-var
// name, and a readable config with no login store yields no login.
func TestClassifyConfigContentSplitsStaticFromLogin(t *testing.T) {
	static, login, err := ClassifyConfigContent(
		".hermes/config.yaml",
		[]byte("model:\n  provider: moonshot\n  api_key: sk-inline\n"+
			"  base_url: https://api.custom.example/v1\n"),
		"hermes",
	)

	require.NoError(t, err)
	require.Empty(t, login)
	require.Len(t, static, 1)
	require.Equal(t, CredentialStatic, static[0].Kind)
	require.Equal(t, "moonshot", static[0].Provider)
	require.Equal(t, "MOONSHOT_API_KEY", static[0].EnvVar)
	require.Equal(t, []string{"api.custom.example"}, static[0].Hosts)
}

// TestClassifyConfigContentUnknownFormatIsAnError pins that an extension the
// decoder does not know is refused rather than guessed at.
func TestClassifyConfigContentUnknownFormatIsAnError(t *testing.T) {
	_, _, err := ClassifyConfigContent("notes.txt", []byte("provider: openai\napi_key: sk\n"), "hermes")

	require.Error(t, err)
}

// TestClassifyConfigContentUndecodableIsAnError pins that a document the decoder
// cannot parse is refused rather than partially scanned, and the parse cause
// stays reachable through the wrapper.
func TestClassifyConfigContentUndecodableIsAnError(t *testing.T) {
	_, _, err := ClassifyConfigContent(
		".hermes/config.yaml",
		[]byte("model:\n  provider: openai\n  api_key: sk\nbroken: !!int notanint\n"),
		"hermes",
	)

	require.Error(t, err)
	require.Error(t, errors.Unwrap(err), "the decode error must be wrapped, not flattened")
}

// TestCredentialStoreForPathMatchesAScopedHostPath pins the tail-matching branch
// the read-back uses for a scope path: a full host path under a launcher config
// scope names the store, with its provider, even though the exact-pattern lookup
// cannot match the whole path.
func TestCredentialStoreForPathMatchesAScopedHostPath(t *testing.T) {
	store, ok := credentialStoreForPath("/home/dev/.config/agents-sandbox/codex/auth.json")

	require.True(t, ok, "the codex store must be recognized from the scoped path's tail")
	require.Equal(t, "codex", store.provider)
}

// TestClassifyConfigContentExcludedFilesHaveNoInlineStatic pins that the shared
// exclusion still holds through the exported entry point: the dotenv is a value
// store, and a login store scoped to another agent is not classified as that
// agent's login.
func TestClassifyConfigContentExcludedFilesHaveNoInlineStatic(t *testing.T) {
	dotenvStatic, dotenvLogin, err := ClassifyConfigContent(
		".hermes/.env",
		[]byte("OPENAI_API_KEY=sk-dotenv\n"),
		"hermes",
	)
	require.NoError(t, err)
	require.Empty(t, dotenvStatic, "the dotenv is excluded from the inline walk")
	require.Empty(t, dotenvLogin)

	foreignStatic, foreignLogin, err := ClassifyConfigContent(
		".local/share/opencode/auth.json",
		[]byte(`{"openai":{"type":"api"}}`),
		"hermes",
	)
	require.NoError(t, err)
	require.Empty(t, foreignStatic)
	require.Empty(t, foreignLogin, "the shared opencode auth store is scoped to opencode")
}

// TestReadClassifiesMistralVibeDotenv pins that vibe's ~/.vibe/.env, where
// /login stores an API key, reads as a static secret for its provider key.
func TestReadClassifiesMistralVibeDotenv(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".vibe/.env", "MISTRAL_API_KEY=sk-test\n")

	rb, err := Read(home, "mistral-vibe", Manifest{})

	require.NoError(t, err)
	require.Empty(t, rb.Login)
	require.Len(t, rb.Static, 1)
	require.Equal(t, ".vibe/.env", rb.Static[0].Source)
	require.Equal(t, "MISTRAL_API_KEY", rb.Static[0].EnvVar)
}

// codex keeps its providers under model_providers.<id>, with an inline
// experimental_bearer_token beside its base_url: a static credential scoped to
// that endpoint, named from the provider id. A provider that names its key
// indirectly (env_key) holds none.
func TestInlineCredentialsInReadsCodexModelProviders(t *testing.T) {
	const config = `model = "stub"
model_provider = "corp"

[model_providers.corp]
name = "corp"
base_url = "https://llm.corp.example/v1"
experimental_bearer_token = "sk-corp-inline"

[model_providers.other]
name = "other"
base_url = "https://other.example/v1"
env_key = "OTHER_API_KEY"
`
	credentials := InlineCredentialsIn(".codex/config.toml", []byte(config))
	require.Len(t, credentials, 1)
	require.Equal(t, Credential{
		Kind:     CredentialStatic,
		Source:   ".codex/config.toml",
		Provider: "corp",
		EnvVar:   "CORP_API_KEY",
		Hosts:    []string{"llm.corp.example"},
		Value:    "sk-corp-inline",
		Path:     []string{"model_providers", "corp", "experimental_bearer_token"},
	}, credentials[0])
}

// TestInlineCredentialsInReadsATopLevelEnvTable: a declared config's top-level
// env table holds a static credential under every marker-shaped key, named by
// that key. A non-marker key and a reference value are not credentials, and
// neither stops the walk, so a marker-shaped key sorting after them is still
// read.
func TestInlineCredentialsInReadsATopLevelEnvTable(t *testing.T) {
	document := `{
		"env": {
			"AAA_BASE_URL": "https://dashscope.example/v1",
			"AAA_TOKEN": "${AAA_TOKEN}",
			"DASHSCOPE_API_KEY": "sk-dashscope-inline",
			"OPENAI_BASE_URL": "https://dashscope.example/v1",
			"OTHER_TOKEN": "${OTHER_TOKEN}"
		}
	}`

	credentials := InlineCredentialsIn(".qwen/settings.json", []byte(document))

	require.Len(t, credentials, 1)
	require.Equal(t, Credential{
		Kind:   CredentialStatic,
		Source: ".qwen/settings.json",
		EnvVar: "DASHSCOPE_API_KEY",
		Value:  "sk-dashscope-inline",
		Path:   []string{"env", "DASHSCOPE_API_KEY"},
	}, credentials[0])
}

// TestReadRecordsTheCredentialPath pins the decoded location a classified
// credential was found at, so a sanitizer can replace the value in place. A
// provider entry's own key, its options key, and its env key each extend the
// provider's path; a credential that does not come from a config document (a
// dotenv, a login store) carries no path.
func TestReadRecordsTheCredentialPath(t *testing.T) {
	for name, test := range map[string]struct {
		document string
		path     []string
	}{
		"options key": {
			document: `{"provider":{"openai":{"options":{"apiKey":"sk-inline"}}}}`,
			path:     []string{"provider", "openai", "options", "apiKey"},
		},
		"entry key": {
			document: `{"provider":{"openai":{"apiKey":"sk-inline"}}}`,
			path:     []string{"provider", "openai", "apiKey"},
		},
		"env key": {
			document: `{"provider":{"openai":{"env":{"OPENAI_API_KEY":"sk-inline"}}}}`,
			path:     []string{"provider", "openai", "env", "OPENAI_API_KEY"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			credentials := InlineCredentialsIn("opencode.jsonc", []byte(test.document))

			require.Len(t, credentials, 1)
			require.Equal(t, test.path, credentials[0].Path)
		})
	}

	dotenv := staticCredentials(".env", []byte("OPENAI_API_KEY=sk-dotenv\n"))
	require.Len(t, dotenv, 1)
	require.Nil(t, dotenv[0].Path)

	_, login, err := ClassifyConfigContent(".codex/auth.json", []byte("{}"), "codex")
	require.NoError(t, err)
	require.Len(t, login, 1)
	require.Nil(t, login[0].Path)
}

func TestReadCappedFileRefusesANonRegularFileWithoutBlocking(t *testing.T) {
	t.Parallel()
	fifo := filepath.Join(t.TempDir(), "config.json")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))

	done := make(chan bool, 1)
	go func() {
		_, ok := ReadCappedFile(fifo, 16)
		done <- ok
	}()

	select {
	case ok := <-done:
		require.False(t, ok, "a FIFO is not a config file")
	case <-time.After(5 * time.Second):
		t.Fatal("ReadCappedFile blocked on a FIFO with no writer")
	}
}

// TestInlineCredentialsInLimitsAKnownProvidersKeyToItsHeaders pins that only a
// listed provider's own key, used at that provider's own host, is limited; any
// other secret, provider, or endpoint keeps every header.
func TestInlineCredentialsInLimitsAKnownProvidersKeyToItsHeaders(t *testing.T) {
	t.Parallel()
	limited := modelsdev.KeyHeaders()
	for name, test := range map[string]struct {
		path, document string
		headerFields   []string
	}{
		"options key": {
			"opencode.jsonc", `{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://api.openai.com/v1"}}}}`, limited,
		},
		"env entry named after the provider": {
			"opencode.jsonc", `{"provider":{"openai":{"env":{"OPENAI_API_KEY":"sk-inline"},"baseURL":"https://api.openai.com/v1"}}}`, limited,
		},
		"env entry under another name": {
			"opencode.jsonc", `{"provider":{"openai":{"env":{"GATEWAY_TOKEN":"sk-inline"}}}}`, nil,
		},
		"unlisted provider": {
			"opencode.jsonc", `{"provider":{"corp":{"options":{"apiKey":"sk-inline"}}}}`, nil,
		},
		"env table bound to a listed provider": {
			".qwen/settings.json",
			`{"modelProviders":{"openai":[{"envKey":"CORP_API_KEY","baseUrl":"https://api.openai.com/v1"}]},"env":{"CORP_API_KEY":"sk-inline"}}`,
			limited,
		},
		"env table also bound to an unlisted provider": {
			".qwen/settings.json",
			`{"modelProviders":{"openai":[{"envKey":"CORP_API_KEY","baseUrl":"https://api.openai.com/v1"}],"zz-corp":[{"envKey":"CORP_API_KEY","baseUrl":"https://api.openai.com/v1"}]},` +
				`"env":{"CORP_API_KEY":"sk-inline"}}`,
			nil,
		},
		"unbound env table": {
			".qwen/settings.json", `{"env":{"OPENAI_API_KEY":"sk-inline"}}`, nil,
		},
		"pi models file": {
			".pi/agent/models.json", `{"providers":{"openai":{"apiKey":"sk-inline-abcdefgh1234","baseUrl":"https://api.openai.com/v1"}}}`,
			limited,
		},
		"listed provider without an endpoint": {
			"opencode.jsonc", `{"provider":{"openai":{"options":{"apiKey":"sk-inline"}}}}`, nil,
		},
		"own host beside a gateway": {
			"opencode.jsonc",
			`{"provider":{"openai":{"baseURL":"https://api.openai.com/v1",` +
				`"options":{"apiKey":"sk-inline","baseURL":"https://gw.example/v1"}}}}`,
			nil,
		},
		"opencode2 gateway under a listed id": {
			"opencode.jsonc",
			`{"provider":{"openai":{"options":{"baseURL":"https://gw.example/v1","apiKey":"sk-inline",` +
				`"headers":{"apikey":"{env:OPENAI_API_KEY}"}}}}}`,
			nil,
		},
		"hermes gateway under a listed id": {
			".hermes/config.yaml",
			"model:\n  provider: openai\n  base_url: https://gw.example/v1\n  api_key: sk-inline\n" +
				"  default_headers:\n    apikey: ${OPENAI_API_KEY}\n",
			nil,
		},
		"qwen gateway under a protocol entry": {
			".qwen/settings.json",
			`{"modelProviders":{"openai":[{"envKey":"OPENAI_API_KEY","baseUrl":"https://gw.example/v1",` +
				`"generationConfig":{"customHeaders":{"apikey":"${OPENAI_API_KEY}"}}}]},` +
				`"env":{"OPENAI_API_KEY":"sk-inline"}}`,
			nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			credentials := InlineCredentialsIn(test.path, []byte(test.document))

			require.Len(t, credentials, 1)
			require.Equal(t, test.headerFields, credentials[0].HeaderFields)
		})
	}
}

func TestReadInlineSecretReadsANativeProviderSettingsObject(t *testing.T) {
	credentials := InlineCredentialsIn(".config/opencode/opencode.json",
		[]byte(`{"providers":{"custom":{"settings":{"apiKey":"sk-inline","base_url":"https://gateway.example/v1"}}}}`))

	require.Len(t, credentials, 1)
	require.Equal(t, CredentialStatic, credentials[0].Kind)
	require.Equal(t, []string{"gateway.example"}, credentials[0].Hosts)
	require.Equal(t, []string{"providers", "custom", "settings", "apiKey"}, credentials[0].Path)
}

func TestEndpointHostNamesTheHostOfAnEndpointFieldOnly(t *testing.T) {
	require.Equal(t, "gateway.example", EndpointHost("base_url", "https://gateway.example/v1"))
	require.Empty(t, EndpointHost("homepage", "https://gateway.example/v1"))
}
