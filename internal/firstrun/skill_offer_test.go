package firstrun

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFileLeaksSecretAppliesTheRulesOfTheFileType(t *testing.T) {
	const lookup = "api_key = os.environ[\"API_KEY\"]\n"
	const quoted = "password = \"hunter2\"\n"
	const webhook = "curl https://hooks.slack.com/services/T0/B0/abcdefghijk\n"
	for name, test := range map[string]struct {
		file, content string
		want          bool
	}{
		"a lookup in python":           {"run.py", lookup, false},
		"a lookup in upper-case":       {"RUN.PY", lookup, false},
		"a literal in python":          {"run.py", quoted, true},
		"a literal in a settings file": {"settings.toml", quoted, true},
		"a webhook in a shell script":  {"run.sh", webhook, true},
		"an expansion's secret":        {"run.sh", "${TOKEN:-abcdefgh12345678}\n", true},
		// A fallback of a key-like variable that is a command is unsure only
		// where a question can be asked: skills screen the plain way.
		"a fallback command of a key-like variable": {"run.sh", "${API_TOKEN:-$(cat secrets-v2/token)}\n", false},
		"a plain shell script":                      {"run.sh", "#!/bin/sh\nTOKEN=\"$1\"\n", false},
		"prose about a password":                    {"SKILL.md", quoted, false},
		"a literal in Markdown":                     {"SKILL.md", "TOKEN=deadbeef1234\n", true},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, test.want, fileLeaksSecret(test.file, []byte(test.content)))
		})
	}
}
