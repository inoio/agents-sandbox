package gh

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func checkRunJSON(id int64, started string) string {
	if started == "" {
		return fmt.Sprintf(`{"id":%d,"started_at":null}`, id)
	}
	return fmt.Sprintf(`{"id":%d,"started_at":%q}`, id, started)
}

func TestCheckRunsPaginatesAndDeduplicates(t *testing.T) {
	const commit = "0123456789abcdef0123456789abcdef01234567"
	var calls []string
	runner := RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		if len(args) != 2 || args[0] != "api" {
			t.Fatalf("args = %v, want api <path>", args)
		}
		switch {
		case strings.HasSuffix(args[1], "&page=1"):
			var runs []string
			for id := int64(1); id <= 100; id++ {
				runs = append(runs, checkRunJSON(id, "2026-12-29T15:21:59Z"))
			}
			return `{"total_count":102,"check_runs":[` + strings.Join(runs, ",") + `]}`, nil
		case strings.HasSuffix(args[1], "&page=2"):
			return `{"total_count":102,"check_runs":[` +
				checkRunJSON(100, "2026-12-29T15:21:59Z") + `,` +
				checkRunJSON(101, "2026-12-29T15:22:00Z") + `]}`, nil
		default:
			t.Fatalf("unexpected path: %s", args[1])
			return "", nil
		}
	})

	runs, err := CheckRuns(context.Background(), runner, commit)
	if err != nil {
		t.Fatalf("CheckRuns: %v", err)
	}
	if len(runs) != 101 {
		t.Fatalf("len(runs) = %d, want 101", len(runs))
	}
	if runs[100].ID != 101 {
		t.Fatalf("last ID = %d, want 101", runs[100].ID)
	}
	wantPrefix := fmt.Sprintf(
		"api repos/{owner}/{repo}/commits/%s/check-runs?check_name=CodeRabbit&filter=all&per_page=100&page=",
		commit,
	)
	if len(calls) != 2 || calls[0] != wantPrefix+"1" || calls[1] != wantPrefix+"2" {
		t.Fatalf("calls = %v, want pages 1 and 2 at %s", calls, wantPrefix)
	}
}

func TestCheckRunsDecodesNullableStartedAt(t *testing.T) {
	runner := RunnerFunc(func(_ context.Context, _ ...string) (string, error) {
		return `{"total_count":2,"check_runs":[
			{"id":1,"name":"CodeRabbit","status":"in_progress","conclusion":"","started_at":"2026-12-29T15:21:59Z","completed_at":null,"app":{"slug":"coderabbitai"},"output":{"title":"Review in progress"}},
			{"id":2,"name":"CodeRabbit","status":"queued","conclusion":"","started_at":null,"completed_at":null,"app":{"slug":"coderabbitai"},"output":{"title":""}}
		]}`, nil
	})

	runs, err := CheckRuns(context.Background(), runner, "abc")
	if err != nil {
		t.Fatalf("CheckRuns: %v", err)
	}
	if len(runs) != 2 {
		t.Fatalf("len(runs) = %d, want 2", len(runs))
	}
	if runs[0].StartedAt == nil || *runs[0].StartedAt != "2026-12-29T15:21:59Z" {
		t.Fatalf("StartedAt = %v, want timestamp", runs[0].StartedAt)
	}
	if runs[0].App.Slug != "coderabbitai" || runs[0].Output.Title != "Review in progress" {
		t.Fatalf("run = %+v, want app slug and output title", runs[0])
	}
	if runs[1].StartedAt != nil {
		t.Fatalf("StartedAt = %v, want nil", *runs[1].StartedAt)
	}
}

func TestCommitCheckRunsPaginatesAndDecodesApp(t *testing.T) {
	const commit = "0123456789abcdef0123456789abcdef01234567"
	var calls []string
	runner := RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		switch {
		case strings.HasSuffix(args[1], "&page=1"):
			var runs []string
			for id := int64(1); id <= 100; id++ {
				runs = append(runs, checkRunJSON(id, "2026-12-29T15:21:59Z"))
			}
			return `{"total_count":101,"check_runs":[` + strings.Join(runs, ",") + `]}`, nil
		case strings.HasSuffix(args[1], "&page=2"):
			return `{"total_count":101,"check_runs":[` +
				`{"id":101,"name":"lint","status":"completed","conclusion":"success",` +
				`"started_at":"2026-12-29T15:22:00Z","app":{"id":15368,"slug":"github-actions"}}]}`, nil
		default:
			t.Fatalf("unexpected path: %s", args[1])
			return "", nil
		}
	})

	runs, err := CommitCheckRuns(context.Background(), runner, commit)
	if err != nil {
		t.Fatalf("CommitCheckRuns: %v", err)
	}
	if len(runs) != 101 || runs[100].App.ID != 15368 || runs[100].App.Slug != "github-actions" {
		t.Fatalf("runs = %d, last app = %+v; want 101 runs with app id and slug", len(runs), runs[100].App)
	}
	wantPrefix := fmt.Sprintf(
		"api repos/{owner}/{repo}/commits/%s/check-runs?filter=all&per_page=100&page=",
		commit,
	)
	if len(calls) != 2 || calls[0] != wantPrefix+"1" || calls[1] != wantPrefix+"2" {
		t.Fatalf("calls = %v, want pages 1 and 2 at %s", calls, wantPrefix)
	}
}

func TestCheckRunsReadError(t *testing.T) {
	wantErr := errors.New("gh: rate limited")
	runner := RunnerFunc(func(_ context.Context, _ ...string) (string, error) {
		return "", wantErr
	})

	_, err := CheckRuns(context.Background(), runner, "abc")
	if !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want %v", err, wantErr)
	}
}

func TestCheckRunsStopsAtTotalCount(t *testing.T) {
	var calls int
	runner := RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		calls++
		if len(args) != 2 || args[0] != "api" {
			t.Fatalf("args = %v, want api <path>", args)
		}
		if !strings.HasSuffix(args[1], "&page=1") {
			t.Fatalf("unexpected path: %s", args[1])
		}
		var runs []string
		for id := int64(1); id <= 100; id++ {
			runs = append(runs, checkRunJSON(id, "2026-12-29T15:21:59Z"))
		}
		return `{"total_count":100,"check_runs":[` + strings.Join(runs, ",") + `]}`, nil
	})

	runs, err := CheckRuns(context.Background(), runner, "abc")
	if err != nil {
		t.Fatalf("CheckRuns: %v", err)
	}
	if len(runs) != 100 || calls != 1 {
		t.Fatalf("len(runs) = %d, calls = %d, want 100 runs in one page", len(runs), calls)
	}
}
