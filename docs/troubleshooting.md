---
title: Troubleshooting
description: "Fixes for common agents-sandbox problems, such as failing doctor checks, Docker and microsandbox runtime issues."
layout: default
parent: Reference
nav_order: 20
---
# Troubleshooting

Fixes for the problems you are most likely to hit while installing or running agents-sandbox.

> **Note:** Run `agents-sandbox doctor` first. It checks the host prerequisites and reports what is missing; the
> sections on this page cover the cases it cannot resolve on its own.

## `agents-sandbox doctor` fails

If the doctor command reports missing prerequisites:

<a id="docker-not-running"></a>

### Container engine not running

Start your container engine. agents-sandbox talks to it over the Docker API, so what matters is that the engine serves
that API, not which vendor provides it:

- **Tested** — **Docker Engine**, **Docker Desktop**, **colima**, **podman**.
- **Expected to work, but untested** — Podman Desktop and macOS podman machines, Rancher Desktop, OrbStack, Lima, and
  any other engine that exposes a Docker-compatible socket.
- **Not supported** — an engine with no Docker API, such as bare containerd with `nerdctl`, or colima started with its
  `containerd` runtime.

podman only: one podman setting can stop a build that works everywhere else, see
[The base image cannot be found](#the-base-image-cannot-be-found).

How you start the engine depends on which one you use:

- **Docker Desktop** (macOS, Windows) starts from Applications. A **Docker Engine** installed as a system-wide package
  on Linux starts with `sudo systemctl start docker`.
- **colima** (macOS) starts with `colima start`.
- **podman** serves its API from a socket you start yourself. On Linux rootless, enable the user socket with
  `systemctl --user enable --now podman.socket`; podman then listens on `$XDG_RUNTIME_DIR/podman/podman.sock`, so point
  the launcher at it with `export DOCKER_HOST=unix://$XDG_RUNTIME_DIR/podman/podman.sock`. On macOS, start the podman VM
  with `podman machine start`, then point the launcher at the socket it reports:
  `export DOCKER_HOST="unix://$(podman machine inspect --format '{{.ConnectionInfo.PodmanSocket.Path}}')"`.
  Installing `podman-mac-helper` instead makes the default `/var/run/docker.sock` work.

Both `DOCKER_HOST` exports are per shell: add the line to your shell profile so the launcher keeps finding podman.

Verify the engine is up and serving the Docker API with `docker info` (Docker, colima) or `podman info` (podman). It
should show a healthy daemon.

The launcher finds the Docker endpoint the same way the `docker` CLI does: `DOCKER_HOST` first, then the active docker
context (`docker context ls`), then the default `/var/run/docker.sock`. An engine that publishes its socket through a
docker context, such as colima or Docker Desktop, needs no extra configuration; point `DOCKER_HOST` at an engine that
publishes none.

#### BuildKit vs the classic builder

Which builder the image build uses depends on the engine. Docker Engine, Docker Desktop, colima, and the untested
OrbStack, Rancher Desktop (moby mode), and Lima build with BuildKit; podman (including the untested Podman Desktop and
macOS podman machines) uses the classic builder. BuildKit-only Dockerfile features — `RUN --mount=...`, cache mounts,
a `# syntax` directive — build on the Docker engines and fail on podman with a parse error from the classic builder;
heredoc `RUN` support depends on the podman version (4.8 or newer).

### Microsandbox runtime

agents-sandbox provisions its own private microsandbox runtime under its data
directory (`~/.local/share/agents-sandbox/msb`, or
`$XDG_DATA_HOME/agents-sandbox/msb`) and points the SDK at it. When that default
`~/.local/share/agents-sandbox/msb` path is too long for sandbox sockets and
`XDG_DATA_HOME` is unset, it uses the short `~/.asb/msb` home instead.
`agents-sandbox doctor` names the home in use. The runtime never
reads or writes your own `~/.microsandbox`; the one-time upgrade migration reads
it only to copy your old volumes (see [Upgrading to 0.6]({% link install/upgrading.md %})).
It does not install a user-facing `msb` command, and does not require any
particular `msb` version on your machine. If agents-sandbox is the only thing
installed, the absence of an `msb` command is expected, not a defect.

#### "database schema is newer than this msb binary"

A newer agents-sandbox upgraded the runtime's data, and this version's bundled runtime cannot read it. This happens
after a downgrade. Upgrade with `agents-sandbox upgrade`, or run the newer binary. If you switched from a canary back to
an older stable release, `agents-sandbox upgrade` reports that you are up to date; run
`agents-sandbox upgrade --channel canary` instead.

#### "catalog ancestor ... permits path substitution"

The bundled runtime refuses to use its data directory when any ancestor of it is writable by other accounts, because
such a path can be swapped under it:

```console
error: io error: catalog ancestor /home/you/.local/share permits path substitution; use a storage root protected from other accounts
```

The launcher's runtime home is `<data dir>/agents-sandbox/msb` — `~/.local/share/agents-sandbox/msb`, or
`$XDG_DATA_HOME/agents-sandbox/msb` — or the shortened `~/.asb/msb` when the default path is too long for sandbox
sockets and `XDG_DATA_HOME` is unset. A `umask` of `002` makes new directories group-writable, so `~/.local/share` (or
`~/.asb`) can carry it. Remove the group and other write bits on the ancestor the error names, for example:

```console
chmod g-w,o-w ~/.local/share
```

and use `umask 022` so directories you create later are not group-writable. To avoid the default location entirely,
point `XDG_DATA_HOME` at a directory whose ancestors are not group- or other-writable.

#### "sandbox runtime socket path is too long"

The runtime binds each sandbox's Unix sockets under its data directory, and the platform limits the length of a socket
path. The runtime home may be at most 55 bytes on Linux and 51 bytes on macOS. With the default `~/.local/share`, that
is a home directory path of at most 23 bytes on Linux and 19 bytes on macOS. When your home directory path is longer and
`XDG_DATA_HOME` is unset, agents-sandbox automatically uses the shorter `~/.asb/msb` home, which fits a home directory
path of at most 46 bytes on Linux and 42 bytes on macOS. `agents-sandbox doctor` reports the location it uses.

If `~/.asb/msb` is too long as well, or `XDG_DATA_HOME` names a runtime home that is too long, `agents-sandbox doctor`
and every command that starts a sandbox report:

```console
the microsandbox runtime home /home/firstname.lastname/.asb/msb is too long: ...
```

Set `XDG_DATA_HOME` to an absolute path of at most 36 bytes on Linux or 32 bytes on macOS, in a directory you own that
is not cleaned up automatically (so not under `/tmp` or `/var/tmp`), and set it for every `agents-sandbox` invocation (an
alias keeps other programs' data where it is).
`MSB_HOME` has no effect, because the launcher sets it itself.

The new location starts empty. Home volumes already under the old data directory are not moved; `volume list` without
the variable still shows them.

If you encounter a runtime error, submit a bug report at:

<https://github.com/inoio/agents-sandbox/issues/new?template=bug_report.yml>

### Legacy home volumes after upgrading

For the upgrade overview — what changed, the migration choices, and how to retire
`~/.microsandbox` — see [Upgrading to 0.6]({% link install/upgrading.md %}). See
[Private volumes with unclear status](#private-volumes-with-unclear-status) for diagnosing an interrupted or unclear copy.

An interrupted copy resumes where it stopped, because progress is tracked in
agents-sandbox's host state. If a private volume already exists under a legacy
name — for example after `~/.local/state/agents-sandbox/state.yaml` was removed —
its status is unclear; [Private volumes with unclear status](#private-volumes-with-unclear-status) covers that case.

#### Private volumes with unclear status

The offer says so, cannot tell whether such a volume is a complete copy or a
partial one, and gives two options:

- **Copy the missing volumes; dismiss the existing private volumes from the
  migration** — copies only the absent volumes and leaves the existing ones
  untouched and never asked about again.
- **Quit** — if you want a specific volume fully migrated, remove its private
  copy with `agents-sandbox volume remove --force <name>` (the copy is still
  owned by a project state or adoption claim, hence `--force`), then run again:
  the next offer will re-copy it from the legacy home. Keep the copies you do
  not want migrated.

### KVM unavailable

```console
# Check if /dev/kvm exists
ls -la /dev/kvm
```

If missing, enable virtualization in your system BIOS/UEFI (INTEL-VT, AMD-V or similar) and ensure your user is in the `kvm` group:

```console
sudo usermod -aG kvm "$USER"
```

Log out and back in for the group change to take effect.

## macOS-specific issues

### Not Apple Silicon

The doctor command will exit with an error if you are running the x86_64 binary under Rosetta 2. Download the `darwin-arm64` binary instead. To check your current architecture:

```console
uname -m
```

Expected output on supported hardware: `arm64`.

### Docker socket not found

On macOS the engine runs inside a VM, so the socket comes from whichever engine you started. Verify it is running:

```console
docker info
```

If Docker Desktop is installed but not running, launch it from Applications. If using colima:

```console
colima start
```

If using podman, start its VM and point the launcher at the socket it reports:

```console
podman machine start
export DOCKER_HOST="unix://$(podman machine inspect --format '{{.ConnectionInfo.PodmanSocket.Path}}')"
```

agents-sandbox finds the socket the same way the `docker` CLI does: `DOCKER_HOST` wins, then the active
docker context, then the default `/var/run/docker.sock`. If `docker info` works but agents-sandbox reports
the socket as unreachable, check which context is active and where it points:

```console
docker context ls
```

A context marked `*` that points at a stopped provider explains the failure — switch it with
`docker context use <name>`, or point agents-sandbox at the socket directly:

```console
export DOCKER_HOST=unix://$HOME/.colima/default/docker.sock
```

Note that `DOCKER_HOST` takes precedence over the active context, so an outdated value in your shell
profile overrides a correct context.

## VM won't start

When a VM won't start, check the general troubleshooting steps first.

### "create sandbox: ..." errors

Try `--log-level verbose` to see the full error:

```console
agents-sandbox run --log-level verbose
```

Common causes:
- Not enough system memory — reduce with `-m 2G`

### "registry error: Not authorized"

After agents-sandbox upgrades across a microsandbox runtime line, the first sandbox that uses a locally built runner image can fail with a Docker Hub authorization error, even though the image was built on your machine:

```console
Starting project VM failed (0.8s): image error: registry error: Not authorized:
url https://index.docker.io/v2/library/<project>/manifests/<agent>.<contentid>
```

The image is local, so there is nothing to pull. A cache entry written by the previous runtime is missing a marker the new runtime needs to recognize it as local, so create treats the reference as a remote image and tries Docker Hub. agents-sandbox repairs this automatically: the next sandbox-creating command (`agents-sandbox`, `run`, `shell`, `sandbox run`/`shell`, or a `volume` migrate/reset/edit) scans the cached runner images and re-loads only those whose entries the new runtime does not recognize as local (this can take a while — each stale image is reloaded), then records which runtime refreshed the cache, after which later runs resolve locally with no delay. No action is needed.

To force the refresh again — for example after the automatic pass warned that one image failed — delete the marker file and run a sandbox-creating command:

```console
# Use the runtime home that `agents-sandbox doctor` names.
rm ~/.local/share/agents-sandbox/msb/.agents-sandbox/image-cache.version
agents-sandbox run
```

The marker lives in the launcher's runtime home: `$XDG_DATA_HOME/agents-sandbox/msb` when `XDG_DATA_HOME` is an absolute path, `~/.asb/msb` when the default path is too long for sandbox sockets, and `~/.local/share/agents-sandbox/msb` otherwise; `agents-sandbox doctor` names the home it uses. Deleting it only costs the refresh scan: the next run recreates it and re-loads only entries that still lack local-archive provenance. `agents-sandbox doctor` reports the current state as `image cache current for msb <version>` or `image cache written by msb <version>; it will refresh on the next sandbox-creating run`.

## State file errors

agents-sandbox keeps host state in YAML files under `~/.local/state/agents-sandbox/`: one launcher-global `state.yaml`
and one `state.yaml` per project and agent. It never overwrites a state file it cannot read.

### "state file was written by a newer agents-sandbox"

A newer agents-sandbox wrote the file with a schema this version does not know. To keep that version's data intact,
this version refuses to change the file. Upgrade with `agents-sandbox upgrade`, or run the newer binary.

### "parse root state file ... run `agents-sandbox state repair`"

The launcher-global `state.yaml` is corrupt, which blocks update checks and the runtime migration.
Run [`agents-sandbox state repair`]({% link commands.md %}#state-repair) to move it aside as
`state.yaml.corrupt-<timestamp>`. The next run starts from a fresh launcher state.

## Stale sandboxes consume resources

A sandbox that is no longer in use is stopped by its idle policy and reclaimed by auto-pruning. To list, stop, or
reclaim sandboxes by hand, see [Sandboxes]({% link sandboxes.md %}) for the `list`, `stop`, `kill`, and `prune` commands.

## Worktree session issues

### "create worktree ... failed"

The error ends with the reason the agent's daemon gave, usually git's own message. Common causes:

- **"... it is not a checkout of this project that supports worktrees, such as a git repository"**: the directory is not
  in a git repository. Launch from your checkout, or run `git init` and create a first commit.
- **"fatal: invalid reference: HEAD"**: the repository has no commit to start the worktree from. Create one, for example
  with `git commit --allow-empty -m "Initial commit"`.
- **The message names a hook or a missing command**: git runs the repository's `post-checkout` hook inside the sandbox,
  and the hook failed, for example because it calls a tool the [runner image]({% link runner-image.md %}) does not have.
  Install the tool in the image or make the hook tolerate its absence. Git keeps the worktree it created before the hook
  failed, so the next `--worktree` with that name can get a numbered directory such as `<name>-2`; remove the leftover
  like a stale guest worktree.
- **Anything else**: list the worktrees from a [`shell`]({% link commands.md %}#shell) session and look for a stale or
  locked entry:

```console
git worktree list
```

A stale guest worktree keeps its registration in the host checkout's git dir even after the session ends, so check the
host too. Do **not** run `git worktree prune` on the host while any guest worktree exists — the host sees every live
guest worktree as prunable (its `gitdir` file points into the VM), so the command removes all their registrations at
once and orphans their commits. Remove the stale entry from inside the VM instead, for example in a
[`shell`]({% link commands.md %}#shell) session with `git worktree remove <path>` (add `--force` if the worktree has
uncommitted changes), where `<path>` is the worktree's guest directory as reported by `git worktree list` — guest
worktrees live under `~/.local/share/opencode/worktree/`. A host `git worktree prune` is appropriate only once the
guest worktree itself is gone, for example after its home volume was deleted.

### Worktree prompt hangs

If the worktree creation prompt doesn't respond, check that the repository has a remote configured:

```console
git remote -v
```

Without a remote, some git operations may hang. Add one or use an absolute branch name:

```console
git remote add origin https://example.com/repo.git
```

## Missing tools inside the sandbox

If you need a tool that isn't in the base image (e.g., `go`, `rustc`, `python3`), add it to your project's custom Dockerfile, see [Runner Image]({% link runner-image.md %}) documentation.

## Claude Code `/status` shows a note about the `claude` launcher wrapper

claude-code only: the System diagnostics section of `/status` explains that `/home/dev/.local/bin/claude` was not
created by the native installer and reviews automatic version cleanup for a launcher-managed install. agents-sandbox
pins the claude-code version the image installed and lays exactly this wrapper (`~/.local/bin/claude`, a link to the
pinned binary), so the note is expected; see [Claude Code's own setup and install state]({% link configuration/agent.md %}#claude-codes-own-setup-and-install-state).
Do not run `claude install` or `claude update` inside the sandbox: the first downloads an unpinned Claude Code, and
both escape the version the launcher pins and resolves upgrades for. If `/status` instead reports the command as
*missing or broken*, an earlier sandbox may predate the wrapper — recreate it (`agents-sandbox stop --agent
claude-code && agents-sandbox run --agent claude-code`) so provisioning lays it.

## Opencode plugins do not load in the sandbox

opencode2 only: a local plugin or custom tool that imports an npm package works on your machine but not
in the sandbox, and the opencode log in the VM shows `failed to load plugin ... Cannot find package`. The packages in
`~/.config/opencode/node_modules` are not copied into the VM. Install them inside the VM as described in
[Install Opencode Plugin Dependencies]({% link recipes/opencode-plugin-dependencies.md %}).

## Secrets not available

Verify the secret is set with the correct format. For legacy `env.secret`, the format is `KEY=value@host` where the
part after the **last** `@` is the host policy tag — values may contain `@`. If no `@host` part is present the
secret is dropped with a warning.

For `env.secret.yaml`, values may contain `@` without issues. Ensure the entry defines either `host`, `hosts`, or
`allow_any_host_dangerous: true` — entries with no hosts definition are dropped with a warning. An empty `value` is
valid and passed through unchanged.

`<path>/env.secret.yaml contains invalid YAML` means that file cannot be parsed, and the run stops before it starts
the VM. The error gives the kind of failure and, where the parser knows it, the line, but no content of the file, since
that may be a secret.
`a character YAML does not allow` usually means a terminal escape sequence reached a value when the key was pasted.
Remove it, or write the file again, for example with an editor.

### "intercept-tls: off cannot be combined with secrets"

microsandbox replaces a secret's placeholder inside the TLS connection, so an agent with a secret cannot run with
`network.intercept-tls: off`, and the run stops before it starts the VM. `--dry-run` reports the same error. This can
happen without a config change of yours in this checkout: `~/.config/agents-sandbox/<repo-slug>/env.secret.yaml` is shared
by every clone and agent of the repository, so a secret that learn mode saved in one clone also reaches the others.

The error lists each secret with the files that declare it, and the setting or environment variable that turns
interception off. Do one of these:

- Set the named setting to `auto`. This is the default, and it intercepts only when a secret or `network.tls-bypass` is
  configured. Deleting the setting instead can let an `off` in a lower-precedence file take effect.
- Remove every listed secret from its files. The other clones and agents that share a file lose the secret too.
- For one run, set `AGENTS_SANDBOX_NETWORK_INTERCEPT_TLS=auto` in the environment.

Learn mode turns interception on for its own session, so such a session works while the next ordinary run is refused.
The learn review and the first-run import warn about this when they save a secret.

## Forbidden: Request blocked by network policy

The VM's network policy does not allow the destination. An HTTP client to a resolved-but-denied destination receives a
`403` whose JSON body names the blocked domain:

```json
{"code":"network_policy_denied","message":"Request blocked by network policy.","domain":"api.example.com"}
```

Denied HTTPS is closed at the TCP connection instead — `curl` exits with code 7 and no body arrives — except on a port
microsandbox's TLS proxy intercepts: a configured secret turns TLS interception on, and there the denial is the same
`403` delivered in-tunnel (the connection completes against the interception CA, which the guest trusts). See [TLS
certificate errors for one application](#tls-certificate-errors-for-one-application). Under the `none` profile, a name
the policy does not allow does not resolve (NXDOMAIN) before any egress, so there is no `403` at all.
Other protocols see the connection fail instead. Allow the destination with `egress-allow`, or pick a profile that
covers it (`private` for your local network, `host` for a service on the host); see
[Networking]({% link configuration/networking.md %}).

### Intermittent denials for an allowed host

If the `403` names a host your `egress-allow` already covers, appears only now and then, and resending the request
succeeds, the client reused a cached IP address that microsandbox no longer accepts for that name. microsandbox admits
a connection to an allowed name only while the IP is bound to it by a recent DNS answer. When the binding has expired, it
resolves the name again and admits the connection only if the fresh answer still contains that IP. Hosts that rotate
through several addresses with one address per answer fail this check whenever the rotation has moved on
([microsandbox#2111](https://github.com/superradcompany/microsandbox/issues/2111)).

Bun-based agents such as opencode2 are affected because Bun caches DNS answers for 30 seconds regardless of the record's
TTL. GitHub Copilot on GitHub Enterprise (`copilot-api.<tenant>.ghe.com`) is one such host: its record has a 12-second
TTL and rotates. Make Bun's DNS cache shorter than the host's TTL by adding this line to
`~/.config/agents-sandbox/env`:

```text
BUN_CONFIG_DNS_TIME_TO_LIVE_SECONDS=5
```

The next session recreates the VM once to apply it. Check a host's TTL with `dig <host>`; if it is shorter than 5
seconds, use a smaller value.

## The upstream rejects a secret placeholder

The proxy substitutes a secret's placeholder only on a TLS-terminated connection to a host in the secret's
`host`/`hosts`, and only in the headers the secret's `header_fields` lists (every header when the key is unset).
Anywhere else it forwards the placeholder unchanged, so the upstream receives `$MSB_<NAME>` instead of the credential
and rejects the request, usually with `401` or `403` — except when strict-hostname mode denies the connection before
anything reaches the upstream. Seven causes:

- The application calls a host the secret does not list. Add that host to the secret's `host`/`hosts`; see
  [Format]({% link configuration/secrets.md %}#format).
- The application uses plain HTTP for an allowed host. Substitution needs TLS, so make the request use HTTPS.
- The connection is TLS on a port other than 443, the only port the launcher has the runtime intercept, so the runtime
  does not intercept it: a hostname admission under strict mode denies the connection, and otherwise it is relayed with
  the placeholder. Move the service to 443, or accept that the connection carries the placeholder.
- The host is in `network.tls-bypass`. When a hostname allow rule admitted the host and strict mode is on, the
  connection is denied before anything reaches the upstream; with `disable-strict: true`, or admitted by a profile or an
  IP or CIDR entry, it is relayed un-intercepted and the upstream gets the placeholder. Either way, remove the matching
  `tls-bypass` rule; see
  [TLS interception and the strict-hostname mode]({% link configuration/networking.md %}#tls-interception-and-the-strict-hostname-mode).
- The application sends the credential in a header the secret's `header_fields` does not list. An allowed host over
  HTTPS then receives the placeholder unsubstituted. Add that header to `header_fields`, or move the credential into a
  header it already lists; see
  [Header substitution scope]({% link configuration/secrets.md %}#header-substitution-scope).
- The credential does not travel in an HTTP request header: a request body, a URL query, or an upgraded WebSocket's
  frames reach an allowed host unchanged unless a hostname admission under strict mode denies the connection, and a
  non-HTTP protocol is never substituted. For an HTTP client, move the credential into a header.
- The application reaches an allowed host by IP, or reuses a cached DNS answer past the sandbox's binding for the name,
  so the proxy cannot verify the hostname. Let the application resolve the name through the sandbox's resolver; see
  [Intermittent denials for an allowed host](#intermittent-denials-for-an-allowed-host).

> **Note:** The cached-DNS-answer cause is a known gap, and the failure is intermittent: the upstream answers `401`
> only while the agent keeps the stale address. The real key never enters the sandbox, so the upstream sees only the
> placeholder and rejects the request. The failure ends once the agent looks the name up again — after its cache
> expires, or on the next start — because the sandbox then sees a fresh answer for the name and substitutes the
> secret. A fix is pending in the microsandbox runtime
> ([microsandbox#2313](https://github.com/superradcompany/microsandbox/pull/2313)).

A common case is GitHub Copilot on GitHub Enterprise, where OpenCode 2 calls the enterprise domain instead of
`api.githubcopilot.com`; see
[GitHub Copilot with opencode2]({% link configuration/secrets.md %}#github-copilot-with-opencode2).

## TLS certificate errors for one application

Once a secret is configured, requests to the matching hosts go through microsandbox's TLS proxy, whose interception CA
the guest system store trusts. An application with its own trust store does not, and fails with a certificate-path
error — Java reports
`SunCertPathBuilderException: unable to find valid certification path to requested target`. Import the CA into that
store with the `msb-trust` helper from the runner image:

```console
agents-sandbox shell --root
msb-trust java
```

See [Trusting the CA in applications]({% link configuration/secrets.md %}) for which applications already work, and the
[Java recipe]({% link recipes/java-ca-trust.md %}) for the boot hook that repeats the import after a recreate.

## Memory or CPU limits too low

If the agent runs slowly or VMs fail to start with resource errors, increase allocation:

```console
agents-sandbox run -c 4 -m 8G
```

Or set defaults in config:

<!-- doc-example: config -->
```yaml
# ~/.config/agents-sandbox/config.yaml
cpus: 4
memory: 8G
```

The launcher also detects an out-of-memory kill and offers to raise `memory` for you; see
[Launcher configuration]({% link configuration/launcher.md %}).

### Out-of-memory kills during a session

If sessions keep being killed for running out of memory — because the agent, a build, or a test run needs more than the
VM has — you can let the launcher raise the live limit while a later session runs, instead of waiting for the
after-session offer each time. Enable auto-grow in the project config:

<!-- doc-example: config -->
```yaml
# .agents-sandbox/config.yaml
memory-autogrow:
  enabled: true
```

The launcher then raises the live limit by 5 % whenever the guest is at 80 % of its limit with at most 1 GiB free,
up to a ceiling of 50 % more than the memory the run applied (rounded up to a whole GiB) or `memory-autogrow.max` when
you set it, capped at the VM's boot maximum. The steps are small, so a very fast allocation can still be killed; the
offer to raise `memory` after the session stays the fallback. After a session that grew memory, the launcher asks
whether to make the larger value permanent; the question is interactive, so a non-interactive run writes nothing, and
the growth stays unpersisted. An unpersisted growth is lowered back on the next launch, which resolves a memory value
even when you never set one; if you explicitly set `memory` to empty, it lasts until the VM is recreated or you set one.

Raise `memory-autogrow.max` rather than `memory` when you pinned the ceiling under the VM's boot maximum and the VM
still runs out of memory at it: an explicit maximum does not move when `memory` does, so raising `memory` alone leaves
the ceiling where it was. That raise does nothing once the boot maximum is the effective ceiling — either the explicit
maximum is already at it, or the live VM already runs at it — the effective ceiling stays at the boot maximum, and
raising the key alone does not recreate the VM with a larger one.
Raise `memory` instead when you want a larger starting limit for every session — and, when no explicit maximum pins
it, a higher ceiling too. See
[Launcher configuration]({% link configuration/launcher.md %}#resource-limit-detection-and-the-raise-proposal).

## Slow filesystem, compilation, or sandbox commands

If `git`, a package manager, or a compiler runs much slower inside the sandbox than on your machine, the cause is usually
where the files live. `/workspace` (your project) and `/home/dev` (the persistent home volume) use microsandbox's shared
filesystem, which is tuned for throughput, not for many small files. Copying one large file there is fast; creating,
listing, or modifying thousands of small files is an order of magnitude or more slower than on the sandbox's own disk or
in `/tmp`.

Approximate costs measured in one sandbox on a 16-core host:

| Operation, inside the sandbox | `/tmp` (memory) | `/var/tmp` (sandbox disk) | `/workspace` or `/home/dev` |
| --- | --- | --- | --- |
| Create 3,000 files of 4 KiB | 0.04 s | 0.14 s | 1.3 s |
| `git add` 3,000 files | — | 0.4 s | 3.7 s |
| Write a 512 MiB file | 377 MB/s | 442 MB/s | about 600 MB/s |

Tools that write many small files pay this cost: a compiler's build cache, a package manager's store, and lock files.
Move the caches and build output that can live elsewhere onto the sandbox's own disk. Set these as environment variables
in `.agents-sandbox/env` in your project:

| Language or tool | What to move | Example |
| --- | --- | --- |
| Go | build cache | `GOCACHE=/var/tmp/go-build` |
| Rust (Cargo) | build output | `CARGO_TARGET_DIR=/var/tmp/cargo-target` |
| Node (npm, Yarn) | package download cache | `npm_config_cache=/var/tmp/npm-cache`, `YARN_CACHE_FOLDER=/var/tmp/yarn-cache` |
| Python (pip, uv) | wheel cache, bytecode | `PIP_CACHE_DIR=/var/tmp/pip-cache`, `UV_CACHE_DIR=/var/tmp/uv-cache`, `PYTHONPYCACHEPREFIX=/var/tmp/pycache` |
| Java (Gradle, Maven) | dependency and build cache | `GRADLE_USER_HOME=/var/tmp/gradle`, `MAVEN_OPTS=-Dmaven.repo.local=/var/tmp/m2` |
| C and C++ (ccache) | compiler cache | `CCACHE_DIR=/var/tmp/ccache` |
| Ruby (Bundler) | gem install path | `BUNDLE_PATH=/var/tmp/bundle` |
| .NET (NuGet) | package cache | `NUGET_PACKAGES=/var/tmp/nuget` |

A few tools take a config command or a flag instead of an environment variable: run `pnpm config set store-dir
/var/tmp/pnpm-store`, or point a build at `/var/tmp` with `cmake -B /var/tmp/build` or `bazel --output_base=/var/tmp/bazel`.
Put one `KEY=value` per line in `.agents-sandbox/env`, for example:

```shell
# .agents-sandbox/env
GOCACHE=/var/tmp/go-build
CARGO_TARGET_DIR=/var/tmp/cargo-target
```

Prefer `/var/tmp` over `/tmp` for a cache: `/tmp` is faster because it lives in the sandbox's memory, but `tmp-size`
caps it (2 GiB by default, or half `memory` when that is smaller), so a build that stages large temporary files there
can exhaust it. `/var/tmp` lives on the sandbox's root disk.

`/var/tmp` is world-writable and keeps its contents across a stop and start, so give each tool its own subdirectory (as
in the table) rather than writing at the top level. Do not point `TMPDIR` at `/var/tmp` itself for the same reason:
another account can create a name there first, and files left behind outlive a stop and start. If a tool overflows
`/tmp`, create a private directory (for example `/var/tmp/dev-tmp`, owned by you, from a
[startup hook]({% link configuration/home-provisioning.md %})) and set `TMPDIR` to it.

The root disk is small by default — `disk-size` is about 4 GiB unless you set it — so a cache of tens of GiB fills it.
Raise it for the project:

<!-- doc-example: config -->
```yaml
# .agents-sandbox/config.yaml
disk-size: 16G
```

The launcher also watches the root disk, the `/workspace` write quota (`workspace-quota`), and `/tmp` (`tmp-size`) after
every session and offers to raise whichever runs short; see
[Launcher configuration]({% link configuration/launcher.md %}). A change to `env` needs a new sandbox, so the next run
recreates it once.

Dependencies that must sit inside the project — `node_modules` in particular — still pay the cost and cannot be relocated
this way; a [host mount]({% link configuration/mounts.md %}) is the alternative when a tool insists on that location.

If the delay is before anything has run — the `agents-sandbox` command itself is slow to start — the sandbox is usually
rebuilding its runner image instead; see [Runner Image]({% link runner-image.md %}).

## Config not applying

If your config files aren't being picked up:

1. Verify the file exists in the right location:

   ```console
   ls ~/.config/agents-sandbox/config.yaml
   ls .agents-sandbox/config.yaml
   ```

2. Check valid syntax:

   ```console
   # For YAML files
   python3 -c "import yaml; yaml.safe_load(open('config.yaml'))"
   
   # For JSON/JSONC files
   python3 -c "import json; json.load(open('config.json'))"
   ```

3. Check that CLI flags aren't overriding your config (flags always win).

4. Check that the project config is approved: a changed `.agents-sandbox/` is ignored until you approve it (see
   ["project config requires approval"](#project-config-requires-approval)).

5. Use `--log-level verbose` to see which config files were loaded:

   ```console
   agents-sandbox run --log-level verbose
   ```

## "project config requires approval"

A run without a terminal found `.agents-sandbox/` that you have not approved, so it did not start. Run
`agents-sandbox` once in a terminal in the same checkout, review the listed files, and choose **Approve**. See
[Approving project config changes]({% link configuration/launcher.md %}#approving-project-config-changes).

The warning "the project config changed and is not approved, so it is ignored for this command" — or "the
project config is not approved yet" on a first run — has the same cause: that command ran without your project
config.

## "project config changed since it was approved"

A file in `.agents-sandbox/` (or a file `home:` copies from the checkout) changed after you approved the project
config and before the run used it, often because the agent in a running sandbox edited it. The run stopped before
it started the sandbox and did not build an image from a changed `Dockerfile`, so the sandbox never saw the changed
file. Run `agents-sandbox` again: it shows the change and asks for approval.

## Image build fails

Docker build failures are usually due to:

1. **Network issues** — The base image downloads packages from the internet. Ensure outbound access:

    ```console
    curl -fsSL https://debian.org | head -c 100
    ```

    If the failure is apt's `returned a non-zero code: 100`, see
    [Package downloads fail](#package-downloads-fail-with-returned-a-non-zero-code-100).

2. **Docker daemon memory** — Large builds may need more memory:

    ```console
    docker info | grep "Total Memory"
    ```

3. **Custom Dockerfile errors** — If using a project Dockerfile, build it manually to isolate the issue:

    ```console
    docker build -f .agents-sandbox/Dockerfile -t test-image .
    ```

If an older image or updater state reports `Release vuser-provided not found`, update agents-sandbox and rebuild the
runner image. `user-provided` identifies an agent that was previously found in a custom base; it is not a valid release
version. A rebuilt image will keep an agent supplied by the base, or install a real resolved release if that binary is
no longer present.

### Package downloads fail with "returned a non-zero code: 100"

`100` is apt's general error code. When the build log also shows `Temporary failure resolving ...`,
`Some index files failed to download`, or `Failed to fetch`, the build could not reach its package mirror. The build
runs on your host's engine, so a broken or IPv6-only resolver there causes this. agents-sandbox prints the failing
step's last output after such an error, so the apt message appears in the failure.

If your network reaches the internet only through an HTTP proxy, start `agents-sandbox` with the proxy variables set
(`HTTP_PROXY`, `HTTPS_PROXY`, `FTP_PROXY`, `NO_PROXY`, `ALL_PROXY`, or their lowercase forms). The launcher forwards the
ones present in its environment to the build as build args, which is how the engine passes a proxy to the commands that
download packages. A proxy configured only inside the engine's service environment does not reach a build the launcher
starts.

Reproduce it outside agents-sandbox:

```console
docker run --rm debian:trixie-slim apt-get update
```

If that also fails, give the engine a working resolver. Add one to your Docker Engine's `daemon.json` and restart the
engine:

```json
{ "dns": ["1.1.1.1", "8.8.8.8"] }
```

This applies to both builders agents-sandbox uses, and it is the fix for the managed step that installs the base tools
(the one that failed in the example), which you cannot edit. If only the IPv6 path is broken and the failing `apt-get`
is one you wrote in your project Dockerfile, ask apt to use IPv4 there instead: add `-o Acquire::ForceIPv4=true` to
each `apt-get` line in that Dockerfile.

apt already retries a transient failure three times, so raising `Acquire::Retries` rarely helps. On `apt-get update`,
a `W:` line marks a failure apt tolerates; the build then fails in the `apt-get install` step that follows.

### The base image cannot be found

If the build fails before it runs any of your steps because the engine could not find an image named in a `FROM`, the
engine is being asked to resolve a name with no registry in it. agents-sandbox pulls its own base under its full name
(`docker.io/library/debian:trixie-slim`), so that name comes from your project Dockerfile or from a base it starts from.
Docker Engine assumes Docker Hub and never fails this way; podman does when it has no search registries:

```console
Error: short-name "debian:trixie-slim" did not resolve to an alias and no unqualified search
registries are defined in "/etc/containers/registries.conf"
```

Either fix works: name the registry in the `FROM`, such as `FROM docker.io/library/debian:trixie-slim`, or tell podman
which registry to search by adding it to `registries.conf`:

```toml
unqualified-search-registries = ["docker.io"]
```

`short_name_mode = "permissive"` on its own does not help while that list is empty.

When the build reports `base image not found or not logged in` for a name that already carries a registry, the registry
rejected the pull instead: the image does not exist, it is private, or you are not logged in to it. The registry's own
message follows, such as `pull access denied`, `unauthorized: …`, or `denied: …`. Fix the name and retry, or log in to
that registry (`docker login <registry>`) before building again.

A base image in a private registry (Artifactory, GitHub Container Registry, a company mirror) needs no manual
`docker pull`. The launcher sends the registry credentials the `docker` CLI would use: it reads the Docker CLI config
(`~/.docker/config.json`, or the directory `DOCKER_CONFIG` names), including a `credsStore` such as `desktop.exe` on WSL
or `osxkeychain` on macOS and per-registry `credHelpers`. If `docker pull <image>` works in your shell, the build can
pull the image too.
