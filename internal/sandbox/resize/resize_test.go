package resize

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
)

// ApplyLiveChange stages the modify without a restart and reports every
// resource that did not converge. A wait status naming a guest refusal is
// surfaced with the resource and its state.
func TestApplyLiveChangeRefusedSurfaces(t *testing.T) {
	resizer := &msbtest.MockSandboxHandle{
		ModifyWithResizeTrackingResult: &msb.SandboxModificationResult{
			Plan: &msb.SandboxModificationPlan{},
			Operations: []msb.ResizeOperation{{
				Status: msb.ResizeStatus{Resource: msb.ResizeResourceMemory},
			}},
		},
		ResizeStatuses: []msb.ResizeStatus{{
			Resource: msb.ResizeResourceMemory,
			State:    msb.ResizeConvergenceGuestRefused,
		}},
	}

	err := ApplyLiveChange(
		context.Background(),
		resizer,
		msb.ModifyOptions{MemoryMiB: 4096},
		time.Second,
	)

	if err == nil || !strings.Contains(err.Error(), "memory is guest-refused") {
		t.Fatalf("error = %v, want a memory guest-refused error", err)
	}
}

func TestApplyLiveChangeModifyError(t *testing.T) {
	modifyFailed := errors.New("modify boom")
	resizer := &msbtest.MockSandboxHandle{ModifyWithResizeTrackingErr: modifyFailed}

	err := ApplyLiveChange(
		context.Background(),
		resizer,
		msb.ModifyOptions{MemoryMiB: 4096},
		time.Second,
	)

	if !errors.Is(err, modifyFailed) {
		t.Fatalf("error = %v, want the modify error", err)
	}
	if len(resizer.ResizeWaitTimeouts) != 0 {
		t.Errorf("waited on %d operations after a modify error, want none", len(resizer.ResizeWaitTimeouts))
	}
}

// A nil modify result means nothing was staged, so there is nothing to wait on.
func TestApplyLiveChangeNoOperations(t *testing.T) {
	resizer := &msbtest.MockSandboxHandle{ModifyWithResizeTrackingResult: nil}

	err := ApplyLiveChange(
		context.Background(),
		resizer,
		msb.ModifyOptions{MemoryMiB: 4096},
		time.Second,
	)
	if err != nil {
		t.Fatalf("ApplyLiveChange() error = %v, want nil", err)
	}
	if len(resizer.ModifiedOptions) != 1 ||
		resizer.ModifiedOptions[0].Policy != msb.ModificationPolicyNoRestart {
		t.Errorf("modified %+v, want one no-restart modification", resizer.ModifiedOptions)
	}
	if len(resizer.ResizeWaitTimeouts) != 0 {
		t.Errorf("waited despite no operations")
	}
}

// A plan conflict fails before any wait: a returned plan is not completion.
func TestApplyLiveChangePlanConflict(t *testing.T) {
	resizer := &msbtest.MockSandboxHandle{
		ModifyWithResizeTrackingResult: &msb.SandboxModificationResult{
			Plan: &msb.SandboxModificationPlan{
				Conflicts: []msb.ModificationConflict{{Field: "memory", Message: "no"}},
			},
			Operations: []msb.ResizeOperation{{
				Status: msb.ResizeStatus{Resource: msb.ResizeResourceMemory},
			}},
		},
	}

	err := ApplyLiveChange(
		context.Background(),
		resizer,
		msb.ModifyOptions{MemoryMiB: 4096},
		time.Second,
	)

	if err == nil || !strings.Contains(err.Error(), "resource change not applied: memory: no") {
		t.Fatalf("error = %v, want the plan conflict", err)
	}
	if len(resizer.ResizeWaitTimeouts) != 0 {
		t.Errorf("waited despite a plan conflict")
	}
}

func TestApplyLiveChangeApplied(t *testing.T) {
	resizer := &msbtest.MockSandboxHandle{
		ModifyWithResizeTrackingResult: &msb.SandboxModificationResult{
			Plan: &msb.SandboxModificationPlan{},
			Operations: []msb.ResizeOperation{{
				Status: msb.ResizeStatus{Resource: msb.ResizeResourceMemory},
			}},
		},
		ResizeStatuses: []msb.ResizeStatus{{
			Resource: msb.ResizeResourceMemory,
			State:    msb.ResizeConvergenceApplied,
		}},
	}

	if err := ApplyLiveChange(
		context.Background(),
		resizer,
		msb.ModifyOptions{MemoryMiB: 4096},
		time.Second,
	); err != nil {
		t.Fatalf("ApplyLiveChange() error = %v, want nil for an applied resize", err)
	}
}

func TestApplyLiveChangeWaitFailure(t *testing.T) {
	resizer := &msbtest.MockSandboxHandle{
		ModifyWithResizeTrackingResult: &msb.SandboxModificationResult{
			Plan: &msb.SandboxModificationPlan{},
			Operations: []msb.ResizeOperation{{
				Status: msb.ResizeStatus{Resource: msb.ResizeResourceMemory},
			}},
		},
		ResizeWaitErr: &msb.ResizeWaitError{Reason: "superseded"},
	}

	err := ApplyLiveChange(
		context.Background(),
		resizer,
		msb.ModifyOptions{MemoryMiB: 4096},
		time.Second,
	)

	if err == nil || !strings.Contains(err.Error(), "could not confirm the live resource change") ||
		!strings.Contains(err.Error(), "superseded") {
		t.Fatalf("error = %v, want the wait failure reason", err)
	}
}

func TestApplyLiveChangeWaitTransportError(t *testing.T) {
	transportErr := errors.New("wait transport boom")
	resizer := &msbtest.MockSandboxHandle{
		ModifyWithResizeTrackingResult: &msb.SandboxModificationResult{
			Plan: &msb.SandboxModificationPlan{},
			Operations: []msb.ResizeOperation{{
				Status: msb.ResizeStatus{Resource: msb.ResizeResourceMemory},
			}},
		},
		ResizeWaitErr: transportErr,
	}

	err := ApplyLiveChange(
		context.Background(),
		resizer,
		msb.ModifyOptions{MemoryMiB: 4096},
		time.Second,
	)

	if !errors.Is(err, transportErr) {
		t.Fatalf("error = %v, want the wait transport error", err)
	}
	if !strings.Contains(err.Error(), "wait for the live resource change") {
		t.Errorf("error = %v, want it to name the wait", err)
	}
}

// A timeout is not an error by itself: the partial statuses still decide, and a
// resource the wait never read is reported rather than silently dropped.
func TestApplyLiveChangeTimeoutUnreadResource(t *testing.T) {
	resizer := &msbtest.MockSandboxHandle{
		ModifyWithResizeTrackingResult: &msb.SandboxModificationResult{
			Plan: &msb.SandboxModificationPlan{},
			Operations: []msb.ResizeOperation{
				{Status: msb.ResizeStatus{Resource: msb.ResizeResourceCPUs}},
				{Status: msb.ResizeStatus{Resource: msb.ResizeResourceMemory}},
			},
		},
		ResizeStatuses: []msb.ResizeStatus{{
			Resource: msb.ResizeResourceCPUs,
			State:    msb.ResizeConvergenceApplied,
		}},
		ResizeWaitErr: msb.ErrResizeTimeout,
	}

	err := ApplyLiveChange(
		context.Background(),
		resizer,
		msb.ModifyOptions{CPUs: 4, MemoryMiB: 4096},
		time.Second,
	)

	if err == nil || !strings.Contains(err.Error(), "memory is not reported") {
		t.Fatalf("error = %v, want the unread memory operation reported", err)
	}
	if strings.Contains(err.Error(), "cpus") {
		t.Errorf("error = %v, must not report applied cpus", err)
	}
}

func TestSummarizeConflicts(t *testing.T) {
	cs := []msb.ModificationConflict{
		{Field: "cpus", Message: "too high"},
		{Field: "memory", Message: "not enough"},
	}
	if got := summarizeConflicts(cs); got != "cpus: too high; memory: not enough" {
		t.Errorf("summarizeConflicts() = %q, want joined string", got)
	}
	if got := summarizeConflicts(nil); got != "" {
		t.Errorf("summarizeConflicts(nil) = %q, want empty", got)
	}
}
