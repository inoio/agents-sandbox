# Docker buildx default and optional Compose plugin Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Ship pinned `docker buildx` with every docker-enabled runner image so plain `docker build` uses BuildKit, and add an opt-in `docker-compose` capability with explicit divergence warnings.

**Architecture:** Resolve `docker` and `docker-compose` capability sources once at the run/build boundary, using explicit-source precedence plus the Compose-implies-Docker rules and carrying warnings in `options.DockerSetting`. Extend the Dockerfile parser/diagnostics for the Compose marker and prefix/source warnings, render separate cached `agents-sandbox-buildx` and `agents-sandbox-compose` tool stages, and install only symlinks in `/usr/libexec/docker/cli-plugins` so each binary exists once in the image. Keep the host-side BuildKit/classic builder untouched.

**Tech Stack:** Go 1.27, Cobra/Viper, Dockerfile rendering and Docker integration tests, `msb` smoke tests, Jekyll docs, Operator brain contracts.

**Durable contracts:** the design's clauses are folded into
[`specs/runner-image/docker-engine.md`](../specs/runner-image/docker-engine.md) and
[`specs/runner-image/image-composition.md`](../specs/runner-image/image-composition.md).

## Global Constraints

- Buildx is always bundled with Docker; there is no `docker-buildx` marker, flag, config key, or environment variable.
- Compose marker is exactly `# agents-sandbox:docker-compose`; config key `docker-compose`, env `AGENTS_SANDBOX_DOCKER_COMPOSE`, flag `--docker-compose` on `build`, `run`, `shell`, and `build dockerfile`.
- Precedence: flag > env > config > Dockerfile content > off for each capability. Explicit Compose `true` implies Docker `true` and wins over explicit Docker `false`; explicit Docker `false` suppresses Dockerfile content markers (including Compose) unless Compose is explicitly `true`; explicit Compose `false` suppresses only the Compose marker. Effective Compose on always implies effective Docker on.
- Any divergence between markers, bases, flags, environment, or config values emits a warning naming sources and resolved state; agreeing inputs and congruent Docker + Compose markers emit none.
- Buildx pin: `v0.39.1`; Compose pin: `v5.8.1`. Both rendered as `ARG` defaults in their stages; separate stages keep versions/caches independent.
- Buildx assets use `amd64`/`arm64`; Compose/Docker assets use `x86_64`/`aarch64`.
- Plugin binaries live at stable paths under `/opt/agents-sandbox/staged-plugins`, copied once per image; the runner creates symlinks in `/usr/libexec/docker/cli-plugins/` directly to those paths only when no working base/user plugin exists, never overwrites a working base/user plugin or its `/opt/agents-sandbox/bin` target, and fails if the verified plugin is unavailable.
- Rootless Docker, `fuse-overlayfs` and `vfs` fallback, CA-trust recipes, existing Docker marker semantics, and host-side `buildkit-build.md` behavior remain unchanged.
- Use `make fmt`/`make lint` (never `go fmt`/`go vet`); tests follow repository unit/flow naming rules and TDD order.

## Review Focus

- Divergent inputs: a Compose marker suppressed by explicit Docker `false`, explicit Compose `false` suppressing a marker, explicit Compose `true` overriding Docker `false`, and disagreeing flag/env/config sources must warn with the resolved outcome, not resolve silently. (Tasks 1 and 2)
- Base-provided plugins: an image whose standard plugin directory already contains a working buildx/compose plugin must keep it and not be overwritten; a pre-existing broken entry must fail naming it. (Task 3)
- Plugin/engine interaction: plain `docker build` must run BuildKit without the legacy-builder deprecation warning; `docker compose` must have buildx available for build paths; rootless `fuse-overlayfs` and `vfs` fallback must still build. (Tasks 3, 6)
- Docker disabled: images without the Docker capability must contain neither plugin stage, binary, identity label change, or plugin symlink. (Tasks 2–4)
- Version/cache independence: Docker, buildx, and Compose pins must invalidate only their own tool layers, and each plugin binary must appear only once in the final image. (Tasks 3, 4, 6)

---

### Task 1: Capability settings, config key, env, and CLI flag

**Files:**
- Modify: `internal/sandbox/options/options.go`
- Modify: `internal/viperconfig/config.go`, `internal/viperconfig/load.go`, `internal/viperconfig/accessors.go`
- Create: `internal/viperconfig/compose.go`
- Modify: `internal/runoptions/runoptions.go`
- Modify: `cmd/agents-sandbox/constants.go`, `cmd/agents-sandbox/commands_cli.go`
- Tests: `internal/viperconfig/compose_test.go` (new), `internal/viperconfig/resolver_flow_test.go`, `internal/viperconfig/configkeys_test.go`, `internal/viperconfig/flags_test.go`, `internal/runoptions/runoptions_test.go`, `cmd/agents-sandbox/cli_build_test.go`, `cmd/agents-sandbox/cli_run_options_test.go`, `cmd/agents-sandbox/cli_help_test.go`, `cmd/agents-sandbox/cli_execute_test.go`

**Interfaces:**
- Consumes: existing `DockerSource`, `EffectiveDockerSource`, `Config.Docker`, `runoptions.ResolveDockerSetting`.
- Produces:
  ```go
  // internal/sandbox/options/options.go
  type DockerSetting struct {
      Enabled         bool
      Explicit        bool
      Source          string // "", "flag", "env", "config"
      Compose         bool
      ComposeExplicit bool
      ComposeSource   string // "", "flag", "env", "config"
      // Warnings holds deterministic explicit-source divergence warnings.
      Warnings []string
  }
  ```
  ```go
  // internal/viperconfig/config.go / compose.go
  const KeyDockerCompose = "docker-compose"
  type Config struct { DockerCompose bool `mapstructure:"docker-compose"` }
  type ComposeSource uint8
  const (ComposeSourceNone ComposeSource = iota; ComposeSourceFlag; ComposeSourceEnv; ComposeSourceConfig)
  type ComposeSourceValue struct { Source ComposeSource; Value bool }
  func EffectiveComposeSource(sources ...ComposeSourceValue) ComposeSourceValue
  func (c Config) ComposeSource() ComposeSource
  func (c Config) ComposeExplicit() bool
  func (c Config) DockerSources() []DockerSourceValue
  func (c Config) ComposeSources() []ComposeSourceValue
  ```
  `ResolveDockerSetting(cmd *cobra.Command, cfg *viperconfig.Config) options.DockerSetting` remains the single shared resolver, now filling all fields and `Warnings`: source labels are `flag`/`env`/`config`; explicit-source disagreement messages are `<cap>: <on|off> (<winner>); overrides <cap>: <on|off> (<loser>)` per lower-precedence differing source, and Compose-true-vs-Docker-false adds `docker-compose: on (<compose source>); overrides docker: off (<docker source>)`. `Source`/`ComposeSource` empty falls back to `config` in diagnostics for existing literal tests.
  `registerDockerFlags(cmd)` registers both `--docker` and `--docker-compose`; `flagDockerCompose = "docker-compose"`.

- [ ] **Step 1: Write failing config/resolution tests.** Add `TestEffectiveComposeSourcePrecedence` mirroring `TestEffectiveDockerSourcePrecedence`; extend resolver tests for config key, `AGENTS_SANDBOX_DOCKER_COMPOSE`, `--docker-compose`, implicit env/config keys, and all four source-conflict combinations. Assert exact `ResolveDockerSetting` fields and warning strings (including `docker-compose: on (flag); overrides docker: off (config)`).
- [ ] **Step 2: Run the focused tests and verify they fail** on the missing key/flag/fields: `go test -tags microsandbox_ffi_path ./internal/viperconfig ./internal/runoptions ./cmd/agents-sandbox`.
- [ ] **Step 3: Implement the setting, `ComposeSource`, key tag/constant, env binding via the derived key set, source snapshot capture in `NewResolver`, resolver fields/warnings, and both Cobra flags.** Update golden key expectations (`configkeys_test.go`, `flags_test.go`, env-list test) and update `DockerSetting` comparisons in `runoptions_test.go`/`cli_build_test.go` from `==` to field comparisons (the slice makes the struct non-comparable).
- [ ] **Step 4: Run the focused tests and verify all pass.** Include CLI tests asserting `--docker-compose` is advertised on all four commands and parses with flag precedence.
- [ ] **Step 5: Commit** `git add internal/sandbox/options internal/viperconfig internal/runoptions cmd/agents-sandbox` and commit `"add docker-compose capability setting and flag"`.

---

### Task 2: Dockerfile marker parsing, effective resolution, and divergence diagnostics

**Files:**
- Modify: `internal/sandbox/image/project_dockerfile.go`, `internal/sandbox/image/dockerfile.go`
- Tests: `internal/sandbox/image/project_dockerfile_test.go`, `internal/sandbox/image/dockerfile_test.go` (and update any compile-only literals in `fuzz_test.go`/helpers)

**Interfaces:**
- Consumes: `options.DockerSetting` from Task 1.
- Produces:
  - `const dockerComposeMarker = "# agents-sandbox:docker-compose"`
  - `parsedProjectDockerfile` records both marker kinds and the first recognized final-stage marker index; `asksDocker()` covers Docker marker/base only, `asksCompose()` covers the Compose marker, `effectiveDocker(setting)` and `effectiveCompose(setting)` implement the Global Constraints table (Compose explicit true makes Docker effective true; explicit Docker false suppresses content including Compose; explicit Compose false suppresses only Compose).
  - `DockerfileDiagnostics` gains `Compose bool` and `ComposeSource string`; `Messages` order is Docker capability line, Compose capability/suppression line, `setting.Warnings` in resolver order, then per-line marker diagnostics in file order.
  - Marker scanner recognizes both exact markers case-sensitively, both case-insensitive near-miss forms, and still ignores earlier stages/heredocs/continuations; the first recognized final-stage marker positions the block (later marker lines stay inert comments). Existing Docker marker messages remain unchanged for existing tests; Compose warnings use `<capability>: <on|off> (<source/outcome>); project Dockerfile asks for ...` and cross-capability warning uses the Task 1 message.
- [ ] **Step 1: Write failing parser/diagnostics tests.** Cover: generic Docker and Compose marker kinds; marker-only Compose enables both; both markers congruent; explicit Docker false + Compose marker -> both off with warning; explicit Docker false + Compose true -> both on with override warning; explicit Compose false + Compose marker -> Compose off (Docker follows its own signals); explicit Docker true + Compose marker -> both on; earlier-stage Compose marker; case near-miss; heredoc/continuation inert; `setting.Warnings` ordering; no-Docker/no-Compose unchanged.
- [ ] **Step 2: Run failing tests** `go test -tags microsandbox_ffi_path ./internal/sandbox/image -run 'Test(Parse|Diagnose|NearMiss|Effective|Inject)'` and verify expected failures.
- [ ] **Step 3: Implement marker scanning/parsing, effective functions, diagnostic fields/messages, and warning composition.** Keep `RenderDockerfile` pure and make no plugin-stage changes yet beyond whatever Docker enablement the corrected effective functions produce.
- [ ] **Step 4: Run the focused image tests and verify pass.** Update existing marker/parser assertions where the stored marker field now carries either marker kind.
- [ ] **Step 5: Commit** the parser/diagnostics changes with `"add docker-compose marker and divergence warnings"`.

---

### Task 3: Render buildx/compose stages, plugin symlinks, and adoption checks

**Files:**
- Modify: `internal/sandbox/image/dockerfile.go`, `internal/sandbox/image/project_dockerfile.go`
- Tests: `internal/sandbox/image/dockerfile_test.go`, `internal/sandbox/image/project_dockerfile_test.go`

**Interfaces:**
- Consumes: Task 2 effective/resolution functions and `parsedProjectDockerfile` marker position.
- Produces:
  - Constants `buildxStageAlias = "agents-sandbox-buildx"`, `composeStageAlias = "agents-sandbox-compose"`, `buildxVersion = "v0.39.1"`, `composeVersion = "v5.8.1"`, `pluginDir = "/usr/libexec/docker/cli-plugins"`, `stagedPluginDir = "/opt/agents-sandbox/staged-plugins"`, `buildxBinary = "/opt/agents-sandbox/staged-plugins/docker-buildx"`, `composeBinary = "/opt/agents-sandbox/staged-plugins/docker-compose"`.
  - `buildxStage()`, `composeStage()`, updated `dockerMergeBlock(compose bool) string`, updated `injectDockerBlock(bodyLines, markerAt, docker, compose bool)`, updated `runnerStage(a, baseAlias, body, docker, compose, dockerInjected bool)`.
  - `renderValid` emits `buildxStage()` whenever Docker is effective on and `composeStage()` only when Compose is effective on; reserved stage aliases include both new aliases; `agents-sandbox-docker` copy plus one file copy for each enabled plugin, then a root `RUN` creating `install -d /usr/libexec/docker/cli-plugins`, probing `docker buildx version`/`docker compose version`, linking only when the probe fails and the target is absent, failing on a broken pre-existing target or post-link probe failure, then `dockerAdoptionBlock()`.
- [ ] **Step 1: Write failing render tests.** Assert: buildx stage appears with Docker even without flags; Compose stage absent unless enabled; stage order/pin ARGs/exact download URLs and arch mapping; Compose marker positions the combined block; later marker lines are inert; no Docker image contains neither plugin stage/binary; reserved aliases rejected; plugin block contains probes, no-overwrite checks, symlink targets, and post-link failures; no duplicate binary COPY.
- [ ] **Step 2: Run failing render tests** `go test -tags microsandbox_ffi_path ./internal/sandbox/image -run 'TestRenderDockerfile|TestInjectDockerBlock'`.
- [ ] **Step 3: Implement stages, merge/injection changes, reserved aliases, and plugin probe/link shell block.** Keep the download commands on the tool base (`agents-sandbox-toolbase`) with the existing build CA env; keep Compose optional and buildx unconditional with Docker.
- [ ] **Step 4: Run the render tests and verify pass**, including existing Docker render/caching tests after updating helper calls (`dockerMergeBlock`/`injectDockerBlockForTest`) for the new Compose argument.
- [ ] **Step 5: Commit** with `"render buildx and optional compose plugin stages"`.

---

### Task 4: Identity labels, build arguments, and inspect decisions

**Files:**
- Modify: `internal/sandbox/image/dockerfile.go`, `internal/sandbox/image/build.go`, `internal/sandbox/image/docker_build.go`, `internal/sandbox/image/inspect.go`
- Tests: `internal/sandbox/image/dockerfile_test.go`, `build_test.go`, `docker_build_test.go`, `inspect_test.go`, `helpers_test.go`, `preview_test.go`

**Interfaces:**
- Consumes: Task 3 render signature/variables and Task 2 effective functions.
- Produces:
  - `imageIdentity.Compose string`; `composeLabelKey = "org.agents-sandbox.identity.docker-compose"`; `composeArg = "IDENTITY_DOCKER_COMPOSE"`; `computeImageIdentity(project []byte, agentVersion string, docker, compose bool) imageIdentity`; `finalizationBlock` declares/publishes `IDENTITY_DOCKER_COMPOSE` and the label.
  - `validBuildPlan` passes `project.effectiveDocker(docker)` and `project.effectiveCompose(docker)` into identity; `changedIdentityReasons` reports `"docker-compose changed"`; `hasIdentityLabels` includes the new label.
  - `userBuildArgs` adds `composeArg` always; adds `BUILDX_VERSION` when `req.docker.Enabled` (same condition as `DOCKER_VERSION`) and `COMPOSE_VERSION` when `req.docker.Compose`; rendered stage ARG defaults remain authoritative.
- [ ] **Step 1: Write failing identity/build-arg tests.** Cover: identity changes on Compose toggle; label/arg values for on/off and Docker-off Compose-off; Compose marker without raw Compose flag leaves `COMPOSE_VERSION` to the ARG default; changed-reason reporting; existing Dockerfile auto-build decision on plugin pin/no-plugin changes; single-copy identity label expectations in `helpers_test.go`.
- [ ] **Step 2: Run failing tests** `go test -tags microsandbox_ffi_path ./internal/sandbox/image -run 'Test(Compute|BuildReasons|UserBuildArgs|EnsureImage|RenderDockerfile)'`.
- [ ] **Step 3: Implement identity fields, finalization labels/args, build args, and inspect reasons; update mechanical call sites and test helpers for the extra boolean/argument.**
- [ ] **Step 4: Run the image package tests and verify pass.**
- [ ] **Step 5: Commit** with `"record docker-compose identity and plugin build args"`.

---

### Task 5: Documentation, brain contracts, and changelog fragment

**Files:**
- Modify: `docs/runner-image.md`, `docs/configuration/launcher.md`, `docs/commands.md` (and check `docs/troubleshooting.md`/Docker recipes wording)
- Modify: `.operator-shared/specs/runner-image/docker-engine.md`, `.operator-shared/specs/runner-image/image-composition.md`, `.operator-shared/specs/testing/release-surface-testing.md`; check cross-references in `buildkit-build.md`/`guides/buildkit-engine-compatibility.md`
- Delete: `.operator-shared/plans/2026-12-17-docker-buildx-compose-design.md`; remove its `catalog.md` entry; add/update this plan's catalog entry only while the plan is live
- Create: `changelog.d/<PR-number>.added.md` once the PR number is known (placeholder only in local draft; do not edit `CHANGELOG.md`)

**Interfaces:**
- Consumes: Task 1–4 behavior and global constraints.
- Produces: user-facing docs matching the implemented flags/markers/warnings and durable brain clauses folded into the owning specs; `make check-docs`/`make brain-check` passing.
- [ ] **Step 1: Update the docs.** Remove “`buildx` and `docker compose` are not installed”; document buildx-with-Docker, `# agents-sandbox:docker-compose`, config/env/flag, precedence/implication, divergence warnings, stage pin/cache behavior, and the `docker compose` CA limit. Add the `docker-compose` row to `launcher.md`, command/flag entries and build description to `commands.md`.
- [ ] **Step 2: Fold the design clauses into the brain contracts.** Update `docker-engine.md` (buildx default, Compose capability, stages/plugin paths/adoption/diagnostics, identity), `image-composition.md` (stage aliases/pins/tool contract and the host-builder non-goal clarification), and `release-surface-testing.md` Docker smoke expectation. Remove the design plan file and its catalog entry; keep this plan cataloged until the work lands.
- [ ] **Step 3: Add the changelog fragment** using the PR number when available (per `specs/ci/changelog-fragments.md`).
- [ ] **Step 4: Verify docs/brain** with `make check-docs` (or `make brain-check` + docs linkcheck) and fix any dangling links/entries.
- [ ] **Step 5: Commit** docs/brain/changelog changes together with `"document docker buildx default and compose plugin"`.

---

### Task 6: Real build/msb verification and final checks

**Files:**
- Modify: `internal/sandbox/image/render_integration_test.go` (or add the package's existing integration-tag render test file for real builds)
- Modify: `test/msb/startup/docker_storage_msb_test.go`; inspect `test/msb/journeys/docker_in_sandbox.go` for a buildx assertion
- Tests: integration build tags + `msb` smoke/journey

**Interfaces:**
- Consumes: complete renderer/plugin behavior from Tasks 1–5.
- Produces: real-image assertions that `docker buildx version` works, plain `docker build` uses BuildKit without the legacy warning, `docker compose version` works only with Compose enabled, base-provided plugins are preserved, and rootless/fuse-overlayfs—and `vfs` fallback where tested—builds still succeed.
- [ ] **Step 1: Add integration assertions.** In the integration-tagged render build helper, run `docker run --rm <runner-image> docker buildx version`, run an in-image BuildKit-only Dockerfile/plain `docker build` where feasible, and for a Compose-enabled image assert `docker compose version`; verify a custom base with a pre-existing plugin path is not overwritten. Cover Docker-disabled image has no plugin stages.
- [ ] **Step 2: Extend msb smoke coverage.** In `docker_storage_msb_test.go`, assert `docker buildx version` succeeds and plain `docker build` output contains no `DEPRECATED: The legacy builder`; keep the rootless escape and layered build checks. Add the buildx check to the docker-in-sandbox journey script if it fits the existing result contract.
- [ ] **Step 3: Run the real verification.** Run focused unit/flow tests, `make check`, `make compile-all`, the relevant integration build suite (`make test-integration` scope that builds runner images), and `make test-msb` where KVM/network is available; record any environment-only skips and verify the `vfs` fallback path separately.
- [ ] **Step 4: Run lint/format and final gate.** `make fmt`, `make lint`, `make check`; ensure no legacy-builder warning or plugin duplication in test output.
- [ ] **Step 5: Commit** with `"verify buildx and compose plugins in real sandboxes"`.

---

## Self-review notes

- Spec coverage: capability resolution/warnings (Tasks 1–2), markers/placement/diagnostics (Task 2), stages/plugin discovery/adoption (Task 3), identity/build args/inspect (Task 4), docs/brain/changelog (Task 5), real builds/msb/final gates (Task 6).
- The design spec remains the source of truth until Task 5 folds its durable clauses into the owning specs and deletes it; do not leave a spec citing the deleted design.
- Tests to update mechanically when `DockerSetting` and `computeImageIdentity` signatures change: `internal/runoptions/runoptions_test.go`, `cmd/agents-sandbox/cli_build_test.go`, `internal/sandbox/image/helpers_test.go`, `dockerfile_test.go`, `inspect_test.go`, `preview_test.go`, `build_test.go`, `docker_build_test.go`, `project_dockerfile_test.go`, and any integration literals.
