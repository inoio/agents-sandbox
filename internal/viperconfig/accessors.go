package viperconfig

import (
	"maps"
	"slices"
	"time"

	"github.com/inoio/agents-sandbox/internal/homeconfig"
	"github.com/inoio/agents-sandbox/internal/upgrade"
)

// Slug returns the config slug the resolver was built for. A config write must
// target this slug so it lands in a layer the resolver actually reads. A nil
// resolver reports an empty slug (the caller then falls back to its own).
func (r *Resolver) Slug() string {
	if r == nil {
		return ""
	}
	return r.slug
}

// DockerSource reports which explicit source the config's docker value came
// from, or DockerSourceNone when no explicit source is present. It carries the
// layer information the run and build paths need to fold their flags into the
// same precedence. Both docker reads live on Config, which Resolver.Config
// exposes: a Resolver wrapper for the same value would be test-only, and the
// resolver's any-typed context value hides that from the dead-code gate.
func (c Config) DockerSource() DockerSource {
	return EffectiveDockerSource(c.dockerSources...).Source
}

// DockerSources returns a copy of every explicit docker source layer captured
// at resolution time, highest precedence first.
func (c Config) DockerSources() []DockerSourceValue {
	return slices.Clone(c.dockerSources)
}

// LearnModeEnabled reports whether experimental.learn-mode is switched on.
// A nil or zero config is off.
func (c *Config) LearnModeEnabled() bool {
	return c != nil && c.Experimental.LearnMode
}

// DockerExplicit reports whether the config's docker value came from an
// explicit source, so it overrides any project-Dockerfile content signal.
func (c Config) DockerExplicit() bool { return len(c.dockerSources) > 0 }

// AutoStopOnActiveSessionsSet reports whether the deprecated
// auto-stop-on-active-sessions key was explicitly present at resolution time,
// regardless of its value.
func (c Config) AutoStopOnActiveSessionsSet() bool {
	return c.autoStopOnActiveSessionsSet
}

// AutoStopMaxSessionRetriesSet reports whether the deprecated
// auto-stop-max-session-retries key was explicitly present at resolution time,
// regardless of its value.
func (c Config) AutoStopMaxSessionRetriesSet() bool {
	return c.autoStopMaxSessionRetriesSet
}

func (r *Resolver) Yes() bool { return r.cfg.Yes }

func (r *Resolver) Quiet() bool { return r.cfg.Quiet }

func (r *Resolver) LogLevel() string { return r.cfg.LogLevel }

func (r *Resolver) Agent() string { return r.cfg.Agent }

func (r *Resolver) ProvisionHostConfig() bool { return r.cfg.ProvisionHostConfig }

func (r *Resolver) AutoPruneAge() time.Duration { return r.cfg.AutoPruneAge }

func (r *Resolver) ManualPruneAge() time.Duration { return r.cfg.ManualPruneAge }

// WorkspaceOnSensitiveBind returns the configured sensitive-bind policy,
// defaulting to ask when unset or when the resolver is nil.
func (r *Resolver) WorkspaceOnSensitiveBind() string {
	if r == nil || r.cfg.Workspace.OnSensitiveBind == "" {
		return configAnswerAsk
	}
	return r.cfg.Workspace.OnSensitiveBind
}

// Config returns a deep copy of the resolved launcher config, or nil when the
// resolver itself is nil. runoptions.Build treats a nil config as flag-only,
// with no config, env, or defaults applied. The copy owns its slices and maps,
// so a caller mutating the returned config cannot change later resolver reads.
func (r *Resolver) Config() *Config {
	if r == nil {
		return nil
	}
	return r.cfg.clone()
}

// clone returns a deep copy of the config, cloning its reference fields (the
// network policy and secret-common slices, mounts, and home layers) so the copy
// shares no mutable state with the original.
func (c Config) clone() *Config {
	out := c
	out.dockerSources = slices.Clone(c.dockerSources)
	out.composeSources = slices.Clone(c.composeSources)
	out.Ports = slices.Clone(c.Ports)
	out.Network.Profiles = slices.Clone(c.Network.Profiles)
	out.Network.EgressAllow = slices.Clone(c.Network.EgressAllow)
	out.Network.EgressDeny = slices.Clone(c.Network.EgressDeny)
	out.Network.DNSServers = slices.Clone(c.Network.DNSServers)
	out.Network.TLSBypass = slices.Clone(c.Network.TLSBypass)
	out.Secrets.Common.AllowPlaceholderFor = slices.Clone(c.Secrets.Common.AllowPlaceholderFor)
	out.Mounts = maps.Clone(c.Mounts)
	out.Home = slices.Clone(c.Home)
	for i := range out.Home {
		out.Home[i].Manifest = maps.Clone(c.Home[i].Manifest)
	}
	return &out
}

// UpgradeMode returns the configured upgrade mode, defaulting to prompt. An
// unparsable value (possible via NewResolverWithConfig, which skips
// validation) also falls back to prompt.
func (r *Resolver) UpgradeMode() upgrade.Mode {
	m, err := upgrade.ParseMode(r.cfg.Upgrade.Mode)
	if err != nil {
		return upgrade.ModePrompt
	}
	return m
}

// UpgradeChannel returns the configured release channel, defaulting to stable.
// An unparsable value (possible via NewResolverWithConfig, which skips
// validation) also falls back to stable.
func (r *Resolver) UpgradeChannel() upgrade.Channel {
	ch, err := upgrade.ParseChannel(r.cfg.Upgrade.Channel)
	if err != nil {
		return upgrade.ChannelStable
	}
	return ch
}

// UpgradeInterval returns the configured upgrade-check interval, defaulting to
// a day and never returning less than the rate-limit guard.
func (r *Resolver) UpgradeInterval() time.Duration {
	switch {
	case r.cfg.Upgrade.Interval <= 0:
		return upgrade.DefaultInterval
	case r.cfg.Upgrade.Interval < upgrade.MinInterval: // gomutants:disable CONDITIONALS_BOUNDARY reason="at Interval == MinInterval both this case and the default return MinInterval"
		return upgrade.MinInterval
	default:
		return r.cfg.Upgrade.Interval
	}
}

// Home returns the per-layer home manifests read from the config files' home:
// key, and whether any config file declared a home key.
func (r *Resolver) Home() (homeconfig.Layers, bool) {
	return r.cfg.Home, r.cfg.hasHome
}
