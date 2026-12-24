---
description: 'TDD implementation plan for the #1382 PR-review devtool port: shared gh/poll/proc packages, in-process PR-review/CodeRabbit/checks/enqueue commands, and focused RunDevtool regression tests.'
read_if: 'Executing the #1382 devtool PR-review port; changing the PR-review/CodeRabbit/checks/enqueue devtool commands, shared gh/poll/proc helpers, or their test/scripts harnesses.'
---

# PR-review devtool port implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans (or subagent-driven-development) to implement task-by-task. Steps use checkbox (`- [ ]`) syntax.

**Goal:** Port the PR-review read/state shell cluster to flat `devtool` subcommands with in-process composition and shared `gh`/`poll`/`proc` helpers, covering documented brain procedures and Makefile test invocations.

**Architecture:** Shared leaves `internal/devtool/{proc,poll,gh}` and extended `git`; domain packages `prreview` (state, gate, record, resolve, wait-for-review, wait-for-greptile), `coderabbit` (allowance, request, sweep), `checks` (wait-for-checks), `enqueue` (merge-queue landing). `cmd/devtool` stays a thin option/help/exit-code layer. `test/scripts` keeps the Makefile-targeted `Test*` names driving `RunDevtool`, trimmed to documented behaviour.

**Tech Stack:** Go 1.27 stdlib; `syscall` process groups on Linux/macOS; existing `test/scripts` Go harness with re-exec fake `gh`.

**Spec:** `.operator-shared/plans/2026-12-24-devtool-pr-review-cluster.md`

## Global Constraints

- No ported command shells out to another ported command; `ci/classify-changes.sh` remains the only shell dependency and is located via `DEVTOOL_REPO_ROOT`.
- Go stdlib only; Linux and macOS.
- Preserve documented flags, exit statuses, machine-readable outputs (snapshot JSON/table, gate verdict lines), safety refusals, and git stderr/status propagation; undocumented shell diagnostics may differ.
- No script-path replacement env knobs (`PR_REVIEW_STATE_GATE`, `WAIT_FOR_REVIEW_GATE`, `WAIT_FOR_GREPTILE_RECORD`, `REQUEST_CODERABBIT_ALLOWANCE`, `REQUEST_CODERABBIT_REVIEW_ALLOWANCE`, `ENQUEUE_PR_REVIEW_GATE`).
- Use `make fmt`/`make lint`; tests use seams and no ambient `git`/`gh` in default unit tests.

## Review Focus

- Deadline cancellation kills a blocking `gh`/`git` child and its group; the command still reports its timeout verdict.
- Head mobility: state/gate/wait-for-checks/wait-for-review/enqueue refuse a verdict for a revision they did not bind to.
- Untrusted review sources: markers/human reviews require non-bot write+ permission and exclude the runner account; high-risk paths need a hosted review.
- Incomplete reads fail closed: truncated changed-file list, missing pagination cursor, failed page, unreachable base commit.
- Deleted shell/jq files leave no live reference or changed-target mapping; test targets still run and select on devtool source changes.

---

### Task 1: Shared `proc`, `gh`, and `poll`

**Files:**
- Create: `internal/devtool/proc/proc.go`, `proc_test.go`
- Create: `internal/devtool/gh/gh.go`, `types.go`, tests
- Create: `internal/devtool/poll/poll.go`, `poll_test.go`
- Modify: `internal/devtool/backport/*.go` to use `gh.Runner`

**Interfaces:**
- `proc.Run(ctx context.Context, argv []string, opts proc.Options) (proc.Output, error)`; `proc.Error{Stderr string; ExitCode int}`; `proc.Stderr(error) string`, `proc.ExitStatus(error) int`; `Options{Dir string; Env []string; Stdin []byte; Grace time.Duration}`. Child in its own process group; stdout/stderr to temp files; TERM→1s→KILL on ctx done/exit cleanup; error preserves stderr/status.
- `gh.Runner` interface `Run(ctx context.Context, args ...string) (string, error)` with `gh.Default() Runner` using `proc.Run` for `gh`; typed error helpers; JSON decode helpers; shared `PullRequest`, `Review`, `IssueComment`, `IssueEvent`, `ChangedFile`, `Label`, `User`, paginated REST/GraphQL helpers.
- `poll.Clock` (`Now() time.Time`), `poll.Sleeper` (`Sleep(ctx, d) error`), `poll.Real`, `poll.Deadline` (`Remaining`, `Expired`), `poll.Backoff` (`Next`, `Reset`).

- [ ] Write failing tests for process-group kill/exit cleanup, stderr propagation, gh JSON decode, deadline/backoff clamping.
- [ ] Implement and make `go test ./internal/devtool/{proc,gh,poll} ./internal/devtool/backport` pass; migrate backport's gh runner.
- [ ] Commit `add shared devtool proc, gh, and poll packages`.

### Task 2: PR-review parsing, state, record, resolve (stages 1–2)

**Files:**
- Create: `internal/devtool/prreview/{summary.go,types.go,state.go,record.go,resolve.go}` + `_test.go`
- Modify: `internal/devtool/git/git.go` (context run + last-commit-touching helper)
- Create: `cmd/devtool/{pr_review_state.go,pr_review_record.go,pr_review_resolve.go}`; modify `main.go`

**Interfaces:**
- CodeRabbit summary/review-body parser and check bucket per existing jq rules; state snapshot types with existing JSON keys; table renderer.
- `prreview.State(ctx, Options, GH, writers) int`, `prreview.Record(...) int`, `prreview.Resolve(...) int`; gate callback seam for state.
- `git.RunContext` and `git.RunInputContext`.

- [ ] Port CodeRabbit/review parsing tests and fail-first.
- [ ] Implement state JSON/table/pagination/discovery/GATE column; record marker/head/pending checks; resolve ownership/reply/pending submit/fixing commit.
- [ ] Wire CLI help/flags/exit codes.
- [ ] Replace `test/scripts/pr_review_{state,record,resolve}_test.go` with focused `RunDevtool` tests; remove scripts + `pr-review-state.jq`; update `changed.go`.
- [ ] Commit `port pr-review state, record, and resolve to devtool`.

### Task 3: CodeRabbit allowance and request (stage 3)

**Files:**
- Create: `internal/devtool/coderabbit/{allowance.go,request.go}` + tests
- Create: `cmd/devtool/{coderabbit_allowance.go,request_coderabbit.go}`; modify `main.go`

**Interfaces:**
- `coderabbit.Allowance(ctx, ...)` returns `{Free bool, Until time.Time, URL string, Line string}` / status; `coderabbit.Request(...)`.
- Request calls allowance in-process.

- [ ] Tests for trigger detection outside code, 2/hour window, 100-file limit, label vs comment.
- [ ] Implement and wire CLI; replace `test/scripts/{coderabbit_allowance,request_coderabbit}_test.go`; delete scripts.
- [ ] Commit `port CodeRabbit allowance and request to devtool`.

### Task 4: wait-for-checks (stage 4)

**Files:**
- Create: `internal/devtool/checks/checks.go` + tests
- Create: `cmd/devtool/wait_for_checks.go`

**Interfaces:**
- `checks.Wait(ctx, Options, GH, Clock, Sleeper, stdout, stderr) int` with required/advisory latest-check verdict, head binding, backoff, timeout.

- [ ] Tests for latest-per-name, required/advisory, head move, backoff/timeout.
- [ ] Implement, wire CLI, replace `test/scripts/wait_for_checks_test.go`, delete script.
- [ ] Commit `port wait-for-checks to devtool`.

### Task 5: review gate (stage 5)

**Files:**
- Create: `internal/devtool/prreview/gate.go`, `gate_test.go`, `gate_integration_test.go`
- Create: `cmd/devtool/pr_review_gate.go`
- Extend `internal/devtool/git` for merge-tree/attributes/config/top-level/diff/fetch-by-SHA.

**Interfaces:**
- `prreview.Gate(ctx, GateOptions, GH, Git, Classifier, stdout, stderr) int`; returns structured verdict lines; unresolved threads via shared GraphQL query; classifier via `DEVTOOL_REPO_ROOT/ci/classify-changes.sh`.

- [ ] Tests for clauses 2–4, marker/human permissions, freshness, merge drivers, high-risk, incomplete lists.
- [ ] Implement, wire CLI; `test/scripts/pr_review_gate_test.go` trimmed to `RunDevtool`; delete script.
- [ ] Commit `port pr-review-gate to devtool`.

### Task 6: wait-for-review (stage 6)

**Files:**
- Create: `internal/devtool/prreview/waitreview.go`, tests
- Create: `cmd/devtool/wait_for_review.go`; signal context in `main.go`

**Interfaces:**
- `prreview.WaitReview(ctx, Options, ...) int`; in-process `Gate` with output capture; deadline-bounded `gh`/`git` children; notices animation; exits 0–6.

- [ ] Tests for pass/fail/head-move/rate-limit/too-many-files/timeout/read-failed/signal teardown.
- [ ] Implement, wire CLI/signal exit, replace `test/scripts/wait_for_review_test.go`, delete script.
- [ ] Commit `port wait-for-review to devtool`.

### Task 7: wait-for-greptile and request-coderabbit-review (stage 7)

**Files:**
- Create: `internal/devtool/prreview/waitgreptile.go`, tests; `internal/devtool/coderabbit/sweep.go`, tests
- Create: `cmd/devtool/{wait_for_greptile.go,request_coderabbit_review.go}`
- Delete `scripts/coderabbit-summary.jq` after all users ported.

**Interfaces:**
- `prreview.WaitGreptile(...)` calls `prreview.Record` in-process; `coderabbit.RequestReview(...)` calls `Allowance` in-process and classifier via `DEVTOOL_REPO_ROOT`.

- [ ] Tests for summary matching/score/body/record, sweep filters/order/list/dry-run/allowance wait.
- [ ] Implement, wire CLI, replace both `test/scripts` harnesses, delete scripts + jq.
- [ ] Commit `port Greptile waiter and CodeRabbit sweep to devtool`.

### Task 8: enqueue-pr (stage 8)

**Files:**
- Create: `internal/devtool/enqueue/enqueue.go`, tests
- Create: `cmd/devtool/enqueue_pr.go`

**Interfaces:**
- `enqueue.Run(ctx, Options, GH, Gate, Clock, Sleeper, stdout, stderr) int`; single PR, `--stack`, `--native-stack`, `--force`; calls gate in-process.

- [ ] Tests for preflights, check watch/settle, enqueue, admission/drop, stacks, `--force`, marker carry.
- [ ] Implement, wire CLI, replace `test/scripts/enqueue_pr_test.go`, delete script.
- [ ] Commit `port enqueue-pr to devtool`.

### Task 9: Docs, mappings, changelog, cleanup

**Files:**
- Modify `AGENTS.md`, `CONTRIBUTING.md`, `.agents/skills/{handle-pr-feedback,maintain,release}/SKILL.md`, brain guides/specs/indexes/catalog, `internal/devtool/changed/changed.go`, `Makefile` comments/targets as needed, `test/scripts/main_test.go`/`helpers_test.go` (remove deleted fakes), `cmd/devtool/main.go` help.
- Delete plan files after folding durable clauses; add `changelog.d/<PR>.changed.md`.

- [ ] Update command references to `./scripts/devtool.sh <subcommand>`, remove retired override env docs.
- [ ] Fold durable contracts into owning specs; remove plan catalog entries and plan files.
- [ ] Run `make fmt`, `make lint`, focused `make *-test`, `make check`; commit.
