---
description: 'Repo tooling - maintenance scripts, devtool, CI gates, the Go test harnesses, the docs site, Homebrew, the dev-VM image, and the repo skills.'
read_if: 'Working on scripts/, cmd/devtool/, internal/devtool/, ci/, test/, docs/, Formula/, .github/, .agents-sandbox/, or .agents/skills/.'
---

# Tooling and supporting trees

## Coverage

- `scripts/`, `cmd/devtool/`, `internal/devtool/`, `ci/`, `test/`, `docs/`, `Formula/`, `.github/`, `.agents-sandbox/`, `.agents/skills/`

## Architecture

- Three layers meet here: the **shell maintenance tools** in `scripts/`, the **Go devtool** in `cmd/devtool/` (with helper packages in `internal/devtool/`), and the **CI gate scripts** in `ci/`, all driven by the Go harnesses in `test/scripts/`; the **docs site** in `docs/` (Jekyll, just-the-docs); and the **dev-VM image** in `.agents-sandbox/` (multistage Dockerfile).
- `test/msb/` holds the shared msb test infrastructure: the untagged `driver` package and the `msb`-tagged suites, beside the per-package `test/scripts/` harnesses.

## `scripts/` Index

- `scripts/` — Repo-maintenance shell scripts: `cleanup-merged-branches.sh` (`make cleanup-branches`), `upstream-drift.sh`, `rebase-status.sh`, `surface-sweep.sh` (the release-surface sweep isolation helper; see `specs/testing/release-surface-testing.md`), `brain-check.sh` (the Operator brain's structural gate, `make brain-check`; see `guides/operator-brain-maintenance.md`), `new-changelog-fragment.sh` (creates a `changelog.d/` fragment from a type and description, numbering it with the next issue/PR number), `coverage-patch.sh` (local patch-coverage preflight over `coverage.out` and `.codecov.yml` ignore globs, refusing uncommitted Go, `.codecov.yml`, and `go.mod` changes, including ignored matches, on a probe isolated from hooks, fsmonitor, and inherited pathspec modes with no optional index writes, diffing merge-base..HEAD with plumbing `git diff-tree -M` for rename detection, and normalizing/fetching an unprefixed base under `origin/<base>` after resolving symbolic remote refs and using the fully qualified fetched ref, backed by `internal/coveragepatch`, behind `make coverage-patch`/`make coverage-patch-test`; see `specs/testing/test-coverage.md`), `check-base-merge.sh` (pre-push base-freshness check that normalizes an unprefixed base under `origin/<base>`, resolves symbolic remote refs, fetches the base and uses the fully qualified fetched ref, and merges it into a temporary worktree and runs `make compile-all` there when the base is not already contained in HEAD; the Git commands honor repository-local config and the compile executes the merged tree's Makefile with the invoking account's authority, so run only in a trusted checkout and pass only a trusted base; a fresh base exits without compiling, so use `make compile-all` for a fresh-base compile check; behind `make check-base-merge`/`make check-base-merge-test`), `fetch-base.sh` (fetches `<branch>` from `<remote>` into `refs/remotes/<remote>/<branch>` with an empty `core.hooksPath`, suppresses automatic maintenance, and prints the tracking ref; behind `make fetch-base-test`), the hermetic envelope driver `hermetic-envelope.sh` (`make test-scrubbed`/`test-hermetic`; see `specs/testing/test-isolation.md`), `with-run-lock.sh` (the per-checkout run lock every msb, mutation, and integration make target runs through; see `specs/testing/run-lock.md`), and the `devtool.sh` launcher, which builds and runs `cmd/devtool` from a fresh temporary directory (or runs an explicit `DEVTOOL`) and exports `DEVTOOL_REPO_ROOT`. `scripts/` no longer carries the changed-file tools, the backport audit/porter, or the PR-review/CodeRabbit/checks/enqueue cluster; see the `cmd/devtool/` section below. Every harness now lives in the Go `test/scripts` package; no bash test harness remains (see `specs/testing/shell-script-harnesses.md`).

## `cmd/devtool` and `internal/devtool` Index

- `cmd/devtool/` — stdlib Go entry point launched by `scripts/devtool.sh`, which builds it into a fresh temporary directory outside the checkout or runs an explicit `DEVTOOL`. `main.go` dispatches the flat kebab-case subcommands: `changed-files` (the local/branch diff, the single source of truth, with `--status`; behind `make changelog-presence`), `changed-packages` (Go package directories for `lint-changed`), `changed-targets` (the changed-file→`check`-target map behind `make check-local-changes`/`check-branch-changes`; its Makefile root is `--make-root`/`DEVTOOL_REPO_ROOT` (exported by the launcher), never `--repo` or the caller's working directory; see `specs/ci/quality-gates.md`), `release-branch`, `backport-audit`, `open-backport-pr`, and the PR-review workflow commands `pr-review-state`, `pr-review-record`, `pr-review-resolve`, `pr-review-gate`, `coderabbit-allowance`, `request-coderabbit`, `request-coderabbit-review`, `wait-for-checks`, `wait-for-review`, `wait-for-greptile`, and `enqueue-pr`. Each command wrapper owns option/env parsing, help text, writers, and exit codes; composed commands call each other in-process (state and enqueue evaluate the gate, wait-for-review runs the gate, wait-for-greptile records, the CodeRabbit request commands call allowance) rather than shelling out. Cancellation-aware commands cancel on `SIGTERM`/`SIGINT` and exit 143/130; commands that call the classifier locate `ci/classify-changes.sh` under `DEVTOOL_REPO_ROOT` and fail closed naming it when absent. `main_test.go` and per-command `*_test.go` hold seam-driven CLI tests; `main_integration_test.go` (`//go:build integration`) holds real-git repo tests. `changed-targets` maps changed `cmd/devtool/`/`internal/devtool/` sources to the relevant `*-test` harness targets as well as the general gates.
- `internal/devtool/` — helper packages not imported by the launcher: shared leaves `proc/` (bounded child execution in its own process group, temp-file stdout/stderr capture, TERM→grace→KILL teardown, typed command error carrying stderr and exit status), `gh/` (context-aware `gh` runner over `proc`, typed errors, JSON/pagination decoding, shared pull-request/review/comment/event/label/changed-file/account/repo types), `poll/` (injectable clock/sleeper, deadline, backoff), and `git/` (git invocation behind the `SetCommand`/`SetInputCommand` test seams, typed command errors with stderr/exit status, patch-id, commit-list, merge-tree/attribute/config/fetch-by-SHA/resolve helpers); domain packages `prreview/` (CodeRabbit summary/review-body parsing and review classification, state snapshot/tables, gate clauses, record, resolve, wait-for-review, wait-for-greptile), `coderabbit/` (allowance, request, scheduled sweep), `checks/` (`wait-for-checks`), `enqueue/` (single/manual-stack/native-stack merge-queue landing), `backport/` (audit/porter logic, marker matching, PR/debt formatting, script-compatible exit statuses), `changed/` (diff rules, package projection, Makefile full-target read behind a make seam, `changed.MapTargets` target map), and `release/` (`sort -n`-compatible signed/fractional release-branch parsing/ordering, reused by the backport commands). Default tests use seams (no ambient `git`/`gh`/`make`); real-git/make cases sit in `//go:build integration` files with host git config isolated.

## `test/` Index

- `test/msb/driver/` — the shared, untagged driving support for the `msb`-tagged suites: harness table, output helpers, pty session, child-environment and home-seeding helpers, and the launcher build/prebuild/cleanup steps; its unit tests run in the default `make test`.
- `test/msb/startup/` — the `msb`-tagged startup smoke: starts every registered harness in a real microsandbox VM under a sized pty and asserts it reaches its TUI and exits (`smoke_msb_test.go`, `docker_storage_msb_test.go`, `main_test.go`). See `specs/testing/msb/harness-smoke-tests.md`.
- `test/msb/journeys/` — the `msb`-tagged harness-journey acceptance suite (`make test-msb-journeys JOURNEY=… HARNESS=…`): Given/When/Then steps (`model.go`, `steps_*.go`, `assert_*.go`, `wait.go`, run by `runner.go`), journey definitions (`uc1.go`, `core_session.go`, `login_journey.go`, …), a journey × harness matrix with derived exemptions (`table.go`), per-harness adapters (`harness*.go`), provider browser-login callbacks and MCP OAuth journeys (`login_journey.go`), a fake host browser (`host_browser.go`), a host-side stub model speaking OpenAI chat, Anthropic Messages, and OpenAI Responses (`stub_*.go`), and a stub OAuth authorization server guarding a stub MCP server (`stub_oauth.go`); `JOURNEYS.md` is the generated scenario catalogue. Everything but the host runner `*_msb_test.go` is untagged, so the completeness and catalogue tests run in the default `make test`. See `specs/testing/msb/msb-journeys.md`.
- `test/scripts/` — Go harnesses for the standalone `scripts/`, `ci/`, and devtool tools: drives shell tools through `RunScript` and devtool subcommands through `RunDevtool` with `gittest` fixtures and re-exec fakes, all `*_helpers_test.go`/`*_test.go` in the package; `main_test.go` installs the fail-fast mocks and dispatches the fakes, one `<tool>_test.go` per migrated harness. See `specs/testing/shell-script-harnesses.md`.

## `ci/` Index

- The gate scripts: `check-docs.sh` (doc link/style gate), `check-deadcode.sh` + `deadcodecheck/` (dead-code gate driver and helper), `check-changelog.sh` (changelog fragments), `check-ci-guards.sh` (the `github.event_name`/`on.pull_request.types` invariants and the four exempt-path copies), `check-shell-portability.sh` (the bash-3.2/BSD lexical guard over the tracked `*.sh` files, `make shell-portability`; see `guides/shell-portability.md`), `event-base.sh` (the single base-SHA resolver), and `classify-changes.sh` (the `changes` job's `code`/`exec` classification); see `specs/ci/ci-pipeline.md`. Their harnesses are Go `test/scripts/*_test.go` tests.

## `docs/` Index

- Navigation groups pages by user need (Get started / Guides / Recipes / Configuration / Concepts / Reference); per-feature pages live in `configuration/`, C4/lifecycle diagrams in `diagrams/*.puml`, and `vendor/` is a gitignored gem bundle.

## `.github/` Index

- `workflows/` — `ci.yml`, `msb.yml` (nightly/dispatch KVM acceptance), `pages.yml`, `codeql.yml`, `fuzz.yml`, `mutation.yml`, `backport-audit.yml`.
- `stubs/*.tbd` — macOS framework/library stubs the darwin cross-build needs (see `specs/release/darwin-cross-compile.md`); `ISSUE_TEMPLATE/`, `PULL_REQUEST_TEMPLATE.md`, `dependabot.yml`.

## `Formula/` Index

- `agents-sandbox.rb` — Formula for macOS install.

## `.agents-sandbox/` Index

- `Dockerfile`, `config.yaml`, `*.sh`, `opencode2/` — dev environment image (go, msb, docker, …) and its provisioning; the Dockerfile is multistage, one stage per toolchain component (`system`/`fetch`/`go`/`zig`/`extras`).

## `.agents/skills/` Index

- `release/` — the release runbook (`SKILL.md`, `RELEASE-NOTES.md`, `NON-GO-DEPS.md`); `bare-worktrees/` — the bare-checkout layout this repo uses.
- `handle-pr-feedback/`, `maintain/`, `pr/` — repo-adapted skills: the PR-mergeability loop (with the review-churn park protocol and the review-gate call before landing), the GitHub maintainer flow, and the PR-body template.
- `opencode2-self-management/`, `opencode2-probe/`, `terminal-reset/` — runbooks retired from the shared brain (the `session.compact` API, driving the opencode2 daemon's event stream, and verifying the post-attach terminal reset).
- `upstream-drift/`, `rebase-status/` — the two reporter scripts (`scripts/upstream-drift.sh`, `scripts/rebase-status.sh`) for checking how far `origin/main` moved before a rebase, and the state of an in-progress rebase.
- `correctness-review/` — a maintainer-run correctness review (cross-component bugs, invariant bypasses, under-asserting tests, overstated docs), the third axis beside `code-review`; ships `RULES.md` (14 families), `mine.sh`+`corpus.tsv` (the mined Greptile corpus), and `validation.md` (RED/GREEN records).
