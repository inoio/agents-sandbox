package checks

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
)

type monitorReply struct {
	stdout string
	err    error
}

type monitorFake struct {
	rules     map[string][]monitorReply
	checks    []monitorReply
	checkRuns []monitorReply
	head      string
	headErr   error
	callLog   []string
	ruleCalls map[string]int
}

func newMonitorFake() *monitorFake {
	return &monitorFake{
		rules:     make(map[string][]monitorReply),
		ruleCalls: make(map[string]int),
	}
}

func (f *monitorFake) setRules(branch string, replies ...monitorReply) {
	f.rules[branch] = replies
}

func (f *monitorFake) Run(_ context.Context, args ...string) (string, error) {
	call := strings.Join(args, " ")
	f.callLog = append(f.callLog, call)
	if len(args) >= 3 && args[0] == "pr" && args[1] == "view" {
		if f.headErr != nil {
			return "", f.headErr
		}
		head := f.head
		if head == "" {
			head = "head-sha"
		}
		return `{"headRefOid":"` + head + `"}`, nil
	}
	if len(args) >= 2 && args[0] == "api" && strings.Contains(args[1], "/check-runs?") {
		if len(f.checkRuns) == 0 {
			return "", errors.New("unexpected check-runs call")
		}
		reply := f.checkRuns[0]
		if len(f.checkRuns) > 1 {
			f.checkRuns = f.checkRuns[1:]
		}
		return reply.stdout, reply.err
	}
	if len(args) >= 2 && args[0] == "api" && strings.Contains(args[1], "/rules/branches/") {
		branch := strings.TrimPrefix(args[1], "repos/{owner}/{repo}/rules/branches/")
		f.ruleCalls[branch]++
		replies := f.rules[branch]
		if len(replies) == 0 {
			return "", errors.New("unexpected rules call for " + branch)
		}
		index := min(f.ruleCalls[branch]-1, len(replies)-1)
		return replies[index].stdout, replies[index].err
	}
	if len(args) >= 3 && args[0] == "pr" && args[1] == "checks" {
		if len(f.checks) == 0 {
			return "", errors.New("unexpected checks call")
		}
		reply := f.checks[0]
		if len(f.checks) > 1 {
			f.checks = f.checks[1:]
		}
		return reply.stdout, reply.err
	}
	return "", errors.New("unexpected gh call: " + call)
}

func rulesReply(contexts ...string) monitorReply {
	checks := make([]string, len(contexts))
	for index, context := range contexts {
		checks[index] = `{"context":"` + context + `"}`
	}
	return monitorReply{stdout: `[[{"type":"required_status_checks","parameters":{"required_status_checks":[` +
		strings.Join(checks, ",") + `]}}]]`}
}

func pinnedRulesReply(entries ...string) monitorReply {
	return monitorReply{stdout: `[[{"type":"required_status_checks","parameters":{"required_status_checks":[` +
		strings.Join(entries, ",") + `]}}]]`}
}

func checkRunEntry(
	id int64,
	conclusion, startedAt string,
	appID int64,
) string {
	started := "null"
	if startedAt != "" {
		started = quote(startedAt)
	}
	return fmt.Sprintf(
		`{"id":%d,"name":"lint","status":"completed","conclusion":%s,"started_at":%s,"app":{"id":%d,"slug":"app-%d"}}`,
		id,
		quote(conclusion),
		started,
		appID,
		appID,
	)
}

func checkRunsJSON(runs ...string) monitorReply {
	return monitorReply{stdout: `{"total_count":` + strconv.Itoa(len(runs)) + `,"check_runs":[` +
		strings.Join(runs, ",") + `]}`}
}

func TestMonitorSnapshot(t *testing.T) {
	t.Run("reported required subset leaves missing contexts pending", func(t *testing.T) {
		fake := newMonitorFake()
		fake.setRules(
			"main",
			rulesReply("lint", "test", "race", "deadcode", "changelog", "integration (docker build)", "hermetic"),
		)
		fake.checks = []monitorReply{{stdout: checksJSON(checkEntry("changelog", "pass", ""))}}
		monitor := NewMonitor(fake)

		snapshot, err := monitor.Snapshot(context.Background(), 42, "main")
		if err != nil {
			t.Fatalf("Snapshot: %v", err)
		}
		if snapshot.Required != RequiredPending {
			t.Fatalf("Required = %v, want RequiredPending", snapshot.Required)
		}
		wantMissing := []string{"deadcode", "hermetic", "integration (docker build)", "lint", "race", "test"}
		if !slices.Equal(snapshot.MissingRequired, wantMissing) {
			t.Fatalf("MissingRequired = %v, want %v", snapshot.MissingRequired, wantMissing)
		}
		if len(snapshot.FailedRequired) != 0 || len(snapshot.PendingRequired) != 0 {
			t.Fatalf("snapshot = %+v, want only missing required", snapshot)
		}
		if !snapshot.AnyPending {
			t.Fatal("AnyPending = false, want true")
		}
	})

	t.Run("all expected pass or skip is satisfied", func(t *testing.T) {
		fake := newMonitorFake()
		fake.setRules("main", rulesReply("lint", "test"))
		fake.checks = []monitorReply{{stdout: checksJSON(
			checkEntry("lint", "pass", ""),
			checkEntry("test", "skipping", ""),
		)}}
		monitor := NewMonitor(fake)

		snapshot, err := monitor.Snapshot(context.Background(), 42, "main")
		if err != nil {
			t.Fatalf("Snapshot: %v", err)
		}
		if snapshot.Required != RequiredPass || snapshot.AnyPending {
			t.Fatalf("snapshot = %+v, want pass with no pending", snapshot)
		}
	})

	t.Run("required fail and cancel fail even with pending required", func(t *testing.T) {
		fake := newMonitorFake()
		fake.setRules("main", rulesReply("lint", "test", "race"))
		fake.checks = []monitorReply{{stdout: checksJSON(
			checkEntry("lint", "cancel", ""),
			checkEntry("test", "pending", ""),
			checkEntry("race", "fail", ""),
		)}}
		monitor := NewMonitor(fake)

		snapshot, err := monitor.Snapshot(context.Background(), 42, "main")
		if err != nil {
			t.Fatalf("Snapshot: %v", err)
		}
		if snapshot.Required != RequiredFail {
			t.Fatalf("Required = %v, want RequiredFail", snapshot.Required)
		}
		if !slices.Equal(snapshot.FailedRequired, []string{"lint", "race"}) {
			t.Fatalf("FailedRequired = %v", snapshot.FailedRequired)
		}
		if !slices.Equal(snapshot.PendingRequired, []string{"test"}) {
			t.Fatalf("PendingRequired = %v", snapshot.PendingRequired)
		}
		if len(snapshot.AdvisoryFailed) != 0 || len(snapshot.AdvisoryPending) != 0 {
			t.Fatalf(
				"advisory = %v/%v, want none for required checks",
				snapshot.AdvisoryFailed,
				snapshot.AdvisoryPending,
			)
		}
	})

	t.Run("pending required check is pending", func(t *testing.T) {
		fake := newMonitorFake()
		fake.setRules("main", rulesReply("lint", "test"))
		fake.checks = []monitorReply{{stdout: checksJSON(
			checkEntry("lint", "pass", ""),
			checkEntry("test", "pending", ""),
		)}}
		monitor := NewMonitor(fake)

		snapshot, err := monitor.Snapshot(context.Background(), 42, "main")
		if err != nil {
			t.Fatalf("Snapshot: %v", err)
		}
		if snapshot.Required != RequiredPending || !slices.Equal(snapshot.PendingRequired, []string{"test"}) {
			t.Fatalf("snapshot = %+v", snapshot)
		}
	})

	t.Run("advisory pending and failure do not change required verdict", func(t *testing.T) {
		fake := newMonitorFake()
		fake.setRules("main", rulesReply("lint"))
		fake.checks = []monitorReply{{stdout: checksJSON(
			checkEntry("lint", "pass", ""),
			checkEntry("mutation (changed lines)", "pending", ""),
			checkEntry("codecov/patch", "fail", ""),
		)}}
		monitor := NewMonitor(fake)

		snapshot, err := monitor.Snapshot(context.Background(), 42, "main")
		if err != nil {
			t.Fatalf("Snapshot: %v", err)
		}
		if snapshot.Required != RequiredPass {
			t.Fatalf("Required = %v, want RequiredPass", snapshot.Required)
		}
		if !slices.Equal(snapshot.AdvisoryPending, []string{"mutation (changed lines)"}) {
			t.Fatalf("AdvisoryPending = %v", snapshot.AdvisoryPending)
		}
		if !slices.Equal(snapshot.AdvisoryFailed, []string{"codecov/patch=fail"}) {
			t.Fatalf("AdvisoryFailed = %v", snapshot.AdvisoryFailed)
		}
		if !snapshot.AnyPending {
			t.Fatal("AnyPending = false, want true")
		}
	})

	t.Run("latest check per name wins", func(t *testing.T) {
		fake := newMonitorFake()
		fake.setRules("main", rulesReply("lint"))
		fake.checks = []monitorReply{{stdout: checksJSON(
			checkEntry("lint", "fail", "2026-01-01T00:00:00Z"),
			checkEntry("lint", "pass", "2026-01-02T00:00:00Z"),
		)}}
		monitor := NewMonitor(fake)

		snapshot, err := monitor.Snapshot(context.Background(), 42, "main")
		if err != nil {
			t.Fatalf("Snapshot: %v", err)
		}
		if snapshot.Required != RequiredPass {
			t.Fatalf("Required = %v, want RequiredPass", snapshot.Required)
		}
	})

	t.Run("reads all checks without required flag", func(t *testing.T) {
		fake := newMonitorFake()
		fake.setRules("main", rulesReply("lint"))
		fake.checks = []monitorReply{{stdout: checksJSON(checkEntry("lint", "pass", ""))}}
		monitor := NewMonitor(fake)

		if _, err := monitor.Snapshot(context.Background(), 42, "main"); err != nil {
			t.Fatalf("Snapshot: %v", err)
		}
		want := "pr checks 42 --json name,bucket,startedAt"
		if !slices.Contains(fake.callLog, want) {
			t.Fatalf("calls = %v, want %q", fake.callLog, want)
		}
		for _, call := range fake.callLog {
			if strings.Contains(call, "--required") {
				t.Fatalf("calls = %v, want no --required", fake.callLog)
			}
		}
	})
}

func TestMonitorSnapshotPinnedProducer(t *testing.T) {
	t.Run("pinned producer failure ignores a newer passing other producer", func(t *testing.T) {
		fake := newMonitorFake()
		fake.setRules("main", pinnedRulesReply(`{"context":"lint","integration_id":15368}`))
		fake.checks = []monitorReply{{stdout: checksJSON(
			checkEntry("lint", "pass", "2026-01-03T00:00:00Z"),
		)}}
		fake.checkRuns = []monitorReply{checkRunsJSON(
			checkRunEntry(1, "failure", "2026-01-01T00:00:00Z", 15368),
			checkRunEntry(2, "success", "2026-01-03T00:00:00Z", 999),
		)}
		monitor := NewMonitor(fake)

		snapshot, err := monitor.Snapshot(context.Background(), 42, "main")
		if err != nil {
			t.Fatalf("Snapshot: %v", err)
		}
		if snapshot.Required != RequiredFail || !slices.Equal(snapshot.FailedRequired, []string{"lint"}) {
			t.Fatalf("snapshot = %+v, want pinned lint fail", snapshot)
		}
		if !slices.Contains(
			fake.callLog,
			"api repos/{owner}/{repo}/commits/head-sha/check-runs?filter=all&per_page=100&page=1",
		) {
			t.Fatalf("calls = %v, want commit check-runs read", fake.callLog)
		}
	})

	t.Run("pinned producer missing ignores a passing other producer", func(t *testing.T) {
		fake := newMonitorFake()
		fake.setRules("main", pinnedRulesReply(`{"context":"lint","integration_id":15368}`))
		fake.checks = []monitorReply{{stdout: checksJSON(
			checkEntry("lint", "pass", "2026-01-03T00:00:00Z"),
		)}}
		fake.checkRuns = []monitorReply{checkRunsJSON(
			checkRunEntry(1, "success", "2026-01-03T00:00:00Z", 999),
		)}
		monitor := NewMonitor(fake)

		snapshot, err := monitor.Snapshot(context.Background(), 42, "main")
		if err != nil {
			t.Fatalf("Snapshot: %v", err)
		}
		if snapshot.Required != RequiredPending ||
			!slices.Equal(snapshot.MissingRequired, []string{"lint"}) ||
			len(snapshot.FailedRequired) != 0 {
			t.Fatalf("snapshot = %+v, want pinned lint missing", snapshot)
		}
	})

	t.Run("pinned producer latest run wins within its own app", func(t *testing.T) {
		fake := newMonitorFake()
		fake.setRules("main", pinnedRulesReply(`{"context":"lint","integration_id":15368}`))
		fake.checks = []monitorReply{{stdout: checksJSON(checkEntry("lint", "fail", ""))}}
		fake.checkRuns = []monitorReply{checkRunsJSON(
			checkRunEntry(1, "failure", "2026-01-01T00:00:00Z", 15368),
			checkRunEntry(2, "success", "2026-01-02T00:00:00Z", 15368),
			checkRunEntry(3, "failure", "2026-01-03T00:00:00Z", 999),
		)}
		monitor := NewMonitor(fake)

		snapshot, err := monitor.Snapshot(context.Background(), 42, "main")
		if err != nil {
			t.Fatalf("Snapshot: %v", err)
		}
		if snapshot.Required != RequiredPass || snapshot.AnyPending {
			t.Fatalf("snapshot = %+v, want pass from pinned app", snapshot)
		}
	})
}

func TestMonitorRulesCacheAndErrors(t *testing.T) {
	t.Run("caches contexts per base branch", func(t *testing.T) {
		fake := newMonitorFake()
		fake.setRules("main", rulesReply("lint"))
		fake.setRules("release%2F1.0", rulesReply("test"))
		fake.checks = []monitorReply{
			{stdout: checksJSON(checkEntry("lint", "pass", ""))},
			{stdout: checksJSON(checkEntry("lint", "pass", ""))},
			{stdout: checksJSON(checkEntry("test", "pass", ""))},
		}
		monitor := NewMonitor(fake)

		if _, err := monitor.Snapshot(context.Background(), 42, "main"); err != nil {
			t.Fatalf("Snapshot main: %v", err)
		}
		if _, err := monitor.Snapshot(context.Background(), 42, "main"); err != nil {
			t.Fatalf("Snapshot main second: %v", err)
		}
		if _, err := monitor.Snapshot(context.Background(), 42, "release/1.0"); err != nil {
			t.Fatalf("Snapshot release: %v", err)
		}
		if fake.ruleCalls["main"] != 1 {
			t.Errorf("main rules calls = %d, want 1", fake.ruleCalls["main"])
		}
		if fake.ruleCalls["release%2F1.0"] != 1 {
			t.Errorf("release rules calls = %v, want 1 for release%%2F1.0", fake.ruleCalls)
		}
	})

	t.Run("empty contexts error and are not cached", func(t *testing.T) {
		fake := newMonitorFake()
		fake.setRules("main", monitorReply{stdout: `[]`}, rulesReply("lint"))
		fake.checks = []monitorReply{{stdout: checksJSON(checkEntry("lint", "pass", ""))}}
		monitor := NewMonitor(fake)

		_, err := monitor.Snapshot(context.Background(), 42, "main")
		if err == nil || !strings.Contains(err.Error(), "no required status checks configured for base branch main") {
			t.Fatalf("err = %v, want empty-context error", err)
		}
		snapshot, err := monitor.Snapshot(context.Background(), 42, "main")
		if err != nil || snapshot.Required != RequiredPass {
			t.Fatalf("second Snapshot = %+v, %v; want pass", snapshot, err)
		}
		if fake.ruleCalls["main"] != 2 {
			t.Fatalf("main rules calls = %d, want 2", fake.ruleCalls["main"])
		}
	})

	t.Run("failed rules read is not cached", func(t *testing.T) {
		sentinel := errors.New("rules down")
		fake := newMonitorFake()
		fake.setRules("main",
			monitorReply{err: sentinel},
			rulesReply("lint"),
		)
		fake.checks = []monitorReply{{stdout: checksJSON(checkEntry("lint", "pass", ""))}}
		monitor := NewMonitor(fake)

		if _, err := monitor.Snapshot(context.Background(), 42, "main"); !errors.Is(err, sentinel) {
			t.Fatalf("err = %v, want the rules read error", err)
		}
		if _, err := monitor.Snapshot(context.Background(), 42, "main"); err != nil {
			t.Fatalf("retry Snapshot: %v", err)
		}
		if fake.ruleCalls["main"] != 2 {
			t.Fatalf("main rules calls = %d, want 2", fake.ruleCalls["main"])
		}
	})

	t.Run("checks read error preserves the cause", func(t *testing.T) {
		sentinel := errors.New("checks down")
		fake := newMonitorFake()
		fake.setRules("main", rulesReply("lint"))
		fake.checks = []monitorReply{{err: sentinel}}
		monitor := NewMonitor(fake)

		if _, err := monitor.Snapshot(context.Background(), 42, "main"); !errors.Is(err, sentinel) {
			t.Fatalf("err = %v, want the checks read error", err)
		}
	})

	t.Run("checks parse errors propagate", func(t *testing.T) {
		for name, reply := range map[string]monitorReply{
			"invalid json":   {stdout: "not json"},
			"unknown bucket": {stdout: checksJSON(checkEntry("lint", "weird", ""))},
		} {
			t.Run(name, func(t *testing.T) {
				fake := newMonitorFake()
				fake.setRules("main", rulesReply("lint"))
				fake.checks = []monitorReply{reply}
				monitor := NewMonitor(fake)
				if _, err := monitor.Snapshot(context.Background(), 42, "main"); err == nil {
					t.Fatal("Snapshot succeeded, want error")
				}
			})
		}
	})

	t.Run("nil runner uses default", func(t *testing.T) {
		if NewMonitor(nil).runner == nil {
			t.Fatal("NewMonitor(nil) has nil runner")
		}
	})

	t.Run("pinned producer head read error propagates", func(t *testing.T) {
		sentinel := errors.New("head down")
		fake := newMonitorFake()
		fake.setRules("main", pinnedRulesReply(`{"context":"lint","integration_id":15368}`))
		fake.checks = []monitorReply{{stdout: checksJSON(checkEntry("lint", "pass", ""))}}
		fake.headErr = sentinel
		monitor := NewMonitor(fake)

		if _, err := monitor.Snapshot(context.Background(), 42, "main"); !errors.Is(err, sentinel) {
			t.Fatalf("err = %v, want the head read error", err)
		}
	})

	t.Run("pinned producer check-runs read error propagates", func(t *testing.T) {
		sentinel := errors.New("check-runs down")
		fake := newMonitorFake()
		fake.setRules("main", pinnedRulesReply(`{"context":"lint","integration_id":15368}`))
		fake.checks = []monitorReply{{stdout: checksJSON(checkEntry("lint", "pass", ""))}}
		fake.checkRuns = []monitorReply{{err: sentinel}}
		monitor := NewMonitor(fake)

		if _, err := monitor.Snapshot(context.Background(), 42, "main"); !errors.Is(err, sentinel) {
			t.Fatalf("err = %v, want the check-runs read error", err)
		}
	})
}

func TestEvaluateSnapshotSortsResults(t *testing.T) {
	t.Run("required buckets are sorted by name", func(t *testing.T) {
		snapshot := evaluateSnapshot(
			[]gh.RequiredStatusCheck{
				{Context: "pending-b"},
				{Context: "failed-b"},
				{Context: "pending-a"},
				{Context: "failed-a"},
				{Context: "missing-b"},
				{Context: "missing-a"},
			},
			[]check{
				{Name: "pending-a", Bucket: bucketPending},
				{Name: "pending-b", Bucket: bucketPending},
				{Name: "failed-a", Bucket: bucketFail},
				{Name: "failed-b", Bucket: bucketCancel},
			},
			nil,
		)
		if !slices.Equal(snapshot.MissingRequired, []string{"missing-a", "missing-b"}) {
			t.Fatalf("MissingRequired = %v, want sorted names", snapshot.MissingRequired)
		}
		if !slices.Equal(snapshot.PendingRequired, []string{"pending-a", "pending-b"}) {
			t.Fatalf("PendingRequired = %v, want sorted names", snapshot.PendingRequired)
		}
		if !slices.Equal(snapshot.FailedRequired, []string{"failed-a", "failed-b"}) {
			t.Fatalf("FailedRequired = %v, want sorted names", snapshot.FailedRequired)
		}
	})

	t.Run("advisory failures sort with their bucket suffix", func(t *testing.T) {
		snapshot := evaluateSnapshot(
			[]gh.RequiredStatusCheck{{Context: "required"}},
			[]check{
				{Name: "required", Bucket: bucketPass},
				{Name: "lint", Bucket: bucketFail},
				{Name: "lint-extra", Bucket: bucketFail},
			},
			nil,
		)
		want := []string{"lint-extra=fail", "lint=fail"}
		if !slices.Equal(snapshot.AdvisoryFailed, want) {
			t.Fatalf("AdvisoryFailed = %v, want %v", snapshot.AdvisoryFailed, want)
		}
	})
}

func TestCheckRunBucket(t *testing.T) {
	cases := map[string]struct {
		run  gh.CheckRun
		want string
	}{
		"in progress": {
			run:  gh.CheckRun{Status: "in_progress"},
			want: bucketPending,
		},
		"success": {
			run:  gh.CheckRun{Status: "completed", Conclusion: "success"},
			want: bucketPass,
		},
		"neutral": {
			run:  gh.CheckRun{Status: "completed", Conclusion: "neutral"},
			want: bucketPass,
		},
		"skipped": {
			run:  gh.CheckRun{Status: "completed", Conclusion: "skipped"},
			want: bucketSkipping,
		},
		"failure": {
			run:  gh.CheckRun{Status: "completed", Conclusion: "failure"},
			want: bucketFail,
		},
		"timed out": {
			run:  gh.CheckRun{Status: "completed", Conclusion: "timed_out"},
			want: bucketFail,
		},
		"action required": {
			run:  gh.CheckRun{Status: "completed", Conclusion: "action_required"},
			want: bucketFail,
		},
		"startup failure": {
			run:  gh.CheckRun{Status: "completed", Conclusion: "startup_failure"},
			want: bucketFail,
		},
		"stale": {
			run:  gh.CheckRun{Status: "completed", Conclusion: "stale"},
			want: bucketFail,
		},
		"cancelled": {
			run:  gh.CheckRun{Status: "completed", Conclusion: "cancelled"},
			want: bucketCancel,
		},
		"unknown conclusion": {
			run:  gh.CheckRun{Status: "completed", Conclusion: "unexpected"},
			want: bucketPending,
		},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			if got := checkRunBucket(testCase.run); got != testCase.want {
				t.Fatalf("checkRunBucket() = %q, want %q", got, testCase.want)
			}
		})
	}
}

var _ gh.Runner = (*monitorFake)(nil)
