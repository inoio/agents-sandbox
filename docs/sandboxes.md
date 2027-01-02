---
title: Sandboxes
description: "Lifecycle and management of agents-sandbox sandboxes and their persistent home volumes: identity, idle timeout, concurrency and pruning."
layout: default
parent: Guides
nav_order: 10
---
# Sandboxes

agents-sandbox gives each project its own sandbox, a virtual machine that runs your agents. The sandbox keeps its
state between runs and stops on its own when it has been idle.

## Quick reference

You rarely manage sandboxes by hand: a run creates or reuses one for you. This table is the short answer for the cases
where you do; the sections that follow carry the detail.

| I want to ... | Run |
| --- | --- |
| See all sandboxes | `agents-sandbox list` |
| Stop the project sandbox | `agents-sandbox stop` |
| Remove the project sandbox | `agents-sandbox sandbox remove <name>` |
| Copy a file in or out of the project sandbox | `agents-sandbox sandbox cp <src> <dst>` |
| Merge the disk layers of long-lived sandboxes | `agents-sandbox sandbox compact --dry-run`, then `agents-sandbox sandbox compact` |
| Reclaim stale sandboxes, images, and internal state | `agents-sandbox prune --dry-run`, then `agents-sandbox prune --yes` |
| Remove a whole project (sandbox, home volume, image, state) | `agents-sandbox prune --purge [<slug>]` |
| See storage use | `agents-sandbox df` |

### Listing sandboxes

```console
agents-sandbox list
agents-sandbox sandbox list
```

Columns: `NAME`, `IMAGE`, `STATUS`, `CREATED` (`YYYY-MM-DD HH:MM:SS`). The `STATUS` cell is colored like
microsandbox when color is enabled: `running` in green, `stopped`/`created` dim, transitional states (`starting`,
`paused`, `draining`) in yellow, and `crashed` in red. With color disabled (for example, piped output) the status
renders as plain text.

The listing leaves out the task sandboxes a run creates for a prefill, copy, or edit; `--include-tasks` lists them
too.

A sandbox follows microsandbox's state machine:

| Status | Meaning |
| --- | --- |
| `created` | No live runtime; started on the next run. |
| `starting` | A protected boot is in progress; concurrent runs wait for it. |
| `running` | Accepts clients. |
| `draining`, `paused` | Protected from pruning but reject new clients. |
| `stopped`, `crashed` | No live runtime; can be started again. |

Unknown statuses are treated as unsafe and are not pruned or reused automatically.

### Pruning

Reclaim stale sandboxes, runner images, dangling Docker images, unused runtime RAM, and stale internal state:

```console
agents-sandbox prune                       # use manual-prune-age from config (default: 7d)
agents-sandbox prune --older-than 24h      # 24-hour threshold
agents-sandbox prune --dry-run             # preview only
agents-sandbox prune --yes                 # skip confirmation
```

Prune prompts for confirmation before removing anything (defaulting to no). Pass `--yes` to skip the prompt;
non-interactively, `--yes` is required or the command fails fast. `--dry-run` only previews and never prompts.

Batch `prune` is the **safe tier**: it never removes a home volume or the state that points at a surviving one, so
`prune --yes` can never destroy agent state. Instead, it **lists retired projects** — projects with no kept sandbox whose
most recent activity is older than the threshold — and points at `prune --purge` to remove one; it never deletes a
retired project or its volume. See [Retiring a project](#retiring-a-project) to delete one for real.

To prune a single artifact type rather than everything, use the dedicated subcommands:

```console
agents-sandbox image prune                 # cached runner images and dangling Docker images
agents-sandbox volume prune                # home volumes no project state or adoption claim (including malformed/checkout-less) names
agents-sandbox sandbox prune               # sandboxes (stale ones and leftover task workers)
```

Pruning removes:

- Stale sandboxes (not active in the age threshold) and everything they reference; task sandboxes count into the
  sandbox total and have **no age gate** — a stopped task worker is transient and reclaimed regardless of age. A stale
  sandbox that is in use or whose removal fails is left in place, and its runner image is retained with it until a later
  prune reclaims the sandbox.
- Runner images: the launcher keeps the variants a kept sandbox currently references, the current invocation's own
  project key, and the ones the project used within the age threshold (a stopped-not-yet-stale sandbox may still point
  at a pre-redesign digest ref), and removes every other ref (a pruned key's, orphaned content, aged-out variants,
  digest refs no sandbox uses, which are surplus at any age). A kept sandbox whose own image reference cannot be read
  keeps every image of that project-and-agent key from the launcher's removals, because none can be ruled out as the
  one it boots from. The
  launcher's removals stop at its own references: a reference whose parsed slug does not embed the launcher's
  14-character hash — a manually loaded single-segment image, or a registry image — is outside them, the same ownership
  boundary `image list` and `image remove` enforce.
- Unreferenced image data: after those removals, microsandbox's native image-data prune reclaims cached image data no
  sandbox or snapshot holds, then the manifests and layers that become unreachable. It takes no age term, keep list or ownership
  check, so the launcher runs it only when every runner-image ref it kept is one a project VM holds, or points at the
  same image as one that does; otherwise it waits for a later prune. It can still reclaim a foreign reference, and a
  held reference reloaded under the same name after its VM was created, while the image the VM pinned stays.
  `--dry-run` skips it. It is also deferred where the invocation retains a key — a `run`/`shell`'s startup auto-prune retains its own project key, which is what lets a `build` followed by a
  `run` reuse the built image, and a batch `prune` retains the key of a stale sandbox it leaves in place. Its
  `skipped (in use)` count covers entries the runtime skipped as busy (a concurrent pull, import, or export), so a
  nonzero count means a partial pass, not data kept because a sandbox holds it; a byte count the runtime cannot measure
  renders as unknown (`-`), never `0`.
- Dangling Docker images: after a rebuild the previous runner image is no longer referenced by any tag and is reclaimed
  by a scoped Docker image prune, gated by the `--older-than` threshold. Tagged images (base images and the current
  `:latest` runner) are left untouched; `--dry-run` enumerates and lists them without deleting. An image still in use by
  a container is skipped: an explicit `prune` warns about it, while auto-prune logs it verbosely.
- Unused runtime RAM: the published branch/snapshot memory backings that no live VM holds and that are older than the
  age threshold are reclaimed. The runtime revalidates ownership under its own locks, so the phase never races a live
  VM.
- Stale internal state: a `state.yaml` that records no home volume, unheld `claims/*.claim`, stale
  `clients/*.lock` leases, and emptied state subtrees (an empty `clients/` or agent dir as well as the slug dir). A state that records a home volume and root-state adoption
  claims are reclaimed only by `prune --purge`/`sandbox remove --purge`. The `locks/` tree is deliberately left
  alone — an empty file, and deleting a held one would split the lock. Internal state is swept only on a real prune,
  never a `--dry-run`.

Age is applied when deciding which sandboxes are stale, and that decision governs the runner images of a retired key: a
project whose sandbox has activity in the age threshold is left alone. Home volumes are never reclaimed by `prune`; a
project's volume is deleted only by its targeted `prune --purge`, and an orphaned volume (one no state or adoption
claim, including a malformed/checkout-less one, names) only by `volume prune`. A sandbox-less project's runner images lose the launcher's protection as their
agent refs age out, and are then reclaimed; they can always be rebuilt.

### Retiring a project

A project is **retired** when both hold: it has no **kept sandbox** — no running VM and no inactive VM within the age
threshold, for any of its keys, with task sandboxes not counting — and its most recent activity is older than the
threshold. Activity is the newest of the project VM's update time, the newest home volume's creation time, the newest
runner image's last use (falling back to creation), and the newest state-file mtime, so a recent build or run keeps the
project out of the candidate set. A live task sandbox keeps the project out of the candidate set too: it mounts the
project's home volume and image, so it must not be retired underneath.

Candidates come from every artifact the launcher can still observe — state directories, home volumes, runner images,
sandboxes, and root-state adoption claims — so a project whose state directory was deleted by hand, whose state was
lost, or that never reached a state write still surfaces through its leftover volume. Attribution follows ownership: a
home volume is credited to the state keys that reference it, so a legacy-named volume a checkout adopted is listed under
that checkout (never under the now-ownerless legacy slug), and only an orphan volume no state or adoption claim
references is listed under its own name. Batch `prune` only lists them; full removal is a targeted purge:

```console
agents-sandbox prune --purge [<slug>]              # or prune --purge=<slug>
agents-sandbox sandbox remove --purge [<slug>]     # the same engine, next to the remove command
```

`<slug>` is a project slug (whole project) or a `<slug>-<agent>` key (one agent); omit it to target the current
checkout. The age gate does not apply — naming the project is the intent. A running sandbox fails fast until `--force`
stops it first. The plan (sandboxes, home volumes, runner images, state, claims) is named before a single confirmation;
`--yes` skips the prompt and `--dry-run` previews it. A volume that fails to remove keeps its state file, so the pointer
to it survives. A purge removes a home volume only when the target owns it — by its name, by a state key the target
covers, or by an adoption claim the target's checkout holds — so purging a legacy slug never deletes a saved home a
different checkout adopted, and purging that checkout reclaims the legacy-named volume its state points at.

Auto-pruning runs behind `run` and `shell` (`agents-sandbox`, `agents-sandbox run`, `agents-sandbox sandbox run`) via
`sync.Once`: it starts once the session's VM exists and reports after the session closes. It is the safe tier too — it never removes a home volume — and uses a fixed default threshold of 30 days
unless `auto-prune-age` is set in config.

## Stopping and removing a sandbox

```console
agents-sandbox stop                    # graceful stop; state stays for the next run
agents-sandbox stop -f                 # stop and remove the sandbox's persisted state
agents-sandbox kill                    # force power-off; state may be corrupted
agents-sandbox kill -f                 # kill and remove the sandbox's persisted state
agents-sandbox sandbox remove <name>   # remove the sandbox
```

`stop` is graceful and keeps the sandbox's state, so the next run starts from where you left off. `kill` powers the
sandbox off immediately, without a graceful shutdown, and its state may be corrupted. The `-f` (`--force`) flag on `stop`
or `kill` also removes the sandbox's persisted state; for a sandbox that is already stopped or never fully started it
skips the stop or kill and removes the state on its own. `sandbox remove` deletes the sandbox but leaves that state in
place, so the next run recreates the sandbox against the same recorded home volume, and it refuses a running sandbox
unless `--force` is set, which stops it first. `--force` also allows removing a task sandbox — a prefill, copy, or edit
worker left behind by a killed run — which a plain removal refuses.

> **Note:** Stopping or removing a sandbox never deletes its home volume. The volume holds the agent's state and
> configuration; it is deleted only by `volume prune` (once orphaned), `prune --purge` (a whole project), or an explicit
> `volume remove`. See Pruning.

## Lifecycle

Each run follows this lifecycle:

![Sandbox lifecycle diagram]({% link diagrams/lifecycle.svg %})

```text
- Auto-prune: Remove stale sandboxes, images, and internal state (never volumes)
- Pre-flight checks (doctor): Docker, KVM, Git, private microsandbox runtime
- Image verify/build: `.agents-sandbox/Dockerfile` (or default image) → Docker image -> microsandbox image (read from the bare root next to `.git` in a bare checkout)
- Home volume verify/build: Persistent microsandbox home volume (`<checkout-slug>-<agent>-<timestamp>`) per checkout
- Sandbox creation or reuse: New or existing project-specific sandbox
- Provisioning: Copy agent config etc. (updated configs are re-provisioned).
- Daemon verify/start: Ensure/start microsandbox internal services
- Branch resolve: If `--worktree` (`-w`) specified, reuse or create an agent sandbox-internal worktree via daemon API
- Agent run: Execute the agent's attach command (e.g. `opencode2 --server http://127.0.0.1:4096`) against the worktree inside the sandbox
- Cleanup: Detach
```

## Identity: one sandbox per checkout and agent

Each checkout gets its own sandbox, and each agent inside it gets its own. The sandbox name is built from the checkout and the agent:

```text
<checkout-slug>-<agent>
```

Artifact names carry no vendor prefix. An artifact created by an earlier version keeps its `agents-sandbox-…` prefix
(project sandbox `agents-sandbox-vm-…`, task sandbox `agents-sandbox-task-…`, home volume `agents-sandbox-home-…`);
both shapes are found and reused, so an upgrade never rebuilds a sandbox or reimports an image. A reused legacy sandbox
keeps its legacy name until it is next recreated, then comes back prefix-free.

Project identity splits into two slugs, each governing the artifacts whose unit it matches:

- **checkout slug** — derived from the checkout's resolved git common directory. It keys the state directory, the
  sandbox name, the home volume, the locks, and the runner image tag. Two clones of one remote therefore get separate
  sandboxes and home volumes, while a checkout and the worktrees **inside** it share one. A worktree **outside** its
  checkout hashes its own root, so it keeps its own identity — state, sandbox, home volume, and image tag — for
  non-launch commands, but launching from it is refused.
- **repo slug** — derived from the origin remote URL. It keys the per-slug user config dir
  (`~/.config/agents-sandbox/<repo-slug>/`, see [Per-slug configuration]({% link configuration/launcher.md %}#per-slug-configuration))
  and the `org.agents-sandbox.project` grouping label, so `list --label project=<repo-slug>` and that config dir are
  shared by every clone.

Both slugs have the `<folder>-<hash>` shape; `<folder>` is the origin's repository name, or the checkout's own name when
there is no origin. The repo slug hashes the origin URL; the checkout slug hashes the resolved git common dir. For
example, a repo cloned from `git@github.com:inoio/myproject.git` gets a sandbox named
`myproject-<hash>-opencode2`, where `<hash>` comes from that checkout's common dir — so two clones read
the same folder name but different hashes. Runner images are built per checkout, so two clones with identical
Dockerfiles each build their own tag; the second build is a cache hit against the shared BuildKit cache.

The `/workspace` bind follows the identity: a run from inside a checkout, a worktree nested in it, or a subdirectory of
either binds the enclosing checkout root; a launch from a worktree outside its checkout is refused and points to the
[Bare Checkout with Worktrees Inside]({% link recipes/bare-worktrees.md %}) layout. The agent still starts in the
subdirectory the run was invoked from.

The sandbox is per checkout and agent, not per invocation. Subsequent runs connect to the existing sandbox (or start it
if stopped) rather than creating a new one. When the Docker image's Dockerfile has changed, the existing sandbox has to
be recreated, but it keeps its name. The home volume is untouched, so no user state is lost; see
[Home volumes](#home-volumes).

Sandboxes, home volumes, and state are scoped per `--agent`, so switching agents no longer tears down the project
sandbox, and multiple agents (e.g. `opencode2` and `pi`) can serve the same project concurrently. Sandboxes
created by earlier per-project versions (which did not carry an agent suffix) are abandoned rather than migrated —
they are not picked up by the agent-scoped names, and are reclaimed by `prune`.

## Home volumes

A home volume is the persistent `$HOME` inside the sandbox: it holds the agent's configuration and its session history.
It survives the sandbox being destroyed and the Dockerfile changing.

### Volume lifecycle

Home volumes are named `<checkout-slug>-<agent>-<timestamp>`. Which home volume is current is stored in the
project's state file (`~/.local/state/agents-sandbox/<checkout-slug>/<agent>/state.yaml`).

When the runner image changes (a new image digest, for example after an agent upgrade or a Dockerfile change), the
current home volume can almost always continue to be used. When the change also changes the image's home directory,
`keep` merges those changes into the volume per file (see
[Changes to the image's home directory](#changes-to-the-images-home-directory)). When an image change actually leads to
a sandbox rebuild (and not just the sandbox continuing on the current image, for example when the rebuild is deferred to
a later run), agents-sandbox applies the answer configured in `home-volume.on-image-change` and names it in one line;
the default is `keep`:

| Choice | What happens |
| --- | --- |
| keep | Keep using the current home volume, merging per-file changes to the image's home directory into it. |
| reset | Build a completely new home volume from the new sandbox's home directory, discarding the current home (for example, losing the agent's session history). |
| migrate | Build a new home volume like reset, then copy all files from the current home on top. |

Set `home-volume.on-image-change: ask` to be asked on every image change instead. The dialog also offers `quit`, and
after your answer it offers to save it in the user config file that sets `ask`. A project config is never rewritten,
because it is shared with your team: if `.agents-sandbox/config.yaml` sets `ask`, change it there. Under `ask`, a
non-interactive run keeps the existing home volume and tells you the image changed, and `--dry-run-vm` saves nothing.
A rebuild that is deferred — the VM keeps running on the current image — skips the question. The old volume is always kept, and the state file is
only updated once the chosen action has actually executed. This also applies after the sandbox was removed: the next
launch applies the chosen action to the existing home volume before creating a new sandbox.

### Changes to the image's home directory

A project Dockerfile can write into the home directory, for example installing a tool into `/home/dev/.local/bin` so it
is on the default `PATH`. The home volume is mounted over `/home/dev`, so the image's copy of that directory stays
hidden while the volume exists.

On `keep` (the default), when the image's home directory changed, agents-sandbox merges the image's files into the
existing volume per file before the sandbox starts:

- A file the image adds at a path your volume does not have arrives.
- A file the image adds beneath a directory you deleted is not copied back: your deletion wins, and it is not reported
  as a conflict.
- A file the image changes at a path you deleted is left absent: your deletion wins, and it is not reported as a
  conflict.
- A file the image changes at a path you did not change in your volume is updated to the image's version, unless the
  image changes the path's filesystem type (for example replacing an unchanged file with a symlink): then the merge
  keeps your file and reports the path as a conflict instead of updating it.
- A file the image removes at a path you did not change in your volume is removed from your volume.
- A file the image removes at a path you changed in your volume keeps your version, and agents-sandbox reports it as a
  conflict.
- A path changed in both the image and your volume keeps your version, and agents-sandbox prints one line naming the
  path.

The merge is silent when nothing changed. A tool that must follow the image belongs outside the home directory, in
`/usr/local/bin` or `/opt`, where the volume does not cover it.

The first merge of an older home volume that has no recorded manifest keeps every path already in the volume without
checking whether you changed it, so unchanged files are not updated; agents-sandbox reports the number of kept paths
rather than naming each one. Every later merge compares against the recorded manifest and follows the per-file keep rules.

`reset` and `migrate` differ between a file your volume does not have and one it already has:

- A file the image adds at a path your volume does not have arrives under both `reset` and `migrate`.
- A file the image changes at a path your volume already has arrives only under `reset`. `migrate` copies your home
  over the fresh one, so the volume's version wins.

To force the image's version over a conflict, reset the volume with `agents-sandbox volume reset`, which discards the
current home, or build a fresh volume from the image and copy only your other files onto it by hand with
`agents-sandbox volume edit`.

`volume edit` opens a shell with your current home at `/src` and the new volume at `/dst`; while it runs, it holds
the project's VM lifecycle lock and the source volume's write lock, so a concurrent keep merge waits for the edit to
finish instead of racing saves in `/src` and cannot start the project VM meanwhile. Your current home is not copied
automatically. A freshly seeded `/dst` is built from the image first, so the image's version of every changed or
conflicting file is already at its path in `/dst`; leave the image's conflicting file in `/dst` unchanged, because
copying your old version over it brings back the file you are trying to replace. If the image removed a file you
changed, that path is absent from a freshly seeded `/dst`; leave it absent in that case. A `/dst` reused from an
interrupted earlier edit may instead retain an older version of the file, so verify the file in `/dst` before
confirming the transfer. In the shell, copy only the other files you need (for example credentials) from `/src` to
`/dst`. Check `/dst` before you leave: after a clean exit, the edit asks you to confirm the transfer, and only a
confirmed transfer records the new volume. Your current home stays on disk until you remove it, so `volume list` still
shows it after the switch.

### Managing volumes

List all volumes:

```console
agents-sandbox volume list
```

Columns: `NAME`, `KIND`, `SIZE`, `CREATED` (`YYYY-MM-DD HH:MM:SS`). `SIZE` shows capacity for disk volumes and quota for
directory volumes, or `-` when unavailable.

Manual management:

```console
agents-sandbox volume migrate        # new volume, copy old volume files on top
agents-sandbox volume reset          # fresh volume from image
agents-sandbox volume edit           # new volume alongside old, manual transfer in a shell environment
agents-sandbox volume remove <name>  # delete a home volume (get the name from `volume list`)
```

The chosen volume is recorded in the state file, and the next run recreates the project sandbox so the new volume is
mounted at `$HOME`. Until then the running sandbox keeps the previous home volume mounted.

Home volumes are pruned when:

- You run `volume migrate|reset` with `--rm` (removes the old volume)
- `volume prune` reclaims an orphaned volume (no project state references it and no adoption claim — including a
  malformed/checkout-less one — names it) once the volume itself is older than the threshold, even when its slug has no
  VM
- `prune --purge` or `sandbox remove --purge` removes a whole project's volumes
- The state file is missing and a fresh volume is created (old volumes become orphaned)

## Idle timeout: when a sandbox stops

The idle timeout is `auto-stop-timeout`, which defaults to 10 seconds. When the last client detaches, the sandbox is not
stopped immediately; it stops once the idle timeout expires. Every agent, including `opencode2`, follows this path: the
sandbox is never held for in-flight sessions. The deprecated `auto-stop-on-active-sessions` and
`auto-stop-max-session-retries` keys are accepted as no-ops until they are eligible for removal in 0.10.0. A graceful
stop keeps the sandbox and its home volume, so the next run restarts in under a second. To clean up a stale sandbox,
stop it manually or let `prune` reclaim it.

The idle stop tears down everything inside the sandbox, including Docker containers. A container running in a
Docker-enabled sandbox is stopped with the VM; its definition survives in the sandbox's Docker state, so `docker start`
brings it back after the next connect. When the last client detaches with containers still running, the launcher warns
you so the stop is not a surprise. Raise `auto-stop-timeout` if you want the sandbox to stay up longer between runs.
`max-lifetime` is an optional lifetime cap, independent of activity: the sandbox is stopped once it has been up that
long since its last start, even while it is busy. Leaving it unset means unlimited.
`nested-virt: true` enables nested virtualization (guest KVM), so the sandbox can run its own VMs — a microsandbox
inside the sandbox, for testing agents-sandbox itself or running a KVM-dependent tool. It is applied at VM creation
only: on each boot the launcher attempts to open the guest KVM device to the sandbox user, warning and continuing if
it cannot, and a change to the setting on an
existing sandbox — enabling or disabling — recreates the project VM (a keep/quit prompt when another client is
attached; applied with a warning when alone). If the runtime cannot report the live setting, a change may go
undetected; to be certain, set `nested-virt` to the value you want and make `AGENTS_SANDBOX_NESTED_VIRT` agree — the
environment variable overrides the config key, so unset it or set it to the same value — then `agents-sandbox stop
--force` and re-run `agents-sandbox run`, passing `--agent <name>` to both if you did not start with the configured or
default agent. It requires host nesting support
(Linux x86-64 or Apple Silicon macOS); an unsupported host fails the create.
The Docker engine runs rootless, as the agent's `dev` user, so a container cannot gain root inside the sandbox; see
[The engine runs rootless]({% link runner-image.md %}#the-engine-runs-rootless) for what that changes.

Set these fields in launcher config:

<!-- doc-example: config -->
```yaml
auto-stop-timeout: "10s"
# max-lifetime: "7d"  # optional; unset = unlimited
# nested-virt: true   # optional; enable guest KVM (VM can run its own VMs)
```

See [Launcher configuration]({% link configuration/launcher.md %}#configuration-file) for the full field table. Of
these, only `nested-virt` has a CLI flag (`--nested-virt`); `auto-stop-timeout` and `max-lifetime` are config-only.

## Concurrency

Only one sandbox is created per checkout and agent, so concurrent invocations of agents-sandbox share it: additional
sessions connect to the existing sandbox rather than creating one.

A host-side file lock (`~/.local/state/agents-sandbox/locks/<checkout-slug>/<agent>.lock`) prevents race conditions
during first boot creation.

When another client is attached, config changes that would restart the agent daemon, stop/start the VM, or recreate the
sandbox trigger a prompt that lists what changed and asks whether to keep the running server/VM (defer) or quit (abort
the apply). A mount-only change does not recreate the VM: it stops and starts the same VM, preserving its root disk and
home volume. An environment-only change for an agent with a daemon restarts the server rather than the VM, so its prompt
offers keep current server, quit, or restart server now. When no other client is attached, the change applies right away
and the same list is printed as a warning. The default is always to defer — existing sessions are never cut off.
Choosing to keep skips the restart or live modification and still provisions updated config files into the sandbox, so
the next daemon restart picks them up. See
[Configuration]({% link configuration/launcher.md %}#resource-config-application) for details on how resource changes
are applied and their reconnect semantics.

## Why agents-sandbox runs its own runtime

This section is background: it explains why agents-sandbox does not use a microsandbox you installed yourself, and you
do not need it to use the sandboxes this page describes.

agents-sandbox provisions its own isolated microsandbox runtime under its data directory
(`~/.local/share/agents-sandbox/msb`, `$XDG_DATA_HOME/agents-sandbox/msb`, or the shortened `~/.asb/msb`), so it neither depends on nor interferes
with a microsandbox you installed yourself. A system-wide microsandbox is therefore not required, and no particular
`msb` version has to be present. agents-sandbox never uses `~/.microsandbox` as its runtime and never writes to it. The
only exception is the one-time legacy home-volume migration, which reads that directory to copy your old volumes; see
[Upgrading to 0.6]({% link install/upgrading.md %}) for its mechanics.

Owning the runtime also means managing it: `df` (and the `storage` group) reports its storage by category, while
`sandbox`, `volume`, and `image` `inspect`/`remove` cover the sandboxes, home volumes, and images it owns.
