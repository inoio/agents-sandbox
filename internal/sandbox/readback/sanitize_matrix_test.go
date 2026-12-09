package readback

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

// The matrix holds one opaque, shape-free credential value so a refusal can only
// come from the key class or the context, never from the value's own shape. A
// count-named setting holds its count instead, and the placeholder is each
// cell's positive control: the identical document with a reference passes.
const (
	matrixOpaqueCredential = "opaque-value"
	matrixCountValue       = "31999"
	matrixPlaceholder      = "${OPENAI_API_KEY}"
)

type matrixFormat struct {
	name    string
	path    string
	comment bool
}

var matrixFormats = []matrixFormat{
	{name: "json", path: "config.json"},
	{name: "jsonc", path: "opencode.jsonc", comment: true},
	{name: "yaml", path: "config.yaml"},
	{name: "toml", path: "config.toml"},
}

type matrixContext struct {
	name string
}

var matrixContexts = []matrixContext{
	{name: "top-level scalar"},
	{name: "nested table"},
	{name: "env/headers table"},
	{name: "{name,value} pair"},
	{name: "args list"},
	{name: "command string"},
}

type matrixKeyClass struct {
	name       string
	value      string
	settingKey string
	tomlKey    string
	envKey     string
	flag       string
}

var matrixKeyClasses = []matrixKeyClass{
	{
		name:       "secret-named",
		value:      matrixOpaqueCredential,
		settingKey: "apiKey",
		tomlKey:    "api_key",
		envKey:     "OPENAI_API_KEY",
		flag:       "--api-key",
	},
	{
		name:       "count-named",
		value:      matrixCountValue,
		settingKey: "maxTokens",
		tomlKey:    "max_tokens",
		envKey:     "MAX_TOKENS",
		flag:       "--max-tokens",
	},
	{
		name:       "non-secret",
		value:      matrixOpaqueCredential,
		settingKey: "model",
		tomlKey:    "model",
		envKey:     "SERVICE_URL",
		flag:       "--model",
	},
}

// TestSanitizeConfigMatrix pins the guard across every representation an agent
// config uses: the four formats, six value contexts, and three key classes. A
// secret-named key refuses in every context; a count-named key refuses where the
// representation cannot tell a count from a credential; a non-secret key passes.
// Every cell also runs its positive control, the same document with the value
// replaced by a placeholder, which must pass.
func TestSanitizeConfigMatrix(t *testing.T) {
	rows := 0
	for _, format := range matrixFormats {
		for _, context := range matrixContexts {
			for _, class := range matrixKeyClasses {
				rows++
				name := format.name + "/" + context.name + "/" + class.name
				t.Run(name, func(t *testing.T) {
					content := renderMatrixCell(t, format, context.name, class, class.value)
					_, ok := SanitizeConfig([]byte(content), SanitizeParams{
						Path:                       format.path,
						RefuseUndeclaredSecretKeys: true,
					})
					require.Equalf(t, matrixCellAccepts(context.name, class), ok,
						"content: %s", content)

					control := renderMatrixCell(t, format, context.name, class, matrixPlaceholder)
					_, controlOK := SanitizeConfig([]byte(control), SanitizeParams{
						Path:                       format.path,
						RefuseUndeclaredSecretKeys: true,
					})
					require.Truef(t, controlOK, "positive control refused: %s", control)
				})
			}
		}
	}
	require.Equal(t, len(matrixFormats)*len(matrixContexts)*len(matrixKeyClasses), rows)
}

// matrixCellAccepts reports a cell's expected outcome. Only a secret-named key
// is refused everywhere; a count-named key is accepted where a count can be
// distinguished, and a bare flag value is always a literal, so the arguments and
// command-string forms refuse a count-named key too.
func matrixCellAccepts(contextName string, class matrixKeyClass) bool {
	switch class.name {
	case "secret-named":
		return false
	case "count-named":
		return contextName != "args list" && contextName != "command string"
	default:
		return true
	}
}

func renderMatrixCell(
	t *testing.T,
	format matrixFormat,
	contextName string,
	class matrixKeyClass,
	value string,
) string {
	t.Helper()
	quoted := `"` + value + `"`
	switch format.name {
	case "json", "jsonc":
		body := renderJSONMatrixCell(t, contextName, class, quoted)
		if format.comment {
			return "// managed by the launcher\n" + body
		}
		return body
	case "yaml":
		return renderYAMLMatrixCell(t, contextName, class, quoted)
	case "toml":
		return renderTOMLMatrixCell(t, contextName, class, quoted)
	default:
		t.Fatalf("unknown matrix format %q", format.name)
		return ""
	}
}

func renderJSONMatrixCell(t *testing.T, contextName string, class matrixKeyClass, quoted string) string {
	t.Helper()
	switch contextName {
	case "top-level scalar":
		return fmt.Sprintf(`{"%s":%s}`, class.settingKey, quoted)
	case "nested table":
		return fmt.Sprintf(`{"server":{"%s":%s}}`, class.settingKey, quoted)
	case "env/headers table":
		return fmt.Sprintf(`{"env":{"%s":%s}}`, class.envKey, quoted)
	case "{name,value} pair":
		return fmt.Sprintf(`{"pair":{"name":"%s","value":%s}}`, class.envKey, quoted)
	case "args list":
		return fmt.Sprintf(`{"args":["%s",%s]}`, class.flag, quoted)
	case "command string":
		return fmt.Sprintf(`{"command":"run %s %s"}`, class.flag, quoted[1:len(quoted)-1])
	default:
		t.Fatalf("unknown matrix context %q", contextName)
		return ""
	}
}

func renderYAMLMatrixCell(t *testing.T, contextName string, class matrixKeyClass, quoted string) string {
	t.Helper()
	switch contextName {
	case "top-level scalar":
		return fmt.Sprintf("%s: %s\n", class.settingKey, quoted)
	case "nested table":
		return fmt.Sprintf("server:\n  %s: %s\n", class.settingKey, quoted)
	case "env/headers table":
		return fmt.Sprintf("env:\n  %s: %s\n", class.envKey, quoted)
	case "{name,value} pair":
		return fmt.Sprintf("pair:\n  name: %s\n  value: %s\n", class.envKey, quoted)
	case "args list":
		return fmt.Sprintf("args:\n  - \"%s\"\n  - %s\n", class.flag, quoted)
	case "command string":
		return fmt.Sprintf("command: \"run %s %s\"\n", class.flag, quoted[1:len(quoted)-1])
	default:
		t.Fatalf("unknown matrix context %q", contextName)
		return ""
	}
}

func renderTOMLMatrixCell(t *testing.T, contextName string, class matrixKeyClass, quoted string) string {
	t.Helper()
	switch contextName {
	case "top-level scalar":
		return fmt.Sprintf("%s = %s\n", class.tomlKey, quoted)
	case "nested table":
		return fmt.Sprintf("[server]\n%s = %s\n", class.tomlKey, quoted)
	case "env/headers table":
		return fmt.Sprintf("[env]\n%s = %s\n", class.envKey, quoted)
	case "{name,value} pair":
		return fmt.Sprintf("[pair]\nname = \"%s\"\nvalue = %s\n", class.envKey, quoted)
	case "args list":
		return fmt.Sprintf("args = [\"%s\", %s]\n", class.flag, quoted)
	case "command string":
		return fmt.Sprintf("command = \"run %s %s\"\n", class.flag, quoted[1:len(quoted)-1])
	default:
		t.Fatalf("unknown matrix context %q", contextName)
		return ""
	}
}
