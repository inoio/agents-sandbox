---
description: 'TDD implementation plan for #1383 slice 4: port scripts/upstream-drift.sh to devtool upstream-drift over the shared git runner.'
read_if: 'Executing #1383 upstream-drift: internal/devtool/drift runner, cmd/devtool upstream-drift command, RunDevtool parity tests, wiring.'
---

# Port `upstream-drift.sh` to `devtool upstream-drift` — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Move the read-only upstream drift reporter from bash into `devtool upstream-drift`, preserving output, `--quiet`, `--no-fetch`, and success exit 0 while using the shared git runner and error contract.

**Architecture:** `internal/devtool/drift` resolves the merge base and report data through `git.Runner`, computes sorted file sets/overlap, and formats the report; `cmd/devtool/upstream_drift.go` owns argument parsing, cwd resolution, and writers.

**Tech Stack:** Go stdlib (`context`, `slices`, `sort`, `strings`), `internal/devtool/git`, existing `test/scripts` `RunDevtool` harness.

**Spec:** `.operator-shared/plans/2026-12-30-1383-upstream-drift.md`

## Global Constraints

- Command: `devtool upstream-drift [--base <ref>] [--repo <dir>] [--no-fetch] [--quiet]`; defaults `base=origin/main`, repo cwd, fetch on, quiet off.
- Exact usage errors: `upstream-drift: --base needs a ref` / `--repo needs a directory` / `unknown argument: <arg>` on stderr exit 2; `-h`/`--help` stdout exit 0.
- Repository probe failure prints `upstream-drift: not a git repository: <repo>` exit 2.
- Fetch failure writes captured git stderr when present, then `upstream-drift: git fetch origin failed (use --no-fetch to compare against local refs)` exit 2.
- Base verification failure prints `upstream-drift: upstream ref not found: <base>` exit 2, swallowing git stderr.
- No merge-base prints `upstream-drift: no merge-base between <base> and HEAD` exit 2; other merge-base failures propagate git stderr and status.
- Any later unexpected git failure propagates captured stderr and `git.ExitStatus(err)`.
- Report success always exits 0, drift or not. Do not add to `cancellationAwareCommands`; CLI uses `context.Background()` and `git.DefaultRunner()`.
- Preserve exact spacing/labels/blank lines and the clean-rebase message; do not touch the base-SHA resolver (later ported to `devtool event-base`).

## Review Focus

- Merge-base classification: a failure with exit status 1 and no meaningful stderr is the no-merge-base domain result; a real git failure (other status or stderr) propagates rather than being mislabeled.
- Base verification uses `rev-parse --verify --quiet <base>^{commit}` and treats every failure as the domain error without writing git stderr.
- File lists come from `diff --name-only <merge-base>..<base>` and `<merge-base>..HEAD`, sorted bytewise; overlap is sorted intersection; counts ignore empty lines.
- Full output includes upstream commit list only when upstream commits > 0 and overlap commit log only when overlap > 0 and not `--quiet`; `--quiet` keeps summary and overlap paths.
- Overlap commit log arguments are `log --oneline <merge-base>..<base> -- <overlap paths...>`; failure propagates stderr/status.
- Parity tests use `RunDevtool`; CLI tests cover help, missing option values, unknown arg, cwd fallback, and seam option/status forwarding.

---

### Task 1: Drift runner and report

**Files:**
- Create: `internal/devtool/drift/drift.go`
- Create: `internal/devtool/drift/drift_test.go`

**Interfaces:**
- Consumes: `internal/devtool/git` (`Runner`, `Stderr`, `ExitStatus`, `CommandError`).
- Produces:
  - `type Options struct { Base, Repo string; NoFetch, Quiet bool }`
  - `func Run(ctx context.Context, runner git.Runner, options Options, stdout, stderr io.Writer) int`
  - Pure unexported helpers for line splitting/counting, sorted intersection, and report formatting.

- [ ] **Step 1: Write failing tests with a fake `git.Runner` in `drift_test.go`**

Use a handler-based fake that records command args/context and returns scripted outputs/errors. Cover: probe failure; fetch success; fetch failure with stderr + exact custom diagnostic + exit 2; `--no-fetch` skips fetch; missing base; no merge-base (exit 1, empty stderr) exit 2; other merge-base failure propagates stderr/status; upstream/branch `log --oneline` outputs; file diffs sorted bytewise with overlap; clean-rebase case with no overlap; full output including commit list and overlap log; `--quiet` omitting both long sections while keeping overlap paths; overlap commit log failure propagates; each later git failure propagates captured stderr/status; header merge-base truncation to 12 chars; zero counts.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/devtool/drift -run TestRun -v`
Expected: FAIL because the package does not exist.

- [ ] **Step 3: Implement `drift.go`**

Run in exact order: probe `rev-parse --git-dir` → optional `fetch --quiet origin` → `rev-parse --verify --quiet <base>^{commit}` → `merge-base <base> HEAD` → upstream/branch logs → upstream/branch diff file lists → overlap intersection → report. Use `git.Stderr`/`git.ExitStatus`; `merge-base` domain detection checks exit status 1 and trimmed empty stderr. Parse non-empty lines, sort file slices with `slices.Sort`, compute overlap by two-pointer or sorted keys, and write the exact format described in the binding spec, including the two trailing blank-line sections under non-quiet conditions.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/devtool/drift -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/devtool/drift/drift.go internal/devtool/drift/drift_test.go
git commit -m "add devtool upstream drift runner"
```

---

### Task 2: Add `devtool upstream-drift` and register it

**Files:**
- Create: `cmd/devtool/upstream_drift.go`
- Create: `cmd/devtool/upstream_drift_test.go`
- Modify: `cmd/devtool/main.go`
- Modify: `cmd/devtool/main_test.go`

**Interfaces:**
- Consumes: `drift.Run`, `drift.Options`, `git.DefaultRunner`, existing `workingDirectory`.
- Produces:
  - `const upstreamDriftHelp string`
  - `func runUpstreamDrift(args []string, stdout, stderr io.Writer) int`
  - `var upstreamDrift = drift.Run` seam in `main.go`.

- [ ] **Step 1: Write CLI unit tests**

In `cmd/devtool/upstream_drift_test.go`, stub `upstreamDrift` and `workingDirectory`: help exits 0 with stdout; missing `--base` / `--repo` values exact stderr exit 2; unknown arg exact stderr exit 2; options parse (`--base`, `--repo`, `--no-fetch`, `--quiet`) into `drift.Options`; default repo from `workingDirectory`; working-directory error stderr exit 2; seam status/output forwarded.

In `cmd/devtool/main_test.go`, add `upstream-drift` to root help/missing-subcommand expectations and to the non-cancellation-aware cases.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./cmd/devtool -run 'UpstreamDrift|TestRunNoArgs|TestCommandHonorsCancellation' -v`
Expected: FAIL because the command is not registered.

- [ ] **Step 3: Implement the wrapper and register it**

Add help and parse args with defaults `origin/main`, cwd, fetch on, quiet off; report exact missing-value/unknown diagnostics and exit 2. Call `upstreamDrift(context.Background(), git.DefaultRunner(), options, stdout, stderr)`.

Register `upstream-drift` in root help, missing-subcommand diagnostic, switch, and add the `upstreamDrift` seam in `main.go`; keep it out of `cancellationAwareCommands`.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/devtool/drift ./cmd/devtool -run 'Drift|Upstream|TestRunNoArgs|TestCommandHonorsCancellation|TestHelp' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/devtool/upstream_drift.go cmd/devtool/upstream_drift_test.go cmd/devtool/main.go cmd/devtool/main_test.go
git commit -m "add devtool upstream-drift command"
```

---

### Task 3: Convert parity tests to `RunDevtool`

**Files:**
- Modify: `test/scripts/upstream_drift_test.go`

**Interfaces:**
- Consumes: `RunDevtool`, `ScriptResult`, existing go-git fixtures.
- Produces: `runDrift` invoking `RunDevtool(t, repoDir, nil, append([]string{"upstream-drift"}, full...)...)`.

- [ ] **Step 1: Convert harness and add CLI/git-failure cases**

Replace `RunScript` with `RunDevtool` in `runDrift` and the usage case. Keep every existing fixture/assertion. Add missing `--base`/`--repo` value and unknown-argument cases. Add a failing-git PATH stub: fake `git` exits 0 for `--git-dir` and `--verify`, prints a merge-base hash for `merge-base`, otherwise prints `fatal: simulated git failure` to stderr and exits 42. Run `devtool upstream-drift --repo <repo> --base main --no-fetch` with that PATH and assert exit 42 plus forwarded stderr.

- [ ] **Step 2: Run parity tests before deleting the script**

Run: `go test ./test/scripts -run TestUpstreamDrift -count=1`
Expected: PASS.

- [ ] **Step 3: Commit**

```bash
git add test/scripts/upstream_drift_test.go
git commit -m "run upstream-drift parity through devtool"
```

---

### Task 4: Delete the script, update wiring/docs, add changelog

**Files:**
- Delete: `scripts/upstream-drift.sh`
- Modify: `internal/devtool/changed/changed.go`
- Modify: `test/scripts/changed_targets_test.go`
- Modify: `.agents/skills/upstream-drift/SKILL.md`
- Modify: `.operator-shared/index/cmd.md`
- Modify: `.operator-shared/index/tooling.md`
- Modify: `.operator-shared/specs/testing/shell-script-harnesses.md`
- Modify: `.operator-shared/specs/ci/quality-gates.md` if it references the reporter/check mapping
- Create: `changelog.d/1383.changed.md`

**Interfaces:**
- Consumes: green parity from Task 3.
- Produces: no tracked `scripts/upstream-drift.sh`; target mapping selects `upstream-drift-test` from new package/command/harness paths.

- [ ] **Step 1: Wire targets and remove the script**

Delete `scripts/upstream-drift.sh`. In `changed.go`, remove its exact entry, add `upstreamDriftTest = "upstream-drift-test"`, and add a case matching `internal/devtool/drift/*`, `cmd/devtool/upstream_drift.go`, and `cmd/devtool/upstream_drift_test.go` → `upstream-drift-test` before the generic devtool case. In `test/scripts/changed_targets_test.go`, remove the script case and add internal package/command/test cases with expected sorted target lists (following the journeys-summary/rebase-status pattern).

- [ ] **Step 2: Update docs and changelog**

Update the skill to `./scripts/devtool.sh upstream-drift` and its options. Update `index/cmd.md` subcommand list and `internal/devtool/` package ownership (`drift/`), `index/tooling.md`, `shell-script-harnesses.md` moving the reporter from `RunScript` to `RunDevtool`, and `quality-gates.md` if it names the reporter. Add `changelog.d/1383.changed.md`.

- [ ] **Step 3: Run final acceptance**

Run:
```bash
go test ./internal/devtool/drift ./cmd/devtool ./test/scripts -run 'TestRun|TestUpstreamDrift|TestChangedTargets' -count=1
make upstream-drift-test
make check
```
Expected: all PASS; `git ls-files scripts/upstream-drift.sh` is empty.

- [ ] **Step 4: Commit**

```bash
git add -A
git commit -m "port upstream-drift to devtool and remove shell script"
```
