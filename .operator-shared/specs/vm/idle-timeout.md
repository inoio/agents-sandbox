---
description: 'Contract for the VM''s creation-time lifetime bounds: the idle timeout default (only in options.DefaultVMIdleTimeout; the config layer carries auto-stop-timeout as-is and never substitutes its own default) and the opt-in max-lifetime bound (zero = unlimited, applied at creation, never compared by reconfig, armed per boot).'
read_if: 'Changing the idle timeout default, Config.AutoStopTimeout/Config.IdleTimeout, RunOptions.IdleTimeout, runoptions.Build, or the VM lifecycle''s WithIdleTimeout wiring (#365); or changing max-lifetime/Config.MaxLifetime/RunOptions.MaxLifetime/SandboxSpec.MaxDuration or its WithMaxDuration wiring.'
---

# VM creation-time lifetime bounds: idle timeout and max-lifetime

## Contract

- The idle timeout has exactly one default: `options.DefaultVMIdleTimeout`
  (`internal/sandbox/options/timeouts.go`).
- The config layer does not invent a default. `viperconfig.Config.AutoStopTimeout`
  is the user's `auto-stop-timeout` value or zero when unset; there is no
  `Config.IdleTimeout()` accessor and no hardcoded fallback in `viperconfig`.
  `runoptions.Build` assigns `opts.IdleTimeout = cfg.AutoStopTimeout`.
- `auto-stop-on-active-sessions` and `auto-stop-max-session-retries` are
  deprecated no-op keys: `viperconfig` still parses and validates them and
  `runoptions.Build` warns that they have no effect and are eligible for removal
  in 0.10.0. Every agent stops via the idle timeout after the last client
  detaches; there is no session-quiescence hold.
- The VM lifecycle applies the default: `idleTimeout := opts.IdleTimeout; if
  idleTimeout <= 0 { idleTimeout = options.DefaultVMIdleTimeout }`, then sets
  `msb.SandboxSpec.IdleTimeout`; the `msb` seam translates a non-zero value to
  `msbSdk.WithIdleTimeout`.
- The fallback is load-bearing: the SDK's `WithIdleTimeout` treats zero as
  *unlimited*, so a zero `RunOptions.IdleTimeout` must never reach the SDK.
- Activity resets the idle timer; the launcher's `Touch` keepers hold a VM through startup and the
  serve-only/directory-load waits (`specs/vm/startup-keepalive.md`).
- The idle timer is not the only creation-time bound. `max-lifetime` is a
  second, opt-in bound (`RunOptions.MaxLifetime` → `msb.SandboxSpec.MaxDuration`
  → `WithMaxDuration`), zero meaning unlimited. It is applied at creation only
  and is never compared by reconfig, exactly like the idle timeout: an existing
  VM keeps its creation-time value, so changing `max-lifetime` takes effect on
  the next VM creation. The runtime arms the bound per boot, so it caps the VM's
  uptime since its last start and the count restarts when a stopped VM is
  started again. Unlike the idle timer it never resets on activity, so it can
  expire a VM that is still busy, and a bound below the effective idle timeout
  caps the session.

## Why one package

A second default in `viperconfig` (a hardcoded 10s) made the VM layer's
fallback unreachable and meant tuning `DefaultVMIdleTimeout` changed nothing on
the normal path (#365). The documented `auto-stop-timeout` default (10s) is the
value of `options.DefaultVMIdleTimeout`, not a separate constant.
