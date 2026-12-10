package resize

import (
	"context"
	"errors"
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

	applied, err := ApplyLiveChange(
		context.Background(),
		resizer,
		msb.ModifyOptions{MemoryMiB: 4096},
		time.Second,
	)

	if want := "live resource change did not converge: memory is guest-refused"; err == nil ||
		err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
	if applied {
		t.Error("applied = true, want false for a guest-refused resize")
	}
}

func TestApplyLiveChangeModifyError(t *testing.T) {
	modifyFailed := errors.New("modify boom")
	resizer := &msbtest.MockSandboxHandle{ModifyWithResizeTrackingErr: modifyFailed}

	applied, err := ApplyLiveChange(
		context.Background(),
		resizer,
		msb.ModifyOptions{MemoryMiB: 4096},
		time.Second,
	)

	if applied {
		t.Error("applied = true, want false after a modify error")
	}
	if !errors.Is(err, modifyFailed) {
		t.Fatalf("error = %v, want the modify error", err)
	}
	if !IsStagingFailure(err) {
		t.Errorf("IsStagingFailure(%v) = false, want a pre-staging failure", err)
	}
	if want := "modify VM resources: " + modifyFailed.Error(); err.Error() != want {
		t.Errorf("error = %q, want %q", err, want)
	}
	if len(resizer.ModifiedOptions) != 1 ||
		resizer.ModifiedOptions[0].Policy != msb.ModificationPolicyNoRestart {
		t.Errorf("modified %+v, want the failing modify staged as no-restart", resizer.ModifiedOptions)
	}
	if len(resizer.ResizeWaitTimeouts) != 0 {
		t.Errorf("waited on %d operations after a modify error, want none", len(resizer.ResizeWaitTimeouts))
	}
}

// A nil modify result means nothing was staged, so there is nothing to wait on.
func TestApplyLiveChangeNoOperations(t *testing.T) {
	cases := []struct {
		name   string
		result *msb.SandboxModificationResult
	}{
		{name: "nil result", result: nil},
		// An older runtime answers with a result, but stages nothing live.
		{name: "empty operations", result: &msb.SandboxModificationResult{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resizer := &msbtest.MockSandboxHandle{ModifyWithResizeTrackingResult: tc.result}

			applied, err := ApplyLiveChange(
				context.Background(),
				resizer,
				msb.ModifyOptions{MemoryMiB: 4096},
				time.Second,
			)
			if err != nil {
				t.Fatalf("ApplyLiveChange() error = %v, want nil", err)
			}
			if applied {
				t.Error("applied = true, want false when nothing was staged live")
			}
			if len(resizer.ModifiedOptions) != 1 ||
				resizer.ModifiedOptions[0].Policy != msb.ModificationPolicyNoRestart {
				t.Errorf("modified %+v, want one no-restart modification", resizer.ModifiedOptions)
			}
			if len(resizer.ResizeWaitTimeouts) != 0 {
				t.Errorf("waited despite no operations")
			}
		})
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

	applied, err := ApplyLiveChange(
		context.Background(),
		resizer,
		msb.ModifyOptions{MemoryMiB: 4096},
		time.Second,
	)

	if want := "resource change not applied: memory: no"; err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
	if applied {
		t.Error("applied = true, want false for a plan conflict")
	}
	if !IsStagingFailure(err) {
		t.Errorf("IsStagingFailure(%v) = false, want a pre-staging failure", err)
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

	applied, err := ApplyLiveChange(
		context.Background(),
		resizer,
		msb.ModifyOptions{MemoryMiB: 4096},
		time.Second,
	)
	if err != nil {
		t.Fatalf("ApplyLiveChange() error = %v, want nil for an applied resize", err)
	}
	if !applied {
		t.Error("applied = false, want true for an applied resize")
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

	applied, err := ApplyLiveChange(
		context.Background(),
		resizer,
		msb.ModifyOptions{MemoryMiB: 4096},
		time.Second,
	)

	if want := "could not confirm the live resource change: superseded"; err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
	if applied {
		t.Error("applied = true, want false for a wait failure")
	}
	if IsStagingFailure(err) {
		t.Errorf("IsStagingFailure(%v) = true, want a post-staging failure", err)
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

	applied, err := ApplyLiveChange(
		context.Background(),
		resizer,
		msb.ModifyOptions{MemoryMiB: 4096},
		time.Second,
	)

	if applied {
		t.Error("applied = true, want false for a wait transport error")
	}
	if !errors.Is(err, transportErr) {
		t.Fatalf("error = %v, want the wait transport error", err)
	}
	if IsStagingFailure(err) {
		t.Errorf("IsStagingFailure(%v) = true, want a post-staging failure", err)
	}
	if want := "wait for the live resource change: " + transportErr.Error(); err == nil ||
		err.Error() != want {
		t.Errorf("error = %v, want %q", err, want)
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

	applied, err := ApplyLiveChange(
		context.Background(),
		resizer,
		msb.ModifyOptions{CPUs: 4, MemoryMiB: 4096},
		time.Second,
	)

	if want := "live resource change did not converge: memory is not reported"; err == nil ||
		err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
	if applied {
		t.Error("applied = true, want false while a resource is unread")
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
