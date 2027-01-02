package checks

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
)

// RequiredStatus is the aggregate state of a pull request's required checks.
type RequiredStatus int

const (
	// RequiredPending means at least one required context has not reported or
	// is still pending.
	RequiredPending RequiredStatus = iota
	// RequiredPass means every required context reported pass or skipping.
	RequiredPass
	// RequiredFail means at least one required context reported fail or cancel.
	RequiredFail
)

// Snapshot is one evaluation of a pull request's checks against its base
// branch's required contexts.
type Snapshot struct {
	Required        RequiredStatus
	FailedRequired  []string
	MissingRequired []string
	PendingRequired []string
	AdvisoryFailed  []string
	AdvisoryPending []string
	AnyPending      bool
}

// Monitor reads required-check snapshots and caches the base branch's
// required contexts for one command invocation.
type Monitor struct {
	runner   gh.Runner
	contexts map[string][]gh.RequiredStatusCheck
}

// NewMonitor returns a Monitor backed by runner.
func NewMonitor(runner gh.Runner) *Monitor {
	if runner == nil {
		runner = gh.Default()
	}
	return &Monitor{runner: runner, contexts: make(map[string][]gh.RequiredStatusCheck)}
}

// Snapshot reads all checks for pr and evaluates them against baseRef's
// effective ruleset required contexts.
func (m *Monitor) Snapshot(ctx context.Context, pr int, baseRef string) (Snapshot, error) {
	expected, err := m.requiredContexts(ctx, baseRef)
	if err != nil {
		return Snapshot{}, err
	}
	if len(expected) == 0 {
		return Snapshot{}, fmt.Errorf(
			"no required status checks configured for base branch %s",
			baseRef,
		)
	}
	output, err := m.runner.Run(
		ctx,
		"pr",
		"checks",
		strconv.Itoa(pr),
		"--json",
		"name,bucket,startedAt",
	)
	if err != nil {
		return Snapshot{}, err
	}
	entries, err := parseChecks(output)
	if err != nil {
		return Snapshot{}, err
	}
	var runs []gh.CheckRun
	if hasPinnedProducer(expected) {
		head, err := gh.PullRequestHead(ctx, m.runner, pr)
		if err != nil {
			return Snapshot{}, err
		}
		runs, err = gh.CommitCheckRuns(ctx, m.runner, head)
		if err != nil {
			return Snapshot{}, err
		}
	}
	return evaluateSnapshot(expected, entries, runs), nil
}

func (m *Monitor) requiredContexts(ctx context.Context, baseRef string) ([]gh.RequiredStatusCheck, error) {
	if contexts, ok := m.contexts[baseRef]; ok {
		return contexts, nil
	}
	contexts, err := gh.BranchRequiredStatusChecks(ctx, m.runner, baseRef)
	if err != nil {
		return nil, err
	}
	if len(contexts) > 0 {
		m.contexts[baseRef] = contexts
	}
	return contexts, nil
}

func hasPinnedProducer(expected []gh.RequiredStatusCheck) bool {
	for _, required := range expected {
		if required.IntegrationID != 0 {
			return true
		}
	}
	return false
}

type checkRunKey struct {
	name  string
	appID int64
}

func evaluateSnapshot(expected []gh.RequiredStatusCheck, entries []check, runs []gh.CheckRun) Snapshot {
	latest := latestChecks(entries)
	latestByName := make(map[string]check, len(latest))
	for _, entry := range latest {
		latestByName[entry.Name] = entry
	}
	latestRuns := latestCheckRuns(runs)
	expectedSet := make(map[string]struct{}, len(expected))
	for _, required := range expected {
		expectedSet[required.Context] = struct{}{}
	}

	snapshot := Snapshot{
		Required:        RequiredPass,
		FailedRequired:  make([]string, 0),
		MissingRequired: make([]string, 0),
		PendingRequired: make([]string, 0),
		AdvisoryFailed:  make([]string, 0),
		AdvisoryPending: make([]string, 0),
		AnyPending:      false,
	}
	for _, required := range expected {
		entry, ok := requiredCheckEntry(required, latestByName, latestRuns)
		if !ok {
			snapshot.MissingRequired = append(snapshot.MissingRequired, required.Context)
			continue
		}
		switch entry.Bucket {
		case bucketPass, bucketSkipping:
		case bucketFail, bucketCancel:
			snapshot.FailedRequired = append(snapshot.FailedRequired, required.Context)
		case bucketPending:
			snapshot.PendingRequired = append(snapshot.PendingRequired, required.Context)
		}
	}
	for _, entry := range latest {
		if _, isRequired := expectedSet[entry.Name]; isRequired {
			continue
		}
		switch entry.Bucket {
		case bucketFail, bucketCancel:
			snapshot.AdvisoryFailed = append(snapshot.AdvisoryFailed, entry.Name+"="+entry.Bucket)
		case bucketPending:
			snapshot.AdvisoryPending = append(snapshot.AdvisoryPending, entry.Name)
		}
	}
	switch {
	case len(snapshot.FailedRequired) > 0:
		snapshot.Required = RequiredFail
	case len(snapshot.MissingRequired) > 0 || len(snapshot.PendingRequired) > 0:
		snapshot.Required = RequiredPending
	}
	snapshot.AnyPending = snapshot.Required == RequiredPending || len(snapshot.AdvisoryPending) > 0
	slices.Sort(snapshot.MissingRequired)
	slices.Sort(snapshot.PendingRequired)
	slices.Sort(snapshot.FailedRequired)
	slices.Sort(snapshot.AdvisoryFailed)
	return snapshot
}

func latestCheckRuns(runs []gh.CheckRun) map[checkRunKey]check {
	latest := make(map[checkRunKey]check)
	for _, run := range runs {
		startedAt := ""
		if run.StartedAt != nil {
			startedAt = *run.StartedAt
		}
		key := checkRunKey{name: run.Name, appID: run.App.ID}
		existing, ok := latest[key]
		if !ok || candidateSupersedes(startedAt, existing.StartedAt) {
			latest[key] = check{
				Name:      run.Name,
				Bucket:    checkRunBucket(run),
				StartedAt: startedAt,
			}
		}
	}
	return latest
}

func requiredCheckEntry(
	required gh.RequiredStatusCheck,
	latestByName map[string]check,
	latestRuns map[checkRunKey]check,
) (check, bool) {
	if required.IntegrationID != 0 {
		entry, ok := latestRuns[checkRunKey{name: required.Context, appID: required.IntegrationID}]
		return entry, ok
	}
	entry, ok := latestByName[required.Context]
	return entry, ok
}

func checkRunBucket(run gh.CheckRun) string {
	if run.Status != "completed" {
		return bucketPending
	}
	switch run.Conclusion {
	case "success", "neutral":
		return bucketPass
	case "skipped":
		return bucketSkipping
	case "failure", "timed_out", "action_required", "startup_failure", "stale":
		return bucketFail
	case "cancelled":
		return bucketCancel
	default:
		return bucketPending
	}
}
