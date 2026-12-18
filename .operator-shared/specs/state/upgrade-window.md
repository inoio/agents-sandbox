---
description: 'Contract for how long a released minor''s persisted state stays directly upgradable (the current minor plus the two preceding minors, N-2) and the rule for retiring a state migration: eligibility arithmetic, convenience-only versus destructive loss, the register of retired and retained migrations.'
read_if: 'Deciding whether a state migration can be deleted; changing the `upgrade.json`/`updater.yaml` folds; planning the #144 adoption retirement (#827) or P0-2; or diagnosing an unsupported direct upgrade.'
---

# Upgrade window

Date: 2026-12-06

## Policy

A direct upgrade is supported from the **current minor and the two preceding minors** (N-2). With the
current line at `<major>.<minor>`, state written by `<minor>`, `<minor>−1`, and `<minor>−2` is
supported. At 0.8 that is 0.6, 0.7, and 0.8.

- The anchor is the minor that last wrote the state. Patch releases do not move it, and a prerelease
  counts as its minor.
- State from an older minor is unsupported. The supported path is to install the oldest supported minor
  once and let it run before upgrading. At 0.8, a 0.5 install runs 0.6 first.
- The window governs **migrations, not reads**. A newer binary still reads every older schema it can
  parse (`internal/sandbox/state`'s schema check rejects only newer documents), but a fold,
  normalization, adoption, or other upgrade-time migration is guaranteed only inside the window.

## Retiring a migration

A migration becomes eligible for deletion once every state it accepts is three or more minors behind
the current one (`<current minor>−3` or older). At 0.8 the eligible set is ≤0.5. Removal lands in a
minor release, never a patch.

Eligibility is a floor, not an obligation. A migration stays past eligibility when another feature
depends on it; the runtime-home copy and legacy-volume handling keep theirs.

The harm of skipping the migration decides how it is removed:

- **Convenience-only** — check cadence, dismissed versions, the offered set, config fingerprints.
  Delete the migration outright and note the removal in the changelog. The affected run
  re-establishes the state at the cost of at most one extra check or prompt. When the lost state
  gates an automatic action (a dismissed launcher version or a recent check time under
  `upgrade.mode: auto`/`auto-exit`), that action can fire once sooner; the changelog and docs must
  name the consequence and the supported upgrade path that avoids it.
- **Destructive** — a home volume, credentials, or another resource whose loss is not self-healing, such
  as the #144 identity adoption. Replace the migration with a guard that detects the unsupported source
  and fails closed with a message naming the stepping-stone release, before touching the resource.
  Delete the guard only when the window has moved past it, or by an explicit decision recorded with the
  migration. The #144 adoption was removed without a guard by explicit decision in 0.9.0: it was far
  outside the window and its source population was negligible.

An internal state file's removal needs no entry in the user-facing deprecation register (which covers
flags, config keys, env vars, and commands), but the release notes must announce it and name the
stepping-stone minor.

## Register

| Migration | Oldest source | Eligible since | Status |
|---|---|---|---|
| `upgrade.json` → `updates.launcher` fold (`internal/upgrade`) | ≤0.5 | 0.8.0 | removed in 0.8.0 |
| `updater.yaml` → `updates.agents` fold (`internal/sandbox/prepare`) | ≤0.5 | 0.8.0 | removed in 0.8.0 |
| legacy top-level `agents:` → `updates.agents` normalization (`state` parse) | ≤0.5 | 0.8.0 | retained (read-side, harmless) |
| #144 identity adoption (`internal/sandbox/vm/adopt.go`) | ≤0.5 | 0.8.0 | removed in 0.9.0 without a guard; legacy slugs are ignored |

## Non-goals

- No generic startup version check. The window is a maintenance contract; only a migration whose loss is
  destructive adds a guard.
- No downgrade guarantee. A document whose schema is newer than the reader supports is refused
  (`ErrStateSchemaUnsupported`); the window says nothing about rolling back.
- No coverage of config or runtime compatibility, which have their own contracts.
