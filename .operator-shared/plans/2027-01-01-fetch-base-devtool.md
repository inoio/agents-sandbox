---
description: 'Design for porting scripts/fetch-base.sh to devtool fetch-base (internal/devtool/basefetch) and the shared Git base-fetch helper used by later base-merge and patch-coverage ports.'
read_if: 'Implementing or reviewing devtool fetch-base, internal/devtool/basefetch, hooks-disabled base fetches, or base-branch normalization on top of PR #1755.'
---

# Port `scripts/fetch-base.sh` to `devtool fetch-base`

Stacked on PR #1755 (`chore/port-check-docs`). This is the first of four stacked ports
(`fetch-base`, `coverage-patch`, `check-base-merge`, `check-deadcode`). It introduces the shared Go
helper the later base-resolving ports reuse.

## Goal

Replace `scripts/fetch-base.sh` with `internal/devtool/basefetch` exposed as `devtool fetch-base`,
preserving the hooks-disabled fetch, automatic-maintenance suppression, base-name normalization, and
the printed tracking ref. Delete `scripts/fetch-base.sh` and convert its fixture harness to `RunDevtool`.

## Decisions

- **Command and package:** `devtool fetch-base` in `cmd/devtool/fetch_base.go` over
  `internal/devtool/basefetch`. The command takes `--repo DIR` and `<remote> <branch>`, prints the
  tracking ref on success, and keeps the script's exit statuses: 0 success, 2 usage/fetch/repository
  error. `-h`/`--help` prints devtool-style help to stdout and exits 0.
- **Shared helper:** `internal/devtool/basefetch` owns the Git invocations and exports
  `Runner`, `DefaultRunner`, `IsRepository`, `Fetch`, `Resolve`, `Resolved`, `FetchError`,
  `ResolveError`, and `Environment`. Later ports call `Resolve` in-process; no ported command shells
  out to another ported command.
- **Git environment:** every helper Git invocation strips inherited repository-location and
  pathspec overrides (`GIT_DIR`, `GIT_WORK_TREE`, `GIT_COMMON_DIR`, `GIT_INDEX_FILE`,
  `GIT_OBJECT_DIRECTORY`, `GIT_LITERAL_PATHSPECS`, `GIT_NOGLOB_PATHSPECS`, `GIT_GLOB_PATHSPECS`,
  `GIT_ICASE_PATHSPECS`) and overlays any per-call environment such as `GIT_OPTIONAL_LOCKS`.
  `Environment(extra map[string]string) []string` exposes the filtered environment to callers that
  also spawn non-Git children. `DefaultRunner` runs `git -C <repo>` through `proc` in its own process
  group and returns the captured stdout/stderr plus the process error.
- **Fetch contract:** `Fetch(ctx, runner, repo, remote, branch)` creates a temporary empty hooks
  directory, runs
  `git -C repo -c core.hooksPath=<hooks> fetch --quiet --no-auto-maintenance -- remote +refs/heads/<branch>:refs/remotes/<remote>/<branch>`,
  removes the temporary directory on exit, and on success returns `refs/remotes/<remote>/<branch>`.
  A Git failure returns `*FetchError` whose `Error()` is `git fetch <remote> <branch> failed`; the
  command forwards the underlying Git stderr before its own prefixed message.
- **Base resolution:** `Resolve(ctx, runner, repo, base, skipFetch)` reproduces the script logic:
  - A full 40- or 64-hex commit SHA or a `refs/...` name is used as given.
  - When `origin` exists and `base` does not start with any configured remote name plus `/`, an
    unprefixed name becomes `origin/<base>`.
  - When `skipFetch` is false and the normalized base starts with `origin/`, a symbolic
    `refs/remotes/origin/<branch>` ref is resolved to its `refs/remotes/origin/...` target, then
    `Fetch(repo, "origin", <branch>)` runs and its fully qualified tracking ref is used for
    resolution (so a tag or local branch named `origin/<base>` cannot shadow it).
  - The commit tip is resolved with `rev-parse --verify --quiet <ref>^{commit}`; a failure returns
    `*ResolveError` whose `Error()` is `cannot resolve base ref: <normalized-base>`.
  - The result carries both the normalized base name and the resolved full tip.
- **Command behaviour:** default `--repo` is the current working directory; a relative repo is
  resolved to an absolute directory. Missing directory: `fetch-base: directory not found: <arg>`,
  exit 2. Non-repository: `fetch-base: not a git repository: <resolved>`, exit 2. Missing `--repo`
  value, unknown option, wrong argument count, or empty remote/branch: usage error, exit 2. A
  working-directory lookup failure prints `fetch-base: cannot determine working directory: <err>`,
  exit 2. Success prints `<tracking-ref>\n` on stdout.
- **Cancellation:** the command spawns Git children, so its registry entry is
  `cancellationAware: false`, `cancelsChildrenOnSignal: true`.
- **No test-only execution seams:** the shell helper's `--repo` path is the only test input; the
  fixture harness drives the real binary through `RunDevtool`, and package/CLI tests use injected
  runner seams. The script is deleted.
- **Temporary script compatibility:** until `coverage-patch` and `check-base-merge` move to Go in
  the following stacked PRs, their shell implementations call `./scripts/devtool.sh fetch-base`
  instead of `scripts/fetch-base.sh`.

## Implementation shape

- `internal/devtool/basefetch/basefetch.go`: `Runner`, `DefaultRunner`, `Environment`,
  `IsRepository`, `Fetch`, `Resolve`, error types, and the base normalization/symbolic-ref logic.
- `internal/devtool/basefetch/basefetch_test.go`: fake-runner tests for arg construction, hooks
  directory lifecycle, maintenance/hooks options, environment filtering/overlay, normalization
  (SHA/refs/origin/other-remote/absent-origin), symbolic-ref resolution, fetch and resolve errors,
  and `DefaultRunner` process options through a `procRun` seam.
- `internal/devtool/basefetch/main_test.go`: fail-fast `TestMain`.
- `cmd/devtool/fetch_base.go`: help, argument/repo parsing, writers, exit codes; seams for the
  runner, repository check, and fetch call.
- `cmd/devtool/fetch_base_test.go`: help/usage/repository/fetch-error/success paths, repo precedence
  and resolution, and Git stderr forwarding.
- `test/scripts/fetch_base_test.go`: converted from `RunScript` to `RunDevtool` with the same
  fixture cases (tracking ref refreshed, maintenance suppressed, rejecting hook ignored, usage and
  fetch errors).
- `cmd/devtool/main.go`, `cmd/devtool/registry.go`, `cmd/devtool/main_test.go`,
  `cmd/devtool/registry_test.go`: register `fetch-base`; help/missing-subcommand/cancellation
  expectations updated.
- `internal/devtool/changed/changed.go` and its tests plus `test/scripts/changed_targets_test.go`:
  replace the `scripts/fetch-base.sh` mapping with the `basefetch` package, CLI command files, and
  harness mapping; add `fetch-base-test` to the generic `cmd/devtool/*.go` selection.
- `scripts/fetch-base.sh` deleted; `scripts/coverage-patch.sh` and `scripts/check-base-merge.sh`
  invoke `./scripts/devtool.sh fetch-base`.

## Wiring and docs

- `Makefile`: `fetch-base-test` continues to run `./test/scripts/ -run FetchBase` (through
  `RunDevtool`); no command Make target exists for fetch-base itself.
- Update active docs that name `scripts/fetch-base.sh`: `CONTRIBUTING.md`,
  `.operator-shared/specs/testing/test-coverage.md`, `.operator-shared/guides/ai-code-review.md`,
  `.agents/skills/handle-pr-feedback/SKILL.md`, `.operator-shared/specs/testing/shell-script-harnesses.md`,
  `.operator-shared/index/cmd.md`, `.operator-shared/index/tooling.md`, `.operator-shared/index/internal.md`,
  and `.operator-shared/specs/ci/quality-gates.md` command/helper lists.
- Add `changelog.d/<PR>.changed.md` when the PR is opened.

## Non-goals

- Porting `coverage-patch`, `check-base-merge`, or `check-deadcode` in this PR.
- Removing the shell scripts' own Git logic before their ports.
- Changing `devtool.sh` cancellation lists (fetch-base is foreground-mode with child teardown in
  the Go process, like `changed-files`).

## Acceptance

- `go test ./internal/devtool/basefetch ./cmd/devtool ./internal/devtool/changed ./test/scripts -run 'FetchBase|ChangedTargets|RootHelp|Registry'`
- `make fetch-base-test`, `make shellcheck`, `make shell-portability`, `make brain-check`, `make check`
- `git ls-files scripts/fetch-base.sh` is empty; `scripts/coverage-patch.sh` and
  `scripts/check-base-merge.sh` tests still pass via `devtool fetch-base`.
