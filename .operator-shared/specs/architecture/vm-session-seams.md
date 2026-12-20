---
description: 'Typed vm/prepare/session seam requests, structured prepared state, shared Run/Shell setup, and one agent-version precedence.'
read_if: 'Changing `vm.SetUpSandbox`, `vm.ProjectVMCreation`, `vm.CreationSeams`/`vm.SetupSeams`, `prepare.Session`, `session.Run`/`session.Shell` setup, `PreviewSandbox`, `resolveStaticAgentVersion`, or `resolveBuildVersion`; removing positional parameters, getter-mirror interfaces, or duplicated orchestration.'
---

# VM and session run seams

Run orchestration crosses `prepare` → `vm` and `session` → `prepare`. Each crossing names its real
inputs as a typed request or result value; it does not pass a whole `options.RunOptions` through or
duplicate the run's seam bag. Stage order, stage owners, and observable behavior remain those of
`specs/vm/lifecycle.md` and `specs/architecture/package-boundaries.md`.

## VM requests

- `vm.EnsureProjectVM` accepts `vm.ProjectVMCreation` carrying only the VM lifecycle inputs it reads:
  clients, image, home volume, repository path/slug, key, existing handle, environment secrets, UI,
  skip flag, and the creation decisions (recreate, network policy, resource sizes, CPUs, nested
  virtualization, idle/max lifetime, ports, mounts, serve-only, and serve host port — the latter two
  expanded through `ports.PublishBindings`). It does not carry `options.RunOptions`, and it does
  not duplicate `Seams`: the seam functions the lifecycle consumes (`ProjectVMLock`,
  `ProjectVMStartLock`) are supplied once inside `vm.CreationSeams` on the request.
- `vm.SetUpSandbox` accepts one typed setup request instead of positional parameters. The request
  carries the key, sandbox, resolved agent, config files, UI, restart flag, boot kind, image digest,
  guest CWD, provisioning guard, setup decisions (serve-only, worktree spec, docker/daemon readiness
  timeouts), and only the seam functions setup consumes (`HookInteractive`, and `DaemonHealth` for
  the detached daemon). `options.Seams` never arrives alongside `RunOptions` as a second copy.
- A request field exists only because the capability reads it. `options.RunOptions` and
  `options.Seams` stay at the run boundary; `prepare` selects the fields each `vm` request needs.
  No shared mutable state bag is introduced between stages.

## Prepared session result

- `prepare` returns structured prepared state that `session` consumes directly. `session` does not
  define an interface mirroring `prepare.Session` accessors method-for-method, and `prepare` does
  not expose a getter per field solely for that mirror.
- The result carries the state session uses: sandbox handle, state key, attach target, guest CWD,
  home volume, image digest, serve host port and deferred flag, applied limits, resizer and boot /
  offer memory ceilings, launcher home files and provisioning generation, plus lifecycle controls
  (`Cleanup`, `ReleaseStartupKeepAlive`). `Cleanup` releases the startup keeper and detaches the
  sandbox; `ReleaseStartupKeepAlive` is idempotent, reports the last touch error, and mutates state,
  so both stay on the pointer value rather than a copied record.
- The prepared result does not carry or embed `options.RunOptions` (nor box a pointer to it), so
  run options do not become reachable by reflection from the prepared value.
- Session tests construct the prepared result directly instead of implementing a mirror interface;
  the startup-keeper stop error remains injectable for release-failure tests.

## Shared Run/Shell setup

- `session.Run` and `session.Shell` share one prepare-and-attach setup helper for the sequence that
  is identical: preview dispatch, `prepareSandbox`, deferred `Cleanup`, deferred maintenance start,
  skip-VM early return, `Trace.Record(lifecycle.Attach)`, `applyAppliedLimits`, supervision
  extraction, and host-opener start.
- Command-specific behavior stays explicit in each command: `Run` owns learn start before prepare,
  baseline capture, notify watcher, the serve-only branch, directory-load wait, guarded attach, and
  the after-run; `Shell` owns its direct attach without learn, notify, or serve-only. Both release
  the startup keeper themselves at their handoff point. Skip-VM messages stay command-specific.
- Teardown order is preserved: host-opener stop runs before prepared `Cleanup`, and `Run`'s learn
  session closes after prepared cleanup. `Attach` is recorded only after the skip-VM early return.

## Agent version precedence

One pure precedence implementation in `prepare` owns the static version choice, with this order:

1. A user-provided agent returns its recorded version, ignores an explicit pin, and never recovers a
   version from the image label (it may be empty so the build resolves it).
2. An explicit pin wins.
3. The existing runner image's label wins over the recorded cache.
4. The recorded cache is the fallback.

`PreviewSandbox` calls this checker-agnostic implementation directly, so preview always reports
the label-before-cache static choice. Preview stays read-only: recovering the image label's version
never writes state there. `resolveBuildVersion` also calls it, but caller guards short-circuit
first: an unpinned agent without an upgrade checker keeps the recorded version before reaching the
helper (an explicit pin still wins, and a user-provided agent keeps its recorded version). After the
static choice, `resolveBuildVersion` layers the resolution-only decisions on top: recovery persists
the label-derived version through state, an empty baseline defers resolution to build time,
`NoRebuild` keeps the current version, and the pending-upgrade check and prompt may raise it to the
latest release. Preview never runs the upgrade check and keeps its existing `UpgradeCheckSkipped`
reporting.

Tests cover pin, user-provided, image-label, recorded-cache, and upgrade/no-upgrade cases, and pin
preview/real-run parity.

## Out of scope

No lifecycle stage is added, removed, reordered, or handed to another owner. Attach and serve-only
behavior, user-facing output, and stage trace contents stay unchanged.
