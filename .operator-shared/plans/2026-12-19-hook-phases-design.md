---
description: 'Design for home-hook boot phases (`startup`, `docker`, `ready`), the `detached` long-lived job flag, and explicit `order` within a phase for #147.'
read_if: 'Planning or reviewing #147 hook phases, `hook: startup|docker|ready`, `detached: true`, hook `order`, or hook ordering in `SetUpSandbox`.'
---

# Hook boot phases, detached hooks, and ordering (#147)

Date: 2026-12-19

## Intent

Home hooks currently have one kind, `hook: startup`, and one fixed boot position: before the
Docker engine and the agent daemon. A hook that needs Docker must daemonize itself and poll
`docker info` in a background session; a hook that must outlive boot must do the same with
`setsid -f` and a log file, after which the launcher cannot tell whether it is alive or read its
output. Hook order is deterministic only through the provisioned VM path.

Give hooks three orthogonal controls:

- `hook:` selects the boot phase.
- `detached: true` selects launcher-owned detached job execution for that hook.
- `order:` explicitly orders hooks within their phase.

## Approaches

1. **Timing only.** Add `hook: docker` and `hook: ready` and keep long-lived hooks on the `setsid`
   workaround. Solves Docker and agent-ready timing, not supervised long-lived processes.
2. **Service mode only.** Add `hook: service` as a detached job and keep hooks strictly pre-Docker.
   Solves long-lived processes, leaves the Docker poll recipe and no place for agent-ready hooks.
3. **Orthogonal axes (chosen).** Keep `hook:` for the boot phase, add a boolean `detached` flag for
   runtime-owned job execution, and add an integer `order` within a phase. `hook: service`, a
   `daemon` flag, and an `after:` modifier were considered and rejected as names: `service` couples
   process lifetime to timing, `daemon` describes self-daemonizing scripts (the opposite contract),
   and named phases keep the flat mapping without a timing modifier.

## Goals

- Hooks can run before Docker (`startup`), after dockerd is ready (`docker`), or after the agent
  daemon is ready and before harness attach (`ready`).
- A long-lived hook is launched as a microsandbox runtime-owned detached job, without the script
  backgrounding itself.
- Hook order is explicit when needed and deterministic when not: phase, then `order`, then VM
  target path.
- Existing `hook: startup` manifests keep their behavior and approval projection.

## Non-goals

- Interactive attach, stdin writing, or detach-after-ready for detached hooks; a prompting service
  uses a preceding blocking hook to obtain and persist credentials.
- A readiness probe for detached hooks; the launcher returns once the job is created.
- Auto-restart, persisted job IDs, or a new job label; jobs die with the VM and hooks run per boot.
- A user-facing jobs CLI (#148 remains the observability follow-up).
- Running hooks on the config-restart path or on attach to an already-running VM.

## Contract

### Configuration

`home:` entry mappings accept two additional optional keys alongside `hook`:

```yaml
home:
  .vpn/connect.sh:
    source: vpn/connect.sh
    hook: startup          # startup | docker | ready
    detached: true         # optional; requires hook
    order: 10              # optional integer; requires hook, default 0
    root: true
```

- `hook` is `startup`, `docker`, or `ready`; any other non-empty value is a parse error.
- `detached` defaults to `false`. It is valid only on an entry with a `hook`; `true` launches the
  hook as a runtime-owned detached job instead of a blocking hook.
- `order` defaults to `0`, is an integer (including whole JSON numbers), is valid only on an entry
  with a `hook`, and sorts ascending within a phase.
- Effective sort key: `(phase rank: startup < docker < ready, order, resolved VM target path)`.
  `order` cannot move a hook across phases.
- The project-trust manifest projection includes `detached` and `order` only when set, so existing
  approvals stay valid but turning either on requires re-approval.

### Boot phases

Boot path in `vm.SetUpSandbox`:

1. `startup` hooks run after provisioning and provenance, before dockerd.
2. `detached.StartDockerdIfPresent` runs. It returns whether the image contains `dockerd`.
3. `docker` hooks run after the engine is healthy and before the agent daemon. When Docker is off,
   the phase still runs and each docker hook warns that the image has no Docker engine. When
   dockerd startup fails, setup aborts and no docker hook runs.
4. `detached.EnsureDaemon` runs (no-op for daemonless agents).
5. `ready` hooks run after the daemon is healthy (or the daemonless no-op) and before
   `ResolveTarget` and attach.
6. `ResolveTarget` and the attach stage follow unchanged.

Hooks run only on a VM boot (`boot.Booted()`), never on connect to an already-running VM and never
on the config-restart path, and that gate applies to every phase including detached hooks. A failing
hook is a warning and later hooks still run. Ctrl-C during an interactive blocking hook at any phase
skips the rest of that phase, the later phases, and the daemon/attach, returning
`ExitError{Code: 130}`.

### Blocking hooks

A non-detached hook keeps today's contract: interactive PTY attach when the launcher's stdin and
stdout are both terminals and `--serve-only` is off; otherwise streaming exec with stdin closed.
No fallback from failed attach to exec; failures warn; `HookInteractive` remains the test seam.
Log and warning text names the phase (`startup hook …`, `docker hook …`, `ready hook …`).

### Detached hooks

- Launched in their declared phase through `sb.ExecDetached` with the same command shape as a
  blocking hook (shebang target directly, otherwise `/bin/sh <target>`), the same user (`dev`, or
  `root` with `root: true`), the same `HOME` (`/home/dev` or `/root`), and stdin closed via
  `JobSpec.StdinNull` so the job cannot wait on input.
- The launcher logs the start, closes its job handle after a successful launch, and returns without
  inspecting, waiting for readiness, restarting, or killing the job. A launch error is a warning and
  later hooks/phases continue.
- Detached hooks never attach a terminal or use streaming exec, regardless of interactivity.
- The runtime owns the process: it survives the hook's return, is inspectable/killable/log-readable
  by later clients through the jobs ABI, dies with the VM, and is relaunched on the next boot.
  Logs are retained by the runtime rather than a `/tmp` redirect. Idle behavior is the runtime's:
  quiet jobs do not suppress idle-stop; job output resets the idle timer.
- The script stays in the foreground and should `exec` its process; the launcher owns detachment.

## Consequences

- Docker preload and Compose-style hooks become ordinary `hook: docker` scripts; the poll recipe and
  `setsid` wrapper leave the docs.
- VPN/tunnel hooks become `hook: detached: true` foreground scripts.
- The Copilot credential example becomes a `hook: ready` script that runs after the daemon is
  healthy.
- #148's jobs command can list and inspect detached hook jobs without new launcher-side state.
