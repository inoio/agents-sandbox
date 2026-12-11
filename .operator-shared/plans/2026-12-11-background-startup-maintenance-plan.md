# Background Startup Maintenance Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Run auto-prune behind the agent session under a reusable maintenance group, capture its output, replay it after the TUI closes, and move the one-time legacy runtime notice to the same post-session point (#215).

**Architecture:** A new `internal/maintenance` package owns a `Group` of named tasks, a per-task capture `recorder`, a wait-then-cancel `Drain`, and ordered replay through a narrow `termio.Reporter`. `cmd` registers the prune task and drains after the session; `session.Run`/`Shell` start the group once `prepareSandbox` returns, via a `RunOptions.StartMaintenance` hook. The legacy runtime notice becomes an exported `ShowNotice` called from `cmd` after the drain.

**Tech Stack:** Go 1.27, cobra/viper, testify, the repo's `termiotest` doubles.

**Spec:** `.operator-shared/plans/2026-12-11-background-startup-maintenance-design.md`

## Global Constraints

- Go 1.27; run `make fmt` and `make lint` (never `go vet`); `make test` at the end.
- Never write to the real terminal while the attach owns it: a maintenance task receives only `termio.Reporter`.
- A maintenance task's failure or panic never changes the session's exit status; `Drain` is bounded (`drainTimeout` 5s, then `cancelGrace` 2s).
- Replay is in registration order and goes through the real UI, so `--quiet` and log levels still apply.
- The prune task keeps today's `Out`→`Verbose` redirect, so the summary stays verbose-gated.
- `--dry-run` makes no changes; `--dry-run-vm` keeps a real prune (today's behavior).
- Commit per task; do not commit in `/workspace/main`.

## Review Focus

1. **Short session (attach-and-quit, Ctrl-D in serve-only):** maintenance must still get its bounded chance to finish and must never keep the process alive. Pinned by Task 2's natural-completion, caller-cancellation, and timeout tests.
2. **Deterministic output order:** tasks that finish in the opposite order from registration must still replay in registration order. Pinned by Task 2's ordering test.
3. **Quiet/verbosity:** the prune summary must remain invisible without `-v` and appear with it after replay. Pinned by Task 4's redirect test and Task 2's method-mapping test.
4. **Preview paths:** `--dry-run` still deletes nothing, and `--dry-run-vm` still runs a real prune; both are now bounded. Pinned by Task 4's mode tests.
5. **Notice exactly once, at the right time:** shown after a prepared non-preview session, silent while the migration decision is unmade, acknowledged once, and silent on preview/failed prepare. Pinned by Task 5's tests.

---

### Task 1: Narrow reporter role

**Files:**
- Modify: `internal/termio/termio.go`
- Modify: `internal/sandbox/pruning/cleanup.go`
- Modify: `internal/sandbox/pruning/prune.go`
- Test: `internal/termio/termio_test.go`

**Interfaces:**
- Consumes: nothing.
- Produces: `type Reporter interface { Out(string); Outf(string, ...any); Warn(string); Warnf(string, ...any); Verbose(string); Verbosef(string, ...any) }`; `pruning.AutoPrune(ctx context.Context, dclient docker.Client, threshold time.Duration, dryRun bool, ui termio.Reporter, retain ...state.Key)`; `pruning.Prune(ctx context.Context, dclient docker.Client, opts PruneOptions, ui termio.Reporter) (*StaleReport, error)`; `pruning.RenderPruneSummary(ui termio.Reporter, report *StaleReport, dryRun bool)`.

- [ ] **Step 1: Write the failing test**

```go
func TestReporterWritesThroughToTheUI(t *testing.T) {
	var stdout bytes.Buffer
	var reporter Reporter = New(nil, &stdout, io.Discard, false, LevelInfo, false, false)

	reporter.Outf("prune %d", 2)

	if !strings.Contains(stdout.String(), "prune 2") {
		t.Fatalf("stdout = %q, want the reporter's formatted line", stdout.String())
	}
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/termio/ -run TestReporterWritesThroughToTheUI -v`
Expected: FAIL with `undefined: Reporter`.

- [ ] **Step 3: Add `Reporter` and narrow the prune signatures**

Add to `internal/termio/termio.go`, above `UI`, plus `var _ Reporter = (*printer)(nil)` beside the other assertions:

```go
// Reporter is the write-only surface a background maintenance task may use. A
// task never receives the full UI, so it cannot prompt, spin, or write to the
// terminal it cannot see.
type Reporter interface {
	Out(msg string)
	Outf(format string, args ...any)
	Warn(msg string)
	Warnf(format string, args ...any)
	Verbose(msg string)
	Verbosef(format string, args ...any)
}
```

Change the three `ui termio.UI` parameters in `internal/sandbox/pruning/cleanup.go` and `internal/sandbox/pruning/prune.go` (`AutoPrune`, `Prune`, `RenderPruneSummary`) to `termio.Reporter`. Leave every other renderer alone; they are command-only.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/termio/... ./internal/sandbox/pruning/...`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/termio/termio.go internal/termio/termio_test.go internal/sandbox/pruning/cleanup.go internal/sandbox/pruning/prune.go
git commit -m "refactor(termio): add the write-only Reporter role for maintenance"
```

---

### Task 2: The maintenance group

**Files:**
- Create: `internal/maintenance/group.go`
- Test: `internal/maintenance/group_test.go`

**Interfaces:**
- Consumes: `termio.Reporter`.
- Produces:
  - `type Group struct { ... }`
  - `func New(ui termio.Reporter) *Group`
  - `func (g *Group) Register(name string, run func(context.Context, termio.Reporter) error)`
  - `func (g *Group) Start(ctx context.Context)`
  - `func (g *Group) Started() bool`
  - `func (g *Group) Drain()`
  - package vars `drainTimeout = 5 * time.Second`, `cancelGrace = 2 * time.Second` (test seams).

- [ ] **Step 1: Write the failing tests**

Create `internal/maintenance/group_test.go` with a recording reporter and these tests. `recordingReporter` stores `[]string` entries like `"out:hello"`, `"warn:oops"`, `"verbose:detail"`; guard it with a mutex.

```go
func TestGroupReplaysAfterDrainInRegistrationOrder(t *testing.T) {
	ui := &recordingReporter{}
	group := New(ui)
	releaseFirst := make(chan struct{})
	group.Register("first", func(_ context.Context, out termio.Reporter) error {
		<-releaseFirst
		out.Out("first line")
		return nil
	})
	group.Register("second", func(_ context.Context, out termio.Reporter) error {
		out.Out("second line")
		return nil
	})

	group.Start(context.Background())
	// Let the second task finish before releasing the first.
	time.Sleep(20 * time.Millisecond)
	if got := ui.snapshot(); len(got) != 0 {
		t.Fatalf("output before Drain = %v, want none", got)
	}
	close(releaseFirst)
	group.Drain()

	want := []string{"out:first line", "out:second line"}
	if got := ui.snapshot(); !slices.Equal(got, want) {
		t.Errorf("output = %v, want %v", got, want)
	}
}

func TestGroupMapsReporterMethodsToTheRealUI(t *testing.T) {
	ui := &recordingReporter{}
	group := New(ui)
	group.Register("task", func(_ context.Context, out termio.Reporter) error {
		out.Outf("out %d", 1)
		out.Warnf("warn %d", 2)
		out.Verbosef("verbose %d", 3)
		return nil
	})

	group.Start(context.Background())
	group.Drain()

	want := []string{"out:out 1", "warn:warn 2", "verbose:verbose 3"}
	if got := ui.snapshot(); !slices.Equal(got, want) {
		t.Errorf("output = %v, want %v", got, want)
	}
}

func TestGroupReportsTaskErrorNonFatally(t *testing.T) {
	ui := &recordingReporter{}
	group := New(ui)
	group.Register("boom", func(context.Context, termio.Reporter) error { return errors.New("boom") })
	group.Register("fine", func(_ context.Context, out termio.Reporter) error { out.Out("ok"); return nil })

	group.Start(context.Background())
	group.Drain()

	want := []string{"warn:maintenance: boom: boom", "out:ok"}
	if got := ui.snapshot(); !slices.Equal(got, want) {
		t.Errorf("output = %v, want %v", got, want)
	}
}

func TestGroupRecoversTaskPanic(t *testing.T) {
	ui := &recordingReporter{}
	group := New(ui)
	group.Register("panics", func(context.Context, termio.Reporter) error { panic("kaboom") })

	group.Start(context.Background())
	group.Drain()

	if got := ui.snapshot(); len(got) != 1 || !strings.Contains(got[0], "panic: kaboom") {
		t.Errorf("output = %v, want one panic warning", got)
	}
}

func TestGroupWaitsForNaturalCompletion(t *testing.T) {
	ui := &recordingReporter{}
	group := New(ui)
	group.Register("slow", func(_ context.Context, out termio.Reporter) error {
		time.Sleep(20 * time.Millisecond)
		out.Out("done")
		return nil
	})

	group.Start(context.Background())
	group.Drain()

	if got := ui.snapshot(); !slices.Equal(got, []string{"out:done"}) {
		t.Errorf("output = %v, want the natural completion", got)
	}
}

func TestGroupCancelsAndNamesTaskThatOutlivesTheBound(t *testing.T) {
	originalTimeout, originalGrace := drainTimeout, cancelGrace
	drainTimeout, cancelGrace = 10*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { drainTimeout, cancelGrace = originalTimeout, originalGrace })

	ui := &recordingReporter{}
	group := New(ui)
	release := make(chan struct{})
	defer close(release)
	group.Register("stuck", func(ctx context.Context, _ termio.Reporter) error {
		<-ctx.Done()
		<-release
		return ctx.Err()
	})

	group.Start(context.Background())
	group.Drain()

	if got := ui.snapshot(); len(got) != 1 || !strings.Contains(got[0], "did not finish within") {
		t.Errorf("output = %v, want the bounded timeout line", got)
	}
}

func TestGroupDoesNotReportDrainCancellationAsFailure(t *testing.T) {
	originalTimeout, originalGrace := drainTimeout, cancelGrace
	drainTimeout, cancelGrace = 10*time.Millisecond, time.Second
	t.Cleanup(func() { drainTimeout, cancelGrace = originalTimeout, originalGrace })

	ui := &recordingReporter{}
	group := New(ui)
	group.Register("cancelled", func(ctx context.Context, _ termio.Reporter) error {
		<-ctx.Done()
		return ctx.Err()
	})

	group.Start(context.Background())
	group.Drain()

	for _, line := range ui.snapshot() {
		if strings.Contains(line, "cancelled: context canceled") {
			t.Errorf("output = %v, must not report a drain cancellation as a failure", ui.snapshot())
		}
	}
}

func TestGroupIgnoresCallerContextCancellation(t *testing.T) {
	originalTimeout := drainTimeout
	drainTimeout = 10 * time.Millisecond
	t.Cleanup(func() { drainTimeout = originalTimeout })

	ui := &recordingReporter{}
	group := New(ui)
	started := make(chan struct{})
	group.Register("detached", func(ctx context.Context, out termio.Reporter) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})

	ctx, cancel := context.WithCancel(context.Background())
	group.Start(ctx)
	<-started
	cancel()
	time.Sleep(10 * time.Millisecond)
	if got := ui.snapshot(); len(got) != 0 {
		t.Fatalf("output after caller cancel = %v, want none; the task must still run", got)
	}
	group.Drain()
}

func TestGroupDrainAndStartAreIdempotent(t *testing.T) {
	ui := &recordingReporter{}
	group := New(ui)
	var runs int
	group.Register("once", func(_ context.Context, out termio.Reporter) error {
		runs++
		out.Out("once")
		return nil
	})

	group.Start(context.Background())
	group.Start(context.Background())
	group.Drain()
	group.Drain()

	if runs != 1 {
		t.Errorf("runs = %d, want 1", runs)
	}
	if got := ui.snapshot(); !slices.Equal(got, []string{"out:once"}) {
		t.Errorf("output = %v, want one replay", got)
	}
}

func TestGroupRejectsRegisterAfterStart(t *testing.T) {
	group := New(&recordingReporter{})
	group.Start(context.Background())
	defer func() {
		if recover() == nil {
			t.Error("Register after Start did not panic")
		}
	}()
	group.Register("late", func(context.Context, termio.Reporter) error { return nil })
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/maintenance/ -v`
Expected: FAIL with `undefined: New`.

- [ ] **Step 3: Implement the group**

`internal/maintenance/group.go`:

```go
package maintenance

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/inoio/agents-sandbox/internal/termio"
)

var (
	drainTimeout = 5 * time.Second
	cancelGrace  = 2 * time.Second
)

type task struct {
	name     string
	run      func(context.Context, termio.Reporter) error
	recorder *recorder
	done     chan struct{}
	err      error
}

type Group struct {
	ui      termio.Reporter
	tasks   []*task
	cancel  context.CancelFunc
	started bool
	drained bool
	cancelled bool
}

func New(ui termio.Reporter) *Group { return &Group{ui: ui} }

func (g *Group) Register(name string, run func(context.Context, termio.Reporter) error) {
	if g.started {
		panic("maintenance: Register after Start")
	}
	g.tasks = append(g.tasks, &task{name: name, run: run, recorder: &recorder{}, done: make(chan struct{})})
}

func (g *Group) Start(ctx context.Context) {
	if g.started {
		return
	}
	g.started = true
	groupCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	g.cancel = cancel
	for _, t := range g.tasks {
		go func(t *task) {
			defer close(t.done)
			defer func() {
				if r := recover(); r != nil {
					t.err = fmt.Errorf("panic: %v", r)
				}
			}()
			t.err = t.run(groupCtx, t.recorder)
		}(t)
	}
}

func (g *Group) Started() bool { return g.started }

func (g *Group) Drain() {
	if !g.started || g.drained {
		return
	}
	g.drained = true

	allDone := make(chan struct{})
	go func() {
		for _, t := range g.tasks {
			<-t.done
		}
		close(allDone)
	}()

	select {
	case <-allDone:
	case <-time.After(drainTimeout):
		g.cancelled = true
		g.cancel()
		select {
		case <-allDone:
		case <-time.After(cancelGrace):
		}
	}

	for _, t := range g.tasks {
		t.recorder.replay(g.ui)
		select {
		case <-t.done:
			switch {
			case t.err == nil:
			case g.cancelled && (errors.Is(t.err, context.Canceled) || errors.Is(t.err, context.DeadlineExceeded)):
				g.ui.Warnf("maintenance: %s did not finish within %s", t.name, drainTimeout)
			default:
				g.ui.Warnf("maintenance: %s: %v", t.name, t.err)
			}
		default:
			g.ui.Warnf("maintenance: %s did not finish within %s", t.name, drainTimeout)
		}
	}
}
```

`recorder` (same file): `type level uint8` with `levelOut`, `levelWarn`, `levelVerbose`; `entry{level, text}`; `add` under a `sync.Mutex`; `Outf`/`Warnf`/`Verbosef` render with `fmt.Sprintf`; a `snapshot()` copies entries under the lock; `replay(ui)` snapshots and calls `ui.Out`/`Warn`/`Verbose`.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/maintenance/ -v`
Expected: PASS (including `-race` later).

- [ ] **Step 5: Commit**

```bash
git add internal/maintenance/group.go internal/maintenance/group_test.go
git commit -m "feat(maintenance): add the background maintenance group"
```

---

### Task 3: Start maintenance after prepare

**Files:**
- Modify: `internal/sandbox/options/options.go`
- Modify: `internal/sandbox/session/run.go`
- Test: `internal/sandbox/session/run_test.go`

**Interfaces:**
- Consumes: nothing.
- Produces: `RunOptions.StartMaintenance func(context.Context)` (set only by `cmd`; nil means none).

- [ ] **Step 1: Write the failing tests**

Add to `internal/sandbox/session/run_test.go`:

```go
func TestRunStartsMaintenanceAfterPrepare(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	orig := prepareSandbox
	prepared := false
	prepareSandbox = func(context.Context, options.RunOptions, bool, termio.UI) (preparedSandbox, error) {
		prepared = true
		return &fakePrepared{}, nil
	}
	defer func() { prepareSandbox = orig }()

	started := false
	opts := resolvedRunOptions(t, options.RunOptions{
		StartMaintenance: func(context.Context) {
			if !prepared {
				t.Error("StartMaintenance ran before prepare completed")
			}
			started = true
		},
	})

	if err := Run(context.Background(), opts, options.ModeSkipVM, ui); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !started {
		t.Error("StartMaintenance was not called")
	}
}

func TestRunDoesNotStartMaintenanceWhenPrepareFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	orig := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, termio.UI) (preparedSandbox, error) {
		return nil, errors.New("prepare failed")
	}
	defer func() { prepareSandbox = orig }()

	started := false
	opts := resolvedRunOptions(t, options.RunOptions{
		StartMaintenance: func(context.Context) { started = true },
	})

	if err := Run(context.Background(), opts, options.ModeSkipVM, ui); err == nil {
		t.Fatal("Run error = nil, want the prepare failure")
	}
	if started {
		t.Error("StartMaintenance ran after a failed prepare")
	}
}

func TestShellStartsMaintenanceAfterPrepare(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	orig := prepareSandbox
	prepareSandbox = func(context.Context, options.RunOptions, bool, termio.UI) (preparedSandbox, error) {
		return &fakePrepared{}, nil
	}
	defer func() { prepareSandbox = orig }()

	started := false
	opts := resolvedRunOptions(t, options.RunOptions{
		StartMaintenance: func(context.Context) { started = true },
	})

	if err := Shell(context.Background(), opts, options.ModeSkipVM, ui); err != nil {
		t.Fatalf("Shell: %v", err)
	}
	if !started {
		t.Error("Shell did not call StartMaintenance")
	}
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/sandbox/session/ -run 'TestRunStartsMaintenance|TestRunDoesNotStartMaintenance|TestShellStartsMaintenance' -v`
Expected: FAIL with `unknown field StartMaintenance` (or the callbacks never run).

- [ ] **Step 3: Add the field and the start hook**

In `RunOptions` (`internal/sandbox/options/options.go`), next to `Recreate`:

```go
	// StartMaintenance starts the run's background maintenance once the
	// session's VM is ready. cmd sets it; nil means no maintenance.
	StartMaintenance func(context.Context)
```

In `internal/sandbox/session/run.go`, add a helper and call it in both `Run` and `Shell` immediately after `defer ses.Cleanup()`:

```go
// startDeferredMaintenance starts a run's background maintenance after prepare,
// when the session's VM exists and the sweep can no longer race its creation.
func startDeferredMaintenance(ctx context.Context, opts options.RunOptions) {
	if opts.StartMaintenance != nil {
		opts.StartMaintenance(ctx)
	}
}
```

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/sandbox/session/ -run 'TestRunStartsMaintenance|TestRunDoesNotStartMaintenance|TestShellStartsMaintenance' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/options/options.go internal/sandbox/session/run.go internal/sandbox/session/run_test.go
git commit -m "feat(session): start deferred maintenance after prepare"
```

---

### Task 4: Wire the run and shell commands

**Files:**
- Modify: `cmd/agents-sandbox/commands_cli.go`
- Modify: `cmd/agents-sandbox/commands.go`
- Modify: `cmd/agents-sandbox/cli_execute_test.go`
- Modify: `cmd/agents-sandbox/cli_lifecycle_journey_test.go`
- Create: `cmd/agents-sandbox/cli_maintenance_test.go`

**Interfaces:**
- Consumes: `maintenance.New`, `Group.Register/Start/Started/Drain`, `termio.Reporter`.
- Produces: `var autoPrune func(context.Context, docker.Client, time.Duration, bool, termio.Reporter, ...state.Key)`; `autoPruneOutToVerboseRedirect{Reporter termio.Reporter}`; `func registerStartupMaintenance(group *maintenance.Group, cmd *cobra.Command, mode options.Mode, opts options.RunOptions)`.

- [ ] **Step 1: Write the failing tests**

Update the two existing seam stubs to use `termio.Reporter` in their signatures (`cli_execute_test.go:173`, `cli_lifecycle_journey_test.go:181`), and change `autoPruneOutToVerboseRedirect{UI: ui}` to `{Reporter: ui}`.

Add `cmd/agents-sandbox/cli_maintenance_test.go`:

```go
func TestRunStartsRegisteredMaintenanceAfterSessionPrepare(t *testing.T) {
	initTestProjectDir(t)

	var mu sync.Mutex
	sessionStarted := false
	prunedAfterStart := false

	originalPrune := autoPrune
	autoPrune = func(_ context.Context, _ docker.Client, _ time.Duration, _ bool, _ termio.Reporter, _ ...state.Key) {
		mu.Lock()
		defer mu.Unlock()
		prunedAfterStart = sessionStarted
	}
	t.Cleanup(func() { autoPrune = originalPrune })

	originalSession := sessionRun
	sessionRun = func(ctx context.Context, opts options.RunOptions, _ options.Mode, _ termio.UI) error {
		mu.Lock()
		sessionStarted = true
		mu.Unlock()
		opts.StartMaintenance(ctx)
		return nil
	}
	t.Cleanup(func() { sessionRun = originalSession })

	root, _ := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun)
	if err := root.Execute(); err != nil {
		t.Fatalf("run: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if !prunedAfterStart {
		t.Error("the prune task ran before the session started maintenance")
	}
}

func TestRunDryRunVMStillRunsARealPrune(t *testing.T) {
	initTestProjectDir(t)

	var called, gotDryRun bool
	originalPrune := autoPrune
	autoPrune = func(_ context.Context, _ docker.Client, _ time.Duration, dryRun bool, _ termio.Reporter, _ ...state.Key) {
		called, gotDryRun = true, dryRun
	}
	t.Cleanup(func() { autoPrune = originalPrune })

	originalSession := sessionRun
	sessionRun = func(ctx context.Context, opts options.RunOptions, _ options.Mode, _ termio.UI) error {
		opts.StartMaintenance(ctx)
		return nil
	}
	t.Cleanup(func() { sessionRun = originalSession })

	root, _ := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--dry-run-vm")
	if err := root.Execute(); err != nil {
		t.Fatalf("run --dry-run-vm: %v", err)
	}
	if !called {
		t.Fatal("--dry-run-vm did not run the prune")
	}
	if gotDryRun {
		t.Error("--dry-run-vm prune ran in dry-run mode, want a real sweep")
	}
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./cmd/agents-sandbox/ -run 'TestRunStartsRegisteredMaintenance|TestRunShellInvokeStartupAutoPrune' -v`
Expected: FAIL — the stub signatures do not match `termio.UI`, or the prune still runs before the session.

- [ ] **Step 3: Register instead of running, and drain after the session**

- Change the `autoPrune` var type and `autoPruneOutToVerboseRedirect` to embed `termio.Reporter`.
- In `runStartupStages`, delete the `autoPrune(...)` call and its argument list; keep `opts.Trace.Record(lifecycle.Prune)` and the learn-artefact sweep where they are.
- Add `registerStartupMaintenance`:

```go
func registerStartupMaintenance(
	group *maintenance.Group,
	cmd *cobra.Command,
	mode options.Mode,
	opts options.RunOptions,
) {
	r := resolverFromContext(cmd.Context())
	if r == nil {
		return
	}
	group.Register("prune", func(ctx context.Context, reporter termio.Reporter) error {
		autoPrune(
			ctx,
			docker.Get(),
			r.AutoPruneAge(),
			mode.Previews(),
			&autoPruneOutToVerboseRedirect{Reporter: reporter},
			currentRunImageKeys(opts.Agent)...,
		)
		return nil
	})
}
```

- In `runFunc`, replace the final `return sessionRun(...)` with:

```go
		group := maintenance.New(ui)
		registerStartupMaintenance(group, cmd, mode, opts)
		opts.StartMaintenance = group.Start
		if mode.Previews() {
			group.Start(ctx)
			group.Drain()
		}
		runErr := sessionRun(ctx, opts, mode, ui)
		if !mode.Previews() {
			group.Drain()
		}
		return runErr
```

- Apply the same block to the `buildShellCmd` `RunE`, replacing its `return session.Shell(...)`.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./cmd/agents-sandbox/ -run 'TestRunStartsRegisteredMaintenance|TestRunDryRunVM|TestRunShellInvokeStartupAutoPrune|TestAutoPruneOutToVerboseRedirect|TestRunShellRecordTheLifecycleTrace' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/agents-sandbox/commands_cli.go cmd/agents-sandbox/commands.go cmd/agents-sandbox/cli_execute_test.go cmd/agents-sandbox/cli_lifecycle_journey_test.go cmd/agents-sandbox/cli_maintenance_test.go
git commit -m "feat(cmd): run auto-prune behind the session"
```

---

### Task 5: Defer the legacy runtime notice

**Files:**
- Modify: `internal/sandbox/runtimemigration/notice.go`
- Modify: `internal/sandbox/runtimemigration/offer.go`
- Modify: `internal/sandbox/runtimemigration/offer_test.go`
- Modify: `internal/sandbox/runtimemigration/notice_test.go`
- Modify: `cmd/agents-sandbox/commands_cli.go`
- Create: `cmd/agents-sandbox/cli_runtime_notice_test.go`

**Interfaces:**
- Consumes: `Group.Started()`, `runtimemigration.ShowNotice`.
- Produces: `func runtimemigration.ShowNotice(ui termio.UI)`; `var showRuntimeNotice = runtimemigration.ShowNotice` in `cmd`.

- [ ] **Step 1: Write the failing tests**

In `internal/sandbox/runtimemigration/offer_test.go`, convert the four notice tests that call `Offer` and expect a notice — `TestOfferShowsNoticeAfterCopy`, `TestOfferShowsNoticeAfterDismiss`, `TestOfferShowsNoticeOnLaterTerminalSession`, `TestOfferShowsNoticePendingNothingToCopy` — by keeping each setup and changing the assertion to `len(ui.AcknowledgeCalls) != 0` → error. Rename them `TestOfferDoesNotShowNoticeAfterCopy`, `TestOfferDoesNotShowNoticeAfterDismiss`, `TestOfferDoesNotShowNoticeOnLaterTerminalSession`, `TestOfferDoesNotShowNoticePendingNothingToCopy`. Keep `TestOfferNoticeOnceEver`'s seed and move its assertion to a `ShowNotice` test below.

Add to `notice_test.go`:

```go
func TestShowNoticeShowsOnTerminalMigration(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	legacy := installLegacyHome(t)
	addVolumeDir(t, legacy, naming.LegacyHomePrefix+"a")
	if err := seedRootState(state.RootState{Migrations: map[string]state.Migration{
		MigrationName: {Status: state.MigrationCompleted},
	}}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ShowNotice(ui)
	if len(ui.AcknowledgeCalls) != 1 {
		t.Errorf("AcknowledgeCalls = %v, want exactly one", ui.AcknowledgeCalls)
	}
}

func TestShowNoticeShowsPendingWhenNothingToCopy(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	legacy := installLegacyHome(t)
	addSandboxDir(t, legacy, naming.LegacyVMPrefix+"proj") // artifacts present, no volumes to copy
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ShowNotice(ui)
	if len(ui.AcknowledgeCalls) != 1 {
		t.Errorf("AcknowledgeCalls = %v, want the notice", ui.AcknowledgeCalls)
	}
}

func TestShowNoticeSilentWhileDecisionUnmade(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	legacy := installLegacyHome(t)
	addVolumeDir(t, legacy, naming.LegacyHomePrefix+"a")
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ShowNotice(ui)
	if len(ui.AcknowledgeCalls) != 0 {
		t.Errorf("AcknowledgeCalls = %v, want none while the migration decision is unmade", ui.AcknowledgeCalls)
	}
}
```

Add `cmd/agents-sandbox/cli_runtime_notice_test.go`:

```go
func TestRunShowsRuntimeNoticeAfterPreparedSession(t *testing.T) {
	initTestProjectDir(t)
	var called bool
	original := showRuntimeNotice
	showRuntimeNotice = func(termio.UI) { called = true }
	t.Cleanup(func() { showRuntimeNotice = original })

	originalSession := sessionRun
	sessionRun = func(ctx context.Context, opts options.RunOptions, _ options.Mode, _ termio.UI) error {
		opts.StartMaintenance(ctx)
		return nil
	}
	t.Cleanup(func() { sessionRun = originalSession })

	root, _ := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun)
	if err := root.Execute(); err != nil { t.Fatalf("run: %v", err) }
	if !called { t.Error("the runtime notice was not shown after a prepared session") }
}

func TestRunSkipsRuntimeNoticeOnPreview(t *testing.T) {
	initTestProjectDir(t)
	var called bool
	original := showRuntimeNotice
	showRuntimeNotice = func(termio.UI) { called = true }
	t.Cleanup(func() { showRuntimeNotice = original })

	root, _ := setupRunMocks(t, &msbtest.MockMsbClient{}, &msbtest.MockSandbox{}, cmdRun, "--dry-run")
	if err := root.Execute(); err != nil { t.Fatalf("run --dry-run: %v", err) }
	if called { t.Error("the runtime notice was shown on a preview") }
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/sandbox/runtimemigration/ ./cmd/agents-sandbox/ -run 'TestOfferDoesNotShowNotice|TestShowNotice|TestRunShowsRuntimeNotice|TestRunSkipsRuntimeNotice' -v`
Expected: FAIL — `undefined: ShowNotice`, and `Offer` still shows the notice.

- [ ] **Step 3: Export the notice behind the decision gate and call it from `cmd`**

In `notice.go`:

```go
// ShowNotice prints the one-time legacy runtime notice for a run that did not
// pass through Offer's terminal branches. It shows once the migration decision
// is completed or dismissed, or when it is still unmade but there is nothing
// left to decide; it never shows while a decision is pending.
func ShowNotice(ui termio.UI) {
	rootState, err := state.ReadRootState()
	if err != nil {
		_ = showNotice(ui)
		return
	}
	m, _ := migration(rootState, MigrationName)
	if m.Status != state.MigrationCompleted && m.Status != state.MigrationDismissed {
		names, namesErr := necessaryVolumesFor(m)
		present, presentErr := presentLegacyTargetsFor()
		if namesErr != nil || presentErr != nil || len(names) > 0 || len(unclearVolumes(m, present)) > 0 {
			return
		}
	}
	_ = showNotice(ui)
}
```

Remove the three `return showNotice(ui)` / `return showNotice` lines from `Offer`; return `nil` at each point instead. Update `Offer`'s doc comment: it no longer prints the notice.

In `commands_cli.go`, add the seam:

```go
// showRuntimeNotice is the deferred legacy-runtime notice seam: a variable so a
// cmd test can assert the post-session call without reading root state.
var showRuntimeNotice = runtimemigration.ShowNotice
```

After the drain in `runFunc` and the shell `RunE`:

```go
		if !mode.Previews() && group.Started() {
			showRuntimeNotice(ui)
		}
```

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/sandbox/runtimemigration/ ./cmd/agents-sandbox/ -run 'TestOffer|TestShowNotice|TestRunShowsRuntimeNotice|TestRunSkipsRuntimeNotice' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/runtimemigration/notice.go internal/sandbox/runtimemigration/offer.go internal/sandbox/runtimemigration/offer_test.go internal/sandbox/runtimemigration/notice_test.go cmd/agents-sandbox/commands_cli.go cmd/agents-sandbox/cli_runtime_notice_test.go
git commit -m "feat(runtimemigration): show the legacy runtime notice after the session"
```

---

### Task 6: Document the deferred stage and add the changelog

**Files:**
- Modify: `.operator-shared/specs/vm/lifecycle.md`
- Create: `changelog.d/<number>.changed.md` (via the helper)

**Interfaces:**
- Consumes: everything above.
- Produces: documentation only.

- [ ] **Step 1: Update the lifecycle spec**

- Stage table row 3 owner: `cmd.registerStartupMaintenance` → `maintenance.Group` → `pruning.AutoPrune`.
- Trace paragraph: state that `prune` is recorded when the command registers it (before `resolve-identity`), while its work starts after `ensure-vm` and runs concurrently with `attach`; the trace records the stage, not its completion.
- Mode table: leave `prune: yes` / `report only` as is; add one line to the `--dry-run` bullet that the report-only prune is bounded by the maintenance drain and still makes no changes.

- [ ] **Step 2: Add the changelog fragment**

Run:

```bash
scripts/new-changelog-fragment.sh changed 'Startup auto-prune and the one-time runtime notice now run behind the session and report after it closes (#215)'
```

Use the script's guessed number unless the PR number is already known; rename the file if it guessed wrong.

- [ ] **Step 3: Real-VM concurrency check**

Run: `make test-msb-startup` (needs KVM, docker, and network). Confirm a harness reaches its full-screen TUI while the background prune runs, with no runtime concurrent-access error. If attach fails or the runtime reports interference, stop and report it: the design's fallback is approach B for the sweep, decided before merging.

- [ ] **Step 4: Run the full gates**

Run: `make fmt && make lint && make test && make brain-check`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add .operator-shared/specs/vm/lifecycle.md changelog.d/
git commit -m "docs(lifecycle): record the deferred prune stage"
```
