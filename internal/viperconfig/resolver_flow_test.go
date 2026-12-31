package viperconfig

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/spf13/cobra"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/notify"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/testutil"
	"github.com/inoio/agents-sandbox/internal/upgrade"
)

// TestNewResolverMergesEveryFileLayer proves every file layer is merged and
// they compose in precedence order. Each layer sets a key only it sets (so all
// three values prove all three were read) plus a shared log-level key (so the
// highest layer wins). The env and flag layers are not file layers; they reach
// viper through binding, not mergeDirFile.
func TestNewResolverMergesEveryFileLayer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteYAML(
		t,
		cp.UserConfigDir(),
		"config.yaml",
		map[string]any{"memory": "1G", "log-level": "verbose"},
	)
	testutil.WriteYAML(
		t,
		cp.UserSlugConfigDir("widget-bbb"),
		"config.yaml",
		map[string]any{"cpus": 3, "log-level": "warning"},
	)
	testutil.WriteYAML(
		t,
		cp.ProjectConfigDir(),
		"config.yaml",
		map[string]any{"tmp-size": "4G", "log-level": "error"},
	)

	r, err := NewResolver(nil, configpaths.Get(), "widget-bbb")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if r.cfg.Memory != "1G" {
		t.Errorf("Memory = %q, want 1G (the generic user layer must be merged)", r.cfg.Memory)
	}
	if r.cfg.CPUs != 3 {
		t.Errorf("CPUs = %d, want 3 (the per-slug layer must be merged)", r.cfg.CPUs)
	}
	if r.cfg.TmpSize != "4G" {
		t.Errorf("TmpSize = %q, want 4G (the project layer must be merged)", r.cfg.TmpSize)
	}
	if r.cfg.LogLevel != "error" {
		t.Errorf("LogLevel = %q, want error (the project layer must win)", r.cfg.LogLevel)
	}
}

// TestConfigAllowPlaceholderForFromFile pins that the config-file-only
// secrets.common.allow-placeholder-for key reaches Config.
func TestConfigAllowPlaceholderForFromFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{
		"secrets": map[string]any{
			"common": map[string]any{
				"allow-placeholder-for": []string{"model.example"},
			},
		},
	})

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	want := []string{"model.example"}
	if diff := cmp.Diff(want, r.cfg.Secrets.Common.AllowPlaceholderFor); diff != "" {
		t.Errorf(
			"Secrets.Common.AllowPlaceholderFor = %v, want %v (-want +got):\n%s",
			r.cfg.Secrets.Common.AllowPlaceholderFor,
			want,
			diff,
		)
	}
}

// provision-host-config is derived like every other key: its env var must be
// honored, and false must survive the on-by-default setting.
func TestResolverProvisionHostConfigEnv(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_PROVISION_HOST_CONFIG", "false")

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if r.ProvisionHostConfig() {
		t.Error("ProvisionHostConfig = true, want AGENTS_SANDBOX_PROVISION_HOST_CONFIG=false to disable it")
	}
}

// TestNewResolverReportsABrokenConfigLayer pins that a config layer that cannot
// be read, parsed or decoded, at any level (user, per-slug, project), stops the
// resolution with a message naming the failing step and the cause wrapped, and
// that an invalid value is refused.
func TestNewResolverReportsABrokenConfigLayer(t *testing.T) {
	cases := []struct {
		name     string
		dir      func(cp configpaths.ConfigPaths) string
		file     string
		content  string
		slug     string
		wantText string
	}{
		{
			name:     "malformed per-slug yaml",
			dir:      perSlugDir,
			file:     "config.yaml",
			content:  "cpus: 2\n  memory: [\n",
			slug:     "slug",
			wantText: "contains invalid YAML (line 2)",
		},
		{
			name:     "malformed project yaml",
			dir:      projectDir,
			file:     "config.yaml",
			content:  "cpus: 2\n  memory: [\n",
			wantText: "contains invalid YAML (line 2)",
		},
		{
			name:     "malformed json5",
			dir:      userDir,
			file:     "config.json5",
			content:  `{"cpus": }`,
			wantText: "parse launcher config",
		},
		{
			name:     "malformed json",
			dir:      userDir,
			file:     "config.json",
			content:  `{"cpus": }`,
			wantText: "parse launcher config",
		},
		{
			name:     "list-valued memory",
			dir:      userDir,
			file:     "config.yaml",
			content:  "memory: [1, 2]\n",
			wantText: "memory",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			testutil.WriteFile(t, tc.dir(configpaths.Get()), tc.file, tc.content)

			_, err := NewResolver(nil, configpaths.Get(), tc.slug)
			if err == nil || !strings.Contains(err.Error(), tc.wantText) || errors.Unwrap(err) == nil {
				t.Fatalf("error = %v, want %q wrapping its cause", err, tc.wantText)
			}
		})
	}
}

// TestNewResolverRejectsANonFiniteNumber pins the one substantive behavior
// change from removing the json5 normalize step: a NaN under a known numeric
// key is still rejected, now at value validation rather than the removed
// json.Marshal.
func TestNewResolverRejectsANonFiniteNumber(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteFile(t, configpaths.Get().UserConfigDir(), "config.json5", `{"cpus": NaN}`)

	_, err := NewResolver(nil, configpaths.Get(), "")
	if err == nil || !strings.Contains(err.Error(), "cpus must be between 0 and 255") {
		t.Fatalf("error = %v, want the cpus range rejection", err)
	}
}

// TestNewResolverDecodesANonFiniteMemory pins the non-finite policy for a
// string-valued key: json5 accepts `memory: NaN`, the resolver does not reject
// it, and the value decodes to "NaN" — which ParseMemory later treats like any
// other unparseable memory string.
func TestNewResolverDecodesANonFiniteMemory(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteFile(t, configpaths.Get().UserConfigDir(), "config.json5", `{"memory": NaN}`)

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if r.cfg.Memory != "NaN" {
		t.Errorf("Memory = %q, want the decoded NaN text", r.cfg.Memory)
	}
}

// TestNewResolverReportsAnUnreadableConfig pins that a config path that cannot
// be read (here a directory) names the read failure and keeps the path error.
func TestNewResolverReportsAnUnreadableConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if err := os.MkdirAll(filepath.Join(configpaths.Get().UserConfigDir(), "config.yaml"), 0o755); err != nil {
		t.Fatalf("mkdir config.yaml: %v", err)
	}

	_, err := NewResolver(nil, configpaths.Get(), "")
	if _, ok := errors.AsType[*os.PathError](err); !ok || !strings.Contains(err.Error(), "read launcher config") {
		t.Fatalf("error = %v, want the read failure wrapping the path error", err)
	}
}

// TestNewResolverRefusesAZeroAutoStopTimeout pins that an auto-stop timeout of
// zero is rejected rather than read as "never stop".
func TestNewResolverRefusesAZeroAutoStopTimeout(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{"auto-stop-timeout": 0})

	_, err := NewResolver(nil, configpaths.Get(), "")
	if err == nil || !strings.Contains(err.Error(), "auto-stop-timeout must be > 0, got 0s") {
		t.Fatalf("error = %v, want the zero auto-stop timeout refused", err)
	}
}

func userDir(cp configpaths.ConfigPaths) string    { return cp.UserConfigDir() }
func perSlugDir(cp configpaths.ConfigPaths) string { return cp.UserSlugConfigDir("slug") }
func projectDir(cp configpaths.ConfigPaths) string { return cp.ProjectConfigDir() }

// A positive prune age passes validatePruneAges without error.
func TestNewResolverValidPruneAge(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{"auto-prune-age": "7d"})

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if r.AutoPruneAge() != 7*24*time.Hour {
		t.Errorf("AutoPruneAge = %v, want 7d", r.AutoPruneAge())
	}
}

// Config.DockerSource reports the layer the resolved docker value came from, so
// the run and build paths can rank their flags against it.
func TestConfigDockerSource(t *testing.T) {
	tests := []struct {
		name      string
		env       [][2]string
		configYML string
		flag      string
		want      DockerSource
	}{
		{name: "nothing set", want: DockerSourceNone},
		{
			name:      "canonical config key",
			configYML: "docker: false\n",
			want:      DockerSourceDockerConfig,
		},
		{
			name: "canonical env",
			env:  [][2]string{{"AGENTS_SANDBOX_DOCKER", "true"}},
			want: DockerSourceDockerEnv,
		},
		{
			name: "canonical flag",
			flag: KeyDocker,
			want: DockerSourceDockerFlag,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			isolateLauncherEnv(t)
			for _, kv := range tt.env {
				t.Setenv(kv[0], kv[1])
			}
			if tt.configYML != "" {
				testutil.WriteFile(t, configpaths.Get().UserConfigDir(), "config.yaml", tt.configYML)
			}
			var cmd *cobra.Command
			if tt.flag != "" {
				cmd = &cobra.Command{Use: "root"}
				cmd.Flags().Bool(tt.flag, false, "")
				if err := cmd.Flags().Set(tt.flag, "true"); err != nil {
					t.Fatalf("set %s: %v", tt.flag, err)
				}
			}

			r, err := NewResolver(cmd, configpaths.Get(), "")
			if err != nil {
				t.Fatalf("NewResolver: %v", err)
			}
			if got := r.Config().DockerSource(); got != tt.want {
				t.Errorf("Config().DockerSource() = %d, want %d", got, tt.want)
			}
		})
	}
}

// A command with no canonical --docker flag registered is not a docker source,
// so the resolution falls through to the config layers.
func TestConfigDockerSourceWithoutDockerFlag(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	isolateLauncherEnv(t)
	root := &cobra.Command{Use: "root"}

	r, err := NewResolver(root, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if got := r.Config().DockerSource(); got != DockerSourceNone {
		t.Errorf("Config().DockerSource() = %d, want none", got)
	}
}

// Config.ComposeSource reports the layer the resolved docker-compose value came
// from, mirroring Config.DockerSource.
func TestConfigComposeSource(t *testing.T) {
	tests := []struct {
		name      string
		env       [][2]string
		configYML string
		flag      string
		want      ComposeSource
	}{
		{name: "nothing set", want: ComposeSourceNone},
		{
			name:      "canonical config key",
			configYML: "docker-compose: false\n",
			want:      ComposeSourceConfig,
		},
		{
			name: "canonical env",
			env:  [][2]string{{"AGENTS_SANDBOX_DOCKER_COMPOSE", "true"}},
			want: ComposeSourceEnv,
		},
		{
			name: "canonical flag",
			flag: KeyDockerCompose,
			want: ComposeSourceFlag,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			isolateLauncherEnv(t)
			for _, kv := range tt.env {
				t.Setenv(kv[0], kv[1])
			}
			if tt.configYML != "" {
				testutil.WriteFile(t, configpaths.Get().UserConfigDir(), "config.yaml", tt.configYML)
			}
			var cmd *cobra.Command
			if tt.flag != "" {
				cmd = &cobra.Command{Use: "root"}
				cmd.Flags().Bool(tt.flag, false, "")
				if err := cmd.Flags().Set(tt.flag, "true"); err != nil {
					t.Fatalf("set %s: %v", tt.flag, err)
				}
			}

			r, err := NewResolver(cmd, configpaths.Get(), "")
			if err != nil {
				t.Fatalf("NewResolver: %v", err)
			}
			if got := r.Config().ComposeSource(); got != tt.want {
				t.Errorf("Config().ComposeSource() = %d, want %d", got, tt.want)
			}
		})
	}
}

// Config.DockerSources snapshots every explicit layer's value, not only the
// winning one, so later diagnostics can name the overridden sources. The config
// layer carries the merged config-file value, unaffected by env or flag layers.
func TestConfigDockerSourcesSnapshot(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	isolateLauncherEnv(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{"docker": false})
	t.Setenv("AGENTS_SANDBOX_DOCKER", "true")
	cmd := &cobra.Command{Use: "root"}
	cmd.Flags().Bool(KeyDocker, false, "")
	if err := cmd.Flags().Set(KeyDocker, "true"); err != nil {
		t.Fatalf("set %s: %v", KeyDocker, err)
	}

	r, err := NewResolver(cmd, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	want := []DockerSourceValue{
		{Source: DockerSourceDockerFlag, Value: true},
		{Source: DockerSourceDockerEnv, Value: true},
		{Source: DockerSourceDockerConfig, Value: false},
	}
	if got := r.Config().DockerSources(); !slices.Equal(got, want) {
		t.Errorf("Config().DockerSources() = %+v, want %+v", got, want)
	}
	if got := r.Config().DockerSource(); got != DockerSourceDockerFlag {
		t.Errorf("Config().DockerSource() = %d, want flag", got)
	}
	if !r.Config().DockerExplicit() {
		t.Error("Config().DockerExplicit() = false, want true")
	}
}

// Config.ComposeSources snapshots every explicit docker-compose layer's value in
// precedence order.
func TestConfigComposeSourcesSnapshot(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	isolateLauncherEnv(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{"docker-compose": true})
	t.Setenv("AGENTS_SANDBOX_DOCKER_COMPOSE", "false")
	cmd := &cobra.Command{Use: "root"}
	cmd.Flags().Bool(KeyDockerCompose, false, "")
	if err := cmd.Flags().Set(KeyDockerCompose, "true"); err != nil {
		t.Fatalf("set %s: %v", KeyDockerCompose, err)
	}

	r, err := NewResolver(cmd, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	want := []ComposeSourceValue{
		{Source: ComposeSourceFlag, Value: true},
		{Source: ComposeSourceEnv, Value: false},
		{Source: ComposeSourceConfig, Value: true},
	}
	if got := r.Config().ComposeSources(); !slices.Equal(got, want) {
		t.Errorf("Config().ComposeSources() = %+v, want %+v", got, want)
	}
	if got := r.Config().ComposeSource(); got != ComposeSourceFlag {
		t.Errorf("Config().ComposeSource() = %d, want flag", got)
	}
	if !r.Config().ComposeExplicit() {
		t.Error("Config().ComposeExplicit() = false, want true")
	}
	if !r.Config().DockerCompose {
		t.Error("Config().DockerCompose = false, want true from the winning flag")
	}
}

// The docker-compose config key works with no env or flag, and an explicit
// false is still an explicit source.
func TestConfigComposeKeyFromFile(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value bool
	}{
		{name: "true", value: true},
		{name: "false", value: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			isolateLauncherEnv(t)
			testutil.WriteYAML(
				t,
				configpaths.Get().UserConfigDir(),
				"config.yaml",
				map[string]any{KeyDockerCompose: tc.value},
			)

			r, err := NewResolver(nil, configpaths.Get(), "")
			if err != nil {
				t.Fatalf("NewResolver: %v", err)
			}
			cfg := r.Config()
			if cfg.DockerCompose != tc.value {
				t.Errorf("DockerCompose = %v, want %v", cfg.DockerCompose, tc.value)
			}
			if !cfg.ComposeExplicit() || cfg.ComposeSource() != ComposeSourceConfig {
				t.Errorf(
					"compose explicit/source = %v/%d, want true/config",
					cfg.ComposeExplicit(),
					cfg.ComposeSource(),
				)
			}
		})
	}
}

// Config files merge into one config-layer value: the higher-precedence file's
// value is what the snapshot records.
func TestConfigDockerComposeMergedConfigFileSnapshot(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	isolateLauncherEnv(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{"docker-compose": false})
	testutil.WriteYAML(t, cp.ProjectConfigDir(), "config.yaml", map[string]any{"docker-compose": true})

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	want := []ComposeSourceValue{{Source: ComposeSourceConfig, Value: true}}
	if got := r.Config().ComposeSources(); !slices.Equal(got, want) {
		t.Errorf("Config().ComposeSources() = %+v, want %+v", got, want)
	}
	if !r.Config().DockerCompose {
		t.Error("Config().DockerCompose = false, want true from the merged project config")
	}
}

// A higher-precedence config layer's explicit null clears a lower layer's
// value: the resolved capability stays off and the config layer records no
// explicit source, so a Dockerfile signal can still enable it.
func TestConfigNullOverrideClearsDockerAndComposeSources(t *testing.T) {
	tests := []struct {
		name   string
		key    string
		assert func(*testing.T, *Config)
	}{
		{
			name: "docker",
			key:  KeyDocker,
			assert: func(t *testing.T, cfg *Config) {
				t.Helper()
				if cfg.Docker {
					t.Error("Docker = true, want false after the project null override")
				}
				if cfg.DockerExplicit() || len(cfg.DockerSources()) != 0 {
					t.Errorf(
						"Docker explicit/sources = %v/%+v, want false/none after the project null override",
						cfg.DockerExplicit(),
						cfg.DockerSources(),
					)
				}
			},
		},
		{
			name: "docker-compose",
			key:  KeyDockerCompose,
			assert: func(t *testing.T, cfg *Config) {
				t.Helper()
				if cfg.DockerCompose {
					t.Error("DockerCompose = true, want false after the project null override")
				}
				if cfg.ComposeExplicit() || len(cfg.ComposeSources()) != 0 {
					t.Errorf(
						"Compose explicit/sources = %v/%+v, want false/none after the project null override",
						cfg.ComposeExplicit(),
						cfg.ComposeSources(),
					)
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			isolateLauncherEnv(t)
			cp := configpaths.Get()
			testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{tc.key: true})
			testutil.WriteFile(t, cp.ProjectConfigDir(), "config.yaml", tc.key+": null\n")

			r, err := NewResolver(nil, configpaths.Get(), "")
			if err != nil {
				t.Fatalf("NewResolver: %v", err)
			}
			tc.assert(t, r.Config())
		})
	}
}

func TestResolverAgentsSandboxEnvPrefix(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{"cpus": 2})
	t.Setenv("AGENTS_SANDBOX_CPUS", "6")

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if r.cfg.CPUs != 6 {
		t.Errorf("CPUs = %d; want 6 (AGENTS_SANDBOX_ env overrides config)", r.cfg.CPUs)
	}
}

// TestResolverRejectsRemovedEnvPrefix pins that the removed
// OPENCODE_SANDBOX_ prefix fails the resolution with a migration error naming
// the canonical AGENTS_SANDBOX_ replacement, rather than being ignored.
func TestResolverRejectsRemovedEnvPrefix(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("OPENCODE_SANDBOX_CPUS", "4")

	_, err := NewResolver(nil, configpaths.Get(), "")
	if err == nil {
		t.Fatal("NewResolver must reject the removed OPENCODE_SANDBOX_ prefix")
	}
	for _, want := range []string{"OPENCODE_SANDBOX_CPUS", "AGENTS_SANDBOX_CPUS"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

// TestResolverRejectsRemovedDindEnvVar pins that AGENTS_SANDBOX_DIND fails the
// resolution with a migration error naming AGENTS_SANDBOX_DOCKER.
func TestResolverRejectsRemovedDindEnvVar(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_DIND", "true")

	_, err := NewResolver(nil, configpaths.Get(), "")
	if err == nil {
		t.Fatal("NewResolver must reject AGENTS_SANDBOX_DIND")
	}
	for _, want := range []string{"AGENTS_SANDBOX_DIND", "AGENTS_SANDBOX_DOCKER"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

// TestResolverRejectsEveryRemovedEnvVar pins that the migration error names
// every offending variable, not only the first one found.
func TestResolverRejectsEveryRemovedEnvVar(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("OPENCODE_SANDBOX_CPUS", "4")
	t.Setenv("OPENCODE_SANDBOX_MEMORY", "8G")
	t.Setenv("OPENCODE_SANDBOX_DIND", "true")
	t.Setenv("AGENTS_SANDBOX_DIND", "true")

	_, err := NewResolver(nil, configpaths.Get(), "")
	if err == nil {
		t.Fatal("NewResolver must reject every removed environment variable")
	}
	for _, want := range []string{
		"OPENCODE_SANDBOX_CPUS", "AGENTS_SANDBOX_CPUS",
		"OPENCODE_SANDBOX_MEMORY", "AGENTS_SANDBOX_MEMORY",
		"OPENCODE_SANDBOX_DIND", "AGENTS_SANDBOX_DIND", "AGENTS_SANDBOX_DOCKER",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

// TestResolverCanonicalCPUsEnvStillResolves is the control beside the removed
// prefix: the canonical AGENTS_SANDBOX_ variable keeps working.
func TestResolverCanonicalCPUsEnvStillResolves(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_CPUS", "4")

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if r.cfg.CPUs != 4 {
		t.Errorf("CPUs = %d; want 4 from AGENTS_SANDBOX_CPUS", r.cfg.CPUs)
	}
}

// TestResolverAllowsRemovedEnvOnlyOnAnnotatedCommands pins the containment
// exception: only a command carrying AnnotationAllowsRemovedEnv may resolve with
// a removed launcher env var present; an unannotated command, or one whose
// annotation is not "true", still fails fast.
func TestResolverAllowsRemovedEnvOnlyOnAnnotatedCommands(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("OPENCODE_SANDBOX_CPUS", "4")
	t.Setenv("AGENTS_SANDBOX_DIND", "true")

	for _, tc := range []struct {
		name    string
		cmd     *cobra.Command
		wantErr bool
	}{
		{
			name:    "unannotated command fails",
			cmd:     &cobra.Command{Use: "run"},
			wantErr: true,
		},
		{
			name: "annotated command resolves",
			cmd: &cobra.Command{
				Use:         "stop",
				Annotations: map[string]string{AnnotationAllowsRemovedEnv: "true"},
			},
		},
		{
			name: "annotation that is not true does not exempt",
			cmd: &cobra.Command{
				Use:         "stop",
				Annotations: map[string]string{AnnotationAllowsRemovedEnv: "false"},
			},
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewResolver(tc.cmd, configpaths.Get(), "")
			if tc.wantErr {
				if err == nil {
					t.Fatal("NewResolver must reject a removed env var")
				}
				for _, want := range []string{"OPENCODE_SANDBOX_CPUS", "AGENTS_SANDBOX_DIND"} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error %q does not mention %q", err, want)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("NewResolver: %v", err)
			}
		})
	}
}

// TestResolverContainmentRequiresExplicitAgentForRemovedAgentSelector pins that a
// containment command does not silently use the default agent when the removed
// OPENCODE_SANDBOX_AGENT selected another VM: it refuses unless a canonical env
// selector or an explicit --agent flag is present.
func TestResolverContainmentRequiresExplicitAgentForRemovedAgentSelector(t *testing.T) {
	annotatedStopCmd := func() *cobra.Command {
		return &cobra.Command{
			Use:         "stop",
			Annotations: map[string]string{AnnotationAllowsRemovedEnv: "true"},
		}
	}

	t.Run("removed agent without an explicit selector fails", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		t.Setenv(envVarName(EnvPrefix, keyAgent), "")
		t.Setenv(removedAgentEnvVar, "codex")

		_, err := NewResolver(annotatedStopCmd(), configpaths.Get(), "")
		if err == nil {
			t.Fatal("NewResolver must reject the removed agent selector without an explicit selector")
		}
		for _, want := range []string{"OPENCODE_SANDBOX_AGENT", `--agent "codex"`} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not mention %q", err, want)
			}
		}
	})

	t.Run("canonical agent selector wins", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		t.Setenv(envVarName(EnvPrefix, keyAgent), "pi")
		t.Setenv(removedAgentEnvVar, "codex")

		r, err := NewResolver(annotatedStopCmd(), configpaths.Get(), "")
		if err != nil {
			t.Fatalf("NewResolver: %v", err)
		}
		if got := r.Agent(); got != "pi" {
			t.Errorf("Agent() = %q, want the canonical pi selector", got)
		}
	})

	t.Run("explicit agent flag wins", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		t.Setenv(envVarName(EnvPrefix, keyAgent), "")
		t.Setenv(removedAgentEnvVar, "codex")

		cmd := annotatedStopCmd()
		cmd.Flags().String(keyAgent, "opencode2", "")
		if err := cmd.Flags().Set(keyAgent, "codex"); err != nil {
			t.Fatalf("set --agent: %v", err)
		}
		r, err := NewResolver(cmd, configpaths.Get(), "")
		if err != nil {
			t.Fatalf("NewResolver: %v", err)
		}
		if got := r.Agent(); got != "codex" {
			t.Errorf("Agent() = %q, want the explicit codex selector", got)
		}
	})

	t.Run("empty explicit agent flag does not exempt", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		t.Setenv(envVarName(EnvPrefix, keyAgent), "")
		t.Setenv(removedAgentEnvVar, "codex")

		cmd := annotatedStopCmd()
		cmd.Flags().String(keyAgent, "opencode2", "")
		if err := cmd.Flags().Set(keyAgent, ""); err != nil {
			t.Fatalf("set --agent: %v", err)
		}
		if _, err := NewResolver(cmd, configpaths.Get(), ""); err == nil {
			t.Fatal("an empty --agent must not satisfy the containment guard")
		}
	})

	t.Run("empty explicit agent flag does not defer to the canonical selector", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		t.Setenv(envVarName(EnvPrefix, keyAgent), "pi")
		t.Setenv(removedAgentEnvVar, "codex")

		cmd := annotatedStopCmd()
		cmd.Flags().String(keyAgent, "opencode2", "")
		if err := cmd.Flags().Set(keyAgent, ""); err != nil {
			t.Fatalf("set --agent: %v", err)
		}
		if _, err := NewResolver(cmd, configpaths.Get(), ""); err == nil {
			t.Fatal("an empty --agent must not fall through to the canonical selector")
		}
	})

	t.Run("empty removed agent selector is ignored", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		t.Setenv(envVarName(EnvPrefix, keyAgent), "")
		t.Setenv(removedAgentEnvVar, "")

		if _, err := NewResolver(annotatedStopCmd(), configpaths.Get(), ""); err != nil {
			t.Fatalf("NewResolver: %v", err)
		}
	})
}

// TestResolverRejectsRemovedDindConfigKey pins that a launcher config file
// still containing the removed dind key is rejected, naming docker. A null value
// counts too: the key is present even though viper cannot see a value.
func TestResolverRejectsRemovedDindConfigKey(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content string
	}{
		{name: "true value", content: "dind: true\n"},
		{name: "null value", content: "dind:\n"},
		{name: "explicit null", content: "dind: null\n"},
		{name: "empty map", content: "dind: {}\n"},
		{name: "nested map", content: "dind:\n  enabled: true\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			testutil.WriteFile(t, configpaths.Get().UserConfigDir(), "config.yaml", tc.content)

			_, err := NewResolver(nil, configpaths.Get(), "")
			if err == nil {
				t.Fatal("NewResolver must reject the removed dind config key")
			}
			for _, want := range []string{"dind", "docker"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not mention %q", err, want)
				}
			}
		})
	}
}

// TestResolverAllowsRemovedDindKeyOnAnnotatedCommand pins the containment
// exception for the removed config key: an annotated stop/kill command resolves
// even when a config file still sets dind, so the VM stays stoppable.
func TestResolverAllowsRemovedDindKeyOnAnnotatedCommand(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteFile(t, configpaths.Get().UserConfigDir(), "config.yaml", "dind:\n  enabled: true\n")
	cmd := &cobra.Command{
		Use:         "stop",
		Annotations: map[string]string{AnnotationAllowsRemovedEnv: "true"},
	}

	if _, err := NewResolver(cmd, configpaths.Get(), ""); err != nil {
		t.Fatalf("NewResolver on an annotated command must tolerate the removed dind key: %v", err)
	}
}

// TestResolverAcceptsDockerConfigKey is the control beside the removed dind
// key: docker remains a valid config key.
func TestResolverAcceptsDockerConfigKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{"docker": true})

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if !r.Config().Docker {
		t.Error("Config().Docker = false, want true from the docker config key")
	}
}

func TestResolverDottedKeyUsesAgentsEnvPrefix(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_NETWORK_PROFILE", "private")

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if diff := cmp.Diff(
		[]network.Profile{network.ProfilePrivate},
		r.cfg.Network.Profiles,
		cmpopts.EquateEmpty(),
	); diff != "" {
		t.Errorf("Network.Profiles = %v; want [private] (-want +got):\n%s", r.cfg.Network.Profiles, diff)
	}
}

// Host-config provisioning defaults to off with no configuration at all.
func TestResolverProvisionHostConfigDefaultsOff(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if r.ProvisionHostConfig() {
		t.Error("ProvisionHostConfig() = true, want the default false")
	}
}

// A .jsonc file is parsed as JSON5, so a comment does not break it.
func TestNewResolverJSONCWithComment(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.UserConfigDir(), "config.jsonc", "{\n\t// a comment\n\t\"cpus\": 2\n}")

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if r.cfg.CPUs != 2 {
		t.Errorf("CPUs = %d, want 2 from the commented jsonc file", r.cfg.CPUs)
	}
}

// A "7d" interval is only understood by ParseHumanDuration, so the upgrade
// validator must fall back to it.
func TestResolverUpgradeIntervalHumanDuration(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_UPGRADE_INTERVAL", "7d")

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if got := r.UpgradeInterval(); got != 7*24*time.Hour {
		t.Errorf("UpgradeInterval() = %v, want 7d", got)
	}
}

// An interval exactly at the minimum is accepted.
func TestResolverUpgradeIntervalAtMinimum(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_UPGRADE_INTERVAL", upgrade.MinInterval.String())

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if got := r.UpgradeInterval(); got != upgrade.MinInterval {
		t.Errorf("UpgradeInterval() = %v, want the minimum %v", got, upgrade.MinInterval)
	}
}

// A valid first prune age must not stop the loop before the second, invalid
// one is checked.
func TestResolverPruneAgesChecksEveryKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
		"auto-prune-age":   "1h",
		"manual-prune-age": "-1h",
	})

	if _, err := NewResolver(nil, configpaths.Get(), ""); err == nil {
		t.Fatal("expected error for the invalid second prune age")
	}
}

func TestResolverMounts(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{
		"mounts": map[string]any{
			"/home/dev/.m2": "~/.m2",
			"/home/dev/ref": map[string]any{"source": "/opt/company/reference", "readonly": true},
		},
	})

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if len(r.cfg.Mounts) != 2 {
		t.Fatalf("Mounts = %+v", r.cfg.Mounts)
	}
	if got := r.cfg.Mounts["/home/dev/.m2"]; got.Source != "~/.m2" || got.Readonly {
		t.Errorf("Mounts = %+v", r.cfg.Mounts)
	}
	if got := r.cfg.Mounts["/home/dev/ref"]; got.Source != "/opt/company/reference" || !got.Readonly {
		t.Errorf("Mounts = %+v", r.cfg.Mounts)
	}
}

func TestResolverMountsMergeByTarget(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{
		"mounts": map[string]any{
			"/home/dev/.m2":    "~/.m2",
			"/home/dev/shared": "/host/shared",
		},
	})
	testutil.WriteYAML(t, cp.ProjectConfigDir(), "config.yaml", map[string]any{
		"mounts": map[string]any{
			"/home/dev/.m2": map[string]any{"source": "/project/.m2", "readonly": true},
		},
	})

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if len(r.cfg.Mounts) != 2 {
		t.Fatalf("Mounts = %+v", r.cfg.Mounts)
	}
	if got := r.cfg.Mounts["/home/dev/.m2"]; got.Source != "/project/.m2" || !got.Readonly {
		t.Errorf("project override = %+v", got)
	}
	if got := r.cfg.Mounts["/home/dev/shared"]; got.Source != "/host/shared" {
		t.Errorf("user mount = %+v", got)
	}
}

// TestResolverMountsRecordDeclaringConfigFile pins that each effective mount
// carries the config file whose layer supplied it, with later layers winning.
func TestResolverMountsRecordDeclaringConfigFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{
		"mounts": map[string]any{
			"/home/dev/.m2":    "~/.m2",
			"/home/dev/shared": "/host/shared",
		},
	})
	testutil.WriteYAML(t, cp.ProjectConfigDir(), "config.yaml", map[string]any{
		"mounts": map[string]any{
			"/home/dev/.m2": "/project/.m2",
		},
	})

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	userFile := filepath.Join(cp.UserConfigDir(), "config.yaml")
	projectFile := filepath.Join(cp.ProjectConfigDir(), "config.yaml")
	want := map[string]string{
		"/home/dev/.m2":    projectFile,
		"/home/dev/shared": userFile,
	}
	got := make(map[string]string, len(r.cfg.Mounts))
	for target, mount := range r.cfg.Mounts {
		got[target] = mount.ConfigFile
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("mount declaring config files (-want +got):\n%s", diff)
	}
}

func TestResolverRejectsInvalidMountEntry(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{
		"mounts": map[string]any{
			"/home/dev/.m2": map[string]any{"readonly": "yes"},
		},
	})

	_, err := NewResolver(nil, configpaths.Get(), "")
	if err == nil {
		t.Fatal("expected invalid mount entry to fail")
	}
	for _, want := range []string{"decode launcher config", "/home/dev/.m2", "expected type 'bool'"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("error %q does not wrap its cause", err)
	}
}

func TestResolverEnvPrecedenceOverConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{"cpus": 2})
	t.Setenv("AGENTS_SANDBOX_CPUS", "6")

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if r.cfg.CPUs != 6 {
		t.Errorf("CPUs = %d; want 6 (env overrides config)", r.cfg.CPUs)
	}
}

func TestResolverConfigNoFlag(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{"cpus": 3})

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if r.cfg.CPUs != 3 {
		t.Errorf("CPUs = %d; want 3", r.cfg.CPUs)
	}
}

func TestResolverConfigSyntaxErrorIsFriendly(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.UserConfigDir(), "config.yaml", "cpus: 2\n  memory: [\n")

	_, err := NewResolver(nil, configpaths.Get(), "")
	if err == nil {
		t.Fatal("expected error for malformed config.yaml")
	}
	for _, want := range []string{"config.yaml", "invalid YAML", "line 2"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

func TestResolverEnvKeyReplacement(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_AUTO_STOP_ON_ACTIVE_SESSIONS", "true")

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if !r.cfg.AutoStopOnActiveSessions {
		t.Error("expected AutoStopOnActiveSessions true from env")
	}
}

func TestResolverEnvInvalidCPUs(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_CPUS", "300")

	if _, err := NewResolver(nil, configpaths.Get(), ""); err == nil {
		t.Fatal("expected error for cpus=300 from env")
	}
}

// Flag-over-env-over-config precedence via a real cobra command.
func TestResolverFlagOverridesEnv(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{"cpus": 2})
	t.Setenv("AGENTS_SANDBOX_CPUS", "4")

	root := &cobra.Command{Use: "root"}
	root.PersistentFlags().Uint8("cpus", 0, "")
	if err := root.ParseFlags([]string{"--cpus", "6"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}

	r, err := NewResolver(root, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if r.cfg.CPUs != 6 {
		t.Errorf("CPUs = %d; want 6 (explicit flag overrides env/config)", r.cfg.CPUs)
	}
}

// An unspecified flag with a default must NOT override env/config.
func TestResolverUnspecifiedFlagDefaultDoesNotOverride(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{"memory": "8G"})

	root := &cobra.Command{Use: "root"}
	root.PersistentFlags().String("memory", "4G", "") // default 4G, not changed
	r, err := NewResolver(root, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if r.cfg.Memory != "8G" {
		t.Errorf("Memory = %q; want 8G (config beats unspecified flag default)", r.cfg.Memory)
	}
}

// With no env/config, an unspecified flag's default is the resolution.
func TestResolverFlagDefaultUsedWhenNothingElse(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	root := &cobra.Command{Use: "root"}
	root.PersistentFlags().String("memory", "4G", "")
	r, err := NewResolver(root, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if r.cfg.Memory != "4G" {
		t.Errorf("Memory = %q; want 4G (flag default)", r.cfg.Memory)
	}
}

// rebuild is not a config-backed key; a config file setting it is ignored.
func TestResolverIgnoresRebuildKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{"rebuild": true, "cpus": 2})

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if r.cfg.CPUs != 2 {
		t.Errorf("CPUs = %d; want 2", r.cfg.CPUs)
	}
	// There is no Rebuild getter; the field is dropped silently.
}

func TestResolverProjectOverridesUser(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{
		"cpus":   2,
		"memory": "4G",
		"yes":    true,
	})
	testutil.WriteYAML(t, cp.ProjectConfigDir(), "config.yaml", map[string]any{
		"memory": "8G",
		"yes":    false,
	})

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if r.cfg.CPUs != 2 {
		t.Errorf("CPUs = %d; want 2 from user config", r.cfg.CPUs)
	}
	if r.cfg.Memory != "8G" {
		t.Errorf("Memory = %q; want 8G from project override", r.cfg.Memory)
	}
	if r.Yes() {
		t.Error("expected yes=false from project override")
	}
}

func TestResolverInvalidPruneAgeFromFile(t *testing.T) {
	for _, tc := range []struct {
		key       string
		value     string
		errSuffix string
	}{
		{key: "auto-prune-age", value: "-1d", errSuffix: "auto-prune-age must be > 0"},
		{key: "manual-prune-age", value: "-10h", errSuffix: "manual-prune-age must be > 0"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			cp := configpaths.Get()
			testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{tc.key: tc.value})

			_, err := NewResolver(nil, configpaths.Get(), "")
			if err == nil {
				t.Fatalf("expected error for %s=%s", tc.key, tc.value)
			}
			if !strings.Contains(err.Error(), tc.errSuffix) {
				t.Errorf("error %q does not contain %q", err.Error(), tc.errSuffix)
			}
		})
	}
}

func TestResolverInvalidAutoStopRetriesFromFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{
		"auto-stop-max-session-retries": -1,
	})

	_, err := NewResolver(nil, configpaths.Get(), "")
	if err == nil {
		t.Fatal("expected error for negative auto-stop-max-session-retries")
	}
	if !strings.Contains(err.Error(), "auto-stop-max-session-retries") {
		t.Errorf("error %q does not mention auto-stop-max-session-retries", err.Error())
	}
}

func TestResolverJSON5Config(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.UserConfigDir(), "config.json5", `{
		// a comment
		"cpus": 2,
		"memory": "512M",
		"yes": true
	}`)

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if r.cfg.CPUs != 2 || r.cfg.Memory != "512M" || !r.Yes() {
		t.Errorf("unexpected config: cpus=%d memory=%q yes=%v", r.cfg.CPUs, r.cfg.Memory, r.Yes())
	}
}

func TestResolverJSONCConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.UserConfigDir(), "config.jsonc", `{
		// a comment
		"cpus": 3,
		"memory": "256M",
		"yes": true
	}`)

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if r.cfg.CPUs != 3 || r.cfg.Memory != "256M" || !r.Yes() {
		t.Errorf("unexpected config: cpus=%d memory=%q yes=%v", r.cfg.CPUs, r.cfg.Memory, r.Yes())
	}
}

func TestResolverDiskSizeConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{"disk-size": "24G"})

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if r.cfg.DiskSize != "24G" {
		t.Errorf("DiskSize = %q; want 24G", r.cfg.DiskSize)
	}
}

func TestResolverWorkspaceQuotaConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{"workspace-quota": "32G"})

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if r.cfg.WorkspaceQuota != "32G" {
		t.Errorf("WorkspaceQuota = %q; want 32G", r.cfg.WorkspaceQuota)
	}
}

func TestResolverWorkspaceQuotaEnv(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_WORKSPACE_QUOTA", "48G")

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if r.cfg.WorkspaceQuota != "48G" {
		t.Errorf("WorkspaceQuota = %q; want 48G from env", r.cfg.WorkspaceQuota)
	}
}

func TestResolverAutoStopKeysDefaultZero(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}

	if r.cfg.AutoStopOnActiveSessions {
		t.Error("expected AutoStopOnActiveSessions false by default")
	}
	if r.cfg.AutoStopMaxSessionRetries != 0 {
		t.Errorf("expected AutoStopMaxSessionRetries 0 by default, got %d", r.cfg.AutoStopMaxSessionRetries)
	}
	if r.cfg.AutoStopOnActiveSessionsSet() || r.cfg.AutoStopMaxSessionRetriesSet() {
		t.Error("absent auto-stop keys must not report presence")
	}
}

func TestResolverAutoStopKeyPresence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		config map[string]any
		env    map[string]string
	}{
		{
			name: "config explicit false and zero",
			config: map[string]any{
				"auto-stop-on-active-sessions":  false,
				"auto-stop-max-session-retries": 0,
			},
		},
		{
			name: "env false and zero",
			env: map[string]string{
				"AGENTS_SANDBOX_AUTO_STOP_ON_ACTIVE_SESSIONS":  "false",
				"AGENTS_SANDBOX_AUTO_STOP_MAX_SESSION_RETRIES": "0",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateLauncherEnv(t)
			configpathstest.WithMockConfigPaths(t)
			for name, value := range tc.env {
				t.Setenv(name, value)
			}
			if tc.config != nil {
				testutil.WriteYAML(
					t,
					configpaths.Get().UserConfigDir(),
					"config.yaml",
					tc.config,
				)
			}
			r, err := NewResolver(nil, configpaths.Get(), "")
			if err != nil {
				t.Fatalf("NewResolver: %v", err)
			}
			if !r.cfg.AutoStopOnActiveSessionsSet() {
				t.Error("AutoStopOnActiveSessionsSet = false, want true")
			}
			if !r.cfg.AutoStopMaxSessionRetriesSet() {
				t.Error("AutoStopMaxSessionRetriesSet = false, want true")
			}
		})
	}
}

// TestResolverIdleTimeoutUnsetFromConfig pins that the config layer does not
// substitute a default idle timeout: with nothing configured, AutoStopTimeout
// stays zero and the VM layer applies options.DefaultVMIdleTimeout.
func TestResolverIdleTimeoutUnsetFromConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if r.cfg.AutoStopTimeout != 0 {
		t.Errorf("AutoStopTimeout = %v; want 0 (default lives in the VM options layer)", r.cfg.AutoStopTimeout)
	}
}

func TestResolverAgentEnvVar(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_AGENT", "pi")
	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if r.Agent() != "pi" {
		t.Errorf("Agent = %q; want pi from env", r.Agent())
	}
}

func TestNetworkProfileEnvVar(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_NETWORK_PROFILE", "none")
	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if got := r.cfg.Network.Effective(); !slices.Equal(got.Profiles, []network.Profile{network.ProfileNone}) {
		t.Fatalf("Network().Profiles = %v, want [none]", got.Profiles)
	}
}

func TestNetworkDefaultPublic(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	wantNetworkProfiles(t, r.cfg.Network, network.ProfilePublic)
}

func TestNetworkInvalidProfileRejected(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_NETWORK_PROFILE", "bogus")
	if _, err := NewResolver(nil, configpaths.Get(), ""); err == nil {
		t.Fatal("expected error for invalid network profile")
	}
}

func TestNetworkInterceptTLSKeyAndEnv(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_NETWORK_INTERCEPT_TLS", "on")
	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatal(err)
	}
	if r.cfg.Network.InterceptTLS != network.InterceptOn {
		t.Fatalf("intercept-tls not decoded, got %q", r.cfg.Network.InterceptTLS)
	}
}

func TestNetworkInterceptTLSRejectsBogus(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_NETWORK_INTERCEPT_TLS", "sometimes")
	if _, err := NewResolver(nil, configpaths.Get(), ""); err == nil {
		t.Fatal("want error for an unknown intercept-tls value")
	}
}

func TestNetworkDisableStrictEnv(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_NETWORK_DISABLE_STRICT", "true")
	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatal(err)
	}
	if !r.cfg.Network.DisableStrict {
		t.Fatal("disable-strict not decoded")
	}
}

// TestNetworkObserveSkipUpstreamVerifyEnv pins that the
// network.observe.skip-upstream-verify key decodes through its env var into
// Policy.Observe, and that it defaults to false (the observation proxy verifies
// the upstream).
func TestNetworkObserveSkipUpstreamVerifyEnv(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatal(err)
	}
	if r.cfg.Network.Observe.SkipUpstreamVerify {
		t.Fatal("skip-upstream-verify defaulted to true, want false")
	}

	t.Setenv("AGENTS_SANDBOX_NETWORK_OBSERVE_SKIP_UPSTREAM_VERIFY", "true")
	r, err = NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatal(err)
	}
	if !r.cfg.Network.Observe.SkipUpstreamVerify {
		t.Fatal("skip-upstream-verify not decoded")
	}
}

// TestNetworkProxyFromEnv pins that the network.proxy.* derived keys decode
// through their AGENTS_SANDBOX_NETWORK_PROXY_* env vars into Policy.Proxy.
func TestNetworkProxyFromEnv(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_NETWORK_PROXY_PROTOCOL", "socks5")
	t.Setenv("AGENTS_SANDBOX_NETWORK_PROXY_ADDRESS", "10.0.0.1:1080")
	t.Setenv("AGENTS_SANDBOX_NETWORK_PROXY_USERNAME", "u")
	t.Setenv("AGENTS_SANDBOX_NETWORK_PROXY_PASSWORD_ENV", "PROXY_PW")

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	want := network.Proxy{
		Protocol:    network.ProxySOCKS5,
		Address:     "10.0.0.1:1080",
		Username:    "u",
		PasswordEnv: "PROXY_PW",
	}
	if r.cfg.Network.Proxy != want {
		t.Fatalf("Network.Proxy = %+v, want %+v", r.cfg.Network.Proxy, want)
	}
}

// TestNetworkProxyFromConfigFile pins that the nested network.proxy config-file
// block decodes into Policy.Proxy.
func TestNetworkProxyFromConfigFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
		"network": map[string]any{
			"proxy": map[string]any{
				"protocol":     "http-connect",
				"address":      "proxy.example.com:3128",
				"username":     "u",
				"password-env": "PROXY_PW",
			},
		},
	})

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	want := network.Proxy{
		Protocol: network.ProxyHTTPConnect, Address: "proxy.example.com:3128", Username: "u", PasswordEnv: "PROXY_PW",
	}
	if r.cfg.Network.Proxy != want {
		t.Fatalf("Network.Proxy = %+v, want %+v", r.cfg.Network.Proxy, want)
	}
}

// TestNetworkObserveFromConfigFile pins that the nested network.observe
// config-file block decodes into Policy.Observe, the form the docs present.
func TestNetworkObserveFromConfigFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
		"network": map[string]any{
			"observe": map[string]any{
				"skip-upstream-verify": true,
			},
		},
	})

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if !r.cfg.Network.Observe.SkipUpstreamVerify {
		t.Fatal("network.observe.skip-upstream-verify not decoded from the config file")
	}
}

// TestProxySOCKS4WithPasswordEnvFailsFast pins that a SOCKS4 configuration
// supplying credentials fails at config-load with the exact namespaced message:
// the wrapper contributes `launcher config network.proxy:`, the inner error is
// bare, so the prefix never doubles. The SDK carries no credential support for
// SOCKS4.
func TestProxySOCKS4WithPasswordEnvFailsFast(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_NETWORK_PROXY_PROTOCOL", "socks4")
	t.Setenv("AGENTS_SANDBOX_NETWORK_PROXY_ADDRESS", "10.0.0.1:1080")
	t.Setenv("AGENTS_SANDBOX_NETWORK_PROXY_USERNAME", "u")
	t.Setenv("AGENTS_SANDBOX_NETWORK_PROXY_PASSWORD_ENV", "PROXY_PW")

	_, err := NewResolver(nil, configpaths.Get(), "")
	if err == nil {
		t.Fatal("NewResolver must fail fast on a socks4 proxy with credentials")
	}
	want := "launcher config network.proxy: protocol socks4 carries no credentials; " +
		"remove username/password-env or use socks5 or http-connect"
	if err.Error() != want {
		t.Fatalf("NewResolver error = %q, want %q", err, want)
	}
}

// TestProxyConfigLoadErrorMessages pins the full config-load messages for a
// malformed network.proxy block: the wrapper namespaces once and the inner
// error is bare, so neither doubles the `network.proxy:` prefix.
func TestProxyConfigLoadErrorMessages(t *testing.T) {
	for _, tc := range []struct {
		name     string
		protocol string
		username string
		password string
		want     string
	}{
		{
			name:     "lone username",
			protocol: "socks5",
			username: "u",
			want:     "launcher config network.proxy: username and password-env must be set together",
		},
		{
			name:     "unknown protocol",
			protocol: "ftp",
			want:     `launcher config network.proxy: unknown proxy protocol "ftp" (want http-connect, socks5, or socks4)`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			t.Setenv("AGENTS_SANDBOX_NETWORK_PROXY_PROTOCOL", tc.protocol)
			t.Setenv("AGENTS_SANDBOX_NETWORK_PROXY_ADDRESS", "10.0.0.1:1080")
			t.Setenv("AGENTS_SANDBOX_NETWORK_PROXY_USERNAME", tc.username)
			t.Setenv("AGENTS_SANDBOX_NETWORK_PROXY_PASSWORD_ENV", tc.password)

			_, err := NewResolver(nil, configpaths.Get(), "")
			if err == nil {
				t.Fatalf("NewResolver = nil error, want %q", tc.want)
			}
			if err.Error() != tc.want {
				t.Fatalf("NewResolver error = %q, want %q", err, tc.want)
			}
			// The config-load wrapper must preserve the network validator's
			// cause (a `%w` wrap, not `%v`).
			if errors.Unwrap(err) == nil {
				t.Fatalf("NewResolver error = %v, want the network validator cause wrapped", err)
			}
		})
	}
}

func TestNetworkTLSBypassFromConfigFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
		"network": map[string]any{
			"tls-bypass": []string{"bypass.example", "*.internal.example"},
		},
	})

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	want := []string{"bypass.example", "*.internal.example"}
	if diff := cmp.Diff(want, r.cfg.Network.TLSBypass); diff != "" {
		t.Fatalf("Network.TLSBypass = %v, want %v (-want +got):\n%s", r.cfg.Network.TLSBypass, want, diff)
	}
}

func TestNetworkTLSBypassRejectsEmptyEntry(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
		"network": map[string]any{
			"tls-bypass": []string{"bypass.example", ""},
		},
	})

	_, err := NewResolver(nil, configpaths.Get(), "")
	if err == nil || !strings.Contains(err.Error(), keyNetworkTLSBypass) {
		t.Fatalf("error = %v, want an empty tls-bypass entry refused at load", err)
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("error %q does not wrap its cause", err)
	}
}

func TestNetworkDNSServersEnvVar(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_NETWORK_DNS_SERVERS", "1.1.1.1,8.8.8.8")

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	got := r.cfg.Network.Effective()
	wantNetworkProfiles(t, got, network.ProfilePublic)
	if len(got.DNSServers) != 2 || got.DNSServers[0] != "1.1.1.1" || got.DNSServers[1] != "8.8.8.8" {
		t.Fatalf("Network().DNSServers = %v, want [1.1.1.1 8.8.8.8]", got.DNSServers)
	}
}

func TestNetworkDNSServersFromConfigFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
		"network": map[string]any{
			"profile":     "none",
			"dns-servers": []string{"1.1.1.1", "8.8.8.8:5353"},
		},
	})

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	got := r.cfg.Network.Effective()
	wantNetworkProfiles(t, got, network.ProfileNone)
	if len(got.DNSServers) != 2 || got.DNSServers[0] != "1.1.1.1" || got.DNSServers[1] != "8.8.8.8:5353" {
		t.Fatalf("Network().DNSServers = %v, want [1.1.1.1 8.8.8.8:5353]", got.DNSServers)
	}
}

func TestNetworkDNSServersScalarConfigFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
		"network": map[string]any{"dns-servers": "1.1.1.1,8.8.8.8"},
	})

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	got := r.cfg.Network.Effective().DNSServers
	if len(got) != 2 || got[0] != "1.1.1.1" || got[1] != "8.8.8.8" {
		t.Fatalf("Network().DNSServers = %v, want [1.1.1.1 8.8.8.8]", got)
	}
}

func TestNetworkProfilesListFromConfigFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
		"network": map[string]any{
			"profile": []string{"public", "host"},
		},
	})

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	wantNetworkProfiles(t, r.cfg.Network, network.ProfilePublic, network.ProfileHost)
}

func TestNetworkProfilesCommaEnvVar(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_NETWORK_PROFILE", "public,host")

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	wantNetworkProfiles(t, r.cfg.Network, network.ProfilePublic, network.ProfileHost)
}

func TestNetworkProfilesSpacedCommaEnvVar(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_NETWORK_PROFILE", "public, host")

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	wantNetworkProfiles(t, r.cfg.Network, network.ProfilePublic, network.ProfileHost)
}

func TestNetworkProfilesSpacedScalarConfigFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
		"network": map[string]any{"profile": "public, host"},
	})

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	wantNetworkProfiles(t, r.cfg.Network, network.ProfilePublic, network.ProfileHost)
}

func TestNetworkProfilesSpacedListConfigFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
		"network": map[string]any{"profile": []string{"public", " host"}},
	})

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	wantNetworkProfiles(t, r.cfg.Network, network.ProfilePublic, network.ProfileHost)
}

func TestNetworkProfilesNoneCombinedRejected(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
		"network": map[string]any{
			"profile": []string{"none", "public"},
		},
	})
	if _, err := NewResolver(nil, configpaths.Get(), ""); err == nil {
		t.Fatal("expected error for none combined with another profile")
	}
}

func TestNetworkProfileInvalidTypeRejected(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
		"network": map[string]any{"profile": 42},
	})
	_, err := NewResolver(nil, configpaths.Get(), "")
	if err == nil {
		t.Fatal("expected error for a non-string network.profile")
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("error %q does not wrap its cause", err)
	}
}

func TestNetworkInvalidDNSServersRejected(t *testing.T) {
	cases := []struct {
		name string
		raw  any
	}{
		{name: "garbage from env", raw: "1.1.1.1,not a dns server"},
		{name: "host without port", raw: "1.1.1.1:"},
		{name: "empty entry from config", raw: []any{"1.1.1.1", ""}},
		{name: "non-string entry", raw: []any{42}},
		{name: "scalar number", raw: 42},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			if s, ok := tc.raw.(string); ok {
				t.Setenv("AGENTS_SANDBOX_NETWORK_DNS_SERVERS", s)
			} else {
				testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
					"network": map[string]any{"dns-servers": tc.raw},
				})
			}
			if _, err := NewResolver(nil, configpaths.Get(), ""); err == nil {
				t.Fatal("expected error for invalid network.dns-servers")
			}
		})
	}
}

func TestPortsInvalidRejected(t *testing.T) {
	cases := []struct {
		name string
		raw  any
	}{
		{name: "garbage from env", raw: "3000,not a port"},
		{name: "port out of range", raw: "70000"},
		{name: "too many parts", raw: "8080:3000:5"},
		{name: "empty entry from config", raw: []any{"3000", ""}},
		{name: "non-string entry", raw: []any{42}},
		{name: "scalar number", raw: 42},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			if s, ok := tc.raw.(string); ok {
				t.Setenv("AGENTS_SANDBOX_PORTS", s)
			} else {
				testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
					"ports": tc.raw,
				})
			}
			_, err := NewResolver(nil, configpaths.Get(), "")
			if err == nil || !strings.Contains(err.Error(), "launcher config ports") || errors.Unwrap(err) == nil {
				t.Fatalf("error = %v, want the invalid ports refused with the cause wrapped", err)
			}
		})
	}
}

func TestPortsValidConfigAccepted(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
		"ports": []string{"3000", "8080:5173"},
	})
	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	want := []string{"3000", "8080:5173"}
	if len(r.cfg.Ports) != len(want) {
		t.Fatalf("Ports = %v, want %v", r.cfg.Ports, want)
	}
	for i := range want {
		if r.cfg.Ports[i] != want[i] {
			t.Errorf("Ports[%d] = %q, want %q", i, r.cfg.Ports[i], want[i])
		}
	}
}

func TestPortsPublishFlagOverridesInvalidConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
		"ports": "not a port",
	})
	r, err := NewResolver(portsTestCmd(t, []string{"3000"}), configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if diff := cmp.Diff([]string{"3000"}, r.cfg.Ports, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("Ports = %v, want [3000] from the --port flag (-want +got):\n%s", r.cfg.Ports, diff)
	}
}

func TestPortsInvalidPublishFlagRejected(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if _, err := NewResolver(portsTestCmd(t, []string{"not a port"}), configpaths.Get(), ""); err == nil {
		t.Fatal("expected error for an invalid --port flag value")
	}
}

func TestPortsUnspecifiedPublishFlagKeepsConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
		"ports": []string{"3000", "8080:5173"},
	})
	r, err := NewResolver(portsTestCmd(t, nil), configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	want := []string{"3000", "8080:5173"}
	if diff := cmp.Diff(want, r.cfg.Ports); diff != "" {
		t.Errorf(
			"Ports = %v, want %v (the config values, untouched by the bound flag default) (-want +got):\n%s",
			r.cfg.Ports,
			want,
			diff,
		)
	}
}

// TestPortsUnsetPublishFlagAddsNoPorts pins that an unset --port flag without
// any configured ports resolves to none: its StringSlice default must not leak
// in as a port.
func TestPortsUnsetPublishFlagAddsNoPorts(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	r, err := NewResolver(portsTestCmd(t, nil), configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if len(r.cfg.Ports) != 0 {
		t.Errorf("Ports = %q, want none for an unset --port flag", r.cfg.Ports)
	}
}

func TestPublishedPortsExampleLoads(t *testing.T) {
	// The example published in docs/configuration/networking.md under
	// "## Published ports": the bare port must stay quoted, because an
	// unquoted 3000 reaches validation as a YAML int and is rejected (see the
	// "non-string entry" case above).
	const example = `ports:
  - "3000"        # guest 3000 -> host 3000
  - 8080:3000     # guest 3000 -> host 8080
`
	configpathstest.WithMockConfigPaths(t)
	path := filepath.Join(configpaths.Get().UserConfigDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(example), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver(%q): %v", example, err)
	}
	want := []string{"3000", "8080:3000"}
	if diff := cmp.Diff(want, r.cfg.Ports); diff != "" {
		t.Errorf("Ports = %v, want %v (-want +got):\n%s", r.cfg.Ports, want, diff)
	}
}

func TestDockerFromConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if err := os.MkdirAll(configpaths.Get().ProjectConfigDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(configpaths.Get().ProjectConfigDir(), "config.yaml"),
		[]byte("docker: true\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	r, err := NewResolver(nil, configpaths.Get(), "some-slug")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if !r.Config().Docker {
		t.Error("Config().Docker = false, want true from config")
	}
}

// TestDockerExplicitFromEnv verifies AGENTS_SANDBOX_DOCKER marks docker as
// explicitly set.
func TestDockerExplicitFromEnv(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_DOCKER", "true")
	r, err := NewResolver(nil, configpaths.Get(), "some-slug")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if !r.Config().Docker {
		t.Error("Config().Docker = false, want true from AGENTS_SANDBOX_DOCKER")
	}
}

// TestDockerExplicitFromFlag verifies the --docker flag marks docker as
// explicitly set.
func TestDockerExplicitFromFlag(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	root := &cobra.Command{Use: "root"}
	root.PersistentFlags().Bool(KeyDocker, false, "")
	if err := root.ParseFlags([]string{"--" + KeyDocker}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	r, err := NewResolver(root, configpaths.Get(), "some-slug")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if !r.Config().Docker {
		t.Error("Config().Docker = false, want true from --docker")
	}
}

func TestDockerExplicit(t *testing.T) {
	t.Run("canonical config key", func(t *testing.T) {
		writeUserConfig(t, map[string]any{"docker": false})
		r, err := NewResolver(nil, configpaths.Get(), "")
		if err != nil {
			t.Fatalf("NewResolver: %v", err)
		}
		if !r.Config().DockerExplicit() {
			t.Error("docker key present must be explicit")
		}
		if r.Config().Docker {
			t.Error("docker key false must resolve off")
		}
	})
	t.Run("nothing set", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		r, err := NewResolver(nil, configpaths.Get(), "")
		if err != nil {
			t.Fatalf("NewResolver: %v", err)
		}
		if r.Config().DockerExplicit() {
			t.Error("no docker source must not be explicit")
		}
	})
}

func TestPerSlugConfigPrecedence(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()

	// generic user: cpus=2; per-slug user: cpus=3; project: cpus=4
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{"cpus": 2})
	if err := os.MkdirAll(filepath.Join(cp.UserConfigDir(), "myslug"), 0o755); err != nil {
		t.Fatalf("mkdir per-slug: %v", err)
	}
	testutil.WriteYAML(t, filepath.Join(cp.UserConfigDir(), "myslug"), "config.yaml", map[string]any{"cpus": 3})
	testutil.WriteYAML(t, cp.ProjectConfigDir(), "config.yaml", map[string]any{"cpus": 4})

	r, err := NewResolver(nil, configpaths.Get(), "myslug")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if r.cfg.CPUs != 4 {
		t.Fatalf("CPUs = %d; want 4 (project overrides per-slug user)", r.cfg.CPUs)
	}

	// Remove the project file; per-slug user must now win over generic user.
	os.Remove(filepath.Join(cp.ProjectConfigDir(), "config.yaml"))
	r2, err := NewResolver(nil, configpaths.Get(), "myslug")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if r2.cfg.CPUs != 3 {
		t.Fatalf("CPUs = %d; want 3 (per-slug user overrides generic user)", r2.cfg.CPUs)
	}
}

func TestResolverUpgradeEnvVars(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_UPGRADE_MODE", "notify")
	t.Setenv("AGENTS_SANDBOX_UPGRADE_INTERVAL", "2h")
	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if r.UpgradeMode() != upgrade.ModeNotify {
		t.Fatalf("UpgradeMode = %q, want notify", r.UpgradeMode())
	}
	if r.UpgradeInterval() != 2*time.Hour {
		t.Fatalf("UpgradeInterval = %v, want 2h", r.UpgradeInterval())
	}
}

func TestResolverRejectsInvalidUpgradeMode(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_UPGRADE_MODE", "bogus")
	if _, err := NewResolver(nil, configpaths.Get(), ""); err == nil {
		t.Fatal("expected error for invalid update mode")
	}
}

func TestResolverUpgradeChannelEnvVar(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_UPGRADE_CHANNEL", "canary")
	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if got := r.UpgradeChannel(); got != upgrade.ChannelCanary {
		t.Fatalf("UpgradeChannel = %q, want canary from AGENTS_SANDBOX_UPGRADE_CHANNEL", got)
	}
}

func TestResolverRejectsInvalidUpgradeChannel(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_UPGRADE_CHANNEL", "bogus")
	if _, err := NewResolver(nil, configpaths.Get(), ""); err == nil {
		t.Fatal("expected error for invalid upgrade channel")
	}
}

func TestResolverRejectsTooSmallInterval(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_UPGRADE_INTERVAL", "1m")
	if _, err := NewResolver(nil, configpaths.Get(), ""); err == nil {
		t.Fatal("expected error for update interval below minimum")
	}
}

func TestResolverNotifyFromConfigFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
		"notify": map[string]any{
			"desktop":  true,
			"audio":    "bell",
			"on-input": false,
		},
	})
	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	cfg := resolverNotify(r)
	if !cfg.Desktop || cfg.Audio != notify.AudioBell {
		t.Errorf("channels = desktop:%v audio:%q, want desktop true audio bell", cfg.Desktop, cfg.Audio)
	}
	if cfg.OnInput || !cfg.OnDone || !cfg.OnError {
		t.Errorf("triggers = %+v, want on-input off, on-done/on-error defaulted true", cfg)
	}
}

func TestResolverNotifyRejectsInvalidAudio(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
		"notify": map[string]any{"audio": "loud"},
	})
	if _, err := NewResolver(nil, configpaths.Get(), ""); err == nil {
		t.Fatal("expected error for invalid notify.audio mode")
	}
}

// Each per-trigger notify key is read independently and defaults to true.
func TestResolverNotifyTriggersFromConfigFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
		"notify": map[string]any{
			"desktop":  true,
			"on-input": false,
			"on-done":  false,
			"on-error": false,
		},
	})
	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	cfg := resolverNotify(r)
	if !cfg.Desktop {
		t.Errorf("desktop = false, want true")
	}
	if cfg.OnInput || cfg.OnDone || cfg.OnError {
		t.Errorf("triggers = input:%v done:%v error:%v, want all false", cfg.OnInput, cfg.OnDone, cfg.OnError)
	}
}

// The notify.* dotted keys are bound explicitly (they are not derived from the
// Config struct because Notify is decoded outside viper), so their documented
// AGENTS_SANDBOX_NOTIFY_* env vars resolve without AutomaticEnv.
func TestResolverNotifyDottedEnvVars(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_NOTIFY_DESKTOP", "true")
	t.Setenv("AGENTS_SANDBOX_NOTIFY_AUDIO", "bell")
	t.Setenv("AGENTS_SANDBOX_NOTIFY_ON_INPUT", "false")
	t.Setenv("AGENTS_SANDBOX_NOTIFY_ON_DONE", "false")
	t.Setenv("AGENTS_SANDBOX_NOTIFY_ON_ERROR", "false")

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	cfg := resolverNotify(r)
	if !cfg.Desktop {
		t.Error("Desktop = false, want true from AGENTS_SANDBOX_NOTIFY_DESKTOP")
	}
	if cfg.Audio != notify.AudioBell {
		t.Errorf("Audio = %q, want bell from AGENTS_SANDBOX_NOTIFY_AUDIO", cfg.Audio)
	}
	if cfg.OnInput || cfg.OnDone || cfg.OnError {
		t.Errorf("triggers = input:%v done:%v error:%v, want all false from env", cfg.OnInput, cfg.OnDone, cfg.OnError)
	}
}

// A valid Go-style duration (parsed directly by GetDuration) passes
// validatePruneAges via the d > 0 fast path.
func TestResolverPruneAgeValidGoDuration(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
		"auto-prune-age": "1h",
	})
	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if r.AutoPruneAge() != time.Hour {
		t.Errorf("AutoPruneAge = %v, want 1h", r.AutoPruneAge())
	}
}

func TestResolverHome(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteYAML(t, cp.UserConfigDir(), "config.yaml", map[string]any{
		"home": map[string]any{".gitconfig": ""},
	})
	testutil.WriteYAML(t, cp.ProjectConfigDir(), "config.yaml", map[string]any{
		"home": map[string]any{".config/tool/cfg.toml": "./tool/cfg.toml"},
	})

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	layers, has := r.Home()
	if !has {
		t.Fatal("expected has=true")
	}
	if len(layers) != 2 {
		t.Fatalf("expected 2 layers, got %d", len(layers))
	}
	if _, ok := layers[0].Manifest[".gitconfig"]; !ok {
		t.Errorf("expected user .gitconfig in layer 0, got %v", layers[0].Manifest)
	}
	if _, ok := layers[1].Manifest[".config/tool/cfg.toml"]; !ok {
		t.Errorf("expected project cfg.toml in layer 1, got %v", layers[1].Manifest)
	}
}

func TestResolverHomeNoConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	layers, has := r.Home()
	if has {
		t.Error("expected has=false when no home key configured")
	}
	for i, l := range layers {
		if len(l.Manifest) != 0 {
			t.Errorf("expected empty manifest in layer %d, got %v", i, l.Manifest)
		}
	}
}

func TestResolverHomeRejectsInvalidHomeValue(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
		"home": 5,
	})
	_, err := NewResolver(nil, configpaths.Get(), "")
	if err == nil {
		t.Fatal("expected error for invalid home value")
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("error %q does not wrap its cause", err)
	}
}

// wantNetworkProfiles asserts the effective network policy's profile set.
func wantNetworkProfiles(t *testing.T, policy network.Policy, want ...network.Profile) {
	t.Helper()
	if got := policy.Effective().Profiles; !slices.Equal(got, want) {
		t.Fatalf("network profiles = %v, want %v", got, want)
	}
}

func portsTestCmd(t *testing.T, publishValues []string) *cobra.Command {
	t.Helper()
	root := &cobra.Command{Use: "root"}
	root.Flags().StringSliceP("port", "p", nil, "")
	args := []string{}
	for _, v := range publishValues {
		args = append(args, "--port", v)
	}
	if err := root.ParseFlags(args); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	return root
}

func writeUserConfig(t *testing.T, values map[string]any) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", values)
}

// TestNewResolverRecordsConfigSlug proves NewResolver records the effective
// config slug on the resolved Config, so later stages can rebuild the per-slug
// config scope from it.
func TestNewResolverRecordsConfigSlug(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	r, err := NewResolver(nil, configpaths.Get(), "widget-bbb")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if got := r.Config().ConfigSlug; got != "widget-bbb" {
		t.Errorf("ConfigSlug = %q, want %q", got, "widget-bbb")
	}
}
