---
description: 'Design for porting ci/check-deadcode.sh and ci/deadcodecheck to devtool check-deadcode over internal/devtool/deadcodecheck, removing test-only environment seams.'
read_if: 'Implementing or reviewing devtool check-deadcode, the dead-code gate analysis orchestration, report parsing/marker scanning, or the fake-go temp-repo harness.'
---

# Port `ci/check-deadcode.sh` + `ci/deadcodecheck` to `devtool check-deadcode`

Stacked on the check-base-merge port. The dead-code gate moves its driver and checker into
`internal/devtool/deadcodecheck` behind `devtool check-deadcode`, with the analysis matrix and
`//deadcode:ignore` verdict in one process.

## Goal

Preserve the gate's analysis matrix, exit statuses (0 clean, 1 diagnosis, 2 untrusted analysis or
bad input), `PKG` scoping with stale-marker skipping, `TAGS` single-configuration override (including
empty `TAGS` selecting `no-tags`), `DEADCODE_VERSION` requirement, `CGO_ENABLED=1` child
environment, report parsing, marker scanning, diagnostics, and exit codes while deleting
`ci/check-deadcode.sh` and `ci/deadcodecheck` and removing the test-only `DEADCODE_FIXTURE_DIR`,
`DEADCODE_FILES`, and `DEADCODE_CHECKER` seams.

## Decisions

- **Command and package:** `devtool check-deadcode` in `cmd/devtool/check_deadcode.go` over
  `internal/devtool/deadcodecheck`. The package keeps the existing parse/scan/check/diagnosis logic
  and adds `Run(ctx, runner, repo, options, stdout, stderr) int`.
- **In-process checker:** the checker no longer builds or invokes a separate binary; `Run` parses
  each `deadcode -json` payload and evaluates markers in-process. The command resolves the repository
  from the CWD and calls `Run`.
- **Analysis seams:** `proc.Runner` is injected. For each build-tag configuration `Run` invokes
  `go run golang.org/x/tools/cmd/deadcode@<version> -json -tags <tags> <pkg>` with
  `basefetch.Environment({"CGO_ENABLED":"1"})`, parses stdout, and forwards the child stderr. It gets
  source paths with `git ls-files '*.go'` through the same runner and environment. Package tests fake
  the runner; default tests spawn neither real `go` nor real `git`.
- **Environment mapping:** `DEADCODE_VERSION` is required (missing or empty: exit 2 naming the
  example); `PKG` defaults to `./...`; unset `TAGS` runs the four-configuration matrix
  (`microsandbox_ffi_path`, `integration microsandbox_ffi_path`, `msb microsandbox_ffi_path`,
  `integration msb microsandbox_ffi_path`), while `TAGS` set to any value (including empty) selects
  that one configuration with spaces mapped to `+` in its report name (`no-tags` when empty).
- **Diagnostics and statuses:** bad report payloads, unreadable reports/sources/path list, or failed
  analysis exit 2 without reporting a diagnosis; unmarked findings, stale markers, and unusable
  markers print `Diagnosis.Report()` on stdout and exit 1; an empty diagnosis prints nothing and exits
  0. `PKG` other than `./...` prints the scoped notice on stdout and skips stale-marker reporting.
- **Removed seams and tests:** `ci/deadcodecheck` package tests move under
  `internal/devtool/deadcodecheck`; CLI flag tests are replaced by package `Run` and command seam
  tests. `test/scripts/deadcode_test.go` drives `RunDevtool` in go-git temp repos with a fake `go`
  executable that emits fixture `-json` payloads per configuration, covering the matrix, findings,
  stale/unusable markers, malformed payloads, missing tracked sources, scoped runs, test/ filtering,
  and analysis failure.
- **Command metadata:** registry entry `check-deadcode` has `cancellationAware: false`,
  `cancelsChildrenOnSignal: true`.

## Wiring and docs

- Delete `ci/check-deadcode.sh` and move `ci/deadcodecheck` to `internal/devtool/deadcodecheck`.
- Point `make deadcode` at `DEADCODE_VERSION=... PKG=... TAGS=... ./scripts/devtool.sh check-deadcode`;
  `make deadcode-test` runs the package tests and the `Deadcode` harness.
- Update changed targets: remove `ci/check-deadcode.sh` and `ci/deadcodecheck/*`, map
  `internal/devtool/deadcodecheck/*` and `cmd/devtool/check_deadcode{,_test}.go` to `deadcode-test`,
  add `deadcode-test` to generic devtool selection, and update both changed-target test files.
- Update active docs (`specs/ci/quality-gates.md`, `specs/testing/shell-script-harnesses.md`,
  `guides/dead-code-detection-go.md`, `CONTRIBUTING.md`, `index/{tooling,cmd,internal}.md`), fold
  durable clauses, delete this plan/spec and its catalog entry, add a changelog fragment.

## Non-goals

- Changing the dead-code analysis matrix or marker syntax/semantics.
- Replacing `make deadcode` with a `go test` integration gate.
- Keeping compatibility environment seams for fixture reports, file lists, or prebuilt checkers.

## Acceptance

- Package/CLI tests and `make deadcode-test` pass; `ci/check-deadcode.sh` and `ci/deadcodecheck` are
  deleted; `make fmt`, `make lint`, `make brain-check`, and the focused harness tests pass.
