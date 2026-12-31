---
title: Deprecations
description: "Deprecation policy and the register of every deprecated flag, config key, environment variable, and Dockerfile spelling, with its replacement and removal target."
layout: default
parent: Reference
nav_order: 30
---
# Deprecations

agents-sandbox is pre-1.0 but holds a high UX bar: a renamed flag, config key, environment variable, command, or agent
profile keeps working with a one-time warning before it is removed.

**How a deprecation behaves:**

- A renamed flag, config key, or environment variable still works with **lower precedence** than its replacement and
  prints a **one-time warning** to stderr. A deprecated agent profile stays selectable and warns on every use, and a
  deprecated secret field warns on every run.
- The **replacement always wins**: a deprecated form resolves only when its replacement is unset. Setting both is not an
  error.
- Deprecated forms are **hidden from `--help`** but still honored.
- A deprecated form survives **at least one minor release** after the release that introduces it, and its removal is
  announced in the release notes. A removal only lands in a minor release, never a patch.
- Once removed, a form **fails rather than being ignored**: a removed CLI flag is an unknown flag, while a removed
  config key or environment variable fails with an error naming its replacement. A removed Dockerfile base reference is
  rejected where the launcher parses it; a removed marker spelling warns as a near miss. The `stop` and `kill` commands
  are exempt, so an already-running VM can always be stopped or killed. They do not read the removed
  `OPENCODE_SANDBOX_AGENT`; pass `--agent <name>` (for example `agents-sandbox stop --agent pi`) to target the VM it
  selected. The same exemption keeps `stop`/`kill --agent opencode` able to target an existing `opencode`-keyed VM after
  the `opencode` profile's removal; profile-using commands reject `opencode` with an error naming `opencode2`, and the
  opencode2 image provides an `opencode` command alias inside the sandbox.

This list is the current register. It is also recorded in the `Deprecated` section of the
[changelog](https://github.com/inoio/agents-sandbox/blob/main/CHANGELOG.md).

| Deprecated form | Replacement | Eligible removal |
|---|---|---|
| `allow_any_host_dangerous` secret field | list `host`/`hosts` explicitly, then remove the field (`config harden` rewrites a per-slug or project secret that declares hosts; a generic-user-scope, hostless, or empty-valued secret is reported, as is a per-slug secret whose custom `placeholder` an agent config already references — update that reference and remove the field by hand) | 0.10.0 |
| `secrets.common.allow-placeholder-for` config key | none — every secret forwards its placeholder unchanged wherever the proxy does not substitute, so the key is a no-op | 0.10.0 |
| `auto-stop-on-active-sessions` config key | none — every agent stops via `auto-stop-timeout` after the last client detaches; the key is a no-op | 0.10.0 |
| `auto-stop-max-session-retries` config key | none — session quiescence was removed with the `opencode` profile, so the key is a no-op | 0.10.0 |

The removal column is an **eligibility floor, not a promise**: a removed form only disappears in a minor release, never a
patch.

A deprecated internal compatibility mechanism — the pre-helper retained-image HTTP/SSE fallback (legacy `curl`) — is
also eligible for removal in 0.10.0; its replacement is a rebuilt runner image using the bundled `agents-sandbox-guest`
helper and its `disk` verb. Filesystem setup has no retained-image fallback and already requires a rebuilt image.

The outside-worktree checkout identity retained for non-launch commands (`config`, `stop`, `kill`, `prune`) is also
deprecated and eligible for removal in 0.10.0. Launching from an outside worktree is already refused; the identity
survives only so prior state created before that refusal stays addressable without touching the enclosing checkout's.
Its replacement is to keep worktrees inside the checkout or use the
[Bare Checkout with Worktrees Inside]({% link recipes/bare-worktrees.md %}) layout; after removal those commands treat
an outside worktree without a separate checkout identity while launches remain refused.

## Retiring a form

A **rename** is shimmed: the old flag, config key, environment variable, or subcommand stays as an alias of the new one
for at least one minor release. A rename is never a silent break.

A **clean break** is only acceptable for a change of *default behaviour*, where no alias can carry the old meaning. Such
a change is documented as breaking in the changelog and release notes rather than shimmed — for example, the prune
commands began confirming by default in 0.6.0, with `--yes` as the escape.

A user-facing flag, config key, environment variable, command, or agent profile is **never removed outright**: it is
deprecated first. A change that drops one without a deprecation cycle is not accepted. A deprecated agent profile keeps
working and warns until its removal release; after removal its name fails with an error naming the replacement, while
`stop`/`kill` keep targeting an existing VM by its legacy name. [Agents]({% link configuration/agent.md %}) names the
recommended profile; the opencode2 image also provides the `opencode` in-sandbox command alias.

## Project Dockerfiles

The Docker engine is enabled by a final-stage `# agents-sandbox:docker` marker or a `FROM
agents-sandbox/runner-base-docker` base, which turns it on with no launcher config, for a custom base and a managed base
alike. Explicit `docker` config, `--docker`, or `AGENTS_SANDBOX_DOCKER` overrides that declaration in both directions,
including turning the engine off when the Dockerfile asks for it. See
[Runner Image]({% link runner-image.md %}#docker-in-docker) for the precedence and the marker's final-stage scope.

The removed `dind` spellings no longer configure the engine. A config file that still sets `dind`, or an environment
that still sets `AGENTS_SANDBOX_DIND`, fails with an error naming the `docker` / `AGENTS_SANDBOX_DOCKER` replacement. A
removed `agents-sandbox/runner-base-dind` final base is rejected by the renderer with an error naming
`agents-sandbox/runner-base-docker` (or `agents-sandbox/runner-base`). A stale `# agents-sandbox:dind` marker produces a
near-miss warning naming the `# agents-sandbox:docker` spelling:

```dockerfile
FROM agents-sandbox/runner-base-docker
# agents-sandbox:docker
```

See [Runner Image]({% link runner-image.md %}) for the base references and the marker.
