// Package configdecode reads and decodes launcher, home-manifest, and agent
// snippet config files through one core, so a file one loader accepts cannot be
// rejected — or parsed differently — by another. It layers over configread's
// bounded read and the extension vocabulary the loaders share; the accepted
// format set, error label, and parse-failure policy stay with each caller.
package configdecode

import (
	"bytes"
	"fmt"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/titanous/json5"
	"go.yaml.in/yaml/v4"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configread"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/yamlfmt"
)

// Format is the serialization family a config file's extension implies.
type Format int

const (
	FormatYAML Format = iota
	FormatJSON
	FormatTOML
)

// FormatFor classifies a file name's extension (case-insensitively). ok is
// false for an unknown extension, so a caller that accepts only some formats
// can reject it itself.
func FormatFor(name string) (Format, bool) {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".yaml", ".yml":
		return FormatYAML, true
	case ".json", ".jsonc", ".json5":
		return FormatJSON, true
	case ".toml":
		return FormatTOML, true
	}
	return FormatYAML, false
}

// Decode parses data into a string-keyed map using format. The JSON family
// (JSON, JSONC, JSON5) is parsed with titanous/json5, YAML with
// go.yaml.in/yaml/v4, TOML with pelletier/go-toml/v2. Whole JSON number
// literals decode to exact integers (int64, or uint64 above int64 range) so
// values beyond float64's 53-bit precision survive; whole literals outside that
// range are refused, and fractional and non-finite numbers stay float64. On a
// parse failure the partially filled map is returned alongside the error;
// callers must check the error before using the map.
func Decode(format Format, data []byte) (map[string]any, error) {
	values := map[string]any{}
	if format == FormatJSON {
		return decodeJSON(data, values)
	}
	if format == FormatTOML {
		return values, toml.Unmarshal(data, &values)
	}
	return values, yaml.Unmarshal(data, &values)
}

// decodeJSON validates data with json5.Unmarshal first so syntax errors keep
// their *json5.SyntaxError type and trailing data is refused, then decodes with
// UseNumber to normalize exact integers.
func decodeJSON(data []byte, values map[string]any) (map[string]any, error) {
	var raw json5.RawMessage
	if err := json5.Unmarshal(data, &raw); err != nil {
		return values, err
	}
	decoder := json5.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&values); err != nil {
		return values, err
	}
	if _, err := normalizeJSONNumbers(values); err != nil {
		return values, err
	}
	return values, nil
}

// normalizeJSONNumbers rewrites json5.Number values in place to exact integer
// types when the literal is an integer, and float64 otherwise.
func normalizeJSONNumbers(value any) (any, error) {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			normalized, err := normalizeJSONNumbers(child)
			if err != nil {
				return nil, err
			}
			typed[key] = normalized
		}
		return typed, nil
	case []any:
		for index, child := range typed {
			normalized, err := normalizeJSONNumbers(child)
			if err != nil {
				return nil, err
			}
			typed[index] = normalized
		}
		return typed, nil
	case json5.Number:
		return parseJSONNumber(typed)
	default:
		return value, nil
	}
}

type jsonIntegerResult int

const (
	jsonNotInteger jsonIntegerResult = iota
	jsonInteger
	jsonIntegerOutOfRange
)

func parseJSONNumber(number json5.Number) (any, error) {
	value, result := parseExactJSONInteger(number.String())
	if result == jsonInteger {
		return value, nil
	}
	if result == jsonIntegerOutOfRange {
		return nil, invalidJSONNumber(number)
	}
	floatValue, err := number.Float64()
	if err != nil {
		return nil, invalidJSONNumber(number)
	}
	return floatValue, nil
}

func invalidJSONNumber(number json5.Number) error {
	return &json5.UnmarshalTypeError{
		Value:  "number " + number.String(),
		Type:   reflect.TypeFor[float64](),
		Offset: 0,
	}
}

// parseExactJSONInteger returns the exact Go integer for a whole JSON5 number
// literal that fits int64 or uint64. A whole literal outside that range reports
// jsonIntegerOutOfRange; a fractional or non-finite literal reports
// jsonNotInteger so the caller decodes it as float64.
func parseExactJSONInteger(literal string) (any, jsonIntegerResult) {
	unsigned := strings.TrimPrefix(literal, "+")
	negative := strings.HasPrefix(unsigned, "-")
	if negative {
		unsigned = unsigned[1:]
	}
	if unsigned == "NaN" || unsigned == "Infinity" {
		return nil, jsonNotInteger
	}
	if strings.HasPrefix(unsigned, "0x") || strings.HasPrefix(unsigned, "0X") {
		return parseJSONIntegerDigits(unsigned[2:], 16, negative)
	}
	mantissa, exponentPart, hasExponent := splitJSONExponent(unsigned)
	digits, fractionDigits := splitJSONMantissa(mantissa)
	digits = strings.TrimLeft(digits, "0")
	if digits == "" {
		return int64(0), jsonInteger
	}
	exponent, result := parseJSONExponent(exponentPart, hasExponent, len(unsigned))
	if result != jsonInteger {
		return nil, result
	}
	return parseScaledJSONInteger(digits, fractionDigits, exponent, negative)
}

func splitJSONExponent(literal string) (string, string, bool) {
	index := strings.IndexAny(literal, "eE")
	if index < 0 {
		return literal, "", false
	}
	return literal[:index], literal[index+1:], true
}

func splitJSONMantissa(mantissa string) (string, int) {
	dot := strings.IndexByte(mantissa, '.')
	if dot < 0 {
		return mantissa, 0
	}
	return mantissa[:dot] + mantissa[dot+1:], len(mantissa) - dot - 1
}

func parseJSONExponent(exponentPart string, hasExponent bool, literalLength int) (int64, jsonIntegerResult) {
	if !hasExponent {
		return 0, jsonInteger
	}
	parsed, err := strconv.ParseInt(exponentPart, 10, 64)
	if err != nil {
		return 0, jsonNotInteger
	}
	if parsed > int64(literalLength)+20 {
		return 0, jsonIntegerOutOfRange
	}
	if parsed < -int64(literalLength)-20 {
		return 0, jsonNotInteger
	}
	return parsed, jsonInteger
}

func parseScaledJSONInteger(
	digits string,
	fractionDigits int,
	exponent int64,
	negative bool,
) (any, jsonIntegerResult) {
	shift := exponent - int64(fractionDigits)
	if shift < 0 {
		return parseTrimmedJSONInteger(digits, -shift, negative)
	}
	if int64(len(digits))+shift > 20 {
		return nil, jsonIntegerOutOfRange
	}
	if shift > 0 {
		digits += strings.Repeat("0", int(shift))
	}
	return parseJSONIntegerDigits(digits, 10, negative)
}

func parseTrimmedJSONInteger(digits string, trim int64, negative bool) (any, jsonIntegerResult) {
	withoutTrailingZeros := strings.TrimRight(digits, "0")
	if trim > int64(len(digits)-len(withoutTrailingZeros)) {
		return nil, jsonNotInteger
	}
	return parseJSONIntegerDigits(digits[:len(digits)-int(trim)], 10, negative)
}

// parseJSONIntegerDigits turns an unsigned base-10 or base-16 digit string into
// an int64 when it fits signed int64 range, otherwise a uint64, applying
// negative.
func parseJSONIntegerDigits(digits string, base int, negative bool) (any, jsonIntegerResult) {
	digits = strings.TrimLeft(digits, "0")
	if digits == "" {
		return int64(0), jsonInteger
	}
	if negative {
		signed, err := strconv.ParseInt("-"+digits, base, 64)
		if err != nil {
			return nil, jsonIntegerOutOfRange
		}
		return signed, jsonInteger
	}
	if signed, err := strconv.ParseInt(digits, base, 64); err == nil {
		return signed, jsonInteger
	}
	unsigned, err := strconv.ParseUint(digits, base, 64)
	if err != nil {
		return nil, jsonIntegerOutOfRange
	}
	return unsigned, jsonInteger
}

// FindFile returns the config file in dir as configpaths.FindConfigFile does.
// When there is none, it checks the project config approval: an approved
// config file that is gone is a refusal, so deleting it cannot make a reader
// fall back to the lower layers.
func FindFile(dir string) (string, string, bool, error) {
	// A layer with no dir (env, flags) has no config file to look for.
	if dir == "" {
		return "", "", false, nil
	}
	if path, ext, found := configpaths.FindConfigFile(dir); found {
		return path, ext, true, nil
	}
	return "", "", false, projectguard.Missing(configpaths.ConfigFileCandidates(dir)...)
}

// DecodeFile reads path under configread.MaxBytes and decodes it, deriving the
// format from the path extension. label names the file in errors. An unknown
// extension is an error. A YAML parse failure is reported through yamlfmt so
// the line/column detail matches the loaders' user-facing messages. The read
// goes through projectguard, so a project config file returns only its
// approved bytes.
func DecodeFile(path, label string) (map[string]any, error) {
	data, err := projectguard.ReadFile(path, configread.ReadFile)
	if err != nil {
		return nil, fmt.Errorf("read %s %s: %w", label, path, err)
	}
	return DecodeData(path, label, data)
}

// DecodeData decodes data already read from path, as DecodeFile would.
func DecodeData(path, label string, data []byte) (map[string]any, error) {
	format, ok := FormatFor(path)
	if !ok {
		return nil, fmt.Errorf("parse %s %s: unsupported config extension %q", label, path, filepath.Ext(path))
	}
	values, err := Decode(format, data)
	if err != nil {
		if format == FormatYAML {
			return nil, yamlfmt.WrapErr(path, err)
		}
		return nil, fmt.Errorf("parse %s %s: %w", label, path, err)
	}
	return values, nil
}
