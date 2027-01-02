package transfer

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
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
		"text": "value", "number": 3, "flag": false, "nothing": null, "list": [1], "table": {"a": 1, "b": 2}
	}`))

	for name, shown := range map[string]string{
		"model":             "opus",
		"verbose":           "true",
		"permissions.deny":  "Read(./.env), Bash(rm -rf *)",
		"permissions.allow": "a list with 31 entries",
		"statusLine":        "jq -r .model.display_name",
		"text":              "text",
		"number":            "a number",
		"flag":              "true or false",
		"nothing":           "empty",
		"list":              "a list with 1 entry",
		"table":             "a table with 2 entries: `a`, `b`",
	} {
		require.Equal(t, shown, namedSetting(t, result, name).Shown, name)
	}
}

func TestReviewImportShowsALocalMCPCommandArgvWithQuotedWords(t *testing.T) {
	t.Parallel()
	result := review(t, opencode2TransferPolicy(), []UnitFile{{Path: unitJSONC, Content: []byte(
		`{"mcp":{"servers":{"everything":{"type":"local",` +
			`"command":["npx","-y","@modelcontextprotocol/server-everything","a b"]}}}}`)}})

	setting := namedSetting(t, result, "mcp.servers.everything")
	require.Equal(t, `npx -y @modelcontextprotocol/server-everything "a b"`, setting.Shown)
	require.Equal(t, []string{`npx -y @modelcontextprotocol/server-everything "a b"`}, setting.Commands)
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

	// The copy of the credential asks as a collision, and its line still hides it.
	require.NotEmpty(t, result.PlainTextCollisions)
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
		[]HeaderSecret{
			{
				Path: []string{
					"env",
					"ANTHROPIC_API_KEY",
				},
				Host:         claudeCodeAPIHost,
				HeaderFields: []string{claudeAPIKeyHeader},
			},
		},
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

func TestWriteBackSettingShowsEscapedTextAndKeepsStoredSecretsHidden(t *testing.T) {
	t.Parallel()
	const credential = "sk-ant-REDACTED"
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(
		`{"provider":{"p":{"model":"line\nbreak","apiKey":"`+credential+`"}}}`), 1<<20)
	require.NoError(t, err)
	partPath := []string{"provider", "p"}
	secret := HeaderSecret{Path: []string{"provider", "p", "apiKey"}, Host: "api.example.com"}
	texts := &lineTexts{
		files:   map[string][]byte{},
		secrets: []string{credential},
		stored:  map[string][]HeaderSecret{unitJSONC: {secret}},
		unnamed: 0,
	}
	setting := unitSetting{file: unitJSONC, document: document, part: settingPart{
		paths: [][]string{partPath}, nodes: []*configdecode.TransferValue{lookupMember(document, partPath...)},
	}}
	var line ImportSetting

	texts.describeWriteBack(&line, setting)

	//nolint:testifylint // the redacted value is intentionally not valid JSON
	require.Equal(t, `{"model": "line\nbreak", "apiKey": (hidden)}`, line.Value)
	require.True(t, line.Selectable)
	require.NotContains(t, line.Value, credential)
	require.Equal(t, "api.example.com", line.Secrets[0].Host)
}

func TestWriteBackSettingOffersALargeListByItsSizeAndShowsEveryEntryOnRequest(t *testing.T) {
	t.Parallel()
	rules := make([]string, 0, 150)
	for index := range 150 {
		rules = append(rules, "Read(/very/long/path/number-"+strconv.Itoa(index)+"/file.txt)")
	}
	rules[0] = "line\nbreak"
	encoded, err := json.Marshal(map[string]any{"permissions": map[string]any{"deny": rules}})
	require.NoError(t, err)
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, encoded, 1<<20)
	require.NoError(t, err)
	texts := &lineTexts{files: map[string][]byte{}, stored: map[string][]HeaderSecret{}, unnamed: 0}
	setting := unitSetting{file: unitJSONC, document: document, part: settingPart{
		paths: [][]string{{"permissions", "deny"}},
		nodes: []*configdecode.TransferValue{lookupMember(document, "permissions", "deny")},
	}}
	var line ImportSetting

	texts.describeWriteBack(&line, setting)

	require.True(t, line.Large)
	require.False(t, line.TooLarge)
	require.True(t, line.Selectable)
	require.Equal(t, "150 entries", line.Shown)
	require.True(t, strings.HasPrefix(line.Value, "[\n"))
	require.Contains(t, line.Value, "\n  \"line\\nbreak\",\n")
	require.Contains(t, line.Value, "\n  \""+rules[149]+"\"\n]")
	require.Equal(t, 151, strings.Count(line.Value, "\n"))
}

func TestWriteBackSettingKeepsTheInlineValueAtItsExactLimit(t *testing.T) {
	t.Parallel()
	inline := strings.Repeat("x", maxValueBytes-2)
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(
		`{"model":"`+inline+`"}`), 1<<20)
	require.NoError(t, err)
	texts := &lineTexts{files: map[string][]byte{}, stored: map[string][]HeaderSecret{}, unnamed: 0}
	setting := unitSetting{file: unitJSONC, document: document, part: settingPart{
		paths: [][]string{{"model"}}, nodes: []*configdecode.TransferValue{lookupMember(document, "model")},
	}}
	var line ImportSetting

	texts.describeWriteBack(&line, setting)

	require.False(t, line.Large)
	require.False(t, line.TooLarge)
	require.True(t, line.Selectable)
	require.Equal(t, `"`+inline+`"`, line.Value)
}

func TestWriteBackSettingShowsALargeObjectWithStoredSecretsHidden(t *testing.T) {
	t.Parallel()
	const credential = "sk-ant-unique-never-display-large"
	models := map[string]any{}
	for index := range 100 {
		models["model-"+strconv.Itoa(index)] = map[string]any{
			"name": strings.Repeat("Model ", 20) + strconv.Itoa(index),
		}
	}
	encoded, err := json.Marshal(map[string]any{
		"provider": map[string]any{
			"p": map[string]any{"apiKey": credential, "models": models},
		},
	})
	require.NoError(t, err)
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, encoded, 1<<20)
	require.NoError(t, err)
	secret := HeaderSecret{Path: []string{"provider", "p", "apiKey"}, Host: "api.example.com"}
	texts := &lineTexts{
		files: map[string][]byte{}, stored: map[string][]HeaderSecret{unitJSONC: {secret}},
		secrets: []string{credential}, unnamed: 0,
	}
	setting := unitSetting{file: unitJSONC, document: document, part: settingPart{
		paths: [][]string{{"provider", "p"}},
		nodes: []*configdecode.TransferValue{lookupMember(document, "provider", "p")},
	}}
	var line ImportSetting

	texts.describeWriteBack(&line, setting)

	require.True(t, line.Large)
	require.True(t, line.Selectable)
	require.Equal(t, "2 entries", line.Shown)
	require.NotContains(t, line.Value, credential)
	require.Contains(t, line.Value, `"apiKey": (hidden)`)
	require.Contains(t, line.Value, "\"models\": {\n")
}

func TestWriteBackSettingRejectsAValueOverTheHighBound(t *testing.T) {
	t.Parallel()
	over := strings.Repeat("x", maxWriteBackValueBytes-1)
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(
		`{"model":"`+over+`"}`), 1<<20)
	require.NoError(t, err)
	texts := &lineTexts{files: map[string][]byte{}, stored: map[string][]HeaderSecret{}, unnamed: 0}
	setting := unitSetting{file: unitJSONC, document: document, part: settingPart{
		paths: [][]string{{"model"}}, nodes: []*configdecode.TransferValue{lookupMember(document, "model")},
	}}
	var line ImportSetting

	texts.describeWriteBack(&line, setting)

	require.False(t, line.Large)
	require.True(t, line.TooLarge)
	require.False(t, line.Selectable)
	require.Equal(t, valueTooLong, line.Value)
}

func TestWriteBackSettingAllowsTheHighBoundExactly(t *testing.T) {
	t.Parallel()
	atBound := strings.Repeat("x", maxWriteBackValueBytes-2)
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(
		`{"model":"`+atBound+`"}`), 1<<20)
	require.NoError(t, err)
	texts := &lineTexts{files: map[string][]byte{}, stored: map[string][]HeaderSecret{}, unnamed: 0}
	setting := unitSetting{file: unitJSONC, document: document, part: settingPart{
		paths: [][]string{{"model"}}, nodes: []*configdecode.TransferValue{lookupMember(document, "model")},
	}}
	var line ImportSetting

	texts.describeWriteBack(&line, setting)

	require.True(t, line.Large)
	require.False(t, line.TooLarge)
	require.True(t, line.Selectable)
}

func TestWriteBackSettingRejectsAValueThatPrintsFarOverTheHighBound(t *testing.T) {
	t.Parallel()
	nested := strings.Repeat("[", 60) + `"x"` + strings.Repeat("]", 60)
	chains := strings.TrimSuffix(strings.Repeat(nested+",", 400), ",")
	require.Less(t, len(chains), maxWriteBackValueBytes)
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(
		`{"model":[`+chains+`]}`), 1<<20)
	require.NoError(t, err)
	texts := &lineTexts{files: map[string][]byte{}, stored: map[string][]HeaderSecret{}, unnamed: 0}
	setting := unitSetting{file: unitJSONC, document: document, part: settingPart{
		paths: [][]string{{"model"}}, nodes: []*configdecode.TransferValue{lookupMember(document, "model")},
	}}
	var line ImportSetting

	texts.describeWriteBack(&line, setting)

	require.True(t, line.TooLarge)
	require.False(t, line.Selectable)
	require.Equal(t, valueTooLong, line.Value)
}

func TestValueSizeDescribesContainersAndBytes(t *testing.T) {
	t.Parallel()
	for content, want := range map[string]string{
		`["a", "b"]`: "2 entries",
		`{"a": 1}`:   "1 entry",
		`"five"`:     "4 bytes",
		`3`:          "a number",
		`true`:       "true or false",
		`null`:       "empty",
		`[{}]`:       "1 entry",
	} {
		require.Equal(t, want, valueSize(parsedValue(t, content)), content)
	}
}

func TestMaxWriteBackValueBytesIsSixtyFourKiB(t *testing.T) {
	require.Equal(t, 64<<10, maxWriteBackValueBytes)
}

func TestExpandedValueWritesEachEntryOnItsOwnLine(t *testing.T) {
	t.Parallel()
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(
		`{"v":{"one":{"name":"line\nbreak"},"emptyObj":{},"secretKey":"top-secret",`+
			`"list":["a",{"x":42},[]],"emptyList":[],"flags":[true,null]}}`), 1<<20)
	require.NoError(t, err)
	node := lookupMember(document, "v")
	texts := &lineTexts{
		files: map[string][]byte{}, stored: map[string][]HeaderSecret{},
		secrets: []string{"secret", "42"}, unnamed: 0,
	}
	setting := unitSetting{file: unitJSONC, document: document, part: settingPart{
		paths: [][]string{{"v"}}, nodes: []*configdecode.TransferValue{node},
	}}

	value := texts.expandedValue(setting, []string{"v"})

	//nolint:testifylint // the redacted value is intentionally not valid JSON
	require.Equal(t, `{
  "one": {
    "name": "line\nbreak"
  },
  "emptyObj": {},
  (hidden): (hidden),
  "list": [
    "a",
    {
      "x": (hidden)
    },
    []
  ],
  "emptyList": [],
  "flags": [
    true,
    null
  ]
}`, value)
}

func TestExpandedValueAndSizeNameEveryPartOfAMultiPathSetting(t *testing.T) {
	t.Parallel()
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(
		`{"a":"`+strings.Repeat("x", 10)+`","b":"short"}`), 1<<20)
	require.NoError(t, err)
	texts := &lineTexts{files: map[string][]byte{}, stored: map[string][]HeaderSecret{}, unnamed: 0}
	setting := unitSetting{file: unitJSONC, document: document, part: settingPart{
		paths: [][]string{{"a"}, {"b"}},
		nodes: []*configdecode.TransferValue{lookupMember(document, "a"), lookupMember(document, "b")},
	}}
	names := []string{"a", "b"}

	require.Equal(t,
		`a = "`+strings.Repeat("x", 10)+`"`+"\n"+`b = "short"`,
		texts.expandedValue(setting, names))
	require.Equal(t, "a = 10 bytes, b = 5 bytes", texts.size(setting, names))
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

func TestNarrowWriteBackNodeKeepsAChangedValueWhole(t *testing.T) {
	t.Parallel()
	node := parsedValue(t, `{"a":1,"b":2}`)

	narrowed := narrowWriteBackNode(node, []string{"v"}, [][]string{{"v"}})

	if diff := cmp.Diff(node, narrowed); diff != "" {
		t.Fatalf("narrowed node (-want +got):\n%s", diff)
	}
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

func TestReviewImportRefusesEveryServerWithTheTablesReason(t *testing.T) {
	t.Parallel()
	result := review(t, claudeCodeTransferPolicy(), claudeSettings(
		`{"mcpServers": {"ok": {"command": "npx"}, "bad": {"apiKey": "sample-secret"}}}`))

	for _, name := range []string{"mcpServers.ok", "mcpServers.bad"} {
		setting := namedSetting(t, result, name)
		require.NotNil(t, setting.Refusal, name)
		require.Equal(t, claudeMCPServersNotReadMeaning, setting.Refusal.Explanation(), name)
		require.Empty(t, setting.Consent, name)
	}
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

func TestLineTextsHideARemovedMembersCredential(t *testing.T) {
	t.Parallel()
	//exhaustruct:ignore // only the removed credential matters
	member := WalkedMember{
		Copied: true, Result: TransferResult{removedCredentials: []locatedCredential{{value: "plainvalue42"}}},
	}
	texts := newLineTexts(nil, nil, UnitWalk{Members: []WalkedMember{member}}, nil)

	require.True(t, texts.hides("see plainvalue42"))
}

// TestLineTextsKeepAProviderNameItsLeftOutCredentialShows pins the same rule
// for a left-out provider entry: its credential literal the contract calls a
// name (it leaves no residue) stays out of the hiding lists.
func TestLineTextsKeepAProviderNameItsLeftOutCredentialShows(t *testing.T) {
	t.Parallel()
	//exhaustruct:ignore // only the removed credential matters
	member := WalkedMember{
		Copied: true, Result: TransferResult{removedCredentials: []locatedCredential{
			{path: []string{"providers", "ollama", "apiKey"}, value: "ollama", provider: "ollama"},
		}},
	}
	texts := newLineTexts(nil, nil, UnitWalk{Members: []WalkedMember{member}}, piTransferPolicy())

	require.False(t, texts.hides("ollama"))
}

// piProviderSetting is one setting of the member named name of pi's provider
// entry document, for the line-text fixtures below.
func piProviderSetting(document *configdecode.TransferDocument, name string) unitSetting {
	return unitSetting{
		file: piModelsPath, document: document,
		part: settingPart{
			paths: [][]string{{"providers", "ollama", name}},
			nodes: []*configdecode.TransferValue{
				lookupChild(lookupMember(document, "providers", "ollama"), name),
			},
		},
	}
}

// TestLineTextsKeepAProviderNameCredentialShowable pins the hiding lists' rule
// for a pi provider whose apiKey literal is its own name, the canonical Ollama
// dummy the gateway route keeps in plain text: the value stays out of the
// hiding lists, so the entry's paths and the name and selector values that
// spell it print it.
func TestLineTextsKeepAProviderNameCredentialShowable(t *testing.T) {
	t.Parallel()
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(
		`{"providers":{"ollama":{"name":"ollama","apiKey":"ollama"}}}`), 1<<20)
	require.NoError(t, err)

	texts := newLineTexts(
		[]unitSetting{
			piProviderSetting(document, "name"), piProviderSetting(document, "apiKey"),
		}, nil, UnitWalk{}, piTransferPolicy())

	require.False(t, texts.hides("ollama"))
}

// TestLineTextsHideTheCredentialLiteralsBesideAProviderName pins the boundary
// of the exemption: only the literal equal to its provider's id leaves the
// lists. A value the walk stored, and a literal the same spelling that another
// provider entry holds, keep the hidden form.
func TestLineTextsHideTheCredentialLiteralsBesideAProviderName(t *testing.T) {
	t.Parallel()
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(
		`{"providers":{"ollama":{"name":"ollama","apiKey":"ollama"},`+
			`"corp":{"baseUrl":"http://host.microsandbox.internal:11434/v1","apiKey":"ollama"}}}`), 1<<20)
	require.NoError(t, err)
	corpKey := unitSetting{
		file: piModelsPath, document: document,
		part: settingPart{
			paths: [][]string{{"providers", "corp", "apiKey"}},
			nodes: []*configdecode.TransferValue{
				lookupChild(lookupMember(document, "providers", "corp"), "apiKey"),
			},
		},
	}
	settings := []unitSetting{
		piProviderSetting(document, "name"), piProviderSetting(document, "apiKey"),
	}

	t.Run("a stored value the spelling also becomes", func(t *testing.T) {
		t.Parallel()
		//exhaustruct:ignore // only the stored value matters
		stored := WalkedMember{Copied: true, Result: TransferResult{storedValues: []string{"ollama"}}}
		texts := newLineTexts(settings, nil, UnitWalk{Members: []WalkedMember{stored}}, piTransferPolicy())

		require.True(t, texts.hides("ollama"), "a stored literal keeps hiding")
		require.False(t, texts.showableName([]string{"providers", "ollama"}))
	})

	t.Run("a literal another provider entry holds", func(t *testing.T) {
		t.Parallel()
		texts := newLineTexts(
			[]unitSetting{piProviderSetting(document, "name"), piProviderSetting(document, "apiKey"), corpKey},
			nil, UnitWalk{}, piTransferPolicy())

		require.True(t, texts.hides("ollama"),
			"the exemption is per occurrence, so a wider literal keeps the name hidden")
	})
}

// TestIsProviderNameCredentialKeepsAnEmptyValueWithNoProvider pins the
// exemption's guard: a possible credential outside any provider entry with an
// empty value names no provider's name, so the exemption never drops it.
func TestIsProviderNameCredentialKeepsAnEmptyValueWithNoProvider(t *testing.T) {
	t.Parallel()
	//exhaustruct:ignore // only the path and the empty value matter
	credential := locatedCredential{path: []string{"model"}}
	require.False(t, isProviderNameCredential(piTransferPolicy(), credential))
}

func TestLineTextsKeepEveryLocatedCredentialPastAShortOne(t *testing.T) {
	t.Parallel()
	texts := &lineTexts{}

	texts.addLocated([]locatedCredential{
		{value: "zq7", short: true},
		{value: "plainvalue42", short: false},
	})

	require.True(t, texts.hides("zq7"))
	require.True(t, texts.hides("plainvalue42"))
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

func TestWriteBackSettingRefusalLeavesTheLineUnselectable(t *testing.T) {
	t.Parallel()
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(`{"model":"opus"}`), 1<<20)
	require.NoError(t, err)
	texts := &lineTexts{files: map[string][]byte{}, stored: map[string][]HeaderSecret{}, unnamed: 0}
	setting := unitSetting{file: unitJSONC, document: document, part: settingPart{
		paths: [][]string{{"model"}}, nodes: []*configdecode.TransferValue{lookupMember(document, "model")},
	}}
	line := ImportSetting{
		Refusal: &TransferRefusal{Reason: ReasonExcludedPath},
	} //exhaustruct:ignore // only the refusal matters

	texts.describeWriteBack(&line, setting)

	require.Empty(t, line.Value)
	require.False(t, line.Selectable)
}

func TestWriteBackSettingJoinsTheNamesOfEveryPartPath(t *testing.T) {
	t.Parallel()
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(`{"a":"x","b":"y"}`), 1<<20)
	require.NoError(t, err)
	texts := &lineTexts{files: map[string][]byte{}, stored: map[string][]HeaderSecret{}, unnamed: 0}
	setting := unitSetting{file: unitJSONC, document: document, part: settingPart{
		paths: [][]string{{"a"}, {"b"}},
		nodes: []*configdecode.TransferValue{lookupMember(document, "a"), lookupMember(document, "b")},
	}}
	var line ImportSetting

	texts.describeWriteBack(&line, setting)

	require.Equal(t, `a = "x"`+"\n"+`b = "y"`, line.Value)
	require.True(t, line.Selectable)
}

func TestWriteBackSettingSelectableChecksEveryPartPathAndValue(t *testing.T) {
	t.Parallel()
	const credential = "sk-ant-unique-secret-value"
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(
		`{"model":"opus","provider":{"apiKey":"`+credential+`"},"models":["secretmodel"],`+
			`"items":[{"name":"secretmodel"}],"secretKey":"ok"}`), 1<<20)
	require.NoError(t, err)
	model := lookupMember(document, "model")
	provider := lookupMember(document, "provider")
	models := lookupMember(document, "models")
	items := lookupMember(document, "items")
	wrapperDocument, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(
		`{"wrapper":{"token-value":"ok"}}`), 1<<20)
	require.NoError(t, err)

	tests := []struct {
		name    string
		paths   [][]string
		nodes   []*configdecode.TransferValue
		stored  map[string][]HeaderSecret
		secrets []string
		want    bool
	}{
		{name: "safe scalar", paths: [][]string{{"model"}}, nodes: []*configdecode.TransferValue{model}, want: true},
		{name: "empty part", want: false},
		{name: "nil node", paths: [][]string{{"model"}}, nodes: []*configdecode.TransferValue{nil}, want: false},
		{
			name: "secret scalar", paths: [][]string{{"model"}},
			nodes:   []*configdecode.TransferValue{lookupChild(provider, "apiKey")},
			secrets: []string{credential}, want: false,
		},
		{
			name: "secret-shaped scalar", paths: [][]string{{"model"}},
			nodes: []*configdecode.TransferValue{{ //exhaustruct:ignore // only the scalar shape matters
				Kind: configdecode.TransferString, Scalar: "sk-ant-shape-12345",
			}},
			want: false,
		},
		{
			name: "path hides a secret", paths: [][]string{{"provider", credential}},
			nodes: []*configdecode.TransferValue{model}, secrets: []string{credential}, want: false,
		},
		{
			name: "stored secret scalar", paths: [][]string{{"provider", "apiKey"}},
			nodes:   []*configdecode.TransferValue{lookupChild(provider, "apiKey")},
			stored:  map[string][]HeaderSecret{unitJSONC: {{Path: []string{"provider", "apiKey"}, Host: "a.example"}}},
			secrets: []string{credential}, want: true,
		},
		{
			name: "stored object still checks its members", paths: [][]string{{"provider"}},
			nodes:   []*configdecode.TransferValue{provider},
			stored:  map[string][]HeaderSecret{unitJSONC: {{Path: []string{"provider"}, Host: "a.example"}}},
			secrets: []string{credential}, want: false,
		},
		{
			name: "stored array still checks its elements", paths: [][]string{{"items"}},
			nodes:   []*configdecode.TransferValue{items},
			stored:  map[string][]HeaderSecret{unitJSONC: {{Path: []string{"items"}, Host: "a.example"}}},
			secrets: []string{"secretmodel"}, want: false,
		},
		{
			name: "object member key hides a secret", paths: [][]string{{"wrapper"}},
			nodes:   []*configdecode.TransferValue{lookupMember(wrapperDocument, "wrapper")},
			secrets: []string{"token-value"}, want: false,
		},
		{
			name: "object member value hides a secret", paths: [][]string{{"provider"}},
			nodes: []*configdecode.TransferValue{provider}, secrets: []string{credential}, want: false,
		},
		{
			name: "array with a safe element", paths: [][]string{{"models"}},
			nodes: []*configdecode.TransferValue{models}, want: true,
		},
		{
			name: "array with a secret element", paths: [][]string{{"models"}},
			nodes: []*configdecode.TransferValue{models}, secrets: []string{"secretmodel"}, want: false,
		},
		{
			name: "unknown kind", paths: [][]string{{"model"}},
			nodes: []*configdecode.TransferValue{{ //exhaustruct:ignore // only the unknown kind matters
				Kind: configdecode.TransferKind(99),
			}}, want: false,
		},
		{
			name: "two paths where the second fails", paths: [][]string{{"model"}, {"provider"}},
			nodes: []*configdecode.TransferValue{model, provider}, secrets: []string{credential}, want: false,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			stored := test.stored
			if stored == nil {
				stored = map[string][]HeaderSecret{}
			}
			texts := &lineTexts{
				files: map[string][]byte{}, stored: stored, secrets: test.secrets, unnamed: 0,
			}
			setting := unitSetting{file: unitJSONC, document: document, part: settingPart{
				paths: test.paths, nodes: test.nodes,
			}}

			require.Equal(t, test.want, texts.selectable(setting))
		})
	}
}

func TestLineTextsShowableNameRefusesASecretSegment(t *testing.T) {
	t.Parallel()
	texts := &lineTexts{
		secrets: []string{"token-value"},
		stored:  map[string][]HeaderSecret{},
		files:   map[string][]byte{},
		unnamed: 0,
	}

	require.True(t, texts.showableName([]string{"safe", "path"}))
	require.False(t, texts.showableName([]string{"safe", "token-value"}))
}

func TestLineTextsShowableNameMatchesTheNameRenderer(t *testing.T) {
	t.Parallel()
	texts := &lineTexts{
		secrets: []string{"joined.key"},
		stored:  map[string][]HeaderSecret{},
		files:   map[string][]byte{},
		unnamed: 0,
	}

	require.True(t, texts.showableName([]string{"safe", "path"}))
	// A segment that is no plain name shows as "entry N", so the full name
	// cannot print and the setting must not be selectable.
	require.False(t, texts.showableName([]string{"provider", "a.b"}))
	// The joined name is checked as a whole, as the renderer checks it.
	require.False(t, texts.showableName([]string{"joined", "key"}))
	// $schema is the renderer's plain-name exception.
	require.True(t, texts.showableName([]string{"$schema"}))
}

func TestWriteBackSettingIsUnselectableWhenTheRendererMasksItsName(t *testing.T) {
	t.Parallel()
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON,
		[]byte(`{"provider":{"a.b":"x"}}`), 1<<20)
	require.NoError(t, err)
	texts := &lineTexts{files: map[string][]byte{}, stored: map[string][]HeaderSecret{}, unnamed: 0}
	setting := unitSetting{file: unitJSONC, document: document, part: settingPart{
		paths: [][]string{{"provider", "a.b"}},
		nodes: []*configdecode.TransferValue{lookupChild(lookupMember(document, "provider"), "a.b")},
	}}
	var line ImportSetting

	texts.describeWriteBack(&line, setting)

	require.Equal(t, "provider.entry 1", line.Name)
	require.False(t, line.Selectable)
}

func TestWriteBackSettingIsUnselectableWhenItsValueIsNotShowable(t *testing.T) {
	t.Parallel()
	const credential = "sk-ant-unique-never-display"
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(
		`{"model":"`+credential+`"}`), 1<<20)
	require.NoError(t, err)
	texts := &lineTexts{
		files: map[string][]byte{}, stored: map[string][]HeaderSecret{}, secrets: []string{credential}, unnamed: 0,
	}
	setting := unitSetting{file: unitJSONC, document: document, part: settingPart{
		paths: [][]string{{"model"}}, nodes: []*configdecode.TransferValue{lookupMember(document, "model")},
	}}
	var line ImportSetting

	texts.describeWriteBack(&line, setting)

	require.NotEqual(t, valueTooLong, line.Value)
	require.False(t, line.Selectable)
}

func TestWriteBackSettingMarksAnUnreviewedLineAskedWithItsReason(t *testing.T) {
	t.Parallel()
	result := writeBackOf(t, `{}`, `{"fooPolicy":{"a":1}}`)
	setting := settingByPath(result.Settings, "fooPolicy")
	require.NotNil(t, setting)

	require.True(t, setting.Unreviewed)
	require.True(t, setting.Asked)
	require.Equal(t, "the agent wrote it", setting.ConsentDescription)
	require.Equal(t, "a table with 1 entry", setting.Shown)
}

func TestReviewImportShowsALocalMCPCwdAndEnvironmentOnItsLine(t *testing.T) {
	t.Parallel()
	result := review(t, opencode2TransferPolicy(), []UnitFile{{Path: unitJSONC, Content: []byte(
		`{"mcp":{"servers":{"everything":{"type":"local",` +
			`"command":["npx","-y","@modelcontextprotocol/server-everything"],` +
			`"cwd":".","environment":{"LOG_LEVEL":"info","MCP_API_KEY":"{env:MCP_API_KEY}"}}}}}`)}})

	setting := namedSetting(t, result, "mcp.servers.everything")
	require.Equal(t,
		`npx -y @modelcontextprotocol/server-everything `+
			`(cwd: .; environment: LOG_LEVEL=info, MCP_API_KEY from {env:MCP_API_KEY})`,
		setting.Shown)
	require.Equal(t, []string{"npx -y @modelcontextprotocol/server-everything"}, setting.Commands)
}

func TestReviewImportHidesALocalMCPEnvironmentDetailItCannotShow(t *testing.T) {
	t.Parallel()
	result := review(t, opencode2TransferPolicy(), []UnitFile{{Path: unitJSONC, Content: []byte(
		`{"mcp":{"servers":{"everything":{"type":"local","command":["echo"],` +
			`"environment":{"SERVICE_URL":"https://example.com/` + strings.Repeat("x", 201) + `"}}}}}`)}})

	setting := namedSetting(t, result, "mcp.servers.everything")
	require.NotContains(t, setting.Shown, "SERVICE_URL")
	require.NotContains(t, setting.Shown, "example.com")
}

func TestReviewImportShowsNoLocalMCPDetailWhenTheCommandIsNotShowable(t *testing.T) {
	t.Parallel()
	result := review(t, opencode2TransferPolicy(), []UnitFile{{Path: unitJSONC, Content: []byte(
		`{"mcp":{"servers":{"everything":{"type":"local","command":["echo","run\nrm"],` +
			`"cwd":"."}}}}`)}})

	setting := namedSetting(t, result, "mcp.servers.everything")
	require.Equal(t, "a table with 3 entries: `type`, `command`, `cwd`", setting.Shown)
}

func TestReviewImportShowsTheEntryNamesOfATableItCannotShow(t *testing.T) {
	t.Parallel()
	result := review(t, claudeCodeTransferPolicy(), claudeSettings(
		`{"enabledPlugins":{"context7":true},"fourEntries":{"one":1,"two":2,"three":3,"four":4},`+
			`"oddEntry":{"a b":1}}`))

	require.Equal(t, "a table with 1 entry: `context7`",
		namedSetting(t, result, "enabledPlugins").Shown)
	require.Equal(t, "a table with 4 entries", namedSetting(t, result, "fourEntries").Shown)
	require.Equal(t, "a table with 1 entry", namedSetting(t, result, "oddEntry").Shown)
}

func TestShownTypeHidesAnEntryNameThatHoldsARecognisedSecret(t *testing.T) {
	t.Parallel()
	const credential = "sk-ant-unique-never-display"
	keys := []string{"context7", credential}
	table := &configdecode.TransferValue{Kind: configdecode.TransferObject, Members: nil}
	for _, key := range keys {
		table.Members = append(table.Members, configdecode.TransferMember{
			Key: key, Value: &configdecode.TransferValue{Kind: configdecode.TransferBool},
		},
		)
	}
	texts := &lineTexts{
		files: map[string][]byte{}, stored: map[string][]HeaderSecret{}, secrets: []string{credential}, unnamed: 0,
	}

	require.Equal(t, "a table with 2 entries", texts.shownType(table))
	require.NotContains(t, texts.shownType(table), credential)
}

func TestShownTypeKeepsTheCountedTypeForAnEmptyTable(t *testing.T) {
	t.Parallel()
	texts := &lineTexts{
		files: map[string][]byte{}, stored: map[string][]HeaderSecret{}, secrets: nil, unnamed: 0,
	}
	table := &configdecode.TransferValue{Kind: configdecode.TransferObject, Members: nil}

	shown := texts.shownType(table)

	require.Equal(t, "a table with 0 entries", shown)
	require.NotContains(t, shown, ": ")
}

// A member name that is a possible credential itself hides even when it is a
// plain word: only the whole line could print it.
func TestShownTypeHidesAnEntryNameThatIsAShortSecret(t *testing.T) {
	t.Parallel()
	const credential = "zq7"
	table := &configdecode.TransferValue{Kind: configdecode.TransferObject, Members: nil}
	for _, key := range []string{"context7", credential} {
		table.Members = append(table.Members, configdecode.TransferMember{
			Key: key, Value: &configdecode.TransferValue{Kind: configdecode.TransferBool},
		},
		)
	}
	texts := &lineTexts{
		files: map[string][]byte{}, stored: map[string][]HeaderSecret{}, secrets: nil,
		shortSecrets: []string{credential}, unnamed: 0,
	}

	shown := texts.shownType(table)

	require.Equal(t, "a table with 2 entries", shown)
	require.NotContains(t, shown, credential)
}

func TestShownTypeKeepsTheCountedTypeWhenTheEntryNamesDoNotFit(t *testing.T) {
	t.Parallel()
	texts := &lineTexts{
		files: map[string][]byte{}, stored: map[string][]HeaderSecret{}, secrets: nil, unnamed: 0,
	}
	table := &configdecode.TransferValue{Kind: configdecode.TransferObject, Members: nil}
	for _, key := range []string{
		strings.Repeat("plainname-", 6) + "a",
		strings.Repeat("plainname-", 6) + "b",
		strings.Repeat("plainname-", 6) + "c",
	} {
		table.Members = append(table.Members, configdecode.TransferMember{
			Key: key, Value: &configdecode.TransferValue{Kind: configdecode.TransferBool},
		},
		)
	}

	shown := texts.shownType(table)

	require.Equal(t, "a table with 3 entries", shown)
	require.NotContains(t, shown, "plainname")
}

func TestClaudeMCPLineShowsTheServerURLOnlyForAServerInTheProjectionDocument(t *testing.T) {
	t.Parallel()
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON,
		[]byte(`{"mcpServers":{"docs":{"type":"http","url":"https://docs.example/mcp"}}}`), 1<<20)
	require.NoError(t, err)
	docs := lookupMember(document, "mcpServers", "docs")
	noURLDocument, err := configdecode.ParseTransfer(configdecode.FormatJSON,
		[]byte(`{"mcpServers":{"tools":{"command":"npx"}}}`), 1<<20)
	require.NoError(t, err)
	tools := lookupMember(noURLDocument, "mcpServers", "tools")
	texts := &lineTexts{
		files: map[string][]byte{}, stored: map[string][]HeaderSecret{}, secrets: nil,
		shortSecrets: nil, unnamed: 0,
	}

	for name, test := range map[string]struct {
		file      string
		document  *configdecode.TransferDocument
		node      *configdecode.TransferValue
		mcpServer string
		want      string
	}{
		"projection server with url": {
			claudeMCPProjectionPath, document, docs, "docs", "https://docs.example/mcp",
		},
		"projection setting without a server": {
			claudeMCPProjectionPath, document, docs, "", "a table with 2 entries: `type`, `url`",
		},
		"projection server without url": {
			claudeMCPProjectionPath, noURLDocument, tools, "tools", "a table with 1 entry: `command`",
		},
		"another file with url": {
			claudeSettingsPath, document, docs, "docs", "a table with 2 entries: `type`, `url`",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			setting := unitSetting{file: test.file, document: test.document, part: settingPart{
				paths: [][]string{{"mcpServers", test.mcpServer}},
				nodes: []*configdecode.TransferValue{test.node}, effects: nil,
				effect: harmless, leftOut: "", mcpServer: test.mcpServer, savedTogether: false, unreviewed: false,
			}}

			require.Equal(t, test.want, texts.shown(setting, false))
		})
	}
}
