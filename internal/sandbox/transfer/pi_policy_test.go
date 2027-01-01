package transfer

import (
	"sort"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
)

const (
	piSettingsPath = ".pi/agent/settings.json"
	piModelsPath   = ".pi/agent/models.json"
	piMCPPath      = ".pi/agent/mcp.json"

	// piSeedTokenProviderID is a token-shaped provider value the reviewed
	// selector and note tests must keep out of every printed warning.
	piSeedTokenProviderID = "sk-proj-0123456789abcdef0123456789abcdef"
)

// piSeed walks one settings document the way the host seed does.
func piSeed(t *testing.T, document string) TransferResult {
	t.Helper()
	return Transfer(TransferRequest{
		Path: piSettingsPath, Content: []byte(document), Policy: piTransferPolicy(),
		Direction: TransferSeed,
	})
}

// piRefusalTexts renders the walk's refusals, for the reason and meaning pinning
// of the tests below.
func piRefusalTexts(result TransferResult) []string {
	texts := make([]string, 0, len(result.Refusals))
	for _, refusal := range result.Refusals {
		text := strings.Join(refusal.Location, ".") + ": " + string(refusal.Reason)
		if refusal.Meaning != "" {
			text += ": " + refusal.Meaning
		}
		texts = append(texts, text)
	}
	return texts
}

// TestPiPolicyIsRegisteredForItsUnit pins the pi registration: the policy reads
// its settings, provider and MCP files together, and reads no file pi keeps
// outside the unit.
func TestPiPolicyIsRegisteredForItsUnit(t *testing.T) {
	t.Parallel()
	policy, ok := PolicyFor(piPolicyName)

	require.True(t, ok)
	require.Equal(t, piPolicyName, policy.Name())
	require.Equal(t, "1.12.0", policy.HarnessVersion())
	require.True(t, policy.FileSupported(piSettingsPath))
	require.True(t, policy.UnitMember(piSettingsPath))
	require.True(t, policy.FileSupported(piModelsPath))
	require.True(t, policy.UnitMember(piModelsPath))
	require.True(t, policy.FileSupported(piMCPPath))
	require.True(t, policy.UnitMember(piMCPPath))
	require.False(t, policy.UnitMember(".pi/agent/auth.json"))
	require.False(t, policy.UnitMember(".pi/agent/keybindings.json"))
}

// TestPiBuiltinProviderAllowListIsPinnedAndSorted pins the sorted list
// getBuiltinProviders() returns at pi-ai 1.12.0 (the keys of MODELS in its
// dist/models.generated.js), with the built-in tools and extensions beside it.
func TestPiBuiltinProviderAllowListIsPinnedAndSorted(t *testing.T) {
	t.Parallel()
	want := []string{
		"amazon-bedrock", "ant-ling", "anthropic", "azure", "baseten", "cerebras",
		"cloudflare-ai-gateway", "cloudflare-workers-ai", "deepseek", "fireworks",
		"github-copilot", "google", "google-ai-ultra", "google-vertex", "groq",
		"huggingface", "kimi-coding", "meta", "minimax", "minimax-cn", "mistral",
		"moonshotai", "moonshotai-cn", "nvidia", "openai", "openai-codex",
		"opencode", "opencode-go", "openrouter", "qwen-token-plan",
		"qwen-token-plan-cn", "qwen-token-plan-individual",
		"qwen-token-plan-individual-cn", "radius", "together", "typesafe",
		"vercel-ai-gateway", "xai", "xiaomi", "xiaomi-token-plan-ams",
		"xiaomi-token-plan-cn", "xiaomi-token-plan-sgp", "zai", "zai-coding-cn",
	}
	require.True(t, sort.StringsAreSorted(piBuiltinProviders), "the allowlist stays sorted")
	if diff := cmp.Diff(want, piBuiltinProviders); diff != "" {
		t.Errorf("piBuiltinProviders (-want +got):\n%s", diff)
	}
	require.True(t, sort.StringsAreSorted(piBuiltInToolNames))
	require.Len(t, piBuiltInToolNames, 10)
	require.True(t, sort.StringsAreSorted(piBuiltinExtensions))
	require.Len(t, piBuiltinExtensions, 4)
	if diff := cmp.Diff(
		[]string{"bash", "edit", "find", "grep", "ls", "powershell", "read", "write"},
		piStartupTools,
	); diff != "" {
		t.Errorf("piStartupTools (-want +got):\n%s", diff)
	}
}

// TestPiSeedAdmitsTheSettingsItReviews walks the reviewed settings of pi's
// settings reference and pins what the copied document holds of each.
func TestPiSeedAdmitsTheSettingsItReviews(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		document string
		content  string
	}{
		"bools and reviewed words": {
			document: `{"theme":"dark","quietStartup":true,"tuiMode":"fullscreen",` +
				`"fullscreenExitOutput":"resume-hint","fullscreenScrollbar":"always",` +
				`"fullscreenCopyOnSelect":false,"enableSkillCommands":false,` +
				`"showHardwareCursor":true,"hideThinkingBlock":true,"collapseChangelog":true,` +
				`"transport":"websocket","cacheWarming":"off"}`,
			content: `{"theme":"dark","quietStartup":true,"tuiMode":"fullscreen",` +
				`"fullscreenExitOutput":"resume-hint","fullscreenScrollbar":"always",` +
				`"fullscreenCopyOnSelect":false,"enableSkillCommands":false,` +
				`"showHardwareCursor":true,"hideThinkingBlock":true,"collapseChangelog":true,` +
				`"transport":"websocket","cacheWarming":"off"}`,
		},
		"numbers in their reviewed range": {
			document: `{"editorPaddingX":2,"autocompleteMaxVisible":7,"outputPad":1,` +
				`"fullscreenWheelScrollLines":30,"httpIdleTimeoutMs":300000,` +
				`"websocketConnectTimeoutMs":"disabled"}`,
			content: `{"editorPaddingX":2,"autocompleteMaxVisible":7,"outputPad":1,` +
				`"fullscreenWheelScrollLines":30,"httpIdleTimeoutMs":300000,` +
				`"websocketConnectTimeoutMs":"disabled"}`,
		},
		"model selectors of pi's own providers": {
			document: `{"defaultProvider":"anthropic","defaultModel":"claude-opus-4-6",` +
				`"enabledModels":["anthropic/claude-opus-4-6","google/gemini-4-argon"],"defaultThinkingLevel":"high",` +
				`"modelThinkingLevels":{"anthropic/claude-haiku-4-5":"low"}}`,
			content: `{"defaultProvider":"anthropic","defaultModel":"claude-opus-4-6",` +
				`"enabledModels":["anthropic/claude-opus-4-6","google/gemini-4-argon"],"defaultThinkingLevel":"high",` +
				`"modelThinkingLevels":{"anthropic/claude-haiku-4-5":"low"}}`,
		},
		"model terms behind a thinking suffix": {
			document: `{"defaultModel":"anthropic/claude-opus-4-6:high",` +
				`"enabledModels":["anthropic/claude-haiku-4-5:low"]}`,
			content: `{"defaultModel":"anthropic/claude-opus-4-6:high",` +
				`"enabledModels":["anthropic/claude-haiku-4-5:low"]}`,
		},
		"model ids behind colons": {
			document: `{"defaultModel":"qwen3:8b","modelThinkingLevels":{"qwen3:8b":"high"}}`,
			content:  `{"defaultModel":"qwen3:8b","modelThinkingLevels":{"qwen3:8b":"high"}}`,
		},
		"numbers at their reviewed lower bounds": {
			document: `{"editorPaddingX":0,"autocompleteMaxVisible":3,"outputPad":0,"fullscreenWheelScrollLines":1,` +
				`"httpIdleTimeoutMs":0,"branchSummary":{"reserveTokens":0},` +
				`"compaction":{"reserveTokens":9007199254740991,"keepRecentTokens":0,` +
				`"modelOverrides":{"claude-opus-4-6":{"reserveTokens":0,"keepRecentTokens":0}}}}`,
			content: `{"editorPaddingX":0,"autocompleteMaxVisible":3,"outputPad":0,"fullscreenWheelScrollLines":1,` +
				`"httpIdleTimeoutMs":0,"branchSummary":{"reserveTokens":0},` +
				`"compaction":{"reserveTokens":9007199254740991,"keepRecentTokens":0,` +
				`"modelOverrides":{"claude-opus-4-6":{"reserveTokens":0,"keepRecentTokens":0}}}}`,
		},
		"numbers at their reviewed upper bounds": {
			document: `{"editorPaddingX":3,"autocompleteMaxVisible":20,"fullscreenWheelScrollLines":100}`,
			content:  `{"editorPaddingX":3,"autocompleteMaxVisible":20,"fullscreenWheelScrollLines":100}`,
		},
		"exclude markings": {
			document: `{"extensions":["!builtin:*"]}`,
			content:  `{"extensions":["!builtin:*"]}`,
		},
		"a model id of the sibling provider": {
			document: `{"defaultProvider":"openrouter","defaultModel":"meta-llama/llama-3.3-70b-instruct"}`,
			content:  `{"defaultProvider":"openrouter","defaultModel":"meta-llama/llama-3.3-70b-instruct"}`,
		},
		"a narrowed tools list": {
			document: `{"defaultTools":["read"]}`,
			content:  `{"defaultTools":["read"]}`,
		},
		"restrictions": {
			document: `{"images":{"blockImages":true},"defaultProjectTrust":"never",` +
				`"defaultTools":["read","bash","-powershell"],"extensions":["-builtin:mcp"]}`,
			content: `{"images":{"blockImages":true},"defaultProjectTrust":"never",` +
				`"defaultTools":["read","bash","-powershell"],"extensions":["-builtin:mcp"]}`,
		},
		"pi's own extensions": {
			document: `{"extensions":["+builtin:codemode","+builtin:llama.cpp","-builtin:mcp"]}`,
			content:  `{"extensions":["+builtin:codemode","+builtin:llama.cpp","-builtin:mcp"]}`,
		},
		"grouped table settings": {
			document: `{"images":{"autoResize":false},"compaction":{"enabled":false,` +
				`"reserveTokens":4096,"modelOverrides":{"claude-opus-4-6":{"keepRecentTokens":1}}},` +
				`"branchSummary":{"reserveTokens":2048,"skipPrompt":true},` +
				`"retry":{"enabled":false,"maxRetries":5,"baseDelayMs":4000,"maxAgentDelayMs":10,` +
				`"provider":{"timeoutMs":2000,"maxRetries":1,"maxRetryDelayMs":0}},` +
				`"terminal":{"showImages":false,"clearOnShrink":true,"showTerminalProgress":true,` +
				`"imageWidthCells":80,"hyperlinks":true,"images":"iterm2","trueColor":"auto"},` +
				`"markdown":{"codeBlockIndent":"  ","mermaid":"final","showLinkUrls":true},` +
				`"codemode":{"mode":"only","inlineBudget":64},` +
				`"notices":{"cacheMisses":true,"cacheWarming":true,"compactionCosts":false,` +
				`"reasoningDrops":true},"warnings":{"anthropicExtraUsage":true},` +
				`"thinkingBudgets":{"minimal":0,"low":1,"medium":2048.5,"high":4096}}`,
			content: `{"images":{"autoResize":false},"compaction":{"enabled":false,` +
				`"reserveTokens":4096,"modelOverrides":{"claude-opus-4-6":{"keepRecentTokens":1}}},` +
				`"branchSummary":{"reserveTokens":2048,"skipPrompt":true},` +
				`"retry":{"enabled":false,"maxRetries":5,"baseDelayMs":4000,"maxAgentDelayMs":10,` +
				`"provider":{"timeoutMs":2000,"maxRetries":1,"maxRetryDelayMs":0}},` +
				`"terminal":{"showImages":false,"clearOnShrink":true,"showTerminalProgress":true,` +
				`"imageWidthCells":80,"hyperlinks":true,"images":"iterm2","trueColor":"auto"},` +
				`"markdown":{"codeBlockIndent":"  ","mermaid":"final","showLinkUrls":true},` +
				`"codemode":{"mode":"only","inlineBudget":64},` +
				`"notices":{"cacheMisses":true,"cacheWarming":true,"compactionCosts":false,` +
				`"reasoningDrops":true},"warnings":{"anthropicExtraUsage":true},` +
				`"thinkingBudgets":{"minimal":0,"low":1,"medium":2048.5,"high":4096}}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := piSeed(t, test.document)
			require.Empty(t, result.Refusals, piRefusalTexts(result))
			require.Empty(t, result.DroppedState)
			require.JSONEq(t, test.content, string(result.Content))
		})
	}
}

// TestPiSeedDropsItsStateAndSchema walks a document that only holds what pi
// records about its own use and the schema link, so the copy installs empty and
// the report names the state the walk dropped.
func TestPiSeedDropsItsStateAndSchema(t *testing.T) {
	t.Parallel()
	document := `{"$schema":"https://pi.dev/schemas/settings.schema.json",` +
		`"lastChangelogVersion":"1.12.0","radiusIntroShown":true,` +
		`"extensionChangelogVersions":{"codemode":"1.12.0"},"deviceId":"d","trackingId":"t"}`

	result := piSeed(t, document)

	require.Empty(t, result.Refusals)
	// The dropped paths follow readback.PiSettingsStateKeys, sorted.
	if diff := cmp.Diff([][]string{
		{"deviceId"},
		{"extensionChangelogVersions"},
		{"lastChangelogVersion"},
		{"radiusIntroShown"},
		{"trackingId"},
	}, result.DroppedState); diff != "" {
		t.Errorf("DroppedState (-want +got):\n%s", diff)
	}
	require.JSONEq(t, `{}`, string(result.Content))
}

// TestPiSeedDropsOnlyTheStateItHolds pins that a partial state set is dropped
// whole and named once.
func TestPiSeedDropsOnlyTheStateItHolds(t *testing.T) {
	t.Parallel()
	result := piSeed(t, `{"lastChangelogVersion":"1.12.0","quietStartup":true}`)

	require.Empty(t, result.Refusals)
	require.Equal(t, [][]string{{"lastChangelogVersion"}}, result.DroppedState)
	require.JSONEq(t, `{"quietStartup":true}`, string(result.Content))
}

// TestPiSeedRefusesTheHostSettingsThatRunOrLeak pins what pi's settings hold
// that a host copy may run or leak through: nothing of it is copied, and the
// refusal names its meaning, never a value.
func TestPiSeedRefusesTheHostSettingsThatRunOrLeak(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		document string
		refusals []string
	}{
		"packages": {
			document: `{"packages":["npm:@example/pi-tools@1.0.0"]}`,
			refusals: []string{"packages: value-outside-domain: runs pi packages; install them in the sandbox"},
		},
		"proxy": {
			document: `{"httpProxy":"http://proxy.example:8080"}`,
			refusals: []string{"httpProxy: value-outside-domain: sends model requests and keys through a proxy"},
		},
		"legacy keys": {
			document: `{"apiKeys":{"openai":"sk-host-key"},"sessionDir":"/host/sessions"}`,
			refusals: []string{
				"apiKeys: value-outside-domain: store keys as secrets, not in settings",
				"sessionDir: value-outside-domain: points sessions at a host path",
			},
		},
		"shell settings": {
			document: `{"externalEditor":"code -w","shellPath":"/bin/zsh",` +
				`"shellCommandPrefix":"env FOO=1","npmCommand":["npm","--silent"],` +
				`"selfUpdateCommand":["npm","update","-g"]}`,
			refusals: []string{
				"externalEditor: value-outside-domain: opens an editor on your host; set it in the sandbox",
				"shellPath: value-outside-domain: runs a host shell binary; set it in the sandbox",
				"shellCommandPrefix: value-outside-domain: prepends it to every shell command; set it in the sandbox",
				"npmCommand: value-outside-domain: runs a host npm program; set it in the sandbox",
				"selfUpdateCommand: value-outside-domain: runs a host npm program; set it in the sandbox",
			},
		},
		"local trees": {
			document: `{"prompts":["prompts/"],"themes":["themes/"],"skills":["skills/"]}`,
			refusals: []string{
				"prompts: value-outside-domain: names host paths; agents-sandbox copies the prompt tree itself",
				"themes: value-outside-domain: names host paths; agents-sandbox copies the theme tree itself",
				"skills: value-outside-domain: names host skill paths; agents-sandbox copies the skill tree itself",
			},
		},
		"foreign extensions": {
			document: `{"extensions":["./extensions/notify.ts","+builtin:codemode","-builtin:mcp"]}`,
			refusals: []string{
				"extensions: value-outside-domain: loads extension code nobody reviewed; add it in the sandbox",
			},
		},
		"wrong types": {
			document: `{"theme":true,"defaultProvider":7,"packages":"npm-only",` +
				`"defaultTools":"read","extensions":null,"skills":true,` +
				`"enabledModels":"anthropic/claude-opus-4-6"}`,
			refusals: []string{
				"theme: value-outside-domain",
				"defaultProvider: value-outside-domain",
				"packages: value-outside-domain: runs pi packages; install them in the sandbox",
				"defaultTools: value-outside-domain",
				"extensions: value-outside-domain",
				"skills: value-outside-domain",
				"enabledModels: value-outside-domain",
			},
		},
		"model terms of the wrong shape": {
			document: `{"defaultModel":"claude opus","defaultThinkingLevel":"insane",` +
				`"modelThinkingLevels":{"corp":"mega"},` +
				`"enabledModels":["/no-provider","gpt-5:crazy"]}`,
			refusals: []string{
				"defaultModel: value-outside-domain",
				"defaultThinkingLevel: unsupported-path",
				"modelThinkingLevels.corp: unsupported-path",
				"enabledModels: value-outside-domain",
			},
		},
		"a token-shaped model name": {
			document: `{"defaultModel":"abcdef0123456789abcdef0123456789abcdef"}`,
			refusals: []string{"defaultModel: value-outside-domain"},
		},
		"a token-shaped model name behind a colon": {
			document: `{"defaultModel":"qwen3:abcdef0123456789abcdef0123456789abcdef"}`,
			refusals: []string{"defaultModel: value-outside-domain"},
		},
		"a token-shaped list entry behind a colon": {
			document: `{"enabledModels":["anthropic/qwen3:abcdef0123456789abcdef0123456789abcdef"]}`,
			refusals: []string{"enabledModels: value-outside-domain"},
		},
		"a token-shaped thinking key behind a colon": {
			document: `{"modelThinkingLevels":{"anthropic/qwen3:abcdef0123456789abcdef0123456789abcdef":"high"}}`,
			refusals: []string{"modelThinkingLevels.<key 1>: unsupported-path"},
		},
		"a pattern as a default model": {
			document: `{"defaultModel":"gpt-*"}`,
			refusals: []string{
				"defaultModel: value-outside-domain: pi reads defaultModel as one exact model id, never a pattern",
			},
		},
		"foreign +extensions": {
			document: `{"extensions":["+corp"]}`,
			refusals: []string{
				"extensions: value-outside-domain: loads extension code nobody reviewed; add it in the sandbox",
			},
		},
		"bare built-in extensions": {
			document: `{"extensions":["builtin:mcp"]}`,
			refusals: []string{
				"extensions: value-outside-domain: loads extension code nobody reviewed; add it in the sandbox",
			},
		},
		"model entries of the wrong shape": {
			document: `{"enabledModels":["corp/model@latest"]}`,
			refusals: []string{"enabledModels: value-outside-domain"},
		},
		"a list entry without a provider segment": {
			document: `{"enabledModels":["/no-provider"]}`,
			refusals: []string{"enabledModels: value-outside-domain"},
		},
		"a token-shaped list entry": {
			document: `{"enabledModels":["0a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4"]}`,
			refusals: []string{"enabledModels: value-outside-domain"},
		},
		"numbers over their reviewed bounds": {
			document: `{"outputPad":2,"editorPaddingX":4,"autocompleteMaxVisible":21,"fullscreenWheelScrollLines":101,` +
				`"compaction":{"reserveTokens":9007199254740992}}`,
			refusals: []string{
				"outputPad: value-outside-domain",
				"editorPaddingX: value-outside-domain",
				"autocompleteMaxVisible: value-outside-domain",
				"fullscreenWheelScrollLines: value-outside-domain",
				"compaction.reserveTokens: value-outside-domain",
			},
		},
		"numbers under their reviewed bounds": {
			document: `{"outputPad":-1,"editorPaddingX":-1,"autocompleteMaxVisible":2,"fullscreenWheelScrollLines":0,` +
				`"httpIdleTimeoutMs":-1,"branchSummary":{"reserveTokens":-1},` +
				`"compaction":{"reserveTokens":-1,"modelOverrides":{"claude-opus-4-6":{"keepRecentTokens":-1}}}}`,
			refusals: []string{
				"outputPad: value-outside-domain",
				"editorPaddingX: value-outside-domain",
				"autocompleteMaxVisible: value-outside-domain",
				"fullscreenWheelScrollLines: value-outside-domain",
				"httpIdleTimeoutMs: value-outside-domain",
				"branchSummary.reserveTokens: value-outside-domain",
				"compaction.reserveTokens: value-outside-domain",
				"compaction.modelOverrides.claude-opus-4-6.keepRecentTokens: value-outside-domain",
			},
		},
		"a reference in a plain string": {
			document: `{"markdown":{"codeBlockIndent":"${piSecretsToken}"}}`,
			refusals: []string{"markdown.codeBlockIndent: unauthorized-reference"},
		},
		"a reference at the project-trust row": {
			document: `{"defaultProjectTrust":"${MSB_NOT_THERE}"}`,
			refusals: []string{"defaultProjectTrust: unauthorized-reference"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := piSeed(t, test.document)
			if diff := cmp.Diff(test.refusals, piRefusalTexts(result)); diff != "" {
				t.Errorf("refusals (-want +got):\n%s", diff)
			}
		})
	}
}

// TestPiSeedRefusesTheSharedSessionDestination pins that the shared key gets no
// decision at all: the transfer's shape rules refuse a bare word under a key
// their Session marker names, so the import lists it as excluded and copies
// nothing of it, whatever its value is.
func TestPiSeedRefusesTheSharedSessionDestination(t *testing.T) {
	t.Parallel()
	for _, document := range []string{`{"sessionShareDestination":"gist"}`, `{"sessionShareDestination":"auto"}`} {
		result := piSeed(t, document)
		require.Equal(t, []string{"sessionShareDestination: excluded-path"}, piRefusalTexts(result), document)
		require.Empty(t, result.Content)
		require.Empty(t, result.Declarable,
			"the shared key is not authorizable: agents-sandbox refuses it rather than asking")
	}
}

// TestPiSeedAsksAboutTheSettingsNobodyReviewed walks the settings agents-sandbox
// has not reviewed, which the import asks about and never takes silently.
func TestPiSeedAsksAboutTheSettingsNobodyReviewed(t *testing.T) {
	t.Parallel()
	for name, document := range map[string]string{
		"a custom provider":                   `{"defaultProvider":"corp"}`,
		"a custom model":                      `{"defaultModel":"corp/claude"}`,
		"a model beside a custom provider":    `{"defaultProvider":"corp","defaultModel":"claude-opus-4-6"}`,
		"a custom enabled model":              `{"enabledModels":["corp/model"]}`,
		"a custom thinking key":               `{"modelThinkingLevels":{"corp/model":"high"}}`,
		"a glob thinking key":                 `{"modelThinkingLevels":{"model*":"low"}}`,
		"an empty legacy skills table":        `{"skills":{}}`,
		"a legacy migration key":              `{"queueMode":"one-at-a-time","websockets":false,` + `"showCacheMissNotices":false,"retry":{"maxDelayMs":2000}}`,
		"the legacy skills table":             `{"skills":{"enableSkillCommands":true}}`,
		"an unreviewed tool name":             `{"defaultTools":["read","bash","journeys-search"]}`,
		"an unqualified enabled model":        `{"enabledModels":["stub"]}`,
		"a glob enabled model":                `{"enabledModels":["claude-*"]}`,
		"an unqualified enabled model suffix": `{"enabledModels":["stub:low"]}`,
		"a word at a number-or-word row":      `{"fullscreenWheelScrollLines":"duck"}`,
		"an opaque theme":                     `{"theme":"a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4"}`,
		"an opaque indent":                    `{"markdown":{"codeBlockIndent":"a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4"}}`,
		"an opaque override key":              `{"compaction":{"modelOverrides":{"a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4":{"keepRecentTokens":1}}}}`,
		"an off-list preference":              `{"tuiMode":"someday"}`,
		"an off-list theme":                   `{"theme":"MyTheme"}`,
		"an off-list value":                   `{"compaction":{"enabled":true,"reserveTokens":16384,"experimentalFlags":1}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := piSeed(t, document)
			// Without a terminal, an unreviewed setting refuses the walk: the
			// import asks the user, who then decides setting by setting.
			for _, refusal := range result.Refusals {
				require.Equal(t, ReasonUnsupportedPath, refusal.Reason, piRefusalTexts(result))
				require.Empty(t, result.Content)
			}
			require.NotEmpty(t, piRefusalTexts(result), document)
			require.NotEmpty(t, result.Declarable, document)
		})
	}
}

// TestPiSettingsStateTheirEffect pins the effects of the settings the import
// recommends or leaves out, judged against pi's own defaults.
func TestPiSettingsStateTheirEffect(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		document  string
		keyPath   []string
		effect    EffectKind
		recommend ImportAdvice
		reason    string
	}{
		"harmless preference": {
			document: `{"tuiMode":"fullscreen"}`, keyPath: []string{"tuiMode"},
			effect: EffectHarmless, recommend: AdviseTakeOver, reason: "",
		},
		"off-list word": {
			document: `{"tuiMode":"someday"}`, keyPath: []string{"tuiMode"},
			effect: EffectUndecided, recommend: AdviseNothing,
			reason: "uses a value agents-sandbox has not reviewed",
		},
		"a restriction": {
			document: `{"images":{"blockImages":true}}`,
			keyPath:  []string{"images", "blockImages"},
			effect:   EffectRestricts, recommend: AdviseTakeOver,
			reason: "pi sends no images to the models",
		},
		"pi's own schema value": {
			document: `{"images":{"blockImages":false}}`,
			keyPath:  []string{"images", "blockImages"},
			effect:   EffectHarmless, recommend: AdviseTakeOver, reason: "",
		},
		"widening trust": {
			document: `{"defaultProjectTrust":"always"}`, keyPath: []string{"defaultProjectTrust"},
			effect: EffectLoosens, recommend: AdviseLeaveOut,
			reason: "project extensions and packages load without asking",
		},
		"pi's own trust": {
			document: `{"defaultProjectTrust":"ask"}`, keyPath: []string{"defaultProjectTrust"},
			effect: EffectHarmless, recommend: AdviseTakeOver, reason: "",
		},
		"narrowing trust": {
			document: `{"defaultProjectTrust":"never"}`, keyPath: []string{"defaultProjectTrust"},
			effect: EffectRestricts, recommend: AdviseTakeOver, reason: "pi never trusts a project directory",
		},
		"analytics": {
			document: `{"enableAnalytics":true}`, keyPath: []string{"enableAnalytics"},
			effect: EffectLoosens, recommend: AdviseLeaveOut, reason: "sends pi's usage data",
		},
		"dropping tools": {
			document: `{"defaultTools":["read","bash","-edit"]}`,
			keyPath:  []string{"defaultTools"},
			effect:   EffectRestricts, recommend: AdviseTakeOver,
			reason: "pi drops tools from the set it starts with",
		},
		"tools without a removal": {
			document: `{"defaultTools":["read","bash","+script"]}`,
			keyPath:  []string{"defaultTools"},
			effect:   EffectHarmless, recommend: AdviseTakeOver, reason: "",
		},
		"a narrowed starting set": {
			document: `{"defaultTools":["read"]}`, keyPath: []string{"defaultTools"},
			effect: EffectRestricts, recommend: AdviseTakeOver,
			reason: "pi starts with only the tools the list names",
		},
		"a plain list of two tools": {
			document: `{"defaultTools":["read","bash"]}`, keyPath: []string{"defaultTools"},
			effect: EffectRestricts, recommend: AdviseTakeOver,
			reason: "pi starts with only the tools the list names",
		},
		"the full starting set spelled plain": {
			document: `{"defaultTools":["bash","edit","find","grep","ls","powershell","read","write"]}`,
			keyPath:  []string{"defaultTools"},
			effect:   EffectHarmless, recommend: AdviseTakeOver, reason: "",
		},
		"activating pi's code execution": {
			document: `{"defaultTools":["read","bash","+codemode"]}`,
			keyPath:  []string{"defaultTools"},
			effect:   EffectLoosens, recommend: AdviseLeaveOut,
			reason: "switches on pi's JavaScript code-execution tool",
		},
		"activating tool search": {
			document: `{"defaultTools":["tool_search"]}`,
			keyPath:  []string{"defaultTools"},
			effect:   EffectLoosens, recommend: AdviseLeaveOut,
			reason: "switches on pi's tool-search tool",
		},
		"activating both inactive tools": {
			document: `{"defaultTools":["codemode","tool_search"]}`,
			keyPath:  []string{"defaultTools"},
			effect:   EffectLoosens, recommend: AdviseLeaveOut,
			reason: "switches on pi's JavaScript code-execution tool and its tool-search tool",
		},
		"switching a built-in extension out": {
			document: `{"extensions":["-builtin:mcp"]}`,
			keyPath:  []string{"extensions"},
			effect:   EffectRestricts, recommend: AdviseTakeOver,
			reason: "pi leaves out built-in extensions it would otherwise load",
		},
		"loading a built-in extension": {
			document: `{"extensions":["+builtin:codemode"]}`,
			keyPath:  []string{"extensions"},
			effect:   EffectHarmless, recommend: AdviseTakeOver, reason: "",
		},
		"a model of pi's own provider": {
			document: `{"defaultModel":"claude-opus-4-6"}`, keyPath: []string{"defaultModel"},
			effect: EffectHarmless, recommend: AdviseTakeOver, reason: "",
		},
		"a model of the sibling provider": {
			document: `{"defaultProvider":"openrouter","defaultModel":"meta-llama/llama-3.3-70b-instruct"}`,
			keyPath:  []string{"defaultModel"},
			effect:   EffectHarmless, recommend: AdviseTakeOver, reason: "",
		},
		"a plain model beside a custom provider": {
			document: `{"defaultProvider":"corp","defaultModel":"claude-opus-4-6"}`, keyPath: []string{"defaultModel"},
			effect: EffectUndecided, recommend: AdviseNothing,
			reason: "names a provider pi does not build in and the models import never adds",
		},
		"a model of another provider": {
			document: `{"defaultModel":"corp/claude"}`, keyPath: []string{"defaultModel"},
			effect: EffectUndecided, recommend: AdviseNothing,
			reason: "names a provider pi does not build in and the models import never adds",
		},
		"a provider outside the allowlist": {
			document: `{"defaultProvider":"corp"}`, keyPath: []string{"defaultProvider"},
			effect: EffectUndecided, recommend: AdviseNothing,
			reason: "names a provider pi does not build in and the models import never adds",
		},
		"pi's own provider selector": {
			document: `{"defaultProvider":"openrouter"}`, keyPath: []string{"defaultProvider"},
			effect: EffectUndecided, recommend: AdviseNothing, reason: "",
		},
		"pi's own enabled models": {
			document: `{"enabledModels":["anthropic/claude-opus-4-6","google/gemini-4-argon"]}`,
			keyPath:  []string{"enabledModels"},
			effect:   EffectHarmless, recommend: AdviseTakeOver, reason: "",
		},
		"an unqualified enabled model": {
			document: `{"enabledModels":["stub"]}`, keyPath: []string{"enabledModels"},
			effect: EffectUndecided, recommend: AdviseNothing,
			reason: "pi resolves it against every provider it has, so agents-sandbox does not review the models it picks",
		},
		"an enabled model of another provider": {
			document: `{"enabledModels":["corp/*","stub"]}`, keyPath: []string{"enabledModels"},
			effect: EffectUndecided, recommend: AdviseNothing,
			reason: "names a provider pi does not build in and the models import never adds",
		},
		"pi's own indent": {
			document: `{"markdown":{"codeBlockIndent":"  "}}`,
			keyPath:  []string{"markdown", "codeBlockIndent"},
			effect:   EffectHarmless, recommend: AdviseTakeOver, reason: "",
		},
		"an indent value nobody reviewed": {
			document: `{"markdown":{"codeBlockIndent":"a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4"}}`,
			keyPath:  []string{"markdown", "codeBlockIndent"},
			effect:   EffectUndecided, recommend: AdviseNothing,
			reason: "uses a value agents-sandbox has not reviewed",
		},
		"a legacy key": {
			document: `{"queueMode":"one-at-a-time"}`, keyPath: []string{"queueMode"},
			effect: EffectUndecided, recommend: AdviseNothing,
			reason: "turns into steeringMode when pi loads it",
		},
		"a reviewed theme": {
			document: `{"theme":"dark"}`, keyPath: []string{"theme"},
			effect: EffectHarmless, recommend: AdviseTakeOver, reason: "",
		},
		"an off-list theme": {
			document: `{"theme":"MyTheme"}`, keyPath: []string{"theme"},
			effect: EffectUndecided, recommend: AdviseNothing,
			reason: "uses a value agents-sandbox has not reviewed",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			effect := settingEffectAt(t, piPolicyName, test.document, test.keyPath...)

			require.Equal(t, test.effect, effect.kind)
			require.Equal(t, test.recommend, effect.recommendation())
			require.Equal(t, test.reason, effect.reason)
		})
	}
}

// TestPiSelectorNotesNameNoTokenValue pins that the note a selector about a
// provider outside the reviewed set carries repeats none of the raw value: the
// value may be an API key, and the summary's value column already decides what
// it may show of it.
func TestPiSelectorNotesNameNoTokenValue(t *testing.T) {
	t.Parallel()
	tokenMustStayUnnamed := func(t *testing.T, document string, keyPath ...string) {
		t.Helper()
		effect := settingEffectAt(t, piPolicyName, document, keyPath...)
		require.Equal(t, EffectUndecided, effect.kind, effect.reason)
		require.True(t, effect.askAlways, effect.reason)
		require.NotContains(t, effect.reason, piSeedTokenProviderID, effect.reason)
	}
	t.Run("a provider outside the allowlist", func(t *testing.T) {
		t.Parallel()
		tokenMustStayUnnamed(t, `{"defaultProvider":"`+piSeedTokenProviderID+`"}`, "defaultProvider")
	})
	t.Run("a model beside a provider outside the allowlist", func(t *testing.T) {
		t.Parallel()
		tokenMustStayUnnamed(t, `{"defaultProvider":"`+piSeedTokenProviderID+`","defaultModel":"stub"}`,
			"defaultModel")
	})
	t.Run("an enabled model of a provider outside the allowlist", func(t *testing.T) {
		t.Parallel()
		tokenMustStayUnnamed(t, `{"enabledModels":["`+piSeedTokenProviderID+`/model"]}`, "enabledModels")
	})
}

// TestPiRowDecisionsJudgeEveryNode pins the decisions that share one row
// helper: each wrong kind of value the walk may hand them refuses, so a value
// pi reads in no reviewed form never lands in the copy.
func TestPiRowDecisionsJudgeEveryNode(t *testing.T) {
	t.Parallel()
	document := piDocument(t, `{"quietStartup":1,"terminal":{"images":true},`+
		`"fullscreenWheelScrollLines":true,"markdown":{"codeBlockIndent":3},"theme":4,`+
		`"defaultProvider":5,"defaultModel":6,"enabledModels":[7],"defaultTools":[8],"extensions":[9],`+
		`"skills":10,"transport":true,"defaultProjectTrust":7}`)
	for name, keyPath := range map[string][]string{
		"number at a bool-or-word row":       {"quietStartup"},
		"number at a bool-false-or-word row": {"terminal", "images"},
		"number at a number-or-word row":     {"fullscreenWheelScrollLines"},
		"number at the plain-string row":     {"markdown", "codeBlockIndent"},
		"number at the theme row":            {"theme"},
		"number at a provider selector":      {"defaultProvider"},
		"number at a model term":             {"defaultModel"},
		"number in a model list":             {"enabledModels"},
		"number in a tools list":             {"defaultTools"},
		"number in a resources list":         {"extensions"},
		"number at the skills row":           {"skills"},
		"boolean at a word-only row":         {"transport"},
		"number at the word-value row":       {"defaultProjectTrust"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			node := lookupMember(document, keyPath...)
			require.NotNil(t, node)
			decision := piTable.decide(keyPath, node, &PolicyContext{Direction: TransferSeed, Document: document})

			require.Equal(t, Refuse, decision.Disposition, "wrong kinds refuse whatever the row holds")
			require.Equal(t, ReasonValueOutsideDomain, decision.Reason)
		})
	}
}

// TestPiUnknownKeyNeedsADecisionButNoVocabularyChange pins the weeds of the
// unknown keys: the deciding row keeps its own reviewed words, so an off-list
// value never gets the reviewed effect.
func TestPiUnknownKeyNeedsADecisionButNoVocabularyChange(t *testing.T) {
	t.Parallel()
	document := piDocument(t, `{"theme":"MyTheme"}`)
	node := lookupMember(document, "theme")

	effect := piTable.effectOf([]string{"theme"}, node, document)

	require.True(t, effect.askAlways, "an off-list word asks at every import")
	require.True(t, effect.withholdsValue, "its value may be a credential, so the line hides it")
}

// piDocument parses one settings document.
func piDocument(t *testing.T, document string) *configdecode.TransferDocument {
	t.Helper()
	parsed, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(document), 1<<20)
	require.NoError(t, err)
	return parsed
}

// TestPiPolicyHelpersJudgeTheValuesTheWalkMayHandThem pins the helper decisions
// and effects the walk reaches only beside a shape its row rejects: the wrong
// kinds, the removal-only and empty list shapes, and pi's legacy table, so
// every branch stays judged.
func TestPiPolicyHelpersJudgeTheValuesTheWalkMayHandThem(t *testing.T) {
	t.Parallel()
	document := piDocument(t, `{"defaultTools":["read"],"enabledModels":["corp/stub"]}`)
	context := &PolicyContext{Direction: TransferSeed, Document: document}
	wrongKind := &configdecode.TransferValue{Kind: configdecode.TransferNumber, Scalar: "1"}

	entries := func(elements ...*configdecode.TransferValue) *configdecode.TransferValue {
		return &configdecode.TransferValue{Kind: configdecode.TransferArray, Elements: elements}
	}
	numberAt := func(scalar string) *configdecode.TransferValue {
		return &configdecode.TransferValue{Kind: configdecode.TransferNumber, Scalar: scalar}
	}
	stringAt := func(scalar string) *configdecode.TransferValue {
		return &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: scalar}
	}
	existingMember := func(key string, value *configdecode.TransferValue) configdecode.TransferMember {
		return configdecode.TransferMember{Key: key, Value: value}
	}

	for name, test := range map[string]struct {
		got  Decision
		want Decision
	}{
		"the bool-false row admits the boolean false": {
			piTable.decide(
				[]string{"terminal", "images"},
				&configdecode.TransferValue{Kind: configdecode.TransferBool, Scalar: jsonFalse},
				&PolicyContext{Document: piDocument(t, `{"terminal":{"images":false}}`)},
			),
			allow(),
		},
		"the bool-false row refuses the boolean true": {
			piTable.decide(
				[]string{"terminal", "images"},
				&configdecode.TransferValue{Kind: configdecode.TransferBool, Scalar: jsonTrue},
				&PolicyContext{Document: piDocument(t, `{"terminal":{"images":true}}`)},
			),
			refuse(ReasonValueOutsideDomain),
		},
		"the bool-false row asks an off-list word": {
			piTable.decide(
				[]string{"terminal", "images"},
				&configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "herring"},
				&PolicyContext{Document: piDocument(t, `{"terminal":{"images":"herring"}}`)},
			),
			unreviewed(),
		},
		"the bool-or-word row refuses a wrong kind": {
			piTable.decide(
				[]string{"defaultProjectTrust"},
				wrongKind,
				&PolicyContext{Document: piDocument(t, `{"defaultProjectTrust":"ask"}`)},
			),
			refuse(ReasonValueOutsideDomain),
		},
		"the bool-false row refuses a wrong kind": {
			piTable.decide(
				[]string{"terminal", "images"},
				wrongKind,
				&PolicyContext{Document: piDocument(t, `{"terminal":{"images":0}}`)},
			),
			refuse(ReasonValueOutsideDomain),
		},
		"the list helper refuses an entry of the wrong kind": {
			piEntryList(entries(wrongKind), nil, piDefaultToolsEntry),
			refuse(ReasonValueOutsideDomain),
		},
		"a list's element decides as its entry": {
			piListDecision([]string{"enabledModels"}, stringAt("corp/model"), context, piModelTermEntry),
			unreviewed(),
		},
		"an unpaired model beside a non-string provider decides by itself": {
			piTable.decide(
				[]string{"defaultModel"}, stringAt("claude-opus-4-6"),
				&PolicyContext{Document: piDocument(t, `{"defaultProvider":7}`)},
			),
			allow(),
		},
		"the list helper refuses a value of the wrong kind at its own path": {
			piListDecision([]string{"defaultTools"}, wrongKind, context, piDefaultToolsEntry),
			refuse(ReasonValueOutsideDomain),
		},
		"the empty tools list drops the tools": {
			func() Decision {
				document := piDocument(t, `{"defaultTools":[]}`)
				return piListDecision([]string{"defaultTools"}, lookupMember(document, "defaultTools"),
					&PolicyContext{Document: document}, piDefaultToolsEntry)
			}(),
			allow(),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, test.want, test.got)
		})
	}

	require.True(t, piDropsEntries(entries()), "an empty tools list drops pi's tools")
	require.True(t, piReviewModelKey("qwen3:8b"), "a colon id is one key pi reads per model")
	require.True(t, piReviewModelKey("corp/qwen3:8b"), "a provider file's colon id names a key too")
	require.False(t, piReviewModelKey("corp/model*"), "a thinking key carries no glob")
	require.False(t, piReviewModelKey("a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4"), "a token-shaped key is no model id")
	require.False(t, piReviewModelKey("qwen3:a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4"),
		"a token-shaped key behind a colon is no model id")
	require.False(t, piReviewModelKey("corp/qwen3:a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4"),
		"a token-shaped key behind a colon and a provider is no model id")

	require.Equal(t, undecided, piSkillsEffect(nil, wrongKind, nil))
	require.True(t, piSkillsEffect(
		nil,
		&configdecode.TransferValue{Kind: configdecode.TransferObject, Members: []configdecode.TransferMember{
			existingMember(
				"enableSkillCommands",
				&configdecode.TransferValue{Kind: configdecode.TransferBool, Scalar: jsonTrue},
			),
		}},
		nil,
	).askAlways, "the legacy table asks at every import")

	require.Equal(t, undecided, piProviderEffect(nil, wrongKind, nil))
	require.Equal(
		t,
		piCustomProviderNote(),
		piEnabledModelsEffect(nil, lookupMember(document, "enabledModels"), nil),
		"a custom provider among the entries asks at every import",
	)
	provider, names := piUnnamedProviderOf(entries(wrongKind), nil)
	require.False(t, names, "a non-string entry names no provider")
	require.Empty(t, provider)
	provider, names = piUnnamedProviderOf(entries(), nil)
	require.False(t, names, "an empty list names no provider")
	require.Empty(t, provider)
	provider, names = piUnnamedProviderOf(entries(stringAt("corp/model")), nil)
	require.True(t, names, "the first provider an element names outside the allowlist decides")
	require.Equal(t, "corp", provider)
	provider, names = piUnnamedProviderOf(entries(wrongKind, stringAt("corp/model")), nil)
	require.True(t, names, "a wrong-kind entry is skipped, not the end of the scan")
	require.Equal(t, "corp", provider)

	require.NotNil(t, piTransferPolicy().(tabledPolicy).table().rows)

	require.Equal(t, harmless, piEnabledModelsEffect(nil, entries(wrongKind), nil),
		"a wrong-kind entry is the walk's to refuse, so the effect judges none of it")
	require.Equal(t, harmless, piEnabledModelsEffect(nil, entries(numberAt("corp/model")), nil),
		"a wrong-kind entry is the walk's to refuse, so the effect judges none of it, one it names either")
	require.Equal(t, harmless, piDefaultModelEffect(nil, wrongKind, piDocument(t, `{"defaultProvider":"corp"}`)),
		"a wrong-kind value is the walk's to refuse, so the effect judges none of it")
	require.Equal(t, harmless, piDefaultToolsEffect(nil, entries(wrongKind), nil),
		"a wrong-kind entry is the walk's to refuse, so the effect judges none of it")
	require.Equal(t, harmless, piDefaultToolsEffect(nil, entries(numberAt("+codemode")), nil),
		"a wrong-kind entry is the walk's to refuse, so the effect judges none of it, itself named either")
	require.Equal(t, harmless, piDefaultToolsEffect(nil, entries(numberAt("-1")), nil),
		"a wrong-kind entry is the walk's to refuse, so the effect judges none of it, a removal either")
	require.Equal(t, harmless, piExtensionsEffect(nil, wrongKind, nil),
		"a wrong-kind value is the walk's to refuse, so the effect judges none of it")

	require.Nil(t, piTransferPolicy().SpellingPairs())
	require.Equal(t, CompareNone, piTransferPolicy().Compare([]string{"settings"}))
	require.Equal(t, CompareNone, piTransferPolicy().Compare([]string{"defaultProvider"}))
	require.Equal(t, CompareExact, piTransferPolicy().Compare([]string{"defaultProjectTrust"}))
	require.Equal(t, CompareExact, piTransferPolicy().Compare([]string{"enableAnalytics"}))
	require.Equal(t, CompareAppend, piTransferPolicy().Compare([]string{"defaultTools"}))
	require.Equal(t, CompareHeld, piTransferPolicy().Compare([]string{"images", "blockImages"}))
	require.True(t, piTransferPolicy().StaticSegment([]string{"compaction", "reserveTokens"}))
	require.False(t, piTransferPolicy().StaticSegment([]string{"modelThinkingLevels", "corp"}))
	require.True(t, piTransferPolicy().UnitMember(piSettingsPath))
}

// piConsentFingerprint is the write-back baseline fingerprint of the unit
// members in content, for the consent guards' baseline comparison.
func piConsentFingerprint(t *testing.T, content map[string]string) EffectFingerprint {
	t.Helper()
	policy, ok := WriteBackPolicyFor(piPolicyName)
	require.True(t, ok)
	files := make([]UnitFile, 0, len(content))
	for _, member := range policy.UnitFiles() {
		if body, held := content[member]; held {
			files = append(files, UnitFile{Path: member, Content: []byte(body)})
		}
	}
	effect, refusal := UnitEffect(policy, files)
	require.Nil(t, refusal)
	fingerprint, err := FingerprintEffect(policy, effect)
	require.NoError(t, err)
	return fingerprint
}

// TestPiWriteBackConsentsJudgeTheValuesTheWalkMayHandThem pins the guards of
// the save's consent rows: a wrong kind, an unpaired plain model term, a list
// whose qualified entries the baseline already holds, an unqualified thinking
// key, a provider path outside its table, and a plain header each grant no
// consent, while the matching row value still does.
func TestPiWriteBackConsentsJudgeTheValuesTheWalkMayHandThem(t *testing.T) {
	t.Parallel()
	numberAt := func(scalar string) *configdecode.TransferValue {
		return &configdecode.TransferValue{Kind: configdecode.TransferNumber, Scalar: scalar}
	}
	stringAt := func(scalar string) *configdecode.TransferValue {
		return &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: scalar}
	}
	entries := func(elements ...*configdecode.TransferValue) *configdecode.TransferValue {
		return &configdecode.TransferValue{Kind: configdecode.TransferArray, Elements: elements}
	}
	boolAt := func(scalar string) *configdecode.TransferValue {
		return &configdecode.TransferValue{Kind: configdecode.TransferBool, Scalar: scalar}
	}
	consentOf := func(fn rowConsent, keyPath []string, node *configdecode.TransferValue, ctx *PolicyContext) bool {
		_, ok := fn(opencode2Policy{}, keyPath, node, ctx)
		return ok
	}
	baseline := piConsentFingerprint(t, map[string]string{
		piSettingsPath: `{"images":{"blockImages":false}}`,
		piModelsPath:   `{"providers":{"stub":{"baseUrl":"https://stub.example/v1","apiKey":"sk-stub"}}}`,
	})
	acmeDocument := piDocument(t, `{"providers":{"acme":{"baseUrl":"https://llm.example.net/v1"}}}`)
	allowedBaseline := piConsentFingerprint(t, map[string]string{piSettingsPath: `{"images":{"blockImages":true}}`})
	heldContext := &PolicyContext{Baseline: baseline}
	allowedContext := &PolicyContext{Baseline: allowedBaseline}
	emptyDocument := &PolicyContext{Document: piDocument(t, `{}`)}

	// defaultProvider asks about a string value alone.
	require.False(t, consentOf(piDefaultProviderConsent, []string{"defaultProvider"}, numberAt("1"), nil))
	require.True(t, consentOf(piDefaultProviderConsent, []string{"defaultProvider"}, stringAt("acme"), nil))
	// defaultModel asks for a pair pi restores with a provider: a qualified id,
	// or a plain term beside the sibling defaultProvider.
	require.False(t, consentOf(piDefaultModelConsent, []string{"defaultModel"}, numberAt("1"), nil))
	require.False(t, consentOf(piDefaultModelConsent, []string{"defaultModel"}, stringAt("cls-opus"), emptyDocument))
	require.True(t, consentOf(piDefaultModelConsent, []string{"defaultModel"}, stringAt("acme/model"), emptyDocument))
	require.True(t, consentOf(piDefaultModelConsent, []string{"defaultModel"}, stringAt("claude-opus-4-6"),
		&PolicyContext{Document: piDocument(t, `{"defaultProvider":"acme"}`)}))
	// The consent reads the pair's provider out of the reviewed document, so
	// a wrong kind beside one still grants nothing, and neither a context
	// with no document nor one the walk hands none of does.
	require.False(t, consentOf(piDefaultModelConsent, []string{"defaultModel"}, stringAt("corp/model"), nil))
	require.False(t, consentOf(piDefaultModelConsent, []string{"defaultModel"}, stringAt("corp/model"),
		&PolicyContext{}))
	require.False(t, consentOf(piDefaultModelConsent, []string{"defaultModel"}, numberAt("1"),
		&PolicyContext{Document: piDocument(t, `{"defaultProvider":"corp"}`)}))
	// enabledModels asks for a qualified entry the baseline holds none of.
	require.False(t, consentOf(piEnabledModelsConsent, []string{"enabledModels"}, numberAt("1"), nil))
	require.False(t, consentOf(piEnabledModelsConsent, []string{"enabledModels"}, entries(numberAt("1")), nil))
	require.False(t, consentOf(piEnabledModelsConsent, []string{"enabledModels"},
		entries(stringAt("stub/stub")), heldContext))
	require.False(t, consentOf(piEnabledModelsConsent, []string{"enabledModels"}, entries(stringAt("plain")), nil))
	require.True(
		t,
		consentOf(
			piEnabledModelsConsent,
			[]string{"enabledModels"},
			entries(stringAt("stub/stub"), stringAt("acme/model")),
			heldContext,
		),
	)
	// The qualified entries an unreviewed term beside still leaves the user
	// tier's: an entry whose provider the value spells empty and one whose
	// term is outside pi's model grammar grant no consent, while the scan
	// keeps going past a skipped entry and without a baseline names the
	// provider the first unheld entry introduces.
	require.False(t, consentOf(piEnabledModelsConsent, []string{"enabledModels"},
		entries(stringAt("/no-provider")), allowedContext))
	require.False(t, consentOf(piEnabledModelsConsent, []string{"enabledModels"},
		entries(stringAt("stub/-dash")), allowedContext))
	require.False(t, consentOf(piEnabledModelsConsent, []string{"enabledModels"},
		entries(stringAt("plain")), allowedContext))
	require.True(t, consentOf(piEnabledModelsConsent, []string{"enabledModels"},
		entries(stringAt("/no-provider"), stringAt("acme/model")), allowedContext),
		"a skipped entry continues the scan")
	require.True(t, consentOf(piEnabledModelsConsent, []string{"enabledModels"},
		entries(stringAt("acme/model")), nil),
		"a consent the walk hands no baseline for is granted on a named provider")
	// A thinking key asks when it names its provider, never for a plain id.
	require.False(t, consentOf(piThinkingLevelConsent, []string{"modelThinkingLevels", "qwen3:8b"}, nil, nil))
	require.True(t, consentOf(piThinkingLevelConsent, []string{"modelThinkingLevels", "corp/model"}, nil, nil))
	// A tools value asks about an entry the baseline's list does not hold and
	// that does not remove a tool, on the whole list and as the one entry the
	// walk hands beside the list's, while a removal only drops and a list the
	// baseline holds unchanged saves itself.
	emptyTools := &PolicyContext{Baseline: piConsentFingerprint(t, map[string]string{piSettingsPath: `{}`})}
	require.True(t, consentOf(piDefaultToolsConsent, []string{"defaultTools"}, stringAt("read"), emptyTools))
	require.True(t, consentOf(piDefaultToolsConsent, []string{"defaultTools"},
		entries(stringAt("+grep")), emptyTools))
	require.False(t, consentOf(piDefaultToolsConsent, []string{"defaultTools"}, stringAt("-bash"), emptyTools))
	require.False(t, consentOf(piDefaultToolsConsent, []string{"defaultTools"}, numberAt("1"), emptyTools))
	// A wrong-kind entry of the list is the walk's to refuse, so the consent
	// skips it and keeps scanning: a list of one it grants nothing for, and
	// one beside a tool the baseline does not hold asks.
	require.False(t, consentOf(piDefaultToolsConsent, []string{"defaultTools"},
		entries(numberAt("1")), emptyTools))
	require.True(t, consentOf(piDefaultToolsConsent, []string{"defaultTools"},
		entries(numberAt("1"), stringAt("+grep")), emptyTools),
		"a skipped entry continues the scan")
	require.False(t, consentOf(piDefaultToolsConsent, []string{"defaultTools"}, entries(stringAt("read")), nil),
		"the consent reads the baseline, and the walk always hands one")
	heldTools := &PolicyContext{Baseline: piConsentFingerprint(t, map[string]string{
		piSettingsPath: `{"defaultTools":["read"]}`,
	})}
	require.False(t, consentOf(piDefaultToolsConsent, []string{"defaultTools"},
		entries(stringAt("read")), heldTools))
	require.True(t, consentOf(piDefaultToolsConsent, []string{"defaultTools"},
		entries(stringAt("read"), stringAt("+codemode")), heldTools))
	require.False(t, consentOf(piDefaultToolsConsent, []string{"defaultTools"},
		entries(stringAt("read"), stringAt("-bash")), heldTools))
	// The baseline's empty list is pi's empty start: an appended removal
	// re-grounds pi to its default instead of narrowing it, while the unchanged
	// empty list saves itself.
	emptyListTools := &PolicyContext{Baseline: piConsentFingerprint(t, map[string]string{
		piSettingsPath: `{"defaultTools":[]}`,
	})}
	require.True(t, consentOf(piDefaultToolsConsent, []string{"defaultTools"},
		entries(stringAt("-bash")), emptyListTools))
	require.False(t, consentOf(piDefaultToolsConsent, []string{"defaultTools"}, entries(), emptyListTools),
		"the unchanged list saves itself")
	// The fold answers a reordering differently, so it asks: pi applies +name
	// and -name in order.
	modifierTools := &PolicyContext{Baseline: piConsentFingerprint(t, map[string]string{
		piSettingsPath: `{"defaultTools":["+bash","-bash"]}`,
	})}
	require.True(t, consentOf(piDefaultToolsConsent, []string{"defaultTools"},
		entries(stringAt("-bash"), stringAt("+bash")), modifierTools))
	orderedTools := &PolicyContext{Baseline: piConsentFingerprint(t, map[string]string{
		piSettingsPath: `{"defaultTools":["read","bash"]}`,
	})}
	require.True(t, consentOf(piDefaultToolsConsent, []string{"defaultTools"},
		entries(stringAt("bash"), stringAt("read")), orderedTools))
	// A list that holds the baseline's entries and only runs removals after
	// them narrows what pi starts with, so it saves itself.
	require.False(t, consentOf(piDefaultToolsConsent, []string{"defaultTools"},
		entries(stringAt("read"), stringAt("bash"), stringAt("-grep")), orderedTools))
	// Image blocking asks for a baseline-held true that the save switches off.
	require.False(t, consentOf(piImageBlockingConsent, []string{"images", "blockImages"}, numberAt("1"), nil))
	require.False(t, consentOf(piImageBlockingConsent, []string{"images", "blockImages"}, boolAt(jsonTrue), nil))
	require.False(t, consentOf(piImageBlockingConsent, []string{"images", "blockImages"}, boolAt(jsonFalse),
		&PolicyContext{Baseline: piConsentFingerprint(t, map[string]string{piSettingsPath: `{}`})}))
	require.False(
		t,
		consentOf(piImageBlockingConsent, []string{"images", "blockImages"}, boolAt(jsonFalse), heldContext),
	)
	require.True(
		t,
		consentOf(piImageBlockingConsent, []string{"images", "blockImages"}, boolAt(jsonFalse), allowedContext),
	)
	// What the row asks about is the boolean false the baseline holds as
	// true: any other kind, value, or missing context grants none.
	require.False(t, consentOf(piImageBlockingConsent, []string{"images", "blockImages"},
		stringAt("false"), allowedContext))
	require.False(t, consentOf(piImageBlockingConsent, []string{"images", "blockImages"},
		boolAt(jsonTrue), heldContext))
	require.False(t, consentOf(piImageBlockingConsent, []string{"images", "blockImages"},
		boolAt(jsonFalse), nil))
	// The provider and key consents hold only on their own paths.
	require.False(t, consentOf(piNewProviderConsent, []string{"providers"}, nil, nil))
	require.False(t, consentOf(piNewProviderConsent, []string{"modelThinkingLevels", "stub"}, nil, nil))
	require.True(t, consentOf(piNewProviderConsent, []string{"providers", "acme"}, nil, nil))
	require.False(t, consentOf(piNewKeyConsent, []string{"providers", "acme"}, nil, nil))
	require.False(t, consentOf(piNewKeyConsent, []string{"providers", "acme", "headers"}, nil, nil))
	require.True(t, consentOf(piNewKeyConsent, []string{"providers", "acme", "apiKey"}, nil,
		&PolicyContext{Document: piDocument(t, `{"providers":{"acme":{"baseUrl":"https://llm.example.net/v1"}}}`)}))
	require.False(t, consentOf(piNewKeyConsent, []string{"modelThinkingLevels", "stub", "apiKey"}, nil, nil),
		"the key consent holds on the provider paths alone")
	// A plain header, and a server header over an entry the rules review, are
	// the consent's own kinds; a hostless one names no host.
	require.False(t, consentOf(piHeaderConsent, []string{"providers", "acme", "headers", "X-Title"},
		stringAt("agents-sandbox journeys"), &PolicyContext{Document: acmeDocument}))
	require.True(t, consentOf(piHeaderConsent, []string{"providers", "acme", "headers", "Authorization"},
		stringAt("Bearer token"), &PolicyContext{Document: acmeDocument}))
	// The header consent names the host the secret is scoped to: the owner's
	// own endpoint decides, the provider's baseUrl and the server's url
	// respectively, never the other lookup's.
	providerHeaderConsent, ok := piHeaderConsent(
		opencode2Policy{}, []string{"providers", "acme", "headers", "Authorization"}, stringAt("Bearer token"),
		&PolicyContext{Document: acmeDocument},
	)
	require.True(t, ok)
	require.Equal(t, "llm.example.net", providerHeaderConsent.Host, "the provider's baseUrl scopes the secret")
	docsServerDocument := piDocument(t, `{"mcpServers":{"docs":{"url":"https://mcp.example.net/mcp"}}}`)
	mcpHeaderConsent, ok := piHeaderConsent(
		opencode2Policy{}, []string{piMCPServersKey, "docs", "headers", "Authorization"}, stringAt("Bearer token"),
		&PolicyContext{Document: docsServerDocument},
	)
	require.True(t, ok)
	require.Equal(t, "mcp.example.net", mcpHeaderConsent.Host, "the server's url scopes the secret")
	require.False(t, consentOf(piMCPServerConsent, []string{"mcpServers"}, nil, nil))
	require.True(t, consentOf(piMCPServerConsent, []string{"mcpServers", "docs"}, &configdecode.TransferValue{
		Kind: configdecode.TransferObject, Members: []configdecode.TransferMember{
			{Key: piMCPEndpointKey, Value: stringAt("https://mcp.example.net/mcp")},
		},
	}, nil))
	// The integration names the server's url, of the string spelling pi's
	// schema reads: an entry without one, and the entry-beside path's owner,
	// still name no setting for it.
	require.False(t, consentOf(piMCPServerConsent, []string{"providers", "acme"},
		&configdecode.TransferValue{Kind: configdecode.TransferObject, Members: []configdecode.TransferMember{
			{Key: piMCPEndpointKey, Value: stringAt("https://mcp.example.net/mcp")},
		}}, nil))
	urllessServer := &configdecode.TransferValue{
		Kind:    configdecode.TransferObject,
		Members: []configdecode.TransferMember{{Key: "enabled", Value: boolAt(jsonTrue)}},
	}
	urllessConsent, ok := piMCPServerConsent(
		opencode2Policy{}, []string{"mcpServers", "docs"}, urllessServer, nil,
	)
	require.True(t, ok)
	require.Equal(t, Consent{Kind: ConsentMCP, Integration: ""}, urllessConsent)
	serverWithNumberURL := &configdecode.TransferValue{
		Kind:    configdecode.TransferObject,
		Members: []configdecode.TransferMember{{Key: piMCPEndpointKey, Value: numberAt("7")}},
	}
	numberedConsent, ok := piMCPServerConsent(
		opencode2Policy{}, []string{"mcpServers", "docs"}, serverWithNumberURL, nil,
	)
	require.True(t, ok)
	require.Equal(t, Consent{Kind: ConsentMCP, Integration: ""}, numberedConsent)
	// A provider without a reviewed endpoint names no host on its consent.
	consent, ok := piCredentialConsent(
		&PolicyContext{Document: piDocument(t, `{"providers":{"corp":{}}}`)},
		"corp",
		false,
	)
	require.True(t, ok)
	require.Empty(t, consent.Host)
	// The consent names the secret's endpoint host only where the rules
	// review one: a host-gateway baseUrl is no remote endpoint, so it names
	// none.
	gatewayConsent, ok := piCredentialConsent(
		&PolicyContext{
			Document: piDocument(t, `{"providers":{"corp":{"baseUrl":"http://host.microsandbox.internal:8080"}}}`),
		},
		"corp",
		false,
	)
	require.True(t, ok)
	require.Empty(t, gatewayConsent.Host)
}

// TestPiLeftOutRowsRefuseWithoutASaveAndNameTheirLeftOutValueOnOne pins the
// left-out rows: a nil context is no save and keeps the seed refusal, and a
// write-back context is the user-tier value the save names and leaves out.
func TestPiLeftOutRowsRefuseWithoutASaveAndNameTheirLeftOutValueOnOne(t *testing.T) {
	t.Parallel()
	numberAt := func(scalar string) *configdecode.TransferValue {
		return &configdecode.TransferValue{Kind: configdecode.TransferNumber, Scalar: scalar}
	}
	rows := map[string]struct {
		keyPath     []string
		node        *configdecode.TransferValue
		seedRefusal Decision
	}{
		"the skills row refuses its wrong kind": {
			keyPath: []string{"skills"}, node: numberAt("1"), seedRefusal: refuse(ReasonValueOutsideDomain),
		},
		"the packages row refuses with its meaning": {
			keyPath: []string{"packages"}, node: numberAt("1"),
			seedRefusal: refuseOutsideDomain("runs pi packages; install them in the sandbox"),
		},
		"the MCP command row refuses with its meaning": {
			keyPath: []string{"mcpServers", "docs", "args"}, node: numberAt("1"),
			seedRefusal: refuseOutsideDomain(piMCPRunsProgram),
		},
	}
	writeBack := &PolicyContext{Direction: TransferWriteBack}
	leftOut := unreviewed()
	leftOut.LeftOutSetting = true
	for name, testCase := range rows {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, testCase.seedRefusal, piTable.decide(testCase.keyPath, testCase.node, nil),
				"a nil context is no save")
			require.Equal(t, leftOut, piTable.decide(testCase.keyPath, testCase.node, writeBack),
				"a save leaves the value out of the effect and names it")
		})
	}
}

// TestPiProjectTrustRowJudgesItsBaselineWord pins the unknown-word contract of
// pi's project-trust row: a word no context holds, or one the walk hands no
// baseline for, stays the user tier's, and a word the baseline holds the same
// way does that too, so the save names it only beside its change.
// pi's own words and values of the wrong shape refuse or admit before this.
func TestPiProjectTrustRowJudgesItsBaselineWord(t *testing.T) {
	t.Parallel()
	someday := &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "someday"}
	held := EffectFingerprint{}
	digest, err := valueDigest(someday)
	require.NoError(t, err)
	held[pathDigest([]string{"defaultProjectTrust"})] = FingerprintEntry{Value: digest}

	require.Equal(t, unreviewed(), piTable.decide([]string{"defaultProjectTrust"}, someday, nil),
		"a nil context is no save")
	require.Equal(t, unreviewed(), piTable.decide([]string{"defaultProjectTrust"}, someday, &PolicyContext{}),
		"a word the baseline does not hold is the user tier's")
	require.Equal(t, unreviewed(), piTable.decide([]string{"defaultProjectTrust"}, someday,
		&PolicyContext{Direction: TransferWriteBack, Baseline: held}),
		"the unchanged word saves itself as the user tier's")
	// A reference in the word position is never an unreviewed word: the
	// decision rows refuse it as they judge the value, before any baseline
	// lookup, whatever the walk already said about the leaf shape.
	require.Equal(t, refuse(ReasonUnauthorizedReference),
		piProjectTrustDecision([]string{"defaultProjectTrust"},
			&configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "${MSB_NOT_THERE}"}, nil))
}

// TestPiForeignSettingsTablesRefuseOnlyAWriteBackThatChangesThem pins the
// foreign-table refusal: the providers and mcpServers tables pi reads from its
// other files alone refuse a write-back that changes them against the
// baseline, and nothing else does — an import, a nil context, another member
// file, a table the client holds elsewhere, or an unchanged table.
func TestPiForeignSettingsTablesRefuseOnlyAWriteBackThatChangesThem(t *testing.T) {
	t.Parallel()
	baseline := piConsentFingerprint(
		t,
		map[string]string{
			piModelsPath: `{"providers":{"stub":{"baseUrl":"https://stub.example/v1","apiKey":"sk-stub"}}}`,
		},
	)
	changed := lookupMember(
		piDocument(t, `{"providers":{"stub":{"baseUrl":"https://other.example/v1","apiKey":"sk-stub"}}}`),
		"providers",
	)
	require.NotNil(t, changed)
	unchanged := lookupMember(
		piDocument(t, `{"providers":{"stub":{"baseUrl":"https://stub.example/v1","apiKey":"sk-stub"}}}`),
		"providers",
	)

	writeBack := &PolicyContext{Direction: TransferWriteBack, File: piSettingsPath, Baseline: baseline}
	require.True(t, piRefusesForeignSettingsTable(writeBack, []string{"providers"}, changed))
	require.False(t, piRefusesForeignSettingsTable(writeBack, []string{"providers"}, unchanged),
		"the baseline's unchanged table keeps its own rows")
	require.False(t, piRefusesForeignSettingsTable(
		&PolicyContext{Direction: TransferSeed, File: piSettingsPath, Baseline: baseline},
		[]string{"providers"}, changed,
	), "an import never refuses a foreign table's change")
	require.False(t, piRefusesForeignSettingsTable(nil, []string{"providers"}, changed),
		"a nil context is no save")
	require.False(t, piRefusesForeignSettingsTable(writeBack, []string{"defaultTools"}, changed))

	// The tables pi reads from its provider and MCP files alone, and nothing
	// else: a table member and any other path name none, nor the empty path.
	require.False(t, piForeignSettingsTable(nil))
	require.True(t, piForeignSettingsTable([]string{"providers"}))
	require.True(t, piForeignSettingsTable([]string{piMCPServersKey}))
	require.False(t, piForeignSettingsTable([]string{piMCPServersKey, "docs"}))
	require.False(t, piForeignSettingsTable([]string{"defaultTools"}))
}
