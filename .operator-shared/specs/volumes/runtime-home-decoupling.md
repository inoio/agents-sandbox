---
description: 'Contract for decoupling agents-sandbox''s microsandbox runtime home from any user-installed microsandbox: a private XDG data home, no user-facing msb, retired version-matching recovery (a stale runtime our own previous release left in the private home is silently force-reinstalled, partial pairs removed first), the clean break with stale-state safety, and `volume remove [--force]` as the sanctioned cleanup path.'
read_if: 'Runtime-home decoupling, the private `MSB_HOME`, removal of the runtime mismatch recovery menu or the silent stale-runtime repair, the clean break when a recorded home volume is missing from the private home, or the `volume remove` cleanup command; for the legacy home-volume copy campaign and its notice, see legacy-runtime-migration.md.'
---

# Runtime home decoupling

The copy state model is the host-owned `migrations` registry described in
[Persisted state](legacy-runtime-migration.md#persisted-state).

## Scope

agents-sandbox keeps its own microsandbox runtime in the private home
`$XDG_DATA_HOME/agents-sandbox/msb` (shortened to `~/.asb/msb` when the default is too long for the platform's Unix
socket path limit) instead of sharing `~/.microsandbox` with a user-installed `msb`, so neither
side can break the other's runtime version. The private home is unconditional; the user's `~/.microsandbox` is
never read or written by normal operation; no user-facing `msb` command is installed or advertised; and the
version-mismatch recovery menu is retired in favor of silent repair of our own stale runtime. Existing users get
only the one-time opt-in copy in [legacy-runtime-migration.md](legacy-runtime-migration.md).

## Decisions

### Private runtime home

- Location: the tool's data dir, `$XDG_DATA_HOME/agents-sandbox/msb`
  (`~/.local/share/agents-sandbox/msb`). `configpaths.UserDataDir()` resolves
  `$XDG_DATA_HOME/agents-sandbox`; the private home is its `msb` subdirectory.
  When `XDG_DATA_HOME` is unset and that default home is too long for the
  platform's Unix socket path limit, `configpaths.MSBHome()` shortens it to
  `~/.asb/msb`; every other case keeps the data-home location. The fallback
  makes no existence check, moves no data, and adds no config key.
  `configpaths.MSBHome` is the one place that decides the home: `ApplyHome`,
  `doctor` (which names the location in use), legacy runtime migration,
  storage/disk accounting, and workspaceguard's runtime-home mount protection
  all resolve it, directly or through `runtime.PrivateHome`.
  Volumes are persistent user data, not
  cache, so the data dir is the right scope (not the cache dir; the state dir is
  semantically for state).
- The switch to the short home moves nothing: an earlier runtime home at the standard path stays on disk, untouched.
- agents-sandbox sets `MSB_HOME` to this directory at CLI startup, before any
  SDK call, so the FFI cache, runtime database, VM records, volumes, and images
  all live there. The SDK-pinned runtime is provisioned into it via the existing
  `EnsureRuntime` path.
- The private home is unconditional: there is **no external escape hatch**. The
  user cannot point agents-sandbox at another runtime, so `MSB_PATH`,
  `MSB_LIBKRUNFW_PATH`, persisted runtime paths, and the `External` runtime
  concept are dropped. This is deliberate — supporting an
  externally configured runtime would reintroduce exactly the coupling this work
  removes. (A future opt-in could revisit it, but not now.)
  The SDK's resolver still honours `MSB_PATH` and `MSB_LIBKRUNFW_PATH` ahead of
  the home, so `runtime.ApplyHome` unsets both for the launcher process: a value a
  user exported for a standalone `msb` would otherwise boot VMs with a runtime the
  launcher never inspected.
- `runtime.ApplyHome` also defaults `MSB_SECRET_STORE` to `file` when it is unset
  (an explicit value wins), so the SDK's automatic literal-secret staging writes
  owner-only files under `$MSB_HOME/secrets/` instead of the OS keyring, which is
  unavailable on headless hosts and in containers. See
  [`adr/0004-local-secret-store.md`](../../adr/0004-local-secret-store.md); preferring
  the keyring where it is available is #1108.
- `RuntimeIncomplete` is retained: it names a partial runtime pair, which the
  repair path handles by removing the stray files (`removeRuntimeFiles`) before
  the force-install.
- Runtime setup calls pass the private home explicitly through
  `RuntimeConfig.Home` (`configpaths.MSBHome()`), alongside `ApplyHome()` setting
  `MSB_HOME`. The explicit config makes resolution/installation deterministic and
  order-independent; `MSB_HOME` remains the home for the FFI extraction cache and
  every non-setup SDK operation. `configpaths.MSBHome` is the single source of
  truth for the private home; `runtime.PrivateHome` delegates to it so the
  low-level `msb` adapter can resolve the same home without importing the runtime
  package (issue #160).

### Socket path length

- microsandbox binds a sandbox's sockets at `<home>/run/sandboxes/<24 hex>/control.sock` (home + 52 bytes) and
  requires the path to be shorter than `sockaddr_un.sun_path` (108 on Linux, 104 on macOS). The hash makes the
  length independent of the project. The socket-path budget lives in `configpaths` (`LongestSandboxSocketSuffix`,
  `UnixSocketPathCapacity`, `ResolveBoundHome`, `SocketPathTooLong`), measured on the home's symlink-resolved path —
  the one microsandbox binds under. Check the suffix against the runtime source on an SDK bump.
- `configpaths.MSBHome` applies the short `~/.asb/msb` fallback when `XDG_DATA_HOME` is unset and the default
  data-home home exceeds the limit. The decision is deterministic from `$HOME`, the environment, and the platform,
  not from existence or stored state. The short home sits directly under `$HOME` (not behind a symlink in a shared
  temp directory), which the runtime's storage-ancestor rules accept as any home unless an ancestor is group- or
  other-writable. The fallback never moves or deletes data in the previous home. If `~/.asb/msb` is too long as
  well, `configpaths.MSBHome` still returns it and the socket-path refusal applies.
- `runtime.CheckSocketPathLength` measures the chosen home from the home alone, measured on the symlink-resolved
  path, and refuses it when it is too long (including a long explicit `XDG_DATA_HOME` or a `$HOME` long enough to
  overflow `~/.asb/msb`). The refusal's remedy is an absolute `XDG_DATA_HOME` of at most 36 bytes on Linux or 32 on
  macOS, because the data-home location always appends `/agents-sandbox/msb`.
- The check lives in the guarded root preflight and in `doctor`, not in the shared prerequisite check: it refuses
  before the first question on commands that can create a sandbox (not on dry runs, nor on list/remove commands,
  which stay usable), and `doctor` reports the same — refusing before it installs the runtime under a home it just
  refused.

### No user-facing msb

- agents-sandbox stops installing or advertising an `msb` for the user. The
  `doctor` PATH hints and "install msb for the user" behavior are removed. If
  agents-sandbox is the only thing installed, there is no `msb` command — that
  is expected, not a defect.

### Retire version-matching recovery, repair our own stale runtime

- The mismatch recovery menu is removed: a mismatch from the user's side cannot
  arise, because the private home is ours alone and the user's `~/.microsandbox`
  is never consulted.
- A mismatch *can* still arise from our own side, when an agents-sandbox upgrade
  bumps the SDK pin over a runtime a previous release installed into the private
  home. At startup, any non-equal relation (older, newer, unknown, or an
  incomplete pair) is repaired silently by force-installing the SDK-pinned
  runtime — the upstream installer replaces a complete pair under `Force`.
- The upstream installer **refuses to repair an incomplete pair** (`Force` does
  not either), so a stray file from a partial install is removed before the
  force-install. Removing the partial first is safe: it is unusable, and the
  installer publishes the replacement pair atomically.
- The installed pair is `<home>/bin/msb` plus `<home>/lib/libkrunfw.so.5.6.1` (`libkrunfw.5.dylib` on macOS); the
  SDK's per-version FFI cache is `<home>/lib/v<sdkVersion>/`, and the runtime database, images, and volumes also live
  under the home. Resolution order is the `MSB_PATH`/`MSB_LIBKRUNFW_PATH` environment pair, an SDK-package path,
  configured `paths.msb`/`paths.libkrunfw` (from `<home>/config.json` or `MSB_CONFIG_PATH`), then the home pair; the
  launcher clears the two environment overrides so the home pair wins.
- Repair is serialized across processes by a host-only advisory lock
  (`runtime.acquireRuntimeLock` → `hostlock.AcquireExclusive(runtimeLockDir(), "runtime.lock")`, where
  `runtimeLockDir()` is `PrivateHome()/.agents-sandbox`), and the runtime is
  re-inspected under it before any removal or install. Without the
  lock, a second session acting on a stale inspection could delete the pair a
  concurrent session just repaired. The flock auto-releases on process exit, so a
  crashed holder never pins repair.
- This is the one surviving piece of version handling, and it is a repair, not a
  recovery flow: no prompt, no choice, no error under normal conditions.
- **A silent repair is still logged at verbose level** (one concise line naming
  the old and new relation), so a mismatch that triggers an unexpected
  reinstall is diagnosable without a prompt. The retirement of the recovery menu
  loses an *interaction*, not the ability to see that a repair happened (#204).

### Clean break, with stale-state safety

- On first run after the change, a project's recorded home volume no longer
  resolves in the private home. The code must detect "recorded volume missing in
  this home" and start fresh (create a new home volume), not error.
- The detection is by the recorded name not resolving in the private home, not by
  comparing against the legacy dir.
- The clean-break overwrite must not happen before the copy decision is made, or
  it would orphan the old data: resolving the home volume (which starts fresh)
  runs only after the [migration offer](legacy-runtime-migration.md#opt-in-copy-of-legacy-home-volumes) has been
  resolved. While the offer is pending and undismissed, a non-interactive session blocks before this step rather
  than overwriting the recorded reference.

### `volume remove` (cleanup path)

- `agents-sandbox volume remove <name>...` (alias `rm`) deletes private home
  volumes by name. It prompts once for confirmation after the ownership guard
  passes (unless `--yes`), and refuses when a volume is still owned by a project
  state reference, an adoption claim, or a malformed/checkout-less claim (naming
  the owners), so a project's recorded home is never silently orphaned;
  `--force` overrides. This
  command exists so the [ambiguous-state prompt](legacy-runtime-migration.md#ambiguous-state-present-private-volumes-of-unclear-status)
  has a sanctioned way to remove a copy that the user wants fully re-migrated. The ownership scan is fail-closed:
  an unreadable or corrupt project state file or root state blocks the removal (use `--force`).

## Legacy home-volume migration

The opt-in copy campaign — its offer, ambiguous-state handling, host-side mechanics, the `migrations.runtime_home`
registry, and the post-migration legacy-runtime notice — is [legacy-runtime-migration.md](legacy-runtime-migration.md).

## Constraints

- Target platforms: Linux (KVM) and macOS (Apple Silicon).
- The SDK's FFI extraction root and other operations key off `$MSB_HOME`;
  runtime resolution and installation additionally accept an explicit per-call
  home via `RuntimeConfig.Home`.
- Tests that resolve the private home isolate `configpaths` (`configpaths.WithMockConfigPaths(t)`), not just
  `HOME`: resolution is XDG-based, so a host `XDG_DATA_HOME` pointing at a real `agents-sandbox/msb` would
  otherwise satisfy inspection and bypass the path under test.

