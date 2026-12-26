package secretshape

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLooksLikeSecretValue(t *testing.T) {
	secret := map[string]string{
		"x-api-key header":          "x-api-key: sk-ant-abcdef123456",
		"authorization header":      "Authorization=Bearer abcdefgh12345678",
		"bearer token":              "Bearer eyJhbGciOiJIUzI1NiJ9.payload",
		"basic auth":                "Basic dXNlcjpwYXNzd29yZA==",
		"proxy userinfo":            "http://alice:s3cret@proxy.corp:3128",
		"bracketed userinfo":        "see [alice:hunter2@api.example.com]",
		"git url userinfo":          "https://oauth2:glpat-abcdefghij@gitlab.example/x.git",
		"anthropic key":             "sk-ant-api03-abcdefghijkl",
		"openai key in command":     "echo sk-proj-abc123def456ghij",
		"github pat":                "ghp_abcdefghijklmnopqrstuvwxyz0123",
		"github fine-grained":       "github_pat_11ABCDEFG0123456789_abcdef",
		"slack token":               "xoxb-123456789012-abcdefghijkl",
		"aws access key":            "AKIAIOSFODNN7EXAMPLE",
		"gitlab token":              "glpat-abcdefghij1234567890",
		"google api key":            "AIzaSyA-abcdefghijklmnopqrstuvwxyz12345",
		"hook with bearer token":    `curl -H "Authorization: Bearer abcdefgh12345678" https://api.example`,
		"schemeless userinfo":       "curl alice:s3cretpass@api.example.com/v1",
		"quoted userinfo":           `fetch "alice:s3cretpass@api.example.com"`,
		"curl basic auth flag":      "curl -u alice:s3cretpass https://api.example",
		"userinfo after mailto":     "mailto:dev@example.com alice:s3cretpass@api.example.com",
		"scheme inside password":    "alice:tel:hunter2@api.example.com",
		"inline code curl":          "- Run `curl -u admin:s3cretPass https://ci.example.com`",
		"substituted curl":          "token=$(curl -u a:hunter2 https://x.example)",
		"curl.exe":                  `C:\tools\curl.exe -u a:hunter2 https://x.example`,
		"inline code userinfo":      "connect to `alice:hunter2@db.example.com`",
		"userinfo after comma":      "hosts: x,alice:hunter2@db.example.com",
		"userinfo with port":        "alice:hunter2@db.example.com:5432/app",
		"userinfo to localhost":     "curl alice:hunter2@localhost:8080/x",
		"userinfo to bare local":    "alice:hunter2@localhost",
		"userinfo to a service":     "alice:hunter2@db:5432",
		"one-digit service port":    "alice:hunter2@db:5",
		"userinfo to an ip":         "alice:hunter2@10.0.0.1",
		"userinfo ends sentence":    "Use alice:hunter2@db.example.com.",
		"suffixed placeholder pass": "alice:${PASS}hunter2@api.example.com",
		"suffixed file reference":   "alice:{file:/run/pw}hunter2@api.example.com",
		"literal after a reference": "alice:${PASS}@api.example.com bob:hunter2@db.example.com",
	}
	for name, value := range secret {
		if !LooksLikeSecretValue(value) {
			t.Errorf("%s: LooksLikeSecretValue(%q) = false, want true", name, value)
		}
	}

	plain := map[string]string{
		"model":              "claude-haiku-4-5",
		"url without auth":   "https://api.anthropic.com/v1",
		"proxy no auth":      "http://proxy.corp:3128",
		"command":            "npx -y @modelcontextprotocol/server-filesystem /workspace",
		"word bearer":        "the bearer of news",
		"short sk":           "sk-1",
		"permission":         "Bash(ls:*)",
		"placeholder":        "${ANTHROPIC_API_KEY}",
		"scp-style git":      "git clone git@github.com:org/repo.git",
		"image digest":       "nginx:1.25@sha256:0123456789abcdef",
		"mailto link":        "mailto:dev@example.com",
		"sip uri":            "sip:alice@example.com",
		"placeholder pass":   "alice:${API_TOKEN}@api.example.com",
		"variable pass":      "alice:$API_TOKEN@api.example.com",
		"file-form pass":     "alice:{file:/run/pw}@api.example.com",
		"nix flake ref":      "nix run github:org/repo@feature.branch",
		"env-form pass":      "alice:{env:API_TOKEN}@api.example.com",
		"env-prefixed pass":  "alice:${env:API_TOKEN}@api.example.com",
		"empty-default pass": "alice:${API_TOKEN:-}@db:5432",
		"email in prose":     "write to dev@example.com: it helps",
		"npm alias":          `{"react": "npm:preact@10.19.3"}`,
		"deno npm spec":      "deno run -A npm:create-vite@5.2.0",
		"prerelease spec":    "npm:foo@1.2.3-rc1",
		"curl elsewhere":     "# use curl for health checks\n    command: docker exec -u 1000:1000 c sh\n",
		"curl after -u":      "docker exec -u 1000:1000 c curl https://x.example",
		"curl then docker":   "curl https://x.example; docker run -u 1000:1000 img",
		"curl piped":         "curl https://x.example | docker run -u 1000:1000 img",
		"curl and then":      "curl https://x.example && docker run -u 1000:1000 img",
		"curl in code":       "`curl https://x.example` and docker run -u 1000:1000 img",
		"curl substituted":   "$(curl https://x.example) docker run -u 1000:1000 img",
		"glued semicolon":    "curl x;docker run -u 1000:1000 img",
		"glued pipe":         "curl https://x|sudo -u root:wheel sh",
	}
	for name, value := range plain {
		if LooksLikeSecretValue(value) {
			t.Errorf("%s: LooksLikeSecretValue(%q) = true, want false", name, value)
		}
	}
}

func TestMightHoldSecretShapeMatchesDigitsUppercaseAndSeparators(t *testing.T) {
	shaped := []string{":", "=", "@", "-", "_", "0", "9", "5", "A", "Z", "token=abc"}
	for _, value := range shaped {
		if !mightHoldSecretShape(value) {
			t.Errorf("mightHoldSecretShape(%q) = false, want true", value)
		}
	}
	unshaped := []string{"", "abc", "/", ";", "?", "[", "claudehaiku", "plainprose"}
	for _, value := range unshaped {
		if mightHoldSecretShape(value) {
			t.Errorf("mightHoldSecretShape(%q) = true, want false", value)
		}
	}
}

func TestEnvEntryIsSafe(t *testing.T) {
	safe := map[string]string{
		"ANTHROPIC_BASE_URL":            "https://gateway.example",
		"OTEL_EXPORTER_OTLP_ENDPOINT":   "https://otel.example:4318",
		"ANTHROPIC_MODEL":               "claude-opus-5-5",
		"CLAUDE_CODE_SUBAGENT_MODEL":    "claude-haiku-5-5",
		"AWS_REGION":                    "eu-central-1",
		"DISABLE_TELEMETRY":             "1",
		"CLAUDE_CODE_USE_BEDROCK":       "1",
		"MAX_THINKING_TOKENS":           "31999",
		"CLAUDE_CODE_MAX_OUTPUT_TOKENS": "8192",
		"BASH_DEFAULT_TIMEOUT_MS":       "60000",
		"ENABLE_FEATURE":                "true",
		"NO_PROXY":                      "localhost,127.0.0.1",
		"HTTPS_PROXY":                   "http://proxy.corp:3128",
		"LOG_LEVEL":                     "debug",
	}
	for key, value := range safe {
		if !envEntryIsSafe(key, value) {
			t.Errorf("envEntryIsSafe(%q, %q) = false, want true", key, value)
		}
	}

	unsafe := map[string]string{
		"ANTHROPIC_CUSTOM_HEADERS":   "x-api-key: abc",
		"OTEL_EXPORTER_OTLP_HEADERS": "Authorization=Bearer abc",
		"HTTPS_PROXY":                "http://alice:s3cret@proxy.corp:3128",
		"OPENAI_APIKEY":              "abcdef",
		"GH_PAT":                     "abcdef",
		"SOME_SETTING":               "opaque-value",
		"ANTHROPIC_MODEL":            "sk-ant-api03-abcdefghijkl",
	}
	for key, value := range unsafe {
		if envEntryIsSafe(key, value) {
			t.Errorf("envEntryIsSafe(%q, %q) = true, want false", key, value)
		}
	}
}

func TestIsNonSecretScalar(t *testing.T) {
	for _, value := range []string{"0", "31999", "-1", "1.5", "true", "FALSE", "yes", "off"} {
		if !IsNonSecretScalar(value) {
			t.Errorf("IsNonSecretScalar(%q) = false, want true", value)
		}
	}
	for _, value := range []string{"", "sk-1", "1e", "abc"} {
		if IsNonSecretScalar(value) {
			t.Errorf("IsNonSecretScalar(%q) = true, want false", value)
		}
	}
}

func TestEnvEntryIsSafeByPrefix(t *testing.T) {
	if !envEntryIsSafe("DISABLE_FEATURES", "telemetry,autoupdate") {
		t.Error("a DISABLE_ switch with a word list was refused")
	}
}

func TestHeaderEntryIsSafe(t *testing.T) {
	cases := map[string]struct {
		name, value string
		want        bool
	}{
		"content type":           {"Content-Type", "application/json", true},
		"placeholder":            {"X-Custom-Auth", "${CUSTOM_AUTH}", true},
		"placeholdered bearer":   {"Authorization", "Bearer ${TOKEN}", true},
		"number, unknown header": {"X-Retry", "3", false},
		"number, known header":   {"Content-Length", "42", true},
		"unknown header":         {"X-Custom-Auth", "abcdef", false},
		"shaped value":           {"Accept", "Bearer abcdefgh12345678", false},
		"literal with a digit":   {"X-Custom", "id ${X} abc123def456", false},
	}
	for label, tc := range cases {
		if got := headerEntryIsSafe(tc.name, tc.value); got != tc.want {
			t.Errorf("%s: headerEntryIsSafe(%q, %q) = %v, want %v", label, tc.name, tc.value, got, tc.want)
		}
	}
}

func TestTableLeaksValueIgnoresOtherKeys(t *testing.T) {
	if TableLeaksValue("options", map[string]any{"X": "abcdef"}) {
		t.Error("a table that is neither env nor headers was judged by a table rule")
	}
}

func TestStringKeyedEntriesReadsAnyKeyedMaps(t *testing.T) {
	entries := StringKeyedEntries(map[any]any{"TOKEN": "abc", 1: "skipped"})
	if len(entries) != 1 || entries["TOKEN"] != "abc" {
		t.Errorf("entries = %v, want only the string key", entries)
	}
	if StringKeyedEntries("not a table") != nil {
		t.Error("a scalar yielded entries")
	}
}

func TestNameValuePairIsJudgedByTheEnvRule(t *testing.T) {
	if !DecodedHoldsUndeclaredSecretValue(map[string]any{"name": "DB_PASSWORD", "value": "hunter2pass"}) {
		t.Error("a {name, value} env entry holding a password was accepted")
	}
	if DecodedHoldsUndeclaredSecretValue(map[string]any{"name": "LOG_LEVEL", "value": "debug"}) {
		t.Error("a {name, value} env entry holding configuration was refused")
	}
}

func TestIsEnvironmentFlag(t *testing.T) {
	cases := map[string]bool{
		"e": true, "env": true, "environment": false, "verbose": false, "api_key": false, "": false,
	}
	for name, want := range cases {
		if got := isEnvironmentFlag(name); got != want {
			t.Errorf("isEnvironmentFlag(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestLiteralCredential(t *testing.T) {
	for value, want := range map[string]bool{
		"": false, "  ": false, "-x": false, "${X}": false, "{env:X}": false, "{file:/x}": false, "abc": true,
		`"${X}"`: false, `'${X}'`: false, "/home/dev/.ssh/id_ed25519": false, "~/a/b": false,
		"${X}hunter2secret": true, "{env:X}hunter2secret": true, "${X:-hunter2secret}": true,
	} {
		if got := literalCredential(value); got != want {
			t.Errorf("literalCredential(%q) = %v, want %v", value, got, want)
		}
	}
}

func TestIsPlaceholderReference(t *testing.T) {
	for value, want := range map[string]bool{
		"${X}": true, "{env:X}": true, "\t${X}": true, "{file:/x}": true, "X": false, "$X": false, "{other:X}": false,
		"${X}y": false, "${X}${Y}": false, "{env:X}y": false, "{file:/x} y": false, "${}": false, "{env:}": false,
		`${X}"}`: true, `${X}\"]}`: true, "{env:X},": true, `${X}"x`: false,
		"${env:X}": true, "${X:-}": true, "${X:-y}": false, "${env:}": false,
	} {
		if got := isPlaceholderReference(value); got != want {
			t.Errorf("isPlaceholderReference(%q) = %v, want %v", value, got, want)
		}
	}
}

func TestAssignmentAndNameValueLeaks(t *testing.T) {
	if !AssignmentLeaksValue("API_KEY=abcdef") || AssignmentLeaksValue("AWS_REGION=eu-central-1") ||
		!AssignmentLeaksValue("LOG_LEVEL=sk-ant-api03-abc123def456") || AssignmentLeaksValue(3) ||
		AssignmentLeaksValue("not an assignment") || !AssignmentLeaksValue("API_KEY=abc\ndef") {
		t.Error("AssignmentLeaksValue misjudged an assignment")
	}
	if !NameValuePairLeaksValue(map[string]any{"name": "API_KEY", "value": "abcdef"}) ||
		NameValuePairLeaksValue(map[string]any{"value": "abcdef"}) ||
		NameValuePairLeaksValue(map[string]any{"name": "API_KEY"}) {
		t.Error("NameValuePairLeaksValue misjudged a pair")
	}
}

func TestEnvEntryIsSafeEdgeCases(t *testing.T) {
	cases := map[string]struct {
		key, value string
		want       bool
	}{
		"empty under a secret key":        {"API_KEY", "", true},
		"secret key with a safe suffix":   {"AUTH_TOKEN_MODE", "strict", false},
		"placeholder under a secret key":  {"API_KEY", "${API_KEY}", true},
		"16-character literal beside one": {"X_HEADERS", "a=${X},b=abcdefghijklmnop", false},
		"15-character literal beside one": {"X_HEADERS", "a=${X},b=abcdefghijklmno", true},
	}
	for name, tc := range cases {
		if got := envEntryIsSafe(tc.key, tc.value); got != tc.want {
			t.Errorf("%s: envEntryIsSafe(%q, %q) = %v, want %v", name, tc.key, tc.value, got, tc.want)
		}
	}
	if !headerEntryIsSafe("X-Auth", "") {
		t.Error("an empty header value was refused")
	}
}

func TestIsFilesystemPath(t *testing.T) {
	for value, want := range map[string]bool{
		"/home/dev/x": true, "~/a/b": true, "~/a": false, "/a": false, "./a/b": false, "a/b/c": false,
		"/x8Kd/93jf+zz==": false, "/home/dev/my file": false,
	} {
		if got := IsFilesystemPath(value); got != want {
			t.Errorf("IsFilesystemPath(%q) = %v, want %v", value, got, want)
		}
	}
}

func TestLooksLikeSecretValueChecksEveryMatch(t *testing.T) {
	if !LooksLikeSecretValue("bearer authentication, then Bearer abc123def456") {
		t.Error("a digit-bearing token after a prose match was missed")
	}
}

func TestTableLeaksValueWalksNestedEntries(t *testing.T) {
	if !TableLeaksValue("env", map[string]any{"cfg": map[string]any{"note": "opaque"}}) {
		t.Error("a raw value in a table nested under env was accepted")
	}
	if TableLeaksValue("env", map[string]any{"cfg": map[string]any{"note": "${X}"}}) {
		t.Error("a reference in a table nested under env was refused")
	}
	if !TableLeaksValue("headers", map[string]any{"cfg": []any{"ABCDEFGH"}}) {
		t.Error("a bare upper-case word in a list nested under headers was accepted")
	}
}

func TestBareLiteralSecretValueTreatsABareWordAsALiteral(t *testing.T) {
	for value, want := range map[string]bool{
		"JBSWY3DPEHPK3PXP": true, "PRODUCTION": true, "abc": true,
		"": false, "  ": false, "${X}": false, "{env:X}": false, "{file:/x}": false, "!op read x": false,
	} {
		if got := isBareLiteralSecretValue(value); got != want {
			t.Errorf("isBareLiteralSecretValue(%q) = %v, want %v", value, got, want)
		}
	}
}

// TestNameValuePairLeaksValueJudgesNonStringValues pins the raw-form rule for a
// {name, value} pair whose value is not a string: a number under a secret-named
// entry leaks, one under a count-named entry does not.
func TestNameValuePairLeaksValueJudgesNonStringValues(t *testing.T) {
	require.True(t, NameValuePairLeaksValue(map[string]any{"name": "API_KEY", "value": 12345}))
	require.False(t, NameValuePairLeaksValue(map[string]any{"name": "MAX_THINKING_TOKENS", "value": 31999}))
	require.False(t, NameValuePairLeaksValue(map[string]any{"value": 12345}))
}

// TestEnvEntryIsSafe pins the env-entry rule: a filesystem path and a number
// under a count-named key are configuration, a number under a secret-named key
// is not.
func TestEnvEntryIsSafeFilesystemAndCountRules(t *testing.T) {
	require.True(t, envEntryIsSafe("SOME_DIR", "/usr/local/bin"))
	require.True(t, envEntryIsSafe("MAX_THINKING_TOKENS", "31999"))
	require.False(t, envEntryIsSafe("API_KEY", "31999"))
}

// TestOnlyPlaceholdersCarrySecretsScansEveryRun pins that every leftover token
// run is checked, not only the first: a clean run before a digit run still leaks.
func TestOnlyPlaceholdersCarrySecretsScansEveryRun(t *testing.T) {
	require.True(t, onlyPlaceholdersCarrySecrets("x-api-key: ${X_API_KEY}"))
	require.False(t, onlyPlaceholdersCarrySecrets("${X} abcdefgh tok3nvalue99"))
}

// TestIsSecretTable pins that each table spelling is recognised and that only a
// mapping counts.
func TestIsSecretTable(t *testing.T) {
	table := map[string]any{"A": "b"}
	for _, key := range []string{"env", "environment", "headers", "http_headers", "query_params"} {
		require.Truef(t, IsSecretTable(key, table), "%q is a secret table", key)
	}
	require.False(t, IsSecretTable("model", table))
	require.False(t, IsSecretTable("env", "text"))
}

// TestTableLeaksValueJudgesEnvEntries pins that an env table is judged by the
// env rule.
func TestTableLeaksValueJudgesEnvEntries(t *testing.T) {
	require.True(t, TableLeaksValue("env", map[string]any{"API_KEY": "hunter2hunter"}))
	require.False(t, TableLeaksValue("env", map[string]any{"HOME_DIR": "/home/dev"}))
}

// TestEnvEntryIsSafeClearsAPathUnderASecretShapedKey pins that a filesystem path
// is configuration even under a secret-named key (a key file location).
func TestEnvEntryIsSafeClearsAPathUnderASecretShapedKey(t *testing.T) {
	require.True(t, envEntryIsSafe("SSH_KEY_FILE", "/home/dev/.ssh/id_ed25519"))
	require.False(t, envEntryIsSafe("SSH_KEY_FILE", "id_ed25519_literal"))
}

func TestPlainHeaderAndConfigEnvEntries(t *testing.T) {
	require.True(t, IsPlainHeaderName("User-Agent"))
	require.False(t, IsPlainHeaderName("X-Trace"))
	require.True(t, IsConfigEnvEntry("LOG_LEVEL", "debugging"))
	require.False(t, IsConfigEnvEntry("GREETING", "q7Rk2mVx9TzLp4Ws"))
}

func TestIsPlainPathTail(t *testing.T) {
	cases := map[string]bool{
		"/projects":            true,
		"/.local/bin":          true,
		"/projects/":           true,
		"/abcdefghijklmno":     true,
		"/abcdefghijklmnop":    false,
		"/my-application-data": false,
		"/projects2":           false,
		"/pro+jects":           false,
		"/pro=jects":           false,
		"projects":             false,
		"-/projects":           false,
		"":                     false,
	}
	for text, want := range cases {
		require.Equal(t, want, IsPlainPathTail(text), text)
	}
}
