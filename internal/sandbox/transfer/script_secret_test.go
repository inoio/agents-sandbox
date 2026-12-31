package transfer

import (
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"
)

// TestScriptSecretOfShellClassifiesTheFindings pins how the script screen
// classifies a shell script's secret findings: the shapes that keep a script
// out whichever the user says, the unsure finds the question about the script
// decides, and nothing. The cases follow the decision in issue #1424.
func TestScriptSecretOfShellClassifiesTheFindings(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		content    string
		want       ScriptSecret
		wantLeaked bool
	}{
		{
			name:    "the operand of a secret-named ${VAR:+ that runs past its brace is unsure, not refused",
			content: `echo "${TOKEN:+$TOKEN}"; sha256sum README.md`,
			want: ScriptSecret{
				Certainty: SecretUnsure, Line: 1,
				Text: `echo "${TOKEN:+$TOKEN}"; sha256sum README.md`, Variable: "TOKEN",
			},
			wantLeaked: true,
		},
		{
			name:       "a literal that follows a ${…:+ expansion in a secret-named assignment is certain",
			content:    `PASSWORD="${TOKEN:+on}abc123def"`,
			want:       ScriptSecret{Certainty: SecretCertain, Line: 1, Text: "", Variable: ""},
			wantLeaked: true,
		},
		{
			name:       "a literal that follows a ${…:+ expansion anywhere in the value is certain",
			content:    `PASSWORD="$(cat v)${TOKEN:+abc123def456}"`,
			want:       ScriptSecret{Certainty: SecretCertain, Line: 1, Text: "", Variable: ""},
			wantLeaked: true,
		},
		{
			name:       "a literal that follows a ${…:+ expansion the value holds behind a leading space is certain",
			content:    `PASSWORD=" ${TOKEN:+abc123def456}"`,
			want:       ScriptSecret{Certainty: SecretCertain, Line: 1, Text: "", Variable: ""},
			wantLeaked: true,
		},
		{
			name:       "a literal behind a later expansion of a secret-named assignment's value is certain",
			content:    `PASSWORD="${X}${OTHER_TOKEN:+abc123def456}"`,
			want:       ScriptSecret{Certainty: SecretCertain, Line: 1, Text: "", Variable: ""},
			wantLeaked: true,
		},
		{
			name:       "a literal after an expansion of an ordinary name is certain, as today",
			content:    `PASSWORD="x${PATH:+abc123def456}"`,
			want:       ScriptSecret{Certainty: SecretCertain, Line: 1, Text: "", Variable: ""},
			wantLeaked: true,
		},
		{
			name:       "an expansion that names no token keeps a secret-named assignment's fallback nothing",
			content:    `PASSWORD="$(cat v)${PATH:+$(printf 'p')}"`,
			want:       ScriptSecret{Certainty: SecretNothing, Line: 0, Text: "", Variable: ""},
			wantLeaked: false,
		},
		{
			name:       "a literal inside the $(… fallback of a key-like variable is unsure",
			content:    `echo "${API_TOKEN:-$(echo def456ghi789)}"`,
			want:       ScriptSecret{Certainty: SecretUnsure, Line: 1, Text: `echo "${API_TOKEN:-$(echo def456ghi789)}"`, Variable: "API_TOKEN"},
			wantLeaked: false,
		},
		{
			name: "a flag inside a $(… fallback is unsure, never refused",
			// Comment #1614's dropped attempt flagged flags and paths in
			// ordinary commands: inside a fallback they may ask only.
			content:    `${API_TOKEN:-$(curl --tlsv1.2 https://api2.example.com/v2/auth)}`,
			want:       ScriptSecret{Certainty: SecretUnsure, Line: 1, Text: `${API_TOKEN:-$(curl --tlsv1.2 https://api2.example.com/v2/auth)}`, Variable: "API_TOKEN"},
			wantLeaked: false,
		},
		{
			name:       "a path inside a $(… fallback is unsure, never refused",
			content:    `${API_TOKEN:-$(cat secrets-v2/token)}`,
			want:       ScriptSecret{Certainty: SecretUnsure, Line: 1, Text: `${API_TOKEN:-$(cat secrets-v2/token)}`, Variable: "API_TOKEN"},
			wantLeaked: false,
		},
		{
			name:       "an ordinary command outside a fallback holds no finding",
			content:    `curl --tlsv1.2 https://api2.example.com/v2/auth`,
			want:       ScriptSecret{Certainty: SecretNothing, Line: 0, Text: "", Variable: ""},
			wantLeaked: false,
		},
		{
			name:       "an ordinary command that reads a path holds no finding",
			content:    `cat secrets-v2/token`,
			want:       ScriptSecret{Certainty: SecretNothing, Line: 0, Text: "", Variable: ""},
			wantLeaked: false,
		},
		{
			name:       "the fallback of a variable that no secret makes key-like holds no finding",
			content:    `${PATH:-$(cat secrets-v2/token)}`,
			want:       ScriptSecret{Certainty: SecretNothing, Line: 0, Text: "", Variable: ""},
			wantLeaked: false,
		},
		{
			name:       "a number as a fallback of a token count holds no finding",
			content:    `echo "${MAX_TOKENS:-4096}"`,
			want:       ScriptSecret{Certainty: SecretNothing, Line: 0, Text: "", Variable: ""},
			wantLeaked: false,
		},
		{
			name:       "a secret-named assignment of a literal is certain, as today",
			content:    `export API_KEY=abc12def34ghi56jkl`,
			want:       ScriptSecret{Certainty: SecretCertain, Line: 1, Text: "", Variable: ""},
			wantLeaked: true,
		},
		{
			name:       "a quoted literal of a secret-named assignment is certain, as today",
			content:    `password=$'s3cr3tpassw0rd!'`,
			want:       ScriptSecret{Certainty: SecretCertain, Line: 1, Text: "", Variable: ""},
			wantLeaked: true,
		},
		{
			name:       "a literal as the fallback of a key-like variable is certain, as today",
			content:    `echo "${API_TOKEN:-correct-horse-battery-9}"`,
			want:       ScriptSecret{Certainty: SecretCertain, Line: 1, Text: "", Variable: ""},
			wantLeaked: true,
		},
		{
			name:       "a webhook URL is certain, as today",
			content:    `curl -X POST https://hooks.slack.com/services/T00/B00/ZZZZ`,
			want:       ScriptSecret{Certainty: SecretCertain, Line: 1, Text: "", Variable: ""},
			wantLeaked: true,
		},
		{
			name: "a certain finding wins over an unsure one in the same script",
			content: "PASSWORD=\"${TOKEN:+on}abc123def\"\n" +
				`echo "${OTHER_KEY:+$OTHER_KEY}"; sha256sum README.md`,
			want:       ScriptSecret{Certainty: SecretCertain, Line: 1, Text: "", Variable: ""},
			wantLeaked: true,
		},
		{
			name: "an unsure token on a later line names that line",
			content: "#!/bin/sh\n" +
				"set -eu\n" +
				`echo "${CORP_TOKEN:-$(echo def456ghi789)}"`,
			want:       ScriptSecret{Certainty: SecretUnsure, Line: 3, Text: `echo "${CORP_TOKEN:-$(echo def456ghi789)}"`, Variable: "CORP_TOKEN"},
			wantLeaked: false,
		},
		{
			name:       "a literal behind an alternate of an ordinary variable in a secret-named assignment stays certain",
			content:    `PASSWORD="${x:+on}abc123def"`,
			want:       ScriptSecret{Certainty: SecretCertain, Line: 1, Text: "", Variable: ""},
			wantLeaked: true,
		},
		{
			name:       "a secret-named path assignment with an ordinary variable holds no finding",
			content:    `TOKEN_FILE="$HOME/.config/token"`,
			want:       ScriptSecret{Certainty: SecretNothing, Line: 0, Text: "", Variable: ""},
			wantLeaked: false,
		},
		{
			name:       "an alternate of an ordinary variable in a command is not refused",
			content:    `npx eslint ${CI:+--max-warnings=0} .`,
			want:       ScriptSecret{Certainty: SecretNothing, Line: 0, Text: "", Variable: ""},
			wantLeaked: false,
		},
		{
			name:       "a quoted command-substitution fallback of a key-like variable asks",
			content:    `${API_TOKEN:-"$(cat secrets-v2/token)"}`,
			want:       ScriptSecret{Certainty: SecretUnsure, Line: 1, Text: `${API_TOKEN:-"$(cat secrets-v2/token)"}`, Variable: "API_TOKEN"},
			wantLeaked: false,
		},
		{
			name: "a certain find on a later line reports that line over an earlier unsure find",
			content: `echo "${OTHER_TOKEN:+$OTHER_TOKEN}"; sha256sum README.md` + "\n" +
				`export API_KEY=abc12def34ghi56jkl`,
			want:       ScriptSecret{Certainty: SecretCertain, Line: 2, Text: "", Variable: ""},
			wantLeaked: true,
		},
		{
			name:       "a vendor token shape in a command is certain",
			content:    `echo ghp_abcdefghijklmnopqrstuvwxyz0123`,
			want:       ScriptSecret{Certainty: SecretCertain, Line: 1, Text: "", Variable: ""},
			wantLeaked: true,
		},
		{
			name:       "a long word of letters alone as an alternate operand is no token",
			content:    `echo "${API_TOKEN:+abcdefghij}"`,
			want:       ScriptSecret{Certainty: SecretNothing, Line: 0, Text: "", Variable: ""},
			wantLeaked: false,
		},
		{
			name:       "a long word of digits alone as an alternate operand is no token",
			content:    `echo "${API_TOKEN:+12345678}"`,
			want:       ScriptSecret{Certainty: SecretNothing, Line: 0, Text: "", Variable: ""},
			wantLeaked: false,
		},
		{
			name:       "a reference whose name holds a digit as an alternate operand is no token",
			content:    `echo "${API_TOKEN:+$API_TOKEN1}"`,
			want:       ScriptSecret{Certainty: SecretNothing, Line: 0, Text: "", Variable: ""},
			wantLeaked: false,
		},
		{
			name:       "an alternate in a secret-named assignment before a semicolon is certain",
			content:    `export PASSWORD=${X} ${TOKEN:+abc123def456}; echo done`,
			want:       ScriptSecret{Certainty: SecretCertain, Line: 1, Text: "", Variable: ""},
			wantLeaked: true,
		},
		{
			name:       "a token before the cut in an alternate on a later line is certain",
			content:    "export PASSWORD=${X}\necho ${TOKEN:+abc123def456}",
			want:       ScriptSecret{Certainty: SecretCertain, Line: 2, Text: "", Variable: ""},
			wantLeaked: true,
		},
		{
			name:       "a token before the cut in an alternate after a reference-only alternate is certain",
			content:    "echo \"${API_TOKEN:+$API_TOKEN}\"\necho \"${OTHER_TOKEN:+abc123def456}\"",
			want:       ScriptSecret{Certainty: SecretCertain, Line: 2, Text: "", Variable: ""},
			wantLeaked: true,
		},
		{
			name:       "a token before the cut in an alternate of an ordinary variable is certain",
			content:    `echo "${TOKEN:+abcd1234}"`,
			want:       ScriptSecret{Certainty: SecretCertain, Line: 1, Text: "", Variable: ""},
			wantLeaked: true,
		},
		{
			name:       "a token before the cut stays certain when an assignment follows a semicolon",
			content:    `echo "${TOKEN:+abcd1234}"; PASSWORD="x..."`,
			want:       ScriptSecret{Certainty: SecretCertain, Line: 1, Text: "", Variable: ""},
			wantLeaked: true,
		},
		{
			name:       "a token before a backslash continuation stays certain",
			content:    "PASSWORD=\"${TOKEN:+on}abc123def\" \\\nsha256sum README.md",
			want:       ScriptSecret{Certainty: SecretCertain, Line: 1, Text: "", Variable: ""},
			wantLeaked: true,
		},
		{
			name:       "a token only after a pipe is unsure",
			content:    `echo "${TOKEN:+$TOKEN}" | sha256sum`,
			want:       ScriptSecret{Certainty: SecretUnsure, Line: 1, Text: `echo "${TOKEN:+$TOKEN}" | sha256sum`, Variable: "TOKEN"},
			wantLeaked: true,
		},
		{
			name:       "a token only after an ampersand is unsure",
			content:    `echo "${TOKEN:+$TOKEN}" && sha256sum`,
			want:       ScriptSecret{Certainty: SecretUnsure, Line: 1, Text: `echo "${TOKEN:+$TOKEN}" && sha256sum`, Variable: "TOKEN"},
			wantLeaked: true,
		},
		{
			name: "the first unsure find names its line",
			content: `${API_TOKEN:-$(cat secrets-v2/token)}` + "\n" +
				`echo "${TOKEN:+$TOKEN}"; sha256sum README.md`,
			want:       ScriptSecret{Certainty: SecretUnsure, Line: 1, Text: `${API_TOKEN:-$(cat secrets-v2/token)}`, Variable: "API_TOKEN"},
			wantLeaked: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, test.want, ScriptSecretOf([]byte(test.content), true), "content")
			require.Equal(
				t,
				test.wantLeaked,
				ScriptLeaksSecret([]byte(test.content)),
				"the plain screen keeps today's finds",
			)
		})
	}
}

// TestScriptSecretOfShellKeepsAnAfterCutSecretAssignmentCertain pins the cut's
// exception: a token only after the statement cut is still certain when the
// part after the cut assigns to a secret-named variable, plain or behind
// export/local.
func TestScriptSecretOfShellKeepsAnAfterCutSecretAssignmentCertain(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		content string
		want    ScriptSecret
	}{
		{
			name:    "a secret-named assignment after a semicolon keeps an after-cut token certain",
			content: `echo "${TOKEN:+$TOKEN}"; PASSWORD="${X:+abc123def}"`,
			want:    ScriptSecret{Certainty: SecretCertain, Line: 1},
		},
		{
			name:    "a secret-named assignment after a pipe keeps an after-cut token certain",
			content: `echo "${TOKEN:+$TOKEN}" | PASSWORD="${X:+abc123def}"`,
			want:    ScriptSecret{Certainty: SecretCertain, Line: 1},
		},
		{
			name:    "a secret-named assignment after && keeps an after-cut token certain",
			content: `echo "${TOKEN:+$TOKEN}" && PASSWORD="${X:+abc123def}"`,
			want:    ScriptSecret{Certainty: SecretCertain, Line: 1},
		},
		{
			name:    "an export of a secret-named assignment after the cut is certain",
			content: `echo "${TOKEN:+$TOKEN}"; export PASSWORD="${X:+abc123def}"`,
			want:    ScriptSecret{Certainty: SecretCertain, Line: 1},
		},
		{
			name:    "a local secret-named assignment after the cut is certain",
			content: `echo "${TOKEN:+$TOKEN}"; local PASSWORD="${X:+abc123def}"`,
			want:    ScriptSecret{Certainty: SecretCertain, Line: 1},
		},
		{
			name:    "an after-cut token with no secret-named assignment after the cut stays unsure",
			content: `echo "${TOKEN:+$TOKEN}"; OUTPUT="${X:+abc123def}"`,
			want: ScriptSecret{
				Certainty: SecretUnsure, Line: 1,
				Text: `echo "${TOKEN:+$TOKEN}"; OUTPUT="${X:+abc123def}"`, Variable: "TOKEN",
			},
		},
		{
			name:    "a secret-named assignment continued by a backslash stays certain as on main",
			content: "PASSWORD=\\\n\"${X:+abc123def}\"",
			want:    ScriptSecret{Certainty: SecretCertain, Line: 1},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if diff := cmp.Diff(test.want, ScriptSecretOf([]byte(test.content), true)); diff != "" {
				t.Errorf("ScriptSecretOf() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// TestScriptSecretOfCodeAppliesTheCodeRules pins that the code rules find what
// they found yesterday, without an unsure class among them.
func TestScriptSecretOfCodeAppliesTheCodeRules(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		content string
		want    ScriptSecret
	}{
		{
			name:    "a quoted literal under a key that names a secret is certain",
			content: `password="abc12def345ghi"`,
			want:    ScriptSecret{Certainty: SecretCertain, Line: 1, Text: "", Variable: ""},
		},
		{
			name:    "a secret-named key of a name or lookup is no find, as today",
			content: "token = os.environ.get('TOKEN')",
			want:    ScriptSecret{Certainty: SecretNothing, Line: 0, Text: "", Variable: ""},
		},
		{
			name:    "a vendor token shape in a quoted string is certain",
			content: `const value = "ghp_abcdefghijklmnopqrstuvwxyz0123"`,
			want:    ScriptSecret{Certainty: SecretCertain, Line: 1, Text: "", Variable: ""},
		},
		{
			name:    "a quoted literal under a secret name is certain even when it is not token-shaped",
			content: `password="x"`,
			want:    ScriptSecret{Certainty: SecretCertain, Line: 1, Text: "", Variable: ""},
		},
		{
			name:    "a webhook URL is certain",
			content: `curl https://hooks.slack.com/services/T00/B00/ZZZZ`,
			want:    ScriptSecret{Certainty: SecretCertain, Line: 1, Text: "", Variable: ""},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, test.want, ScriptSecretOf([]byte(test.content), false), "content")
			require.Equal(
				t,
				test.want.Certainty == SecretCertain,
				CodeLeaksSecret([]byte(test.content)),
				"the plain screen keeps today's finds",
			)
		})
	}
}

// TestScriptSecretOfShellNamesTheEdgesOfTheUnsureRules pins the boundaries the
// unsure rules read: an operand of references only, a substitution that closes
// over another, one that never closes, and a line that ends before the file.
func TestScriptSecretOfShellNamesTheEdgesOfTheUnsureRules(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		content string
		want    ScriptSecret
	}{
		{
			name:    "a reference-only operand names no token",
			content: `echo "${API_TOKEN:+$API_TOKEN}"`,
			want:    ScriptSecret{Certainty: SecretNothing, Line: 0, Text: "", Variable: ""},
		},
		{
			name:    "a substitution closed over another names the token inside both",
			content: `${CORP_TOKEN:-$(cat $(dirname secrets-v2/token))}`,
			want:    ScriptSecret{Certainty: SecretUnsure, Line: 1, Text: `${CORP_TOKEN:-$(cat $(dirname secrets-v2/token))}`, Variable: "CORP_TOKEN"},
		},
		{
			name:    "a substitution that never closes still asks without reading the body",
			content: `echo ${CORP_TOKEN:-$(cat secrets-v2/token`,
			want:    ScriptSecret{Certainty: SecretUnsure, Line: 1, Text: `echo ${CORP_TOKEN:-$(cat secrets-v2/token`, Variable: "CORP_TOKEN"},
		},
		{
			name:    "a substitution split over lines names the line it starts on",
			content: "#!/bin/sh\n${API_TOKEN:-\n$(cat secrets-v2/token)}\n",
			want:    ScriptSecret{Certainty: SecretUnsure, Line: 2, Text: "${API_TOKEN:-", Variable: "API_TOKEN"},
		},
		{
			name: "an unsure find on a line that ends before the file ends",
			content: "#!/bin/sh\n" +
				`echo "${CORP_TOKEN:+$CORP_TOKEN}"; sha256sum README.md` + "\n" +
				"echo done\n",
			want: ScriptSecret{
				Certainty: SecretUnsure, Line: 2,
				Text:     `echo "${CORP_TOKEN:+$CORP_TOKEN}"; sha256sum README.md`,
				Variable: "CORP_TOKEN",
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, test.want, ScriptSecretOf([]byte(test.content), true), "content")
		})
	}
}

// TestScriptSecretOfPinsTheLineOrderingAndCutEdges pins the remaining edges:
// a code find on a later line, a find joined over a continuation, a token
// right after the statement cut, and which find wins between an alternate and
// a fallback on the same line.
func TestScriptSecretOfPinsTheLineOrderingAndCutEdges(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		content string
		shell   bool
		want    ScriptSecret
	}{
		{
			name:    "a code find on a later line names that line",
			content: "const value = 1\npassword: \"x\"",
			shell:   false,
			want:    ScriptSecret{Certainty: SecretCertain, Line: 2},
		},
		{
			name:    "a find joined over a continuation names no line when no single line matches",
			content: "curl --access-token \\\nabc123def",
			shell:   true,
			want:    ScriptSecret{Certainty: SecretCertain, Line: 0},
		},
		{
			name:    "a token right after the cut is after it and unsure",
			content: `echo "${TOKEN:+;abc123def}"`,
			shell:   true,
			want: ScriptSecret{
				Certainty: SecretUnsure, Line: 1,
				Text: `echo "${TOKEN:+;abc123def}"`, Variable: "TOKEN",
			},
		},
		{
			name:    "an earlier alternate keeps the variable over a later fallback on its line",
			content: `echo "${TOKEN:+$TOKEN}" | sha256sum ${API_TOKEN:-$(cat secrets-v2/token)}`,
			shell:   true,
			want: ScriptSecret{
				Certainty: SecretUnsure, Line: 1,
				Text: `echo "${TOKEN:+$TOKEN}" | sha256sum ${API_TOKEN:-$(cat secrets-v2/token)}`, Variable: "TOKEN",
			},
		},
		{
			name:    "a fallback right before an alternate names its variable",
			content: `${API_KEY:-$(${TOKEN:+$TOKEN};sha256sum)}`,
			shell:   true,
			want: ScriptSecret{
				Certainty: SecretUnsure, Line: 1,
				Text: `${API_KEY:-$(${TOKEN:+$TOKEN};sha256sum)}`, Variable: "API_KEY",
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if diff := cmp.Diff(test.want, ScriptSecretOf([]byte(test.content), test.shell)); diff != "" {
				t.Errorf("ScriptSecretOf() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestScriptSecretOfShellSaysTheLineTheUnsureFindIsOn(t *testing.T) {
	t.Parallel()

	secret := ScriptSecretOf([]byte("#!/bin/sh\necho \"${API_KEY:-$(echo abc123def456)}\"\necho done\n"), true)

	require.Equal(t, ScriptSecret{
		Certainty: SecretUnsure, Line: 2, Text: `echo "${API_KEY:-$(echo abc123def456)}"`, Variable: "API_KEY",
	}, secret)
}
