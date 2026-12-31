---
description: 'Sub-catalog of active implementation plans under plans/, with the work each one covers.'
read_if: 'Finding or continuing an active implementation plan; checking whether a plan already exists for an issue.'
---

# Implementation plans

- `plans/2026-11-28-0.8-release-and-learn-gate-design.md`
  - Description: Design for 0.8.0 and optional 0.9.0-beta.1: release shapes, one-way doors, downgrade constraints.
  - Read If: 0.8/0.9 release sequencing, `experimental.learn-mode` gate, or #849 read-back rewrite.
- `plans/2026-11-28-0.8-release-and-learn-gate-plan.md`
  - Description: TDD plan for 0.8.0 Part A (release mechanics + learn gate) and 0.9.0-beta Part B (read-back rewrite).
  - Read If: Executing the 0.8/0.9-beta plan or learn gate; #849 read-back rewrite and coverage.
- `plans/2026-12-25-strict-default-readiness.md`
  - Description: Hub for making learn mode and the strict config transfer the default: criterion, save and import strands, issue order.
  - Read If: Working on #1227, #1459, #1461 or the host import; defaulting `learn-mode`/`strict-config-transfer`; switching `provision-host-config` off; choosing the next learn PR.
- `plans/2026-12-26-per-setting-selection.md`
  - Description: Design for choosing per setting what the strict import takes over: dialog, classification, network rules, remaining steps.
  - Read If: Working on #1458; classifying a `policyRow`; the import summary; a Dockerfile offer for an imported program; blocked hosts as `egress-deny`.
- `plans/2026-12-28-save-selection.md`
  - Description: Common save model for opencode2, claude-code and codex with its decisions and PR cut (#1459).
  - Read If: Working on #1459; `transfer.WriteBack`, `CompareMode`, `strictManagedConfigFindings` or the exit prompt's config save; a codex `WriteBackPolicy`.
- `plans/2026-12-29-pi-strict-transfer.md`
  - Description: Plan for pi strict transfer: files, settings, credentials, write-back, PR steps.
  - Read If: #1461; pi `settings.json`/`models.json`/`mcp.json` transfer, seed/save; #1356.
- `plans/2026-12-29-coderabbit-review-start-allowance.md`
  - Description: CodeRabbit check-run allowance.
  - Read If: `coderabbit-allowance` timestamps, check-run reads.
- `plans/2026-12-29-1605-shell-completion.md`
  - Description: TDD plan for #1605 completion.
  - Read If: #1605 completion.
- `plans/2026-12-28-learn-journeys.md`
  - Description: The learn-mode flows that still lack an msb journey, their order, and the product step each lands with.
  - Read If: Adding a learn-mode/transfer journey; changing a learn-mode flow.
- `plans/2026-12-28-group-shared-project-config.md`, `plans/2026-12-28-group-shared-project-config-plan.md`
  - Description: Slice 2 (#1556): group launcher/agent/home/hooks readers+labels.
  - Read If: Group `config.yaml`, agent/home scopes, `ConfigSource` labels, `config paths` group rows.
- `plans/2026-12-28-group-config-audit-safety.md`, `plans/2026-12-28-group-config-audit-safety-plan.md`
  - Description: Slice 3 (#1555): flip ConfigScopes; group harden/learn/seed.
  - Read If: Group harden read-only, learn/seed/binding conflicts, `ConfigScopesWithGroups` removal.
- `plans/2026-12-30-1383-rebase-status.md`, `plans/2026-12-30-1383-upstream-drift.md`, `plans/2026-12-30-1383-new-changelog-fragment.md`, `plans/2026-12-30-1383-classify-changes.md`, `plans/2026-12-30-1383-classifier-env-cleanup.md`, `plans/2026-12-30-1383-upstream-drift-plan.md`, `plans/2026-12-30-1383-rebase-status-plan.md`, `plans/2026-12-30-1383-new-changelog-fragment-plan.md`, `plans/2026-12-30-1383-classify-changes-plan.md`, `plans/2026-12-30-1383-classifier-env-cleanup-plan.md`
  - Description: Five #1383 devtool-port specs and their TDD plans: rebase-status, upstream-drift, new-changelog-fragment, classify-changes, env cleanup.
  - Read If: #1383: devtool read-only ports, classify-changes CI guard migration, TDD plan, classifier env cleanup
- `plans/2026-12-31-home-workspace-guard.md`
  - Description: Design for confirming before a run binds a sensitive host directory at /workspace (#1326): prompt behavior, protected paths, config key, shared-git-dir check.
  - Read If: #1326; `workspace.on-sensitive-bind`; launching from `$HOME`, XDG/launcher/credential dirs, sockets, or an outside worktree shared git dir.
- `plans/2026-12-31-home-workspace-guard-plan.md`
  - Description: TDD implementation plan for the sensitive host-bind confirmation (#1326): config key, `internal/workspaceguard`, preflight wiring, docs.
  - Read If: Executing #1326; implementing `workspace.on-sensitive-bind`, `workspaceguard.Assess`/`Ensure`, or the preflight guard tests.
