---
description: The startup-hook contract: hooks run before the Docker engine (when present) and the agent
  daemon and never on the agent-daemon restart path, a hook may prompt but must never require a terminal, the
  two-fd interactivity predicate, the streaming-exec requirement for the non-interactive arm, and the
  no-fallback rule.
read_if: Changing runStartupHooks / SetUpSandbox hook handling, the HookInteractive seam, hook
  ordering relative to StartDockerdIfPresent / restartDaemons, or the home-provisioning docs; or
  diagnosing a startup hook that did not run, a Docker command that failed from a hook, or a
  prompting hook that failed without a terminal.
---

# Startup hooks

`home:` `hook: startup` entries run once per VM boot, before the agent session
(`specs/vm/lifecycle.md`). They are declared and provisioned through the home-provisioning path;
this spec covers only their execution contract.

## Contract

- A hook may prompt (password, MFA) but must never *require* a terminal. It runs through the
  interactive PTY attach (`sb.AttachWith`) only when the launcher's stdin **and** stdout are both
  terminals; otherwise it runs through a streaming exec (`sb.ExecStream`) with stdin closed, so a
  prompting hook reads EOF and fails visibly.
- Requiring stdout is deliberate. A redirected or piped run (`agents-sandbox | tee run.log`) falls
  back to the non-interactive path instead of blocking on a prompt the user cannot see; the docs
  state this pitfall.
- The non-interactive arm uses `sb.ExecStream`, never the collected `sb.Exec`. The collected
  response is capped at ~1 MiB, which would misreport a large-output hook as failed.
- A failed attach is a warning and the remaining hooks still run. There is no automatic fallback
  from a failed attach to the exec path: re-running a hook whose side effects may already have
  started is worse than skipping it.
- The terminal predicate takes no `RunOptions`, so `--yes` does not disable hook interactivity:
  interactivity is a property of the terminal, not of the launcher's confirmation mode.
- `--serve-only` runs hooks non-interactively regardless of the terminal. Its stdin is owned by the
  stop watcher (`serveOnlyContext`), so a hook prompt could not reach a reader; `SetUpSandbox`
  suppresses interactivity for it with an explicit guard, not by changing the predicate.
- Ctrl-C during an interactive hook (SIGINT/SIGTERM) cancels the attach, restores the terminal, skips
  the remaining hooks and ends the run with `ExitError{Code: 130}` (128+SIGINT, the shell's
  convention for a signal-ended process), so the cancelled hook does not let this run proceed into
  the agent. Because hooks run only when the VM boots and the VM keeps running, a re-run attaches to
  the booted VM and skips the hooks; stop the VM (`agents-sandbox stop`) to run them again. A plain
  non-interactive run installs no handler and dies on the signal (a wrapping shell reports 130 too).
- Hooks run only when the VM boots (created, recreated, or booted from stopped/crashed), never on
  attach to an already-running VM.
- Hooks run before `detached.StartDockerdIfPresent` and the agent daemon start, so a hook can assume
  neither is running and cannot reach the Docker socket; `StartDockerdIfPresent` no-ops when the
  image has no dockerd, so Docker is conditional. A Docker-dependent hook must daemonize into a new
  session and poll the engine there; polling inline would deadlock the boot, because the engine
  starts only after every hook returns.
- Hooks do not run on the config-restart path: `restartDaemons` restarts only the agent daemon
  (`detached.EnsureDaemon(force=true)`) on a VM that was already running when the reconfiguration
  decision was read, and never re-runs hooks; it never touches dockerd. A VM this run booted is not
  on that path — its startup hooks, `dockerd`, and a fresh daemon start run as on any boot.

## Seam

`options.Seams.HookInteractive func() bool` injects the predicate; nil uses the production default
(`hookInteractiveDefault`, stdin and stdout both terminals). `SetUpSandbox` resolves it once per
boot and threads the resulting bool, so `runStartupHooks` stays pure over a bool; a test that
exercises the hooks injects the seam rather than depending on the ambient TTY.
