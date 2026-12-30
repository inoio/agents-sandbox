---
description: 'Design spec for #1349 item 3: conditional forward writes and removals of env.secret.yaml that refuse to overwrite a competing direct edit.'
read_if: 'Implementing #1349 item 3; changing envsecret EditSecretSpec, WriteSecretSpec, RemoveSecretSpec, writeSecretDocument, or their callers in firstrun and learnapply.'
---

# Conditional secret-file writes (#1349 item 3)

Status: proposed.

## Problem

`envsecret.EditSecretSpec` (and therefore `WriteSecretSpec`) and
`envsecret.RemoveSecretSpec` read the whole `env.secret.yaml`, edit it in
memory, and atomically rename the result into place. A direct operator save
between the read and the rename is silently lost. The per-slug slug lock
serializes cooperating launchers only; the direct editor does not take it.
The seed's snapshot comparison prevents a rollback from overwriting a later
edit, but it does not protect the forward write itself.

## Contract

- Every secret-file operation that installs bytes compares the target against
  the version it parsed immediately before installing them. The version is the
  link-resolved target identity plus existence and exact bytes — not mtime or
  size. An absent file and an empty file are different versions.
- If the target no longer matches the parsed version — changed bytes (whether
  written, created, deleted, replaced, or retargeted through a symlink) — the
  operation aborts with a typed conflict error (`envsecret.ErrSecretFileChanged`)
  before the rename. The error names the file and env-var name, never a secret
  value. The on-disk file is left exactly as the competing writer saved it, the
  mode is not changed, and `projectguard.Accept` is not called.
- The conflict check covers both additions/replacements and removals. A no-op
  removal (the key is absent and no bytes are installed) writes nothing and
  needs no conflict check.
- On conflict, `EditSecretSpec` returns no installed edit; it must not be
  reported as `atomicwrite.ErrInstalled`. The existing `ErrInstalled` contract
  — rename happened but durability confirmation failed — is unchanged.
- The envsecret writer does not retry or merge after a conflict. The caller
  re-reads the current file and re-validates its decision before trying again;
  an automatic merge could apply a decision made against a file the user has
  since replaced.
- Callers surface the conflict as a failed, retryable operation and never
  record it as applied. In `firstrun`, a failed seed install leaves the user's
  edited file and reports it for reconciliation; rollback must not restore the
  pre-seed snapshot over it. In `learnapply`, the finding fails with the
  conflict message and is not marked applied or declined.
- Existing behavior is unchanged otherwise: comments and unrelated keys are
  preserved, a new file is mode `0600`, an existing file keeps its mode,
  symlinked files are edited at the resolved target, and invalid YAML is
  refused.

### Limit

Comparison and rename cannot be made atomic against an editor that ignores
locks. A save landing after the final comparison and before the rename can
still be overwritten. The contract narrows the lost-update window from the
whole read-modify-write duration to that check-to-rename interval and makes
the common case detectable; it does not claim compare-and-swap semantics
against arbitrary external editors. No new lock is required for this reason:
all cooperating writers already hold the per-slug lock, and a direct editor
cannot be made to take a file lock.

## Acceptance

- A direct write between parsing `env.secret.yaml` and installing the edit
  makes `WriteSecretSpec`/`EditSecretSpec` fail with
  `ErrSecretFileChanged`; the direct edit's bytes remain on disk unchanged.
- A direct write between parsing and installing a removal makes
  `RemoveSecretSpec` fail the same way and leaves the direct edit in place.
- Creating, deleting, or retargeting the target between parse and install is
  detected as a conflicting version; a newly created file is not overwritten
  from an absent parse, and a symlink retarget is not followed into a new
  destination.
- A failed conflict does not update `projectguard` approvals.
- The seed reports the changed secret file and preserves it through rollback;
  the learn applier reports a failed finding and records neither success nor a
  decline.
- Uncontended writes and removals still round-trip all fields, comments, modes,
  and `ErrInstalled` reporting as before.
