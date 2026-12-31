# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project adheres to
[Semantic Versioning](https://semver.org/spec/v2.0.0.html). Version tags use a `v` prefix (e.g. `v0.1.0`); the `version`
command reports the bare version (e.g. `0.1.0`).

This file is assembled at release time from the fragment files in `changelog.d/`; add entries there,
not here.

## [Unreleased]

## [0.8.4] - 2026-12-31

### Changed

- A configuration that makes the launcher provision files at or beneath a configured bind mount now stops the run with an actionable error instead of writing into the host directory (#1572).

### Fixed

- Provisioning no longer writes into, or deletes from, `/workspace` or a bind mount through a symlink in the VM home: a write stops the start and names the symlink, a cleanup is skipped, and the `/workspace` conflict error names the mount target. A provisioning check that gets no answer (a refused or failing helper call, or an unparsable reply) now stops the start instead of warning and continuing, and a VM started by an older launcher must be recreated (#1572).
- A project VM recreate now re-checks attached clients under the project lock and defers rather than destroying a VM another client attached to after planning; the home-volume action runs only after that check, so the deferred recreate retries on the next launch with home state untouched (#1578).
- A launch that connects to an existing project VM keeps it alive from `ensure-vm` through `setup-sandbox` to the attach or serve-only handoff, so it no longer idles out between connecting and attaching; if it expires between connect and first touch, startup retries once and reports it started the VM (#838).
- With `provision-host-config: true` and config snippets in any scope (including a project snippet alone, or one written by a first-run import), host files of the agent's config-file family are no longer copied into the VM — `opencode.json` for opencode2 and `config.yaml` for oh-my-pi; move settings you still need into a snippet. `config provision --target` no longer deletes config files of your own home when the target reaches it, and `config agent` lists the files left out as `skipped` (#1446).
- A restart of the agent daemon waits for the old job to exit before relaunching, so a config change on a running VM no longer fails to attach with `ECONNREFUSED` (#1506).
- Keep launcher tool binaries root-owned in runner images for agents that write into their own installation (Hermes), handing only the agent's writable subtrees to `dev` (#1395).
- Lock launch secret reads against in-flight seed and learn writes so a same-slug launch cannot start a VM with a rolled-back secret (#1349).
- Preserve competing edits to `env.secret.yaml` by refusing conditional secret-file writes and removals with a conflict report instead of overwriting them (#1349).
- A first-run import with `experimental.strict-config-transfer` that fails no longer overwrites your edit of the per-repository `env.secret.yaml` made during the import when it detects the change before rolling back; it leaves the file as it is and tells you to reconcile it. An edit made after that check can still be overwritten, and the import replaces an entry of yours that has the same name as a secret it writes (#1349).
- `config harden` moves a project secret to the per-slug scope even when an agent config references its custom `placeholder`; a rewritten secret whose source dropped its custom `placeholder` gets the default (#1262).
- The strict config transfer, the home read-back and the instruction-file seed now treat a curl basic-auth pair (`curl -u user:password`, `--user`, `-U`, `--proxy-user`) and a scheme-less `user:password@host` pair as a credential, so neither is copied; a placeholder clears a credential flag's value only as the whole value, so `--api-key ${KEY}hunter2` is refused (#1248).
- Provisioning leaves agent config cleanup paths covered by configured bind mounts untouched (#1538).
- `image prune` and `prune` no longer let microsandbox's image-data sweep remove a kept runner image, such as a recently built one with no project VM; the sweep waits until a project VM holds every kept image. A kept reference reloaded under the same name after its VM was created can still be removed; the image the VM pinned survives (#1201).
- A runner-image build that fails copying a blob of its imported registry cache (`httpReadSeeker`) runs once more without the import instead of failing (#1391).
- The opencode (v1) runner image builds again, installing opencode from its GitHub release instead of the `opencode.ai/install` installer, which no longer serves 1.x versions (#1238).
- `--worktree` with opencode2 now shows why the daemon refused to create a worktree instead of only `HTTP status 400` (#1325).

## [0.8.3] - 2026-12-19

### Changed

- Upgraded microsandbox to 0.8.7, which fixes the host crash on a terminal resize during attach (#1120) and other
  lifecycle issues, refreshed the Go dependency graph, and updated the pinned non-Go tools and docs recipe examples
  (#1260).

### Fixed

- Runner image cache refresh now re-imports only cached entries whose manifests lack local-archive provenance, so a
  microsandbox runtime update with already-current runner images no longer reloads them (#1266).

## [0.8.2] - 2026-12-19

### Changed

- Secret placeholders are no longer blocked. Every secret forwards its placeholder unchanged to hosts it does not
  substitute for, so a placeholder quoted into an agent transcript (an `env` dump, for example) no longer makes every
  later model request fail; substitution for an allowed host is unchanged. The new passthrough changes the secret
  fingerprint, so the next run recreates the project VM once (#1208).
- **Breaking:** a plain-HTTP request to an allowed host now carries the secret placeholder forward unsubstituted
  instead of failing with `Request blocked by secret policy`, so the upstream receives `$MSB_<NAME>` rather than the
  credential (#1208).

### Deprecated

- `secrets.common.allow-placeholder-for` is deprecated and no longer has an effect: every secret forwards its
  placeholder unchanged wherever the proxy does not substitute the real value. The key still resolves and warns once
  per run, and it is eligible for removal in 0.10.0 (#1208).

## [0.8.1] - 2026-12-17

### Fixed

- `prune --purge`, `sandbox remove`, and `sandbox stop`/`kill` no longer destroy a project VM that another session is creating or starting: the purge takes every planned project's project-VM lock before it deletes anything (without `--force` an in-use sandbox refuses the purge and deletes nothing; `--force` waits for the lock), a VM whose destroy fails stops the purge before its volumes and state, `sandbox remove` takes the lock after its confirmation and re-checks the VM's status under it, and `stop`/`kill` fail with a retry hint while the lock is held. The purge also locks the keys of planned VMs whose sandbox is already gone, takes each key's home lock before its project-VM lock, refuses a sandbox whose ID differs from the plan or a project sandbox that appeared since, and its lock refusal names `--force` only where waiting helps; `sandbox remove` derives its lock key from the sandbox's labels, refuses a VM replaced under the same name during confirmation, and stops under `--force` give up after 30 seconds instead of holding the lock (#1181).
- Prune no longer destroys a project VM that another session is creating or starting: it takes the project-VM lock without waiting, skips a VM in use, and re-checks its status before removing it (#1103).
- `image prune` no longer removes the runner image of a stale, stopped VM it leaves in place, so it agrees with `prune`, which reclaims that image together with the VM. Both commands also keep, from the launcher's removals, every image of a project-and-agent key whose kept VM's image reference cannot be read (#1183).
- Docker images are reclaimed one by one instead of with a daemon-wide prune, so a concurrent run can no longer fail an image export with a lost containerd lease (#1167).
- A project VM this run booted now runs its startup hooks and starts Docker and the agent daemon fresh, instead of taking a daemon restart that was decided while the VM was still running and skipping both (#1182).

## [0.8.0] - 2026-12-12

### Added

- Opt-in mid-session memory auto-grow: with `memory-autogrow.enabled`, the launcher raises a running sandbox's live
  memory limit in 5% steps when the guest nears its limit, up to 50% above the memory the run applied (rounded up to a
  whole GiB) or an explicit `memory-autogrow.max`, capped at the VM's boot maximum, and offers to make a successful raise
  permanent after the session. Off by default (#965).
- The host's time zone, a UTF-8 locale, and the host git commit identity now default into every sandbox, so the guest's
  `date`, text handling, and commits match the host. A value in a config `env` file still wins; a provisioned git config
  disables the identity default.
- The `network:` block configures an outbound egress proxy: `network.proxy.protocol` and `network.proxy.address` select
  `http-connect`, `socks5`, or `socks4`, and `network.proxy.username` with `network.proxy.password-env` carry the
  credentials (SOCKS4 takes none). `--proxy protocol://host:port` overrides the block for one run. The runtime dials the
  proxy on the host, so the proxy address needs no `egress-allow` entry, and a change recreates the VM.
- The `network:` block exposes microsandbox's TLS-interception controls: `network.intercept-tls` (`auto`, `on`, `off`)
  selects interception, `network.tls-bypass` lists hosts that are not intercepted, and `network.disable-strict` turns off
  the runtime's strict-hostname mode so a bypassed-and-allowlisted host is reachable. All three are creation-only and part
  of the network fingerprint. A new recipe shows how to make an in-VM `docker build` or `docker run` container trust the
  interception CA.
- Learn mode is experimental and off by default. Enable it with `AGENTS_SANDBOX_EXPERIMENTAL_LEARN_MODE=true` or
  `experimental.learn-mode: true`. While it is off, `run --learn` (including `--dry-run --learn`) and `config learn`
  refuse, naming the toggle, and no first-run learning menu is shown — a fresh run proceeds with defaults. `config harden`
  is available without the toggle.
- `config harden` audits your effective configuration and applies the risky parts without starting a sandbox: it moves a
  static secret committed in the project scope to the per-slug user scope, narrows an over-broad network posture or secret
  scope, drops a wildcard egress entry, fixes an overly broad `env.secret.yaml` mode, turns off host-config provisioning,
  and moves a secret left inline in a managed agent config into `env.secret.yaml`. It is re-runnable, and writes nothing
  non-interactively or under `--dry-run`.
- `nested-virt` (`--nested-virt`, `AGENTS_SANDBOX_NESTED_VIRT`) enables guest KVM, so the project VM can run its own VMs.
  It is applied at creation; enabling it on an existing VM takes effect at the next recreate, and turning it off on a VM
  created with it triggers a recreation.
- `max-lifetime` bounds a project VM's uptime since its last start (a positive whole number of seconds, for example
  `"7d"`; unset is unlimited). It is applied at creation like `auto-stop-timeout`, so a change takes effect on the next
  creation, and it caps a sandbox that is still busy, unlike the idle timeout.
- `sandbox copy` (`cp`) transfers one file between the host and the current checkout's running project VM, in either
  direction (`vm:` marks the guest operand).
- `docker-ready-timeout` and `daemon-ready-timeout` (with `--docker-ready-timeout` / `--daemon-ready-timeout` and
  `AGENTS_SANDBOX_DOCKER_READY_TIMEOUT` / `AGENTS_SANDBOX_DAEMON_READY_TIMEOUT`) override the readiness timeouts for the
  in-VM Docker engine and the agent serve daemon, so a slow host such as a nested KVM guest can give a VM start a larger
  budget. Defaults stay 30s and 60s; `0` uses the default and a negative value is rejected.
- `notify.on-done-subagents-running` and `notify.on-done-commands-running` (both default false) let a done notification
  fire while a subagent or a background command is still running, with the reason appended to the notification title
  (#711).
- Added experimental agent profiles: [Kimi Code CLI](https://github.com/MoonshotAI/kimi-code) (`kimi-code`),
  [Qwen Code](https://github.com/QwenLM/qwen-code) (`qwen-code`), [Goose](https://github.com/aaif-goose/goose) (`goose`),
  xAI's [Grok Build](https://x.ai/cli) (`grok-build`), and Mistral's
  [Vibe](https://github.com/mistralai/mistral-vibe) (`mistral-vibe`). Each installs from its vendor's verified release or
  registry, merges a `config*` snippet, copies a credential-free host-config drop-in, and checks upgrades through the
  agent's release channel.
- After a `claude-code` or `codex` session, agents-sandbox prints the host command that continues it inside the sandbox,
  with the run's launcher flags, since the agents' own resume commands only work inside the VM (#1131).

### Changed

- `claude-code`, `codex`, and `pi` are now tested agents and no longer print the experimental notice (#783).
- Upgraded the microsandbox runtime and Go SDK to 0.8.5, which refreshes host DNS after a network change, fixes
  executing a binary from the `/workspace` bind mount, prevents exec stalls during continuous output, opens the guest
  `/dev/kvm` to non-root users, and ends a stopped sandbox's metrics stream cleanly. A downgrade to 0.8.4 or earlier is
  refused once a secret has been written after the upgrade (#1111).
- The microsandbox SDK is now v0.8 and the sandbox/volume adapter uses its unified resource API. The launcher-owned seam
  and live-VM read-back are unchanged (#906).
- Literal secrets are staged into a host secret store. The launcher uses the owner-private file backend under its
  microsandbox home, so headless hosts and containers work, and `MSB_SECRET_STORE=keyring` opts into the OS keyring
  (#1111).
- Settings an agent saves in its own main config — a model chosen with `/model`, folder trust, a telemetry answer — now
  survive the next run and a second attach. The launcher resets only the keys it writes from your snippets or the drop-in
  copy and leaves the agent's other keys alone.
- Codex no longer warns about embedded mode or asks whether to trust `/workspace`. The launcher defaults (update check
  off, full-access sandbox, trusted `/workspace`) live in `/etc/codex/config.toml`, codex's lowest config layer, so your
  codex config, a repository's `.codex/` config, and a `default_permissions` profile can override them. Codex must be
  0.156.0 or later.
- The `claude-code` and `codex` drop-in now also copies the agent's instructions and skills (`CLAUDE.md`, `commands/`,
  `agents/`, `skills/`; `AGENTS.md`, `AGENTS.override.md`, `skills/`).
- An image change no longer asks what to do with the home volume: `home-volume.on-image-change` answers it (`keep` by
  default; also `migrate` or `reset`), and `ask` brings the dialog back.
- A custom base that provides only a POSIX shell now works: `run`, `shell`, and the volume-edit session start the `dev`
  user's login shell from `/etc/passwd` instead of a hardcoded `/bin/bash`, and the resolved shell is remembered per
  runner-image digest. The login-shell check runs in a separate sandbox with no volume mounted, so a login profile
  cannot modify the volume before the session (#263).
- A custom base no longer needs `cp`, `mv`, `find`, `pkill`, `env`, or `git`: fresh home volumes are prefilled with
  `tar`, agent state is renamed through the sandbox filesystem, and `--worktree --base` is validated on the host,
  including upstream, reflog, and detached selectors. A custom base still needs `tar` (#1009).
- Live CPU and memory changes to a reused project VM are now confirmed against the guest, reporting whether the change
  applied, was refused, or did not converge instead of assuming it took effect (#917).
- Startup auto-prune and the one-time runtime notice now run behind the session and report after it closes (#215).
- `build` now honors `image-cache-from`/`image-cache-to` (and `AGENTS_SANDBOX_IMAGE_CACHE_FROM`/`_TO`) the way `run`
  does, so a runner-image prebuild can restore and export a BuildKit cache (#988).
- The unknown-agent error lists only the advertised profiles, so the deprecated `opencode` (v1) profile is hidden from it
  while staying selectable (#1042).
- Removed the opencode2 pre-GA beta version comparison: a cached `0.0.0-beta-<build>` latest is re-resolved, and a
  freshly fetched one is ignored until the next run, so upgrades from state recorded before opencode 2's GA still work
  (#1042).
- Supported upgrade paths are the current minor and the two preceding minors: at 0.8 that is 0.6, 0.7, and 0.8, so an
  install on 0.5 or earlier must run 0.6 once before upgrading. The retired `upgrade.json` and `updater.yaml` state folds
  are removed; with `upgrade.mode: auto` or `auto-exit`, run 0.6 first or switch to `notify` before a direct jump from
  0.5 (#1047).
- Removed the deprecated `--dind` flag, `dind` config key, and `AGENTS_SANDBOX_DIND` variable (use `--docker`, `docker`,
  and `AGENTS_SANDBOX_DOCKER`), the `OPENCODE_SANDBOX_*` environment-variable prefix (use `AGENTS_SANDBOX_*`), `sandbox
  list --names` (use `--quiet`/`-q`), the `prune --age`/`-a` alias (use `--older-than`), the `--rebuild` no-op on
  `volume migrate`, `reset`, and `edit`, and the `runner-base-dind`/`# agents-sandbox:dind` spellings (use
  `runner-base-docker` and `# agents-sandbox:docker`). A removed environment variable or config key now fails with a
  migration error naming its replacement, and a removed flag fails as an unknown flag; `stop` and `kill` are exempt so a
  running VM can still be stopped or killed (#1042).
- The module advertises `go 1.27.0`, its true minimum, so a user on Go 1.27.0 with `GOTOOLCHAIN=local` can build without
  fetching a patch toolchain.
- Internal: release binaries now carry a Sigstore provenance attestation, verified with `gh attestation verify <binary>
  -R inoio/agents-sandbox --signer-workflow inoio/agents-sandbox/.github/workflows/ci.yml`; the release build verifies
  the module and pins Zig's glibc target to 2.28, the floor the bundled FFI library sets, and the `race` and `deadcode`
  jobs now gate a release tag (#1079).
- The first run in a checkout now presents the project config as new configuration to approve, instead of saying it
  changed since a previous approval that never happened (#229).
- `df` now explains that LOGICAL SIZE is apparent file length, not on-disk use, so sparse disks are not misread as disk
  usage (#1141).
- Internal: the launcher state schema advanced to 6 (the guest login-shell cache), so an older launcher refuses a 0.8
  home and a downgrade to 0.7 is not supported (#263).

### Deprecated

- The `opencode` (v1) agent profile is deprecated in favour of `opencode2`. It stays selectable and prints a warning
  naming `opencode2`; it is hidden from the advertised lists and is eligible for removal in 0.9.0. See
  [Deprecations](https://inoio.github.io/agents-sandbox/deprecations.html).
- The `allow_any_host_dangerous` secret field is deprecated and eligible for removal in 0.10.0. While it is set, a secret
  with no `host`/`hosts` substitutes for every host; without it, a hostless secret is dropped with a warning. Declare the
  hosts explicitly and remove the field. `agents-sandbox config harden` performs that rewrite where it can and reports a
  secret it cannot rewrite (#1042).

### Docs

- The README, docs home page, and command reference now link to a new
  [alternatives](https://inoio.github.io/agents-sandbox/alternatives.html) page that compares agents-sandbox with other
  local agent sandboxes and runtimes (#96), and name the most-used agents with a link to the full list instead of
  enumerating every profile.
- The troubleshooting docs explain the `catalog ancestor ... permits path substitution` error — a group- or
  other-writable ancestor of the launcher's private runtime home (`~/.local/share/agents-sandbox/msb`) — and how to fix
  it (#716).
- The troubleshooting docs explain intermittent `Request blocked by network policy.` errors for an allowed host whose DNS
  answers rotate (such as GitHub Copilot on GitHub Enterprise), and the `BUN_CONFIG_DNS_TIME_TO_LIVE_SECONDS` workaround
  for Bun-based agents such as opencode2.
- Added two recipes: [Reuse Host Package Caches](https://inoio.github.io/agents-sandbox/recipes/host-package-caches.html)
  mounts the host Maven, Gradle, and npm download directories into the sandbox so builds reuse what the host already
  fetched, and [Reach Package
  Registries](https://inoio.github.io/agents-sandbox/recipes/package-registries.html) allows the registry hosts under a
  narrow network profile and authenticates to a private registry through the secret mechanism (#1094).

### Fixed

- Runner-image builds now trust the CA a TLS-intercepting environment publishes — the sandbox interception CA, or the
  host CA bundle a sandbox ships — in the tool stages, and the new `build-ca-certificates` config key adds your own CA
  files. `build` and `make test-msb` no longer fail with self-signed certificate errors. The installed trust store and
  CA-only env never reach the final image, and a project Dockerfile cannot pull a reserved tool stage into a project stage
  or build its final stage on one. A configured CA path must resolve outside the host directory bound at `/workspace`
  (#1005).
- Enabling nested virtualization on an existing VM now recreates it through the usual recreate prompt instead of taking
  effect only on a later manual recreate, and the launcher opens the guest KVM device to the sandbox user on every
  nested-virt boot (#921).
- Runner-image builds for the `opencode` (v1) profile resolve the newest opencode **1.x** release again. Upstream now
  publishes opencode 2.x from the same repository, so following the latest release handed the v1 installer a 2.x version
  it refuses.
- Cold starts provision faster: config files sharing a permission mode are chmodded with one exec per mode instead of one
  per file, and an unchanged runner image reuses the recorded agent version instead of re-running the agent's version
  command on every boot (#984).
- With `provision-host-config: true`, the drop-in copy no longer copies opencode's `service.json` — the password of an
  `opencode serve --service` on the host — into the VM. Every run removes `~/.config/opencode/service.json` from the VM
  home unless a `home:` entry or the config-dir mirror provides it (#992).
- Agent config snippets now keep the order of JSON object members in the VM. opencode reads a `permission` object's
  members as rules where the last match wins, so the previous key-sorted output could turn a deny rule into an allow
  (#1032).
- `--network` no longer clears the config-file-only network lists: the flag overrides only `network.profile`, so
  `network.egress-allow`, `network.egress-deny`, and `network.tls-bypass` survive it instead of being silently dropped.
- An exported `MSB_PATH` or `MSB_LIBKRUNFW_PATH`, set for a standalone `msb`, no longer makes the launcher boot VMs with
  that runtime instead of its own pinned one (#1035).
- The launcher picks the sandbox guest address pool from a range that avoids the host's own interface addresses, so a
  guest can no longer take a host address and refuse a connection to a host service locally (#1061).
- `--notify` and `AGENTS_SANDBOX_NOTIFY` now deliver notifications when no `notify:` key is configured: `on-input`,
  `on-done`, and `on-error` default to on in that case too instead of leaving every notification dropped.
- A done notification for an `opencode2` session no longer fires while a subagent or a background command it spawned is
  still running, and notification titles now share the `agents-sandbox:` prefix and name the session as
  `in session '<title>'` for both opencode versions (#711).
- git works inside the sandbox on a checkout whose worktrees record relative paths, as the bare-worktrees recipe sets up:
  the default runner image installs git from trixie-backports, because trixie's git 2.47 refused such a repository with
  `unknown repository extension found: relativeworktrees` (#1066).
- A transient agent-daemon 503 while it is still loading no longer fails `agents-sandbox run --worktree` (#1071).
- Image builds forward the launcher's `HTTP_PROXY`/`HTTPS_PROXY`/`FTP_PROXY`/`NO_PROXY`/`ALL_PROXY` settings to the
  engine as build args, so a build behind an HTTP proxy reaches its package mirrors (#1088).
- `volume edit` asks you to confirm recording the replacement after a clean exit, so a login shell that exits 0 during
  startup cannot silently replace the home volume or remove the source with `--rm`. `--yes` answers that confirmation,
  and a non-dry-run edit refuses to start without an interactive terminal (#1046).
- An `env.secret.yaml` that cannot be parsed now stops `run`, `shell`, and their `--dry-run` previews with an error
  naming the file, before a legacy VM is replaced, instead of a warning that scrolled away (#1129).
- The first run on a fresh install no longer announces a runner image cache refresh for a microsandbox update when
  there is no runner image to refresh (#1130).
- A `home:` `hook: startup` script runs through the interactive attach when the launcher's stdin and stdout are both
  terminals, so it can prompt for a password or MFA again; without a terminal it still runs without input (#629).
- The project config trust gate no longer re-asks about the whole `.agents-sandbox` layer when the checkout is reached
  through a symlinked path: the projection and the read guard resolve symlinks the same way the checkout slug does, so an
  approval survives a different path spelling (#715).
- The trust warning for an unapproved project config names each file once; `config.yaml` was listed twice when it held
  both launcher settings and a `home:` entry (#844).
- A changed agent config for an agent that runs no server (such as codex, claude-code, or pi) no longer asks to "restart
  the server" when another client is attached; the change is named in one line and is written for the agent's next start
  (#850).
- Physical host memory detection on macOS no longer limits sandbox VMs to 512 MiB regardless of the configured memory
  allocation, and a host whose installed memory cannot be read no longer limits the VM to 0 MiB (#896, #904).
- The memory-limit raise after an OOM is now offered in the session that hits it on runtimes that report no live
  metrics: the offer falls back to the memory the run applied, and the post-attach offers build on the limits the run
  applied, so a raise accepted while planning is not overwritten by the stale configured value (#830).
- When the project VM is stopped, killed, or crashes during a session, agents-sandbox now says so and how to recover,
  instead of reporting a closed agent connection (#901).
- `stop`, `kill`, `build`, and the `volume` commands now act on the configured agent (the `agent` key or
  `AGENTS_SANDBOX_AGENT`) when `--agent` is not passed, as `run` does, instead of always using opencode2 (#902).
- A `prune` in which some backings could not be reclaimed is no longer presented as a clean, complete prune: the command
  names each failed backing, notes a truncated listing, and carries the entries in `--format json` (#933).
- A launcher upgraded across a microsandbox runtime line now refreshes the runner-image cache once on the next
  sandbox-creating command, so locally built runner images resolve instead of failing a sandbox create with a Docker Hub
  `registry error: Not authorized` (#966).
- opencode2: the launcher now gives the server up to 15 seconds to load the working directory's config before the TUI
  starts, so a prompt sent right after startup no longer runs on opencode's built-in default model
  (`opencode/big-pickle`) instead of the configured one (#975).
- The `pi` drop-in copy no longer copies credentials into the VM: it copies only the credential-free files in
  `~/.pi/agent`, and `auth.json`, `models.json`, `mcp.json`, `mcp-auth.json`, and sessions stay on the host. Copies made
  by earlier versions stay in an existing home volume until you delete them (#750).
- An unpinned `goose` build no longer fails while GitHub's latest release lacks its Linux CLI archives: the version
  resolves to the newest stable release that lists the Linux assets (#773), and the profile's update note no longer
  claims a `goose update` command the installed release lacks.
- Claude Code no longer asks whether you trust `/workspace` on its first start: agents-sandbox sets the trust in
  `~/.claude.json` when it is missing and keeps an explicit value and the rest of that file.
- The microsandbox SDK is updated to v0.7.16, which revalidates an allow rule's SNI DNS binding on reconnect. This fixes
  intermittent `Request blocked by network policy.` errors when a client reuses a cached IP past the DNS answer's TTL,
  notably Bun-based harnesses such as opencode2 (upstream superradcompany/microsandbox#2078, #717).

## [0.7.0] - 2026-11-14

### Added

- **Breaking** Project config is approved before it is used. agents-sandbox now asks before it uses a project's
  `.agents-sandbox/` — the config file, `env`, the secret files (each secret's destination, never its
  value), the agent config directories, the `Dockerfile`, and the files `home:` copies — and uses them
  only after you approve them for that checkout. Every file is re-checked against the approved bytes
  when it is used, so a run stops before it starts the sandbox if one changed after approval and asks
  again next run; without a terminal the run refuses to start (`--yes` never approves), and other
  commands warn and run without the project config. Existing projects are asked once on their next run
  (#229).
- The sandbox detects a resource-limit hit and offers to raise it. A guest out-of-memory kill (with the
  metrics watcher's headroom as a fallback) offers to raise the persisted `memory`, written to the
  config layer that owns it and applied at once when offered at launch; a short root disk, `/workspace`
  quota, or `/tmp` likewise offers to raise `disk-size`, `workspace-quota`, or `tmp-size`, and a larger
  `disk-size` grows the root disk without rebuilding the VM. A non-interactive run records the hit for
  the next interactive launch, an answered offer is not repeated, and on Linux a raise larger than the
  host's available memory is warned about (#544, #585).
- Links an agent opens inside the sandbox open in the host's browser. A shim in the runner image hands
  each link (`xdg-open`, `x-www-browser`, `sensible-browser`, `$BROWSER`) to the attached launcher
  through the home volume, so it works even with `network.profile: none`; the launcher opens only
  allowlisted schemes and refuses `file:` and loopback URLs. Browser logins that wait for a callback
  inside the sandbox (Claude Code, pi, opencode/opencode2) complete on the host: the launcher listens on
  the callback port on the host's loopback and replays the browser's callback inside the sandbox. On by
  default; turn it off with `open-links: false`, `AGENTS_SANDBOX_OPEN_LINKS=false`, or
  `--open-links=false`. A custom runner base must now provide `curl`, which the build verifies (#273).
- Opt-in VM port publishing: a `ports:` config key, an `AGENTS_SANDBOX_PORTS` env var, and a `--port/-p`
  flag on `run`/`shell` publish VM ports on the host loopback (`<port>` or `<host>:<guest>`, TCP only).
  Nothing is published by default; like `network:`, published ports are baked in at VM creation and
  changing them recreates the VM (#485).
- Three new agent profiles, and the rest marked experimental. Hermes Agent (`--agent hermes`) installs
  through its official installer at the pinned release tag and keeps user state in `$HERMES_HOME` while
  linking its tool store, caches, and dependency environments from the image, so a fresh home volume
  starts without reinstalling; codex (`--agent codex`) runs OpenAI's Codex CLI with its own command
  sandbox off (the VM isolates it) and reads `~/.codex/config.toml`; and the experimental oh-my-pi
  (`omp`) installs from its checksum-verified GitHub release. Every built-in agent except `opencode` and
  `opencode2` is now marked experimental with a selection notice and a capability matrix in the docs
  (#107, #471, #472).
- Config snippets: TOML snippets (`.toml`) are merged, and an agent whose config file is TOML gets its
  merged config written as TOML; codex merges `config*.toml` from its `codex/` dir into
  `~/.codex/config.toml` (#107).
- `env.secret.yaml` accepts a per-secret `header_fields` list, scoping placeholder substitution to the
  named request headers and closing the reflected-header exfiltration path (#150).
- A config-file-only `secrets.common.allow-placeholder-for` lists hosts that may receive any secret's
  placeholder unchanged — for an LLM endpoint that sees placeholders in the request body — instead of
  the proxy blocking the request (#484).
- Per-slug user config (`~/.config/agents-sandbox/<slug>/`) now contributes env files, secret files,
  `home:` sources, and agent config dirs, not only its launcher config file, and merges between the
  generic user config and the project config (#578).
- `sandbox compact [name]` merges the sealed copy-on-write disk layers of project VMs (`--dry-run`,
  `--disk`, `--root-only`, `--layers N`, `--format json`), opt-in only and never on the prune path;
  named volumes such as the home volume are not compacted (#157).
- `run`/`shell` accept `--no-rebuild`: reuse the project's existing runner image even when its inputs
  changed (project Dockerfile, agent version, base image, …) and skip the agent upgrade check. A missing
  image is still built (#470).
- `run`/`shell` warn when `~/.config/opencode/package.json` declares dependencies that never reach the
  sandbox, so local opencode plugins importing them no longer fail silently; a new recipe installs them
  with a startup hook (#288).
- `state repair` quarantines a corrupt launcher-global `state.yaml` by renaming it to
  `state.yaml.corrupt-<timestamp>`, so update checks, the runtime migration, and identity adoption are no
  longer blocked until manual deletion. State files also carry a `schema:` version, and a version refuses
  to change a state file written by a newer version instead of erasing fields it does not know (#332,
  #337).
- `prune` (and its `storage prune` alias) reclaims unused runtime RAM — the published branch/snapshot
  memory backings — as a fourth phase under the same `--older-than` threshold and surfaces the native
  image-prune report: the images it skipped because a live sandbox holds them and the bytes it
  reclaimed. Byte counts the runtime cannot measure render as unknown (`-`, `null`), never `0` (#156).

### Changed

- **Breaking** The in-sandbox Docker engine now runs rootless, as `dev` instead of root with `dev` in the `docker`
  group. A container can no longer gain root inside the sandbox: mounting `/` does not expose root-only
  files, and `--privileged` stays inside the engine's user namespace. `docker` and `/var/run/docker.sock`
  keep working, but `dev` is no longer in a `docker` group, and per-container `--memory`/`--cpus` limits
  and Docker-in-a-container stop working. The engine keeps its data in `/var/lib/agents-sandbox/docker`;
  images, containers, and named volumes from the previous root engine are not carried over, and a custom
  base that enables Docker must now provide `uidmap`, `slirp4netns`, and `iproute2` (the build names any
  missing). It runs on `fuse-overlayfs`, falling back to `vfs` (#487, #489).
- **Breaking** Prune can no longer destroy agent state. Auto-prune and batch `prune` reclaim only artifacts with no
  user data behind them — stale VMs, runner images, dangling Docker images, runtime RAM, and stale
  internal state — and never remove a home volume. Batch `prune` instead lists retired projects and
  points at the new `prune --purge [<slug>|<slug>-<agent>]` (and `sandbox remove --purge`) to remove a
  project's VMs, home volumes, runner images, state, and claims in one confirmed pass; a home volume is
  removed only when the target owns it, re-derived under the root lock, so purging a legacy slug never
  deletes another checkout's saved home. `volume prune` removes only volumes no state references (#593).
- The runner image builds with BuildKit when the engine advertises an embedded builder, with the classic
  builder otherwise, and honors `image-cache-from`/`image-cache-to` to import from and export to a cache
  backend. CI's docker-build job restores a shared cache that only a push to `main` writes, and it is now
  a required check on every code-affecting PR; the cache moved to GHCR (`type=registry`) so it is not
  evicted by the repository's 10 GB Actions cache budget, with the write permission confined to a
  separate `main`-push job (#597, #636).
- Config files are read and written through one core and one YAML library. `internal/configdecode` is
  shared by the launcher, the home manifest, and the agent-snippet loaders, so a file one loader accepts
  cannot be rejected or parsed differently by another; a `.json` config now also accepts `//` comments
  and trailing commas, and the launcher config is parsed with the same `go.yaml.in/yaml/v4` it writes
  with. Config edits go through `oneyaml.dev/go`, which preserves every untouched byte and comment and a
  replaced value's quote style, and every untrusted config, secret, and snippet read is capped at 16 MiB.
  `yaml/v4` quotes a value that starts with a tab instead of writing a block scalar it could not re-parse,
  and viper keeps its own read-only `yaml/v3` (#531, #588, #599).
- **Breaking** The launcher and managed runtime move to microsandbox v0.7.13. The runtime migrates its data on first
  use, so older agents-sandbox releases can no longer use it afterwards (#575).
- VM size settings are validated as a contract: `memory` has a 128 MiB floor, `tmp-size` defaults to
  `min(2 GiB, memory/2)` and must be less than `memory`, and `disk-size`/`workspace-quota` must be
  positive — a zero, non-positive, or not-smaller-than-memory value is rejected with an error naming the
  key. `--tmp-size` now defaults to unset, so `run --memory 2G` (no `--tmp-size`) mounts a 1 GiB `/tmp`
  instead of failing validation (#606, #620).
- Runner image: the agent tool tree is handed to `dev` at copy time (`COPY --chown=dev:dev`) with a `dev`
  group guaranteed for every base, and Hermes prunes its installer's build-only trees after install —
  roughly halving the Hermes image. The recommended base tools are updated: `lsof`, `strace`, `gnupg`,
  `openssl`, and Python's `venv`/`pip` are added, `net-tools` (use `ip`/`ss`) and `recode` (use `iconv`)
  are dropped (#490, #488, #668).
- A project Dockerfile now declares the Docker engine by content alone: a final-stage
  `# agents-sandbox:docker` marker or the managed `runner-base-docker` base enables it, and explicit
  `docker`/`dind` config, flags, or the matching env var override that in both directions. A marker
  swallowed by a line continuation (including under a file-level `# escape=`) is inert (#388, #500).
- Reconfiguring the project VM now shows what changed: with no other client attached the change is
  announced as a warning instead of an info line, and both the warning and the keep/quit prompt list each
  change — mount sources, network entries, published ports, the hosts a secret is sent to, environment
  variable names, changed agent config files, and old → new image and home volume. Values are never
  shown, and a sandbox from an earlier version shows `(previous value not recorded)` on its first change
  (#230).
- Attaching to an existing project VM now uses the runtime's connect-or-start, so concurrent runs
  converge on one VM boot without the launcher polling; a sandbox that takes the project VM's name while
  a run creates it is no longer replaced — the create fails and asks you to rerun (#159).
- A private-registry base now builds without a prior manual `docker pull`: the image build and the
  base-image pull send the registry credentials from the Docker CLI config (`auths`, `credsStore`,
  `credHelpers`), and an `unauthorized`/`denied` response points at the troubleshooting section (#646).
- GitHub release lookups for unpinned agent builds now authenticate with a `GH_TOKEN` or `GITHUB_TOKEN`
  from the environment when one is set, so resolving the latest agent version is no longer subject to the
  anonymous GitHub API rate limit; a rejected token falls back once to the anonymous lookup (#673).
- The launcher now warns, naming the file, when a config snippet cannot be read or parsed, instead of
  silently dropping its settings, and `config agent` reports each such snippet as an error (a warning at
  startup) and when no snippet could be merged (#644).
- `--worktree` is documented and warned about as a host-visible side effect: the guest worktree's
  registration is written into the bind-mounted host checkout's git dir with guest paths, so a host
  `git worktree prune` can orphan it (#662).
- The doctor's unreachable-engine message now names the container engine (Docker API) rather than only
  Docker, and its remedy hint lists the podman start and verify commands beside the Docker ones —
  including the `DOCKER_HOST` export the launcher needs to find podman's socket (#653).
- `--rebuild` now pulls the base image before building, so it picks up a newer published base; if the
  pull fails (for example offline) the build warns and uses the cached base (#348).
- Forwarded arguments are shell-quoted before they are joined into an agent's attach command. The
  launcher receives them already split by the host shell and the guest shell splits the joined line
  again, so an argument containing spaces (`run -- chat -q "explain this function"`) used to reach the
  agent as several words; `opencode`, `opencode2`, `pi`, `claude-code`, and `codex` share the quoting (#436).
- A first session no longer stays silent when the agent has no launcher config dir: `run` and `shell`
  print an info line naming the user and project dirs (`~/.config/agents-sandbox/<agent>/`,
  `.agents-sandbox/<agent>/`), and `config agent` marks each missing dir `(missing)` (#432).
- `stop --force` and `kill --force` now remove the persisted state of an already-stopped or never-started
  project VM. Previously they printed "already stopped" and left it in place; they now skip the stop or
  kill, remove the sandbox, and say so. `--dry-run` still removes nothing (#161).
- `--dry-run` and `--dry-run-vm` are modelled as one execution mode resolved at the session/CLI boundary,
  with `--dry-run` subsuming `--dry-run-vm`; `--dry-run` no longer prints the `dry-run-vm: auto-enabled`
  verbose line (#344).
- `run`/`shell` in a Docker-enabled sandbox now warn when the last client detaches with containers still
  running, so their loss to the idle stop is not a surprise (#467).
- The post-migration notice names old-runtime leftovers as such and prints a removal command per copied
  home volume when some volumes were not copied, instead of a path list without a command (#285).
- **Breaking** Removed the deprecated `--opencode-version` alias on `build`; use `--agent-version`. It was eligible
  for removal at 0.7.0 (#679).

### Docs

- A new Uninstalling guide removes sandboxes, home volumes, runner images, configuration, and the binary
  (#285).
- Troubleshooting now describes the network-policy `403` that denied HTTP(S) egress returns (#310), the
  project-config trust gate's decoded-projection comparison, that a resolved-but-denied destination
  closes at TCP only when TLS is not intercepted, the outside-worktree shared-git-dir mount refusals, and
  that secret placeholder substitution requires TLS (#667).
- The bare-worktrees recipe no longer claims a worktree outside its checkout is unsupported and warned
  about; it now says such a worktree runs as its own checkout and names the remaining limit (the
  checkout's shared git dir is not reachable inside the VM) (#435, #426).

### Fixed

- A bare repository cloned as `<name>.git` (no `.git` entry of its own) is now recognized as a bare
  checkout instead of a non-repo folder, so launching from its root uses the same origin-derived identity
  — state, VM, home volume — as the worktrees inside it; its previous path-keyed state is adopted (#433).
- Without an `origin` remote, a linked worktree inside its checkout now shares the checkout's repo slug,
  as documented, so both see the same config dir and project label (#434).
- Two sessions starting a new project at the same time no longer leak a home volume: the later session
  uses the volume the first recorded and removes its own, and a colliding name is retried with the next
  timestamp (#431).
- `--dry-run-vm` on a project without a home volume no longer creates the volume and records it without
  filling it from the image, which left `/home/dev` without the image's home contents for good; a
  `--dry-run-vm` run now creates no home volume and writes no state (#429).
- A linked worktree outside its checkout now mounts the checkout's shared git dir read-write at its host
  path, so git resolves the repository inside the VM; a relative path or a collision with a managed mount
  (`/home/dev`, `/workspace`, `/tmp`) warns instead of failing silently (#426).
- A `--dry-run` preview no longer installs the microsandbox runtime: the root preflight points the SDK at
  the private home without provisioning it, so an offline host shows the plan instead of aborting with
  `install msb runtime: …` (#424).
- `doctor` runs its own checks instead of provisioning the runtime in the root preflight, so a failed
  runtime install is reported as `msb runtime setup failed: …` with its troubleshooting link while the
  KVM and Docker checks still run (#423).
- Runner image: an updated base image and a change of the host user's UID/GID now both rebuild the
  image. The base recorded in the image's `org.agents-sandbox.base` label is compared with the local
  Docker cache (`base image updated`), and the UID/GID is recorded in a new
  `org.agents-sandbox.identity.user` label; a change builds once and never contacts a registry (#348,
  #355).
- Runner image: the microsandbox load decision now trusts only the content digest — a cached image that
  records no digest is reloaded instead of being matched by its `dockerfile-id` label — and a project's
  image variants no longer overwrite each other in the cache, so toggling `--docker` or any other content
  change reimports nothing after the first load (#351, #322).
- Runner image: `image remove` and `prune` no longer consider a manually loaded single-segment image in
  the private runtime home; ownership requires the parsed slug to embed the launcher's 14-character hash,
  matching `image list`, so the documented "never arbitrary cached images" boundary holds on every path
  (#350, #383).
- Runner image: a project Dockerfile whose stages alias each other (including `FROM 0 AS 0`) no longer
  makes the launcher spin forever resolving the final stage's base; and instructions are scanned
  case-insensitively, so a valid lowercase `from debian:trixie-slim` composes correctly, a CRLF line
  ending is trimmed, and a `RUN` heredoc body is not mistaken for a stage header (#346).
- Runner image: a failed build now reports the tail of the engine's build output, and a network/DNS
  package-download failure links the troubleshooting page instead of showing only apt's exit code; a
  failed base-image pull is reported as the classified "base image not found or not logged in" error
  (#637, #425).
- Runner image: the recorded agent-version baseline is kept in sync with the image's `agent-version`
  label, so an accepted agent upgrade no longer reverts on a later run, a `--agent-version` pin persists
  across unpinned runs, and a deleted baseline is re-recorded. `opencode2` now reports its installed
  version, so its baseline is recorded and reconciled like every other profile (#386).
- The auto-prune a `run`/`shell` runs at startup no longer reclaims the project's own cached image: a
  VM-less project's image survives while it is within the prune age, and a retaining invocation skips the
  runtime's native image prune, which runs only on an explicit `prune` (#290).
- Networking: a user `egress-deny` carve-out now takes precedence over the profile allow rules under
  `public`, `private`, and `host` (and the default), where it previously blocked nothing; the order is
  gateway DNS, `egress-deny`, profile allows, `egress-allow`. Profile `none` no longer lets the VM resolve
  arbitrary DNS names — only names an `egress-allow` entry matches resolve — closing an exfiltration
  channel through DNS query names. An existing VM is recreated once to bake in the corrected order
  (#231, #233).
- `run --serve-only` no longer aborts its own context when stdin is not an interactive terminal (CI,
  `< /dev/null`, a background job), and no longer prints a `Connect a client to:` URL for a port the VM
  does not serve (#387, #660).
- `run --serve-only` on a kept VM whose serve binding can only change on recreate now exits cleanly after
  warning that the agent server is unreachable, instead of taking a client lease, starting a VM keeper,
  and blocking — the deferred run held the VM past its idle timeout and its lease made the last-client
  reap a no-op, so the warning's own remedy could never be followed. It also prints the stop key that
  actually works: `Ctrl-D` when an interactive stdin is watched for EOF, `Ctrl-C` otherwise (#677).
- State: a completed state write is now durable — the atomic writer `fsync`s the temp file, renames it,
  then `fsync`s the destination and every directory it created — and writes no longer land in the process
  working directory when a state or config path does not resolve to an absolute root (an unset `$HOME`)
  (#336, #598).
- State: pruning a project's state no longer removes the project-VM creation lock (moved to the
  never-deleted `locks/` tree) and no longer races a concurrent `run` that minted a fresh home volume;
  the legacy identity migration takes the per-key home and VM locks for every key it moves; the upgrade
  check no longer holds the root lock across the release-endpoint request; and a `state.yaml` folded block
  scalar with a leading blank line keeps that newline (#330, #335, #333, #334).
- Home volume: a transient microsandbox lookup error while checking a project's recorded volume is no
  longer mistaken for the volume being gone (resolution fails closed and recovers only on true
  volume-not-found); a failed prefill removes the freshly created volume; and a prefill whose state write
  fails surfaces the error and removes the uncommitted volume instead of continuing against an
  unrecorded one (#331, #427, #428).
- VM reconfiguration: an existing project VM whose config cannot be read now warns and forces a recreate
  instead of silently reusing a VM that may run the old image, env, or network; the per-project VM lock
  now also covers a recreate's teardown; and a config-change recreate destroys exactly the VM the
  decision was made for (#339, #397).
- Env and secrets: the host `env` and `env.secret`/`env.secret.yaml` files are read once per run instead
  of three times, so a malformed entry is warned about once and the fingerprints and baked env cannot
  disagree; a line without a variable name (`=value`) is skipped with a warning instead of failing VM
  creation; and merging the user and project secret-spec maps no longer mutates the first map (#342,
  #310, #352).
- Docker: the canonical `docker` setting now beats the deprecated `dind` alias whichever layer each came
  from, so `--dind` no longer overrides an explicit `docker` config key or `AGENTS_SANDBOX_DOCKER`; and
  `--docker` is no longer dropped on a flag-only run with no config file (#363).
- Self-update: the downloaded release binary is verified against the SHA-256 published in the release's
  `checksums.txt` before it replaces the running executable — a mismatched digest, a missing
  `checksums.txt`, or a missing/malformed entry aborts the install and leaves the running binary
  untouched — and `upgrade --channel stable` on a canary install now switches to the newest stable,
  older or not (#338, #286).
- Detached jobs: dockerd and the agent serve daemon are killed by a command-line identity marker
  (`AGENTS_SANDBOX_DETACHED_JOB=<helper>`) instead of their exact command line, so a release that changes
  a helper's flags no longer races a stale process for the socket or port (#343).
- An invalid agent config-dir name (empty, `.`, `..`, or containing a path separator) now returns an
  error naming the agent instead of panicking deep inside a path join; identity resolution reports a
  cwd or git directory it cannot resolve instead of hashing a fallback path (#366, #354).
- `build` and `run` now agree on `--agent-version` for a user-provided agent: like `run`, `build` ignores
  the pin and keeps the recorded version instead of replacing an agent the project supplies itself
  (#347).
- Config: the launcher-config loader and the home-manifest loader discover their `config.<ext>` file
  through one shared helper, so the two can no longer read different files from the same directory
  (#359).
- Volumes: `volume inspect`/`list` report a created volume's real kind, creation time, quota, and labels
  instead of zero values; `volume prune` reclaims a home volume whose VM is gone, aging it on the
  volume's own creation time, but never one an adoption claim owns; and `volume remove` prints a
  confirmation per removed volume (#196, #666).
- A project's first run no longer persists a `state.yaml` holding only config fingerprints with an empty
  `home_volume`, which made the next run resolve the empty volume name and either fail or warn (#430).
- Merging **migrate** when a project's runner image changes no longer fails on SELinux hosts with `cp:
  preserving permissions … Numerical result out of range`; the home volume is copied with `tar`, which a
  custom base must provide (#627).
- The `--notify <mode>` and `--open-links <bool>` space forms are parsed as flags on `run` instead of
  forwarded to the agent, with the value validated exactly like the `=` form; a plain word
  (`--notify fix the bug`) stays a positional argument (#659).
- A `home:` `hook: startup` script no longer fails with a terminal error when the launcher has
  no terminal; it runs without input (#664).
- The `--dns` flag and the resolved network policy are validated at options resolution and again before a
  recreate removes the running VM, so an invalid value is rejected by `--dry-run` before any VM work
  (#663).
- A missing `mounts:` source reports the configured path, not the first missing ancestor; a custom base
  that omits the rootless Docker prerequisites surfaces the named prerequisite as the leading line; and a
  private-registry base with no credentials points at the troubleshooting section (#665).
- Declining the `prune` confirmation returns the shared `termio.ErrCancelled` sentinel (detectable with
  `errors.Is`); a `--dry-run` on a project with a pending identity-adoption marker reports the volume it
  would reuse, not a fresh one; and attaching to a paused or draining VM names the status
  (`… status is "paused"`) instead of the sandbox (#529, #527, #540).
- The detach reaper holds the sandbox while a session retries below `auto-stop-max-session-retries` and
  releases it once the cap is reached, so a retrying session is no longer stopped early and one at or over
  the cap no longer holds it indefinitely (#555).
- Config provisioning hands the directories it created to the runtime user even when creating a deeper
  directory fails, so a failed startup no longer leaves root-owned directories in the home volume; a
  project config approval saved by an earlier version keeps matching, so an unchanged `.agents-sandbox`
  is not re-approved after upgrading; and a first run lists each project config file once per role, with
  the flat `config paths` warning no longer repeating a path (#557, #666).
- `shell` now runs the same startup stages as `run`: it auto-prunes stale VMs, home volumes, and runner
  images at startup (retaining the image it is about to use), and `shell --dry-run` skips the prerequisite
  check so it no longer installs the microsandbox runtime (#452).
- A live `--memory` decrease the runtime does not apply is reported as not applied instead of as applied,
  the resize is confirmed against the live limit, and a metrics read error or unknown limit is surfaced
  as unconfirmed (#661).

## [0.6.0] - 2026-10-25

### Added

- CI: a gated `integration-podman` job runs the runner-image build suite against a rootless podman endpoint (started
  in-job, with `DOCKER_HOST` pointed at its socket), so podman is an engine this project exercises rather than only
  documents. It is gated like the Docker `integration` job and opted into per PR with the `run-integration-podman`
  label.
- Runtime: on the first interactive `run`/`shell`, agents-sandbox offers once to copy legacy
  `~/.microsandbox/volumes/agents-sandbox-home-*` volumes into its private runtime home. The choice is mandatory. You can copy,
  start fresh/dismiss, or quit. Choice is tracked in a `migrations.runtime_home` entry in the launcher's root `state.yaml`
  (`~/.local/state/agents-sandbox/state.yaml`): a `copying` status with transient `copied`/`kept`/`excluded` lists,
  `completed`, or `dismissed`. While legacy volumes
  remain, non-interactive runs (including `--yes`) never copy and stop with a message to run one interactive session, so
  a project's recorded home volume is never overwritten before the copy happens. When a private volume already exists
  under a legacy name, the offer says so and lets you copy only the missing volumes (leaving the existing ones
  untouched) or dismiss, pointing at `volume remove` for manual cleanup.
- After the one-time migration, an interactive `run`/`shell` shows a one-time notice that agents-sandbox runs its own
  microsandbox runtime and a system-wide microsandbox is no longer required. It names which parts of `~/.microsandbox`
  are ours and safe to remove (with the commands) versus your own data, warns about any legacy volume that was not
  verifiably copied, is acknowledged with a keypress, and never deletes anything. A non-interactive session prints only
  a one-line pointer, the full notice still appears the next time you are interactive (#207).
- CLI: `volume inspect <name>`, `image inspect <ref>`, and `sandbox inspect <name>` show the full detail of a home
  volume, a cached runner image, or a project sandbox — identity, storage and image configuration, mounts, and
  resources. Each supports `--format json` and the global `-q`/`--quiet` (the identifier only). #165.
- CLI: `df` reports storage usage of the private runtime home by category — the categories microsandbox reports plus the
  host runtime install — mirroring `msb df`. `--verbose` adds per-object rows and host paths, `--format json` prints a
  structured report (unknown counters are `null`; items are always present), and the global `-q` prints category names
  only. The `storage` group aliases the commands as `storage df` and `storage prune`. #165.
- CLI: `image remove <ref>...` (`rm`) deletes cached runner images by reference and `sandbox remove <name>` (`rm`)
  removes a project sandbox. `image remove` accepts only `agents-sandbox/runner-*` references and refuses an in-use
  image unless `-f`/`--force` (naming the referencing projects); `sandbox remove` refuses a running sandbox unless
  `-f`/`--force` (which stops it first) and leaves the project's persisted state intact, so the recorded home volume
  survives. Both prompt unless the global `--yes` is set. #165.
- `volume remove <name>...` (alias `rm`) removes home volumes by name. It prompts for confirmation (pass `--yes` to skip
  it non-interactively) and refuses when a project's state still references the volume, unless `-f`/`--force` is given.
- CLI: `sandbox list`, `volume list`, and `image list` accept `--format json` (structured output on stdout) and the
  global `-q`/`--quiet` (identifiers only — sandbox and volume names, or image references) in addition to the default
  human table; the two are mutually exclusive.
- CLI: `prune` and the `image`/`volume`/`sandbox` `prune` subcommands accept `--format json` (a structured report on
  stdout) and `--older-than` (the canonical age flag, with human-duration syntax such as `7d` or `2w`).
- CLI: `config paths` prints the launcher-config layers in precedence order (each file layer's resolved path, flagged
  `(missing)` when absent) and the resolved repo slug, making the per-slug user config dir discoverable. The layer block
  goes to stdout; the guidance naming the committed project config and the generic user config goes to stderr and
  survives `--quiet`. #144.
- Runner image: the in-VM tools the selected agent's runtime needs are declared per agent and checked at build time. A
  daemon agent (`opencode`, `opencode2`) needs `curl`, `nohup`, and `pkill`; `pi` and `claude-code` need none. A custom
  base missing one now fails the build naming the tool, instead of the failure surfacing later as a daemon that never
  becomes healthy. The list lives in Go (`agent.GuestToolRequirer`), so it cannot drift from the launcher's in-guest
  commands; removing the `curl` requirement altogether is tracked as
  [#263](https://github.com/inoio/agents-sandbox/issues/263).
- Runner image: per-tool multistage composition, so the tool layers (CLI tools, Node, agent, and the optional Docker
  engine) cache independently of the user's Dockerfile body and of each other, and are reused across projects on one
  machine.
- Runner image: install microsandbox's application certificate trust helper as `/usr/local/bin/msb-trust`, for
  applications whose TLS trust is separate from the guest's system store. `msb-trust java` imports the interception CA
  into a JDK's `cacerts`, `msb-trust chrome` into Chrome/Chromium's NSS store, and `msb-trust all` configures every
  supported application whose tools are installed. `curl`, `git`, Python, Go, and Node already trust the CA through the
  system store. The script is vendored verbatim from microsandbox v0.7.8 (`data/msb-trust.LICENSE` records the source,
  the hash, and the re-sync command), its bytes participate in the runner image's content identity, and its Apache-2.0
  license ships at `/usr/share/licenses/msb-trust/LICENSE` (#152).
- Custom project Dockerfiles can place a `# agents-sandbox:docker` marker line in the final stage to control where the
  Docker install block is injected, for example to run `buildx`/`docker compose` setup after the engine is installed.
  Without the marker the block is appended after the Dockerfile body. The legacy `# agents-sandbox:dind` marker is
  still recognized.
- Runner image: the `agents-sandbox/runner-base-docker` base reference is recognized, alongside the deprecated
  `agents-sandbox/runner-base-dind`.
- `run` and `shell` now accept `--agent-version` to pin the agent version baked into the runner image, matching `build`.
- Verbose output now explains why the runner image is rebuilt on every rebuild path: the Docker build names the changed
  identity inputs (project Dockerfile, agent version, Docker-in-Docker) or `--rebuild`/a missing image, the microsandbox
  load reports whether the cached image is absent or stale, and a project sandbox recreate or daemon restart lists the
  config changes that triggered it.
- Verbose output for the agent serve daemon now explains why it is not healthy: each `Polling for daemon health` line
  carries the probe's exit code, parse error, or body, and a health timeout appends the runner's daemon log tail, so a
  daemon that never comes up can be diagnosed without leaving the session.
- Sessions started inside a git worktree now bind the enclosing checkout at `/workspace` and start the agent in that
  worktree, so bare checkouts whose worktrees live inside the checkout work host-and-VM-consistently. A worktree outside
  its checkout keeps the current behavior and warns.
- Notifications: notify now supports the `opencode2` agent (its v2 session event stream) in addition to `opencode`, and
  is skipped for subagent sessions — only top-level sessions notify.
- Self-upgrade: the new `upgrade.channel` setting (`stable` default, `canary`) lets an install opt into canary
  prereleases. The canary channel follows the newest release eligible for it — the newest canary prerelease, and then
  the real release once it ships — so testers roll forward automatically. `agents-sandbox upgrade` accepts a one-shot
  `--channel` override. Homebrew installs are unaffected. Set the channel back to `stable` to leave the canary line at
  the next release.
- Networking: the `network.profile` key (and `--network` / `AGENTS_SANDBOX_NETWORK_PROFILE`) now accepts a list, so the
  composable `public`, `private`, and `host` profiles can be combined, e.g. `profile: [public, host]` to let a VM reach
  both the internet and a service on the host such as a local MCP bridge. `none` remains a terminal, allowlist-only
  policy and cannot be combined with another profile. Existing single-profile configuration is unchanged (#289).

### Changed

- CI: coverage gating is now configured in-repo by a root `.codecov.yml` instead of Codecov's app settings. Project
  coverage may not drop by more than 0.1%, patch coverage must be 100% (matching the coverage contract in
  `.operator-shared/specs/testing/test-coverage.md`), the PR comment updates in place and only when coverage changes, and
  uncovered patch lines get inline annotations.
- Runner image: the tool-owned distro base is registry-qualified (`docker.io/library/debian:trixie-slim`) where the
  Dockerfile is rendered, so the build no longer depends on the engine's short-name resolution (a podman with an empty
  `unqualified-search-registries` rejected the bare name). The base-digest lookup resolves the same reference the
  rendered `FROM` declares, so the lookup and the build always name one image — a user's own base keeps the name the
  engine resolves. The recorded `org.agents-sandbox.base` label keeps the familiar spelling
  (`debian:trixie-slim@sha256:…`). The content identity changes, so the runner image rebuilds once.
- Runner image: a build that fails because the engine could not resolve an image name with no registry (podman without
  `unqualified-search-registries`) now says so and links to the
  [troubleshooting](https://inoio.github.io/agents-sandbox/troubleshooting.html#the-base-image-cannot-be-found) section
  naming both remedies, instead of reporting only the engine's error.
- The default agent is now `opencode2`. A bare `agents-sandbox` and every command whose `--agent` flag is left unset
  (`run`/`shell`, `build`, `build dockerfile`, `stop`, `kill`, `config agent`, and `volume` migrate/reset/edit) select
  `opencode2` instead of `opencode`; pass `--agent opencode` to keep using the v1 agent.
- Network: the default egress profile is now `public`, so a fresh sandbox reaches the internet (agent APIs, package
  registries) with no configuration — a first run no longer has an unreachable agent (#279). The allowlist-only `none`
  profile is unchanged and available explicitly, and any sandbox with no configured profile is recreated with the new
  default on its next run, as any network-policy change already triggers a recreate.
- **Breaking** Project identity is split by scope: a checkout-scoped slug (the resolved git common dir) keys the state
  directory, sandbox name, home volume, locks, and runner image tag, while a repo-scoped slug (the origin URL) keys the
  per-slug user config dir and the `org.agents-sandbox.project` grouping label. Two clones of one remote now get
  separate sandboxes and home volumes, sharing a runner image only best-effort through the build cache; a checkout and
  the worktrees inside it keep sharing everything; a worktree outside its checkout gets its own identity instead of
  being refused. The first post-upgrade run migrates automatically with a notice: it destroys the legacy origin-keyed
  sandbox of every agent whose state the move carries, then recursively merges the state directory onto the checkout
  slug without overwriting an existing file. A bare root also adopts its pre-split path-derived identity, so a
  bare-checkout user's saved home volume and per-slug config are not stranded, and a surviving legacy sandbox is
  adopted even when its state file was lost — its mounted home volume is recorded in the checkout state before the
  sandbox is destroyed, so the previous credentials and files are reused instead of a fresh volume being minted. A
  shared legacy volume is claimed under the legacy identity in the launcher-global root state, so a second clone cannot
  recover it. A `--dry-run` leaves the legacy layout in place. #144.
- Runtime: agents-sandbox now provisions and uses its own private microsandbox runtime home at
  `$XDG_DATA_HOME/agents-sandbox/msb` (default `~/.local/share/agents-sandbox/msb`), selected via `MSB_HOME` at startup
  and fully decoupled from any user-installed microsandbox. `~/.microsandbox` is never read or written by normal
  operation, no user-facing `msb` is installed or advertised, and the runtime version-mismatch recovery menu is retired.
  When the private home holds a runtime other than the SDK-pinned one (for example one left by a previous release),
  agents-sandbox silently reinstalls the pinned runtime instead of prompting. A project whose recorded home volume is
  absent from the private home starts a fresh one automatically, so existing users keep working without migrating.
- Runtime: runtime artifacts are now named without the vendor prefix. A project sandbox is `<checkout-slug>-<agent>`, a
  transient task sandbox `<checkout-slug>-<agent>-<nanos>` (labelled `org.agents-sandbox.task`), a home volume
  `<checkout-slug>-<agent>-<timestamp>`, and the microsandbox runner image reference `<checkout-slug>:<agent>-latest`;
  the Docker image tag keeps its `agents-sandbox/runner-` prefix so it stays distinguishable in the system Docker
  daemon. This keeps the private runtime home readable instead of repeating `agents-sandbox-` on every object. The
  change is backward compatible: artifacts created by an earlier version are still found and reused, so an upgrade never
  rebuilds a sandbox, reimports an image, or recreates a home volume, and only newly created artifacts use the
  prefix-free names. New sandboxes also carry their identity as labels (`org.agents-sandbox.type`, `.slug`, `.agent`),
  which is authoritative where the name shape is ambiguous; the name is the fallback for pre-label sandboxes. A
  leftover stopped task sandbox no longer counts as its project being stale, so it can no longer make the next
  auto-prune reclaim the live project's runner image or an unrecorded saved home volume.
- Runner image: `opencode`, `opencode2`, and `claude-code` images are now node-free. The `agents-sandbox-node` stage is
  emitted only for agents that need node (today only `pi`, an npm-installed node bundle), and opencode2 and
  `claude-code` install from their upstream native installers instead of npm. This cuts image size and cold-build time;
  version pinning, upgrade resolution, and `dockerfile-id` identity are unchanged (#133).
- Runner image: the node/agent/docker install stages now build on a tool-owned `agents-sandbox-toolbase`
  (`debian:trixie-slim` plus `curl`/`ca-certificates`/`tar`) instead of the user's base. A custom base no longer needs
  `curl` or `tar` inside the image, the tool layers cache across bases, and the Docker runtime-prerequisite check no
  longer requires `curl`/`tar`. Fixes #143.
- Runner image: a rebuild triggered by a stale image (changed Dockerfile, agent version, or base) reuses Docker's layer
  cache; only an explicit `--rebuild` bypasses it. An accepted agent upgrade is a version change, so it rebuilds the
  install layer while keeping earlier layers cached. `build dockerfile` gained `--agent-version` to render a pinned
  agent version in the preview.
- Runner image: each tool stage pins its version as an `ARG` default in the rendered Dockerfile (Node, agent, Docker),
  so a version bump changes the build content and reliably invalidates that stage's install layer. Previously only the
  agent version build arg carried the version, which could leave the agent layer cached — and the image on the old
  release — on builders that do not fold the build arg into the cache key.
- Runner image: `vfs` is now forced by adding `--storage-driver=vfs` to the dockerd start command inside the guest,
  instead of writing `/etc/docker/daemon.json` at image build time, so your edits to `daemon.json` are preserved.
- Runner image: the `dind` capability is renamed to `docker` — canonical `--docker` (on `build`, `run`, `shell`, and
  `build dockerfile`), the `docker` config key, and `AGENTS_SANDBOX_DOCKER`. The old spellings remain as deprecated
  aliases with lower precedence and a one-time warning, and the legacy `# agents-sandbox:dind` marker and a
  `FROM .../runner-base-dind` base still imply docker.
- Runner image: the dev user's login shell is now the first of `bash`, `zsh`, or `sh` found in the base image (falling
  back to `/bin/sh`), widening custom-base compatibility.
- CLI: `prune` and its `image`/`volume`/`sandbox` subcommands now ask for confirmation before removing anything,
  defaulting to no. Pass the global `--yes` to skip the prompt — required in non-interactive contexts, which otherwise
  fail fast rather than block; `--dry-run` only previews and never prompts.
- `--dry-run` is now a read-only preview. It reports the agent version (or that the version resolves at build time),
  whether the runner image would build (with the same reasons a real build logs) or be reused, and whether the home
  volume would be created or reused — without building the runner image, creating a home volume, writing project state,
  starting a sandbox, attaching, or making any network request (`shell --dry-run` still runs its prerequisite check
  first). The `volume migrate`/`reset`/`edit` `--dry-run` operations likewise no longer ensure the image.
- `--rebuild` on `run`/`shell` now only forces a clean rebuild; it no longer suppresses the agent upgrade check. A
  pinned `--agent-version` is ignored for a user-provided agent, matching the documented contract.
- Bare checkouts (a bare `.git` with worktrees inside it) now read project config — `.agents-sandbox/Dockerfile`,
  `config.yaml`, `env`, `env.secret`, home sources, and agent config — from the bare root next to `.git`, as the
  [bare-checkout recipe](https://inoio.github.io/agents-sandbox/recipes/bare-worktrees.html) intends. A
  `.agents-sandbox/` inside the launched worktree is ignored, with a warning naming it. Non-bare checkouts (including
  their subdirectories) and non-repo folders are unchanged.
- `opencode2` now reads its agent config from `~/.config/agents-sandbox/opencode2/` (and the project equivalent
  `.agents-sandbox/opencode2/`) instead of the shared `opencode` dir. While no `opencode2` dir exists it falls back to
  the old `opencode` dir — which the `opencode` agent also uses — and warns on every run while it does; creating the
  `opencode2` dir switches to it (copy, not move, if you also use `opencode`). The guest config path and host drop-in
  are unchanged (`~/.config/opencode/`).
- Upgrade prompt: the agent-upgrade offer on `run`/`shell` now names both the available release and the version
  currently baked into this project's image (for example `Upgrade opencode 1.0.0 → 2.0.0`), and reads the "current"
  version from this project's own state so it can never name another project's version. Upgrade checks are scoped by
  application: the check cadence and cached latest version live in the launcher's root `state.yaml`, while the current
  version, sources, and offered set live in each project's per-agent state. The legacy global `updater.yaml` is retired,
  folding its check cadence into the root state (#225). When no version is recorded yet, the baseline is recovered once
  from the existing image's `agent-version` label so the prompt still fires.
- Launcher environment variables now use the `AGENTS_SANDBOX_` prefix instead of the historical `OPENCODE_SANDBOX_`. The
  old prefix still works as a deprecated alias, resolving with lower precedence and printing a one-time warning, so
  existing setups keep working; migrate your configuration to `AGENTS_SANDBOX_*` (#120).
- Maintenance: bump Go module dependencies — go-git v5.19.3, go-billy v5.9.2, moby api v1.56.1, moby client v0.6.1,
  and the microsandbox Go SDK v0.7.7, plus transitive updates (ProtonMail go-crypto v1.5.2, OpenTelemetry v1.47.0,
  golang.org/x/crypto v0.57.0, golang.org/x/net v0.59.0, golang.org/x/text v0.42.0).
- Internal: launcher-global state now lives in one document, the root `state.yaml`, under an `updates:` namespace —
  `updates.launcher` (the retired `upgrade.json`, whose `last_check` is now `last_checked`) and `updates.agents` (agent
  update checks). The old top-level `agents:` key and `upgrade.json` fold in silently on first run (#141).
- Internal: every per-project `state.yaml` read-modify-write now serializes on a single host-only lock per
  `(slug, agent)`, so a volume operation and a concurrent upgrade or provenance write can no longer clobber each
  other's fields. State writes are one locked transaction per document (read → mutate → write), lock-free writers are
  no longer exported, and two failures that were previously warned-and-continued now surface as errors — a reconfig that
  cannot persist its new home volume, and `volume migrate`/`volume reset` whose final state write fails (which
  previously reported success).
- Internal: runtime setup now passes the private home explicitly via the SDK's `RuntimeConfig.Home`
  (`configpaths.MSBHome()`), so it no longer depends on `MSB_HOME` having been applied first; `MSB_HOME` still governs
  the FFI cache and non-setup SDK operations (#160).
- Doctor: a failing prerequisite check now prints the command that fixes it — start the Docker daemon, add your user to
  the `kvm` group, or download the right architecture — followed by a link to the matching troubleshooting section.
  The checks still run automatically before `run` and `shell`.

### Deprecated

- The `dind` capability is renamed to `docker`: `--dind` → `--docker`, the `dind` config key → `docker`, and
  `AGENTS_SANDBOX_DIND` → `AGENTS_SANDBOX_DOCKER`; the `agents-sandbox/runner-base-dind` base image is renamed to
  `agents-sandbox/runner-base-docker`, and the `# agents-sandbox:dind` marker to `# agents-sandbox:docker`. All old
  spellings still work with lower precedence and a one-time warning, and warn whenever the project Dockerfile is used to
  ensure the runner image. Removable at their 0.8.0 eligibility.
- The `OPENCODE_SANDBOX_*` environment-variable prefix is deprecated in favour of `AGENTS_SANDBOX_*`. The old prefix
  still works with lower precedence and a one-time warning (#120). Removable at its 0.8.0 eligibility.
- `sandbox list --names` is deprecated in favour of the global `-q`/`--quiet` (identifiers only). It is hidden and
  still honored, but warns when used. Removable at its 0.8.0 eligibility.
- `prune --age` (and its `-a` short form) is deprecated in favour of `--older-than`. It is hidden and still honored,
  but warns when used; setting both flags together is an error. Removable at its 0.8.0 eligibility.
- `--opencode-version` is deprecated in favour of `--agent-version`. It is hidden and still honored, but warns when
  used. Removable at its 0.7.0 eligibility.
- `volume migrate`/`reset`/`edit` `--rebuild` is restored as a hidden deprecated no-op that warns — the volume
  operations ensure the runner image but never force a clean rebuild. Run `agents-sandbox build` first to force one.
  Removable at its 0.8.0 eligibility.

### Docs

- A new [Upgrading to 0.6](https://inoio.github.io/agents-sandbox/install/upgrading.html) page documents the private
  runtime home, the legacy home-volume migration, the uninstall payoff for a system-wide microsandbox, and the 0.6
  renames (#208).
- A first-run tutorial walks from install to a first `run`, and a new `STYLEGUIDE.md` defines the
  documentation voice, structure, terminology, and formatting rules.
- The site is regrouped into six navigation sections and every page is rewritten to `STYLEGUIDE.md`, with the prune and
  home-volume explanations de-duplicated and the retired `docs/install.html` URL redirecting to the new Get started
  page.
- The [Deprecations](https://inoio.github.io/agents-sandbox/deprecations.html) page now states the full policy — the
  replacement always wins, renames are shimmed while only default-behaviour changes make a clean break, and a
  user-facing form is never removed without a deprecation cycle — and lists every deprecated flag, config key,
  environment variable, and project-Dockerfile spelling with its replacement and removal target (#205).
- SEO: a canonical URL, a published `sitemap.xml`, and a descriptive home-page title, site description, and
  link-preview title (`og:title`).
- The Get started flow no longer opens with a separate prerequisites page. The system requirements (platforms and
  Docker) and the `doctor` verification now live in Installation, whose last section points either to switching an
  existing agent or to a first sandbox; the tutorial starts directly at running an agent.
- Installation and [Troubleshooting](https://inoio.github.io/agents-sandbox/troubleshooting.html) now state the
  container-engine requirement as any engine that serves the Docker API, name the tested engines (Docker Engine, Docker
  Desktop, colima, podman), list other engines (Rancher Desktop, ...) as expected to work but untested, and cover the
  engines that have no Docker API and therefore do not work.

### Fixed

- Client leases: a client that attached while the reaper was counting active clients could be missed, so a sandbox
  could be reaped with a client still attached. A lease is created before it is flocked, and a count landing in that
  window unlinked the fresh file, leaving the client holding a flock on a file no later count could see. A count now
  treats an unlocked lease as live until it is older than a short grace window, removes an abandoned lease only while
  holding its own probe lock, and the acquirer re-checks after locking and retries when its file was unlinked first, so
  a mid-create lease is neither cleaned up nor lost (#298).
- Runner image: a custom Dockerfile that set `storage-driver` in `/etc/docker/daemon.json` (as the pre-0.6 runner wrote
  it) made dockerd refuse to start after vfs forcing moved to a `--storage-driver=vfs` flag: dockerd rejects a directive
  specified both as a flag and in the configuration file, even when both are `vfs`, so `run` failed with "dockerd did not
  become ready within 30s". The launcher now reads the image's `daemon.json` and omits the flag when it already sets
  `vfs`, and fails with a clear error when it sets any other driver, instead of the readiness timeout (#287).
- Worktrees: `--worktree` for `opencode2` ran its worktree commands through `jq` inside the guest, so a custom runner
  base without `jq` failed with `jq: command not found`. The launcher now parses the worktree API responses in Go, so
  the worktree path needs no `jq` (only `curl`). A malformed worktree list now fails the run for both `opencode` and
  `opencode2` instead of reading as "no worktrees" and silently creating a second worktree (#257).
- opencode2: the serve daemon no longer fails to become healthy. v2's `serve` enforces HTTP basic auth on every
  `/api/*` route and auto-generates a random password when `OPENCODE_SERVER_PASSWORD` is unset, so the launcher's
  unauthenticated health probe always returned 401 and `run`/`shell` polled until timeout. The runner image now bakes a
  fixed `OPENCODE_SERVER_PASSWORD` (v2 hardcodes the basic-auth username to `opencode`), and the health probe, worktree
  API calls, and in-VM attach client all use it. The probe now polls `/api/info` — v2's actual health endpoint — instead
  of `/api/health`, which matches no route, and the attach client passes the working directory as v2's positional
  argument instead of the removed `--dir` flag.
- opencode2: `--worktree` created worktrees through the v1 routes, which v2 does not serve, so a worktree session always
  failed with 404. It now resolves the project via `/api/location`, lists with `GET /api/worktree?projectID=`, and
  creates with `POST /api/worktree`. For both agents a `:<base>` ref is validated before a worktree is created, so an
  unresolvable ref fails without leaving an orphan worktree, the v2 requests are bounded in time and keep the daemon's
  HTTP error in the failure message, and for opencode2 the detached-HEAD hint is printed only when a worktree is
  created, not on reuse (#235).
- opencode2: version resolution now queries the opencode update API's `latest` channel
  (`https://opencode.ai/update/api/latest/cli/npm`), the same source the v2 installer uses, instead of the npm `beta`
  dist-tag of the deprecated `@opencode-ai/cli` package. That stale tag resolved to a version whose tarball ships
  `bin/opencode2`, which the v2 installer (expecting `bin/opencode`) could not install, failing the runner-image build.
- opencode2: the `--serve-only` banner now names the credential an external client needs (`opencode:opencode`). The
  previous opt-in `OPENCODE_SERVER_PASSWORD`/`OPENCODE_SERVER_USERNAME` guidance was valid only for opencode v1 and left
  the client unable to connect.
- Notifications: a second permission or form request inside one turn now notifies, even when both are asked back to
  back in a single step. After the first request the session stayed in its awaiting-input state, so a later request in
  the same turn was silent; each request is now identified by its event id, so distinct requests alert while a replayed
  one does not. v1's seed request is time-limited, so a stalled `/session` can no longer stop the notify watcher for the
  rest of the run, and the seed no longer needs `jq` in the runner image, so child-session filtering also works on
  custom bases.
- Home volume: a lost `state.yaml` (deleted by hand, a partial or corrupt write, or a crash before the state write) no
  longer mints a duplicate home volume or orphans the original. When the project sandbox still mounts a home volume that
  exists, that volume is recovered and state is rewritten to point at it, seeded with the desired fingerprints (or the
  prior state's when it was still readable); a fresh volume is created only when no surviving volume can be confirmed
  (#219).
- Reconfiguration: a changed `--tmp-size` or `--workspace-quota`, and a home-volume switch, now actually recreate an
  existing project sandbox. Those three detectors compared against a sandbox config the microsandbox Go SDK always
  leaves empty when reading a sandbox back (its decode drops the persisted mounts), so they never fired and the change
  was silently ignored until an unrelated recreate. The live sandbox's mounts are now read from its persisted config.
  The same empty config also silently disabled two other readers: home-volume recovery after a lost `state.yaml` never
  found the surviving volume, and `sandbox inspect` reported `mounts (0)` for a fully mounted sandbox (#223).
- Reconfiguration: a freshly created home volume's state is now seeded with the desired env/secret/network/mount
  fingerprints in the same write that records the volume, so a persisted state is never fingerprint-less while its
  sandbox exists. This removes the spurious "network policy changed" rebuild or restart prompt a concurrent session
  could trigger by reading the empty state between creation and fingerprint persistence, and the same spurious detection
  after a crash between the two (#183).
- `/workspace` bind mount: guest `rwx` permission bits now mirror onto the real host files
  (`host-permissions=mirror`), so an in-guest operation that rewrites a tracked executable (for example `git checkout`,
  `reset`, or `stash`) no longer silently drops the executable bit on the host while the guest reports a clean tree.
  Ownership and setuid/setgid are never propagated, and configured mounts keep microsandbox's `private` default. The
  policy applies when the project sandbox is created, so an existing sandbox picks it up on its next recreate.
- Agent upgrade: a project that already has a runner image but no recorded agent version (for example the first run
  after the `updater.yaml` migration) no longer silently rebuilds to the latest release on an unpinned `run`/`shell`,
  and no longer fails offline. The baseline is recovered from the existing image's `agent-version` label so the normal
  upgrade prompt fires (#225).
- Sandboxes: removal and cleanup are now fail-closed against a sandbox name that was removed and recreated (a same-name
  replacement). Every destructive and attach path goes through the identity-aware handle or live sandbox it already
  holds instead of a bare name — prune skips and reports a replaced or already-gone sandbox, throwaway volume sandboxes
  (prefill/copy/edit) destroy through the sandbox they created, a reconfig replace recreates when the old identity is
  already gone and fails closed when it was replaced, and the reaper stops waiting for a sandbox that no longer exists.
  Defense in depth for the shared-sandbox-name collision (#144).
- Volume: `volume migrate`/`reset` on the image-change path now preserves the persisted env/secret/network/mount
  fingerprints. They describe the live sandbox, not the home volume, so dropping them made the next run treat every
  setting as changed and blame a spurious rebuild on, for example, the network policy.
- Runner image: the microsandbox load decision now compares the cached image's content digest against the Docker image
  ID directly, so a rebuilt image that keeps the same `dockerfile-id` source signature (for example a base tag move
  followed by `--rebuild`) is reloaded instead of silently skipped. It no longer inspects host Docker, so a transient
  host Docker inspect failure no longer forces a redundant `docker save` + `ImageLoad`; the `dockerfile-id` label is now
  only a fallback for a legacy cached image that carries no digest (#186).
- Runner image: pinned Node.js to the v24 LTS line (`v24.21.0`) instead of v26, whose official tarballs require
  `libatomic.so.1` that the managed base does not provide. The npm-installed agents (opencode2, pi, claude-code) now
  build and run on the managed base; previously the agent install failed and `node`/`npm` could not start (#132).
- Runner image: the composed `PATH` is now restored in login shells. The image records its composed `PATH` in
  `AGENTS_SANDBOX_IMAGE_PATH` and installs `/etc/profile.d/agents-sandbox-path.sh`, which `/etc/profile` sources after
  its `PATH` reset to re-append missing entries. This supersedes the `/usr/local/bin` symlink stopgap: a custom
  Dockerfile's `ENV PATH` (and the toolchain it points at) now stays effective in `shell` and `!` commands, not only in
  non-login agent-executed commands.
- Runner image: the Docker runtime-prerequisite check (`iptables`, `git`, `ps`, `xz`, `curl`, `tar`) now runs in the
  final stage after the user body instead of the Docker install stage, so a custom base that installs them in its
  Dockerfile body builds again.
- CLI: a negative or overflow-sized duration is now rejected instead of silently accepted. `--older-than` (and the
  deprecated `--age`) plus the `auto-prune-age`, `manual-prune-age`, `auto-stop-timeout`, and `upgrade-interval` config
  keys used to accept `-1d`, and an oversized day/week count such as `110000d` wrapped `int64` into a negative duration.
  A negative prune age matched every artifact, so `prune --older-than -1d` pruned everything instead of nothing (found
  by fuzzing `ParseHumanDuration`).
- CLI: a size specification above the uint32 MiB range is now rejected instead of silently wrapping. Only the
  `G`-suffixed form was bounded, so a plain or `M`-suffixed count such as `4294967296` (4 GiB written as bytes) wrapped
  to zero MiB: `--tmp-size`, `--disk-size`, and `--workspace-quota` accepted it, and `--memory` reached the sandbox as
  0 MiB. Found by CodeQL's `go/incorrect-integer-conversion`.
- Startup hooks with a portable `env` shebang (`#!/usr/bin/env bash`, `#!/usr/bin/env sh`, ...) now run correctly. The
  shebang was previously parsed on the host and passed as a single command name, which the guest could not spawn; hooks
  are now executed directly so the kernel resolves the interpreter, and hook scripts are marked executable during
  provisioning so the host source does not need the executable bit (#136).
- The progress spinner stops promptly: its animation loop now waits on an interruptible ticker instead of an
  uninterruptible `time.Sleep`, so stopping a spinner no longer blocks for up to a full animation frame.
- The agent serve-daemon readiness loop now probes health as soon as it starts the daemon, instead of waiting one poll
  interval (previously 2s) before the first check, cutting the delay before a healthy daemon is detected.
- Release CI: a `v*-canary.N` tag is now published as a GitHub prerelease and no longer bumps the Homebrew formula, so a
  canary is never served by `/releases/latest` to stable installs. The self-upgrade download is addressed by the
  resolved release tag instead of `/latest`, so a prerelease can be installed.
- Release CI: the docs site is no longer built or deployed from a prerelease. A `v*-canary.N` tag no longer triggers a
  Pages build, so a canary cannot overwrite the stable docs and stamp its version into the footer.

## [0.5.0] - 2026-10-03

### Changed

- Maintenance: updated the microsandbox Go SDK and managed `msb` runtime to v0.7.6.
- Security: VM network egress is now denied by default. Use `--network public`, an explicit `network.profile`, or another
  network profile to opt into broader access. Existing VMs without a recorded network policy are recreated to apply the secure default.
- Docs: the comparison matrix in the README and docs home page gains an "Access restrictions" row noting Docker Sandboxes' sign-in requirement.

### Fixed

- Bugfix: bind-mount sources (the workspace directory and any configured `mounts`) are now canonicalized
  (`filepath.EvalSymlinks`) before they are handed to microsandbox. A path containing a symlink (e.g. macOS
  `/tmp` → `/private/tmp`) previously made the VM fail to start with `mount workspace_...: Not a directory
  (os error 20)` (#92).
- Runner image rebuilds no longer pass the internal `user-provided` provenance marker to an agent installer as a release
  version. Matching user-provided images are reused without release lookup; if the agent is missing from a later base
  image, a real release version is resolved before installation.

## [0.4.0] - 2026-09-26

### Changed

- Maintenance: updated the microsandbox Go SDK and managed `msb` runtime to v0.7.3.
- Self-upgrade: Homebrew-managed installs (the running binary lives under a
  `Cellar` directory) are now detected automatically. The `run`/`shell` update
  check is skipped regardless of `upgrade.mode`, the `msb` runtime-mismatch
  prompt no longer offers a launcher self-upgrade, and `agents-sandbox upgrade`
  points to `brew update && brew upgrade agents-sandbox` so Homebrew's version
  bookkeeping stays accurate (#66).

### Fixed

- Bugfix: the Docker endpoint is now resolved like the `docker` CLI resolves it — `DOCKER_HOST` first, then
  the active docker context (`DOCKER_CONTEXT` or the CLI's `currentContext`), then the default socket.
  colima and Docker Desktop setups that publish their socket through a docker context no longer need a
  manual `DOCKER_HOST` export, and the `doctor` hint now points at `docker context ls` (#67).
- Bugfix: home mappings, agent-config drop-in copies, and verbatim config-directory mirrors now preserve ordinary Unix
  permission bits, including executable bits on launcher scripts.
- Bugfix: runner image builds no longer fail on macOS because the host GID 20 (`staff`)
  collides with `dialout` in the Debian base. `dev` group creation is now collision-tolerant
  (`groupadd -f`); if the host GID is taken, the group gets the next free GID (#68).

## [0.3.1] - 2026-09-24

- Maintenance: updated the microsandbox Go SDK and managed `msb` runtime to v0.7.2.
- Bugfix: runtime preflight now follows microsandbox's persisted runtime paths, avoids advertising unsupported incomplete-runtime recovery, and preserves dangerous any-host secret configuration.

## [0.3.0] - 2026-09-23

### Added

- Config: `network.dns-servers` (config `network.dns-servers`, env
  `OPENCODE_SANDBOX_NETWORK_DNS_SERVERS`, flag `--dns`) sets custom DNS upstream
  resolvers for the VM. Bare IPs get `:53` appended; `host:port` is used as-is.
  Invalid entries are rejected at config-load time. A DNS change recreates the
  VM (like other `network:` settings).
- Distribution: install and update via Homebrew with
  `brew tap inoio/agents-sandbox https://github.com/inoio/agents-sandbox` and
  `brew install agents-sandbox`. The formula (`Formula/agents-sandbox.rb`)
  installs the release binaries; the release workflow opens a formula-bump PR
  for every new release tag.

### Changed

- Bugfix: compare the selected microsandbox `msb` version with the linked SDK
  before runtime use. Mismatches now prompt before changing runtime state and
  offer safe alignment, launcher upgrade, brave mode, issue reporting, or quit.
- Behavior: microsandbox `created` and `starting` states are handled according to their lifecycle semantics; starting VMs are waited on and protected from pruning, while unknown statuses fail closed.
- Bugfix: a rebuilt runner image with the same tag but a new digest now recreates the project VM, so the VM uses the new image.
- Bugfix: refreshing a rebuilt runner image no longer tries to remove the old microsandbox manifest before loading the new
  one, avoiding foreign-key errors when an existing VM still references the image tag.
- Maintenance: image pruning now invokes microsandbox's native image-data prune to reclaim manifests and layers orphaned by
  runner-image refreshes after the referencing VM has been removed.

## [0.2.0] - 2026-09-04

### Changed

- Behavior: the home-file manifest moved from `home.yaml` files into the `home:` key of the launcher config files
  (`config.yaml`/`config.yml`/`config.json`/`config.jsonc`/`config.json5`), at the user and project level. Relative
  sources still resolve against the config file that declares them. `config home` reads the config `home:` key; the
  `home.yaml` files are no longer read.
- Behavior: a malformed `home:` section in a launcher config file is now reported at config-load time (as `mounts` is),
  not only when provisioning or running `config home`.
- Behavior: VMs, home volumes, and state are now scoped per agent (`--agent`): switching agents no longer tears down
  the project sandbox, and opencode/opencode2 can serve concurrently. `stop`/`kill` accept `--agent`. Existing
  per-project VMs/home volumes are abandoned (see docs/sandboxes.md).
- Behavior: image prune now retains any msb image a kept VM still references, not just per-agent `-latest` tags. A
  stopped-not-yet-stale VM created before the per-agent tag redesign references its runner image by digest ref; pruning
  attempted to reclaim it, which failed in msb with a `FOREIGN KEY constraint failed` error.
- Docs: `docs/configuration.md` now documents the `notify:` config block (desktop/audio channels and on-input/on-done/on-error
  triggers) in the configuration table, the environment-variable table (`OPENCODE_SANDBOX_NOTIFY`), and a new
  [Notifications](#notifications) section.
- Docs: rewrote the docs to be agent-agnostic after the rename to agents-sandbox. Landing, intro, and architecture pages
  now talk about "coding agents" (opencode, pi, claude-code) instead of opencode alone; opencode-specific functionality is
  qualified as such — session status and `--notify` are called out as opencode-only, and `--worktree`/`--serve-only` as
  daemon-based-agent features. The lifecycle and C4 diagrams were updated to match.
- Behavior: `OPENCODE_EXPERIMENTAL_WORKSPACES=true` is now baked into the runner image via the opencode agent profile
  (instead of being set at VM creation), so it is included in the image's own env set. The serve-only prompt now reads
  "Connect a client to: ...", and dry-run/daemon messages name the active agent rather than opencode.
- Internal: removed the opencode-specific `UserOpencodeConfigDir`/`ProjectOpencodeConfigDir` config-path helpers
  (use `UserAgentConfigDir`/`ProjectAgentConfigDir` with an agent), renamed the reprovision merged-config symbols
  (`ConfigFiles.OpenCode`→`Merged`, `OpenCodeConfigPath`→`AgentConfigPath`, `OpenCodeConfigEqual`→`AgentConfigEqual`,
  `ChangeFlags.OpenCodeConfig`→`AgentConfig`), and renamed `internal/configmerge/opencodeconfig.go`→`merge.go`.
- Internal: `internal/homeconfig` no longer hardcodes opencode's merged-config path. `ResolveVMTarget`,
  `BuildHomeFiles`, `DescribeManifest`, and `BuildHooks` now take a `reserved` list of home-relative targets the
  manifest must not target (empty reserves nothing). Config provisioning and `config home` reserve the active agent's
  merged-config path (e.g. opencode's `.config/opencode/opencode.jsonc`), so the reservation follows the agent.
- Internal: `internal/notify` is now agent-driven: the SSE stream command, the event-type mapping, and the
  notification titles come from the agent's `EventStreamProvider` capability (`internal/agent`) instead of
  opencode-specific constants. Only the opencode profile implements the capability today, so behavior is unchanged;
  the notify watcher is a no-op for agents without it. The temp WAV prefix is renamed `opencode-notify-`→`agent-notify-`.
- Behavior: when multiple clients watch the same project VM, each notify
  transition (done / needs-input / error) now fires a single host notification
  per opencode session. Notifications are deduplicated across clients via a
  shared per-project claim store keyed by (project, session, trigger), and the
  notify tracker now tracks each session independently. This prevents duplicate
  desktop/audio notifications when more than one `run` instance is attached.
  Deduplication is best-effort: a client whose event stream reconnects across a
  busy→done transition may suppress a single notification until the session's
  next transition.
- Behavior: the opencode awaiting-input event is now `permission.asked`
  (matching the current server event) instead of `permission.updated`.
- Internal: the notify SSE watcher now reconnects forever instead of giving up after a fixed number of
  attempts, reconnecting immediately for the first two consecutive drops then backing off exponentially
  (1s→…→30s, with jitter), resetting the backoff after a connection survives 30s. On session end it reports a
  bounded summary of drops via verbose logging only, after the TUI has closed, so nothing is written while the
  attach TUI owns the terminal.

### Added

- Behavior: the `<agent>` config dirs (`~/.config/agents-sandbox/<agent>/`, `.agents-sandbox/<agent>/`) now act as a
  verbatim mirror of the agent's VM config directory. Files matching the agent's snippet pattern are still deep-merged;
  every other file and subdirectory is provisioned verbatim (e.g. `tui.json`, `AGENTS.md`, `agents/`, `commands/`,
  `themes/`). Precedence: `home:` config key > merged snippet config > mirror > drop-in provisioning. `config agent` lists the
  mirrored files. Previously non-pattern files in `<agent>/` were silently ignored.

- CLI: a new `build dockerfile` subcommand prints the runner Dockerfile exactly as it would be built (`--agent`, `--dind`), without invoking docker. Also available as `image build dockerfile`.
- Project toolchain: PlantUML (standalone jar, pinned version) plus `default-jre`, installed in `.agents-sandbox/Dockerfile`. The launcher merges the microsandbox egress CA into a user-writable JVM truststore so HTTPS `!include` fetches in diagrams trust the injected cert.
- Docs: The "System Context" section in Getting Started now uses a server-rendered PlantUML C4 container diagram (SVG), replacing the Mermaid variants. The `docs` workflow renders `docs/diagrams/*.puml` (excluding the vendored `C4*` library files) to SVG before the Jekyll build; `make docs-diagrams` does the same locally.
-A global `--quiet`/`-q` flag suppresses stdout output (results and table output that `--log-level` does not gate). It can also be set via the `quiet` config key and `OPENCODE_SANDBOX_QUIET` env var.
- Docs: The VM lifecycle and configuration-precedence diagrams are now server-rendered PlantUML (SVG) instead of client-side Mermaid. New `docs/diagrams/lifecycle.puml` and `docs/diagrams/config-precedence.puml` replace the Mermaid blocks in `sandboxes.md` and `configuration.md` respectively. The lifecycle diagram reflects the actual source flow (`internal/sandbox/vm/run_orchestrate.go`): it splits the verify/build steps, details opencode-version resolution, and shows every user prompt (opencode-upgrade rebuild, home-volume keep/migrate/reset/quit, VM-recreate keep/quit, and daemon-restart keep/restart/quit) plus the reconfig decision, image load, startup hooks, dockerd startup on fresh boot only, the interactive opencode session, and reap-on-last-client.
- Docs: The roadmap now lives as GitHub issues. `ROADMAP.md` is a pointer to the issue-driven process, with labels (`priority:critical`, `priority:high`, `priority:low`, `chore`, `upstream`) and filtered search links.
- Docs: New `Recipes` page with a hands-on how-to for connecting Opencode Desktop via `run --serve-only`; moved out of the README. The comparison matrix also names Docker Sandboxes and adds a "Why not just use Docker Sandboxes?" callout.
- Docs: `Recipes` is now a parent overview page (with `has_children`); the Connect Opencode Desktop recipe lives on a nested child page, ready for more recipes to be added.
- Docs: Sidebar submenus are expanded by default via a small script in `docs/_includes/head_custom.html`.
- Added `--notify` / `OPENCODE_SANDBOX_NOTIFY` / `notify:` config to alert the user on opencode session status (input needed, done, error) via desktop and/or audio notifications.
- Configurable host-directory bind mounts (`mounts`), including `~/` source expansion and read-only mounts. Mount changes are tracked via a persisted fingerprint and recreate the project VM.
- Self-upgrade: `run`/`shell` check GitHub for a newer agents-sandbox release (throttled to `upgrade.interval`, default `1d`, minimum `1h`). `upgrade.mode` controls behavior: `prompt` (default; continue / don't-ask-again / upgrade & continue / upgrade & exit, falling back to a notice when non-interactive), `notify`, `auto`, or `auto-exit`. A new `upgrade` command installs the latest release on demand. Checks are skipped for `dev` builds and offline failures are ignored.

- CLI: a new `--agent <name>` flag on `run`, `build`, and the `volume` subcommands selects the coding-agent profile to run/build/provision. The registry abstraction keeps existing usage fully backward compatible (`opencode` remains the default).
- Agents: a built-in `opencode2` (opencode 2 beta) profile, installed from `@opencode-ai/cli@beta` on npm. Daemon-based like `opencode` (serve/attach on the v2 `/api` server, worktree sessions, health via `/api/health`), it shares the `opencode` config directory (v2 reads the same files as v1), resolves its latest version from the npm `beta` dist-tag, and compares `0.0.0-beta-<build>` versions numerically (plain semver mis-sorts them across digit lengths). The quiescence reaper now skips the v1 session-status wait for daemons that expose no such endpoints.
- Agents: built-in `pi` (`@earendil-works/pi-coding-agent`) and `claude-code` (`@anthropic-ai/claude-code`) profiles, alongside the default `opencode`. Both run interactively via the TUI (no daemon), support snippet config merge into `~/.pi/agent/settings.json` / `~/.claude/settings.json`, and resolve latest versions for `build` (pi via `pi.dev`, claude-code via the npm registry). `--worktree` and `--serve-only` are rejected for agents without a daemon.
- Image: the runner Dockerfile installs Node.js before the agent install block so npm-based agents (pi, claude-code) can be installed with `npm install -g`.
- Config: the agent-specific config family (which files the merged config supersedes) is now driven per agent rather than hardcoded to opencode, so merged config detection and `config agent` output are correct for pi and claude-code.
- CLI: a new `--agent-version` flag pins the agent version baked into the runner image (default: latest release).
- Config: the agent can be selected via the `agent` launcher config key and `OPENCODE_SANDBOX_AGENT` env var, in addition to the `--agent` flag.
- Behavior: default drop-in provisioning — when running, the launcher now copies the active agent's config + credential files from the host into the VM by default, driven by per-agent gitignore-style include-list manifests (`ProvisionRules`). For opencode this copies `~/.config/opencode/**` (excluding `node_modules`, `package*.json`, `.gitignore`) and `~/.local/share/opencode/auth.json`.
  - **Security note:** the opencode `auth.json` credential file is now copied into the VM by default. Users who prefer to deliver credentials via the env-secret mechanism should opt out of the file copy — see the docs. The env-secret channel is unchanged and still supported.
- CI: test results are now uploaded to Codecov Test Analytics. The test job runs `gotestsum` to emit JUnit XML (`junit.xml`) alongside `coverage.out` in a single test run and uploads it via `codecov/codecov-action` with `report_type: test_results`; the new `make coverage-junit` target reproduces this locally.
- Image: per-image provenance labels (`org.agents-sandbox.agent`, `org.agents-sandbox.base=<ref>@sha256:<digest>`)
  and in-image source files (`/etc/agents-sandbox/agent-source`, `/etc/agents-sandbox/docker-source`).
- Self-upgrade: upgrade state is now tracked per agent. `updater.yaml` stores a per-agent map (each agent's
  `last_checked`/`current_version`/`agent_source`/`docker_source`/`offered_versions`), so each agent records its own
  version, source, and check window independently. Legacy flat state migrates into the `opencode` entry on load.
- Image: runner tags are now per agent on both docker and microsandbox
  (`agents-sandbox/runner-<slug>:<agent>-latest`). The docker build is skipped when the baked
  `org.agents-sandbox.dockerfile-id` label matches the current content; `EnsureLoaded` verifies the microsandbox cache
  content (config digest or the `dockerfile-id` label) before skipping a load and reloads on mismatch; pruning retains
  one `-latest` image per agent per live project and reclaims all other refs.
- CLI: `config agent` now accepts a `--agent <name>` flag, consistent with `run`/`shell`/`build`. Resolution is
  `--agent` flag → positional `[name]` → configured agent → `opencode`; conflicting `--agent` + positional returns an
  "ambiguous" error.

### Docs

- Docs: restructured the documentation around two on-ramps — "Switch from your existing agent" (host-config drop-in) and
  "Manage config in the sandbox" (declarative config) — and split the configuration reference into per-surface subpages
  (Configuration files & Environment variables, secrets, networking, mounts, home provisioning & startup hooks, agent configuration,
  notifications, self-upgrade).

### Changed

- **Breaking** Image build: agents-sandbox now builds a single runner image per project instead of
  `agents-sandbox/runner-base` and `agents-sandbox/runner-base-dind`. Docker-in-Docker is enabled with the new
  `--dind` flag or `dind: true` config key (a project Dockerfile still starting `FROM .../runner-base-dind:latest`
  keeps working and implies it). A project Dockerfile whose `FROM` is any other image is treated as a custom base and
  gets the agent (and optional dind) layered on top. The agent version is now detected on first boot instead of being
  read from an image label; images that predate the redesign are force-rebuilt once.
- Image: the `dev` user is now created as the first instruction of the final stage instead of in the finalize block.
  Its host UID/GID is reserved before the dind docker group is added, which previously grabbed the first free GID
  (1000) and broke the build with `groupadd: GID '1000' already exists`.
- Image: a managed `FROM .../runner-base...` is now replaced in place by the embedded base tools block instead of being
  stripped and re-prepended, so multi-stage project Dockerfiles keep their base tooling and the `dev` user in the final
  stage.
- Image: bumped the pinned toolchain versions — Node.js to `v26.8.1` and the dind docker engine to `29.7.2`. The previous
  Node `v22.14.0` was below the `>=22.19.0` minimum required by `pi`, which failed the `npm install` during the image
  build with `--agent pi`.
- CLI: the `build` command now honors its `--dind` flag (previously it was registered but the build only used the `dind`
  config key); the flag still falls back to the configured `dind` when not passed.
- Bugfix: non-daemon agents (`pi`, `claude-code`) now exit cleanly on last client — the reaper's `reapOnLastClient`
  returns immediately for them instead of waiting for sessions to quiesce, so the idle timeout stops the VM.
- Docs: Pages are now published only after a successful release, rebuilding from the published tag rather than in parallel on tag push. Each page footer and the home page display the release (or branch) they were built from.
- Docs: Support for dark mode; follows the OS/browser color-scheme preference by default and expose a sun/moon toggle in the header (next to the GitHub link) that overrides and persists the choice.
-**Breaking** CLI: the global `--verbose`/`--error` flags are replaced by a single monotonic `--log-level` flag (`error` | `warning` | `info` | `verbose`, default `info`, short `-l`). The `verbose`/`error` launcher-config keys and `OPENCODE_SANDBOX_VERBOSE`/`OPENCODE_SANDBOX_ERROR` env vars are replaced by `log-level` and `OPENCODE_SANDBOX_LOG_LEVEL`. The level selects the minimum severity shown on the console; `error < warning < info < verbose`, so a higher level is never hidden while a lower one is shown.
-**Breaking** CLI: `sandbox list --quiet`/`-q` (names-only mode) is renamed to the long-only `--names` flag. The `-q` shorthand now selects the global `--quiet` stdout-suppression flag.
- Docs: The README's Documentation section now links directly to the hosted GitHub Pages docs.
- Docs: Reworked the landing-page intro in `README.md` and the docs home page — a tightened tagline, prose leading with hardware-isolated VM isolation, and a comparison matrix (bare opencode / bubblewrap & seatbelt / docker / plain VM / generic VM-based sandbox) highlighting where agents-sandbox differs.
- Bugfix: A change to a secret's allowed hosts (or other secret properties such as placeholder) now triggers a VM recreate; previously only the secret value was part of the change hash, so host changes were silently ignored.
- Bugfix: After a home-volume `reset` or `migrate`, restarting now recreates the project VM so the new home volume is actually mounted; previously the running VM kept serving the old volume because the mounted home volume was not compared during reconfiguration.
- Changed: The runner-image opencode version is now resolved once, up front, before the image is built. An explicitly pinned version skips the update check entirely; otherwise an available upgrade is offered before building so a normal run no longer rebuilds the image twice (once for the current version, once for the upgrade).
- Note: Images built before the opencode-version label existed are no longer force-rebuilt to pin/relabel opencode; if you have such an image, run `agents-sandbox build` once to re-pin it.
- **Breaking** CLI: `--opencode-version` is renamed to `--agent-version`. The old `--opencode-version` flag remains as a deprecated alias.
- Snippet parsing also supports YAML patterns for agents whose pattern includes them.
- Bugfix: Host config files in `~/.config/opencode/` (e.g. `opencode.jsonc`) no longer override the merged config provisioned from snippets. The merged config is now written to `opencode.jsonc`, the last file opencode loads (config.json < opencode.json < opencode.jsonc), and when snippets exist the whole config-file family is removed from the VM so host config cannot deep-merge into it.
- New config key `provision-host-config` (default `true`): set to `false` to skip the default drop-in copy of the agent's host config (and credentials) into the VM entirely. Existing home volumes are cleaned of any previously drop-in-copied config and credential files on the next run.
-**Breaking** CLI: `config show` is replaced by `config agent [name]`, which shows the active agent's merged snippet config and the host drop-in files (each marked `merged` or `not merged`). `config home` is unchanged.

## [0.1.0] - 2026-08-??

### Added

- everything ;)

### Changed

- lives & experiences, hopefully :)
