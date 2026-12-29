---
description: 'TDD plan for slice 1 (#1554): ConfigPaths WorkspaceRoot, group discovery rules, ConfigScopesWithGroups, env/secret loading, validation, and boundary tests.'
read_if: 'Executing slice 1 of the project-group config scope: configpaths discovery/seam, envsecret group loading, staging switch, bare/trust boundary tests.'
---

# Group-Shared Env and Secrets Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Projects under a home-directory group inherit that group's `env`, `env.secret`, and `env.secret.yaml`, using the approved discovery/boundary/trust contract.

**Architecture:** `configpaths` discovers group scopes and exposes them through a temporary `ConfigScopesWithGroups`; existing `ConfigScopes` stays group-free. The VM env/secret load paths use the new function; other readers stay unchanged until slices 2 and 3.

**Tech Stack:** Go, standard library `os`/`path/filepath`, existing configpaths/envsecret/prepare tests.

**Spec:** `.operator-shared/plans/2026-12-28-group-shared-env-secrets.md`

## Global Constraints

- `configpaths` imports no internal package (`internal/configpaths/leaf_package_contract_test.go`).
- Group order: generic user < groups outer→inner < per-slug < project; `WithoutProjectLayer` keeps groups.
- Group roots: strictly inside canonical `$HOME`, `$HOME` excluded, not a git checkout root nor inside one, symlink-resolved `.agents-sandbox` inside home and outside workspace root.
- Anchor on `git.Identity.BindRoot`; bare checkout uses the bare root; outside worktree uses its own root.
- Never log secret values; malformed YAML errors name the file and not its content.
- Follow `AGENTS.md`: TDD, test-file naming, `make lint`/`make fmt`, docs/changelog.

## Review Focus

- Launch from a subdirectory of a checkout uses the checkout root, not the subdirectory or an ancestor repo config.
- Nested repo under an outer git checkout does not inherit `outer/somedir/.agents-sandbox`.
- Symlinked group `.agents-sandbox` into the workspace or escaping home is ignored.
- Bare checkout launched from `bareRoot/main` finds a group above `bareRoot`, never `bareRoot/.agents-sandbox`.
- Group env/secret merges with unchanged YAML-over-legacy tiering; malformed group YAML fails without leaking values.

---

### Task 1: Workspace root and group discovery in `configpaths`

**Files:**
- Create: `internal/configpaths/workspace_root.go`, `internal/configpaths/groups.go`, `internal/configpaths/groups_internal_test.go`
- Modify: `internal/configpaths/configpaths.go`, `internal/configpaths/configpathstest/testmock.go`
- Create: `internal/git/workspace_root.go`, `internal/git/workspace_root_test.go`
- Modify: `cmd/agents-sandbox/main.go`

**Interfaces:**
- Produce `type WorkspaceRootLocator func(cwd string) (string, bool)`, `UseWorkspaceRootLocator(WorkspaceRootLocator)`, `GetWorkspaceRootLocator() WorkspaceRootLocator`, `ConfigPaths.WorkspaceRoot() string`, `git.BindRoot(cwd string) (string, bool)`.
- Unexported `discoverGroupConfigDirs(workspaceRoot, home string) []string` returns canonical group `.agents-sandbox` dirs outer→inner.

- [ ] **Step 1: Write failing tests** in `groups_internal_test.go` and `workspace_root_test.go`:
  - order/nesting: `home/projects/.agents-sandbox` and `home/projects/group/.agents-sandbox` for root `home/projects/group/proj` returns both outer→inner.
  - rejects: root outside home, `home/.agents-sandbox`, candidate/ancestor with `.git`, bare-git-dir ancestor, symlink `.agents-sandbox` into root, symlink escaping home.
  - bare: root `home/group/myproject` finds `home/group/.agents-sandbox`, ignores `root/.agents-sandbox`.
  - locator: injected locator result used; unset locator returns canonical CWD; failed/false returns `""`.
- [ ] **Step 2: Run tests fail:** `go test ./internal/configpaths ./internal/git -run 'Group|WorkspaceRoot'`.
- [ ] **Step 3: Implement** locator/mutex/cache in `workspace_root.go`; real `WorkspaceRoot()`; discovery one-pass outer→inner with git-checkout rejection, home/root containment, symlink checks, per-root+home cache reset by locator install; `configpathstest` mock returns `""` and fail-fast panics; `git.BindRoot` via `ResolveIdentity`; main installs locator beside bare locator.
- [ ] **Step 4: Run tests/lint** and commit `configpaths: discover project-group config directories`.

### Task 2: `ScopeKind` and `ConfigScopesWithGroups` ordering

**Files:**
- Modify: `internal/configpaths/scopes.go`, `internal/configpaths/scopes_test.go`, `internal/configpaths/without_project_test.go`
- Modify: `internal/viperconfig/load.go`/`config.go` only for any exhaustive `ScopeKind` map (group label may be added here or slice 2; it must compile/exhaustive-check)

**Interfaces:**
- Produce `ScopeGroup ScopeKind`; `ConfigScopesWithGroups(paths ConfigPaths, slug string) []ConfigScope`; `ConfigScopes` unchanged (no groups).

- [ ] **Step 1: Write failing tests:** `ConfigScopesWithGroups` on a real-path fixture with two groups returns `[generic, outer group, inner group, per-slug, project]`; empty slug omits per-slug; `WithoutProjectLayer` drops only project; `ConfigScopes` still has no groups.
- [ ] **Step 2: Run fail:** `go test ./internal/configpaths -run 'ConfigScopes'`.
- [ ] **Step 3: Implement** shared builder with include-groups flag; group dirs from `paths.WorkspaceRoot()`/`UserHomeDir()` (none on error/empty); add `ScopeGroup`; update exhaustive maps with a `group config` label so lint/compile passes without enabling group readers.
- [ ] **Step 4: Run tests/lint** and commit `configpaths: add group scopes behind a staging helper`.

### Task 3: Env/secret loading uses group scopes

**Files:**
- Modify: `internal/sandbox/prepare/prepare.go`, `internal/sandbox/prepare/preview.go` (env validation/load call sites)
- Modify: `internal/sandbox/envsecret/env.go`, `secrets.go` (comments/warning copy)
- Tests: `internal/sandbox/envsecret/env_test.go`, `secrets_test.go`, `internal/sandbox/prepare/prepare_test.go`, `preview_test.go`

**Interfaces:**
- Consumes `ConfigScopesWithGroups` from Task 2; `envsecret.LoadEnvAndSecrets`/`ValidateSecretFiles` signatures unchanged.

- [ ] **Step 1: Write failing tests:**
  - `envsecret`: group env and secret YAML load between generic and per-slug (per-slug/project win; legacy/YAML tiering unchanged); malformed group YAML errors naming the group file and no value; warning mentions group report-only.
  - `prepare`: run/preview env load and validation include group env/secrets; an unapproved project layer keeps group env/secrets.
- [ ] **Step 2: Run fail:** targeted tests.
- [ ] **Step 3: Implement** switch the env/secret run/preview call sites from `ConfigScopes` to `ConfigScopesWithGroups`; update envsecret warning copy ("generic-user, group, ...").
- [ ] **Step 4: Run tests/lint** and commit `envsecret: load shared env and secrets from project groups`.

### Task 4: Bare/trust-boundary flow tests and docs

**Files:**
- Tests: `cmd/agents-sandbox/cli_bare_checkout_integration_test.go` or new `cli_group_scope_test.go`; `internal/projecttrust/projection_test.go`; `internal/sandbox/prepare/prepare_sandbox_flow_test.go`
- Docs: `docs/configuration/secrets.md`, `.operator-shared/specs/configuration/config-scopes.md` (fold durable contract when merged), `changelog.d/<fragment>`

**Interfaces:**
- Consumes Tasks 1–3; no new symbols.

- [ ] **Step 1: Write failing tests:** bare checkout launch from `bareRoot/main` loads group above bare root; sibling group secret does not leak; unapproved project config still loads group secret; `projecttrust.Compute` ignores group files; dry-run preview shows group-loaded secret spec without side effects.
- [ ] **Step 2: Fix any wiring gaps and verify.**
- [ ] **Step 3: Update docs** (group scope rules, precedence, example, staging note not user-facing) and add changelog fragment.
- [ ] **Step 4: Verify** `make check-local-changes` and `make check`; commit `docs: document group-shared env and secrets`.
