package transfer

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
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
			"remote": {"url": "https://example.com", "headersHelper": "helper"},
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
		"mcpServers.remote":  "helper",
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
