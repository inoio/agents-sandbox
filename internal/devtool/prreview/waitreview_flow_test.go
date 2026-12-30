package prreview

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
)

func TestWaitReviewWithRealGate(t *testing.T) {
	clock := newWaitFakeClock()
	gateGH := newFakeGateGH()
	gateGH.view.HeadRefOid = waitTestHead
	gateGH.files = nil
	gitFake := newFakeGateGit()
	ghFake := &waitGateCommitGH{
		fakeGateGH: gateGH,
		commitBody: `{"commit":{"committer":{"date":"` + waitHeadCommitTime + `"}}}`,
	}
	var stdout, stderr bytes.Buffer
	status := WaitReview(
		context.Background(),
		WaitOptions{
			PullRequest: 42,
			HeadSHA:     waitTestHead,
			Timeout:     10 * time.Second,
			Interval:    time.Second,
		},
		Gate,
		Deps{
			GH:       ghFake,
			Git:      gitFake,
			Clock:    clock,
			Sleeper:  &waitFakeSleeper{clock: clock, mu: sync.Mutex{}, delays: nil, err: nil},
			RepoRoot: "",
			Classifier: func(_ context.Context, _ []string) (bool, error) {
				return false, nil
			},
		},
		&stdout,
		&stderr,
	)
	if status != 0 {
		t.Fatalf("status = %d, want 0; stdout: %s stderr: %s", status, stdout.String(), stderr.String())
	}
	if got := strings.TrimSpace(stdout.String()); got != "review-gate: PR #42: pass (trivial: no code change)" {
		t.Errorf("stdout = %q, want the trivial pass verdict", got)
	}
}

func TestWaitReviewBlockingCodecovReadStillRunsNextPoll(t *testing.T) {
	previousTimeout := codecovPatchReadTimeout
	codecovPatchReadTimeout = 20 * time.Millisecond
	t.Cleanup(func() { codecovPatchReadTimeout = previousTimeout })

	clock := newWaitFakeClock()
	gateGH := newFakeGateGH()
	gateGH.view.HeadRefOid = waitTestHead
	gateGH.view.ChangedFiles = 1
	gateGH.files = []gh.ChangedFile{changedFile("internal/thing.go", "")}
	gateGH.checksWaitForDeadline = true
	gitFake := newFakeGateGit()
	ghFake := &waitGateCommitGH{
		fakeGateGH: gateGH,
		commitBody: `{"commit":{"committer":{"date":"` + waitHeadCommitTime + `"}}}`,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var stdout, stderr bytes.Buffer
	status := WaitReview(
		ctx,
		WaitOptions{
			PullRequest: 42,
			HeadSHA:     waitTestHead,
			Timeout:     3 * time.Second,
			Interval:    time.Second,
		},
		Gate,
		Deps{
			GH:       ghFake,
			Git:      gitFake,
			Clock:    clock,
			Sleeper:  &waitFakeSleeper{clock: clock, mu: sync.Mutex{}, delays: nil, err: nil},
			RepoRoot: "",
			Classifier: func(_ context.Context, _ []string) (bool, error) {
				return true, nil
			},
		},
		&stdout,
		&stderr,
	)
	if status != waitOutcomeTimeout {
		t.Fatalf(
			"status = %d, want %d; stdout: %s stderr: %s",
			status,
			waitOutcomeTimeout,
			stdout.String(),
			stderr.String(),
		)
	}
	checksReads := 0
	for _, call := range gateGH.calls {
		if strings.HasPrefix(call, "pr checks ") {
			checksReads++
		}
	}
	if checksReads < 2 {
		t.Fatalf(
			"checks reads = %d, want a later poll to run after the blocked read; stdout: %s",
			checksReads,
			stdout.String(),
		)
	}
	if !strings.Contains(stdout.String(), "review-gate: PR #42: fail (no-review)") {
		t.Errorf("stdout = %q, want the no-review verdict", stdout.String())
	}
	if !strings.Contains(
		stdout.String(),
		"warning: codecov/patch unreadable at "+waitTestHead+": context deadline exceeded",
	) {
		t.Errorf("stdout = %q, want the bounded checks read warning", stdout.String())
	}
}

type waitGateCommitGH struct {
	fakeGateGH *fakeGateGH
	commitBody string
}

func (f *waitGateCommitGH) Run(ctx context.Context, args ...string) (string, error) {
	if len(args) >= 2 && args[0] == "api" && strings.Contains(args[1], "/commits/") {
		return f.commitBody, nil
	}
	return f.fakeGateGH.Run(ctx, args...)
}
