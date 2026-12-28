---
description: 'Contract for running dockerd and the agent serve daemon as microsandbox runtime-owned detached jobs (ExecDetached/Job) instead of shell-backgrounded nohup processes; health-probe readiness with Job.Inspect crash detection and Job.Logs on failure, no shell fallback, direct-binary identity for current-generation kill rediscovery that also matches a legacy command-line marker, the running-container idle-stop warning, and the v0.7.11 idle fix that made re-landing safe.'
read_if: 'Working on the VM''s dockerd/agent-serve startup, readiness, or restart in internal/sandbox/detached (with the recipe''s adapters) and internal/sandbox/guest (the account identity), the msb detached-job seam, the agent DaemonProvider daemon command, or the VM idle timeout.'
---

# Detached jobs for dockerd and the agent serve daemon

## Contract

- **Package home.** The launch/readiness recipe and both adapters live in `internal/sandbox/detached`;
  `vm.SetUpSandbox` calls `detached.StartDockerdIfPresent`/`detached.EnsureDaemon`, and `restartDaemons`
  remains the VM setup policy that forces a restart. The guest account identity lives in
  `internal/sandbox/guest`.
- `dockerd` and the agent `serve` daemon are launched as microsandbox **runtime-owned detached jobs** through the
  `internal/sandbox/msb` seam (`Sandbox.ExecDetached` plus a minimal `Job` of `Inspect/Kill/Logs/Close`). The
  runtime owns the process: it survives client disconnect and is inspectable/killable by any later client.
- **No shell fallback.** The previous `nohup … &` backgrounding, `/var/log/dockerd.log` (and agent `*-serve.log`)
  redirects, `pkill -f '… serve'`, and `pkill dockerd` plumbing are removed. The jobs ABI belongs to the pinned SDK,
  whose own capability check is `has_msb_jobs`; an unsupported native bundle surfaces its `unsupported_feature` error,
  and the launcher trusts the pinned SDK plus the force-reinstalled private runtime rather than probing for or
  degrading to a shell path.
- **Readiness is health-probe based**, not `Job.Wait`: `GET /_ping` over the default Docker Unix socket for dockerd
  (through the guest helper's `http` verb, 2xx healthy, missing socket/daemon unhealthy, each fresh-start request
  budgeted to the configured readiness window and each probe context bounded by that window), and the agent health
  endpoint for the daemon. Each poll iteration consults `Job.Inspect` and fails fast (structured failure naming the
  exit code) when the process has exited (`JobInfo.ExitCode != nil`). On timeout it embeds a `Job.Logs` tail
  (`tail=100`, as the runtime interprets the unit) and the last health-probe detail instead of a logfile read.
- **No live log streaming.** `JobLogQuery.Follow` is deliberately unused; verbose behaviour is unchanged (the daemon's
  per-poll detail is still logged) and job logs are read only on failure/timeout.
- **Idempotency is health-probe based, with a direct-binary identity.** A healthy dockerd/daemon is left running; a
  dockerd reuse pre-check retries a timed-out `GET /_ping` at a 2 s per-probe bound within the readiness window,
  deriving one deadline context for both the request and the retry wait so no probe starts after the window expires (a
  connection or HTTP-status failure confirms the engine is unhealthy and replaces immediately), so a transient slow
  answer does not kill a working engine. When the readiness window expires (including when the deadline ends an
  in-flight probe), the probe is inconclusive: the pre-check returns an error and leaves the running engine untouched
  rather than treating a consistently slow engine as unhealthy; caller cancellation surfaces the context error instead
  of replacing the engine. A helper usage error (exit 2, `guesthelper.ErrUsage` — a retained VM's older
  `filesystem` helper rejecting `--unix-socket`) refuses the pre-check with recreation guidance before the engine is
  stopped or replaced. Before (re)starting, any live job belonging to the helper is killed first. The jobs ABI exposes no labels — `JobInfo` carries
  the id, the recorded command, and the process state, nothing naming a helper — so identity is the launched binary: a
  helper launches directly as `<binary> <args…>`, and rediscovery matches `JobInfo.Command[0]` against the helper's
  launch or legacy binary (the default `ListJobs` → `GetJob(id)` → `Kill`). `Kill` only
  queues the signal, so after a successful one the launcher polls `Job.Inspect` until the job reports its exit, for at
  most 10s, before launching: the health probe asks the service rather than the launched job, and a dying helper would
  answer it (#1505). A job still running after that bound is reported and the launch proceeds. Matching the binary rather than the full
  argument list is what makes a helper left behind by an older launcher killable after a flag/log-format change; matching
  the full binary+args missed it and the fresh helper then raced it for the socket/port, surfacing as "exited before
  becoming ready" (#343). Listing is the default, not `WithAllJobs`: the default returns only the current runtime
  generation's **active** jobs, while `WithAllJobs` also returns retained **terminal** records — finished jobs, including
  ones an earlier boot left behind, whose owning runtime is gone — which can never be killed and so only flood every
  restart with spurious failures. A `Job.Kill` the runtime answers with `job_not_running` is the desired end state, not a
  failure: the job already finished, or it belongs to an earlier runtime generation (the SDK reports the boot-id mismatch
  with that same code), and that case is logged as an already-stopped note.
- **Legacy marker.** A release before direct launching launched every helper as
  `env AGENTS_SANDBOX_DETACHED_JOB=<dockerd|agent-daemon> <binary> <args…>` (`env` execs the helper, so the process, exit
  code, and logs stayed the helper's). The matcher still recognizes that marker at `Command[0:2]`, so a job left by that
  release is killed instead of racing the fresh one. The marker is why `env` remains a *matching* shape only, not a
  launch requirement. The match is exactly the equivalence, no wider: a command matches only when `argv[0]` is the
  helper's binary, or when the first two arguments are the marker, so an unrelated `containerd`, a path to the binary,
  or a shell command naming it is not a helper. `TestDetachedHelperBinaryMatchScope` pins that scope.
- **Rollback to a pre-direct launcher.** The reverse of the legacy-marker compatibility is not symmetric: an older
  launcher's matcher sees a direct `dockerd-rootless.sh` job neither as the marker shape nor as its `dockerd` legacy
  binary, so it cannot kill it. Its health pre-check normally reuses the running engine; only a downgrade onto an
  unhealthy engine can leave the old job competing for the socket and runtime directory. This is accepted for the same
  reason as the pre-jobs rollout above — VMs are ephemeral and a stop/start relaunches the engine — rather than
  reintroducing `env` as a launch path solely for a downgrade case. The gap is also narrow: a cross-line downgrade is
  deterministically refused by the home/root state schema
  (`specs/release/self-upgrade-channels.md`, "Downgrade"), so it is reachable only from an unreleased 0.8 canary built
  before direct launching.
- **One daemon per VM, so the daemon's binary needs no agent.** Project VMs are named and labelled per
  `(slug, agent)` (`specs/identity/artifact-naming.md`), so a VM hosts exactly one agent's serve daemon. Matching that
  daemon by its own agent binary (the launch `argv[0]`) is therefore unambiguous: `killJobs` only ever lists that VM's
  jobs, and another agent's helper cannot be present. The legacy `agent-daemon` marker still matches old jobs; it is
  not what distinguishes agents.
- **No persisted job state.** Jobs die with the VM, so a stopped/restarted VM re-launches both on the next boot. There
  are no job IDs in `state.yaml` and no cross-boot rediscovery: an earlier generation's job survives only as a terminal
  record in the runtime's store, cannot be removed through the SDK, and is ignored rather than reaped — which is why kill
  rediscovery stays on the default `ListJobs`.
- **Rollout from a pre-jobs runtime.** A VM still running from before the jobs change holds `nohup`-started processes the
  job matcher cannot see (they are not jobs, so no marker or binary matches them); a config-change restart against such
  a live VM cannot kill them, so the fresh job fails to bind (`:4096`/the socket) and surfaces a structured failure or
  timeout. This is accepted rather than mitigated with legacy `pkill` cleanup (the no-fallback rule): VMs are ephemeral,
  and a stop/start relaunches both as jobs.
- **The Docker engine job is rootless.** It launches `dockerd-rootless.sh` as `dev` with
  `XDG_RUNTIME_DIR=/run/agents-sandbox/docker`; a helper left by an older launcher matches by the `dockerd` binary (or
  its legacy marker), so a rootful engine is killed. Before each launch, as root,
  `prepareRootlessDockerd` fails with a `--rebuild` hint when the image has `dockerd` but no `dockerd-rootless.sh`
  (never a rootful fallback), then fails when `/dev/net/tun` is missing, creates the `dev`-owned runtime directory (`0700`) and data root `/var/lib/agents-sandbox/docker`, and links
  `/var/run/docker.sock` to the rootless socket, so clients and the launcher's Docker API probes need no
  `DOCKER_HOST`. The probes go through the bundled guest helper's `http --unix-socket /var/run/docker.sock`, never
  the guest `docker` CLI. It leaves the device modes to the runtime's guest agent, which sets `/dev/net/tun` and
  `/dev/fuse` to `0666` on every boot. See `adr/0002-rootless-docker-engine.md`.
- **Engine teardown keeps residue cleanup.** Killing the engine job tears down rootlesskit and dockerd, but a
  `containerd` or `slirp4netns` helper and the runtime directory's sockets, pid files, and state may survive. Before a
  restart the launcher kills those two by scanning `/proc` with the shell's `kill` builtin (no `pkill`), then empties the
  runtime directory through the sandbox filesystem API (no `find`), so a custom base needs neither. A failure in the
  kill step returns before the directory is emptied; the cleanup is best-effort and the readiness probe decides. Like
  the replaced `find -delete` traversal, a directory-emptying failure on one entry does not stop the others, and all
  removal failures are joined for the verbose note, so one stubborn entry cannot preserve the rest of the residue. The
  job kill owns the engine itself.
- **dockerd's arguments.** The request is built as arguments (`dockerdArgs`) and passed to `ExecDetached`, not as a
  shell string: `--config-file /etc/docker/daemon.json` when the image has that file, `--data-root`, and the storage
  driver. The default driver is `fuse-overlayfs` when `guestSupportsFuseOverlayfs` passes (the `fuse-overlayfs` binary
  and a `/dev/fuse` usable by `dev`), otherwise `vfs`. It keeps the #287 rule: a flag is dropped when the image's
  `daemon.json` already sets that key (`storage-driver`, `data-root`), and the start fails when the file sets any driver
  other than those two.
- **Agent command shape.** `agent.DaemonProvider` exposes a structured `DaemonCommand{Binary, Args}` for the detached
  launch and a typed `DaemonHealthRequest()`/`DaemonHealthParse` probe; it no longer exposes shell start/kill strings or
  a log path. The health request has no fail-on-status flag, so `DaemonHealthParse` still receives the response body on
  an HTTP error status; the readiness loop, timeout, and verbose diagnostics are unchanged. Serve-only binds
  `0.0.0.0` (loopback `127.0.0.1` otherwise) so the host's published-port forwarder reaches the guest.
- **Guest tools.** The daemon agents declare no in-VM runtime tools on current images: health, directory-load, worktree,
  notify, and Docker API probe requests run through the bundled `agents-sandbox-guest` helper, and `nohup`/`pkill` are
  no longer daemon runtime prerequisites, since the job owns start/stop. On a retained pre-upgrade VM (including
  `--no-rebuild` images) whose image predates the helper, `guesthelper` falls back to the legacy direct-argv `curl`
  path (curl was verified in every pre-helper runner image), including `--unix-socket` for the Docker probes, so the
  health pre-check keeps a healthy daemon running instead of killing it.
- `restartDaemons` backs the in-place daemon restart for config changes and live env updates (`finishInPlaceRestart`),
  forcing a restart via `detached.EnsureDaemon(…, force=true)` even when the current daemon is healthy because the change
  must be picked up by a fresh process. `SetUpSandbox` reaches it only for a VM that was already running when the
  reconfiguration decision was read (or a connected VM whose pending env record owes the restart); a VM this run booted
  takes the boot path instead. The boot pipeline's own forced restart — for example a connected VM carrying a pending
  mount record with `restart` requested, once provisioning succeeded — calls `EnsureDaemon(…, force=true)` directly
  (`specs/vm/reconfig-decision.md`).

## Idle timeout (why re-landing is safe)

- **Reverted at microsandbox v0.7.8** because a detached job was counted in the aggregate the heartbeat exposed
  (`active_exec_sessions = sessions + detached_sessions`) and the idle monitor treated `active_exec_sessions > 0` as
  never-idle, so a quiet dockerd/serve job permanently suppressed `idle_timeout`.
- **Fixed in microsandbox v0.7.11 (#1923, "allow detached jobs to idle", fixes #1866).** The idle monitor no longer
  short-circuits on `active_exec_sessions > 0`; attached and detached exec sessions are counted separately host-side
  (`RelayIdleState`). A detached job's *existence* does not reset the idle timer, while new job output still does. The
  launcher therefore needs no idle-exempt marker or flag: it just launches the jobs.
- Verify on a KVM host: a quiet dockerd job lets the VM idle-stop; a busy job keeps it alive.
- **The idle stop also stops running containers.** A container the user left running under `--docker` is stopped with the
  VM; its definition survives in the guest's Docker state, so `docker start` resumes it after the next connect. This is
  the accepted cost of the idle fix, not a keepalive. The launcher makes it non-surprising by warning on the last-client
  detach when `GET /containers/json?all=false` over the Docker Unix socket lists containers; the guest helper counts
  the JSON array inside the VM and returns only the count (`http --json-array-count`), so container summaries never
  cross to the host, and the reaper never runs `docker ps`. The probe runs on every last-client detach rather than
  being gated on the resolved docker option: a project Dockerfile can enable docker in the image (a final-stage marker
  or a managed docker base, `specs/runner-image/image-composition.md`) with no config, so the config value cannot
  decide whether the VM can hold containers. It self-guards instead — a VM without docker fails the socket request,
  and a docker API or JSON error is equally silent, so either contributes nothing; only a held sandbox is skipped. The
  probe uses its own short-lived context rather than the caller's: on the serve-only exit path the caller's context is
  already canceled, and the SDK aborts `Exec` on a canceled context, which would silently drop the warning.
- **The keeper holds the VM with `Touch`.** `keepVMAlive` (the directory-load wait, and `runServeOnly`) no
  longer starts a silent `sleep` exec session on the assumption that `active_exec_sessions > 0` suppresses the idle
  timer — the aggregate v0.7.11 changed. It uses the shared keeper in `internal/sandbox/keepalive`, which calls the
  SDK's `Touch` keepalive (`SandboxActivity`); cadence, first-touch, and error semantics are in
  `specs/vm/startup-keepalive.md`.

## Verification

- Unit tests drive the seam through the msb mocks (`MockSandbox`/`MockJob`) and assert the binary match (including a
  stale helper whose recorded arguments predate the current release, a legacy marked one, and a marker-less one), the
  kill, crash, and timeout branches, the already-stopped tolerance, the current-generation listing (no `WithAllJobs`),
  the running-container warning, and both callers' direct launch shape.
- `TestJobsRoundTrip` (`internal/sandbox/msb/jobs_msb_test.go`, `msb` tag) exercises the real adapters
  against a live VM, including the direct launch shape the matcher depends on (`JobInfo.Command` recorded verbatim).
  Live dockerd/daemon and the idle behaviour above are manual: a KVM host with a runner image
  containing dockerd and opencode2.
