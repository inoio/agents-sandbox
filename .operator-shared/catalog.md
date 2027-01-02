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
  - Read If: Adding/reviewing a profile (`ImageSpec`, `ProvisionRules`, `ReadBackPaths`, `SessionResumer`, `driver.Specs`); a missing setting/placeholder.
- `guides/agent-link-opening.md`
  - Description: How each agent opens a host link from the VM, the OSC 8 wrinkle, and the network-free opener transport.
  - Read If: Working on host link/URL opening (#273), the in-VM `xdg-open` shim, or a VM→host action channel.
- `guides/ai-code-review.md`
  - Description: The review procedure: sources, request order, records, rounds, CodeRabbit config; the gate contract is `specs/ci/review-gate.md`.
  - Read If: Obtaining, recording, or checking a review before landing a PR; a round (`scripts/devtool.sh wait-for-review`); a behaviour flip; scheduling `scripts/devtool.sh request-coderabbit-review`.
- `guides/branch-worktree-cleanup.md`
  - Description: How `devtool cleanup-merged-branches` removes merged worktrees/branches and reports the rest.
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
  - Read If: Choosing CLI tools; `make test-msb`; reading microsandbox runtime; SSH/CI, Docker-auth, CA, `GOCACHE`, skill-shadowing, or mutation-OOM limits.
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
- `guides/manual-learn-session-verification.md`
  - Description: Driving a real learn session by hand (isolated HOME/XDG, tmux, shell-client traffic) to check learn-mode behaviour end to end without the journey suites.
  - Read If: Verifying a learn-mode dialog, proposal, or egress-lock behaviour in a real VM; reproducing a learn session outside the msb journey suites; cleaning up a manual run's VM, volume, and image.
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
  - Description: Keeping scripts bash-3.2/BSD-portable: tool survey, checker rules, judgement rules, allow markers.
  - Read If: Writing/reviewing `*.sh`; a `make shell-portability`/`shellcheck` finding; portability markers or gate changes.
- `guides/test-and-check-performance.md`
  - Description: Where test wall time goes, how the build cache keys variants, which targets compile what, and how to diagnose a slow run.
  - Read If: Speeding up `make test`/`make check`; adding a test seam; changing a target's tags or `GOCACHE`; reading per-target timing.
- `guides/vm-oom-crash-resilience.md`
  - Description: How the microVM enforces memory/disk/CPU limits, why an OOM is invisible, and the detect-and-propose path.
  - Read If: Working on OOM/crash handling or a limit raise; a metrics slot that stays unavailable; terminal corruption after an in-VM kill.

### `specs/` - System contracts for this partition

- `specs/catalog.md`
  - Description: Sub-catalog of system contracts under `specs/`, grouped by subsystem.
  - Read If: Locating the contract for a subsystem, package seam, or behaviour.

### `plans/` - TDD implementation plans

- `plans/catalog.md`
  - Description: Sub-catalog of active implementation plans under `plans/`.
  - Read If: Finding or continuing an active implementation plan.

### `research/` - Findings on external tools and services

- `research/catalog.md`
  - Description: Sub-catalog of research findings under `research/`.
  - Read If: Looking for prior investigation before researching a tool, service, or design question.
