// Package configdecode reads and decodes launcher, home-manifest, and agent
// snippet config files through one core, so a file one loader accepts cannot be
// rejected — or parsed differently — by another. It layers over configread's
// bounded read and the extension vocabulary the loaders share; the accepted
// format set, error label, and parse-failure policy stay with each caller.
package configdecode

import (
	"bytes"
	"fmt"
	"math"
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
// go.yaml.in/yaml/v4, TOML with pelletier/go-toml/v2. JSON number literals keep
// exact integers (int, or int64/uint64 outside int range) so values beyond
// float64's 53-bit precision survive, while fractional and non-finite numbers
// stay float64. On a parse failure the partially filled map is returned
// alongside the error; callers must check the error before using the map.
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

func parseJSONNumber(number json5.Number) (any, error) {
	if integer, err := number.Int64(); err == nil {
		if int64(int(integer)) == integer {
			return int(integer), nil
		}
		return integer, nil
	}
	if unsigned, ok := parseUnsignedJSONNumber(number); ok {
		return unsigned, nil
	}
	value, err := number.Float64()
	if err != nil {
		return nil, &json5.UnmarshalTypeError{
			Value:  "number " + number.String(),
			Type:   reflect.TypeFor[float64](),
			Offset: 0,
		}
	}
	return value, nil
}

// parseUnsignedJSONNumber accepts decimal and hex integer literals above
// MaxInt64 that fit uint64.
func parseUnsignedJSONNumber(number json5.Number) (uint64, bool) {
	literal := strings.TrimPrefix(number.String(), "+")
	base := 10
	if strings.HasPrefix(literal, "0x") || strings.HasPrefix(literal, "0X") {
		base = 16
		literal = literal[2:]
	}
	if strings.HasPrefix(literal, "-") {
		return 0, false
	}
	parsed, err := strconv.ParseUint(literal, base, 64)
	if err != nil || parsed <= math.MaxInt64 {
		return 0, false
	}
	return parsed, true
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
