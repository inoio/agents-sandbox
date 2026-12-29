package transfer

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
)

func TestReviewImportNamesEachSettingAndItsLine(t *testing.T) {
	t.Parallel()
	result := review(t, claudeCodeTransferPolicy(), claudeSettings(
		"{\n  \"model\": \"opus\",\n  \"env\": {\n    \"aB1\": \"x\",\n    \"c D\": \"y\"\n  }\n}"))

	require.Equal(t, "model", result.Settings[0].Name)
	require.Equal(t, 2, result.Settings[0].Line)
	require.Equal(t, "env.entry 1", result.Settings[1].Name)
	require.Equal(t, 4, result.Settings[1].Line)
	require.Equal(t, "env.entry 2", result.Settings[2].Name)
	require.Equal(t, 5, result.Settings[2].Line)
}

func TestReviewImportGivesNoLineForTOML(t *testing.T) {
	t.Parallel()
	result := review(t, codexTransferPolicy(), codexConfigFile("model = \"m\"\n"))

	require.Zero(t, namedSetting(t, result, "model").Line)
}

func TestReviewImportShowsReviewedValuesAndCommandsWhole(t *testing.T) {
	t.Parallel()
	long := strings.Repeat(`"Bash(ls)",`, 30) + `"Read(x)"`
	result := review(t, claudeCodeTransferPolicy(), claudeSettings(`{
		"model": "opus",
		"verbose": true,
		"permissions": {"deny": ["Read(./.env)", "Bash(rm -rf *)"], "allow": [`+long+`]},
		"statusLine": {"type": "command", "command": "jq -r .model.display_name"},
		"mcpServers": {
			"local": {"command": "npx", "args": ["-y", "a b", ""]},
			"hidden": {"command": "run\nrm"},
			"unnamed": {"command": ["npx", "x"]},
			"nested": {"command": "npx", "args": [{"a": 1}]}
		},
		"text": "value", "number": 3, "flag": false, "nothing": null, "list": [1], "table": {"a": 1, "b": 2}
	}`))

	for name, shown := range map[string]string{
		"model":              "opus",
		"verbose":            "true",
		"permissions.deny":   "Read(./.env), Bash(rm -rf *)",
		"permissions.allow":  "a list with 31 entries",
		"statusLine":         "jq -r .model.display_name",
		"mcpServers.local":   `npx -y "a b" ""`,
		"mcpServers.hidden":  "a table with 1 entry",
		"mcpServers.unnamed": "npx x",
		"mcpServers.nested":  "a table with 2 entries",
		"text":               "text",
		"number":             "a number",
		"flag":               "true or false",
		"nothing":            "empty",
		"list":               "a list with 1 entry",
		"table":              "a table with 2 entries",
	} {
		require.Equal(t, shown, namedSetting(t, result, name).Shown, name)
	}
}

func TestReviewImportShowsAProgramGivenAsAList(t *testing.T) {
	t.Parallel()
	result := review(t, codexTransferPolicy(), codexConfigFile("notify = [\"terminal-notifier\", \"-x\"]\n"))

	require.Equal(t, "terminal-notifier -x", namedSetting(t, result, "notify").Shown)
}

func TestReviewImportGivesTheValueOnRequest(t *testing.T) {
	t.Parallel()
	result := review(t, claudeCodeTransferPolicy(), claudeSettings(
		`{"fooPolicy": {"mode": "strict\u202e", "limits": [1, true, null]}, "big": "`+
			strings.Repeat("a ", 2100)+`"}`))

	//nolint:testifylint // the exact escaping and spacing is what a dialog prints
	require.Equal(t, `{"mode": "strict\u202e", "limits": [1, true, null]}`,
		namedSetting(t, result, "fooPolicy").Value)
	require.Equal(t, valueTooLong, namedSetting(t, result, "big").Value)
}

func TestReviewImportHidesRecognisedSecrets(t *testing.T) {
	t.Parallel()
	const key = "sk-ant-REDACTED"
	result := review(t, claudeCodeTransferPolicy(), claudeSettings(`{
		"env": {"ANTHROPIC_API_KEY": "short", "ANTHROPIC_AUTH_TOKEN": "`+key+`"},
		"copy": {"a": "see `+key+`", "`+key+`": 1},
		"apiKeyHelper": "print-the-key"
	}`))

	// The copy of the credential refuses the unit, and its line still hides it.
	require.NotEmpty(t, result.Refusals)
	apiKey := namedSetting(t, result, "env.ANTHROPIC_API_KEY+env.ANTHROPIC_AUTH_TOKEN")
	require.Equal(t, "env.ANTHROPIC_API_KEY = (hidden)\nenv.ANTHROPIC_AUTH_TOKEN = (hidden)", apiKey.Value)
	require.NotContains(t, apiKey.Shown, "short")
	require.NotContains(t, apiKey.Shown, key)
	copied := namedSetting(t, result, "copy")
	require.NotContains(t, copied.Value+copied.Shown, key)
	helper := namedSetting(t, result, "apiKeyHelper")
	require.Empty(t, helper.Value)
	require.Empty(t, helper.Shown)
}

func TestReviewImportNamesTheSecretsASettingStores(t *testing.T) {
	t.Parallel()
	result := review(t, claudeCodeTransferPolicy(), claudeSettings(
		`{"env": {"ANTHROPIC_API_KEY": "sk-ant-REDACTED"}, "model": "opus", "apiKeyHelper": "x"}`))

	require.Equal(t,
		[]HeaderSecret{{Path: []string{"env", "ANTHROPIC_API_KEY"}, Host: claudeCodeAPIHost}},
		namedSetting(t, result, "env.ANTHROPIC_API_KEY").Secrets)
	require.Empty(t, namedSetting(t, result, "model").Secrets)
}

func TestWriteBackSettingHidesAStoredHostThatIsACredential(t *testing.T) {
	t.Parallel()
	const credential = "zqxwvutsrqp"
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON,
		[]byte(`{"provider":{"p":{"options":{"apiKey":"other-key","baseURL":"https://api.example.com"}}}}`), 1<<20)
	require.NoError(t, err)
	secret := HeaderSecret{
		Path: []string{"provider", "p", "options", "apiKey"}, Host: credential,
	}
	texts := &lineTexts{
		files:   map[string][]byte{},
		secrets: []string{credential},
		stored:  map[string][]HeaderSecret{unitJSONC: {secret}},
		unnamed: 0,
	}
	part := settingPart{
		paths:  [][]string{{"provider", "p"}},
		nodes:  []*configdecode.TransferValue{lookupMember(document, "provider", "p")},
		effect: harmless, leftOut: "", mcpServer: "",
	}
	setting := unitSetting{file: unitJSONC, document: document, part: part}
	//exhaustruct:ignore // describeWriteBack fills the fields it renders
	line := ImportSetting{}

	texts.describeWriteBack(&line, setting)

	require.Len(t, line.Secrets, 1)
	require.Equal(t, secret.Path, line.Secrets[0].Path)
	require.Empty(t, line.Secrets[0].Host)
}

func TestReviewImportNamesWhatTakingASettingOverAuthorizes(t *testing.T) {
	t.Parallel()
	result := review(t, claudeCodeTransferPolicy(), claudeSettings(
		`{"model": "opus", "fooPolicy": true, "bar": {"a": 1}}`))

	require.Empty(t, namedSetting(t, result, "model").Consent)
	require.Equal(t, []DeclarablePath{{Path: []string{"fooPolicy"}, Container: false}},
		namedSetting(t, result, "fooPolicy").Consent)
	require.Equal(t, []DeclarablePath{{Path: []string{"bar"}, Container: true}},
		namedSetting(t, result, "bar").Consent)
}

func TestReviewImportRefusesASettingNoPatternCanName(t *testing.T) {
	t.Parallel()
	result := review(t, claudeCodeTransferPolicy(), claudeSettings(`{"a/b": true, "model": "opus"}`))

	setting := result.Settings[0]
	require.NotNil(t, setting.Refusal)
	require.Equal(t, ReasonUnsupportedPath, setting.Refusal.Reason)
	require.Empty(t, setting.Consent)
	require.Equal(t, [][]string{{"a/b"}}, result.LeftOutPaths[".claude/settings.json"])
}

func parsedValue(t *testing.T, content string) *configdecode.TransferValue {
	t.Helper()
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(`{"v":`+content+`}`), 1<<20)
	require.NoError(t, err)
	return document.Root.Members[0].Value
}

func TestLineTextShowsOnlyWhatItCanShowWhole(t *testing.T) {
	t.Parallel()
	texts := &lineTexts{secrets: []string{"abcdefgh1234"}}

	for text, want := range map[string]bool{
		strings.Repeat("ä ", 100):          true,
		strings.Repeat("ä ", 100) + "a":    false,
		"a\tb":                             false,
		"a\u202eb":                         false,
		"\xff":                             false,
		"see abcdefgh1234":                 false,
		"ghp_" + strings.Repeat("aB3", 12): false,
		"abcdefgh":                         true,
	} {
		require.Equal(t, want, texts.showable(text), "%q", text)
	}
}

func TestLineTextShowsScalarsAndListsOfThem(t *testing.T) {
	t.Parallel()
	texts := &lineTexts{}

	for content, want := range map[string]string{`"a"`: "a", `[1, true, "b"]`: "1, true, b"} {
		text, whole := texts.plain(parsedValue(t, content))
		require.True(t, whole, content)
		require.Equal(t, want, text)
	}
	long := `"` + strings.Repeat("a ", 60) + `"`
	for _, content := range []string{
		`{}`, `{"a": 1}`, `[{}]`, `[[]]`, `["a", "b\n"]`, `[` + long + `, ` + long + `]`,
	} {
		_, whole := texts.plain(parsedValue(t, content))
		require.False(t, whole, content)
	}
}

func TestLineTextShowsACommandOnlyWhole(t *testing.T) {
	t.Parallel()
	texts := &lineTexts{}

	for content, want := range map[string]string{
		`"jq -r .a"`:                           "jq -r .a",
		`{"command": "jq -r .a"}`:              "jq -r .a",
		`{"command": "npx", "args": ["a b"]}`:  `npx "a b"`,
		`["` + strings.Repeat("a", 200) + `"]`: strings.Repeat("a", 200),
	} {
		text, whole, _ := texts.command(parsedValue(t, content), false)
		require.True(t, whole, content)
		require.Equal(t, want, text)
	}
	half := `"` + strings.Repeat("a", 100) + `"`
	for _, content := range []string{`[]`, `{}`, `[1]`, `["a \n", "b"]`, `[` + half + `, ` + half + `]`} {
		_, whole, _ := texts.command(parsedValue(t, content), false)
		require.False(t, whole, content)
	}
}

func TestReviewImportBoundsTheValueOnRequest(t *testing.T) {
	t.Parallel()
	// The quotes around the value count.
	longest := strings.Repeat("a ", 2047)
	result := review(t, claudeCodeTransferPolicy(), claudeSettings(
		`{"fits": "`+longest+`", "over": "`+longest+`a"}`))

	require.Equal(t, `"`+longest+`"`, namedSetting(t, result, "fits").Value)
	require.Equal(t, valueTooLong, namedSetting(t, result, "over").Value)
}

func TestReviewImportShowsWhatStandsBesideAStoredSecret(t *testing.T) {
	t.Parallel()
	claude := review(t, claudeCodeTransferPolicy(), claudeSettings(
		`{"env": {"ANTHROPIC_API_KEY": "tiny", "ANTHROPIC_BASE_URL": "https://llm.example.com"}}`))
	codex := review(t, codexTransferPolicy(), codexConfigFile(
		"[model_providers.acme]\nbase_url = \"https://llm.example.com\"\n"+
			"experimental_bearer_token = \"tiny\"\nwire_api = \"responses\"\n"))

	require.Equal(t, "https://llm.example.com", claude.Settings[0].Shown)
	//nolint:testifylint // the exact spacing is what a dialog prints
	require.Equal(t,
		`{"base_url": "https://llm.example.com", "experimental_bearer_token": (hidden), "wire_api": "responses"}`,
		namedSetting(t, codex, "model_providers.acme").Value)
}

func TestReviewImportHidesACredentialOfARefusedSettingWhereverItStands(t *testing.T) {
	t.Parallel()
	result := review(t, claudeCodeTransferPolicy(), claudeSettings(
		`{"apiKeyHelper": "echo token=abcdefgh1234", "note": ["abcdefgh1234", "plain"]}`))

	require.Equal(t, `[(hidden), "plain"]`, namedSetting(t, result, "note").Value)
}

func TestReviewImportAuthorizesNothingForARefusedSetting(t *testing.T) {
	t.Parallel()
	result := review(t, claudeCodeTransferPolicy(), claudeSettings(
		`{"foo": {"ok": 1, "apiKey": "abc123def456"}, "bar": true}`))

	require.NotNil(t, namedSetting(t, result, "foo").Refusal)
	require.Empty(t, namedSetting(t, result, "foo").Consent)
	require.NotEmpty(t, namedSetting(t, result, "bar").Consent)
}

func TestReviewImportAuthorizesNothingInsideARefusedProvider(t *testing.T) {
	t.Parallel()
	result := review(t, codexTransferPolicy(), codexConfigFile(
		"[model_providers.acme]\nbase_url = \"https://llm.example.com\"\nfoo = 1\n"+
			"[model_providers.acme.http_headers]\nx = \"y\"\n"))

	require.NotNil(t, result.Settings[0].Refusal)
	require.Empty(t, result.Settings[0].Consent)
}

func TestReviewImportHidesAShortStoredSecretWhereverItStands(t *testing.T) {
	t.Parallel()
	result := review(t, claudeCodeTransferPolicy(), claudeSettings(
		`{"env": {"ANTHROPIC_API_KEY": "tiny"}, "apiKeyHelper": "x", "note": "tiny", "tiny": 1}`), 0)

	note := namedSetting(t, result, "note")
	require.Equal(t, hiddenValue, note.Value)
	for _, setting := range result.Settings {
		require.NotContains(t, setting.Name+setting.Shown+setting.Value, "tiny")
	}
}

func TestLineTextHidesAComposedNameThatHoldsACredential(t *testing.T) {
	t.Parallel()
	texts := &lineTexts{secrets: []string{"provider.anthropic"}}

	require.Equal(t, "entry 1", texts.name([]string{"provider", "anthropic", "options", "apiKey"}))
}

func TestReviewImportHidesSecretsInNamesAndNumbers(t *testing.T) {
	t.Parallel()
	result := review(t, claudeCodeTransferPolicy(), claudeSettings(
		`{"apiKeyHelper": "echo password=12345678", "12345678": 12345678}`))

	setting := result.Settings[1]
	require.Equal(t, "entry 1", setting.Name)
	require.Equal(t, hiddenValue, setting.Value)
}

func TestReviewImportAuthorizesWhatIsNeededBesideARefusedSetting(t *testing.T) {
	t.Parallel()
	result := review(t, claudeCodeTransferPolicy(), claudeSettings(
		`{"mcpServers": {"ok": {"command": "npx"}, "bad": {"apiKey": "sample-secret"}}}`))

	require.NotNil(t, namedSetting(t, result, "mcpServers.bad").Refusal)
	require.Equal(t, []DeclarablePath{{Path: []string{"mcpServers", "ok"}, Container: true}},
		namedSetting(t, result, "mcpServers.ok").Consent)
	require.Empty(t, namedSetting(t, result, "mcpServers.bad").Consent)
}

func TestLineTextShowsDifferentArgumentsDifferently(t *testing.T) {
	t.Parallel()
	texts := &lineTexts{}

	for content, want := range map[string]string{
		`["echo", "a b"]`:                          `echo "a b"`,
		`["echo", "\"a", "b\""]`:                   `echo "\"a" "b\""`,
		`["echo", "'a", "b\\c"]`:                   `echo "'a" "b\\c"`,
		`["a b"]`:                                  `"a b"`,
		`{"command": ["a b"]}`:                     `"a b"`,
		`{"command": "a b", "args": []}`:           `a b`,
		`{"command": "sh -c 'x'"}`:                 `sh -c 'x'`,
		`{"command": "a b", "args": ["c"]}`:        `"a b" c`,
		`{"command": ["a b"], "args": []}`:         `"a b"`,
		`{"command": "a b", "headersHelper": "c"}`: `"a b" c`,
	} {
		text, whole, _ := texts.command(parsedValue(t, content), false)
		require.True(t, whole, content)
		require.Equal(t, want, text, content)
	}
}

func TestReviewImportGivesTheLineTheSettingStartsOn(t *testing.T) {
	t.Parallel()
	result := review(t, claudeCodeTransferPolicy(), claudeSettings(
		"\ufeff{\n  \"model\":\n    \"opus\",\n  \"env\": {\n    \"FOO\":\n\n \"1\"\n  }\n}"))

	require.Equal(t, 2, namedSetting(t, result, "model").Line)
	require.Equal(t, 5, namedSetting(t, result, "env.FOO").Line)
}

func TestReviewImportHidesNothingForAnEmptyStoredValue(t *testing.T) {
	t.Parallel()
	result := review(t, claudeCodeTransferPolicy(), claudeSettings(
		`{"env": {"ANTHROPIC_API_KEY": ""}, "model": "opus"}`))

	require.Equal(t, "opus", namedSetting(t, result, "model").Shown)
}

func TestLineTextsHideNothingForAnEmptyStoredValue(t *testing.T) {
	t.Parallel()
	//exhaustruct:ignore // only what the hiding reads
	member := WalkedMember{Copied: true, Result: TransferResult{storedValues: []string{"", "tiny"}}}
	unit := &importUnit{}

	texts := unit.lineTexts(UnitWalk{Members: []WalkedMember{member}})

	require.False(t, texts.hides("plain"))
	require.True(t, texts.hides("tiny"))
}

func TestReviewImportNumbersANameWithATokenRun(t *testing.T) {
	t.Parallel()
	result := review(t, claudeCodeTransferPolicy(), claudeSettings(`{"q7rk2mzp9xlt4vbn8yhd": true}`))

	require.Equal(t, "entry 1", result.Settings[0].Name)
}

func TestLineTextsHideACredentialOfTheUnitInTheTextAReasonNames(t *testing.T) {
	t.Parallel()
	//exhaustruct:ignore // only what the hiding reads
	texts := &lineTexts{secrets: []string{"plainvalue"}}

	require.Equal(t, foreignHostWarning("(hidden)"),
		texts.reason(unreviewedEndpoint("plainvalue.example.com", false, true)))
	require.Equal(t, foreignHostWarning("llm.example.com"),
		texts.reason(unreviewedEndpoint("llm.example.com", false, true)))
	require.Equal(t, "runs a program", texts.reason(runsProgram("runs a program")))
}

func TestLineTextsHideAHostWrittenWithEscapes(t *testing.T) {
	t.Parallel()
	//exhaustruct:ignore // only what the hiding reads
	texts := &lineTexts{secrets: []string{"plainvalue"}}

	require.Equal(t, foreignHostWarning("(hidden)"),
		texts.reason(unreviewedEndpoint("plainvalue.münchen.example", false, true)))
}

func TestLineTextsKeepAReasonThatNamesNoConfigText(t *testing.T) {
	t.Parallel()
	// An empty credential is held by every text, also by the one not named.
	//exhaustruct:ignore // only what the hiding reads
	texts := &lineTexts{secrets: []string{""}}

	require.Equal(t, "runs a program", texts.reason(runsProgram("runs a program")))
}

func TestLineTextKeepsAnArgumentAShellWouldExpandLiteral(t *testing.T) {
	t.Parallel()
	texts := &lineTexts{}

	for content, want := range map[string]string{
		`["a", "$(node -v)"]`:                `a '$(node -v)'`,
		"[\"a\", \"`id`\"]":                  "a '`id`'",
		`["a", "x;npm"]`:                     `a 'x;npm'`,
		`{"command": "a", "args": ["$'b'"]}`: `a '$'\''b'\'''`,
		`"a $(id)"`:                          `a $(id)`,
	} {
		text, whole, _ := texts.command(parsedValue(t, content), false)
		require.True(t, whole, content)
		require.Equal(t, want, text, content)
	}
}
