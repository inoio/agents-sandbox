---
title: Home provisioning & startup hooks
description: "Provision files into the sandbox's home directory and run hooks when the sandbox starts."
layout: default
parent: Configuration
nav_order: 50
---

# Home provisioning & startup hooks

In addition to the agent config, the `home:` key provisions arbitrary files into the VM home directory (`/home/dev`). It
is an optional YAML map from a **VM-home-relative target path** to a **host source string**, nested under the `home:` key
in a config file:

| Config location                        | Purpose                          |
|----------------------------------------|----------------------------------|
| `~/.config/agents-sandbox/config.yaml` (`home:`) | Generic user-level home-file mappings |
| `<group>/.agents-sandbox/config.yaml` (`home:`) | Project-group home-file mappings, shared by projects under the group (see [Shared project groups]({% link configuration/launcher.md %}#shared-project-groups)) |
| `~/.config/agents-sandbox/<slug>/config.yaml` (`home:`) | Per-slug user-level home-file mappings (repo slug, shared by every clone) |
| `.agents-sandbox/config.yaml` (`home:`)          | Project-level home-file mappings |

Keys (targets) are relative paths within the VM home, e.g. `.config/opencode/opencode.json`. The host source value is
resolved as follows:

- **empty** — read host `$HOME/<target>`
- **`/`-prefixed** — an absolute host path
- **`~/`-prefixed** — host `$HOME/<rest>`
- **otherwise** — relative to the config file that declares it (for a project group, its `.agents-sandbox/` directory)

Layering: the project config overrides the per-slug user config, which overrides the project-group configs (outer
to inner), which override the generic user config, **per target**. Targets are normalized before precedence is
applied, so equivalent spellings such as `b` and `./b` name one mapping and the later scope wins for both bytes and
hooks.
Targets must stay within the VM home
(`..` traversal, absolute paths, and `~`-prefixed targets are rejected — targets are already relative to the home
directory, so `~/fdsa` should be written as `fdsa`), and the active agent's merged-config path is reserved (for
opencode2, `.config/opencode/opencode.jsonc`) — it cannot be provisioned via `home:`.

## When home files are written

Home files are written when the sandbox VM starts: when it is created, recreated, booted from a stopped or crashed
state, or restarted for a mount change, and when a later run retries an unfinished boot setup. Attaching another `run` or
`shell` to a running VM whose boot setup completed does not write them again, so what the agent or you changed in such a
file inside the VM stays. The next start writes the host content over it; the two are not merged.

A `home:` entry whose VM target is at or beneath a configured [bind mount]({% link configuration/mounts.md %}) stops
the run before any VM is stopped, recreated, or created and before any state is written, because provisioning would
write into the host directory. The error names the config file declaring the mount, the entry's key and declaring
config file, and the mount's guest target and host source. A symlink in the home volume that redirects the entry's
target into a bind mount or `/workspace` — with no lexical conflict — is caught when provisioning works in the VM,
before its first write: the setup stops instead of warning about a provision failure, with the config file declaring
the mount, the entry and the symlink named. The `/workspace` bind is not declared in any config file, so its error
names the target, the entry, and the symlink, without a host source or declaring file. The run also stops instead of
warning about a provision failure when provisioning cannot complete the in-VM check at all — the VM answers with an
error, a failing exit, or an unparsable reply — since provisioning could then write into a mount without knowing.
A stale path that only reaches
a mounted location through a symlink is skipped like the lexical case. Mount a subdirectory instead, or remove the
entry. A mount with no provisioning write beneath it stays valid.

A change on the host therefore does not reach a running VM. The launcher names the changed files when you attach,
including files whose `home:` entries you removed; run `agents-sandbox stop` and start again to apply them. A removed
file the launcher manages itself is not named: the attach deletes or replaces it. If writing the files fails on an
ordinary attach, the next attach tries again. When writing fails on a run that owes the boot setup (a booted VM, a
pending mount restart, an unfinished earlier boot setup, or a running VM from an older launcher), setup aborts before any
boot hook, Docker engine, or agent daemon starts, tells you that the boot hooks did not run, and leaves the boot setup
owed; the next run retries them automatically on the still-running VM. A launch that retries boot setup writes the files
again, since the hook scripts are among them.

A VM started by an older launcher has a guest helper that cannot check the provisioning paths, so the first run
against it stops and asks you to recreate the VM. The recreated VM writes the home files at its start, over what was
changed in them inside the VM. Copy out edits you want to keep before you upgrade.

Removing a `home:` entry leaves the file in the VM, unless the launcher manages that path itself. These take effect at
the next run, an attach included:

- another file of the agent's main-config family (for opencode2, `config.json` or `opencode.json`) is deleted, so it
  cannot shadow the merged config, unless its VM path is at or beneath a configured bind-mount target;
- a path covered by the config mirror or the [drop-in copy]({% link configuration/agent.md %}#drop-in-provisioning-opt-in)
  gets that content.

Example project-level `home:` block in `.agents-sandbox/config.yaml`:

<!-- doc-example: config -->
```yaml
home:
  # Relative source resolves against .agents-sandbox/
  .ssh/config: ssh_config
  # Absolute host path
  .config/tooling/rc: /abs/path/to/rc
  # Host $HOME
  .gitconfig: ~/.gitconfig
  # Empty source reads host $HOME/.inputrc
  .inputrc:
```

In addition to the plain string form, a value may be a mapping that provisions the file and optionally runs it as a hook
when the sandbox starts:

<!-- doc-example: config -->
```yaml
home:
  # provision AND run at startup, as root
  .vpn/connect.sh:
    source: vpn/connect.sh   # resolved exactly like the plain string form
    hook: startup            # optional: startup, docker, or ready
    detached: true           # optional; launch as a runtime-owned detached job
    order: 10                # optional integer; lower runs first within a phase
    root: true               # optional; true runs as root, the default (dev) otherwise
  # provision a credential file, but leave a login the agent renews in place
  .codex/auth.json:
    source: home/codex-auth.json
    keep-login: true         # optional; see below
```

Rules:

- Home mappings preserve ordinary Unix permission bits from the host source,
  including executable bits for files that are intended to be run directly in
  the VM.
- `hook:` selects when the provisioned script runs during sandbox boot. It accepts `startup`, `docker`, or `ready`:
  - `startup` runs after home files are provisioned and before the Docker engine and the agent daemon start.
  - `docker` runs after the Docker engine is ready and before the agent daemon starts. If the image has no Docker engine,
    the hook runs anyway after a warning; if Docker startup fails, setup aborts and the hook does not run.
  - `ready` runs after the agent daemon is healthy (or immediately for an agent without a daemon) and before the agent
    session starts.
  Any other non-empty value is a parse error.
- A hook script is executed directly in the VM, so the VM kernel resolves the interpreter named by its shebang
  (`#!/bin/sh`, `#!/bin/bash`, `#!/usr/bin/env python3`, ...) — including portable `env`-style shebangs and
  interpreter flags (`#!/bin/bash -e`). The launcher marks hook scripts executable during provisioning, so the host
  source does not need the executable bit. A script with **no shebang** falls back to `/bin/sh`.
- The script runs as the sandbox user (`dev`) by default; set `root: true` to run it as root.
- By default a hook blocks until the script finishes, and its stdout and stderr stream to the session as it runs, so it
  may print unbounded output (progress, build logs, `curl -v`). A failing hook logs a warning and later hooks still run.
- `detached: true` runs the hook as a runtime-owned detached job instead of a blocking hook. It is valid only with
  `hook:`. The launcher starts the script and returns after the launch, without waiting for it; the script stays in the
  foreground and should `exec` its long-lived process. Do not use `setsid`, `nohup`, or log redirects — the runtime owns
  detachment, retained logs, liveness, and exit state. The job dies with the sandbox and is relaunched on the next boot;
  it is not auto-restarted if it exits. A quiet job still allows the idle timeout to stop the sandbox; job output resets
  the idle timer. A detached hook never prompts (its stdin is closed), so a password or MFA must come from a provisioned
  file or secret, or from an earlier blocking hook that persists it.
- `order` is an optional integer in `[-2^63, 2^63-1]`, default `0`, valid only with `hook:`. JSON-family config decodes
  exact integers in the shared range `[-2^63, 2^64-1]`; an `order` outside the signed range, fractional, or floating-point
  value is a parse error. Lower values run first within a phase; ties fall back to the provisioned VM target path, so
  hooks without `order` keep their target-path order. The effective sort key is phase (`startup` < `docker` < `ready`),
  then `order`, then VM target path; `order` cannot move a hook across phases.
- A hook runs when the sandbox is **started** — freshly created, recreated, or booted from a stopped/crashed state —
  and when a mount-only change stops and starts the existing VM. A later run also retries a boot setup that did not
  finish — an interrupted or failed earlier setup (failed provisioning, Docker or daemon startup failure, interrupted
  hook, killed launcher), or the first connect after upgrading a VM started by an older launcher — even if the VM is
  already running. A hook is **not** re-run when you attach to an already-running sandbox whose boot setup completed,
  nor when an agent-config or environment-only change restarts only the agent daemon on an already-running sandbox. This
  applies to every phase and to detached hooks. The VM's `/tmp` holds a boot-setup marker that every start clears; a
  missing marker means the boot setup is owed, and the first run that finishes it writes the marker after the ready
  hooks — but only while that run still owns the pending live-modify record it started with (rechecked right before
  the write), so a run that lost its record while its boot setup ran, connected or booted, leaves the marker missing
  for the launch that replaced the record. When two runs both see the marker missing, the second waits for the first
  to finish its boot setup and prints a notice that it waits; once the first finishes, the second re-checks the
  marker and does not rerun anything when it finds it present. If a further mount update replaces the waiter's
  pending setup while it waits, a run that did not boot the VM writes nothing, skips the hooks, and leaves the boot
  setup owed for the next run; a run that booted the VM still owes its boot setup. An ordinary attach with the
  marker present does not wait on this lock.
- **Downgrading the launcher:** before you downgrade to a launcher version that predates hook phases, stop the sandbox
  with the newer launcher and restore a manifest the older launcher accepts. Remove `docker` and `ready` hooks, and
  expect `startup` hooks that use `detached` or `order` to lose those semantics. An older launcher rejects unknown
  phases while resolving config and trust, before lifecycle commands such as `stop` can run, so restore the manifest
  first.
- `keep-login: true` provisions the file on every VM start like any home file, except while the file in the VM holds a
  login the agent renews itself (a non-empty refresh token, such as a ChatGPT or OAuth sign-in made in the VM). That
  file is left in place, so the sign-in is not overwritten. Learn mode writes such an entry when it moves a
  plain-text API key into a secret. `config provision --target` applies the same rule to the file in the target
  directory.

Example: bring up a VPN with a VPN client (installed via your `.agents-sandbox/Dockerfile`), with its config (host, port,
username, trusted cert) provisioned as a plain entry and its client run as a detached hook:

<!-- doc-example: config -->
```yaml
home:
  .vpn/connect.sh:
    source: vpn/connect.sh
    hook: startup
    detached: true
    root: true
  .vpn/config: .vpn/config
```

```sh
#!/bin/sh
# <config dir>/vpn/connect.sh
exec openfortivpn --config /home/dev/.vpn/config
```

A VPN client's private-network traffic reaches the VM through the kernel support microsandbox provides (its existing
TUN/VETH handling covers OpenVPN and Tailscale, while Wireguard, openfortivpn, IPsec, and L2TP need further kernel
modules — tracked in [issue #30](https://github.com/inoio/agents-sandbox/issues/30)). To let the VM reach what the VPN
routes, add the `private` profile to `network.profile` (see
[Networking]({% link configuration/networking.md %})); when the traffic instead goes through an egress
[proxy]({% link configuration/networking.md %}#outbound-proxy), configure that proxy and let the client route it. If
the VPN needs credentials, provision them as a file or secret, or run a blocking `startup` hook with a lower `order`
first to obtain and persist them; a detached hook cannot prompt.

## Hooks that need Docker

Use `hook: docker` for a hook that needs a running Docker engine. During boot the launcher runs the hook phases around
the sandbox's Docker engine (when the image has one) and the agent's daemon: `startup` hooks run before both, `docker`
hooks run after the engine is ready and before the daemon starts, and `ready` hooks run after the daemon is healthy.
Docker is off unless the image declares it or `docker` config, `--docker`, or `AGENTS_SANDBOX_DOCKER` turns it on (a
Compose request implies Docker; see [Runner Image]({% link runner-image.md %}#docker-in-docker)). With Docker off there
is no engine to wait for, and `docker` hooks still run after a warning that the image has no Docker engine. If
provisioning the home files fails during a boot-scoped run, setup aborts before any hook runs, tells you that the boot
hooks did not run, and leaves the boot setup owed for the next run; a plain attach keeps the non-fatal warning. If the
engine fails to start, setup aborts and `docker` and `ready` hooks do not run, and the boot setup stays owed. If the
agent daemon fails to start, setup aborts and `ready` hooks do not run, and the boot setup stays owed. A mount-only
change stops and starts the existing VM and runs the boot hooks; if that boot's setup is interrupted after the VM
restarted, a later launch retries the boot hooks and setup even when the VM is already running. By contrast, an
agent-config change or a successful environment-only live change on an already-running sandbox restarts only the agent
daemon: it does not rerun the hooks or Docker. If a live environment update fails and no client is attached, the
launcher recreates the VM and the boot hooks run again.

It is an ordinary foreground script:

```sh
#!/bin/sh
# ~/.config/agents-sandbox/docker-preload.sh
docker pull registry.example.com/team/image:latest
```

<!-- doc-example: config -->
```yaml
home:
  .local/bin/docker-preload.sh:
    source: docker-preload.sh
    hook: docker
```

Its output streams to the session and a non-zero exit produces the usual hook-failure warning. No `setsid` wrapper or
`docker info` poll loop is needed. Hooks run on boot and on a retry of an unfinished boot setup (a pending mount
record, or a missing boot-setup marker on the running VM), so after adding or changing one, stop the sandbox with
`agents-sandbox stop` and start it again unless a pending mount record or unfinished boot setup triggers the retry
first.

## Prompting from a hook

A blocking hook can prompt only when the launcher's stdin and stdout are both terminals; piping or redirecting the
launcher's output (`agents-sandbox | tee run.log`, `agents-sandbox > run.log`) makes stdout a pipe or a file, so hooks
run without input and a hook that prompts fails with its own end-of-input error. If you need both output capture and
prompting, run the launcher under a pty-preserving wrapper (`script -c 'agents-sandbox' run.log` on util-linux,
`script run.log agents-sandbox` on macOS). `ready` and `docker` hooks follow the same prompting rule as `startup`
hooks.

Detached hooks never prompt: they run without a terminal and with stdin closed, even when the launcher is on a terminal.
Use a provisioned file or secret, or an earlier blocking hook, for anything interactive. `run --serve-only` always runs
blocking hooks without input — its stdin is the key that stops the server — so a hook cannot prompt in that mode.

Pressing Ctrl-C while an interactive blocking hook runs cancels that hook, restores the terminal, skips the remaining
hooks and later phases, and stops the run with exit code 130. For a `startup` or `docker` hook, the daemon and agent
session do not start. For a `ready` hook, the daemon is already healthy: the run exits 130, skips the remaining `ready`
hooks and attach, and leaves the daemon running. In every case the sandbox keeps running and its boot setup stays
unfinished (the pending obligation is kept and no new boot-setup marker is written — the marker stays missing if it
was already missing), so the next run retries the boot hooks and setup even on the running VM — including after an
interrupted `ready` hook. Run `agents-sandbox stop` and start it again to rerun them explicitly.

Project-group `home:` entries and hooks follow the same rules, with their relative sources resolved against the
declaring group directory. The group's `home:` manifest and the guest-writable sources it copies (a source whose
spelled path, resolved path, or any intermediate path it resolves through is inside the group directory, including
its `.agents-sandbox/` and every sibling project under it, or the workspace directory) are approved per group under
[Shared project groups]({% link configuration/launcher.md %}#shared-project-groups):
an unapproved group's home mappings and hooks are omitted (previews and non-applying commands warn about the group,
applying commands ask or refuse without a terminal). The launcher never writes a project group's config or
home-source files automatically; `config provision --target` explicitly materializes the approved home files and
hook scripts into a host directory without running the hooks.

Run `agents-sandbox config home` to list the resolved VM target → host source mappings, including project-group
mappings; an unapproved group is warned about and omitted.
