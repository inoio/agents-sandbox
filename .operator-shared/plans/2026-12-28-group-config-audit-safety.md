---
description: 'Slice 3 design: make harden, learn mode, seeding, and secret binding group-aware, remove the staging scope helper, and label group sources; no automatic group writes.'
read_if: 'Working on group-aware harden/learn/seed (#1555), removing ConfigScopesWithGroups, ScopeGroup labels in analyser/interceptconflict/learnpatterns, or group conflict rules.'
---

# Group-aware config audit and automation safety

Status: design approved 2026-12-28. Slice 3 of 3 for issues #1554 (foundation), #1556 (shared config), #1555 (this). Writable-mount trust consent is separate in #1552.

## Why

After slices 1 and 2, group scopes apply to runtime env/secrets/config/agent/home readers. Config harden and automatic config writes must also understand them without silently rewriting shared group files or shadowing group declarations. This slice also removes the temporary scope helper so all still use one `ConfigScopes` authority.

## Foundation

Consumes the approved foundation in [Config paths and scopes](../specs/configuration/config-scopes.md) and the readers in [group launcher config](../specs/configuration/config-scopes.md#project-group-scopes), [group agent config](2026-12-31-group-agent-config.md), and [group home provisioning](2026-12-31-group-home-provisioning.md).

## Contract

- **Single authority:** `ConfigScopes` includes group scopes; `ConfigScopesWithGroups` is removed and all callers use `ConfigScopes`. `WithoutProjectLayer` still retains groups.
- **No automatic writes to groups:** learn-mode apply, first-run seeding, and `config harden` continue writing only per-slug or project scopes. Group files are read-only to automation.
- **Secret findings:**
  - A group secret with `allow_any_host_dangerous` is reported, not rewritten (same as generic user scope; no group write target). Warning copy names group scopes as report-only.
  - Group `env.secret.yaml` file-mode findings are skipped/reported, not written.
  - A project-scope secret move still targets the per-slug scope only.
- **Config-key findings:** when the winning launcher-config layer for a key is a group, `ownerScope` keeps the approved per-slug-override write behavior (non-project owner → per-slug); finding text names the group layer so the override is explicit. Harden never edits the group file.
- **Declaration/reference reads:** `secretbinding.Decide`, `DeclaredForTransfer`, placeholder/reference scans, `learnapply.declaredEnvVars`, and `firstrun.managedConfigPresent` treat group declarations as user-scope declarations: same binding reuses; a different binding or undeclared group reference conflicts; a group config counts as managed config for seeding; seed writes still go only to per-slug.
- **Diagnostics:** `analyser.scopeLabel`, `interceptconflict.sharedBy`, `learnpatterns.scopeName`, and CLI helpers label group scopes and name the group directory where available. Exhaustive `ScopeKind` maps cover `ScopeGroup`.
- **Trust:** group scopes remain absent from `projecttrust.Compute`/project approval; changing group config triggers existing config/env/secret reconfig behavior only.

## Non-goals

- No automatic editing of group files by harden/learn/seed.
- No group Dockerfile, no outside-home groups, no mount-specific logic (#1552).
- No change to secret substitution/host/header semantics.

## Acceptance

- Group `env.secret.yaml` and group-owned config keys produce report-only/override findings as specified, with tests proving no write targets a group directory.
- Learn/seed/secretbinding tests cover reuse, conflict, undeclared reference, managed-config detection, and transfer declarations for groups.
- `ConfigScopesWithGroups` is gone; all readers derive group scopes from `ConfigScopes`; full test suite/checks and docs pass.
