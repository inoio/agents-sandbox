---
description: 'Slice 2a of group-shared config (#1556): apply group launcher config files and show them in config paths, with group approval and no group writes.'
read_if: 'Implementing group launcher config for #1556; viperconfig ConfigLayers/NewResolver/LayerSettingOwner and PersistSetting with ScopeGroup, config paths group rows, or group approval for config.yaml.'
---

# Group-shared launcher configuration and `config paths`

This is one self-contained PR slice of #1556. It makes a project group's launcher config file apply to every
project beneath it. It does not enable group agent config or group `home:` content; those are separate slices so
each PR extends group approval only for the inputs it starts consuming.

## User value

Put a launcher setting in `<group>/.agents-sandbox/config.yaml` once and every project under `<group>/` resolves
it, while a per-slug or project config can still override it. `config paths` shows the group layer and where it
came from.

## Foundation already in place (from #1554)

- **Discovery:** a project group is a directory strictly inside canonical host `$HOME` (never `$HOME` itself)
  containing an existing `.agents-sandbox/` directory, neither a git checkout root nor inside one. Discovery
  walks ancestors of `ConfigPaths.WorkspaceRoot()` (from `Identity.BindRoot`) and returns canonical config dirs
  outer to inner. A symlinked `.agents-sandbox` must resolve inside home and outside the workspace root.
- **Ordered scopes:** `configpaths.ConfigScopesWithGroups(paths, slug)` emits generic user < group scopes
  (outer to inner) < per-slug user < project. `ConfigScopes(paths, slug)` is the group-free staging helper for
  readers not yet switched. `WithoutProjectLayer` drops only the project scope and keeps groups. Group scopes
  require no new fingerprint, recreate, or restart prompt when absent.
- **Per-group approval:** `projecttrust.ComputeGroup` projects the group inputs consumed today (`env`,
  `env.secret`, `env.secret.yaml`; secret values never enter the projection), keyed by canonical group config
  dir. `RootState.GroupTrust` (`RootStateSchema` 5) records the approved digest; it is separate from
  `project_trust`. The CLI gate (`cmd/agents-sandbox/trust.go`) approves interactively for applying commands,
  refuses without a terminal, warns and omits a group for previews and non-applying commands, and filters
  unapproved groups out through `configpaths.WithApprovedGroupDirs`. Approved reads are verified by
  `projectguard` through `projecttrust.GroupGuardLayer`.

This slice does not change discovery, ordering, approval storage, or prompt/refusal policy.

## Scope

### Launcher config reader

- `viperconfig.ConfigLayers` and `viperconfig.NewResolver` read launcher config files from
  `ConfigScopesWithGroups`. The merged order is generic user < groups outer to inner < per-slug user < project <
  env < flags. The group file is the first existing
  `config.{yaml,yml,json,jsonc,json5}` from `configpaths.FindConfigFile`, exactly as for other scopes.
- `viperconfig.LayerSettingOwner`, `SettingValue`, and `WriteSetting`-based readers derive their layers from
  `ConfigLayers`, so a group layer participates in owner/value lookup with the same precedence and literal-dotted
  key behavior as any other file layer.
- An empty slug omits the per-slug scope as before. `WithoutProjectLayer` leaves group launcher config in effect
  when the project layer is unapproved.
- `homeconfig.LoadLayers` inside `NewResolver` stays on the group-free `configpaths.ConfigScopes` in this slice.
  The group launcher config file is consumed as a launcher config file; group `home:` content is not applied
  until the home-provisioning slice.

### No automatic writes to group files

`LayerSettingOwner` may report a group directory for diagnostics and for `SettingValue`. Automatic writers must
never write a group file:

- `resourceproposal.PersistSetting` treats a group owner as "no writable owner" and writes the per-slug user
  override (which outranks groups), preserving its existing lock, shadowing, and project-approval handling. It
  must not create or edit `config.yaml` in a group directory.
- No other automatic writer (learn/harden/seed) gains a group target; those readers remain group-free until
  slice 3 (#1555) and keep writing only per-slug or project scopes.
- No group Dockerfile, no user-level Dockerfile, and no change to secret substitution.

### Group approval for the launcher config file

`projecttrust.ComputeGroup` additionally reads the group's launcher config file, once. It contributes the same
`KindLauncherConfig` input shape as the project layer: the resolved keys the file sets, canonically sorted, with
the file's path. The whole file is bound as launcher config (including a `home:` key as written); a missing file
contributes nothing. An unparsable or unreadable file fails the projection, so applying commands refuse and
non-applying commands warn and ignore the group under the existing gate policy.

`GroupGuardLayer` guards the group launcher-config file through exact-file roots, not the whole group directory:
a shared directory may also be a user config dir. It covers the launcher config filenames discovery can read so a
file changed, added, or removed after approval is refused by `projectguard` instead of silently read or
silently dropped. The existing env/secret guards remain unchanged.

An approved group with only env files keeps its existing approval until its launcher config changes. A group
launcher config change (or first addition) requires group approval once per canonical group directory; approval is
never recorded in `RootState.project_trust`.

## Display

- `config paths` prints one row per group launcher-config layer, outer to inner, using the existing
  `group config` layer name, the canonical group `.agents-sandbox` path, and `(missing)` only when no launcher
  config file exists in that group dir. Rows come from `viperconfig.ConfigLayers`, so they cannot drift from the
  merge order.
- When one or more group layers are present, the `config paths` hint also names the directory-group config as a
  shared location. When no group layer is present, `config paths` output (rows and hint) stays byte-identical.
- Unapproved groups stay out of the list and get the existing warning/approval behavior of the gate; `config
  paths` itself is non-applying, so it warns and omits an unapproved group.

## Out of scope

- Group agent config directories, snippets, and mirrors.
- Group `home:` manifests, provisioned files, and hooks (including the `config home` mapping output for groups).
- `config agent` provenance labels.
- Config harden, learn mode, seeding, secret binding, and diagnostics in `analyser`/`learnpatterns` (#1555 and
  #1564).
- Writable-mount consent (#1552).

## Acceptance

- A group `config.yaml` setting applies to nested projects in generic < groups outer to inner < per-slug <
  project order and is overridable per-slug/project. A higher-precedence key wins; literal dotted-key behavior
  matches existing layers.
- `LayerSettingOwner` and `SettingValue` see the group winner; `PersistSetting` writes a per-slug override and
  leaves the group file untouched.
- Group approval requires a new approval when the group launcher config file is first added or changed, and
  reports changes without secret values; an approved read is verified against the approved bytes, and added,
  removed, or replaced config files are refused. Unapproved/changed groups remain out of
  `ConfigScopesWithGroups`.
- `config paths` shows each group layer in order with its path and correct missing marker, and names
  directory-group config in the hint only when group layers are present.
- Without groups, existing launcher config, setting-owner, writer, and `config paths` behavior is unchanged.
- A malformed group config fails applying commands and warns/ignores the group on non-applying commands; the
  error names the file without printing config values.

## Tests and docs

- `viperconfig`: group precedence, literal dotted keys, owner/value lookup, `PersistSetting`/setting-writer
  group-owner redirect, grouped vs ungrouped `ConfigLayers`/`NewResolver`, group absent leaves output identical.
- `projecttrust`: `ComputeGroup` launcher-config projection, changed/added/removed config file, unchanged
  env-only approval, malformed file, guard verifies reads without guarding unrelated files in a shared directory.
- `cmd/agents-sandbox`: `config paths` nested-group rows/order/missing markers and hint, no-group byte-identical
  output, gate behavior for unapproved groups, dry-run/non-interactive behavior.
- Update `docs/configuration/launcher.md`, `docs/commands.md` (`config paths`), the durable
  `specs/configuration/config-scopes.md` and `specs/configuration/project-config-trust.md` clauses for this
  slice, and add a changelog fragment.

## PR boundary

One PR. It may land first among the three #1556 slices and leaves the group-free readers for agent config,
home/hooks, harden, learn, and seeding as they are.
