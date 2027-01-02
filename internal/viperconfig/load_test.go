package viperconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	cmp "github.com/google/go-cmp/cmp"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
	"github.com/titanous/json5"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/homeconfig"
	"github.com/inoio/agents-sandbox/internal/notify"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/testutil"
	"github.com/inoio/agents-sandbox/internal/upgrade"
)

// TestConfigLayersOrderAndPaths pins the layer order and the resolved path of
// every file layer. The order is the one NewResolver documents and merges, so
// display and merge cannot drift: both walk the same slice.
func TestConfigLayersOrderAndPaths(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	// Only the generic user layer has a file, so Present separates the layers
	// that resolve to a config file from the ones that do not.
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{"cpus": 2})

	layers := ConfigLayers(configpaths.Get(), "widget-bbb")

	wantNames := []string{
		"generic user config",
		"per-project user config",
		"project config",
		"env",
		"flags",
	}
	if len(layers) != len(wantNames) {
		t.Fatalf("ConfigLayers returned %d layers, want %d: %+v", len(layers), len(wantNames), layers)
	}
	for i, want := range wantNames {
		if layers[i].Name != want {
			t.Errorf("layer %d name = %q, want %q", i, layers[i].Name, want)
		}
	}

	wantPaths := []string{
		cp.UserConfigDir(),
		cp.UserSlugConfigDir("widget-bbb"),
		cp.ProjectConfigDir(),
		"",
		"",
	}
	for i, want := range wantPaths {
		if layers[i].Path != want {
			t.Errorf("layer %d path = %q, want %q", i, layers[i].Path, want)
		}
	}

	wantPresent := []bool{true, false, false, false, false}
	for i, want := range wantPresent {
		if layers[i].Present != want {
			t.Errorf("layer %d present = %v, want %v", i, layers[i].Present, want)
		}
	}
}

// withGroupLauncherConfig builds a real-path layout with one project group
// enclosing a project: pinned HOME/XDG directories, a group .agents-sandbox
// under home, and a project root beneath the group whose workspace-root
// locator reports the project root. It returns the group config directory and
// the project root.
func withGroupLauncherConfig(t *testing.T) (groupDir, projectRoot string) {
	t.Helper()
	home := isolateGroupLauncherHome(t)
	groupDir = filepath.Join(home, "group", configpaths.ProjectConfigDir)
	projectRoot = filepath.Join(home, "group", "project")
	for _, dir := range []string{groupDir, filepath.Join(projectRoot, configpaths.ProjectConfigDir)} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("MkdirAll(%q): %v", dir, err)
		}
	}
	t.Chdir(projectRoot)
	configpathstest.WithWorkspaceRootLocator(t, func(string) (string, bool) {
		return projectRoot, true
	})
	return groupDir, projectRoot
}

// withNestedGroupLauncherConfigs builds the same real-path layout with two
// nested groups enclosing the project: outer home/group and inner
// home/group/inner. It returns both group config dirs and the project root.
func withNestedGroupLauncherConfigs(t *testing.T) (outerDir, innerDir, projectRoot string) {
	t.Helper()
	home := isolateGroupLauncherHome(t)
	outerDir = filepath.Join(home, "group", configpaths.ProjectConfigDir)
	innerDir = filepath.Join(home, "group", "inner", configpaths.ProjectConfigDir)
	projectRoot = filepath.Join(home, "group", "inner", "project")
	for _, dir := range []string{
		outerDir,
		innerDir,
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
	return outerDir, innerDir, projectRoot
}

// isolateGroupLauncherHome pins and returns the canonical host home used by
// group launcher-config tests.
func isolateGroupLauncherHome(t *testing.T) string {
	t.Helper()
	isolateLauncherEnv(t)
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
	return home
}

// TestConfigLayersIncludesGroupLauncherConfig pins that the layer list carries
// the enclosing project-group config between the generic user and per-slug
// layers, present or absent.
func TestConfigLayersIncludesGroupLauncherConfig(t *testing.T) {
	for _, tc := range []struct {
		name          string
		writeGroup    bool
		wantGroupSeen bool
	}{
		{name: "group config present", writeGroup: true, wantGroupSeen: true},
		{name: "group config absent", writeGroup: false, wantGroupSeen: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			groupDir, _ := withGroupLauncherConfig(t)
			cp := configpaths.Get()
			if err := os.MkdirAll(cp.UserConfigDir(), 0o750); err != nil {
				t.Fatal(err)
			}
			testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{"cpus": 2})
			if tc.writeGroup {
				testutil.WriteYAML(t, groupDir, "config.yaml", map[string]any{"cpus": 4})
			}

			layers := ConfigLayers(cp, "widget-bbb")

			wantNames := []string{
				"generic user config",
				"group config",
				"per-project user config",
				"project config",
				"env",
				"flags",
			}
			if len(layers) != len(wantNames) {
				t.Fatalf("ConfigLayers returned %d layers, want %d: %+v", len(layers), len(wantNames), layers)
			}
			for i, want := range wantNames {
				if layers[i].Name != want {
					t.Errorf("layer %d name = %q, want %q", i, layers[i].Name, want)
				}
			}

			wantPaths := []string{
				cp.UserConfigDir(),
				groupDir,
				cp.UserSlugConfigDir("widget-bbb"),
				cp.ProjectConfigDir(),
				"",
				"",
			}
			for i, want := range wantPaths {
				if layers[i].Path != want {
					t.Errorf("layer %d path = %q, want %q", i, layers[i].Path, want)
				}
			}

			wantPresent := []bool{true, tc.wantGroupSeen, false, false, false, false}
			for i, want := range wantPresent {
				if layers[i].Present != want {
					t.Errorf("layer %d present = %v, want %v", i, layers[i].Present, want)
				}
			}
		})
	}
}

// TestNewResolverMergesGroupLauncherConfigInPrecedenceOrder pins that the
// launcher merge reads group config after generic user config and before the
// per-slug and project layers.
func TestNewResolverMergesGroupLauncherConfigInPrecedenceOrder(t *testing.T) {
	groupDir, projectRoot := withGroupLauncherConfig(t)
	cp := configpaths.Get()
	if err := os.MkdirAll(cp.UserConfigDir(), 0o750); err != nil {
		t.Fatal(err)
	}
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{"cpus": 2, "tmp-size": "1G"})
	testutil.WriteYAML(t, groupDir, "config.yaml", map[string]any{"cpus": 4, "tmp-size": "4G"})

	assertResolved := func(t *testing.T, wantCPUs uint8, wantTmpSize string) {
		t.Helper()
		r, err := NewResolver(nil, cp, "widget-bbb")
		if err != nil {
			t.Fatalf("NewResolver: %v", err)
		}
		cfg := r.Config()
		if cfg.CPUs != wantCPUs || cfg.TmpSize != wantTmpSize {
			t.Errorf("resolved cpus=%d tmp-size=%q, want cpus=%d tmp-size=%q",
				cfg.CPUs, cfg.TmpSize, wantCPUs, wantTmpSize)
		}
	}

	assertResolved(t, 4, "4G")

	if err := os.MkdirAll(cp.UserSlugConfigDir("widget-bbb"), 0o750); err != nil {
		t.Fatal(err)
	}
	testutil.WriteYAML(t, cp.UserSlugConfigDir("widget-bbb"), "config.yaml", map[string]any{"cpus": 6})
	assertResolved(t, 6, "4G")

	testutil.WriteYAML(
		t,
		filepath.Join(projectRoot, configpaths.ProjectConfigDir),
		"config.yaml",
		map[string]any{"cpus": 8},
	)
	assertResolved(t, 8, "4G")
}

// TestNewResolverRanksNestedGroupsOuterToInner pins that when several groups
// enclose the project, the inner group's launcher config overrides the outer
// group's values and still sits below the per-slug layer.
func TestNewResolverRanksNestedGroupsOuterToInner(t *testing.T) {
	outerDir, innerDir, _ := withNestedGroupLauncherConfigs(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, outerDir, "config.yaml", map[string]any{"cpus": 2, "tmp-size": "3G"})
	testutil.WriteYAML(t, innerDir, "config.yaml", map[string]any{"cpus": 4})

	assertResolved := func(t *testing.T, wantCPUs uint8, wantTmpSize string) {
		t.Helper()
		r, err := NewResolver(nil, cp, "widget-bbb")
		if err != nil {
			t.Fatalf("NewResolver: %v", err)
		}
		cfg := r.Config()
		if cfg.CPUs != wantCPUs || cfg.TmpSize != wantTmpSize {
			t.Errorf("resolved cpus=%d tmp-size=%q, want cpus=%d tmp-size=%q",
				cfg.CPUs, cfg.TmpSize, wantCPUs, wantTmpSize)
		}
	}

	assertResolved(t, 4, "3G")

	if err := os.MkdirAll(cp.UserSlugConfigDir("widget-bbb"), 0o750); err != nil {
		t.Fatal(err)
	}
	testutil.WriteYAML(t, cp.UserSlugConfigDir("widget-bbb"), "config.yaml", map[string]any{"cpus": 6})
	assertResolved(t, 6, "3G")
}

// TestNewResolverLoadsGroupHomeLayersInOrder pins that the resolver's home
// layers come from the same ordered scopes as the launcher file layers:
// generic, outer group, inner group, per-slug, project. Each layer's relative
// source resolves against the config dir that declared it.
func TestNewResolverLoadsGroupHomeLayersInOrder(t *testing.T) {
	outerDir, innerDir, projectRoot := withNestedGroupLauncherConfigs(t)
	cp := configpaths.Get()
	genericDir := cp.UserConfigDir()
	slugDir := cp.UserSlugConfigDir("widget-bbb")
	projectDir := cp.ProjectConfigDir()
	if err := os.MkdirAll(filepath.Join(projectRoot, projectDir), 0o750); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{genericDir, slugDir} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	testutil.WriteYAML(t, genericDir, "config.yaml", map[string]any{
		"home": map[string]any{".generic": "generic.cfg"},
	})
	testutil.WriteYAML(t, outerDir, "config.yaml", map[string]any{
		"home": map[string]any{".outer": "outer.cfg"},
	})
	testutil.WriteYAML(t, innerDir, "config.yaml", map[string]any{
		"home": map[string]any{".inner": "inner.cfg"},
	})
	testutil.WriteYAML(t, slugDir, "config.yaml", map[string]any{
		"home": map[string]any{".slug": "slug.cfg"},
	})
	testutil.WriteYAML(t, projectDir, "config.yaml", map[string]any{
		"home": map[string]any{".project": "project.cfg"},
	})

	r, err := NewResolver(nil, cp, "widget-bbb")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	layers, hasHome := r.Home()
	if !hasHome {
		t.Fatal("Home() hasHome = false, want true")
	}
	wantDirs := []string{genericDir, outerDir, innerDir, slugDir, projectDir}
	if len(layers) != len(wantDirs) {
		t.Fatalf("Home() returned %d layers, want %d: %+v", len(layers), len(wantDirs), layers)
	}
	for i, want := range wantDirs {
		if layers[i].Dir != want {
			t.Errorf("layer %d dir = %q, want %q", i, layers[i].Dir, want)
		}
	}

	pairs, err := homeconfig.DescribeLayers(layers, "/home/dev", nil)
	if err != nil {
		t.Fatalf("DescribeLayers: %v", err)
	}
	wantSources := map[string]string{
		"/home/dev/.generic": filepath.Join(genericDir, "generic.cfg"),
		"/home/dev/.outer":   filepath.Join(outerDir, "outer.cfg"),
		"/home/dev/.inner":   filepath.Join(innerDir, "inner.cfg"),
		"/home/dev/.slug":    filepath.Join(slugDir, "slug.cfg"),
		"/home/dev/.project": filepath.Join(projectDir, "project.cfg"),
	}
	if len(pairs) != len(wantSources) {
		t.Fatalf("DescribeLayers returned %d pairs, want %d: %v", len(pairs), len(wantSources), pairs)
	}
	for _, pair := range pairs {
		want, ok := wantSources[pair[0]]
		if !ok {
			t.Errorf("unexpected home target %q", pair[0])
			continue
		}
		if pair[1] != want {
			t.Errorf("home target %q source = %q, want %q", pair[0], pair[1], want)
		}
		delete(wantSources, pair[0])
	}
	for target := range wantSources {
		t.Errorf("missing home target %q", target)
	}
}

func TestResolverQuietAndProvisionHostConfigFalse(t *testing.T) {
	if NewResolverWithConfig(Config{Quiet: false}).Quiet() {
		t.Error("Quiet() = true, want false")
	}
	if !NewResolverWithConfig(Config{Quiet: true}).Quiet() {
		t.Error("Quiet() = false, want true")
	}
	if NewResolverWithConfig(Config{ProvisionHostConfig: false}).ProvisionHostConfig() {
		t.Error("ProvisionHostConfig() = true, want false")
	}
	if !NewResolverWithConfig(Config{ProvisionHostConfig: true}).ProvisionHostConfig() {
		t.Error("ProvisionHostConfig() = false, want true")
	}
}

// Host-config provisioning is opt-in: with no configuration at all, an
// unset key resolves to false so credentials are not copied into the VM until
// the operator asks for it.
func TestProvisionHostConfigDefaultsFalse(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if r.ProvisionHostConfig() {
		t.Error("ProvisionHostConfig() = true, want the default false")
	}
}

// An explicit true still turns provisioning on: the secure default must not
// shadow a deliberate opt-in.
func TestProvisionHostConfigExplicitTrueStillHonored(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml",
		map[string]any{"provision-host-config": true})

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if !r.ProvisionHostConfig() {
		t.Error("ProvisionHostConfig() = false, want an explicit provision-host-config: true to enable it")
	}
}

// A 1ns interval is positive but below the floor, so the <= 0 guard must not
// swallow it.
func TestResolverUpgradeIntervalOneNanosecond(t *testing.T) {
	r := NewResolverWithConfig(Config{Upgrade: UpgradeConfig{Interval: time.Nanosecond}})
	if got := r.UpgradeInterval(); got != upgrade.MinInterval {
		t.Errorf("UpgradeInterval() = %v, want %v", got, upgrade.MinInterval)
	}
}

func TestResolverGettersReturnConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cfg := Config{
		CPUs: 4, Memory: "8G", TmpSize: "4G", DiskSize: "32G", WorkspaceQuota: "64G",
		Yes: true, LogLevel: "verbose", Quiet: true,
		AutoPruneAge: 7 * 24 * time.Hour, ManualPruneAge: 14 * 24 * time.Hour,
		AutoStopOnActiveSessions: true, AutoStopTimeout: 30 * time.Second, AutoStopMaxSessionRetries: 5,
		Agent: "pi", ProvisionHostConfig: true,
	}
	r := NewResolverWithConfig(cfg)
	if r.cfg.CPUs != 4 || r.cfg.Memory != "8G" || r.cfg.TmpSize != "4G" || r.cfg.DiskSize != "32G" ||
		r.cfg.WorkspaceQuota != "64G" {
		t.Errorf("resource getters mismatch: %+v", cfg)
	}
	if !r.Yes() || r.LogLevel() != "verbose" || !r.Quiet() {
		t.Error("UI getters mismatch")
	}
	if r.Agent() != "pi" || !r.ProvisionHostConfig() {
		t.Error("agent getters mismatch")
	}
	if r.AutoPruneAge() != 7*24*time.Hour || r.ManualPruneAge() != 14*24*time.Hour {
		t.Error("prune getters mismatch")
	}
	if !r.cfg.AutoStopOnActiveSessions ||
		r.cfg.AutoStopTimeout != 30*time.Second || r.cfg.AutoStopMaxSessionRetries != 5 {
		t.Error("autostop getters mismatch")
	}
}

func TestResolverWorkspaceQuotaGetter(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cfg := Config{WorkspaceQuota: "16G"}
	r := NewResolverWithConfig(cfg)
	if r.cfg.WorkspaceQuota != "16G" {
		t.Errorf("WorkspaceQuota = %q; want 16G", r.cfg.WorkspaceQuota)
	}
}

func TestResolverAgentGetter(t *testing.T) {
	r := NewResolverWithConfig(Config{Agent: "pi"})
	if r.Agent() != "pi" {
		t.Errorf("Agent = %q; want pi", r.Agent())
	}
}

func TestDockerDefaultsFalse(t *testing.T) {
	r := NewResolverWithConfig(Config{})
	if r.Config().Docker {
		t.Error("Config().Docker = true, want default false")
	}
}

func TestResolverUpgradeGetters(t *testing.T) {
	r := NewResolverWithConfig(Config{
		Upgrade: UpgradeConfig{Mode: "auto", Interval: 2 * time.Hour},
	})
	if r.UpgradeMode() != upgrade.ModeAuto {
		t.Fatalf("UpgradeMode = %q, want %q", r.UpgradeMode(), upgrade.ModeAuto)
	}
	if r.UpgradeInterval() != 2*time.Hour {
		t.Fatalf("UpgradeInterval = %v, want 2h", r.UpgradeInterval())
	}
}

func TestResolverUpgradeDefaults(t *testing.T) {
	r := NewResolverWithConfig(Config{})
	if r.UpgradeMode() != upgrade.ModePrompt {
		t.Fatalf("UpgradeMode default = %q, want prompt", r.UpgradeMode())
	}
	if r.UpgradeInterval() != upgrade.DefaultInterval {
		t.Fatalf("UpgradeInterval default = %v, want %v", r.UpgradeInterval(), upgrade.DefaultInterval)
	}
}

func TestResolverUpgradeIntervalClampsMin(t *testing.T) {
	r := NewResolverWithConfig(Config{Upgrade: UpgradeConfig{Interval: time.Minute}})
	if r.UpgradeInterval() != upgrade.MinInterval {
		t.Fatalf("UpgradeInterval = %v, want clamped to %v", r.UpgradeInterval(), upgrade.MinInterval)
	}
}

func TestResolverUpgradeChannel(t *testing.T) {
	if got := NewResolverWithConfig(Config{}).UpgradeChannel(); got != upgrade.ChannelStable {
		t.Fatalf("UpgradeChannel default = %q, want stable", got)
	}
	r := NewResolverWithConfig(Config{Upgrade: UpgradeConfig{Channel: "canary"}})
	if got := r.UpgradeChannel(); got != upgrade.ChannelCanary {
		t.Fatalf("UpgradeChannel = %q, want canary", got)
	}
	// Unparsable values are possible via NewResolverWithConfig, which skips
	// validation, and fall back to stable.
	if got := NewResolverWithConfig(
		Config{Upgrade: UpgradeConfig{Channel: "bogus"}},
	).UpgradeChannel(); got != upgrade.ChannelStable {
		t.Fatalf("UpgradeChannel(bogus) = %q, want stable", got)
	}
}

func TestResolverNotifyDefaults(t *testing.T) {
	r := NewResolverWithConfig(Config{})
	cfg := resolverNotify(r)
	if cfg.Active() {
		t.Errorf("default notify should be inactive, got %+v", cfg)
	}
	if cfg.Audio != notify.AudioOff {
		t.Errorf("default audio = %q, want off", cfg.Audio)
	}
}

// TestResolverConfigReturnsACopy pins the accessor runoptions.Build consumes:
// a non-nil resolver returns a deep copy of its config, and a nil resolver
// returns nil (which runoptions.Build treats as "no config").
func TestResolverConfigReturnsACopy(t *testing.T) {
	r := NewResolverWithConfig(Config{
		CPUs: 4, Agent: "pi", OpenLinks: true,
		Ports: []string{"3000"},
		Network: network.Policy{
			Profiles:    []network.Profile{network.ProfilePublic},
			EgressAllow: []string{"example.com"},
			EgressDeny:  []string{"bad.example"},
			DNSServers:  []string{"1.1.1.1"},
			TLSBypass:   []string{"registry.example.com"},
		},
		Mounts: mounts.Mounts{"/guest": {Source: "/host"}},
		Home:   homeconfig.Layers{{Dir: "/cfg", Manifest: homeconfig.Manifest{"~/.x": {Source: "/host/.x"}}}},
		Secrets: Secrets{
			Common: SecretCommon{AllowPlaceholderFor: []string{"model.example"}},
		},
	})

	got := r.Config()
	if got == nil {
		t.Fatal("Config() = nil, want the resolved config")
	}
	if got.CPUs != 4 || got.Agent != "pi" || !got.OpenLinks {
		t.Errorf("Config() = %+v, want cpus 4, agent pi, open-links true", *got)
	}

	// The returned config must be a deep copy: mutating any field, including the
	// slices and maps, cannot change later resolver reads.
	got.Agent = "claudecode"
	got.Network.Profiles[0] = network.ProfileHost
	got.Network.EgressAllow[0] = "evil.example"
	got.Network.EgressDeny[0] = "evil.example"
	got.Network.DNSServers[0] = "8.8.8.8"
	got.Network.TLSBypass[0] = "evil.example"
	got.Secrets.Common.AllowPlaceholderFor[0] = "evil.example"
	got.Mounts["/guest"] = mounts.BindMount{Source: "/evil"}
	got.Home[0].Manifest["~/.x"] = homeconfig.Entry{Source: "/evil"}
	got.Ports[0] = "9999"
	again := r.Config()
	if again.Agent != "pi" {
		t.Errorf("mutating Config().Agent changed the resolver: Agent = %q, want pi", again.Agent)
	}
	if again.Network.Profiles[0] != network.ProfilePublic ||
		again.Network.EgressAllow[0] != "example.com" ||
		again.Network.EgressDeny[0] != "bad.example" ||
		again.Network.DNSServers[0] != "1.1.1.1" ||
		again.Network.TLSBypass[0] != "registry.example.com" {
		t.Errorf("mutating Config() network changed the resolver: %+v", again.Network)
	}
	if again.Mounts["/guest"].Source != "/host" {
		t.Errorf("mutating Config() mounts changed the resolver: %+v", again.Mounts)
	}
	if again.Secrets.Common.AllowPlaceholderFor[0] != "model.example" {
		t.Errorf("mutating Config() secrets changed the resolver: %+v", again.Secrets)
	}
	if again.Home[0].Manifest["~/.x"].Source != "/host/.x" {
		t.Errorf("mutating Config() home changed the resolver: %+v", again.Home)
	}
	if again.Ports[0] != "3000" {
		t.Errorf("mutating Config() ports changed the resolver: %+v", again.Ports)
	}

	var nilResolver *Resolver
	if nilResolver.Config() != nil {
		t.Error("Config() on a nil resolver = non-nil, want nil")
	}
}

// TestLauncherAndHomeLoadersSelectTheSameConfigFile pins that the launcher
// config and the home manifest come from the same file of a directory holding
// several candidates. Both loaders discover their file through
// configpaths.FindConfigFile, so no second lookup can silently make them read
// different files.
func TestLauncherAndHomeLoadersSelectTheSameConfigFile(t *testing.T) {
	dir := t.TempDir()
	testutil.WriteFile(t, dir, "config.yaml", "cpus: 1\nhome:\n  .sandbox/from-yaml: /tmp/from-yaml\n")
	testutil.WriteFile(t, dir, "config.json", `{"cpus": 99, "home": {".sandbox/from-json": "/tmp/from-json"}}`)
	testutil.WriteFile(t, dir, "config.json5", `{cpus: 7}`)

	path, ext, ok := configpaths.FindConfigFile(dir)
	if !ok || path != filepath.Join(dir, "config.yaml") || ext != ".yaml" {
		t.Fatalf(
			"configpaths.FindConfigFile(%q) = %q, %q, %v; want %q, .yaml, true",
			dir, path, ext, ok, filepath.Join(dir, "config.yaml"),
		)
	}

	v := viper.New()
	if _, _, err := mergeDirFile(v, dir); err != nil {
		t.Fatalf("mergeDir(%q): %v", dir, err)
	}
	if got := v.GetUint8("cpus"); got != 1 {
		t.Errorf("launcher config cpus = %d, want 1 from config.yaml", got)
	}

	layers, has, err := homeconfig.LoadLayers([]string{dir})
	if err != nil {
		t.Fatalf("LoadLayers: %v", err)
	}
	if !has {
		t.Fatal("LoadLayers reported no home manifest")
	}
	if got := layers[0].Manifest[".sandbox/from-yaml"].Source; got != "/tmp/from-yaml" {
		t.Errorf("home manifest %v is not the config.yaml layer", layers[0].Manifest)
	}
	if _, ok := layers[0].Manifest[".sandbox/from-json"]; ok {
		t.Errorf("home manifest read config.json, got %v", layers[0].Manifest)
	}
}

// TestHomeKeyFromPerSlugConfig proves the per-slug user config dir contributes
// its home manifest to the resolver, so home entries can be scoped per project.
func TestHomeKeyFromPerSlugConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserSlugConfigDir("widget-bbb"), "config.yaml", map[string]any{
		"home": map[string]any{".gitconfig": ""},
	})

	r, err := NewResolver(nil, configpaths.Get(), "widget-bbb")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	cfg := r.Config()
	for _, layer := range cfg.Home {
		if _, ok := layer.Manifest[".gitconfig"]; ok {
			if layer.Dir != cp.UserSlugConfigDir("widget-bbb") {
				t.Errorf(
					"home layer holding .gitconfig has Dir %q, want %q",
					layer.Dir, cp.UserSlugConfigDir("widget-bbb"),
				)
			}
			return
		}
	}
	t.Errorf("expected the per-slug home entry .gitconfig in cfg.Home, got %+v", cfg.Home)
}

// TestParseLayerSettingsReadsOneLayerAlone pins that one config file's bytes
// are parsed on their own, in any supported format, so a caller can tell what
// that layer sets independently of the merged view.
func TestParseLayerSettingsReadsOneLayerAlone(t *testing.T) {
	want := LayerSettings{
		Values: map[string]any{"memory": "8G", "network": map[string]any{"profile": "public"}},
		RawLeaves: []RawLeaf{
			{KeyPath: []string{"memory"}, Value: "8G"},
			{KeyPath: []string{"network", "profile"}, Value: "public"},
		},
	}
	for ext, data := range map[string]string{
		".yaml":  "memory: 8G\nnetwork:\n  profile: public\n",
		".json5": "{memory: '8G', network: {profile: 'public'}}",
	} {
		settings, err := ParseLayerSettings("config"+ext, []byte(data))
		if err != nil {
			t.Fatalf("%s: ParseLayerSettings: %v", ext, err)
		}
		if diff := cmp.Diff(want, settings); diff != "" {
			t.Errorf("%s: settings = %#v, want %#v (-want +got):\n%s", ext, settings, want, diff)
		}
	}
}

// TestParseLayerSettingsPreservesExplicitNulls pins that one layer's explicit
// null leaves are reported as separate paths with viper's key normalization,
// because a higher layer's null clears a lower layer's value during the merge
// even though AllSettings drops nil values.
func TestParseLayerSettingsPreservesExplicitNulls(t *testing.T) {
	want := LayerSettings{
		Values:    map[string]any{"network": map[string]any{"profile": "public"}},
		NullPaths: []string{"memory", "network.extra", "tmp-size"},
		RawLeaves: []RawLeaf{
			{KeyPath: []string{"memory"}, Value: nil},
			{KeyPath: []string{"network", "extra"}, Value: nil},
			{KeyPath: []string{"network", "profile"}, Value: "public"},
			{KeyPath: []string{"tmp-size"}, Value: nil},
		},
	}
	for ext, data := range map[string]string{
		".yaml":  "Memory: null\nTmp-Size: null\nNetwork:\n  Profile: public\n  Extra: null\n",
		".json5": "{Memory: null, 'Tmp-Size': null, Network: {Profile: 'public', Extra: null}}",
	} {
		t.Run(ext, func(t *testing.T) {
			settings, err := ParseLayerSettings("config"+ext, []byte(data))
			if err != nil {
				t.Fatalf("ParseLayerSettings: %v", err)
			}
			if diff := cmp.Diff(want, settings); diff != "" {
				t.Errorf("settings = %#v, want %#v (-want +got):\n%s", settings, want, diff)
			}
		})
	}
}

// TestParseLayerSettingsUsesTheResolvedValueOverALiteralNull pins that a
// literal dotted null does not hide the nested value the resolver sees, and
// that both the nested value and the literal null's clearing effect are
// reported: viper's unmarked merge skips the nil literal and resolves the
// nested profile, while the null path stays separate beside it.
func TestParseLayerSettingsUsesTheResolvedValueOverALiteralNull(t *testing.T) {
	want := LayerSettings{
		Values:    map[string]any{"network": map[string]any{"profile": "none"}},
		NullPaths: []string{"network.profile", "other"},
		RawLeaves: []RawLeaf{
			{KeyPath: []string{"network", "profile"}, Value: "none"},
			{KeyPath: []string{"network.profile"}, Value: nil},
			{KeyPath: []string{"other"}, Value: nil},
		},
	}
	for ext, data := range map[string]string{
		".yaml":  "network.profile: null\nnetwork:\n  profile: none\nother: null\n",
		".json5": "{'network.profile': null, network: {profile: 'none'}, other: null}",
	} {
		t.Run(ext, func(t *testing.T) {
			settings, err := ParseLayerSettings("config"+ext, []byte(data))
			if err != nil {
				t.Fatalf("ParseLayerSettings: %v", err)
			}
			if diff := cmp.Diff(want, settings); diff != "" {
				t.Errorf("settings = %#v, want %#v (-want +got):\n%s", settings, want, diff)
			}
		})
	}
}

// TestParseLayerSettingsReportsResolvedLeafBesideAncestorAndLiteralNull pins
// that an explicit null ancestor and a deeper literal null do not overwrite a
// resolved leaf: the resolved values, null paths, and raw leaf key shapes are
// reported independently.
func TestParseLayerSettingsReportsResolvedLeafBesideAncestorAndLiteralNull(t *testing.T) {
	data := []byte("agents: null\nagents.pi:\n  network:\n    profile: none\nagents.pi.network.profile: null\n")
	want := LayerSettings{
		Values: map[string]any{
			"agents": map[string]any{
				"pi": map[string]any{
					"network": map[string]any{"profile": "none"},
				},
			},
		},
		NullPaths: []string{"agents", "agents.pi.network.profile"},
		RawLeaves: []RawLeaf{
			{KeyPath: []string{"agents"}, Value: nil},
			{KeyPath: []string{"agents.pi", "network", "profile"}, Value: "none"},
			{KeyPath: []string{"agents.pi.network.profile"}, Value: nil},
		},
	}
	settings, err := ParseLayerSettings("config.yaml", data)
	if err != nil {
		t.Fatalf("ParseLayerSettings: %v", err)
	}
	if diff := cmp.Diff(want, settings); diff != "" {
		t.Errorf("settings = %#v, want %#v (-want +got):\n%s", settings, want, diff)
	}

	changed, err := ParseLayerSettings(
		"config.yaml",
		[]byte("agents: null\nagents.pi:\n  network:\n    profile: public\nagents.pi.network.profile: null\n"),
	)
	if err != nil {
		t.Fatalf("ParseLayerSettings: %v", err)
	}
	if diff := cmp.Diff(settings.NullPaths, changed.NullPaths); diff != "" {
		t.Errorf("NullPaths changed with the resolved value (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(settings.Values, changed.Values); diff == "" {
		t.Error("Values kept the old resolved profile")
	}
}

// TestParseLayerSettingsProjectsClearingNullOverFlattenedMapping pins that an
// explicit null at a root key beside a nested value from a literal descendant
// key keeps both the resolved value and the null path.
func TestParseLayerSettingsProjectsClearingNullOverFlattenedMapping(t *testing.T) {
	data := []byte("a: null\na.b.c: none\n")
	want := LayerSettings{
		Values:    map[string]any{"a": map[string]any{"b": map[string]any{"c": "none"}}},
		NullPaths: []string{"a"},
		RawLeaves: []RawLeaf{
			{KeyPath: []string{"a"}, Value: nil},
			{KeyPath: []string{"a.b.c"}, Value: "none"},
		},
	}
	for call := range 20 {
		settings, err := ParseLayerSettings("config.yaml", data)
		if err != nil {
			t.Fatalf("call %d: ParseLayerSettings: %v", call, err)
		}
		if diff := cmp.Diff(want, settings); diff != "" {
			t.Fatalf("call %d: settings = %#v, want %#v (-want +got):\n%s", call, settings, want, diff)
		}
	}
}

// TestParseLayerSettingsProjectsConflictingNullsDeterministically pins that
// ancestor and descendant explicit nulls yield one result on every call.
func TestParseLayerSettingsProjectsConflictingNullsDeterministically(t *testing.T) {
	data := []byte("a: null\na.b: null\n")
	want := LayerSettings{
		Values:    map[string]any{},
		NullPaths: []string{"a", "a.b"},
		RawLeaves: []RawLeaf{
			{KeyPath: []string{"a"}, Value: nil},
			{KeyPath: []string{"a.b"}, Value: nil},
		},
	}
	for call := range 200 {
		settings, err := ParseLayerSettings("config.yaml", data)
		if err != nil {
			t.Fatalf("call %d: ParseLayerSettings: %v", call, err)
		}
		if diff := cmp.Diff(want, settings); diff != "" {
			t.Fatalf("call %d: settings = %#v, want %#v (-want +got):\n%s", call, settings, want, diff)
		}
	}
}

// TestParseLayerSettingsKeepsDuplicateNullPathOnce pins that a null reached
// both through a nested mapping and a literal dotted key reports once.
func TestParseLayerSettingsKeepsDuplicateNullPathOnce(t *testing.T) {
	settings, err := ParseLayerSettings("config.yaml", []byte("a:\n  b: null\na.b: null\n"))
	if err != nil {
		t.Fatalf("ParseLayerSettings: %v", err)
	}
	want := LayerSettings{
		Values:    map[string]any{},
		NullPaths: []string{"a.b"},
		RawLeaves: []RawLeaf{
			{KeyPath: []string{"a", "b"}, Value: nil},
			{KeyPath: []string{"a.b"}, Value: nil},
		},
	}
	if diff := cmp.Diff(want, settings); diff != "" {
		t.Errorf("settings = %#v, want %#v (-want +got):\n%s", settings, want, diff)
	}
}

// TestParseLayerSettingsRetainsNullUnderScalarAncestor pins that a deeper
// explicit null under a scalar ancestor reports its null path beside the scalar.
func TestParseLayerSettingsRetainsNullUnderScalarAncestor(t *testing.T) {
	settings, err := ParseLayerSettings("config.yaml", []byte("a: 5\na.b: null\n"))
	if err != nil {
		t.Fatalf("ParseLayerSettings: %v", err)
	}
	want := LayerSettings{
		Values:    map[string]any{"a": 5},
		NullPaths: []string{"a.b"},
		RawLeaves: []RawLeaf{
			{KeyPath: []string{"a"}, Value: 5},
			{KeyPath: []string{"a.b"}, Value: nil},
		},
	}
	if diff := cmp.Diff(want, settings); diff != "" {
		t.Errorf("settings = %#v, want %#v (-want +got):\n%s", settings, want, diff)
	}
}

// TestParseLayerSettingsHandlesNullsUnderNonStringKeyMappings pins that a YAML
// mapping with a non-string key, which decodes to map[any]any, still contributes
// its explicit null leaves with stringified keys.
func TestParseLayerSettingsHandlesNullsUnderNonStringKeyMappings(t *testing.T) {
	data := []byte("memory-autogrow:\n  1: null\n  max: null\n")
	settings, err := ParseLayerSettings("config.yaml", data)
	if err != nil {
		t.Fatalf("ParseLayerSettings: %v", err)
	}
	want := LayerSettings{
		Values:    map[string]any{},
		NullPaths: []string{"memory-autogrow.1", "memory-autogrow.max"},
		RawLeaves: []RawLeaf{
			{KeyPath: []string{"memory-autogrow", "1"}, Value: nil},
			{KeyPath: []string{"memory-autogrow", "max"}, Value: nil},
		},
	}
	if diff := cmp.Diff(want, settings); diff != "" {
		t.Errorf("settings = %#v, want %#v (-want +got):\n%s", settings, want, diff)
	}
}

// TestCollectRawLeavesSortsCaseFoldedSiblingsByValue pins deterministic leaf
// ordering when a non-group document holds case-folded sibling keys.
func TestCollectRawLeavesSortsCaseFoldedSiblingsByValue(t *testing.T) {
	leaves := collectRawLeaves(map[string]any{"A": "b", "a": "a"})
	want := []RawLeaf{
		{KeyPath: []string{"a"}, Value: "a"},
		{KeyPath: []string{"a"}, Value: "b"},
	}
	if diff := cmp.Diff(want, leaves); diff != "" {
		t.Errorf("leaves = %#v, want %#v (-want +got):\n%s", leaves, want, diff)
	}
}

// TestCollectRawLeavesConvertsMapAnyAny pins that a nested mapping decoded
// with non-string keys still contributes its raw leaves with stringified,
// lowercased path segments.
func TestCollectRawLeavesConvertsMapAnyAny(t *testing.T) {
	leaves := collectRawLeaves(map[string]any{
		"Outer": map[any]any{
			1: map[any]any{"Inner.Null": nil},
		},
	})
	want := []RawLeaf{{KeyPath: []string{"outer", "1", "inner.null"}, Value: nil}}
	if diff := cmp.Diff(want, leaves); diff != "" {
		t.Errorf("leaves = %#v, want %#v (-want +got):\n%s", leaves, want, diff)
	}
}

// TestParseLayerSettingsReportsRawLeavesAtDepth pins that a literal dotted key
// under a mapping keeps its single dotted segment beside a sibling leaf.
func TestParseLayerSettingsReportsRawLeavesAtDepth(t *testing.T) {
	data := []byte("Memory-Autogrow:\n  Enabled: true\n  autogrow.max: 4G\n")
	settings, err := ParseLayerSettings("config.yaml", data)
	if err != nil {
		t.Fatalf("ParseLayerSettings: %v", err)
	}
	want := LayerSettings{
		Values: map[string]any{
			"memory-autogrow": map[string]any{
				"enabled":  true,
				"autogrow": map[string]any{"max": "4G"},
			},
		},
		RawLeaves: []RawLeaf{
			{KeyPath: []string{"memory-autogrow", "autogrow.max"}, Value: "4G"},
			{KeyPath: []string{"memory-autogrow", "enabled"}, Value: true},
		},
	}
	if diff := cmp.Diff(want, settings); diff != "" {
		t.Errorf("settings = %#v, want %#v (-want +got):\n%s", settings, want, diff)
	}
}

// TestParseLayerSettingsReportsNonRootEmptyMapping pins that a nested empty
// mapping projects as a normalized empty-object raw leaf, while a root empty
// mapping contributes no leaf.
func TestParseLayerSettingsReportsNonRootEmptyMapping(t *testing.T) {
	for ext, data := range map[string]string{
		".yaml":  "network:\n  egress-deny: {}\n",
		".json5": "{network: {'egress-deny': {}}}\n",
	} {
		t.Run(ext, func(t *testing.T) {
			settings, err := ParseLayerSettings("config"+ext, []byte(data))
			if err != nil {
				t.Fatalf("ParseLayerSettings: %v", err)
			}
			want := []RawLeaf{
				{KeyPath: []string{"network", "egress-deny"}, Value: map[string]any{}},
			}
			if diff := cmp.Diff(want, settings.RawLeaves); diff != "" {
				t.Errorf("RawLeaves = %#v, want %#v (-want +got):\n%s", settings.RawLeaves, want, diff)
			}
		})
	}
	root, err := ParseLayerSettings("config.yaml", []byte("{}\n"))
	if err != nil {
		t.Fatalf("ParseLayerSettings root empty: %v", err)
	}
	if len(root.RawLeaves) != 0 {
		t.Errorf("root empty mapping RawLeaves = %#v, want none", root.RawLeaves)
	}
}

// TestParseLayerSettingsCreatesMappingForANullOnlyNestedPath pins that an
// explicit null under a null-only mapping reports its null path.
func TestParseLayerSettingsCreatesMappingForANullOnlyNestedPath(t *testing.T) {
	data := []byte("a:\n  b: null\n")
	settings, err := ParseLayerSettings("config.yaml", data)
	if err != nil {
		t.Fatalf("ParseLayerSettings: %v", err)
	}
	want := LayerSettings{
		Values:    map[string]any{},
		NullPaths: []string{"a.b"},
		RawLeaves: []RawLeaf{{KeyPath: []string{"a", "b"}, Value: nil}},
	}
	if diff := cmp.Diff(want, settings); diff != "" {
		t.Errorf("settings = %#v, want %#v (-want +got):\n%s", settings, want, diff)
	}
}

// TestParseGroupLayerSettingsRejectsCaseCollidingKeys pins that group parsing
// refuses sibling keys that collide after viper's lowercasing, including
// stringified non-string keys and mappings inside sequences, while naming the
// file and conflicting keys.
func TestParseGroupLayerSettingsRejectsCaseCollidingKeys(t *testing.T) {
	for _, tc := range []struct {
		name, data string
		wantParts  []string
	}{
		{
			name:      "top-level",
			data:      "NETWORK:\n  profile: none\nNetwork:\n  profile: public\n",
			wantParts: []string{"config.yaml", `"NETWORK"`, `"Network"`, `normalize to "network"`},
		},
		{
			name:      "nested",
			data:      "network:\n  Profile: none\n  profile: public\n",
			wantParts: []string{"config.yaml", `"Profile"`, `"profile"`, "at network", `normalize to "profile"`},
		},
		{
			name:      "mapping in sequence",
			data:      "entries:\n  - Name: a\n    name: b\n",
			wantParts: []string{"config.yaml", `"Name"`, `"name"`, "at entries", `normalize to "name"`},
		},
		{
			name:      "deeply nested",
			data:      "outer:\n  inner:\n    Key: a\n    key: b\n",
			wantParts: []string{"config.yaml", `"Key"`, `"key"`, "at outer.inner", `normalize to "key"`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseGroupLayerSettings("config.yaml", []byte(tc.data))
			if err == nil {
				t.Fatal("ParseGroupLayerSettings accepted case-colliding keys")
			}
			for _, part := range tc.wantParts {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("err = %v; want it to contain %q", err, part)
				}
			}
		})
	}
}

// TestParseGroupLayerSettingsRejectsNonFiniteRawLeaves pins that a group file
// whose raw leaf cannot be JSON-encoded for the approval projection is refused,
// so a non-finite list element cannot hide a list change from the digest.
func TestParseGroupLayerSettingsRejectsNonFiniteRawLeaves(t *testing.T) {
	for ext, data := range map[string]string{
		".yaml":  "network:\n  egress-deny:\n    - .nan\n    - evil.example\n",
		".json5": "{network: {'egress-deny': [NaN, 'evil.example']}}\n",
	} {
		t.Run(ext, func(t *testing.T) {
			_, err := ParseGroupLayerSettings("config"+ext, []byte(data))
			if err == nil {
				t.Fatal("ParseGroupLayerSettings accepted a non-finite raw leaf")
			}
			for _, part := range []string{"config" + ext, "network.egress-deny", "JSON"} {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("err = %v; want it to contain %q", err, part)
				}
			}
		})
	}
}

// TestParseGroupLayerSettingsAcceptsNonCollidingSequence pins that a sequence
// of mappings without case-colliding siblings passes the group collision check.
func TestParseGroupLayerSettingsAcceptsNonCollidingSequence(t *testing.T) {
	if _, err := ParseGroupLayerSettings(
		"config.yaml",
		[]byte("entries:\n  - Name: a\n    value: b\n"),
	); err != nil {
		t.Fatalf("ParseGroupLayerSettings: %v", err)
	}
}

// TestRejectCaseCollidingKeysStringifiesNonStringKeys pins that sibling keys
// viper stringifies from a non-string mapping still collide after lowercasing.
func TestRejectCaseCollidingKeysStringifiesNonStringKeys(t *testing.T) {
	err := rejectCaseCollidingKeys("config.yaml", map[string]any{
		"network": map[any]any{1: "none", "1": "public"},
	})
	if err == nil {
		t.Fatal("rejectCaseCollidingKeys accepted stringified colliding keys")
	}
	for _, part := range []string{"config.yaml", "at network", `normalize to "1"`} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("err = %v; want it to contain %q", err, part)
		}
	}
}

// TestRejectCaseCollidingKeysNamesTheSortedPair pins that a collision error is
// deterministic across map iteration: the colliding keys are sorted by their
// original spelling before the message names the pair.
func TestRejectCaseCollidingKeysNamesTheSortedPair(t *testing.T) {
	const want = `parse group launcher config config.yaml: keys "BETA" and "beta" both normalize to "beta"`
	for call := range 100 {
		err := rejectCaseCollidingKeys("config.yaml", map[string]any{"beta": 1, "BETA": 2})
		if err == nil {
			t.Fatal("rejectCaseCollidingKeys accepted colliding keys")
		}
		if err.Error() != want {
			t.Fatalf("call %d: err = %q, want %q", call, err.Error(), want)
		}
	}
}

// TestSortedUniqueStringsSortsAndCompacts pins the helper's contract: an empty
// input yields nil, and a sorted unique result is returned regardless of input
// order.
func TestSortedUniqueStringsSortsAndCompacts(t *testing.T) {
	if got := sortedUniqueStrings([]string{}); got != nil {
		t.Errorf("sortedUniqueStrings(empty) = %#v, want nil", got)
	}
	want := []string{"a", "b"}
	if diff := cmp.Diff(want, sortedUniqueStrings([]string{"b", "a", "b"})); diff != "" {
		t.Errorf(
			"sortedUniqueStrings = %v, want %v (-want +got):\n%s",
			sortedUniqueStrings([]string{"b", "a", "b"}),
			want,
			diff,
		)
	}
}

// TestParseGroupLayerSettingsAcceptsNonCollidingKeys pins that a group file
// with distinct normalized keys parses like ParseLayerSettings.
func TestParseGroupLayerSettingsAcceptsNonCollidingKeys(t *testing.T) {
	settings, err := ParseGroupLayerSettings("config.yaml", []byte("Network:\n  Profile: public\n"))
	if err != nil {
		t.Fatalf("ParseGroupLayerSettings: %v", err)
	}
	want := LayerSettings{
		Values:    map[string]any{"network": map[string]any{"profile": "public"}},
		RawLeaves: []RawLeaf{{KeyPath: []string{"network", "profile"}, Value: "public"}},
	}
	if diff := cmp.Diff(want, settings); diff != "" {
		t.Errorf("settings = %#v, want %#v (-want +got):\n%s", settings, want, diff)
	}
}

// TestNewResolverStillClearsALowerLayerWithAnExplicitNull pins that the
// resolver's merge keeps clearing a lower layer's value when a higher layer
// sets the key to null.
func TestNewResolverStillClearsALowerLayerWithAnExplicitNull(t *testing.T) {
	groupDir, _ := withGroupLauncherConfig(t)
	cp := configpaths.Get()
	if err := os.MkdirAll(cp.UserConfigDir(), 0o750); err != nil {
		t.Fatal(err)
	}
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{KeyDocker: true})
	testutil.WriteFile(t, groupDir, "config.yaml", KeyDocker+": null\n")

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if r.Config().Docker {
		t.Error("Docker = true, want false after the group null override")
	}
}

func TestParseLayerSettingsReportsAnUnparsableFile(t *testing.T) {
	for ext, data := range map[string]string{".yaml": "memory: [unclosed\n", ".json5": "{memory: [}"} {
		if _, err := ParseLayerSettings("config"+ext, []byte(data)); err == nil {
			t.Errorf("%s: ParseLayerSettings accepted an unparsable file", ext)
		}
	}
}

// TestNewResolverReadsOnlyTheApprovedProjectConfig pins that the merged config
// takes the project layer only as approved.
func TestNewResolverReadsOnlyTheApprovedProjectConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	if err := os.MkdirAll(cp.ProjectConfigDir(), 0o750); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(cp.ProjectConfigDirAbs(), "config.yaml")
	t.Cleanup(projectguard.Install([]string{cp.ProjectConfigDirAbs()}, map[string]projectguard.Approval{
		path: projectguard.ApprovalOf([]byte("memory: 4G\n")),
	}))
	testutil.WritePath(t, path, "memory: 4G\nyes: true\n")
	if _, err := NewResolver(nil, cp, ""); !errors.Is(err, projectguard.ErrNotApproved) {
		t.Errorf("NewResolver = %v, want ErrNotApproved", err)
	}
}

// TestDecodeMergeConfigMapMatchesMergeConfig pins that the launcher read path's
// decoder change — viper's MergeConfig (yaml/v3 + strict JSON) to configdecode's
// DecodeFile (yaml/v4 + json5) applied through MergeConfigMap — resolves the same
// viper state. LayerSettings feeds the trust projection's approve-on-change diff,
// so AllSettings must match too. configdecode keeps exact JSON integers while
// the legacy strict JSON path yields float64, so numeric scalars compare by value.
func TestDecodeMergeConfigMapMatchesMergeConfig(t *testing.T) {
	fixtures := []struct{ file, content string }{
		{"config.yaml", "memory: 8G\ncpus: 2\nnetwork:\n  profile: public\n"},
		{"config.json", `{"memory":"8G","cpus":2,"network":{"profile":"public"}}`},
		{
			"config.jsonc",
			"{\n  // c\n  \"memory\": \"8G\",\n  \"cpus\": 2,\n  \"network\": {\"profile\": \"public\"}\n}\n",
		},
		{"config.json5", "{memory: '8G', cpus: 2, network: {profile: 'public'}}"},
	}
	for _, tc := range fixtures {
		t.Run(tc.file, func(t *testing.T) {
			dir := t.TempDir()
			testutil.WriteFile(t, dir, tc.file, tc.content)
			path := filepath.Join(dir, tc.file)

			legacy := legacyMergeConfig(t, tc.file, tc.content)

			modern := viper.New()
			values, err := configdecode.DecodeFile(path, "launcher config")
			if err != nil {
				t.Fatalf("DecodeFile: %v", err)
			}
			if err := modern.MergeConfigMap(values); err != nil {
				t.Fatalf("MergeConfigMap: %v", err)
			}

			for _, key := range []string{"memory", "cpus", "network.profile"} {
				if !reflect.DeepEqual(
					semanticConfigValue(legacy.Get(key)),
					semanticConfigValue(modern.Get(key)),
				) {
					t.Errorf("%s: legacy %v != modern %v", key, legacy.Get(key), modern.Get(key))
				}
				if legacy.InConfig(key) != modern.InConfig(key) {
					t.Errorf("%s InConfig: legacy %v != modern %v", key, legacy.InConfig(key), modern.InConfig(key))
				}
			}
			if !reflect.DeepEqual(
				semanticConfigValue(legacy.AllSettings()),
				semanticConfigValue(modern.AllSettings()),
			) {
				t.Errorf("AllSettings differ:\n legacy %#v\n modern %#v", legacy.AllSettings(), modern.AllSettings())
			}
		})
	}
}

// semanticConfigValue normalizes integer scalars to float64 so the legacy
// float64 JSON path and configdecode's exact integers compare equal without
// loosening the structural comparison.
func semanticConfigValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		normalized := make(map[string]any, len(typed))
		for key, child := range typed {
			normalized[key] = semanticConfigValue(child)
		}
		return normalized
	case []any:
		normalized := make([]any, len(typed))
		for index, child := range typed {
			normalized[index] = semanticConfigValue(child)
		}
		return normalized
	case int:
		return float64(typed)
	case int64:
		return float64(typed)
	case uint64:
		return float64(typed)
	default:
		return value
	}
}

// legacyMergeConfig reproduces the pre-change mergeDir: JSON5/JSONC are
// normalized to JSON with json5 + json.Marshal, then viper's MergeConfig parses
// with its own codec (strict JSON for .json, yaml/v3 for .yaml).
func legacyMergeConfig(t *testing.T, file, content string) *viper.Viper {
	t.Helper()
	configType := "json"
	data := []byte(content)
	if strings.HasSuffix(file, ".yaml") || strings.HasSuffix(file, ".yml") {
		configType = "yaml"
	}
	if strings.HasSuffix(file, ".jsonc") || strings.HasSuffix(file, ".json5") {
		var m map[string]any
		if err := json5.Unmarshal(data, &m); err != nil {
			t.Fatalf("legacy normalize: %v", err)
		}
		normalized, err := json.Marshal(m)
		if err != nil {
			t.Fatalf("legacy normalize: %v", err)
		}
		data = normalized
	}
	v := viper.New()
	v.SetConfigType(configType)
	if err := v.MergeConfig(bytes.NewReader(data)); err != nil {
		t.Fatalf("legacy MergeConfig: %v", err)
	}
	return v
}

// TestNewResolverWithAnApprovedConfigInTheWorkingDirectory pins Greptile's
// regression: the layers without a dir (env, flags) look for no config file, so
// an approved config file in the working directory never blocks startup.
func TestNewResolverWithAnApprovedConfigInTheWorkingDirectory(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cwd := t.TempDir()
	testutil.WritePath(t, filepath.Join(cwd, "config.yaml"), "memory: 8G\n")
	t.Cleanup(projectguard.Install(nil, map[string]projectguard.Approval{
		filepath.Join(cwd, "config.yaml"): projectguard.ApprovalOf([]byte("memory: 8G\n")),
	}))
	t.Chdir(cwd)
	if _, err := NewResolver(nil, configpaths.Get(), ""); err != nil {
		t.Errorf("NewResolver = %v, want startup to succeed", err)
	}
}

// TestNewResolverRefusesWhenTheApprovedProjectConfigIsGone pins that the merge
// does not fall back to the lower layers when the approved project config was
// removed or swapped for a link to nothing.
func TestNewResolverRefusesWhenTheApprovedProjectConfigIsGone(t *testing.T) {
	for name, remove := range map[string]func(path string) error{
		"deleted": os.Remove,
		"dangling link": func(path string) error {
			if err := os.Remove(path); err != nil {
				return err
			}
			return os.Symlink(path+".gone", path)
		},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			cp := configpaths.Get()
			path := filepath.Join(cp.ProjectConfigDirAbs(), "config.yaml")
			if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
				t.Fatal(err)
			}
			testutil.WritePath(t, path, "network:\n  profile: none\n")
			restore := projectguard.Install([]string{cp.ProjectConfigDirAbs()}, map[string]projectguard.Approval{
				path: projectguard.ApprovalOf([]byte("network:\n  profile: none\n")),
			})
			defer restore()
			if err := remove(path); err != nil {
				t.Fatal(err)
			}
			if _, err := NewResolver(nil, cp, ""); !errors.Is(err, projectguard.ErrNotApproved) {
				t.Errorf("NewResolver = %v, want ErrNotApproved", err)
			}
		})
	}
}

// TestMergeDirRefusesAGoneApprovedConfig pins the merge's own refusal: a
// project layer whose approved config file is gone is not merged as empty.
func TestMergeDirRefusesAGoneApprovedConfig(t *testing.T) {
	dir := t.TempDir()
	t.Cleanup(projectguard.Install([]string{dir}, map[string]projectguard.Approval{
		filepath.Join(dir, "config.yaml"): projectguard.ApprovalOf([]byte("network:\n  profile: none\n")),
	}))
	if _, _, err := mergeDirFile(viper.New(), dir); !errors.Is(err, projectguard.ErrNotApproved) {
		t.Errorf("mergeDir = %v, want ErrNotApproved", err)
	}
}

// invalidBoolFlagValue is a pflag.Value whose String is not a valid bool, so a
// changed flag carrying it exercises the parse-failure path.
type invalidBoolFlagValue struct{ raw string }

func (v *invalidBoolFlagValue) String() string   { return v.raw }
func (v *invalidBoolFlagValue) Set(string) error { return nil }
func (v *invalidBoolFlagValue) Type() string     { return "invalid-bool" }

func TestChangedFlagBool(t *testing.T) {
	if value, changed := changedFlagBool(nil, KeyDocker); value || changed {
		t.Errorf("changedFlagBool(nil) = (%v, %v), want (false, false)", value, changed)
	}

	absent := &cobra.Command{Use: "absent"}
	if value, changed := changedFlagBool(absent, KeyDocker); value || changed {
		t.Errorf("changedFlagBool(absent) = (%v, %v), want (false, false)", value, changed)
	}

	unchanged := &cobra.Command{Use: "unchanged"}
	unchanged.Flags().Bool(KeyDocker, true, "")
	if value, changed := changedFlagBool(unchanged, KeyDocker); value || changed {
		t.Errorf("changedFlagBool(unchanged) = (%v, %v), want (false, false)", value, changed)
	}

	changedTrue := &cobra.Command{Use: "true"}
	changedTrue.Flags().Bool(KeyDocker, false, "")
	if err := changedTrue.Flags().Set(KeyDocker, "true"); err != nil {
		t.Fatal(err)
	}
	if value, changed := changedFlagBool(changedTrue, KeyDocker); !value || !changed {
		t.Errorf("changedFlagBool(true) = (%v, %v), want (true, true)", value, changed)
	}

	changedFalse := &cobra.Command{Use: "false"}
	changedFalse.Flags().Bool(KeyDocker, true, "")
	if err := changedFalse.Flags().Set(KeyDocker, "false"); err != nil {
		t.Fatal(err)
	}
	if value, changed := changedFlagBool(changedFalse, KeyDocker); value || !changed {
		t.Errorf("changedFlagBool(false) = (%v, %v), want (false, true)", value, changed)
	}

	invalid := &cobra.Command{Use: "invalid"}
	invalid.Flags().Var(&invalidBoolFlagValue{raw: "not-a-bool"}, KeyDocker, "")
	if err := invalid.Flags().Set(KeyDocker, "set"); err != nil {
		t.Fatal(err)
	}
	if value, changed := changedFlagBool(invalid, KeyDocker); value || !changed {
		t.Errorf("changedFlagBool(invalid) = (%v, %v), want (false, true)", value, changed)
	}

	parent := &cobra.Command{Use: "parent"}
	parent.PersistentFlags().Bool(KeyDocker, false, "")
	if err := parent.PersistentFlags().Set(KeyDocker, "true"); err != nil {
		t.Fatal(err)
	}
	child := &cobra.Command{Use: "child"}
	parent.AddCommand(child)
	if value, changed := changedFlagBool(child, KeyDocker); !value || !changed {
		t.Errorf("changedFlagBool(inherited) = (%v, %v), want (true, true)", value, changed)
	}
}

func TestEnvBool(t *testing.T) {
	name := envVarName(EnvPrefix, KeyDocker)
	t.Run("unset", func(t *testing.T) {
		testutil.UnsetEnv(t, name)
		if value, present := envBool(KeyDocker); value || present {
			t.Errorf("envBool(unset) = (%v, %v), want (false, false)", value, present)
		}
	})
	t.Run("empty", func(t *testing.T) {
		t.Setenv(name, "")
		if value, present := envBool(KeyDocker); value || present {
			t.Errorf("envBool(empty) = (%v, %v), want (false, false)", value, present)
		}
	})
	for _, tc := range []struct {
		raw      string
		wantVal  bool
		wantSeen bool
	}{
		{raw: "true", wantVal: true, wantSeen: true},
		{raw: "false", wantVal: false, wantSeen: true},
		{raw: "not-a-bool", wantVal: false, wantSeen: true},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			t.Setenv(name, tc.raw)
			value, present := envBool(KeyDocker)
			if value != tc.wantVal || present != tc.wantSeen {
				t.Errorf("envBool(%q) = (%v, %v), want (%v, %v)", tc.raw, value, present, tc.wantVal, tc.wantSeen)
			}
		})
	}
}

func TestConfigFileBool(t *testing.T) {
	for _, tc := range []struct {
		name       string
		fileValues []map[string]any
		wantValue  bool
		wantSet    bool
	}{
		{name: "no layers", fileValues: nil, wantValue: false, wantSet: false},
		{name: "absent key", fileValues: []map[string]any{{"other": true}}, wantValue: false, wantSet: false},
		{
			name:       "nil layer skipped before a later layer with the key",
			fileValues: []map[string]any{nil, {KeyDocker: true}},
			wantValue:  true,
			wantSet:    true,
		},
		{name: "key true", fileValues: []map[string]any{{KeyDocker: true}}, wantValue: true, wantSet: true},
		{name: "key false", fileValues: []map[string]any{{KeyDocker: false}}, wantValue: false, wantSet: true},
		{
			name:       "later layer wins",
			fileValues: []map[string]any{{KeyDocker: false}, {KeyDocker: true}},
			wantValue:  true,
			wantSet:    true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value, present := configFileBool(tc.fileValues, KeyDocker)
			if value != tc.wantValue || present != tc.wantSet {
				t.Errorf("configFileBool(%+v) = (%v, %v), want (%v, %v)",
					tc.fileValues, value, present, tc.wantValue, tc.wantSet)
			}
		})
	}
}

func TestSnapshotValueNormalisesNestedMapAnyAny(t *testing.T) {
	input := map[string]any{
		"Top": map[any]any{
			"InnerKey": []any{
				map[any]any{"Deep": 1},
				map[string]any{"Other": 2},
				"plain",
			},
			7: "seven",
		},
	}
	got := layerSnapshot(input)
	want := map[string]any{
		"top": map[string]any{
			"innerkey": []any{
				map[string]any{"deep": 1},
				map[string]any{"other": 2},
				"plain",
			},
			"7": "seven",
		},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("layerSnapshot(%#v) = %#v, want %#v (-want +got):\n%s", input, got, want, diff)
	}
}
