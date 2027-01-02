---
description: 'Contract for the host→VM drop-in copy''s file scope - which provision-rule selections are launcher-managed single config-format files and which are user content (the instruction files and the skills/commands/agents/prompts/extensions/themes/workflows trees, and a broad "**" glob''s nested files) - used by the first-run host probe and seed, the copy-off gate a learning start passes, and what switching the copy off does with an existing home volume.'
read_if: 'Changing `agent.ProvisionRule`/`ProvisionRules`, `agent.IsContentTreePattern`/`IsBroadGlobPattern`/`ProvisionRulesWithoutContentTrees`/`SelectManagedProvisionFile`, `ConfigFiles.Remove`/`volume.OfferHomeWithoutHostCopy`/`HostCopySettledVolume`/`ConfigFiles.Retired`/`agent.ProvisionRetirer`/`agent.GuestHomeLinker`/`reprovision.guestHomeLinksFor`/`layGuestHomeLinks`/`Provision`/`removeStalePaths`, the provisioning path-resolution and its conflict check (`resolveProvisioningPaths`/`validateResolvedMountWrites`/`ErrMountConflict`/`ErrHelperOutdated`/`ErrPathResolution`), the guest helper''s `resolve` verb, `learningRequiresHostCopyOff`, or `firstrun.HostFiles`/`SeedFromHost`; or diagnosing the copy-off ask a learning start shows while the copy is on, the new-home-volume question at a start with `provision-host-config` off, a mount conflict during provisioning, a claude-code install wrapper that did not (or should not) appear, or a config-named file inside a skill tree seeding over the agent''s real config.'
---

# Drop-in provisioning file scope

The opt-in drop-in copy (`provision-host-config: true`) walks each agent's `agent.ProvisionRule`s and
copies the selected host files into the VM. The first-run host probe and seed reuse those same rules for a
narrower purpose and must not treat user content as launcher-managed config.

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
where the launcher's config and credential files live. A file the glob also selects deeper than the top level — a skill's `config.json`,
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
therefore plans the home files of the pass from read-only checks — the written-home-files record of the VM start and,
for a keep-login target, its current content — and then resolves every path in one guest-helper call before the first
write or removal: every path it touches — a write (including each state default's temporary file and the
written-home-files record), a cleanup path, the main config with its recorded base — and each touched path's parent
directory, which an entry write, rename-over, or remove is judged through, plus all mount targets including
`/workspace`. The resolution judges the pass's planned home writes only: a record that already holds them — the attach
to a running VM — plans none, keeps what the VM since made of the files (a symlink into a mount included), and names
the home files changed on the host instead. The resolution is the bundled guest
helper's `resolve` verb: the paths feed in NUL-delimited over stdin, so neither an argument-size limit nor a custom
base's coreutils matters, and the answer carries one location and one redirecting symlink per path, NUL-delimited, so
newline and tab characters inside paths survive. A path exists as the VM sees it (a symlink counts as existing), and a
missing path resolves to its deepest existing ancestor plus the missing remainder; a dangling or looping symlink —
including a dangling one whose target passes through a regular file — resolves to where the link points instead of
failing the answer, so in-home links whose targets are missing or cyclic do not block provisioning, and only a path
that cannot be probed at all fails the verb and with it the whole
resolution. A write whose resolution lands at or beneath a resolved mount target stops the launch (`ErrMountConflict`,
a fatal setup error, not the `provision failed (continuing)` warning) with the same message parts as the lexical
rejection, plus `via symlink` naming the redirecting symlink, and so does a write that only sits as a directory entry
inside a mounted directory while its own final link points elsewhere — remove, rename-over and create act on the
entry through the parent, without following anything on it. A mount whose target the resolution reached through a
symlink names that symlink and where it leads on its mount line. A cleanup path whose resolution — own or
parent-entry — lands in a mounted location is skipped like a lexical one, and reconciliation likewise skips a main
config or base that resolves into one as a path or an entry.
A usage exit from the helper names an image that predates the resolution verb: the launch stops with
`ErrHelperOutdated` — recreate the VM to adopt the current runner image — instead of the provisioning warning, and
provisioning wrote nothing. Any other answerless resolution — a refused exec, a non-zero exit, a garbled reply — stops
the launch like the mount conflict (`ErrPathResolution`, provisioning paths could not be checked against the mounts,
instead of the `provision failed (continuing)` warning), and provisioning wrote nothing: nothing is provisioned, but
the boot hooks would still run whatever scripts already sit in the home, so the launch may not continue with writes
the check could not see. Failures of the writes after a successful resolution keep the `provision failed
(continuing)` warning. Provision marks a failure's outcome `RefusedBeforeWrite` when the failure came from that
pre-write phase — the helper preflight, the home-file plan, the resolution, the mount validation — and not from the
writes themselves, so the strict write-back guard keeps a learning session's baseline over the home instead of
retiring it. The helper-capability preflight runs before the home-file plan, and
the plan and resolution run before every provisioning write or removal: loaded configs always hand
provisioning a merged main config to reconcile, and the written-home-files record is a write of the pass this start
has none yet, so both passes with a record and passes without one resolve and judge the paths their writes use. The
lexical pre-check does not list the
state default's temporary write or the record, since a temporary file shares the state file's directory and no valid
configured target under `/tmp` could lexical-match there; the in-VM resolution judges both.

## Guest home links

An agent's own install checks can expect its command at a home-relative path the launcher's pinned install does not
occupy: claude-code (2.1.358) looks for it at `~/.local/bin/claude` and reports it `missing or broken` while the path
is absent, pointing the user at `claude install`, which would download an unpinned claude. A profile with such a path
implements `agent.GuestHomeLinker` (`GuestHomeLinks`, each `Target` the pinned tool-tree binary and `Link`
home-relative); at provisioning (`reprovision.guestHomeLinksFor`/`layGuestHomeLinks`) the launcher lays each declared
link only when its path holds nothing (its resolution answers the path itself with no symlink and the filesystem has
no entry), so a link someone else laid — claude-code's own installer or the user's — keeps running, and the
launcher's own link of an earlier start is not relaid. A link is never laid while its target binary is not in the VM
(a dangling link would hand the agent's own checks a non-running install) or while its path resolves beneath a
configured bind mount (a never-through-a-mount write, like a state file below one). Provisioning asks the path
resolution over the links like every other touched path, so one resolution covers them; a helper failure of a lay is
a provisioning error that names the link. Only claude-code declares links today (`~/.local/bin/claude` to the tool
tree's claude), and claude-code's checks name exactly such a launcher wrapper as their expected case. `Materialize`
ignores the links: its target is a host machine where the agent runs its own install.

## Switching the copy off

Learning requires this switch off first: while `provision-host-config` still resolves on, every learning
start — `run --learn`, a first-run-menu learning choice, or a run continuing a recorded session — asks once to
write `provision-host-config: false` to the per-slug user config (`learningRequiresHostCopyOff` in
`cmd/agents-sandbox`), before its learning choice applies anything; the ask's full contract — the layers the
write cannot override, non-interactive handling, the surfaces without the gate — is the learn-mode hub
([the copy-off gate](../onboarding/learn-mode.md#the-copy-off-gate)). A yes turns that run into a run with
the switch off, so it then goes through this section's volume question like every other run with the switch
off; the ask itself settles no home volume.

With `provision-host-config` off, setup does not wipe an existing home volume. It still reconciles the main config
(`main-config-ownership.md`) and removes other files in its config-file family (`ConfigFiles.Remove`), except that cleanup
leaves paths at or beneath configured bind-mount targets untouched; copied files outside that family may remain because
the launcher keeps no inventory of the full host copy. Instead, `run` and `shell`
offer a home volume that never had the copy (`volume.OfferHomeWithoutHostCopy`, at the end of `ensure-image`, never
under `--dry-run-vm`):

- `HomeState.HostCopySettledVolume` names the home volume that is not asked about. It is set when a volume is created
  from the image alone (fresh home, `volume reset`, the image-change reset), carried by a copy of a settled volume
  (`volume migrate` of the recorded volume, the image-change migrate), and set when the user declines. Every other
  volume, including one from before this field, a recovered one, a `volume edit` result, and a migration from a named
  other volume, may hold host credentials. While a question is open, the field holds a unique `asked:<token>` marker
  instead; it is not a settled volume.
- A run with the switch on clears it at the start of `ensure-vm`, before a recreate's image-change home action and VM
  startup, then clears it again when VM ensure succeeds and before setup writes config (`volume.ForgetHostCopyAnswer`).
  The first clear fails before VM startup when it cannot be written; the second prevents a concurrent switch-off decline
  during VM startup from settling the volume before this run copies host config, and clears a marker a recreate's
  reset/migrate home action may have carried onto the replacement volume.
- Before the question opens, the `asked:<token>` marker is written under the home-state lock only if the current
  `HomeVolume` still matches the volume captured for the offer and `HostCopySettledVolume` does not already name that
  volume; otherwise the offer is dropped without prompting.
- The question is asked only while no VM of the project is active; a stopped VM has no clients. A running VM, one whose
  status cannot be read, a missing operator (`IsInteractive`, so `--yes` does not answer), and a learning session in the
  state, which a reset would discard, leave a warning, and nothing is recorded.
- A yes replaces the volume as `volume reset` does, under the project-VM lock, removes the project's stopped VMs, which
  mount the old volume, and keeps that volume; removing it is left to `volume remove` and `volume prune`. The run plans
  as for a project without a VM. The question says a stopped project VM, if present, will be removed. The default is no,
  and type-ahead is discarded before the question.
- Either answer first takes the project-VM lock without waiting and checks that no VM is active, then is written only
  if one check holds under the state lock: the recorded volume is the one asked about, no learning session is pending,
  and `HostCopySettledVolume` still holds this question's unique open marker (`asked:<token>`) written before the
  question. A host copy or a later question overwrites the marker, so an earlier answer cannot settle. A yes rechecks
  the state, removes the stopped VMs outside the home-state lock (under the project-VM lock) after the prefill, and
  rechecks the state again at commit, so slow runtime listing or removal does not block other state transactions of the
  project. If a VM is removed or found already gone before a later removal fails, the replacement is dropped and the run
  stops with an error naming the changed VM(s), the failed removal, and a rerun instruction; the old volume remains.
  The run likewise stops with a rerun instruction when the commit fails after a VM is gone. When the project-VM lock is busy or a removal fails before any VM was removed or found already gone, the launcher
  warns and records nothing.

## Retired drop-in copies

Narrowing a rule leaves an earlier copy in existing home volumes. An agent names such files through
`agent.ProvisionRetirer` (opencode2's host-service `service.json`), and `LoadConfigFilesForHost` lists
them in `ConfigFiles.Retired` on every run, with provisioning on or off. `Provision` deletes them from
the VM except when a path is at or beneath a configured bind-mount target lexically, through a symlink, or as a
directory entry whose parent resolves into one; `Materialize` (`config provision --target`)
does not, because its target is a machine where the agent runs directly and may write that file itself. A retired path must be one the agent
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
