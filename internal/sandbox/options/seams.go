package options

import (
	"context"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// ProjectVMKey identifies a project artifact by project slug and agent. It is
// the seam's own key type so options does not import the state persistence
// package; vm adapts it to state.Key where the lock is taken.
type ProjectVMKey struct {
	Slug  string
	Agent string
}

// RuntimeHomeMigrationUI is the role set the legacy home-volume copy offer
// needs: level logging and interactive prompts. It is local so options does not
// import the runtimemigration feature package.
type RuntimeHomeMigrationUI interface {
	termio.Logger
	termio.Prompter
}

// Seams carries the run's behavior test seams: the injectable functions the run
// and shell lifecycle stages would otherwise reach through package-level
// variables. A nil field means the consumer uses its production default, so the
// zero value is production and only a test populates a field. They are behavior
// seams, not per-operation clients: production never sets one.
type Seams struct {
	// ProjectVMLock takes the per-(slug, agent) creation lock that serializes a
	// project VM's create and destroy.
	ProjectVMLock func(k ProjectVMKey) (func(), error)
	// ProjectVMStartLock takes the same lock shared while an existing project VM
	// is connected to or started, so a prune cannot destroy it mid-start.
	ProjectVMStartLock func(k ProjectVMKey) (func(), error)
	// BootSetupLock takes the per-(slug, agent) boot-setup lock for a run that
	// owes the boot setup, waiting while ctx lasts.
	BootSetupLock func(ctx context.Context, k ProjectVMKey, onWait func()) (func(), error)
	// DaemonHealth runs the agent serve daemon's typed health probe request.
	DaemonHealth func(ctx context.Context, sb msb.Sandbox, req guest.HTTPRequest) (string, int, error)
	// AgentLatestVersion resolves an agent's newest release for the upgrade
	// check and the deferred image-build version.
	AgentLatestVersion func(ctx context.Context, a agent.Agent) (string, error)
	// RuntimeHomeMigrationOffer offers the opt-in legacy home-volume copy at
	// session start.
	RuntimeHomeMigrationOffer func(ctx context.Context, client msb.Client, ui RuntimeHomeMigrationUI) error
	// HookInteractive reports whether a blocking hook may run interactively.
	// Detached hooks never attach a terminal. Nil uses the production default:
	// the launcher's stdin and stdout are both terminals.
	HookInteractive func() bool
	// HostEnvDefaults resolves the host facts defaulted into a project VM's
	// environment (specs/vm/host-environment-defaults.md): the host time zone, a
	// UTF-8 locale, and the host git commit identity. The scopes are the config
	// scopes whose home: keys may provision a git config.
	HostEnvDefaults func(scopes []configpaths.ConfigScope) map[string]string
}
