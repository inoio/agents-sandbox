---
description: TDD plan for the msb slot pool - a per-grant memory gate that replaces the one-shot parallel count while keeping the environment's value as an upper bound.
read_if: Executing or resuming the msb slot-pool work; changing `driver.HarnessConcurrency`/`HarnessConcurrencyFor`, `test/msb/driver/slotpool.go`, the smoke/journeys slot wiring, or the `AGENTS_SANDBOX_MSB_PARALLEL` contract.
---

# msb slot pool Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans (or subagent-driven-development) to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax.

**Goal:** Replace the one-shot parallel-harness count with a pool that admits each subtest only when the host's free memory can still hold another smoke VM's working set, while the environment's `AGENTS_SANDBOX_MSB_PARALLEL` (or the CPU/load bound) stays the upper limit.

**Architecture:** The existing `HarnessConcurrency()` keeps its meaning as the cap — it is the measured sweet spot, not a safety limit — and a new `driver.SlotPool` gates each acquisition against live memory. A grant is refused immediately when no slot is held, no recent release's memory is still coming back, and one cannot fit (the box is genuinely too small), and waits for a release — or for a released VM's memory to be reclaimed — when other harnesses are running. Both the startup smoke and the journeys suite take slots from the pool instead of a fixed-size channel.

**Tech Stack:** Go, `internal/sysinfo` for `MemAvailable`, `testing` with a fake memory source.

**Spec:** this plan's Design section. The durable clause lands in `.operator-shared/specs/testing/harness-smoke-tests.md` ("the per-harness subtests run in parallel, bounded by ...").

## Design

- **Two limits, different jobs.** The cap (`HarnessConcurrency()`: the explicit override, else the CPU/load and start-memory heuristic) says *how many would be useful*; the gate says *how many are safe right now*. On a quiet host the cap wins and the run is unchanged. When memory tightens (another process, a VM that grew past its assumed working set), the gate grants fewer instead of starting a VM into an OOM.
- **Grant rule.** Admit when `granted < cap` and `availableMiB - HarnessHostReserveMiB >= SmokeWorkingSetMiB * (granted+1)`, reserving a working set for every held slot as well as the candidate: the sample already counts each running VM's current use, but a held VM may still grow toward its working set, so a host whose VMs sit well below their peak admits one fewer than current use alone would allow — the safe direction. `availableMiB` is re-read at every grant; `SmokeWorkingSetMiB` (1536) and `HarnessHostReserveMiB` (2048) stay the existing constants, so the arithmetic matches today's heuristic. A host that reports no available figure (macOS) falls back to total memory, as `harnessMemoryMiB` already does, and cannot see memory pressure there.
- **Refusal is named, not an OOM.** If nothing is granted, no reclaim window remains, and one slot cannot fit, `Acquire` fails at once with `ErrMemoryGate` and the observed numbers. If slots are granted, or a recent release's VM memory is still on its way back, it waits — re-sampling memory during the reclaim window — and re-checks, bounded by a wait budget (30 min, injectable for tests) so a wedged harness cannot hang the pool forever.
- **No new knob.** `AGENTS_SANDBOX_MSB_PARALLEL` becomes "at most this many", and the docs say so. CI's 2 and the dev VM's 4 are unchanged; a smaller/loaded VM simply gets fewer grants without a second variable.
- **Scope.** `test/msb/startup` and `test/msb/journeys` both acquire from the same `*SlotPool` type, each suite constructing its own pool. `internal/sandbox/msb` starts its own single VM and does not use the pool.

## Global Constraints

- `SmokeWorkingSetMiB`, `HarnessHostReserveMiB`, `HarnessConcurrencyFor`, and the override env keep their names and meanings; the gate is additive.
- The pool must be race-free (`go test -race`) and must not leak a slot on a panic or an error path: `Acquire` returns a `release` the caller defers.
- No VM is started by a unit test; the fake memory source is a function value.
- A default-suite test may not call `time.Sleep` without a `//testenv:allow` reason; prefer channels over sleeps in the pool tests.
- `make check` stays green; the `msb` suites remain manual acceptance.

## Review Focus

- **Cap still wins on a quiet host:** with plenty of memory, a run must grant exactly `cap` (the measured P4 stays P4), not "as many as fit".
- **Downward revision:** a VM that allocates more than its working set must make later grants wait, not oversubscribe.
- **Immediate refusal vs wait:** refusal only when nothing is held; a held pool must never return the error while a release could grant.
- **Release under panic:** a failing subtest that `defer`s its release frees the slot; a process killed mid-run relies on the OS, not the pool.
- **Both suites:** the journeys path (`runHarnessCell`) takes a pool, so a serial journey still occupies exactly one slot and a parallel one holds it for the cell's life.

---

### Task 1: SlotPool

**Files:**
- Create: `test/msb/driver/slotpool.go`
- Test: `test/msb/driver/slotpool_test.go`

**Interfaces:**
- Consumes: `SmokeWorkingSetMiB`, `HarnessHostReserveMiB`, `harnessMemoryMiB`, `sysinfo`.
- Produces: `NewSlotPool(cap int) *SlotPool`; `(*SlotPool).Acquire() (release func(), err error)`; `ErrMemoryGate`.

- [x] **Step 1: Write the failing tests**

In `slotpool_test.go` (`package driver`), with an unexported constructor taking the memory source, wait budget, and logger:

- grants `cap` slots while memory has headroom, and the `(cap+1)`th blocks until a release;
- with `cap=4`, `SmokeWorkingSetMiB=1536`, `HarnessHostReserveMiB=2048`, and 9 GiB free, grants 4; with 5 GiB free, grants 2;
- with 3 GiB free (nothing held) `Acquire` returns `ErrMemoryGate` immediately, and the message names the needed and available MiB;
- a grant made while another slot is held waits and then succeeds after the release;
- with `cap=1`, a second `Acquire` with a 20 ms wait budget returns `ErrMemoryGate` after the budget;
- release is idempotent (calling it twice does not free a second slot);
- N goroutines under a constant fake memory never hold more than `cap` concurrently (assert with an atomic counter and a barrier, no sleeps).

Run `go test ./test/msb/driver/ -run TestSlotPool -count=1` — expect FAIL (type missing).

- [x] **Step 2: Implement the pool**

```go
type SlotPool struct {
    cap    int
    memory func() int // effective host memory, MiB
    wait   time.Duration
    logf   func(format string, args ...any)

    mu      sync.Mutex
    granted int
    notify  chan struct{}
}

func NewSlotPool(cap int) *SlotPool // wires sysinfo and logf=t.Logf-compatible printer
func (p *SlotPool) Acquire() (func(), error)
```

`Acquire` loops under the mutex: grant when `granted < cap` and the memory test holds (increment, log `memory gate: slot %d/%d (available %d MiB)`); return `ErrMemoryGate` when `granted == 0`, no reclaim window remains, and one cannot fit; otherwise wait on the notification channel, a reclaim-window poll, or a single wait-budget timer. `release` decrements once (`sync.Once`) and closes+replaces `notify`. Default wait `30 * time.Minute`; unexported constructor overrides it.

Run `go test ./test/msb/driver/ -run TestSlotPool -race -count=1` — expect PASS.

- [x] **Step 3: Commit**

```bash
git add test/msb/driver/slotpool.go test/msb/driver/slotpool_test.go
git commit -m "feat(msb): gate each harness slot on live host memory"
```

### Task 2: Wire both suites

**Files:**
- Modify: `test/msb/startup/smoke_msb_test.go`
- Modify: `test/msb/journeys/runner.go`, `test/msb/journeys/journeys_msb_test.go`
- Test: `test/msb/journeys/runner_test.go`

**Interfaces:**
- Consumes: `driver.NewSlotPool`, `(*SlotPool).Acquire`.
- Produces: `runHarnessCell(journey Journey, parallel func(), slots *driver.SlotPool, run func())`.

- [x] **Step 1: Update the journeys runner test first**

`runner_test.go` builds a `*driver.SlotPool` (cap 1) instead of `chan struct{}`, asserts the same serial/parallel behaviour, and adds a case where the cell's release happens after `run` returns (the pool reports zero held slots). Run `go test ./test/msb/journeys/ -count=1` — expect FAIL to compile.

- [x] **Step 2: Replace the channels**

In `smoke_msb_test.go` and `journeys_msb_test.go`, construct `slots := driver.NewSlotPool(driver.HarnessConcurrency())` and replace `slots <- struct{}{}` / `<-slots` with:

```go
release, err := slots.Acquire()
if err != nil {
    t.Fatalf("acquire harness slot: %v", err)
}
t.Cleanup(release)
```

Keep the existing `t.Logf` of the cap. In `runner.go`, the acquire moves inside `runHarnessCell`: the release is registered with `tb.Cleanup` before the cell body runs, so the cell holds its slot through its own cleanups (cleanups run last-in-first-out) and serial journeys still run one cell at a time.

Run `go test ./test/msb/journeys/ ./test/msb/driver/ -count=1` and `go vet -tags msb ./test/msb/...` — expect PASS.

- [x] **Step 3: Commit**

```bash
git add test/msb/startup/smoke_msb_test.go test/msb/journeys/runner.go test/msb/journeys/journeys_msb_test.go test/msb/journeys/runner_test.go
git commit -m "refactor(msb): take harness slots from the memory-gated pool"
```

### Task 3: Docs and changelog

**Files:**
- Modify: `.operator-shared/specs/testing/harness-smoke-tests.md`
- Modify: `.operator-shared/guides/dev-environment.md` (the `AGENTS_SANDBOX_MSB_PARALLEL` sentence)
- Create: `changelog.d/<number>.changed.md`

- [x] **Step 1: State the contract**

In the spec's concurrency bullet, say the parallel count is an upper bound and that each subtest acquires a slot that re-checks `MemAvailable` against `SmokeWorkingSetMiB`, refusing with a named memory-gate error only when nothing is held. In the dev-environment guide, call the env value a cap. Changelog: "The msb suites admit each harness only when free memory still fits its working set; `AGENTS_SANDBOX_MSB_PARALLEL` is now the upper bound."

- [x] **Step 2: Verify**

Run `make docs-linkcheck brain-check` — expect PASS.

- [x] **Step 3: Commit**

```bash
git add .operator-shared/specs/testing/harness-smoke-tests.md .operator-shared/guides/dev-environment.md changelog.d
git commit -m "docs(msb): describe the memory-gated slot pool"
```

### Task 4: Whole-change verification

- [x] **Step 1: Fast gates**

`go test -race ./test/msb/driver/ ./test/msb/journeys/ -count=1`, `make shellcheck`, `make check-branch-changes`. Expect PASS.

- [x] **Step 2: Full gate**

`make check`. Expect PASS.

- [x] **Step 3: One real warm run (manual, optional in this task)**

`make test-msb-startup` on the warm root with the env preset. The log must show the cap (`running up to N smoke subtests in parallel`) and a per-grant line; the run must stay green. Do not run it while another msb target holds the lock.
