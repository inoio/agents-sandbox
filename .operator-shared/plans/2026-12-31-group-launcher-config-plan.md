---
description: 'TDD plan for #1556 slice 2a: group launcher config, group approval projection/guard, per-slug writer redirect, config paths rows/hint.'
read_if: 'Executing the group launcher config slice of #1556; projecttrust ComputeGroup/GroupGuardLayer, viperconfig ConfigLayers/NewResolver, PersistSetting group owner, config paths group display.'
---

# Group-Shared Launcher Config Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A project group's launcher config file applies to projects beneath it, is covered by per-group approval, is shown by `config paths`, and is never written automatically.

**Architecture:** Extend the existing group projection/guard in `projecttrust` for the group launcher config file, switch `viperconfig.ConfigLayers` to `ConfigScopesWithGroups` (leaving group `home:` layers group-free for the next slice), redirect `resourceproposal.PersistSetting` from a group owner to the per-slug override, and render group rows/hint in `config paths`.

**Tech Stack:** Go, existing `configpaths`, `projecttrust`, `viperconfig`, `resourceproposal`, and `cmd/agents-sandbox` tests.

**Spec:** `.operator-shared/plans/2026-12-31-group-launcher-config.md`

## Global Constraints

- Group discovery, boundary checks, canonical paths, and ordering are unchanged: generic user < groups outer→inner < per-slug user < project; `WithoutProjectLayer` keeps groups.
- Group approval is separate from project approval in `RootState.group_trust`; a group launcher config change requires approval once per canonical group dir. Never record it in `project_trust`.
- No automatic writes to group files; no group Dockerfile; no secret substitution change.
- Group `home:` layers and agent config remain group-free in this slice.
- Output without groups stays byte-identical; the group hint appears only when group layers are present.
- Follow `AGENTS.md`: TDD, tests in owning files, `make fmt`, `make lint`, full `make check`, docs/changelog.

## Review Focus

1. A group config file added or removed after approval must be refused, not read as a new lower/upper layer or silently dropped.
2. A group dir that is also a user config dir must guard only consumed group files; an unrelated user file must stay readable.
3. `PersistSetting` must never create/edit a group `config.yaml`; its per-slug override must beat the group value on the next resolution.
4. With no groups, launcher config merging, setting owner/value, and `config paths` output must stay byte-identical.
5. Malformed or unapproved group config must fail/omit under the existing gate policy without leaking config values.

---

### Task 1: Group approval projects and guards the launcher config file

**Files:**
- Modify: `internal/projecttrust/group.go`
- Test: `internal/projecttrust/group_test.go`, `internal/projecttrust/projection_test.go`

**Interfaces:**
- `ComputeGroup(groupDir string) (Projection, error)` adds a `KindLauncherConfig` input for the group's first existing `config.{yaml,yml,json,jsonc,json5}` file; entries are `settingEntries` of `viperconfig.ParseLayerSettings`.
- `GroupGuardLayer(groupDir string, projection Projection) GuardLayer` keeps every `ConfigFileCandidates(groupDir)` path in `ExactFileRoots` alongside env/secret file roots, whether or not a config currently exists.
- Private helper: `func (c inputCollector) addGroupLauncherConfigFile(groupDir string) error`.

- [ ] **Step 1: Update the existing projection test and add failing tests**

In `TestComputeGroupProjectsOnlyConsumedInputs` (rename comment only), expect `KindLauncherConfig` in addition to `KindEnv`/`KindSecrets`, assert `rendered` contains `memory: "8G"`, include a `home:` key in the launcher config fixture and assert that key is also bound as launcher config, and keep asserting Dockerfile/agent dir are excluded. Add in `group_test.go`:

```go
func TestComputeGroupRejectsMalformedLauncherConfig(t *testing.T) {
    // config.yaml: "memory: [unclosed\n"
    _, err := ComputeGroup(groupDir)
    require.Error(t, err)
}
```

Add in `projection_test.go` (install/cleanup `projectguard` as existing tests do):

```go
func TestGuardLayersVerifiesGroupLauncherConfigRead(t *testing.T)
// config.yaml "memory: 8G\n"; ComputeGroup + GroupGuardLayer; ReadFile succeeds;
// rewrite "memory: 4G\n"; ReadFile returns projectguard.ErrNotApproved.

func TestGuardLayersRefusesGroupLauncherConfigAddedAfterApproval(t *testing.T)
// group with env only; ComputeGroup + GroupGuardLayer; then write config.yaml;
// projectguard.ReadFile(configPath, os.ReadFile) returns ErrNotApproved.

func TestGuardLayersRefusesRemovedGroupLauncherConfig(t *testing.T)
// group with config.yaml; ComputeGroup + GroupGuardLayer; remove config.yaml;
// projectguard.Missing(filepath.Join(groupDir, "config.yaml")) returns ErrNotApproved.

func TestGuardLayersKeepsUnrelatedSharedGroupFileReadable(t *testing.T)
// group with config.yaml and unrelated.txt; guard; ReadFile(unrelated.txt) succeeds.
```

Cover a non-YAML extension in `TestGuardLayersVerifiesGroupLauncherConfigRead` as a table over `config.yaml` and `config.json5` (or add a `config.json5` subtest) so guarding is not YAML-only.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/projecttrust -run 'TestComputeGroup|TestGuardLayers.*GroupLauncherConfig|TestGuardLayersKeepsUnrelated'`
Expected: FAIL because the group projection has no launcher config input and the guard omits config candidates.

- [ ] **Step 3: Implement projection and guard changes**

- In `ComputeGroup`, after creating the collector, call `collector.addGroupLauncherConfigFile(resolvedPath(groupDir))` before reading env/secret files.
- Implement `addGroupLauncherConfigFile`: `configpaths.FindConfigFile(groupDir)`; if absent return nil; read with `collector.readParsedFile(path)`; parse with `viperconfig.ParseLayerSettings(path, data)`; `collector.add(Input{Path: path, Kind: KindLauncherConfig, Entries: settingEntries(settings)})`. Return parse/read errors unchanged.
- In `GroupGuardLayer`, build `ExactFileRoots` as `configpaths.ConfigFileCandidates(scope.Dir)` followed by the existing env/secret paths. Keep the existing group identity capture and spelled-dir behavior.
- Update the `ComputeGroup`/`GroupGuardLayer` comments to name launcher config plus env/secrets and exact-file scoping.

- [ ] **Step 4: Run the targeted tests and package tests**

Run: `go test ./internal/projecttrust`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/projecttrust/group.go internal/projecttrust/group_test.go internal/projecttrust/projection_test.go
git commit -m "projecttrust: approve group launcher config"
```

---

### Task 2: Viper layers and resolver read group launcher config

**Files:**
- Modify: `internal/viperconfig/load.go`
- Test: `internal/viperconfig/load_test.go`

**Interfaces:**
- `ConfigLayers(paths configpaths.ConfigPaths, slug string) []ConfigLayer` derives file layers from `configpaths.ConfigScopesWithGroups(paths, slug)`.
- `NewResolver` merges file layers through `ConfigLayers`; its `homeconfig.LoadLayers` call stays on `configpaths.ConfigScopes(paths, slug)` in this slice.
- Test helper in `load_test.go`: `func withGroupLauncherConfig(t *testing.T) (groupDir, projectRoot string)` using real config paths, isolated `HOME`/XDG env, a group `.agents-sandbox`, a project under it, and a workspace-root locator returning the project root.

- [ ] **Step 1: Write failing tests in `load_test.go`**

```go
func TestConfigLayersIncludesGroupLauncherConfig(t *testing.T)
// generic config + group config exist. Names are exactly:
// "generic user config", "group config", "per-project user config",
// "project config", "env", "flags".
// Group Path == groupDir and Present true; when group config is absent
// the group layer is still present with Present false.

func TestNewResolverMergesGroupLauncherConfigInPrecedenceOrder(t *testing.T)
// generic: cpus=2, tmp-size=1G
// group:   cpus=4, tmp-size=4G
// per-slug: cpus=6
// project:  cpus=8
// Initially expect generic vs group (group cpus=4, tmp-size=4G);
// then with per-slug cpus=6; then with project cpus=8.
// Use the existing mock/no-group test for unchanged output.

func TestNewResolverKeepsGroupHomeLayersGroupFree(t *testing.T)
// group config has "cpus: 4" and a home entry ".group-only: source".
// Resolver has cpus 4, but cfg.Home contains no layer with Dir == groupDir.
```

Use the helper to create/files cleanly; delete the per-slug/project files between precedence phases or write fresh fixtures per subtest.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/viperconfig -run 'TestConfigLayersIncludesGroupLauncherConfig|TestNewResolverMergesGroupLauncherConfigInPrecedenceOrder|TestNewResolverKeepsGroupHomeLayersGroupFree'`
Expected: FAIL because `ConfigLayers` uses the group-free `ConfigScopes`.

- [ ] **Step 3: Implement the reader switch**

- Change `ConfigLayers` to call `configpaths.ConfigScopesWithGroups(paths, slug)`.
- Keep the existing env/flags file-layer rows appended after the scopes.
- Update `ConfigLayers`/`NewResolver` comments to include `groups outer to inner` for file layers.
- Leave the `homeconfig.LoadLayers` call on `configpaths.ConfigScopes` with a short contract comment that group home content is staged for the home slice.
- Do not change validation, defaults, mount source recording, or flag/env precedence.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/viperconfig`
Expected: PASS, including the existing no-group `TestConfigLayersOrderAndPaths`.

- [ ] **Step 5: Commit**

```bash
git add internal/viperconfig/load.go internal/viperconfig/load_test.go
git commit -m "viperconfig: merge project-group launcher config"
```

---

### Task 3: Owner lookup sees groups; automatic writes use the per-slug override

**Files:**
- Modify: `internal/sandbox/resourceproposal/proposal.go`
- Test: `internal/viperconfig/setting_writer_test.go`, `internal/sandbox/resourceproposal/proposal_test.go`

**Interfaces:**
- Public `viperconfig.LayerSettingOwner` and `SettingValue` now naturally report group layers through `ConfigLayers`.
- Private helper in `resourceproposal`: `func isGroupLayerOwner(paths configpaths.ConfigPaths, slug, dir string) bool` returns true when `ConfigLayers` contains a `LayerNameGroupConfig` layer at `dir`.
- `resolveSettingOwnerDir` treats a group owner as no writable owner and selects `paths.UserSlugConfigDir(slug)`; project ownership remains project.

- [ ] **Step 1: Write failing tests**

In `setting_writer_test.go` (reuse `withGroupLauncherConfig` from the same package):

```go
func TestLayerSettingOwnerPicksGroupLayer(t *testing.T)
// generic memory=2G; group memory=4G; per-slug/project absent.
// LayerSettingOwner(paths, settingSlug, "memory") == groupDir;
// SettingValue(...) == "4G".

func TestLayerSettingOwnerRanksGroupsBetweenGenericAndPerSlug(t *testing.T)
// generic memory=2G; group memory=4G; per-slug memory=6G; project memory=8G.
// Owner begins project; remove project -> per-slug; remove per-slug -> group.
```

In `proposal_test.go`, add a real-path helper `withGroupConfigOwner(t *testing.T) (groupConfigDir string)` (mirror the real-path/HOME/XDG/workspace-locator setup used by group fixtures), then:

```go
func TestPersistSettingWritesPerSlugOverrideWhenGroupOwnsKey(t *testing.T)
// group config.yaml: "memory: 4G\n"; unset AGENTS_SANDBOX_MEMORY.
// dir, err := PersistSetting(... "memory", "6144M", false)
// require.NoError; require.Equal(cp.UserSlugConfigDir(testSlug), dir)
// group file still contains exactly "memory: 4G\n"
// resolveMemory(t, testSlug) == "6144M"

func TestPersistSettingStillWritesProjectWhenProjectOverridesGroup(t *testing.T)
// group memory=4G + project memory=5G; PersistSetting returns project dir,
// writes project file, group file unchanged, resolved memory=6144M.
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/viperconfig ./internal/sandbox/resourceproposal -run 'TestLayerSettingOwnerPicksGroup|TestLayerSettingOwnerRanksGroups|TestPersistSetting.*Group'`
Expected: owner tests may pass after Task 2; the `PersistSetting` group test FAILS because it targets the group dir.

- [ ] **Step 3: Implement the writer redirect**

In `resolveSettingOwnerDir`:

```go
dir, ok := viperconfig.LayerSettingOwner(paths, slug, key)
if !ok || isGroupLayerOwner(paths, slug, dir) {
    dir = paths.UserSlugConfigDir(slug)
}
```

Keep `requireWritableConfigDir`, lock selection, shadow checks, and project approval handling unchanged. Add a comment that a group is shared/read-only to automation, and the per-slug override outranks it.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/viperconfig ./internal/sandbox/resourceproposal`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/resourceproposal/proposal.go internal/sandbox/resourceproposal/proposal_test.go internal/viperconfig/setting_writer_test.go
git commit -m "resourceproposal: write per-slug override for group-owned settings"
```

---

### Task 4: `config paths` shows group layers and the group hint

**Files:**
- Modify: `cmd/agents-sandbox/commands_config.go`
- Test: `cmd/agents-sandbox/cli_config_paths_test.go`, `cmd/agents-sandbox/trust_test.go`

**Interfaces:**
- `printConfigLayers(ui termio.Output, layers []viperconfig.ConfigLayer, repoSlug string)` prints the supplied layers; it no longer calls `ConfigLayers` itself.
- `configPathsHint(layers []viperconfig.ConfigLayer) string` returns the existing sentence with no group layers, and appends exactly:
  `" Directory-group settings belong in that group's .agents-sandbox/config.yaml."`
  when any layer has `Name == viperconfig.LayerNameGroupConfig`.
- `buildConfigPathsCmd` computes `layers := viperconfig.ConfigLayers(configpaths.Get(), effectiveConfigSlug(identity))` once, uses them for output and hint, and preserves quiet behavior (block suppressed, hint still printed).

- [ ] **Step 1: Write failing tests**

Update the test helper in `cli_config_paths_test.go` to `configPathsHint(hasGroups bool) string` and existing callers to `false`. Add a real-path nested-group test (using the existing group command fixture conventions or a small helper that sets `HOME`/XDG dirs, real config paths, workspace-root locator, and chdirs to the project root):

```go
func TestConfigPathsPrintsApprovedGroupLayersInOrder(t *testing.T)
// home/group/.agents-sandbox/config.yaml (outer, present)
// home/group/inner/.agents-sandbox/ (inner, no config -> missing)
// project under inner hydrates the workspace root; approveGroupConfigs(t);
// run the root command with args "config", "paths".
// Stdout contains, in order:
//   group config  <outer group configh dir>
//   group config  <inner group config dir>  (missing)
// between generic user and per-project user, then project/env/flags; hint
// contains the exact group suffix; existing no-group TestConfigPaths... passes
// with the unchanged old hint.

func TestConfigPathsQuietStillPrintsGroupHint(t *testing.T)
// --quiet suppresses layer block but InfoCalls contains the group hint.
```

In `trust_test.go`, add a gate test:

```go
func TestGateApprovesGroupLauncherConfigAndReapprovesOnChange(t *testing.T)
// newGroupGateFixture; write group config.yaml "cpus: 4\n"; interactive UI.
// gate(cmdRun) records group approval and group dirs include groupConfig.
// rewrite config.yaml "cpus: 6\n"; without terminal gate returns
// ErrGroupApprovalRequired; with terminal approval records the new projection.
```

Also assert a malformed group config on a non-applying gate warns/ignores without leaking content (or rely on existing group malformed tests if they cover the same gate path; add only if the new config branch is not exercised).

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./cmd/agents-sandbox -run 'TestConfigPaths|TestGateApprovesGroupLauncherConfig'`
Expected: FAIL because `ConfigLayers` rows are present after Task 2 but the hint has no group sentence and `printConfigLayers` signature still owns the lookup.

- [ ] **Step 3: Implement the command changes**

- Refactor `buildConfigPathsCmd` as above.
- Replace the hard-coded hint in `RunE` with `configPathsHint(layers)`.
- Keep stdout rows and quiet behavior unchanged for no groups.
- Add the group sentence only via the layer-name check; do not infer from paths.

- [ ] **Step 4: Run tests**

Run: `go test ./cmd/agents-sandbox -run 'TestConfigPaths|TestGateApprovesGroupLauncherConfig'`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/agents-sandbox/commands_config.go cmd/agents-sandbox/cli_config_paths_test.go cmd/agents-sandbox/trust_test.go
git commit -m "config: show project-group launcher config in config paths"
```

---

### Task 5: Docs, durable specs, changelog, and full verification

**Files:**
- Modify: `.operator-shared/specs/configuration/config-scopes.md`
- Modify: `.operator-shared/specs/configuration/project-config-trust.md`
- Modify: `docs/configuration/launcher.md`
- Modify: `docs/commands.md`
- Create: `changelog.d/<PR-number>.added.md` (name it with the actual PR number once the PR exists)
- Possibly modify: `docs/configuration/secrets.md` only if it still says launcher config is group-free.

- [ ] **Step 1: Update the durable contracts and user docs**

- `config-scopes.md`: launcher config file now uses `ConfigScopesWithGroups`; group approval projection includes the group launcher config file; group guard covers config file candidates plus env/secret exact files; group agent config/home/harden/learn/seed remain on the group-free helper in this slice; `PersistSetting` treats a group owner as non-writable and writes the per-slug override.
- `project-config-trust.md`: group projection/guard now includes the launcher config file, not only the three env/secret files; exact-file sharing behavior remains.
- `launcher.md`: replace “Project groups are not read for launcher config or agent config yet” with the group launcher-config contract/precedence and per-group approval; state group agent config and group `home:` content are not read yet in this slice.
- `commands.md` (`config paths`): document group rows/order, missing marker, and conditional group hint; keep the example understandable.
- Add a concise changelog fragment describing group-shared launcher config and `config paths` rows.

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
  docs/configuration/launcher.md docs/commands.md changelog.d/<PR-number>.added.md
git commit -m "docs: document group-shared launcher config"
```

If `docs/configuration/secrets.md` was changed, include it in the commit.
