---
description: 'Slice 2c of group-shared config (#1556): apply group home: manifests, provisioned files, and hooks, with group approval for group-local sources.'
read_if: 'Implementing group home files/hooks for #1556; viperconfig home layers, reprovision loadHomeFiles/loadHooks group scopes, config home group mappings, or group approval for home sources.'
---

# Group-shared home provisioning and hooks

This is one self-contained PR slice of #1556, following the launcher-config and agent-config slices. It makes
a project group's `home:` entries, provisioned files, and hooks apply to every project beneath it, and completes
the switch of the slice-2 readers to one group-aware scope list. It does not switch config harden, learn mode,
seeding, or secret binding (slice 3, #1555).

## User value

Put a home file or startup hook under `<group>/.agents-sandbox/` and reference it from the group's `config.yaml`
once; every project under `<group>/` receives it, while per-slug and project entries can override the same VM
target. Relative sources resolve against the group's own `.agents-sandbox` directory.

## Foundation already in place (from #1554)

- **Discovery:** a project group is a directory strictly inside canonical host `$HOME` (never `$HOME` itself)
  containing an existing `.agents-sandbox/` directory, neither a git checkout root nor inside one. Discovery
  walks ancestors of `ConfigPaths.WorkspaceRoot()` (from `Identity.BindRoot`) and returns canonical config dirs
  outer to inner. A symlinked `.agents-sandbox` must resolve inside home and outside the workspace root.
- **Ordered scopes:** `configpaths.ConfigScopesWithGroups(paths, slug)` emits generic user < group scopes
  (outer to inner) < per-slug user < project. `ConfigScopes(paths, slug)` is the group-free staging helper for
  readers not yet switched. `WithoutProjectLayer` drops only the project scope and keeps groups. Absent group
  dirs change nothing.
- **Per-group approval:** `projecttrust.ComputeGroup` projects the group inputs consumed today (`env`,
  `env.secret`, `env.secret.yaml`; secret values never enter the projection), keyed by canonical group config
  dir. `RootState.GroupTrust` (`RootStateSchema` 5) records the approved digest separately from
  `project_trust`. The CLI gate approves interactively for applying commands, refuses without a terminal, warns
  and omits a group for previews/non-applying commands, and filters unapproved groups through
  `configpaths.WithApprovedGroupDirs`. Approved reads are verified by `projectguard` through
  `projecttrust.GroupGuardLayer`.
- The launcher slice made `viperconfig` read group launcher config files and extended group approval to the
  group config file; the agent slice made `reprovision` read group agent config dirs and left home/hook loading
  on the group-free `ConfigScopes` as a temporary split.

This slice assumes both earlier slices. It does not change discovery, ordering, approval storage, or
prompt/refusal policy.

## Scope

### Group approval for home manifests and guest-writable sources

`projecttrust.ComputeGroup` additionally projects a group's `home:` declarations and their guest-writable
sources:

- The group launcher config file is read once and contributes both its `KindLauncherConfig` input (already in
  the launcher slice) and a `KindHomeManifest` input parsed by `homeconfig.ParseHomeConfig`, with the same
  canonical manifest entries the project layer uses. Every entry the group declares is projected, even when a
  higher scope overrides the same VM target: approval is about what the group layer could impose, not only the
  currently effective target. A malformed home section fails the projection; applying commands refuse and
  non-applying commands warn/ignore the group under the existing policy.
- Each declared source is resolved by `homeconfig.ResolveManifestSource` against the group's own config dir
  (`""`/`~` against host home, absolute as written, relative to `<group>/.agents-sandbox`). A source whose
  spelled or symlink-resolved location is inside the group config dir **or inside the current workspace root**
  is guest-writable and contributes a content input (`KindFile`, same representation as project home sources).
  Gating workspace sources matches the project layer's treatment of checkout sources and keeps a group `home:`
  entry from smuggling a guest-modified workspace file past group approval. A source outside both is trusted
  host config: its path/effect is bound by the manifest entry, but its content is not part of group approval
  (a writable mount covering it is #1552's consent boundary).
- A guest-writable source that is missing or unreadable is recorded as an approved absence and adds no content
  input, so provisioning skips it and it cannot appear later during the same command. If the source is one of
  the group's secret files, its content is represented digest-only (like the project layer), never by value
  lines.
- Hook entries are home entries: their manifest fields (`hook` phase, `order`, `root`, `detached`, `keep-login`)
  are in the manifest input, and a group-local hook script is content-gated as its source file. No hook reads
  bypass the guard.

`GroupGuardLayer` guards the group config file as before, plus each guest-writable home source through exact
file roots (missing sources remain approved-absent). It does not guard unrelated files in a shared group
directory. A changed, added, removed, or replaced guarded source is refused; a manifest or hook-field change
changes the group projection and requires re-approval once per canonical group directory, never in
`RootState.project_trust`.

### Home reader

- `viperconfig.NewResolver` loads `homeconfig.LoadLayers` from `ConfigScopesWithGroups`, so the resolver's
  `Home()` layers include groups in scope order and the `config home` mapping output reflects group entries.
  `config paths` already lists the group config layer from the launcher slice.
- `reprovision.LoadConfigFilesForHost` uses one `ConfigScopesWithGroups` list for both agent config and
  home/hooks. The temporary split from the agent slice is removed: `loadHomeFiles` and `loadHooks` receive
  `ScopeDirs` in the same generic < groups outer to inner < per-slug < project order.
- Relative `home:` sources resolve against the group config dir that declared them, not the project or generic
  dir. `homeconfig.BuildHomeFilesWithModes` and `BuildHooks` merge layers so later scopes win per VM target;
  a group entry sits between generic and per-slug, and per-slug/project override it. All existing target
  validation, reserved merged-config targets, file modes, `keep-login`, hook phases/order, direct execution,
  and missing-source warnings stay unchanged.
- Group home files and hooks are never auto-written: learn mode, first-run seeding, and config harden stay on
  the group-free `ConfigScopes` until slice 3, and their writers remain per-slug/project only. No group
  Dockerfile and no secret-substitution change.

## Display and diagnostics

- `config home` lists the merged home mappings including group entries; existing output shape stays unchanged.
- Home-source missing/unreadable warnings keep their current text; no new `config home` source-kind label is
  required by this slice. `config agent` labels remain from the agent slice; `config paths` rows remain from
  the launcher slice.
- Unapproved groups are omitted from every home/hook scope by the gate; previews and non-applying commands warn
  and ignore them, applying commands prompt or refuse without a terminal.

## Out of scope

- Group config harden/learn/seed handling and secret binding (#1555/#1564).
- Group launcher settings and `config paths` (launcher slice), group agent config and `config agent` labels
  (agent slice).
- Writable-mount consent (#1552); a home source outside the group dir/workspace is not content-gated here.
- Group Dockerfile, automatic group writes, new secret semantics, or new environment/network behavior.

## Acceptance

- A group `home:` entry and its relative source apply to nested projects; a nested inner group and per-slug or
  project entries override by VM target in scope order. Group hooks provision and run with existing phase/order
  behavior, and group-local hook scripts are content-gated.
- A group config file declaring `home:` applies through both the resolver's home layers and provisioning; a
  group mapping appears in `config home`.
- Group approval changes on a manifest value change or a group-local/workspace source content change; changes to
  a source outside the group dir/workspace do not enter the group projection (only the manifest entry is
  bound); missing guest-writable sources stay absent and cannot be introduced mid-command.
- Approved group reads verify bytes and refuse changed/added/removed sources; unrelated shared-dir files are
  readable; unapproved/changed groups are omitted from all group scopes.
- After this slice, launcher config, agent config, home files, and hooks all use `ConfigScopesWithGroups`; no
  slice-2 reader retains a group-free or duplicated scope path, while slice-3 consumers still use
  `ConfigScopes` and the staging helper remains for #1555.
- No group file is written by any automatic path.

## Tests and docs

- `homeconfig`: group layer order, relative source resolution against declaring group dir, override by target,
  hooks phases/order, missing source skip, invalid manifest error.
- `projecttrust`: `ComputeGroup` home manifest and guest-writable source projection, workspace-inside source
  gating, group-outside source not content-gated, secret-source digest-only, changed/added/removed/missing
  source guards, manifest-change re-approval, unrelated shared-dir file remains readable.
- `viperconfig`/`reprovision`: resolver `Home()` group layers, `config home` mappings, one group-aware scope
  list for agent+home, group file/hook provisioning and precedence, absent group output identical, preview/
  dry-run leaves group unapproved/out, non-group output unchanged.
- `cmd/agents-sandbox`: `config home` with groups, gate behavior, applying/non-applying/dry-run flows, no group
  writes.
- Update `docs/configuration/home-provisioning.md`, `docs/configuration/launcher.md` (home example),
  `docs/commands.md` (`config home`), the durable `specs/configuration/config-scopes.md` and
  `specs/configuration/project-config-trust.md` clauses for this slice, and add a changelog fragment.

## PR boundary

One PR, ordered last among the three #1556 slices. It removes the home/hook staging split introduced by the
agent slice and leaves the `ConfigScopes` staging helper only for the slice-3 readers listed in #1555.
