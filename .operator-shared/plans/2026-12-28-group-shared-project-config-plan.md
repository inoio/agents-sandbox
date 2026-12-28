---
description: 'TDD plan for slice 2 (#1556): viper, reprovision, home/hooks and config paths/agent group layers, labels, display, and tests.'
read_if: 'Executing slice 2 of the project-group config scope: viperconfig/reprovision/homeconfig group scopes, ConfigSource group labels, config paths rows, docs.'
---

# Group-Shared Project Config Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Group `.agents-sandbox` directories supply launcher config, agent config, and home/hook files to projects beneath them, with group-aware display.

**Architecture:** Slice-1's `configpaths.ConfigScopesWithGroups` becomes the scope source for `viperconfig` and `reprovision` (which also drives home/hook loading and `config agent`); unchanged `ConfigScopes` keeps later consumers group-free until slice 3. Display carries scope kinds so group rows are named.

**Tech Stack:** Go, existing viperconfig/reprovision/homeconfig/cmd tests.

**Spec:** `.operator-shared/plans/2026-12-28-group-shared-project-config.md`

## Global Constraints

- Consume the slice-1 foundation and staging helper; do not change `ConfigScopes` semantics yet.
- Scope order generic < groups outer→inner < per-slug < project; `WithoutProjectLayer` keeps groups.
- Groups are trusted user-layer config: no approval state, no automatic writes, no group Dockerfile, no new secret semantics.
- Follow `AGENTS.md`: TDD, test-file naming, `make lint`/`make fmt`, docs/changelog.

## Review Focus

- Generic/per-slug/project precedence remains exact when group layers are absent.
- Group agent-config dir participates in the all-scopes primary/legacy namespace choice without partial merges.
- Group `home:` relative sources resolve against the group `.agents-sandbox`, not the project dir.
- `config paths` lists multiple nested groups in outer→inner order and marks only absent launcher config files `(missing)`.
- Slice 1 env/secret callers still work with the staging helper after viper/reprovision switch.

---

### Task 1: Launcher config layers and `config paths`

**Files:**
- Modify: `internal/viperconfig/load.go` (`ConfigLayers`, `NewResolver` home layers)
- Modify: `cmd/agents-sandbox/commands_config.go` (config paths hint/labels)
- Tests: `internal/viperconfig/load_test.go`, `setting_writer_test.go`, `internal/sandbox/envsecret`/`cmd/agents-sandbox/cli_config_test.go`

**Interfaces:**
- Consumes `configpaths.ConfigScopesWithGroups` (slice 1).
- `ConfigLayers` and `NewResolver` include group launcher-config layers in order; `LayerNameGroupConfig` remains `"group config"`.

- [ ] **Step 1: Write failing tests:** group `config.yaml` merges between generic and per-slug (later scopes win); `LayerSettingOwner`/`SettingValue`/setting writer target group; `config paths` fixture with nested groups prints both rows outer→inner with paths and `(missing)`; hint names directory-group config.
- [ ] **Step 2: Run fail:** `go test ./internal/viperconfig ./cmd/agents-sandbox -run 'ConfigLayers|ConfigPaths|Group'`.
- [ ] **Step 3: Implement** switch `ConfigLayers` and `NewResolver` scope calls to `ConfigScopesWithGroups`; update hint text; add labels where needed.
- [ ] **Step 4: Run tests/lint** and commit `config: merge project-group launcher config`.

### Task 2: Agent config and home/hook layers

**Files:**
- Modify: `internal/sandbox/reprovision/config_files.go` (`LoadConfigFilesForHost` scope call; `ConfigSource` kind labels)
- Modify: `internal/sandbox/reprovision/config_slug.go` only if comments/behavior require explicit ScopeGroup audit
- Tests: `internal/sandbox/reprovision/config_files_test.go`, `internal/sandbox/reprovision/managed_snippet_test.go`, `internal/homeconfig/*_test.go` (new group layer cases), `cmd/agents-sandbox/cli_config_test.go`

**Interfaces:**
- `ResolveConfigSource` already accepts `[]ConfigScope`; `LoadConfigFilesForHost`/`Describe` use `ConfigScopesWithGroups`.
- Extend `ConfigSource` with `UserKinds []cp.ScopeKind` parallel to `UserDirs` (primary/fallback keep the same kind order); update `describeConfigScopes` and tests to print `group:` for `ScopeGroup` and `user:` otherwise.

- [ ] **Step 1: Write failing tests:** group agent config dir appears in `UserDirs` between generic and per-slug; group primary dir triggers the all-scopes primary namespace choice; group snippet merges and mirror file copies; group `home:` file and relative source resolve; `config agent` output labels group source.
- [ ] **Step 2: Run fail.**
- [ ] **Step 3: Implement** switch `LoadConfigFilesForHost` to `ConfigScopesWithGroups`; carry scope kinds on `ConfigSource`; label group classes in `describeConfigScopes` and `config agent` output; update comments.
- [ ] **Step 4: Run tests/lint** and commit `reprovision: load agent config and home files from project groups`.

### Task 3: Cross-reader precedence and docs

**Files:**
- Tests: `cmd/agents-sandbox/cli_config_test.go`, `internal/sandbox/prepare/preview_test.go`
- Docs: `docs/configuration/launcher.md`, `docs/configuration/agent.md`, `docs/configuration/home-provisioning.md`, `docs/commands.md` (`config paths`), `.operator-shared/specs/configuration/config-scopes.md`, `changelog.d/<fragment>`

**Interfaces:**
- Consumes Tasks 1–2; no new symbols.

- [ ] **Step 1: Write failing/regression tests:** group launcher config + group secret load together; generic/per-slug/project output unchanged; `--dry-run` previews group launcher/agent/home without side effects.
- [ ] **Step 2: Implement/verify** any missing wiring; update docs with group scope rules, precedence, example, and the note that harden/learn safety lands in slice 3.
- [ ] **Step 3: Verify** `make check-local-changes` and `make check`; commit `docs: document group-shared project configuration`.
