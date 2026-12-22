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
	HookInteractive func() bool
	DaemonHealth    func(ctx context.Context, sb msb.Sandbox, req guest.HTTPRequest) (string, int, error)
}
