---
description: 'The CLI entry points: cmd/agents-sandbox Cobra tree and the cmd/devtool Go helper.'
read_if: 'Adding or changing a CLI command, flag, or output renderer in cmd/agents-sandbox, or a devtool subcommand/flag in cmd/devtool.'
---

# cmd

## Coverage

- `cmd/agents-sandbox/` — the Cobra CLI
- `cmd/devtool/` — the stdlib Go helper behind the changed-file and backport tools

## Architecture

- `main.go` is the entry point; `commands_*.go` is one file per command area, with its `<area>_output.go` renderers beside it; `cli_*_test.go` holds the CLI integration tests, one per command/area.
- The command injection seams (the msb/docker/client mocks) and the root/tree/version/upgrade wiring live in `cli.go`/`commands.go`.

## `cmd/devtool` Index

- `cmd/devtool/` — separate main package (never shipped in the launcher binary); `scripts/devtool.sh` builds it into a fresh temporary directory and runs it, and an external `DEVTOOL` is validated and run instead. `main.go` dispatches `changed-files`, `changed-packages`, `changed-targets`, `release-branch`, `backport-audit`, and `open-backport-pr`, owns option parsing/root and per-command help/exit codes, resolves the Makefile root for `changed-targets` from `--make-root` or `DEVTOOL_REPO_ROOT` (set by the launcher; never `--repo` or the caller's working directory), and forwards git and gh stderr. `main_test.go` holds seam-driven pure CLI tests; `main_integration_test.go` (`//go:build integration`) holds repo-backed real-git tests. Helpers live in `internal/devtool/` (`backport/` owns the backport audit/porter and raw-JSON gh parsing; `git/` holds shared patch-id/commit helpers; `release/` owns release-branch resolution).

## `cmd/agents-sandbox` Index

- `main.go`, `cli.go`, `commands.go` — entry point, Cobra root, injection seams (msb/docker mocks), and root/tree/version/upgrade wiring.
- `commands_*.go` — one file per command area (run/shell, system, config incl. `config paths`, `config learn`, and `config harden`, inspect, storage/`df`); `<area>_output.go` — renderers (inspect rendering lives in `internal/view`); `constants.go`/`tree.go` — command and flag names plus `tree`.
- `completion.go`, `completion_test.go` — Cobra-native argument and flag value completion (dynamic read-only catalog sources, static enum and path completers, preflight isolation; `specs/cli/shell-completion.md`) and its tests.
- `cli_*_test.go` — CLI integration tests, one per command/area.
