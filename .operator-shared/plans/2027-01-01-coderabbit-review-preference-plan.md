# CodeRabbit Review Preference Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Rank `request-coderabbit-review` candidates by a bounded preference score before the existing tie-breakers.

**Architecture:** Add a pure scoring/contribution file in `internal/devtool/coderabbit`, store each candidate's stack depth and score during the existing sweep, and read PR contributions via GitHub's compare API with neutral fallback on failure. Ordering remains in `sortEligible`.

**Tech Stack:** Go, existing `gh.Runner` and `sweepFake` seams.

**Spec:** `.operator-shared/plans/2027-01-01-coderabbit-review-preference.md`

## Global Constraints

- Eligibility, allowance, label/comment trigger, and settle-window behavior stay unchanged.
- No new persistence or local cache.
- Preference read failures degrade the affected components to 0; they never fail the pass.
- Existing tie-breakers remain oldest head, then lowest PR number, after `review-ready` and score.
- New production identifiers are clear, non-abbreviated, and follow existing `sweep*` naming.

## Review Focus

- Compare API failure or malformed JSON: score components become neutral and the request still proceeds.
- Pure rebase with identical contribution: semantic −3 and diff 0, not a large diff from upstream commits.
- Broken stack chain or cycle: depth capped at 3, no hang.
- Test-only plus docs change: functional 0, even though the existing code classifier accepts tests as eligible.
- Unreachable historical reviewed head: neutral preference, not a pass failure.
- Equal scores: oldest head, then lowest number still decide.

---

### Task 1: Pure preference score, stack depth, and contribution comparison

**Files:**
- Create: `internal/devtool/coderabbit/preference.go`
- Test: `internal/devtool/coderabbit/preference_test.go`

**Interfaces:**
- Consumes: `gh.Runner`, existing `sweepBaseAllowsLabel`, `firstLine`, `commandErrorText`.
- Produces:
  - `type sweepScore struct { stack int; functional int; semantic int; diff int }`
  - `func (score sweepScore) total() int`
  - `func (score sweepScore) breakdown() string` → `"stack -2, functional +4, semantic +3, diff +2"` (stack uses plain `%d`, others `%+d`)
  - `func stackDepth(base string, openBases map[string]string) int`
  - `func isTestPath(path string) bool`
  - `func functionalPaths(paths []string) []string`
  - `func stackScore(depth int) int`, `functionalScore(functional bool) int`, `semanticScore(semantic bool) int`, `diffSizeScore(lines int) int`
  - `type sweepContribution struct { totalLines int; files map[string]sweepFileContribution }`, `type sweepFileContribution struct { fingerprint string; lines int }`
  - `func compareContribution(ctx context.Context, runner gh.Runner, base, head string) (sweepContribution, error)`
  - `func (current sweepContribution) changedSince(previous sweepContribution) (lines int, semantic bool)`

- [ ] **Step 1: Write failing tests** in `preference_test.go`:
  - `TestStackDepth`: `main` → 0, `release/1.2` → 0, branch based on `main` → 1, two levels → 2, four levels → 3, missing base → 3, cycle → 3.
  - `TestScoreBuckets`: stack depths 0/1/2/3/9 → 0/−2/−4/−6/−6; functional false/true → 0/+4; semantic false/true → −3/+3; diff lines 0/1/4/5/19/20/99/100 → 0/1/1/2/2/3/3/4; total and breakdown exact string.
  - `TestFunctionalPaths`: `_test.go`, `test/`, `tests/`, `testdata/`, `foo.test.ts`, `foo.spec.ts` are test paths; `internal/devtool/coderabbit/sweep.go` is functional.
  - `TestCompareContributionChangedSince`: identical files/patches → `0, false`; one changed file patch → that file's current `additions+deletions`, `true`; added file → its lines, `true`; changed file set → `true`.
  - `TestCompareContributionAPI`: fake runner receives `api repos/{owner}/{repo}/compare/main...head`; parses `files[].filename/status/additions/deletions/patch`; returns error on runner failure and malformed JSON.

- [ ] **Step 2: Run tests**

Run: `go test ./internal/devtool/coderabbit -run 'TestStackDepth|TestScoreBuckets|TestFunctionalPaths|TestCompareContribution'`

Expected: FAIL to compile; identifiers missing.

- [ ] **Step 3: Implement `preference.go`**

Constants: stack cap 3 with −2 per level; functional +4; semantic ±3; diff buckets `>=100`, `>=20`, `>=5`, `>=1`. `stackDepth` follows `openBases[base]` with a visited set, returns 3 when the chain leaves `main`/`release/*` without a mapping or cycles. `compareContribution` calls `runner.Run(ctx, "api", fmt.Sprintf("repos/{owner}/{repo}/compare/%s...%s", base, head))`, decodes `files`, fingerprints by filename plus status plus patch, and sums `additions+deletions` per file. `changedSince` compares file maps and fingerprints, summing current lines of new or changed files.

- [ ] **Step 4: Run tests**

Run: same command as Step 2. Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/devtool/coderabbit/preference.go internal/devtool/coderabbit/preference_test.go
git commit -m "add CodeRabbit review preference scoring"
```

---

### Task 2: Wire preference into candidate discovery, evaluation, and ordering

**Files:**
- Modify: `internal/devtool/coderabbit/sweep.go`
- Test: `internal/devtool/coderabbit/sweep_test.go`

**Interfaces:**
- Consumes: Task 1 types/functions.
- Produces:
  - `sweepPullRequest.BaseRefName` and open-PR `headRefName → baseRefName` map feed `stackDepth`; `sweepCandidate` gains `depth int`, `lastReviewedHead string`, `score sweepScore`.
  - `func latestReviewedHead(reviews []gh.Review, comments []gh.IssueComment) string` — latest qualifying CodeRabbit review (`body` non-empty or `APPROVED`) or summary comment commit by timestamp; `""` when none.
  - `func (r *sweepRun) classification(candidate *sweepCandidate) (hasCode bool, functional bool, code int)` replacing `classifyChangedFiles`'s single bool (update its direct tests).
  - `func (r *sweepRun) fillPreference(candidate *sweepCandidate, functional bool)` sets semantic/diff/functional components and total score; compare failures leave semantic/diff at 0.
  - `sortEligible`: ready, then total score descending, then `headEpoch` ascending, then `number` ascending.

- [ ] **Step 1: Extend `sweepFake` and harness**

Add `compareRaw map[string]string` keyed `base...head`; `handleAPI` returns it for paths prefixed `repos/{owner}/{repo}/compare/` (missing key returns `{}`); add `setCompare(base, head string, payload any)` helper and expose compare read errors through existing `readErrors`.

- [ ] **Step 2: Write failing tests**
  - Discovery computes depth from open PR chains, including an ineligible/draft lower PR; missing/cyclic base gives depth 3.
  - Pure scoring test: standalone lower-stack functional PR outranks a deeper test-only PR; a higher-scoring unlabelled PR does not beat a lower-scoring `review-ready` PR; equal scores use oldest head then lowest number.
  - Functional: fixture files `internal/foo_test.go` plus `docs/guide.md` → functional 0; `internal/foo.go` → functional 4.
  - Semantic/diff: prior reviewed head plus identical compare contribution → semantic −3, diff 0; changed contribution adds semantic +3 and the changed-file line bucket; never-reviewed PR gets semantic +3 and full diff bucket.
  - Neutral fallback: compare error on either contribution leaves semantic/diff 0 and still requests the review.
  - Historical reviewed head comes from the newest CodeRabbit review or summary comment, not a non-CodeRabbit review.

- [ ] **Step 3: Run tests**

Run: `go test ./internal/devtool/coderabbit -run 'TestRequestCoderabbitReview'`

Expected: FAIL on new preference ordering and score fields.

- [ ] **Step 4: Implement the sweep wiring**

During discovery, build `openBases` from every open PR and set `candidate.depth`. In evaluation, keep eligibility fail-fast reads; retain reviews/comments and set `lastReviewedHead = latestReviewedHead(reviews, comments)`. Replace the bool-only classification return with `(hasCode, functional, code)`, excluding test paths for `functional`. After eligibility passes calls, call `fillPreference`: stack component from depth, functional from classification, read current contribution with base `BaseRefName` and head; if `lastReviewedHead != ""` read previous contribution, else treat as semantic with current total lines. Sort by ready, score total descending, old tie-breakers unchanged. Do not let compare errors return nonzero.

- [ ] **Step 5: Run tests**

Run: same command as Step 3. Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add internal/devtool/coderabbit/sweep.go internal/devtool/coderabbit/sweep_test.go
git commit -m "rank CodeRabbit review candidates by preference score"
```

---

### Task 3: Show score breakdown in `--list` and document behavior

**Files:**
- Modify: `internal/devtool/coderabbit/sweep.go`
- Modify: `.operator-shared/guides/ai-code-review.md`
- Test: `internal/devtool/coderabbit/sweep_test.go`

**Interfaces:**
- Consumes: Task 1 `breakdown()`, Task 2 `sweepCandidate.score`.
- Produces: `--list` line `PR #<n>: would <action> (score <total>: stack <n>, functional <+n>, semantic <+n>, diff <+n>)`; non-list output unchanged.

- [ ] **Step 1: Update the list test expectation**

Existing `TestRequestCoderabbitReviewOrderingAndOutput` list case expects the suffix for each PR using its computed score; add one test asserting a score-ordered list shows higher-score PR first and includes its breakdown.

- [ ] **Step 2: Run list tests**

Run: `go test ./internal/devtool/coderabbit -run 'TestRequestCoderabbitReviewOrderingAndOutput'`

Expected: FAIL on the old line format.

- [ ] **Step 3: Update `--list` formatting and guide**

Append `fmt.Sprintf(" (score %d: %s)", candidate.score.total(), candidate.score.breakdown())` to the two list messages. In `guides/ai-code-review.md` automated top-up paragraph, replace the preference sentence with: labelled PRs first, then preference score (lower stack depth, functional changes, semantic changes, larger diff since last review), then oldest head, then lowest PR number.

- [ ] **Step 4: Format, test, document check**

Run: `make fmt && go test ./internal/devtool/coderabbit ./cmd/devtool -run 'RequestCoderabbit' && make check-docs`

Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/devtool/coderabbit/sweep.go internal/devtool/coderabbit/sweep_test.go .operator-shared/guides/ai-code-review.md
git commit -m "show preference score in review request list"
```

Finalization after the PR number is known: add `changelog.d/<PR-number>.changed.md` describing preference-ordered review requests, and remove the design/plan files and catalog entries per the brain maintenance guide.
