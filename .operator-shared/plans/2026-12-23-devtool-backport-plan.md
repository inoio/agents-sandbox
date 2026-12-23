# Devtool Backport Port Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Port `scripts/backport-audit.sh` and `scripts/open-backport-pr.sh` to `devtool backport-audit` and `devtool open-backport-pr` with shared git/backport helpers, workflow wiring, and the existing `test/scripts` harnesses as the parity oracle.

**Architecture:** `internal/devtool/git` gains patch-id, commit-list, and merge-commit-existence helpers over its command seam plus a stdin-capable command seam. A new `internal/devtool/backport` package owns audit/porter domain logic, gh invocation, marker matching, and formatting; `cmd/devtool` only parses args/env/help and dispatches. The workflow calls `./scripts/devtool.sh` directly, and the old shell scripts are deleted only after the migrated harness passes.

**Tech Stack:** Go 1.27 stdlib (`encoding/json`, `os/exec`, `time`), existing `internal/devtool/{git,release}`, `test/scripts` fake-gh harness, GitHub Actions `actions/setup-go`.

**Spec:** `/workspace/spec--1381-devtool-backport/.operator-shared/plans/2026-12-23-devtool-backport-port.md`

## Global Constraints

- Preserve the exact env knobs: `BACKPORT_AUDIT_REPO`, `BACKPORT_AUDIT_DEFAULT_BRANCH`, `BACKPORT_AUDIT_LABEL`, `BACKPORT_AUDIT_GRACE_SECONDS`, `BACKPORT_AUDIT_NOW`, `BACKPORT_AUDIT_PAGE_LIMIT`; `BACKPORT_REPO`, `BACKPORT_RELEASE_BRANCH`, `BACKPORT_BRANCH_PREFIX`, `BACKPORT_TRACKER_ISSUE`.
- No `--jq` on audit list/JSON `gh` calls; decode raw JSON in Go. Keep porter's `gh pr view <n> --json mergeCommit -q .mergeCommit.oid`.
- Audit statuses: `0` clean/no release branch, `1` debt, `2` usage/cap/missing merge commit/per-PR commit-walk-or-patch-id read failure; other raw gh/git failures propagate stderr and exit status.
- Porter statuses: `0` opened, `1` cannot port (domain only), `2` usage, `3` fully ported, `4` PR opened but fragment rename commit/push failed; successful empty `gh pr view`/commit walk means `1`, failed invocations propagate raw stderr/status.
- No new CLI flags; repo/knobs stay env-only. No new third-party dependencies. No jq or TSV unescaping in Go.
- Do not delete the shell scripts until the migrated `test/scripts` suite passes against devtool.

## Review Focus

- **Word-boundary marker matching:** `#7` must not match `#70`; a full PR URL must match at newline/punctuation boundaries, and raw JSON bodies keep embedded newlines without TSV unescaping. Pinned by `TestBodyReferences` and audit parity cases.
- **Fail-closed caps:** every expected-set and backport-list query at `--limit` exits `2`, never clean; one row below passes. Pinned by audit cap unit tests and existing harness cases.
- **Failure propagation precedence:** raw gh/git failures forward stderr and child status, while audit's named per-PR read failures stay `2` with fetch-and-rerun text and porter conflict/fragment failures stay `1`/`4`. Pinned by seam-driven contract tests.
- **Partial/empty picks:** an empty source commit, a cherry-pick reported now-empty, and a fully already-ported PR leave remote refs untouched and exit `0` skip / `3` no-op respectively. Pinned by porter unit and parity cases.
- **Fragment rename safety:** multiple `changelog.d/<n>.*.md` fragments rename to the backport PR number and append the note; no fragment makes no commit; commit/push failure prints the URL and exits `4`. Pinned by `TestRunOpen` fragment cases.

---

### Task 1: Git patch-id, commit, and stdin-seam helpers

**Files:**
- Modify: `internal/devtool/git/git.go`
- Modify: `internal/devtool/git/testseam.go`
- Test: `internal/devtool/git/git_test.go`
- Test: `internal/devtool/git/testseam_internal_test.go`

**Interfaces:**
- Consumes: existing `runCommand`, `Run`, `newExecCommand`-style `CommandError`.
- Produces:
  - `var runInputCommand func(repo, input string, args ...string) (string, error)`
  - `func SetInputCommand(fn func(repo string, input string, args ...string) (string, error)) func(repo string, input string, args ...string) (string, error)`
  - `func PatchIDs(repo, revision string) (map[string]struct{}, error)`
  - `func PatchID(repo, object string) (string, error)`
  - `func LogHashes(repo, revision string) ([]string, error)`
  - `func CommitExists(repo, object string) bool`

- [ ] **Step 1: Write failing tests** in `internal/devtool/git/git_test.go`:
  - `TestPatchIDs`: stubs `runCommand` to expect `log -p --no-merges <rev>` and return raw patch text; stubs `runInputCommand` to expect repo, that raw input, and `patch-id --stable`; returns `"id1 sha1\nid2 sha2\nid1 sha3\n"`; assert map has exactly `id1` and `id2`. Add error-from-first and error-from-second subtests asserting the error propagates and no partial map is returned. Add a blank-line output subtest.
  - `TestPatchID`: stubs `show <object>` and input seam; asserts first field trimmed, blank output returns `""`, and both command failures propagate.
  - `TestLogHashes`: asserts args `log --no-merges --reverse --format=%H <rev>`, splits non-empty lines, empty output gives nil, error propagates.
  - `TestCommitExists`: asserts args `cat-file -e <object>^{commit}`; nil -> true, error -> false.
- [ ] **Step 2: Add a `SetInputCommand` round-trip test** in `testseam_internal_test.go` mirroring `TestSetCommandReturnsPrevious`: installs one input runner, asserts `PatchID`/`PatchIDs` sees it, and restoration returns the previous runner.
- [ ] **Step 3: Run `go test ./internal/devtool/git -run 'TestPatch|TestLogHashes|TestCommitExists|TestSetInput'` and confirm compile/undefined failures.**
- [ ] **Step 4: Implement helpers** in `git.go`:
  - `defaultRunInputCommand(repo, input string, args ...string)` runs `exec.CommandContext(context.Background(), "git", append([]string{"-C", repo}, args...)...)` with `Stdin = strings.NewReader(input)` and stdout/stderr buffers, returning raw stdout or `*CommandError` exactly like `defaultRunCommand`.
  - `PatchIDs` calls `runCommand(repo, "log", "-p", "--no-merges", revision)`, pipes the raw output through `runInputCommand(repo, patches, "patch-id", "--stable")`, and collects the first whitespace field of each non-empty line into the set.
  - `PatchID` does the same with `show <object>` and returns the first field of the first non-empty line, `""` when none.
  - `LogHashes` uses `Run`, splitting on newlines and skipping empty lines.
  - `CommitExists` returns `err == nil` for `runCommand(repo, "cat-file", "-e", object+"^{commit}")`.
- [ ] **Step 5: Run `go test ./internal/devtool/git` and `make lint`; expect PASS.**
- [ ] **Step 6: Commit** `git add internal/devtool/git/git.go internal/devtool/git/testseam.go internal/devtool/git/git_test.go internal/devtool/git/testseam_internal_test.go && git commit -m "feat(devtool): add patch-id and commit git helpers"`.

---

### Task 2: Backport command seam, formatting, and marker helpers

**Files:**
- Create: `internal/devtool/backport/command.go`
- Create: `internal/devtool/backport/format.go`
- Test: `internal/devtool/backport/command_test.go`
- Test: `internal/devtool/backport/format_test.go`

**Interfaces:**
- Produces:
  - `type CommandError struct { Stderr string; ExitCode int }`, `func (e *CommandError) Error() string`
  - `var runGH = defaultRunGH` with type `func(args ...string) (string, error)`; helpers `stderrOf(err error) string`, `exitStatusOf(err error) int`
  - `type Debt struct { Number int; Title, URL string; Missing int; OpenURL string }`; `func (d Debt) Line() string`
  - `func BodyReferences(body string, number int, url string) bool`
  - `func BranchName(prefix string, number int, line string) string`
  - `func PullRequestTitle(number int, line string) string`
  - `func PullRequestBody(subjects []string, number int, trackerIssue string) string`
  - `func BackportNote(number int, line string) string`
  - `func BackportNumber(url string) string`

- [ ] **Step 1: Write failing tests** in `format_test.go`:
  - `TestBodyReferences`: table with `#7` in text -> true, `#70` only -> false, `(#7)`/newline around `#7` -> true, full URL followed by punctuation/newline -> true, URL prefix inside a longer word or followed by word char -> false, empty URL ignored, empty body -> false.
  - `TestDebtLine`: `Debt{Number: 7, Title: "Fix", URL: "u", Missing: 2, OpenURL: "o"}.Line()` equals `"#7\tFix\tu\tmissing:2\topen:o"`; empty `OpenURL` ends `open:`.
  - `TestFormatting`: `BranchName("backport/", 7, "0.1") == "backport/7-0.1"`; `PullRequestTitle(7, "0.1") == "Backport #7 to 0.1"`; `PullRequestBody([]string{"fix", "second"}, 7, "") == "fix\nsecond\nBackport of #7."`; with tracker `"42"` appends `"\nPart of #42."`; `BackportNote(7, "0.1") == "Backport of #7 to the 0.1 line."`; `BackportNumber("https://x/pull/99") == "99"` and no trailing digits -> `""`.
- [ ] **Step 2: Write failing `command_test.go`:** `CommandError.Error()` returns trimmed stderr or `"gh exited with status N"`; `stderrOf`/`exitStatusOf` unwrap wrapped `*CommandError` and fall back to `""`/`1`.
- [ ] **Step 3: Run `go test ./internal/devtool/backport` and confirm undefined failures.**
- [ ] **Step 4: Implement** `command.go` (default gh runner uses `exec.CommandContext(context.Background(), "gh", args...)`, captures stdout/stderr, trims trailing `\n` like command substitution, returns `*CommandError`) and `format.go`. `BodyReferences` scans literal occurrences with grep `-w`-equivalent boundaries: byte before/after is not `[A-Za-z0-9_]`. `Debt.Line` has no trailing newline. `BackportNumber` returns the trailing ASCII digit run.
- [ ] **Step 5: Run `go test ./internal/devtool/backport`; expect PASS. Commit** the four files with `feat(devtool): add backport formatting and gh command seam`.

---

### Task 3: Implement the backport audit

**Files:**
- Create: `internal/devtool/backport/audit.go`
- Test: `internal/devtool/backport/audit_test.go`

**Interfaces:**
- Consumes: Task 1 `git.PatchIDs`, `git.PatchID`, `git.LogHashes`, `git.CommitExists`, `git.Stderr`, `git.ExitStatus`; `release.LatestBranch`; Task 2 `runGH`, `stderrOf`, `exitStatusOf`, `Debt`, `BodyReferences`.
- Produces:
  - `type AuditOptions struct { Repo, DefaultBranch, Label string; GraceSeconds, NowEpoch int64; PageLimit int }`
  - `func RunAudit(options AuditOptions, stdout, stderr io.Writer) int`

- [ ] **Step 1: Write seam-driven failing tests** in `audit_test.go` (same package; stub `runGH`, `git.SetCommand`, `git.SetInputCommand` per test with t.Cleanup restore):
  - `TestRunAuditNoReleaseBranch`: not a git repo -> status `2` and exact not-a-git message; refs empty -> status `0`, stdout contains `backport-audit: no release branch; nothing to audit`, no gh calls.
  - `TestRunAuditDebtAndClears`: one merged labeled PR, one issue-linked merged PR, one issue-linked OPEN PR ignored; merged backport body clears one, open backport body annotates another; assert status `1`, exact debt lines with `missing:1`, `open:<url>`, first-record dedupe for duplicate PR number.
  - `TestRunAuditCapsAndFailures`: table/focused subtests for each cap source (`gh pr list (merged, labeled)`, `gh issue list (labeled)`, `gh pr list (open backports)`, `gh pr list (merged backports)`) returning PageLimit rows -> status `2` with `truncated` and source in stderr; `PageLimit-1` passes; gh error -> status = `CommandError.ExitCode` and stderr forwarded; release refs git error -> git status/stderr forwarded; branch patch-id git error propagates.
  - `TestRunAuditPerPRFailures`: missing merge commit -> status `2`, stderr names oid/PR/fetch and stdout empty; `git.LogHashes` error -> status `2` and "could not read the commits of PR"; `git.PatchID` error -> status `2` and "could not read the patch-id".
  - `TestRunAuditGraceEmptyAndPorted`: within grace skipped; invalid `MergedAt` not skipped; empty patch-id not debt; ported patch-id clean status `0`; missing >1 counts all absent ids.
  - Assert gh `--json` requests never include `commits`, list calls use `--limit <PageLimit>`, and audit queries carry `--state merged|open|all`, `--base`, `--label` as in the script.
- [ ] **Step 2: Run `go test ./internal/devtool/backport -run TestRunAudit` and confirm failures.**
- [ ] **Step 3: Implement `audit.go`** by translating the script flow and exact messages/argv, with raw JSON:
  - First check `git.IsRepository(options.Repo)`; false prints `backport-audit: not a git repository: %s` to stderr and returns `2`.
  - JSON structs for PR (`number,title,url,mergedAt,body,state,mergeCommit.oid`) and issue with `closedByPullRequestsReferences` accepting either `{"number":N}` or `N` via custom `UnmarshalJSON`.
  - `release.LatestBranch(options.Repo)`; on error write `git.Stderr` and return `git.ExitStatus`. No branch prints the sentence and returns `0`.
  - Source A: `gh pr list --state merged --base D --label L --json number,title,url,mergedAt,mergeCommit --limit N`, decode, cap by `len >= PageLimit` with the script's truncation message. Source B: `gh issue list --state all --label L --json number,closedByPullRequestsReferences --limit N`, cap; unique referenced numbers sorted ascending; `gh pr view N --json number,title,url,mergedAt,mergeCommit,state` raw JSON, keep only `state == "MERGED"`.
  - Union keeps first record per number; empty union returns `0` before branch patch-id work.
  - `git.PatchIDs(options.Repo, branch.Ref)`; raw error propagates. Query open/merged backports raw with `--json number,url,body --limit N` and cap both.
  - Per PR: `time.Parse(time.RFC3339, MergedAt)` and skip when `NowEpoch - epoch < GraceSeconds`; clear if any merged backport body references `#n` or URL; if merge oid nonempty require `git.CommitExists` else exact exit-2 message; `git.LogHashes(repo, oid+"^1.."+oid)` error -> exact exit-2 message; `git.PatchID` per sha error -> exact exit-2 message; empty id skipped; absent id increments missing. Open annotation is the first open backport URL whose body references the PR.
  - Print `Debt.Line()` lines and return `1` when any; otherwise `0`. Never print debt lines on an exit-2 path.
- [ ] **Step 4: Run `go test ./internal/devtool/backport -run TestRunAudit`; expect PASS. Commit** `audit.go` and `audit_test.go` with `feat(devtool): implement backport audit`.

---

### Task 4: Implement the backport pull-request porter

**Files:**
- Create: `internal/devtool/backport/open.go`
- Test: `internal/devtool/backport/open_test.go`

**Interfaces:**
- Consumes: Task 1 git helpers; `release.LatestBranch`; Task 2 `runGH`, `stderrOf`, `exitStatusOf`, formatting helpers.
- Produces:
  - `type OpenOptions struct { Repo, ReleaseBranch, BranchPrefix, TrackerIssue string }`
  - `func RunOpen(options OpenOptions, pullRequest int, stdout, stderr io.Writer) int`

- [ ] **Step 1: Write seam-driven failing tests** in `open_test.go` (stub `runGH`, `git.SetCommand`, `git.SetInputCommand`; use `t.TempDir()` for fragment fixtures):
  - `TestRunOpenCleanAndBody`: not a git repo -> status `1` exact message; no release -> `1`; `gh pr view` empty and `"null"` -> `1` unknown/unmerged; release override skips `LatestBranch`; no commits from successful empty `LogHashes` -> `1`; happy path asserts branch name, checkout from `origin/<release>`, cherry-pick `-x` order, push `-u`, gh create argv title/body/tracker, stdout URL, status `0`.
  - `TestRunOpenFailuresPropagate`: gh view failure and `git.LogHashes` failure propagate child status and stderr (no "unknown" masking); fetch failure, branch patch-id failure, source patch-id failure, subject-read failure propagate; conflict: abort called (`cherry-pick --abort`), no push/gh create, status `1` with conflict stderr; cherry-pick error containing `is now empty` aborts and continues.
  - `TestRunOpenPartialAndNoop`: one source commit already in landed patch-id set is skipped; empty source patch-id prints skip; all empty picks perform `checkout --quiet -` + `branch -D` and print fully-ported, status `3` without push/gh create; source commit with only empty patch-id returns `3`.
  - `TestRunOpenFragments`: temp repo `changelog.d/7.fixed.md` and `7.changed.md`; PR URL trailing `/99`; assert `git mv` to `99.*`, each destination appended with `BackportNote`, add + commit message `chore(changelog): name the backported fragment for this PR`, second push; no fragments -> no commit/push; commit failure and second push failure print `could not commit`/`could not push` and return `4` after printing URL; URL without trailing digits does nothing.
- [ ] **Step 2: Run `go test ./internal/devtool/backport -run TestRunOpen` and confirm failures.**
- [ ] **Step 3: Implement `open.go`** translating the script flow:
  - `git.IsRepository`; false prints exact not-a-git message and returns `1`. Resolve release override or `release.LatestBranch`; error propagates stderr/status; absent -> `1` exact message.
  - `runGH("pr","view",strconv.Itoa(pullRequest),"--json","mergeCommit","-q",".mergeCommit.oid")`; error propagates; empty/`null` -> `1` unknown/unmerged. `git.LogHashes(repo, merge+"^1.."+merge)`; error propagates; empty result -> `1` no commits.
  - `git.Run(repo, "fetch", "origin", releaseName)`; landed set `git.PatchIDs(repo, "origin/"+releaseName)`; source `git.PatchID(repo, sha)`; skip empty ids with exact stdout message; skip landed; zero portable -> exact fully-ported message `3`.
  - Checkout new branch `BranchName`; cherry-pick loop: on error abort (ignore abort error), inspect combined stdout + `git.Stderr(err)` case-insensitively for `is now empty`; if so print exact skip and continue, else print exact conflict stderr and return `1` with no push. Record subject via `git.Run(repo, "log", "-1", "--format=%s", sha)`. All picks empty -> clean up branch/checkout and print fully-ported `3`.
  - Push `-u origin <branch>`; `PullRequestBody` + title; `runGH("pr","create",...)`; print `open-backport-pr: <url>\n`. `BackportNumber(url)` empty -> return `0`.
  - Fragment loop over `filepath.Glob(filepath.Join(repo,"changelog.d", fmt.Sprintf("%d.*.md", pullRequest)))`: `git mv` relative `changelog.d/<name>` to `changelog.d/<backportNumber>.<suffix>`; append note via `os.OpenFile` append; if any renamed, `git add changelog.d`, commit with `-q -m`, on error write git stderr + exact `could not commit the renamed fragment for #%s; the PR is open but unrenamed` and return `4`; push second commit, on error write git stderr + exact `could not push the renamed fragment for #%s; the PR is open but unrenamed` and return `4`.
- [ ] **Step 4: Run `go test ./internal/devtool/backport`; expect PASS. Commit** `open.go` and `open_test.go` with `feat(devtool): implement backport pull request porter`.

---

### Task 5: Add devtool subcommands and root help

**Files:**
- Modify: `cmd/devtool/main.go`
- Test: `cmd/devtool/main_test.go`

**Interfaces:**
- Consumes: `backport.AuditOptions`, `backport.RunAudit`, `backport.OpenOptions`, `backport.RunOpen`.
- Produces: `run` dispatch cases `backport-audit` and `open-backport-pr`; seam vars `backportAudit = backport.RunAudit` and `backportOpen = backport.RunOpen`; handlers `runBackportAudit` and `runOpenBackportPR`; root `-h`/`--help`.

- [ ] **Step 1: Extend `testSeams`/`withSeams`** with stubbed `backportAudit func(backport.AuditOptions, io.Writer, io.Writer) int` and `backportOpen func(backport.OpenOptions, int, io.Writer, io.Writer) int` (defaults panic), and stubbed `nowEpoch func() int64` for default `BACKPORT_AUDIT_NOW` (default `time.Now().Unix`). Add package-level vars `backportAudit = backport.RunAudit` and `backportOpen = backport.RunOpen`.
- [ ] **Step 2: Update/add failing CLI tests** in `main_test.go`:
  - Update `TestRunNoArgs` expected list to `changed-files, changed-packages, changed-targets, release-branch, backport-audit, open-backport-pr`.
  - Add root `-h`/`--help` status `0`, stdout lists both new subcommands and exit codes.
  - `TestRunBackportAudit`: help (`-h`/`--help`) status `0` and seam not called; unknown arg `backport-audit: unexpected argument: bogus` status `2`; default env maps to `AuditOptions{Repo:".", DefaultBranch:"main", Label:"needs-backport", GraceSeconds:7200, PageLimit:5000, NowEpoch:stub}`; env overrides map all six knobs; invalid `BACKPORT_AUDIT_GRACE_SECONDS` / `BACKPORT_AUDIT_NOW` / `BACKPORT_AUDIT_PAGE_LIMIT` -> status `2` with diagnostic naming the env var and seam not called; seam status returned verbatim.
  - `TestRunOpenBackportPR`: help with one arg status `0`; missing arg `open-backport-pr: expected a pull request number` status `2`; extra arg / invalid (`0`, `7a`, `-1`, `07`) same status `2` with `expected a pull request number` (invalid includes value); valid `7` maps env defaults `Repo:"."`, `BranchPrefix:"backport/"`, empty override/tracker, and overrides all four knobs; seam status returned verbatim.
- [ ] **Step 3: Run `go test ./cmd/devtool` and confirm failures.**
- [ ] **Step 4: Implement** in `main.go`: help constants (`backportAuditHelp`, `openBackportPRHelp`, `rootHelp`), `run` root help cases, dispatch cases, env parsing helpers preserving exact diagnostics, argument validation ported from the scripts (`backport-audit` takes no positional args; `open-backport-pr` takes exactly one positive integer without leading zero). Pass writers through to the package.
- [ ] **Step 5: Run `go test ./cmd/devtool`; expect PASS. Commit** with `feat(devtool): add backport audit and open-backport-pr commands`.

---

### Task 6: Migrate parity harnesses to `RunDevtool`

**Files:**
- Modify: `test/scripts/helpers_test.go`
- Modify: `test/scripts/backport_audit_test.go` (only if assertions need raw-JSON adjustments)
- Modify: `test/scripts/open_backport_pr_test.go` (only if assertions need adjustments)

**Interfaces:**
- Consumes: Task 5 devtool binary; existing `RunDevtool` (which calls `trackDevtoolInputs`), fake gh re-exec dispatch.

- [ ] **Step 1: Change harness calls** in `helpers_test.go`: `openHarness.run` returns `RunDevtool(h.t, dir, env, args...)` and `auditHarness.run` returns `RunDevtool(h.t, repoDir, env, args...)`; drop the `repositoryScript(..., "open-backport-pr.sh"/"backport-audit.sh")` arguments. Keep env maps, fake gh PATH, and argv logs unchanged.
- [ ] **Step 2: Run `go test ./test/scripts -run 'TestBackportAudit|TestOpenBackportPR' -count=1`; expect all existing cases to pass without behavior changes. Fix only raw-JSON adaptation gaps in Go, not assertion weakening.**
- [ ] **Step 3: Add contract regressions in package tests only if Task 3/4 tests missed** any failing-git/gh case named in Review Focus; keep parity assertions unchanged.
- [ ] **Step 4: Re-run both harness tests plus `go test ./internal/devtool/... ./cmd/devtool`; expect PASS. Commit** `test(scripts): run backport harnesses through devtool`.

---

### Task 7: Wire `backport-audit.yml` to devtool

**Files:**
- Modify: `.github/workflows/backport-audit.yml`

- [ ] **Step 1: Edit workflow**:
  - Add `actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5 # v7` with `go-version-file: .go-version` and `cache: true` after the checkout step (before any devtool call).
  - In the detect step replace `scripts/backport-audit.sh` with `./scripts/devtool.sh backport-audit`, preserving status handling and file names.
  - In the port step replace `BACKPORT_TRACKER_ISSUE="${TRACKER:-}" scripts/open-backport-pr.sh "$pr"` with `BACKPORT_TRACKER_ISSUE="${TRACKER:-}" ./scripts/devtool.sh open-backport-pr "$pr"`.
  - Update workflow comments naming the detector/porter scripts.
- [ ] **Step 2: Verify** with `make actionlint` and `make shellcheck shell-portability` (workflow only; scripts still present). Commit with `ci(backport): run backport workflow through devtool`.

---

### Task 8: Delete shell scripts and update contracts, tooling docs, and indexes

**Files:**
- Delete: `scripts/backport-audit.sh`, `scripts/open-backport-pr.sh`
- Modify: `internal/devtool/changed/changed.go`
- Modify: `test/scripts/changed_targets_test.go`
- Modify: `.operator-shared/specs/ci/auxiliary-workflows.md`, `.operator-shared/specs/ci/ci-pipeline.md`, `.operator-shared/specs/ci/quality-gates.md`, `.operator-shared/specs/release/release-branching.md`
- Modify: `.agents/skills/release/SKILL.md`, `.operator-shared/guides/shell-portability.md`
- Modify: `.operator-shared/index/cmd.md`, `.operator-shared/index/internal.md`, `.operator-shared/index/tooling.md`
- Modify: `.operator-shared/catalog.md`; delete `.operator-shared/plans/2026-12-23-devtool-backport-port.md`, `.operator-shared/plans/2026-12-23-devtool-backport-plan.md`
- Create: `changelog.d/<PR-number>.changed.md` (after PR exists; see `guides/github-workflow.md`)

- [ ] **Step 1: Update target map and tests.** In `changed.go`: remove exact-target entries for the two deleted scripts; keep `test/scripts` entries test mappings; add `"backport-audit-test"` and `"open-backport-pr-test"` to the `cmd/devtool/*.go` / `internal/devtool/*.go` selection branch. Update `changed_targets_test.go` devtool file expectations to include both new targets, remove the two deleted-script cases, and keep test-file cases. Run `go test ./internal/devtool/changed ./test/scripts -run 'TestMapTargets|TestChangedTargets'` (adjust exact test selector) — PASS.
- [ ] **Step 2: Delete scripts** with `git rm scripts/backport-audit.sh scripts/open-backport-pr.sh`.
- [ ] **Step 3: Update durable docs folding in the design clauses**: replace shell script references with `devtool backport-audit` / `devtool open-backport-pr` and `./scripts/devtool.sh` where the invocation is shown; document the shared `internal/devtool/backport` package, git helper additions, raw JSON gh calls/no jq, workflow setup-go/direct launcher wiring, failure-propagation precedence, and changed-target selection. Update the `release` skill commands, shell-portability mention, and codebase indexes (commands, package tree, scripts list).
- [ ] **Step 4: Finish docs/brain**: delete both plan docs and their catalog entries; add the changelog fragment (`changed` type) describing the devtool port. Run `make check-docs` and `make brain-check` — PASS.
- [ ] **Step 5: Full verification**: `make check` (or at minimum `make validate-fmt lint test shellcheck shell-portability actionlint docs-linkcheck brain-check`, plus `go test ./test/scripts -run 'TestBackportAudit|TestOpenBackportPR|TestChangedTargets' -count=1`). Fix formatting with `make fmt` if needed.
- [ ] **Step 6: Commit** with `refactor(devtool): remove backport shell scripts` (split docs/changelog commit if preferred).
