package secretshape

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestArgumentsLeakValue(t *testing.T) {
	cases := map[string]struct {
		arguments []any
		want      bool
	}{
		"flag then literal":                          {[]any{"--access-token", "abcdef"}, true},
		"flag then numeric token":                    {[]any{"--access-token", 84736251}, true},
		"flag then numeric password":                 {[]any{"--password", 1234}, true},
		"flag then numeric float":                    {[]any{"--client-secret", 84736251.0}, true},
		"joined flag":                                {[]any{"--client-secret=abcdef"}, true},
		"curl joined pair spanning lines":            {[]any{"curl", "-ualice:\nhunter2"}, true},
		"curl long pair spanning lines":              {[]any{"curl", "--user=alice:\nhunter2"}, true},
		"curl empty joined user":                     {[]any{"curl", "--user=", "https://api.example.com"}, false},
		"number not after a secret flag":             {[]any{"--verbose", 84736251}, false},
		"number first":                               {[]any{84736251, "--verbose"}, false},
		"args placeholder with a literal suffix":     {[]any{"--api-key", "${API_KEY}hunter2secret"}, true},
		"args dollar pass is literal":                {[]any{"curl", "alice:$PASS@api.example.com"}, true},
		"args placeholder pass":                      {[]any{"curl", "alice:${PASS}@api.example.com"}, false},
		"args placeholder pass with a suffix":        {[]any{"curl", "alice:${PASS}hunter2@api.example.com"}, true},
		"joined secret flag before a number":         {[]any{"--token=x", 84736251}, true},
		"secret name without a dash before a number": {[]any{"api_key", 84736251}, false},
		"joined placeholder flag before a number":    {[]any{"--token=${X}", 84736251}, false},
		"auth flag (leaf marker)":                    {[]any{"--auth", "abcdef"}, true},
		"non-flag before the flag":                   {[]any{"run", "--token", "abcdef"}, true},
		"other flag before the flag":                 {[]any{"--verbose", "--token", "abcdef"}, true},
		"secret flag last":                           {[]any{"run", "--token"}, false},
		"location flag":                              {[]any{"--token-file", "/run/secrets/t"}, false},
		"flag then another flag":                     {[]any{"--token", "--verbose"}, false},
		"flag then placeholder":                      {[]any{"--token", "${TOKEN}"}, false},
		"flag then bool":                             {[]any{"--token", true}, false},
		"flag then nil":                              {[]any{"--token", nil}, false},
		"non-string before the flag":                 {[]any{1, "--token", "abcdef"}, true},
		"separate env flag":                          {[]any{"-e", "DB_PASSWORD=hunter2pass"}, true},
		"joined env flag":                            {[]any{"--env=DB_PASSWORD=hunter2pass"}, true},
		"short joined env flag":                      {[]any{"-e=DB_PASSWORD=hunter2pass"}, true},
		"joined env harmless":                        {[]any{"--env=LOG_LEVEL=debug"}, false},
		"quoted placeholder value":                   {[]any{"--api_key", `"${X_API_KEY}"`}, false},
		"path flag value":                            {[]any{"--key", "/home/dev/.ssh/id_ed25519"}, false},
		"curl user pair": {
			[]any{"curl", "-u", "alice:s3cretpass", "https://api.example"},
			true,
		},
		"curl joined user pair": {
			[]any{"curl", "--user=alice:s3cretpass", "https://api.example"},
			true,
		},
		"curl placeholder pass":  {[]any{"curl", "-u", "alice:${API_TOKEN}"}, false},
		"user pair without curl": {[]any{"-u", "1000:1000"}, false},
		"empty element":          {[]any{"curl", "", "-u", "alice:s3cretpass"}, true},
		"curl after the user pair": {
			[]any{"docker", "run", "-u", "1000:1000", "img", "curl", "x"},
			false,
		},
		"semicolon inside an arg": {
			[]any{"curl", "https://api.example.com/a;b", "-u", "alice:hunter2"},
			true,
		},
		"dollar password in argv": {[]any{"curl", "-u", "alice:$hunter2", "https://x.example"}, true},
	}
	for name, tc := range cases {
		if got := ArgumentsLeakValue(tc.arguments); got != tc.want {
			t.Errorf("%s: ArgumentsLeakValue(%v) = %v, want %v", name, tc.arguments, got, tc.want)
		}
	}
}

func TestCommandStringLeaksValue(t *testing.T) {
	cases := map[string]struct {
		command string
		want    bool
	}{
		"single-quoted dollar pass": {"curl 'alice:$s3cr3tXYZ9@api.example.com'", true},
		"expanded dollar pass":      {"curl \"alice:$PASS@api.example.com\"", false},
		"single-quoted placeholder": {"curl 'alice:${PASS}@api.example.com'", false},
		"multi-line env value":      {"docker run -e API_KEY='hunter2\nsecret' img", true},
		"multi-line joined env":     {"docker run --env=API_KEY='hunter2\nsecret' img", true},
		"underscore api key":        {"mytool --api_key hunter2pass", true},
		"hyphen api key":            {"mytool --api-key hunter2pass", true},
		"underscore access token":   {"mytool --access_token abcdef", true},
		"underscore client secret":  {"mytool --client_secret=abcdef", true},
		"env assignment":            {"docker run -e API_KEY=hunter2pass x", true},
		"env long flag":             {"docker run --env DB_PASSWORD=hunter2pass x", true},
		"placeholdered flag":        {"mytool --api_key ${X_API_KEY}", false},
		"quoted placeholder flag":   {`mytool --api_key "${X_API_KEY}"`, false},
		"path flag":                 {"curl --key /home/dev/.ssh/id_ed25519", false},
		"joined env assignment":     {"docker run --env=DB_PASSWORD=hunter2pass x", true},
		"joined env short flag":     {"docker run -e=DB_PASSWORD=hunter2pass x", true},
		"joined env harmless":       {"docker run --env=LOG_LEVEL=debug x", false},
		"harmless environment":      {"docker run -e LOG_LEVEL=debug x", false},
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
		"unclosed braced variable":          {"curl -u alice:${PASS https://x.example.com", true},
		"literal default":                   {`curl -u "alice:${PASS:-s3cret}" https://x.example.com`, true},
		"secret flag in a nested command":   {`sh -c "tool --api-key hunter2secret"`, true},
		"env flag in a nested command":      {`bash -c "docker run -e API_KEY=hunter2secret img"`, true},
		"quoted secret flag value":          {`tool --api-key "hunter2 secret"`, true},
		"quoted placeholder value":          {`tool --api-key "${API_KEY}"`, false},
		"placeholder with a literal suffix": {"tool --api-key ${API_KEY}hunter2secret", true},
		"secret flag ending its command":    {"tool --api-key; echo hunter2secret", false},
		"secret flag ending its line":       {"tool --api-key\nhunter2secret", false},
		"no flag at all":                    {"hunter2secret", false},
		"reference default":                 {`curl -u "alice:${PASS:-$FALLBACK}" https://x.example.com`, false},
		"positional fallback":               {`curl -u "alice:${PASS:-$1}" https://x.example.com`, false},
		"substitution fallback":             {`curl -u "alice:${PASS:-$(pass show api)}" https://x.example.com`, false},
		"escaped fallback":                  {`curl -u "alice:${PASS:-\$FALLBACK}" https://x.example.com`, true},
		"escaped backslash at a line end":   {"curl https://x.example.com \\\\\ndocker run -u 1000:1000 img", false},
		"argument-free flag in a cluster":   {"curl -4u alice:hunter2 https://api.example.com", true},
		"escaped quote in a url":            {`curl "https://x/a\";b" -u alice:hunter2`, true},
		"quoted flag":                       {"curl '-u' alice:hunter2 https://api.example.com", true},
		"mixed-quoted dollar":               {`curl -u "alice:"'$hunter2' https://api.example.com`, true},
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
		"curl after an in-word '&'":  {"echo done&curl -u alice:hunter2 https://api.example.com", true},
		"in-word '&' then redirects": {"echo done&curl 2>&1 -u alice:hunter2 https://api.example.com", true},
		"in-word '&' then &> redirect": {
			"echo done&curl &>/dev/null -u alice:hunter2 https://api.example.com",
			true,
		},
		"in-word '&' then <& redirect":      {"echo done&curl <&0 -u alice:hunter2 https://api.example.com", true},
		"backtick before the password":      {"curl -u `whoami`:hunter2 https://api.example.com", true},
		"escaped '|' before a '#'":          {"curl -u $(printf alice\\|#):hunter2 https://api.example.com", true},
		"escaped literal after a reference": {"curl -u alice:$KEY\\hunter2 https://api.example.com", true},
		"quoted literal after a reference":  {"curl -u alice:$KEY'x' https://api.example.com", true},
		"double-quoted literal after it":    {"curl -u alice:$KEY\"hunter2\" https://api.example.com", true},
		"empty quote before a literal":      {"curl -u alice:$KEY\"\"hunter2 https://api.example.com", true},
		"empty quote after a reference":     {"curl -u alice:$KEY\"\" https://api.example.com", false},
		"quoted reference":                  {"curl -u alice:\"$KEY\" https://api.example.com", false},
		"quoted suffix in userinfo":         {"curl alice:$KEY\"hunter2\"@example.com", true},
		"empty quote in userinfo":           {"curl alice:$KEY\"\"hunter2@example.com", true},
		"escaped suffix in userinfo":        {"curl alice:$KEY\\hunter2@example.com", true},
		"quoted reference in userinfo":      {"curl alice:\"$KEY\"@example.com", false},
		"backtick before a space":           {"curl -u \"` printf '%s' '$('`:hunter2\" https://api.example.com", true},
		"'$(' inside a backtick body":       {"curl -u `printf '$('`:hunter2 https://api.example.com", true},
		"'#' inside a backtick in a $( )":   {"curl -u $(echo `echo #)`):hunter2 https://api.example.com", true},
		"whole backtick substitution":       {"curl -u alice:`pass show api` https://api.example.com", false},
		"comment ')' in a substitution": {
			"curl -u $(printf alice # ignored )\n):hunter2 https://api.example.com",
			true,
		},
		"escaped '>' before '&'": {"echo marker\\>&curl -u alice:hunter2 https://api.example.com", true},
		"escaped '<' before '&'": {"echo marker\\<&curl -u alice:hunter2 https://api.example.com", true},
		// Either reading of an in-word '&' refuses, so the query reading's
		// curl -u over docker's user flag is a refusal too.
		"in-word '&' read as a query": {"curl https://api.example.com&docker run -u 1000:1000 img", true},
		"joined flag closing code":    {"`curl -ualice:s3cretpass`", true},
		"joined flag closing subst":   {"$(curl --user=alice:s3cretpass)", true},
		"joined flag ending command":  {"curl -ualice:s3cretpass; ls", true},
		"continued curl line":         {"curl \\\n  -u alice:s3cretpass https://api.example", true},
		"quoted shell variable":       {`curl -u user:"$PASS" https://api.example`, false},
		"quoted shell variables":      {`curl -u "$U":"$P" https://api.example`, false},
		"curl empty password":         {"curl -u alice: https://api.example", false},
		"curl placeholder pass":       {"curl -u alice:${API_TOKEN} https://api.example", false},
		"curl shell variable pass":    {`curl -u "$USER:$API_TOKEN" https://api.example`, false},
		"docker uid and gid":          {"docker run -u 1000:1000 image", false},
		"docker user and group":       {"docker run --user app:app image", false},
	}
	for name, tc := range cases {
		if got := commandStringLeaksValue(tc.command); got != tc.want {
			t.Errorf("%s: commandStringLeaksValue(%q) = %v, want %v", name, tc.command, got, tc.want)
		}
	}
}

func TestCommandTextLeaksReadsQuotedCommandsToTheGivenDepth(t *testing.T) {
	t.Parallel()
	const quoted = `sh -c "curl -u alice:pw x"`

	require.True(t, commandTextLeaks(quoted, 1))
	require.False(t, commandTextLeaks(quoted, 0))
	for value, leaks := range map[string]bool{
		`x $(y $(z $(tool --api-key 'hunter2')))`:                                true,
		`echo $(echo $(echo $(curl -u 'alice: hunter2' https://h)))`:             true,
		`a $(b $(c $(d $(tool --api-key hunter2secret))))`:                       true,
		`sh -c "ssh box 'tool --api-key \${API_KEY}'"`:                           false,
		`sh -c "ssh box 'curl https://h; docker run -u 1000:1000 img'"`:          false,
		`sh -c "ssh box 'tool --password; echo done'"`:                           false,
		`sh -c 'ssh host "curl -u alice:\${PASS:-\$(pass show api)} https://h"'`: false,
	} {
		require.Equal(t, leaks, commandStringLeaksValue(value), value)
	}
}

func TestCommandStringLeaksValueScalesWithManyReferences(t *testing.T) {
	t.Parallel()
	command := "curl alice:" + strings.Repeat(`$X""`, 40000) + "@example.com"
	require.NotPanics(t, func() { _ = commandStringLeaksValue(command) })
}

func TestSecretFlagValuesAreTheLiteralsPassedThroughSecretFlags(t *testing.T) {
	t.Parallel()

	for command, want := range map[string][]string{
		"tool --api-key first-value --verbose":               {"first-value"},
		"tool --token zz-value --secret aa-value":            {"aa-value", "zz-value"},
		"tool --token /etc/keys/token":                       nil,
		"tool --api-key=joined-value":                        {"joined-value"},
		"tool --token; other plain-word":                     nil,
		"tool --token":                                       nil,
		"tool --password --non-interactive":                  nil,
		"tool --password-stdin plain-word":                   nil,
		"tool --name plain-word":                             nil,
		"tool plain-word --verbose":                          nil,
		`tool --token $TOKEN --secret "$(cat key)"`:          nil,
		"tool --token `cat key` done":                        nil,
		"tool --token=\"$(cat key)\" --secret \"`cat key`\"": nil,
		`tool --token=$(cat key)`:                            nil,
		`tool --token '$(separate-value)'`:                   {"$(separate-value)"},
		`tool --token='$(joined-value)'`:                     {"$(joined-value)"},
		"tool --token '`backtick-value`'":                    {"`backtick-value`"},
		`tool --token '$plainvariable'`:                      nil,
		`tool --token "\$(escaped-value)"`:                   {"$(escaped-value)"},
		`sh -c 'tool --token quoted-value'`:                  {"quoted-value"},
		"tool $(other --token substituted-value)":            {"substituted-value"},
	} {
		require.Equal(t, want, SecretFlagValues(command), command)
	}
}

func TestSecretFlagValuesAreReadAsDeepAsCommandsAreQuoted(t *testing.T) {
	t.Parallel()
	command := "tool --token deep-value"
	for range quotedCommandDepth {
		command = "sh -c " + strconv.Quote(command)
	}

	require.Equal(t, []string{"deep-value"}, SecretFlagValues(command))
	require.Empty(t, SecretFlagValues("sh -c "+strconv.Quote(command)))
}
