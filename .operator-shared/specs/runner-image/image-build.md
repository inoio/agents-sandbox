---
description: 'Contract for the runner-image build and its microsandbox cache - which agent version is baked, when the image is (re)built and when Docker''s layer cache is bypassed (`BuildOptions.Force`), the lazy msb load decision over a content-addressed reference (`<slug>:<agent>.<contentid>`, with the Docker tag kept stable), `ParseImageTag`/ownership round-trip, and the build''s side of image retention.'
read_if: 'Changing image build/caching, `image.rebuild` deferred rebuilds, `PlanImage`/`BuildImage`, `MaterializeBackgroundWithJobLock`, `resolveImageDisposition`/`resolveBuildVersion`/`resolveStaticAgentVersion`, the `ReusedRef` pending-marker protection, the build-time CA bundle (`buildCACertificates`/`buildCACertificatesAsset`, assembled from `build-ca-certificates` and the sandbox-published CAs, delivered as a build-context file, trusted only in the tool stages and kept out of the content identity), `buildDecision`/`buildReasons`/`BuildOptions.Force`/`--rebuild`, `image.EnsureImage`/`Build`/`EnsureLoaded`/`ImageInfo`, `prepare.ResolveAgentVersionForBuild`/`resolveStaticAgentVersion`, a profile''s `LatestVersion`/`NewerThan`, `naming.RunnerImageRef`/`ImageIdentity`/`ParseImageTag`, `state.ImageReferences`, or the volume subcommands'' image handling; or diagnosing an unexpected `loading image … into microsandbox` on a `run`/`shell`; or a build failure''s message or its network/DNS hint, or the proxy settings forwarded to the build.'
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
`ImageInfo`. The locked recheck fails closed: only a Docker not-found error or an image without config counts as an
absent tag, while any other inspection error is returned before building or publishing, so a tag whose current state
cannot be established is never overwritten. `PlanImage` keeps the lenient planning inspection (an inspection error is
treated as an absent image for rebuild planning). A deferred background plan also declines to publish if the stable
Docker tag changed to another image after the plan was captured, including when the plan had no baseline tag and one is
now present: publishing an older captured target over a newer concurrent build would otherwise move the next-start tag
backwards. `EnsureImageWithClient` (and `image.EnsureImage`/`image.Build` for the eager callers: `build`, volume
operations, previews) composes the two: plan, then return `Current` when `NeedsBuild` is false, else build.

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

A background load selects the candidate cache reference it is about to reuse and records it in the pending-image
marker's `reused_ref` under the shared pending-image coordination lock before taking the home lock
(`recordReusableBackgroundRef`, sharing the reuse selection with `EnsureLoaded`), then passes that selection into the
load so it cannot pick a different reference. A concurrent prune therefore cannot remove that name or legacy reference
between candidate selection and the `loaded` marker. A live `built`/`loaded` marker retains both its pending `ref` and
any recorded `reused_ref`; see `../vm/lifecycle.md`.

## Version selection

`prepare.ResolveAgentVersionForBuild(k, requested)` is the one precedence rule both `build` and `run`/`shell` apply: a user-provided agent (`agent-source=user`) ignores the requested version and returns the recorded one with `UserProvided=true`; every other project honors the requested version with `UserProvided=false`. `resolveBuildVersion` (run/shell) builds on it for the version to bake:

1. **User-provided agent** (`agent-source=user`) → recorded version, no check; any `--agent-version` pin is **ignored** (the tool does not own the agent, so a pin cannot change what is baked).
2. **`--agent-version <v>` pin** → `v`, no upgrade check.
3. **No upgrade checker** → recorded version, no check.
4. **No recorded baseline, or one that disagrees with the existing image's label** → take the release the image reports through its `agent-version` label (`prepare.resolveStaticAgentVersion` via `image.ExistingAgentVersion`; `resolveBuildVersion` rewrites the cache) and continue to the upgrade check below. The image is the authority; a disagreeing record is stale and never drives a build. Only when no image (or no release label) yields a version does an empty record resolve to latest at build time.
5. **Recorded (or label-reconciled) baseline** → run the upgrade check, which yields an `agentUpgrade{current,
   target}` candidate without prompting or writing `offered_versions`. A candidate is returned only when the latest
   release is newer, the agent is tool-managed (not user-provided), no explicit pin or `--no-rebuild` is set, and the
   target is not already in `HomeState.offered_versions`; a pending-image marker targeting it suppresses the
   duplicate cause at disposition (built/loaded only when the marker still matches the currently published image's
   digest/ref or source-signature fallback, building only with a live job). Missing `HomeState`
   offers without creating state; an unreadable state warns and
   suppresses the offer. The single rebuild decision described below owns the prompt and the explicit don't-offer
   mark.

`resolve-version` is non-interactive: it reconciles the baseline and returns the version to build plus any upgrade
candidate; `resolve-image-disposition` combines that candidate with stale `ImagePlan.Reasons` and chooses one action
and target plan. `--agent-version` is available on `build`, `run`, and `shell`. `--rebuild` is orthogonal: it only
forces a clean rebuild of whichever version is chosen and does **not** suppress the upgrade check; when an upgrade
candidate is present, the single dialog offers rebuilding with the upgrade or rebuilding the current version without
offering the upgrade again. `build` has no upgrade check, but it is not always a fresh version: for a user-provided
agent it, like `run`, ignores the pin and reuses the recorded version (`UserProvided=true`), resolving a release only
if a rebuild later needs one.

The image-ensuring paths are the writers of record for the baseline: `image.EnsureImage` (via `ImageInfo.AgentVersion`) and `image.Build` (which returns the `ImageInfo` from `EnsureLoaded`) surface the baked release so the caller records it in `HomeState.agent_version`. See `../state/upgrade-state.md`.

### Latest-version sources

Each profile's `LatestVersion` (the upgrade-check source) must mirror the source that profile's upstream installer actually resolves, so the pinned version is always one the installer can fetch:

- `pi` → `pi.dev`; `claude-code` → npm `latest` dist-tag.
- `opencode2` → the opencode update API's `latest` channel (`https://opencode.ai/update/api/latest/cli/npm`), the same endpoint `https://opencode.ai/v2/install` queries when unpinned. Do **not** read an npm dist-tag here: the deprecated `@opencode-ai/cli` `beta` tag resolves to a version whose platform tarball ships `bin/opencode2`, which the v2 installer (expecting `bin/opencode`) cannot install, so the runner-image build fails at the installer's `mv` step. The `0.0.0-beta-<build>` shape needs no comparison of its own: the profile's `AcceptsVersion` guard rejects it whether it is cached or freshly resolved, so `checkAgentUpgrade` re-resolves a cached beta to a GA release and defers (warn, no offer, window open) on a freshly fetched one instead of ordering build numbers as semver.

## Deferred rebuilds on run/shell

`run`/`shell` split the image stage in two. `plan-image` calls `PlanImage`; when no current image exists it resolves
the mandatory version choice and then materializes the target immediately (`BuildImage`), because a VM cannot boot
without one. An absent image with an upgrade candidate offers only the version decision — build the upgrade target
now, or build the current version now and record an explicit don't-offer mark for the upgrade (interactively, except under explicit `--dry-run-vm`; a
non-interactive run logs availability and builds the current version) — because background and skip-without-build
cannot start a VM.

When a current image exists, `resolve-version` resolves the current release and returns an optional upgrade candidate
without prompting or writing `offered_versions`; `resolve-image-disposition` combines those stale `ImagePlan.Reasons`
and the upgrade cause into one cause list, one eligibility check, one dialog, and one target plan. The disposition uses
`image.rebuild` (`now`, `background`, `ask`; unset defaults to `now` only when no layer supplies a value, and an empty
`AGENTS_SANDBOX_IMAGE_REBUILD` variable is ignored as unset so any configured value remains effective, while an empty
`image.rebuild` value in a config file is rejected by validation) for stale-only causes:

- **Eligibility** requires a current image for this run (the session can start on it), a maintenance registrar and
  background image store, a free per-key background-job lock at disposition (probed; a live job for another target
  omits the background option rather than promising a second build), no `--rebuild`, no changed explicit
  `--agent-version` pin for a tool-managed agent, and not `--dry-run-vm`. The current image must carry the protected
  guest helper capability (`org.agents-sandbox.guest-helper=filesystem-unix-socket-json-array-count-home-manifest`): an image
  without the label or carrying an earlier helper capability cannot keep running because fresh-home prefill or rootless
  Docker setup needs the current helper before the background task starts, so background is ineligible and skip is not
  offered; the
  disposition rebuilds now. Explicit `--no-rebuild` with such a current image is rejected before prefill or VM work with
  rebuild guidance. When the chosen disposition is `background`,
  the launcher acquires that job lock before continuing and hands its release to the outliving task; if another
  invocation took the lock between the dialog and registration, the disposition falls back to `now` and does not
  remember `background`. The project VM's liveness and whether
  reconfig requires a recreate or restart no longer gate background, and the background choice never changes the
  reconfig decision: `plan-reconfig`/`ensure-vm` apply the same recreate/restart and home action on the current image
  this run, and only the image build/adoption is deferred. A stopped VM or no VM starts/recreates on the current image
  with this run's desired configuration (including an accepted memory/disk raise, config, or mount change); a running
  VM that needs no recreate keeps running, and one that needs a recreate/restart applies it on the current image this
  run. A fresh home is created and prefilled in `ensure-image` from the current image used this run; the rebuilt image
  is adopted on a later start that recreates the VM (another attached client can keep the existing VM and defer that
  recreate). A built or loaded pending-image marker targeting the upgrade version suppresses a duplicate upgrade cause
only while it still matches the currently published image (content or source signature; no job-lock check); a building
marker suppresses it only while its background job still holds the key's job lock, so a dead building marker does not
suppress it. Before that suppression, when an upgrade cause exists and the agent version is unpinned (no explicit
`--agent-version` pin), a plan whose observed current image reports a non-empty `agent-version` label differing from the
planned target is replanned from that observed current version using the post-assessment options and the original
user-provided flag, replacing the plan and run image; this keeps a concurrent background publish from being
downgraded by a stale target after its marker suppresses the upgrade. An explicit pin stays authoritative and is never
replanned this way.
  Explicit `--dry-run-vm` never prompts, registers background work, or writes markers/offered versions; `--no-rebuild`
  keeps its reuse-with-warning path except that a pre-helper current image is rejected with rebuild guidance.
- **Stale-only policy:** `now` rebuilds without a dialog; `background` defers without a dialog when eligible and
  otherwise builds now; `ask` (explicit) shows the interactive dialog when eligible and falls back to `now`
  non-interactively or whenever ineligible. An explicit `background` still defers non-interactively while eligible.
  A configured `now` or `background` answer prints one info line naming `image.rebuild` and the final outcome once
  the disposition is settled, so an ineligible or unregisterable configured `background` reports `now`, not
  `background`, and an ineligible configured `now` still reports configured `now` once. The line is
  suppressed when an interactive upgrade prompt drove the decision.
- **Upgrade cause:** always prompts interactively regardless of `image.rebuild`, so the default `now` never silently
  changes the agent version. When stale and upgrade causes are both present, the same single dialog covers both.
  Non-interactively, an upgrade cause logs the existing availability line and keeps the current version; a
  simultaneous stale cause still follows `image.rebuild` for the current version (never auto-accepting the upgrade).
- **Single dialog:** one prompt lists every cause (the stale reason lines plus `agent X → Y available`) with the
  choices `Rebuild now` (builds Y when an upgrade cause exists), `Rebuild in background` when background is eligible,
  `Skip this rebuild`, and — only with an upgrade cause — `Skip and don't offer <Y> again`. A rebuild-now or
  background action targets Y when an upgrade cause exists; skip keeps the current image and version for this run.
  `--rebuild` or a pre-helper current image without `--no-rebuild` forces a rebuild now (no background or skip); with an upgrade cause the
  dialog offers `Rebuild now with <agent> Y` or `Rebuild now with <agent> X and don't offer Y again`, recording the
  offered mark for Y. Without an
  upgrade cause a forced rebuild builds the current-version plan now with no dialog. The upgrade target plan is
  computed only when the settled action uses the upgrade, so a target-planning failure never blocks a keep or skip
  reconnect on the current image.
- **Remember offer:** after a `now`/`background` answer under configured `ask`, the existing optional remember-config
  confirmation may write `now`/`background` in the user config layer through
  `WriteSetting`/`resourceproposal.PersistSetting` (refusing a project config or an overriding environment variable).
  Skip, don't-offer, and forced rebuilds offer no remember, and a background answer that falls back to `now` is not
  offered for remembering as `background`.

`resolve-version` runs before home resolution and writes no offered mark. `ensure-image` materializes a chosen `now`
target through `BuildImage`, updates the run image info, commits and prefills any deferred fresh home from that final
image, and records the final image's agent version and — only for an explicit don't-offer choice — the offered mark.
A missing state is never created just to record the mark. `plan-reconfig` remains the only home-action owner and sees
the final run image. A failed or cancelled rebuild writes no offered mark: one that fails or is cancelled before Docker
build success leaves the old tag, so the upgrade is offered again on a later start, while a completed Docker build that
is kept after a later inspection/load failure or cancellation moves the tag and image label/baseline to the new
version, so a later start can adopt it without another upgrade offer. `offered_versions` is never written on prompt display,
acceptance, build success or failure, marker clear, or recovery, and clearing a pending marker never touches it.
`--dry-run` remains read-only: no build, prompt, marker write, or maintenance registration.

**Background task:** a `background` disposition keeps the current image for this run and registers an outliving
maintenance task named `image rebuild` via `RunOptions.RegisterMaintenance` (`group.RegisterOutliving`) after the
final eligibility check and after acquiring the key's background-job lock for handoff; when no registrar/background
image store is available or task registration rejects the task, the disposition releases the lock, falls back to
`now`, and reports the final `now` outcome. The task runs
`image.MaterializeBackgroundWithJobLock` (owning the handed-off lock, building the snapshot under the build lock, then
loading under the target content ref) and never touches the VM or `HomeState`. If a second registered job starts for a
target whose marker is already `built`/`loaded` for the same source, it preserves that completed marker instead of
writing `building`, and cancellation before its build succeeds leaves the marker and its `reused_ref` reservation
intact. A failed/cancelled build before Docker build success leaves the
stable Docker tag on the old image and clears its marker; a post-build inspection failure, failed load, or cancelled
load keeps the completed build and its moved tag in a `built` marker, because the Docker image is valid and a later
start can adopt or lazily load it. The post-build load error is marked so maintenance reports a cancelled load as
keeping the completed build for the next start rather than keeping the current image. When a later start recreates
the VM, `PlanImage` sees the new tag, `plan-reconfig` recreates the VM for the new digest, and `ensure-home`/
`plan-reconfig` run the normal agent-version and home-volume policy.

A background job records a keyed pending-image marker (`state.PendingImage`, a sidecar under `KeyDir`, not a
`HomeState` field) as `building` before the build, `built` with digest/ref after the Docker build (or with empty
digest/ref when the build succeeded but inspecting the result failed), and `loaded` after the msb load. Before a
background load, the reusable candidate cache ref (name or legacy ref) is selected and recorded in the marker's
`reused_ref` under the shared pending-image coordination lock, outside the home lock, and the load reuses that same
selection; prune retains it until the `loaded` marker names the final ref. One background job runs per key at a time:
the disposition acquires the per-key background-job lock under the key's lock directory and hands its release to the
outliving task, which holds it for the materializer's lifetime; a contended lock falls back to `now` without
registering a task or touching the marker. A free job lock proves no job is active, so startup recovery and prune can
retire a stale marker without revoking a live job.
Marker mutations take the shared pending-image coordination lock, and a destructive image prune takes it exclusively
across its marker refresh and image sweeps, so neither a reservation nor a loaded/reused target ref can slip in after
the snapshot. A per-key background-job lock attempt (`TryAcquirePendingImageJobLock`) takes the shared pending-image
coordination lock non-blockingly before opening the job-lock file: a held prune lock returns a distinct
`state.ErrPendingImagePruneInProgress` error instead of waiting or reporting `acquired=false`, while job-lock
contention remains `acquired=false`; startup callers warn and continue rather than wait. Prune retains all image refs
of a `building` key and defers both the Docker sweep and native image-data prune, while a `built`/`loaded` marker
retains its pending `ref` and any recorded `reused_ref` and defers native image-data prune; marker progress
transitions (`building` to `built`/`loaded`) refresh its timestamp, so a slow build does not expire its marker
immediately on completion, and the marker expires a prune age after its last transition. A held per-key
background-job lock counts as live regardless of marker age for all of those retention and sweep gates, and any held
background-job lock defers the Docker sweep even when the key carries a completed `built`/`loaded` marker (for
example while a background job rebuilds over a changed local base); `PruneState` snapshots held locks alongside the
markers in `buildPruneState` and refreshes both in `pruneImagesUnderLock`, including lock files acquired before a
marker exists; a held lock with no marker is treated as a live `building` job (retaining all of its key's refs and
deferring the native sweep), propagating a lock-check error instead of treating a live job as dead. An expired marker is re-read and re-checked for expiry under the state locks while the
per-key job lock is held, so a fresh replacement marker written after the snapshot is preserved and a marker whose
per-key background job still holds its job-liveness lock is left intact. Markers are prune/adoption state only and
have no trigger field or offered-version coupling; clearing an expired or dead marker never touches `HomeState`.
The marker is cleared only once a VM is actually created/recreated on the target digest/ref (or when a build succeeded
without a recorded digest/ref and the created VM's image source signature matches; not when a plan merely reads the
new tag) and only for a `built` or `loaded` marker: a `building` reservation is never adoption evidence, and the clear
takes the per-key job lock and re-reads under it so a live job's progress update cannot race a cleared marker. A stale
marker whose source signature differs from the newer desired source is cleared best-effort under the same job-lock
check (a live job's marker is preserved, and a completed marker still matching the currently published image is
preserved for adoption), and a `building` marker whose job is dead is retired at startup recovery in
`resolve-version`. A background task writes no marker until it starts after prepare returns, so a preparation failure
before that leaves no marker and writes no offered mark.

## Callers

- `build` / `image build` → `image.Build` → `Force = -r/--rebuild`.
- `run` / `shell` → `PrepareSandbox` → `plan-image` (`PlanImage`, mandatory `BuildImage` when absent) then
  `resolve-image-disposition`/`ensure-image` (`BuildImage` when `now`; background task for `background`) →
  `Force = opts.Rebuild` (`-r/--rebuild`). A rebuild-now upgrade action is **not** a force; it resolves `now` and
  triggers the build via the changed version identity, while a background action targets the chosen plan.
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
- `BuildImage`'s locked recheck fails closed: only a Docker not-found or nil config means absence, and any other inspection error aborts before build or publication.
- `offered_versions` is written only for an explicit don't-offer-again choice, never on prompt display, acceptance, build success/failure, marker clear, or recovery; a failed or cancelled rebuild before Docker build success re-offers the upgrade next run, while a completed build kept after a later failure or cancellation moves the tag/label and can be adopted without another offer.
- A background load records the reusable cache reference in the pending marker before loading, and pruning retains a live marker's pending ref and `reused_ref`.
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
