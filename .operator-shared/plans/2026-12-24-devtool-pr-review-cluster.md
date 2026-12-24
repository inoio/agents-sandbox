---
description: 'Design for porting the PR-review read/state shell cluster (`pr-review-state.sh` through `enqueue-pr.sh`) to `cmd/devtool` / `internal/devtool`, including shared `gh`/`poll`/`proc` packages, in-process composition, parity tests, and shell/jq removal.'
read_if: 'Planning or implementing the #1382 devtool port; changing the PR-review/CodeRabbit/enqueue devtool commands, shared `gh`/`poll`/`proc` helpers, or `test/scripts` parity harnesses for those tools.'
---

# Port the PR-review read/state cluster to devtool

Date: 2026-12-24
Issue: #1382 (part of #1380)

## Intent

Replace the eleven PR-review, CodeRabbit, wait, and merge-queue shell scripts (and their jq programs)
with flat `devtool` subcommands while supporting the behaviour the brain-documented procedures and
the Makefile test targets rely on. Byte-for-byte shell parity is not required: documented flags,
exit statuses, machine-readable outputs (snapshot JSON/table, gate verdict lines), and safety
refusals stay; undocumented diagnostics and shell-only edge cases may change. The port removes
shell/jq plumbing, makes the composed commands call each other in-process, shares one `gh` invocation
layer, and gives bounded reads and process-group teardown a single implementation.

## Goals

- Flat kebab-case subcommands for every script in the cluster:
  `pr-review-state`, `pr-review-record`, `pr-review-resolve`, `coderabbit-allowance`,
  `request-coderabbit`, `wait-for-checks`, `pr-review-gate`, `wait-for-review`,
  `wait-for-greptile`, `request-coderabbit-review`, `enqueue-pr`.
- Shared packages: `internal/devtool/gh` (command runner, JSON/pagination decoding, head/repo/review
  types), `internal/devtool/poll` (clock, sleep, deadline, backoff seams), `internal/devtool/proc`
  (bounded child execution with process-group teardown), plus the needed `internal/devtool/git`
  extensions.
- In-process composition: no ported command runs another ported script or its own subcommand as a
  child. `pr-review-state` and `enqueue-pr` evaluate the gate directly; `wait-for-review` calls the
  gate; `wait-for-greptile` calls record; `request-coderabbit` and `request-coderabbit-review` call
  allowance. `pr-review-gate` asks the shared review query for the unresolved-thread count instead of
  invoking `pr-review-state`.
- Preserve the documented flags and exit statuses, the snapshot JSON shape and table format, gate
  verdict lines, process-tree deadline/signal behavior, and git stderr/status propagation, plus the
  `make *-test` targets' `go test ./test/scripts -run ...` entry points.
- Keep the `test/scripts` harnesses as regression coverage via `RunDevtool`, focused on the
  documented procedures; rewrite shell-specific fixtures, move orchestration-only cases to package
  seams, and drop assertions that only pin shell implementation details.
- Delete the eleven `scripts/*.sh` files, `pr-review-state.jq`, and `coderabbit-summary.jq` only after
  their parity tests pass on the Go command.

## Non-goals

- Changing review-gate clauses, accepted review sources, CodeRabbit/Greptile parsing rules, allowance
  limits, check buckets, merge-queue sequencing, stack handling, or message/exit-code contracts.
- Replacing `gh` with direct HTTP, adding GitHub App auth, or adding new user-facing flags/env knobs.
- Porting `ci/classify-changes.sh` (still the single classifier CI, changelog, gate, and
  `request-coderabbit-review` call); mixing other deferred scripts from #1383/#1384 into this slice.
- Keeping the old script-path test overrides (`PR_REVIEW_STATE_GATE`, `WAIT_FOR_REVIEW_GATE`,
  `WAIT_FOR_GREPTILE_RECORD`, `REQUEST_CODERABBIT_ALLOWANCE`,
  `REQUEST_CODERABBIT_REVIEW_ALLOWANCE`, `ENQUEUE_PR_REVIEW_GATE`).

## Approaches considered

1. **Domain packages on shared primitives (chosen).** `prreview` owns the PR-review domain (snapshot,
   gate, record, resolve, wait-for-review, wait-for-greptile, CodeRabbit body/summary parsing and
   review classification); `coderabbit` owns allowance and the two request commands (importing
   `prreview` for summary parsing); `checks` owns `wait-for-checks`; `enqueue` owns `enqueue-pr` and
   imports `prreview` for the gate. `gh`, `poll`, `proc` are shared leaves. One package per workflow
   family matches `backport`/`changed` and keeps the shared review model in one place.
2. One package per command (`reviewstate`, `reviewgate`, `reviewrecord`, …). Maximum isolation, but
   shared parsing/types need a leaf package anyway and most helpers have one caller; the split adds
   boilerplate without a boundary the code needs.
3. One `prreview` package for everything including CodeRabbit scheduling and merge-queue orchestration.
   Fewer packages, but a grab bag mixing review policy, hourly allowance, and queue landing;
   `coderabbit` must depend on shared summary parsing either way.

For composition, the alternatives were keeping script-path env overrides (leaves the mixed
Go↔shell calls the issue forbids and prevents context propagation), or adding hidden devtool
test modes (test-only production surface). Direct in-process calls with context propagation win.

## Package boundaries and interfaces

### `internal/devtool/proc`

- `Run(ctx, argv, Options)` executes a child in its own process group, captures stdout/stderr to
  temporary files (so an escaped descendant holding a stream cannot block the parent), returns the
  decoded output and a typed command error with stderr and exit status.
- Context cancellation, deadline expiry, or signal cancellation sends `SIGTERM` to the child's group,
  waits a one-second grace, escalates to `SIGKILL`, and reaps; normal child exit also cleans up any
  remaining group members. The grace and clock are injectable for tests.
- Commands that call `gh` or `git` under a deadline pass the context through; `cmd/devtool` installs
  `SIGTERM`/`SIGINT` handling that cancels the root context, lets the command tear down its children,
  and exits `143`/`130` without printing shell-style "Terminated" diagnostics.

### `internal/devtool/poll`

- Injectable clock and sleeper (`Now`, `Sleep(ctx, d)`) with cancellable production implementations;
  `Deadline` (remaining time with the one-second child floor), `Backoff` (double, cap, reset), and
  clamped sleep helpers.
- Commands keep their own policy: `wait-for-checks` interval/backoff/timeout, `wait-for-review`
  single deadline with per-child budgets, `wait-for-greptile` deadline between reads, `enqueue-pr`
  and scheduler intervals.

### `internal/devtool/gh`

- Promote the runner local to `backport` into `gh`: context-aware `gh` invocation through `proc`,
  typed `CommandError` (stderr + exit status), and JSON decoding into shared types. `backport` uses
  this runner too, removing its duplicate.
- Shared types: pull-request view/head/base/decision/merge state, review, issue comment, issue event,
  label, changed file, authenticated account, repository owner/name. Paginated REST (`--paginate
  --slurp` and raw concatenated pages) and GraphQL helpers flatten pages and preserve each caller's
  existing field selections and query text where fakes or API behavior depend on them.
- GraphQL queries and domain parsing stay with their owning command package; `gh` owns transport,
  decoding, and shared record shapes. No jq dependency.

### `internal/devtool/git`

Extend with the context-aware operations the gate and resolve need, keeping existing helpers:

- commit existence, fetch-by-SHA, `merge-tree --write-tree` with `merge.renormalize=false` and
  status distinction (clean/conflict/error), checkout top-level, raw name-only diff from the root,
  `check-attr merge` with stdin, `config --get` with exit 1 as "unset", and the last-commit-touching
  lookup for `pr-review-resolve`. Failures keep `*git.CommandError` and propagate stderr/status;
  the gate maps them to its documented failure clauses.

### `internal/devtool/prreview`

Split by unit inside one package: CodeRabbit summary/review-body parsing and check buckets,
review-source/marker classification, state snapshot/tables, gate clauses, record, resolve,
wait-for-review, wait-for-greptile.

- **CodeRabbit parsing** ports `coderabbit-summary.jq` and the state/gate/notice parsers exactly:
  unquoted-line/fence rules, summarize/rate-limit/skip markers, risk-block reviewed coverage commit,
  review-body candidate precedence (at-head review, at-head summary, older review, older summary),
  prompt block/findings, summary findings, failed pre-merge checks, `Too many files!` notice.
- **State** keeps the snapshot JSON schema, pagination limits/errors (1000-page caps, missing
  cursors, incomplete changed lists), discovery rules (`--mine`, `--search`, 1000 limit, sort/dedupe),
  `--attention` filtering and footer, and temp-dir/snapshot-path contract. Its GATE column calls the
  gate evaluator in-process and keeps the bounded row re-read when `fail(review-read-failed)` names a
  head that moved.
- **Gate** keeps all clauses, messages, permission caching, merge-tree content comparison, merge-driver
  refusal, and host-risk path rule. Unresolved threads come from the shared GraphQL query rather than
  the snapshot script; `ci/classify-changes.sh` stays the classifier, located under
  `DEVTOOL_REPO_ROOT` (exported by `scripts/devtool.sh`; missing root is a read failure naming it).
- **Record/resolve** keep marker formatting, head/SHA and pending-review refusals, thread ownership
  checks, reply/pending-review submission ordering, and fixing-commit output.
- **Wait-for-review** runs the gate in-process under the remaining deadline; gate output is captured
  and replayed, gate exit codes map to `0/1/2/5`, and notices/head-move/timeout logic is unchanged.
  Child `gh`/`git` processes are bounded and group-killed through `proc`.
- **Wait-for-greptile** keeps its comment filter/score/body formatting and calls record in-process
  for `--record`.

### `internal/devtool/coderabbit`

Allowance calculation (paginated newest-first issue comments/events, cutoff window, code-block
stripping, trigger detection), `request-coderabbit` preflights, and the `request-coderabbit-review`
sweep (candidate filters, CodeRabbit-reviewed summary/review/check/activity/trivial filters, ordering,
`--list`, `--dry-run`, allowance wait loop). The sweep calls the classifier under
`DEVTOOL_REPO_ROOT`.

### `internal/devtool/checks` and `internal/devtool/enqueue`

- `checks` owns `wait-for-checks`: check payload validation, latest-per-name selection (empty
  `startedAt` newest), required/advisory verdict, head binding and re-read, backoff/timeout.
- `enqueue` owns `enqueue-pr`: single PR, manual stack, native stack, `--force`, conflict/
  changes-requested/review-gate preflights, check watch/settle, async merge request, backport-marker
  carry, and admission/drop polling. It calls the gate in-process.

### `cmd/devtool`

Add a thin wrapper per command (option/env parsing, help text, writers, exit status) dispatched from
`main.go`; keep help text documenting each command's contract and `DEVTOOL_REPO_ROOT` where needed.
Usage errors exit 2; help exits 0; git/gh failures propagate stderr and status where the shell did,
while documented domain exit codes stay exact.

## Seams, tests, and migration

- Package logic takes explicit seams where it matters (gh runner, git context runner, clock/sleeper,
  classifier invocation, gate/record/allowance callables for same-package orchestration tests).
  Production wires the real implementations; no environment variable points at a replacement script.
- Add unit tests in `internal/devtool/{proc,poll,gh,git,prreview,coderabbit,checks,enqueue}` for
  parsing/classification, verdicts, pagination, errors, deadlines/backoff, process-group teardown,
  and CLI wrappers. Default tests use seams; real-git/path/integration cases live under the
  `integration` tag.
- Keep the `test/scripts` harnesses for this cluster and switch them to `RunDevtool`, trimmed to
  the behaviour the brain-documented procedures exercise. Adapt fixtures: drive composed commands
  through real in-process dependencies with the existing fake `gh`/git fixtures; remove script-path
  override knobs and fake scripts; move orchestration-only cases (stub gate verdicts/record
  outcomes/allowance statuses) to package unit tests while retaining a black-box case for each
  documented outcome; drop shell-only shims (`jq is required`, `wc`/`mktemp` shims) and keep core
  deadline/process-teardown cases by making fake `gh` children block/tick. Delay/backoff assertions
  move to unit tests with the fake clock; black-box polling cases use short real intervals.
  `RunDevtool` and harness envs pass `DEVTOOL_REPO_ROOT` for classifier-using commands, matching
  `scripts/devtool.sh`.
- Update `internal/devtool/changed/changed.go`: delete the shell/jq path entries when their files are
  removed, keep the test-file→target mappings, and make devtool source changes select these harness
  targets too.
- Do the port in the issue's dependency order (state; record/resolve; allowance/request; checks;
  gate; wait-for-review; greptile/sweep; enqueue), removing each script/jq file only after its
  parity tests pass. Keep `test/scripts` green at every stage.

## Docs and brain

Update all command references from `scripts/<tool>.sh` to `./scripts/devtool.sh <subcommand>` in
`AGENTS.md`, `CONTRIBUTING.md`, `.agents/skills/{handle-pr-feedback,maintain,release}/SKILL.md`,
and the shared guides/specs that name them (`ai-code-review`, `github-workflow`, `dev-environment`,
`review-gate`, `ci-pipeline`, `quality-gates`, `shell-script-harnesses`, `release-branching`,
`coderabbit-oss-plan-limits`, the catalog read-ifs, and the cmd/tooling indexes), and remove the
retired test-override env references. The `review-gate` spec keeps the gate's contract; fold any
durable port details into the owning specs and delete this plan when the work lands. Add a changelog
fragment once the PR number is known.

## Constraints

- No ported command shells out to another ported script or to itself; `ci/classify-changes.sh` is
  the only retained shell dependency and stays the single classifier definition.
- No behavior change in documented outputs, exit codes, Poll cadence, parse rules, or safety
  refusals; undocumented shell diagnostics need not match verbatim.
- No new third-party dependencies; Go stdlib only.
- Linux and macOS (`syscall` process groups and signals are common to both).
- Shell/jq files are deleted only after parity passes; git failures propagate stderr and status.
