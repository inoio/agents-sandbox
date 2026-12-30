package coderabbit

import (
	"strings"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
)

func TestAllowanceAnchorsAtCheckRunStartedAt(t *testing.T) {
	now := time.Date(2026, 12, 29, 15, 30, 0, 0, time.UTC)

	t.Run("#1611 trigger starts review 43 seconds later", func(t *testing.T) {
		labelAt := time.Date(2026, 12, 29, 15, 21, 16, 0, time.UTC)
		started := time.Date(2026, 12, 29, 15, 21, 59, 0, time.UTC)
		reviewAt := time.Date(2026, 12, 29, 15, 24, 16, 0, time.UTC)
		secondAt := time.Date(2026, 12, 29, 15, 25, 0, 0, time.UTC)
		secondStarted := time.Date(2026, 12, 29, 15, 25, 30, 0, time.UTC)
		secondReviewAt := time.Date(2026, 12, 29, 15, 27, 0, 0, time.UTC)
		fake := newAllowanceFake()
		fake.events[1] = []gh.IssueEvent{
			coderabbitLabelEvent("someone", "review-ready", labelAt, "https://example.test/pull/6", true),
		}
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", secondAt, "https://example.test/pull/7#c"),
		}
		fake.prReviews[6] = []gh.Review{
			coderabbitReview("COMMENTED", "review body", reviewAt, diffA),
		}
		fake.prReviews[7] = []gh.Review{
			coderabbitReview("COMMENTED", "review body", secondReviewAt, diffB),
		}
		fake.checkRuns[diffA] = []gh.CheckRun{testRun(1, "completed", "Finished", &started)}
		fake.checkRuns[diffB] = []gh.CheckRun{testRun(2, "completed", "Finished", &secondStarted)}

		result, status, _, _ := runAllowance(t, allowanceDeps(fake, now))

		wantUntil := started.Add(time.Hour)
		if status != 3 || !result.Until.Equal(wantUntil) ||
			result.URL != "https://example.test/pull/6" {
			t.Fatalf("status = %d result = %+v, want spent until %s at label URL", status, result, wantUntil)
		}
	})

	t.Run("no check run or a no-review check run falls back to trigger time", func(t *testing.T) {
		firstAt := now.Add(-30 * time.Minute)
		secondAt := now.Add(-20 * time.Minute)
		firstReview := firstAt.Add(5 * time.Minute)
		secondReview := secondAt.Add(5 * time.Minute)
		skippedAt := firstAt.Add(43 * time.Second)
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", firstAt, "https://example.test/pull/6#a"),
			coderabbitComment("me", "@coderabbitai review", secondAt, "https://example.test/pull/7#b"),
		}
		fake.prReviews[6] = []gh.Review{
			coderabbitReview("COMMENTED", "review body", firstReview, diffA),
		}
		fake.prReviews[7] = []gh.Review{
			coderabbitReview("COMMENTED", "review body", secondReview, diffB),
		}
		fake.checkRuns[diffA] = []gh.CheckRun{
			testRun(1, "completed", "Review skipped: excluded by label configuration", &skippedAt),
		}

		result, status, _, _ := runAllowance(t, allowanceDeps(fake, now))

		wantUntil := firstAt.Add(time.Hour)
		if status != 3 || !result.Until.Equal(wantUntil) || result.URL != "https://example.test/pull/6#a" {
			t.Fatalf("status = %d result = %+v, want fallback to trigger time", status, result)
		}
	})

	t.Run("an old trigger whose review started inside the hour still counts", func(t *testing.T) {
		oldTrigger := now.Add(-90 * time.Minute)
		oldStarted := now.Add(-25 * time.Minute)
		oldReview := now.Add(-20 * time.Minute)
		recentTrigger := now.Add(-15 * time.Minute)
		recentStarted := now.Add(-10 * time.Minute)
		recentReview := now.Add(-5 * time.Minute)
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", oldTrigger, "https://example.test/pull/6#old"),
			coderabbitComment("me", "@coderabbitai review", recentTrigger, "https://example.test/pull/7#new"),
		}
		fake.prReviews[6] = []gh.Review{
			coderabbitReview("COMMENTED", "review body", oldReview, diffA),
		}
		fake.prReviews[7] = []gh.Review{
			coderabbitReview("COMMENTED", "review body", recentReview, diffB),
		}
		fake.checkRuns[diffA] = []gh.CheckRun{testRun(1, "completed", "Finished", &oldStarted)}
		fake.checkRuns[diffB] = []gh.CheckRun{testRun(2, "completed", "Finished", &recentStarted)}

		result, status, _, _ := runAllowance(t, allowanceDeps(fake, now))

		wantUntil := oldStarted.Add(time.Hour)
		if status != 3 || !result.Until.Equal(wantUntil) || result.URL != "https://example.test/pull/6#old" {
			t.Fatalf("status = %d result = %+v, want old trigger anchored at %s", status, result, wantUntil)
		}
	})

	t.Run("a trigger older than the lookback is ignored", func(t *testing.T) {
		oldTrigger := now.Add(-25 * time.Hour)
		oldReview := now.Add(-20 * time.Minute)
		oldStarted := now.Add(-25 * time.Minute)
		recentTrigger := now.Add(-15 * time.Minute)
		recentReview := now.Add(-10 * time.Minute)
		recentStarted := now.Add(-10 * time.Minute)
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", oldTrigger, "https://example.test/pull/6#old"),
			coderabbitComment("me", "@coderabbitai review", recentTrigger, "https://example.test/pull/7#new"),
		}
		fake.prReviews[6] = []gh.Review{
			coderabbitReview("COMMENTED", "review body", oldReview, diffA),
		}
		fake.prReviews[7] = []gh.Review{
			coderabbitReview("COMMENTED", "review body", recentReview, diffB),
		}
		fake.checkRuns[diffA] = []gh.CheckRun{testRun(1, "completed", "Finished", &oldStarted)}
		fake.checkRuns[diffB] = []gh.CheckRun{testRun(2, "completed", "Finished", &recentStarted)}

		_, status, stdout, _ := runAllowance(t, allowanceDeps(fake, now))

		assertFreeAllowance(t, status, stdout)
	})

	t.Run("an anchor at exactly one hour is excluded", func(t *testing.T) {
		cutoff := now.Add(-time.Hour)
		triggerAt := now.Add(-70 * time.Minute)
		reviewAt := now.Add(-50 * time.Minute)
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", triggerAt, "https://example.test/pull/6#a"),
			coderabbitComment("me", "@coderabbitai review", triggerAt, "https://example.test/pull/7#b"),
		}
		fake.prReviews[6] = []gh.Review{
			coderabbitReview("COMMENTED", "review body", reviewAt, diffA),
		}
		fake.prReviews[7] = []gh.Review{
			coderabbitReview("COMMENTED", "review body", reviewAt, diffB),
		}
		fake.checkRuns[diffA] = []gh.CheckRun{testRun(1, "completed", "Finished", &cutoff)}
		fake.checkRuns[diffB] = []gh.CheckRun{testRun(2, "completed", "Finished", &cutoff)}

		_, status, stdout, _ := runAllowance(t, allowanceDeps(fake, now))

		assertFreeAllowance(t, status, stdout)
	})

	t.Run("pending trigger anchors at an in-progress head check run", func(t *testing.T) {
		firstAt := now.Add(-10 * time.Minute)
		secondAt := now.Add(-5 * time.Minute)
		started := now.Add(-8 * time.Minute)
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", firstAt, "https://example.test/pull/6#a"),
			coderabbitComment("me", "@coderabbitai review", secondAt, "https://example.test/pull/7#b"),
		}
		fake.prHeads[6] = diffA
		fake.prHeads[7] = diffB
		fake.checkRuns[diffA] = []gh.CheckRun{
			testRun(1, "in_progress", "Review in progress", &started),
		}

		result, status, _, _ := runAllowance(t, allowanceDeps(fake, now))

		wantUntil := started.Add(time.Hour)
		if status != 3 || !result.Until.Equal(wantUntil) || result.URL != "https://example.test/pull/6#a" {
			t.Fatalf("status = %d result = %+v, want pending anchor at %s", status, result, wantUntil)
		}
	})

	t.Run("a trigger inside the lookback counts when its review started inside the hour", func(t *testing.T) {
		oldTrigger := now.Add(-(23*time.Hour + 45*time.Minute))
		oldStarted := now.Add(-25 * time.Minute)
		oldReview := now.Add(-20 * time.Minute)
		recentTrigger := now.Add(-15 * time.Minute)
		recentStarted := now.Add(-10 * time.Minute)
		recentReview := now.Add(-5 * time.Minute)
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", oldTrigger, "https://example.test/pull/6#old"),
			coderabbitComment("me", "@coderabbitai review", recentTrigger, "https://example.test/pull/7#new"),
		}
		fake.prReviews[6] = []gh.Review{
			coderabbitReview("COMMENTED", "review body", oldReview, diffA),
		}
		fake.prReviews[7] = []gh.Review{
			coderabbitReview("COMMENTED", "review body", recentReview, diffB),
		}
		fake.checkRuns[diffA] = []gh.CheckRun{testRun(1, "completed", "Finished", &oldStarted)}
		fake.checkRuns[diffB] = []gh.CheckRun{testRun(2, "completed", "Finished", &recentStarted)}

		result, status, _, _ := runAllowance(t, allowanceDeps(fake, now))

		wantUntil := oldStarted.Add(time.Hour)
		if status != 3 || !result.Until.Equal(wantUntil) || result.URL != "https://example.test/pull/6#old" {
			t.Fatalf("status = %d result = %+v, want spent until %s at the old trigger", status, result, wantUntil)
		}
	})

	t.Run("a trigger just outside the 24-hour lookback is ignored", func(t *testing.T) {
		oldTrigger := now.Add(-(24*time.Hour + 10*time.Minute))
		oldReview := now.Add(-20 * time.Minute)
		oldStarted := now.Add(-25 * time.Minute)
		recentTrigger := now.Add(-15 * time.Minute)
		recentReview := now.Add(-5 * time.Minute)
		recentStarted := now.Add(-10 * time.Minute)
		fake := newAllowanceFake()
		fake.comments[1] = []gh.IssueComment{
			coderabbitComment("me", "@coderabbitai review", oldTrigger, "https://example.test/pull/6#old"),
			coderabbitComment("me", "@coderabbitai review", recentTrigger, "https://example.test/pull/7#new"),
		}
		fake.prReviews[6] = []gh.Review{
			coderabbitReview("COMMENTED", "review body", oldReview, diffA),
		}
		fake.prReviews[7] = []gh.Review{
			coderabbitReview("COMMENTED", "review body", recentReview, diffB),
		}
		fake.checkRuns[diffA] = []gh.CheckRun{testRun(1, "completed", "Finished", &oldStarted)}
		fake.checkRuns[diffB] = []gh.CheckRun{testRun(2, "completed", "Finished", &recentStarted)}

		_, status, stdout, _ := runAllowance(t, allowanceDeps(fake, now))

		assertFreeAllowance(t, status, stdout)
	})
}

func TestAllowanceBoundsCheckRunByPairedReview(t *testing.T) {
	now := allowanceTestNow
	firstTrigger := now.Add(-90 * time.Minute)
	firstReview := now.Add(-80 * time.Minute)
	secondTrigger := now.Add(-20 * time.Minute)
	secondReview := now.Add(-10 * time.Minute)
	started := now.Add(-15 * time.Minute)
	fake := newAllowanceFake()
	fake.comments[1] = []gh.IssueComment{
		coderabbitComment("me", "@coderabbitai review", firstTrigger, "https://example.test/pull/6#first"),
		coderabbitComment("me", "@coderabbitai review", secondTrigger, "https://example.test/pull/6#second"),
	}
	fake.prReviews[6] = []gh.Review{
		coderabbitReview("COMMENTED", "review body", firstReview, diffA),
		coderabbitReview("COMMENTED", "review body", secondReview, diffA),
	}
	fake.checkRuns[diffA] = []gh.CheckRun{testRun(1, "completed", "Finished", &started)}

	_, status, stdout, _ := runAllowance(t, allowanceDeps(fake, now))

	assertFreeAllowance(t, status, stdout)
}

func TestAllowanceUnknownHeadReadsPRHead(t *testing.T) {
	now := allowanceTestNow
	firstTrigger := now.Add(-20 * time.Minute)
	firstStarted := now.Add(-19 * time.Minute)
	secondTrigger := now.Add(-10 * time.Minute)
	secondStarted := now.Add(-9 * time.Minute)
	fake := newAllowanceFake()
	fake.comments[1] = []gh.IssueComment{
		coderabbitComment("me", "@coderabbitai review", firstTrigger, "https://example.test/pull/6#a"),
		coderabbitComment("me", "@coderabbitai review", secondTrigger, "https://example.test/pull/7#b"),
	}
	fake.prTimeline[6] = []timelineEvent{
		coderabbitMoveEvent("head_ref_force_pushed", now.Add(-25*time.Minute)),
	}
	fake.prHeads[6] = diffA
	fake.prHeads[7] = diffB
	fake.checkRuns[diffA] = []gh.CheckRun{testRun(1, "in_progress", "Review in progress", &firstStarted)}
	fake.checkRuns[diffB] = []gh.CheckRun{testRun(2, "in_progress", "Review in progress", &secondStarted)}

	result, status, _, _ := runAllowance(t, allowanceDeps(fake, now))

	wantUntil := firstStarted.Add(time.Hour)
	if status != 3 || !result.Until.Equal(wantUntil) || result.URL != "https://example.test/pull/6#a" {
		t.Fatalf("status = %d result = %+v, want spent until %s at PR 6", status, result, wantUntil)
	}
	for _, call := range fake.calls {
		if strings.Contains(call, "/commits/"+unknownHead+"/") {
			t.Fatalf("unexpected check-run call for sentinel head: %q", call)
		}
	}
}
