---
description: 'Contract for how the per-project runner Dockerfile is composed into per-tool multistage stages so tool-owned layers (apt tools, guest helper, node, agent, docker, buildx, compose) cache independently of the user body, the base, and each other; includes the `agents-sandbox-guest` helper stage, `http`/`sse`/`disk`/`open`/`resolve` and filesystem verbs (including `http --unix-socket` and `--json-array-count` for the Docker API probes), exit codes, and `guesthelper` seam, when the node/buildx/compose stages are emitted, the native vs npm agent install methods, and the `docker` capability token.'
read_if: 'Changing RenderDockerfile/stage composition, image layer caching, the `agents-sandbox-guest` helper stage, embedded-source build-context entries, `http`/`sse`/`disk`/`open`/`resolve` or filesystem verbs or `http --unix-socket`/`--json-array-count`, exit codes, `guest.HTTPRequest`/`guesthelper` (`Do`/`OpenStream`, `Chmod`/`Chown`/`ChownRecursive`/`MkdirAll`/`SymlinkReplace`), build-time CA trust in the tool stages (`build-ca-certificates`/`agents-sandbox-build-ca.crt`/`NODE_EXTRA_CA_CERTS`/`UV_NATIVE_TLS`), which agents need node, agent install methods (native installer vs npm), the `ImageSpec.OwnedToolPaths` tool-tree ownership (`COPY --chown=dev:dev`, the `devUserBlock` `dev`-group guarantee), the system files `hookBlock` copies (`/etc/grok/requirements.toml`), custom-base handling, the node pin/libatomic dependency (node-removal direction), tool install paths (/opt/agents-sandbox), or login-shell PATH handling (AGENTS_SANDBOX_IMAGE_PATH, the /etc/profile.d merge script); [docker-engine.md](docker-engine.md) owns the in-VM Docker engine, the buildx/Compose plugin stages and adoption, and the final-stage launcher tool, runtime library checks.'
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
FROM agents-sandbox-toolbase AS agents-sandbox-node    # agent requires node, or a node marker (see node stage below)
  ARG NODE_VERSION=<nodeVersion>               # node -> /opt/agents-sandbox
FROM <agents-sandbox-node | agents-sandbox-toolbase> AS agents-sandbox-agent
  ARG <AGENT>_VERSION=<resolvedVersion>        # <agent> -> /opt/agents-sandbox; node agents' parents above, native agents always build on the tool base even when a node marker emits the node stage
FROM agents-sandbox-toolbase AS agents-sandbox-docker  # only when docker is enabled
  ARG DOCKER_VERSION=<dockerVersion>           # docker -> /opt/agents-sandbox/bin
FROM agents-sandbox-toolbase AS agents-sandbox-buildx  # only when docker is enabled
  ARG BUILDX_VERSION=<buildxVersion>           # docker-buildx -> /opt/agents-sandbox/staged-plugins
FROM agents-sandbox-toolbase AS agents-sandbox-compose # only when docker-compose is enabled
  ARG COMPOSE_VERSION=<composeVersion>         # docker-compose -> /opt/agents-sandbox/staged-plugins
FROM agents-sandbox-toolbase AS agents-sandbox-guest   # always; Go 1.27.5, CGO_ENABLED=0
  ARG GUEST_HELPER_GO_VERSION=<goVersion>      # agents-sandbox-guest -> /out/agents-sandbox-guest
FROM <baseRoot> AS agents-sandbox-base         # managed: debian:trixie-slim + embedded apt tools; custom: user image
FROM agents-sandbox-base AS runner
  [dev user] [ENV PATH+=/opt/agents-sandbox/bin] [user body]
  COPY --from=agents-sandbox-agent /opt/agents-sandbox ...
  COPY --from=agents-sandbox-guest /out/agents-sandbox-guest /opt/agents-sandbox/libexec/agents-sandbox-guest
  COPY --from=agents-sandbox-docker /opt/agents-sandbox ...  # at the first marker when present, else after the body
  COPY --from=agents-sandbox-buildx /opt/agents-sandbox/staged-plugins/docker-buildx ...
  COPY --from=agents-sandbox-compose /opt/agents-sandbox/staged-plugins/docker-compose ...  # compose only
  [plugin link] [adoption] [reporting hooks] [finalize] [runtime library checks] [launcher tool checks]
```

The final-stage checks are the runner's contract with the base. The agent's runtime shared libraries (`ImageSpec.RuntimeLibs`) and the launcher's own in-VM tools
(`launcherGuestTools`: `tar` and `sh` on `PATH`, plus the `/bin/sh` path floor) run after the finalize
block, so they resolve on the
finalized `PATH`. `docker-engine.md` owns what each one verifies.

The tool stages build on the tool-owned `agents-sandbox-toolbase` (a pinned `debian:trixie-slim` plus `curl`,
`ca-certificates`, and `tar`), not on the user's base, so a custom base needs no `curl` or `tar` to build those tool
layers and the tool layers cache across bases. The final image still requires `tar` for home-volume creation and
migration (`launcherToolsBlock`), while no custom base needs `curl`, `df`, `chmod`, `chown`, `mkdir`, or `ln` for
launcher HTTP, disk-probe, filesystem calls, and link opening: the `agents-sandbox-guest` stage supplies the helper.
`mkdir` remains a runtime dependency only of Chrome NSS initialization. The tool base is never part of the runner's
lineage; the runner still builds on `agents-sandbox-base` (the managed block or the custom base).

**Guest helper.** The always-emitted `agents-sandbox-guest` stage builds the `guestcmd` sources on the tool base with
`ARG GUEST_HELPER_GO_VERSION` (pinned to the repo's Go version) and
`CGO_ENABLED=0 GOOS=linux GOTOOLCHAIN=local GOPROXY=off GOFLAGS=-tags=gueststandalone`, writing the static binary to
`/out/agents-sandbox-guest`; it generates a `go.mod` in place (`module agents-sandbox-guest`) because the helper is a
standalone module that imports only the standard library, its own packages, and the embedded shared `homemanifest`
package (under `guestcmd/homemanifest`, imported as `agents-sandbox-guest/homemanifest`). The toolchain install is a separate
`RUN` layer from the source `COPY`/compile, so a source edit re-runs only the compile step. The runner copies only that
binary to `/opt/agents-sandbox/libexec/agents-sandbox-guest`, which the host launches by absolute path (never through a
shell or PATH), so the helper runs on any custom base without `curl`, `df`, `chmod`, `chown`, `mkdir`, or `ln` for the
launcher's operations. After the user body and helper copy, the runner enforces the helper's root-owned, dev-unwritable
ancestor chain: `/`, `/opt`, `/opt/agents-sandbox`, and `/opt/agents-sandbox/libexec` must be real directories, and the
block chowns them to `root:root`, clears their group/other write bits, and adds execute bits for dev traversal while
preserving the rest of each mode (so restrictive custom-base directories stay restrictive but traversable) through the
helper's own `chown`/`chmod` verbs, so a base without coreutils still works; a symlinked or non-directory ancestor fails
the build. The helper leaf must be a regular file (not a symlink) and is set `root:root` `0755`. The helper's production `.go` sources are embedded as
build-context entries under `guestcmd/` (test files excluded); editing a source changes the `dockerfile-id`.

**Build-time CA trust.** A runner-image build inside a TLS-intercepting environment runs its tool stages' HTTPS
downloads through that interception, so the tool base takes a PEM bundle as a build-context file
(`agents-sandbox-build-ca.crt`): the files configured in `build-ca-certificates`, then the CAs the active runtime
publishes (`/.msb/tls/host-cas.pem`, `/.msb/tls/ca.pem`). Discovery reads only those runtime paths; an inherited
`NODE_EXTRA_CA_CERTS` is not a discovery source, so any CA outside the active runtime is an explicit configuration
choice. At build time, a configured path must resolve (symlinks included) outside the host directory bound at
`/workspace` (`git.Identity.BindRoot`); a configured or resolved path inside it is rejected, because it could change
after the operator approved the configuration, and the bytes are read from the resolved path. This is a containment
rule, not a writability proof: configured read-write mounts are also agent-reachable and are not checked. A context file keeps the bundle out of the per-variable environment limit. The bundle is empty on a host that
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

Every tool stage states its pinned version as an `ARG` default in the rendered Dockerfile (node `NODE_VERSION`, agent
`<AGENT>_VERSION`, docker `DOCKER_VERSION`, buildx `BUILDX_VERSION`, compose `COMPOSE_VERSION`, and the always-emitted
guest helper stage's `GUEST_HELPER_GO_VERSION`), and each install `RUN` consumes it. The version is therefore part of the
Dockerfile content, so a bump invalidates that stage's install layer from the `ARG` line — independent of whether the
builder folds the version build arg into its cache key. (The agent version is also still passed as a build arg, and the agent ARG default is the
resolved release.)
An empty agent version (e.g. a `build dockerfile` preview without `--agent-version`) renders the ARG without a default.

Resulting cache behaviour:

- Edit the user body → body and the cheap `COPY`/adopt layers re-run; no tool is re-downloaded.
- Bump the agent version → the agent layer re-runs; node, docker and the user body stay cached.
- Toggle docker → the docker and buildx stages appear/disappear; node, agent and the user body stay cached.
- Toggle docker-compose → only the compose stage appears/disappears; docker, buildx, node, agent and the user body stay
  cached.
- Bump docker, buildx, or compose independently → only that tool's stage re-runs.
- Bump the guest helper's Go version → only the guest stage re-runs; node, agent, docker and the user body stay cached.
- Second project with the same base and versions → the tool stages are a full cache hit.
- Managed base → the tool base and the managed base block share one `debian:trixie-slim` layer, so it is pulled once.

## Tool artifact contract

- Every tool is exposed from **`/opt/agents-sandbox/bin`**, which the runner appends to `PATH` (append, so a base-provided
  binary keeps precedence). Node/npm live under `/opt/agents-sandbox`. The static `agents-sandbox-guest` helper lives at
  `/opt/agents-sandbox/libexec/agents-sandbox-guest` but is invoked by absolute path, not through `PATH`; the
  host-opener shim names under `/usr/local/bin` symlink to it, so agents reach its `open` verb through those names. The
  buildx and
  optional Compose plugin binaries are the exception to the `/opt/agents-sandbox/bin` location: they live at stable
  paths under
  `/opt/agents-sandbox/staged-plugins`, are copied there once, and when no working base- or user-provided plugin exists
  at the system plugin path are discovered through symlinks in `/usr/libexec/docker/cli-plugins` that point directly at
  those stable paths; probes isolate `DOCKER_CONFIG` so a home-local plugin does not suppress the link. Their stage,
  linking, and adoption contract is in [docker-engine.md](docker-engine.md).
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
  consumed by an invariant `COPY` in the stage that installs it: the final stage copies the runner-installed assets,
  while the `agents-sandbox-guest` stage copies the embedded `guestcmd/*.go` sources. The list is the single source of
  truth for both the context tar and `computeDockerfileID`, which hashes every file's name, mode, and content alongside
  the rendered Dockerfile and the agent version — so adding a file both ships it and invalidates an existing image. The
  final-stage files are `/etc/profile.d/agents-sandbox-path.sh` (mode 644), **`/usr/local/bin/msb-trust`** (mode 755:
  the executable bit travels in the context entry rather than a `chmod` `RUN`), and its license at
  **`/usr/share/licenses/msb-trust/LICENSE`** (mode 644), which Apache-2.0 section 4(a) requires to travel with the
  vendored helper (see [ca-trust-helper.md](ca-trust-helper.md)). The embedded **`guestcmd/*.go`** production sources
  (mode 644) are copied into the `agents-sandbox-guest` stage (`COPY guestcmd /src/guestcmd`), not the final runner
  stage. The host-opener shim names are not build-context files: `hostOpenerBlock()` in the final stage creates
  **`/usr/local/bin/xdg-open`**, `x-www-browser`, and `sensible-browser` as symlinks to the installed guest helper and
  sets `BROWSER=xdg-open` (#273; see [agent-link-opening.md](../../guides/agent-link-opening.md)).
- `ImageSpec.InstallCommand` is responsible for landing the agent in that prefix: npm agents (pi) use
  `npm install -g --prefix /opt/agents-sandbox <pkg>@$VERSION`; every other agent copies the binary produced by its
  upstream installer to `/opt/agents-sandbox/bin` (opencode2 copies the native installer's binary to
  `/opt/agents-sandbox/bin/opencode2` and symlinks `/opt/agents-sandbox/bin/opencode` to it; claude-code copies its
  launcher with `cp -L` because the launcher is a symlink into a versions directory). The agent
  stage must `mkdir -p /opt/agents-sandbox/bin` itself so the `COPY` source always exists, independent of the node
  stage.
- Every tool is installed into `/opt` unconditionally: the tool stages build on the tool base, which carries no tool, so
  there is nothing to probe at install time. Whether the base already provides a tool is decided after the user body by the
  adoption step's provenance files, and the runner's `PATH` (base entries first) keeps a base-provided tool winning. npm
  agents install into `/opt` using the node the node stage provides.

## Guest helper contract

The helper is the single guest-side command surface for the launcher. It is one multi-verb binary at
`/opt/agents-sandbox/libexec/agents-sandbox-guest` (mode `0755`, root-owned under a root-owned, dev-unwritable,
dev-traversable ancestor chain, no setuid/capabilities), invoked as
`agents-sandbox-guest <verb> [flags] [arguments...]` by absolute path through `msb.Exec`/`msb.ExecStream`, never through a
shell or `PATH`. It never invokes `sh`, expands globs or variables, or resolves another executable by `PATH`; request
bodies arrive on stdin. It runs as the invoking user (`dev` normally; root only for verbs that require it). Missing or
unknown verbs exit `2` with the usage line on stderr; `--help` prints the verb's flag usage on stderr; bad flags exit
`2` with the flag error, the verb's flag usage, and `invalid request` on stderr; malformed requests exit `2` with only
`invalid request` on stderr. Stdout carries only the verb's response bytes/output; stderr carries only a short
diagnostic or flag usage (no verbose logging or request/response dumps). The `open` verb and the shim-name invocation
are the exception to the generic helper usage/exit contract: they preserve the xdg-open shim's own public contract
described below.

The filesystem verbs are direct argv with fixed diagnostics: `chmod <octal-mode|go-w|a+x> <path>...` (`octal-mode` accepts
`0000` through `0777` only, not special-bit modes such as `4755`; `go-w` clears the
group/other write bits and `a+x` adds the owner/group/other execute bits, both preserving the remaining mode bits including
setuid, setgid, and sticky), `chown
[--recursive] <user:group> <path>...`, `mkdir <path>...` (parents included, existing directories tolerated), and `ln
<target> <link>` (replacing an existing non-directory link or file; refusing a directory). Owner resolution accepts
numeric ids up to `4294967294` or names whose looked-up ids are in that range (the all-ones `4294967295` is rejected).
Non-recursive chown follows directory symlinks to change the target; recursive chown walks real directories through
pinned descriptors without following symlinks, so it preserves directory identity and works beyond `PATH_MAX`. Failures
exit `1` with a sanitized diagnostic (`<verb> failed` plus a short permission/not-found/directory cause, never the path).
The host seam `guesthelper` runs them with `ExecRequest{User: guest.RootUser}`: `Chmod` groups paths by mode in
provisioning, `ChownRecursive` owns provisioned paths and copied home volumes, `Chown` owns rootless-Docker directories,
`MkdirAll` and `SymlinkReplace` prepare them, and the rendered Dockerfile uses the same verbs (the installed helper at
the protected path, copied and ancestor-hardened before the Docker merge block's dev probes and again after the user
body for agent adoption and host-opener links) so a custom base needs no `chmod`, `chown`, `mkdir`, or `ln` for the
runner's setup. The `open` verb needs no shell or guest coreutils for its spool directory, and `msb-trust chrome` runs
`mkdir -p` when it creates a Chrome NSS store. The `resolve` verb is the provisioning path resolution: absolute paths
NUL-delimited on stdin, one canonical location and one redirecting symlink per path NUL-delimited on stdout in input
order (reprovision sends them with `ExecRequest{User: guest.RootUser}` and wraps a usage exit — a helper predating the
verb — as `ErrHelperOutdated` for setup to stop the launch with recreation guidance). The resolution walks each path's
components through `Readlink`: a dangling target resolves to where the link points, likewise a tail the kernel cannot
reach through a regular file (`ENOTDIR`), a chain stops at its 40-redirect
bound, and only a path that cannot be probed at all exits `1` with `resolve failed: <cause>`; arguments, a non-absolute
or empty path, and any other malformed stdin are `invalid request` failures of the same exit. The installed helper lives
in the tool root's `libexec` directory, outside the agent-owned tool subtrees; the rendered runner chowns every helper
ancestor (including `/opt/agents-sandbox` and `/opt/agents-sandbox/libexec`) to `root:root`, clears its group/other write
bits, and adds execute bits for dev traversal while preserving its remaining mode bits after the user body, verifies the
helper leaf is a regular file, and sets it `root:root` `0755`; the helper cannot be replaced by the runtime user.

**Pre-helper retained images.** Only released images are supported as retained images; the helper has never shipped at
an earlier path in a release, so an image built from an unreleased snapshot with the helper at
`/opt/agents-sandbox/bin/agents-sandbox-guest` is not covered and must be rebuilt. An explicit `--no-rebuild` that
selects a pre-helper current image is rejected before home prefill or VM work with rebuild guidance instead of silently
overriding the flag. A VM retained across an upgrade keeps an image without the helper; provisioning probes the VM's
helper path before removing or writing any config, so a retained pre-helper VM stops with recreation guidance rather
than leaving partially provisioned files behind. A running VM whose image carries the helper but predates the
`resolve` verb fails provisioning's resolution with the same `ErrHelperOutdated` stop (nothing is written), and a
recreated VM adopts the current image's verb.
Every image built before the helper verified `curl` in its final stage, so the host
seam keeps those VMs working: `guesthelper.Do`/`OpenStream` try the helper first, and when the helper fails to start and
`FS().Exists(guest.HelperPath)` reports it absent, they run the equivalent direct-argv `curl` request through
`sb.Exec`/`sb.ExecStream`. The fallback preserves the request method (explicitly emitting `--request` with GET as the
default so a body never changes an empty method to POST), sorted headers, stdin body, timeout, include/raw framing,
unbuffered streaming, `--unix-socket` for Unix-socket requests, and literal URLs (`--globoff`); a `JSONArrayCount`
request refuses the fallback with `ErrFailed` rather than moving a full JSON array to the host (the best-effort
warning stays silent on a pre-helper image); fail-on-status rejects every non-2xx response by also capturing
`curl`'s final status with `--write-out` (curl `--fail` alone stops at >=400), and fails closed as `ErrFailed` when the
status marker is missing (the `%{stderr}` write-out destination requires curl 7.63+, so an older curl cannot silently
accept a 3xx). The SSE fallback passes `--include` and wraps the stream so it reads the final HTTP status line
(skipping interim 1xx response blocks other than 101 Switching Protocols, and bounding buffered headers to 10 MiB)
before forwarding any body, rejecting every non-2xx with `ErrHTTPStatus` just as the helper's `sse` verb does. Curl exit codes
map to the same sentinel errors (6/7 connect, 28 timeout, 22 HTTP status). No curl stderr or status marker is exposed in
errors, so URLs and credentials stay out. The filesystem check runs only after a helper error — a `Do` exec error or exit
127, or an `OpenStream` start error, `ExecEventFailed`, or any nonzero stream exit — never on the success path, and a
check error does not trigger fallback; fallback runs only when the check confirms the helper file is absent, so current
images never invoke `curl`. `OpenStream` swaps to `curl` when the helper stream reports a failed start
(`ExecEventFailed`, or any nonzero `ExecEvent` exit such as 127) and the helper file is absent. The filesystem seam has
no legacy command fallback: when the helper is missing after an exec error or exit `127`, it returns a clear
helper-missing error telling the user to rebuild the runner image, so a retained pre-helper image fails filesystem setup
(home provisioning, rootless Docker preparation, home-volume copies) instead of executing guest `chmod`/`chown`/
`mkdir`/`ln`. The disk probe has no legacy fallback either: `pressure.DiskProbeCommand` invokes the `disk` verb by
absolute path, so a pre-helper retained image's best-effort probe fails and disk-pressure offers stay off until the
image is rebuilt.

**Deprecated: pre-helper retained-image compatibility.** The `curl` HTTP/SSE fallback for pre-helper retained images is
deprecated and eligible for removal in 0.10.0. It exists only so images built before the helper keep HTTP and SSE calls
working without a rebuild; current-image code paths must not depend on it, and retained pre-helper images need a rebuild
for filesystem setup and the disk probe. Because a pre-helper image cannot complete helper-backed setup before a
background task starts, the image disposition does not offer background or skip for such a stale image and rebuilds now.

**Guest-helper capability label.** A rendered runner image carries
`org.agents-sandbox.guest-helper=filesystem-unix-socket-json-array-count-home-manifest`; the image disposition reads the label to
decide whether a stale current image may be kept. Images without the label, or carrying an earlier value whose helper
lacks the required capabilities (such as `filesystem`, which rejects `--unix-socket`), are incompatible: normally they
force the synchronous rebuild described above, and under `--no-rebuild` their reuse is rejected with rebuild guidance.

**Source boundary.** The helper is a standalone `package main` under
`internal/sandbox/image/guestcmd`, built in the image stage with `-tags=gueststandalone` against a generated
`go.mod` (`module agents-sandbox-guest`) and compiled by the repo module without that tag for host tests. The
build-tag bridge (`home_bridge_guest.go` imports `agents-sandbox-guest/homemanifest`; `home_bridge_repo.go` imports
`github.com/inoio/agents-sandbox/internal/sandbox/image/guestcmd/homemanifest`) selects the embedded shared source
rather than a module dependency; the shared `homemanifest` package is stdlib-only. The rest of the helper is split by
responsibility: `main.go` dispatch including the shim names, `http.go`, `sse.go`, `disk.go`, `open.go`,
the resolution verb in `resolve.go`, `home_manifest.go`/`home_merge.go` for the `home-manifest` and `home-merge` verbs, and the filesystem verbs in `fs.go`
with the Linux descriptor traversal in `fs_linux.go`. A boundary test fails if a production file gains an import
outside the standard library, the shared `homemanifest` package, and the guest module's own packages. No prebuilt helper
binary is generated or checked in. It ships the `http`, `sse`, `disk`, `open`, `resolve`, `home-manifest`, `home-merge`, `chmod`, `chown`, `mkdir`, and `ln` verbs.

**`open` verb and the `xdg-open` shim.** Invoking the helper under `xdg-open`, `x-www-browser`, or `sensible-browser`
dispatches to `open`, and `agents-sandbox-guest open` exposes the same behavior explicitly. It preserves the historical
shim's public contract with xdg-open exit codes: one URL argument; `--version` prints `<name> (agents-sandbox host
opener shim)` and exits 0; `--help`/`--manual` prints `usage: <name> URL (opens URL on the host through
agents-sandbox)` to stderr and exits 1; wrong arity or a target over `MaxTargetBytes` (8192) exits 1; no launcher
answer exits 3; a refused or failed open exits 4. The spool defaults to
`/home/dev/.local/state/agents-sandbox/open` (the host watcher's `opener.SpoolRelativePath`), overridable through
`AGENTS_SANDBOX_OPEN_SPOOL`; `AGENTS_SANDBOX_OPEN_TIMEOUT_TENTHS` defaults to 80 tenths of a second. The helper
implements the spool protocol itself with the standard library: create the spool directory, generate a 12-byte random
hex request id, write `<target>\n` to `.<id>.tmp` and rename it to `<id>.request`, poll every 100 ms for the regular
file `<id>.response`, remove the response, and remove a timed-out request. Verdicts map exactly: `ok` exits 0; a
`refused...` first line prints the host's reason after `refused` plus one separator character and exits 4; any other
verdict (including an unterminated line, matching the shell read) reports an unexpected host answer and exits 4. The
helper uses no shell or guest coreutils (`mkdir`, `mv`, `rm`, `od`, `tr`, `wc`, `sleep`). The host watcher and its
spool protocol are unchanged, so a pre-helper image's `/bin/sh` shim works with a new launcher and the compiled `open`
verb works with an old launcher; a pre-helper retained image keeps its script shim until rebuilt.

**HTTP client policy and error hygiene.** Both verbs use no environment proxy (`Proxy: nil`), never follow redirects
(`CheckRedirect` returns `http.ErrUseLastResponse`), never add automatic `Accept-Encoding`/gzip decompression
(`DisableCompression: true`), and accept only `http`/`https` URLs. `http --unix-socket PATH` dials the Unix socket
instead of the URL's TCP host, keeping the URL's host as the `Host` header; socket connect failures classify as exit
`3` and never leak the socket path. Diagnostics (helper stderr and host-wrapped errors)
never contain the URL (path/query included), header values, or request/response bodies. A status rejection prints only
`HTTP status <code>`; transport failures print a fixed reason class.

**`http [flags] URL`** executes one request. Flags: `--method METHOD` (default `GET`); repeatable
`--header "Name: Value"` (split on the first colon, malformed names/values and CR/LF rejected, order preserved, no
implicit headers); `--timeout DURATION` (Go duration, `0` = none, bounds the whole request); `--unix-socket PATH`
(dial a Unix socket instead of TCP); `--body-stdin` (read the
request body until EOF and send it with a known length); `--fail-on-status` (non-2xx writes no body, prints
`HTTP status <code>`, exits `5`); `--include` (write a canonical HTTP/1.1 response instead of body-only);
`--json-array-count` (after the fail policy passes, decode the JSON array response inside the guest and write only its
decimal element count followed by a newline, so array elements never reach the host; a non-array or malformed body
prints `invalid JSON array response`, writes no body, and exits `1`; rejected with `invalid request` / exit `2` when
combined with `--include`). Without
`--include`, stdout is the response body verbatim (`Content-Encoding` preserved and not decoded; transfer encoding
decoded) streamed incrementally in a 32 KiB read/write loop. With `--include`, stdout is `HTTP/1.1 <code> <text>\r\n`, headers with hop-by-hop and
framing headers (`Transfer-Encoding`, `Connection`, `Keep-Alive`, `Proxy-Connection`, `Trailer`, `Upgrade`) removed and
duplicate values preserved, then `Content-Length` for a known length or chunked framing for an unknown length, then the
decoded body bytes; status text falls back to `http.StatusText`, and redirects stay in the response for the host to
inspect.

**`sse [--header "Name: Value"] [--timeout DURATION] URL`** is GET-only with no request body and the same client
settings. A non-2xx response prints only `HTTP status <code>` and exits `5` without streaming. A 2xx body is copied to
stdout and flushed as each read arrives; the helper does no SSE parsing or reconnection. There is no default timeout (the
host cancels the stream by killing the process); a supplied `--timeout` bounds the request/response deadline. Clean
EOF exits `0`.

**`disk PATH...`** reports filesystem usage from `syscall.Statfs` as one line per path: `size used available path`, the
three sizes in KiB (`blocks*blockSize/1024`, `(blocks-bfree)*blockSize/1024`, `bavail*blockSize/1024`). The format is
the helper's own minimal contract, not `df` output; the host parses it in `pressure.ParseDiskUsage` and maps `/`,
`/workspace`, and `/tmp` to the three disk limits. A `statfs` failure prints `statfs <path>: <error>` and exits `1`; no
paths or a bad flag prints `invalid request` and exits `2`.

**Exit codes** are a stable contract shared by the helper and host wrapper; the helper's constants and
`guest.ExitOK`/`ExitFailure`/`ExitUsage`/`ExitConnect`/`ExitTimeout`/`ExitHTTPStatus` are pinned equal by a test. The
event names of `notify-hook` (`guest.EventDone`/`EventInput`/`EventError`) follow the same pattern: the helper mirrors
the two it treats specially.

| Code | Meaning |
|---|---|
| `0` | Success: response completed and passed the fail policy, or the stream ended cleanly. |
| `1` | Operational failure not classified below (request/response read, `statfs`, or stdout write failure). |
| `2` | Usage or invalid request configuration (unknown verb, bad flag, malformed URL/header/mode). |
| `3` | Connection setup failed (dial, DNS, connection refused, TLS handshake). |
| `4` | The request deadline expired (connect, headers, or body read). |
| `5` | `--fail-on-status` rejected a non-2xx status; no body is written. |

**Host seam.** `internal/sandbox/guest` owns `guest.HelperPath`, `guest.DockerSocketPath` (`/var/run/docker.sock`),
the exit-code constants, and the stdlib-only
`guest.HTTPRequest{Method, URL, Header http.Header, Body []byte, Timeout time.Duration, FailOnStatus, Include, JSONArrayCount bool, UnixSocket string}`.
`internal/sandbox/guesthelper` owns direct-argv command construction and execution: `Do(ctx, sb, req)` builds `http`
flags deterministically (`--method`, `--unix-socket`, headers sorted by name with each value, `--timeout`, `--fail-on-status`,
`--include`, `--json-array-count`, `--body-stdin`, URL last), calls `sb.Exec(ctx, guest.HelperPath, argv, msb.ExecRequest{StdinBytes: req.Body})`,
and returns stdout bytes. A non-zero exit maps to sentinel errors `ErrConnect` (3), `ErrTimeout` (4), `ErrHTTPStatus` (5),
`ErrUsage` (2, which also matches `ErrFailed`), or `ErrFailed` (1, a nil exec result, and unknown codes), wrapping only the trimmed helper stderr. `OpenStream(ctx, sb, req)` builds the
`sse` argv and calls `sb.ExecStream` with no stdin. `msb.ExecRequest.StdinBytes` is projected to
`msbSdk.WithExecStdinBytes`; `StdinPipe` and `StdinBytes` are mutually exclusive, and `execOptions` emits only
`WithExecStdinBytes` when `StdinBytes` is non-nil (otherwise the `StdinPipe` option).

**Curl-less and coreutils-less custom bases.** Because every launcher guest HTTP/SSE, disk-probe, filesystem, and Docker
API probe path uses this helper on newly built images, a custom base needs no `curl`, `df`, `chmod`, `chown`, `mkdir`, or
`ln` for opencode2, notifications, host-opener callback replay, the Docker API probes (dockerd readiness and the reaper's
running-container count, which query `/var/run/docker.sock` over `http --unix-socket`, with `--json-array-count` for
the reaper, instead of running the guest `docker` CLI), disk-pressure probes, home provisioning, rootless Docker
preparation, or home-volume copies; `tar` (and
the POSIX shell/shadow-utils base contract) is still required, and `mkdir` is still needed for Chrome NSS
initialization. Integration coverage builds opencode2 on `FROM debian:trixie-slim` and runs the helper in the final image
(`TestRenderDockerfileBuildsOpencode2WithoutCurl`) and verifies a dev-writable helper ancestor is normalized and a
restrictive ancestor stays traversable (`TestRenderDockerfileNormalizesDevWritableHelperAncestor`); the `msb` journeys
rerun the opencode2 `worktree-session` and `notify` flows on a curl-less `debian:trixie-slim` fixture and assert no shell
missing-curl diagnostic (`curl: command not found` or `curl: not found`) appears in the output. The
`no-coreutils-custom-base` journey builds a docker-enabled `debian:trixie-slim` fixture with `chmod`, `chown`, `mkdir`,
and `ln` removed and a dev-writable `/opt/agents-sandbox` and `/opt/agents-sandbox/libexec`, and checks the helper, its
ancestor, and the tool root are root-owned `0755`, the helper prepared home mode/ownership, rootless-Docker
directories/socket, and a migrated home volume.

## Node dependency

The node stage exists to install/run npm-based agents.

- The `agents-sandbox-node` stage is emitted for agents whose `ImageSpec.RequiresNode` is true, and for any final-stage
  body that carries the `# agents-sandbox:node` marker. Today only `pi` sets `RequiresNode`: its published package is a
  `#!/usr/bin/env node` bundle installed through npm, so it needs node at install and at runtime. opencode2 and
  claude-code ship self-contained native binaries and need neither node nor npm; opencode2 is a native Bun binary.
- The marker makes the same pin available to any project, agent-independent, following the docker marker mechanics:
  exact, final-stage-only spelling; the first recognized marker line replaced with `nodeMergeBlock`'s
  `COPY --from=agents-sandbox-node /opt/agents-sandbox /opt/agents-sandbox`; heredoc bodies read through; an
  earlier-stage marker reported as ignored; case identities only (no near-miss machinery of its own); and no config key
  that could suppress it. Identity rides the existing labels: the marker is part of the hashed project Dockerfile, so
  the dockerfile-hash and dockerfile-id labels change with it, and no node-specific identity label exists. For a
  `RequiresNode` agent the marker's copy repeats the tree the agent stage's tool copy already carries. A build behind a
  configured `build-ca-certificates` needs no marker variant: the copy happens in the project body, and the node
  download happens in the tool stage, which trusts the build CA; the project body downloads nothing for it. A Dockerfile
  that installed node with the retired offered RUN block (`image.NodeBlock`/`DebianNodeBlock`, removed) keeps building
  unchanged: the block no-ops where node already stands, and decluttering it to the marker is optional.
- The first-run import offers the marker (`image.NodeDockerfile` as the created file, `image.NodeMarker` as the line to
  add) instead of the offered RUN install; a Dockerfile that exists is never edited or asked about. The hooks path keeps
  `HookOffer.NeedsNode` empty for a profile whose image installs node. See
  `specs/onboarding/learn-mode/config-transfer.md`.
- When the node stage is emitted for a `RequiresNode` agent, `agents-sandbox-agent` starts from it; otherwise it starts
  from `agents-sandbox-toolbase`, and the marker's copy is what brings the tree into the runner.
- Version pinning and resolution are unaffected: the pinned version is still passed to the upstream installer (npm
  dependency specifier, opencode2 `--version`, or claude positional version), still travels as a build `ARG` referenced by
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
  non-Debian base; a suite that built only native `opencode2` could not catch a broken node. A future pin that
  reintroduces libatomic fails the libatomic-free case; accepting it would make `libatomic` a documented custom-base
  requirement for every node agent, not only hermes.
- Direction: don't depend on node where possible, for image size/build speed
  ([#133](https://github.com/inoio/agents-sandbox/issues/133)). opencode2 and claude-code each ship a native
  installer (`curl | bash`) needing no node at install or runtime; **pi still needs node** (its installer calls
  `npm install`, its node-bootstrap path is interactive, and its package is a `#!/usr/bin/env node` bundle). Native
  binaries embed Bun, not node, so JS-based LSP servers launched via `node`/`npx` need another route; agents-sandbox does
  not ship node to serve them.

## User-provided detection and provenance

Detection ("leave alone if the base already provides node/agent/dockerd") and the
`agent-source`/`docker-source` provenance files are resolved in the **adoption step after the user body**.
`agentBinary` reads the profile's `ImageSpec.BinaryName` for the `command -v` probe and provenance file, falling back
to the profile name when empty; it never derives the binary from the version probe (`VersionCmd`). The install
stages do not probe the base: they build on the tool base, which cannot see it, so they always install into `/opt`. Because
the runner's `PATH` prefers base binaries, `command -v` in the adoption step still sees a base-provided tool, and the
tool's copy is left unused. `user-provided` provenance semantics are unchanged. This relies on `PATH` order, so a
base-provided tool must live **outside** `/opt/agents-sandbox` (the tool-owned prefix): the runner's tool `COPY` merges
into that tree and overwrites any same-named file a base placed inside it, which `PATH` precedence cannot protect.

## In-VM Docker engine and final-stage checks

The container engine contract — the Dockerfile marker that enables and positions the docker install, the `docker`
naming, the storage-driver selection (fuse-overlayfs with a vfs fallback), and the rootless prerequisites — is
[docker-engine.md](docker-engine.md).

## Managed base: git from trixie-backports

Host git 2.48 and later records `extensions.relativeWorktrees` when it adds a worktree with relative paths, which the
bare-worktrees recipe requires, and git before 2.48 refuses any repository carrying that extension. The managed base
therefore installs git from `trixie-backports` rather than trixie's 2.47, so git works in the VM on such a checkout
(#1066; `TestRenderDockerfileManagedBaseInstallsGitFromBackports`, and the `worktree-session` journey's host-worktree
part on a real VM). Backports carry no Debian security advisories; that is accepted for the guest's git. A custom base
must provide git 2.48 or later itself for that layout.

## Invariants

- Stage aliases are deterministic and reserved
  (`agents-sandbox-base|toolbase|guest|node|agent|docker|buildx|compose|runner`); a user Dockerfile declaring or referencing one
  is a hard error, and the `node`, `buildx`, and `compose` aliases stay reserved even when their stages are not emitted.
  They must not contain a random uuid/hash — the `dockerfile-id` is a content hash of the rendered Dockerfile, and
  nondeterminism would defeat the skip-build check in `specs/runner-image/image-build.md`.
- `baseImageRef`/`resolveBaseDigest` resolve the `agents-sandbox-base` stage's underlying image (the embedded
  `debian:trixie-slim` for managed, the user's image for custom), never the `runner` stage alias or the tool base.
- `resolveBaseDigest` waits on the pull stream (moby `ImagePullResponse.Wait`) and routes a failed pull — the call error
  and a registry failure delivered inside the stream alike — through the build-failure classifier, so an unpullable
  base reports the classified base-image error with its troubleshooting link, not a misleading post-pull inspect
  failure (#425).
- `BuildOptions.Force`, `NoCache`, and the `dockerfile-id` skip-build contract are unchanged.
- The body still runs without node/agent/docker/guest available (they are `COPY`ed after it), preserving prior ordering.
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
- No BuildKit cache mounts or `docker buildx` migration for the launcher's host-side runner-image build, which keeps
  its own BuildKit client and classic fallback (`buildkit-build.md`); the in-sandbox buildx plugin bundled with Docker
  is a shipped image tool, owned by `docker-engine.md`.
