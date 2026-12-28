---
description: 'TDD plan for slice 3 (#1555): flip ConfigScopes to include groups and remove the staging helper; harden/learn/seed group-safe behavior, labels, tests, docs.'
read_if: 'Executing slice 3 of the project-group config scope: ConfigScopes flip, analyser/interceptconflict/learnpatterns labels, harden report-only, learn/seed/binding conflict tests.'
---

# Group-Aware Config Audit and Automation Safety Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make config harden, learn mode, seeding, and secret binding treat group scopes as shared read-only user config with correct conflicts and labels, and collapse the temporary scope helper.

**Architecture:** Flip `configpaths.ConfigScopes` to include groups and remove `ConfigScopesWithGroups`; update all callers (including slices 1–2 sites) to `ConfigScopes`. Add group handling in analyser labels/write guards and audit learn/seed/secretbinding loops that already treat non-project scopes as user scopes.

**Tech Stack:** Go, existing analyser/secretbinding/learnapply/firstrun/envsecret tests.

**Spec:** `.operator-shared/plans/2026-12-28-group-config-audit-safety.md`

## Global Constraints

- Group scopes are trusted user-layer config, never project-approved or project-layer gated; `WithoutProjectLayer` keeps them.
- The launcher never writes group files: learn/seed/harden write only per-slug or project.
- Scope order stays generic < groups outer→inner < per-slug < project; secret legacy/YAML tiering unchanged.
- Follow `AGENTS.md`: TDD, test-file naming, `make lint`/`make fmt`, docs/changelog.

## Review Focus

- Removing the staging helper leaves no caller with a group-free or duplicated scope path.
- Harden on a dangerous group secret reports only; no group file or accidental per-slug replacement is written.
- Harden on a group-owned config key writes the approved per-slug override and names the group layer.
- Secret binding conflicts on a differently bound group declaration and on an undeclared group reference.
- Group config counts as managed config for first-run seeding but seeding never writes the group dir.

---

### Task 1: Collapse the staging helper

**Files:**
- Modify: `internal/configpaths/scopes.go`, `configpaths` tests
- Modify all callers of `ConfigScopesWithGroups`: `internal/viperconfig/load.go`, `internal/sandbox/prepare/prepare.go`, `prepare/preview.go`, `internal/sandbox/reprovision/config_files.go`
- Tests: `internal/configpaths/scopes_test.go`, `without_project_test.go`

**Interfaces:**
- `ConfigScopes(paths, slug)` now includes group scopes; `ConfigScopesWithGroups` is deleted.
- All callers use `ConfigScopes`.

- [ ] **Step 1: Write failing/adjusted tests:** default `ConfigScopes` includes groups in order; `WithoutProjectLayer` retains them; empty slug omits per-slug; existing slice-1/2 group tests pass through `ConfigScopes`.
- [ ] **Step 2: Implement** fold the include-groups builder into `ConfigScopes`; delete `ConfigScopesWithGroups`; update callers/comments; run `go test ./internal/configpaths ./internal/viperconfig ./internal/sandbox/prepare ./internal/sandbox/reprovision`.
- [ ] **Step 3: Lint/commit** `configpaths: make group scopes part of the single ConfigScopes chain`.

### Task 2: Harden/analyser group behavior and labels

**Files:**
- Modify: `internal/sandbox/analyser/config.go` (`scopeLabel`, `scopeWriteScope`, `secretFindingsForScope`, `dangerousSecretFinding`, `secretFileModeFinding`, `ownerScope`)
- Modify: `internal/sandbox/interceptconflict/interceptconflict.go`
- Modify: `internal/learnpatterns/patterns.go`
- Modify: `cmd/agents-sandbox/commands_config.go` (scope-specific helper/labels)
- Tests: `internal/sandbox/analyser/config_test.go`, `internal/sandbox/interceptconflict/*_test.go`, `internal/learnpatterns/patterns_test.go`, `cmd/agents-sandbox/cli_config_test.go`

**Interfaces:**
- `ScopeGroup` is covered by every exhaustive `ScopeKind` map (`scopeLayerNames`, `sharedBy`, `scopeLabel`, `learnpatterns.scopeName`).

- [ ] **Step 1: Write failing tests:**
  - analyser: dangerous group secret produces report-only finding with group label (no writes); group secret-file mode skipped/reported; group-owned launcher-config finding writes per-slug override naming group owner; project secret move unchanged.
  - interceptconflict/learnpatterns/config helpers: group entries label with group directory/description, no empty/panic map lookups.
- [ ] **Step 2: Implement** report-only group secret paths (like generic), skip group file-mode writes, keep `ownerScope` non-project→per-slug override, add group labels.
- [ ] **Step 3: Run tests/lint and commit** `analyser: report and label project-group config read-only`.

### Task 3: Learn, seed, transfer, and secret-binding group declarations

**Files:**
- Audit/adjust: `internal/sandbox/secretbinding/binding.go`, `internal/sandbox/learnapply/apply.go`, `internal/sandbox/learnapply/placeholder_reference.go`, `internal/firstrun/*.go`, `internal/sandbox/envsecret/transfer_declarations.go`
- Tests: `internal/sandbox/secretbinding/binding_test.go`, `internal/sandbox/learnapply/apply_test.go`, `internal/firstrun/seed_test.go`, `internal/sandbox/envsecret/transfer_declarations_test.go`

**Interfaces:**
- Group declarations/references are user-scope declarations; no new public signatures expected unless tests show a non-project assumption.

- [ ] **Step 1: Write failing tests:** same-binding group declaration reuses; different-binding group declaration conflicts; undeclared group agent-config reference conflicts; `declaredEnvVars` includes group; `managedConfigPresent` true for group config; `DeclaredForTransfer` treats group declaration as user (not `ProjectOwned`); seed writes per-slug only.
- [ ] **Step 2: Fix** any non-project scope assumptions revealed; keep automatic writes per-slug/project only.
- [ ] **Step 3: Run tests/lint and commit** `learn: respect project-group declarations without writing them`.

### Task 4: Full-flow verification and docs

**Files:**
- Tests: `cmd/agents-sandbox/cli_config_test.go`, `internal/projecttrust/projection_test.go`, `internal/sandbox/prepare/prepare_sandbox_flow_test.go`
- Docs: `docs/configuration/secrets.md` (harden group report-only), `docs/configuration/launcher.md`/harden/learn docs as applicable, `.operator-shared/specs/configuration/config-scopes.md`, `changelog.d/<fragment>`

**Interfaces:**
- Consumes Tasks 1–3.

- [ ] **Step 1: Add regression/flow tests:** group config stays outside project trust approval; unapproved project config still reads group scopes; sibling group does not leak; harden/learn dry-run and interactive flows never write group files.
- [ ] **Step 2: Update docs** with final group scope behavior, precedence, trust caveat, #1552 pointer, and stale spec folding; add changelog fragment.
- [ ] **Step 3: Verify** `make check-local-changes` and `make check`; commit `docs: document group-aware config audit and safety`.
