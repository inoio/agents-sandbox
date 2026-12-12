package readback

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/modelsdev"
)

func opencode2TestPolicy() TransferPolicy { return opencode2TransferPolicy() }

func opencode2TestString(value string) *configdecode.TransferValue {
	return &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: value}
}

func opencode2TestNumber(value string) *configdecode.TransferValue {
	return &configdecode.TransferValue{Kind: configdecode.TransferNumber, Scalar: value}
}

func opencode2TestBool(value bool) *configdecode.TransferValue {
	scalar := "false"
	if value {
		scalar = "true"
	}
	return &configdecode.TransferValue{Kind: configdecode.TransferBool, Scalar: scalar}
}

func opencode2TestObject() *configdecode.TransferValue {
	return &configdecode.TransferValue{Kind: configdecode.TransferObject}
}

func opencode2TestContext(t *testing.T, document string) *PolicyContext {
	t.Helper()
	if document == "" {
		return &PolicyContext{}
	}
	parsed, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(document), len(document))
	require.NoError(t, err)
	return &PolicyContext{Document: parsed}
}

func requireOpencode2Decision(t *testing.T, decision Decision, disposition Disposition, reason TransferRefusalReason) {
	t.Helper()
	require.Equal(t, disposition, decision.Disposition)
	require.Equal(t, reason, decision.Reason)
}

func TestOpencode2SchemaRow(t *testing.T) {
	policy := opencode2TestPolicy()
	ctx := &PolicyContext{}
	for _, schema := range []string{
		"https://opencode.ai/config.json",
		"https://v2.opencode.ai/config.json",
	} {
		requireOpencode2Decision(t,
			policy.Decides([]string{"$schema"}, opencode2TestString(schema), ctx), Allow, "")
	}
	requireOpencode2Decision(t,
		policy.Decides([]string{"$schema"}, opencode2TestString("https://example.test/config.json"), ctx),
		Refuse, ReasonValueOutsideDomain)
}

func TestOpencode2ProviderIDGrammar(t *testing.T) {
	policy := opencode2TestPolicy()
	ctx := &PolicyContext{}
	entry := opencode2TestObject()

	for _, id := range []string{"openai", "a-b.c", strings.Repeat("a", 64)} {
		requireOpencode2Decision(t,
			policy.Decides([]string{"provider", id}, entry, ctx), Allow, "")
	}
	for _, id := range []string{"302ai", "a_b", strings.Repeat("a", 65), "Upper", ""} {
		requireOpencode2Decision(t,
			policy.Decides([]string{"provider", id}, entry, ctx), Refuse, ReasonValueOutsideDomain)
	}
}

func TestOpencode2NPMFollowsTheProvider(t *testing.T) {
	policy := opencode2TestPolicy()
	ctx := &PolicyContext{}
	catalogue := modelsdev.Pin()

	snapshotNPM := catalogue.Providers["openai"].NPM
	require.NotEmpty(t, snapshotNPM)
	requireOpencode2Decision(t,
		policy.Decides([]string{"provider", "openai", "npm"}, opencode2TestString(snapshotNPM), ctx), Allow, "")

	otherNPM := catalogue.Providers["anthropic"].NPM
	require.NotEqual(t, snapshotNPM, otherNPM)
	requireOpencode2Decision(t,
		policy.Decides([]string{"provider", "openai", "npm"}, opencode2TestString(otherNPM), ctx),
		Refuse, ReasonValueOutsideDomain)

	offSnapshot := "not-in-the-snapshot"
	_, known := catalogue.ProviderFor(offSnapshot)
	require.False(t, known)
	requireOpencode2Decision(t,
		policy.Decides([]string{"provider", offSnapshot, "npm"},
			opencode2TestString("@ai-sdk/openai-compatible"), ctx), Allow, "")
	requireOpencode2Decision(t,
		policy.Decides([]string{"provider", offSnapshot, "npm"}, opencode2TestString("left-pad"), ctx),
		Refuse, ReasonValueOutsideDomain)
}

func TestOpencode2BaseURLDomain(t *testing.T) {
	policy := opencode2TestPolicy()
	keyed := opencode2TestContext(t, `{"provider":{"openai":{"options":{"apiKey":"sk-test"}}}}`)
	keyless := &PolicyContext{}
	path := []string{"provider", "openai", "options", "baseURL"}

	for _, allowed := range []string{
		"https://api.example.com",
		"https://api.example.com/",
		"https://api.example.com/api/v1",
		"https://api.example.com/v1",
	} {
		requireOpencode2Decision(t, policy.Decides(path, opencode2TestString(allowed), keyed), Allow, "")
	}

	for _, refused := range []string{
		"https://user:pass@api.example.com/api/v1",
		"https://api.example.com/api/v1?x=1",
		"https://api.example.com/api/v1#fragment",
		"https://api.example.com/not-on-the-list",
		"http://api.example.com/api/v1",
		"not a url",
	} {
		requireOpencode2Decision(t, policy.Decides(path, opencode2TestString(refused), keyed),
			Refuse, ReasonValueOutsideDomain)
	}

	for _, local := range []string{
		"http://127.0.0.1:1234/v1",
		"http://localhost:1234/api/v1",
		"http://[::1]:1234/v1",
		"http://host.microsandbox.internal:4000/v1",
	} {
		requireOpencode2Decision(t, policy.Decides(path, opencode2TestString(local), keyed), Allow, "")
	}

	requireOpencode2Decision(t,
		policy.Decides(path, opencode2TestString("http://api.example.com/api/v1"), keyless),
		Refuse, ReasonValueOutsideDomain)
}

func TestOpencode2ModelReferenceDomain(t *testing.T) {
	policy := opencode2TestPolicy()
	ctx := opencode2TestContext(t, `{"provider":{"acme":{"models":{"custom-model":{}}}}}`)
	path := []string{"model"}

	for _, allowed := range []string{"acme/custom-model", "openai/gpt-4o"} {
		requireOpencode2Decision(t, policy.Decides(path, opencode2TestString(allowed), ctx), Allow, "")
	}
	for _, refused := range []string{
		"acme/other",
		"a/b",
		"openai/not-a-model",
		"gpt-4o",
		"openai/",
	} {
		requireOpencode2Decision(t, policy.Decides(path, opencode2TestString(refused), ctx),
			Refuse, ReasonValueOutsideDomain)
	}
}

func TestOpencode2PermissionRules(t *testing.T) {
	policy := opencode2TestPolicy()
	ctx := &PolicyContext{}

	for _, action := range []string{"shell", "read", "provider.use", "skill.use", "*"} {
		requireOpencode2Decision(t,
			policy.Decides([]string{"permissions", "0", "action"}, opencode2TestString(action), ctx), Allow, "")
	}
	for _, action := range []string{"mcp.use", "plugin.use", "integration.connect", "made_up"} {
		requireOpencode2Decision(t,
			policy.Decides([]string{"permissions", "0", "action"}, opencode2TestString(action), ctx),
			Refuse, ReasonValueOutsideDomain)
	}
	for _, effect := range []string{"allow", "ask", "deny"} {
		requireOpencode2Decision(t,
			policy.Decides([]string{"permissions", "0", "effect"}, opencode2TestString(effect), ctx), Allow, "")
	}
	requireOpencode2Decision(t,
		policy.Decides([]string{"permissions", "0", "effect"}, opencode2TestString("maybe"), ctx),
		Refuse, ReasonValueOutsideDomain)

	for _, resource := range []string{"*", "git *", "git status", "*.env"} {
		requireOpencode2Decision(t,
			policy.Decides([]string{"permissions", "0", "resource"}, opencode2TestString(resource), ctx), Allow, "")
	}
	for _, resource := range []string{"a{b}", "a}b", "a$b", "a;b"} {
		requireOpencode2Decision(t,
			policy.Decides([]string{"permissions", "0", "resource"}, opencode2TestString(resource), ctx),
			Refuse, ReasonValueOutsideDomain)
	}

	for _, key := range []string{"bash", "write", "patch", "task", "shell", "*"} {
		requireOpencode2Decision(t,
			policy.Decides([]string{"permission", key}, opencode2TestString("allow"), ctx), Allow, "")
	}
	for _, key := range []string{"todowrite", "list", "codesearch", "lsp", "doom_loop"} {
		requireOpencode2Decision(t,
			policy.Decides([]string{"permission", key}, opencode2TestString("allow"), ctx),
			Refuse, ReasonValueOutsideDomain)
	}
	requireOpencode2Decision(t,
		policy.Decides([]string{"permission", "read", "*.env"}, opencode2TestString("deny"), ctx), Allow, "")
	requireOpencode2Decision(t,
		policy.Decides([]string{"permissions", "0", "command"}, opencode2TestString("x"), ctx),
		Refuse, ReasonValueOutsideDomain)

	result := Transfer(TransferRequest{
		Path:    "opencode.jsonc",
		Content: []byte(`{"permission":{"bash":"allow","write":"deny","patch":"ask"}}`),
		Agent:   "opencode2",
	})
	require.Empty(t, result.Refusals)
	require.Less(t, bytes.Index(result.Content, []byte(`"bash"`)), bytes.Index(result.Content, []byte(`"write"`)))
	require.Less(t, bytes.Index(result.Content, []byte(`"write"`)), bytes.Index(result.Content, []byte(`"patch"`)))
}

func TestOpencode2FiniteDomains(t *testing.T) {
	policy := opencode2TestPolicy()
	ctx := &PolicyContext{}

	boolPaths := [][]string{
		{"compaction", "auto"},
		{"snapshot"},
		{"snapshots"},
		{"provider", "openai", "options", "setCacheKey"},
		{"provider", "openai", "models", "gpt-4o", "attachment"},
		{"provider", "openai", "models", "gpt-4o", "reasoning"},
		{"provider", "openai", "models", "gpt-4o", "tool_call"},
	}
	for _, path := range boolPaths {
		requireOpencode2Decision(t, policy.Decides(path, opencode2TestBool(true), ctx), Allow, "")
		requireOpencode2Decision(t, policy.Decides(path, opencode2TestString("true"), ctx),
			Refuse, ReasonValueOutsideDomain)
	}

	costPath := []string{"provider", "openai", "models", "gpt-4o", "cost", "input"}
	requireOpencode2Decision(t, policy.Decides(costPath, opencode2TestNumber("500"), ctx), Allow, "")
	requireOpencode2Decision(t, policy.Decides(costPath, opencode2TestNumber("1000"), ctx), Allow, "")
	requireOpencode2Decision(t, policy.Decides(costPath, opencode2TestNumber("1001"), ctx),
		Refuse, ReasonValueOutsideDomain)
	requireOpencode2Decision(t, policy.Decides(costPath, opencode2TestNumber("-1"), ctx),
		Refuse, ReasonValueOutsideDomain)

	limitPath := []string{"provider", "openai", "models", "gpt-4o", "limit", "context"}
	requireOpencode2Decision(t, policy.Decides(limitPath, opencode2TestNumber("100000000"), ctx), Allow, "")
	requireOpencode2Decision(t, policy.Decides(limitPath, opencode2TestNumber("100000001"), ctx),
		Refuse, ReasonValueOutsideDomain)

	modalityPath := []string{"provider", "openai", "models", "gpt-4o", "modalities", "input", "0"}
	requireOpencode2Decision(t, policy.Decides(modalityPath, opencode2TestString("text"), ctx), Allow, "")
	requireOpencode2Decision(t, policy.Decides(modalityPath, opencode2TestString("hologram"), ctx),
		Refuse, ReasonValueOutsideDomain)

	interleavedPath := []string{"provider", "openai", "models", "gpt-4o", "interleaved"}
	requireOpencode2Decision(t, policy.Decides(interleavedPath, opencode2TestBool(true), ctx), Allow, "")
	requireOpencode2Decision(t, policy.Decides(interleavedPath, opencode2TestBool(false), ctx),
		Refuse, ReasonValueOutsideDomain)
	requireOpencode2Decision(t,
		policy.Decides(append(interleavedPath, "field"), opencode2TestString("reasoning_content"), ctx), Allow, "")
	requireOpencode2Decision(t,
		policy.Decides(append(interleavedPath, "field"), opencode2TestString("other"), ctx),
		Refuse, ReasonValueOutsideDomain)

	for _, share := range []string{"manual", "auto", "disabled"} {
		requireOpencode2Decision(t, policy.Decides([]string{"share"}, opencode2TestString(share), ctx), Allow, "")
	}
	requireOpencode2Decision(t, policy.Decides([]string{"share"}, opencode2TestString("bogus"), ctx),
		Refuse, ReasonValueOutsideDomain)

	for _, agent := range []string{"build", "plan"} {
		requireOpencode2Decision(t, policy.Decides([]string{"default_agent"}, opencode2TestString(agent), ctx),
			Allow, "")
	}
	requireOpencode2Decision(t,
		policy.Decides([]string{"default_agent"}, opencode2TestString("no-such-agent"), ctx),
		Refuse, ReasonValueOutsideDomain)

	bufferPath := []string{"compaction", "buffer"}
	for _, value := range []string{"0", "500", "1000000"} {
		requireOpencode2Decision(t, policy.Decides(bufferPath, opencode2TestNumber(value), ctx), Allow, "")
	}
	for _, value := range []string{"-1", "1000001"} {
		requireOpencode2Decision(t, policy.Decides(bufferPath, opencode2TestNumber(value), ctx),
			Refuse, ReasonValueOutsideDomain)
	}
	for _, percent := range []string{"1%", "50%", "99%"} {
		requireOpencode2Decision(t, policy.Decides(bufferPath, opencode2TestString(percent), ctx), Allow, "")
	}
	for _, percent := range []string{"0%", "100%", "50"} {
		requireOpencode2Decision(t, policy.Decides(bufferPath, opencode2TestString(percent), ctx),
			Refuse, ReasonValueOutsideDomain)
	}

	for _, shell := range []string{"bash", "zsh", "sh", "fish", "dash", "ksh", "/bin/bash", "/usr/bin/fish"} {
		requireOpencode2Decision(t, policy.Decides([]string{"shell"}, opencode2TestString(shell), ctx), Allow, "")
	}
	for _, shell := range []string{"pwsh", "/opt/whatever --token x", "/bin/bash --login"} {
		requireOpencode2Decision(t, policy.Decides([]string{"shell"}, opencode2TestString(shell), ctx),
			Refuse, ReasonValueOutsideDomain)
	}

	for _, path := range [][]string{{"formatter"}, {"lsp"}} {
		requireOpencode2Decision(t, policy.Decides(path, opencode2TestBool(true), ctx), Allow, "")
		requireOpencode2Decision(t, policy.Decides(path, opencode2TestObject(), ctx),
			Refuse, ReasonValueOutsideDomain)
	}
}

func TestOpencode2ExcludedPaths(t *testing.T) {
	policy := opencode2TestPolicy()
	ctx := &PolicyContext{}

	apiKeyPath := []string{"provider", "openai", "options", "apiKey"}
	requireOpencode2Decision(t,
		policy.Decides(apiKeyPath, opencode2TestString("sk-1234567890abcdef"), ctx), StaticCredential, "")
	requireOpencode2Decision(t, policy.Decides(apiKeyPath, opencode2TestNumber("1234"), ctx),
		Refuse, ReasonExcludedPath)
	requireOpencode2Decision(t, policy.Decides(apiKeyPath, opencode2TestString("deny"), ctx),
		Refuse, ReasonExcludedPath)

	for _, path := range [][]string{
		{"mcp", "srv", "headers"},
		{"mcp", "srv", "oauth"},
		{"mcp", "srv", "environment"},
		{"provider", "openai", "models", "gpt-4o", "headers"},
		{"provider", "openai", "models", "gpt-4o", "options", "apiKey"},
	} {
		requireOpencode2Decision(t, policy.Decides(path, opencode2TestString("x"), ctx),
			Refuse, ReasonExcludedPath)
	}
}

func TestOpencode2UnreviewedPaths(t *testing.T) {
	policy := opencode2TestPolicy()
	ctx := &PolicyContext{}

	for _, path := range [][]string{
		{"provider", "openai", "options", "timeout"},
		{"provider", "openai", "options", "reasoning"},
		{"mcp", "srv"},
		{"mcp", "srv", "command"},
		{"agent"},
		{"agent", "build"},
		{"command"},
		{"instructions"},
		{"unknown"},
	} {
		requireOpencode2Decision(t, policy.Decides(path, opencode2TestObject(), ctx), Unreviewed, "")
	}

	requireOpencode2Decision(t, policy.Decides([]string{"mcp"}, opencode2TestObject(), ctx), Allow, "")
	requireOpencode2Decision(t,
		policy.Decides([]string{"plugins", "0"}, opencode2TestString("@scope/pkg@1.2.3"), ctx),
		Unreviewed, "")
	requireOpencode2Decision(t,
		policy.Decides([]string{"plugins", "0"}, opencode2TestString("file:../../evil"), ctx),
		Refuse, ReasonValueOutsideDomain)
	requireOpencode2Decision(t,
		policy.Decides([]string{"plugins", "0"}, opencode2TestObject(), ctx),
		Refuse, ReasonValueOutsideDomain)
}

func TestOpencode2FileSet(t *testing.T) {
	policy := opencode2TestPolicy()
	require.True(t, policy.FileSupported("opencode.json"))
	require.True(t, policy.FileSupported("opencode.jsonc"))
	require.False(t, policy.FileSupported("config.json"))
	require.False(t, policy.FileSupported("opencode.json5"))
	require.False(t, policy.FileSupported("opencode.yaml"))
	require.False(t, policy.FileSupported("opencode.yml"))
	require.False(t, policy.FileSupported("opencode.local.json"))

	content := []byte(`{"$schema":"https://opencode.ai/config.json"}`)

	t.Run("unsupported seed", func(t *testing.T) {
		result := Transfer(TransferRequest{Path: "config.json", Content: content, Agent: "opencode2"})
		require.Equal(t, []TransferRefusalReason{ReasonUnsupportedFile}, transferTestReasons(result.Refusals))
		require.Nil(t, result.Original)
	})

	t.Run("inspect unit member", func(t *testing.T) {
		result := Transfer(TransferRequest{
			Path:              "config.json",
			Content:           content,
			Agent:             "opencode2",
			InspectUnitMember: true,
		})
		require.Empty(t, result.Refusals)
		require.Nil(t, result.Content)
		require.NotNil(t, result.Original)
	})

	for _, name := range []string{"opencode.json5", "opencode.yaml", "opencode.yml", "opencode.local.json"} {
		t.Run(name, func(t *testing.T) {
			result := Transfer(TransferRequest{Path: name, Content: []byte(`{}`), Agent: "opencode2"})
			require.Equal(t, []TransferRefusalReason{ReasonUnsupportedFile}, transferTestReasons(result.Refusals))
		})
	}

	require.Equal(t, [][2]string{
		{"permission", "permissions"},
		{"plugin", "plugins"},
		{"snapshot", "snapshots"},
		{"compaction.reserved", "compaction.buffer"},
	}, policy.SpellingPairs())
}

func TestOpencode2V1V2PairsAreAmbiguous(t *testing.T) {
	cases := map[string]string{
		"permissions": `{"permission":{"bash":"allow"},"permissions":[]}`,
		"plugins":     `{"plugin":[],"plugins":[]}`,
		"snapshots":   `{"snapshot":true,"snapshots":true}`,
		"compaction":  `{"compaction":{"reserved":10,"buffer":10}}`,
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			result := Transfer(TransferRequest{
				Path:    "opencode.jsonc",
				Content: []byte(content),
				Agent:   "opencode2",
			})
			require.Equal(t, []TransferRefusalReason{ReasonAmbiguousDocument},
				transferTestReasons(result.Refusals))
			require.Nil(t, result.Content)
		})
	}

	single := Transfer(TransferRequest{
		Path:    "opencode.jsonc",
		Content: []byte(`{"permission":{"bash":"allow"}}`),
		Agent:   "opencode2",
	})
	require.Empty(t, single.Refusals)

	agentPair := Transfer(TransferRequest{
		Path:    "opencode.jsonc",
		Content: []byte(`{"agent":{"build":{"permission":{"bash":"allow"},"permissions":[]}}}`),
		Agent:   "opencode2",
	})
	require.Equal(t, []TransferRefusalReason{ReasonAmbiguousDocument},
		transferTestReasons(agentPair.Refusals))
	require.Nil(t, agentPair.Content)

	// A provider or model id that spells a pair member is not a pair: the scan
	// only inspects the structural parents where both spellings are legal.
	ids := Transfer(TransferRequest{
		Path: "opencode.jsonc",
		Content: []byte(`{"provider":{
			"snapshot":{"models":{"plugins":{}}},
			"snapshots":{"models":{"plugins":{}}}
		}}`),
		Agent: "opencode2",
	})
	require.Empty(t, ids.Refusals)

	normalized, changed := opencode2Spelling([]string{"permission"})
	require.True(t, changed)
	require.Equal(t, []string{"permissions"}, normalized)

	normalized, changed = opencode2Spelling([]string{"compaction", "reserved"})
	require.True(t, changed)
	require.Equal(t, []string{"compaction", "buffer"}, normalized)

	normalized, changed = opencode2Spelling([]string{"agent", "build", "permission"})
	require.True(t, changed)
	require.Equal(t, []string{"agent", "build", "permissions"}, normalized)
}

func TestOpencode2ShapeRulesAddRefusals(t *testing.T) {
	const token = "sk-1234567890abcdef"
	cases := map[string]string{
		"display name": `{"provider":{"acme":{"name":"` + token + `"}}}`,
		"permission resource": `{"permissions":[{"action":"read",` +
			`"resource":"Authorization: Bearer abcdefgh12345","effect":"deny"}]}`,
		"baseURL host": `{"provider":{"acme":{"options":{"baseURL":"https://` + token + `.example/v1"}}}}`,
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			result := Transfer(TransferRequest{
				Path:    "opencode.jsonc",
				Content: []byte(content),
				Agent:   "opencode2",
			})
			require.Equal(t, []TransferRefusalReason{ReasonExcludedPath},
				transferTestReasons(result.Refusals))
			require.Nil(t, result.Content)
		})
	}
}

func TestOpencode2G4AndConsentRows(t *testing.T) {
	policy := opencode2TestPolicy()

	ordered := [][]string{
		{"permission"},
		{"permissions"},
		{"agent", "build", "permission"},
		{"agent", "build", "permissions"},
	}
	for _, path := range ordered {
		require.Equal(t, CompareOrderedGroup, policy.Compare(path), path)
	}

	exact := [][]string{
		{"plugin"},
		{"plugins"},
		{"shell"},
		{"share"},
		{"default_agent"},
		{"formatter"},
		{"lsp"},
		{"provider", "openai", "npm"},
		{"provider", "openai", "options", "baseURL"},
		{"provider", "openai", "options", "apiKey"},
		{"mcp", "srv"},
		{"mcp", "srv", "url"},
	}
	for _, path := range exact {
		require.Equal(t, CompareExact, policy.Compare(path), path)
	}

	none := [][]string{
		{"$schema"},
		{"model"},
		{"compaction", "buffer"},
		{"snapshot"},
		{"provider", "openai", "options", "setCacheKey"},
		{"agent", "build"},
	}
	for _, path := range none {
		require.Equal(t, CompareNone, policy.Compare(path), path)
	}

	// Task 8 resolves Host from the merged endpoint; the policy names only the
	// provider the value selects.
	providerConsent, ok := policy.Consent([]string{"provider", "openrouter"}, nil)
	require.True(t, ok)
	require.Equal(t, ConsentProvider, providerConsent.Kind)
	require.Equal(t, "openrouter", providerConsent.Provider)
	require.Empty(t, providerConsent.Host)
	require.Empty(t, providerConsent.EnvVar)

	for _, path := range [][]string{{"model"}, {"small_model"}} {
		consent, ok := policy.Consent(path, opencode2TestString("openai/gpt-4o"))
		require.True(t, ok, path)
		require.Equal(t, ConsentProvider, consent.Kind, path)
		require.Equal(t, "openai", consent.Provider, path)
		require.Empty(t, consent.Host, path)
		require.Empty(t, consent.EnvVar, path)

		for _, value := range []string{"gpt-4o", "/model", ""} {
			_, ok := policy.Consent(path, opencode2TestString(value))
			require.False(t, ok, "%s %q", path, value)
		}
	}

	websearchConsent, ok := policy.Consent([]string{"websearch", "provider"}, opencode2TestString("openrouter"))
	require.True(t, ok)
	require.Equal(t, ConsentProvider, websearchConsent.Kind)
	require.Equal(t, "openrouter", websearchConsent.Provider)
	require.Empty(t, websearchConsent.Host)

	for _, node := range []*configdecode.TransferValue{
		opencode2TestString("random"),
		opencode2TestString(""),
		opencode2TestBool(false),
	} {
		_, ok = policy.Consent([]string{"websearch", "provider"}, node)
		require.False(t, ok)
	}

	apiKeyPath := []string{"provider", "openrouter", "options", "apiKey"}
	literalConsent, ok := policy.Consent(apiKeyPath, opencode2TestString("sk-literal"))
	require.True(t, ok)
	require.Equal(t, ConsentAPIKey, literalConsent.Kind)
	require.Equal(t, "openrouter", literalConsent.Provider)
	require.Empty(t, literalConsent.Host)
	require.Empty(t, literalConsent.EnvVar)

	referenceConsent, ok := policy.Consent(apiKeyPath, opencode2TestString("${X_API_KEY}"))
	require.True(t, ok)
	require.Equal(t, literalConsent, referenceConsent)

	for _, path := range [][]string{
		{"unknown"},
		{"provider", "openrouter", "npm"},
		{"websearch", "other"},
		{"provider", "openrouter", "models", "gpt-4o", "cost", "input"},
	} {
		_, ok = policy.Consent(path, nil)
		require.False(t, ok, path)
	}
}

func TestOpencode2UnknownModelSubfieldsStayUnreviewed(t *testing.T) {
	policy := opencode2TestPolicy()
	ctx := &PolicyContext{}
	for _, path := range [][]string{
		{"provider", "openai", "models", "gpt-4o", "cost", "unknown"},
		{"provider", "openai", "models", "gpt-4o", "limit", "unknown"},
		{"provider", "openai", "models", "gpt-4o", "modalities", "unknown"},
		{"provider", "openai", "models", "gpt-4o", "interleaved", "unknown"},
	} {
		requireOpencode2Decision(t, policy.Decides(path, opencode2TestNumber("1"), ctx), Unreviewed, "")
	}
}

func TestOpencode2FamilyAndModelIDBoundaries(t *testing.T) {
	policy := opencode2TestPolicy()
	ctx := &PolicyContext{}
	catalogue := modelsdev.Pin()
	var family string
	for _, provider := range catalogue.Providers {
		if len(provider.Families) > 0 {
			family = provider.Families[0]
			break
		}
	}
	require.NotEmpty(t, family)

	familyPath := []string{"provider", "openai", "models", "gpt-4o", "family"}
	requireOpencode2Decision(t, policy.Decides(familyPath, opencode2TestString(family), ctx), Allow, "")
	requireOpencode2Decision(t, policy.Decides(familyPath, opencode2TestString("not-a-family"), ctx),
		Refuse, ReasonValueOutsideDomain)

	for _, modelID := range []string{"a", "~model", strings.Repeat("a", 128)} {
		requireOpencode2Decision(t,
			policy.Decides([]string{"provider", "openai", "models", modelID}, opencode2TestObject(), ctx),
			Allow, "")
	}
	for _, modelID := range []string{".model", "-model", strings.Repeat("a", 129)} {
		requireOpencode2Decision(t,
			policy.Decides([]string{"provider", "openai", "models", modelID}, opencode2TestObject(), ctx),
			Refuse, ReasonValueOutsideDomain)
	}
}

func TestOpencode2DisplayNameBounds(t *testing.T) {
	policy := opencode2TestPolicy()
	ctx := &PolicyContext{}
	path := []string{"provider", "acme", "name"}

	requireOpencode2Decision(t, policy.Decides(path, opencode2TestString(""), ctx), Allow, "")
	requireOpencode2Decision(t, policy.Decides(path, opencode2TestString(strings.Repeat("a", 64)), ctx), Allow, "")
	requireOpencode2Decision(t, policy.Decides(path, opencode2TestString(strings.Repeat("a", 65)), ctx),
		Refuse, ReasonValueOutsideDomain)
	requireOpencode2Decision(t, policy.Decides(path, opencode2TestString("line\nbreak"), ctx),
		Refuse, ReasonValueOutsideDomain)
}

func TestOpencode2ProviderLists(t *testing.T) {
	policy := opencode2TestPolicy()
	ctx := &PolicyContext{}
	for _, key := range []string{"enabled_providers", "disabled_providers"} {
		requireOpencode2Decision(t, policy.Decides([]string{key},
			&configdecode.TransferValue{Kind: configdecode.TransferArray}, ctx), Allow, "")
		requireOpencode2Decision(t, policy.Decides([]string{key, "0"}, opencode2TestString("openai"), ctx),
			Allow, "")
		requireOpencode2Decision(t, policy.Decides([]string{key, "0"}, opencode2TestString("not-a-provider"), ctx),
			Refuse, ReasonValueOutsideDomain)
	}
}

func TestOpencode2WebsearchProviderKnownID(t *testing.T) {
	policy := opencode2TestPolicy()
	ctx := &PolicyContext{}
	path := []string{"websearch", "provider"}
	requireOpencode2Decision(t, policy.Decides(path, opencode2TestString("openai"), ctx), Allow, "")
	requireOpencode2Decision(t, policy.Decides(path, opencode2TestString("random"), ctx), Allow, "")
	requireOpencode2Decision(t, policy.Decides(path, opencode2TestBool(false), ctx), Allow, "")
	requireOpencode2Decision(t, policy.Decides(path, opencode2TestString("not-a-provider"), ctx),
		Refuse, ReasonValueOutsideDomain)
}

func TestOpencode2MCPNameGrammar(t *testing.T) {
	policy := opencode2TestPolicy()
	ctx := &PolicyContext{}
	for _, name := range []string{"srv", "srv_1", "a", strings.Repeat("a", 64)} {
		requireOpencode2Decision(t, policy.Decides([]string{"mcp", name}, opencode2TestObject(), ctx),
			Unreviewed, "")
	}
	for _, name := range []string{"", "Upper", "a b", strings.Repeat("a", 65)} {
		requireOpencode2Decision(t, policy.Decides([]string{"mcp", name}, opencode2TestObject(), ctx),
			Refuse, ReasonValueOutsideDomain)
	}
}

func TestOpencode2APIKeyRejectsFileAndUnterminatedReferences(t *testing.T) {
	policy := opencode2TestPolicy()
	ctx := &PolicyContext{}
	path := []string{"provider", "openai", "options", "apiKey"}
	requireOpencode2Decision(t, policy.Decides(path, opencode2TestString("{file:/etc/key}"), ctx),
		Refuse, ReasonUnauthorizedReference)
	requireOpencode2Decision(t, policy.Decides(path, opencode2TestString("${X_API_KEY"), ctx),
		Refuse, ReasonUnauthorizedReference)
	requireOpencode2Decision(t, policy.Decides(path, opencode2TestString("${X_API_KEY}"), ctx),
		AuthorizedReference, "")
}

func TestOpencode2CompactionBufferCanonicalPercent(t *testing.T) {
	policy := opencode2TestPolicy()
	ctx := &PolicyContext{}
	path := []string{"compaction", "buffer"}
	for _, value := range []string{"01%", "+1%", "1.5%", "1%"} {
		want := Allow
		if value != "1%" {
			want = Refuse
		}
		requireOpencode2Decision(t, policy.Decides(path, opencode2TestString(value), ctx), want,
			func() TransferRefusalReason {
				if want == Allow {
					return ""
				}
				return ReasonValueOutsideDomain
			}())
	}
}

func TestOpencode2ModalitiesRequiresInputOrOutput(t *testing.T) {
	policy := opencode2TestPolicy()
	ctx := &PolicyContext{}
	path := []string{"provider", "openai", "models", "gpt-4o", "modalities", "unknown", "0"}
	requireOpencode2Decision(t, policy.Decides(path, opencode2TestString("text"), ctx),
		Refuse, ReasonValueOutsideDomain)
}
