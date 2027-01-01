---
description: 'TDD implementation plan for porting scripts/fetch-base.sh to devtool fetch-base (internal/devtool/basefetch) on top of PR #1755.'
read_if: 'Executing the fetch-base devtool port: basefetch runner/fetch/resolve, the devtool fetch-base CLI, RunDevtool harness, changed-target mapping, and docs cleanup.'
---

# Port `scripts/fetch-base.sh` to `devtool fetch-base` — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace `scripts/fetch-base.sh` with `internal/devtool/basefetch` + `devtool fetch-base`, preserving hooks-disabled fetching, maintenance suppression, base normalization, and printed tracking refs, while providing the shared base helper later ports call in-process.

**Architecture:** `internal/devtool/basefetch` wraps a `Runner` over `proc` with an environment that strips inherited Git location/pathspec overrides, performs the hooks-disabled fetch, and resolves base names/SHAs. `cmd/devtool/fetch_base.go` owns the CLI contract. The shell script is deleted; its fixture harness runs `RunDevtool`; the two shell callers temporarily call `scripts/devtool.sh fetch-base`.

**Tech Stack:** Go stdlib (`context`, `errors`, `fmt`, `io`, `os`, `path/filepath`, `strings`), `internal/devtool/proc`, existing `test/scripts` `RunDevtool` and exec-git helpers.

**Spec:** `.operator-shared/plans/2027-01-01-fetch-base-devtool.md`

## Global Constraints

- Command: `devtool fetch-base [--repo DIR] <remote> <branch>`; `-h`/`--help` anywhere prints help to stdout and exits 0; unknown option/missing value/wrong args/empty remote or branch/directory missing/non-repository exit 2; success prints the tracking ref plus `\n` and exits 0.
- Error prefixes: `fetch-base: --repo requires a directory`, `fetch-base: unknown option: <arg>`, `fetch-base: expected <remote> <branch>`, `fetch-base: remote and branch must be non-empty`, `fetch-base: directory not found: <arg>`, `fetch-base: not a git repository: <resolved>`, `fetch-base: cannot determine working directory: <err>`, `fetch-base: git fetch <remote> <branch> failed`.
- `Fetch` must run exactly `git -C <repo> -c core.hooksPath=<temp>/hooks fetch --quiet --no-auto-maintenance -- <remote> +refs/heads/<branch>:refs/remotes/<remote>/<branch>` with a temporary hooks directory removed afterwards, and return `refs/remotes/<remote>/<branch>`.
- `Resolve` must preserve: 40/64-hex SHAs and `refs/...` unnormalized; unprefixed names normalized under `origin/` only when `origin` exists and no other remote prefix matches; symbolic `refs/remotes/origin/<branch>` resolved to its target branch before fetching; `skipFetch` bypasses fetch; fully qualified fetched ref shadows colliding tags/local branches; missing ref returns `cannot resolve base ref: <normalized>`.
- Environment stripping list is exact: `GIT_DIR GIT_WORK_TREE GIT_COMMON_DIR GIT_INDEX_FILE GIT_OBJECT_DIRECTORY GIT_LITERAL_PATHSPECS GIT_NOGLOB_PATHSPECS GIT_GLOB_PATHSPECS GIT_ICASE_PATHSPECS`.
- Registry entry `fetch-base` has `cancellationAware: false`, `cancelsChildrenOnSignal: true`; no `scripts/devtool.sh` cancellation-list change.
- Delete `scripts/fetch-base.sh`; update `scripts/coverage-patch.sh` and `scripts/check-base-merge.sh` to call `./scripts/devtool.sh fetch-base`.
- Do not add production env var test seams; package tests use injected runners, CLI tests use seams, `test/scripts` drives the real binary through `RunDevtool`.

## Review Focus

- A fetch must never execute repository hooks or automatic maintenance; the hooks path must be an empty temporary directory and the fetch must pass `--no-auto-maintenance`.
- A stale base under `origin/` must be refreshed unless skipped, and a colliding tag/local branch named like the base must not shadow the fetched tracking ref.
- Inherited `GIT_DIR`/`GIT_WORK_TREE`/pathspec overrides must not redirect any helper Git command, while the user's Git configuration is still honored.
- A failed fetch must forward Git's stderr and then exit 2 with `git fetch <remote> <branch> failed`; a successful fetch prints only the tracking ref.
- Directory validation must reject missing paths before invoking Git and must use the resolved absolute directory for the repository check.

---

### Task 1: `basefetch` runner, environment, fetch, and resolution

**Files:**
- Create: `internal/devtool/basefetch/basefetch.go`
- Create: `internal/devtool/basefetch/basefetch_test.go`
- Create: `internal/devtool/basefetch/main_test.go`

**Interfaces:**
- Consumes: `internal/devtool/proc` (`Runner`, `Run`, `Options`, `Output`, `Error`).
- Produces:
  - `type Runner interface { Run(ctx context.Context, repo string, env map[string]string, args ...string) (proc.Output, error) }`
  - `func DefaultRunner() Runner`
  - `func Environment(extra map[string]string) []string`
  - `func IsRepository(ctx context.Context, runner Runner, repo string) bool`
  - `func Fetch(ctx context.Context, runner Runner, repo, remote, branch string) (string, error)`
  - `type Resolved struct { Base, Tip string }`
  - `type FetchError struct { Remote, Branch string; Err error }` with `Error() string` = `git fetch <remote> <branch> failed`, `Unwrap() error`
  - `type ResolveError struct { Base string; Err error }` with `Error() string` = `cannot resolve base ref: <base>`, `Unwrap() error`
  - `func Resolve(ctx context.Context, runner Runner, repo, base string, skipFetch bool) (Resolved, error)`

- [ ] **Step 1: Write failing `basefetch` package tests**

In `basefetch_test.go`, use a `fakeRunner` recording `{repo, env, args}` and returning queued `proc.Output`/errors:

- `TestEnvironment`: with `environ` seam returning `TRACT=1`, `GIT_DIR=...`, `GIT_WORK_TREE=...`, `GIT_COMMON_DIR=...`, `GIT_INDEX_FILE=...`, `GIT_OBJECT_DIRECTORY=...`, `GIT_LITERAL_PATHSPECS=1`, `GIT_NOGLOB_PATHSPECS=1`, `GIT_GLOB_PATHSPECS=1`, `GIT_ICASE_PATHSPECS=1`, `KEEP=yes`, `Environment(map[string]string{"GIT_OPTIONAL_LOCKS":"0","KEEP":"over"})` keeps only `TRACT=1`, `KEEP=over`, `GIT_OPTIONAL_LOCKS=0` in deterministic order.
- `TestDefaultRunner`: stub `procRun` and assert argv `git -C repo <args...>` and `proc.Options.Env` carries the cleaned env from `Environment`; assert output and `*proc.Error` pass through.
- `TestIsRepository`: true on successful `rev-parse --git-dir`, false on error.
- `TestFetch`: success returns `refs/remotes/origin/main`; records repo and exact args with `-c core.hooksPath=<scratch>/hooks`; the hooks path is a directory during the call and its temp parent is gone after return; `Fetch` forwards caller env `nil`. Error returns `*FetchError` (with `Remote`, `Branch`, unwrapped cause); missing temp-dir parent yields an error without calling the runner.
- `TestResolve` table:
  - `skipFetch` false, unprefixed `main` with origin remote -> `origin/main`, fetches `main`, returns refreshed tip;
  - `skipFetch` true -> no fetch, resolves `origin/main` locally;
  - explicit `origin/main` -> fetches `main`;
  - explicit `upstream/main` with both remotes -> no normalization, no fetch;
  - `refs/tags/v1` and 40-char/64-char hex SHAs -> unnormalized, no fetch;
  - `origin` absent -> unnormalized, no fetch;
  - symbolic `refs/remotes/origin/HEAD` -> resolves `refs/remotes/origin/main`, fetches branch `main`, still leaves `Resolved.Base` as `origin/HEAD` (or normalized input) and uses fetched ref for tip;
  - symbolic ref target outside `refs/remotes/origin/` is ignored (fetch branch remains original);
  - symbolic-ref failure is ignored;
  - fetch failure wraps `*FetchError` with branch;
  - `rev-parse` failure wraps `*ResolveError` with normalized base;
  - a base whose name starts with another remote's `<remote>/` is not normalized;
  - remote listing failure leaves base unnormalized under origin if origin URL exists.
- `main_test.go`: `TestMain` calls `mocks.InitFailFastMocks(m)`.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/devtool/basefetch -v`  
Expected: FAIL because the package and functions do not exist.

- [ ] **Step 3: Implement `internal/devtool/basefetch/basefetch.go`**

Implement exported API above. Use package vars `var procRun = proc.Run` and `var environ = os.Environ` for seam tests. `DefaultRunner.Run` builds `append([]string{"git", "-C", repo}, args...)` and calls `procRun(ctx, argv, proc.Options{Dir: "", Env: Environment(env), Stdin: nil, Grace: 0, Interactive: false})`. `Fetch` uses `os.MkdirTemp("", "fetch-base-*")`, `defer os.RemoveAll(scratch)`, `_ = os.Mkdir(filepath.Join(scratch, "hooks"), 0o700)`, runs Fetch via caller runner with `nil` env and returns tracking ref or `*FetchError`. `Resolve` normalizes via helper, resolves optional symbolic branch, calls `Fetch`, then runs `rev-parse --verify --quiet <ref>^{commit}` and returns trimmed tip or `*ResolveError`. Normalize checks SHA regex (`^[0-9a-fA-F]{40}$|^[0-9a-fA-F]{64}$`), `refs/` prefix, `remote get-url origin` success, `remote` output lines.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/devtool/basefetch -v`  
Expected: PASS with every branch covered.

- [ ] **Step 5: Commit**

```bash
git add internal/devtool/basefetch
git commit -m "add basefetch git base helper"
```

---

### Task 2: `devtool fetch-base` CLI and registration

**Files:**
- Create: `cmd/devtool/fetch_base.go`
- Create: `cmd/devtool/fetch_base_test.go`
- Modify: `cmd/devtool/main.go`
- Modify: `cmd/devtool/registry.go`
- Modify: `cmd/devtool/main_test.go`
- Modify: `cmd/devtool/registry_test.go`

**Interfaces:**
- Consumes: `basefetch.DefaultRunner`, `basefetch.IsRepository`, `basefetch.Fetch`, `basefetch.FetchError`.
- Produces:
  - `const fetchBaseHelp string`
  - `func runFetchBase(ctx context.Context, args []string, stdout, stderr io.Writer, getwd func() (string, error)) int`
  - package seams `fetchBaseRunner`, `fetchBaseIsRepository`, `fetchBaseFetch` for CLI tests
  - registry entry `fetch-base` (`cancellationAware: false`, `cancelsChildrenOnSignal: true`)

- [ ] **Step 1: Write failing CLI tests**

In `cmd/devtool/fetch_base_test.go` (use `envMap`, `envValues` patterns from `cmd/devtool`):

- Help for `-h`, `--help`, `origin main --help` exits 0, stdout contains `devtool fetch-base` and `Usage:`, stderr empty, `getwd` not called.
- Unknown option, missing `--repo` value, missing args, extra args, empty remote/branch produce exact prefixed stderr and exit 2; stdout empty.
- `--` stops option parsing (`-- -remote main` is accepted as positional and reaches the fetch seam).
- Default repo comes from `getwd`; explicit `--repo` skips `getwd`; getwd error prints `fetch-base: cannot determine working directory: <err>` exit 2.
- Missing directory prints `fetch-base: directory not found: <arg>` exit 2; relative repo resolves against `getwd` and a file path is also directory-not-found.
- Non-repository prints `fetch-base: not a git repository: <resolved>` exit 2.
- Fetch error prints Git stderr (from `FetchError.Err`'s `*proc.Error`) then `fetch-base: <FetchError>` and exits 2.
- Success prints `refs/remotes/origin/main\n` to stdout, stderr empty, exit 0.

Update `main_test.go` root-help/missing-subcommand/help-text/cancellation lists for `fetch-base`, and `registry_test.go` `TestRootHelpPreservesText` expected help block.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./cmd/devtool -run 'FetchBase|RootHelp|Registry|CommandHonorsCancellation' -v`  
Expected: FAIL because the command is unregistered.

- [ ] **Step 3: Implement `cmd/devtool/fetch_base.go`**

Implement help text matching the spec, parse args as described, resolve directory with `filepath.Abs` + `os.Stat`/`IsDir`, run `getwd` only when no `--repo`, use runner/repo-check/fetch seams, forward underlying `proc.Stderr` from `FetchError.Err`, write `fetch-base: <err>\n`, return exit codes. Register in `registry.go` near fetch/check commands and add import in `main.go` (if needed).

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./cmd/devtool -run 'FetchBase|RootHelp|Registry|CommandHonorsCancellation' -v`  
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/devtool/fetch_base.go cmd/devtool/fetch_base_test.go cmd/devtool/main.go cmd/devtool/main_test.go cmd/devtool/registry.go cmd/devtool/registry_test.go
git commit -m "add devtool fetch-base command"
```

---

### Task 3: Migrate harness, callers, changed-target mapping, and delete the script

**Files:**
- Modify: `test/scripts/fetch_base_test.go`
- Modify: `scripts/coverage-patch.sh`
- Modify: `scripts/check-base-merge.sh`
- Delete: `scripts/fetch-base.sh`
- Modify: `internal/devtool/changed/changed.go`
- Modify: `internal/devtool/changed/changed_test.go`
- Modify: `test/scripts/changed_targets_test.go`

**Interfaces:**
- Consumes: `RunDevtool` in `test/scripts`; CLI above; `changed.MapTargets` mapping.
- Produces: `fetch-base-test` selected for `internal/devtool/basefetch/*`, `cmd/devtool/fetch_base.go`, `cmd/devtool/fetch_base_test.go`, `test/scripts/fetch_base_test.go`, and generic `cmd/devtool/*.go` changes.

- [ ] **Step 1: Convert `test/scripts/fetch_base_test.go` to `RunDevtool`**

Replace every `RunScript(t, dir, env, repositoryScript(t, "fetch-base.sh"), args...)` with `RunDevtool(t, dir, env, append([]string{"fetch-base"}, args...)...)`; keep fixtures and assertions, add a case asserting a staged `GIT_DIR`/`GIT_INDEX_FILE` decoy does not redirect the fetch, and adjust usage-error assertions to the new devtool messages (`--repo requires a directory`, `unknown option`, `expected <remote> <branch>`, etc.).

- [ ] **Step 2: Update shell callers and delete the script**

In `scripts/coverage-patch.sh` and `scripts/check-base-merge.sh`, change the fetch call from `"$script_dir/fetch-base.sh" --repo "$repo" origin "$remote_branch"` to `"$script_dir/devtool.sh" fetch-base --repo "$repo" origin "$remote_branch"`. Delete `scripts/fetch-base.sh`.

- [ ] **Step 3: Update changed-target map and its tests**

In `internal/devtool/changed/changed.go`:
- add constant `fetchBaseTest = "fetch-base-test"`;
- remove `"scripts/fetch-base.sh": {"fetch-base-test"}` from `exactTargetGroups`;
- add `fetchBaseTest` to the generic `cmd/devtool/*.go` target list;
- add `case shellMatch("internal/devtool/basefetch/*", path): add(fetchBaseTest); return true` before the generic case.

Update `internal/devtool/changed/changed_test.go` (new basefetch path case, generic expected lists include `fetch-base-test`, remove/move old script path assertion) and `test/scripts/changed_targets_test.go` (replace fetch-base script case with basefetch package + command cases; add `fetch-base-test` to generic expected lists). Ensure the mapping-presence tests still pass.

- [ ] **Step 4: Run focused tests**

Run: `go test ./internal/devtool/changed ./test/scripts -run 'ChangedTargets|FetchBase|CoveragePatch|CheckBaseMerge'`  
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add test/scripts/fetch_base_test.go scripts/coverage-patch.sh scripts/check-base-merge.sh internal/devtool/changed test/scripts/changed_targets_test.go
git rm scripts/fetch-base.sh
git commit -m "port fetch-base to devtool and remove shell script"
```

---

### Task 4: Fold docs and verify the gate

**Files:**
- Modify: `CONTRIBUTING.md`
- Modify: `.operator-shared/specs/testing/test-coverage.md`
- Modify: `.operator-shared/specs/testing/shell-script-harnesses.md`
- Modify: `.operator-shared/guides/ai-code-review.md`
- Modify: `.agents/skills/handle-pr-feedback/SKILL.md`
- Modify: `.operator-shared/index/cmd.md`
- Modify: `.operator-shared/index/tooling.md`
- Modify: `.operator-shared/index/internal.md`
- Modify: `.operator-shared/specs/ci/quality-gates.md`
- Modify: `.operator-shared/plans/catalog.md`
- Delete after folding: `.operator-shared/plans/2027-01-01-fetch-base-devtool.md`
- Delete after folding: `.operator-shared/plans/2027-01-01-fetch-base-devtool-plan.md`
- Add: `changelog.d/<PR>.changed.md`

**Interfaces:** none.

- [ ] **Step 1: Update active docs**

Replace `scripts/fetch-base.sh <remote> <branch>` references with `scripts/devtool.sh fetch-base <remote> <branch>` (and prose `fetch-base.sh` -> `devtool fetch-base` / `scripts/devtool.sh fetch-base`) in the four caller docs; describe `devtool fetch-base` and the shared `internal/devtool/basefetch` helper in the index/spec files; update `shell-script-harnesses.md` counts/list (fetch-base moves to `RunDevtool`); add `fetch-base` to devtool command lists in `cmd.md`, `tooling.md`, `internal.md`, `quality-gates.md`; state the fetch-base command contract (hooks disabled, maintenance suppressed, environment stripping, normalized/fetched base, exit codes) in the owning spec (`test-coverage.md` for base usage/shared resolution; `shell-script-harnesses.md` for harness/test shape).

- [ ] **Step 2: Remove the retired plan/spec and catalog entry**

Delete the two plan files and remove their `plans/catalog.md` entry. Run `make brain-check`.

- [ ] **Step 3: Add changelog fragment and run gates**

After creating the PR, add `changelog.d/<PR>.changed.md` describing the fetch-base port. Run:

`make fetch-base-test`, `make coverage-patch-test`, `make check-base-merge-test`, `make brain-check`, `make shellcheck`, `make shell-portability`, and a complete `make check`.

- [ ] **Step 4: Commit**

```bash
git add -A
git commit -m "docs(devtool): fold fetch-base port into specs"
```
