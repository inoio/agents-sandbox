---
description: 'Design for porting ci/event-base.sh to devtool event-base over internal/devtool/eventbase, reusing basefetch for the pull-request fetch.'
read_if: 'Changing devtool event-base, GitHub event base-SHA resolution, basefetch --no-tags, ci/msb-pr workflow base calls, or the ci-guards base-resolver invariants.'
---

# Port `ci/event-base.sh` to `devtool event-base`

Stacked on the check-changelog port. The GitHub-event base resolver moves into
`internal/devtool/eventbase` behind `devtool event-base`; its pull-request fetch reuses
`basefetch.Fetch` with `--no-tags`.

## Goal

Preserve the event contract and single base-SHA resolver: `push` uses a resolvable `before`
commit; `pull_request` fetches the target base branch and returns its merge base with
`GITHUB_SHA`, preferring `GH_PR_BASE_REF` over `GITHUB_BASE_REF`; `merge_group` uses
`GITHUB_MERGE_GROUP_BASE_SHA`; anything else has no fallback. Delete `ci/event-base.sh` and update
every caller and guard.

## Decisions

- **Command and package:** `devtool event-base` in `cmd/devtool/event_base.go` over
  `internal/devtool/eventbase`. The package takes an explicit options value and a
  `basefetch.Runner`; it does not read process environment. The CLI wrapper maps
  `GITHUB_EVENT_NAME`, `GITHUB_SHA`, `GITHUB_BASE_REF`, `GH_PR_BASE_REF`, `GITHUB_BEFORE`, and
  `GITHUB_MERGE_GROUP_BASE_SHA` and operates on the working directory. No positional arguments;
  `-h`/`--help` prints help; usage/working-directory errors exit 2.
- **Shared fetch:** `basefetch.Fetch` gains `--no-tags` so its hooks-disabled, quiet,
  no-auto-maintenance, force-updating fetch also preserves event-base's no-tags behavior for every
  base-fetch caller. `eventbase` calls `basefetch.Fetch(ctx, runner, repo, "origin", baseRef)` and
  merge-bases the fetched tracking ref against `GITHUB_SHA`.
- **Failure contract:** input-decided undecidable cases (unsupported or missing event, missing
  base/SHA/merge-group SHA, a push `before` that is empty or does not resolve to a commit) print the
  existing `event-base: ...` diagnostic to stderr and exit 1. Git failures on the pull-request fetch
  or merge-base forward captured git stderr, keep the `event-base:` context diagnostic, and return
  git's non-zero exit status (via `proc.ExitStatus`); a successful merge-base still writes the SHA
  plus newline to stdout and exits 0. This keeps the devtool git-failure contract; workflows only
  branch on success vs non-zero, so fail-closed behavior is unchanged.
- **Workflow calls:** `ci.yml`'s `changes` and `changelog` jobs and `msb-pr.yml`'s `harness` job
  call `./scripts/devtool.sh event-base`. `devtool ci-guards` pins that token, rejects a `||`
  fallback or pipe on the base call, and keeps the no-inlined-merge-base invariant. The `changelog`
  job already has pinned `actions/setup-go` from the check-changelog port.

## Wiring and docs

- Delete `ci/event-base.sh`; point CI workflows and `make event-base-test` at devtool. The target
  runs `internal/devtool/eventbase` package tests and the `test/scripts` parity harness.
- Convert `test/scripts/event_base_test.go` to `RunDevtool` and add a failing-git contract case;
  package tests fake `basefetch.Runner` for all event branches and failure propagation. Update
  `basefetch` tests for `--no-tags`.
- Update changed-target mappings/tests, `specs/ci/ci-pipeline.md`,
  `specs/ci/quality-gates.md`, `specs/testing/shell-script-harnesses.md`, `index/{cmd,internal,tooling}.md`,
  and stale `ci/event-base.sh` references. Fold durable clauses, delete this spec/plan and their
  catalog entry, and add a changelog fragment.

## Non-goals

- Changing the event/fallback policy, adding a `HEAD^` fallback, or changing caller fail-closed
  behavior.
- Porting any other remaining shell tool.

## Acceptance

- `internal/devtool/eventbase`, `internal/devtool/basefetch`, CLI tests, and the converted harness
  pass; `make event-base-test`, `make ci-guards-check`, `make shellcheck`, and
  `make shell-portability` pass; `ci/event-base.sh` is deleted and no active caller or doc names it.
- `make fmt`, `make lint`, `make brain-check`, and the focused gates pass; full `make check` after
  the final stack rebase.
