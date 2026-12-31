---
description: 'The home-hook contract: startup/docker/ready boot phases, per-phase order and target sorting, boot-scoped execution including owed boot-setup and pending-mount retry, blocking hook attach/stream rules, detached runtime-owned hook jobs, and the HookInteractive seam.'
read_if: 'Changing runHooksInPhase / runBootPipeline / SetUpSandbox hook handling, hook phases or ordering, detached hook launch, the HookInteractive seam, or the home-provisioning docs; or diagnosing a hook that did not run, ordering, a Docker-dependent hook, or a prompting hook that failed without a terminal.'
---

# Home hooks

`home:` entries with a `hook:` run on VM boot and when a connected VM carrying an owed host-side boot-setup
record or a pending live-mount record reruns boot-scoped setup to discharge that obligation (`specs/vm/lifecycle.md`).
They are declared and provisioned through the home-provisioning path; home files themselves are written once per VM
start (`specs/vm/lifecycle.md`, `setup-sandbox`), and a provisioning failure on a boot-scoped run aborts setup before
the hook pipeline, while an ordinary connect keeps the non-fatal warning
(`docs/configuration/home-provisioning.md`, `specs/vm/lifecycle.md`). This spec covers their declaration, ordering,
and execution contract.

## Declaration and ordering

- `hook` is `startup`, `docker`, or `ready`; any other non-empty value is a parse error.
- `detached` (bool, default false) and `order` (integer, default 0; JSON-family values decode exact
  integers in `[-2^63, 2^64-1]`, and `order` must fit the signed `int` range `[-2^63, 2^63-1]`,
  rejecting floats) are valid only with `hook`; otherwise parsing fails. Invalid types fail parsing too.
- Effective sort key in `homeconfig.BuildHooks`: `(phase rank startup < docker < ready, order,
  resolved VM target path)`. Ties use the target path, so manifests without `order` keep their
  existing target-path order; `order` never crosses phases. A constructed `HookSpec` with an empty
  `Phase` is treated as `startup`.
- The project-trust home-manifest projection includes `detached` and `order` only when set, so an
  existing approval stays valid and enabling either changes the projection.

## Boot placement

`vm.SetUpSandbox` calls `runBootPipeline` after provisioning, provenance, the initial pending-record
ownership guard, and the restart guard. Boot-scoped setup is `bootScoped := boot.Booted() || pending.Kind == LiveModifyMounts || bootSetupOwed`,
where `bootSetupOwed` is the host-side boot-setup obligation record. `ensure-vm` re-reads the live VM status at the
transition and writes that obligation before a creation or start (a launcher killed between the transition and setup
leaves it); `SetUpSandbox` claims it with a fresh
ownership token under the lock and clears it token-checked only after ready hooks succeed with an active context.
A connected VM carrying the obligation prints one line saying the owed boot setup reruns and runs the full boot
pipeline; an ordinary connect without it runs no hooks. A provisioning failure on any boot-scoped run fails setup
before provenance, hooks, dockerd, and the daemon and leaves the obligation owed for the next run.
A boot-scoped run holds the per-key `boot-setup.lock` from before it forgets or rewrites the home files
through its ready hooks (`specs/vm/lifecycle.md`). A second boot-scoped run waits interruptibly while the
lock is held, printing one notice that it waits; once it acquires the lock it rewrites the home files and
runs its own boot setup, so a detached hook may run twice (accepted). A run that did not boot the VM re-checks
its pending record's ownership under the per-project lock before it forgets or rewrites the home files: a
superseded run writes nothing, then drops the stale record at the post-provisioning ownership check and skips the
hook phases; a run whose provisioning was skipped because it was superseded never discharges the boot-setup
obligation (the token stays, so the next run reruns the boot setup). A run that booted the VM still owes its boot
setup even when its pending record was replaced. An ordinary connect takes no boot-setup lock and does not wait on
it. Every return from `SetUpSandbox`, including an interrupted hook's `ExitError{Code: 130}`, releases the lock and
keeps the owed record
until completion; a hard process exit drops the flock and leaves the owed record for the next run.

After the startup phase, the pipeline rechecks pending-record ownership before Docker startup and
the `docker` phase: a lost, replaced, or unreadable record (or missing check) clears the restart
request and skips the pending-record `docker` and `ready` phases and completion; a launch that
booted the VM (created or started) keeps those boot phases even when its pending record is lost or
replaced, while a connected launch whose provisioning was skipped because it was superseded yields
them and never discharges the boot-setup obligation (the token stays, so the next run reruns the boot
setup); `pending.Kind == LiveModifyNone` has no ownership requirement and runs the phase unchanged.
After the hooks and Docker startup, it rechecks ownership again before a forced daemon restart or
the `ready` phase.

1. `startup` hooks run before `detached.StartDockerdIfPresent`.
2. `detached.StartDockerdIfPresent` returns whether the image contains `dockerd` plus any startup
   error. A startup error aborts setup as `docker startup: …`; no `docker` or `ready` hook runs.
   If the image has no `dockerd` (false, nil), the `docker` phase still runs: every
   `docker`-phase hook is warned first, then the phase runs, with each warning
   `docker hook <target>: the runner image has no Docker engine; running it anyway`.
3. `docker` hooks run after the engine is healthy and before `detached.EnsureDaemon`.
4. `detached.EnsureDaemon` starts or checks the agent daemon (no-op for daemonless agents); its
   failure aborts setup before any `ready` hook and leaves the owed boot-setup record set. A connected VM carrying
   a pending mount record or boot-setup obligation with `restart` set forces `EnsureDaemon(force=true)`, so the
   restarted VM starts a fresh daemon with the new mounts visible.
5. `ready` hooks run after the daemon is healthy (or the daemonless no-op) and before
   `ResolveTarget` and attach. The ready phase rechecks ownership before running the hooks and
   completes the pending records only when the parent context is still active (a boot-scoped
   provisioning failure aborts before the pipeline); a canceled ready hook returns `ctx.Err()` and
   retains the records for the next launch. A launch that booted the VM still runs the ready hooks
   after losing its pending record, but does not complete that pending record.

All hook phases, including detached hooks, are gated on `bootScoped := boot.Booted() || pending.Kind == LiveModifyMounts || bootSetupOwed`:
connecting to an already-running VM runs none unless it carries a pending live-mount record or the owed
boot-setup record, in which case it reruns the boot-scoped setup (startup hooks, Docker hooks, daemon setup —
forced when `restart` is set — and ready hooks) to discharge that obligation. The config-restart path is
`restart && !boot.Booted() && pending.Kind != LiveModifyMounts && !bootSetupOwed`; it returns before the
pipeline and calls `restartDaemons`, which restarts only the agent daemon and never reruns hooks or touches
dockerd. A VM this run booted or carrying a pending mount record or boot-setup obligation is not on that
path; it runs the boot pipeline even when a restart was planned.

## Blocking hooks

- A blocking hook (default, `detached` false) runs through interactive PTY attach (`sb.AttachWith`)
  only when the launcher's stdin and stdout are both terminals and `--serve-only` is off; otherwise
  it runs through `sb.ExecStream` with stdin closed, so a prompting hook reads EOF and fails
  visibly. Requiring stdout keeps `agents-sandbox | tee log` non-interactive rather than blocking on
  an unseen prompt. `--yes` does not change interactivity.
- The non-interactive arm uses `sb.ExecStream`, never collected `sb.Exec`. The collected response is
  capped at ~1 MiB, which would misreport a large-output hook as failed. Output goes verbatim to the
  session streams; the retained stderr tail caps the failure warning at the last 8 KiB.
- A hook runs with `HOME` set (`/home/dev` as `dev`, `/root` as root), executes its target directly
  when it has a shebang, and falls back to `/bin/sh <target>` otherwise.
- A failed attach, launch, stream, or non-zero exit warns and later hooks still run. There is no
  automatic fallback from a failed attach to the exec path: re-running a hook whose side effects may
  have already started is worse than skipping it.
- Log and warning text names the phase: `running <phase> hook <target> (as <user>, via <command>)`,
  `<phase> hook <target> failed: …`, and `<phase> hook <target> interrupted`; `startup` retains the
  existing wording.
- Ctrl-C/SIGINT or SIGTERM during an interactive blocking hook cancels the attach, restores the
  terminal, resets guest-TUI emulator modes on abnormal end, warns, and returns true from the phase
  runner; `SetUpSandbox` returns `ExitError{Code: 130}` (128+SIGINT), skipping the rest of that
  phase, later phases, and attach. Daemon start is skipped only when the interrupt happens in
  `startup` or `docker`; interrupting a `ready` hook leaves the already-started daemon running and
  skips the remaining `ready` hooks and attach. An interrupted hook or daemon/dockerd failure on a boot-scoped run
  retains the owed boot-setup record, so the next launch reruns the boot-scoped setup — including hooks — even on
  the already-running VM (running `agents-sandbox stop` and starting again also reruns them explicitly). A
  non-interactive run installs no handler and dies on the signal (a wrapping shell reports 130 too). A plain
  cancelled run context is not reported as a user interrupt; when it cancels a boot-scoped ready hook, the phase
  returns `ctx.Err()` and retains the records for the next launch's boot-scoped retry.

## Detached hooks

- A detached hook launches in its declared phase through `sb.ExecDetached`, with the same command
  shape, user (`dev`, or root with `root: true`), and `HOME` as a blocking hook. `JobSpec.StdinNull`
  is true: `msb.jobExecOptions` appends `WithExecStdinNull()` after the exec options, overriding the
  SDK retained-stdin-pipe default and any `StdinPipe` request, so the job cannot wait on input.
- Detached hooks never attach a terminal and never use `sb.ExecStream`, regardless of the
  interactivity setting. They never wait for readiness, inspect the job, restart it, or kill it; a
  detached hook therefore has no readiness ordering behind it.
- The launcher logs `starting detached <phase> hook <target> (as <user>, via <command>)`, closes the
  returned job handle after a successful launch, and returns. A launch error warns `detached <phase>
  hook <target> failed: <err>` and later hooks and phases continue. A close error is verbose
  (`closing detached <phase> hook <target> handle failed: <err>`) and non-fatal.
- The runtime owns the process: it survives setup, is inspectable, log-readable, and killable
  through the jobs ABI by later clients (the user-facing surface is the `jobs` follow-up), dies with
  the VM, and is launched again on the next boot. No job ID is persisted and no new job label is
  added. The script stays in the foreground and should `exec` its process instead of daemonizing.
  A boot-scoped retry (a second boot-owing run after waiting on `boot-setup.lock`, a pending-mount
  retry, or an owed boot-setup retry) launches detached hooks again, so a still-running detached hook may run twice;
  accepted.
- Idle behavior is unchanged from `specs/vm/detached-jobs.md`: a quiet job does not suppress
  idle-stop; job output resets the idle timer.

## Seam

`options.Seams.HookInteractive func() bool` injects the interactivity predicate for blocking hooks;
detached hooks ignore it. Nil uses `hookInteractiveDefault` (stdin and stdout both terminals).
`SetUpSandbox` resolves it once for every boot-scoped run — a VM this run booted or started, or a
connected VM carrying a pending mount record or the owed boot-setup record — and threads the resulting bool through
`runHooksInPhase`; a connected VM that runs no hooks leaves it false, and `--serve-only` forces it
false. Tests inject the seam rather than depending on the ambient terminal.
