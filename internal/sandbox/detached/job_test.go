package detached

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	msbSdk "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

func TestJobExited(t *testing.T) {
	if got, exited := jobExited(nil); exited || got != 0 {
		t.Errorf("jobExited(nil) = (%d, %v), want (0, false)", got, exited)
	}
	if got, exited := jobExited(&msb.JobInfo{}); exited || got != 0 {
		t.Errorf("jobExited(no exit code) = (%d, %v), want (0, false)", got, exited)
	}
	code := 7
	got, exited := jobExited(&msb.JobInfo{ExitCode: &code})
	if !exited || got != 7 {
		t.Fatalf("jobExited() = (%d, %v), want (7, true)", got, exited)
	}
}

func TestJobTailLogs(t *testing.T) {
	job := &msbtest.MockJob{Logs_: []msb.JobLogEntry{{Data: []byte("hello ")}, {Data: []byte("world")}}}
	if got := jobTailLogs(context.Background(), job); got != "hello world" {
		t.Errorf("jobTailLogs() = %q, want %q", got, "hello world")
	}
	failing := &msbtest.MockJob{LogsErr: errors.New("no logs")}
	if got := jobTailLogs(context.Background(), failing); got != "" {
		t.Errorf("jobTailLogs() on error = %q, want empty", got)
	}
	// A read can return partial entries alongside an error; the tail must be
	// discarded then, not concatenated from the partial slice.
	partial := &msbtest.MockJob{LogsFn: func(context.Context, msb.JobLogQuery) ([]msb.JobLogEntry, error) {
		return []msb.JobLogEntry{{Data: []byte("partial")}}, errors.New("mid-read")
	}}
	if got := jobTailLogs(context.Background(), partial); got != "" {
		t.Errorf("jobTailLogs() on partial-error = %q, want empty", got)
	}
}

// TestJobTailLogsRequestsTail pins the requested tail length with a literal: the
// runtime only returns the trailing bytes when Tail is set, and a symbolic
// expectation would move with a mutated constant instead of killing it.
func TestJobTailLogsRequestsTail(t *testing.T) {
	var captured msb.JobLogQuery
	job := &msbtest.MockJob{LogsFn: func(_ context.Context, opts msb.JobLogQuery) ([]msb.JobLogEntry, error) {
		captured = opts
		return nil, nil
	}}
	jobTailLogs(context.Background(), job)
	if captured.Tail == nil || *captured.Tail != 100 {
		t.Fatalf("JobLogOptions.Tail = %v, want 100", captured.Tail)
	}
}

// TestDetachedHelperDirectCommand pins the launch shape, with literals: the
// helper is its own argv[0], so the guest needs no env(1), and the kill path
// matches the helper by that binary.
func TestDetachedHelperDirectCommand(t *testing.T) {
	args := []string{"-H", "unix:///var/run/docker.sock"}
	binary, commandArgs := dockerdHelper().directCommand(args)

	if binary != "dockerd-rootless.sh" {
		t.Errorf("launch binary = %q, want %q", binary, "dockerd-rootless.sh")
	}
	if !slices.Equal(commandArgs, args) {
		t.Errorf("launch args = %v, want %v", commandArgs, args)
	}
	// The helper's own arguments are copied, never aliased: the caller keeps
	// using the slice it passed.
	args[0] = "-H"
	args[1] = "changed"
	if !slices.Equal(commandArgs, []string{"-H", "unix:///var/run/docker.sock"}) {
		t.Errorf("launch args aliased the caller's slice: %v", commandArgs)
	}
}

// TestDetachedHelperBinaryMatchScope pins the exact scope of the direct-launch
// match: a command matches only the helper whose binary is its argv[0], whatever
// other arguments it carries, and nothing else. The match must not widen into a
// catch-all — matching more binaries, a path to one, or a shape that is not the
// helper.
func TestDetachedHelperBinaryMatchScope(t *testing.T) {
	tests := []struct {
		name    string
		helper  detachedHelper
		command []string
		want    bool
	}{
		{"dockerd", dockerdHelper(), []string{"dockerd"}, true},
		{
			name:    "dockerd with arguments the current release no longer sends",
			helper:  dockerdHelper(),
			command: []string{"dockerd", "--log-format=text"},
			want:    true,
		},
		{
			name:    "the rootless launch this release records",
			helper:  dockerdHelper(),
			command: []string{"dockerd-rootless.sh", "--data-root=/var/lib/agents-sandbox/docker"},
			want:    true,
		},
		{"an unrelated binary", dockerdHelper(), []string{"containerd"}, false},
		{"a prefix of the helper binary", dockerdHelper(), []string{"docker"}, false},
		{"a suffix of the helper binary", dockerdHelper(), []string{"erd"}, false},
		{"a path to the helper binary", dockerdHelper(), []string{"/usr/bin/dockerd"}, false},
		{"the launcher binary alone", dockerdHelper(), []string{"env"}, false},
		{"a shell command naming the helper", dockerdHelper(), []string{"sh", "-c", "dockerd"}, false},
		{"an empty command", dockerdHelper(), nil, false},
		{"the agent daemon binary", agentDaemonHelper("opencode"), []string{"opencode", "serve"}, true},
		{
			name:    "another agent build's daemon binary",
			helper:  agentDaemonHelper("opencode"),
			command: []string{"opencode2", "serve"},
			want:    false,
		},
		{
			name:    "the opencode2 daemon for its own identity",
			helper:  agentDaemonHelper("opencode2"),
			command: []string{"opencode2", "serve", "--hostname", "0.0.0.0"},
			want:    true,
		},
		{
			name:    "another helper's marker",
			helper:  dockerdHelper(),
			command: []string{"env", "AGENTS_SANDBOX_DETACHED_JOB=agent-daemon", "dockerd"},
			want:    false,
		},
		{
			name:    "the marker assignment without the env launcher",
			helper:  dockerdHelper(),
			command: []string{"sh", "AGENTS_SANDBOX_DETACHED_JOB=dockerd", "dockerd-rootless.sh"},
			want:    false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.helper.matches(tt.command); got != tt.want {
				t.Errorf("%s.matches(%v) = %v, want %v", tt.helper.marker, tt.command, got, tt.want)
			}
		})
	}
}

func TestDetachedHelperMatches(t *testing.T) {
	tests := []struct {
		name    string
		helper  detachedHelper
		command []string
		want    bool
	}{
		{
			name:    "marked",
			helper:  dockerdHelper(),
			command: []string{"env", "AGENTS_SANDBOX_DETACHED_JOB=dockerd", "dockerd", "-H", "x"},
			want:    true,
		},
		{
			name:   "marked with arguments a previous release used",
			helper: dockerdHelper(),
			command: []string{
				"env", "AGENTS_SANDBOX_DETACHED_JOB=dockerd", "dockerd",
				"-H", "unix:///var/run/docker.sock", "--log-format=text",
			},
			want: true,
		},
		{
			name:    "marked with no helper arguments",
			helper:  dockerdHelper(),
			command: []string{"env", "AGENTS_SANDBOX_DETACHED_JOB=dockerd", "dockerd"},
			want:    true,
		},
		{
			name:    "marker assignment only",
			helper:  dockerdHelper(),
			command: []string{"env", "AGENTS_SANDBOX_DETACHED_JOB=dockerd"},
			want:    true,
		},
		{
			name:    "launcher with no marker assignment",
			helper:  dockerdHelper(),
			command: []string{"env"},
			want:    false,
		},
		{
			name:    "marker-less legacy launch",
			helper:  dockerdHelper(),
			command: []string{"dockerd", "-H", "unix:///var/run/docker.sock"},
			want:    true,
		},
		{
			name:    "marker-less legacy launch with arguments the current release no longer sends",
			helper:  dockerdHelper(),
			command: []string{"dockerd", "-H", "unix:///var/run/docker.sock", "--log-format=text"},
			want:    true,
		},
		{
			name:    "another helper's marker",
			helper:  dockerdHelper(),
			command: []string{"env", "AGENTS_SANDBOX_DETACHED_JOB=agent-daemon", "opencode", "serve"},
			want:    false,
		},
		{
			name:    "another helper's marker on this helper's binary",
			helper:  dockerdHelper(),
			command: []string{"env", "AGENTS_SANDBOX_DETACHED_JOB=agent-daemon", "dockerd"},
			want:    false,
		},
		{
			name:    "marker in a later argument position",
			helper:  dockerdHelper(),
			command: []string{"sh", "-c", "AGENTS_SANDBOX_DETACHED_JOB=dockerd dockerd"},
			want:    false,
		},
		{
			name:    "unrelated command",
			helper:  dockerdHelper(),
			command: []string{"sleep", "1"},
			want:    false,
		},
		{
			name:    "empty command",
			helper:  dockerdHelper(),
			command: nil,
			want:    false,
		},
		{
			name:    "agent daemon marked",
			helper:  agentDaemonHelper("opencode"),
			command: []string{"env", "AGENTS_SANDBOX_DETACHED_JOB=agent-daemon", "opencode", "serve"},
			want:    true,
		},
		{
			name:    "agent daemon marker-less legacy launch with the previous serve hostname",
			helper:  agentDaemonHelper("opencode"),
			command: []string{"opencode", "serve", "--hostname", "127.0.0.1", "--port", "4096"},
			want:    true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.helper.matches(tt.command); got != tt.want {
				t.Errorf("%s.matches(%v) = %v, want %v", tt.helper.marker, tt.command, got, tt.want)
			}
		})
	}
}

func TestJobAlreadyStopped(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"plain error", errors.New("kill boom"), false},
		{"other job error code", &msbSdk.JobError{Code: "input_busy"}, false},
		{"job_not_running", &msbSdk.JobError{Code: "job_not_running"}, true},
		{"wrapped job_not_running", fmt.Errorf("kill: %w", &msbSdk.JobError{Code: "job_not_running"}), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := jobAlreadyStopped(tt.err); got != tt.want {
				t.Errorf("jobAlreadyStopped(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

// TestKillJobsDoesNotRequestAllJobs pins discovery to the current runtime
// generation: WithAllJobs also returns retained terminal records — jobs that
// already finished, including ones an earlier boot left behind — which cannot be
// killed and only produce spurious failures on every restart.
func TestKillJobsDoesNotRequestAllJobs(t *testing.T) {
	var gotQuery msb.JobQuery
	sb := &msbtest.MockSandbox{
		ListJobsFn: func(_ context.Context, query msb.JobQuery) ([]msb.JobInfo, error) {
			gotQuery = query
			return nil, nil
		},
	}
	killJobs(context.Background(), sb, dockerdHelper(), &termiotest.Mock{})
	if gotQuery != (msb.JobQuery{}) {
		t.Errorf(
			"ListJobs query = %+v, want the zero query (discovery must stay scoped to the current runtime generation)",
			gotQuery,
		)
	}
}

// TestKillJobsTreatsAlreadyStoppedAsSuccess verifies a job the runtime reports as
// not running (for example one left behind by an earlier runtime generation)
// reaches the desired end state without being logged as a failure.
func TestKillJobsTreatsAlreadyStoppedAsSuccess(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	stopped := &msbtest.MockJob{
		KillErr: &msbSdk.JobError{Code: "job_not_running", Message: "job belongs to an earlier runtime generation"},
	}
	sb := &msbtest.MockSandbox{
		Jobs: []msb.JobInfo{{ID: "stopped", Command: []string{"dockerd"}}},
		GetJobFn: func(context.Context, string) (msb.Job, error) {
			return stopped, nil
		},
	}
	killJobs(context.Background(), sb, dockerdHelper(), &ui)

	joined := strings.Join(ui.VerboseCalls, "\n")
	if strings.Contains(joined, "killing job") {
		t.Errorf("an already-stopped job must not be reported as a kill failure: %v", ui.VerboseCalls)
	}
	if !strings.Contains(joined, "already stopped") {
		t.Errorf("expected an already-stopped note, got %v", ui.VerboseCalls)
	}
	if !stopped.DidClose {
		t.Error("already-stopped job handle must still be closed")
	}
}

// TestKillJobsTargetsStaleHelperWithChangedArgs is the #343 regression: after a
// release changes a helper's arguments (dockerd's storage-driver flag, the
// daemon's serve hostname), the stale helper is still running with the old
// arguments. Matching the recorded command against the new binary+args misses
// it, so it keeps the socket/port the fresh helper then races for and the launch
// fails with "exited before becoming ready".
func TestKillJobsTargetsStaleHelperWithChangedArgs(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	legacy := &msbtest.MockJob{}
	marked := &msbtest.MockJob{}
	otherHelper := &msbtest.MockJob{}
	sb := &msbtest.MockSandbox{
		Jobs: []msb.JobInfo{
			{ID: "legacy-dockerd", Command: []string{"dockerd", "-H", "unix:///var/run/docker.sock"}},
			{
				ID: "marked-dockerd",
				Command: []string{
					"env", "AGENTS_SANDBOX_DETACHED_JOB=dockerd", "dockerd", "-H", "x",
				},
			},
			{ID: "daemon", Command: []string{"env", "AGENTS_SANDBOX_DETACHED_JOB=agent-daemon", "opencode", "serve"}},
		},
		GetJobFn: func(_ context.Context, id string) (msb.Job, error) {
			switch id {
			case "legacy-dockerd":
				return legacy, nil
			case "marked-dockerd":
				return marked, nil
			default:
				return otherHelper, nil
			}
		},
	}

	killJobs(context.Background(), sb, dockerdHelper(), &ui)

	if !legacy.DidKill {
		t.Error("a stale helper launched with different arguments was not killed")
	}
	if !marked.DidKill {
		t.Error("a marked stale helper was not killed")
	}
	if otherHelper.DidKill {
		t.Error("another helper's job was killed")
	}
}

func TestKillJobsKillsMatches(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	stale := &msbtest.MockJob{}
	other := &msbtest.MockJob{}
	// The non-matching job comes first: a matcher that stopped at the first
	// non-match (instead of continuing) would leave the matching job alive.
	sb := &msbtest.MockSandbox{
		Jobs: []msb.JobInfo{
			{ID: "other", Command: []string{"sleep", "1"}},
			{ID: "stale", Command: []string{"dockerd", "-H", "x"}},
		},
		GetJobFn: func(_ context.Context, id string) (msb.Job, error) {
			if id == "stale" {
				return stale, nil
			}
			return other, nil
		},
	}
	killJobs(context.Background(), sb, dockerdHelper(), &ui)

	if !stale.DidKill {
		t.Error("matching stale job was not killed")
	}
	if !stale.DidClose {
		t.Error("killed job handle was not closed")
	}
	if other.DidKill {
		t.Error("non-matching job was killed")
	}
	if !slices.Contains(ui.VerboseCalls, "killed stale job stale") {
		t.Errorf("expected a verbose kill note, got %v", ui.VerboseCalls)
	}
}

// TestKillJobsContinuesPastAJobItCannotKill pins that a matching job that
// cannot be resolved or killed is a verbose diagnostic and the remaining
// matching jobs are still killed; a job whose kill failed is still closed.
func TestKillJobsContinuesPastAJobItCannotKill(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	killFails := &msbtest.MockJob{KillErr: errors.New("kill boom")}
	healthy := &msbtest.MockJob{}
	sb := &msbtest.MockSandbox{
		Jobs: []msb.JobInfo{
			{ID: "a", Command: []string{"dockerd"}},
			{ID: "b", Command: []string{"dockerd"}},
			{ID: "c", Command: []string{"dockerd"}},
		},
		GetJobFn: func(_ context.Context, id string) (msb.Job, error) {
			switch id {
			case "a":
				return nil, errors.New("get boom")
			case "b":
				return killFails, nil
			}
			return healthy, nil
		},
	}
	killJobs(context.Background(), sb, dockerdHelper(), &ui)

	joined := strings.Join(ui.VerboseCalls, "\n")
	if !strings.Contains(joined, "resolving job") || !strings.Contains(joined, "killing job") {
		t.Errorf("expected verbose resolve and kill failures, got %v", ui.VerboseCalls)
	}
	if !killFails.DidClose {
		t.Error("job handle was not closed when Kill failed")
	}
	if !healthy.DidKill {
		t.Error("a failed job must not stop later matching jobs from being killed")
	}
}

// TestKillJobsReportsAListFailure pins that jobs that cannot be listed are a
// verbose diagnostic, not a failure: there is nothing to kill.
func TestKillJobsReportsAListFailure(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	sb := &msbtest.MockSandbox{
		ListJobsFn: func(context.Context, msb.JobQuery) ([]msb.JobInfo, error) {
			return nil, errors.New("list boom")
		},
	}
	killJobs(context.Background(), sb, dockerdHelper(), &ui)
	if !strings.Contains(strings.Join(ui.VerboseCalls, "\n"), "listing jobs") {
		t.Errorf("expected a verbose listing failure, got %v", ui.VerboseCalls)
	}
}

func TestKillJobsReportsCloseFailure(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	closing := &msbtest.MockJob{CloseErr: errors.New("close boom")}
	sb := &msbtest.MockSandbox{
		Jobs: []msb.JobInfo{{ID: "closing", Command: []string{"dockerd"}}},
		GetJobFn: func(context.Context, string) (msb.Job, error) {
			return closing, nil
		},
	}
	killJobs(context.Background(), sb, dockerdHelper(), &ui)

	if !closing.DidKill {
		t.Error("expected the matching job to be killed")
	}
	if !strings.Contains(strings.Join(ui.VerboseCalls, "\n"), "closing job") {
		t.Errorf("expected a verbose close failure, got %v", ui.VerboseCalls)
	}
}

// jobExitingAfter is a job whose Inspect fails, then reports a running process,
// and only after delay an exit code.
func jobExitingAfter(delay time.Duration) *msbtest.MockJob {
	exitAt := time.Now().Add(delay)
	inspections := 0
	code := 137
	return &msbtest.MockJob{InspectFn: func(context.Context) (*msb.JobInfo, error) {
		inspections++
		switch {
		case inspections == 1:
			return nil, errors.New("inspect boom")
		case time.Now().Before(exitAt):
			return &msb.JobInfo{}, nil
		}
		return &msb.JobInfo{ExitCode: &code}, nil
	}}
}

func killJobsElapsed(ctx context.Context, job msb.Job, ui *termiotest.Mock) time.Duration {
	sb := &msbtest.MockSandbox{
		Jobs:     []msb.JobInfo{{ID: "stale", Command: []string{"dockerd"}}},
		GetJobFn: func(context.Context, string) (msb.Job, error) { return job, nil },
	}
	start := time.Now()
	killJobs(ctx, sb, dockerdHelper(), ui)
	return time.Since(start)
}

// Kill only queues the signal, so killJobs returns once the process has
// finished: a dying helper still answers health probes and holds its port.
func TestKillJobsWaitsForTheKilledJobToExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ui := termiotest.NewTestMock(t)
		job := jobExitingAfter(250 * time.Millisecond)

		if elapsed := killJobsElapsed(context.Background(), job, &ui); elapsed != 300*time.Millisecond {
			t.Errorf("killJobs returned after %s, want the first poll after the exit (300ms)", elapsed)
		}
		if !job.DidClose {
			t.Error("killed job handle was not closed")
		}
		if strings.Contains(strings.Join(ui.VerboseCalls, "\n"), "did not exit") {
			t.Errorf("unexpected timeout note: %v", ui.VerboseCalls)
		}
	})
}

func TestKillJobsGivesUpOnAJobThatDoesNotExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ui := termiotest.NewTestMock(t)
		job := jobExitingAfter(time.Hour)

		if elapsed := killJobsElapsed(context.Background(), job, &ui); elapsed != 10*time.Second {
			t.Errorf("killJobs returned after %s, want the 10s bound", elapsed)
		}
		if !slices.Contains(ui.VerboseCalls, "job stale did not exit within 10s") {
			t.Errorf("expected a timeout note, got %v", ui.VerboseCalls)
		}
		if !job.DidClose {
			t.Error("killed job handle was not closed")
		}
	})
}

func TestKillJobsStopsWaitingWhenCancelled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ui := termiotest.NewTestMock(t)
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()

		if elapsed := killJobsElapsed(ctx, jobExitingAfter(time.Hour), &ui); elapsed != time.Second {
			t.Errorf("killJobs returned after %s, want the cancellation (1s)", elapsed)
		}
		if strings.Contains(strings.Join(ui.VerboseCalls, "\n"), "did not exit") {
			t.Errorf("a cancellation must not be reported as a timeout: %v", ui.VerboseCalls)
		}
	})
}

// The bound covers the inspection itself, not only the pauses between polls.
func TestKillJobsBoundsAStalledInspection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ui := termiotest.NewTestMock(t)
		job := &msbtest.MockJob{InspectFn: func(ctx context.Context) (*msb.JobInfo, error) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Hour):
				return nil, errors.New("inspection was not bounded")
			}
		}}

		if elapsed := killJobsElapsed(context.Background(), job, &ui); elapsed != 10*time.Second {
			t.Errorf("killJobs returned after %s, want the 10s bound", elapsed)
		}
		if !slices.Contains(ui.VerboseCalls, "job stale did not exit within 10s") {
			t.Errorf("expected a timeout note, got %v", ui.VerboseCalls)
		}
	})
}

// A job that was not killed has no exit to wait for.
func TestKillJobsDoesNotWaitAfterAFailedKill(t *testing.T) {
	for _, killErr := range []error{errors.New("kill boom"), &msbSdk.JobError{Code: "job_not_running"}} {
		synctest.Test(t, func(t *testing.T) {
			ui := termiotest.NewTestMock(t)
			job := jobExitingAfter(time.Hour)
			job.KillErr = killErr

			if elapsed := killJobsElapsed(context.Background(), job, &ui); elapsed != 0 {
				t.Errorf("killJobs waited %s after Kill returned %v", elapsed, killErr)
			}
		})
	}
}

func TestAwaitJobReadyInspectErrorKeepsPolling(t *testing.T) {
	job := &msbtest.MockJob{
		InspectFn: func(context.Context) (*msb.JobInfo, error) { return nil, errors.New("inspect boom") },
	}
	probe := func(context.Context) (bool, string) { return true, "" }
	if err := awaitJobReady(
		context.Background(), job, "dockerd", probe, nil, time.Second, time.Millisecond,
	); err != nil {
		t.Fatalf("awaitJobReady() = %v, want nil (inspect error must not be death)", err)
	}
}

func TestAwaitJobReadyReturnsOnProbe(t *testing.T) {
	calls := 0
	probe := func(context.Context) (bool, string) {
		calls++
		return calls >= 2, ""
	}
	if err := awaitJobReady(
		context.Background(), &msbtest.MockJob{}, "daemon", probe, nil, time.Second, time.Millisecond,
	); err != nil {
		t.Fatalf("awaitJobReady() = %v, want nil", err)
	}
}

func TestAwaitJobReadyCrashReturnsExitAndLogs(t *testing.T) {
	code := 1
	job := &msbtest.MockJob{
		Info:  &msb.JobInfo{ExitCode: &code},
		Logs_: []msb.JobLogEntry{{Data: []byte("containerd failed")}},
	}
	err := awaitJobReady(
		context.Background(),
		job,
		"dockerd",
		func(context.Context) (bool, string) { return false, "" },
		nil,
		time.Second,
		time.Millisecond,
	)
	if err == nil || !strings.Contains(err.Error(), "exit 1") || !strings.Contains(err.Error(), "containerd failed") {
		t.Fatalf("awaitJobReady() = %v, want exit-code and log tail", err)
	}
}

func TestAwaitJobReadyTimeoutIncludesLogs(t *testing.T) {
	job := &msbtest.MockJob{Logs_: []msb.JobLogEntry{{Data: []byte("timed-out sentinel")}}}
	err := awaitJobReady(
		context.Background(),
		job,
		"dockerd",
		func(context.Context) (bool, string) { return false, "still down" },
		nil,
		time.Millisecond,
		time.Millisecond,
	)
	if err == nil || !strings.Contains(err.Error(), "timed-out sentinel") {
		t.Fatalf("awaitJobReady() = %v, want timeout with log tail", err)
	}
	if !strings.Contains(err.Error(), "still down") {
		t.Errorf("awaitJobReady() = %v, want the probe detail in the timeout", err)
	}
}

func TestAwaitJobReadyContextDone(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := awaitJobReady(
		ctx,
		&msbtest.MockJob{},
		"dockerd",
		func(context.Context) (bool, string) { return false, "" },
		nil,
		time.Hour,
		time.Hour,
	)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("awaitJobReady() = %v, want context.Canceled", err)
	}
}

// TestInspectJobErrorReturnsNil verifies a transient Inspect error is reported
// as no info, even when the runtime returns a non-nil info alongside the error,
// so the readiness loop keeps polling rather than treating a stale result as
// current.
func TestInspectJobErrorReturnsNil(t *testing.T) {
	job := &msbtest.MockJob{InspectFn: func(context.Context) (*msb.JobInfo, error) {
		return &msb.JobInfo{ID: "x"}, errors.New("inspect boom")
	}}
	if got := inspectJob(context.Background(), job); got != nil {
		t.Fatalf("inspectJob() = %v, want nil on error", got)
	}
}

func TestProbeHealthy(t *testing.T) {
	failing := msbtest.NewMockSandbox(msbtest.SandboxOpts{ShellErr: errors.New("shell boom")})
	if healthy, detail := probeHealthy(context.Background(), failing, "docker info"); healthy {
		t.Error("shell error must be unhealthy")
	} else if !strings.Contains(detail, "shell boom") {
		t.Errorf("detail = %q, want the shell error", detail)
	}
	ok := msbtest.NewMockSandbox(msbtest.SandboxOpts{})
	if healthy, _ := probeHealthy(context.Background(), ok, "other probe"); !healthy {
		t.Error("successful shell must be healthy")
	}
	noResult := msbtest.NewMockSandbox(msbtest.SandboxOpts{ShellOut: map[string]msb.ShellResult{"nil probe": nil}})
	if healthy, detail := probeHealthy(
		context.Background(),
		noResult,
		"nil probe",
	); healthy ||
		detail != "probe returned no result" {
		t.Errorf("probeHealthy() = (%v, %q), want (false, %q)", healthy, detail, "probe returned no result")
	}
}

// TestProbeHealthyReportsFailedCommandDetail pins the diagnostic detail a
// failing (but executing) probe returns: stderr preferred, then stdout, then an
// empty-body placeholder.
func TestProbeHealthyReportsFailedCommandDetail(t *testing.T) {
	cases := []struct {
		name   string
		result msb.ShellResult
		want   string
	}{
		{
			name:   "stderr",
			result: msbtest.NewTestResult(false, 1, "", "cannot connect to the Docker daemon", nil),
			want:   "probe exit 1: cannot connect to the Docker daemon",
		},
		{
			name:   "stdout fallback",
			result: msbtest.NewTestResult(false, 2, "from stdout", "", nil),
			want:   "probe exit 2: from stdout",
		},
		{
			name:   "no output",
			result: msbtest.NewTestResult(false, 7, "", "", nil),
			want:   "probe exit 7: (no output)",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sb := msbtest.NewMockSandbox(msbtest.SandboxOpts{
				ShellOut: map[string]msb.ShellResult{"docker info": tc.result},
			})
			healthy, detail := probeHealthy(context.Background(), sb, "docker info")
			if healthy {
				t.Fatal("non-zero probe must be unhealthy")
			}
			if detail != tc.want {
				t.Errorf("detail = %q, want %q", detail, tc.want)
			}
		})
	}
}
