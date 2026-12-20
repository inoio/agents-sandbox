# CodeRabbit review sweep Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add a cron-friendly script that uses a free CodeRabbit hourly allowance to trigger one review on an open pull request that has no CodeRabbit review at its head.

**Architecture:** `scripts/request-coderabbit-review.sh` is a single stateless pass: ask `coderabbit-allowance.sh` whether the hour is free, filter open pull requests through the repository's CodeRabbit trigger filters and review policy, select at most one candidate, and add `review-ready` (unlabelled) or comment `@coderabbitai review` (already labelled). It is mechanism-agnostic; a host cron/systemd timer running as the maintainer's `gh` login is the intended caller.

**Tech Stack:** Bash 3.2/BSD-portable shell, `gh`, `jq`, `ci/classify-changes.sh`, Go test harness in `test/scripts/`.

**Spec:** Design approved in conversation 2026-12-20; the Design and Global Constraints sections below are the design of record.

## Global Constraints

- One trigger per run, only when `scripts/coderabbit-allowance.sh` exits 0 (free). Spent (exit 3) is a no-op exit 0; any other failure exits 1 without writing.
- Unlabelled candidates are triggered by adding the `review-ready` label so `.coderabbit.yaml`'s `base_branches` / `ignore_usernames` / draft filters apply. Already-labelled candidates are triggered by commenting `@coderabbitai review`.
- Default settle window is 900 seconds, overridable by `REQUEST_CODERABBIT_REVIEW_SETTLE_SECONDS`. Allowance script is overridable by `REQUEST_CODERABBIT_REVIEW_ALLOWANCE` (test seam).
- Filters mirror `.coderabbit.yaml` today: skip drafts, `dependabot[bot]`, `github-actions[bot]`, bases other than `main` or `release/*`, `review-churn` PRs, and trivial PRs (`ci/classify-changes.sh` prints `code=false`).
- A CodeRabbit review counts only at the exact head commit: login `coderabbitai[bot]`, non-empty body or state `APPROVED`, `commit_id == head`.
- Skip a PR with a pending CodeRabbit check-run, or a pull-request trigger (comment matching `@coderabbitai (full )?review`, or `review-ready` label add) newer than max(head commit time, now-3600s). A trigger older than an hour is retryable, so a rate-limited round does not park the PR forever.
- Selection order: labelled candidates before unlabelled, then oldest head commit, then PR number ascending. Re-read the head before writing; if it moved, print a nothing line and exit 0 without triggering.
- Script must pass `make shellcheck` and `make shell-portability` (bash 3.2/BSD-safe). `make fmt`/`make lint` are the Go gates.

## Review Focus

- Allowance failure: allowance printed an error or exited neither 0 nor 3 — script exits 1 and triggers nothing; spent exits 0 with the allowance line.
- Head movement: a push between selection and write — no trigger is written; the next run picks up the new head after the settle window.
- Wrong review evidence: an empty-bodied `COMMENTED` CodeRabbit review or a review at an older commit must not count as a head review; an `APPROVED` review at head must.
- Trigger/staleness edges: a pending CodeRabbit check or a request after the head must skip; a request older than an hour must be retryable.
- Filter/selection: draft, bot author, non-main/release base, `review-churn`, and trivial PRs are never triggered; a labelled candidate wins over an unlabelled one and an older head wins over a newer one.

---

### Task 1: Sweep script, fake-gh test harness, and tests

**Files:**
- Create: `scripts/request-coderabbit-review.sh`
- Create: `test/scripts/request_coderabbit_review_test.go`
- Modify: `test/scripts/helpers_test.go` (dispatch the new fake gh handler)
- Modify: `Makefile` (add `request-coderabbit-review-test` to `.PHONY`, define target, add to `all`)
- Modify: `scripts/changed-targets.sh`, `test/scripts/changed_targets_test.go`

**Interfaces:**
- Consumes: `scripts/coderabbit-allowance.sh` (`REQUEST_CODERABBIT_REVIEW_ALLOWANCE` override), `ci/classify-changes.sh`, `gh`, `jq`.
- Produces: `scripts/request-coderabbit-review.sh [--dry-run]`, `-h`/`--help`.
  - stdout lines (all prefixed `request-coderabbit-review: `):
    - `nothing - <allowance line>` when spent (exit 0);
    - `nothing - no pull request needs a CodeRabbit review` (exit 0);
    - `nothing - PR #<n> head moved before trigger` (exit 0);
    - `PR #<n> - labelled review-ready` / `PR #<n> - commented @coderabbitai review`; `--dry-run` replaces the verb with `would label review-ready` / `would comment @coderabbitai review` (exit 0).
  - stderr error prefix `request-coderabbit-review: `, exit 1 on any read/write failure; exit 2 on usage error.
- Test fake gh in `test/scripts/request_coderabbit_review_test.go` activates only when `REQUEST_CODERABBIT_REVIEW_FAKE_GH` names its data directory. It serves: `pr list`, `api repos/{owner}/{repo}/pulls/<n>/reviews` (with `--paginate`), `api repos/{owner}/{repo}/pulls/<n>/files` (with `--paginate --slurp`), `api repos/{owner}/{repo}/commits/<sha>` (`.commit.committer.date`), `api repos/{owner}/{repo}/issues/<n>/comments`, `api repos/{owner}/{repo}/issues/<n>/events`, `pr view <n> --json statusCheckRollup`, `pr view <n> --json headRefOid`, `pr edit <n> --add-label review-ready`, and `pr comment <n> --body @coderabbitai review`; unexpected calls fail the fake. Tests write a temp allowance stub that prints `coderabbit-allowance: free - request CodeRabbit` (exit 0) or `coderabbit-allowance: spent until ...` (exit 3) or fails (exit 1), and record writes through `GH_ARGV`.

- [ ] **Step 1: Write failing tests** in `test/scripts/request_coderabbit_review_test.go` (`TestRequestCoderabbitReview`), with harness helpers modeled on `coderabbit_allowance_test.go`:
  - allowance spent prints `nothing - coderabbit-allowance: spent until` and exits 0 with no gh writes;
  - allowance read failure prints error and exits 1;
  - no eligible PRs prints `nothing - no pull request needs a CodeRabbit review`;
  - skips draft, bot author (`dependabot[bot]`, `github-actions[bot]`), base `feat/x`, `review-churn` label, trivial file list (`docs/*.md`), and head within settle window;
  - skips PR with CodeRabbit non-empty body or `APPROVED` review at head; does not skip empty-bodied `COMMENTED` or older-commit review;
  - skips pending CodeRabbit check and a `review-ready` label event or `@coderabbitai review` comment newer than head within the hour; retries a request older than an hour;
  - unlabelled eligible PR gets `pr edit <n> --add-label review-ready`; labelled eligible PR gets `pr comment <n> --body @coderabbitai review`;
  - selection prefers labelled over unlabelled, then older head commit, then lower PR number;
  - `--dry-run` prints `would label`/`would comment` and performs no write;
  - head moved between selection and write prints `nothing - PR #<n> head moved before trigger` and performs no write;
  - usage errors (`--bogus`) exit 2; open list of 1000 rows exits 1.
- [ ] **Step 2: Run the focused tests and verify they fail** on the missing script:
  `CGO_ENABLED=1 go test -tags microsandbox_ffi_path -count=1 ./test/scripts/ -run TestRequestCoderabbitReview`
  Expected: FAIL, script not found / unexpected usage.
- [ ] **Step 3: Implement `scripts/request-coderabbit-review.sh`** matching the interfaces and Global Constraints above. Use temp files with a trap for review/file pages; check `jq` presence; validate settle seconds as non-negative integer; paginate open PR list with `--limit 1000` and fail at `length >= 1000`; convert commit dates through `jq` `fromdateiso8601` (no GNU-only `date -d`). Keep comments concise, stating contracts.
- [ ] **Step 4: Wire the fake gh and test target.** Add the `requestCoderabbitReviewFakeGh` dispatch in `test/scripts/helpers_test.go`; add the Makefile target
  `request-coderabbit-review-test: CGO_ENABLED=1 go test -tags $(NO_EMBEDDED_FFI_TAG) -count=1 ./test/scripts/ -run TestRequestCoderabbitReview`
  (plus `.PHONY` and `all`); add `scripts/request-coderabbit-review.sh|test/scripts/request_coderabbit_review_test.go` mapping to `request-coderabbit-review-test` in `scripts/changed-targets.sh` and matching cases in `test/scripts/changed_targets_test.go`.
- [ ] **Step 5: Run focused and wiring tests.**
  Run: `make request-coderabbit-review-test changed-targets-test shellcheck shell-portability`
  Expected: all PASS; `git status --short` shows only intended files.
- [ ] **Step 6: Commit** the script, tests, fake, Makefile, and changed-targets files with `"add CodeRabbit review sweep script"`.

---

### Task 2: Documentation and changelog

**Files:**
- Modify: `.operator-shared/guides/ai-code-review.md`
- Modify: `.operator-shared/catalog.md` (update the guide's Read If if needed; remove this plan entry when deleting the plan at landing)
- Create: `changelog.d/<PR-number>.changed.md` after opening the PR

- [ ] **Step 1: Document the sweep** in `.operator-shared/guides/ai-code-review.md`: a short "Automated top-up" under `## Order and budget` (or `## Review rounds`) naming `scripts/request-coderabbit-review.sh`, its filters/settle window/one-trigger behaviour, the `REQUEST_CODERABBIT_REVIEW_*` knobs, that `--dry-run` previews, and a cron example (`*/10 * * * * cd <checkout> && scripts/request-coderabbit-review.sh`) noting it must run as the maintainer `gh` login (not a GitHub Actions token). State that the loop remains free to request directly when the allowance is free.
- [ ] **Step 2: Open the PR** (push branch, `gh pr create`), then create the changelog fragment with `scripts/new-changelog-fragment.sh changed "Add a cron-friendly CodeRabbit review sweep script that uses a free hourly allowance for one PR lacking a review at its head" <PR-number>`; commit and push it. Delete this plan file once its durable clauses are in the guide, and update the catalog accordingly (`make brain-check`).
- [ ] **Step 3: Verify** with `make check-local-changes` (or `make check` before finalizing) and `make brain-check`; expected PASS.

---
