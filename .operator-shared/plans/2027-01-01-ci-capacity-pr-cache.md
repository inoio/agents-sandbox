---
description: 'CI-capacity subspec 2: draft/ready-PR gating, image-affecting cache-writer narrowing, and a public read-only BuildKit cache so fork PRs get warm builds.'
read_if: 'Implementing draft PR CI gating, ready_for_review, the classify image output, integration-cache-writer narrowing, or public BuildKit cache/fork PR login handling.'
---

# CI capacity: PR gating and cache

Subspec 2 of the CI runner-capacity split. Siblings: [triggers and nightly](2027-01-01-ci-capacity-triggers-nightly.md),
[merge queue](2027-01-01-ci-capacity-merge-queue.md), [msb shards](2027-01-01-ci-capacity-msb-shards.md).

## Constraint and facts

GitHub Free caps the org at 20 concurrent hosted jobs. Draft PRs need no gate; the expensive PR jobs should wait
until the PR is marked ready. BuildKit caches are per-image registry tags; fork PRs are cold today only because their
read-only token has no `packages` scope and the GHCR package is private.

## Draft and ready-PR gating

- Add `ready_for_review` to `ci.yml`'s `pull_request.types` (keep `opened`, `synchronize`, `reopened`, `labeled`;
  `ci/check-ci-guards.sh` pins the set).
- Gate PR jobs on `github.event.pull_request.draft != true`:
  `github.event_name != 'pull_request' || github.event.pull_request.draft != true`.
- Draft PRs run only the cheap trio: `changes`, `changelog`, `lint`.
- Drafts skip `test`, `race`, `deadcode`, `hermetic`, `mutation`, `CodeQL`, and every label/msb/integration job;
  `ready_for_review` triggers the full ready-PR set. A draft push triggers the workflow but its skipped jobs cost
  no runners; drafts cannot enter the merge queue.
- Draft-gating applies to `mutation.yml` and `codeql.yml` PR jobs too; `CodeQL`'s `ruby` entry is addressed by the
  triggers/nightly subspec.
- Labels are persistent and the preflight path; their semantics live in the
  [merge-queue subspec](2027-01-01-ci-capacity-merge-queue.md).

## Image-affecting cache-writer narrowing

- `integration-cache-writer` remains the single writer of `ghcr.io/inoio/agents-sandbox:buildcache` on code-affecting
  `push main`, but now runs only when the changeset is **image-affecting**.
- Add a classifier output `image` in `internal/devtool/classify` with pattern
  `^(internal/sandbox/image/|internal/agent/|internal/sandbox/guest/|internal/sandbox/mounts/)` and emit `image=` from
  `devtool classify-changes`.
  - `internal/sandbox/image/**` renders the Dockerfile and embeds `data/` + `guestcmd/` build-context files.
  - `internal/agent/**` supplies every `ImageSpec` (install commands, versions, owned paths), embedded opencode
    config and `ReportingHooks()` files.
  - `internal/sandbox/guest/**` supplies `HelperPath` and `Event*` names baked into rendered hooks/Dockerfile.
  - `internal/sandbox/mounts/**` supplies `WorkspaceMountPath`/`VMHomeDir` baked into rendered agent configs.
  - Excluded because they do not change rendered bytes: `go.mod`/`go.sum` (guestcmd builds stdlib-only with
    `GOPROXY=off`), `Makefile`, `internal/notify/assets` (host-side notify), and the non-rendering
    `internal/sandbox/image` helpers (docker client, state, logging).
- `integration-cache-writer` requires `needs.changes.outputs.code != 'false'` and
  `needs.changes.outputs.image == 'true'`; `image=true` on an unresolvable base (fail-closed like `code`/`harness`).
- A stale cache only costs build time (a miss never fails a build); `integration-fresh` and release tags prove
  uncached builds.

## Public read-only cache for fork PRs

- Make the GHCR BuildKit caches (`ghcr.io/inoio/agents-sandbox:buildcache` and `:msb-buildcache`) **publicly
  readable**. Writes stay token-gated and single-writer: `integration-cache-writer` on `main` (`packages: write`) and
  nightly `msb` smoke (`cache-write: matrix.suite == 'smoke'`); PR and queue runs remain read-only. Before making a
  package public, verify it carries only these cache tags and its layers hold no secrets or private host CA material
  (the CI build context uses none); if the package mixes other tags, publish a dedicated public cache package.
- Fork PRs pass the same `cache-ref` as same-repo PRs and import the cache anonymously: `docker login` steps in
  `msb-suite.yml` and `ci.yml`'s `integration` reader run only for same-repo/non-PR runs; fork PRs get no token and no
  login, while `AGENTS_SANDBOX_IMAGE_CACHE_FROM` / `AGENTS_SANDBOX_MSB_IMAGE_CACHE_FROM` stay set. Anonymous `403`
  disappears once the package is public, so fork PRs get warm prebuilds and warm integration builds.
- Fork PRs remain unable to write (`cache-write: false`, no write token); no secrets go to fork code and
  `pull_request_target` is not used. A fork PR still needs maintainer approval before its first run.

## Implementation touchpoints

- `.github/workflows/ci.yml`: `pull_request.types` + draft conditions; writer `image` gate; integration reader login
  and cache-from condition for forks.
- `.github/workflows/msb-suite.yml`: login condition split from cache-ref presence so forks import anonymously;
  caller matrix changes belong to the msb-shards subspec.
- `.github/workflows/mutation.yml` and `.github/workflows/codeql.yml`: draft gating.
- `internal/devtool/classify` (`rules.go`, `classify.go`, tests) and `cmd/devtool` classify-changes output; fixtures
  in `test/scripts/classify_changes_test.go` and `ci/check-ci-guards.sh` pin the `image` output and writer condition.
- Specs: `.operator-shared/specs/ci/ci-pipeline.md`, `auxiliary-workflows.md`, `mutation-testing.md`,
  `hosted-msb-workflows.md` (login split); package visibility is a manual admin action.

## Verification

- `make test PKGS='./internal/devtool/classify/...'`, classifier fixture tests, `make ci-guards-check` and its
  fixtures; `make check-docs` for the brain updates.
