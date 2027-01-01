---
description: 'CI-capacity subspec 2 implementation plan: draft/ready-PR gating, image-affecting cache-writer narrowing, and a public read-only BuildKit cache so fork PRs get warm builds.'
read_if: 'Executing CI-capacity subspec 2 (draft PR CI gating, ready_for_review, classify image output, integration-cache-writer narrowing, public GHCR cache and fork PR login).'
---

# CI Capacity: PR Gating and Cache Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Stop spending runners on draft PRs, run the integration cache writer only for image-affecting `main` pushes, and let fork PRs import the public BuildKit caches anonymously.

**Architecture:** Extend the existing `internal/devtool/classify` classifier with an `image` output alongside `code`/`harness`, thread it through `ci.yml`'s `changes` job, and gate `integration-cache-writer` on it. Gate every expensive pull-request job with a shared draft condition built on a new `ready_for_review` trigger; keep only `changes`, `changelog`, and `lint` on drafts. Split cache-login from cache-ref presence so forks pass the cache ref but log in only when same-repo. The guard script and its fixtures pin every new condition.

**Tech Stack:** Go 1.27 (`internal/devtool/classify`, `cmd/devtool`), GitHub Actions YAML, bash (`ci/check-ci-guards.sh`), Go test harness (`test/scripts`).

**Spec:** This plan's predecessor subspec, `.operator-shared/plans/2027-01-01-ci-capacity-pr-cache.md` (split from #1817); this file replaces it as its executable implementation plan.

**Stacked on:** PR #1823 (`feat/ci-capacity-triggers-nightly`). Branch `feat/ci-capacity-pr-cache`; do not edit `/workspace/main`.

## Global Constraints

- GitHub Free caps the org at 20 concurrent hosted jobs.
- Draft PRs run only `changes`, `changelog`, and `lint`; every other PR job skips on `github.event.pull_request.draft == true`, and `ready_for_review` re-triggers the full set.
- Declaring `on.pull_request.types` replaces the default set: always keep `opened`, `synchronize`, `reopened`; `ci.yml` also keeps `labeled`; all four PR workflows add `ready_for_review`.
- `ghcr.io/inoio/agents-sandbox:buildcache` and `:msb-buildcache` remain token-gated single-writer: `integration-cache-writer` on `main` (`packages: write`) and nightly `msb` smoke (`cache-write: matrix.suite == 'smoke'`); PR and queue runs stay read-only. Fork PRs never get a token or write capability and `pull_request_target` is never used.
- `integration-cache-writer` requires both `needs.changes.outputs.code != 'false'` and `needs.changes.outputs.image == 'true'`; an undecidable base and a release tag force `code`, `harness`, and `image` true.
- The GHCR cache package must be verified and made publicly readable (Task 0) **before** the fork-import workflow change (Task 4) merges: a fork passing `cache-ref` against a private package fails anonymously with 403 instead of building uncached.
- Every workflow edit updates `ci/check-ci-guards.sh` and its fixture in the same task; no workflow change lands without the guard fixture updated.
- Final gate: a complete `make check` after the last edit.

## Review Focus

- **Private package with fork cache-ref:** a fork PR passes the cache ref and gets an anonymous 403, failing its build. Pinned by Task 0's visibility prerequisite and Task 4's guard that forks skip login while keeping the cache ref.
- **`ready_for_review` omitted from a workflow's `types:`:** a PR opened as draft and marked ready never re-runs `mutation.yml`, `codeql.yml`, or `msb-pr.yml`. Pinned by Task 3's per-workflow `types:` guard and fixtures.
- **Draft-only filter over- or under-applied:** drafts must still run `changes`, `changelog`, `lint`, while `test`/`race`/`deadcode`/`hermetic`/`vulncheck`/`integration`/`integration-podman`/`mutation`/`CodeQL`/`msb` skip. Pinned by Task 3's guard listing the gated jobs and the ungated trio.
- **`image` classifier false negative or positive:** image-affecting paths under `internal/sandbox/image/`, `internal/agent/`, `internal/sandbox/guest/`, `internal/sandbox/mounts/` must set `image=true`; `go.mod`/`go.sum`, `Makefile`, `internal/notify/assets/`, and non-rendering sandbox state/docker paths must not. Pinned by Task 1's path tests and Task 2's exact-pattern guard.
- **Login split missed in one cache path:** `ci.yml`'s `integration` reader and `msb-suite.yml` must both keep the same-repo login condition while `msb-pr.yml` passes the cache ref unconditionally. Pinned by Task 4's guards for both scripts.

---

## Task 0: Make the GHCR BuildKit caches publicly readable (out-of-band, blocks merge)

**Files:** none (GitHub package admin action).

- [ ] **Step 1: Verify package contents and tags**

Run: `gh api --paginate /orgs/inoio/packages/container/agents-sandbox/versions --jq '.[].metadata.container.tags[]' | sort -u`

Expected: only `buildcache` and `msb-buildcache` (plus empty/untagged versions from superseded cache manifests). Confirm the CI build context embeds no secrets or private host CA material; if the package carries any other named tag, create a dedicated public cache package `ghcr.io/inoio/agents-sandbox-cache` and update the four refs in Task 4 to its `:buildcache`/`:msb-buildcache` tags.

- [ ] **Step 2: Make the package public**

Run: `gh api --method PATCH /orgs/inoio/packages/container/agents-sandbox -f visibility=public`

Expected: package visibility is `public`; anonymous pull works (`docker logout ghcr.io && docker buildx imagetools inspect ghcr.io/inoio/agents-sandbox:buildcache` succeeds).

- [ ] **Step 3: Record the action**

Post a PR comment noting the package visibility change and the tag audit. Do not merge Task 4 before this step succeeds.

---

## Task 1: Add the `image` classifier output

**Files:**
- Modify: `internal/devtool/classify/rules.go`
- Modify: `internal/devtool/classify/classify.go`
- Modify: `internal/devtool/classify/classify_test.go`
- Modify: `cmd/devtool/classify_changes.go`
- Modify: `cmd/devtool/classify_changes_test.go`
- Modify: `test/scripts/classify_changes_test.go`

**Interfaces:**
- Consumes: existing `classify.Result{Code, Exec, Harness bool}`, `classify.Paths`, `devtool classify-changes`.
- Produces: `classify.ImagePattern` constant, `classify.Result.Image bool`, and `devtool classify-changes` stdout in exact order `code=%t\nexec=%t\nharness=%t\nimage=%t\n`.

- [ ] **Step 1: Write the failing classifier tests**

In `internal/devtool/classify/classify_test.go`, add `ImagePattern` to the `TestPatternsCompileAndMatchEdges` map and assert positives/negatives. Add `TestPathsImagePositives` covering `internal/sandbox/image/data/Dockerfile`, `internal/sandbox/image/guestcmd/main.go`, `internal/agent/opencode2.go`, `internal/sandbox/guest/helper.go`, `internal/sandbox/mounts/mounts.go` with `Result{Code: true, Exec: true, Image: true}` (plus `Harness: true` where applicable — agent/image/guest paths are also harness positives, assert only `got.Image && got.Code && got.Exec`). Add `TestPathsImageExclusions` covering `go.mod`, `go.sum`, `Makefile`, `internal/notify/assets/icon.png`, `internal/sandbox/docker/client.go`, `internal/sandbox/state/state.go`, `docs/guide.md` asserting `got.Image == false`. Update every existing `Result{...}` literal in `TestPathsInertAlternatives` and `TestPathsCodeAndDocs`; Go's zero value keeps `Image` false unless a case expects true.

In `cmd/devtool/classify_changes_test.go`, update every `want` string literal from three lines to four ending in `image=false\n`, and add cases: `internal/agent/opencode2.go` → `code=true\nexec=true\nharness=true\nimage=true\n`; `go.mod` → `code=true\nexec=true\nharness=true\nimage=false\n`; `internal/sandbox/guest/helper.go` → `code=true\nexec=true\nharness=true\nimage=true\n`.

In `test/scripts/classify_changes_test.go`, change `assertClassifyChanges` to take `wantImage bool` and print `code=%t\nexec=%t\nharness=%t\nimage=%t\n`; update every call. Add subtests: `image-sensitive agent path` (`internal/agent/opencode2.go` → all four true), `image-inert sdk pin` (`go.mod\ngo.sum\n` → code/exec/harness true, image false), `image-inert Makefile` (`Makefile\n` → code/exec/harness true, image false), `image-sensitive guest path` (`internal/sandbox/guest/main.go\n` → code/exec/harness/image true), `image-inert state path` (`internal/sandbox/state/state.go\n` → code/exec true, harness/image false).

- [ ] **Step 2: Run tests to verify they fail**

Run: `make test PKGS='./internal/devtool/classify/... ./cmd/devtool/...'`

Expected: compile failure (`ImagePattern` undefined, `Result.Image` unknown, output mismatch) or failing assertions.

- [ ] **Step 3: Implement the classifier and CLI output**

In `internal/devtool/classify/rules.go` add:
`ImagePattern = "^(internal/sandbox/image/|internal/agent/|internal/sandbox/guest/|internal/sandbox/mounts/)"`
with a comment naming the rendered build inputs (Dockerfile render, `ImageSpec`, embedded `data/`+`guestcmd/`, `HelperPath`/`Event*`, `WorkspaceMountPath`/`VMHomeDir`).

In `internal/devtool/classify/classify.go` compile `imagePattern = regexp.MustCompile(ImagePattern)`, add `Image bool` to `Result`, start `image := false`, set `image = true` when `imagePattern.MatchString(path)`, and return `Result{Code: code, Exec: exec, Harness: harness, Image: image}`.

In `cmd/devtool/classify_changes.go` document `image=<true|false>` in help (`image` is true when a path can change the rendered runner image bytes; `go.mod`, `Makefile`, host notify assets, and non-rendering sandbox state/docker helpers are excluded), and write `code=%t\nexec=%t\nharness=%t\nimage=%t\n` with `result.Image`.

- [ ] **Step 4: Run tests to verify they pass**

Run: `make test PKGS='./internal/devtool/classify/... ./cmd/devtool/...'`
Run: `make test PKGS='./test/scripts' TEST='TestClassifyChanges'`

Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/devtool/classify cmd/devtool/classify_changes.go cmd/devtool/classify_changes_test.go test/scripts/classify_changes_test.go
git commit -m "feat(classify): add image-affecting output"
```

---

## Task 2: Gate `integration-cache-writer` on the `image` output

**Files:**
- Modify: `.github/workflows/ci.yml`
- Modify: `ci/check-ci-guards.sh`
- Modify: `test/scripts/ci_guards_test.go`

**Interfaces:**
- Consumes: Task 1's `image=<true|false>` line and `classify.ImagePattern`.
- Produces: `changes` job output `image`; `integration-cache-writer` condition containing `needs.changes.outputs.image == 'true'`.

- [ ] **Step 1: Write the failing guard assertions and fixtures**

In `ci/check-ci-guards.sh`:
- pin `ImagePattern` from `internal/devtool/classify/rules.go` with `raw_constant` and report `internal/devtool/classify/rules.go: ImagePattern must be '^(internal/sandbox/image/|internal/agent/|internal/sandbox/guest/|internal/sandbox/mounts/)'` on drift;
- pin the derivation line `if imagePattern.MatchString(path) {` in `classify.go`;
- pin in the `changes` block: `image: ${{ steps.filter.outputs.image }}`, `s/^image=//p`, `echo "image=$image" >> "$GITHUB_OUTPUT"`, and the fail-closed/tag assignments (report missing `image=true` in the fail-closed and `refs/tags/` branches);
- pin `integration-cache-writer`'s block contains `needs.changes.outputs.image == 'true'`.

Update `test/scripts/ci_guards_test.go` fixtures: `ciGuardsRulesContent` gains `ImagePattern`; `ciGuardsClassifyGoContent` gains the `imagePattern.MatchString(path)` derivation; `ciGuardsCIContent`'s `changes` job gains `image` init/parse/fail-closed/tag line/output, and `integration-cache-writer`'s `if:` gains `&& needs.changes.outputs.image == 'true'`. Add mutation cases:
- `rules.go ImagePattern drifting` → replace `internal/sandbox/mounts/` with `internal/sandbox/mount/` → expect `ImagePattern`;
- `changes dropping the image output` → remove `image: ${{ steps.filter.outputs.image }}` → expect `does not expose the image output`;
- `changes dropping the image parse` → remove `s/^image=//p` → expect `does not parse the classifier's image output`;
- `changes fail-closed not forcing image` → remove `image=true` in the fail-closed block (leave the tag one) → expect `fail-closed` image violation;
- `cache writer dropping the image gate` → replace ` && needs.changes.outputs.image == 'true'` with `` in `integration-cache-writer` → expect `'integration-cache-writer' if: is missing needs.changes.outputs.image == 'true'`.

- [ ] **Step 2: Run tests to verify they fail**

Run: `make test PKGS='./test/scripts' TEST='TestCIGuards'`
Run: `make ci-guards-check`

Expected: FAIL/new cases fail and real repository guard fails on missing image wiring.

- [ ] **Step 3: Implement the workflow and guard changes**

In `.github/workflows/ci.yml` `changes` job:
- outputs add `image: ${{ steps.filter.outputs.image }}`;
- step initializes `image=false`;
- inner success branch parses `image="$(sed -n 's/^image=//p' <<<"$output")"`;
- fail-closed `else` sets `image=true`;
- `refs/tags/*` branch sets `image=true`;
- `GITHUB_OUTPUT` block adds `echo "image=$image"`.

In `integration-cache-writer` `if:`, append `&& needs.changes.outputs.image == 'true'`; update the job comment to say the writer runs only when the changeset can change rendered image bytes, and that a stale cache costs build time while nightly `integration-fresh` and tags prove uncached builds.

Update `ci/check-ci-guards.sh` comments/assertions per Step 1.

- [ ] **Step 4: Run tests to verify they pass**

Run: `make test PKGS='./test/scripts' TEST='TestCIGuards'`
Run: `make ci-guards-check`

Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add .github/workflows/ci.yml ci/check-ci-guards.sh test/scripts/ci_guards_test.go
git commit -m "ci: run the cache writer only for image-affecting changes"
```

---

## Task 3: Gate draft pull requests across PR workflows

**Files:**
- Modify: `.github/workflows/ci.yml`
- Modify: `.github/workflows/msb-pr.yml`
- Modify: `.github/workflows/mutation.yml`
- Modify: `.github/workflows/codeql.yml`
- Modify: `ci/check-ci-guards.sh`
- Modify: `test/scripts/ci_guards_test.go`

**Interfaces:**
- Consumes: nothing new from Tasks 1–2.
- Produces: `ready_for_review` in `on.pull_request.types` of all four workflows; the shared draft condition `(github.event_name != 'pull_request' || github.event.pull_request.draft != true)` on every expensive PR job.

- [ ] **Step 1: Write the failing guard assertions and fixtures**

In `ci/check-ci-guards.sh`:
- extend the `pull_request.types` check to cover `ci.yml`, `mutation.yml`, `codeql.yml`, and `msb-pr.yml`: every workflow's declared `types:` must repeat `opened`, `synchronize`, `reopened` and include `ready_for_review`; `ci.yml` must also include `labeled`; a missing `types:` block on any of the four is a violation (because the default set excludes `ready_for_review`);
- pin the draft condition text `github.event_name != 'pull_request' || github.event.pull_request.draft != true` in `ci.yml` on `test`, `race`, `deadcode`, `hermetic`, `vulncheck`, `integration`, `integration-podman`; report each missing job by name;
- pin that `changes`, `changelog`, and `lint` in `ci.yml` do NOT carry the draft condition;
- pin the draft condition on `mutation.yml`'s `mutation` job, `codeql.yml`'s `analyze` job, and `msb-pr.yml`'s `harness` job (the `msb` matrix job skips via `needs.harness.outputs.required == 'true'`).

Update fixtures `ciGuardsCIContent`, `ciGuardsMutationContent`, `ciGuardsCodeQLContent`, `ciGuardsMSBPRContent` with the new `types:` lines and draft conditions on those jobs; update every existing test literal that mutates the old types string or old job `if:` lines (the types tests around the `pull_request.types` cases and the CI job-if tests). Add mutation cases:
- `ci.yml types dropping ready_for_review` → remove `ready_for_review` from ci types → expect `ready_for_review`;
- `mutation.yml types missing ready_for_review` → replace its types list without it → expect `mutation.yml` `ready_for_review`;
- `codeql.yml declaring no types` → remove the types line → expect `codeql.yml` `declares no types`;
- `msb-pr.yml types dropping a default` → remove `synchronize` → expect `msb-pr.yml` default type;
- `ci test losing the draft gate` → strip the draft clause from `test`'s `if:` → expect `'test'` draft gate;
- `mutation job running on a draft` → strip the clause from mutation's `if:` → expect `mutation.yml` draft gate;
- `codeql job running on a draft` → strip the clause → expect `codeql.yml` draft gate;
- `msb harness running on a draft` → strip the clause → expect `msb-pr.yml` draft gate;
- `lint accidentally skipping drafts` → append the draft clause to `lint` → expect `lint` must keep running on drafts.

- [ ] **Step 2: Run tests to verify they fail**

Run: `make test PKGS='./test/scripts' TEST='TestCIGuards'`
Run: `make ci-guards-check`

Expected: FAIL.

- [ ] **Step 3: Implement the workflow changes**

`.github/workflows/ci.yml`:
- `pull_request.types: [opened, synchronize, reopened, ready_for_review, labeled]`;
- append `&& (github.event_name != 'pull_request' || github.event.pull_request.draft != true)` to the job-level `if:` of `test`, `race`, `deadcode`, `hermetic`, `vulncheck`, `integration`, and `integration-podman` (inside the folded expression for `vulncheck`, `integration`, `integration-podman`);
- leave `changes`, `changelog`, `lint`, and tag-only jobs unchanged;
- update comments to state drafts run only `changes`/`changelog`/`lint`, and `ready_for_review` runs the full set.

`.github/workflows/mutation.yml`: `pull_request:` gains `types: [opened, synchronize, reopened, ready_for_review]`; `mutation` job gains `if: ${{ github.event_name != 'pull_request' || github.event.pull_request.draft != true }}` (dispatch passes).

`.github/workflows/codeql.yml`: `pull_request:` gains `types: [opened, synchronize, reopened, ready_for_review]` before `paths-ignore`; `analyze` job gains the same `if:` (schedule/dispatch pass).

`.github/workflows/msb-pr.yml`: `pull_request:` gains `types: [opened, synchronize, reopened, ready_for_review]`; `harness` job's `if:` becomes `${{ github.event_name != 'merge_group' && (github.event_name != 'pull_request' || github.event.pull_request.draft != true) }}`; update comments that drafts skip the msb gate/suite and `ready_for_review` runs it.

Update `ci/check-ci-guards.sh` per Step 1.

- [ ] **Step 4: Run tests to verify they pass**

Run: `make test PKGS='./test/scripts' TEST='TestCIGuards'`
Run: `make ci-guards-check`
Run: `make actionlint`

Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add .github/workflows/ci.yml .github/workflows/msb-pr.yml .github/workflows/mutation.yml .github/workflows/codeql.yml ci/check-ci-guards.sh test/scripts/ci_guards_test.go
git commit -m "ci: gate expensive PR jobs on draft status"
```

---

## Task 4: Import the public cache anonymously for fork PRs

**Files:**
- Modify: `.github/workflows/ci.yml`
- Modify: `.github/workflows/msb-pr.yml`
- Modify: `.github/workflows/msb-suite.yml`
- Modify: `ci/check-ci-guards.sh`
- Modify: `test/scripts/ci_guards_test.go`

**Interfaces:**
- Consumes: Task 0's public package visibility.
- Produces: fork PRs pass `cache-ref` / `AGENTS_SANDBOX_IMAGE_CACHE_FROM` with no login; same-repo and non-PR runs keep login.

- [ ] **Step 1: Write the failing guard assertions and fixtures**

In `ci/check-ci-guards.sh`:
- for `ci.yml`'s `integration` job: pin the `AGENTS_SANDBOX_IMAGE_CACHE_FROM` line is `AGENTS_SANDBOX_IMAGE_CACHE_FROM: ${{ !(github.event_name == 'push' && (github.ref == 'refs/heads/main' || startsWith(github.ref, 'refs/tags/'))) && 'type=registry,ref=ghcr.io/inoio/agents-sandbox:buildcache' || '' }}` (no `head.repo.full_name` fork exclusion), and pin the login step keeps `if: ${{ github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository }}`;
- for `msb-pr.yml`: pin the whole line `cache-ref: ghcr.io/inoio/agents-sandbox:msb-buildcache` (unconditional; a `github.event.pull_request.head.repo` clause in the cache-ref line is a violation);
- for `msb-suite.yml`: pin the login step condition `if: ${{ inputs.cache-ref != '' && (github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository) }}`; keep the containerd-store enable condition `if: ${{ inputs.cache-ref != '' }}`.

Update fixtures: `ciGuardsCIContent`'s `integration` job gains the real env line and login step; `ciGuardsMSBPRContent` gains the unconditional `cache-ref` line; `ciGuardsMSBSuiteContent` gains the login step with the split condition. Add mutation cases:
- `ci integration excluding forks from cache-from` → append `&& (github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository)` to the cache-from line → expect `integration` cache-from violation;
- `ci integration dropping the same-repo login guard` → remove the login `if:` line → expect `integration` login violation;
- `msb-pr restricting cache-ref to same-repo` → replace the unconditional ref with the old `${{ github.event.pull_request.head.repo.full_name == github.repository && '...' || '' }}` form → expect `msb-pr.yml` cache-ref violation;
- `msb-suite logging in on a fork` → remove the same-repo clause from the login `if:` → expect `msb-suite.yml` login violation.

- [ ] **Step 2: Run tests to verify they fail**

Run: `make test PKGS='./test/scripts' TEST='TestCIGuards'`
Run: `make ci-guards-check`

Expected: FAIL.

- [ ] **Step 3: Implement the workflow changes**

`.github/workflows/ci.yml` `integration` reader:
- set `AGENTS_SANDBOX_IMAGE_CACHE_FROM: ${{ !(github.event_name == 'push' && (github.ref == 'refs/heads/main' || startsWith(github.ref, 'refs/tags/'))) && 'type=registry,ref=ghcr.io/inoio/agents-sandbox:buildcache' || '' }}`;
- keep the login step's same-repo condition unchanged;
- update the env/login comments: the package is publicly readable, fork PRs import anonymously with no token, and a fork stays read-only with no write token.

`.github/workflows/msb-pr.yml`: replace the conditional `cache-ref` expression with `cache-ref: ghcr.io/inoio/agents-sandbox:msb-buildcache`; update the header comment that described forks as uncached.

`.github/workflows/msb-suite.yml`:
- change the GHCR login step to `if: ${{ inputs.cache-ref != '' && (github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository) }}`;
- keep `AGENTS_SANDBOX_MSB_IMAGE_CACHE_FROM` set whenever `inputs.cache-ref != ''` and keep the containerd-store step at `inputs.cache-ref != ''` (forks need the store for registry cache import too);
- update comments: a fork PR still passes the ref and imports anonymously without login; only an uncached run (empty cache-ref, e.g. a dispatch without cache) skips the store setup.

Update `ci/check-ci-guards.sh` per Step 1.

- [ ] **Step 4: Run tests to verify they pass**

Run: `make test PKGS='./test/scripts' TEST='TestCIGuards'`
Run: `make ci-guards-check`
Run: `make actionlint`

Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add .github/workflows/ci.yml .github/workflows/msb-pr.yml .github/workflows/msb-suite.yml ci/check-ci-guards.sh test/scripts/ci_guards_test.go
git commit -m "ci: import the public build cache anonymously in forks"
```

---

## Task 5: Update specs, changelog, and retire this plan

**Files:**
- Modify: `.operator-shared/specs/ci/ci-pipeline.md`
- Modify: `.operator-shared/specs/ci/auxiliary-workflows.md`
- Modify: `.operator-shared/specs/ci/mutation-testing.md`
- Modify: `.operator-shared/specs/ci/hosted-msb-workflows.md`
- Delete: `.operator-shared/plans/2027-01-01-ci-capacity-pr-cache.md`
- Modify: `.operator-shared/plans/catalog.md` (remove this plan's entry)
- Create: `changelog.d/<PR-number>.changed.md` after opening the PR

- [ ] **Step 1: Update the CI specs**

In `ci-pipeline.md` document: `pull_request.types` includes `ready_for_review`; drafts run only `changes`/`changelog`/`lint` (required checks skipped by `if` report success; drafts cannot enter the queue); `changes` emits `image` from `ImagePattern` (list the four path roots and the exclusions) and fails closed on an undecidable base/tag; `integration-cache-writer` requires `code != 'false'` and `image == 'true'`; the GHCR cache package is public read-only, `integration` imports it anonymously for forks while login is same-repo only; guard invariants updated (types, draft clauses, image output/pattern, writer gate, login split). Remove statements that forks import nothing / get an empty cache-from and that the cache is private.

In `auxiliary-workflows.md` document CodeQL's `pull_request.types` with `ready_for_review` and the draft `if:` on `analyze`.

In `mutation-testing.md` document mutation's `pull_request.types` plus `ready_for_review` and its draft job gate.

In `hosted-msb-workflows.md` document `msb-pr.yml`'s `ready_for_review` type and draft gate, the unconditional `:msb-buildcache` cache ref, fork anonymous cache import, the same-repo login split, and that forks now enable the containerd store while only empty-cache-ref runs skip it.

- [ ] **Step 2: Add the changelog fragment**

After opening the PR, create `changelog.d/<PR-number>.changed.md` with one line:

`ci: skip expensive jobs on draft PRs, narrow the build-cache writer to image-affecting changes, and let fork PRs import the public cache.`

- [ ] **Step 3: Retire the plan**

Delete `.operator-shared/plans/2027-01-01-ci-capacity-pr-cache.md` and remove its entry from `.operator-shared/plans/catalog.md` (the durable clauses now live in the specs above; this file was the only implementation plan for the slice).

- [ ] **Step 4: Run the docs gate**

Run: `make check-docs`

Expected: PASS (`brain-check`, `docs-linkcheck`).

- [ ] **Step 5: Run the complete final gate**

Run: `make check` (clear any exported `PKGS` override).

Expected: every target PASS.

- [ ] **Step 6: Commit**

```bash
git add .operator-shared/specs/ci .operator-shared/plans/catalog.md changelog.d
git rm .operator-shared/plans/2027-01-01-ci-capacity-pr-cache.md
git commit -m "docs(ci): document PR gating and public cache policy"
```
