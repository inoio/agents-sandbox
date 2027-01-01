---
description: 'Design for porting scripts/coverage-patch.sh to devtool coverage-patch over internal/devtool/coveragepatch and the shared basefetch helper.'
read_if: 'Implementing or reviewing devtool coverage-patch, patch-coverage orchestration, clean-tree probes, base resolution, coveragepatch package moves, or Makefile/test harness changes on top of the fetch-base port.'
---

# Port `scripts/coverage-patch.sh` to `devtool coverage-patch`

Stacked on the fetch-base port. This moves the patch-coverage preflight out of bash into
`internal/devtool/coveragepatch` behind `devtool coverage-patch`, reusing `internal/devtool/basefetch`
in-process for base normalization, fetching, and symbolic-ref resolution.

## Goal

Preserve the script's patch-coverage evaluation, clean-tree probe, base resolution, `--check-clean`,
`--resolve-base`, `--profile`, `--base`, `--repo`, `COVERAGE_PATCH_SKIP_FETCH`, output lines, and exit
statuses while deleting `scripts/coverage-patch.sh`, `internal/coveragepatch/cmd/coveragepatch`, and the
`COVERAGE_PATCH_HELPER` seam. Move the evaluation package to `internal/devtool/coveragepatch`, point the
Makefile targets and `test/scripts` fixtures at `devtool coverage-patch`, and update the changed-target map.

## Decisions

- **Command and package:** `devtool coverage-patch` in `cmd/devtool/coverage_patch.go` over
  `internal/devtool/coveragepatch`. The command owns sequential flag parsing, help, the working-directory
  lookup, `COVERAGE_PATCH_SKIP_FETCH=1` environment mapping, and forwarding to
  `coveragepatch.Run(ctx, runner, invocationDir, options, stdout, stderr)`. Options carry `Repo`, `Profile`,
  `Base`, `CheckClean`, `ResolveBase`, and `SkipFetch`.
- **Defaults:** profile `coverage.out`, base `origin/main`, repo the invocation working directory. Explicit
  `--repo` may be relative and resolves against the invocation directory; an empty explicit repo is
  directory-not-found. Profile paths resolve against the invocation directory, not the repository root.
- **Repository probe:** resolve the directory, check `rev-parse --git-dir`, then resolve the worktree root
  with `rev-parse --show-toplevel` and use that root for status/config/diff/reporting. Errors keep the
  script messages: `directory not found: <arg>`, `not a git repository: <resolved>`,
  `not a worktree: <resolved>`; all exit 2.
- **Clean-tree probe:** every Git invocation goes through `basefetch.Runner`/`basefetch.DefaultRunner`, so
  inherited Git location and pathspec variables are stripped while repository-local config is honored. The
  status probe runs with `GIT_OPTIONAL_LOCKS=0`, an empty temporary `core.hooksPath`, and
  `core.fsmonitor=false`, over `--porcelain --untracked-files=all --ignored -- '*.go' '.codecov.yml' 'go.mod'`.
  A status failure prints `coverage-patch: git status failed` and exits 2; non-empty output prints the
  uncommitted-changes diagnostic and exits 2. `--check-clean` exits 0 only after a clean probe.
- **Profile handling:** unless `--resolve-base`, require the resolved profile to be readable before base
  resolution and read it then; a failure prints `coverage-patch: cannot read coverage profile: <resolved>`
  and exits 2. `.codecov.yml` and `go.mod` are read after the diff, preserving the old helper's errors.
- **Base handling:** call `basefetch.Resolve(ctx, runner, repo, base, skipFetch)` in-process. Map a
  `*basefetch.FetchError` to `coverage-patch: git fetch <remote> <branch> failed (set
  COVERAGE_PATCH_SKIP_FETCH=1 to use local refs)` after forwarding any captured Git stderr; map a
  `*basefetch.ResolveError` to `coverage-patch: cannot resolve base ref: <normalized base>`; other errors go
  through the standard prefix. `--resolve-base` prints the resolved full commit and exits 0. Fetch failures
  and unresolved bases exit 2.
- **Diff:** run `merge-base <tip> HEAD` and `diff-tree -r -p -M --no-commit-id --unified=0 --text
  <merge_base> HEAD` through the same runner, keeping the script's failure messages and evaluation output.
- **Command metadata:** registry entry `coverage-patch` has `cancellationAware: false`,
  `cancelsChildrenOnSignal: true`; `devtool.sh`'s cancellation list is unchanged.
- **Removed seams:** `scripts/coverage-patch.sh`, `internal/coveragepatch/cmd/coveragepatch`, and
  `COVERAGE_PATCH_HELPER` (with its prebuilt/fake-go fixture cases) are removed. Package seam tests cover
  orchestration with an injected runner; `test/scripts/coverage_patch_test.go` drives the real CLI through
  `RunDevtool`.

## Implementation shape

- Move `internal/coveragepatch/{coveragepatch,diff,ignore,profile}.go` and their tests to
  `internal/devtool/coveragepatch`, updating the checked-in `.codecov.yml` test path.
- Replace the old helper `run.go`/`run_test.go` with orchestration in
  `internal/devtool/coveragepatch/command.go` plus focused package tests for git/repository probes, clean
  status, profile/config/module errors, base resolution/error mapping, diff extraction, reporting, and
  exit statuses.
- Add `cmd/devtool/coverage_patch.go` and `coverage_patch_test.go`, register the command, and update
  `main_test.go`/`registry_test.go`.
- Update `Makefile` (`coverage-patch`, `coverage-patch-changed`, `coverage-patch-test`) to call
  `scripts/devtool.sh coverage-patch` and test `./internal/devtool/coveragepatch`.
- Convert `test/scripts/coverage_patch_test.go` to `RunDevtool`, delete the helper/fake-go cases, update
  `assertMakeTargetPassesBaseAsData` and the `scoped_targets_test.go` fixtures/expectations for a devtool
  command, and update `changed_targets_test.go`.
- Update `internal/devtool/changed/changed.go` and its tests: remove the `scripts/coverage-patch.sh`
  mapping, map `internal/devtool/coveragepatch/*` and the command files to `coverage-patch-test`, and keep
  generic `cmd/devtool/*.go` selection including `coverage-patch-test`.

## Wiring and docs

- Update active docs that name `scripts/coverage-patch.sh`, `COVERAGE_PATCH_HELPER`, or
  `internal/coveragepatch`: `CONTRIBUTING.md`, `.agents/skills/handle-pr-feedback/SKILL.md`,
  `.operator-shared/guides/ai-code-review.md`, `.operator-shared/specs/testing/test-coverage.md`,
  `.operator-shared/specs/testing/shell-script-harnesses.md`, `.operator-shared/specs/ci/quality-gates.md`,
  `.operator-shared/index/tooling.md`, `.operator-shared/index/cmd.md`, and `.operator-shared/index/internal.md`.
- Fold durable clauses into the owning specs, delete this spec and its plan, remove the plan catalog entry,
  and add `changelog.d/<PR>.changed.md` after opening the PR.

## Non-goals

- Porting `check-base-merge` or `check-deadcode`.
- Changing patch-coverage evaluation semantics, ignore-glob matching, or report text.
- Keeping a standalone `coveragepatch` helper binary.

## Acceptance

- Focused package/CLI/changed tests and `make coverage-patch-test` pass.
- `git ls-files scripts/coverage-patch.sh internal/coveragepatch` is empty.
- `make coverage-patch`, `make coverage-patch-changed`, and `make coverage-patch-test` recipes and fixtures
  exercise `scripts/devtool.sh coverage-patch`.
- `make shellcheck`, `make shell-portability`, `make brain-check`, and a complete `make check` pass once the
  stack is rebased on the final check-docs base.
