---
description: 'TDD plan for #1556 slice 2c: group home: manifests, provisioned home files/hooks, workspace-root source gating, resolver home layers, and config home coverage.'
read_if: 'Executing the group home provisioning slice of #1556; projecttrust group home manifest/source projection and guard, viperconfig group home layers, reprovision group home/hook scopes, config home/CLI group tests.'
---

# Group-Shared Home Provisioning Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A project group's `home:` entries, provisioned files, and hooks apply to projects beneath it, with group approval covering the manifest and guest-writable sources, and all slice-2 readers using one group-aware scope list.

**Architecture:** Extend `projecttrust.ComputeGroup` (passing the current workspace root) to project the group's `KindHomeManifest` and every guest-writable home source as `KindFile` (digest-only for secret files), and make `GroupGuardLayer` exact-file guard those sources. Switch `viperconfig.NewResolver`'s home layers to `ConfigScopesWithGroups`, have `reprovision.LoadConfigFilesForHost` pass its one group-aware scope list to home/hooks as well as agent config, and read hook shebangs through `projectguard`. Add group home/hook tests in `homeconfig`, `reprovision`, and `cmd/agents-sandbox`, then update docs/specs/changelog.

**Tech Stack:** Go, existing `configpaths`, `homeconfig`, `projecttrust`, `projectguard`, `viperconfig`, `reprovision`, and `cmd/agents-sandbox` tests.

**Spec:** `.operator-shared/plans/2026-12-31-group-home-provisioning.md`

## Global Constraints

- Scope order is unchanged: generic user < project groups outer→inner < per-slug user < project; `WithoutProjectLayer` keeps groups; absent groups change nothing; no-group output stays byte-identical.
- Group approval is separate from project approval in `RootState.group_trust`; never record a group in `RootState.project_trust`.
- `projecttrust.ComputeGroup` projects every group input it consumes: launcher config file (`KindLauncherConfig` plus `KindHomeManifest` from the same read), env/secrets (structure only), every agent-config tree file, and each guest-writable `home:` source. `homeconfig.ParseHomeConfig` validates the manifest; a malformed `home:` section fails the projection. Secret files as home sources are represented by digest only, never value lines.
- A `home:` source is guest-writable when its spelled or symlink-resolved location is inside the group config dir **or inside the current workspace root**. Guest-writable sources are content-gated as `KindFile`; missing or unreadable guest-writable sources are recorded as approved-absent and add no content input. A source outside both is trusted host config: only its manifest entry is bound, never its content.
- `GroupGuardLayer` guards exact files: every launcher config candidate, the three env/secret files, and every guest-writable home source (including approved-absent missing sources), plus one exact subtree root per `<group>/<agent-config-dir>`. Never guard the whole group directory; unrelated shared-dir files stay readable. Hook reads, including shebang detection, go through `projectguard`.
- `viperconfig.NewResolver` loads home layers from `ConfigScopesWithGroups`; `reprovision.LoadConfigFilesForHost` uses one `ConfigScopesWithGroups` list for agent config, `loadHomeFiles`, and `loadHooks`. Remove the temporary group-free home/hook split from the agent slice.
- Relative `home:` sources resolve against the group config dir that declared them; later scopes override earlier ones per VM target. Target validation, reserved targets, modes, `keep-login`, hook phases/order/direct execution, and missing-source warnings stay unchanged.
- No automatic writes to group files; no group Dockerfile/secret-substitution change. Config harden, learn, seed, and secret binding still use group-free `configpaths.ConfigScopes` until slice 3; the staging helper remains for those readers.
- `config home` lists group mappings with the existing output shape and no new labels; unapproved/changed groups warn and are omitted by non-applying commands, applying commands prompt or refuse without a terminal, previews warn and leave groups out. Follow `AGENTS.md`: TDD, tests in owning files, `make fmt`, `make lint`, full `make check`, docs/changelog.

## Review Focus

1. A group `home:` source inside the current workspace root changed after approval must be refused/re-prompted, while an identical content change to a source outside both the group dir and workspace root must not re-prompt (only its manifest entry is bound).
2. A missing/unreadable guest-writable group home source approved as absent must never become readable mid-command; creating/chmodding it later stays skipped/refused, and an approved source removed later fails as removed.
3. Group hook scripts are content-gated, and no hook read bypasses the guard — including the shebang probe; changing a group hook script after approval refuses the read rather than reading changed bytes.
4. Nested group home/hook precedence and relative source resolution against the declaring group dir hold in both `config home` (resolver home layers) and provisioning (`LoadConfigFilesForHost`), with per-slug/project overriding group targets.
5. A group secret file referenced by `home:` is digest-only in the approval projection/state (no secret values), while unrelated files in a shared group directory remain readable through the guard.

## File Map

- `internal/projecttrust/group.go`, `internal/projecttrust/projection.go` — group home manifest/source projection and exact-file guard roots; workspace-root parameter.
- `internal/homeconfig/homeconfig.go` — guarded hook shebang read.
- `internal/viperconfig/load.go` — group-aware home layer loading.
- `internal/sandbox/reprovision/config_files.go` — one group-aware scope list for agent config, home files, and hooks.
- `cmd/agents-sandbox/trust.go` — pass `paths.WorkspaceRoot()` into group projection; group gate behavior.
- Tests: `internal/projecttrust/group_test.go`, `internal/projecttrust/projection_test.go`, `internal/homeconfig/homeconfig_test.go`, `internal/viperconfig/load_test.go`, `internal/sandbox/reprovision/config_scopes_test.go`, `cmd/agents-sandbox/trust_test.go`, `cmd/agents-sandbox/cli_config_test.go`, plus existing call-site updates.
- Docs/specs/changelog: `.operator-shared/specs/configuration/config-scopes.md`, `.operator-shared/specs/configuration/project-config-trust.md`, `docs/configuration/home-provisioning.md`, `docs/configuration/launcher.md`, `docs/configuration/secrets.md`, `docs/commands.md`, `changelog.d/`.

---

### Task 1: Group approval projects and guards group home manifests and guest-writable sources

**Files:**
- Modify: `internal/projecttrust/group.go`, `internal/projecttrust/projection.go`, `cmd/agents-sandbox/trust.go`
- Update other `ComputeGroup` call sites: `cmd/agents-sandbox/cli_fixture_test.go`, `cmd/agents-sandbox/trust_test.go`, `internal/firstrun/seed_hooks_flow_test.go`
- Test: `internal/projecttrust/group_test.go`, `internal/projecttrust/projection_test.go`

**Interfaces:**
- Produces `func ComputeGroup(groupDir, workspaceRoot string) (Projection, error)`: parses the group's first existing launcher config once, adding both `KindLauncherConfig` and `KindHomeManifest` (via `homeconfig.ParseHomeConfig`, failing on a malformed `home:` section). For each sorted manifest target, resolves the source with `homeconfig.ResolveManifestSource(target, entry.Source, scope.Dir)`; when `guestWritable(source, scope.Dir, workspaceRoot)` is true, adds it to the collector via `addHomeSource(source, source is group env.secret/env.secret.yaml)` and records the source path in an unexported `Projection.groupHomeSources []string` (sorted, deduplicated). Non-guest-writable sources add no content input. Missing/unreadable guest-writable sources stay absent through `addHomeSource`.
- `GroupGuardLayer(groupDir, projection)` appends `projection.groupHomeSources` to `ExactFileRoots` alongside the launcher config candidates and env/secret files; `Roots` remains the per-agent config subtree roots. Empty `groupDir` still returns no roots/exact roots.
- `cmd/agents-sandbox/trust.go`: `resolveGroupLayer(cmd, ui, groupDir, workspaceRoot string)` calls `ComputeGroup(groupDir, workspaceRoot)`; `gateGroupConfig` passes `paths.WorkspaceRoot()`. Update direct test calls and fixture helpers (`approveGroupConfigs` in `cli_fixture_test.go`, `mustGroupProjection` in `trust_test.go`, and the firstrun `seed_hooks_flow_test.go` call) to pass the workspace root (`configpaths.Get().WorkspaceRoot()` or the fixture `projectRoot`).

- [ ] **Step 1: Write failing tests**

Update existing group tests for the new signature and the added `KindHomeManifest` input (where a group config file declares `home:`). Add in `internal/projecttrust/group_test.go`:

```go
func TestComputeGroupProjectsHomeManifestAndGuestWritableSources(t *testing.T)
// Write group config.yaml with home entries for:
// - a relative source inside the group dir (plain file and a hook with
//   hook/order/root/detached fields),
// - an absolute source inside workspaceRoot (outside the group dir),
// - an absolute source outside both groupDir and workspaceRoot,
// - a relative env.secret.yaml source carrying a secret value,
// - a symlink whose resolved target is inside workspaceRoot.
// ComputeGroup(groupDir, workspaceRoot): assert KindHomeManifest entries name
// every target and hook fields; KindFile content inputs exist for the group
// local, workspace, hook, and symlinked sources; the secret source has one
// sha256 digest entry and no secret value; the outside host source has no
// KindFile input and changing its content keeps Digest() unchanged.

func TestComputeGroupHomeManifestChangesRequireApproval(t *testing.T)
// Baseline group config with a relative home source. Approval := toApproval(initial).
// Subtests: unchanged (approved), manifest source/flag change, group-local
// source content change, workspace-root source content change, missing source
// created later, existing source removed, outside-both host source content
// change (still approved). Each changed case must make Evaluate(...).Approved false.

func TestComputeGroupRejectsMalformedHomeSection(t *testing.T)
// config.yaml with `home: [not, a, map]` makes ComputeGroup return an error.
```

In `internal/projecttrust/projection_test.go`, following the existing group guard test pattern (`projectguard.Install(nil, nil)` cleanup plus `GuardLayers(GroupGuardLayer(groupDir, projection))`), add:

```go
func TestGuardLayersVerifiesGroupHomeSourceReads(t *testing.T)
// Approved group-local home source: projectguard.ReadFile succeeds; rewrite
// it; ReadFile returns projectguard.ErrNotApproved.

func TestGuardLayersRefusesGroupHomeSourceAddedAfterApproval(t *testing.T)
// Manifest declares a missing guest-writable source; after guard installation
// create it; ReadFile returns an error (approved-absent is never read), and
// Missing does not turn it into a readable source.

func TestGuardLayersRefusesRemovedGroupHomeSource(t *testing.T)
// Approved existing group home source; remove it; projectguard.Missing(path)
// returns projectguard.ErrNotApproved.

func TestGuardLayersRefusesWorkspaceGroupHomeSourceChange(t *testing.T)
// Group manifest points at an absolute source inside workspaceRoot; rewrite it
// after guard installation; ReadFile returns projectguard.ErrNotApproved.

func TestGuardLayersKeepsUnrelatedSharedGroupFilesReadableWithHome(t *testing.T)
// Group config declares a home source; unrelated shared-dir file and non-agent
// dir file stay readable (the whole group dir is not a root).
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `make test PKGS='./internal/projecttrust ./internal/firstrun ./cmd/agents-sandbox'`
Expected: FAIL because `ComputeGroup` has no workspace-root parameter, `KindHomeManifest`/home sources are not projected, and home-source guard roots are absent.

- [ ] **Step 3: Implement group home projection and guard**

- Add the workspace-root parameter to `ComputeGroup`; parse the launcher config file once into settings and `homeconfig.ParseHomeConfig`; add both `KindLauncherConfig` and `KindHomeManifest` inputs.
- Resolve each manifest target's source against `scope.Dir`, gate guest-writable sources into `KindFile` (secret files digest-only) and collect their paths on `Projection.groupHomeSources`; leave outside-both sources manifest-only.
- Extend `GroupGuardLayer`'s `ExactFileRoots` with `projection.groupHomeSources`; keep empty-group behavior and unrelated-file readability.
- Plumb `workspaceRoot` through `trust.go` and update every `ComputeGroup` call site. Keep existing launcher config/env/secret/agent behavior and error semantics unchanged.

- [ ] **Step 4: Run tests to verify they pass**

Run: `make test PKGS='./internal/projecttrust ./internal/firstrun ./cmd/agents-sandbox'`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/projecttrust/group.go internal/projecttrust/projection.go \
  internal/projecttrust/group_test.go internal/projecttrust/projection_test.go \
  cmd/agents-sandbox/trust.go cmd/agents-sandbox/trust_test.go \
  cmd/agents-sandbox/cli_fixture_test.go internal/firstrun/seed_hooks_flow_test.go
git commit -m "projecttrust: approve group home manifests and sources"
```

---

### Task 2: Homeconfig and viperconfig read group home layers safely

**Files:**
- Modify: `internal/homeconfig/homeconfig.go`, `internal/viperconfig/load.go`
- Test: `internal/homeconfig/homeconfig_test.go`, `internal/viperconfig/load_test.go`

**Interfaces:**
- `homeconfig.hasShebang(path string) bool` reads through `projectguard.ReadFile(path, os.ReadFile)` and checks for the `#!` prefix, returning false on any read/refusal error. This makes hook shebang detection obey the guard; no hook read bypasses it.
- `viperconfig.NewResolver` loads home layers from `configpaths.ScopeDirs(configpaths.ConfigScopesWithGroups(paths, slug))` (the same ordered scopes as the launcher file layers), replacing the group-free `ConfigScopes` call and its stale comment.

- [ ] **Step 1: Write failing tests**

Replace `TestNewResolverKeepsGroupHomeLayersGroupFree` in `internal/viperconfig/load_test.go` with:

```go
func TestNewResolverLoadsGroupHomeLayersInOrder(t *testing.T)
// Use withNestedGroupLauncherConfigs (outer, inner groups). Write generic,
// outer, inner, per-slug, and project config.yaml files with home entries and
// relative sources. NewResolver(nil, cp, "widget-bbb"): assert r.Home() layers
// appear in generic -> outer -> inner -> per-slug -> project order, and
// homeconfig.DescribeLayers(layers, "/home/dev", nil) resolves each relative
// source against its declaring dir (group sources against the group dir).
```

Add in `internal/homeconfig/homeconfig_test.go`:

```go
func TestGroupHomeLayersResolveSourcesAndMergeByTarget(t *testing.T)
// Dirs: generic, outer group, inner group, per-slug, project. Each config
// declares a relative source in its own dir; later scopes override the same VM
// target. Assert BuildHomeFilesWithModes resolves each relative source against
// its declaring dir, later content wins per target, and group-only targets stay.

func TestGroupHomeLayersMergeHooksByPhaseOrder(t *testing.T)
// Outer hook (docker, order 10), inner hook (startup, order 5, root true),
// per-slug override; assert BuildHooks returns phase/order/target-sorted hooks
// with fields and per-slug override.

func TestGroupHomeLayersSkipMissingSourceAndRejectInvalidManifest(t *testing.T)
// Missing relative group source is reported in missing and skipped; malformed
// group home: section makes BuildHomeFilesWithModes return an error.

func TestHasShebangRefusesAChangedGuardedSource(t *testing.T)
// Install a projectguard approval for a hook file containing "#!/bin/sh\n";
// rewrite the file; hasShebang returns false and projectguard.Violation()
// reports ErrNotApproved.
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `make test PKGS='./internal/homeconfig ./internal/viperconfig'`
Expected: FAIL because the resolver's home layers still exclude groups and `hasShebang` reads unguarded bytes.

- [ ] **Step 3: Implement guarded hook read and group home layers**

- Change `hasShebang` to read via `projectguard.ReadFile` and check the `#!` prefix; keep missing/read-error false behavior.
- In `viperconfig/load.go`, load `cfg.Home` via `ConfigScopesWithGroups` and update the comment to state the shared group-aware precedence.

- [ ] **Step 4: Run tests to verify they pass**

Run: `make test PKGS='./internal/homeconfig ./internal/viperconfig'`
Expected: PASS, including existing no-group home tests unchanged.

- [ ] **Step 5: Commit**

```bash
git add internal/homeconfig/homeconfig.go internal/homeconfig/homeconfig_test.go \
  internal/viperconfig/load.go internal/viperconfig/load_test.go
git commit -m "viperconfig: load group home layers through guarded readers"
```

---

### Task 3: Reprovision uses one group-aware scope list for home/hooks and CLI coverage

**Files:**
- Modify: `internal/sandbox/reprovision/config_files.go`
- Test: `internal/sandbox/reprovision/config_scopes_test.go`, `internal/sandbox/reprovision/config_files_test.go`, `cmd/agents-sandbox/cli_config_test.go`, `cmd/agents-sandbox/trust_test.go`

**Interfaces:**
- `LoadConfigFilesForHost` computes `scopes := cp.ConfigScopesWithGroups(paths, configSlug)` once and uses `scopeDirs := cp.ScopeDirs(scopes)` for `loadHooks` and `loadHomeFiles` as well as agent config. Update its doc comment to state generic user, groups outer→inner, per-slug, project for all three; remove the temporary home/hook group-free split.
- `config home` continues to use `resolverFromContext(cmd.Context()).Home()`; with Task 2 it includes approved group layers and keeps existing output shape/order. Warnings keep existing text.

- [ ] **Step 1: Write failing tests**

Replace `TestLoadConfigFilesKeepsGroupHomeAndHooksGroupFree` in `internal/sandbox/reprovision/config_scopes_test.go` with:

```go
func TestLoadConfigFilesIncludesGroupHomeAndHooks(t *testing.T)
// Outer group config.yaml declares a relative .group-target.txt source and a
// group-local hook with hook: startup; a group agent snippet also exists.
// LoadConfigFilesForHost: assert the agent snippet merges, HomeFiles contains
// the group target content, Hooks contains the group hook with startup phase,
// and HomeDeclarations names the group config.yaml.

func TestLoadConfigFilesMergesGroupHomeAndHooksInPrecedenceOrder(t *testing.T)
// Generic, outer, inner, per-slug, project config.yaml files each declare the
// same .toolrc target with a relative source and a hook target; assert each
// later scope overrides the home content and hook source/phase and group
// relative sources resolve against the group dir, while group-only targets stay.

func TestLoadConfigFilesReportsMissingGroupHomeSource(t *testing.T)
// Group config declares a missing relative source; LoadConfigFilesForHost warns
// with the existing "home source ... does not exist on the host; skipping"
// text and omits the VM target.
```

Add in `cmd/agents-sandbox/cli_config_test.go` (real-path group fixtures; approve with `approveGroupConfigs` where applicable):

```go
func TestConfigHomeShowsGroupMappings(t *testing.T)
// Group config declares a home target with a group-relative source; approve
// the group; execute `config home`; assert output contains the VM target and
// resolved group source; no new label is required.

func TestConfigHomeOmitsUnapprovedGroup(t *testing.T)
// Same fixture without approval; execute `config home`; assert no group
// mapping is printed and WarnCalls name the group config as not approved yet.

func TestConfigProvisionMaterializesApprovedGroupHomeFile(t *testing.T)
// Approved group home file materializes under --target; group config/source
// bytes are unchanged after the command.

func TestConfigProvisionOmitsUnapprovedGroupHomeFile(t *testing.T)
// Unapproved group home file is not materialized and the group is named in the
// warning; group files remain byte-unchanged.
```

Add in `cmd/agents-sandbox/trust_test.go`:

```go
func TestGateApprovesGroupHomeManifestAndReapprovesOnChange(t *testing.T)
// newGroupGateFixture with a group config.yaml declaring a home target and a
// group-local source plus a workspace-root source. Interactive applying gate
// records group approval and keeps the group in effect; manifest/source changes
// change the projection and make Evaluate unapproved; a non-interactive applying
// gate returns ErrGroupApprovalRequired without altering the recorded approval;
// an interactive re-approval records the new projection; group config/source
// file bytes stay unchanged.

func TestGateDryRunLeavesUnapprovedGroupHomeOut(t *testing.T)
// Group home config without approval: dry-run warns "preview leaves it out",
// does not prompt or record, and leaves the group out of ConfigScopesWithGroups.
// A non-applying command warns and ignores it.
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `make test PKGS='./internal/sandbox/reprovision ./cmd/agents-sandbox'`
Expected: FAIL because `LoadConfigFilesForHost` still passes group-free dirs to home/hooks and the new CLI/gate expectations are unmet.

- [ ] **Step 3: Implement one group-aware scope list for home/hooks**

- In `LoadConfigFilesForHost`, derive `scopeDirs` from the same `scopes` slice used for agent config and pass it to `loadHooks`/`loadHomeFiles`; update the doc comment and remove the temporary split wording.
- Keep `config home` output shape and warning text unchanged; rely on the resolver's group-aware home layers and gate filtering.

- [ ] **Step 4: Run tests to verify they pass**

Run: `make test PKGS='./internal/sandbox/reprovision ./cmd/agents-sandbox'`
Expected: PASS, including existing no-group home/config-agent output tests unchanged.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/reprovision/config_files.go \
  internal/sandbox/reprovision/config_scopes_test.go \
  internal/sandbox/reprovision/config_files_test.go \
  cmd/agents-sandbox/cli_config_test.go cmd/agents-sandbox/trust_test.go
git commit -m "reprovision: use group scopes for home files and hooks"
```

---

### Task 4: Durable specs, user docs, changelog, and full verification

**Files:**
- Modify: `.operator-shared/specs/configuration/config-scopes.md`
- Modify: `.operator-shared/specs/configuration/project-config-trust.md`
- Modify: `docs/configuration/home-provisioning.md`
- Modify: `docs/configuration/launcher.md`
- Modify: `docs/configuration/secrets.md`
- Modify: `docs/commands.md`
- Create: `changelog.d/<guessed-number>.added.md` via `./scripts/devtool.sh new-changelog-fragment added '<description> (#1556)'` (no PR number argument; rename to the actual PR number once the PR exists)

- [ ] **Step 1: Update durable contracts and user docs**

- `config-scopes.md`: state the current contract that launcher config, agent config, home layers (`NewResolver`), and provisioning (`loadHomeFiles`/`loadHooks`) all use `ConfigScopesWithGroups`; group trust inputs include the launcher config file's `KindLauncherConfig` and `KindHomeManifest`, guest-writable home sources as `KindFile` (secret sources digest-only), workspace-root gating, and exact-file guard roots for those sources plus agent-config subtree roots; remove the "group home layers stay group-free"/"not read yet" clauses; state that harden/learn/seed still use `ConfigScopes`.
- `project-config-trust.md`: add group home clauses: manifest binding, workspace-root source gating, missing/unreadable guest-writable source approved-absent, outside-both source content not gated, secret-source digest-only, hook script content gating, exact-file guard roots, unrelated shared-dir files readable, malformed home section fails the projection and is handled by the existing applying vs non-applying policy; approval remains in `RootState.group_trust`.
- `docs/configuration/home-provisioning.md`: add the project-group config location (`<group>/.agents-sandbox/config.yaml`) and layering order generic user < groups outer→inner < per-slug < project per target; relative sources resolve against the declaring group dir; group home files/hooks require per-group approval and are never written by the launcher; `config home` includes group mappings.
- `docs/configuration/launcher.md`: include `home:`/hooks in the shared-group inputs and precedence, replace "Group `home:` content is not read yet" with the current behavior, and update the home example/notes that still claim group home is unread.
- `docs/configuration/secrets.md`: update shared-group scope and intro bullets to include `home:`/hooks (and remove "group `home:` content is not read yet"); keep harden's current group-audit statement accurate.
- `docs/commands.md` (`config home`): note group `home:` mappings are listed and unapproved groups are warned about/omitted.
- Create the changelog fragment describing group-shared home files/hooks, approval/guard of group home sources, and `config home`/provision behavior.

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
  docs/configuration/home-provisioning.md docs/configuration/launcher.md \
  docs/configuration/secrets.md docs/commands.md changelog.d/*.added.md
git commit -m "docs: document group-shared home provisioning"
```
