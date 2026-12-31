---
description: Contract for the host→VM drop-in copy's file scope - which provision-rule selections are launcher-managed single config-format files and which are user content (the instruction files and the skills/commands/agents/prompts/extensions/themes/workflows trees, and a broad "**" glob's nested files) - shared by the disabled drop-in's stale-removal set and the first-run host probe and seed.
read_if: Changing `agent.ProvisionRule`/`ProvisionRules`, `agent.IsContentTreePattern`/`IsBroadGlobPattern`/`ProvisionRulesWithoutContentTrees`/`SelectManagedProvisionFile`/`EvalManagedProvisionRules`, `reprovision.provisionDestinations`/`ConfigFiles.Remove`/`ConfigFiles.Retired`/`agent.ProvisionRetirer`/`Provision`/`removeStalePaths`, or `firstrun.HostFiles`/`SeedFromHost`; or diagnosing an in-VM instruction, skill, theme, or plugin file deleted when `provision-host-config` is off, or a config-named file inside a skill tree seeding over the agent's real config.
---

# Drop-in provisioning file scope

The opt-in drop-in copy (`provision-host-config: true`) walks each agent's `agent.ProvisionRule`s and
copies the selected host files into the VM. Two mechanisms reuse those same rules for a narrower
purpose and must not treat user content as launcher-managed config: the stale-removal set built when
provisioning is off, and the first-run host probe and seed.

## Launcher-managed files vs user content

A provision rule selects either a single launcher-managed file — a config or credential file, a
single-file pattern whose name has a config-format extension (`settings.json`, `config.toml`,
`auth.json`) — or user content. `agent.IsContentTreePattern` classifies a content tree: a non-negated
gitignore directory pattern (a trailing slash) for `skills/`, `commands/`, `agents/`, `prompts/`,
`extensions/`, `themes/`, `workflows/`, or `recipes/`. A negation (a leading `!`) only narrows a
broader selection and is never a content tree. The instruction files (`CLAUDE.md`, `AGENTS.md`,
`AGENTS.override.md`) are single files, not trees, but user content too.

`agent.ProvisionRulesWithoutContentTrees` returns the rules with the tree patterns removed (dropping
a rule left with no patterns), keeping single-file patterns and negations.

A rule may also select everything with a broad recursive glob. opencode declares no named trees: its
`.config/opencode` rule is `"**"` (with negations), which selects every nested file, so a
launcher-managed config file cannot be told from the user-authored trees by shape.
`agent.SelectManagedProvisionFile` therefore narrows a broad-glob rule to the rule dir's top level,
where the launcher's config and credential files live, and `agent.EvalManagedProvisionRules` is the
walk that applies it. A file the glob also selects deeper than the top level — a skill's `config.json`,
a theme, a plugin — is never a managed file.

## Writes into configured bind mounts

A configured bind mount's guest target is off-limits to provisioning writes. Before any VM or state work, the run
rejects a `home:` entry, a drop-in file beside the main config, a mirror file, or a state default at or beneath a
configured bind mount, with one error naming the config file that declares the mount, the mount's guest target and host
source, and every conflicting entry or file (a `home:` entry with its key and declaring config file; a drop-in or
mirror file with its host source path). The fix is to mount a subdirectory or remove the conflict. A mount with nothing
to write beneath it stays valid. `config provision --target` ignores mounts and is unaffected. Stale cleanup and
main-config reconciliation keep skipping mounted paths without error (`main-config-ownership.md`).

## Stale removal when provisioning is off

With `provision-host-config` off, `reprovision.LoadConfigFilesForHost` appends the drop-in
destinations to `ConfigFiles.Remove` so a previously copied host file cannot linger, and
`Provision`/`Materialize` delete them, except that `Provision` leaves paths at or beneath configured
bind-mount targets untouched. Only the launcher-managed files are removed: the config-file
family, plus single files with a config-format extension. A content tree or an instruction file is
left alone, because the agent may also have written it inside the sandbox (an in-VM `/memory`
`CLAUDE.md`, an in-sandbox skill); deleting it would discard content the launcher never wrote, and
the same holds for a config-shaped file a broad glob selects inside `themes/`, `skills/`, or
`plugins/`. This matches the user-facing scope in `docs/configuration/agent.md`: only previously
drop-in-copied config and credential files are removed. `Provision` reports each removal through the
UI, so a path that disappears has a visible cause.

`Materialize`'s target may reach the host home the drop-in copies from (`config provision --target "$HOME"`, or
through symlinks). It never deletes a file that is, after following symlinks, the host home's file at the same
home-relative path, neither as a stale sibling nor by retracting the main config; only the launcher's own recorded
base is exempt. Such a target is not refused, because seeding the machine's own home is a documented use.

## Retired drop-in copies

Narrowing a rule leaves an earlier copy in existing home volumes, and the stale-removal set cannot
reach it, because it is built from the current rules. An agent names such files through
`agent.ProvisionRetirer` (opencode's host-service `service.json`), and `LoadConfigFilesForHost` lists
them in `ConfigFiles.Retired` on every run, with provisioning on or off. `Provision` deletes them from
the VM except when a path is at or beneath a configured bind-mount target; `Materialize`
(`config provision --target`) does not, because its target is a machine where the
agent runs directly and may write that file itself. A retired path must be one the agent
never writes inside the VM, since the removal cannot tell a copy from an in-VM file. A path a `home:`
entry or the mirror writes is not removed: the explicit target owns it, and removing it first would
defeat a `keep-login` check or leave the file missing if the write later fails.

## Host probe and seed

The first-run host probe (`firstrun.HostFiles`) and its UC4 seed consider only the single
launcher-managed files. The seed writes each selected file under the managed config dir by base name,
so a config-named file inside a content tree (a codex skill bundling `config.toml`, a claude-code
skill shipping `settings.json`) would collide with — and overwrite — the agent's real config. The
probe walks with the same broad-glob narrowing, so opencode's top-level `opencode.json` is offered
while a `skills/<name>/opencode.json` the glob also selects is not. Walking only the single-file
provision rules removes that collision and keeps a skill change from re-arming the first-run
decision.
