package reprovision

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	cmp "github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

func TestWarnUnprovisionedDependenciesWarnsForTheOpencodeConfigDir(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	hostHome, _ := configpaths.Get().UserHomeDir()
	manifest := writeHostManifest(t, hostHome, `{"dependencies": {"zod": "4.1.8"}}`)
	opencode, _ := agent.Lookup("opencode2")
	ui := termiotest.NewTestMock(t)

	WarnUnprovisionedDependencies(agent.Resolve(opencode), &ConfigFiles{}, nil, true, &ui)

	if len(ui.WarnCalls) != 1 {
		t.Fatalf("warnings = %v, want exactly one", ui.WarnCalls)
	}
	warning := ui.WarnCalls[0]
	for _, want := range []string{manifest, "node_modules", "package.json", "continuing", "recipes/opencode-plugin-dependencies.html"} {
		if !strings.Contains(warning, want) {
			t.Errorf("warning %q does not mention %q", warning, want)
		}
	}
}

func TestWarnUnprovisionedDependenciesSilentWhenHostProvisioningIsDisabled(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	hostHome, _ := configpaths.Get().UserHomeDir()
	writeHostManifest(t, hostHome, `{"dependencies": {"zod": "4.1.8"}}`)
	opencode, _ := agent.Lookup("opencode2")
	ui := termiotest.NewTestMock(t)

	WarnUnprovisionedDependencies(agent.Resolve(opencode), &ConfigFiles{}, nil, false, &ui)

	if len(ui.WarnCalls) != 0 {
		t.Errorf("warnings = %v, want none", ui.WarnCalls)
	}
}

func TestWarnUnprovisionedDependenciesSilentWhenHomeOrMirrorSuppliesTheManifest(t *testing.T) {
	suppliedManifest := map[string][]byte{"/home/dev/.config/opencode/package.json": []byte("{}")}
	cases := map[string]*ConfigFiles{
		"home":   {HomeFiles: suppliedManifest},
		"mirror": {Mirror: suppliedManifest},
	}
	for name, files := range cases {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			hostHome, _ := configpaths.Get().UserHomeDir()
			writeHostManifest(t, hostHome, `{"dependencies": {"zod": "4.1.8"}}`)
			opencode, _ := agent.Lookup("opencode2")
			ui := termiotest.NewTestMock(t)

			WarnUnprovisionedDependencies(agent.Resolve(opencode), files, nil, true, &ui)

			if len(ui.WarnCalls) != 0 {
				t.Errorf("warnings = %v, want none", ui.WarnCalls)
			}
		})
	}
}

func TestWarnUnprovisionedDependenciesSilentForAgentsNotProvisioningTheOpencodeDir(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	hostHome, _ := configpaths.Get().UserHomeDir()
	writeHostManifest(t, hostHome, `{"dependencies": {"zod": "4.1.8"}}`)
	claude, _ := agent.Lookup("claude-code")
	ui := termiotest.NewTestMock(t)

	WarnUnprovisionedDependencies(agent.Resolve(claude), &ConfigFiles{}, nil, true, &ui)

	if len(ui.WarnCalls) != 0 {
		t.Errorf("warnings = %v, want none", ui.WarnCalls)
	}
}

func TestWarnUnprovisionedDependenciesSilentForAgentsWithoutProvisionRules(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	hostHome, _ := configpaths.Get().UserHomeDir()
	writeHostManifest(t, hostHome, `{"dependencies": {"zod": "4.1.8"}}`)
	ui := termiotest.NewTestMock(t)

	WarnUnprovisionedDependencies(agent.Resolve(plainAgent{}), &ConfigFiles{}, nil, true, &ui)

	if len(ui.WarnCalls) != 0 {
		t.Errorf("warnings = %v, want none", ui.WarnCalls)
	}
}

// TestWarnUnprovisionedDependenciesNeverResolvesAgainstTheWorkingDirectory
// pins that an unknown host home skips the check instead of reading the
// config dir relative to the current directory.
func TestWarnUnprovisionedDependenciesNeverResolvesAgainstTheWorkingDirectory(t *testing.T) {
	configpathstest.WithMockConfigPathsHomeError(t, errors.New("no home"))
	workingDir := t.TempDir()
	writeHostManifest(t, workingDir, `{"dependencies": {"zod": "4.1.8"}}`)
	t.Chdir(workingDir)
	opencode, _ := agent.Lookup("opencode2")
	ui := termiotest.NewTestMock(t)

	WarnUnprovisionedDependencies(agent.Resolve(opencode), &ConfigFiles{}, nil, true, &ui)

	if len(ui.WarnCalls) != 0 {
		t.Errorf("warnings = %v, want none", ui.WarnCalls)
	}
}

func TestUnprovisionedDependencyManifestsReportsDeclaredDependencies(t *testing.T) {
	hostHome := t.TempDir()
	manifest := writeHostManifest(t, hostHome, `{"dependencies": {"zod": "4.1.8"}}`)

	got := unprovisionedDependencyManifests(
		[]agent.ProvisionRule{opencodeLikeRule}, hostHome, nil, nil,
	)

	if diff := cmp.Diff([]string{manifest}, got, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("manifests = %v, want [%s] (-want +got):\n%s", got, manifest, diff)
	}
}

func TestUnprovisionedDependencyManifestsIgnoresManifestsWithoutDependencies(t *testing.T) {
	cases := map[string]string{
		"empty dependencies":     `{"dependencies": {}}`,
		"no dependencies key":    `{"name": "config"}`,
		"only devDependencies":   `{"devDependencies": {"typescript": "5.0.0"}}`,
		"malformed json":         `{"dependencies": `,
		"dependencies not a map": `{"dependencies": "zod"}`,
		// JSON.parse keeps the last duplicate key, so npm sees no dependencies here.
		"dependencies overridden by a non-map": `{"dependencies": {"zod": "4.1.8"}, "dependencies": 5}`,
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			hostHome := t.TempDir()
			writeHostManifest(t, hostHome, content)

			got := unprovisionedDependencyManifests(
				[]agent.ProvisionRule{opencodeLikeRule}, hostHome, nil, nil,
			)

			if len(got) != 0 {
				t.Errorf("manifests = %v, want none", got)
			}
		})
	}
}

func TestUnprovisionedDependencyManifestsIgnoresMissingManifest(t *testing.T) {
	got := unprovisionedDependencyManifests(
		[]agent.ProvisionRule{opencodeLikeRule}, t.TempDir(), nil, nil,
	)

	if len(got) != 0 {
		t.Errorf("manifests = %v, want none", got)
	}
}

func TestUnprovisionedDependencyManifestsIgnoresRulesThatCopyNodeModules(t *testing.T) {
	hostHome := t.TempDir()
	writeHostManifest(t, hostHome, `{"dependencies": {"zod": "4.1.8"}}`)
	copiesEverything := agent.ProvisionRule{Dir: ".config/opencode", Patterns: []string{"**"}}

	got := unprovisionedDependencyManifests(
		[]agent.ProvisionRule{copiesEverything}, hostHome, nil, nil,
	)

	if len(got) != 0 {
		t.Errorf("manifests = %v, want none", got)
	}
}

func TestUnprovisionedDependencyManifestsSkipsDirlessRules(t *testing.T) {
	hostHome := t.TempDir()
	testutil.WritePath(t, filepath.Join(hostHome, "package.json"), `{"dependencies": {"zod": "4.1.8"}}`)
	dirless := agent.ProvisionRule{Dir: "", Patterns: []string{"**", "!node_modules/"}}

	got := unprovisionedDependencyManifests([]agent.ProvisionRule{dirless}, hostHome, nil, nil)

	if len(got) != 0 {
		t.Errorf("manifests = %v, want none", got)
	}
}

func TestUnprovisionedDependencyManifestsSuppressedBySuppliedVMFiles(t *testing.T) {
	cases := map[string]string{
		"manifest supplied":     "/home/dev/.config/opencode/package.json",
		"node_modules supplied": "/home/dev/.config/opencode/node_modules/zod/package.json",
		"ancestor node_modules": "/home/dev/node_modules/zod/package.json",
	}
	for name, suppliedPath := range cases {
		t.Run(name, func(t *testing.T) {
			hostHome := t.TempDir()
			writeHostManifest(t, hostHome, `{"dependencies": {"zod": "4.1.8"}}`)

			got := unprovisionedDependencyManifests(
				[]agent.ProvisionRule{opencodeLikeRule}, hostHome, []string{suppliedPath}, nil,
			)

			if len(got) != 0 {
				t.Errorf("manifests = %v, want none", got)
			}
		})
	}
}

func TestUnprovisionedDependencyManifestsNotSuppressedByUnrelatedVMFiles(t *testing.T) {
	hostHome := t.TempDir()
	manifest := writeHostManifest(t, hostHome, `{"dependencies": {"zod": "4.1.8"}}`)
	unrelated := []string{
		"/home/dev/.config/opencode/plugin/repro.ts",
		"/home/dev/.config/opencode/node_modules_backup/x.js",
		"/home/dev/.config/opencode/package-lock.json",
	}

	got := unprovisionedDependencyManifests(
		[]agent.ProvisionRule{opencodeLikeRule}, hostHome, unrelated, nil,
	)

	if diff := cmp.Diff([]string{manifest}, got, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("manifests = %v, want [%s] (-want +got):\n%s", got, manifest, diff)
	}
}

func TestUnprovisionedDependencyManifestsSuppressedByMountTargets(t *testing.T) {
	cases := []string{
		"/home/dev/.config/opencode/node_modules",
		"/home/dev/.config/node_modules",
		"/home/dev/node_modules",
		"/node_modules",
		"/home/dev/.config/opencode",
		"/home/dev/.config",
	}
	for _, target := range cases {
		t.Run(target, func(t *testing.T) {
			hostHome := t.TempDir()
			writeHostManifest(t, hostHome, `{"dependencies": {"zod": "4.1.8"}}`)

			got := unprovisionedDependencyManifests(
				[]agent.ProvisionRule{opencodeLikeRule}, hostHome, nil, []string{target},
			)

			if len(got) != 0 {
				t.Errorf("manifests = %v, want none", got)
			}
		})
	}
}

func TestUnprovisionedDependencyManifestsNotSuppressedByUnrelatedMountTargets(t *testing.T) {
	cases := []string{
		"/home/dev/.m2",
		"/home/dev/.config/opencode/plugin/node_modules",
		"/home/dev/.config/opencode/node_modules_backup",
		"/opt/node_modules",
	}
	for _, target := range cases {
		t.Run(target, func(t *testing.T) {
			hostHome := t.TempDir()
			manifest := writeHostManifest(t, hostHome, `{"dependencies": {"zod": "4.1.8"}}`)

			got := unprovisionedDependencyManifests(
				[]agent.ProvisionRule{opencodeLikeRule}, hostHome, nil, []string{target},
			)

			if diff := cmp.Diff([]string{manifest}, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("manifests = %v, want [%s] (-want +got):\n%s", got, manifest, diff)
			}
		})
	}
}

// TestUnprovisionedDependencyManifestsChecksEveryRule pins that a rule skipped
// for any reason does not end the scan: the reportable rule comes last.
func TestUnprovisionedDependencyManifestsChecksEveryRule(t *testing.T) {
	hostHome := t.TempDir()
	declaring := `{"dependencies": {"zod": "4.1.8"}}`
	for _, dir := range []string{"copied", "supplied"} {
		testutil.WritePath(t, mkdirAll(t, filepath.Join(hostHome, ".config", dir), "package.json"), declaring)
	}
	manifest := writeHostManifest(t, hostHome, declaring)
	excludesNodeModules := []string{"**", "!node_modules/"}
	rules := []agent.ProvisionRule{
		{Dir: ".config/copied", Patterns: []string{"**"}},
		{Dir: ".config/without-manifest", Patterns: excludesNodeModules},
		{Dir: ".config/supplied", Patterns: excludesNodeModules},
		opencodeLikeRule,
	}
	mountTargets := []string{"/home/dev/.config/supplied/node_modules"}

	got := unprovisionedDependencyManifests(rules, hostHome, nil, mountTargets)

	if diff := cmp.Diff([]string{manifest}, got, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("manifests = %v, want [%s] (-want +got):\n%s", got, manifest, diff)
	}
}

var opencodeLikeRule = agent.ProvisionRule{
	Dir:      ".config/opencode",
	Patterns: []string{"**", "!node_modules/", "!package*.json", "!.gitignore"},
}

func writeHostManifest(t *testing.T, hostHome, content string) string {
	t.Helper()
	dir := filepath.Join(hostHome, ".config", "opencode")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("create %s: %v", dir, err)
	}
	path := filepath.Join(dir, "package.json")
	testutil.WritePath(t, path, content)
	return path
}

// mkdirAll creates dir and returns the path of name inside it.
func mkdirAll(t *testing.T, dir, name string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("create %s: %v", dir, err)
	}
	return filepath.Join(dir, name)
}
