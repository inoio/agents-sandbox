---
description: 'Implementation spec for #1383 slice 4: port scripts/upstream-drift.sh to devtool upstream-drift over the shared git runner.'
read_if: 'Implementing #1383 or devtool upstream-drift; upstream commits/files/overlap report, --no-fetch, --quiet, git failure contract.'
---

# Port `upstream-drift.sh` to `devtool upstream-drift` (#1383, slice 4)

Part of [#1380](https://github.com/inoio/agents-sandbox/issues/1380). Self-contained and small; uses the existing
`internal/devtool/git` runner.

## Goal

Move the read-only upstream drift reporter into `devtool upstream-drift`, preserving its output and always-0-on-success
behavior while sharing git invocation and error propagation with the other devtool commands.

## Contract

Command: `devtool upstream-drift [--base <ref>] [--repo <dir>] [--no-fetch] [--quiet]`

- Defaults: `--base origin/main`, `--repo` the current working directory, fetch on, quiet off.
- Missing option values print `<cmd>: --base needs a ref` / `<cmd>: --repo needs a directory` exit 2; unknown argument
  `<cmd>: unknown argument: <arg>` exit 2; `-h`/`--help` prints help to stdout and exits 0.
- Repository probe `git -C <repo> rev-parse --git-dir`; failure prints `upstream-drift: not a git repository: <repo>`
  exit 2.
- Unless `--no-fetch`: run `git fetch --quiet origin`; on failure write any captured git stderr, then
  `upstream-drift: git fetch origin failed (use --no-fetch to compare against local refs)` and exit 2.
- Verify base with `git rev-parse --verify --quiet <base>^{commit}`; failure prints
  `upstream-drift: upstream ref not found: <base>` exit 2.
- Run `git merge-base <base> HEAD`; if it fails with no merge-base (exit 1 with no meaningful stderr/empty output),
  print `upstream-drift: no merge-base between <base> and HEAD` exit 2; other git failures propagate git stderr and
  exit status.
- Collect `git log --oneline <merge-base>..<base>` and `...HEAD`, and `git diff --name-only` (sorted bytewise) for each
  side; overlap is the sorted intersection. Unexpected git failures in log/diff/overlap commit listing propagate
  captured stderr and git exit status.
- Output exactly (spacing as shown):

```
upstream drift: base=<base> merge-base=<first 12 chars>
  upstream commits since merge-base: <n>
  branch commits since merge-base:   <n>
  upstream files changed:            <n>
  branch files changed:              <n>
  files changed on both sides:       <n>

Likely conflict sites (changed on both sides):
  <overlap path>
```

(or `No file changed on both sides in the final trees - likely a clean rebase.` when overlap is 0). Unless `--quiet`:
when upstream commits > 0 print blank line, `Upstream commits:`, and each `oneline` indented two spaces; when overlap
> 0 print blank line, `Upstream commits touching the overlap:`, and `git log --oneline <merge-base>..<base> -- <overlap
paths...>` indented two spaces.
- Exit 0 for every successful report, drift or not.
- Do not add the command to `cancellationAwareCommands`.

## Implementation shape

- Create `internal/devtool/drift/` with options and
  `Run(ctx, runner git.Runner, options, stdout, stderr) int`; use `git.DefaultRunner()`/`context.Background()` from the
  CLI. Keep count/formatting helpers pure.
- Tests with a fake `git.Runner` for: fetch success/failure (stderr preserved + exit 2), missing base, no merge-base vs
  real git failure, upstream/branch logs and diffs, sorted overlap, quiet vs full output, overlap commit failure, and
  git stderr/exit propagation.
- Create `cmd/devtool/upstream_drift.go` and register `upstream-drift` in `cmd/devtool/main.go` (root help,
  missing-subcommand list, switch).

## Tests and parity

- Convert `test/scripts/upstream_drift_test.go` from `RunScript` to `RunDevtool`; keep the go-git fixtures, counts,
  overlap/clean-rebase, quiet and usage assertions. Add CLI `--help` and missing-value coverage and a failing-git
  contract test asserting stderr and exit status propagation.
- `RunDevtool` plus `trackDevtoolInputs` is the parity oracle.

## Wiring and docs

- Delete `scripts/upstream-drift.sh` after parity passes.
- Update `.agents/skills/upstream-drift/SKILL.md` commands to `./scripts/devtool.sh upstream-drift` and its option notes.
- `Makefile`: keep `upstream-drift-test` (through `RunDevtool`). Update `internal/devtool/changed/changed.go` target
  mapping and `test/scripts/changed_targets_test.go`.
- Update `.operator-shared/index/cmd.md`, `.operator-shared/index/tooling.md`,
  `.operator-shared/specs/ci/quality-gates.md` and `.operator-shared/specs/testing/shell-script-harnesses.md`.
- Add `changelog.d/<PR>.changed.md`.

## Acceptance

- `go test ./internal/devtool/drift ./test/scripts -run 'TestUpstreamDrift|TestChangedTargets'`
- `make upstream-drift-test` and `make check`
- No tracked `scripts/upstream-drift.sh`.

## Non-goals

- Changing drift semantics or fetching a configurable remote.
- Porting the bash base-SHA resolver (later ported in `devtool event-base`).
