package readback

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
)

// matrixTransferPolicy authorizes every decoded path. The matrix varies the
// content's shape, format, and line breaks, not the authorization, so a refusal
// can only come from the parser or the shape rules.
type matrixTransferPolicy struct{}

func (matrixTransferPolicy) Name() string              { return "matrix" }
func (matrixTransferPolicy) Revision() string          { return "matrix/2026-12-13" }
func (matrixTransferPolicy) FileSupported(string) bool { return true }

func (matrixTransferPolicy) DecidesContainer(
	[]string, *configdecode.TransferValue, *PolicyContext,
) Decision {
	return Decision{Disposition: Allow, Reason: ""}
}

func (matrixTransferPolicy) Decides(
	[]string, *configdecode.TransferValue, *PolicyContext,
) Decision {
	return Decision{Disposition: Allow, Reason: ""}
}

func (matrixTransferPolicy) Compare([]string) CompareMode { return CompareNone }

func (matrixTransferPolicy) Consent([]string, *configdecode.TransferValue) (Consent, bool) {
	return Consent{}, false
}

func (matrixTransferPolicy) SpellingPairs() [][2]string { return nil }

func (matrixTransferPolicy) StaticSegment([]string) bool { return true }

// matrixFormat is one supported file format and the path that selects it.
type matrixFormat struct {
	name string
	path string
	json bool
}

var matrixFormats = []matrixFormat{
	{name: "json", path: "matrix.json", json: true},
	{name: "jsonc", path: "matrix.jsonc", json: true},
	{name: "yaml", path: "matrix.yaml", json: false},
	{name: "toml", path: "matrix.toml", json: false},
}

// matrixLineBreak is one line terminator the matrix joins its lines with.
type matrixLineBreak struct {
	name string
	text string
	// jsonValid reports whether the JSON family accepts the break as
	// inter-token whitespace. NEL, LS, and PS are YAML breaks only.
	jsonValid bool
}

var matrixLineBreaks = []matrixLineBreak{
	{name: "lf", text: "\n", jsonValid: true},
	{name: "cr", text: "\r", jsonValid: true},
	{name: "crlf", text: "\r\n", jsonValid: true},
	{name: "nel", text: "\u0085", jsonValid: false},
	{name: "ls", text: "\u2028", jsonValid: false},
	{name: "ps", text: "\u2029", jsonValid: false},
}

// matrixValueClass is one value shape. json/yaml/toml are its literal at a value
// position; text is its form inside a command string.
type matrixValueClass struct {
	name string
	json string
	yaml string
	toml string
	text string
	// stringValue marks the literal the parsers decode as a string in a JSON
	// document, which is where the env-table name rule applies.
	stringValue bool
	// nativeTimestamp marks the YAML literal that resolves to a !!timestamp,
	// which the strict transfer tree cannot represent.
	nativeTimestamp bool
}

var matrixValueClasses = []matrixValueClass{
	{name: "native-number", json: "31999", yaml: "31999", toml: "31999", text: "31999"},
	{
		name: "timestamp", json: `"2021-01-01"`, yaml: "2021-01-01", toml: "2021-01-01",
		text: "2021-01-01", stringValue: true, nativeTimestamp: true,
	},
	{name: "bool", json: "true", yaml: "true", toml: "true", text: "true"},
	{name: "null", json: "null", yaml: "null", toml: "null", text: "null"},
	{
		name: "list", json: `["opaque-value"]`, yaml: `["opaque-value"]`,
		toml: `["opaque-value"]`, text: "opaque-value",
	},
	{
		name: "map", json: `{"setting":"opaque-value"}`, yaml: `{"setting": "opaque-value"}`,
		toml: `{setting = "opaque-value"}`, text: "opaque-value",
	},
	{
		name: "reference", json: `"${OPENAI_API_KEY}"`, yaml: `"${OPENAI_API_KEY}"`,
		toml: `"${OPENAI_API_KEY}"`, text: "${OPENAI_API_KEY}", stringValue: true,
	},
	{
		name: "filesystem-path", json: `"/home/dev/.ssh/id_ed25519"`,
		yaml: `"/home/dev/.ssh/id_ed25519"`, toml: `"/home/dev/.ssh/id_ed25519"`,
		text: "/home/dev/.ssh/id_ed25519", stringValue: true,
	},
	{
		name: "vendor-token", json: `"sk-live-abc123def456"`,
		yaml: `"sk-live-abc123def456"`, toml: `"sk-live-abc123def456"`,
		text: "sk-live-abc123def456", stringValue: true,
	},
	{
		name: "bare-upper-case", json: `"OPAQUEVALUE"`, yaml: `"OPAQUEVALUE"`,
		toml: `"OPAQUEVALUE"`, text: "OPAQUEVALUE", stringValue: true,
	},
}

// matrixKeyClass is one key spelling and its context-specific forms. secretShaped
// is what the shape rules make of the spelling: a TOKENS-style suffix reads as a
// credential, while a count key named for a size does not. safeEnvName marks an
// env spelling the shape rules know to carry configuration; a non-secret name
// they do not know is still not configuration in an env table.
type matrixKeyClass struct {
	name         string
	secretShaped bool
	safeEnvName  bool
	settingKey   string
	envKey       string
	flag         string
	tomlKey      string
}

var matrixKeyClasses = []matrixKeyClass{
	{
		name: "secret-named", secretShaped: true,
		settingKey: "apiKey", envKey: "OPENAI_API_KEY", flag: "--api-key", tomlKey: "api_key",
	},
	{
		name: "count-named", settingKey: "maxSize", envKey: "MAX_SIZE",
		flag: "--max-size", tomlKey: "max_size",
	},
	{
		name: "non-secret", safeEnvName: true,
		settingKey: "model", envKey: "SERVICE_URL", flag: "--model", tomlKey: "model",
	},
}

// matrixContext is one way a config file carries a key and value.
type matrixContext struct {
	name string
}

var matrixContexts = []matrixContext{
	{name: "top-level-scalar"},
	{name: "nested-table"},
	{name: "env-table"},
	{name: "name-value-pair"},
	{name: "name-value-pair-list"},
	{name: "args-list"},
	{name: "command-string"},
}

// matrixCell is one generated document and the outcome it must produce.
type matrixCell struct {
	format        matrixFormat
	lineBreak     matrixLineBreak
	context       matrixContext
	keyClass      matrixKeyClass
	valueClass    matrixValueClass
	content       string
	control       string
	wantReason    TransferRefusalReason // "" accepts
	controlReason TransferRefusalReason // "" accepts the benign control
}

var errMatrixUnknownFormat = fmt.Errorf("unknown matrix format")

// matrixContent renders one cell's document with LF line breaks, then joins its
// lines with the cell's break. A pad member gives every document a second line,
// so the break dimension reaches the parser in every context.
func matrixContent(
	format matrixFormat,
	context matrixContext,
	keyClass matrixKeyClass,
	value matrixValueClass,
) (string, error) {
	if format.name == "toml" {
		return matrixTOMLContent(context, keyClass, value), nil
	}
	var lines []string
	if format.json {
		switch context.name {
		case "top-level-scalar":
			lines = []string{
				fmt.Sprintf(`{"%s":%s,`, keyClass.settingKey, value.json),
				`"pad":true}`,
			}
		case "nested-table":
			lines = []string{
				fmt.Sprintf(`{"server":{"%s":%s},`, keyClass.settingKey, value.json),
				`"pad":true}`,
			}
		case "env-table":
			lines = []string{
				fmt.Sprintf(`{"env":{"%s":%s},`, keyClass.envKey, value.json),
				`"pad":true}`,
			}
		case "name-value-pair":
			lines = []string{
				fmt.Sprintf(`{"pair":{"name":"%s","value":%s},`, keyClass.envKey, value.json),
				`"pad":true}`,
			}
		case "name-value-pair-list":
			// The list form carries the same pair objects inside an array,
			// where no pair rule may be skipped because the container is not
			// itself a table.
			lines = []string{
				fmt.Sprintf(`{"vars":[{"name":"%s","value":%s}],`, keyClass.envKey, value.json),
				`"pad":true}`,
			}
		case "args-list":
			lines = []string{
				fmt.Sprintf(`{"args":["%s",%s],`, keyClass.flag, value.json),
				`"pad":true}`,
			}
		case "command-string":
			command := fmt.Sprintf("run %s %s", keyClass.flag, value.text)
			lines = []string{
				fmt.Sprintf(`{"command":%q,`, command),
				`"pad":true}`,
			}
		default:
			return "", errMatrixUnknownFormat
		}
		body := strings.Join(lines, "\n")
		if format.name == "jsonc" {
			return "// managed by the launcher\n" + body, nil
		}
		return body, nil
	}
	switch context.name {
	case "top-level-scalar":
		lines = []string{fmt.Sprintf("%s: %s", keyClass.settingKey, value.yaml), "pad: true"}
	case "nested-table":
		lines = []string{"server:", fmt.Sprintf("  %s: %s", keyClass.settingKey, value.yaml), "pad: true"}
	case "env-table":
		lines = []string{"env:", fmt.Sprintf("  %s: %s", keyClass.envKey, value.yaml), "pad: true"}
	case "name-value-pair":
		lines = []string{
			"pair:",
			fmt.Sprintf("  name: %s", keyClass.envKey),
			fmt.Sprintf("  value: %s", value.yaml),
			"pad: true",
		}
	case "name-value-pair-list":
		lines = []string{
			"vars:",
			fmt.Sprintf("  - name: %s", keyClass.envKey),
			fmt.Sprintf("    value: %s", value.yaml),
			"pad: true",
		}
	case "args-list":
		lines = []string{
			"args:",
			fmt.Sprintf("  - %q", keyClass.flag),
			fmt.Sprintf("  - %s", value.yaml),
			"pad: true",
		}
	case "command-string":
		command := fmt.Sprintf("run %s %s", keyClass.flag, value.text)
		lines = []string{fmt.Sprintf("command: %q", command), "pad: true"}
	default:
		return "", errMatrixUnknownFormat
	}
	return strings.Join(lines, "\n"), nil
}

// matrixTOMLContent renders the same contexts in TOML syntax. The format refuses
// before a walk, so the body only has to be recognizable TOML.
func matrixTOMLContent(context matrixContext, keyClass matrixKeyClass, value matrixValueClass) string {
	switch context.name {
	case "top-level-scalar":
		return fmt.Sprintf("%s = %s\n", keyClass.tomlKey, value.toml)
	case "nested-table":
		return fmt.Sprintf("[server]\n%s = %s\n", keyClass.tomlKey, value.toml)
	case "env-table":
		return fmt.Sprintf("[env]\n%s = %s\n", keyClass.envKey, value.toml)
	case "name-value-pair":
		return fmt.Sprintf("[pair]\nname = %q\nvalue = %s\n", keyClass.envKey, value.toml)
	case "name-value-pair-list":
		return fmt.Sprintf("[[vars]]\nname = %q\nvalue = %s\n", keyClass.envKey, value.toml)
	case "args-list":
		return fmt.Sprintf("args = [%q, %s]\n", keyClass.flag, value.toml)
	default:
		return fmt.Sprintf("command = %q\n", fmt.Sprintf("run %s %s", keyClass.flag, value.text))
	}
}

// matrixExpectedReason is the fail-closed outcome the strict boundary documents
// for one cell. "" means the document is authorized and encodes.
func matrixExpectedReason(
	format matrixFormat, lineBreak matrixLineBreak, context matrixContext,
	keyClass matrixKeyClass, value matrixValueClass,
) TransferRefusalReason {
	if format.name == "toml" {
		return ReasonUnsupportedFormat
	}
	if format.json && !lineBreak.jsonValid {
		return ReasonInvalidSyntax
	}
	// hujson ends a line comment at LF, not CR, so a CR-joined JSONC document
	// is one comment and never parses.
	if format.name == "jsonc" && lineBreak.name == "cr" {
		return ReasonInvalidSyntax
	}
	// A native YAML timestamp is not representable in the strict transfer tree.
	// A command string carries the value as text, so it does not apply there.
	if !format.json && value.nativeTimestamp && context.name != "command-string" {
		return ReasonAmbiguousDocument
	}
	switch context.name {
	case "top-level-scalar", "nested-table":
		return matrixSettingReason(keyClass, value)
	case "env-table":
		return matrixEnvTableReason(keyClass, value)
	case "name-value-pair", "name-value-pair-list":
		return matrixNameValueReason(keyClass, value)
	case "args-list":
		return matrixArgumentReason(keyClass, value)
	case "command-string":
		return matrixCommandReason(keyClass, value)
	}
	return ReasonUnsupportedPath
}

// matrixSettingReason judges a plain setting key. A secret-shaped key refuses
// before its value is read; a non-secret key accepts a value that defeats the
// value-shape rules.
func matrixSettingReason(keyClass matrixKeyClass, value matrixValueClass) TransferRefusalReason {
	if keyClass.secretShaped {
		return ReasonExcludedPath
	}
	switch value.name {
	case "reference":
		return ReasonUnauthorizedReference
	case "vendor-token":
		return ReasonExcludedPath
	}
	return ""
}

// matrixEnvTableReason judges an env-table entry by the table's own rule: a
// secret-shaped name refuses before its value; an unknown non-secret name holds
// no configuration strings; a non-string value is judged on its raw form.
func matrixEnvTableReason(keyClass matrixKeyClass, value matrixValueClass) TransferRefusalReason {
	if keyClass.secretShaped {
		return ReasonExcludedPath
	}
	if value.stringValue {
		return matrixEnvEntryReason(keyClass, value)
	}
	switch value.name {
	case "native-number", "list", "map":
		return ReasonExcludedPath
	}
	return ""
}

// matrixEnvEntryReason judges a string env entry by the env-table rule: a
// reference, a path, an empty or placeholder-cleared value, or a value under a
// name the rules know to carry configuration.
func matrixEnvEntryReason(keyClass matrixKeyClass, value matrixValueClass) TransferRefusalReason {
	switch value.name {
	case "reference":
		return ReasonUnauthorizedReference
	case "filesystem-path":
		return ""
	case "vendor-token":
		return ReasonExcludedPath
	}
	if keyClass.safeEnvName {
		return ""
	}
	return ReasonExcludedPath
}

// matrixNameValueReason judges the {name,value} list form by the env-table rule
// on its container. A string value is judged by the env-table's name rule, and
// a non-string value on its raw form.
func matrixNameValueReason(keyClass matrixKeyClass, value matrixValueClass) TransferRefusalReason {
	if keyClass.secretShaped {
		switch value.name {
		case "bool", "null", "filesystem-path":
			return ""
		case "reference":
			return ReasonUnauthorizedReference
		}
		return ReasonExcludedPath
	}
	if value.stringValue {
		return matrixEnvEntryReason(keyClass, value)
	}
	switch value.name {
	case "list", "map":
		return ReasonExcludedPath
	case "reference":
		return ReasonUnauthorizedReference
	}
	return ""
}

// matrixArgumentReason judges an args list. A secret-named flag makes its value a
// literal; a path names where a credential lives, so it is not one.
func matrixArgumentReason(keyClass matrixKeyClass, value matrixValueClass) TransferRefusalReason {
	switch value.name {
	case "reference":
		return ReasonUnauthorizedReference
	case "filesystem-path":
		return ""
	}
	if keyClass.secretShaped {
		if value.name == "bool" || value.name == "null" {
			return ""
		}
		return ReasonExcludedPath
	}
	if value.name == "vendor-token" {
		return ReasonExcludedPath
	}
	return ""
}

// matrixCommandReason judges a command string. Every value class is embedded as
// text, so it is a literal unless it is an explicit path or reference.
func matrixCommandReason(keyClass matrixKeyClass, value matrixValueClass) TransferRefusalReason {
	switch value.name {
	case "reference":
		return ReasonUnauthorizedReference
	case "filesystem-path":
		// A path names where a credential lives. The command scanner's flag
		// pattern still matches a secret-named flag before a path, so only that
		// key class keeps refusing.
		if keyClass.secretShaped {
			return ReasonExcludedPath
		}
		return ""
	}
	if keyClass.secretShaped {
		return ReasonExcludedPath
	}
	if value.name == "vendor-token" {
		return ReasonExcludedPath
	}
	return ""
}

// buildMatrixCells generates the full cross product of the five AC1 dimensions.
func buildMatrixCells(t *testing.T) []matrixCell {
	t.Helper()
	var cells []matrixCell
	for _, format := range matrixFormats {
		for _, lineBreak := range matrixLineBreaks {
			for _, context := range matrixContexts {
				for _, keyClass := range matrixKeyClasses {
					for _, valueClass := range matrixValueClasses {
						content, err := matrixContent(format, context, keyClass, valueClass)
						require.NoError(t, err)
						control, err := matrixContent(format, context, matrixKeyClasses[2], matrixValueClasses[9])
						require.NoError(t, err)
						reason := matrixExpectedReason(format, lineBreak, context, keyClass, valueClass)
						controlReason := matrixExpectedReason(
							format, lineBreak, context, matrixKeyClasses[2], matrixValueClasses[9])
						cells = append(cells, matrixCell{
							format:        format,
							lineBreak:     lineBreak,
							context:       context,
							keyClass:      keyClass,
							valueClass:    valueClass,
							content:       strings.ReplaceAll(content, "\n", lineBreak.text),
							control:       strings.ReplaceAll(control, "\n", lineBreak.text),
							wantReason:    reason,
							controlReason: controlReason,
						})
					}
				}
			}
		}
	}
	return cells
}

// transferMatrixOutcome runs one document through Transfer and reports the
// reason it refused with, or "" when it transferred.
func transferMatrixOutcome(path, content string) (TransferRefusalReason, []TransferRefusal) {
	result := transferWithPolicy(matrixTransferPolicy{}, TransferRequest{
		Path:    path,
		Content: []byte(content),
		Agent:   "matrix",
	})
	if len(result.Refusals) == 0 {
		return "", nil
	}
	highest, _ := Highest(result.Refusals)
	return highest.Reason, result.Refusals
}

// requireValueFree checks every refusal for the document's own content: a
// diagnostic never carries a value, a raw key, or a parser excerpt.
func requireValueFree(t *testing.T, refusals []TransferRefusal, content string) {
	t.Helper()
	rendered := Render("matrix", TransferSeed, refusals, "")
	for _, secret := range []string{
		"opaque-value", "sk-live-abc123def456", "31999",
		"/home/dev/.ssh/id_ed25519", "${OPENAI_API_KEY}",
	} {
		require.NotContains(t, rendered, secret, "a refusal must stay value-free: %s", rendered)
	}
	require.NotContains(t, rendered, content, "a refusal must not echo the document")
}

// TestTransferMatrix is AC1's full cross product. It generates format × context
// × key class × value class × line break programmatically, asserts each cell's
// documented fail-closed outcome, and checks a benign control through the same
// format, context, and line break so an accepted cell is not an accident of the
// harness. TOML cells are explicitly unsupported-format.
func TestTransferMatrix(t *testing.T) {
	cells := buildMatrixCells(t)
	require.Len(
		t,
		cells,
		len(matrixFormats)*len(matrixLineBreaks)*len(matrixContexts)*len(matrixKeyClasses)*len(matrixValueClasses),
	)

	accepted, refused := 0, 0
	for _, cell := range cells {
		name := strings.Join([]string{
			cell.format.name, cell.lineBreak.name, cell.context.name,
			cell.keyClass.name, cell.valueClass.name,
		}, "/")
		t.Run(name, func(t *testing.T) {
			got, refusals := transferMatrixOutcome(cell.format.path, cell.content)
			require.Equal(t, cell.wantReason, got, "content: %q", cell.content)
			if got != "" {
				requireValueFree(t, refusals, cell.content)
				refused++
			} else {
				accepted++
			}

			controlGot, controlRefusals := transferMatrixOutcome(cell.format.path, cell.control)
			require.Equal(t, cell.controlReason, controlGot, "control: %q", cell.control)
			if controlGot != "" {
				requireValueFree(t, controlRefusals, cell.control)
			}
		})
	}

	require.Positive(t, accepted, "the matrix must exercise accepting cells")
	require.Positive(t, refused, "the matrix must exercise refusing cells")
}

// TestTransferRefusesAnArrayOfNameValuePairs pins the fixed pair bypass in its
// list form: the env-table rule must judge a pair object inside an array, not
// only a standalone one. A non-secret pair with the same shape still transfers,
// so the refusal comes from the pair rule rather than the array.
func TestTransferRefusesAnArrayOfNameValuePairs(t *testing.T) {
	secret := `{"vars":[{"name":"OPENAI_API_KEY","value":"hunter2pass"}]}`
	benign := `{"vars":[{"name":"SERVICE_URL","value":"OPAQUEVALUE"}]}`

	got, refusals := transferMatrixOutcome("matrix.json", secret)
	require.Equal(t, ReasonExcludedPath, got)
	requireValueFree(t, refusals, secret)
	require.NotContains(t, Render("matrix", TransferSeed, refusals, ""), "hunter2pass")

	controlGot, controlRefusals := transferMatrixOutcome("matrix.json", benign)
	require.Empty(t, controlGot, "refusals: %v", controlRefusals)
}

// TestTransferValueClassAndLineBreakMatrix is the value-class × line-break slice
// on one fixed format, context, and key class. YAML accepts every line break the
// contract lists, so the slice is exhaustive without a format confound.
func TestTransferValueClassAndLineBreakMatrix(t *testing.T) {
	format := matrixFormats[2]
	context := matrixContexts[1]
	keyClass := matrixKeyClasses[0]
	for _, valueClass := range matrixValueClasses {
		for _, lineBreak := range matrixLineBreaks {
			t.Run(valueClass.name+"/"+lineBreak.name, func(t *testing.T) {
				content, err := matrixContent(format, context, keyClass, valueClass)
				require.NoError(t, err)
				content = strings.ReplaceAll(content, "\n", lineBreak.text)

				want := matrixExpectedReason(format, lineBreak, context, keyClass, valueClass)
				got, refusals := transferMatrixOutcome(format.path, content)
				require.Equal(t, want, got, "content: %q", content)
				if got != "" {
					requireValueFree(t, refusals, content)
				}
			})
		}
	}
}

// TestTransferLineBreakMatrix pins the original line-break cases through the
// strict boundary: LF, CRLF, CR alone, and no trailing break accept a clean
// document and refuse a secret-shaped one.
func TestTransferLineBreakMatrix(t *testing.T) {
	cases := []struct {
		name    string
		path    string
		content string
	}{
		{name: "lf", path: "matrix.json", content: "{\n  \"model\": \"demo/model\"\n}"},
		{name: "crlf", path: "matrix.json", content: "{\r\n  \"model\": \"demo/model\"\r\n}"},
		{name: "cr", path: "matrix.json", content: "{\r  \"model\": \"demo/model\"\r}"},
		{name: "no-trailing-break", path: "matrix.json", content: `{"model": "demo/model"}`},
		{name: "yaml-cr", path: "matrix.yaml", content: "model: demo/model\rpad: true"},
		{name: "yaml-no-trailing-break", path: "matrix.yaml", content: "model: demo/model"},
	}
	for _, test := range cases {
		t.Run("accepts "+test.name, func(t *testing.T) {
			got, refusals := transferMatrixOutcome(test.path, test.content)
			require.Empty(t, got, "refusals: %v", refusals)
		})
		t.Run("refuses "+test.name, func(t *testing.T) {
			secret := strings.Replace(test.content, "demo/model", "sk-live-abc123def456", 1)
			got, refusals := transferMatrixOutcome(test.path, secret)
			require.Equal(t, ReasonExcludedPath, got)
			requireValueFree(t, refusals, secret)
		})
	}
}
