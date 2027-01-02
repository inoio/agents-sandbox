---
description: 'The internal/sandbox package tree - microsandbox VM, docker, image, session, state, volume, and related subsystems.'
read_if: 'Working in internal/sandbox (VM lifecycle, image building, docker/msb clients, volumes, pruning, state locking, sessions).'
---

# Sandbox

## Coverage

- `internal/sandbox/` — all subpackages

## Architecture

- `internal/sandbox/` is the largest area of the codebase; it drives VM lifecycle, runner-image builds, docker & microsandbox (msb) clients, volumes, pruning, sessions, and state locking.
- A run is layered `session/` → `prepare/` → `vm/` (`specs/architecture/package-boundaries.md`): `prepare/` runs the stages that ready the project VM and makes the version/reconfig/home decisions; `vm/` holds the capabilities that act on a project VM (create/ensure, setup with the dockerd sidecar and agent daemon, worktree handling, VM env/control).
- Cross-cutting dependencies: `msb/` (microsandbox SDK client) and `docker/` are the external system clients; `naming/`, `options/`, `state/`, `network/`, `mounts/` provide shared configuration/locking primitives used across sandbox subpackages.
- Heavily test-driven; behaviour doubles and fail-fast installers live in a sibling `<pkg>/<name>test` subpackage (e.g. `msb/msbtest`, `opener/openertest`), so the production package's dependency graph never links `testing` (`specs/testing/test-isolation.md`).

## `internal/sandbox` Index

### `analyser/` — The learn-mode findings engine (analysis)

- `finding.go` (the finding model: `Scope`/`Kind`/`Evidence`/`Write`/`SecretWrite`/`Finding`, the evidence hash), `observation.go` (`SessionFacts` and `ObservationFindings`: the observation finder, the network diff that never widens, and the env-var-keyed secret attribution), `config.go` (`ConfigFindings`, the `config harden` audit), `managed_config.go`/`managed_config_strict.go` (`ManagedConfigFacts`/`ManagedConfigFindings`: the agent-config write-back finder — one finding per changed, non-credential agent config file, sanitized of static secret values), `unreviewed_settings.go` (what a strict write-back leaves out, and the check of the config it would leave), `exposed_key.go`, `learned_key_scope.go` — derives findings only and writes nothing; `learnapply` applies them (`specs/onboarding/learn-mode/findings-and-apply.md`).

### `learnapply/` — The learn-mode applier

- `apply.go` (`Apply`/`ApplyOptions`, the interactive per-finding applier: planning under the slug lock, the decline memory, the shadowing skip, YAML-only config writes, the project trust-gate approval, the `AcceptAll` top-level accept-all, and strict managed-config selection), `egress_lock.go` (`askEgressLock`/`egressLockPrompt`: the observed lock's own dialog — numbered entries, Apply (accept all, default) / Modify (leave hosts out by number) / Skip, no write text, and the accepted exceptions carved from the finding; it discards type-ahead first, because Apply is the default), `project_secret.go` (safe project-secret refusal messages), `result.go` (`Outcome`/`ApplyResult`), `placeholder_reference.go` (the activation guard), `added_entries.go` (allow-list additions resolved at plan time), `declines.go` (the decline memory in `state.RootState`) — the apply half of `specs/onboarding/learn-mode/findings-and-apply.md`, wired by `learn`'s `run --learn` and `config learn` and by `config harden`.

### `autogrow/` — Mid-session memory auto-grow policy and supervisor

- `ceiling.go` (`ResolveCeiling`/`CeilingSource`: the explicit `memory-autogrow.max` or the derived 50 %-above-applied ceiling, clamped by the boot maximum, and the 5 % growth step), `autogrow.go` (`Config`/`Start`/the one-in-flight resize loop, the host-reserve guard, the live-limit reread, and the post-session outcome) — the policy half of `specs/resources/memory-autogrow.md`, run beside the pressure watcher on the attach and serve-only paths.

### `catalog/` — Read-only private microsandbox catalog

- `catalog.go` (`OpenReadOnly`: read-only VFS confining catalog files, immutable open without a WAL and exclusive locking with in-memory shared memory for a live WAL), `read.go` (`ReadSandboxes`/`ReadVolumes`: read-only catalog rows) — lets completion read the private home catalog without loading the SDK or creating SQLite sidecars.

### `channel/` — Learn-mode observation channel (terminating proxy, capture, store)

- `observation.go` (`Destination`/`Attribution`/`Observation`, the value-free scrubbed capture and its recorder), `proxy.go` (the `elazarl/goproxy` terminating proxy: `Start`/`Handle.Stop`/`CAPEM`/`CAFile`, per-session CA, destination and header-name recording, CONNECT dialing for HTTP upstreams and `Transport.Proxy` only for SOCKS5), `proxylog.go` (bounded, value-free warning log and session-correlated handshake failures), `upgrade_relay.go` (tracks the I/O of every upgraded `101` connection, forwards a client half-close, and joins its warnings during teardown), `session.go` (`StartObservation`/`Observer`, the in-memory network overlay), `store.go` (`Save`/`Load`/`Delete`/`Prune` under `<UserStateDir>/learn/`) — the destination/credential-attribution fact source of `specs/onboarding/learn-mode/observation-channel.md`; started by `learn.Begin` before the VM is prepared.
- `observation_test.go`, `proxy_test.go`, `proxylog_test.go`, `proxy_upgrade_flow_test.go`, `session_test.go`, `store_test.go`, `upgrade_relay_test.go` — unit tests; `channel_msb_test.go` (`//go:build msb`) — the real-runtime acceptance test that drives a real session through the proxy.
- `proxy_connections.go`, `proxy_connections_test.go` — accepted-connection ownership beyond HTTP hijacking and teardown joining the tunnel workers.
- `proxy_handler.go`, `proxy_handler_test.go` — direct HTTP upgrade ownership while preserving CONNECT worker ownership and streaming responses.

### `detached/` — Runtime-owned detached services

- `job.go` (direct-binary identity with a legacy marker match, stale-job kill, readiness await), `service.go` (the ensure-detached-service recipe), `dockerd.go` (rootless engine adapter: args, `daemon.json`, storage driver, prepare/cleanup, Docker API readiness probe over the default Unix socket through the guest helper), `daemon.go` (agent serve adapter and the health seam) — the recipe and its two adapters of `specs/vm/detached-jobs.md`, called by `vm.SetUpSandbox`.

### `docker/` — Docker client wrapper and guards

- `docker.go`, `dockercontext.go` — Docker client/context
- `errors.go` — `IsNotFound`: the containerd/moby not-found classifier that distinguishes a gone image from a transient failure
- `registryauth.go` — resolves registry credentials from the docker CLI config (auths/credsStore/credHelpers) so a private base image builds as it does under `docker`; every lookup failure falls back to anonymous access
- `dockertest/` — the Docker-client test double (`testmock.go`); `*_test.go` — unit and `integration`-tagged tests

### `doctor/` — Environment diagnostics and prerequisite fixes

- `doctor.go`, `install.go` — health checks and prerequisite fixes
- `doctor_darwin.go`, `doctor_linux.go` — platform variants

### `envsecret/` — Host env-var files and secret specs

- `env.go`, `secrets.go` (`SecretSpec` with its `Placeholder` field, `PlaceholderFor`, `BuildSecretsFromSpecs`), `write.go` (`WriteSecretSpec`/`RemoveSecretSpec`), `declared.go` (`DeclaredSecretSpecs`, `SpecsCompatible`: one name's existing declarations and the same-binding rule) — loads host environment variable files and secret specs, and writes their `env.secret.yaml` entries

### `guest/` — Guest account identity and helper contract

- `guest.go` — `DefaultUser` (`"dev"`) and `RootUser` (`"root"`), shared by `vm` and `detached`; `helper.go` — `HelperPath` (`/opt/agents-sandbox/libexec/agents-sandbox-guest`), `DockerSocketPath` (`/var/run/docker.sock`), the `ExitOK`/`ExitFailure`/`ExitUsage`/`ExitConnect`/`ExitTimeout`/`ExitHTTPStatus` constants, the hook event names `EventDone`/`EventInput`/`EventError`, and the typed `HTTPRequest` (`Method`, `URL`, `Header`, `Body`, `Timeout`, `FailOnStatus`, `Include`, `UnixSocket`); `helper_test.go`, `main_test.go` — unit tests.

### `guesthelper/` — Host client for the static guest helper

- `helper.go` — direct-argv `Do`/`OpenStream` for the helper's `http`/`sse` verbs (including `http --unix-socket` for the Docker API probes), deterministic flag ordering, `msb.ExecRequest.StdinBytes` body transport, helper-exit mapping to `ErrConnect`/`ErrTimeout`/`ErrHTTPStatus`/`ErrFailed`, curl fallback for pre-helper images, and sanitized stderr-only errors; `fs.go` — root-user helper calls `Chmod`, `Chown`, `ChownRecursive`, `MkdirAll`, and `SymlinkReplace` for the filesystem verbs; `guesthelpertest/` — mock-sandbox exec-key fixtures; `helper_test.go`, `fs_test.go`, `main_test.go` — unit tests (`specs/runner-image/image-composition.md`).

### `hostenv/` — Host facts defaulted into the VM environment

- `hostenv.go` — `Defaults`/`Resolve`/`HostSources`: the host time zone, a UTF-8 locale, and the git commit identity (omitted when the user provisions a git config), the values the launcher injects into a project VM (`specs/vm/host-environment-defaults.md`).

### `image/` — Runner image build, Dockerfile, fetch, inspect, tags

- `build.go` (options, `ImageInfo`, build plan, `EnsureImage`/`Build`), `plan.go` (`PlanImage`/`BuildImage` split, per-key build-lock recheck and superseded-plan guard), `background.go` (`MaterializeBackgroundWithJobLock`, pending-marker progress and completed-marker preservation), `from_stages.go` (FROM/stage parsing), `docker_build.go` (Docker build, build context, failure classification), `load.go` (`EnsureLoaded` into msb, reusable cache-ref selection), `base_digest.go` (base-image digest/pull), `fetch.go`, `image.go`, `format.go`, `inspect.go`, `inspect_detail.go` (`InspectImage`), `list.go`, `remove.go`, `references.go` (`InUseImageReferences`: the fail-closed in-use guard), `tags.go`, `embed.go` (embedded base assets and `guestcmd` production sources) — image build/inspect/list/remove pipeline
- `dockerfile.go` (the render core: `markerKind`/`scanFinalMarkers`/`injectMarkerBlock` for the docker, compose, and
  node markers), `dockerfile_lines.go`, `instructions.go`, `project_dockerfile.go` (`hook_node.go` holds `NodeMarker`/
  `NodeDockerfile` for the first-run node addition), `warn.go` — `RenderDockerfile` stage composition (including the
  always-emitted `agents-sandbox-guest` helper stage) and the project-Dockerfile parse/docker-decision
  (`specs/runner-image/image-composition.md`)
- `preview.go` — `PreviewImage`: the `--dry-run` image plan (`specs/architecture/dry-run-preview.md`)
- `cache_refresh.go`, `cache_refresh_test.go` — `RefreshRunnerImages`/`EnsureCacheFresh`: the post-msb-crossing runner-image cache refresh, keyed on a marker and serialized by a lock in the private runtime home (`specs/runner-image/image-cache-refresh.md`)
- `guestcmd/` — the standalone `agents-sandbox-guest` `package main` compiled by the helper image stage with `-tags=gueststandalone` against a generated `go.mod` (`module agents-sandbox-guest`): `main.go` (dispatch including the `xdg-open`/`x-www-browser`/`sensible-browser` shim names, usage, exit constants), `http.go` (`http` verb, flags including `--unix-socket`, `--include`, client policy, error classification), `sse.go` (`sse` verb), `disk.go` (`disk` verb, `statfs` usage lines), `open.go` (`open` verb and shim names: home-volume spool protocol, xdg-open exit codes/diagnostics, no guest coreutils), `resolve.go` (`resolve` verb: NUL-delimited paths in, location + symlink out, dangling/loop tolerant), `home_manifest.go`/`home_merge.go` (`home-manifest` and `home-merge` verbs), `home_bridge_guest.go`/`home_bridge_repo.go` (build-tag bridge selecting `agents-sandbox-guest/homemanifest` versus the repo's `guestcmd/homemanifest` path), `fs.go` (`chmod`, `chown`, `mkdir`, `ln` direct-argv verbs), `fs_linux.go` (descriptor-relative recursive chown), `fs_other.go` (host-test fallback); `homemanifest/` is the stdlib-only shared manifest codec and three-way merge; production files are embedded under `guestcmd/` for the image context; `main_test.go` pins the stdlib-plus-`homemanifest` import boundary and shared exit constants, `http_test.go`/`sse_test.go`/`disk_test.go`/`open_test.go`/`resolve_test.go`/`home_manifest_test.go`/`fs_test.go`/`fs_linux_test.go` cover the verbs (`specs/runner-image/image-composition.md`)
- `data/` — build-context assets embedded into the image: the managed-base `Dockerfile`, `agents-sandbox-path.sh` (profile.d `PATH` merge, 0644), and `msb-trust.sh` (the vendored CA-trust helper, installed 0755; `msb-trust.LICENSE` beside it records provenance and is neither embedded nor shipped; see `specs/runner-image/ca-trust-helper.md`). The `xdg-open` shim names are symlinks in the final stage to the compiled `guestcmd` helper (`guides/agent-link-opening.md`)
- `render_integration_test.go` — `//go:build integration` docker-build tests for `RenderDockerfile` composition (no Dockerfile / managed base / custom Fedora base, each ± docker, plus the curl-less opencode2 helper acceptance test and the helper-ancestor normalization test). Run via `make test-integration`; wired into CI as a required job on code-affecting PRs, main pushes, release tags, and manual dispatch (the gating contract is `specs/ci/ci-pipeline.md`; the `run-integration` label is retired). The integration builds adopt the production build-CA bundle, assembled from the runtime's published CAs, so the suite runs inside an intercepted agents-sandbox VM as well as on a plain host; the Fedora fixtures install that bundle in the project body because the launcher trusts it only in its tool stages (see `specs/runner-image/image-composition.md`). A user's own Dockerfile that downloads over HTTPS still needs a [CA-trusting base](../../docs/recipes/docker-ca-trust.md).
- Custom-base requirements (build-time shadow-utils with `groupadd`, `useradd`, and `id`, `/bin/sh` and `sh` on `PATH` checked, a POSIX login shell whose path is root-owned and not writable by non-root accounts, a login profile sourcing `/etc/profile.d/*.sh`, `tar` checked, zoneinfo for the host time zone, Docker prerequisites when Docker runs, and no curl, df, chmod, chown, mkdir, or ln needed for launcher HTTP/SSE, disk-probe, filesystem setup, and link opening because the guest helper covers them; `mkdir` is still needed for `msb-trust chrome`) and unsupported bases (Alpine/distroless/scratch) are documented in `docs/runner-image.md`.

### `interceptconflict/` — Explains `intercept-tls: off` beside a secret

- `interceptconflict.go` — `Launch.Validate` (the launch refusal: setting, secret files, ways out) and `Launch.SavedSecretWarning` (the learn-apply and first-run-seed warning).

### `keepalive/` — Shared VM `Touch` keeper

- `keepalive.go` — `KeepAlive` (asynchronous loop) and `Start` (synchronous first touch), the shared keeper holding a VM against the runtime idle timer, used by `vm`'s ensure reconciliation hold, `prepare`'s startup hold, and `session`'s serve-only and directory-load keepers (`specs/vm/startup-keepalive.md`).

### `learn/` — Learn-mode invocation (`run --learn`, `config learn`, the after-run)

- `run.go` (`Begin`/`Passive`/`Overlay`/`Stop`/`CaptureBaseline`: start the channel before prepare, apply its overlay, take the baseline manifest and record the session in `state.HomeState`), `managed_baseline.go` (the versioned fingerprint of the launcher-provisioned config unit, shared with write-back comparison), `analyse.go` (`Analysis`/`Findings`/`SecretValue`/`Analyse`/`Summary`: read the home back, derive the findings, apply), `save_selection.go` (the strict managed-config selection that reuses transfer's numbered list), `prompt.go` (`Finish`/`FinishInput`, the Review and save / Save all / Later / Discard exit prompt, the summary renderer), `prune.go` (`PruneArtefacts`, the 30-day artefact sweep at startup), `owner.go` (the `learn-owner.lock` flock: `ClaimSession`, `ErrSessionOwned`), `unfinished.go` (`OfferUnfinished`: the next-run offer to continue or discard an interrupted session), `session_state.go` (session record, home binding and guarded review consumption) — the invocation wiring `analyser`/`learnapply`/`channel`/`readback` into the run lifecycle (`specs/onboarding/learn-mode/after-run.md`).
- `run_test.go`, `analyse_test.go`, `prompt_test.go`, `prune_test.go`, `owner_test.go`, `unfinished_test.go`, `main_test.go` — unit tests.

### `lifecycle/` — Run lifecycle vocabulary and trace

- `lifecycle.go` — the `StageID` constants and `Order()` of `specs/vm/lifecycle.md` (`TestOrderMatchesSpec` parses the spec's stage table), the nil-safe `Trace` recorder, and `Run`, the loop that runs an ordered `Stage` list and records each stage. No stage logic: `cmd`, `prepare` and `session` own their stages.

### `loginshell/` — Guest login-shell resolution

- `loginshell.go` — `Resolve` reads the `dev` account's shell from `/etc/passwd`, rejecting a missing user, an empty or non-absolute shell, and the non-session shells `nologin`/`false`/`true`; `Ensure` returns the shell recorded in `HomeState.login_shell` for the image digest, or resolves and records it (`specs/runner-image/login-shell-path.md`, `specs/state/state-model.md`)
- `loginshell_test.go`, `main_test.go` — unit tests.

### `mounts/` — Filesystem mount handling

- `mounts.go`
- `fuzz_test.go` — `FuzzResolveMountTarget`: a configured guest target must never equal or shadow a managed mount (`/workspace`, `/tmp`, `/home/dev`)

### `msb/` — Microsandbox SDK client

- The launcher's port over the microsandbox SDK (`specs/architecture/msb-seam.md`, #196): provider-owned role interfaces (`RuntimeInstaller`, `SandboxStore`, `VolumeStore`, `ImageStore`, `StorageStore`, `SandboxIdentity`, `SandboxLifecycleHandle`, `SandboxConfigReader`, `SandboxResourceControl`, `SandboxExecutor`, `SandboxStreamer`, `SandboxAttacher`, `SandboxJobs`, `SandboxObserver`, `SandboxLifecycle`, `SandboxActivity`) composed into the `Client`/`SandboxHandle`/`Sandbox` composites; consumers narrow to the role they use. `roles_boundary_test.go` pins `composite method set == union of roles`.
- `msb.go` (package doc, `Get` factory, the runtime seams/wrappers — `PinnedRuntimeVersion`/`EnsureRuntime`/`InstallRuntime`/`ValidateInstalled`), `client.go` (`Client` + `realMsbClient` + option seams), `sandbox.go` (`Sandbox`/`SandboxHandle` + reals), `job.go` (`Job`/`ShellResult`/`Stream*`), `volume.go`, `image.go` (`ImageHandle`/`ImageDetail`), `fs.go`, `errors.go` (the `Is*` classifiers), `status.go` (`VMStatusKind`, `GetVMStatus`) — the split interfaces and reals.
- `requests.go` — launcher-owned request types (`ExecRequest`, `AttachRequest`, `JobSpec`, `JobQuery`, `LifecycleOptions`, `LogQuery`+`LogSource`, `CompactionRequest`); `translate.go` — one translator per option family plus the reflection projection registers. The option-taking methods (`Shell`/`Exec`/`ShellStream`, `AttachWith`, `ExecDetached`, `ListJobs`, `Stop`/`Kill`/`Destroy`, `Logs`, `Compact`) accept these instead of `...msbSdk.*Option`.
- `storage_values.go` / `observation_values.go` / `image_values.go` / `enums.go` — the launcher-owned return types and enums: `StorageReport`/`PruneRequest`/`PruneReport`, `JobInfo`/`JobLogEntry`/`JobLogQuery`/`LogEntry`/`Metrics`, `ImageConfig`/`ImageLayer`/`ImagePruneReport`, and string-backed `SandboxStatus`/`BackendKind`/`VolumeKind`. `phase3_boundary_test.go` pins that `storage`/`pressure`/`resourceproposal`/`image`/`session` do not import the SDK.
- `spec_values.go` / `mount_values.go` / `port_values.go` / `secret_values.go` / `network_values.go` — the launcher-owned creation model: `SandboxSpec`/`VolumeSpec`, `MountConfig` + the `Mount` factory (bind/named/tmpfs; disk/owned via read-back), `PortBinding`/`PortProtocol`, `SecretEntry`/`SecretEnvOptions` + `Secret.Env`, `NetworkSpec`/`NetworkProfile`. `CreateSandbox`/`CreateVolume` take the specs; the creation paths and their producers (`network`, `envsecret`, `ports`, `state/fingerprint`) are SDK-free.
- `config_values.go` — the launcher-owned read-back model: `SandboxConfig`/`RootDiskConfig`, `ModifyOptions`/`ModificationPolicy`, `SandboxModificationPlan`/`ModificationConflict`, `DiskCompactionResult`/`DiskCompactionDiskResult`. `SandboxConfigReader.Config`/`ConfigMounts`/`ConfigPorts` and `SandboxResourceControl.Modify`/`Compact` return these; `ParseConfigMounts`/`ParseConfigPorts` build launcher values. `phase4_boundary_test.go` scans the whole module and asserts the SDK is imported only by `msb` (no residue).
- `configmounts.go`, `configports.go` — `ParseConfigMounts`/`ConfigMounts()` and `ParseConfigPorts`/`ConfigPorts()`: the live-mount and published-port read-back the Go SDK drops (`specs/vm/live-mount-readback.md`)
- `msbtest/` — the msb test doubles: `MockMsbClient` (the wide composite double; fields stay on the outer struct) and standalone role doubles (`MockImageStore`, `MockSandboxStore`, …) for narrower tests; `*_msb_test.go` — `//go:build msb` real-runtime tests

### `naming/` — Naming, labels, artifacts

- `artifact.go`, `labels.go`, `naming.go`, `projecttarget.go`

### `network/` — Network policy/config

- `network.go`, `tls.go`

### `options/` — Sandbox options, sizes, timeouts, worktree spec, run mode

- `mode.go`, `options.go`, `sizes.go`, `timeouts.go`, `worktree_spec.go`, `seams.go`
- `fuzz_test.go` — `FuzzParseOptions`: size-spec parsing against an independent overflow oracle, and `--worktree` slug validation

### `ports/` — Published-port grammar and residency

- `ports.go` — parses user port specs, probes free host ports (`FirstFreeHostPortExcluding`, via the `probeHostPort` seam), and composes the binding list; the self-contained domain layer mirroring `network/`, so `viperconfig` validates specs without importing `options`.

### `prepare/` — Run preparation: stages resolve-identity through setup-sandbox

- `prepare.go` — `PrepareSandbox`, the ordered `lifecycle.Stage` list of the prepare-owned stages with one `…Stage` step per stage (`resolveIdentityStage` is the single place that resolves the identity and builds the state key), the startup keeper held from `ensure-vm` through `setup-sandbox`, and the returned `Session` (which exposes the sandbox resource surface: `Resizer`, `BootMaxMemoryMiB`, `OfferBootMaxMemoryMiB`, plus `ReleaseStartupKeepAlive`/`Cleanup` for the handoff; `specs/vm/startup-keepalive.md`)
- `preview.go` — `PreviewSandbox`/`Preview`: the read-only `--dry-run` variant of the same stages
- `upgrade.go`, `upgrade_state.go` — the resolve-version stage (`resolveBuildVersion`, `availableAgentUpgrade`, `ResolveAgentVersionForBuild` shared with `build`) and the stale-marker startup recovery
- `image_disposition.go` — the unified runner-image rebuild decision (`resolveImageDisposition`, `pendingImageTargetsUpgrade`, background task registration and remember/skip handling)
- `reconfig.go` — the plan-reconfig decision: `readLiveProjectVM`, `resolveReconfigDecision`, `applyReconfigHomeAction`
- `run_envstate.go` — fingerprint persistence
- `prepare_sandbox_flow_test.go` (the prepare flow through `PrepareSandbox`), `prepare_sandbox_flow_integration_test.go` — flow and `integration`-tagged tests

### `pressure/` — VM resource-limit classification

- `pressure.go`, `disk.go` — classifies a memory (guest OOM kernel line, metrics headroom) or disk (in-guest usage) limit hit into the evidence classes of `specs/resources/resource-limit-proposal.md`.

### `pruning/` — Cleanup and prune of images, sandboxes, volumes

- `cleanup.go`, `compact.go`, `images.go`, `liveness.go`, `prune.go`, `report.go`, `sandboxes.go`, `storage.go`, `volumes.go` — `liveness.go` holds `PruneState`, its builder and the liveness rules (`prunable`, `retires`, `keepImage`, `allowsNativeImagePrune`) of `specs/vm/lifecycle.md`; `compact.go` backs `sandbox compact`; `storage.go` is the age-gated runtime-RAM phase (`PruneStorage`) that enriches the top-level `prune`
- `candidates.go`, `options.go`, `purge.go`, `state_sweep.go` — the `prune --purge` tier: retired-project candidate enumeration, `PruneOptions`, and volume/image/stale-state reclamation

### `readback/` — Host-side home-volume read-back for learn mode

- `readback.go` (`HomeVolumePath`: state → home volume → host path, with `ErrNoHomeVolume` distinct from `state.ErrStateNotFound`), `manifest.go` (`TakeManifest`/`Manifest.Changed`/`MaxHashedBytes`, the baseline change-detection manifest and its per-file content cap; pi's settings entry digests state-free through `pi_state_free.go` and compares on its digest alone), `pi_state_free.go` (`PiSettingsStateKeys`, the keys pi writes about its own use that the pi walk shares, and `piStateFreeHash`, the state-free digest at both session points), `read.go` (`Read`: config paths, static secrets with their `EnvVar` key — a dotenv key or the derived `<PROVIDER>_API_KEY` for an inline provider key — and provider-endpoint `Hosts`, recorded logins; `IsCredentialStorePath`, the agent-independent credential-store predicate the write-back refuses), `probe_opencode2.go` (bounded read of opencode2's SQLite `credential` table) — the fact source for the after-run analyser of `specs/onboarding/learn-mode/home-read-back.md`; read by `learn`'s after-run and `config learn`.

### `hookcheck/` — Static verdict on whether a claude-code or codex hook command can run in the sandbox

- `hookcheck.go` (`Command`, `Exec`) — conservative shell-AST check used by the hook review (`transfer/hooks.go`); its program list mirrors the managed base image (`image/data/Dockerfile`).
- `agent.go` (`Agent`, `ClaudeCode`, `Codex`) — what differs per agent: the scripts directory and the variables it sets; `script.go` (`Agent.Script`, `Agent.FromHome`) and `needs.go` (`CommandNeeds`, `ScriptNeeds`) build on it.

### `secretshape/` — Secret-shape detection shared by the seed and the transfer

- `secretshape.go` (`LooksLikeSecretValue`, the value-shape patterns and the table/argument rules), `keyshape.go` (secret-shaped key names: `NamesAStoredSecret`, `EntryLeaksValue`, `DecodedHoldsUndeclaredSecretValue`), `commandsecret.go`/`curlauth.go`/`shellwords.go` (the command rule: flags naming a secret, curl basic-auth pairs, userinfo, read as a POSIX shell reads them), `textsecret.go` (`TextLeaksSecret`), `reference.go` (`IsReferenceValue`, `NormalizeToken`) — a leaf imported by `readback`, `transfer`, and `firstrun`.

### `transfer/` — Config-transfer authorization

- `transfer.go` (`Transfer`, `TransferPolicy`/`WriteBackPolicy`, dispositions and the walker), `transfer_credentials.go`/`sanitize.go` (credential identity, reference forms, host scopes and placeholder replacement, `SanitizeConfig`; `CloneTransferValue` is shared with analyser), `decisions.go` (the decision constructors, value checks and member lookup the policies share; `LookupTransferPath` is shared with analyser), `removed_credentials.go` (the possible credentials of left-out and omitted settings, which `UnitWalk.Residue` looks for), `transfer_refusal.go` (value-free refusal reasons), `policy_rows.go` (`policyRow`/`rowTable`: each row carries its authorization, write-back comparison, consent and effect), and `setting_effect.go` (what a setting does for the user and the import advice derived from it). `setting_part.go` divides import parts and write-back save parts (opencode2 `mcp` is one save part); `selection_list.go` shares numbering, switching, and state between import and save; `import_line.go` renders redacted setting lines; `import_review.go` builds the import summary. `opencode2_policy.go`/`opencode2_rows.go` (the opencode2 policy and its rows), `claude_policy.go` (the claude-code policy and its rows), `codex_policy.go` (the codex seed and write-back policy and its rows), `writeback.go`/`unit_effect.go`/`effect_fingerprint.go` (the write-back comparison and effect fingerprints; `PathWithin` is shared with analyser), `unreviewed.go` (the unreviewed settings a write-back leaves out, the changes that depend on them, and `CheckSaved`) — imports `readback` for the facts (`Credential`, `LstatInHome`, `MaxHashedBytes`), never the reverse; spec `specs/onboarding/learn-mode/config-transfer.md`.
- `versions/versions.go` — the single source of the agent release each strict transfer policy was reviewed against: its `Reviewed` map is what the policies' `HarnessVersion` reads and what `devtool reviewed-releases` iterates, so neither keeps a second copy. An SDK-free leaf, which is what lets the `CGO_ENABLED=0` devtool build link it.

### `reconfig/` — Reconfiguration planning

- `plan.go`, `prompts.go` — plans and resolves a project VM's reconfiguration (fingerprint diff → recreate vs restart) and its prompt; a network recreate of a VM marked as learn-mode recording whose recorded entries match this run's wants is announced as the recording end with one line unless the learn owner and a client remain active (`Plan.RecordingEnded`, `specs/vm/reconfig-decision.md`)

### `reprovision/` — Reconfig and reprovision planning

- `config_files.go`, `config_slug.go`, `dependency_warning.go`, `reprovision.go` — materializes the agent config-merge subject and provisions the worktree's config files; `mount_writes.go` — the bind-mount write checks and their one-exec in-VM path resolution through the guest helper's `resolve` verb, with `ErrHelperOutdated` for an image that predates it and `ErrPathResolution` for any other answerless resolution (`specs/configuration/drop-in-provisioning.md`); `materialize.go` — host-target provisioning; `keep_login.go` — shared preservation of renewing logins for conditional home files. `unchanged_config.go` — the host files the drop-in copies unchanged as the agent's config.
- `managed_snippet.go` — previews the effective snippet merge and checks potential config siblings before integration write-back.
- `main_config.go`, `state_defaults.go` — reconciles the agent's main config against its recorded base and merges the launcher's state defaults into the agent's own state files, including claude-code's `mcp.json` owned table with its base and the mount and project-guard rules around them (`specs/configuration/main-config-ownership.md`, `specs/configuration/agent-state-defaults.md`).

### `resize/` — Live resource change and convergence

- `resize.go` — `ApplyLiveChange`: stages a `ModifyOptions` change with `NoRestart` and bounds the wait on the runtime's resize operations, counting a change applied only when every accepted operation converged; `IsStagingFailure` separates a pre-staging failure a caller may recover from. Shared by `vm.reconcileResourceConfig` and `autogrow`.

### `resourceproposal/` — Raise-limit proposal and persistence

- `proposal.go`, `detect.go`, `disk.go` — offers to raise a memory/disk/workspace/tmp limit after a detected hit and persists an accepted raise to the owning config layer (`specs/resources/resource-limit-proposal.md`).

### `secretbinding/` — Secret-binding decisions and project checks

- `binding.go` — `Decide` (write / reuse / conflict against user scopes and their agent config dirs) and `LockName`, the per-slug lock shared by learn and host import; `project.go` — project-config warnings; `project_secret.go` — `ProjectDeclaration`, the fail-closed read of project YAML and legacy secret names.

### `runtime/` — Runtime selection and private runtime home

- `home.go`, `runtime.go` — runtime selection plus the private runtime home (`PrivateHome`, home migration) of `specs/volumes/runtime-home-decoupling.md`; the install/version surface delegates to `msb`'s `PinnedRuntimeVersion`/`EnsureRuntime`/`InstallRuntime` wrappers, so the package no longer imports the SDK.

### `runtimemigration/` — Legacy runtime-home copy campaign

- `copy.go`, `legacy.go`, `notice.go`, `offer.go` — the opt-in legacy home-volume copy campaign (host-owned `migrations` registry) and the post-migration legacy-runtime notice

### `session/` — Session run and reaper

- `run.go`, `reaper.go` (last-client detach: Docker API running-container probe over the Unix socket through the guest helper), `directory_load.go` (waits until the agent daemon has loaded the attach target), `host_opener.go`, `interrupt_guard.go` (holds back a Ctrl-C until a learn run's exit prompt), `pressure_watch.go`, `run_pressure.go`, `serve_only_handoff.go` (hands the terminal back from the CLI's serve-only stdin watcher before the post-serve prompts) — the run/shell session loop, the idle reaper, the host-opener channel wiring (`internal/opener`), the post-attach resource-pressure probes, and the memory auto-grow supervisor started beside the pressure watcher on both the attach and serve-only paths (`specs/resources/memory-autogrow.md`); `Run` and `Shell` release prepare's startup keeper at their attach or serve-only handoff (`specs/vm/startup-keepalive.md`); a live learn channel marks its options as the recording (`NetworkRecording`/`NetworkBase`, `specs/vm/reconfig-decision.md`)

### `state/` — State transactions, locking, and project state

- `state.go`, `root.go`, `schema.go` — the `HomeState`/`RootState` documents (`state.go`/`root.go` hold the pure `parseHomeState`/`parseRootState` unmarshal steps the readers delegate to)
- `home_txn.go`, `root_txn.go` — the locked transaction API (`specs/state/state-model.md`): `WithHomeState`/`RecoverHomeState`/`WithRootState`/`RemoveHomeStateIf` plus the lockless reads
- `homelock.go`, `rootlock.go`, `lockkeys.go`, `lockregistry.go`, `projectvmlock.go` — the per-document lock files and the per-project VM lock (`ProjectVMLockDir` → `ensure-vm.lock`)
- `claim.go`, `clientlock.go` — client leases and claims
- `pending_image.go`, `pending_image_lock.go` — the keyed pending-image sidecar and its lock coordination (shared marker/prune lock, per-key background-job lock and read-only job-lock probes)
- `fingerprint.go`, `agent_version.go`, `root_repair.go` — the config fingerprint, the `agent_version` baseline writer (`specs/state/upgrade-state.md`), and root-state repair
- `move.go` — `SlugDir` and `MoveSlugDir`: a project's state slug directory, and the recursive merge that migrates a legacy origin-keyed state onto its checkout slug, returning the source-relative paths it could not move (#144).
- `references.go` — fail-closed project-state reference scan: `VolumeReferenceScans` (home references plus retained-replacement records), `ImageReferences` (the image analogue), and the shared state walk
- `project_trust.go` — the per-checkout approved project layer (`ApprovedProjectLayer`) the trust gate reads (`specs/configuration/project-config-trust.md`)
- `disk_pressure.go`, `resource_pressure.go` — the per-kind recorded resource-limit-hit markers (`specs/resources/resource-limit-proposal.md`); `sweep.go` — the stale-claim/lease/empty-slug-dir sweep primitives
- `fuzz_test.go` — `FuzzParseState`: both state documents must never panic, classify malformed bytes as `ErrStateUnparsable`, and serialize stably (a re-read of the writer's output yields the same bytes)

### `storage/` — Private-home storage accounting seam (backs `df`)

- `storage.go` — `Observe`: the six microsandbox storage categories (snake_case names, msb order, with `InUse`) plus the runtime host category; nil counters stay unknown, `ErrUnsupportedOperation` degrades to unknown with a report-level note.
- `host.go` — walks the private home's `bin`/`lib` runtime/FFI artifacts, summing regular files.

### `vm/` — Project-VM capabilities (largest)

- `exit.go`, `inspect.go`, `list.go`, `remove.go`, `provenance.go`, `setup_sandbox.go`, `vm_control.go`, `vm_env.go`, `vm_lifecycle.go`, `vm_name.go`, `vm_resources.go`, `worktree.go`, `worktree_request.go` (`inspect.go` is `InspectSandbox`: the sandbox-inspect detail seam; `vm_lifecycle.go` holds `EnsureProjectVM`, including the connect-to-hold keeper retry in `resolveExistingVM` (`specs/vm/startup-keepalive.md`); `vm_name.go` `FindProjectVM`/`ProjectVMName`/`ProjectVMHomeVolume`, `setup_sandbox.go` `SetUpSandbox` (config files, startup/docker/ready hook phases with detached jobs, dockerd, agent daemon, attach target); `remove.go` holds `RemoveSandbox`)
- `vm_lifecycle_test.go`, `setup_sandbox_test.go`, `setup_sandbox_flow_test.go`, `*_test.go` — lifecycle and setup tests plus one test file per unit

### `volume/` — Volume management

- `commit.go`, `host_copy.go` (the new-home-volume offer when the host copy is off), `inspect.go`, `list.go`, `operations.go`, `ownership.go`, `preview.go`, `prompt.go`, `remove.go`, `retained.go`, `state.go`, `throwaway.go`, `volume.go` (`ownership.go` is the shared `VolumeOwnership` snapshot — `LoadVolumeOwnership`/`NewVolumeOwnership`, `OwnersOf`/`AttributionKeys`/`SplitByScope` — used by candidates, `volume prune`, purge, and `volume remove`; `retained.go` is the failed edits' retained-replacement records: `markRetainedReplacement`, `clearRetainedRecord`, `releaseRetainedVolume`, `reuseRetainedReplacement`; `inspect.go` is `InspectVolume`: the volume-inspect detail seam; `state.go` holds `ResolveHomeVolume`/`EnsureNewHome`, including recovery of the live VM's mounted volume when the state file is lost)
