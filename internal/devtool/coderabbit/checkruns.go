package coderabbit

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/prreview"
)

type slotAnchorResolver struct {
	runner       gh.Runner
	now          time.Time
	runsByCommit map[string][]gh.CheckRun
	heads        map[int]string
	used         map[int64]bool
}

func resolveSlotAnchors(
	ctx context.Context,
	runner gh.Runner,
	slots []trigger,
	now time.Time,
) ([]trigger, error) {
	resolver := &slotAnchorResolver{
		runner:       runner,
		now:          now,
		runsByCommit: map[string][]gh.CheckRun{},
		heads:        map[int]string{},
		used:         map[int64]bool{},
	}
	ordered := slices.Clone(slots)
	slices.SortStableFunc(ordered, compareTriggerOrder)
	for _, labelPass := range []bool{false, true} {
		for index := range ordered {
			slot := &ordered[index]
			if slot.labelFiltered != labelPass {
				continue
			}
			slot.anchor = slot.at
			if err := resolver.resolve(ctx, slot); err != nil {
				return nil, err
			}
		}
	}
	return ordered, nil
}

func compareTriggerOrder(left, right trigger) int {
	if compared := left.at.Compare(right.at); compared != 0 {
		return compared
	}
	return strings.Compare(left.url, right.url)
}

func (r *slotAnchorResolver) resolve(ctx context.Context, slot *trigger) error {
	target := slot.commit
	if slot.pending {
		head, err := r.pendingHead(ctx, *slot)
		if err != nil {
			return err
		}
		target = head
	}
	if target == "" {
		return nil
	}
	runs, err := r.runsFor(ctx, target)
	if err != nil {
		return err
	}
	bestAt, bestID, found, err := r.bestRun(runs, *slot)
	if err != nil {
		return err
	}
	if found {
		r.used[bestID] = true
		slot.anchor = bestAt
		slot.runAnchored = true
	}
	return nil
}

func (r *slotAnchorResolver) runsFor(ctx context.Context, commit string) ([]gh.CheckRun, error) {
	if runs, ok := r.runsByCommit[commit]; ok {
		return runs, nil
	}
	runs, err := gh.CheckRuns(ctx, r.runner, commit)
	if err != nil {
		return nil, fmt.Errorf("cannot read the check runs for %s: %w", commit, err)
	}
	r.runsByCommit[commit] = runs
	return runs, nil
}

func (r *slotAnchorResolver) bestRun(
	runs []gh.CheckRun,
	slot trigger,
) (time.Time, int64, bool, error) {
	var bestID int64
	bestAt := time.Time{}
	found := false
	for _, run := range runs {
		started, eligible, err := r.eligibleRunStart(run, slot)
		if err != nil {
			return time.Time{}, 0, false, err
		}
		if !eligible {
			continue
		}
		// gomutants:disable-next-line CONDITIONALS_BOUNDARY reason="check-run IDs are unique, so <= and < select the same run"
		if !found || started.Before(bestAt) || (started.Equal(bestAt) && run.ID < bestID) {
			found = true
			bestAt = started
			bestID = run.ID
		}
	}
	return bestAt, bestID, found, nil
}

func (r *slotAnchorResolver) eligibleRunStart(
	run gh.CheckRun,
	slot trigger,
) (time.Time, bool, error) {
	started, ok, err := checkRunStartedAt(run)
	if err != nil {
		return time.Time{}, false, err
	}
	if r.used[run.ID] || !prreview.IsCodeRabbitReviewCheckRun(
		run.Name,
		run.App.Slug,
		run.Output.Title,
	) {
		return time.Time{}, false, nil
	}
	if slot.pending {
		if run.Status != "in_progress" {
			return time.Time{}, false, nil
		}
	} else if run.Status != "in_progress" && run.Status != "completed" {
		return time.Time{}, false, nil
	}
	if !ok || started.Before(slot.at) || started.After(r.now) {
		return time.Time{}, false, nil
	}
	if !slot.reviewedAt.IsZero() && started.After(slot.reviewedAt) {
		return time.Time{}, false, nil
	}
	return started, true, nil
}

func (r *slotAnchorResolver) pendingHead(ctx context.Context, slot trigger) (string, error) {
	if slot.head != "" && slot.head != unknownHead {
		return slot.head, nil
	}
	if slot.pullRequest <= 0 {
		return "", nil
	}
	if head, ok := r.heads[slot.pullRequest]; ok {
		return head, nil
	}
	head, err := gh.PullRequestHead(ctx, r.runner, slot.pullRequest)
	if err != nil {
		return "", fmt.Errorf("cannot read the head of pull request #%d: %w", slot.pullRequest, err)
	}
	head = strings.TrimSpace(head)
	if head == "" {
		return "", fmt.Errorf("pull request #%d has no head commit", slot.pullRequest)
	}
	r.heads[slot.pullRequest] = head
	return head, nil
}

func checkRunStartedAt(run gh.CheckRun) (time.Time, bool, error) {
	if run.StartedAt == nil || strings.TrimSpace(*run.StartedAt) == "" {
		return time.Time{}, false, nil
	}
	started, err := parseTimestamp(strings.TrimSpace(*run.StartedAt))
	if err != nil {
		return time.Time{}, false, fmt.Errorf("check run %d started_at: %w", run.ID, err)
	}
	return started, true, nil
}
