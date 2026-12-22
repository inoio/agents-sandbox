// Package runoptions resolves the shared run/shell options from a command's
// flags and the resolved launcher config, with precedence flag > env > config >
// default. ResolveDockerSetting is shared with the build command, so the two
// paths cannot resolve the docker capability differently.
package runoptions

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/notify"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/ports"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// Exported flag names that Build reads directly from the command.
const (
	FlagWorktree       = "worktree"
	FlagRebuild        = "rebuild"
	FlagNoRebuild      = "no-rebuild"
	FlagDryRun         = "dry-run"
	FlagDryRunVM       = "dry-run-vm"
	FlagServeOnly      = "serve-only"
	FlagLearn          = "learn"
	FlagSetup          = "setup"
	FlagRoot           = "root"
	FlagAgent          = "agent"
	FlagAgentVersion   = "agent-version"
	FlagNetwork        = "network"
	FlagDNSServers     = "dns"
	FlagProxy          = "proxy"
	FlagPort           = "port"
	FlagNotify         = "notify"
	FlagMemory         = "memory"
	FlagDiskSize       = "disk-size"
	FlagWorkspaceQuota = "workspace-quota"
	FlagTmpSize        = "tmp-size"
	// FlagOpenLinks is the --open-links flag name, shared with the config key.
	FlagOpenLinks = viperconfig.KeyOpenLinks
	// FlagNestedVirt is the --nested-virt flag name, shared with the config key.
	FlagNestedVirt = "nested-virt"
)

// defaultAgentName is the fallback agent used when --agent is not provided.
const defaultAgentName = agent.DefaultAgentName

// LearnGateMessage is the refusal when an experimental learn surface is used
// while the gate is off. It names both the env var and the config key, so a user
// who typed --learn knows exactly how to opt in.
const LearnGateMessage = "learn mode is experimental and off by default; " +
	"set AGENTS_SANDBOX_EXPERIMENTAL_LEARN_MODE=true or experimental.learn-mode: true"

// notifyEnvVar is the environment variable override for --notify.
const notifyEnvVar = viperconfig.EnvPrefix + "_NOTIFY"

// notifyEnvOverride returns the effective --notify environment override and the
// variable name it came from, or two empty strings when it is unset.
func notifyEnvOverride() (string, string) {
	if v := os.Getenv(notifyEnvVar); v != "" {
		return v, notifyEnvVar
	}
	return "", ""
}

// applyExperimentalGates copies the resolved experimental switches into opts.
func applyExperimentalGates(cfg *viperconfig.Config, opts *options.RunOptions) {
	opts.LearnModeEnabled = cfg.LearnModeEnabled()
	opts.StrictConfigTransferEnabled = cfg.Experimental.StrictConfigTransfer
}

// applyImageSettings copies the runner-image build settings into opts.
func applyImageSettings(cfg *viperconfig.Config, opts *options.RunOptions) {
	opts.CacheFrom = SingleCacheEntry(cfg.ImageCacheFrom)
	opts.CacheTo = SingleCacheEntry(cfg.ImageCacheTo)
	opts.ImageRebuild = cfg.Image.Rebuild
	opts.BuildCACertificates = cfg.BuildCACertificates
}

// Build resolves the shared run/shell options from the command's flags and the
// resolved launcher config, with precedence flag > env > config > default. A
// nil config resolves the options from the command's flags alone, still applying
// the agent default and the notify env override but leaving the config-derived
// fields (policy, sizes, mounts, provisioning) at their zero values.
func Build(cfg *viperconfig.Config, cmd *cobra.Command, ui termio.Logger) (options.RunOptions, error) {
	opts, err := resolveFlags(cmd)
	if err != nil {
		return options.RunOptions{}, err
	}

	a, err := resolveAgentAndValidate(cfg, cmd, &opts)
	if err != nil {
		return options.RunOptions{}, err
	}
	opts.ResolvedAgent = a
	opts.RelaunchFlags = relaunchFlags(cmd)

	if err = resolveNotify(cfg, cmd, ui, &opts, a); err != nil {
		return options.RunOptions{}, err
	}

	if cfg != nil {
		opts.CPUs = cfg.CPUs
		opts.Memory = cfg.Memory
		opts.TmpSize = cfg.TmpSize
		opts.DiskSize = cfg.DiskSize
		opts.WorkspaceQuota = cfg.WorkspaceQuota
		opts.MemoryAutogrowEnabled = cfg.MemoryAutogrow.Enabled
		opts.MemoryAutogrowMax = cfg.MemoryAutogrow.Max
		opts.IdleTimeout = cfg.AutoStopTimeout
		opts.MaxLifetime = cfg.MaxLifetime
		opts.NestedVirt = cfg.NestedVirt
		opts.DockerReadyTimeout = cfg.DockerReadyTimeout
		opts.DaemonReadyTimeout = cfg.DaemonReadyTimeout
		opts.Mounts, err = mounts.ResolveBindMounts(cfg.Mounts)
		if err != nil {
			return options.RunOptions{}, err
		}
		provisionHostConfig := cfg.ProvisionHostConfig
		opts.ProvisionHostConfig = &provisionHostConfig
		opts.OpenLinks = cfg.OpenLinks
		applyExperimentalGates(cfg, &opts)
		opts.HomeVolumeOnImageChange = cfg.HomeVolume.OnImageChange
		opts.AllowPlaceholderFor = cfg.Secrets.Common.AllowPlaceholderFor
		applyImageSettings(cfg, &opts)
		opts.ConfigSlug = cfg.ConfigSlug
		warnDeprecatedAutoStopKeys(cfg, ui)
	} else {
		opts.OpenLinks, _ = cmd.Flags().GetBool(FlagOpenLinks)
		opts.NestedVirt, _ = cmd.Flags().GetBool(FlagNestedVirt)
	}

	opts.Docker = ResolveDockerSetting(cmd, cfg)

	if err := resolveNetwork(cfg, cmd, &opts); err != nil {
		return options.RunOptions{}, err
	}

	if err := resolvePorts(cfg, cmd, &opts); err != nil {
		return options.RunOptions{}, err
	}

	if err := resolveSizes(&opts); err != nil {
		return options.RunOptions{}, err
	}

	// The experimental notice is informational, so it is emitted only once all
	// validation has passed: an invalid invocation errors without first printing
	// the info line.
	if a.Profile.Experimental() {
		ui.Infof("%s is experimental — not well tested with agents-sandbox", a.Profile.Name())
	}
	if deprecated, ok := a.Profile.(agent.Deprecated); ok {
		d := deprecated.Deprecation()
		ui.Warnf(
			"%s is deprecated and will be removed in %s — use %s",
			a.Profile.Name(),
			d.Removal,
			d.Replacement,
		)
	}

	return opts, nil
}

// warnDeprecatedAutoStopKeys warns once for each auto-stop key that no longer
// affects session teardown; both remain accepted no-op keys until 0.10.0.
// Presence, not value, decides: an explicit false or 0 still warns.
func warnDeprecatedAutoStopKeys(cfg *viperconfig.Config, ui termio.Logger) {
	if cfg.AutoStopOnActiveSessionsSet() {
		ui.Warnf("auto-stop-on-active-sessions is deprecated and has no effect; it is eligible for removal in 0.10.0")
	}
	if cfg.AutoStopMaxSessionRetriesSet() {
		ui.Warnf("auto-stop-max-session-retries is deprecated and has no effect; it is eligible for removal in 0.10.0")
	}
}

// SingleCacheEntry wraps a configured BuildKit cache spec into the one-element
// slice a build carries. A single spec stays one entry: the config value is a
// string (one spec per direction), and splitting it on commas would break a spec
// such as "type=gha,scope=runner-image,mode=max". Empty means no entry. It is
// exported because the standalone build command resolves the cache keys the same
// way the run path does.
func SingleCacheEntry(value string) []string {
	if value == "" {
		return nil
	}
	return []string{value}
}

// ResolveDockerSetting returns the effective docker and docker-compose setting
// for cmd's changed flags folded over cfg, the resolved launcher config, through
// the shared explicit-source precedence. Both the run/shell path (Build) and the
// build command resolve the setting here, so the two cannot drift. A nil config
// leaves the flag results (or zero) in place, so flags are not dropped in
// flag-only runs. Divergences between explicit layers and between Compose-true
// and Docker-false are reported in Warnings rather than resolved silently.
func ResolveDockerSetting(cmd *cobra.Command, cfg *viperconfig.Config) options.DockerSetting {
	dockerSources := collectDockerSources(cmd, cfg)
	composeSources := collectComposeSources(cmd, cfg)
	dockerWinner := viperconfig.EffectiveDockerSource(dockerSources...)
	composeWinner := viperconfig.EffectiveComposeSource(composeSources...)

	setting := resolveExplicitSetting(cfg, dockerWinner, composeWinner)
	var warnings []string
	warnings = append(warnings, dockerSourceWarnings(dockerSources)...)
	warnings = append(warnings, composeSourceWarnings(composeSources)...)
	var implicationWarnings []string
	setting, implicationWarnings = applyComposeImplication(setting)
	warnings = append(warnings, implicationWarnings...)
	setting.Warnings = warnings
	return setting
}

// collectDockerSources combines cmd's changed --docker flag with every explicit
// docker source layer cfg captured, without duplicating the flag layer.
func collectDockerSources(
	cmd *cobra.Command,
	cfg *viperconfig.Config,
) []viperconfig.DockerSourceValue {
	sources := changedDockerFlagSources(cmd)
	if cfg == nil {
		return sources
	}
	return append(sources, cfg.DockerSources()...)
}

// collectComposeSources combines cmd's changed --docker-compose flag with every
// explicit compose source layer cfg captured, without duplicating the flag
// layer.
func collectComposeSources(
	cmd *cobra.Command,
	cfg *viperconfig.Config,
) []viperconfig.ComposeSourceValue {
	sources := changedComposeFlagSources(cmd)
	if cfg == nil {
		return sources
	}
	return append(sources, cfg.ComposeSources()...)
}

// resolveExplicitSetting fills the non-implication fields from each capability's
// winning explicit source, or from cfg's non-explicit value when no source is
// present (so literal configs and flag-only runs still resolve).
func resolveExplicitSetting(
	cfg *viperconfig.Config,
	dockerWinner viperconfig.DockerSourceValue,
	composeWinner viperconfig.ComposeSourceValue,
) options.DockerSetting {
	var setting options.DockerSetting
	if dockerWinner.Source != viperconfig.DockerSourceNone {
		setting.Enabled = dockerWinner.Value
		setting.Explicit = true
		setting.Source = dockerSourceLabel(dockerWinner.Source)
	} else if cfg != nil {
		// No explicit source: a config value that is set but not explicit still
		// reaches the boundary with Explicit false, so the project Dockerfile's
		// content signals decide.
		setting.Enabled = cfg.Docker
	}
	if composeWinner.Source != viperconfig.ComposeSourceNone {
		setting.Compose = composeWinner.Value
		setting.ComposeExplicit = true
		setting.ComposeSource = composeSourceLabel(composeWinner.Source)
	} else if cfg != nil {
		setting.Compose = cfg.DockerCompose
	}
	return setting
}

// applyComposeImplication enforces "effective Compose on implies effective
// Docker on" and returns the Compose-overrides-Docker-false warning when Docker
// was explicitly off. It works from the resolved Enabled/Compose values, so
// non-explicit settings (such as NewResolverWithConfig literals) obey the same
// invariants; Explicit/Source are marked only when an explicit source drove the
// result.
func applyComposeImplication(setting options.DockerSetting) (options.DockerSetting, []string) {
	if setting.Explicit && !setting.Enabled {
		if setting.ComposeExplicit && setting.Compose {
			warning := fmt.Sprintf(
				"docker-compose: on (%s); overrides docker: off (%s)",
				setting.ComposeSource,
				setting.Source,
			)
			setting.Enabled = true
			setting.Source = setting.ComposeSource
			return setting, []string{warning}
		}
		// Explicit Docker false suppresses non-explicit Compose; only explicit
		// Compose true overrides it above.
		if !setting.ComposeExplicit {
			setting.Compose = false
		}
		return setting, nil
	}
	if !setting.Compose {
		return setting, nil
	}
	setting.Enabled = true
	if setting.ComposeExplicit && !setting.Explicit {
		setting.Explicit = true
		setting.Source = setting.ComposeSource
	}
	return setting, nil
}

// changedDockerFlagSources lists the changed --docker flag on cmd with the value
// it carries.
func changedDockerFlagSources(cmd *cobra.Command) []viperconfig.DockerSourceValue {
	value, changed := changedBoolFlag(cmd, viperconfig.KeyDocker)
	if !changed {
		return nil
	}
	return []viperconfig.DockerSourceValue{{
		Source: viperconfig.DockerSourceDockerFlag, Value: value,
	}}
}

// changedComposeFlagSources lists the changed --docker-compose flag on cmd with
// the value it carries.
func changedComposeFlagSources(cmd *cobra.Command) []viperconfig.ComposeSourceValue {
	value, changed := changedBoolFlag(cmd, viperconfig.KeyDockerCompose)
	if !changed {
		return nil
	}
	return []viperconfig.ComposeSourceValue{{
		Source: viperconfig.ComposeSourceFlag, Value: value,
	}}
}

func changedBoolFlag(cmd *cobra.Command, name string) (bool, bool) {
	if cmd == nil {
		return false, false
	}
	flag := cmd.Flags().Lookup(name)
	if flag == nil {
		flag = cmd.InheritedFlags().Lookup(name)
	}
	if flag == nil || !flag.Changed {
		return false, false
	}
	// An unparsable value resolves as an explicit false, matching ParseBool's
	// error return.
	value, _ := strconv.ParseBool(flag.Value.String())
	return value, true
}

func dockerSourceLabel(source viperconfig.DockerSource) string {
	switch source {
	case viperconfig.DockerSourceNone:
		return ""
	case viperconfig.DockerSourceDockerFlag:
		return "flag"
	case viperconfig.DockerSourceDockerEnv:
		return "env"
	case viperconfig.DockerSourceDockerConfig:
		return "config"
	default:
		return ""
	}
}

func composeSourceLabel(source viperconfig.ComposeSource) string {
	switch source {
	case viperconfig.ComposeSourceNone:
		return ""
	case viperconfig.ComposeSourceFlag:
		return "flag"
	case viperconfig.ComposeSourceEnv:
		return "env"
	case viperconfig.ComposeSourceConfig:
		return "config"
	default:
		return ""
	}
}

func stateLabel(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// dockerSourceWarnings reports each lower-precedence explicit docker layer whose
// value differs from the winning one, in source-precedence order.
func dockerSourceWarnings(sources []viperconfig.DockerSourceValue) []string {
	winner := viperconfig.EffectiveDockerSource(sources...)
	ordered := slices.Clone(sources)
	slices.SortStableFunc(ordered, func(a, b viperconfig.DockerSourceValue) int {
		return int(a.Source) - int(b.Source)
	})
	var warnings []string
	for _, source := range ordered {
		if source.Source <= winner.Source || source.Value == winner.Value {
			continue
		}
		warnings = append(warnings, fmt.Sprintf(
			"docker: %s (%s); overrides docker: %s (%s)",
			stateLabel(winner.Value),
			dockerSourceLabel(winner.Source),
			stateLabel(source.Value),
			dockerSourceLabel(source.Source),
		))
	}
	return warnings
}

// composeSourceWarnings reports each lower-precedence explicit compose layer
// whose value differs from the winning one, in source-precedence order.
func composeSourceWarnings(sources []viperconfig.ComposeSourceValue) []string {
	winner := viperconfig.EffectiveComposeSource(sources...)
	ordered := slices.Clone(sources)
	slices.SortStableFunc(ordered, func(a, b viperconfig.ComposeSourceValue) int {
		return int(a.Source) - int(b.Source)
	})
	var warnings []string
	for _, source := range ordered {
		if source.Source <= winner.Source || source.Value == winner.Value {
			continue
		}
		warnings = append(warnings, fmt.Sprintf(
			"docker-compose: %s (%s); overrides docker-compose: %s (%s)",
			stateLabel(winner.Value),
			composeSourceLabel(winner.Source),
			stateLabel(source.Value),
			composeSourceLabel(source.Source),
		))
	}
	return warnings
}

// resolveFlags reads the direct-run flags off the command and returns the
// starting RunOptions, resolving the worktree spec.
func resolveFlags(cmd *cobra.Command) (options.RunOptions, error) {
	opts := options.RunOptions{}
	rawWorktree, _ := cmd.Flags().GetString(FlagWorktree)
	worktree, err := options.ResolveWorktreeSpec(rawWorktree)
	if err != nil {
		return options.RunOptions{}, err
	}
	opts.Worktree = worktree
	opts.Rebuild, _ = cmd.Flags().GetBool(FlagRebuild)
	opts.NoRebuild, _ = cmd.Flags().GetBool(FlagNoRebuild)
	opts.AgentVersion, _ = cmd.Flags().GetString(FlagAgentVersion)
	opts.ServeOnly, _ = cmd.Flags().GetBool(FlagServeOnly)
	opts.Learn, _ = cmd.Flags().GetBool(FlagLearn)
	opts.Setup, _ = cmd.Flags().GetBool(FlagSetup)
	if cmd.Flags().Lookup(FlagRoot) != nil {
		opts.Root, _ = cmd.Flags().GetBool(FlagRoot)
	}
	for _, name := range []string{FlagMemory, FlagDiskSize, FlagWorkspaceQuota, FlagTmpSize} {
		if flag := cmd.Flags().Lookup(name); flag != nil && flag.Changed {
			opts.ExplicitFlags = append(opts.ExplicitFlags, name)
		}
	}
	return opts, nil
}

// ResolveMode reports the execution mode the command's dry-run flags select.
// --dry-run implies --dry-run-vm, so it maps to the preview mode alone.
func ResolveMode(cmd *cobra.Command) options.Mode {
	if dryRun, _ := cmd.Flags().GetBool(FlagDryRun); dryRun {
		return options.ModePreview
	}
	if dryRunVM, _ := cmd.Flags().GetBool(FlagDryRunVM); dryRunVM {
		return options.ModeSkipVM
	}
	return options.ModeRun
}

// resolveAgentAndValidate resolves the agent (default > config > flag),
// rejecting unknown names and unsupported --worktree/--serve-only combinations,
// and returns the validated profile and its resolved capabilities.
func resolveAgentAndValidate(
	cfg *viperconfig.Config,
	cmd *cobra.Command,
	opts *options.RunOptions,
) (agent.Resolved, error) {
	opts.Agent = defaultAgentName
	if cfg != nil && cfg.Agent != "" {
		opts.Agent = cfg.Agent
	}
	if name, _ := cmd.Flags().GetString(FlagAgent); name != "" && cmd.Flags().Changed(FlagAgent) {
		opts.Agent = name
	}
	if !slices.Contains(agent.Names(), opts.Agent) {
		return agent.Resolved{}, agent.SelectionError(opts.Agent)
	}
	a, _ := agent.Lookup(opts.Agent)
	resolved := agent.Resolve(a)
	if opts.Worktree.Name != "" {
		if resolved.Worktree == nil {
			return agent.Resolved{}, fmt.Errorf("--worktree is not supported by agent %q", a.Name())
		}
	}
	if opts.ServeOnly {
		if resolved.Daemon == nil {
			return agent.Resolved{}, fmt.Errorf("--serve-only is not supported by agent %q", a.Name())
		}
	}
	// A learning session attaches a TUI (the after-run runs at teardown), so it
	// cannot serve without attaching.
	if opts.Learn && opts.ServeOnly {
		return agent.Resolved{}, errors.New("--learn and --serve-only cannot be combined")
	}
	// The learn surface is gated off by default: refuse before any sandbox work,
	// including the --dry-run preview (the whole surface is unavailable, so
	// previewing it would mislead).
	if opts.Learn && !cfg.LearnModeEnabled() {
		return agent.Resolved{}, errors.New(LearnGateMessage)
	}
	return resolved, nil
}

// resolveNotify resolves the effective notify config (flag > env > config),
// then validates agent support, warning or failing for agents without a daemon.
// It reads the run's already-resolved capabilities instead of re-looking-up the
// agent.
func resolveNotify(
	cfg *viperconfig.Config,
	cmd *cobra.Command,
	ui termio.Logger,
	opts *options.RunOptions,
	a agent.Resolved,
) error {
	nc, err := resolveNotifyConfig(cfg, cmd)
	if err != nil {
		return err
	}
	opts.Notify = nc
	if nc.Active() {
		if a.Daemon == nil {
			if override, _ := notifyEnvOverride(); cmd.Flags().Changed(FlagNotify) || override != "" {
				return fmt.Errorf(
					"--notify is not supported by agent %q (no daemon/event stream)",
					a.Profile.Name(),
				)
			}
			ui.Warnf("notifications not supported by agent %q (no daemon/event stream); ignoring", a.Profile.Name())
			opts.Notify = notify.DefaultConfig()
		}
	}
	return nil
}

// resolveNotifyConfig resolves the effective notify config with precedence
// flag > env > config, then validates the value.
func resolveNotifyConfig(cfg *viperconfig.Config, cmd *cobra.Command) (notify.Config, error) {
	resolved := notify.DefaultConfig()
	if cfg != nil {
		resolved = cfg.Notify
		if resolved.Audio == "" {
			resolved.Audio = notify.AudioOff
		}
	}
	if raw, name := notifyEnvOverride(); raw != "" {
		override, err := notify.ParseOverride(raw)
		if err != nil {
			return notify.Config{}, fmt.Errorf("%s: %w", name, err)
		}
		resolved = notify.ApplyOverride(resolved, override)
	}
	// The --notify flag defaults to the empty string, so a non-empty value
	// implies it was set; an explicit empty value is ignored.
	if raw, _ := cmd.Flags().GetString(FlagNotify); raw != "" {
		override, err := notify.ParseOverride(raw)
		if err != nil {
			return notify.Config{}, err
		}
		resolved = notify.ApplyOverride(resolved, override)
	}
	return resolved, nil
}

// resolveNetwork resolves the egress policy: the --network flag wins over the
// resolved config for the profile, --dns replaces the DNS servers, and --proxy
// replaces the whole network.proxy block. The run's agent gets its own
// agents.<agent>.network settings (viperconfig.Config.NetworkFor). The
// config-file-only lists (egress-allow, egress-deny, tls-bypass) survive a
// --network override, since the flag names only the profile.
func resolveNetwork(cfg *viperconfig.Config, cmd *cobra.Command, opts *options.RunOptions) error {
	if cfg != nil {
		opts.Network = cfg.NetworkFor(opts.Agent).Effective()
	}
	if raw, _ := cmd.Flags().GetStringSlice(FlagNetwork); len(raw) > 0 {
		profiles, err := network.ParseProfiles(raw)
		if err != nil {
			return err
		}
		opts.Network.Profiles = profiles
	}
	if dns, _ := cmd.Flags().GetStringSlice(FlagDNSServers); len(dns) > 0 {
		opts.Network.DNSServers = dns
	}
	// --proxy replaces the whole network.proxy block: the one-off endpoint
	// supplies both protocol and address, and a different endpoint's credentials
	// cannot legitimately carry over, so ParseProxy leaves them empty.
	if raw, _ := cmd.Flags().GetString(FlagProxy); raw != "" {
		proxy, err := network.ParseProxy(raw)
		if err != nil {
			return fmt.Errorf("--proxy: %w", err)
		}
		opts.Network.Proxy = *proxy
	}
	// The flags reach here unvalidated (unlike the env/config path, which
	// viperconfig validates at load), so validate the resolved policy before it
	// reaches any VM work.
	if err := opts.Network.Validate(); err != nil {
		return err
	}
	return nil
}

// resolvePorts resolves the user-published ports: the --port flag wins over
// the resolved config's ports (config file or AGENTS_SANDBOX_PORTS env).
func resolvePorts(cfg *viperconfig.Config, cmd *cobra.Command, opts *options.RunOptions) error {
	var specs []string
	if cfg != nil {
		specs = cfg.Ports
	}
	if flag := cmd.Flags().Lookup(FlagPort); flag != nil && flag.Changed {
		specs, _ = cmd.Flags().GetStringSlice(FlagPort)
	}
	mappings, err := ports.ParsePortMappings(specs)
	if err != nil {
		return err
	}
	opts.Ports = mappings
	return nil
}

// resolveSizes validates the resolved memory, tmp-size, disk-size,
// workspace-quota, and memory-autogrow.max specs against the shared size
// contract. It runs after the flag > env > config merge, so a bad flag is caught
// the same as a bad config value, and it is the only size validation:
// viperconfig.validate sees only the config-file layer and would miss a flag.
func resolveSizes(opts *options.RunOptions) error {
	return options.ValidateSizes(
		opts.Memory,
		opts.TmpSize,
		opts.DiskSize,
		opts.WorkspaceQuota,
		opts.MemoryAutogrowMax,
	)
}
