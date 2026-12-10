// Package resize applies a live resource change to a running sandbox and waits
// for it to converge in the guest.
package resize

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
)

// stagingError marks a live-change failure that happened before the runtime
// accepted any resize operation. A caller may recover when it observes the
// intended limit already live, because this call never staged an operation.
type stagingError struct{ err error }

func (e *stagingError) Error() string { return e.err.Error() }

func (e *stagingError) Unwrap() error { return e.err }

// IsStagingFailure reports whether err happened before any resize operation was
// staged. A failure after staging is never a staging failure, even when a
// subsequent read shows the target live: a matching limit does not confirm the
// tracked operation.
func IsStagingFailure(err error) bool {
	var staging *stagingError
	return errors.As(err, &staging)
}

// ApplyLiveChange stages mo with NoRestart and waits up to timeout on the resize
// operations the runtime accepted, reporting any resource that did not apply. A
// returned plan is not completion: only the wait decides whether CPU and memory
// applied. It reports applied=true only when the runtime accepted at least one
// operation and every accepted operation converged. A nil result, or a plan with
// no operations, means nothing was staged live. A refused shrink fails the modify
// call before any operation, and is reported as a staging failure.
func ApplyLiveChange(
	ctx context.Context,
	resizer msb.SandboxResizer,
	mo msb.ModifyOptions,
	timeout time.Duration,
) (bool, error) {
	mo.Policy = msb.ModificationPolicyNoRestart
	result, err := resizer.ModifyWithResizeTracking(ctx, mo)
	if err != nil {
		return false, &stagingError{err: fmt.Errorf("modify VM resources: %w", err)}
	}
	if result != nil && result.Plan != nil && len(result.Plan.Conflicts) > 0 {
		return false, &stagingError{
			err: fmt.Errorf("resource change not applied: %s", summarizeConflicts(result.Plan.Conflicts)),
		}
	}
	if result == nil || len(result.Operations) == 0 {
		return false, nil
	}
	statuses, waitErr := resizer.WaitForResizeOperations(ctx, result.Operations, timeout)
	if waitErr != nil {
		var waitFailure *msb.ResizeWaitError
		switch {
		case errors.As(waitErr, &waitFailure):
			return false, fmt.Errorf("could not confirm the live resource change: %s", waitFailure.Reason)
		case !errors.Is(waitErr, msb.ErrResizeTimeout):
			return false, fmt.Errorf("wait for the live resource change: %w", waitErr)
		}
	}
	if unconfirmed := unconfirmedResizes(result.Operations, statuses); len(unconfirmed) > 0 {
		return false, fmt.Errorf("live resource change did not converge: %s", strings.Join(unconfirmed, "; "))
	}
	return true, nil
}

// unconfirmedResizes names each accepted operation whose observed state is not
// applied. It iterates the operations, not the statuses, so a resource the wait
// never read (a timeout before its first read) is reported rather than silently
// dropped.
func unconfirmedResizes(operations []msb.ResizeOperation, statuses []msb.ResizeStatus) []string {
	observed := make(map[msb.ResizeResource]msb.ResizeConvergence, len(statuses))
	for _, status := range statuses {
		observed[status.Resource] = status.State
	}
	var out []string
	for _, operation := range operations {
		resource := operation.Status.Resource
		state, read := observed[resource]
		// An unread resource's state is the zero value, which is never applied,
		// so only the applied state short-circuits.
		if state == msb.ResizeConvergenceApplied {
			continue
		}
		if !read {
			state = "not reported"
		}
		out = append(out, fmt.Sprintf("%s is %s", resource, state))
	}
	return out
}

func summarizeConflicts(cs []msb.ModificationConflict) string {
	b := make([]string, len(cs))
	for i, c := range cs {
		b[i] = c.Field + ": " + c.Message
	}
	return strings.Join(b, "; ")
}
