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

func resolveSlotAnchors(
	ctx context.Context,
	runner gh.Runner,
	slots []trigger,
	now time.Time,
) ([]trigger, error) {
	ordered := slices.Clone(slots)
	slices.SortStableFunc(ordered, func(left, right trigger) int {
		if compared := left.at.Compare(right.at); compared != 0 {
			return compared
		}
		return strings.Compare(left.url, right.url)
	})
	runsByCommit := map[string][]gh.CheckRun{}
	heads := map[int]string{}
	used := map[int64]bool{}
	for index := range ordered {
		slot := &ordered[index]
		slot.anchor = slot.at
		target := slot.commit
		if slot.pending {
			head, err := pendingHead(ctx, runner, *slot, heads)
			if err != nil {
				return nil, err
			}
			target = head
		}
		if target == "" {
			continue
		}
		runs, ok := runsByCommit[target]
		if !ok {
			var err error
			runs, err = gh.CheckRuns(ctx, runner, target)
			if err != nil {
				return nil, fmt.Errorf("cannot read the check runs for %s: %w", target, err)
			}
			runsByCommit[target] = runs
		}
		bestID := int64(0)
		bestAt := time.Time{}
		found := false
		for _, run := range runs {
			if used[run.ID] || !prreview.IsCodeRabbitReviewCheckRun(
				run.Name,
				run.App.Slug,
				run.Output.Title,
			) {
				continue
			}
			if slot.pending {
				if run.Status != "in_progress" {
					continue
				}
			} else if run.Status != "in_progress" && run.Status != "completed" {
				continue
			}
			started, ok, err := checkRunStartedAt(run)
			if err != nil {
				return nil, err
			}
			if !ok || started.Before(slot.at) || started.After(now) {
				continue
			}
			if !found || started.Before(bestAt) || (started.Equal(bestAt) && run.ID < bestID) {
				found = true
				bestAt = started
				bestID = run.ID
			}
		}
		if found {
			used[bestID] = true
			slot.anchor = bestAt
		}
	}
	return ordered, nil
}

func pendingHead(
	ctx context.Context,
	runner gh.Runner,
	slot trigger,
	heads map[int]string,
) (string, error) {
	if slot.head != "" {
		return slot.head, nil
	}
	if slot.pullRequest <= 0 {
		return "", nil
	}
	if head, ok := heads[slot.pullRequest]; ok {
		return head, nil
	}
	head, err := gh.PullRequestHead(ctx, runner, slot.pullRequest)
	if err != nil {
		return "", fmt.Errorf("cannot read the head of pull request #%d: %w", slot.pullRequest, err)
	}
	head = strings.TrimSpace(head)
	if head == "" {
		return "", fmt.Errorf("pull request #%d has no head commit", slot.pullRequest)
	}
	heads[slot.pullRequest] = head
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
