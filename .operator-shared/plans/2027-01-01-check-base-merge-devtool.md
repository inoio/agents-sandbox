---
description: 'Design for porting scripts/check-base-merge.sh to devtool check-base-merge over internal/devtool/basemerge and the shared basefetch helper.'
read_if: 'Implementing or reviewing devtool check-base-merge, base-merge worktree trial merges, compile hooks, cleanup-failure handling, or basemerge package/CLI tests on top of the coverage-patch port.'
---

# Port `scripts/check-base-merge.sh` to `devtool check-base-merge`

Stacked on the coverage-patch port. This moves the pre-push base-freshness trial merge
out of bash into `internal/devtool/basemerge` behind `devtool check-base-merge`, reusing
`internal/devtool/basefetch` in-process for base normalization, fetching, and resolution.

## Goal

Preserve the script's fresh-base fast path, temporary detached worktree trial merge, compile hook,
cleanup-failure reporting/preservation, base resolution, `CHECK_BASE_MERGE_SKIP_FETCH`, and
`CHECK_BASE_MERGE_COMPILE_CMD` while deleting `scripts/check-base-merge.sh`, pointing the Make target and
fixture harness at the devtool command, and updating the changed-target map.

## Decisions

- **Command and package:** `devtool check-base-merge` in `cmd/devtool/check_base_merge.go` over
  `internal/devtool/basemerge`. The command parses the optional `BASE` (default `origin/main`, first-arg
  `-h`/`--help`, unknown option and extra-argument usage errors), resolves the CWD, maps
  `CHECK_BASE_MERGE_SKIP_FETCH=1` and `CHECK_BASE_MERGE_COMPILE_CMD` (default `make compile-all`) into
  `basemerge.Options`, and calls `basemerge.Run(ctx, runner, repo, options, stdout, stderr)`.
- **Repository check:** every Git call goes through `basefetch.Runner`/`basefetch.DefaultRunner`, stripping
  inherited Git location/pathspec variables. A non-repository exits 1 with `not a git repository: <repo>`;
  usage errors exit 2; all runtime failures (fetch, resolve, HEAD, merge-base, worktree add, merge, compile,
  cleanup) exit 1; fresh/clean success exits 0.
- **Base handling:** call `basefetch.Resolve(ctx, runner, repo, base, skipFetch)` in-process. Forward a
  `*basefetch.FetchError`'s Git stderr and map it to `git fetch <remote> <branch> failed (set
  CHECK_BASE_MERGE_SKIP_FETCH=1 to use local refs)`; map `*basefetch.ResolveError` to `cannot resolve base
  ref: <normalized>`; other errors use the standard prefix. Preserve symbolic `origin/HEAD`, fully qualified
  fetched refs, skip-fetch, and explicit SHA/ref rules through the shared helper.
- **Trial merge:** after resolving `HEAD`, `merge-base HEAD <base-tip>` returns `fresh` (exit 0) when it equals
  the base tip. Otherwise create a temporary detached worktree at `HEAD` with an empty temporary
  `core.hooksPath`, merge the base with the script's identity/signing/hook/maintenance overrides, and classify
  failures as conflict vs merge failure via `ls-files -u`, indenting captured merge output.
- **Compile hook:** run `bash -c <compile-command>` in the merged worktree with `basefetch.Environment(nil)`,
  forwarding stdout/stderr and preserving the default `make compile-all` and the `CHECK_BASE_MERGE_COMPILE_CMD`
  override. Compile success prints the merged-base summary; failure exits 1 with the script's diagnostic.
- **Cleanup:** always remove the temporary worktree when created and remove the scratch directory on success;
  if `worktree remove --force` fails, print the worktree path and a quoted retry command, preserve the scratch
  directory, and keep an existing non-zero status or turn a zero status into 1.
- **Command metadata:** registry entry `check-base-merge` has `cancellationAware: false`,
  `cancelsChildrenOnSignal: true`; `devtools.sh` cancellation list unchanged.
- **Removed seams:** package unit tests inject a fake `basefetch.Runner` and a `runCommand` seam for the
  compile child; `test/scripts/check_base_merge_test.go` drives the real CLI through `RunDevtool` with real
  git fixtures and the compile override.

## Wiring and docs

- Delete `scripts/check-base-merge.sh`; point the Make target at `./scripts/devtool.sh check-base-merge` and add
  `./internal/devtool/basemerge` to `check-base-merge-test`.
- Update changed targets: remove the script mapping, map `internal/devtool/basemerge/*` and
  `cmd/devtool/check_base_merge{,_test}.go` to `check-base-merge-test`, add it to generic devtool selection, and
  update both changed-target test files.
- Update active docs (`CONTRIBUTING.md`, `.agents/skills/handle-pr-feedback/SKILL.md`,
  `.operator-shared/guides/ai-code-review.md`, `specs/testing/test-coverage.md`,
  `specs/testing/shell-script-harnesses.md`, `specs/ci/quality-gates.md`, `index/tooling.md`, `index/cmd.md`,
  `index/internal.md`), fold durable clauses, delete this plan/spec and catalog entry, add changelog fragment.

## Non-goals

- Porting `check-deadcode`.
- Changing merge-base/trial-merge semantics, compile hook semantics, or cleanup failure preservation.
- Adding a repo flag or replacing the shell compile hook with a structured command.

## Acceptance

- Package/CLI tests and `make check-base-merge-test` pass; `scripts/check-base-merge.sh` is deleted.
- `make check-base-merge` and `make check-base-merge-test` recipes/fixtures exercise `devtool check-base-merge`.
- `make shellcheck`, `make shell-portability`, `make brain-check`, and complete `make check` pass after final
  stack rebase.
