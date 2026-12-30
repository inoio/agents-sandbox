---
description: 'Contract for the shared VM Touch keeper and the startup hold that keeps a connected project VM from idling out between ensure-vm and the attach/serve handoff.'
read_if: 'Changing the Touch keeper, ensure-vm connect/reconcile, prepare setup-sandbox startup hold, or session attach/serve-only handoff; diagnosing a VM that idles out during launcher startup or a run that silently starts a new VM while reporting VMBootConnected.'
---

# Startup keepalive

## Coverage

- `internal/sandbox/keepalive` — the shared Touch keeper (`KeepAlive`, `Start`).
- `internal/sandbox/vm.resolveExistingVM` — connect-to-hold recovery during `ensure-vm`.
- `internal/sandbox/prepare.PrepareSandbox` and `Session.ReleaseStartupKeepAlive` — the startup hold through `setup-sandbox`.
- `internal/sandbox/session.Run`/`Shell` — handoff to attach or serve-only ownership.

## Contract

- **One keeper implementation.** `internal/sandbox/keepalive` owns the Touch loop used by every
  caller. The cadence is `clamp(idleTimeout/2, 1s, 2s)`; the 2s cap is load-bearing because an
  existing VM keeps its creation-time idle timeout, which may differ from this run's configured
  value. The keeper calls `msb.SandboxActivity.Touch`; a rejected touch is tolerated while the loop
  keeps running, and releasing reports the last touch error. A `context.Canceled` touch error is
  treated as a normal release and reports no error.
- **Two entry points, different first-touch semantics.** `KeepAlive` starts an asynchronous loop
  whose immediate touch happens in the keeper goroutine; session callers keep this non-blocking
  API. `Start` performs the first touch synchronously and returns an error without starting a loop
  if that touch fails. Startup uses `Start` so a VM is confirmed held before the launcher does any
  further work.
- **Startup hold in `ensure-vm`.** Once `ConnectOrStart` resolves an existing VM, `resolveExistingVM`
  starts a keeper before resource reconciliation and holds it until reconciliation finishes. If the
  synchronous first touch fails on a VM this call merely connected to (`booted == false`), the VM
  expired between connect and hold; `resolveExistingVM` retries `ConnectOrStart` once so a stopped
  VM is booted and reported as `VMBootStarted`. A first-touch failure after this process booted the
  VM, after the retry, or on a canceled context fails the ensure with a `hold project VM ... alive`
  error rather than continuing with stale boot metadata.
- **Startup hold through setup.** After `ensure-vm` yields a non-nil sandbox, `PrepareSandbox`
  starts a startup keeper with the run's `IdleTimeout` and holds it through `setup-sandbox`
  (provisioning, hooks, dockerd, daemon startup, target resolution). A failure before handoff stops
  the keeper and logs its last touch error at Verbose. A successful prepare transfers the stop to
  the returned `Session`; the caller owns the handoff, and `Cleanup` stops any keeper still held.
- **Session handoff.** `Session.ReleaseStartupKeepAlive` is idempotent: the first call stops the
  keeper and returns its last touch error; later calls are no-ops. `session.Run` releases it after
  the directory-load wait and before the attach, or before the serve-only session starts its own
  keeper. `session.Shell` releases it before opening the login-shell attach. Release errors are
  logged at Verbose as `vm keepalive touch failed: ...`. The last touch leaves the runtime's idle
  timer counting from that touch, so the handoff itself needs no extra touch.
- **Scope.** The startup keeper covers the ensure/setup/handoff window only; once attached, the
  active exec session holds the VM, and serve-only continues with its own keeper. It does not
  reinterpret or wait out an explicit `draining` stop, and it does not rely on SDK auto-start of a
  stopped VM to hide a lost connection.

## Verification

- `internal/sandbox/keepalive` unit tests pin the cadence clamp, asynchronous `KeepAlive` behavior,
  `Start`'s synchronous first touch, first-touch failure, later touch error on release, and canceled
  touch release.
- `vm` unit tests pin the keeper starting before reconcile, the connect-to-hold retry reporting
  `VMBootStarted`, and bounded failure on repeated or post-boot touch failure.
- `prepare` unit tests pin starting the keeper with the configured timeout, holding it through
  setup, stopping it on prepare failure, and idempotent session release; session tests pin the
  release-before-attach and release-before-serve-keeper handoffs and error logging.
