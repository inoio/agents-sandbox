---
description: 'Design for porting `scripts/backport-audit.sh` and `scripts/open-backport-pr.sh` to `cmd/devtool` / `internal/devtool`, including shared git and backport helpers, workflow wiring, parity tests, and shell removal.'
read_if: 'Implementing #1381; changing `devtool backport-audit` or `open-backport-pr`, shared patch-id helpers in `internal/devtool/git`, or `backport-audit.yml` wiring.'
---

# Port backport audit and porter to devtool

Date: 2026-12-23
Issue: #1381 (part of #1380)

## Intent

Replace the two backport shell scripts with flat devtool subcommands while keeping their observable
contracts and the current `test/scripts` harnesses as the parity oracle. The port removes the two
hand-copied `latest_release_branch` implementations and the duplicated patch-id construction, and drops
the shell pipeline/TSV/jq plumbing in favor of Go structs and shared helpers.

## Goals

- `devtool backport-audit` and `devtool open-backport-pr`, with root and per-command `-h`/`--help`.
- Reuse `internal/devtool/release.LatestBranch`.
- Shared patch-id, commit-walk, and existence helpers in `internal/devtool/git`.
- One `internal/devtool/backport` package for audit, porter, marker matching, and PR/debt formatting.
- Preserve audit exit codes `0`/`1`/`2` and porter `0`/`1`/`2`/`3`/`4`.
- Preserve git stderr and exit status on command failure; add missing failing-git contract coverage.
- Wire `backport-audit.yml` with `actions/setup-go` and direct `./scripts/devtool.sh` calls.
- Keep existing `test/scripts` cases as parity tests via `RunDevtool`.

## Non-goals

- Changing the backport policy, grace period, tracker issue, label names, branch naming, PR title/body
  shape, fragment-rename behavior, or release-branch ordering.
- Replacing `gh` with direct GitHub API calls or configuring GitHub App auth.
- Porting other shell tools; this slice owns only the two backport scripts.
- Adding command-line flags for values that are currently environment knobs only.

## Approaches considered

1. **One `internal/devtool/backport` package (chosen).** The two commands share release-line
   resolution, patch-id containment, marker matching, and gh querying. Generic git operations go in
   `internal/devtool/git`; `cmd/devtool` stays a thin option/help/exit-code layer.
2. Split audit and porter into two packages with a shared core. More packages and seams for little
   separation: almost every helper is consumed by both commands.
3. Implement directly in `cmd/devtool`. Keeps the package tree smaller initially, but pushes domain
   logic into the already large CLI dispatcher and weakens seam-driven unit tests.

## Decisions

### `gh` output handling

For list/JSON queries, invoke `gh --json ...` without `--jq` and decode raw JSON into Go structs. This
removes the audit's TSV slice, `printf '%b'` unescaping, and jq dependency; bodies stay exact JSON
strings. Preserve the porter's scalar `gh pr view <n> --json mergeCommit -q .mergeCommit.oid` lookup so
the existing fake-gh contract and its empty/null handling stay simple.

The fake `gh` already serves raw documents when no `--jq` is present and rejects `--json` requests
naming `commits`; response bodies and fields stay unchanged.

### Shared git helpers

Extend `internal/devtool/git` with:

- Patch-id helpers that run the same git pipelines as today (`git log -p --no-merges <rev>` or
  `git show <sha>` piped into `git patch-id --stable`), returning a set/single id and propagating the
  first failing command's `*CommandError`. The package's command seam gains a stdin-capable variant
  without changing the existing `SetCommand` signature.
- `MergeCommits(repo, mergeOID)` running `git log --no-merges --reverse --format=%H <merge>^1..<merge>`.
- A merge-commit existence check matching `git cat-file -e <oid>^{commit}`; an absent/unreadable merge
  commit is the audit's documented exit-2 "fetch and rerun" condition, not a clean empty range.

Patch-id containment is one helper used by both the audit (branch set vs PR commits) and porter
(landed set vs source commits), including skipping empty patch-ids and empty commit picks.

### Backport package boundary

`internal/devtool/backport` owns:

- **Audit:** expected-set union of merged labeled PRs and merged PRs closing labeled issues,
  deduplication by PR number, completeness/cap checks, grace window, merged-clearance and open-PR
  annotation by body reference, patch-id debt counting, and the `#n\ttitle\turl\tmissing:n\topen:url`
  line format.
- **Porter:** release override/latest resolution, source commit walk, landed-patch filtering, empty
  commit/pick handling, branch creation, cherry-pick `-x`, conflict abort, push, PR title/body
  creation, tracker line, and the second commit renaming `changelog.d/<source>.*.md` to the backport
  PR number.
- **Formatting/matching:** word-boundary body reference (`#<number>` or full URL), debt line, PR
  title/body, and fragment destination/backport note. Reference matching must keep grep `-wF`-equivalent
  boundaries so `#7` does not match `#70`.
- **gh seam:** a small command runner local to `backport` (stdout/stderr/exit status propagation),
  promoted to a shared package only if another devtool command needs `gh`.

Configuration comes from the existing environment variables (`BACKPORT_AUDIT_*`, `BACKPORT_*`),
parsed at the CLI boundary into an options struct; the package receives explicit options, a clock/now
value, and the git/gh seams. The default repository remains `.`.

### Exit statuses and failure propagation

- **Audit:** `0` clean or no release branch; `1` debt lines; `2` usage error, page at cap, missing merge
  commit, or a per-PR commit-walk/patch-id read failure (each keeps its existing fetch-and-rerun
  message). Other raw `gh`/git command failures (reference listing, branch patch-id computation,
  expected-set queries) propagate the child's stderr and non-zero exit status and are never treated as
  clean. The no-release-branch sentence stays on stdout with exit `0`.
- **Porter:** `0` branch pushed and PR opened; `1` cannot port (no release branch, successful `gh pr view`
  with empty/null merge commit, successful commit walk returning no commits, conflict, not a
  repository); `2` usage; `3` already fully ported / every pick empty; `4` PR opened but fragment
  rename commit or push failed. Failed `gh`/git invocations themselves are not mapped to those domain
  codes: they propagate stderr and the child's non-zero status. The old script's `|| true` swallows on
  `gh pr view` and `git log` around the merge commit are removed; only a successful empty response
  means unknown/unmerged or no commits. Conflict abort stays `1`; fragment commit/push failures stay `4`.
- Help exits `0`; unknown arguments/subcommands exit `2`.

### CLI and workflow

`cmd/devtool` dispatches the two flat kebab-case names, adds root `--help`/`-h` alongside per-command
help, keeps the existing option/env/error style, and forwards git stderr and status. No new flags are
added: the repo and other knobs stay environment-only, as in the shell scripts. A non-repository repo
path reports the script's existing message and status.

`backport-audit.yml` adds `actions/setup-go` pinned to `.go-version` (the same action pin used by the
other workflows), then replaces direct script calls with `./scripts/devtool.sh backport-audit` and
`./scripts/devtool.sh open-backport-pr "$pr"`. No binary artifact or Make step is added; the existing
status handling in the detect/port steps is unchanged.

### Tests and cleanup

- Switch the existing `test/scripts` audit and porter cases from `RunScript` to `RunDevtool`; keep
  their exit-code, output, argv, and origin-ref assertions as parity coverage. `RunDevtool` already
  tracks devtool Go inputs for test-cache invalidation.
- Add unit tests in `internal/devtool/backport` (seam-driven: gh, git, clock, filesystem) and
  `internal/devtool/git` for new patch-id/commit/existence helpers.
- Add failing-`gh`/git contract cases where the old shell swallowed or crashed: refs enumeration, merge
  commit walk, patch-id computation, porter `gh pr view` and `git log` failures, and fetch/push
  failures, asserting stderr and exit status (or the named audit `2` where the contract maps it).
- Delete `scripts/backport-audit.sh` and `scripts/open-backport-pr.sh` only after parity passes; add
  corresponding shell-deletion field removals from `changed.go` while keeping test targets, and make
  devtool-source changes select the backport harness tests too.
- Update the owning brain contracts (`specs/ci/auxiliary-workflows.md`, `specs/ci/ci-pipeline.md`,
  `specs/ci/quality-gates.md`, `specs/release/release-branching.md`), the `release` skill runbook
  command names, and the codebase indexes; fold durable clauses into those specs and delete this plan
  when the work lands. Add the changelog fragment.

## Constraints

- No remote mutation on conflict or partial failure; the fragment rename happens only after the PR
  URL exists, and its failure remains exit `4` with the URL printed.
- Truncated expected sets stay fail-closed (`2`), never clean.
- Empty source commits and empty picks are skipped, not debt or conflicts.
- No jq, shell TSV unescaping, or new third-party dependencies in the Go implementation.
