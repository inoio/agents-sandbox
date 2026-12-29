package configmerge

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/pelletier/go-toml/v2"
	"go.yaml.in/yaml/v4"

	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

func writeSnippet(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, dir, name, content)
}

func TestSnippetFileMatches(t *testing.T) {
	cases := []struct {
		pattern string
		name    string
		want    bool
	}{
		{"opencode*.json*", "opencode-x.json", true},
		{"opencode*.json*", "opencode-x.jsonc", true},
		{"opencode*.json*", "opencode-x.json5", true},
		{"opencode*.json*", "opencode-a.json", true},
		{"opencode*.json*", "opencode.json", true},
		{"opencode*.json*", "opencode.jsonc", true},
		{"opencode*.json*", "auth.json", false},
		{"opencode*.json*", "tui.json5", false},
		{"opencode*.json*", "README.md", false},
		{"opencode*.json*", "opencode.txt", false},
		{"pi-*.{json,yaml}", "pi-settings.yaml", true},
		{"pi-*.{json,yaml}", "pi-settings.json", true},
		{"pi-*.{json,yaml}", "pi-settings.yml", false},
		{"pi-*.{json,yaml}", "pi-settings.json5", false},
		{"pi-*.{json,yaml}", "other.yaml", false},
	}
	for _, c := range cases {
		if got := SnippetNameMatches(c.pattern, c.name); got != c.want {
			t.Errorf("SnippetNameMatches(%q, %q) = %v, want %v", c.pattern, c.name, got, c.want)
		}
	}
}

func TestBuildMergedPatternFilter(t *testing.T) {
	dir := t.TempDir()
	testutil.WriteFile(t, dir, "opencode-a.json", `{"a":1}`)
	testutil.WriteFile(t, dir, "opencode-b.json", `{"b":2}`)
	testutil.WriteFile(t, dir, "ignored.json", `{"x":9}`) // must not merge (name doesn't match)
	merged, err := buildMerged("", "opencode*.json*", []string{dir, ""})
	if err != nil || !merged.HasSnippets {
		t.Fatalf("BuildMerged: has=%v err=%v", merged.HasSnippets, err)
	}
	if len(merged.Sources) != 2 {
		t.Fatalf("sources = %d, want 2 (ignored.json excluded)", len(merged.Sources))
	}
	var m map[string]int
	if err := json.Unmarshal(merged.Content, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if m["a"] != 1 || m["b"] != 2 {
		t.Errorf("merged = %v, want a=1 b=2", m)
	}
	if _, hasX := m["x"]; hasX {
		t.Error("ignored.json content should not be merged")
	}
}

func TestBuildMergedWithoutLeavesTheExcludedSnippetOut(t *testing.T) {
	dir := t.TempDir()
	testutil.WriteFile(t, dir, "opencode-a.json", `{"a":1}`)
	testutil.WriteFile(t, dir, "opencode-b.json", `{`)
	merged, err := BuildMergedWithout("", "opencode*.json*", []string{dir}, filepath.Join(dir, "opencode-b.json"))
	if err != nil || len(merged.Skipped) != 0 {
		t.Fatalf("BuildMergedWithout: skipped=%v err=%v", merged.Skipped, err)
	}
	if want := []string{filepath.Join(dir, "opencode-a.json")}; !slices.Equal(merged.Sources, want) {
		t.Errorf("sources = %v, want %v", merged.Sources, want)
	}
}

func TestBuildMergedYAML(t *testing.T) {
	dir := t.TempDir()
	testutil.WriteFile(t, dir, "pi-settings.yaml", "theme: dark\nprovider: anthropic\n")
	merged, err := buildMerged("", "pi-*.{json,yaml}", []string{dir, ""})
	if err != nil || !merged.HasSnippets {
		t.Fatalf("BuildMerged yaml: has=%v err=%v", merged.HasSnippets, err)
	}
	var m map[string]any
	if err := yaml.Unmarshal(merged.Content, &m); err != nil {
		t.Fatalf("yaml unmarshal: %v", err)
	}
	if m["theme"] != "dark" || m["provider"] != "anthropic" {
		t.Errorf("yaml merged = %v", m)
	}
}

func TestBuildMergedYAMLTargetEmitsYAML(t *testing.T) {
	dir := t.TempDir()
	testutil.WriteFile(t, dir, "config-model.yaml", "model: opus\n")
	testutil.WriteFile(t, dir, "config-tools.yaml", "tools:\n  web: true\n")
	merged, err := buildMerged("/home/dev/.hermes/config.yaml", "config*.yaml", []string{dir, ""})
	if err != nil || !merged.HasSnippets {
		t.Fatalf("BuildMerged: has=%v err=%v", merged.HasSnippets, err)
	}
	// A YAML config path must yield YAML, not a JSON document wearing a .yaml
	// name: the merged file is both the agent's input and user-editable.
	if strings.HasPrefix(strings.TrimSpace(string(merged.Content)), "{") {
		t.Fatalf("merged config for a .yaml target is JSON:\n%s", merged.Content)
	}
	want := "model: opus\ntools:\n    web: true\n"
	if string(merged.Content) != want {
		t.Errorf("merged YAML = %q, want %q", merged.Content, want)
	}
}

func TestBuildMergedYMLTargetEmitsYAML(t *testing.T) {
	dir := t.TempDir()
	testutil.WriteFile(t, dir, "config-settings.yml", "model: opus\n")
	merged, err := buildMerged("/home/dev/.hermes/config.yml", "config*.yml", []string{dir, ""})
	if err != nil || !merged.HasSnippets {
		t.Fatalf("BuildMerged: has=%v err=%v", merged.HasSnippets, err)
	}
	if string(merged.Content) != "model: opus\n" {
		t.Errorf("merged YAML = %q, want %q", merged.Content, "model: opus\n")
	}
}

func TestBuildMergedJSONTargetStaysJSON(t *testing.T) {
	dir := t.TempDir()
	testutil.WriteFile(t, dir, "opencode-a.json", `{"a":1}`)
	merged, err := buildMerged("/home/dev/.config/opencode/opencode.jsonc", "opencode*.json*", []string{dir, ""})
	if err != nil || !merged.HasSnippets {
		t.Fatalf("BuildMerged: has=%v err=%v", merged.HasSnippets, err)
	}
	want := "{\n  \"a\": 1\n}\n"
	if string(merged.Content) != want {
		t.Errorf("merged JSON = %q, want %q", merged.Content, want)
	}
}

func TestBuildMergedSourcesInMergeOrder(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()
	writeSnippet(t, user, "opencode-02-user.json", `{"a": 1}`)
	writeSnippet(t, user, "opencode-01-user.json", `{"a": 2}`)
	writeSnippet(t, proj, "opencode-proj.json", `{"b": 3}`)

	merged, err := buildMerged("", "opencode*.json*", []string{user, proj})
	if err != nil || !merged.HasSnippets {
		t.Fatalf("BuildMerged: has=%v err=%v", merged.HasSnippets, err)
	}
	want := []string{
		filepath.Join(user, "opencode-01-user.json"),
		filepath.Join(user, "opencode-02-user.json"),
		filepath.Join(proj, "opencode-proj.json"),
	}
	if len(merged.Sources) != len(want) {
		t.Fatalf("sources = %v, want %v", merged.Sources, want)
	}
	for i := range want {
		if merged.Sources[i] != want[i] {
			t.Fatalf("sources = %v, want %v", merged.Sources, want)
		}
	}
}

func TestBuildMergedNoSnippets(t *testing.T) {
	merged, err := buildMerged("", "opencode*.json*", []string{t.TempDir(), t.TempDir()})
	if err != nil {
		t.Fatalf("BuildMerged: %v", err)
	}
	if merged.HasSnippets {
		t.Error("expected has=false when no snippet files exist")
	}
	if merged.Content != nil {
		t.Errorf("expected nil bytes when no snippets, got %q", merged.Content)
	}
	if merged.Sources != nil {
		t.Errorf("expected nil sources when no snippets, got %v", merged.Sources)
	}
}

func TestBuildMergedEmitsMergedJSON(t *testing.T) {
	user := t.TempDir()
	writeSnippet(t, user, "opencode-x.json5", `{"model": "x", "instructions": "be brief"}`)

	merged, err := buildMerged("", "opencode*.json*", []string{user, ""})
	if err != nil {
		t.Fatalf("BuildMerged: %v", err)
	}
	if !merged.HasSnippets {
		t.Fatal("expected has=true")
	}
	if len(merged.Sources) != 1 || merged.Sources[0] != filepath.Join(user, "opencode-x.json5") {
		t.Errorf("unexpected sources: %v", merged.Sources)
	}
	var parsed map[string]any
	if err := json.Unmarshal(merged.Content, &parsed); err != nil {
		t.Fatalf("output not valid JSON: %v", err)
	}
	if parsed["model"] != "x" || parsed["instructions"] != "be brief" {
		t.Errorf("unexpected merged content: %v", parsed)
	}
}

func TestBuildMergedDeterministic(t *testing.T) {
	user := t.TempDir()
	writeSnippet(t, user, "opencode-a.json", `{"b": 1, "a": 2}`)
	writeSnippet(t, user, "opencode-c.json5", `{"c": {"z": 1, "y": 2}}`)

	var first []byte
	for range 5 {
		merged, err := buildMerged("", "opencode*.json*", []string{user, ""})
		if err != nil || !merged.HasSnippets {
			t.Fatalf("BuildMerged: has=%v err=%v", merged.HasSnippets, err)
		}
		if first == nil {
			first = merged.Content
			continue
		}
		if !bytes.Equal(first, merged.Content) {
			t.Fatal("output not deterministic across runs")
		}
	}
	// sanity: no trailing-extra blank lines weirdness
	if !strings.HasSuffix(string(first), "\n") {
		t.Error("expected a single trailing newline")
	}
}

// The snippet pattern comes from the caller, so the
// package does not hardcode the opencode snippet pattern.
func TestBuildMergedUsesCallerPattern(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pi-model.yaml"), []byte("model: x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	merged, err := buildMerged("", "pi-*.{json,yaml}", []string{"", dir})
	if err != nil {
		t.Fatalf("BuildMerged: %v", err)
	}
	if !merged.HasSnippets || len(merged.Sources) != 1 {
		t.Fatalf("has=%v sources=%v, want one matched file", merged.HasSnippets, merged.Sources)
	}
	if !strings.Contains(string(merged.Content), `"model": "x"`) {
		t.Errorf("merged data = %s, want model:x", merged.Content)
	}
}

func TestDeepMergeMergesEverySharedKey(t *testing.T) {
	base := objectOf(t, `{"m": {"a": 1}, "n": {"c": 3}}`)
	override := objectOf(t, `{"m": {"b": 2}, "n": {"d": 4}}`)
	got := deepMerge(base, override)
	want := objectOf(t, `{"m": {"a": 1, "b": 2}, "n": {"c": 3, "d": 4}}`)
	if !objectsEqual(got, want) {
		t.Errorf("deepMerge = %v, want %v", got.plain(), want.plain())
	}
}

// objectOf decodes a JSON document for a test.
func objectOf(t *testing.T, document string) *object {
	t.Helper()
	decoded, err := decodeSnippet("test.json", []byte(document))
	if err != nil {
		t.Fatalf("decode %s: %v", document, err)
	}
	return decoded
}

func TestBuildMergedSkipsUnparsableSnippet(t *testing.T) {
	dir := t.TempDir()
	// A matching-but-invalid snippet must be skipped, not fail the build.
	writeSnippet(t, dir, "opencode-bad.json5", "{ this is not valid json5")
	writeSnippet(t, dir, "opencode-good.json", `{"ok": true}`)

	merged, err := buildMerged("", "opencode*.json*", []string{dir, ""})
	if err != nil || !merged.HasSnippets {
		t.Fatalf("BuildMerged: has=%v err=%v", merged.HasSnippets, err)
	}
	if len(merged.Sources) != 1 {
		t.Errorf("sources = %v, want only the valid snippet", merged.Sources)
	}
	if len(merged.Skipped) != 1 {
		t.Fatalf("Skipped = %v, want the one bad snippet", merged.Skipped)
	}
	if filepath.Base(merged.Skipped[0].Path) != "opencode-bad.json5" || merged.Skipped[0].Err == nil {
		t.Errorf("Skipped[0] = %+v, want path opencode-bad.json5 with a parse error", merged.Skipped[0])
	}
	var m map[string]bool
	if err := json.Unmarshal(merged.Content, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !m["ok"] {
		t.Errorf("merged = %v, want ok=true", m)
	}
}

func TestScanMirrorBasic(t *testing.T) {
	user := t.TempDir()
	dest := t.TempDir()
	testutil.WriteFile(t, user, "tui.json", `{"theme":"dark"}`)
	if err := os.Chmod(filepath.Join(user, "tui.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(user, "agents"), 0o755)
	os.MkdirAll(filepath.Join(user, "themes"), 0o755)
	testutil.WriteFile(t, filepath.Join(user, "agents"), "coder.md", "# coder\n")
	testutil.WriteFile(t, filepath.Join(user, "themes"), "dark.json", `{"bg":"#000"}`)
	if err := os.Symlink("missing-target", filepath.Join(user, "broken-link")); err != nil {
		t.Fatal(err)
	}

	entries := ScanMirror("opencode*.json*", nil, []string{user, ""}, dest)
	if len(entries) != 3 {
		t.Fatalf("entries = %d, want 3: %+v", len(entries), entries)
	}
	want := map[string]string{
		filepath.Join(dest, "tui.json"):            filepath.Join(user, "tui.json"),
		filepath.Join(dest, "agents", "coder.md"):  filepath.Join(user, "agents", "coder.md"),
		filepath.Join(dest, "themes", "dark.json"): filepath.Join(user, "themes", "dark.json"),
	}
	for _, e := range entries {
		wantHost, ok := want[e.VMPath]
		if !ok {
			t.Errorf("unexpected VMPath %q", e.VMPath)
			continue
		}
		if e.HostPath != wantHost {
			t.Errorf("VMPath %q HostPath = %q, want %q", e.VMPath, e.HostPath, wantHost)
		}
		if len(e.Data) == 0 {
			t.Errorf("VMPath %q has empty Data", e.VMPath)
		}
		if e.VMPath == filepath.Join(dest, "tui.json") && e.Mode.Perm() != 0o755 {
			t.Errorf("VMPath %q mode = %o, want 755", e.VMPath, e.Mode.Perm())
		}
	}
}

func TestScanMirrorSkipsSnippetPatternAndFamily(t *testing.T) {
	user := t.TempDir()
	dest := t.TempDir()
	testutil.WriteFile(t, user, "opencode-model.json", `{"model":"x"}`) // snippet pattern
	testutil.WriteFile(t, user, "opencode.jsonc", `{"a":1}`)            // config-family name
	testutil.WriteFile(t, user, "tui.json", `{"theme":"dark"}`)

	family := []string{"config.json", "opencode.json", "opencode.jsonc", "opencode.json5"}
	entries := ScanMirror("opencode*.json*", family, []string{user, ""}, dest)
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want 1 (only tui.json): %+v", len(entries), entries)
	}
	if entries[0].VMPath != filepath.Join(dest, "tui.json") {
		t.Errorf("VMPath = %q, want %q", entries[0].VMPath, filepath.Join(dest, "tui.json"))
	}
}

func TestScanMirrorProjectOverridesUser(t *testing.T) {
	user := t.TempDir()
	proj := t.TempDir()
	dest := t.TempDir()
	testutil.WriteFile(t, user, "tui.json", `{"theme":"user"}`)
	testutil.WriteFile(t, proj, "tui.json", `{"theme":"project"}`)
	if err := os.Chmod(filepath.Join(user, "tui.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(proj, "tui.json"), 0o700); err != nil {
		t.Fatal(err)
	}

	entries := ScanMirror("opencode*.json*", nil, []string{user, proj}, dest)
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(entries))
	}
	if entries[0].HostPath != filepath.Join(proj, "tui.json") {
		t.Errorf("HostPath = %q, want project path", entries[0].HostPath)
	}
	if !bytes.Contains(entries[0].Data, []byte("project")) {
		t.Errorf("Data = %q, want project content", entries[0].Data)
	}
	if entries[0].Mode.Perm() != 0o700 {
		t.Errorf("Mode = %o, want 700", entries[0].Mode.Perm())
	}
}

func TestScanMirrorEmptyDirs(t *testing.T) {
	entries := ScanMirror("opencode*.json*", nil, []string{t.TempDir(), t.TempDir()}, t.TempDir())
	if len(entries) != 0 {
		t.Errorf("entries = %+v, want none", entries)
	}
}

func TestScanMirrorSkipsEmptyDirAndScansNext(t *testing.T) {
	proj := t.TempDir()
	dest := t.TempDir()
	testutil.WriteFile(t, proj, "tui.json", `{"theme":"dark"}`)

	entries := ScanMirror("opencode*.json*", nil, []string{"", proj}, dest)
	if len(entries) != 1 || entries[0].HostPath != filepath.Join(proj, "tui.json") {
		t.Fatalf("entries = %+v, want the project file", entries)
	}
}

func TestScanMirrorSortsEntriesByVMPath(t *testing.T) {
	user := t.TempDir()
	dest := t.TempDir()
	testutil.WriteFile(t, user, "b.json", `{}`)
	testutil.WriteFile(t, user, "a.json", `{}`)
	testutil.WriteFile(t, user, "c.json", `{}`)

	// A removed sort leaves map-iteration order, so repeat to make the
	// non-determinism observable rather than a coin flip.
	for range 50 {
		entries := ScanMirror("opencode*.json*", nil, []string{user, ""}, dest)
		if len(entries) != 3 {
			t.Fatalf("entries = %d, want 3", len(entries))
		}
		for i := 1; i < len(entries); i++ {
			if entries[i-1].VMPath > entries[i].VMPath {
				t.Fatalf("entries not sorted by VMPath: %q > %q", entries[i-1].VMPath, entries[i].VMPath)
			}
		}
	}
}

func TestScanMirrorDescendsIntoDirectoryMatchingPattern(t *testing.T) {
	user := t.TempDir()
	dest := t.TempDir()
	matchingDir := filepath.Join(user, "opencode-dir.json")
	if err := os.MkdirAll(matchingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, matchingDir, "inner.txt", "inner")

	entries := ScanMirror("opencode*.json*", nil, []string{user, ""}, dest)
	want := filepath.Join(dest, "opencode-dir.json", "inner.txt")
	if len(entries) != 1 || entries[0].VMPath != want {
		t.Fatalf("entries = %+v, want the nested file %q", entries, want)
	}
}

func TestScanMirrorMirrorsNestedFileMatchingPattern(t *testing.T) {
	user := t.TempDir()
	dest := t.TempDir()
	sub := filepath.Join(user, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, sub, "opencode-x.json", `{"x":1}`)

	entries := ScanMirror("opencode*.json*", nil, []string{user, ""}, dest)
	want := filepath.Join(dest, "sub", "opencode-x.json")
	if len(entries) != 1 || entries[0].VMPath != want {
		t.Fatalf("entries = %+v, want the nested file %q", entries, want)
	}
}

func TestScanMirrorSkipsFamilyFileWithoutPatternMatch(t *testing.T) {
	user := t.TempDir()
	dest := t.TempDir()
	testutil.WriteFile(t, user, "tui.json", `{"theme":"dark"}`)

	entries := ScanMirror("opencode*.json*", []string{"tui.json"}, []string{user, ""}, dest)
	if len(entries) != 0 {
		t.Fatalf("entries = %+v, want none (tui.json is reserved by the family)", entries)
	}
}

func TestBuildMergedRecursivelyMergesNestedMaps(t *testing.T) {
	dir := t.TempDir()
	writeSnippet(t, dir, "opencode-a.json", `{"models": {"a": 1}}`)
	writeSnippet(t, dir, "opencode-b.json", `{"models": {"b": 2}}`)

	built, err := buildMerged("", "opencode*.json*", []string{dir, ""})
	if err != nil || !built.HasSnippets {
		t.Fatalf("BuildMerged: has=%v err=%v", built.HasSnippets, err)
	}
	var m map[string]map[string]int
	if err := json.Unmarshal(built.Content, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if m["models"]["a"] != 1 || m["models"]["b"] != 2 {
		t.Errorf("nested merge = %v, want models.a=1 models.b=2", m)
	}
}

func TestBuildMergedNonMapOverrideReplacesNestedMap(t *testing.T) {
	dir := t.TempDir()
	writeSnippet(t, dir, "opencode-a.json", `{"models": {"a": 1}}`)
	writeSnippet(t, dir, "opencode-b.json", `{"models": 5}`)

	built, err := buildMerged("", "opencode*.json*", []string{dir, ""})
	if err != nil || !built.HasSnippets {
		t.Fatalf("BuildMerged: has=%v err=%v", built.HasSnippets, err)
	}
	var m map[string]any
	if err := json.Unmarshal(built.Content, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if m["models"] != float64(5) {
		t.Errorf("override = %v, want 5", m["models"])
	}
}

func TestBuildMergedSkipsMissingDirectory(t *testing.T) {
	dir := t.TempDir()
	writeSnippet(t, dir, "opencode-a.json", `{"a": 1}`)

	built, err := buildMerged("", "opencode*.json*", []string{dir, filepath.Join(t.TempDir(), "missing")})
	if err != nil || !built.HasSnippets {
		t.Fatalf("BuildMerged: has=%v err=%v", built.HasSnippets, err)
	}
	if len(built.Sources) != 1 {
		t.Fatalf("sources = %v, want only the file from the existing dir", built.Sources)
	}
	var m map[string]int
	if err := json.Unmarshal(built.Content, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if m["a"] != 1 {
		t.Errorf("merged = %v, want a=1", m)
	}
}

func TestBuildMergedScansDirectoryAfterMissingDirectory(t *testing.T) {
	dir := t.TempDir()
	writeSnippet(t, dir, "opencode-a.json", `{"a": 1}`)
	missing := filepath.Join(t.TempDir(), "missing")

	// The missing dir is first: a broken skip must not abandon the dirs loop.
	built, err := buildMerged("", "opencode*.json*", []string{missing, dir})
	if err != nil || !built.HasSnippets {
		t.Fatalf("BuildMerged: has=%v err=%v", built.HasSnippets, err)
	}
	if len(built.Sources) != 1 || built.Sources[0] != filepath.Join(dir, "opencode-a.json") {
		t.Fatalf("sources = %v, want only the file from the second dir", built.Sources)
	}
	var m map[string]int
	if err := json.Unmarshal(built.Content, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if m["a"] != 1 {
		t.Errorf("merged = %v, want a=1", m)
	}
}

func TestScanSnippetsReturnsNonNilEmptyMap(t *testing.T) {
	merged, sources, _ := scanSnippets([]string{t.TempDir()}, "opencode*.json*", "", nil)
	if len(sources) != 0 {
		t.Errorf("sources = %v, want none", sources)
	}
	if merged == nil {
		t.Error("merged = nil, want a non-nil empty map")
	}
	if merged.len() != 0 {
		t.Errorf("merged = %v, want empty", merged)
	}
}

func TestScanSnippetsSkipsDirectoryOnPartialReadError(t *testing.T) {
	dir := t.TempDir()
	writeSnippet(t, dir, "opencode-a.json", `{"a": 1}`)

	// os.ReadDir can return the entries it read before an error. Removing the
	// guard would merge that partial entry instead of skipping the directory.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	restore := readDir
	readDir = func(string) ([]os.DirEntry, error) {
		return entries, errors.New("partial read")
	}
	t.Cleanup(func() { readDir = restore })

	merged, sources, _ := scanSnippets([]string{dir}, "opencode*.json*", "", nil)
	if len(sources) != 0 {
		t.Errorf("sources = %v, want none", sources)
	}
	if merged.len() != 0 {
		t.Errorf("merged = %v, want empty", merged)
	}
}

func TestBuildMergedSkipsUnreadableSnippet(t *testing.T) {
	dir := t.TempDir()
	writeSnippet(t, dir, "opencode-good.json", `{"ok": true}`)
	if err := os.Symlink(filepath.Join(dir, "does-not-exist"), filepath.Join(dir, "opencode-broken.json")); err != nil {
		t.Fatal(err)
	}

	built, err := buildMerged("", "opencode*.json*", []string{dir, ""})
	if err != nil || !built.HasSnippets {
		t.Fatalf("BuildMerged: has=%v err=%v", built.HasSnippets, err)
	}
	if len(built.Sources) != 1 {
		t.Errorf("sources = %v, want only the readable snippet", built.Sources)
	}
	if len(built.Skipped) != 1 || filepath.Base(built.Skipped[0].Path) != "opencode-broken.json" ||
		built.Skipped[0].Err == nil {
		t.Errorf("Skipped = %+v, want path opencode-broken.json with a read error", built.Skipped)
	}
	var m map[string]bool
	if err := json.Unmarshal(built.Content, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !m["ok"] {
		t.Errorf("merged = %v, want ok=true", m)
	}
}

func TestBuildMergedSkipsUnreadableYAMLSnippet(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink(filepath.Join(dir, "does-not-exist"), filepath.Join(dir, "pi-broken.yaml")); err != nil {
		t.Fatal(err)
	}

	// The only match is unreadable; an empty YAML document would otherwise
	// parse to a nil config and falsely report a merge.
	built, err := buildMerged("", "pi-*.{json,yaml}", []string{dir, ""})
	if err != nil {
		t.Fatalf("BuildMerged: %v", err)
	}
	if built.HasSnippets {
		t.Errorf("expected has=false for an unreadable YAML snippet, got data=%q", built.Content)
	}
	if len(built.Sources) != 0 {
		t.Errorf("sources = %v, want none", built.Sources)
	}
}

func TestBuildMergedMarshalError(t *testing.T) {
	dir := t.TempDir()
	writeSnippet(t, dir, "opencode-inf.yaml", "v: !!float .inf\n")

	built, err := buildMerged("", "opencode-*", []string{dir, ""})
	if err == nil {
		t.Fatal("expected marshal error for a non-finite float, got nil")
	}
	if built.HasSnippets {
		t.Error("expected has=false when marshaling fails")
	}
	if built.Content != nil || built.Sources != nil {
		t.Errorf("expected nil data and sources on error, got data=%v sources=%v", built.Content, built.Sources)
	}
}

func TestScanMirrorSkipsUnreadableEntries(t *testing.T) {
	user := t.TempDir()
	dest := t.TempDir()
	testutil.WriteFile(t, user, "ok.json", `{"ok": 1}`)

	locked := filepath.Join(user, "locked")
	if err := os.MkdirAll(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	secretFile := filepath.Join(locked, "secret.json")
	testutil.WriteFile(t, locked, "secret.json", `{"s": 1}`)
	noread := filepath.Join(user, "noread.json")
	testutil.WriteFile(t, user, "noread.json", `{}`)

	// Deny the two reads through the project guard the walk reads with: chmod
	// 000 no longer denies once the suite runs as uid 0.
	restore := projectguard.Install(nil, map[string]projectguard.Approval{
		secretFile: {Absent: true},
		noread:     {Absent: true},
	})
	t.Cleanup(restore)

	entries := ScanMirror("opencode*.json*", nil, []string{user, ""}, dest)
	if len(entries) != 1 || entries[0].HostPath != filepath.Join(user, "ok.json") {
		t.Errorf("entries = %+v, want only ok.json", entries)
	}
}

func TestBuildMergedTOMLDeepMergesTOMLSnippets(t *testing.T) {
	dir := t.TempDir()
	writeSnippet(t, dir, "config-a.toml", "model = \"gpt-5\"\n[sandbox_workspace_write]\nnetwork_access = false\n")
	writeSnippet(t, dir, "config-b.toml", "[sandbox_workspace_write]\nnetwork_access = true\nretries = 3\n")

	built, err := buildMerged("/home/dev/.codex/config.toml", "config*.toml", []string{dir, ""})
	if err != nil || !built.HasSnippets {
		t.Fatalf("BuildMerged: has=%v err=%v", built.HasSnippets, err)
	}
	if len(built.Sources) != 2 {
		t.Errorf("sources = %v, want both snippets", built.Sources)
	}
	var merged struct {
		Model   string `toml:"model"`
		Sandbox struct {
			NetworkAccess bool `toml:"network_access"`
			Retries       int  `toml:"retries"`
		} `toml:"sandbox_workspace_write"`
	}
	if err := toml.Unmarshal(built.Content, &merged); err != nil {
		t.Fatalf("output is not TOML: %v\n%s", err, built.Content)
	}
	if merged.Model != "gpt-5" || !merged.Sandbox.NetworkAccess || merged.Sandbox.Retries != 3 {
		t.Errorf("merged = %+v, want model, network_access=true, retries=3", merged)
	}
	if !strings.Contains(string(built.Content), "retries = 3\n") {
		t.Errorf("integers must stay integers in TOML output; got:\n%s", built.Content)
	}
}

func TestBuildMergedJSONPathKeepsJSONOutput(t *testing.T) {
	dir := t.TempDir()
	writeSnippet(t, dir, "settings-a.json", `{"a": 1}`)

	built, err := buildMerged("/home/dev/.claude/settings.json", "settings*.json*", []string{dir, ""})
	if err != nil || !built.HasSnippets {
		t.Fatalf("BuildMerged: has=%v err=%v", built.HasSnippets, err)
	}
	if string(built.Content) != "{\n  \"a\": 1\n}\n" {
		t.Errorf("data = %q, want indented JSON", built.Content)
	}
}

func TestBuildMergedSkipsInvalidTOMLSnippet(t *testing.T) {
	dir := t.TempDir()
	writeSnippet(t, dir, "config-bad.toml", "not = = toml")
	writeSnippet(t, dir, "config-good.toml", "ok = true\n")

	built, err := buildMerged("config.toml", "config*.toml", []string{dir, ""})
	if err != nil || !built.HasSnippets {
		t.Fatalf("BuildMerged: has=%v err=%v", built.HasSnippets, err)
	}
	if len(built.Sources) != 1 || filepath.Base(built.Sources[0]) != "config-good.toml" {
		t.Errorf("sources = %v, want only config-good.toml", built.Sources)
	}
	if string(built.Content) != "ok = true\n" {
		t.Errorf("data = %q, want ok = true", built.Content)
	}
}

func TestDocumentsEqual(t *testing.T) {
	tests := []struct {
		name, path, a, b string
		want             bool
	}{
		{"json differs", "settings.json", `{"a":1}`, `{"a":2}`, false},
		{"json null against empty", "settings.json", `null`, `{}`, true},
		{"json unparsable", "settings.json", `{"a":1}`, `nope`, false},
		{"json unparsable first", "settings.json", `nope`, `{"a":1}`, false},
		{"toml reformatted", "config.toml", "a = 1\n[t]\nx = \"y\"\n", "t = { x = \"y\" }\na = 1\n", true},
		{"toml differs", "config.toml", "a = 1\n", "a = 2\n", false},
		{"toml unparsable", "config.toml", "a = 1\n", "a = = 1", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := DocumentsEqual(tt.path, []byte(tt.a), []byte(tt.b)); got != tt.want {
				t.Errorf("DocumentsEqual = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestBuildMergedOrderAcrossDirs pins the ordered-dirs contract: dirs are merged
// lowest precedence first, so a later dir's snippet overrides an earlier one's.
func TestBuildMergedOrderAcrossDirs(t *testing.T) {
	generic := t.TempDir()
	perSlug := t.TempDir()
	project := t.TempDir()
	writeSnippet(t, generic, "opencode-model.json", `{"model":"g"}`)
	writeSnippet(t, perSlug, "opencode-model.json", `{"model":"s"}`)
	writeSnippet(t, project, "opencode-model.json", `{"model":"p"}`)

	merged, err := buildMerged("", "opencode*.json*", []string{generic, perSlug, project})
	if err != nil || !merged.HasSnippets {
		t.Fatalf("BuildMerged: has=%v err=%v", merged.HasSnippets, err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(merged.Content, &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if parsed["model"] != "p" {
		t.Errorf("model = %v, want the project value p", parsed["model"])
	}
}

// TestScanMirrorPerSlugOverridesGeneric pins that the mirror walks dirs in order,
// so a per-slug file wins over a generic file at the same destination path.
func TestScanMirrorPerSlugOverridesGeneric(t *testing.T) {
	generic := t.TempDir()
	perSlug := t.TempDir()
	dest := t.TempDir()
	testutil.WriteFile(t, generic, "tui.json", `{"theme":"generic"}`)
	testutil.WriteFile(t, perSlug, "tui.json", `{"theme":"slug"}`)

	entries := ScanMirror("opencode*.json*", nil, []string{generic, perSlug}, dest)
	if len(entries) != 1 {
		t.Fatalf("entries = %+v, want one", entries)
	}
	if string(entries[0].Data) != `{"theme":"slug"}` {
		t.Errorf("mirror data = %q, want the per-slug content", entries[0].Data)
	}
}

// TestScanSnippetsSkipsASnippetChangedSinceItsApproval pins that a snippet is
// read through the approval: a changed one is not merged and is recorded.
func TestScanSnippetsSkipsASnippetChangedSinceItsApproval(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "opencode-a.json")
	t.Cleanup(projectguard.Install([]string{dir}, map[string]projectguard.Approval{
		path: projectguard.ApprovalOf([]byte(`{"a": 1}`)),
	}))
	writeSnippet(t, dir, "opencode-a.json", `{"a": 2}`)
	if merged, _, _ := scanSnippets([]string{dir}, "opencode*.json*", "", nil); merged.len() != 0 {
		t.Errorf("merged = %v, want the changed snippet skipped", merged)
	}
	if !errors.Is(projectguard.Violation(), projectguard.ErrNotApproved) {
		t.Errorf("Violation() = %v, want the changed snippet recorded", projectguard.Violation())
	}
}

// TestBuildMergedAcceptsJSON5Comments pins that a JSON5 snippet's comments and
// trailing commas parse through the shared decode path.
func TestBuildMergedAcceptsJSON5Comments(t *testing.T) {
	dir := t.TempDir()
	writeSnippet(t, dir, "opencode-x.json5", "{\n  // a comment\n  \"model\": \"x\",\n}")

	merged, err := buildMerged("", "opencode*.json*", []string{dir, ""})
	if err != nil || !merged.HasSnippets {
		t.Fatalf("BuildMerged: has=%v err=%v", merged.HasSnippets, err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(merged.Content, &parsed); err != nil {
		t.Fatalf("output not valid JSON: %v", err)
	}
	if parsed["model"] != "x" {
		t.Errorf("model = %v, want x", parsed["model"])
	}
}

// TestBuildMergedKeepsASnippetWithAFiniteOutOfRangeWholeNumber pins that a
// finite whole number outside int64/uint64 range still decodes, so a snippet
// carrying one is merged with its other settings rather than skipped.
func TestBuildMergedKeepsASnippetWithAFiniteOutOfRangeWholeNumber(t *testing.T) {
	dir := t.TempDir()
	writeSnippet(t, dir, "opencode-large.json", `{"limit": 1e20, "permission": {"deny": ["Read(.env)"]}}`)

	merged, err := buildMerged("", "opencode*.json*", []string{dir, ""})
	if err != nil || !merged.HasSnippets {
		t.Fatalf("BuildMerged: has=%v err=%v", merged.HasSnippets, err)
	}
	if len(merged.Skipped) != 0 {
		t.Fatalf("Skipped = %v, want the snippet merged", merged.Skipped)
	}
	var parsed map[string]any
	if err := json.Unmarshal(merged.Content, &parsed); err != nil {
		t.Fatalf("output not valid JSON: %v", err)
	}
	if parsed["limit"] != float64(1e20) {
		t.Errorf("limit = %v (%T), want 1e20", parsed["limit"], parsed["limit"])
	}
	permission, _ := parsed["permission"].(map[string]any)
	deny, _ := permission["deny"].([]any)
	if len(deny) != 1 || deny[0] != "Read(.env)" {
		t.Errorf("merged = %s, want the permission restriction kept", merged.Content)
	}
}

// TestBuildMergedDecodesUnknownExtensionAsJSON pins the unknown-extension
// default: a snippet whose extension the format table does not know (a
// settings.json.bak backup the glob still matches) is best-effort parsed as the
// JSON family rather than skipped for having no known format.
func TestBuildMergedDecodesUnknownExtensionAsJSON(t *testing.T) {
	dir := t.TempDir()
	writeSnippet(t, dir, "settings.json.bak", "{\n  // a comment\n  \"model\": \"z\",\n}")

	merged, err := buildMerged("", "settings*.json*", []string{dir, ""})
	if err != nil || !merged.HasSnippets {
		t.Fatalf("BuildMerged: has=%v err=%v", merged.HasSnippets, err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(merged.Content, &parsed); err != nil {
		t.Fatalf("output not valid JSON: %v", err)
	}
	if parsed["model"] != "z" {
		t.Errorf("model = %v, want z", parsed["model"])
	}
}

// TestBuildMergedReadsYAMLSnippet pins that a plain YAML snippet parses and the
// merged output is re-encoded as YAML for a .yaml config path.
func TestBuildMergedReadsYAMLSnippet(t *testing.T) {
	dir := t.TempDir()
	writeSnippet(t, dir, "pi-x.yaml", "model: y\n")

	merged, err := buildMerged("/home/dev/.config/pi/config.yaml", "pi-*", []string{dir, ""})
	if err != nil || !merged.HasSnippets {
		t.Fatalf("BuildMerged: has=%v err=%v", merged.HasSnippets, err)
	}
	var parsed map[string]any
	if err := yaml.Unmarshal(merged.Content, &parsed); err != nil {
		t.Fatalf("output not valid YAML: %v", err)
	}
	if parsed["model"] != "y" {
		t.Errorf("model = %v, want y", parsed["model"])
	}
}

// TestScanSnippetsRefusesAnApprovedSnippetThatIsGone pins that deleting an
// approved snippet, or its whole directory, is recorded for the run to stop on
// rather than silently dropping its settings.
func TestScanSnippetsRefusesAnApprovedSnippetThatIsGone(t *testing.T) {
	for name, gone := range map[string]func(dir string) error{
		"snippet":   func(dir string) error { return os.Remove(filepath.Join(dir, "opencode-a.json")) },
		"directory": os.RemoveAll,
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "opencode")
			writeSnippet(t, dir, "opencode-a.json", `{"a": 1}`)
			restore := projectguard.Install([]string{dir}, map[string]projectguard.Approval{
				filepath.Join(dir, "opencode-a.json"): projectguard.ApprovalOf([]byte(`{"a": 1}`)),
			})
			defer restore()
			if err := gone(dir); err != nil {
				t.Fatal(err)
			}
			scanSnippets([]string{dir}, "opencode*.json*", "", nil)
			if !errors.Is(projectguard.Violation(), projectguard.ErrNotApproved) {
				t.Errorf("Violation() = %v, want the gone snippet recorded", projectguard.Violation())
			}
		})
	}
}

// TestScanSnippetsAcceptsACompleteListing pins that only an approved snippet
// the listing lacks is refused: present snippets, files in subdirectories, and
// files that are no snippet are not.
func TestScanSnippetsAcceptsACompleteListing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "opencode")
	writeSnippet(t, dir, "opencode-a.json", `{"a": 1}`)
	writeSnippet(t, dir, "opencode-b.json", `{"b": 1}`)
	restore := projectguard.Install([]string{dir}, map[string]projectguard.Approval{
		filepath.Join(dir, "opencode-a.json"):         projectguard.ApprovalOf([]byte(`{"a": 1}`)),
		filepath.Join(dir, "opencode-b.json"):         projectguard.ApprovalOf([]byte(`{"b": 1}`)),
		filepath.Join(dir, "plugin", "opencode.json"): projectguard.ApprovalOf([]byte(`{}`)),
		filepath.Join(dir, "notes.md"):                projectguard.ApprovalOf([]byte(`x`)),
	})
	defer restore()
	if merged, _, _ := scanSnippets([]string{dir}, "opencode*.json*", "", nil); merged.len() != 2 {
		t.Errorf("merged = %v, want both approved snippets", merged)
	}
	if projectguard.Violation() != nil {
		t.Errorf("Violation() = %v, want none for a complete listing", projectguard.Violation())
	}
}

// TestScanSnippetsRefusesAfterAFailedListing pins that a listing that failed
// part way does not count its partial entries as present.
func TestScanSnippetsRefusesAfterAFailedListing(t *testing.T) {
	dir := t.TempDir()
	writeSnippet(t, dir, "opencode-a.json", `{"a": 1}`)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	original := readDir
	readDir = func(string) ([]os.DirEntry, error) { return entries, errors.New("partial read") }
	t.Cleanup(func() { readDir = original })
	restore := projectguard.Install([]string{dir}, map[string]projectguard.Approval{
		filepath.Join(dir, "opencode-a.json"): projectguard.ApprovalOf([]byte(`{"a": 1}`)),
	})
	defer restore()
	scanSnippets([]string{dir}, "opencode*.json*", "", nil)
	if !errors.Is(projectguard.Violation(), projectguard.ErrNotApproved) {
		t.Errorf("Violation() = %v, want the unlisted snippet refused", projectguard.Violation())
	}
}

// assertMemberOrder fails unless each of names occurs as a member name in
// content after the one before it: the document lists those object members in
// that order. A member name is a quoted string followed by a colon, so an equal
// value string does not match.
func assertMemberOrder(t *testing.T, content []byte, names ...string) {
	t.Helper()
	position := -1
	for _, name := range names {
		quoted := `"` + name + `":`
		next := strings.Index(string(content[position+1:]), quoted)
		if next < 0 {
			t.Fatalf("member %s missing after offset %d in:\n%s", quoted, position, content)
		}
		position += 1 + next
	}
}

// TestBuildMergedKeepsObjectMemberOrder pins that a JSON-family snippet's object
// members reach the VM config in source order: opencode turns a v1 permission
// object into rules in member order and the last matching rule wins, so a sorted
// object would let `git status` match `git status: allow` instead of `git *: deny`.
func TestBuildMergedKeepsObjectMemberOrder(t *testing.T) {
	cases := map[string]string{
		"opencode-permissions.json": `{"permission": {"bash": {"*": "ask", "git status": "allow", "git *": "deny"}}}`,
		"opencode-permissions.json5": "{\n  // unquoted keys, as in the docs\n  permission: {\n    bash: {\n" +
			"      \"*\": \"ask\",\n      'git status': \"allow\",\n      \"git *\": \"deny\",\n    },\n  },\n}",
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeSnippet(t, dir, name, content)
			merged, err := buildMerged("opencode.jsonc", "opencode*.json*", []string{dir})
			if err != nil {
				t.Fatalf("BuildMerged: %v", err)
			}
			assertMemberOrder(t, merged.Content, "*", "git status", "git *")
		})
	}
}

// TestBuildMergedOrdersAnObjectMergedAcrossLayers pins the order of one object
// merged from two snippets. opencode layers its own config files by appending
// each layer's permission rules (verified on v2.2.5 with a global and a project
// opencode.jsonc), so a key a later snippet sets again moves after the earlier
// snippet's other keys: `*` re-set to deny must come last, or `git status` would
// still match the earlier `git status: allow`.
func TestBuildMergedOrdersAnObjectMergedAcrossLayers(t *testing.T) {
	user, project := t.TempDir(), t.TempDir()
	writeSnippet(t, user, "opencode-permissions.json", `{"permission": {"bash": {"*": "ask", "git *": "deny"}}}`)
	writeSnippet(
		t,
		project,
		"opencode-permissions.json",
		`{"permission": {"bash": {"git status": "allow", "*": "deny"}}}`,
	)
	merged, err := buildMerged("opencode.jsonc", "opencode*.json*", []string{user, project})
	if err != nil {
		t.Fatalf("BuildMerged: %v", err)
	}
	assertMemberOrder(t, merged.Content, "git *", "git status", "*")
	if !strings.Contains(string(merged.Content), `"*": "deny"`) {
		t.Errorf("merged = %s, want the project's value for *", merged.Content)
	}
}

// TestBuildMergedKeepsTheFirstPositionOfADuplicateKey pins that a duplicate key
// keeps its first position and takes its last value, as opencode's JSONC reader
// builds the object.
func TestBuildMergedKeepsTheFirstPositionOfADuplicateKey(t *testing.T) {
	dir := t.TempDir()
	writeSnippet(t, dir, "opencode-a.json", `{"b": 1, "a": 2, "b": 3}`)
	merged, err := buildMerged("opencode.jsonc", "opencode*.json*", []string{dir})
	if err != nil {
		t.Fatalf("BuildMerged: %v", err)
	}
	assertMemberOrder(t, merged.Content, "b", "a")
	if !strings.Contains(string(merged.Content), `"b": 3`) {
		t.Errorf("merged = %s, want the last value of b", merged.Content)
	}
}

// TestBuildMergedKeepsMemberOrderInsideArrays pins source order for objects
// nested in arrays.
func TestBuildMergedKeepsMemberOrderInsideArrays(t *testing.T) {
	dir := t.TempDir()
	writeSnippet(t, dir, "opencode-a.json", `{"list": [{"z": 1, "y": 2}]}`)
	merged, err := buildMerged("opencode.jsonc", "opencode*.json*", []string{dir})
	if err != nil {
		t.Fatalf("BuildMerged: %v", err)
	}
	assertMemberOrder(t, merged.Content, "z", "y")
}

// TestDocumentsEqualComparesJSONMemberOrder pins that a reordered JSON-family
// document differs (its order can change a permission), while YAML and TOML
// documents compare without regard to key order.
func TestDocumentsEqualComparesJSONMemberOrder(t *testing.T) {
	if DocumentsEqual("opencode.jsonc", []byte(`{"a":1,"b":2}`), []byte(`{"b":2,"a":1}`)) {
		t.Error("DocumentsEqual(reordered JSON) = true, want false")
	}
	if !DocumentsEqual("opencode.jsonc", []byte(`{"a":1,"b":2}`), []byte(`{ "a": 1, "b": 2 }`)) {
		t.Error("DocumentsEqual(reformatted JSON) = false, want true")
	}
	if !DocumentsEqual("config.yaml", []byte("a: 1\nb: 2\n"), []byte("b: 2\na: 1\n")) {
		t.Error("DocumentsEqual(reordered YAML) = false, want true")
	}
	if !DocumentsEqual("config.toml", []byte("a = 1\nb = 2\n"), []byte("b = 2\na = 1\n")) {
		t.Error("DocumentsEqual(reordered TOML) = false, want true")
	}
}

// TestBuildMergedTreatsANullSnippetAsEmpty pins that a snippet holding a
// top-level null adds nothing to the merge instead of aborting it.
func TestBuildMergedTreatsANullSnippetAsEmpty(t *testing.T) {
	dir := t.TempDir()
	writeSnippet(t, dir, "opencode-a.json", `null`)
	writeSnippet(t, dir, "opencode-b.json", `{"b": 1}`)
	writeSnippet(t, dir, "opencode-c.json", `null`)
	merged, err := buildMerged("opencode.jsonc", "opencode*.json*", []string{dir})
	if err != nil {
		t.Fatalf("BuildMerged: %v", err)
	}
	if !DocumentsEqual("opencode.jsonc", merged.Content, []byte(`{"b": 1}`)) {
		t.Errorf("merged = %s, want only b", merged.Content)
	}
}

// TestBuildMergedWritesYAMLListsUnchanged pins that YAML lists, also of maps,
// pass through the ordered document unchanged into YAML and TOML output.
func TestBuildMergedWritesYAMLListsUnchanged(t *testing.T) {
	dir := t.TempDir()
	writeSnippet(t, dir, "pi-a.yaml", "list:\n  - b: 1\n    a: 2\n  - plain\n")
	for _, path := range []string{"config.yaml", "config.toml"} {
		merged, err := buildMerged(path, "pi-*.yaml", []string{dir})
		if err != nil {
			t.Fatalf("%s: BuildMerged: %v", path, err)
		}
		want := "list:\n  - a: 2\n    b: 1\n  - plain\n"
		if path == "config.toml" {
			want = "list = [{a = 2, b = 1}, 'plain']\n"
		}
		if !DocumentsEqual(path, merged.Content, []byte(want)) {
			t.Errorf("%s: merged = %s, want %s", path, merged.Content, want)
		}
	}
}

// TestDocumentsEqualTreatsTwoNullDocumentsAsEqual pins that two top-level null
// documents compare equal and differ from a document with keys.
func TestDocumentsEqualTreatsTwoNullDocumentsAsEqual(t *testing.T) {
	if !DocumentsEqual("x.json", []byte("null"), []byte("null")) {
		t.Error("DocumentsEqual(null, null) = false, want true")
	}
	if DocumentsEqual("x.json", []byte("null"), []byte(`{"a":1}`)) {
		t.Error("DocumentsEqual(null, {a:1}) = true, want false")
	}
}

func TestBuildMergedOverridingReadsTheOverrideInPlaceOfTheFile(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	writeSnippet(t, first, "opencode.jsonc", `{"a":1,"b":1}`)
	writeSnippet(t, second, "opencode.jsonc", `{"b":2}`)

	merged, err := BuildMergedOverriding("opencode.jsonc", "opencode*.json*", []string{first, second}, "",
		map[string][]byte{filepath.Join(first, "opencode.jsonc"): []byte(`{"a":9}`)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(merged.Content), `"a": 9`) || !strings.Contains(string(merged.Content), `"b": 2`) {
		t.Fatalf("merged = %s; want the override's a and the later snippet's b", merged.Content)
	}
	if want := []string{filepath.Join(first, "opencode.jsonc"), filepath.Join(second, "opencode.jsonc")}; !slices.Equal(
		merged.Sources, want) {
		t.Fatalf("sources = %v; want each snippet once: %v", merged.Sources, want)
	}
}

func TestBuildMergedOverridingMergesAnUnwrittenSnippetWhereItsNameSorts(t *testing.T) {
	dir := t.TempDir()
	writeSnippet(t, dir, "opencode-a.jsonc", `{"x":"a"}`)
	writeSnippet(t, dir, "opencode-c.jsonc", `{"x":"c"}`)

	merged, err := BuildMergedOverriding("opencode.jsonc", "opencode*.json*", []string{dir}, "",
		map[string][]byte{filepath.Join(dir, "opencode-b.jsonc"): []byte(`{"x":"b","y":1}`)})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		filepath.Join(dir, "opencode-a.jsonc"), filepath.Join(dir, "opencode-b.jsonc"),
		filepath.Join(dir, "opencode-c.jsonc"),
	}
	if diff := cmp.Diff(want, merged.Sources); diff != "" {
		t.Fatalf("sources = %v; want %v (-want +got):\n%s", merged.Sources, want, diff)
	}
	if !strings.Contains(string(merged.Content), `"x": "c"`) || !strings.Contains(string(merged.Content), `"y": 1`) {
		t.Fatalf("merged = %s; want c over b, with b's y", merged.Content)
	}
}

func TestBuildMergedOverridingMergesAnUnwrittenSnippetOfAMissingDirectory(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "agent")

	merged, err := BuildMergedOverriding("opencode.jsonc", "opencode*.json*", []string{missing}, "",
		map[string][]byte{filepath.Join(missing, "opencode.jsonc"): []byte(`{"y":1}`)})

	if err != nil || !merged.HasSnippets {
		t.Fatalf("merged = %+v, err = %v; want the unwritten snippet merged", merged, err)
	}
}

func TestBuildMergedOverridingIgnoresAnOverrideOutsideTheDirectories(t *testing.T) {
	dir := t.TempDir()

	merged, err := BuildMergedOverriding("opencode.jsonc", "opencode*.json*", []string{dir}, "",
		map[string][]byte{filepath.Join(t.TempDir(), "opencode.jsonc"): []byte(`{"y":1}`)})

	if err != nil || merged.HasSnippets || len(merged.Skipped) > 0 {
		t.Fatalf("merged = %+v, err = %v; want no snippet and none skipped", merged, err)
	}
}

func TestVirtualEntryIsAFileWithoutInfo(t *testing.T) {
	entry := virtualEntry("opencode.jsonc")

	if entry.Name() != "opencode.jsonc" || entry.IsDir() || entry.Type() != 0 {
		t.Fatalf("entry = %v %v %v; want a plain unwritten file", entry.Name(), entry.IsDir(), entry.Type())
	}
	if _, err := entry.Info(); err == nil {
		t.Fatal("Info of an unwritten snippet succeeded")
	}
}

func TestBuildMergedOverridingSkipsADirectoryItCannotList(t *testing.T) {
	dir := t.TempDir()
	original := readDir
	t.Cleanup(func() { readDir = original })
	readDir = func(string) ([]os.DirEntry, error) { return nil, os.ErrPermission }

	merged, err := BuildMergedOverriding("opencode.jsonc", "opencode*.json*", []string{dir}, "",
		map[string][]byte{filepath.Join(dir, "opencode.jsonc"): []byte(`{"y":1}`)})

	if err != nil || merged.HasSnippets {
		t.Fatalf("merged = %+v, err = %v; want the unlistable directory skipped, override included", merged, err)
	}
}

func buildMerged(configPath, pattern string, dirs []string) (MergedConfig, error) {
	return BuildMergedWithout(configPath, pattern, dirs, "")
}
