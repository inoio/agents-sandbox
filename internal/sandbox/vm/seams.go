package vm

import "github.com/inoio/agents-sandbox/internal/sandbox/options"

// CreationSeams are the test seams the project VM creation lifecycle reads.
type CreationSeams struct {
	ProjectVMLock      func(options.ProjectVMKey) (func(), error)
	ProjectVMStartLock func(options.ProjectVMKey) (func(), error)
}
