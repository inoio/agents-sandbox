package vm

import (
	"context"

	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
)

// CreationSeams are the test seams the project VM creation lifecycle reads.
type CreationSeams struct {
	ProjectVMLock      func(options.ProjectVMKey) (func(), error)
	ProjectVMStartLock func(options.ProjectVMKey) (func(), error)
}

// SetupSeams are the test seams the sandbox setup path reads.
type SetupSeams struct {
	// ProjectVMLock takes the exclusive per-(slug, agent) creation lock while
	// SetUpSandbox performs the written-home-files handover, so no other
	// client's provisioning can interleave between a boot's record removal and
	// its provisioning read.
	ProjectVMLock func(options.ProjectVMKey) (func(), error)
	// BootSetupLock takes the exclusive per-(slug, agent) boot-setup lock for a
	// run that owes the boot setup, waiting while ctx lasts. onWait is called
	// once before waiting when another run holds it.
	BootSetupLock   func(ctx context.Context, key options.ProjectVMKey, onWait func()) (func(), error)
	HookInteractive func() bool
	DaemonHealth    func(ctx context.Context, sb msb.Sandbox, req guest.HTTPRequest) (string, int, error)
}
