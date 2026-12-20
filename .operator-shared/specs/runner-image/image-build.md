---
description: 'Contract for the runner-image build and its microsandbox cache - which agent version is baked, when the image is (re)built and when Docker''s layer cache is bypassed (`BuildOptions.Force`), the lazy msb load decision over a content-addressed reference (`<slug>:<agent>.<contentid>`, with the Docker tag kept stable), `ParseImageTag`/ownership round-trip, and the build''s side of image retention.'
read_if: 'Changing image build/caching, `image.rebuild` deferred rebuilds, `PlanImage`/`BuildImage`, `MaterializeBackground`, the build-time CA bundle (`buildCACertificates`/`buildCACertificatesAsset`, assembled from `build-ca-certificates` and the sandbox-published CAs, delivered as a build-context file, trusted only in the tool stages and kept out of the content identity), `buildDecision`/`buildReasons`/`BuildOptions.Force`/`--rebuild`, `image.EnsureImage`/`Build`/`EnsureLoaded`/`ImageInfo`, `prepare.ResolveAgentVersionForBuild`/`resolveBuildVersion`/`recoverAgentVersion`, a profile''s `LatestVersion`/`NewerThan`, `naming.RunnerImageRef`/`ImageIdentity`/`ParseImageTag`, `state.ImageReferences`, or the volume subcommands'' image handling; or diagnosing an unexpected `loading image … into microsandbox` on a `run`/`shell`; or a build failure''s message or its network/DNS hint, or the proxy settings forwarded to the build.'
---

# Runner image build and content addressing

How the rendered Dockerfile is arranged into stages (so layer caching works as assumed here) is owned by `specs/runner-image/image-composition.md`.

## Plan and materialize

`PlanImage` computes the target without building: it resolves the agent version, renders the Dockerfile, derives the
source signature/content identity, and inspects the local stable Docker tag to produce `ImagePlan{Tag, AgentName,
AgentVersion, DockerfileID, NeedsBuild, Reasons, Current, HasCurrent}`. A present tag yields the current `ImageInfo`
even when stale. The unexported snapshot fields hold the approved build inputs (rendered Dockerfile, build options,
agent, project slug) so `BuildImage` materializes that snapshot rather than re-reading caller inputs.

`BuildImage` takes the per-key image-build lock (waiting cancellably under the caller's context, so a cancelled drain
settles lock acquisition and lets failure cleanup run), refreshes the snapshot identity's local base provenance under
the lock, re-runs the build decision against the snapshot, skips the build when a concurrent builder already made the
desired image current, and otherwise builds the approved rendered Dockerfile and inspects the tag, returning the new
`ImageInfo`. A deferred background plan also declines to publish if the stable Docker tag changed to another image after
the plan was captured: publishing an older captured target over a newer concurrent build would otherwise move the
next-start tag backwards. `EnsureImageWithClient` (and `image.EnsureImage`/`image.Build` for the eager callers: `build`,
volume operations, previews) composes the two: plan, then return `Current` when `NeedsBuild` is false, else build.

## Build decision vs cache bypass

The decision (`buildDecision`) makes two independent choices from one input, `BuildOptions.Force`:

- **Build at all:** `buildDecision` (`internal/sandbox/image/inspect.go`) short-circuits on `Force`, then `buildReasons` requests a build when the host Docker image is absent or its recorded `dockerfile-id` differs from the rendered one. The `dockerfile-id` label is the source signature (rendered Dockerfile + resolved agent version + every build-context file with its name, mode, and content; the files travel via the build context rather than the Dockerfile text, so each is folded into the signature for an edit to invalidate a warm image — see `specs/runner-image/image-composition.md`); a mismatch means the rendered recipe changed and triggers a build. It is a signature of the declared inputs, not a content identity: it deliberately excludes host-dependent inputs (the resolved base digest, the dev user's uid/gid, and the CA bundle carried as a build-context file, which trusts HTTPS only in the tool stages and is not installed in the runner), so a label match does not imply equal image bytes.
- **Bypass cache:** `Force` is passed through to `NoCache` on the Docker build.

So `Force` means **clean rebuild**: rebuild even when the identity matches, with `NoCache=true`. It is set only by an explicit user `--rebuild` on `build`, `run`, or `shell`.

A build triggered by a stale identity (changed project Dockerfile, agent version, or base) reuses Docker's layer cache. This is safe because each change is visible to Docker's cache key: the agent version is rendered as the agent stage's install `ARG` default (and also passed as a build arg), so it is part of the Dockerfile content and invalidates the agent install layer, and the `dockerfile-id` label lives after the agent install. An accepted agent upgrade is a version change, not a force: it rebuilds the install layer while keeping earlier layers cached. The node, docker, buildx, compose, and guest stages render their pinned versions the same way. The CA bundle is excluded from the `dockerfile-id` label, not from Docker's cache key: it is a build-context file consumed by the tool base's `COPY`, so a changed bundle still invalidates the tool stages that consume it whenever they are rebuilt. Because a CA-only change does not change `dockerfile-id`, withdrawing trust does not trigger a rebuild: an image built while the CA was trusted keeps the executables downloaded then. Recovery is an explicit `--rebuild` (no layer cache) plus a VM recreate on the new image.

## Load decision

`EnsureImageWithClient` returns an `ImageInfo{DockerTag, Ref, Identity, Digest, DockerfileID, Env, AgentVersion}`. `DockerTag` is the stable Docker tag; `Ref` is the content-addressed microsandbox reference (`<slug>:<agent>.<contentid>`, derived from `Digest`); `Identity` is the structured `naming.ImageIdentity{Slug, Agent, ContentID}` `Ref` is rendered from, so no caller parses a reference the launcher built; `Digest` is Docker's image ID (the `sha256:` config digest), `DockerfileID` is the source signature above, and `AgentVersion` is the release the image reports through its `agent-version` label (empty for a missing or non-release sentinel label). Loading into microsandbox is deferred to a separate `EnsureLoaded` call, so reconnecting to a running VM never pays the import cost.

`EnsureLoaded(ctx, client, info, ui)` decides from the msb cache only, never by inspecting host Docker. It tries three candidate references in reuse-preference order and reuses the first that already holds the content:

1. the content ref `info.Ref` (`<slug>:<agent>.<contentid>`);
2. the prefix-free name ref `info.Identity.NameRef()` (`<slug>:<agent>-latest`; a 0.6.0 install cached under it);
3. the legacy prefixed Docker-tag ref `info.DockerTag` (`agents-sandbox/runner-<slug>:<agent>-latest`, a pre-0.6 cache).

A cache hit on the content ref is trusted directly — its `<contentid>` already identifies the content — so no digest is read for it. The name and legacy refs do not encode content, so each is reused only when the digest microsandbox records equals `info.Digest`; a cached image with no digest is unknown content and is reloaded, never matched by the `dockerfile-id` label. A digest mismatch is never overridden by a matching label — the label is a source signature and can match while the bytes differ (base tag move + `--rebuild`). The runtime's recorded `config.digest` does not reliably equal Docker's image ID, so comparing it on the content ref would reimport the image on every run; trusting the content ref is what makes a repeated `run` reimport nothing. When no candidate matches, the Docker image is loaded under `info.Ref`; a load never removes a cached image first, because an existing VM may still reference it. The build/load split is deliberate: `run`/`shell` plan and materialize only when needed (an absent image, a `now`
disposition, or an ineligible path) and load lazily, only when a VM is actually created or recreated.

Which cached references a prune retains is owned by `../vm/lifecycle.md`; this section covers only the reference shape a build produces. The build-side consequence is that a rebuild under changed content leaves the previous content ref in the cache for the age rule, so a `build` followed by a `run` reimports nothing.

### Reference shape

The msb reference is a deterministic function of the image **content**; the Docker tag stays a stable name.

- **msb reference (content-addressed):** `<slug>:<agent>.<contentid>`, e.g. `myproject-1mjusbm3wikhb0:opencode2.9f2c1a7b4d6e0f31`. `<contentid>` is a short, lowercase, filesystem-safe encoding of the image content identity: the Docker image ID (the `sha256:` config digest) with the `sha256:` prefix stripped, truncated to a fixed-length prefix (16 hex chars is the working choice; collision risk within one project is negligible). The `:` and any `sha256:` prefix must not appear, because the reference is `<slug>:<tag>` and the tag charset is `[A-Za-z0-9._-]`.
- The `.` separates the agent from the content id. Agent names are `[a-z0-9-]` (`opencode2`, `pi`, `claude-code`), so `.` is unambiguous and round-trips.
- **Docker tag (unchanged, stable):** `naming.DockerImageRef(slug, agent)` → `<DockerImagePrefix><slug>:<agent>-latest`. Only the msb reference is content-addressed; the Docker tag keeps holding the latest build for the project/agent (Docker retags cheaply, and `buildDecision`/`docker.ImageInspect`/`ImageSave`/`readImageInfoFromDocker` keep working unchanged).

`image.EnsureImageWithClient` sets `ImageInfo.Ref` from the inspected Docker image ID (it already inspects the built image for `Digest`), not from `naming.RunnerImageRef`. `ImageInfo.DockerTag` stays the Docker tag. A preview (`--dry-run`) keeps reporting the Docker tag, which is known before the build; the content ref is not knowable pre-build and is not previewed.

#### Migration and reconfig tolerance

The candidate set above expands so an upgrade reimports nothing. Parsing (`naming.ParseImageTag`) remains only where a reference arrives from outside this process's own construction: the microsandbox image list (pruning, `image list`/`remove`) and CLI arguments.

The reconfig plan's image comparison (`reconfig.sameImageRef`) takes the desired image as the structured identity and the persisted `cfg.Image` as the one reference that must be parsed (it is read back from the VM). It treats the content, prefix-free-name and prefixed-Docker-tag spellings of one `(slug, agent)` as the same image, so a VM created under an older spelling is not recreated merely because the launcher now computes a content ref. A digest-pinned or non-runner ref remains equal only to itself, and the launcher never computes one. The rule is asymmetric on `ContentID`:

- When **either** reference is a name/legacy spelling (no `ContentID`) — the upgrade from a 0.6.0 or pre-0.6 VM — same `(Slug, Agent)` is the same image.
- When **both** are content-addressed, the content ids must also match. A content-id difference is a genuine image switch that the persisted digest may already reflect: the image-change home action records the new `ImageDigest` *before* the VM is replaced (`volume.ApplyHomeAction`), so if the replacement fails or the process stops in between, the next run sees matching digests and the content ref is the remaining signal that the live VM is still on the old content. Comparing `(Slug, Agent)` alone would silently reconnect to the old VM instead of retrying the switch.

Without the name/legacy tolerance, every existing install takes a pointless VM recreate on first run even though the digest is unchanged.

#### Parse and ownership

`naming.ParseImageTag` gains the content shape and `ArtifactInfo` gains a `ContentID` field:

- `<slug>:<agent>.<contentid>` → `Slug`, `Agent`, `ContentID` set.
- `<slug>:<agent>-latest` (and the legacy prefixed form) → `Slug`, `Agent` set, `ContentID` empty, as today.
- any other tag → legacy `Digest`, as today.

The parsed `Slug`/`Agent` are what ownership and liveness key on, so `image.ListImages` (foreign-image exclusion), `image.RemoveImages`/`refuseNonRunnerRefs`, `naming.SandboxIdentity`, and `pruning` keep resolving content refs to the same `state.Key{Slug, Agent}` without a `ContentID` term. Ownership stays positional in the private runtime home; a content ref is a runner image exactly when its parsed slug embeds the launcher's 14-character slug hash (`naming.IsRunnerImageRef`), the predicate `image/list.go`, `image/remove.go` and `pruning/images.go` all apply.

`state.ImageReferences` keeps protecting the project's legacy refs (the prefix-free name ref and the prefixed Docker-tag ref). It need not enumerate every content ref: the in-use guard unions it with the live-sandbox scan (`image.InUseImageReferences`), which already protects the content ref any kept sandbox holds via its `config.Image`.

#### Retention

Prune retention is owned by `../vm/lifecycle.md` § Liveness.

What is specific to a build is which references it produces and which a rebuild makes surplus. A build writes the content ref for the image it inspected, while the Docker tag stays the stable name — unless a cached candidate already matches the Docker image, in which case it reuses that candidate (the name ref or a legacy ref) and writes no content ref (`image.EnsureLoaded`). A rebuild under changed content leaves the ref it previously used in the cache as surplus for a later aged prune — the previous content ref when the build wrote one, the reused legacy ref otherwise — while the Docker tag stays the stable name. So a `build` followed by a `run` reimports nothing.

## Version selection

`prepare.ResolveAgentVersionForBuild(k, requested)` is the one precedence rule both `build` and `run`/`shell` apply: a user-provided agent (`agent-source=user`) ignores the requested version and returns the recorded one with `UserProvided=true`; every other project honors the requested version with `UserProvided=false`. `resolveBuildVersion` (run/shell) builds on it for the version to bake:

1. **User-provided agent** (`agent-source=user`) → recorded version, no check; any `--agent-version` pin is **ignored** (the tool does not own the agent, so a pin cannot change what is baked).
2. **`--agent-version <v>` pin** → `v`, no upgrade check.
3. **No upgrade checker** → recorded version, no check.
4. **No recorded baseline, or one that disagrees with the existing image's label** → take the release the image reports through its `agent-version` label (`prepare.recoverAgentVersion` via `image.ExistingAgentVersion`) and rewrite the cache, then continue to the upgrade check below. The image is the authority; a disagreeing record is stale and never drives a build. Only when no image (or no release label) yields a version does an empty record resolve to latest at build time.
5. **Recorded (or label-reconciled) baseline** → upgrade check; may prompt to rebuild with a newer release.

`--agent-version` is available on `build`, `run`, and `shell`. `--rebuild` is orthogonal: it only forces a clean rebuild of whichever version is selected and does **not** suppress the upgrade check. `build` has no upgrade check, but it is not always a fresh version: for a user-provided agent it, like `run`, ignores the pin and reuses the recorded version (`UserProvided=true`), resolving a release only if a rebuild later needs one.

The image-ensuring paths are the writers of record for the baseline: `image.EnsureImage` (via `ImageInfo.AgentVersion`) and `image.Build` (which returns the `ImageInfo` from `EnsureLoaded`) surface the baked release so the caller records it in `HomeState.agent_version`. See `../state/upgrade-state.md`.

### Latest-version sources

Each profile's `LatestVersion` (the upgrade-check source) must mirror the source that profile's upstream installer actually resolves, so the pinned version is always one the installer can fetch:

- `pi` → `pi.dev`; `claude-code` → npm `latest` dist-tag.
- `opencode2` → the opencode update API's `latest` channel (`https://opencode.ai/update/api/latest/cli/npm`), the same endpoint `https://opencode.ai/v2/install` queries when unpinned. Do **not** read an npm dist-tag here: the deprecated `@opencode-ai/cli` `beta` tag resolves to a version whose platform tarball ships `bin/opencode2`, which the v2 installer (expecting `bin/opencode`) cannot install, so the runner-image build fails at the installer's `mv` step. The `0.0.0-beta-<build>` shape needs no comparison of its own: the profile's `AcceptsVersion` guard rejects it whether it is cached or freshly resolved, so `checkAgentUpgrade` re-resolves a cached beta to a GA release and defers (warn, no offer, window open) on a freshly fetched one instead of ordering build numbers as semver.

## Deferred rebuilds on run/shell

`run`/`shell` split the image stage in two. `plan-image` calls `PlanImage`; when no current image exists it materializes
the target immediately (`BuildImage`), because a VM cannot boot without one. When a current image exists (`HasCurrent`,
stale `NeedsBuild`), `run`/`shell` reconnect on that current image while deciding whether the stale target may be
deferred. The decision uses `image.rebuild` (`now`, `background`, `ask`; unset means `now`, the shipped default, while an explicitly configured empty string is rejected by validation):

- **Eligibility** is strict: the current Docker image exists, the project VM is running, and the pure reconfig plan on
  the current image does not require a recreate (a daemon restart is allowed). Memory/disk raise offers run in the
  preliminary assessment, so an accepted raise that makes the plan recreate resolves `now`; no background task is
  registered. Explicit `--rebuild`, a changed explicit `--agent-version` pin, `--dry-run-vm`, and non-interactive `ask`
  resolve `now` without prompting or backgrounding; an explicit `background` still defers non-interactively while
  eligible (an intentional divergence from the default eager `now` for #1104, where the user explicitly opted into
  reconnecting now and rebuilding in the background); `--no-rebuild` keeps its existing reuse-with-warning path. A configured `now` or `background` answer prints
  one info line naming `image.rebuild` and the final outcome once the disposition is settled, so an ineligible
  configured `background` or a registration fallback to `now` reports `now`, not `background`, and an ineligible
  configured `now` still reports configured `now` once.
- **`now`** materializes the plan through `BuildImage` in `ensure-image`, updates the run image info, commits and
  prefills any deferred fresh home from that final image, and persists the final image's agent version/offered mark
  before `plan-reconfig`/`ensure-vm`. `plan-reconfig` remains the only home-action owner and sees the final image.
- **`background`** keeps the current image for this run and registers an outliving maintenance task named
  `image rebuild` via `RunOptions.RegisterMaintenance` (`group.RegisterOutliving`) after the final eligibility check.
  If no registrar/background image store is available the disposition falls back to `now`. The task runs
  `image.MaterializeBackground` (build the snapshot under the build lock, then `EnsureLoaded` under the target content
  ref) and never touches the VM or `HomeState`. A failed or cancelled build before Docker build success leaves the
  stable Docker tag on the old image and clears its reservation; a post-build inspection failure, failed load, or
  cancelled load keeps the completed build and its moved tag in a `built` marker, because the Docker image is valid and
  a later start can adopt or lazily load it. When a later start recreates the VM (another attached client can keep the
  existing VM and defer that recreate), `PlanImage` sees the new tag, `plan-reconfig` recreates the VM for the new
  digest, and `ensure-home`/plan-reconfig run the normal agent-version and home-volume policy.
- **`keep`** is a per-run skip only: it reconnects on the current image, writes no marker, registers no task, is not an
  `image.rebuild` value, and is never remembered; the next run evaluates the stale image again.
- **`ask`** (explicit; the unset default is `now`) shows one interactive dialog naming `plan.Reasons` with the choices
  rebuild now, reconnect now and rebuild in background, or reconnect now and skip this rebuild. Choices 1/2 may
  remember `now`/`background`
  in the user config layer through `WriteSetting`/`resourceproposal.PersistSetting` (refusing a project config or an
  overriding environment variable); skip offers no remember, and a background answer that falls back to `now` because
  registration is unavailable is not offered for remembering as `background`.

A background job records a keyed pending-image marker (`state.PendingImage`, a sidecar under `KeyDir`, not a
`HomeState` field) as `building` before the build, `built` with digest/ref after the Docker build (or with empty
digest/ref when the build succeeded but inspecting the result failed), and `loaded` after the msb load. One background
job runs per key at a time: the materializer holds a per-key background-job lock under the key's lock directory for its
whole lifetime, and a second concurrent job for the same key is rejected with `ErrPendingImageJobRunning` without
touching the marker. A free job lock proves no job is active, so startup recovery and prune can retire a stale marker
or offered claim without revoking a live job. Marker mutations take the shared pending-image coordination lock, and a
destructive image prune takes it exclusively across its marker refresh and image sweeps, so neither a reservation nor a
loaded target ref can slip in after the snapshot. A failed/cancelled build before Docker build success clears the
marker; a post-build inspection failure or failed/cancelled load keeps `built`, and the post-build load error is marked
so maintenance reports a cancelled load as keeping the completed build for the next start rather than keeping the
current image. Prune retains all image refs of a `building` key and defers both the Docker sweep and native image-data
prune, while a `built`/`loaded` marker retains only its pending ref and defers native image-data prune; the marker
expires with the prune age. A held per-key background-job lock counts as live regardless of marker age for all of those
retention and sweep gates; `PruneState` snapshots those held locks alongside the markers in `buildPruneState` and
refreshes both in `pruneImagesUnderLock`, propagating a lock-check error instead of treating a live job as dead. An
expired marker is re-read and re-checked for expiry under the state locks while the per-key job lock is held, so a
fresh replacement marker written after the snapshot is preserved; an expired `building` upgrade marker releases its
offered claim before clearing it, and a marker whose per-key background job still holds its job-liveness lock is left
intact, so cache expiry never strands an accepted upgrade or a live job. The marker is cleared only once a VM is
actually created/recreated on the target digest/ref (or when a build succeeded without a recorded digest/ref and the
created VM's image source signature matches; not when a plan merely reads the new tag) and only for a `built` or
`loaded` marker: a `building` reservation is never adoption evidence, and the clear takes the per-key job lock and
re-reads under it so a live job's progress update cannot race a cleared marker. A stale marker whose source signature
differs from the newer desired source is cleared best-effort under the same job-lock check, and a `building` marker
whose job is dead is retired at startup recovery for both `stale` and `upgrade` triggers. Only a building `upgrade`
marker releases its offered claim; a stale-trigger marker leaves every offered version untouched, and a building
upgrade marker without an agent version clears its marker without releasing a claim. Superseded-marker cleanup
preserves a `building` upgrade marker (`pendingImageSuperseded`); startup recovery in resolve-version proves no job
is active via the per-key job lock before releasing its offered claim and clearing the marker. Preparation
failure before the accepted target was built releases the upgrade's offered claim (the background task never started
itself or the synchronous target never built); a target built successfully keeps the claim even if a later prepare
stage fails, and preparation-failure cleanup never clears a pending marker it did not create. The wrapper invokes
`onBuildFailure` when `outcome.Built` is false (used to release an offered upgrade claim). `--dry-run` remains
read-only: no build, prompt, marker write, or maintenance registration.

## Callers

- `build` / `image build` → `image.Build` → `Force = -r/--rebuild`.
- `run` / `shell` → `PrepareSandbox` → `plan-image` (`PlanImage`, mandatory `BuildImage` when absent) then
  `resolve-image-disposition`/`ensure-image` (`BuildImage` when `now`; background task for `background`) →
  `Force = opts.Rebuild` (`-r/--rebuild`). An accepted synchronous (non-background) upgrade is **not** a
  force; it resolves `now` and triggers the build via the changed version identity.
- `volume migrate` / `volume reset` / `volume edit` → `image.EnsureImage` → `Force = false`. The former `--rebuild` no-op was removed; it now fails as an unknown flag. For a clean rebuild, run `agents-sandbox build --agent <name> --rebuild` with the same agent the volume operation uses (for example `build --agent pi --rebuild` for `volume edit --agent pi`). The volume operations resolve the latest release rather than the recorded baseline, so if an older version was recorded, the operation may still rebuild once with `Force=false` after the clean rebuild.

## Failure reporting

A failed build reports the tail (last 20 non-empty lines) of the engine's build output, captured on both builders
from the same line stream that feeds verbose output, so the failing step's own message is visible at the default log
level. `buildFailureError` then classifies the failure from the engine message and that tail: a base-image resolution
failure points at the base-image troubleshooting section, a network/DNS download failure (`Temporary failure
resolving`, `Could not resolve host`, `getaddrinfo`, …) points at the image-build section, a captured
`error: rootless docker prerequisite missing: <pkg>` line (matched after stripping ANSI escapes, since the classic
builder colorizes the failing step) reports that package as the leading line and drops the duplicate tail block, and
anything else is a plain wrap. Classification matches on resolver-specific failure text, not on an exit code or a
generic download failure (apt's `Failed to fetch` also covers a `404` from a reachable mirror), so a user step
exiting non-zero is not misreported.

## Invariants

- `BuildOptions.Force` is the only input that bypasses the layer cache; a stale-image rebuild never does.
- `--rebuild` on the volume subcommands was removed (it now fails as an unknown flag); for a clean rebuild run `agents-sandbox build --agent <name> --rebuild` with the volume operation's agent (for example `build --agent pi --rebuild` for `volume edit --agent pi`). The volume operations resolve the latest release, not the recorded baseline, so after the clean rebuild an older recorded version may still cause one `Force=false` rebuild. The only real cache bypass is `BuildOptions.Force` on `build`/`run`/`shell`.
- The internal build helper parameter that maps to `NoCache` is named `noCache`, not `force`, so the cache meaning stays explicit at the build call.
- The msb reference is a pure, deterministic function of `(slug, agent, docker image ID)`; no random uuid/hash — a repeat run for identical content resolves to the same reference and reimports nothing.
- The content id is the **content** identity (the Docker image ID), never the `dockerfile-id` source signature: the source signature excludes the resolved base digest and the dev user's uid/gid, so it can match while the bytes differ (base tag move + `--rebuild`); keying the cache on it would silently reuse the wrong content.
- `ImageInfo.DockerTag` remains the stable Docker tag; only `ImageInfo.Ref` is content-addressed. `ImageInfo.Identity` is the image's structured identity and never changes; `ImageInfo.Ref` is the microsandbox reference that actually holds the content, so it can be a legacy candidate `EnsureLoaded` reused. Identity is set by the same call that renders the initial `Ref`, so no caller parses a reference it constructed.
- Ownership/liveness resolve from `(slug, agent)` alone; `ContentID` never participates in a `state.Key`.
- Every engine path that can pull carries the registry credentials the `docker` CLI would send, read from the Docker CLI config (`auths`, `credsStore`, `credHelpers`; `DOCKER_CONFIG` respected): the base-image pull (`X-Registry-Auth` for that registry) and the classic build (`X-Registry-Config`, every registry) resolve them in the real docker adapter (`internal/sandbox/docker/registryauth.go`), the BuildKit build through its session auth provider. The engine never reads that config itself. An unreadable config or failing helper falls back to anonymous access; credentials are never logged or persisted. Mocks bypass the adapter, so no unit test reads the host config.
- The build forwards the launcher process's proxy environment (`HTTP_PROXY`, `HTTPS_PROXY`, `FTP_PROXY`, `NO_PROXY`, `ALL_PROXY`, in either case) as build args on both builder paths. Engines inject proxies into `RUN` steps only from build args, and the launcher calls the engine API directly where the `docker`/`podman` CLI would forward its own environment. Proxy values are host-dependent like uid/gid and stay out of the `dockerfile-id` identity.
- No legacy msb image with a recorded digest is reimported by this change: the name ref and the prefixed ref are still reused when their content matches. An image that records no digest is reloaded once (a load records a digest).

## Non-goals / limitations

- **The Docker rebuild and the VM recreate are not avoided.** Switching variants still rebuilds the Docker image (Docker layer cache makes it cheap) and changes the image digest, so `reconfig.PlanReconfig` still recreates the VM and still asks the image-change home-volume question. This removes the *reimport* only; removing the rebuild/recreate would require the docker capability to stop being an image axis, which is a separate decision.
- No GC of a live project's variants by count, and no pinning; only the age window in `../vm/lifecycle.md`.
- No change to the Docker tag or its prefix, and no rename/rewrite of existing msb images (write-new, read-all-both).
- The content id length and encoding are the builder's call within the shape above; a change to it is not a contract change as long as it stays deterministic and content-derived.
