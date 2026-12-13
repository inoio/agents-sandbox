# PR review gate and loop protocols — implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** make a non-trivial pull request unenqueueable without a review at its current content, from CodeRabbit, Greptile, a delegated reviewer, or a human; and give the PR feedback loop a churn protocol that replaces a recurring finding class or hands the PR to a human.

**Architecture:** one read-only verdict script, `scripts/pr-review-gate.sh`, implements the gate's clauses from GitHub state and a local git content check; `scripts/enqueue-pr.sh` calls it as a preflight. Review knowledge moves out of the orchestration skill into `.operator-shared/guides/ai-code-review.md`, which any actor can read, while `handle-pr-feedback/SKILL.md` keeps only the batch loop and the churn protocol.

**Tech Stack:** bash with `set -euo pipefail`, `gh`, `jq`, `git`, `ci/classify-changes.sh`, `scripts/pr-review-state.sh`; Go test harnesses under `test/scripts` with a re-executed fake `gh` and go-git fixtures.

**Spec:** `.operator-shared/plans/2026-12-13-pr-review-requirement.md` (gate) and `.operator-shared/plans/2026-12-13-review-churn-protocol.md` (churn).

## Global Constraints

- Bash: `set -euo pipefail`, `shellcheck` clean (`make shellcheck`), no new external dependency beyond `gh`, `jq`, `git`.
- The gate is read-only: it reads GitHub and git, never posts, labels, pushes, or enqueues.
- Exit codes: `0` pass, `1` fail, `2` usage. A read failure is a fail with its own clause, never a pass.
- Trivial means `ci/classify-changes.sh` prints `code=false`; no second definition of "not code".
- Accepted review sources: `coderabbitai[bot]`, `greptile-apps[bot]`, a review carrying a `review-record` marker, or a review by an account other than the repository owner. A review by the owner account without a marker is a reply, not a record.
- Hosted sources: CodeRabbit, Greptile, or a human review. A delegated record is not hosted.
- High-risk paths: `internal/sandbox/envsecret/`, `internal/sandbox/secretbinding/`, `internal/sandbox/network/`, `internal/projectguard/`, `internal/projecttrust/`, `internal/sandbox/mounts/`, `internal/sandbox/image/`, `internal/upgrade/`, `internal/atomicwrite/`, `internal/sandbox/state/`.
- Every new script gets a Go test harness under `test/scripts/<unit>_test.go`, per `AGENTS.md`.
- `make check` green before finalizing; a `changelog.d/<pr>.chore.md` fragment is required (`scripts/` and `.agents/skills/` are production).
- Docs go in `.operator-shared/`; plans there too, never `docs/superpowers/`.

## Review Focus

1. **Gate run outside a git checkout** — must fail with "not a git checkout", not pass.
2. **Stacked base** — the base branch is another PR's branch; a pure retarget must not demand a fresh review.
3. **More than 100 review threads** — `pr-review-state.sh` pages to completion; a truncated read must fail, never report zero unresolved.
4. **Human review vs owner-account reply** — a reviewer account other than the owner counts; an owner-account `COMMENTED` reply does not.
5. **Unfetchable reviewed commit** (fork PR, deleted branch) — fails closed with the fetch reason.
6. **Conflicted PR / unreadable diff** — fails as a read error; enqueue refuses a conflict before the gate anyway.
7. **High-risk path on either side of a rename or delete** — the path list matches the changed-file list, so a deleted `internal/sandbox/network/x.go` still requires a hosted review.

---

### Task 1: The gate script — trivial exemption, sources, head equality

**Files:**
- Create: `scripts/pr-review-gate.sh`
- Create: `test/scripts/pr_review_gate_test.go`
- Modify: `test/scripts/main_test.go` only if the fake `gh` handler needs a new canned route

**Interfaces:**
- Produces: `pr-review-gate.sh <PR>`; stdout lines `review-gate: PR #<n>: pass (<detail>)` or `review-gate: PR #<n>: fail (<clause>)` followed by `review-gate: PR #<n>: next: <action>`; exit `0|1|2`.
- Clause strings, stable for tests and for `enqueue-pr.sh`: `trivial`, `no-review`, `review-not-at-head`, `unresolved-threads`, `hosted-review-required`, `review-read-failed`.

- [ ] **Step 1: Write the failing tests**

In `test/scripts/pr_review_gate_test.go`, a harness that seeds the fake `gh` routes (`repos/{owner}/{repo}` → `{"owner":{"login":"inoio"}}`, `pulls/<n>/reviews` → a JSON array, `pr diff <n> --name-only` → a path list) and runs `repositoryScript(t, "pr-review-gate.sh")` in a `gittest.New` repo. Cases:
`a trivial docs-only PR passes without a review`, `a non-trivial PR without a review fails`, `a CodeRabbit review at the head passes`, `an owner-account COMMENTED review without a marker does not count`, `an unreadable review list fails`, `an unreadable changed-file list fails`, `running outside a git checkout fails`.

Assert exit status and the exact stdout lines above.

- [ ] **Step 2: Run the tests and verify they fail**

Run: `go test ./test/scripts -run TestReviewGate -v`
Expected: FAIL, `pr-review-gate.sh` missing.

- [ ] **Step 3: Implement the script to the interface**

`usage`/`usage_error`, temp dir with a trap, `owner_login`, `changed_files` (via `gh pr diff <n> --name-only` into a temp file, then `ci/classify-changes.sh` to read `code=`), `reviews` (`gh api "repos/{owner}/{repo}/pulls/<n>/reviews" --paginate --slurp | jq '[.[][]]'`), and a `source_of` function returning `coderabbit|greptile|delegated|human|none` from `.user.login` and the `review-record` marker. Head equality is `.commit_id == .headRefOid` for now.

- [ ] **Step 4: Run the tests and verify they pass**

Run: `go test ./test/scripts -run TestReviewGate -v` and `make shellcheck`
Expected: PASS, shellcheck clean.

- [ ] **Step 5: Commit**

```bash
git add scripts/pr-review-gate.sh test/scripts/pr_review_gate_test.go
git commit -m "feat(scripts): gate a PR on a review at its head"
```

### Task 2: Freshness by content, and unresolved threads

**Files:**
- Modify: `scripts/pr-review-gate.sh`
- Modify: `test/scripts/pr_review_gate_test.go`

**Interfaces:**
- Consumes: Task 1's `source_of` and clause strings.
- Produces: `review_at_content <base> <commit> <head>` and `unresolved_thread_count <PR>`; the `review-not-at-head` and `unresolved-threads` clauses become reachable.

- [ ] **Step 1: Write the failing tests**

Cases: `a later fix commit invalidates the review`, `an update-branch merge after the review keeps it valid`, `a rebase that preserves content keeps it valid`, `a stacked base resolves locally, not from origin`, `a reviewed commit that cannot be resolved fails closed`, `an unresolved thread fails`, `a fully resolved thread set passes`, `an unparsable snapshot fails closed`. Build the git cases with `gittest.New`: commit A, review at A, then either commit B, a merge of `main` into the branch, or a local base branch.

- [ ] **Step 2: Run the tests and verify they fail**

Run: `go test ./test/scripts -run TestReviewGate -v`
Expected: FAIL on the four new cases.

- [ ] **Step 3: Implement both clauses**

`review_at_content` resolves the base ref in order `refs/remotes/origin/<base>`, `<base>`; missing reviewed commit → `git fetch --quiet origin <sha>`, still missing → fail with `review-not-at-head` and the reason. Compare `git diff --binary "$(git merge-base <base> <commit>)" <commit> | sha256sum` for the review's commit and the head. `unresolved_thread_count` parses the path from `scripts/pr-review-state.sh "$pr"`'s `snapshot: ` line, then `jq '.pulls[0].unresolved_thread_count'`; a missing or unparsable snapshot fails as `review-read-failed`.

- [ ] **Step 4: Run the tests and verify they pass**

Run: `go test ./test/scripts -run TestReviewGate -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add scripts/pr-review-gate.sh test/scripts/pr_review_gate_test.go
git commit -m "feat(scripts): compare a review's content and require resolved threads"
```

### Task 3: The hosted-review clause for high-risk paths

**Files:**
- Modify: `scripts/pr-review-gate.sh`
- Modify: `test/scripts/pr_review_gate_test.go`

**Interfaces:**
- Produces: `requires_hosted_review <changed-files>`; the `hosted-review-required` clause.

- [ ] **Step 1: Write the failing tests**

Cases: `a delegated record on a high-risk path fails`, `a CodeRabbit review on a high-risk path passes`, `a human review on a high-risk path passes`, `a delegated record on an ordinary path passes`, `a deleted high-risk path still requires hosted`.

- [ ] **Step 2: Run the tests and verify they fail**

Run: `go test ./test/scripts -run TestReviewGate -v`
Expected: FAIL on the high-risk cases.

- [ ] **Step 3: Implement the path list and the clause**

A single array in the script, matched with `grep -qE`, applied to the changed-file list from Task 1; the clause fires after a review-at-content exists but none of the counting reviews is hosted.

- [ ] **Step 4: Run the tests and verify they pass**

Run: `go test ./test/scripts -run TestReviewGate -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add scripts/pr-review-gate.sh test/scripts/pr_review_gate_test.go
git commit -m "feat(scripts): require a hosted review for high-risk paths"
```

### Task 4: The enqueue preflight

**Files:**
- Modify: `scripts/enqueue-pr.sh`
- Modify: `test/scripts/enqueue_pr_test.go`

**Interfaces:**
- Consumes: `pr-review-gate.sh <PR>` and its stdout/exit status.

- [ ] **Step 1: Write the failing tests**

Cases: `an unreviewed non-trivial PR is refused`, `a reviewed PR is enqueued`, `the gate runs after the review-decision preflight` (assert order through the recorded `gh`/gate argv), `a gate read failure refuses`.

- [ ] **Step 2: Run the tests and verify they fail**

Run: `go test ./test/scripts -run TestEnqueuePr -v`
Expected: FAIL on the new cases.

- [ ] **Step 3: Call the gate**

A `refuse_if_unreviewed` function placed after `refuse_if_changes_requested`, calling `"$script_dir/pr-review-gate.sh" "$pr"` and printing the script's two lines on failure. Extend the header comment: the preflight now also refuses a non-trivial PR without a review at its content, and stays a preflight, not a queue guarantee.

- [ ] **Step 4: Run the tests and verify they pass**

Run: `go test ./test/scripts -run TestEnqueuePr -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add scripts/enqueue-pr.sh test/scripts/enqueue_pr_test.go
git commit -m "feat(scripts): refuse an unreviewed non-trivial PR at enqueue"
```

### Task 5: The review reference moves to the guide

**Files:**
- Modify: `.operator-shared/guides/ai-code-review.md`
- Modify: `.operator-shared/guides/github-workflow.md`
- Modify: `AGENTS.md`

**Interfaces:**
- Produces: the guide section the skill and `AGENTS.md` link to; every review fact has exactly one home here.

- [ ] **Step 1: Rewrite the guide**

Sections, in order: **Sources** (a table: CodeRabbit — `review-ready` label or `@coderabbitai review`, advisory, hourly cap, observed "next review in N minutes"; Greptile — `@greptileai`, billable per run, monthly cap in practice, summary comment not a review; delegated — `correctness-review` on `reviewer-senior` plus a Spec-completeness pass on `reviewer`, unbounded; human); **Order and budget** (CodeRabbit first, fall through to Greptile on a rate-limit reply instead of waiting, at most one Greptile request per PR per batch, never request while one is running); **Records** (the two markers, head-only adoption, the owner-account rule, what does not count); **The gate** (run `scripts/pr-review-gate.sh <n>`, the four clauses, trivial via `ci/classify-changes.sh`, the high-risk list, preflight-not-guarantee); **Pre-push vs gate reviews** (the implementer's own round is authoring; it is a record only when it reviewed the pushed head); **Review rounds** (the existing head-binding, ask-once, don't-push-during, stacked rules — moved here from the skill); **Recurring findings** (one paragraph: when successive rounds return one class, replace or narrow the mechanism, do not add a case; the protocol is in the skill).

Record the harness mapping: `reviewer-large` in repo docs means `reviewer-senior` here.

- [ ] **Step 2: Point the merge guide at the gate**

In `github-workflow.md`'s enqueue preflight bullet, add the gate clause and link the review guide instead of restating it.

- [ ] **Step 3: One clause in `AGENTS.md`**

In the finalize paragraph: obtain a review; a non-trivial PR is refused without one, and `scripts/pr-review-gate.sh` names what is missing.

- [ ] **Step 4: Verify**

Run: `make check-docs` and `./scripts/brain-check.sh`
Expected: PASS, no dangling link, catalog budgets respected.

- [ ] **Step 5: Commit**

```bash
git add .operator-shared/guides/ai-code-review.md .operator-shared/guides/github-workflow.md AGENTS.md
git commit -m "docs(review): make the review guide the reference for obtaining and gating reviews"
```

### Task 6: The skill keeps orchestration and gains the churn protocol

**Files:**
- Modify: `.agents/skills/handle-pr-feedback/SKILL.md`
- Modify: `.operator-shared/guides/ai-code-review.md` (only if a cross-reference is missing)

**Interfaces:**
- Consumes: the guide's sources, records, and gate sections; `scripts/pr-review-gate.sh`; the `review-churn` label.

- [ ] **Step 1: Cut the review mechanics**

Delete the review-round paragraph that the guide now owns; replace it with one line: rounds and records follow `.operator-shared/guides/ai-code-review.md`.

- [ ] **Step 2: Add the churn protocol**

A **Review churn** section carrying: the detection snippet (`gh api .../comments --paginate --slurp` grouped by path on `pull_request_review_id`, fires at `rounds >= 6` on one path, or on a finding that supersedes an earlier fix), the four questions, the deletion bar, the four verdicts (`continue`, `simplify`, `defer`, `park`), the marker `<!-- review-churn:check head=<sha> verdict=<v> path=<p> -->`, the `review-churn` label rule, and the park comment. Verdicts and templates are in `.operator-shared/plans/2026-12-13-review-churn-protocol.md`; the section states them, the plan is not cited.

- [ ] **Step 3: Add the defer branch and the batch filter**

Out-of-scope findings: eligibility, one issue per root cause, max three, `--label <category> --label needs-triage`, reply and resolve. Batch selection skips a PR labelled `review-churn` unless the user named it. The label is created once by a maintainer, outside this change:

```sh
gh label create review-churn --description "Parked: review churn; a human must choose the approach" --color B60205
```

The skill never creates it; when it is absent, post the park comment and report that the label is missing.

- [ ] **Step 4: Call the gate before enqueue**

One line in the landing paragraph: run `scripts/pr-review-gate.sh <n>` before asking to land; on failure, obtain what it names.

- [ ] **Step 5: Verify**

Run: `make check-docs`, `./scripts/brain-check.sh`, and read the skill top to bottom for a stated fact that now lives in two places.
Expected: PASS, no duplicated mechanics.

- [ ] **Step 6: Commit**

```bash
git add .agents/skills/handle-pr-feedback/SKILL.md .operator-shared/guides/ai-code-review.md
git commit -m "docs(skill): keep handle-pr-feedback to orchestration and add the churn protocol"
```

### Task 7: Changelog fragments and the full gate

**Files:**
- Create: `changelog.d/<pr>.chore.md`

- [ ] **Step 1: Create the fragment**

Run: `scripts/new-changelog-fragment.sh chore "Gate a non-trivial PR on a review at its content and add the loop's churn protocol"`
Rename to the PR number once it exists; the slug check fails otherwise.

- [ ] **Step 2: Run the full gate**

Run: `make check`
Expected: PASS. On an unformatted file, run `make fmt` and re-run.

- [ ] **Step 3: Commit**

```bash
git add changelog.d/
git commit -m "chore(changelog): add the review gate fragment"
```
