---
description: 'Contract for conditional env.secret.yaml writes and removals: link-resolved version comparison before install, ErrSecretFileChanged on a competing edit, no rollback/retry overwrite, and caller reporting.'
read_if: 'Changing envsecret EditSecretSpec/WriteSecretSpec/RemoveSecretSpec/writeSecretDocument, secret-file conflict handling in firstrun or learnapply, or diagnosing ErrSecretFileChanged or a lost env.secret.yaml edit.'
---

# Secret-file writes

`envsecret.EditSecretSpec` (and `WriteSecretSpec`) and `RemoveSecretSpec` edit a
scope's `env.secret.yaml` losslessly and install it atomically. The per-slug
`learn-apply.lock` serializes cooperating launchers; direct edits do not take
it, so the forward write is also version-checked.

## Version check

- The parsed version is the link-resolved target identity, existence, and exact
  bytes, including a dangling-symlink destination where the link itself is
  replaced. Mtime and size are not versions; an absent file and an empty file
  differ.
- Immediately before installing edited bytes, the writer compares the current
  target with that version. Any difference — a byte edit, creation, deletion,
  replacement, or symlink retarget — aborts with
  `envsecret.ErrSecretFileChanged`, naming the file and env-var only, never a
  value.
- On conflict the competing edit stays intact, the mode is unchanged,
  `projectguard.Accept` is not called, and `EditSecretSpec` returns no installed
  edit. It does not wrap `atomicwrite.ErrInstalled`; the existing contract for
  rename-succeeded-but-durability-unconfirmed is unchanged.
- The writer does not retry or merge on conflict; the caller re-reads and
  re-validates its decision. A no-op removal writes nothing and is not a
  conflict.
- Otherwise existing behavior holds: comments and unrelated keys survive, a new
  file is `0600`, an existing file keeps its mode, a symlinked file edits its
  resolved target, a dangling link is replaced by a regular file when
  uncontended, and invalid YAML is refused.
- Comparison and rename cannot be atomic against an editor that ignores locks:
  a save landing between the final comparison and the rename can still be
  overwritten. The check narrows the lost-update window; it is not a
  compare-and-swap guarantee against arbitrary external editors.

## Callers

- The strict seed detects the conflict during installation, stops the install,
  preserves the user's file rather than restoring the pre-seed snapshot, writes
  no managed copy or patterns, and reports the changed secret file with
  reconcile/retry guidance. Reporting names only secrets the install actually
  wrote; a first-write conflict claims none.
- The heuristic seed surfaces the same conflict through its seed skip/error
  report, preserves the file, and writes no managed copy.
- The learn applier reports the conflict as a failed write with the conflict
  message, preserves the competing edit, records neither an applied result nor
  a decline, keeps earlier saved-secret reporting accurate, and leaves the
  finding retryable.
