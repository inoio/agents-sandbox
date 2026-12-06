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
- `adr/TEMPLATE.md`
  - Description: Template for an ADR in this directory (Context / Options / Decision / Consequences).
  - Read If: Writing a new ADR.

### `guides/` - How-to and reference notes for this partition

- `guides/adding-an-agent-profile.md`
  - Description: Checklist for a new built-in agent profile: verify upstream claims on the built binary, only the tool tree reaches the runner image, update and TLS-trust switches, credential-free drop-in and classifiable read-back, and every place a profile touches.
  - Read If: Adding or reviewing an agent profile (`ImageSpec`, `ProvisionRules`, `ReadBackPaths`, the `driver.Specs` entry); an agent setting missing from the shipped image; a secret placeholder sent unsubstituted; or an upstream-behaviour claim that turned out wrong.
- `guides/agent-link-opening.md`
  - Description: How each agent opens a host link from inside the VM, the OSC 8 wrinkle, and the network-free VM→host opener transport.
  - Read If: Working on opening links/URLs on the host from inside the VM (#273), an in-VM `xdg-open` shim, agent opener behavior, or any VM→host action channel.
- `guides/ai-code-review.md`
  - Description: How this repo's AI PR reviewers are set up - the hosted Greptile reviewer on PRs and CodeRabbit (repo config), the maintainer-run correctness-review skill, and the plan constraints on CodeRabbit's risk settings.
  - Read If: Working on this repo's AI code-review setup or CodeRabbit configuration (merge/security risk instructions, path instructions, auto-approvals, tools); adding or replacing a reviewer bot; or diagnosing CodeRabbit behaviour such as a withheld approval.
- `guides/branch-worktree-cleanup.md`
  - Description: How `scripts/cleanup-merged-branches.sh` (via `make cleanup-branches`) removes merged worktrees/branches and reports the rest, with its merge-detection tiers and safety guards.
  - Read If: Running or changing local repository maintenance, cleaning up worktrees or merged branches, or debugging a branch the sweep kept or removed.
- `guides/buildkit-engine-compatibility.md`
  - Description: Which Docker-API engines survive each BuildKit mechanism when building the runner image, per engine family, plus the render's feature-safety and BuildKit-only syntax.
  - Read If: Considering support for another Docker-API engine (or a builder-selection/fallback change) by evaluating which engines survive each BuildKit mechanism, or diagnosing a runner-image build that fails on a non-Docker engine.
- `guides/config-transfer-policy-review.md`
  - Description: Adversarial review checklist for automatic config transfer: structural credential identity, policy authorization, secret dependencies, parse ambiguity, and lifecycle validation.
  - Read If: Changing the host seed or managed-config sanitizer, defining key-path policies, or diagnosing credential-name collisions, orphan placeholders, or unrelated settings changed by substitution.
- `guides/dead-code-detection-go.md`
  - Description: How to run x/tools `deadcode` to find production code only tests keep alive, and why staticcheck U1000 cannot.
  - Read If: Looking for dead or unreferenced production code, auditing whether a seam is still wired, or evaluating a dead-code linter; for the gate, the pin, or the `//deadcode:ignore` marker, read `specs/ci/quality-gates.md`.
- `guides/dev-environment.md`
  - Description: The development VM's installed CLI tools, its `GOCACHE` placement, the in-sandbox `msb` suite path (nested-virt), the build-time CA trust, and its standing environment limitations.
  - Read If: Choosing a CLI tool for a task; running `make test-msb` in the VM; or hitting an environment limitation such as an unusable SSH remote, an absent CI run on a conflicted PR, a project Dockerfile body that cannot verify HTTPS, a "catalog ancestor ... permits path substitution" error from the launcher's runtime home, or a mutation sweep that OOMs the VM (a bare `go run gomutants`); a host journey's prefill failing with Docker Hub `Not authorized` for a local project image despite a successful prebuild; or questioning why `GOCACHE` is not on the home volume.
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
- `guides/go-version-support.md`
  - Description: The module's minimum Go version and why it cannot be lower, with the evidence and primary sources.
  - Read If: Changing the `go` directive, `.go-version`, or a Go pin; asking whether a lower Go version can be advertised; or diagnosing a dependency/promoted-field/GOTOOLCHAIN "requires a newer Go" error.
- `guides/kvm-agent-testing.md`
  - Description: Manual host-accept procedure for the KVM-guest agent environment - the ordered checks that `make kvm-agent`, `make kvm-agent-provision`, and `agents-sandbox config provision` behave on a real KVM host.
  - Read If: Accepting the KVM-guest agent work on a host; verifying an agent runs on the guest, gets the launcher's provisioned config, and can build the launcher and run the `msb` suites; or debugging a guest missing opencode2, tmux, or the toolchain.
- `guides/kvm-guest.md`
  - Description: The libvirt KVM guest for running the msb test suites and an agent that works on this repo outside the sandbox - it also requires nested virtualization, so it is not an option for a host without it (the nested-virt development VM can run them in-sandbox), the `scripts/kvm-guest.sh` provisioner and its `make kvm-up`/`kvm-sync`/`kvm-prime`/`kvm-run`/`kvm-agent`/`kvm-agent-provision`/`kvm-sync-back`/`kvm-pause`/`kvm-down` targets, the shared-across-worktrees guest and its state-derived branch lock, the host git remote the guest pulls from and pushes to over a `git-shell`-restricted key, the disk-backed reuse root the guest pre-creates, the nested-KVM prerequisites, and the volatile host-firewall fix guest egress needs.
  - Read If: Running the msb suites (`make test-msb`, `make test-msb-journeys`) outside the sandbox on a host with nested virtualization; running an agent (opencode2) on the guest so it can build the launcher and drive real VMs (`make kvm-agent`, `make kvm-agent-provision`) or pushing its branches to the host; provisioning, pausing, or destroying the libvirt guest; handing the shared guest between branches or diagnosing an `in use by branch` refusal, an `owner label` message, or an unexpected `domstate`; priming the guest's runner-image/msb cache from the host (`make kvm-prime`) or diagnosing a `prime` that copies nothing; diagnosing a guest with no DNS/egress behind Docker's `ip filter` table; the guest's host git remote (`make kvm-sync`, guest `git push`, the `git-shell`-restricted key) or a sync that refuses; or changing `scripts/kvm-guest.sh`.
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
  - Description: Where `go test ./...` wall time goes and the seams that set failure latency.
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
  - Read If: Working on `internal/firstrun` (the `Offer`/`Prompt` menu, `BuildFacts`, the UC4 `SeedFromHost`) or its `RootState` decision record, `provision-host-config`, `config harden`, first-run guidance, credential/auth handling, the doctor output/troubleshooting anchors, or the Get started docs; or on learn mode — the after-run analyser, a `run --learn`/`config learn` surface, a learned network policy or secret proposal, the observation channel, the home read-back, the strict config-transfer policy/credential identity, or the finding and applier contract.

#### `specs/release/` - Release branching, assets, self-upgrade, darwin cross-build

- `specs/release/`
  - Description: Release contracts: `darwin-cross-compile.md`, `release-asset-integrity.md`, `release-branching.md`, `self-upgrade-channels.md`.
  - Read If: The macOS/darwin cross-compile path, `make bootstrap`, or the zig stub setup; the self-update download/verify/replace path or the release checksums/asset publishing; where a release tag or a fix lands, cutting a patch release, or backporting; or `upgrade.channel`, canary resolution, the `--channel` switch, or the release CI's prerelease classification.

#### `specs/resources/` - Resource-limit detection and proposal

- `specs/resources/`
  - Description: `resource-limit-proposal.md` — detecting a project-VM memory-OOM or full-disk limit hit and proposing a raise.
  - Read If: Working on the OOM/disk limit-hit detector or raise proposal, the `pressure`/`resourceproposal` packages, the `msb.Sandbox.Metrics`/`Logs` seam, persistence of `memory`/`disk-size`/`workspace-quota`/`tmp-size`, the live root-disk grow, or the automatic terminal reset after an attach.

#### `specs/runner-image/` - Runner image build, composition, PATH, CA trust

- `specs/runner-image/`
  - Description: Runner-image contracts: `buildkit-build.md`, `ca-trust-helper.md`, `image-build.md`, `image-cache-refresh.md`, `image-composition.md`, `login-shell-path.md`.
  - Read If: The BuildKit builder selection/classic fallback or `DialHijack`, `image-cache-from`/`image-cache-to`, `build-ca-certificates`/`agents-sandbox-build-ca.crt`; TLS interception or secret-substitution failures in an app (Java/Gradle, Chrome), or the `msb-trust` helper; image build/caching or `BuildOptions.Force`/`--rebuild`, `image.EnsureImage`/`Build`/`EnsureLoaded`; the post-msb-crossing cache refresh, the `image-cache.version` marker/`image-cache.lock`, the `commandRefreshesImageCache` preflight predicate, the doctor image-cache line, or a `registry error: Not authorized` on a locally built image; `RenderDockerfile`/stage composition, layer caching, agent install methods, the `docker` switch, or custom-base handling; or runner-image PATH/login-shell (`-l`) handling.

#### `specs/state/` - Persisted state model and upgrade/provenance state

- `specs/state/`
  - Description: State contracts: `state-model.md`, `upgrade-state.md`, and `upgrade-window.md` (the N−2 direct-upgrade window and the rule for retiring old-state migrations).
  - Read If: Adding or changing launcher-global persisted state or the `state.yaml` shape; any state read-modify-write, the locking primitives, or recovery; `internal/atomicwrite`; or the upgrade prompt, `pendingUpgrade`/`resolveBuildVersion`/`recoverAgentVersion`, the `agent-version` label, `--agent-version`, or whether a state migration can be deleted.

#### `specs/testing/` - Test coverage, isolation, and harness smoke tests

- `specs/testing/`
  - Description: Test contracts: `test-coverage.md`, `test-isolation.md`, `harness-smoke-tests.md`, `msb-journeys.md`, `release-surface-testing.md`, `shell-script-harnesses.md`.
  - Read If: Deciding what to test or triaging a failing `codecov/patch`/`codecov/project`; adding a test package/`TestMain`/double, debugging a test that reads real host state or fails under `-count>1`, the `//testenv:allow` ambient gate, or a state/config write to an unresolved root; the harness smoke tests (`make test-msb`/`test-msb-cold`) or the journeys suite (`test/msb/journeys`, `make test-msb-journeys`, provider browser-login or MCP OAuth coverage); a Go `test/scripts` harness or the `RunScript`/`gittest`/`fakecmd` helpers; or verifying a release before tagging or running the surface sweep.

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

- `plans/2026-11-15-learn-mode-spike.md`
  - Description: Validation spike for learn mode: the host-run experiments behind the observation channel, with S1's per-harness home read-back still open (opencode2 only). Harness: `spike/learn-mode/`.
  - Read If: Picking up the unrun per-harness read-back (S1), rerunning an experiment, or checking an unverified observation-channel assumption (proxy reachability under `none`, egress bypass, denial logging, DNS coverage, per-harness credential layout).
- `plans/2026-11-20-harness-promotion-e2e.md`
  - Description: Manual e2e runbook and promotion bar for dropping the experimental flag from claude-code, codex, and pi for 0.8 (#783): isolated journeys A–I, known blockers (#767, #768), and the results table.
  - Read If: Running or resuming the 0.8 harness e2e pass, or deciding whether an agent profile may drop `Experimental()`.
- `plans/2026-11-21-msb-journeys.md`
  - Description: Executed implementation plan for #793 (first slice of the harness-journeys acceptance harness): host-side libvirt KVM-guest tooling (`scripts/kvm-guest.sh` + `make kvm-*`), the `test/harness`→`test/msb/startup` rename with the shared untagged `test/msb/driver`, the gate-scope changes (dead-code `test/` filter, ambient scan over non-test `.go` under `test/`, the production-closure contract test), `make test-msb-journeys` with the named-step journey model, the learn-mode journeys (UC1, UC4, `config learn`, attribution), and the surface-sweep block. Kept for its task record.
  - Read If: Working on the KVM-guest tooling, `test/msb/{driver,startup,journeys}`, the journeys' `Journey`/`Step` model, or the dead-code/ambient `test/` gate scope; or mapping the task history of #793. For current behaviour read `specs/testing/msb-journeys.md` instead.
- `plans/2026-11-27-msb-projection-reduction-design.md`
  - Description: Design for #924, making the msb seam's currency a stated rule (behavior-bearing launcher types vs pure-data observation aliases) so the value-projection layer and its reflection drift register shrink and stay bounded. Records the three approaches, the measured inventory, and the chosen strict variant.
  - Read If: Changing which `internal/sandbox/msb` types are launcher-owned vs SDK aliases; the seam's currency rule; or the drift-register scope.
- `plans/2026-11-27-msb-projection-reduction-plan.md`
  - Description: TDD implementation plan for #924: five alias tasks, one register-scope task, and a spec/changelog task, atop the v0.8 migration branch.
  - Read If: Executing #924, or resuming its inline execution (ledger under `.superpowers/sdd/`).
- `plans/2026-11-27-msb-adapter-decisions-design.md`
  - Description: Design for #923, atop the #924 reduction: adopt an explicit `LocalContext` and its `Sandboxes()`/`Volumes()` collections behind the adapter's existing seams, and record decisions for the captured-observation contract, the `Is*` error classes, the enum policy, and the unavailable/redacted inspection zero-value convention.
  - Read If: Working on #923; changing how `internal/sandbox/msb` resolves its destination (`LocalContext`, the `MSB_HOME` pin) or the package-level sandbox/volume seams; or asking why `Status`/`Image`/`Config` are snapshots, why the `Is*` predicates stay, or how an unavailable inspection field is reported.
- `plans/2026-11-27-msb-adapter-decisions-plan.md`
  - Description: TDD implementation plan for #923: the explicit `LocalContext` destination plus the contract tests and `msb-seam.md` clauses for the captured-observation, error-class, enum, and unavailable-inspection decisions.
  - Read If: Executing #923 after its design lands; or resuming it inline.
- `plans/2026-11-27-msb-lifecycle-design.md`
  - Description: Design for #916: replace the silent-exec keepalive with the SDK's `Touch`, add an opt-in `max-lifetime` (`WithMaxDuration`) bound, and record `Ping`, `RequestDrain`, `WaitUntilStopped`/`WaitForStatus`, and `Pause`/`Resume` as non-adoptions with reasons.
  - Read If: `session.keepVMAlive` or its callers, a keepalive that fails to hold a VM, the `max-lifetime`/`auto-stop-timeout` keys, `WithMaxDuration`/`WithIdleTimeout`, or a request to pause/resume or drain a VM.
- `plans/2026-11-27-msb-lifecycle-plan.md`
  - Description: TDD implementation plan for #916: the `SandboxActivity` role and `Touch` adapter, the capped Touch keeper with the idle timeout threaded through the reaper and serve-only paths, the `max-lifetime` config key → `RunOptions.MaxLifetime` → `SandboxSpec.MaxDuration` → `WithMaxDuration` creation mapping, and the spec/guide/changelog updates.
  - Read If: Executing #916, or resuming it inline; touching `internal/sandbox/session/reaper.go`'s keeper, the `max-lifetime` config key, or the `WithMaxDuration` mapping.
- `plans/2026-11-27-msb-metrics-design.md`
  - Description: Design for #918: replace the pressure watcher's point-read polling with the SDK's `MetricsStream` (with a polling fallback), and defer `AllSandboxMetrics` and the `msb-metrics` OTLP sidecar, restating the unknown-is-not-zero rule.
  - Read If: `session/pressure_watch.go`, the `SandboxObserver.MetricsStream` seam, a metrics spike missed between point reads, `AllSandboxMetrics`, the `msb-metrics` sidecar, or a nullable metrics field rendering as zero.
- `plans/2026-11-27-msb-metrics-plan.md`
  - Description: TDD implementation plan for #918: add the `MetricsStream` seam on both `SandboxObserver` and `SandboxResourceControl` plus the doubles, stream the session pressure watcher with a first-`Recv` polling fallback and bounded teardown, record the deferred fleet/sidecar, and pin the real-runtime stream contract.
  - Read If: Executing #918; `session/pressure_watch.go`, `startPressureWatcher`/`foldSample`, `metricsStreamStopTimeout`, or the `msb.SandboxObserver`/`SandboxResourceControl`/`MetricsStream`/`newMetricsStream` seam.
- `plans/2026-11-27-msb-storage-diagnosis-design.md`
  - Description: Design for #919: stop dropping `PruneStorage`'s per-object entries and `Truncated` from `PruneReport` (surfaced in the explicit `prune` render/JSON), and defer `DiagnoseStorage` and `RecoverStorage` as recorded non-adoptions.
  - Read If: `internal/sandbox/storage`, `pruning.PruneStorage`, the `PruneReport` entries/`truncated`, `DiagnoseStorage`/`RecoverStorage`, or the `prune` report render.
- `plans/2026-11-27-msb-storage-diagnosis-plan.md`
  - Description: TDD implementation plan for #919: carry `PruneStorage`'s per-object `Entries`/`Truncated` through the msb seam and `pruning.StorageReport`, surface them in the explicit `prune` render/JSON, and join per-entry errors into the aggregate prune error.
  - Read If: Executing #919; `msb.PruneReport`/`PruneEntry`, `pruneReportFrom` or the `storagePruneReportProjected` register, `pruning.PruneStorage`/`StorageReport`, or the explicit prune human/JSON render.
- `plans/2026-11-27-msb-filesystem-transfer-design.md`
  - Description: Design for #920: add a cwd-scoped, running-VM `sandbox cp`/`copy` command for host↔project-VM files, adopt `SandboxFS.CopyFromHost`/`CopyToHost`, and reverse the spec's "dropped" decision (VM↔VM, directories, and address-by-name are out of scope).
  - Read If: `msb.SandboxFS` or `CopyFromHost`/`CopyToHost`, a `sandbox cp`/patch-export flow, or the `sandbox copy`/`cp` drop in `specs/volumes/runtime-management-commands.md`.
- `plans/2026-11-27-msb-filesystem-transfer-plan.md`
  - Description: TDD implementation plan for #920: the `SandboxFS.CopyFromHost`/`CopyToHost` seam and `realSandboxFS` adapter, the cwd-scoped running-VM `vm.CopyProjectFile`, the `sandbox copy`/`cp` CLI command, and the spec/guide/docs/changelog updates.
  - Read If: `sandbox cp`/`sandbox copy`, `vm.CopyProjectFile`, `msb.SandboxFS.CopyFromHost`/`CopyToHost`, or `realSandboxFS`; a `vm:` operand; or the `sandbox copy`/`cp` "dropped" note in `specs/volumes/runtime-management-commands.md`.
- `plans/2026-11-27-host-environment-defaults.md`
  - Description: TDD implementation plan for #808: the `internal/sandbox/hostenv` resolver (host time zone, UTF-8 locale, git identity), the `prepare.loadEnvFingerprints` merge under configured env values, the sealed test seam, and the docs/changelog tasks.
  - Read If: Executing #808, or resuming its inline execution.
- `plans/2026-11-29-learn-attribution-credential-identity.md`
  - Description: Executed TDD implementation plan for #955: populate `channel.Attribution.Credential`/`SawReal`/`SawPlaceholder` by threading the run's configured secrets into the observation channel, the two-phase `Observer.SetCredentials` seam (the secrets load inside `prepare`, after `learn.Begin`), the containment/casing/ambiguity matching rule, the attribution dedupe-key fix, the analyser supersede test, and the route-gated journey flip. The route decision is Task 0.
  - Read If: Working on #955 or learn-mode credential attribution; touching `channel.Attribution`/`recorder.attribute`/`dedupeAttributions`, `Observer.SetCredentials`, `prepare.Session.Secrets`, `analyser.credentialHosts`, or the `proxy-observes-the-stub` journey.
- `plans/2026-11-28-0.8-release-and-learn-gate-design.md`
  - Description: Design for shipping 0.8.0 stable with learn mode gated off behind `experimental.learn-mode` / `AGENTS_SANDBOX_EXPERIMENTAL_LEARN_MODE`, then 0.9.0-beta.1 with learn enabled and the #849 fail-closed read-back rewrite; records the release shapes, the two one-way doors (launcher state schemas and the forward-only microsandbox runtime database), and the 0.9 downgrade constraints.
  - Read If: Planning the 0.8.0/0.9.0-beta release sequence, the `experimental.learn-mode` gate, or the #849 fail-closed learn secret-guard rewrite and its coverage.
- `plans/2026-11-28-0.8-release-and-learn-gate-plan.md`
  - Description: TDD implementation plan for the design - WS1 release mechanics and WS2 the `experimental.learn-mode` gate for 0.8.0, then WS3 the #849 fail-closed read-back rewrite with its matrix/fuzz coverage and WS4 the `beta` self-upgrade channel for 0.9.0-beta.1.
  - Read If: Executing the 0.8.0/0.9.0-beta release plan, the `experimental.learn-mode` gate, or the #849 fail-closed learn secret-guard rewrite.
- `plans/2026-11-28-strict-config-transfer.md`
  - Description: TDD plan for the strict automatic config-transfer boundary, including the policy/parser feasibility gate, structural credential identities, dependent writes, and whole-config acceptance.
  - Read If: Executing #849 after the #897 assessment; defining transfer policies or implementing the sanitizer refactor, collision refusal, Apply dependencies, or their operational acceptance tests.
- `plans/2026-11-29-msb-image-cache-refresh-design.md`
  - Description: Design for the post-SDK-crossing image-cache refresh: a v0.7-cached runner manifest lacks `pull_auth: local_archive`, so v0.8 sandbox-create pulls Docker Hub and fails `Not authorized`; the chosen approach is a one-time forced re-load of launcher-owned runner images keyed on the pinned SDK version via a `$MSB_HOME/.agents-sandbox/image-cache.version` marker, hooked in the CLI preflight, with inform-don't-prompt UX. This design record is superseded on the walk rules by `specs/runner-image/image-cache-refresh.md`, which owns the current contract.
  - Read If: Working on the msb image-cache refresh, the `image-cache.version` marker or `image-cache.lock`, the preflight hook, `docker.IsNotFound` for images, or a `registry error: Not authorized` on a locally built runner image after an msb update; or deciding where an existing-crossing repair belongs.
- `plans/2026-11-29-msb-image-cache-refresh-plan.md`
  - Description: TDD implementation plan for the msb image-cache refresh: the docker not-found classifier, the marker/freshness gate/lock, the per-ref reload walk, `RefreshRunnerImages`/`EnsureCacheFresh`, the CLI preflight hook and command predicate, the doctor line, the `msb`-tagged host regression test, and the docs/spec/changelog.
  - Read If: Executing the image-cache-refresh work, or resuming it inline; touching `internal/sandbox/image/cache_refresh.go`, `cmd/agents-sandbox/commands.go`'s preflight, or the doctor image-cache line.
- `plans/2026-11-29-msb-live-resize-design.md`
  - Description: Design for #917: adopt the SDK's live-resize operation model (`ModifyWithResizeTracking` + a bounded `WaitForResizeOperations`) so `vm.reconcileResourceConfig` reports per-resource guest convergence instead of hand-polling `Metrics`, with launcher-owned resize value types; records why the poll and the "runtime never unplugs memory" claim go away, and that root disk is not a tracked resource.
  - Read If: A live CPU/memory change is reported applied without guest confirmation, a refused or non-converged resize is silent, or the "the runtime never unplugs memory" note is trusted; or planning the auto-resize policy (#965).
- `plans/2026-11-29-msb-live-resize-plan.md`
  - Description: TDD implementation plan for #917: the launcher resize value types/projectors/register, the two `SandboxResourceControl` methods with folded timeout/wait errors and the `msbtest` double, the `reconcileResourceConfig` rewrite that retires the `Metrics` poll, and the spec/guide/changelog corrections.
  - Read If: Picking up the #917 work again inline, or checking which steps remain before the docs land.
- `plans/2026-12-03-nested-virt-usability-design.md`
  - Description: Design for making `nested-virt` usable once enabled: open the guest `/dev/kvm` to the sandbox user at boot (approach A), and make enabling nested-virt on an existing VM a recreate trigger symmetric with disabling. Records approaches B (usability probe/doctor line) and C (transition polish) as deferred/dropped.
  - Read If: Diagnosing a sandbox user that cannot open `/dev/kvm` (EACCES), a nested VM that fails to start, or an enabled `nested-virt` that did nothing until a manual `stop --force`; or changing the nested-virt recreate trigger.
- `plans/2026-12-03-nested-virt-usability-plan.md`
  - Description: TDD implementation plan for the nested-virt usability design: Task 1 the bidirectional `nestedVirtChange` (enable recreates, `nil` does not) and its table test, Task 2 the cross-platform `ensureGuestKVM` boot step (one `nested_virt.go`; a correction note records the dropped darwin no-op) and its `SetUpSandbox` gate, Task 3 the docs/specs/changelog, Task 4 the gate.
  - Read If: Executing or resuming the nested-virt usability work; touching `reconfig.nestedVirtChange`, `vm.ensureGuestKVM`/`nestedVirtPrepareCmd`, or the `SetUpSandbox` device call site.
- `plans/2026-12-03-detached-job-extraction-design.md`
  - Description: Design for #826: extract the detached-job recipe (marker identity, stale kill, readiness await) and its dockerd/agent-serve adapters out of `internal/sandbox/vm` into a leaf `internal/sandbox/detached`, with guest account constants in `internal/sandbox/guest`; records the seam decision and the no-behavior-change boundary.
  - Read If: Working on #826; moving the detached-job recipe or its adapters; touching `detachedService`/`ensureDetachedService`/`killJobs`/`awaitJobReady`/`StartDockerdIfPresent`/`EnsureDaemon`, the marker identity, or the guest account constants.
- `plans/2026-12-03-detached-job-extraction-plan.md`
  - Description: TDD implementation plan for #826: the `guest` account leaf and reference updates, the atomic move of the recipe and both adapters into `detached`, the test-double split and explicit readiness overrides for staying `vm` flow tests, the contracts/index/changelog updates, and the gate.
  - Read If: Executing or resuming the detached-job extraction; touching `internal/sandbox/detached`, `internal/sandbox/guest`, or the moved `vm` call sites and tests.
- `plans/2026-12-03-state-feature-registry-design.md`
  - Description: Design for #825: move each feature marker's accessors and policy out of `internal/sandbox/state` into its owning package (`learn`, `analyser`, `firstrun`, `resourceproposal`, `runtimemigration`, `projecttrust`, `volume`) while the wire types, schema, and locked transactions stay in `state`; the remaining sections become a documented registry in `specs/state/state-model.md`. No schema bump.
  - Read If: Working on #825 or the `state` shared-kernel accumulation; moving a feature's persisted-marker accessors; or deciding where a new persisted marker's code belongs.
- `plans/2026-12-03-state-feature-registry-plan.md`
  - Description: TDD implementation plan for the #825 design: ten owner-by-owner tasks moving the learn session/decline, first-run, pressure, migration, project-trust, and adoption-recovery accessors, the typed `volume.AdoptionClaim` pruning switch, and the registry doc/changelog gate.
  - Read If: Executing or resuming #825; any task touching a moved state accessor, `volume.AdoptionClaim`, or the `state` feature registry.
- `plans/2026-12-03-build-ca-certificates-design.md`
  - Description: Design for user-facing build-time CA trust: the `build-ca-certificates` config list and its outside-checkout rule, the zero-config discovery chain for CAs a sandbox publishes, the build-context CA file, and why the installed trust stays out of the final image.
  - Read If: Working on runner-image build-time CA trust or the configured-CA-path rule, or diagnosing a runner-image build that cannot verify HTTPS behind a TLS-intercepting proxy.
- `plans/2026-12-03-build-ca-certificates-plan.md`
  - Description: TDD implementation plan for the build-time CA work: the config key and its plumbing, bundle assembly and dedupe, the build-context CA file, the docs/recipe correction, and the mutation-survivor decision.
  - Read If: Executing or resuming the build-time CA work; touching `build-ca-certificates`, `assembleBuildCACertificates`, `buildCACertificatesAsset`, or the docker CA recipe.
- `plans/2026-12-04-794-grok-core-session.md`
  - Description: Executed plan for the grok-build `core-session` slice of #794: the decision rule for a shared-session harness, the adapter (stub model + `stub-title` summary model, `--model stub`, `write` with `file_path`, always-approve), and the host-run outcome that grok's second client owns its session like opencode2's.
  - Read If: Working on the grok-build journey coverage, its stub config, or a harness whose session-title request carries tools; or resuming #794's remaining core-session/learn rollout.
- `plans/2026-12-04-guest-login-shell-design.md`
  - Description: Design for Phase 2 of #263: run `run`/`shell`/volume-edit attaches through the `dev` account's login shell from `/etc/passwd`, remembered in `HomeState.login_shell` per runner-image digest; records the runtime-read decision, the one-shell-for-root call, and the state schema bump.
  - Read If: Working on the guest login-shell resolution or its cache, the `loginshell` package, `HomeState.login_shell`, or why the launcher no longer hardcodes `/bin/bash`.
- `plans/2026-12-04-guest-login-shell-plan.md`
  - Description: TDD implementation plan for the guest login-shell work: the state section and schema 6, the `loginshell` package, the session and volume-edit call sites, and the docs/spec/changelog.
  - Read If: Checking the task history of the guest login-shell plan. The feature is implemented (PR #1029); do not resume the plan. For the current contract read `specs/runner-image/login-shell-path.md`.

### `research/` - Findings on external tools and services

- `research/msb-base64-secret-substitution.md`
  - Description: Verifies against the microsandbox runtime source, model types, SDK, changelog and docs that the secret proxy substitutes a placeholder inside an `Authorization: Basic <base64>` header (decodes, replaces, re-encodes); verdict yes since v0.4.4-v0.4.6, so issue #999's base64 premise is wrong and the real blocker is hook-vs-dockerd ordering.
  - Read If: Answering whether base64/Basic-auth placeholders substitute, working issue #999 (docker login / registry auth from a startup hook), reviewing the "base64 wrapping defeats substitution" claim, or considering a substitution-aware Basic-auth path.
- `research/greptile-oss-program-alternatives.md`
  - Description: Verifies Greptile's open-source program terms (the reported 300→100 credits/month change), surveys AI code-review alternatives for open source projects, and gives a CodeRabbit-vs-Greptile head-to-head (approach, OSS terms, pricing, accuracy, fit).
  - Read If: Evaluating Greptile's open-source terms or credit change, comparing CodeRabbit vs Greptile, choosing an AI code reviewer for this repo, or replacing/adding a reviewer bot; for the adopted setup, see `guides/ai-code-review.md`.
