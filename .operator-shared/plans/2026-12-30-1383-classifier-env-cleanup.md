---
description: 'Implementation spec for #1383 slice 7: remove the obsolete DEVTOOL_REPO_ROOT classifier plumbing from PR-review and CodeRabbit commands after classify-changes moves in-process.'
read_if: 'Implementing #1383 cleanup after classify-changes; removing RepoRoot/DEVTOOL_REPO_ROOT from prreview/coderabbit deps, CLI help, tests and docs.'
---

# Remove the classifier `DEVTOOL_REPO_ROOT` plumbing (#1383, slice 7)

Part of [#1380](https://github.com/inoio/agents-sandbox/issues/1380). Depends on slice 6 (`devtool classify-changes`),
which already makes classification in-process; this is a small, mechanical cleanup in its own PR.

## Goal

Delete the repository-root plumbing that existed only to locate `ci/classify-changes.sh` from devtool's PR-review and
CodeRabbit commands. `DEVTOOL_REPO_ROOT` remains required for the launcher and `changed-targets`' Makefile root, but no
longer for classification.

## Contract

- After this slice, `pr-review-state`, `pr-review-record`, `pr-review-resolve`, `pr-review-gate`,
  `coderabbit-allowance`, `request-coderabbit`, `request-coderabbit-review`, `wait-for-checks`, `wait-for-review`,
  `wait-for-greptile`, and `enqueue-pr` do not read `DEVTOOL_REPO_ROOT` and succeed when it is unset (with their other
  required inputs/seams satisfied).
- `changed-files`, `changed-packages`, `changed-targets`, `release-branch`, `backport-audit`, `open-backport-pr`,
  `journeys-summary`, `brain-check`, `rebase-status`, `upstream-drift`, `new-changelog-fragment`, `classify-changes`, and
  the launcher behavior are unchanged; `changed-targets` still resolves its Makefile root from `--make-root` then
  `DEVTOOL_REPO_ROOT`.

## Implementation shape

- In `internal/devtool/prreview/`: remove `RepoRoot` from `Deps`, stop reading/populating it in `DefaultDeps` and
  `withDefaults`, and remove `os` import if now unused. Keep `ClassifyChanges(ctx, deps, paths) (bool, error)` returning
  `(classify.Paths(paths).Code, nil)` from slice 6 and keep the `Classifier` seam for gate tests.
- In `internal/devtool/coderabbit/`: remove `RepoRoot` from `Deps`, stop reading/populating it in `DefaultDeps` and
  `withDefaults`, and stop forwarding it to `prreview.Deps` in `sweep.go`.
- In `cmd/devtool/`: remove the `deps.RepoRoot = getenv("DEVTOOL_REPO_ROOT")` plumbing from `pr_review_state.go`,
  `pr_review_gate.go`, `wait_for_review.go`, `request_coderabbit_review.go`, and `enqueue_pr.go`, and remove the
  corresponding `DEVTOOL_REPO_ROOT  Checkout holding the trusted ci/classify-changes.sh ...` lines from the affected
  help texts (`pr_review_gate.go`, `wait_for_review.go`, `enqueue_pr.go`, `request_coderabbit_review.go`; keep any
  unrelated environment options).
- Update tests: remove `RepoRoot` fields/assertions in `internal/devtool/prreview/*_test.go` and
  `internal/devtool/coderabbit/*_test.go`; remove `repoRoot`/`DEVTOOL_REPO_ROOT` test cases in
  `internal/devtool/prreview/classify_test.go`; remove env-capture expectations (`DEVTOOL_REPO_ROOT` passed/empty) from
  `cmd/devtool/pr_review_state_test.go`, `pr_review_gate_test.go`, `wait_for_review_test.go`, `enqueue_pr_test.go`,
  `request_coderabbit_review_test.go` and update their help snapshots. Keep `changed-targets` tests that exercise
  `DEVTOOL_REPO_ROOT`.

## Wiring and docs

- Update `.operator-shared/index/cmd.md`, `.operator-shared/index/tooling.md`,
  `.operator-shared/specs/ci/quality-gates.md`, `.operator-shared/specs/ci/review-gate.md`,
  `.operator-shared/guides/ai-code-review.md`, `.operator-shared/guides/github-workflow.md` and
  `.operator-shared/specs/testing/shell-script-harnesses.md` where they say classifier-using commands locate
  `ci/classify-changes.sh` under `DEVTOOL_REPO_ROOT`; retain the `DEVTOOL_REPO_ROOT` launcher/`changed-targets` contract.
- Add `changelog.d/<PR>.changed.md` (or extend the slice 6 entry only if both land in one PR; separate PRs need their
  own fragment).

## Tests and acceptance

- `go test ./internal/devtool/prreview ./internal/devtool/coderabbit ./cmd/devtool ./test/scripts -run 'TestReviewGate|TestPrReview|TestCoderabbit|TestRequestCoderabbit|TestWaitForReview|TestEnqueuePr|TestChangedTargets'`
- `make check`
- Grep confirms no `RepoRoot`/`DEVTOOL_REPO_ROOT` remains in `internal/devtool/prreview`, `internal/devtool/coderabbit`
  or the classifier-era help text of `cmd/devtool/*_*.go`.

## Non-goals

- Removing or changing `DEVTOOL_REPO_ROOT` for the launcher or `changed-targets`.
- Re-splitting classifier logic or changing classification results.
- Porting the bash base-SHA resolver (later ported in `devtool event-base`).
