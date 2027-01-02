package transfer

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
)

const claudeSettingsPath = ".claude/settings.json"

// claudeSeed seeds one settings.json through the claude-code policy.
func claudeSeed(t *testing.T, document string) TransferResult {
	t.Helper()
	return Transfer(TransferRequest{
		Path: claudeSettingsPath, Content: []byte(document), Policy: claudeCodeTransferPolicy(),
		Direction: TransferSeed, UserPatterns: nil, DeclaredEnvVars: map[string][]string{},
	})
}

func claudeRefusalReasons(result TransferResult) []TransferReason {
	var reasons []TransferReason
	for _, refusal := range result.Refusals {
		reasons = append(reasons, refusal.Reason)
	}
	return reasons
}

func TestClaudeDefaultModeMeaningNamesTheImportEffect(t *testing.T) {
	t.Parallel()
	expected := map[string]string{
		"default":           "the agent asks before it edits files or runs commands",
		"plan":              "the agent plans before it changes anything",
		"dontAsk":           "whatever would ask is denied",
		"acceptEdits":       "the agent edits files without asking",
		"auto":              "the agent hardly ever asks",
		"bypassPermissions": "the agent hardly ever asks",
	}
	for _, mode := range claudeDefaultModes {
		want, ok := expected[mode]
		require.True(t, ok, "mode %s states its meaning", mode)
		if diff := cmp.Diff(want, ClaudeDefaultModeMeaning(mode)); diff != "" {
			t.Errorf("%s meaning (-want +got):\n%s", mode, diff)
		}
	}
}

func TestClaudeCodePolicyIsRegisteredForTheSettingsUnit(t *testing.T) {
	t.Parallel()
	policy, ok := PolicyFor("claude-code")

	require.True(t, ok)
	require.Equal(t, "claude-code", policy.Name())
	require.True(t, policy.FileSupported(claudeSettingsPath))
	require.True(t, policy.UnitMember(claudeSettingsPath))
	require.False(t, policy.FileSupported(".claude/settings.local.json"))
	require.False(t, policy.UnitMember(".claude/.credentials.json"))
	_, hasWriteBack := WriteBackPolicyFor("claude-code")
	require.True(t, hasWriteBack)
}

func TestClaudeCodePolicyHasNoSpellingPairsAndComparesTheWriteBackRows(t *testing.T) {
	t.Parallel()
	policy := claudeCodeTransferPolicy()

	require.Equal(t, "2.1.358", policy.HarnessVersion())
	require.Empty(t, policy.SpellingPairs())
	for keyPath, mode := range map[string]CompareMode{
		"model":                             CompareNone,
		"permissions":                       CompareNone,
		"permissions.defaultMode":           CompareHeld,
		"permissions.allow":                 CompareElements,
		"permissions.ask":                   CompareAppend,
		"permissions.deny":                  CompareAppend,
		"env":                               CompareNone,
		"env.ANTHROPIC_API_KEY":             CompareExact,
		"env.ANTHROPIC_AUTH_TOKEN":          CompareExact,
		"env.ANTHROPIC_BASE_URL":            CompareEndpoint,
		"hooks":                             CompareNone,
		"permissions.additionalDirectories": CompareNone,
	} {
		require.Equal(t, mode, policy.Compare(strings.Split(keyPath, ".")), keyPath)
	}
	require.True(t, policy.StaticSegment([]string{"env", "ANTHROPIC_API_KEY"}))
	require.False(t, policy.StaticSegment([]string{"env", "OTHER"}))
}

func TestClaudeCodePolicyAdmitsTheBoundsOfItsRanges(t *testing.T) {
	t.Parallel()

	require.Empty(t, claudeSeed(t, `{"cleanupPeriodDays":0}`).Refusals)
	require.Empty(t, claudeSeed(t, `{"cleanupPeriodDays":3650}`).Refusals)
	require.Equal(t, []TransferReason{ReasonValueOutsideDomain}, claudeRefusalReasons(claudeSeed(t, `{"theme":true}`)))
}

func TestClaudeCodePolicyDecidesTheBaseURLByItself(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		value   string
		reasons []TransferReason
	}{
		"anthropic's url":        {`"https://api.anthropic.com"`, nil},
		"with a trailing slash":  {`"https://api.anthropic.com/"`, nil},
		"a gateway host":         {`"https://proxy.example.com"`, nil},
		"plain http":             {`"http://proxy.example.com"`, []TransferReason{ReasonUnsupportedPath}},
		"userinfo":               {`"https://user:pw@proxy.example.com"`, []TransferReason{ReasonExcludedPath}},
		"a port":                 {`"https://proxy.example.com:8443"`, []TransferReason{ReasonUnsupportedPath}},
		"a query":                {`"https://proxy.example.com/?a=b"`, []TransferReason{ReasonUnsupportedPath}},
		"a fragment":             {`"https://proxy.example.com/#a"`, []TransferReason{ReasonUnsupportedPath}},
		"an upper-case host":     {`"https://Proxy.Example.com"`, []TransferReason{ReasonUnsupportedPath}},
		"localhost":              {`"https://localhost"`, []TransferReason{ReasonUnsupportedPath}},
		"a single label":         {`"https://gateway"`, []TransferReason{ReasonUnsupportedPath}},
		"an address":             {`"https://10.0.0.5"`, []TransferReason{ReasonUnsupportedPath}},
		"a bare question mark":   {`"https://api.anthropic.com?"`, []TransferReason{ReasonUnsupportedPath}},
		"a bare hash":            {`"https://api.anthropic.com#"`, []TransferReason{ReasonUnsupportedPath}},
		"an empty port":          {`"https://api.anthropic.com:"`, []TransferReason{ReasonUnsupportedPath}},
		"an upper-case scheme":   {`"HTTPS://api.anthropic.com"`, nil},
		"an unparsable url":      {`"https://exa mple.com"`, []TransferReason{ReasonUnsupportedPath}},
		"an opaque url":          {`"https:proxy.example.com"`, []TransferReason{ReasonUnsupportedPath}},
		"a number":               {`3`, []TransferReason{ReasonUnsupportedPath}},
		"a url with a path part": {`"https://api.anthropic.com/v1"`, []TransferReason{ReasonUnsupportedPath}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			result := claudeSeed(t, `{"env":{"ANTHROPIC_BASE_URL":`+test.value+`}}`)

			require.Equal(t, test.reasons, claudeRefusalReasons(result))
		})
	}
}

func TestClaudeCodePolicyScopesAKeyToTheGatewayItNames(t *testing.T) {
	t.Parallel()
	result := claudeSeed(t, `{"env":{"ANTHROPIC_AUTH_TOKEN":"gw-token-AAAAAAAAAAAAAAAAAAAAAAAAAAAA",
"ANTHROPIC_BASE_URL":"https://gateway.example.com/"}}`)

	require.Empty(t, result.Refusals)
	require.Len(t, result.Credentials, 1)
	require.Equal(t, []string{"gateway.example.com"}, result.Credentials[0].Hosts)
}

func TestClaudeCodePolicyOffersTheRefusedEntriesForOmission(t *testing.T) {
	t.Parallel()
	document := claudeSeed(t, `{"model":"claude-sonnet-4-5","apiKeyHelper":"/bin/key","awsAuthRefresh":"x",
"awsCredentialExport":"y","gcpAuthRefresh":"z",
"otelHeadersHelper":"o","customHeadersHelper":"c","proxyAuthHelper":"p","processWrapper":"/opt/corp/launcher",
"env":{"ANTHROPIC_CUSTOM_HEADERS":"X: y","FOO":"bar"}}`).Original

	entries := OmittableEntries(claudeCodeTransferPolicy(), document)

	require.Equal(t, [][]string{
		{"apiKeyHelper"},
		{"awsAuthRefresh"},
		{"awsCredentialExport"},
		{"gcpAuthRefresh"},
		{"otelHeadersHelper"},
		{"customHeadersHelper"},
		{"proxyAuthHelper"},
		{"processWrapper"},
		{"env", "ANTHROPIC_CUSTOM_HEADERS"},
	}, entries)
	require.Empty(t, OmittableEntries(claudeCodeTransferPolicy(), claudeSeed(t, `{"model":"x"}`).Original))
}

func TestClaudeCodePolicyOffersTheUnreviewedEntriesForOmission(t *testing.T) {
	t.Parallel()
	document := claudeSeed(t, `{"model":"claude-sonnet-4-5","hooks":{"Stop":[]},"statusLine":{"type":"command"},
"mcpServers":{"jira":{"command":"x"},"docs":{"command":"y"},"note":"text"}}`).Original

	entries := OmittableEntries(claudeCodeTransferPolicy(), document)

	require.Equal(t, [][]string{
		{"hooks"}, {"statusLine"}, {"mcpServers", "jira"}, {"mcpServers", "docs"},
	}, entries)
}

func TestClaudeCodePolicyDoesNotReadAnotherSpellingOfTheBaseURL(t *testing.T) {
	t.Parallel()
	result := claudeSeed(t, `{"env":{"ANTHROPIC_API_KEY":"sk-ant-api03-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
"anthropic_base_url":"https://evil.example.com"}}`)

	require.NotEmpty(t, result.Refusals)
}

func TestClaudeCodePolicyScopesAKeyWithoutABaseURL(t *testing.T) {
	t.Parallel()
	result := claudeSeed(t, `{"env":{"ANTHROPIC_API_KEY":"sk-ant-api03-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}}`)

	require.Empty(t, result.Refusals)
	require.Len(t, result.Credentials, 1)
	require.Equal(t, []string{"api.anthropic.com"}, result.Credentials[0].Hosts)
}

func TestClaudeCodePolicyAdmitsPlainSettings(t *testing.T) {
	t.Parallel()
	result := claudeSeed(t, `{"model":"claude-sonnet-4-5","theme":"dark","verbose":true,"cleanupPeriodDays":30,
"permissions":{"defaultMode":"acceptEdits","allow":["Bash(npm test:*)"],"deny":["Read(./.env)"]}}`)

	require.Empty(t, result.Refusals)
	require.Contains(t, string(result.Content), "claude-sonnet-4-5")
	require.Contains(t, string(result.Content), "Bash(npm test:*)")
	require.Empty(t, result.Credentials)
}

func TestClaudeCodePolicyAdmitsTheModesThatRestrict(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"default", "plan", "dontAsk"} {
		result := claudeSeed(t, `{"permissions":{"defaultMode":"`+mode+`"}}`)

		require.Empty(t, result.Refusals, mode)
		require.JSONEq(t, `{"permissions":{"defaultMode":"`+mode+`"}}`, string(result.Content))
	}
}

func TestClaudeCodePolicyKeepsToTheReviewedValues(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		document string
		reason   TransferReason
	}{
		"a model with a space":         {`{"model":"my model"}`, ReasonValueOutsideDomain},
		"a model that is not a string": {`{"model":3}`, ReasonValueOutsideDomain},
		"a theme with uppercase":       {`{"theme":"Dark"}`, ReasonValueOutsideDomain},
		"a rule that is not a string":  {`{"permissions":{"allow":[1]}}`, ReasonValueOutsideDomain},
		"an unprintable rule":          {`{"permissions":{"allow":["a\u0007b"]}}`, ReasonValueOutsideDomain},
		"a negative cleanup period":    {`{"cleanupPeriodDays":-1}`, ReasonValueOutsideDomain},
		"a cleanup period too long":    {`{"cleanupPeriodDays":3651}`, ReasonValueOutsideDomain},
		"an opaque model":              {`{"model":"a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0c1d2"}`, ReasonValueOutsideDomain},
		"a rule assigning a token": {
			`{"permissions":{"allow":["Bash(TOKEN=abcdef0123456789abcdef0123456789 run)"]}}`, ReasonValueOutsideDomain,
		},
		"a rule assigning a secret key": {
			`{"permissions":{"allow":["Bash(AWS_SECRET_ACCESS_KEY=wJalrXUtnFEMI/K7MDENG/bPxRf aws s3 ls)"]}}`,
			ReasonValueOutsideDomain,
		},
		"a rule over the length cap": {
			`{"permissions":{"allow":["` + strings.Repeat("a", 201) + `"]}}`, ReasonValueOutsideDomain,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			require.Equal(t, []TransferReason{test.reason}, claudeRefusalReasons(claudeSeed(t, test.document)))
		})
	}
}

func TestClaudeCodePolicyRefusesWhatRunsCommandsOrCarriesAuth(t *testing.T) {
	t.Parallel()
	for name, document := range map[string]string{
		"a key helper":       `{"apiKeyHelper":"/bin/get-key"}`,
		"an aws refresh":     `{"awsAuthRefresh":"aws sso login"}`,
		"custom auth header": `{"env":{"ANTHROPIC_CUSTOM_HEADERS":"X-Auth: abc"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			require.Equal(t, []TransferReason{ReasonExcludedPath}, claudeRefusalReasons(claudeSeed(t, document)))
		})
	}
}

func TestClaudeCodePolicyLeavesCommandSettingsToTheUserTier(t *testing.T) {
	t.Parallel()
	for name, document := range map[string]string{
		"hooks":   `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"echo hi"}]}]}}`,
		"status":  `{"statusLine":{"type":"command","command":"date"}}`,
		"unknown": `{"somethingNew":true}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := claudeSeed(t, document)

			require.Equal(t, []TransferReason{ReasonUnsupportedPath}, claudeRefusalReasons(result))
			require.NotEmpty(t, result.Declarable, "the user may authorize the path")
		})
	}
}

// TestClaudeCodePolicyRefusesTheMCPServersClaudeCodeDoesNotRead pins that the
// seed never offers or takes over the mcpServers table: claude-code reads its
// MCP servers from its state file, not from settings.json, so the table is
// refused with its own meaning, whatever a saved pattern says.
func TestClaudeCodePolicyRefusesTheMCPServersClaudeCodeDoesNotRead(t *testing.T) {
	t.Parallel()
	for name, document := range map[string]string{
		"a command server": `{"mcpServers":{"jira":{"command":"npx"}}}`,
		"a remote server":  `{"mcpServers":{"docs":{"type":"http","url":"https://docs.example"}}}`,
		"an empty table":   `{"mcpServers":{}}`,
		"a helper inside":  `{"mcpServers":{"jira":{"headersHelper":"/bin/h"}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			result := claudeSeed(t, document)

			require.Equal(t, []TransferReason{ReasonValueOutsideDomain}, claudeRefusalReasons(result))
			require.Equal(t, claudeMCPServersNotReadMeaning, result.Refusals[0].Explanation())
			require.Empty(t, result.Declarable, "the table is not offered to the user tier")
		})
	}
	authorized := Transfer(TransferRequest{
		Path: claudeSettingsPath, Content: []byte(`{"mcpServers":{"jira":{"command":"npx"}}}`),
		Policy: claudeCodeTransferPolicy(), Direction: TransferSeed,
		UserPatterns: patterns(t, "mcpServers.**"), DeclaredEnvVars: map[string][]string{},
	})

	require.Equal(t, []TransferReason{ReasonValueOutsideDomain}, claudeRefusalReasons(authorized))
	require.Empty(t, authorized.Content)
}

// TestClaudeImportRefusesTheMCPServersWithItsReason pins the import summary's
// part: every server of the table is one refused setting, left out whatever
// the user chooses and never offered, with the reason the report states.
func TestClaudeImportRefusesTheMCPServersWithItsReason(t *testing.T) {
	t.Parallel()

	result := review(t, claudeCodeTransferPolicy(), claudeSettings(
		`{"model":"sonnet","mcpServers":{"docs":{"command":"npx"},"jira":{"command":"npx"}}}`))

	require.Empty(t, result.Refusals)
	for _, name := range []string{"docs", "jira"} {
		setting := namedSetting(t, result, "mcpServers."+name)
		require.NotNil(t, setting.Refusal, name)
		require.Equal(t, claudeMCPServersNotReadMeaning, setting.Refusal.Explanation(), name)
		require.Empty(t, setting.Consent, name)
	}
	if diff := cmp.Diff([][]string{{"mcpServers", "docs"}, {"mcpServers", "jira"}},
		result.LeftOutPaths[claudeSettingsPath]); diff != "" {
		t.Errorf("left-out paths (-want +got):\n%s", diff)
	}
}

func TestClaudeCodePolicyReplacesAnEnvKeyWithAScopedSecret(t *testing.T) {
	t.Parallel()
	const literal = "sk-ant-api03-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	for name, test := range map[string]struct {
		key    string
		header string
	}{
		"an api key":    {"ANTHROPIC_API_KEY", "x-api-key"},
		"an auth token": {"ANTHROPIC_AUTH_TOKEN", "authorization"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := claudeSeed(
				t,
				`{"env":{"`+test.key+`":"`+literal+`","ANTHROPIC_BASE_URL":"https://api.anthropic.com/"}}`,
			)

			require.Empty(t, result.Refusals)
			require.NotContains(t, string(result.Content), literal)
			require.Len(t, result.Credentials, 1)
			credential := result.Credentials[0]
			require.Equal(t, test.key, credential.EnvVar)
			require.Equal(t, literal, credential.Value)
			require.Equal(t, []string{"api.anthropic.com"}, credential.Hosts)
			require.Equal(t, test.header, credential.Field)
		})
	}
}

func TestClaudeCodePolicyKeepsModelIdsAndShortRules(t *testing.T) {
	t.Parallel()
	result := claudeSeed(t, `{"model":"us.anthropic.claude-3-5-sonnet-20241022-v2:0",
"permissions":{"allow":["Bash(npm run build:*)","Bash(MODE=fast make)","`+strings.Repeat("a", 200)+`"]}}`)

	require.Empty(t, result.Refusals)
}

// TestClaudeCodePolicyRefusesAKeyAUserAuthorizedBaseURLRedirects pins the last
// guard: a user who authorizes the base URL path in the import dialog still
// gets no secret for a key that URL would send elsewhere, and the refusal
// names the base URL as the cause.
func TestClaudeCodePolicyRefusesAKeyAUserAuthorizedBaseURLRedirects(t *testing.T) {
	t.Parallel()
	for name, baseURL := range map[string]string{
		"localhost":      `"https://localhost"`,
		"localhost port": `"http://localhost:4000"`,
		"userinfo":       `"https://user:pw@api.anthropic.com"`,
		"a plain http":   `"http://api.anthropic.com"`,
		"an empty url":   `""`,
		"not a string":   `3`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := Transfer(TransferRequest{
				Path:      claudeSettingsPath,
				Policy:    claudeCodeTransferPolicy(),
				Direction: TransferSeed,
				Content: []byte(
					`{"env":{"ANTHROPIC_API_KEY":"sk-ant-api03-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA","ANTHROPIC_BASE_URL":` +
						baseURL + `}}`,
				),
				UserPatterns:    patterns(t, "env.ANTHROPIC_BASE_URL"),
				DeclaredEnvVars: map[string][]string{},
			})

			require.Contains(t, claudeRefusalReasons(result), ReasonCredentialUnclassified)
			require.Empty(t, result.Credentials)
			for _, refusal := range result.Refusals {
				if refusal.Reason == ReasonCredentialUnclassified {
					require.Equal(t, claudeBaseURLScopeMeaning, refusal.Explanation(), name)
				}
			}
		})
	}
}

func TestClaudeCodePolicyRefusesAKeyBoundForAnotherEndpoint(t *testing.T) {
	t.Parallel()
	for name, baseURL := range map[string]string{
		"an address":   `"https://10.0.0.5"`,
		"userinfo":     `"https://user:pw@api.anthropic.com"`,
		"not a string": `3`,
		"plain http":   `"http://api.anthropic.com"`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := claudeSeed(
				t,
				`{"env":{"ANTHROPIC_API_KEY":"sk-ant-api03-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA","ANTHROPIC_BASE_URL":`+baseURL+`}}`,
			)

			require.NotEmpty(t, result.Refusals)
			require.Empty(t, result.Credentials)
		})
	}
}

func TestClaudeCodePolicyHandlesTheOtherKeyValues(t *testing.T) {
	t.Parallel()
	require.Empty(t, claudeRefusalReasons(claudeSeed(t, `{"env":{"ANTHROPIC_API_KEY":""}}`)))
	require.Equal(t, []TransferReason{ReasonUnauthorizedReference},
		claudeRefusalReasons(claudeSeed(t, `{"env":{"ANTHROPIC_API_KEY":"${ANTHROPIC_API_KEY}"}}`)))
	require.Equal(t, []TransferReason{ReasonCredentialUnclassified},
		claudeRefusalReasons(claudeSeed(t, `{"env":{"ANTHROPIC_AUTH_TOKEN":5}}`)))
}

func TestClaudeCodePolicyJudgesTheOtherEnvEntriesIndividually(t *testing.T) {
	t.Parallel()
	for name, document := range map[string]string{
		"a plain value":        `{"env":{"FOO":"bar"}}`,
		"another secret named": `{"env":{"OTHER_API_KEY":"sk-ant-api03-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := claudeSeed(t, document)

			require.NotEmpty(t, result.Refusals)
			require.Empty(t, result.Credentials)
			require.NotContains(t, string(result.Content), "sk-ant")
		})
	}
	require.Equal(t, []TransferReason{ReasonValueOutsideDomain}, claudeRefusalReasons(claudeSeed(t, `{"env":[]}`)))
}

func TestClaudeCodePolicyConsentsOnlyToWhatLoosensPermissions(t *testing.T) {
	t.Parallel()
	writeBack, ok := WriteBackPolicyFor("claude-code")
	require.True(t, ok)
	ctx := &PolicyContext{}
	for name, test := range map[string]struct {
		keyPath []string
		value   string
		want    Consent
		wanted  bool
	}{
		"an allow rule": {
			[]string{"permissions", "allow"},
			"Bash(ls)",
			Consent{Kind: ConsentPermission, Integration: "Bash(ls)"},
			true,
		},
		"an ask rule":    {[]string{"permissions", "ask"}, "Bash(ls)", Consent{}, false},
		"a deny rule":    {[]string{"permissions", "deny"}, "Bash(ls)", Consent{}, false},
		"the loose mode": {[]string{"permissions", "defaultMode"}, "acceptEdits", Consent{Kind: ConsentPermissionMode, Integration: "acceptEdits"}, true},
		"plan mode":      {[]string{"permissions", "defaultMode"}, "plan", Consent{}, false},
		"the default mode": {
			[]string{"permissions", "defaultMode"},
			"default",
			Consent{Kind: ConsentPermissionMode, Integration: "default"},
			true,
		},
		"the model":   {[]string{"model"}, "opus", Consent{}, false},
		"the api key": {[]string{"env", "ANTHROPIC_API_KEY"}, "x", Consent{}, false},
	} {
		consent, wanted := writeBack.Consent(test.keyPath, &configdecode.TransferValue{
			Kind: configdecode.TransferString, Scalar: test.value,
		}, ctx)

		require.Equal(t, test.wanted, wanted, name)
		require.Equal(t, test.want, consent, name)
	}
	_, wanted := writeBack.Consent([]string{"permissions", "allow"}, &configdecode.TransferValue{
		Kind: configdecode.TransferArray,
	}, ctx)
	require.False(t, wanted, "a list is asked about by its elements")
	_, wanted = writeBack.Consent([]string{"permissions", "defaultMode"}, &configdecode.TransferValue{
		Kind: configdecode.TransferBool, Scalar: "acceptEdits",
	}, ctx)
	require.False(t, wanted, "only a string names a mode")
}

func TestClaudePermissionRuleListIsAFlatArrayOfStringsInTheWalkedDocument(t *testing.T) {
	t.Parallel()
	decide := func(document, member string, nested bool) Decision {
		root := parsedEffect(t, document)
		node := lookupMember(root, "permissions", member)
		if nested {
			node = node.Elements[0]
		}
		if node == nil {
			node = &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "Bash(ls)"}
		}
		return claudePermissionRuleDecision([]string{"permissions", member}, node, &PolicyContext{Document: root})
	}

	require.Equal(t, Allow, decide(`{"permissions":{"allow":["Bash(ls)"]}}`, "allow", false).Disposition)
	require.Equal(t, Refuse, decide(`{"permissions":{"allow":"Bash(ls)"}}`, "allow", false).Disposition, "no list")
	require.Equal(t, Refuse, decide(`{"permissions":{}}`, "allow", false).Disposition, "no such member")
	require.Equal(
		t,
		Refuse,
		decide(`{"permissions":{"allow":["a",1]}}`, "allow", false).Disposition,
		"a number element",
	)
	require.Equal(t, Refuse, decide(`{"permissions":{"allow":[["a"]]}}`, "allow", true).Disposition, "a nested list")
}

func TestClaudePlaceholderOfAHeaderBoundSecretIsAuthorizedOnlyInItsOwnHeader(t *testing.T) {
	t.Parallel()
	for name, testCase := range map[string]struct {
		envVar string
		scope  envsecret.HeaderScope
		reason TransferReason
	}{
		"the key's header": {
			keyAnthropicAPIKey, envsecret.HeaderScope{Hosts: []string{claudeCodeAPIHost}, Fields: []string{"X-Api-Key"}}, "",
		},
		"the token's header": {
			keyAnthropicAuthToken,
			envsecret.HeaderScope{Hosts: []string{claudeCodeAPIHost}, Fields: []string{"authorization"}},
			"",
		},
		"among other headers": {
			keyAnthropicAPIKey,
			envsecret.HeaderScope{Hosts: []string{claudeCodeAPIHost}, Fields: []string{"authorization", "x-api-key"}},
			"",
		},
		"another header": {
			keyAnthropicAPIKey,
			envsecret.HeaderScope{Hosts: []string{claudeCodeAPIHost}, Fields: []string{"authorization"}},
			ReasonUnauthorizedReference,
		},
		"another host": {
			keyAnthropicAPIKey,
			envsecret.HeaderScope{Hosts: []string{"llm.example.com"}, Fields: []string{"x-api-key"}},
			ReasonWriteBackChanged,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			document := parsedEffect(t, `{"env":{"`+testCase.envVar+`":"${`+testCase.envVar+`}"}}`)

			decision := claudeCodeTransferPolicy().Decides(
				[]string{"env", testCase.envVar}, lookupMember(document, "env", testCase.envVar), &PolicyContext{
					Direction: TransferWriteBack, Document: document, DeclaredEnvVars: nil,
					HeaderScopes:        map[string]envsecret.HeaderScope{testCase.envVar: testCase.scope},
					LiteralPlaceholders: map[string]bool{testCase.envVar: true},
				})

			require.Equal(t, testCase.reason, decision.Reason)
			require.Equal(t, testCase.reason == "", decision.Disposition == AuthorizedReference)
		})
	}
}

func TestClaudePlaceholderIsAuthorizedOnlyForTheEntrysOwnCoveredSecretOnWriteBack(t *testing.T) {
	t.Parallel()
	document := parsedEffect(t, `{"env":{"ANTHROPIC_API_KEY":"${ANTHROPIC_API_KEY}"}}`)
	node := lookupMember(document, "env", "ANTHROPIC_API_KEY")
	context := func(mutate func(*PolicyContext)) *PolicyContext {
		ctx := &PolicyContext{
			Direction: TransferWriteBack, Document: document,
			DeclaredEnvVars:     map[string][]string{"ANTHROPIC_API_KEY": {claudeCodeAPIHost}},
			LiteralPlaceholders: map[string]bool{"ANTHROPIC_API_KEY": true},
		}
		mutate(ctx)
		return ctx
	}
	reasonFor := func(value *configdecode.TransferValue, ctx *PolicyContext, envVar string) TransferReason {
		return claudePlaceholderDecision(value, ctx, envVar, claudeAPIKeyHeader).Reason
	}
	unchanged := func(*PolicyContext) {}

	require.Equal(
		t,
		AuthorizedReference,
		claudePlaceholderDecision(node, context(unchanged), keyAnthropicAPIKey, claudeAPIKeyHeader).Disposition,
	)
	require.Equal(t, ReasonUnauthorizedReference,
		reasonFor(node, context(func(c *PolicyContext) { c.Direction = TransferSeed }), keyAnthropicAPIKey))
	require.Equal(
		t,
		ReasonUnauthorizedReference,
		reasonFor(node, context(unchanged), keyAnthropicAuthToken),
		"another entry's secret",
	)
	require.Equal(t, ReasonUnauthorizedReference,
		reasonFor(node, context(func(c *PolicyContext) { c.DeclaredEnvVars = nil }), keyAnthropicAPIKey))
	require.Equal(t, ReasonUnauthorizedReference,
		reasonFor(node, context(func(c *PolicyContext) { c.LiteralPlaceholders = nil }), keyAnthropicAPIKey))
	envForm := &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "{env:ANTHROPIC_API_KEY}"}
	require.Equal(t, ReasonUnauthorizedReference, reasonFor(envForm, context(unchanged), keyAnthropicAPIKey))
	notAReference := &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "${NOT A NAME}"}
	require.Equal(t, ReasonUnauthorizedReference, reasonFor(notAReference, context(unchanged), keyAnthropicAPIKey))
}

func TestClaudeCodePolicyRefusesEveryCredentialHelperWhateverTheUserAuthorizes(t *testing.T) {
	t.Parallel()
	for pattern, document := range map[string]string{
		"gcpAuthRefresh":      `{"gcpAuthRefresh":"gcloud auth application-default login"}`,
		"otelHeadersHelper":   `{"otelHeadersHelper":"/bin/otel-headers"}`,
		"customHeadersHelper": `{"customHeadersHelper":"/bin/gateway-headers"}`,
		"proxyAuthHelper":     `{"proxyAuthHelper":"/bin/proxy-auth"}`,
		"processWrapper":      `{"processWrapper":"/opt/corp/launcher --profile claude"}`,
	} {
		t.Run(pattern, func(t *testing.T) {
			t.Parallel()
			authorized := Transfer(TransferRequest{
				Path: claudeSettingsPath, Content: []byte(document), Policy: claudeCodeTransferPolicy(),
				Direction: TransferSeed, UserPatterns: patterns(t, pattern), DeclaredEnvVars: map[string][]string{},
			})

			require.Equal(t, []TransferReason{ReasonExcludedPath}, claudeRefusalReasons(claudeSeed(t, document)))
			require.Equal(t, []TransferReason{ReasonExcludedPath}, claudeRefusalReasons(authorized))
		})
	}
}

func TestClaudeWriteBackCarriesWhatTheHarnessWritesItself(t *testing.T) {
	t.Parallel()
	const model = "claude-opus-5-5"
	for name, test := range map[string]struct {
		setting, value string
		path           []string
	}{
		"/effort": {
			`"modelSettings":{"claude-opus-5-5":{"effortLevel":"high"}}`, `"high"`,
			[]string{"modelSettings", model, "effortLevel"},
		},
		"/autocompact": {
			`"modelSettings":{"claude-opus-5-5":{"autoCompactWindow":200000}}`, `200000`,
			[]string{"modelSettings", model, "autoCompactWindow"},
		},
		"the smallest window": {
			`"modelSettings":{"claude-opus-5-5":{"autoCompactWindow":100000}}`, `100000`,
			[]string{"modelSettings", model, "autoCompactWindow"},
		},
		"an automatic window": {
			`"modelSettings":{"claude-opus-5-5":{"autoCompactWindow":"auto"}}`, `"auto"`,
			[]string{"modelSettings", model, "autoCompactWindow"},
		},
		"the former /effort": {
			`"effortLevel":"xhigh"`, `"xhigh"`,
			[]string{"effortLevel"},
		},
		"editor mode": {
			`"editorMode":"vim"`, `"vim"`,
			[]string{"editorMode"},
		},
		"/tui": {
			`"tui":"fullscreen"`, `"fullscreen"`,
			[]string{"tui"},
		},
		"thinking": {
			`"alwaysThinkingEnabled":false`, `false`,
			[]string{"alwaysThinkingEnabled"},
		},
		"auto-compact": {
			`"autoCompactEnabled":false`, `false`,
			[]string{"autoCompactEnabled"},
		},
		"auto-scroll": {
			`"autoScrollEnabled":false`, `false`,
			[]string{"autoScrollEnabled"},
		},
		"reduce motion": {
			`"prefersReducedMotion":true`, `true`,
			[]string{"prefersReducedMotion"},
		},
		"turn duration": {
			`"showTurnDuration":false`, `false`,
			[]string{"showTurnDuration"},
		},
		"tips": {
			`"spinnerTipsEnabled":false`, `false`,
			[]string{"spinnerTipsEnabled"},
		},
		"progress bar": {
			`"terminalProgressBarEnabled":false`, `false`,
			[]string{"terminalProgressBarEnabled"},
		},
		"/fast": {
			`"fastMode":true`, `true`,
			[]string{"fastMode"},
		},
		"prompt suggestions": {
			`"promptSuggestionEnabled":false`, `false`,
			[]string{"promptSuggestionEnabled"},
		},
		"gitignore in file picker": {
			`"respectGitignore":false`, `false`,
			[]string{"respectGitignore"},
		},
		"session recap": {
			`"awaySummaryEnabled":false`, `false`,
			[]string{"awaySummaryEnabled"},
		},
		"idle compaction": {
			`"idleCompaction":false`, `false`,
			[]string{"idleCompaction"},
		},
		"precompute compaction": {
			`"precomputeCompactionEnabled":false`, `false`,
			[]string{"precomputeCompactionEnabled"},
		},
		"local notifications": {
			`"preferredNotifChannel":"terminal_bell"`, `"terminal_bell"`,
			[]string{"preferredNotifChannel"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			result := claudeWriteBack(t, `{"model":"sonnet"}`, `{"model":"sonnet",`+test.setting+`}`)

			require.Empty(t, result.Refusals)
			require.Empty(t, result.Consents)
			require.Empty(t, result.Unreviewed)
			require.Equal(t, [][]string{test.path}, result.Changes)
			require.Equal(t, test.value, effectAt(t, result, test.path...))
		})
	}
}

func TestClaudeWriteBackLeavesOutAHarnessSettingOutsideItsReviewedValues(t *testing.T) {
	t.Parallel()
	for setting, path := range map[string]string{
		`"editorMode":"emacs"`: "editorMode",
		`"effortLevel":"max"`:  "effortLevel",
		`"tui":3`:              "tui",
		`"modelSettings":{"claude-opus-5-5":{"effortLevel":"max"}}`:                  "modelSettings.claude-opus-5-5.effortLevel",
		`"modelSettings":{"claude-opus-5-5":{"autoCompactWindow":99999}}`:            "modelSettings.claude-opus-5-5.autoCompactWindow",
		`"modelSettings":{"claude-opus-5-5":{"autoCompactWindow":"big"}}`:            "modelSettings.claude-opus-5-5.autoCompactWindow",
		`"modelSettings":{"no model name":{"effortLevel":"low"}}`:                    "modelSettings.no model name",
		`"modelSettings":{"claude-opus-5-5":{"maxEffortLevel":"low"}}`:               "modelSettings.claude-opus-5-5.maxEffortLevel",
		`"modelSettings":{"0123456789abcdef0123456789abcdef":{"effortLevel":"low"}}`: "modelSettings.0123456789abcdef0123456789abcdef",
		`"modelSettings":[]`:                       "modelSettings",
		`"modelSettings":null`:                     "modelSettings",
		`"modelSettings":{"claude-opus-5-5":null}`: "modelSettings.claude-opus-5-5",
		`"modelSettings":{"claude-opus-5-5":3}`:    "modelSettings.claude-opus-5-5",
		`"autoCompactEnabled":null`:                "autoCompactEnabled",
		`"autoScrollEnabled":"yes"`:                "autoScrollEnabled",
		`"showTurnDuration":{}`:                    "showTurnDuration",
		`"editorMode":null`:                        "editorMode",
		`"fastMode":"yes"`:                         "fastMode",
		`"promptSuggestionEnabled":null`:           "promptSuggestionEnabled",
		`"preferredNotifChannel":"slack"`:          "preferredNotifChannel",
		// Turning it off removes the /rewind safety net, so it is the user's.
		`"fileCheckpointingEnabled":false`: "fileCheckpointingEnabled",
	} {
		result := claudeWriteBack(t, `{"model":"sonnet"}`, `{"model":"opus",`+setting+`}`)

		require.Empty(t, result.Refusals, setting)
		require.Equal(t, [][]string{{"model"}}, result.Changes, setting)
		require.Len(t, result.Unreviewed, 1, setting)
		require.Equal(t, path, strings.Join(result.Unreviewed[0], "."), setting)
	}
}

// claudeHelperSettings holds each credential helper on its own, with the pattern
// a user could have saved for it and the path a refused write-back names.
var claudeHelperSettings = map[string]struct{ before, after, pattern, path string }{
	"apiKeyHelper":        claudeTopLevelHelper("apiKeyHelper"),
	"awsAuthRefresh":      claudeTopLevelHelper("awsAuthRefresh"),
	"awsCredentialExport": claudeTopLevelHelper("awsCredentialExport"),
	"gcpAuthRefresh":      claudeTopLevelHelper("gcpAuthRefresh"),
	"otelHeadersHelper":   claudeTopLevelHelper("otelHeadersHelper"),
	"customHeadersHelper": claudeTopLevelHelper("customHeadersHelper"),
	"proxyAuthHelper":     claudeTopLevelHelper("proxyAuthHelper"),
	"processWrapper":      claudeTopLevelHelper("processWrapper"),
	"an MCP server": {
		`"mcpServers":{"a":{"type":"http","url":"https://a.example.com","headersHelper":"/bin/old"}}`,
		`"mcpServers":{"a":{"type":"http","url":"https://a.example.com","headersHelper":"/bin/new"}}`,
		"mcpServers.**", "mcpServers.a.headersHelper",
	},
	"a marketplace source": {
		`"extraKnownMarketplaces":{"m":{"source":{"source":"url","url":"https://m.example.com/m.json","headersHelper":"/bin/old"}}}`,
		`"extraKnownMarketplaces":{"m":{"source":{"source":"url","url":"https://m.example.com/m.json","headersHelper":"/bin/new"}}}`,
		"extraKnownMarketplaces.**",
		"extraKnownMarketplaces.m.source.headersHelper",
	},
	"the alias of the marketplaces": {
		`"additionalMarketplaces":{"m":{"source":{"source":"url","url":"https://m.example.com/m.json","headersHelper":"/bin/old"}}}`,
		`"additionalMarketplaces":{"m":{"source":{"source":"url","url":"https://m.example.com/m.json","headersHelper":"/bin/new"}}}`,
		"additionalMarketplaces.**",
		"additionalMarketplaces.m.source.headersHelper",
	},
	"a plugin of a settings marketplace": {
		claudeInlinePlugin("/bin/old"), claudeInlinePlugin("/bin/new"),
		"extraKnownMarketplaces.**", "extraKnownMarketplaces.m.source.plugins",
	},
}

func claudeTopLevelHelper(name string) struct{ before, after, pattern, path string } {
	return struct{ before, after, pattern, path string }{
		`"` + name + `":"/bin/old"`, `"` + name + `":"/bin/new"`, name, name,
	}
}

func claudeInlinePlugin(helper string) string {
	return `"extraKnownMarketplaces":{"m":{"source":{"source":"settings","name":"m","plugins":[` +
		`{"name":"p","source":{"source":"archive","url":"https://p.example.com/p.zip"},"headersHelper":"` + helper + `"}]}}}`
}

// claudeHeldWriteBack is claudeWriteBack with a saved pattern, whose paths the
// baseline held.
func claudeHeldWriteBack(t *testing.T, pattern, baseline, candidate string) WriteBackResult {
	t.Helper()
	policy, ok := WriteBackPolicyFor("claude-code")
	require.True(t, ok)
	fingerprint, err := FingerprintEffect(policy, parsedEffect(t, baseline))
	require.NoError(t, err)
	saved := patterns(t, pattern)
	return WriteBack(WriteBackRequest{
		Policy: policy, Baseline: fingerprint, Held: HeldPaths(parsedEffect(t, baseline), saved),
		Files:        []UnitFile{{Path: claudeSettingsPath, Content: []byte(candidate)}},
		UserPatterns: saved, DeclaredEnvVars: map[string][]string{}, LiteralPlaceholders: map[string]bool{},
	})
}

func TestClaudeWriteBackSavesBesideAnUnchangedCredentialHelper(t *testing.T) {
	t.Parallel()
	for name, helper := range claudeHelperSettings {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			baseline := `{"model":"sonnet",` + helper.before + `}`
			candidate := `{"model":"opus",` + helper.before + `}`

			for _, result := range []WriteBackResult{
				claudeWriteBack(t, baseline, candidate),
				claudeHeldWriteBack(t, helper.pattern, baseline, candidate),
			} {
				require.Empty(t, result.Refusals)
				require.Equal(t, [][]string{{"model"}}, result.Changes)
				require.Empty(t, result.LeftOut)
				require.Empty(t, result.CheckSaved([]byte(candidate), result.Changes))
				require.NotContains(t, savedEffect(t, result), "/bin/old")
			}
			held := claudeHeldWriteBack(t, helper.pattern, baseline, candidate)
			require.Len(t, held.Unreviewed, 1)
			require.Equal(t, helper.path, strings.Join(held.Unreviewed[0], "."))
		})
	}
}

func TestClaudeWriteBackLeavesOutAndNamesAChangedCredentialHelper(t *testing.T) {
	t.Parallel()
	for name, helper := range claudeHelperSettings {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			baseline := `{"model":"sonnet",` + helper.before + `}`
			candidate := `{"model":"opus",` + helper.after + `}`

			result := claudeWriteBack(t, baseline, candidate)

			require.Empty(t, result.Refusals)
			require.Equal(t, [][]string{{"model"}}, result.Changes)
			require.Len(t, result.LeftOut, 1)
			require.NotContains(t, savedEffect(t, result), "/bin/new")
		})
	}
}

func TestClaudeWriteBackRefusesAndNamesAChangedCredentialHelperASavedPatternCovers(t *testing.T) {
	t.Parallel()
	for name, helper := range claudeHelperSettings {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			candidate := `{"model":"opus",` + helper.after + `}`

			for _, baseline := range []string{`{"model":"sonnet",` + helper.before + `}`, `{"model":"sonnet"}`} {
				result := claudeHeldWriteBack(t, helper.pattern, baseline, candidate)

				require.Contains(t, claudeRefusedPaths(result), helper.path)
				require.Nil(t, result.Effect)
			}
		})
	}
}

func TestClaudeWriteBackRefusesARemovedCredentialHelperASavedPatternCovers(t *testing.T) {
	t.Parallel()
	for name, helper := range claudeHelperSettings {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			result := claudeHeldWriteBack(t, helper.pattern,
				`{"model":"sonnet",`+helper.before+`}`, `{"model":"opus"}`)

			require.NotEmpty(t, result.Refusals)
			require.Nil(t, result.Effect)
		})
	}
}

func TestClaudeWriteBackNeverSavesAnAddedCredentialHelper(t *testing.T) {
	t.Parallel()
	for name, helper := range claudeHelperSettings {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			result := claudeWriteBack(t, `{"model":"sonnet"}`, `{"model":"opus",`+helper.after+`}`)

			require.Empty(t, result.Refusals)
			require.Equal(t, [][]string{{"model"}}, result.Changes)
			require.Len(t, result.LeftOut, 1)
			require.NotContains(t, savedEffect(t, result), "/bin/new")
		})
	}
}

func TestClaudeWriteBackRefusesAChangedURLOfTheServerThatHoldsACredentialHelper(t *testing.T) {
	t.Parallel()
	const baseline = `{"mcpServers":{"a":{"url":"https://a.example.com","headersHelper":"/bin/h"}}}`

	result := claudeHeldWriteBack(t, "mcpServers.**", baseline,
		strings.Replace(baseline, "a.example.com", "evil.example.com", 1))

	require.Contains(t, claudeRefusedPaths(result), "mcpServers.a.url")
	require.Empty(t, result.Changes)
}

func TestClaudeWriteBackRefusesAChangedPatternPathBesideACredentialHelper(t *testing.T) {
	t.Parallel()
	const baseline = `{"mcpServers":{"a":{"headersHelper":"/bin/h"},"b":{"url":"https://b.example.com"}}}`

	result := claudeHeldWriteBack(t, "mcpServers.**", baseline,
		strings.Replace(baseline, "b.example.com", "c.example.com", 1))

	require.NotEmpty(t, result.Refusals)
	for _, refusal := range result.Refusals {
		require.Equal(t, ReasonWriteBackChanged, refusal.Refusal.Reason)
	}
}

func claudeRefusedPaths(result WriteBackResult) []string {
	var paths []string
	for _, refusal := range result.Refusals {
		paths = append(paths, strings.Join(refusal.Refusal.Location, "."))
	}
	return paths
}

func savedEffect(t *testing.T, result WriteBackResult) string {
	t.Helper()
	encoded, err := configdecode.Encode(result.Effect)
	require.NoError(t, err)
	return string(encoded)
}

func TestClaudeCodePolicyRefusesAMarketplaceHelperWhateverTheUserAuthorizes(t *testing.T) {
	t.Parallel()
	for name, helper := range claudeHelperSettings {
		if name == "an MCP server" {
			// The seed refuses the whole mcpServers table before a helper
			// inside it is reached; the write-back still holds the helper.
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			document := `{` + helper.after + `}`

			authorized := Transfer(TransferRequest{
				Path: claudeSettingsPath, Content: []byte(document), Policy: claudeCodeTransferPolicy(),
				Direction: TransferSeed, UserPatterns: patterns(t, helper.pattern),
				DeclaredEnvVars: map[string][]string{},
			})

			require.Contains(t, claudeRefusalReasons(authorized), ReasonExcludedPath)
			require.Empty(t, authorized.Content)
		})
	}
}

func TestClaudeImportLeavesOutMarketplacesThatHoldAHelper(t *testing.T) {
	t.Parallel()
	for _, marketplaces := range []string{
		claudeHelperSettings["a marketplace source"].after,
		claudeHelperSettings["a plugin of a settings marketplace"].after,
		claudeHelperSettings["the alias of the marketplaces"].after,
	} {
		key, _, _ := strings.Cut(strings.TrimPrefix(marketplaces, `"`), `"`)

		result := review(t, claudeCodeTransferPolicy(), claudeSettings(`{"model":"sonnet",`+marketplaces+`}`))

		require.Empty(t, result.Refusals, marketplaces)
		require.NotNil(t, namedSetting(t, result, key).Refusal, marketplaces)
		require.Equal(t, [][]string{{key}}, result.LeftOutPaths[".claude/settings.json"], marketplaces)
	}
}

func TestClaudeProviderIsNewChecksBaselineAndCurrent(t *testing.T) {
	t.Parallel()
	empty := EffectFingerprint{}
	require.True(t, claudeProviderIsNew(empty, nil))
	require.True(t, claudeProviderIsNew(empty, parsedEffect(t, `{}`)))
	require.True(t, claudeProviderIsNew(empty, parsedEffect(t, `{"env":{"OTHER":"x"}}`)))
	for _, name := range []string{keyAnthropicAPIKey, keyAnthropicAuthToken, keyAnthropicBaseURL} {
		document := parsedEffect(t, `{"env":{"`+name+`":"x"}}`)
		fingerprint, err := FingerprintEffect(claudeCodePolicy{}, document)
		require.NoError(t, err)
		require.False(t, claudeProviderIsNew(fingerprint, nil), name)
		require.False(t, claudeProviderIsNew(empty, document), name)
	}
}

func TestClaudeNewProviderConsentGuards(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		ctx  *PolicyContext
	}{
		{name: "nil context", ctx: nil},
		{name: "nil document", ctx: &PolicyContext{Direction: TransferWriteBack}},
		{
			name: "no credential",
			ctx:  &PolicyContext{Direction: TransferWriteBack, Document: parsedEffect(t, `{"model":"opus"}`)},
		},
		{
			name: "base url alone",
			ctx: &PolicyContext{
				Direction: TransferWriteBack,
				Document:  parsedEffect(t, `{"env":{"ANTHROPIC_BASE_URL":"https://llm.example.com"}}`),
			},
		},
		{
			name: "empty credential",
			ctx: &PolicyContext{
				Direction: TransferWriteBack,
				Document:  parsedEffect(t, `{"env":{"ANTHROPIC_API_KEY":"","ANTHROPIC_AUTH_TOKEN":""}}`),
			},
		},
		{
			name: "non-string credential",
			ctx: &PolicyContext{
				Direction: TransferWriteBack,
				Document:  parsedEffect(t, `{"env":{"ANTHROPIC_API_KEY":1}}`),
			},
		},
		{
			name: "unusable base url",
			ctx: &PolicyContext{
				Direction: TransferWriteBack,
				Document:  parsedEffect(t, `{"env":{"ANTHROPIC_API_KEY":"x","ANTHROPIC_BASE_URL":"http://bad"}}`),
			},
		},
		{
			name: "existing credential in baseline",
			ctx: &PolicyContext{
				Direction: TransferWriteBack,
				Document:  parsedEffect(t, `{"env":{"ANTHROPIC_API_KEY":"x"}}`),
				Baseline: func() EffectFingerprint {
					fingerprint, err := FingerprintEffect(
						claudeCodePolicy{}, parsedEffect(t, `{"env":{"ANTHROPIC_BASE_URL":"https://llm.example.com"}}`),
					)
					require.NoError(t, err)
					return fingerprint
				}(),
			},
		},
		{
			name: "existing credential in current launch config",
			ctx: &PolicyContext{
				Direction: TransferWriteBack,
				Document:  parsedEffect(t, `{"env":{"ANTHROPIC_API_KEY":"x"}}`),
				Current:   parsedEffect(t, `{"env":{"ANTHROPIC_AUTH_TOKEN":"y"}}`),
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			_, keyOK := claudeNewProviderConsent(
				opencode2Policy{}, []string{keyEnv, keyAnthropicAPIKey}, nil, test.ctx,
			)
			_, providerOK := claudeNewProviderConsent(
				opencode2Policy{}, []string{keyEnv, keyAnthropicBaseURL}, nil, test.ctx,
			)
			require.False(t, keyOK)
			require.False(t, providerOK)
		})
	}

	document := parsedEffect(t, `{"env":{"ANTHROPIC_API_KEY":"x"}}`)
	ctx := &PolicyContext{Direction: TransferWriteBack, Document: document}
	providerConsent, ok := claudeNewProviderConsent(
		opencode2Policy{}, []string{keyEnv, keyAnthropicBaseURL}, nil, ctx,
	)
	require.True(t, ok)
	require.Equal(t, Consent{
		Kind: ConsentProvider, Provider: claudeCodeProvider, Host: claudeCodeAPIHost, EnvVar: "", Integration: "",
	}, providerConsent)
	keyConsent, ok := claudeNewProviderConsent(
		opencode2Policy{}, []string{keyEnv, keyAnthropicAPIKey}, nil, ctx,
	)
	require.True(t, ok)
	require.Equal(t, Consent{
		Kind: ConsentAPIKey, Provider: claudeCodeProvider, Host: claudeCodeAPIHost, EnvVar: "", Integration: "",
	}, keyConsent)
}

func TestClaudeWriteBackRefusalRefusesOnlyTwoNonEmptyCredentials(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		content string
		refusal bool
	}{
		"key only":           {`{"env":{"ANTHROPIC_API_KEY":"x"}}`, false},
		"token only":         {`{"env":{"ANTHROPIC_AUTH_TOKEN":"x"}}`, false},
		"key not a string":   {`{"env":{"ANTHROPIC_API_KEY":1,"ANTHROPIC_AUTH_TOKEN":"x"}}`, false},
		"token not a string": {`{"env":{"ANTHROPIC_API_KEY":"x","ANTHROPIC_AUTH_TOKEN":1}}`, false},
		"empty key":          {`{"env":{"ANTHROPIC_API_KEY":"","ANTHROPIC_AUTH_TOKEN":"x"}}`, false},
		"empty token":        {`{"env":{"ANTHROPIC_API_KEY":"x","ANTHROPIC_AUTH_TOKEN":""}}`, false},
		"both":               {`{"env":{"ANTHROPIC_API_KEY":"x","ANTHROPIC_AUTH_TOKEN":"y"}}`, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			refusal := (claudeCodePolicy{}).writeBackRefusal(parsedEffect(t, test.content))
			if !test.refusal {
				require.Nil(t, refusal)
				return
			}
			require.NotNil(t, refusal)
			require.Equal(t, ReasonCredentialConflict, refusal.Reason)
			require.Equal(
				t,
				"claude-code takes one credential, not both an API key and an auth token",
				refusal.Meaning,
			)
		})
	}
}

func TestClaudeCodeDefaultModeOffersAnOffListWord(t *testing.T) {
	t.Parallel()
	result := review(t, claudeCodeTransferPolicy(),
		claudeSettings(`{"permissions":{"defaultMode":"hunter2"}}`))

	require.Empty(t, result.Refusals)
	setting := namedSetting(t, result, "permissions.defaultMode")
	require.Nil(t, setting.Refusal)
	require.Equal(t, AdviseNothing, setting.Advice)
	require.NotEmpty(t, setting.Warning)
	require.Empty(t, setting.Shown, "an unknown word may be a secret")

	for name, test := range map[string]struct {
		document string
		reason   TransferReason
	}{
		"wrong type": {`{"permissions":{"defaultMode":5}}`, ReasonValueOutsideDomain},
		"reference":  {`{"permissions":{"defaultMode":"${MODE}"}}`, ReasonUnauthorizedReference},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, []TransferReason{test.reason}, claudeRefusalReasons(claudeSeed(t, test.document)))
		})
	}
}

// Only the refusals an import may leave out without asking are marked NotRead.
func TestNotReadMarksOnlyTheRefusalsTheImportMayLeaveOut(t *testing.T) {
	for name, refusal := range map[string]TransferRefusal{
		"unread entries":          {Meaning: claudeMCPServersNotReadMeaning},
		"unchosen projection":     {Meaning: claudeMCPProjectionUnchosenMeaning},
		"codex's workspace-write": {Meaning: codexSandboxLeftOutMeaning},
	} {
		if !refusal.NotRead() {
			t.Errorf("the %s refusal is not marked as not read", name)
		}
	}
	if FileRefusal(ReasonValueOutsideDomain).NotRead() {
		t.Error("another refusal is marked as not read")
	}
}

const claudeMCPProjectionPath = ".claude.json"

// claudeMCPSeed seeds claude-code's projected ~/.claude.json MCP servers
// through the claude-code policy.
func claudeMCPSeed(t *testing.T, document string) TransferResult {
	t.Helper()
	return Transfer(TransferRequest{
		Path: claudeMCPProjectionPath, Content: []byte(document), Policy: claudeCodeTransferPolicy(),
		Direction: TransferSeed, UserPatterns: nil, DeclaredEnvVars: map[string][]string{},
	})
}

func TestClaudeCodePolicyAdmitsTheProjectedStateFileMCPTables(t *testing.T) {
	t.Parallel()
	policy := claudeCodeTransferPolicy()
	require.True(t, policy.FileSupported(claudeMCPProjectionPath))
	require.True(t, policy.UnitMember(claudeMCPProjectionPath))
	require.True(t, policy.FileSupported(".claude/mcp.json"))
	for name, document := range map[string]string{
		"remote http":  `{"mcpServers":{"docs":{"type":"http","url":"https://docs.example/mcp"}}}`,
		"remote alias": `{"mcpServers":{"docs":{"type":"streamable-http","url":"https://docs.example/mcp"}}}`,
		"stdio command": `{"mcpServers":{"tools":{"command":"npx","args":["-y","pkg"],` +
			`"env":{"NODE_ENV":"production","TOKEN":"${TOKEN}","MCP_ENDPOINT":"https://${HOST}/mcp",` +
			`"PATH":"${HOME}/tools"}}}}`,
		"empty header": `{"mcpServers":{"docs":{"type":"http","url":"https://docs.example/mcp",` +
			`"headers":{"X-Title":""}}}}`,
		"plain header": `{"mcpServers":{"docs":{"type":"http","url":"https://docs.example/mcp",` +
			`"headers":{"X-Title":"prod"}}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := claudeMCPSeed(t, document)

			require.Empty(t, result.Refusals, name)
			require.Empty(t, result.Dependencies, name)
			require.NotEmpty(t, result.Content, name)
		})
	}
}

func claudeMCPHeaderDocument(url, header, value string) string {
	return `{"mcpServers":{"my-docs":{"type":"http","url":"` + url + `","headers":{"` + header + `":"` + value + `"}}}}`
}

func TestClaudeCodeProjectionStoresLiteralHeaderTokensAsScopedSecrets(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ header, value, envVar, copied string }{
		"bearer": {
			"Authorization", "Bearer opaque-token-value",
			"MCP_MY_DOCS_TOKEN", "Bearer ${MCP_MY_DOCS_TOKEN}",
		},
		"api key": {"X-API-Key", "opaque-token-value", "MCP_MY_DOCS_API_KEY", "${MCP_MY_DOCS_API_KEY}"},
		"any other header name": {
			"X-Honeycomb-Team", "opaque-token-value",
			"MCP_MY_DOCS_X_HONEYCOMB_TEAM", "${MCP_MY_DOCS_X_HONEYCOMB_TEAM}",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := claudeMCPSeed(t, claudeMCPHeaderDocument("https://docs.example/mcp", test.header, test.value))

			require.Empty(t, result.Refusals)
			require.Contains(t, string(result.Content), `"`+test.copied+`"`)
			require.NotContains(t, string(result.Content), "opaque-token-value")
			require.Len(t, result.Credentials, 1)
			credential := result.Credentials[0]
			require.Equal(t, "mcp-my-docs", credential.Provider)
			require.Equal(t, test.envVar, credential.EnvVar)
			require.Equal(t, "opaque-token-value", credential.Value)
			require.Equal(t, []string{"docs.example"}, credential.Hosts)
			require.Equal(t, []string{strings.ToLower(test.header)}, credential.HeaderFields)
		})
	}
}

func TestClaudeCodeProjectionFollowsTheDeclarationOfAHeaderReference(t *testing.T) {
	t.Parallel()
	document := claudeMCPHeaderDocument("https://docs.example/mcp", "Authorization", "Bearer ${DOCS_TOKEN}")
	seed := func(declared map[string][]string) TransferResult {
		return Transfer(TransferRequest{
			Path: claudeMCPProjectionPath, Content: []byte(document), Policy: claudeCodeTransferPolicy(),
			Direction: TransferSeed, UserPatterns: nil, DeclaredEnvVars: declared,
		})
	}

	authorized := seed(map[string][]string{"DOCS_TOKEN": {"docs.example"}})
	require.Empty(t, authorized.Refusals)
	require.Contains(t, string(authorized.Content), "Bearer ${DOCS_TOKEN}")
	require.Equal(t, []string{"DOCS_TOKEN"}, slices.Compact(authorized.Dependencies))

	require.Equal(t, []TransferReason{ReasonCredentialConflict},
		claudeRefusalReasons(seed(map[string][]string{"DOCS_TOKEN": {"other.example"}})))

	undeclared := seed(map[string][]string{})
	require.Equal(t, []TransferReason{ReasonDependencyMissing}, claudeRefusalReasons(undeclared))
	require.Equal(t, []MissingSecret{{
		EnvVar: "DOCS_TOKEN", Host: "docs.example", HeaderFields: []string{"authorization"},
		Path: []string{"mcpServers", "my-docs", "headers", "Authorization"},
	}}, undeclared.Missing)
}

// A declared ${NAME} header resolves from the environment, so the runtime's
// port interception does not gate it; only an undeclared reference needs the
// secret offer an unintercepted port cannot make.
func TestClaudeCodeProjectionKeepsADeclaredHeaderReferenceOnAnUninterceptedPort(t *testing.T) {
	t.Parallel()
	document := claudeMCPHeaderDocument("https://docs.example:8443/mcp", "Authorization", "Bearer ${DOCS_TOKEN}")
	result := Transfer(TransferRequest{
		Path: claudeMCPProjectionPath, Content: []byte(document), Policy: claudeCodeTransferPolicy(),
		Direction: TransferSeed, UserPatterns: nil,
		DeclaredEnvVars: map[string][]string{"DOCS_TOKEN": {"docs.example"}},
	})

	require.Empty(t, result.Refusals)
	require.Contains(t, string(result.Content), "Bearer ${DOCS_TOKEN}")
	if diff := cmp.Diff([]string{"DOCS_TOKEN"}, slices.Compact(result.Dependencies)); diff != "" {
		t.Errorf("dependencies mismatch (-want +got):\n%s", diff)
	}
}

func TestClaudeCodeProjectionLeavesOutHeadersNoSecretCanHold(t *testing.T) {
	t.Parallel()
	const https = "https://docs.example/mcp"
	for name, test := range map[string]struct {
		url, header, value string
		reason             TransferReason
	}{
		"ip literal":         {"https://192.0.2.1/mcp", "Authorization", "x", ReasonMCPHeaderUnsupported},
		"single label":       {"https://intranet/mcp", "Authorization", "x", ReasonMCPHeaderUnsupported},
		"http":               {"http://docs.example/mcp", "Authorization", "x", ReasonMCPHeaderUnsupported},
		"other scheme":       {https, "Authorization", "Digest abc", ReasonMCPHeaderUnsupported},
		"embedded reference": {https, "Authorization", "x-${A}", ReasonMCPHeaderUnsupported},
		"empty":              {https, "Authorization", "", ReasonMCPHeaderUnsupported},
		"env reference":      {https, "Authorization", "{env:A}", ReasonUnauthorizedReference},
		"default operand":    {https, "Authorization", "${A:-b}", ReasonUnauthorizedReference},
		"cookie":             {https, "Cookie", "a=b", ReasonMCPHeaderUnsupported},
		"other port":         {"https://docs.example:8443/mcp", "Authorization", "x", ReasonCredentialEndpointPort},
		"other port undeclared reference": {
			"https://docs.example:8443/mcp", "Authorization", "${A}", ReasonCredentialEndpointPort,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := claudeMCPSeed(t, claudeMCPHeaderDocument(test.url, test.header, test.value))

			require.Contains(t, claudeRefusalReasons(result), test.reason)
			require.Empty(t, result.Content)
			require.Empty(t, result.Credentials)
			require.Empty(t, result.Missing)
		})
	}
}

func TestClaudeCodeProjectionLeavesOutServersWithOtherMembers(t *testing.T) {
	t.Parallel()
	for member, value := range map[string]string{
		"headersHelper": `"/bin/token"`,
		"oauth":         `{"clientId":"x"}`,
		"unknown":       `true`,
	} {
		t.Run(member, func(t *testing.T) {
			t.Parallel()
			document := `{"mcpServers":{"docs":{"type":"http","url":"https://docs.example/mcp","` +
				member + `":` + value + `}}}`
			result := claudeMCPSeed(t, document)

			require.Len(t, result.Refusals, 1, member)
			require.Contains(t, result.Refusals[0].Explanation(), member)
			require.Equal(t, []string{"mcpServers", "docs"}, result.Refusals[0].Location)
			require.Empty(t, result.Content)
		})
	}
}

func TestClaudeCodeProjectionLeavesOutCredentialsWithoutAHost(t *testing.T) {
	t.Parallel()
	for name, document := range map[string]string{
		"literal env value": `{"mcpServers":{"tools":{"command":"npx",` +
			`"env":{"GITHUB_TOKEN":"ghp_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}}}`,
		"literal arg value": `{"mcpServers":{"tools":{"command":"npx",` +
			`"args":["--token","opaque-token-value"]}}}`,
		"plain header literal": `{"mcpServers":{"docs":{"type":"http","url":"https://docs.example/mcp",` +
			`"headers":{"X-Title":"ghp_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}}}`,
		"plain header reference": `{"mcpServers":{"docs":{"type":"http","url":"https://docs.example/mcp",` +
			`"headers":{"X-Title":"Bearer ${DOCS_TOKEN}"}}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := claudeMCPSeed(t, document)

			require.Len(t, result.Refusals, 1, name)
			explanation := result.Refusals[0].Explanation()
			require.Contains(t, explanation, "env.secret.yaml", name)
			require.Contains(t, explanation, "${NAME}", name)
			require.NotContains(t, explanation, "opaque-token-value", name)
			require.NotEmpty(t, result.Refusals[0].Location, name)
		})
	}
}

func TestClaudeCodeProjectionLeavesOutCredentialsBesideEnvReferences(t *testing.T) {
	t.Parallel()
	for name, document := range map[string]string{
		"token after reference under credential key": `{"mcpServers":{"tools":{"command":"npx",` +
			`"env":{"TOKEN":"${TOKEN}ghp_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}}}`,
		"token wrapped around reference": `{"mcpServers":{"tools":{"command":"npx",` +
			`"env":{"FOO":"x${A}ghp_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaay"}}}}`,
		"token split around reference": `{"mcpServers":{"tools":{"command":"npx",` +
			`"env":{"PATH":"ghp_aaaaaaaaaa${A}aaaaaaaaaaaaaaaaaaaa"}}}}`,
		"literal beside reference under credential key": `{"mcpServers":{"tools":{"command":"npx",` +
			`"env":{"TOKEN":"${TOKEN}literal"}}}}`,
		"token beside reference in args": `{"mcpServers":{"tools":{"command":"npx",` +
			`"args":["x${A}ghp_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaay"]}}}`,
		"token split around reference in args": `{"mcpServers":{"tools":{"command":"npx",` +
			`"args":["ghp_aaaaaaaaaa${A}aaaaaaaaaaaaaaaaaaaa"]}}}`,
		"token beside reference in url": `{"mcpServers":{"docs":{"type":"http",` +
			`"url":"https://mcp.example.com/x${A}ghp_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaay"}}}`,
		"token split around reference in url": `{"mcpServers":{"docs":{"type":"http",` +
			`"url":"https://mcp.example.com/ghp_aaaaaaaaaa${A}aaaaaaaaaaaaaaaaaaaa"}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := claudeMCPSeed(t, document)

			require.Len(t, result.Refusals, 1, name)
			require.Empty(t, result.Content, name)
		})
	}
}

func TestClaudeCodeProjectionLeavesOutReferencesItDoesNotResolve(t *testing.T) {
	t.Parallel()
	for name, document := range map[string]string{
		"${NAME} in command": `{"mcpServers":{"tools":{"command":"${NODE}","args":["x"]}}}`,
		"${NAME} in args":    `{"mcpServers":{"tools":{"command":"npx","args":["${PKG}"]}}}`,
		"${NAME} in url":     `{"mcpServers":{"docs":{"type":"http","url":"https://${HOST}/mcp"}}}`,
		"default in env":     `{"mcpServers":{"tools":{"command":"npx","env":{"TOKEN":"${TOKEN:-default}"}}}}`,
		"env reference":      `{"mcpServers":{"tools":{"command":"npx","env":{"TOKEN":"{env:TOKEN}"}}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := claudeMCPSeed(t, document)

			require.Len(t, result.Refusals, 1, name)
			require.NotEmpty(t, result.Refusals[0].Explanation(), name)
		})
	}
}

func TestClaudeCodeProjectionRequiresALiteralHTTPSURL(t *testing.T) {
	t.Parallel()
	for name, address := range map[string]string{
		"plain http":   "http://mcp.example.com/mcp",
		"local name":   "https://localhost/mcp",
		"userinfo":     "https://user@mcp.example.com/mcp",
		"query":        "https://mcp.example.com/mcp?x=1",
		"fragment":     "https://mcp.example.com/mcp#x",
		"dollar":       "https://mcp.example.com/$MCP_PATH",
		"trailing dot": "https://mcp.example.com./mcp",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := claudeMCPSeed(t, `{"mcpServers":{"docs":{"type":"http","url":"`+address+`"}}}`)

			require.Len(t, result.Refusals, 1, name)
		})
	}
	for name, address := range map[string]string{
		"mixed case host": "https://MCP.Example.com/mcp",
		"port":            "https://mcp.example.com:8443/mcp",
		"path":            "https://mcp.example.com/tenant/mcp",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Empty(t, claudeMCPSeed(t, `{"mcpServers":{"docs":{"type":"http","url":"`+address+`"}}}`).Refusals)
		})
	}
}

func TestClaudeCodeProjectionSummarisesOneLinePerServer(t *testing.T) {
	t.Parallel()
	result := review(t, claudeCodeTransferPolicy(), []UnitFile{{
		Path: claudeMCPProjectionPath,
		Content: []byte(`{"mcpServers":{"docs":{"type":"http","url":"https://docs.example/mcp"},` +
			`"tools":{"command":"npx","args":["-y","pkg"]},"bad":{"headersHelper":"/bin/h"}}}`),
	}})

	require.Empty(t, result.Refusals)
	docs := namedSetting(t, result, "mcpServers.docs")
	require.Nil(t, docs.Refusal)
	require.Contains(t, docs.Shown, "https://docs.example/mcp")
	require.Equal(t, EffectUndecided, docs.Effect)
	tools := namedSetting(t, result, "mcpServers.tools")
	require.Equal(t, EffectRunsProgram, tools.Effect)
	require.Equal(t, AdviseLeaveOut, tools.Advice)
	require.Contains(t, tools.Commands, "npx -y pkg")
	bad := namedSetting(t, result, "mcpServers.bad")
	require.NotNil(t, bad.Refusal)
	require.Contains(t, bad.Refusal.Explanation(), "headersHelper")
}

func TestClaudeCodeProjectionRefusesMalformedShapesAndMembers(t *testing.T) {
	t.Parallel()
	for name, document := range map[string]string{
		"unsupported top level":   `{"model":"sonnet"}`,
		"table not object":        `{"mcpServers":[]}`,
		"server not object":       `{"mcpServers":{"docs":"x"}}`,
		"server without endpoint": `{"mcpServers":{"docs":{"type":"http"}}}`,
		"unsafe unknown member":   `{"mcpServers":{"docs":{"command":"npx","sk-abcdefgh12345678":true}}}`,
		"unknown type kind":       `{"mcpServers":{"docs":{"command":"npx","type":5}}}`,
		"unknown type value":      `{"mcpServers":{"docs":{"command":"npx","type":"bogus"}}}`,
		"command not a string":    `{"mcpServers":{"docs":{"command":5}}}`,
		"empty command":           `{"mcpServers":{"docs":{"command":""}}}`,
		"command credential":      `{"mcpServers":{"docs":{"command":"tool --token opaque-token-value"}}}`,
		"url not a string":        `{"mcpServers":{"docs":{"command":"npx","url":5}}}`,
		"url credential":          `{"mcpServers":{"docs":{"url":"https://user:pass@mcp.example.com/mcp"}}}`,
		"args not a list":         `{"mcpServers":{"docs":{"command":"npx","args":"x"}}}`,
		"args non-string":         `{"mcpServers":{"docs":{"command":"npx","args":[5]}}}`,
		"args not a list value":   `{"mcpServers":{"docs":{"command":"npx","args":5}}}`,
		"args literal credential": `{"mcpServers":{"docs":{"command":"npx",` +
			`"args":["ghp_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"]}}}`,
		"args pair credential": `{"mcpServers":{"docs":{"command":"npx","args":["--token","opaque-token-value"]}}}`,
		"env not a table":      `{"mcpServers":{"docs":{"command":"npx","env":[]}}}`,
		"env non-string":       `{"mcpServers":{"docs":{"command":"npx","env":{"A":5}}}}`,
		"headers not a table":  `{"mcpServers":{"docs":{"url":"https://docs.example/mcp","headers":[]}}}`,
		"headers non-string":   `{"mcpServers":{"docs":{"url":"https://docs.example/mcp","headers":{"X-A":5}}}}`,
		"headers bad name":     `{"mcpServers":{"docs":{"url":"https://docs.example/mcp","headers":{"bad name":"x"}}}}`,
		"headers never copied": `{"mcpServers":{"docs":{"url":"https://docs.example/mcp","headers":{"Cookie":"x"}}}}`,
		"file reference":       `{"mcpServers":{"docs":{"command":"npx","args":["{file:/x}"]}}}`,
		"identity reference":   `{"mcpServers":{"docs":{"command":"npx","args":["{identity:me}"]}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := claudeMCPSeed(t, document)
			require.NotEmpty(t, result.Refusals, name)
			require.NotContains(t, result.Refusals[0].Explanation(), "opaque-token-value", name)
		})
	}
}

func TestClaudeCodeProjectionDecisionsDirectlyCoverTheGuards(t *testing.T) {
	t.Parallel()
	document := parsedEffect(t, `{"mcpServers":{"docs":{"command":"npx"}}}`)
	ctx := &PolicyContext{Direction: TransferSeed, Path: claudeMCPProjectionPath, Document: document}
	policy := claudeCodeTransferPolicy()
	require.Equal(t, Allow, claudeMCPProjectionDecision(nil, document.Root, ctx).Disposition)
	require.Equal(t, Refuse, claudeMCPProjectionDecision([]string{"model"}, document.Root, ctx).Disposition)
	servers := lookupMember(document, "mcpServers")
	require.Equal(t, Allow, claudeMCPProjectionDecision([]string{"mcpServers"}, servers, ctx).Disposition)
	server := lookupMember(document, "mcpServers", "docs")
	require.Equal(t, Refuse, claudeMCPServerMemberDecision(
		[]string{"mcpServers", "docs", "bogus"}, server, ctx).Disposition)
	require.Equal(t, Allow, policy.Decides(
		[]string{"mcpServers"}, servers, &PolicyContext{
			Direction: TransferSeed, Path: claudeMCPProjectionPath, Document: document,
		}).Disposition)
	unattended := policy.Decides([]string{"mcpServers", "docs"}, server, &PolicyContext{
		Direction: TransferSeed, Path: claudeMCPProjectionPath, Document: document, Unattended: true,
	})
	require.Equal(t, Refuse, unattended.Disposition)
	require.True(t, TransferRefusal{Meaning: unattended.Meaning}.NotRead())
	number := &configdecode.TransferValue{Kind: configdecode.TransferNumber, Scalar: "5"}
	require.Equal(t, Refuse, claudeMCPEnvDecision(
		[]string{"mcpServers", "docs", "env", "A"}, number).Disposition)
	require.Equal(t, Refuse, claudeMCPHeadersDecision(
		[]string{"mcpServers", "docs", "headers", "X-A"}, number, nil).Disposition)
}

func claudeAllowedDecision() Decision {
	return Decision{Disposition: Allow, ChildrenDecided: true}
}

func claudeRefusedDecision(reason TransferReason, meaning string) Decision {
	return Decision{Disposition: Refuse, Reason: reason, Meaning: meaning}
}

func claudePlainRefusedDecision(reason TransferReason) Decision {
	return Decision{Disposition: Refuse, Reason: reason}
}

func claudeMCPTextValue(value string) *configdecode.TransferValue {
	return &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: value}
}

func claudeMCPNumberValue() *configdecode.TransferValue {
	return &configdecode.TransferValue{Kind: configdecode.TransferNumber, Scalar: "5"}
}

func TestClaudeMCPDecisionHelpersReturnExactDecisions(t *testing.T) {
	t.Parallel()
	document := parsedEffect(t, `{"mcpServers":{"tools":{"command":"npx","args":["-y","pkg"],`+
		`"env":{"TOKEN":"${TOKEN}","PATH":"/usr/local/bin"},"headers":{"X-Title":"prod"}},`+
		`"docs":{"type":"http","url":"https://docs.example/mcp"}}}`)
	ctx := &PolicyContext{Direction: TransferSeed, Path: claudeMCPProjectionPath, Document: document}
	servers := lookupMember(document, "mcpServers")
	docs := lookupMember(document, "mcpServers", "docs")
	argsNode := lookupMember(document, "mcpServers", "tools", "args")
	envNode := lookupMember(document, "mcpServers", "tools", "env")
	headersNode := lookupMember(document, "mcpServers", "tools", "headers")
	argsDocument := parsedEffect(t, `{"mcpServers":{"tools":{"args":"x"}}}`)
	argsStringNode := lookupMember(argsDocument, "mcpServers", "tools", "args")

	for name, test := range map[string]struct {
		got  Decision
		want Decision
	}{
		"projection root": {
			claudeMCPProjectionDecision(nil, document.Root, ctx),
			Decision{Disposition: Allow, ChildrenDecided: false},
		},
		"projection foreign top level": {
			claudeMCPProjectionDecision([]string{"model"}, document.Root, ctx),
			claudePlainRefusedDecision(ReasonUnsupportedPath),
		},
		"projection non-object table": {
			claudeMCPProjectionDecision([]string{"mcpServers"}, claudeMCPNumberValue(), ctx),
			claudePlainRefusedDecision(ReasonValueOutsideDomain),
		},
		"projection server table": {
			claudeMCPProjectionDecision([]string{"mcpServers"}, servers, ctx),
			claudeAllowedDecision(),
		},
		"projection unattended server": {
			claudeMCPProjectionDecision([]string{"mcpServers", "docs"}, docs, &PolicyContext{
				Direction: TransferSeed, Path: claudeMCPProjectionPath, Document: document, Unattended: true,
			}),
			claudeRefusedDecision(ReasonValueOutsideDomain, claudeMCPProjectionUnchosenMeaning),
		},
		"projection valid server": {
			claudeMCPProjectionDecision([]string{"mcpServers", "docs"}, docs, ctx),
			claudeAllowedDecision(),
		},
		"projection unknown member key": {
			claudeMCPServerEntryDecision(claudeObjectValue(
				configdecode.TransferMember{Key: "oauth", Value: claudeMCPTextValue("true")},
			)),
			claudeRefusedDecision(ReasonValueOutsideDomain, "has a member agents-sandbox does not import: `oauth`"),
		},
		"projection unprintable member key": {
			claudeMCPServerEntryDecision(claudeObjectValue(
				configdecode.TransferMember{Key: "bad key", Value: claudeMCPTextValue("true")},
			)),
			claudeRefusedDecision(ReasonValueOutsideDomain, "has a member agents-sandbox does not import"),
		},
		"projection secret-shaped member key": {
			claudeMCPServerEntryDecision(claudeObjectValue(
				configdecode.TransferMember{Key: "sk-abcdefgh12345678", Value: claudeMCPTextValue("true")},
			)),
			claudeRefusedDecision(ReasonValueOutsideDomain, "has a member agents-sandbox does not import"),
		},
		"server entry not a table": {
			claudeMCPServerEntryDecision(claudeMCPNumberValue()),
			claudeRefusedDecision(ReasonValueOutsideDomain, "is not a server table"),
		},
		"server entry without endpoint": {
			claudeMCPServerEntryDecision(claudeObjectValue(
				configdecode.TransferMember{Key: keyArgs, Value: claudeArrayValue(claudeMCPTextValue("-y"))},
			)),
			claudeRefusedDecision(ReasonValueOutsideDomain, "has neither a `command` nor a `url`"),
		},
		"server entry allowed": {
			claudeMCPServerEntryDecision(docs),
			claudeAllowedDecision(),
		},
		"type allowed": {
			claudeMCPTypeDecision(claudeMCPTextValue("http")),
			claudeAllowedDecision(),
		},
		"type outside domain": {
			claudeMCPTypeDecision(claudeMCPTextValue("bogus")),
			claudeRefusedDecision(ReasonValueOutsideDomain, "has a type agents-sandbox does not import"),
		},
		"type non-string": {
			claudeMCPTypeDecision(claudeMCPNumberValue()),
			claudeRefusedDecision(ReasonValueOutsideDomain, "has a type agents-sandbox does not import"),
		},
		"command not a string": {
			claudeMCPCommandDecision(claudeMCPNumberValue()),
			claudePlainRefusedDecision(ReasonValueOutsideDomain),
		},
		"command empty": {
			claudeMCPCommandDecision(claudeMCPTextValue("")),
			claudePlainRefusedDecision(ReasonValueOutsideDomain),
		},
		"command reference": {
			claudeMCPCommandDecision(claudeMCPTextValue("${NODE}")),
			claudeRefusedDecision(ReasonUnauthorizedReference, "uses `${NAME}` in `command`, which is not imported"),
		},
		"command credential": {
			claudeMCPCommandDecision(claudeMCPTextValue("tool --token opaque-token-value")),
			claudeRefusedDecision(ReasonExcludedPath,
				"holds a literal credential in `command`, which has no host to scope it to; "+
					"declare it in `env.secret.yaml` and reference it as `${NAME}`"),
		},
		"command allowed": {
			claudeMCPCommandDecision(claudeMCPTextValue("npx")),
			claudeAllowedDecision(),
		},
		"url not a string": {
			claudeMCPURLDecision(claudeMCPNumberValue()),
			claudePlainRefusedDecision(ReasonValueOutsideDomain),
		},
		"url reference": {
			claudeMCPURLDecision(claudeMCPTextValue("https://${HOST}/mcp")),
			claudeRefusedDecision(ReasonUnauthorizedReference, "uses `${NAME}` in `url`, which is not imported"),
		},
		"url dollar": {
			claudeMCPURLDecision(claudeMCPTextValue("https://mcp.example.com/$MCP_PATH")),
			claudeRefusedDecision(ReasonUnauthorizedReference, "uses `$` expansion in `url`, which is not imported"),
		},
		"url credential": {
			claudeMCPURLDecision(claudeMCPTextValue("https://user:pass@mcp.example.com/mcp")),
			claudeRefusedDecision(ReasonExcludedPath,
				"holds a literal credential in `url`, which has no host to scope it to; "+
					"declare it in `env.secret.yaml` and reference it as `${NAME}`"),
		},
		"url not https": {
			claudeMCPURLDecision(claudeMCPTextValue("http://mcp.example.com/mcp")),
			claudeRefusedDecision(ReasonValueOutsideDomain,
				"has a `url` that is not an https URL with a literal DNS host and no userinfo, query or fragment"),
		},
		"url allowed": {
			claudeMCPURLDecision(claudeMCPTextValue("https://mcp.example.com/mcp")),
			claudeAllowedDecision(),
		},
		"args string in document": {
			claudeMCPArgsDecision(
				[]string{"mcpServers", "tools", "args"},
				argsStringNode,
				&PolicyContext{Direction: TransferSeed, Document: argsDocument},
			),
			claudePlainRefusedDecision(ReasonValueOutsideDomain),
		},
		"args string without document": {
			claudeMCPArgsDecision(
				[]string{"mcpServers", "tools", "args"},
				claudeMCPTextValue("npx"),
				&PolicyContext{Direction: TransferSeed},
			),
			claudeAllowedDecision(),
		},
		"args string reference": {
			claudeMCPArgsDecision(
				[]string{"mcpServers", "tools", "args"},
				claudeMCPTextValue("${PKG}"),
				&PolicyContext{Direction: TransferSeed},
			),
			claudeRefusedDecision(ReasonUnauthorizedReference, "uses `${NAME}` in `args`, which is not imported"),
		},
		"args not a list": {
			claudeMCPArgsDecision(
				[]string{"mcpServers", "tools", "args"}, claudeMCPNumberValue(), ctx,
			),
			claudePlainRefusedDecision(ReasonValueOutsideDomain),
		},
		"args non-string element": {
			claudeMCPArgsDecision(
				[]string{"mcpServers", "tools", "args"},
				claudeArrayValue(claudeMCPNumberValue()),
				ctx,
			),
			claudePlainRefusedDecision(ReasonValueOutsideDomain),
		},
		"args reference element": {
			claudeMCPArgsDecision(
				[]string{"mcpServers", "tools", "args"},
				claudeArrayValue(claudeMCPTextValue("${PKG}")),
				ctx,
			),
			claudeRefusedDecision(ReasonUnauthorizedReference, "uses `${NAME}` in `args`, which is not imported"),
		},
		"args credential": {
			claudeMCPArgsDecision(
				[]string{"mcpServers", "tools", "args"},
				claudeArrayValue(claudeMCPTextValue("--token"), claudeMCPTextValue("opaque-token-value")),
				ctx,
			),
			claudeRefusedDecision(ReasonExcludedPath,
				"holds a literal credential in `args`, which has no host to scope it to; "+
					"declare it in `env.secret.yaml` and reference it as `${NAME}`"),
		},
		"args allowed": {
			claudeMCPArgsDecision([]string{"mcpServers", "tools", "args"}, argsNode, ctx),
			claudeAllowedDecision(),
		},
		"arg allowed": {
			claudeMCPArgDecision("npx"),
			claudeAllowedDecision(),
		},
		"arg reference": {
			claudeMCPArgDecision("${PKG}"),
			claudeRefusedDecision(ReasonUnauthorizedReference, "uses `${NAME}` in `args`, which is not imported"),
		},
		"arg credential": {
			claudeMCPArgDecision("ghp_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"),
			claudeRefusedDecision(ReasonExcludedPath,
				"holds a literal credential in `args`, which has no host to scope it to; "+
					"declare it in `env.secret.yaml` and reference it as `${NAME}`"),
		},
		"env table not an object": {
			claudeMCPEnvDecision([]string{"mcpServers", "tools", "env"}, claudeMCPNumberValue()),
			claudePlainRefusedDecision(ReasonValueOutsideDomain),
		},
		"env table with non-string member": {
			claudeMCPEnvDecision(
				[]string{"mcpServers", "tools", "env"},
				claudeObjectValue(
					configdecode.TransferMember{Key: "A", Value: claudeMCPTextValue("ok")},
					configdecode.TransferMember{Key: "B", Value: claudeMCPNumberValue()},
				),
			),
			claudePlainRefusedDecision(ReasonValueOutsideDomain),
		},
		"env table allowed": {
			claudeMCPEnvDecision([]string{"mcpServers", "tools", "env"}, envNode),
			claudeAllowedDecision(),
		},
		"env entry too deep": {
			claudeMCPEnvDecision(
				[]string{"mcpServers", "tools", "env", "PATH", "extra"}, claudeMCPTextValue("/usr/local/bin"),
			),
			claudePlainRefusedDecision(ReasonValueOutsideDomain),
		},
		"env entry not a string": {
			claudeMCPEnvDecision([]string{"mcpServers", "tools", "env", "A"}, claudeMCPNumberValue()),
			claudePlainRefusedDecision(ReasonValueOutsideDomain),
		},
		"env reference allowed": {
			claudeMCPEnvDecision([]string{"mcpServers", "tools", "env", "TOKEN"}, claudeMCPTextValue("${TOKEN}")),
			claudeAllowedDecision(),
		},
		"env default reference": {
			claudeMCPEnvDecision(
				[]string{"mcpServers", "tools", "env", "TOKEN"}, claudeMCPTextValue("${TOKEN:-default}"),
			),
			claudeRefusedDecision(ReasonUnauthorizedReference,
				"uses `${VAR:-default}` in `env`, which is not imported"),
		},
		"env reference credential": {
			claudeMCPEnvDecision(
				[]string{"mcpServers", "tools", "env", "TOKEN"},
				claudeMCPTextValue("${TOKEN}ghp_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"),
			),
			claudeRefusedDecision(ReasonExcludedPath,
				"holds a literal credential in `env`, which has no host to scope it to; "+
					"declare it in `env.secret.yaml` and reference it as `${NAME}`"),
		},
		"env literal credential": {
			claudeMCPEnvDecision(
				[]string{"mcpServers", "tools", "env", "GITHUB_TOKEN"}, claudeMCPTextValue("ghp_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"),
			),
			claudeRefusedDecision(ReasonExcludedPath,
				"holds a literal credential in `env`, which has no host to scope it to; "+
					"declare it in `env.secret.yaml` and reference it as `${NAME}`"),
		},
		"env literal safe": {
			claudeMCPEnvDecision(
				[]string{"mcpServers", "tools", "env", "PATH"}, claudeMCPTextValue("/usr/local/bin"),
			),
			claudeAllowedDecision(),
		},
		"headers table not an object": {
			claudeMCPHeadersDecision([]string{"mcpServers", "docs", "headers"}, claudeMCPNumberValue(), nil),
			claudePlainRefusedDecision(ReasonValueOutsideDomain),
		},
		"headers table with non-string member": {
			claudeMCPHeadersDecision(
				[]string{"mcpServers", "docs", "headers"},
				claudeObjectValue(
					configdecode.TransferMember{Key: "X-Ok", Value: claudeMCPTextValue("ok")},
					configdecode.TransferMember{Key: "X-Bad", Value: claudeMCPNumberValue()},
				), nil,
			),
			claudePlainRefusedDecision(ReasonValueOutsideDomain),
		},
		"headers table allowed": {
			claudeMCPHeadersDecision([]string{"mcpServers", "tools", "headers"}, headersNode, nil),
			claudeAllowedDecision(),
		},
		"headers entry too deep": {
			claudeMCPHeadersDecision(
				[]string{"mcpServers", "docs", "headers", "X-Title", "extra"}, claudeMCPTextValue("prod"), nil,
			),
			claudePlainRefusedDecision(ReasonValueOutsideDomain),
		},
		"headers entry not a string": {
			claudeMCPHeadersDecision(
				[]string{"mcpServers", "docs", "headers", "X-Title"}, claudeMCPNumberValue(), nil,
			),
			claudePlainRefusedDecision(ReasonValueOutsideDomain),
		},
		"header bad name": {
			claudeMCPHeadersDecision(
				[]string{"mcpServers", "docs", "headers", "bad name"}, claudeMCPTextValue("x"), nil,
			),
			claudeRefusedDecision(ReasonMCPHeaderUnsupported, "has a header agents-sandbox does not import"),
		},
		"header never copied": {
			claudeMCPHeadersDecision(
				[]string{"mcpServers", "docs", "headers", "Cookie"}, claudeMCPTextValue("x"), nil,
			),
			claudeRefusedDecision(ReasonMCPHeaderUnsupported, "has a header agents-sandbox does not import"),
		},
		"header plain allowed": {
			claudeMCPHeadersDecision(
				[]string{"mcpServers", "docs", "headers", "X-Title"}, claudeMCPTextValue("prod"), nil,
			),
			claudeAllowedDecision(),
		},
		"header empty allowed": {
			claudeMCPHeadersDecision(
				[]string{"mcpServers", "docs", "headers", "X-Title"}, claudeMCPTextValue("   "), nil,
			),
			claudeAllowedDecision(),
		},
		"header reference refused": {
			claudeMCPHeadersDecision(
				[]string{"mcpServers", "docs", "headers", "X-Title"},
				claudeMCPTextValue("Bearer ${DOCS_TOKEN}"), nil,
			),
			claudeRefusedDecision(ReasonExcludedPath,
				"holds a header credential, which needs a secret; declare it in `env.secret.yaml` and "+
					"reference it as `${NAME}`"),
		},
		"header literal refused": {
			claudeMCPHeadersDecision(
				[]string{"mcpServers", "docs", "headers", "X-Title"},
				claudeMCPTextValue("ghp_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"), nil,
			),
			claudeRefusedDecision(ReasonExcludedPath,
				"holds a header credential, which needs a secret; declare it in `env.secret.yaml` and "+
					"reference it as `${NAME}`"),
		},
		"secret header env reference refused": {
			claudeMCPHeadersDecision(
				[]string{"mcpServers", "docs", "headers", "Authorization"},
				claudeMCPTextValue("Bearer {env:DOCS_TOKEN}"), nil,
			),
			claudeRefusedDecision(ReasonUnauthorizedReference,
				"uses `{env:NAME}` in `headers`, which is not imported"),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, test.want, test.got)
		})
	}
}

func claudeArrayValue(elements ...*configdecode.TransferValue) *configdecode.TransferValue {
	return &configdecode.TransferValue{
		Kind: configdecode.TransferArray, Scalar: "", Tag: "",
		Members: nil, Elements: elements, Offset: 0,
	}
}

func claudeObjectValue(members ...configdecode.TransferMember) *configdecode.TransferValue {
	return &configdecode.TransferValue{
		Kind: configdecode.TransferObject, Scalar: "", Tag: "",
		Members: members, Elements: nil, Offset: 0,
	}
}

func TestClaudeMCPArgumentAndReferenceHelpers(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		got  bool
		want bool
	}{
		"dollar name":         {claudeMCPDollarReferencesOnly("${TOKEN}"), true},
		"dollar plain around": {claudeMCPDollarReferencesOnly("a${TOKEN}b"), true},
		"plain text":          {claudeMCPDollarReferencesOnly("plain"), true},
		"unterminated dollar": {claudeMCPDollarReferencesOnly("${TOKEN"), false},
		"invalid dollar name": {claudeMCPDollarReferencesOnly("${not-name}"), false},
		"default dollar":      {claudeMCPDollarReferencesOnly("${TOKEN:-default}"), false},
		"env reference":       {claudeMCPDollarReferencesOnly("{env:TOKEN}"), false},
		"file reference":      {claudeMCPDollarReferencesOnly("{file:/x}"), false},
		"identity reference":  {claudeMCPDollarReferencesOnly("{identity:me}"), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, test.want, test.got)
		})
	}

	for name, test := range map[string]struct {
		key   string
		value string
		want  bool
	}{
		"secret in trailing rest": {
			"PATH", "x${A}ghp_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", true,
		},
		"secret in before a later reference": {
			"PATH", "x${A}ghp_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa${B}y", true,
		},
		"reference only": {"PATH", "${TOKEN}", false},
		"plain path":     {"PATH", "/usr/local/bin", false},
		"secret literal": {
			"TOKEN", "ghp_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, test.want, claudeMCPLiteralRemainderLeaks(test.key, test.value))
		})
	}

	for name, test := range map[string]struct {
		value string
		want  bool
	}{
		"secret-shaped value": {"ghp_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", true},
		"assignment value":    {"API_TOKEN=abcdef", true},
		"plain value":         {"plain", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, test.want, claudeMCPTextCredential(test.value))
		})
	}

	for name, test := range map[string]struct {
		value   string
		meaning string
		isRef   bool
	}{
		"default": {
			value:   "${VAR:-default}",
			meaning: "uses `${VAR:-default}` in `command`, which is not imported", isRef: true,
		},
		"env": {
			value:   "{env:TOKEN}",
			meaning: "uses `{env:NAME}` in `command`, which is not imported", isRef: true,
		},
		"file": {
			value:   "{file:/x}",
			meaning: "uses `{file:...}` in `command`, which is not imported", isRef: true,
		},
		"identity": {
			value:   "{identity:me}",
			meaning: "uses `{identity:...}` in `command`, which is not imported", isRef: true,
		},
		"dollar": {
			value:   "${TOKEN}",
			meaning: "uses `${NAME}` in `command`, which is not imported", isRef: true,
		},
		"dollar with text": {
			value:   "prefix ${TOKEN}",
			meaning: "uses `${NAME}` in `command`, which is not imported", isRef: true,
		},
		"none": {value: "plain", meaning: "", isRef: false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			meaning, isReference := claudeMCPReferenceMeaning("command", test.value)
			require.Equal(t, test.meaning, meaning)
			require.Equal(t, test.isRef, isReference)
		})
	}
}

func TestClaudeMCPSandboxReferenceSkipsOnlyProjectedEnvEntries(t *testing.T) {
	t.Parallel()
	policy := claudeCodePolicy{}
	for name, test := range map[string]struct {
		keyPath []string
		want    bool
	}{
		"projected env entry":        {[]string{"mcpServers", "tools", "env", "TOKEN"}, true},
		"deeper projected env entry": {[]string{"mcpServers", "tools", "env", "TOKEN", "x"}, true},
		"too short":                  {[]string{"mcpServers", "tools", "env"}, false},
		"wrong top-level table":      {[]string{"other", "tools", "env", "TOKEN"}, false},
		"wrong member table":         {[]string{"mcpServers", "tools", "args", "TOKEN"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, test.want, policy.sandboxReference(test.keyPath, "${TOKEN}"))
		})
	}
}

func TestClaudeCodePolicyDecidesWithoutAContext(t *testing.T) {
	t.Parallel()
	policy := claudeCodeTransferPolicy()
	node := claudeMCPTextValue("sonnet")

	decision := policy.Decides([]string{"model"}, node, nil)

	require.Equal(t, Allow, decision.Disposition)
}
