package msb

import msbSdk "github.com/superradcompany/microsandbox/sdk/go"

// SandboxConfig is the launcher's read-back view of a sandbox's persisted
// configuration: the fields the launcher compares on a revisited VM. The
// adapter projects the SDK's persisted-config inspection onto it, and fills the
// mounts and published ports through ConfigMounts/ConfigPorts because the
// model does not carry them (specs/vm/live-mount-readback.md). A field the
// launcher does not model is absent; the drift register in translate.go names
// it.
//
//exhaustruct:ignore
type SandboxConfig struct {
	Image        string
	Labels       map[string]string
	CPUs         uint8
	MaxCPUs      uint8
	MemoryMiB    uint32
	MaxMemoryMiB uint32
	// NestedVirt is read-back only: it reports whether the VM was created with
	// guest KVM. nil means the provider left it unavailable (unknown), never
	// false.
	NestedVirt   *bool
	RootDisk     *RootDiskConfig
	Volumes      map[string]MountConfig
	PortBindings []PortBinding
}

// RootDiskConfig is the launcher's read-back view of a managed or disk-image
// root disk. The launcher only compares its size.
type RootDiskConfig struct {
	SizeMiB uint32
}

// ModifyOptions is the launcher's input to SandboxResourceControl.Modify. A
// zero field is left unchanged, matching the SDK contract. The launcher models
// the CPU, memory, root-disk, env, extra-mount and policy knobs it uses; the
// SDK's label/secret/port/workdir patching is not used by the launcher.
//
//exhaustruct:ignore
type ModifyOptions struct {
	CPUs            uint8
	MemoryMiB       uint32
	RootDiskSizeMiB uint32
	// Env sets environment variables for future execs; a zero map leaves them
	// unchanged.
	Env map[string]string
	// EnvRemove removes environment variable keys; an empty slice removes
	// nothing.
	EnvRemove []string
	// Mounts adds mounts keyed by guest path, replacing any mount already at
	// that path; a zero map leaves them unchanged.
	Mounts map[string]MountConfig
	// MountsRemove removes mounts by guest path; an empty slice removes
	// nothing.
	MountsRemove []string
	Policy       ModificationPolicy
}

// ModificationPolicy selects how a modification is planned or applied. The
// string values mirror the SDK's so they round-trip unchanged.
type ModificationPolicy string

const (
	ModificationPolicyNoRestart ModificationPolicy = "no_restart"
	ModificationPolicyNextStart ModificationPolicy = "next_start"
	ModificationPolicyRestart   ModificationPolicy = "restart"
)

// SandboxModificationPlan is the launcher's view of the plan Modify returns.
// The launcher surfaces only the blocking conflicts.
//
//exhaustruct:ignore
type SandboxModificationPlan struct {
	Conflicts []ModificationConflict
}

// ModificationConflict is the SDK's one-conflict-blocks-a-modification
// observation.
type ModificationConflict = msbSdk.ModificationConflict

// ResizeResource identifies a live-resizable resource. The string values mirror
// the SDK's ResourceKind so they round-trip unchanged.
type ResizeResource string

const (
	ResizeResourceCPUs   ResizeResource = "cpus"
	ResizeResourceMemory ResizeResource = "memory"
)

// ResizeConvergence is the observed progress of an accepted resource resize.
// The string values mirror the SDK's ResourceConvergenceState, so string(x) and
// == keep working.
type ResizeConvergence string

const (
	ResizeConvergenceAccepted     ResizeConvergence = "accepted"
	ResizeConvergenceConverging   ResizeConvergence = "converging"
	ResizeConvergenceApplied      ResizeConvergence = "applied"
	ResizeConvergenceGuestRefused ResizeConvergence = "guest-refused"
	ResizeConvergenceFailed       ResizeConvergence = "failed"
)

// ResizeTarget is the CPU count or total memory allocation a resize requests.
//
//exhaustruct:ignore
type ResizeTarget struct {
	Resource ResizeResource
	Online   uint32
	TotalMiB uint64
}

// ResizeStatus is one resource's convergence result from a bounded wait.
//
//exhaustruct:ignore
type ResizeStatus struct {
	Resource  ResizeResource
	Requested string
	Actual    string
	Enforced  string
	State     ResizeConvergence
}

// ResizeOperation is one accepted live-resize request. The launcher holds it
// only to hand it back to a bounded wait, which re-reads every field to fence
// the operation against a replaced runtime; Outcome and Observation stay plain
// strings because the launcher never branches on them.
//
//exhaustruct:ignore
type ResizeOperation struct {
	ID              string
	RuntimeBootID   string
	Generation      uint64
	RequestedTarget ResizeTarget
	AcceptedTarget  ResizeTarget
	Status          ResizeStatus
	Outcome         string
	Observation     string
}

// SandboxModificationResult pairs a modification plan with the live resize
// operations the runtime accepted, for the caller to wait on. Operations is
// empty when the change was not a live one (a dry run, a non-live change, or an
// older runtime).
//
//exhaustruct:ignore
type SandboxModificationResult struct {
	Plan       *SandboxModificationPlan
	Operations []ResizeOperation
}

// DiskCompactionResult is the launcher's view of a disk-compaction run.
//
//exhaustruct:ignore
type DiskCompactionResult struct {
	InputLayers       uint32
	SelectedLayers    uint32
	OutputLayers      uint32
	MaterializedBytes uint64
	TotalUs           uint64
	PauseUs           uint64
	Disks             []DiskCompactionDiskResult
}

// DiskCompactionDiskResult is the SDK's per-disk compaction outcome
// observation.
type DiskCompactionDiskResult = msbSdk.DiskCompactionDiskResult
