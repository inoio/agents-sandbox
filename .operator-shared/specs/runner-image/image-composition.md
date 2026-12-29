---
description: Contract for how the per-project runner Dockerfile is composed into per-tool multistage stages so tool-owned layers (apt tools, node, agent, docker) cache independently of the user body, the base, and each other; includes when the node stage is emitted (agent node dependency), the native vs npm agent install methods, and the `docker` capability token.
read_if: Changing RenderDockerfile/stage composition, image layer caching, build-time CA trust in the tool stages (`build-ca-certificates`/`agents-sandbox-build-ca.crt`/`NODE_EXTRA_CA_CERTS`/`UV_NATIVE_TLS`), which agents need node, agent install methods (native installer vs npm), the `ImageSpec.OwnedToolPaths` tool-tree ownership (`COPY --chown=dev:dev`, the `devUserBlock` `dev`-group guarantee), the `ImageSpec.RunnerCommand` runner-stage setup (`/etc/grok/requirements.toml`), the docker switch or marker, the Dockerfile-content docker enablement, its explicit-config precedence and the docker source precedence (`viperconfig.EffectiveDockerSource`), the unified dockerfile diagnostics, custom-base handling, the node pin/libatomic dependency (node-removal direction), tool install paths (/opt/agents-sandbox), login-shell PATH handling (AGENTS_SANDBOX_IMAGE_PATH, the /etc/profile.d merge script), the dockerd storage driver (fuse-overlayfs with a vfs fallback), or the rootless engine's build-time prerequisites.
---

# Runner image composition and tool-layer caching

Tracking issue: [inoio/agents-sandbox#124](https://github.com/inoio/agents-sandbox/issues/124).

## Problem

The runner image is one flat stage chain: `base → dev user → user body → docker finalize → agent → finalize`. Classic-builder
and BuildKit both key a `RUN` on its parent snapshot plus the instruction, so an edit to the user body invalidates the
node, docker and agent installs that follow it — re-downloading the Node.js tarball, the Docker static binaries, and the
npm agent on every project-Dockerfile edit and on every project with a different body. An agent-version bump must not
re-run the user body, and a user-body edit must not re-run the agent; a linear chain cannot satisfy both.

## Contract

Tool-owned installs run in **earlier multistage stages with fixed parents** and are merged into the runner stage with
`COPY`, so the body's parent no longer depends on them.

Stages (deterministic reserved aliases; managed and custom differ only in the base stage):

```
[earlier user stages]                          # custom only; preserved
FROM debian:trixie-slim AS agents-sandbox-toolbase     # tool-owned; + curl ca-certificates tar, trusts the context CA bundle
FROM agents-sandbox-toolbase AS agents-sandbox-node    # only when the agent requires node
  ARG NODE_VERSION=<nodeVersion>               # node -> /opt/agents-sandbox
FROM <agents-sandbox-node | agents-sandbox-toolbase> AS agents-sandbox-agent
  ARG <AGENT>_VERSION=<resolvedVersion>        # <agent> -> /opt/agents-sandbox
FROM agents-sandbox-toolbase AS agents-sandbox-docker  # only when docker is enabled
  ARG DOCKER_VERSION=<dockerVersion>           # docker -> /opt/agents-sandbox/bin
FROM <baseRoot> AS agents-sandbox-base         # managed: debian:trixie-slim + embedded apt tools; custom: user image
FROM agents-sandbox-base AS runner
  [dev user] [ENV PATH+=/opt/agents-sandbox/bin] [user body]
  COPY --from=agents-sandbox-agent /opt/agents-sandbox ...
  COPY --from=agents-sandbox-docker /opt/agents-sandbox/bin ...  # at the marker when present, else after the body
  [adoption] [finalize]
```

The tool stages build on the tool-owned `agents-sandbox-toolbase` (a pinned `debian:trixie-slim` plus `curl`,
`ca-certificates`, and `tar`), not on the user's base, so a custom base needs neither `curl` nor `tar` inside the image
and the tool layers cache across bases. The tool base is never part of the runner's lineage; the runner still builds on
`agents-sandbox-base` (the managed block or the custom base).

**Build-time CA trust.** A runner-image build inside a TLS-intercepting environment runs its tool stages' HTTPS
downloads through that interception, so the tool base takes a PEM bundle as a build-context file
(`agents-sandbox-build-ca.crt`): the files configured in `build-ca-certificates`, then the CAs the active runtime
publishes (`/.msb/tls/host-cas.pem`, `/.msb/tls/ca.pem`). Discovery reads only those runtime paths; an inherited
`NODE_EXTRA_CA_CERTS` is not a discovery source, so any CA outside the active runtime is an explicit configuration
choice. At build time, a configured path must resolve (symlinks included) outside the host directory bound at
`/workspace` (`git.Identity.BindRoot`); a configured or resolved path inside it is rejected, because it could change
after the operator approved the configuration, and the bytes are read from the resolved path. This is a containment
rule, not a writability proof: an outside worktree's shared git dir and configured read-write mounts are also
agent-reachable and are not checked. A context file keeps the bundle out of the per-variable environment limit. The bundle is empty on a host that
neither intercepts nor configures one, and the tool base's `COPY` always finds the file; the empty case leaves the
block a no-op. The tool base writes it to
`/usr/local/share/ca-certificates/agents-sandbox-build-ca.crt`, rebuilds the system bundle from that directory with
`update-ca-certificates`, and points the runtimes that keep their own store at it (`NODE_EXTRA_CA_CERTS`,
`UV_NATIVE_TLS`). The block is constant in the
rendered Dockerfile, so the content identity stays reproducible; the bundle is host-dependent and is not part of the
identity. The trust lives only in the tool stages, which the runner copies from, so the installed certificate store and
the CA-only env do not reach the final image. The renderer refuses a final `FROM` that builds on a reserved stage, a
final `FROM` that references a build argument (whose value it cannot resolve), and any project-stage `COPY`/`ADD` or
BuildKit `RUN --mount` that names a reserved stage, so the modified store cannot enter the runner through those
routes. The bundle file
is in the same synthetic build context as the project body, so a body that broadly copies the context (`COPY . …`)
also copies the public certificate, though nothing installs or trusts it there. A project Dockerfile body and
`docker run` still need the docker CA recipe.

**Tool-tree ownership handover.** A plain `COPY --from=agents-sandbox-agent /opt/agents-sandbox /opt/agents-sandbox`
preserves the source stage's root ownership, so the runner sets the owner at copy time. An agent that writes into its
own installation at runtime (Hermes keeps its dependency ledger and bytecode markers in its checkout) lists those paths
in `ImageSpec.OwnedToolPaths`. The runner copies `/opt/agents-sandbox/bin` root-owned and each owned path with
`--chown=dev:dev`, so launcher binaries (`bin/hermes`, `bin/docker`, `bin/dockerd`) stay `root:root` and not writable by
`dev`. An agent declaring owned paths places every non-owned file under `bin`. There is no follow-up recursive `chown`:
a chown that rewrites ownership on every file records a second full copy of the tree in its layer diff, so the image
would carry the tree twice — the doubling is a property of the diff, present under every storage driver and in `docker
save`/`msb` import alike. The invariant is that every tool file appears **once** in the runner image: no step rewrites
ownership on the tree after the copy. The helper-ancestor block later nonrecursively returns `/opt/agents-sandbox` and
`/opt/agents-sandbox/libexec` to `root:root`.

`--chown=dev:dev` names the group, so it must always resolve. `devUserBlock` guarantees it for every base by running
`groupadd -f -g "$USER_GID" dev` before the `dev` user guard: a custom base that pre-creates `dev` without a `dev` user
group still gets one, and when `USER_GID` is already taken (macOS `dialout`/20) the group lands on the next free GID and
the name still resolves to it. This matters because the production classic builder (`client.ImageBuild`) fails on an
unresolvable `--chown` group name, where BuildKit silently falls back to the user's primary group. Guaranteeing the group
adds no custom-base requirement — `shadow-utils` is already one (`docs/runner-image.md`) — and the runtime home-volume
helper steps (`PrefillVolume`, `CopyVolume` in `internal/sandbox/volume` call `guesthelper.ChownRecursive` with
`dev:dev`) need the same group: a base that pre-creates a `dev` user without a `dev` group already fails first-run
prefill/migrate, so guaranteeing the group only makes the build and the runtime agree and moves any failure to build
time. Agents that declare no `OwnedToolPaths` get the plain, root-owned copy.

### Pinned versions are rendered into the content

Every tool stage states its pinned version as an `ARG` default in the rendered Dockerfile (node, agent, docker), and
each install `RUN` consumes it. The version is therefore part of the Dockerfile content, so a bump invalidates that
stage's install layer from the `ARG` line — independent of whether the builder folds the version build arg into its
cache key. (The agent version is also still passed as a build arg, and the agent ARG default is the resolved release.)
An empty agent version (e.g. a `build dockerfile` preview without `--agent-version`) renders the ARG without a default.

Resulting cache behaviour:

- Edit the user body → body and the cheap `COPY`/adopt layers re-run; no tool is re-downloaded.
- Bump the agent version → the agent layer re-runs; node, docker and the user body stay cached.
- Toggle docker → the docker stage appears/disappears; node, agent and the user body stay cached.
- Second project with the same base and versions → the tool stages are a full cache hit.
- Managed base → the tool base and the managed base block share one `debian:trixie-slim` layer, so it is pulled once.

## Tool artifact contract

- Every tool is exposed from **`/opt/agents-sandbox/bin`**, which the runner appends to `PATH` (append, so a base-provided
  binary keeps precedence). Node/npm live under `/opt/agents-sandbox`.
- The image records its composed `PATH` in **`AGENTS_SANDBOX_IMAGE_PATH`** and installs
  **`/etc/profile.d/agents-sandbox-path.sh`**. The agent attach and the interactive shell run the `dev` account's login
  shell (resolved from `/etc/passwd`) with `-l`, and
  `/etc/profile` (Debian and most distributions) *resets* `PATH`, discarding the composed `PATH` (the appended
  `/opt/agents-sandbox/bin`, a project `ENV PATH` toolchain, base sbin dirs). `/etc/profile` sources `/etc/profile.d/*.sh`
  after the reset, so the script re-appends any missing `AGENTS_SANDBOX_IMAGE_PATH` entry; existing entries keep their
  position and nothing is duplicated. This **supersedes** the earlier `/usr/local/bin` symlink stopgap (removed): the merge
  restores the full composed `PATH` rather than only the tool binaries, with precedence governed by image `PATH` order. See
  [login-shell-path.md](login-shell-path.md).
- The build context is the rendered Dockerfile plus a set of **build-context files** (`buildContextFiles()`), each
  installed by an invariant `COPY` in the final stage. The list is the single source of truth for both the context tar
  and `computeDockerfileID`, which hashes every file's name, mode, and content alongside the rendered Dockerfile and the
  agent version — so adding a file both ships it and invalidates an existing image. The files are
  `/etc/profile.d/agents-sandbox-path.sh` (mode 644), **`/usr/local/bin/msb-trust`** (mode 755: the executable bit
  travels in the context entry rather than a `chmod` `RUN`), and its license at
  **`/usr/share/licenses/msb-trust/LICENSE`** (mode 644), which Apache-2.0 section 4(a) requires to travel with the
  vendored helper (see [ca-trust-helper.md](ca-trust-helper.md)), and the in-VM **`/usr/local/bin/xdg-open`** opener
  shim (mode 755, from `hostOpenerShimAsset`/`hostOpenerShimScript()`), installed by `hostOpenerBlock()` with the
  `x-www-browser`/`sensible-browser` aliases and `BROWSER=xdg-open` set (#273; see
  [agent-link-opening.md](../../guides/agent-link-opening.md)).
- `ImageSpec.InstallCommand` is responsible for landing the agent in that prefix: npm agents (pi) use
  `npm install -g --prefix /opt/agents-sandbox <pkg>@$VERSION`; every other agent copies the binary produced by its
  upstream installer to `/opt/agents-sandbox/bin` (opencode v1 and opencode2 copy the native installer's binary;
  claude-code copies its launcher with `cp -L` because the launcher is a symlink into a versions directory). The agent
  stage must `mkdir -p /opt/agents-sandbox/bin` itself so the `COPY` source always exists, independent of the node
  stage.
- Every tool is installed into `/opt` unconditionally: the tool stages build on the tool base, which carries no tool, so
  there is nothing to probe at install time. Whether the base already provides a tool is decided after the user body by the
  adoption step's provenance files, and the runner's `PATH` (base entries first) keeps a base-provided tool winning. npm
  agents install into `/opt` using the node the node stage provides.

## Node dependency

The node stage exists to install/run npm-based agents.

- The `agents-sandbox-node` stage is emitted only for agents whose `ImageSpec.RequiresNode` is true. Today only `pi`
  sets it: its published package is a `#!/usr/bin/env node` bundle installed through npm, so it needs node at install and
  at runtime. opencode v1, opencode2, and claude-code ship self-contained native binaries and need neither node nor npm;
  opencode v1 is a native Bun binary.
- When the node stage is emitted, `agents-sandbox-agent` starts from it; otherwise it starts from
  `agents-sandbox-toolbase`.
- Version pinning and resolution are unaffected: the pinned version is still passed to the upstream installer (npm
  dependency specifier, opencode `--version`, or claude positional version), still travels as a build `ARG` referenced by
  the install `RUN`, and is still folded into the `dockerfile-id`. Agent version discovery stays a host-side HTTP query
  (npm registry / pi.dev); it never runs in the image.
- Keep the pin **below v25**; it sits on the **v24 LTS line (`v24.24.0`)**. Node v25 and v26 official tarballs carry a
  hard `DT_NEEDED` on `libatomic.so.1`, which most custom bases do not provide (the managed base did not either before it
  gained `libatomic1` for hermes), so on such a base the npm agent's install `RUN` (which invokes `node` via npm's shebang) failed the build, and a native-agent image
  left a `node`/`npx` that could not start ([#132](https://github.com/inoio/agents-sandbox/issues/132)). v24 has no
  libatomic dependency on x86_64 or arm64. There is **no solution yet for custom bases** that need node >= 25. Every npm
  agent satisfies v24 (`pi` `>=22.19.0`, `claude-code` `>=22.0.0`; `opencode2` unconstrained) — the earlier `v22.14.0`
  pin failed only because it was below pi's `>=22.19.0`.
- Regression guard: `TestRenderDockerfileNodeAgentNodeRuns` (integration) builds an npm agent on the managed base and on
  a libatomic-free custom base (`debian:trixie-slim`, whose lack of `libatomic.so.1` the test asserts first) and runs
  `node --version`/`npm --version` in each image; the custom case is the one that guards the pin now that the managed base
  carries `libatomic1`, and `TestRenderDockerfileBuildsEveryAgent` (integration) builds and runs
  every profile — including the npm agent `pi`, whose version probe executes its node bundle — on the managed and a custom
  non-Debian base; a suite that built only the native `opencode` could not catch a broken node. A future pin that
  reintroduces libatomic fails the libatomic-free case; accepting it would make `libatomic` a documented custom-base
  requirement for every node agent, not only hermes.
- Direction: don't depend on node where possible, for image size/build speed
  ([#133](https://github.com/inoio/agents-sandbox/issues/133)). opencode v1, opencode2, and claude-code each ship a native
  installer (`curl | bash`) needing no node at install or runtime; **pi still needs node** (its installer calls
  `npm install`, its node-bootstrap path is interactive, and its package is a `#!/usr/bin/env node` bundle). Native
  binaries embed Bun, not node, so JS-based LSP servers launched via `node`/`npx` need another route; agents-sandbox does
  not ship node to serve them.

## User-provided detection and provenance

Detection ("leave alone if the base already provides node/agent/dockerd") and the
`agent-source`/`docker-source` provenance files are resolved in the **adoption step after the user body**. The install
stages do not probe the base: they build on the tool base, which cannot see it, so they always install into `/opt`. Because
the runner's `PATH` prefers base binaries, `command -v` in the adoption step still sees a base-provided tool, and the
tool's copy is left unused. `user-provided` provenance semantics are unchanged. This relies on `PATH` order, so a
base-provided tool must live **outside** `/opt/agents-sandbox` (the tool-owned prefix): the runner's tool `COPY` merges
into that tree and overwrites any same-named file a base placed inside it, which `PATH` precedence cannot protect.

## Docker marker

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

The docker **runtime** prerequisite check (`iptables git ps xz`) lives in the adoption block in the final stage, not in
the install stage. The install stage runs on the tool base, which carries `curl` and `tar`, so the download imposes no
requirement on the user's base; the runtime prerequisites may be installed in the body or an earlier project stage.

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

## Naming: `docker` (renamed from `dind`)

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

## Managed base: git from trixie-backports

Host git 2.48 and later records `extensions.relativeWorktrees` when it adds a worktree with relative paths, which the
bare-worktrees recipe requires, and git before 2.48 refuses any repository carrying that extension. The managed base
therefore installs git from `trixie-backports` rather than trixie's 2.47, so git works in the VM on such a checkout
(#1066; `TestRenderDockerfileManagedBaseInstallsGitFromBackports`, and the `worktree-session` journey's host-worktree
part on a real VM). Backports carry no Debian security advisories; that is accepted for the guest's git. A custom base
must provide git 2.48 or later itself for that layout.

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
  rather than setuid) for **every** engine source, after the user body,
  and fails the build naming the missing one. There is no rootful fallback. It adds `dev:100000:65536` to
  `/etc/subuid`/`/etc/subgid` only when `dev` has no entry.
- The managed base installs `uidmap`, `slirp4netns`, and `iproute2` (`TestRenderDockerfileManagedBaseInstallsFuseOverlayfs`).

The runtime contract (fixed paths, the `/var/run/docker.sock` symlink, the device permissions, the `dev` launch) is in
`specs/vm/detached-jobs.md`.

## Invariants

- Stage aliases are deterministic and reserved (`agents-sandbox-base|toolbase|node|agent|docker|runner`); a user Dockerfile
  declaring one is a hard error, and the `node` alias stays reserved even when no node stage is emitted. They must not
  contain a random uuid/hash — the `dockerfile-id` is a content hash of the rendered Dockerfile, and nondeterminism would
  defeat the skip-build check in `specs/runner-image/image-build.md`.
- `baseImageRef`/`resolveBaseDigest` resolve the `agents-sandbox-base` stage's underlying image (the embedded
  `debian:trixie-slim` for managed, the user's image for custom), never the `runner` stage alias or the tool base.
- `resolveBaseDigest` waits on the pull stream (moby `ImagePullResponse.Wait`) and routes a failed pull — the call error
  and a registry failure delivered inside the stream alike — through the build-failure classifier, so an unpullable
  base reports the classified base-image error with its troubleshooting link, not a misleading post-pull inspect
  failure (#425).
- `BuildOptions.Force`, `NoCache`, and the `dockerfile-id` skip-build contract are unchanged.
- The body still runs without node/agent/docker available (they are `COPY`ed after it), preserving prior ordering.
- The project Dockerfile is scanned for stage headers by a dependency-free walker aligned with BuildKit's
  `frontend/dockerfile/parser`: instruction keywords match case-insensitively (`FROMAGE` is not `FROM`), a line's
  trailing whitespace is trimmed (CRLF is handled), and blank lines, comments, continuation lines (honoring a
  leading `# escape=` directive), and heredoc bodies are skipped. Only `RUN`/`COPY`/`ADD`/`ONBUILD` may declare a
  heredoc; the operator is recognised per whitespace/quoted token with BuildKit's `^(\d*)<<(-?)\s*([^<]*)$`, so
  `$((1<<2))`, a quoted operator (`"<<EOF"`), and a glued operator (`cat<<EOF`) are not heredocs. Words are split the
  way BuildKit's heredoc scan does, with quotes and escapes kept raw and a backslash as the escape token regardless of a
  `# escape=` directive: inside a double-quoted run a backslash escapes only `"`, `$`, or `\`, so an escaped quote does
  not close the run and cannot expose a phantom delimiter (`"a \" <<EOF"` declares nothing), while outside quotes an
  escaped quote stays literal. An unterminated quote yields no heredocs, mirroring BuildKit's lexer error that its
  heredoc caller ignores. Continued lines are joined with the continuation escape dropped, and a delimiter word is
  unquoted the way BuildKit's shell lexer does — a quote inside a differently quoted run stays literal (`<<'E"OF'`
  names `E"OF`) — so neither a delimiter glued to a continuation escape nor such inner quoting hides a later stage.

## Integration-test cache

The `integration` docker-build tests rely on the **classic builder's** layer cache (they use `client.ImageBuild`, whose
cache is separate from BuildKit's) and must not prune it. `ImageRemove` with `PruneChildren: true` selects Docker's
"prune" default, which also deletes the untagged parent images that *are* the cache. Cleanup therefore removes the test
tag with `PruneChildren: false` (the `removeTestImage` helper). With pruning, every subtest — and every
`make test-integration` rerun — re-ran the node/agent/docker installs (the uncached managed composition costs ~13s);
without it, later builds reuse those layers (~0.2s).

A docker-build integration test must not assert that a layer **missed** the cache. The classic builder's untagged
intermediate layers persist across runs and even survive `ImageRemove`, so a "the install must re-run" assertion passes
only on a cold cache and fails on every rerun once the layer is primed (this made
`TestRenderDockerfileAgentVersionRebuildsInstall` fail from the second run onward). Assert the built **outcome** instead —
e.g. the agent version the built image reports via its `VersionProvider` — which is stable across runs and still catches
a render that fails to fold the version into the agent stage (it would reuse the previous release's layer and report the
old version).

The docker client exposes no daemon-wide image prune. `go test ./...` runs the `docker` and `image` integration
binaries **in parallel** against one daemon, and a prune would delete the dangling cache images the image tests are
actively reusing (plus a developer's unrelated dangling images and build cache), so a reuse test removes only the
image it created. The launcher's own docker-image reclamation removes enumerated candidates one by one, never by
prune; see [lifecycle](../vm/lifecycle.md).

## Non-goals

- No separately persisted/tagged toolchain image (the intermediate stages are the cache).
- No BuildKit cache mounts / `docker buildx` migration.
