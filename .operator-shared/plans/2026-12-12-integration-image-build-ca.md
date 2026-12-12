---
description: TDD plan for #1147 — make the runner-image integration builds adopt the production build-CA bundle and make the Fedora project-body fixtures trust it, so `make test-integration` passes in a TLS-intercepted dev VM.
read_if: Changing `assembleBuildCACertificates`/`buildCASourcePaths`, `testBuildRequest`/`buildDockerfileTagOutput`, or the Fedora bodies in `internal/sandbox/image/render_integration_test.go`; the release skill's `make test-integration` caveat; diagnosing `SSL certificate problem: self-signed certificate in certificate chain` from a runner-image build inside an intercepted VM.
---

# Integration image builds adopt the build CA (#1147)

## Problem

`make test-integration` cannot validate runner-image builds inside an intercepted agents-sandbox VM. The production
build path adopts the interception CA (`buildFromPlan` → `assembleBuildCACertificates` → the synthetic build context's
`agents-sandbox-build-ca.crt`, trusted only in the tool stages), but the integration helpers build from a
`testBuildRequest` with `buildCACertificates` empty. The tool base's `if [ -s … ]` block is skipped and the agent
installer's HTTPS fetch fails certificate verification.

The issue's literal fix — call `assembleBuildCACertificates` in the helper — does not work on its own:

- `internal/sandbox/image/main_test.go` sets `buildCASourcePathsOverride = func() []string { return nil }` in `TestMain`,
  so in the whole test binary (unit *and* `integration`-tagged tests) discovery returns nothing. The helper must bypass
  the override deliberately, not inherit it.
- Mutating that package-global back to production from a helper is racy: `make test-integration` runs with
  `-parallel 4` and several image tests call `t.Parallel()`, so concurrent subtests would read and write the global
  (`-race` flags it even when the value is identical). A mutable global also has no place in a pure assembly step.
- The same suite also builds Fedora project bodies (`dnf install`) in the *final* stage, which the tool-stage trust does
  not cover. Those fail in an intercepted VM even after the helper fix.

## Evidence from the dev VM (2026-12-12)

- `/.msb/tls/ca.pem` is present; the VM's config is `network.profile: public` (interception implied by secrets).
- A container with no build CA (`docker run fedora:latest curl …`) fails `curl: (60) self-signed certificate in
  certificate chain` against both `opencode.ai/install` and `mirrors.fedoraproject.org`.
- `dnf -q install -y curl` inside that container fails downloading its metalink with the same error.
- Adding the context bundle and running
  `cp agents-sandbox-build-ca.crt /etc/pki/ca-trust/source/anchors/ && update-ca-trust` makes `dnf install` succeed on
  Fedora.
- Debian trixie-slim's apt sources are `http://deb.debian.org/...`, so the Debian `apt-get` fixtures are not
  intercepted and need no CA.

## Contract (what must be true when this lands)

- **One assembly contract.** `assembleBuildCACertificates` reads exactly the source list it is given: configured files
  in order, then discovered sources. Production passes `buildCASourcePaths()` (the override-aware resolver);
  the integration tests pass `productionBuildCASourcePaths()` so they read the real runtime CAs regardless of the
  unit-test override.
- **The integration build request carries the bundle.** Every integration build of a rendered runner Dockerfile that
  runs a network-fetching `RUN` step sets `req.buildCACertificates` to the production bundle. A non-intercepted host
  yields an empty bundle and the context file stays empty; behaviour there is unchanged.
- **Project-body fixtures that fetch over HTTPS install the context CA themselves**, guarded by `[ -s … ]`, because the
  launcher deliberately keeps the tool-stage trust out of the final image. The fixtures keep testing a non-Debian
  (`dnf`) base; the trust step is fixture scaffolding, not the renderer.
- **No production behaviour changes.** The rendered Dockerfile, the CA discovery set, and the tool-stage-only trust
  stay as they are.
- **`make test-integration` passes both intercepted (this VM) and non-intercepted (host/CI).** The release skill no
  longer tells maintainers to run it outside the VM.

## Decisions

- **Parameterize the discovered source list instead of reading the global inside assembly.**
  `assembleBuildCACertificates(configured []string, projectRoot string, discovered []string)`. `buildFromPlan` passes
  `buildCASourcePaths()` exactly as today; the integration helper passes `productionBuildCASourcePaths()` (already
  exists; `TestProductionBuildCASourcePaths` pins it). This removes the hidden global from the pure assembly step and
  makes the deliberate host read explicit at the caller. Alternatives considered:
  - a second entry point (`assembleBuildCACertificatesFrom(…, sources)`) — smaller diff, two names for one assembly;
  - temporarily restoring `buildCASourcePathsOverride` — rejected: racy under `t.Parallel()` and it would let unit
    tests in the same binary read the VM's CA;
  - routing the helper through `buildFromPlan` — rejected: it also resolves the base digest (an inspect/pull the test
    does not need), needs a `termio.UI` and the cache settings in `BuildOptions`, and changes the helper's contract
    beyond CA adoption. `TestBuildRequestCarriesBuildCACertificates` pins the configured-file wiring only; passing
    `buildCASourcePaths()` to the new parameter must get its own test (Task 1), or a regression to `nil` stays green.
- **Keep `testBuildRequest` unchanged.** It is used broadly by unit tests, which must not read `/.msb/tls/*`. Add an
  integration-only *bundle* helper and assign `req.buildCACertificates` at the build sites.
- **Only Fedora fixtures need the body-level trust step.** Debian's apt is plain HTTP; `node`, `docker`, and agent
  installs run in tool stages and are covered by the request bundle.
- **Keep the scratch/COPY-only BuildKit integration tests on `testBuildRequest`.** They run no fetching `RUN` step. A
  base-image pull does not depend on the build-context bundle: agentd installs the interception CA into the VM's
  system store and the in-VM dockerd verifies pulls against it (`docs/recipes/docker-ca-trust.md`).

## Tasks (test-first)

1. **Make the discovered sources an argument.**
   - Change `assembleBuildCACertificates` in `internal/sandbox/image/docker_build.go` to take `discovered []string` and
     iterate it instead of calling `buildCASourcePaths()`; update its doc comment, which currently says it reads "the
     CAs the running environment publishes".
   - `buildFromPlan` (`build.go`) passes `buildCASourcePaths()`.
   - Rewrite the `assembleBuildCACertificates` tests in `docker_build_test.go` to pass their stub slice directly; keep
     `stubBuildCASources` only for the `buildFromPlan` tests in `build_test.go`.
   - Add/extend a test proving the discovered order is preserved and an absent path is skipped (`nil` and missing
     entries).
   - Add the discovery-wiring test: stub discovery with a real PEM (`stubBuildCASources`), call `buildFromPlan` with no
     configured CA, and assert the discovered certificate lands in the captured BuildKit context — reuse
     `TestBuildRequestCarriesBuildCACertificates`'s fake solver. Without it, `buildFromPlan` passing `nil` instead of
     `buildCASourcePaths()` would keep the unit suite green.

2. **Give the integration builds the production bundle.**
   - Add an `integration`-tagged helper in `internal/sandbox/image/render_integration_test.go`:
     ```go
     // integrationBuildCACertificates resolves the bundle exactly as production
     // does. TestMain blanks buildCASourcePaths so unit tests never read a dev
     // VM's runtime; these tests deliberately read it, because the suite must
     // exercise the trust an intercepted user's build gets.
     func integrationBuildCACertificates(t *testing.T) string {
         t.Helper()
         bundle, err := assembleBuildCACertificates(nil, "", productionBuildCASourcePaths())
         if err != nil {
             t.Fatalf("assemble build CA certificates: %v", err)
         }
         if bundle == "" {
             t.Logf("no build CA discovered from %v; this host is not intercepted", productionBuildCASourcePaths())
         }
         return bundle
     }
     ```
   - Add an integration test of the helper's engine path that does not depend on a network fetch or the layer cache:
     build `FROM scratch` + `COPY agents-sandbox-build-ca.crt /ca.crt` through `buildImage` with the helper bundle,
     then `docker create` the image and `docker cp` `/ca.crt` out (scratch has no shell to `docker run`), comparing it
     to the bundle. Skip when the bundle is empty (a plain host). A cached build can mask a dropped request wiring;
     this one cannot.
   - Set `req.buildCACertificates = integrationBuildCACertificates(t)` in `buildDockerfileTagOutput` (covers
     `buildDockerfile`, `buildDockerfileTag`, and every cache/agent test through them).
   - Use the same assignment for the two direct `buildImage` calls, hoisting each inline request to a local first:
     ```go
     req := testBuildRequest(...)
     req.buildCACertificates = integrationBuildCACertificates(t)
     ```
     `TestRenderDockerfileMissingGuestToolFailsBuild` (opencode installs via `https://opencode.ai/...`) and
     `TestRenderDockerfileMissingRuntimeLibFailsBuild` (hermes's installer downloads Node) both fetch before the check
     they assert, so both need the bundle.
   - Leave `buildkit_integration_test.go` and `buildkit_session_auth_integration_test.go` alone.
   - The new helper is `integration`-tagged, so `make compile-all` is the docker-free compile check.

3. **Make the Fedora project-body fixtures trust the context CA.**
   - Add a fixture constant (naming it once, so the six bodies stay identical):
     ```go
     const trustBuildCAInFedoraBody = "COPY " + buildCACertificatesAsset + " /tmp/" + buildCACertificatesAsset + "\n" +
         "RUN if [ -s /tmp/" + buildCACertificatesAsset + " ]; then \\\n" +
         "      cp /tmp/" + buildCACertificatesAsset + " /etc/pki/ca-trust/source/anchors/ && \\\n" +
         "      update-ca-trust && rm -f /tmp/" + buildCACertificatesAsset + "; fi\n"
     ```
   - Prepend it after the `FROM fedora:latest` line in: `TestRenderDockerfileBuilds`'s
     `custom-base-fedora-docker` and `custom-base-docker-marker`, `TestRenderDockerfileBuildsEveryAgent`'s
     `custom-fedora`, both bodies in `TestRenderDockerfileToolLayersStayCached`, and the body in
     `TestRenderDockerfileAgentVersionRebuildsInstall`.
   - The context file is empty on a non-intercepted host, so the block is a no-op there; on an intercepted host it is
     the one public certificate the build context already carries. `TestRenderDockerfileToolLayersStayCached` still
     expects the tool-stage `RUN`s to stay cached — the trust step is in the body layer and must not affect them.
   - This task has no red state on a non-intercepted host; its gate is the intercepted dev-VM run, and the block must
     be present in all six bodies so none is left failing there.

4. **Update the durable docs once the suite is green.**
   - `.agents/skills/release/SKILL.md`: drop the "run `make test-integration` outside the intercepted VM" caveat; keep
     only the user-build note if useful (a project body you author still needs `docs/recipes/docker-ca-trust.md`).
   - `specs/testing/test-isolation.md`, "Deliberate real-state reads": the section opens by calling the integration image
     tests "the one sanctioned exception"; rewrite that to cover both deliberate reads — the real root-state agent
     version and the production build-CA discovery (discovered paths only, never configured files) — and state the
     invariant: the suite builds with the production bundle so it exercises the trust an intercepted user's build gets.
   - `internal/sandbox/image/main_test.go`: the `TestMain` comment says the override exists "so no test reads a dev VM's
     `/.msb/tls/*`". Narrow it to *unit* tests, since the integration helper deliberately reads the production paths.
   - `specs/runner-image/image-build.md` / `image-composition.md`: no change expected beyond the build-time CA trust
     clause already there; confirm the parameterized assembly is not a contract change.
   - `changelog.d/<PR>.changed.md` for the `internal/sandbox/image` change, in the PR that lands it.

## Verification

- In this dev VM: `scripts/with-run-lock.sh` around a focused
  `CGO_ENABLED=1 go test -tags 'integration microsandbox_ffi_path' -count=1 -timeout 60m ./internal/sandbox/image/`
  (the bare `go test` bypasses the per-checkout lock), then `make test-integration`. Every runner-image build now
  passes TLS, including the Fedora bodies.
- A warm builder cache can mask a broken request wiring: a fully cached build never re-runs the fetching `RUN`. The
  first post-fix run is uncached for the tool base because the CA bundle changes its `COPY` layer, and the scratch
  context test above pins the helper independently; do not treat a cached green suite alone as proof.
- On a non-intercepted host or the CI `integration` job: the same suite passes; the discovered bundle is empty and the
  Fedora trust block no-ops.
- `make compile-all` for the integration-tagged helper without a docker daemon.
- `make check` (lint, full tests, doc/brain gates) after the edits; `make brain-check` for this plan's catalog entry;
  `make changelog-presence MODE=branch` once the branch holds the changelog fragment.
- Sanity check that an intercepted failure is still diagnosable: the build-error tail still shows the engine's own
  certificate error, and `TestProductionBuildCASourcePaths` still pins the discovery set.

## Risks

- The Fedora fixture images now carry the interception CA in the stage the runner builds `FROM`; harmless test state,
  but it means those fixture images are no longer "plain Fedora".
- `buildDockerfileTagOutput` sets the bundle for every integration build, including the Debian cases that fetch only over
  HTTP; each of those now reads `/.msb/tls/*` on the host. The read is skipped per missing file, so a plain host pays
  nothing.
- The interception CA could rotate between the two builds in `TestRenderDockerfileToolLayersStayCached` and
  `TestRenderDockerfileAgentVersionRebuildsInstall`, invalidating the tool layer the former expects to stay cached.
  Rotation mid-test is rare; the failure names the stage, so it is diagnosable rather than silent.

## Non-goals

- Trusting the interception CA in the final image or in a user's project body automatically; the body recipe remains
  manual and documented. The fixture's `COPY` of the launcher-internal `agents-sandbox-build-ca.crt` is test
  scaffolding, not a supported user recipe.
- A deterministic synthetic-TLS integration test for discovery. The suite exercises discovery only by running
  intercepted, exactly like the user path; unit tests pin the assembly and the `BuildOptions` → request wiring.
- Changing the CA discovery set (owned by `specs/runner-image/image-composition.md`) or reading
  `AGENTS_SANDBOX_BUILD_CA_CERTIFICATES` from the test helper (configured files stay unit-tested through
  `buildFromPlan`).
