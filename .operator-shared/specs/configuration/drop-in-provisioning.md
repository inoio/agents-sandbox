---
description: 'Contract for the host→VM drop-in copy - which provision-rule selections are config and credential files and which are user content, the record of what the copy wrote and how switching it off takes that back, and the first-run host probe and seed that reuse the rules.'
read_if: 'Changing `agent.ProvisionRule`/`ProvisionRules`, `agent.IsContentTreePattern`/`IsBroadGlobPattern`/`ProvisionRulesWithoutContentTrees`/`SelectManagedProvisionFile`/`EvalManagedProvisionRules`, `reprovision.HostCopy`/`hostCopyLedger`/`provisionDestinations`/`readHomeMounts`/`ConfigFiles.Retired`/`agent.ProvisionRetirer`/`Provision`/`removeStalePaths`, or `firstrun.HostFiles`/`SeedFromHost`; or diagnosing an in-VM file or setting removed, or a copied one left, when `provision-host-config` is off, or a config-named file inside a skill tree seeding over the agent''s real config.'
---

# Drop-in provisioning file scope

The opt-in drop-in copy (`provision-host-config: true`) walks each agent's `agent.ProvisionRule`s and
copies the selected host files into the VM. Two mechanisms reuse those same rules for a narrower
purpose and must not treat user content as launcher-managed config: taking the copy back when
provisioning is switched off, and the first-run host probe and seed.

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

A rule may also select everything with a broad recursive glob. opencode2 declares no named trees: its
`.config/opencode` rule is `"**"` (with negations), which selects every nested file, so a
launcher-managed config file cannot be told from the user-authored trees by shape.
`agent.SelectManagedProvisionFile` therefore narrows a broad-glob rule to the rule dir's top level,
where the launcher's config and credential files live, and `agent.EvalManagedProvisionRules` is the
walk that applies it. A file the glob also selects deeper than the top level — a skill's `config.json`,
a theme, a plugin — is never a managed file.

## Switching the copy off

No copied host credential may stay in the VM once `provision-host-config` is off, and nothing the agent wrote may be
lost. So the launcher records what the copy wrote, in `~/.local/state/agents-sandbox/host-copy.json` on the home volume
(mode 0600: like the main config's base, it holds copied config), and the first provisioning with the switch off takes
exactly that back:

- **Recorded before copied, and the record only grows** while the copy is on. It is stored before the first file is
  written, and a run that cannot read or store it copies nothing. So it covers every version an interrupted run may have
  left, and files since deleted on the host.
- **Config and credential files** are recorded as one document per file with every key the copy ever wrote
  (`configmerge.UnionKeys`; a key keeps its first value). They are reconciled like the
  [main config](main-config-ownership.md), whose base is added to the record's keys: every key the copy wrote goes, also
  one the agent changed, and the agent's own keys stay. A file left without keys is removed. When the file or a version
  the copy wrote does not parse, the host's keys cannot be told apart, so the file is removed and named. This also holds
  when snippets take over the main config.
- **Every other file** is recorded by the digests of the copied versions. It is removed when it is one of them; a changed
  one is kept and named once. The directories stay.
- **Once.** A file taken back leaves the record, and the empty record stays, so later runs do not touch what the agent
  writes at these paths. A file that could not be read, written or removed stays recorded and the next run tries again.
- **Not from a mount.** Files in a bind mount are the host's own, so nothing is removed from one, the main config is not
  retracted there, and its stale siblings and retired copies stay. `Provision` reads the mounts from the VM's
  `/proc/mounts` and stops when it cannot. The record and the main config's base stay until the mount is gone, because it
  can hide a copy in the home volume. Until then they hold copied config, like the mount itself.
- **Not before a `home:` entry is applied.** A `home:` file is written once per VM start. An entry added since then has not
  replaced the copy yet, so the path stays recorded, and the copy stays in the VM, until the next start. That start takes
  the copy back before it writes the `home:` file, so `keep-login` does not preserve a copied login.
- **A volume without a record** (from before it existed, or with a damaged one) gets one removal, named, of the config and
  credential files the copy would take from the host now, except the main config and the paths a `home:` entry or the
  mirror supplies. Each is recorded as a file with unknown keys, so only a failed removal is tried again. Files since
  deleted on the host, and copied instructions and skills, stay. A fresh volume passes through this with nothing to
  remove.

Two limits: the stale siblings of the main config (`ConfigFiles.Remove`) are removed on every run, copy or not, so keys
the agent added to a copied `opencode.json` do not survive. And every run with the copy on overwrites the copied files
beside the main config, so the keys that are kept there are those the agent wrote since the last such run.

The record is writable in the VM, so entries that leave the home are ignored. A copy the agent stored elsewhere is out of
reach.

`Materialize` renders a target directory and keeps no record: with provisioning off it removes the config and credential
files the copy would take from the host on every call.

`Materialize`'s target may reach the host home the drop-in copies from (`config provision --target "$HOME"`, or
through symlinks). It never deletes a file that is, after following symlinks, the host home's file at the same
home-relative path, neither as a stale sibling nor by retracting the main config; only the launcher's own recorded
base is exempt. Such a target is not refused, because seeding the machine's own home is a documented use.

## Retired drop-in copies

Narrowing a rule leaves an earlier copy in existing home volumes, and a volume without a record cannot name it. An agent names such files through
`agent.ProvisionRetirer` (opencode2's host-service `service.json`), and `LoadConfigFilesForHost` lists
them in `ConfigFiles.Retired` on every run, with provisioning on or off. `Provision` deletes them from
the VM; `Materialize` (`config provision --target`) does not, because its target is a machine where the
agent runs directly and may write that file itself. A retired path must be one the agent
never writes inside the VM, since the removal cannot tell a copy from an in-VM file. A path a `home:`
entry or the mirror writes is not removed: the explicit target owns it, and removing it first would
defeat a `keep-login` check or leave the file missing if the write later fails.

## Host probe and seed

The first-run host probe (`firstrun.HostFiles`) and its UC4 seed consider only the single
launcher-managed files. The seed writes each selected file under the managed config dir by base name,
so a config-named file inside a content tree (a codex skill bundling `config.toml`, a claude-code
skill shipping `settings.json`) would collide with — and overwrite — the agent's real config. The
probe walks with the same broad-glob narrowing, so opencode2's top-level `opencode.json` is offered
while a `skills/<name>/opencode.json` the glob also selects is not. Walking only the single-file
provision rules removes that collision and keeps a skill change from re-arming the first-run
decision.
