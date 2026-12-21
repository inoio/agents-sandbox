# Go devtool spike for `scripts/`

Date: 2026-12-21

## Question

Can a stdlib-only Go helper replace selected shell scripts without changing their observable behavior,
breaking existing callers/tests, or adding unacceptable invocation cost — and does the result make the
shared mechanics reusable enough to justify porting the rest?

This is a spike, not a migration decision. Its output is evidence and a recommendation for how to
proceed with `changed-*` and `latest_release_branch`; it does not commit the repo to replacing the
remaining scripts.

## Scope

Implement a prototype `cmd/devtool` binary plus the shared packages it needs, and replace these
entry points with thin shims that exec it:

- `scripts/changed-files.sh`
- `scripts/changed-targets.sh`

Also implement `latest_release_branch()`'s logic in the shared release package and expose it through
the devtool CLI, tested against the same repository/ref scenarios as `backport-audit.sh` and
`open-backport-pr.sh`. Do not wire the backport scripts to it in this spike.

`scripts/changed-packages.sh` may ride on the same shared changed-files code if that requires no
extra abstraction; it is not an acceptance requirement.

## Out of scope

- Porting any other script, or deleting/modifying the duplicated shell helpers in the backport scripts.
- Replacing bash as the entry-point format. The existing script paths stay executable bash files so
  Makefile targets, workflows, documentation, and `RunScript` tests do not change.
- Changing any CLI flag, output format, exit status, error stream, default value, or environment
  variable of the covered commands.
- Shipping devtool with the `agents-sandbox` release binary or adding it to the launcher's production
  package closure.
- Adding third-party Go dependencies (stdlib only).

## Assumptions to test

1. **Go is universally available where these scripts run.** Contributors already require Go for
   `make test`/`make check`; CI jobs that invoke the scripts need Go installed. Verify the jobs and
   developer paths that call `changed-files.sh`/`changed-targets.sh` and record any missing
   `setup-go` step.
2. **Invocation cost is acceptable.** `go run` has compile/link overhead; an already-built binary is
   the fast path. Measure cold and warm invocation and the test-suite impact before choosing the
   wrapper strategy.
3. **Existing tests are a reliable parity oracle.** The `test/scripts` suites exercise the bash
   scripts through fake `git`/`gh`/`make` and cover documented edge cases. They must pass unchanged.
4. **Shared Go code reduces duplication without over-abstracting.** The changed-* commands should use
   one changed-files core and one target-selection core, with CLI parsing shared where it is genuinely
   identical.

## Proposed design

### Layout

```text
cmd/devtool/main.go                 # subcommand dispatch and exit codes
internal/devtool/cli/               # shared argument/help/error helpers, if the spike needs them
internal/devtool/git/               # git invocation and result/error contract
internal/devtool/changed/           # changed-file discovery and target-map selection
internal/devtool/release/           # release branch resolution and patch-id helpers
```

- `cmd/devtool` is a separate main package; nothing under `internal/devtool/` is imported by
  `cmd/agents-sandbox`.
- `internal/devtool/release` exposes release-branch resolution as a function with the CLI printing
  its `"<major> <minor> <git-ref> <branch-name>"` line (or empty/exit 1 when none), matching the
  current shell helper.
- `internal/devtool/changed` owns the git diff/merge-base/untracked rules and the path-to-target
  mapping, with the Makefile remaining the source of the full target list.
- Keep stdout data-only and diagnostics on stderr; preserve each command's existing exit codes,
  including `changed-files` exit 3 for an unresolvable branch base and `changed-targets`' fail-safe
  full target selection.

### Invocation and shims

Each replaced script remains a bash shim that:

1. resolves the repository root from `BASH_SOURCE[0]` without changing the caller's working
   directory semantics;
2. runs the devtool binary or `go run` with the caller's logical `PWD` preserved, so `--repo`
   defaults and relative paths behave exactly as today;
3. forwards arguments, environment, stdin/stdout/stderr, and exit status unchanged.

The spike compares two invocation mechanisms:

- **`go run`** through a thin shim — no build artifact to manage, but pays Go startup/build overhead
  per call.
- **A built/cached binary** — build via an explicit make target or an up-to-date cache wrapper, and
  allow tests to point at a prebuilt binary (for example via an internal environment override) so
  repeated test invocations do not compile each time.

Record actual cold/warm timings for both. Choose a mechanism only if it keeps `make check` and the
`test/scripts` package's runtime acceptable; if warm overhead is material, specify the cache/build
contract in the follow-up plan.

### Output contracts to preserve

- **`changed-files`**: `--repo`, `--base`, `--status`, `local|branch`; default repo is the caller's
  `PWD`, default base is `origin/main`; branch mode uses the merge base and exits 3 when unresolved;
  local mode handles an unborn HEAD as an empty diff; paths include untracked files; `--status`
  emits `M`/`D`/`??`-style tab-separated records; `git ls-files` failures propagate rather than being
  swallowed.
- **`changed-targets`**: same repository/mode/base contract; obtains the full target set from `make
  -s --no-print-directory -C <repo-root> print-check-targets`; preserves every current path rule
  (Go files, module files, docs, changelog fragments, CI/scripts/harness paths, unknown-path
  fail-safe, unborn local HEAD, unresolvable branch base); clears `MAKEFLAGS` and honors `MAKE` as
  today.
- **`latest_release_branch`**: scans local `release/*` and remote-tracking `origin/release/*` refs,
  ignores malformed/non-`major.minor` names, orders by numeric major then minor, resolves the
  highest version with the remote-tracking ref winning a version tie, and returns no line/exit 1
  when no release branch exists.

### Test-cache correctness

`test/scripts/TestTrackScriptInputs` currently registers only `*.sh`/`*.jq` files (and the Makefile)
as test inputs. A shim whose behavior lives in Go would let cached tests replay after a Go source
change. Extend the package's tracked inputs to include the devtool Go sources (or the built binary
where it is an input), and keep `RunScript`'s script-file read behavior intact. Verify with a
deliberate source edit that the cached test reruns.

## Spike tasks

- [x] Add `cmd/devtool` and the minimal internal packages for changed-file discovery, target
  selection, and release-branch resolver.
- [x] Replace `scripts/changed-files.sh` and `scripts/changed-targets.sh` with shims; keep them
  executable bash files and preserve caller-CWD behavior.
- [x] Add devtool unit tests for shared changed/release logic and CLI tests for flags, help,
  streams, and exit codes.
- [x] Verify every existing `test/scripts` case passes unchanged for `changed-files`,
  `changed-targets`, `backport-audit`, and `open-backport-pr` (the last two as potential consumers
  of the release helper; their scripts stay unchanged).
- [x] Add a parity test for `latest_release_branch` against the scenarios both backport scripts
  depend on (no release branch, multiple release lines, local vs remote tie, malformed names).
- [x] Implement and benchmark both invocation mechanisms; measure shell-script invocation overhead
  for the affected commands and the `test/scripts` package.
- [x] Confirm `make check` passes, including lint/fmt, the script checks on the remaining shims, and
  the devtool code under the normal Go gates.
- [x] Record results and a go/no-go recommendation in this document, then delete or fold the spike
  into the owning design/spec per the brain rules.

## Spike report (2026-12-21)

**Verdict: go for incremental migration, with one contract decision required before porting more
scripts.** The stdlib-only `cmd/devtool` prototype replaced `changed-files.sh` and
`changed-targets.sh`, added a reusable `release` package for `latest_release_branch`, and passed
the existing parity suite unchanged.

### Implemented

- `cmd/devtool` with `changed-files`, `changed-targets`, and `release-branch` subcommands.
- `internal/devtool/git` — git command and exit-status wrapper.
- `internal/devtool/changed` — changed-file diff rules, Makefile full-target read, and the shared
  path-to-target map (including shell-case `*`-matches-`/` semantics).
- `internal/devtool/release` — release-ref parsing, numeric ordering, remote/local tie resolution.
- `scripts/changed-files.sh` and `scripts/changed-targets.sh` are bash shims that build
  `.cache/devtool` (git-ignored) when devtool Go sources or `go.mod`/`go.sum` change, then `exec`
  it. They honor `DEVTOOL_BIN` for tests and `DEVTOOL_REPO_ROOT` for the Makefile root.
- `test/scripts` builds devtool once in `TestMain` for tests, tracks devtool Go sources in
  `TestTrackScriptInputs`, and `RunScript` tracks them for targeted tests that invoke a shim.

### Measurements (Linux, this VM)

- Cold shim invocation (empty `.cache`): ~1.4–2.7 s including `go build`; warm cached shim:
  ~0.04–0.10 s.
- `go run ./cmd/devtool` warm: ~0.32 s, and it cannot be used for execution because Go rewrites a
  non-zero program exit (including `changed-files` exit 3) to status 1.
- Focused existing parity suite (`changed-files`, `changed-targets`, `changed-packages`,
  `backport-audit`, `open-backport-pr`): ~5 s with the shared test binary.
- `make check`: all 11 targets passed in ~145 s (`test` 91 s, `lint` 35 s, `shellcheck` 19 s).

### Test-cache finding

Extending `TestTrackScriptInputs` alone was insufficient for `go test ./test/scripts -run
TestChangedFiles`: that targeted run does not execute `TestTrackScriptInputs`, so a Go source
change still replayed a cached result. `RunScript` now reads devtool Go sources whenever the
invoked script mentions `DEVTOOL_BIN`; a deliberate source edit was confirmed to rerun the targeted
test, and a repeat run was cached again.

### Hazards for the next slice

- **Standalone-script contract changed.** The old scripts were single files that could be copied
  into a fixture or run with only bash + git. The shims require either the checkout's `cmd/devtool`
  (plus Go) or `DEVTOOL_BIN`. `TestChangelogPresenceTarget` still passes because `TestMain` supplies
  `DEVTOOL_BIN`, but a human or test copying `changed-files.sh` alone outside the checkout would
  fail. Decide whether to keep single-file shims/allow a bootstrap or make tests copy the devtool
  sources.
- **Go prerequisite reaches CI.** Workflows/developers invoking a ported script need Go pinned by
  `.go-version`; audit workflows such as `backport-audit.yml` before wiring the helper into
  `backport-audit.sh` or `open-backport-pr.sh`.
- **Error streams are slightly quieter.** `git.Run` discards git stderr where the shell let git
  write it (except merge-base, which the shell already suppressed); status and stdout parity are
  preserved. Consider forwarding captured stderr before broader porting.
- **`latest_release_branch` is not wired into the backport scripts yet.** Its Go parity tests pass
  (highest numeric line, remote-wins tie/no branch/malformed skip); the duplicated shell functions
  remain intentionally untouched in this spike.
- **macOS was not measured.** The shims use bash 3.2-safe syntax and `find`/`cksum`/`sort` without
  GNU-only flags, and `make shell-portability` passes, but no macOS run was performed here.

### Supplying the binary to CI without committing it

Do not check `devtool` into the repo. Options, best first:

- **Build from source in the job (recommended).** Every CI job that runs `make test` or a Go test
  already installs the pinned toolchain through `actions/setup-go` with `go-version-file:
  .go-version`; `TestMain` and the shims build `cmd/devtool` from the checked-out revision. For a
  workflow that calls a ported script directly, add `setup-go` and either let the shim's cache build
  it or run `go build -o "$RUNNER_TEMP/devtool" ./cmd/devtool` in one step.
- **Build once per workflow and export `DEVTOOL_BIN`.** For multi-step or multi-command workflows,
  build in a setup step and write `DEVTOOL_BIN=$RUNNER_TEMP/devtool` to `$GITHUB_ENV`; every shim
  then `exec`s that binary. This avoids workspace-cache races and repeated builds without adding a
  binary to git. The pin remains the source revision plus `.go-version`.
- **Cache the built binary with `actions/cache` keyed by the devtool source hash and `go.sum`.**
  Useful only if cold builds become noticeable; measured cold cost is ~1.4–2.7s and warm cached
  invocation ~0.04–0.10s, so the key maintenance and cache-poisoning surface are not yet worth it.
- **Not recommended:** a committed binary (platform/arch matrix, review noise, supply-chain risk),
  a workflow-uploaded release artifact across jobs (stale/cross-revision risk and extra dependency
  graph), or `go run` (Go rewrites non-zero program exits to 1, breaking `changed-files` exit 3).

Current wiring needs no workflow change: CI calls the replaced scripts only through Make targets and
`test/scripts`, and the affected jobs install Go. Before wiring `latest_release_branch` into
`backport-audit.yml`/`open-backport-pr.sh`, add `setup-go` (and preferably a one-time build exporting
`DEVTOOL_BIN`) to `backport-audit.yml`, which currently has no Go setup step. A stripped build
(`-ldflags '-s -w'`) is 1.9 MiB instead of 3.0 MiB; worth adding to the build step if artifacts or
caches are ever stored, irrelevant for an ephemeral job build.

### Recommended next slice

Port `changed-packages.sh` onto the same changed-files package (free reuse), then evaluate the
`wait-for-*` cluster: its GitHub read/poll/deadline scaffolding is the largest remaining duplicated
cluster, but it needs the error-stream and invocation-contract decisions above first. Keep the
shim entry points; do not port the stateful lock/wrapper scripts until the standalone contract is
settled.

## Acceptance criteria

The spike succeeds only if all hold:

- All existing tests for the covered scripts pass without modifying their assertions or expected
  outputs.
- Shim invocation preserves caller CWD, args, environment, stdout/stderr separation, and exit status.
- The changed-* commands share one changed-file core and do not reimplement git rules per command;
  the release resolution is a reusable function, not embedded CLI-only logic.
- The invocation strategy is measured, not assumed: either `go run` is acceptable for normal calls
  and the test suite, or a concrete build/cache mechanism is demonstrated that does not require
  network access or a committed binary.
- No new module dependency, no launcher production dependency, and no behavior regression in the
  script contract.
- The test-cache input gap is fixed and demonstrated (a Go source change invalidates the cached
  `test/scripts` result).
- CI/human prerequisites are listed explicitly; any workflow needing Go has it pinned via the
  existing `.go-version` setup.

## Abandon / fallback triggers

Stop and report rather than forcing the approach if any of these occurs:

- Warm `go run` overhead makes the test package or normal `make` loops materially slower and no
  simple cached-binary strategy is available without fragile build races.
- Preserving the shell contract requires duplicating so much CLI/output handling in Go that the
  shared core is not simpler than a small `scripts/lib/` shell helper.
- A required caller environment cannot be given a Go toolchain without changing contributor/CI
  setup or breaking a documented no-build usage.
- Parity tests expose behavior that is purely shell/process semantics and would make the Go port
  riskier than the duplication it removes.

## Deliverables

- A working prototype branch with shims, Go packages, tests, and measured timings.
- A short spike report appended here (or folded into a follow-up spec/plan) answering the Question
  and listing the chosen invocation mechanism, migration hazards, and recommended next slice.
