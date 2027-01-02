---
description: 'Contract for the BuildKit runner-image build path and its engine-selected classic fallback - the builder is chosen once per build from the daemon''s `Builder-Version` ping (dockerd family -> BuildKit, podman -> classic), the BuildKit client reaches the daemon''s embedded builder over the `/grpc`+`/session` hijack, and a config-driven cache import/export surface (`type=registry` against GHCR) makes the CI integration build cacheable.'
read_if: 'Changing how the runner image is built, the builder selection, `buildImage`/`buildDockerImage`, the docker seam''s `DialHijack`, `image-cache-from`/`image-cache-to`, or the BuildKit client wiring; diagnosing a runner-image build that used the wrong builder, a base-image pull/auth failure on the BuildKit path, or a fallback that did not happen.'
---

# BuildKit runner-image build

The runner image is built through one of two builders, chosen per build from the engine. The BuildKit path is what
lets the CI integration build export and restore a cache; the classic path is retained so podman keeps working. The
source-backed engine compatibility matrix is `../../guides/buildkit-engine-compatibility.md`. Content addressing
(`ImageInfo`, the msb load decision) is `image-build.md`; the rendered Dockerfile is `image-composition.md`.

## Builder selection

`buildImage` reads the daemon's recommended builder once per build command from
`docker.Client.Ping(ctx).BuilderVersion` (the `Builder-Version` response header):

- `build.BuilderBuildKit` (`"2"`) -> the BuildKit path. The dockerd family (Docker Engine, Docker Desktop, colima's
  docker runtime, OrbStack, Rancher Desktop in moby mode, Lima's docker template) advertises this.
- `build.BuilderV1` (`"1"`) or empty -> the classic path, unchanged. podman's compat `/ping` advertises `"1"`.

Selection is **engine-gated only**. A BuildKit build failure is returned as-is (bar the cache-blob retry under
[Build cache](#build-cache)); the launcher never retries with the classic builder. A silent downgrade would hide a real failure and, on the cache surface below, silently stop
exporting the cache. The ping is advisory (moby documents `Builder-Version` as a recommendation), so the contract is
"the daemon says BuildKit, so we ask for BuildKit" — not a capability probe.

## The BuildKit path

The BuildKit path uses `github.com/moby/buildkit/client` and reaches the daemon's **embedded** BuildKit through the
Docker API's hijack endpoints, the way buildx's `docker` driver does: `DialHijack("/grpc", "h2c", meta)` for the
control connection and `DialHijack("/session", proto, meta)` for the session. The `docker.Client` seam therefore
grows a `DialHijack` method; there is no separate gRPC address for the embedded builder.

A BuildKit **session** carries what the classic build got from the daemon:

- the build context, from a temp directory holding the rendered Dockerfile plus `buildContextFiles()` (the same
  single source of truth the classic context tar uses), transferred by filesync;
- registry auth, from the user's docker credential configuration, so a private base image resolves on this path as it
  does on the classic path.

The build runs the **`dockerfile.v0`** frontend and exports with the daemon's **`moby`** exporter under the project's
Docker tag (`naming.DockerImageRef`), so the produced image is indistinguishable from the classic path's:
`ImageInspect` reads back the same `Digest`, and every downstream consumer (the msb load decision, prune, reconfig)
is builder-agnostic. `NoCache` maps to BuildKit's no-cache; each build arg maps to a `build-arg:<name>` frontend
attribute.

The BuildKit dependency is not on `moby/moby`, so it adds no conflict with the split `moby/moby/api` +
`moby/moby/client` modules the launcher already uses.

## Build cache

The BuildKit path accepts cache **import** and **export** entries (`client.CacheOptionsEntry`). They are a build-time
optimization only:

- A cache miss never changes the produced image and never fails the build.
- A solve with an import configured whose error text names a failed blob copy (`failed to copy: httpReadSeeker`;
  observed when the registry session lapsed during a long uncached step) runs once more on the same builder without
  the import, keeping the export, and announces the retry with the first error. The match is on the text, so a
  non-cache blob failure retries too and fails again. Any other failure, a failure with no import, or a cancelled
  context surfaces after one solve.
- Import and export are configured separately: the read-only `integration` job restores an existing cache on a PR
  (including a `run-integration` preflight), a merge-group run, or a `workflow_dispatch` without publishing one; the
  main-push writer job both **imports** the previous chain and re-exports only the layers the build changed, so a main
  push is an incremental export rather than a cold rebuild and re-seed; and a release tag neither reads nor writes, so a
  green release proves a from-scratch build.
  Main is the single writer; every other run is restore-only, so a cache a PR run *creates* (keyed to a throwaway ref,
  invisible to main and sibling PRs) can never be published. The cold from-scratch build is proven by the scheduled
  `integration-fresh` job and by the release tag.
- The cache is off unless configured; a normal local build carries none.

The concrete backend the CI uses is `type=registry` against GHCR
(`ghcr.io/<owner>/agents-sandbox:buildcache`), whose exporter and importer are BuildKit's
(`cache/remotecache/registry`). Its credentials come from the BuildKit **session**'s registry-auth provider: the CI
logs in with `docker login ghcr.io` before the build, and `newBuildKitSession` loads the user's docker credential
configuration into the session, so the launcher carries no registry-cache attributes itself. GHCR has no Actions
cache-budget cap, which is why the backend moved off `type=gha`: a `mode=max` export of this multi-stage render is
~10 GB, the repository's whole Actions cache budget, so each main push evicted the previous cache.

The `gha` backend, by contrast, reads the cache url and token from the **entry attributes** — the embedded builder
runs in the engine daemon and never sees the step's environment — so the launcher fills `url` ← `ACTIONS_CACHE_URL`,
`url_v2` ← `ACTIONS_RESULTS_URL`, and `token` ← `ACTIONS_RUNTIME_TOKEN` for a `gha` entry, leaving an attribute the
spec sets explicitly untouched. `type=gha` is no longer the CI backend; a `gha` spec still works locally.

### Configuration

One config key per direction, `image-cache-from` and `image-cache-to` (each a single spec string, env-bound, with no
CLI flag), holding one BuildKit cache spec such as
`type=registry,ref=ghcr.io/<owner>/agents-sandbox:buildcache,mode=max`. A spec is passed through whole — it contains
commas (`type=`, `ref=`, `mode=`), so the keys are deliberately not `[]string` (which would comma-split an env value).
The spec's fields are parsed as CSV, so a value carrying a comma is quoted (`type=local,"dest=/tmp/cache,run"`); only
that quoting is interpreted, every type and attribute value still passes through uninterpreted. Empty — the default —
means no entry. The CI sets `image-cache-to` only in the main-push writer job (the single writer), and
`image-cache-from` on the read-only `integration` job's restoring runs — a PR (including a labeled preflight), a
merge-group run, or a `workflow_dispatch` — and in the writer too, which imports the previous chain before re-exporting
the changed layers; a release tag sets neither, so it builds from scratch. A reader restores without publishing, so a PR or dispatch never writes a throwaway
cache. The cache spec syntax is
BuildKit's. Config-key registration (the golden
env-key list, docs) follows `../configuration/config-keys.md`.

The integration suite keys each build's spec to its own cache location before handing it to BuildKit (the helper
appends the build's image tag to the spec's `scope`, or to a registry `ref`'s tag). The CI job gating and this
reader-restore/writer-import split are owned by `../ci/ci-pipeline.md`.

Both the `run` path and the standalone `build` command honor the cache keys, so a
prebuild that drives `build` (the `msb` suite's image prebuild) restores and exports the configured cache. The
`msb` suite keys its own spec per image (`test/msb/driver/buildcache.go`) and reaches `build` through the
suite-namespaced `AGENTS_SANDBOX_MSB_IMAGE_CACHE_FROM`/`_TO` overrides, which the driver rewrites to the launcher keys
in the prebuild child; the workflow's cache ref is its own, so it cannot collide with the integration writer's. The
volume ops set the keys to nil: they seed from an image and never publish or consume a cache. See
`../ci/hosted-msb-workflows.md` ("The hosted msb workflows").

## Engine contract

- **BuildKit** (advertises `2`): the dockerd family above. A user Dockerfile using BuildKit-only syntax (heredoc
  `RUN`, `RUN --mount`) builds here.
- **Classic** (advertises `1`): podman (CLI, Podman Desktop, podman machines). Such a Dockerfile fails here; that
  divergence is documented in `docs/troubleshooting.md`.
- **Unsupported** (no Docker API): colima `--runtime containerd`, Rancher Desktop's containerd mode — unchanged by
  this feature.

## Invariants

- Builder selection is from the ping alone; no per-image probing and no retry into the other builder.
- For a given render and cache state the two paths produce the same image content; `ImageInfo` is the only interface
  downstream code sees, so no caller branches on the builder.
- The classic path stays exercised (the `integration-podman` CI job), so the fallback cannot rot unnoticed.
- The cache never changes the produced image. A miss — no entry, or a chain that matches nothing — is silent, but a
  ref that cannot be *resolved* is fatal: BuildKit fails the solve when the cache import is unreachable or
  unauthorized (observed as `failed to fetch anonymous token … 403`), so a registry cache's credentials must stay
  valid.

## Non-goals / limitations

- Windows native images are out of scope (the launcher targets Linux and macOS Apple Silicon).
- The render and the content-addressed reference are unchanged; only the builder that consumes the render changes.
- The BuildKit path is verified by `make test-integration` / `make test-msb`, against the docker engine the launcher
  talks to — on a host or in a nested-virt sandbox.
