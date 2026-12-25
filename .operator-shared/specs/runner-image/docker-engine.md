---
description: 'Contract for the in-VM Docker engine and its bundled CLI plugins - the `# agents-sandbox:docker` and `# agents-sandbox:docker-compose` markers, docker and docker-compose enablement, precedence, implication and divergence diagnostics, the `docker` naming, the buildx and Compose tool stages and plugin-symlink adoption, image identity, fuse-overlayfs storage-driver selection with a vfs fallback, and rootless prerequisites - and for which launcher tools and runtime libraries a runner image''s final stage verifies (`ImageSpec.RuntimeLibs`, `launcherGuestTools`) plus the per-agent `ImageSpec.RunnerCommand` setup.'
read_if: 'Changing the `# agents-sandbox:docker` or `# agents-sandbox:docker-compose` marker, docker/docker-compose enablement, precedence, implication, or divergence warnings, the buildx/Compose plugin stages or symlink adoption, the `docker` naming, dockerd storage-driver selection (`fuse-overlayfs`/`vfs`), or the rootless prerequisites; which launcher tools or runtime shared libraries the final stage verifies (`ImageSpec.RuntimeLibs`, `launcherGuestTools`), or the `ImageSpec.RunnerCommand` runner-stage setup (`/etc/grok/requirements.toml`); diagnosing docker that stays off, a marker in a heredoc or earlier stage, plugin overwrite or broken-plugin failures, a storage-driver/`daemon.json` conflict, or a runner image missing fuse-overlayfs, rootless-extras, `/bin/sh`, `sh`, `tar`, or a library.'
---

# In-VM Docker engine

## Capabilities and the Dockerfile markers

The heavy docker install lives in the `agents-sandbox-docker` stage; the bundled buildx and optional Compose plugins
live in their own stages (`## Buildx and Compose plugins`). The final-stage markers are
`# agents-sandbox:docker` and `# agents-sandbox:docker-compose`. Both request capabilities and position the same thin
merge block: whenever effective Docker is on, the first recognized final-stage marker line is replaced by the
copy/link/adopt block (even when that marker's own capability was suppressed), so steps after it see `docker`,
`docker buildx`, and, when Compose is enabled, `docker compose`; later recognized marker lines stay inert comments, and
with no final-stage marker the block is appended after the body. A Compose marker requests Compose as well as Docker;
every docker-enabled image includes buildx, with no separate `docker-buildx` marker, flag, config key, or environment
variable. The downloads themselves stay cacheable.

The project Dockerfile is lexed once into a `parsedProjectDockerfile` (`parseProjectDockerfile`), whose `asksDocker()`
covers the final-stage Docker marker and the managed `runner-base-docker` base (`referencesImage`) and whose
`asksCompose()` covers the final-stage Compose marker. `effectiveDocker(DockerSetting)` and
`effectiveCompose(DockerSetting)` are the single decision sites over that value; effective Compose on always implies
effective Docker on. The renderer, the diagnostic classifier, and the image identity all consume the one parsed value,
so marker position, enablement, and recorded identity cannot disagree. Only the final-stage body is scanned, so a
marker in an earlier stage neither enables nor positions. Markers are read only from top-level lines, from the same
single walk (`dockerfileLineIndices`) that yields the instruction list: a marker inside a heredoc body — e.g. a
`COPY <<EOF` copying a sample Dockerfile — or swallowed by a line continuation (for example under a file-level
`# escape=`, or by the final `FROM`'s own continuation) is inert for enablement, positioning, and diagnostics, so text
the lexer reads as heredoc body or continuation is never rewritten by the injection. Positioning depends only on
marker presence: the first recognized final-stage marker line positions the merge block whenever effective Docker is
on, even when that marker's own capability was suppressed. For example, a final-stage `# agents-sandbox:docker-compose`
with explicit `docker: true` and `docker-compose: false` resolves Compose off / Docker on and replaces the Compose
marker line with the Docker/buildx block. A suppressed Docker capability injects no block.

**Precedence and implication.** Each capability resolves `flag > env > config > Dockerfile content > off`, and an
explicit source counts even when its value is `false`, suppressing lower-precedence and content signals. Docker's
content signals are the final-stage Docker marker and the managed `runner-base-docker` base; Compose's only content
signal is the final-stage Compose marker (there is no managed Compose base reference). The cross-capability rules:

- Effective Compose on always means effective Docker on.
- Explicit Compose `true` wins over explicit Docker `false`: the engine and Compose are both enabled, and a warning
  names the sources.
- Explicit Docker `false` suppresses every Dockerfile content signal, including a Compose marker, unless Compose is
  explicitly `true`; a Compose marker suppressed this way enables neither capability and warns.
- Explicit Compose `false` suppresses only the Compose marker; Docker still follows its own explicit source, Docker
  marker, or managed docker base.
- A Compose marker alone enables both Docker (with buildx) and Compose unless suppressed by explicit Docker `false`;
  a Docker marker or managed docker base alone enables Docker and buildx only; explicit Docker `true` does not enable
  Compose.

The explicit-source ranking is implemented once: `viperconfig.EffectiveDockerSource` and
`viperconfig.EffectiveComposeSource` over the `DockerSource` and `ComposeSource` enums rank flag > env > config. The
config/env/flag layers are folded in `NewResolver` and the changed flags over that resolved config by
`runoptions.ResolveDockerSetting`, which both the run/shell path (`runoptions.Build`) and the build command
(`resolveBuildDockerSetting`) call, so the build path cannot drift from the run path. `options.DockerSetting` carries
`Enabled`/`Explicit`/`Source`, `Compose`/`ComposeExplicit`/`ComposeSource`, and the deterministic `Warnings`. Compose's
explicit sources are the `docker-compose` config key, the `AGENTS_SANDBOX_DOCKER_COMPOSE` environment variable, and the
`--docker-compose` flag on `build`, `run`, `shell`, and `build dockerfile`.

**Case.** Enablement is case-sensitive (`dockerMarkerKind` matches each exact token); near-miss detection is
deliberately case-insensitive (`nearMissDockerComposeMarker`, `nearMissDockerMarker`) so a case variant is still
surfaced and told the exact spelling. The token `dind` stays in the Docker near-miss rule, so the removed
`# agents-sandbox:dind` marker still warns. A line containing `docker-compose` that is not the exact Compose marker is
handled by the Compose rule alone, so a Compose case variant yields one correct message. A Compose typo that drops
`docker-compose` but still contains `docker` (for example `# agents-sandbox:docker-comps`) is reported as a Docker near
miss, and a typo that breaks both substrings (for example `dockr-compose`) is not caught.

**Diagnostics and divergence warnings.** One pure classifier and one emitter in `internal/sandbox/image`
(`DiagnoseDockerfile`/`DockerfileDiagnostics`, `EmitDockerfileDiagnostics`) serve every emission site —
`EnsureImageWithClient` (every ensure, cached reuse included), the dry-run preview, `run`, `shell`, `build`, and
`build dockerfile` (through `EmitProjectDockerfileDiagnostics`) — with explicit-source warnings using the same path.
The bytes are an explicit input end to end: `ReadProjectDockerfile` is the
single reader, called once at the CLI and run/shell boundary (`EnsureImage`/`Build`/`PreviewImage`/
`RenderProjectDockerfile` take the bytes instead of reaching for the process-global path). `DiagnoseDockerfile` is a
thin wrapper over `parsedProjectDockerfile.diagnostics`. Messages are ordered: the Docker capability line
(`docker: on (project Dockerfile marker)` / `docker: on (project Dockerfile base)` / a suppression notice such as
`docker: off (config); project Dockerfile asks for docker`), the Compose capability or suppression line, the
resolver's warnings in source order, and finally one per-line marker message in file order.

Any disagreement between capability inputs is a warning naming the capability, competing sources, winning source, and
resolved state; resolution is never silent. Content versus explicit: a marker or managed base whose request is
suppressed or overridden warns (for example `docker-compose: off (config); project Dockerfile asks for docker-compose`
or `docker-compose: off (docker: off (config)); project Dockerfile asks for docker-compose`). Explicit versus
explicit: a Compose `true` overriding Docker `false` warns
(`docker-compose: on (config); overrides docker: off (config)`), and lower-precedence explicit layers that disagree
with the winner warn (`docker: on (flag); overrides docker: off (env)`). Agreeing inputs emit no warning, and a Docker
marker together with a Compose marker is congruent, not a divergence. Legacy base and marker deprecation warnings,
exactly one ignored-marker message per earlier-stage marker (which replaces that line's deprecation warning), and one
near-miss message per offending line remain. Warnings do not fail the build. `build dockerfile` writes every message
to stderr, keeping stdout a pasteable Dockerfile. `RenderDockerfile` stays pure.

## Buildx and Compose plugins

Every docker-enabled image carries the pinned buildx plugin so plain `docker build` uses BuildKit instead of the
deprecated legacy builder; the Compose plugin is an explicit opt-in capability. The renderer emits separate tool stages
on `agents-sandbox-toolbase`, with reserved deterministic aliases:

- `agents-sandbox-buildx` — emitted whenever Docker is effective on, with `ARG BUILDX_VERSION=v0.39.1` as the rendered
  default. It maps `uname -m` (`x86_64` -> `amd64`, `aarch64` -> `arm64`, any other architecture failing the build),
  downloads the `docker/buildx` release `buildx-${BUILDX_VERSION}.linux-${BUILDX_ARCH}`, and installs
  `/opt/agents-sandbox/staged-plugins/docker-buildx` executable.
- `agents-sandbox-compose` — emitted only when Compose is effective on, with `ARG COMPOSE_VERSION=v5.8.1`. It accepts
  `x86_64`/`aarch64` (the release asset's `uname -m` spelling), downloads
  `docker/compose` release `docker-compose-linux-$(uname -m)`, and installs
  `/opt/agents-sandbox/staged-plugins/docker-compose` executable.

Both stages consume the tool base's `curl` and build CA trust like every other tool stage, download over HTTPS, and
perform no checksum/signature verification beyond that model; no system package is added to the managed base, and a
custom base needs no prerequisite beyond Docker's. Their pins are independent: a pin lives only in its own stage's
`ARG` default (and matching build arg), so the rendered content and `dockerfile-id` change when a pin changes, a
plugin stage appears/disappears, or a Compose toggle changes the render, while a Docker, buildx, or Compose version bump
invalidates only its own tool layer. A project Dockerfile declaring or referencing either alias is rejected like every
other reserved alias.

The runner merges each tool tree after the user body: `COPY --from=agents-sandbox-docker /opt/agents-sandbox ...`,
then one copy of each enabled plugin binary from its stage into its stable location under
`/opt/agents-sandbox/staged-plugins`, then the plugin link block, then `dockerAdoptionBlock`; at a final-stage marker
the same block replaces the marker line. The stable location keeps the bundled binaries away from
`/opt/agents-sandbox/bin/{docker-buildx,docker-compose}`, so a custom base's own binary there — including the target of
a base-provided plugin symlink — is never touched. Each binary is copied once from its stage and stays at that stable
path; the plugin entry is only a symlink to it, never a second copy. Docker discovers CLI plugins from the standard
plugin directories, not `PATH`, so `dockerPluginLinkBlock` creates `/usr/libexec/docker/cli-plugins` as root and, for
each enabled plugin, probes `docker buildx version` or `docker compose version` as the runtime user `dev` (no running
daemon needed) before the root link step and again as `dev` after linking. Both probes run with `DOCKER_CONFIG` set to
a fresh empty temporary directory (removed by an exit trap) and therefore ignore `/home/dev/.docker/cli-plugins`: a
home-local plugin cannot suppress the system link, because a retained home volume would hide that base file at runtime.

- if the initial isolated `dev` probe succeeds, an existing base-provided plugin at the system plugin path that `dev`
  can execute wins: its plugin entry and target are neither overwritten nor relinked, and only the probe marker is
  removed;
- if it fails and the system plugin path already holds an entry (including one only root can execute), the build fails
  naming that path rather than replacing it;
- otherwise the root step creates the symlink from `/usr/libexec/docker/cli-plugins/docker-<name>` directly to the
  bundled binary's stable path under `/opt/agents-sandbox/staged-plugins`, and fails the build if the isolated
  post-link `dev` probe still fails. The post-link probe validates the system plugin rather than a home-local plugin.

Buildx uses its default `docker` driver and dockerd's embedded BuildKit over the daemon's `/grpc` and `/session`
endpoints; Compose is a CLI plugin talking to the existing Docker API socket. No separate BuildKit container, daemon,
socket, or systemd unit is added, and no multi-platform, cache-export, remote, cloud, or Kubernetes builder is
configured. The rootless model is unchanged: builds run inside `dev`'s rootless engine under `fuse-overlayfs`, and the
`vfs` fallback stays supported. Containers built inside the VM keep their own root store, so the Docker CA-trust recipe
remains required for HTTPS inside `docker build` and `docker compose build`/`up --build`; plugin downloads happen in the
tool stages and do not change that boundary.

## Identity and build arguments

`dockerfile-id` remains the rebuild decision and the rendered Dockerfile changes whenever buildx or Compose presence,
the Compose toggle, or either plugin pin changes the render. Identity labels record the effective capabilities:
`org.agents-sandbox.identity.docker` (`IDENTITY_DOCKER`) is the engine capability and
`org.agents-sandbox.identity.docker-compose` (`IDENTITY_DOCKER_COMPOSE`) is the Compose capability, computed by
`computeImageIdentity(project, agentVersion, docker, compose)` from `effectiveDocker`/`effectiveCompose`, so a Compose
toggle rebuilds with reason `docker-compose changed`. An image predating the Compose label is compared as Compose off
(`false`), so staying off reports the generic content change while enabling Compose is still detected. The
`DOCKER_VERSION`/`BUILDX_VERSION` and `COMPOSE_VERSION`
build args follow the same convention as the raw resolved settings: `BUILDX_VERSION` is passed when `docker.Enabled`
is true and `COMPOSE_VERSION` when `docker.Compose` is true, while the rendered stage `ARG` defaults remain
authoritative for cache invalidation (the args and the effective identity labels differ when a marker enables a
capability without an explicit setting).

## Final-stage verification: launcher tools and runtime libraries

The docker **runtime** prerequisite check (`iptables git ps xz`) runs when the docker block is adopted, not in the
install stage: at the `# agents-sandbox:docker` marker when the body has one, so there it sees only what the body
installed above the marker, and otherwise after the whole body. The install stage runs on the tool base, which carries
`curl` and `tar`, so the download imposes no requirement on the user's base; the runtime prerequisites may be
installed above the marker, or anywhere in the body when there is none.

The docker marker's copy is not the only thing the final stage verifies, and these checks are deliberate about where
they sit. After the agent tool-tree copy and the guest-helper copy come, in order, `ImageSpec.RunnerCommand`,
the `COPY` of an `agent.HookReporter`'s reporting hooks (`hookBlock`), `finalizationBlock` (image contract labels, `dev`
as the runtime user, and `/home/dev/.local/bin` on `PATH`), the `ImageSpec.RuntimeLibs` check, and the launcher tools. The checks therefore run after finalization and resolve tools and
libraries on the finalized `PATH`, while `RunnerCommand` runs before it. The runner copies only the agent's tool tree
out of the agent stage, so every other thing the agent's runtime needs from the base is checked here, each failing the
build by name:

The launcher no longer verifies any per-agent guest runtime tool. The in-VM HTTP and SSE calls the launcher makes
(daemon health, directory load, worktree, notifications, and host-opener callback replay) run through the bundled
`agents-sandbox-guest` helper (`image-composition.md`), so a custom base needs no `curl`; the runtime-owned detached job
owns daemon process start/stop, so no `nohup`/`pkill` is required either.

The launcher declares its own in-VM tools (`launcherGuestTools`), each with the feature that needs it, rendered as
checks in the same final stage: `tar` for creating and migrating home volumes, which copies the image's home directory
into a fresh volume and the old volume onto the new one in a throwaway sandbox (`cp -a` cannot copy from a volume: it
exposes the host's `security.selinux` xattr, whose read fails with `ERANGE`, #627), and `sh` on `PATH` for the volume
scripts. The same stage also checks the `/bin/sh` path unconditionally, since launcher commands, shebang scripts, the
login-shell fallback, and shebang-less hooks rely on it; bash is not required. A base using Docker's default shell
already needs `/bin/sh` earlier, because `devUserBlock` creates `dev` with a shell-form `RUN` before the user body, so
the named check cannot be reached there unless the base sets another `SHELL`. The checks run for every agent, so a
custom base missing `/bin/sh`, `sh`, or `tar` fails the image build instead of failing when the feature runs. The
bundled guest helper handles the launcher's other filesystem setup (home modes and ownership, rootless-Docker
directories and socket link, volume ownership, and the rendered Dockerfile's merge/adoption directories and links), so
`chmod`, `chown`, `mkdir`, and `ln` are not custom-base requirements for those operations; `mkdir` is still needed for
link opening and `msb-trust chrome`, and the host opener's callback replay also runs through the helper (#273).

The agent's **runtime shared libraries** are declared per agent (`ImageSpec.RuntimeLibs`) and rendered into the same final
stage after the user body. They exist because the agent's runtime is installed in the agent stage on the tool base while
the runner copies only the tool tree into the project's base, so a system library the runtime links is absent unless the
base provides it: `hermes` declares `libatomic.so.1`, which its provisioned Node.js links on glibc and which the embedded
managed block's `libatomic1` supplies. Unlike the tool check, the library check is glibc-only (the requirement is a glibc
one), so a musl base is skipped rather than failed, and it resolves the library through `ldconfig` — located from `PATH`
and then the standard sbin directories, so a base that narrows `PATH` to `/usr/bin` still verifies an installed library
rather than reporting it missing — so a base that installs it in the body is accepted. It fails the build naming the
library, so a custom base that runs `hermes` must provide it — the same custom-base contract as the node pin above.

The agent's **runner-stage setup command** is declared per agent (`ImageSpec.RunnerCommand`) and rendered as a root `RUN`
in the final stage after the agent tool-tree COPY, before the ENV/LABEL config block. It carries a setup step that must be
part of the runner's lineage: the agent stage is not in the final image's `FROM` lineage and the runner copies only the
tool tree out of it, so a file the install writes outside that tree is discarded. `grok-build` pins its auto-updater off
in `/etc/grok/requirements.toml` this way — the highest-priority config layer, so no user or project setting re-enables
it. An agent that needs none leaves it empty.

A plain system file needs no command: an `agent.HookReporter` returns it from `ReportingHooks()` and `hookBlock` renders
a `COPY` to its path (`specs/agents/notify.md`). `codex` ships its launcher defaults (update check off,
`danger-full-access`, `/workspace` trusted) this way, in the same `/etc/codex/config.toml` as its reporting hooks. That
file is codex's **lowest** layer, so a snippet, the repository's `.codex/config.toml` (loaded because `/workspace` is
trusted), or a forwarded `--sandbox` still overrides the defaults; passing them as `-c` instead would force codex into
embedded mode, and `managed_config.toml` would outrank `--sandbox`.

## Naming: `docker`

The capability installs and runs the Docker engine inside the microsandbox sandbox, which is not literal
Docker-in-Docker, so the canonical token is **`docker`** everywhere: CLI flag `--docker` (on `build`, `run`, `shell`,
and `build dockerfile`), config key `docker`, env `AGENTS_SANDBOX_DOCKER`, and the Go names `BuildOptions.Docker`,
`options.Docker`, `Config.Docker`/`Config.DockerSource()` (the resolver exposes them through `Resolver.Config()`, since
a Resolver wrapper for the same value would be reachable only from tests),
`RenderDockerfile(a, agentVersion, projectDockerfile []byte, docker options.DockerSetting)`,
`dockerStage`, `injectDockerBlock`, `dockerMergeBlock`, `dockerAdoptionBlock`.
The provenance file `docker-source` already uses this token.

The optional Compose plugin uses the token **`docker-compose`** everywhere: CLI flag `--docker-compose` (on the same
four commands), config key `docker-compose`, env `AGENTS_SANDBOX_DOCKER_COMPOSE`, the Go names
`Config.DockerCompose`/`Config.ComposeSource()`/`Config.ComposeExplicit()`, `viperconfig.ComposeSource`/
`EffectiveComposeSource`, `options.DockerSetting.Compose`/`ComposeExplicit`/`ComposeSource`, and the stage/alias names
`agents-sandbox-buildx` and `agents-sandbox-compose`. There is no `docker-buildx` capability: no marker, flag, config
key, or environment variable. The bundled binary lives at `/opt/agents-sandbox/staged-plugins/docker-buildx` and is
linked at `/usr/libexec/docker/cli-plugins/docker-buildx` when adopted, following Docker's plugin naming; it is never
copied to `/opt/agents-sandbox/bin/docker-buildx`.

The `dind` spelling was removed in 0.8.0: `--dind` is an unknown flag, and the `dind` config key or
`AGENTS_SANDBOX_DIND` environment variable fails the resolution with an error naming `docker` /
`AGENTS_SANDBOX_DOCKER`. The legacy `# agents-sandbox:dind` marker no longer enables the engine and still
warns as a near miss. A final `FROM agents-sandbox/runner-base-dind` is rejected by `render` with an error
naming `agents-sandbox/runner-base-docker` (or `agents-sandbox/runner-base`), not treated as a custom base.

## Storage driver: fuse-overlayfs with a vfs fallback

The kernel cannot back `overlay2` on the microsandbox filesystem (an overlay upper on the guest overlay, and virtiofs,
are both rejected), so the launcher selects a driver the guest supports. `fuse-overlayfs` merges in userspace and
exposes its own FUSE mount, so neither restriction applies, and its copy-on-write layers cut build time and data-root
disk use versus `vfs`'s full copy per layer. To provide it, the embedded managed base (`data/Dockerfile`) installs
`fuse-overlayfs` from apt (the pinned trixie package), which pulls its `libfuse3-4` runtime as a dependency. The `agents-sandbox-docker` stage
installs only the static docker and rootless-extras tarballs into `/opt/agents-sandbox/bin`, because the runner copies
nothing from that stage except its `/opt/agents-sandbox` tree (the plugin binaries come from the separate
`agents-sandbox-buildx`/`agents-sandbox-compose` stages), so a system package installed there would not reach the image.
A custom base must therefore provide `fuse-overlayfs` and `libfuse3` itself, or the probe falls back to `vfs`.

The launcher selects the driver from `detached/dockerd.go` at VM start and never writes `/etc/docker/daemon.json`, so a
user's edits to it are preserved; the engine runs rootless (`## Rootless engine` below) and is pointed at that file with
`--config-file` when it exists. Before choosing a start command it reads the image's `/etc/docker/daemon.json`
through the msb FS API (a read error is fatal; absent or unparseable JSON counts as no entry, and a malformed file is
left for dockerd to reject):

- no `storage-driver` entry → probe the guest (`command -v fuse-overlayfs` plus a usable `/dev/fuse`, run as `dev`
  like the engine; the runtime's guest agent sets the device to `0666`): request `--storage-driver=fuse-overlayfs` when both are
  present, else `--storage-driver=vfs`. A probe transport error falls back to `vfs` rather than failing the VM start.
- `storage-driver` already `vfs` or `fuse-overlayfs` → start **without** the flag, because dockerd rejects a directive
  set both as a flag and in the configuration file even when the values agree (#287). This is the case that broke
  images carrying the `daemon.json` the pre-0.6 runner wrote. The same rule drops `--data-root` when the file sets
  `data-root`.
- any other `storage-driver` → hard error naming the value and both accepted drivers, rather than silently overriding
  the user's file or letting the conflict surface as the 30s readiness timeout.

The old build-time `daemon.json` overwrite is removed; the build-time invariant still holds
(`TestRenderDockerfileDockerStage` asserts no `daemon.json` is written, and
`TestRenderDockerfileManagedBaseInstallsFuseOverlayfs` asserts the managed base carries the driver packages). The
kernel reason `overlay2` fails (an overlay upper on the guest overlay, or on virtiofs, is rejected) and the
fuse-overlayfs spike are recorded on issue #489.

## Rootless engine

The engine runs rootless as `dev`, and `dev` is never added to a `docker` group; the decision, its spike evidence, and
the rejected alternatives are `adr/0002-rootless-docker-engine.md`. The build-time contract:

- The docker stage installs `docker-rootless-extras-<version>.tgz` (rootlesskit, `dockerd-rootless.sh`) next to the
  engine, so no base provides them; a base-provided `dockerd` is run through them too.
- `dockerAdoptionBlock` checks the rootless prerequisites (`newuidmap`, `newgidmap`, `slirp4netns`, `ip`,
  `rootlesskit`, `dockerd-rootless.sh`; presence only, since Fedora grants the id-mapping helpers file capabilities
  rather than setuid) for **every** engine source, at the marker when the body has one and after the user body
  otherwise, and fails the build naming the missing one. There is no rootful fallback. It adds `dev:100000:65536` to
  `/etc/subuid`/`/etc/subgid` only when `dev` has no entry.
- The managed base installs `uidmap`, `slirp4netns`, and `iproute2` (`TestRenderDockerfileManagedBaseInstallsFuseOverlayfs`).

The runtime contract (fixed paths, the `/var/run/docker.sock` symlink, the device permissions, the `dev` launch) is in
`specs/vm/detached-jobs.md`.
