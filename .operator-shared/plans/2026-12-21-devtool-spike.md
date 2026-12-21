# Go devtool spike for `scripts/`

Date: 2026-12-21

## Question

Can a stdlib-only Go helper replace selected shell scripts without changing their observable behavior,
breaking callers/tests, or adding unacceptable invocation cost — and is the result reusable enough to
justify porting more duplicated shell logic?

This is a spike, not a decision to replace all remaining scripts. Its output is evidence and a
recommendation for `changed-*` and `latest_release_branch`.

## Scope

Implement `cmd/devtool` as the single entry point and move these tools onto it:

- `devtool changed-files` (replaces `scripts/changed-files.sh`)
- `devtool changed-packages` (replaces `scripts/changed-packages.sh`)
- `devtool changed-targets` (replaces `scripts/changed-targets.sh`)

Also implement `latest_release_branch()`'s logic in the shared release package and expose it through
`devtool release-branch`, tested against the same repository/ref scenarios as `backport-audit.sh` and
`open-backport-pr.sh`. Do not wire the backport scripts to it in this spike.

The Makefile owns building `.cache/devtool`; tests build it once and invoke it directly. The old
`scripts/changed-*.sh` paths are intentionally removed — `devtool` is the entry point, not a shim
compatibility layer.

## Out of scope

- Porting any other script, or deleting/modifying the duplicated shell helpers in the backport scripts.
- Keeping the old script paths callable.
- Changing any CLI flag, output format, exit status, error stream, default value, or environment
  variable of the covered commands.
- Shipping devtool with the `agents-sandbox` release binary or adding it to the launcher's production
  package closure.
- Adding third-party Go dependencies (stdlib only).

## Assumptions to test

1. **Go is available where devtool runs.** Contributors already need Go for `make test`/`make check`;
   CI jobs invoking the covered tools need Go pinned by `.go-version` (or the Makefile build target).
2. **Invocation cost is acceptable.** `go run` has compile/link overhead and rewrites exit statuses; an
   already-built binary is the fast path. Measure the Makefile build and direct invocation cost.
3. **Existing tests are a reliable parity oracle.** The `test/scripts` suites exercise the tools through
   fake `git`/`gh`/`make` and cover documented edge cases. Their assertions must pass against devtool.
4. **Shared Go code reduces duplication without over-abstracting.** The changed-* commands should share
   one changed-file core and one target-selection core, with CLI parsing shared where genuinely
   identical.

## Design

### Layout

```text
cmd/devtool/main.go                 # subcommand dispatch and exit codes
internal/devtool/git/               # git invocation and exit-status contract
internal/devtool/changed/           # changed-file discovery, packages, target-map selection
internal/devtool/release/           # release branch resolution
```

- `cmd/devtool` is a separate main package; nothing under `internal/devtool/` is imported by
  `cmd/agents-sandbox`.
- `internal/devtool/release` exposes `LatestBranch(repo) (Branch, bool, error)`; the CLI prints its
  `"<major> <minor> <git-ref> <branch-name>"` line (exit 1 when none), matching the shell helper.
- `internal/devtool/changed` owns the git diff/merge-base/untracked rules, package-directory
  projection, and path-to-target mapping, with the Makefile remaining the source of the full target
  list.
- Keep stdout data-only and diagnostics on stderr; preserve each command's existing exit codes,
  including `changed-files` exit 3 for an unresolvable branch base and `changed-targets`' fail-safe
  full target selection.

### Invocation decision

Three mechanisms were considered:

- **`go run`** — rejected: Go rewrites non-zero program exits (including `changed-files` exit 3) to
  status 1, and pays compile overhead on every call.
- **Per-script bash shims** — prototyped and rejected as the permanent contract: they duplicated
  build/cache logic and kept a misleading standalone-script surface. `devtool` is the entry point.
- **Make-owned build + direct binary (chosen)** — the Makefile defines `REPO_ROOT`, `DEVTOOL`
  (overridable from the environment; default `.cache/devtool`, git-ignored), and a file target with
  the devtool Go sources, `go.mod`, and `go.sum` as prerequisites. `make devtool` refreshes it; the
  fast-loop and lint targets depend on `devtool` and invoke `$(DEVTOOL) <subcommand>`. Tests build
  devtool once in `TestMain` and use `RunDevtool`; `DEVTOOL` in the test environment lets Makefile
  fixtures use that same binary.

The binary location is git-ignored; no binary is committed or shipped in the release.

### Output contracts preserved

- **`changed-files`**: `--repo`, `--base`, `--status`, `local|branch`; default repo is the caller's
  working directory, default base is `origin/main`; branch mode uses the merge base and exits 3 when
  unresolved; local mode handles an unborn HEAD as an empty diff; paths include untracked files;
  `--status` emits `M`/`D`/`??`-style tab-separated records; `git ls-files` failures propagate rather
  than being swallowed.
- **`changed-packages`**: same repository/mode/base contract; module inputs (`go.mod`, `go.sum`,
  `.golangci.yml`) and unresolvable branch bases print `./...`; skips gone directories, directories
  with no remaining `*.go`, and nested modules; output sorted and unique.
- **`changed-targets`**: same repository/mode/base contract; obtains the full target set from `make
  -s --no-print-directory -C <repo-root> print-check-targets`; preserves every current path rule
  (Go files, module files, docs, changelog fragments, CI/scripts/harness paths, unknown-path
  fail-safe, unborn local HEAD, unresolvable branch base); clears `MAKEFLAGS` and honors `MAKE` as
  today. The full target set comes from the Makefile at the repository work tree root: `DEVTOOL_REPO_ROOT`
  names the checkout holding it when invoked through Make, otherwise the work tree top is resolved through
  git from `--repo` (defaulting to the CWD), so direct invocation from another directory works.
- **`release-branch`**: scans local `release/*` and remote-tracking `origin/release/*` refs, ignores
  names without a `.`, orders by numeric major then minor, resolves the highest version with the
  remote-tracking ref winning a version tie, and returns no line/exit 1 when no release branch exists.

### Test-cache correctness

`test/scripts/TestTrackScriptInputs` registers `*.sh`/`*.jq` files, the Makefile, and devtool Go
sources; `RunDevtool` and `runChangelogPresenceMake` additionally read the devtool Go sources (and the
latter the Makefile) for targeted `-run` tests that do not execute `TestTrackScriptInputs` or call
`RunDevtool`. A deliberate Go-source edit forced a targeted test rerun, and a repeat run was cached
again.

## Spike tasks

- [x] Add `cmd/devtool` and the minimal internal packages for changed-file discovery, package
  projection, target selection, and release-branch resolution.
- [x] Make `devtool` the entry point: remove the three changed-* shell scripts, add the Makefile
  build target and invoke `$(DEVTOOL)` from the fast-loop/lint targets, and update tests to
  `RunDevtool`.
- [x] Add devtool unit tests for shared changed/release logic and CLI tests for flags, help,
  streams, and exit codes.
- [x] Verify every existing `test/scripts` case passes for `changed-files`, `changed-packages`,
  `changed-targets`, `backport-audit`, and `open-backport-pr` (the last two as potential consumers
  of the release helper; their scripts stay unchanged).
- [x] Add a parity test for `latest_release_branch` against the scenarios both backport scripts
  depend on (no release branch, multiple release lines, local vs remote tie, malformed names).
- [x] Measure Makefile build and direct invocation cost.
- [x] Confirm `make check` passes, including lint/fmt, script checks, and the devtool code under the
  normal Go gates.
- [x] Record results and a go/no-go recommendation in this document.

## Spike report (2026-12-21)

**Verdict: go for incremental migration with `devtool` as the entry point.** The prototype moved
`changed-files`, `changed-packages`, and `changed-targets` to stdlib Go, added a reusable `release`
package for `latest_release_branch`, kept behavior parity with the Go harnesses, and removed the
per-script shim layer.

### Implemented

- `cmd/devtool` with `changed-files`, `changed-packages`, `changed-targets`, and `release-branch`
  subcommands.
- `internal/devtool/git` — git command and exit-status wrapper.
- `internal/devtool/changed` — changed-file diff rules, package projection, Makefile full-target read,
  and the shared path-to-target map (including shell-case `*`-matches-`/` semantics).
- `internal/devtool/release` — release-ref parsing, numeric ordering, remote/local tie resolution.
- Makefile `devtool` target builds `.cache/devtool` from devtool Go sources + `go.mod`/`go.sum`;
  `lint-changed`, `check-local-changes`, and `check-branch-changes` depend on it and invoke
  `$(DEVTOOL)`; `changelog-presence` does too. The three `scripts/changed-*.sh` files are removed.
- `test/scripts` builds devtool once in `TestMain`, invokes it through `RunDevtool` (or directly through
  `make` in `TestChangelogPresenceTarget`), and tracks devtool Go sources in `TestTrackScriptInputs`,
  `RunDevtool`, and `runChangelogPresenceMake`.

### Measurements (Linux, this VM)

- `make devtool` cold (empty `.cache`): ~2.6 s; warm (no-op): ~0.08 s; direct binary invocation:
  ~0.01 s.
- `go run ./cmd/devtool` warm: ~0.32 s, and unusable for execution because Go rewrites non-zero
  program exits (including `changed-files` exit 3) to status 1.
- Focused parity suite (`changed-files`, `changed-packages`, `changed-targets`,
  `backport-audit`, `open-backport-pr`): ~5 s with the shared test binary.
- `make check`: all 11 targets passed in ~145 s (`test` 91 s, `lint` 35 s, `shellcheck` 19 s).
- Binary size: 3.0 MiB unstripped; 1.9 MiB with `-ldflags '-s -w'` (not committed; built by Make or
  tests).

### Test-cache finding

Extending `TestTrackScriptInputs` alone was insufficient for `go test ./test/scripts -run
TestChangedFiles`: that targeted run does not execute `TestTrackScriptInputs`, so a Go source
change still replayed a cached result. `RunDevtool` now reads devtool Go sources before each run; a
deliberate source edit was confirmed to rerun the targeted test, and a repeat run was cached again.
`TestChangelogPresenceTarget` drives `make changelog-presence` instead of `RunDevtool`, so its
`runChangelogPresenceMake` helper reads the Makefile and devtool Go sources too.

### Hazards for the next slice

- **Explicit build prerequisite replaces standalone scripts.** `devtool` is the entry point; callers
  must use `make devtool`/the Make targets or the built binary. Old script paths are intentionally
  gone, so docs and agent workflows that named them must be updated as more commands move.
- **Go prerequisite reaches CI.** Workflows/developers invoking devtool need Go pinned by `.go-version`
  or a built binary. Current CI calls the replaced commands only via Make/Go tests and already installs
  Go; `backport-audit.yml` must get `setup-go` before wiring `release-branch` into the backport scripts.
- **`latest_release_branch` is not wired into the backport scripts yet.** Its Go parity tests pass;
  the duplicated shell functions remain intentionally untouched in this spike.
- **macOS was not measured.** Makefile uses shell `find`/`cd` and the devtool code is platform-neutral,
  and `make shellcheck`/`make shell-portability` pass, but no macOS run was performed here.

### Supplying the binary to CI without committing it

Do not check `devtool` into the repo. The chosen mechanism is build-from-source in the job:

- **Makefile target for Make callers (implemented):** `make devtool` builds `.cache/devtool`; the
  fast-loop and lint targets depend on it. With the pinned Go toolchain (`.go-version`),
  `actions/setup-go` already present in the affected CI jobs, this is a ~2.6 s cold build.
- **Build once per job for direct callers (for later slices):** add a setup step that builds
  `devtool` into `$RUNNER_TEMP/devtool` and exports `DEVTOOL` to `$GITHUB_ENV` (or runs `make devtool`);
  every direct call then uses the same binary. This avoids a workspace cache and needs no committed
  artifact.
- **`actions/cache` keyed by devtool source hash + `go.sum`:** optional only if cold builds become
  noticeable; not needed at current cost and adds cache-key maintenance/trust concerns.
- **Not recommended:** committed binaries (platform/arch matrix, review noise, supply-chain risk),
  cross-job uploaded artifacts (stale/cross-revision risk), or `go run` (exit-status rewrite).

Current CI needs no workflow change: the replaced commands are only used through Make targets and
`test/scripts`, whose jobs install Go. Before wiring `release-branch` into `backport-audit.yml` /
`open-backport-pr.sh`, add `setup-go` and a one-time build exporting `DEVTOOL` there.

### Recommended next slice

Evaluate the `wait-for-*` cluster next: its GitHub read/poll/deadline scaffolding is the largest
remaining duplicated cluster and benefits most from typed helpers and tests. Keep the explicit
`devtool <subcommand>` entry point; do not port stateful lock/wrapper scripts until the error-stream
and CI-build conventions are settled.
