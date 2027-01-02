---
description: 'Contract for the coverage bar on added and changed lines — every added line must be executed by a test (including error, transport, and status branches), a branch unreachable by construction must be removed rather than left uncovered, and a red `codecov/patch`/`codecov/project` check is a real finding to classify Important, not Minor. Records that the numeric thresholds live in the repo''s `.codecov.yml`, that codecov is not a required status check on `main`, and that its per-line report is anchored to the head merged with the base branch (so a branch behind `main` shows a spurious patch miss).'
read_if: 'Adding or changing production code and deciding what to test, reviewing a diff for coverage gaps, or triaging a failing `codecov/patch` or `codecov/project` check on a PR.'
---

# Test coverage

## Intent

Line coverage proves a test *executes* a line; mutation testing (see `../ci/mutation-testing.md`) proves a test would *notice*
the line changing. Both matter, and they are different jobs. `../ci/mutation-testing.md` explicitly defers uncovered lines
here: "`NOT COVERED` mutants are already the patch-coverage check's job."

The practical gate is **patch coverage**: the coverage of the lines a change adds or alters. A PR that adds code its own
tests never execute is the failure mode this catches.

## Contract

- **Every added or changed line must be executed by a test.** Error, transport, non-OK-status, and decode branches
  count. They are almost always coverable because this codebase puts IO and endpoints behind seams: a `package var` for
  a URL (`latestURL`, `downloadBase`, `releasesURL`), a `var` for a function (`LatestVersion`, `Update`,
  `InstalledViaHomebrew`), or an injected client. Reach for the seam rather than declaring a branch untestable.
- **A branch unreachable by construction must be removed, not left uncovered.** Two shapes recur, and both are defects
  in the line itself rather than gaps in the tests:
  - an error return that cannot fail given adjacent code (e.g. `Flags().GetString(name)` for a flag registered as a
    string two lines below — bind the flag with `pflag`'s `StringVar` and read the variable instead);
  - a re-parse or re-check whose success the preceding call already guaranteed (e.g. parsing a tag again after a
    predicate proved it parses — return the parsed value from the predicate, so there is only one parse).
- **Match the coverage of the sibling you mirror.** The existing tests show the expected depth: `TestLatestReleaseNon200`
  and `TestLatestReleaseDecodeError` cover `latestRelease`'s status and decode failures, and
  `TestDownloadAssetToDirFailsWhenTheDownloadFails` covers the download's request, transport, status, missing-directory,
  and truncated-body failures. New code of the same shape carries the same tests.
- **Tests that mutate a package-level seam restore it with `t.Cleanup` and do not call `t.Parallel`,** matching the
  existing `serveReleases`/`serveLatest` helpers.
- **Test doubles (`testmock.go` and the role-split `testmock_*.go`) are not product code and are excluded from
  coverage** (`.codecov.yml` `ignore` matches `**/testmock*.go`, and lists the doubles under other names —
  `termiotest/mock.go`, `msbtest/runtime/*.go` — explicitly, so a new central double file is covered by policy
  without a config change).
  Their own tests pin only what would otherwise fail open: fail-fast clients panic, the `With*Mock`/`Install*` helpers
  install and restore the seam, and mock paths and `$HOME` stay inside the test's temp tree. Defaults, `Fn`
  delegation, accessors and call recording are not tested on the double: the consuming tests break when they are
  wrong. A lone `testmock.go` line is therefore no patch-coverage finding.
- **`testutil/testgit.go` is test support and is excluded from the gate**: `RunGit` executes the real git
  binary, so its behaviour tests are `integration`-tagged and absent from the default coverage profile;
  `testgit.go`'s pure `GitIsolationEnvironment` is unit-tested in `testgit_test.go`. The Go harness helpers
  (`RunScript`, the `gittest` builder, `fakecmd`) need no entry: they live in their only consumer as
  `test/scripts/*_helpers_test.go`, and a `_test.go` file is never counted.
- **Everything under `test/` is test code and is excluded from the gate** (`.codecov.yml` `ignore`): the
  shared `test/msb/driver` and `test/msb/journeys` packages are test infrastructure shared by suites
  (`test-isolation.md`), so they cannot be re-homed into a consumer's `_test.go`; their VM-dependent paths
  run only under the `msb` build tag and never land in the default coverage profile.

## Where the bar lives (and why it surprises)

- **The numeric thresholds live in the repo's `.codecov.yml`**, which overrides Codecov's app-level settings: `project`
  is `target: auto` with `threshold: 0.1%` (no drop beyond noise) and `patch` is `target: 100%` (every added line
  executed). The comment updates in place and only when coverage changes, and uncovered patch lines get inline
  annotations. A change to the file changes the gate, so review it like production code and validate it at
  `https://api.codecov.io/validate`. `.github/workflows/ci.yml` uploads the profile via `codecov/codecov-action`; its
  second upload (`report_type: test_results`, `junit.xml`) feeds Codecov Test Analytics, whose PR comment the
  `comment:` block does not govern. `nightly.yml`'s `coverage` job re-uploads `coverage.out` from the default
  branch, because the `test` job's merge-group upload runs on a temporary `gh-readonly-queue/...` ref that Codecov
  does not attribute to `main`.
- **codecov is not a required status check on `main`.** The required checks come from the repository ruleset
  `protect main`, which requires `lint`, `test`, `race`, `deadcode`, `changelog`, and `integration` (see
  `specs/ci/ci-pipeline.md`); classic branch protection has no required contexts, so consult the ruleset, not
  `branches/main/protection`. A failing `codecov/patch` therefore leaves a PR `MERGEABLE` with
  `mergeStateStatus: UNSTABLE` — mergeable with a failing non-required check; while a required check is still running the
  status is `BLOCKED` instead. Do not read `UNSTABLE` as "nothing is wrong".
- **Observed behaviour (PR #271, 2026-10-22):** `codecov/patch` failed at 93.88% (6 of 98 patch lines missing) and
  `codecov/project` failed at 98.77% against a 98.81% base — i.e. the project status does not tolerate a drop, and the
  patch status does not tolerate several uncovered lines.
- **Therefore: treat a red `codecov/patch`/`codecov/project` as a real finding and classify uncovered new production
  lines as Important in review, never Minor.** The `upgrade.channel` feature's whole-branch review accepted five
  uncovered `internal/upgrade` branches as non-blocking; CI rejected them and a follow-up commit had to add the tests
  and delete two unreachable branches. A reviewer's "mirrors the sibling's coverage profile" is a claim to check against
  the sibling, not to accept.
- **A `codecov/project` drop need not come from the diff.** On PR #278 (docs-only) `codecov/project` failed by one line
  because `internal/notify/watch.go`'s "cancel the context while `Watch` waits out a reconnect backoff" branch was
  covered in the base run but missed in the head run — a test that only *sometimes* executes a branch (the other `Watch`
  tests use a zero backoff, so that select races an immediate reconnect). When the diff adds no production line, read the
  Codecov delta per file: a single missed line in untouched code is coverage nondeterminism, not a gap the change
  introduced, and the fix is a deterministic test pinning the branch rather than a production change.
- **A stale branch yields a spurious `codecov/patch` miss.** Codecov numbers its per-line report against the PR head
  *merged with the base branch*, while the patch diff comes from the branch's own history. When the branch is behind
  `main`, the two disagree by the lines `main` added, so an added line lands on a pre-existing uncovered line far away
  and is reported as a patch miss. On PR #554 (2026-11-05) this produced a single msb.go miss whose reported line was
  exactly `main`'s `+18` line shift of an already-uncovered line; every genuinely added line was executed locally. The
  fix is to bring the branch up to date with `main` (merge or rebase) and push, which re-aligns the trees — do not add a
  test for a line `go tool cover` already shows as executed.

## Verification

`make coverage` runs the suite and prints the total; `make coverage-junit` also writes `junit.xml`. Neither is a gate.
`codecov/patch` stays advisory and is not a required status check: `scripts/devtool.sh pr-review-gate` prints a
fail-open warning when `codecov/patch` at the head is failing, pending, missing, or unreadable without changing its
verdict, and `make check-branch-changes` prints a `make coverage-patch` reminder after a passing selection rather
than running the full instrumented suite in the fast loop.
Capture the fetched base ref and pin its commit in shell variables (`base_ref="$(scripts/devtool.sh fetch-base <remote> <branch>)"` then `base="$(git rev-parse "$base_ref^{commit}")"`; hooks
disabled, automatic maintenance suppressed) and pass the pinned commit quoted:
`make coverage-patch PKGS=./... BASE="$base"` once at the final head (clear any exported scoped `PKGS` so the profile
covers the whole module), or `make coverage-patch-changed BASE="$base"` while iterating to check only the changed Go packages
(falling back to `./...` for `go.mod`, `go.sum`, or `.golangci.yml` changes, and failing before running the suite when
the base cannot be resolved; both default to `origin/main`, so pass the PR's base branch for a stacked or release PR)
to turn the local profile into a
deterministic pre-push patch-coverage check. `coverage-patch-changed` resolves and pins the base once and passes that
same commit to both package selection and the coverage check. An unprefixed `<base>` branch name is resolved as `origin/<base>` when an origin
remote exists and fetched first (explicit `origin/...` refs are fetched
too; a full commit SHA, another remote's ref, or a `refs/...` ref is used as given without fetching it, so fetch that
remote first, and `COVERAGE_PATCH_SKIP_FETCH=1` uses local refs): it runs
the default `make coverage`
profile (per-package, never `-coverpkg`), then `scripts/coverage-patch.sh --profile coverage.out --base <BASE>`
computes the coverage of the production Go lines the branch diff `BASE...HEAD` adds.
`COVERAGE_PATCH_HELPER` names a prebuilt `coveragepatch` helper to run instead of building one with `go` (a value
without a slash is resolved relative to the working directory rather than `PATH`; a path that is not an executable
file exits 2); the test suite builds the helper once and passes it through this override for every case. Before fetching
an `origin/` base, a symbolic remote-tracking ref such as `origin/HEAD` is resolved to its target branch, and the fully
qualified tracking ref printed by `devtool fetch-base` is used for the merge-base and diff so a tag or local branch named like
`origin/<base>` cannot shadow it. The script also runs directly
against an existing `coverage.out`, for example `scripts/coverage-patch.sh --profile coverage.out --base
origin/main`, without rerunning the suite. It rejects uncommitted changes to Go files, `.codecov.yml`, and `go.mod`
(exit 2), including ignored matches, because the profile, config, and go.mod are read from the working tree while the
diff is committed `BASE...HEAD`; commit those changes first. That cleanliness probe disables optional index locks,
uses an empty hooks path, sets `core.fsmonitor=false`, and clears inherited pathspec-mode variables, so it neither
writes the index nor runs a repository hook or fsmonitor command; the script also checks cleanliness before
`--check-clean` returns. Run this check only in a checkout whose Git configuration you trust: its Git commands honor
repository-local configuration. The diff is taken with plumbing `git diff-tree -M` between the merge-base and `HEAD`, so renames are matched
instead of reported as delete-plus-add, and `.gitattributes` diff drivers (textconv or binary), external-diff
configuration, color, and path-prefix settings cannot alter or hide added lines.

The helper reads the top-level `ignore` globs from `.codecov.yml` (including the `**` path semantics used by
its patterns), ignores non-Go files and `_test.go` lines (they never appear in the profile), and omits added
lines outside every statement block, such as blank lines and comments. A production `.go` file absent from the
profile has no statement blocks and therefore contributes no coverable added lines; keep the profile fresh relative
to the diff (the `make coverage-patch` target regenerates it) and keep Go files, `.codecov.yml`, and `go.mod` clean
against HEAD, since regenerating the profile alone does not make it match the committed diff. An added line is covered when at least
one statement block covering it has `numStmt > 0` and `count > 0`; it is uncovered when it falls inside at least one statement
block with `numStmt > 0` and every covering block has `count == 0`. It prints every uncovered added line (path,
line number, and source line when available) sorted by path and line, then a concise summary. It exits 1 when any
uncovered added line exists, 0 when clean, and 2 on a usage or input error.

The local check uses the branch's own diff against `BASE`, while Codecov anchors its per-line report to the PR head
merged with its base branch. A branch behind its base can still show a spurious `codecov/patch` miss even when the
local check is clean; if Codecov reports one, align the branch with its base (merge or rebase) and rerun rather than
merging pre-emptively. Read the profile `make coverage` writes, never one taken with `-coverpkg`: CI measures each
package by its own tests only, so a line only another package's tests execute is a patch miss.

## Base fetch and resolution

`internal/devtool/basefetch` holds the hooks-disabled fetch and base-name resolution helpers.
`devtool fetch-base [--repo DIR] <remote> <branch>` resolves the repository (default CWD), verifies it
is a Git repository, fetches `refs/heads/<branch>` from `<remote>` into
`refs/remotes/<remote>/<branch>` with an empty temporary `core.hooksPath` and
`--no-auto-maintenance`, then prints `refs/remotes/<remote>/<branch>`. Every helper Git command strips
inherited `GIT_DIR`, `GIT_WORK_TREE`, `GIT_COMMON_DIR`, `GIT_INDEX_FILE`, `GIT_OBJECT_DIRECTORY`, and
pathspec-mode variables while honoring repository-local config; fetch runs interactively in the
caller's process group so Git can prompt for terminal credentials. Usage, directory, repository, and
fetch errors exit 2; success exits 0.

`basefetch.Resolve` treats a full 40- or 64-hex SHA or a `refs/...` name as given; otherwise, when
`origin` exists, it normalizes an unprefixed base to `origin/<base>` unless it already names another
configured remote. When fetching is enabled and the normalized base is under `origin/`, it resolves a
symbolic remote-tracking ref such as `origin/HEAD` to its target branch, fetches that branch, and
resolves the tip through the fully qualified fetched ref so a colliding tag or local branch cannot
shadow it. A failed fetch or unresolved base returns the fetch or resolve error with the normalized
base name. Currently `scripts/coverage-patch.sh` and `scripts/check-base-merge.sh` still normalize,
resolve symbolic remote refs, and resolve the tip themselves in bash, calling `devtool fetch-base` only
to perform the fetch; changing `basefetch.Resolve` does not change either script until their planned
Go ports call it. `test/scripts/fetch_base_test.go` drives the real CLI through `RunDevtool`, while
package unit tests cover the runner seams and environment filtering.
