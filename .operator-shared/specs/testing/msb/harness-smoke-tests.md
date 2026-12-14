---
description: 'Contract for the `msb`-tagged harness smoke tests that start every registered harness to its TUI in a real microsandbox VM (readiness by alternate-screen marker, a startup-line marker, or a settled wait; optional seeded home files, via the isolated home or the launcher config''s `home:` manifest), the per-harness isolated home tree with a shared microsandbox image cache, the parallel subtests sized to the host''s free memory and the bounded image prebuild, the smaller per-VM memory cap, the reusable-root escape hatch, and the isolation that keeps them off the developer''s existing agents-sandbox state.'
read_if: 'Adding or changing the harness smoke tests, the `msb` build tag, the `test-msb*` targets, `AGENTS_SANDBOX_MSB_*` or `AGENTS_SANDBOX_SMOKE_ROOT`, the reused root''s home-volume sweep or `AGENTS_SANDBOX_MSB_DISK_BUDGET` cache reset, the harness quit-press table, the readiness signals, ceilings or timeout factor, the pty session (`Session.Write`/`TapUntilMarker`/`QuitUntilMarker`), the per-harness home split or how the harnesses'' concurrency is bounded, the test image marker (`org.agents-sandbox.testing`) or the suite project-config approval, or when a harness''s TUI startup or quit behavior changes.'
---

# Harness smoke tests

## Problem

Harness support can break without any test noticing. `opencode2` did: its `DaemonProvider.DaemonHealthCmd`
sent no credentials, v2's `serve` answers every `/api/*` route with `401` when unauthenticated, and
`detached.EnsureDaemon` (`internal/sandbox/detached/daemon.go`) polled to its `daemonReadyTimeout` (60s) before failing. The
daemon was healthy; the launcher could not see it, and the user got "… did not become ready within 60s"
instead of a TUI. See `specs/agents/opencode2.md` for the fix.

No existing test could catch it:

- Every `detached.EnsureDaemon` test stubs the health seam (`daemonHealthFunc` plus fake `DaemonProvider`s), so they only
  assert the profile matches the fake the test installed — never the shipped harness binary.
- The `integration` tests build real images and run `docker run … --version` probes
  (`internal/sandbox/image/render_integration_test.go`); they never start a daemon or attach a client.
- Nothing drives the launcher end to end.

The same gap means a newly registered harness has no test that it starts at all.

## Contract

### Suite and targets

**Tag and location.** The suite lives in package `test/msb/startup/` behind the build tag `msb` (a tag names the
runtime it requires, as `integration` names a real docker daemon). The targets select the suite and the cache only:
`make test-msb-startup` runs the startup package, `make test-msb-sdk` the `msb`-tagged real-client tests in
`internal/sandbox/msb/` (`realstack_msb_test.go`), `make test-msb` both (serialized with `go test -p 1`), and the
`-cold` variants on a fresh home. None is part of `make check`, `make test`, or the default CI. The suite runs on a
KVM host, or in the development VM when `nested-virt` is enabled; the runner-image prebuild trusts the sandbox
interception CA automatically, so no base-image patch is needed. The host-vs-sandbox tuning is owned by the
environment, not by a target: `AGENTS_SANDBOX_MSB_PARALLEL`, `..._VM_CPUS`, `..._TIMEOUT_FACTOR`,
`..._DOCKER_READY_TIMEOUT`, and `..._DAEMON_READY_TIMEOUT` come from the dev VM's `.agents-sandbox/env` and are
exported by the hosted workflow, while a host run leaves them unset and keeps the memory-derived limit. The
launcher reads the project config, which in the bare layout is the bare root's `.agents-sandbox/env` (a symlink to the
`config` worktree's copy, not a worktree-local file), and bakes it into a VM at creation: put the values there first,
then recreate a dev VM created before them, ending any other attached client first (the launcher then prompts and its
default keeps the current VM). Recreating one while the file lacks the values still boots with host defaults.
Every target runs under `scripts/with-run-lock.sh`, the shared per-checkout run lock (see
[run-lock](../run-lock.md)). `make compile-all` compiles it (`-tags 'integration msb microsandbox_ffi_path'`, the same tag set as `lint`) so a tagged-only compile regression is caught on every PR.

**Scope of the assertion.** For every name in `agent.Names()`, the suite starts the harness the way a user does
(`agents-sandbox run --agent <name> --yes` under a pseudo-terminal, `github.com/creack/pty`) and asserts:

1. the attach client reached its full-screen TUI, within a timeout; a first-run/login screen counts. A harness
   whose UI takes over the alternate screen (`ESC [ ? 1049 h`) announces this while the process is still alive; one
   that keeps the terminal's normal buffer emits no such marker and declares a startup-line `ReadyMarker` instead
   (see Readiness);
2. the process then exited `0` after the harness's quit presses were written to the terminal; escalation
   (`SIGTERM`/`SIGKILL`) is cleanup only and fails the subtest if reached;
3. the output never contains the detached-service readiness-timeout marker (`did not become ready`).

**`--yes` skips the launcher's first-run menu when the learn gate is on.** With the experimental learn gate off — the
smoke suite's default, since the driver never sets `experimental.learn-mode` — `run` offers no first-run menu at all
and `--yes` is not what clears it. With the gate on, `run` on a checkout with no managed config layer offers the
first-run setup menu (`internal/firstrun`) before the session. Under the suite's pty that menu is interactive and
blocks, so the harness never starts. `--yes` makes the launcher non-interactive (`termio`'s `IsInteractive` is false
under `assumeYes`), so `firstrun.Prompt` warns and skips the menu; the run proceeds as a plain attach with no
learning session. The warning line is harmless and unreserved. The menu itself is exercised by the
`cmd/agents-sandbox` first-run tests; the smoke suite only needs it out of the way.

**`--no-rebuild` keeps the runs off the release-resolution endpoints.** Both the harness `run` and the docker-storage
`shell` pass `--no-rebuild`. The suite prebuilt every image, so the flag cannot change what is built; what it removes is
the agent upgrade check. That check runs against the run's isolated root state (`XDG_STATE_HOME` is per run), so its
once-a-day window is always expired and every harness would otherwise re-resolve its agent's newest release. For the five
GitHub-backed agents (`opencode`, `codex`, `goose`, `hermes`, `oh-my-pi`) those lookups share the anonymous
60-requests/hour `api.github.com` budget, which the suite has to stay under. The prebuild's `build` still resolves an
unpinned version, so the suite pays that budget once per GitHub-backed agent there — authenticated when the environment
carries a GitHub token (see Isolation).

### What is asserted

**The isolated launcher config turns host-config provisioning on.** `provision-host-config` is opt-in since the
first-run change (default off), so a `Seeds.HomeFiles` seed — written under the isolated HOME for the agent's
`ProvisionRules` to copy — would never reach the VM, and the harness would stop at its own first-run setup. So every
subtest writes a launcher config into the run's isolated `XDG_CONFIG_HOME` with `provision-host-config: true`,
alongside any `home:` manifest seed. What provisioning copies from is that isolated, seed-only home, so nothing of the
developer's config is provisioned.

It proves "the harness reached its TUI", not "the client session is functional": a healthy daemon whose client
renders a connection-error screen still passes. Daemon health itself is covered because the launcher blocks in
`detached.EnsureDaemon` before any TUI, so a broken daemon fails the TUI-wait or assertion 3.

**The docker-storage sibling.** The suite also runs the docker-storage smoke — the launcher's `shell` in a
docker-enabled VM, asserting the in-VM dockerd uses fuse-overlayfs and can layered-build and run an image (#489) —
as a **sibling subtest** of `TestHarnessSmoke` (`runDockerStorageDriverSmoke`), not a second top-level test. It is
not a harness, so it cannot be a table entry (the table's key set must equal `agent.Names()`); as a sibling it shares
the suite's root, microsandbox home, prebuild, and cleanup, and overlaps the harnesses through the same slot pool.
Its docker-enabled image is built in the serial prebuild phase, so its subtest pays only its VM start. The shell
prints no startup marker, so its readiness is the first command echoed back, retried until it lands.

### Readiness and interaction

**Readiness.** The alternate screen is the strong signal: it means the harness's own UI has taken over the terminal.
Every other harness declares a startup-line marker.

**A ready marker.** A normal-buffer harness whose CLI prints a stable startup line declares it in `ReadyMarker`, and
its subtest ends the readiness wait as soon as that line appears. The match ignores escape sequences and whitespace, so
a diff-painting TUI (claude-code's Ink) still matches when it interleaves escapes or renders spaces as cursor moves
(`Welcome to Claude Code` arrives space-less). All three normal-buffer harnesses use one: `hermes` prints
`Hermes Agent v<version> (<date>)` (`show_banner`) before it accepts input, so the spec waits for `Hermes Agent v`;
`claude-code`'s startup splash prints its product name; and `oh-my-pi` prints `No default model selected` above its
editor's prompt bar when it starts with no model configured (the seeded config selects none, and the child's restricted
environment carries no API-key variables). The markers are version-independent; the versions themselves are not pinned.

**A wall-clock settle (fallback).** A normal-buffer harness whose CLI prints nothing stable falls back to waiting out
the launcher; no harness currently needs it, but it stays for one that does. Two measurements shape that wait.

- **quiet output does not mean the harness has rendered.** The launcher loads an image and starts a VM before the
  harness runs, printing nothing for seconds at a time while it does, so a quiescence-based fallback fires on
  launcher output before the harness has drawn anything.
- **input written to the pty before the attach client starts is buffered, not discarded.** msb's attach client puts
  the host terminal in raw mode with `TCSANOW` and flushes input (`TCIFLUSH`) only when it restores the terminal. That
  window is not what makes a quit unreliable, though: the presses that get ignored are made seconds *after* the attach
  is live and the harness is already painting, so the loss is on the harness's side — see "Press until it goes" below.

Once the image prebuild has run, the harness's UI comes up about 14s after launch, so the settled fallback is 25s. A
harness whose startup is much slower raises the ceiling with `Spec.ReadyTimeout()`: `hermes` carries a whole Python/Node tool
store and `oh-my-pi` a Bun runtime that extracts its native modules on first start, so both specs set
`heavyweightReadyTimeout` (120s). The override bounds either wait (marker or settle), not a sleep — a banner or
status-line marker ends the wait as soon as the CLI is up. An alternate-screen harness is bounded by the TUI
marker wait (180s) instead.

`AGENTS_SANDBOX_MSB_TIMEOUT_FACTOR` (a positive float, unset = 1) multiplies every readiness ceiling
(`settledReadyTimeout`, `heavyweightReadyTimeout`, `driver.TuiReadyTimeout`) and `driver.QuitTimeout`, so an
in-sandbox run can give a nested guest's slower start and teardown a proportionally larger budget. It does
not scale the quit press/retry cadence: those are tuned to qwen-code's sub-1.2s "press again" chaining window and
a longer interval would stop the exit chaining. At the default 1 a host run is byte-for-byte unchanged.

The ceilings are the only margin against CPU starvation, and that can come from outside the guest: a nested KVM
guest shares the host's cores, so a busy host — or any concurrent guest `run`/`shell` that is not vCPU-capped
(`--cpus`) — can make a harness miss its ceiling even when the suite runs alone. The dev VM's env sets
`AGENTS_SANDBOX_MSB_TIMEOUT_FACTOR=3` for this margin and `AGENTS_SANDBOX_MSB_VM_CPUS=1` to stop each suite VM
claiming every guest vCPU. kimi-code
carries the tightest ceiling (no `ReadyTimeoutOverride`, so `settledReadyTimeout` × factor), so it is the first
harness to miss when the box is loaded.

**A stalled shell must fail, not hang.** `Session.Write` (`test/msb/driver/pty.go`) writes to the pty master with
no write deadline, so a stalled pty slave blocks the write forever; `TapUntilMarker`'s budget and `HasExited`
checks cannot run while a write is in flight, and `TestHarnessSmoke` hangs until `go test -timeout` instead of
failing with the step named (observed at `MSB_GUEST_PARALLEL=4`; see #837).

### Harness table and seeds

**Harness table completeness.** A single table maps harness name to the key the smoke test taps, an optional network
override, a `KeepsNormalBuffer` flag, an optional readiness marker, an optional readiness-timeout ceiling, and optional
seeded home files. Fast untagged unit tests assert the table's key set equals `agent.Names()` and that every entry names
a key, so a newly registered harness fails `make test` until it is added — a harness cannot be added without smoke
coverage.

| harness | key | how it ends |
| --- | --- | --- |
| `opencode` | `0x04` (Ctrl-D) | its documented `app_exit`; it leaves once a tap lands after the TUI has finished coming up |
| `opencode2` | `0x04` (Ctrl-D) | its documented `app.exit`; seeded (below) past the release-highlights dialog, which binds no exit key and otherwise swallows the taps |
| `pi` | `0x04` (Ctrl-D) | documented `app.exit`; leaves on the first tap |
| `oh-my-pi` | `0x04` (Ctrl-D) | documented `app.exit`, inherited from pi, which it forks; readied on its no-model startup warning |
| `claude-code` | `0x03` (Ctrl-C) | seeded past its first-run onboarding (below), it lands on its prompt; repeated presses leave it — its screen announces "Press Ctrl-C again to exit", and three is what a user found; readied on its startup-splash marker |
| `codex` | `0x03` (Ctrl-C) | quits on Ctrl-C; its TUI uses the alternate screen, so readiness is the alternate-screen marker |
| `hermes` | `0x04` (Ctrl-D) | its classic CLI's REPL exits on Ctrl-D; readied on its banner marker and seeded (below) so it starts the REPL instead of its first-run setup guard |
| `kimi-code` | `0x04` (Ctrl-D) | its TUI renders in the normal buffer; seeded past its workspace-trust dialog it lands at the prompt, and Ctrl-D exits on a second press, which the repeated tap covers; readied on its welcome banner |
| `grok-build` | `0x03` (Ctrl-C) | quits on Ctrl-C; with no credential it comes up on its device-code sign-in screen, which is its alternate-screen TUI |
| `qwen-code` | `0x03` (Ctrl-C) | with no provider it starts at its auth dialog on the alternate screen; it ignores the first Ctrl-C and exits on the second, which the paired presses cover |
| `goose` | `0x04` (Ctrl-D) | its session REPL keeps the normal buffer; a seeded launcher config snippet names a local Ollama provider and records the telemetry choice, so it skips its configure flow and consent prompt; readied on the goose drawn in its greeting |
| `mistral-vibe` | `0x03` (Ctrl-C) | its Rust TUI draws on the alternate screen and leaves on Ctrl-C, also from the folder-trust dialog it can show before a session; needs no seed and no egress |

Five harnesses keep the terminal's normal buffer (`KeepsNormalBuffer`) and are all readied by a marker:
`claude-code`, `hermes`, `oh-my-pi`, `kimi-code`, and `goose`. The alternate-screen harnesses are `opencode`,
`opencode2`, `pi`, `codex`, `qwen-code`, `grok-build`, and `mistral-vibe`.

**Seeded home files.** A harness whose host-side state decides whether its CLI starts headful declares `Seeds.HomeFiles`,
a map of home-relative path to content written under the harness's isolated HOME
(`<root>/runs/<name>/home`) before the run; the launcher copies it into the VM through the agent's `ProvisionRules`,
which the isolated launcher config's `provision-host-config: true` enables (see above), the way it copies a real
`~/.hermes/config.yaml`. `hermes` needs it: with no provider its
classic CLI stops at a first-run setup guard that always exits `1` (`_first_run_setup_guard`), so no quit key could
leave it `0`. The seed makes a dummy, loopback provider count as configured (and settles the shared-metrics offer) so
hermes reaches its REPL, where Ctrl-D exits `0`. The seed is a config, not a credential: the endpoint is a closed
loopback port and no request leaves the VM before a message is submitted. `oh-my-pi` likewise seeds
`.omp/agent/config.yml` (`startup.setupWizard: false`) so its first-run setup wizard — a fullscreen overlay that would
otherwise come up before the editor — is skipped.

**Manifest-seeded home files.** A harness whose first-run state lives outside the paths its `ProvisionRules` copy
declares `Seeds.HomeManifest` instead: a map of VM-home-relative target to content, written under the run's seed dir and
declared in the isolated launcher config's `home:` manifest with an absolute source, so the launcher provisions it into
the VM home independently of `ProvisionRules`. `claude-code` needs it: its first-run state is `~/.claude.json`, beside
the `~/.claude/settings.json` the agent's rules copy. Current releases stop there at onboarding — a theme picker and a
workspace-trust dialog — whose only quit key aborts the launch with exit 1, so no quit key could leave the subtest 0.
The seed sets `hasCompletedOnboarding` and pre-trusts the guest working directory (the project dir is not a repository,
so it binds at `/workspace`), so claude-code reaches its prompt, where repeated Ctrl-C exits 0. `opencode2` seeds its CLI
settings (`.config/opencode/cli.json`, `"highlights": false`) through the manifest too, so both the smoke test and a
journey get them: a fresh home makes the first start after an update open the release-highlights dialog, whose modal
keymap binds only Enter and the scrolling keys, so it swallows Ctrl-D and the prompt the journey types.

### Quit behaviour and teardown signals

**Tap until it goes, then assert the exit.** `driver.Quit` taps the harness's key in pairs until the process exits, for at most
`driver.QuitTimeout` (15s), then asserts exit code 0. The two presses of a pair are one `driver.QuitPressInterval` (400ms) apart, so a
repeated-key exit chains; every pair is followed by a 2s retry interval before the next pair, so a harness that has
caught the quit can finish tearing down before another press is written. The loop also stops tapping once either teardown
signal appears and only waits for the exit. `driver.QuitUntilMarker`, the quit of a learn run, taps
with the same cadence, stops for good once it saw a signal since its start, and waits for the launcher's exit prompt: a
Ctrl-C written after the terminal was restored is a SIGINT to the launcher, which holds back only the first before its
prompt (`specs/onboarding/learn-mode/findings-and-apply.md`). The signals are:

- **the alternate screen came back** (`driver.TuiLeft`): the alternate-screen-leave sequence (`ESC [ ? 1049 l`) is the
  harness's own, guest-side teardown signal, emitted as it restores its terminal. It is the only signal visible before
  the guest process exits — which is when `qwen-code`'s slow "Agent powering down. Goodbye!" teardown gets tapped past:
  the next 400ms tap reaches the terminal the harness has already restored to cooked mode, becomes SIGINT, and kills it
  mid-teardown. The guest then reports `-1`, which `os.Exit(-1)` turns into the launcher's `255`. The check starts from
  the second press, so a leave left by the readiness wait cannot end the loop before the first tap.
- **the test pty is back in cooked mode** (`driver.Session.inRawMode`, read through the master, which shares the slave's
  termios): the launcher's msb attach holds the pty raw for the session and restores it on the way out. This covers a
  normal-buffer harness (`claude-code`) that emits no alternate-screen sequence, where a tap after the restore is the
  SIGINT the cooked terminal makes of it and kills the launcher mid-teardown, reporting its clean exit as `-1`. It
  cannot stand in for the guest-side signal, though: the attach owns the host pty and restores it only after the guest
  process has already exited, so it never observes the guest's earlier restore.

**A stalled pty write fails, it does not hang.** A harness that has stopped reading its pty fills the kernel's
terminal buffer, where a bare write to the pty master blocks forever and outlasts every caller's deadline — the tap
loop's budget and `HasExited` check both become unreachable. `driver.Session.Write` polls the master for room and
bounds the wait by `ptyWriteTimeout` (5s), so a stalled slave returns a timeout error instead; the readiness and quit
loops then fail with the harness/step named (the marker or quit key they were driving) rather than wedging the suite
until `go test -timeout`. The master is a blocking descriptor on which `os.File.SetWriteDeadline` is a no-op, which is
why the bound is a poll, not a deadline.

The cadence serves two constraints that pull against each other. The arm and fire
presses must stay within the window the harness's "press again" prompt allows, and `qwen-code`'s was measured at under
1.2s (a 0.8s gap still chained; a 1.2s gap did not). But a teardown can outlast one press interval, and a press written
while it runs is delivered into the terminal the harness has already restored to cooked mode, where it becomes SIGINT.
Pairing the presses satisfies both: an arm and a fire land 400ms apart, while the 2s between pairs — and the teardown
signals above — keep a further press out of the teardown. The older exponential backoff (growing the interval up to 3s)
was rejected because its longer gaps break the chaining window.
A fixed sequence is wrong for two measured reasons. A TUI paints its screen seconds before it accepts input, so taps made in that window are ignored: on a KVM host
`opencode2` leaves on a tap ~3s after the alternate-screen marker and ignores the same key at ~0ms and ~350ms, and
`opencode` ignores a tap at ~3s while its screen still shows the launcher's own output. Whether those early bytes sit
buffered in the guest and are consumed once the harness reads, or are delivered and ignored while it initialises, is not
pinned down; what is measured is that tapping on is what carries the timing, and that a fixed readiness wait does not.
A harness can also need the key more than once — `claude-code` leaves on a repeated Ctrl-C. An early probe concluded from
two presses that no key the suite could send left it and made it an exception that asserted only that its screen painted;
manual testing showed three presses leave it, so the exception is gone and every harness asserts an exit.

### Isolation and environment

**Isolation (hard requirement).** The child never reads or writes the developer's existing agents-sandbox
configuration or state. Each run creates one temp root, shared by all subtests, and:

- The suite root — fresh or reused — is outside any Git repository. The per-project directories below it need distinct
  path-derived identities; a root inside a checkout would make sibling projects share one runner-image tag and VM.
  `driver.ResolveSuiteRoot` rejects a root inside a regular or bare repository before creating a reused root or building
  images. The `projects/` directory must be a real non-Git directory, and each project entry a real directory that is
  either outside any repository or the root of its own checkout with a real `.git` directory (the worktree journey's
  project). The driver rejects symlinks, gitfiles, bare repositories, and enclosing repositories before build or
  image-tag cleanup can follow them into host state.
- the root is created under a **short base** — `smokeRootBaseDefault` (`/tmp`) or the `AGENTS_SANDBOX_MSB_ROOT_BASE`
  override — not the host's `TMPDIR`: microsandbox
  derives its sandbox control-socket path from the private home under `XDG_DATA_HOME` (`<root>/data/agents-sandbox/msb`)
  and rejects a derived path that does not fit a Unix socket's `sun_path` (104 bytes on macOS, the tighter
  target), so a long `TMPDIR` — macOS's default is ~49 bytes — would fail every harness before its TUI with
  "sandbox runtime socket path is too long"; a created root (fresh or reused) is validated against the budget and
  rejected when it does not fit, and a fast unit test pins the default and the budget (`msb` appends a fixed 50-byte
  suffix and rejects a home above 55 bytes on Linux, microsandbox v0.7.8). The override exists because `/tmp` is a
  RAM-backed tmpfs where systemd mounts it as one, which the 10+ GiB image cache would exhaust or spend the RAM; the
  Makefile points it at the disk-backed `$(MSB_REUSE_ROOT)`;
- launcher starts are **spaced** by `driver.LaunchSpacing` (`driver.MustLaunch`; the startup and journeys
  suites turn it on with `driver.SpaceLaunches`). VMs that start at the same moment contend for the runtime's database, and a start whose
  transactions lose all eight attempts fails with `database is locked` (#979). It is a workaround for the runtime's
  deferred transactions (superradcompany/microsandbox#2212, fix in #2213 there) and makes the contention rarer, since
  the work before a VM starts varies. Drop it once a runtime with that fix is pinned;
- the per-harness subtests run **in parallel**, admitted by a memory-gated slot pool (`driver.SlotPool`) whose limit
  is `driver.HarnessConcurrencyFor`: as many `driver.SmokeWorkingSetMiB` (1.5 GiB) VMs as fit after a fixed 2 GiB host
  reserve — the host OS, docker, and the concurrently running `internal/sandbox/msb` test binary — never fewer than
  one. The limit is how many harnesses would be *useful*; it is an upper bound, not a safety limit. Each subtest (and
  each journey cell, via `runHarnessCell`) calls `(*driver.SlotPool).Acquire`, which re-reads the host's memory
  (`sysinfo.AvailableMemoryMiB`, falling back to `TotalMemoryGiB`) and grants only while
  `available − HarnessHostReserveMiB ≥ SmokeWorkingSetMiB × (granted+1)`, reserving a working set for every held slot as well
  as the candidate: the sample already counts each running VM's current use, but a held VM may still grow toward its
  working set, so the full set stays reserved for it and a host whose VMs sit well below their peak admits one fewer than
  current use alone would allow — the safe direction. A host whose memory tightens mid-run (another process, a VM that grew
  past its assumed working set) gets fewer concurrent harnesses instead of a VM started into an OOM, and on a quiet host
  the limit wins and the run is unchanged. A host with no available figure (macOS reports none) falls back to total memory
  and cannot see pressure there. A refusal is named (`driver.ErrMemoryGate`, with the
  observed and needed MiB). With nothing held and no recent release, an `Acquire` refuses immediately — no release could free memory for
  one VM. A release does not free memory at once, though: a smoke VM is created detached and outlives its launcher, and the runtime only
  stops it after its idle timeout, or later still while the session reaper sees a client keep the VM busy, so the sample right after a release still counts the released VM. The pool therefore keeps sampling
  for up to two `options.DefaultVMIdleTimeout` intervals (20 s) from the last release before refusing, so a teardown is not turned into an
  admission failure; past that window it refuses with the same error, so a genuinely too-small host fails fast instead of waiting. When
  harnesses are held, an `Acquire` that does not fit waits for a release, but while the reclaim window is open it also
  resamples memory on the reclaim poll interval — the slot may have been released while the freed VM's pages are still
  coming back, so recovering headroom grants without another release. It refuses with the same error once a 30-minute
  budget expires, so a downward revision waits rather than oversubscribing and a wedged harness cannot
  hang the pool. `AGENTS_SANDBOX_MSB_PARALLEL` overrides the limit (the dev VM's env pins it:
  2 on the repo's 8 GiB config default, 6 on a 16 GiB VM), so the memory sizing applies to a host run that leaves it
  unset. The pool bounds the VM count, not `-parallel`, so even a bare `go test -tags msb ./...` cannot
  start a VM per harness; each smoke run boots its VM at `--memory` `driver.SmokeMemorySpec()` (2 GiB) instead of the
  launcher's 4 GiB default, and — when `AGENTS_SANDBOX_MSB_VM_CPUS` is set (the dev VM's env sets it) — caps vCPUs
  with `--cpus`, because a project VM otherwise claims every host vCPU and parallel
  harnesses oversubscribe a nested guest. The working set, not the VM ceiling, sizes the count because a guest allocates only the
  pages it touches (virtio-mem); it tracks the heaviest harness (measured peaks under 0.5 GiB for pi, over 1 GiB for
  opencode2), so sizing on the lightest would oversubscribe the host. Each harness gets its own home base
  `<root>/runs/<name>` — created before the child starts by `driver.PrepareHome`, including its `TMPDIR`, which the launcher
  needs (a missing `TMPDIR` fails sandbox creation with `io error: no such file or directory`) — so overlapping runs
  never share a `HOME` or a seeded config, while `XDG_DATA_HOME` stays `<root>/data` so every harness shares one
  microsandbox home (the image cache);
- the child environment is built from an **allowlist**, dropping inherited `HOME`, `XDG_*`,
  `AGENTS_SANDBOX_*`, `OPENCODE_SANDBOX_*`, and `MSB_*`; the inherited variables kept include `PATH`, `TERM`, `LANG`,
  `LC_ALL`, `LC_CTYPE`, and the `HTTP_PROXY`/`HTTPS_PROXY`/`NO_PROXY` family. It sets
  `HOME=<root>/runs/<name>/home`, `XDG_CONFIG_HOME=<root>/runs/<name>/config`, `XDG_DATA_HOME=<root>/data`,
  `XDG_STATE_HOME=<root>/runs/<name>/state`, `XDG_CACHE_HOME=<root>/runs/<name>/cache`, and
  `TMPDIR=<root>/runs/<name>/tmp`; `TERM` defaults to `xterm-256color` when the
  inherited value is absent, empty, or `dumb`;
- the child deliberately keeps `DOCKER_HOST`, `DOCKER_CONTEXT`, and `DOCKER_CONFIG`: they carry the host
  docker endpoint the runner-image build needs and hold no agents-sandbox config or state, so keeping them
  does not weaken the isolation — and the docker preflight runs under the same isolated environment, before
  any image build, so it can never certify a daemon the child cannot reach. When the host exports no
  `DOCKER_CONFIG`, `driver.IsolatedEnv` defaults it to the host's `~/.docker`, since the reset `HOME` would
  otherwise hide the active context `docker.RealClient()` resolved in the parent;
- the launcher readiness-timeout overrides reach the child through the suite's **own namespace**, not the
  launcher's: `AGENTS_SANDBOX_MSB_DOCKER_READY_TIMEOUT` / `AGENTS_SANDBOX_MSB_DAEMON_READY_TIMEOUT` (set by the
  dev VM's env) are rewritten to `AGENTS_SANDBOX_DOCKER_READY_TIMEOUT` /
  `AGENTS_SANDBOX_DAEMON_READY_TIMEOUT` in the child env. A host that happens to export the launcher's variable
  still has it dropped by the allowlist, so only the suite's opt-in crosses;
- the **prebuild** env additionally carries the environment's GitHub API token when one is set (`driver.WithGitHubToken`,
  `GH_TOKEN` then `GITHUB_TOKEN`, matching the launcher's precedence). The prebuild's `build` resolves each unpinned
  agent's latest release, and the GitHub-backed agents' requests would otherwise share the anonymous
  60-requests/hour `api.github.com` limit. The launcher sends the token only to `api.github.com` — never into a VM,
  whose secrets come from config files — so keeping it host-side does not weaken the isolation. The harness runs and the
  docker-storage `shell` do not carry it: `--no-rebuild` leaves them nothing to resolve;
- the **prebuild** env also carries the suite's BuildKit cache overrides: the suite-namespaced
  `AGENTS_SANDBOX_MSB_IMAGE_CACHE_FROM` / `..._TO` are rewritten to the launcher's
  `AGENTS_SANDBOX_IMAGE_CACHE_FROM` / `..._TO` in the child, each spec keyed to the image's variant
  (`test/msb/driver/buildcache.go`: the agent name, `-docker` for the docker-enabled image) so every image restores and
  exports its own cache location rather than sharing one the last build would overwrite. Like the token, they cross only
  the prebuild child (the harness runs and the `shell` build nothing) and only through the suite's namespace, so a host
  that happens to export the launcher's variables keeps the isolation the allowlist provides. The hosted `msb` workflow
  sets them to its own GHCR ref, writing (`..._TO`) only on a run whose ref is `refs/heads/main`, so a dispatch on
  another ref cannot overwrite the cache the nightly reads; a local run leaves them unset, which crosses nothing. A
  registry cache needs the credential the isolated `HOME` hides, so the workflow exports `DOCKER_CONFIG` (another
  allowlist entry) before `docker login`, and a local run against a private cache must do the same;
- the child gets a sized terminal — the parent's window when the test process has a tty, else 40×120 — so a
  full-screen TUI does not render into a zero-column terminal;
- the working directory is a temp project dir, so project config and the derived slug are throwaway;
- the suite **sweeps the root's sandboxes at start and at teardown** (`driver.SweepSandboxes`:
  `sandbox list -q --include-tasks`, then `sandbox remove --force --yes` per name). The start sweep runs before the
  prebuild and the parallel subtests, so a reused root never carries a previous run's stopped-but-persisted VM into
  this run, where `EnsureProjectVM` would restart it (`started existing project VM`) and repay the whole start
  cost; the teardown sweep stops a failed harness leaking a VM that points at a home the suite is about to delete.
  Task sandboxes are listed with the rest through that one flag, because the default listing suppresses them and a
  prefill, copy, or edit task mounts the volumes it touches; the flag is what makes the sweep independent of how a
  task sandbox is labelled, so one generation's unlabelled `agents-sandbox-task-*` name is covered as well as a
  labelled one. The start sweep destroys task leftovers too (each with `sandbox remove --force --yes`, the force
  being what allows a task name), so a killed prefill cannot pin a volume across runs. Both sweeps are best-effort
  — a `list` or `remove` failure is logged, never fatal — because a sandbox mid create/cleanup can make `list`
  itself fail. The sweep also reports whether it listed every project and task sandbox and left neither, which
  the budget reset requires (see Reclaimed root);
- consequently no real `~/.config/agents-sandbox`, `~/.local/{share,state}/agents-sandbox`, or
  `~/.cache/agents-sandbox` path is read or written, and the child starts from deterministic defaults.

The isolated data home forces microsandbox to install its private runtime and build/load each harness's runner
image on first run; that cost is paid once per run, during the image prebuild rather than inside any harness's
TUI window. The prebuild builds each image in its own project dir, up to `prebuildConcurrency` (2) at a time,
because the stage is dominated by the multi-GB `docker save | msb ImageLoad` transfer, which contends on disk.
Each image build carries its own `prebuildImageTimeout` (30 minutes) under a cancel-only parent context, so an
image that outlives its budget fails alone — naming its agent and project — instead of spending a shared deadline
that kills every image after it.
Every image the suite builds carries `org.agents-sandbox.testing=true`. The prebuild and each
`driver.BuildProjectImage` write a one-line project Dockerfile that extends the managed base with that label,
record the project-config approval the created fixture needs (the build commands run without a terminal, so the
trust gate would otherwise refuse them), and remove the fixture after the build. Both the write and the removal go
through an `os.Root` on the project, so a `.agents-sandbox` or `Dockerfile` link cannot reach outside it. A
complete leftover fixture is accepted and reused; any other file at the path, a truncated one included, is refused
by the named path instead of truncated or overwritten, so the operator can delete that path and rerun. The harness
runs then reuse the image with `--no-rebuild`, seeing an empty project layer and paying no rebuild. The marker lets a host identify and
remove test residue with `docker images --filter label=org.agents-sandbox.testing=true` instead of a tag baseline;
the `integration` builds append the same label to their rendered Dockerfile, the `readback` suite passes the
same managed-base fixture to `image.Build`, and the docker-in-sandbox journey's guest Dockerfile carries the
marker too.
Once every build succeeded, the prebuild also **primes the runner-image cache**
(`image.RefreshRunnerImages` in the suite's microsandbox home, `driver.primeSuiteImageCache`): the launcher runs
that one-time post-crossing refresh before its first sandbox-creating command, and on a cold root it takes ~74s —
inside the first harness's startup window, which claude-code's scaled 75s readiness marker does not survive. Paying
it in the prebuild leaves the marker fresh, so no harness's readiness budget carries it. A build failure short-circuits
before the prime, since the cache would be primed against an incomplete image set.
The shared host docker daemon builds the runner images, as the existing `integration` tests already
do. The suite's own process installs the fail-fast seam mocks in `TestMain`; `TestMain` does nothing else, so
`compile-all`'s `-run=^$` stays a genuine no-op. The suite's phases run in an order that lets a host which
cannot run it skip before paying: the platform/`/dev/kvm` preflight first, then the shared root and binary
build behind a `sync.Once`, then the isolated-env docker preflight, then the suite's image prebuild
(every harness plus the docker-storage image) behind its own `sync.Once`, then the harnesses.

**Reuse escape hatch.** A set `AGENTS_SANDBOX_SMOKE_ROOT` points the suite at an existing directory it keeps
between runs (resolved to an absolute path, validated to fit the socket-path budget) instead of a fresh temp
root, so the microsandbox image cache under `<root>/data` survives and the per-run image transfer is paid once.
The caching `make test-msb` sets it to the standing `$(MSB_REUSE_ROOT)/smoke` root, so the image cache and the
docker layers survive and each agent's runner image is rebuilt in place under one tag; `make test-msb-cold` leaves
it unset and so takes a fresh root. `MSB_REUSE_ROOT` defaults to `/opt/asb-reuse`, not `/tmp`: the cache is 10+ GiB
and `/tmp` is a RAM-backed tmpfs on hosts where systemd mounts it as one (`/var/tmp` is too on many), which either
exhausts at the largest runner image or spends the RAM — while `/opt` is disk-backed and still short enough for the
socket budget. The `msb-reuse-root` target creates it as the current user where the parent allows it and otherwise
prints the `sudo install -d` command. The root may not sit under a
group- or other-writable ancestor: microsandbox refuses such a storage root as vulnerable to path substitution, so the
hosted `msb` workflow overrides the default with `$HOME/asb-reuse` (the runner image's `/opt` is group-writable) and
runs under `umask 022`. The default (unset) is a fresh
root removed after the run; the reused directory is left in place. A reused root is held under an exclusive lock beside it for
the run's lifetime, so a second run that shares the root waits rather than racing: the run that finishes first
would otherwise sweep every sandbox in the shared home, destroying the other's live VMs.

**Network.** A harness runs with `--network none` (the secure default) unless the table overrides it, and `claude-code`
and `codex` do, with `public`: `claude-code` offline exits `1` (`ECONNREFUSED api.anthropic.com`), because it checks
in with its API before drawing anything, and `codex` may reach its API at startup. `hermes` and `goose` run under the
default `none` — their seeded provider endpoints are loopback, so they need no egress to reach their REPLs. The other
seven (`opencode`, `opencode2`, `pi`, `oh-my-pi`, `kimi-code`, `qwen-code`, `grok-build`) render identically with and
without egress; `mistral-vibe` is verified under `none` only.

### Reclaimed root

A reused root must not accumulate home volumes or image data between runs; a fresh root is removed whole at
teardown, so none of this applies to it.

**The keep set is ownership, not age.** A home volume (`<slug>-<agent>-<UTC timestamp>`) is kept when any
persistent state root under the suite root names it as a project's `HomeVolume` or `RecoveredHomeVolume`, a
launcher-global root state's adoption claim owns it, or a remaining sandbox mounts it — any `Named` mount at any
guest path (`/home/dev` for a project VM, `/mnt/home` for a prefill, `/src` and `/dst` for a copy or edit). The
two state fields are unioned across `<root>/runs/<agent>/state/agents-sandbox` and
`<root>/state/agents-sandbox`; a state that sets both keeps both, because home resolution prefers the recovered
one. Neither the volume's timestamp nor "keep the newest per key" is the keep set: the startup and journey suites
share project keys, so a journey run's newer volume for a key sits beside the older one the startup suite's state
still names, and pruning by age would delete the startup suite's volume and keep the journey leftover.

**Sweep.** At suite start and at teardown, after the sandbox sweep and before the root is removed or kept,
`driver.SweepVolumes` enumerates the msb home's volumes (`volume list --format json`), adds every remaining
sandbox's named mounts (`sandbox inspect <name> --format json`), and removes each volume outside the keep set
with `volume remove --force --yes`. `--force` is required because the child's state root is only one of the
state roots the sweep unions, so the sweep's keep set, not the CLI's own reference check, is the authority. A
state that cannot be read or parsed aborts the sweep with nothing removed: an unreadable state cannot prove a
volume unreferenced, and neither can a symlink under a state root or a `runs/` entry that is one — the walk and the
enumeration do not follow a link and could hide references behind it. A removal or listing failure is logged and
retried by the next sweep.

**The budget.** `AGENTS_SANDBOX_MSB_DISK_BUDGET` (a human size such as `20G`; the caching `make` targets set it,
unset disables the reset) caps a reused root. At suite start, after the start sandbox sweep has listed no sandbox
of either kind, the suite measures the root's apparent size without following symlinks. Over budget, it removes
the suite's msb home (`<root>/data/agents-sandbox/msb`) and every persistent state root (`<root>/runs/*/state`,
`<root>/state`) in one step, logs the reclaimed size, and continues; the prebuild reinstalls the runtime and
reloads the images, so the run is cold. The project dirs, the compiled launcher, `tmp/`, and each run's home tree
apart from its `state/` stay. Each removal path is removed by name, so a symlink entry goes as a link — dangling or
not — and its target is untouched. No component between the root and that path's parent may be a symlink, wherever it
resolves: a symlinked `runs/` or `data/` under the root — even one pointing back inside it — is refused and logged
instead of followed, so the reset cannot leave the tree it measures, and a genuinely absent path needs no removal. The
reset counts as done only when every path is gone, and only then may the caller skip the volume sweep. It requires the
sweep's confirmation: a start sweep that could not list a kind, or that left one behind, skips the reset, because a
killed suite's VM can still be running against the home the reset would delete. It also skips when the retained data
alone is at or over the budget, since removing the cache could not bring the root under it. The budget bounds the
cache, not the whole root; a budget above the startup suite's steady state (the runtime, the whole runner-image set,
and the per-agent volumes) avoids a reset on every run, and one at or below the retained data never resets. The check
runs at start, so a run may leave the root over budget; the next start enforces it, which keeps the run that paid for
a build from deleting what it just built. Measurement and removal are best-effort.

**Image data.** Runner-image references are owned by state too, but microsandbox's native image-data prune
reclaims data "not used by sandboxes", which after the sandbox sweep would discard the very cache the reused
root exists to keep. The volume sweep therefore touches no image reference or data, and the suites do not run
the native prune on a reused root; only the budget reset reclaims a superseded runner image's data, and only
while the retained data leaves room under the budget.

### Preflight and teardown

**Preflight.** Skip, never fail, when the environment cannot run the suite: `/dev/kvm` missing on Linux, a
non-Linux/non-darwin platform, or an unreachable docker daemon. The platform/KVM check runs before anything
is built (no binary, no image), and the docker check runs before the first image build, so an environment
that cannot run the suite never pays for it.

**Teardown.** A clean quit lets the launcher stop its VM. A `t.Cleanup` best-effort destroys any sandbox left in
the isolated home before the temp root is removed, so a failed subtest cannot leak a VM pointing at a deleted
home; it lists with `sandbox list -q --include-tasks` and removes each name with
`sandbox remove --force --yes` (`--yes` is
required, or the non-interactive remove blocks on its confirmation). A freshly created temp root's removal is
registered as soon as the root is created, so a skip (the docker preflight) or a failed launcher build removes
it too; a reused root (`AGENTS_SANDBOX_SMOKE_ROOT`) is kept. A fresh root's cleanup also removes the runner-image
tags the run built (`driver.CleanupRunnerImages`, deriving each tag from `git.ResolveIdentity` over the project dir, skipping
a project dir that did not resolve), untagging the leaf only (`docker rmi --no-prune`) so the classic builder's layer
cache survives: a cold run leaves no tagged runner image; a reused root keeps its tags, which are rebuilt in place on
the next run. The
sandbox sweep stays separate because it needs
the binary and a reachable docker daemon, and the reuse lock is released after it (cleanups run LIFO), so a
waiting run only proceeds once the sweep sharing the root is done. On a reused root the volume sweep is
registered before the sandbox sweep, so it runs after it and before the root is kept.

**Per-checkout run lock.** Every msb make target's recipe runs through `scripts/with-run-lock.sh`, the shared lock
that also serializes `make mutation` and `make test-integration` (see [run-lock](../run-lock.md) for the path resolution,
`RUN_LOCK*` variables, refusal/stale/release behaviour, and why the CPU-only targets stay outside it). It is a
different level from the root lock above: the root lock serializes runs that share one `AGENTS_SANDBOX_SMOKE_ROOT`,
while the per-checkout lock stops a host run and an in-sandbox run from starting VMs at the same time, which would
otherwise oversubscribe the host's KVM and memory invisibly.

## Non-goals

- TUI content or behaviour beyond reaching the full-screen TUI and leaving it on its quit key.
- Credentials, authenticated sessions, or harness network egress. A `Seeds.HomeFiles` config may name a dummy, loopback
  provider so a CLI reaches its REPL; it is not a usable credential and sends nothing off the VM.
- Replacing the mocked `internal/sandbox/vm` tests.
- Agent version resolution, the upgrade prompt, or the image build.
- Running on every PR. The suite needs KVM, docker, and network, so it stays off the merge path. A nightly (and
  manually dispatched) GitHub-hosted job runs it as a best-effort acceptance tier (`.github/workflows/msb.yml`, `make
  test-msb`), and `.github/workflows/msb-pr.yml` runs it on a PR whose `harness` classification says the change can
  affect a harness start. That PR run is a required check on those paths once its `merge_group` declaration is on `main` (the
  ruleset entry follows that merge), but the suite job skips a merge group, so the queue neither runs nor waits for
  it. GitHub-hosted x64 Linux runners expose `/dev/kvm` only through unsupported nested
  virtualization, and the arm64 and macOS fleets expose none.

## Risks and open items

- `claude-code`'s startup-splash marker is a broad product-name match, the weakest of the readiness signals: if a
  release stops printing it, the subtest fails with the screen it stopped on and the marker needs a measured
  replacement. Its first-run exit is also the least like a single documented keybinding, so its subtest seeds that
  first run away (above). The seed couples the subtest to claude-code's first-run config shape — `hasCompletedOnboarding`
  and the per-project `hasTrustDialogAccepted` keyed on the guest `/workspace` — so a change to either fails the subtest
  with the screen it stopped on, and the fix is to update the seed, not the harness.
- `hermes`'s seeded config couples the subtest to two upstream contracts: its `provider`/`base_url` config shape
  (whether a bare custom provider still counts as configured) and its shared-metrics `offer_version` (a bump re-asks
  the prompt before the REPL). A change to either fails the subtest with the screen hermes stopped on, and the fix is to
  update the seed, not the harness.
- The quit tap is a bound, not a diagnosis: a harness that starts ignoring its key fails after `driver.QuitTimeout` of taps
  rather than reporting why.
- Twelve harnesses mean twelve runner-image builds on a cold home. The cold home also re-transfers each
  multi-GB runner image into the microsandbox cache, which dominates the suite's wall time; the caching `make test-msb`
  keeps the home (`AGENTS_SANDBOX_SMOKE_ROOT`) so the transfer is paid once, and on a KVM host the prebuilds and
  harness subtests run with small bounded concurrency (the limit sized to the host's free memory, each grant
  re-checked by the memory gate). In a nested-virt sandbox the same applies, but the environment's
  `AGENTS_SANDBOX_MSB_PARALLEL` sets the pool's limit instead of the memory heuristic's count, and the gate still
  applies; the dev VM's env pins it (2 on the repo's 8 GiB default, 6 on a 16 GiB VM). Running
  in either place absorbs the remaining cost.
