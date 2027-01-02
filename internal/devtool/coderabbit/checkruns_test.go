package coderabbit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
)

var checkRunsPathPattern = regexp.MustCompile(
	`^repos/\{owner\}/\{repo\}/commits/([^/]+)/check-runs\?.*page=([0-9]+)$`,
)

type slotFakeGH struct {
	mu         sync.Mutex
	runs       map[string][]gh.CheckRun
	heads      map[int]string
	runErr     error
	headErr    map[int]error
	runCalls   map[string]int
	headCalls  map[int]int
	unexpected []string
}

func newSlotFakeGH() *slotFakeGH {
	return &slotFakeGH{
		runs:      map[string][]gh.CheckRun{},
		heads:     map[int]string{},
		headErr:   map[int]error{},
		runCalls:  map[string]int{},
		headCalls: map[int]int{},
	}
}

func (f *slotFakeGH) runner() gh.Runner {
	return gh.RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		if len(args) >= 2 && args[0] == "api" {
			if match := checkRunsPathPattern.FindStringSubmatch(args[1]); match != nil {
				return f.serveCheckRuns(match)
			}
		}
		if len(args) == 5 && args[0] == "pr" && args[1] == "view" && args[3] == "--json" && args[4] == "headRefOid" {
			return f.serveHead(args[2])
		}
		f.mu.Lock()
		f.unexpected = append(f.unexpected, strings.Join(args, " "))
		f.mu.Unlock()
		return "", fmt.Errorf("unexpected gh call: %s", strings.Join(args, " "))
	})
}

func (f *slotFakeGH) serveCheckRuns(match []string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	commit := match[1]
	page, _ := strconv.Atoi(match[2])
	f.runCalls[commit]++
	if f.runErr != nil {
		return "", f.runErr
	}
	runs := []gh.CheckRun{}
	if page == 1 {
		runs = f.runs[commit]
	}
	data, err := json.Marshal(map[string]any{
		"total_count": len(f.runs[commit]),
		"check_runs":  runs,
	})
	return string(data), err
}

func (f *slotFakeGH) serveHead(prValue string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	pr, _ := strconv.Atoi(prValue)
	f.headCalls[pr]++
	if err := f.headErr[pr]; err != nil {
		return "", err
	}
	data, err := json.Marshal(map[string]string{"headRefOid": f.heads[pr]})
	return string(data), err
}

func slotRun(
	id int64,
	name, appSlug, status, title string,
	started *time.Time,
) gh.CheckRun {
	run := gh.CheckRun{ID: id, Name: name, Status: status}
	run.App.Slug = appSlug
	run.Output.Title = title
	if started != nil {
		value := started.UTC().Format(time.RFC3339)
		run.StartedAt = &value
	}
	return run
}

func testRun(id int64, status, title string, started *time.Time) gh.CheckRun {
	return slotRun(id, "CodeRabbit", "coderabbitai", status, title, started)
}

func assertAnchor(t *testing.T, got, want time.Time) {
	t.Helper()
	if !got.Equal(want) {
		t.Fatalf("anchor = %s, want %s", got, want)
	}
}

func TestResolveSlotAnchorsCharged(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	triggerAt := now.Add(-20 * time.Minute)
	started := triggerAt.Add(43 * time.Second)
	const commit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	t.Run("matching check run wins", func(t *testing.T) {
		fake := newSlotFakeGH()
		fake.runs[commit] = []gh.CheckRun{testRun(1, "completed", "Finished", &started)}
		slots := []trigger{{at: triggerAt, url: "https://example.test/pull/1", commit: commit}}

		resolved, err := resolveSlotAnchors(context.Background(), fake.runner(), slots, now)
		if err != nil {
			t.Fatalf("resolveSlotAnchors: %v", err)
		}
		if len(resolved) != 1 {
			t.Fatalf("len(resolved) = %d, want 1", len(resolved))
		}
		assertAnchor(t, resolved[0].anchor, started)
		if resolved[0].url != slots[0].url {
			t.Fatalf("url = %q, want %q", resolved[0].url, slots[0].url)
		}
	})

	t.Run("no matching check run falls back to trigger time", func(t *testing.T) {
		fake := newSlotFakeGH()
		slots := []trigger{{at: triggerAt, url: "https://example.test/pull/1", commit: commit}}

		resolved, err := resolveSlotAnchors(context.Background(), fake.runner(), slots, now)
		if err != nil {
			t.Fatalf("resolveSlotAnchors: %v", err)
		}
		assertAnchor(t, resolved[0].anchor, triggerAt)
	})

	t.Run("slot without a target commit falls back without reading check runs", func(t *testing.T) {
		fake := newSlotFakeGH()
		slots := []trigger{{at: triggerAt, url: "https://example.test/pull/1"}}

		resolved, err := resolveSlotAnchors(context.Background(), fake.runner(), slots, now)
		if err != nil {
			t.Fatalf("resolveSlotAnchors: %v", err)
		}
		assertAnchor(t, resolved[0].anchor, triggerAt)
		if len(fake.runCalls) != 0 {
			t.Fatalf("check-run calls = %v, want none", fake.runCalls)
		}
	})

	t.Run("equal trigger times sort by url", func(t *testing.T) {
		fake := newSlotFakeGH()
		slots := []trigger{
			{at: triggerAt, url: "b", commit: commit},
			{at: triggerAt, url: "a", commit: commit},
		}

		resolved, err := resolveSlotAnchors(context.Background(), fake.runner(), slots, now)
		if err != nil {
			t.Fatalf("resolveSlotAnchors: %v", err)
		}
		if resolved[0].url != "a" || resolved[1].url != "b" {
			t.Fatalf("resolved urls = [%s %s], want [a b]", resolved[0].url, resolved[1].url)
		}
	})

	t.Run("charged slot accepts an in-progress check run", func(t *testing.T) {
		fake := newSlotFakeGH()
		started := triggerAt.Add(time.Minute)
		fake.runs[commit] = []gh.CheckRun{testRun(1, "in_progress", "Review in progress", &started)}
		slots := []trigger{{at: triggerAt, url: "charged", commit: commit}}

		resolved, err := resolveSlotAnchors(context.Background(), fake.runner(), slots, now)
		if err != nil {
			t.Fatalf("resolveSlotAnchors: %v", err)
		}
		assertAnchor(t, resolved[0].anchor, started)
	})

	t.Run("unfiltered trigger claims the run before an older filtered label", func(t *testing.T) {
		fake := newSlotFakeGH()
		labelAt := triggerAt.Add(-time.Minute)
		started := triggerAt.Add(time.Minute)
		fake.runs[commit] = []gh.CheckRun{testRun(1, "in_progress", "Review in progress", &started)}
		slots := []trigger{
			{at: labelAt, url: "label", commit: commit, label: true, labelFiltered: true},
			{at: triggerAt, url: "comment", commit: commit},
		}

		resolved, err := resolveSlotAnchors(context.Background(), fake.runner(), slots, now)
		if err != nil {
			t.Fatalf("resolveSlotAnchors: %v", err)
		}
		assertAnchor(t, resolved[0].anchor, labelAt)
		assertAnchor(t, resolved[1].anchor, started)
	})

	t.Run("skips a queued run before a completed one", func(t *testing.T) {
		fake := newSlotFakeGH()
		queuedAt := triggerAt.Add(time.Minute)
		completedAt := triggerAt.Add(2 * time.Minute)
		fake.runs[commit] = []gh.CheckRun{
			testRun(1, "queued", "Finished", &queuedAt),
			testRun(2, "completed", "Finished", &completedAt),
		}
		slots := []trigger{{at: triggerAt, url: "charged", commit: commit}}

		resolved, err := resolveSlotAnchors(context.Background(), fake.runner(), slots, now)
		if err != nil {
			t.Fatalf("resolveSlotAnchors: %v", err)
		}
		assertAnchor(t, resolved[0].anchor, completedAt)
	})

	t.Run("boundaries at trigger and now are accepted", func(t *testing.T) {
		fake := newSlotFakeGH()
		fake.runs[commit] = []gh.CheckRun{
			testRun(1, "completed", "Finished", &triggerAt),
			testRun(2, "completed", "Finished", &now),
		}
		slots := []trigger{
			{at: triggerAt, url: "a", commit: commit},
			{at: triggerAt, url: "b", commit: commit},
		}

		resolved, err := resolveSlotAnchors(context.Background(), fake.runner(), slots, now)
		if err != nil {
			t.Fatalf("resolveSlotAnchors: %v", err)
		}
		assertAnchor(t, resolved[0].anchor, triggerAt)
		assertAnchor(t, resolved[1].anchor, now)
	})

	t.Run("rejects a run that starts after the paired review", func(t *testing.T) {
		fake := newSlotFakeGH()
		started := triggerAt.Add(43 * time.Second)
		reviewedAt := triggerAt.Add(30 * time.Second)
		fake.runs[commit] = []gh.CheckRun{testRun(1, "completed", "Finished", &started)}
		slots := []trigger{{
			at:         triggerAt,
			url:        "charged",
			commit:     commit,
			reviewedAt: reviewedAt,
		}}

		resolved, err := resolveSlotAnchors(context.Background(), fake.runner(), slots, now)
		if err != nil {
			t.Fatalf("resolveSlotAnchors: %v", err)
		}
		assertAnchor(t, resolved[0].anchor, triggerAt)
	})

	t.Run("accepts a run at the paired review timestamp", func(t *testing.T) {
		fake := newSlotFakeGH()
		started := triggerAt.Add(43 * time.Second)
		fake.runs[commit] = []gh.CheckRun{testRun(1, "completed", "Finished", &started)}
		slots := []trigger{{
			at:         triggerAt,
			url:        "charged",
			commit:     commit,
			reviewedAt: started,
		}}

		resolved, err := resolveSlotAnchors(context.Background(), fake.runner(), slots, now)
		if err != nil {
			t.Fatalf("resolveSlotAnchors: %v", err)
		}
		assertAnchor(t, resolved[0].anchor, started)
	})

	t.Run("an expired trigger does not consume a newer trigger's run", func(t *testing.T) {
		fake := newSlotFakeGH()
		oldTrigger := now.Add(-2 * time.Hour)
		oldReview := now.Add(-110 * time.Minute)
		newTrigger := now.Add(-20 * time.Minute)
		newReview := now.Add(-5 * time.Minute)
		started := now.Add(-10 * time.Minute)
		fake.runs[commit] = []gh.CheckRun{testRun(1, "completed", "Finished", &started)}
		slots := []trigger{
			{at: oldTrigger, url: "old", commit: commit, reviewedAt: oldReview},
			{at: newTrigger, url: "new", commit: commit, reviewedAt: newReview},
		}

		resolved, err := resolveSlotAnchors(context.Background(), fake.runner(), slots, now)
		if err != nil {
			t.Fatalf("resolveSlotAnchors: %v", err)
		}
		assertAnchor(t, resolved[0].anchor, oldTrigger)
		assertAnchor(t, resolved[1].anchor, started)
	})
}

func TestResolveSlotAnchorsOneToOne(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	const commit = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	first := now.Add(-30 * time.Minute)
	second := now.Add(-20 * time.Minute)
	third := now.Add(-10 * time.Minute)
	firstRun := first.Add(10 * time.Second)
	secondRun := second.Add(20 * time.Second)
	fake := newSlotFakeGH()
	fake.runs[commit] = []gh.CheckRun{
		testRun(2, "completed", "Finished", &secondRun),
		testRun(1, "completed", "Finished", &firstRun),
	}
	slots := []trigger{
		{at: second, url: "second", commit: commit},
		{at: third, url: "third", commit: commit},
		{at: first, url: "first", commit: commit},
	}

	resolved, err := resolveSlotAnchors(context.Background(), fake.runner(), slots, now)
	if err != nil {
		t.Fatalf("resolveSlotAnchors: %v", err)
	}
	orderedURLs := make([]string, 0, len(resolved))
	byURL := map[string]trigger{}
	for _, slot := range resolved {
		orderedURLs = append(orderedURLs, slot.url)
		byURL[slot.url] = slot
	}
	if !slices.Equal(orderedURLs, []string{"first", "second", "third"}) {
		t.Fatalf("resolved order = %v, want sorted by trigger time", orderedURLs)
	}
	assertAnchor(t, byURL["first"].anchor, firstRun)
	assertAnchor(t, byURL["second"].anchor, secondRun)
	assertAnchor(t, byURL["third"].anchor, third)
	if fake.runCalls[commit] != 1 {
		t.Fatalf("check-run calls = %d, want 1 cached listing", fake.runCalls[commit])
	}
}

func TestResolveSlotAnchorsFiltersRuns(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	triggerAt := now.Add(-20 * time.Minute)
	const commit = "cccccccccccccccccccccccccccccccccccccccc"
	after := triggerAt.Add(time.Minute)
	before := triggerAt.Add(-time.Second)
	future := now.Add(time.Second)
	empty := ""
	fake := newSlotFakeGH()
	fake.runs[commit] = []gh.CheckRun{
		slotRun(1, "Other", "coderabbitai", "completed", "Finished", &after),
		slotRun(2, "CodeRabbit", "other-app", "completed", "Finished", &after),
		testRun(3, "in_progress", "Review skipped: excluded by label configuration", &after),
		testRun(4, "in_progress", "Review rate limited", &after),
		testRun(5, "in_progress", "Review paused", &after),
		testRun(6, "in_progress", "Too many files to review", &after),
		testRun(7, "completed", "Finished", &before),
		testRun(8, "completed", "Finished", &future),
		testRun(9, "queued", "Finished", &after),
		testRun(10, "completed", "Finished", nil),
		func() gh.CheckRun {
			run := testRun(11, "completed", "Finished", nil)
			run.StartedAt = &empty
			return run
		}(),
	}
	slots := []trigger{{at: triggerAt, url: "trigger", commit: commit}}

	resolved, err := resolveSlotAnchors(context.Background(), fake.runner(), slots, now)
	if err != nil {
		t.Fatalf("resolveSlotAnchors: %v", err)
	}
	assertAnchor(t, resolved[0].anchor, triggerAt)
}

func TestResolveSlotAnchorsPending(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	triggerAt := now.Add(-20 * time.Minute)
	const head = "dddddddddddddddddddddddddddddddddddddddd"
	completedAt := triggerAt.Add(time.Minute)
	inProgressAt := triggerAt.Add(2 * time.Minute)
	fake := newSlotFakeGH()
	fake.runs[head] = []gh.CheckRun{
		testRun(1, "completed", "Finished", &completedAt),
		testRun(2, "in_progress", "Review in progress", &inProgressAt),
	}

	t.Run("uses only an in-progress run on the head", func(t *testing.T) {
		slots := []trigger{{
			at:      triggerAt,
			url:     "pending",
			head:    head,
			pending: true,
		}}

		resolved, err := resolveSlotAnchors(context.Background(), fake.runner(), slots, now)
		if err != nil {
			t.Fatalf("resolveSlotAnchors: %v", err)
		}
		assertAnchor(t, resolved[0].anchor, inProgressAt)
	})

	t.Run("falls back without an in-progress run", func(t *testing.T) {
		other := "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
		fake.runs[other] = []gh.CheckRun{testRun(3, "completed", "Finished", &completedAt)}
		slots := []trigger{{
			at:      triggerAt,
			url:     "pending",
			head:    other,
			pending: true,
		}}

		resolved, err := resolveSlotAnchors(context.Background(), fake.runner(), slots, now)
		if err != nil {
			t.Fatalf("resolveSlotAnchors: %v", err)
		}
		assertAnchor(t, resolved[0].anchor, triggerAt)
	})

	t.Run("pending slot without head or pull request falls back", func(t *testing.T) {
		fake := newSlotFakeGH()
		slots := []trigger{{at: triggerAt, url: "pending", pending: true}}

		resolved, err := resolveSlotAnchors(context.Background(), fake.runner(), slots, now)
		if err != nil {
			t.Fatalf("resolveSlotAnchors: %v", err)
		}
		assertAnchor(t, resolved[0].anchor, triggerAt)
	})

	t.Run("reads and caches the PR head", func(t *testing.T) {
		fake := newSlotFakeGH()
		fake.heads[7] = head
		fake.runs[head] = []gh.CheckRun{testRun(4, "in_progress", "Review in progress", &inProgressAt)}
		slots := []trigger{{
			at:          triggerAt,
			url:         "pending",
			pullRequest: 7,
			pending:     true,
		}}

		resolved, err := resolveSlotAnchors(context.Background(), fake.runner(), slots, now)
		if err != nil {
			t.Fatalf("resolveSlotAnchors: %v", err)
		}
		assertAnchor(t, resolved[0].anchor, inProgressAt)
		if fake.headCalls[7] != 1 {
			t.Fatalf("head calls = %d, want 1", fake.headCalls[7])
		}
	})

	t.Run("charged review keeps the pending anchor", func(t *testing.T) {
		fake := newSlotFakeGH()
		fake.runs[head] = []gh.CheckRun{testRun(5, "in_progress", "Review in progress", &inProgressAt)}
		pendingSlots := []trigger{{at: triggerAt, url: "pending", head: head, pending: true}}
		pendingResolved, err := resolveSlotAnchors(context.Background(), fake.runner(), pendingSlots, now)
		if err != nil {
			t.Fatalf("resolve pending: %v", err)
		}
		fake.runs[head] = []gh.CheckRun{testRun(5, "completed", "Finished", &inProgressAt)}
		chargedSlots := []trigger{{at: triggerAt, url: "pending", commit: head}}
		chargedResolved, err := resolveSlotAnchors(context.Background(), fake.runner(), chargedSlots, now)
		if err != nil {
			t.Fatalf("resolve charged: %v", err)
		}
		assertAnchor(t, pendingResolved[0].anchor, inProgressAt)
		assertAnchor(t, chargedResolved[0].anchor, pendingResolved[0].anchor)
	})

	t.Run("caches the PR head across pending slots", func(t *testing.T) {
		fake := newSlotFakeGH()
		fake.heads[7] = head
		firstStarted := triggerAt.Add(time.Minute)
		secondStarted := triggerAt.Add(2 * time.Minute)
		fake.runs[head] = []gh.CheckRun{
			testRun(4, "in_progress", "Review in progress", &firstStarted),
			testRun(5, "in_progress", "Review in progress", &secondStarted),
		}
		slots := []trigger{
			{at: triggerAt, url: "a", pullRequest: 7, pending: true},
			{at: triggerAt, url: "b", pullRequest: 7, pending: true},
		}

		resolved, err := resolveSlotAnchors(context.Background(), fake.runner(), slots, now)
		if err != nil {
			t.Fatalf("resolveSlotAnchors: %v", err)
		}
		if fake.headCalls[7] != 1 {
			t.Fatalf("head calls = %d, want 1 cached read", fake.headCalls[7])
		}
		assertAnchor(t, resolved[0].anchor, firstStarted)
		assertAnchor(t, resolved[1].anchor, secondStarted)
	})

	t.Run("unknown head sentinel reads and caches the PR head", func(t *testing.T) {
		fake := newSlotFakeGH()
		fake.heads[7] = head
		fake.runs[head] = []gh.CheckRun{testRun(6, "in_progress", "Review in progress", &inProgressAt)}
		slots := []trigger{{
			at:          triggerAt,
			url:         "pending",
			head:        unknownHead,
			pullRequest: 7,
			pending:     true,
		}}

		resolved, err := resolveSlotAnchors(context.Background(), fake.runner(), slots, now)
		if err != nil {
			t.Fatalf("resolveSlotAnchors: %v", err)
		}
		assertAnchor(t, resolved[0].anchor, inProgressAt)
		if fake.headCalls[7] != 1 {
			t.Fatalf("head calls = %d, want 1", fake.headCalls[7])
		}
		if fake.runCalls[unknownHead] != 0 {
			t.Fatalf("unknown head check-run calls = %d, want 0", fake.runCalls[unknownHead])
		}
	})

	t.Run("known head does not read the PR head", func(t *testing.T) {
		fake := newSlotFakeGH()
		fake.heads[7] = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
		fake.runs[head] = []gh.CheckRun{testRun(7, "in_progress", "Review in progress", &inProgressAt)}
		slots := []trigger{{
			at:          triggerAt,
			url:         "pending",
			head:        head,
			pullRequest: 7,
			pending:     true,
		}}

		resolved, err := resolveSlotAnchors(context.Background(), fake.runner(), slots, now)
		if err != nil {
			t.Fatalf("resolveSlotAnchors: %v", err)
		}
		assertAnchor(t, resolved[0].anchor, inProgressAt)
		if fake.headCalls[7] != 0 {
			t.Fatalf("head calls = %d, want 0", fake.headCalls[7])
		}
	})
}

func TestResolveSlotAnchorsErrors(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	triggerAt := now.Add(-20 * time.Minute)
	const commit = "ffffffffffffffffffffffffffffffffffffffff"

	t.Run("malformed started_at", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			id   int64
			make func() gh.CheckRun
		}{
			{
				name: "eligible completed run",
				id:   42,
				make: func() gh.CheckRun { return testRun(42, "completed", "Finished", nil) },
			},
			{
				name: "queued run",
				id:   43,
				make: func() gh.CheckRun { return testRun(43, "queued", "Finished", nil) },
			},
			{
				name: "no-review title",
				id:   44,
				make: func() gh.CheckRun {
					return testRun(44, "in_progress", "Review skipped: excluded by label configuration", nil)
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fake := newSlotFakeGH()
				bad := "not-a-time"
				run := tc.make()
				run.StartedAt = &bad
				fake.runs[commit] = []gh.CheckRun{run}
				slots := []trigger{{at: triggerAt, url: "trigger", commit: commit}}

				_, err := resolveSlotAnchors(context.Background(), fake.runner(), slots, now)

				if err == nil || !strings.Contains(err.Error(), strconv.FormatInt(tc.id, 10)) {
					t.Fatalf("err = %v, want error naming check run %d", err, tc.id)
				}
			})
		}
	})

	t.Run("check-run read error", func(t *testing.T) {
		wantErr := errors.New("check runs unavailable")
		fake := newSlotFakeGH()
		fake.runErr = wantErr
		slots := []trigger{{at: triggerAt, url: "trigger", commit: commit}}

		_, err := resolveSlotAnchors(context.Background(), fake.runner(), slots, now)

		if !errors.Is(err, wantErr) {
			t.Fatalf("err = %v, want %v", err, wantErr)
		}
		if fake.runCalls[commit] != 1 {
			t.Fatalf("check-run calls = %d, want 1", fake.runCalls[commit])
		}
	})

	t.Run("pending head read error", func(t *testing.T) {
		wantErr := errors.New("head unavailable")
		fake := newSlotFakeGH()
		fake.headErr[9] = wantErr
		slots := []trigger{{
			at:          triggerAt,
			url:         "trigger",
			pullRequest: 9,
			pending:     true,
		}}

		_, err := resolveSlotAnchors(context.Background(), fake.runner(), slots, now)

		if !errors.Is(err, wantErr) {
			t.Fatalf("err = %v, want %v", err, wantErr)
		}
		if fake.headCalls[9] != 1 {
			t.Fatalf("head calls = %d, want 1", fake.headCalls[9])
		}
	})

	t.Run("pending pull request without a head commit", func(t *testing.T) {
		fake := newSlotFakeGH()
		fake.heads[8] = "   "
		slots := []trigger{{
			at:          triggerAt,
			url:         "trigger",
			pullRequest: 8,
			pending:     true,
		}}

		_, err := resolveSlotAnchors(context.Background(), fake.runner(), slots, now)

		if err == nil || !strings.Contains(err.Error(), "pull request #8 has no head commit") {
			t.Fatalf("err = %v, want missing head commit", err)
		}
	})
}

func TestPrefetchHeadsSkipsAndDeduplicates(t *testing.T) {
	fake := newSlotFakeGH()
	fake.heads[8] = "head8"
	fake.heads[9] = "head9"
	fake.heads[10] = "head10"
	resolver := &slotAnchorResolver{
		runner: fake.runner(),
		heads:  map[int]string{},
	}
	slots := []trigger{
		{commit: "charged", pullRequest: 6},
		{pending: true, head: "known", pullRequest: 7},
		{pending: true, pullRequest: 8},
		{pending: true, pullRequest: 8},
		{pending: true, head: unknownHead, pullRequest: 9},
		{pending: true, pullRequest: 10},
	}

	if err := resolver.prefetchHeads(context.Background(), slots); err != nil {
		t.Fatalf("prefetchHeads: %v", err)
	}
	for _, pullRequest := range []int{6, 7} {
		if fake.headCalls[pullRequest] != 0 {
			t.Fatalf("head calls for #%d = %d, want 0", pullRequest, fake.headCalls[pullRequest])
		}
	}
	for pullRequest, want := range map[int]string{8: "head8", 9: "head9", 10: "head10"} {
		if fake.headCalls[pullRequest] != 1 {
			t.Fatalf("head calls for #%d = %d, want 1", pullRequest, fake.headCalls[pullRequest])
		}
		if got := resolver.heads[pullRequest]; got != want {
			t.Fatalf("resolver.heads[%d] = %q, want %q", pullRequest, got, want)
		}
	}
}

func TestPrefetchRunsSkipsAndDeduplicates(t *testing.T) {
	fake := newSlotFakeGH()
	resolver := &slotAnchorResolver{
		runner:       fake.runner(),
		runsByCommit: map[string][]gh.CheckRun{},
	}
	slots := []trigger{
		{},
		{commit: "first"},
		{commit: "first"},
		{commit: "second"},
	}

	if err := resolver.prefetchRuns(context.Background(), slots); err != nil {
		t.Fatalf("prefetchRuns: %v", err)
	}
	for _, commit := range []string{"first", "second"} {
		if fake.runCalls[commit] != 1 {
			t.Fatalf("check-run calls for %s = %d, want 1", commit, fake.runCalls[commit])
		}
		if _, ok := resolver.runsByCommit[commit]; !ok {
			t.Fatalf("runsByCommit missing %q", commit)
		}
	}
}

func TestSlotAnchorResolverCachedTarget(t *testing.T) {
	resolver := &slotAnchorResolver{
		heads: map[int]string{0: "head0", 7: "head7", 8: "head8"},
	}
	cases := []struct {
		name string
		slot trigger
		want string
	}{
		{
			name: "charged slot uses its commit over head and pull request",
			slot: trigger{pending: false, commit: "commit", head: "head", pullRequest: 7},
			want: "commit",
		},
		{
			name: "pending slot with known head uses its head",
			slot: trigger{pending: true, head: "head", commit: "commit", pullRequest: 7},
			want: "head",
		},
		{
			name: "pending slot with unknown sentinel uses cached pull request head",
			slot: trigger{pending: true, head: unknownHead, pullRequest: 7},
			want: "head7",
		},
		{
			name: "pending slot with missing head uses cached pull request head",
			slot: trigger{pending: true, pullRequest: 8},
			want: "head8",
		},
		{
			name: "pending slot without pull request has no target",
			slot: trigger{pending: true, pullRequest: 0},
			want: "",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := resolver.cachedTarget(testCase.slot); got != testCase.want {
				t.Fatalf("cachedTarget = %q, want %q", got, testCase.want)
			}
		})
	}
}

func TestCompareTriggerOrder(t *testing.T) {
	earlier := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	later := earlier.Add(time.Minute)
	cases := []struct {
		name        string
		left, right trigger
		wantSign    int
	}{
		{
			name:     "earlier time despite later url",
			left:     trigger{at: earlier, url: "z"},
			right:    trigger{at: later, url: "a"},
			wantSign: -1,
		},
		{
			name:     "later time despite earlier url",
			left:     trigger{at: later, url: "a"},
			right:    trigger{at: earlier, url: "z"},
			wantSign: 1,
		},
		{
			name:     "equal time earlier url",
			left:     trigger{at: earlier, url: "a"},
			right:    trigger{at: earlier, url: "b"},
			wantSign: -1,
		},
		{
			name:     "equal time later url",
			left:     trigger{at: earlier, url: "b"},
			right:    trigger{at: earlier, url: "a"},
			wantSign: 1,
		},
		{
			name:     "identical slot",
			left:     trigger{at: earlier, url: "a"},
			right:    trigger{at: earlier, url: "a"},
			wantSign: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := compareTriggerOrder(tc.left, tc.right)
			switch {
			case tc.wantSign < 0 && got >= 0:
				t.Fatalf("compareTriggerOrder = %d, want negative", got)
			case tc.wantSign > 0 && got <= 0:
				t.Fatalf("compareTriggerOrder = %d, want positive", got)
			case tc.wantSign == 0 && got != 0:
				t.Fatalf("compareTriggerOrder = %d, want zero", got)
			}
		})
	}
}

func TestSlotAnchorResolverBestRun(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	slotAt := now.Add(-30 * time.Minute)
	earlier := slotAt.Add(time.Minute)
	later := slotAt.Add(2 * time.Minute)
	newResolver := func() *slotAnchorResolver {
		return &slotAnchorResolver{now: now, used: map[int64]bool{}}
	}

	t.Run("malformed started_at returns zero values and the error", func(t *testing.T) {
		bad := "not-a-time"
		run := testRun(42, "completed", "Finished", nil)
		run.StartedAt = &bad
		bestAt, bestID, found, err := newResolver().bestRun(
			[]gh.CheckRun{run},
			trigger{at: slotAt, url: "trigger", commit: "c"},
		)
		if err == nil {
			t.Fatal("bestRun err = nil, want error")
		}
		if !bestAt.IsZero() || bestID != 0 || found {
			t.Fatalf("bestRun = (%s, %d, %t), want zero values and found false", bestAt, bestID, found)
		}
	})

	t.Run("missing started_at is skipped before a later run", func(t *testing.T) {
		started := later
		runs := []gh.CheckRun{
			testRun(1, "completed", "Finished", nil),
			testRun(2, "completed", "Finished", &started),
		}
		bestAt, bestID, found, err := newResolver().bestRun(
			runs,
			trigger{at: time.Time{}, url: "trigger", commit: "c"},
		)
		if err != nil {
			t.Fatalf("bestRun: %v", err)
		}
		if !found || bestID != 2 || !bestAt.Equal(started) {
			t.Fatalf("bestRun = (%s, %d, %t), want (%s, 2, true)", bestAt, bestID, found, started)
		}
	})

	t.Run("equal start times choose the lower run id", func(t *testing.T) {
		runs := []gh.CheckRun{
			testRun(20, "completed", "Finished", &earlier),
			testRun(10, "completed", "Finished", &earlier),
		}
		bestAt, bestID, found, err := newResolver().bestRun(
			runs,
			trigger{at: slotAt, url: "trigger", commit: "c"},
		)
		if err != nil {
			t.Fatalf("bestRun: %v", err)
		}
		if !found || bestID != 10 || !bestAt.Equal(earlier) {
			t.Fatalf("bestRun = (%s, %d, %t), want (%s, 10, true)", bestAt, bestID, found, earlier)
		}
	})

	t.Run("malformed started_at is not eligible", func(t *testing.T) {
		bad := "not-a-time"
		run := testRun(42, "completed", "Finished", nil)
		run.StartedAt = &bad
		started, eligible, err := newResolver().eligibleRunStart(
			run,
			trigger{at: slotAt, url: "trigger", commit: "c"},
		)
		if err == nil {
			t.Fatal("eligibleRunStart err = nil, want error")
		}
		if eligible || !started.IsZero() {
			t.Fatalf("eligibleRunStart = (%s, %t), want zero time and eligible false", started, eligible)
		}
	})

	t.Run("equal start times keep the lower id already chosen", func(t *testing.T) {
		runs := []gh.CheckRun{
			testRun(10, "completed", "Finished", &earlier),
			testRun(20, "completed", "Finished", &earlier),
		}
		bestAt, bestID, found, err := newResolver().bestRun(
			runs,
			trigger{at: slotAt, url: "trigger", commit: "c"},
		)
		if err != nil {
			t.Fatalf("bestRun: %v", err)
		}
		if !found || bestID != 10 || !bestAt.Equal(earlier) {
			t.Fatalf("bestRun = (%s, %d, %t), want (%s, 10, true)", bestAt, bestID, found, earlier)
		}
	})

	t.Run("earlier start time wins over a lower id", func(t *testing.T) {
		runs := []gh.CheckRun{
			testRun(20, "completed", "Finished", &earlier),
			testRun(10, "completed", "Finished", &later),
		}
		bestAt, bestID, found, err := newResolver().bestRun(
			runs,
			trigger{at: slotAt, url: "trigger", commit: "c"},
		)
		if err != nil {
			t.Fatalf("bestRun: %v", err)
		}
		if !found || bestID != 20 || !bestAt.Equal(earlier) {
			t.Fatalf("bestRun = (%s, %d, %t), want (%s, 20, true)", bestAt, bestID, found, earlier)
		}
	})
}

func TestCheckRunStartedAt(t *testing.T) {
	empty := ""
	t.Run("nil started_at is absent", func(t *testing.T) {
		started, ok, err := checkRunStartedAt(gh.CheckRun{ID: 1})
		if err != nil || ok || !started.IsZero() {
			t.Fatalf("checkRunStartedAt = (%s, %t, %v), want zero, false, nil", started, ok, err)
		}
	})

	t.Run("blank started_at is absent", func(t *testing.T) {
		run := gh.CheckRun{ID: 2, StartedAt: &empty}
		started, ok, err := checkRunStartedAt(run)
		if err != nil || ok || !started.IsZero() {
			t.Fatalf("checkRunStartedAt = (%s, %t, %v), want zero, false, nil", started, ok, err)
		}
	})

	t.Run("malformed started_at wraps the parse error", func(t *testing.T) {
		bad := "not-a-time"
		run := gh.CheckRun{ID: 3, StartedAt: &bad}
		started, ok, err := checkRunStartedAt(run)
		if err == nil {
			t.Fatal("checkRunStartedAt err = nil, want error")
		}
		if ok || !started.IsZero() {
			t.Fatalf("checkRunStartedAt = (%s, %t), want zero, false", started, ok)
		}
		if _, matched := errors.AsType[*time.ParseError](err); !matched {
			t.Fatalf("err = %v, want wrapped parse error", err)
		}
	})
}
