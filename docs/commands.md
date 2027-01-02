---
title: Commands
description: "Reference for every agents-sandbox subcommand, its aliases, its flags, and the global options shared by all commands."
layout: default
parent: Reference
nav_order: 10
---
# Commands

This page lists every agents-sandbox subcommand, alias, and flag. Deprecated flags, config keys, and environment
variables are listed in [Deprecations]({% link deprecations.md %}).

The commands are grouped by area; jump to a group:

- **Runtime:** [`run`](#run), [`shell`](#shell), [`stop`](#stop), [`kill`](#kill), [`copy`](#copy), [`list`](#list), [`tree`](#tree), [`doctor`](#doctor), [`version`](#version), [`upgrade`](#upgrade), [`completion`](#completion)
- **Build and images:** [`build`](#build), [`image`](#image)
- **Pruning:** [`prune`](#prune), [`prune --purge`](#prune---purge), [`image prune`](#image-prune), [`volume prune`](#volume-prune), [`sandbox prune`](#sandbox-prune), [`sandbox compact`](#sandbox-compact)
- **Storage:** [`df`](#df), [`storage`](#storage)
- **State:** [`state repair`](#state-repair)
- **Configuration:** [`config`](#config), [`config paths`](#config-paths), [`config harden`](#config-harden), [`config provision`](#config-provision-name)
- **Agents:** [`config agent`](#config-agent-name), [`config home`](#config-home)
- **Volumes:** [`volume`](#volume)
- **Sandboxes:** [`sandbox`](#sandbox)

## Global flags

These flags are available on every command.

| Flag          | Short | Default | Purpose                                                         |
|---------------|-------|---------|-----------------------------------------------------------------|
| `--yes`       | `-y`  | `false` | Assume yes to all prompts; authorizes destructive commands non-interactively |
| `--quiet`     | `-q`  | `false` | On list commands, print identifiers only; otherwise suppress stdout output |
| `--log-level` | `-l`  | `info`  | Minimum log level to show (`error`, `warning`, `info`, `verbose`) |

## Commands

### run

Run a coding agent in a microsandbox VM. This is the default command — `agents-sandbox` with no subcommand is equivalent to `agents-sandbox run`.

```console
agents-sandbox [ARGS...]                          # default: run the configured agent
agents-sandbox -w bugfix-fix-thing [ARGS...]            # worktree session
agents-sandbox --dry-run                          # read-only preview
agents-sandbox -m 8G -c 4 -- -c "fix bug"         # CPU/memory + ops
agents-sandbox -- -c "fix bug"                    # arguments to the agent
```

Arguments after `--` are forwarded to the agent. Arguments before `--` that don't match flags are also forwarded.

To continue a session, pass the agent's own resume arguments from the same directory, for example
`agents-sandbox --agent claude-code -- --continue` or `agents-sandbox --agent codex -- resume --last`. The resume
command an agent prints when it exits, such as `codex resume <id>`, runs only inside the VM; on the host, put
`agents-sandbox --agent <name> --` in front of its arguments. For `claude-code` and `codex`, agents-sandbox prints the
command that continues the latest session after the agent exits. It repeats the flags the run was started with,
except `--rebuild`, `--learn`, and `--setup`, so it starts the same VM. Credentials in a URL value, such as a `--proxy` user and
password, are printed as `<credentials>`; fill them in again.

**Flags:**

| Flag           | Short | Default  | Purpose                                                                                                                                    |
|----------------|-------|----------|--------------------------------------------------------------------------------------------------------------------------------------------|
| `--worktree`   | `-w`  | `""`     | Isolated agent worktree named <name>, optionally starting from base ref <name>:<base>                                  |
| `--rebuild`    | `-r`  | `false`  | Rebuild runner image before starting (clean rebuild that pulls the latest base image; still offers an agent upgrade if one is available)                                                                      |
| `--no-rebuild` | —     | `false`  | Reuse the existing runner image even if its inputs changed, and skip the agent upgrade check. A missing image is still built; a pre-helper image is rejected with rebuild guidance. Can't be combined with `--rebuild` or `--agent-version`. See [Runner Image]({% link runner-image.md %}#reuse-a-stale-image) |
| `--agent-version` | —  | `""`     | Pin the version agents-sandbox installs into the runner image (default: latest). Ignored for a user-provided agent. |
| `--dry-run`    | `-n`  | `false`  | Read-only preview of a run: report the agent version (or that it resolves at build time), whether the runner image would build (with the reasons a real build logs) or be reused, and whether the home volume would be created or reused — without building, creating a volume, writing state, starting a VM, attaching, or making any network request. It also installs no microsandbox runtime, so a fresh host gets the plan without the download. When the reported version is a known, non-pinned one, its line notes `(upgrade check not run)` |
| `--cpus`       | `-c`  | `0`      | vCPUs for the sandbox (0 = all)                                                                                                            |
| `--memory`     | `-m`  | `4G`     | Memory limit, e.g. `4G`, `512M`                                                                                                            |
| `--disk-size`  | —     | `""`     | Project VM root disk size (e.g. 16G). Empty = microsandbox runtime default (~4 GiB). A larger value grows the root disk live; a smaller one rebuilds the VM. An invalid value is rejected with an error. |
| `--tmp-size`   | —     | `""`     | Size of `/tmp` tmpfs in the sandbox; unset defaults to `min(2G, memory/2)`. An invalid value, or one at least the memory limit, is rejected with an error. |
| `--workspace-quota` | — | `16G` | Guest-write quota for the `/workspace` bind mount (e.g. `32G`), bounding writes on top of the host repo. Applied at VM creation; a change triggers recreation. An invalid value is rejected with an error. |
| `--dry-run-vm` | —     | `false`  | Skip the VM lifecycle but prepare everything else. A project without a home volume gets none: creating it needs a VM, so the first run with a VM creates it. |
| `--serve-only` | `-s`  | `false`  | Start the agent server published on host loopback at a dynamically allocated host port (no in-VM TUI); press `Ctrl-D` to exit, or send `SIGINT`/`SIGTERM` when stdin is not a terminal. The printed `http://127.0.0.1:<port>` URL is authoritative — use it (rather than assuming a fixed port) to connect from clients like Opencode Desktop. opencode2's server requires the baked credential `opencode:opencode` (username:password). |
| `--port` | `-p` | `[]` | Publish a VM port on the host loopback: `<port>` or `<host>:<guest>` (TCP only, e.g. `3000` or `8080:3000`); comma-separated or repeated. Opt-in — no ports are published by default. Applied at VM creation; a change triggers recreation. Also settable via the `ports:` config key and `AGENTS_SANDBOX_PORTS`. See [Networking]({% link configuration/networking.md %}#published-ports). |
| `--agent`      | —     | `opencode2` | Coding-agent profile to run: `opencode2` (default), `claude-code`, `codex`, `pi`, or another [built-in agent]({% link configuration/agent.md %}#built-in-agents).                                                      |
| `--learn` | — | `false` | Start an [experimental learning session]({% link learn-your-setup.md %}#learn-from-a-session) directly, without any setting. While `provision-host-config` is on, learning asks first to switch it off. |
| `--setup` | — | `false` | Reopen the [setup menu]({% link learn-your-setup.md %}#reopen-the-setup-menu), even after a previous decision. Activates learn mode for that run without `experimental.learn-mode`. Requires an interactive run. Cannot be combined with `--learn` or `--yes`. |
| `--notify`     | —     | `off`     | Notification channels: `on`, `off`, `desktop`, or `audio` (both `--notify <mode>` and `--notify=<mode>` work; bare `--notify` = `on`). Overridable via `AGENTS_SANDBOX_NOTIFY`. Session status comes from `opencode2`, `claude-code`, `codex`, `grok-build`, `kimi-code`, `mistral-vibe` and `qwen-code`; with any other agent the channels carry what [`notify-send` in the sandbox]({% link configuration/notifications.md %}#notify-send-in-the-sandbox) sends. |
| `--open-links` | —    | `true`   | Open links from the VM (`xdg-open`) in the host's browser; `--open-links false` or `--open-links=false` turns it off. Overridable via `AGENTS_SANDBOX_OPEN_LINKS`. See [Opening links]({% link configuration/opening-links.md %}). |
| `--nested-virt` | —   | `false`  | Enable nested virtualization (guest KVM), so the VM can run its own VMs — for example a microsandbox inside the sandbox. Off by default. Applied at VM creation; on each boot the launcher attempts to open the guest KVM device to the sandbox user, warning and continuing if it cannot, and a change to the setting on an existing VM — enabling or disabling — triggers a recreation (deferred when another client is attached; applied with a warning when alone); if the runtime cannot report the live setting, a change may go undetected; to be certain, set `nested-virt` to the value you want and make `AGENTS_SANDBOX_NESTED_VIRT` agree — the environment variable overrides the config key, so unset it or set it to the same value — then `agents-sandbox stop --force` and re-run `agents-sandbox run`, passing `--agent <name>` to both if you did not start with the configured or default agent. Requires host nesting support (Linux x86-64 or Apple Silicon macOS). Also settable via the `nested-virt` config key and `AGENTS_SANDBOX_NESTED_VIRT`. |
| `--docker`     | —     | `false`  | Bake the Docker engine and its bundled buildx plugin into the runner image; overrides the project Dockerfile's declaration in both directions                                                               |
| `--docker-compose` | — | `false`  | Bake the Docker Compose CLI plugin into the runner image; implies `--docker` and overrides the project Dockerfile's Compose marker in both directions. Explicit true overrides explicit `--docker=false`. Diverging sources warn with the resolved state. |

**Aliases:** `sandbox run`

---

### shell

Start a sandbox VM and open an interactive shell. Useful for debugging the sandbox environment. Shares the common run/shell flags with `run`.

With `--dry-run`, `shell` builds no image, creates no volume, writes no state, starts no VM, and makes no network request. Like `run`, it skips the prerequisite check (`doctor`) on a preview, so it installs nothing.

```console
agents-sandbox shell
agents-sandbox shell -w bugfix-fix-thing
```

**Flags:**

| Flag       | Short | Default | Purpose                                                          |
|------------|-------|---------|------------------------------------------------------------------|
| `--root`   | —     | `false` | Attach the shell as root (debug/maintenance). Only available on shell. |
| `--docker` | —     | `false` | Bake the Docker engine and its bundled buildx plugin into the runner image; overrides the project Dockerfile's declaration in both directions |
| `--docker-compose` | — | `false` | Bake the Docker Compose CLI plugin into the runner image; implies Docker and overrides the project Dockerfile's Compose marker in both directions. Diverging sources warn with the resolved state. |

**Aliases:** `sh`, `sandbox shell`

---

### build

Build or rebuild the runner Docker image. If `.agents-sandbox/Dockerfile` exists in the project directory, it's layered on top of the base image. In a bare checkout the project directory is the bare root next to `.git`, so the Dockerfile is read from there; a worktree-level `.agents-sandbox/` is ignored, with a warning. The Docker engine (with its bundled buildx plugin) is included when the project Dockerfile declares it — a final-stage `# agents-sandbox:docker` marker or a `runner-base-docker` base — or when explicit `docker` config, `--docker`, or `AGENTS_SANDBOX_DOCKER` asks for it. The optional Compose plugin is included when the final stage carries an `# agents-sandbox:docker-compose` marker or explicit `docker-compose` config, `--docker-compose`, or `AGENTS_SANDBOX_DOCKER_COMPOSE` asks for it; Compose implies Docker, and explicit Compose `true` wins over explicit Docker `false`. Each capability follows explicit config > Dockerfile content > off, with a present-but-`false` explicit value suppressing content, and any divergence among markers, base, config, environment, or flags warns with the winning source and resolved state. See [Runner Image]({% link runner-image.md %}#docker-in-docker).

```console
agents-sandbox build        # build or update if needed
agents-sandbox build -r     # force clean rebuild
agents-sandbox build --agent-version 0.5.0  # pin a specific agent version
```

**Flags:**

| Flag                 | Short | Default  | Purpose                                                         |
|----------------------|-------|----------|-----------------------------------------------------------------|
| `--rebuild`          | `-r`  | `false`  | Force a clean rebuild that pulls the latest base image          |
| `--dry-run`          | `-n`  | `false`  | Dry run without building or installing the microsandbox runtime |
| `--agent`            | —     | `opencode2` | Coding-agent profile to build: `opencode2` (default), `claude-code`, `codex`, `pi`, or another [built-in agent]({% link configuration/agent.md %}#built-in-agents). Without it, the configured `agent` (or `AGENTS_SANDBOX_AGENT`). |
| `--agent-version`    | —     | `""`     | Pin the version agents-sandbox installs into the image (default: latest). Ignored for a user-provided agent |
| `--docker`           | —     | `false`  | Bake the Docker engine and its bundled buildx plugin into the runner image; overrides the project Dockerfile's declaration in both directions |
| `--docker-compose`   | —     | `false`  | Bake the Docker Compose CLI plugin into the runner image; implies Docker and overrides the project Dockerfile's Compose marker in both directions. Explicit true overrides explicit `--docker=false`. Diverging sources warn with the resolved state. |

> The version flag does not replace an agent already supplied by a custom base or project Dockerfile.

**Aliases:** `image build`

#### build dockerfile

Print the runner Dockerfile exactly as it would be built for the current project, without invoking docker. The output reflects the selected agent profile, the Docker and Docker Compose settings (including the `# agents-sandbox:docker-compose` marker's plugin stages), and layers the project's `.agents-sandbox/Dockerfile` (if any) on top of the base image. Both capabilities follow the same precedence as `build` (explicit config > Dockerfile content > off), with Compose implying Docker and explicit Compose `true` overriding explicit Docker `false`. Diagnostics — a legacy or near-miss marker, an ignored earlier-stage marker, a config override or suppression of a Dockerfile signal, or diverging capability sources — are printed to stderr, so stdout stays a clean, pasteable Dockerfile. In a bare checkout the project Dockerfile is read from the bare root next to `.git`, not the launched worktree.

```console
agents-sandbox build dockerfile            # default agent, no docker
agents-sandbox build dockerfile --docker   # with the Docker engine block
agents-sandbox build dockerfile --agent claude-code
```

**Flags:**

| Flag              | Short | Default    | Purpose                                                     |
|-------------------|-------|------------|-------------------------------------------------------------|
| `--agent`         | —     | `opencode2` | Coding-agent profile to build: `opencode2`, `claude-code`, `codex`, `pi`, or another [built-in agent]({% link configuration/agent.md %}#built-in-agents). Without it, the configured `agent` (or `AGENTS_SANDBOX_AGENT`). |
| `--agent-version` | —     | `""`       | Pin the agent version rendered into the preview (default: no pinned default) |
| `--docker`        | —     | `false`    | Bake the Docker engine and its bundled buildx plugin into the runner image; overrides the project Dockerfile's declaration in both directions |
| `--docker-compose` | —    | `false`    | Bake the Docker Compose CLI plugin into the runner image; implies Docker and overrides the project Dockerfile's Compose marker in both directions. Diverging sources warn with the resolved state. |

**Aliases:** `image build dockerfile`

---

### stop

Gracefully stop the project VM. State remains for future reuse.

With `--force`, also remove the VM's persisted state. A VM that is already stopped — or that never fully started — is
not stopped again, only removed. A sandbox that does not shut down within 30 seconds fails the command and stays running;
use [`kill`](#kill) for it.

While another process is creating or starting the same project's sandbox, the command fails with an in-use hint; retry once
that finishes.

```console
agents-sandbox stop
agents-sandbox stop -f     # stop and remove VM state (also a stopped or never-started VM)
```

**Aliases:** `sandbox stop`

**Flags:**

| Flag        | Short | Default     | Purpose                                     |
|-------------|-------|-------------|---------------------------------------------|
| `--force`   | `-f`  | `false`     | Remove VM's persisted state, also for a stopped or never-started VM |
| `--dry-run` | `-n`  | `false`     | Show what would be stopped without stopping |
| `--agent`   | —     | `opencode2`  | Coding-agent profile to stop; without it, the configured `agent` (or `AGENTS_SANDBOX_AGENT`) |

---

### kill

Force-kill the project VM. Equivalent to powering off. State may be corrupted.

With `--force`, also remove the VM's persisted state. A VM that is already inactive — stopped, or never fully started —
is not killed again, only removed.

While another process is creating or starting the same project's sandbox, the command fails with an in-use hint; retry once
that finishes.

```console
agents-sandbox kill
agents-sandbox kill -f     # kill and remove VM state (also a stopped or never-started VM)
```

**Aliases:** `sandbox kill`

**Flags:**

| Flag        | Short | Default     | Purpose                                   |
|-------------|-------|-------------|-------------------------------------------|
| `--force`   | `-f`  | `false`     | Remove VM's persisted state, also for a stopped or never-started VM |
| `--dry-run` | `-n`  | `false`     | Show what would be killed without killing |
| `--agent`   | —     | `opencode2`  | Coding-agent profile to kill; without it, the configured `agent` (or `AGENTS_SANDBOX_AGENT`) |

---

### copy

Copy a single file between the host and the current checkout's project VM, in either direction. Exactly one of the two
operands is a host path and the other is a guest path written as `vm:<absolute-path-inside-the-VM>`; both written as
`vm:`, or neither, is an error. The VM must be running — `copy` never starts a stopped one. The checkout is resolved
like `stop` and `kill`, keyed by the checkout slug; the transfer itself is non-destructive. A host→VM copy whose guest destination is the same host
file through the managed `/workspace` bind or a configured read-write mount is refused rather than truncating its own
source.

```console
agents-sandbox cp ./patch.diff vm:/workspace/patches/patch.diff   # host → VM
agents-sandbox cp vm:/workspace/out.log ./out.log         # VM → host
agents-sandbox cp ./patch.diff vm:/workspace/patches/patch.diff --format json
```

**Aliases:** `sandbox copy`

**Flags:**

| Flag          | Short | Default | Purpose                                                                                    |
|---------------|-------|---------|--------------------------------------------------------------------------------------------|
| `--quiet`     | `-q`  | `false` | Suppress the transfer line                                                                 |
| `--format`    | —     | `""`    | Output format (`json`); can't be combined with `-q`                                        |
| `--agent`     | —     | `opencode2`  | Coding-agent profile whose project VM to copy into or out of; without it, the configured `agent` (or `AGENTS_SANDBOX_AGENT`) |

---

### prune

Prune stale VMs, runner images, dangling Docker images, unused runtime RAM, and stale internal state in one pass.
Staleness is determined by age — resources older than the threshold are pruned. The native image-data sweep has no age
term of its own, so it runs only when it cannot remove a runner image the launcher keeps (see
[`image prune`](#image-prune)). Batch `prune` is the **safe tier**: it
never removes a home volume or the state that points at a surviving one, so `prune --yes` can never destroy agent state.
To prune a single artifact type, use the `image prune`, `volume prune`, or `sandbox prune` subcommands.

Instead of deleting a project that is gone, batch `prune` **lists retired projects** — projects with no kept sandbox
whose most recent activity is older than the threshold — and points at [`prune --purge`](#prune---purge) to remove one.
The candidates come from every artifact the launcher can still observe (state directories, home volumes, runner images,
sandboxes, and root-state adoption claims), so a project whose state directory was deleted by hand still surfaces
through its leftover volume. Attribution follows ownership: a volume is credited to the state keys that reference it, so
a legacy-named volume a checkout adopted is listed under that checkout, not the ownerless legacy slug. The list is
read-only: batch `prune` never deletes a retired project or its volume.

The summary line reads `Pruned N VMs, N home volumes, N docker images, N msb images`; the home-volume count is always
`0` here. When the runtime reclaims runtime RAM or reports native image-prune data, following `runtime memory:` and
`image data:` lines carry the file and byte counts, and a line reports reclaimed internal state (unheld claims, stale
client leases, state files that recorded no home volume, and emptied state subtrees) when any was swept. A byte
count the runtime cannot measure renders as unknown (`-`), never `0`.

The runtime-memory phase reclaims the published branch/snapshot memory backings that no live VM holds, gated by the same
`--older-than` threshold, and honors `--dry-run` through the runtime's own preview. The runtime's age filter is in whole
seconds, so a subsecond `--older-than` (for example `500ms`) rounds up to one second rather than collapsing to no filter.

Unless `--dry-run` is set, prune asks for confirmation before removing anything (defaulting to no). Pass the global
`--yes` to skip the prompt; non-interactively, `--yes` is required or the command fails fast instead of blocking.
`--dry-run` only previews and never prompts. `--older-than` rejects a non-positive value. A stale VM that another
session is creating or starting at that moment is skipped and reclaimed by a later prune.

```console
agents-sandbox prune                       # use --older-than, else manual-prune-age from config, else 7d
agents-sandbox prune --older-than 24h      # 24-hour threshold
agents-sandbox prune --yes                 # skip the confirmation prompt
agents-sandbox prune --dry-run             # preview only (no prompt)
agents-sandbox prune --format json         # machine-readable report on stdout
agents-sandbox prune --purge               # purge the current checkout's project
```

**Flags:**

| Flag           | Short | Default | Purpose                            |
|----------------|-------|---------|------------------------------------|
| `--older-than` | —     | `config` | Prune threshold. Falls back to `manual-prune-age` from config, then to `7d` (e.g. `24h`, `7d`). Rejects a non-positive value. |
| `--dry-run`    | `-n`  | `false` | Preview what would be pruned (no confirmation) |
| `--format`     | —     | `""`    | Output format. `json` prints a structured report on stdout. |
| `--purge`      | —     | —       | Purge one project instead of pruning (see [`prune --purge`](#prune---purge)). Optional value or positional target. |
| `--force`      | `-f`  | `false` | With `--purge`, purge even when a sandbox is running (stopping it first). Ignored without `--purge`. |

---

### prune --purge

Remove one project's artifacts — its sandboxes (a running one stopped first), home volumes, runner images, state files,
claims, and root-state adoption claims — in an order that never orphans a volume or drops the last pointer to one. A
volume is removed only when the target owns it — by its name, by a state key the target covers, or by an adoption claim
the target's checkout holds — so purging a legacy slug never deletes a saved home a different checkout adopted, and
purging that checkout reclaims the legacy-named volume its state points at. A volume that fails to remove keeps its
state file, so the pointer to it survives. The age gate does not apply: naming the project is the intent.

`<target>` is a project slug (whole project) or a `<slug>-<agent>` key (one agent); omit it to purge the current
checkout (an error outside one). A running sandbox fails fast; pass `--force` to stop it first. The plan is named, then
confirmed once. `--yes` skips the prompt, `--dry-run` prints the plan without deleting, and `--format json` prints it as
structured output.

The project's sandboxes are destroyed under their per-project sandbox locks, all taken before anything is deleted: while a
sandbox of the target is being created or started elsewhere, the purge fails with an in-use hint unless `--force`, which
waits for the lock instead, and the refusal leaves the target untouched (the per-key home locks wait either way). A sandbox
that starts while the plan is being confirmed is likewise refused unless `--force`. A project sandbox that fails to destroy
stops the purge before its volumes and state are removed — a surviving sandbox keeps its home volume — though the
stale-state sweep that runs under the locks has already gone ahead. A task sandbox that fails to remove is only reported:
the purge goes on to its volumes and state. A sandbox replaced by a different one under the same name while the plan was
confirmed is refused as well, whatever the force, and so is a project sandbox of the target that appeared in the meantime.
A forced purge waits at most 30 seconds for a project sandbox to shut down.

```console
agents-sandbox prune --purge                                # purge the current checkout
agents-sandbox prune --purge myproj-1mjusbm3wikhb0          # whole project
agents-sandbox prune --purge myproj-1mjusbm3wikhb0-opencode2 # one agent key
agents-sandbox prune --purge --dry-run                      # preview the plan
agents-sandbox prune --purge --yes                          # skip the confirmation
agents-sandbox prune --purge --force                        # stop a running sandbox first
```

`--purge` shares one engine with [`sandbox remove --purge`](#sandbox-remove).

---

### image prune

Prune cached runner images. It removes no VM, so it keeps every image a project VM still references, including the
runner image of a stale, stopped VM: that image is reclaimed by [`prune`](#prune), which removes the VM holding it.

The launcher keeps the runner-image refs it still needs under `--older-than`: a ref a kept VM holds, an agent ref used
within the threshold and — for a kept VM whose own reference cannot be read, so none can be ruled out as the one it
boots from — every ref of that project-and-agent key. A key with no VM keeps its agent refs until they age out; a ref
that parses no agent — an orphaned digest ref — is surplus at any age. It removes every other runner-image ref, and
those removals are the `images` count and the `msb-image` entries of `--format json` (whose `details` also carries the
Docker-phase entries). Their ownership boundary is the one `image list` and
`image remove` enforce: a reference whose parsed slug does not embed the launcher's 14-character hash — a manually
loaded single-segment image, or a registry image — is never removed by the launcher.

After them it can run microsandbox's native image-data prune, which reclaims cached image data no sandbox or snapshot
holds. That sweep takes no age term, keep list or ownership check: it drops every reference whose image no sandbox or
snapshot holds. The launcher therefore runs it only when every runner-image ref it kept is one a project VM holds, or
points at the same image as one that does; otherwise the sweep waits for a later prune. It can still reclaim a foreign reference, and a held reference reloaded under the same name after its VM was
created, while the image the VM pinned stays. `--dry-run` skips it. A `run`/`shell` startup auto-prune passes its
own key and always defers it, as does a batch `prune` that leaves a stale VM in place. Its `N skipped (in use)`
counts entries the runtime skipped as busy — a concurrent pull, import, or export — so a nonzero count means a partial
pass, not data kept because a sandbox holds it; its reclaimed byte count renders as `-` when the runtime cannot
measure it. An msb image's `stale_for_seconds` detail is filled from its last use (falling back to its creation
time), never a hardcoded `0`.

Dangling Docker images are pruned with the same `--older-than` threshold: `--dry-run` enumerates and lists them without
deleting, and `--format json` reports each as a `docker-image` detail. Tagged images (base images and the current
`:latest` runner) are left untouched.

```console
agents-sandbox image prune                      # use manual-prune-age from config (default: 7d)
agents-sandbox image prune --older-than 24h     # 24-hour threshold
agents-sandbox image prune --yes                # skip the confirmation prompt
agents-sandbox image prune --dry-run            # preview only
agents-sandbox image prune --format json        # machine-readable report on stdout
```

**Flags:**

| Flag           | Short | Default | Purpose                                                                             |
|----------------|-------|---------|-------------------------------------------------------------------------------------|
| `--older-than` | —     | `config` | Prune threshold. Falls back to `manual-prune-age` from config, then to `7d` (e.g. `24h`, `7d`). |
| `--dry-run`    | `-n`  | `false` | Show what would be pruned without deleting (no confirmation)                        |
| `--format`     | —     | `""`    | Output format. `json` prints a structured report on stdout.                         |

---

### volume prune

Prune orphaned home volumes — volumes no project state file references and no adoption claim (including a
malformed/checkout-less claim) names or retains as a failed edit's replacement — once the volume itself is older than
`--older-than`, even when its slug has no
VM. A volume still owned by a project state reference or an adoption claim (including malformed/checkout-less) is never
removed here — a project's stated volume is deleted only by
[`prune --purge`](#prune---purge) (or `volume remove`). Every volume a state retains as a failed edit's replacement is
kept and warned as such (`still owned by <project> (retained replacement)`), and its state file survives with it; a
stale retained record whose volume no longer exists does not keep the state alive. When a project's last home volume
is removed, its state file is removed too, unless it still records a volume the prune kept.

```console
agents-sandbox volume prune                     # use manual-prune-age from config (default: 7d)
agents-sandbox volume prune --older-than 24h    # 24-hour threshold
agents-sandbox volume prune --yes               # skip the confirmation prompt
agents-sandbox volume prune --dry-run           # preview only
agents-sandbox volume prune --format json       # machine-readable report on stdout
```

**Flags:**

| Flag           | Short | Default | Purpose                                                                             |
|----------------|-------|---------|-------------------------------------------------------------------------------------|
| `--older-than` | —     | `config` | Prune threshold. Falls back to `manual-prune-age` from config, then to `7d` (e.g. `24h`, `7d`). |
| `--dry-run`    | `-n`  | `false` | Show what would be pruned without deleting (no confirmation)                        |
| `--format`     | —     | `""`    | Output format. `json` prints a structured report on stdout.                         |

---

### sandbox prune

Prune stale sandboxes and leftover task workers. Task sandboxes fold into the VM count and have **no age gate** — a
stopped task worker is transient and reclaimed regardless of age. Only project VMs are age-gated. A project VM that
another session is creating or starting at that moment is skipped and reclaimed by a later prune.

```console
agents-sandbox sandbox prune                    # use manual-prune-age from config (default: 7d)
agents-sandbox sandbox prune --older-than 24h   # 24-hour threshold
agents-sandbox sandbox prune --yes              # skip the confirmation prompt
agents-sandbox sandbox prune --dry-run          # preview only
agents-sandbox sandbox prune --format json      # machine-readable report on stdout
```

**Flags:**

| Flag           | Short | Default | Purpose                                                                             |
|----------------|-------|---------|-------------------------------------------------------------------------------------|
| `--older-than` | —     | `config` | Prune threshold. Falls back to `manual-prune-age` from config, then to `7d` (e.g. `24h`, `7d`). |
| `--dry-run`    | `-n`  | `false` | Show what would be pruned without deleting (no confirmation)                        |
| `--format`     | —     | `""`    | Output format. `json` prints a structured report on stdout.                         |

---

### df

Show storage usage of agents-sandbox's private runtime home, grouped into the categories microsandbox reports
(`images`, `snapshots`, `branch memory`, `snapshot memory`, `sandboxes`, `volumes`) plus the host-side `runtime`
install (`bin`/`lib`). The table mirrors `msb df`; `-` means unknown. `--verbose` adds each category's objects with
their host paths, retention reasons, and accounting details. `--format json` prints a structured report shaped like
microsandbox's storage report (unknown counters are `null`). `--format json` and `--quiet` are mutually exclusive.
Only the private runtime home is observed; a user's own `~/.microsandbox` is never touched. When the backend cannot
report storage, the categories show as unknown and a note explains why.

```console
agents-sandbox df                     # category totals
agents-sandbox df --verbose           # per-object rows and host paths
agents-sandbox df --format json       # machine-readable report on stdout
agents-sandbox df --quiet             # category names only
```

**Flags:**

| Flag        | Short | Default | Purpose                                           |
|-------------|-------|---------|---------------------------------------------------|
| `--verbose` | —     | `false` | List per-object rows and host paths               |
| `--format`  | —     | `""`    | Output format. `json` prints a structured report. |

---

### storage

Storage maintenance group. `storage df` and `storage prune` are aliases for the top-level [`df`](#df) and
[`prune`](#prune) commands.

```console
agents-sandbox storage df --verbose
agents-sandbox storage prune --older-than 24h --yes
```

---

### state repair

Quarantine a corrupt launcher-global state file (`~/.local/state/agents-sandbox/state.yaml`). An unparsable file
blocks update checks and the runtime migration; the error names this command. `state repair` renames
the file to `state.yaml.corrupt-<timestamp>` and the next run starts from a fresh launcher state, so recorded update
checks, migration progress, and adoption claims are lost. Nothing is deleted. A healthy or missing file is left alone,
and a file written by a newer agents-sandbox is refused: upgrade instead. The command does not need the microsandbox
runtime.

```console
agents-sandbox state repair
```

---

### list

List all sandboxes on this host (across all projects).

```console
agents-sandbox list
agents-sandbox ls
agents-sandbox sandbox list
agents-sandbox list --quiet              # names only
agents-sandbox list --format json        # machine-readable output
```

**Aliases:** `ls`, `sandbox list`

Prints a header row followed by one line per agents-sandbox VM with columns
`NAME`, `IMAGE`, `STATUS`, and `CREATED`. `CREATED` uses `YYYY-MM-DD HH:MM:SS`,
matching microsandbox's own sandbox listing. The `STATUS` cell is colored like
microsandbox when color is enabled (`running` green, `stopped`/`created` dim,
transitional states yellow, `crashed` red); with color disabled it renders as
plain text.

The default output is the human table. Pass `-q`/`--quiet` to print identifiers
only (one sandbox name per line), or `--format json` for structured output (a
top-level array on stdout). The two are mutually exclusive.

The listing hides the task sandboxes a run creates for a prefill, copy, or edit,
so a project view stays readable. Pass `--include-tasks` to list them too; they
are named by their own `<slug>-<agent>-<counter>` or legacy
`agents-sandbox-task-*` shape, whatever labels they carry.

**Flags:**

| Flag              | Short | Default | Purpose                                                                                                 |
|-------------------|-------|---------|---------------------------------------------------------------------------------------------------------|
| `--label`         | —     | —       | Filter to sandboxes carrying the given `KEY=VALUE` label. Repeatable; labels are AND-matched.           |
| `--include-tasks` | —     | `false` | Also list prefill/copy/edit task sandboxes, which the default listing hides.                            |
| `--limit`         | —     | `0`     | Limit the number of sandboxes listed (`0` = no limit).                                                  |
| `--running`       | —     | `false` | Only list running sandboxes.                                                                            |
| `--stopped`       | —     | `false` | Only list stopped sandboxes.                                                                            |
| `--format`        | —     | `""`    | Output format. `json` prints a top-level array of `{name,status,image,created,updated,labels}` objects. |

`--running` wins over `--stopped` when both are set.

---

### config

Inspect agent and home configuration.

```console
agents-sandbox config
agents-sandbox cfg
```

**Aliases:** `cfg`

#### config agent [name]

Show the merged snippet config, the verbatim config-dir mirror files, and the host files drop-in-provisioned into the VM for an agent (default: the configured agent, `opencode2`).

```console
agents-sandbox config agent opencode2
agents-sandbox config agent --agent pi
```

**Flags:**

| Flag       | Short | Default    | Purpose                                                                 |
|------------|-------|------------|-------------------------------------------------------------------------|
| `--agent`  | —     | `opencode2` | Coding-agent profile to inspect: `opencode2` (default), `claude-code`, `codex`, `pi`, or another [built-in agent]({% link configuration/agent.md %}#built-in-agents). |

The agent is resolved from the `--agent` flag, then the positional `[name]`, then the configured agent, then `opencode2`. Passing both `--agent` and a positional `[name]` (conflicting values) returns an "ambiguous" error.

The output names the launcher (host) config dirs actually read, as absolute paths, one line per scope:

```text
agent: opencode2
config dirs (primary):
  user: "/home/me/.config/agents-sandbox/opencode2"
  user: "/home/me/.config/agents-sandbox/myproject-<hash>/opencode2"
  project: "/work/repo/.agents-sandbox/opencode2"
```

One `user:` line is printed per user scope in precedence order — the generic user dir, then the per-slug user dir — and the project dir follows last. A dir that does not exist is marked `(missing)`, e.g. `user: "/home/me/.config/agents-sandbox/opencode2" (missing)`. The header label is `primary` when the agent's own namespace is used, or `legacy fallback "<namespace>"` when the agent is reading its legacy namespace (see [agent configuration]({% link configuration/agent.md %})). These are host launcher-config dirs; the guest agent config path is always `~/.config/opencode` regardless.

Each host file is listed as `merged` (its VM path is the main config path, reconciled with the agent's own settings unless that path or its recorded base is covered by a configured bind mount), `skipped` (a file of the config-file family, not copied because snippets exist), or `not merged` (copied verbatim). Verbatim mirror files are listed as their host source path → VM path.

#### config provision [name]

Materialize the agent's provisioned config into a host directory instead of a VM. It writes exactly the files the
launcher would provision into a sandbox — the merged snippet config, the verbatim config-dir mirror, the host drop-in
copy, and the `home:` files — under the target directory, mapping each VM path to the same relative path. Used to seed
a machine that runs the agent directly, or another host-side tool that needs the provisioned config without a VM.
If the target reaches your own home, the command still writes into it but does not delete your agent config files
there.

```console
agents-sandbox config provision --target /home/dev
agents-sandbox config provision opencode2 --target ./staging
```

**Flags:**

| Flag       | Short | Default     | Purpose                                      |
|------------|-------|-------------|----------------------------------------------|
| `--agent`  | —     | `opencode2` | Coding-agent profile to materialize.         |
| `--target` | —     | —           | Host directory to write into (required).     |

The agent is resolved like `config agent` — the `--agent` flag, then the positional `[name]`, then the configured agent,
then `opencode2`. Whether host config is drop-in provisioned follows the same `provision-host-config` setting as a run,
and the project config trust gate applies: an unapproved project config is ignored.

#### config paths

Print the launcher-config layers in precedence order (lowest to highest), the resolved path of each, and the repo slug.

```console
agents-sandbox config paths
```

Each file layer is shown with its path, flagged `(missing)` when the file does not exist; the two environment layers show
their variable-name globs, and `flags` is the CLI-flag layer:

```text
config layers (lowest to highest precedence):
  generic user config  /home/me/.config/agents-sandbox
  per-project user config  /home/me/.config/agents-sandbox/myproject-<hash>  (missing)
  project config  /work/repo/.agents-sandbox  (missing)
  env  AGENTS_SANDBOX_*
  flags
repo slug:  myproject-<hash>
```

The layer lines are stdout; a guidance line naming the committed project config (`.agents-sandbox/config.yaml`) and the
generic user config is stderr and survives `--quiet`. The command takes no flags (the global `--quiet` suppresses the
layer block). The per-slug user config dir is keyed by the **repo** slug, so every clone of one remote shares it; that is
the slug reported here (see [Per-slug configuration]({% link configuration/launcher.md %}#per-slug-configuration)).

#### config home

List the resolved home-file mappings from the config `home:` key (VM target path ← host source path).

```console
agents-sandbox config home
```

#### config learn

Review a saved learning session for this checkout, such as one you left with **Later** at the learn exit question. See
[what a run before the review changes]({% link learn-your-setup.md %}#run-the-agent-before-you-review).

```console
agents-sandbox config learn
agents-sandbox config learn --agent claude-code
```

Use `--agent` to review only that agent's session. Without the flag, the command opens the only pending session. If
several agents have pending sessions, it lists them and asks you to choose with `--agent`. A pending session for another
agent is reviewed even when a default agent is configured, so pass `--agent` to pin one. If there is no session, the
command names the selected or configured agent (`opencode2` by default). A session whose launcher still runs is left to
that launcher. Without a terminal the command saves nothing; for a reviewable session it tells you the interactive
command that reviews it instead. If the review's home volume is unresolved or missing, the command keeps the session and
tells you how to resolve the home in a normal run before retrying. The pending session suppresses first-run setup while the
normal run resolves the home. A review is available again when its home is restored as the project's current home.
The review ends the session, even if you
accept nothing. A finding whose write failed keeps the session, so you can retry the review. If the session's saved network observation
is gone, the review covers the agent's home only.

This command is experimental and needs no setting. See [Letting agents-sandbox learn your setup]({% link learn-your-setup.md %}).

#### config harden

Audit your effective configuration and tighten the risky parts, without starting a sandbox.

```console
agents-sandbox config harden
agents-sandbox config harden --dry-run
```

It reads the configuration your next run would use — the merged launcher config and each scope's `env.secret.yaml` —
and reports what it would change, then asks about each change in turn. It is re-runnable, and it remembers a change you
decline so it does not ask again until that finding's evidence changes.

**Flags:**

| Flag        | Short | Default | Purpose                                        |
|-------------|-------|---------|------------------------------------------------|
| `--dry-run` | `-n`  | `false` | Show what would change without writing.        |

It writes nothing non-interactively or under `--dry-run`, and the global `--yes` does not answer its prompts.

It audits:

- a static secret committed in the project config → move it to the per-slug user config (a project removal plus a
  per-slug addition), keeping the entry's `placeholder`. The per-slug config is shared by every clone of the remote,
  so after the move an agent config in any clone that references the secret receives it. Removing it from the file does
  not remove it from git history — rotate the credential.
- a secret that allows any host (`allow_any_host_dangerous`) → drop the field, keeping its declared hosts and its
  `placeholder` (a generic-user-scope secret, a secret with no hosts, or a secret with an empty `value` is reported
  instead).
- a network profile that is not the terminal `none` → narrow it to `none`, keeping your current `egress-allow` list. A
  broad profile with an empty allow list is reported, not changed, because narrowing it would deny all egress; the same
  holds when its only allow entries are wildcards the next item would drop.
- a wildcard `egress-allow` entry (`*`, `0.0.0.0/0`, `::/0`) → drop that entry, keeping the rest. A list whose every
  entry is a wildcard is reported, not changed, because dropping them would deny all egress.
- an [`agents.<agent>.network`]({% link configuration/networking.md %}#per-agent-network-settings) section that sets a
  profile other than `none` or a wildcard `egress-allow` entry → reported for you to narrow; the profile and wildcard
  items change only the shared `network` keys.
- an `env.secret.yaml` whose file mode is too broad → tighten it to `0600`.
- `provision-host-config: true` → turn host-config provisioning off. Run `agents-sandbox run --learn` first to derive
  your managed config from a real session (that surface is experimental).
- a static secret left inline in a managed agent config → move the value to the per-slug `env.secret.yaml` and tell
  you to replace the literal with a reference to the env var, `${VAR}`. When a declaration in place would shadow the
  move, the inline secret is reported instead of moved and the key stays in the config in plain text: the per-slug
  secret file already declares the env var (harden never overwrites the value and host scope you set there); the
  project `env.secret.yaml` or legacy `env.secret` declares it, naming the project file (the project entry wins the
  merge for this checkout, or your per-slug entry would silence the project's in every other clone of the remote);
  the project secret file exists but cannot be checked, naming the file (it may declare the name, so no move is
  proposed until it can be checked); the config is the user-wide agent config your hubs share, naming the hand move
  into `~/.config/agents-sandbox/env.secret.yaml` (a per-repository secret plus a reference in the shared config
  leaves other repositories without the key); or the config is a per-slug agent config reached through a symlink —
  the file, a directory between the scope dir and the file, or the scope dir itself, whatever the target — whose
  secret may belong to another scope and is left for a hand move too (a hard link keeps its path and is moved). A
  move the per-slug secret file already matches still prints the reference step, because the literal in
  the agent config stays until you replace it by hand (harden edits no config). The agent-config edit lands in a
  later release.

A change to a setting your project owns is written to the project config, which goes through the
[project-config trust gate]({% link configuration/launcher.md %}#approving-project-config-changes); everything else is
written to the per-slug user config.

---

### completion

Generate the autocompletion script for the specified shell.

```console
agents-sandbox completion bash         # bash completions (fish, powershell, zsh work the same)
agents-sandbox completion fish
agents-sandbox completion powershell
agents-sandbox completion zsh
```

Completion also completes argument and flag values: agent profiles, sandbox, volume, and
image names, project targets, enumerated flag values, and path values. Completion works
from any directory and does not run the project preflight.

---

### image

Manage runner images.

```console
agents-sandbox image
agents-sandbox img
```

**Aliases:** `img`

#### image list

List cached runner Docker images with reference, digest, size, and creation time. Only
references whose parsed slug embeds the launcher's 14-character hash are listed, so a
manually loaded single-segment image in the private runtime home is omitted. The
reference ends in the short content hash the image is keyed under in microsandbox; the
digest column shows the short form (`sha256:` followed by 12 hex chars) as microsandbox
reports it.

```console
agents-sandbox image list
agents-sandbox image ls
agents-sandbox image list --quiet            # references only
agents-sandbox image list --format json      # machine-readable output
```

**Aliases:** `image ls`

The default output is the human table. Pass `-q`/`--quiet` to print references
only (one per line), or `--format json` for structured output (a top-level array
on stdout). The two are mutually exclusive.

#### image inspect

Show the full detail of a cached runner image: its reference, manifest digest,
architecture, OS, size, creation time, the parsed OCI config (env, cmd,
entrypoint, working dir, user, labels, stop signal), and every layer (diff ID,
blob digest, media type, compressed and erofs sizes).

```console
agents-sandbox image inspect myproj-1mjusbm3wikhb0:opencode2-latest
agents-sandbox image inspect <ref> --format json   # structured output
agents-sandbox image inspect <ref> --quiet         # reference only
```

- **Args:** `ref` — the image reference
- **Flags:**
  - `--format json` — structured output on stdout
  - `-q`/`--quiet` — print the reference only

#### image remove

Remove one or more cached runner images by reference. Only runner images are
accepted — the content-addressed microsandbox reference (`<slug>:<agent>.<contentid>`), the
prefix-free name reference (`<slug>:<agent>-latest`), or a
reference created by an earlier version (`agents-sandbox/runner-<slug>:<agent>-latest`);
the parsed slug must embed the launcher's 14-character hash, so any other reference — a
registry image, or a manually loaded single-segment image without that hash — is refused,
and `--force` does not override that ownership
boundary. Refuses when a runner
image is still in use — recorded by a project's state file or held by a live
project/task sandbox — naming the referencing projects, so an in-use image is
never silently deleted; pass `--force` to remove it anyway. Prompts for
confirmation unless the global `--yes` is set; non-interactively, `--yes` is
required.

```console
agents-sandbox image remove myproj-1mjusbm3wikhb0:opencode2-latest
agents-sandbox image remove <ref>... --force   # remove even when still in use
```

- **Args:** one or more `ref`
- **Flags:**
  - `-f`/`--force` — remove even when a project or sandbox still references the image
  - `--yes` (global) — skip the confirmation prompt

**Aliases:** `image rm`

#### image build

Build or rebuild the runner image. Equivalent to the top-level `build` command.

```console
agents-sandbox image build
```

---

### sandbox

Parent command that groups sandbox-related subcommands. Most (`run`, `shell`, `stop`, `kill`, `list`, `copy`) are also available at the top level; `sandbox inspect`, `sandbox remove`, and `sandbox compact` live only under this group.

```console
agents-sandbox sandbox run
agents-sandbox sandbox list
agents-sandbox sandbox shell
agents-sandbox sandbox stop
agents-sandbox sandbox kill
agents-sandbox sandbox inspect myproj-aBc1234D-opencode2
```

**Aliases:** `sb`

#### sandbox inspect

Show the full detail of a sandbox VM: its name, stable ID, status, image,
backend kind, creation and update times, labels, mounts (guest path, kind, and
source), and resources (memory and CPUs).

```console
agents-sandbox sandbox inspect myproj-aBc1234D-opencode2
agents-sandbox sandbox inspect <name> --format json   # structured output
agents-sandbox sandbox inspect <name> --quiet         # name only
```

- **Args:** `name` — the sandbox name
- **Flags:**
  - `--format json` — structured output on stdout
  - `-q`/`--quiet` — print the name only

#### sandbox remove

Remove a project sandbox VM by name, or a task sandbox with `--force`. The guard
classifies the name: a project VM's — the prefix-free `<slug>-<agent>` shape or a
legacy `agents-sandbox-vm-*` name — is accepted, a task worker's (a legacy
`agents-sandbox-task-*` name or the `<slug>-<agent>-<counter>` shape) only with
`--force`, which reclaims a prefill, copy, or edit left behind by a killed run,
and a name in neither shape is refused even with `--force`. That is a name-shape
classification, not artifact ownership. A project VM's removal happens under the
project's sandbox lock: while the sandbox is being created or started elsewhere
it fails with an in-use hint (`--force` waits for the lock), and a sandbox that
starts while the confirmation prompt is open is refused unless `--force`. If the
sandbox was replaced by a different sandbox under the same name while the prompt
was open, the removal fails closed and leaves it in place. A task sandbox takes
no lock — it holds no project state to serialize. Refuses a running sandbox
unless `--force` is set, which stops it first (a project sandbox that does not shut down within 30 seconds is left in
place). The project's persisted state is
left intact, so the next run recreates the sandbox against the same recorded
home volume. Prompts for confirmation unless the global `--yes` is set;
non-interactively, `--yes` is required.

With `--purge`, remove the whole project instead of one sandbox — the same
engine as [`prune --purge`](#prune---purge), including its per-sandbox lock
behaviour. The
optional `<name>` is a project slug or a
`<slug>-<agent>` key, defaulting to the current checkout; the project's state,
home volumes, runner images, and sandboxes are removed. A running sandbox fails
fast unless `--force` stops it first.

```console
agents-sandbox sandbox remove myproj-aBc1234D-opencode2
agents-sandbox sandbox remove <name> --force                 # stop a running VM first
agents-sandbox sandbox remove <task-name> --force            # reclaim a leftover task sandbox
agents-sandbox sandbox remove --purge                        # purge the current checkout
agents-sandbox sandbox remove --purge myproj-1mjusbm3wikhb0  # purge a whole project
```

- **Args:** `name` (optional with `--purge`) — the sandbox name, or the project target
- **Flags:**
  - `-f`/`--force` — remove a running VM (stopping it first) and required to remove a task sandbox; with
    `--purge`, stop and purge a running sandbox
  - `--purge` — remove the project's state, home volumes, runner images, and sandboxes
  - `--yes` (global) — skip the confirmation prompt

**Aliases:** `sandbox rm`

#### sandbox compact

Merge the oldest sealed copy-on-write layers of each project VM's disks into
one, so long-lived VMs don't build up ever longer layer chains. Without a name
it compacts every project VM; task workers are skipped. Compaction covers the
root disk and the VM's own data disks. Named volumes, such as the home volume,
are never compacted. A running VM is paused briefly while its layers are merged. Compaction
never runs automatically; prune doesn't trigger it. Only the local microsandbox backend
supports it; other VMs are skipped.

The summary reports the layer count before and after, and the bytes
materialized. That is the data the merge rewrote, not the disk space freed.
`--verbose` adds one line per VM and per disk.

```console
agents-sandbox sandbox compact --dry-run             # preview every project VM
agents-sandbox sandbox compact                       # compact every project VM
agents-sandbox sandbox compact <name> --root-only    # root disk of one VM only
agents-sandbox sandbox compact --layers 4            # merge only the oldest 4 layers
```

- **Args:** `name` (optional) — the sandbox name; compacts only that VM
- **Flags:**
  - `-n`/`--dry-run` — report what would be compacted without changing disks
  - `--disk <path>` — compact only the disk mounted at this guest path (`/` is the root disk)
  - `--root-only` — compact only the root disk; can't be combined with `--disk`
  - `--layers <n>` — merge only the oldest `n` sealed layers (at least 2; default: all)
  - `--format json` — structured output on stdout

#### sandbox copy

Copy a single file between the host and the current checkout's project sandbox, in
either direction. Exactly one of the two operands is a host path and the other is a
guest path written as `vm:<absolute-path-inside-the-sandbox>`; both written as `vm:`, or
neither, is an error. The sandbox is the current checkout's project VM and must be
running — `copy` never starts a stopped one, and the error names `run` or `shell` as the
way to start it. The checkout is resolved like `stop` and `kill`; the transfer itself is
non-destructive, so there is no confirmation prompt and no reference guard. When the guest
destination's parent directory does not exist, it is created first. A host→VM copy whose
guest destination is the same host file through the managed `/workspace` bind or a
configured read-write mount is refused rather than truncating its own source.

**Aliases:** `sandbox cp`

```console
agents-sandbox sandbox cp ./patch.diff vm:/workspace/patches/patch.diff   # host → sandbox
agents-sandbox sandbox cp vm:/workspace/out.log ./out.log         # sandbox → host
agents-sandbox sandbox cp ./patch.diff vm:/workspace/patches/patch.diff --format json
```

- **Args:** `src`, `dst` — one a host path, the other a `vm:<guest-path>`
- **Flags:**
  - `-q`/`--quiet` — suppress the transfer line
  - `--format json` — report the copied item (vm, direction, source, destination) on stdout

---

### tree

Print the full command tree, showing every subcommand, alias, and flag.

```console
agents-sandbox tree
```

---

### doctor

Check the host prerequisites — Docker, the platform's VM support (KVM on Linux, Apple Silicon on macOS), and a data
directory [short enough for the sandbox sockets]({% link troubleshooting.md %}#sandbox-runtime-socket-path-is-too-long) — and
ensure the private microsandbox runtime is provisioned, then exit. Run automatically before `run` and `shell`; a
failing check prints the command that fixes it and links to the matching troubleshooting section.

```console
agents-sandbox doctor
```

---

### version

Print version.

```console
agents-sandbox version
```

---

### upgrade

Check for and install the latest release, independent of the `upgrade.mode`/`upgrade.interval` settings that govern the
automatic check on `run`/`shell`. Replaces the running executable with the release binary for your platform; the new
version takes effect on the next invocation. For a Homebrew-managed install the command instead prints
`brew update && brew upgrade agents-sandbox`, so Homebrew's version bookkeeping stays accurate (see
[Self-upgrade]({% link configuration/self-upgrade.md %})).

```console
agents-sandbox upgrade
agents-sandbox upgrade --channel canary     # one-shot override: upgrade from the canary line
agents-sandbox upgrade --channel stable     # leave the canary line for the newest stable release
```

`--channel` accepts `stable` or `canary` and applies to that invocation only, leaving the configured `upgrade.channel`
unchanged. `--channel stable` on a canary install switches to the newest stable release even when that release is
older; without the flag, `upgrade` never downgrades.

---

### volume

The volume group provides manual home volume management.

**Aliases:** `vol`

#### `agents-sandbox volume list`

List all managed home volumes.

```console
agents-sandbox volume list
agents-sandbox volume list --quiet           # names only
agents-sandbox volume list --format json     # machine-readable output
```

Columns: `NAME`, `KIND`, `SIZE`, `CREATED` (`YYYY-MM-DD HH:MM:SS`). `SIZE` shows capacity for disk volumes and quota for directory volumes, or `-` when unavailable.

The default output is the human table. Pass `-q`/`--quiet` to print names only
(one per line), or `--format json` for structured output (a top-level array on
stdout). The two are mutually exclusive.

**Aliases:** `volume ls`

#### `agents-sandbox volume inspect <name>`

Show the full detail of a home volume: its name, kind, host path, quota, used
bytes, capacity, disk format, disk fstype, labels, and creation time.

```console
agents-sandbox volume inspect myproj-aBc1234D-opencode2-20260812T123456
agents-sandbox volume inspect <name> --format json   # structured output
agents-sandbox volume inspect <name> --quiet         # name only
```

- **Args:** `name` — the volume name
- **Flags:**
  - `--format json` — structured output on stdout
  - `-q`/`--quiet` — print the name only

#### `agents-sandbox volume migrate [volume-name]`

Create a new home volume and copy files from the old volume on top of it.

- **Args:**
  - `[volume-name]` — optional; defaults to volume in state file
- **Flags:**
  - `--rm` — remove old volume after successful migration
  - `--dry-run` — show what would be done
  - `--agent` — coding-agent profile to provision; without it, the configured `agent` (or `AGENTS_SANDBOX_AGENT`), else `opencode2`

#### `agents-sandbox volume reset [volume-name]`

Create a new home volume from the image contents only (fresh, no copy).

- **Args:**
  - `[volume-name]` — optional; defaults to volume in state file
- **Flags:**
  - `--rm` — remove old volume after reset
  - `--dry-run` — show what would be done
  - `--agent` — coding-agent profile to provision; without it, the configured `agent` (or `AGENTS_SANDBOX_AGENT`), else `opencode2`

A non-dry-run `volume migrate` or `volume reset` holds the project's exclusive VM lifecycle lock from before its
active-VM check through the commit, so a launch cannot merge into or create the project VM meanwhile; `--dry-run` takes
no lock.

#### `agents-sandbox volume edit [volume-name]`

Create a new volume alongside the previously recorded one, for manual data transfer. The session mounts the selected
source volume at `/src` (the `[volume-name]` argument, or the recorded volume when it is omitted) and the new volume at
`/dst`, so the operator moves files between them.

The new volume **commits** — it becomes the project's recorded home volume — after the interactive session exits with
status 0 and the operator confirms the transfer at a prompt. The exit status alone cannot prove the shell reached a
prompt: a login profile can exit 0 during startup. The confirmation defaults to no, and `--yes` answers it. With
`--rm`, the confirmation also covers removing the selected source volume (the one mounted at `/src`), so check the
transfer before confirming. When `[volume-name]` differs from the recorded volume, `--rm` removes that argument's
volume, not the recorded one: `volume edit A` while `B` is recorded mounts `A` at `/src` and `--rm` removes `A`,
leaving `B` in place.

The subcommand needs an operator terminal to run the session. Without one a non-dry-run edit refuses before creating
anything, because no interactive session could run. `--dry-run` needs no terminal: it prints the preview of the
replacement volume it would create and exits, writing no state (a stale retained record is cleared only by the real
edit).

`volume edit` holds the project's exclusive VM lifecycle lock and a per-volume write lock on the selected source for
the whole operation, including the interactive session, rechecking that no project VM is active before waiting for the
volume lock; a keep merge or edit from a concurrent launch waits for the edit to finish instead of racing files saved
in `/src`, and a project VM recreated or started while the edit waited is refused. `--dry-run` takes no lock.

The new volume is **aborted** — left unrecorded and removed — when the edit fails before the session can start: the new
volume's prefill fails, or the pre-session login-shell check fails (a timeout, a dropped guest request, a transport
failure, or a result-less answer). That check runs in a separate sandbox with neither volume mounted, so its login
profile cannot have read or written the source or the replacement; the previously recorded volume is untouched. A
resolved shell path beneath `/src` or `/dst`, or one containing a `..` element, is not used for the session, because
those mount points are replaced by volumes and a `..` can traverse a volume-provided symlink: the edit falls back to
`/bin/sh` rather than run a volume-provided executable. Beyond that, the comparison is lexical; an image symlink that
resolves into a mount is not detected, so a custom base must not configure one.

The new volume is **kept and recorded as retained** when the session ends without verifying a transfer: the attach drops after
the session started, the login shell exits non-zero (it may have died during startup, before the operator ever saw a
prompt), the operator declines the confirmation after a clean exit, or the final state write is refused because
another process changed the recorded home volume while the session was open. The login profile or the operator may
already have moved files from `/src` into it, so the edit reports the kept volume's name; the currently recorded
volume (which may be a third volume another process recorded in the meantime, not necessarily the one named on the
command line) stays recorded. `--rm` is not applied in this case.
The retained records live in the project state as the `retained_home_volumes` list; each never makes its volume the
project's recorded home (and the recorded home is never retained), and a second or overlapping failed edit appends its
own kept volume without dropping an earlier record. `volume prune` never reclaims a retained replacement, however old
it is, and a state keeps every recorded volume safe through a rebuild or recovery. The error names how to release it:
recover its files and run `agents-sandbox volume remove <name>` (that removal is allowed without `--force` when the
retention is the only owner and clears only that record; when the guard refuses a still-owned copy of the name you can
add `--force`), or re-run `agents-sandbox volume edit` to reuse the retained replacement — the most recently kept one
that still exists, with stale records naming gone volumes cleared on the real edit with a warning. A reused retained
replacement is never prefilled or chowned over, so the files already in it stay byte for byte unchanged, and the edit
tells you so; its next successful commit records it as the home and clears only that record. It keeps the home
manifest of the image it was originally built from, so the next launch still applies the image change even when the
newer image's digest already matches the recorded one. If the image changes again after the edit, the launcher applies
the configured image-change policy: a `reset` or `migrate` action replaces the volume instead of merging it, so the
pending sync's merge applies only when the next action is `keep`. The pending sync clears once that launch merges the
new image's files, finds the manifests already equal, or records an image with no manifest to merge. A successful
`volume reset` or `volume migrate` also clears the pending sync by recording a new home volume. When that seed
baseline is unknown,
the recorded manifest is left empty instead of marking the newer image's files as already synced. A retained volume is
never reused when it is the edit's source or the recorded home: that edit creates a fresh replacement. Only
`volume edit` reuses a retained replacement; `volume migrate` and `volume reset` always create a fresh replacement and
leave the retained records protecting their volumes. `--rm` removes the selected source (releasing its retained record)
and never removes the volume the operation just committed; the previously recorded volume is never removed by these
paths. A replacement name another volume already takes fails the edit (as it fails `migrate`/`reset`) with an error
naming `agents-sandbox volume remove <name>` as the way to discard it, so a retry can deliberately replace a kept
volume.

The new volume is **recorded and kept, with the raw state-write error**, when the final state write installed the
replacement in state but then failed to make the rename durable (for example a directory flush error). The replacement
is the project's recorded home volume and the previously recorded volume is no longer recorded; the launcher does not
remove the replacement, but it also does not report it as an unrecorded recovery volume.

A login profile that exits nonzero for the pre-session check (`<shell> -l -c true`, which some profiles refuse
outside an interactive shell) does not abort the edit: the interactive session starts anyway, and its outcome decides
how the new volume is handled.

- **Args:**
  - `[volume-name]` — optional; defaults to volume in state file
- **Flags:**
  - `--rm` — remove the selected source volume after a confirmed clean exit
  - `--dry-run` — show what would be done
  - `--agent` — coding-agent profile to provision; without it, the configured `agent` (or `AGENTS_SANDBOX_AGENT`), else `opencode2`

#### `agents-sandbox volume remove <name>...`

Remove one or more home volumes by name. Refuses when a volume is still owned by
a project state file, an adoption claim, or a malformed/checkout-less claim
(naming the owners), so a project's recorded home is never silently orphaned;
pass `--force` to remove it anyway. A volume whose only owners are a state's
retained-replacement records — the keep flags a failed `volume edit` recorded —
is not refused, and its removal clears only the records naming that volume. Prompts for confirmation unless the global
`--yes` is set; non-interactively, `--yes` is required. The next run of an
affected project then starts a fresh home.

```console
agents-sandbox volume remove myproj-aBc1234D-opencode2-20260812T123456
```

- **Args:** one or more `volume-name`
- **Flags:**
  - `-f`/`--force` — remove even when a project state or adoption claim (including malformed) still owns the volume
  - `--yes` (global) — skip the confirmation prompt

**Aliases:** `volume rm`
