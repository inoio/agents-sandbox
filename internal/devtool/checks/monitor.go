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
	contexts map[string][]string
}

// NewMonitor returns a Monitor backed by runner.
func NewMonitor(runner gh.Runner) *Monitor {
	if runner == nil {
		runner = gh.Default()
	}
	return &Monitor{runner: runner, contexts: make(map[string][]string)}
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
	return evaluateSnapshot(expected, entries), nil
}

func (m *Monitor) requiredContexts(ctx context.Context, baseRef string) ([]string, error) {
	if contexts, ok := m.contexts[baseRef]; ok {
		return contexts, nil
	}
	contexts, err := gh.BranchRequiredCheckContexts(ctx, m.runner, baseRef)
	if err != nil {
		return nil, err
	}
	if len(contexts) > 0 {
		m.contexts[baseRef] = contexts
	}
	return contexts, nil
}

func evaluateSnapshot(expected []string, entries []check) Snapshot {
	latest := latestChecks(entries)
	latestByName := make(map[string]check, len(latest))
	for _, entry := range latest {
		latestByName[entry.Name] = entry
	}
	expectedSet := make(map[string]struct{}, len(expected))
	for _, name := range expected {
		expectedSet[name] = struct{}{}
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
	for _, name := range expected {
		entry, ok := latestByName[name]
		if !ok {
			snapshot.MissingRequired = append(snapshot.MissingRequired, name)
			continue
		}
		switch entry.Bucket {
		case bucketPass, bucketSkipping:
		case bucketFail, bucketCancel:
			snapshot.FailedRequired = append(snapshot.FailedRequired, name)
		case bucketPending:
			snapshot.PendingRequired = append(snapshot.PendingRequired, name)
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
	slices.Sort(snapshot.AdvisoryPending)
	return snapshot
}
