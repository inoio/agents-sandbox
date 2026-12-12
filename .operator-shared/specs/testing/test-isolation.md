---
description: Contract for keeping tests off real host state - where test doubles and fail-fast installers live (the `<pkg>/<name>test` test-support subpackages), the fail-fast seam mocks installed by every test package's TestMain, the external-TestMain rule, the file-scope vs declaration-scope `//deadcode:ignore` policy, the host-home redirect in WithMockConfigPaths, the seam import-chain exceptions, the parent-owned TMPDIR for helper subprocesses that call os.Exit, the msb-tagged isolated runtime home, its version-checked runtime pair and its stop-then-remove sandbox teardown, the rule that seam overrides must be restored so the suite stays idempotent under -count>1, the trap that a dependency memoizing an environment variable (docker/cli `config.Dir()`) is not isolated by t.Setenv, the absolute-write-root invariant that guards every state/config write funnel at the consumer so an unresolved root cannot write relative to the process CWD, the hermetic envelope (`make test-scrubbed`/`test-hermetic`) with its uid-0 strict tier, the host-figure seam (`internal/hostfigures`) shared by `vm`/`prepare`/`session`, and the `--sentinel` pass that pins the host RAM/CPU/available-memory figures to non-host sentinels.
read_if: Adding a test package, a test double, or a TestMain; deciding where a test double or fail-fast installer lives; debugging a test that reads or writes real host state (config, home, docker, msb, doctor), an msb-tagged test that leaks a sandbox/VM, an msb-tagged test that behaves as if an older microsandbox runtime ran or fails only on a reused `AGENTS_SANDBOX_MSB_TEST_HOME` home after an SDK bump, a re-exec helper that leaves `TestMainHelperProcess*` directories in `TMPDIR`, a test that passes at -count=1 but fails under -count>1, or a state/config/lock write that must reject a path that did not resolve to an absolute root; the hermetic envelope targets (`make test-scrubbed`/`test-hermetic`) or a failure only the scrubbed/uid-0 run sees; when a test's DOCKER_CONFIG/HOME no longer reaches docker/cli's config loading; or when a test depends on the host's RAM or CPU count, or a host-figure read (`--sentinel`) must be pinned or seamed.
---

# Test isolation

## Contract

Tests must never read or write real host state. The tool dispatches all side-effecting work through injectable seams;
under tests each seam defaults to a **fail-fast** implementation that panics on first use, so a test that reaches real
resolution fails loudly instead of silently touching the host.

Every test package installs the fail-fast defaults in `TestMain`, for every seam family its tests can import without a
test import cycle. Each installer lives in the seam's test-support subpackage (see "Test-support packages" below), so
the call names it there. The normal call is `mocks.InitFailFastMocks(m)` (`internal/testutil/mocks`), which installs all
six seam families:

- `configpathstest.InstallFailFastConfigPaths()`
- `dockertest.InstallFailFastGet()`
- `doctortest.InstallFailFast()`
- `msbtest.InstallFailFastGet()`
- `notifytest.InstallFailFast()`
- `openertest.InstallFailFast()` (the host opener's `xdg-open`/`open` spawn)

A test that legitimately exercises a seam opts in with `WithMockConfigPaths(t)` (or the docker/msb/doctor/notify/opener
equivalent).

The set is enforced, not hand-maintained. Three tests in `internal/testutil/isolation_contract_test.go` pin the chain:

- `TestSeamFamiliesMatchDeclaredInstallers` checks the family registry against the code: every exported
  `InstallFailFast*` declaration in the module's non-test sources must be registered, so a new family cannot go
  unchecked.
- `TestInitFailFastMocksInstallsEveryFamily` reads the wrapper's own body, so a dropped installer cannot leave its ~30
  callers silently unprotected.
- `TestEveryTestPackageInstallsItsAcyclicFailFastMocks` derives each package's expected families from the module import
  graph: a family is skipped only when the family's package imports the test package, which is exactly when importing it
  would cycle. A new test package, a dropped installer, or a `main_test.go` without a `TestMain` fails it.

The per-package check credits only direct calls that run before `m.Run()`: installers must be called directly in
`TestMain`, not from a helper, a `defer`, or a closure, and never after the tests start. An unqualified
`InitFailFastMocks(m)` counts as the wrapper, so the wrapper's own package can install it without importing itself. The
walk covers the module root too, so a package beside `go.mod` is checked like any other.

A package whose tests are a **same-package** (`package X`) test cannot import any test-support family whose package
transitively imports `X`: the test-support package imports `X`, so importing it back cycles. Such a package either
calls the importable `InstallFailFast*` functions directly in `TestMain` (each with a comment naming the family it must
skip) or, when no family cycles, the `mocks` wrapper. A package with an **external** test package (`package X_test`)
has no such limit — the external test package sits outside the import graph `X` reaches — so it installs every family,
directly or through the wrapper.

Which families are reachable is not enumerated here: `TestEveryTestPackageInstallsItsAcyclicFailFastMocks` derives each
package's expected set from the module import graph, so a family is skipped exactly when its test-support package
transitively imports the test package, and every family is expected when the `TestMain` is external. Some illustrative
cases:

- `configpaths`, `notify`, `opener`, `doctor`, `docker` and `sandbox/msb` own a seam, have external `TestMain`s, and
  install every family.
- `agent`, `filewalk` and `projectguard` are same-package and install every family except notify — `notify` imports all
  three — and none reaches a seam in its own code; if one ever gains such a call, the seam must be reached through an
  injected dependency rather than a global.
- `termio` is same-package and skips both the doctor and notify families, whose packages import `termio`.

Nearly every seam-chain package installs `openertest.InstallFailFast()` (the host opener's `xdg-open`/`open` spawn), so
a dropped opener installer is the accidental omission the derived check catches.

`internal/testutil/mocks` calls the wrapper unqualified from its `TestMain`, since a package cannot import itself.
`TestInstalledFailFastDefaultsPanic` asserts the wrapper's effect there — each family's fail-fast is the one in
effect, panic message included — which also puts the wrapper's body under that package's own coverage profile
(`make coverage` measures per package, so a package with no test files reports 0%).

Add a `main_test.go` with such a `TestMain` to every new package that has tests; the contract test fails without one.

## Test-support packages

A test double or a fail-fast installer never ships in the production import graph. Each lives in a
`<pkg>/<name>test` subpackage beside the package it supports — `configpathstest`, `dockertest`, `doctortest`,
`hostfigurestest`, `msbtest` (with its `msbtest/runtime` isolation-helpers leaf), `notifytest`, `openertest`,
`termiotest` — so the shipped binary links neither `testing` nor the double. The subpackage name is the package name
plus `test` (for example `configpaths` → `configpathstest`, `termio` → `termiotest`). The central doubles keep the
`testmock*.go` file name the Codecov glob and the lint path rule match, except `termiotest`, whose double is `mock.go`.

Two shapes. A **sibling double** — a `<pkg>/<name>test` subpackage — supports exactly one production
package (the marker and `TestMain` rules below). **Shared test infrastructure** — the pty driver, the
harness table, the `test/scripts` helpers — lives under the top-level `test/` tree and is shared by
suites, not owned by one package.

Each test-support package's own tests declare `TestMain` in an **external** test package (`package <name>test_test`).
The isolation contract test treats an external `TestMain` as reaching every seam family — it can import
`internal/testutil/mocks` with no test import cycle — so the leaf's `TestMain` installs the full fail-fast set, not the
acyclic subset a same-package `TestMain` is limited to.

A test-support `.go` file carries a **file-scope** `//deadcode:ignore` marker on its package clause
(`reason="test support: referenced only by _test.go files"`); the dead-code gate scopes that marker to every function
in the file, so the double is not reported as dead. A production file that exposes a symbol only the test-support
package reads instead carries a **declaration-scope** marker naming that reader — `configpaths`' bare-checkout locator
(`reason="test seam: only the configpathstest package reads the installed locator"`) and
`notify/testseam.go`/`opener/testseam.go` (`reason="test seam: only notifytest sets it"`). Both forms are required: an
unmarked test-support symbol fails `make deadcode`, and a marker whose symbol is no longer test-only is a stale marker
the gate rejects.

## Helper-process temp directories

A test subprocess that exits through `os.Exit` skips `testing.T` cleanup, including cleanup of `t.TempDir()`. When the child needs temporary directories, its parent creates a `t.TempDir()` and passes that path as the child's `TMPDIR`. Any child temp directories left by `os.Exit` then stay inside the parent-owned tree and are removed by the parent's normal test cleanup.

## The SDK and the native library

Tests must not reach the real microsandbox SDK either. `realMsbClient` delegates every SDK call through a
package seam var — `getSandbox`, `createSandbox`, `listSandboxesWith`, `getVolume`, `createVolume`,
`listVolumes`, `removeVolume`, `imageGet`, `imageList`, `imageRemove`, `imageLoad`, `realImageInspect`,
`imagePrune`, `storageUsage`, plus `resolveRuntime`/`ensureRuntime` — so its unit tests inject fakes and never
load the embedded native library or read the developer's real runtime. A new adapter routes its SDK call
through a seam and gets a fake-based unit test; the real round trip, if wanted, goes in an `msb`-tagged test
(`make test-msb`), which keeps the embedded library.

This is also why the unit and integration suites build with `-tags microsandbox_ffi_path` (see
`guides/test-runtime-cost.md`): the tag drops the SDK's ~36 MB embedded library from every test binary, and
because the tests reach the SDK only through seams, no `MICROSANDBOX_FFI_PATH` is needed.

An `msb`-tagged test keeps the embedded library **and** provisions its own runtime home. `internal/sandbox/msb`'s
`TestMain` points `MSB_HOME` at a fresh temp home, and each real-client test converges that home on the SDK-pinned
runtime before its first SDK call (`EnsureIsolatedRuntime`). The runtime install is lazy — it runs on the first test, not in
`TestMain` — so `compile-all`'s `-run=^$` stays inert. Without this the SDK resolves its default `~/.microsandbox`,
where a runtime left by a pre-decoupling agents-sandbox install fails sandbox creation with the native library's
"no tested sandbox launch contract for runtime <v>" after an SDK bump; the launcher repairs only its own private home
(`specs/volumes/runtime-home-decoupling.md`).

The installed home must also be the one `configpaths.MSBHome()` names: the launcher's `sandbox/msb`
adapter resolves its explicit local sandbox/volume destination from it (the SDK's ambient operations
resolve from `MSB_HOME`), so the harness opts the fail-fast config resolver into serving the private
home from `MSB_HOME` (`configpathstest.UseMSBHomeFromEnv`) and creates the home under a final `msb`
segment, keeping the two on one directory. Without it the msb-tagged suite reaches the fail-fast
resolver and panics.

A test that installs `WithMockConfigPaths(t)` instead of leaving the fail-fast resolver in place
defeats that alignment: the mock's `UserDataDir()` is rooted in its own `t.TempDir()`, so
`configpaths.MSBHome()` names a temp home that the SDK's `MSB_HOME`-derived one does not contain. A
test that needs both — creating a volume through the real client and then resolving its host path
through the adapter, which is what `readback`'s msb-tagged test does — uses
`configpathstest.WithMockConfigPathsMSBHomeFromEnv(t)`, the mock's opt-in mirroring
`UseMSBHomeFromEnv`: `UserDataDir()` then follows `MSB_HOME`, while the state directories stay in the
mock temp tree.

A set `AGENTS_SANDBOX_MSB_TEST_HOME` overrides this with a directory kept between runs (its final segment must be
`msb`, for the same alignment); the harness suite's `AGENTS_SANDBOX_SMOKE_ROOT` does the same for its temp root, so
the SDK runtime is not downloaded and the cached images are not re-transferred on every run — the caching
`make test-msb`, which also keeps one runner-image tag per agent rebuilt in place. `make test-msb-cold` is the fresh, self-cleaning tier: no reuse, and the runner images it
built are removed at teardown (the microsandbox image transfer dominates the suite's wall time, so the cold tier is
the exception rather than the default). The
reuse directory is resolved to an absolute path and held under an exclusive lock beside it for the run's
lifetime; an aliased (symlinked) home locks both its canonical target and the configured alias, so aliases serialize
and a run still on the pre-canonical layout waits, so two runs that share it serialize instead of one run's post-run sandbox sweep destroying the other's
live VMs.

A reused home is version-aware. On the first `EnsureIsolatedRuntime` of a run the helper resolves the home's runtime
pair, reads `<home>/bin/msb --version`, and compares it with the SDK pin (`msbSdk.SDKVersion()`, the value
`msb.PinnedRuntimeVersion()` reports). A complete pair from another version is replaced by the SDK installer under
`Force` — no pre-delete, so the installer's atomic backup-and-rename owns the swap. An incomplete pair's stray
files under `<home>/bin` and `<home>/lib/libkrunfw*` are removed first, because the installer refuses a partial pair;
the removal happens only when the home holds exactly one of the platform-specific pair files and the resolver's error
names the home's paths, so a configured override's error never authorises deleting a home remnant, and a `bin/` or
`lib/` that is not a real directory (a symlink out of the home) is refused before both reuse and cleanup. A pair resolved outside the home (a
`paths.msb` or `MSB_CONFIG_PATH` override) is refused rather than repaired: a reinstall cannot change what resolution
prefers, and deleting the resolved path could destroy a developer's runtime. The post-install check reads the pair
ordinary resolution selects, not only the installer's return value.
The installed binary, not a version marker, is authoritative. The per-SDK-version FFI cache under
`<home>/lib/v<version>/`, the runtime database, and the image cache are untouched; the database is forward-only, so
replacing the pair does not make a home last used by a newer runtime readable by an older one. A repair is announced
on stderr, and the verified version is reported by `runtime.Version()` so a failure names it.

The helper also clears `MSB_PATH`, `MSB_LIBKRUNFW_PATH`, `MSB_AGENTD_PATH`, and `MSB_CONFIG_PATH` in `setMSBHome`:
the SDK resolver prefers them over the home, so leaving one set would let the version probe inspect one pair while
sandbox operations launch another (an old `MSB_AGENTD_PATH` reproduces exactly the stale-agentd symptom this guards).

By default, because that home is **fresh per test process**, a sandbox leaked by one run is invisible to the next: `WithReplace`
only replaces a same-name sandbox within one runtime home, and the teardown deletes the home, so a surviving VM can
never be reached by a later invocation. Three rules keep the msb-tagged tests from leaking:

- **Stop before removing.** The SDK contract is "`Remove` deletes the sandbox's persisted state. The sandbox must be
  stopped"; a detached sandbox (`WithDetached()`) keeps running past the Go process, so a bare `Remove` on a running
  one fails (and is easy to swallow) and the VM runs forever. Tests tear down with `SandboxHandle.Destroy`
  (identity-safe stop-and-remove), never `Remove`.
- **Sweep after the run.** `TestMain` destroys any sandbox left in the isolated home after `m.Run()` returns and
  before removing the home, so a test that failed or panicked without reaching its own cleanup cannot leak a VM
  pointing at a deleted home. It does **not** cover a hard kill — a `-timeout` expiry, SIGINT, SIGKILL, or an OOM
  exits the process without returning from `m.Run()`, so the sweep never runs and the idle-timeout backstop is what
  stops that VM. A failed sweep is reported and the home is kept, so the surviving sandbox stays reachable for manual
  cleanup instead of vanishing with the home. The sweep is a no-op when no test resolved the runtime, so
  `compile-all`'s `-run=^$` stays inert — the same guard `specs/testing/harness-smoke-tests.md` gives its temp root.
- **Backstop with an idle timeout.** A sandbox a test creates also starts with `WithIdleTimeout`, so if the test
  binary is hard-killed — where neither `Destroy` nor the sweep can run — the runtime still stops the idle VM instead
  of leaving it up forever. The timer fires on *exec* silence (a sleeping job or a `Job.Inspect` poll does not reset
  it), so the value must exceed the test's own context budget; it is a stop, not a remove, so it reaps the process but
  not the persisted sandbox. The listener-free default (`IdleTimeout` zero) is unlimited.
- **Child processes borrow the parent's home.** A test that needs cross-process behaviour re-executes the test binary
  with the parent's home in its environment (`TestRealClientSandboxLifecycle`). The child points `MSB_HOME` at that home and
  never calls `EnsureIsolatedRuntime`, so its own `TestMain` sweep stays a no-op and cannot destroy the parent's
  sandboxes. It is spawned without `AGENTS_SANDBOX_MSB_TEST_HOME` (`runtime.WithoutReuseHome`), because a reused home
  is held under the parent's exclusive lock for the whole run — a child whose `TestMain` ran `InstallIsolatedRuntimeHome`
  with that variable set would block on the lock forever while the parent waited on the child's ready line.

## Host-home redirect

`configpaths.WithMockConfigPaths(t)` roots a `mockConfigPaths` in `t.TempDir()` **and** redirects `$HOME` into
`<tmp>/home`, so a stray `os.UserHomeDir()` / `os.Getenv("HOME")` in a test resolves inside the temp tree. Tests using
it must not be `t.Parallel` (`t.Setenv` forbids it). `WithMockConfigPathsHomeError(t, err)` installs a mock whose
`UserHomeDir` fails, to exercise host-home resolution failures.

## Project-path CWD pin

`configpaths.WithRealConfigPaths(t)` — the opt-in for the real path resolver — also pins the CWD to a fresh
`t.TempDir()`, for the same reason `WithMockConfigPaths` pins `$HOME`: the real project base is derived from the CWD's
checkout layout. Without the pin, a test that inherited the suite's CWD resolves a different base inside a bare
checkout's worktree (that checkout's bare root, not the relative `.agents-sandbox`), so a project-path assertion depends
on where the suite runs. The helper fails fast if the pinned temp dir still resolves to a bare-root base (i.e. `TMPDIR`
sits inside a bare checkout). A test that needs a specific layout chdirs into its own fixture after the call, as the
bare-checkout tests do. This is why `configpaths`' project-path accessor tests assert the relative base without
pinning the CWD themselves, and it closes the incident below.

## Hermetic envelope

`scripts/hermetic-envelope.sh` runs the default suite decoupled from the execution environment, as two make targets:
`make test-scrubbed` (a module copy outside any git checkout, run under `env -i` with an explicit variable allowlist
and a pre-warmed module cache, with `-count=1` so Go's test cache is not consulted) and `make test-hermetic` (adds a
loopback-only network namespace via `--netns`, isolating name resolution and sockets). The suite must stay green under
both.

The cadence is a required PR check and the release gate: the `hermetic` CI job runs `make test-hermetic`, it is in the
`protect main` ruleset, and on a release tag `release.needs` names it, so a red envelope refuses to publish. The
measured runtime is about three minutes. The envelope becomes the default `make test` only once it stops being the local
loop's bottleneck (see `guides/test-runtime-cost.md`); until then the strict run stays the PR and release gate. The hosted runner restricts unprivileged user namespaces
(`kernel.apparmor_restrict_unprivileged_userns`), so the job lifts the restriction and warms the module cache before the
offline, namespaced run (`specs/ci/ci-pipeline.md`).

The `--netns` tier runs as uid 0 (`unshare --net --map-root-user`), so a test must not depend on the effective uid: a
permission-denial fixture induces the read/write failure through a package seam, never `chmod`. The fixtures the tier
surfaced now do this and it is green; the other permission-denial fixtures still `chmod` and skip under root
(`requireNonRoot` or an `os.Geteuid() == 0` guard), so the strict tier does not exercise their error branches.

## Ambient-environment gate

The fail-fast seams cover config, home, docker, msb, doctor, notify and the host opener. They do not cover
the ambient OS itself: a default-suite test can still open a real socket, read or write the process environment,
stat a device path, signal the process, or exec an absolute-path binary.
`TestUntaggedTestsReachNoUnsanctionedEnvironment` (`internal/testutil/ambient_environment_contract_test.go`)
closes that gap for known direct forms. It parses every `_test.go` the default build compiles and fails on such a call
unless the statement carries, or has immediately above it, a reason-bearing `//testenv:allow <reason>` marker,
mirroring the dead-code gate's `//deadcode:ignore`.

A marker sanctions the innermost statement that contains the call, so a formatter that wraps the call does not detach
the marker. It may sit inside that statement's own lines or on a standalone line immediately above it; a marker
elsewhere in the enclosing function does not sanction the call, and it must carry a reason (`//testenv:allow <reason>`;
a bare marker, or a longer word such as `allowance`, does not count). Markers are read from the file's real comments,
so marker text inside a string literal is not a sanction, and a control statement (`if`/`for`/`range`/`switch`/
`select`) stops at its body's opening brace: a marker in the body cannot approve an unmarked read in the condition.
The gate covers these known direct forms:

- `net.Listen`/`Dial`/`Lookup*` (a real socket or name resolution; an `httptest` server is addressed through its
  own client and is not flagged);
- `os.Getenv`/`LookupEnv`/`Setenv`/`Unsetenv`/`Environ` (Go's testing package owns this surface through
  `t.Setenv`, so a direct call leaks across tests);
- `os.Open`/`OpenFile`/`Stat`/`Lstat`/`ReadFile`/`ReadDir`/`Readlink` of a `/dev/...` literal;
- `syscall.Kill`;
- `time.Sleep` (a clock wait: a test that waits for an event blocks on the seam's signal instead, and only a
  genuine dwell — a poll cadence, a negative assertion that something does not happen within a window, the spinner's
  frame cadence — keeps the sleep under a reason-bearing `//testenv:allow` marker);
- `exec.Command`/`CommandContext` of an absolute-path literal (the existing ambient-tool check in
  `real_command_contract_test.go` still covers `docker`/`gh`/`git`/`gpg`/`msb`/`ssh`, and a shell interpreter is
  allowed there);
- a known host-figure read — the raw `sysinfo.NumCPUs`/`TotalMemoryGiB`/`AvailableMemoryMiB`, the seam accessors
  `hostfigures.NumCPUs`/`TotalMemoryGiB`/`AvailableMemoryMiB`, and `sandbox/vm.BootMaxMemoryMiB` (`hostProbeCalls`) —
  because a direct call resolves the seam's host default unless the test pins it, so it makes the test depend on the
  runner's hardware just as a raw read does.

The scan is a source heuristic over known direct selector calls, not a proof of isolation. It does not see method
forms (`net.Dialer.Dial`, `net.DefaultResolver.LookupHost`, `net.ListenTCP`), an `http` client, `os.UserHomeDir`
(a `$HOME` read), a device path computed instead of written as a literal, or a shell interpreter running the command.
Those stay a review responsibility; the gate guards against the common direct form regressing.

`TestAmbientEnvironmentUses` pins the scanner and the marker semantics.

## Production host-command gate

The launcher reaches Docker, microsandbox, and git through their in-process SDKs, so a production
shell-out is a deliberate exception. Four packages own the remaining host commands: `opener`
(`open`/`xdg-open`), `notify` (`osascript`/`notify-send`, the audio players, and their `LookPath`),
`hostenv` (`git config --global` for the commit identity), and `runtime` (`msb --version` before the
FFI library loads). Everything else stays in-process.

`TestProductionCodeLaunchesNoUnsanctionedHostCommand` (`internal/testutil/host_exec_contract_test.go`)
enforces that: it scans the non-test sources of the CLI's production closure
(`go list -deps ./cmd/agents-sandbox`) that the host platform's default build compiles, and fails on
`os/exec`'s `Command`/`CommandContext`/`LookPath`, `os.StartProcess`, and
`syscall.Exec`/`ForkExec`. The package set and build-file selection come from the host GOOS/GOARCH, so
the gate does not scan a file that only another platform compiles.

A use is sanctioned by a reason-bearing `//hostexec:allow <reason>` marker — the same marker semantics
as `//testenv:allow`, shared through `source_markers_test.go` — placed where the launch is:

- Each marker belongs to the syntax it annotates, and a launch is judged only by its own markers. A
  standalone marker (only whitespace before it, at any indentation) annotates the first syntax that
  starts after it within the innermost syntax enclosing it, else that enclosing syntax; a trailing
  marker annotates the call whose closing line it follows, else the innermost syntax enclosing it. So a
  marker opening a wrapped call's arguments belongs to the argument it opens — or to the enclosing call
  when that argument is a literal — rather than to a later launch, and an unmarked outer `exec.Command`
  is still flagged when an argument it computes is itself marked.
- A launch call — a direct call (`exec.Command("git")`, `exec.Command(...).Output()`,
  `(exec.Command)(...)`) or a call through a seam (`execCommand(...)`) — is sanctioned by its own
  markers, a standalone line immediately above it, or — when the call is the whole work of its
  statement — the statement's own markers. A wrapped initializer closes on its trailing marker
  (`exec.Command(\n…\n) //hostexec:allow …`). A `var` declaration that gives one variable one
  initializer — local or package-level — counts the initializer as its work (`//hostexec:allow …`
  above `var cmd = exec.Command(…)`); one with several variables or initializers does not, and a
  launch wrapped inside that initializer (`var cmds = collect(exec.Command(…))`) needs its own
  marker. A launch nested in another call (`collect(execCommand(...))`) is not that statement's work,
  so the marker that sanctions the enclosing statement or call does not sanction it: each launch
  routed through a seam needs its own marker, and a new call site in an already-sanctioned package
  fails until it is given one.
- A launcher the code only references launches nothing itself, so the marker of the call that receives
  it — on that call's line or above the statement — does not cover it. A reference is sanctioned by its
  own marker or a standalone line above it, or, when a package-level `var` declares it as its value,
  by that declaration's marker (`var execCommand = exec.Command //hostexec:allow …`, on the line or
  above it). A declaration whose initializer merely receives the reference
  (`var command = register(exec.Command)`) does not name it.
- A selector whose base resolves to a function-local object (a parameter, result, `:=` or `var`
  declaration or a local type named `exec`) is not a launcher, so a locally shadowed name is not
  reported. A callee that the parser leaves unresolved is matched by name, so it is the package seam
  even when that seam is declared in another file: a launch in a sibling file still fails without its
  own marker.

The scan is a source heuristic: it does not see a dot import, an `exec.Cmd` composite literal, an
`exec.Command` function value copied into a second variable, a seam declared inside a function or
reached through a second variable, a launcher method value, or a command string assembled elsewhere.
A marker on a line shared with other work is read positionally: a launch needs its marker on its own
line, on the call it closes, or in a statement the launch is the whole work of. Those limits stay a
review responsibility; the gate stops the common regression.

## Host-figure seams and the sentinel pass

A production read of a host figure (installed RAM, CPU count, available memory) is invisible to the ambient gate,
which sees only a test's direct call. The reads live behind one seam, `internal/hostfigures`: `vm`'s boot RAM and CPU
defaults, `prepare`'s available-memory read, and `session`'s two reads all go through it. The gate still flags a direct
read of the raw `sysinfo` functions or of the seam accessors in a default-suite test — the seam is the fix, and the gate
keeps a new direct read from reappearing.

The seam alone cannot falsify a remaining host read (the envelope's copy leaves the host figures unchanged), so the
envelope runs a second, **sentinel pass** (`--sentinel`): it sets `AGENTS_SANDBOX_HERMETIC_SENTINEL`, and the fail-fast
installer a test binary runs pins the seams through `hostfigurestest.InstallSentinelsFromEnv` to non-host sentinels
(RAM 1 GiB, CPUs 1, 1 MiB available). Every TestMain that installs a fail-fast family installs the sentinel too —
`mocks.InitFailFastMocks` for the packages that can import it, and the hand-mirrored TestMains (which install families
directly because the wrapper cannot reach them) call `hostfigurestest.InstallSentinelsFromEnv` themselves; two contract
tests keep both wired. `test-scrubbed` (the floor, on macOS too) and `test-hermetic` (the strict tier) each run a
normal pass then the sentinel pass, and `test-hermetic-sentinel` runs the strict sentinel pass alone. A test that still
derives an expected value from the real host figures then fails; a test that pins the value it asserts against, or
compares seam to seam, passes. The leaf's own wiring test asserts the defaults are the `sysinfo` functions by qualified
name, so it reads no host figure and needs no `//testenv:allow`. The sentinel is read in `TestMain`, before Go's
test-cache log records env reads, so a run that sets it must pass `-count=1`; the `test` target forces it, and the
envelope already does.

## Deliberate real-state reads

The `integration`-tagged image tests (`internal/sandbox/image/render_integration_test.go`) are the sanctioned exception
to "tests never read real host state". They resolve the agent release to bake from the launcher's real root
state — `RootState.updates.agents[<agent>].latest_version`, the release the upgrade prompt offers — through
`configpaths.WithRealConfigPaths(t)`, so a machine that has used the agent bakes a recent real release with no network
dependency and no hard-coded version that goes stale. When the cache is empty (a fresh CI runner) the test resolves the
release once through `agent.LatestVersion` and records it in the real root state, preserving `last_checked` so it does
not suppress the developer's own upgrade check; the rest of the suite then reuses it. The read/record helpers are
`cachedAgentVersion` and `recordCachedAgentVersion` (`agent_version_cache_test.go`, `render_integration_test.go`).

They also read the runtime's build CA. `integrationBuildCACertificates` assembles the bundle from
`productionBuildCASourcePaths()` instead of the override-aware resolver, so a build inside an intercepted VM trusts the
same CA a user's build gets; a plain host discovers nothing and the bundle is empty. Only the discovered runtime paths
are read — configured `build-ca-certificates` files stay unit-tested through `buildFromPlan` — and `TestMain` still
clears discovery for every unit test.

## Seam overrides and suite idempotence

A test that overrides a package-level seam var — the fail-fast seams above, the SDK `realMsbClient` vars, or behavior
seams such as `agentLatestVersion`, `probeHostPort`, `watchReconnectPolicy`, `spinnerInterval` — must restore it with
`t.Cleanup`/`defer`. A leaked override survives into later tests in the same binary, and under `-count>1` (or any run
that repeats a package) into the next iteration. The suite must be idempotent: `go test -count=2 ./...` must agree with
`-count=1`.

### Environment variables a dependency memoizes

`t.Setenv` isolates the *environment*, but not a dependency that caches the value at first use. `config.Dir()`
(`docker/cli/cli/config`) memoizes `DOCKER_CONFIG` — and, through `getHomeDir`, `$HOME` — in a package-level
`sync.Once`, so a `t.Setenv("DOCKER_CONFIG", …)` only takes effect if that test makes the process's first
`config.Dir()` call; otherwise `config.Dir()` keeps returning the earlier value.
`TestNewBuildKitSessionProvidesRegistryAuth` set `DOCKER_CONFIG` with `t.Setenv` and *did* make that first call, so
`config.Dir()` stayed pinned to its `t.TempDir()`, which `t.TempDir` then removed, for every later test in the binary.
Under `-tags integration` the image integration tests share that binary, so `newBuildKitSession` read a deleted config
file and the daemon resolved every registry cache ref anonymously — masking the whole session registry-auth path
behind a misleading `failed to fetch anonymous token`. Isolate such a dependency with its own setter —
`config.SetDir`, captured and restored in `t.Cleanup`, as `docker/registryauth_test.go` already does — never with
`t.Setenv`. The ambient gate below cannot see this: it sanctions `t.Setenv` precisely because `testing` owns that
surface.

### Injected clients vs. the remaining seams

Per `specs/architecture/client-injection.md`, the Docker client and the path resolver are explicit
parameters below each entry point, and `image` no longer imports `"testing"`:
its agent-release resolution is injected through `BuildOptions.ResolveVersion`,
and image's own tests override the unexported `defaultAgentVersionResolver`
default (via `withMockAgentVersion*`), never an exported hook. The
`docker.InstallFailFastGet` and `configpaths.InstallFailFastConfigPaths`
installers stay required: `docker.Get`/`configpaths.Get` are still the boundary
factories and still fail fast under tests, and the process-root residue named in
`specs/architecture/client-injection.md` reads them.

The former exported behavior hooks (`vm.SetProjectVMLock`,
`vm.SetDaemonHealthFunc`, `prepare.SetAgentLatestVersion`,
`prepare.SetRuntimeHomeMigrationOffer`) are gone (#518). Their behavior is one
`options.Seams` value carried on `options.RunOptions` (the vm stages receive it
through `ProjectVMCreation.Seams` and the `SetUpSandbox` seams parameter); its
zero value is production, and each consumer falls back to its package var when a
field is nil. `cmd` threads the struct through its boundary `runSeams` var, so
no test outside a package mutates that package's state to stub these behaviors.
The package vars those seams default to (`daemonHealthFunc`,
`acquireProjectVMLock`, `agentLatestVersion`, `offerRuntimeHomeMigration`,
`buildVersionResolver`) stay unexported, and an in-package test that overrides
one must still restore it with `t.Cleanup`/`defer`.

The incident: `TestResolveBuildVersionPromptNamesThisProjectsVersion` replaced `agentLatestVersion` without restoring
it, so the coverage tests asserting the real default closure passed at `-count=1` (alphabetical file order runs them
first) but failed 19/20 at `-count=20`.

## Absolute write roots

Every state and config write funnel validates the **concrete path a helper returned** is an absolute root
before it writes, so a root that failed to resolve cannot make the write land relative to the process working
directory. Without the guard, a path helper returning the zero value makes `filepath.Join("", …)` resolve under
the CWD — which during a mutation sweep is the package source directory — leaving `state.yaml`, `config.yaml`,
and lock files next to the code. gomutants does not undo filesystem side effects, so the residue persists.

The guard reads the returned value at the **consumer**, never inside the helper: a guard inside `stateRoot` is
bypassed by the `RETURN_ZERO` mutant that zeroes it. Guarded funnels: `state.writeState`; the home, project-VM,
and root locks and the claim/client-lease dirs (`state.requireAbsoluteStatePath`); the VM creation lock that
`EnsureProjectVM` reaches through `state.AcquireProjectVMLock` (the raw `hostlock.AcquireExclusive` is itself
unguarded); and `resourceproposal.requireWritableConfigDir` for the config write. The project config base is the
one intentional relative root, validated as exactly that so the legitimate relative project layer still writes.

This is also a production-behaviour change: with `$HOME` unset and the relevant XDG variable unset or relative,
`configpaths.xdgBaseDir` degrades to a relative path. Writes targeting that unresolved root now fail at the write
funnel instead of landing relative to the CWD. An absolute XDG value still supplies a valid root.

## Audit status (2026-11-06)

A full sweep of `internal/**` and `cmd/**` found the seam model holding: no production path outside the documented
`configpaths` exceptions (`mounts` `~/` sources, `docker`'s `~/.docker`) reads or writes host config/home state, and no
seam family is reached without its injectable factory. The remaining ambient paths are read-only or transient:

- `ports.FirstFreeHostPortExcluding` probes a real loopback port through the `ports`-package `probeHostPort` var seam (added so tests inject a
  deterministic probe); production still binds/frees a transient socket. Read-only.
- `notify`'s backend runs the notifier through the `execCommand` var seam, whose `TestMain` now installs an
  `InstallFailFast` panic by default (tests opt in by overriding it); the temp WAV still goes to the real `os.TempDir`.
- `os.Getuid`/`Getgid` (image build args), `os.Getwd` (workspace source), `time.Now` (names/polling/spinner), and
  `viperconfig`'s env reads are read-only or the input itself, not leaks.
- The real `git` binary: tests that generate git artifacts — `internal/git`, `testutil.RunGit`, the bare-checkout CLI
  tests, and the prepare outside-worktree flows — live behind the `integration` build tag in `<unit>_integration_test.go`,
  so the default `go test ./...` executes no external command. `testutil.RunGit` also runs git with the developer's
  global and system config neutralized (`GIT_CONFIG_GLOBAL=/dev/null`, `GIT_CONFIG_NOSYSTEM=1`, no askpass programs) and
  with git's per-invocation config channels cleared (`GIT_CONFIG_PARAMETERS` and the
  `GIT_CONFIG_COUNT`/`GIT_CONFIG_KEY_n`/`GIT_CONFIG_VALUE_n` triplet, which stay active even with the files disabled), so
  a fixture commit can never reach commit signing or pop an askpass GUI (ksshaskpass). `TestUntaggedTestsExecuteNoAmbientTool`
  (`real_command_contract_test.go`) enforces the split in the default suite: it walks every `_test.go` the default build
  compiles and every non-test `.go` file under `test/` (where the shared untagged driver keeps test code in non-test
  files), and fails if one calls `testutil.RunGit`/`ConfigureRepo` — through a qualified or a same-package unqualified
  call — or execs an ambient tool (`git`, `ssh`, `gpg`, `gh`,
  `docker`, `msb`) named by an interpreted or raw string literal — a shell interpreter is allowed. A use the statement
  sanctions with, or has immediately above it, a reason-bearing `//testenv:allow <reason>` marker is not reported — the
  same in-place escape the ambient gate reads, which the `test/msb/driver` helpers the smoke suite shares use for the real
  `docker` they drive by design (the calls live in the non-test `launcher.go`/`images.go`). A test that asserts on a
  git-generated artifact still pins the setting it depends on in its own fixture — a linked worktree's recorded gitdir is
  absolute only while `worktree.useRelativePaths` is false, and CI on a plain clone never exercises a developer's global
  setting (`TestResolveIdentityOutsideWorktreeReportsSharedGitDir`). Because those tests are `integration`-tagged they are
  outside the default coverage profile, so the test-support file `testgit.go` is excluded from the Codecov gate
  (`.codecov.yml`); its pure `GitIsolationEnvironment` is unit-tested in `testgit_test.go`.

A 2026-11-06 re-sweep of `internal/**` and `cmd/**` confirmed the model and closed the ambient-OS half with the
gate above. Every sanctioned use now carries a `//testenv:allow <reason>` marker. Three residuals remain:

- **Indirect host reads.** The gate catches a test's *direct* host-probe call, but a production function with no
  seam can still reach the host through a test's call path, which a scan of test sources cannot see.
  `sandbox.BootMaxMemoryMiB` (`sysinfo.TotalMemoryGiB` → `/proc/meminfo`) bounds the memory-raise offer, so
  `session`'s offer tests failed on any host with ≤ 8 GiB RAM (the boot maximum came out below the tests' fixed
  8192 MiB metric limit, `SuggestRaise` clamped to it, and the "already the host maximum" branch suppressed the
  prompt). The reads are now injected through the `bootMaxMemoryMiB`/`hostAvailableMemoryMiB` var seams, pinned in
  the package's `TestMain` like `waitQuiescentPollInterval`. When a production read of a host figure becomes
  reachable from a test, route it through a seam the same way rather than asserting against the runner's hardware.
  The gate's `hostProbeCalls` list should grow with each such production read, so a direct call from a test cannot
  reintroduce the dependency unnoticed.
- **Git identity from the ambient CWD — resolved by the envelope.** Untagged `cmd/**` and `prepare`/`session` tests
  call `git.MustCheckoutSlug`/`MustRepoSlug`/`ResolveIdentity` on the ambient CWD. The envelope runs from a copy
  outside any git checkout, and `ResolveIdentity` falls back to a path-derived non-repo identity rather than erroring,
  so the suite stays green and no default-suite test depends on the module's real checkout. No seam and no gate: the
  read is total, and the sites that read a slug after `t.Chdir` into their own fixture repo are already deterministic.
- **Wall-clock waits.** Enforced by the ambient gate's `time.Sleep` category: an event-wait blocks on the seam's
  signal, and only a genuine dwell (a poll cadence, a negative assertion, the spinner's frame cadence) keeps a sleep
  under a reason-bearing `//testenv:allow` marker. The notify watch, opener late-request, and session reaper/attach
  sleeps now synchronize on a signal; `watchReconnectPolicy` moved behind the `watchClock` seam, so the notify backoff
  no longer sleeps.

The gate also moved the `ports` exclusion tests off the hardcoded `5999` onto a bound-`:0` port, so they no longer
collide with whatever the host already holds.

`agent` and `filewalk` install every fail-fast family except `notify` (which imports both, so it cannot be installed
from them). Keep any future host-path need in them injected, never global.

## Why (the incident this encodes)

`TestConfigAgentPrintsMergedAndHostFiles` built the host opencode dir from `os.Getenv("HOME")` and wrote
`{"model":"host"}` into the developer's real `~/.config/opencode/opencode.jsonc`. The next launcher start read that file
as the agent's merged config, found it different from the host snippet merge, and raised the daemon-restart
"agent config changed" prompt (see `specs/vm/reconfig-decision.md`). `go test` must not leave the host in a state a later run
reacts to. The tree-wide fail-fast defaults and the `$HOME` redirect close this class.

A later incident closed the sibling class: `TestProjectDirsAndFiles`/`TestProjectConfigDirAbs` read the real resolver
against the suite's ambient CWD, so once the bare-checkout resolver made the checkout layout an input, they failed when
run from a bare checkout's worktree (`/workspace/.agents-sandbox` instead of the relative base) — and CI, on a non-bare
clone, never saw it. The `WithRealConfigPaths` CWD pin above closes it.
