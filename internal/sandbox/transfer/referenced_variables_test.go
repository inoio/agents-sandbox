package transfer

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestReferencedVariablesNamesEveryReferenceForm pins the reference forms the
// screen names, per harness grammar: the closed forms everywhere, pi's own
// bare interpolation only in pi's provider files, and no bare pass anywhere
// else.
func TestReferencedVariablesNamesEveryReferenceForm(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		path    string
		content string
		names   []string
	}{
		"claude's closed forms": {
			path: "settings.json",
			content: `{"env":{"A":"${B_URL:-x}","C":"x ${D} ${A_KEY} ${D}"},"model":"{env:E}",` +
				`"hooks":{"Stop":"${SHELL_ONLY}"},"deep":[{"url":"${F}"}]}`,
			names: []string{"A_KEY", "B_URL", "D", "E", "F"},
		},
		"opencode's provider env list": {
			path:    "opencode.json",
			content: `{"provider":{"p":{"env":["KEY_ONE","KEY_TWO",1]}},"command":["NOT_ONE"]}`,
			names:   []string{"KEY_ONE", "KEY_TWO"},
		},
		"codex's env key and header names": {
			path: "config.toml",
			content: "[mcp_servers.a]\nbearer_token_env_var = \"BEARER\"\nenv_http_headers = { X = \"HEADER\" }\n" +
				"http_headers = { X = \"NOT_A_NAME\" }\n",
			names: []string{"BEARER", "HEADER"},
		},
		"a file that does not decode yields the references of its text": {
			path:    "broken.json",
			content: `{"a":"${KEPT}",`,
			names:   []string{"KEPT"},
		},
		"a marked file skips its byte order mark": {
			path:    "bom.json",
			content: "\ufeff" + `{"env":["MARKED"]}`,
			names:   []string{"MARKED"},
		},
		"pi's bare interpolation in its provider file": {
			path: ".pi/agent/models.json",
			content: `{"providers":{"acme":{"baseUrl":"https://llm.example.net/v1","apiKey":"$ACME_KEY",` +
				`"headers":{"Authorization":"Bearer ${BARE}"},"composed":"$$STAYED"}}}`,
			names: []string{"ACME_KEY", "BARE"},
		},
		"pi's bare interpolation in its mcp file": {
			path: ".pi/agent/mcp.json",
			content: `{"mcpServers":{"docs":{"url":"https://mcp.example.net/mcp",` +
				`"headers":{"Authorization":"Bearer $MCP_TOKEN"}}}}`,
			names: []string{"MCP_TOKEN"},
		},
		"pi's bare interpolation in its own model list": {
			path: ".pi/agent/models.json",
			content: `{"providers":{"acme":{"models":[{"id":"m",` +
				`"input":["$MODAL_ONE"]}]}}}`,
			names: []string{"MODAL_ONE"},
		},
		"a pi file that does not decode yields the references of its text": {
			path:    ".pi/agent/models.json",
			content: `{"providers":{"acme":{"apiKey":"$ACME_KEY",`,
			names:   []string{"ACME_KEY"},
		},
		"pi's escapes stay literal text": {
			path:    ".pi/agent/models.json",
			content: `{"providers":{"acme":{"apiKey":"$$ACME_KEY $!NO"}}}`,
			names:   nil,
		},
		"pi's settings file names no bare interpolation": {
			path:    ".pi/agent/settings.json",
			content: `{"theme":"$UNRELATED","quietStartup":true}`,
			names:   nil,
		},
		"an opencode provider file names no bare interpolation": {
			path:    "opencode.json",
			content: `{"provider":{"corp":{"apiKey":"$CORP_KEY"}}}`,
			names:   nil,
		},
		"a claude settings file names no bare interpolation": {
			path:    "settings.json",
			content: `{"env":{"ANTHROPIC_AUTH_TOKEN":"$CORP_TOKEN"}}`,
			names:   nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, test.names, ReferencedVariables(test.path, []byte(test.content)), test.path)
		})
	}
}

// The names are variable names, sorted, each once, and hold no variable the
// sandbox owns: its host value would withhold every file that merely spells it.
func TestReferencedVariablesNamesEveryEnvKeyOnce(t *testing.T) {
	t.Parallel()
	var config strings.Builder
	for index, name := range []string{"F_KEY", "B_KEY", "E_KEY", "A_KEY", "D_KEY", "C_KEY", "A_KEY", "NODE_OPTIONS", "node_options", "b", "9b", "a-b"} {
		fmt.Fprintf(&config, "[model_providers.p%d]\nenv_key = %q\n", index, name)
	}
	config.WriteString("[model_providers.q]\nenv_key = 1\n")

	require.Equal(t, []string{"A_KEY", "B_KEY", "C_KEY", "D_KEY", "E_KEY", "F_KEY", "b"},
		ReferencedVariables("config.toml", []byte(config.String())))
	require.Empty(t, ReferencedVariables("config.toml", []byte("model_providers = 1")))
	require.Empty(t, ReferencedVariables("config.toml", []byte("[")))
}

// Pi's bare and closed spellings of one variable name it once: the screen
// stays sorted and unique across the forms its files mix.
func TestReferencedVariablesNamesOnePiVariableOnceAcrossItsSpellings(t *testing.T) {
	t.Parallel()
	content := `{"providers":{"a":{"apiKey":"$SHARED_KEY"},"b":{"apiKey":"${SHARED_KEY}"},` +
		`"c":{"apiKey":"$SHARED_KEY"}}}`

	require.Equal(t, []string{"SHARED_KEY"},
		ReferencedVariables(".pi/agent/models.json", []byte(content)))
}
