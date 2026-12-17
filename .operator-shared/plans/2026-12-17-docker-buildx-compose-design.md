# Docker buildx default and optional Compose plugin

**Status:** design spec; implementation pending. Durable clauses fold into
[`specs/runner-image/docker-engine.md`](../specs/runner-image/docker-engine.md) and
[`specs/runner-image/image-composition.md`](../specs/runner-image/image-composition.md) when the work lands, then this
file is deleted.

## Intent and why

The in-VM Docker engine ships the static Docker CLI, which does not include `buildx`. Without the plugin, plain
`docker build` falls back to the deprecated legacy builder and prints a deprecation warning; Docker has announced that
the legacy builder will be removed. BuildKit is already embedded in `dockerd`, and the `docker` driver of `buildx`
reaches it through the daemon's `/grpc` and `/session` endpoints, the same mechanism the launcher's own BuildKit
image-builder path uses for host builds.

Users who want BuildKit builds inside the sandbox should get them whenever the Docker capability is enabled, without a
separate flag or marker. Users who want Docker Compose often want it with the full Compose build path, but Compose is
large enough to remain an explicit opt-in. `docker compose up` on prebuilt images works with Compose alone, while
`docker compose build` and `up --build` additionally require `buildx`; because `buildx` is always part of Docker, an
enabled Compose capability always has both plugins available.

Measured costs from the current release assets:

- buildx v0.39.1: 68,296,864 bytes on `amd64` and 63,570,080 bytes on `arm64` (roughly 65–68 MB uncompressed).
- docker compose v5.8.1: 33,692,701 bytes on `linux-x86_64` and 31,400,799 bytes on `linux-aarch64` (roughly 31–34 MB
  uncompressed).

## Approaches considered and chosen

1. **Bundle only Compose, keep buildx opt-in.** Rejected: `docker build` would keep using the deprecated legacy
   builder by default, and Compose's build path would be broken unless users enabled a second capability.
2. **Three independent opt-ins: engine, buildx, Compose.** Rejected: buildx is the modern default builder, not an
   advanced extra; making users discover a second flag to escape the deprecated builder is the wrong default.
3. **Chosen: buildx is part of the Docker capability; Compose is a separate opt-in capability.** Every
   docker-enabled image includes buildx and therefore BuildKit for `docker build`. Compose is installed only when the
   project Dockerfile asks for it or launcher config/flag/env enables it, and enabling Compose implies the Docker
   engine. There is no separate `docker-buildx` marker, flag, config key, or environment variable.

## Contract decisions

### Capabilities and defaults

- **Docker (`docker`)** installs the engine, the rootless extras, and the pinned buildx plugin. `docker` content and
  explicit-config semantics remain as documented in
  [`specs/runner-image/docker-engine.md`](../specs/runner-image/docker-engine.md), including the managed
  `runner-base-docker` base signal.
- **Docker Compose (`docker-compose`)** is opt-in. Its project-Dockerfile content signal is the final-stage marker
  line `# agents-sandbox:docker-compose`. Its explicit sources are the `docker-compose` config key, the
  `AGENTS_SANDBOX_DOCKER_COMPOSE` environment variable, and the `--docker-compose` flag on `build`, `run`, `shell`,
  and `build dockerfile`. Flag > env > config precedence mirrors `docker`'s explicit-source ranking.
- A base-provided plugin wins over the shipped plugin, following the existing tool-adoption rule. A base image has no
  special Compose base reference; the marker or explicit setting is the only way a Compose plugin is requested.

### Enablement and implication rules

Resolve the two capabilities at the boundary where the existing docker setting is resolved, so the renderer,
diagnostics, build args, and identity consume one resolved value and cannot disagree. `docker` and `docker-compose`
each have their own explicit setting (flag > env > config); content signals are evaluated only when the corresponding
explicit setting is absent, except for the cross-capability implication below.

- **Compose implies Docker.** Effective Compose `on` always means effective Docker `on` and therefore buildx present.
- **Explicit Compose `true` wins over explicit Docker `false`.** A user who sets `docker-compose: true` (or passes
  `--docker-compose`) gets the engine and Compose even when `docker: false` or `--docker=false` is present.
- **Explicit Docker `false` suppresses Dockerfile content signals.** This includes a `# agents-sandbox:docker-compose`
  marker: if Docker is explicitly off and Compose is not explicitly `true`, both capabilities are off and the
  diagnostic explains that the marker was suppressed. A Compose marker suppressed this way contributes no Docker
  enablement.
- **Explicit Compose `false` suppresses the Compose marker**, but does not affect the engine: Docker still follows its
  own explicit setting, `# agents-sandbox:docker` marker, or managed docker base. A Compose marker alone with explicit
  Compose `false` leaves both capabilities off.
- **A Compose marker alone enables both** Docker (with buildx) and Compose unless suppressed by explicit Docker
  `false`. A Docker marker or docker base alone enables Docker and buildx only.
- **Explicit Docker `true` does not enable Compose.** Compose still needs its marker or an explicit Compose source.
- A present-but-`false` explicit value is a real explicit source and suppresses lower-precedence and content signals,
  matching the existing docker resolution rule.
- **Divergent inputs always warn.** Any suppression, override, or cross-capability conflict described above produces a
  warning that states the resolved outcome and the winning source; resolution is never silent. See “Divergent sources”
  below.

Suggested shape: extend `options.DockerSetting` with `Compose` and `ComposeExplicit` (or a sibling combined setting)
and add a parallel `ComposeSource` ranking in `viperconfig`; keep the resolution in one shared function used by both
the run/shell path and the build command. The renderer's `asksDocker`/`effectiveDocker` gain Compose-aware answers,
with an explicit enforcement that an effective Compose render cannot have Docker off.

### Marker grammar and placement

- The Compose marker is the exact top-level final-stage line `# agents-sandbox:docker-compose` (after surrounding
  whitespace trimming); matching is case-sensitive, while near-miss diagnostics remain case-insensitive as they are for
  the Docker marker.
- Marker scanning uses the existing single Dockerfile lexer/walk: comments and blank lines are top-level, heredoc
  bodies and continuation lines are inert, and a marker in an earlier stage neither enables nor positions anything.
  Earlier-stage Compose markers produce the same ignored-marker diagnostic style as earlier-stage Docker markers.
- **Placement:** `# agents-sandbox:docker` and `# agents-sandbox:docker-compose` are both capability/position markers
  for the same thin install block. The first recognized final-stage marker line positions the block; a Compose marker
  requests Compose as well as Docker. When both marker lines appear, both capabilities are requested and the first
  line positions the block; later marker lines remain harmless comments and do not move it. With no final-stage marker,
  the block is appended after the body when effective Docker is on, as today.
- Positioning depends only on the presence of a recognized marker; a suppressed marker does not move a block that was
  enabled by explicit config, and a suppressed Docker capability injects no block.
- Diagnostics extend the existing classifier/emitter (`DiagnoseDockerfile`/`EmitProjectDockerfileDiagnostics` and the
  `build dockerfile` stderr path) to report Compose enablement/suppression and near misses, in addition to the existing
  Docker capability line. `RenderDockerfile` stays pure.

### Divergent sources: warnings make resolution explicit

Any disagreement between capability inputs is a warning, not a silent precedence resolution. This applies to markers,
base signals, flags, environment variables, and config keys alike, for both `docker` and `docker-compose`:

- **Content versus explicit:** a final-stage Docker marker, managed docker base, or Compose marker whose request is
  suppressed or overridden by an explicit setting emits a warning naming the marker/base request, the explicit source
  that overrides it, and the resolved effective state. Examples: explicit Docker `false` suppressing a Compose marker
  (resolved Docker off, Compose off); explicit Compose `false` suppressing a Compose marker while another Docker signal
  keeps the engine on (resolved Docker on, Compose off); explicit Compose `true` overriding explicit Docker `false`
  (resolved Docker on, Compose on, because Compose true wins).
- **Explicit versus explicit:** when Docker and Compose explicit sources conflict (Compose `true` versus Docker
  `false`), warn and state that Compose `true` wins and enables both. When multiple explicit sources for the same
  capability disagree (flag > env > config), the winning source still wins, and a warning names the overridden source
  and the winner so command-line/config divergence is visible.
- **Markers together:** a Docker marker and a Compose marker in the same Dockerfile are congruent (Compose implies
  Docker); their union is not a divergence warning. The first marker still positions the block, and a Compose marker
  still enables Compose. Redundant/duplicate markers keep the existing one-message-per-offending-line rules.
- Each warning names the capability, the competing sources, the winning source, and the resolved state (for example
  `docker-compose: off (config); project Dockerfile asks for docker-compose`, or
  `docker-compose: on (flag); overrides docker: off (config)`), in deterministic order alongside the existing
  capability lines. Marker/base warnings stay in the Dockerfile classifier/emitter; explicit-source disagreements
  resolve at the run/build boundary through the same diagnostics surface so `run`, `shell`, `build`, dry-run preview,
  and `build dockerfile` all show them. No warning is emitted when the inputs agree.
- Diagnostics are warnings, not build failures: the requested resolution above remains the contract. A near-miss
  marker still warns as today and enables nothing.

### Image composition and plugin stages

- Add a `agents-sandbox-buildx` tool stage, emitted whenever Docker is effective on. It builds on
  `agents-sandbox-toolbase`, pins `BUILDX_VERSION` as an `ARG` default in the rendered Dockerfile, maps
  `uname -m` (`x86_64` -> `amd64`, `aarch64` -> `arm64`, otherwise fail), downloads the corresponding
  `buildx-${BUILDX_VERSION}.linux-${ARCH}` release binary, and installs it as `/opt/agents-sandbox/bin/docker-buildx`
  with executable mode. Its current pin is v0.39.1 (verified with Docker 29.10.2 / embedded BuildKit 0.35.2).
- Add an `agents-sandbox-compose` tool stage, emitted only when Compose is effective on. It builds on
  `agents-sandbox-toolbase`, pins `COMPOSE_VERSION` as an `ARG` default, downloads
  `docker-compose-linux-$(uname -m)` (`x86_64` and `aarch64` match the release asset names), and installs it as
  `/opt/agents-sandbox/bin/docker-compose`. Its current pin is v5.8.1.
- Both stages use the tool base's `curl`/CA trust like every other tool stage; no system package is added to the
  managed base, and a custom base needs nothing beyond its existing Docker prerequisites. Both downloads use HTTPS with
  the existing build CA bundle; checksum verification remains out of scope, matching the current Docker/tool downloads.
- Reserved stage aliases grow to include `agents-sandbox-buildx` and `agents-sandbox-compose`; a project Dockerfile
  declaring or referencing either is rejected like the existing reserved aliases. Every pinned version is rendered
  into the Dockerfile content, so a pin bump changes the content identity and invalidates only that tool stage's layer.
  Separate stages keep a Docker version bump, a buildx bump, and a Compose toggle from invalidating each other.
- The runner merges each tool tree after the user body: the existing Docker copy from `agents-sandbox-docker`, then
  `COPY --from=agents-sandbox-buildx /opt/agents-sandbox/bin/docker-buildx
  /opt/agents-sandbox/bin/docker-buildx`, and, only when Compose is effective, the analogous Compose copy. Each binary
  is stored once in `/opt/agents-sandbox/bin`; the runner never copies a plugin binary a second time into a plugin
  directory.
- `dockerMergeBlock` (and the injection at a marker) carries the plugin copies and their linking before
  `dockerAdoptionBlock`'s checks so steps after `# agents-sandbox:docker` or `# agents-sandbox:docker-compose` can run
  `docker buildx` and `docker compose`.

### Plugin discovery and adoption

- Docker CLI plugins are discovered from standard plugin directories, not `PATH`. The runner creates symlinks from
  `/usr/libexec/docker/cli-plugins/docker-buildx` to `/opt/agents-sandbox/bin/docker-buildx` and, when Compose is on,
  `/usr/libexec/docker/cli-plugins/docker-compose` to `/opt/agents-sandbox/bin/docker-compose`. The parent directory is
  created if absent, as root, in the Docker merge/adopt block.
- **Do not overwrite a base- or user-provided plugin.** Before creating each symlink, probe `docker buildx version` /
  `docker compose version` (neither needs a running daemon); if the probe succeeds, the existing plugin wins and the
  symlink is not created. If the probe fails and the target path already holds an entry that is not a working plugin,
  fail the build naming that path rather than replacing it. After linking, fail the build if the probe still fails, so
  a broken plugin is not silently shipped.
- Expose the binaries in `/opt/agents-sandbox/bin` per the tool-artifact contract so direct invocation and inspection
  see them; discovery for `docker buildx`/`docker compose` comes from the symlinks. `docker build` needs no environment
  variable to select BuildKit once buildx is present; the legacy fallback warning should not appear in a normal build.

### Identity, build arguments, and pins

- `dockerfile-id` remains the rebuild decision: the rendered Dockerfile changes when buildx or Compose is present,
  when either pin changes, and when a Compose marker/config toggle changes the render.
- Extend the recorded identity and build args for Compose analogously to Docker: `IDENTITY_DOCKER_COMPOSE` and label
  `org.agents-sandbox.identity.docker-compose` record the effective Compose capability, while the existing Docker
  identity remains the engine capability. Render `BUILDX_VERSION` and `COMPOSE_VERSION` `ARG` defaults in their stages
  and pass the matching build args under the same convention as `DOCKER_VERSION`; the rendered ARG default is
  authoritative for cache invalidation.
- The pins are independent: changing the Docker engine version does not require changing buildx or Compose, and each
  upgraded pin is checked against the pinned engine in the integration/msb tests.

### Runtime behavior, rootless, and security

- Buildx uses the default `docker` driver and the embedded BuildKit in `dockerd`; no separate BuildKit container,
  daemon, socket, or systemd unit is added. Compose is a CLI plugin only and talks to the existing Docker API socket.
- The rootless security model is unchanged: embedded BuildKit and build containers run inside `dev`'s rootless
  daemon/user namespace; existing rootless escape checks must continue to pass. The default `docker` driver's limits
  (local builds; no multi-platform or cache-export driver features) are documented; no `docker-container`, remote,
  cloud, or Kubernetes builder is configured.
- `buildx` and Compose both work with the rootless engine under `fuse-overlayfs`; the existing `vfs` fallback remains
  supported and must not regress. Networked `RUN` steps inside BuildKit builds use the same rootless slirp networking
  as containers.
- Containers built inside the VM still have their own root store; the Docker CA-trust recipe and its documentation
  remain required for HTTPS inside builds. Compose does not change that boundary.

## Goals, non-goals, anti-goals

**Goals**

- A docker-enabled runner image makes plain `docker build` use BuildKit through the shipped buildx plugin.
- Compose can be requested from the project Dockerfile or launcher config/flag/env, and its build path works because
  buildx is always present with Docker.
- Tool stages and plugin binaries cache independently, keep one copy of each binary in the image, and preserve
  base-provided plugin precedence.
- Existing rootless Docker, storage-driver, CA-trust, image identity, and test contracts keep working.

**Non-goals**

- Installing Compose by default or adding a Compose managed base reference.
- A `docker-buildx` marker, flag, config key, env variable, or opt-out for the default buildx plugin.
- Changing the launcher's own host-side runner-image build path (`specs/runner-image/buildkit-build.md`) or its
  classic fallback for podman.
- Buildx multi-platform/emulation, cache exporters, or non-`docker` builders.
- Adding system packages to the managed base for plugins; a custom base still needs only its Docker prerequisites.
- Compose plugin auto-update or matching Compose and Docker release versions.
- Checksum/signature verification beyond the existing HTTPS tool-download model.

**Anti-goals**

- Silently falling back to the legacy builder when Docker is enabled.
- Letting an explicit `docker: true` enable Compose, or letting an explicit `docker-compose: true` fail to bring up
  the engine.
- Storing a plugin binary twice (tool tree plus plugin directory) or overwriting a base-provided plugin.
- Changing the host-side BuildKit/classic builder selection or the existing Docker marker's precedence for `docker`.

## Documentation and tests to update

Documentation (must be updated in the same change):

- `docs/runner-image.md`: remove the “buildx and docker compose are not installed” statement and the manual buildx
  install example; explain that Docker includes buildx and uses BuildKit, and document the Compose marker/config/flag,
  its implication rules, and the divergence warnings that make source overrides explicit.
- `docs/configuration/launcher.md`: add `docker-compose`, `AGENTS_SANDBOX_DOCKER_COMPOSE`, and `--docker-compose` with
  the precedence/implication semantics.
- `docs/commands.md`: add `--docker-compose` to the `build`, `run`, `shell`, and `build dockerfile` tables/descriptions
  and mention the Compose marker in the build description.
- `docs/troubleshooting.md`/`docs/configuration/home-provisioning.md`/Docker CA recipes: check wording still matches;
  the existing host-builder BuildKit section and in-VM CA-trust behavior remain true.
- Brain contracts to fold after approval/implementation: `specs/runner-image/docker-engine.md` (engine, buildx default,
  Compose capability, stages, plugin paths/adoption, diagnostics, identity), `specs/runner-image/image-composition.md`
  (stage list, reserved aliases, tool-artifact contract, pins; clarify its “no BuildKit cache mounts / docker buildx
  migration” non-goal is about the runner-image build, not the in-sandbox plugin). Update cross-references in
  `specs/runner-image/buildkit-build.md` and `guides/buildkit-engine-compatibility.md` only if needed; those host-side
  contracts do not change. Update `specs/testing/release-surface-testing.md` and msb smoke/journey expectations to
  assert buildx/BuildKit.

Tests (TDD; unit tests per owning unit, integration/msb tagged as appropriate):

- Renderer/config tests for every enablement table row: marker alone, marker + explicit off, config/flag/env
  precedence, Compose implies Docker, explicit Compose true over explicit Docker false, both markers, earlier-stage
  marker, heredoc/continuation inertness, near misses, reserved aliases, and no-docker images omitting both plugin
  stages.
- Divergence-warning tests: every content-versus-explicit and explicit-versus-explicit disagreement above emits a
  warning naming sources and resolved state (including flag > env > config disagreement for both capabilities); agreeing
  inputs and two congruent markers emit none; warnings appear from `run`, `shell`, `build`, dry-run preview, and
  `build dockerfile` through the shared diagnostics surface.
- Render tests for the exact BuildKit/compose stage order, architecture mapping, downloaded asset URLs, pin ARGs,
  single-copy COPY/symlink blocks, and `dockerfile-id`/identity label changes.
- Build-arg/identity tests and golden config/env-key lists for the new `docker-compose` setting and `--docker-compose`
  flags (including help/CLI tests).
- Integration tests build managed and custom-base runner images and verify `docker buildx version`, a BuildKit-only
  build succeeds through plain `docker build` without the legacy warning, Compose images provide `docker compose
  version` and `docker compose build`/`up --build` can use buildx, base-provided plugins are left in place, and binaries
  are single-copy symlinked under `/usr/libexec/docker/cli-plugins`.
- msb smoke/journey tests continue to run `docker_storage_msb_test.go` and the `docker-in-sandbox` journey under
  BuildKit (rootless/fuse-overlayfs), and add assertions for the plugin probes and Compose marker; verify the vfs
  fallback path separately.
- Run `make check`, `make compile-all`, and the relevant `make test-integration`/`make test-msb` suites before
  finalizing. The current empirical check covered rootless Docker 29.10.2 + `fuse-overlayfs` + buildx v0.39.1;
  `vfs` and the full msb suite remain implementation verification.

## Left to the builder

- Choose the exact internal names for the parallel Compose source enum/resolver and combined setting while keeping
  resolution in one shared boundary function, and keep diagnostic wording consistent with the existing capability
  lines.
- Decide the smallest cache-safe placement of the new stage blocks and helper functions in `internal/sandbox/image`
  and the configuration/CLI packages, following existing unit and flow test file conventions.
- Keep the pin maintenance path/version constants alongside the existing tool pins and update the docs/golden tests
  together.
