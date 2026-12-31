---
description: Contract for the host→VM drop-in copy's file scope - which provision-rule selections are launcher-managed single config-format files and which are user content (the instruction files and the skills/commands/agents/prompts/extensions/themes/workflows trees, and a broad "**" glob's nested files) - shared by the disabled drop-in's stale-removal set and the first-run host probe and seed.
read_if: Changing `agent.ProvisionRule`/`ProvisionRules`, `agent.IsContentTreePattern`/`IsBroadGlobPattern`/`ProvisionRulesWithoutContentTrees`/`SelectManagedProvisionFile`/`EvalManagedProvisionRules`, `reprovision.provisionDestinations`/`ConfigFiles.Remove`/`ConfigFiles.Retired`/`agent.ProvisionRetirer`/`Provision`/`removeStalePaths`, the provisioning path-resolution and its conflict check (`resolveProvisioningPaths`/`validateResolvedMountWrites`/`ErrMountConflict`/`ErrPathResolution`), or `firstrun.HostFiles`/`SeedFromHost`; or diagnosing an in-VM instruction, skill, theme, or plugin file deleted when `provision-host-config` is off, or a config-named file inside a skill tree seeding over the agent's real config.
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

A symlink inside the home volume can lead the launcher's writes into a mount where no lexical conflict exists, and a
mount target reached through a symlink can sit where its resolution says. When provisioning first works in the VM it
plans the home files of the pass from read-only keep-login checks and resolves every path it may touch in one in-VM
call before the first write or removal: every path it touches — a write (including each state default's temporary
file), a cleanup path, the main config with its recorded base — and each touched path's parent directory, which an
entry write, rename-over, or remove is judged through, plus all mount targets including `/workspace`. The validation
judges only the pass's planned home writes: a keep-login target holding a renewing login is not a write. The answer
carries one location and one redirecting symlink per path, NUL-delimited, so newline and tab characters inside paths
survive. A path exists as the VM sees it (a symlink counts as existing), and a missing path resolves to its deepest
existing ancestor plus the missing remainder; a dangling or looping symlink — including a dangling one whose target
passes through a regular file — resolves to where the link points instead of failing the answer, so in-home links whose
targets are missing or cyclic do not block provisioning, and only a path that cannot be probed at all fails the
resolution and with it the whole run. A write whose resolution lands at or beneath a resolved mount target stops the
launch (`ErrMountConflict`, a fatal setup error, not the `provision failed (continuing)` warning) with the same message
parts as the lexical rejection, plus `via symlink` naming the redirecting symlink, and so does a write that only sits
as a directory entry inside a mounted directory while its own final link points elsewhere — remove, rename-over and
create act on the entry through the parent, without following anything on it. A mount whose target the resolution
reached through a symlink names that symlink and where it leads on its mount line. A cleanup path whose resolution —
own or parent-entry — lands in a mounted location is skipped like a lexical one, and reconciliation likewise skips a
main config or base that resolves into one as a path or an entry. A usage exit from the resolution names an image
missing the resolution: the launch stops with `ErrHelperOutdated` — recreate the VM to adopt the current runner image —
instead of the provisioning warning, and provisioning wrote nothing. Any other answerless resolution — a refused exec,
a non-zero exit, a garbled reply — stops the launch like the mount conflict (`ErrPathResolution`, provisioning paths
could not be checked against the mounts, instead of the `provision failed (continuing)` warning), and provisioning wrote
nothing: the boot hooks would still run whatever scripts already sit in the home, so the launch may not continue with
writes the check could not see. Failures of the writes after a successful resolution keep the `provision failed
(continuing)` warning. The plan and resolution run before every provisioning write or removal; loaded configs always
hand provisioning a merged main config to reconcile. The lexical pre-check does not list the state default's temporary
write, since a temporary file shares the state file's directory and no valid configured target under `/tmp` could
lexical-match there; the in-VM resolution judges it.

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
the VM except when a path is at or beneath a configured bind-mount target lexically, through a symlink, or as a
directory entry whose parent resolves into one; `Materialize`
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
