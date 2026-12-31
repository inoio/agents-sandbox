---
description: 'Slice 2b of group-shared config (#1556): apply group agent config dirs, snippets, and mirrors, with group approval and config agent source labels.'
read_if: 'Implementing group agent config for #1556; reprovision ResolveConfigSource/ConfigSource kinds, group snippets/mirrors and namespace choice, config agent group labels, or group approval for agent config trees.'
---

# Group-shared agent configuration

This is one self-contained PR slice of #1556, following the launcher-config slice. It makes a project group's
agent config directories participate in snippet merging, mirror provisioning, and the primary/legacy namespace
decision, and names group sources in diagnostics. It does not enable group `home:` files or hooks; that is the
home-provisioning slice.

## User value

Put an agent snippet or mirror file under `<group>/.agents-sandbox/<agent-config-dir>/` once and every project
under `<group>/` receives it, in precedence order, while per-slug and project config still override it.
`config agent` and fallback warnings identify which group directory supplied a layer.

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

This slice assumes the launcher-config slice has landed (group approval covers the group launcher config file
and `viperconfig` reads group launcher config). It does not change discovery, ordering, approval storage, or
prompt/refusal policy.

## Scope

### Group approval for group agent config dirs

`projecttrust.ComputeGroup` additionally projects every file under each registered agent's config directory
inside the group: the primary config-dir name and every `ConfigDirAlias`, joined with
`ConfigScope.AgentConfigDir`. Each file is a content input of the same representation the project layer uses
(`KindFile`, with the same digest/line-display rules), so changing a snippet or mirrored file changes the group
projection. Missing dirs contribute nothing.

`GroupGuardLayer` guards the consumed agent-config directory trees through exact subtree roots rooted at each
`<group>/<agent-config-dir>`, not at the whole group directory (a shared group dir may also be a user config
directory). It verifies every read against the approved bytes and refuses an added, removed, or replaced file
under a consumed agent-config tree. Files elsewhere in the group directory are not guarded. The existing
env/secret/file guards remain unchanged.

Malformed or unreadable agent config content is handled where it is today: reads are verified by the guard, and
snippet parse skips/warnings keep their current behavior. A group agent-config file that changes, is added, or
is removed requires group re-approval once per canonical group directory; it is never recorded in
`RootState.project_trust`.

### Agent config reader

- `reprovision.LoadConfigFilesForHost` resolves agent config from `ConfigScopesWithGroups`.
  `ResolveConfigSource` treats group scopes as user scopes in the same ordered list: `ConfigSource.UserDirs`
  contains generic user, group scopes outer to inner, and per-slug user, followed by the project dir as before.
- The primary/legacy namespace choice is one global decision across generic user, all groups, per-slug user, and
  project. The primary dir wins when it exists in any of them; otherwise the first alias that exists in any of
  them is used for every scope; a group primary or group alias participates like any other scope. A group
  primary dir therefore switches all scopes together, with the existing fallback warning.
- Snippet merging and mirror scanning/copying take the same ordered dirs: later scopes override earlier ones, so
  group content sits between generic and per-slug, and the project dir remains last. Group config dirs are
  absolute, matching the existing candidate construction. An absent group changes no existing output.
- `noLauncherConfigDir` and `suggestedSnippetDir` see group dirs as existing agent-config scopes; the suggested
  snippet dir remains the generic user dir.

### Transitional home/hooks split

In this slice `LoadConfigFilesForHost` still passes group-free `configpaths.ConfigScopes` dirs to
`loadHomeFiles` and `loadHooks` (and `NewResolver`'s home layer loading stays group-free). Home manifests, home
files, and hooks therefore remain unread from groups until the home-provisioning slice, and no unapproved group
home input is consumed. This is the same temporary staging split as the existing `ConfigScopes` helper; the home
slice removes it and uses one group-aware scope list for agent config and home/hooks.

### Group provenance labels

`reprovision.ConfigSource` carries the scope kind for every user dir it exposes, in parallel with
`UserDirs` and the primary/fallback dir lists (the kind order matches the dir order). Display derives labels
from that carried kind, never by parsing paths:

- fallback warnings (`describeConfigScopes`) render `group: "<path>"` for `ScopeGroup` and `user: "<path>"` for
  user scopes; project remains `project: "<path>"`;
- `config agent` prints each user dir with the same group/user distinction and keeps the existing
  primary/legacy-fallback wording; `config provision` and other consumers keep their existing output;
- `Describe`/load sources stay identical to what was read, so display cannot diverge from the resolved source.

When no group scopes are present, all existing `config agent`/fallback output is byte-identical.

## Out of scope

- Group `home:` manifests, provisioned home files, and hooks; `config home` group mappings.
- Launcher config keys (already in the launcher slice) and `config paths` rows.
- Config harden, learn mode, seeding, secret binding, and slice-3 group safety (#1555/#1564).
- Agent credentials in group config (no new credential semantics), group Dockerfile, automatic writes to any
  group file, and writable-mount consent (#1552).

## Acceptance

- A group agent snippet and a group mirror file apply to nested projects, with generic < groups outer to inner
  < per-slug < project order; per-slug/project override group content.
- A group primary dir or existing alias participates in the single all-scopes namespace decision; a group
  primary wins for every scope and triggers the existing legacy fallback warning when it drops a legacy dir.
- `config agent` and fallback warnings identify group dirs as group sources and user dirs as user sources, with
  byte-identical output when no groups exist.
- Group approval changes when a file in a consumed group agent-config tree changes/is added/is removed; approved
  reads are verified against the approved bytes; unrelated files in a shared group directory stay readable;
  unapproved/changed groups stay out of `ConfigScopesWithGroups`.
- Home/hooks remain group-free in this slice; no group file is written by learn/harden/seed/agent provisioning.

## Tests and docs

- `reprovision`: group `UserDirs` order, group snippet merge, mirror scan/copy, namespace choice across group
  primary/alias, fallback warning labels, `ConfigSource` kind alignment, group absent output identical,
  `config agent`/`Describe` group labels.
- `projecttrust`: `ComputeGroup` agent-tree projection, changed/added/removed files, guard of consumed trees
  only (unrelated shared-dir file readable), malformed/unreadable config, approval reuse and change.
- `cmd/agents-sandbox`: `config agent` group vs user output and byte-identical no-group output; gate behavior
  for unapproved groups; provision/preview with groups.
- Update `docs/configuration/agent.md`, `docs/commands.md` (`config agent`), the durable
  `specs/configuration/config-scopes.md` and `specs/configuration/project-config-trust.md` clauses for this
  slice, and add a changelog fragment.

## PR boundary

One PR, ordered after the launcher-config slice and before the home-provisioning slice. It deliberately leaves
the home/hooks staging split documented above so the home slice can remove it in one place.
