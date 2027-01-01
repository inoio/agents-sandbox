package reprovision

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/homeconfig"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// writeHomeTarget writes a config file declaring the .toolrc home target whose
// source lives next to it, so the layer resolves the source against its own dir.
func writeHomeTarget(t *testing.T, dir, content string) {
	t.Helper()
	testutil.WriteFile(t, dir, "target-source", content)
	testutil.WriteFile(t, dir, "config.yaml", "home:\n  .toolrc: target-source\n")
}

// TestHomeFilesFromPerSlugConfig verifies a home: entry in the per-slug user
// config dir is provisioned even when neither the generic nor the project scope
// declares it.
func TestHomeFilesFromPerSlugConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()

	writeHomeTarget(t, cp.UserSlugConfigDir("widget-bbb"), "per-slug\n")

	ui := termiotest.NewTestMock(t)
	cf, err := LoadConfigFilesForHost(
		agent.Resolve(opencodeTestAgent()), "widget-bbb", t.TempDir(), VMHomeDir, &ui, true,
	)
	if err != nil {
		t.Fatalf("LoadConfigFilesForHost: %v", err)
	}
	want := filepath.Join(VMHomeDir, ".toolrc")
	got, ok := cf.HomeFiles[want]
	if !ok {
		t.Fatalf("HomeFiles missing %q: %v", want, cf.HomeFiles)
	}
	if string(got) != "per-slug\n" {
		t.Errorf("HomeFiles[%q] = %q, want %q", want, got, "per-slug\n")
	}
}

// TestHomeFilesPerSlugOverridesGeneric pins the scope precedence for home
// layers: the per-slug scope overrides the generic user scope, and the project
// scope still overrides the per-slug scope.
func TestHomeFilesPerSlugOverridesGeneric(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()

	writeHomeTarget(t, cp.UserConfigDir(), "generic\n")
	writeHomeTarget(t, cp.UserSlugConfigDir("widget-bbb"), "per-slug\n")

	ui := termiotest.NewTestMock(t)
	load := func() map[string][]byte {
		t.Helper()
		cf, err := LoadConfigFilesForHost(
			agent.Resolve(opencodeTestAgent()), "widget-bbb", t.TempDir(), VMHomeDir, &ui, true,
		)
		if err != nil {
			t.Fatalf("LoadConfigFilesForHost: %v", err)
		}
		return cf.HomeFiles
	}

	want := filepath.Join(VMHomeDir, ".toolrc")
	if got := string(load()[want]); got != "per-slug\n" {
		t.Fatalf("per-slug home file = %q, want %q", got, "per-slug\n")
	}

	writeHomeTarget(t, cp.ProjectConfigDir(), "project\n")
	if got := string(load()[want]); got != "project\n" {
		t.Errorf("project home file = %q, want %q", got, "project\n")
	}
}

// TestDescribeUsesConfigSlug pins the slug pass-through into the description: a
// snippet that exists only in the per-slug user scope is described, so the slug
// resolved at the CLI boundary reaches Describe's load instead of being dropped.
func TestDescribeUsesConfigSlug(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()

	perSlugDir := configpathstest.CreateDir(
		filepath.Join(cp.UserSlugConfigDir("widget-bbb"), opencodeTestAgent().ConfigDirName()),
	)
	testutil.WriteFile(t, perSlugDir, "opencode-model.json", `{"model":"per-slug"}`)

	ui := termiotest.NewTestMock(t)
	merged, sources, _, _, _, source, err := Describe(
		opencodeTestAgent(), "widget-bbb", t.TempDir(), VMHomeDir, &ui, true,
	)
	if err != nil {
		t.Fatalf("Describe: %v", err)
	}
	snippet := filepath.Join(perSlugDir, "opencode-model.json")
	if !slices.Contains(sources, snippet) {
		t.Errorf("Describe sources = %v, want the per-slug snippet %q", sources, snippet)
	}
	if !slices.Contains(source.UserDirs, perSlugDir) {
		t.Errorf("Describe source user dirs = %v, want the per-slug dir %q", source.UserDirs, perSlugDir)
	}
	if !strings.Contains(string(merged), "per-slug") {
		t.Errorf("merged config = %q, want the per-slug snippet merged", string(merged))
	}
}

// withNestedGroupAgentConfigs builds a real-path layout with two nested project
// groups enclosing a project: pinned HOME/XDG directories, .agents-sandbox
// directories under home/group and home/group/inner plus the project, and a
// workspace-root locator returning the project root. It returns both group
// config directories and the project root, mirroring viperconfig's group
// fixture.
func withNestedGroupAgentConfigs(t *testing.T) (outerConfigDir, innerConfigDir, projectRoot string) {
	t.Helper()
	//testenv:allow lists the host's launcher variables only to clear them
	for _, entry := range os.Environ() {
		if name, _, _ := strings.Cut(entry, "="); strings.HasPrefix(name, "AGENTS_SANDBOX_") {
			testutil.UnsetEnv(t, name)
		}
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	configpathstest.WithRealConfigPaths(t)
	homePath, err := configpaths.Get().UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	home, err := filepath.EvalSymlinks(homePath)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", homePath, err)
	}
	outerConfigDir = filepath.Join(home, "group", configpaths.ProjectConfigDir)
	innerConfigDir = filepath.Join(home, "group", "inner", configpaths.ProjectConfigDir)
	projectRoot = filepath.Join(home, "group", "inner", "project")
	for _, dir := range []string{
		outerConfigDir,
		innerConfigDir,
		filepath.Join(projectRoot, configpaths.ProjectConfigDir),
	} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("MkdirAll(%q): %v", dir, err)
		}
	}
	t.Chdir(projectRoot)
	configpathstest.WithWorkspaceRootLocator(t, func(string) (string, bool) {
		return projectRoot, true
	})
	return outerConfigDir, innerConfigDir, projectRoot
}

// TestResolveConfigSourceIncludesGroupScopesInOrder pins that every non-project
// scope is a user scope in precedence order and carries its kind parallel to
// the dir it produced.
func TestResolveConfigSourceIncludesGroupScopesInOrder(t *testing.T) {
	outerConfigDir, innerConfigDir, projectRoot := withNestedGroupAgentConfigs(t)
	cp := configpaths.Get()
	a, _ := agent.Lookup("opencode2")
	generic := cp.UserConfigDir()
	perSlug := cp.UserSlugConfigDir("widget-bbb")
	projectConfigDir := filepath.Join(projectRoot, configpaths.ProjectConfigDir)
	for _, scopeDir := range []string{generic, outerConfigDir, innerConfigDir, perSlug, projectConfigDir} {
		if err := os.MkdirAll(filepath.Join(scopeDir, a.ConfigDirName()), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	src, err := ResolveConfigSource(a, configpaths.ConfigScopesWithGroups(cp, "widget-bbb"))
	if err != nil {
		t.Fatalf("ResolveConfigSource: %v", err)
	}
	wantUserDirs := []string{
		filepath.Join(generic, a.ConfigDirName()),
		filepath.Join(outerConfigDir, a.ConfigDirName()),
		filepath.Join(innerConfigDir, a.ConfigDirName()),
		filepath.Join(perSlug, a.ConfigDirName()),
	}
	wantKinds := []configpaths.ScopeKind{
		configpaths.ScopeGenericUser,
		configpaths.ScopeGroup,
		configpaths.ScopeGroup,
		configpaths.ScopePerSlugUser,
	}
	if !slices.Equal(src.UserDirs, wantUserDirs) {
		t.Errorf("UserDirs = %v, want %v", src.UserDirs, wantUserDirs)
	}
	if !slices.Equal(src.UserDirKinds, wantKinds) {
		t.Errorf("UserDirKinds = %v, want %v", src.UserDirKinds, wantKinds)
	}
	if !slices.Equal(src.PrimaryUserDirs, wantUserDirs) {
		t.Errorf("PrimaryUserDirs = %v, want %v", src.PrimaryUserDirs, wantUserDirs)
	}
	if !slices.Equal(src.PrimaryUserDirKinds, wantKinds) {
		t.Errorf("PrimaryUserDirKinds = %v, want %v", src.PrimaryUserDirKinds, wantKinds)
	}
	wantProject := filepath.Join(projectConfigDir, a.ConfigDirName())
	if src.ProjectDir != wantProject || src.PrimaryProjectDir != wantProject {
		t.Errorf(
			"ProjectDir/PrimaryProjectDir = (%q, %q), want %q",
			src.ProjectDir,
			src.PrimaryProjectDir,
			wantProject,
		)
	}
	if src.Fallback != "" {
		t.Errorf("Fallback = %q, want empty", src.Fallback)
	}
}

// TestResolveConfigSourceGroupNamespaceChoice pins that group scopes take part
// in the single global primary-then-alias namespace decision, with the chosen
// dirs and their kinds aligned under fallback.
func TestResolveConfigSourceGroupNamespaceChoice(t *testing.T) {
	t.Run("group primary wins over generic legacy", func(t *testing.T) {
		outerConfigDir, innerConfigDir, projectRoot := withNestedGroupAgentConfigs(t)
		cp := configpaths.Get()
		a, _ := agent.Lookup("opencode2")
		generic := cp.UserConfigDir()
		projectConfigDir := filepath.Join(projectRoot, configpaths.ProjectConfigDir)
		for _, dir := range []string{
			filepath.Join(generic, "opencode"),
			filepath.Join(outerConfigDir, "opencode2"),
		} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}

		src, err := ResolveConfigSource(a, configpaths.ConfigScopesWithGroups(cp, ""))
		if err != nil {
			t.Fatalf("ResolveConfigSource: %v", err)
		}
		wantUserDirs := []string{
			filepath.Join(generic, "opencode2"),
			filepath.Join(outerConfigDir, "opencode2"),
			filepath.Join(innerConfigDir, "opencode2"),
		}
		wantKinds := []configpaths.ScopeKind{
			configpaths.ScopeGenericUser,
			configpaths.ScopeGroup,
			configpaths.ScopeGroup,
		}
		if src.Fallback != "" {
			t.Errorf("Fallback = %q, want empty (the group primary wins globally)", src.Fallback)
		}
		if !slices.Equal(src.UserDirs, wantUserDirs) {
			t.Errorf("UserDirs = %v, want %v", src.UserDirs, wantUserDirs)
		}
		if !slices.Equal(src.UserDirKinds, wantKinds) {
			t.Errorf("UserDirKinds = %v, want %v", src.UserDirKinds, wantKinds)
		}
		if !slices.Equal(src.PrimaryUserDirs, wantUserDirs) {
			t.Errorf("PrimaryUserDirs = %v, want %v", src.PrimaryUserDirs, wantUserDirs)
		}
		if !slices.Equal(src.PrimaryUserDirKinds, wantKinds) {
			t.Errorf("PrimaryUserDirKinds = %v, want %v", src.PrimaryUserDirKinds, wantKinds)
		}
		if want := filepath.Join(
			projectConfigDir,
			"opencode2",
		); src.ProjectDir != want ||
			src.PrimaryProjectDir != want {
			t.Errorf("ProjectDir/PrimaryProjectDir = (%q, %q), want %q", src.ProjectDir, src.PrimaryProjectDir, want)
		}
	})

	t.Run("group alias selected when no primary exists", func(t *testing.T) {
		outerConfigDir, innerConfigDir, projectRoot := withNestedGroupAgentConfigs(t)
		cp := configpaths.Get()
		a, _ := agent.Lookup("opencode2")
		generic := cp.UserConfigDir()
		projectConfigDir := filepath.Join(projectRoot, configpaths.ProjectConfigDir)
		for _, dir := range []string{
			filepath.Join(generic, "opencode"),
			filepath.Join(outerConfigDir, "opencode"),
		} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}

		src, err := ResolveConfigSource(a, configpaths.ConfigScopesWithGroups(cp, ""))
		if err != nil {
			t.Fatalf("ResolveConfigSource: %v", err)
		}
		wantUserDirs := []string{
			filepath.Join(generic, "opencode"),
			filepath.Join(outerConfigDir, "opencode"),
			filepath.Join(innerConfigDir, "opencode"),
		}
		wantPrimaryUserDirs := []string{
			filepath.Join(generic, "opencode2"),
			filepath.Join(outerConfigDir, "opencode2"),
			filepath.Join(innerConfigDir, "opencode2"),
		}
		wantKinds := []configpaths.ScopeKind{
			configpaths.ScopeGenericUser,
			configpaths.ScopeGroup,
			configpaths.ScopeGroup,
		}
		if src.Fallback != "opencode" {
			t.Errorf("Fallback = %q, want opencode", src.Fallback)
		}
		if !slices.Equal(src.UserDirs, wantUserDirs) {
			t.Errorf("UserDirs = %v, want %v", src.UserDirs, wantUserDirs)
		}
		if !slices.Equal(src.UserDirKinds, wantKinds) {
			t.Errorf("UserDirKinds = %v, want %v", src.UserDirKinds, wantKinds)
		}
		if !slices.Equal(src.PrimaryUserDirs, wantPrimaryUserDirs) {
			t.Errorf("PrimaryUserDirs = %v, want %v", src.PrimaryUserDirs, wantPrimaryUserDirs)
		}
		if !slices.Equal(src.PrimaryUserDirKinds, wantKinds) {
			t.Errorf("PrimaryUserDirKinds = %v, want %v", src.PrimaryUserDirKinds, wantKinds)
		}
		if want := filepath.Join(projectConfigDir, "opencode"); src.ProjectDir != want {
			t.Errorf("ProjectDir = %q, want %q", src.ProjectDir, want)
		}
		if want := filepath.Join(projectConfigDir, "opencode2"); src.PrimaryProjectDir != want {
			t.Errorf("PrimaryProjectDir = %q, want %q", src.PrimaryProjectDir, want)
		}
	})
}

// TestDescribeConfigScopesLabelsGroupsAndUsers pins that the rendered labels
// come from the carried scope kinds: group scopes as "group", other user scopes
// as "user", and the project scope as "project".
func TestDescribeConfigScopesLabelsGroupsAndUsers(t *testing.T) {
	generic := t.TempDir()
	group := t.TempDir()
	perSlug := t.TempDir()
	project := t.TempDir()
	got := describeConfigScopes(
		[]string{generic, group, perSlug},
		[]configpaths.ScopeKind{
			configpaths.ScopeGenericUser,
			configpaths.ScopeGroup,
			configpaths.ScopePerSlugUser,
		},
		project,
		true,
	)
	want := fmt.Sprintf("user: %q, group: %q, user: %q, project: %q", generic, group, perSlug, project)
	if got != want {
		t.Errorf("describeConfigScopes = %q, want %q", got, want)
	}
}

// TestLoadConfigFilesMergesGroupAgentConfigInPrecedenceOrder pins that group
// agent snippets merge between the generic user scope and the per-slug/project
// scopes, with later scopes overriding earlier ones and the resolved source
// carrying the matching kind order.
func TestLoadConfigFilesMergesGroupAgentConfigInPrecedenceOrder(t *testing.T) {
	outerConfigDir, innerConfigDir, projectRoot := withNestedGroupAgentConfigs(t)
	cp := configpaths.Get()
	a, _ := agent.Lookup("opencode2")
	generic := cp.UserConfigDir()
	perSlug := cp.UserSlugConfigDir("widget-bbb")
	projectConfigDir := filepath.Join(projectRoot, configpaths.ProjectConfigDir)
	scopes := []struct {
		name string
		dir  string
	}{
		{"generic", generic},
		{"outer", outerConfigDir},
		{"inner", innerConfigDir},
		{"per-slug", perSlug},
		{"project", projectConfigDir},
	}
	var wantSources []string
	for _, scope := range scopes {
		agentDir := filepath.Join(scope.dir, a.ConfigDirName())
		if err := os.MkdirAll(agentDir, 0o755); err != nil {
			t.Fatal(err)
		}
		testutil.WriteFile(t, agentDir, "opencode-model.json", fmt.Sprintf(`{"model":%q}`, scope.name))
		wantSources = append(wantSources, filepath.Join(agentDir, "opencode-model.json"))

		ui := termiotest.NewTestMock(t)
		vmHome := t.TempDir()
		cf, err := LoadConfigFilesForHost(
			agent.Resolve(a), "widget-bbb", t.TempDir(), vmHome, &ui, true,
		)
		if err != nil {
			t.Fatalf("LoadConfigFilesForHost after %s: %v", scope.name, err)
		}
		wantMerged := fmt.Sprintf(`"model": %q`, scope.name)
		if !strings.Contains(string(cf.Merged), wantMerged) {
			t.Errorf("Merged after %s = %q, want %s (later scope wins)", scope.name, cf.Merged, wantMerged)
		}
		if !slices.Equal(cf.Sources, wantSources) {
			t.Errorf("Sources after %s = %v, want %v", scope.name, cf.Sources, wantSources)
		}
		wantKinds := []configpaths.ScopeKind{
			configpaths.ScopeGenericUser,
			configpaths.ScopeGroup,
			configpaths.ScopeGroup,
			configpaths.ScopePerSlugUser,
		}
		if !slices.Equal(cf.Source.UserDirKinds, wantKinds) {
			t.Errorf("Source.UserDirKinds after %s = %v, want %v", scope.name, cf.Source.UserDirKinds, wantKinds)
		}
		wantUserDirs := []string{
			filepath.Join(generic, a.ConfigDirName()),
			filepath.Join(outerConfigDir, a.ConfigDirName()),
			filepath.Join(innerConfigDir, a.ConfigDirName()),
			filepath.Join(perSlug, a.ConfigDirName()),
		}
		if !slices.Equal(cf.Source.UserDirs, wantUserDirs) {
			t.Errorf("Source.UserDirs after %s = %v, want %v", scope.name, cf.Source.UserDirs, wantUserDirs)
		}
		if want := filepath.Join(projectConfigDir, a.ConfigDirName()); cf.Source.ProjectDir != want {
			t.Errorf("Source.ProjectDir after %s = %q, want %q", scope.name, cf.Source.ProjectDir, want)
		}
	}
}

// TestLoadConfigFilesMirrorsGroupAgentConfigInPrecedenceOrder pins that group
// mirror files participate in the same ordered mirror scan: the last scope wins
// a shared VM target and a group-only mirror file keeps its group host path.
func TestLoadConfigFilesMirrorsGroupAgentConfigInPrecedenceOrder(t *testing.T) {
	outerConfigDir, innerConfigDir, projectRoot := withNestedGroupAgentConfigs(t)
	cp := configpaths.Get()
	a, _ := agent.Lookup("opencode2")
	generic := cp.UserConfigDir()
	perSlug := cp.UserSlugConfigDir("widget-bbb")
	projectConfigDir := filepath.Join(projectRoot, configpaths.ProjectConfigDir)
	scopes := []struct {
		name string
		dir  string
	}{
		{"generic", generic},
		{"outer", outerConfigDir},
		{"inner", innerConfigDir},
		{"per-slug", perSlug},
		{"project", projectConfigDir},
	}
	for _, scope := range scopes {
		agentDir := filepath.Join(scope.dir, a.ConfigDirName())
		if err := os.MkdirAll(agentDir, 0o755); err != nil {
			t.Fatal(err)
		}
		testutil.WriteFile(t, agentDir, "tui.json", fmt.Sprintf(`{"theme":%q}`, scope.name))
	}
	groupOnlyDir := filepath.Join(outerConfigDir, a.ConfigDirName(), "agents")
	if err := os.MkdirAll(groupOnlyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, groupOnlyDir, "group.md", "# group\n")

	vmHome := t.TempDir()
	ui := termiotest.NewTestMock(t)
	cf, err := LoadConfigFilesForHost(agent.Resolve(a), "widget-bbb", t.TempDir(), vmHome, &ui, true)
	if err != nil {
		t.Fatalf("LoadConfigFilesForHost: %v", err)
	}
	sharedTarget := filepath.Join(vmHome, ".config", "opencode", "tui.json")
	if got, want := string(cf.Mirror[sharedTarget]), `{"theme":"project"}`; got != want {
		t.Errorf("Mirror[%s] = %q, want %q (project wins)", sharedTarget, got, want)
	}
	if want := filepath.Join(
		projectConfigDir,
		a.ConfigDirName(),
		"tui.json",
	); cf.MirrorHostPaths[sharedTarget] != want {
		t.Errorf("MirrorHostPaths[%s] = %q, want %q", sharedTarget, cf.MirrorHostPaths[sharedTarget], want)
	}
	groupTarget := filepath.Join(vmHome, ".config", "opencode", "agents", "group.md")
	if got, want := string(cf.Mirror[groupTarget]), "# group\n"; got != want {
		t.Errorf("Mirror[%s] = %q, want %q", groupTarget, got, want)
	}
	wantGroupHost := filepath.Join(outerConfigDir, a.ConfigDirName(), "agents", "group.md")
	if cf.MirrorHostPaths[groupTarget] != wantGroupHost {
		t.Errorf("MirrorHostPaths[%s] = %q, want %q", groupTarget, cf.MirrorHostPaths[groupTarget], wantGroupHost)
	}
}

// TestLoadConfigFilesFallbackWarningLabelsGroupSource pins that the fallback
// warning labels a legacy dir read from a group scope as group while the
// generic legacy dir stays user.
func TestLoadConfigFilesFallbackWarningLabelsGroupSource(t *testing.T) {
	outerConfigDir, _, _ := withNestedGroupAgentConfigs(t)
	cp := configpaths.Get()
	a, _ := agent.Lookup("opencode2")
	genericLegacy := filepath.Join(cp.UserConfigDir(), "opencode")
	groupLegacy := filepath.Join(outerConfigDir, "opencode")
	for _, dir := range []string{genericLegacy, groupLegacy} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	ui := termiotest.NewTestMock(t)
	cf, err := LoadConfigFilesForHost(agent.Resolve(a), "", t.TempDir(), t.TempDir(), &ui, true)
	if err != nil {
		t.Fatalf("LoadConfigFilesForHost: %v", err)
	}
	if cf.Source.Fallback != "opencode" {
		t.Fatalf("Source.Fallback = %q, want opencode", cf.Source.Fallback)
	}
	warn := ""
	for _, candidate := range ui.WarnCalls {
		if strings.Contains(candidate, "legacy") {
			warn = candidate
			break
		}
	}
	if warn == "" {
		t.Fatalf("WarnCalls = %v, want a legacy fallback warning", ui.WarnCalls)
	}
	for _, want := range []string{
		fmt.Sprintf("user: %q", genericLegacy),
		fmt.Sprintf("group: %q", groupLegacy),
		fmt.Sprintf("group: %q", filepath.Join(outerConfigDir, a.ConfigDirName())),
	} {
		if !strings.Contains(warn, want) {
			t.Errorf("warning = %q, want it to contain %q", warn, want)
		}
	}
	if wrong := fmt.Sprintf("user: %q", groupLegacy); strings.Contains(warn, wrong) {
		t.Errorf("warning = %q, must not label the group dir as %q", warn, wrong)
	}
}

// TestLoadConfigFilesIncludesGroupHomeAndHooks pins that a group scope's home:
// entries, relative sources, and hooks are provisioned alongside its agent
// config, with declarations naming the group's config file.
func TestLoadConfigFilesIncludesGroupHomeAndHooks(t *testing.T) {
	outerConfigDir, _, _ := withNestedGroupAgentConfigs(t)
	a, _ := agent.Lookup("opencode2")
	testutil.WriteFile(t, outerConfigDir, "group-target.txt", "group-home\n")
	testutil.WriteFile(t, outerConfigDir, "group-hook.sh", "#!/bin/sh\necho group\n")
	testutil.WriteFile(t, outerConfigDir, "config.yaml",
		"home:\n"+
			"  .group-target.txt: group-target.txt\n"+
			"  .group-hook.sh:\n"+
			"    source: group-hook.sh\n"+
			"    hook: startup\n")
	groupAgentDir := filepath.Join(outerConfigDir, a.ConfigDirName())
	if err := os.MkdirAll(groupAgentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, groupAgentDir, "opencode-model.json", `{"model":"group"}`)

	ui := termiotest.NewTestMock(t)
	cf, err := LoadConfigFilesForHost(agent.Resolve(a), "", t.TempDir(), VMHomeDir, &ui, true)
	if err != nil {
		t.Fatalf("LoadConfigFilesForHost: %v", err)
	}
	if !cf.HasSnippets || !strings.Contains(string(cf.Merged), `"model": "group"`) {
		t.Errorf("HasSnippets=%v Merged=%q, want the group agent snippet merged", cf.HasSnippets, cf.Merged)
	}
	target := filepath.Join(VMHomeDir, ".group-target.txt")
	if got := string(cf.HomeFiles[target]); got != "group-home\n" {
		t.Errorf("HomeFiles[%q] = %q, want %q", target, got, "group-home\n")
	}
	groupConfigFile := filepath.Join(outerConfigDir, "config.yaml")
	if got := cf.HomeDeclarations[target].ConfigFile; got != groupConfigFile {
		t.Errorf("HomeDeclarations[%q].ConfigFile = %q, want %q", target, got, groupConfigFile)
	}
	hookTarget := filepath.Join(VMHomeDir, ".group-hook.sh")
	if len(cf.Hooks) != 1 {
		t.Fatalf("Hooks = %+v, want one group hook", cf.Hooks)
	}
	hook := cf.Hooks[0]
	if hook.Target != hookTarget || hook.Source != filepath.Join(outerConfigDir, "group-hook.sh") ||
		hook.Phase != homeconfig.HookPhaseStartup || !hook.HasShebang {
		t.Errorf(
			"Hooks[0] = %+v, want target %q source %q startup phase with shebang",
			hook,
			hookTarget,
			filepath.Join(outerConfigDir, "group-hook.sh"),
		)
	}
}

// TestLoadConfigFilesMergesGroupHomeAndHooksInPrecedenceOrder pins that home
// files and hooks obey generic user < groups outer to inner < per-slug < project
// precedence, with relative sources resolving against the declaring group dir
// and group-only targets retained.
func TestLoadConfigFilesMergesGroupHomeAndHooksInPrecedenceOrder(t *testing.T) {
	outerConfigDir, innerConfigDir, _ := withNestedGroupAgentConfigs(t)
	cp := configpaths.Get()
	a, _ := agent.Lookup("opencode2")
	generic := cp.UserConfigDir()
	perSlug := cp.UserSlugConfigDir("widget-bbb")
	projectConfigDir := cp.ProjectConfigDir()
	vmHome := t.TempDir()
	scopes := []struct {
		name  string
		dir   string
		phase homeconfig.HookPhase
	}{
		{"generic", generic, homeconfig.HookPhaseStartup},
		{"outer", outerConfigDir, homeconfig.HookPhaseDocker},
		{"inner", innerConfigDir, homeconfig.HookPhaseReady},
		{"per-slug", perSlug, homeconfig.HookPhaseStartup},
		{"project", projectConfigDir, homeconfig.HookPhaseDocker},
	}
	var cf *ConfigFiles
	for _, scope := range scopes {
		if err := os.MkdirAll(scope.dir, 0o755); err != nil {
			t.Fatal(err)
		}
		testutil.WriteFile(t, scope.dir, "target-source", scope.name+"\n")
		testutil.WriteFile(t, scope.dir, "hook-source", "#!/bin/sh\necho "+scope.name+"\n")
		config := "home:\n" +
			"  .toolrc: target-source\n" +
			"  .hook.sh:\n" +
			"    source: hook-source\n" +
			"    hook: " + string(scope.phase) + "\n"
		if scope.name == "outer" {
			testutil.WriteFile(t, scope.dir, "outer-only-source", "outer-only\n")
			config += "  .outer-only: outer-only-source\n"
		}
		if scope.name == "inner" {
			testutil.WriteFile(t, scope.dir, "inner-only-source", "inner-only\n")
			config += "  .inner-only: inner-only-source\n"
		}
		testutil.WriteFile(t, scope.dir, "config.yaml", config)

		ui := termiotest.NewTestMock(t)
		var err error
		cf, err = LoadConfigFilesForHost(agent.Resolve(a), "widget-bbb", t.TempDir(), vmHome, &ui, true)
		if err != nil {
			t.Fatalf("LoadConfigFilesForHost after %s: %v", scope.name, err)
		}
		toolrc := filepath.Join(vmHome, ".toolrc")
		if got, want := string(cf.HomeFiles[toolrc]), scope.name+"\n"; got != want {
			t.Errorf("HomeFiles[.toolrc] after %s = %q, want %q", scope.name, got, want)
		}
		hookTarget := filepath.Join(vmHome, ".hook.sh")
		if len(cf.Hooks) != 1 {
			t.Fatalf("Hooks after %s = %+v, want one", scope.name, cf.Hooks)
		}
		wantHookSource := filepath.Join(scope.dir, "hook-source")
		hook := cf.Hooks[0]
		if hook.Target != hookTarget || hook.Source != wantHookSource || hook.Phase != scope.phase {
			t.Errorf(
				"hook after %s = %+v, want target %q source %q phase %q",
				scope.name,
				hook,
				hookTarget,
				wantHookSource,
				scope.phase,
			)
		}
	}
	outerOnly := filepath.Join(vmHome, ".outer-only")
	if got, want := string(cf.HomeFiles[outerOnly]), "outer-only\n"; got != want {
		t.Errorf("HomeFiles[.outer-only] = %q, want %q", got, want)
	}
	innerOnly := filepath.Join(vmHome, ".inner-only")
	if got, want := string(cf.HomeFiles[innerOnly]), "inner-only\n"; got != want {
		t.Errorf("HomeFiles[.inner-only] = %q, want %q", got, want)
	}
}

// TestLoadConfigFilesNormalizesGroupAndProjectHomeTargetSpellings pins that a
// group target "b" and a project target "./b" resolve to one VM target before
// precedence, so the project bytes and hook win and only one hook is emitted.
func TestLoadConfigFilesNormalizesGroupAndProjectHomeTargetSpellings(t *testing.T) {
	outerConfigDir, _, projectRoot := withNestedGroupAgentConfigs(t)
	projectConfigDir := filepath.Join(projectRoot, configpaths.ProjectConfigDir)
	a, _ := agent.Lookup("opencode2")
	testutil.WriteFile(t, outerConfigDir, "group.txt", "group\n")
	testutil.WriteFile(t, outerConfigDir, "group-hook.sh", "#!/bin/sh\necho group\n")
	testutil.WriteFile(t, projectConfigDir, "project.txt", "project\n")
	testutil.WriteFile(t, projectConfigDir, "project-hook.sh", "#!/bin/sh\necho project\n")
	testutil.WriteFile(t, outerConfigDir, "config.yaml",
		"home:\n"+
			"  b: group.txt\n"+
			"  hook.sh:\n"+
			"    source: group-hook.sh\n"+
			"    hook: startup\n")
	testutil.WriteFile(t, projectConfigDir, "config.yaml",
		"home:\n"+
			"  ./b: project.txt\n"+
			"  ./hook.sh:\n"+
			"    source: project-hook.sh\n"+
			"    hook: startup\n")

	ui := termiotest.NewTestMock(t)
	cf, err := LoadConfigFilesForHost(agent.Resolve(a), "", t.TempDir(), VMHomeDir, &ui, true)
	if err != nil {
		t.Fatalf("LoadConfigFilesForHost: %v", err)
	}
	target := filepath.Join(VMHomeDir, "b")
	if got, want := string(cf.HomeFiles[target]), "project\n"; got != want {
		t.Errorf("HomeFiles[%s] = %q, want %q", target, got, want)
	}
	if got, want := cf.HomeDeclarations[target].ConfigFile, filepath.Join(
		configpaths.ProjectConfigDir,
		"config.yaml",
	); got != want {
		t.Errorf("HomeDeclarations[%s].ConfigFile = %q, want %q", target, got, want)
	}
	if len(cf.Hooks) != 1 {
		t.Fatalf("Hooks = %+v, want one hook", cf.Hooks)
	}
	if got, want := cf.Hooks[0].Target, filepath.Join(VMHomeDir, "hook.sh"); got != want {
		t.Errorf("Hooks[0].Target = %q, want %q", got, want)
	}
	if got, want := cf.Hooks[0].Source, filepath.Join(configpaths.ProjectConfigDir, "project-hook.sh"); got != want {
		t.Errorf("Hooks[0].Source = %q, want %q", got, want)
	}
}

// TestLoadConfigFilesReportsMissingGroupHomeSource pins that a missing relative
// source declared by a group config warns with the existing missing-source
// text and omits the VM target.
func TestLoadConfigFilesReportsMissingGroupHomeSource(t *testing.T) {
	outerConfigDir, _, _ := withNestedGroupAgentConfigs(t)
	a, _ := agent.Lookup("opencode2")
	testutil.WriteFile(t, outerConfigDir, "config.yaml",
		"home:\n  .group-missing: missing-source.txt\n")

	ui := termiotest.NewTestMock(t)
	cf, err := LoadConfigFilesForHost(agent.Resolve(a), "", t.TempDir(), VMHomeDir, &ui, true)
	if err != nil {
		t.Fatalf("LoadConfigFilesForHost: %v", err)
	}
	target := filepath.Join(VMHomeDir, ".group-missing")
	if _, ok := cf.HomeFiles[target]; ok {
		t.Errorf("HomeFiles = %v, want no entry for the missing group source", cf.HomeFiles)
	}
	missingSource := filepath.Join(outerConfigDir, "missing-source.txt")
	wantWarn := fmt.Sprintf("home source %q does not exist on the host; skipping", missingSource)
	if !slices.Contains(ui.WarnCalls, wantWarn) {
		t.Errorf("WarnCalls = %v, want %q", ui.WarnCalls, wantWarn)
	}
}

// TestLoadConfigFilesSkipsMalformedGroupSnippetWithWarning pins that a
// malformed group snippet is recorded as skipped and warned about like any
// other unparsable snippet.
func TestLoadConfigFilesSkipsMalformedGroupSnippetWithWarning(t *testing.T) {
	outerConfigDir, _, _ := withNestedGroupAgentConfigs(t)
	a, _ := agent.Lookup("opencode2")
	groupAgentDir := filepath.Join(outerConfigDir, a.ConfigDirName())
	if err := os.MkdirAll(groupAgentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	badSnippet := filepath.Join(groupAgentDir, "opencode-bad.json5")
	testutil.WritePath(t, badSnippet, "{ this is not valid json5")

	ui := termiotest.NewTestMock(t)
	cf, err := LoadConfigFiles(agent.Resolve(a), "", &ui, true)
	if err != nil {
		t.Fatalf("LoadConfigFiles: %v", err)
	}
	if cf.HasSnippets {
		t.Errorf("HasSnippets = true, want the only group snippet skipped")
	}
	if len(cf.Skipped) != 1 || cf.Skipped[0].Path != badSnippet || cf.Skipped[0].Err == nil {
		t.Errorf("Skipped = %+v, want the bad group snippet %s with a parse error", cf.Skipped, badSnippet)
	}
	if !slices.ContainsFunc(ui.WarnCalls, func(w string) bool {
		return strings.Contains(w, badSnippet) && strings.Contains(w, "skipping agent config snippet")
	}) {
		t.Errorf("WarnCalls = %v, want a warning naming %s", ui.WarnCalls, badSnippet)
	}
}

// TestSuggestedSnippetDirWithGroupScopes pins that group agent config dirs
// count as existing scopes: no dirs suggests the generic user dir, while an
// existing group dir suppresses the suggestion.
func TestSuggestedSnippetDirWithGroupScopes(t *testing.T) {
	outerConfigDir, _, _ := withNestedGroupAgentConfigs(t)
	cp := configpaths.Get()
	a, _ := agent.Lookup("opencode2")
	hostHome, err := cp.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	vmHome := t.TempDir()

	ui := termiotest.NewTestMock(t)
	cf, err := LoadConfigFilesForHost(agent.Resolve(a), "", hostHome, vmHome, &ui, true)
	if err != nil {
		t.Fatalf("LoadConfigFilesForHost: %v", err)
	}
	genericDir := filepath.Join(cp.UserConfigDir(), a.ConfigDirName())
	want := genericDir
	if rel, err := filepath.Rel(hostHome, genericDir); err == nil && filepath.IsLocal(rel) {
		want = filepath.Join("~", rel)
	}
	if cf.SuggestedSnippetDir != want {
		t.Errorf(
			"SuggestedSnippetDir with no agent dirs = %q, want the generic user dir %q",
			cf.SuggestedSnippetDir,
			want,
		)
	}

	if err := os.MkdirAll(filepath.Join(outerConfigDir, a.ConfigDirName()), 0o755); err != nil {
		t.Fatal(err)
	}
	ui = termiotest.NewTestMock(t)
	cf, err = LoadConfigFilesForHost(agent.Resolve(a), "", hostHome, vmHome, &ui, true)
	if err != nil {
		t.Fatalf("LoadConfigFilesForHost with a group dir: %v", err)
	}
	if cf.SuggestedSnippetDir != "" {
		t.Errorf(
			"SuggestedSnippetDir with a group agent dir = %q, want empty (the group is an existing scope)",
			cf.SuggestedSnippetDir,
		)
	}
}
