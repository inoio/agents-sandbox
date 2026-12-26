package transfer

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReferencedVariablesNamesEveryReferenceForm(t *testing.T) {
	t.Parallel()
	for path, test := range map[string]struct {
		content string
		names   []string
	}{
		"settings.json": {
			content: `{"env":{"A":"${B_URL:-x}","C":"x ${D} ${A_KEY} ${D}"},"model":"{env:E}",` +
				`"hooks":{"Stop":"${SHELL_ONLY}"},"deep":[{"url":"${F}"}]}`,
			names: []string{"A_KEY", "B_URL", "D", "E", "F"},
		},
		"opencode.json": {
			content: `{"provider":{"p":{"env":["KEY_ONE","KEY_TWO",1]}},"command":["NOT_ONE"]}`,
			names:   []string{"KEY_ONE", "KEY_TWO"},
		},
		"config.toml": {
			content: "[mcp_servers.a]\nbearer_token_env_var = \"BEARER\"\nenv_http_headers = { X = \"HEADER\" }\n" +
				"http_headers = { X = \"NOT_A_NAME\" }\n",
			names: []string{"BEARER", "HEADER"},
		},
		"broken.json": {content: `{"a":"${KEPT}",`, names: []string{"KEPT"}},
		"bom.json":    {content: "\ufeff" + `{"env":["MARKED"]}`, names: []string{"MARKED"}},
	} {
		require.Equal(t, test.names, ReferencedVariables(path, []byte(test.content)), path)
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
