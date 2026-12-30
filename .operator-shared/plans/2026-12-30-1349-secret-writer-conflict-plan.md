# TDD plan: conditional secret-file writes (#1349 item 3)

Spec: `2026-12-30-1349-secret-writer-conflict.md` (binding authority).

## Global Constraints

- `envsecret` mutations of `env.secret.yaml` must compare the link-resolved target existence and exact bytes parsed before installing edited bytes; mtime and size are not versions.
- A mismatch aborts with `envsecret.ErrSecretFileChanged`, naming the file and env-var name only, leaves the competing edit intact, and never calls `projectguard.Accept`.
- No automatic retry or merge in `envsecret`. Callers fail/retry; seed preserves the user file and reports it; learnapplier reports failure without applied/declined state.
- Preserve comments, unrelated keys, modes, symlink-target editing, invalid-YAML refusal, and the existing `atomicwrite.ErrInstalled` contract.
- Compare-and-rename remains best-effort against unlocked external editors; do not claim or test atomic CAS.
- Follow `AGENTS.md`: TDD first, unit-named test files, idiomatic non-abbreviated Go, use `make test PKGS=...` and `make lint-changed` while iterating.

## Task 1: version-checked envsecret writes and removals

Implement the conditional mutation contract in `internal/sandbox/envsecret`.

- Add the typed conflict error `envsecret.ErrSecretFileChanged` (wrapping allowed; safe message naming file and env var, never a value) and detect when the target at write time differs in existence or exact bytes from what was parsed, including creation, deletion, replacement, byte edits, and symlink retargeting. Resolve symlinks consistently for the version check and the write target.
- Make `EditSecretSpec`/`WriteSecretSpec` and `RemoveSecretSpec` abort before installing bytes on a conflict; no `projectguard.Accept` on conflict; no installed edit on conflict; keep `ErrInstalled` semantics unchanged. No-op removal writes nothing.
- Add deterministic tests in `write_test.go` (a test seam may wrap the pre-write boundary so a competing edit runs between parse and check/install). Cover: edit between parse and write for write and remove; create/delete between parse and write; symlink retarget; file/mode preserved on conflict; approval unchanged; uncontended behavior and `ErrInstalled` unchanged.
- Run `make test PKGS='./internal/sandbox/envsecret/...'` and `make lint-changed`. Commit on the branch.

## Task 2: seed reports and preserves a conflict

Wire `firstrun.SeedFromHost`/`installTransferred` to the conflict contract.

- When a seed secret write returns `envsecret.ErrSecretFileChanged`, fail the install, leave the user's file in place, and report the changed secret file through the seed skip/error reporting. Rollback must not restore the pre-seed snapshot over the competing edit.
- Make reporting correct both when earlier seed secret writes remain in the file and when the conflict happened on the first write with no seed secret left in it; never claim the install wrote secrets it did not.
- Add unit tests in `seed_install_test.go` and a flow test in `seed_transfer_flow_test.go` proving the user's edit survives, no managed copy/pattern is installed, and the warning names the secret file and conflict without a value.
- Run `make test PKGS='./internal/firstrun/...'` and `make lint-changed`. Commit on the branch.

## Task 3: learnapply conflict regression coverage

Verify and, if needed, tighten `learnapply`'s handling of `envsecret.ErrSecretFileChanged`.

- Ensure a secret write/removal conflict during `writeAcceptedFinding`/`executeWrite` yields `OutcomeFailed` with the conflict message, preserves the competing edit, records neither applied state nor a decline, and leaves earlier saved-secrets reporting accurate. Add the smallest seam needed to simulate the conflict deterministically.
- Add tests in `apply_test.go` covering a conflict on a secret write/remove and retry eligibility. If existing error propagation already satisfies the contract, add regression tests only.
- Run `make test PKGS='./internal/sandbox/learnapply/...'` and `make lint-changed`. Commit on the branch.

## Task 4: heuristic seed reports a secret-file conflict

Close the remaining firstrun gap: `seedHeuristic`/`installAdmitted`/`installHostFile` currently discard the install error and report only the host file as unseedable.

- When the heuristic host-file install hits `envsecret.ErrSecretFileChanged`, preserve the user's edited secret file (no rollback or managed copy), report the changed secret file and retry/reconcile guidance through the seed skip/error reporting, and never report the file as migrated or claim secrets the install did not leave.
- Add focused tests in `seed_test.go` (and any existing heuristic flow test) covering the conflict on a heuristic seed with a real-like conflicting edit seam, a pre-existing secret file preserved, and no managed copy written.
- Run `make test PKGS='./internal/firstrun/...'` and `make lint-changed`. Commit on the branch.
