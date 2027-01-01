---
description: 'TDD implementation plan for #1383 slice 3: port scripts/rebase-status.sh to devtool rebase-status over internal/devtool/git and a filesystem marker scan.'
read_if: 'Executing #1383 rebase-status: internal/devtool/rebase scanner and state runner, cmd/devtool rebase-status command, RunDevtool parity tests, wiring.'
---

# Port `rebase-status.sh` to `devtool rebase-status` — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Move the read-only rebase summary from bash into `devtool rebase-status`, preserving its exact report and exit codes while propagating unexpected git failures through the shared git-error contract.

**Architecture:** `internal/devtool/rebase` resolves rebase state through the shared `git.Runner`, scans the working tree for conflict markers through an `fs.FS` seam, and formats the full report; `cmd/devtool/rebase_status.go` is a thin argument/root/writer wrapper registered in `cmd/devtool/main.go`.

**Tech Stack:** Go stdlib (`context`, `io/fs`, `os`, `slices`, `strings`), `internal/devtool/git`, existing `test/scripts` `RunDevtool` harness.

**Spec:** `.operator-shared/plans/2026-12-30-1383-rebase-status.md`

## Global Constraints

- Command contract: `devtool rebase-status [--repo <dir>]`; default repo is the current working directory.
- Exact usage diagnostics: `rebase-status: --repo needs a directory` and `rebase-status: unknown argument: <arg>`, both on stderr with exit 2. `-h`/`--help` prints help to stdout and exits 0.
- Repository probe is `git rev-parse --git-dir`; probe failure prints `rebase-status: not a git repository: <repo>` to stderr and exits 2. Every later unexpected git failure writes captured git stderr when present and returns `git.ExitStatus(err)`.
- Keep the exact report layout, including the two spaces before a non-empty `(<head-name>)`, four-space path indentation, counts on every section, and no path lines for zero items.
- Do not change the report semantics, add conflict-resolution actions, or touch the base-SHA resolver (later ported to `devtool event-base`).
- Do not add `rebase-status` to `cancellationAwareCommands`; the CLI calls `rebase.Run` with `context.Background()` and `git.DefaultRunner()`.

## Review Focus

- State selection: resolve both `rebase-merge` and `rebase-apply` via `git rev-parse --path-format=absolute --git-path <name>`; when either is a directory prefer `rebase-merge`, else `rebase-apply`, else `no rebase in progress`.
- Stored-file parsing: strip only trailing newlines like shell `$(<file)`; missing `msgnum`/`end`/`onto` become `?`, missing `head-name` is empty; `git rev-parse --short <stored onto>` failure becomes `?` without emitting stderr or aborting.
- Marker scan: walk the repo-relative `fs.FS`, include hidden files, skip `.git` directories and non-regular entries (symlinks), skip unreadable entries, match only lines starting with `<<<<<<<`, `=======`, or `>>>>>>>`, report each path once, sorted lexicographically.
- Unexpected git failures propagate for both rebase path lookups, `git diff --name-only --diff-filter=U`, and `git status --short`; only the probe and the stored-onto lookup are swallowed.
- Working-tree counts: staged matches `^[MADRC]`, untracked matches `^??`; unmerged count is non-empty lines.
- CLI validation order and exact diagnostics: `--repo` missing value, unknown argument, help anywhere, default-cwd resolution error, root registration lists, and non-cancellation behavior.

---

### Task 1: Conflict-marker scanner

**Files:**
- Create: `internal/devtool/rebase/markers.go`
- Create: `internal/devtool/rebase/markers_test.go`

**Interfaces:**
- Consumes: stdlib `io/fs`, `slices`, `strings`, `bytes`.
- Produces: `func scanConflictMarkers(fsys fs.FS) []string` — sorted repo-relative paths matching a marker line; unreadable/non-regular entries skipped.

- [ ] **Step 1: Write table and temp-tree tests in `markers_test.go`**

Use `fstest.MapFS` for the core table: clean file, each marker prefix (`<<<<<<<`, `=======`, `>>>>>>>`), a marker not at line start (`x<<<<<<<`) ignored, a file with multiple markers listed once, hidden file included, `.git/config` directory skipped, nested paths, and binary content containing NUL bytes without a marker ignored. Test sorted order and repo-relative slash paths. Add an `os.DirFS(t.TempDir())` case for a symlink to a marker file (skipped) and an unreadable file when `os.Geteuid() != 0` (skipped; guard as root can still read it).

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/devtool/rebase -run TestScanConflictMarkers -v`
Expected: FAIL because the package/function does not exist.

- [ ] **Step 3: Implement `markers.go`**

Walk with `fs.WalkDir`; on a directory named `.git`, return `fs.SkipDir`; pass through callback errors with `return nil` so unreadable entries are skipped; ignore non-regular entries; on `fs.ReadFile` error skip; split bytes on `\n` and match `bytes.HasPrefix` against the three marker prefixes. Collect paths, sort with `slices.Sort`, return them.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/devtool/rebase -run TestScanConflictMarkers -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/devtool/rebase/markers.go internal/devtool/rebase/markers_test.go
git commit -m "add rebase conflict marker scanner"
```

---

### Task 2: Rebase state and report runner

**Files:**
- Create: `internal/devtool/rebase/rebase.go`
- Create: `internal/devtool/rebase/rebase_test.go`

**Interfaces:**
- Consumes: `scanConflictMarkers` from Task 1; `internal/devtool/git` (`Runner`, `Stderr`, `ExitStatus`).
- Produces:
  - `type Options struct { Repo string }`
  - `func Run(ctx context.Context, runner git.Runner, options Options, stdout, stderr io.Writer) int`
  - Unexported state/format helpers and a fake `git.Runner` in the test file.

- [ ] **Step 1: Write failing package tests in `rebase_test.go`**

Build a table-driven fake runner that records calls (including context) and returns scripted outputs/errors. Cover:

1. Probe failure: `rev-parse --git-dir` fails → status 2, stdout empty, stderr `rebase-status: not a git repository: <repo>\n`.
2. Clean repo: probe and both `--git-path` calls return paths whose directories do not exist; diff/status return empty → status 0, full stdout with `no rebase in progress`, zero counts, no indented paths.
3. Rebase-merge precedence: create both directories under `t.TempDir()`, write `msgnum`, `end`, `onto`, `head-name` with trailing newlines; fake `rev-parse --short <stored>` returns a short hash → `step 2/3`, `onto abc1234`, and `  (refs/heads/feature)`.
4. Rebase-apply fallback: only `rebase-apply` exists; state uses it.
5. Bare/incomplete state directory: present directory with no `msgnum`/`end`/`onto`/`head-name` → `step ?/?`, `onto ?`, no parenthesized head-name.
6. Onto lookup failure: stored `onto` exists but `rev-parse --short` returns an error → `onto ?`, status 0, no stderr.
7. Unexpected git failures for each later command: merge path, apply path, diff, status. Assert exact captured stderr is written when present, no replacement prefix, and returned status equals the error exit code (`git.ExitStatus(err)`); without stderr the stderr writer stays empty and the status is still the error's git exit code.
8. Unmerged paths: multiple lines, blank lines ignored in count, output sorted/in git order as returned with four-space prefix.
9. Status counts: staged lines starting `M`, `A`, `D`, `R`, `C` counted; leading-space modified and `??` untracked rules; zero when empty.
10. Marker integration: repo temp tree with marker files is scanned and listed with four-space indentation sorted relative paths.

Also test helper edge cases for trailing-newline trimming and `os.Stat` directory detection.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/devtool/rebase -run TestRun -v`
Expected: FAIL because `Run` is not implemented.

- [ ] **Step 3: Implement `rebase.go`**

Implement `Run` in this order:

1. Probe with `runner.Run(ctx, options.Repo, "rev-parse", "--git-dir")`; on error write the not-a-repository line and return 2.
2. Print `rebase status: <repo>\n`.
3. Resolve both absolute git paths with `rev-parse --path-format=absolute --git-path rebase-merge` and `... rebase-apply`; propagate failures with `writeGitFailure`.
4. Select the active directory via `os.Stat` + `IsDir`, preferring merge. Read stored files (`strings.TrimRight(string(data), "\n")`), defaulting `?`/empty on read error; resolve `onto` with `runner.Run(ctx, repo, "rev-parse", "--short", stored)` and fall back to `?` on failure. Print the state line with `  (%s)` appended only for non-empty `head-name`.
5. Run `diff --name-only --diff-filter=U`; propagate failure; print non-empty-line count and each path indented four spaces.
6. Call `scanConflictMarkers(os.DirFS(options.Repo))`; print count and each path indented four spaces.
7. Run `status --short`; propagate failure; count staged (`^[MADRC]`) and untracked (`^??`) lines and print the working-tree line.
8. Return 0.

`writeGitFailure(stderr, err)` writes `git.Stderr(err)` verbatim only when non-empty and returns `git.ExitStatus(err)`.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/devtool/rebase -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/devtool/rebase/rebase.go internal/devtool/rebase/rebase_test.go
git commit -m "add devtool rebase status runner"
```

---

### Task 3: Add `devtool rebase-status` and register it

**Files:**
- Create: `cmd/devtool/rebase_status.go`
- Create: `cmd/devtool/rebase_status_test.go`
- Modify: `cmd/devtool/main.go`
- Modify: `cmd/devtool/main_test.go`

**Interfaces:**
- Consumes: `rebase.Run`, `rebase.Options`, `git.DefaultRunner`, existing `workingDirectory`.
- Produces:
  - `const rebaseStatusHelp string`
  - `func runRebaseStatus(args []string, stdout, stderr io.Writer) int`
  - `var rebaseStatus = rebase.Run` seam in `main.go` for CLI tests.

- [ ] **Step 1: Write CLI unit tests**

In `cmd/devtool/rebase_status_test.go`, stub `rebaseStatus` and `workingDirectory` to cover: `-h`/`--help` stdout exit 0; missing `--repo` value exact stderr exit 2; unknown argument exact stderr exit 2; explicit `--repo DIR` passes the options/context and returns the seam status; no `--repo` uses `workingDirectory`; working-directory failure returns 2 with the `rebase-status: cannot determine working directory: ...` diagnostic; seam stdout/stderr/status pass through.

In `cmd/devtool/main_test.go`, update the root help and missing-subcommand expectations to include `rebase-status`, and add `"rebase-status"` to the non-cancellation-aware cases in `TestCommandHonorsCancellation`.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./cmd/devtool -run 'TestRunRebaseStatus|TestRunNoArgs|TestCommandHonorsCancellation' -v`
Expected: FAIL because the command is not registered.

- [ ] **Step 3: Implement the wrapper and register it**

Add `rebaseStatusHelp` with the command/options/exit contract. Parse args in order: `--repo` with required next argument, `-h`/`--help` prints help to stdout and returns 0, anything else is `rebase-status: unknown argument: <arg>` to stderr and returns 2. Resolve default repo through `workingDirectory`. Call `rebaseStatus(context.Background(), git.DefaultRunner(), rebase.Options{Repo: repo}, stdout, stderr)`.

In `main.go`, add the `rebaseStatus = rebase.Run` seam, add `rebase-status` to root help, the missing-subcommand diagnostic, and the switch case calling `runRebaseStatus`. Do not add it to `cancellationAwareCommands`.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/devtool/rebase ./cmd/devtool -run 'RebaseStatus|TestRunNoArgs|TestCommandHonorsCancellation|TestHelp' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/devtool/rebase_status.go cmd/devtool/rebase_status_test.go cmd/devtool/main.go cmd/devtool/main_test.go
git commit -m "add devtool rebase-status command"
```

---

### Task 4: Convert parity tests to `RunDevtool`

**Files:**
- Modify: `test/scripts/rebase_status_test.go`

**Interfaces:**
- Consumes: `RunDevtool`, `ScriptResult`, existing real-git fixtures and porcelain helpers.
- Produces: `runRebaseStatus` invoking `RunDevtool(t, dir, nil, append([]string{"rebase-status"}, args...)...)`.

- [ ] **Step 1: Convert the harness and add CLI/stub-git coverage**

Change `runRebaseStatus` as above. Keep every real-git fixture and assertion. Add cases for: help exit 0; `--repo` missing value exit 2; unknown argument exit 2; default cwd (`RunDevtool(t, repo, nil, "rebase-status")`) reports the repo cleanly. Add a failing-git contract case that creates an executable fake `git` first in `PATH` (via `extraEnv["PATH"]`): the fake exits 0 when any argument equals `--git-dir`, otherwise prints `fatal: simulated git failure` to stderr and exits 42. Assert `devtool rebase-status --repo <repo>` exits 42 and forwards the stderr while probe succeeded.

- [ ] **Step 2: Run parity tests before deleting the script**

Run: `go test ./test/scripts -run TestRebaseStatus -count=1`
Expected: PASS.

- [ ] **Step 3: Commit**

```bash
git add test/scripts/rebase_status_test.go
git commit -m "run rebase-status parity through devtool"
```

---

### Task 5: Delete the script, update wiring/docs, and add changelog

**Files:**
- Delete: `scripts/rebase-status.sh`
- Modify: `internal/devtool/changed/changed.go`
- Modify: `test/scripts/changed_targets_test.go`
- Modify: `.agents/skills/rebase-status/SKILL.md`
- Modify: `.operator-shared/index/cmd.md`
- Modify: `.operator-shared/index/tooling.md`
- Modify: `.operator-shared/specs/ci/quality-gates.md` (update any script-reference wording if present; add the new wiring where the check list names tools)
- Modify: `.operator-shared/specs/testing/shell-script-harnesses.md`
- Create: `changelog.d/1383.changed.md`

**Interfaces:**
- Consumes: green parity from Task 4.
- Produces: no tracked `scripts/rebase-status.sh`; target mapping selects `rebase-status-test` from the new package/command/harness paths and no longer from the deleted script.

- [ ] **Step 1: Wire targets and remove the script**

Delete `scripts/rebase-status.sh`. In `internal/devtool/changed/changed.go`, remove the `scripts/rebase-status.sh` exact entry; add a `rebaseStatusTest = "rebase-status-test"` constant and a case in `addNamedTargets` matching `internal/devtool/rebase/*`, `cmd/devtool/rebase_status.go`, and `cmd/devtool/rebase_status_test.go` → `rebase-status-test` before the generic devtool command case. Keep `test/scripts/rebase_status_test.go` mapped to `rebase-status-test`. Update `test/scripts/changed_targets_test.go`: remove the script case and add cases for an internal package file, the command file, and command test file with expected sorted target lists (including `compile-all`, `docs-linkcheck`, `lint-changed`, `rebase-status-test`, `test`, `validate-fmt`), matching the journeys-summary pattern.

- [ ] **Step 2: Update docs and changelog**

Update `SKILL.md` to document `./scripts/devtool.sh rebase-status` and `--repo`. Update `index/cmd.md` subcommand list + helper package ownership (`rebase/`), `index/tooling.md` script/reporter lists, `quality-gates.md` if it references the tracker, and `shell-script-harnesses.md` moving `rebase-status` from `RunScript` to `RunDevtool`. Add `changelog.d/1383.changed.md` stating the reporter moved to `devtool rebase-status`.

- [ ] **Step 3: Run final acceptance**

Run:
```bash
go test ./internal/devtool/rebase ./cmd/devtool ./test/scripts -run 'TestRun|TestRebaseStatus|TestChangedTargets' -count=1
make rebase-status-test
make check
```
Expected: all PASS; `git ls-files scripts/rebase-status.sh` is empty.

- [ ] **Step 4: Commit**

```bash
git add -A
git commit -m "port rebase-status to devtool and remove shell script"
```
