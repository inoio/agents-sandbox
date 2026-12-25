package runoptions

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/notify"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/ports"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// wantNetworkProfiles asserts the effective network policy's profile set.
func wantNetworkProfiles(t *testing.T, policy network.Policy, want ...network.Profile) {
	t.Helper()
	if got := policy.Effective().Profiles; !slices.Equal(got, want) {
		t.Fatalf("network profiles = %v, want %v", got, want)
	}
}

// registerRunFlags registers the flags Build reads directly (via the
// exported consts) plus the config-backed flags, mirroring production defaults.
// --notify gets NoOptDefVal="on" so a bare --notify means "on".
func registerRunFlags(cmd *cobra.Command) {
	cmd.Flags().String(FlagWorktree, "", "worktree")
	cmd.Flags().Bool(FlagRebuild, false, "rebuild")
	cmd.Flags().Bool(FlagNoRebuild, false, "no-rebuild")
	cmd.Flags().String(FlagAgentVersion, "", "agent-version")
	cmd.Flags().Bool(FlagDryRun, false, "dry-run")
	cmd.Flags().Bool(FlagDryRunVM, false, "dry-run-vm")
	cmd.Flags().Bool(FlagServeOnly, false, "serve-only")
	cmd.Flags().Bool(FlagLearn, false, "learn")
	cmd.Flags().Bool(FlagSetup, false, "setup")
	cmd.Flags().String(FlagAgent, defaultAgentName, "agent")
	cmd.Flags().StringSlice(FlagNetwork, nil, "network")
	cmd.Flags().StringSlice(FlagDNSServers, nil, "dns")
	cmd.Flags().String(FlagProxy, "", "proxy")
	cmd.Flags().StringSlice(FlagPort, nil, "port")
	cmd.Flags().String(FlagNotify, "", "notify")
	cmd.Flags().Lookup(FlagNotify).NoOptDefVal = "on"

	cmd.Flags().Uint8("cpus", 0, "cpus")
	cmd.Flags().String(FlagMemory, "4G", "memory")
	cmd.Flags().String(FlagTmpSize, "", "tmp-size")
	cmd.Flags().String(FlagDiskSize, "", "disk-size")
	cmd.Flags().String(FlagWorkspaceQuota, "16G", "workspace-quota")
	cmd.Flags().Bool("docker", false, "docker")
	cmd.Flags().Bool("docker-compose", false, "docker-compose")
}

// assertDockerSetting compares every resolved field; DockerSetting holds a
// warnings slice, so it is no longer comparable with ==.
func assertDockerSetting(t *testing.T, got, want options.DockerSetting) {
	t.Helper()
	if got.Enabled != want.Enabled ||
		got.Explicit != want.Explicit ||
		got.Source != want.Source ||
		got.Compose != want.Compose ||
		got.ComposeExplicit != want.ComposeExplicit ||
		got.ComposeSource != want.ComposeSource ||
		!slices.Equal(got.Warnings, want.Warnings) {
		t.Errorf("DockerSetting = %+v, want %+v", got, want)
	}
}

// newRunCommand builds a "run"-style command (no --root flag).
func newRunCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "run"}
	registerRunFlags(cmd)
	return cmd
}

// newShellCommand builds a "shell"-style command, adding the --root flag.
func newShellCommand() *cobra.Command {
	cmd := newRunCommand()
	cmd.Flags().Bool(FlagRoot, false, "root")
	return cmd
}

// mustResolver builds a resolver from a real command, failing the test on error.
func mustResolver(t *testing.T, cmd *cobra.Command) *viperconfig.Resolver {
	t.Helper()
	r, err := viperconfig.NewResolver(cmd, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	return r
}

// Build carries the effective config slug from the resolved launcher config,
// mirroring how ResolvedAgent is carried: resolved once at the run boundary.
func TestBuildCarriesConfigSlug(t *testing.T) {
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{ConfigSlug: "widget-bbb"})
	cmd := newRunCommand()

	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if opts.ConfigSlug != "widget-bbb" {
		t.Errorf("ConfigSlug = %q, want %q", opts.ConfigSlug, "widget-bbb")
	}
}

func TestBuildNoLongerCarriesReapPolicy(t *testing.T) {
	ui := &termiotest.Mock{}
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{})
	opts, err := Build(r.Config(), newRunCommand(), ui)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if opts.IdleTimeout != 0 {
		t.Errorf("IdleTimeout = %v; want 0", opts.IdleTimeout)
	}
	if len(ui.WarnCalls) != 0 {
		t.Errorf("default config warned: %v", ui.WarnCalls)
	}
	wantNetworkProfiles(t, opts.Network, network.ProfilePublic)
}

func TestBuildWarnsForDeprecatedAutoStopKeys(t *testing.T) {
	for _, tc := range []struct {
		name       string
		config     map[string]any
		env        map[string]string
		wantWarned []string
	}{
		{
			name: "values set",
			config: map[string]any{
				"auto-stop-on-active-sessions":  true,
				"auto-stop-max-session-retries": 5,
			},
			wantWarned: []string{"auto-stop-on-active-sessions", "auto-stop-max-session-retries"},
		},
		{
			name: "explicit false and zero",
			config: map[string]any{
				"auto-stop-on-active-sessions":  false,
				"auto-stop-max-session-retries": 0,
			},
			wantWarned: []string{"auto-stop-on-active-sessions", "auto-stop-max-session-retries"},
		},
		{
			name: "env false and zero",
			env: map[string]string{
				"AGENTS_SANDBOX_AUTO_STOP_ON_ACTIVE_SESSIONS":  "false",
				"AGENTS_SANDBOX_AUTO_STOP_MAX_SESSION_RETRIES": "0",
			},
			wantWarned: []string{"auto-stop-on-active-sessions", "auto-stop-max-session-retries"},
		},
		{
			name: "absent keys do not warn",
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
			r := mustResolver(t, newRunCommand())
			ui := &termiotest.Mock{}
			if _, err := Build(r.Config(), newRunCommand(), ui); err != nil {
				t.Fatalf("Build: %v", err)
			}
			joined := strings.Join(ui.WarnCalls, "\n")
			for _, want := range tc.wantWarned {
				if !strings.Contains(joined, want) {
					t.Errorf("warnings %q missing %q", joined, want)
				}
			}
			for _, key := range []string{"auto-stop-on-active-sessions", "auto-stop-max-session-retries"} {
				if slices.Contains(tc.wantWarned, key) {
					continue
				}
				if strings.Contains(joined, key) {
					t.Errorf("warnings %q unexpectedly mention %q", joined, key)
				}
			}
		})
	}
}

func TestBuildAutoStopTimeout(t *testing.T) {
	ui := &termiotest.Mock{}
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{AutoStopTimeout: 30 * time.Second})
	cmd := newRunCommand()

	opts, err := Build(r.Config(), cmd, ui)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	if opts.IdleTimeout != 30*time.Second {
		t.Errorf("IdleTimeout = %v; want 30s", opts.IdleTimeout)
	}
}

// TestBuildMaxLifetime pins the config-to-option mapping: a configured bound
// reaches RunOptions, and unset stays zero (unlimited).
func TestBuildMaxLifetime(t *testing.T) {
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{MaxLifetime: 2 * time.Hour})
	opts, err := Build(r.Config(), newRunCommand(), &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if opts.MaxLifetime != 2*time.Hour {
		t.Errorf("MaxLifetime = %v; want 2h", opts.MaxLifetime)
	}

	zero, err := Build(
		viperconfig.NewResolverWithConfig(viperconfig.Config{}).Config(),
		newRunCommand(),
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if zero.MaxLifetime != 0 {
		t.Errorf("MaxLifetime = %v, want 0 (unlimited) when unset", zero.MaxLifetime)
	}
}

// TestBuildNestedVirt pins the config-to-option mapping: a configured
// nested-virt reaches RunOptions, and unset stays false.
func TestBuildNestedVirt(t *testing.T) {
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{NestedVirt: true})
	opts, err := Build(r.Config(), newRunCommand(), &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if !opts.NestedVirt {
		t.Error("NestedVirt = false, want true from the config")
	}

	zero, err := Build(
		viperconfig.NewResolverWithConfig(viperconfig.Config{}).Config(),
		newRunCommand(),
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if zero.NestedVirt {
		t.Error("NestedVirt = true with no config, want false")
	}
}

// TestBuildNestedVirtFromFlagWithoutConfig covers the nil-resolver branch:
// without config, nested-virt comes from the flag.
func TestBuildNestedVirtFromFlagWithoutConfig(t *testing.T) {
	cmd := newRunCommand()
	cmd.Flags().Bool(FlagNestedVirt, false, "nested-virt")
	if err := cmd.Flags().Set(FlagNestedVirt, "true"); err != nil {
		t.Fatalf("set flag: %v", err)
	}
	var r *viperconfig.Resolver
	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if !opts.NestedVirt {
		t.Error("NestedVirt = false, want true from the flag")
	}
}

// TestBuildOpenLinksFromConfig covers the config branch: with a
// resolver, open-links comes from the launcher config.
func TestBuildOpenLinksFromConfig(t *testing.T) {
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{OpenLinks: true})
	opts, err := Build(r.Config(), newRunCommand(), &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if !opts.OpenLinks {
		t.Fatal("opts.OpenLinks = false, want true from the config")
	}
}

// TestBuildOpenLinksFromFlagWithoutConfig covers the nil-resolver
// branch: without config, open-links comes from the flag.
func TestBuildOpenLinksFromFlagWithoutConfig(t *testing.T) {
	cmd := newRunCommand()
	cmd.Flags().Bool(FlagOpenLinks, true, "open-links")
	var r *viperconfig.Resolver
	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if !opts.OpenLinks {
		t.Fatal("opts.OpenLinks = false, want true from the flag")
	}
}

// TestBuildAllowPlaceholderForFromConfig pins that the retired config-file-only
// allow-placeholder-for list reaches RunOptions, where the env/secret load
// reads it only to warn about the key.
func TestBuildAllowPlaceholderForFromConfig(t *testing.T) {
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{
		Secrets: viperconfig.Secrets{
			Common: viperconfig.SecretCommon{AllowPlaceholderFor: []string{"model.example"}},
		},
	})
	opts, err := Build(r.Config(), newRunCommand(), &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if !slices.Equal(opts.AllowPlaceholderFor, []string{"model.example"}) {
		t.Errorf("AllowPlaceholderFor = %v, want [model.example]", opts.AllowPlaceholderFor)
	}
}

// TestBuildCarriesMemoryAutogrow pins that the resolved memory-autogrow block
// reaches RunOptions, where the session reads it to start the supervisor.
func TestBuildCarriesMemoryAutogrow(t *testing.T) {
	isolateLauncherEnv(t)
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{
		MemoryAutogrow: viperconfig.MemoryAutogrowConfig{Enabled: true, Max: "6G"},
	})
	opts, err := Build(r.Config(), newRunCommand(), &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if !opts.MemoryAutogrowEnabled {
		t.Error("opts.MemoryAutogrowEnabled = false, want true from the config")
	}
	if opts.MemoryAutogrowMax != "6G" {
		t.Errorf("opts.MemoryAutogrowMax = %q, want 6G", opts.MemoryAutogrowMax)
	}

	empty, err := Build(
		viperconfig.NewResolverWithConfig(viperconfig.Config{}).Config(),
		newRunCommand(),
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("Build (empty config): %v", err)
	}
	if empty.MemoryAutogrowEnabled || empty.MemoryAutogrowMax != "" {
		t.Errorf(
			"empty config: MemoryAutogrowEnabled = %v, MemoryAutogrowMax = %q, want off and empty",
			empty.MemoryAutogrowEnabled,
			empty.MemoryAutogrowMax,
		)
	}
}

// TestBuildRejectsInvalidMemoryAutogrowMax pins that a typo in the ceiling is
// rejected instead of silently falling back to the derived ceiling.
func TestBuildRejectsInvalidMemoryAutogrowMax(t *testing.T) {
	isolateLauncherEnv(t)
	for _, spec := range []string{"bogus", "0"} {
		t.Run(spec, func(t *testing.T) {
			r := viperconfig.NewResolverWithConfig(viperconfig.Config{
				MemoryAutogrow: viperconfig.MemoryAutogrowConfig{Max: spec},
			})
			_, err := Build(r.Config(), newRunCommand(), &termiotest.Mock{})
			if err == nil {
				t.Fatalf("expected an error for memory-autogrow.max %q", spec)
			}
			if want := "memory-autogrow.max"; !strings.Contains(err.Error(), want) {
				t.Errorf("error = %q; want to contain %q", err, want)
			}
			if strings.Contains(err.Error(), "--memory-autogrow.max") {
				t.Errorf("error = %q; must not name a flag the key does not have", err)
			}
		})
	}
}

// TestBuildCarriesImageCacheKeys pins that the image cache keys reach RunOptions,
// where prepare reads them into the image build's cache-from/cache-to entries.
// Each config key is one cache spec (a single string), so it must arrive as
// exactly one entry. Empty stays empty: a local build without the keys carries no
// cache entry.
func TestBuildCarriesImageCacheKeys(t *testing.T) {
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{
		ImageCacheFrom: "type=gha,scope=runner-image,mode=max",
		ImageCacheTo:   "type=registry,ref=example.com/cache:main",
	})
	opts, err := Build(r.Config(), newRunCommand(), &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if !slices.Equal(opts.CacheFrom, []string{"type=gha,scope=runner-image,mode=max"}) {
		t.Errorf("CacheFrom = %v, want the configured image-cache-from spec as one entry", opts.CacheFrom)
	}
	if !slices.Equal(opts.CacheTo, []string{"type=registry,ref=example.com/cache:main"}) {
		t.Errorf("CacheTo = %v, want the configured image-cache-to spec as one entry", opts.CacheTo)
	}
}

// R17 regression: a cache spec contains commas ("type=gha,scope=x,mode=max"),
// so it must survive as ONE entry and never be split on them the way the config
// registry's stringToSliceDecodeHook splits a []string env value. Empty config
// values carry no entry.
func TestBuildImageCacheSpecSurvivesAsOneEntry(t *testing.T) {
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{
		ImageCacheFrom: "type=gha,scope=x,mode=max",
	})
	opts, err := Build(r.Config(), newRunCommand(), &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	want := []string{"type=gha,scope=x,mode=max"}
	if !slices.Equal(opts.CacheFrom, want) {
		t.Errorf("CacheFrom = %v, want the comma-containing spec as one entry %v", opts.CacheFrom, want)
	}

	empty := viperconfig.NewResolverWithConfig(viperconfig.Config{})
	opts, err = Build(empty.Config(), newRunCommand(), &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build (empty config): %v", err)
	}
	if opts.CacheFrom != nil || opts.CacheTo != nil {
		t.Errorf("empty config: CacheFrom = %v, CacheTo = %v, want no entries", opts.CacheFrom, opts.CacheTo)
	}
}

// The build-ca-certificates list reaches RunOptions, where prepare reads it into
// the image build's extra CA files. Order is preserved; empty stays empty.
func TestBuildCarriesBuildCACertificates(t *testing.T) {
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{
		BuildCACertificates: []string{"/etc/ssl/certs/corp.pem", "/etc/ssl/certs/extra.pem"},
	})
	opts, err := Build(r.Config(), newRunCommand(), &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	want := []string{"/etc/ssl/certs/corp.pem", "/etc/ssl/certs/extra.pem"}
	if !slices.Equal(opts.BuildCACertificates, want) {
		t.Errorf("BuildCACertificates = %v, want %v", opts.BuildCACertificates, want)
	}

	empty, err := Build(
		viperconfig.NewResolverWithConfig(viperconfig.Config{}).Config(),
		newRunCommand(),
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("Build (empty config): %v", err)
	}
	if empty.BuildCACertificates != nil {
		t.Errorf("BuildCACertificates = %v, want nil by default", empty.BuildCACertificates)
	}
}

// TestBuildRecordsExplicitLimitFlags pins the limit flags' provenance: Build
// records which of --memory, --disk-size, --workspace-quota and --tmp-size were
// set explicitly, so a raise is not written as a config value the flag would
// shadow (specs/resources/resource-limit-proposal.md §4).
func TestBuildRecordsExplicitLimitFlags(t *testing.T) {
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{})

	unset := newRunCommand()
	opts, err := Build(r.Config(), unset, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(opts.ExplicitFlags) != 0 {
		t.Errorf("ExplicitFlags = %v for unchanged flags, want none", opts.ExplicitFlags)
	}

	changed := newRunCommand()
	for flag, value := range map[string]string{FlagMemory: "8G", FlagDiskSize: "20G", FlagWorkspaceQuota: "32G", FlagTmpSize: "4G"} {
		if err := changed.Flags().Set(flag, value); err != nil {
			t.Fatalf("set --%s: %v", flag, err)
		}
	}
	opts, err = Build(r.Config(), changed, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	want := []string{FlagMemory, FlagDiskSize, FlagWorkspaceQuota, FlagTmpSize}
	if !slices.Equal(opts.ExplicitFlags, want) {
		t.Errorf("ExplicitFlags = %v, want %v", opts.ExplicitFlags, want)
	}
}

// TestBuildLimitFlagsAbsent pins the lookup guard: a command that registers
// none of the limit flags records none rather than panicking.
func TestBuildLimitFlagsAbsent(t *testing.T) {
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{})
	opts, err := Build(r.Config(), &cobra.Command{Use: "bare"}, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(opts.ExplicitFlags) != 0 {
		t.Errorf("ExplicitFlags = %v for a command without the limit flags", opts.ExplicitFlags)
	}
}

func TestBuildNilResolver(t *testing.T) {
	ui := &termiotest.Mock{}
	cmd := newRunCommand()

	var r *viperconfig.Resolver
	opts, err := Build(r.Config(), cmd, ui)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	if opts.IdleTimeout != 0 {
		t.Errorf("IdleTimeout = %v; want 0 (zero value)", opts.IdleTimeout)
	}
}

func TestBuildShellCommand(t *testing.T) {
	ui := &termiotest.Mock{}
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{
		AutoStopOnActiveSessions:  true,
		AutoStopMaxSessionRetries: 7,
		AutoStopTimeout:           25 * time.Second,
	})
	cmd := newShellCommand()

	opts, err := Build(r.Config(), cmd, ui)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	if opts.IdleTimeout != 25*time.Second {
		t.Errorf("IdleTimeout = %v; want 25s", opts.IdleTimeout)
	}
}

func TestBuildServeOnly(t *testing.T) {
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagServeOnly, "true"); err != nil {
		t.Fatalf("set serve-only: %v", err)
	}
	var r *viperconfig.Resolver
	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if !opts.ServeOnly {
		t.Errorf("expected ServeOnly=true when --serve-only passed, got false")
	}

	cmd2 := newRunCommand()
	opts2, err := Build(r.Config(), cmd2, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if opts2.ServeOnly {
		t.Errorf("expected ServeOnly=false by default, got true")
	}
}

// TestBuildResolvesLearn pins the --learn flag resolution: it reaches
// opts.Learn, and it is false when absent. The gate is on, so resolution is not
// refused; the gate-off refusal has its own test. It also pins the gate field
// itself: opts.LearnModeEnabled mirrors the config, true when the gate is on and
// false otherwise.
func TestBuildResolvesLearn(t *testing.T) {
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagLearn, "true"); err != nil {
		t.Fatalf("set learn: %v", err)
	}
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{
		Experimental: viperconfig.ExperimentalConfig{LearnMode: true},
	})
	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if !opts.Learn {
		t.Errorf("expected Learn=true when --learn passed, got false")
	}
	if !opts.LearnModeEnabled {
		t.Errorf("expected LearnModeEnabled=true when the config enables the gate, got false")
	}

	cmd2 := newRunCommand()
	opts2, err := Build(r.Config(), cmd2, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if opts2.Learn {
		t.Errorf("expected Learn=false by default, got true")
	}
	if !opts2.LearnModeEnabled {
		t.Errorf("expected LearnModeEnabled=true from the config even without --learn, got false")
	}

	gatedOff, err := Build(
		viperconfig.NewResolverWithConfig(viperconfig.Config{}).Config(),
		newRunCommand(),
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("Build (gate off): %v", err)
	}
	if gatedOff.LearnModeEnabled {
		t.Errorf("expected LearnModeEnabled=false when the config leaves the gate off, got true")
	}
}

// TestBuildResolvesStrictConfigTransfer pins that the strict-transfer switch
// reaches the run options from the config and is off by default.
func TestBuildResolvesStrictConfigTransfer(t *testing.T) {
	isolateLauncherEnv(t)
	on, err := Build(viperconfig.NewResolverWithConfig(viperconfig.Config{
		Experimental: viperconfig.ExperimentalConfig{LearnMode: true, StrictConfigTransfer: true},
	}).Config(), newRunCommand(), &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if !on.StrictConfigTransferEnabled {
		t.Error("StrictConfigTransferEnabled = false, want the config's true")
	}
	off, err := Build(
		viperconfig.NewResolverWithConfig(viperconfig.Config{}).Config(),
		newRunCommand(),
		&termiotest.Mock{},
	)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if off.StrictConfigTransferEnabled {
		t.Error("StrictConfigTransferEnabled = true, want off by default")
	}
}

// TestBuildRefusesLearnWhenGatedOff pins that a --learn run fails at option
// resolution when the experimental gate is off, naming the env var.
func TestBuildRefusesLearnWhenGatedOff(t *testing.T) {
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagLearn, "true"); err != nil {
		t.Fatalf("set learn: %v", err)
	}
	_, err := Build(viperconfig.NewResolverWithConfig(viperconfig.Config{}).Config(), cmd, &termiotest.Mock{})
	if err == nil || !strings.Contains(err.Error(), "AGENTS_SANDBOX_EXPERIMENTAL_LEARN_MODE") {
		t.Fatalf("Build with --learn and the gate off: err = %v, want a gate error naming the env var", err)
	}
}

// TestBuildRefusesLearnPreviewWhenGatedOff pins that the gate applies before the
// mode branch: a --dry-run --learn preview is refused like a full run (the whole
// surface is unavailable, so previewing it would mislead).
func TestBuildRefusesLearnPreviewWhenGatedOff(t *testing.T) {
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagLearn, "true"); err != nil {
		t.Fatalf("set learn: %v", err)
	}
	if err := cmd.Flags().Set(FlagDryRun, "true"); err != nil {
		t.Fatalf("set dry-run: %v", err)
	}
	_, err := Build(viperconfig.NewResolverWithConfig(viperconfig.Config{}).Config(), cmd, &termiotest.Mock{})
	if err == nil || !strings.Contains(err.Error(), "AGENTS_SANDBOX_EXPERIMENTAL_LEARN_MODE") {
		t.Fatalf("Build with --dry-run --learn and the gate off: err = %v, want a gate error", err)
	}
}

// TestBuildAllowsLearnWhenGatedOn pins that the gate on lets --learn through to
// the rest of resolution (this test targets resolution, not a live run).
func TestBuildAllowsLearnWhenGatedOn(t *testing.T) {
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagLearn, "true"); err != nil {
		t.Fatalf("set learn: %v", err)
	}
	_, err := Build(viperconfig.NewResolverWithConfig(viperconfig.Config{
		Experimental: viperconfig.ExperimentalConfig{LearnMode: true},
	}).Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build with --learn and the gate on: err = %v, want nil", err)
	}
}

// TestBuildRejectsLearnWithServeOnly pins that a learning session refuses to
// combine with serve-only: a learning session attaches a TUI, so the pair is
// rejected naming both flags.
func TestBuildRejectsLearnWithServeOnly(t *testing.T) {
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagLearn, "true"); err != nil {
		t.Fatalf("set learn: %v", err)
	}
	if err := cmd.Flags().Set(FlagServeOnly, "true"); err != nil {
		t.Fatalf("set serve-only: %v", err)
	}
	var r *viperconfig.Resolver
	_, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err == nil || !strings.Contains(err.Error(), "--learn") || !strings.Contains(err.Error(), "--serve-only") {
		t.Fatalf("error = %v, want both --learn and --serve-only named", err)
	}
}

func TestBuildRootFlag(t *testing.T) {
	shellCmd := newShellCommand()
	if err := shellCmd.Flags().Set(FlagRoot, "true"); err != nil {
		t.Fatalf("set root: %v", err)
	}
	var r *viperconfig.Resolver
	opts, err := Build(r.Config(), shellCmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if !opts.Root {
		t.Errorf("expected Root=true when --root passed, got false")
	}
}

func TestBuildRootFlagNotSet(t *testing.T) {
	runCmd := newRunCommand()
	var r *viperconfig.Resolver
	opts, err := Build(r.Config(), runCmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if opts.Root {
		t.Errorf("expected Root=false when --root not registered, got true")
	}
}

func TestBuildInvalidTmpSize(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cmd := newRunCommand()
	if err := cmd.Flags().Set("tmp-size", "bogus"); err != nil {
		t.Fatalf("set tmp-size: %v", err)
	}
	r := mustResolver(t, cmd)
	_, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err == nil {
		t.Fatal("expected error for invalid --tmp-size")
	}
	if want := "invalid --tmp-size"; !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q; want to contain %q", err, want)
	}
}

func TestBuildInvalidMemory(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cmd := newRunCommand()
	if err := cmd.Flags().Set("memory", "bogus"); err != nil {
		t.Fatalf("set memory: %v", err)
	}
	r := mustResolver(t, cmd)
	_, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err == nil {
		t.Fatal("expected error for invalid --memory")
	}
	if want := "invalid --memory"; !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q; want to contain %q", err, want)
	}
}

func TestBuildMemoryBelowFloor(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cmd := newRunCommand()
	if err := cmd.Flags().Set("memory", "64M"); err != nil {
		t.Fatalf("set memory: %v", err)
	}
	r := mustResolver(t, cmd)
	_, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err == nil {
		t.Fatal("expected error for a memory below the floor")
	}
	if want := "--memory 64M"; !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q; want to contain %q", err, want)
	}
}

func TestBuildTmpSizeNotBelowMemory(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cmd := newRunCommand()
	if err := cmd.Flags().Set("memory", "4G"); err != nil {
		t.Fatalf("set memory: %v", err)
	}
	if err := cmd.Flags().Set("tmp-size", "4G"); err != nil {
		t.Fatalf("set tmp-size: %v", err)
	}
	r := mustResolver(t, cmd)
	_, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err == nil {
		t.Fatal("expected error for a tmp-size at the memory limit")
	}
	if want := "--tmp-size 4G must be below memory"; !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q; want to contain %q", err, want)
	}
}

func TestBuildZeroSizesRejected(t *testing.T) {
	for _, flag := range []string{"disk-size", "workspace-quota"} {
		t.Run(flag, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			cmd := newRunCommand()
			if err := cmd.Flags().Set(flag, "0"); err != nil {
				t.Fatalf("set %s: %v", flag, err)
			}
			r := mustResolver(t, cmd)
			_, err := Build(r.Config(), cmd, &termiotest.Mock{})
			if err == nil {
				t.Fatalf("expected error for a zero --%s", flag)
			}
			if want := "--" + flag + " 0 must be greater than 0"; !strings.Contains(err.Error(), want) {
				t.Errorf("error = %q; want to contain %q", err, want)
			}
		})
	}
}

func TestBuildInvalidDiskSize(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cmd := newRunCommand()
	if err := cmd.Flags().Set("disk-size", "bogus"); err != nil {
		t.Fatalf("set disk-size: %v", err)
	}
	r := mustResolver(t, cmd)
	_, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err == nil {
		t.Fatal("expected error for invalid --disk-size")
	}
	if want := "invalid --disk-size"; !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q; want to contain %q", err, want)
	}
}

func TestBuildOutOfRangeTmpSize(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cmd := newRunCommand()
	if err := cmd.Flags().Set("tmp-size", "4294967296"); err != nil {
		t.Fatalf("set tmp-size: %v", err)
	}
	r := mustResolver(t, cmd)
	_, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err == nil {
		t.Fatal("expected error for a tmp-size above the uint32 MiB range")
	}
	if want := "invalid --tmp-size"; !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q; want to contain %q", err, want)
	}
}

func TestBuildValidSizeFlags(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cmd := newRunCommand()
	if err := cmd.Flags().Set("memory", "8G"); err != nil {
		t.Fatalf("set memory: %v", err)
	}
	if err := cmd.Flags().Set("tmp-size", "4G"); err != nil {
		t.Fatalf("set tmp-size: %v", err)
	}
	if err := cmd.Flags().Set("disk-size", "16G"); err != nil {
		t.Fatalf("set disk-size: %v", err)
	}
	r := mustResolver(t, cmd)
	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("expected no error for valid flags, got: %v", err)
	}
	if opts.TmpSize != "4G" {
		t.Errorf("TmpSize = %q, want 4G", opts.TmpSize)
	}
	if opts.DiskSize != "16G" {
		t.Errorf("DiskSize = %q, want 16G", opts.DiskSize)
	}
}

func TestBuildInvalidWorkspaceQuota(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cmd := newRunCommand()
	if err := cmd.Flags().Set("workspace-quota", "bogus"); err != nil {
		t.Fatalf("set workspace-quota: %v", err)
	}
	r := mustResolver(t, cmd)
	_, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err == nil {
		t.Fatal("expected error for invalid --workspace-quota")
	}
	if want := "invalid --workspace-quota"; !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q; want to contain %q", err, want)
	}
}

func TestBuildWorkspaceQuota(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cmd := newRunCommand()
	if err := cmd.Flags().Set("workspace-quota", "32G"); err != nil {
		t.Fatalf("set workspace-quota: %v", err)
	}
	r := mustResolver(t, cmd)
	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("expected no error for valid workspace-quota, got: %v", err)
	}
	if opts.WorkspaceQuota != "32G" {
		t.Errorf("WorkspaceQuota = %q, want 32G", opts.WorkspaceQuota)
	}
}

func TestBuildWorkspaceQuotaDefault(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cmd := newRunCommand()
	r := mustResolver(t, cmd)
	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("expected no error for default workspace-quota, got: %v", err)
	}
	if opts.WorkspaceQuota != "16G" {
		t.Errorf("WorkspaceQuota = %q, want 16G default", opts.WorkspaceQuota)
	}
}

func TestBuildPropagatesDocker(t *testing.T) {
	cmd := newRunCommand()
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{Docker: true})
	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if !opts.Docker.Enabled {
		t.Error("opts.Docker.Enabled = false, want true from resolver")
	}
}

// A user config `docker: false` is an explicit source: the setting must reach the
// boundary as Explicit, so it overrides any project-Dockerfile content signal.
func TestResolveDockerSettingFromConfigExplicitOff(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	isolateLauncherEnv(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{"docker": false})

	cmd := newRunCommand()
	r := mustResolver(t, cmd)
	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	assertDockerSetting(t, opts.Docker, options.DockerSetting{
		Enabled:  false,
		Explicit: true,
		Source:   "config",
	})
}

func TestBuildAgentVersionFlag(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagAgentVersion, "1.2.3"); err != nil {
		t.Fatalf("set agent-version: %v", err)
	}
	r := mustResolver(t, cmd)
	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if opts.AgentVersion != "1.2.3" {
		t.Fatalf("AgentVersion = %q, want 1.2.3", opts.AgentVersion)
	}
}

func TestBuildNetworkFlag(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagNetwork, "none"); err != nil {
		t.Fatalf("set network: %v", err)
	}
	r := mustResolver(t, cmd)
	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	wantNetworkProfiles(t, opts.Network, network.ProfileNone)
}

func TestBuildNetworkFlagCombinesProfiles(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagNetwork, "public,host"); err != nil {
		t.Fatalf("set network: %v", err)
	}
	r := mustResolver(t, cmd)
	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	wantNetworkProfiles(t, opts.Network, network.ProfilePublic, network.ProfileHost)
}

// TestBuildNetworkFlagKeepsConfigFileOnlyFields pins that --network overrides
// only the profile: the config-file-only egress-allow/egress-deny/tls-bypass
// lists have no flag, so a --network override must not silently clear them.
func TestBuildNetworkFlagKeepsConfigFileOnlyFields(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
		"network": map[string]any{
			"profile":      "public",
			"egress-allow": []string{"example.com"},
			"egress-deny":  []string{"bad.example"},
			"tls-bypass":   []string{"registry.example.com"},
		},
	})
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagNetwork, "none"); err != nil {
		t.Fatalf("set network: %v", err)
	}
	r := mustResolver(t, cmd)
	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	wantNetworkProfiles(t, opts.Network, network.ProfileNone)
	if !slices.Equal(opts.Network.EgressAllow, []string{"example.com"}) ||
		!slices.Equal(opts.Network.EgressDeny, []string{"bad.example"}) ||
		!slices.Equal(opts.Network.TLSBypass, []string{"registry.example.com"}) {
		t.Fatalf("--network cleared the config-file-only lists: %+v", opts.Network)
	}
}

// TestBuildNetworkAppliesTheRunAgentsLock: the run's agent gets its own
// agents.<agent>.network lock; another agent runs under the shared policy.
func TestBuildNetworkAppliesTheRunAgentsLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_NETWORK_PROFILE", "")
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
		"network": map[string]any{"egress-allow": []string{"github.com"}},
		"agents": map[string]any{"codex": map[string]any{"network": map[string]any{
			"profile": "none", "egress-allow": []string{"chatgpt.com"},
		}}},
	})
	for _, test := range []struct {
		agentName   string
		wantProfile []network.Profile
		wantAllow   []string
	}{
		{agentName: "codex", wantProfile: []network.Profile{network.ProfileNone}, wantAllow: []string{"github.com", "chatgpt.com"}},
		{agentName: "pi", wantProfile: nil, wantAllow: []string{"github.com"}},
	} {
		t.Run(test.agentName, func(t *testing.T) {
			cmd := newRunCommand()
			if err := cmd.Flags().Set(FlagAgent, test.agentName); err != nil {
				t.Fatalf("set agent: %v", err)
			}
			opts, err := Build(mustResolver(t, cmd).Config(), cmd, &termiotest.Mock{})
			if err != nil {
				t.Fatalf("Build: %v", err)
			}
			if test.wantProfile != nil {
				wantNetworkProfiles(t, opts.Network, test.wantProfile...)
			} else if slices.Contains(opts.Network.Profiles, network.ProfileNone) {
				t.Fatalf("%s got codex's lock: %+v", test.agentName, opts.Network.Profiles)
			}
			if !slices.Equal(opts.Network.EgressAllow, test.wantAllow) {
				t.Fatalf("egress-allow = %v, want %v", opts.Network.EgressAllow, test.wantAllow)
			}
		})
	}
}

func TestBuildNetworkFromResolver(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_NETWORK_PROFILE", "private")
	cmd := newRunCommand()
	r := mustResolver(t, cmd)
	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	wantNetworkProfiles(t, opts.Network, network.ProfilePrivate)
}

func TestBuildNetworkSpacedFromResolver(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_NETWORK_PROFILE", "public, host")
	cmd := newRunCommand()
	r := mustResolver(t, cmd)
	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	wantNetworkProfiles(t, opts.Network, network.ProfilePublic, network.ProfileHost)
}

func TestBuildNetworkInvalid(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagNetwork, "bogus"); err != nil {
		t.Fatalf("set network: %v", err)
	}
	r := mustResolver(t, cmd)
	if _, err := Build(r.Config(), cmd, &termiotest.Mock{}); err == nil {
		t.Fatal("expected error for invalid --network profile")
	}
}

// TestProxyFlagWinsOverBlock pins the --proxy precedence: the flag replaces the
// whole network.proxy block for one run, so the block's protocol and address do
// not survive alongside the flag's endpoint.
func TestProxyFlagWinsOverBlock(t *testing.T) {
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{Network: network.Policy{
		Proxy: network.Proxy{Protocol: network.ProxySOCKS5, Address: "10.0.0.1:1080"},
	}})
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagProxy, "http-connect://10.0.0.2:3128"); err != nil {
		t.Fatalf("set proxy: %v", err)
	}

	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if got := opts.Network.Proxy.Protocol; got != network.ProxyHTTPConnect {
		t.Fatalf("Proxy.Protocol = %q, want http-connect (the flag overrides the block)", got)
	}
	if got := opts.Network.Proxy.Address; got != "10.0.0.2:3128" {
		t.Fatalf("Proxy.Address = %q, want 10.0.0.2:3128", got)
	}
}

// TestProxyFlagClearsBlockCredentials pins the override's credential ruling: a
// one-off endpoint cannot legitimately inherit another endpoint's credentials,
// so --proxy replaces the block and clears username/password-env.
func TestProxyFlagClearsBlockCredentials(t *testing.T) {
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{Network: network.Policy{
		Proxy: network.Proxy{
			Protocol:    network.ProxySOCKS5,
			Address:     "10.0.0.1:1080",
			Username:    "u",
			PasswordEnv: "PROXY_PW",
		},
	}})
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagProxy, "http-connect://10.0.0.2:3128"); err != nil {
		t.Fatalf("set proxy: %v", err)
	}

	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if opts.Network.Proxy.Username != "" || opts.Network.Proxy.PasswordEnv != "" {
		t.Fatalf("--proxy must clear the block's credentials, got %+v", opts.Network.Proxy)
	}
}

// TestBuildProxyFromConfig pins that a network.proxy block reaches the resolved
// policy unchanged when no --proxy flag overrides it.
func TestBuildProxyFromConfig(t *testing.T) {
	want := network.Proxy{
		Protocol:    network.ProxySOCKS5,
		Address:     "10.0.0.1:1080",
		Username:    "u",
		PasswordEnv: "PROXY_PW",
	}
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{Network: network.Policy{Proxy: want}})

	opts, err := Build(r.Config(), newRunCommand(), &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if opts.Network.Proxy != want {
		t.Fatalf("Proxy = %+v, want %+v", opts.Network.Proxy, want)
	}
}

// TestBuildRejectsInvalidProxyFlag pins that the --proxy flag path is validated
// at options resolution, like the --dns flag: each malformed value is rejected
// before any VM work.
func TestBuildRejectsInvalidProxyFlag(t *testing.T) {
	for _, value := range []string{"10.0.0.1:1080", "ftp://10.0.0.1:1080", "socks5://10.0.0.1"} {
		t.Run(value, func(t *testing.T) {
			cmd := newRunCommand()
			if err := cmd.Flags().Set(FlagProxy, value); err != nil {
				t.Fatalf("set proxy: %v", err)
			}
			var r *viperconfig.Resolver
			if _, err := Build(r.Config(), cmd, &termiotest.Mock{}); err == nil {
				t.Fatalf("Build(--proxy %s) = nil error, want a rejection", value)
			}
		})
	}
}

// TestProxyFlagErrorMessages pins the exact --proxy messages: the flag wrapper
// namespaces once and the inner parser error is bare, matching the config-load
// path so neither doubles a prefix.
func TestProxyFlagErrorMessages(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  string
	}{
		{
			value: "ftp://10.0.0.1:1080",
			want:  `--proxy: unknown proxy protocol "ftp" (want http-connect, socks5, or socks4)`,
		},
		{
			value: "socks5://10.0.0.1",
			want:  `--proxy: invalid proxy address "10.0.0.1": want host:port`,
		},
	} {
		t.Run(tc.value, func(t *testing.T) {
			cmd := newRunCommand()
			if err := cmd.Flags().Set(FlagProxy, tc.value); err != nil {
				t.Fatalf("set proxy: %v", err)
			}
			var r *viperconfig.Resolver
			_, err := Build(r.Config(), cmd, &termiotest.Mock{})
			if err == nil {
				t.Fatalf("Build(--proxy %s) = nil error, want %q", tc.value, tc.want)
			}
			if err.Error() != tc.want {
				t.Fatalf("Build(--proxy %s) error = %q, want %q", tc.value, err, tc.want)
			}
			// The flag wrapper must preserve the parser cause (a `%w` wrap, not
			// `%v`), so a caller can errors.Is/Unwrap to it.
			if errors.Unwrap(err) == nil {
				t.Fatalf("Build(--proxy %s) error = %v, want the parser cause wrapped", tc.value, err)
			}
		})
	}
}

// TestBuildRejectsInvalidDNSServers pins that the --dns flag path is validated
// at options resolution, like the env/config path: each malformed value is
// rejected by Build before any VM work, not only at VM creation.
func TestBuildRejectsInvalidDNSServers(t *testing.T) {
	for _, value := range []string{"garbage", "1.1.1.1:notaport", ":53", ":99999"} {
		t.Run(value, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			cmd := newRunCommand()
			if err := cmd.Flags().Set(FlagDNSServers, value); err != nil {
				t.Fatalf("set dns: %v", err)
			}
			r := mustResolver(t, cmd)
			if _, err := Build(r.Config(), cmd, &termiotest.Mock{}); err == nil {
				t.Fatalf("Build(--dns %s) = nil error, want a rejection", value)
			}
		})
	}
}

func TestBuildDNSServersFlag(t *testing.T) {
	for _, name := range []string{"run", "shell"} {
		t.Run(name, func(t *testing.T) {
			var cmd *cobra.Command
			if name == "run" {
				cmd = newRunCommand()
			} else {
				cmd = newShellCommand()
			}
			if err := cmd.Flags().Set(FlagDNSServers, "1.1.1.1,8.8.8.8"); err != nil {
				t.Fatalf("set dns: %v", err)
			}
			var r *viperconfig.Resolver
			opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
			if err != nil {
				t.Fatalf("Build: %v", err)
			}
			if len(opts.Network.DNSServers) != 2 ||
				opts.Network.DNSServers[0] != "1.1.1.1" || opts.Network.DNSServers[1] != "8.8.8.8" {
				t.Fatalf("Network.DNSServers = %v, want [1.1.1.1 8.8.8.8]", opts.Network.DNSServers)
			}
		})
	}
}

func TestBuildDNSCombinedWithNetworkNone(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagNetwork, "none"); err != nil {
		t.Fatalf("set network: %v", err)
	}
	if err := cmd.Flags().Set(FlagDNSServers, "1.1.1.1"); err != nil {
		t.Fatalf("set dns: %v", err)
	}
	r := mustResolver(t, cmd)
	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	wantNetworkProfiles(t, opts.Network, network.ProfileNone)
	if len(opts.Network.DNSServers) != 1 || opts.Network.DNSServers[0] != "1.1.1.1" {
		t.Fatalf("Network.DNSServers = %v, want [1.1.1.1]", opts.Network.DNSServers)
	}
}

func TestBuildDNSFlagOverridesConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_NETWORK_DNS_SERVERS", "9.9.9.9")
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagDNSServers, "1.1.1.1"); err != nil {
		t.Fatalf("set dns: %v", err)
	}
	r := mustResolver(t, cmd)
	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(opts.Network.DNSServers) != 1 || opts.Network.DNSServers[0] != "1.1.1.1" {
		t.Fatalf("Network.DNSServers = %v, want [1.1.1.1] (flag overrides env)", opts.Network.DNSServers)
	}
}

func TestBuildDNSFromResolver(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_NETWORK_DNS_SERVERS", "1.1.1.1,8.8.8.8")
	cmd := newRunCommand()
	r := mustResolver(t, cmd)
	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(opts.Network.DNSServers) != 2 {
		t.Fatalf("Network.DNSServers = %v, want [1.1.1.1 8.8.8.8] from resolver", opts.Network.DNSServers)
	}
}

func TestBuildPortsDefaultEmpty(t *testing.T) {
	cmd := newRunCommand()
	opts, err := Build(nil, cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if opts.Ports != nil {
		t.Errorf("Ports = %+v, want nil by default", opts.Ports)
	}
}

func TestBuildPortsFromConfig(t *testing.T) {
	cmd := newRunCommand()
	opts, err := Build(&viperconfig.Config{Ports: []string{"3000", "8080:5173"}}, cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	want := []ports.PortMapping{
		{HostPort: 3000, GuestPort: 3000},
		{HostPort: 8080, GuestPort: 5173},
	}
	if !slices.Equal(opts.Ports, want) {
		t.Fatalf("Ports = %+v, want %+v", opts.Ports, want)
	}
}

func TestBuildPortsFlag(t *testing.T) {
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagPort, "3000,8080:5173"); err != nil {
		t.Fatalf("set port: %v", err)
	}
	opts, err := Build(nil, cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	want := []ports.PortMapping{
		{HostPort: 3000, GuestPort: 3000},
		{HostPort: 8080, GuestPort: 5173},
	}
	if !slices.Equal(opts.Ports, want) {
		t.Fatalf("Ports = %+v, want %+v", opts.Ports, want)
	}
}

func TestBuildPortsFlagOverridesEnv(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_PORTS", "5173")
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagPort, "3000"); err != nil {
		t.Fatalf("set port: %v", err)
	}
	r := mustResolver(t, cmd)
	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	wantOnlyFlag := []ports.PortMapping{{HostPort: 3000, GuestPort: 3000}}
	if !slices.Equal(opts.Ports, wantOnlyFlag) {
		t.Fatalf("Ports = %+v, want only the flag's 3000 mapping", opts.Ports)
	}
}

func TestBuildPortsFromEnv(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_PORTS", "3000,8080:5173")
	cmd := newRunCommand()
	r := mustResolver(t, cmd)
	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	want := []ports.PortMapping{
		{HostPort: 3000, GuestPort: 3000},
		{HostPort: 8080, GuestPort: 5173},
	}
	if !slices.Equal(opts.Ports, want) {
		t.Fatalf("Ports = %+v, want %+v from env", opts.Ports, want)
	}
}

func TestBuildPortsInvalidFlag(t *testing.T) {
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagPort, "8080:3000:5"); err != nil {
		t.Fatalf("set port: %v", err)
	}
	if _, err := Build(nil, cmd, &termiotest.Mock{}); err == nil {
		t.Fatal("expected error for invalid --port value")
	}
}

// Configured mounts are resolved into RunOptions, keyed by guest path.
func TestBuildResolvesMounts(t *testing.T) {
	ui := &termiotest.Mock{}
	source := t.TempDir()
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{Mounts: mounts.Mounts{
		"/home/dev/.m2": {Source: source},
	}})
	cmd := newRunCommand()

	opts, err := Build(r.Config(), cmd, ui)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	mount, ok := opts.Mounts["/home/dev/.m2"]
	if !ok {
		t.Fatalf("Mounts = %+v; want a /home/dev/.m2 entry", opts.Mounts)
	}
	if mount.Source != source {
		t.Errorf("Source = %q; want %q", mount.Source, source)
	}
}

// An invalid mount must fail the command rather than silently starting a VM
// without the mount.
func TestBuildRejectsInvalidMount(t *testing.T) {
	cases := []struct {
		name  string
		mount mounts.Mounts
	}{
		{"missing source", mounts.Mounts{"/home/dev/.m2": {Source: "/definitely/not/here"}}},
		{"reserved target", mounts.Mounts{"/workspace": {Source: "/tmp"}}},
		{"relative target", mounts.Mounts{"relative": {Source: "/tmp"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ui := &termiotest.Mock{}
			r := viperconfig.NewResolverWithConfig(viperconfig.Config{Mounts: tc.mount})
			cmd := newRunCommand()

			if _, err := Build(r.Config(), cmd, ui); err == nil {
				t.Fatal("expected Build to fail")
			}
		})
	}
}

func TestBuildAgentDefault(t *testing.T) {
	cmd := newRunCommand()
	var r *viperconfig.Resolver
	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if opts.Agent != defaultAgentName {
		t.Errorf("Agent = %q; want %q", opts.Agent, defaultAgentName)
	}
}

func TestBuildUnknownAgent(t *testing.T) {
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagAgent, "bogus"); err != nil {
		t.Fatalf("set agent: %v", err)
	}
	var r *viperconfig.Resolver
	_, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err == nil {
		t.Fatal("expected error for unknown --agent")
	}
	if want := "unknown agent"; !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q; want to contain %q", err, want)
	}
	if want := "must be one of " + strings.Join(agent.AdvertisedNames(), ", "); !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q; want the advertised agents %q", err, want)
	}
}

// Build resolves the selected agent once into RunOptions.ResolvedAgent, so
// prepare, session, and reprovision read capabilities off it instead of
// re-looking-up the profile.
func TestBuildResolvesAgent(t *testing.T) {
	cmd := newRunCommand()
	var r *viperconfig.Resolver
	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if opts.ResolvedAgent.Profile == nil {
		t.Fatal("ResolvedAgent.Profile is nil; want the selected profile")
	}
	if got := opts.ResolvedAgent.Profile.Name(); got != opts.Agent {
		t.Errorf("ResolvedAgent.Profile.Name() = %q; want %q", got, opts.Agent)
	}
	if opts.ResolvedAgent.ConfigMerger == nil {
		t.Errorf("ResolvedAgent.ConfigMerger is nil for agent %q; want its ConfigMerger", opts.Agent)
	}
}

// The agent can be selected via the AGENTS_SANDBOX_AGENT env var.
func TestBuildAgentFromEnv(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_AGENT", defaultAgentName)
	cmd := newRunCommand()
	r := mustResolver(t, cmd)
	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if opts.Agent != defaultAgentName {
		t.Errorf("Agent = %q, want %s from env", opts.Agent, defaultAgentName)
	}
}

func TestBuildAgentPI(t *testing.T) {
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagAgent, "pi"); err != nil {
		t.Fatalf("set agent: %v", err)
	}
	var r *viperconfig.Resolver
	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if opts.Agent != "pi" {
		t.Errorf("Agent = %q; want pi", opts.Agent)
	}
}

func TestBuildAgentClaudeCode(t *testing.T) {
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagAgent, "claude-code"); err != nil {
		t.Fatalf("set agent: %v", err)
	}
	var r *viperconfig.Resolver
	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if opts.Agent != "claude-code" {
		t.Errorf("Agent = %q; want claude-code", opts.Agent)
	}
}

func TestBuildAgentOpencode2(t *testing.T) {
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagAgent, "opencode2"); err != nil {
		t.Fatalf("set agent: %v", err)
	}
	var r *viperconfig.Resolver
	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if opts.Agent != "opencode2" {
		t.Errorf("Agent = %q; want opencode2", opts.Agent)
	}
}

func TestBuildNoticesExperimentalAgents(t *testing.T) {
	type noticeCase struct {
		agent string
		want  bool
	}
	var cases []noticeCase
	for _, name := range agent.Names() {
		a, _ := agent.Lookup(name)
		cases = append(cases, noticeCase{agent: name, want: a.Experimental()})
	}
	for _, tc := range cases {
		t.Run(tc.agent, func(t *testing.T) {
			cmd := newRunCommand()
			if err := cmd.Flags().Set(FlagAgent, tc.agent); err != nil {
				t.Fatalf("set agent: %v", err)
			}
			ui := &termiotest.Mock{}
			var r *viperconfig.Resolver
			if _, err := Build(r.Config(), cmd, ui); err != nil {
				t.Fatalf("Build: %v", err)
			}
			got := experimentalNoticePrinted(ui)
			if got != tc.want {
				t.Errorf(
					"experimental notice for %q = %v, want %v (InfoCalls=%q)",
					tc.agent,
					got,
					tc.want,
					ui.InfoCalls,
				)
			}
		})
	}
}

func TestBuildRejectsRemovedOpencodeAgent(t *testing.T) {
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagAgent, "opencode"); err != nil {
		t.Fatal(err)
	}
	var r *viperconfig.Resolver
	_, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err == nil || !strings.Contains(err.Error(), `agent "opencode" was removed in 0.9.0; use "opencode2" instead`) {
		t.Fatalf("Build(agent=opencode) error = %v, want removed-profile error", err)
	}
}

// experimentalNoticePrinted reports whether ui received the experimental-agent
// info notice.
func experimentalNoticePrinted(ui *termiotest.Mock) bool {
	return slices.ContainsFunc(ui.InfoCalls, func(m string) bool {
		return strings.Contains(m, "experimental")
	})
}

// TestBuildEmptyAgentResolvesToDefaultWithoutNotice pins that an explicitly
// empty --agent resolves to the default profile and prints no notice.
func TestBuildEmptyAgentResolvesToDefaultWithoutNotice(t *testing.T) {
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagAgent, ""); err != nil {
		t.Fatalf("set agent: %v", err)
	}
	ui := &termiotest.Mock{}
	var r *viperconfig.Resolver
	opts, err := Build(r.Config(), cmd, ui)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if opts.Agent != "opencode2" {
		t.Errorf("Agent = %q; want opencode2 (the default)", opts.Agent)
	}
	if experimentalNoticePrinted(ui) {
		t.Errorf("experimental notice printed for the default agent: %q", ui.InfoCalls)
	}
}

// TestBuildInvalidInvocationPrintsNoExperimentalNotice pins that the
// experimental notice is emitted only after option resolution succeeds: an
// invalid invocation errors without first printing the info line.
func TestBuildInvalidInvocationPrintsNoExperimentalNotice(t *testing.T) {
	cases := []struct {
		name      string
		agent     string
		configure func(t *testing.T, cmd *cobra.Command)
	}{
		{
			name:  "unknown agent",
			agent: "does-not-exist",
		},
		{
			name:  "experimental agent with an invalid network profile",
			agent: "pi",
			configure: func(t *testing.T, cmd *cobra.Command) {
				t.Helper()
				if err := cmd.Flags().Set(FlagNetwork, "bogus"); err != nil {
					t.Fatalf("set network: %v", err)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd := newRunCommand()
			if err := cmd.Flags().Set(FlagAgent, tc.agent); err != nil {
				t.Fatalf("set agent: %v", err)
			}
			if tc.configure != nil {
				tc.configure(t, cmd)
			}
			ui := &termiotest.Mock{}
			var r *viperconfig.Resolver
			if _, err := Build(r.Config(), cmd, ui); err == nil {
				t.Fatal("expected an error")
			}
			if experimentalNoticePrinted(ui) {
				t.Errorf("experimental notice printed before the error: %q", ui.InfoCalls)
			}
		})
	}
}

func TestBuildAcceptsWorktreeAndServeOnlyForOpencode2(t *testing.T) {
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagAgent, "opencode2"); err != nil {
		t.Fatalf("set agent: %v", err)
	}
	if err := cmd.Flags().Set(FlagWorktree, "feat"); err != nil {
		t.Fatalf("set worktree: %v", err)
	}
	if err := cmd.Flags().Set(FlagServeOnly, "true"); err != nil {
		t.Fatalf("set serve-only: %v", err)
	}
	var r *viperconfig.Resolver
	if _, err := Build(r.Config(), cmd, &termiotest.Mock{}); err != nil {
		t.Errorf("expected opencode2 to support --worktree and --serve-only, got %v", err)
	}
}

func TestBuildRejectsWorktreeForPI(t *testing.T) {
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagAgent, "pi"); err != nil {
		t.Fatalf("set agent: %v", err)
	}
	if err := cmd.Flags().Set(FlagWorktree, "feat"); err != nil {
		t.Fatalf("set worktree: %v", err)
	}
	var r *viperconfig.Resolver
	_, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err == nil {
		t.Fatal("expected error for pi with --worktree")
	}
	if want := `not supported by agent "pi"`; !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q; want to contain %q", err, want)
	}
}

func TestBuildRejectsServeOnlyForClaudeCode(t *testing.T) {
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagAgent, "claude-code"); err != nil {
		t.Fatalf("set agent: %v", err)
	}
	if err := cmd.Flags().Set(FlagServeOnly, "true"); err != nil {
		t.Fatalf("set serve-only: %v", err)
	}
	var r *viperconfig.Resolver
	_, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err == nil {
		t.Fatal("expected error for claude-code with --serve-only")
	}
	if want := `not supported by agent "claude-code"`; !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q; want to contain %q", err, want)
	}
}

func TestBuildRejectsNonDaemonWorktree(t *testing.T) {
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagAgent, "claude-code"); err != nil {
		t.Fatalf("set agent: %v", err)
	}
	if err := cmd.Flags().Set(FlagWorktree, "feat"); err != nil {
		t.Fatalf("set worktree: %v", err)
	}
	var r *viperconfig.Resolver
	if _, err := Build(r.Config(), cmd, &termiotest.Mock{}); err == nil {
		t.Fatal("expected error for non-daemon agent with --worktree")
	}
}

func TestBuildRejectsNonDaemonServeOnly(t *testing.T) {
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagAgent, "pi"); err != nil {
		t.Fatalf("set agent: %v", err)
	}
	if err := cmd.Flags().Set(FlagServeOnly, "true"); err != nil {
		t.Fatalf("set serve-only: %v", err)
	}
	var r *viperconfig.Resolver
	if _, err := Build(r.Config(), cmd, &termiotest.Mock{}); err == nil {
		t.Fatal("expected error for non-daemon agent with --serve-only")
	}
}

func TestBuildAllowsNonDaemonPlainRun(t *testing.T) {
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagAgent, "pi"); err != nil {
		t.Fatalf("set agent: %v", err)
	}
	var r *viperconfig.Resolver
	if _, err := Build(r.Config(), cmd, &termiotest.Mock{}); err != nil {
		t.Fatalf("unexpected error for non-daemon agent plain run: %v", err)
	}
}

func TestBuildAllowsOpencode2WithDaemonFlags(t *testing.T) {
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagAgent, "opencode2"); err != nil {
		t.Fatalf("set agent: %v", err)
	}
	if err := cmd.Flags().Set(FlagWorktree, "x"); err != nil {
		t.Fatalf("set worktree: %v", err)
	}
	if err := cmd.Flags().Set(FlagServeOnly, "true"); err != nil {
		t.Fatalf("set serve-only: %v", err)
	}
	var r *viperconfig.Resolver
	if _, err := Build(r.Config(), cmd, &termiotest.Mock{}); err != nil {
		t.Fatalf("unexpected error for opencode2 with --worktree/--serve-only: %v", err)
	}
}

// The bare --notify flag must resolve to "on" via NoOptDefVal once parsed.
func TestNotifyFlagBareMeansOn(t *testing.T) {
	cmd := newRunCommand()
	cmd.SetArgs([]string{"--notify"})
	if err := cmd.ParseFlags([]string{"--notify"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	if !cmd.Flags().Changed(FlagNotify) {
		t.Fatal("--notify should be marked changed after parse")
	}
	if got, _ := cmd.Flags().GetString(FlagNotify); got != "on" {
		t.Errorf("notify flag after parse = %q, want on (NoOptDefVal)", got)
	}
}

func TestBuildNotifyDefaultOff(t *testing.T) {
	ui := &termiotest.Mock{}
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{})
	cmd := newRunCommand()
	opts, err := Build(r.Config(), cmd, ui)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if opts.Notify.Active() {
		t.Errorf("default notify should be inactive, got %+v", opts.Notify)
	}
}

func TestBuildNotifyFromConfig(t *testing.T) {
	ui := &termiotest.Mock{}
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{Notify: viperconfig.NotifyConfig{
		Desktop: true,
		Audio:   notify.AudioSystem,
		OnInput: true, OnDone: true, OnError: true,
	}})
	cmd := newRunCommand()
	opts, err := Build(r.Config(), cmd, ui)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if !opts.Notify.Desktop || opts.Notify.Audio != notify.AudioSystem {
		t.Errorf("notify from config = %+v, want desktop+system", opts.Notify)
	}
}

func TestBuildNotifyEnvOverridesConfig(t *testing.T) {
	t.Setenv(notifyEnvVar, "audio")
	ui := &termiotest.Mock{}
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{Notify: viperconfig.NotifyConfig{
		Desktop: true,
		Audio:   notify.AudioSystem,
		OnInput: true, OnDone: true, OnError: true,
	}})
	cmd := newRunCommand()
	opts, err := Build(r.Config(), cmd, ui)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if opts.Notify.Desktop || opts.Notify.Audio != notify.AudioSystem {
		t.Errorf("env override audio: got %+v, want desktop off audio system", opts.Notify)
	}
}

func TestBuildNotifyFlagOverridesEnv(t *testing.T) {
	t.Setenv(notifyEnvVar, "audio")
	ui := &termiotest.Mock{}
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagNotify, "desktop"); err != nil {
		t.Fatalf("set notify: %v", err)
	}
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{})
	opts, err := Build(r.Config(), cmd, ui)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if !opts.Notify.Desktop || opts.Notify.Audio != notify.AudioOff {
		t.Errorf("flag override desktop: got %+v, want desktop on audio off", opts.Notify)
	}
}

// A user who configured no notify key and only passes --notify gets every
// trigger, as the trigger toggles' defaults promise: the override turns a
// channel on and must not leave the triggers off.
func TestBuildNotifyFlagAloneDeliversEveryTrigger(t *testing.T) {
	for _, mode := range []string{"on", "desktop", "audio"} {
		t.Run(mode, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			isolateLauncherEnv(t)
			cmd := newRunCommand()
			if err := cmd.Flags().Set(FlagNotify, mode); err != nil {
				t.Fatalf("set notify: %v", err)
			}
			opts, err := Build(mustResolver(t, cmd).Config(), cmd, &termiotest.Mock{})
			if err != nil {
				t.Fatalf("Build: %v", err)
			}
			if !opts.Notify.Active() || !opts.Notify.OnInput || !opts.Notify.OnDone || !opts.Notify.OnError {
				t.Errorf(
					"--notify %s without notify config = %+v, want active with every trigger on",
					mode,
					opts.Notify,
				)
			}
		})
	}
}

func TestBuildNotifyWithoutConfigDefaultsEveryTrigger(t *testing.T) {
	isolateLauncherEnv(t)
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagNotify, "desktop"); err != nil {
		t.Fatalf("set notify: %v", err)
	}
	opts, err := Build(nil, cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if !opts.Notify.Desktop || !opts.Notify.OnInput || !opts.Notify.OnDone || !opts.Notify.OnError {
		t.Errorf("--notify desktop without a config = %+v, want desktop with every trigger on", opts.Notify)
	}
}

// The same holds when AGENTS_SANDBOX_NOTIFY alone turns a channel on.
func TestBuildNotifyEnvAloneDeliversEveryTrigger(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	isolateLauncherEnv(t)
	t.Setenv(notifyEnvVar, "desktop")
	cmd := newRunCommand()
	opts, err := Build(mustResolver(t, cmd).Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if !opts.Notify.Desktop || !opts.Notify.OnInput || !opts.Notify.OnDone || !opts.Notify.OnError {
		t.Errorf(
			"%s=desktop without notify config = %+v, want desktop with every trigger on",
			notifyEnvVar,
			opts.Notify,
		)
	}
}

// isolateLauncherEnv clears every AGENTS_SANDBOX_* variable and pins the
// default agent, so no host launcher setting (a notify key, a VM size, an
// agent without a daemon) changes or fails the resolved options.
func isolateLauncherEnv(t *testing.T) {
	t.Helper()
	//testenv:allow lists the host's launcher variables only to clear them
	for _, entry := range os.Environ() {
		if name, _, _ := strings.Cut(entry, "="); strings.HasPrefix(name, "AGENTS_SANDBOX_") {
			testutil.UnsetEnv(t, name)
		}
	}
	t.Setenv("AGENTS_SANDBOX_AGENT", defaultAgentName)
}

func TestBuildNotifyInvalidValue(t *testing.T) {
	t.Setenv(notifyEnvVar, "loud")
	ui := &termiotest.Mock{}
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{})
	cmd := newRunCommand()
	if _, err := Build(r.Config(), cmd, ui); err == nil {
		t.Fatal("expected error for invalid AGENTS_SANDBOX_NOTIFY value")
	}
}

// An agent without a daemon keeps its channels for notify-send in the sandbox,
// however they were turned on.
func TestBuildKeepsNotifyChannelsForAgentWithoutDaemon(t *testing.T) {
	isolateLauncherEnv(t)
	config := viperconfig.Config{Notify: viperconfig.NotifyConfig{Desktop: true, Audio: notify.AudioOff}}
	for name, testCase := range map[string]struct {
		config viperconfig.Config
		flag   string
	}{"flag": {viperconfig.Config{}, "on"}, "config": {config, ""}} {
		t.Run(name, func(t *testing.T) {
			ui := &termiotest.Mock{}
			cmd := newRunCommand()
			if err := cmd.Flags().Set(FlagAgent, "pi"); err != nil {
				t.Fatalf("set agent: %v", err)
			}
			if testCase.flag != "" {
				if err := cmd.Flags().Set(FlagNotify, testCase.flag); err != nil {
					t.Fatalf("set notify: %v", err)
				}
			}
			opts, err := Build(viperconfig.NewResolverWithConfig(testCase.config).Config(), cmd, ui)
			if err != nil {
				t.Fatalf("Build: %v", err)
			}
			if !opts.Notify.Desktop {
				t.Errorf("notify = %+v, want the desktop channel on", opts.Notify)
			}
			if !strings.Contains(strings.Join(ui.InfoCalls, "\n"), "only notify-send") {
				t.Errorf("info calls = %v, want the limit explained", ui.InfoCalls)
			}
		})
	}
}

func TestBuildLeavesDryRunToTheMode(t *testing.T) {
	// Build no longer carries DryRun/DryRunVM; the mode is resolved separately.
	cmd := &cobra.Command{}
	cmd.Flags().Bool(FlagDryRun, false, "")
	cmd.Flags().Bool(FlagDryRunVM, false, "")
	_ = cmd.Flags().Set(FlagDryRun, "true")
	ui := termiotest.NewTestMock(t)
	opts, err := Build(nil, cmd, &ui)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	_ = opts // RunOptions has no dry-run fields left to assert; this pins that Build no longer reads them
	if got := ResolveMode(cmd); got != options.ModePreview {
		t.Errorf("ResolveMode() = %v, want ModePreview", got)
	}
}

// An invalid --worktree slug fails at the earliest resolveFlags step.
func TestBuildRejectsInvalidWorktreeSpec(t *testing.T) {
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagWorktree, "Not A Slug"); err != nil {
		t.Fatalf("set worktree: %v", err)
	}
	var r *viperconfig.Resolver
	if _, err := Build(r.Config(), cmd, &termiotest.Mock{}); err == nil {
		t.Fatal("expected error for a non-slug --worktree value")
	} else if !strings.Contains(err.Error(), "not a valid slug") {
		t.Errorf("error = %q; want to mention not a valid slug", err)
	}
}

// An invalid --notify flag value fails in resolveNotifyConfig.
func TestBuildNotifyFlagInvalidValue(t *testing.T) {
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagNotify, "bogus"); err != nil {
		t.Fatalf("set notify: %v", err)
	}
	var r *viperconfig.Resolver
	if _, err := Build(r.Config(), cmd, &termiotest.Mock{}); err == nil {
		t.Fatal("expected error for invalid --notify value")
	} else if !strings.Contains(err.Error(), "invalid --notify value") {
		t.Errorf("error = %q; want to mention invalid --notify value", err)
	}
}

// notifyEnvOverride reports the variable name alongside its value.
func TestNotifyEnvOverrideReturnsSourceName(t *testing.T) {
	t.Setenv(notifyEnvVar, "desktop")

	value, name := notifyEnvOverride()
	if value != "desktop" || name != notifyEnvVar {
		t.Fatalf("notifyEnvOverride() = %q, %q; want %q, %q", value, name, "desktop", notifyEnvVar)
	}
}

// Config-derived resource limits reach the resolved options.
func TestBuildPropagatesConfigResourceLimits(t *testing.T) {
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{
		CPUs:                6,
		Memory:              "8G",
		ProvisionHostConfig: true,
	})

	opts, err := Build(r.Config(), newRunCommand(), &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if opts.CPUs != 6 {
		t.Errorf("CPUs = %d; want 6 from config", opts.CPUs)
	}
	if opts.Memory != "8G" {
		t.Errorf("Memory = %q; want 8G from config", opts.Memory)
	}
	if opts.ProvisionHostConfig == nil || !*opts.ProvisionHostConfig {
		t.Errorf("ProvisionHostConfig = %v; want a pointer to true from config", opts.ProvisionHostConfig)
	}
}

// ResolveDockerSetting tolerates a command that never registered --docker.
func TestResolveDockerSettingWithoutDockerFlag(t *testing.T) {
	got := ResolveDockerSetting(&cobra.Command{Use: "run"}, nil)

	assertDockerSetting(t, got, options.DockerSetting{})
}

func TestBuildDockerSettingFromFlagsWithoutConfig(t *testing.T) {
	cmd := newRunCommand()
	if err := cmd.Flags().Set("docker", "true"); err != nil {
		t.Fatal(err)
	}
	opts, err := Build(nil, cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	assertDockerSetting(t, opts.Docker, options.DockerSetting{
		Enabled:  true,
		Explicit: true,
		Source:   "flag",
	})
}

// ResolveDockerSetting fills the combined Docker + Compose fields and emits a
// deterministic warning for every explicit-source disagreement. Precedence is
// flag > env > config per capability, Compose true always implies Docker true,
// and explicit Compose true overrides explicit Docker false.
func TestResolveDockerSettingSourcesAndWarnings(t *testing.T) {
	cases := []struct {
		name   string
		flags  map[string]string
		env    map[string]string
		config map[string]any
		want   options.DockerSetting
	}{
		{
			name: "no source",
			want: options.DockerSetting{},
		},
		{
			name:   "config key enables compose and implies docker",
			config: map[string]any{viperconfig.KeyDockerCompose: true},
			want: options.DockerSetting{
				Enabled:         true,
				Explicit:        true,
				Source:          "config",
				Compose:         true,
				ComposeExplicit: true,
				ComposeSource:   "config",
			},
		},
		{
			name: "compose env enables compose and implies docker",
			env:  map[string]string{"AGENTS_SANDBOX_DOCKER_COMPOSE": "true"},
			want: options.DockerSetting{
				Enabled:         true,
				Explicit:        true,
				Source:          "env",
				Compose:         true,
				ComposeExplicit: true,
				ComposeSource:   "env",
			},
		},
		{
			name:  "compose flag enables compose and implies docker",
			flags: map[string]string{viperconfig.KeyDockerCompose: "true"},
			want: options.DockerSetting{
				Enabled:         true,
				Explicit:        true,
				Source:          "flag",
				Compose:         true,
				ComposeExplicit: true,
				ComposeSource:   "flag",
			},
		},
		{
			name:   "config compose false is explicit off without touching docker",
			config: map[string]any{viperconfig.KeyDockerCompose: false},
			want: options.DockerSetting{
				ComposeExplicit: true,
				ComposeSource:   "config",
			},
		},
		{
			name:   "compose flag overrides docker config false",
			flags:  map[string]string{viperconfig.KeyDockerCompose: "true"},
			config: map[string]any{viperconfig.KeyDocker: false},
			want: options.DockerSetting{
				Enabled:         true,
				Explicit:        true,
				Source:          "flag",
				Compose:         true,
				ComposeExplicit: true,
				ComposeSource:   "flag",
				Warnings:        []string{"docker-compose: on (flag); overrides docker: off (config)"},
			},
		},
		{
			name:   "compose config true overrides docker flag false",
			flags:  map[string]string{viperconfig.KeyDocker: "false"},
			config: map[string]any{viperconfig.KeyDockerCompose: true},
			want: options.DockerSetting{
				Enabled:         true,
				Explicit:        true,
				Source:          "config",
				Compose:         true,
				ComposeExplicit: true,
				ComposeSource:   "config",
				Warnings:        []string{"docker-compose: on (config); overrides docker: off (flag)"},
			},
		},
		{
			name:  "docker flag overrides docker env",
			flags: map[string]string{viperconfig.KeyDocker: "true"},
			env:   map[string]string{"AGENTS_SANDBOX_DOCKER": "false"},
			want: options.DockerSetting{
				Enabled:  true,
				Explicit: true,
				Source:   "flag",
				Warnings: []string{"docker: on (flag); overrides docker: off (env)"},
			},
		},
		{
			name:   "docker flag overrides docker config",
			flags:  map[string]string{viperconfig.KeyDocker: "false"},
			config: map[string]any{viperconfig.KeyDocker: true},
			want: options.DockerSetting{
				Explicit: true,
				Source:   "flag",
				Warnings: []string{"docker: off (flag); overrides docker: on (config)"},
			},
		},
		{
			name:   "docker env overrides docker config",
			env:    map[string]string{"AGENTS_SANDBOX_DOCKER": "true"},
			config: map[string]any{viperconfig.KeyDocker: false},
			want: options.DockerSetting{
				Enabled:  true,
				Explicit: true,
				Source:   "env",
				Warnings: []string{"docker: on (env); overrides docker: off (config)"},
			},
		},
		{
			name:   "agreeing lower docker source emits no warning",
			flags:  map[string]string{viperconfig.KeyDocker: "true"},
			env:    map[string]string{"AGENTS_SANDBOX_DOCKER": "true"},
			config: map[string]any{viperconfig.KeyDocker: false},
			want: options.DockerSetting{
				Enabled:  true,
				Explicit: true,
				Source:   "flag",
				Warnings: []string{"docker: on (flag); overrides docker: off (config)"},
			},
		},
		{
			name:   "two lower differing docker sources warn in precedence order",
			flags:  map[string]string{viperconfig.KeyDocker: "true"},
			env:    map[string]string{"AGENTS_SANDBOX_DOCKER": "false"},
			config: map[string]any{viperconfig.KeyDocker: false},
			want: options.DockerSetting{
				Enabled:  true,
				Explicit: true,
				Source:   "flag",
				Warnings: []string{
					"docker: on (flag); overrides docker: off (env)",
					"docker: on (flag); overrides docker: off (config)",
				},
			},
		},
		{
			name:   "compose flag overrides compose config and implies docker",
			flags:  map[string]string{viperconfig.KeyDockerCompose: "true"},
			config: map[string]any{viperconfig.KeyDockerCompose: false},
			want: options.DockerSetting{
				Enabled:         true,
				Explicit:        true,
				Source:          "flag",
				Compose:         true,
				ComposeExplicit: true,
				ComposeSource:   "flag",
				Warnings: []string{
					"docker-compose: on (flag); overrides docker-compose: off (config)",
				},
			},
		},
		{
			name:   "compose flag false overrides compose config true",
			flags:  map[string]string{viperconfig.KeyDockerCompose: "false"},
			config: map[string]any{viperconfig.KeyDockerCompose: true},
			want: options.DockerSetting{
				ComposeExplicit: true,
				ComposeSource:   "flag",
				Warnings: []string{
					"docker-compose: off (flag); overrides docker-compose: on (config)",
				},
			},
		},
		{
			name:   "compose env overrides compose config",
			env:    map[string]string{"AGENTS_SANDBOX_DOCKER_COMPOSE": "true"},
			config: map[string]any{viperconfig.KeyDockerCompose: false},
			want: options.DockerSetting{
				Enabled:         true,
				Explicit:        true,
				Source:          "env",
				Compose:         true,
				ComposeExplicit: true,
				ComposeSource:   "env",
				Warnings: []string{
					"docker-compose: on (env); overrides docker-compose: off (config)",
				},
			},
		},
		{
			name:  "compose flag overrides compose env",
			flags: map[string]string{viperconfig.KeyDockerCompose: "true"},
			env:   map[string]string{"AGENTS_SANDBOX_DOCKER_COMPOSE": "false"},
			want: options.DockerSetting{
				Enabled:         true,
				Explicit:        true,
				Source:          "flag",
				Compose:         true,
				ComposeExplicit: true,
				ComposeSource:   "flag",
				Warnings: []string{
					"docker-compose: on (flag); overrides docker-compose: off (env)",
				},
			},
		},
		{
			name:   "compose conflict warning precedes cross-capability override warning",
			flags:  map[string]string{viperconfig.KeyDockerCompose: "true"},
			config: map[string]any{viperconfig.KeyDocker: false, viperconfig.KeyDockerCompose: false},
			want: options.DockerSetting{
				Enabled:         true,
				Explicit:        true,
				Source:          "flag",
				Compose:         true,
				ComposeExplicit: true,
				ComposeSource:   "flag",
				Warnings: []string{
					"docker-compose: on (flag); overrides docker-compose: off (config)",
					"docker-compose: on (flag); overrides docker: off (config)",
				},
			},
		},
		{
			name:   "agreeing docker sources emit no warning",
			flags:  map[string]string{viperconfig.KeyDocker: "true"},
			env:    map[string]string{"AGENTS_SANDBOX_DOCKER": "true"},
			config: map[string]any{viperconfig.KeyDocker: true},
			want: options.DockerSetting{
				Enabled:  true,
				Explicit: true,
				Source:   "flag",
			},
		},
		{
			name:  "docker and compose both on agree",
			flags: map[string]string{viperconfig.KeyDocker: "true", viperconfig.KeyDockerCompose: "true"},
			want: options.DockerSetting{
				Enabled:         true,
				Explicit:        true,
				Source:          "flag",
				Compose:         true,
				ComposeExplicit: true,
				ComposeSource:   "flag",
			},
		},
		{
			name:   "compose off does not conflict with docker on",
			flags:  map[string]string{viperconfig.KeyDocker: "true"},
			config: map[string]any{viperconfig.KeyDockerCompose: false},
			want: options.DockerSetting{
				Enabled:         true,
				Explicit:        true,
				Source:          "flag",
				ComposeExplicit: true,
				ComposeSource:   "config",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			isolateLauncherEnv(t)
			for name, value := range tc.env {
				t.Setenv(name, value)
			}
			if tc.config != nil {
				testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", tc.config)
			}
			cmd := newRunCommand()
			for name, value := range tc.flags {
				if err := cmd.Flags().Set(name, value); err != nil {
					t.Fatalf("set --%s: %v", name, err)
				}
			}
			r := mustResolver(t, cmd)
			got := ResolveDockerSetting(cmd, r.Config())
			assertDockerSetting(t, got, tc.want)
		})
	}
}

// A flag-only ResolveDockerSetting (nil config) resolves --docker-compose too,
// with the Compose-implies-Docker implication applied.
func TestResolveDockerSettingFlagOnlyCompose(t *testing.T) {
	cmd := newRunCommand()
	if err := cmd.Flags().Set(viperconfig.KeyDockerCompose, "true"); err != nil {
		t.Fatal(err)
	}
	got := ResolveDockerSetting(cmd, nil)
	assertDockerSetting(t, got, options.DockerSetting{
		Enabled:         true,
		Explicit:        true,
		Source:          "flag",
		Compose:         true,
		ComposeExplicit: true,
		ComposeSource:   "flag",
	})
}

// A literal Config (NewResolverWithConfig) has no source metadata: its values
// still reach the setting non-explicitly, with empty source labels.
func TestResolveDockerSettingLiteralConfig(t *testing.T) {
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{Docker: true, DockerCompose: true})
	got := ResolveDockerSetting(newRunCommand(), r.Config())
	assertDockerSetting(t, got, options.DockerSetting{
		Enabled: true,
		Compose: true,
	})
}

// A non-explicit literal Compose true still implies Docker on, without marking
// either capability explicit or inventing a source label.
func TestResolveDockerSettingLiteralComposeImpliesDocker(t *testing.T) {
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{DockerCompose: true})
	got := ResolveDockerSetting(newRunCommand(), r.Config())
	assertDockerSetting(t, got, options.DockerSetting{
		Enabled: true,
		Compose: true,
	})
}

// Explicit Docker false suppresses a non-explicit literal Compose true, since
// only an explicit Compose true overrides explicit Docker false.
func TestResolveDockerSettingLiteralComposeSuppressedByExplicitDockerOff(t *testing.T) {
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{DockerCompose: true})
	cmd := newRunCommand()
	if err := cmd.Flags().Set(viperconfig.KeyDocker, "false"); err != nil {
		t.Fatal(err)
	}
	got := ResolveDockerSetting(cmd, r.Config())
	assertDockerSetting(t, got, options.DockerSetting{
		Enabled:  false,
		Explicit: true,
		Source:   "flag",
		Compose:  false,
	})
}

// A config-provided agent name wins over the flag default.
func TestBuildAgentFromConfig(t *testing.T) {
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{Agent: "pi"})

	opts, err := Build(r.Config(), newRunCommand(), &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if opts.Agent != "pi" {
		t.Fatalf("Agent = %q; want pi from config", opts.Agent)
	}
}

// An explicitly empty --agent value is ignored rather than selecting an empty
// (unknown) agent.
func TestBuildEmptyAgentFlagIgnored(t *testing.T) {
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagAgent, ""); err != nil {
		t.Fatalf("set agent: %v", err)
	}
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{Agent: "pi"})

	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if opts.Agent != "pi" {
		t.Fatalf("Agent = %q; want pi (the empty flag is ignored)", opts.Agent)
	}
}

// The notify env override turns the channels on for an agent without a daemon
// too.
func TestBuildNotifyEnvAcceptedForAgentWithoutDaemon(t *testing.T) {
	t.Setenv(notifyEnvVar, "audio")
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagAgent, "pi"); err != nil {
		t.Fatalf("set agent: %v", err)
	}
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{})

	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil || opts.Notify.Audio != notify.AudioSystem {
		t.Fatalf("notify = %+v, %v; want the audio channel on", opts.Notify, err)
	}
}

// A config notify section with an empty audio mode resolves to audio off.
func TestBuildNotifyConfigEmptyAudioDefaultsOff(t *testing.T) {
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{Notify: viperconfig.NotifyConfig{
		Desktop: true,
	}})

	opts, err := Build(r.Config(), newRunCommand(), &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if opts.Notify.Audio != notify.AudioOff {
		t.Errorf("Notify.Audio = %q; want off for an unset config audio mode", opts.Notify.Audio)
	}
}

// A malformed notify env override error wraps its cause so callers can inspect
// it.
func TestBuildNotifyEnvErrorWrapsCause(t *testing.T) {
	t.Setenv(notifyEnvVar, "loud")
	var r *viperconfig.Resolver

	_, err := Build(r.Config(), newRunCommand(), &termiotest.Mock{})
	if err == nil {
		t.Fatal("expected error for invalid AGENTS_SANDBOX_NOTIFY value")
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("error %q does not wrap its cause", err)
	}
}

// An explicitly empty --notify value is ignored, leaving the env override in
// effect rather than erroring.
func TestBuildNotifyEmptyFlagIgnored(t *testing.T) {
	t.Setenv(notifyEnvVar, "audio")
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagNotify, ""); err != nil {
		t.Fatalf("set notify: %v", err)
	}
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{})

	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if opts.Notify.Audio != notify.AudioSystem {
		t.Errorf("Notify.Audio = %q; want the env override to survive an empty flag", opts.Notify.Audio)
	}
}

// ResolveMode maps the dry-run flag pair to the execution mode, with --dry-run
// subsuming --dry-run-vm.
func TestResolveModeFromFlags(t *testing.T) {
	cases := []struct {
		name     string
		dryRun   bool
		dryRunVM bool
		want     options.Mode
	}{
		{"full", false, false, options.ModeRun},
		{"skip vm", false, true, options.ModeSkipVM},
		{"preview subsumes skip vm", true, true, options.ModePreview},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd := &cobra.Command{}
			cmd.Flags().Bool(FlagDryRun, false, "")
			cmd.Flags().Bool(FlagDryRunVM, false, "")
			if tc.dryRun {
				_ = cmd.Flags().Set(FlagDryRun, "true")
			}
			if tc.dryRunVM {
				_ = cmd.Flags().Set(FlagDryRunVM, "true")
			}
			if got := ResolveMode(cmd); got != tc.want {
				t.Errorf("ResolveMode() = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestBuildReadyTimeouts pins that the two readiness-timeout config values
// reach RunOptions unchanged, so the vm package's resolvedReadyTimeout can act
// on them. Distinct values catch a swapped assignment.
func TestBuildReadyTimeouts(t *testing.T) {
	ui := &termiotest.Mock{}
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{
		DockerReadyTimeout: 90 * time.Second,
		DaemonReadyTimeout: 180 * time.Second,
	})
	cmd := newRunCommand()

	opts, err := Build(r.Config(), cmd, ui)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	if opts.DockerReadyTimeout != 90*time.Second {
		t.Errorf("DockerReadyTimeout = %v; want 90s", opts.DockerReadyTimeout)
	}
	if opts.DaemonReadyTimeout != 180*time.Second {
		t.Errorf("DaemonReadyTimeout = %v; want 180s", opts.DaemonReadyTimeout)
	}
}

func TestBuildCarriesImageRebuildFromConfig(t *testing.T) {
	isolateLauncherEnv(t)
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{
		Image: viperconfig.ImageConfig{Rebuild: "background"},
	})
	opts, err := Build(r.Config(), newRunCommand(), &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if opts.ImageRebuild != "background" {
		t.Errorf("opts.ImageRebuild = %q, want background from the config", opts.ImageRebuild)
	}
}

func TestBuildCarriesImageRebuildFromEnv(t *testing.T) {
	isolateLauncherEnv(t)
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_IMAGE_REBUILD", "now")
	cmd := newRunCommand()
	r, err := viperconfig.NewResolver(cmd, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	opts, err := Build(r.Config(), newRunCommand(), &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if opts.ImageRebuild != "now" {
		t.Errorf("opts.ImageRebuild = %q, want now from AGENTS_SANDBOX_IMAGE_REBUILD", opts.ImageRebuild)
	}
}

func TestBuildHomeVolumeOnImageChangeFromConfig(t *testing.T) {
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{
		HomeVolume: viperconfig.HomeVolumeConfig{OnImageChange: "ask"},
	})
	opts, err := Build(r.Config(), newRunCommand(), &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if opts.HomeVolumeOnImageChange != "ask" {
		t.Errorf("opts.HomeVolumeOnImageChange = %q, want ask from the config", opts.HomeVolumeOnImageChange)
	}
}

// invalidBoolFlagValue is a pflag.Value whose String is not a valid bool, so a
// changed flag carrying it exercises the parse-failure path.
type invalidBoolFlagValue struct{ raw string }

func (v *invalidBoolFlagValue) String() string   { return v.raw }
func (v *invalidBoolFlagValue) Set(string) error { return nil }
func (v *invalidBoolFlagValue) Type() string     { return "invalid-bool" }

func TestChangedBoolFlag(t *testing.T) {
	absent := &cobra.Command{Use: "absent"}
	if value, changed := changedBoolFlag(absent, viperconfig.KeyDocker); value || changed {
		t.Errorf("changedBoolFlag(absent) = (%v, %v), want (false, false)", value, changed)
	}

	unchanged := &cobra.Command{Use: "unchanged"}
	unchanged.Flags().Bool(viperconfig.KeyDocker, true, "")
	if value, changed := changedBoolFlag(unchanged, viperconfig.KeyDocker); value || changed {
		t.Errorf("changedBoolFlag(unchanged) = (%v, %v), want (false, false)", value, changed)
	}

	changedTrue := newRunCommand()
	if err := changedTrue.Flags().Set(viperconfig.KeyDocker, "true"); err != nil {
		t.Fatal(err)
	}
	if value, changed := changedBoolFlag(changedTrue, viperconfig.KeyDocker); !value || !changed {
		t.Errorf("changedBoolFlag(true) = (%v, %v), want (true, true)", value, changed)
	}

	changedFalse := newRunCommand()
	if err := changedFalse.Flags().Set(viperconfig.KeyDocker, "false"); err != nil {
		t.Fatal(err)
	}
	if value, changed := changedBoolFlag(changedFalse, viperconfig.KeyDocker); value || !changed {
		t.Errorf("changedBoolFlag(false) = (%v, %v), want (false, true)", value, changed)
	}

	parent := &cobra.Command{Use: "parent"}
	parent.PersistentFlags().Bool(viperconfig.KeyDocker, false, "")
	if err := parent.PersistentFlags().Set(viperconfig.KeyDocker, "true"); err != nil {
		t.Fatal(err)
	}
	child := &cobra.Command{Use: "child"}
	parent.AddCommand(child)
	if value, changed := changedBoolFlag(child, viperconfig.KeyDocker); !value || !changed {
		t.Errorf("changedBoolFlag(inherited true) = (%v, %v), want (true, true)", value, changed)
	}

	invalid := &cobra.Command{Use: "invalid"}
	invalid.Flags().Var(&invalidBoolFlagValue{raw: "not-a-bool"}, viperconfig.KeyDocker, "")
	if err := invalid.Flags().Set(viperconfig.KeyDocker, "set"); err != nil {
		t.Fatal(err)
	}
	if value, changed := changedBoolFlag(invalid, viperconfig.KeyDocker); value || !changed {
		t.Errorf("changedBoolFlag(invalid) = (%v, %v), want (false, true)", value, changed)
	}

	if value, changed := changedBoolFlag(nil, viperconfig.KeyDocker); value || changed {
		t.Errorf("changedBoolFlag(nil) = (%v, %v), want (false, false)", value, changed)
	}
}

func TestDockerSourceLabels(t *testing.T) {
	for _, tc := range []struct {
		source viperconfig.DockerSource
		want   string
	}{
		{source: viperconfig.DockerSourceNone, want: ""},
		{source: viperconfig.DockerSourceDockerFlag, want: "flag"},
		{source: viperconfig.DockerSourceDockerEnv, want: "env"},
		{source: viperconfig.DockerSourceDockerConfig, want: "config"},
		{source: viperconfig.DockerSource(99), want: ""},
	} {
		if got := dockerSourceLabel(tc.source); got != tc.want {
			t.Errorf("dockerSourceLabel(%d) = %q, want %q", tc.source, got, tc.want)
		}
	}
	for _, tc := range []struct {
		source viperconfig.ComposeSource
		want   string
	}{
		{source: viperconfig.ComposeSourceNone, want: ""},
		{source: viperconfig.ComposeSourceFlag, want: "flag"},
		{source: viperconfig.ComposeSourceEnv, want: "env"},
		{source: viperconfig.ComposeSourceConfig, want: "config"},
		{source: viperconfig.ComposeSource(99), want: ""},
	} {
		if got := composeSourceLabel(tc.source); got != tc.want {
			t.Errorf("composeSourceLabel(%d) = %q, want %q", tc.source, got, tc.want)
		}
	}
}

func TestApplyComposeImplication(t *testing.T) {
	for _, tc := range []struct {
		name        string
		setting     options.DockerSetting
		want        options.DockerSetting
		wantWarning []string
	}{
		{
			name: "compose off leaves enabled unchanged",
			setting: options.DockerSetting{
				Enabled: false, Explicit: true, Source: "flag",
				Compose: false, ComposeExplicit: true, ComposeSource: "config",
			},
			want: options.DockerSetting{
				Enabled: false, Explicit: true, Source: "flag",
				Compose: false, ComposeExplicit: true, ComposeSource: "config",
			},
		},
		{
			name: "explicit compose true overrides explicit docker off",
			setting: options.DockerSetting{
				Enabled: false, Explicit: true, Source: "config",
				Compose: true, ComposeExplicit: true, ComposeSource: "flag",
			},
			want: options.DockerSetting{
				Enabled: true, Explicit: true, Source: "flag",
				Compose: true, ComposeExplicit: true, ComposeSource: "flag",
			},
			wantWarning: []string{"docker-compose: on (flag); overrides docker: off (config)"},
		},
		{
			name: "explicit docker off clears non-explicit compose",
			setting: options.DockerSetting{
				Enabled: false, Explicit: true, Source: "flag",
				Compose: true, ComposeExplicit: false, ComposeSource: "config",
			},
			want: options.DockerSetting{
				Enabled: false, Explicit: true, Source: "flag",
				Compose: false, ComposeExplicit: false, ComposeSource: "config",
			},
		},
		{
			name: "explicit docker true keeps its own source",
			setting: options.DockerSetting{
				Enabled: true, Explicit: true, Source: "flag",
				Compose: true, ComposeExplicit: true, ComposeSource: "config",
			},
			want: options.DockerSetting{
				Enabled: true, Explicit: true, Source: "flag",
				Compose: true, ComposeExplicit: true, ComposeSource: "config",
			},
		},
		{
			name: "non-explicit compose true implies docker without marking explicit",
			setting: options.DockerSetting{
				Compose: true, ComposeExplicit: false, ComposeSource: "config",
			},
			want: options.DockerSetting{
				Enabled: true, Compose: true, ComposeExplicit: false, ComposeSource: "config",
			},
		},
		{
			name:    "compose false with no docker setting stays off",
			setting: options.DockerSetting{},
			want:    options.DockerSetting{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, warnings := applyComposeImplication(tc.setting)
			assertDockerSetting(t, got, tc.want)
			if !slices.Equal(warnings, tc.wantWarning) {
				t.Errorf("warnings = %v, want %v", warnings, tc.wantWarning)
			}
		})
	}
}

func TestDockerSourceWarnings(t *testing.T) {
	for _, tc := range []struct {
		name    string
		sources []viperconfig.DockerSourceValue
		want    []string
	}{
		{name: "empty", sources: nil, want: nil},
		{
			name:    "none source only",
			sources: []viperconfig.DockerSourceValue{{Source: viperconfig.DockerSourceNone, Value: true}},
			want:    nil,
		},
		{
			name: "lower sources supplied out of precedence order warn in order",
			sources: []viperconfig.DockerSourceValue{
				{Source: viperconfig.DockerSourceDockerConfig, Value: false},
				{Source: viperconfig.DockerSourceDockerEnv, Value: false},
				{Source: viperconfig.DockerSourceDockerFlag, Value: true},
			},
			want: []string{
				"docker: on (flag); overrides docker: off (env)",
				"docker: on (flag); overrides docker: off (config)",
			},
		},
		{
			name: "same precedence duplicate with differing value does not warn",
			sources: []viperconfig.DockerSourceValue{
				{Source: viperconfig.DockerSourceDockerFlag, Value: true},
				{Source: viperconfig.DockerSourceDockerFlag, Value: false},
			},
			want: nil,
		},
		{
			name: "lower source with equal value does not warn",
			sources: []viperconfig.DockerSourceValue{
				{Source: viperconfig.DockerSourceDockerFlag, Value: true},
				{Source: viperconfig.DockerSourceDockerEnv, Value: true},
			},
			want: nil,
		},
		{
			name: "lower source with differing value warns",
			sources: []viperconfig.DockerSourceValue{
				{Source: viperconfig.DockerSourceDockerFlag, Value: false},
				{Source: viperconfig.DockerSourceDockerEnv, Value: true},
			},
			want: []string{"docker: off (flag); overrides docker: on (env)"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := dockerSourceWarnings(tc.sources)
			if !slices.Equal(got, tc.want) {
				t.Errorf("dockerSourceWarnings(%+v) = %v, want %v", tc.sources, got, tc.want)
			}
		})
	}
}

func TestComposeSourceWarnings(t *testing.T) {
	for _, tc := range []struct {
		name    string
		sources []viperconfig.ComposeSourceValue
		want    []string
	}{
		{name: "empty", sources: nil, want: nil},
		{
			name:    "none source only",
			sources: []viperconfig.ComposeSourceValue{{Source: viperconfig.ComposeSourceNone, Value: true}},
			want:    nil,
		},
		{
			name: "lower sources supplied out of precedence order warn in order",
			sources: []viperconfig.ComposeSourceValue{
				{Source: viperconfig.ComposeSourceConfig, Value: false},
				{Source: viperconfig.ComposeSourceEnv, Value: false},
				{Source: viperconfig.ComposeSourceFlag, Value: true},
			},
			want: []string{
				"docker-compose: on (flag); overrides docker-compose: off (env)",
				"docker-compose: on (flag); overrides docker-compose: off (config)",
			},
		},
		{
			name: "same precedence duplicate with differing value does not warn",
			sources: []viperconfig.ComposeSourceValue{
				{Source: viperconfig.ComposeSourceFlag, Value: true},
				{Source: viperconfig.ComposeSourceFlag, Value: false},
			},
			want: nil,
		},
		{
			name: "lower source with equal value does not warn",
			sources: []viperconfig.ComposeSourceValue{
				{Source: viperconfig.ComposeSourceFlag, Value: true},
				{Source: viperconfig.ComposeSourceEnv, Value: true},
			},
			want: nil,
		},
		{
			name: "lower source with differing value warns",
			sources: []viperconfig.ComposeSourceValue{
				{Source: viperconfig.ComposeSourceFlag, Value: false},
				{Source: viperconfig.ComposeSourceEnv, Value: true},
			},
			want: []string{"docker-compose: off (flag); overrides docker-compose: on (env)"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := composeSourceWarnings(tc.sources)
			if !slices.Equal(got, tc.want) {
				t.Errorf("composeSourceWarnings(%+v) = %v, want %v", tc.sources, got, tc.want)
			}
		})
	}
}

// A resolver built from one command keeps its flag source layer even when the
// setting is resolved against another command with no changed flag.
func TestResolveDockerSettingKeepsConfigFlagSourceWithoutCommandFlag(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	isolateLauncherEnv(t)
	flagCmd := newRunCommand()
	if err := flagCmd.Flags().Set(viperconfig.KeyDocker, "true"); err != nil {
		t.Fatal(err)
	}
	if err := flagCmd.Flags().Set(viperconfig.KeyDockerCompose, "true"); err != nil {
		t.Fatal(err)
	}
	r := mustResolver(t, flagCmd)

	got := ResolveDockerSetting(newRunCommand(), r.Config())
	assertDockerSetting(t, got, options.DockerSetting{
		Enabled:         true,
		Explicit:        true,
		Source:          "flag",
		Compose:         true,
		ComposeExplicit: true,
		ComposeSource:   "flag",
	})
}

// The first equal-precedence source wins when the command's flag and the
// resolver snapshot both carry a flag source.
func TestResolveDockerSettingFirstEqualPrecedenceFlagWins(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	isolateLauncherEnv(t)
	flagCmd := newRunCommand()
	if err := flagCmd.Flags().Set(viperconfig.KeyDocker, "true"); err != nil {
		t.Fatal(err)
	}
	r := mustResolver(t, flagCmd)

	otherCmd := newRunCommand()
	if err := otherCmd.Flags().Set(viperconfig.KeyDocker, "false"); err != nil {
		t.Fatal(err)
	}
	got := ResolveDockerSetting(otherCmd, r.Config())
	assertDockerSetting(t, got, options.DockerSetting{
		Enabled:  false,
		Explicit: true,
		Source:   "flag",
	})
}

// explicit Docker on and explicit Compose on from distinct sources keep the
// Docker source label rather than being overwritten by the Compose source.
func TestResolveDockerSettingExplicitDockerOnKeepsSource(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	isolateLauncherEnv(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
		viperconfig.KeyDockerCompose: true,
	})
	cmd := newRunCommand()
	if err := cmd.Flags().Set(viperconfig.KeyDocker, "true"); err != nil {
		t.Fatal(err)
	}
	r := mustResolver(t, cmd)
	got := ResolveDockerSetting(cmd, r.Config())
	assertDockerSetting(t, got, options.DockerSetting{
		Enabled:         true,
		Explicit:        true,
		Source:          "flag",
		Compose:         true,
		ComposeExplicit: true,
		ComposeSource:   "config",
	})
}

// Explicit Docker off and explicit Compose off stay off with no warning.
func TestResolveDockerSettingBothExplicitOff(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	isolateLauncherEnv(t)
	cmd := newRunCommand()
	if err := cmd.Flags().Set(viperconfig.KeyDocker, "false"); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Flags().Set(viperconfig.KeyDockerCompose, "false"); err != nil {
		t.Fatal(err)
	}
	r := mustResolver(t, cmd)
	got := ResolveDockerSetting(cmd, r.Config())
	assertDockerSetting(t, got, options.DockerSetting{
		Enabled:         false,
		Explicit:        true,
		Source:          "flag",
		Compose:         false,
		ComposeExplicit: true,
		ComposeSource:   "flag",
	})
}

// The limit of an agent without session events is only worth saying when a
// channel is on for one.
func TestBuildExplainsNotifyLimitOnlyWhereItApplies(t *testing.T) {
	isolateLauncherEnv(t)
	for name, testCase := range map[string]struct{ agent, flag string }{
		"agent with a daemon":           {"opencode2", "on"},
		"agent reporting through hooks": {"claude-code", "on"},
		"codex":                         {"codex", "on"},
		"grok-build":                    {"grok-build", "on"},
		"kimi-code":                     {"kimi-code", "on"},
		"mistral-vibe":                  {"mistral-vibe", "on"},
		"qwen-code":                     {"qwen-code", "on"},
		"no channel":                    {"pi", "off"},
	} {
		t.Run(name, func(t *testing.T) {
			ui := &termiotest.Mock{}
			cmd := newRunCommand()
			if err := cmd.Flags().Set(FlagAgent, testCase.agent); err != nil {
				t.Fatalf("set agent: %v", err)
			}
			if err := cmd.Flags().Set(FlagNotify, testCase.flag); err != nil {
				t.Fatalf("set notify: %v", err)
			}
			var r *viperconfig.Resolver

			if _, err := Build(r.Config(), cmd, ui); err != nil {
				t.Fatalf("Build: %v", err)
			}

			if strings.Contains(strings.Join(ui.InfoCalls, "\n"), "only notify-send") {
				t.Errorf("info calls = %v", ui.InfoCalls)
			}
		})
	}
}
