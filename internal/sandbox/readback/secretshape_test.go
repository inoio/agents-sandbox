package readback

import (
	"strings"
	"testing"
)

func TestLooksLikeSecretValue(t *testing.T) {
	secret := map[string]string{
		"x-api-key header":       "x-api-key: sk-ant-abcdef123456",
		"authorization header":   "Authorization=Bearer abcdefgh12345678",
		"bearer token":           "Bearer eyJhbGciOiJIUzI1NiJ9.payload",
		"basic auth":             "Basic dXNlcjpwYXNzd29yZA==",
		"proxy userinfo":         "http://alice:s3cret@proxy.corp:3128",
		"bracketed userinfo":     "see [alice:hunter2@api.example.com]",
		"git url userinfo":       "https://oauth2:glpat-abcdefghij@gitlab.example/x.git",
		"anthropic key":          "sk-ant-api03-abcdefghijkl",
		"openai key in command":  "echo sk-proj-abc123def456ghij",
		"github pat":             "ghp_abcdefghijklmnopqrstuvwxyz0123",
		"github fine-grained":    "github_pat_11ABCDEFG0123456789_abcdef",
		"slack token":            "xoxb-123456789012-abcdefghijkl",
		"aws access key":         "AKIAIOSFODNN7EXAMPLE",
		"gitlab token":           "glpat-abcdefghij1234567890",
		"google api key":         "AIzaSyA-abcdefghijklmnopqrstuvwxyz12345",
		"hook with bearer token": `curl -H "Authorization: Bearer abcdefgh12345678" https://api.example`,
		"schemeless userinfo":    "curl alice:s3cretpass@api.example.com/v1",
		"quoted userinfo":        `fetch "alice:s3cretpass@api.example.com"`,
		"curl basic auth flag":   "curl -u alice:s3cretpass https://api.example",
		"userinfo after mailto":  "mailto:dev@example.com alice:s3cretpass@api.example.com",
		"scheme inside password": "alice:tel:hunter2@api.example.com",
		"inline code curl":       "- Run `curl -u admin:s3cretPass https://ci.example.com`",
		"substituted curl":       "token=$(curl -u a:hunter2 https://x.example)",
		"curl.exe":               `C:\tools\curl.exe -u a:hunter2 https://x.example`,
		"inline code userinfo":   "connect to `alice:hunter2@db.example.com`",
		"userinfo after comma":   "hosts: x,alice:hunter2@db.example.com",
		"userinfo with port":     "alice:hunter2@db.example.com:5432/app",
		"userinfo to localhost":  "curl alice:hunter2@localhost:8080/x",
		"userinfo to bare local": "alice:hunter2@localhost",
		"userinfo to a service":  "alice:hunter2@db:5432",
		"one-digit service port": "alice:hunter2@db:5",
		"userinfo to an ip":      "alice:hunter2@10.0.0.1",
		"userinfo ends sentence": "Use alice:hunter2@db.example.com.",
	}
	for name, value := range secret {
		if !looksLikeSecretValue(value) {
			t.Errorf("%s: looksLikeSecretValue(%q) = false, want true", name, value)
		}
	}

	plain := map[string]string{
		"model":            "claude-haiku-4-5",
		"url without auth": "https://api.anthropic.com/v1",
		"proxy no auth":    "http://proxy.corp:3128",
		"command":          "npx -y @modelcontextprotocol/server-filesystem /workspace",
		"word bearer":      "the bearer of news",
		"short sk":         "sk-1",
		"permission":       "Bash(ls:*)",
		"placeholder":      "${ANTHROPIC_API_KEY}",
		"scp-style git":    "git clone git@github.com:org/repo.git",
		"image digest":     "nginx:1.25@sha256:0123456789abcdef",
		"mailto link":      "mailto:dev@example.com",
		"sip uri":          "sip:alice@example.com",
		"placeholder pass": "alice:${API_TOKEN}@api.example.com",
		"email in prose":   "write to dev@example.com: it helps",
		"npm alias":        `{"react": "npm:preact@10.19.3"}`,
		"deno npm spec":    "deno run -A npm:create-vite@5.2.0",
		"prerelease spec":  "npm:foo@1.2.3-rc1",
		"curl elsewhere":   "# use curl for health checks\n    command: docker exec -u 1000:1000 c sh\n",
		"curl after -u":    "docker exec -u 1000:1000 c curl https://x.example",
		"curl then docker": "curl https://x.example; docker run -u 1000:1000 img",
		"curl piped":       "curl https://x.example | docker run -u 1000:1000 img",
		"curl and then":    "curl https://x.example && docker run -u 1000:1000 img",
		"curl in code":     "`curl https://x.example` and docker run -u 1000:1000 img",
		"curl substituted": "$(curl https://x.example) docker run -u 1000:1000 img",
		"glued semicolon":  "curl x;docker run -u 1000:1000 img",
		"glued pipe":       "curl https://x|sudo -u root:wheel sh",
	}
	for name, value := range plain {
		if looksLikeSecretValue(value) {
			t.Errorf("%s: looksLikeSecretValue(%q) = true, want false", name, value)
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
		if !isNonSecretScalar(value) {
			t.Errorf("isNonSecretScalar(%q) = false, want true", value)
		}
	}
	for _, value := range []string{"", "sk-1", "1e", "abc"} {
		if isNonSecretScalar(value) {
			t.Errorf("isNonSecretScalar(%q) = true, want false", value)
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
	if tableLeaksValue("options", map[string]any{"X": "abcdef"}) {
		t.Error("a table that is neither env nor headers was judged by a table rule")
	}
}

func TestStringKeyedEntriesReadsAnyKeyedMaps(t *testing.T) {
	entries := stringKeyedEntries(map[any]any{"TOKEN": "abc", 1: "skipped"})
	if len(entries) != 1 || entries["TOKEN"] != "abc" {
		t.Errorf("entries = %v, want only the string key", entries)
	}
	if stringKeyedEntries("not a table") != nil {
		t.Error("a scalar yielded entries")
	}
}

func TestNameValuePairIsJudgedByTheEnvRule(t *testing.T) {
	if !decodedHoldsUndeclaredSecretValue(map[string]any{"name": "DB_PASSWORD", "value": "hunter2pass"}) {
		t.Error("a {name, value} env entry holding a password was accepted")
	}
	if decodedHoldsUndeclaredSecretValue(map[string]any{"name": "LOG_LEVEL", "value": "debug"}) {
		t.Error("a {name, value} env entry holding configuration was refused")
	}
}

func TestArgumentsLeakValue(t *testing.T) {
	cases := map[string]struct {
		arguments []any
		want      bool
	}{
		"flag then literal":               {[]any{"--access-token", "abcdef"}, true},
		"flag then numeric token":         {[]any{"--access-token", 84736251}, true},
		"flag then numeric password":      {[]any{"--password", 1234}, true},
		"flag then numeric float":         {[]any{"--client-secret", 84736251.0}, true},
		"joined flag":                     {[]any{"--client-secret=abcdef"}, true},
		"curl joined pair spanning lines": {[]any{"curl", "-ualice:\nhunter2"}, true},
		"curl long pair spanning lines":   {[]any{"curl", "--user=alice:\nhunter2"}, true},
		"curl empty joined user":          {[]any{"curl", "--user=", "https://api.example.com"}, false},
		"auth flag (leaf marker)":         {[]any{"--auth", "abcdef"}, true},
		"non-flag before the flag":        {[]any{"run", "--token", "abcdef"}, true},
		"other flag before the flag":      {[]any{"--verbose", "--token", "abcdef"}, true},
		"secret flag last":                {[]any{"run", "--token"}, false},
		"location flag":                   {[]any{"--token-file", "/run/secrets/t"}, false},
		"flag then another flag":          {[]any{"--token", "--verbose"}, false},
		"flag then placeholder":           {[]any{"--token", "${TOKEN}"}, false},
		"flag then bool":                  {[]any{"--token", true}, false},
		"flag then nil":                   {[]any{"--token", nil}, false},
		"non-string before the flag":      {[]any{1, "--token", "abcdef"}, true},
		"separate env flag":               {[]any{"-e", "DB_PASSWORD=hunter2pass"}, true},
		"joined env flag":                 {[]any{"--env=DB_PASSWORD=hunter2pass"}, true},
		"short joined env flag":           {[]any{"-e=DB_PASSWORD=hunter2pass"}, true},
		"joined env harmless":             {[]any{"--env=LOG_LEVEL=debug"}, false},
		"quoted placeholder value":        {[]any{"--api_key", `"${X_API_KEY}"`}, false},
		"path flag value":                 {[]any{"--key", "/home/dev/.ssh/id_ed25519"}, false},
		"curl user pair":                  {[]any{"curl", "-u", "alice:s3cretpass", "https://api.example"}, true},
		"curl joined user pair":           {[]any{"curl", "--user=alice:s3cretpass", "https://api.example"}, true},
		"curl placeholder pass":           {[]any{"curl", "-u", "alice:${API_TOKEN}"}, false},
		"user pair without curl":          {[]any{"-u", "1000:1000"}, false},
		"empty element":                   {[]any{"curl", "", "-u", "alice:s3cretpass"}, true},
		"curl after the user pair":        {[]any{"docker", "run", "-u", "1000:1000", "img", "curl", "x"}, false},
		"semicolon inside an arg":         {[]any{"curl", "https://api.example.com/a;b", "-u", "alice:hunter2"}, true},
		"dollar password in argv":         {[]any{"curl", "-u", "alice:$hunter2", "https://x.example"}, true},
	}
	for name, tc := range cases {
		if got := argumentsLeakValue(tc.arguments); got != tc.want {
			t.Errorf("%s: argumentsLeakValue(%v) = %v, want %v", name, tc.arguments, got, tc.want)
		}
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
	} {
		if got := literalCredential(value); got != want {
			t.Errorf("literalCredential(%q) = %v, want %v", value, got, want)
		}
	}
}

func TestIsPlaceholderReference(t *testing.T) {
	for value, want := range map[string]bool{"${X}": true, "{env:X}": true, "\t${X}": true, "{file:/x}": true, "X": false, "$X": false, "{other:X}": false} {
		if got := isPlaceholderReference(value); got != want {
			t.Errorf("isPlaceholderReference(%q) = %v, want %v", value, got, want)
		}
	}
}

func TestAssignmentAndNameValueLeaks(t *testing.T) {
	if !assignmentLeaksValue("API_KEY=abcdef") || assignmentLeaksValue("AWS_REGION=eu-central-1") ||
		!assignmentLeaksValue("LOG_LEVEL=sk-ant-api03-abc123def456") || assignmentLeaksValue(3) ||
		assignmentLeaksValue("not an assignment") {
		t.Error("assignmentLeaksValue misjudged an assignment")
	}
	if !nameValuePairLeaksValue(map[string]any{"name": "API_KEY", "value": "abcdef"}) ||
		nameValuePairLeaksValue(map[string]any{"value": "abcdef"}) ||
		nameValuePairLeaksValue(map[string]any{"name": "API_KEY"}) {
		t.Error("nameValuePairLeaksValue misjudged a pair")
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
		if got := isFilesystemPath(value); got != want {
			t.Errorf("isFilesystemPath(%q) = %v, want %v", value, got, want)
		}
	}
}

func TestLooksLikeSecretValueChecksEveryMatch(t *testing.T) {
	if !looksLikeSecretValue("bearer authentication, then Bearer abc123def456") {
		t.Error("a digit-bearing token after a prose match was missed")
	}
}

func TestTableLeaksValueWalksNestedEntries(t *testing.T) {
	if !tableLeaksValue("env", map[string]any{"cfg": map[string]any{"note": "opaque"}}) {
		t.Error("a raw value in a table nested under env was accepted")
	}
	if tableLeaksValue("env", map[string]any{"cfg": map[string]any{"note": "${X}"}}) {
		t.Error("a reference in a table nested under env was refused")
	}
	if !tableLeaksValue("headers", map[string]any{"cfg": []any{"ABCDEFGH"}}) {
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

func TestCommandStringLeaksValue(t *testing.T) {
	cases := map[string]struct {
		command string
		want    bool
	}{
		"underscore api key":       {"mytool --api_key hunter2pass", true},
		"hyphen api key":           {"mytool --api-key hunter2pass", true},
		"underscore access token":  {"mytool --access_token abcdef", true},
		"underscore client secret": {"mytool --client_secret=abcdef", true},
		"env assignment":           {"docker run -e API_KEY=hunter2pass x", true},
		"env long flag":            {"docker run --env DB_PASSWORD=hunter2pass x", true},
		"placeholdered flag":       {"mytool --api_key ${X_API_KEY}", false},
		"quoted placeholder flag":  {`mytool --api_key "${X_API_KEY}"`, false},
		"path flag":                {"curl --key /home/dev/.ssh/id_ed25519", false},
		"joined env assignment":    {"docker run --env=DB_PASSWORD=hunter2pass x", true},
		"joined env short flag":    {"docker run -e=DB_PASSWORD=hunter2pass x", true},
		"joined env harmless":      {"docker run --env=LOG_LEVEL=debug x", false},
		"harmless environment":     {"docker run -e LOG_LEVEL=debug x", false},
		"plain command": {
			"npx -y @modelcontextprotocol/server-filesystem /workspace",
			false,
		},
		"header line":              {"Authorization=Bearer ${OTEL_TOKEN}", false},
		"curl user pair":           {"curl -u alice:s3cretpass https://api.example", true},
		"curl long user pair":      {"curl --user alice:s3cretpass https://api.example", true},
		"curl joined user pair":    {"curl --user=alice:s3cretpass https://api.example", true},
		"curl short joined pair":   {"curl -ualice:s3cretpass https://api.example", true},
		"curl clustered user flag": {"curl -su alice:s3cretpass https://api.example", true},
		"curl proxy user pair":     {"curl -U bob:hunter2 -x proxy:3128 https://api.example", true},
		"curl long proxy user": {
			"/usr/bin/curl --proxy-user bob:hunter2 https://api.example",
			true,
		},
		"curl quoted pair":           {`curl -u "alice:s3cretpass" https://api.example`, true},
		"curl permission resource":   {"curl -u alice:s3cretpass *", true},
		"curl user only":             {"curl -u alice https://api.example", false},
		"curl user flag last":        {"curl https://api.example -u", false},
		"curl user pair last":        {"curl https://api.example -u alice:s3cretpass", true},
		"curl after sudo":            {"sudo curl -u alice:s3cretpass https://api.example", true},
		"clustered joined pair":      {"curl -sualice:hunter2 https://api.example.com", true},
		"header joined to a cluster": {"curl -HUser-Agent:foo https://api.example.com", false},
		"quoted curl path": {
			`"/usr/bin/curl" -u alice:hunter2 https://api.example.com`,
			true,
		},
		"dash password":             {"curl -u alice:-hunter2 https://api.example.com", true},
		"path-like password":        {"curl -u alice:/tmp/hunter2 https://api.example.com", true},
		"single-quoted dollar":      {`curl -u 'alice:$hunter2' https://api.example.com`, true},
		"single-quoted password":    {`curl -u alice:'$hunter2' https://api.example.com`, true},
		"env placeholder password":  {"curl -u alice:{env:PASS} https://api.example.com", false},
		"quoted pair with a space":  {"curl -u 'alice: hunter2' https://api.example.com", true},
		"quoted url with semicolon": {`curl "https://x.example/a;b" -u alice:hunter2`, true},
		"continued inside the pair": {"curl -u alice:\\\nhunter2 https://api.example.com", true},
		"apostrophe in prose": {
			"Don't run curl -u alice:hunter2 https://api.example.com",
			true,
		},
		"user flag ending a command": {"curl -u; alice:hunter2 x", false},
		"joined pair then a word":    {"curl -ualice:hunter2 example.com", true},
		"joined user only":           {"curl -ualice https://api.example.com", false},
		"clustered after -LO":        {"curl -LOu a:s3cret https://x.example", true},
		"clustered after -JO":        {"curl -JOu a:s3cret https://x.example", true},
		"double-quoted substitution": {`TOKEN="$(curl -s -u admin:s3cret https://x/token)"`, true},
		"sh -c":                      {`sh -c "curl -u a:pw x"`, true},
		"bash -c single-quoted":      {`bash -c 'curl -u a:pw x'`, true},
		"toml command":               {`command = "sh -c 'curl -u a:s3cret x'"`, true},
		"commented-out flag":         {"curl https://x.example # -u alice:pw", false},
		"substitution in the user": {
			"curl -u $(printf alice):hunter2 https://api.example.com",
			true,
		},
		"unquoted substitution":     {"TOKEN=$(curl -s -u admin:s3cret https://x/token)", true},
		"commented-out command":     {"# curl -u alice:hunter2 https://api.example.com", true},
		"quoted dollar then text":   {`curl -u alice:"$"hunter2 https://api.example.com`, true},
		"bare dollar password":      {"curl -u alice:$ https://api.example.com", true},
		"multiline quoted password": {"curl -u 'alice:\nhunter2' https://api.example.com", true},
		"curl then docker on the next line": {
			"curl https://x.example\ndocker run -u 1000:1000 img",
			false,
		},
		"command after a comment line":     {"# fetch\ncurl -u alice:hunter2 https://x.example", true},
		"apostrophes around a command":     {"Don't forget\ncurl -u alice:hunter2 x\nit's done", true},
		"unclosed substitutions":           {":" + strings.Repeat("$(", 4096), false},
		"joined short flag spanning lines": {"curl '-ualice:\nhunter2' https://api.example.com", true},
		"joined long flag spanning lines": {
			"curl '--user=alice:\nhunter2' https://api.example.com",
			true,
		},
		"quoted parenthesis in a substitution": {
			"curl -u $(printf 'a)'):hunter2 https://x.example.com",
			true,
		},
		"double-quoted parenthesis in a substitution": {
			`curl -u $(printf "a\")"):hunter2 https://x.example.com`,
			true,
		},
		"escaped parenthesis in a substitution": {
			`curl -u $(printf a\)):hunter2 https://x.example.com`,
			true,
		},
		"unpaired quote in a substitution": {"curl -u $(printf a'):hunter2 https://x.example.com", true},
		"empty joined user":                {"curl --user= https://api.example.com", false},
		"empty joined proxy user":          {"curl --proxy-user= https://api.example.com", false},
		"long flag then a pair":            {"curl --user alice:hunter2 https://api.example.com", true},
		"redirection joined to curl": {
			"curl</dev/null -u alice:hunter2 https://x.example.com",
			true,
		},
		"redirection before the flag": {"curl https://x.example.com 2>&1 -u alice:hunter2", true},
		"ampersand redirection": {
			"curl &>/dev/null -u alice:hunter2 https://x.example.com",
			true,
		},
		"quoted redirection is data": {`curl "-u" "alice:hunter2>x" https://x.example.com`, true},
		"quotes inside a quoted substitution": {
			`curl -u "$(printf "a;b")":hunter2 https://x.example.com`,
			true,
		},
		"quoted parenthesis inside a quoted substitution": {
			`curl -u "$(echo 'a):$X'):hunter2" https://x.example.com`,
			true,
		},
		"variable with a literal suffix":  {"curl -u alice:$PASS-hunter2 https://x.example.com", true},
		"braced variable":                 {"curl -u alice:${PASS} https://x.example.com", false},
		"double-quoted variable password": {`curl -u alice:"$PASS" https://x.example.com`, false},
		"substitution password": {
			"curl -u alice:$(pass show api) https://x.example.com",
			false,
		},
		"unclosed braced variable":        {"curl -u alice:${PASS https://x.example.com", true},
		"literal default":                 {`curl -u "alice:${PASS:-s3cret}" https://x.example.com`, true},
		"reference default":               {`curl -u "alice:${PASS:-$FALLBACK}" https://x.example.com`, false},
		"positional fallback":             {`curl -u "alice:${PASS:-$1}" https://x.example.com`, false},
		"substitution fallback":           {`curl -u "alice:${PASS:-$(pass show api)}" https://x.example.com`, false},
		"escaped fallback":                {`curl -u "alice:${PASS:-\$FALLBACK}" https://x.example.com`, true},
		"escaped backslash at a line end": {"curl https://x.example.com \\\\\ndocker run -u 1000:1000 img", false},
		"argument-free flag in a cluster": {"curl -4u alice:hunter2 https://api.example.com", true},
		"escaped quote in a url":          {`curl "https://x/a\";b" -u alice:hunter2`, true},
		"quoted flag":                     {"curl '-u' alice:hunter2 https://api.example.com", true},
		"mixed-quoted dollar":             {`curl -u "alice:"'$hunter2' https://api.example.com`, true},
		"curl after a separator": {
			"cd /tmp; curl -u alice:s3cretpass https://api.example",
			true,
		},
		"curl glued to separator": {
			"cd /tmp;curl -u alice:s3cretpass https://api.example",
			true,
		},
		"url query inside curl": {
			"curl https://x.example/?a=1&b=2 -u alice:s3cretpass",
			true,
		},
		"joined flag closing code":   {"`curl -ualice:s3cretpass`", true},
		"joined flag closing subst":  {"$(curl --user=alice:s3cretpass)", true},
		"joined flag ending command": {"curl -ualice:s3cretpass; ls", true},
		"continued curl line":        {"curl \\\n  -u alice:s3cretpass https://api.example", true},
		"quoted shell variable":      {`curl -u user:"$PASS" https://api.example`, false},
		"quoted shell variables":     {`curl -u "$U":"$P" https://api.example`, false},
		"curl empty password":        {"curl -u alice: https://api.example", false},
		"curl placeholder pass":      {"curl -u alice:${API_TOKEN} https://api.example", false},
		"curl shell variable pass":   {`curl -u "$USER:$API_TOKEN" https://api.example`, false},
		"docker uid and gid":         {"docker run -u 1000:1000 image", false},
		"docker user and group":      {"docker run --user app:app image", false},
	}
	for name, tc := range cases {
		if got := commandStringLeaksValue(tc.command); got != tc.want {
			t.Errorf("%s: commandStringLeaksValue(%q) = %v, want %v", name, tc.command, got, tc.want)
		}
	}
}
