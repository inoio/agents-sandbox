package configdecode_test

import (
	"errors"
	"io/fs"
	"math"
	"path/filepath"
	"strings"
	"testing"

	"github.com/titanous/json5"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// TestFormatFor pins the extension-to-format mapping, case-insensitively, and
// that an unknown extension reports ok=false.
func TestFormatFor(t *testing.T) {
	tests := []struct {
		name   string
		want   configdecode.Format
		wantOK bool
	}{
		{"config.yaml", configdecode.FormatYAML, true},
		{"config.YML", configdecode.FormatYAML, true},
		{"config.json", configdecode.FormatJSON, true},
		{"config.jsonc", configdecode.FormatJSON, true},
		{"config.json5", configdecode.FormatJSON, true},
		{"config.toml", configdecode.FormatTOML, true},
		{"config.ini", configdecode.FormatYAML, false},
		{"config", configdecode.FormatYAML, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := configdecode.FormatFor(tc.name)
			if ok != tc.wantOK {
				t.Fatalf("FormatFor(%q) ok = %v, want %v", tc.name, ok, tc.wantOK)
			}
			if ok && got != tc.want {
				t.Errorf("FormatFor(%q) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

// TestDecodeJSON5AcceptsCommentsAndTrailingCommas pins that the shared JSON
// path is json5, so a comment and a trailing comma are accepted.
func TestDecodeJSON5AcceptsCommentsAndTrailingCommas(t *testing.T) {
	data := []byte("{\n  // comment\n  \"memory\": \"8G\",\n}")
	m, err := configdecode.Decode(configdecode.FormatJSON, data)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if m["memory"] != "8G" {
		t.Errorf("memory = %v, want 8G", m["memory"])
	}
}

// TestDecodeJSONPreservesExactIntegers pins that whole JSON number literals,
// including exponent and hex forms, decode to exact Go integers beyond
// float64's 53-bit precision and int64 range, while fractional and non-finite
// numbers stay float64.
func TestDecodeJSONPreservesExactIntegers(t *testing.T) {
	m, err := configdecode.Decode(configdecode.FormatJSON, []byte(`{
		"zero": 0,
		"zeroExponent": 0e999999999999999999999,
		"small": 10,
		"plus": +42,
		"negative": -42,
		"hexZero": 0x0,
		"hexLower": 0x2a,
		"hexUpper": 0XFF,
		"hexLeadingZeros": 0x0000000000000000002A,
		"negativeHex": -0x2a,
		"maxInt64": 9223372036854775807,
		"minInt64": -9223372036854775808,
		"at2Pow63": 9223372036854775808,
		"precise": 9007199254740993,
		"maxUint64": 18446744073709551615,
		"hexAt2Pow63": 0x8000000000000000,
		"hexMaxUint64": 0xffffffffffffffff,
		"negHexMinInt64": -0x8000000000000000,
		"exactExponent": 9007199254740993e0,
		"positiveExponent": 1e3,
		"upperExponent": 1E3,
		"positiveExponentSign": 1e+3,
		"scaledFraction": 1.5e1,
		"integralFraction": 1.0,
		"leadingDot": .5,
		"trailingDot": 1.,
		"trailingZeroExponent": 1000e-3,
		"fractional": 1.5,
		"negativeFractional": -0.5,
		"tinyExponent": 1e-100,
		"negativeExponentFraction": 1e-1,
		"hugeNegativeExponent": 1e-999999999999999999999,
		"nan": NaN,
		"infinity": Infinity,
		"negativeInfinity": -Infinity,
		"nested": [9007199254740993],
		"nestedMap": {"inner": 9007199254740993}
	}`))
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	want := map[string]any{
		"zero":                     int64(0),
		"zeroExponent":             int64(0),
		"small":                    int64(10),
		"plus":                     int64(42),
		"negative":                 int64(-42),
		"hexZero":                  int64(0),
		"hexLower":                 int64(42),
		"hexUpper":                 int64(255),
		"hexLeadingZeros":          int64(42),
		"negativeHex":              int64(-42),
		"maxInt64":                 int64(math.MaxInt64),
		"minInt64":                 int64(math.MinInt64),
		"at2Pow63":                 uint64(1) << 63,
		"precise":                  int64(9007199254740993),
		"maxUint64":                uint64(math.MaxUint64),
		"hexAt2Pow63":              uint64(1) << 63,
		"hexMaxUint64":             uint64(math.MaxUint64),
		"negHexMinInt64":           int64(math.MinInt64),
		"exactExponent":            int64(9007199254740993),
		"positiveExponent":         int64(1000),
		"upperExponent":            int64(1000),
		"positiveExponentSign":     int64(1000),
		"scaledFraction":           int64(15),
		"integralFraction":         int64(1),
		"leadingDot":               0.5,
		"trailingDot":              int64(1),
		"trailingZeroExponent":     int64(1),
		"fractional":               1.5,
		"negativeFractional":       -0.5,
		"tinyExponent":             1e-100,
		"negativeExponentFraction": 1e-1,
		"hugeNegativeExponent":     0.0,
	}
	for key, expected := range want {
		if m[key] != expected {
			t.Errorf("%s = %v (%T), want %v (%T)", key, m[key], m[key], expected, expected)
		}
	}
	if !math.IsNaN(m["nan"].(float64)) {
		t.Errorf("nan = %v, want NaN", m["nan"])
	}
	if !math.IsInf(m["infinity"].(float64), 1) {
		t.Errorf("infinity = %v, want +Inf", m["infinity"])
	}
	if !math.IsInf(m["negativeInfinity"].(float64), -1) {
		t.Errorf("negativeInfinity = %v, want -Inf", m["negativeInfinity"])
	}
	if nested, ok := m["nested"].([]any); !ok || len(nested) != 1 || nested[0] != int64(9007199254740993) {
		t.Errorf("nested = %v, want [9007199254740993]", m["nested"])
	}
	if nestedMap, ok := m["nestedMap"].(map[string]any); !ok || nestedMap["inner"] != int64(9007199254740993) {
		t.Errorf("nestedMap = %v, want map[inner:9007199254740993]", m["nestedMap"])
	}
}

// TestDecodeJSONFallsBackToFloat64ForOutOfRangeWholeNumbers pins that finite
// whole literals outside int64/uint64 range stay float64 as the legacy JSON
// decoder produced, so existing agent configs remain readable.
func TestDecodeJSONFallsBackToFloat64ForOutOfRangeWholeNumbers(t *testing.T) {
	for _, tc := range []struct {
		name string
		data string
		want float64
	}{
		{name: "above max uint64", data: `{"order": 18446744073709551616}`, want: float64(1 << 64)},
		{name: "twenty digits above max uint64", data: `{"order": 99999999999999999999}`, want: 1e20},
		{name: "below min int64", data: `{"order": -9223372036854775809}`, want: float64(-9223372036854775809)},
		{name: "exponent above max uint64", data: `{"order": 1e20}`, want: float64(1e20)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, err := configdecode.Decode(configdecode.FormatJSON, []byte(tc.data))
			if err != nil {
				t.Fatalf("Decode: %v", err)
			}
			if got, ok := m["order"].(float64); !ok || got != tc.want {
				t.Errorf("order = %v (%T), want %v (float64)", m["order"], m["order"], tc.want)
			}
		})
	}
}

// TestDecodeJSONRejectsUnrepresentableNumbers pins that numbers whose float64
// conversion overflows are refused, and that the partial map is still returned
// with the error.
func TestDecodeJSONRejectsUnrepresentableNumbers(t *testing.T) {
	tooBigFraction := strings.Repeat("9", 309) + ".5"
	for _, tc := range []struct {
		name string
		data string
	}{
		{name: "float64 overflow", data: `{"order": 1e400}`},
		{name: "hex above max uint64", data: `{"order": 0x10000000000000000}`},
		{name: "negative hex below min int64", data: `{"order": -0x8000000000000001}`},
		{name: "huge positive exponent", data: `{"order": 1e999999999999999999999}`},
		{name: "dot only", data: `{"order": .}`},
		{name: "dot exponent", data: `{"order": .e1}`},
		{name: "dot upper exponent", data: `{"order": .E-2}`},
		{name: "fractional float64 overflow", data: `{"order": ` + tooBigFraction + `}`},
		{name: "nested map", data: `{"outer": {"inner": 1e400}}`},
		{name: "nested slice", data: `{"outer": [1e400]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, err := configdecode.Decode(configdecode.FormatJSON, []byte(tc.data))
			if err == nil {
				t.Fatal("Decode = nil error, want a number refusal")
			}
			if m == nil {
				t.Error("Decode returned a nil partial map, want the map alongside the error")
			}
			typeErr, ok := errors.AsType[*json5.UnmarshalTypeError](err)
			if !ok {
				t.Fatalf("err = %v, want a *json5.UnmarshalTypeError", err)
			}
			if typeErr.Offset != 0 {
				t.Errorf("Offset = %d, want 0", typeErr.Offset)
			}
		})
	}
}

// TestDecodeJSONRejectsANonObjectDocument pins that the second decode's type
// failure is returned, not swallowed after the raw validation succeeds.
func TestDecodeJSONRejectsANonObjectDocument(t *testing.T) {
	m, err := configdecode.Decode(configdecode.FormatJSON, []byte(`[1]`))
	if err == nil {
		t.Fatal("Decode = nil error, want a non-object refusal")
	}
	if m == nil {
		t.Error("Decode returned a nil partial map, want the map alongside the error")
	}
}

// TestDecodePlainYAML pins that a plain YAML document decodes through the same
// shared path.
func TestDecodePlainYAML(t *testing.T) {
	m, err := configdecode.Decode(configdecode.FormatYAML, []byte("memory: 8G\ncpus: 2\n"))
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if m["memory"] != "8G" || m["cpus"] != 2 {
		t.Errorf("decoded = %v, want memory 8G and cpus 2", m)
	}
}

func TestDecodeTOML(t *testing.T) {
	m, err := configdecode.Decode(configdecode.FormatTOML, []byte("memory = \"8G\"\n"))
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if m["memory"] != "8G" {
		t.Errorf("memory = %v, want 8G", m["memory"])
	}
}

// TestDecodeReportsAParseFailure pins that a JSON parse failure surfaces the
// json5 syntax error.
func TestDecodeReportsAParseFailure(t *testing.T) {
	m, err := configdecode.Decode(configdecode.FormatJSON, []byte("{"))
	if err == nil {
		t.Fatal("Decode = nil error, want a parse failure")
	}
	if m == nil {
		t.Error("Decode returned a nil partial map, want the map alongside the error")
	}
	if _, ok := errors.AsType[*json5.SyntaxError](err); !ok {
		t.Errorf("err = %v, want a wrapped *json5.SyntaxError", err)
	}
}

func TestDecodeFileReadsAJSON5FileWithComments(t *testing.T) {
	dir := t.TempDir()
	testutil.WriteFile(t, dir, "config.json5", "{\n  // c\n  \"memory\": \"8G\",\n}")
	m, err := configdecode.DecodeFile(filepath.Join(dir, "config.json5"), "config")
	if err != nil {
		t.Fatalf("DecodeFile: %v", err)
	}
	if m["memory"] != "8G" {
		t.Errorf("memory = %v, want 8G", m["memory"])
	}
}

// TestDecodeFileReportsAReadFailure pins the read-error message shape and that
// the *fs.PathError is preserved for errors.AsType.
func TestDecodeFileReportsAReadFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent.yaml")
	_, err := configdecode.DecodeFile(path, "config")
	if err == nil {
		t.Fatal("DecodeFile = nil error, want the read failure")
	}
	if !strings.Contains(err.Error(), "read config "+path) {
		t.Errorf("err = %q, want it to start the read message with the label and path", err)
	}
	if _, ok := errors.AsType[*fs.PathError](err); !ok {
		t.Errorf("err = %v, want a wrapped *fs.PathError", err)
	}
}

func TestDecodeFileReportsAYAMLFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	testutil.WriteFile(t, dir, "config.yaml", "memory: [\n")

	_, err := configdecode.DecodeFile(path, "launcher config")
	if err == nil {
		t.Fatal("DecodeFile = nil error, want a parse failure")
	}
	for _, want := range []string{path, "contains invalid YAML", "line"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %q, want it to mention %q", err, want)
		}
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("err = %v, want the YAML cause wrapped", err)
	}
}

func TestDecodeFileReportsANonYAMLFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json5")
	testutil.WriteFile(t, dir, "config.json5", `{"cpus": }`)

	_, err := configdecode.DecodeFile(path, "launcher config")
	if err == nil {
		t.Fatal("DecodeFile = nil error, want a parse failure")
	}
	if !strings.Contains(err.Error(), "parse launcher config "+path) {
		t.Errorf("err = %q, want the parse message with the label and path", err)
	}
	if _, ok := errors.AsType[*json5.SyntaxError](err); !ok {
		t.Errorf("err = %v, want a wrapped *json5.SyntaxError", err)
	}
}

func TestDecodeFileRejectsAnUnknownExtension(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.ini")
	testutil.WriteFile(t, dir, "config.ini", "memory=8G\n")

	_, err := configdecode.DecodeFile(path, "config")
	if err == nil {
		t.Fatal("DecodeFile = nil error, want an unknown-extension failure")
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("err = %q, want it to name the path", err)
	}
}

// TestDecodeFileReadsOnlyTheApprovedBytes pins that a config file is read
// through the project config approval: a file changed since it was approved is
// refused, not decoded.
func TestDecodeFileReadsOnlyTheApprovedBytes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	t.Cleanup(projectguard.Install([]string{dir}, map[string]projectguard.Approval{
		path: projectguard.ApprovalOf([]byte("memory: 4G\n")),
	}))
	testutil.WritePath(t, path, "memory: 64G\n")
	if _, err := configdecode.DecodeFile(path, "launcher config"); !errors.Is(err, projectguard.ErrNotApproved) {
		t.Errorf("DecodeFile = %v, want ErrNotApproved", err)
	}
}

// TestDecodeDataRejectsAnUnknownExtension pins that bytes read elsewhere are
// held to the same extension rule as DecodeFile.
func TestDecodeDataRejectsAnUnknownExtension(t *testing.T) {
	if _, err := configdecode.DecodeData("config.ini", "launcher config", []byte("memory: 8G\n")); err == nil {
		t.Error("DecodeData accepted an unknown extension")
	}
}

// TestFindFileRefusesAnApprovedConfigFileThatIsGone pins that a deleted
// approved config file is a refusal, not a missing layer.
func TestFindFileRefusesAnApprovedConfigFileThatIsGone(t *testing.T) {
	dir := t.TempDir()
	t.Cleanup(projectguard.Install([]string{dir}, map[string]projectguard.Approval{
		filepath.Join(dir, "config.yaml"): projectguard.ApprovalOf([]byte("network: none\n")),
	}))
	if _, _, found, err := configdecode.FindFile(dir); found || !errors.Is(err, projectguard.ErrNotApproved) {
		t.Errorf("FindFile = found %v, %v; want ErrNotApproved", found, err)
	}
	testutil.WritePath(t, filepath.Join(dir, "config.yaml"), "network: none\n")
	if path, ext, found, err := configdecode.FindFile(
		dir,
	); !found || err != nil || filepath.Base(path) != "config.yaml" ||
		ext != ".yaml" {
		t.Errorf("FindFile = %q, %q, %v, %v; want the config file", path, ext, found, err)
	}
}

// TestFindFileLooksForNothingWithoutADir pins that a layer with no dir (env,
// flags) looks for no config file and is never refused, even when an approved
// config file named like one relative to the working directory is gone.
func TestFindFileLooksForNothingWithoutADir(t *testing.T) {
	dir := t.TempDir()
	t.Cleanup(projectguard.Install(nil, map[string]projectguard.Approval{
		filepath.Join(dir, "config.yaml"): projectguard.ApprovalOf([]byte("memory: 8G\n")),
	}))
	t.Chdir(dir)
	if path, _, found, err := configdecode.FindFile(""); found || err != nil || path != "" {
		t.Errorf("FindFile(\"\") = %q, %v, %v; want nothing", path, found, err)
	}
}
