---
title: Home provisioning & startup hooks
description: "Provision files into the sandbox's home directory and run startup hooks when the sandbox starts."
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
| `~/.config/agents-sandbox/<slug>/config.yaml` (`home:`) | Per-slug user-level home-file mappings (repo slug, shared by every clone) |
| `.agents-sandbox/config.yaml` (`home:`)          | Project-level home-file mappings |

Keys (targets) are relative paths within the VM home, e.g. `.config/opencode/opencode.json`. The host source value is
resolved as follows:

- **empty** — read host `$HOME/<target>`
- **`/`-prefixed** — an absolute host path
- **`~/`-prefixed** — host `$HOME/<rest>`
- **otherwise** — relative to the config file that declares it

Layering: the project config overrides the per-slug user config, which overrides the generic user config, **per target**.
Targets must stay within the VM home
(`..` traversal, absolute paths, and `~`-prefixed targets are rejected — targets are already relative to the home
directory, so `~/fdsa` should be written as `fdsa`), and the active agent's merged-config path is reserved (for
opencode, `.config/opencode/opencode.jsonc`) — it cannot be provisioned via `home:`.

## When home files are written

Home files are written when the sandbox VM starts: when it is created, recreated, booted from a stopped or crashed
state, or restarted for a mount change. Attaching another `run` or `shell` to a running VM does not write them again, so
what the agent or you changed in such a file inside the VM stays. The next start writes the host content over it; the two
are not merged.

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
file the launcher manages itself is not named: the attach deletes or replaces it. If writing the files fails, the
next attach tries again. A launch that retries the boot hooks of an interrupted mount restart writes the files again,
since the hook scripts are among them.

A VM started by an older launcher has a guest helper that cannot check the provisioning paths, so the first run
against it stops and asks you to recreate the VM. The recreated VM writes the home files at its start, over what was
changed in them inside the VM. Copy out edits you want to keep before you upgrade.

Removing a `home:` entry leaves the file in the VM, unless the launcher manages that path itself. These take effect at
the next run, an attach included:

- another file of the agent's main-config family (for opencode, `config.json` or `opencode.json`) is deleted, so it
  cannot shadow the merged config, unless its VM path is at or beneath a configured bind-mount target;
- a path covered by the config mirror or the [drop-in copy]({% link configuration/agent.md %}#drop-in-provisioning-opt-in)
  gets that content.

Example project-level `home:` block in `.agents-sandbox/config.yaml`:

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

In addition to the plain string form, a value may be a mapping that provisions the file and optionally runs it at VM
startup as a startup hook:

```yaml
home:
  # provision AND run at startup, as root
  .vpn/connect.sh:
    source: vpn/connect.sh   # resolved exactly like the plain string form
    hook: startup            # optional; the only supported value is `startup`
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
- `hook: startup` runs the provisioned script after home files are provisioned and before the agent session starts.
  The script is executed directly in the VM, so the VM kernel resolves the interpreter named by its shebang
  (`#!/bin/sh`, `#!/bin/bash`, `#!/usr/bin/env python3`, ...) — including portable `env`-style shebangs and
  interpreter flags (`#!/bin/bash -e`). The launcher marks hook scripts executable during provisioning, so the host
  source does not need the executable bit. A script with **no shebang** falls back to `/bin/sh`. Any other non-empty
  `hook` value is rejected as a parse error.
- `keep-login: true` provisions the file on every start like any home file, except while the file in the VM holds a
  login the agent renews itself (a non-empty refresh token, such as a ChatGPT or OAuth sign-in made in the VM). That
  file is left in place, so the sign-in is not overwritten. Learn mode writes such an entry when it moves a
  plain-text API key into a secret. `config provision --target` applies the same rule to the file in the target
  directory.
- The hook runs only when the VM is **started** — freshly created, recreated, or booted from a stopped/crashed state. It
  is **not** re-run when you attach to an already-running VM. It runs before the sandbox's Docker daemon starts; see
  [Services start after the hooks](#services-start-after-the-hooks) if the hook needs Docker.
- The hook's interactivity follows the launcher's terminal: when both the launcher's stdin and stdout are terminals the
  hook runs through an interactive attach and may prompt for a password or MFA; otherwise it runs without input (stdin
  is closed) and cannot prompt — startup blocks until the script finishes, and its stdout and stderr stream to the
  session as it runs, so a hook may print unbounded output (progress, build logs, `curl -v`). When the hook finishes,
  microsandbox ends every process of the hook's session, including ones started with `nohup ... &`: `nohup` only ignores
  the hangup signal, but the process stays in the session. A hook that must keep running for the VM's lifetime (e.g. a
  VPN client) or wait for something that starts after the hooks (e.g. the agent's daemon) must start that work in a new
  session with `setsid -f openfortivpn ... </dev/null >/tmp/vpn.log 2>&1`; it stops when the VM stops. `setsid` is part
  of util-linux, which the managed base provides; a custom base must install it.
- The script runs as the sandbox user (`dev`) by default; set `root: true` to run it as root.

Example: bring up a VPN with a vpn client (installed via your `.agents-sandbox/Dockerfile`), with its
config (host, port, username, trusted cert) provisioned as a plain entry:

```yaml
home:
  .vpn/connect.sh:
    source: vpn/connect.sh
    hook: startup
    root: true
  .vpn/config: .vpn/config
```

A VPN client's private-network traffic reaches the VM through the kernel support microsandbox provides (its existing
TUN/VETH handling covers OpenVPN and Tailscale, while Wireguard, openfortivpn, IPsec, and L2TP need further kernel
modules — tracked in [issue #30](https://github.com/inoio/agents-sandbox/issues/30)). Use the startup-hook form to start
the client. To let the VM reach what the VPN routes, add the `private` profile to `network.profile` (see
[Networking]({% link configuration/networking.md %})); when the traffic instead goes through an egress
[proxy]({% link configuration/networking.md %}#outbound-proxy), configure that proxy and let the client route it.

## Services start after the hooks

A startup hook runs before the launcher starts the sandbox's Docker engine (when the image has one) and the agent's own
daemon, so a hook cannot assume either is running. On a fresh boot there is no Docker socket yet, so a hook cannot call
`docker pull`, `docker push`, or `docker build` directly. Docker is off unless the image declares it or `docker` config,
`--docker`, or `AGENTS_SANDBOX_DOCKER` turns it on (see [Runner Image]({% link runner-image.md %}#docker-in-docker)); with
it off there is no engine to wait for. The hook also does not run when the launcher restarts the agent daemon to pick up an
agent-config change on an already-running sandbox: it restarts that daemon only, never Docker, and without re-running the
hooks.

A hook that needs Docker must start its work in a new session and wait for the engine there. Do not poll inside the hook
itself: the launcher starts Docker only after every hook has returned, so waiting in the hook blocks it from ever
starting.

```sh
#!/bin/sh
# ~/.config/agents-sandbox/docker-preload.sh
interpreter=${1:-/bin/sh}
if [ "$1" != "--foreground" ]; then
	setsid -f "$0" --foreground "$interpreter" </dev/null >/tmp/docker-preload.log 2>&1
	exit $?
fi
touch /tmp/docker-preload.started
attempts=0
until docker info >/dev/null 2>&1; do
	attempts=$((attempts + 1))
	if [ "$attempts" -ge 120 ]; then
		echo "docker did not become ready" >&2
		exit 1
	fi
	sleep 1
done
docker pull registry.example.com/team/image:latest
```

`setsid -f` detaches the work into its own session, which survives the hook finishing: the wrapper returns at once and the
detached copy touches `/tmp/docker-preload.started` before it polls `docker info` once a second, for two minutes at most,
so an engine that is off or never starts fails in `/tmp/docker-preload.log` instead of polling for the VM's lifetime.
Both files are inside the sandbox. What goes where:

- A `setsid` that cannot run at all (a custom base without util-linux) exits 127 in the wrapper; `exit $?` passes it on,
  and the launcher reports the hook as failed with that status.
- A failed exec *after* the fork is not reported on the hook's exit status: the foreground copy runs the script through
  its shebang interpreter, and a shebang interpreter the image lacks fails there, with `setsid: failed to execute ...`
  in `/tmp/docker-preload.log` only. The same goes for the detached copy's later errors, such as a failed `docker pull`.
  Read `docker-preload.started`: if it is missing, the detached copy never ran.

Do not hard-code `exit 0` after the `setsid`, and do not add `setsid -w`: it waits for the detached copy to exit, and
that copy waits for an engine this hook's own return starts, so the boot would hang.

A hook that must run again after a boot has to be re-run by hand: stop the sandbox (`agents-sandbox stop`) and start it
again, which runs the hooks on boot.

## Prompting from a hook

A hook can prompt only when the launcher's stdin and stdout are both terminals; piping or redirecting the launcher's
output (`agents-sandbox | tee run.log`, `agents-sandbox > run.log`) makes stdout a pipe or a file, so hooks run without
input and a hook that prompts fails with its own end-of-input error. If you need both output capture and prompting, run
the launcher under a pty-preserving wrapper (`script -c 'agents-sandbox' run.log` on util-linux, `script run.log
agents-sandbox` on macOS). Pressing Ctrl-C while an interactive hook runs cancels that hook, restores the terminal, and
stops the run with exit code 130; hooks after it do not run. The VM keeps running, so re-running attaches to it and skips
the hooks — run `agents-sandbox stop` first to have them run again. `run --serve-only` always runs a hook without input
— its stdin is the key that stops the server — so a hook cannot prompt in that mode. A VPN that needs a password or MFA
and runs without input must get it from a provisioned file or environment variable, not from a prompt.

Run `agents-sandbox config home` to list the resolved VM target → host source mappings.
