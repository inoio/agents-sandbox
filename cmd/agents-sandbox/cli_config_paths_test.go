package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// wantConfigPathsHint renders the stderr guidance sentence config paths prints,
// naming the committed project config and the generic user config dir, plus
// the group sentence when hasGroups is set.
func wantConfigPathsHint(hasGroups bool) string {
	hint := "Repo-wide settings belong in the committed project config (.agents-sandbox/config.yaml)" +
		" so every clone shares them; machine-specific settings belong in the generic user config (" +
		configpaths.Get().UserConfigDir() + ")."
	if hasGroups {
		hint += " Directory-group settings belong in that group's .agents-sandbox/config.yaml."
	}
	return hint
}

// configPathsGroupFixture builds a real-path layout under a pinned HOME with an
// outer project group holding a config.yaml and an inner group holding only its
// .agents-sandbox directory, then chdirs into a project under the inner group.
// It returns the canonical outer and inner group config dirs.
func configPathsGroupFixture(t *testing.T) (outerConfigDir, innerConfigDir string) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME"} {
		t.Setenv(name, t.TempDir())
	}
	t.Setenv("HOME", home)
	configpathstest.WithRealConfigPaths(t)
	outerConfigDir = filepath.Join(home, "group", configpaths.ProjectConfigDir)
	innerConfigDir = filepath.Join(home, "group", "inner", configpaths.ProjectConfigDir)
	projectRoot := filepath.Join(home, "group", "inner", "proj")
	for _, dir := range []string{outerConfigDir, innerConfigDir, projectRoot} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(
		filepath.Join(outerConfigDir, "config.yaml"),
		[]byte("cpus: 2\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	t.Chdir(projectRoot)
	configpathstest.WithWorkspaceRootLocator(t, func(string) (string, bool) { return projectRoot, true })
	return outerConfigDir, innerConfigDir
}

func TestConfigPathsPrintsLayersToStdout(t *testing.T) {
	cmd, ui := setupCommandFixtures(t, cmdConfig, "paths")
	cp := configpaths.Get()
	// A file in the generic user layer proves Present is read per layer: that
	// line must not be flagged (missing) while the empty layers are.
	testutil.WriteFile(t, cp.UserConfigDir(), "config.yaml", "cpus: 2\n")
	slug := git.MustRepoSlug()

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config paths: %v", err)
	}

	perSlug := filepath.Join(cp.UserConfigDir(), slug)
	want := []string{
		"config layers (lowest to highest precedence):",
		"  generic user config  " + cp.UserConfigDir(),
		"  per-project user config  " + perSlug + "  (missing)",
		"  project config  " + cp.ProjectConfigDir() + "  (missing)",
		"  env  AGENTS_SANDBOX_*",
		"  flags",
		"repo slug:  " + slug,
	}
	if len(ui.OutCalls) != len(want) {
		t.Fatalf(
			"config paths wrote %d stdout lines, want %d:\n%s",
			len(ui.OutCalls),
			len(want),
			strings.Join(ui.OutCalls, "\n"),
		)
	}
	for i, line := range want {
		if ui.OutCalls[i] != line {
			t.Errorf("stdout line %d = %q, want %q", i, ui.OutCalls[i], line)
		}
	}
}

func TestConfigPathsPrintsHintToStderr(t *testing.T) {
	cmd, ui := setupCommandFixtures(t, cmdConfig, "paths")

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config paths: %v", err)
	}

	if !slices.Contains(ui.InfoCalls, wantConfigPathsHint(false)) {
		t.Errorf("stderr hint missing; InfoCalls=%q", ui.InfoCalls)
	}
	if out := strings.Join(ui.OutCalls, "\n"); strings.Contains(out, "Repo-wide settings belong") {
		t.Errorf("the hint must go to stderr only, got it on stdout:\n%s", out)
	}
}

func TestConfigPathsIsQuietAware(t *testing.T) {
	cmd, ui := setupCommandFixtures(t, cmdConfig, "paths", "--quiet")

	if err := cmd.Execute(); err != nil {
		t.Fatalf("config paths --quiet: %v", err)
	}

	if len(ui.OutCalls) != 0 {
		t.Errorf("--quiet must suppress the layer block and the repo slug, got: %v", ui.OutCalls)
	}
	if !slices.Contains(ui.InfoCalls, wantConfigPathsHint(false)) {
		t.Errorf("--quiet must still print the stderr hint; InfoCalls=%q", ui.InfoCalls)
	}
}

// TestConfigPathsResolvesOutsideRepo pins that config paths works from a
// directory that is not in a repository: git.MustRepoSlug() falls back to the
// non-repo identity, so the command must still print the layers and a slug.
func TestConfigPathsResolvesOutsideRepo(t *testing.T) {
	t.Chdir(t.TempDir())

	cmd, ui := setupCommandFixtures(t, cmdConfig, "paths")
	if err := cmd.Execute(); err != nil {
		t.Fatalf("config paths outside a repo: %v", err)
	}

	slug := git.MustRepoSlug()
	if slug == "" {
		t.Fatal("git.MustRepoSlug() outside a repo returned an empty slug")
	}
	if out := strings.Join(ui.OutCalls, "\n"); !strings.Contains(out, "repo slug:  "+slug) {
		t.Errorf("config paths must report the non-repo slug %q, got:\n%s", slug, out)
	}
	if !slices.Contains(ui.InfoCalls, wantConfigPathsHint(false)) {
		t.Errorf("config paths must print the stderr hint outside a repo; InfoCalls=%q", ui.InfoCalls)
	}
}

// TestConfigPathsPrintsApprovedGroupLayersInOrder pins that config paths shows
// approved nested group layers between the generic user layer and the per-slug
// layer, flags a group without a config file as missing, and appends the group
// sentence to the hint.
func TestConfigPathsPrintsApprovedGroupLayersInOrder(t *testing.T) {
	outerConfigDir, innerConfigDir := configPathsGroupFixture(t)
	approveGroupConfigs(t)
	slug := git.MustRepoSlug()
	cp := configpaths.Get()
	ui := &termiotest.Mock{}

	if err := execute([]string{cmdConfig, cmdPaths}, ui); err != nil {
		t.Fatalf("config paths: %v", err)
	}

	perSlug := filepath.Join(cp.UserConfigDir(), slug)
	want := []string{
		"config layers (lowest to highest precedence):",
		"  generic user config  " + cp.UserConfigDir() + "  (missing)",
		"  group config  " + outerConfigDir,
		"  group config  " + innerConfigDir + "  (missing)",
		"  per-project user config  " + perSlug + "  (missing)",
		"  project config  " + cp.ProjectConfigDir() + "  (missing)",
		"  env  AGENTS_SANDBOX_*",
		"  flags",
		"repo slug:  " + slug,
	}
	if len(ui.OutCalls) != len(want) {
		t.Fatalf(
			"config paths wrote %d stdout lines, want %d:\n%s",
			len(ui.OutCalls),
			len(want),
			strings.Join(ui.OutCalls, "\n"),
		)
	}
	for i, line := range want {
		if ui.OutCalls[i] != line {
			t.Errorf("stdout line %d = %q, want %q", i, ui.OutCalls[i], line)
		}
	}
	if !slices.Contains(ui.InfoCalls, wantConfigPathsHint(true)) {
		t.Errorf("group hint missing; InfoCalls=%q", ui.InfoCalls)
	}
}

func TestConfigPathsQuietStillPrintsGroupHint(t *testing.T) {
	configPathsGroupFixture(t)
	approveGroupConfigs(t)
	ui := &termiotest.Mock{}

	if err := execute([]string{cmdConfig, cmdPaths, "--quiet"}, ui); err != nil {
		t.Fatalf("config paths --quiet: %v", err)
	}

	if len(ui.OutCalls) != 0 {
		t.Errorf("--quiet must suppress the layer block and the repo slug, got: %v", ui.OutCalls)
	}
	if !slices.Contains(ui.InfoCalls, wantConfigPathsHint(true)) {
		t.Errorf("--quiet must still print the group hint; InfoCalls=%q", ui.InfoCalls)
	}
}

// TestConfigPathsOmitsUnapprovedGroup pins that config paths is non-applying:
// an unapproved group is warned about and left out of both the layer rows and
// the hint.
func TestConfigPathsOmitsUnapprovedGroup(t *testing.T) {
	_, groupConfig := newGroupGateFixture(t)
	if err := os.WriteFile(filepath.Join(groupConfig, "config.yaml"), []byte("cpus: 4\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	slug := git.MustRepoSlug()
	cp := configpaths.Get()
	ui := &termiotest.Mock{}

	if err := execute([]string{cmdConfig, cmdPaths}, ui); err != nil {
		t.Fatalf("config paths: %v", err)
	}

	perSlug := filepath.Join(cp.UserConfigDir(), slug)
	want := []string{
		"config layers (lowest to highest precedence):",
		"  generic user config  " + cp.UserConfigDir() + "  (missing)",
		"  per-project user config  " + perSlug + "  (missing)",
		"  project config  " + cp.ProjectConfigDir() + "  (missing)",
		"  env  AGENTS_SANDBOX_*",
		"  flags",
		"repo slug:  " + slug,
	}
	if len(ui.OutCalls) != len(want) {
		t.Fatalf(
			"config paths wrote %d stdout lines, want %d:\n%s",
			len(ui.OutCalls),
			len(want),
			strings.Join(ui.OutCalls, "\n"),
		)
	}
	for i, line := range want {
		if ui.OutCalls[i] != line {
			t.Errorf("stdout line %d = %q, want %q", i, ui.OutCalls[i], line)
		}
	}
	if !slices.Contains(ui.InfoCalls, wantConfigPathsHint(false)) {
		t.Errorf("unapproved group must not add the group hint; InfoCalls=%q", ui.InfoCalls)
	}
	warnings := strings.Join(ui.WarnCalls, "\n")
	if !strings.Contains(warnings, groupConfig) || !strings.Contains(warnings, "not approved yet") {
		t.Errorf("WarnCalls = %q, want the unapproved group named", ui.WarnCalls)
	}
}

// TestEnvLayerGlobCoversConfigLayers walks the layers the command prints and
// proves the env-column mapping cannot silently blank: every layer name is one
// of the exported LayerName* constants, each env layer has a glob, and the flags
// layer does not.
func TestEnvLayerGlobCoversConfigLayers(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	known := map[string]bool{
		viperconfig.LayerNameGenericUserConfig: true,
		viperconfig.LayerNameGroupConfig:       true,
		viperconfig.LayerNamePerSlugUserConfig: true,
		viperconfig.LayerNameProjectConfig:     true,
		viperconfig.LayerNameEnv:               true,
		viperconfig.LayerNameFlags:             true,
	}

	for _, layer := range viperconfig.ConfigLayers(configpaths.Get(), "widget-bbb") {
		if !known[layer.Name] {
			t.Errorf("layer name %q is not one of the exported LayerName* constants", layer.Name)
		}
		switch layer.Name {
		case viperconfig.LayerNameEnv:
			if envLayerGlob(layer.Name) == "" {
				t.Errorf("env layer %q must map to a non-empty glob", layer.Name)
			}
		case viperconfig.LayerNameFlags:
			if envLayerGlob(layer.Name) != "" {
				t.Errorf("flags layer must not carry a glob, got %q", envLayerGlob(layer.Name))
			}
		}
	}
}
