# TDD plan: conditional secret-file writes (#1349 item 3)

Spec: `2026-12-30-1349-secret-writer-conflict.md` (binding authority).

## Global Constraints

- `envsecret` mutations of `env.secret.yaml` must compare the link-resolved target existence and exact bytes parsed before installing edited bytes; mtime and size are not versions.
- A mismatch aborts with `envsecret.ErrSecretFileChanged`, naming the file and env-var name only, leaves the competing edit intact, and never calls `projectguard.Accept`.
- No automatic retry or merge in `envsecret`. Callers fail/retry; the seed preserves the user file and reports it; the analyser reports failure without applied/declined state.
- Preserve comments, unrelated keys, modes, symlink-target editing, invalid-YAML refusal, and the existing `atomicwrite.ErrInstalled` contract.
- Compare-and-rename remains best-effort against unlocked external editors; do not claim or test atomic CAS.

## Task 1: version-checked envsecret writes and removals

Implement the conditional mutation contract in `internal/sandbox/envsecret`.

## Task 2: seed reports and preserves a conflict

Wire `firstrun.SeedFromHost` to the conflict contract.

## Task 3: analyser conflict regression coverage

Verify and, if needed, tighten the analyser's handling of `envsecret.ErrSecretFileChanged`.

## Task 4: heuristic seed reports a secret-file conflict

Close the remaining firstrun gap: `SeedFromHost`/`installAdmitted`/`installHostFile` must not discard the install error and report only the host file as unseedable.

- When the heuristic host-file install hits `envsecret.ErrSecretFileChanged`, preserve the user's edited secret file (no managed copy), report the changed secret file and retry/reconcile guidance through the seed skip/error reporting, and never report the file as migrated or claim secrets the install did not leave.
- Add focused tests in `seed_test.go` covering conflicts with absent and pre-existing secret files and no managed copy written.
