package options

import (
	"context"
	"slices"
	"time"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/notify"
	"github.com/inoio/agents-sandbox/internal/sandbox/lifecycle"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/ports"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// DockerSetting is the resolved docker and docker-compose capabilities: whether
// each is on, whether that value came from an explicit config/flag/env setting
// (and therefore overrides any project-Dockerfile content signal), and which
// source supplied it. Enablement consults Enabled/Compose only when the matching
// Explicit field is true; without an explicit source the project Dockerfile's
// content signals decide. Effective Compose on always implies effective Docker
// on, and explicit Compose true overrides explicit Docker false.
type DockerSetting struct {
	Enabled  bool
	Explicit bool
	Source   string // "", "flag", "env", "config"
	Compose  bool
	// ComposeExplicit reports whether Compose came from an explicit setting.
	ComposeExplicit bool
	ComposeSource   string // "", "flag", "env", "config"
	// Warnings holds deterministic explicit-source divergence warnings.
	Warnings []string
}

// AssessedWorkspaceBind is the /workspace bind root the preflight assessed
// under workspace.on-sensitive-bind.
type AssessedWorkspaceBind struct {
	BindRoot string
}

// RunOptions controls sandbox lifecycle and configuration.
type RunOptions struct {
	Worktree WorktreeSpec
	Memory   string
	TmpSize  string
	DiskSize string
	Root     bool
	Args     []string
	// RelaunchFlags spells the launcher flags set on the command line, so the
	// host command printed to continue the session starts the same VM.
	RelaunchFlags []string
	// Agent selects the coding-agent profile for this session. Empty resolves
	// to the default agent via agent.Lookup.
	Agent string
	// ResolvedAgent is the selected profile and the capabilities the run
	// consumes, resolved once at the run boundary (runoptions.Build). Never set
	// from config or flags.
	ResolvedAgent agent.Resolved
	// ConfigSlug is the effective per-slug user config slug the launcher config
	// was resolved with, carried so later stages can rebuild the per-slug config
	// scope. It is resolved at the CLI boundary from project identity and carried
	// on the resolved config; it is not a config key or a CLI flag, mirroring
	// ResolvedAgent.
	ConfigSlug string
	// NotImportedReport is the first-run setup's list of what stayed on the
	// host, shown again when the session ends. Never set from config or flags.
	NotImportedReport string
	// WorkspaceBind, when non-nil, is the preflight's sensitive-bind assessment.
	// prepare re-resolves the identity and refuses a bind root that moved after
	// preflight (for example a .git change during runtime preparation), so an
	// unassessed path is never mounted. It is resolved at the CLI boundary and
	// never set from config or flags.
	WorkspaceBind *AssessedWorkspaceBind
	IdleTimeout   time.Duration
	// MaxLifetime bounds a project VM's uptime since its last start; zero
	// means unlimited. It is a create-time option, not compared against a live
	// VM by reconfig.
	MaxLifetime time.Duration
	CPUs        uint8
	// NestedVirt enables guest KVM, so the project VM can run its own VMs (an
	// inner microsandbox). It is a create-time option: a change takes effect on
	// the next VM creation, and a host without nesting support fails the create.
	NestedVirt bool
	// DockerReadyTimeout and DaemonReadyTimeout override the in-VM Docker
	// engine's and the agent serve daemon's readiness waits (the
	// docker-ready-timeout / daemon-ready-timeout config keys). Zero uses the
	// vm package's built-in default.
	DockerReadyTimeout time.Duration
	DaemonReadyTimeout time.Duration
	Rebuild            bool
	// NoRebuild reuses the existing runner image even when its inputs changed
	// and skips the agent upgrade check. A missing image is still built.
	NoRebuild bool
	// Docker is the resolved docker capability: whether the tool's Docker
	// engine block is baked into the runner image and whether that value was
	// set explicitly.
	Docker DockerSetting
	// WorkspaceQuota is the guest-write quota for the /workspace bind mount.
	WorkspaceQuota string
	// MemoryAutogrowEnabled is the resolved memory-autogrow.enabled opt-in: the
	// session supervises the VM's live memory while it is attached.
	MemoryAutogrowEnabled bool
	// MemoryAutogrowMax is the resolved memory-autogrow.max ceiling spec. Empty
	// derives memory + 50 %, rounded up to a whole GiB.
	MemoryAutogrowMax string
	// Recreate forces a project-VM rebuild on this invocation. It is set by
	// prepareSandbox from the reconfig decision and is never user-facing.
	Recreate bool
	// StartMaintenance starts the run's background maintenance once the
	// session's VM is ready. cmd sets it; nil means no maintenance.
	StartMaintenance func(context.Context)
	// RegisterMaintenance registers an outliving maintenance task. cmd sets it
	// to the maintenance group's registrar; nil means no background work can be
	// deferred and callers fall back to doing it now.
	RegisterMaintenance func(name string, run func(context.Context, termio.Reporter) error)
	// ImageRebuild selects how a stale runner image is handled on an eligible
	// reconnect: now, background, or ask (image.rebuild). Unset means now; an
	// explicitly configured empty string fails validation.
	ImageRebuild string
	// ServeHostPort is the resolved published host port for serve-only mode
	// (0 when not serving). It is set by prepareSandbox and is never
	// user-facing, mirroring Recreate.
	ServeHostPort int
	// ServeOnly starts the VM with the agent port published on the host and
	// serves without attaching the in-VM TUI. Clients (e.g. a desktop app)
	// connect to the published host port.
	ServeOnly bool
	// ServeOnlyStdinWatched reports whether an interactive stdin is watched for
	// EOF (Ctrl-D) to stop serving. When false, only SIGINT/SIGTERM stop the
	// serve-only run, so the connect message offers Ctrl-C instead of Ctrl-D.
	// The CLI boundary sets it; it is never user-facing, mirroring ServeOnly.
	ServeOnlyStdinWatched bool
	// Ports are user-published ports: guest ports reachable from the host
	// loopback. Empty by default; set via the ports config key, the
	// AGENTS_SANDBOX_PORTS env var, or --port.
	Ports []ports.PortMapping
	// Notify is the resolved notify config for the session (channels + triggers).
	Notify notify.Config
	// Network is the resolved egress policy for the project VM. An unset profile
	// is resolved to the public profile.
	Network network.Policy
	// NetworkRecording reports that a running learn-mode observation channel
	// supplies Network for this run, so the VM created from it records the
	// session's egress. session.Run sets it; it is never resolved from config,
	// flags, or environment.
	NetworkRecording bool
	// NetworkBase is the user policy NetworkRecording's overlay was applied to.
	// The persisted network state of a recording VM fingerprints the overlay,
	// whose recording proxy is launcher-owned and never user config, while its
	// display entries describe NetworkBase.
	NetworkBase network.Policy
	// Mounts are additional host directories bind-mounted at absolute guest paths.
	Mounts mounts.Mounts
	// AllowPlaceholderFor is the retired secrets.common.allow-placeholder-for
	// key. Every secret now forwards its placeholder unchanged everywhere, so
	// the value only drives the key's deprecation warning.
	AllowPlaceholderFor []string
	// AgentVersion pins the agent version baked into the runner image on
	// rebuild. Empty means resolve the latest at build time.
	AgentVersion string
	// CacheFrom and CacheTo name the BuildKit build-cache sources and targets
	// the runner-image build uses (image-cache-from / image-cache-to). Empty
	// means no cache entry; CI sets them, local builds leave them empty.
	CacheFrom []string
	CacheTo   []string
	// BuildCACertificates lists extra CA files the runner-image build trusts in
	// its tool stages (build-ca-certificates). The sandbox's interception CA is
	// detected without configuration; empty means no extra files.
	BuildCACertificates []string
	// ProvisionHostConfig controls whether the agent's host config files are
	// copied into the VM (drop-in provisioning). A nil value enables it
	// (default); cmd resolves the launcher config and sets it explicitly.
	ProvisionHostConfig *bool
	// HomeVolumeOnImageChange answers the home-volume question when the runner
	// image changed (home-volume.on-image-change): keep, migrate, reset, or ask.
	// Empty means keep.
	HomeVolumeOnImageChange string
	// OpenLinks starts the host side of the in-VM xdg-open shim for the
	// session, so links opened in the VM open on the host (internal/opener).
	OpenLinks bool
	// ExplicitFlags lists the limit settings (memory, disk-size,
	// workspace-quota, tmp-size) an explicit CLI flag set on this invocation. A
	// persisted raise cannot take effect while a flag supplies the value, so
	// resourceproposal refuses to write a shadowed config value
	// (specs/resources/resource-limit-proposal.md §4).
	ExplicitFlags []string
	// Trace records the lifecycle stages the invocation reaches. cmd creates
	// it; the stages in vm and session record into it. Nil records nothing.
	Trace *lifecycle.Trace
	// Learn runs a learning session: the observation channel and the read-back
	// derive what the session used and the after-run proposes it. It is a run
	// flag only, never set from config (mirroring ServeOnly).
	Learn bool
	// Setup explicitly opens the setup menu on a run that attaches to the agent.
	Setup bool
	// SecretsLoaded receives the run's secrets as soon as they are loaded, before
	// anything runs in the VM. Nil ignores them.
	SecretsLoaded func([]msb.SecretEntry)
	// LearnModeEnabled is the resolved experimental.learn-mode gate, carried from
	// the run boundary so the first-run menu is offered only while the gate is
	// on. It gates a behaviour, it does not select one.
	LearnModeEnabled bool
	// StrictConfigTransferEnabled is the resolved
	// experimental.strict-config-transfer switch: the first-run seed and the
	// learn-mode write-back of an agent with a reviewed transfer policy go
	// through the strict transfer.
	StrictConfigTransferEnabled bool
	// Seams carries the run's behavior test seams. The zero value is
	// production (every stage uses its package default); only tests populate a
	// field.
	Seams Seams
}

// WorktreeSpec is a parsed --worktree flag value: a required name (which must
// already be a slug) and an optional base ref to point a fresh worktree at.
type WorktreeSpec struct {
	Name string
	Base string
}

// ProvisionsHostConfig reports whether the agent's host config files are
// copied into the VM: ProvisionHostConfig, or true when it is nil.
func (o RunOptions) ProvisionsHostConfig() bool {
	return o.ProvisionHostConfig == nil || *o.ProvisionHostConfig
}

// SetByFlag reports whether an explicit CLI flag set the limit setting key on
// this invocation.
func (o RunOptions) SetByFlag(key string) bool {
	return slices.Contains(o.ExplicitFlags, key)
}
