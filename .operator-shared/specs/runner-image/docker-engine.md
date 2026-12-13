---
description: 'Contract for the in-VM Docker engine - the project-Dockerfile marker that enables and positions the docker install, explicit-config precedence and diagnostics, the `docker` naming, fuse-overlayfs storage-driver selection with a vfs fallback, and the rootless prerequisites - and for which guest tools and runtime libraries a runner image''s final stage verifies (`ImageSpec.RuntimeLibs`, `agent.GuestToolRequirer`, `launcherGuestTools`) plus the per-agent `ImageSpec.RunnerCommand` setup.'
read_if: 'Changing the `# agents-sandbox:docker` marker, docker enablement or precedence, the `docker` naming, dockerd storage-driver selection (`fuse-overlayfs`/`vfs`), or the rootless prerequisites; which guest tools or runtime shared libraries the final stage verifies (`ImageSpec.RuntimeLibs`, `agent.GuestToolRequirer`, `launcherGuestTools`), or the `ImageSpec.RunnerCommand` runner-stage setup (`/etc/grok/requirements.toml`); diagnosing docker that stays off, a marker in a heredoc or earlier stage, a storage-driver/`daemon.json` conflict, or a runner image missing fuse-overlayfs, rootless-extras, a guest tool, or a library.'
---

# In-VM Docker engine

## The Dockerfile marker

The heavy docker install lives in the `agents-sandbox-docker` stage. The final-stage `# agents-sandbox:docker` marker
injects a thin `COPY --from=agents-sandbox-docker` plus adopt step at the marker,
so steps after it see `docker`; without a marker that copy+adopt is appended after the body, matching the previous
default. The download itself stays cacheable.

The marker is also an **enable** signal, not only a position. The project
Dockerfile is lexed once into a `parsedProjectDockerfile` (`parseProjectDockerfile`), and
`effectiveDocker(DockerSetting)` is the single decision site over that value: the capability is on
when the final-stage body carries the marker **or** the final stage's base resolves to the
managed `runner-base-docker` reference (`parsedProjectDockerfile.referencesImage`).
Both content signals work for a custom base and a managed base alike. The renderer, the diagnostic
classifier, and the image identity all consume the one parsed value, so the marker position, the
enablement, and the recorded identity cannot disagree. Only the final-stage body is scanned, so a
marker in an earlier stage neither enables nor positions. Markers are read only from top-level
lines, from the same single walk (`dockerfileLineIndices`) that yields the instruction list: a marker
inside a heredoc body — e.g. a `COPY <<EOF` copying a sample Dockerfile — or swallowed by a line
continuation (for example under a file-level `# escape=`, or by the final `FROM`'s own continuation) is
inert for enablement, positioning, and diagnostics, so text the lexer reads as heredoc body or
continuation is never rewritten by the injection.

**Precedence.** Explicit launcher config wins in both directions:
`explicit config/flag/env (either value) > Dockerfile content > off`. "Explicit" is the `docker` source (config
key present, `--docker` changed, or `AGENTS_SANDBOX_DOCKER` non-empty), including a present-but-`false` value, so a
project configured `docker: false` suppresses a content signal rather than having it re-enabled by a marker. This is a
deliberate inversion of the earlier OR: a `runner-base-docker` base no longer beats an explicit `docker: false`.

Among the explicit sources the ranking is one rule, implemented once: `viperconfig.EffectiveDockerSource` over the
`DockerSource` enum ranks the docker flag > env > config. The config/env/`--docker` layers are folded in `NewResolver`
(which owns the viper instance) and the changed `--docker` flag is folded over that resolved config by
`runoptions.ResolveDockerSetting`, which both the run/shell path (`runoptions.Build`) and the build command
(`resolveBuildDockerSetting`) call — so the build path cannot drift from the run path.

**Case.** Enablement is case-sensitive (`dockerMarkerKind` matches the exact token); near-miss detection is deliberately
case-insensitive (`nearMissDockerMarker`) so a case variant is still surfaced and told the exact spelling. The token
`dind` stays in the near-miss rule, so the removed `# agents-sandbox:dind` marker still warns. Typos inside the token
(`dockr`) are not caught.

**Diagnostics.** One pure classifier and one emitter, both in `internal/sandbox/image`
(`DiagnoseDockerfile`/`DockerfileDiagnostics` and `EmitDockerfileDiagnostics`), serve every emission
site: `EnsureImageWithClient` (every ensure, cached reuse included), the dry-run preview, and
`build dockerfile` (through `EmitProjectDockerfileDiagnostics`). The bytes are an explicit input end
to end: `ReadProjectDockerfile` is the single reader, called once at the CLI and run/shell boundary
(`EnsureImage`/`Build`/`PreviewImage`/`RenderProjectDockerfile` take the bytes instead of reaching
for the process-global path). `DiagnoseDockerfile` is a thin wrapper over
`parsedProjectDockerfile.diagnostics`. Messages are the capability line
(`docker: on (project Dockerfile marker)` / `docker: on (project Dockerfile base)`) or the suppression notice
(`docker: off (config); project Dockerfile asks for docker`); the legacy base and marker deprecation warnings; exactly
one ignored-marker message per earlier-stage marker, which replaces that line's deprecation warning; and one near-miss
message per offending line. `build dockerfile` writes every message to stderr, keeping stdout a pasteable Dockerfile.
`RenderDockerfile` stays pure.

## Final-stage verification: guest tools and runtime libraries

The docker **runtime** prerequisite check (`iptables git ps xz`) runs when the docker block is adopted, not in the
install stage: at the `# agents-sandbox:docker` marker when the body has one, so there it sees only what the body
installed above the marker, and otherwise after the whole body. The install stage runs on the tool base, which carries
`curl` and `tar`, so the download imposes no requirement on the user's base; the runtime prerequisites may be
installed above the marker, or anywhere in the body when there is none.

The docker marker's copy is not the only thing the final stage verifies, and these checks are deliberate about where
they sit. After the agent tool-tree copy come, in order, `ImageSpec.RunnerCommand`, `finalizationBlock` (image contract
labels, `dev` as the runtime user, and `/home/dev/.local/bin` on `PATH`), the guest-tool check, the `ImageSpec.RuntimeLibs`
check, and the launcher tools. The checks therefore run after finalization and resolve tools and libraries on the
finalized `PATH`, while `RunnerCommand` runs before it. The runner copies only the agent's tool tree out of the agent
stage, so every other thing the agent's runtime needs from the base is checked here, each failing the build by name:

The agent's **guest runtime tools** are declared per agent (`agent.GuestToolRequirer`, implemented by the daemon profiles)
and rendered into the same final stage after the user body. For `opencode`/`opencode2` they are `curl` only (health probe,
session and worktree calls, notifications) — the runtime-owned detachment job owns process start/stop, so no
`nohup`/`pkill` is required; `pi` and `claude-code` run no daemon
and declare none. The check fails the build naming the tool, so a custom base missing one fails at build time rather than
at the daemon health probe. This is the honest-contract counterpart to #143: the *build's* downloads need no `curl`/`tar`
from the base (they run on the tool base), but a daemon agent's *runtime* still does. Removing the `curl` requirement
altogether — moving the daemon HTTP/SSE calls host-side — is #263.

On top of the agent's tools, the launcher declares its own in-VM tools (`launcherGuestTools`), each with the feature that
needs it, rendered as checks in the same final stage: `curl` for the host opener, which replays a browser-login callback
inside the VM (#273), and `tar` for creating and migrating home volumes, which copies the image's home directory into a
fresh volume and the old volume onto the new one in a throwaway sandbox (`cp -a` cannot copy from a volume: it exposes
the host's `security.selinux` xattr, whose read fails with `ERANGE`, #627).
Both features are available to every agent, so these checks run for the daemonless ones too, and a custom base missing
a tool fails the image build naming it instead of failing when the feature runs. Moving these tools out of the guest is
#263.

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
it. `codex` bakes its launcher defaults (update check off, `danger-full-access`, `/workspace` trusted) into
`/etc/codex/config.toml`, its **lowest** layer, so a snippet, the repository's `.codex/config.toml` (loaded because
`/workspace` is trusted), or a forwarded `--sandbox` still overrides them; passing
them as `-c` instead would force codex into embedded mode, and `managed_config.toml` would outrank `--sandbox`. An agent
that needs none leaves it empty.

## Naming: `docker`

The capability installs and runs the Docker engine inside the microsandbox VM, which is not literal Docker-in-Docker, so
the canonical token is **`docker`** everywhere: CLI flag `--docker` (on `build`, `run`, `shell`, and `build dockerfile`),
config key `docker`, env `AGENTS_SANDBOX_DOCKER`, and the Go names `BuildOptions.Docker`, `options.Docker`,
`Config.Docker`/`Config.DockerSource()` (the resolver exposes them through `Resolver.Config()`, since a Resolver
wrapper for the same value would be reachable only from tests),
`RenderDockerfile(a, agentVersion, projectDockerfile []byte, docker options.DockerSetting)`,
`dockerStage`, `injectDockerBlock`, `dockerMergeBlock`, `dockerAdoptionBlock`.
The provenance file `docker-source` already uses this token.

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
installs only the static docker and rootless-extras tarballs into `/opt/agents-sandbox`, because the runner copies
nothing from that stage except `/opt/agents-sandbox` (`dockerMergeBlock`), so a system package installed there would
not reach the image. A custom base must therefore provide `fuse-overlayfs` and `libfuse3` itself, or the probe falls
back to `vfs`.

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
