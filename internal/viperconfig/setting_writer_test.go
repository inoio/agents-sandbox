package viperconfig

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/configread"
	"github.com/inoio/agents-sandbox/internal/homeconfig"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

const settingSlug = "widget-bbb"

func TestWriteSettingAtPreservesCaseDistinctPaths(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	testutil.WritePath(t, path, "home:\n  .Codex/auth.json: original.json\n")
	if err := WriteSettingAt(dir, []string{"home", ".codex/auth.json"}, "new.json"); err != nil {
		t.Fatal(err)
	}
	manifest, _, err := homeconfig.ReadHomeFromConfigDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest) != 2 || manifest[".Codex/auth.json"].Source != "original.json" ||
		manifest[".codex/auth.json"].Source != "new.json" {
		t.Fatalf("case-distinct home targets were changed: %+v", manifest)
	}
}

func TestValidateSettingAtDoesNotWrite(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	for _, initial := range []string{"", "# keep this comment\nhome: {}\n"} {
		t.Run(initial, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config.yaml")
			if initial != "" {
				testutil.WritePath(t, path, initial)
			}
			if err := ValidateSettingAtForTarget(
				configpaths.Get(),
				"",
				dir,
				[]string{"home", ".codex/auth.json"},
				"auth.json",
			); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(path)
			if initial == "" {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("validation created a config file: %q, %v", got, err)
				}
			} else if err != nil || string(got) != initial {
				t.Fatalf("validation changed the config: %q, %v", got, err)
			}
		})
	}
}

func TestValidateSettingAtRefusesAnEmptyDirectory(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Chdir(t.TempDir())
	err := ValidateSettingAtForTarget(configpaths.Get(), "", "", []string{"home", ".codex/auth.json"}, "auth.json")
	if err == nil || !strings.Contains(err.Error(), "config dir is empty") {
		t.Fatalf("unresolved config directory: got %v, want an explicit refusal", err)
	}
	if _, statErr := os.Stat("config.yaml"); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("validation touched the working directory: %v", statErr)
	}
}

func TestValidateSettingAtReportsDocumentEditErrors(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	for _, entry := range []struct {
		name, content, message string
	}{
		{"config.json", `{}`, "unsupported config file format"},
		{"config.yaml", "home: [\n", "invalid YAML"},
		{"config.yml", "home: scalar\n", "below a scalar"},
	} {
		t.Run(entry.name+entry.content, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, entry.name)
			testutil.WritePath(t, path, entry.content)
			err := ValidateSettingAtForTarget(
				configpaths.Get(),
				"",
				dir,
				[]string{"home", ".codex/auth.json"},
				"auth.json",
			)
			if err == nil || !strings.Contains(err.Error(), entry.message) {
				t.Fatalf("ValidateSettingAt: got %v, want %q", err, entry.message)
			}
			got, readErr := os.ReadFile(path)
			if readErr != nil || string(got) != entry.content {
				t.Fatalf("validation changed the config: %q, %v", got, readErr)
			}
		})
	}
}

// TestWriteSettingAtReportsPrepareError pins that a segment-keyed write
// returns the document-edit prepare error before touching the file.
func TestWriteSettingAtReportsPrepareError(t *testing.T) {
	dir := t.TempDir()
	testutil.WritePath(t, filepath.Join(dir, "config.json5"), "{home: {}}")
	err := WriteSettingAt(dir, []string{"home", ".codex/auth.json"}, "auth.json")
	if !errors.Is(err, ErrUnsupportedConfigFormat) {
		t.Fatalf("WriteSettingAt error = %v, want ErrUnsupportedConfigFormat", err)
	}
}

func TestWriteSettingAtReportsAWriteFailure(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "not-a-directory")
	testutil.WritePath(t, blocker, "unchanged")
	err := WriteSettingAt(filepath.Join(blocker, "config"), []string{"home", ".codex/auth.json"}, "auth.json")
	if err == nil {
		t.Fatal("writing beneath a regular file succeeded")
	}
	if _, ok := errors.AsType[*os.PathError](err); !ok {
		t.Fatalf("write failure lost its filesystem cause: %v", err)
	}
	got, readErr := os.ReadFile(blocker)
	if readErr != nil || string(got) != "unchanged" {
		t.Fatalf("write failure changed the parent file: %q, %v", got, readErr)
	}
}

func TestWriteSettingAtRefusesAnEditPastTheReadBound(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	original := "# " + strings.Repeat("a", configread.MaxBytes-20) + "\nkey: v\n"
	testutil.WritePath(t, path, original)

	err := WriteSettingAt(dir, []string{"other"}, strings.Repeat("b", 64))

	if !errors.Is(err, configread.ErrTooLarge) {
		t.Fatalf("an edit past the read bound was not refused as too large: %v", err)
	}
	if got, readErr := os.ReadFile(path); readErr != nil || string(got) != original {
		t.Fatalf("the refused edit changed the file: %v", readErr)
	}
}

func TestWriteSettingAtPublishesAnEditOfExactlyTheReadBound(t *testing.T) {
	growth := func(dir, original string) int {
		t.Helper()
		path := filepath.Join(dir, "config.yaml")
		testutil.WritePath(t, path, original)
		if err := WriteSettingAt(dir, []string{"other"}, "v"); err != nil {
			t.Fatalf("an edit of %d bytes was refused: %v", len(original), err)
		}
		written, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return len(written)
	}
	probe := "# a\nkey: v\n"
	added := growth(t.TempDir(), probe) - len(probe)

	written := growth(t.TempDir(), "# "+strings.Repeat("a", configread.MaxBytes-added-len(probe)+1)+"\nkey: v\n")

	if written != configread.MaxBytes {
		t.Fatalf("the edit wrote %d bytes, want exactly the read bound %d", written, configread.MaxBytes)
	}
}

// TestLayerSettingOwnerPrefersProjectLayer pins the precedence order: when the
// project config sets the key, its directory wins even though the lower user
// layers set it too.
func TestLayerSettingOwnerPrefersProjectLayer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{"memory": "2G"})
	testutil.WriteYAML(t, cp.UserSlugConfigDir(settingSlug), "config.yaml", map[string]any{"memory": "4G"})
	testutil.WriteYAML(t, cp.ProjectConfigDir(), "config.yaml", map[string]any{"memory": "8G"})

	dir, ok := LayerSettingOwner(configpaths.Get(), settingSlug, "memory")
	if !ok {
		t.Fatal("LayerSettingOwner reported no owner, want the project layer")
	}
	if dir != cp.ProjectConfigDir() {
		t.Errorf("dir = %q, want the project config dir %q", dir, cp.ProjectConfigDir())
	}
}

// TestLayerSettingOwnerPicksGroupLayer pins that a key only a project group
// layer sets is owned by that group directory, and SettingValue reads its value.
func TestLayerSettingOwnerPicksGroupLayer(t *testing.T) {
	groupDir, _ := withGroupLauncherConfig(t)
	cp := configpaths.Get()
	for _, dir := range []string{cp.UserConfigDir(), groupDir} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{"memory": "2G"})
	testutil.WriteYAML(t, groupDir, "config.yaml", map[string]any{"memory": "4G"})

	dir, ok := LayerSettingOwner(cp, settingSlug, "memory")
	if !ok {
		t.Fatal("LayerSettingOwner reported no owner, want the group layer")
	}
	if dir != groupDir {
		t.Errorf("dir = %q, want the group config dir %q", dir, groupDir)
	}
	value, ok := SettingValue(cp, settingSlug, "memory")
	if !ok || value != "4G" {
		t.Errorf("SettingValue = %v, %v; want 4G from the group layer", value, ok)
	}
}

// TestLayerSettingOwnerInfoReportsLiteralOrNestedOwner pins that owner info
// distinguishes a literal dotted winning key from a nested mapping for both
// non-group and group owners, and reports a missing key as unowned.
func TestLayerSettingOwnerInfoReportsLiteralOrNestedOwner(t *testing.T) {
	t.Run("non-group owner", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		cp := configpaths.Get()
		testutil.WriteFile(t, cp.UserConfigDir(), "config.yaml",
			"memory: 4G\nmemory-autogrow:\n  max: 8G\nmemory-autogrow.enabled: false\n")

		for _, tc := range []struct {
			key, wantDir      string
			wantLiteral, want bool
		}{
			{"memory", cp.UserConfigDir(), false, true},
			{"memory-autogrow.max", cp.UserConfigDir(), false, true},
			{"memory-autogrow.enabled", cp.UserConfigDir(), true, true},
			{"missing", "", false, false},
		} {
			dir, literal, ok := LayerSettingOwnerInfo(cp, settingSlug, tc.key)
			if dir != tc.wantDir || literal != tc.wantLiteral || ok != tc.want {
				t.Errorf(
					"LayerSettingOwnerInfo(%q) = (%q, %v, %v), want (%q, %v, %v)",
					tc.key, dir, literal, ok, tc.wantDir, tc.wantLiteral, tc.want,
				)
			}
		}
	})

	t.Run("group owner", func(t *testing.T) {
		groupDir, _ := withGroupLauncherConfig(t)
		cp := configpaths.Get()
		testutil.WriteFile(t, groupDir, "config.yaml",
			"memory-autogrow:\n  enabled: false\nmemory-autogrow.max: 8G\n")

		for _, tc := range []struct {
			key         string
			wantLiteral bool
		}{
			{"memory-autogrow.enabled", false},
			{"memory-autogrow.max", true},
		} {
			dir, literal, ok := LayerSettingOwnerInfo(cp, settingSlug, tc.key)
			if dir != groupDir || literal != tc.wantLiteral || !ok {
				t.Errorf(
					"LayerSettingOwnerInfo(%q) = (%q, %v, %v), want (%q, %v, true)",
					tc.key, dir, literal, ok, groupDir, tc.wantLiteral,
				)
			}
		}
	})
}

// TestLayerSettingOwnerInfoReportsLiteralDottedPrefix pins that a literal
// dotted key at a prefix or nested inside a mapping marks the resolution
// literal, and reports the resolved value.
func TestLayerSettingOwnerInfoReportsLiteralDottedPrefix(t *testing.T) {
	for _, tc := range []struct {
		name, config, key string
	}{
		{"literal mapping prefix", "a.b:\n  c: x\n", "a.b.c"},
		{"nested literal key", "a:\n  b.c: x\n", "a.b.c"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			cp := configpaths.Get()
			testutil.WriteFile(t, cp.UserConfigDir(), "config.yaml", tc.config)

			dir, literal, ok := LayerSettingOwnerInfo(cp, settingSlug, tc.key)
			if dir != cp.UserConfigDir() || !literal || !ok {
				t.Errorf(
					"LayerSettingOwnerInfo(%q) = (%q, %v, %v), want (%q, true, true)",
					tc.key, dir, literal, ok, cp.UserConfigDir(),
				)
			}
			value, ok := SettingValue(cp, settingSlug, tc.key)
			if !ok || value != "x" {
				t.Errorf("SettingValue(%q) = %v, %v; want x, true", tc.key, value, ok)
			}
		})
	}
}

// TestResolveSourcedSettingMissingKeyReportsNoLiteral pins the not-found return:
// a missing key is neither literal nor found.
func TestResolveSourcedSettingMissingKeyReportsNoLiteral(t *testing.T) {
	if _, literal, ok := resolveSourcedSetting(
		map[string]sourcedSetting{},
		[]string{"memory"},
		false,
	); ok || literal {
		t.Errorf("resolveSourcedSetting missing = (ok %v, literal %v), want both false", ok, literal)
	}
}

// TestLayerSettingOwnerRanksGroupsBetweenGenericAndPerSlug pins the layer
// precedence with a group present: project > per-slug > group > generic.
func TestLayerSettingOwnerRanksGroupsBetweenGenericAndPerSlug(t *testing.T) {
	groupDir, projectRoot := withGroupLauncherConfig(t)
	cp := configpaths.Get()
	dirs := []string{cp.UserConfigDir(), groupDir, cp.UserSlugConfigDir(settingSlug)}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	projectDir := filepath.Join(projectRoot, configpaths.ProjectConfigDir)
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{"memory": "2G"})
	testutil.WriteYAML(t, groupDir, "config.yaml", map[string]any{"memory": "4G"})
	testutil.WriteYAML(t, cp.UserSlugConfigDir(settingSlug), "config.yaml", map[string]any{"memory": "6G"})
	testutil.WriteYAML(t, projectDir, "config.yaml", map[string]any{"memory": "8G"})

	assertOwner := func(want string) {
		t.Helper()
		dir, ok := LayerSettingOwner(cp, settingSlug, "memory")
		if !ok {
			t.Fatalf("LayerSettingOwner reported no owner, want %q", want)
		}
		if dir != want {
			t.Errorf("dir = %q, want %q", dir, want)
		}
	}

	assertOwner(cp.ProjectConfigDir())
	if err := os.Remove(filepath.Join(projectDir, "config.yaml")); err != nil {
		t.Fatal(err)
	}
	assertOwner(cp.UserSlugConfigDir(settingSlug))
	if err := os.Remove(filepath.Join(cp.UserSlugConfigDir(settingSlug), "config.yaml")); err != nil {
		t.Fatal(err)
	}
	assertOwner(groupDir)
}

// TestLayerSettingOwnerPicksUserSlugLayer pins that a key only the per-slug user
// layer sets resolves to that layer, not the generic user layer that lacks it.
func TestLayerSettingOwnerPicksUserSlugLayer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{"cpus": 2})
	testutil.WriteYAML(t, cp.UserSlugConfigDir(settingSlug), "config.yaml", map[string]any{"memory": "4G"})
	testutil.WriteYAML(t, cp.ProjectConfigDir(), "config.yaml", map[string]any{"tmp-size": "1G"})

	dir, ok := LayerSettingOwner(configpaths.Get(), settingSlug, "memory")
	if !ok {
		t.Fatal("LayerSettingOwner reported no owner, want the per-slug user layer")
	}
	if dir != cp.UserSlugConfigDir(settingSlug) {
		t.Errorf("dir = %q, want the per-slug user config dir %q", dir, cp.UserSlugConfigDir(settingSlug))
	}
}

// TestLayerSettingOwnerPicksGenericUserLayer pins that the generic user layer is
// the owner when it is the only one setting the key.
func TestLayerSettingOwnerPicksGenericUserLayer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{"memory": "2G"})
	testutil.WriteYAML(t, cp.UserSlugConfigDir(settingSlug), "config.yaml", map[string]any{"cpus": 2})

	dir, ok := LayerSettingOwner(configpaths.Get(), settingSlug, "memory")
	if !ok {
		t.Fatal("LayerSettingOwner reported no owner, want the generic user layer")
	}
	if dir != cp.UserConfigDir() {
		t.Errorf("dir = %q, want the generic user config dir %q", dir, cp.UserConfigDir())
	}
}

// TestLayerSettingOwnerNone pins that no owner is reported when no file layer
// sets the key.
func TestLayerSettingOwnerNone(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{"cpus": 2})
	testutil.WriteYAML(t, cp.ProjectConfigDir(), "config.yaml", map[string]any{"tmp-size": "1G"})

	dir, ok := LayerSettingOwner(configpaths.Get(), settingSlug, "memory")
	if ok {
		t.Fatalf("LayerSettingOwner = %q, true; want no owner", dir)
	}
}

// TestLayerSettingOwnerEmptySlugSkipsSlugLayer pins that an empty slug does not
// consult the per-slug user layer, matching ConfigLayers.
func TestLayerSettingOwnerEmptySlugSkipsSlugLayer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{"cpus": 2})

	dir, ok := LayerSettingOwner(configpaths.Get(), "", "memory")
	if ok {
		t.Fatalf("LayerSettingOwner = %q, true; want no owner", dir)
	}
}

// TestLayerSettingOwnerNestedKey pins that a dotted key resolves through nested
// mappings in a file layer.
func TestLayerSettingOwnerNestedKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.UserConfigDir(), "config.yaml", "network:\n  profile: private\n")

	dir, ok := LayerSettingOwner(configpaths.Get(), "", "network.profile")
	if !ok {
		t.Fatal("LayerSettingOwner reported no owner for a nested key")
	}
	if dir != cp.UserConfigDir() {
		t.Errorf("dir = %q, want %q", dir, cp.UserConfigDir())
	}
}

// TestLayerSettingOwnerLiteralDottedKey pins that a literal dotted key resolves
// like the nested mapping viper reads it as, so an accepted raise is written to
// the layer that actually owns the effective value.
func TestLayerSettingOwnerLiteralDottedKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.UserConfigDir(), "config.yaml", "memory-autogrow.max: 12G\n")

	dir, ok := LayerSettingOwner(configpaths.Get(), "", "memory-autogrow.max")
	if !ok {
		t.Fatal("LayerSettingOwner reported no owner for a literal dotted key")
	}
	if dir != cp.UserConfigDir() {
		t.Errorf("dir = %q, want %q", dir, cp.UserConfigDir())
	}
	value, ok := SettingValue(configpaths.Get(), "", "memory-autogrow.max")
	if !ok || value != "12G" {
		t.Errorf("SettingValue(memory-autogrow.max) = %v, %v; want 12G", value, ok)
	}
}

// TestLayerSettingOwnerKeepsANilPlaceholder pins that a bare `memory:` (an
// explicit null placeholder) still counts as the layer setting the key: viper's
// normalization drops nil values, so the raw decoding is the fallback that keeps
// an accepted raise from being written into a shadowed lower layer.
func TestLayerSettingOwnerKeepsANilPlaceholder(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.UserConfigDir(), "config.yaml", "memory:\n")

	dir, ok := LayerSettingOwner(configpaths.Get(), "", "memory")
	if !ok || dir != cp.UserConfigDir() {
		t.Errorf("LayerSettingOwner = %q, %v; want the layer holding the null placeholder", dir, ok)
	}
	value, ok := SettingValue(configpaths.Get(), "", "memory")
	if !ok || value != nil {
		t.Errorf("SettingValue(memory) = %v, %v; want the null placeholder", value, ok)
	}
}

// TestLayerSettingOwnerFollowsLiteralDottedMergePrecedence pins the mixed-layer
// rule: a lower layer's literal dotted key shadows a higher layer's nested path
// in the launcher's viper merge, so the lower layer is the write target. Writing
// there changes what the next resolution reads back.
func TestLayerSettingOwnerFollowsLiteralDottedMergePrecedence(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX", "")
	t.Setenv("AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED", "")
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.UserConfigDir(), "config.yaml", "memory-autogrow.max: 4G\n")
	testutil.WriteFile(t, cp.UserSlugConfigDir(settingSlug), "config.yaml", "memory-autogrow:\n  max: 6G\n")

	dir, ok := LayerSettingOwner(configpaths.Get(), settingSlug, "memory-autogrow.max")
	if !ok || dir != cp.UserConfigDir() {
		t.Errorf(
			"LayerSettingOwner = %q, %v; want the generic user layer whose literal key wins",
			dir, ok,
		)
	}
	if value, ok := SettingValue(configpaths.Get(), settingSlug, "memory-autogrow.max"); !ok || value != "4G" {
		t.Errorf("SettingValue = %v, %v; want the effective literal 4G", value, ok)
	}

	if err := WriteSetting(dir, "memory-autogrow.max", "8G"); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}
	if value, ok := SettingValue(configpaths.Get(), settingSlug, "memory-autogrow.max"); !ok || value != "8G" {
		t.Errorf("SettingValue after write = %v, %v; want 8G", value, ok)
	}
	resolver, err := NewResolver(nil, configpaths.Get(), settingSlug)
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if resolver.cfg.MemoryAutogrow.Max != "8G" {
		t.Errorf("resolved memory-autogrow.max = %q, want 8G", resolver.cfg.MemoryAutogrow.Max)
	}
}

// TestLayerSettingOwnerKeepsAMappingAgainstAHigherNullLayer pins viper's merge
// of a null over a mapping: the null does not replace the accumulated mapping,
// so the mapping keeps its value and provenance and the resolver reads the
// higher ceiling rather than a lower one.
func TestLayerSettingOwnerKeepsAMappingAgainstAHigherNullLayer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX", "")
	t.Setenv("AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED", "")
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{
		"memory-autogrow": map[string]any{"max": "12G"},
	})
	testutil.WriteFile(t, cp.ProjectConfigDir(), "config.yaml", "memory-autogrow:\n")

	dir, ok := LayerSettingOwner(configpaths.Get(), settingSlug, "memory-autogrow.max")
	if !ok || dir != cp.UserConfigDir() {
		t.Errorf(
			"LayerSettingOwner = %q, %v; want the generic user layer that holds the mapping",
			dir, ok,
		)
	}
	if value, ok := SettingValue(configpaths.Get(), settingSlug, "memory-autogrow.max"); !ok || value != "12G" {
		t.Errorf("SettingValue = %v, %v; want the mapping's 12G kept under the higher null", value, ok)
	}
	resolver, err := NewResolver(nil, configpaths.Get(), settingSlug)
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if resolver.cfg.MemoryAutogrow.Max != "12G" {
		t.Errorf("resolved memory-autogrow.max = %q, want the mapped 12G", resolver.cfg.MemoryAutogrow.Max)
	}
}

// TestLayerSettingOwnerPrefersAResolvingNestedValueOverALowerNilLiteral pins
// that a null placeholder does not shadow a higher nested value viper resolves:
// the higher layer owns the key, so a write lands where the next launch reads
// it.
func TestLayerSettingOwnerPrefersAResolvingNestedValueOverALowerNilLiteral(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX", "")
	t.Setenv("AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED", "")
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.UserConfigDir(), "config.yaml", "memory-autogrow.enabled:\n")
	testutil.WriteFile(t, cp.UserSlugConfigDir(settingSlug), "config.yaml", "memory-autogrow:\n  enabled: false\n")

	dir, ok := LayerSettingOwner(configpaths.Get(), settingSlug, "memory-autogrow.enabled")
	if !ok || dir != cp.UserSlugConfigDir(settingSlug) {
		t.Errorf(
			"LayerSettingOwner = %q, %v; want the resolving per-slug layer",
			dir, ok,
		)
	}
	if value, ok := SettingValue(configpaths.Get(), settingSlug, "memory-autogrow.enabled"); !ok || value != false {
		t.Errorf("SettingValue = %v, %v; want the resolved false", value, ok)
	}

	if err := WriteSetting(dir, "memory-autogrow.enabled", true); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}
	resolver, err := NewResolver(nil, configpaths.Get(), settingSlug)
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if !resolver.cfg.MemoryAutogrow.Enabled {
		t.Error("resolved memory-autogrow.enabled = false; want the accepted enable")
	}
}

// TestLayerSettingOwnerFindsALiteralDottedNilPlaceholder pins the raw fallback
// for an explicit null literal key: the higher per-slug layer owns the switch,
// so accepting the enable writes over its placeholder rather than into a
// generic value the null would keep shadowing.
func TestLayerSettingOwnerFindsALiteralDottedNilPlaceholder(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX", "")
	t.Setenv("AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED", "")
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.UserConfigDir(), "config.yaml", "memory-autogrow.enabled: false\n")
	testutil.WriteFile(t, cp.UserSlugConfigDir(settingSlug), "config.yaml", "memory-autogrow.enabled:\n")

	dir, ok := LayerSettingOwner(configpaths.Get(), settingSlug, "memory-autogrow.enabled")
	if !ok || dir != cp.UserSlugConfigDir(settingSlug) {
		t.Errorf(
			"LayerSettingOwner = %q, %v; want the per-slug layer holding the null placeholder",
			dir, ok,
		)
	}
	if value, ok := SettingValue(configpaths.Get(), settingSlug, "memory-autogrow.enabled"); !ok || value != nil {
		t.Errorf("SettingValue = %v, %v; want the null placeholder", value, ok)
	}

	if err := WriteSetting(dir, "memory-autogrow.enabled", true); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}
	resolver, err := NewResolver(nil, configpaths.Get(), settingSlug)
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if !resolver.cfg.MemoryAutogrow.Enabled {
		t.Error("resolved memory-autogrow.enabled = false; want the accepted enable")
	}
}

// TestLayerSettingOwnerMatchesKeyCaseInsensitively pins that the owner scan
// finds a key however it is spelled, at every level of a dotted key: viper
// resolves `memory` from a `Memory:` entry and `network.profile` from a
// `Network:` / `Profile:` pair, so the layer must be reported as the owner or
// an accepted raise would be written to a lower-precedence layer and silently
// lose. The project layer's `Memory:` owns `memory` over the lower per-slug
// user layer's `memory:`, and its differently-cased nested key owns
// `network.profile`.
func TestLayerSettingOwnerMatchesKeyCaseInsensitively(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.UserSlugConfigDir(settingSlug), "config.yaml", "memory: 4G\n")
	testutil.WriteFile(t, cp.ProjectConfigDir(), "config.yaml", "Network:\n  Profile: private\nMemory: 8G\n")

	dir, ok := LayerSettingOwner(configpaths.Get(), settingSlug, "memory")
	if !ok || dir != cp.ProjectConfigDir() {
		t.Errorf("LayerSettingOwner(memory) = %q, %v; want the project config dir %q", dir, ok, cp.ProjectConfigDir())
	}
	dir, ok = LayerSettingOwner(configpaths.Get(), settingSlug, "network.profile")
	if !ok || dir != cp.ProjectConfigDir() {
		t.Errorf(
			"LayerSettingOwner(network.profile) = %q, %v; want the project config dir %q",
			dir,
			ok,
			cp.ProjectConfigDir(),
		)
	}
}

// TestLayerSettingOwnerReadsEveryFormat pins that the owner scan parses YAML,
// JSON, and JSON5 layers alike.
func TestLayerSettingOwnerReadsEveryFormat(t *testing.T) {
	for _, tc := range []struct {
		name    string
		ext     string
		content string
	}{
		{name: "json", ext: ".json", content: `{"memory": "8G"}`},
		{name: "jsonc", ext: ".jsonc", content: "{\n  // a comment\n  \"memory\": \"8G\",\n}\n"},
		{name: "json5", ext: ".json5", content: "{memory: '8G',}"},
		{name: "yml", ext: ".yml", content: "memory: 8G\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			cp := configpaths.Get()
			testutil.WriteFile(t, cp.ProjectConfigDir(), "config"+tc.ext, tc.content)

			dir, ok := LayerSettingOwner(configpaths.Get(), settingSlug, "memory")
			if !ok {
				t.Fatal("LayerSettingOwner reported no owner")
			}
			if dir != cp.ProjectConfigDir() {
				t.Errorf("dir = %q, want %q", dir, cp.ProjectConfigDir())
			}
		})
	}
}

// TestLayerSettingOwnerSkipsUnreadableLayers pins that an unparseable higher
// layer is skipped rather than aborting resolution, so a lower file layer that
// sets the key still wins.
func TestLayerSettingOwnerSkipsUnreadableLayers(t *testing.T) {
	for _, tc := range []struct {
		name    string
		ext     string
		content string
	}{
		{name: "yaml", ext: ".yaml", content: "memory: [unclosed\n"},
		{name: "json", ext: ".json", content: `{"memory": `},
		{name: "json5", ext: ".json5", content: "{memory: }"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			cp := configpaths.Get()
			testutil.WriteFile(t, cp.ProjectConfigDir(), "config"+tc.ext, tc.content)
			testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{"memory": "2G"})

			dir, ok := LayerSettingOwner(configpaths.Get(), settingSlug, "memory")
			if !ok {
				t.Fatal("LayerSettingOwner reported no owner")
			}
			if dir != cp.UserConfigDir() {
				t.Errorf("dir = %q, want the user config dir %q", dir, cp.UserConfigDir())
			}
		})
	}
}

// TestLayerSettingOwnerSkipsUnreadableFile pins that a config path that cannot
// be read (a directory named like the config file) is skipped.
func TestLayerSettingOwnerSkipsUnreadableFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	if err := os.Mkdir(filepath.Join(cp.ProjectConfigDir(), "config.yaml"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{"memory": "2G"})

	dir, ok := LayerSettingOwner(configpaths.Get(), settingSlug, "memory")
	if !ok {
		t.Fatal("LayerSettingOwner reported no owner")
	}
	if dir != cp.UserConfigDir() {
		t.Errorf("dir = %q, want the user config dir %q", dir, cp.UserConfigDir())
	}
}

// TestLayerSettingOwnerSkipsPartiallyParsedLayer pins the parse-error guard:
// yaml.v3 populates earlier keys before a later error, so a layer that errors
// after setting the key must still be skipped rather than treating the partial
// map as complete.
func TestLayerSettingOwnerSkipsPartiallyParsedLayer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.ProjectConfigDir(), "config.yaml", "memory: 4G\nx: !!int notanint\n")
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{"memory": "2G"})

	dir, ok := LayerSettingOwner(configpaths.Get(), settingSlug, "memory")
	if !ok {
		t.Fatal("LayerSettingOwner reported no owner")
	}
	if dir != cp.UserConfigDir() {
		t.Errorf("dir = %q, want the user config dir %q", dir, cp.UserConfigDir())
	}
}

// TestSettingValueReadsTheOwnerLayer pins that the re-read returns the value of
// the highest-precedence file layer that sets the key, and reports a missing key
// as not found rather than a zero value.
func TestSettingValueReadsTheOwnerLayer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{"memory": "8G"})
	testutil.WriteYAML(t, cp.ProjectConfigDir(), "config.yaml", map[string]any{"memory": "12G"})

	value, ok := SettingValue(configpaths.Get(), settingSlug, "memory")
	if !ok {
		t.Fatal("SettingValue reported no value, want the project layer's")
	}
	if value != "12G" {
		t.Errorf("SettingValue(memory) = %v, want 12G", value)
	}
	if value, ok := SettingValue(configpaths.Get(), settingSlug, "cpus"); ok {
		t.Errorf("SettingValue(cpus) = %v, true; want not found", value)
	}
}

// TestWriteSettingCreatesConfigFile pins that an empty directory gains a
// config.yaml the resolver reads back.
func TestWriteSettingCreatesConfigFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserSlugConfigDir(settingSlug)

	if err := WriteSetting(dir, "memory", "8G"); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "config.yaml")); err != nil {
		t.Fatalf("config.yaml not created: %v", err)
	}

	r, err := NewResolver(nil, configpaths.Get(), settingSlug)
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if r.cfg.Memory != "8G" {
		t.Errorf("Memory = %q, want 8G", r.cfg.Memory)
	}
}

// TestWriteSettingPreservesUnrelatedKeyAndComments pins the format-preserving
// contract: an existing key keeps its value, and both a top-of-file comment and
// a comment attached to another key survive the edit.
func TestWriteSettingPreservesUnrelatedKeyAndComments(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, dir, "config.yaml", "# top comment\ncpus: 2 # trailing comment\n")

	if err := WriteSetting(dir, "memory", "8G"); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}

	got := readTestFile(t, filepath.Join(dir, "config.yaml"))
	if !strings.Contains(got, "# top comment") {
		t.Errorf("top-of-file comment lost:\n%s", got)
	}
	if !strings.Contains(got, "# trailing comment") {
		t.Errorf("attached comment lost:\n%s", got)
	}
	parsed := parseYAMLMap(t, got)
	if parsed["cpus"] != 2 {
		t.Errorf("cpus = %v, want 2", parsed["cpus"])
	}
	if parsed["memory"] != "8G" {
		t.Errorf("memory = %v, want 8G", parsed["memory"])
	}
}

// TestWriteSettingReplacesValueUnderExistingKeySpelling pins the other half of
// the case-insensitivity contract: editing an existing `Memory:` key replaces
// its value in place, keeping the user's spelling, and the resolver then reads
// the replaced value.
func TestWriteSettingReplacesValueUnderExistingKeySpelling(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, dir, "config.yaml", "Memory: 2G # keep me\n")

	if err := WriteSetting(dir, "memory", "8G"); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}

	got := readTestFile(t, filepath.Join(dir, "config.yaml"))
	if !strings.Contains(got, "Memory:") {
		t.Errorf("key spelling changed; want `Memory:` preserved:\n%s", got)
	}
	if strings.Contains(got, "memory:") {
		t.Errorf("added a second lowercased key instead of replacing `Memory:`:\n%s", got)
	}
	if !strings.Contains(got, "# keep me") {
		t.Errorf("comment on the overwritten key lost:\n%s", got)
	}
	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if r.cfg.Memory != "8G" {
		t.Errorf("resolved Memory = %q, want 8G", r.cfg.Memory)
	}
}

// TestWriteSettingReplacesLiteralDottedKey pins that a key stored with a literal
// dotted name is the entry the edit replaces, as viper resolves it, instead of
// adding a nested mapping beside it that the literal key would shadow.
func TestWriteSettingReplacesLiteralDottedKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, dir, "config.yaml", "memory-autogrow.max: 4G # keep me\n")

	if err := WriteSetting(dir, "memory-autogrow.max", "6G"); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}

	got := readTestFile(t, filepath.Join(dir, "config.yaml"))
	if !strings.Contains(got, "memory-autogrow.max: 6G") {
		t.Errorf("literal dotted key not replaced:\n%s", got)
	}
	if strings.Contains(got, "memory-autogrow:") {
		t.Errorf("added a nested mapping beside the literal key:\n%s", got)
	}
	if !strings.Contains(got, "# keep me") {
		t.Errorf("comment on the overwritten key lost:\n%s", got)
	}
	value, ok := SettingValue(configpaths.Get(), "", "memory-autogrow.max")
	if !ok || value != "6G" {
		t.Errorf("SettingValue(memory-autogrow.max) = %v, %v; want 6G", value, ok)
	}
}

// TestWriteSettingForTargetWritesLiteralOverride pins the literal override
// shape: a literal winner in another directory makes the target create a
// top-level literal dotted entry, replace an existing literal spelling
// case-insensitively, and add the literal entry beside an existing nested
// mapping.
func TestWriteSettingForTargetWritesLiteralOverride(t *testing.T) {
	for _, tc := range []struct {
		name, ownerConfig, targetConfig, want string
	}{
		{
			name:        "empty target creates literal key",
			ownerConfig: "memory-autogrow.enabled: false\n",
			want:        "memory-autogrow.enabled: true\n",
		},
		{
			name:         "replaces literal key case-insensitively",
			targetConfig: "Memory-Autogrow.Enabled: false\n",
			want:         "Memory-Autogrow.Enabled: true\n",
		},
		{
			name:         "adds literal key beside nested mapping",
			ownerConfig:  "memory-autogrow.enabled: false\n",
			targetConfig: "memory-autogrow:\n  enabled: false\n",
			want:         "memory-autogrow:\n  enabled: false\nmemory-autogrow.enabled: true\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			cp := configpaths.Get()
			ownerDir := cp.UserConfigDir()
			targetDir := cp.UserSlugConfigDir(settingSlug)
			if tc.ownerConfig != "" {
				testutil.WriteFile(t, ownerDir, "config.yaml", tc.ownerConfig)
			}
			if tc.targetConfig != "" {
				testutil.WriteFile(t, targetDir, "config.yaml", tc.targetConfig)
			}

			if err := WriteSettingForTarget(cp, settingSlug, targetDir, "memory-autogrow.enabled", true); err != nil {
				t.Fatalf("WriteSettingForTarget: %v", err)
			}

			if got := readTestFile(t, filepath.Join(targetDir, "config.yaml")); got != tc.want {
				t.Errorf("config = %q, want %q", got, tc.want)
			}
			value, ok := SettingValue(cp, settingSlug, "memory-autogrow.enabled")
			if !ok || value != true {
				t.Errorf("SettingValue(memory-autogrow.enabled) = %v, %v; want true", value, ok)
			}
		})
	}
}

// TestWriteSettingForTargetPicksLiteralOverrideShape pins the shared override
// writer: a literal owner in another directory gets a literal dotted override,
// while a nested owner, the owner writing its own file, and an unowned key keep
// nested writes.
func TestWriteSettingForTargetPicksLiteralOverrideShape(t *testing.T) {
	for _, tc := range []struct {
		name, ownerConfig, want string
		targetOwnerDir          bool
	}{
		{
			name:        "literal owner in another dir",
			ownerConfig: "memory-autogrow.enabled: false\n",
			want:        "memory-autogrow.enabled: true\n",
		},
		{
			name:        "nested owner",
			ownerConfig: "memory-autogrow:\n  enabled: false\n",
			want:        "memory-autogrow:\n  enabled: true\n",
		},
		{
			name:           "owner equals target dir",
			ownerConfig:    "memory-autogrow.enabled: false\n",
			want:           "memory-autogrow.enabled: true\n",
			targetOwnerDir: true,
		},
		{
			name: "no owner",
			want: "memory-autogrow:\n  enabled: true\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			cp := configpaths.Get()
			ownerDir := cp.UserConfigDir()
			targetDir := cp.UserSlugConfigDir(settingSlug)
			if tc.targetOwnerDir {
				targetDir = ownerDir
			}
			if tc.ownerConfig != "" {
				testutil.WriteFile(t, ownerDir, "config.yaml", tc.ownerConfig)
			}

			if err := WriteSettingForTarget(cp, settingSlug, targetDir, "memory-autogrow.enabled", true); err != nil {
				t.Fatalf("WriteSettingForTarget: %v", err)
			}

			if got := readTestFile(t, filepath.Join(targetDir, "config.yaml")); got != tc.want {
				t.Errorf("target config = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestWriteSettingForTargetEditsLiteralPrefixInPlaceInOwnerDir pins that when
// the owner is the target directory, a key under a literal dotted mapping prefix
// is edited in place through that prefix rather than adding a shadowed nested
// mapping.
func TestWriteSettingForTargetEditsLiteralPrefixInPlaceInOwnerDir(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	ownerDir := cp.UserConfigDir()
	testutil.WriteFile(t, ownerDir, "config.yaml", "a.b:\n  c: false\n")

	if err := WriteSettingForTarget(cp, settingSlug, ownerDir, "a.b.c", true); err != nil {
		t.Fatalf("WriteSettingForTarget: %v", err)
	}
	want := "a.b:\n  c: true\n"
	if got := readTestFile(t, filepath.Join(ownerDir, "config.yaml")); got != want {
		t.Errorf("config = %q, want in-place edit %q", got, want)
	}
	if value, ok := SettingValue(cp, settingSlug, "a.b.c"); !ok || value != true {
		t.Errorf("SettingValue(a.b.c) = %v, %v; want true, true", value, ok)
	}
}

// TestWriteSettingCreatesMissingChildUnderLiteralPrefix pins that a write whose
// literal dotted mapping prefix exists but lacks the child creates the child
// beneath that prefix instead of beside it.
func TestWriteSettingCreatesMissingChildUnderLiteralPrefix(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	dir := cp.UserConfigDir()
	testutil.WriteFile(t, dir, "config.yaml", "a.b:\n  d: false\n")

	if err := WriteSetting(dir, "a.b.c", true); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}
	want := "a.b:\n  d: false\n  c: true\n"
	if got := readTestFile(t, filepath.Join(dir, "config.yaml")); got != want {
		t.Errorf("config = %q, want child under literal prefix %q", got, want)
	}
	if value, ok := SettingValue(cp, settingSlug, "a.b.c"); !ok || value != true {
		t.Errorf("SettingValue(a.b.c) = %v, %v; want true, true", value, ok)
	}
}

// TestWriteSettingIgnoresScalarLiteralPrefix pins that a multi-segment literal
// key holding a scalar is not used as the insertion parent: the write creates
// or uses the nested mapping instead of failing beneath the scalar.
func TestWriteSettingIgnoresScalarLiteralPrefix(t *testing.T) {
	for _, tc := range []struct {
		name, original, want string
	}{
		{
			name:     "without nested mapping",
			original: "agents.pi.network: false\n",
			want: "agents.pi.network: false\nagents:\n  pi:\n    network:\n" +
				"      egress-allow: example.com\n",
		},
		{
			name:     "with nested mapping",
			original: "agents.pi.network: false\nagents:\n  pi:\n    network:\n      profile: public\n",
			want: "agents.pi.network: false\nagents:\n  pi:\n    network:\n      profile: public\n" +
				"      egress-allow: example.com\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			cp := configpaths.Get()
			dir := cp.UserConfigDir()
			testutil.WriteFile(t, dir, "config.yaml", tc.original)

			if err := WriteSetting(dir, "agents.pi.network.egress-allow", "example.com"); err != nil {
				t.Fatalf("WriteSetting: %v", err)
			}
			if got := readTestFile(t, filepath.Join(dir, "config.yaml")); got != tc.want {
				t.Errorf("config = %q, want %q", got, tc.want)
			}
			if value, ok := SettingValue(cp, settingSlug, "agents.pi.network.egress-allow"); !ok ||
				value != "example.com" {
				t.Errorf("SettingValue(agents.pi.network.egress-allow) = %v, %v; want example.com, true",
					value, ok)
			}
		})
	}
}

// TestWriteSettingRefusesScalarReachedSegmentBySegment pins that a scalar
// reached segment by segment keeps the descent error rather than being
// replaced; only a literal multi-segment scalar is ignored as a parent.
func TestWriteSettingRefusesScalarReachedSegmentBySegment(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	const original = "agents:\n  pi:\n    network: 5\n"
	testutil.WriteFile(t, dir, "config.yaml", original)

	if err := WriteSetting(dir, "agents.pi.network.egress-allow", "example.com"); err == nil {
		t.Fatal("expected an error descending through a scalar reached segment by segment")
	} else {
		requireWrapped(t, err)
	}
	if got := readTestFile(t, filepath.Join(dir, "config.yaml")); got != original {
		t.Errorf("file changed: %q", got)
	}
}

// TestWriteSettingPrefersLongestLiteralPrefixAtSameDepth pins that when two
// literal prefixes reach the same path depth, the longer literal prefix wins as
// the insertion parent, matching viper's longest-literal-prefix resolution.
func TestWriteSettingPrefersLongestLiteralPrefixAtSameDepth(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	dir := cp.UserConfigDir()
	testutil.WriteFile(t, dir, "config.yaml", "a.b:\n  x: 1\na:\n  b:\n    y: 2\n")

	if err := WriteSetting(dir, "a.b.z", true); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}
	want := "a.b:\n  x: 1\n  z: true\na:\n  b:\n    y: 2\n"
	if got := readTestFile(t, filepath.Join(dir, "config.yaml")); got != want {
		t.Errorf("config = %q, want longer literal prefix edit %q", got, want)
	}
	if value, ok := SettingValue(cp, settingSlug, "a.b.z"); !ok || value != true {
		t.Errorf("SettingValue(a.b.z) = %v, %v; want true, true", value, ok)
	}
}

// TestWriteSettingFallsBackToShorterLiteralPrefix pins that when a longer
// literal prefix cannot resolve the remaining path, the edit follows the
// shorter literal prefix viper resolves instead.
func TestWriteSettingFallsBackToShorterLiteralPrefix(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	dir := cp.UserConfigDir()
	testutil.WriteFile(t, dir, "config.yaml", "a.b:\n  d: false\na:\n  b.c: false\n")

	if err := WriteSetting(dir, "a.b.c", true); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}
	want := "a.b:\n  d: false\na:\n  b.c: true\n"
	if got := readTestFile(t, filepath.Join(dir, "config.yaml")); got != want {
		t.Errorf("config = %q, want shorter literal prefix edit %q", got, want)
	}
	if value, ok := SettingValue(cp, settingSlug, "a.b.c"); !ok || value != true {
		t.Errorf("SettingValue(a.b.c) = %v, %v; want true, true", value, ok)
	}
}

// TestWriteSettingForTargetReplacesLiteralKeyWhenKeyUnowned pins that with no
// owner the target's existing literal dotted key is replaced in place rather
// than left inert beside a new nested mapping.
func TestWriteSettingForTargetReplacesLiteralKeyWhenKeyUnowned(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	targetDir := t.TempDir()
	testutil.WriteFile(t, targetDir, "config.yaml", "a.b: false\n")

	if err := WriteSettingForTarget(cp, settingSlug, targetDir, "a.b", true); err != nil {
		t.Fatalf("WriteSettingForTarget: %v", err)
	}
	if got, want := readTestFile(t, filepath.Join(targetDir, "config.yaml")), "a.b: true\n"; got != want {
		t.Errorf("config = %q, want literal %q", got, want)
	}
}

// TestWriteSettingForTargetKeepsNestedWriteBesideLiteralNull pins that a
// nested group winner writes the nested mapping path even when the per-slug
// target holds an inert literal dotted null: the null stays untouched, and a
// higher project nested value still resolves instead of being shadowed by a
// literal per-slug value.
func TestWriteSettingForTargetKeepsNestedWriteBesideLiteralNull(t *testing.T) {
	groupDir, projectRoot := withGroupLauncherConfig(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_NETWORK_PROFILE")
	cp := configpaths.Get()
	testutil.WriteFile(t, groupDir, "config.yaml",
		"network:\n  profile: public\n  egress-allow:\n    - example.com\n")
	perSlugDir := cp.UserSlugConfigDir(settingSlug)
	if err := os.MkdirAll(perSlugDir, 0o750); err != nil {
		t.Fatalf("MkdirAll(%q): %v", perSlugDir, err)
	}
	testutil.WriteFile(t, perSlugDir, "config.yaml", "network.profile: null\n")

	if err := WriteSettingForTarget(cp, settingSlug, perSlugDir, "network.profile", "none"); err != nil {
		t.Fatalf("WriteSettingForTarget: %v", err)
	}
	got := readTestFile(t, filepath.Join(perSlugDir, "config.yaml"))
	parsed := parseYAMLMap(t, got)
	if value, ok := parsed["network.profile"]; !ok || value != nil {
		t.Errorf("literal null entry = %v, present=%v; want it left inert as null:\n%s", value, ok, got)
	}
	network, ok := parsed["network"].(map[string]any)
	if !ok || network["profile"] != "none" {
		t.Errorf("nested network.profile = %v; want nested none:\n%s", parsed["network"], got)
	}
	if value, ok := SettingValue(cp, settingSlug, "network.profile"); !ok || value != "none" {
		t.Errorf("SettingValue before project layer = %v, %v; want none", value, ok)
	}

	projectDir := filepath.Join(projectRoot, configpaths.ProjectConfigDir)
	testutil.WriteFile(t, projectDir, "config.yaml", "network:\n  profile: private\n")
	if value, ok := SettingValue(cp, settingSlug, "network.profile"); !ok || value != "private" {
		t.Errorf("SettingValue after project nested value = %v, %v; want private", value, ok)
	}
}

// TestWriteSettingForTargetReplacesLiteralPlaceholderForLiteralWinner pins
// that a literal owner keeps its existing shape: the literal entry is replaced
// in place rather than adding a nested mapping.
func TestWriteSettingForTargetReplacesLiteralPlaceholderForLiteralWinner(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.UserConfigDir(), "config.yaml", "memory-autogrow.enabled: false\n")
	targetDir := cp.UserSlugConfigDir(settingSlug)
	testutil.WriteFile(t, targetDir, "config.yaml", "memory-autogrow.enabled: null\n")

	if err := WriteSettingForTarget(cp, settingSlug, targetDir, "memory-autogrow.enabled", true); err != nil {
		t.Fatalf("WriteSettingForTarget: %v", err)
	}
	if got, want := readTestFile(
		t,
		filepath.Join(targetDir, "config.yaml"),
	), "memory-autogrow.enabled: true\n"; got != want {
		t.Errorf("target config = %q, want literal %q", got, want)
	}
}

// TestSettingWriteLeavesNull pins that the pending-write probe reports a
// retained explicit null only when the edit leaves one in the resulting file.
func TestSettingWriteLeavesNull(t *testing.T) {
	for _, tc := range []struct {
		name, groupConfig, targetConfig string
		want                            bool
	}{
		{
			name:         "nested write leaves literal dotted null",
			groupConfig:  "network:\n  profile: public\n",
			targetConfig: "network.profile: null\n",
			want:         true,
		},
		{
			name:         "nested write replaces nested null",
			groupConfig:  "network:\n  profile: public\n",
			targetConfig: "network:\n  profile: null\n",
			want:         false,
		},
		{
			name:         "plain nested write has no null",
			groupConfig:  "network:\n  profile: public\n",
			targetConfig: "memory: 4G\n",
			want:         false,
		},
		{
			name:         "literal write leaves nested null",
			groupConfig:  "network.profile: public\n",
			targetConfig: "network:\n  profile: null\n",
			want:         true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			groupDir, _ := withGroupLauncherConfig(t)
			testutil.UnsetEnv(t, "AGENTS_SANDBOX_NETWORK_PROFILE")
			cp := configpaths.Get()
			testutil.WriteFile(t, groupDir, "config.yaml", tc.groupConfig)
			targetDir := cp.UserSlugConfigDir(settingSlug)
			if err := os.MkdirAll(targetDir, 0o750); err != nil {
				t.Fatalf("MkdirAll(%q): %v", targetDir, err)
			}
			testutil.WriteFile(t, targetDir, "config.yaml", tc.targetConfig)

			got, err := SettingWriteLeavesNull(cp, settingSlug, targetDir, "network.profile", "none")
			if err != nil {
				t.Fatalf("SettingWriteLeavesNull: %v", err)
			}
			if got != tc.want {
				t.Errorf("SettingWriteLeavesNull = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestSettingWriteLeavesNullReportsPrepareError pins that an uneditable target
// config format returns the prepare error.
func TestSettingWriteLeavesNullReportsPrepareError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	targetDir := cp.UserSlugConfigDir(settingSlug)
	testutil.WriteFile(t, targetDir, "config.json5", "{memory: '4G'}\n")
	got, err := SettingWriteLeavesNull(cp, settingSlug, targetDir, "network.profile", "none")
	if !errors.Is(err, ErrUnsupportedConfigFormat) {
		t.Fatalf("SettingWriteLeavesNull error = %v, want ErrUnsupportedConfigFormat", err)
	}
	if got {
		t.Error("SettingWriteLeavesNull = true on a prepare error, want false")
	}
}

// TestWriteSettingForTargetReportsPrepareError pins that a target edit that
// cannot be prepared is returned before any write.
func TestWriteSettingForTargetReportsPrepareError(t *testing.T) {
	_, _ = withGroupLauncherConfig(t)
	err := WriteSettingForTarget(configpaths.Get(), settingSlug, "", "memory", "8G")
	if err == nil || !strings.Contains(err.Error(), "config dir is empty") {
		t.Fatalf("WriteSettingForTarget error = %v, want the empty-dir refusal", err)
	}
}

// TestWriteSettingForTargetRejectsGroupConfigSymlinkTarget pins that a symlink
// in a writable layer pointing at a project group config file is refused before
// any write, while a symlink to a user file outside group config still writes
// through and a normal per-slug write still works.
func TestWriteSettingForTargetRejectsGroupConfigSymlinkTarget(t *testing.T) {
	t.Run("symlink to group config is refused", func(t *testing.T) {
		groupDir, _ := withGroupLauncherConfig(t)
		cp := configpaths.Get()
		groupConfig := filepath.Join(groupDir, "config.yaml")
		const original = "memory: 4G\n"
		testutil.WriteFile(t, groupDir, "config.yaml", original)
		perSlugDir := cp.UserSlugConfigDir(settingSlug)
		if err := os.MkdirAll(perSlugDir, 0o750); err != nil {
			t.Fatalf("MkdirAll(%q): %v", perSlugDir, err)
		}
		if err := os.Symlink(groupConfig, filepath.Join(perSlugDir, "config.yaml")); err != nil {
			t.Fatalf("Symlink: %v", err)
		}

		err := WriteSettingForTarget(cp, settingSlug, perSlugDir, "memory", "6144M")
		if err == nil {
			t.Fatal("WriteSettingForTarget succeeded through a symlink to a group config file")
		}
		if !strings.Contains(err.Error(), "group config") {
			t.Errorf("err = %v; want an actionable group-config refusal", err)
		}
		if got := readTestFile(t, groupConfig); got != original {
			t.Errorf("group config = %q, want unchanged %q", got, original)
		}
	})

	t.Run("symlink to non-group user file writes through", func(t *testing.T) {
		_, _ = withGroupLauncherConfig(t)
		cp := configpaths.Get()
		if err := os.MkdirAll(cp.UserConfigDir(), 0o750); err != nil {
			t.Fatalf("MkdirAll(%q): %v", cp.UserConfigDir(), err)
		}
		userTarget := filepath.Join(cp.UserConfigDir(), "personal.yaml")
		testutil.WritePath(t, userTarget, "memory: 2G\n")
		perSlugDir := cp.UserSlugConfigDir(settingSlug)
		if err := os.MkdirAll(perSlugDir, 0o750); err != nil {
			t.Fatalf("MkdirAll(%q): %v", perSlugDir, err)
		}
		link := filepath.Join(perSlugDir, "config.yaml")
		if err := os.Symlink(userTarget, link); err != nil {
			t.Fatalf("Symlink: %v", err)
		}

		if err := WriteSettingForTarget(cp, settingSlug, perSlugDir, "memory", "6144M"); err != nil {
			t.Fatalf("WriteSettingForTarget through a non-group symlink: %v", err)
		}
		if got := readTestFile(t, userTarget); got != "memory: 6144M\n" {
			t.Errorf("symlink target = %q, want the written value", got)
		}
		if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Errorf("config.yaml link = %v, %v; want the symlink preserved", info, err)
		}
		if value, ok := SettingValue(cp, settingSlug, "memory"); !ok || value != "6144M" {
			t.Errorf("SettingValue = %v, %v; want 6144M", value, ok)
		}
	})

	t.Run("normal per-slug write still works", func(t *testing.T) {
		_, _ = withGroupLauncherConfig(t)
		cp := configpaths.Get()
		perSlugDir := cp.UserSlugConfigDir(settingSlug)
		if err := os.MkdirAll(perSlugDir, 0o750); err != nil {
			t.Fatalf("MkdirAll(%q): %v", perSlugDir, err)
		}
		testutil.WriteFile(t, perSlugDir, "config.yaml", "memory: 2G\n")

		if err := WriteSettingForTarget(cp, settingSlug, perSlugDir, "memory", "6144M"); err != nil {
			t.Fatalf("WriteSettingForTarget: %v", err)
		}
		if got := readTestFile(t, filepath.Join(perSlugDir, "config.yaml")); got != "memory: 6144M\n" {
			t.Errorf("per-slug config = %q, want the written value", got)
		}
	})
}

// TestSettingWriteLeavesNullParsesLauncherFacingSymlinkPath pins that the
// pending-write probe decodes the launcher-facing config path, so a config.yaml
// symlink to an extensionless target still reports its retained literal null
// instead of failing on the target's extension.
func TestSettingWriteLeavesNullParsesLauncherFacingSymlinkPath(t *testing.T) {
	groupDir, _ := withGroupLauncherConfig(t)
	testutil.UnsetEnv(t, "AGENTS_SANDBOX_NETWORK_PROFILE")
	cp := configpaths.Get()
	testutil.WriteFile(t, groupDir, "config.yaml", "network:\n  profile: public\n")
	dotfile := filepath.Join(t.TempDir(), "launcher-config")
	testutil.WritePath(
		t,
		dotfile,
		"network.profile: null\nnetwork:\n  profile: public\n",
	)
	perSlugDir := cp.UserSlugConfigDir(settingSlug)
	if err := os.MkdirAll(perSlugDir, 0o750); err != nil {
		t.Fatalf("MkdirAll(%q): %v", perSlugDir, err)
	}
	if err := os.Symlink(dotfile, filepath.Join(perSlugDir, "config.yaml")); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	got, err := SettingWriteLeavesNull(cp, settingSlug, perSlugDir, "network.profile", "none")
	if err != nil {
		t.Fatalf("SettingWriteLeavesNull: %v", err)
	}
	if !got {
		t.Error("SettingWriteLeavesNull = false; want the retained literal null reported")
	}
}

// TestSettingWriteLeavesNullReturnsDecodeError pins that a decode failure of
// the pending edit is returned rather than read as no retained null. The parse
// seam is substituted because a writer-produced YAML edit cannot normally fail
// to decode.
func TestSettingWriteLeavesNullReturnsDecodeError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	targetDir := cp.UserSlugConfigDir(settingSlug)
	testutil.WriteFile(t, targetDir, "config.yaml", "network:\n  profile: public\n")
	original := parseSettingProbe
	parseSettingProbe = func(string, []byte) (LayerSettings, error) {
		return LayerSettings{}, errors.New("boom decode")
	}
	t.Cleanup(func() { parseSettingProbe = original })

	got, err := SettingWriteLeavesNull(cp, settingSlug, targetDir, "network.profile", "none")
	if err == nil || !strings.Contains(err.Error(), "boom decode") {
		t.Fatalf("SettingWriteLeavesNull error = %v, want the decode failure", err)
	}
	if got {
		t.Error("SettingWriteLeavesNull = true on a decode error, want false")
	}
}

// TestWriteSettingForTargetRejectsPerSlugDirSymlinkToEmptyGroupConfigDir pins
// that a per-slug config dir symlink into a group dir that holds no config file
// is still refused: the missing case resolves through the linked parent, so the
// candidate path aliases the group config file and no file is created there. A
// symlink to a non-group empty dir still writes through.
func TestWriteSettingForTargetRejectsPerSlugDirSymlinkToEmptyGroupConfigDir(t *testing.T) {
	t.Run("symlink to group dir is refused", func(t *testing.T) {
		groupDir, _ := withGroupLauncherConfig(t)
		cp := configpaths.Get()
		perSlugDir := cp.UserSlugConfigDir(settingSlug)
		if err := os.MkdirAll(filepath.Dir(perSlugDir), 0o750); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.Symlink(groupDir, perSlugDir); err != nil {
			t.Fatalf("Symlink: %v", err)
		}

		err := WriteSettingForTarget(cp, settingSlug, perSlugDir, "memory", "6144M")
		if err == nil {
			t.Fatal("WriteSettingForTarget succeeded through a symlink to a group config dir")
		}
		if !strings.Contains(err.Error(), "group config") {
			t.Errorf("err = %v; want an actionable group-config refusal", err)
		}
		if _, statErr := os.Stat(filepath.Join(groupDir, "config.yaml")); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("group dir config file exists or failed to stat: %v", statErr)
		}
	})

	t.Run("symlink to non-group dir writes through", func(t *testing.T) {
		_, _ = withGroupLauncherConfig(t)
		cp := configpaths.Get()
		otherDir := filepath.Join(t.TempDir(), "other-config")
		if err := os.MkdirAll(otherDir, 0o750); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		perSlugDir := cp.UserSlugConfigDir(settingSlug)
		if err := os.MkdirAll(filepath.Dir(perSlugDir), 0o750); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.Symlink(otherDir, perSlugDir); err != nil {
			t.Fatalf("Symlink: %v", err)
		}

		if err := WriteSettingForTarget(cp, settingSlug, perSlugDir, "memory", "6144M"); err != nil {
			t.Fatalf("WriteSettingForTarget through a non-group dir symlink: %v", err)
		}
		if got := readTestFile(t, filepath.Join(otherDir, "config.yaml")); got != "memory: 6144M\n" {
			t.Errorf("linked dir config = %q, want the written value", got)
		}
	})
}

// TestWriteSettingAtForTargetRejectsGroupConfigSymlinkTarget pins that a
// segment-keyed write refuses a target aliasing a group config file or an empty
// group config dir, while a non-group symlink still writes through.
func TestWriteSettingAtForTargetRejectsGroupConfigSymlinkTarget(t *testing.T) {
	keyPath := []string{"home", ".codex/auth.json"}
	value := map[string]any{"source": "home/codex-auth.json", "keep-login": true}
	t.Run("symlink to group config is refused", func(t *testing.T) {
		groupDir, _ := withGroupLauncherConfig(t)
		cp := configpaths.Get()
		groupConfig := filepath.Join(groupDir, "config.yaml")
		const original = "memory: 4G\n"
		testutil.WriteFile(t, groupDir, "config.yaml", original)
		perSlugDir := cp.UserSlugConfigDir(settingSlug)
		if err := os.MkdirAll(perSlugDir, 0o750); err != nil {
			t.Fatalf("MkdirAll(%q): %v", perSlugDir, err)
		}
		if err := os.Symlink(groupConfig, filepath.Join(perSlugDir, "config.yaml")); err != nil {
			t.Fatalf("Symlink: %v", err)
		}

		err := WriteSettingAtForTarget(cp, settingSlug, perSlugDir, keyPath, value)
		if err == nil || !strings.Contains(err.Error(), "group config") {
			t.Fatalf("WriteSettingAtForTarget error = %v, want a group-config refusal", err)
		}
		if got := readTestFile(t, groupConfig); got != original {
			t.Errorf("group config = %q, want unchanged %q", got, original)
		}
		if err := ValidateSettingAtForTarget(cp, settingSlug, perSlugDir, keyPath, value); err == nil ||
			!strings.Contains(err.Error(), "group config") {
			t.Fatalf("ValidateSettingAtForTarget error = %v, want a group-config refusal", err)
		}
	})

	t.Run("dir symlink to empty group dir is refused", func(t *testing.T) {
		groupDir, _ := withGroupLauncherConfig(t)
		cp := configpaths.Get()
		perSlugDir := cp.UserSlugConfigDir(settingSlug)
		if err := os.MkdirAll(filepath.Dir(perSlugDir), 0o750); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.Symlink(groupDir, perSlugDir); err != nil {
			t.Fatalf("Symlink: %v", err)
		}

		err := WriteSettingAtForTarget(cp, settingSlug, perSlugDir, keyPath, value)
		if err == nil || !strings.Contains(err.Error(), "group config") {
			t.Fatalf("WriteSettingAtForTarget error = %v, want a group-config refusal", err)
		}
		if _, statErr := os.Stat(filepath.Join(groupDir, "config.yaml")); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("group dir config file exists or failed to stat: %v", statErr)
		}
	})

	t.Run("symlink to non-group user file writes through", func(t *testing.T) {
		_, _ = withGroupLauncherConfig(t)
		cp := configpaths.Get()
		if err := os.MkdirAll(cp.UserConfigDir(), 0o750); err != nil {
			t.Fatalf("MkdirAll(%q): %v", cp.UserConfigDir(), err)
		}
		userTarget := filepath.Join(cp.UserConfigDir(), "personal.yaml")
		testutil.WritePath(t, userTarget, "memory: 2G\n")
		perSlugDir := cp.UserSlugConfigDir(settingSlug)
		if err := os.MkdirAll(perSlugDir, 0o750); err != nil {
			t.Fatalf("MkdirAll(%q): %v", perSlugDir, err)
		}
		if err := os.Symlink(userTarget, filepath.Join(perSlugDir, "config.yaml")); err != nil {
			t.Fatalf("Symlink: %v", err)
		}

		if err := WriteSettingAtForTarget(cp, settingSlug, perSlugDir, keyPath, value); err != nil {
			t.Fatalf("WriteSettingAtForTarget through a non-group symlink: %v", err)
		}
		manifest, _, err := homeconfig.ReadHomeFromConfigDir(perSlugDir)
		if err != nil {
			t.Fatalf("ReadHomeFromConfigDir: %v", err)
		}
		if manifest[".codex/auth.json"].Source != "home/codex-auth.json" {
			t.Errorf("home mapping = %+v, want the written auth.json source", manifest)
		}
	})
}

// TestRemoveSettingForTargetRejectsGroupConfigSymlinkTarget pins that a guarded
// removal refuses a target aliasing a group config file, leaving the group bytes
// unchanged, while a non-group symlink still removes through.
func TestRemoveSettingForTargetRejectsGroupConfigSymlinkTarget(t *testing.T) {
	t.Run("symlink to group config is refused", func(t *testing.T) {
		groupDir, _ := withGroupLauncherConfig(t)
		cp := configpaths.Get()
		groupConfig := filepath.Join(groupDir, "config.yaml")
		const original = "memory: 4G\n"
		testutil.WriteFile(t, groupDir, "config.yaml", original)
		perSlugDir := cp.UserSlugConfigDir(settingSlug)
		if err := os.MkdirAll(perSlugDir, 0o750); err != nil {
			t.Fatalf("MkdirAll(%q): %v", perSlugDir, err)
		}
		if err := os.Symlink(groupConfig, filepath.Join(perSlugDir, "config.yaml")); err != nil {
			t.Fatalf("Symlink: %v", err)
		}

		err := RemoveSettingForTarget(cp, settingSlug, perSlugDir, "memory")
		if err == nil || !strings.Contains(err.Error(), "group config") {
			t.Fatalf("RemoveSettingForTarget error = %v, want a group-config refusal", err)
		}
		if got := readTestFile(t, groupConfig); got != original {
			t.Errorf("group config = %q, want unchanged %q", got, original)
		}
	})

	t.Run("symlink to non-group user file removes through", func(t *testing.T) {
		_, _ = withGroupLauncherConfig(t)
		cp := configpaths.Get()
		if err := os.MkdirAll(cp.UserConfigDir(), 0o750); err != nil {
			t.Fatalf("MkdirAll(%q): %v", cp.UserConfigDir(), err)
		}
		userTarget := filepath.Join(cp.UserConfigDir(), "personal.yaml")
		testutil.WritePath(t, userTarget, "memory: 2G\ncpus: 2\n")
		perSlugDir := cp.UserSlugConfigDir(settingSlug)
		if err := os.MkdirAll(perSlugDir, 0o750); err != nil {
			t.Fatalf("MkdirAll(%q): %v", perSlugDir, err)
		}
		link := filepath.Join(perSlugDir, "config.yaml")
		if err := os.Symlink(userTarget, link); err != nil {
			t.Fatalf("Symlink: %v", err)
		}

		if err := RemoveSettingForTarget(cp, settingSlug, perSlugDir, "memory"); err != nil {
			t.Fatalf("RemoveSettingForTarget through a non-group symlink: %v", err)
		}
		if got := readTestFile(t, userTarget); got != "cpus: 2\n" {
			t.Errorf("symlink target = %q, want memory removed and cpus kept", got)
		}
		if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Errorf("config.yaml link = %v, %v; want the symlink preserved", info, err)
		}
	})

	t.Run("absent key is a no-op", func(t *testing.T) {
		_, _ = withGroupLauncherConfig(t)
		cp := configpaths.Get()
		perSlugDir := cp.UserSlugConfigDir(settingSlug)
		if err := os.MkdirAll(perSlugDir, 0o750); err != nil {
			t.Fatalf("MkdirAll(%q): %v", perSlugDir, err)
		}
		testutil.WriteFile(t, perSlugDir, "config.yaml", "memory: 2G\n")

		if err := RemoveSettingForTarget(cp, settingSlug, perSlugDir, "cpus"); err != nil {
			t.Fatalf("RemoveSettingForTarget absent key: %v", err)
		}
		if got := readTestFile(t, filepath.Join(perSlugDir, "config.yaml")); got != "memory: 2G\n" {
			t.Errorf("config.yaml = %q, want it unchanged", got)
		}
	})

	t.Run("absent key aliasing group config is a no-op", func(t *testing.T) {
		groupDir, _ := withGroupLauncherConfig(t)
		cp := configpaths.Get()
		groupConfig := filepath.Join(groupDir, "config.yaml")
		const original = "memory: 4G\n"
		testutil.WriteFile(t, groupDir, "config.yaml", original)
		perSlugDir := cp.UserSlugConfigDir(settingSlug)
		if err := os.MkdirAll(perSlugDir, 0o750); err != nil {
			t.Fatalf("MkdirAll(%q): %v", perSlugDir, err)
		}
		if err := os.Symlink(groupConfig, filepath.Join(perSlugDir, "config.yaml")); err != nil {
			t.Fatalf("Symlink: %v", err)
		}

		if err := RemoveSettingForTarget(cp, settingSlug, perSlugDir, "cpus"); err != nil {
			t.Fatalf("RemoveSettingForTarget absent key: %v", err)
		}
		if got := readTestFile(t, groupConfig); got != original {
			t.Errorf("group config = %q, want unchanged %q", got, original)
		}
	})

	t.Run("empty dir reports prepare error", func(t *testing.T) {
		_, _ = withGroupLauncherConfig(t)
		if err := RemoveSettingForTarget(configpaths.Get(), settingSlug, "", "memory"); err == nil {
			t.Fatal("RemoveSettingForTarget accepted an empty config dir")
		}
	})
}

// TestGuardedEditsRejectSymlinkToUnapprovedGroupConfig pins that the group
// write guard still sees a group excluded by the approval filter: a per-slug
// config symlinked to an unapproved group's config file is refused by every
// guarded write, validation, and removal path, leaving the shared group file
// unchanged. Read filtering keeps using approved groups only.
func TestGuardedEditsRejectSymlinkToUnapprovedGroupConfig(t *testing.T) {
	setup := func(t *testing.T) (paths configpaths.ConfigPaths, dir, groupConfig, original string) {
		t.Helper()
		groupDir, _ := withGroupLauncherConfig(t)
		cp := configpaths.Get()
		paths = configpaths.WithApprovedGroupDirs(cp, func(string) bool { return false })
		groupConfig = filepath.Join(groupDir, "config.yaml")
		original = "memory: 4G\n"
		testutil.WriteFile(t, groupDir, "config.yaml", original)
		dir = cp.UserSlugConfigDir(settingSlug)
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("MkdirAll(%q): %v", dir, err)
		}
		if err := os.Symlink(groupConfig, filepath.Join(dir, "config.yaml")); err != nil {
			t.Fatalf("Symlink: %v", err)
		}
		return paths, dir, groupConfig, original
	}
	assertRefused := func(t *testing.T, err error, groupConfig, original string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "group config") {
			t.Fatalf("error = %v, want a group-config refusal", err)
		}
		if got := readTestFile(t, groupConfig); got != original {
			t.Errorf("group config = %q, want unchanged %q", got, original)
		}
	}

	t.Run("key write is refused", func(t *testing.T) {
		paths, dir, groupConfig, original := setup(t)
		err := WriteSettingForTarget(paths, settingSlug, dir, "memory", "6144M")
		assertRefused(t, err, groupConfig, original)
	})

	t.Run("segment write and validation are refused", func(t *testing.T) {
		paths, dir, groupConfig, original := setup(t)
		keyPath := []string{"memory"}
		err := ValidateSettingAtForTarget(paths, settingSlug, dir, keyPath, "6144M")
		assertRefused(t, err, groupConfig, original)
		err = WriteSettingAtForTarget(paths, settingSlug, dir, keyPath, "6144M")
		assertRefused(t, err, groupConfig, original)
	})

	t.Run("removal is refused", func(t *testing.T) {
		paths, dir, groupConfig, original := setup(t)
		err := RemoveSettingForTarget(paths, settingSlug, dir, "memory")
		assertRefused(t, err, groupConfig, original)
	})
}

// TestWriteSettingAtForTargetReportsPrepareError pins that a segment-keyed
// guarded write surfaces a document-edit prepare error before any write.
func TestWriteSettingAtForTargetReportsPrepareError(t *testing.T) {
	_, _ = withGroupLauncherConfig(t)
	cp := configpaths.Get()
	keyPath := []string{"home", ".codex/auth.json"}
	value := map[string]any{"source": "home/codex-auth.json", "keep-login": true}
	err := WriteSettingAtForTarget(cp, settingSlug, "", keyPath, value)
	if err == nil || !strings.Contains(err.Error(), "config dir is empty") {
		t.Fatalf("WriteSettingAtForTarget error = %v, want the empty-dir refusal", err)
	}
	if err := ValidateSettingAtForTarget(cp, settingSlug, "", keyPath, value); err == nil {
		t.Fatal("ValidateSettingAtForTarget accepted an empty config dir")
	}
}

// TestPathAliasFormsToleratesUnresolvableSymlinks pins that path comparison
// falls back to its lexical forms when no ancestor resolves through the link
// seam, rather than looping or failing.
func TestPathAliasFormsToleratesUnresolvableSymlinks(t *testing.T) {
	original := evalSymlinks
	evalSymlinks = func(string) (string, error) { return "", errors.New("link loop") }
	t.Cleanup(func() { evalSymlinks = original })
	missing := filepath.Join(t.TempDir(), "missing", "config.yaml")
	if forms := pathAliasForms(missing); len(forms) == 0 {
		t.Fatal("pathAliasForms returned no forms when links cannot resolve")
	}
	if _, ok := resolveExistingAncestor(missing); ok {
		t.Error("resolveExistingAncestor reported a resolved path through a failing link seam")
	}
}

// TestPathAliasFormsIncludesAbsoluteAndResolvedSpellings pins every alias form:
// the cleaned path, its absolute form, and the symlink-resolved path and its
// absolute form.
func TestPathAliasFormsIncludesAbsoluteAndResolvedSpellings(t *testing.T) {
	t.Run("absolute form survives unresolved symlinks", func(t *testing.T) {
		t.Chdir(t.TempDir())
		original := evalSymlinks
		evalSymlinks = func(string) (string, error) { return "", errors.New("link loop") }
		t.Cleanup(func() { evalSymlinks = original })
		absolute, err := filepath.Abs("config.yaml")
		if err != nil {
			t.Fatalf("Abs: %v", err)
		}
		want := []string{"config.yaml", absolute}
		if got := pathAliasForms("config.yaml"); !slices.Equal(got, want) {
			t.Errorf("pathAliasForms = %q, want %q", got, want)
		}
	})

	t.Run("resolved forms include a relative resolution and its absolute form", func(t *testing.T) {
		t.Chdir(t.TempDir())
		target := filepath.Join(t.TempDir(), "config.yaml")
		original := evalSymlinks
		evalSymlinks = func(string) (string, error) { return "alias.yaml", nil }
		t.Cleanup(func() { evalSymlinks = original })
		absoluteAlias, err := filepath.Abs("alias.yaml")
		if err != nil {
			t.Fatalf("Abs: %v", err)
		}
		want := []string{target, "alias.yaml", absoluteAlias}
		if got := pathAliasForms(target); !slices.Equal(got, want) {
			t.Errorf("pathAliasForms = %q, want %q", got, want)
		}
	})

	t.Run("omits absolute form when the working directory is gone", func(t *testing.T) {
		dir := t.TempDir()
		t.Chdir(dir)
		original := evalSymlinks
		evalSymlinks = func(string) (string, error) { return "", errors.New("link loop") }
		t.Cleanup(func() { evalSymlinks = original })
		if err := os.RemoveAll(dir); err != nil {
			t.Fatalf("remove working directory: %v", err)
		}
		want := []string{"relative/config.yaml"}
		if got := pathAliasForms("relative/config.yaml"); !slices.Equal(got, want) {
			t.Errorf("pathAliasForms = %q, want %q", got, want)
		}
	})
}

// TestResolveExistingAncestorAppendsMissingSuffixThroughSymlink pins that a
// target below a linked ancestor keeps its missing suffix appended.
func TestResolveExistingAncestorAppendsMissingSuffixThroughSymlink(t *testing.T) {
	base := t.TempDir()
	realDir := filepath.Join(base, "real")
	if err := os.MkdirAll(realDir, 0o750); err != nil {
		t.Fatalf("MkdirAll(%q): %v", realDir, err)
	}
	resolvedReal, err := filepath.EvalSymlinks(realDir)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", realDir, err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(realDir, link); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	target := filepath.Join(link, "nested", "config.yaml")
	got, ok := resolveExistingAncestor(target)
	if !ok {
		t.Fatalf("resolveExistingAncestor(%q) = not resolved, want a resolved path", target)
	}
	if want := filepath.Join(resolvedReal, "nested", "config.yaml"); got != want {
		t.Errorf("resolveExistingAncestor(%q) = %q, want %q", target, got, want)
	}
}

// TestEditYAMLSettingRemovalReportsUnchangedOnErrors pins that both parse and
// document edit failures return changed=false and no bytes.
func TestEditYAMLSettingRemovalReportsUnchangedOnErrors(t *testing.T) {
	for _, tc := range []struct {
		name, content string
	}{
		{"parse error", "home: [\n"},
		{"non-mapping root", "- item\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			edited, changed, err := editYAMLSettingRemoval("config.yaml", []byte(tc.content), "memory")
			if err == nil {
				t.Fatal("editYAMLSettingRemoval accepted an invalid document")
			}
			if changed {
				t.Error("editYAMLSettingRemoval = changed true on error, want false")
			}
			if edited != nil {
				t.Errorf("editYAMLSettingRemoval = %q on error, want nil", edited)
			}
		})
	}
}

// TestWriteSettingReplacesPartiallyDottedKey pins that a literal key covering
// the rest of the path under a real mapping is found too, e.g. `autogrow.max`
// under `memory-autogrow:`.
func TestWriteSettingReplacesPartiallyDottedKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, dir, "config.yaml", "memory-autogrow:\n  autogrow.max: 4G\n")

	if err := WriteSetting(dir, "memory-autogrow.autogrow.max", "6G"); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}

	got := readTestFile(t, filepath.Join(dir, "config.yaml"))
	if want := "memory-autogrow:\n  autogrow.max: 6G\n"; got != want {
		t.Errorf("config =\n%s\nwant the literal child replaced in place:\n%s", got, want)
	}
}

// TestWriteSettingPreservesFileBytes pins the format-preserving contract byte
// for byte: only the edited value changes (or one line is appended), so
// comment-only content, blank lines, indentation, quoting elsewhere, and
// trailing comments survive.
func TestWriteSettingPreservesFileBytes(t *testing.T) {
	tests := []struct {
		name     string
		original string
		key      string
		want     string
	}{
		{
			name:     "comment-only file gets the key appended",
			original: "# memory: 8G\n# cpus: 4\n",
			key:      "memory",
			want:     "# memory: 8G\n# cpus: 4\nmemory: 6144M\n",
		},
		{
			name:     "existing plain value keeps indentation and blank lines",
			original: "network:\n  policy: strict\n  allow:\n    - a.com\n\n# blank above\nmemory: 4G\n",
			key:      "memory",
			want:     "network:\n  policy: strict\n  allow:\n    - a.com\n\n# blank above\nmemory: 6144M\n",
		},
		{
			name:     "quoted value keeps its quotes with a trailing comment",
			original: "memory: \"4G\" # sized for builds\ncpus: 2\n",
			key:      "memory",
			want:     "memory: \"6144M\" # sized for builds\ncpus: 2\n",
		},
		{
			name:     "single-quoted value keeps its quotes",
			original: "memory: '4G'\n",
			key:      "memory",
			want:     "memory: '6144M'\n",
		},
		{
			name:     "differently cased key keeps its spelling",
			original: "Memory: 4G\n",
			key:      "memory",
			want:     "Memory: 6144M\n",
		},
		{
			name:     "missing trailing newline before the appended key",
			original: "cpus: 2",
			key:      "memory",
			want:     "cpus: 2\nmemory: 6144M\n",
		},
		{
			name:     "tab before the trailing comment",
			original: "memory: 4G\t# sized for builds\n",
			key:      "memory",
			want:     "memory: 6144M\t# sized for builds\n",
		},
		{
			name:     "trailing whitespace and CRLF line ending",
			original: "memory: 4G  \r\ncpus: 2\r\n",
			key:      "memory",
			want:     "memory: 6144M  \r\ncpus: 2\r\n",
		},
		{
			name:     "escaped double quote keeps double-quote style",
			original: "memory: \"4\\\"G\" # note\ncpus: 2\n",
			key:      "memory",
			want:     "memory: \"6144M\" # note\ncpus: 2\n",
		},
		{
			name:     "escaped single quote keeps single-quote style",
			original: "memory: '4''G' # note\ncpus: 2\n",
			key:      "memory",
			want:     "memory: '6144M' # note\ncpus: 2\n",
		},
		{
			name:     "single-character value before a blank line",
			original: "memory: 4\n\ncpus: 2\n",
			key:      "memory",
			want:     "memory: 6144M\n\ncpus: 2\n",
		},
		{
			name:     "appended after a last line without newline and a blank line",
			original: "a: 1\n\ncpus: 2",
			key:      "memory",
			want:     "a: 1\n\ncpus: 2\nmemory: 6144M\n",
		},
		{
			name:     "empty existing file",
			original: "",
			key:      "memory",
			want:     "memory: 6144M\n",
		},
		{
			name:     "existing nested value",
			original: "network:\n  dns: 1.1.1.1 # resolver\n\ncpus: 2\n",
			key:      "network.dns",
			want:     "network:\n  dns: 6144M # resolver\n\ncpus: 2\n",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			dir := configpaths.Get().UserConfigDir()
			testutil.WriteFile(t, dir, "config.yaml", tc.original)

			if err := WriteSetting(dir, tc.key, "6144M"); err != nil {
				t.Fatalf("WriteSetting: %v", err)
			}

			if got := readTestFile(t, filepath.Join(dir, "config.yaml")); got != tc.want {
				t.Errorf("config =\n%q\nwant\n%q", got, tc.want)
			}
		})
	}
}

// TestWriteSettingFallsBackToReencoding pins the cases the in-place edit cannot
// express as a single-line text change: they are re-encoded, and the value
// still lands. Escaped quotes in a quoted value are edited in place.
func TestWriteSettingFallsBackToReencoding(t *testing.T) {
	tests := []struct {
		name     string
		original string
	}{
		{name: "flow-style root", original: "{cpus: 2}\n"},
		{name: "literal block value", original: "memory: |\n  4G\ncpus: 2\n"},
		{name: "multi-line plain value", original: "memory: 4\n  G\ncpus: 2\n"},
		{name: "multi-line double-quoted value", original: "memory: \"4\n  G\"\ncpus: 2\n"},
		{name: "multi-line single-quoted value", original: "memory: '4\n  G'\ncpus: 2\n"},
		{name: "appended key would land in a later document", original: "cpus: 2\n---\nother: 1\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			dir := configpaths.Get().UserConfigDir()
			testutil.WriteFile(t, dir, "config.yaml", tc.original)

			if err := WriteSetting(dir, "memory", "6144M"); err != nil {
				t.Fatalf("WriteSetting: %v", err)
			}

			parsed := parseYAMLMap(t, readTestFile(t, filepath.Join(dir, "config.yaml")))
			if parsed["memory"] != "6144M" || parsed["cpus"] != 2 {
				t.Errorf("config = %v, want memory 6144M and cpus 2 kept", parsed)
			}
		})
	}
}

// TestWriteSettingKeepsTheFileMode pins that an edit keeps the config file's
// permissions, so a file other readers rely on does not turn private, while a
// newly created config file stays private.
func TestWriteSettingKeepsTheFileMode(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, dir, "config.yaml", "memory: 4G\n")
	path := filepath.Join(dir, "config.yaml")
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatalf("Chmod: %v", err)
	}

	if err := WriteSetting(dir, "memory", "6144M"); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o644 {
		t.Errorf("edited file mode = %v (err %v), want 0644", info.Mode().Perm(), err)
	}

	freshDir := configpaths.Get().UserSlugConfigDir(settingSlug)
	if err := WriteSetting(freshDir, "memory", "6144M"); err != nil {
		t.Fatalf("WriteSetting new file: %v", err)
	}
	if info, err := os.Stat(filepath.Join(freshDir, "config.yaml")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("new file mode = %v (err %v), want 0600", info.Mode().Perm(), err)
	}
}

// TestWriteSettingKeepsCommentsOnAReencodedValue pins that a value the in-place
// edit cannot replace (a block scalar) keeps the comments attached to it when
// the document is re-encoded.
func TestWriteSettingKeepsCommentsOnAReencodedValue(t *testing.T) {
	tests := []struct {
		name     string
		original string
		comment  string
	}{
		{name: "line comment", original: "memory: | # line note\n  2G\ncpus: 2\n", comment: "# line note"},
		{name: "head comment", original: "memory:\n  # head note\n  |\n  2G\ncpus: 2\n", comment: "# head note"},
		{name: "foot comment", original: "memory: |\n  2G\n# foot note\n\ncpus: 2\n", comment: "# foot note"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			dir := configpaths.Get().UserConfigDir()
			testutil.WriteFile(t, dir, "config.yaml", tc.original)

			if err := WriteSetting(dir, "memory", "6144M"); err != nil {
				t.Fatalf("WriteSetting: %v", err)
			}

			got := readTestFile(t, filepath.Join(dir, "config.yaml"))
			if !strings.Contains(got, tc.comment) || parseYAMLMap(t, got)["memory"] != "6144M" {
				t.Errorf("config = %q, want memory 6144M and %q kept", got, tc.comment)
			}
		})
	}
}

// TestWriteSettingKeepsCommentWhenValueContainsQuoteHash pins that a value with
// a "#" inside quotes is not confused with a trailing comment: the edited entry
// keeps its trailing comment and the value is replaced (keeping its quote
// style). The value is not the first key, so the edit must pick the right
// entry's comments.
func TestWriteSettingKeepsCommentWhenValueContainsQuoteHash(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, dir, "config.yaml", "cpus: 2\nmemory: \"4 #G\" # keep me\n")

	if err := WriteSetting(dir, "memory", "6144M"); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}

	got := readTestFile(t, filepath.Join(dir, "config.yaml"))
	if got != "cpus: 2\nmemory: \"6144M\" # keep me\n" {
		t.Errorf("config = %q, want the value replaced and only the comment kept", got)
	}
}

// TestWriteSettingReencodesAMultiLineValue pins that a value whose rendering
// spans several lines is not spliced into one line: the document is re-encoded
// with two-space indentation.
func TestWriteSettingReencodesAMultiLineValue(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, dir, "config.yaml", "cpus: 2\n")

	if err := WriteSetting(dir, "note", "first\nsecond"); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}

	const want = "cpus: 2\nnote: |-\n  first\n  second\n"
	if got := readTestFile(t, filepath.Join(dir, "config.yaml")); got != want {
		t.Errorf("config =\n%q\nwant\n%q", got, want)
	}
}

// TestWriteSettingNestedKeyKeepsTwoSpaceIndent pins that an edit the in-place
// path cannot express (a new nested key) re-encodes with two-space indentation,
// matching how config files are written by hand.
func TestWriteSettingNestedKeyKeepsTwoSpaceIndent(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, dir, "config.yaml", "network:\n  profile: private\n")

	if err := WriteSetting(dir, "network.dns", "1.1.1.1"); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}

	const want = "network:\n  profile: private\n  dns: 1.1.1.1\n"
	if got := readTestFile(t, filepath.Join(dir, "config.yaml")); got != want {
		t.Errorf("config =\n%q\nwant\n%q", got, want)
	}
}

// TestWriteSettingOverwritesExistingKey pins that setting an already-present key
// replaces its value in place.
func TestWriteSettingOverwritesExistingKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, dir, "config.yaml", "memory: 2G\ncpus: 2\n")

	if err := WriteSetting(dir, "memory", "8G"); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}

	parsed := parseYAMLMap(t, readTestFile(t, filepath.Join(dir, "config.yaml")))
	if parsed["memory"] != "8G" {
		t.Errorf("memory = %v, want 8G", parsed["memory"])
	}
	if parsed["cpus"] != 2 {
		t.Errorf("cpus = %v, want 2", parsed["cpus"])
	}
}

// TestWriteSettingOverwritesDifferentlyCasedKey pins that the writer replaces
// an existing key spelled with different case instead of adding a second entry
// that the resolver would see as the same key.
func TestWriteSettingOverwritesDifferentlyCasedKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, dir, "config.yaml", "Memory: 2G\n")

	if err := WriteSetting(dir, "memory", "8G"); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}

	parsed := parseYAMLMap(t, readTestFile(t, filepath.Join(dir, "config.yaml")))
	if len(parsed) != 1 || parsed["Memory"] != "8G" {
		t.Errorf("config = %v, want the single existing Memory key set to 8G", parsed)
	}
}

// TestWriteSettingPreservesCommentOnOverwrittenKey pins that overwriting a key's
// value does not drop the comments attached to that key.
func TestWriteSettingPreservesCommentOnOverwrittenKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, dir, "config.yaml", "memory: 2G # keep me\n")

	if err := WriteSetting(dir, "memory", "8G"); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}

	got := readTestFile(t, filepath.Join(dir, "config.yaml"))
	if !strings.Contains(got, "# keep me") {
		t.Errorf("comment on the overwritten key lost:\n%s", got)
	}
	if parsed := parseYAMLMap(t, got); parsed["memory"] != "8G" {
		t.Errorf("memory = %v, want 8G", parsed["memory"])
	}
}

// TestWriteSettingEditsSymlinkTarget pins that a symlinked config file keeps its
// link: the atomic write edits the target, not the link itself.
func TestWriteSettingEditsSymlinkTarget(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	target := filepath.Join(t.TempDir(), "dotfiles-config.yaml")
	testutil.WriteFile(t, filepath.Dir(target), filepath.Base(target), "memory: 2G\n")
	link := filepath.Join(dir, "config.yaml")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	if err := WriteSetting(dir, "memory", "8G"); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}

	info, err := os.Lstat(link)
	if err != nil {
		t.Fatalf("Lstat: %v", err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("config.yaml is no longer a symlink")
	}
	parsed := parseYAMLMap(t, readTestFile(t, target))
	if parsed["memory"] != "8G" {
		t.Errorf("target memory = %v, want 8G", parsed["memory"])
	}
}

// TestWriteSettingSymlinkResolutionError pins that a link-resolution failure is
// surfaced instead of editing the link path.
func TestWriteSettingSymlinkResolutionError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, dir, "config.yaml", "memory: 2G\n")
	orig := evalSymlinks
	evalSymlinks = func(string) (string, error) { return "", errors.New("link loop") }
	t.Cleanup(func() { evalSymlinks = orig })

	err := WriteSetting(dir, "memory", "8G")
	if err == nil || !strings.Contains(err.Error(), "resolve config file link") {
		t.Fatalf("WriteSetting error = %v, want the link-resolution failure", err)
	}
	requireWrapped(t, err)
}

// TestWriteSettingRefusesAnchoredValueReferencedElsewhere pins that an anchored
// value another key aliases is left untouched: replacing it would remove the
// anchor and leave the alias dangling.
func TestWriteSettingRefusesAnchoredValueReferencedElsewhere(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	const original = "memory: &size 4G\ntmp-size: *size\n"
	testutil.WriteFile(t, dir, "config.yaml", original)

	err := WriteSetting(dir, "memory", "8G")
	if err == nil {
		t.Fatal("expected WriteSetting to refuse a referenced anchor")
	}
	requireWrapped(t, err)
	if got := readTestFile(t, filepath.Join(dir, "config.yaml")); got != original {
		t.Errorf("config changed despite refusal:\n%s", got)
	}
}

// TestWriteSettingEditsUnreferencedAnchor pins that an anchor with no aliases is
// replaceable: removing it leaves no dangling reference.
func TestWriteSettingEditsUnreferencedAnchor(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, dir, "config.yaml", "memory: &size 4G\ncpus: 2\n")

	if err := WriteSetting(dir, "memory", "8G"); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}

	parsed := parseYAMLMap(t, readTestFile(t, filepath.Join(dir, "config.yaml")))
	if parsed["memory"] != "8G" {
		t.Errorf("memory = %v, want 8G", parsed["memory"])
	}
	if parsed["cpus"] != 2 {
		t.Errorf("cpus = %v, want 2", parsed["cpus"])
	}
}

// TestWriteSettingEmptyFile pins that an existing but empty config file is
// treated as an empty mapping.
func TestWriteSettingEmptyFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, dir, "config.yaml", "")

	if err := WriteSetting(dir, "memory", "8G"); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}

	parsed := parseYAMLMap(t, readTestFile(t, filepath.Join(dir, "config.yaml")))
	if parsed["memory"] != "8G" {
		t.Errorf("memory = %v, want 8G", parsed["memory"])
	}
}

// TestWriteSettingKeepsYAMLExtension pins that a .yml file stays YAML and keeps
// its extension.
func TestWriteSettingKeepsYAMLExtension(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, dir, "config.yml", "memory: 2G\n")

	if err := WriteSetting(dir, "memory", "8G"); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}

	parsed := parseYAMLMap(t, readTestFile(t, filepath.Join(dir, "config.yml")))
	if parsed["memory"] != "8G" {
		t.Errorf("memory = %v, want 8G", parsed["memory"])
	}
}

// TestWriteSettingNestedKey pins that a dotted key creates the nested mapping.
func TestWriteSettingNestedKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, dir, "config.yaml", "network:\n  profile: private\n")

	if err := WriteSetting(dir, "network.dns-servers", []any{"1.1.1.1"}); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}

	parsed := parseYAMLMap(t, readTestFile(t, filepath.Join(dir, "config.yaml")))
	network, ok := parsed["network"].(map[string]any)
	if !ok {
		t.Fatalf("network is %T, want a mapping", parsed["network"])
	}
	if network["profile"] != "private" {
		t.Errorf("network.profile = %v, want private", network["profile"])
	}
	if servers, ok := network["dns-servers"].([]any); !ok || len(servers) != 1 || servers[0] != "1.1.1.1" {
		t.Errorf("network.dns-servers = %v, want [1.1.1.1]", network["dns-servers"])
	}
}

// TestWriteSettingOverwritesSecondKey pins the mapping pair-index arithmetic:
// editing a key that is not the first entry must replace exactly its value and
// keep its neighbours, so an index that drifts off the pair corrupts the file.
func TestWriteSettingOverwritesSecondKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, dir, "config.yaml", "cpus: 2\nmemory: 4G # keep me\ntmp-size: 1G\n")

	if err := WriteSetting(dir, "memory", "8G"); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}

	got := readTestFile(t, filepath.Join(dir, "config.yaml"))
	if !strings.Contains(got, "# keep me") {
		t.Errorf("comment on the second key lost:\n%s", got)
	}
	parsed := parseYAMLMap(t, got)
	if parsed["cpus"] != 2 {
		t.Errorf("cpus = %v, want 2", parsed["cpus"])
	}
	if parsed["memory"] != "8G" {
		t.Errorf("memory = %v, want 8G", parsed["memory"])
	}
	if parsed["tmp-size"] != "1G" {
		t.Errorf("tmp-size = %v, want 1G", parsed["tmp-size"])
	}
}

// TestWriteSettingNestedKeyAfterAnotherKey pins descending into a mapping that
// is not the first entry of the document.
func TestWriteSettingNestedKeyAfterAnotherKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, dir, "config.yaml", "cpus: 2\nnetwork:\n  profile: private\n")

	if err := WriteSetting(dir, "network.dns-servers", []any{"1.1.1.1"}); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}

	parsed := parseYAMLMap(t, readTestFile(t, filepath.Join(dir, "config.yaml")))
	network, ok := parsed["network"].(map[string]any)
	if !ok {
		t.Fatalf("network is %T, want a mapping", parsed["network"])
	}
	if network["profile"] != "private" {
		t.Errorf("network.profile = %v, want private", network["profile"])
	}
	if servers, ok := network["dns-servers"].([]any); !ok || len(servers) != 1 || servers[0] != "1.1.1.1" {
		t.Errorf("network.dns-servers = %v, want [1.1.1.1]", network["dns-servers"])
	}
	if parsed["cpus"] != 2 {
		t.Errorf("cpus = %v, want 2", parsed["cpus"])
	}
}

// TestWriteSettingEditsAnchorWithUnrelatedAlias pins that an alias to a
// different anchor does not block replacing the anchor's value.
func TestWriteSettingEditsAnchorWithUnrelatedAlias(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, dir, "config.yaml", "memory: &size 4G\ntmp-size: &other 2G\nquota: *other\n")

	if err := WriteSetting(dir, "memory", "8G"); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}
	parsed := parseYAMLMap(t, readTestFile(t, filepath.Join(dir, "config.yaml")))
	if parsed["memory"] != "8G" {
		t.Errorf("memory = %v, want 8G", parsed["memory"])
	}
}

// TestWriteSettingPreservesHeadCommentOnOverwrittenKey pins that a block comment
// above the key is carried onto the replacement value node.
func TestWriteSettingPreservesHeadCommentOnOverwrittenKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, dir, "config.yaml", "# head comment\nmemory: 2G\n")

	if err := WriteSetting(dir, "memory", "8G"); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}
	got := readTestFile(t, filepath.Join(dir, "config.yaml"))
	if !strings.Contains(got, "# head comment") {
		t.Errorf("head comment lost:\n%s", got)
	}
}

// TestWriteSettingEditsAnchorWithScalarMatchingAnchorName pins that a plain
// scalar whose text happens to equal an anchor name does not count as a
// reference to that anchor.
func TestWriteSettingEditsAnchorWithScalarMatchingAnchorName(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, dir, "config.yaml", "memory: &size 4G\ncpus: size\n")

	if err := WriteSetting(dir, "memory", "8G"); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}
	parsed := parseYAMLMap(t, readTestFile(t, filepath.Join(dir, "config.yaml")))
	if parsed["memory"] != "8G" {
		t.Errorf("memory = %v, want 8G", parsed["memory"])
	}
}

// TestWriteSettingRefusesNestedAnchoredValueReferencedElsewhere pins the nested
// anchor detection: the value is found at its nested path and refused when an
// alias references it.
func TestWriteSettingRefusesNestedAnchoredValueReferencedElsewhere(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	const original = "cpus: 2\nnet:\n  profile: &p private\nother: *p\n"
	testutil.WriteFile(t, dir, "config.yaml", original)

	err := WriteSetting(dir, "net.profile", "public")
	if err == nil {
		t.Fatal("expected WriteSetting to refuse a nested referenced anchor")
	}
	if got := readTestFile(t, filepath.Join(dir, "config.yaml")); got != original {
		t.Errorf("config changed despite refusal:\n%s", got)
	}
}

// TestWriteSettingOverwritesKeyWhoseNameAppearsAsAValue pins that the key scan
// only inspects key nodes: a value string equal to the target key name must not
// be mistaken for the key.
func TestWriteSettingOverwritesKeyWhoseNameAppearsAsAValue(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, dir, "config.yaml", "note: memory\nmemory: 4G\n")

	if err := WriteSetting(dir, "memory", "8G"); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}
	parsed := parseYAMLMap(t, readTestFile(t, filepath.Join(dir, "config.yaml")))
	if parsed["memory"] != "8G" {
		t.Errorf("memory = %v, want 8G", parsed["memory"])
	}
	if parsed["note"] != "memory" {
		t.Errorf("note = %v, want memory (unchanged)", parsed["note"])
	}
}

// TestWriteSettingAddsAMissingChildBelowAResolvedPrefix pins the creation order
// of a missing key: only the resolved prefix becomes path tokens and the missing
// suffix nests below the child, so the file reads back with the key set below
// the prefix the user already wrote.
func TestWriteSettingAddsAMissingChildBelowAResolvedPrefix(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, dir, "config.yaml", "cpus: 2\nmemory-autogrow:\n  enabled: true\n")

	if err := WriteSetting(dir, "memory-autogrow.autogrow.max", "6G"); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}

	got := readTestFile(t, filepath.Join(dir, "config.yaml"))
	want := "cpus: 2\nmemory-autogrow:\n  enabled: true\n  autogrow:\n    max: 6G\n"
	if got != want {
		t.Errorf("config =\n%s\nwant the missing child nested below the resolved prefix:\n%s", got, want)
	}
	if value, ok := SettingValue(configpaths.Get(), "", "memory-autogrow.autogrow.max"); !ok || value != "6G" {
		t.Errorf("SettingValue(memory-autogrow.autogrow.max) = %v, %v; want 6G", value, ok)
	}
}

// TestWriteSettingSingleCharacterRootRefused pins that a one-character
// non-mapping root is detected rather than treated as an empty document.
func TestWriteSettingSingleCharacterRootRefused(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	path := filepath.Join(dir, "config.yaml")
	testutil.WriteFile(t, dir, "config.yaml", "x")

	err := WriteSetting(dir, "memory", "8G")
	if err == nil {
		t.Fatal("expected an error for a one-character non-mapping root")
	}
	if got := readTestFile(t, path); got != "x" {
		t.Errorf("file changed: %q", got)
	}
}

// TestWriteSettingRejectsNonYAML pins that a JSON5/JSON/JSONC config file is
// never rewritten and is left byte-identical.
func TestWriteSettingRejectsNonYAML(t *testing.T) {
	for _, tc := range []struct {
		name    string
		ext     string
		content string
	}{
		{name: "json5", ext: ".json5", content: "{\n  // comment\n  \"memory\": \"2G\",\n}\n"},
		{name: "jsonc", ext: ".jsonc", content: "{\n  /* comment */\n  \"memory\": \"2G\"\n}\n"},
		{name: "json", ext: ".json", content: "{\"memory\": \"2G\"}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			dir := configpaths.Get().UserConfigDir()
			path := filepath.Join(dir, "config"+tc.ext)
			testutil.WriteFile(t, dir, "config"+tc.ext, tc.content)

			err := WriteSetting(dir, "memory", "8G")
			if !errors.Is(err, ErrUnsupportedConfigFormat) {
				t.Fatalf("err = %v, want ErrUnsupportedConfigFormat", err)
			}
			if got := readTestFile(t, path); got != tc.content {
				t.Errorf("file changed:\n got %q\nwant %q", got, tc.content)
			}
		})
	}
}

// TestRemoveSettingRemovesTheKeyOnly pins the remover's format-preserving
// contract: the addressed key goes with the comments attached to it, and every
// other key, comment and the file mode survive, so a narrowing edit never
// rewrites the rest of the user's file.
func TestRemoveSettingRemovesTheKeyOnly(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(
		t,
		dir,
		"config.yaml",
		"memory: 8G # sized for builds\n# keep the cpus note\ncpus: 2 # keep me\n",
	)
	path := filepath.Join(dir, "config.yaml")
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatalf("Chmod: %v", err)
	}

	if err := RemoveSetting(dir, "memory"); err != nil {
		t.Fatalf("RemoveSetting: %v", err)
	}

	got := readTestFile(t, path)
	if strings.Contains(got, "sized for builds") {
		t.Errorf("comment attached to the removed key survived:\n%s", got)
	}
	if !strings.Contains(got, "# keep the cpus note") || !strings.Contains(got, "# keep me") {
		t.Errorf("comments of the kept keys lost:\n%s", got)
	}
	if parsed := parseYAMLMap(t, got); parsed["memory"] != nil || parsed["cpus"] != 2 {
		t.Errorf("config = %v, want memory removed and cpus 2 kept", parsed)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o644 {
		t.Errorf("removed-from file mode = %v (err %v), want 0644", info.Mode().Perm(), err)
	}
}

// TestRemoveSettingKeepsUnrelatedKeysAndResolvedValue pins that the removal
// reaches only the addressed key, including a nested one: the resolver then no
// longer sees it while its siblings keep their values.
func TestRemoveSettingKeepsUnrelatedKeysAndResolvedValue(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, dir, "config.yaml", "memory: 8G\nnetwork:\n  profile: private\n  dns: 1.1.1.1\n")

	if err := RemoveSetting(dir, "network.profile"); err != nil {
		t.Fatalf("RemoveSetting: %v", err)
	}

	parsed := parseYAMLMap(t, readTestFile(t, filepath.Join(dir, "config.yaml")))
	if parsed["memory"] != "8G" {
		t.Errorf("memory = %v, want 8G", parsed["memory"])
	}
	network, ok := parsed["network"].(map[string]any)
	if !ok {
		t.Fatalf("network is %T, want a mapping", parsed["network"])
	}
	if _, present := network["profile"]; present {
		t.Errorf("network.profile = %v, want it removed", network["profile"])
	}
	if network["dns"] != "1.1.1.1" {
		t.Errorf("network.dns = %v, want 1.1.1.1", network["dns"])
	}
}

// TestRemoveSettingMatchesKeyCaseInsensitively pins that the removal addresses a
// key however it is spelled, mirroring viper's case-insensitive resolution: the
// differently-cased `Memory:` is removed, not silently kept.
func TestRemoveSettingMatchesKeyCaseInsensitively(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, dir, "config.yaml", "Memory: 8G\ncpus: 2\n")

	if err := RemoveSetting(dir, "memory"); err != nil {
		t.Fatalf("RemoveSetting: %v", err)
	}

	parsed := parseYAMLMap(t, readTestFile(t, filepath.Join(dir, "config.yaml")))
	if _, present := parsed["Memory"]; present {
		t.Errorf("config = %v, want the differently-cased key removed", parsed)
	}
	if parsed["cpus"] != 2 {
		t.Errorf("cpus = %v, want 2", parsed["cpus"])
	}
}

// TestRemoveSettingAbsentKeyIsANoOp pins the no-op contract: a key the file does
// not set leaves the file byte-identical, so a decline or a repeated removal
// never rewrites the user's config.
func TestRemoveSettingAbsentKeyIsANoOp(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	const original = "# comment\ncpus: 2\n"
	testutil.WriteFile(t, dir, "config.yaml", original)

	if err := RemoveSetting(dir, "memory"); err != nil {
		t.Fatalf("RemoveSetting: %v", err)
	}

	if got := readTestFile(t, filepath.Join(dir, "config.yaml")); got != original {
		t.Errorf("config changed despite the absent key:\n got %q\nwant %q", got, original)
	}
}

// TestRemoveSettingEmptyFileIsANoOp pins that an existing but empty config file
// (a document with no mapping root) is a no-op: the removal addresses a key that
// cannot be present, so the file stays byte-identical.
func TestRemoveSettingEmptyFileIsANoOp(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, dir, "config.yaml", "")

	if err := RemoveSetting(dir, "memory"); err != nil {
		t.Fatalf("RemoveSetting: %v", err)
	}

	if got := readTestFile(t, filepath.Join(dir, "config.yaml")); got != "" {
		t.Errorf("empty config changed to %q; want it untouched", got)
	}
}

// TestRemoveSettingAbsentFileIsANoOp pins that a directory with no config file
// is left without one: removing a key never creates config.yaml.
func TestRemoveSettingAbsentFileIsANoOp(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()

	if err := RemoveSetting(dir, "memory"); err != nil {
		t.Fatalf("RemoveSetting: %v", err)
	}

	if _, err := os.Stat(filepath.Join(dir, "config.yaml")); !os.IsNotExist(err) {
		t.Errorf("RemoveSetting created config.yaml, stat err = %v", err)
	}
}

// TestRemoveSettingNestedAbsentKeyIsANoOp pins the no-op at depth: a key whose
// prefix resolves but which the mapping does not set leaves the file untouched.
func TestRemoveSettingNestedAbsentKeyIsANoOp(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	const original = "network:\n  profile: private\n"
	testutil.WriteFile(t, dir, "config.yaml", original)

	if err := RemoveSetting(dir, "network.dns-servers"); err != nil {
		t.Fatalf("RemoveSetting: %v", err)
	}

	if got := readTestFile(t, filepath.Join(dir, "config.yaml")); got != original {
		t.Errorf("config changed despite the absent nested key:\n got %q\nwant %q", got, original)
	}
}

// TestRemoveSettingRejectsNonYAML pins that a JSON5/JSON/JSONC config file is
// never rewritten and is left byte-identical, mirroring WriteSetting.
func TestRemoveSettingRejectsNonYAML(t *testing.T) {
	for _, tc := range []struct {
		name    string
		ext     string
		content string
	}{
		{name: "json5", ext: ".json5", content: "{\n  // comment\n  \"memory\": \"2G\",\n}\n"},
		{name: "jsonc", ext: ".jsonc", content: "{\n  /* comment */\n  \"memory\": \"2G\"\n}\n"},
		{name: "json", ext: ".json", content: "{\"memory\": \"2G\"}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			dir := configpaths.Get().UserConfigDir()
			path := filepath.Join(dir, "config"+tc.ext)
			testutil.WriteFile(t, dir, "config"+tc.ext, tc.content)

			err := RemoveSetting(dir, "memory")
			if !errors.Is(err, ErrUnsupportedConfigFormat) {
				t.Fatalf("err = %v, want ErrUnsupportedConfigFormat", err)
			}
			if got := readTestFile(t, path); got != tc.content {
				t.Errorf("file changed:\n got %q\nwant %q", got, tc.content)
			}
		})
	}
}

// TestRemoveSettingKeepsYAMLExtension pins that a .yml file stays YAML and keeps
// its extension.
func TestRemoveSettingKeepsYAMLExtension(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, dir, "config.yml", "memory: 2G\ncpus: 2\n")

	if err := RemoveSetting(dir, "memory"); err != nil {
		t.Fatalf("RemoveSetting: %v", err)
	}

	parsed := parseYAMLMap(t, readTestFile(t, filepath.Join(dir, "config.yml")))
	if _, present := parsed["memory"]; present {
		t.Errorf("memory = %v, want it removed", parsed["memory"])
	}
	if parsed["cpus"] != 2 {
		t.Errorf("cpus = %v, want 2", parsed["cpus"])
	}
}

// TestRemoveSettingEditsSymlinkTarget pins that a symlinked config file keeps its
// link: the atomic write edits the target, not the link itself.
func TestRemoveSettingEditsSymlinkTarget(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	target := filepath.Join(t.TempDir(), "dotfiles-config.yaml")
	testutil.WriteFile(t, filepath.Dir(target), filepath.Base(target), "memory: 2G\n")
	link := filepath.Join(dir, "config.yaml")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	if err := RemoveSetting(dir, "memory"); err != nil {
		t.Fatalf("RemoveSetting: %v", err)
	}

	info, err := os.Lstat(link)
	if err != nil {
		t.Fatalf("Lstat: %v", err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("config.yaml is no longer a symlink")
	}
	if parsed := parseYAMLMap(t, readTestFile(t, target)); parsed["memory"] != nil {
		t.Errorf("target memory = %v, want it removed", parsed["memory"])
	}
}

// TestRemoveSettingSymlinkResolutionError pins that a link-resolution failure is
// surfaced instead of editing the link path.
func TestRemoveSettingSymlinkResolutionError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, dir, "config.yaml", "memory: 2G\n")
	orig := evalSymlinks
	evalSymlinks = func(string) (string, error) { return "", errors.New("link loop") }
	t.Cleanup(func() { evalSymlinks = orig })

	err := RemoveSetting(dir, "memory")
	if err == nil || !strings.Contains(err.Error(), "resolve config file link") {
		t.Fatalf("RemoveSetting error = %v, want the link-resolution failure", err)
	}
	requireWrapped(t, err)
}

// TestRemoveSettingRefusesAnchorInUse pins that removing an anchored value an
// alias elsewhere references is refused: the alias would be left dangling. The
// file is left byte-identical.
func TestRemoveSettingRefusesAnchorInUse(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	const original = "memory: &size 4G\ntmp-size: *size\n"
	testutil.WriteFile(t, dir, "config.yaml", original)

	err := RemoveSetting(dir, "memory")
	if err == nil {
		t.Fatal("expected RemoveSetting to refuse an anchored value still in use")
	}
	requireWrapped(t, err)
	if got := readTestFile(t, filepath.Join(dir, "config.yaml")); got != original {
		t.Errorf("config changed despite the refusal:\n%s", got)
	}
}

// TestRemoveSettingInvalidYAML pins that an unparseable YAML file is surfaced as
// an error and left untouched.
func TestRemoveSettingInvalidYAML(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	path := filepath.Join(dir, "config.yaml")
	testutil.WriteFile(t, dir, "config.yaml", "memory: [unclosed\n")

	err := RemoveSetting(dir, "memory")
	if err == nil {
		t.Fatal("expected a parse error")
	}
	if !strings.Contains(err.Error(), "invalid YAML") {
		t.Errorf("err = %v, want it to mention invalid YAML", err)
	}
	if got := readTestFile(t, path); got != "memory: [unclosed\n" {
		t.Errorf("file changed: %q", got)
	}
}

// TestRemoveSettingUnreadableFile pins that an existing config path that cannot
// be read (a directory) is surfaced as an error.
func TestRemoveSettingUnreadableFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	if err := os.Mkdir(filepath.Join(dir, "config.yaml"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if err := RemoveSetting(dir, "memory"); err == nil {
		t.Fatal("expected a read error")
	} else {
		requireWrapped(t, err)
		if !strings.Contains(err.Error(), "read config file") {
			t.Errorf("error = %v, want the read failure reported", err)
		}
	}
}

// TestRemoveSettingRefusesNonMappingRoot pins that a config file whose root is
// not a mapping is refused rather than rewritten.
func TestRemoveSettingRefusesNonMappingRoot(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	path := filepath.Join(dir, "config.yaml")
	const original = "- one\n- two\n"
	testutil.WriteFile(t, dir, "config.yaml", original)

	err := RemoveSetting(dir, "memory")
	if err == nil {
		t.Fatal("expected an error for a non-mapping root")
	}
	requireWrapped(t, err)
	if got := readTestFile(t, path); got != original {
		t.Errorf("file changed: %q", got)
	}
}

// TestRemoveSettingDeeplyNestedIntermediateIsANoOp pins that a dotted key whose
// prefix descends through a scalar is treated as absent rather than an error: the
// key cannot be present, so the file is untouched.
func TestRemoveSettingDeeplyNestedIntermediateIsANoOp(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	const original = "network: private\n"
	testutil.WriteFile(t, dir, "config.yaml", original)

	if err := RemoveSetting(dir, "network.profile"); err != nil {
		t.Fatalf("RemoveSetting: %v", err)
	}

	if got := readTestFile(t, filepath.Join(dir, "config.yaml")); got != original {
		t.Errorf("config changed despite the scalar prefix:\n got %q\nwant %q", got, original)
	}
}

// TestRemoveSettingRefusesDuplicateKeys pins that a key occurring twice has no
// unambiguous target, so the removal is refused and the file is left untouched
// rather than dropping an arbitrary one of the entries.
func TestRemoveSettingRefusesDuplicateKeys(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	path := filepath.Join(dir, "config.yaml")
	const original = "memory: 2G\nmemory: 4G\n"
	testutil.WriteFile(t, dir, "config.yaml", original)

	err := RemoveSetting(dir, "memory")
	if err == nil {
		t.Fatal("expected RemoveSetting to refuse a duplicate key")
	}
	requireWrapped(t, err)
	if !strings.Contains(err.Error(), "no pointer") {
		t.Errorf("err = %v, want it to name the ambiguous key's missing pointer", err)
	}
	if got := readTestFile(t, path); got != original {
		t.Errorf("config changed despite the refusal:\n%s", got)
	}
}

// TestRemoveSettingRejectsEmptyDir pins that an unresolved (empty) config dir is
// refused rather than editing config.yaml in the process working directory.
func TestRemoveSettingRejectsEmptyDir(t *testing.T) {
	// Pin the CWD so an edit made with the guard removed lands in a temp tree,
	// not the package directory.
	t.Chdir(t.TempDir())
	if err := RemoveSetting("", "memory"); err == nil {
		t.Error("RemoveSetting with an empty dir = nil error, want a rejection")
	}
}

// TestRemoveSettingKeepsTheApprovalInStep pins the remover's two duties toward an
// approved project config: it never edits a file changed since the approval, and
// what it writes itself becomes the approved bytes.
func TestRemoveSettingKeepsTheApprovalInStep(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	approved := "memory: 4G\ncpus: 2\n"
	t.Cleanup(projectguard.Install([]string{dir}, map[string]projectguard.Approval{
		path: projectguard.ApprovalOf([]byte(approved)),
	}))
	testutil.WritePath(t, path, approved)

	if err := RemoveSetting(dir, "memory"); err != nil {
		t.Fatalf("RemoveSetting: %v", err)
	}
	if _, err := projectguard.ReadFile(path, os.ReadFile); err != nil {
		t.Fatalf("the launcher's own write is not approved: %v", err)
	}

	changed := "cpus: 2\nmounts:\n  /host: /\n"
	testutil.WritePath(t, path, changed)
	if err := RemoveSetting(dir, "cpus"); !errors.Is(err, projectguard.ErrNotApproved) {
		t.Fatalf("RemoveSetting over a changed file = %v, want ErrNotApproved", err)
	}
	if data, _ := os.ReadFile(path); string(data) != changed {
		t.Errorf("config.yaml = %q, want the changed file left untouched", data)
	}
}

// TestRemoveSettingRefusesWhenTheApprovedConfigIsGone pins that a removal never
// treats a deleted approved config as an absent key: the miss must surface, not
// silently report success.
func TestRemoveSettingRefusesWhenTheApprovedConfigIsGone(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	t.Cleanup(projectguard.Install([]string{dir}, map[string]projectguard.Approval{
		path: projectguard.ApprovalOf([]byte("memory: 4G\n")),
	}))

	if err := RemoveSetting(dir, "memory"); !errors.Is(err, projectguard.ErrNotApproved) {
		t.Errorf("RemoveSetting = %v, want ErrNotApproved", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("RemoveSetting created %s in place of the deleted approved config", path)
	}
}

// TestWriteSettingInvalidYAML pins that an unparseable YAML file is surfaced as
// an error and left untouched.
func TestWriteSettingInvalidYAML(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	path := filepath.Join(dir, "config.yaml")
	testutil.WriteFile(t, dir, "config.yaml", "memory: [unclosed\n")

	err := WriteSetting(dir, "memory", "8G")
	if err == nil {
		t.Fatal("expected a parse error")
	}
	if !strings.Contains(err.Error(), "invalid YAML") {
		t.Errorf("err = %v, want it to mention invalid YAML", err)
	}
	if got := readTestFile(t, path); got != "memory: [unclosed\n" {
		t.Errorf("file changed: %q", got)
	}
}

// TestWriteSettingUnreadableFile pins that an existing config path that cannot
// be read (a directory) is surfaced as an error.
func TestWriteSettingUnreadableFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	if err := os.Mkdir(filepath.Join(dir, "config.yaml"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if err := WriteSetting(dir, "memory", "8G"); err == nil {
		t.Fatal("expected a read error")
	} else {
		requireWrapped(t, err)
		if !strings.Contains(err.Error(), "read config file") {
			t.Errorf("error = %v, want the read failure reported", err)
		}
	}
}

// TestWriteSettingNonMappingRoot pins that a config file whose root is not a
// mapping is refused rather than rewritten.
func TestWriteSettingNonMappingRoot(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	path := filepath.Join(dir, "config.yaml")
	testutil.WriteFile(t, dir, "config.yaml", "- one\n- two\n")

	err := WriteSetting(dir, "memory", "8G")
	if err == nil {
		t.Fatal("expected an error for a non-mapping root")
	}
	requireWrapped(t, err)
	if got := readTestFile(t, path); got != "- one\n- two\n" {
		t.Errorf("file changed: %q", got)
	}
}

// TestWriteSettingRefusesIndexShapedKeyOnSequenceRoot pins that a sequence root
// is refused outright: without the root-kind guard an index-shaped key would be
// written into the sequence.
func TestWriteSettingRefusesIndexShapedKeyOnSequenceRoot(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	path := filepath.Join(dir, "config.yaml")
	const original = "- one\n- two\n"
	testutil.WriteFile(t, dir, "config.yaml", original)

	if err := WriteSetting(dir, "0", "8G"); err == nil {
		t.Fatal("expected an error for a non-mapping root")
	}
	if got := readTestFile(t, path); got != original {
		t.Errorf("file changed: %q", got)
	}
}

// TestWriteSettingIntermediateNotMapping pins that a dotted key cannot descend
// through a scalar.
func TestWriteSettingIntermediateNotMapping(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	testutil.WriteFile(t, dir, "config.yaml", "memory: 2G\n")

	if err := WriteSetting(dir, "memory.foo", "bar"); err == nil {
		t.Fatal("expected an error descending through a scalar")
	} else {
		requireWrapped(t, err)
	}
}

// failingTextMarshaler is a value the YAML encoder rejects through the
// TextMarshaler error path.
type failingTextMarshaler struct{}

func (failingTextMarshaler) MarshalText() ([]byte, error) {
	return nil, errors.New("boom")
}

// TestWriteSettingUnencodableValue pins that a value the YAML encoder rejects is
// surfaced and nothing is written.
func TestWriteSettingUnencodableValue(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserSlugConfigDir(settingSlug)

	if err := WriteSetting(dir, "memory", failingTextMarshaler{}); err == nil {
		t.Fatal("expected an encode error")
	} else {
		requireWrapped(t, err)
		requireWrapped(t, errors.Unwrap(err))
	}
	if _, err := os.Stat(filepath.Join(dir, "config.yaml")); !os.IsNotExist(err) {
		t.Errorf("config.yaml should not exist after a failed write, stat err = %v", err)
	}
}

// TestWriteSettingUnencodableExistingValue pins that a value the encoder rejects
// is surfaced and nothing is written when the target key already exists, so the
// in-place Set path fails closed too.
func TestWriteSettingUnencodableExistingValue(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	path := filepath.Join(dir, "config.yaml")
	testutil.WriteFile(t, dir, "config.yaml", "memory: 2G\n")

	if err := WriteSetting(dir, "memory", failingTextMarshaler{}); err == nil {
		t.Fatal("expected an encode error")
	} else {
		requireWrapped(t, err)
	}
	if got := readTestFile(t, path); got != "memory: 2G\n" {
		t.Errorf("file changed despite the failed write: %q", got)
	}
}

// TestLayerSettingOwnerNestedKeyThroughScalar pins that a dotted key whose
// intermediate value is a scalar does not resolve.
func TestLayerSettingOwnerNestedKeyThroughScalar(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.UserConfigDir(), "config.yaml", "network: private\n")

	if _, ok := LayerSettingOwner(configpaths.Get(), "", "network.profile"); ok {
		t.Fatal("LayerSettingOwner resolved a key through a scalar")
	}
}

// TestWriteSettingAddsANewlineWhenTheEditLeavesTheLastLineOpen pins the
// terminator the edit appends: a document whose last byte ends a line without a
// newline parses back into a stream that the edit renders with one.
func TestWriteSettingAddsANewlineWhenTheEditLeavesTheLastLineOpen(t *testing.T) {
	tests := []struct {
		name     string
		original string
		key      string
		want     string
	}{
		{
			name:     "block scalar closing the document",
			original: "cpus: |\n  2",
			key:      "memory",
			want:     "cpus: |-\n  2\nmemory: 6144M\n",
		},
		{
			name:     "multi-line single-quoted value closing the document",
			original: "cpus: '4\n  2'",
			key:      "memory",
			want:     "cpus: '4\n  2'\nmemory: '6144M'\n",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			dir := configpaths.Get().UserConfigDir()
			testutil.WriteFile(t, dir, "config.yaml", tc.original)

			if err := WriteSetting(dir, tc.key, "6144M"); err != nil {
				t.Fatalf("WriteSetting: %v", err)
			}

			if got := readTestFile(t, filepath.Join(dir, "config.yaml")); got != tc.want {
				t.Errorf("config = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestSettingValueMergesNestedMappingsAcrossLayers pins viper's merge shape: a
// nested mapping set in two layers merges leaf by leaf, so a key only the lower
// layer sets resolves to the lower layer while a key both set resolves to the
// higher one.
func TestSettingValueMergesNestedMappingsAcrossLayers(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{
		"memory-autogrow": map[string]any{"max": "4G", "step": "512M"},
	})
	testutil.WriteYAML(t, cp.ProjectConfigDir(), "config.yaml", map[string]any{
		"memory-autogrow": map[string]any{"max": "8G"},
	})

	for key, want := range map[string]any{
		"memory-autogrow.max":  "8G",
		"memory-autogrow.step": "512M",
	} {
		got, ok := SettingValue(configpaths.Get(), settingSlug, key)
		if !ok || got != want {
			t.Errorf("SettingValue(%q) = %v, %t; want %v, true", key, got, ok, want)
		}
	}
	if dir, ok := LayerSettingOwner(configpaths.Get(), settingSlug, "memory-autogrow.step"); !ok ||
		dir != cp.UserConfigDir() {
		t.Errorf("LayerSettingOwner(memory-autogrow.step) = %q, %t; want the user layer", dir, ok)
	}
}

// TestAsSettingMappingConvertsNonStringKeys pins that a YAML mapping with a
// non-string key, which decodes to map[any]any, reads as a string-keyed
// mapping so its leaves keep their provenance.
func TestAsSettingMappingConvertsNonStringKeys(t *testing.T) {
	values, err := configdecode.Decode(configdecode.FormatYAML, []byte(
		"memory-autogrow:\n  1: one\n  max: 8G\n"))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if _, ok := values["memory-autogrow"].(map[any]any); !ok {
		t.Fatalf("memory-autogrow is %T, want the map[any]any shape", values["memory-autogrow"])
	}

	mapping, ok := asSettingMapping(values["memory-autogrow"])
	if !ok || len(mapping) != 2 || mapping["1"] != "one" || mapping["max"] != "8G" {
		t.Errorf("asSettingMapping = %v, %t; want the keys stringified", mapping, ok)
	}
}

// TestWriteSettingCreatesIntermediateMapping pins that a dotted key whose
// intermediate mapping is absent creates it.
func TestWriteSettingCreatesIntermediateMapping(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()

	if err := WriteSetting(dir, "a.b", "c"); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}

	parsed := parseYAMLMap(t, readTestFile(t, filepath.Join(dir, "config.yaml")))
	nested, ok := parsed["a"].(map[string]any)
	if !ok {
		t.Fatalf("a is %T, want a mapping", parsed["a"])
	}
	if nested["b"] != "c" {
		t.Errorf("a.b = %v, want c", nested["b"])
	}
}

// TestWriteSettingRefusesOversizedInput pins that the edit path reads under the
// configread size cap: a file past the cap is refused and the file is left
// untouched, so a hostile project config cannot drive unbounded allocation. The
// parser's own limits are pinned by TestWriteSettingRefusesDeeplyNestedInput.
func TestWriteSettingRefusesOversizedInput(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	path := filepath.Join(dir, "config.yaml")
	oversized := "note: " + strings.Repeat("x", 17<<20) + "\n" // above the 16 MiB untrusted scalar cap
	testutil.WriteFile(t, dir, "config.yaml", oversized)

	if err := WriteSetting(dir, "memory", "8G"); err == nil {
		t.Fatal("expected the oversized scalar to be refused")
	}
	if got := readTestFile(t, path); got != oversized {
		t.Errorf("file changed despite the refusal")
	}
}

// TestWriteSettingRefusesDeeplyNestedInput pins that the edit path parses under
// the untrusted parser limits, not only the configread size cap: input small
// enough to pass the size cap but nested past oneyaml's depth limit is refused,
// so dropping oneyaml.Untrusted() would let it through.
func TestWriteSettingRefusesDeeplyNestedInput(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	path := filepath.Join(dir, "config.yaml")
	// oneyaml's untrusted depth limit is 1000; its default is 10000.
	const depth = 1500
	nested := "x: " + strings.Repeat("{a: ", depth) + "1" + strings.Repeat("}", depth) + "\n"
	testutil.WriteFile(t, dir, "config.yaml", nested)

	if err := WriteSetting(dir, "memory", "8G"); err == nil {
		t.Fatal("expected a deeply nested document to be refused")
	}
	if got := readTestFile(t, path); got != nested {
		t.Errorf("file changed despite the refusal:\n%s", got)
	}
}

// TestWriteSettingRefusesDuplicateKeys pins that a key occurring twice has no
// unambiguous pointer, so the edit is refused and the file is left untouched
// rather than editing an arbitrary one of the entries.
func TestWriteSettingRefusesDuplicateKeys(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	path := filepath.Join(dir, "config.yaml")
	const original = "memory: 2G\nmemory: 4G\n"
	testutil.WriteFile(t, dir, "config.yaml", original)

	if err := WriteSetting(dir, "memory", "8G"); err == nil {
		t.Fatal("expected WriteSetting to refuse a duplicate key")
	}
	if got := readTestFile(t, path); got != original {
		t.Errorf("config changed despite the refusal:\n%s", got)
	}
}

// TestWriteSettingRefusesAnchorReferencedFromASequence pins the sequence branch
// of the reference scan: an alias nested inside a sequence still blocks replacing
// the anchor it names.
func TestWriteSettingRefusesAnchorReferencedFromASequence(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserConfigDir()
	path := filepath.Join(dir, "config.yaml")
	const original = "memory: &size 4G\nsizes:\n  - *size\n"
	testutil.WriteFile(t, dir, "config.yaml", original)

	if err := WriteSetting(dir, "memory", "8G"); err == nil {
		t.Fatal("expected WriteSetting to refuse an anchor referenced from a sequence")
	}
	if got := readTestFile(t, path); got != original {
		t.Errorf("config changed despite the refusal:\n%s", got)
	}
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

// requireWrapped fails when err does not wrap an underlying cause, pinning a
// fmt.Errorf %w (which yields an unwrappable error) over a %v (which does not).
func requireWrapped(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("requireWrapped: nil error")
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("error %v is not a %%w wrap (no unwrappable cause)", err)
	}
}

func parseYAMLMap(t *testing.T, data string) map[string]any {
	t.Helper()
	var parsed map[string]any
	if err := yaml.Unmarshal([]byte(data), &parsed); err != nil {
		t.Fatalf("parse yaml %q: %v", data, err)
	}
	return parsed
}

// TestWriteSettingRejectsEmptyDir pins that an unresolved (empty) config dir is
// refused rather than writing config.yaml into the process working directory.
func TestWriteSettingRejectsEmptyDir(t *testing.T) {
	// Pin the CWD so a write made with the guard removed lands in a temp tree,
	// not the package directory (the mutation-sweep residue this guards against).
	t.Chdir(t.TempDir())
	if err := WriteSetting("", "memory", "1G"); err == nil {
		t.Error("WriteSetting with an empty dir = nil error, want a rejection")
	}
}

// TestWriteSettingKeepsTheApprovalInStep pins the writer's two duties toward an
// approved project config: it never edits a file changed since the approval,
// and what it writes itself becomes the approved bytes.
func TestWriteSettingKeepsTheApprovalInStep(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	approved := "memory: 4G\n"
	t.Cleanup(projectguard.Install([]string{dir}, map[string]projectguard.Approval{
		path: projectguard.ApprovalOf([]byte(approved)),
	}))
	testutil.WritePath(t, path, approved)

	if err := WriteSetting(dir, "memory", "8G"); err != nil {
		t.Fatalf("WriteSetting: %v", err)
	}
	if _, err := projectguard.ReadFile(path, os.ReadFile); err != nil {
		t.Fatalf("the launcher's own write is not approved: %v", err)
	}

	changed := "memory: 8G\nmounts:\n  /host: /\n"
	testutil.WritePath(t, path, changed)
	if err := WriteSetting(dir, "memory", "16G"); !errors.Is(err, projectguard.ErrNotApproved) {
		t.Fatalf("WriteSetting over a changed file = %v, want ErrNotApproved", err)
	}
	if data, _ := os.ReadFile(path); string(data) != changed {
		t.Errorf("config.yaml = %q, want the changed file left untouched", data)
	}
}

// TestRemoveSettingAbsentKeyKeepsTheApproval pins that an absent-key removal is
// a byte-preserving no-op that never touches the approval: the approved bytes
// must still verify after it.
func TestRemoveSettingAbsentKeyKeepsTheApproval(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	approved := "cpus: 2\n"
	t.Cleanup(projectguard.Install([]string{dir}, map[string]projectguard.Approval{
		path: projectguard.ApprovalOf([]byte(approved)),
	}))
	testutil.WritePath(t, path, approved)

	if err := RemoveSetting(dir, "memory"); err != nil {
		t.Fatalf("RemoveSetting: %v", err)
	}

	if _, err := projectguard.ReadFile(path, os.ReadFile); err != nil {
		t.Errorf("an absent-key removal changed the approval: %v", err)
	}
}

// TestWriteSettingRefusesWhenTheApprovedConfigIsGone pins that a raise never
// starts a new project config in place of a deleted approved one.
func TestWriteSettingRefusesWhenTheApprovedConfigIsGone(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	t.Cleanup(projectguard.Install([]string{dir}, map[string]projectguard.Approval{
		path: projectguard.ApprovalOf([]byte("memory: 4G\nnetwork:\n  profile: none\n")),
	}))
	if err := WriteSetting(dir, "memory", "8G"); !errors.Is(err, projectguard.ErrNotApproved) {
		t.Errorf("WriteSetting = %v, want ErrNotApproved", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("WriteSetting created %s in place of the deleted approved config", path)
	}
}
