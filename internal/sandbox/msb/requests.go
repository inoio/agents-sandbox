package msb

import (
	"time"
)

// ExecRequest projects msbSdk.ExecConfig (Cwd, Timeout, StdinPipe, StdinBytes,
// TTY, User, Env), the configuration of a single exec or shell call. The
// launcher sets only User on most call sites today, but the projection carries
// the full set so the seam never leaks the SDK exec type. StdinPipe and
// StdinBytes are mutually exclusive; when StdinBytes is non-nil, execOptions
// emits only WithExecStdinBytes and never WithExecStdinPipe.
//
//exhaustruct:ignore
type ExecRequest struct {
	Env        map[string]string
	User       string
	Cwd        string
	Timeout    time.Duration
	TTY        bool
	StdinPipe  bool
	StdinBytes []byte
}

// AttachRequest projects msbSdk.AttachConfig (Cwd, User, Env, DetachKeys), the
// configuration of an interactive attach session. The launcher sets Cwd, User
// and Env; DetachKeys is projected for completeness with the SDK field set.
//
//exhaustruct:ignore
type AttachRequest struct {
	Cwd        string
	User       string
	Env        map[string]string
	DetachKeys string
}

// JobSpec projects a detached job's exec configuration. The SDK's jobExecConfig
// embeds ExecConfig (plus unexported input and rlimit fields the launcher never
// sets), so a job spec is an exec request; the launcher only sets the user for
// detached jobs today.
//
// StdinPipe is asymmetric with ExecRequest: ExecDetached defaults it to true
// (retained pipes), so a zero JobSpec keeps stdin piped and only true is
// expressible. See jobExecOptions.
//
//exhaustruct:ignore
type JobSpec struct {
	ExecRequest
}

// JobQuery projects the SDK's unexported jobListConfig (all, limit, cursor),
// one page of a detached job listing. A zero JobQuery requests the default
// page of running jobs.
//
//exhaustruct:ignore
type JobQuery struct {
	All    bool
	Limit  uint
	Cursor string
}

// LifecycleOptions projects the union of the SDK's unexported lifecycleOptions
// (Stop, Kill: timeout) and destroyOptions (Destroy: force, timeout). The SDK
// additionally tracks whether the timeout was explicitly set; the projection
// treats a non-zero Timeout as set and leaves the default otherwise.
//
//exhaustruct:ignore
type LifecycleOptions struct {
	Force   bool
	Timeout time.Duration
}

// LogSource identifies where a persisted sandbox log entry came from, mirroring
// msbSdk.LogSource. The launcher only requests the system source today; the
// full set keeps the projection complete.
type LogSource string

const (
	LogSourceStdout LogSource = "stdout"
	LogSourceStderr LogSource = "stderr"
	LogSourceOutput LogSource = "output"
	LogSourceSystem LogSource = "system"
)

// LogQuery projects msbSdk.LogOptions (Tail, Since, Until, Sources), the
// filter for persisted sandbox logs. Zero values read the default stdout and
// stderr sources.
//
//exhaustruct:ignore
type LogQuery struct {
	Tail    uint64
	Since   time.Time
	Until   time.Time
	Sources []LogSource
}

// CompactionRequest projects msbSdk.DiskCompactionOptions (Layers, DryRun,
// Disk, RootDiskOnly), the selection for an explicit disk-compaction
// maintenance run.
//
//exhaustruct:ignore
type CompactionRequest struct {
	Layers       *uint32
	Disk         string
	DryRun       bool
	RootDiskOnly bool
}
