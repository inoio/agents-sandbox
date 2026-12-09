package vm

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// TestReconcileResourceConfigNextLaunchShrinksAnUnpinnedGrowth pins the spec's
// persistence clause: Modify records a grown value in the VM's config, so the
// next launch's reconcile stages a decrease back to the configured memory
// unless the growth was made permanent. A configured value equal to the
// recorded one stages nothing.
func TestReconcileResourceConfigNextLaunchShrinksAnUnpinnedGrowth(t *testing.T) {
	ui := termiotest.NewTestMock(t)

	grown := reconcileHandle(8, 8192)
	grown.Cfg.MemoryMiB = 4301
	if err := reconcileResourceConfig(context.Background(), grown, options.RunOptions{Memory: "4G"}, &ui); err != nil {
		t.Fatalf("reconcileResourceConfig(grown) error = %v", err)
	}
	if len(grown.ModifiedOptions) != 1 || grown.ModifiedOptions[0].MemoryMiB != 4096 {
		t.Errorf("modified %+v; want a 4096 MiB decrease to the configured memory", grown.ModifiedOptions)
	}

	persisted := reconcileHandle(8, 8192)
	persisted.Cfg.MemoryMiB = 4096
	if err := reconcileResourceConfig(
		context.Background(),
		persisted,
		options.RunOptions{Memory: "4G"},
		&ui,
	); err != nil {
		t.Fatalf("reconcileResourceConfig(persisted) error = %v", err)
	}
	if len(persisted.ModifiedOptions) != 0 {
		t.Errorf("modified %+v; want no change when the config keeps the growth", persisted.ModifiedOptions)
	}
}

// TestReconcileResourceConfig pins how a reused VM's resources follow the run's
// request: a changed CPU count or memory size is applied live (no restart), a
// request above the boot maximum is clamped to it with a warning (exactly at the
// maximum is no clamp), 0 CPUs and no memory mean "leave as is", and an
// unchanged request modifies nothing. An unreadable config is a no-op; a failed
// or conflicting modification is reported.
//
// The mock records the staged modification and, unless a test sets a result,
// returns no resize operations, so no wait runs on this table's paths.
func TestReconcileResourceConfig(t *testing.T) {
	modifyFailed := errors.New("modify boom")
	cases := []struct {
		name       string
		handle     *msbtest.MockSandboxHandle // boot config: 2 CPUs, 2048 MiB
		opts       options.RunOptions
		wantModify *msb.ModifyOptions
		wantWarn   []string
		wantErr    func(error) bool
	}{
		{
			name:       "cpus and memory change",
			handle:     reconcileHandle(8, 8192),
			opts:       options.RunOptions{CPUs: 4, Memory: "4G"},
			wantModify: &msb.ModifyOptions{CPUs: 4, MemoryMiB: 4096},
		},
		{
			name:       "one cpu is a change",
			handle:     reconcileHandle(0, 0),
			opts:       options.RunOptions{CPUs: 1},
			wantModify: &msb.ModifyOptions{CPUs: 1},
		},
		{
			name:       "memory with an unknown boot maximum",
			handle:     reconcileHandle(0, 0),
			opts:       options.RunOptions{Memory: "4G"},
			wantModify: &msb.ModifyOptions{MemoryMiB: 4096},
		},
		{
			name:       "memory-only change",
			handle:     reconcileHandle(8, 8192),
			opts:       options.RunOptions{Memory: "4G"},
			wantModify: &msb.ModifyOptions{MemoryMiB: 4096},
		},
		{
			name:       "both clamped to the boot maximum",
			handle:     reconcileHandle(4, 4096),
			opts:       options.RunOptions{CPUs: 16, Memory: "16G"},
			wantModify: &msb.ModifyOptions{CPUs: 4, MemoryMiB: 4096},
			wantWarn:   []string{"cpus limited to 4 (boot maximum); requested 16", "memory limited to 4096 MiB"},
		},
		{
			name:       "a boot maximum of one cpu clamps",
			handle:     reconcileHandle(1, 0),
			opts:       options.RunOptions{CPUs: 4},
			wantModify: &msb.ModifyOptions{CPUs: 1},
			wantWarn:   []string{"cpus limited to 1"},
		},
		{
			name:       "a boot maximum of one MiB clamps",
			handle:     reconcileHandle(0, 1),
			opts:       options.RunOptions{Memory: "4G"},
			wantModify: &msb.ModifyOptions{MemoryMiB: 1},
			wantWarn:   []string{"memory limited to 1 MiB"},
		},
		{
			name:       "a request at the boot maximum does not warn",
			handle:     reconcileHandle(8, 4096),
			opts:       options.RunOptions{CPUs: 8, Memory: "4G"},
			wantModify: &msb.ModifyOptions{CPUs: 8, MemoryMiB: 4096},
		},
		{
			name: "clamped cpus with unchanged memory",
			handle: &msbtest.MockSandboxHandle{
				Cfg: &msb.SandboxConfig{CPUs: 2, MaxCPUs: 8, MemoryMiB: 4096, MaxMemoryMiB: 8192},
			},
			opts:       options.RunOptions{CPUs: 16, Memory: "4G"},
			wantModify: &msb.ModifyOptions{CPUs: 8},
			wantWarn:   []string{"cpus limited to 8"},
		},
		{
			name:       "a larger root disk grows live",
			handle:     reconcileHandleWithRootDisk(),
			opts:       options.RunOptions{DiskSize: "8G"},
			wantModify: &msb.ModifyOptions{RootDiskSizeMiB: 8192},
		},
		{
			name:   "a root disk at the requested size",
			handle: reconcileHandleWithRootDisk(),
			opts:   options.RunOptions{DiskSize: "4G"},
		},
		{
			name:   "a smaller root disk is not staged",
			handle: reconcileHandleWithRootDisk(),
			opts:   options.RunOptions{DiskSize: "2G"},
		},
		{
			name:   "an unrecorded root disk is not staged",
			handle: reconcileHandle(8, 8192),
			opts:   options.RunOptions{DiskSize: "8G"},
		},
		{
			name:   "no disk size keeps the root disk",
			handle: reconcileHandleWithRootDisk(),
		},
		{
			name:   "unchanged request",
			handle: reconcileHandle(8, 8192),
			opts:   options.RunOptions{CPUs: 2, Memory: "2048"},
		},
		{
			name:   "nothing requested",
			handle: reconcileHandle(8, 8192),
		},
		{
			name: "unreadable config",
			handle: func() *msbtest.MockSandboxHandle {
				h := reconcileHandle(8, 8192)
				h.ConfigErr = errors.New("config boom")
				return h
			}(),
			opts: options.RunOptions{CPUs: 8, Memory: "4G"},
		},
		{
			name: "modify fails",
			handle: func() *msbtest.MockSandboxHandle {
				h := reconcileHandle(8, 8192)
				h.ModifyWithResizeTrackingErr = modifyFailed
				return h
			}(),
			opts:       options.RunOptions{CPUs: 4},
			wantModify: &msb.ModifyOptions{CPUs: 4},
			wantErr:    func(err error) bool { return errors.Is(err, modifyFailed) },
		},
		{
			name: "modification conflicts",
			handle: func() *msbtest.MockSandboxHandle {
				h := reconcileHandle(8, 8192)
				h.ModifyWithResizeTrackingResult = &msb.SandboxModificationResult{
					Plan: &msb.SandboxModificationPlan{
						Conflicts: []msb.ModificationConflict{{Field: "cpus", Message: "conflict"}},
					},
				}
				return h
			}(),
			opts:       options.RunOptions{CPUs: 4},
			wantModify: &msb.ModifyOptions{CPUs: 4},
			wantErr: func(err error) bool {
				return strings.Contains(err.Error(), "resource change not applied: cpus: conflict")
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ui := termiotest.NewTestMock(t)

			err := reconcileResourceConfig(context.Background(), tc.handle, tc.opts, &ui)

			if tc.wantErr != nil {
				if err == nil || !tc.wantErr(err) {
					t.Fatalf("error = %v, want the modification failure", err)
				}
			} else if err != nil {
				t.Fatalf("reconcileResourceConfig: %v", err)
			}
			switch {
			case tc.wantModify == nil && len(tc.handle.ModifiedOptions) != 0:
				t.Errorf("modified %+v, want no modification", tc.handle.ModifiedOptions)
			case tc.wantModify != nil:
				want := *tc.wantModify
				want.Policy = msb.ModificationPolicyNoRestart
				if len(tc.handle.ModifiedOptions) != 1 || !reflect.DeepEqual(tc.handle.ModifiedOptions[0], want) {
					t.Errorf("modified %+v, want exactly %+v", tc.handle.ModifiedOptions, want)
				}
			}
			if len(ui.WarnCalls) != len(tc.wantWarn) {
				t.Fatalf("warnings = %v, want %v", ui.WarnCalls, tc.wantWarn)
			}
			for i, want := range tc.wantWarn {
				if !strings.Contains(ui.WarnCalls[i], want) {
					t.Errorf("warning %d = %q, want %q", i, ui.WarnCalls[i], want)
				}
			}
		})
	}
}

// reconcileHandleWithRootDisk is reconcileHandle's VM with the runtime's
// default 4 GiB managed root disk.
func reconcileHandleWithRootDisk() *msbtest.MockSandboxHandle {
	handle := reconcileHandle(8, 8192)
	rootDisk := msb.RootDiskConfig{SizeMiB: options.DefaultRootDiskMiB}
	handle.Cfg.RootDisk = &rootDisk
	return handle
}

func reconcileHandle(maxCPUs uint8, maxMemoryMiB uint32) *msbtest.MockSandboxHandle {
	return &msbtest.MockSandboxHandle{
		Cfg: &msb.SandboxConfig{
			CPUs:         2,
			MaxCPUs:      maxCPUs,
			MemoryMiB:    2048,
			MaxMemoryMiB: maxMemoryMiB,
		},
	}
}

// setResizeConvergeSeam shrinks the resize convergence deadline for a test and
// restores the production value afterwards.
func setResizeConvergeSeam(t *testing.T, timeout time.Duration) {
	t.Helper()
	orig := resizeConvergeTimeout
	resizeConvergeTimeout = timeout
	t.Cleanup(func() { resizeConvergeTimeout = orig })
}

func TestResizeConvergeTimeoutDefault(t *testing.T) {
	if resizeConvergeTimeout != 10*time.Second {
		t.Fatalf("resizeConvergeTimeout = %v, want the 10s production default", resizeConvergeTimeout)
	}
}

// A non-nil modify result with a nil plan confirms before any plan dereference:
// the conflict check must tolerate a missing plan and the run must not panic.
func TestReconcileResourceConfigNilPlanNoOperationsReturnsNil(t *testing.T) {
	handle := reconcileHandle(8, 8192)
	handle.ModifyWithResizeTrackingResult = &msb.SandboxModificationResult{Plan: nil}
	ui := termiotest.NewTestMock(t)
	if err := reconcileResourceConfig(context.Background(), handle, options.RunOptions{Memory: "4G"}, &ui); err != nil {
		t.Fatalf("reconcileResourceConfig() error = %v, want nil", err)
	}
}

func TestReconcileResourceConfigAppliedReturnsNil(t *testing.T) {
	handle := reconcileHandle(8, 8192)
	handle.ModifyWithResizeTrackingResult = &msb.SandboxModificationResult{
		Plan:       &msb.SandboxModificationPlan{},
		Operations: []msb.ResizeOperation{{Status: msb.ResizeStatus{Resource: msb.ResizeResourceMemory}}},
	}
	handle.ResizeStatuses = []msb.ResizeStatus{{
		Resource: msb.ResizeResourceMemory, State: msb.ResizeConvergenceApplied,
	}}
	ui := termiotest.NewTestMock(t)
	if err := reconcileResourceConfig(context.Background(), handle, options.RunOptions{Memory: "4G"}, &ui); err != nil {
		t.Fatalf("reconcileResourceConfig() error = %v, want nil", err)
	}
}

func TestReconcileResourceConfigRefusedSurfaces(t *testing.T) {
	handle := reconcileHandle(8, 8192)
	handle.ModifyWithResizeTrackingResult = &msb.SandboxModificationResult{
		Plan:       &msb.SandboxModificationPlan{},
		Operations: []msb.ResizeOperation{{Status: msb.ResizeStatus{Resource: msb.ResizeResourceMemory}}},
	}
	handle.ResizeStatuses = []msb.ResizeStatus{{
		Resource: msb.ResizeResourceMemory, State: msb.ResizeConvergenceGuestRefused,
	}}
	ui := termiotest.NewTestMock(t)
	err := reconcileResourceConfig(context.Background(), handle, options.RunOptions{Memory: "4G"}, &ui)
	if err == nil || !strings.Contains(err.Error(), "memory") || !strings.Contains(err.Error(), "guest-refused") {
		t.Fatalf("error = %v, want a memory guest-refused error", err)
	}
}

func TestReconcileResourceConfigTimeoutReportsOnlyUnfinished(t *testing.T) {
	setResizeConvergeSeam(t, 5*time.Millisecond)
	handle := reconcileHandle(8, 8192)
	handle.ModifyWithResizeTrackingResult = &msb.SandboxModificationResult{
		Plan: &msb.SandboxModificationPlan{},
		Operations: []msb.ResizeOperation{
			{Status: msb.ResizeStatus{Resource: msb.ResizeResourceCPUs}},
			{Status: msb.ResizeStatus{Resource: msb.ResizeResourceMemory}},
		},
	}
	handle.ResizeStatuses = []msb.ResizeStatus{
		{Resource: msb.ResizeResourceCPUs, State: msb.ResizeConvergenceApplied},
		{Resource: msb.ResizeResourceMemory, State: msb.ResizeConvergenceConverging},
	}
	handle.ResizeWaitErr = msb.ErrResizeTimeout
	ui := termiotest.NewTestMock(t)
	err := reconcileResourceConfig(context.Background(), handle, options.RunOptions{CPUs: 4, Memory: "4G"}, &ui)
	if err == nil || !strings.Contains(err.Error(), "memory") {
		t.Fatalf("error = %v, want a memory not-converged error", err)
	}
	if strings.Contains(err.Error(), "cpus") {
		t.Errorf("error = %v, must not report applied cpus", err)
	}
}

func TestReconcileResourceConfigModifyErrorSurfaces(t *testing.T) {
	handle := reconcileHandle(8, 8192)
	handle.ModifyWithResizeTrackingErr = errors.New(
		"memory_pressure: memory shrink to 1024 MiB refused before unplugging",
	)
	ui := termiotest.NewTestMock(t)
	err := reconcileResourceConfig(context.Background(), handle, options.RunOptions{Memory: "1G"}, &ui)
	if err == nil || !strings.Contains(err.Error(), "memory_pressure") {
		t.Fatalf("error = %v, want the refused-shrink Modify error", err)
	}
	if len(handle.ResizeWaitOps) != 0 {
		t.Errorf("waited on %d operations after a Modify error, want none", len(handle.ResizeWaitOps))
	}
}

func TestReconcileResourceConfigNoOperationsDoesNotWait(t *testing.T) {
	handle := reconcileHandle(8, 8192)
	handle.ModifyWithResizeTrackingResult = &msb.SandboxModificationResult{
		Plan: &msb.SandboxModificationPlan{},
	}
	ui := termiotest.NewTestMock(t)
	if err := reconcileResourceConfig(context.Background(), handle, options.RunOptions{Memory: "4G"}, &ui); err != nil {
		t.Fatalf("reconcileResourceConfig() error = %v, want nil", err)
	}
	if len(handle.ResizeWaitTimeouts) != 0 {
		t.Errorf("waited despite no operations")
	}
}

func TestReconcileResourceConfigPlanConflictFailsBeforeWait(t *testing.T) {
	handle := reconcileHandle(8, 8192)
	handle.ModifyWithResizeTrackingResult = &msb.SandboxModificationResult{
		Plan: &msb.SandboxModificationPlan{
			Conflicts: []msb.ModificationConflict{{Field: "memory", Message: "no"}},
		},
		Operations: []msb.ResizeOperation{{Status: msb.ResizeStatus{Resource: msb.ResizeResourceMemory}}},
	}
	ui := termiotest.NewTestMock(t)
	err := reconcileResourceConfig(context.Background(), handle, options.RunOptions{Memory: "4G"}, &ui)
	if err == nil || !strings.Contains(err.Error(), "memory: no") {
		t.Fatalf("error = %v, want the plan conflict", err)
	}
	if len(handle.ResizeWaitTimeouts) != 0 {
		t.Errorf("waited despite a plan conflict")
	}
}

func TestReconcileResourceConfigTimeoutWithoutReadsSurfaces(t *testing.T) {
	setResizeConvergeSeam(t, 5*time.Millisecond)
	handle := reconcileHandle(8, 8192)
	handle.ModifyWithResizeTrackingResult = &msb.SandboxModificationResult{
		Plan:       &msb.SandboxModificationPlan{},
		Operations: []msb.ResizeOperation{{Status: msb.ResizeStatus{Resource: msb.ResizeResourceMemory}}},
	}
	// No statuses: the wait timed out before any read completed.
	handle.ResizeWaitErr = msb.ErrResizeTimeout
	ui := termiotest.NewTestMock(t)
	err := reconcileResourceConfig(context.Background(), handle, options.RunOptions{Memory: "4G"}, &ui)
	if err == nil {
		t.Fatal("a timed-out wait with no per-resource read must be reported, not assumed applied")
	}
	if !strings.Contains(err.Error(), "memory") {
		t.Errorf("error = %v, want it to name memory", err)
	}
	if !strings.Contains(err.Error(), "not reported") {
		t.Errorf("error = %v, want the unread resource shown as not reported", err)
	}
}

func TestReconcileResourceConfigTimeoutUnreadResourceSurfaces(t *testing.T) {
	setResizeConvergeSeam(t, 5*time.Millisecond)
	handle := reconcileHandle(8, 8192)
	handle.ModifyWithResizeTrackingResult = &msb.SandboxModificationResult{
		Plan: &msb.SandboxModificationPlan{},
		Operations: []msb.ResizeOperation{
			{Status: msb.ResizeStatus{Resource: msb.ResizeResourceCPUs}},
			{Status: msb.ResizeStatus{Resource: msb.ResizeResourceMemory}},
		},
	}
	// Only cpus was read before the deadline; memory's operation has no read.
	handle.ResizeStatuses = []msb.ResizeStatus{
		{Resource: msb.ResizeResourceCPUs, State: msb.ResizeConvergenceApplied},
	}
	handle.ResizeWaitErr = msb.ErrResizeTimeout
	ui := termiotest.NewTestMock(t)
	err := reconcileResourceConfig(context.Background(), handle, options.RunOptions{CPUs: 4, Memory: "4G"}, &ui)
	if err == nil || !strings.Contains(err.Error(), "memory") {
		t.Fatalf("error = %v, want the unread memory operation reported", err)
	}
	if !strings.Contains(err.Error(), "not reported") {
		t.Errorf("error = %v, want the unread resource shown as not reported", err)
	}
	if strings.Contains(err.Error(), "cpus") {
		t.Errorf("error = %v, must not report applied cpus", err)
	}
}

// A memory request equal to the saved config stages no change, but an earlier
// grow may have been accepted into that config without reaching the guest. The
// runtime's recorded operation for memory is then the only confirmation, so a
// non-applied record surfaces rather than passing silently.
func TestReconcileResourceConfigMatchingMemoryNotConvergedSurfaces(t *testing.T) {
	handle := reconcileHandle(8, 8192)
	handle.ResizeOperationsResult = []msb.ResizeOperation{{
		Status: msb.ResizeStatus{
			Resource: msb.ResizeResourceMemory, State: msb.ResizeConvergenceConverging,
		},
	}}
	ui := termiotest.NewTestMock(t)
	err := reconcileResourceConfig(context.Background(), handle, options.RunOptions{Memory: "2048"}, &ui)
	if err == nil || !strings.Contains(err.Error(), "memory") || !strings.Contains(err.Error(), "converging") {
		t.Fatalf("error = %v, want a memory converging error", err)
	}
	if len(handle.ModifiedOptions) != 0 {
		t.Errorf("modified %+v, want no modification for a matching request", handle.ModifiedOptions)
	}
}

func TestReconcileResourceConfigMatchingMemoryAppliedReturnsNil(t *testing.T) {
	handle := reconcileHandle(8, 8192)
	handle.ResizeOperationsResult = []msb.ResizeOperation{{
		Status: msb.ResizeStatus{
			Resource: msb.ResizeResourceMemory, State: msb.ResizeConvergenceApplied,
		},
	}}
	ui := termiotest.NewTestMock(t)
	if err := reconcileResourceConfig(
		context.Background(),
		handle,
		options.RunOptions{Memory: "2048"},
		&ui,
	); err != nil {
		t.Fatalf("reconcileResourceConfig() error = %v, want nil", err)
	}
	if len(handle.ModifiedOptions) != 0 {
		t.Errorf("modified %+v, want no modification for a matching request", handle.ModifiedOptions)
	}
}

func TestReconcileResourceConfigMatchingMemoryNoRecordedOperationReturnsNil(t *testing.T) {
	handle := reconcileHandle(8, 8192)
	ui := termiotest.NewTestMock(t)
	if err := reconcileResourceConfig(
		context.Background(),
		handle,
		options.RunOptions{Memory: "2048"},
		&ui,
	); err != nil {
		t.Fatalf("reconcileResourceConfig() error = %v, want nil", err)
	}
}

// A staged memory change is confirmed by the wait; the recorded-operation read is
// only for a request that staged none. The read error set here must not surface.
func TestReconcileResourceConfigStagedMemorySkipsRecordedRead(t *testing.T) {
	handle := reconcileHandle(8, 8192)
	handle.ModifyWithResizeTrackingResult = &msb.SandboxModificationResult{
		Plan:       &msb.SandboxModificationPlan{},
		Operations: []msb.ResizeOperation{{Status: msb.ResizeStatus{Resource: msb.ResizeResourceMemory}}},
	}
	handle.ResizeStatuses = []msb.ResizeStatus{{
		Resource: msb.ResizeResourceMemory, State: msb.ResizeConvergenceApplied,
	}}
	handle.ResizeOperationsErr = errors.New("must not be read for a staged change")
	ui := termiotest.NewTestMock(t)
	if err := reconcileResourceConfig(
		context.Background(),
		handle,
		options.RunOptions{Memory: "4G"},
		&ui,
	); err != nil {
		t.Fatalf("reconcileResourceConfig() error = %v, want nil for a staged memory change", err)
	}
}

// A recorded memory operation is identified by its requested target too, so a
// record whose status resource is empty is not skipped and falsely confirmed.
func TestReconcileResourceConfigMatchingMemoryEmptyStatusResourceSurfaces(t *testing.T) {
	handle := reconcileHandle(8, 8192)
	handle.ResizeOperationsResult = []msb.ResizeOperation{{
		RequestedTarget: msb.ResizeTarget{Resource: msb.ResizeResourceMemory},
		Status:          msb.ResizeStatus{State: msb.ResizeConvergenceConverging},
	}}
	ui := termiotest.NewTestMock(t)
	err := reconcileResourceConfig(context.Background(), handle, options.RunOptions{Memory: "2048"}, &ui)
	if err == nil || !strings.Contains(err.Error(), "memory") || !strings.Contains(err.Error(), "converging") {
		t.Fatalf("error = %v, want the empty-status-resource memory record reported", err)
	}
}

func TestReconcileResourceConfigMatchingMemoryEmptyStatusResourceAppliedReturnsNil(t *testing.T) {
	handle := reconcileHandle(8, 8192)
	handle.ResizeOperationsResult = []msb.ResizeOperation{{
		RequestedTarget: msb.ResizeTarget{Resource: msb.ResizeResourceMemory},
		Status:          msb.ResizeStatus{State: msb.ResizeConvergenceApplied},
	}}
	ui := termiotest.NewTestMock(t)
	if err := reconcileResourceConfig(
		context.Background(),
		handle,
		options.RunOptions{Memory: "2048"},
		&ui,
	); err != nil {
		t.Fatalf("reconcileResourceConfig() error = %v, want nil for an applied memory record", err)
	}
}

func TestReconcileResourceConfigMatchingMemoryReadErrorSurfaces(t *testing.T) {
	readFailed := errors.New("resize ops boom")
	handle := reconcileHandle(8, 8192)
	handle.ResizeOperationsErr = readFailed
	ui := termiotest.NewTestMock(t)
	err := reconcileResourceConfig(context.Background(), handle, options.RunOptions{Memory: "2048"}, &ui)
	if !errors.Is(err, readFailed) {
		t.Fatalf("error = %v, want the read error", err)
	}
	if !strings.Contains(err.Error(), "read live resize operations") {
		t.Errorf("error = %v, want it to name the operation read", err)
	}
}

// A stalled recorded-operation read is bounded by the convergence deadline, so a
// matching-config memory request cannot block the launch indefinitely.
func TestReconcileResourceConfigMatchingMemoryReadHonorsDeadline(t *testing.T) {
	setResizeConvergeSeam(t, 20*time.Millisecond)
	handle := reconcileHandle(8, 8192)
	handle.ResizeOperationsFn = func(ctx context.Context) ([]msb.ResizeOperation, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Error("ResizeOperations called without a deadline")
			return nil, errors.New("no deadline")
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	ui := termiotest.NewTestMock(t)
	err := reconcileResourceConfig(context.Background(), handle, options.RunOptions{Memory: "2048"}, &ui)
	if err == nil || !strings.Contains(err.Error(), "read live resize operations") {
		t.Fatalf("error = %v, want the read bounded by the deadline", err)
	}
}

// Only the memory record confirms a matching memory request; a recorded
// operation for another resource is ignored.
func TestReconcileResourceConfigMatchingMemoryIgnoresOtherResources(t *testing.T) {
	handle := reconcileHandle(8, 8192)
	handle.ResizeOperationsResult = []msb.ResizeOperation{{
		Status: msb.ResizeStatus{
			Resource: msb.ResizeResourceCPUs, State: msb.ResizeConvergenceConverging,
		},
	}}
	ui := termiotest.NewTestMock(t)
	if err := reconcileResourceConfig(
		context.Background(),
		handle,
		options.RunOptions{Memory: "2048"},
		&ui,
	); err != nil {
		t.Fatalf("reconcileResourceConfig() error = %v, want nil for a non-memory record", err)
	}
}

// A CPU-only request does not read the recorded memory operations: no memory was
// requested, so a stranded memory record must not fail the launch.
func TestReconcileResourceConfigMemoryNotRequestedIgnoresRecordedMemory(t *testing.T) {
	handle := reconcileHandle(8, 8192)
	handle.ModifyWithResizeTrackingResult = &msb.SandboxModificationResult{
		Plan:       &msb.SandboxModificationPlan{},
		Operations: []msb.ResizeOperation{{Status: msb.ResizeStatus{Resource: msb.ResizeResourceCPUs}}},
	}
	handle.ResizeStatuses = []msb.ResizeStatus{{
		Resource: msb.ResizeResourceCPUs, State: msb.ResizeConvergenceApplied,
	}}
	handle.ResizeOperationsResult = []msb.ResizeOperation{{
		Status: msb.ResizeStatus{
			Resource: msb.ResizeResourceMemory, State: msb.ResizeConvergenceConverging,
		},
	}}
	ui := termiotest.NewTestMock(t)
	if err := reconcileResourceConfig(context.Background(), handle, options.RunOptions{CPUs: 4}, &ui); err != nil {
		t.Fatalf("reconcileResourceConfig() error = %v, want nil without a memory request", err)
	}
}

// The scan continues past a non-memory record, so a stranded memory record after
// it still surfaces for a matching memory request.
func TestReconcileResourceConfigMatchingMemoryAfterOtherResourceSurfaces(t *testing.T) {
	handle := reconcileHandle(8, 8192)
	handle.ResizeOperationsResult = []msb.ResizeOperation{
		{Status: msb.ResizeStatus{Resource: msb.ResizeResourceCPUs, State: msb.ResizeConvergenceConverging}},
		{Status: msb.ResizeStatus{Resource: msb.ResizeResourceMemory, State: msb.ResizeConvergenceConverging}},
	}
	ui := termiotest.NewTestMock(t)
	err := reconcileResourceConfig(context.Background(), handle, options.RunOptions{Memory: "2048"}, &ui)
	if err == nil || !strings.Contains(err.Error(), "memory") {
		t.Fatalf("error = %v, want the memory record reported after the cpus record", err)
	}
}

func TestReconcileResourceConfigResizeWaitFailureSurfaces(t *testing.T) {
	handle := reconcileHandle(8, 8192)
	handle.ModifyWithResizeTrackingResult = &msb.SandboxModificationResult{
		Plan:       &msb.SandboxModificationPlan{},
		Operations: []msb.ResizeOperation{{Status: msb.ResizeStatus{Resource: msb.ResizeResourceMemory}}},
	}
	handle.ResizeWaitErr = &msb.ResizeWaitError{Reason: "superseded"}
	ui := termiotest.NewTestMock(t)
	err := reconcileResourceConfig(context.Background(), handle, options.RunOptions{Memory: "4G"}, &ui)
	if err == nil || !strings.Contains(err.Error(), "could not confirm the live resource change") ||
		!strings.Contains(err.Error(), "superseded") {
		t.Fatalf("error = %v, want the wait failure reason", err)
	}
}

func TestReconcileResourceConfigWaitTransportErrorSurfaces(t *testing.T) {
	transportErr := errors.New("wait transport boom")
	handle := reconcileHandle(8, 8192)
	handle.ModifyWithResizeTrackingResult = &msb.SandboxModificationResult{
		Plan:       &msb.SandboxModificationPlan{},
		Operations: []msb.ResizeOperation{{Status: msb.ResizeStatus{Resource: msb.ResizeResourceMemory}}},
	}
	handle.ResizeWaitErr = transportErr
	ui := termiotest.NewTestMock(t)
	err := reconcileResourceConfig(context.Background(), handle, options.RunOptions{Memory: "4G"}, &ui)
	if !errors.Is(err, transportErr) {
		t.Fatalf("error = %v, want the wait transport error", err)
	}
	if !strings.Contains(err.Error(), "wait for the live resource change") {
		t.Errorf("error = %v, want it to name the wait", err)
	}
}
