---
description: 'TDD plan for #1556 slice 2b: group agent config dirs, approval projection/guard, ConfigSource scope kinds, config agent labels.'
read_if: 'Executing the group agent config slice of #1556; projecttrust group agent-tree projection/guard, reprovision ConfigSource group scopes and labels, config agent/config provision group behavior.'
---

# Group-Shared Agent Configuration Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A project group's `<agent-config-dir>` snippets and mirror files apply to projects beneath it, are covered by per-group approval, and are labelled `group:` in `config agent`/fallback warnings, while group `home:` content remains group-free.

**Architecture:** Extend the group projection/guard in `projecttrust` with `KindFile` inputs and directory-subtree roots for every registered agent config dir (`primary` + aliases). Switch `reprovision.LoadConfigFilesForHost` agent-config resolution to `ConfigScopesWithGroups`, keep `loadHomeFiles`/`loadHooks` on group-free `ConfigScopes`, and carry `ScopeKind` alongside `ConfigSource.UserDirs`/`PrimaryUserDirs` for display labels.

**Tech Stack:** Go, existing `agent`, `configpaths`, `projecttrust`, `projectguard`, `reprovision`, and `cmd/agents-sandbox` tests.

**Spec:** `.operator-shared/plans/2026-12-31-group-agent-config.md`

## Global Constraints

- Group discovery, boundary checks, canonical paths, and ordering are unchanged: generic user < group scopes outer→inner < per-slug user < project; `WithoutProjectLayer` keeps groups.
- Group approval is separate from project approval in `RootState.group_trust`; a group agent-config file added, changed, or removed requires re-approval once per canonical group dir. Never record it in `project_trust`.
- Group agent-config approval projects every file under each registered agent's config dir (`primary` and every `ConfigDirAlias`) as `KindFile`, with the project layer's digest/line representation; missing dirs add nothing.
- The group guard covers each consumed `<group>/<agent-config-dir>` as a directory subtree root, never the whole group directory; unrelated shared-dir files stay readable. Existing launcher-config exact-file and env/secret guards stay unchanged.
- No automatic writes to group files; no group Dockerfile; no secret substitution change; agent credentials get no new semantics.
- Group `home:` manifests, home files, hooks, and `config home` mappings remain group-free in this slice. `LoadConfigFilesForHost` passes group-free `configpaths.ConfigScopes` dirs to `loadHomeFiles` and `loadHooks`; `NewResolver` home layers stay group-free.
- `config agent` and fallback warnings render `group: "<path>"` for `ScopeGroup` and `user: "<path>"` for user scopes from carried scope kinds, never path parsing. With no groups, output stays byte-identical.
- Follow `AGENTS.md`: TDD, tests in owning files, `make fmt`, `make lint`, full `make check`, docs/changelog.

## Review Focus

1. A group agent-config file changed, added, or removed after approval must change the projection/require re-approval and the guard must refuse it rather than silently reading new bytes or dropping old ones.
2. A shared group directory must guard only consumed agent-config subtrees: unrelated files in the group directory and sibling non-agent files must stay readable; missing agent dirs must still be guarded if populated later.
3. The primary/alias namespace choice must be one global decision across generic user, all groups, per-slug user, and project: a group primary wins everywhere over a generic legacy dir (with the existing fallback warning), and a group alias participates when no primary exists.
4. Group snippets and mirror files must merge in generic < outer group < inner group < per-slug < project order, with later scopes overriding earlier ones by config key/VM target.
5. Even when a group has a launcher `home:` manifest and agent files, this slice must not read group home files or hooks, must not consume unapproved group home inputs, and must not write group files.

## File Map

- `internal/agent/config_dir.go` — shared registered-agent config-dir name helper.
- `internal/projecttrust/group.go` — group projection/guard extension for agent-config trees.
- `internal/sandbox/reprovision/config_files.go` — group-aware agent config source, kind metadata, home/hooks staging split.
- `cmd/agents-sandbox/commands_config.go` — `config agent` group/user labels.
- `.operator-shared/specs/configuration/config-scopes.md`, `.operator-shared/specs/configuration/project-config-trust.md`, `docs/configuration/agent.md`, `docs/commands.md`, `changelog.d/` — durable contracts/docs/changelog.

---

### Task 1: Group approval projects and guards group agent-config trees

**Files:**
- Modify: `internal/agent/config_dir.go`, `internal/projecttrust/group.go`, `cmd/agents-sandbox/trust.go`
- Test: `internal/agent/config_dir_test.go`, `internal/projecttrust/group_test.go`, `internal/projecttrust/projection_test.go`

**Interfaces:**
- Produces `func agent.RegisteredConfigDirNames() []string`: every registered agent's primary `ConfigDirName()` followed by each `ConfigDirAliases()`, deduplicated preserving first-seen order and sorted by `agent.Names()`. `cmd/agents-sandbox`'s `allAgentConfigDirNames` delegates to it.
- `ComputeGroup(groupDir string) (Projection, error)` adds one `KindFile` input per file under `ConfigScope{Kind: ScopeGroup, Dir: resolvedPath(groupDir)}.AgentConfigDir(name)` for each `agent.RegisteredConfigDirNames()` name. Existing launcher-config/env/secret inputs stay unchanged; missing dirs add nothing; unreadable walk entries are skipped as `addTree` does today.
- `GroupGuardLayer(groupDir string, projection Projection) GuardLayer` keeps existing `ExactFileRoots` (every `ConfigFileCandidates` path plus env/secret files) and adds each `<groupDir>/<name>` agent-config dir to `Roots`. The guard must not add the whole group directory to `Roots`.

- [ ] **Step 1: Write failing tests**

In `internal/agent/config_dir_test.go`, add:

```go
func TestRegisteredConfigDirNamesIncludesPrimaryAndAliasesOnce(t *testing.T)
// opencode2 is registered with primary "opencode2" and alias "opencode".
// Assert the result contains both, and counts "opencode" once (deduplicated).
```

Update `TestComputeGroupProjectsOnlyConsumedInputs` in `group_test.go` to write real files under `.agents-sandbox/opencode2/opencode-model.json` and `.agents-sandbox/opencode/tui.json` (the alias), and assert both appear as `KindFile` inputs with their content entries and digests. Keep asserting the group `Dockerfile` and an unrelated group file (`notes.txt`) are excluded. Add in `group_test.go`:

```go
func TestComputeGroupAgentConfigTreeChangesRequireApproval(t *testing.T)
// Baseline: group has opencode2/opencode-model.json. Approve via Evaluate.
// Subtests: changed content, added file (opencode2/extra.json), removed file.
// Each changed projection must make Evaluate(...).Approved false; unchanged must approve.

func TestComputeGroupProjectsMalformedAgentConfigAsContent(t *testing.T)
// Malformed JSON snippet under opencode2 is still a KindFile input with its
// content/digest and ComputeGroup succeeds (agent parsing happens at read time).
```

In `projection_test.go` (following the existing install/cleanup pattern around `projectguard.Install`), add:

```go
func TestGuardLayersVerifiesGroupAgentConfigReads(t *testing.T)
// groupDir/opencode2/snippet.json approved; ReadFile succeeds; rewrite it;
// ReadFile returns projectguard.ErrNotApproved.

func TestGuardLayersRefusesGroupAgentConfigFileAddedAfterApproval(t *testing.T)
// Table over "existing agent dir" (opencode2/new.json) and "absent agent dir"
// (codex/notes.md added under a missing consumed dir); ReadFile returns ErrNotApproved.

func TestGuardLayersRefusesRemovedGroupAgentConfigFile(t *testing.T)
// groupDir/opencode2/snippet.json approved; remove it;
// projectguard.Missing(path) returns ErrNotApproved.

func TestGuardLayersKeepsUnrelatedSharedGroupFilesReadable(t *testing.T)
// groupDir has config.yaml, opencode2/snippet.json, notes.txt, and
// not-an-agent/notes.txt; guard all; ReadFile(notes.txt) and
// ReadFile(not-an-agent/notes.txt) both succeed.
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `make test PKGS='./internal/agent ./internal/projecttrust'`
Expected: FAIL because `RegisteredConfigDirNames` is missing, agent files are not projected, and the guard has no agent-config subtree roots.

- [ ] **Step 3: Implement the helper and group projection/guard**

- Add `RegisteredConfigDirNames` in `internal/agent/config_dir.go`; update `cmd/agents-sandbox/trust.go`'s `allAgentConfigDirNames` to delegate.
- In `ComputeGroup`, build the resolved group scope and call `collector.addTree(scope.AgentConfigDir(name))` for each registered name after the launcher-config read (alongside existing env/secret reads). Keep parse/read error behavior for launcher config/env/secrets unchanged.
- In `GroupGuardLayer`, append `scope.AgentConfigDir(name)` to the layer's `Roots` for each registered name; keep `ExactFileRoots` as config candidates + env/secret files. Update the `ComputeGroup`/`GroupGuardLayer` comments to state the consumed agent-config tree scope and exact-subtree-vs-whole-dir boundary.

- [ ] **Step 4: Run tests to verify they pass**

Run: `make test PKGS='./internal/agent ./internal/projecttrust'`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/agent/config_dir.go internal/agent/config_dir_test.go \
  internal/projecttrust/group.go internal/projecttrust/group_test.go \
  internal/projecttrust/projection_test.go cmd/agents-sandbox/trust.go
git commit -m "projecttrust: approve group agent config trees"
```

---

### Task 2: Reprovision reads group agent config and carries source kinds

**Files:**
- Modify: `internal/sandbox/reprovision/config_files.go`
- Test: `internal/sandbox/reprovision/config_files_test.go`, `internal/sandbox/reprovision/config_scopes_test.go`

**Interfaces:**
- `ConfigSource` gains `UserDirKinds []configpaths.ScopeKind` and `PrimaryUserDirKinds []configpaths.ScopeKind`, each parallel to `UserDirs`/`PrimaryUserDirs` in order. Both are filled from the ordered user scope kinds in `ResolveConfigSource`; an empty group-free scope list stays aligned.
- `func describeConfigScopes(userDirs []string, userKinds []configpaths.ScopeKind, projectDir string, onlyExisting bool) string`: for each emitted user dir, label `group` when its kind is `ScopeGroup`, else `user`; project stays `project`. Keep existing `onlyExisting` and ordering behavior.
- `ResolveConfigSource` treats every non-project scope (generic, group scopes, per-slug) as a user scope in the existing candidate arrays; namespace selection remains one global primary-then-alias decision over all candidates, with `Fallback` set to the chosen alias and selected dirs/kinds aligned.
- `LoadConfigFilesForHost` derives agent scopes from one `paths := configpaths.Get()` call with `configpaths.ConfigScopesWithGroups(paths, configSlug)`; it passes `configpaths.ScopeDirs(configpaths.ConfigScopes(paths, configSlug))` only to `loadHooks` and `loadHomeFiles` (transitional group-free split). Fallback warning calls pass the matching kinds to `describeConfigScopes`.

- [ ] **Step 1: Write failing tests**

Update existing `ConfigSource` expectations in `config_files_test.go` (add `UserDirKinds`/`PrimaryUserDirKinds` to `TestResolveConfigSource`) and existing `describeConfigScopes` calls to the new signature. Update the no-group expectations to `[ScopeGenericUser]` or `[ScopeGenericUser, ScopePerSlugUser]` as appropriate.

Add a real-path helper in `config_scopes_test.go`:

```go
func withNestedGroupAgentConfigs(t *testing.T) (outerConfigDir, innerConfigDir, projectRoot string)
// Isolate HOME/XDG env, install configpathstest.WithRealConfigPaths, create
// home/group/.agents-sandbox and home/group/inner/.agents-sandbox plus a project
// under inner, chdir to the project, and install a workspace-root locator
// returning projectRoot. Mirror viperconfig's group launcher fixture.
```

Add in `config_files_test.go` (or `config_scopes_test.go` where group scope tests live):

```go
func TestResolveConfigSourceIncludesGroupScopesInOrder(t *testing.T)
// Generic, outer, inner, per-slug, project scopes; create opencode2 dirs in
// several scopes; assert UserDirs == [generic/opencode2, outer/opencode2,
// inner/opencode2, perSlug/opencode2], UserDirKinds == [GenericUser, Group,
// Group, PerSlugUser], and ProjectDir/source kinds stay aligned.

func TestResolveConfigSourceGroupNamespaceChoice(t *testing.T)
// Subtests:
// - "group primary wins over generic legacy": generic has opencode, group has
//   opencode2; Fallback == "" and UserDirs use opencode2 in every scope.
// - "group alias selected when no primary exists": only generic/group opencode
//   aliases exist; Fallback == "opencode" and every UserDir uses opencode.

func TestDescribeConfigScopesLabelsGroupsAndUsers(t *testing.T)
// Existing generic, group, and per-slug dirs plus project; output contains
// `user: "<generic>"`, `group: "<group>"`, `user: "<per-slug>"`, `project: "<project>"`.

func TestLoadConfigFilesMergesGroupAgentConfigInPrecedenceOrder(t *testing.T)
// Generic, outer group, inner group, per-slug, project snippets set the same
// key; assert each later scope wins and cf.Sources/cf.Source align.

func TestLoadConfigFilesMirrorsGroupAgentConfigInPrecedenceOrder(t *testing.T)
// Same VM mirror target under generic/group/per-slug/project; assert the
// winning content and group mirror path land in cf.Mirror.

func TestLoadConfigFilesFallbackWarningLabelsGroupSource(t *testing.T)
// Generic/group use legacy opencode dirs, no opencode2 dir; LoadConfigFilesForHost
// warns naming both `user: "<...>"` and `group: "<...>"`.

func TestLoadConfigFilesKeepsGroupHomeAndHooksGroupFree(t *testing.T)
// Group config.yaml declares home: + a group-local source/hook and an agent
// snippet exists; agent snippet still merges, but cf.HomeFiles/cf.Hooks contain
// no group entry and no group home source.

func TestLoadConfigFilesSkipsMalformedGroupSnippetWithWarning(t *testing.T)
// A malformed group snippet is still approved content at the projection layer
// but is reported in cf.Skipped (and skipped by the loader) like any other
// unparsable snippet.

func TestSuggestedSnippetDirWithGroupScopes(t *testing.T)
// No agent dirs -> SuggestedSnippetDir is generic user dir; only a group agent
// dir existing -> SuggestedSnippetDir is empty (group is an existing scope).
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `make test PKGS='./internal/sandbox/reprovision'`
Expected: FAIL because `ConfigSource` lacks kinds, group scopes are not passed to `ResolveConfigSource`, and `LoadConfigFilesForHost` uses group-free scopes.

- [ ] **Step 3: Implement the group-aware reader and labels**

- Add `UserDirKinds`/`PrimaryUserDirKinds` to `ConfigSource`, populate both in `ResolveConfigSource` from the ordered user scopes, and update its selection assignments so fallback aliases keep kinds aligned.
- Change `describeConfigScopes` to accept `userKinds` and render `group`/`user` labels from kind; update all callers (fallback warning passes `src.UserDirKinds`/`src.PrimaryUserDirKinds`).
- In `LoadConfigFilesForHost`, resolve `src` from `ConfigScopesWithGroups`, use one `paths := configpaths.Get()` for both scope lists, and pass `configpaths.ScopeDirs(configpaths.ConfigScopes(paths, configSlug))` only to `loadHooks`/`loadHomeFiles`. Update its doc comment to state the group-aware agent config vs group-free home/hooks split. Leave `NewResolver` home loading untouched.

- [ ] **Step 4: Run tests to verify they pass**

Run: `make test PKGS='./internal/sandbox/reprovision'`
Expected: PASS, including existing no-group tests with unchanged output/sources.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/reprovision/config_files.go \
  internal/sandbox/reprovision/config_files_test.go \
  internal/sandbox/reprovision/config_scopes_test.go
git commit -m "reprovision: read group agent config and carry scope kinds"
```

---

### Task 3: `config agent` labels groups and CLI gate/provision coverage

**Files:**
- Modify: `cmd/agents-sandbox/commands_config.go`
- Test: `cmd/agents-sandbox/cli_config_test.go`, `cmd/agents-sandbox/trust_test.go`

**Interfaces:**
- `printConfigAgent` keeps its signature; for each `userDirs` entry it prints `  group: <describeConfigDir(dir)>` when the parallel `source.UserDirKinds[i] == configpaths.ScopeGroup`, otherwise `  user: <describeConfigDir(dir)>`. Project stays `  project: ...`; fallback header wording (`primary` / `legacy fallback "<ns>"`) stays unchanged.
- No new command or flag; `config provision` already consumes `LoadConfigFilesForHost`, so approved group agent config materializes to `--target` and unapproved groups warn/omit through the gate.

- [ ] **Step 1: Write failing tests**

In `cli_config_test.go`, add a real-path group fixture test near the config-agent tests:

```go
func TestConfigAgentShowsGroupAndUserDirs(t *testing.T)
// Use configPathsGroupFixture (or a small real-path helper) with generic,
// outer group, inner group, per-slug, project opencode2 dirs; write a group
// snippet; approveGroupConfigs(t); execute `config agent opencode2`; assert
// stdout lines in order: user generic, group outer, group inner, user per-slug,
// project, and that the group snippet merged.

func TestConfigAgentOmitsUnapprovedGroup(t *testing.T)
// Same group agent dir without approval; execute `config agent`; assert no
// group config-dir line and WarnCalls name the group dir and "not approved yet".
```

Keep existing no-group config-agent assertions (`TestConfigAgentMarksMissingConfigDirs`, `TestConfigAgentDoesNotMarkExistingConfigDir`) unchanged; add a no-group assertion that no `group:` line appears if not already covered.

Add in `cli_config_test.go`:

```go
func TestConfigProvisionMaterializesApprovedGroupAgentConfig(t *testing.T)
// Real-path group with approved opencode2 snippet; execute
// `config provision --target <tmp> opencode2`; read
// <tmp>/.config/opencode/opencode.jsonc and assert the group value landed.

func TestConfigProvisionOmitsUnapprovedGroupAgentConfig(t *testing.T)
// Same setup without group approval; assert the target merged config has no
// group value and WarnCalls name the unapproved group.
```

In `trust_test.go`, add:

```go
func TestGateApprovesGroupAgentConfigAndReapprovesOnChange(t *testing.T)
// newGroupGateFixture; write group/opencode2/opencode-model.json; interactive
// gate records group approval and group dirs include groupConfig; change file
// content; gate without terminal returns ErrGroupApprovalRequired and leaves
// recorded approval unchanged; interactive re-approval records the new projection.
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `make test PKGS='./cmd/agents-sandbox'`
Expected: FAIL because `printConfigAgent` still labels every user dir `user:` and the new group/gate tests do not yet see group labels/behavior.

- [ ] **Step 3: Implement `config agent` labels**

In `commands_config.go` `printConfigAgent`, choose the label from the parallel `source.UserDirKinds` entry (defaulting to `user` when kinds are absent), preserving the existing `describeConfigDir` formatting and order. Do not parse paths or change `config provision` output. Update the `printConfigAgent`/`ConfigSource` comments where they describe labels.

- [ ] **Step 4: Run tests to verify they pass**

Run: `make test PKGS='./cmd/agents-sandbox'`
Expected: PASS, including existing no-group config-agent output tests without edits.

- [ ] **Step 5: Commit**

```bash
git add cmd/agents-sandbox/commands_config.go \
  cmd/agents-sandbox/cli_config_test.go cmd/agents-sandbox/trust_test.go
git commit -m "config: label project-group agent config dirs in config agent"
```

---

### Task 4: Durable specs, user docs, changelog, and full verification

**Files:**
- Modify: `.operator-shared/specs/configuration/config-scopes.md`
- Modify: `.operator-shared/specs/configuration/project-config-trust.md`
- Modify: `docs/configuration/agent.md`
- Modify: `docs/commands.md`
- Create: `changelog.d/<guessed-number>.added.md` via `./scripts/devtool.sh new-changelog-fragment added '<description> (#1556)'` (no PR number argument; rename to the actual PR number once the PR exists)

- [ ] **Step 1: Update durable contracts and user docs**

- `config-scopes.md`: agent config dirs now consume `ConfigScopesWithGroups` through `reprovision.ResolveConfigSource`/`LoadConfigFilesForHost`; `ConfigSource` carries `UserDirKinds`/`PrimaryUserDirKinds`; group scopes participate in the global primary/alias namespace decision and snippet/mirror precedence; home/hooks remain group-free in this slice; group projection/guard includes agent-config trees (`KindFile`) and exact-subtree roots for each agent-config dir; group files are never written; no group home input is consumed.
- `project-config-trust.md`: group projection/guard clauses include every file under each registered agent config dir as `KindFile`, and group guard roots for each `<group>/<agent-config-dir>` subtree (not the whole group dir); unrelated files in a shared group directory stay readable; malformed/unreadable agent content keeps existing read/parse/warning behavior; approval stays in `RootState.group_trust`, never `project_trust`.
- `docs/configuration/agent.md`: add the project-group scope to the launcher config-dir precedence list (`~/.config/agents-sandbox/<agent>/` < `<group>/.agents-sandbox/<agent>/` < `~/.config/agents-sandbox/<slug>/<agent>/` < `.agents-sandbox/<agent>/`), update snippet merge/mirror scope lists and namespace migration wording to include groups, and note group approval/labels.
- `docs/commands.md` (`config agent`): show a `group:` line in the config-dir output example, explain `group:` vs `user:` labels and `(missing)`, and state unapproved groups are warned/omitted; update `config provision` wording to note approved group agent config is read too.
- Create the changelog fragment describing group-shared agent config/snippets/mirrors and `config agent` group labels.

- [ ] **Step 2: Run formatting and docs gates**

Run: `make fmt` (if needed) then `make check-docs`
Expected: PASS.

- [ ] **Step 3: Run the full final gate**

Run: `make check`
Expected: every target PASS, including lint, test, compile-all, brain-check, and docs-linkcheck.

- [ ] **Step 4: Commit**

```bash
git add .operator-shared/specs/configuration/config-scopes.md \
  .operator-shared/specs/configuration/project-config-trust.md \
  docs/configuration/agent.md docs/commands.md changelog.d/*.added.md
git commit -m "docs: document group-shared agent config"
```
