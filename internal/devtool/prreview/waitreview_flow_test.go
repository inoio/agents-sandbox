package prreview

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"time"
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
