---
description: TDD plan for the msb suite target shape - suite+cache targets shared by host and dev-VM runs, environment-owned `AGENTS_SANDBOX_MSB_*` tuning, a per-checkout cross-environment run lock, and the `test-msb-in-vm` deprecation.
read_if: Executing or resuming the msb target refactor; changing `test-msb*` targets, the msb tuning environment variables, `scripts/with-msb-lock.sh`, or `.github/workflows/msb-suite.yml`; deciding where in-sandbox suite tuning lives.
---

# msb suite target shape Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make the msb suite targets name the suite and the cache only, let the environment own the host-vs-sandbox tuning, and serialize every msb run through one per-checkout lock so a host run and an in-sandbox run cannot contend invisibly.

**Architecture:** A Make target selects packages (`startup`, `sdk`, both) and cache state (`warm`, `cold`); it never selects an environment. The dev VM exports the nested tuning through `.agents-sandbox/env`; the host exports nothing; CI and the KVM guest export it in their own context. Every msb recipe runs through `scripts/with-msb-lock.sh`, which takes a portable, non-blocking lock in the git common directory — the one path a host worktree and the sandbox's `/workspace` share. `test-msb-in-vm` and `test-msb-journeys-in-vm` stay as deprecated wrappers that still set the old nested values until the KVM guest is removed.

**Tech Stack:** GNU/BSD make, bash (POSIX-ish, macOS-compatible), Go test harness under `test/scripts`, GitHub Actions.

**Spec:** this plan's Design section. The durable clauses land in `.operator-shared/specs/testing/harness-smoke-tests.md`, `.operator-shared/specs/testing/msb-journeys.md`, and `.operator-shared/guides/dev-environment.md`.

## Design

- **Targets:** `test-msb-startup`, `test-msb-sdk`, `test-msb` (startup + sdk, `-p 1`), `test-msb-cold` (both, fresh roots), `test-msb-startup-cold` (fresh root, startup), `test-msb-journeys`.
- **No `-in-sandbox` targets.** A variant is justified only by a constraint difference, and the tuning is owned by the environment, not the target. The SDK package reads none of the suite knobs, so it would never need one anyway.
- **Env-owned tuning:** `AGENTS_SANDBOX_MSB_PARALLEL`, `..._VM_CPUS`, `..._TIMEOUT_FACTOR`, `..._DOCKER_READY_TIMEOUT`, `..._DAEMON_READY_TIMEOUT` are read by the suite's parent process. The Makefile forwards only an explicit `MSB_PARALLEL`; it must never export an empty value that would clobber the environment.
- **One lock:** `scripts/with-msb-lock.sh` resolves the git common directory (`git rev-parse --path-format=absolute --git-common-dir`), so every worktree of one checkout — and the sandbox's bind mount of the bare root — uses the same `.msb-run.lock`; an unresolvable common directory is refused, and `MSB_RUN_LOCK` (absolute) overrides. It is non-blocking and heartbeats while the run lives. A lock whose heartbeat is older than `MSB_RUN_LOCK_STALE_SECONDS` is refused with the manual recovery, not taken over: a crashed or suspended run may still have a VM alive. Release renames the lock aside before judging it and un-nests a live lock if a concurrent rename nests it; a run whose lock is replaced stops its own command tree instead of running unlocked.
- **Compatibility:** `test-msb-in-vm` and `test-msb-journeys-in-vm` print a deprecation warning, keep the old nested env, and call the shared target. They are deleted with the KVM guest.

## Global Constraints

- Targets and the lock stay macOS/Linux compatible: no `flock` (absent on macOS), no GNU-only `stat`, no `date -r`.
- A held or stale lock exits `75` (EX_TEMPFAIL); the stale case names the manual recovery (`rm -rf <lock>`).
- The Makefile never exports an empty `AGENTS_SANDBOX_MSB_*` value.
- Suite internals, packages, and the existing `msb` build tag are unchanged.
- `scripts/with-msb-lock.sh` passes `make shellcheck` and the `test/scripts` harness.
- `make check` stays green; `make test-msb*` is not part of it and is only manually accepted.

## Review Focus

- **Cross-worktree resolution:** running `make test-msb` from a linked worktree and from the dev VM must name the same lock file (git common dir, not `--show-toplevel`).
- **Stale lock after a kill:** a `SIGKILL` leaves the lock and heartbeat behind. The next invocation exits `75` and
  preserves the lock, naming the manual recovery: a human runs `rm -rf <lock>` after confirming no protected work
  remains. No run takes over automatically.
- **Empty-variable clobber:** `MSB_PARALLEL=` unset must not erase the dev VM's `AGENTS_SANDBOX_MSB_PARALLEL`.
- **CI drift:** the hosted workflow must keep the nested tuning and the SDK coverage after the target rename, and its retry/comments must name the new targets.
- **Effective env path and memory:** the dev VM boots from the shared project config; the values must land in the `.agents-sandbox/env` the launcher actually injects, and the parallel value must match that VM's memory (P4 at 12/16 GiB, treated as equivalent; P2 at the repo's 8 GiB default).

---

### Task 1: Cross-environment run lock

**Files:**
- Create: `scripts/with-msb-lock.sh`
- Test: `test/scripts/with_msb_lock_test.go`

**Interfaces:**
- Consumes: nothing.
- Produces: `with-msb-lock.sh [--print-lock] [--] <command> [args...]`; exit `75` when held; env `MSB_RUN_LOCK` (absolute override), `MSB_RUN_LOCK_STALE_SECONDS` (default `600`), `MSB_RUN_LOCK_HEARTBEAT_SECONDS` (default `30`), `MSB_RUN_LOCK_TERM_GRACE_SECONDS` (default `10`).

- [ ] **Step 1: Write the failing harness**

In `test/scripts/with_msb_lock_test.go`, use `RunScript(t, dir, env, repositoryScript(t, "with-msb-lock.sh"), args...)`. Cases:
- runs `sh -c 'exit 0'` in a temp dir and exits `0`; the lock directory is gone afterwards;
- propagates `sh -c 'exit 7'` as `7`;
- a pre-created `$root/.msb-run.lock` with `owner` and a per-owner `heartbeat.<id>` (epoch seconds) makes a second run exit `75` and print the lock path and owner;
- a pre-created lock whose `heartbeat` is `$(date +%s)` minus 3600 with `MSB_RUN_LOCK_STALE_SECONDS=1` is refused with exit `75` and the manual-recovery message; the command does not run and the lock stays;
- `--print-lock` from a linked worktree of a temp repo prints `<repo>/.git/.msb-run.lock` (create the repo with `porcelainGit(t, dir, "init")`, commit a file, then `git worktree add`).

Run: `go test ./test/scripts/ -run TestWithMsbLock -count=1` — expect FAIL (script missing).

- [ ] **Step 2: Implement the script**

`set -euo pipefail`. Resolve `lock`:

```bash
lock=${MSB_RUN_LOCK:-}
if [ -z "$lock" ]; then
  common=$(git rev-parse --path-format=absolute --git-common-dir 2>/dev/null) || refuse
  case "$common" in /*) ;; *) refuse ;; esac
  lock="$common/.msb-run.lock"
fi
```

The override is absolute; a relative value is rejected. With no override and no resolvable common directory (for example a VM that cannot resolve the gitdir mount), the script refuses to run rather than falling back to `$PWD`, where the two sides would take different locks. Non-repository fixtures in the harness set `MSB_RUN_LOCK` to an absolute path.

`--print-lock` prints `$lock` and exits. Acquire with `mkdir "$lock"`; on failure read `$lock/owner`'s `id` token, compute staleness from `date +%s` minus `$lock/heartbeat.<id>` (only after checking it is decimal). A stale lock is refused with exit `75` and the manual recovery (`rm -rf "$lock"`) — never taken over, because a crashed or suspended run may still have a VM alive. On success write `owner` (`host=… pid=$$ started=… id=…`) and `heartbeat.<id>`, start a background loop that stops when the directory no longer names its token (and terminates the run when the lock is replaced), and trap `EXIT INT TERM HUP` to terminate the command's process group (TERM, bounded wait, KILL), then rename-and-verify the lock before removing it.

- [ ] **Step 3: Verify the harness passes**

Run: `go test ./test/scripts/ -run TestWithMsbLock -count=1` and `shellcheck scripts/with-msb-lock.sh` — expect PASS and no findings.

- [ ] **Step 4: Commit**

```bash
git add scripts/with-msb-lock.sh test/scripts/with_msb_lock_test.go
git commit -m "feat(msb): add a per-checkout cross-environment run lock"
```

### Task 2: Suite targets and the lock

**Files:**
- Modify: `Makefile` (`.PHONY` and the `test-msb*` block)
- Test: `test/scripts/msb_targets_test.go`

**Interfaces:**
- Consumes: `scripts/with-msb-lock.sh` from Task 1.
- Produces: `make test-msb-startup`, `test-msb-sdk`, `test-msb`, `test-msb-cold`, `test-msb-startup-cold`, `test-msb-journeys`; deprecated `test-msb-in-vm`, `test-msb-journeys-in-vm`.

- [ ] **Step 1: Write the failing target tests**

In `test/scripts/msb_targets_test.go`, call the existing `runMake(t, "-n", target)` helper and assert, per target:
- `test-msb-startup`: contains `./test/msb/startup/...` and `scripts/with-msb-lock.sh`; does not contain `./internal/sandbox/msb/...`, `AGENTS_SANDBOX_MSB_VM_CPUS`, `AGENTS_SANDBOX_MSB_TIMEOUT_FACTOR`, `AGENTS_SANDBOX_MSB_DOCKER_READY_TIMEOUT`, or `AGENTS_SANDBOX_MSB_DAEMON_READY_TIMEOUT`.
- `test-msb-sdk`: contains `./internal/sandbox/msb/...` and the lock; does not contain `./test/msb/startup/...`.
- `test-msb`: contains both package paths, `-p 1`, and the lock.
- `test-msb-cold` and `test-msb-startup-cold`: contain `AGENTS_SANDBOX_MSB_ROOT_BASE` and no `AGENTS_SANDBOX_MSB_PARALLEL` unless `MSB_PARALLEL` is passed.
- `test-msb-in-vm`: prints `deprecated` and invokes `test-msb` (assert `test-msb` appears after the warning).

Run: `go test ./test/scripts/ -run TestMsbTargets -count=1` — expect FAIL on the missing targets.

- [ ] **Step 2: Refactor the Makefile**

Add `MSB_STARTUP_PACKAGES := ./test/msb/startup/...`, `MSB_SDK_PACKAGES := ./internal/sandbox/msb/...`, `MSB_LOCK := scripts/with-msb-lock.sh`, and `MSB_PARALLEL_ENV = $(if $(MSB_PARALLEL),AGENTS_SANDBOX_MSB_PARALLEL=$(MSB_PARALLEL))`. Each recipe puts every environment assignment before `$(MSB_LOCK)` and `CGO_ENABLED=1`. Set `SMOKE_ROOT`/`MSB_TEST_HOME` from `$(MSB_REUSE_ROOT)` as today. `test-msb` and `test-msb-cold` carry `-p 1`; single-suite targets do not. Add the new names to `.PHONY`. Rewrite `test-msb-in-vm`/`test-msb-journeys-in-vm` as deprecated wrappers that print a `deprecated:` line, set the old `MSB_GUEST_*` values, and call `$(MAKE) test-msb`/`$(MAKE) test-msb-journeys`.

- [ ] **Step 3: Verify**

Run: `go test ./test/scripts/ -run TestMsbTargets -count=1` and `make -n test-msb-startup test-msb-sdk test-msb` — expect PASS and the expected package paths.

- [ ] **Step 4: Commit**

```bash
git add Makefile test/scripts/msb_targets_test.go
git commit -m "refactor(msb): select suite and cache in targets, environment in env"
```

### Task 3: Environment-owned nested tuning

**Files:**
- Modify: `.agents-sandbox/env` (the dev VM's effective project config)
- Modify: `Makefile` (deprecated wrappers only, if the values move there)

**Interfaces:**
- Consumes: targets from Task 2.
- Produces: the dev VM's `AGENTS_SANDBOX_MSB_*` environment; no target-level tuning.

- [ ] **Step 1: Move the nested preset into the environment**

Append to the effective `.agents-sandbox/env`, with a comment that these are the dev VM's msb
suite tuning and a host run leaves them unset:

```
AGENTS_SANDBOX_MSB_PARALLEL=4
AGENTS_SANDBOX_MSB_VM_CPUS=2
AGENTS_SANDBOX_MSB_TIMEOUT_FACTOR=3
AGENTS_SANDBOX_MSB_DOCKER_READY_TIMEOUT=90s
AGENTS_SANDBOX_MSB_DAEMON_READY_TIMEOUT=180s
```

Treat 12 GiB and 16 GiB as equivalent for tuning: P4 at either (16 GiB measured 98 s; 12 GiB fits
by the constants and is assumed the same). A VM using the repo's 8 GiB default keeps
`AGENTS_SANDBOX_MSB_PARALLEL=2` until its config memory is raised; the environment, not the
target, carries that difference.

These are the current preset; a later tuning change edits this block only.

- [ ] **Step 2: Verify no target exports them**

Run: `make -n test-msb-startup test-msb-journeys | rg 'AGENTS_SANDBOX_MSB_(VM_CPUS|TIMEOUT_FACTOR|DOCKER_READY|DAEMON_READY)'` — expect no output.

- [ ] **Step 3: Commit**

```bash
git add .agents-sandbox/env
git commit -m "chore(msb): own the dev-VM suite tuning in the environment"
```

### Task 4: CI uses the shared targets

**Files:**
- Modify: `.github/workflows/msb-suite.yml`

**Interfaces:**
- Consumes: shared targets and the env variables from Tasks 2–3.
- Produces: the nightly/PR workflow running `make test-msb` and `make test-msb-journeys` with the nested preset exported.

- [ ] **Step 1: Export the nested preset and rename the calls**

Add to the job `env:` the five `AGENTS_SANDBOX_MSB_*` values from Task 3. Replace `make test-msb-in-vm` with `make test-msb` and `make test-msb-journeys-in-vm` with `make test-msb-journeys` in the retry loops and in every warning/error string. Update the step comments that name the old targets.

- [ ] **Step 2: Verify the workflow and guards**

Run: `make actionlint` and `make ci-guards-check` (and their `-test` targets if the script changed) — expect PASS.

- [ ] **Step 3: Commit**

```bash
git add .github/workflows/msb-suite.yml
git commit -m "ci(msb): run the shared suite targets with the nested environment"
```

### Task 5: Documentation, specs, changelog

**Files:**
- Modify: `AGENTS.md`, `CONTRIBUTING.md`
- Modify: `.operator-shared/guides/dev-environment.md`
- Modify: `.operator-shared/specs/testing/harness-smoke-tests.md`
- Modify: `.operator-shared/specs/testing/msb-journeys.md`
- Create: `changelog.d/<number>.changed.md` via `scripts/new-changelog-fragment.sh`

**Interfaces:**
- Consumes: the final target names and env keys.
- Produces: the documented contract.

- [ ] **Step 1: Update the docs and specs**

State that targets select suite and cache only, the environment owns `AGENTS_SANDBOX_MSB_*`, the dev VM's `.agents-sandbox/env` carries the nested preset, every msb run takes the per-checkout lock, and a held lock exits 75. Replace the `test-msb-in-vm`/`test-msb-journeys-in-vm` guidance with the shared targets plus the deprecation note. In the two specs, update the "Tag and location" / in-guest-variant paragraphs to match.

- [ ] **Step 2: Add the changelog fragment**

Run: `scripts/new-changelog-fragment.sh changed "The msb suite targets select the suite and cache only; in-sandbox tuning comes from AGENTS_SANDBOX_MSB_* in the environment, and every msb run takes a per-checkout lock shared by host and sandbox runs."`

- [ ] **Step 3: Verify the docs gate**

Run: `make docs-linkcheck` and `make brain-check` — expect PASS.

- [ ] **Step 4: Commit**

```bash
git add AGENTS.md CONTRIBUTING.md .operator-shared/guides/dev-environment.md \
  .operator-shared/specs/testing/harness-smoke-tests.md \
  .operator-shared/specs/testing/msb-journeys.md changelog.d
git commit -m "docs(msb): document the suite targets, env tuning, and run lock"
```

### Task 6: Whole-change verification

**Files:** none.

- [ ] **Step 1: Run the fast gates**

Run: `make shellcheck`, `go test ./test/scripts/ -count=1`, `make check-local-changes`. Expect PASS.

- [ ] **Step 2: Run the full gate**

Run: `make check`. Expect PASS.

- [ ] **Step 3: Manual acceptance**

On the host, start `make test-msb-startup` and, while it runs, confirm a second msb target from the dev VM exits `75` naming the lock and owner; let the first finish and confirm the second then runs. On the dev VM, `make test-msb-startup` must use the env preset (the `-v` log shows the pinned parallel count) and never the target-level values.

- [ ] **Step 4: Commit only if a step needed a fix**

```bash
git add -A
git commit -m "test(msb): close the target-shape verification gaps"
```
