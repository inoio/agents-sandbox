---
description: 'Design spec for #1349 item 2: lock the launch read of secret files against an in-flight seed or learn write and rollback.'
read_if: 'Implementing #1349 item 2; changing prepare.loadEnvFingerprints, LoadEnvAndSecrets call sites, or the per-slug secret coordination lock.'
---

# Lock the launch secret read against in-flight writes (#1349 item 2)

Status: proposed.

## Problem

Automatic writers mutate a slug's `env.secret.yaml` under the per-slug
`secretbinding.LockName` (`learn-apply.lock`): the strict seed holds it across
all secret writes and its rollback, and the learn applier holds it across its
writes. A launch loads the same files through
`prepare.loadEnvFingerprints` → `envsecret.LoadEnvAndSecrets` without taking
that lock. A same-slug launch can therefore load an entry the seed wrote and
later rolled back, persist its fingerprint, and create a VM with that
credential.

The lock serializes cooperating launchers only; it cannot serialize a direct
operator edit, and it cannot serialize another repository that writes through
a symlinked `env.secret.yaml`. Those limits are unchanged.

## Contract

- The launch path that reads secret specs to build the desired VM configuration
  and fingerprints (`prepare.loadEnvFingerprints` and the other launch read that
  feeds VM creation) takes the per-slug lock
  `state.AcquireSlugLock(slug, secretbinding.LockName, onWait)` before reading
  the env/secret files and releases it after the complete `EnvSecrets` and
  `Fingerprints` values are derived.
- It holds the lock only around that read-and-derive step — not across image
  resolution, home-volume work, VM creation, network calls, or interactive
  prompts. The wait notice is `secretbinding.LockWaitNotice(slug)`, shown
  through the same UI path the other launchers use.
- Failure to acquire the lock fails the launch before any state write, home
  change, or VM mutation. There is no unlocked fallback: reading stale or
  in-flight state is the failure this contract prevents.
- The lock is acquired by the launch call site, not inside
  `envsecret.LoadEnvAndSecrets`. Callers that already run under the per-slug
  lock (the seed's offer/preflight code and the learn applier's analysis) must
  be able to call the loader without taking the lock again; flock is not
  reentrant.
- A lookup that is side-effect-free and does not feed VM state or persisted
  fingerprints (the dry-run preview, offer-time declaration reads) stays
  outside this contract.
- A run that seeds and then prepares in the same process must take the two
  locks sequentially: `SeedFromHost` releases its lock before
  `PrepareSandbox` acquires it. No call path may nest the two acquisitions.

## Acceptance

- With a writer holding the slug lock after adding a secret and before a later
  rollback, a concurrent launch waits for the lock; once the writer rolls back
  and releases, the launch sees only the pre-seed secret file and creates no
  VM or fingerprint holding the rolled-back entry.
- If the writer commits and releases, the waiting launch sees the committed
  entry.
- A lock acquisition error fails `PrepareSandbox` before any state or VM
  mutation; every successful or failed path releases the lock.
- A run that seeds and then prepares completes without a self-deadlock or a
  non-reentrant lock error.
- An uncontended launch reads the same env and secrets and produces the same
  fingerprints as before.
