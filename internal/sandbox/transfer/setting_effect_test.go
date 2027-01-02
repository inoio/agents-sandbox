package transfer

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
)

// policyTables are the row tables of every reviewed policy.
func policyTables() map[string]rowTable {
	return map[string]rowTable{
		claudeCodePolicyName: claudeCodeTable,
		codexPolicyName:      codexTable,
		opencode2PolicyName:  opencode2TransferPolicy().(opencode2Policy).table(),
		piPolicyName:         piTable,
	}
}

// refusingRows are the rows that decide a path only to refuse it or to leave it
// to the user tier. Every other row that decides must state an effect.
var refusingRows = map[string][]string{
	claudeCodePolicyName: {
		"env.ANTHROPIC_CUSTOM_HEADERS",
		"apiKeyHelper|awsAuthRefresh|awsCredentialExport|gcpAuthRefresh|otelHeadersHelper|" +
			"customHeadersHelper|proxyAuthHelper",
		"mcpServers",
		"mcpServers.*.headersHelper",
		"extraKnownMarketplaces|additionalMarketplaces.*.source.headersHelper",
		"extraKnownMarketplaces|additionalMarketplaces.*.source.plugins.headersHelper",
	},
	codexPolicyName: {
		"profile",
		"model_providers.*.http_headers|env_http_headers|query_params|auth|aws|gateway_oauth|credential_file",
		"openai_base_url|chatgpt_base_url",
		"profiles.*.openai_base_url|chatgpt_base_url",
		"mcp_servers.*.headers_helper|http_headers_helper",
		"mcp_servers.*.http_headers|env_http_headers|env",
		"otel.headers_helper|http_headers_helper",
		"profiles.*.mcp_servers.*.headers_helper|http_headers_helper",
		"profiles.*.otel.headers_helper|http_headers_helper",
		"profiles.*.model_providers.*.auth",
	},
	opencode2PolicyName: {
		"provider.*.options.headers",
		"provider.*.options.*",
		"provider.*.identity",
		"provider.*.models.*.headers",
		"provider.*.models.*.options.*",
		"permissions",
		"permission",
		"providers.*.settings.*",
		"providers.*.models.*.settings.*",
		"providers.*.identity",
		"mcp.servers.*.identity",
		"mcp.*.identity",
	},
	piPolicyName: {
		"packages",
		"httpProxy",
		"apiKeys",
		"sessionDir",
		"externalEditor",
		"shellPath",
		"shellCommandPrefix",
		"npmCommand|selfUpdateCommand",
		"prompts",
		"themes",
		"providers.*.compat",
		"providers.*.oauth",
		"providers.*.imageModelOverrides|classifierModelOverrides",
		"providers.*.models.baseUrl",
		"providers.*.models.compat",
		"providers.*.models.samplingParams|samplingParamsByThinkingLevel",
		"providers.*.models.cost.tiers",
		"providers.*.modelOverrides.*.compat",
		"providers.*.modelOverrides.*.samplingParams|samplingParamsByThinkingLevel",
		"providers.*.modelOverrides.*.baseUrl",
		"providers.*.modelOverrides.*.cost.tiers",
		"mcpServers.*.oauth.clientSecret",
		"mcpServers.*.oauth.authServerMetadataUrl",
		"mcpServers.*.auth.provider",
		"mcpServers.*.command",
		"mcpServers.*.args",
		"mcpServers.*.cwd",
		"mcpServers.*.env",
	},
}

func spelledPath(candidate policyRow) string {
	spelled := make([]string, 0, len(candidate.path))
	for _, step := range candidate.path {
		if step.names == nil {
			spelled = append(spelled, "*")
			continue
		}
		spelled = append(spelled, strings.Join(step.names, "|"))
	}
	return strings.Join(spelled, ".")
}

func TestEveryRowThatAdmitsAValueStatesItsEffect(t *testing.T) {
	t.Parallel()
	for name, table := range policyTables() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var without []string
			for _, candidate := range table.rows {
				if candidate.decide != nil && candidate.effect == nil {
					without = append(without, spelledPath(candidate))
				}
			}

			require.ElementsMatch(t, refusingRows[name], without)
		})
	}
}

func TestARowWithoutAnEffectAdmitsNothing(t *testing.T) {
	t.Parallel()
	empty := &configdecode.TransferDocument{Root: &configdecode.TransferValue{Kind: configdecode.TransferObject}}
	for name, table := range policyTables() {
		for _, candidate := range table.rows {
			if candidate.decide == nil || candidate.effect != nil {
				continue
			}
			keyPath := make([]string, 0, len(candidate.path))
			for _, step := range candidate.path {
				keyPath = append(keyPath, append(slices.Clone(step.names), "x")[0])
			}
			for _, node := range []*configdecode.TransferValue{
				{Kind: configdecode.TransferObject},
				{Kind: configdecode.TransferArray},
				{Kind: configdecode.TransferString, Scalar: "allow"},
				{Kind: configdecode.TransferBool, Scalar: jsonFalse},
				{Kind: configdecode.TransferBool, Scalar: jsonTrue},
				{Kind: configdecode.TransferNumber, Scalar: "1"},
			} {
				decision := candidate.decide(table.receiver, keyPath, node, &PolicyContext{Document: empty})

				require.Contains(t, []Disposition{Refuse, Unreviewed}, decision.Disposition, "%s %s", name, keyPath)
			}
		}
	}
}

// settingEffectAt is the effect the policy's table gives the value at keyPath.
func settingEffectAt(t *testing.T, policy, content string, keyPath ...string) settingEffect {
	t.Helper()
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(content), 1<<20)
	require.NoError(t, err)
	node := lookupMember(document, keyPath...)
	require.NotNil(t, node, keyPath)
	return policyTables()[policy].effectOf(keyPath, node, document)
}

func TestSettingsStateTheirEffectAndRecommendation(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		policy    string
		content   string
		keyPath   []string
		effect    EffectKind
		recommend ImportAdvice
	}{
		"claude model": {
			claudeCodePolicyName, `{"model":"opus"}`, []string{"model"}, EffectHarmless, AdviseTakeOver,
		},
		"claude allow rules": {
			claudeCodePolicyName, `{"permissions":{"allow":["Bash(ls)"]}}`,
			[]string{"permissions", "allow"},
			EffectLoosens, AdviseTakeOver,
		},
		"claude ask rules": {
			claudeCodePolicyName, `{"permissions":{"ask":["Bash(ls)"]}}`,
			[]string{"permissions", "ask"},
			EffectRestricts, AdviseTakeOver,
		},
		"claude deny rules": {
			claudeCodePolicyName, `{"permissions":{"deny":["Bash(ls)"]}}`,
			[]string{"permissions", "deny"},
			EffectRestricts, AdviseTakeOver,
		},
		"claude credential": {
			claudeCodePolicyName, `{"env":{"ANTHROPIC_API_KEY":"x"}}`,
			[]string{"env", "ANTHROPIC_API_KEY"},
			EffectHarmless, AdviseTakeOver,
		},
		"claude status line": {
			claudeCodePolicyName, `{"statusLine":{"type":"command"}}`,
			[]string{"statusLine"},
			EffectRunsProgram, AdviseLeaveOut,
		},
		"claude hooks": {
			claudeCodePolicyName, `{"hooks":{}}`, []string{"hooks"}, EffectRunsProgram, AdviseLeaveOut,
		},
		"claude MCP server": {
			claudeCodePolicyName, `{"mcpServers":{"docs":{}}}`,
			[]string{"mcpServers", "docs"},
			EffectUndecided, AdviseNothing,
		},
		"claude unknown setting": {
			claudeCodePolicyName, `{"fooPolicy":{}}`, []string{"fooPolicy"}, EffectUndecided, AdviseNothing,
		},
		"claude credential helper": {
			claudeCodePolicyName, `{"apiKeyHelper":"x"}`, []string{"apiKeyHelper"}, EffectUndecided, AdviseNothing,
		},
		"claude process wrapper": {
			claudeCodePolicyName, `{"processWrapper":"/opt/corp/launcher"}`,
			[]string{"processWrapper"},
			EffectRunsProgram, AdviseLeaveOut,
		},
		"claude fast mode": {
			claudeCodePolicyName, `{"fastMode":true}`, []string{"fastMode"}, EffectHarmless, AdviseTakeOver,
		},
		"claude notification channel": {
			claudeCodePolicyName, `{"preferredNotifChannel":"terminal_bell"}`,
			[]string{"preferredNotifChannel"},
			EffectHarmless, AdviseTakeOver,
		},
		"codex notify": {
			codexPolicyName, `{"notify":["x"]}`, []string{"notify"}, EffectRunsProgram, AdviseLeaveOut,
		},
		"codex plugins": {
			codexPolicyName, `{"plugins":{}}`, []string{"plugins"}, EffectRunsProgram, AdviseLeaveOut,
		},
		"codex marketplaces": {
			codexPolicyName, `{"marketplaces":{}}`, []string{"marketplaces"}, EffectRunsProgram, AdviseLeaveOut,
		},
		"codex telemetry": {
			codexPolicyName, `{"otel":{}}`, []string{"otel"}, EffectUndecided, AdviseNothing,
		},
		"codex reviewed MCP server": {
			codexPolicyName,
			`{"mcp_servers":{"remote":{"url":"https://mcp.example.com/mcp","bearer_token_env_var":"MCP_TOKEN"}}}`,
			[]string{"mcp_servers", "remote"},
			EffectLoosens, AdviseTakeOver,
		},
		"codex command MCP server": {
			codexPolicyName, `{"mcp_servers":{"docs":{"command":"docs"}}}`,
			[]string{"mcp_servers", "docs"},
			EffectRunsProgram, AdviseLeaveOut,
		},
		"codex granular approvals": {
			codexPolicyName, `{"approval_policy":{"granular":{}}}`,
			[]string{"approval_policy"},
			EffectUndecided, AdviseNothing,
		},
		"codex unknown web search mode": {
			codexPolicyName, `{"web_search":"someday"}`, []string{"web_search"}, EffectUndecided, AdviseNothing,
		},
		"codex unknown sandbox mode": {
			codexPolicyName, `{"sandbox_mode":"someday"}`, []string{"sandbox_mode"}, EffectUndecided, AdviseNothing,
		},
		"codex built-in model provider": {
			codexPolicyName, `{"model_provider":"openai"}`,
			[]string{"model_provider"},
			EffectHarmless, AdviseTakeOver,
		},
		"codex configured model provider": {
			codexPolicyName, `{"model_provider":"corp","model_providers":{"corp":{}}}`,
			[]string{"model_provider"},
			EffectHarmless, AdviseTakeOver,
		},
		"codex without its shell tool": {
			codexPolicyName, `{"features":{"shell_tool":false}}`,
			[]string{"features", "shell_tool"},
			EffectRestricts, AdviseTakeOver,
		},
		"codex with its shell tool": {
			codexPolicyName, `{"features":{"shell_tool":true}}`,
			[]string{"features", "shell_tool"},
			EffectHarmless, AdviseTakeOver,
		},
		"codex other feature": {
			codexPolicyName, `{"features":{"goals":false}}`,
			[]string{"features", "goals"},
			EffectHarmless, AdviseTakeOver,
		},
		"codex unknown feature": {
			codexPolicyName, `{"features":{"hooks":true}}`,
			[]string{"features", "hooks"},
			EffectUndecided, AdviseNothing,
		},
		"opencode2 formatters on": {
			opencode2PolicyName, `{"formatter":true}`, []string{"formatter"}, EffectRunsProgram, AdviseLeaveOut,
		},
		"opencode2 formatters off": {
			opencode2PolicyName, `{"formatter":false}`, []string{"formatter"}, EffectRestricts, AdviseTakeOver,
		},
		"opencode2 formatter table": {
			opencode2PolicyName, `{"formatter":{"x":{}}}`, []string{"formatter"}, EffectUndecided, AdviseNothing,
		},
		"opencode2 automations on": {
			opencode2PolicyName, `{"automations":true}`, []string{"automations"}, EffectRunsProgram, AdviseLeaveOut,
		},
		"opencode2 automations off": {
			opencode2PolicyName, `{"automations":false}`, []string{"automations"}, EffectRestricts, AdviseTakeOver,
		},
		"opencode2 language servers": {
			opencode2PolicyName, `{"lsp":true}`, []string{"lsp"}, EffectHarmless, AdviseTakeOver,
		},
		"opencode2 language server table": {
			opencode2PolicyName, `{"lsp":{"x":{}}}`, []string{"lsp"}, EffectUndecided, AdviseNothing,
		},
		"opencode2 plugin": {
			opencode2PolicyName, `{"plugin":["x"]}`, []string{"plugin"}, EffectRunsProgram, AdviseLeaveOut,
		},
		"opencode2 plan agent": {
			opencode2PolicyName, `{"default_agent":"plan"}`,
			[]string{"default_agent"},
			EffectRestricts, AdviseTakeOver,
		},
		"opencode2 build agent": {
			opencode2PolicyName, `{"default_agent":"build"}`,
			[]string{"default_agent"},
			EffectHarmless, AdviseTakeOver,
		},
		"opencode2 web search off": {
			opencode2PolicyName, `{"websearch":{"provider":false}}`,
			[]string{"websearch", "provider"},
			EffectRestricts, AdviseTakeOver,
		},
		"opencode2 web search provider": {
			opencode2PolicyName, `{"websearch":{"provider":"random"}}`,
			[]string{"websearch", "provider"},
			EffectHarmless, AdviseTakeOver,
		},
		"opencode2 web search on boolean": {
			opencode2PolicyName, `{"websearch":{"provider":true}}`,
			[]string{"websearch", "provider"},
			EffectHarmless, AdviseTakeOver,
		},
		"opencode2 web search provider named false": {
			opencode2PolicyName, `{"provider":{"false":{}},"websearch":{"provider":"false"}}`,
			[]string{"websearch", "provider"},
			EffectHarmless, AdviseTakeOver,
		},
		"opencode2 known model family": {
			opencode2PolicyName, `{"provider":{"p":{"models":{"m":{"family":"gpt"}}}}}`,
			[]string{"provider", "p", "models", "m", "family"},
			EffectHarmless, AdviseTakeOver,
		},
		"opencode2 native known model family": {
			opencode2PolicyName, `{"providers":{"p":{"models":{"m":{"family":"gpt"}}}}}`,
			[]string{"providers", "p", "models", "m", "family"},
			EffectHarmless, AdviseTakeOver,
		},
		"opencode2 provider list invalid declared id": {
			opencode2PolicyName, `{"provider":{"Bad_ID":{}},"enabled_providers":["Bad_ID"]}`,
			[]string{"enabled_providers"},
			EffectUndecided, AdviseNothing,
		},
		"opencode2 command identity": {
			opencode2PolicyName,
			`{"identities":{"acme":{"type":"command","name":"Acme","command":["print-token"]}}}`,
			[]string{"identities", "acme"},
			EffectRunsProgram, AdviseLeaveOut,
		},
		"opencode2 command identity table": {
			opencode2PolicyName,
			`{"identities":{"acme":{"type":"command","name":"Acme","command":["print-token"]}}}`,
			[]string{"identities"},
			EffectRunsProgram, AdviseLeaveOut,
		},
		"opencode2 oidc identity": {
			opencode2PolicyName,
			`{"identities":{"acme":{"type":"oidc","name":"Acme","issuer":"https://id.example.com","client_id":"x"}}}`,
			[]string{"identities", "acme"},
			EffectUndecided, AdviseNothing,
		},
		"opencode2 oidc identity table": {
			opencode2PolicyName,
			`{"identities":{"acme":{"type":"oidc","name":"Acme","issuer":"https://id.example.com","client_id":"x"}}}`,
			[]string{"identities"},
			EffectUndecided, AdviseNothing,
		},
		"opencode2 provider list": {
			opencode2PolicyName, `{"enabled_providers":["openai"]}`,
			[]string{"enabled_providers"},
			EffectRestricts, AdviseTakeOver,
		},
		"opencode2 action with rules per resource": {
			opencode2PolicyName, `{"permission":{"bash":{"*":"ask"}}}`,
			[]string{"permission", "bash"},
			EffectHarmless, AdviseTakeOver,
		},
		"opencode2 permissions of an agent": {
			opencode2PolicyName, `{"agent":{"build":{"permission":{}}}}`,
			[]string{"agent", "build", "permission"},
			EffectUndecided, AdviseNothing,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := settingEffectAt(t, test.policy, test.content, test.keyPath...)

			require.Equal(t, test.effect, got.kind)
			require.Equal(t, test.recommend, got.recommendation())
			explained := test.effect != EffectHarmless && (test.effect != EffectUndecided || got.askAlways)
			require.Equal(t, explained, got.reason != "", "reason %q", got.reason)
		})
	}
}

func TestClaudeCodePermissionModesStateTheirEffect(t *testing.T) {
	t.Parallel()
	expected := map[string]struct {
		effect    EffectKind
		recommend ImportAdvice
	}{
		"default":           {EffectRestricts, AdviseTakeOver},
		"plan":              {EffectRestricts, AdviseTakeOver},
		"dontAsk":           {EffectRestricts, AdviseTakeOver},
		"acceptEdits":       {EffectLoosens, AdviseTakeOver},
		"auto":              {EffectLoosens, AdviseLeaveOut},
		"bypassPermissions": {EffectLoosens, AdviseLeaveOut},
		"someday":           {EffectUndecided, AdviseNothing},
	}
	for mode, want := range expected {
		got := settingEffectAt(
			t,
			claudeCodePolicyName,
			`{"permissions":{"defaultMode":"`+mode+`"}}`,
			"permissions",
			"defaultMode",
		)

		require.Equal(t, want.effect, got.kind, mode)
		require.Equal(t, want.recommend, got.recommendation(), mode)
		require.Equal(t, want.effect != EffectUndecided || got.askAlways, got.reason != "", mode)
	}
	for _, mode := range claudeDefaultModes {
		require.Contains(t, expected, mode, "an admitted mode states its effect")
	}
}

// wordNode is a string value carrying the scalar.
func wordNode(scalar string) *configdecode.TransferValue {
	return &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: scalar}
}

// v2RuleNode is a permissions rule object holding the members the caller names,
// so a rule the walk refuses in the shape is given to the effects directly.
func v2RuleNode(members ...configdecode.TransferMember) *configdecode.TransferValue {
	return &configdecode.TransferValue{Kind: configdecode.TransferObject, Members: members}
}

func TestOpencode2PermissionEffectsStateTheirEffect(t *testing.T) {
	t.Parallel()
	expected := map[string]EffectKind{"allow": EffectLoosens, "ask": EffectRestricts, "deny": EffectRestricts}
	table := policyTables()[opencode2PolicyName]
	empty := &configdecode.TransferDocument{Root: &configdecode.TransferValue{Kind: configdecode.TransferObject}}
	for _, value := range opencode2Effects {
		effectNode := wordNode(value)
		rule := v2RuleNode(
			configdecode.TransferMember{Key: keyAction, Value: wordNode("shell")},
			configdecode.TransferMember{Key: keyResource, Value: wordNode("*")},
			configdecode.TransferMember{Key: keyEffect, Value: effectNode},
		)
		for _, decided := range []struct {
			keyPath []string
			node    *configdecode.TransferValue
		}{
			{[]string{"permissions"}, rule},
			{[]string{"permission", "bash"}, effectNode},
			{[]string{"permission", "bash", "git *"}, effectNode},
		} {
			got := table.effectOf(decided.keyPath, decided.node, empty)

			require.Equal(t, expected[value], got.kind, "%s %s", decided.keyPath, value)
			require.Equal(t, AdviseTakeOver, got.recommendation(), "your own rules are taken over")
			require.NotEmpty(t, got.reason)
		}
	}
}

// The effects of rules the walk refuses stay neutral, so a refusal alone
// describes them: a rule without an action is harmless, and an effect missing
// from the walk's tree is undecided. Shapes the rules never give an effect
// stay harmless too.
func TestOpencode2RefusedRuleShapesKeepNeutralEffects(t *testing.T) {
	t.Parallel()
	table := policyTables()[opencode2PolicyName]
	empty := &configdecode.TransferDocument{Root: &configdecode.TransferValue{Kind: configdecode.TransferObject}}
	for name, test := range map[string]struct {
		node   *configdecode.TransferValue
		answer settingEffect
	}{
		"a rule without an action": {
			v2RuleNode(
				configdecode.TransferMember{Key: keyResource, Value: wordNode("*")},
				configdecode.TransferMember{Key: keyEffect, Value: wordNode(claudePermissionDeny)},
			),
			harmless,
		},
		"a rule whose action is no word": {
			v2RuleNode(
				configdecode.TransferMember{Key: keyAction, Value: &configdecode.TransferValue{Kind: configdecode.TransferObject}},
				configdecode.TransferMember{Key: keyEffect, Value: wordNode(claudePermissionAsk)},
			),
			harmless,
		},
		"a rule without an effect": {
			v2RuleNode(
				configdecode.TransferMember{Key: keyAction, Value: wordNode("shell")},
				configdecode.TransferMember{Key: keyResource, Value: wordNode("*")},
			),
			undecided,
		},
		"a rule whose effect is a reference": {
			v2RuleNode(
				configdecode.TransferMember{Key: keyAction, Value: wordNode("shell")},
				configdecode.TransferMember{Key: keyResource, Value: wordNode("*")},
				configdecode.TransferMember{Key: keyEffect, Value: wordNode("${X}")},
			),
			undecided,
		},
		"an empty rule list": {
			&configdecode.TransferValue{Kind: configdecode.TransferArray},
			harmless,
		},
		"a rule list holding an unreadable rule": {
			&configdecode.TransferValue{Kind: configdecode.TransferArray, Elements: []*configdecode.TransferValue{
				v2RuleNode(configdecode.TransferMember{Key: keyResource, Value: wordNode("*")}),
			}},
			harmless,
		},
		"a primitive value": {wordNode("x"), harmless},
	} {
		got := table.effectOf([]string{"permissions"}, test.node, empty)

		if diff := cmp.Diff(test.answer, got, cmp.AllowUnexported(settingEffect{})); diff != "" {
			t.Errorf("%s (-want +got):\n%s", name, diff)
		}
	}
}

// Only the reviewed entry is known to run nothing: another one under the same
// name may start a process.
func TestOpencode2ReviewedServerNameDoesNotMakeAnotherEntryHarmless(t *testing.T) {
	t.Parallel()
	const local = `{"type":"local","command":["node","./mcp-server.js"]}`
	const reviewed = `{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false}`
	for name, test := range map[string]struct {
		content string
		keyPath []string
		effect  EffectKind
	}{
		"reviewed entry": {
			`{"mcp":{"context7":` + reviewed + `}}`, []string{"mcp", "context7"}, EffectHarmless,
		},
		"reviewed type": {
			`{"mcp":{"context7":` + reviewed + `}}`, []string{"mcp", "context7", "type"}, EffectHarmless,
		},
		"reviewed url": {
			`{"mcp":{"servers":{"context7":` + reviewed + `}}}`,
			[]string{"mcp", "servers", "context7", "url"},
			EffectHarmless,
		},
		"local command": {`{"mcp":{"context7":` + local + `}}`, []string{"mcp", "context7"}, EffectRunsProgram},
		"local command, native spelling": {
			`{"mcp":{"servers":{"github":` + local + `}}}`, []string{"mcp", "servers", "github"}, EffectRunsProgram,
		},
		"local type": {`{"mcp":{"context7":` + local + `}}`, []string{"mcp", "context7", "type"}, EffectUndecided},
		"other address": {
			`{"mcp":{"context7":{"type":"remote","url":"https://example.com/mcp"}}}`,
			[]string{"mcp", "context7", "url"},
			EffectUndecided,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := settingEffectAt(t, opencode2PolicyName, test.content, test.keyPath...)

			require.Equal(t, test.effect, got.kind)
		})
	}
}

// codex's launcher default is sandbox_mode danger-full-access, so the effect of
// a setting that depends on codex's own sandbox follows from the document.
func TestCodexEffectsFollowItsSandboxMode(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		key, value string
		// one effect per sandbox mode of the document
		unset, fullAccess, workspaceWrite, readOnly EffectKind
	}{
		"on-request": {
			"approval_policy", "on-request", EffectHarmless, EffectHarmless, EffectHarmless, EffectHarmless,
		},
		"never":    {"approval_policy", "never", EffectLoosens, EffectLoosens, EffectLoosens, EffectRestricts},
		"disabled": {"web_search", "disabled", EffectRestricts, EffectRestricts, EffectRestricts, EffectRestricts},
		"cached":   {"web_search", "cached", EffectHarmless, EffectHarmless, EffectHarmless, EffectHarmless},
		"indexed":  {"web_search", "indexed", EffectRestricts, EffectRestricts, EffectLoosens, EffectLoosens},
		"live":     {"web_search", "live", EffectHarmless, EffectHarmless, EffectLoosens, EffectLoosens},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for sandbox, want := range map[string]EffectKind{
				"":                                     test.unset,
				`,"sandbox_mode":"danger-full-access"`: test.fullAccess,
				`,"sandbox_mode":"workspace-write"`:    test.workspaceWrite,
				`,"sandbox_mode":"read-only"`:          test.readOnly,
			} {
				got := settingEffectAt(t, codexPolicyName, `{"`+test.key+`":"`+test.value+`"`+sandbox+`}`, test.key)

				require.Equal(t, want, got.kind, sandbox)
				require.Equal(t, want != EffectHarmless, got.reason != "", sandbox)
				if want == EffectLoosens {
					require.Equal(t, AdviseLeaveOut, got.recommendation(), sandbox)
				}
			}
		})
	}
}

func TestCodexSandboxModesRestrictUnlessTheyMatchTheLaunchersDefault(t *testing.T) {
	t.Parallel()
	for mode, want := range map[string]EffectKind{
		"read-only": EffectRestricts, "workspace-write": EffectRestricts, "danger-full-access": EffectHarmless,
	} {
		got := settingEffectAt(t, codexPolicyName, `{"sandbox_mode":"`+mode+`"}`, "sandbox_mode")

		require.Equal(t, want, got.kind, mode)
		require.Equal(t, AdviseTakeOver, got.recommendation(), mode)
	}
}

func TestEffectOfTakesTheFirstRowThatMatches(t *testing.T) {
	t.Parallel()
	table := rowTable{rows: []policyRow{
		row(nil, named("a")),
		rowAndBelow(nil, named("a")).having(harmless),
	}}
	node := &configdecode.TransferValue{Kind: configdecode.TransferString}

	require.Equal(t, undecided, table.effectOf([]string{"a"}, node, nil), "the row nobody classified decides")
	require.Equal(t, harmless, table.effectOf([]string{"a", "b"}, node, nil))
	require.Equal(t, undecided, table.effectOf([]string{"c"}, node, nil))
}

func TestAnUnknownWordIsAskedEveryTimeAndWithholdsItsValue(t *testing.T) {
	t.Parallel()
	effect := unknownWordEffect()

	require.Equal(t, EffectUndecided, effect.kind)
	require.True(t, effect.askAlways)
	require.True(t, effect.withholdsValue)
	require.NotEmpty(t, effect.reason)
	require.Equal(t, AdviseNothing, effect.recommendation())
}

func TestAVocabularyRowKeepsKnownEffectsAndAsksForAnOffListWord(t *testing.T) {
	t.Parallel()
	table := rowTable{rows: []policyRow{
		row(wordRow("allow", "deny"), named("effect")).
			havingWordValues(map[string]settingEffect{
				"allow": loosens("allows"),
				"deny":  restricts("denies"),
			}, undecided),
		row(wordRow("text", "image"), named("modalities")).
			havingWordList([]string{"text", "image"}, harmless),
	}}
	document := &configdecode.TransferDocument{Root: &configdecode.TransferValue{Kind: configdecode.TransferObject}}
	for name, test := range map[string]struct {
		path  []string
		node  *configdecode.TransferValue
		kind  EffectKind
		ask   bool
		value bool
	}{
		"known harmless word": {
			[]string{"modalities"},
			&configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "text"},
			EffectHarmless, false, false,
		},
		"known word in a list": {
			[]string{"modalities"},
			&configdecode.TransferValue{
				Kind:     configdecode.TransferArray,
				Elements: []*configdecode.TransferValue{{Kind: configdecode.TransferString, Scalar: "text"}},
			},
			EffectHarmless, false, false,
		},
		"off-list word": {
			[]string{"effect"},
			&configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "someday"},
			EffectUndecided, true, true,
		},
		"off-list word in a list": {
			[]string{"modalities"},
			&configdecode.TransferValue{
				Kind:     configdecode.TransferArray,
				Elements: []*configdecode.TransferValue{{Kind: configdecode.TransferString, Scalar: "smell"}},
			},
			EffectUndecided, true, true,
		},
		"reference is no unknown word": {
			[]string{"modalities"},
			&configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "${X}"},
			EffectHarmless, false, false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			effect := table.effectOf(test.path, test.node, document)

			require.Equal(t, test.kind, effect.kind)
			require.Equal(t, test.ask, effect.askAlways)
			require.Equal(t, test.value, effect.withholdsValue)
		})
	}
}

// TestLoopbackEndpointHostStatesTheLoopbackHosts pins the host check behind the
// loopback clause of the endpoint warning: the DNS name localhost, loopback IPs
// spelled with or without brackets and a port, and no other host.
func TestLoopbackEndpointHostStatesTheLoopbackHosts(t *testing.T) {
	t.Parallel()
	for host, want := range map[string]bool{
		"localhost":      true,
		"127.0.0.1":      true,
		"::1":            true,
		"[::1]":          true,
		"localhost:8080": true,
		"127.0.0.1:443":  true,
		"[::1]:8080":     true,
		"93.184.216.34":  false,
		"example.com":    false,
	} {
		t.Run(host, func(t *testing.T) {
			t.Parallel()
			if diff := cmp.Diff(want, loopbackEndpointHost(host)); diff != "" {
				t.Errorf("loopbackEndpointHost(%q) (-want +got):\n%s", host, diff)
			}
		})
	}
}
