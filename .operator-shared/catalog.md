# Shared Partition Catalog

## Tree

- `operator.md`
  - Description: Shared agent instructions not covered by `AGENTS.md`: approval norm, subagent models, brain workflow, skills policy, shared/private policy.
  - Read If: Auto-injected.
- `catalog.md`
  - Description: This catalog.
  - Read If: Auto-injected.
- `README.md`
  - Description: Operator Memory overview.
  - Read If: Onboarding to Operator / setting up the plugin.

### `adr/` - Architecture decision records

- `adr/0001-yaml-handling.md`
  - Description: The YAML write path (`oneyaml.dev/go`, `yaml/v4`) and the 16 MiB cap on untrusted config/secret/snippet reads (`internal/configread`).
  - Read If: Changing `viperconfig.WriteSetting`, the YAML edit path, or the `configread` bound; `go.mod`'s YAML dependency; a `FuzzParseState` stability failure.
- `adr/0002-rootless-docker-engine.md`
  - Description: Rootless in-VM Docker as `dev` instead of the root-equivalent `docker` group, and the prerequisites it pins.
  - Read If: Changing how the in-VM engine is installed, started, or reached (`dockerAdoptionBlock`, `detached/dockerd.go`); weighing podman or an authz proxy.
- `adr/0003-warm-start-snapshots.md`
  - Description: Why project VMs cold-boot instead of warm-starting from snapshots/fork (#915), the measured cold path, and what would reopen it.
  - Read If: Considering snapshot warm start, pause/resume, or a kept-VM hot path; explaining why VMs are not snapshotted.
- `adr/0004-local-secret-store.md`
  - Description: The file-backed host secret store as default instead of the OS keyring, so literal secrets work headless and in CI.
  - Read If: Changing the secret-store backend, `runtime.ApplyHome`, or `MSB_SECRET_STORE`; a create failing with a D-Bus/Keychain error after 0.8.5.
- `adr/TEMPLATE.md`
  - Description: Template for an ADR (Context / Options / Decision / Consequences).
  - Read If: Writing a new ADR.

### `guides/` - How-to and reference notes for this partition

- `guides/adding-an-agent-profile.md`
  - Description: Checklist for a new built-in agent profile: image/tool tree, provisioning, read-back, update/TLS switches, and the drop-experimental bar.
  - Read If: Adding or reviewing a profile (`ImageSpec`, `ProvisionRules`, `ReadBackPaths`, `SessionResumer`, `driver.Specs`); a missing setting or unsubstituted placeholder.
- `guides/agent-link-opening.md`
  - Description: How each agent opens a host link from the VM, the OSC 8 wrinkle, and the network-free opener transport.
  - Read If: Working on host link/URL opening (#273), the in-VM `xdg-open` shim, or a VM→host action channel.
- `guides/ai-code-review.md`
  - Description: The review procedure: sources, request order and budget, recording steps, reviewer rounds, behaviour flips, CodeRabbit limits and config; the gate contract lives in `specs/ci/review-gate.md`.
  - Read If: Obtaining, recording, or checking a review before landing a PR; a round (`scripts/devtool.sh wait-for-review`); a behaviour flip; scheduling `scripts/devtool.sh request-coderabbit-review`.
- `guides/branch-worktree-cleanup.md`
  - Description: How `cleanup-merged-branches.sh` removes merged worktrees/branches and reports the rest.
  - Read If: Running local worktree cleanup; a branch the sweep kept or removed.
- `guides/buildkit-engine-compatibility.md`
  - Description: Which Docker-API engines survive each BuildKit mechanism when building the runner image, and the render's BuildKit-only syntax.
  - Read If: Adding engine support or a builder fallback; a runner-image build failing on a non-Docker engine.
- `guides/config-transfer-policy-review.md`
  - Description: Adversarial review checklist for automatic config transfer: credential identity, authorization, dependencies, parse ambiguity, lifecycle.
  - Read If: Changing the seed or managed-config sanitizer or key-path policies; diagnosing credential-name collisions or orphan placeholders.
- `guides/dead-code-detection-go.md`
  - Description: Running x/tools `deadcode` to find production code only tests keep alive, and why staticcheck U1000 cannot.
  - Read If: Auditing dead/unreferenced production code or an unwired seam; for the gate read `specs/ci/quality-gates.md`.
- `guides/dev-environment.md`
  - Description: Dev-VM CLI tools, `GOCACHE`, runtime-source checkout, Operator preamble pinning, skill shadowing, msb suite path, CA trust, environment limits.
  - Read If: Choosing CLI tools; running `make test-msb`; reading the microsandbox Rust runtime; or diagnosing SSH/CI, Docker-auth, CA, `GOCACHE`, skill-shadowing, or mutation-OOM limits.
- `guides/github-workflow.md`
  - Description: GitHub work: issues, triage labels, commit curation, merge-queue landing, stacks, bot PRs, changelog fragments.
  - Read If: Creating/reading/labeling issues; opening or merging a PR; a bot PR with no checks; naming a changelog fragment.
- `guides/go-version-support.md`
  - Description: The module's minimum Go version, why it cannot be lower, and the evidence.
  - Read If: Changing the `go` directive, `.go-version`, or a Go pin; a dependency/toolchain "requires a newer Go" error.
- `guides/harness-config-schema-evidence.md`
  - Description: Dated inventory of each harness's official config schema and the seed/read-back coverage; schema validity vs transfer authorization.
  - Read If: Adding a strict transfer policy; assessing an upstream schema; deciding which harnesses need follow-ups.
- `guides/learn-mode-verification.md`
  - Description: Procedure for verifying learn-mode home read-back in a real sandbox: produce a session, dump/sanitize the home, probe `readback.Read`, leak-check.
  - Read If: Repeating an S1-style read-back check; verifying a populated credential store; recovering the home-dump procedure.
- `guides/msb-sdk-integration.md`
  - Description: Assessment of the microsandbox SDK integration: migration, unused capabilities, seam simplification, declined surfaces.
  - Read If: Changing `internal/sandbox/msb`; planning warm start, pause/resume, resize, drain, or metrics; looking for seam simplification.
- `guides/mutation-testing.md`
  - Description: Gomutants survivor-triage field guide: recurring mutant types and their kills, equivalent-mutant traps, and the record-with-a-reason fallback.
  - Read If: Triaging LIVED mutants or choosing a `SINCE` scope for a branch/PR sweep; the tool, contract, and `make mutation` target live in `specs/ci/mutation-testing.md`.
- `guides/operator-brain-maintenance.md`
  - Description: Conventions for keeping the brain small and findable, and the structural/budget rules `make brain-check` enforces.
  - Read If: Adding or editing a catalog entry, spec, plan, or guide; curating the brain; a red `make brain-check`.
- `guides/podman-engine-testing.md`
  - Description: How the alternative-engine claim is verified: the `integration-podman` job, rootless podman's image refusal, and why it is CI-only.
  - Read If: Verifying podman or another Docker-API engine; a build failing on an unqualified image.
- `guides/secret-placeholder-passthrough.md`
  - Description: How a secret placeholder reaches the model transport, why every secret forwards it unchanged, and the retired `allow-placeholder-for` key.
  - Read If: Changing `BuildSecretsFromSpecs`, `AllowPlaceholderFor`, or placeholder passthrough; a request reaching an upstream with `$MSB_...`; the retired `allow-placeholder-for` key.
- `guides/shell-portability.md`
  - Description: Why the bash scripts must stay bash-3.2/BSD-portable on macOS: the tool survey, the `ci/check-shell-portability.sh` rule list, the judgement rules, and allow markers.
  - Read If: Writing/reviewing `*.sh`; diagnosing `make shell-portability` or `make shellcheck`; macOS bash 3.2/BSD limits, portability markers, or a portability-gate change.
- `guides/test-and-check-performance.md`
  - Description: Where test wall time goes, how the build cache keys variants, which targets compile what, and how to diagnose a slow run.
  - Read If: Speeding up `make test`/`make check`; adding a test seam; changing a target's tags or `GOCACHE`; reading per-target timing.
- `guides/vm-oom-crash-resilience.md`
  - Description: How the microVM enforces memory/disk/CPU limits, why an OOM is invisible, and the detect-and-propose path.
  - Read If: Working on OOM/crash handling or a limit raise; a metrics slot that stays unavailable; terminal corruption after an in-VM kill.

### `specs/` - System contracts for this partition

#### `specs/agents/` - Agent profiles and their daemons

- `specs/agents/`
  - Description: Agent-profile contracts: `hermes-agent.md`, `notify.md`, `opencode2.md`.
  - Read If: Changing a profile (hermes install, opencode2 config fork/`ConfigDirAliaser`/`OPENCODE_SERVER_PASSWORD`/`DaemonHealthRequest`); the notify decode seam or `notify-send` forwarding; an opencode2 session or dead daemon.

#### `specs/architecture/` - Cross-cutting package seams and run orchestration

- `specs/architecture/`
  - Description: Package seams: client injection, dry-run, msb seam, package boundaries, termio roles, presentation boundaries, VM/session runs.
  - Read If: `docker.Get()`/`configpaths.Get()` sites; `--dry-run`; msb roles/drift or `ExecRequest.StdinBytes`; Printer/inspect DTOs, formatting, `StyleStatus` across `internal/view`/`cliout`; `termio.UI`/`Prompter` roles; SDK upgrades.

#### `specs/ci/` - CI pipeline and quality gates

- `specs/ci/`
  - Description: CI contracts: pipeline, auxiliary/hosted-msb workflows, changelog fragments, quality gates, mutation testing, review gate.
  - Read If: Workflows/triggers/required checks, `changes` gate, msb jobs, CodeQL/fuzz/backport/scheduled issues, changelog shape, lint/dead-code/shellcheck, `make mutation`, PR review/churn protocol.

#### `specs/cli/` - CLI contracts

- `specs/cli/`
  - Description: CLI surface contracts (shell completion).
  - Read If: `completion`, `__complete`, `ValidArgsFunction`, `RegisterFlagCompletionFunc` in `cmd/agents-sandbox`.

#### `specs/configuration/` - Config scopes, keys, decoding, validation, project root and trust

- `specs/configuration/`
  - Description: Config contracts: file decoding, keys, scopes, value validation, dialog answers, drop-in provisioning, main-config ownership, project root and trust.
  - Read If: Reading/classifying/decoding config; a key's env var/flag; scope order or `ConfigPaths`; size validation; a recurring dialog; a lost in-VM setting; a refused `.agents-sandbox` change.

#### `specs/conventions/` - Repo-wide conventions

- `specs/conventions/`
  - Description: `deprecation-policy.md` — how a flag/config key/env var/command is deprecated, and the register.
  - Read If: Deprecating or removing a user-facing form; deciding on a shim vs a break; the deprecation register.

#### `specs/dev-image/` - This repo's dev-VM image composition

- `specs/dev-image/`
  - Description: `composition.md` — the dev-VM multistage Dockerfile and per-stage version pins.
  - Read If: Editing `.agents-sandbox/Dockerfile` or the dev toolchain; bumping a pinned tool; a dev-image rebuild re-running too much.

#### `specs/identity/` - Project, artifact, and sandbox identity and naming

- `specs/identity/`
  - Description: Identity contracts: `artifact-naming.md`, `checkout-identity.md`, `sandbox-identity.md`.
  - Read If: Changing naming/reference constructors or discovery; repo-vs-checkout slugs; pre-split identities or recovery marker/claims; sandbox create/remove/attach, `ErrSandboxReplaced`, shared VM.

#### `specs/network-and-secrets/` - Network profiles and secret scoping

- `specs/network-and-secrets/`
  - Description: Network and secret scoping: `network-profiles.md`, `secret-header-scoping.md`, `interception-and-proxy.md`.
  - Read If: Changing `network.Policy`/profiles/`--network`; per-secret header substitution or `BuildSecretsFromSpecs`; TLS interception/proxy bypass or strict mode.

#### `specs/onboarding/` - First-run guidance and learn mode

- `specs/onboarding/`
  - Description: First run and learn mode: `onboarding.md`, `learn-mode.md`, and the learn-mode subspecs (observation, read-back, findings/apply, after-run, config harden, transfer).
  - Read If: Working on `firstrun`, first-run menu, host-config seeding, doctor/Get started docs; after-run analyser, `--learn`/`config learn`, observation/read-back, learned policies, or a crashed session.

#### `specs/release/` - Release branching, assets, self-upgrade, darwin cross-build

- `specs/release/`
  - Description: Release contracts: `release-branching.md`, `darwin-cross-compile.md`, `release-asset-integrity.md`, `self-upgrade-channels.md`.
  - Read If: Where a tag/fix lands; cutting a patch release; the darwin cross-build or zig stubs; self-update download/verify/replace; `upgrade.channel`, canary, `--channel`.

#### `specs/resources/` - Resource-limit detection and proposal

- `specs/resources/`
  - Description: Resource contracts: `resource-limit-proposal.md` (OOM/disk detection and raise) and `memory-autogrow.md` (mid-session supervisor).
  - Read If: The limit-hit detector or raise proposal; `pressure`/`resourceproposal`; `msb.Sandbox.Metrics`/`Logs`; persisting `memory`/sizes; the auto-grow ceiling, keys, or a VM that grew on its own.

#### `specs/runner-image/` - Runner image build, composition, PATH, CA trust

- `specs/runner-image/`
  - Description: Runner image build, composition, docker engine, CA trust helper, login-shell PATH.
  - Read If: Builder choice/fallback, image caching/`--rebuild`, post-msb cache refresh, Dockerfile stages, `agents-sandbox-guest` verbs/exits/`guesthelper`, in-VM engine, final-stage library checks, CA trust/interception, PATH/login-shell.

#### `specs/state/` - Persisted state model and upgrade/provenance state

- `specs/state/`
  - Description: State contracts: `state-model.md`, `upgrade-state.md`, `upgrade-window.md`.
  - Read If: Launcher state shape or locking; `internal/atomicwrite`; upgrade prompt or `--agent-version`; whether a state migration can be deleted.

#### `specs/testing/` - Test coverage, isolation, and harness smoke tests

- `specs/testing/`
  - Description: Test contracts: coverage, isolation, hermetic envelope, shell harnesses, release surface, run lock, `msb/` smoke tests and journeys.
  - Read If: What to test or codecov failure; test isolation/hermetic runs; msb failing on reused `AGENTS_SANDBOX_MSB_TEST_HOME` after SDK bump; `make test-msb`, broken journey, reused smoke root volume sweep or `AGENTS_SANDBOX_MSB_DISK_BUDGET`.

#### `specs/vm/` - VM lifecycle and per-VM behaviours

- `specs/vm/`
  - Description: Per-VM contracts: lifecycle, detached jobs, host environment, idle timeout, live-mount read-back, reconfig, reaper, startup hooks, startup keepalive, workspace bind.
  - Read If: Any run/shell/session lifecycle change; dockerd/agent startup or idle timeout; ensure-vm/setup/handoff or `Touch`; host env defaults; reconfig; reaper; startup hooks; `/workspace` bind permissions.

#### `specs/volumes/` - Home volume recovery/decoupling and volume commands

- `specs/volumes/`
  - Description: Volumes: `home-volume-recovery.md`, `runtime-home-decoupling.md`, `legacy-runtime-migration.md`, `runtime-management-commands.md`.
  - Read If: Home-volume resolution or a duplicate/orphan; a prefill failing with `database is locked`/517 (`SQLITE_BUSY_SNAPSHOT`) or retrying a runtime error; the private `MSB_HOME` or legacy migration prompt; `volume remove`; volume/image/sandbox inspection or compaction.

#### `specs/worktrees/` - The `/workspace` bind rule

- `specs/worktrees/`
  - Description: `worktree-layout.md` — the `/workspace` bind rule and guest-CWD derivation.
  - Read If: Changing bind-source resolution or guest CWD; the worktree mount rule or outside-worktree git-dir mount; a session hiding its worktree.

### `plans/` - TDD implementation plans

- `plans/2026-11-28-0.8-release-and-learn-gate-design.md`
  - Description: Design for 0.8.0 and optional 0.9.0-beta.1: release shapes, one-way doors, downgrade constraints.
  - Read If: 0.8/0.9 release sequencing, `experimental.learn-mode` gate, or #849 read-back rewrite.
- `plans/2026-11-28-0.8-release-and-learn-gate-plan.md`
  - Description: TDD plan for 0.8.0 Part A (release mechanics + learn gate) and 0.9.0-beta Part B (read-back rewrite).
  - Read If: Executing the 0.8/0.9-beta plan or learn gate; #849 read-back rewrite and coverage.
- `plans/2026-12-25-strict-default-readiness.md`
  - Description: Hub for making learn mode and the strict config transfer the default: criterion, save and import strands, issue order.
  - Read If: Working on #1227, #1459, #1461 or the host import; defaulting `learn-mode`/`strict-config-transfer`; switching `provision-host-config` off; choosing the next learn PR.
- `plans/2026-12-26-per-setting-selection.md`
  - Description: Design for choosing per setting what the strict import takes over: dialog, classification, network rules, remaining steps.
  - Read If: Working on #1458; classifying a `policyRow`; the import summary; a Dockerfile offer for an imported program; blocked hosts as `egress-deny`.
- `plans/2026-12-28-save-selection.md`
  - Description: Common save model for opencode2, claude-code and codex with its decisions and PR cut (#1459).
  - Read If: Working on #1459; `transfer.WriteBack`, `CompareMode`, `strictManagedConfigFindings` or the exit prompt's config save; a codex `WriteBackPolicy`.
- `plans/2026-12-29-pi-strict-transfer.md`
  - Description: Plan for pi strict transfer: files, settings, credentials, write-back, PR steps.
  - Read If: #1461; pi `settings.json`/`models.json`/`mcp.json` transfer, seed/save; #1356.
- `plans/2026-12-29-coderabbit-review-start-allowance.md`
  - Description: CodeRabbit check-run allowance.
  - Read If: `coderabbit-allowance` timestamps, check-run reads.
- `plans/2026-12-29-1605-shell-completion.md`
  - Description: TDD plan for #1605 completion.
  - Read If: #1605 completion.
- `plans/2026-12-28-learn-journeys.md`
  - Description: The learn-mode flows that still lack an msb journey, their order, and the product step each lands with.
  - Read If: Adding a learn-mode/transfer journey; changing a learn-mode flow.
- `plans/2026-12-28-group-shared-project-config.md`, `plans/2026-12-28-group-shared-project-config-plan.md`
  - Description: Slice 2 (#1556): group launcher/agent/home/hooks readers+labels.
  - Read If: Group `config.yaml`, agent/home scopes, `ConfigSource` labels, `config paths` group rows.
- `plans/2026-12-28-group-config-audit-safety.md`, `plans/2026-12-28-group-config-audit-safety-plan.md`
  - Description: Slice 3 (#1555): flip ConfigScopes; group harden/learn/seed.
  - Read If: Group harden read-only, learn/seed/binding conflicts, `ConfigScopesWithGroups` removal.

### `research/` - Findings on external tools and services

- `research/carapace-vs-cobra-completion.md`
  - Description: Carapace vs Cobra completion for #1605: capabilities, costs, integration.
  - Read If: Evaluating carapace for shell completion or #1605.
- `research/coderabbit-oss-plan-limits.md`
  - Description: What CodeRabbit publishes about OSS star thresholds and the evidence that no star-to-limit mapping exists.
  - Read If: Asking about CodeRabbit review allowance; changing CodeRabbit settings or plan assumptions.
- `research/github-merge-drivers.md`
  - Description: Verdict, with sources: GitHub ignores `.gitattributes` merge drivers server-side, so `CHANGELOG.md merge=union` does not resolve conflicts.
  - Read If: Considering `merge=union` or a custom merge driver; explaining a server-side conflict the CLI merges cleanly.
- `research/greptile-oss-program-alternatives.md`
  - Description: Greptile's OSS terms (the 300→100 credit report), alternatives, and a CodeRabbit-vs-Greptile comparison.
  - Read If: Evaluating Greptile terms or replacing a reviewer; choosing an AI reviewer; for the adopted setup read `guides/ai-code-review.md`.
- `research/learn-mode-design-review.md`
  - Description: Design review of learn mode and strict config-transfer boundary after #1173/#1174: value, size, complexity, simpler delivery.
  - Read If: Learn-mode increment or 0.9.0-beta; #1173 vs #1174; first-run seed; `readback`, `analyser`, `learn`, `channel`, `configmerge`, `modelsdev`, `keypattern`, `learnpatterns`; why it is large or gated.
- `research/learn-paths-commonalities.md`
  - Description: Code-verified host import and learn/save boundaries, decisions, and refactor order.
  - Read If: Changing `seedRun`, `secretbinding.Decide`, `transfer.WriteBack`, `learnapply.Apply`, or save step 8.
- `research/microsandbox-dns-host-change.md`
  - Description: Root cause of #1102 (a running sandbox loses DNS after a host network change) and the 0.8.5 upstream fix.
  - Read If: Triaging #1102 or a DNS-loss report; deciding whether the launcher can fix pinning; revisiting the runtime pin.
- `research/msb-0.8.5-release-review.md`
  - Description: Review of microsandbox v0.8.5 against the v0.8.4 pin: delta, SDK changes, drift/secret-store changes, verdict.
  - Read If: Deciding whether to bump past v0.8.4; planning the 0.8.5 adapter bump; the host-DNS/local-archive fixes.
- `research/msb-base64-secret-substitution.md`
  - Description: Verified: the secret proxy substitutes a placeholder inside a Basic-auth base64 header; #999's premise is wrong, the blocker is hook ordering.
  - Read If: Whether base64/Basic placeholders substitute; docker login from a startup hook; the "base64 defeats substitution" claim.
- `research/python-venv-host-permissions.md`
  - Description: Host `uv run` Permission denied on a guest-created `/workspace/.venv/bin/python3`: Linux strict file-backed symlinks, why `host-permissions=mirror` cannot fix them, and host/uv/launcher mitigations.
  - Read If: A host `uv`/Python venv `Permission denied (os error 13)` under `/workspace`; whether recreating the VM with `host_permissions=mirror`, host `chmod`, or `uv --link-mode`/`--relocatable` fixes it; changing `/workspace` mirror defaults or `PlanReconfig` migration.
- `research/release-binary-hardening.md`
  - Description: Sourced survey of Go release-binary hardening: trimpath/buildvcs/ldflags, why Go ignores SOURCE_DATE_EPOCH, CGO/reproducibility, the glibc floor.
  - Read If: Changing release build flags or workflow jobs; adding attestation/SBOM/signing; deciding the Zig glibc target or whether a property is achievable.
