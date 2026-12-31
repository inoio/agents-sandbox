package viperconfig

import (
	"time"

	"github.com/inoio/agents-sandbox/internal/homeconfig"
	"github.com/inoio/agents-sandbox/internal/notify"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
)

// Config holds launcher-level defaults that can be set in
// ~/.config/agents-sandbox/config.* and .agents-sandbox/config.*.
type Config struct {
	AutoPruneAge   time.Duration `mapstructure:"auto-prune-age"`
	ManualPruneAge time.Duration `mapstructure:"manual-prune-age"`
	Memory         string        `mapstructure:"memory"`
	TmpSize        string        `mapstructure:"tmp-size"`
	DiskSize       string        `mapstructure:"disk-size"`
	WorkspaceQuota string        `mapstructure:"workspace-quota"`
	Yes            bool          `mapstructure:"yes"`
	LogLevel       string        `mapstructure:"log-level"`
	Quiet          bool          `mapstructure:"quiet"`
	Agent          string        `mapstructure:"agent"`
	// Docker bakes the tool's Docker engine block into the runner image.
	Docker bool `mapstructure:"docker"`
	// DockerCompose installs the Docker Compose CLI plugin, implying Docker.
	DockerCompose bool  `mapstructure:"docker-compose"`
	CPUs          uint8 `mapstructure:"cpus"`
	// ImageCacheFrom and ImageCacheTo name the BuildKit build-cache sources and
	// targets the runner-image build uses (image-cache-from / image-cache-to).
	// Each holds one BuildKit cache spec per direction; empty means no entry. CI
	// sets them per event (main writes, PRs restore); local builds leave them
	// empty.
	ImageCacheFrom string `mapstructure:"image-cache-from"`
	ImageCacheTo   string `mapstructure:"image-cache-to"`
	// Image holds the runner-image rebuild policy.
	Image ImageConfig `mapstructure:"image"`
	// Workspace holds workspace-bind safety settings.
	Workspace WorkspaceConfig `mapstructure:"workspace"`
	// BuildCACertificates lists extra CA files the runner-image build trusts in
	// its tool stages. The sandbox's interception CA and any host CA bundle it
	// publishes are detected without configuration; these files cover a host
	// that intercepts TLS with its own CA. At build time each path must resolve
	// outside the host directory bound at /workspace, which the agent can modify;
	// an inside path is rejected. The installed trust and CA-only env do not reach
	// the final image, though a project body that copies the build context can
	// copy the public bundle file.
	BuildCACertificates []string `mapstructure:"build-ca-certificates"`
	// ProvisionHostConfig controls whether the agent's host config files are
	// copied into the VM (drop-in provisioning). Default false; provisioning is
	// an explicit opt-in.
	ProvisionHostConfig bool `mapstructure:"provision-host-config"`
	// OpenLinks lets processes in the VM open links on the host through the
	// xdg-open shim. Default true; false is the kill switch.
	OpenLinks bool `mapstructure:"open-links"`

	AutoStopOnActiveSessions  bool          `mapstructure:"auto-stop-on-active-sessions"`
	AutoStopTimeout           time.Duration `mapstructure:"auto-stop-timeout"`
	AutoStopMaxSessionRetries int           `mapstructure:"auto-stop-max-session-retries"`
	// autoStopOnActiveSessionsSet and autoStopMaxSessionRetriesSet record
	// whether the deprecated auto-stop keys were explicitly present at
	// resolution time, so an explicit false or 0 still warns.
	autoStopOnActiveSessionsSet  bool
	autoStopMaxSessionRetriesSet bool

	// MaxLifetime bounds a project VM's uptime since its last start; zero
	// means unlimited. It is applied at creation only (no reconfig).
	MaxLifetime time.Duration `mapstructure:"max-lifetime"`

	// NestedVirt enables guest KVM, so the project VM can run its own VMs (an
	// inner microsandbox). It is applied at creation only (no reconfig); a host
	// without nesting support fails the create.
	NestedVirt bool `mapstructure:"nested-virt"`

	// DockerReadyTimeout and DaemonReadyTimeout bound the in-VM Docker engine's
	// and the agent serve daemon's readiness waits. Zero uses the built-in
	// default (30s / 60s); a positive value overrides it for a slow host, such
	// as a nested guest.
	DockerReadyTimeout time.Duration `mapstructure:"docker-ready-timeout"`
	DaemonReadyTimeout time.Duration `mapstructure:"daemon-ready-timeout"`

	// Network holds the egress and TLS-interception policy. Profiles and
	// DNSServers have an env var and a flag; InterceptTLS and DisableStrict have
	// an env var; EgressAllow, EgressDeny, and TLSBypass are config-file-only.
	Network network.Policy `mapstructure:"network"`

	// Secrets holds secret-global settings that apply to every secret.
	Secrets Secrets `mapstructure:"secrets"`

	// Ports are user-published VM ports ("<port>" or "<host>:<guest>"), exposed
	// on the host loopback at VM creation.
	Ports []string `mapstructure:"ports"`
	// Mounts is excluded from viper.Unmarshal (mapstructure:"-") and decoded
	// from v.Get("mounts") instead: viper flattens dotted guest paths such as
	// /home/dev/.m2 into nested keys, which would corrupt the map keys.
	Mounts mounts.Mounts `mapstructure:"-"`
	// Home holds the per-layer home manifests from the config files' home:
	// key. It is decoded separately (not via viper.Unmarshal) so each layer
	// keeps its own directory for relative-source resolution.
	Home homeconfig.Layers `mapstructure:"-"`
	// hasHome reports whether any config file declared a home key.
	hasHome bool
	// ConfigSlug is the effective per-slug user config directory slug the
	// resolver was built with (empty when no per-slug scope was selected). It is
	// resolved at the run boundary, never read from a config file or env.
	ConfigSlug string `mapstructure:"-"`

	// dockerSources snapshots every explicit docker source layer present at
	// resolution time (highest precedence first), so the run/build boundary can
	// rank and compare layers. A present-but-false value is an explicit source.
	dockerSources []DockerSourceValue
	// composeSources snapshots every explicit docker-compose source layer
	// present at resolution time (highest precedence first).
	composeSources []ComposeSourceValue
	// agentNetworks holds each agent's agents.<agent>.network settings,
	// resolved across the config layers (NetworkFor).
	agentNetworks map[string]agentNetwork

	// Upgrade controls checking for and installing newer agents-sandbox
	// releases. Only Mode, Interval and Channel are settable via env.
	Upgrade UpgradeConfig `mapstructure:"upgrade"`
	// HomeVolume holds the home-volume settings.
	HomeVolume HomeVolumeConfig `mapstructure:"home-volume"`
	// MemoryAutogrow holds the opt-in mid-session memory-grow settings.
	MemoryAutogrow MemoryAutogrowConfig `mapstructure:"memory-autogrow"`
	// Notify holds the resolved notify config. It is decoded separately (not
	// via viper.Unmarshal) from dotted keys so the AGENTS_SANDBOX_NOTIFY env
	// override — the bare "notify" key — cannot collide with the nested
	// notify.desktop/audio/... keys.
	Notify NotifyConfig `mapstructure:"-"`
	// Experimental gates unstable features. Every field is off by default.
	Experimental ExperimentalConfig `mapstructure:"experimental"`
}

// Secrets holds secret-global launcher settings.
type Secrets struct {
	// Common holds settings shared by every secret.
	Common SecretCommon `mapstructure:"common"`
}

// SecretCommon holds settings that apply to every secret.
//
//exhaustruct:ignore
type SecretCommon struct {
	// AllowPlaceholderFor is the retired allow-placeholder-for key: every secret
	// now forwards its placeholder unchanged everywhere, so the value only
	// drives a deprecation warning. It stays config-file-only (no env var, no
	// flag) until its removal (see docs/deprecations.md).
	AllowPlaceholderFor []string `mapstructure:"allow-placeholder-for" env:"-"`
}

// NotifyConfig is the resolved notify setting for a session.
//
//exhaustruct:ignore
type NotifyConfig = notify.Config

// ImageConfig holds the runner-image settings.
type ImageConfig struct {
	// Rebuild selects how a stale runner image is handled on an eligible
	// reconnect: now, background, or ask. Unset means now; an explicitly
	// configured empty string fails validation.
	Rebuild string `mapstructure:"rebuild"`
}

// WorkspaceConfig holds the settings for binding a host directory at
// /workspace.
type WorkspaceConfig struct {
	// OnSensitiveBind is the action when the bind source overlaps a sensitive
	// host path: ask, allow, or deny. Empty means ask.
	OnSensitiveBind string `mapstructure:"on-sensitive-bind"`
}

// UpgradeConfig holds self-upgrade settings.
type UpgradeConfig struct {
	Mode     string        `mapstructure:"mode"`
	Interval time.Duration `mapstructure:"interval"`
	Channel  string        `mapstructure:"channel"`
}

// ExperimentalConfig holds opt-in, unstable feature switches. Every field is
// off by default; a key here gates a feature, it does not change one.
type ExperimentalConfig struct {
	// LearnMode enables the experimental first-run learning menu and `run
	// --setup`. `run --learn` and `config learn` work without it.
	LearnMode bool `mapstructure:"learn-mode"`
	// StrictConfigTransfer seeds and writes back the config of an agent with a
	// reviewed transfer policy through the strict config transfer instead of the
	// heuristic one. It takes effect only in learn mode: with LearnMode on, or in
	// a session started by `run --learn` and its review.
	StrictConfigTransfer bool `mapstructure:"strict-config-transfer"`
}

// HomeVolumeConfig holds the home-volume settings.
type HomeVolumeConfig struct {
	// OnImageChange answers the home-volume question when the runner image
	// changed: keep, migrate, reset, or ask (show the dialog). Empty means keep.
	OnImageChange string `mapstructure:"on-image-change"`
}

// MemoryAutogrowConfig holds the opt-in mid-session memory auto-grow settings.
type MemoryAutogrowConfig struct {
	// Enabled turns on the supervisor that grows the VM's live memory target
	// while the guest approaches its limit. Off by default.
	Enabled bool `mapstructure:"enabled"`
	// Max is the launcher-side auto-grow ceiling, distinct from the VM's boot
	// maximum: no grow targets above it. Empty derives memory + 50 %, rounded up
	// to a whole GiB.
	Max string `mapstructure:"max"`
}

// Resolver resolves launcher config with precedence flag > env > config > default.
type Resolver struct {
	cfg Config
	// slug is the config slug the resolver was built for (the CLI's
	// effectiveConfigSlug): the per-slug user config directory it reads is
	// keyed by it, and a config write must target the same slug.
	slug string
}

// ConfigLayer is one launcher-config source. The three file layers carry the
// directory a config file would live in and whether one exists there; the env
// and flag layers have no path.
type ConfigLayer struct {
	Name    string
	Path    string
	Present bool
}

// Config layer names, shown verbatim by `config paths`. Exported so the CLI can
// label the env and flag layers without duplicating the strings.
const (
	LayerNameGenericUserConfig = "generic user config"
	LayerNameGroupConfig       = "group config"
	LayerNamePerSlugUserConfig = "per-project user config"
	LayerNameProjectConfig     = "project config"
	LayerNameEnv               = "env"
	LayerNameFlags             = "flags"
)

const (
	strTrue                      = "true"
	keyAutoPruneAge              = "auto-prune-age"
	keyManualPruneAge            = "manual-prune-age"
	keyAutoStopOnActiveSessions  = "auto-stop-on-active-sessions"
	keyAutoStopTimeout           = "auto-stop-timeout"
	keyAutoStopMaxSessionRetries = "auto-stop-max-session-retries"
	keyMaxLifetime               = "max-lifetime"
	keyDockerReadyTimeout        = "docker-ready-timeout"
	keyDaemonReadyTimeout        = "daemon-ready-timeout"
	keyNetworkProfile            = "network.profile"
	keyNetworkDNSServers         = "network.dns-servers"
	keyNetworkInterceptTLS       = "network.intercept-tls"
	keyNetworkDisableStrict      = "network.disable-strict"
	// keyNetworkProxyPrefix names the network.proxy block; the four sub-keys are
	// composed from it so the block's name is written once.
	keyNetworkProxyPrefix      = "network.proxy"
	keyNetworkProxyProtocol    = keyNetworkProxyPrefix + ".protocol"
	keyNetworkProxyAddress     = keyNetworkProxyPrefix + ".address"
	keyNetworkProxyUsername    = keyNetworkProxyPrefix + ".username"
	keyNetworkProxyPasswordEnv = keyNetworkProxyPrefix + ".password-env"
	// tlsBypassKeyPrefix lets keyNetworkTLSBypass be composed from it rather than
	// written as a literal, so gosec G101 does not flag the sensitive name.
	tlsBypassKeyPrefix  = "network.tls-"
	keyNetworkTLSBypass = tlsBypassKeyPrefix + "bypass"
	keyPorts            = "ports"
	keyAgent            = "agent"
	// KeyDocker is the config key and CLI flag name for the docker capability.
	KeyDocker = "docker"
	// KeyDockerCompose is the config key and CLI flag name for the compose
	// capability.
	KeyDockerCompose = "docker-compose"
	// keyDind is the removed docker alias; a config file that still sets it is
	// rejected with a migration error.
	keyDind            = "dind"
	keyCPUs            = "cpus"
	keyQuiet           = "quiet"
	keyYes             = "yes"
	keyUpgradeMode     = "upgrade.mode"
	keyUpgradeInterval = "upgrade.interval"
	keyUpgradeChannel  = "upgrade.channel"
	// keyExperimentalLearnMode gates the experimental learn mode; it is derived
	// like any other key (env AGENTS_SANDBOX_EXPERIMENTAL_LEARN_MODE).
	keyExperimentalLearnMode = "experimental.learn-mode"
	// keyExperimentalStrictConfigTransfer opts into the strict config transfer
	// (env AGENTS_SANDBOX_EXPERIMENTAL_STRICT_CONFIG_TRANSFER).
	keyExperimentalStrictConfigTransfer = "experimental.strict-config-transfer"
	// KeyHomeVolumeOnImageChange answers the home-volume question on an image
	// change.
	KeyHomeVolumeOnImageChange = "home-volume.on-image-change"
	// KeyImageRebuild selects how a stale runner image is handled on an
	// eligible reconnect: now, background, or ask.
	KeyImageRebuild = "image.rebuild"
	// KeyWorkspaceOnSensitiveBind is the action when /workspace would bind a
	// sensitive host path: ask, allow, or deny.
	KeyWorkspaceOnSensitiveBind = "workspace.on-sensitive-bind"
	// configAnswerAsk is the shared dialog-answer value ask.
	configAnswerAsk = "ask"
	// keyMemoryAutogrowEnabled and keyMemoryAutogrowMax name the opt-in
	// mid-session memory auto-grow block.
	keyMemoryAutogrowEnabled = "memory-autogrow.enabled"
	keyMemoryAutogrowMax     = "memory-autogrow.max"
	keyProvisionHostConfig   = "provision-host-config"
	// KeyOpenLinks is the config key and CLI flag name for the open-links setting.
	KeyOpenLinks     = "open-links"
	keyNotifyDesktop = "notify.desktop"
	keyNotifyAudio   = "notify.audio"
	keyNotifyOnInput = "notify.on-input"
	keyNotifyOnDone  = "notify.on-done"
	keyNotifyOnError = "notify.on-error"
	// keyNotifyOnDoneSubagentsRunning and keyNotifyOnDoneCommandsRunning gate
	// the done alerts that leave work pending; both default false.
	keyNotifyOnDoneSubagentsRunning = "notify.on-done-subagents-running"
	keyNotifyOnDoneCommandsRunning  = "notify.on-done-commands-running"
)

// The env-var and CLI-flag key sets (envKeys, configBindKeys) are derived
// from the Config struct tags in configkeys.go.
