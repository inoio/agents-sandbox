package vm

import (
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
)

// lockProjectVM takes a project-VM lock for a destroyer of the named VM —
// `sandbox remove` or `stop`/`kill`: without waiting unless wait, in which case
// contention fails with the in-use refusal naming the VM — and, when canForce
// says the caller has a --force that would wait for the lock, offering the
// flag; stop and kill never wait, so their refusal offers only the retry.
// Under wait the call blocks for the lock, whose holders exit and so release
// the flock. It is a variable so a test can intercept the acquire.
//
// The creation path keeps its own acquire seam (acquireProjectVMLock in
// vm_lifecycle.go): EnsureProjectVM holds the same lock file while it creates,
// connects or starts, and its seam documents that contract.
var lockProjectVM = state.LockProjectVMForDestroy
