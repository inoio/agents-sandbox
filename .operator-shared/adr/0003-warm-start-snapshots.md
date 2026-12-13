---
description: 'Decision to keep cold-booting project VMs instead of adopting microsandbox snapshots/fork/restore (#915) — a per-agent disk baseline is not worth it (spawn ≈ cold boot; a disk snapshot carries only the cached image''s root diff), full resume cannot capture a prepared VM (dockerd and the agent daemon are managed jobs) and is geometry-locked anyway, and re-applying the run''s secrets needs a VM restart. Records the measured cold path and the conditions that would reopen the decision.'
read_if: 'Considering warm-starting project VMs from microsandbox snapshots/fork/restore, or a pause/resume/kept-VM hot path; changing ensure-vm/setup-sandbox startup; or asking why agents-sandbox does not snapshot project VMs.'
---

# Keep cold-booting project VMs instead of warm-starting from snapshots

Date: 2026-11-30. Issue #915.

Status: Accepted.

## Context

Every project VM boots cold: `ensure-vm` creates it, then `setup-sandbox` provisions config, starts
dockerd, and starts the agent daemon, waiting for readiness. The microsandbox SDK can capture a
prepared sandbox and spawn from it (`Sandbox.Snapshot`, `Checkpoint`, `Group.SpawnSandbox`, `Fork`,
`RestoreSandbox`), and `guides/msb-sdk-integration.md` §1.1 called a per-agent prepared baseline "the
largest untapped win".

A host spike (SDK 0.8.3, msb; opencode2 runner image without a Docker engine) measured the four
questions the SDK reading left open: the cold-path latency split, whether a spawned child carries the
launcher's mounts, whether the run's secrets can be re-applied after spawn, and whether full-snapshot
resume is usable.

## Options

1. **Disk baseline per (agent, image)** — capture a prepared sandbox once, spawn each project VM from
   it. Cheap to store, no geometry constraint.
2. **Full-snapshot warm resume** — resume captured memory and processes, skipping dockerd and daemon
   start. The largest nominal saving.
3. **Fork the prepared VM per worktree/session** — copy-on-write children of a warm parent.
4. **Reject/defer** — keep the cold path, revisit only if a mechanism changes.

## Decision

Option 4.

- **A disk baseline buys nothing.** The runner image is already cached in msb, and a disk snapshot
  carries only the root-disk diff (1.5 MB observed) — the image contents it was built from. A spawn
  (0.87s) is no faster than a cold boot from the cached image (`ensure-vm`'s VM create is 0.7s), and it
  still must start dockerd and the daemon. Capture adds 0.47s and a new artifact kind the prune
  liveness rules do not know (`specs/vm/lifecycle.md` Liveness).
- **Full resume cannot capture the state it would need to skip.** `dockerd` and the agent daemon are
  runtime-managed detached jobs (`ExecDetached`; `specs/vm/detached-jobs.md`), and the runtime refuses
  full capture and fork "while managed jobs are active". A *prepared* VM is therefore not
  full-capturable. Separately, a full snapshot restores only at its captured CPU/memory geometry,
  which per-project sizing varies, so it could not serve as a general path. Where it does work (a
  plain non-job process resumes; a spawned child showed the captured process), capture (5.8s) and
  resume (2.9s) are not cheaper than the 7.3s cold path, and no reusable baseline of the launcher's
  prepared state can be captured anyway.
- **Re-applying the run's secrets needs a VM restart.** Secrets are create-only (`WithSecrets` is a
  `SandboxOption`; `RestoreConfig` has no secrets field). `msb modify --secret` on a spawned VM is
  refused — enabling interception is restart-backed — and `--restart` discards the warm state.
- **Mounts are a non-issue.** A spawned child re-supplies `/home/dev` and `/workspace` and shares the
  project's existing *named* home volume (same source, no per-child copy), so mounts never blocked it.
- **The cold path is small.** A cold run is ~7.3s: preflight/home ~1.5s, VM create 0.7s, provisioning
  ~2.7s (#984), daemon start ~2.2s. The dockerd 30s / daemon 60s readiness ceilings are upper bounds,
  not costs; the spike's opencode2 image has no dockerd at all.

Even a slow dockerd start would not reopen this: a disk baseline boots fresh (dockerd still starts),
and full resume is blocked by managed jobs.

## Consequences

- `ensure-vm`/`setup-sandbox` keep the cold-boot path; no baseline artifact, GC, or staleness handling
  is added.
- Reopen only if microsandbox can capture managed jobs, lift the full-resume geometry requirement, or
  make a disk restore meaningfully faster than a cached-image boot. A pause/resume or kept-VM hot path
  (`specs/vm/idle-timeout.md`) is a different mechanism and is not settled here.
- Not measured: the dockerd start on a docker-enabled project image (the spike's image had none), and
  the fork path for per-worktree sessions (fork shares full capture's managed-job restriction).
- #984 covers the provisioning cost found alongside this; it is separate from this decision.
