---
description: TDD plan for the msb prebuild's per-image deadline - one shared 30-minute context currently kills the whole cold prebuild when a single slow image (hermes) outlives it.
read_if: Executing or resuming the cold-prebuild deadline fix; changing `test/msb/driver/launcher.go`'s `BuildHarnessImages`, `prepareTimeout`, or `prebuildConcurrency`; diagnosing a cold `make test-msb-cold` that fails with a context deadline while images are still building.
---

# msb prebuild per-image deadline Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans (or subagent-driven-development) to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax.

**Goal:** Give each runner-image prebuild its own deadline instead of sharing one 30-minute budget, so one slow image cannot kill every other image's build and the suite reports which image timed out.

**Architecture:** `BuildHarnessImages` derives a cancel-only parent context for the whole loop and a `prebuildImageTimeout` child context per image. The launcher build keeps `prepareTimeout`. A package-level timeout var (the same seam style as `primeSuiteImageCache`) lets a test shrink the budget and drive a fake binary: one image sleeps past its deadline, a sibling succeeds, and the error names only the slow one.

**Tech Stack:** Go `context`, `test/msb/driver`, a shell-script fake binary.

**Spec:** the cold-run evidence in `.operator-shared/plans/2026-12-07-msb-suite-targets.md`'s sibling notes and `.operator-shared/specs/testing/harness-smoke-tests.md` (the prebuild paragraph). The durable clause lands in that spec.

## Design

- `prepareTimeout` (30 min) keeps bounding the launcher build. The prebuild loop no longer inherits it.
- New `prebuildImageTimeout = 30 * time.Minute` bounds each image build and its `EnsureLoaded` transfer. 30 min is ~1.5× the observed worst in-sandbox image (hermes, 19 m 20 s under two concurrent cold builds), and the deadline is per image, so 13 slow images no longer share one budget.
- A per-image timeout fails that image's build with the wrapped process error; the joined error already carries the agent and project, so the failure says which image timed out. Callers do not check `errors.Is(err, context.DeadlineExceeded)`: `exec.CommandContext` reports the killed process, not necessarily the deadline error.
- The parent context is cancel-only (`context.WithCancel`) so returning early (a fatal prebuild error) still stops in-flight builds; it has no deadline of its own.
- Test seam: `var prebuildImageTimeout = 30 * time.Minute`, replaced in the test and restored with `t.Cleanup`. `smokeBinary` and `primeSuiteImageCache` are already package vars the test can set.

## Global Constraints

- `prepareTimeout` keeps its value and its meaning for the launcher build.
- `prebuildConcurrency` stays 2.
- The prebuild still logs `prebuilt <agent> image for project <project> in <duration>` per image.
- No docker daemon or VM in the unit test: `smokeBinary` is a fake script and `primeSuiteImageCache` is stubbed.
- `make check` stays green; the cold run is manual acceptance.

## Review Focus

- **One slow image, many fast ones:** with a per-image deadline the fast images must still succeed and the error must name only the slow image (a shared context would fail them all).
- **Cancellation on early return:** one image's failure does not stop its siblings — every build runs to completion and the errors are joined — so nothing is left running once `BuildHarnessImages` returns; only a fatal error before the builds start (a project directory it cannot create) aborts the run.
- **The launcher build's budget is unchanged:** `prepareTimeout` still bounds `go build`, and the prebuild does not extend it.
- **Steady-state cost:** warm prebuilds (~0.3–2.6 s each) must be unaffected; the deadline only matters when one image is slow.
- **Cold acceptance:** after the fix, a true cold prebuild completes without a deadline error and reports every image's duration.
- **Aggregate time stays inside the suite timeout:** per-image deadlines no longer bound the prebuild as a whole — with `prebuildConcurrency` at 2 the run can approach half the sum of the image budgets. The cold target keeps `-timeout 60m`, which the recorded 34.6-minute run clears with margin. A run that approaches that limit means several images each sit near their deadline; raise the cold target's timeout for that image set rather than the per-image budget, which would hide the slow image.

---

### Task 1: Per-image prebuild deadline

**Files:**
- Modify: `test/msb/driver/launcher.go:27-33` (constants) and `:197-255` (`BuildHarnessImages`)
- Test: `test/msb/driver/launcher_test.go`

**Interfaces:**
- Consumes: `smokeBinary`, `ProjectDir`, `ImageBuildArgs`, `primeSuiteImageCache`, `prebuildConcurrency`, `prepareTimeout`.
- Produces: `var prebuildImageTimeout time.Duration` (default `30 * time.Minute`).

- [x] **Step 1: Write the failing test**

In `test/msb/driver/launcher_test.go` (`package driver`), add a test that:

- writes a fake `smokeBinary` shell script to `t.TempDir()`: it reads `$3` (the agent name from `build --agent <name>`) and sleeps 1 s when it is `slow`, otherwise exits 0; the script also records each invocation's agent to a log file;
- sets `smokeBinary` to that script, stubs `primeSuiteImageCache` to return nil, and sets `prebuildImageTimeout = 100 * time.Millisecond` (restore both in `t.Cleanup`);
- calls `BuildHarnessImages(t, root, []ProjectAgent{{Project: "fast", Agent: "fast"}, {Project: "slow", Agent: "slow"}})` with `root := t.TempDir()`;
- asserts the returned error is non-nil and contains `slow`;
- asserts the error does **not** contain `fast` (the fast image succeeded despite sharing the run);
- asserts the invocation log contains both agents (the slow image's deadline did not abort the fast build).

Do not assert the exact error text for the timeout: `exec.CommandContext` reports the killed process, not necessarily `context.DeadlineExceeded`, so the naming assertions are the contract.

Run `go test ./test/msb/driver/ -run TestBuildHarnessImagesPerImageDeadline -count=1` — expect FAIL (`prebuildImageTimeout` undefined, and with the shared context the error also names `fast`).

- [x] **Step 2: Implement the deadlines**

In `launcher.go`:

```go
// prebuildImageTimeout bounds one runner image's build and load. The deadline is
// per image: a cold prebuild builds thirteen images and one slow image (hermes
// pays a whole Python/Node tool store) used to consume a single shared budget
// and kill every later image with it.
var prebuildImageTimeout = 30 * time.Minute
```

In `BuildHarnessImages`, replace

```go
ctx, cancel := context.WithTimeout(context.Background(), prepareTimeout)
defer cancel()
```

with a cancel-only parent and a per-build child:

```go
ctx, cancel := context.WithCancel(context.Background())
defer cancel()
```

and inside the loop, before `exec.CommandContext`:

```go
imageCtx, imageCancel := context.WithTimeout(ctx, prebuildImageTimeout)
defer imageCancel()
build := exec.CommandContext(imageCtx, smokeBinary, args...)
```

(Use `imageCancel` inside the `builds.Go` closure, so each goroutine owns its cancel; `defer` inside the goroutine is correct there.)

Run `go test ./test/msb/driver/ -run TestBuildHarnessImagesPerImageDeadline -count=1` — expect PASS.

- [x] **Step 3: Run the package and the lint gate**

`go test ./test/msb/driver/ -count=1` and `make lint` — expect PASS.

- [x] **Step 4: Commit**

```bash
git add test/msb/driver/launcher.go test/msb/driver/launcher_test.go
git commit -m "fix(msb): give each prebuild image its own deadline"
```

### Task 2: Docs, changelog, cold acceptance

**Files:**
- Modify: `.operator-shared/specs/testing/harness-smoke-tests.md` (the prebuild paragraph, near the `prepareTimeout` description)
- Create: `changelog.d/<number>.fixed.md`

- [x] **Step 1: Document the contract**

State that the image prebuild gives each image `prebuildImageTimeout` (30 min) under a cancel-only parent context, so a slow image fails alone and names itself, while the launcher build keeps `prepareTimeout`.

- [x] **Step 2: Changelog**

`scripts/new-changelog-fragment.sh fixed 'The msb prebuild gives each runner image its own 30-minute deadline, so one slow image no longer fails the whole cold prebuild.'`

- [x] **Step 3: True cold acceptance (manual, destructive)**

Only when no other msb run holds the lock. Remove the cached images the target reuses, then run it on the wiped cache:

```bash
docker builder prune -af   # clears the shared builder cache for every project on this daemon, not just the smoke images — isolate the daemon or accept that cost
GOFLAGS=-v AGENTS_SANDBOX_MSB_IMAGE_CACHE_FROM= make test-msb-startup-cold   # -v records every `prebuilt … in …` line; the empty cache source forces every layer to rebuild
```

Run it on a wiped builder cache. The cold target removes the runner images it builds, so a completed cold run leaves none behind; after an interrupted run, remove only that run's leftover smoke tags by name — never with an `agents-sandbox/runner-*` wildcard, which also matches ordinary projects' runner images.

Record total wall time, every `prebuilt … in …` line, and PASS/FAIL. Expect PASS with hermes among the slowest builds and no `context deadline exceeded`.

Result 2026-12-07 (wiped images and build cache): PASS, 2072.7 s (34 m 33 s). Slowest images: hermes 18 m 49 s, mistral-vibe 4 m 9 s, pi 3 m 28 s, claude-code 3 m 13 s, docker-storage 3 m 13 s; the other eight 40 s–2 m 2 s. Harness phase 8 m 4 s (slowest docker-storage-driver 194.6 s, qwen-code 167.2 s, opencode 165.6 s). The old shared 30-minute context would have killed this run around hermes' load.

- [x] **Step 4: Verify the docs gate**

`make docs-linkcheck brain-check` — expect PASS.

- [x] **Step 5: Commit**

```bash
git add .operator-shared/specs/testing/harness-smoke-tests.md changelog.d
git commit -m "docs(msb): document the per-image prebuild deadline"
```
