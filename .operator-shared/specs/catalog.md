---
description: 'Sub-catalog of system contracts under specs/, grouped by subsystem with read triggers.'
read_if: 'Locating the contract for a subsystem, package seam, or behaviour; changing a subsystem''s specs.'
---

# Spec contracts

#### `specs/agents/` - Agent profiles and their daemons

- `specs/agents/`
  - Description: Agent-profile contracts: `claude-code.md`, `hermes-agent.md`, `notify.md`, `opencode2.md`.
  - Read If: Changing a profile (claude-code's image env, `hermes` install, opencode2 config fork/`ConfigDirAliaser`/`OPENCODE_SERVER_PASSWORD`/`DaemonHealthRequest`); the notify decode seam or `notify-send` forwarding; an opencode2 session or dead daemon.

#### `specs/architecture/` - Cross-cutting package seams and run orchestration

- `specs/architecture/`
  - Description: Package seams: client injection, dry-run, msb seam, package boundaries, termio roles, presentation boundaries, VM/session runs.
  - Read If: `docker.Get()`/`configpaths.Get()` sites; `--dry-run`; msb roles/drift or `ExecRequest.StdinBytes`; inspect DTOs/formatting/`StyleStatus`; `termio.UI`/`Prompter` roles; SDK upgrades.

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
  - Description: Config contracts: file decoding, keys, scopes, value validation, dialog answers, drop-in provisioning, agent state defaults, main-config ownership, project root and trust.
  - Read If: Reading/classifying/decoding config; a key's env var/flag; scope order or `ConfigPaths`; size validation; a recurring dialog; agent state defaults (`StateDefaulter`, claude-code's trust and env-key pre-approval); a lost in-VM setting; a refused `.agents-sandbox` change.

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
  - Read If: Changing naming/reference constructors or discovery; repo-vs-checkout slugs; recovery marker/claims; sandbox create/remove/attach, `ErrSandboxReplaced`, shared VM.

#### `specs/network-and-secrets/` - Network profiles and secret scoping

- `specs/network-and-secrets/`
  - Description: Network and secret contracts: `network-profiles.md`, `secret-header-scoping.md`, `interception-and-proxy.md`, `secret-file-writes.md`.
  - Read If: Changing `network.Policy`/profiles/`--network`; per-secret header substitution or `BuildSecretsFromSpecs`; TLS interception/proxy bypass or strict mode; conditional `env.secret.yaml` writes and `ErrSecretFileChanged`.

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
  - Read If: What to test or codecov failure; isolation/hermetic runs; msb failing on reused `AGENTS_SANDBOX_MSB_TEST_HOME` after SDK bump; `make test-msb`, broken journey, smoke root sweep or `AGENTS_SANDBOX_MSB_DISK_BUDGET`.

#### `specs/vm/` - VM lifecycle and per-VM behaviours

- `specs/vm/`
  - Description: Per-VM contracts: lifecycle, detached jobs, host environment, idle timeout, live-mount read-back, reconfig, reaper, startup hooks, startup keepalive, workspace bind.
  - Read If: Any run/shell/session lifecycle change; dockerd/agent startup or idle timeout; ensure-vm/setup/handoff or `Touch`; host env defaults; reconfig; reaper; startup hooks; `/workspace` bind permissions.

#### `specs/volumes/` - Home volume recovery/decoupling and volume commands

- `specs/volumes/`
  - Description: Volumes: `home-volume-recovery.md`, `image-home-merge.md`, `runtime-home-decoupling.md`, `legacy-runtime-migration.md`, `runtime-management-commands.md`.
  - Read If: Home-volume resolution, duplicate/orphan, or keep-path image home merge; prefill failing with `database is locked`/517 (`SQLITE_BUSY_SNAPSHOT`); private `MSB_HOME` or legacy prompt; `volume remove`; volume/image/sandbox inspection.

#### `specs/worktrees/` - The `/workspace` bind rule

- `specs/worktrees/`
  - Description: `worktree-layout.md` (bind rule, guest CWD) and `sensitive-bind-guard.md` (sensitive host-path confirmation).
  - Read If: Changing bind-source resolution or guest CWD; the worktree mount rule or outside-worktree refusal; a session hiding its worktree; `workspace.on-sensitive-bind`, `workspaceguard`, or a start that unexpectedly prompts/refuses.
