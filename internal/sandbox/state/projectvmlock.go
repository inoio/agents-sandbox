package state

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/inoio/agents-sandbox/internal/hostlock"
)

// ProjectVMLockName is the file name of the project-VM creation lock inside
// ProjectVMLockDir. It is exported so vm.EnsureProjectVM and this
// package cannot disagree about the file the lock is taken on.
const ProjectVMLockName = "ensure-vm.lock"

var (
	mkdirProjectVMLock = os.MkdirAll
	openProjectVMLock  = os.OpenFile
)

// flockProjectVMLock takes an exclusive advisory lock on the project-VM lock
// file, non-blocking when blocking is false.
var flockProjectVMLock = func(f *os.File, blocking bool) error {
	if blocking {
		return hostlock.Exclusive(f)
	}
	return hostlock.ExclusiveNonBlocking(f)
}

// ProjectVMLockDir returns the directory holding the project's VM-creation lock
// file. It lives under the never-deleted locksDir tree, not the removable key
// directory, so pruning a project's state cannot unlink the lock a concurrent
// VM creation holds. It is keyed by agent as well as slug: agents of one
// project use separate VMs, so a shared lock would serialize unrelated creates.
func ProjectVMLockDir(k Key) string {
	return filepath.Join(locksDir(), k.Slug, k.Agent)
}

// AcquireProjectVMLock takes the raw per-(slug, agent) project-VM creation flock
// without the same-process lock registry, for vm.EnsureProjectVM, which shares
// this lock file and deliberately bypasses the registry (see lockProjectVM). It
// rejects a resolved lock dir that is not absolute, so an unresolved state root
// fails here rather than creating the lock file under the process working
// directory.
func AcquireProjectVMLock(k Key) (func(), error) {
	dir := ProjectVMLockDir(k)
	if err := requireAbsoluteStatePath(dir); err != nil {
		return nil, err
	}
	return hostlock.AcquireExclusive(dir, ProjectVMLockName)
}

// AcquireProjectVMLockContext takes the raw per-(slug, agent) project-VM
// creation flock like AcquireProjectVMLock, waiting for another holder only
// while ctx lasts. It rejects a resolved lock dir that is not absolute for the
// same reason, and cancellation or a deadline ends the wait with ctx.Err()
// without holding the lock.
func AcquireProjectVMLockContext(ctx context.Context, k Key) (func(), error) {
	dir := ProjectVMLockDir(k)
	if err := requireAbsoluteStatePath(dir); err != nil {
		return nil, err
	}
	return hostlock.AcquireExclusiveContext(ctx, dir, ProjectVMLockName)
}

// AcquireProjectVMLockShared takes the project-VM lock shared, blocking while a
// creation or a prune holds it exclusively. vm.EnsureProjectVM holds it while it
// connects to or starts an existing VM: starters do not serialize on each other,
// but a prune cannot destroy the VM while one is starting it. Like
// AcquireProjectVMLock it bypasses the same-process registry.
func AcquireProjectVMLockShared(k Key) (func(), error) {
	dir := ProjectVMLockDir(k)
	if err := requireAbsoluteStatePath(dir); err != nil {
		return nil, err
	}
	return hostlock.AcquireShared(dir, ProjectVMLockName)
}

// TryProjectVMLock takes the project-VM lock exclusively without waiting, for a
// prune that destroys the VM: ok=false with a nil release means a creation or a
// starter holds it, and the caller skips the VM rather than queueing behind it.
//
//nolint:nonamedreturns // the documented (release, ok, err) signature is the contract
func TryProjectVMLock(k Key) (release func(), ok bool, err error) {
	return lockProjectVM(k, false)
}

// LockProjectVMForDestroy takes key's project-VM lock for a destroyer of the
// named VM — the purge's destroy phase, `sandbox remove` or `stop`/`kill`:
// without waiting unless wait, in which case contention fails with the in-use
// refusal naming the VM, and under wait the call blocks for the lock, whose
// holders exit and so release the flock. canForce says whether the caller has
// a --force that would wait for this lock: the refusal then names the flag,
// while a caller whose --force would not help (stop and kill never wait) gets
// only the retry instruction. Every acquire failure is wrapped with the VM's
// name.
func LockProjectVMForDestroy(key Key, name string, wait, canForce bool) (func(), error) {
	if wait {
		release, err := AcquireProjectVMLock(key)
		if err != nil {
			return nil, fmt.Errorf("acquire project-VM lock for %s: %w", name, err)
		}
		return release, nil
	}
	release, locked, err := TryProjectVMLock(key)
	if err != nil {
		return nil, fmt.Errorf("acquire project-VM lock for %s: %w", name, err)
	}
	if !locked {
		hint := "retry when it is idle"
		if canForce {
			hint += " or pass --force"
		}
		return nil, fmt.Errorf(
			"project VM %s is in use: being created or started; %s",
			name,
			hint,
		)
	}
	return release, nil
}

// sandboxDirLockSpec parameterizes the shared per-key project-VM-directory
// flock acquisition used by the project-VM and image-build locks. Each caller
// supplies its own file name, error labels, and package seams.
type sandboxDirLockSpec struct {
	name       string
	openLabel  string
	flockLabel string
	mkdir      func(string, os.FileMode) error
	open       func(string, int, os.FileMode) (*os.File, error)
	flock      func(*os.File, bool) error
}

// lockProjectVMDir takes one of the project-VM directory's exclusive locks.
// The lock lives under the never-deleted locks tree, its flock auto-releases on
// process exit, and a blocking acquire registers the path in the same-process
// reentrancy registry so a nested or concurrent acquire fails fast.
//
//nolint:nonamedreturns // the documented (release, ok, err) signature is the contract
func lockProjectVMDir(k Key, blocking bool, spec sandboxDirLockSpec) (release func(), ok bool, err error) {
	dir := ProjectVMLockDir(k)
	if dirErr := requireAbsoluteStatePath(dir); dirErr != nil {
		return nil, false, dirErr
	}
	if mkdirErr := spec.mkdir(dir, 0o700); mkdirErr != nil {
		return nil, false, fmt.Errorf("create lock dir: %w", mkdirErr)
	}
	path := filepath.Join(dir, spec.name)
	if blocking {
		if holdErr := holdLockPath(path); holdErr != nil {
			return nil, false, holdErr
		}
	}
	f, err := spec.open(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		if blocking {
			releaseLockPath(path)
		}
		return nil, false, fmt.Errorf("open %s: %w", spec.openLabel, err)
	}
	if err := spec.flock(f, blocking); err != nil {
		_ = f.Close()
		if blocking {
			releaseLockPath(path)
		}
		if !blocking && hostlock.IsContention(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("flock %s: %w", spec.flockLabel, err)
	}
	release = func() {
		_ = f.Close()
		if blocking {
			releaseLockPath(path)
		}
	}
	return release, true, nil
}

// lockProjectVM takes the per-(slug, agent) advisory lock that serializes the
// project VM's creation and destruction, so two launchers cannot build or tear
// down the same VM at once. The flock auto-releases on process exit, so a
// crashed holder never pins the lock. It is not reentrant: a single call path
// must never take the same key's project-VM lock twice, since flock locks a
// file description per open. The file is shared with vm.EnsureProjectVM, which
// takes it via hostlock.AcquireExclusive and so bypasses the same-process
// registry: nesting that acquire inside this one hangs on the second flock
// instead of failing fast.
//
// With blocking true the call waits for the lock; with blocking false it
// returns ok=false and a nil release when another process holds it.
//
//nolint:nonamedreturns // the documented (release, ok, err) signature is the contract
func lockProjectVM(k Key, blocking bool) (release func(), ok bool, err error) {
	return lockProjectVMDir(k, blocking, sandboxDirLockSpec{
		name:       ProjectVMLockName,
		openLabel:  "project VM lock",
		flockLabel: "project VM lock",
		mkdir:      mkdirProjectVMLock,
		open:       openProjectVMLock,
		flock:      flockProjectVMLock,
	})
}
