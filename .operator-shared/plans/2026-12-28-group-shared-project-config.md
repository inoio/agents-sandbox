---
description: 'Slice 2 design: enable project-group scopes for launcher config, agent config, and home/hooks, with config paths/agent labels; user value shared project settings.'
read_if: 'Working on group-shared project config (#1556), viperconfig/reprovision/homeconfig group scopes, config paths group rows, or the slice-1 staging helper.'
---

# Group-shared project configuration (launcher, agent, home)

Status: design approved 2026-12-28. Slice 2 of 3 for issues #1554 (foundation, env/secrets), #1556 (this), #1555 (audit/automation safety). Writable-mount trust consent is separate in #1552.

## Why

Slice 1 shares env and secrets across a directory group. Projects under the same group also share launcher settings (`config.yaml`), agent config directories (snippets/mirrors), and `home:` files/hooks. This slice gives a group's `.agents-sandbox/` the full config-scope behavior except the project-only `Dockerfile`.

## Foundation

This slice consumes the foundation contract in [group-shared env and secrets](2026-12-28-group-shared-env-secrets.md): group roots are inside canonical `$HOME`, outside any git checkout, anchored on `Identity.BindRoot`, ordered generic user < groups outer→inner < per-slug user < project, trusted user-layer config, and retained by `WithoutProjectLayer`.

During slices 1 and 2, `ConfigScopesWithGroups` is the temporary opt-in helper and the old `ConfigScopes` remains group-free for later consumers. Slice 3 switches the remaining readers and removes the split.

## Slice 2 inputs

- **Launcher config file** (`config.{yaml,yml,json,jsonc,json5}`): merged in scope order by `viperconfig.NewResolver`; `LayerSettingOwner`/`SettingValue`/setting writer see group layers with the same precedence.
- **Agent config directories**: group dirs join `ConfigSource` user dirs in order; snippet merging, mirrored files, and the global primary/legacy namespace choice consider group dirs (a group primary dir participates in the same all-scopes decision).
- **Home provisioning and hooks**: `home:` entries and hooks load from group `.agents-sandbox` dirs in scope order; relative sources resolve against the group's `.agents-sandbox`; hooks are trusted host config.
- **Display**: `config paths` prints one row per group launcher-config layer (label `group config`, path, `(missing)` only when no launcher config file exists there) and the hint names directory-group config; `config agent`/reprovision source displays label group directories distinctly where scope kinds are available.
- **Dockerfile** stays project-only; no group Dockerfile.

Unchanged: group scopes are never approval-gated or in `RootState.project_trust`; no automatic writes to group files; no secret substitution change; no change to project-layer trust.

## Non-goals

- No automatic harden/learn/seed handling of groups until #1555 (those consumers still use the group-free source list in this slice).
- No group Dockerfile, no outside-home groups, no explicit registration/marker.

## Acceptance

- Group `config.yaml`, agent snippet/mirror, and `home:`/hook apply to nested projects in precedence order and are overridable per-slug/project.
- `config paths` and `config agent` identify the group directory supplying a layer; existing non-group output is byte-identical.
- Group file changes trigger existing config/env/secret/reconfig paths, not new approval prompts.
- Docs/specs updated for launcher config, agent config, home provisioning, and `config paths`; tests cover all three readers and display.
