package coderabbit

import (
	"errors"
	"testing"
	"time"
)

func TestRequestCoderabbitReviewListPreferenceOrder(t *testing.T) {
	h := newSweepHarness(t)
	h.addPR(sweepPRFixture{
		number: 3, head: "head3", files: []string{"internal/a.go"},
		headDate: sweepNow.Add(-40 * time.Minute),
	})
	h.addPR(sweepPRFixture{
		number: 2, head: "head2", files: []string{"internal/b.go"},
		headDate: sweepNow.Add(-20 * time.Minute),
	})
	h.setCompare("main", "head2", sweepComparePayload(25, "larger"))

	status := h.run(RequestReviewOptions{List: true, SettleWindow: 900 * time.Second})

	if status != 0 {
		t.Fatalf("status = %d; stderr: %s", status, h.stderr.String())
	}
	want := "12:00:00 PR #2: would label review-ready" +
		" (score 10: stack 0, functional +4, semantic +3, diff +3)\n" +
		"12:00:00 PR #3: would label review-ready" +
		" (score 7: stack 0, functional +4, semantic +3, diff +0)\n"
	if h.stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", h.stdout.String(), want)
	}
	h.assertNoWrites()
}

func TestRequestCoderabbitReviewPreferenceOrdering(t *testing.T) {
	t.Run("lower-stack functional beats deeper test-only", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{
			number: 1, head: "head1", branch: "lower", files: []string{"internal/foo.go"},
			headDate: sweepNow.Add(-20 * time.Minute),
		})
		h.addPR(sweepPRFixture{
			number: 2, head: "head2", branch: "upper", base: "lower",
			files: []string{"internal/foo_test.go"}, headDate: sweepNow.Add(-40 * time.Minute),
		})
		h.setCompare("main", "head1", sweepComparePayload(10, "code"))
		h.setCompare("lower", "head2", sweepComparePayload(10, "test"))

		status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

		if status != 0 {
			t.Fatalf("status = %d; stderr: %s", status, h.stderr.String())
		}
		h.assertWrites("pr edit 1 --add-label review-ready")
	})

	t.Run("labelled lower score still beats unlabelled high score", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{
			number: 5, head: "head5", files: []string{"internal/foo.go"},
			headDate: sweepNow.Add(-40 * time.Minute),
		})
		h.addPR(sweepPRFixture{
			number: 6, head: "head6", labels: []string{"review-ready"},
			files: []string{"internal/foo_test.go"}, headDate: sweepNow.Add(-20 * time.Minute),
		})
		h.setCompare("main", "head5", sweepComparePayload(150, "large"))

		status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

		if status != 0 {
			t.Fatalf("status = %d; stderr: %s", status, h.stderr.String())
		}
		h.assertWrites("pr comment 6 --body @coderabbitai review")
	})

	t.Run("equal scores use oldest head then lowest number", func(t *testing.T) {
		h := newSweepHarness(t)
		h.addPR(sweepPRFixture{
			number: 9, head: "head9", files: []string{"internal/foo.go"},
			headDate: sweepNow.Add(-20 * time.Minute),
		})
		h.addPR(sweepPRFixture{
			number: 4, head: "head4", files: []string{"internal/foo.go"},
			headDate: sweepNow.Add(-40 * time.Minute),
		})

		status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

		if status != 0 {
			t.Fatalf("status = %d; stderr: %s", status, h.stderr.String())
		}
		h.assertWrites("pr edit 4 --add-label review-ready")
	})
}

func TestRequestCoderabbitReviewCompareFailureStillRequests(t *testing.T) {
	h := newSweepHarness(t)
	h.addPR(sweepPRFixture{number: 42, head: "head42", files: []string{"internal/foo.go"}})
	h.fake.readErrors = append(h.fake.readErrors, sweepFakeError{
		pattern: "repos/{owner}/{repo}/compare/",
		err:     errors.New("compare failed"),
	})

	status := h.run(RequestReviewOptions{SettleWindow: 900 * time.Second})

	if status != 0 {
		t.Fatalf("status = %d; stderr: %s", status, h.stderr.String())
	}
	h.assertWrites("pr edit 42 --add-label review-ready")
}
