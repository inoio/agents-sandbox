---
title: Configuration files and environment variables
description: "agents-sandbox config file locations, fields, environment variables and how user-level and project-level values are resolved."
layout: default
parent: Configuration
nav_order: 10
---

# Configuration files and environment variables

agents-sandbox supports configuration at two levels: user-level defaults and project-level overrides. Both can set CLI
flags and environment variables. This page covers where config lives, the config-file fields, and how values are resolved.

## User-level defaults

Place files under `~/.config/agents-sandbox/` to set defaults for all projects:

The tool follows
the [XDG base directory spec](https://specifications.freedesktop.org/basedir-spec/basedir-spec-latest.html):
`~/.config/agents-sandbox`, `~/.cache/agents-sandbox`, and `~/.local/state/agents-sandbox` are the defaults, but the
`XDG_CONFIG_HOME`, `XDG_CACHE_HOME`, and `XDG_STATE_HOME` environment variables override them when set (and absolute).

| File                                                       | Purpose                                                                               |
|------------------------------------------------------------|---------------------------------------------------------------------------------------|
| `~/.config/agents-sandbox/env`                           | Environment variables forwarded to every sandbox                                      |
| `~/.config/agents-sandbox/env.secret`                    | Secret environment variables (legacy, see [Secrets]({% link configuration/secrets.md %}))                        |
| `~/.config/agents-sandbox/env.secret.yaml`               | Secret environment variables (YAML/JSON, see [Secrets]({% link configuration/secrets.md %}))                     |
| `~/.config/agents-sandbox/config.(y[a]ml\|json[(c\|5)])` | Configuration file (incl. the `home:` key; see [Home provisioning & startup hooks]({% link configuration/home-provisioning.md %}))                                                                    |
| `~/.config/agents-sandbox/<agent>/*`                    | Agent config snippets, one subdir per agent (e.g. `opencode2/`; see [Agent configuration]({% link configuration/agent.md %})) |
| `~/.config/agents-sandbox/<slug>/config.(y[a]ml\|json[(c\|5)])` | Per-project (repo-slug) configuration file, shared by every clone (see [Per-slug configuration](#per-slug-configuration)) |
| `~/.config/agents-sandbox/<slug>/env`                   | Per-project environment variables, shared by every clone                              |
| `~/.config/agents-sandbox/<slug>/env.secret`            | Per-project secrets (legacy), shared by every clone (see [Secrets]({% link configuration/secrets.md %}))           |
| `~/.config/agents-sandbox/<slug>/env.secret.yaml`       | Per-project secrets (YAML/JSON), shared by every clone (see [Secrets]({% link configuration/secrets.md %}))         |
| `~/.config/agents-sandbox/<slug>/<agent>/*`             | Per-project agent config dir, shared by every clone (see [Agent configuration]({% link configuration/agent.md %})) |

`env` uses `KEY=value` format. `env.secret` uses `KEY=value@host` (see [Secrets]({% link configuration/secrets.md %})).
Project-group `.agents-sandbox` directories contribute the launcher config file (including its `home:` entries
and hooks), `env`, secret files, and agent config dirs; see [Shared project groups](#shared-project-groups).

Supported configuration formats/filenames: YAML (`config.yaml`, `config.yml`), JSON(`config.json`, `config.jsonc`, `config.json5`). The
first one found is used. All three JSON extensions are parsed as JSON5, so they also accept comments and trailing commas.

JSON-family config values — in launcher configuration, agent config snippets, and `home:` entries including hook `order` —
decode whole numbers in the range `[-2^63, 2^64-1]` as exact integers. A finite decimal or exponent whole number outside
that range decodes as a floating-point number when it fits a finite `float64`; one that overflows `float64` is rejected,
as is a hexadecimal number outside the range. Hook `order` accepts only exact integers from `-2^63` through `2^63-1`.

## Project-level configuration

Place files under `.agents-sandbox/` in your project directory. These override user-level defaults.

In a bare checkout — a bare `.git` with worktrees nested inside it — the project directory is the **bare root**, next to
`.git`, and `.agents-sandbox/` is read from there rather than from the launched worktree. A `.agents-sandbox/` inside a
worktree is ignored, with a warning naming it. See
[Bare Checkout with Worktrees Inside]({% link recipes/bare-worktrees.md %}); non-bare checkouts (including their
subdirectories) and non-repo folders are unaffected.

| File                                              | Purpose                                                                                           |
|---------------------------------------------------|---------------------------------------------------------------------------------------------------|
| `.agents-sandbox/Dockerfile`                    | Custom runner image layers                                                                        |
| `.agents-sandbox/env`                           | Project-specific environment variables                                                            |
| `.agents-sandbox/env.secret`                    | Project-specific secrets (legacy)                                                                 |
| `.agents-sandbox/env.secret.yaml`               | Project-specific secrets (YAML/JSON)                                                              |
| `.agents-sandbox/config.(y[a]ml\|json[(c\|5)])` | Project-specific configuration file (incl. the `home:` key; see [Home provisioning & startup hooks]({% link configuration/home-provisioning.md %}))                                                               |            
| `.agents-sandbox/<agent>/*`                    | Project-specific agent config snippets (see [Agent configuration]({% link configuration/agent.md %}))          |

### Approving project config changes

The agent can edit every file in your checkout, `.agents-sandbox/` included. A project config can mount host
directories, copy host files into the sandbox, widen network access, or change the runner image, so agents-sandbox
does not act on it until you have approved its content. Approval is per checkout and shared by all agents.

The first run in a checkout asks you to approve the project config as **new configuration**; every later run
whose project config changed shows what changed and asks again:

```text
The project config (.agents-sandbox) is not approved for this checkout yet. Approve this new configuration:
  new /home/you/repo/.agents-sandbox/config.yaml (launcher config):
      + network.profile: "public"
  new /home/you/repo/.agents-sandbox/hook.sh (file):
      + git config --global credential.helper store
The agent can edit these files. Approve this new configuration only if you expect what it does.
  a) Approve - use this project config for this checkout
  q) Quit (default) - do not use it; nothing is changed
```

Once you have approved a checkout, a later change shows the old and new values:

```text
The project config (.agents-sandbox) changed since you last approved it:
  changed /home/you/repo/.agents-sandbox/config.yaml (launcher config):
      - network.profile: "none"
      + network.profile: "public"
The agent can edit these files. Approve them only if you expect these changes.
  a) Approve - use this project config for this checkout
  q) Quit (default) - do not use it; nothing is changed
```

Lines starting with `-` were approved before; lines starting with `+` are new. The check covers every file the launcher
reads from `.agents-sandbox/`: the config file, `env`, the secret files, the agent config directories, and the
`Dockerfile`. It also covers each file a `home:` entry copies from inside the checkout, however the entry spells its
path. The comparison is semantic, not byte-for-byte, for the files it decodes: a comment-only edit to the config file
does not re-arm the prompt. For the secret files it shows only where each secret may be sent, never its value, so
changing a secret value does not ask again. Files the launcher consumes whole — the `Dockerfile`, the agent config
files, and the `home:` sources — are compared byte for byte, so any change to those asks again.

- `run`, `shell`, and `build` ask before they start. Without a terminal (a script, `--serve-only` in the background)
  they refuse to start instead; run them once in a terminal to approve. `--yes` and `yes: true` never approve.
- `--dry-run` shows the change and previews the run without the project config.
- Every other command prints a warning and runs without the project config.
- When agents-sandbox itself raises `memory` or a disk limit in the project config, it keeps that change approved.
- A run uses exactly the files you approved. If a file in `.agents-sandbox/`, or a file `home:` copies from the
  checkout, changes or disappears while the run starts, the run stops before it starts the sandbox and never builds
  an image from a changed `Dockerfile`. Run it again to review the change.

Your user config (`~/.config/agents-sandbox/`), environment variables, and flags are never checked: you wrote them.

### Custom base images

A `.agents-sandbox/Dockerfile` whose `FROM` is a specific image is treated as a **custom base**: only the final runner
stage builds on it, while the node, agent, docker, buildx, compose, and guest stages build on the internal tool base,
independent of your image. See [Runner Image]({% link runner-image.md %}) for the full contract: the base
must provide `shadow-utils` (`groupadd`, `useradd`, plus `id`) at build time, `/bin/sh` unconditionally, a `sh` on
`PATH` for the volume scripts, a POSIX login shell for the `dev` user whose path is root-owned and not writable by
`dev` or any other non-root account (the launcher runs that shell for `run`, `shell`, and the volume-edit session), a
login profile that sources `/etc/profile.d/*.sh`, `tar` for home-volume creation and migration, zoneinfo (`tzdata`)
for the host time zone, and the Docker prerequisites when docker runs. A base that already provides docker, node, or
the agent is left alone rather than replaced. It does not need `chmod`,
`chown`, `mkdir`, or `ln` for home provisioning, rootless Docker preparation, volume copies, runner-image setup, or
link opening: the bundled guest helper performs those operations. `mkdir` is still needed for `msb-trust chrome`.
A retained pre-helper image keeps HTTP and SSE through the curl fallback but needs a rebuild before filesystem setup
runs; `--no-rebuild` rejects reusing a pre-helper image, and a retained pre-helper VM stops before provisioning writes
with recreation guidance. The build checks its runtime prerequisites, so a missing one fails early with its name. The
launcher's Docker readiness and running-container probes also use the guest helper, querying the Docker API over its
Unix socket, so they do not depend on the guest `docker` CLI.

## Shared project groups

A directory strictly inside your home that contains a `.agents-sandbox/` directory is a **project group**. Projects
under that directory inherit its launcher config file
(`<group>/.agents-sandbox/config.{yaml,yml,json,jsonc,json5}`), including its `home:` file and startup-hook
mappings, as well as its `env`, `env.secret`, and `env.secret.yaml` files and its agent config directories
(`<group>/.agents-sandbox/<agent>/`). The group's first existing launcher config file is read like any other
launcher config layer, and a relative `home:` source resolves against the group's `.agents-sandbox/` directory.
Discovery, boundary checks, and the full group rules live in
[Shared project groups]({% link configuration/secrets.md %}#shared-project-groups).

Nested groups apply outer to inner, between the generic user config and the per-slug user config, so later scopes
still override earlier ones: a per-slug or project value overrides a group value.

Group scopes are approved by content per group directory, separately from project-config approval. The first
applying command under a group (`run`, `shell`, `build`, `image build`) lists its shared inputs and asks you to
approve them; a change to the group's launcher config file or its `home:` manifest entries, a change to a
guest-writable home source it copies (a source whose spelled path, resolved path, or any intermediate path it
resolves through is inside the group directory (`<group>/`, including its `.agents-sandbox/` and every sibling
project under it) or the workspace directory, including a hook script's content), a change to its `env` values,
a change to its secret names, hosts, header
fields, or dangerous flags, or any added, removed, or changed file under its agent config directories asks again,
while a secret `value` change does not — unless that secret file is itself copied by a group `home:` entry, where
the approved file digest changes and asks again (a non-interactive applying command then refuses). Shared group
inputs are approved per canonical group directory; a home source that is guest-writable only through the current
workspace directory is approved per group directory and workspace, so approving one project does not clear another
project's approval. A home source outside the group and workspace directories is trusted host config and its
content is not part of group approval. Approved inputs are read only as
approved: a command refuses if the group launcher config file, an agent config file, or a guest-writable home source
is added, changed, or removed while it runs, rather than reading unapproved content. A group with no projected
entries is approved automatically on first run. Without a terminal an applying command refuses, `--dry-run` reports
the change and leaves the group out, and other commands warn and ignore it. An unapproved project config layer is
left out while an approved group scope stays. agents-sandbox never writes a group config or home-source file
automatically: an automatic per-slug override of a group-owned key (a setting raise, a config harden write, or a
learned write) uses the same shape as the group key it replaces. A literal dotted group key gets a literal dotted
override (which takes precedence over nested mappings at every layer), while a nested group key gets a nested per-slug
override that a project-level nested value still overrides.

## Precedence

Configuration is resolved in this order (later entries override earlier ones):

![Configuration precedence diagram]({% link diagrams/config-precedence.svg %})

1. **Built-in / flag defaults** — compiled-in values and CLI flag defaults
2. **User-level** — `~/.config/agents-sandbox/`
3. **Project-group** — `<group>/.agents-sandbox/` outer to inner, for the launcher config, `home:` entries and
   hooks, `env`, secret files, and agent config dirs (see [Shared project groups](#shared-project-groups))
4. **User per-slug** — `~/.config/agents-sandbox/<slug>/`
5. **Project-level** — `.agents-sandbox/`
6. **Environment variables** — `AGENTS_SANDBOX_<KEY>`
7. **CLI flags** — always win when explicitly passed

## Configuration file

| Field                           | CLI flag                 | Environment variable                                            | Description                                                                                                                                                                                                               |
|---------------------------------|--------------------------|-----------------------------------------------------------------|---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| `yes`                           | `--yes` / `-y`           | `AGENTS_SANDBOX_YES`                                            | Assume yes to all prompts                                                                                                                                                                                                 |
| `quiet`                         | `--quiet` / `-q`         | `AGENTS_SANDBOX_QUIET`                                          | On list commands, print identifiers only; otherwise suppress stdout output                                                                                                                                                |
| `log-level`                     | `--log-level` / `-l`     | `AGENTS_SANDBOX_LOG_LEVEL`                                      | Minimum log level to show on the console: `error`, `warning`, `info`, `verbose` (default `info`)                                                                                                                          |
| `cpus`                          | `--cpus` / `-c`          | `AGENTS_SANDBOX_CPUS`                                           | Number of vCPUs for the VM                                                                                                                                                                                                |
| `memory`                        | `--memory` / `-m`        | `AGENTS_SANDBOX_MEMORY`                                         | Memory limit (e.g. `8G`), minimum `128M`. A value larger than the host's RAM is capped at boot with a warning. An invalid or too-small value is rejected with an error.                                                     |
| `memory-autogrow.enabled`       | —                        | `AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED`                        | Opt in to growing the VM's live memory limit during a session (default false; config file, environment, or the post-out-of-memory offer). When the guest is at 80 % of its limit with at most 1 GiB free, the launcher raises the live limit in 5 % steps; a supervisor never submits a target lower than the live limit it verified with a reread immediately before the change, though a growth another client applies between that reread and the change can still be replaced by a lower absolute target, and another client or the next launch's reconcile can still shrink the VM. See [Resource-limit detection and the raise proposal](#resource-limit-detection-and-the-raise-proposal) |
| `memory-autogrow.max`           | —                        | `AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX`                            | Explicit auto-grow ceiling (e.g. `6G`). Unset by default: the ceiling is 50 % more than the memory the run applied, rounded up to a whole GiB, then capped at the VM's boot maximum. A set value must be a positive size; one at or over the boot maximum leaves the effective ceiling at the boot maximum, so growth cannot exceed a VM created at that maximum |
| `disk-size`                     | `--disk-size`            | `AGENTS_SANDBOX_DISK_SIZE`                                      | Project VM root disk size (e.g. `16G`). Empty = microsandbox runtime default (~4 GiB). A larger value grows the root disk live; a smaller one rebuilds the VM. A non-positive or invalid value is rejected with an error.                                  |
| `tmp-size`                      | `--tmp-size`             | `AGENTS_SANDBOX_TMP_SIZE`                                       | Size of `/tmp` tmpfs in the sandbox. Defaults to `min(2 GiB, memory/2)` and must be less than `memory`. A non-positive value, or one at least the memory limit, is rejected with an error.                                                 |
| `workspace-quota`               | `--workspace-quota`      | `AGENTS_SANDBOX_WORKSPACE_QUOTA`                                | Guest-write quota for the `/workspace` bind mount (e.g. `32G`), bounding writes on top of the host repo. Default `16G`. Applied at VM creation; a change triggers recreation. A non-positive or invalid value is rejected with an error. |
| `workspace.on-sensitive-bind`   | —                        | `AGENTS_SANDBOX_WORKSPACE_ON_SENSITIVE_BIND`                    | Action when `/workspace` would bind a sensitive host path: `ask` prompts interactively with default no (non-interactive runs and `--yes` refuse), `allow` proceeds with one info line, `deny` always refuses; default `ask`. `--dry-run` only warns. See [Architecture & Concepts]({% link how-it-works.md %}). |
| `auto-prune-age`                | —                        | `AGENTS_SANDBOX_AUTO_PRUNE_AGE`                                 | Auto-prune threshold for `run`/`shell` (default: 30d, only in config). Reclaims stale VMs, runner images, dangling Docker images, runtime RAM, and internal state — never a home volume.                                                                   |
| `manual-prune-age`              | `--older-than`           | `AGENTS_SANDBOX_MANUAL_PRUNE_AGE`                               | Default prune age threshold for `prune`, `image prune`, `volume prune`, and `sandbox prune`                                                                                               |
| `auto-stop-on-active-sessions`  | —                        | `AGENTS_SANDBOX_AUTO_STOP_ON_ACTIVE_SESSIONS`                   | Deprecated no-op (eligible for removal in 0.10.0); every agent stops via `auto-stop-timeout` after the last client detaches (only in config)                                                                              |
| `auto-stop-timeout`             | —                        | `AGENTS_SANDBOX_AUTO_STOP_TIMEOUT`                              | Idle timeout after last client detaches (default: 10s, only in config)                                                                                                                                                    |
| `max-lifetime`                  | —                        | `AGENTS_SANDBOX_MAX_LIFETIME`                                   | VM uptime since its last start, independent of activity; unset means unlimited (a positive whole number of seconds, only in config; applied at creation, a change takes effect on the next VM creation)                  |
| `nested-virt`                   | `--nested-virt`          | `AGENTS_SANDBOX_NESTED_VIRT`                                    | Enable nested virtualization (guest KVM), so the VM can run its own VMs — for example a microsandbox inside the sandbox. Off by default. Applied at creation only; on each boot the launcher attempts to open the guest KVM device to the sandbox user, warning and continuing if it cannot, and a change to the setting on an existing VM — enabling or disabling — triggers a recreation (deferred when another client is attached; applied with a warning when alone); if the runtime cannot report the live setting, a change may go undetected; to be certain, set `nested-virt` to the value you want and make `AGENTS_SANDBOX_NESTED_VIRT` agree — the environment variable overrides the config key, so unset it or set it to the same value — then `agents-sandbox stop --force` and re-run `agents-sandbox run`, passing `--agent <name>` to both if you did not start with the configured or default agent. Requires host nesting support (Linux x86-64 or Apple Silicon macOS); an unsupported host fails the create. |
| `auto-stop-max-session-retries` | —                        | `AGENTS_SANDBOX_AUTO_STOP_MAX_SESSION_RETRIES`                  | Deprecated no-op (eligible for removal in 0.10.0); session quiescence was removed with the `opencode` profile (only in config)                                                                                                                          |
| `docker-ready-timeout`          | `--docker-ready-timeout` | `AGENTS_SANDBOX_DOCKER_READY_TIMEOUT`                           | How long to wait for the in-VM Docker engine to become ready (default: 30s). `0` uses the default; a negative value is rejected. Raise it on a slow host (for example a nested KVM guest).                          |
| `daemon-ready-timeout`          | `--daemon-ready-timeout` | `AGENTS_SANDBOX_DAEMON_READY_TIMEOUT`                           | How long to wait for the agent's serve daemon to become ready (default: 60s). `0` uses the default; a negative value is rejected. Raise it on a slow host (for example a nested KVM guest).                          |
| `network.profile`               | `--network`              | `AGENTS_SANDBOX_NETWORK_PROFILE`                                | Network profile(s): a comma-separated list of `public`, `private`, and `host`, or the terminal `none` (default `public`; see [Networking]({% link configuration/networking.md %}))                                                                                             |
| `network.egress-allow`          | —                        | —                                                               | Egress destinations to allow: `host`, a CIDR, or a `.suffix` (config-file only; see [Networking]({% link configuration/networking.md %}))                                                                                                                              |
| `network.egress-deny`           | —                        | —                                                               | Egress carve-outs, emitted before allow rules (config-file only; see [Networking]({% link configuration/networking.md %}))                                                                                                                                             
| `network.dns-servers`           | `--dns`                  | `AGENTS_SANDBOX_NETWORK_DNS_SERVERS`                            | DNS upstream resolvers: bare IP (auto-appends `:53`) or `host:port` (see [Networking]({% link configuration/networking.md %}))                                                                                                                                 |
| `network.intercept-tls`         | —                        | `AGENTS_SANDBOX_NETWORK_INTERCEPT_TLS`                          | TLS interception mode: `auto` (default) / `on` / `off`; `off` with a secret configured is rejected (see [Networking]({% link configuration/networking.md %}))                                                                                            |
| `network.tls-bypass`            | —                        | —                                                               | Hosts whose traffic is not intercepted: an exact host or `*.suffix` (config-file only; see [Networking]({% link configuration/networking.md %}))                                                                                                         |
| `agents.<agent>.network`        | —                        | —                                                               | `profile`, `egress-allow`, and `intercept-tls` for one agent's sandbox; learn mode writes its egress lock here (config-file only; see [Networking]({% link configuration/networking.md %}#per-agent-network-settings))                                   |
| `network.disable-strict`        | —                        | `AGENTS_SANDBOX_NETWORK_DISABLE_STRICT`                         | Opt out of the runtime's strict-hostname mode (default: false; see [Networking]({% link configuration/networking.md %}))                                                                                                                                |
| `network.proxy.protocol`        | —                        | `AGENTS_SANDBOX_NETWORK_PROXY_PROTOCOL`                         | Outbound proxy protocol: `http-connect`, `socks5`, or `socks4` (see [Networking]({% link configuration/networking.md %}#outbound-proxy))                                                                                                               |
| `network.proxy.address`         | —                        | `AGENTS_SANDBOX_NETWORK_PROXY_ADDRESS`                          | Outbound proxy address, `host:port` (see [Networking]({% link configuration/networking.md %}#outbound-proxy))                                                                                                                                           |
| `network.proxy.username`        | —                        | `AGENTS_SANDBOX_NETWORK_PROXY_USERNAME`                         | Outbound proxy username: carried for `http-connect` and `socks5`, rejected for `socks4` (see [Networking]({% link configuration/networking.md %}#outbound-proxy))                                                                                       |
| `network.proxy.password-env`    | —                        | `AGENTS_SANDBOX_NETWORK_PROXY_PASSWORD_ENV`                     | Host env var holding the proxy password: carried for `http-connect` and `socks5`, rejected for `socks4` (see [Networking]({% link configuration/networking.md %}#outbound-proxy))                                                                        |
| `network.proxy` (override)      | `--proxy`                | —                                                               | Override the whole proxy block for one run: `protocol://host:port`, no credentials (see [Networking]({% link configuration/networking.md %}#outbound-proxy))                                                                                            |
| `network.observe.skip-upstream-verify` | —                 | `AGENTS_SANDBOX_NETWORK_OBSERVE_SKIP_UPSTREAM_VERIFY`           | Skip upstream TLS certificate verification in the learn-mode observation proxy (default: false; launcher-side, not part of the VM fingerprint; see [Networking]({% link configuration/networking.md %}#observation-channel))                              |
| `ports`                         | `--port` / `-p`       | `AGENTS_SANDBOX_PORTS`                                           | Publish VM ports on the host loopback: `<port>` or `<host>:<guest>` (TCP only). Empty by default; applied at VM creation, a change triggers recreation (see [Networking]({% link configuration/networking.md %}#published-ports))                                                          |
| `mounts`                        | —                        | —                                                               | Additional host directories mounted into the VM (config-file only; see [Host mounts]({% link configuration/mounts.md %}))                                                                                                                               |
| `agent`                         | `--agent`                | `AGENTS_SANDBOX_AGENT`                                          | Agent profile name to run, build, and provision (default `opencode2`, see [Agent configuration]({% link configuration/agent.md %}))                                                                                                        |
| `provision-host-config`         | —                        | `AGENTS_SANDBOX_PROVISION_HOST_CONFIG`                          | Copy the agent's host config + credentials into the VM (default: false; set true to opt in, see [Drop-in provisioning]({% link configuration/agent.md %}#drop-in-provisioning-opt-in))                                               |
| `open-links`                    | `--open-links`           | `AGENTS_SANDBOX_OPEN_LINKS`                                     | Open links from the VM (`xdg-open`) in the host's browser (default: true; set false to turn it off, see [Opening links]({% link configuration/opening-links.md %}))                                                                                     |
| `docker`                        | `--docker`               | `AGENTS_SANDBOX_DOCKER`                                         | Append the Docker engine block and its bundled buildx plugin to the runner image; overrides the project Dockerfile's declaration in both directions (explicit config > Dockerfile content > off)                                                                                                             |
| `docker-compose`                | `--docker-compose`       | `AGENTS_SANDBOX_DOCKER_COMPOSE`                                 | Enable the Docker Compose CLI plugin in the runner image; overrides the final-stage `# agents-sandbox:docker-compose` marker in both directions (explicit config > Dockerfile content > off). `true` implies the Docker engine and buildx and overrides explicit `docker: false`; `false` suppresses only the Compose marker. Diverging sources warn with the resolved state (see [Runner Image]({% link runner-image.md %}#docker-in-docker)) |
| `image-cache-from`              | —                        | `AGENTS_SANDBOX_IMAGE_CACHE_FROM`                               | One BuildKit build-cache spec for the runner-image build, e.g. `type=registry,ref=ghcr.io/OWNER/REPO:buildcache,mode=max`. Empty by default — CI sets it to restore the build cache; local builds leave it empty |
| `image-cache-to`                | —                        | `AGENTS_SANDBOX_IMAGE_CACHE_TO`                                 | One BuildKit build-cache spec for the runner-image build, e.g. `type=registry,ref=ghcr.io/OWNER/REPO:buildcache,mode=max`. Empty by default — CI sets it to publish the cache; local builds leave it empty  |
| `build-ca-certificates`         | —                        | `AGENTS_SANDBOX_BUILD_CA_CERTIFICATES`                          | Extra CA files the runner-image build trusts in its tool stages, as a YAML list or comma-separated env value. The sandbox interception CA is detected automatically; an unreadable or certificate-less configured file fails the build. Each file is read on the host at build time and must resolve (symlinks included) outside the host directory bound at `/workspace`; a path or symlink inside it is rejected. This is a containment rule, not a proof the file is unwritable by the agent (a configured read-write mount can be too). A CA-only change does not trigger a rebuild; after withdrawing trust, run `agents-sandbox build -r` and recreate affected VMs (see [Trust the Sandbox CA in Docker]({% link recipes/docker-ca-trust.md %})) |
| `upgrade.mode`                   | —                        | `AGENTS_SANDBOX_UPGRADE_MODE`                                   | How to handle a newer release when one is found: `prompt`, `notify`, `auto`, or `auto-exit` (default `prompt`, see [Self-upgrade]({% link configuration/self-upgrade.md %}))                                                            |
| `upgrade.interval`               | —                        | `AGENTS_SANDBOX_UPGRADE_INTERVAL`                               | How often to check for a newer release (default `1d`, minimum `1h`, see [Self-upgrade]({% link configuration/self-upgrade.md %}))                                                                                                                        |
| `upgrade.channel`                | —                        | `AGENTS_SANDBOX_UPGRADE_CHANNEL`                                | Opt into a release channel: `stable` (default) or `canary` (see [Self-upgrade]({% link configuration/self-upgrade.md %}))                                                                                                                                |
| `experimental.learn-mode`        | —                        | `AGENTS_SANDBOX_EXPERIMENTAL_LEARN_MODE`                        | Enable the experimental first-run learning menu (default false; `run --learn`, `run --setup`, `config learn`, and `config harden` need no toggle; see [Letting agents-sandbox learn your setup]({% link learn-your-setup.md %})) |
| `experimental.strict-config-transfer` | —                   | `AGENTS_SANDBOX_EXPERIMENTAL_STRICT_CONFIG_TRANSFER`            | Use reviewed policies for opencode2, claude-code, and Codex first-run import and after-session config write-back; Codex saves only reviewed plain settings and keeps provider entries and other fixed settings unchanged; review Codex hooks in the first-run setup (default false; applies only in learn mode, through `experimental.learn-mode`, `run --learn`, or `run --setup`; see [Letting agents-sandbox learn your setup]({% link learn-your-setup.md %})) |
| `home-volume.on-image-change`    | —                        | `AGENTS_SANDBOX_HOME_VOLUME_ON_IMAGE_CHANGE`                    | What happens to the home volume when the runner image changed: `keep`, `migrate`, `reset`, or `ask` to show the dialog (default `keep`, see [Home volumes]({% link sandboxes.md %}#volume-lifecycle)) |
| `image.rebuild`                  | —                        | `AGENTS_SANDBOX_IMAGE_REBUILD`                                  | How stale runner-image causes are handled: `now` rebuilds before connecting (the default only when no config layer supplies a value; an empty environment variable is ignored as unset, while an empty value in a config file is rejected by validation), `background` keeps or starts the VM on the current image (including a stopped or absent VM) and starts the rebuild in the background before attach (may finish during the session; Ctrl-C cancels remaining work before build success but keeps a completed build) for adoption when a later start recreates the VM, non-interactively while eligible, and `ask` shows the single rebuild dialog naming all causes on an eligible interactive stale-only run, falling back to `now` non-interactively or whenever ineligible; an available agent upgrade still prompts even when background is ineligible (see [Runner Image]({% link runner-image.md %}#deferring-a-rebuild)). Background is eligible when a current image exists, a background registrar/store is available, the per-key job lock is free, the current image carries the guest-helper capability (filesystem verbs, Unix-socket HTTP probes, and JSON-array counting), and no `--rebuild`/changed explicit pin/`--dry-run-vm` applies (a pre-helper image always rebuilds now with no background or skip, or is rejected under `--no-rebuild`); the background choice reserves that job lock until the task finishes, so if another job takes it after the dialog the run falls back to `now`; reconfig recreate/restart applies on the current image this run. A configured `now` or `background` answer prints one info line naming the key and final outcome; an ineligible or unregisterable background answer reports the final `now` outcome (suppressed when an interactive upgrade prompt drove the decision). The same dialog includes an available agent-upgrade cause regardless of this key: rebuild now/background targets the upgrade version, skip keeps the current version for this run only and is never remembered, and only skip-and-don't-offer-again records the release in `offered_versions`; `now`/`background` answers may be remembered in the user config layer (refused when a project config or environment variable overrides the key), and `--rebuild` forces now with no background/skip |
| `notify.desktop`                 | —                        | `AGENTS_SANDBOX_NOTIFY_DESKTOP`                                 | Show desktop notifications via `notify-send` (Linux) / `osascript` (macOS) (default false, see [Notifications]({% link configuration/notifications.md %}))                                                                                                |
| `notify.audio`                   | —                        | `AGENTS_SANDBOX_NOTIFY_AUDIO`                                   | Audio notification channel: `system`, `bell`, or `off` (default `off`, see [Notifications]({% link configuration/notifications.md %}))                                                                                                                  |
| `notify.on-input`                | —                        | `AGENTS_SANDBOX_NOTIFY_ON_INPUT`                                | Notify when the agent is waiting on user input (default true; no effect until a channel is on, see [Notifications]({% link configuration/notifications.md %}))                                                    |
| `notify.on-done`                 | —                        | `AGENTS_SANDBOX_NOTIFY_ON_DONE`                                 | Notify when a top-level session is fully at rest (default true; no effect until a channel is on, see [Notifications]({% link configuration/notifications.md %}))                                                                                          |
| `notify.on-error`                | —                        | `AGENTS_SANDBOX_NOTIFY_ON_ERROR`                                | Notify on a session error (default true; no effect until a channel is on, see [Notifications]({% link configuration/notifications.md %}))                                                                                                                 |
| `notify.on-done-subagents-running` | —                      | `AGENTS_SANDBOX_NOTIFY_ON_DONE_SUBAGENTS_RUNNING`               | Let a done alert fire while a subagent (child) session is still live (default false, see [Notifications]({% link configuration/notifications.md %}))                                                                     |
| `notify.on-done-commands-running` | —                       | `AGENTS_SANDBOX_NOTIFY_ON_DONE_COMMANDS_RUNNING`                | Let a done alert fire while a background command is still running (default false, see [Notifications]({% link configuration/notifications.md %}))                                                                        |
| `notify` (override)              | `--notify`               | `AGENTS_SANDBOX_NOTIFY`                                         | Override the notification channels for one invocation: `on`, `off`, `desktop`, or `audio` (see [Notifications]({% link configuration/notifications.md %}))                                                                                                        |

Docker and Docker Compose each resolve explicit config (`flag > env > config`) over Dockerfile content and then off; a
present-but-`false` explicit value suppresses content signals. Compose is opt-in and implies Docker: effective Compose
on always means effective Docker on, and explicit Compose `true` wins over explicit Docker `false`. When inputs disagree
— markers, the docker base, flags, environment, or config values — the launcher warns with the competing sources, the
winning source, and the resolved state. See [Runner Image]({% link runner-image.md %}#docker-in-docker).

Every field in this table can also be set with its environment variable, except the config-file-only list and map
fields (`network.egress-allow`, `network.egress-deny`, `network.tls-bypass`, `agents.<agent>.network`, and `mounts`)
and the CLI-only `network.proxy (override)` row. Env vars take precedence over config files but lose to an explicitly
passed CLI flag. The prefix is `AGENTS_SANDBOX_`; dashes and dots in the field name become underscores.

The environment-variable prefix is `AGENTS_SANDBOX_`; dashes and dots in the field name become
underscores. This is the only prefix: the pre-rename prefix was removed in 0.8.0.

Action toggles (`--rebuild`, `--dry-run`, `--force`, ...) are CLI-only and cannot be set via
config file or env var.

Example `~/.config/agents-sandbox/config.yaml`:

<!-- doc-example: config -->
```yaml
log-level: verbose
cpus: 4
memory: 8G
disk-size: 16G
workspace-quota: 32G
auto-prune-age: "7d"
manual-prune-age: "7d"
auto-stop-timeout: "10s"
max-lifetime: "7d"
# nested-virt: true   # optional; enable guest KVM; needs host nesting support (Linux x86-64 / Apple Silicon macOS)
network:
  profile: none
  egress-allow: []
  egress-deny: []
mounts:
  /home/dev/.m2: ~/.m2
notify:
  desktop: true      # notify-send (Linux) / osascript (macOS)
  audio: system      # system | bell | off
  on-input: true     # agent waiting on input
  on-done: true      # a top-level session is fully at rest
  on-error: true     # session error
  on-done-subagents-running: false   # alert a done while a subagent is live
  on-done-commands-running: false    # alert a done while a background command runs
upgrade:
  mode: notify
  interval: "7d"
```

### Duration fields

The `auto-prune-age` field (for `run`/`shell` auto-pruning), `manual-prune-age` field (for `prune`/`image prune`/
`volume prune`/`sandbox prune` default), `auto-stop-timeout` field (for post-detach idle timeout), `max-lifetime`
field (for the per-start lifetime bound), and `upgrade.interval` field (for the self-upgrade check) accept:

- Go duration: `"7200000000000ns"`, `"2h"`, `"24h"`
- Days shorthand: `"7d"`, `"14d"`

### Validation

The launcher validates:

- `cpus` must be between 0 and 255
- `home-volume.on-image-change` must be one of `keep`, `migrate`, `reset`, `ask`
- `image.rebuild` must be one of `now`, `background`, `ask`; an explicitly configured empty value in a config file is rejected, while an empty `AGENTS_SANDBOX_IMAGE_REBUILD` environment variable is ignored as unset so any lower-precedence configured value remains effective; `now` applies only when no configuration layer supplies a value
- `workspace.on-sensitive-bind` must be one of `ask`, `allow`, `deny`
- `upgrade.mode` must be one of `prompt`, `notify`, `auto`, `auto-exit`
- `upgrade.interval` must be at least `1h` (a floor guarding against GitHub rate limits)
- `upgrade.channel` must be `stable` or `canary` (an unknown value is rejected)
- a set `max-lifetime` must be a positive whole number of seconds

Invalid config files prevent the launcher from starting.

The size settings — `memory`, `tmp-size`, `disk-size`, `workspace-quota`, and `memory-autogrow.max` — are
also checked when a run resolves them, after the flag, environment, and config values are merged, so a bad
value from any source stops the run before it starts. A set `memory-autogrow.max` must be a positive size;
unset is valid and lets the ceiling track the memory the run applied.

### Resource Config Application

When a session is started against a VM, resource config changes need to be applied before taking effect in the new
session. The change type determines the mechanism used to apply the new settings:

| Resource          | Change type    | Behavior                                                                                                 |
|-------------------|----------------|----------------------------------------------------------------------------------------------------------|
| `cpus`            | Live Modify    | Applied live via SDK Modify (hotplug)                                                                    |
| `memory`          | Live Modify / VM recreate | Applied live via SDK Modify (hotplug) up to the sandbox's boot maximum (the host RAM at creation); a higher value is capped there, and recreates the VM only when the host has gained RAM since. The launcher then waits on the accepted resize operation: the change is reported applied only once the guest confirms it, and a change the guest refuses or that does not converge is reported rather than assumed applied |
| `env`             | Live Modify + daemon restart | Applied live via SDK Modify to future commands in a running VM without recreating it; the agent daemon restarts so it and its children see the new environment (value-only changes show variable names, never values). Startup hooks, Docker, and long-running processes keep their old environment until the next VM start. Image-defined `ENV` keys are preserved. A failed live update falls back to recreating the VM when no client has attached, and defers otherwise. |
| `secrets`         | VM recreate    | microsandbox cannot apply secrets live or on a daemon restart, so the VM is rebuilt; secrets are baked in at creation |
| `agent config` | Daemon restart | Files are always copied into the VM (provisioning); the agent daemon is restarted in-place to pick them up, or rerun with the boot setup when an extra-mount change stops and starts the VM. An agent without a daemon reads them at its next start, so nothing is restarted and no prompt is shown |
| `tmp-size`        | VM recreate    | VM is stopped, removed, and rebuilt with new tmpfs size; unset, it defaults to `min(2 GiB, memory/2)`. A value larger than the boot memory is clamped to it. Home volume is preserved. |
| `disk-size`       | Live grow / VM recreate | A larger size grows the root disk live; a smaller one stops, removes, and rebuilds the VM. Home volume is preserved. |
| `workspace-quota` | VM recreate    | VM is stopped, removed, and rebuilt with new workspace write quota. Home volume is preserved.            |
| `image`           | VM recreate    | VM is recreated with the new root image. Home volume is preserved.                                       |
| `home volume`     | VM recreate    | After `volume migrate`/`reset`, the new home volume is mounted by recreating the VM; the mount is baked in at creation. |
| `network`         | VM recreate    | Network policy is baked in at VM creation, so a change recreates the VM (`network.observe` is launcher-side and does not). Home volume is preserved. |
| `mounts`          | Modify stop/start | A change to only the extra host bind mounts stops and starts the same VM without recreating it, preserving the root disk and home volume and rerunning startup hooks, Docker, and the agent daemon against the new mounts. Managed `/home/dev`, `/workspace`, and `/tmp` mounts are never modified. A stopped VM saves the mounts for its next start. A change mixed with env or any recreate-tier setting still recreates the VM; a failed live update falls back to recreate when no client has attached, and defers otherwise. |

When **no other client** is attached, config changes apply immediately. The launcher prints a warning that lists each
change with what changed, so a change you did not make is visible before the agent starts:

```text
Project VM config changed; rebuilding the project VM (no other client attached):
  - host bind mounts:
      - /home/dev/.m2 ← /home/you/.m2 (read-write)
      + /host ← / (read-write)
  - network policy:
      - profile: none
      + profile: public
```

The action names what the launcher is doing: `rebuilding the project VM` for a recreate, `restarting the project VM`
for an extra-mount change, and `restarting the agent daemon` for an environment-only change to an agent that runs one
(for an agent without a daemon: `updating environment variables for new commands`).
Lines starting with `-` were in effect before; lines starting with `+` take effect now. The list shows mount sources,
network entries, published ports, the hosts a secret is sent to, environment variable names, and the agent config
files that changed. A mount change is listed with its diff whenever the VM is recreated, including when mixed with an
environment change. When a rebuild is already forced (network, port, image, tmp-size, workspace-quota, home volume,
root-disk shrink, memory exceeding the boot maximum, or a mount change combined with env), environment, secret, and
agent config lines are folded into the rebuild and not shown; the change is still applied.
It never shows an environment or secret value: a change to a value alone reads `values changed` (for secrets, `values
or other secret settings changed`).
A sandbox created by an earlier agents-sandbox version has no record of its previous settings, so its first change
reads `(previous value not recorded)` and lists only the new entries.

A VM whose creation recorded a learning session (`--learn`) is marked in the stored VM state, and its marked record
describes only the settings you configured. After that session ends, a network-only rebuild is shown with one line when
nothing else differs —

```text
Rebuilding the project VM (learn mode recording ended)
```

—and asks the same one line when other clients are attached, because the recording proxy that marked the VM was the
launcher's own and no configured setting differs. While the learning run still owns its session and another client is
attached, a concurrent `agents-sandbox shell` keeps the VM without reporting the recording as ended. A change beside it
(such as the saved `egress-allow` lock, or an environment, secret, or agent config change, which another recreate folds
and does not show) is listed with the change list, without the recording proxy; a proxy from `network.proxy` is listed
as always. A VM state without the marker keeps today's listing.

Agent config files are provisioned into the VM on every run, so a change is picked up by the next daemon start even when
the current daemon is kept running. Agent-config changes, and environment-only changes for an agent that runs
a daemon, prompt for a server restart when another client is attached; for a daemonless agent the env change applies
without a prompt and an agent-config change is named in one info line and written for the agent's next start;
`home:` file changes are applied at the next VM start, without any prompt; see
[Home provisioning]({% link configuration/home-provisioning.md %}#when-home-files-are-written).

#### Parallel Sessions

When multiple `agents-sandbox` sessions are actively connected to a VM, applying a change that recreates the VM or
stops and starts it for extra mounts may disrupt active sessions. In this case, the launcher prompts whether to keep the
current VM (defer) or quit to abort the change; choosing keep skips the live modification as well as the restart. An
environment-only change for an agent with a daemon restarts the server rather than the VM, so its prompt offers keep
current server, quit, or restart server. The default is always to keep/defer.

#### Resource-limit detection and the raise proposal

The launcher watches memory while a session runs, and checks the guest kernel log when a session ends abnormally or at
the next launch. When it sees an out-of-memory kill or sustained memory pressure, it offers to raise the `memory`
limit, up to the host's RAM; a sandbox already at that maximum gets an explanation instead. On Linux, a raise larger
than the host's available memory is still saved, with a warning that the host may swap once the VM uses it. An accepted raise is
written to the config layer that owns `memory`; offered at launch, it applies to that run, and offered after a session,
it applies on your next run. A decline is remembered, so the same kill is not offered again; a non-interactive run records the hit and
offers it on the next interactive launch. If `--memory` or `AGENTS_SANDBOX_MEMORY` already sets the value, the launcher
reports that source and writes nothing, since a config file could not override it. A symlinked config file is edited through
its target, so the link survives; an anchored value another key aliases is left unchanged, with a warning, rather than
leaving a dangling alias.

The launcher can also grow memory during a session instead of only repairing it afterwards. Set
`memory-autogrow.enabled: true` (or `AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED=true`) to opt in; it is off by default,
has no CLI flag, and the post-out-of-memory offer can also turn it on. While a session runs, the launcher watches the
guest and, when it is at 80 % of its memory limit with at most 1 GiB free, raises the live limit by 5 % of its current
size. Each supervisor grows only in the targets it submits: it rereads the live limit immediately before a change and
waits for the next coherent sample whenever that reread is unknown or differs from the sampled basis (adopting a higher
one as the new basis), so it never submits a target computed against a stale basis, and it keeps at most one resize in
flight. The reread
and the change are not atomic, so a growth another client applies between them can still be replaced by a lower
absolute target; another client or the next launch's reconcile can still shrink the VM. A fast allocation burst can
still be killed before a step lands; the out-of-memory raise offer described in this section remains the fallback. The auto-grow ceiling
is `memory-autogrow.max` when you set it, otherwise 50 % more than the memory the run applied, rounded up to a whole
GiB; either way it is capped at the VM's boot maximum (the host RAM at creation). Each step is computed from the live
limit the sample reports, never a value tracked from an earlier sample, and a step that would not raise the live limit
is not applied. Growth also skips a step when it knows the host lacks room for it, and never starts when live memory
metrics are unavailable.

That host-room check is best-effort. The launcher reads the host's available memory on Linux; where it is unknown, as
on macOS, it skips the check and may still grow. The configured or derived ceiling still applies then, capped at the
VM's boot maximum.

After a session that grew memory, the launcher offers to make the raise permanent, which writes `memory`; declining
leaves the launcher config unchanged. It skips the offer after an interrupted attach, and when an out-of-memory repair
already answered the session — including the explicit-ceiling repair, which writes `memory-autogrow.max`, not `memory`.
A declined explicit-ceiling offer counts as answered too: raising `memory` alone cannot lift a pinned ceiling, so
neither the memory prompt nor the make-permanent prompt follows.
A growth that stays unpersisted is reconciled down on the next launch, which resolves a memory value
even when you never set one (the `--memory` default); only an explicitly empty `memory` reconciles
nothing, so then the larger live value lasts until the VM is recreated or you set `memory`.

`--serve-only` supervises too and runs the same memory check when the serve exits. That check scans the guest log for
an out-of-memory kill, but does not make the witnessed-headroom repair offer an abnormal attach makes, so without a
logged kill or a pending hit it offers no repair for memory pressure.

The launcher also checks the VM's disks after every session through the bundled guest helper, so the base image needs
no `df`. It checks the root disk (`disk-size`), the `/workspace` write quota (`workspace-quota`) and `/tmp`
(`tmp-size`). A pre-helper retained image skips this check until rebuilt. When one is short of space (less than 15 % of its size, at most 2 GiB, left
free; for `/workspace`, of the quota, since the repository's own files do not count against it), it offers to raise that setting by about half, rounded up to a whole GiB. A non-interactive session records the
hit and the next interactive launch offers it. The root disk grows live; a larger `/workspace` quota or `/tmp` rebuilds
the VM, keeping the home volume. `/tmp` lives in the VM's memory, so its size must be less than the `memory` limit (and defaults to `min(2 GiB, memory/2)`); a value larger than the boot memory is clamped to it, and a `/tmp` raise is offered only up to the largest whole GiB that is less than the `memory` limit (or `memory` minus 1 MiB when no whole GiB fits, i.e. memory under 1 GiB), so an accepted raise stays valid. A raise
larger than the free space on the host filesystem it draws on is still saved, with a warning. The same rules as for
`memory` apply to the config layer that is written and to a value set by a flag or environment variable.

## Per-slug configuration

Beyond the generic user-level config, you can provide config for a **specific project** at
`~/.config/agents-sandbox/<slug>/` (slug = the project's **repo** slug, derived from the origin remote URL, so
every clone of one remote shares this directory). It sits between the generic user-level config and the project-level
config in precedence; see [Precedence](#precedence) for the full order.

The directory carries the same file-based inputs as the generic user directory, at the same paths relative to it: the
config file (including its `home:` key), the `env`, `env.secret`, and `env.secret.yaml` environment and secret files, and
the per-agent config dirs (`<agent>/`). Launcher config, `home:` entries and hooks, agent config dirs, `env`, and
secret files all merge as generic user, project groups outer to inner, per-slug user, then project (see
[Shared project groups]({% link configuration/secrets.md %}#shared-project-groups)). Within each input's order,
later scopes override earlier ones per key, target, or file. For secret files, the scope order applies within each
format: an `env.secret.yaml` entry always overrides an `env.secret` entry for the same key, even from an earlier
scope (see [Precedence]({% link configuration/secrets.md %}#precedence)).

The config file supports the same formats/filenames as the generic user config (`config.yaml`, `config.yml`,
`config.json`, `config.jsonc`, `config.json5`).

Because the per-slug dir is keyed by the repo slug, it is shared by every clone of one remote. Run
`agents-sandbox config paths` to print the resolved layers, the concrete per-slug dir, and the repo slug.

## Environment variables

These files define environment variables passed to the sandbox, merged so later scopes win:

- `~/.config/agents-sandbox/env` — user-level, every project
- `<group>/.agents-sandbox/env` — project-group level, shared by projects under a directory group (see
  [Shared project groups]({% link configuration/secrets.md %}#shared-project-groups))
- `~/.config/agents-sandbox/<slug>/env` — per-project (repo-slug), shared by every clone
- `.agents-sandbox/env` — project-level, current project only

Format: one `KEY=value` per line. Comments (lines starting with `#`) and blank lines are ignored.

```shell
# .agents-sandbox/env
FOO=bar
DATABASE_URL=postgres://localhost/mydb
```

These are available to the agent and any child processes inside the sandbox.

Each value you set in these files wins over the host-derived defaults agents-sandbox applies to the sandbox environment:

- `TZ` — the host's time zone, taken from the host's `TZ` or the `/etc/localtime` symlink, so the sandbox's local time matches the host. The image must carry zoneinfo (`tzdata`); the managed base does, and a custom base without it stays on UTC.
- `LANG` — `C.UTF-8` when the host locale is UTF-8, so text is handled as UTF-8. Left unset when the host is not UTF-8.
- `GIT_AUTHOR_*` / `GIT_COMMITTER_*` — the host's global git `user.name` and `user.email`, so commits the agent makes inside the sandbox are attributed to you. This default is skipped entirely when a config file's `home:` key provisions a git global config (`.gitconfig` or `.config/git/config`): provisioning one means you own the sandbox's git identity.

A host fact that cannot be resolved is left unset silently. The defaults are part of the sandbox environment, so a changed host fact is handled like any other environment change: normally applied live to future commands (with a daemon restart when one runs), or by recreating the VM when combined with a recreate-tier change or if the live update falls back.
