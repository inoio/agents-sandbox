---
title: Runner Image
description: "The Docker image agents-sandbox builds for each sandbox, and how to extend it with your project's tooling."
layout: default
parent: Guides
nav_order: 20
---

# Runner Image

agents-sandbox builds a Docker image for each sandbox. The image contains the selected coding agent, Node.js, and common
CLI tools.
Projects can extend the image with their own tooling.

The image is built to rebuild fast and stay lean. Its tools — the base CLI tools, Node, the selected agent, the static
guest helper, and, when enabled, the Docker engine, its buildx plugin, and the optional Compose plugin — live in
separate build stages whose layers are reused unchanged, so editing your project's Dockerfile body does not re-run the
tool installs, and the same tool layers are shared across every project on the machine. Node
is present only for the agent that needs it, and the image build's downloads need no `curl` or `tar` from your base — they
run on the tool base. The tool stages also trust the CA a TLS-intercepting environment publishes (the sandbox's
interception CA, or the host CA bundle a sandbox ships) plus any files listed in `build-ca-certificates`, so the agent
and Node downloads succeed without adding the CA to your project Dockerfile, as do the Docker, buildx, Compose, and
guest-helper Go downloads; that trust and its CA-only environment
never reach the final image. The bundle is one of the synthetic build context's files, so a project body that broadly
copies the context (`COPY . …`) copies the public certificate too, without installing or trusting it. A project
Dockerfile body that fetches over HTTPS still needs the CA — see
[Trust the CA in Docker]({% link recipes/docker-ca-trust.md %}).

## Building and managing images

Build the image:

```console
agents-sandbox build        # builds if the image is missing or its inputs changed
agents-sandbox build -r     # force rebuild, pulling the latest base image
```

Which builder the engine provides decides which Dockerfile features a project can use; see
[BuildKit vs the classic builder]({% link troubleshooting.md %}#buildkit-vs-the-classic-builder).

Preview the exact Dockerfile that would be built (without invoking docker):

```console
agents-sandbox build dockerfile                        # default agent, no docker
agents-sandbox build dockerfile --docker               # with the Docker engine block
agents-sandbox build dockerfile --agent-version 1.2.3  # pin the agent version in the preview
```

List cached images:

```console
agents-sandbox image list
```

The image name includes the checkout slug and Docker image hash, so changes to the Dockerfile automatically trigger a
rebuild. When the resulting image digest differs from the image the existing project VM was booted from, the VM is
recreated on the next run so it uses the new image (the home volume is preserved). A rebuild may instead be
deferred into the background and adopted when a later start recreates the VM; see
[Deferring a rebuild](#deferring-a-rebuild).

Runner images are tagged **per agent**. The `-latest` tag is namespaced by the agent, so each agent's image can be
identified and updated independently. The Docker tag keeps the `agents-sandbox/runner-` prefix so it stays
distinguishable in the system Docker daemon, while the microsandbox image reference is prefix-free and keyed by the
image content:

```text
Docker tag:               agents-sandbox/runner-<slug>:<agent>-latest
microsandbox name ref:    <slug>:<agent>-latest
microsandbox content ref: <slug>:<agent>.<contentid>
```

The content reference is what keeps a project's variants apart. Its `<contentid>` is the first 16 characters of the
image's content ID, so each distinct image content is imported into microsandbox once, under its own reference. A
project's variants — with and without the Docker engine, a different agent version, an edited project Dockerfile —
therefore coexist in the cache, and switching between them reimports nothing after the first load. The
`<slug>:<agent>-latest` name reference is the older prefix-free form (a 0.6.0 cache); it is still read, never produced.

For example, with a checkout slug of `my-project`, the opencode2 image is tagged
`agents-sandbox/runner-my-project:opencode2-latest` and referenced in microsandbox as
`my-project:opencode2.9f2c1a7b4d6e0f31`; the pi image is tagged `agents-sandbox/runner-my-project:pi-latest` and
referenced as `my-project:pi.4b8d0e6f2a1c3b57`.

An image loaded by an earlier version sits under the old prefixed microsandbox reference
(`agents-sandbox/runner-<slug>:<agent>-latest`). agents-sandbox reuses that reference whenever it still holds the
current content, so an upgrade never reimports an unchanged image; changed content is imported under a new content
reference, silently migrating the project.

### Skip-build when unchanged

The Docker build is skipped when the baked `org.agents-sandbox.dockerfile-id` label matches the current content. This
label is a hash of the rendered Dockerfile, the build-context files it installs (the `/etc/profile.d` `PATH` merge
script, the CA-trust helper and its license, and the embedded `guestcmd` guest helper sources), and
the agent version, so an image already built from the exact same inputs is reused instead of being rebuilt.

Each tool stage pins its version as an `ARG` default in the rendered Dockerfile (`NODE_VERSION`, the agent's
`<AGENT>_VERSION`, `DOCKER_VERSION`, `BUILDX_VERSION`, `COMPOSE_VERSION`, `GUEST_HELPER_GO_VERSION`). The version is
therefore part of the build
content, so bumping it changes the build identity and invalidates that stage's install layer — the agent layer re-runs
on an agent upgrade while the node and Docker layers stay cached, and a Docker version bump, a buildx bump, a Compose
toggle, and a guest-helper Go version bump each invalidate only their own stage — regardless of how the builder tracks
version build arguments.

With `--log-level verbose`, the launcher reports why a build happens on every rebuild path. Before building, each image
also records its individual inputs as `org.agents-sandbox.identity.*` labels (project Dockerfile hash, agent version,
Docker, and Docker Compose), so the verbose line names the changed input — for example `rebuilding runner image
…: project Dockerfile changed; agent version changed` — or `forced by --rebuild` / `runner image not present locally`.
A reuse logs `reusing runner image …: content identity unchanged`; an image without these identity labels (built by an
older version) is reported as a generic content change.

The `dev` user is created with your host user's UID and GID, so files it writes to `/workspace` stay owned by you. The
image records them in the `org.agents-sandbox.identity.user` label, and a run as a user with a different UID or GID
rebuilds the image (`host user uid/gid changed`). Images built by an older agents-sandbox version are rebuilt once
after the upgrade, since the rendered Dockerfile changed.

The base image is referenced by tag, so it can move. The image records the base it was built from in the
`org.agents-sandbox.base` label (`<ref>@<image ID>`), and every run compares it with the base cached in your local
Docker: when they differ, for example after `docker pull debian:trixie-slim`, the image is rebuilt
(`base image updated`). This check is local and never contacts a registry. To pick up a newer published base, run
`agents-sandbox build -r` (or `--rebuild`), which pulls the base before building. If that pull fails, for example
offline, the build warns and uses the cached base.

### Reuse a stale image

Use `--no-rebuild` on `run` or `shell` when a rebuild would be slow or you are offline and the existing image is good
enough. The launcher then uses the project's existing runner image even when an input changed, and prints the changes it
skipped — for example `reusing runner image … despite changes (--no-rebuild): project Dockerfile changed`. It also skips
the agent upgrade check, because accepting an upgrade would rebuild the image. A project without a runner image still
gets one built. A pre-helper image is not reused: `--no-rebuild` rejects it with rebuild guidance before setup starts.
`--no-rebuild` can't be combined with `--rebuild` or `--agent-version`, since both only take effect
through a rebuild. The next run without the flag rebuilds as usual.

### Deferring a rebuild

When a runner image needs a rebuild — because its inputs changed or a newer agent release is available — and a current
image still exists, `run`/`shell` can keep using the current image without waiting for the Docker build. When it
prompts, the launcher shows one rebuild dialog for all causes: the stale-image reasons plus an available agent upgrade
(`agent X → Y available`).

A background rebuild is eligible when a current image exists, the launcher can register background work and store the
image, and no background job already holds the project-and-agent job lock; it is not offered with `--rebuild`, a
changed explicit `--agent-version` pin, or `--dry-run-vm`. The project VM does not need to be running: a stopped VM or
no VM starts or is recreated on the current image with this run's desired configuration (including an accepted memory
or disk raise, config, or mount change), and the rebuilt image is adopted when a later start recreates the VM (another
attached client can keep the existing VM and defer that recreate). If a background job is already running for the key,
the background choice is omitted so you are never promised a second build.

A current image that lacks the guest helper capability this release requires (filesystem verbs, Unix-socket HTTP
probes, and JSON-array counting) cannot be kept: fresh-home prefill or rootless Docker setup would fail before a
background task starts. Such an image always rebuilds now (unless `--no-rebuild` rejects its
reuse with rebuild guidance); background is ineligible and skip is not offered, including in the upgrade dialog. A
retained pre-helper VM that cannot be recreated yet stops before provisioning writes with recreation guidance. A retained
VM whose helper predates Unix-socket HTTP probes stops Docker setup with recreation guidance instead of stopping its
working engine.

The `image.rebuild` setting controls stale-image causes:

- `now` — rebuild before connecting, as before.
- `background` — keep/start the VM on the current image and start the rebuild in the background. The background task
  starts as soon as the session's VM is ready, before the agent attaches, so the Docker build and the microsandbox
  load can run during the session and may finish before it ends. While the running VM keeps using its current
  content-addressed image, a completed build moves the stable Docker tag to the rebuilt image. If the task is still
  running when the session ends, the launcher prints a notice and waits; Ctrl-C cancels the remaining work. Cancelling
  during the build leaves the old Docker tag unchanged; if the Docker build already completed, cancelling a later load
  keeps the completed build and its moved tag, and a later start can load it. The rebuilt image is adopted when a later
  start recreates the VM; another attached client can keep the existing VM and defer that recreate.
- `ask` — show one dialog naming every cause, offering rebuild now, rebuild in background when eligible, or skip this
  rebuild (and, when an agent upgrade is the cause, skip and don't offer that version again). The skip choice applies to
  this run only and is never remembered; after a `now` or `background` choice the launcher may remember the answer as
  `image.rebuild` in your user config.

An available agent upgrade normally prompts interactively regardless of `image.rebuild`; non-interactively the
launcher prints a notice advising `agents-sandbox build` and keeps the current version (it never silently upgrades).
The one exception is a pending-image marker that already targets the available version: a `built` or `loaded` marker
suppresses the upgrade offer when it still describes the image currently published at the stable tag (matching its
content or source signature; without a job-lock check), and a `building` marker suppresses it while its background job
still holds the project-and-agent job lock; a dead `building` marker does not suppress it. This suppression applies to
interactive and non-interactive real runs; a suppressed non-interactive run prints no `agents-sandbox build` notice and
logs only at verbose level. `--dry-run-vm` skips marker reconciliation and still logs the availability notice. A rebuild-now or background choice with an upgrade cause builds the newer release; skip keeps the
current image and version. Choosing "don't offer this version again" is the only thing that records the release in
`offered_versions`. A failed or cancelled rebuild writes no mark: when it fails or is cancelled before Docker build
success the old tag remains, so a later start offers the upgrade again; once Docker succeeds and moves the tag, a later
inspection/load failure or cancellation keeps the completed build, whose moved image label lets a later start adopt it
without offering that release again.

The default is `now` only when no configuration layer supplies `image.rebuild`: an unset `image.rebuild` and an empty
`AGENTS_SANDBOX_IMAGE_REBUILD` environment variable both fall through to any configured value (or to `now` if none is
configured), while an empty `image.rebuild` value in a config file is rejected as invalid. `ask` is an
explicit setting: it shows the dialog on an eligible interactive run and, for stale-only causes, falls back to `now`
non-interactively or when the path is ineligible; an available agent upgrade still prompts even when background is
ineligible (with the background choice omitted). An explicit `background` defers even non-interactively whenever the path is eligible, and
builds now with a line reporting the final outcome when it is ineligible. A configured `now` or `background` answer
applies without the dialog and prints one line naming `image.rebuild` and the final outcome; a configured `background`
that is ineligible or whose task cannot be registered reports the final `now` outcome instead of claiming
a background rebuild, and that line is omitted when an interactive upgrade prompt drove the decision. `--rebuild`
forces a rebuild now and never offers background or skip; with an available upgrade it offers rebuilding the upgrade or
rebuilding the current version without offering the target again (recording the explicit don't-offer mark). A changed
explicit `--agent-version` pin and `--dry-run-vm` build stale causes now instead of deferring (an upgrade cause under
`--dry-run-vm` is logged and keeps the current version); `--no-rebuild` keeps the reuse-with-warning behavior
described under [Reuse a stale image](#reuse-a-stale-image). `--dry-run` stays read-only. A background choice reserves
the project-and-agent background-job lock before the run continues and hands it to the background task, so a job that
took the lock while the dialog was open makes this run fall back to rebuilding now. A background build uses the same
per-project image build lock, and a built-but-not-yet-adopted image, its pending marker, and a cache reference recorded
for reuse survive image pruning until a start recreates the VM on them or the marker expires. A background
job never changes the running VM's home state; a start that recreates the VM applies the new image and the normal
home-volume policy and agent-version update (another attached client can keep the existing VM and defer the recreate).

### Content-verified load

Before skipping a load, `EnsureLoaded` verifies the microsandbox cache content by comparing its config digest against the
Docker image ID. If the cached content no longer matches, the image is reloaded so the VM always boots from the correct
image. A cached image that records no digest is treated as unknown content and reloaded rather than matched by the
`dockerfile-id` label, which is a source signature that can match while the bytes differ; the reload happens once,
because a load records a digest. At verbose level the load states whether the image was absent from the cache or its
cached content was stale.

The load tries three candidate references and reuses the first that already holds the current content: the new content
reference, the prefix-free name reference (`<slug>:<agent>-latest`, a 0.6.0 cache), and the legacy prefixed reference
(`agents-sandbox/runner-<slug>:<agent>-latest`, a pre-0.6 cache). When none matches, the Docker image is loaded under
its content reference. Every following VM creation, label read and log line uses the resolved reference.

### Pruning images

Images can be pruned via the `prune` command or, more targeted, the `image prune` subcommand:

```console
agents-sandbox image prune --dry-run   # see what's stale
agents-sandbox image prune             # actually remove them (prompts; or pass --yes)
```

See [Pruning]({% link sandboxes.md %}#pruning) for the confirmation prompt, `--yes`, and `--dry-run` behavior.

The launcher keeps the image a kept VM holds (for `image prune`, every project VM, including a stale one), the image
the current `run`/`shell` is about to use, and any project's runner-image variants that were used within the prune age.
It removes the rest — aged-out variants, pre-redesign digest refs no sandbox uses, and orphaned surplus images. Batch
`prune` also removes a pruned key's refs; `image prune` retires no key because it removes no VM, so it leaves the ref a
stale VM holds to the `prune` that reclaims that VM. A kept VM whose image reference cannot be read keeps every image
of its project-and-agent key from the launcher's removal: nothing rules an image out as the one it boots from.

After its own removals the launcher runs microsandbox's native image-data prune, which reclaims cached image data no
sandbox or snapshot holds, including the manifests and layers that become unreachable after a runner-image refresh.
That sweep takes no age term or keep list, so it runs only when every runner-image ref the launcher kept is one a
project VM holds, or points at the same image as one that does. A held reference reloaded under the same name after
its VM was created is the exception: the sweep can still remove that reference, while the image the VM pinned stays. A `run`/`shell`'s startup auto-prune passes its own
key and always defers it, keeping the image it is about to load, as does a batch `prune` that leaves a stale VM in
place. A background rebuild is protected by its pending-image marker: a `building` marker retains every image reference
of its key and defers both the native image-data prune and the Docker dangling-image sweep, while a `built` or `loaded`
marker retains its pending content reference and any cache reference recorded for reuse before loading (so an aged-out
unrelated variant can still be removed) and defers the native image-data prune. Retention lasts until a VM is recreated on the target, a newer desired source supersedes it (unless the completed
marker still matches the currently published image), or the marker ages out with the prune age. A marker whose background job still holds its per-key job lock counts as live
even after the prune age, retaining its refs and deferring the sweeps; an expired marker is re-read under the state
locks while the job lock is held, so a fresh replacement marker is preserved. See [Commands]({% link commands.md %})
for details on the prune command.

agents-sandbox also auto-prunes, behind `run` and `shell` and reporting after the session closes, the resources that
are ephemeral, unused or
haven't been in use for more than 30 days by default (`auto-prune-age`). Cached runner images and dangling Docker
images are reclaimed once they are older than the threshold — for a cached runner image, once its agent ref is, since a
ref that names no agent is surplus at any age — so a recently used project keeps its image across restarts. Auto-prune is the safe tier: it never removes a home volume — a project's home state survives pruning and is
deleted only by `volume prune` or `prune --purge`. The Docker-image pass honors the same `--older-than` threshold and is
previewed by `--dry-run`. See [Sandboxes]({% link sandboxes.md %}#pruning) for the pruning model
and [Configuration]({% link configuration/index.md %}) for how to configure auto-pruning.

## Home directory

When rebuilding an image, all state in the VM's home directory (`/home/dev/`) would get lost. Therefore, the home
directory is copied to a volume and mounted to the running VM, so it survives a rebuild.

When an image change actually leads to a rebuild, agents-sandbox keeps that volume by default, or migrates or resets it
as `home-volume.on-image-change` says; see [Home volumes]({% link sandboxes.md %}#volume-lifecycle). `volume
migrate`, `volume reset`, and `volume edit` remain available for manual management. Files a Dockerfile writes into the
home directory are hidden by the volume at runtime; see
[Changes to the image's home directory]({% link sandboxes.md %}#changes-to-the-images-home-directory).

When a rebuilt image changes content, its new content reference does not collide with the previous one, so
agents-sandbox refreshes the microsandbox cache by loading the new Docker image under the new reference. It does not
remove the old cached manifest first, because a stopped project VM can still reference it. Unused image data is
reclaimed later by image pruning.

## One image per checkout

agents-sandbox builds a single runner image per checkout. The rendered Dockerfile is composed of per-tool multistage
stages with fixed parents, merged into the final stage with `COPY` **after** the user body:

- **`agents-sandbox-base`** — the embedded `debian:trixie-slim` tools block for a managed base, or your whole custom base
  (`FROM` image) for a custom base. For a managed base (`FROM .../runner-base...`), the final stage's `FROM` is replaced
  **in place** with the embedded tools block; for a custom base, any earlier build stages in your project Dockerfile are
  preserved before it — so multi-stage project Dockerfiles are supported.
- **`agents-sandbox-toolbase`** — the internal stage the tool stages (node, agent, docker, buildx, compose, guest) build
  on: a pinned `debian:trixie-slim` plus `curl`, `ca-certificates`, and `tar`. It is **not** part of the runner's lineage,
  so the tool-layer downloads need neither `curl` nor `tar` from your base and the tool layers cache across bases. The
  final image still requires `tar` from the base for creating and migrating the home volume (see
  [The base image contract](#the-base-image-contract)).
- **`agents-sandbox-node`** *(agents that need node, or a node marker)* — installs Node.js into `/opt/agents-sandbox`. It is
  emitted when the selected agent requires node (today only `pi`, an npm-installed node bundle) or when the final-stage
  body carries the `# agents-sandbox:node` marker (see [Node and the agent](#node-and-the-agent)); every other agent by
  default installs native binaries or provisions its own runtime, and its image carries no tool-installed node.
- **`agents-sandbox-agent`** *(conditional)* — installs the selected agent into `/opt/agents-sandbox`. It starts from the
  node stage when the agent needs node (npm-installed `pi`), otherwise from the tool base — also when a node marker
  emitted the node stage, whose copy in the final body is what brings the tree to a native agent — and creates
  `/opt/agents-sandbox/bin` itself. npm agents (`pi`) install with `npm install -g --prefix /opt/agents-sandbox
  <pkg>@$VERSION`; the rest copy the binary produced by their upstream installer into `/opt/agents-sandbox/bin`.
- **`agents-sandbox-docker`** *(with Docker)* — installs the Docker static binaries and rootless extras into
  `/opt/agents-sandbox/bin`.
- **`agents-sandbox-buildx`** *(with Docker)* — installs the pinned Docker buildx plugin (`v0.39.1`) at its stable path
  `/opt/agents-sandbox/staged-plugins/docker-buildx`, so plain `docker build` uses BuildKit.
- **`agents-sandbox-compose`** *(only when Compose is enabled)* — installs the pinned Docker Compose plugin (`v5.8.1`)
  at its stable path `/opt/agents-sandbox/staged-plugins/docker-compose`. Compose is opt-in; see
  [Buildx and Compose plugins](#buildx-and-compose-plugins).
- **`agents-sandbox-guest`** — compiles the static `agents-sandbox-guest` helper from embedded Go source on the tool
  base (`-tags=gueststandalone`, module `agents-sandbox-guest`, importing the embedded shared `homemanifest` package), for
  the launcher's in-VM HTTP and SSE calls (opencode2 daemon requests, notifications, host-opener callback replay, and the
  Docker API queries for dockerd readiness and running containers), the post-session disk probe (`disk`, using
  `statfs`), the in-VM link opener (`open`), provisioning path resolution (`resolve`, reading paths
  NUL-delimited on stdin), and its direct-argv filesystem operations (mode and ownership changes,
  directory creation, and symlink replacement for home provisioning, rootless Docker preparation, and home-volume
  copies). It also ships `home-manifest` and `home-merge`, which record the image's `/home/dev` manifest at
  `/etc/agents-sandbox/home-manifest.json` and merge image home changes into an existing home volume per file. The
  runner copies the binary to `/opt/agents-sandbox/libexec/agents-sandbox-guest`, links
  `/usr/local/bin/xdg-open`, `x-www-browser`, and `sensible-browser` to it, and enforces a root-owned, dev-unwritable,
  dev-traversable ancestor chain after your Dockerfile body runs. The launcher probes the Docker engine over its Unix
  socket through the helper's `http` verb, so it does not run the guest `docker` CLI on its own path. The launcher
  invokes the binary by absolute path, and the shim names dispatch to the `open` verb without a shell or guest
  coreutils, so a custom base needs no `curl`, `df`, `chmod`, `chown`, `mkdir`, `ln`, `mv`, `rm`, `od`, `tr`, `wc`,
  `readlink`, or `sleep` for these features. A VM retained from a released pre-helper image falls back to its legacy `curl` path for
  HTTP and SSE calls (with `--unix-socket` for the Docker probes); its filesystem setup requires a rebuilt image, and
  its disk probe is absent, so disk-pressure detection degrades until the image is rebuilt. Only released images are
  supported
  as retained images: an image built from an unreleased snapshot that carried the helper at the old
  `/opt/agents-sandbox/bin/agents-sandbox-guest` path is not supported and must be rebuilt; `--no-rebuild` rejects
  reusing a pre-helper image. The retained-image curl fallback is deprecated and eligible for removal in 0.10.0.
- **`agents-sandbox-runner`** — `FROM agents-sandbox-base`, creates the `dev` user, runs your Dockerfile body **without**
  the tool trees available, then `COPY`s the tool trees in and links the bundled Docker plugins from their stable
  `/opt/agents-sandbox/staged-plugins` paths into Docker's plugin directory only when no working plugin is already
  provided at the system plugin path.

Each tool layer caches independently of the user body, the base, and each other. Editing the user body no longer re-runs
the Node/Docker/agent installs, the same tool layers are reused across projects on one machine, and a base that already
provides a tool is left to that base (the runner's `PATH` prefers base binaries).

Every tool lands under `/opt/agents-sandbox`; its binaries are exposed from `/opt/agents-sandbox/bin`, which the runner
**appends** to `PATH` (append, so a base-provided binary keeps precedence). The agent attach and the interactive shell run
the resolved login shell, and `/etc/profile` on Debian and most distributions **resets** `PATH`, so the appended
`/opt/agents-sandbox/bin` (and any project `ENV PATH` entry) would not survive a login shell. To keep the composed `PATH`
effective there, the image records its composed `PATH` in the `AGENTS_SANDBOX_IMAGE_PATH` environment variable and installs
`/etc/profile.d/agents-sandbox-path.sh`. `/etc/profile` sources `/etc/profile.d/*.sh` after its `PATH` reset, so the script
re-appends any `AGENTS_SANDBOX_IMAGE_PATH` entry that is missing from the reset `PATH` (existing entries keep their
position; nothing is duplicated). `mkdir -p /opt/agents-sandbox/bin` always runs so the `COPY` source exists. The image
always ends with `USER dev` and `WORKDIR /workspace`.

The runner also installs microsandbox's application certificate trust helper as `/usr/local/bin/msb-trust`. It is for
applications whose TLS trust is separate from the guest's system store — a JDK's `cacerts`, Chrome/Chromium's NSS
store — which matters as soon as a secret turns on TLS interception. The helper is Apache-2.0 work, so its license is
installed at `/usr/share/licenses/msb-trust/LICENSE`. See
[Secrets]({% link configuration/secrets.md %}#trusting-the-ca-in-applications) for which applications already work, and
the [Java recipe]({% link recipes/java-ca-trust.md %}) for a worked example.

Some images also carry hooks that report the events behind
[session alerts]({% link configuration/notifications.md %}):

| Agent | File |
|---|---|
| `claude-code` | `/etc/claude-code/managed-settings.d/50-agents-sandbox.json` |
| `codex` | `/etc/codex/config.toml` |
| `grok-build` | `/etc/grok/requirements.toml` |
| `kimi-code` | `/etc/kimi/code/config.d/50-agents-sandbox.toml` |
| `mistral-vibe` | `/etc/mistral-vibe/hooks.d/50-agents-sandbox.toml` |
| `qwen-code` | `/opt/agents-sandbox/qwen-code/system-settings.json` |

`/etc/codex/config.toml` also holds the launcher's codex defaults and replaces a file of that name from a custom base
or your Dockerfile. A `/etc/codex/hooks.json` of yours stays and runs too; `codex` then warns that it loads hooks from
both files. `/etc/grok/requirements.toml` replaces a file of that name too; it also turns grok's auto-updater off.

The runner links `/usr/local/bin/notify-send` to the compiled guest helper too, which forwards a
[notification]({% link configuration/notifications.md %}#notify-send-in-the-sandbox) to the host.

The runner links `/usr/local/bin/xdg-open`, `x-www-browser`, and `sensible-browser` to the compiled guest helper at
`/opt/agents-sandbox/libexec/agents-sandbox-guest`, and sets `BROWSER=xdg-open`. When invoked under those names the helper
runs its `open` verb, which hands links to agents-sandbox on the host instead of opening them in the sandbox. It needs no
shell or guest coreutils. On standard bases `/usr/local/bin` precedes `/usr/bin` on `PATH`, so it also replaces an
`xdg-open` the base image installs. A base or project `ENV PATH` that lists another directory with an `xdg-open` first
keeps that opener for non-login commands; in a login shell the reset-`PATH` merge restores reachability, not position
(see [ENV configuration](#env-configuration)). See [Opening links]({% link configuration/opening-links.md %}).

## The base image contract

By default the base tools block starts from `debian:trixie-slim` and installs the recommended CLI tools: `git`,
`ripgrep`, `jq`, `yq`, `curl`, `wget`, `xz-utils`, `file`, `gawk`, `less`, `lz4`, `moreutils`, `lsof`, `strace`,
`parallel`, `uuid-runtime`, and `iptables`. `git` comes from `trixie-backports`, because trixie's own git (2.47) cannot
open a repository with relative worktrees (see [Bare checkout with worktrees]({% link recipes/bare-worktrees.md %})).

A project Dockerfile whose `FROM` is any other image is treated as a **custom base**: your final `FROM` becomes the base
stage the runner builds on, while the node, agent, docker, buildx, compose, and guest stages build on the tool base,
independent of your image. For a custom base, the earlier build stages in your project Dockerfile are kept before the
base stage. The custom base must meet these requirements:

- **shadow-utils** providing `groupadd` and `useradd`, plus `id` (used to create the `dev` user).
- **`/bin/sh` unconditionally, and `sh` on `PATH`** — `/bin/sh` is the launcher's default shell for its commands and the
  interpreter for its `#!/bin/sh` scripts, and it is the fallback for shebang-less hooks and for a non-session login
  shell such as `nologin`. The volume scripts run `sh -c`, so `sh` must also resolve on `PATH`. Both are checked after
  your Dockerfile body runs, and a missing one fails the build naming it. `/bin/sh` is also needed earlier: the runner
  creates the `dev` user with a shell-form `RUN` before your body, using Docker's default shell, so a base that does
  not set another `SHELL` must already provide `/bin/sh`; the body cannot supply it. `sh` on `PATH` and `tar` can still
  be installed in the body. The `dev` user's login shell is set to the
  first of `bash`, `zsh`, `sh` found, falling back to `/bin/sh`. The launcher runs that shell for `run`, `shell`, and
  the volume-edit session, so a base that provides only a POSIX shell works; the shell must be POSIX, and its path is
  read from `/etc/passwd`. A base that already provides a `dev` account keeps its shell. The shell executable, every
  parent directory on its path, and any symlink it resolves through must be root-owned and not writable by `dev` or any
  other non-root account: `--root` runs the same shell as guest root, so a writable component or symlink target would
  let that account execute code as root. The same ownership requirement applies to `/bin/sh`.
- **A login profile that sources `/etc/profile.d/*.sh`** — the runner installs `/etc/profile.d/agents-sandbox-path.sh`
  to restore the composed `PATH` in login shells, so a base whose profile does not source `/etc/profile.d` will not get
  the merged `PATH`.
- **For the host time zone**: zoneinfo (`tzdata` on Debian/Ubuntu). The launcher defaults the host's zone into `TZ`
  (see [Configuration files and environment variables]({% link configuration/launcher.md %}#environment-variables)); a
  base without zoneinfo's data stays on UTC, and its `date` will not match the host.
- **For relative worktrees**: git 2.48 or later, if you use git inside the sandbox on a checkout whose worktrees record
  relative paths (`worktree.useRelativePaths`). An older git refuses such a repository with `unknown repository
  extension found: relativeworktrees`.
- **For Docker only**: the runtime prerequisites `iptables`, `git`, `ps`, and `xz`, plus what the rootless engine needs:
  `newuidmap` and `newgidmap` (Debian/Ubuntu package `uidmap`, Fedora `shadow-utils`), `slirp4netns`, and `ip`
  (`iproute2`). These are checked after your Dockerfile body runs, so they may be installed in the body or an earlier
  stage. If one is missing, the build fails and names the missing package. The adoption step also uses `cat` and
  `grep` to record the engine source and update `/etc/subuid` and `/etc/subgid`, so the base must provide those too.
  The engine and plugin downloads run on the tool base, so docker adds no `curl` or `tar` requirement of its own, and
  an enabled Compose plugin adds no base prerequisite. A working buildx or Compose plugin your base or body already
  provides in `/usr/libexec/docker/cli-plugins` is kept instead of overwritten, including its target under
  `/opt/agents-sandbox/bin`;
  working means the runtime user `dev` can execute it, since the plugin probes run as `dev`. A plugin only in
  `/home/dev/.docker/cli-plugins` does not count: the probes ignore the home plugin directory, because a retained home
  volume would hide that base file at runtime.
- **For creating and migrating the home volume**: `tar`. A fresh volume is prefilled from the image, and when the image
  changes and you choose **migrate**, the launcher copies your old home volume onto the new one, both with `tar` inside
  the VM, so every custom base needs it. It is checked after your Dockerfile body runs, and a missing `tar` fails the
  build naming the tool.
- **No `chmod`, `chown`, `mkdir`, `ln`, or `readlink` requirement, except `mkdir` for Chrome NSS initialization**: the
  runner and the launcher use the bundled `agents-sandbox-guest` helper for file modes, ownership, directory creation,
  symlink replacement in home provisioning, rootless Docker preparation, home-volume copies, runner-image setup, link
  opening, and provisioning path resolution; the resolution reads paths over stdin, so it needs no coreutils from the
  base. `msb-trust chrome` runs `mkdir -p` when it creates a Chrome NSS store, so install `mkdir` if you use that
  CA-trust command.
- **For `hermes`**: the shared library `libatomic.so.1`. Hermes's provisioned Node.js links it on glibc, and the agent
  stage that installs it is discarded, so the base must provide it — `libatomic1` on Debian/Ubuntu, `libatomic` on
  Fedora/RHEL. It is resolved with `ldconfig` after your Dockerfile body runs, located from `PATH` or the standard sbin
  directories, so it may be installed in the body and a narrowed `PATH` does not hide an installed library, and a missing
  library fails the build naming it. The check uses `getconf`, `ldconfig`, and `grep`; a missing `ldconfig` fails with a
  hint to install `libc-bin`, and the check is skipped on musl bases or when `getconf` is absent.
- **For `kimi-code`**: the shared libraries `libstdc++.so.6` and `libgcc_s.so.1`, which the `kimi` binary's embedded
  Node.js links on glibc — `libstdc++6` and `libgcc-s1` on Debian/Ubuntu, `libstdc++` and `libgcc` on Fedora/RHEL. Most
  glibc bases already carry both. They are verified the same way as hermes's library.
- **For `qwen-code`**: the same two libraries, `libstdc++.so.6` and `libgcc_s.so.1`, which the Node.js bundled in its
  standalone release and its prebuilt native modules link on glibc.
- The recommended CLI tools listed here are documented for your convenience, not as requirements — as a custom base you install
  your own.
- A base that already provides docker, node, or the agent is left alone (idempotency). A pre-created `dev` user is
  tolerated, and the `dev` group is guaranteed: the runner creates it when the base or a pre-created `dev` user lacks it,
  so the tool trees can always be handed to `dev` at copy time.

The post-session disk-pressure probe runs through the bundled `agents-sandbox-guest` helper's `disk` verb
(`statfs`), so a custom base does not need `df`. Link opening runs through the same helper's `open` verb, so a custom
base needs no shell or guest coreutils for `xdg-open` at runtime either. The Docker engine's readiness and
running-container probes query the Docker API over `/var/run/docker.sock` through the helper's `http` verb, so they do
not depend on the guest `docker` CLI. The running-container probe counts the JSON array inside the guest helper, so
container summaries stay in the VM; the deprecated pre-helper `curl` fallback omits that best-effort warning.

Bases that do not provide these **out of the box** are not supported without a project Dockerfile that installs
them — for example **Alpine** (busybox `adduser`/`addgroup`, no shadow-utils or bash) and **distroless**/ **scratch**
(no shell or package manager).

When a base image already contains the selected agent, the image records the agent as **user-provided** and
agents-sandbox does not manage its upgrades. This works by `PATH` precedence, so a base-provided tool must live
**outside `/opt/agents-sandbox`**: that prefix is the tool-owned one, and the runner's tool `COPY` overwrites any
same-named file a base placed inside it. If that provenance has no recorded version and a later rebuild no longer
contains the agent, the image builder resolves a real release version before installing it; `user-provided` is
provenance
metadata, not an agent release version. A matching user-provided image is reused without resolving a release first.

### User context

The `dev` user (host UID/GID) is created as the first instruction of the final stage, and the image always ends with
`USER dev` active. The `dev` group is created if no base already provides it (including a base that pre-creates a `dev`
user without a group), and if the host GID is already taken by another group in the base image (e.g. macOS `staff`/20 vs
`dialout`), the group is created with the next free GID. Your Dockerfile body runs in the final stage, so it may
switch to `USER dev` — but earlier build stages in a multi-stage Dockerfile run as root:

```dockerfile
FROM debian:trixie-slim

USER root
# Install your project's toolchain as root, e.g. via apt install
RUN apt-get update && apt-get install -y python3 && rm -rf /var/lib/apt/lists/*
```

### ENV configuration

ENV definitions in Dockerfiles are applied to running sandboxes. If you need to configure e.g. `PATH`, just set
`ENV PATH=...:` in your Dockerfile. The image's composed `PATH` is restored into login shells by the
`/etc/profile.d/agents-sandbox-path.sh` merge, so a project `ENV PATH` entry stays reachable in `shell` and in `!`
commands, not only in non-login agent-executed commands. The merge only appends an entry missing from the reset `PATH`, so
it restores reachability, not position: an entry that must win over a base binary needs a shim or an `/etc/profile.d`
script of your own, not `ENV PATH`.

## Docker-in-Docker

Your project Dockerfile declares the Docker engine on its own. The engine is enabled when the final stage starts `FROM
agents-sandbox/runner-base-docker:latest` or when the final-stage body carries a `# agents-sandbox:docker` comment line.
Docker Compose is opt-in: either the final stage carries `# agents-sandbox:docker-compose`, or you set the
`docker-compose` config key, `AGENTS_SANDBOX_DOCKER_COMPOSE`, or the `--docker-compose` flag on `build`, `run`, `shell`,
or `build dockerfile`. This holds for a custom base and a managed base alike, so a Dockerfile that asks for Docker (or
Compose) needs no launcher config.

Explicit settings override the Dockerfile **in both directions**. For Docker, the `--docker` flag (on `build`, `run`,
`shell`, or `build dockerfile`), the `docker` config key, and the `AGENTS_SANDBOX_DOCKER` environment variable turn the
engine off even when the Dockerfile asks for it, and on with no Dockerfile signal. For Compose, the `--docker-compose`
flag, `docker-compose` config key, and `AGENTS_SANDBOX_DOCKER_COMPOSE` variable do the same for the Compose plugin.
Each capability resolves `flag > env > config > Dockerfile content > off`, and a present-but-`false` value counts as
explicit, so `docker: false` suppresses a Dockerfile signal rather than letting it re-enable the engine.

Compose implies Docker, and explicit values interact as follows:

- `docker-compose: true` (from config, environment, or flag) enables Docker and buildx even when `docker: false` or
  `--docker=false` is also set; the Compose source wins and the launcher warns.
- `docker: false` suppresses every Dockerfile marker, including `# agents-sandbox:docker-compose`, unless Compose is
  explicitly `true`.
- `docker-compose: false` suppresses only the Compose marker; Docker still follows its own explicit source, Docker
  marker, or `runner-base-docker` base.
- `# agents-sandbox:docker-compose` alone enables Docker (with buildx) and Compose; a Docker marker or docker base
  alone enables Docker and buildx only, and explicit `docker: true` does not enable Compose.

Any disagreement between capability inputs warns with the winning source and the resolved state, so a suppression or
override is never silent — for example `docker-compose: off (config); project Dockerfile asks for docker-compose` or
`docker-compose: on (flag); overrides docker: off (config)`. The same applies when the flag, environment, and config
layers for one capability disagree. Agreeing inputs, and a Docker marker together with a Compose marker, produce no
warning. Warnings never fail the build, and `run`, `shell`, `build`, `--dry-run`, and `build dockerfile` all show them.

Only markers in the final stage (after the last `FROM`) enable a capability. Both `# agents-sandbox:docker` and
`# agents-sandbox:docker-compose` position the same thin install block, and the first recognized marker line places it
whenever Docker is enabled — even if that marker's own capability was suppressed (for example, explicit `docker: true`
with `docker-compose: false` replaces a `# agents-sandbox:docker-compose` line with the Docker/buildx block). Later
marker lines are harmless comments, and a Compose marker requests Compose as well as Docker. A marker in an earlier
stage is ignored, with a warning telling you to move it into the final stage. Enablement is case-sensitive: a case
variant such as `# Agents-Sandbox:docker` or `# Agents-Sandbox:docker-compose` does not enable anything, though it is
reported as a near-miss warning with the exact spelling. A `docker-compose` line that is not the exact Compose marker is
reported as a Compose near-miss; a Compose typo that still contains `docker` but not `docker-compose` (such as
`# agents-sandbox:docker-comps`) is reported as a Docker near-miss, while a typo that breaks both (such as
`# agents-sandbox:dockr-compose`) is not caught. The removed `# agents-sandbox:dind` spelling is reported as a near-miss
so a stale marker is not silently ignored. A final `FROM agents-sandbox/runner-base-dind` is rejected by the renderer
with an error naming `agents-sandbox/runner-base-docker` (or `agents-sandbox/runner-base`) rather than being treated as a
custom base.

The Docker stage installs the engine from a docker static binary tarball; the embedded managed base image installs
`fuse-overlayfs` and its `libfuse3` runtime (the runner copies only `/opt/agents-sandbox` from the Docker stage, so the
base is where a system package has to live — a custom base must provide both itself, otherwise the driver falls back to
`vfs`). The storage driver is selected **inside the VM** at start-up: `fuse-overlayfs` when the image provides the
binary and `/dev/fuse` is usable, falling back to `vfs` otherwise (the microsandbox filesystem cannot back the kernel
`overlay2` driver, which is why `vfs` was the only option before). `fuse-overlayfs` merges in userspace and exposes its
own FUSE mount, so it copies layers on write instead of copying each one whole, which cuts build time and data-root disk
use. The image never writes `/etc/docker/daemon.json`, so your edits to it are preserved: if your `daemon.json` already
sets `"storage-driver"` to `vfs` or `fuse-overlayfs`, agents-sandbox leaves the file alone and starts the engine without
the flag (passing both makes the engine refuse to start); if it sets any other driver, start-up fails with an error
naming the two accepted drivers. The launcher starts the engine (and the agent's `serve` daemon) as a microsandbox runtime-owned
detached job inside the VM: startup is confirmed by health probe, and if the job fails the launcher reports its exit code
and a log tail (there is no `dockerd.log`). The static tarball's platform is selected by `uname -m` (`x86_64`/`aarch64`).

### Buildx and Compose plugins

Every image with the Docker engine includes the pinned `buildx` plugin, so plain `docker build` uses BuildKit instead of
the deprecated legacy builder and prints no deprecation warning. Buildx uses its default `docker` driver and the
BuildKit embedded in the Docker daemon; no separate BuildKit container, daemon, socket, or systemd unit is added. That
driver is for local builds — it does not configure multi-platform emulation, cache exporters, or a remote/cloud builder.
The rootless engine runs builds inside `dev`'s rootless user namespace, and both `fuse-overlayfs` and the `vfs` fallback
work.

The Compose plugin is opt-in: select it with the `# agents-sandbox:docker-compose` marker or the `docker-compose` config
key, `AGENTS_SANDBOX_DOCKER_COMPOSE`, or `--docker-compose` flag described in [Docker-in-Docker](#docker-in-docker).
Because Compose implies Docker and buildx is always bundled with Docker, an enabled Compose capability always has both
`docker compose` and `docker buildx` available, including for `docker compose build` and `up --build`.

The plugins install from separate cached stages with their own pins (`BUILDX_VERSION` `v0.39.1`, `COMPOSE_VERSION`
`v5.8.1`), so changing the Docker version, bumping a plugin, or toggling Compose invalidates only its own stage. The
bundled binaries live at their stable paths under `/opt/agents-sandbox/staged-plugins`, so a custom base's
`/opt/agents-sandbox/bin/docker-buildx` or `/opt/agents-sandbox/bin/docker-compose` target is never touched. Plugin
probes run as the runtime user `dev`, both before and after linking, with `DOCKER_CONFIG` pointing at a fresh empty
temporary directory. That keeps the probes limited to the system plugin directories and ignores a plugin under
`/home/dev/.docker/cli-plugins`, which a retained home volume would hide at runtime. A working plugin already provided
at `/usr/libexec/docker/cli-plugins` by your base image or Dockerfile that `dev` can execute is left in place, including
its plugin entry and target, and only the probe marker is removed; an existing entry at that plugin path that `dev`
cannot execute (or that otherwise does not answer its version probe) fails the image build naming it instead of being
overwritten. Otherwise the runner symlinks the plugin entry in `/usr/libexec/docker/cli-plugins` (which is where the
Docker CLI discovers plugins, not `PATH`) directly to the bundled binary's stable path under
`/opt/agents-sandbox/staged-plugins`, and fails the build if the linked system plugin does not answer its isolated
post-link probe as `dev`.

Building images inside the sandbox — `docker build`, `docker compose build`, or `docker compose up --build` — still runs
in containers with their own root store, so HTTPS downloads in those builds need the
[CA-trust recipe]({% link recipes/docker-ca-trust.md %}). The plugin downloads themselves happen when the runner image is
built and do not change that boundary.

### The engine runs rootless

The Docker engine in the sandbox runs as the `dev` user, the same user as the agent, not as root. This is called
rootless mode. A container started through it gets no more rights in the sandbox than the agent already has: its
`root` user is `dev`, so mounting `/` into a container does not let it read files only root may read, and
`--privileged` grants privileges only inside the engine's own user namespace. Rootless mode keeps the agent from
turning access to Docker into root access inside the sandbox.

The `docker` command and tools that talk to the Docker API, such as Testcontainers, work unchanged:
`/var/run/docker.sock` points to the engine's socket, so no `DOCKER_HOST` is needed. Some things work differently from a regular Docker host:

- **Resource limits are not enforced.** Options such as `--memory` and `--cpus` are accepted but have no effect,
  because the sandbox has no systemd to hand the engine a cgroup.
- **Privileged tooling does not work.** Anything that needs real root, such as running Docker inside a container or
  loading kernel modules, fails.
- **Container networking runs in user space** (`slirp4netns`). Published ports (`-p 8080:80`) are reachable from the
  sandbox as usual; the engine has no `docker0` bridge.
- **Images and containers live in `/var/lib/agents-sandbox/docker`** on the sandbox disk. They are lost when the sandbox
  is recreated, like before. Images, containers, and volumes created by an earlier agents-sandbox version, which ran
  the engine as root, are not carried over.

The engine reads your image's `/etc/docker/daemon.json`. If it sets `"data-root"`, that directory must be writable by
`dev`, or the engine fails to start and the launcher shows its log.

### Placing the Docker install

With a custom base, a thin `COPY --from=agents-sandbox-docker` plus the plugin copy/link and adopt steps is appended
after your Dockerfile body by default, so steps after it see `docker`, `docker buildx`, and (when enabled)
`docker compose` (the heavy downloads stay in the cacheable tool stages). To run your own steps immediately after the
engine is installed, place a `# agents-sandbox:docker` or `# agents-sandbox:docker-compose` comment line in the final
stage where the block should be injected:

```dockerfile
FROM ubuntu:24.04

# The Docker runtime prerequisites are checked after this body runs, and the
# launcher requires /bin/sh, sh on PATH, and tar in the final runner image.
# A base using Docker's default shell must already provide /bin/sh before this
# body runs; install sh on PATH and tar here. The engine and plugin downloads
# run on the tool stages, so those downloads need neither curl nor tar from the
# base. Home provisioning, rootless Docker preparation, volume copies,
# runner-image setup, and the launcher's Docker API probes use the bundled
# guest helper; msb-trust chrome still needs mkdir
# (see the custom-base requirements above).
RUN apt-get update && apt-get install -y iptables git procps xz-utils uidmap slirp4netns iproute2 tar && \
    rm -rf /var/lib/apt/lists/*

# agents-sandbox:docker-compose

# Steps that need Docker, buildx, or Compose. Buildx is included with Docker, and
# this marker also installs and links the Compose plugin.
RUN docker compose version
```

## Node and the agent

The `agents-sandbox-node` stage installs Node.js (`v24.24.0`, official tarball) into `/opt/agents-sandbox`, and it is
emitted when the selected agent requires node — today only `pi` — or when the project's final-stage body carries the
`# agents-sandbox:node` comment line:

```dockerfile
FROM agents-sandbox/runner-base:latest

# Tools that need node, npm, or npx. The launcher replaces the marker line
# below with the copy of the pinned Node 24 the tool stages build.
# agents-sandbox:node
RUN npm --version
```

The marker follows the docker marker mechanics: exact spelling, final stage only, and the first recognized marker line
is replaced with `COPY --from=agents-sandbox-node /opt/agents-sandbox /opt/agents-sandbox` at its place, so your body's
steps after it see `node`, `npm`, and `npx`; a marker in an earlier stage is ignored with a warning (see the marker
paragraph under [Docker-in-Docker](#docker-in-docker) for the shared placement rules), and one inside a heredoc body is
not a marker. There is no marker-key config setting, and the copy downloads nothing: the node download happens in the
tool stage, which trusts the interception CA the runtime discovers and the CA files listed in `build-ca-certificates`
(see [Trust the Sandbox CA in Docker]({% link recipes/docker-ca-trust.md %})). The
first-run import offers to add the marker (see [Learn your setup]({% link learn-your-setup.md %})). An image whose base
or body installs its own node keeps working: the runner appends `/opt/agents-sandbox/bin` to `PATH`, so a binary
provided earlier keeps precedence and the marker's copy joins the same tool tree.

The `agents-sandbox-agent` stage installs the
selected agent into `/opt/agents-sandbox`. Both build on the tool base, so they do not depend on your base; whether the
base already provides node, the agent, or `dockerd` is resolved after the user body by the `/etc/agents-sandbox/agent-source`
and `/etc/agents-sandbox/docker-source` provenance files (`tool` | `user`), and a base-provided binary wins over the tool's
copy (the runner's `PATH` prefers base binaries). The pinned node stays on the v24 line:
the v26 tarballs gained a hard `libatomic.so.1` runtime dependency, while v24 has no such dependency on either target
architecture, so a custom base needs no extra library to run the tool-installed node. (The managed base carries
`libatomic1` anyway, for `hermes`.)

Of the [built-in agents]({% link configuration/agent.md %}#built-in-agents), only `pi` needs node: its published package is an npm-installed `#!/usr/bin/env node` bundle, so it installs
through `npm install -g --prefix /opt/agents-sandbox @earendil-works/pi-coding-agent@$PI_VERSION`. The others ship
self-contained native binaries or provision their own runtime — `opencode2` via its upstream installer
`https://opencode.ai/v2/install`, copying the binary into `/opt/agents-sandbox/bin/opencode2` and symlinking
`/opt/agents-sandbox/bin/opencode` to it, `claude-code` via `https://claude.ai/install.sh`, copying the binary into
`/opt/agents-sandbox/bin`, and `codex` from the static
`codex-package-<arch>-unknown-linux-musl` asset of its `openai/codex` GitHub release, unpacked into
`/opt/agents-sandbox/codex` (codex runs commands through helpers in that package) and linked into
`/opt/agents-sandbox/bin`, and `oh-my-pi` from the standalone `omp-linux-<arch>` binary of its `can1357/oh-my-pi`
GitHub release (about 275 MB, Bun and the native addon embedded), checked against the release's `SHA256SUMS.txt`
before it is installed as `/opt/agents-sandbox/bin/omp`, and `kimi-code` from the `kimi-code-linux-<arch>.tar.gz` asset of
its `MoonshotAI/kimi-code` GitHub release (a Node single-executable of about 194 MB, which links `libstdc++.so.6` and
`libgcc_s.so.1`), checked against the asset's `.sha256` before `kimi` is installed into `/opt/agents-sandbox/bin`, `qwen-code` from the
`qwen-code-linux-<arch>.tar.gz` standalone asset of its `QwenLM/qwen-code` GitHub release (about 326 MB unpacked, with
its own Node.js bundled), checked against the release's `SHA256SUMS`, unpacked into `/opt/agents-sandbox/qwen-code`, and
started through a shim in `/opt/agents-sandbox/bin`, `goose` from the static
`goose-<arch>-unknown-linux-musl.tar.gz` asset of its `aaif-goose/goose` GitHub release (about 159 MB), extracted into
`/opt/agents-sandbox/bin` without a checksum check because the release publishes none, `grok-build` from the
static `grok-<version>-linux-<arch>.gz` binary xAI hosts at `x.ai/cli` (about 208 MB unpacked; the storage bucket
xAI's installer falls back to serves the same files), decompressed into `/opt/agents-sandbox/bin/grok` without a
checksum check because xAI publishes none for the binaries it hosts, with its auto-updater pinned off in
`/etc/grok/requirements.toml`, and `mistral-vibe` from PyPI: a uv pinned to a release digest installs a managed
CPython 3.14 and the pinned `mistral-vibe` package (with its bundled Rust TUI) under `/opt/agents-sandbox/mistral-vibe`,
its dependencies constrained to the release tag's `uv.lock`, links `vibe` into `/opt/agents-sandbox/bin`, and is itself
discarded (about 585 MB in all); uv trusts the build's system CA store, so a build behind a TLS-intercepting proxy
works; their images contain no
tool-installed node/npm. The `qwen-code`
image also bakes a system settings file (under `/opt/agents-sandbox/qwen-code`, pointed at by
`QWEN_CODE_SYSTEM_SETTINGS_PATH`) to turn off Qwen's update check and report session alerts. `hermes` is the one whose installer needs more than a
binary copy: it clones the pinned release tag into `/opt/agents-sandbox/hermes` and provisions its own Python (and
Node, for the TUI/web product build) into `/opt/agents-sandbox/hermes-home`, so the tool stage needs no node of its
own, publishes its launcher into `/opt/agents-sandbox/bin`, and keeps its tree outside `/home/dev` — which the sandbox
home volume covers at runtime — handed to the runner's `dev` user as it is copied in (`ImageSpec.OwnedToolPaths`:
the runner copies the declared subtrees with `--chown=dev:dev` and `/opt/agents-sandbox/bin` root-owned), because
Hermes keeps its dependency ledger and bytecode markers there while launcher binaries such as `bin/hermes`,
`bin/docker`, and `bin/dockerd` stay `root:root`; the helper-ancestor hardening later keeps `/opt/agents-sandbox`
and `/opt/agents-sandbox/libexec` root-owned. The launcher the stage publishes is therefore a small shim: it keeps user state in
`$HERMES_HOME` (`/home/dev/.hermes`, so config, sessions, and memories persist on the home volume) and links the tool
store, uv cache, and dependency environments from the image into it, so a fresh home volume starts Hermes without
reinstalling its dependencies. All of them resolve their latest version for an unpinned build — codex, hermes,
oh-my-pi, and goose via the GitHub API, opencode2 via the opencode update API (`/update/api/latest/cli/npm`, the installer's
own source), pi via `pi.dev`, claude-code, kimi-code, qwen-code, and grok-build via the npm registry's `latest` dist-tag, and mistral-vibe via PyPI's
JSON API — as a host-side HTTP query,
never inside the image. The GitHub queries authenticate with a `GH_TOKEN` or `GITHUB_TOKEN` from the launcher's
environment when one is set (`GH_TOKEN` wins), which lifts the anonymous API rate limit; a token GitHub rejects is
retried once without it, so an expired or under-scoped token falls back to the anonymous lookup instead of failing the
build. The token is sent only to `api.github.com`. JS-based LSP servers are expected to run on the agent's
embedded JS runtime (Bun) or on node that a project installs in its own Dockerfile.

## Labels and provenance

Each runner image carries these labels:

- `org.agents-sandbox.managed=true`
- `org.agents-sandbox.agent=<name>`
- `org.agents-sandbox.base=<ref>@sha256:<digest>`
- `org.agents-sandbox.identity.agent-version=<release>`

The `agent-version` label records the agent release baked into the image. The Upgrades section reads it to compare that
release against the new releases it finds.

## Upgrades

The agent version is pinned at image build time and the agent's runtime autoupdate is disabled per agent, so the agent
binary in a sandbox is stable across runs. The release baked into an image is recorded as the project's upgrade baseline
on every run and build, whether or not the image was rebuilt. Later runs therefore compare new releases against the
version your image actually holds: an accepted upgrade sticks instead of reverting to the previous release, and a
`--agent-version` pin survives unpinned runs. The recorded version comes from the image's `agent-version` label, which is
read locally and adds no network call to the prompt path.

By default the latest release available at build time is used for agents installed by agents-sandbox. Pin an explicit
version on the `build` command with `--agent-version`:

```console
agents-sandbox build --agent-version 0.5.0
agents-sandbox build          # uses the latest release
```

**How to upgrade:** Rebuild the runner image with `agents-sandbox build`, or pass `--agent-version <version>` to pin a
release. On `run`/`shell`, when a newer agent release exists than the version baked into the image, the launcher offers
the upgrade in the same rebuild decision as stale-image causes (interactive) or prints a notice advising
`agents-sandbox build` (non-interactive, keeping the current version). The dialog names both the available release and
the version currently baked into this project's image (`agent X → Y available`), so you can tell exactly what a rebuild
would change, and offers rebuilding now, rebuilding in the background when eligible, skipping this rebuild, or skipping
and not being offered that version again. Background works whenever a current image exists and no background job
already holds the key's lock — including a stopped or absent project VM, which starts or is recreated on the current
image — and the newer release is built and loaded in the background for adoption when a later start recreates the VM
(another attached client can keep the existing VM and defer that recreate). The background build uses the same
per-project image build lock and pending-image marker as a deferred stale rebuild. Choosing "don't offer again" is the
only thing that records the release in `offered_versions`; a failed or cancelled rebuild writes no mark. Before Docker
build success the old tag remains, so a later start offers the release again; a completed build kept after a later
inspection/load failure or cancellation moves the tag and label, so a later start can adopt it without another offer.
The recorded version is only a cache of that label: whenever the image is present, the launcher reconciles
it with the label before deciding whether to build, so a recorded version never pulls the image backwards and an offline
check keeps the existing image instead of rebuilding. Only when the image itself is missing (for example after pruning)
does the recorded version stand on its own, so an unpinned run still sees the version last used and asks before changing
the image. `--rebuild` forces a clean rebuild but still offers the upgrade: it offers rebuilding with the upgrade or
rebuilding the current version without offering that release again (recording the mark); it bypasses the build cache
and pulls the base image, but does not pin the version. When `agent-source=user`, the tool never checks for upgrades.

`--agent-version` applies when agents-sandbox installs the selected agent. It does not replace an agent already supplied
by a custom base or project Dockerfile — for a user-provided agent the pin is ignored. If a user-provided agent has no recorded
version, a rebuild that needs to install the missing binary resolves a normal release version rather than passing the internal
provenance value to the installer.

`--agent-version` is available on `build`, `run`, and `shell`. On `run`/`shell` it pins the version baked into the image and
skips the upgrade check.
