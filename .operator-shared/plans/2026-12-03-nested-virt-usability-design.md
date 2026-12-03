---
description: Design for making `nested-virt` usable once enabled - open the guest `/dev/kvm` to the sandbox user at boot (approach A), and make enabling nested-virt on an existing VM a recreate trigger symmetric with disabling, so the setting is not a silent no-op.
read_if: Implementing the nested-virt device-access step (`internal/sandbox/vm`) or the nested-virt recreate change (`reconfig.PlanReconfig`/`nestedVirtChange`); diagnosing "/dev/kvm exists but the sandbox user gets EACCES", a nested VM that fails to start, or an enabled `nested-virt` that did nothing until a manual `stop --force`.
---

# Nested-virt usability: device access and a symmetric enable prompt

Status: proposed. Derived from dogfooding `make test-msb` inside an agents-sandbox VM (no
tracking issue yet). Supersedes the nested-virt "applied at creation only" note's silence on the
enable direction; the durable contracts land in `specs/vm/reconfig-decision.md`,
`specs/vm/lifecycle.md`, and the docs.

## Intent

`nested-virt: true` asks the host to expose guest KVM so the sandbox can run its own VMs (a
microsandbox inside the sandbox). Two gaps make the feature not do what it says:

1. **The device is not usable by the sandbox user.** On Linux, microsandbox creates `/dev/kvm`
   in the guest as `0600 root:root`. The sandbox user (`dev`, uid 1000) has no access, and there
   is no `kvm` group. The in-VM microsandbox runtime is the embedded FFI library running in the
   *user's* process, so it opens the device as `dev` and fails with `EACCES`. Enabling
   `nested-virt` therefore reaches a booted VM whose KVM is unusable, and the launcher never
   touches it.
2. **Enabling on an existing VM is silent.** `nestedVirtChange` only fires when the live value is
   `true` and the desired value is `false` (revoke). A desired `true` against a live `false` is
   deliberately ignored, so a user who sets `nested-virt: true` and re-runs gets a VM without KVM
   and no signal that the setting was skipped - only the docs tell them to `stop --force` and
   re-run by hand.

Both surfaced while running the `msb` suites inside a dogfood VM: the device had to be opened by a
hand-written root startup hook, and the `nested-virt` config change was applied by a full VM
recreate that nothing in the launcher had asked for.

## Goals

- Enabling `nested-virt` on Linux yields a VM whose sandbox user can open `/dev/kvm`, with no
  manual device fixup.
- Setting `nested-virt` on a run against an existing VM that does not have it prompts to recreate
  (other clients attached) or recreates with the existing alone-apply warning - symmetric with
  disabling, reusing today's prompt machinery.
- No new prompt code; the enable becomes one more recreate-triggering change in the existing plan.

## Non-goals

- A post-boot KVM usability probe, a `doctor`/status line, or an in-VM availability marker
  (approach B). Deferred.
- Host-side nesting preflight. microsandbox already fails sandbox creation on a host without
  nesting support; the outer prerequisite is unchanged.
- A `kvm` group or udev rule. Group membership does not reach the already-running launcher's
  child processes, and the sandbox is single-user.
- Per-platform device handling. The step is identical on macOS: the guest is Linux on every host, and
  Apple Silicon's nesting (libkrun on Hypervisor.framework, exposing EL2) still gives the guest a real
  `/dev/kvm`, not a host-side emulation.

## Anti-goals

- Making an unknown live value trigger a recreate (a provider that cannot report `nested_virt`
  must not cause a spurious rebuild - the unknown-values rule, `specs/architecture/msb-seam.md`).
- Opening `/dev/kvm` when the user did not enable `nested-virt`.
- Changing the disable direction's existing behaviour.

## Approaches considered

- **A - device access only.** A root step at boot, when `nested-virt` is on, that opens `/dev/kvm`
  to `dev`. Small, mirrors an existing launcher pattern. **Chosen**, together with the symmetric
  prompt below.
- **B - A + verify.** Also probe as `dev` that the device is readable/writable after setup and
  warn (plus a doctor/status line). Catches a silent broken enable; deferred as a follow-up, since
  the device access makes the common path work.
- **C - B + transition polish.** Also host-side nesting preflight and docs restructuring. Larger
  and mostly redundant with microsandbox's own create-time failure; dropped. The one part of C
  worth keeping - the silent enable - is folded into A here as the symmetric prompt.

## Design

### 1. Open the guest KVM device when nested-virt is on

Add a boot-time root step in the `setup-sandbox` stage (`vm.SetUpSandbox`,
`internal/sandbox/vm/setup_sandbox.go`), gated on `boot.Booted() && opts.NestedVirt`, that runs as
root:

```sh
chmod 0666 /dev/kvm
```

Mechanism and rationale:

- **`chmod 0666`, not a group.** This is the same mechanism the launcher already uses to open
  other boot-recreated devices to `dev`: `dockerdRootlessPrepareCmd` does
  `chmod 0666 /dev/net/tun` (and `/dev/fuse`) with the rationale "The guest recreates … as 0600 on
  every boot, so it opens them to dev as a regular distro does" (`internal/sandbox/vm/dockerd.go`).
  The sandbox is single-user, so a `kvm` group adds nothing and its membership timing is fragile.
- **Every boot, not only a fresh create.** The device node is recreated at boot, so the step must
  run on every `VMBootBooted` transition (created, recreated, stopped/crashed → started), not just
  on creation, and before the `restart` return as well as before the hooks. A keep/attach to an
  already-running VM does not re-run it, which is correct: the node is already open.
- **Before the startup hooks.** Hooks may themselves need KVM, so the device step runs before
  `runStartupHooks` in `SetUpSandbox`.
- **Platform.** One implementation for every host. The command runs inside the guest, which is Linux
  everywhere: a Linux host exposes VMX/SVM to the guest and Apple Silicon uses libkrun on
  Hypervisor.framework to expose EL2, and in both cases the guest's own kernel creates `/dev/kvm`. No
  host-side emulation and no `_darwin.go` no-op. `opts.NestedVirt` is passed to microsandbox on both
  platforms.
- **Failure.** If `/dev/kvm` is absent or the chmod fails, warn and continue (not fatal): a host
  that cannot nest fails at creation already, and an agent may not use KVM. The warning is the
  signal; a hard usability probe is approach B's job.

### 2. Make enabling nested-virt a recreate trigger

Change `nestedVirtChange` (`internal/sandbox/reconfig/plan.go`) to fire on **any known** live value
that differs from the desired one:

```go
func nestedVirtChange(cfg *msb.SandboxConfig, opts options.RunOptions) (Change, bool) {
    if cfg.NestedVirt == nil { // unknown; never triggers (msb-seam unknown-values rule)
        return Change{}, false
    }
    if *cfg.NestedVirt != opts.NestedVirt {
        return Change{Label: changeLabelNestedVirt, Old: onOff(*cfg.NestedVirt), New: onOff(opts.NestedVirt)}, true
    }
    return Change{}, false
}
```

- Live `false` + desired `true` → recreate (new). Live `true` + desired `false` → recreate
  (unchanged). Live `nil` → no trigger (unchanged).
- No prompt code is added: `ResolveReconfig` already shows the change list in a keep/quit prompt
  when another client is attached and applies it with a warning when alone
  (`specs/vm/reconfig-decision.md`, Change visibility).
- An enable now recreates the VM, destroying it under the same `ensure-vm.lock` and home-volume
  action a disable already does; the home volume is preserved by the existing action rules. This is
  the established recreate contract for every create-time change, not a new rollback path: if the
  replacement create fails — for example the host cannot nest — the VM is gone and the home volume
  survives. Recovery is to re-run with host nesting available or with nesting disabled in the
  effective configuration (the `nested-virt` key and `AGENTS_SANDBOX_NESTED_VIRT`, which overrides
  it); a plain retry with the same setting requests nesting again and fails the same way. An
  enable-only change is no more destructive than the disable
  it mirrors.

## Constraints and invariants

- The unknown-values rule: `cfg.NestedVirt == nil` never triggers a recreate.
- Fingerprint preservation on every `HomeState` rewrite is untouched (this change adds no state).
- The disable path and its existing test stay green.
- The device step runs in the Linux guest, so no code branches on the host platform.

## What's left to the builder

- One device step (`nested_virt.go`), with its exact call site and user (`RootUser`) in
  `SetUpSandbox` — before the restart return and the startup hooks.
- Tests: extend the reconfig plan tests (`nestedVirtChange`) with enable-triggers,
  disable-triggers, equal-no-trigger, and nil-no-trigger; a `vm` test that the step issues
  the chmod as root when `NestedVirt` is set and runs on no boot when it is not; confirm the
  CLI reconfig tests still pass.
- Docs: `docs/sandboxes.md`, `docs/configuration/launcher.md`, `docs/commands.md` currently tell
  the user to `stop --force` and re-run to enable; they change to "prompts to recreate (warns and
  recreates when alone)". A troubleshooting note for "`/dev/kvm` exists but the sandbox user gets
  `EACCES`" if useful.
- Spec updates: `specs/vm/reconfig-decision.md` (the nested-virt trigger is now bidirectional),
  `specs/vm/lifecycle.md` (`setup-sandbox` opens the guest device), and a changelog fragment.
- Remove the dogfood workaround once the launcher handles it: the
  `.agents-sandbox/enable-kvm.sh` root startup hook in the local `agents-sandbox-config` branch.

## Deferred (approach B)

A post-setup probe that opens `/dev/kvm` as `dev` and reports failure, plus a `doctor`/status line,
so a host that advertises nesting but yields no usable device is diagnosed at boot instead of at
the first nested VM. Record it as a follow-up when this lands. The probe would also cover the two
gaps the boot-only step leaves: an attach that reaches a VM whose boot-time setup was interrupted or
whose `chmod` failed never retries it, and an already-running enabled VM from before this change
keeps its old permissions until it next boots. Both are acceptable now because the step is best
effort and the feature predates deployment; the probe is where repair belongs.
