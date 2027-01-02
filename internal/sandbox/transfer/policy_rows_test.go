package transfer

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
)

func TestRowTableComparesAnExactRowAtItsPathOnly(t *testing.T) {
	t.Parallel()
	table := rowTable{
		rows:     []policyRow{row(nil, named("a"), named("b")).comparingExactly()},
		receiver: opencode2Policy{catalogue: nil, providers: nil},
	}

	require.Equal(t, CompareExact, table.compareMode([]string{"a", "b"}))
	require.Equal(t, CompareNone, table.compareMode([]string{"a"}))
	require.Equal(t, CompareNone, table.compareMode([]string{"a", "b", "c"}))
}

func TestRowTableComparesTheModeAGivenRowCarriesAtItsPathOnly(t *testing.T) {
	t.Parallel()
	table := rowTable{
		rows:     []policyRow{rowAndBelow(nil, named("a"), named("b")).comparing(CompareAppend)},
		receiver: opencode2Policy{catalogue: nil, providers: nil},
	}

	require.Equal(t, CompareAppend, table.compareMode([]string{"a", "b"}))
	require.Equal(t, CompareNone, table.compareMode([]string{"a", "b", "c"}))
	require.Equal(t, CompareNone, table.compareMode([]string{"a"}))
}

func TestRowTableComparesBelowAPathThatComparesBelow(t *testing.T) {
	t.Parallel()
	table := rowTable{
		rows:     []policyRow{row(nil, named("a")).comparingBelow(CompareOrderedGroup)},
		receiver: opencode2Policy{catalogue: nil, providers: nil},
	}

	require.Equal(t, CompareOrderedGroup, table.compareMode([]string{"a"}))
	require.Equal(t, CompareOrderedGroup, table.compareMode([]string{"a", "x", "y"}))
	require.Equal(t, CompareNone, table.compareMode([]string{"b"}))
}

func TestRowTableTakesTheFirstRowThatCarriesAComparison(t *testing.T) {
	t.Parallel()
	table := rowTable{
		rows: []policyRow{
			row(nil, named("a"), named("b")),
			rowAndBelow(nil, named("a")).comparingBelow(CompareExact),
			rowAndBelow(nil, named("a")).comparingBelow(CompareOrderedGroup),
		},
		receiver: opencode2Policy{catalogue: nil, providers: nil},
	}

	require.Equal(t, CompareExact, table.compareMode([]string{"a", "b"}))
}

func TestRowTableTakesTheConsentOfTheFirstRowThatDecidesThePath(t *testing.T) {
	t.Parallel()
	consent := func(kind ConsentKind) rowConsent {
		return func(opencode2Policy, []string, *configdecode.TransferValue, *PolicyContext) (Consent, bool) {
			return Consent{Kind: kind, Provider: "", Host: "", EnvVar: "", Integration: ""}, true
		}
	}
	table := rowTable{
		rows: []policyRow{
			row(nil, named("a")).consenting(consent(ConsentMCP)),
			rowAndBelow(nil, named("a")).consenting(consent(ConsentPlugin)),
		},
		receiver: opencode2Policy{catalogue: nil, providers: nil},
	}

	first, ok := table.consentFor(table.receiver, []string{"a"}, nil, nil)
	require.True(t, ok)
	require.Equal(t, ConsentMCP, first.Kind)
	below, ok := table.consentFor(table.receiver, []string{"a", "b"}, nil, nil)
	require.True(t, ok)
	require.Equal(t, ConsentPlugin, below.Kind)
	_, ok = table.consentFor(table.receiver, []string{"c"}, nil, nil)
	require.False(t, ok)
}

func TestRowTableDoesNotTakeConsentFromARowAfterTheDecidingRow(t *testing.T) {
	t.Parallel()
	consent := rowConsent(func(
		opencode2Policy, []string, *configdecode.TransferValue, *PolicyContext,
	) (Consent, bool) {
		return Consent{Kind: ConsentPlugin}, true
	})
	table := rowTable{
		rows: []policyRow{
			rowAndBelow(boolRow, named("a")),
			rowAndBelow(nil, named("a")).consenting(consent),
		},
		receiver: opencode2Policy{catalogue: nil, providers: nil},
	}

	got, ok := table.consentFor(table.receiver, []string{"a", "b"}, nil, nil)

	require.False(t, ok)
	require.Equal(t, Consent{}, got)
}

func TestRowTableKeepsChildrenDecidedWhenItConvertsADecision(t *testing.T) {
	t.Parallel()
	ctx := &PolicyContext{Direction: TransferWriteBack, Document: nil}
	withChildrenDecided := func(decision Decision) rowDecision {
		return valueRow(func(*configdecode.TransferValue) Decision {
			decision.ChildrenDecided = true
			return decision
		})
	}
	for name, test := range map[string]struct {
		table rowTable
		want  Decision
	}{
		"left out allowed value": {
			table: rowTable{
				rows:     []policyRow{row(withChildrenDecided(allow()), named("a")).leftOut()},
				receiver: opencode2Policy{catalogue: nil, providers: nil},
			},
			want: func() Decision {
				decision := unreviewed()
				decision.ChildrenDecided = true
				decision.LeftOutSetting = true
				return decision
			}(),
		},
		"compared endpoint": {
			table: rowTable{
				rows: []policyRow{
					row(withChildrenDecided(unreviewed()), named("a")).comparingEndpoint(),
				},
				receiver: opencode2Policy{catalogue: nil, providers: nil},
			},
			want: func() Decision {
				decision := allow()
				decision.ChildrenDecided = true
				return decision
			}(),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			decision := test.table.decide(
				[]string{"a"}, &configdecode.TransferValue{Kind: configdecode.TransferString}, ctx)

			require.Equal(t, test.want, decision)
		})
	}
}

func TestRowTableReviewsOnlyAPathARowDecides(t *testing.T) {
	t.Parallel()
	table := rowTable{rows: []policyRow{row(boolRow, named("a")), row(nil, named("b"))}}

	require.True(t, table.reviews([]string{"a"}))
	require.False(t, table.reviews([]string{"b"}), "a row may only name a path")
	require.False(t, table.reviews([]string{"c"}))
}

func TestRowTableComparesAFixedDecidingRowExactly(t *testing.T) {
	t.Parallel()
	table := rowTable{
		rows: []policyRow{
			row(boolRow, named("fixed")),
			row(boolRow, named("saved")).saved(),
			row(boolRow, named("leftOut")).leftOut(),
			row(nil, named("named")),
			rowAndBelow(boolRow, named("below")),
		},
		receiver: opencode2Policy{catalogue: nil, providers: nil},
	}

	for name, want := range map[string]CompareMode{
		"fixed": CompareExact, "saved": CompareNone, "leftOut": CompareNone,
		"named": CompareNone, "below": CompareExact, "unknown": CompareNone,
	} {
		require.Equal(t, want, table.compareMode([]string{name}), name)
	}
	require.Equal(t, CompareExact, table.compareMode([]string{"below", "x"}))
}

func TestRowTableLeavesOutThePolicyRowsMarksAsLeftOutDuringWriteBack(t *testing.T) {
	t.Parallel()
	table := rowTable{rows: []policyRow{row(boolRow, named("setting")).leftOut()}}
	node := &configdecode.TransferValue{Kind: configdecode.TransferBool, Scalar: "true"}
	document := &configdecode.TransferDocument{
		Format: configdecode.FormatJSON,
		Root: &configdecode.TransferValue{
			Kind: configdecode.TransferObject,
			Members: []configdecode.TransferMember{{
				Key: "setting", Value: node,
			}},
		},
	}

	seed := table.decide([]string{"setting"}, node, &PolicyContext{
		Direction: TransferSeed, Document: document,
	})
	writeBack := table.decide([]string{"setting"}, node, &PolicyContext{
		Direction: TransferWriteBack, Document: document,
	})

	require.Equal(t, Allow, seed.Disposition)
	require.Equal(t, Unreviewed, writeBack.Disposition)
}

func TestRowTableOnlyComparesAnUnreviewedFixedEndpointDuringWriteBack(t *testing.T) {
	t.Parallel()
	unreviewedEndpoint := valueRow(func(*configdecode.TransferValue) Decision { return unreviewed() })
	table := rowTable{rows: []policyRow{
		row(unreviewedEndpoint, named("fixedEndpoint")).comparingEndpoint(),
		row(unreviewedEndpoint, named("savedEndpoint")).comparingEndpoint().saved(),
		row(unreviewedEndpoint, named("leftOutEndpoint")).comparingEndpoint().leftOut(),
	}}
	node := &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "https://endpoint.example/x/y"}
	context := &PolicyContext{Direction: TransferWriteBack}

	for path, want := range map[string]Disposition{
		"fixedEndpoint":   Allow,
		"savedEndpoint":   Unreviewed,
		"leftOutEndpoint": Unreviewed,
	} {
		decision := table.decide([]string{path}, node, context)
		require.Equal(t, want, decision.Disposition, path)
	}
	leftOutDecision := table.decide([]string{"leftOutEndpoint"}, node, context)
	require.True(t, leftOutDecision.LeftOutSetting)

	seedDecision := table.decide([]string{"fixedEndpoint"}, node, &PolicyContext{Direction: TransferSeed})
	require.Equal(t, Unreviewed, seedDecision.Disposition)
}

func TestRowTableLeavesASettingOutWithoutTransferContext(t *testing.T) {
	table := rowTable{rows: []policyRow{row(boolRow, named("setting")).leftOut()}}
	node := &configdecode.TransferValue{Kind: configdecode.TransferBool, Scalar: "true"}

	decision := table.decide([]string{"setting"}, node, nil)

	require.Equal(t, Allow, decision.Disposition)
}

func TestRowTableKeepsARefusedLeftOutValueAsARefusal(t *testing.T) {
	t.Parallel()
	table := rowTable{rows: []policyRow{
		row(refuseRow(ReasonExcludedPath), named("helper")).leftOut(),
	}}
	node := &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "/bin/helper"}
	context := &PolicyContext{Direction: TransferWriteBack}

	decision := table.decide([]string{"helper"}, node, context)

	require.Equal(t, Refuse, decision.Disposition)
	require.Equal(t, ReasonExcludedPath, decision.Reason)
}

func TestRowTableTakesTheDefaultComparisonFromTheDecidingRowOnly(t *testing.T) {
	t.Parallel()
	table := rowTable{
		rows: []policyRow{
			row(boolRow, named("a")).saved(),
			row(boolRow, anyKey),
			row(boolRow, named("group")).comparingBelow(CompareOrderedGroup),
			row(boolRow, named("group"), named("member")),
		},
		receiver: opencode2Policy{catalogue: nil, providers: nil},
	}

	require.Equal(t, CompareNone, table.compareMode([]string{"a"}))
	require.Equal(t, CompareOrderedGroup, table.compareMode([]string{"group", "member"}))
}

// pinnedRow renders a row's path, save rule, and comparison. A row without a
// decision is named, not rendered as fixed.
func pinnedRow(candidate policyRow) string {
	rule := map[saveRule]string{
		saveUnreviewed: "named", saveFixed: "fixed", saveLeftOut: "left out", saveSaved: "saved",
	}[candidate.rule]
	pinned := spelledPath(candidate) + ": " + rule
	if candidate.compare == CompareNone {
		return pinned
	}
	pinned += ", " + map[CompareMode]string{
		CompareExact: "exact", CompareEndpoint: "endpoint", CompareOrderedGroup: "ordered group",
		CompareAppend: "append", CompareHeld: "held", CompareElements: "elements", CompareNone: "",
	}[candidate.compare]
	if candidate.compareBelow {
		pinned += " below"
	}
	return pinned
}

func TestEveryRowPinsItsSaveRule(t *testing.T) {
	t.Parallel()
	for name, table := range policyTables() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pinned := make([]string, 0, len(table.rows))
			for _, candidate := range table.rows {
				if candidate.decide == nil {
					require.Equal(t, saveUnreviewed, candidate.rule, spelledPath(candidate))
				}
				pinned = append(pinned, pinnedRow(candidate))
			}

			require.Equal(t, pinnedRows[name], pinned)
		})
	}
}

func TestCodexModelRowsDeclareTheirProviderDependencies(t *testing.T) {
	t.Parallel()
	policy := codexPolicy{}
	want := [][]string{
		{"profile"}, {"profiles"}, {"model_provider"}, {"model_providers"},
	}

	for _, keyPath := range [][]string{{"model"}, {"review_model"}} {
		require.Equal(t, want, policy.Dependencies(keyPath), keyPath)
	}
	require.Empty(t, policy.Dependencies([]string{"model_reasoning_effort"}))
}

// pinnedRows is every reviewed row of each policy, in order.
var pinnedRows = map[string][]string{
	claudeCodePolicyName: {
		"$schema: saved",
		"model: saved",
		"theme: saved",
		"includeCoAuthoredBy|verbose: saved",
		"cleanupPeriodDays: saved",
		"alwaysThinkingEnabled|autoCompactEnabled|autoScrollEnabled|awaySummaryEnabled|fastMode|idleCompaction|precomputeCompactionEnabled|prefersReducedMotion|promptSuggestionEnabled|respectGitignore|showTurnDuration|spinnerTipsEnabled|terminalProgressBarEnabled: saved",
		"editorMode: saved",
		"tui: saved",
		"effortLevel: saved",
		"modelSettings: saved",
		"modelSettings.*: saved",
		"modelSettings.*.effortLevel: saved",
		"modelSettings.*.autoCompactWindow: saved",
		"preferredNotifChannel: saved",
		"permissions: saved",
		"permissions.defaultMode: saved, held",
		"permissions.allow: saved, elements",
		"permissions.ask|deny: saved, append",
		"env: saved",
		"env.ANTHROPIC_API_KEY: fixed, exact",
		"env.ANTHROPIC_AUTH_TOKEN: fixed, exact",
		"env.ANTHROPIC_BASE_URL: fixed, endpoint",
		"env.ANTHROPIC_CUSTOM_HEADERS: left out",
		"apiKeyHelper|awsAuthRefresh|awsCredentialExport|gcpAuthRefresh|otelHeadersHelper|customHeadersHelper|proxyAuthHelper: left out",
		"processWrapper: left out",
		"mcpServers.*.headersHelper: left out",
		"extraKnownMarketplaces|additionalMarketplaces.*.source.headersHelper: left out",
		"extraKnownMarketplaces|additionalMarketplaces.*.source.plugins.headersHelper: left out",
		"statusLine: named",
		"subagentStatusLine|fileSuggestion: named",
		"hooks|statusLine|subagentStatusLine|fileSuggestion: named",
		"mcpServers: named",
		"mcpServers.*: named",
		"mcpServers.*: named",
	},
	codexPolicyName: {
		"cli_auth_credentials_store|mcp_oauth_credentials_store: fixed",
		"model|review_model: saved",
		"model_provider: fixed",
		"profile: fixed, exact",
		"model_reasoning_effort|plan_mode_reasoning_effort: saved",
		"model_reasoning_summary: saved",
		"model_verbosity: saved",
		"web_search: saved, held",
		"file_opener: saved",
		"model_context_window|tool_output_token_limit|model_auto_compact_token_limit|project_doc_max_bytes: left out",
		"hide_agent_reasoning|show_raw_agent_reasoning: saved",
		"tui: saved",
		"tui.animations|show_tooltips|vim_mode_default: saved",
		"tui.theme: saved",
		"features: saved",
		"features.shell_tool: saved",
		"features.view_image|sleep_tool|unified_exec|shell_snapshot|multi_agent|goals|fast_mode|ultrafast_mode|image_generation|mentions_v2|prevent_idle_sleep|enable_request_compression|unbounded_connection_retries|default_mode_request_user_input: left out",
		"approval_policy: saved, held",
		"sandbox_mode: saved, held",
		"model_providers: saved",
		"model_providers.*: fixed",
		"model_providers.*.name: fixed",
		"model_providers.*.base_url: fixed, endpoint",
		"model_providers.*.wire_api: fixed",
		"model_providers.*.requires_openai_auth|supports_websockets: fixed",
		"model_providers.*.request_max_retries|stream_max_retries|stream_idle_timeout_ms|websocket_connect_timeout_ms: fixed",
		"model_providers.*.experimental_bearer_token: fixed",
		"model_providers.*.env_key: fixed",
		"model_providers.*.query_params: fixed",
		"model_providers.*.query_params.api-version: fixed",
		"model_providers.*.http_headers|env_http_headers|query_params|auth|aws|gateway_oauth|credential_file: fixed",
		"openai_base_url|chatgpt_base_url: fixed",
		"profiles.*.openai_base_url|chatgpt_base_url: fixed",
		"mcp_servers.*.headers_helper|http_headers_helper: fixed",
		"otel.headers_helper|http_headers_helper: fixed",
		"mcp_servers.*.http_headers|env_http_headers|env: fixed",
		"profiles.*.mcp_servers.*.headers_helper|http_headers_helper: fixed",
		"profiles.*.otel.headers_helper|http_headers_helper: fixed",
		"profiles.*.model_providers.*.auth: fixed",
		"mcp_servers: fixed",
		"mcp_servers.*: named",
		"mcp_servers.*.url: fixed",
		"mcp_servers.*.bearer_token_env_var: fixed",
		"mcp_servers.*: named",
		"notify: named",
		"plugins|marketplaces: named",
		"otel: named",
		"model_providers.*.*: named",
		"tui.*: named",
		"features.*: named",
		"profiles: named, exact below",
		"*: named",
	},
	opencode2PolicyName: {
		"$schema: saved",
		"provider: saved",
		"provider.*: saved",
		"provider.*.npm: fixed, exact",
		"provider.*.name: saved",
		"provider.*.options: saved",
		"provider.*.options.baseURL: fixed, endpoint",
		"provider.*.options.apiKey: fixed, exact",
		"provider.*.options.setCacheKey: saved",
		"provider.*.options.headers: left out",
		"provider.*.options.*: left out",
		"provider.*.identity: left out",
		"provider.*.models: saved",
		"provider.*.models.*: saved",
		"provider.*.models.*.headers: left out",
		"provider.*.models.*.options: saved",
		"provider.*.models.*.options.*: left out",
		"provider.*.models.*.name: saved",
		"provider.*.models.*.attachment|reasoning|tool_call: saved",
		"provider.*.models.*.cost|limit|modalities: saved",
		"provider.*.models.*.family: saved",
		"provider.*.models.*.interleaved: saved",
		"provider.*.models.*.cost.input|output|cache_read|cache_write|input_audio|output_audio|reasoning: saved",
		"provider.*.models.*.limit.context|output|input: saved",
		"provider.*.models.*.modalities.input|output: saved",
		"provider.*.models.*.interleaved.field: saved",
		"model|small_model: saved",
		"enabled_providers|disabled_providers: fixed, exact below",
		"websearch: saved",
		"websearch.provider: saved",
		"permissions: fixed, ordered group below",
		"permissions.action: fixed",
		"permissions.effect: fixed",
		"permissions.resource: fixed",
		"permissions: fixed",
		"permission: fixed, ordered group below",
		"permission.*: fixed",
		"permission.*.*: fixed",
		"permission.*: fixed",
		"permission: fixed",
		"shell: fixed, exact below",
		"share: left out",
		"default_agent: fixed, exact below",
		"compaction: saved",
		"compaction.auto|prune: saved",
		"compaction.reserved|buffer: saved",
		"snapshot|snapshots: saved",
		"formatter: fixed, exact below",
		"automations: fixed, exact below",
		"lsp: left out",
		"mcp: fixed, exact below",
		"mcp.servers: fixed",
		"mcp.servers.*.headers: fixed",
		"mcp.servers.*.headers.*: fixed",
		"mcp.servers.*.identity: left out",
		"mcp.*.headers: fixed",
		"mcp.*.headers.*: fixed",
		"mcp.*.identity: left out",
		"mcp.context7: fixed",
		"mcp.context7.type: fixed",
		"mcp.context7.url: fixed",
		"mcp.context7.oauth: fixed",
		"mcp.context7.environment: fixed",
		"mcp.context7.environment.*: fixed",
		"mcp.context7.command: fixed",
		"mcp.context7.cwd: fixed",
		"mcp.context7.disabled|enabled: fixed",
		"mcp.servers.context7: fixed",
		"mcp.servers.context7.type: fixed",
		"mcp.servers.context7.url: fixed",
		"mcp.servers.context7.oauth: fixed",
		"mcp.servers.context7.environment: fixed",
		"mcp.servers.context7.environment.*: fixed",
		"mcp.servers.context7.command: fixed",
		"mcp.servers.context7.cwd: fixed",
		"mcp.servers.context7.disabled|enabled: fixed",
		"mcp.github: fixed",
		"mcp.github.type: fixed",
		"mcp.github.url: fixed",
		"mcp.github.oauth: fixed",
		"mcp.github.environment: fixed",
		"mcp.github.environment.*: fixed",
		"mcp.github.command: fixed",
		"mcp.github.cwd: fixed",
		"mcp.github.disabled|enabled: fixed",
		"mcp.servers.github: fixed",
		"mcp.servers.github.type: fixed",
		"mcp.servers.github.url: fixed",
		"mcp.servers.github.oauth: fixed",
		"mcp.servers.github.environment: fixed",
		"mcp.servers.github.environment.*: fixed",
		"mcp.servers.github.command: fixed",
		"mcp.servers.github.cwd: fixed",
		"mcp.servers.github.disabled|enabled: fixed",
		"mcp.servers.*.type: fixed",
		"mcp.servers.*.command: fixed",
		"mcp.servers.*.disabled|enabled: fixed",
		"mcp.servers.*.environment: fixed",
		"mcp.servers.*.environment.*: fixed",
		"mcp.servers.*.cwd: fixed",
		"mcp.*.type: fixed",
		"mcp.*.command: fixed",
		"mcp.*.disabled|enabled: fixed",
		"mcp.*.environment: fixed",
		"mcp.*.environment.*: fixed",
		"mcp.*.cwd: fixed",
		"providers: left out",
		"providers.*: left out",
		"providers.*.package: fixed, exact",
		"providers.*.name: left out",
		"providers.*.identity: left out",
		"providers.*.env: fixed, exact",
		"providers.*.settings: left out",
		"providers.*.settings.baseURL: fixed, endpoint",
		"providers.*.settings.apiKey: fixed, exact",
		"providers.*.settings.timeout|headerTimeout|chunkTimeout: left out",
		"providers.*.settings.encoding: left out",
		"providers.*.settings.transport: left out",
		"providers.*.settings.*: left out",
		"providers.*.models: left out",
		"providers.*.models.*: left out",
		"providers.*.models.*.settings: left out",
		"providers.*.models.*.settings.*: left out",
		"providers.*.models.*.name: left out",
		"providers.*.models.*.modelID: left out",
		"providers.*.models.*.family: left out",
		"providers.*.models.*.disabled: left out",
		"providers.*.models.*.limit: left out",
		"providers.*.models.*.limit.context|output|input: left out",
		"providers.*.models.*.capabilities: left out",
		"providers.*.models.*.capabilities.tools|temperature: left out",
		"providers.*.models.*.capabilities.input|output: left out",
		"providers.*.models.*.cost: left out",
		"providers.*.models.*.cost.input|output: left out",
		"providers.*.models.*.cost.cache: left out",
		"providers.*.models.*.cost.cache.read|write: left out",
		"mcp.servers.*.oauth: fixed",
		"mcp.*.oauth: fixed",
		"mcp.servers.*.environment: fixed",
		"mcp.servers.*: fixed",
		"mcp.*: fixed",
		"mcp.*.environment: fixed",
		"mcp.*.timeout: fixed",
		"mcp.*.type|url|enabled|command: named",
		"plugin|plugins: fixed, exact below",
		"identities: left out",
		"agent.*.permission|permissions: named, ordered group below",
		"agent|command|instructions: named",
	},
	piPolicyName: {
		"defaultProvider: saved",
		"defaultThinkingLevel: saved",
		"defaultModel: saved",
		"enabledModels: saved",
		"modelThinkingLevels: saved",
		"modelThinkingLevels.*: saved",
		"defaultProjectTrust: fixed, exact",
		"defaultTools: saved, append",
		"extensions: left out",
		"images.blockImages: saved, held",
		"quietStartup: saved",
		"hideThinkingBlock|collapseChangelog|enableSkillCommands|showHardwareCursor|fullscreenCopyOnSelect: saved",
		"tuiMode: saved",
		"fullscreenExitOutput: saved",
		"fullscreenScrollbar: saved",
		"outputPad: saved",
		"editorPaddingX: saved",
		"autocompleteMaxVisible: saved",
		"fullscreenWheelScrollLines: saved",
		"httpIdleTimeoutMs|websocketConnectTimeoutMs: saved",
		"transport: saved",
		"cacheWarming: saved",
		"enableAnalytics: saved, exact",
		"theme: saved",
		"images: saved",
		"images.autoResize: saved",
		"compaction: saved",
		"compaction.enabled: saved",
		"compaction.reserveTokens|keepRecentTokens: saved",
		"compaction.modelOverrides: saved",
		"compaction.modelOverrides.*: saved",
		"compaction.modelOverrides.*.reserveTokens|keepRecentTokens: saved",
		"branchSummary: saved",
		"branchSummary.reserveTokens: saved",
		"branchSummary.skipPrompt: saved",
		"retry: saved",
		"retry.enabled: saved",
		"retry.maxRetries|baseDelayMs|maxAgentDelayMs: saved",
		"retry.provider: saved",
		"retry.provider.timeoutMs|maxRetries|maxRetryDelayMs: saved",
		"terminal: saved",
		"terminal.showImages|clearOnShrink|showTerminalProgress: saved",
		"terminal.imageWidthCells: saved",
		"terminal.images: saved",
		"terminal.hyperlinks|trueColor: saved",
		"markdown: saved",
		"markdown.codeBlockIndent: saved",
		"markdown.mermaid: saved",
		"markdown.showLinkUrls: saved",
		"codemode: saved",
		"codemode.mode: saved",
		"codemode.inlineBudget: saved",
		"notices|warnings: saved",
		"notices.cacheMisses|cacheWarming|compactionCosts|reasoningDrops: saved",
		"warnings.anthropicExtraUsage: saved",
		"thinkingBudgets: saved",
		"thinkingBudgets.minimal|low|medium|high: saved",
		"queueMode: named",
		"websockets: named",
		"showCacheMissNotices: named",
		"retry.maxDelayMs: named",
		"sessionShareDestination: named",
		"skills: left out",
		"packages: left out",
		"httpProxy: left out",
		"apiKeys: left out",
		"sessionDir: left out",
		"externalEditor: left out",
		"shellPath: left out",
		"shellCommandPrefix: left out",
		"npmCommand|selfUpdateCommand: left out",
		"prompts: left out",
		"themes: left out",
		"providers: saved",
		"providers.*: saved",
		"providers.*.name: saved",
		"providers.*.baseUrl: fixed, endpoint",
		"providers.*.api: saved",
		"providers.*.apiKey: fixed, exact",
		"providers.*.authHeader: saved",
		"providers.*.headers: saved",
		"providers.*.headers.*: fixed, exact",
		"providers.*.compat: left out",
		"providers.*.oauth: left out",
		"providers.*.imageModelOverrides|classifierModelOverrides: left out",
		"providers.*.models: saved",
		"providers.*.modelOverrides: saved",
		"providers.*.modelOverrides.*: saved",
		"providers.*.modelOverrides.*.baseUrl: left out",
		"providers.*.models.type: saved",
		"providers.*.models.id: saved",
		"providers.*.models.api: saved",
		"providers.*.models.baseUrl: left out",
		"providers.*.models.name: saved",
		"providers.*.models.input: saved",
		"providers.*.models.reasoning: saved",
		"providers.*.models.contextWindow|maxTokens: saved",
		"providers.*.models.cost: saved",
		"providers.*.models.cost.input|output|cacheRead|cacheWrite|imageOutput: saved",
		"providers.*.models.thinkingLevelMap: saved",
		"providers.*.models.thinkingLevelMap.*: saved",
		"providers.*.models.promptCache: saved",
		"providers.*.models.promptCache.short|long: saved",
		"providers.*.models.inputLimits: saved",
		"providers.*.models.inputLimits.maxRequestBytes: saved",
		"providers.*.models.inputLimits.images: saved",
		"providers.*.models.inputLimits.images.maxPerMessage|maxPerRequest: saved",
		"providers.*.models.inputLimits.images.resize: saved",
		"providers.*.models.inputLimits.images.resize.maxWidth|maxHeight|maxBytes: saved",
		"providers.*.models.inputLimits.images.resize.jpegQuality: saved",
		"providers.*.models.headers: saved",
		"providers.*.models.headers.*: named",
		"providers.*.models.compat: left out",
		"providers.*.models.samplingParams|samplingParamsByThinkingLevel: left out",
		"providers.*.models.cost.tiers: left out",
		"providers.*.modelOverrides.*.name: saved",
		"providers.*.modelOverrides.*.input: saved",
		"providers.*.modelOverrides.*.reasoning: saved",
		"providers.*.modelOverrides.*.contextWindow|maxTokens: saved",
		"providers.*.modelOverrides.*.cost: saved",
		"providers.*.modelOverrides.*.cost.input|output|cacheRead|cacheWrite|imageOutput: saved",
		"providers.*.modelOverrides.*.thinkingLevelMap: saved",
		"providers.*.modelOverrides.*.thinkingLevelMap.*: saved",
		"providers.*.modelOverrides.*.promptCache: saved",
		"providers.*.modelOverrides.*.promptCache.short|long: saved",
		"providers.*.modelOverrides.*.inputLimits: saved",
		"providers.*.modelOverrides.*.inputLimits.maxRequestBytes: saved",
		"providers.*.modelOverrides.*.inputLimits.images: saved",
		"providers.*.modelOverrides.*.inputLimits.images.maxPerMessage|maxPerRequest: saved",
		"providers.*.modelOverrides.*.inputLimits.images.resize: saved",
		"providers.*.modelOverrides.*.inputLimits.images.resize.maxWidth|maxHeight|maxBytes: saved",
		"providers.*.modelOverrides.*.inputLimits.images.resize.jpegQuality: saved",
		"providers.*.modelOverrides.*.headers: saved",
		"providers.*.modelOverrides.*.headers.*: named",
		"providers.*.modelOverrides.*.compat: left out",
		"providers.*.modelOverrides.*.samplingParams|samplingParamsByThinkingLevel: left out",
		"providers.*.modelOverrides.*.cost.tiers: left out",
		"mcpServers: saved",
		"mcpServers.*: named",
		"mcpServers.*.type: saved",
		"mcpServers.*.url: fixed, endpoint",
		"mcpServers.*.headers: saved",
		"mcpServers.*.headers.*: fixed, exact",
		"mcpServers.*.enabled: saved",
		"mcpServers.*.exposure: saved",
		"mcpServers.*.toolExposure: saved",
		"mcpServers.*.toolExposure.*: saved",
		"mcpServers.*.description: saved",
		"mcpServers.*.timeout: saved",
		"mcpServers.*.protocol: saved",
		"mcpServers.*.oauth: saved",
		"mcpServers.*.auth: saved",
		"mcpServers.*.oauth.clientSecret: left out",
		"mcpServers.*.oauth.authServerMetadataUrl: left out",
		"mcpServers.*.auth.provider: left out",
		"mcpServers.*.command: left out",
		"mcpServers.*.args: left out",
		"mcpServers.*.cwd: left out",
		"mcpServers.*.env: left out",
	},
}

func TestWordRowLeavesAnOffListStringToTheUserTier(t *testing.T) {
	t.Parallel()
	decide := wordRow("allow", "deny")

	for name, test := range map[string]struct {
		node *configdecode.TransferValue
		want Decision
	}{
		"reviewed word": {
			&configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "allow"}, allow(),
		},
		"off-list word": {
			&configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "someday"}, unreviewed(),
		},
		"empty word": {
			&configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: ""}, unreviewed(),
		},
		"reference": {
			&configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "${MODE}"},
			refuse(ReasonUnauthorizedReference),
		},
		"wrong kind": {
			&configdecode.TransferValue{Kind: configdecode.TransferBool, Scalar: jsonTrue},
			refuse(ReasonValueOutsideDomain),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, test.want, decide(opencode2Policy{}, nil, test.node, nil))
		})
	}
}
