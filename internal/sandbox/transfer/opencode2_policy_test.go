package transfer

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/modelsdev"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
)

const opencode2ConfigPath = ".config/opencode/opencode.jsonc"

// opencode2Decide parses document and returns the policy's decision for the
// node at keyPath.
func opencode2Decide(t *testing.T, document string, declared map[string][]string, keyPath ...string) Decision {
	t.Helper()
	return opencode2DecideIn(t, TransferSeed, document, declared, keyPath...)
}

// opencode2DecideWith decides the node at keyPath of document under ctx, whose
// Document is set to the parsed document.
func opencode2DecideWith(t *testing.T, document string, ctx *PolicyContext, keyPath ...string) Decision {
	t.Helper()
	parsed, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(document), readback.MaxHashedBytes)
	require.NoError(t, err)
	node := lookupMember(parsed, keyPath...)
	require.NotNil(t, node, "no node at %v", keyPath)
	ctx.Document = parsed
	return opencode2TransferPolicy().Decides(keyPath, node, ctx)
}

func opencode2DecideIn(
	t *testing.T, direction Direction, document string, declared map[string][]string, keyPath ...string,
) Decision {
	t.Helper()
	parsed, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(document), readback.MaxHashedBytes)
	require.NoError(t, err)
	node := lookupMember(parsed, keyPath...)
	require.NotNil(t, node, "no node at %v", keyPath)
	ctx := &PolicyContext{
		Direction: direction, Document: parsed, DeclaredEnvVars: declared,
		LiteralPlaceholders: literalPlaceholders(declared),
	}
	return opencode2TransferPolicy().Decides(keyPath, node, ctx)
}

// literalPlaceholders marks every declared name as carrying the launcher's
// ${NAME} placeholder, as a seeded or learned declaration does.
func literalPlaceholders(declared map[string][]string) map[string]bool {
	literal := map[string]bool{}
	for name := range declared {
		literal[name] = true
	}
	return literal
}

// opencode2Value decides a top-level key holding the JSON value raw.
func opencode2Value(t *testing.T, key, raw string) Decision {
	t.Helper()
	return opencode2Decide(t, `{"`+key+`":`+raw+`}`, nil, key)
}

// opencode2Seed transfers document through the opencode2 policy.
func opencode2Seed(t *testing.T, document string, userPatterns ...string) TransferResult {
	t.Helper()
	return Transfer(TransferRequest{
		Path:            opencode2ConfigPath,
		Content:         []byte(document),
		Policy:          opencode2TransferPolicy(),
		Direction:       TransferSeed,
		UserPatterns:    patterns(t, userPatterns...),
		DeclaredEnvVars: map[string][]string{"OPENROUTER_API_KEY": {"openrouter.ai"}},
	})
}

// everyTopLevelKey authorizes each top-level key of document and everything
// below it through the user tier.
func everyTopLevelKey(t *testing.T, document string) []string {
	t.Helper()
	parsed, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(document), readback.MaxHashedBytes)
	require.NoError(t, err)
	keys := make([]string, 0, len(parsed.Root.Members))
	for _, member := range parsed.Root.Members {
		keys = append(keys, member.Key+".**")
	}
	return keys
}

func requireAllowed(t *testing.T, decision Decision, msgAndArgs ...any) {
	t.Helper()
	require.Equal(t, Allow, decision.Disposition, msgAndArgs...)
}

func requireRefused(t *testing.T, want TransferReason, decision Decision, msgAndArgs ...any) {
	t.Helper()
	// A missing declaration also names the secret it lacks, which its own tests check.
	if decision.Reason == ReasonDependencyMissing {
		decision.Binding = nil
	}
	require.Equal(t, Decision{Disposition: Refuse, Reason: want}, decision, msgAndArgs...)
}

func requireUncoveredSecret(t *testing.T, decision Decision) {
	t.Helper()
	require.Equal(t, Decision{
		Disposition: Refuse, Reason: ReasonWriteBackChanged, Meaning: uncoveredSecretMeaning,
	}, decision)
}

func TestOpencode2SchemaRow(t *testing.T) {
	t.Parallel()

	requireAllowed(t, opencode2Value(t, "$schema", `"https://opencode.ai/config.json"`))
	requireAllowed(t, opencode2Value(t, "$schema", `"https://v2.opencode.ai/config.json"`))
	requireRefused(t, ReasonValueOutsideDomain, opencode2Value(t, "$schema", `"https://example.com/config.json"`))
}

func TestOpencode2RendersAControlByteKeyAsAnUnnamedSegment(t *testing.T) {
	t.Parallel()

	result := opencode2Seed(t, `{"provider":{"bad\u001b]0;owned\u0007":{"options":{"apiKey":"${UNDECLARED}"}}},`+
		`"bad\u001b]0;owned\u0007":1}`)

	require.Equal(t, []string{"provider.<key 1>", "<key 2>"}, locations(result.Refusals))
	rendered := Render(opencode2ConfigPath, "opencode2", TransferSeed, result.Refusals)
	require.NotContains(t, rendered, "\x1b")
	require.NotContains(t, rendered, "\x07")
	require.NotContains(t, rendered, "owned")
}

func TestOpencode2BindsALiteralKeyWithoutABaseURLToTheSDKDefaultHost(t *testing.T) {
	t.Parallel()
	for provider, host := range map[string]string{
		"anthropic": "api.anthropic.com",
		"openai":    "api.openai.com",
		"google":    "generativelanguage.googleapis.com",
	} {
		result := opencode2Seed(t, `{"provider":{"`+provider+`":{"options":{"apiKey":"sk-literal-key1"}}}}`)

		require.Empty(t, result.Refusals, provider)
		require.Len(t, result.Credentials, 1, provider)
		require.Equal(t, []string{host}, result.Credentials[0].Hosts, provider)
		require.NotContains(t, string(result.Content), "sk-literal-key1", provider)
	}
}

func TestOpencode2ProviderIDGrammar(t *testing.T) {
	t.Parallel()
	for id, allowed := range map[string]bool{
		"openrouter": true, "my.local-llm": true,
		"302ai": false, "a_b": false, "A": false, "a" + strings.Repeat("b", 64): false,
		"a" + strings.Repeat("b", 63): true,
	} {
		decision := opencode2Decide(t, `{"provider":{"`+id+`":{}}}`, nil, "provider", id)

		if allowed {
			requireAllowed(t, decision, id)
		} else {
			requireRefused(t, ReasonValueOutsideDomain, decision, id)
		}
	}

	collision := opencode2Decide(t, `{"provider":{"a-b":{},"a.b":{}}}`, nil, "provider", "a-b")
	requireRefused(t, ReasonCredentialConflict, collision)
}

func TestOpencode2NPMFollowsTheProvider(t *testing.T) {
	t.Parallel()
	npm := func(provider, value string) Decision {
		return opencode2Decide(t, `{"provider":{"`+provider+`":{"npm":"`+value+`"}}}`, nil, "provider", provider, "npm")
	}

	requireAllowed(t, npm("openrouter", "@openrouter/ai-sdk-provider"))
	requireAllowed(t, npm("my-local", openAICompatibleNPM))
	requireRefused(t, ReasonValueOutsideDomain, npm("openrouter", "@ai-sdk/openai"))
	requireRefused(t, ReasonValueOutsideDomain, npm("my-local", "@ai-sdk/openai"))
	requireRefused(t, ReasonValueOutsideDomain, npm("my-local", "file:../../evil"))
}

func TestOpencode2BaseURLDomain(t *testing.T) {
	t.Parallel()
	baseURL := func(value string, keyed bool) Decision {
		options := `"baseURL":"` + value + `"`
		if keyed {
			options += `,"apiKey":"${OPENROUTER_API_KEY}"`
		}
		return opencode2Decide(t, `{"provider":{"p":{"options":{`+options+`}}}}`, nil,
			"provider", "p", "options", "baseURL")
	}

	for _, allowed := range []string{
		"https://api.example.com", "https://api.example.com/", "https://api.example.com/v1",
		"https://api.example.com/v1/", "https://openrouter.ai/api/v1",
		"http://127.0.0.1:8080/v1", "http://localhost:11434/v1", "http://[::1]/v1",
		"http://host.microsandbox.internal:4000/v1",
	} {
		requireAllowed(t, baseURL(allowed, true), allowed)
	}
	for _, refused := range []string{
		"https://user:pw@api.example.com/v1", "https://api.example.com/v1?key=x", "https://api.example.com/v1#x",
		"http://api.example.com/v1", "not a url", "ftp://api.example.com/v1",
		"https:///v1",
	} {
		requireRefused(t, ReasonValueOutsideDomain, baseURL(refused, true), refused)
	}
	requireAllowed(t, baseURL("http://models.lan/v1", false), "a keyless provider may use http")
	require.Equal(t, unreviewed(), baseURL("https://api.example.com/custom/path", true))
	require.Equal(t, unreviewed(), baseURL("http://models.lan/custom", false))
	requireRefused(t, ReasonUnauthorizedReference, baseURL("{env:BASE}", false))
}

func TestOpencode2ResolvesANameAnotherUnitMemberDeclares(t *testing.T) {
	t.Parallel()
	member, err := configdecode.ParseTransfer(configdecode.FormatJSON,
		[]byte(`{"provider":{"local":{"models":{"m1":{}}}}}`), readback.MaxHashedBytes)
	require.NoError(t, err)
	selecting := func(model string, unit ...*configdecode.TransferDocument) TransferResult {
		return Transfer(TransferRequest{
			Path: opencode2ConfigPath, Policy: opencode2TransferPolicy(), Direction: TransferSeed, UnitDocuments: unit,
			Content: []byte(`{"model":"` + model + `","enabled_providers":["local"],"websearch":{"provider":"local"}}`),
		})
	}

	require.Empty(t, selecting("local/m1", member).Refusals)
	require.Equal(t, []string{"model"}, locations(selecting("local/m2", member).Refusals))
	require.Len(t, selecting("local/m1").Refusals, 3, "without the member nothing declares the names")
}

func TestOpencode2ModelReferenceDomain(t *testing.T) {
	t.Parallel()
	const document = `{"provider":{"local":{"models":{"m1":{}}}},"model":%q}`
	model := func(value string) Decision {
		return opencode2Decide(t, strings.Replace(document, "%q", `"`+value+`"`, 1), nil, "model")
	}

	requireAllowed(t, model("local/m1"))
	requireAllowed(t, model("openrouter/aion-labs/aion-2.0"), "split at the first slash")
	requireAllowed(t, opencode2Decide(t, `{"small_model":"openai/gpt-4o"}`, nil, "small_model"))
	requireRefused(t, ReasonValueOutsideDomain, model("local/m2"))
	requireRefused(t, ReasonValueOutsideDomain, model("elsewhere/m1"))
	requireRefused(t, ReasonValueOutsideDomain, model("m1"), "no provider")
	requireRefused(t, ReasonValueOutsideDomain, model("Local/m1"), "provider outside the grammar")
	requireRefused(t, ReasonUnauthorizedReference, model("{env:MODEL}"))

	requireRefused(t, ReasonValueOutsideDomain,
		opencode2Decide(t, `{"provider":{"a/b":{}}}`, nil, "provider", "a/b"))
	requireAllowed(t, opencode2Decide(t, `{"enabled_providers":["openrouter","local"],"provider":{"local":{}}}`,
		nil, "enabled_providers"))
	result := opencode2Seed(t, `{"disabled_providers":["openrouter","nowhere"]}`)
	require.Equal(t, []TransferReason{ReasonUnsupportedPath}, reasons(result.Refusals))
}

func TestOpencode2PermissionRules(t *testing.T) {
	t.Parallel()
	rule := func(action, resource, effect string) string {
		return `{"action":"` + action + `","resource":"` + resource + `","effect":"` + effect + `"}`
	}
	v2 := func(rules ...string) TransferResult {
		return opencode2Seed(t, `{"permissions":[`+strings.Join(rules, ",")+`]}`)
	}

	require.Empty(
		t,
		v2(rule("read", "*.env", "deny"), rule("shell", "git status *", "ask"), rule("*", "*", "allow")).Refusals,
	)
	for _, action := range []string{
		"artifact_publish", "generate_image", "generate_video", "handoff", "machine_forward", "opencode_api",
		"opencode_list_mcp_events", "opencode_session_create", "opencode_session_interrupt",
		"opencode_session_move", "opencode_session_prompt", "opencode_session_rename",
		"opencode_watch_mcp_event",
	} {
		require.Empty(t, v2(rule(action, "*", "allow")).Refusals, action)
		require.Empty(t, opencode2Seed(t, `{"permission":{"`+action+`":"allow"}}`).Refusals, action)
		require.Empty(t, opencode2Seed(t, `{"permission":{"`+action+`":{"*":"ask"}}}`).Refusals, action)
	}
	for _, action := range []string{"mcp.use", "plugin.use", "integration.connect", "made_up", "bash"} {
		require.Equal(
			t,
			[]TransferReason{ReasonUnsupportedPath},
			reasons(v2(rule(action, "*", "allow")).Refusals),
			action,
		)
	}
	require.Equal(t, []TransferReason{ReasonUnsupportedPath}, reasons(v2(rule("read", "*", "sometimes")).Refusals))
	for _, resource := range []string{"{env:HOME}", "a}b", "$HOME/*", "line\nbreak"} {
		require.NotEmpty(t, v2(rule("read", strings.ReplaceAll(resource, "\n", `\n`), "deny")).Refusals, resource)
	}
	require.Equal(t, []TransferReason{ReasonValueOutsideDomain},
		reasons(v2(`{"action":"read","resource":"*","effect":"deny","extra":1}`).Refusals))
	require.Equal(
		t,
		[]TransferReason{ReasonValueOutsideDomain},
		reasons(v2(`{"action":"read","effect":"deny"}`).Refusals),
	)

	v1 := opencode2Seed(t, `{"permission":{"*":"allow","bash":{"git *":"allow","rm *":"deny"},`+
		`"read":{"*":"allow","*.env":"deny","**/secrets/**":"deny"},"write":"ask","patch":"ask","task":"allow"}}`)
	require.Empty(t, v1.Refusals)
	content := string(v1.Content)
	for _, pair := range [][2]string{{`"git *"`, `"rm *"`}, {`"write"`, `"patch"`}} {
		first, second := strings.Index(content, pair[0]), strings.Index(content, pair[1])
		require.NotEqual(t, -1, first, "%s is kept", pair[0])
		require.NotEqual(t, -1, second, "%s is kept", pair[1])
		require.Less(t, first, second, "v1 order is kept")
	}
	for _, refused := range []string{`{"todowrite":"allow"}`, `{"read":"maybe"}`, `{"read":{"${X}":"deny"}}`, `"allow"`} {
		require.NotEmpty(t, opencode2Seed(t, `{"permission":`+refused+`}`).Refusals, refused)
	}
}

// The rules summary says what opencode2 does without the ruleset: the blanket
// default, plus the grant that only an allow rule naming an explicit action
// stands up.
func TestOpencode2RulesDefault(t *testing.T) {
	t.Parallel()
	rulesDefault := func(rules string) string {
		document := parsedEffect(t, `{"permissions":`+rules+`}`)
		return opencode2RulesDefault(lookupMember(document, "permissions").Elements)
	}

	for name, test := range map[string]struct {
		rules string
		want  string
	}{
		"no rules":                 {rules: `[]`, want: ""},
		"a rule without an action": {rules: `[{"effect":"deny"}]`, want: ""},
		"a named explicit action": {
			rules: `[{"action":"handoff"}]`,
			want:  "opencode2 grants it only when an allow rule names it",
		},
		"an actionless rule before a named explicit action": {
			rules: `[{"effect":"deny"},{"action":"handoff"}]`,
			want:  "opencode2 grants it only when an allow rule names it",
		},
		"a non-string action after a named explicit action": {
			rules: `[{"action":"handoff"},{"action":5}]`,
			want:  "opencode2 grants it only when an allow rule names it",
		},
		"a wildcard rule": {
			rules: `[{"action":"*"}]`,
			want: "opencode2 allows it, and asks before it reads a .env file; it grants " +
				"`artifact_publish` and `handoff` only when an allow rule names them",
		},
		"an ordinary action beside a named explicit action": {
			rules: `[{"action":"edit"},{"action":"handoff"}]`,
			want: "opencode2 allows it, and asks before it reads a .env file; it grants " +
				"`handoff` only when an allow rule names it",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if diff := cmp.Diff(test.want, rulesDefault(test.rules)); diff != "" {
				t.Errorf("opencode2RulesDefault(%s) mismatch (-want +got):\n%s", test.rules, diff)
			}
		})
	}
}

// A rule value that is no known effect word: a reference falls back to the
// otherwise effect the caller names, whatever it is.
func TestOpencode2RuleValueEffectFallsBackToOtherwise(t *testing.T) {
	t.Parallel()
	for name, node := range map[string]*configdecode.TransferValue{
		"a string reference": {Kind: configdecode.TransferString, Scalar: "{env:FOO}"},
		"a number":           {Kind: configdecode.TransferNumber},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if diff := cmp.Diff(EffectHarmless, opencode2RuleValueEffect("edit", node, harmless).kind); diff != "" {
				t.Errorf("opencode2RuleValueEffect mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// The permission actions that only opencode2's `policies` setting knows stay
// outside the reviewed permission vocabulary: a `permissions` rule naming one
// refuses, whichever effect it carries, and the v1 `permission` map keeps it
// where the unknown keys live.
func TestOpencode2PoliciesOnlyPermissionActionsStayOutside(t *testing.T) {
	t.Parallel()
	for _, action := range []string{
		"provider.use", "tool.use", "skill.use", "websearch.use", "experimental.tool.auto",
		"experimental.permission.save", "experimental.server.pair",
	} {
		for _, effect := range []string{"allow", claudePermissionDeny} {
			rule := `{"action":"` + action + `","resource":"*","effect":"` + effect + `"}`
			require.Equal(
				t,
				[]TransferReason{ReasonUnsupportedPath},
				reasons(opencode2Seed(t, `{"permissions":[`+rule+`]}`).Refusals),
				action,
			)
		}
		require.Equal(
			t,
			[]TransferReason{ReasonUnsupportedPath},
			reasons(opencode2Seed(t, `{"permission":{"`+action+`":"deny"}}`).Refusals),
			action,
		)
	}
}

func TestOpencode2FiniteDomains(t *testing.T) {
	t.Parallel()
	model := func(member, raw string) TransferResult {
		return opencode2Seed(t, `{"provider":{"local":{"models":{"m":{`+member+`:`+raw+`}}}}}`)
	}
	for member, cases := range map[string]map[string]bool{
		`"attachment"`:  {`true`: true, `"yes"`: false},
		`"tool_call"`:   {`false`: true, `1`: false},
		`"cost"`:        {`{"input":0,"output":1000,"cache_read":0.5}`: true, `{"input":1000.5}`: false, `{"input":-1}`: false},
		`"limit"`:       {`{"context":100000000,"output":0}`: true, `{"context":100000001}`: false, `{"output":1.5}`: false},
		`"modalities"`:  {`{"input":["text","image"],"output":["text"]}`: true, `{"input":["smell"]}`: false},
		`"interleaved"`: {`true`: true, `{"field":"reasoning_details"}`: true, `false`: false, `{"field":"x"}`: false},
		`"family"`:      {`"gpt"`: true, `"no-such-family"`: false},
		`"name"`:        {`"Local model"`: true, `"` + strings.Repeat("n", 65) + `"`: false, `"tab\there"`: false},
	} {
		for raw, allowed := range cases {
			require.Equal(t, allowed, len(model(member, raw).Refusals) == 0, "%s: %s", member, raw)
		}
	}
	for key, cases := range map[string]map[string]bool{
		"share":         {`"manual"`: true, `"auto"`: true, `"disabled"`: true, `"bogus"`: false},
		"default_agent": {`"build"`: true, `"plan"`: true, `"no-such-agent"`: false, `"explore"`: false},
		"shell":         {`"bash"`: true, `"/bin/zsh"`: true, `"/usr/bin/fish"`: true, `"/opt/whatever --token x"`: false, `"/usr/local/bin/bash"`: false},
		"snapshot":      {`true`: true, `"yes"`: false},
		"formatter":     {`false`: true, `{"x":{"command":["y"]}}`: false},
		"automations":   {`true`: true, `false`: true, `"yes"`: false, `1`: false},
		"lsp":           {`true`: true, `{}`: false},
		"compaction":    {`{"auto":true,"prune":false,"reserved":123456}`: true, `{"buffer":"10%"}`: true, `{"buffer":"100%"}`: false, `{"reserved":1000001}`: false, `{"reserved":"0%"}`: false},
		"websearch":     {`{"provider":"random"}`: true, `{"provider":false}`: true, `{"provider":"openrouter"}`: true, `{"provider":"bogus"}`: false, `{"provider":true}`: false},
	} {
		for raw, allowed := range cases {
			result := opencode2Seed(t, `{"`+key+`":`+raw+`}`)
			require.Equal(t, allowed, len(result.Refusals) == 0, "%s: %s → %v", key, raw, reasons(result.Refusals))
		}
	}
}

func TestOpencode2ExcludedPaths(t *testing.T) {
	t.Parallel()
	declared := map[string][]string{"OPENROUTER_API_KEY": {"openrouter.ai"}, "ELSEWHERE_KEY": {"api.example.com"}}
	apiKey := func(raw string) Decision {
		return opencode2Decide(t, `{"provider":{"openrouter":{"options":{"apiKey":`+raw+`}}}}`, declared,
			"provider", "openrouter", "options", "apiKey")
	}

	require.Equal(t, StaticCredential, apiKey(`"sk-or-v1-abcdef"`).Disposition)
	require.Equal(
		t,
		StaticCredential,
		apiKey(`"deny"`).Disposition,
		"an enum-looking key is a credential, never a domain value",
	)
	requireRefused(t, ReasonCredentialUnclassified, apiKey(`1234`))
	requireRefused(t, ReasonCredentialUnclassified, apiKey(`true`))
	require.Equal(t, AuthorizedReference, apiKey(`"${OPENROUTER_API_KEY}"`).Disposition)
	require.Equal(t, AuthorizedReference, apiKey(`"{env:OPENROUTER_API_KEY}"`).Disposition)
	requireRefused(t, ReasonDependencyMissing, apiKey(`"${UNDECLARED}"`))
	requireRefused(t, ReasonCredentialConflict, apiKey(`"${ELSEWHERE_KEY}"`))
	requireUncoveredSecret(t, opencode2DecideIn(t, TransferWriteBack,
		`{"provider":{"openrouter":{"options":{"apiKey":"${ELSEWHERE_KEY}"}}}}`, declared,
		"provider", "openrouter", "options", "apiKey"))
	for _, form := range []string{`"{file:/etc/key}"`, `"prefix ${OPENROUTER_API_KEY}"`, `"${OPENROUTER_API_KEY"`} {
		requireRefused(t, ReasonUnauthorizedReference, apiKey(form), form)
	}
	requireAllowed(t, apiKey(`""`), "an empty key holds no credential")
	lmstudio := opencode2Decide(t, `{"provider":{"lmstudio":{"options":{"apiKey":"k"}}}}`, nil,
		"provider", "lmstudio", "options", "apiKey")
	require.Equal(t, []string{"127.0.0.1"}, lmstudio.Binding.Hosts, "the catalogue host loses its port")
	requireRefused(t, ReasonCredentialUnclassified,
		opencode2Decide(t, `{"provider":{"azure":{"options":{"apiKey":"sk-x"}}}}`, nil,
			"provider", "azure", "options", "apiKey"), "no endpoint host: never an any-host scope")
	for provider, host := range map[string]string{
		"anthropic": "api.anthropic.com", "openai": "api.openai.com", "google": "generativelanguage.googleapis.com",
	} {
		decision := opencode2Decide(t, `{"provider":{"`+provider+`":{"options":{"apiKey":"k"}}}}`, nil,
			"provider", provider, "options", "apiKey")
		require.Equal(t, StaticCredential, decision.Disposition, provider)
		require.Equal(t, []string{host}, decision.Binding.Hosts, "the reviewed SDK default host for %s", provider)
	}
	proxied := opencode2Decide(t,
		`{"provider":{"anthropic":{"options":{"baseURL":"https://proxy.example/v1","apiKey":"k"}}}}`, nil,
		"provider", "anthropic", "options", "apiKey")
	require.Equal(t, []string{"proxy.example"}, proxied.Binding.Hosts, "a baseURL wins over the SDK default")
	require.Equal(t, StaticCredential, opencode2Decide(t,
		`{"provider":{"openai":{"options":{"baseURL":"https://api.openai.com/v1","apiKey":"sk-x"}}}}`, nil,
		"provider", "openai", "options", "apiKey").Disposition)

	for _, document := range []string{
		`{"mcp":{"srv":{"oauth":{"clientSecret":"y"}}}}`,
		`{"mcp":{"srv":{"environment":{"A":"b"}}}}`,
		`{"provider":{"p":{"options":{"headers":{"A":"b"}}}}}`,
		`{"provider":{"p":{"options":{"secretToken":"b"}}}}`,
		`{"provider":{"p":{"models":{"m":{"headers":{"A":"b"}}}}}}`,
		`{"provider":{"p":{"models":{"m":{"options":{"apiKey":"b"}}}}}}`,
		// An empty table passes the shape rules, so only the path refuses it.
		`{"provider":{"p":{"options":{"headers":{}}}}}`,
		`{"provider":{"p":{"models":{"m":{"headers":{}}}}}}`,
	} {
		result := opencode2Seed(t, document, everyTopLevelKey(t, document)...)
		require.Equal(t, []TransferReason{ReasonExcludedPath}, reasons(result.Refusals), document)
	}
	for _, document := range []string{
		`{"mcp":{"srv":{"headers":{}}}}`,
		`{"mcp":{"srv":{"oauth":{}}}}`,
		`{"mcp":{"servers":{"srv":{"oauth":true}}}}`,
	} {
		result := opencode2Seed(t, document, "mcp.**")
		require.Equal(t, []TransferReason{ReasonValueOutsideDomain}, reasons(result.Refusals), document)
	}
}

func TestOpencode2UnreviewedPaths(t *testing.T) {
	t.Parallel()
	for _, document := range []string{
		`{"provider":{"p":{"options":{"timeout":30000}}}}`,
		`{"provider":{"p":{"models":{"m":{"options":{"reasoningEffort":"high"}}}}}}`,
		`{"provider":{"p":{"settings":{}}}}`,
		`{"plugins":["opencode-plugin@1.2.3"]}`,
		`{"mcp":{"remote":{"type":"remote","url":"https://mcp.example.com/mcp"}}}`,
		`{"mcp":{"oauth":{"type":"remote"}}}`,
		`{"agent":{"reviewer":{"prompt":"x"}}}`,
		`{"command":{"test":{"template":"x"}}}`,
		`{"instructions":["AGENTS.md"]}`,
		`{"unknown_top_level":1}`,
	} {
		refused := opencode2Seed(t, document)
		require.Equal(t, []TransferReason{ReasonUnsupportedPath}, reasons(refused.Refusals), document)

		authorized := opencode2Seed(t, document, everyTopLevelKey(t, document)...)
		require.Empty(t, authorized.Refusals, document)
	}
	for _, selector := range []string{`"file:///tmp/x.js"`, `"git+https://x/y"`, `"./local"`, `"pkg@^1.0.0"`, `{"package":"x"}`} {
		result := opencode2Seed(t, `{"plugins":[`+selector+`]}`, "plugins.**")
		require.Equal(t, []TransferReason{ReasonValueOutsideDomain}, reasons(result.Refusals), selector)
	}
	require.Equal(t, []TransferReason{ReasonValueOutsideDomain},
		reasons(opencode2Seed(t, `{"mcp":{"Bad Name":{}}}`, "mcp.**").Refusals))
}

func TestOpencode2FileSet(t *testing.T) {
	t.Parallel()
	policy := opencode2TransferPolicy()

	require.True(t, policy.FileSupported(".config/opencode/opencode.json"))
	require.True(t, policy.FileSupported(".config/opencode/opencode.jsonc"))
	for _, name := range []string{"config.json", "opencode-model.json", "opencode.json5", "opencode.yaml"} {
		require.False(t, policy.FileSupported(".config/opencode/"+name), name)
		result := Transfer(TransferRequest{
			Path:      ".config/opencode/" + name,
			Content:   []byte(`{}`),
			Policy:    opencode2TransferPolicy(),
			Direction: TransferSeed,
		})
		require.Equal(t, []TransferReason{ReasonUnsupportedFile}, reasons(result.Refusals), name)
	}
	require.Equal(t, "v2.7.0", policy.HarnessVersion())
	require.Equal(t, "opencode2", policy.Name())
}

func TestOpencode2V1V2PairsAreAmbiguous(t *testing.T) {
	t.Parallel()
	for _, document := range []string{
		`{"permission":{"read":"allow"},"permissions":[]}`,
		`{"plugin":[],"plugins":[]}`,
		`{"snapshot":true,"snapshots":true}`,
		`{"compaction":{"reserved":1,"buffer":2}}`,
	} {
		result := opencode2Seed(t, document, everyTopLevelKey(t, document)...)

		require.Equal(t, []TransferReason{ReasonAmbiguousDocument, ReasonAmbiguousDocument},
			reasons(result.Refusals), document)
	}

	for v1, v2 := range map[string]string{
		"permission.read": "permissions.read", "plugin": "plugins", "snapshots": "snapshots",
		"compaction.reserved": "compaction.buffer", "mcp.github": "mcp.servers.github",
		"mcp.context7": "mcp.servers.context7",
	} {
		got, ok := opencode2Spelling(strings.Split(v1, "."))
		require.True(t, ok, v1)
		require.Equal(t, strings.Split(v2, "."), got)
	}
	_, ok := opencode2Spelling([]string{"share"})
	require.False(t, ok)
	require.Len(t, opencode2TransferPolicy().SpellingPairs(), 6)
	// config.json is the v1 name opencode2 no longer reads (see the transfer
	// spec's v2.6.6 record): it is outside the unit.
	require.False(t, opencode2TransferPolicy().UnitMember(".config/opencode/config.json"))
	require.False(t, opencode2TransferPolicy().UnitMember(".config/opencode/opencode-model.json"))
}

func TestOpencode2ShapeRulesAddRefusals(t *testing.T) {
	t.Parallel()
	for _, document := range []string{
		`{"provider":{"p":{"name":"sk-live-abcdefghijklmnopqrstuvwxyz0123"}}}`,
		`{"permissions":[{"action":"shell","resource":"curl -H 'Authorization: Bearer sk-live-abcdefghijklmnopqrstuvwx' *","effect":"allow"}]}`,
		`{"provider":{"p":{"options":{"baseURL":"https://sk-live-abcdefghijklmnopqrstuvwxyz0123.example.com/v1"}}}}`,
		`{"permission":{"shell":{"curl -H 'Authorization: Bearer sk-live-abcdefghijklmnopqrstuvwx' *":"allow"}}}`,
	} {
		result := opencode2Seed(t, document)

		require.Equal(t, []TransferReason{ReasonExcludedPath}, reasons(result.Refusals), document)
	}
}

func TestOpencode2G4AndConsentRows(t *testing.T) {
	t.Parallel()
	policy := opencode2TransferPolicy()
	for path, want := range map[string]CompareMode{
		"permission":                       CompareOrderedGroup,
		"permissions":                      CompareOrderedGroup,
		"agent.reviewer.permission":        CompareOrderedGroup,
		"agent.reviewer.permissions":       CompareOrderedGroup,
		"provider.p.npm":                   CompareExact,
		"provider.p.options.baseURL":       CompareEndpoint,
		"provider.p.options.apiKey":        CompareExact,
		"plugin":                           CompareExact,
		"plugins":                          CompareExact,
		"shell":                            CompareExact,
		"mcp":                              CompareExact,
		"mcp.srv.url":                      CompareExact,
		"share":                            CompareNone,
		"default_agent":                    CompareExact,
		"formatter":                        CompareExact,
		"automations":                      CompareExact,
		"lsp":                              CompareNone,
		"model":                            CompareNone,
		"provider.p.name":                  CompareNone,
		"provider.p.models.m.limit.output": CompareNone,
		"agent.reviewer.prompt":            CompareNone,
	} {
		require.Equal(t, want, policy.Compare(strings.Split(path, ".")), path)
	}

	const document = `{"provider":{"local":{"options":{"baseURL":"https://models.example.com/v1","apiKey":"sk"}}},` +
		`"model":"openrouter/aion-labs/aion-2.0","small_model":"local/m","websearch":{"provider":"openrouter"}}`
	consent := func(keyPath ...string) (Consent, bool) {
		parsed, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(document), readback.MaxHashedBytes)
		require.NoError(t, err)
		ctx := &PolicyContext{Direction: TransferWriteBack, Document: parsed, DeclaredEnvVars: nil}
		return opencode2WriteBackPolicy(t).Consent(keyPath, lookupMember(parsed, keyPath...), ctx)
	}
	for keyPath, want := range map[string]Consent{
		"provider.local":                {Kind: ConsentProvider, Provider: "local", Host: "models.example.com"},
		"provider.local.options.apiKey": {Kind: ConsentAPIKey, Provider: "local", Host: "models.example.com"},
		"model":                         {Kind: ConsentProvider, Provider: "openrouter"},
		"small_model":                   {Kind: ConsentProvider, Provider: "local"},
		"websearch.provider":            {Kind: ConsentProvider, Provider: "openrouter"},
	} {
		got, ok := consent(strings.Split(keyPath, ".")...)
		require.True(t, ok, keyPath)
		require.Equal(t, want, got, keyPath)
	}
	_, ok := consent("provider", "local", "options", "baseURL")
	require.False(t, ok)

	for _, raw := range []string{`false`, `"random"`} {
		parsed, err := configdecode.ParseTransfer(
			configdecode.FormatJSON,
			[]byte(`{"websearch":{"provider":`+raw+`}}`),
			readback.MaxHashedBytes,
		)
		require.NoError(t, err)
		_, ok := opencode2WriteBackPolicy(
			t,
		).Consent([]string{"websearch", "provider"}, lookupMember(parsed, "websearch", "provider"),
			&PolicyContext{Direction: TransferWriteBack, Document: parsed, DeclaredEnvVars: nil})
		require.False(t, ok, raw)
	}
}

// previousModelProvider names the launch config's model provider only from a
// string reference that carries one; every other shape names nothing.
func TestOpencode2PreviousModelProviderNamesAProviderOnlyFromAStringReference(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		keyPath []string
		current string
		want    string
		found   bool
	}{
		"a missing launch config": {
			keyPath: []string{"model"}, current: "", want: "", found: false,
		},
		"a model that is not a string": {
			keyPath: []string{"model"}, current: `{"model":5}`, want: "", found: false,
		},
		"an empty model reference": {
			keyPath: []string{"model"}, current: `{"model":""}`, want: "", found: false,
		},
		"a model reference": {
			keyPath: []string{"model"}, current: `{"model":"openai/gpt-4o"}`, want: "openai", found: true,
		},
		"a model id with slashes": {
			keyPath: []string{"model"},
			current: `{"model":"openrouter/anthropic/claude-fable-5"}`, want: "openrouter", found: true,
		},
		"a small model reference": {
			keyPath: []string{"small_model"}, current: `{"small_model":"openai/gpt-4o-mini"}`,
			want: "openai", found: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var current *configdecode.TransferDocument
			if test.current != "" {
				current = parsedEffect(t, test.current)
			}
			provider, found := previousModelProvider(test.keyPath, &PolicyContext{Current: current})
			require.Equal(t, test.want, provider)
			require.Equal(t, test.found, found)
		})
	}

	provider, found := previousModelProvider([]string{"model"}, nil)
	require.Empty(t, provider, "a nil context names no previous provider")
	require.False(t, found)
}

func TestOpencode2RefusesIdentitiesAsCredentialHelpers(t *testing.T) {
	t.Parallel()
	const commandIdentity = `{"type":"command","name":"Acme","command":["print-token"]}`
	const oidcIdentity = `{"type":"oidc","name":"Acme","issuer":"https://id.example.com","client_id":"id",` +
		`"client_secret":"secret"}`
	for name, document := range map[string]string{
		"command": `{"identities":{"acme":` + commandIdentity + `}}`,
		"oidc":    `{"identities":{"acme":` + oidcIdentity + `}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			seed := opencode2Seed(t, document)
			require.Equal(t, []TransferReason{ReasonExcludedPath}, reasons(seed.Refusals))
			require.Empty(t, seed.Content)
			require.Empty(t, seed.Declarable, "the user may not authorize an identity")

			authorized := opencode2Seed(t, document, "identities.**")
			require.Equal(t, []TransferReason{ReasonExcludedPath}, reasons(authorized.Refusals))

			parsed := parsedEffect(t, document)
			decision := opencode2TransferPolicy().Decides(
				[]string{"identities", "acme"}, lookupMember(parsed, "identities", "acme"),
				&PolicyContext{Direction: TransferSeed, Document: parsed},
			)
			require.True(t, decision.CredentialHelper)
		})
	}
}

func TestOpencode2IdentityEffectFollowsOnlyTheMatchingEntry(t *testing.T) {
	t.Parallel()
	document := parsedEffect(t, `{"identities":{`+
		`"acme":{"type":"command","name":"Acme","command":["print-token"]},`+
		`"sso":{"type":"oidc","name":"SSO","issuer":"https://id.example.com","client_id":"x"},`+
		`"untyped":{"name":"No type"}}}`)

	for _, test := range []struct {
		keyPath []string
		effect  EffectKind
	}{
		{[]string{"identities"}, EffectRunsProgram},
		{[]string{"identities", "acme"}, EffectRunsProgram},
		{[]string{"identities", "sso"}, EffectUndecided},
		{[]string{"identities", "untyped"}, EffectUndecided},
		{[]string{"identities", "missing"}, EffectUndecided},
	} {
		node := lookupMember(document, test.keyPath...)
		if node == nil {
			node = &configdecode.TransferValue{Kind: configdecode.TransferObject}
		}
		require.Equal(t, test.effect, identityEffect(test.keyPath, node, document).kind, test.keyPath)
	}
	require.Equal(t, EffectUndecided, identityEffect(
		[]string{"identities"}, nil, parsedEffect(t, `{}`)).kind)
	require.Equal(t, EffectUndecided, identityEffect(nil, nil, nil).kind)
	require.Equal(t, EffectUndecided, identityEntryEffect(nil).kind)
}

// The identity settings opencode2 v2.7.0 adds to providers and remote MCP
// servers name an identities entry, so they refuse like the identities table
// itself, and the user tier may not authorize them.
func TestOpencode2RefusesIdentitySettingsAsCredentialHelpers(t *testing.T) {
	t.Parallel()
	const remote = `{"type":"remote","url":"https://mcp.example.com/mcp","identity":"acme"}`
	for name, testCase := range map[string]struct {
		document    string
		keyPath     []string
		userPattern string
	}{
		"native provider": {
			document:    `{"providers":{"gw":{"name":"GW","identity":"acme"}}}`,
			keyPath:     []string{"providers", "gw", "identity"},
			userPattern: "providers.gw.**",
		},
		"legacy provider": {
			document:    `{"provider":{"gw":{"name":"GW","identity":"acme"}}}`,
			keyPath:     []string{"provider", "gw", "identity"},
			userPattern: "provider.gw.**",
		},
		"native MCP server": {
			document:    `{"mcp":{"servers":{"jira":` + remote + `}}}`,
			keyPath:     []string{"mcp", "servers", "jira", "identity"},
			userPattern: "mcp.servers.jira.**",
		},
		"legacy MCP server": {
			document:    `{"mcp":{"jira":` + remote + `}}`,
			keyPath:     []string{"mcp", "jira", "identity"},
			userPattern: "mcp.jira.**",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			seed := opencode2Seed(t, testCase.document)
			require.Equal(t, []TransferReason{ReasonExcludedPath}, reasons(seed.Refusals))
			require.Empty(t, seed.Content)
			require.Empty(t, seed.Declarable, "the user may not authorize an identity setting")

			authorized := opencode2Seed(t, testCase.document, testCase.userPattern)
			require.Equal(t, []TransferReason{ReasonExcludedPath}, reasons(authorized.Refusals))

			parsed := parsedEffect(t, testCase.document)
			decision := opencode2TransferPolicy().Decides(
				testCase.keyPath, lookupMember(parsed, testCase.keyPath...),
				&PolicyContext{Direction: TransferSeed, Document: parsed},
			)
			require.True(t, decision.CredentialHelper)
		})
	}
}

// TestOpencode2WriteBackNeverSavesAnIdentitySetting: the write-back leaves an
// identity setting out like an identities entry, and refuses the whole save
// when a saved pattern covers the change.
func TestOpencode2WriteBackNeverSavesAnIdentitySetting(t *testing.T) {
	t.Parallel()
	const baselineServer = `{"type":"remote","url":"https://mcp.example.com/mcp","identity":"acme"}`

	unchanged := writeBackOf(t,
		`{"model":"openai/gpt-5","mcp":{"servers":{"jira":`+baselineServer+`}}}`,
		`{"model":"openai/gpt-5-mini","mcp":{"servers":{"jira":`+baselineServer+`}}}`)
	require.Empty(t, unchanged.Refusals)
	require.Equal(t, [][]string{{"model"}}, unchanged.Changes)
	require.NotContains(t, savedEffect(t, unchanged), "acme")

	changedServer := strings.Replace(baselineServer, `"acme"`, `"other"`, 1)
	changed := writeBackOf(t,
		`{"model":"openai/gpt-5","mcp":{"servers":{"jira":`+baselineServer+`}}}`,
		`{"model":"openai/gpt-5","mcp":{"servers":{"jira":`+changedServer+`}}}`)
	require.Empty(t, changed.Refusals)
	require.Empty(t, changed.Changes)
	require.NotEmpty(t, changed.LeftOut)
	require.NotContains(t, savedEffect(t, changed), "other")

	covered := writeBackOf(t,
		`{"mcp":{"servers":{"jira":`+baselineServer+`}}}`,
		`{"mcp":{"servers":{"jira":`+changedServer+`}}}`,
		"mcp.servers.jira.identity")
	require.Equal(t, []TransferReason{ReasonWriteBackChanged}, refusalReasons(covered))

	const baselineProvider = `{"providers":{"gw":{"name":"GW","identity":"acme"}}}`
	providerChange := strings.Replace(baselineProvider, `"acme"`, `"other"`, 1)
	providerCovered := writeBackOf(t, baselineProvider, providerChange)
	require.Empty(t, providerCovered.Refusals)
	require.Empty(t, providerCovered.Changes)
	require.NotEmpty(t, providerCovered.LeftOut)
	require.NotContains(t, savedEffect(t, providerCovered), "other")
	// The whole providers table is held on write-back, so a covered identity
	// change refuses the save through the table's own checks.
	require.NotEmpty(t, refusalReasons(
		writeBackOf(t, baselineProvider, providerChange, "providers.gw.**")))

	const baselineLegacyProvider = `{"provider":{"gw":{"name":"GW","identity":"acme"}}}`
	legacyProviderChange := strings.Replace(baselineLegacyProvider, `"acme"`, `"other"`, 1)
	legacyProvider := writeBackOf(t, baselineLegacyProvider, legacyProviderChange)
	require.Empty(t, legacyProvider.Refusals)
	require.Empty(t, legacyProvider.Changes)
	require.NotEmpty(t, legacyProvider.LeftOut)
	require.NotContains(t, savedEffect(t, legacyProvider), "other")
	if identity := settingByPath(legacyProvider.Settings, "provider", "gw", "identity"); identity != nil {
		require.False(t, identity.Selectable, "a credential helper cannot be chosen")
	}
	// A saved pattern covers the legacy change like the reviewed paths', so it
	// refuses the save.
	require.Equal(t, []TransferReason{ReasonWriteBackChanged}, refusalReasons(
		writeBackOf(t, baselineLegacyProvider, legacyProviderChange, "provider.gw.**")))
}

// The identity placeholder opencode2 v2.7.0 fills into request headers is a
// reference the transfer cannot authorize: wherever its value would otherwise
// be taken over, a header or key holding it refuses.
func TestOpencode2RefusesAnIdentityPlaceholderInAProviderKey(t *testing.T) {
	t.Parallel()

	requireRows(t, []opencode2Row{
		{
			`{"providers":{"openai":{"settings":{"apiKey":"Bearer {identity:acme}"}}}}`,
			"providers.openai.settings.apiKey", refusedAs(ReasonUnauthorizedReference),
		},
		{
			`{"providers":{"openai":{"settings":{"apiKey":"{identity:acme}"}}}}`,
			"providers.openai.settings.apiKey", refusedAs(ReasonUnauthorizedReference),
		},
		{
			`{"provider":{"openai":{"options":{"apiKey":"Bearer {identity:acme}"}}}}`,
			"provider.openai.options.apiKey", refusedAs(ReasonUnauthorizedReference),
		},
	})
}

func TestOpencode2WriteBackNeverSavesAnIdentity(t *testing.T) {
	t.Parallel()
	const baseline = `{"model":"openai/gpt-5","identities":{"acme":{"type":"command","name":"Acme",` +
		`"command":["print-token"]}}}`
	const changed = `{"model":"openai/gpt-5","identities":{"acme":{"type":"command","name":"Acme",` +
		`"command":["print-other"]}}}`

	unchanged := writeBackOf(t, baseline, strings.Replace(baseline, `"openai/gpt-5"`, `"openai/gpt-5-mini"`, 1))
	require.Empty(t, unchanged.Refusals)
	require.Equal(t, [][]string{{"model"}}, unchanged.Changes)
	require.NotContains(t, savedEffect(t, unchanged), "print-token")

	changedResult := writeBackOf(t, baseline, changed)
	require.Empty(t, changedResult.Refusals)
	require.Empty(t, changedResult.Changes)
	require.NotEmpty(t, changedResult.LeftOut)
	require.NotContains(t, savedEffect(t, changedResult), "print-other")

	added := writeBackOf(t, `{"model":"openai/gpt-5"}`, `{"model":"openai/gpt-5-mini","identities":{"acme":`+
		`{"type":"command","name":"Acme","command":["print-token"]}}}`)
	require.Empty(t, added.Refusals)
	require.Equal(t, [][]string{{"model"}}, added.Changes)
	require.NotEmpty(t, added.LeftOut)

	covered := writeBackOf(t, baseline, changed, "identities.**")
	require.Equal(t, []TransferReason{ReasonWriteBackChanged}, refusalReasons(covered))
	require.Nil(t, covered.Effect)
}

func TestOpencode2WriteBackLeavesOutShareAndLSPChanges(t *testing.T) {
	t.Parallel()
	policy := opencode2WriteBackPolicy(t)
	baseline, refusal := UnitEffect(policy, []UnitFile{{
		Path: opencode2ConfigPath, Content: []byte(`{"share":"manual","lsp":true,"compaction":{"auto":true}}`),
	}})
	require.Nil(t, refusal)
	fingerprint, err := FingerprintEffect(policy, baseline)
	require.NoError(t, err)

	result := WriteBack(WriteBackRequest{
		Policy: policy, Baseline: fingerprint,
		Files: []UnitFile{{
			Path:    opencode2ConfigPath,
			Content: []byte(`{"share":"auto","lsp":false,"compaction":{"auto":false}}`),
		}},
	})

	require.Empty(t, result.Refusals)
	require.Equal(t, [][]string{{"compaction", "auto"}}, result.Changes)
	require.ElementsMatch(t, []string{"share", "lsp"}, result.LeftOut)
}

func TestOpencode2AutomationsIsHeldOnWriteBack(t *testing.T) {
	t.Parallel()

	for name, test := range map[string]struct{ baseline, candidate string }{
		"added":   {`{}`, `{"automations":true}`},
		"changed": {`{"automations":false}`, `{"automations":true}`},
		"removed": {`{"automations":false}`, `{}`},
	} {
		result := writeBackOf(t, test.baseline, test.candidate)

		require.Equal(t, []TransferReason{ReasonWriteBackChanged}, refusalReasons(result), name)
	}
}

func TestOpencode2IntegrationConsentOnlyNamesReviewedRootGroups(t *testing.T) {
	t.Parallel()
	const remote = `{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false}`
	const plugin = `["@fro.bot/opencode-plugin@0.1.0"]`
	policy := opencode2WriteBackPolicy(t)
	for _, tc := range []struct {
		document, path string
		consent        bool
	}{
		{`{"mcp":{"servers":{"context7":` + remote + `}}}`, "mcp", true},
		{`{"mcp":{"servers":{"context7":` + remote + `}}}`, "mcp.servers", false},
		{`{"mcp":{"servers":{"context7":` + remote + `,"other":{}}}}`, "mcp", false},
		{`{"mcp":{"context7":` + remote + `,"servers":{}}}`, "mcp", false},
		{`{"mcp":{"servers":{"other":{}}}}`, "mcp", false},
		{`{"plugin":` + plugin + `}`, "plugin", true},
		{`{"plugins":` + plugin + `}`, "plugins", true},
		{`{"plugins":["@fro.bot/opencode-plugin@0.1.0","other@1.2.3"]}`, "plugins", false},
		{`{"compaction":{"auto":true}}`, "compaction", false},
	} {
		walked := opencode2Seed(t, tc.document, "mcp.**", "plugins.**")
		require.Empty(t, walked.Refusals, tc.document)
		keyPath := strings.Split(tc.path, ".")
		_, ok := policy.Consent(keyPath, lookupMember(walked.Installed, keyPath...),
			&PolicyContext{Direction: TransferWriteBack, Document: walked.Installed})
		require.Equal(t, tc.consent, ok, "%s at %s", tc.document, tc.path)
	}
	mixed := opencode2Seed(t, `{"plugins":["@fro.bot/opencode-plugin@0.1.0","other@1.2.3"]}`)
	require.Equal(t, []TransferReason{ReasonUnsupportedPath}, reasons(mixed.Refusals))
}

func TestOpencode2ListRowsAdmitOnlyAFlatArrayOfReviewedItems(t *testing.T) {
	t.Parallel()
	model := func(input string) string {
		return `{"provider":{"p":{"models":{"m":{"modalities":{"input":` + input + `}}}}}}`
	}
	for document, want := range map[string][]TransferReason{
		model(`["text","image"]`):                    {},
		model(`[["text"]]`):                          {ReasonValueOutsideDomain},
		model(`["smell"]`):                           {ReasonUnsupportedPath},
		`{"disabled_providers":["openrouter"]}`:      {},
		`{"disabled_providers":"openrouter"}`:        {ReasonValueOutsideDomain},
		`{"disabled_providers":[["openrouter"]]}`:    {ReasonValueOutsideDomain},
		`{"enabled_providers":["no-such-provider"]}`: {ReasonUnsupportedPath},
	} {
		require.Equal(t, want, reasons(opencode2Seed(t, document).Refusals), document)
	}
	for document, want := range map[string][]TransferReason{
		`{"plugin":["@scope/pkg","a@1.0.0"]}`: {},
		`{"plugin":"@scope/pkg"}`:             {ReasonValueOutsideDomain},
		`{"plugin":[["@scope/pkg"]]}`:         {ReasonValueOutsideDomain},
		`{"plugin":["a@^1"]}`:                 {ReasonValueOutsideDomain},
		`{"plugin":["a@1.2.3-rc.1"]}`:         {},
		`{"plugin":["a@1.2.3-.."]}`:           {ReasonValueOutsideDomain},
		`{"plugin":["a@01.2.3"]}`:             {ReasonValueOutsideDomain},
		`{"plugin":["a@1.2.3-01"]}`:           {ReasonValueOutsideDomain},
	} {
		require.Equal(t, want, reasons(opencode2Seed(t, document, "plugin.**").Refusals), document)
	}
}

func TestOpencode2BaseURLTreatsAnEmptyAPIKeyAsKeyless(t *testing.T) {
	t.Parallel()

	requireAllowed(t, opencode2Decide(t,
		`{"provider":{"p":{"options":{"baseURL":"http://models.lan/v1","apiKey":""}}}}`, nil,
		"provider", "p", "options", "baseURL"))
}

func TestOpencode2ProviderIDCollisionsScaleWithTheDocument(t *testing.T) {
	// Not parallel: process CPU time would include sibling tests' work.
	var providers strings.Builder
	for index := range 20000 {
		if index > 0 {
			providers.WriteString(",")
		}
		providers.WriteString(`"p` + strconv.Itoa(index) + `":{}`)
	}
	document := `{"provider":{` + providers.String() + `}}`

	const budget = 30 * time.Second
	timing := measureWithinBudget(t, budget, func() TransferResult {
		return opencode2Seed(t, document)
	})
	require.Empty(t, timing.result.Refusals)
	// About 2s under the race detector, minutes if a lookup rescans the ids.
	require.Less(t, timing.elapsed, budget)
}

func TestOpencode2StaticSegmentNamesOnlyRowSpelledKeys(t *testing.T) {
	t.Parallel()
	policy := opencode2TransferPolicy()
	named := []string{
		"$schema",
		"provider",
		"model",
		"small_model",
		"enabled_providers",
		"disabled_providers",
		"websearch",
		"permission",
		"permissions",
		"shell",
		"share",
		"default_agent",
		"compaction",
		"snapshot",
		"snapshots",
		"formatter",
		"automations",
		"lsp",
		"mcp",
		"plugin",
		"plugins",
		"agent",
		"command",
		"instructions",
		"provider.p.npm",
		"provider.p.name",
		"provider.p.options",
		"provider.p.models",
		"provider.p.options.baseURL",
		"provider.p.options.apiKey",
		"provider.p.options.setCacheKey",
		"provider.p.options.headers",
		"provider.p.models.m.name",
		"provider.p.models.m.attachment",
		"provider.p.models.m.reasoning",
		"provider.p.models.m.tool_call",
		"provider.p.models.m.cost",
		"provider.p.models.m.limit",
		"provider.p.models.m.modalities",
		"provider.p.models.m.family",
		"provider.p.models.m.interleaved",
		"provider.p.models.m.headers",
		"provider.p.models.m.options",
		"provider.p.models.m.cost.input",
		"provider.p.models.m.cost.output",
		"provider.p.models.m.cost.cache_read",
		"provider.p.models.m.cost.cache_write",
		"provider.p.models.m.cost.input_audio",
		"provider.p.models.m.cost.output_audio",
		"provider.p.models.m.cost.reasoning",
		"provider.p.models.m.limit.context",
		"provider.p.models.m.limit.output",
		"provider.p.models.m.limit.input",
		"provider.p.models.m.modalities.input",
		"provider.p.models.m.modalities.output",
		"provider.p.models.m.interleaved.field",
		"mcp.s.type",
		"mcp.s.url",
		"mcp.s.enabled",
		"mcp.s.timeout",
		"mcp.s.headers",
		"mcp.s.oauth",
		"mcp.s.environment",
		"mcp.s.command",
		"permissions.action",
		"permissions.resource",
		"permissions.effect",
		"permission.bash",
		"permission.edit",
		"permission.read",
		"websearch.provider",
		"compaction.auto",
		"compaction.prune",
		"compaction.reserved",
		"compaction.buffer",
	}
	unnamed := []string{
		"theme", "provider.p", "provider.p.unknown", "provider.p.options.organization", "provider.p.options.baseURL.x",
		"provider.p.models.m", "provider.p.models.m.unknown", "provider.p.models.m.cost.unknown",
		"provider.p.models.m.limit.unknown", "provider.p.models.m.modalities.unknown",
		"provider.p.models.m.interleaved.unknown", "provider.p.models.m.options.x",
		"provider.p.models.m.cost.input.x",
		"provider.p.x.baseURL", "provider.p.options.m.name", "provider.p.x.m.cost.input",
		"provider.p.models.m.limit.input_audio", "provider.p.models.m.cost.field",
		"provider.p.models.m.modalities.field", "provider.p.models.m.interleaved.input",
		"mcp.S", "mcp.s", "mcp.type", "mcp.servers.s", "mcp.s.unknown", "mcp.s.headers.Authorization", "mcp.servers.S",
		"permissions.unknown", "permissions.action.x", "permissions.x.action", "permission.x.bash",
		"websearch.x.provider", "compaction.x.auto", "permission.unknown", "permission.bash.git *",
		"websearch.unknown", "websearch.provider.x",
		"compaction.unknown", "compaction.auto.x",
		"shell.unknown", "agent.build", "command.deploy",
	}
	for _, path := range named {
		require.True(t, policy.StaticSegment(strings.Split(path, ".")), path)
	}
	for _, path := range unnamed {
		require.False(t, policy.StaticSegment(strings.Split(path, ".")), path)
	}
}

func refusedAs(reason TransferReason) Decision {
	return Decision{Disposition: Refuse, Reason: reason, Binding: nil}
}

func requireRows(t *testing.T, rows []opencode2Row) {
	t.Helper()
	for _, row := range rows {
		got := opencode2Decide(t, row.document, nil, strings.Split(row.path, ".")...)
		require.Equal(t, row.want, got, "%s in %s", row.path, row.document)
	}
}

func TestOpencode2ProviderRowsRefuseAValueOfTheWrongShape(t *testing.T) {
	t.Parallel()
	model := func(member string) string {
		return `{"provider":{"p":{"models":{"m":{` + member + `}}}}}`
	}
	requireRows(t, []opencode2Row{
		{`{"provider":"x"}`, "provider", outside},
		{`{"provider":{"p":"x"}}`, "provider.p", outside},
		{`{"provider":{"p":{"npm":{"x":"y"}}}}`, "provider.p.npm.x", unreviewedAt},
		{`{"provider":{"p":{"name":{"x":"y"}}}}`, "provider.p.name.x", unreviewedAt},
		{`{"provider":{"p":{"name":5}}}`, "provider.p.name", outside},
		{`{"provider":{"p":{"name":"` + strings.Repeat("n", 64) + `"}}}`, "provider.p.name", allowed},
		{`{"provider":{"p":{"name":"` + strings.Repeat("n", 65) + `"}}}`, "provider.p.name", outside},
		{`{"provider":{"p":{"options":"x"}}}`, "provider.p.options", outside},
		{`{"provider":{"p":{"options":{"baseURL":{"x":"y"}}}}}`, "provider.p.options.baseURL.x", unreviewedAt},
		{`{"provider":{"p":{"options":{"setCacheKey":"x"}}}}`, "provider.p.options.setCacheKey", outside},
		{`{"provider":{"p":{"options":{"maxTokens":5}}}}`, "provider.p.options.maxTokens", unreviewedAt},
		{`{"provider":{"p":{"models":"x"}}}`, "provider.p.models", outside},
		{`{"provider":{"p":{"models":{"Bad Model":{}}}}}`, "provider.p.models.Bad Model", outside},
		{model(`"x":1`), "provider.p.models.m.x", unreviewedAt},
		{`{"provider":{"p":{"models":{"m":"x"}}}}`, "provider.p.models.m", outside},
		{model(`"options":{"apiKey":"k"}`), "provider.p.models.m.options.apiKey", refusedAs(ReasonExcludedPath)},
		{model(`"options":{"temperature":1}`), "provider.p.models.m.options.temperature", unreviewedAt},
		{model(`"options":"x"`), "provider.p.models.m.options", outside},
		{model(`"cost":"x"`), "provider.p.models.m.cost", outside},
		{model(`"limit":"x"`), "provider.p.models.m.limit", outside},
		{model(`"modalities":"x"`), "provider.p.models.m.modalities", outside},
		{model(`"interleaved":false`), "provider.p.models.m.interleaved", outside},
		{model(`"interleaved":true`), "provider.p.models.m.interleaved", allowed},
		{model(`"interleaved":{}`), "provider.p.models.m.interleaved", outside},
		{model(`"interleaved":{"other":"x"}`), "provider.p.models.m.interleaved", outside},
		{model(`"cost":{"unknown":1}`), "provider.p.models.m.cost.unknown", unreviewedAt},
		{model(`"cost":{"input":-0.5}`), "provider.p.models.m.cost.input", outside},
		{model(`"cost":{"input":"1"}`), "provider.p.models.m.cost.input", outside},
		{model(`"limit":{"unknown":1}`), "provider.p.models.m.limit.unknown", unreviewedAt},
		{model(`"limit":{"context":-1}`), "provider.p.models.m.limit.context", outside},
		{model(`"limit":{"context":0}`), "provider.p.models.m.limit.context", allowed},
		{model(`"modalities":{"unknown":[]}`), "provider.p.models.m.modalities.unknown", unreviewedAt},
		{model(`"modalities":{"field":"x"}`), "provider.p.models.m.modalities.field", unreviewedAt},
		{model(`"modalities":{"input":[]}`), "provider.p.models.m.modalities.input", allowed},
		{model(`"modalities":{"input":"text"}`), "provider.p.models.m.modalities.input", outside},
		{model(`"modalities":{"input":"smell"}`), "provider.p.models.m.modalities.input", outside},
		{model(`"interleaved":{"input":"x"}`), "provider.p.models.m.interleaved.input", unreviewedAt},
		{model(`"interleaved":{"other":"x"}`), "provider.p.models.m.interleaved.other", unreviewedAt},
	})
}

func TestOpencode2NPMRowFallsBackToTheOpenAICompatiblePackage(t *testing.T) {
	t.Parallel()

	requireRows(t, []opencode2Row{
		{`{"provider":{"my-proxy":{"npm":"@ai-sdk/openai-compatible"}}}`, "provider.my-proxy.npm", allowed},
		{`{"provider":{"my-proxy":{"npm":"@ai-sdk/anthropic"}}}`, "provider.my-proxy.npm", outside},
		{`{"provider":{"anthropic":{"npm":"@ai-sdk/anthropic"}}}`, "provider.anthropic.npm", allowed},
		{`{"provider":{"anthropic":{"npm":"@ai-sdk/openai-compatible"}}}`, "provider.anthropic.npm", outside},
	})
}

func TestOpencode2BaseURLRowRefusesAnUnsafeEndpoint(t *testing.T) {
	t.Parallel()
	baseURL := func(value string, apiKey bool) string {
		key := ""
		if apiKey {
			key = `,"apiKey":"k"`
		}
		return `{"provider":{"p":{"options":{"baseURL":"` + value + `"` + key + `}}}}`
	}
	const path = "provider.p.options.baseURL"
	requireRows(t, []opencode2Row{
		{baseURL("https://h.example/%zz", false), path, outside},
		{baseURL("https://h.example/v1?", false), path, outside},
		{baseURL("https://h.example/v1#", false), path, outside},
		{baseURL("https://h.example/v1#top", false), path, outside},
		{baseURL("http://10.0.0.1/v1", true), path, outside},
		{baseURL("http://10.0.0.1/v1", false), path, allowed},
		{baseURL("http://127.0.0.1/v1", true), path, allowed},
		{baseURL("http://[::1]/v1", true), path, allowed},
	})
}

func TestOpencode2APIKeyRowAuthorizesOnlyAnEnvReference(t *testing.T) {
	t.Parallel()
	declared := map[string][]string{"FOO": {"h.example"}, "A_1": {"h.example"}}
	apiKey := func(value string) Decision {
		return opencode2Decide(
			t,
			`{"provider":{"p":{"options":{"baseURL":"https://h.example/v1","apiKey":"`+value+`"}}}}`,
			declared,
			"provider",
			"p",
			"options",
			"apiKey",
		)
	}

	require.Equal(t, AuthorizedReference, apiKey("${A_1}").Disposition)
	require.Equal(t, AuthorizedReference, apiKey("{env:FOO}").Disposition)
	for _, value := range []string{"{file:FOO}", "${}", "${1FOO}", "${F-O}", "${FÖO}", "${F OO}"} {
		requireRefused(t, ReasonUnauthorizedReference, apiKey(value), value)
	}
	unparsable := opencode2Decide(t, `{"provider":{"p":{"options":{"baseURL":"file:///x","apiKey":"k"}}}}`, nil,
		"provider", "p", "options", "apiKey")
	requireRefused(t, ReasonCredentialUnclassified, unparsable, "a baseURL without a host scopes nothing")
}

func TestOpencode2ModelRowsRefuseAMalformedReference(t *testing.T) {
	t.Parallel()

	requireRows(t, []opencode2Row{
		{`{"model":{"x":"anthropic/claude-fable-5"}}`, "model.x", outside},
		{`{"model":"anthropic/claude-fable-5"}`, "model", allowed},
		{`{"provider":{"Bad_P":{"models":{"m":{}}}},"model":"Bad_P/m"}`, "model", outside},
		{`{"provider":{"p":{"models":{"Bad Model":{}}}},"model":"p/Bad Model"}`, "model", outside},
		{`{"model":"nosl"}`, "model", outside},
		{`{"model":"Bad_Provider/m"}`, "model", outside},
		{`{"model":"anthropic/"}`, "model", outside},
		{`{"model":"anthropic/Bad Model"}`, "model", outside},
		{`{"enabled_providers":{"x":1}}`, "enabled_providers.x", unreviewedAt},
		{`{"websearch":"x"}`, "websearch", outside},
		{`{"websearch":{"other":1}}`, "websearch.other", unreviewedAt},
		{`{"websearch":{"provider":"false"}}`, "websearch.provider", unreviewedAt},
		{`{"websearch":{"provider":false}}`, "websearch.provider", allowed},
		{`{"provider":{"Bad":{}},"websearch":{"provider":"Bad"}}`, "websearch.provider", unreviewedAt},
	})
}

func TestOpencode2PermissionRowsBoundTheResource(t *testing.T) {
	t.Parallel()
	// A v2 rule's members are decided under "permissions.<member>"; the
	// lookup needs an object at that path to hand the node over.
	resource := func(value string) string { return `{"permissions":{"resource":` + value + `}}` }

	requireRows(t, []opencode2Row{
		{`{"permission":{"bash":{"rm {x}":"deny"}}}`, "permission.bash.rm {x}", outside},
		{`{"permission":{"bash":{"git *":"maybe"}}}`, "permission.bash.git *", unreviewedAt},
		{`{"permission":{"bash":{"git *":"deny"}}}`, "permission.bash.git *", allowed},
		{resource(`5`), "permissions.resource", outside},
		{resource(`""`), "permissions.resource", outside},
		{resource(`"é"`), "permissions.resource", outside},
		{resource(`"~"`), "permissions.resource", allowed},
		{resource(`"` + strings.Repeat("r", 256) + `"`), "permissions.resource", allowed},
		{resource(`"` + strings.Repeat("r", 257) + `"`), "permissions.resource", outside},
	})
}

func TestOpencode2ToolRowsRefuseAValueOfTheWrongShape(t *testing.T) {
	t.Parallel()

	requireRows(t, []opencode2Row{
		{`{"shell":"/bin//usr/bin/bash"}`, "shell", outside},
		{`{"shell":"/usr/bin/zsh"}`, "shell", allowed},
		{`{"compaction":"x"}`, "compaction", outside},
		{`{"compaction":{"auto":"x"}}`, "compaction.auto", outside},
		{`{"compaction":{"buffer":0}}`, "compaction.buffer", allowed},
		{`{"compaction":{"buffer":-1}}`, "compaction.buffer", outside},
		{`{"compaction":{"buffer":1000000}}`, "compaction.buffer", allowed},
		{`{"compaction":{"buffer":1000001}}`, "compaction.buffer", outside},
		{`{"compaction":{"buffer":"1%"}}`, "compaction.buffer", allowed},
		{`{"compaction":{"buffer":"01%"}}`, "compaction.buffer", outside},
		{`{"compaction":{"buffer":"+1%"}}`, "compaction.buffer", outside},
		{`{"compaction":{"buffer":"1.5%"}}`, "compaction.buffer", outside},
		{`{"mcp":"x"}`, "mcp", outside},
		{`{"mcp":{"` + strings.Repeat("s", 64) + `":{}}}`, "mcp." + strings.Repeat("s", 64), unreviewedAt},
		{`{"mcp":{"` + strings.Repeat("s", 65) + `":{}}}`, "mcp." + strings.Repeat("s", 65), outside},
		{`{"mcp":{"s":{"type":"local","command":["echo"]}}}`, "mcp.s.type", allowed},
		{`{"mcp":{"s":{"type":"local","command":[]}}}`, "mcp.s.command", outside},
		{
			`{"mcp":{"s":{"identity":"acme"}}}`, "mcp.s.identity",
			Decision{Disposition: Refuse, Reason: ReasonExcludedPath, CredentialHelper: true},
		},
		{`{"mcp":{"s":{"timeout":0}}}`, "mcp.s.timeout", outside},
		{`{"mcp":{"s":{"timeout":1}}}`, "mcp.s.timeout", allowed},
		{`{"mcp":{"s":{"timeout":600000}}}`, "mcp.s.timeout", allowed},
		{`{"mcp":{"s":{"timeout":600001}}}`, "mcp.s.timeout", outside},
		{`{"mcp":{"s":{"timeout":{"x":1}}}}`, "mcp.s.timeout.x", unreviewedAt},
		{`{"mcp":{"timeout":{"timeout":1}}}`, "mcp.timeout.timeout", allowed},
		{`{"plugin":{"x":"y"}}`, "plugin.x", outside},
		{`{"plugin":5}`, "plugin", outside},
		{`{"plugin":"@scope/pkg"}`, "plugin", outside},
	})
}

func TestOpencode2CompareNamesOnlyTheFixedGroups(t *testing.T) {
	t.Parallel()
	policy := opencode2TransferPolicy()
	for path, want := range map[string]CompareMode{
		"agent":                          CompareNone,
		"agent.build":                    CompareNone,
		"agent.build.permission":         CompareOrderedGroup,
		"command.x.permission":           CompareNone,
		"provider.p":                     CompareNone,
		"provider.p.npm":                 CompareExact,
		"provider.p.npm.x":               CompareNone,
		"theme.p.npm":                    CompareNone,
		"provider.p.options.apiKey":      CompareExact,
		"provider.p.options.baseURL":     CompareEndpoint,
		"providers.p.settings.baseURL":   CompareEndpoint,
		"provider.p.options.setCacheKey": CompareNone,
		"theme.p.options.apiKey":         CompareNone,
		"provider.p.models.apiKey":       CompareNone,
		"provider.p.options.apiKey.x":    CompareNone,
		"agent.build.permission.bash":    CompareOrderedGroup,
		"agent.build.permissions":        CompareOrderedGroup,
		"permission":                     CompareOrderedGroup,
		"permission.bash.x":              CompareOrderedGroup,
		"permissions.0.action":           CompareOrderedGroup,
		"plugin":                         CompareExact,
		"plugins.x":                      CompareExact,
		"shell":                          CompareExact,
		"share.x":                        CompareNone,
		"default_agent":                  CompareExact,
		"formatter.x":                    CompareExact,
		"automations.x":                  CompareExact,
		"lsp.x.y":                        CompareNone,
		"snapshot":                       CompareNone,
		"mcp":                            CompareExact,
		"mcp.s.headers.Authorization":    CompareExact,
		"enabled_providers":              CompareExact,
		"disabled_providers.0":           CompareExact,
		"model":                          CompareNone,
		"agent.x.model":                  CompareNone,
		"provider.x.npm":                 CompareExact,
	} {
		require.Equal(t, want, policy.Compare(strings.Split(path, ".")), path)
	}
}

func TestOpencode2ConsentNamesOnlyAProviderTarget(t *testing.T) {
	t.Parallel()
	consent := func(document, path string) bool {
		parsed, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(document), readback.MaxHashedBytes)
		require.NoError(t, err)
		keyPath := strings.Split(path, ".")
		_, ok := opencode2WriteBackPolicy(t).Consent(keyPath, lookupMember(parsed, keyPath...),
			&PolicyContext{Direction: TransferWriteBack, Document: parsed, DeclaredEnvVars: nil})
		return ok
	}

	require.True(t, consent(`{"provider":{"p":{"options":{"apiKey":"k"}}}}`, "provider.p.options.apiKey"))
	require.False(t, consent(`{"provider":{"p":{"options":{}}}}`, "provider.p.options"))
	require.False(t, consent(`{"mcp":{"p":{"options":{"apiKey":"k"}}}}`, "mcp.p.options.apiKey"))
	require.False(t, consent(`{"provider":{"p":{"models":{"apiKey":{}}}}}`, "provider.p.models.apiKey"))
	require.False(t, consent(`{"model":{"x":"p/m"}}`, "model.x"))
	require.False(t, consent(`{"share":"p/m"}`, "share"))
	require.False(t, consent(`{"model":5}`, "model"))
	require.False(t, consent(`{"plugin":{"x":["@fro.bot/opencode-plugin@0.1.0"]}}`, "plugin.x"))
	require.True(t, consent(`{"plugin":["@fro.bot/opencode-plugin@0.1.0"]}`, "plugin"))
	require.False(t, consent(`{"mcp":{"x":{"type":"remote"}}}`, "mcp.x"))
}

func TestOpencode2DocumentLookups(t *testing.T) {
	t.Parallel()
	parse := func(document string) *configdecode.TransferDocument {
		parsed, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(document), readback.MaxHashedBytes)
		require.NoError(t, err)
		return parsed
	}

	require.Nil(t, documentProviderIDs(parse(`{}`)))
	require.Nil(t, documentProviderIDs(parse(`{"provider":5}`)))
	require.Equal(t, []string{"a", "b"}, documentProviderIDs(parse(`{"provider":{"a":{},"b":{}}}`)))
	require.Nil(t, lookupMember(nil, "provider"))
	require.Nil(t, lookupMember(parse(`{"a":5}`), "a", "b"))
}

func TestOpencode2UnitMembership(t *testing.T) {
	t.Parallel()
	policy := opencode2TransferPolicy()

	for _, name := range []string{"opencode.json", "opencode.jsonc"} {
		require.True(t, policy.UnitMember(".config/opencode/"+name), name)
	}
	// config.json is the v1 name opencode2 does not read (see the transfer
	// spec's v2.6.6 record): it is outside the unit like every other name.
	require.False(t, policy.UnitMember(".config/opencode/config.json"))
	require.False(t, policy.UnitMember(".config/opencode/tui.json"))
}

// opencode2Row is one decision a row makes: the node at path in document.
type opencode2Row struct {
	document string
	path     string
	want     Decision
}

var (
	allowed      = Decision{Disposition: Allow, Reason: "", Binding: nil}
	unreviewedAt = Decision{Disposition: Unreviewed, Reason: ReasonUnsupportedPath, Binding: nil}
	outside      = refusedAs(ReasonValueOutsideDomain)
)

func TestOpencode2StringRowsRefuseAScalarSpelledLikeAProviderID(t *testing.T) {
	t.Parallel()
	const declaresTrue = `"provider":{"true":{}}`

	requireRefused(t, ReasonValueOutsideDomain,
		opencode2Decide(t, `{`+declaresTrue+`,"websearch":{"provider":true}}`, nil, "websearch", "provider"))
	require.Equal(t, []TransferReason{ReasonValueOutsideDomain},
		reasons(opencode2Seed(t, `{`+declaresTrue+`,"enabled_providers":[true]}`).Refusals))
	require.Equal(t, []TransferReason{ReasonValueOutsideDomain},
		reasons(opencode2Seed(t, `{"plugin":[true]}`, "plugin.**").Refusals))
	requireRefused(t, ReasonValueOutsideDomain, opencode2Decide(
		t,
		`{"provider":{"p":{"models":{"m":{"interleaved":"true"}}}}}`,
		nil,
		"provider",
		"p",
		"models",
		"m",
		"interleaved",
	))
}

func TestOpencode2WebsearchReviewsOnlyItsProviderMember(t *testing.T) {
	t.Parallel()

	require.Equal(t, Unreviewed, opencode2Decide(t, `{"websearch":{"provider":{"x":"openrouter"}}}`, nil,
		"websearch", "provider", "x").Disposition)
}

func TestOpencode2ShapeRowsRefuseAScalarOfTheWrongKind(t *testing.T) {
	t.Parallel()

	requireRefused(t, ReasonValueOutsideDomain, opencode2Value(t, "shell", `1`))
	require.Equal(t, []TransferReason{ReasonValueOutsideDomain},
		reasons(opencode2Seed(t, `{"permissions":["x"]}`).Refusals))
}

func TestOpencode2BaseURLCountsANonStringAPIKeyAsAKey(t *testing.T) {
	t.Parallel()

	requireRefused(t, ReasonValueOutsideDomain, opencode2Decide(t,
		`{"provider":{"p":{"options":{"baseURL":"http://models.example.com/v1","apiKey":{}}}}}`, nil,
		"provider", "p", "options", "baseURL"))
}

func TestOpencode2EndpointHostFallsBackPastAnUnusableBaseURL(t *testing.T) {
	t.Parallel()
	host := func(baseURL string) string {
		parsed, err := configdecode.ParseTransfer(configdecode.FormatJSON,
			[]byte(`{"provider":{"openai":{"options":{"baseURL":`+baseURL+`}}}}`), readback.MaxHashedBytes)
		require.NoError(t, err)
		found, _ := hostsForProvider(parsed, "openai", opencode2TransferPolicy().(opencode2Policy).catalogue)
		return found
	}

	require.Equal(t, "api.openai.com", host(`1`), "a non-string baseURL names no host")
	require.Empty(t, host(`"http://[::1"`), "an unparsable baseURL names no host")
}

func TestOpencode2PluginListIsLeftToTheUserTierAsAWhole(t *testing.T) {
	t.Parallel()

	unauthorized := opencode2Seed(t, `{"plugin":["a"]}`)
	require.Equal(t, []DeclarablePath{{Path: []string{"plugin"}, Container: true}}, unauthorized.Declarable)
	authorized := opencode2Seed(t, `{"plugin":["a"]}`, "plugin.**")
	require.Empty(t, authorized.Refusals)
	require.Equal(t, [][]string{{"plugin"}}, authorized.Approved)
}

func TestOpencode2PluginListWithAnInvalidSelectorIsNeverOffered(t *testing.T) {
	t.Parallel()

	for _, document := range []string{`{"plugins":["./local"]}`, `{"plugin":["a","file:/x"]}`} {
		result := opencode2Seed(t, document)

		require.Equal(t, []TransferReason{ReasonValueOutsideDomain}, reasons(result.Refusals), document)
		require.Empty(t, result.Declarable, document)
	}
}

func TestOpencode2MCPServerIsOfferedOnlyWhenAcceptingItAdmitsItsMembers(t *testing.T) {
	t.Parallel()

	eligible := opencode2Seed(t, `{"mcp":{"srv":{"timeout":1}}}`)
	require.Equal(t, []DeclarablePath{{Path: []string{"mcp", "srv"}, Container: true}}, eligible.Declarable)

	for _, document := range []string{`{"mcp":{"srv":{"timeout":0}}}`, `{"mcp":{"srv":{"headers":{"cookie":"b"}}}}`} {
		result := opencode2Seed(t, document)

		require.NotEmpty(t, result.Refusals, document)
		require.NotContains(t, reasons(result.Refusals), ReasonUnsupportedPath, document)
		require.Empty(t, result.Declarable, document)
	}
}

func TestOpencode2RefusalsUnderAWithheldOfferKeepTheirKeyNumbers(t *testing.T) {
	t.Parallel()

	result := opencode2Seed(
		t,
		`{"mcp":{"a":{"z z":"sk-ant-api03-AAAAAAAAAAAAAAAAAAAAAAAA"},"b":{"y y":"sk-ant-api03-BBBBBBBBBBBBBBBBBBBBBBBB"}}}`,
	)

	require.Equal(t, []string{"mcp.a.<key 1>", "mcp.b.<key 2>"}, locations(result.Refusals),
		"a later unnamed key is not renumbered after a trial walk")
}

func TestOpencode2RowsBeyondTheirReviewedDepth(t *testing.T) {
	t.Parallel()

	require.Equal(t, Unreviewed, opencode2Decide(t,
		`{"provider":{"p":{"models":{"m":{"options":{"a":{"b":1}}}}}}}`, nil,
		"provider", "p", "models", "m", "options", "a", "b").Disposition)
	require.Equal(t, Unreviewed, opencode2Decide(t,
		`{"provider":{"p":{"models":{"m":{"variants":{"a":{"b":1}}}}}}}`, nil,
		"provider", "p", "models", "m", "variants", "a", "b").Disposition)
	requireRefused(t, ReasonValueOutsideDomain, opencode2Decide(t,
		`{"permission":{"bash":{"git *":{"a":"allow"}}}}`, nil, "permission", "bash", "git *", "a"))
	require.Equal(t, Unreviewed, opencode2Decide(t, `{"compaction":{"other":1}}`, nil,
		"compaction", "other").Disposition)
	require.Equal(t, Unreviewed, opencode2Decide(t,
		`{"permission":{"future_action":{"git *":"allow"}}}`, nil,
		"permission", "future_action").Disposition)
}

func TestOpencode2LiteralAPIKeyOverTheHTTPSHostGatewayIsUnclassified(t *testing.T) {
	t.Parallel()
	apiKey := func(baseURL string) Decision {
		return opencode2Decide(t,
			`{"provider":{"p":{"options":{"baseURL":"`+baseURL+`","apiKey":"sk-literal-key"}}}}`, nil,
			"provider", "p", "options", "apiKey")
	}

	for _, gateway := range []string{
		"https://host.microsandbox.internal/v1", "https://HOST.microsandbox.internal:4000/v1",
	} {
		requireRefused(t, ReasonCredentialUnclassified, apiKey(gateway),
			"the host-gateway HTTPS route passes the placeholder through: %s", gateway)
	}
	for _, substituted := range []string{"https://h.example/v1", "http://host.microsandbox.internal:4000/v1"} {
		require.Equal(t, StaticCredential, apiKey(substituted).Disposition, substituted)
	}
	declared := opencode2Decide(t,
		`{"provider":{"p":{"options":{"baseURL":"https://host.microsandbox.internal/v1","apiKey":"${K}"}}}}`,
		map[string][]string{"K": {"host.microsandbox.internal"}}, "provider", "p", "options", "apiKey")
	require.Equal(t, AuthorizedReference, declared.Disposition, "a declared reference stays the user's choice")
}

// opencode2ProviderListDocument returns a document declaring count providers
// and naming each of them in enabled_providers.
func opencode2ProviderListDocument(count int) string {
	var providers, list strings.Builder
	for index := range count {
		if index > 0 {
			providers.WriteString(",")
			list.WriteString(",")
		}
		id := "c" + strconv.Itoa(index)
		providers.WriteString(`"` + id + `":{}`)
		list.WriteString(`"` + id + `"`)
	}
	return `{"provider":{` + providers.String() + `},"enabled_providers":[` + list.String() + `]}`
}

func TestOpencode2ProviderListOfARealisticSizeParsesQuickly(t *testing.T) {
	// Not parallel: process CPU time would include sibling tests' work.
	// Warm the catalogue so its one-time load is outside the measurement.
	require.Empty(t, opencode2Seed(t, `{"provider":{"warm":{}}}`).Refusals)
	const budget = time.Second
	timing := measureWithinBudget(t, budget, func() TransferResult {
		return opencode2Seed(t, opencode2ProviderListDocument(100))
	})
	require.Empty(t, timing.result.Refusals)
	require.Less(t, timing.elapsed, budget, "100 providers took %v", timing.elapsed)
}

func TestOpencode2PermissionsIsAFlatListOfRules(t *testing.T) {
	t.Parallel()
	rule := `{"action":"read","resource":"*","effect":"allow"}`

	require.Empty(t, opencode2Seed(t, `{"permissions":[`+rule+`,`+rule+`]}`).Refusals)
	for _, document := range []string{
		`{"permissions":` + rule + `}`,
		`{"permissions":[[` + rule + `]]}`,
		`{"permissions":["read"]}`,
	} {
		require.Equal(t, []TransferReason{ReasonValueOutsideDomain}, reasons(opencode2Seed(t, document).Refusals),
			document)
	}
}

func TestOpencode2ApprovesOnlyTheUserAuthorizedContainer(t *testing.T) {
	t.Parallel()

	result := opencode2Seed(t, `{"mcp":{"srv":{"type":"remote"},"srv-other":{}}}`, "mcp.srv.**")

	require.Equal(t, []TransferReason{ReasonUnsupportedPath}, reasons(result.Refusals),
		"a sibling sharing the container's prefix stays unreviewed")
	require.Contains(t, result.Approved, []string{"mcp", "srv", "type"})
	require.NotContains(t, result.Approved, []string{"mcp", "srv-other"})
}

func TestOpencode2DollarReferenceNeedsTheLiteralPlaceholder(t *testing.T) {
	t.Parallel()
	const document = `{"provider":{"p":{"options":{"baseURL":"https://h.example/v1","apiKey":"${KEY}"}}}}`
	parsed, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(document), readback.MaxHashedBytes)
	require.NoError(t, err)
	keyPath := []string{"provider", "p", "options", "apiKey"}
	decide := func(value string, literalPlaceholders map[string]bool) Decision {
		lookupMember(parsed, keyPath...).Scalar = value
		return opencode2TransferPolicy().Decides(keyPath, lookupMember(parsed, keyPath...), &PolicyContext{
			Direction: TransferSeed, Document: parsed,
			DeclaredEnvVars:     map[string][]string{"KEY": {"h.example"}},
			LiteralPlaceholders: literalPlaceholders,
		})
	}

	requireRefused(t, ReasonUnauthorizedReference, decide("${KEY}", nil),
		"opencode2 sends ${KEY} verbatim, and the runtime substitutes only the declared placeholder")
	require.Equal(t, AuthorizedReference, decide("{env:KEY}", nil).Disposition)
	require.Equal(t, AuthorizedReference, decide("${KEY}", map[string]bool{"KEY": true}).Disposition)
}

func TestOpencode2DecidesAPluginSelectorOnItsOwn(t *testing.T) {
	t.Parallel()
	parsed, err := configdecode.ParseTransfer(
		configdecode.FormatJSON,
		[]byte(`{"plugin":["./local","pkg"]}`),
		readback.MaxHashedBytes,
	)
	require.NoError(t, err)
	ctx := &PolicyContext{Direction: TransferSeed, Document: parsed}
	elements := lookupMember(parsed, "plugin").Elements

	requireRefused(t, ReasonValueOutsideDomain, opencode2TransferPolicy().Decides([]string{"plugin"}, elements[0], ctx))
	require.Equal(t, Unreviewed, opencode2TransferPolicy().Decides([]string{"plugin"}, elements[1], ctx).Disposition)
}

func TestHTTPSHostGatewayRejectsAnUnparsableBaseURL(t *testing.T) {
	t.Parallel()
	parsed, err := configdecode.ParseTransfer(configdecode.FormatJSON,
		[]byte(`{"provider":{"p":{"options":{"baseURL":"https://%zz"}}}}`), readback.MaxHashedBytes)
	require.NoError(t, err)

	require.False(t, httpsHostGateway(parsed, "p"))
}

// opencode2WriteBackPolicy is the opencode2 policy's write-back part.
func opencode2WriteBackPolicy(t *testing.T) WriteBackPolicy {
	t.Helper()
	policy, ok := opencode2TransferPolicy().(WriteBackPolicy)
	require.True(t, ok, "the opencode2 policy supports the write-back")
	return policy
}

func TestSplitProviderMemberNamesTheSecondDeclaration(t *testing.T) {
	t.Parallel()
	parse := func(content string) *configdecode.TransferDocument {
		document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(content), readback.MaxHashedBytes)
		require.NoError(t, err)
		return document
	}
	documents := []*configdecode.TransferDocument{
		parse(`{"provider":{"a":{},"b":{}}}`), parse(`{"model":"a/x"}`), parse(`{"provider":{"c":{},"b":{}}}`),
	}

	index, split := SplitProviderMember(documents)

	require.True(t, split)
	require.Equal(t, 2, index)
	_, split = SplitProviderMember(documents[:2])
	require.False(t, split)
}

func TestReviewedMCPNamesOnlyTheReviewedServerEntry(t *testing.T) {
	t.Parallel()
	const fields = `"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false`
	const remote = `{` + fields + `}`
	for document, reviewed := range map[string]bool{
		`{"mcp":{"context7":` + remote + `}}`:                                                         true,
		`{"mcp":{"servers":{"context7":` + remote + `}}}`:                                             true,
		`{"mcp":{"other":` + remote + `}}`:                                                            false,
		`{"mcp":{"servers":{"other":` + remote + `}}}`:                                                false,
		`{"mcp":{"context7":{` + fields + `,"enabled":true}}}`:                                        false,
		`{"mcp":{"context7":{"type":"remote","url":"https://mcp.context7.com/mcp","enabled":false}}}`: false,
		`{"mcp":{"context7":{"type":"remote","url":"https://mcp.context7.com/mcp"}}}`:                 false,
		`{"mcp":{"context7":{"type":"local","url":"https://mcp.context7.com/mcp","oauth":false}}}`:    false,
		`{"mcp":{"context7":{"type":"remote","url":"https://context7.example/mcp","oauth":false}}}`:   false,
		`{"mcp":{"context7":{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":"false"}}}`: false,
		`{"mcp":{"context7":"` + "remote" + `"}}`:                                                     false,
		`{"mcp":{"servers":{"context7":` + remote + `,"other":{}}}}`:                                  false,
	} {
		require.Equal(t, reviewed, reviewedMCP(lookupMember(parsedEffect(t, document), "mcp")), document)
	}
}

func TestReviewedScalarRowAdmitsOnlyTheReviewedKindAndValue(t *testing.T) {
	t.Parallel()
	decide := reviewedScalarRow(configdecode.TransferString, "remote")
	for name, testCase := range map[string]struct {
		kind   configdecode.TransferKind
		scalar string
		want   Disposition
	}{
		"reviewed":    {configdecode.TransferString, "remote", Allow},
		"other value": {configdecode.TransferString, "local", Unreviewed},
		"other kind":  {configdecode.TransferBool, "remote", Unreviewed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			//exhaustruct:ignore // the row reads only the kind and the scalar
			node := &configdecode.TransferValue{Kind: testCase.kind, Scalar: testCase.scalar}

			//exhaustruct:ignore // the row reads no policy state
			require.Equal(t, testCase.want, decide(opencode2Policy{}, nil, node, nil).Disposition)
		})
	}
}

func mcpHeaderDocument(headers string) string {
	return `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://MCP.example.com/mcp","headers":` +
		headers + `}}}}`
}

func TestOpencode2TransfersAnMCPHeaderTokenAsASecret(t *testing.T) {
	for name, testCase := range map[string]struct {
		header, value, envVar, installed, token string
	}{
		"bearer": {
			"Authorization", "Bearer tok-AAAAAAAAAAAA", "MCP_JIRA_TOKEN", "Bearer ${MCP_JIRA_TOKEN}",
			"tok-AAAAAAAAAAAA",
		},
		"raw authorization": {
			"authorization", "tok-BBBBBBBBBBBB", "MCP_JIRA_TOKEN", "${MCP_JIRA_TOKEN}",
			"tok-BBBBBBBBBBBB",
		},
		"api key": {"X-API-Key", "tok-CCCCCCCCCCCC", "MCP_JIRA_API_KEY", "${MCP_JIRA_API_KEY}", "tok-CCCCCCCCCCCC"},
		"basic": {
			"Authorization", "Basic dXNlcjpwYXNz", "MCP_JIRA_TOKEN", "Basic ${MCP_JIRA_TOKEN}", "dXNlcjpwYXNz",
		},
		"token scheme": {
			"Authorization", "TOKEN tok-DDDDDDDDDDDD", "MCP_JIRA_TOKEN", "TOKEN ${MCP_JIRA_TOKEN}", "tok-DDDDDDDDDDDD",
		},
		"gitlab": {
			"PRIVATE-TOKEN", "glpat-EEEEEEEEEEEE", "MCP_JIRA_PRIVATE_TOKEN", "${MCP_JIRA_PRIVATE_TOKEN}",
			"glpat-EEEEEEEEEEEE",
		},
		"auth token": {
			"X-Auth-Token", "tok-FFFFFFFFFFFF", "MCP_JIRA_X_AUTH_TOKEN", "${MCP_JIRA_X_AUTH_TOKEN}", "tok-FFFFFFFFFFFF",
		},
		"azure": {
			"Ocp-Apim-Subscription-Key", "tok-GGGGGGGGGGGG", "MCP_JIRA_OCP_APIM_SUBSCRIPTION_KEY",
			"${MCP_JIRA_OCP_APIM_SUBSCRIPTION_KEY}", "tok-GGGGGGGGGGGG",
		},
		"google": {
			"X-Goog-Api-Key", "tok-HHHHHHHHHHHH", "MCP_JIRA_X_GOOG_API_KEY", "${MCP_JIRA_X_GOOG_API_KEY}",
			"tok-HHHHHHHHHHHH",
		},
	} {
		t.Run(name, func(t *testing.T) {
			document := mcpHeaderDocument(`{"` + testCase.header + `":"` + testCase.value + `"}`)

			result := opencode2Seed(t, document, "mcp.servers.jira.**")

			require.Empty(t, result.Refusals)
			require.Len(t, result.Credentials, 1)
			credential := result.Credentials[0]
			require.Equal(t, testCase.envVar, credential.EnvVar)
			require.Equal(t, testCase.token, credential.Value)
			require.Equal(t, []string{"mcp.example.com"}, credential.Hosts)
			require.Equal(t, strings.ToLower(testCase.header), credential.Field)
			require.Contains(t, string(result.Content), testCase.installed)
			require.NotContains(t, string(result.Content), testCase.token)
		})
	}
}

func TestOpencode2RefusesAnMCPHeaderItCannotHoldAsASecret(t *testing.T) {
	for name, document := range map[string]string{
		"plain http":                   strings.Replace(mcpHeaderDocument(`{"Authorization":"Bearer tok-AAAAAAAAAAAA"}`), "https://", "http://", 1),
		"host gateway":                 strings.Replace(mcpHeaderDocument(`{"Authorization":"Bearer tok-AAAAAAAAAAAA"}`), "MCP.example.com", "host.microsandbox.internal", 1),
		"local server":                 strings.Replace(mcpHeaderDocument(`{"Authorization":"Bearer tok-AAAAAAAAAAAA"}`), `"remote"`, `"local"`, 1),
		"two words":                    mcpHeaderDocument(`{"Authorization":"Digest dXNlcjpwYXNz"}`),
		"unknown scheme":               mcpHeaderDocument(`{"Authorization":"OAuth tok-AAAAAAAAAAAA"}`),
		"cookie":                       mcpHeaderDocument(`{"Cookie":"session=abc"}`),
		"set cookie":                   mcpHeaderDocument(`{"Set-Cookie":"session=abc"}`),
		"proxy auth":                   mcpHeaderDocument(`{"Proxy-Authorization":"Basic dXNlcjpwYXNz"}`),
		"host header":                  mcpHeaderDocument(`{"Host":"evil.example.org"}`),
		"a secret-shaped plain header": mcpHeaderDocument(`{"X-Session":"ghp_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}`),
		"embedded ref":                 mcpHeaderDocument(`{"Authorization":"Bearer a-{env:X}"}`),
		"undeclared ref":               mcpHeaderDocument(`{"Authorization":"Bearer {env:NOPE}"}`),
		"identity ref":                 mcpHeaderDocument(`{"Authorization":"Bearer {identity:acme}"}`),
		"bare identity ref":            mcpHeaderDocument(`{"Authorization":"{identity:acme}"}`),
		"not a string":                 mcpHeaderDocument(`{"Authorization":1}`),
		"headers not map":              mcpHeaderDocument(`["Authorization"]`),
		"wildcard host":                strings.Replace(mcpHeaderDocument(`{"Authorization":"tok-AAAAAAAAAAAA"}`), "MCP.example.com", "*", 1),
		"bidi host":                    strings.Replace(mcpHeaderDocument(`{"Authorization":"tok-AAAAAAAAAAAA"}`), "MCP", "M\u202eCP", 1),
	} {
		t.Run(name, func(t *testing.T) {
			result := opencode2Seed(t, document, "mcp.servers.jira.**")

			require.NotEmpty(t, result.Refusals)
			require.Nil(t, result.Content)
			require.Empty(t, result.Credentials)
		})
	}
}

// The write-back accepts the declared reference the seed installed, and never
// turns a new literal token from the VM into a secret.
func TestOpencode2WriteBackAcceptsOnlyADeclaredMCPHeaderReference(t *testing.T) {
	declared := map[string][]string{"MCP_JIRA_TOKEN": {"mcp.example.com"}}
	path := []string{"mcp", "servers", "jira", "headers", "Authorization"}

	reference := opencode2DecideIn(t, TransferWriteBack,
		mcpHeaderDocument(`{"Authorization":"Bearer ${MCP_JIRA_TOKEN}"}`), declared, path...)
	require.Equal(t, AuthorizedReference, reference.Disposition)

	literal := opencode2DecideIn(t, TransferWriteBack,
		mcpHeaderDocument(`{"Authorization":"Bearer tok-AAAAAAAAAAAA"}`), declared, path...)
	require.Equal(t, Refuse, literal.Disposition)

	identityRef := opencode2DecideIn(t, TransferWriteBack,
		mcpHeaderDocument(`{"Authorization":"Bearer {identity:acme}"}`), declared, path...)
	require.Equal(t, Refuse, identityRef.Disposition)
}

// A secret limited to header fields binds a reference in one of them only.
func TestOpencode2HeaderLimitedSecretBindsItsHeaderOnly(t *testing.T) {
	document := `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://mcp.example.com/mcp",` +
		`"headers":{"Authorization":"${K}","X-API-Key":"${K}"}}}},` +
		`"provider":{"openrouter":{"options":{"apiKey":"${K}"}}}}`
	scopes := map[string]envsecret.HeaderScope{
		"K": {Hosts: []string{"mcp.example.com"}, Fields: []string{"authorization"}},
	}
	parsed, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(document), readback.MaxHashedBytes)
	require.NoError(t, err)
	decide := func(keyPath ...string) Decision {
		return opencode2TransferPolicy().Decides(keyPath, lookupMember(parsed, keyPath...), &PolicyContext{
			Direction: TransferWriteBack, Document: parsed, HeaderScopes: scopes,
			LiteralPlaceholders: map[string]bool{"K": true},
		})
	}

	require.Equal(t, AuthorizedReference,
		decide("mcp", "servers", "jira", "headers", "Authorization").Disposition)
	requireRefused(t, ReasonDependencyMissing, decide("mcp", "servers", "jira", "headers", "X-API-Key"))
	require.Equal(t, Refuse, decide("provider", "openrouter", "options", "apiKey").Disposition)
}

// A header reference to a secret declared for another host is reported like a
// provider key's.
func TestOpencode2HeaderReferenceToAnotherHostIsAConflict(t *testing.T) {
	declared := map[string][]string{"K": {"other.example.com"}}
	path := []string{"mcp", "servers", "jira", "headers", "Authorization"}
	document := mcpHeaderDocument(`{"Authorization":"Bearer ${K}"}`)

	requireRefused(t, ReasonCredentialConflict, opencode2DecideIn(t, TransferSeed, document, declared, path...))
	requireUncoveredSecret(t, opencode2DecideIn(t, TransferWriteBack, document, declared, path...))
}

func TestSplitMCPServerMemberNamesTheSecondEndpoint(t *testing.T) {
	t.Parallel()
	parse := func(content string) *configdecode.TransferDocument {
		document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(content), readback.MaxHashedBytes)
		require.NoError(t, err)
		return document
	}
	endpoint := `"type":"remote","url":"https://a.example.com/m"`
	for name, test := range map[string]struct {
		documents []string
		want      int
		split     bool
	}{
		"native in both":             {[]string{`{"mcp":{"servers":{"a":{` + endpoint + `}}}}`, `{"x":1}`, `{"mcp":{"servers":{"a":{"url":"u"}}}}`}, 2, true},
		"legacy in both":             {[]string{`{"mcp":{"a":{"type":"local"}}}`, `{"mcp":{"a":{"type":"local"}}}`}, 1, true},
		"one spelling each":          {[]string{`{"mcp":{"a":{"url":"u"}}}`, `{"mcp":{"servers":{"a":{"url":"u"}}}}`}, 1, true},
		"a server named servers":     {[]string{`{"mcp":{"servers":{"servers":{"url":"u"}}}}`, `{"mcp":{"servers":{"servers":{"url":"v"}}}}`}, 1, true},
		"different servers":          {[]string{`{"mcp":{"servers":{"a":{"url":"u"}}}}`, `{"mcp":{"servers":{"b":{"url":"u"}}}}`}, 0, false},
		"endpoint in one member":     {[]string{`{"mcp":{"servers":{"a":{"url":"u"}}}}`, `{"mcp":{"servers":{"a":{"enabled":true}}}}`}, 0, false},
		"legacy container is alone":  {[]string{`{"mcp":{"servers":{}}}`, `{"mcp":{"servers":{}}}`}, 0, false},
		"no mcp":                     {[]string{`{}`, `{}`}, 0, false},
		"legacy after the container": {[]string{`{"mcp":{"servers":{},"a":{"url":"u"}}}`, `{"mcp":{"servers":{},"a":{"url":"u"}}}`}, 1, true},
		"servers named url and type": {[]string{`{"mcp":{"servers":{"url":{"type":"remote"}}}}`, `{"mcp":{"servers":{"type":{"type":"remote"}}}}`}, 0, false},
	} {
		documents := make([]*configdecode.TransferDocument, 0, len(test.documents))
		for _, content := range test.documents {
			documents = append(documents, parse(content))
		}

		index, split := SplitMCPServerMember(documents)

		require.Equal(t, test.split, split, name)
		require.Equal(t, test.want, index, name)
	}
}

func TestOpencode2HeaderDollarReferenceNeedsTheLiteralPlaceholder(t *testing.T) {
	declared := map[string][]string{"K": {"mcp.example.com"}}
	path := []string{"mcp", "servers", "jira", "headers", "Authorization"}
	parsed, err := configdecode.ParseTransfer(configdecode.FormatJSON,
		[]byte(mcpHeaderDocument(`{"Authorization":"Bearer ${K}"}`)), readback.MaxHashedBytes)
	require.NoError(t, err)

	decision := opencode2TransferPolicy().Decides(path, lookupMember(parsed, path...), &PolicyContext{
		Direction: TransferSeed, Document: parsed, DeclaredEnvVars: declared,
		LiteralPlaceholders: map[string]bool{},
	})

	requireRefused(t, ReasonUnauthorizedReference, decision)
}

func TestOpencode2HeaderDecisionsAndBindings(t *testing.T) {
	t.Parallel()
	path := []string{"mcp", "servers", "jira", "headers", "Authorization"}
	decide := func(header string, declared map[string][]string, literal map[string]bool) Decision {
		return opencode2DecideWith(t, mcpHeaderDocument(header), &PolicyContext{
			Direction: TransferSeed, DeclaredEnvVars: declared, LiteralPlaceholders: literal,
		}, path...)
	}
	covering := map[string][]string{"K": {"mcp.example.com", "*.example.com", "other.example.org"}}

	envForm := decide(`{"Authorization":"Bearer {env:K}"}`, covering, nil)
	require.Equal(t, AuthorizedReference, envForm.Disposition, "an {env:} reference needs no literal placeholder")
	require.Equal(t, "K", envForm.Binding.EnvVar)
	require.Equal(t, []string{"mcp.example.com", "*.example.com"}, envForm.Binding.Hosts)
	requireRefused(t, ReasonUnauthorizedReference,
		decide(`{"Authorization":"Bearer ${K}"}`, covering, map[string]bool{}))
	requireRefused(t, ReasonMCPHeaderUnsupported, decide(`{"Authorization":1}`, nil, nil), "a number")
	requireRefused(t, ReasonMCPHeaderUnsupported, decide(`{"Authorization":true}`, nil, nil), "a boolean")
	requireRefused(t, ReasonMCPHeaderUnsupported, decide(`{"Authorization":"Bearer "}`, nil, nil), "a prefix alone")
	requireRefused(t, ReasonMCPHeaderUnsupported, decide(`{"Authorization":"a b"}`, nil, nil), "whitespace")
	require.Equal(t, "bEaReR ", decide(`{"Authorization":"bEaReR tok-AAAAAAAAAAAA"}`, nil, nil).Binding.Prefix)
}

func TestOpencode2HeaderTokenNeedsAUsableHTTPSServer(t *testing.T) {
	t.Parallel()
	for name, server := range map[string]string{
		"no url":           `{"type":"remote","headers":{"Authorization":"tok-AAAAAAAAAAAA"}}`,
		"unparsable url":   `{"type":"remote","url":"https://a b.example.com/m","headers":{"Authorization":"tok-AAAAAAAAAAAA"}}`,
		"userinfo in url":  `{"type":"remote","url":"https://user:pw@mcp.example.com/m","headers":{"Authorization":"tok-AAAAAAAAAAAA"}}`,
		"trailing dot":     `{"type":"remote","url":"https://mcp.example.com./m","headers":{"Authorization":"tok-AAAAAAAAAAAA"}}`,
		"dotted localhost": `{"type":"remote","url":"https://localhost./m","headers":{"Authorization":"tok-AAAAAAAAAAAA"}}`,
		"short loopback":   `{"type":"remote","url":"https://127.1/m","headers":{"Authorization":"tok-AAAAAAAAAAAA"}}`,
		"decimal loopback": `{"type":"remote","url":"https://2130706433/m","headers":{"Authorization":"tok-AAAAAAAAAAAA"}}`,
		"unspecified v4":   `{"type":"remote","url":"https://0.0.0.0/m","headers":{"Authorization":"tok-AAAAAAAAAAAA"}}`,
		"unspecified v6":   `{"type":"remote","url":"https://[::]/m","headers":{"Authorization":"tok-AAAAAAAAAAAA"}}`,
		"hex loopback":     `{"type":"remote","url":"https://0x7f000001/m","headers":{"Authorization":"tok-AAAAAAAAAAAA"}}`,
		"hex dotted":       `{"type":"remote","url":"https://0x7f.0.0.1/m","headers":{"Authorization":"tok-AAAAAAAAAAAA"}}`,
		"below localhost":  `{"type":"remote","url":"https://app.localhost/m","headers":{"Authorization":"tok-AAAAAAAAAAAA"}}`,
		"no type":          `{"url":"https://mcp.example.com/m","headers":{"Authorization":"tok-AAAAAAAAAAAA"}}`,
		"a local type":     `{"type":"local","url":"https://mcp.example.com/m","headers":{"Authorization":"tok-AAAAAAAAAAAA"}}`,
		"an empty headers": `{"type":"remote","url":"https://mcp.example.com/m","headers":{}}`,
		"headers a string": `{"type":"remote","url":"https://mcp.example.com/m","headers":"x"}`,
	} {
		result := opencode2Seed(t, `{"mcp":{"servers":{"jira":`+server+`}}}`, "mcp.servers.jira.**")

		require.NotEmpty(t, result.Refusals, name)
		require.Empty(t, result.Credentials, name)
	}
}

// A server named like the header table is judged as a server, so its refusal
// sits at the server, not at one of its members read as a header.
func TestOpencode2ServerNamedHeadersIsJudgedAsAServer(t *testing.T) {
	t.Parallel()
	result := opencode2Seed(t,
		`{"mcp":{"servers":{"headers":{"type":"remote","url":"https://mcp.example.com/m"}}}}`, "mcp.servers.headers.**")

	require.Len(t, result.Refusals, 1)
	require.Equal(t, []string{"mcp", "servers", "headers"}, result.Refusals[0].Location)
}

func TestOpencode2HeaderDecisionRefusesUserinfoInTheURL(t *testing.T) {
	t.Parallel()
	document := `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://user:pw@mcp.example.com/m",` +
		`"headers":{"Authorization":"tok-AAAAAAAAAAAA"}}}}}`

	decision := opencode2DecideWith(t, document, &PolicyContext{Direction: TransferSeed},
		"mcp", "servers", "jira", "headers", "Authorization")

	requireRefused(t, ReasonMCPHeaderUnsupported, decision)
}

// A public address literal is a host like any other: only the spellings that
// resolvers read differently are refused.
func TestOpencode2HeaderTokenAcceptsAPublicAddressLiteral(t *testing.T) {
	t.Parallel()
	result := opencode2Seed(t, `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://93.184.216.34/m",`+
		`"headers":{"Authorization":"tok-AAAAAAAAAAAA"}}}}}`, "mcp.servers.jira.**")

	require.Empty(t, result.Refusals)
	require.Len(t, result.Credentials, 1)
	require.Equal(t, []string{"93.184.216.34"}, result.Credentials[0].Hosts)
}

// A header that is no credential is an ordinary setting of the server: the
// user tier authorizes it and the value is copied as written.
func TestOpencode2CopiesAHeaderThatIsNoCredentialUnderTheUserTier(t *testing.T) {
	t.Parallel()
	document := mcpHeaderDocument(`{"X-Project":"abc","Authorization":"Bearer tok-AAAAAAAAAAAA"}`)

	offered := opencode2Seed(t, document)
	copied := opencode2Seed(t, document, "mcp.servers.jira.**")

	require.Equal(t, []DeclarablePath{{Path: []string{"mcp", "servers", "jira"}, Container: true}}, offered.Declarable)
	require.Empty(t, copied.Refusals)
	require.Contains(t, string(copied.Content), `"X-Project": "abc"`)
	require.Len(t, copied.Credentials, 1, "only the Authorization token became a secret")
}

func TestOpencode2NeverCopiesARoutingOrSessionHeader(t *testing.T) {
	t.Parallel()
	for _, header := range []string{"Cookie", "set-cookie", "Proxy-Authorization", "HOST"} {
		document := mcpHeaderDocument(`{"` + header + `":"x"}`)

		result := opencode2Seed(t, document, "mcp.**")

		require.Equal(t, []TransferReason{ReasonMCPHeaderUnsupported}, reasons(result.Refusals), header)
		require.Empty(t, result.Declarable, header)
	}
}

// A refused header names its server when the server id fits the reviewed
// grammar, and never prints a value or an id outside the grammar.
func TestOpencode2RefusedHeaderNamesItsServerWithoutItsValue(t *testing.T) {
	t.Parallel()
	const value = "session-AAAAAAAAAAAAAAAA"
	shown := opencode2Seed(t, mcpHeaderDocument(`{"Cookie":"`+value+`"}`), "mcp.**")
	hidden := opencode2Seed(t,
		`{"mcp":{"servers":{"Jira Prod":{"type":"remote","url":"https://mcp.example.com/m","headers":{"Cookie":"`+
			value+`"}}}}}`, "mcp.**")

	require.Equal(t, []string{"mcp.servers.jira.headers.Cookie"}, locations(shown.Refusals))
	require.Equal(t, []string{"mcp.servers.<key 1>"}, locations(hidden.Refusals))
	for _, refusals := range [][]TransferRefusal{shown.Refusals, hidden.Refusals} {
		text := Render("opencode.jsonc", "opencode2", TransferSeed, refusals)
		require.NotContains(t, text, value)
	}
}

// A server id or header name of the reviewed grammar is shown in a refusal, but
// stays an unnamed key: the member-key checks still judge it, and a name that
// reads as a reference or a secret is neither shown nor admitted.
func TestOpencode2ShownSegmentsKeepTheMemberKeyChecks(t *testing.T) {
	t.Parallel()
	policy := opencode2Policy{}
	for _, path := range []string{"mcp.jira", "mcp.servers.jira", "mcp.servers.jira.headers.Cookie"} {
		require.True(t, policy.ShownSegment(strings.Split(path, ".")), path)
		require.False(t, policy.StaticSegment(strings.Split(path, ".")), path)
	}
	for _, path := range [][]string{
		{"mcp", "servers", "Jira Prod"},
		{"mcp", "servers", "sk-ant-api03-aaaaaaaaaaaaaaaaaaaaaaaa"},
		{"mcp", "servers", "jira", "headers", "ghp_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"},
		{"mcp", "servers", "jira", "headers", "bad header"},
		{"mcp", "sk-ant-api03-aaaaaaaaaaaaaaaaaaaaaaaa"},
	} {
		require.False(t, policy.ShownSegment(path), strings.Join(path, "."))
	}
	for _, key := range []string{"sk-ant-api03-AAAAAAAAAAAAAAAAAAAAAAAA", "ghp_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"} {
		document := `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://mcp.example.com/m","headers":{"` + key + `":"x"}}}}}`

		result := opencode2Seed(t, document, "mcp.**")

		require.NotEmpty(t, result.Refusals, key)
		for _, refusal := range result.Refusals {
			require.NotContains(t, strings.Join(refusal.Location, "."), key)
		}
	}
}

// A provider endpoint host that is a pattern would scope the key to every host
// it matches, so no secret scope may be derived from it.
func TestOpencode2ProviderKeyNeverTakesAWildcardEndpointHost(t *testing.T) {
	t.Parallel()
	for _, baseURL := range []string{
		"https://*/v1", "https://*.com/v1", "https://a*.example.com/v1", "https://exa mple.com/v1",
	} {
		for _, direction := range []Direction{TransferSeed, TransferWriteBack} {
			for _, apiKey := range []string{"sk-literal-key", "${K}", "{env:K}"} {
				document := `{"provider":{"p":{"options":{"baseURL":"` + baseURL + `","apiKey":"` + apiKey + `"}}}}`

				decision := opencode2DecideIn(t, direction, document,
					map[string][]string{"K": {"*", "*.com", "a*.example.com"}}, "provider", "p", "options", "apiKey")

				requireRefused(t, ReasonCredentialUnclassified, decision, "%s %s %d", baseURL, apiKey, direction)
			}
		}
	}
}

func TestOpencode2RefusesAHeaderNameThatIsNoHTTPToken(t *testing.T) {
	t.Parallel()
	for _, header := range []string{
		"Authorization ", "Proxy-Authorization\u00a0", "Host ", "X Auth Token", "X-" + strings.Repeat("a", 63),
	} {
		result := opencode2Seed(t, mcpHeaderDocument(`{"`+header+`":"tok-AAAAAAAAAAAA"}`), "mcp.**")

		require.Equal(t, []TransferReason{ReasonMCPHeaderUnsupported}, reasons(result.Refusals), header)
		require.Empty(t, result.Credentials, header)
	}
}

// A write-back refusal prints a server id and a header name of the reviewed
// grammar, as a seed refusal does.
func TestOpencode2WriteBackRefusalLocationShowsAReviewedServerId(t *testing.T) {
	t.Parallel()
	comparison := writeBackComparison{policy: opencode2WriteBackPolicy(t), file: "opencode.jsonc"}

	shown := comparison.refusal([]string{"mcp", "servers", "jira", "headers", "Authorization"})
	hidden := comparison.refusal([]string{"mcp", "servers", "Jira Prod"})

	require.Equal(t, []string{"mcp", "servers", "jira", "headers", "Authorization"}, shown.Refusal.Location)
	require.Equal(t, []string{"mcp", "servers", "<key 1>"}, hidden.Refusal.Location)
}

func TestOpencode2EnvVarSegmentKeepsOnlyASCIILettersAndDigits(t *testing.T) {
	t.Parallel()
	for input, want := range map[string]string{
		"az": "AZ", "AZ": "AZ", "09": "09", "a-b.c": "A_B_C", "é": "_", "٣": "_", "_": "_",
		"`@[{/:": "______", "x_y": "X_Y",
	} {
		require.Equal(t, want, envVarSegment(input), input)
	}
}

func TestOpencode2CredentialHeaderNamesReadInAnyCase(t *testing.T) {
	t.Parallel()
	for _, header := range []string{"PRIVATE-ToKeN", "private-token", "XAuthToken", "x-api-key", "Authorization"} {
		require.True(t, mcpCredentialHeader(header), header)
	}
	for _, header := range []string{"X-Project", "Accept", "X-Tokens-Used"} {
		require.False(t, mcpCredentialHeader(header), header)
	}
}

func TestOpencode2AHeaderThatIsNoCredentialIsLeftToTheUserTier(t *testing.T) {
	t.Parallel()
	decision := opencode2DecideWith(
		t,
		mcpHeaderDocument(`{"X-Project":"abc"}`),
		&PolicyContext{Direction: TransferSeed},
		"mcp",
		"servers",
		"jira",
		"headers",
		"X-Project",
	)

	require.Equal(t, Unreviewed, decision.Disposition)
}

func TestOpencode2ProviderKeyKeepsAPlainEndpointHost(t *testing.T) {
	t.Parallel()
	for _, baseURL := range []string{"https://api.example.com/v1", "https://api.example.com:443/v1", "https://[2001:db8::1]/v1"} {
		document := `{"provider":{"p":{"options":{"baseURL":"` + baseURL + `","apiKey":"sk-literal-key"}}}}`

		decision := opencode2DecideIn(t, TransferSeed, document, nil, "provider", "p", "options", "apiKey")

		require.Equal(t, StaticCredential, decision.Disposition, baseURL)
	}
}

// The runtime substitutes a secret only on port 443, so a credential for an https
// endpoint on another port is neither stored nor offered; a declared reference
// stays the user's choice.
func TestOpencode2RefusesACredentialForAnEndpointOnAnotherPort(t *testing.T) {
	t.Parallel()
	declared := map[string][]string{"K": {"h.example.com"}}
	provider := func(direction Direction, address, credential string, declared map[string][]string) Decision {
		return opencode2DecideIn(t, direction,
			`{"provider":{"p":{"options":{"baseURL":"`+address+`","apiKey":"`+credential+`"}}}}`, declared,
			"provider", "p", "options", "apiKey")
	}
	header := func(direction Direction, address, credential string, declared map[string][]string) Decision {
		return opencode2DecideIn(t, direction,
			`{"mcp":{"servers":{"jira":{"type":"remote","url":"`+address+`",`+
				`"headers":{"Authorization":"Bearer `+credential+`"}}}}}`, declared,
			"mcp", "servers", "jira", "headers", "Authorization")
	}
	for name, decide := range map[string]func(Direction, string, string, map[string][]string) Decision{
		"provider": provider, "mcp": header,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, address := range []string{"https://h.example.com:8443/v1", "https://h.example.com:80/v1"} {
				for _, credential := range []string{"tok-AAAAAAAAAAAA", "{env:K}", "${K}"} {
					decision := decide(TransferSeed, address, credential, nil)
					requireRefused(t, ReasonCredentialEndpointPort, decision, "%s for %s", credential, address)
					require.Nil(t, decision.Binding, "nothing is offered for %s", credential)
				}
				for _, direction := range []Direction{TransferSeed, TransferWriteBack} {
					for _, reference := range []string{"{env:K}", "${K}"} {
						require.Equal(
							t,
							AuthorizedReference,
							decide(
								direction,
								address,
								reference,
								declared,
							).Disposition,
							"%s for %s",
							reference,
							address,
						)
					}
				}
			}
			for _, address := range []string{
				"https://h.example.com/v1", "https://h.example.com:/v1", "https://h.example.com:443/v1",
				"https://h.example.com:0443/v1",
			} {
				require.Equal(t, StaticCredential,
					decide(TransferSeed, address, "tok-AAAAAAAAAAAA", nil).Disposition, address)
				undeclared := decide(TransferSeed, address, "{env:K}", nil)
				requireRefused(t, ReasonDependencyMissing, undeclared, address)
				require.NotNil(t, undeclared.Binding, "the secret is offered for %s", address)
			}
		})
	}
	const otherPort = "https://h.example.com:8443/v1"
	const literalKey = `{"provider":{"p":{"options":{"baseURL":"` + otherPort + `","apiKey":"tok-AAAAAAAAAAAA"}}}}`
	const changedKey = `{"provider":{"p":{"options":{"baseURL":"` + otherPort + `","apiKey":"tok-BBBBBBBBBBBB"}}}}`
	baseline, err := FingerprintEffect(opencode2TransferPolicy(), parsedEffect(t, literalKey))
	require.NoError(t, err)
	existing := opencode2DecideWith(t, literalKey, &PolicyContext{
		Direction: TransferWriteBack, Baseline: baseline,
	}, "provider", "p", "options", "apiKey")
	require.Equal(t, StaticCredential, existing.Disposition,
		"a literal the managed config already holds must not block the write-back")
	newLiteral := opencode2DecideWith(t, literalKey, &PolicyContext{
		Direction: TransferWriteBack, Baseline: EffectFingerprint{},
	}, "provider", "p", "options", "apiKey")
	requireRefused(t, ReasonCredentialEndpointPort, newLiteral, "a new literal is refused on an unintercepted port")
	changedLiteral := opencode2DecideWith(t, changedKey, &PolicyContext{
		Direction: TransferWriteBack, Baseline: baseline,
	}, "provider", "p", "options", "apiKey")
	requireRefused(
		t,
		ReasonCredentialEndpointPort,
		changedLiteral,
		"a changed literal is refused on an unintercepted port",
	)
	requireRefused(t, ReasonDependencyMissing, provider(TransferWriteBack, otherPort, "{env:K}", nil))
	requireRefused(t, ReasonDependencyMissing, header(TransferWriteBack, otherPort, "{env:K}", nil))
	for _, local := range []string{"https://localhost:8443/v1", "https://127.0.0.1:8443/v1"} {
		require.Equal(t, StaticCredential, provider(TransferSeed, local, "tok-AAAAAAAAAAAA", nil).Disposition,
			"port 443 would not help on %s either", local)
		requireRefused(t, ReasonDependencyMissing, provider(TransferSeed, local, "{env:K}", nil), local)
	}
}

// An {env:NAME} reference nothing declares names the secret that would satisfy
// it, so the seed can offer to create it; a ${NAME} reference, which needs the
// literal placeholder declared by hand, does not.
func TestOpencode2UndeclaredEnvReferenceNamesTheMissingSecret(t *testing.T) {
	t.Parallel()
	provider := func(apiKey string) Decision {
		return opencode2Decide(t,
			`{"provider":{"p":{"options":{"baseURL":"https://api.example.com/v1","apiKey":"`+apiKey+`"}}}}`, nil,
			"provider", "p", "options", "apiKey")
	}
	header := func(value string) Decision {
		return opencode2DecideWith(t, mcpHeaderDocument(`{"Authorization":"`+value+`"}`),
			&PolicyContext{Direction: TransferSeed}, "mcp", "servers", "jira", "headers", "Authorization")
	}

	envProvider := provider("{env:K}")
	require.Equal(t, ReasonDependencyMissing, envProvider.Reason)
	require.Equal(t, &CredentialBinding{
		Provider: "p", EnvVar: "K", Hosts: []string{"api.example.com"}, Host: "api.example.com", Form: ReferenceEnv,
	}, envProvider.Binding)
	envHeader := header("Bearer {env:K}")
	require.Equal(t, ReasonDependencyMissing, envHeader.Reason)
	require.Equal(t, "K", envHeader.Binding.EnvVar)
	require.Equal(t, "mcp.example.com", envHeader.Binding.Host)
	require.Equal(t, []string{"authorization"}, envHeader.Binding.HeaderFields())

	require.Nil(t, provider("${K}").Binding)
	require.Nil(t, header("${K}").Binding)
	write := opencode2DecideIn(t, TransferWriteBack,
		`{"provider":{"p":{"options":{"baseURL":"https://api.example.com/v1","apiKey":"{env:K}"}}}}`, nil,
		"provider", "p", "options", "apiKey")
	require.Nil(t, write.Binding, "a write-back never offers to create a secret")
}

func TestTransferListsTheSecretsAnEnvReferenceLacks(t *testing.T) {
	t.Parallel()
	result := opencode2Seed(t, `{"provider":{"p":{"options":{"baseURL":"https://api.example.com/v1",`+
		`"apiKey":"{env:K}"}}},"mcp":{"servers":{"jira":{"type":"remote","url":"https://mcp.example.com/m",`+
		`"headers":{"Authorization":"Bearer {env:J}"}}}}}`, "mcp.servers.jira.**")

	require.ElementsMatch(t, []MissingSecret{
		{
			EnvVar: "K", Host: "api.example.com",
			Path: []string{"provider", "p", "options", "apiKey"},
		},
		{
			EnvVar: "J", Host: "mcp.example.com", HeaderFields: []string{"authorization"},
			Path: []string{"mcp", "servers", "jira", "headers", "Authorization"},
		},
	}, result.Missing)
}

func TestOpencode2OffersNoMissingSecretForAHostASecretCannotBeScopedTo(t *testing.T) {
	t.Parallel()
	for _, host := range []string{"api_x.example.com", "localhost", opencode2HostGateway, "127.0.0.1"} {
		document := `{"provider":{"p":{"options":{"baseURL":"https://` + host + `/v1","apiKey":"{env:P_KEY}"}}}}`

		result := opencode2Seed(t, document)

		require.Empty(t, result.Missing, host)
		require.NotEmpty(t, result.Refusals, host)
	}
}

func TestOpencode2OffersASecretForAReferenceOnlyWhenItsBaseURLIsAccepted(t *testing.T) {
	t.Parallel()
	cases := map[string]bool{
		`"baseURL":"http://remote.example.com/v1",`:          false,
		`"baseURL":"ftp://remote.example.com/v1",`:           false,
		`"baseURL":"https://user:pw@remote.example.com/v1",`: false,
		`"baseURL":"https://remote.example.com/v1?x=1",`:     false,
		`"baseURL":"https://remote.example.com/v1#frag",`:    false,
		`"baseURL":"https://remote.example.com/unknown/v2",`: true,
		`"baseURL":"https://remote.example.com/v1",`:         true,
		``: true,
	}
	for baseURL, wantMissing := range cases {
		document := `{"provider":{"openrouter":{"options":{` + baseURL + `"apiKey":"{env:K}"}}}}`

		result := opencode2Seed(t, document)

		require.Equal(t, wantMissing, len(result.Missing) == 1, baseURL)
	}
}

func TestOpencode2OffersNoMissingSecretForAnAmbiguouslySpelledHost(t *testing.T) {
	t.Parallel()
	for _, host := range []string{"api.example.com.", "0x7f.1", "x.localhost"} {
		document := `{"provider":{"p":{"options":{"baseURL":"https://` + host + `/v1","apiKey":"{env:K}"}}}}`

		require.Empty(t, opencode2Seed(t, document).Missing, host)
	}
}

func TestOpencode2KeepsTheMissingSecretsOfAReferenceUnderAnUnreviewedPath(t *testing.T) {
	t.Parallel()
	document := `{"mcp":{"servers":{"jira":{"type":"remote","url":"https://mcp.example.com/m",` +
		`"headers":{"Authorization":"Bearer {env:JIRA_TOKEN}"}}}}}`

	result := opencode2Seed(t, document)

	require.Len(t, result.Missing, 1)
	require.Equal(t, "JIRA_TOKEN", result.Missing[0].EnvVar)
}

func TestOpencode2NeverOffersASecretNamedLikeASystemVariable(t *testing.T) {
	t.Parallel()
	for name, offered := range map[string]bool{
		"PATH": false, "HOME": false, "BROWSER": false, "UV_NATIVE_TLS": false, "FTP_PROXY": false, "DOCKER_CONFIG": false, "LD_PRELOAD": false, "LC_ALL": false, "XDG_CONFIG_HOME": false, "MSB_X": false,
		"SSL_CERT_FILE": false, "BASH_ENV": false, "DYLD_LIBRARY_PATH": false, "TZ": false, "path": false,
		"HTTPS_PROXY": false, "https_proxy": false, "NODE_OPTIONS": false, "GIT_SSH_COMMAND": false, "DOCKER_HOST": false,
		"AGENTS_SANDBOX_HOME": false, "NPM_CONFIG_REGISTRY": false, "PYTHONPATH": false, "SSH_AUTH_SOCK": false,
		"JIRA_TOKEN": true, "PATHS": true, "MY_HOME": true, "API_KEY": true,
	} {
		document := `{"provider":{"p":{"options":{"baseURL":"https://api.example.com/v1","apiKey":"{env:` + name + `}"}}}}`

		decision := opencode2DecideIn(t, TransferSeed, document, nil, "provider", "p", "options", "apiKey")

		require.Equal(t, offered, decision.Binding != nil, name)
	}
}

func TestOpencode2OffersAGlobalIPv6EndpointHostAsWritten(t *testing.T) {
	t.Parallel()
	document := `{"provider":{"p":{"options":{"baseURL":"https://[2001:db8::1]/v1","apiKey":"{env:P_API_KEY}"}}}}`

	decision := opencode2DecideIn(t, TransferSeed, document, nil, "provider", "p", "options", "apiKey")

	require.NotNil(t, decision.Binding)
	require.Equal(t, "2001:db8::1", decision.Binding.Host)
}

func TestOpencode2NeverOffersAnAgentOwnedVariableForAnMCPHeader(t *testing.T) {
	t.Parallel()
	for name, offered := range map[string]bool{"OPENCODE_SERVER_PASSWORD": false, "JIRA_TOKEN": true} {
		document := `{"mcp":{"servers":{"s":{"type":"remote","url":"https://x.example.com/m",` +
			`"headers":{"X-API-Key":"{env:` + name + `}"}}}}}`

		decision := opencode2DecideIn(t, TransferSeed, document, nil, "mcp", "servers", "s", "headers", "X-API-Key")

		require.Equal(t, offered, decision.Binding != nil, name)
	}
}

// Every variable a profile sets in the guest is one the user's secret must not
// replace, so a new profile variable fails here until the list names it.
func TestSystemVariableNamesCoverEveryProfileGuestVariable(t *testing.T) {
	t.Parallel()
	for _, agentName := range agent.Names() {
		profile, ok := agent.Lookup(agentName)
		require.True(t, ok, agentName)
		for name := range profile.ImageSpec().AgentEnv {
			require.True(t, systemVariableName(name), "%s sets %s in the guest", agentName, name)
		}
	}
}

func TestSystemVariableNameMatchesEveryListedNameAndPrefix(t *testing.T) {
	t.Parallel()
	for _, name := range systemVariableNames {
		require.True(t, systemVariableName(name), name)
		require.True(t, systemVariableName(strings.ToLower(name)), name)
	}
	for _, prefix := range systemVariablePrefixes {
		require.True(t, systemVariableName(prefix+"ANYTHING"), prefix)
	}
	for _, name := range []string{"JIRA_TOKEN", "OPENROUTER_API_KEY", "GOOGLE_API_KEY", "PATHS", "MY_HOME", "CIRCLE_TOKEN"} {
		require.False(t, systemVariableName(name), name)
	}
}

func TestOpencode2NeverOffersASecretForAnOverlongNameOrHost(t *testing.T) {
	t.Parallel()
	name := strings.Repeat("A", 256)
	host := strings.Repeat("a", 250) + ".com"
	for label, document := range map[string]string{
		"name": `{"provider":{"p":{"options":{"baseURL":"https://api.example.com/v1","apiKey":"{env:` + name + `}"}}}}`,
		"host": `{"provider":{"p":{"options":{"baseURL":"https://` + host + `/v1","apiKey":"{env:K}"}}}}`,
	} {
		require.Empty(t, opencode2Seed(t, document).Missing, label)
	}
}

const githubBearer = `{"Authorization":"Bearer tok-AAAAAAAAAAAA"}`

func githubServer(endpoint, oauth, headers string) string {
	fields := `"type":"remote","url":"` + endpoint + `"`
	if oauth != "" {
		fields += `,"oauth":` + oauth
	}
	if headers != "" {
		fields += `,"headers":` + headers
	}
	return `{` + fields + `}`
}

func TestOpencode2AdmitsTheReviewedGitHubServerWithItsTokenHeader(t *testing.T) {
	for name, document := range map[string]string{
		"native":           `{"mcp":{"servers":{"github":` + githubServer(githubEndpoint, "false", githubBearer) + `}}}`,
		"legacy":           `{"mcp":{"github":` + githubServer(githubEndpoint, "false", githubBearer) + `}}`,
		"read-only":        `{"mcp":{"servers":{"github":` + githubServer(githubReadonlyURL, "false", githubBearer) + `}}}`,
		"upper-case field": `{"mcp":{"github":` + githubServer(githubEndpoint, "false", `{"AUTHORIZATION":"Bearer tok-AAAAAAAAAAAA"}`) + `}}`,
		"lower-case field": `{"mcp":{"github":` + githubServer(githubEndpoint, "false", `{"authorization":"Bearer tok-AAAAAAAAAAAA"}`) + `}}`,
	} {
		t.Run(name, func(t *testing.T) {
			result := opencode2Seed(t, document)

			require.Empty(t, result.Refusals)
			require.Len(t, result.Credentials, 1)
			credential := result.Credentials[0]
			require.Equal(t, "MCP_GITHUB_TOKEN", credential.EnvVar)
			require.Equal(t, "tok-AAAAAAAAAAAA", credential.Value)
			require.Equal(t, []string{"api.githubcopilot.com"}, credential.Hosts)
			require.Equal(t, "authorization", credential.Field)
			require.NotContains(t, string(result.Content), "tok-AAAAAAAAAAAA")
		})
	}
}

func TestOpencode2LeavesAnyOtherGitHubEntryToTheUserTier(t *testing.T) {
	for name, server := range map[string]string{
		"other path":          githubServer("https://api.githubcopilot.com/mcp", "false", githubBearer),
		"toolset path":        githubServer("https://api.githubcopilot.com/mcp/x/all", "false", githubBearer),
		"insiders path":       githubServer("https://api.githubcopilot.com/mcp/insiders", "false", githubBearer),
		"plain http":          githubServer("http://api.githubcopilot.com/mcp/", "false", githubBearer),
		"other host":          githubServer("https://copilot-api.octocorp.ghe.com/mcp", "false", githubBearer),
		"no oauth field":      githubServer(githubEndpoint, "", githubBearer),
		"oauth enabled":       githubServer(githubEndpoint, "true", githubBearer),
		"oauth object":        githubServer(githubEndpoint, `{"clientId":"x"}`, githubBearer),
		"no header":           githubServer(githubEndpoint, "false", ""),
		"empty headers":       githubServer(githubEndpoint, "false", `{}`),
		"toolset header":      githubServer(githubEndpoint, "false", `{"Authorization":"Bearer tok-AAAAAAAAAAAA","X-MCP-Toolsets":"repos"}`),
		"only other header":   githubServer(githubEndpoint, "false", `{"X-MCP-Readonly":"true"}`),
		"url is no string":    `{"type":"remote","url":true,"oauth":false,"headers":` + githubBearer + `}`,
		"type is no string":   `{"type":true,"url":"` + githubEndpoint + `","oauth":false,"headers":` + githubBearer + `}`,
		"oauth is a string":   githubServer(githubEndpoint, `"false"`, githubBearer),
		"headers replaced":    `{"type":"remote","url":"` + githubEndpoint + `","oauth":false,"enabled":true}`,
		"headers no object":   githubServer(githubEndpoint, "false", `"Bearer tok-AAAAAAAAAAAA"`),
		"empty authorization": githubServer(githubEndpoint, "false", `{"Authorization":""}`),
		"two words":           githubServer(githubEndpoint, "false", `{"Authorization":"Bearer a b"}`),
		"object value":        githubServer(githubEndpoint, "false", `{"Authorization":{}}`),
		"extra field":         strings.Replace(githubServer(githubEndpoint, "false", githubBearer), `"oauth"`, `"enabled":true,"oauth"`, 1),
		"local type":          strings.Replace(githubServer(githubEndpoint, "false", githubBearer), `"remote"`, `"local"`, 1),
		"environment":         strings.Replace(githubServer(githubEndpoint, "false", githubBearer), `"oauth"`, `"environment":{"A":"b"},"oauth"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			result := opencode2Seed(t, `{"mcp":{"servers":{"github":`+server+`}}}`)

			require.NotEmpty(t, result.Refusals)
		})
	}
}

func TestOpencode2RefusesTheGitHubNameForAnotherServer(t *testing.T) {
	result := opencode2Seed(t, `{"mcp":{"servers":{"github":`+
		githubServer("https://mcp.example.com/mcp", "false", githubBearer)+`}}}`)

	require.NotEmpty(t, result.Refusals)
	require.Empty(t, result.Credentials)
}

func TestReviewedMCPNamesEveryReviewedServerAlone(t *testing.T) {
	t.Parallel()
	const context7 = `{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false}`
	github := githubServer(githubEndpoint, "false", githubBearer)
	for document, reviewed := range map[string]bool{
		`{"mcp":{"github":` + github + `}}`:                                                                                 true,
		`{"mcp":{"servers":{"github":` + github + `}}}`:                                                                     true,
		`{"mcp":{"servers":{"github":` + github + `,"context7":` + context7 + `}}}`:                                         true,
		`{"mcp":{"servers":{"github":` + github + `,"other":{}}}}`:                                                          false,
		`{"mcp":{"github":` + githubServer(githubEndpoint, "false", "") + `}}`:                                              false,
		`{"mcp":{"github":` + githubServer(githubEndpoint, "true", githubBearer) + `}}`:                                     false,
		`{"mcp":{"github":` + githubServer(githubEndpoint, `"false"`, githubBearer) + `}}`:                                  false,
		`{"mcp":{"github":` + githubServer(githubEndpoint, "", githubBearer) + `}}`:                                         false,
		`{"mcp":{"github":{"type":"local","url":"` + githubEndpoint + `","oauth":false,"headers":` + githubBearer + `}}}`:   false,
		`{"mcp":{"github":` + githubServer("https://api.githubcopilot.com/mcp", "false", githubBearer) + `}}`:               false,
		`{"mcp":{"github":{"type":"remote","url":"` + githubEndpoint + `","oauth":false,"enabled":true}}}`:                  false,
		`{"mcp":{"github":{"type":"remote","oauth":false,"enabled":true,"headers":` + githubBearer + `}}}`:                  false,
		`{"mcp":{"github":{"url":"` + githubEndpoint + `","oauth":false,"enabled":true,"headers":` + githubBearer + `}}}`:   false,
		`{"mcp":{"github":{"type":"remote","url":"` + githubEndpoint + `","enabled":true,"headers":` + githubBearer + `}}}`: false,
		`{"mcp":{"other":` + github + `}}`:                                                                                  false,
		`{"mcp":{"servers":{"github":` + github + `},"github":` + github + `}}`:                                             false,
	} {
		require.Equal(t, reviewed, reviewedMCP(lookupMember(parsedEffect(t, document), "mcp")), document)
	}
}

func TestOpencode2ConsentNamesTheEndpointOfEveryReviewedServer(t *testing.T) {
	t.Parallel()
	const context7 = `{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false}`
	document := `{"mcp":{"servers":{"context7":` + context7 + `,"github":` +
		githubServer(githubReadonlyURL, "false", githubBearer) + `}}}`
	walked := opencode2Seed(t, document)
	require.Empty(t, walked.Refusals)

	consent, ok := opencode2WriteBackPolicy(t).Consent([]string{"mcp"}, lookupMember(walked.Installed, "mcp"),
		&PolicyContext{Direction: TransferWriteBack, Document: walked.Installed})

	require.True(t, ok)
	require.Equal(t, ConsentMCP, consent.Kind)
	require.Equal(t, "https://mcp.context7.com/mcp, "+githubReadonlyURL, consent.Integration)
}

func TestOpencode2RefusesTheGitHubServerInBothSpellingsOrUnderACaseVariantName(t *testing.T) {
	github := githubServer(githubEndpoint, "false", githubBearer)
	for name, document := range map[string]string{
		"github in both spellings": `{"mcp":{"github":` + github + `,"servers":{"github":` + github + `}}}`,
		"case variant of the name": `{"mcp":{"GitHub":` + github + `}}`,
	} {
		t.Run(name, func(t *testing.T) {
			require.NotEmpty(t, opencode2Seed(t, document).Refusals)
		})
	}
}

func TestReviewedMCPAdmitsSeveralReviewedServersInTheLegacySpellingToo(t *testing.T) {
	t.Parallel()
	const context7 = `{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false}`
	github := githubServer(githubEndpoint, "false", githubBearer)
	document := `{"mcp":{"github":` + github + `,"context7":` + context7 + `}}`
	node := lookupMember(parsedEffect(t, document), "mcp")

	require.True(t, reviewedMCP(node))
	require.Equal(t, githubEndpoint+", https://mcp.context7.com/mcp", reviewedMCPEndpoints(node))
	require.False(t, reviewedMCP(lookupMember(parsedEffect(t, `{"mcp":{}}`), "mcp")))
	require.False(t, reviewedMCP(lookupMember(parsedEffect(t, `{"mcp":{"GitHub":`+github+`}}`), "mcp")))
	require.Empty(t, reviewedMCPEndpoints(lookupMember(parsedEffect(t, `{"mcp":{"github":{}}}`), "mcp")))
}

// TestOpencode2SeedLimitsAProviderKeyToAuthenticationHeaders: a reviewed
// package's key is substituted in authentication headers only; an unreviewed
// package's stays unlimited.
func TestOpencode2SeedLimitsAProviderKeyToAuthenticationHeaders(t *testing.T) {
	t.Parallel()

	reviewed := opencode2Seed(t, `{"provider":{"openai":{"options":{"apiKey":"sk-openai-literal"}}}}`)
	unreviewed := opencode2Seed(t, `{"provider":{"perplexity":{"options":{"apiKey":"sk-perplexity-literal"}}}}`)

	require.Len(t, reviewed.Credentials, 1)
	require.Equal(t, modelsdev.KeyHeaders(), reviewed.Credentials[0].HeaderFields)
	require.Empty(t, reviewed.Credentials[0].Field, "a provider key sits in no config header")
	require.Len(t, unreviewed.Credentials, 1)
	require.Empty(t, unreviewed.Credentials[0].HeaderFields)
}

// TestOpencode2SeedLimitsAProviderKeyOnlyAtTheProvidersOwnHost: a gateway
// under a listed id, and an unlisted provider, may take the key in a header of
// their own, so their secret stays unlimited; the provider's own host keeps
// the authentication headers.
func TestOpencode2SeedLimitsAProviderKeyOnlyAtTheProvidersOwnHost(t *testing.T) {
	t.Parallel()
	for name, document := range map[string]string{
		"provider's own host": `{"provider":{"openai":{"options":{"apiKey":"sk-literal"}}}}`,
		"provider's own host with trailing dot": `{"provider":{"openai":{"options":{"baseURL":"https://api.openai.com./v1",` +
			`"apiKey":"sk-literal"}}}}`,
		"gateway under a listed id": `{"provider":{"openai":{"options":{"baseURL":"https://gw.example/v1",` +
			`"apiKey":"sk-literal"}}}}`,
		"unlisted provider": `{"provider":{"acme":{"options":{"baseURL":"https://llm.acme.example/v1",` +
			`"apiKey":"sk-literal"}}}}`,
	} {
		seed := opencode2Seed(t, document)

		require.Len(t, seed.Credentials, 1, name)
		if name == "provider's own host" || name == "provider's own host with trailing dot" {
			require.Equal(t, modelsdev.KeyHeaders(), seed.Credentials[0].HeaderFields, name)
		} else {
			require.Empty(t, seed.Credentials[0].HeaderFields, name)
		}
	}

	seed := opencode2Seed(t, `{"provider":{"openai":{"options":{"baseURL":"https://gw.example/v1",`+
		`"apiKey":"{env:K}"}}}}`)
	require.Len(t, seed.Missing, 1)
	require.Equal(t, MissingSecret{
		EnvVar: "K", Host: "gw.example", HeaderFields: nil,
		Path: []string{"provider", "openai", "options", "apiKey"},
	}, seed.Missing[0])

	for name, test := range map[string]struct {
		document string
		want     MissingSecret
	}{
		"env list at the provider's own host": {
			document: `{"providers":{"openai":{"env":["K"]}}}`,
			want: MissingSecret{
				EnvVar: "K", Host: "api.openai.com", HeaderFields: modelsdev.KeyHeaders(),
				Path: []string{"providers", "openai", "env"},
			},
		},
		"env list at a gateway under a listed id": {
			document: `{"providers":{"openai":{"env":["K"],"settings":{"baseURL":"https://gw.example/v1"}}}}`,
			want: MissingSecret{
				EnvVar: "K", Host: "gw.example", HeaderFields: nil,
				Path: []string{"providers", "openai", "env"},
			},
		},
	} {
		seed := opencode2Seed(t, test.document)

		require.Len(t, seed.Missing, 1, name)
		require.Equal(t, test.want, seed.Missing[0], name)
	}
}

// TestOpencode2SeedLimitsAKeyWhoseIDOnlyResemblesAnUnreviewedProvider: a
// config id that is no exact catalogue key is its own provider, outside the
// catalogue, so its key stays unlimited.
func TestOpencode2SeedLimitsAKeyWhoseIDOnlyResemblesAnUnreviewedProvider(t *testing.T) {
	t.Parallel()
	for _, provider := range []string{"cloudflareaigateway", "amazonbedrock"} {
		seed := opencode2Seed(t, `{"provider":{"`+provider+`":{"options":{"apiKey":"sk-literal",`+
			`"baseURL":"https://api.example.com/v1"}}}}`)

		require.Len(t, seed.Credentials, 1, provider)
		require.Empty(t, seed.Credentials[0].HeaderFields, provider)
	}
}

// TestOpencode2AuthorizesAKeyReferenceToAHeaderLimitedSecret: a declaration
// limited to header fields covers a key reference only when it names every
// header the key may be sent in.
func TestOpencode2AuthorizesAKeyReferenceToAHeaderLimitedSecret(t *testing.T) {
	t.Parallel()
	decide := func(provider string, fields ...string) Decision {
		ctx := &PolicyContext{HeaderScopes: map[string]envsecret.HeaderScope{
			"K": {Hosts: []string{"api.openai.com"}, Fields: fields},
		}}
		document := `{"provider":{"` + provider + `":{"options":{"apiKey":"{env:K}",` +
			`"baseURL":"https://api.openai.com/v1"}}}}`
		return opencode2DecideWith(t, document, ctx, "provider", provider, "options", "apiKey")
	}
	superset := []string{"API-Key", "Authorization", "cookie", "x-api-key", "x-goog-api-key"}

	covered := decide("openai", superset...)
	require.Equal(t, AuthorizedReference, covered.Disposition)
	require.Equal(t, modelsdev.KeyHeaders(), covered.Binding.HeaderFields())

	narrow := decide("openai", "authorization")
	require.Equal(t, ReasonDependencyMissing, narrow.Reason)
	require.Equal(t, "it references a secret whose `header_fields` must cover `api-key`, `authorization`, "+
		"`x-api-key`, `x-goog-api-key`, or be removed", narrow.Meaning)

	unlimited := decide("perplexity", superset...)
	require.Equal(t, ReasonDependencyMissing, unlimited.Reason)
	require.Equal(t, "it references a secret whose `header_fields` must be removed", unlimited.Meaning)
}

// TestTransferRefusalStatesTheHeadersAKeyReferenceNeeds: the rendered refusal
// names the headers a narrower declaration lacks.
func TestTransferRefusalStatesTheHeadersAKeyReferenceNeeds(t *testing.T) {
	t.Parallel()

	result := Transfer(TransferRequest{
		Path:      opencode2ConfigPath,
		Content:   []byte(`{"provider":{"openai":{"options":{"apiKey":"{env:K}"}}}}`),
		Policy:    opencode2TransferPolicy(),
		Direction: TransferSeed,
		HeaderScopes: map[string]envsecret.HeaderScope{
			"K": {Hosts: []string{"api.openai.com"}, Fields: []string{"authorization"}},
		},
	})

	rendered := Render("opencode.json", "opencode2", TransferSeed, result.Refusals)
	require.Contains(t, rendered, "`header_fields` must cover `api-key`, `authorization`")
	require.Contains(t, rendered, "Update the existing secret's `header_fields` in `env.secret.yaml`")
	require.NotContains(t, rendered, "Declare the secret in `env.secret.yaml`")
	require.NotContains(t, rendered, "not declared")
}

func TestTransferRefusalForGatewayKeyWithHeaderLimitedSecretRecommendsRemovingItsLimit(t *testing.T) {
	t.Parallel()
	result := Transfer(TransferRequest{
		Path: opencode2ConfigPath,
		Content: []byte(
			`{"provider":{"openai":{"options":{"apiKey":"{env:K}","baseURL":"https://gw.example/v1"}}}}`,
		),
		Policy:       opencode2TransferPolicy(),
		Direction:    TransferSeed,
		UserPatterns: patterns(t, "provider.openai.options.baseURL"),
		HeaderScopes: map[string]envsecret.HeaderScope{
			"K": {Hosts: []string{"gw.example"}, Fields: []string{"authorization"}},
		},
	})

	require.Equal(t, []TransferReason{ReasonDependencyMissing}, reasonsOrNil(result.Refusals))
	rendered := Render("opencode.json", "opencode2", TransferSeed, result.Refusals)
	require.Contains(t, rendered, "Remove `header_fields` from the existing secret in `env.secret.yaml`")
	require.NotContains(t, rendered, "Declare the secret in `env.secret.yaml`")
}

func TestTransferRefusalForGatewayKeyWithHeaderLimitedSecretOnWriteBackRecommendsRemovingItsLimit(t *testing.T) {
	t.Parallel()
	result := Transfer(TransferRequest{
		Path: opencode2ConfigPath,
		Content: []byte(
			`{"provider":{"openai":{"options":{"apiKey":"{env:K}","baseURL":"https://gw.example/v1"}}}}`,
		),
		Policy:       opencode2TransferPolicy(),
		Direction:    TransferWriteBack,
		UserPatterns: patterns(t, "provider.openai.options.baseURL"),
		HeaderScopes: map[string]envsecret.HeaderScope{
			"K": {Hosts: []string{"gw.example"}, Fields: []string{"authorization"}},
		},
	})

	require.Equal(t, []TransferReason{ReasonDependencyMissing}, reasonsOrNil(result.Refusals))
	rendered := Render("opencode.json", "opencode2", TransferWriteBack, result.Refusals)
	require.Contains(t, rendered, "Remove `header_fields` from the existing secret in `env.secret.yaml`")
	require.NotContains(t, rendered, "Declare the secret in `env.secret.yaml`")
}

// The provider examples of opencode's docs whose settings are reviewed.
func TestOpencode2ImportsTheNativeProviderForm(t *testing.T) {
	t.Parallel()
	for name, document := range map[string]string{
		"custom provider": `{"providers":{"acme":{"name":"Acme","env":["ACME_API_KEY"],` +
			`"package":"@opencode/ai/providers/openai-compatible",` +
			`"settings":{"baseURL":"https://llm.acme.example/v1"},` +
			`"models":{"qwen3-coder":{"name":"Qwen 3 Coder"}}}},"model":"acme/qwen3-coder"}`,
		"proxy":    `{"providers":{"anthropic":{"settings":{"baseURL":"https://llm-proxy.example.com/v1"}}}}`,
		"timeouts": `{"providers":{"anthropic":{"settings":{"headerTimeout":600000,"chunkTimeout":false,"timeout":1}}}}`,
		"encoding": `{"providers":{"openai":{"settings":{"encoding":"none","transport":"http"}}}}`,
		"model alias": `{"model":"openai/coding","providers":{"openai":{"models":` +
			`{"coding":{"modelID":"gpt-6.1-sol","name":"GPT-6.1 Sol Coding"}}}}}`,
		"model limits": `{"providers":{"openai":{"package":"aisdk:@ai-sdk/openai","models":{"qwen-coder":` +
			`{"family":"o","capabilities":{"tools":true,"input":["text"],"output":["text"]},` +
			`"limit":{"context":32768,"output":16000,"input":100}},` +
			`"dall-e":{"disabled":true,"cost":{"input":1,"output":2,"cache":{"read":0.5,"write":1}}}}}}}`,
		"local servers": `{"providers":{"lmstudio":{"settings":{"baseURL":"http://localhost:1234/v1"}}}}`,
	} {
		result := opencode2SeedDeclaring(t, document, map[string][]string{"ACME_API_KEY": {"llm.acme.example"}})

		require.Empty(t, result.Refusals, name)
	}
}

func TestOpencode2NativeAPIKeyNeverReachesTheCopy(t *testing.T) {
	t.Parallel()
	result := opencode2Seed(t, `{"providers":{"anthropic":{"settings":{"apiKey":"sk-ant-literal1"}}}}`)

	require.Empty(t, result.Refusals)
	require.NotContains(t, string(result.Content), "sk-ant-literal1")
	require.Contains(t, string(result.Content), "${ANTHROPIC_API_KEY}")
	require.Len(t, result.Credentials, 1)
	require.Equal(t, []string{"api.anthropic.com"}, result.Credentials[0].Hosts)
	require.Equal(t, []string{"providers", "anthropic", "settings", "apiKey"}, result.Credentials[0].Path)
}

func TestOpencode2NativeReferenceIsOffered(t *testing.T) {
	t.Parallel()
	result := opencode2Seed(t, `{"providers":{"ollama":{"settings":`+
		`{"baseURL":"https://ollama.example.com/v1","apiKey":"{env:OLLAMA_API_KEY}"}}}}`)

	require.Equal(t, []TransferReason{ReasonDependencyMissing}, reasonsOrNil(result.Refusals))
	require.Len(t, result.Missing, 1)
	require.Equal(t, "OLLAMA_API_KEY", result.Missing[0].EnvVar)
	require.Equal(t, "ollama.example.com", result.Missing[0].Host)

	declared := opencode2SeedDeclaring(t, `{"providers":{"ollama":{"settings":`+
		`{"baseURL":"https://ollama.example.com/v1","apiKey":"{env:OLLAMA_API_KEY}"}}}}`,
		map[string][]string{"OLLAMA_API_KEY": {"ollama.example.com"}})
	require.Empty(t, declared.Refusals)
}

func TestOpencode2NativeProviderRefusals(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		document string
		reason   TransferReason
	}{
		"env of an undeclared name": {
			`{"providers":{"anthropic":{"env":["ACME_API_KEY"]}}}`, ReasonDependencyMissing,
		},
		"env of another host": {
			`{"providers":{"anthropic":{"env":["OPENROUTER_API_KEY"]}}}`, ReasonCredentialConflict,
		},
		"env holding no name": {
			`{"providers":{"anthropic":{"env":["sk-ant-abc 123"]}}}`, ReasonValueOutsideDomain,
		},
		"env of an unknown endpoint": {
			`{"providers":{"acme":{"env":["OPENROUTER_API_KEY"]}}}`, ReasonCredentialUnclassified,
		},
		"env sent over http": {
			`{"providers":{"openrouter":{"env":["OPENROUTER_API_KEY"],` +
				`"settings":{"baseURL":"http://openrouter.ai/api/v1"}}}}`, ReasonValueOutsideDomain,
		},
		"foreign package": {`{"providers":{"acme":{"package":"@acme/opencode-provider"}}}`, ReasonValueOutsideDomain},
		"other catalogue package": {
			`{"providers":{"anthropic":{"package":"aisdk:@ai-sdk/openai"}}}`, ReasonValueOutsideDomain,
		},
		"provider headers": {`{"providers":{"openai":{"headers":{"X-Tenant":"eng"}}}}`, ReasonExcludedPath},
		"identity":         {`{"providers":{"openai":{"identity":"acme"}}}`, ReasonExcludedPath},
		"secret setting": {
			`{"providers":{"amazon-bedrock":{"settings":{"secretAccessKey":"abc"}}}}`, ReasonExcludedPath,
		},
		"an unlisted endpoint path": {
			`{"providers":{"anthropic":{"settings":{"baseURL":"https://proxy.example/anthropic"}}}}`,
			ReasonUnsupportedPath,
		},
		"an unparsable endpoint": {
			`{"providers":{"anthropic":{"settings":{"baseURL":"https://[::1/x"}}}}`, ReasonValueOutsideDomain,
		},
		"a query in the endpoint": {
			`{"providers":{"anthropic":{"settings":{"baseURL":"https://proxy.example/anthropic?k=v"}}}}`,
			ReasonValueOutsideDomain,
		},
		"a key over http": {
			`{"providers":{"anthropic":{"settings":{"apiKey":"sk-x","baseURL":"http://proxy.example/a"}}}}`,
			ReasonValueOutsideDomain,
		},
		"model key": {
			`{"providers":{"openai":{"models":{"m":{"settings":{"apiKey":"abc"}}}}}}`, ReasonExcludedPath,
		},
		"model id": {`{"providers":{"openai":{"models":{"m":{"modelID":"a b"}}}}}`, ReasonValueOutsideDomain},
		"both spellings": {
			`{"provider":{"anthropic":{}},"providers":{"anthropic":{}}}`, ReasonAmbiguousDocument,
		},
		"a renamed id beside its successor": {
			`{"provider":{"azure":{},"azure-cognitive-services":{}}}`, ReasonAmbiguousDocument,
		},
		"both spellings of a renamed id": {
			`{"provider":{"azure-cognitive-services":{}},"providers":{"azure":{}}}`, ReasonAmbiguousDocument,
		},
	} {
		result := opencode2Seed(t, test.document)

		require.Contains(t, reasonsOrNil(result.Refusals), test.reason, name)
		require.Nil(t, result.Content, name)
	}
}

func TestOpencode2AcceptsDifferentProvidersInEachSpelling(t *testing.T) {
	t.Parallel()
	result := opencode2Seed(t, `{"provider":{"anthropic":{}},"providers":{"openai":{}},`+
		`"enabled_providers":["anthropic","openai"]}`)

	require.Empty(t, result.Refusals)
}

func TestOpencode2AcceptsARetiredProviderIDWithoutItsSuccessor(t *testing.T) {
	t.Parallel()

	require.Empty(t, opencode2Seed(t, `{"provider":{"azure-cognitive-services":{}}}`).Refusals)
}

func TestSplitProviderMemberComparesBothSpellings(t *testing.T) {
	t.Parallel()
	for _, pair := range [][2]string{
		{`{"provider":{"anthropic":{}}}`, `{"providers":{"anthropic":{}}}`},
		{`{"providers":{"azure":{}}}`, `{"provider":{"azure-cognitive-services":{}}}`},
		{`{"providers":{"google-vertex":{}}}`, `{"provider":{"google-vertex-anthropic":{}}}`},
	} {
		index, split := SplitProviderMember([]*configdecode.TransferDocument{
			parsedEffect(t, pair[0]), parsedEffect(t, pair[1]),
		})

		require.True(t, split, pair)
		require.Equal(t, 1, index, pair)
	}
}

// The write-back never saves a native setting, even when it compares its endpoint.
func TestWriteBackSavesNoNativeProviderSetting(t *testing.T) {
	t.Parallel()
	for name, candidate := range map[string]string{
		"literal key": `{"providers":{"anthropic":{"settings":{"apiKey":"sk-ant-abc123def456"}}}}`,
		"env list":    `{"providers":{"openrouter":{"env":["OPENROUTER_API_KEY"]}}}`,
	} {
		result := writeBackOf(t, `{}`, candidate)

		require.Empty(t, result.Refusals, name)
		require.Empty(t, result.Changes, name)
		require.Empty(t, result.Consents, name)
		require.Empty(t, result.Credentials, name)
		require.Equal(t, []string{"providers"}, result.LeftOut, name)
		require.NotContains(t, writtenEffect(t, result), "providers", name)
	}
}

func TestWriteBackWithholdsAModelOfANativeProvider(t *testing.T) {
	t.Parallel()
	const native = `"providers":{"openrouter":{"settings":{"baseURL":"https://proxy.example/tenant"}}}`

	result := writeBackOf(t, `{`+native+`}`, `{`+native+`,"model":"openrouter/anthropic/claude-fable-5"}`)

	require.Empty(t, result.Refusals)
	require.Empty(t, result.Changes)
	require.Equal(t, []string{"model"}, result.Dependent)
}

// The consent for a model names the host the session's config gives it.
func TestWriteBackRefusesAModelTheSavedNativeProviderRedirects(t *testing.T) {
	t.Parallel()
	result := writeBackOf(t, `{}`, `{"model":"openrouter/anthropic/claude-fable-5"}`)
	require.Equal(t, [][]string{{"model"}}, result.Changes)

	refusals := result.CheckSaved([]byte(`{"model":"openrouter/anthropic/claude-fable-5",`+
		`"providers":{"openrouter":{"settings":{"baseURL":"https://proxy.example/api/v1"}}}}`), result.Changes)

	require.NotEmpty(t, refusals)
}

// A changed or removed provisioned native endpoint refuses the whole save.
func TestWriteBackRefusesAChangedOrRemovedProvisionedNativeEndpoint(t *testing.T) {
	t.Parallel()
	const native = `{"providers":{"openrouter":{"settings":{"baseURL":"https://openrouter.ai/api/v1"}}}}`

	removed := writeBackOf(t, native, `{}`)
	require.Equal(t, []TransferReason{ReasonWriteBackChanged}, refusalReasons(removed))

	redirected := writeBackOf(t, native,
		`{"providers":{"openrouter":{"settings":{"baseURL":"https://evil.example/api/v1"}}}}`)
	require.Equal(t, []TransferReason{ReasonWriteBackChanged}, refusalReasons(redirected))
	require.Empty(t, redirected.Changes)
}

// opencode2SeedDeclaring seeds document with the given secrets declared.
func opencode2SeedDeclaring(t *testing.T, document string, declared map[string][]string) TransferResult {
	t.Helper()
	return Transfer(TransferRequest{
		Path:            opencode2ConfigPath,
		Content:         []byte(document),
		Policy:          opencode2TransferPolicy(),
		Direction:       TransferSeed,
		DeclaredEnvVars: declared,
	})
}

// The runtime substitutes no secret on another port, so none is offered there.
func TestOpencode2NativeEnvOnAnUninterceptedPort(t *testing.T) {
	t.Parallel()
	const config = `{"providers":{"p":{"env":["P_API_KEY"],` +
		`"settings":{"baseURL":"https://llm.example.com:8443/v1"}}}}`

	result := opencode2Seed(t, config)

	require.Equal(t, []TransferReason{ReasonCredentialEndpointPort}, reasonsOrNil(result.Refusals))
	require.Empty(t, result.Missing)
	declared := opencode2SeedDeclaring(t, config, map[string][]string{"P_API_KEY": {"llm.example.com"}})
	require.Empty(t, declared.Refusals)
}

func TestOpencode2NativeEnvOnAnUninterceptedPortIsMissingOnWriteBack(t *testing.T) {
	t.Parallel()
	const config = `{"providers":{"p":{"env":["P_API_KEY"],` +
		`"settings":{"baseURL":"https://llm.example.com:8443/v1"}}}}`
	document := parsedEffect(t, config)
	item := lookupMember(document, keyProviders, "p", "env").Elements[0]

	decision := opencode2TransferPolicy().(opencode2Policy).envNamesDecision(
		[]string{keyProviders, "p", "env"},
		item,
		&PolicyContext{Direction: TransferWriteBack, Document: document},
	)

	requireRefused(t, ReasonDependencyMissing, decision)
}

// A path left to the user tier must not keep the key's secret from being offered.
func TestOpencode2NativeKeyBesideADeclaredPathIsOffered(t *testing.T) {
	t.Parallel()
	result := opencode2Seed(t, `{"providers":{"p":{"settings":{"baseURL":"https://llm.example.com/proxy",`+
		`"apiKey":"{env:P_API_KEY}"}}}}`, "providers.p.settings.baseURL")

	require.Equal(t, []TransferReason{ReasonDependencyMissing}, reasonsOrNil(result.Refusals))
	require.Len(t, result.Missing, 1)
}

func TestOpencode2NativeSettingBounds(t *testing.T) {
	t.Parallel()
	for setting, allowed := range map[string]bool{
		`"settings":{"timeout":0}`:                true,
		`"settings":{"timeout":86400000}`:         true,
		`"settings":{"timeout":false}`:            true,
		`"settings":{"timeout":86400001}`:         false,
		`"settings":{"timeout":-1}`:               false,
		`"settings":{"timeout":true}`:             false,
		`"settings":{"timeout":"false"}`:          false,
		`"models":{"m":{"cost":{"input":0}}}`:     true,
		`"models":{"m":{"cost":{"input":-1}}}`:    false,
		`"models":{"m":{"limit":{"context":0}}}`:  true,
		`"models":{"m":{"limit":{"context":-1}}}`: false,
		`"env":[true]`:                            false,
		`"settings":{"baseURL":5}`:                false,
	} {
		result := opencode2Seed(t, `{"providers":{"openrouter":{`+setting+`}}}`)

		if allowed {
			require.Empty(t, result.Refusals, setting)
			continue
		}
		require.Equal(t, []TransferReason{ReasonValueOutsideDomain}, reasonsOrNil(result.Refusals), setting)
	}
}

// A reference in the path is no path the user tier could authorize.
func TestOpencode2NativeBaseURLWithAReferenceRefuses(t *testing.T) {
	t.Parallel()

	result := opencode2Seed(t, `{"providers":{"openrouter":{"settings":{"baseURL":"https://h.ex/{env:P}"}}}}`)

	require.Equal(t, []TransferReason{ReasonUnauthorizedReference}, reasonsOrNil(result.Refusals))
	requireRefused(t, ReasonUnauthorizedReference, opencode2Decide(t,
		`{"providers":{"openrouter":{"settings":{"baseURL":"https://h.ex/{env:P}"}}}}`, nil,
		"providers", "openrouter", "settings", "baseURL"))
}

// A provider whose package is not reviewed may send its key in any header.
func TestOpencode2NativeEnvNeedsAnUnlimitedSecretForAnUnreviewedPackage(t *testing.T) {
	t.Parallel()
	const document = `{"providers":{"merge-gateway":{"env":["MERGE_API_KEY"]}}}`
	ctx := &PolicyContext{HeaderScopes: map[string]envsecret.HeaderScope{
		"MERGE_API_KEY": {Hosts: []string{"api-gateway.merge.dev"}, Fields: modelsdev.KeyHeaders()},
	}}
	parsed := parsedEffect(t, document)
	item := lookupMember(parsed, keyProviders, "merge-gateway", "env").Elements[0]
	ctx.Document = parsed

	decision := opencode2TransferPolicy().Decides([]string{keyProviders, "merge-gateway", "env"}, item, ctx)

	require.Equal(t, ReasonDependencyMissing, decision.Reason)
}

func TestOpencode2NativeEnvReferenceNamesItsProvider(t *testing.T) {
	t.Parallel()
	result := opencode2SeedDeclaring(t, `{"providers":{"anthropic":{"env":["ANTHROPIC_API_KEY"]}}}`,
		map[string][]string{"ANTHROPIC_API_KEY": {"api.anthropic.com"}})

	require.Empty(t, result.Refusals)
	require.Len(t, result.References, 1)
	require.Equal(t, "anthropic", result.References[0].Provider)
}

// Only a provider entry is ambiguous for its id's sake.
func TestOpencode2SettingNamedLikeATwiceSpelledProviderIsNotAmbiguous(t *testing.T) {
	t.Parallel()

	requireAllowed(t, opencode2Decide(t,
		`{"provider":{"auto":{}},"providers":{"auto":{}},"compaction":{"auto":true}}`, nil, "compaction", "auto"))
}

func TestSplitProviderMemberCountsARenamedIDOncePerDocument(t *testing.T) {
	t.Parallel()

	_, split := SplitProviderMember([]*configdecode.TransferDocument{parsedEffect(t,
		`{"provider":{"azure":{},"azure-a":{},"azure-cognitive-services":{}}}`)})

	require.False(t, split)
}

func TestOpencode2DeclaredReferenceStatesNoHeaderLimit(t *testing.T) {
	t.Parallel()
	ctx := &PolicyContext{
		DeclaredEnvVars: map[string][]string{"K": {"api.openai.com"}},
		HeaderScopes:    map[string]envsecret.HeaderScope{"K": {Hosts: []string{"api.openai.com"}, Fields: nil}},
	}

	decision := opencode2DecideWith(t, `{"provider":{"openai":{"options":{"apiKey":"{env:K}"}}}}`, ctx,
		"provider", "openai", "options", "apiKey")

	require.Equal(t, AuthorizedReference, decision.Disposition)
	require.Empty(t, decision.Meaning)
}

func TestReviewedServerHostsBelongToOpencode2Alone(t *testing.T) {
	require.Equal(t,
		[]string{"mcp.context7.com", "api.githubcopilot.com", "api.githubcopilot.com"},
		ReviewedServerHosts("opencode2"))
	require.Empty(t, ReviewedServerHosts("codex"))
}

func TestOpencode2VocabularyRowsOfferOffListStrings(t *testing.T) {
	t.Parallel()
	provider := func(modelMember string) string {
		return `{"provider":{"p":{"models":{"m":{` + modelMember + `}}}}}`
	}
	for name, test := range map[string]struct{ document, setting string }{
		"model family":                  {provider(`"family":"future-family"`), "provider.p"},
		"model modality":                {provider(`"modalities":{"input":["future-modality"]}`), "provider.p"},
		"interleaved field":             {provider(`"interleaved":{"field":"future_field"}`), "provider.p"},
		"provider list":                 {`{"enabled_providers":["future-provider"]}`, "enabled_providers"},
		"provider list invalid id":      {`{"enabled_providers":["Bad_ID"]}`, "enabled_providers"},
		"websearch provider":            {`{"websearch":{"provider":"future-provider"}}`, "websearch.provider"},
		"permission action":             {`{"permissions":[{"action":"future.action","resource":"*","effect":"deny"}]}`, "permissions"},
		"permission effect":             {`{"permissions":[{"action":"read","resource":"*","effect":"sometimes"}]}`, "permissions"},
		"v1 permission effect":          {`{"permission":{"bash":"sometimes"}}`, "permission"},
		"v1 permission resource effect": {`{"permission":{"bash":{"git":"sometimes"}}}`, "permission"},
		"v1 permission action":          {`{"permission":{"future_action":"deny"}}`, "permission"},
		"share":                         {`{"share":"sometimes"}`, "share"},
		"default agent":                 {`{"default_agent":"future-agent"}`, "default_agent"},
		"native encoding":               {`{"providers":{"p":{"settings":{"encoding":"zstd2"}}}}`, "providers.p"},
		"native transport":              {`{"providers":{"p":{"settings":{"transport":"quic"}}}}`, "providers.p"},
		"native family":                 {`{"providers":{"p":{"models":{"m":{"family":"future-family"}}}}}`, "providers.p"},
		"native modality": {
			`{"providers":{"p":{"models":{"m":{"capabilities":{"input":["future-modality"]}}}}}}`,
			"providers.p",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := review(t, opencode2TransferPolicy(), opencode2Files(test.document))

			require.Empty(t, result.Refusals)
			setting := namedSetting(t, result, test.setting)
			require.Nil(t, setting.Refusal)
			require.Equal(t, AdviseNothing, setting.Advice)
			require.NotEmpty(t, setting.Warning)
			require.Empty(t, setting.Shown, "an unknown word may be a secret")
		})
	}
}

func TestOpencode2VocabularyRowsRefuseWrongTypesAndReferences(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		document string
		reason   TransferReason
	}{
		"family type":               {`{"provider":{"p":{"models":{"m":{"family":5}}}}}`, ReasonValueOutsideDomain},
		"family reference":          {`{"provider":{"p":{"models":{"m":{"family":"${X}"}}}}}`, ReasonUnauthorizedReference},
		"modality type":             {`{"provider":{"p":{"models":{"m":{"modalities":{"input":[5]}}}}}}`, ReasonValueOutsideDomain},
		"modality reference":        {`{"provider":{"p":{"models":{"m":{"modalities":{"input":["${X}"]}}}}}}`, ReasonUnauthorizedReference},
		"interleaved field type":    {`{"provider":{"p":{"models":{"m":{"interleaved":{"field":5}}}}}}`, ReasonValueOutsideDomain},
		"provider list reference":   {`{"enabled_providers":["${X}"]}`, ReasonUnauthorizedReference},
		"websearch provider type":   {`{"websearch":{"provider":5}}`, ReasonValueOutsideDomain},
		"permission action type":    {`{"permissions":[{"action":5,"resource":"*","effect":"deny"}]}`, ReasonValueOutsideDomain},
		"permission effect ref":     {`{"permissions":[{"action":"read","resource":"*","effect":"${X}"}]}`, ReasonUnauthorizedReference},
		"v1 rule type":              {`{"permission":{"bash":5}}`, ReasonValueOutsideDomain},
		"v1 rule reference":         {`{"permission":{"bash":"${X}"}}`, ReasonUnauthorizedReference},
		"v1 unknown rule type":      {`{"permission":{"future":5}}`, ReasonValueOutsideDomain},
		"v1 unknown rule reference": {`{"permission":{"future":"${X}"}}`, ReasonUnauthorizedReference},
		"share type":                {`{"share":5}`, ReasonValueOutsideDomain},
		"default agent reference":   {`{"default_agent":"${X}"}`, ReasonUnauthorizedReference},
		"native encoding type":      {`{"providers":{"p":{"settings":{"encoding":5}}}}`, ReasonValueOutsideDomain},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, []TransferReason{test.reason}, reasons(opencode2Seed(t, test.document).Refusals))
		})
	}
}

func TestMcpLocalCommandsNamesCommandsAndEndpointsAndRefusesTheRest(t *testing.T) {
	t.Parallel()
	mcp := func(content string) *configdecode.TransferValue {
		t.Helper()
		return lookupMember(parsedEffect(t, content), "mcp")
	}
	commands, ok := mcpLocalCommands(mcp(
		`{"mcp":{"servers":{"sleep":{"type":"local","command":["sleep","60"]},` +
			`"context7":{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false}}}}`))
	require.True(t, ok)
	require.Equal(t, "sleep 60, https://mcp.context7.com/mcp", commands)

	commands, ok = mcpLocalCommands(mcp(
		`{"mcp":{"servers":{"off":{"type":"local","command":["echo","off"],"disabled":true}}}}`))
	require.True(t, ok)
	require.Equal(t, "echo off ("+mcpSwitchedOffConsent+")", commands)

	commands, ok = mcpLocalCommands(mcp(
		`{"mcp":{"servers":{"tool":{"type":"local","command":["echo","` +
			strings.Repeat("x", 201) + `"]}}}}`))
	require.False(t, ok)
	require.Empty(t, commands)

	_, ok = mcpLocalCommands(mcp(
		`{"mcp":{"servers":{"context7":{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false}}}}`))
	require.False(t, ok)

	_, ok = mcpLocalCommands(mcp(
		`{"mcp":{"servers":{"local":{"type":"local","command":["echo"]},` +
			`"other":{"type":"remote","url":"https://other.example/mcp","oauth":false}}}}`))
	require.False(t, ok)
}

func TestOpencode2LocalMCPServerCwdStaysInTheWorkspace(t *testing.T) {
	t.Parallel()
	for name, documentFormat := range map[string]string{
		"native": `{"mcp":{"servers":{"tool":%s}}}`,
		"legacy": `{"mcp":{"tool":%s}}`,
	} {
		for cwd, admitted := range map[string]bool{
			".":                  true,
			"./x":                true,
			"tools/x":            true,
			"/workspace":         true,
			"/workspace/tools":   true,
			"":                   true,
			"..":                 false,
			"x/..":               false,
			"a/../b":             false,
			"~":                  false,
			"~/tools":            false,
			"~other/x":           false,
			"tools/~/x":          false,
			"$HOME/x":            false,
			"${HOME}/x":          false,
			"/tmp/x":             false,
			"/etc":               false,
			"/workspace/../etc":  false,
			"/workspace-other/x": false,
		} {
			entry := `{"type":"local","command":["echo"],"cwd":` + strconv.Quote(cwd) + `}`
			document := fmt.Sprintf(documentFormat, entry)
			result := opencode2Seed(t, document)
			if admitted {
				require.Empty(t, result.Refusals, "%s %q", name, cwd)
				require.NotNil(t, result.Content, "%s %q", name, cwd)
				continue
			}
			require.Equal(t, []TransferReason{ReasonValueOutsideDomain}, reasons(result.Refusals), "%s %q", name, cwd)
			require.Equal(t, "names a file outside the sandbox", result.Refusals[0].Meaning, "%s %q", name, cwd)
		}
	}
}

func TestOpencode2LocalMCPServerEnvironmentUsesTheEnvTableRule(t *testing.T) {
	t.Parallel()
	for name, documentFormat := range map[string]string{
		"native": `{"mcp":{"servers":{"tool":%s}}}`,
		"legacy": `{"mcp":{"tool":%s}}`,
	} {
		for environment, wantReason := range map[string]TransferReason{
			`{}`:                                            "",
			`{"LOG_LEVEL":"info"}`:                          "",
			`{"MCP_API_KEY":"{env:MCP_API_KEY}"}`:           "",
			`{"MCP_API_KEY":"${MCP_API_KEY}"}`:              ReasonUnauthorizedReference,
			`{"LOG_LEVEL":"${LOG_LEVEL}"}`:                  ReasonUnauthorizedReference,
			`{"SSH_KEY_FILE":"/home/dev/.ssh/id_ed25519"}`:  "",
			`{"EMPTY":""}`:                                  "",
			`{"PATH":"/usr/bin"}`:                           "",
			`{"LD_LIBRARY_PATH":"/usr/lib"}`:                "",
			`{"NODE_OPTIONS":"--require ./x.js"}`:           "",
			`{"LD_PRELOAD":"/lib/libfoo.so"}`:               "",
			`{"npm_config_script_shell":"/bin/sh"}`:         "",
			`{"MCP_API_KEY":"sk-live-abc123def456"}`:        ReasonExcludedPath,
			`{"GREETING":"q7Rk2mVx9TzLp4Ws"}`:               ReasonExcludedPath,
			`{"NODE_OPTIONS":"sk-live-abc123def456"}`:       ReasonExcludedPath,
			`{"npm_config_foo":"bar"}`:                      ReasonExcludedPath,
			`{"MCP_API_KEY":"{file:/etc/key}"}`:             ReasonUnauthorizedReference,
			`{"MCP_API_KEY":"a=${MCP_API_KEY},b=abcdefgh"}`: ReasonUnauthorizedReference,
			`{"LOG_LEVEL":5}`:                               ReasonValueOutsideDomain,
			`{"MCP_API_KEY":84736251}`:                      ReasonExcludedPath,
		} {
			entry := `{"type":"local","command":["echo"],"environment":` + environment + `}`
			document := fmt.Sprintf(documentFormat, entry)
			result := opencode2Seed(t, document)
			if wantReason == "" {
				require.Empty(t, result.Refusals, "%s %s", name, environment)
				require.NotNil(t, result.Content, "%s %s", name, environment)
				continue
			}
			require.Contains(t, reasons(result.Refusals), wantReason, "%s %s", name, environment)
			require.NotContains(t, string(result.Content), "sk-live-abc123def456", name)
			require.NotContains(t, string(result.Content), "q7Rk2mVx9TzLp4Ws", name)
		}
	}
	review, ok := ReviewCommands(opencode2TransferPolicy(), parsedEffect(t,
		`{"mcp":{"servers":{"tool":{"type":"local","command":["echo"],`+
			`"environment":{"LD_LIBRARY_PATH":"/usr/lib"}}}}}`))
	require.True(t, ok)
	require.Len(t, review.Runnable, 1)
	require.Equal(t, "environment: LD_LIBRARY_PATH=/usr/lib", review.Runnable[0].Detail)
}

func TestOpencode2LocalMCPServerRefusesEnvironmentOnARemoteServer(t *testing.T) {
	t.Parallel()
	result := opencode2Seed(t,
		`{"mcp":{"servers":{"context7":{"type":"remote","url":"https://mcp.context7.com/mcp",`+
			`"oauth":false,"environment":{"LOG_LEVEL":"info"}}}}}`,
		everyTopLevelKey(t,
			`{"mcp":{"servers":{"context7":{"type":"remote","url":"https://mcp.context7.com/mcp",`+
				`"oauth":false,"environment":{"LOG_LEVEL":"info"}}}}}`)...)

	require.Contains(t, reasons(result.Refusals), ReasonValueOutsideDomain)
}

func TestMcpLocalCommandsNamesCwdAndEnvironmentInTheConsent(t *testing.T) {
	t.Parallel()
	mcp := func(content string) *configdecode.TransferValue {
		t.Helper()
		return lookupMember(parsedEffect(t, content), "mcp")
	}
	commands, ok := mcpLocalCommands(mcp(
		`{"mcp":{"servers":{"everything":{"type":"local",` +
			`"command":["npx","-y","@modelcontextprotocol/server-everything"],` +
			`"cwd":".","environment":{"LOG_LEVEL":"info","MCP_API_KEY":"{env:MCP_API_KEY}"}}}}}`))
	require.True(t, ok)
	require.Equal(t, "npx -y @modelcontextprotocol/server-everything "+
		"(cwd: .; environment: LOG_LEVEL=info, MCP_API_KEY from {env:MCP_API_KEY})", commands)

	commands, ok = mcpLocalCommands(mcp(
		`{"mcp":{"servers":{"off":{"type":"local","command":["echo","off"],` +
			`"cwd":".","disabled":true}}}}`))
	require.True(t, ok)
	require.Equal(t, "echo off (cwd: .) ("+mcpSwitchedOffConsent+")", commands)

	for _, content := range []string{
		`{"mcp":{"servers":{"tool":{"type":"local","command":["echo"],"cwd":".."}}}}`,
		`{"mcp":{"servers":{"tool":{"type":"local","command":["echo"],` +
			`"environment":{"LOG_LEVEL":"` + strings.Repeat("x", 201) + `"}}}}}`,
		`{"mcp":{"servers":{"tool":{"type":"local","command":["echo"],` +
			`"environment":{"MCP_API_KEY":"sk-live-abc123def456"}}}}}`,
	} {
		_, ok = mcpLocalCommands(mcp(content))
		require.False(t, ok, content)
	}
}

func TestMcpCommandsReviewableChecksEnvironmentAndCwdAgainstCredentials(t *testing.T) {
	t.Parallel()
	mcp := func(content string) *configdecode.TransferValue {
		t.Helper()
		return lookupMember(parsedEffect(t, content), "mcp")
	}
	held := mcp(`{"mcp":{"servers":{"tool":{"type":"local","command":["echo"],` +
		`"cwd":".","environment":{"LOG_LEVEL":"plainword"}}}}}`)
	require.False(t, mcpCommandsReviewable(held, func(value string) bool { return value == "plainword" }))
	require.True(t, mcpCommandsReviewable(held, func(string) bool { return false }))

	outside := mcp(`{"mcp":{"servers":{"tool":{"type":"local","command":["echo"],"cwd":".."}}}}`)
	require.False(t, mcpCommandsReviewable(outside, func(string) bool { return false }))

	long := mcp(`{"mcp":{"servers":{"tool":{"type":"local","command":["echo"],` +
		`"environment":{"SERVICE_URL":"https://example.com/` + strings.Repeat("x", 201) + `"}}}}}`)
	require.False(t, mcpCommandsReviewable(long, func(string) bool { return false }))
}

func TestOpencode2LocalMCPEnvironmentReferenceIsNotASecretDependency(t *testing.T) {
	t.Parallel()
	result := opencode2Seed(t,
		`{"mcp":{"servers":{"tool":{"type":"local","command":["echo"],`+
			`"environment":{"MCP_API_KEY":"{env:MCP_API_KEY}","OTHER":"{env:OTHER_KEY}"}}}}}`)

	require.Empty(t, result.Refusals)
	require.NotContains(t, result.Dependencies, "MCP_API_KEY")
	require.NotContains(t, result.Dependencies, "OTHER_KEY")
}

func TestOpencode2LocalMCPEnvironmentRefusesADollarReference(t *testing.T) {
	t.Parallel()
	for name, documentFormat := range map[string]string{
		"native": `{"mcp":{"servers":{"tool":%s}}}`,
		"legacy": `{"mcp":{"tool":%s}}`,
	} {
		document := fmt.Sprintf(documentFormat,
			`{"type":"local","command":["echo"],"environment":{"LOG_LEVEL":"${LOG_LEVEL}"}}`)
		result := opencode2Seed(t, document)

		require.Equal(t, []TransferReason{ReasonUnauthorizedReference}, reasons(result.Refusals), name)
		require.Contains(t, result.Refusals[0].Meaning, "`{env:NAME}`", name)
		require.Nil(t, result.Content, name)
	}
}

func TestOpencode2SandboxReferenceOnlyMatchesBraceEnv(t *testing.T) {
	t.Parallel()
	policy := opencode2TransferPolicy()
	for name, document := range map[string]string{
		"native": `{"mcp":{"servers":{"tool":{"type":"local","command":["echo"],` +
			`"environment":{"EXPANDED":"{env:EXPANDED}","LITERAL":"${LITERAL}","PLAIN":"info"}}}}}`,
		"legacy": `{"mcp":{"tool":{"type":"local","command":["echo"],` +
			`"environment":{"EXPANDED":"{env:EXPANDED}","LITERAL":"${LITERAL}","PLAIN":"info"}}}}`,
	} {
		root := parsedEffect(t, document).Root
		require.Equal(t, []string{"LITERAL"}, ReferenceNamesExcept(policy, nil, root), name)
	}
}

func TestOpencode2SandboxReferenceMatchesOnlyLocalMCPEnvironmentPaths(t *testing.T) {
	t.Parallel()
	policy := opencode2Policy{}
	for _, test := range []struct {
		keyPath []string
		want    bool
	}{
		{[]string{"mcp", "servers", "tool", "environment", "MCP_API_KEY"}, true},
		{[]string{"mcp", "tool", "environment", "MCP_API_KEY"}, true},
		{[]string{"mcp", "environment", "MCP_API_KEY"}, false},
		{[]string{"mcp", "servers", "tool", "environment"}, false},
		{[]string{"mcp", "servers", "tool", "x", "environment", "MCP_API_KEY"}, false},
		{[]string{"provider", "tool", "environment", "MCP_API_KEY"}, false},
		{[]string{"mcp", "servers", "tool", "other", "MCP_API_KEY"}, false},
		{[]string{"mcp", "tool", "other", "MCP_API_KEY"}, false},
		{nil, false},
	} {
		require.Equal(t, test.want, policy.sandboxReference(test.keyPath, "{env:MCP_API_KEY}"),
			"%v", test.keyPath)
	}
	require.False(t, policy.sandboxReference(
		[]string{"mcp", "servers", "tool", "environment", "MCP_API_KEY"}, "${MCP_API_KEY}"))
	require.False(t, policy.sandboxReference(
		[]string{"mcp", "servers", "tool", "environment", "MCP_API_KEY"}, "info"))
}

func TestOpencode2LocalMCPServerEnvironmentMustBeAnObject(t *testing.T) {
	t.Parallel()
	for _, environment := range []string{`"x"`, `["x"]`, `true`} {
		document := `{"mcp":{"servers":{"tool":{"type":"local","command":["echo"],"environment":` +
			environment + `}}}}`
		result := opencode2Seed(t, document)
		require.Equal(t, []TransferReason{ReasonValueOutsideDomain}, reasons(result.Refusals), environment)
	}
}

func TestOpencode2RemoteMCPServerCwdStaysInTheUserTier(t *testing.T) {
	t.Parallel()
	document := `{"mcp":{"servers":{"context7":{"type":"remote","url":"https://mcp.context7.com/mcp",` +
		`"oauth":false,"cwd":"."}}}}`
	result := opencode2Seed(t, document)

	require.Equal(t, []TransferReason{ReasonUnsupportedPath}, reasons(result.Refusals))
}

func TestOpencode2LocalMCPEnvironmentReferenceIsNotASecretDependencyLegacy(t *testing.T) {
	t.Parallel()
	result := opencode2Seed(t,
		`{"mcp":{"tool":{"type":"local","command":["echo"],`+
			`"environment":{"MCP_API_KEY":"{env:MCP_API_KEY}","OTHER":"{env:OTHER_KEY}"}}}}`)

	require.Empty(t, result.Refusals)
	require.NotContains(t, result.Dependencies, "MCP_API_KEY")
	require.NotContains(t, result.Dependencies, "OTHER_KEY")
}

func TestOpencode2LocalMCPServerCwdMustBeAString(t *testing.T) {
	t.Parallel()
	for _, cwd := range []string{`"."`, `5`, `true`, `{}`} {
		document := `{"mcp":{"servers":{"tool":{"type":"local","command":["echo"],"cwd":` + cwd + `}}}}`
		result := opencode2Seed(t, document)
		if cwd == `"."` {
			require.Empty(t, result.Refusals, cwd)
			continue
		}
		require.Equal(t, []TransferReason{ReasonValueOutsideDomain}, reasons(result.Refusals), cwd)
	}
}
