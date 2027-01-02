---
description: 'Where `go test ./...`/`make test` wall time goes (the fixed test-binary link cost and the script suites that set the test phase), how the Go build cache keys a package variant and which build-tag set each target compiles, and the rules that keep `make check` fast plus how to diagnose a slow run.'
read_if: 'Trying to speed up `make test`/`make check`, investigating a slow or hanging test or check run, changing the Makefile''s check/verify target flags (`GOFLAGS_TRIMPATH`, `NO_EMBEDDED_FFI_TAG`, the `compile-all`/`lint`/`deadcode` tags), adding a polling/wait seam or a `TestMain`, adding a real-SDK test, deciding whether a test may consume a production timeout budget, adding a tag set, or giving a tag combination its own `GOCACHE`.'
---

# Test and check performance

A check run is dominated by compiling package variants, so the only real lever is not compiling a variant twice; a test run is dominated by relinking every test binary plus the script suites that set the test phase. This covers where test wall time goes, how the Go build cache keys a variant and which build-tag set each target compiles, and the rules that keep a check fast and how to diagnose a slow run.

## Where test wall time goes

### Build cost and test-body cost

`go test ./...` always relinks its test binaries (see below), so a warm run pays a large fixed build-and-start
cost. The script harnesses are the test-body exception: `test/scripts` (~18 s) and `test/msb/driver` (~6 s) run
long enough to set the test phase, and unlike the `internal/` packages their cost does not hide behind another
package's.

Measured on 2026-12-07 (shared 16-core dev VM, load average ~9, warm `GOCACHE`, `-count=1`, after the
script-suite fixes below):

- Full run: ~48 s wall.
- Compile-and-start only (`go test -count=1 -run '^$' ./...`): ~25 s wall.

The ~20 s gap is almost entirely `test/scripts` plus `test/msb/driver`; the shared load inflates the build wall,
and an idle host falls back toward the earlier baseline. Measured 2026-10-24 (16-core VM, same conditions):

- Full run: ~12 s wall, ~55 s user + ~31 s sys.
- Compile-and-start only: ~10 s wall, ~49 s user + ~24 s sys.

A 2026-11-07 re-measurement on a shared VM saw the same few-seconds gap. That split held until the Go
`test/scripts` migration: it is now a test-body cost, not a build cost, and the levers below target it.

`make test-uncached` is `make test` plus `-count=1`, so it re-runs every test rather than returning Go's cached
result — the target to use when measuring or profiling test bodies. A second `make test` on an unchanged tree is
cache-fast.

The hermetic envelope (`make test-scrubbed`/`test-hermetic`, see `specs/testing/hermetic-envelope.md`) costs roughly 1.5×
an uncached `go test` and ~4.5× a cached `make test`; measure it against the uncached baseline, never a cache-fast run.

### Why linking is paid on every run

`go test` in **run** mode links each test binary into the ephemeral work dir, so the link command's `-o` is a
random `$WORK/b0NN/<pkg>.test` path on every invocation. That path is part of the action's cache key, so the
cached link is never reused:

- Repeated `go test -c -o <same path> ./internal/agent` — second run links zero times (cache hit).
- Repeated `go test -c -o <different path> ...` (or any run-mode `go test`) — links every time, with an
  identical `-buildid`.

So every `go test ./...` re-links all ~39 test binaries; there is no way to make run mode reuse the link.

### The embedded native library, and the tag that drops it

The microsandbox Go SDK embeds a native shared library into `internal/bundle`
(`libmicrosandbox_go_ffi-linux-amd64.so`, ~36 MB; analogous dylibs/dlls per platform) via `//go:embed`. Any
test binary that imports the `msb` package — hence `ffi` and `bundle` — carries it, so every test binary was
~44-55 MB regardless of how small the package under test is.

The SDK ships a build tag that removes the embed: `-tags microsandbox_ffi_path` swaps `bundle.go` for
`bundle_path.go`, which reads the library bytes from `$MICROSANDBOX_FFI_PATH` at runtime instead. The library is
`dlopen`ed either way, so the tag only changes where the bytes come from.

Because the unit and integration suites reach the SDK only through seams (`specs/testing/test-isolation.md`), they never
load the library, so they build with the tag and need no `MICROSANDBOX_FFI_PATH`:

| package | default | tagged |
|---|---|---|
| `internal/humanize` | 47 MB | 13 MB |
| `internal/sandbox/msb` | 44 MB | 9.4 MB |
| `internal/sandbox/vm` | 54 MB | 19 MB |
| `internal/sandbox/image` (integration) | 50 MB | 15 MB |

The unit and integration targets select it through the `NO_EMBEDDED_FFI_TAG` Makefile variable
(`microsandbox_ffi_path`); the per-target sets are in [Which target compiles which set](#which-target-compiles-which-set). The
`msb`-tagged tests (`make test-msb`) keep the embed: they are the tests that actually load the library.

Go cannot make a module's build tag the default from inside a repo, and putting the tag in `GOFLAGS` would also
hit `go build`/`go run`, producing a launcher with no embedded library. So a bare `go test ./...` still builds
the embedded (slower) configuration; use the make targets.

Measured warm effect on this machine: full `make test` ~10.6 s → ~10.0 s, build-only ~9.5 s → ~9.0 s
(user ~50 s → ~46 s, sys ~24 s → ~20 s). The wall win is modest because go-tool and compile overhead remain;
the binary size and the ~1.3 GB/run of writes are what drop.

### Test-body hotspots

Wall time is build-bound (above), and test bodies add only a few seconds in the
`internal/` packages; the packages run in parallel, so an individual package's
cost rarely reaches the critical path. The exception is the two large script
suites, which now dominate the test phase. The numbers below are per-package
test-binary time (`-count=1`, warm `GOCACHE`) measured 2026-12-07 on a shared
16-core dev VM. The host is shared with other agents, so absolute wall times
swing with load; treat them as relative.

| package | test body | dominant cost |
|---|---|---|
| `test/scripts` | ~18 s | the parallel shell-script harnesses: `TestDeadcode`'s one-off `go build` (~5 s) and the `TestCleanupMergedBranches`/`TestCIGuards` fixture waves |
| `internal/testutil` | ~7 s | the production-closure gates' `go list -deps` (memoized, ~2.4 s for the first CLI closure) and the module-wide contract scans |
| `test/msb/driver` | ~6 s | many 0.1–0.5 s PTY subprocess tests, and the two `TestQuitUntilMarkerStopsTapping…` dwells (~1 s each, now parallel); the pty stall tests cap their bound at 100 ms |
| `cmd/agents-sandbox` | ~0.8 s | 300+ small tests; per-`Execute()` preflight, now dominated by `viperconfig.NewResolver` and `t.TempDir` cleanup |
| `internal/opener` | ~0.5 s | `TestForwarderKeepsReusedListenerWhenEarlierCallbackReturns` waits 150 ms for a wrong close to manifest |
| `internal/sandbox/prepare` | ~0.4 s | many small tests, none over 0.1 s |
| `internal/sandbox/image` | ~0.4 s | `TestHostOpenerShimTimesOutWithoutLauncher` (real shim subprocess, 0.1 s timeout) |
| `internal/sandbox/state` | ~0.2 s | `TestCountActiveClients_AcquireVsCountRace` filesystem loop |
| `internal/notify` | <0.05 s | was ~1.3 s before the clock seam |

`internal/git` and `internal/sandbox/msb` are no longer hotspots: the real-git tests moved behind the `integration`
tag, and the msb real-client tests inject `ensureRuntime` or run under the `msb` tag.

The four `internal/testutil` contract tests (`TestUntaggedTestsExecuteNoAmbientTool`,
`TestUntaggedTestsReachNoUnsanctionedEnvironment`, `TestEveryTestPackageInstallsItsAcyclicFailFastMocks`,
`TestSeamFamiliesMatchDeclaredInstallers`) all need the same module-wide view, so they share it through
`module_scan_cache_test.go` — `modulePackages`, `defaultBuildTestSources`, and a per-path parsed-AST cache
(`cachedParseGoFile`). Before the cache each walked the tree and parsed every source four times (~2.1 s); now the
walk, the read, and the parse each happen once (~0.9 s). A new contract gate must go through those helpers, not a
fresh `filepath.WalkDir`.

The production-closure gates (`TestProductionCodeLaunchesNoUnsanctionedHostCommand`,
`TestProductionClosureLinksNoTesting`, `TestDriverClosureLinksNoTesting`) each shell out to `go list -deps`, which
costs ~2.4 s warm. `productionClosure` memoizes by `(root, package)` in `productionClosureCache`, so the two CLI
checks share one call and only the driver's closure is a second. A new closure gate must use `productionClosure`,
not its own `exec.Command("go", "list", …)`.

`cmd/agents-sandbox`'s per-test cost was the root preflight: every `Execute()` resolved the project identity
(`git.ResolveIdentity`, ~23% of the package) and the config mock re-ran `os.MkdirAll` on every accessor call
(`configpaths.ensureMockConfigDirectory`, ~10%). Both are gone: the mock remembers the directories it created
(`mockConfigPaths.ensureDir`), and `PersistentPreRunE` resolves through a `resolveIdentity` seam whose test
`TestMain` installs as a cwd-keyed memo of the real resolver (`memoizeIdentity`, in `identity_memo_test.go`). The
memo keys on `filepath.Abs(cwd)`, not the literal `"."` the preflight passes, so the chdir fixtures resolve
separately; it returns the real identity, so the config-slug assertions keep their value. Production keeps the bare
`git.ResolveIdentity`. Remaining cmd cost is `NewResolver` (~17%) — real config assembly the config tests depend on —
and `t.TempDir` cleanup, neither worth removing.

Within-package parallelism is where a package's shared state allows it: `configpaths.WithMockConfigPaths` uses
`t.Setenv`, and the `InstallFailFast*`/`Get` seams are process-global, so the `internal/` packages that rely on
those stay serial. The script harnesses are the exception. `test/scripts` gives every case its own temp dir and an
explicit child environment, so the whole package runs `t.Parallel()`; the one case there that swaps
`os.Args` (`TestDispatchReturnsMinusOneWhenNotAFake`) stays serial. `test/msb/driver` parallelizes only its two
independent quit-dwell subtests. The docker/VM-dependent tiers use it where their shared state allows: the
integration image-build subtests, and the harness subtests (each with its own prepared HOME tree).

### Timeout seams and failure latency

Tests that poll production budgets can hide a hang: with a missed mock the run waits the production timeout
before failing. The catchable package vars and their production values:

- `vm`: `daemonReadyTimeout` 60 s / `daemonPollInterval` 2 s; `dockerdReadyTimeout` 30 s /
  `dockerdPollInterval` 1 s; `sandboxLifecyclePollInterval` 100 ms.
- `termio`: `spinnerInterval` 100 ms.
- `options`: `SandboxStopTimeout` 30 s; `DefaultVMIdleTimeout` 10 s (consts).
- `notify`: `backoffStart` 1 s / `backoffMax` 30 s / `longLived` 30 s (the reconnect timing reads `watchClock`'s
  `now`/`wait`, which the backoff test fakes instead of sleeping); HTTP clients in `agent`/`upgrade` use
  10 s (and a 5 min download).

`vm`'s `TestMain` caps `daemonReadyTimeout`/`daemonPollInterval`,
`dockerdReadyTimeout`/`dockerdPollInterval`, and `sandboxLifecyclePollInterval`, so a mock that never answers fails in
~2 s or ~10 ms instead of the production budget. A test that needs the
production window (or a deliberately expired one) saves and restores the var itself. The dockerd production
default is a named const (`dockerdReadyTimeoutDefault`) so `TestDockerdReadyTimeoutAllowsFailOver` keeps
asserting the default, not the test-shortened var.

`make test`/`coverage`/`coverage-junit` pass `-timeout $(TEST_TIMEOUT)` (default 5m), so a wedged binary panics
with a stack dump instead of blocking for Go's default 10 minutes per package.
`test-integration`/`test-msb` already pass `-timeout 60m`.

### Docker/VM-dependent tiers (test-integration, test-msb)

The `integration` and `msb` tiers are a different cost shape from the unit suite: they are
dominated by real docker builds and real VM/image operations, not by Go linking. The `msb` suite
runs on a KVM host or in a nested-virt development VM.

Baseline measured on 2026-11-07 (shared 16-core host, warm caches, before the 2026-11-07
host-tier changes below):

- `make test-integration` ~3m56s warm / ~4m45s cold. `internal/sandbox/image` is ~221s of it;
  every other package is ≤17s. The cost is real docker builds, largest single test
  `TestRenderDockerfileAgentVersionRebuildsInstall`.
- `make test-msb-cold` ~13m37s warm / ~14m38s cold. `test/msb/startup` is ~813s (`TestHarnessSmoke`
  one-off setup ~471s + 7 subtests ~228s; the docker-storage smoke ~106s, then a top-level
  `TestDockerStorageDriverIsFuseOverlayfs`, now `runDockerStorageDriverSmoke` inside `TestHarnessSmoke`), and
  `internal/sandbox/msb` ~45s runs concurrently.

After the 2026-11-07 host-tier changes (same host, warm caches, the caching `make test-msb`):

- `make test-msb` ~20s (from ~13m37s): `internal/sandbox/msb` ~10s runs concurrently, so `test/msb/startup` is
  ~20s. That package is now one top-level test, `TestHarnessSmoke`, whose parallel subtests are the six harnesses
  plus the docker-storage smoke as a sibling — so it is bounded by its slowest subtest (hermes ~15s) rather than a
  sum. Both oh-my-pi and the docker-storage shell ready on a real signal (a startup marker; the shell's first echoed
  command, retried) instead of the 25s `settledReadyTimeout` sleep, which had been the floor.
- `make test-integration` ~30s warm (was ~3m56s): `internal/sandbox/image` ~26s, its build subtests in parallel.

Two structural costs dominate, neither visible from the call sites:

- A harness image prebuild runs `agents-sandbox build`, which ends in `EnsureLoaded` — a
  `docker save | msb ImageLoad` of the multi-GB runner image
  (`internal/sandbox/image/load.go`). The suite's microsandbox home is a fresh `os.MkdirTemp`
  per run (`test/msb/driver/root.go`'s `ResolveSuiteRoot`, and `msbtest/runtime`'s
  `InstallIsolatedRuntimeHome` for the msb package), so the microsandbox image
  cache never survives between runs and the transfer is repaid in full each time (hermes alone
  ~190s of the ~420s prebuild; its docker build is ~7s). The `AGENTS_SANDBOX_SMOKE_ROOT` /
  `AGENTS_SANDBOX_MSB_TEST_HOME` reuse (`make test-msb`, the default) keeps the home between
  runs so the transfer is paid once; `make test-msb-cold` stays fresh-per-run and removes the runner images it built.
- The classic builder's intermediate-layer cache lives in untagged parent images. Test image
  removal must use `PruneChildren: false` (`removeTestImage`) to preserve it;
  `PruneChildren: true` deletes those parents and forces every later build — and every later
  run — to re-run the node/agent/docker installs (the reason
  `TestRenderDockerfileAgentVersionRebuildsInstall` drops from ~100s to ~5s on the second run).

Both tiers run their independent stages with small bounded concurrency: `t.Parallel` on the
integration build subtests (the `INTEGRATION_PARALLEL` knob), and in `test-msb` a small internal
image-prebuild pool plus a number of parallel harness subtests admitted by a memory-gated pool
(`driver.SlotPool`): the limit is `driver.HarnessConcurrencyFor` (1.5 GiB working-set VMs after a 2 GiB host reserve;
`AGENTS_SANDBOX_MSB_PARALLEL`/`MSB_PARALLEL` overrides it), and each grant re-checks the host's free memory, so the
limit is an upper bound and a host whose memory tightens runs fewer harnesses at once. Each smoke run boots its VM at `--memory 2G` rather than the launcher's 4 GiB default; the count uses
a working-set estimate, not that ceiling, because a guest allocates only the pages it touches.
Each harness gets its own prepared HOME tree (`driver.PrepareHome`), so overlapping harnesses never share a
home. Both tiers stay serial across their top-level tests — a top-level case mutates the process-global
`docker.Get` seam at setup and restores it in cleanup, so two must not overlap — but their subtests run in
parallel and therefore share the docker daemon's layer cache and the microsandbox image home. The integration
builds get a per-build cache key so parallel builds do not orphan each other's chains, and the `podman`
job serializes (`INTEGRATION_PARALLEL=1`) because that engine's cache cannot take concurrent builds.

## Build-cache keys and target variants

### How the cache keys a variant

The action ID comes from the package's **resolved file set** and the build flags, not from the literal `-tags` string. Consequences:

- Adding a tag that selects no file anywhere in the import graph changes nothing: the entry is reused. A superset tag set therefore reuses everything a subset compiled, package by package.
- A tag that changes a **dependency's** files changes every importer. `microsandbox_ffi_path` (see [the embedded native library](#the-embedded-native-library-and-the-tag-that-drops-it)) changes the SDK and the whole sandbox import chain, so `test` (which uses it) and the `msb` suites (which deliberately do not) share almost nothing.
- `-trimpath` removes the checkout path from the compiled package, so the same source at a different absolute path hits the same entry. Without it, every worktree gets its own set. That is the only thing `GOFLAGS_TRIMPATH` buys: reuse **across checkouts**, not across runs in one checkout.
- Exception: the synthesized test main package (`pkg.test`) **is** keyed by the tag list. Adding even a bogus tag to a set rebuilds every test binary and link in it, even when no package archive changed. So test binaries cannot be shared between two tag sets; only package archives can.

Compare two tag sets directly:

```sh
GOFLAGS=-trimpath go list -export -test -f '{{.ImportPath}} {{.Export}}' -tags '<set>' ./... | sort
```

Identical paths in the second column are shared artifacts. Run it once per set and diff.

### Which target compiles which set

| Targets | Tags |
| --- | --- |
| `test`, `test-uncached`, `test-changed`, `test-race`, `coverage`, `coverage-junit`, `coverage-patch`, `coverage-patch-changed`, every `test/scripts` harness target, `test-scrubbed`/`test-hermetic` | `microsandbox_ffi_path` |
| `lint`, `lint-changed`, `compile-all`, `compile-changed` | `integration msb microsandbox_ffi_path` |
| `deadcode` matrix | `microsandbox_ffi_path`, `integration microsandbox_ffi_path`, `msb microsandbox_ffi_path`, `integration msb microsandbox_ffi_path` |
| `test-integration` | `integration microsandbox_ffi_path` |
| `test-msb*` family | `msb` (embedded FFI, deliberate) |
| `build`, `run`, `fmt`, `fmt-changed`, `validate-fmt`, `validate-fmt-changed`, `vulncheck`, `mutation` | none |

The scoped inner-loop targets (`test-changed`, `coverage-patch-changed`, `compile-changed`, `lint-changed`,
`fmt-changed`, `validate-fmt-changed`, and `PKGS=<patterns>` on
`test`/`test-uncached`/`test-race`/`coverage`/`coverage-junit`/`coverage-patch`/`compile-all`)
use the same flags as their full counterparts, so they reuse the gate's cache variants instead of
building a separate path- or tag-dependent one. The exception is `test-integration` (which also accepts `PKGS`): it
uses the `integration microsandbox_ffi_path` tags but does not set `GOFLAGS_TRIMPATH`, so with default `GOFLAGS` it
builds an untrimmed, path-dependent variant instead of reusing the gate's trimmed one. `test-integration` also accepts
`TEST=<run-regexp>`, mirroring the `test-msb*` family. The automatic changed-package targets inspect the diff and select `./...` when it changes `go.mod`,
`go.sum`, or `.golangci.yml`; an unresolvable base also selects `./...` for `changed-packages`, while
`coverage-patch-changed` resolves the base first and fails before running the suite when it cannot. A `PKGS` override
does not inspect the diff and stays scoped, so `make test PKGS=./internal/foo` still runs only `./internal/foo` after a
`go.mod` change. The changed-package targets also drop a directory whose Go files are all disabled by that target's
build tags, matching how Go expands `./...` instead of failing an explicit package with no enabled files.
`coverage-patch-changed` is an automatic changed-package target: it normally runs only the changed Go packages,
falling back to `./...` on a module-input change and failing on an unresolvable base; this matches patch coverage
because Go's per-package profile measures each package's own tests (`specs/testing/test-coverage.md`).

Inside `make check` that leaves two necessary variants: the unit set (A) and the tagged lint/compile set (B). They share every package whose file set the extra tags do not change. `-race` and `-cover` add their own variants on top, which is why `test-race`/`coverage` are not in `check`.

## Rules and diagnosis

### Rules

1. Every check/verify target that compiles sets `GOFLAGS_TRIMPATH`. One untrimmed target is enough to keep a path-dependent variant alive.
2. Reuse an existing set when the target does not need different files. `compile-all` compiles the tagged suite, so it takes lint's set; giving it a set of its own recompiles most of the module.
3. Do not vary a dependency-swapping tag between targets. `microsandbox_ffi_path` belongs in every non-`msb` target; the `msb` family needs the embed and is the one deliberate exception.
4. Ordering the heavy targets does not help. `scripts/check.sh` runs them one at a time and the cache deduplicates by content, so whichever runs first pays for the union and the rest reuse it. Reordering the list only moves which timing row shows the cost.
5. Never give a tag combination its own `GOCACHE`. One cache holds all variants side by side; splitting it forces each cache to rebuild the shared bulk and multiplies disk use.
6. A new tag that only selects new repo files is cheap for everyone else (their file sets do not change). A new tag that changes a widely imported dependency is expensive; keep it in every set or in none.

### Test-runtime levers, with cost

- **Build unit and integration with `-tags microsandbox_ffi_path`** (done). Drops the embedded library from
  every unit and integration test binary; needs the adapters seamed, which they now are.
- **Cap every polling seam in its package `TestMain`** (done for `vm` and `session`). Cheap, directly bounds
  failure latency. A test that needs the long path overrides the var locally.
- **Add `-timeout` to `make test`/`make coverage-junit`** (done; `TEST_TIMEOUT`, default 5m). Bounds a wedged
  binary; must exceed the slowest single package on the slowest runner.
- **Keep the network and the real runtime out of the unit tier** (done). The SDK installer test injects
  `ensureRuntime`; the real-client round trips are `msb`-tagged.
- **Memoize the module-wide test scans** (done, `internal/testutil/module_scan_cache_test.go`). The four contract
  gates re-walked and re-parsed the whole module; sharing `modulePackages`/`defaultBuildTestSources`/parsed ASTs cut
  the package from ~2.1 s to ~0.9 s. New gates must use those helpers.
- **Give a timing test a clock seam, not a real sleep** (done for `notify.Watch` via `watchClock`, and
  `opener.CallbackForwarder` via `forwardTimer`/`newForwardTimer`). A test that proved a dwell by sleeping now drives
  the seam: notify's backoff test fell from ~1.3 s to <0.05 s. Prefer channel synchronization where the test only
  needs the signal; reach for a seam when the dwell itself is the assertion. When the dwell is the assertion but
  the cases are independent, overlap them with `t.Parallel` on the sibling subtests (done for the driver's two
  quit-dwell cases) instead of shortening the dwell. This also removes a `specs/testing/test-isolation.md` "wall-clock
  waits" residual.
- **Keep a timeout-path test's timeout just above its poll interval** (done: pty waits 50–100 ms, the opener shim
  0.1 s). A timeout only needs to be long enough to elapse.
- **Give a production write bound a named default and a var a stall test can shorten** (done:
  `ptyWriteTimeoutDefault`/`ptyWriteTimeout`, shortened per test by `shortenPTYWriteTimeout`). Four stall tests each
  waited the production 5 s bound out; at 100 ms they cost the driver package ~0.2 s instead of ~20 s. Shorten it
  in the test that waits it, with `t.Cleanup` restoring the original, not in `TestMain` — that leaves the
  production value visible and scopes the change to the stall cases, matching `spinnerInterval`. Because the tests shorten it, nothing else fails if the default drifts, so pin the
  literal in one test (`TestPTYWriteTimeoutDefaultsToFiveSeconds`, as pruning pins `autoPruneDefaultThreshold`):
  compare the var production reads as well as the constant, since an initializer is not the constant's value, and
  never let that test run in parallel with a shortening one.
- **Parallelize a migrated shell harness's serial cases** (done across `test/scripts`, except the cases that mutate
  process state). A case belongs in the parallel wave only when it is independent: its own `t.TempDir` and an explicit
  child environment, with no `t.Setenv`, `os.Chdir`, or other process-global state. Go rejects `t.Setenv` in a parallel
  test or one under a parallel ancestor, so `TestMsbTargets` (`test/scripts/msb_targets_test.go`), which sets
  `MSB_PARALLEL` in its subtests, stays serial and is the package's one non-parallel test.
- **Memoize a subprocess closure lookup** (done: `productionClosure` in `internal/testutil`). Three gates ran
  `go list -deps` (~2.4 s warm each); two ask for the same CLI closure. A `(root, package)` memo cuts the package
  by ~2 s. The next closure gate must use `productionClosure`. Pin the memo with fixture modules as well as the real
  ones: two roots and two packages in one root must answer separately, which a key that drops either part would not.
- **Memoize a per-test-constant lookup behind a seam** (done for the cmd preflight identity). A value that only
  depends on the working directory was recomputed on every `Execute()`; a `resolveIdentity` seam plus a cwd-keyed memo
  in `TestMain` computes it once per directory (~23% of the package). Key the memo on the resolved path when the
  caller passes `"."`, or every chdir fixture collapses into one entry. The same shape works for the config mock's
  directory creation (`mockConfigPaths.ensureDir`), which makes each mock dir once instead of per accessor call.
- **Wait on exit, not on the retype interval** (done: `test/msb/journeys` `typeUntilExit`). A poll loop that sleeps
  the 2 s lost-input retype interval before rechecking exit charges every shell command 2 s; `WaitExit` returns as
  soon as the process reaps, keeping the retype cadence only for a lost input. `journeys` fell ~60 s → ~13 s solo.
- **Give host-side journey tests Context-scoped timeout and poll seams** (done: `test/msb/journeys`). The untagged
  package's 151 remaining serial tests held its ~8.2 s test body in a ~7.4 s serial chain because `t.Setenv` and
  package-level `quitPollInterval`/`launcherExitWait`/`animatedDialogSettle` blocked `t.Parallel`.
  `Context.TimeoutFactor`, `QuitPollInterval`, `LauncherExitWait`, and `AnimatedDialogSettle` (their production
  defaults pinned in one test each) replace the process-global mutations; new host steps read these from Context.
  With the tests parallel and their explicit failure timeouts and late-arrival sleeps trimmed, the test body fell
  ~8.2 s → ~1 s (~10 s → ~3.8 s wall including compile/start), with `go test -race` clean.
- **Keep shell-script guard checks in-process** (done: `ci/check-ci-guards.sh`). A per-clause `grep`/`awk` helper
  spawned ~200 processes per fixture case (99 grep, 75 awk); bash builtins, one cached per-job block extraction, and a
  single-pass job timeout scan cut it to ~31 `execve` (~0.79 s → ~0.23 s per fixture case; `test/scripts` ~64 s →
  ~51 s under similar load). Pure-bash helpers that print lines must `return 0` or guard with `|| true` under
  `set -e`, and a loop ending in `[[ ... ]] && action` inherits status 1 from its last non-matching line.
- **Prefilter secret scans before regexes** (done: `secretshape`). `TextLeaksSecret`/`LooksLikeSecretValue` now skip
  `textAssignment` without `:`/`=`, `commandTextLeaks` without `-`/`@`, and the shape regexes for lines with none of
  `:@=-_`, a digit, or an uppercase byte. The first-run 2 MiB instruction-cap test fell ~1.9 s → ~0.09 s, which also
  cuts production host-seed latency at the cap.
- **Do per-file scan work lazily** (done: `internal/testutil`). Marker node extraction and sanction AST work run only
  when a file has a marker/candidate call, ambient scan skips files that cannot import an ambient surface, and
  `readProductionSources` reads the module once per test binary.

### Diagnosing a slow run

`scripts/check.sh` prints wall time and the CPU seconds of the target's process tree. High CPU-seconds relative to wall means the target is compiling, not analysing or testing.

Keep `GOCACHE` and `GOLANGCI_LINT_CACHE` outside the checkout. `test/scripts`'s `TestTrackScriptInputs` walks the repository root, and Go's test cache hashes opened directory entries: a cache directory inside the checkout changes an entry's mtime every run, so `test/scripts` never cache-hits, and the walk also traverses the cache tree. With the cache outside, an unchanged `test/scripts` run is a cache hit instead of re-running the package.

Before acting on it:

- Re-run the target warm. A first run after a VM restart, a Go toolchain bump, or a change to `GOFLAGS` pays a one-time recompile of every variant; `GOCACHE` is `/var/tmp/go-build`, so it does not survive a VM reset.
- Bare `go test`, IDE builds, and `gopls` create **untrimmed** variants. `build`/`run` stay untrimmed on purpose (absolute debug paths), so their compiles never feed a check target.
- A `make check` that reports every heavy target at full-compile cost is usually cold, not regressed. Compare a single target's warm rerun before changing structure.

The cache is not the whole cost: the test run itself, golangci-lint's analysis, and linking test binaries are real work that no variant unification removes. The test phase's own split is in [Where test wall time goes](#where-test-wall-time-goes).
