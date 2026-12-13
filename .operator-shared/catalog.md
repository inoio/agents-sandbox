# Shared Partition Catalog

## Tree

- `operator.md`
  - Description: Shared agent instructions not covered by `AGENTS.md` (the approval norm, the subagent model rule, a pointer to `guides/operator-brain-maintenance.md`, the skills policy, and the shared/private policy).
  - Read If: Auto-injected.
- `catalog.md`
  - Description: This catalog.
  - Read If: Auto-injected.
- `README.md`
  - Description: Operator Memory overview and install instructions.
  - Read If: Onboarding to Operator / setting up the plugin.

### `adr/` - Architecture decision records

- `adr/0001-yaml-handling.md`
  - Description: Decision record: the YAML write path (`oneyaml.dev/go`, `go.yaml.in/yaml/v4`) and the 16 MiB cap on untrusted config/secret/snippet reads (`internal/configread`).
  - Read If: Changing `viperconfig.WriteSetting`, the YAML edit path, or the `configread` bound; evaluating oneyaml vs goccy; touching `go.mod`'s YAML dependency or the `yaml/v3`↔`v4` choice; or triaging a `FuzzParseState` serialization-stability failure.
- `0002-rootless-docker-engine.md`
  - Description: Decision record: run the in-VM Docker engine rootless as `dev` rather than grant the root-equivalent `docker` group, and the prerequisites that decision pins.
  - Read If: Changing how the in-VM Docker engine is installed, started, or reached (`dockerAdoptionBlock`, `detached/dockerd.go`), its prerequisites, or evaluating podman/a daemonless builder/an authz proxy instead.
- `0003-warm-start-snapshots.md`
  - Description: Decision to keep cold-booting project VMs instead of warm-starting from microsandbox snapshots/fork/restore (#915): a disk baseline's spawn is no faster than a cached-image boot, a prepared VM cannot be full-captured (dockerd and the daemon are managed jobs) and is geometry-locked, and re-applying secrets needs a restart. Records the measured cold path and the conditions that would reopen it.
  - Read If: Considering warm-starting project VMs from snapshots, a pause/resume or kept-VM hot path, or why agents-sandbox does not snapshot project VMs.
- `adr/0004-local-secret-store.md`
  - Description: Decision record: the launcher defaults the microsandbox host secret store to the owner-private file backend instead of the OS keyring, so literal secrets work on headless hosts and in CI; keyring-when-available is #1108.
  - Read If: Changing the host secret store backend, `runtime.ApplyHome`, the private runtime home's `secrets/` tree, or the `MSB_SECRET_STORE` surface; diagnosing a sandbox create that fails with a D-Bus or Keychain error after the 0.8.5 upgrade.
- `adr/TEMPLATE.md`
  - Description: Template for an ADR in this directory (Context / Options / Decision / Consequences).
  - Read If: Writing a new ADR.

### `guides/` - How-to and reference notes for this partition

- `guides/adding-an-agent-profile.md`
  - Description: Checklist for a new built-in agent profile: verify upstream claims on the built binary, only the tool tree reaches the runner image, update and TLS-trust switches, credential-free drop-in and classifiable read-back, every place a profile touches, and the manual e2e bar for dropping the experimental flag.
  - Read If: Adding or reviewing an agent profile (`ImageSpec`, `ProvisionRules`, `ReadBackPaths`, `SessionResumer`, the `driver.Specs` entry); deciding whether a profile may drop `Experimental()`; an agent setting missing from the shipped image; a secret placeholder sent unsubstituted; or an upstream-behaviour claim that turned out wrong.
- `guides/agent-link-opening.md`
  - Description: How each agent opens a host link from inside the VM, the OSC 8 wrinkle, and the network-free VM→host opener transport.
  - Read If: Working on opening links/URLs on the host from inside the VM (#273), an in-VM `xdg-open` shim, agent opener behavior, or any VM→host action channel.
- `guides/ai-code-review.md`
  - Description: How this repo's AI PR reviewers are set up - the hosted Greptile reviewer on PRs and CodeRabbit (repo config), the maintainer-run correctness-review skill, the plan constraints on CodeRabbit's risk settings, and the reviewer-round and enqueue-preflight mechanics that follow from them.
  - Read If: Working on this repo's AI code-review setup or CodeRabbit configuration (merge/security risk instructions, path instructions, auto-approvals, tools); adding or replacing a reviewer bot; running a reviewer round and landing the result; or diagnosing CodeRabbit behaviour such as a withheld approval or `scripts/enqueue-pr.sh` refusing a PR on its review decision.
- `guides/branch-worktree-cleanup.md`
  - Description: How `scripts/cleanup-merged-branches.sh` (via `make cleanup-branches`) removes merged worktrees/branches and reports the rest, with its merge-detection tiers and safety guards.
  - Read If: Running or changing local repository maintenance, cleaning up worktrees or merged branches, or debugging a branch the sweep kept or removed.
- `guides/buildkit-engine-compatibility.md`
  - Description: Which Docker-API engines survive each BuildKit mechanism when building the runner image, per engine family, plus the render's feature-safety and BuildKit-only syntax.
  - Read If: Considering support for another Docker-API engine (or a builder-selection/fallback change) by evaluating which engines survive each BuildKit mechanism, or diagnosing a runner-image build that fails on a non-Docker engine.
- `guides/config-transfer-policy-maintenance.md`
  - Description: Maintainer procedure for a strict transfer policy: revision identity, evidence provenance, probing a new harness binary, refreshing the pinned models.dev snapshot and what a refresh may authorize, and the review checklist for a new policy row.
  - Read If: Adding, widening, or re-probing a harness transfer policy; refreshing `internal/modelsdev/data/catalogue.json` with `make modelsdev-catalogue`; or deciding whether a new provider/model/family/action belongs in a policy row.
- `guides/config-transfer-policy-review.md`
  - Description: Adversarial review checklist for automatic config transfer: structural credential identity, policy authorization, secret dependencies, parse ambiguity, and lifecycle validation.
  - Read If: Changing the host seed or managed-config transfer walker, defining key-path policies, or diagnosing credential-name collisions, orphan placeholders, or unrelated settings changed by substitution.
- `guides/dead-code-detection-go.md`
  - Description: How to run x/tools `deadcode` to find production code only tests keep alive, and why staticcheck U1000 cannot.
  - Read If: Looking for dead or unreferenced production code, auditing whether a seam is still wired, or evaluating a dead-code linter; for the gate, the pin, or the `//deadcode:ignore` marker, read `specs/ci/quality-gates.md`.
- `guides/dev-environment.md`
  - Description: The development VM's installed CLI tools, its `GOCACHE` placement, how its Operator preamble version is chosen, the in-sandbox `msb` suite path (nested-virt), the build-time CA trust, the container recipe for building the docs site and inspecting it without a VM browser (a containerised `w3m` and a `curl` crawl), and its standing environment limitations.
  - Read If: Choosing a CLI tool for a task; running `make test-msb` in the VM; building or inspecting the docs site locally (there is no browser in the VM); or hitting an environment limitation such as an unusable SSH remote, an absent CI run on a conflicted PR, a project Dockerfile body that cannot verify HTTPS, a "catalog ancestor ... permits path substitution" error from the launcher's runtime home, a `database schema is newer than this msb binary` refusal from the VM's older standalone `msb` CLI, or a mutation sweep that OOMs the VM (a bare `go run gomutants`); a host journey's prefill failing with Docker Hub `Not authorized` for a local project image despite a successful prebuild; questioning why `GOCACHE` is not on the home volume; or asking which Operator preamble (v2.0 or v2.1) a dev VM gets, or pinning it with `settings.json` in `~/.operator`.
- `guides/github-issue-workflow.md`
  - Description: How this repo tracks work on GitHub with the `gh` CLI, including the triage label vocabulary.
  - Read If: Creating, reading, labeling, or closing a GitHub issue; resolving the label vocabulary the `maintain` skill uses; or working through a skill that publishes to or reads from the issue tracker.
- `guides/github-merge-driver-support.md`
  - Description: Verdict, with primary sources: GitHub ignores `.gitattributes` merge drivers server-side, so `CHANGELOG.md merge=union` does not resolve a conflict.
  - Read If: Considering `merge=union`, a custom merge driver, or any `.gitattributes` merge attribute to auto-resolve conflicts on GitHub; or explaining why a server-side conflict persists when the CLI git merges cleanly.
- `guides/github-pr-workflow.md`
  - Description: The PR mechanics `guides/github-issue-workflow.md` does not cover: landing through the `main` merge queue (also a stack of PRs, bottom-up), the `GITHUB_TOKEN` bot-PR approval, and naming a changelog fragment's slug.
  - Read If: Opening, merging, or troubleshooting a PR; enqueueing one into the merge queue or landing stacked PRs; a bot PR that reports no checks; or naming a `changelog.d/` fragment before the PR number is known.
- `guides/harness-config-schema-evidence.md`
  - Description: Dated inventory of official configuration schemas/docs and agents-sandbox seed/read-back coverage for each built-in harness; distinguishes schema validity from transfer authorization.
  - Read If: Adding or reviewing a strict transfer policy for a built-in harness, assessing whether an upstream schema is version-matched or credential-safe, or deciding which harnesses need separate #849 follow-ups.
- `guides/learn-mode-verification.md`
  - Description: The durable procedure for verifying the learn-mode home read-back against a real microsandbox home - produce a learning session, dump and sanitize the home volume, probe `readback.Read`, leak-check the values, and record the result in the owning spec.
  - Read If: Repeating an S1-style per-harness read-back check; verifying a populated credential store (pi's `auth.json`, a login-store glob, an inline key); a harness's layout truth is unverified or suspected stale; or recovering the home-volume dump procedure the retired learn-mode spike carried.
- `guides/go-version-support.md`
  - Description: The module's minimum Go version and why it cannot be lower, with the evidence and primary sources.
  - Read If: Changing the `go` directive, `.go-version`, or a Go pin; asking whether a lower Go version can be advertised; or diagnosing a dependency/promoted-field/GOTOOLCHAIN "requires a newer Go" error.
- `guides/make-check-performance.md`
  - Description: How the Go build cache keys a compiled variant for `make check`/`make verify`, which build-tag set each target uses, the rules that keep targets from compiling the same variant twice, and how to read a slow check's per-target timing.
  - Read If: Changing the Makefile's check/verify targets or their build flags (`GOFLAGS_TRIMPATH`, `NO_EMBEDDED_FFI_TAG`, the `compile-all`/`lint`/`deadcode` tags); a `lint`/`test`/`compile-all` timing much higher than a warm rerun; deciding whether to add a tag set, reorder the heavy targets, or split `GOCACHE`; or a first run after a VM restart or Go bump that looks like a regression.
- `guides/msb-sdk-integration.md`
  - Description: Assessment of the agents-sandbox ⇄ microsandbox Go SDK integration after the v0.8 migration: what the migration did, unused SDK capabilities (snapshots/fork/restore, pause/resume, drain, ping/touch, metrics streaming, storage diagnosis, progress), where the adapter could adapt better (explicit contexts/collections, the captured-observation trade-off, the mounts/ports non-goal, unfolded typed errors), simplification opportunities (the value-projection layer and its drift register, duplicate factories, the role split), and the surfaces it declined (SSH/SFTP, the raw agent client, cloud-only services).
  - Read If: Evaluating the SDK v0.7→v0.8 work or reviewing `internal/sandbox/msb` (the seam, `roles`, `translate.go`, the drift register, the SDK boundary); planning a VM feature such as warm start, pause/resume, live resize, drain, metrics streaming, snapshots, or config inspection; looking for seam simplification; or weighing the SDK's SSH/SFTP or raw agent client (declined — the filesystem surface owns transfer).
- `guides/mutation-testing.md`
  - Description: Mutation testing for Go in this repo: the gomutants choice, how to close survivors, and the multi-turn sweep runbook.
  - Read If: Evaluating or changing a Go mutation-testing tool or the `make mutation` target; triaging LIVED mutants from a sweep; picking a `SINCE` scope for a branch/PR sweep; coordinating a #268 survivor-reduction pass; or deciding how a sweep may run in the VM (`MEMORY_CAP`/`WORKERS`, small scopes only).
- `guides/operator-brain-maintenance.md`
  - Description: Conventions for keeping this brain small and findable, and the structural rules `make brain-check` enforces.
  - Read If: Adding or editing a catalog entry, spec, plan, guide, or skill; writing a new freeform document; curating/retiring the brain; or a red `make brain-check` run.
- `guides/podman-engine-testing.md`
  - Description: How the alternative-engine claim is verified: the `integration-podman` job, rootless podman's unqualified-image refusal, and why the podman check is CI-only while the dev VM's rootless docker serves the docker-dependent builds.
  - Read If: Verifying podman (or another Docker-API engine) against the integration suite, or investigating a build failure naming an unqualified image.
- `guides/secret-placeholder-transcript-trap.md`
  - Description: Why a session dies once a microsandbox secret placeholder reaches the model context, how to observe the block, and the launcher's repair.
  - Read If: Diagnosing a model turn blocked by a secret violation, working on `secrets.common.allow-placeholder-for`/`BuildSecretsFromSpecs`/`placeholderHostsFor`, or envsecret passthrough hosts.
- `guides/test-runtime-cost.md`
  - Description: Where `go test ./...` wall time goes — the fixed test-binary link cost plus the script suites that now set the test phase — and the seams that set failure latency.
  - Read If: Speeding up `make test`, diagnosing a slow or hanging test run, adding a polling/wait seam or a `TestMain`, adding a real-SDK test, or deciding whether a test may consume a production timeout budget.
- `guides/vm-oom-crash-resilience.md`
  - Description: How the microVM enforces memory/disk/CPU limits, why an OOM kill is invisible from the launcher, how a sandbox can report no live metrics slot, the detect-and-propose mitigation path, and the host procedure for diagnosing a missing metrics slot.
  - Read If: Working on VM OOM/crash handling, a memory/disk/CPU limit-hit detector or "raise the limit" proposal, terminal corruption after an in-VM kill, a `Metrics` read that never succeeds (`no verified live metrics slot`), or the daemon/dockerd re-ensure and supervision behaviour.

### `specs/` - System contracts for this partition

#### `specs/agents/` - Agent profiles and their daemons

- `specs/agents/`
  - Description: Agent-profile contracts: `hermes-agent.md`, `notify.md`, `opencode2.md`.
  - Read If: Adding or changing an agent profile (the `hermes` install/`OwnsToolTree`, or opencode2's config-namespace fork / `ConfigDirAliaser` / `OPENCODE_SERVER_PASSWORD` / `DaemonHealthCmd`); the notify decode seam (`agent.EventStreamSpec`/`Parse`, `SessionListSpec`/`SessionRef`), `parentID` subagent filtering, the subtree done reasons (`DoneReasons`/`SubtreeDoneStates`, `notify.on-done-subagents-running`); or diagnosing an opencode2 session on `opencode/big-pickle`, a dead-looking opencode2 daemon, a `--worktree` that 404s, "notify does nothing on opencode2", or a Hermes launch that fails before its REPL.

#### `specs/architecture/` - Cross-cutting package seams and run orchestration

- `specs/architecture/`
  - Description: Cross-cutting contracts: `client-injection.md`, `dry-run-preview.md`, `msb-seam.md`, `package-boundaries.md`, `termio-ui.md`.
  - Read If: Changing a `docker.Get()`/`configpaths.Get()` call site or threading a client/path resolver; the `--dry-run`/`--dry-run-vm` or `options.Mode` boundary; the `msb` role interfaces/composites/mock or how a consumer depends on the seam; moving a Printer/report DTO between `cliout` and `view` or run-preparation code between `prepare` and `vm`; or a termio role interface, `termio.UI`/`New`, prompts/spinners, or non-TTY behavior; or upgrading the microsandbox SDK (`go get -u ./...`).

#### `specs/ci/` - CI pipeline and quality gates

- `specs/ci/`
  - Description: CI and gate contracts: `ci-pipeline.md`, `mutation-testing.md`, `quality-gates.md`.
  - Read If: Changing `.github/workflows/*.yml`, CI triggers, the merge queue/`merge_group`, the required-check set or `protect main` ruleset, the `changes` gate, the `run-integration*` labels or the integration jobs' `GH_TOKEN`, or changelog authoring; the `make mutation` target/`GOMUTANTS_VERSION` or the advisory `mutation` workflow; or `.golangci.yml`, the `lint` build-tag set, the dead-code/doc-link/`shellcheck` gates, the `actionlint` pin, or the guard-consistency checker (`ci/check-ci-guards.sh`, the exempt-path lists, the `github.event_name`/`on.pull_request.types` invariants).

#### `specs/configuration/` - Config scopes, keys, decoding, validation, project-config root and trust

- `specs/configuration/`
  - Description: Config contracts: `config-file-decoding.md`, `config-keys.md`, `config-scopes.md`, `config-value-validation.md`, `dialog-answers.md` (configurable answers for recurring dialogs), `drop-in-provisioning.md`, `main-config-ownership.md`, `project-config-root.md`, `project-config-trust.md`.
  - Read If: Config-file reading/classification/JSON5, a config key's env var or CLI flag, config-scope order or `configpaths.ConfigPaths`/`ConfigScopes`, VM size/duration validation, the drop-in's file scope (`agent.ProvisionRule`, `reprovision.provisionDestinations`/`ConfigFiles.Remove`, `firstrun.HostFiles`), the bare-layout project-config root/`core.bare`, or the project-config trust gate (`config harden`, provenance), or a recurring dialog's configured answer (`home-volume.on-image-change`); the agent's main config in the VM (`reconcileMainConfig`, `configmerge.Reconcile`); or diagnosing a file one loader accepts and another rejects, an in-VM agent setting lost between runs, a silently ignored env var, a rejected size, an in-VM instruction/skill file deleted when `provision-host-config` is off, a config-named file inside a skill tree seeding over the real config, or a run that refuses to start because `.agents-sandbox` changed.

#### `specs/conventions/` - Repo-wide conventions

- `specs/conventions/`
  - Description: `deprecation-policy.md` — how a flag/config key/env var/command is deprecated, and the register.
  - Read If: Deprecating or removing a CLI flag, config key, env var, or command; deciding whether a change needs a shim or a clean break; or enforcing the deprecation register in tests.

#### `specs/dev-image/` - This repo's dev-VM image composition

- `specs/dev-image/`
  - Description: `composition.md` — the dev-VM image's multistage `.agents-sandbox/Dockerfile` layout and per-stage version pins.
  - Read If: Editing `.agents-sandbox/Dockerfile` or the dev-VM toolchain; bumping a pinned dev tool or adding/removing an apt package; or diagnosing a dev-image rebuild that re-ran more than the changed component.

#### `specs/identity/` - Project, artifact, and sandbox identity and naming

- `specs/identity/`
  - Description: Identity contracts: `artifact-naming.md`, `checkout-identity.md`, `sandbox-identity.md`.
  - Read If: Changing `internal/sandbox/naming` or the name/reference constructors/parsers, or artifact discovery; the repo-vs-checkout slug derivation or the checkout-identity migration; the msb sandbox create/remove/attach paths, `EnsureProjectVM`, prune, the reaper, or reconfig-replace; or diagnosing a legacy artifact that stopped being found, `ErrSandboxReplaced`, or two checkouts sharing one VM.

#### `specs/network-and-secrets/` - Network profiles and secret scoping

- `specs/network-and-secrets/`
  - Description: `network-profiles.md`, `secret-header-scoping.md`, `interception-and-proxy.md`.
  - Read If: Changing `network.Policy`, profile parsing/validation, the `network.profile`/`--network`/`AGENTS_SANDBOX_NETWORK_PROFILE` surface, or network fingerprinting; per-secret header substitution or `envsecret.SecretSpec`/`BuildSecretsFromSpecs`; or the `network.intercept-tls`/`network.tls-bypass`/`network.disable-strict`/`network.proxy.*` surfaces.

#### `specs/onboarding/` - First-run guidance and learn mode

- `specs/onboarding/`
  - Description: `onboarding.md` (the first-run contract) and the learn-mode hub `learn-mode.md` with subspecs `learn-mode/observation-channel.md`, `learn-mode/home-read-back.md`, `learn-mode/findings-and-apply.md`, and `learn-mode/config-transfer.md`.
  - Read If: Working on `internal/firstrun` (the `Offer`/`Prompt` menu, `BuildFacts`, the UC4 `SeedFromHost`) or its `RootState` decision record, `provision-host-config`, `config harden`, first-run guidance, credential/auth handling, the doctor output/troubleshooting anchors, or the Get started docs; or on learn mode — the after-run analyser, a `run --learn`/`config learn` surface, a learned network policy or secret proposal, the observation channel, the home read-back, the strict config-transfer policy/credential identity, the finding and applier contract, or a learning session left behind by a crashed launcher (the owner lock, the offer to continue it).

#### `specs/release/` - Release branching, assets, self-upgrade, darwin cross-build

- `specs/release/`
  - Description: Release contracts: `darwin-cross-compile.md`, `release-asset-integrity.md`, `release-branching.md`, `self-upgrade-channels.md`.
  - Read If: The macOS/darwin cross-compile path, `make bootstrap`, or the zig stub setup; the self-update download/verify/replace path or the release checksums/asset publishing; where a release tag or a fix lands, cutting a patch release, or backporting; or `upgrade.channel`, canary resolution, the `--channel` switch, or the release CI's prerelease classification.

#### `specs/resources/` - Resource-limit detection and proposal

- `specs/resources/`
  - Description: Resource contracts: `resource-limit-proposal.md` — detecting a project-VM memory-OOM or full-disk limit hit and proposing a raise; `memory-autogrow.md` — the opt-in mid-session memory supervisor, its ceiling and host budget, and the enable/make-permanent offers.
  - Read If: Working on the OOM/disk limit-hit detector or raise proposal, the `pressure`/`resourceproposal` packages, the `msb.Sandbox.Metrics`/`Logs` seam, persistence of `memory`/`disk-size`/`workspace-quota`/`tmp-size`, the live root-disk grow, or the automatic terminal reset after an attach; or mid-session memory auto-grow, the `memory-autogrow.enabled`/`memory-autogrow.max` keys, the derived auto-grow ceiling, the growth step and host-reserve guard, or a VM whose memory grew without the config changing.

#### `specs/runner-image/` - Runner image build, composition, PATH, CA trust

- `specs/runner-image/`
  - Description: Runner-image contracts: `buildkit-build.md`, `ca-trust-helper.md`, `image-build.md`, `image-cache-refresh.md`, `image-composition.md`, `login-shell-path.md`.
  - Read If: The BuildKit builder selection/classic fallback or `DialHijack`, `image-cache-from`/`image-cache-to`, `build-ca-certificates`/`agents-sandbox-build-ca.crt`; TLS interception or secret-substitution failures in an app (Java/Gradle, Chrome), or the `msb-trust` helper; image build/caching or `BuildOptions.Force`/`--rebuild`, `image.EnsureImage`/`Build`/`EnsureLoaded`; the post-msb-crossing cache refresh, the `image-cache.version` marker/`image-cache.lock`, the `commandRefreshesImageCache` preflight predicate, the doctor image-cache line, or a `registry error: Not authorized` on a locally built image; `RenderDockerfile`/stage composition, layer caching, agent install methods, the `docker` switch, or custom-base handling; or runner-image PATH/login-shell (`-l`) handling.

#### `specs/state/` - Persisted state model and upgrade/provenance state

- `specs/state/`
  - Description: State contracts: `state-model.md`, `upgrade-state.md`, and `upgrade-window.md` (the N-2 direct-upgrade window and the rule for retiring old-state migrations).
  - Read If: Adding or changing launcher-global persisted state or the `state.yaml` shape; any state read-modify-write, the locking primitives, or recovery; `internal/atomicwrite`; or the upgrade prompt, `pendingUpgrade`/`resolveBuildVersion`/`recoverAgentVersion`, the `agent-version` label, `--agent-version`, or whether a state migration can be deleted.

#### `specs/testing/` - Test coverage, isolation, and harness smoke tests

- `specs/testing/`
  - Description: Test contracts: `test-coverage.md`, `test-isolation.md` (including parent-owned temp roots for helper subprocesses that call `os.Exit`), `harness-smoke-tests.md`, `msb-journeys.md`, `run-lock.md` (the per-checkout run lock serializing the msb suites, `mutation`, and `test-integration`), `release-surface-testing.md`, `shell-script-harnesses.md`.
  - Read If: Deciding what to test or triaging a failing `codecov/patch`/`codecov/project`; adding a test package/`TestMain`/double, debugging a test that reads real host state, fails under `-count>1`, or leaves `TestMainHelperProcess*` temp directories behind, the `//testenv:allow` ambient gate, or a state/config write to an unresolved root; an msb-tagged test that behaves as if an older microsandbox runtime ran or fails only on a reused `AGENTS_SANDBOX_MSB_TEST_HOME` home after an SDK bump (the version-checked runtime pair, `setMSBHome`'s resolver overrides); the harness smoke tests (`make test-msb`/`test-msb-cold`) or the journeys suite (`test/msb/journeys`, `make test-msb-journeys`, the journeys run report the job summary is rendered from, provider browser-login or MCP OAuth coverage); the per-checkout run lock or which resource-bound targets serialize; a Go `test/scripts` harness or the `RunScript`/`gittest`/`fakecmd` helpers; or verifying a release before tagging or running the surface sweep.

#### `specs/vm/` - VM lifecycle and per-VM behaviours

- `specs/vm/`
  - Description: Per-VM contracts: `lifecycle.md`, `detached-jobs.md`, `host-environment-defaults.md`, `idle-timeout.md`, `live-mount-readback.md`, `reconfig-decision.md`, `session-reaper.md`, `startup-hooks.md`, `workspace-bind-permissions.md`.
  - Read If: Any change to a run/shell/session lifecycle stage or cross-stage value (`prepare.PrepareSandbox`, `session.Run`/`Shell`, the `--dry-run*`/`--serve-only` modes); VM dockerd/agent-serve startup, readiness, or the idle timeout; the host facts defaulted into the VM env (time zone, UTF-8 locale, git identity) or a guest `date`/locale/commit-identity that differs from the host; reading a live VM's mounts or ports (an empty `cfg.Volumes`/`mounts (0)`); the reconfig decision or `ensure-vm.lock`; the reaper's `waitQuiescent`/`ReapPolicy`; a startup hook's interactivity or the `HookInteractive` seam; or the `/workspace` bind permission policy.

#### `specs/volumes/` - Home volume recovery/decoupling and volume commands

- `specs/volumes/`
  - Description: Volume contracts: `home-volume-recovery.md`, `runtime-home-decoupling.md`, `runtime-management-commands.md`.
  - Read If: Home-volume resolution (`ResolveHomeVolume`/`liveHomeVolume`) or diagnosing a duplicate/orphaned volume after state loss; the private `MSB_HOME`, the legacy home-volume migration prompt/notice, or `volume remove`; or volume/image/sandbox inspection, removal, disk compaction, or the `df`/`storage` accounting commands.

#### `specs/worktrees/` - The `/workspace` bind rule

- `specs/worktrees/`
  - Description: `worktree-layout.md` — the `/workspace` bind rule and guest-CWD derivation.
  - Read If: Changing the `/workspace` bind-source resolution, guest-CWD derivation, the worktree mount rule, or the outside-worktree shared-git-dir mount; or diagnosing a session that hides the worktree it was launched from, a `git` command that cannot resolve inside the VM, or the `--worktree` host git-dir side effect.

### `plans/` - TDD implementation plans

- `plans/2026-11-28-0.8-release-and-learn-gate-design.md`
  - Description: Design for shipping 0.8.0 stable with learn mode gated off behind `experimental.learn-mode` / `AGENTS_SANDBOX_EXPERIMENTAL_LEARN_MODE`, then 0.9.0-beta.1 with learn enabled and the #849 fail-closed read-back rewrite; records the release shapes, the two one-way doors (launcher state schemas and the forward-only microsandbox runtime database), and the 0.9 downgrade constraints.
  - Read If: Planning the 0.8.0/0.9.0-beta release sequence, the `experimental.learn-mode` gate, or the #849 fail-closed learn secret-guard rewrite and its coverage.
- `plans/2026-11-28-0.8-release-and-learn-gate-plan.md`
  - Description: TDD implementation plan for the design - WS1 release mechanics and WS2 the `experimental.learn-mode` gate for 0.8.0, then WS3 the #849 fail-closed read-back rewrite with its matrix/fuzz coverage and WS4 the `beta` self-upgrade channel for 0.9.0-beta.1.
  - Read If: Executing the 0.8.0/0.9.0-beta release plan, the `experimental.learn-mode` gate, or the #849 fail-closed learn secret-guard rewrite.
- `plans/2026-11-28-strict-config-transfer.md`
  - Description: TDD plan for the strict automatic config-transfer boundary, including the policy/parser feasibility gate, structural credential identities, dependent writes, and whole-config acceptance.
  - Read If: Executing #849 after the #897 assessment; defining transfer policies or implementing the sanitizer refactor, collision refusal, Apply dependencies, or their operational acceptance tests.
- `plans/2026-12-03-strict-transfer-task0.md`
  - Description: Evidence record for the opencode2 strict transfer: the parser probe results, how opencode2 v2.2.5 treats input per field, the observed permission actions, the measured real config, the models.dev snapshot provenance, and the harnesses the heuristic served. The policy itself lives in the spec.
  - Read If: Checking the evidence behind an opencode2 policy row or global rule, why a probe spelling/field refuses, the models.dev snapshot's contents and provenance, or which harnesses lost automatic transfer when the strict boundary landed.
- `plans/2026-12-06-agent-deprecations.md`
  - Description: TDD plan for #1042 P1-8, P1-9, P1-10: P1-10 shipped in #1050 (advertised lists hide deprecated profiles); P1-8 removed the opencode2 pre-GA beta comparator behind an `AcceptsVersion` guard; P1-9 deprecates `allow_any_host_dangerous` (removal 0.10.0); P1-6 (opencode v1 removal) is deferred to a removal-time plan.
  - Read If: Executing or resuming the remaining #1042 agent-deprecation work, or planning the later opencode v1 removal; changing an `agent.VersionAcceptor` (`opencode2Profile.AcceptsVersion`, `prepare.acceptsVersion`, the retired pre-GA beta comparator) or the version space a profile accepts; or touching the `allow_any_host_dangerous` warning or config key.
- `plans/2026-12-07-msb-slot-pool.md`
  - Description: TDD plan for the msb slot pool — a per-grant memory gate (`driver.SlotPool`) under the environment's parallel cap, replacing the one-shot parallel count in the startup smoke and journeys suites.
  - Read If: Executing or resuming the msb slot-pool work; changing harness admission (`HarnessConcurrency`/`HarnessConcurrencyFor`, `test/msb/driver/slotpool.go`), the smoke/journeys slot wiring, or what `AGENTS_SANDBOX_MSB_PARALLEL` means.
- `plans/2026-12-07-msb-prebuild-deadline.md`
  - Description: TDD plan for the msb prebuild's per-image deadline — one shared 30-minute context currently kills the whole cold prebuild when a single slow image outlives it.
  - Read If: Executing or resuming the cold-prebuild deadline fix; changing `test/msb/driver/launcher.go`'s `BuildHarnessImages`, `prepareTimeout`, or `prebuildConcurrency`; diagnosing a cold `make test-msb-cold` that fails with a context deadline while images are still building.
- `plans/2026-12-09-strict-transfer-slice-c.md`
  - Description: TDD plan for Slice C of #849: the opencode2 policy table, the pinned models.dev catalogue, the user-authorized path tier, the strict seed and write-back wiring (O1/O2/G4/D8/D9), and the per-run unsupported-harness report.
  - Read If: Executing or resuming the strict transfer enablement; changing the transfer walker in `internal/sandbox/readback`, `internal/modelsdev`, `internal/learnpatterns`, `learn.safe-key-patterns`, `configmerge.BuildLayers`, or the seed/write-back callers; or deciding how a path refusal is declared or a write-back provider consent is granted.
- `plans/2026-12-09-memory-autogrow.md`
  - Description: TDD plan for #965's opt-in mid-session memory supervisor — the conjunctive growth predicate, the shared live-resize applier, the `SandboxResizer` role, the `autogrow` policy unit (ceiling, 5% step, host guard), attach and serve-only wiring, and the enable/make-permanent/explicit-ceiling offers.
  - Read If: Executing or resuming the memory auto-grow work; changing the growth threshold/step, the auto-grow ceiling, the supervisor's teardown or host guard, or the post-session enable and permanence offers.
- `plans/2026-12-11-msb-0.8.5-upgrade.md`
  - Description: Short design for the microsandbox 0.8.5 upgrade — the SDK bump, the drift-register entry for the new `ModifyOptions` fields, and the launcher's default to the file-backed host secret store.
  - Read If: Executing or reviewing the msb 0.8.5 upgrade, the secret-store default, or the follow-up keyring issue #1108.
- `plans/2026-12-12-integration-image-build-ca.md`
  - Description: TDD plan for #1147 — the runner-image integration builds adopt the production build-CA bundle (parameterized `assembleBuildCACertificates`, an integration bundle helper) and the Fedora project-body fixtures trust the context CA, so `make test-integration` passes in an intercepted VM.
  - Read If: Changing the build-CA assembly or its test wiring in `internal/sandbox/image`, the Fedora fixtures in `render_integration_test.go`, or the release skill's `make test-integration` caveat; diagnosing `self-signed certificate in certificate chain` from an intercepted runner-image build.
- `plans/2026-12-12-learn-lock-login-hosts.md`
  - Description: Plan for #1123: the learned egress lock keeps the agent's login/token-refresh hosts; the per-harness hosts verified in the built artefacts with their evidence, and the remaining manual forced-refresh test.
  - Read If: Executing or resuming #1123; re-verifying or extending an agent's `LoginHosts`; running the manual forced-refresh test under a learned lock.

### `research/` - Findings on external tools and services

- `research/microsandbox-dns-host-change.md`
  - Description: Root cause of #1102 (a running sandbox loses DNS when the host changes network) in the microsandbox runtime, the upstream release that fixes it (0.8.5, PR #2316), and why the launcher cannot fix it itself.
  - Read If: Triaging #1102 or another "sandbox loses DNS after a network/VPN change" report; deciding whether a launcher change can fix host-DNS pinning; or revisiting the runtime pin after an upstream microsandbox release.
- `research/msb-0.8.5-release-review.md`
  - Description: Review of microsandbox v0.8.5 against the repo's v0.8.4 pin — the full delta, the Go SDK surface changes, the required drift-register and secret-store changes, known open issues, and the upgrade verdict.
  - Read If: Deciding whether to bump `github.com/superradcompany/microsandbox/sdk/go` past v0.8.4; planning the 0.8.5 adapter bump and its drift-register/secret-store/test changes; or revisiting the host-DNS (#1102) and local-archive (`Not authorized`) upstream fixes.
- `research/msb-base64-secret-substitution.md`
  - Description: Verifies against the microsandbox runtime source, model types, SDK, changelog and docs that the secret proxy substitutes a placeholder inside an `Authorization: Basic <base64>` header (decodes, replaces, re-encodes); verdict yes since v0.4.4-v0.4.6, so issue #999's base64 premise is wrong and the real blocker is hook-vs-dockerd ordering.
  - Read If: Answering whether base64/Basic-auth placeholders substitute, working issue #999 (docker login / registry auth from a startup hook), reviewing the "base64 wrapping defeats substitution" claim, or considering a substitution-aware Basic-auth path.
- `research/release-binary-hardening.md`
  - Description: Sourced survey of pre-release hardening for the Go release binaries — what `-trimpath`/`-buildvcs`/`-s -w`/build-id actually do (and do not do), why Go ignores `SOURCE_DATE_EPOCH`, why CGO caps reproducibility, why the SDK's FFI `.so` sets the glibc 2.28 floor, and verdicts on attestation, SBOM, signing, `go mod verify`, and reproducible-build checks.
  - Read If: Changing the `build-release` flags or `release`/`publish` workflow jobs; adding provenance attestation, an SBOM, tag signing, or a reproducible-build check; deciding the Zig glibc target; or answering whether a release-binary property (reproducibility, `netgo`, static linking) is achievable.
- `research/coderabbit-oss-plan-limits.md`
  - Description: What CodeRabbit publishes about the OSS plan's star-based thresholds — the 1-10/hour and 100-300-file ranges, the under-10-stars manual trigger, and the evidence that no star-to-limit mapping exists.
  - Read If: Asking what a public repository's CodeRabbit review allowance is, whether OSS limits scale with stars, or changing the CodeRabbit settings or plan assumptions.
- `research/greptile-oss-program-alternatives.md`
  - Description: Verifies Greptile's open-source program terms (the reported 300→100 credits/month change), surveys AI code-review alternatives for open source projects, and gives a CodeRabbit-vs-Greptile head-to-head (approach, OSS terms, pricing, accuracy, fit).
  - Read If: Evaluating Greptile's open-source terms or credit change, comparing CodeRabbit vs Greptile, choosing an AI code reviewer for this repo, or replacing/adding a reviewer bot; for the adopted setup, see `guides/ai-code-review.md`.
