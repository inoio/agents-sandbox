---
description: 'The CLI entry points: cmd/agents-sandbox Cobra tree and the cmd/devtool Go helper.'
read_if: 'Adding or changing a CLI command, flag, or output renderer in cmd/agents-sandbox, or a devtool subcommand/flag in cmd/devtool.'
---

# cmd

## Coverage

- `cmd/agents-sandbox/` — the Cobra CLI
- `cmd/devtool/` — the Go helper behind the changed-file, backport, PR-review, CodeRabbit, check-wait, merge-queue, journeys-summary, and merged-branch cleanup commands

## Architecture

- `main.go` is the entry point; `commands_*.go` is one file per command area, with its `<area>_output.go` renderers beside it; `cli_*_test.go` holds the CLI integration tests, one per command/area.
- The command injection seams (the msb/docker/client mocks) and the root/tree/version/upgrade wiring live in `cli.go`/`commands.go`.

## `cmd/devtool` Index

- `cmd/devtool/` — separate main package (never shipped in the launcher binary); `scripts/devtool.sh` builds it into a fresh temporary directory and runs it, and an external `DEVTOOL` is validated and run instead. `main.go` dispatches the flat kebab-case subcommands `changed-files`, `changed-packages`, `changed-targets`, `release-branch`, `backport-audit`, `open-backport-pr`, `pr-review-state`, `pr-review-record`, `pr-review-resolve`, `pr-review-gate`, `coderabbit-allowance`, `request-coderabbit`, `request-coderabbit-review`, `wait-for-checks`, `wait-for-review`, `wait-for-greptile`, `enqueue-pr`, `journeys-summary`, `docs-examples`, `check-docs`, `docs-linkcheck`, `brain-check`, `rebase-status`, `upstream-drift`, `reviewed-releases`, `new-changelog-fragment`, `classify-changes`, `cleanup-merged-branches`, `ci-guards`, `fetch-base`, `coverage-patch`, `check-base-merge`, `check-deadcode`, `check-changelog`, and `event-base`; each wrapper owns option/env parsing, help, writers, and exit codes, composed commands call each other in-process, classification runs in-process through `internal/devtool/classify`, cancellation-aware commands exit 143/130 on `SIGTERM`/`SIGINT`. It resolves the Makefile root for `changed-targets` from `--make-root` or `DEVTOOL_REPO_ROOT` (set by the launcher; never `--repo` or the caller's working directory), and forwards git and gh stderr and status. `event-base` resolves the GitHub-event base commit through `internal/devtool/eventbase`, fetching the pull-request base through `basefetch` and propagating fetch/merge-base git failures. `main_test.go` and per-command `*_test.go` hold seam-driven pure CLI tests; `main_integration_test.go` (`//go:build integration`) holds repo-backed real-git tests. Helpers live in `internal/devtool/` (`backport/` owns the backport audit/porter; `changed/` owns diff/target mapping; `prreview/` owns review parsing, state, gate, record, resolve, and waits; `coderabbit/` owns allowance, request, and sweep; `checks/` owns `wait-for-checks`; `journeys/` owns the test2json report model and Markdown/HTML/summary renderers; `braincheck/` owns the Operator brain structural checks and diagnostics; `rebase/` owns rebase state resolution, the conflict-marker scan, and the report formatting; `drift/` owns the upstream drift merge-base report and formatting; `reviewed/` owns the reviewed-vs-latest release report, its GitHub Actions emissions, and its tracker issue body; `changelog/` owns changelog fragment checking and race-safe creation; `classify/` owns the change-classification patterns and path/line logic (`rules.go` is the CI guard's source of truth); `cleanup/` owns merged-branch/worktree cleanup eligibility, text/JSON rendering, and execution; `ciguards/` owns the CI guard checker; `enqueue/` owns merge-queue landing; `gh/`, `poll/`, `proc/` are shared leaves over a context-aware `gh` runner and bounded process-group children; `git/` holds patch-id/commit/merge helpers; `release/` owns release-branch resolution; `docs-examples` lives in `internal/docsexamples`; `docscheck/` owns the documentation link, fragment, and terminology checker behind `devtool check-docs`, `cmd/devtool/docs_linkcheck.go` is the wrapper composing `check-docs` and `docs-examples`, `basefetch/` owns hooks-disabled `--no-tags` base fetching and base resolution behind `devtool fetch-base`, `eventbase/` owns GitHub-event base-SHA resolution behind `devtool event-base`, `coveragepatch/` owns patch-coverage evaluation and orchestration behind `devtool coverage-patch`, `basemerge/` owns the trial-merge worktree and compile orchestration behind `devtool check-base-merge`, and `deadcodecheck/` owns dead-code report parsing, marker scanning, verdicts, and analysis orchestration behind `devtool check-deadcode`).

## `cmd/agents-sandbox` Index

- `main.go`, `cli.go`, `commands.go` — entry point, Cobra root, injection seams (msb/docker mocks), and root/tree/version/upgrade wiring.
- `commands_*.go` — one file per command area (run/shell, system, config incl. `config paths`, `config learn`, and `config harden`, inspect, storage/`df`); `<area>_output.go` — renderers (inspect rendering lives in `internal/view`); `constants.go`/`tree.go` — command and flag names plus `tree`.
- `completion.go`, `completion_test.go` — Cobra-native argument and flag value completion (dynamic read-only catalog sources, static enum and path completers, preflight isolation; `specs/cli/shell-completion.md`) and its tests.
- `cli_*_test.go` — CLI integration tests, one per command/area.
