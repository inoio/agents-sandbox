---
description: 'Implementation spec for #1383 slice 6: move ci/classify-changes.sh into internal/devtool/classify and devtool classify-changes, update workflows and CI guards.'
read_if: 'Implementing #1383 or devtool classify-changes; change classification code/exec/harness, ci/check-ci-guards.sh rules parsing, changes or msb-pr workflow gates.'
---

# Port `ci/classify-changes.sh` to `devtool classify-changes` (#1383, slice 6)

Part of [#1380](https://github.com/inoio/agents-sandbox/issues/1380). This slice is atomic: the Go package, CLI,
devtool's in-process classifier, workflow calls, and the CI guard's source of truth must move together or there would be
two classifiers or a broken gate. The base-SHA resolver stays untouched in this slice (it was later ported to `devtool event-base`).

## Goal

Make the change classifier a Go package with one source of truth, expose it as `devtool classify-changes`, remove
devtool's last shell-out dependency, and point the `changes` and `msb-pr` gates at the devtool launcher.

## Contract

Command: `devtool classify-changes <changed-files-list>`

- Exactly one readable path argument; wrong arity prints
  `classify-changes: usage: devtool classify-changes <changed-files-list>` to stderr, exit 2. Missing/unreadable path
  prints `classify-changes: cannot read changed-files list: <path>` exit 1 and no `code=` stdout.
- Read the whole file as newline-separated paths with shell/grep line semantics: empty file has zero lines; a single
  trailing newline terminates the last line and does not add an empty path; an interior blank line is a real line and
  classifies as non-inert. Handle files well over 64 KiB without scanner limits.
- Print exactly three lines:

```
code=<true|false>
exec=<true|false>
harness=<true|false>
```

- Classification patterns are exactly the current ones:
  - inert: `^(docs/|\.operator-shared/|Formula/|\.github/ISSUE_TEMPLATE/|\.agents-sandbox/|\.idea/|internal/testutil/)|\.md$|^\.gitignore$|^\.coderabbit\.yaml$`;
    `code=false` iff every path matches inert.
  - `exec=true` iff `code=true` or any path matches `^docs/`.
  - harness: `^(cmd/agents-sandbox/|internal/agent/|internal/runoptions/|internal/termio/|internal/configpaths/|internal/git/|internal/hostlock/|internal/sysinfo/|internal/sandbox/(analyser/|channel/|detached/|docker/|image/|learn/|learnapply/|msb/|naming/|options/|prepare/|pressure/|readback/|reprovision/|runtime/|session/|transfer/|vm/)|test/msb/|scripts/with-run-lock\.sh$|Makefile$|\.github/workflows/msb)|^go\.(mod|sum)$`;
    `harness=true` iff any path matches.
- Do not add the command to `cancellationAwareCommands`.

## Implementation shape

- Create `internal/devtool/classify/`:
  - `rules.go` with raw-string constants `InertPattern`, `DocsPattern` (`^docs/`), `HarnessPattern` exactly as above.
    This file is the source the CI guard reads.
  - `classify.go` with `type Result struct { Code, Exec, Harness bool }`, compiled regexes, `Paths(paths []string)
    Result`, and `Lines(content string) []string` implementing the file line semantics above. The exec derivation must
    contain the exact line `if code || docsPattern.MatchString(path) {` so the guard can pin it.
  - Unit tests for patterns, line semantics (empty, trailing newline, interior blank line, large list), docs-only
    (`code=false`, `exec=true`), all inert sets, harness positives/exclusions, and result output.
- Create `cmd/devtool/classify_changes.go` with usage/help, file read, `classify.Lines`, result printing and exit codes.
  Register `classify-changes` in `cmd/devtool/main.go` (root help, missing-subcommand list, switch).
- `internal/devtool/prreview/classify.go`: replace temp-file + shell execution with `classify.Paths(paths).Code`, keeping
  the existing `ClassifyChanges(ctx, deps, paths) (bool, error)` and `Deps.Classifier` seam for now (returns nil error;
  a later cleanup slice removes the now-unused `DEVTOOL_REPO_ROOT` plumbing). Remove shell temp/close seams and
  shell-specific tests; rewrite `internal/devtool/prreview/classify_test.go` to test code classification through the
  package (including docs/code/harness inputs) and update gate/coderabbit tests that asserted missing-script/
  DEVTOOL_REPO_ROOT failures to assert the new in-process behavior.

## Workflows and CI guards

- `.github/workflows/ci.yml` `changes` job: add pinned `actions/setup-go` (`go-version-file: .go-version`, `cache: true`,
  same SHA as other jobs) before the classify step; replace `ci/classify-changes.sh /tmp/changed.txt` with
  `./scripts/devtool.sh classify-changes /tmp/changed.txt`, keeping the three-line extraction and fail-closed/tag logic.
  Keep the `changes` run body pipe-free. `changelog` still calls the base resolver and gains no setup-go in that slice; both later move to devtool.
- `.github/workflows/msb-pr.yml` `harness` job: add pinned `actions/setup-go`; replace
  `ci/classify-changes.sh /tmp/changed.txt | sed -n 's/^harness=//p'` with
  `./scripts/devtool.sh classify-changes /tmp/changed.txt | sed -n 's/^harness=//p'`; keep fail-closed otherwise.
- Delete `ci/classify-changes.sh` after parity.
- `ci/check-ci-guards.sh`: point the classifier source at `internal/devtool/classify/rules.go` (read `InertPattern` raw
  literal and decode the same globs into the canonical exempt set); assert `rules.go` carries `DocsPattern` = `^docs/`
  and `classify.go` carries the exact exec-derivation line above; replace workflow-call token/invariant checks from
  `ci/classify-changes.sh` to `./scripts/devtool.sh classify-changes` (in `ci.yml` and `msb-pr.yml`); require the
  `actions/setup-go` step in the `changes` and `msb-pr` harness jobs where devtool is called; remove the shell-classifier
  early-exit-pipe source checks that no longer apply while keeping the workflow `changes` pipe-free and general shell
  pipe checks.
- Update `test/scripts/ci_guards_test.go`: fixture writer creates `internal/devtool/classify/rules.go` and `classify.go`
  with the canonical content; rewrite mutation cases (`InertPattern` alternative drift, `DocsPattern` drift, exec
  derivation mutation, workflow call path drift, missing setup-go; keep the pipe-guard and workflow fixtures using the
  devtool call token).
- Update `internal/devtool/changed/changed.go` target map: remove the `ci/classify-changes.sh` entry; make changes to
  `internal/devtool/classify/*` select `classify-changes-test` and `ci-guards-check` (as well as generic Go targets); map
  the harness test; update `test/scripts/changed_targets_test.go`.

## Tests and parity

- Convert `test/scripts/classify_changes_test.go` from `RunScript` to `RunDevtool` (`classify-changes <list>`), keeping
  every fixture including the >64 KiB code/docs/inert lists, all harness cases, process inputs, suite-package and
  exclusion tests, plus missing-file and usage/help coverage. `RunDevtool` plus `trackDevtoolInputs` is the oracle.
- Keep `make classify-changes-test` and `make ci-guards-check-test` green; add guard fixture coverage for each changed
  invariant. Add package tests for every pattern branch and line edge case.

## Wiring and docs

- Update all references to `ci/classify-changes.sh` and the "only retained shell dependency" statements in
  `.operator-shared/specs/ci/ci-pipeline.md`, `.operator-shared/specs/ci/quality-gates.md`,
  `.operator-shared/specs/ci/review-gate.md`, `.operator-shared/specs/ci/hosted-msb-workflows.md`,
  `.operator-shared/index/cmd.md`, `.operator-shared/index/tooling.md` and
  `.operator-shared/specs/testing/shell-script-harnesses.md`. Document that the base-SHA resolver remains bash in that slice (later ported to `devtool event-base`).
- `Makefile`: `classify-changes-test` tests the new command; keep `ci-guards-check` targets.
- Add `changelog.d/<PR>.changed.md`.

## Acceptance

- `go test ./internal/devtool/classify ./internal/devtool/prreview ./internal/devtool/coderabbit ./test/scripts -run 'TestClassify|TestReviewGate|TestCIGuards|TestChangedTargets'`
- `make classify-changes-test`, `make ci-guards-check`, `make ci-guards-check-test`, `make actionlint` and `make check`
- No tracked `ci/classify-changes.sh`; `changes` and `msb-pr` gates use devtool.

## Non-goals

- Porting the bash base-SHA resolver (later ported in `devtool event-base`).
- Removing the now-unused `DEVTOOL_REPO_ROOT` classifier plumbing from PR-review/CodeRabbit commands (next slice).
