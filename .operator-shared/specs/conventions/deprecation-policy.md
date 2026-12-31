---
description: 'Durable deprecation policy for agents-sandbox (0.x, high UX bar): how a flag/config key/env var/command is deprecated, how long it survives, how it is surfaced, and the current deprecation register with replacement and removal targets.'
read_if: 'Deprecating or removing a CLI flag, config key, env var, or command; deciding whether a change needs a shim or a clean break; or enforcing the deprecation register in tests.'
---

# Deprecation policy

Date: 2026-10-16

The project is pre-1.0 but holds a high UX bar: a rename is never a silent break.
This policy is the contract for how existing usage is retired, and the register
of every deprecation currently in force.

## Rules

- **Works, warns, hides.** A deprecated flag / config key / env var / command /
  agent profile / secret field keeps working and prints a **warning** to stderr:
  one-time for a renamed form, on every run for the deprecated
  `allow_any_host_dangerous` secret field (one warning per secret per run). A
  renamed flag, key, or env var also gives its replacement **higher
  precedence**. A deprecated form is hidden from `--help` and the advertised
  lists but still honored.
- **Two enumeration sets.** `agent.Names()` is the selectable and validation set
  and includes deprecated profiles; `agent.AdvertisedNames()` is the user-facing
  list and excludes them. A new internal enumeration uses `Names()`.
- **Replacement wins.** The new form always takes precedence; the old form
  resolves only when the new one is unset. Both set together is not an error
  unless a specific pair is ambiguous (then follow the existing per-flag rule).
  An agent profile's replacement describes the recommended successor; the old
  profile stays selectable until removal.
- **Two surfaces.** Every deprecation is listed in `CHANGELOG.md` under
  `Deprecated` (with its replacement) **and** in a docs "Deprecations" section
  (see `docs/`), so it is discoverable without reading the changelog.
- **Minimum lifetime.** A deprecation survives **at least one minor release**
  after the release that introduces it. Removal is announced (in `Changed` or
  `Removed`) in the release notes that removes it.
- **Removal condition stated up front.** Each entry in the register names the
  release it becomes eligible for removal in; nothing is removed without a
  stated condition.
- **No undeprecated removals.** A user-facing flag/key/env/command is never
  removed outright; it is deprecated first, or the change is rejected.
- **Removal fails loudly.** After removal, a CLI flag is unknown; a removed
  config key or environment variable fails with an error naming its replacement;
  a removed Dockerfile base reference is rejected where the launcher parses it,
  while a removed marker spelling warns as a near miss. A removed form is never
  silently ignored. Exception: the `stop` and `kill` commands stay usable
  (`AnnotationAllowsRemovedEnv`), so an already-running VM can always be
  stopped; every command that starts or builds a VM still fails fast. They do not
  read the removed `OPENCODE_SANDBOX_AGENT`: without an explicit `--agent <name>`
  (or canonical `AGENTS_SANDBOX_AGENT`), they refuse rather than target the
  default agent's VM. `stop`/`kill` also accept a removed profile name as a
  name-only target: after `opencode` was removed in 0.9.0, `stop`/`kill --agent
  opencode` still target an existing `opencode`-keyed VM, while every other
  profile-using command rejects `opencode` with an error naming `opencode2`.
  The opencode2 runner image provides an `opencode` command alias inside the
  sandbox; it does not alias the launcher agent name or any artifact/state key.

## Clean break vs shim

- **Shim** (deprecate + alias) is the default for renames of a flag, config key,
  env var, or command.
- **Clean break** is acceptable for a **default-behaviour change** where no
  alias is meaningful. Such a change is not a "removal" under this policy, but it
  must be called out as breaking in the CHANGELOG and release notes.
  - **0.6.0 accepted break:** `prune` (and `image`/`volume`/`sandbox prune`) now
    confirm by default; non-interactive without `--yes` fails fast. Documented,
    not shimmed (`--yes` is the escape).
- Removing a flag that shipped in a prior release **is** a removal and follows
  the minimum-lifetime rule. If a removal slipped out without a deprecation
  cycle, **restore it as a hidden deprecated alias/no-op for one cycle** rather
  than shipping the removal.

## Register (current)

| Deprecated form | Replacement | Eligible removal |
|---|---|---|
| `allow_any_host_dangerous` secret field | list `host`/`hosts` explicitly, then remove the field (`config harden` rewrites a per-slug or project secret that declares hosts; a generic-user-scope, hostless, or empty-valued secret is reported, as is a per-slug secret whose custom `placeholder` an agent config already references — update that reference and remove the field by hand) | 0.10.0 |
| `secrets.common.allow-placeholder-for` config key | none — every secret forwards its placeholder unchanged wherever the proxy does not substitute, so the key is a no-op | 0.10.0 |
| `auto-stop-on-active-sessions` config key | none — every agent stops via `auto-stop-timeout` after the last client detaches; the key is a no-op | 0.10.0 |
| `auto-stop-max-session-retries` config key | none — session quiescence was removed with the `opencode` profile, so the key is a no-op | 0.10.0 |

Eligibility is a floor, not a promise; a removal only lands in a minor release,
never a patch.

### Compatibility mechanisms

These are internal compatibility paths rather than user-facing forms, but they
follow the same removal floor:

| Deprecated mechanism | Replacement | Eligible removal |
|---|---|---|
| Pre-helper retained-image HTTP/SSE fallback (legacy `curl`) | a rebuilt runner image with the bundled `agents-sandbox-guest` helper and its `disk` verb | 0.10.0 |
| Outside-worktree own-checkout identity (worktree-root-hashed checkout slug and bind root, kept for non-launch commands) | launches from outside worktrees are refused; use worktrees inside the checkout or the bare-checkout layout. Removal drops the own-checkout slug/bind-root specialization and non-launch support for prior state; launch-refusal detection remains. | 0.10.0 |

## Enforcement

- The `Deprecated` changelog entries and the register above are kept in sync in
  the same PR that introduces or removes a deprecation.
- Every deprecation has a regression test asserting it still resolves with lower
  precedence and emits one warning. A deprecation whose replacement is not an
  in-band alias (the `allow_any_host_dangerous` secret field and the retired
  `secrets.common.allow-placeholder-for` key) instead pins that the form still
  resolves and warns. A removal is tested too: removed environment
  variables and config keys fail with the migration error, and a removed Dockerfile
  base is rejected. The remaining flag/env/config/profile
  deprecation coverage lives with the owning unit: the removed `opencode` (v1)
  profile is asserted by `internal/agent/agent_test.go`, its rejection by
  `internal/runoptions/runoptions_test.go` and the CLI tests, and the name-only
  stop/kill target by `internal/sandbox/vm/vm_control_test.go` and
  `cmd/agents-sandbox/cli_stop_kill_test.go`. The two deprecated auto-stop keys
  are pinned by `internal/runoptions/runoptions_test.go` (accepted with a warning
  naming their 0.10.0 eligibility) and by the validation tests in
  `internal/viperconfig/validate_test.go`. The `allow_any_host_dangerous` secret
  field is covered by `internal/sandbox/envsecret/secrets_test.go`, which asserts
  the secret stays provisioned and pins the warning's text. The retired
  `secrets.common.allow-placeholder-for` key is covered in the same package:
  `TestBuildSecretsFromSpecsWarnsForDeprecatedAllowPlaceholderFor` pins one warning per run and that the built
  entries ignore the list, and `TestLoadEnvAndSecretsForwardsEveryPlaceholder` pins the passthrough through the
  loader. `TestBuildAllowPlaceholderForFromConfig` in `internal/runoptions/runoptions_test.go` pins that the list
  still reaches `RunOptions`, and `internal/viperconfig`'s `TestConfigAllowPlaceholderForFromFile` and
  `TestConfigAllowPlaceholderForEnvIsIgnored` pin that it resolves from a config file and that its environment
  variable is ignored. The outside-worktree compatibility identity is pinned by
  `TestResolveIdentityOutsideWorktreeKeepsDeprecatedOwnIdentity` (`internal/git/identity_test.go`),
  `TestCheckoutSlugOutsideWorktreeOwnsItsIdentity` (`internal/git/identity_integration_test.go`), and
  `TestConfigCommandsWorkOutsideWorktree` (`cmd/agents-sandbox/cli_config_integration_test.go`). A deprecation
  without a test is incomplete.
- The docs `deprecations.md` page mirrors the rules above (works/warns/hides,
  replacement precedence, minimum lifetime, clean-break-vs-shim, no undeprecated
  removals) alongside the register, updated from the register by hand (small,
  curated) and checked by `make check`'s docs linkcheck.

## Non-goals

- No compatibility mechanism beyond aliases (no feature flags, no runtime
  version gates) for ordinary renames.
- No silent acceptance of the deprecated form once it is removed.
