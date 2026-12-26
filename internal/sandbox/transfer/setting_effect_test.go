package transfer

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
)

// policyTables are the row tables of every reviewed policy.
func policyTables() map[string]rowTable {
	return map[string]rowTable{
		claudeCodePolicyName: claudeCodeTable,
		codexPolicyName:      codexTable,
		opencode2PolicyName:  opencode2TransferPolicy().(opencode2Policy).table(),
	}
}

// refusingRows are the rows that decide a path only to refuse it or to leave it
// to the user tier. Every other row that decides must state an effect.
var refusingRows = map[string][]string{
	claudeCodePolicyName: {
		"env.ANTHROPIC_CUSTOM_HEADERS",
		"apiKeyHelper|awsAuthRefresh|awsCredentialExport",
	},
	codexPolicyName: {
		"model_providers.*.http_headers|env_http_headers|query_params|auth|aws|gateway_oauth|credential_file",
		"openai_base_url|chatgpt_base_url",
		"profiles.*.chatgpt_base_url",
	},
	opencode2PolicyName: {
		"provider.*.options.headers",
		"provider.*.options.*",
		"provider.*.models.*.headers",
		"provider.*.models.*.options.*",
		"permissions",
		"permission",
		"mcp.context7.environment",
		"mcp.servers.context7.environment",
		"mcp.github.environment",
		"mcp.servers.github.environment",
		"mcp.servers.*.environment",
		"mcp.servers.*",
		"mcp.*",
		"mcp.*.environment",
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
		effect    effectKind
		recommend importAdvice
	}{
		"claude model": {
			claudeCodePolicyName, `{"model":"opus"}`, []string{"model"}, effectHarmless, adviseTakeOver,
		},
		"claude allow rules": {
			claudeCodePolicyName, `{"permissions":{"allow":["Bash(ls)"]}}`,
			[]string{"permissions", "allow"},
			effectLoosens, adviseTakeOver,
		},
		"claude ask rules": {
			claudeCodePolicyName, `{"permissions":{"ask":["Bash(ls)"]}}`,
			[]string{"permissions", "ask"},
			effectRestricts, adviseTakeOver,
		},
		"claude deny rules": {
			claudeCodePolicyName, `{"permissions":{"deny":["Bash(ls)"]}}`,
			[]string{"permissions", "deny"},
			effectRestricts, adviseTakeOver,
		},
		"claude credential": {
			claudeCodePolicyName, `{"env":{"ANTHROPIC_API_KEY":"x"}}`,
			[]string{"env", "ANTHROPIC_API_KEY"},
			effectHarmless, adviseTakeOver,
		},
		"claude status line": {
			claudeCodePolicyName, `{"statusLine":{"type":"command"}}`,
			[]string{"statusLine"},
			effectRunsProgram, adviseLeaveOut,
		},
		"claude hooks": {
			claudeCodePolicyName, `{"hooks":{}}`, []string{"hooks"}, effectRunsProgram, adviseLeaveOut,
		},
		"claude MCP server": {
			claudeCodePolicyName, `{"mcpServers":{"docs":{}}}`,
			[]string{"mcpServers", "docs"},
			effectUndecided, adviseNothing,
		},
		"claude unknown setting": {
			claudeCodePolicyName, `{"fooPolicy":{}}`, []string{"fooPolicy"}, effectUndecided, adviseNothing,
		},
		"claude credential helper": {
			claudeCodePolicyName, `{"apiKeyHelper":"x"}`, []string{"apiKeyHelper"}, effectUndecided, adviseNothing,
		},
		"codex notify": {
			codexPolicyName, `{"notify":["x"]}`, []string{"notify"}, effectRunsProgram, adviseLeaveOut,
		},
		"codex plugins": {
			codexPolicyName, `{"plugins":{}}`, []string{"plugins"}, effectRunsProgram, adviseLeaveOut,
		},
		"codex marketplaces": {
			codexPolicyName, `{"marketplaces":{}}`, []string{"marketplaces"}, effectRunsProgram, adviseLeaveOut,
		},
		"codex telemetry": {
			codexPolicyName, `{"otel":{}}`, []string{"otel"}, effectUndecided, adviseNothing,
		},
		"codex granular approvals": {
			codexPolicyName, `{"approval_policy":{"granular":{}}}`,
			[]string{"approval_policy"},
			effectUndecided, adviseNothing,
		},
		"codex unknown web search mode": {
			codexPolicyName, `{"web_search":"someday"}`, []string{"web_search"}, effectUndecided, adviseNothing,
		},
		"codex unknown sandbox mode": {
			codexPolicyName, `{"sandbox_mode":"someday"}`, []string{"sandbox_mode"}, effectUndecided, adviseNothing,
		},
		"codex without its shell tool": {
			codexPolicyName, `{"features":{"shell_tool":false}}`,
			[]string{"features", "shell_tool"},
			effectRestricts, adviseTakeOver,
		},
		"codex with its shell tool": {
			codexPolicyName, `{"features":{"shell_tool":true}}`,
			[]string{"features", "shell_tool"},
			effectHarmless, adviseTakeOver,
		},
		"codex other feature": {
			codexPolicyName, `{"features":{"goals":false}}`,
			[]string{"features", "goals"},
			effectHarmless, adviseTakeOver,
		},
		"codex unknown feature": {
			codexPolicyName, `{"features":{"hooks":true}}`,
			[]string{"features", "hooks"},
			effectUndecided, adviseNothing,
		},
		"opencode2 formatters on": {
			opencode2PolicyName, `{"formatter":true}`, []string{"formatter"}, effectRunsProgram, adviseLeaveOut,
		},
		"opencode2 formatters off": {
			opencode2PolicyName, `{"formatter":false}`, []string{"formatter"}, effectRestricts, adviseTakeOver,
		},
		"opencode2 formatter table": {
			opencode2PolicyName, `{"formatter":{"x":{}}}`, []string{"formatter"}, effectUndecided, adviseNothing,
		},
		"opencode2 language servers": {
			opencode2PolicyName, `{"lsp":true}`, []string{"lsp"}, effectHarmless, adviseTakeOver,
		},
		"opencode2 language server table": {
			opencode2PolicyName, `{"lsp":{"x":{}}}`, []string{"lsp"}, effectUndecided, adviseNothing,
		},
		"opencode2 plugin": {
			opencode2PolicyName, `{"plugin":["x"]}`, []string{"plugin"}, effectRunsProgram, adviseLeaveOut,
		},
		"opencode2 plan agent": {
			opencode2PolicyName, `{"default_agent":"plan"}`,
			[]string{"default_agent"},
			effectRestricts, adviseTakeOver,
		},
		"opencode2 build agent": {
			opencode2PolicyName, `{"default_agent":"build"}`,
			[]string{"default_agent"},
			effectHarmless, adviseTakeOver,
		},
		"opencode2 web search off": {
			opencode2PolicyName, `{"websearch":{"provider":false}}`,
			[]string{"websearch", "provider"},
			effectRestricts, adviseTakeOver,
		},
		"opencode2 web search provider": {
			opencode2PolicyName, `{"websearch":{"provider":"random"}}`,
			[]string{"websearch", "provider"},
			effectHarmless, adviseTakeOver,
		},
		"opencode2 provider list": {
			opencode2PolicyName, `{"enabled_providers":["openai"]}`,
			[]string{"enabled_providers"},
			effectRestricts, adviseTakeOver,
		},
		"opencode2 action with rules per resource": {
			opencode2PolicyName, `{"permission":{"bash":{"*":"ask"}}}`,
			[]string{"permission", "bash"},
			effectHarmless, adviseTakeOver,
		},
		"opencode2 permissions of an agent": {
			opencode2PolicyName, `{"agent":{"build":{"permission":{}}}}`,
			[]string{"agent", "build", "permission"},
			effectUndecided, adviseNothing,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := settingEffectAt(t, test.policy, test.content, test.keyPath...)

			require.Equal(t, test.effect, got.kind)
			require.Equal(t, test.recommend, got.recommendation())
			explained := test.effect != effectHarmless && test.effect != effectUndecided
			require.Equal(t, explained, got.reason != "", "reason %q", got.reason)
		})
	}
}

func TestClaudeCodePermissionModesStateTheirEffect(t *testing.T) {
	t.Parallel()
	expected := map[string]struct {
		effect    effectKind
		recommend importAdvice
	}{
		"default":           {effectRestricts, adviseTakeOver},
		"plan":              {effectRestricts, adviseTakeOver},
		"dontAsk":           {effectRestricts, adviseTakeOver},
		"acceptEdits":       {effectLoosens, adviseTakeOver},
		"auto":              {effectLoosens, adviseLeaveOut},
		"bypassPermissions": {effectLoosens, adviseLeaveOut},
		"someday":           {effectUndecided, adviseNothing},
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
		require.Equal(t, want.effect != effectUndecided, got.reason != "", mode)
	}
	for _, mode := range claudeDefaultModes {
		require.Contains(t, expected, mode, "an admitted mode states its effect")
	}
}

func TestOpencode2PermissionEffectsStateTheirEffect(t *testing.T) {
	t.Parallel()
	expected := map[string]effectKind{"allow": effectLoosens, "ask": effectRestricts, "deny": effectRestricts}
	table := policyTables()[opencode2PolicyName]
	empty := &configdecode.TransferDocument{Root: &configdecode.TransferValue{Kind: configdecode.TransferObject}}
	for _, value := range opencode2Effects {
		node := &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: value}
		for _, keyPath := range [][]string{
			{"permissions", "effect"}, {"permission", "bash"}, {"permission", "bash", "git *"},
		} {
			got := table.effectOf(keyPath, node, empty)

			require.Equal(t, expected[value], got.kind, "%s %s", keyPath, value)
			require.Equal(t, adviseTakeOver, got.recommendation(), "your own rules are taken over")
			require.NotEmpty(t, got.reason)
		}
	}
}

// The last matching rule wins, so beside a deny an ask can reopen what the deny
// closed: leaving the ask out would be the stricter choice.
func TestOpencode2AskBesideADenyHasNoEffect(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		content string
		keyPath []string
		effect  effectKind
	}{
		"ask after deny in one action": {
			`{"permission":{"bash":{"git *":"deny","git status":"ask"}}}`,
			[]string{"permission", "bash", "git status"},
			effectUndecided,
		},
		"ask for an action after a denied wildcard": {
			`{"permission":{"*":"deny","bash":"ask"}}`,
			[]string{"permission", "bash"},
			effectUndecided,
		},
		"ask after a deny in the rule list": {
			`{"permissions":[{"action":"shell","resource":"*","effect":"deny"},` +
				`{"action":"shell","resource":"ls","effect":"ask"}]}`,
			[]string{"permissions", "effect"},
			effectUndecided,
		},
		"ask beside a deny in the other spelling": {
			`{"permission":{"bash":"ask"},"permissions":[{"action":"shell","resource":"*","effect":"deny"}]}`,
			[]string{"permission", "bash"},
			effectUndecided,
		},
		"ask without a deny": {
			`{"permission":{"bash":"ask","edit":"allow"}}`, []string{"permission", "bash"}, effectRestricts,
		},
		"deny beside an ask": {
			`{"permission":{"bash":"deny","edit":"ask"}}`, []string{"permission", "bash"}, effectRestricts,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(test.content), 1<<20)
			require.NoError(t, err)
			// A rule list has no path per rule, so its effect is read from an ask node.
			node := &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "ask"}
			if test.keyPath[0] == "permission" {
				node = lookupMember(document, test.keyPath...)
				require.NotNil(t, node)
			}

			got := policyTables()[opencode2PolicyName].effectOf(test.keyPath, node, document)

			require.Equal(t, test.effect, got.kind)
		})
	}
}

// Only the reviewed entry is known to run nothing: another one under the same
// name may start a process.
func TestOpencode2ReviewedServerNameWithAnotherEntryHasNoEffect(t *testing.T) {
	t.Parallel()
	const local = `{"type":"local","command":["node","./mcp-server.js"]}`
	const reviewed = `{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false}`
	for name, test := range map[string]struct {
		content string
		keyPath []string
		effect  effectKind
	}{
		"reviewed entry": {
			`{"mcp":{"context7":` + reviewed + `}}`, []string{"mcp", "context7"}, effectHarmless,
		},
		"reviewed type": {
			`{"mcp":{"context7":` + reviewed + `}}`, []string{"mcp", "context7", "type"}, effectHarmless,
		},
		"reviewed url": {
			`{"mcp":{"servers":{"context7":` + reviewed + `}}}`,
			[]string{"mcp", "servers", "context7", "url"},
			effectHarmless,
		},
		"local command": {`{"mcp":{"context7":` + local + `}}`, []string{"mcp", "context7"}, effectUndecided},
		"local command, native spelling": {
			`{"mcp":{"servers":{"github":` + local + `}}}`, []string{"mcp", "servers", "github"}, effectUndecided,
		},
		"local type": {`{"mcp":{"context7":` + local + `}}`, []string{"mcp", "context7", "type"}, effectUndecided},
		"other address": {
			`{"mcp":{"context7":{"type":"remote","url":"https://example.com/mcp"}}}`,
			[]string{"mcp", "context7", "url"},
			effectUndecided,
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
		unset, fullAccess, workspaceWrite, readOnly effectKind
	}{
		"untrusted": {
			"approval_policy", "untrusted", effectRestricts, effectRestricts, effectRestricts, effectRestricts,
		},
		"on-request": {
			"approval_policy", "on-request", effectHarmless, effectHarmless, effectHarmless, effectHarmless,
		},
		"never":    {"approval_policy", "never", effectLoosens, effectLoosens, effectLoosens, effectRestricts},
		"disabled": {"web_search", "disabled", effectRestricts, effectRestricts, effectRestricts, effectRestricts},
		"cached":   {"web_search", "cached", effectHarmless, effectHarmless, effectHarmless, effectHarmless},
		"indexed":  {"web_search", "indexed", effectRestricts, effectRestricts, effectLoosens, effectLoosens},
		"live":     {"web_search", "live", effectHarmless, effectHarmless, effectLoosens, effectLoosens},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for sandbox, want := range map[string]effectKind{
				"":                                     test.unset,
				`,"sandbox_mode":"danger-full-access"`: test.fullAccess,
				`,"sandbox_mode":"workspace-write"`:    test.workspaceWrite,
				`,"sandbox_mode":"read-only"`:          test.readOnly,
			} {
				got := settingEffectAt(t, codexPolicyName, `{"`+test.key+`":"`+test.value+`"`+sandbox+`}`, test.key)

				require.Equal(t, want, got.kind, sandbox)
				require.Equal(t, want != effectHarmless, got.reason != "", sandbox)
				if want == effectLoosens {
					require.Equal(t, adviseLeaveOut, got.recommendation(), sandbox)
				}
			}
		})
	}
}

func TestCodexSandboxModesRestrictUnlessTheyMatchTheLaunchersDefault(t *testing.T) {
	t.Parallel()
	for mode, want := range map[string]effectKind{
		"read-only": effectRestricts, "workspace-write": effectRestricts, "danger-full-access": effectHarmless,
	} {
		got := settingEffectAt(t, codexPolicyName, `{"sandbox_mode":"`+mode+`"}`, "sandbox_mode")

		require.Equal(t, want, got.kind, mode)
		require.Equal(t, adviseTakeOver, got.recommendation(), mode)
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
