---
description: Design for running non-interactive startup maintenance (auto-prune first) in background goroutines behind the agent session, capturing their output and replaying it after the TUI closes, plus deferring the one-time legacy runtime notice to the same post-session point (#215).
read_if: Implementing or reviewing background startup maintenance (#215), the maintenance group seam, the deferred prune stage, the post-session runtime notice, or a task that must not write to the terminal while the attach owns it.
---

# Background startup maintenance

Date: 2026-12-11

Issue: #215. Related: #214 (storage-budget trigger, not implemented), #1103 (prune locking, separate).

## Intent

Startup work runs before the user sees the agent session. Host preflight, the self-upgrade check, and a full auto-prune sweep all complete before the TUI opens, and auto-prune is silent-but-blocking maintenance the user did not ask for. Any host-side output during the attach corrupts the terminal, which is why the notify watcher already defers its drop summary until after the TUI closes.

This design moves non-interactive, output-producing maintenance behind the session: register it before attach, run it in goroutines, capture its output, and replay the collected output after the session has closed. Auto-prune is the first client; the one-time legacy runtime notice moves to the same post-session point because it is deferred work, not because it is expensive.

## Goals

- `run` and `shell` open without waiting for the auto-prune sweep.
- Auto-prune output (including the budget measurement of #214 later) never reaches the terminal while the attach owns it.
- The collected output is printed after the session exits, in registration order, through the real UI so `--quiet` and verbosity still apply.
- A failing or stuck maintenance task never fails or holds the session.
- One reusable seam, so a later maintenance task is one registration.

## Non-goals

- Moving image builds or VM start off the critical path; the session cannot start without them.
- Moving the interactive legacy home-volume migration offer; it decides before home resolution and blocks the run (#215's own analysis).
- The learn-artefact sweep and image-rebuild work; they stay where they are (the latter tracked in #1104).
- Changing what prune considers live or what it reclaims (#1103 owns the locking gap).

## Anti-goals

- A maintenance task writing to the real terminal, a spinner, or an inherited file descriptor during the session.
- A maintenance error changing the session's exit status.
- A stuck task keeping the process alive past a bounded wait.

## Approaches considered

**A. Capture sink + concurrent goroutines (chosen).** Register tasks, start them once the session's VM is ready, capture writes per task, replay in registration order after the session returns. The narrow sink makes "write only through the sink" a compile-time property for the task.

**B. Synchronous after the session.** No goroutine or capture; run tasks after the TUI closes and print directly. Simpler and terminal-safe by construction, but it does not overlap the work with the session: a user who attaches and quits immediately pays today's sweep cost at the worst moment, and a long serve gains nothing. It also cannot host a task that should run during the session.

**C. Detached child process.** Spawn the existing `prune` command with its output to a temp file and print the file on exit. Fully isolated, but needs process supervision, runtime-home and environment propagation, and a cancellation and exit-status policy, for one cheap sweep.

A is chosen because the overlap is the point and the capture is small. B is the fallback if holding a goroutine through the session proves troublesome.

## Design

### Roles and packages

- `termio.Reporter` — a new narrow write-only interface: `Out`/`Outf`, `Warn`/`Warnf`, `Verbose`/`Verbosef`. It is the only surface a maintenance task receives, and the only surface auto-prune uses (it calls `Outf`, `Warnf`, and `Verbosef`). `*termio.printer` satisfies it.
- `internal/maintenance` — the seam. It owns task registration, goroutine lifecycle, per-task capture, ordering, the drain bound, and error reporting.
- `pruning.AutoPrune`, `pruning.Prune`, and `RenderPruneSummary` narrow their UI parameter from `termio.UI` to `termio.Reporter`. All existing callers pass a `termio.UI`, so this is a source-compatible signature change.

### The maintenance group

```go
type Task struct {
    Name string
    Run  func(context.Context, termio.Reporter) error
}

type Group struct { /* real reporter, tasks, cancel, per-task done channels, started */ }

func New(ui termio.Reporter) *Group
func (g *Group) Register(name string, run func(context.Context, termio.Reporter) error)
func (g *Group) Start(ctx context.Context)  // starts every registered task once
func (g *Group) Started() bool              // whether Start ran
func (g *Group) Drain()                     // cancel, wait bounded, replay
```

- `Register` must precede `Start`; the group does not support concurrent registration and does not add a mutex for a case that cannot occur. A post-`Start` registration is a programming error and panics with a clear message.
- `Start` derives its context with `context.WithoutCancel(ctx)`, then `WithCancel`, and launches one goroutine per task, each with its own `recorder`. Detaching matters: a serve-only session ends by cancelling the context it was started with, and a session context cancelled at teardown would abort every task at the same instant `Drain` begins. Only `Drain` cancels maintenance. It is idempotent: a second call is a no-op.
- A task's panic is recovered in its goroutine and turned into an error, so maintenance cannot crash the session.

### Capture and replay

`recorder` implements `termio.Reporter` and appends `{level, renderedText}` entries, rendering with `fmt.Sprintf` at call time (arguments are copied by formatting, so no caller slice can mutate later).

`Drain`:

1. records that it is draining, then **waits for every task to finish naturally**, up to `drainTimeout` (default 5s, a test seam variable). It does not cancel on entry: a short session — attach and quit, a serve that stops promptly — is exactly the case where the task should still get its bounded chance to finish;
2. on timeout, cancels the group context and waits up to `cancelGrace` (default 2s) for tasks to return, so a task that honours cancellation does not leave the process exiting mid-operation;
3. replays each task's entries **in registration order**, regardless of completion order, calling the matching real-UI method (`Out`→`ui.Out`, `Warn`→`ui.Warn`, `Verbose`→`ui.Verbose`) so quiet and level gating apply exactly as if the task had run in the foreground;
4. after a task's captured output, reports a returned error as `ui.Warnf("maintenance: %s: %v", name, err)` and a task still running after the bound as `ui.Warnf("maintenance: %s did not finish within %s", name, drainTimeout)`. An error that is `context.Canceled` or `context.DeadlineExceeded` **because Drain cancelled the task** is folded into the "did not finish" line and not reported as a failure. A task with neither output nor error prints nothing.

Replaying partial output from an unfinished task is deliberate: a prune summary is written last, so a partial buffer holds only the warnings and failures that led up to the stall, and dropping it would hide the reason. The "did not finish" line makes the incompleteness explicit.

Cancellation is safe for auto-prune: every phase tolerates an interrupted handler, and the next sweep finishes what a cancelled one left.

### Where tasks start and drain

Starting at the command boundary is wrong: auto-prune would snapshot liveness before the current VM exists, then race `ensure-vm` creating it. The group therefore starts **after `prepareSandbox` returns**, when the session's VM is ready.

- `options.RunOptions` gains `StartMaintenance func(context.Context)`, set by `cmd` only, never user-facing (mirroring `Recreate` and `ServeHostPort`). `cmd` sets it to `group.Start`.
- `session.Run` and `session.Shell` call `opts.StartMaintenance(ctx)` immediately after `prepareSandbox` and `defer ses.Cleanup()`, before the `mode.SkipsVM()` early return. A failed prepare never starts maintenance, which is acceptable: that invocation made no VM to keep or sweep.
- `cmd` drains after `sessionRun`/`session.Shell` returns, on both the success and error paths, then returns the session's error unchanged.
- Preview modes (`mode.Previews()`) have no session: `cmd` starts and drains immediately before the preview render, preserving today's report-only ordering. `--dry-run-vm` prepares first, so it starts through the normal hook and drains on the early return. Both now bound the prune by `drainTimeout`; today they wait for the whole sweep. A sweep that outlives the bound is cancelled and reported, which changes preview/`--dry-run-vm` timing but not their no-deletion guarantee.

The prune task captures `autoPrune`, the resolved age, the dry-run flag, the current run's image keys, and a reporter wrapper that keeps today's `Out`→`Verbose` redirect.

### Concurrency with the attached session

Maintenance runs in-process against the same `msb.Get()` client the attach uses. This is already the operating mode: the keeper, the reaper, and the notify watcher call the same client concurrently with the attached session today. The runtime's operations are keyed by sandbox, so listing and destroying other keys does not invalidate the attached session's handle, and the current key is in `ToKeep` because the sweep snapshots liveness after `ensure-vm`.

Two phases need the existing guards to hold, and the plan should verify them rather than assume them:

- The native image-data prune is already disabled when the invocation retains keys (`allowsNativeImagePrune`), which a `run`/`shell` always does; the reference-based image prune skips images a kept sandbox holds and images used within the age.
- `PruneStorage` delegates to the runtime's age-bounded sweep; the attached VM's runtime memory is newer than the prune age. It is the one key-unaware phase.

If a real-VM run shows in-process interference, the fallback is approach B for the sweep rather than a lock: the session uses the client continuously, so a lock would either block the session or be held for the whole attach.

### Trace and spec

`lifecycle.Prune` is still recorded at registration time in `cmd`, keeping the trace order (`prune` before `resolve-identity`). Its work now runs after `ensure-vm` and concurrently with `attach`. `specs/vm/lifecycle.md` states this: the stage is reached at registration, its work is deferred, and the trace records the stage, not its completion. No trace test changes.

### The deferred runtime notice

- Export `runtimemigration.ShowNotice(ui termio.UI)` from the existing `showNotice`, with the gate the outside call needs: show when the `runtime_home` migration is completed or dismissed, and also when it is still pending or copying but there is nothing left to decide — no necessary volumes and no unclear private volumes, the same condition under which `Offer` reaches the notice today. It never shows while the migration decision is unmade.
- Remove the three `showNotice` calls from `Offer`. `Offer` no longer prints the notice; it still makes or returns the migration decision.
- `cmd` calls `ShowNotice(ui)` after draining, only when `group.Started()` is true and the mode is not a preview. `Started()` proves the run reached a prepared session, matching the cases where `Offer` used to show the notice, and excluding a failed prepare and the pending-migration abort.
- The notice stays a foreground step: its interactive path calls `ui.Acknowledge`, which waits for Enter, and must run when the terminal is free. It is not a task and gets no capture.
- Ordering after the session is: any session-owned post-attach prompts, then the maintenance drain, then the notice.

### Behavior changes to state in the changelog and docs

- Auto-prune runs behind the session and reports after exit; its summary is still verbose-gated as today.
- The legacy runtime notice appears after the session instead of before it.
- A run that fails during prepare no longer shows the runtime notice on that invocation; the next prepared session does.
- A preview or `--dry-run-vm` prune is bounded by `drainTimeout` instead of running to completion; an over-bound sweep is cancelled and reported, and still deletes nothing on a dry run.

## Left to the builder

- The exact `drainTimeout` (the design says 5s) and `cancelGrace` (2s), and whether they should be configurable; default to constant seams.
- The recorder's entry representation and whether to collapse consecutive same-level entries (not needed for correctness).
- Whether `Group` should take `termio.Reporter` or `termio.UI` (reporter is sufficient; the real printer satisfies both).
- The exact wording of the "failed"/"did not finish" lines.
- Whether to add a `maintenance` contract test for the registration-after-start panic and the reporter's method set.
- Which real-VM check proves in-process prune/attach concurrency (an `msb`-tagged run that attaches while the sweep runs), and what evidence would force the approach-B fallback.

## Testing

- **Group unit tests:** output is not replayed before `Drain`; replay follows registration order when tasks finish in the opposite order; `Warn`/`Verbose` map to the same real-UI methods so quiet and level gating hold; a failing task reports its error and does not affect the others; a panicking task is reported, not fatal; a task that finishes within the bound is replayed without a cancellation; a task that ignores cancellation is cancelled after the bound, reported as "did not finish", and `Drain` returns; a drain-cancelled `context.Canceled` is not reported as a failure; a task that returns a real error after cancellation is still reported; the caller's context cancellation does not abort a started task; `Drain` is idempotent; a second `Start` does not double-run.
- **Prune wiring (`cmd`) tests:** the `autoPrune` seam is not called before `sessionRun` returns and is called after it; the task receives the resolved age, dry-run flag, and current image keys; a prune failure is reported post-session and does not change the exit status.
- **Mode tests:** `--dry-run` still runs the prune report-only and deletes nothing, with output before the preview render; `--dry-run-vm` runs it after prepare and before returning.
- **Serve-only:** maintenance starts once the VM is ready and drains when the serve ends.
- **Notice tests:** `Offer` no longer prints the notice; `ShowNotice` prints once for completed/dismissed and not for pending; the run path shows it after the drain only when the session was prepared; non-interactive keeps the bounded one-line form and records nothing.

## Documentation

- `specs/vm/lifecycle.md`: the `prune` stage row and the trace paragraph.
- `specs/agents/` or a new `specs/vm/` note is not needed; the seam's contract lives in the package doc comments.
- `README.md`/`docs` if they describe startup auto-prune ordering.
- Changelog fragment under `changelog.d/`.
