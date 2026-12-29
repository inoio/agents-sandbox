---
description: 'Code-verified comparison of host import and after-run learn/save: shared stages, boundaries, and ordered refactor candidates.'
read_if: 'Changing the `firstrun` seed, `transfer.WriteBack`, `learnapply.Apply`, project-secret admission, or save step 8; deciding what import and learn/save should share.'
---

# Host import and learn/save commonalities

Source-verified comparison; no VM probe was run. “Import” includes the strict transfer unit and heuristic per-file seed.
“Learn/save” includes read-back findings, their apply path, and strict managed-config write-back.

## Result

Both paths share much of the middle: strict unit walking, policy rows, setting parts, declarations, `secretbinding.Decide`,
the secret writer, slug lock, and provisioning. Their ends differ for good reasons: import starts from user-selected host
files and can install a multi-file unit; save starts from agent-writable home files and compares the result with a baseline.
No shared end-to-end engine is missing. The project-name admission rule and the learn host-case conflict rule need alignment.

## 1. Stage model

The trust boundary changes at every stage. Host files are the user's choice, though they can contain third-party content;
the main import risk is an unrecognised credential crossing into the VM. Read-back files were writable by the agent, possibly
under prompt injection; saved settings persist for every clone sharing the repository slug.

| Stage | Shared concept | Legitimate difference / current boundary |
|---|---|---|
| Discover | Read the config unit under bounds. | Import follows user file links. Save reads the agent-writable home, only regular files, without blocking. Keep source readers separate. |
| Classify | Strict paths use a unit walk and row policy. | Heuristic import stays per-file. Import asks about undecided settings; save sets them aside and compares against a baseline. Callers still assemble unit-level checks (C1). |
| Select | Group settings into parts and redacted lines. | Import settles dependencies and asks about hooks/programs; save step 8 uses one shared selection list. Import and save keep distinct dialog loops and most rendering. |
| Consent | Show a proposal before writing. | Import may preselect the user's own loosening settings and save consent patterns. Save does neither. |
| Transform | Replace literal credentials with placeholders or native references. | Rules are directional; the endpoint-port refusal is import-only. `nativeEnvIndirectionKey` is duplicated (C7). |
| Secret handling | Decide a name, value, host, and header binding. | Generic and per-slug binding is already shared. Project-name admission differs today; the accepted rule aligns strict and heuristic import with learn. Learn name conflicts will fold host case. |
| Write | Write secrets before config. | Strict import keeps its unit rollback; heuristic import writes per-file. Save can patch an existing managed config or create the first snippet when nothing else would be displaced, and keeps a written secret if the config write later fails. Only strict import refuses a symlinked secret file; heuristic import and learn write through it. |
| Verify | Check references and the resulting config. | Import re-reads after its prompt and compares digests. Save simulates the merge and holds the session baseline. |
| Provision | Use the same resulting VM config pipeline. | No material difference. |

## 2. Concept table

| Concern | Import | Learn / save | Shared code or boundary |
|---|---|---|---|
| Read source | Host config through bounded reads; strict import follows user links. | `ReadUnit` reads the agent-writable home and accepts regular members only. | Intentionally separate readers. |
| Walk and unit checks | Strict seed uses `WalkUnit`; heuristic seed stays per-file. Import rejects all files in a strict unit when its pairwise claims conflict. | `WriteBack` uses `WalkUnit`; read-back claim discovery is a separate analyser step. | `WalkUnit` / row policy are shared only on strict paths; refusal assembly stays in callers. |
| Parts and setting lines | Import review groups settings into parts and renders import lines. | Save already returns `Settings` before `SelectedParts` filters changes. | Existing parts and line model; step 8 can use one selection list. |
| Value text | Import adds line, file, and consent context; its host list retains empty entries. | Save omits those contexts and filters empty hosts. | Not one duplicated renderer; only a small phrase or formatting helper is shareable. |
| Secret declarations | `DeclaredForTransfer` supplies declarations; strict import checks `ProjectOwned`. | Write-back uses the same declaration set; learn checks project names in its applier. | `DeclaredForTransfer`; project admission is a separate seam. |
| Proposed secrets | `withCreatedSecrets` adds host/header scopes. | `WriteBackRequest.saving` also marks `LiteralPlaceholders`. | Do not unify until the placeholder difference is deliberately resolved (C2). |
| Same-name claims | `conflictedSeedEnvVars` groups host-file claims by name and compares each with the first through `SpecsCompatible`, which folds host case. | `conflictedEnvVars` groups read-back static claims and exposed login keys; header hints matter only for static claims. | Keep claim discovery and grouping in callers; accepted learn rule folds host case. |
| Project-declared names | Strict import blocks names with a project YAML winner and validates approved YAML files; legacy read errors become empty. Without a user declaration, a reference to a project legacy name is refused as undeclared, but a literal credential can still be written. Heuristic import has no project-name check; `ProjectWarning` is nonblocking and silent for declared names. Both paths omit a withheld project layer. | Learn checks project YAML and legacy names, including a withheld project layer; its project check excludes every `KindConfig` finding. | Accepted decision: both import paths refuse project-declared names like learn; fail closed on unreadable or special project secret files. |
| Binding decision | `seedRun.bindings` calls `secretbinding.Decide`. | Learned secret dependencies call the same `Decide`. | Generic/per-slug admission is already identical; it does not inspect project scope. |
| Reference scan | Import reaches `secretbinding`'s scanner through `Decide`. | Learn also has a custom-placeholder scanner. | Not independent of import; scans differ in inputs and read/error semantics (C6). |
| Secret write and lock | `EditSecretSpec` writes the per-slug YAML under the slug lock. Strict import snapshots and rolls back the unit. | Learn uses the same writer and lock, but does not roll back a secret after a later config-write failure. | Shared writer and lock; keep strict import rollback. |
| Destination | Import installs managed copies and can roll back its unit. | Save patches the managed file, or may create its first snippet if that displaces no existing config. | A managed-config patcher is premature until repeated import (I6). |
| Provisioning | Seeded config reaches `reprovision` / `configmerge`. | Saved config reaches the same pipeline. | Shared. |

## 3. What not to unify

- One source reader: import follows user links; save must confine reads to the agent-writable home and regular files.
- One install engine, or an empty baseline for import: an empty baseline makes every host setting look like an addition without checking a real session effect.
- Import through `Finding` / `Apply`: findings are accepted individually; import installs a unit that can include config, scripts, and patterns together.
- Defaults: the same loosening setting may be the user's choice on import and an agent's attempt on save.
- Host-variable offers on save: an agent-written reference must not pull a host secret into config.
- Consent patterns on save: they would persistently authorize agent-written paths.
- Network findings, credential attribution, declines, and session replay on import: there is no session to observe.

## 4. Accepted decisions

1. Strict and heuristic import refuse project-declared secret names as learn does. Check the project layer even when it is withheld from normal runtime scopes; refuse when a project secret file is unreadable, invalid where applicable, or non-regular.
2. Keep the symlink difference and document it: strict import refuses a symlinked per-slug `env.secret.yaml`; heuristic import and learn write through such a link too.
3. Learn name-conflict checks ignore host case.
4. Keep strict import's rollback.

## 5. Candidates and order

| Candidate | Scope / status |
|---|---|
| C1 — unit-level refusals | Small `UnitWalk` helper; preserve caller order and wording. Test-guarded and after the row/dependency work in #1597. Optional duplicate cleanup in #1598. |
| C2 — proposed declarations | No ticket. Probe the `LiteralPlaceholders` difference first, then decide explicitly whether import proposals may authorize a `${NAME}` reference. `saving` sets it; import's `withCreatedSecrets` does not. |
| C3 — project-name admission | #1596, after endpoint refusal #1595. Share project-name detection (including special-file refusal and withheld-layer reads) plus `Decide`; keep import pairwise claims and learn's exposed-key/header-hint grouping in their callers. Include the managed-config reference check or leave it explicitly in `learnapply`. Expected net deletion: about 40–60 lines. |
| C4 — selection list | Build with save step 8 and #1597. Reuse one list; extract only number parsing, switching, and column sizing for the small ~35–40-line share. Keep import's dependency settling and direction-specific rendering; the broader import dialog machinery is about 150 lines. An undecided import setting still counts as taken over. Step 8 also depends on save-plan PRs 6 and 7. |
| C5 — managed-config patcher | No ticket; wait for repeated import I6. Keep baseline comparison outside the patcher. |
| C6 — reference scanner | No ticket. `secretbinding.Decide` already brings its scanner into import, and it scans provisioned home sources while the custom-placeholder scanner does not. Risk is high: scope, project-guarded bounded reads versus streaming user reads, error semantics, and regex forms differ. |
| C7 — native indirection key | Tiny, safe extraction into `agent`; optional small duplicate cleanup in #1598. |

Order: PR #1590 (duplicates), #1595 (endpoint refusal), #1596 (project-secret names), #1597 (row contract and dependencies),
save step 8 (one shared selection list, after #1597 and save steps 6/7), then optional small duplicates in #1598. C1 is after
#1597; C2 has no ticket until the placeholder probe and decision; C5 and C6 have no ticket.
