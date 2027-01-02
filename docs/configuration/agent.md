---
title: Agent configuration
description: "Select and configure the coding agent run by agents-sandbox: OpenCode 2, Claude Code, Codex, pi, and the other built-in agents."
layout: default
parent: Configuration
nav_order: 60
---

# Agent configuration

agents-sandbox is agent-aware. A `--agent <name>` flag on `run`, `shell`, `build`, `volume`, `stop`, and `kill`
selects the coding-agent profile to run, build, provision, or manage. The agent can also be selected via the `agent`
config key or the `AGENTS_SANDBOX_AGENT` environment variable.

## Built-in agents

These agents ship as built-in profiles:

- **`opencode2`** (default) — OpenCode 2 (beta), installed from its upstream installer (`https://opencode.ai/v2/install`); the
  opencode update API's `latest` channel is used for upgrade checks and unpinned builds. Daemon-based with serve/attach,
  worktree sessions. It owns its own launcher config namespace (`~/.config/agents-sandbox/opencode2/` and
  `.agents-sandbox/opencode2/`). Its VM config path and host drop-in stay `~/.config/opencode/`, and the runner image
  also provides the `opencode` command as an alias for `opencode2` inside the sandbox.
- **`pi`** — the pi coding agent, run interactively; upgrade checks via `pi.dev`.
- **`claude-code`** — Anthropic's Claude Code, run interactively; upgrade checks via the npm registry. `/workspace` is
  [pre-trusted](#workspace-is-pre-trusted).
- **`codex`** — OpenAI's Codex CLI, run interactively; upgrade checks via GitHub releases. The image sets three
  defaults in Codex's system config, `/etc/codex/config.toml`:
  - The startup update check is off (`check_for_update_on_startup = false`), because agents-sandbox offers upgrades
    itself.
  - Codex's own command sandbox is off (`sandbox_mode = "danger-full-access"`), because the VM already isolates it.
    Codex still asks for approval according to its `approval_policy`.
  - `/workspace` is a trusted folder (`[projects."/workspace"] trust_level = "trusted"`); see
    [`/workspace` is pre-trusted](#workspace-is-pre-trusted).

  These are defaults, Codex's lowest config layer, so every other layer overrides them: a
  [config snippet](#config-snippet-merge) or the opt-in host drop-in of `config.toml`, the repository's
  `.codex/config.toml`, a `default_permissions` permission profile, and an agent argument such as
  `agents-sandbox --agent codex -- --sandbox workspace-write`. The image writes `/etc/codex/config.toml` last, so a
  custom base image's own copy of that file is replaced.

  Codex runs without its shared background server (`--no-daemon`), which would otherwise install its own copy of
  Codex next to the pinned one. Two consequences follow:
  - Forwarding `--remote` is rejected (`--no-daemon cannot be used with --remote`).
  - The flag exists since Codex 0.156.0, so a codex older than that fails to start. This applies to an
    `--agent-version` pin, which persists across runs, and to a codex a custom base image provides.
- **`hermes`** — Hermes Agent, installed from its official installer at a pinned release tag and run interactively;
  upgrade checks via its GitHub releases.
- **`oh-my-pi`** — [Oh My Pi](https://github.com/can1357/oh-my-pi) (binary `omp`), installed from its standalone GitHub
  release binary after its checksum is verified, and run interactively; upgrade checks via its GitHub releases. Its
  startup update check is turned off through a launcher-owned `--config` overlay, because agents-sandbox offers upgrades
  itself. The binary is about 275 MB, so its runner image is larger than the others.
- **`kimi-code`** — [Kimi Code CLI](https://github.com/MoonshotAI/kimi-code) (binary `kimi`), installed from its
  standalone GitHub release binary after its checksum is verified, and run interactively; upgrade checks via the npm
  registry. Its update check is turned off (`KIMI_CODE_NO_AUTO_UPDATE=1`), because agents-sandbox offers upgrades
  itself. The binary is about 194 MB.
- **`qwen-code`** — [Qwen Code](https://github.com/QwenLM/qwen-code) (binary `qwen`), installed from its standalone
  GitHub release (which bundles its own Node) after its checksum is verified, and run interactively; upgrade checks via
  the npm registry. Its update check is turned off through a system settings file baked into the image
  (`QWEN_CODE_SYSTEM_SETTINGS_PATH` points at it under `/opt/agents-sandbox`), because agents-sandbox offers
  upgrades itself. The release unpacks to about 326 MB.
- **`goose`** — [Goose](https://github.com/aaif-goose/goose), installed from the static (musl) binary of its GitHub release and run
  interactively; upgrade checks via its GitHub releases, taking the newest one whose Linux archives are published.
  Goose publishes no checksums for its release assets, so the binary is fetched over HTTPS from the pinned release tag
  without a checksum check. The Linux release has no `goose update` subcommand and performs no automatic update check,
  so there is nothing to turn off. The binary is about 159 MB.
- **`grok-build`** — xAI's [Grok Build](https://x.ai/cli) (binary `grok`), installed from the static release binary xAI hosts (with
  the storage bucket xAI's installer uses as a fallback) and run interactively; upgrade checks via the npm registry.
  xAI publishes no checksums for the binaries it hosts, so it is fetched over HTTPS by its pinned version without a checksum
  check. Its auto-updater is turned off (`GROK_DISABLE_AUTOUPDATER=1`, and `auto_update = false` pinned in
  `/etc/grok/requirements.toml`), because agents-sandbox offers upgrades itself. The binary is about 208 MB.
- **`mistral-vibe`** — Mistral's [Vibe](https://github.com/mistralai/mistral-vibe) (binary `vibe`), installed from PyPI and run
  interactively; upgrade checks via PyPI. The image fetches a pinned, checksum-verified uv, which installs a managed
  CPython 3.14 and the pinned `mistral-vibe` release under `/opt/agents-sandbox/mistral-vibe`, with its Python
  dependencies held to the versions in that release's `uv.lock`; uv itself is not shipped. Its update check is turned
  off (`VIBE_ENABLE_UPDATE_CHECKS=false`, which outranks the user's `config.toml`), because agents-sandbox offers
  upgrades itself, and it uses the system trust store (`VIBE_ENABLE_SYSTEM_TRUST_STORE=true`), which carries the
  sandbox's TLS-interception CA, so secret substitution works. The install is about 585 MB.

> **Experimental agents:** `opencode2`, `pi`, `claude-code`, and `codex` are the tested agents. Every other built-in
> profile is **experimental** — not well tested with agents-sandbox.
> The launcher prints a notice when an experimental agent is selected.

`--worktree` and `--serve-only` are rejected for every agent other than `opencode2` (they run no daemon); they run through the
interactive TUI instead. Passing an unsupported `--agent` name reports the advertised names in its error message; the
removed `opencode` name reports its removal in 0.9.0 and names `opencode2` as the replacement.

> **Note:** opencode2 server auth — v2's `serve` requires HTTP basic auth on every `/api/*` route and would otherwise generate a
> random password the launcher cannot know. The runner image therefore bakes a fixed `OPENCODE_SERVER_PASSWORD`, and the
> health probe, worktree API calls, and in-VM attach client all use it. v2 hardcodes the basic-auth username to
> `opencode` (there is no `OPENCODE_SERVER_USERNAME`), so the fixed credential is `opencode:opencode` — what an
> external `--serve-only` client must present on the `/api/*` routes (see the [connect-desktop recipe]({% link recipes/connect-desktop.md %})). The
> root path and the static web UI are served without credentials; the `/api/*` routes and the `/openapi.json` document
> require the basic-auth credential.

Each agent owns its config directories, one subdir per agent under the tool's config base, in precedence order:

- **Generic user:** `~/.config/agents-sandbox/<agent>/` (e.g. `~/.config/agents-sandbox/opencode2/`)
- **Project group:** `<group>/.agents-sandbox/<agent>/` (e.g. `~/projects/.agents-sandbox/opencode2/`, outer to inner for nested groups; see [Shared project groups]({% link configuration/secrets.md %}#shared-project-groups))
- **Per-slug user:** `~/.config/agents-sandbox/<slug>/<agent>/` (repo slug, shared by every clone; e.g. `~/.config/agents-sandbox/myproject-<hash>/opencode2/`)
- **Project:** `.agents-sandbox/<agent>/` (e.g. `.agents-sandbox/opencode2/`)

While no dir exists in any scope (and no legacy fallback applies), every `run` and `shell` prints an info line naming the
paths, so a fresh install shows where launcher config goes. Creating one silences it.

Group agent config dirs are approved by content per group directory, separately from project-config approval, and are
never written by the launcher: changing, adding, or removing a file under a consumed group agent config dir requires
re-approving that group, and applying commands (`run`, `shell`, `build`, `image build`) show the changed group inputs
in the approval prompt, or refuse without a terminal. `config agent`, `config provision`, and other non-applying
commands warn about and omit an unapproved group. `config agent` and fallback warnings label group dirs `group:` rather
than `user:`.

> **Note:** Legacy fallback, migrating from an older version — the `opencode2` launcher config dir is new. While **no**
> `opencode2` dir exists in **any** scope, `opencode2` reads the legacy `opencode` dir and warns on every run while it
> falls back. To migrate, **copy** everything you want `opencode2` to read from `~/.config/agents-sandbox/opencode/`
> into `~/.config/agents-sandbox/opencode2/` (and the group, per-slug user, and project equivalents). The scopes switch
> together: as soon as an `opencode2` dir exists in **any** of the generic user, group, per-slug user, or project scope,
> **all** scopes read their `opencode2/` dir and the warning stops — so copy everything in one go, because a
> partial `opencode2/` dir disables the fallback for the other scopes too and silently ignores the leftovers. One
> consequence: a group or per-slug `opencode2/` dir suppresses a generic `opencode/` fallback, because the single
> namespace choice spans every scope. The guest `~/.config/opencode/` path is never affected.

VMs, home volumes, and state are also scoped per agent: the sandbox name, home volume, and state file all carry the agent, so
switching agents no longer tears down the project sandbox and multiple agents can serve the same project concurrently
(see [Sandboxes]({% link sandboxes.md %}#identity-one-sandbox-per-checkout-and-agent)).

### `/workspace` is pre-trusted

Claude Code and Codex ask on first start whether you trust the folder they open. In the sandbox they do not ask
about `/workspace`: you chose that directory on the host when you started the sandbox, and the VM is the isolation
boundary. Because the folder is trusted, the repository's own agent config applies without asking, as it would after
you answered the question yourself — Codex loads its `.codex/` config, hooks, and MCP servers; Claude Code applies the
repository's `.claude/settings.json` permission rules, additional directories, and environment variables.

| Agent | Where the trust is set | To keep the folder untrusted |
| --- | --- | --- |
| `codex` | The image's system config, `/etc/codex/config.toml` (Codex's lowest config layer, never written at run time) | Set `trust_level = "untrusted"` for `[projects."/workspace"]` in a `codex/config.toml` snippet; Codex then opens the folder restricted |
| `claude-code` | `projects["/workspace"].hasTrustDialogAccepted` in `~/.claude.json` on the home volume, set only when the key is missing; every other key in that file is kept | Set that key to `false` in `~/.claude.json` inside the sandbox; agents-sandbox keeps an explicit value |

The trust covers `/workspace` and the repository rooted there, also when the agent starts in a subdirectory. Claude
Code looks for a trusted folder only up to the repository root, so a checkout nested inside `/workspace` (a sandbox
started outside the worktree) still asks.

### Claude Code's own setup and install state

Claude Code's theme and security setup would re-run in every fresh sandbox, because its record of having completed
setup lives in `~/.claude.json` — a login store that agents-sandbox never copies from your host. agents-sandbox
therefore pre-answers what it can, and keeps every value Claude Code itself recorded:

- `hasCompletedOnboarding: true` in `~/.claude.json` — Claude Code goes straight to its prompt on a fresh sandbox
  instead of repeating the text-style and security setup. It is set whenever the key is missing, on an existing home
  volume too. If you set it to `false` inside the sandbox, agents-sandbox keeps your value and the setup asks again.
- `DISABLE_INSTALLATION_CHECKS=1` in the runner image's environment, Claude Code's own switch (claude-code 2.1.358
  verified) to skip its installation checks: without it, its `/status` and `claude doctor` report the `claude`
  command at `~/.local/bin/claude` as missing or broken and the state file's install method as not matching the
  running install, and point you at `claude install`, which would download an unpinned Claude Code into the sandbox.
  The runner image pins the baked claude-version and resolves upgrades itself, so the launcher sets no install-method
  state key and lays no `~/.local/bin/claude` wrapper; the pinned binary stays at `/opt/agents-sandbox/bin/claude`.
  Do not run `claude install` or `claude update` inside the sandbox.

One of Claude Code's own questions this does not pre-answer: on a fresh home volume it asks once to make auto mode
your default permission mode — even when your settings name another mode, such as an imported `acceptEdits`. Answer
`No, keep accept edits` (or press Esc) to keep your mode; Claude Code remembers the answer, so it asks only on a fresh
home volume. agents-sandbox does not silence this ask, because no `~/.claude.json` state key suppresses it
(verified in the sandbox on claude-code 2.1.358) and the launcher keeps such a claude setup choice yours.

## Config snippet merge

agents-sandbox provisions a single agent config into the VM. No embedded provider or permission config is shipped.
Instead, the agent config is assembled from **snippet files** that match the agent's snippet pattern, collected from the
agent config directories (generic user, project groups outer to inner, per-slug user, project), and written to the agent's VM config path:

> **Warning:** never put an API key or token into a snippet, or any other file in these config directories: everything
> there is copied into the VM as plain text — snippets merged, and the [verbatim mirror](#verbatim-config-directory-mirror)
> verbatim. Declare the key as a secret on the host and reference it in the snippet (for example `{env:NAME}` for
> opencode2, `api_key_env` for kimi-code); see [Secrets]({% link configuration/secrets.md %}).

- **opencode2** — snippets match `opencode*.json*` (e.g. `opencode-model.json`, `opencode-permissions.jsonc`) in the
  `opencode2/` launcher config dirs (or the legacy `opencode/` fallback) and merge to
  `/home/dev/.config/opencode/opencode.jsonc`.
- **pi** — snippets match `settings*.json*` in the `pi/` subdir; merged to `/home/dev/.pi/agent/settings.json`.
- **claude-code** — snippets match `settings*.json*` in the `claude/` subdir; merged to `/home/dev/.claude/settings.json`.
- **codex** — snippets match `config*.toml` in the `codex/` subdir (e.g. `config-model.toml`); merged to
  `/home/dev/.codex/config.toml`, written as TOML.
- **hermes** — snippets match `config*.yaml` in the `hermes/` subdir; merged to `/home/dev/.hermes/config.yaml`,
  written as YAML.
- **oh-my-pi** — snippets match `config*.{yml,yaml}` in the `oh-my-pi/` subdir (e.g. `config-model.yml`); merged to
  `/home/dev/.omp/agent/config.yml`, written as YAML. omp falls back to `config.yaml`, so both names are reserved for
  the merged output.
- **kimi-code** — snippets match `config*.toml` in the `kimi-code/` subdir (e.g. `config-provider.toml`); merged to
  `/home/dev/.kimi-code/config.toml`, written as TOML.
- **qwen-code** — snippets match `settings*.json*` in the `qwen-code/` subdir (e.g. `settings-model.json`); merged to
  `/home/dev/.qwen/settings.json`.
- **goose** — snippets match `config*.{yml,yaml}` in the `goose/` subdir (e.g. `config-provider.yaml`); merged to
  `/home/dev/.config/goose/config.yaml`, written as YAML.
- **grok-build** — snippets match `config*.toml` in the `grok-build/` subdir (e.g. `config-ui.toml`); merged to
  `/home/dev/.grok/config.toml`, written as TOML.
- **mistral-vibe** — snippets match `config*.toml` in the `mistral-vibe/` subdir (e.g. `config-model.toml`); merged to
  `/home/dev/.vibe/config.toml`, written as TOML.

Matching files are parsed and **deep-merged** into one config document. The generic user directory is merged first,
then project group directories outer to inner, then the per-slug user directory, then the project directory; within
each directory files are merged in alphabetical order, so later files override earlier ones.
JSON-family snippets keep their object member order, which matters for opencode's `permission` object, where the last matching rule wins. A
key that a later file sets again moves after the earlier file's other keys, and a later file's new keys follow in that
file's order, so a later file overrides a rule the way opencode 2.x (`opencode2`) does when it layers its own config files.
Snippet parsing supports JSON, JSONC, JSON5, YAML, and TOML, chosen by file extension (YAML only applies to agents whose
pattern includes YAML extensions, e.g. a pattern like `pi-*.{json,yaml}`). JSON-family snippets decode whole numbers in
`[-2^63, 2^64-1]` as exact integers; a finite decimal or exponent whole number outside that range decodes as a
floating-point number when it fits a finite `float64`, while one that overflows `float64` and a hexadecimal number outside
the range are rejected. The merged config is written as TOML when the
agent's VM config path ends in `.toml` (codex, kimi-code, grok-build, mistral-vibe), as YAML when it ends in `.yaml`/`.yml` (hermes, oh-my-pi, goose), and as JSON otherwise.

If no snippet files exist, no merged config is produced.

A snippet that matches the pattern but cannot be read or parsed is skipped, not fatal: at startup the
launcher names it in a warning and leaves it out of the merge, while `agents-sandbox config agent` reports
it as an error. When every matching snippet fails to read or parse, `agents-sandbox config agent` reports
that no snippet could be merged.

Run `agents-sandbox config agent` to print the merged config that would be provisioned into the VM.

> **Note:** the merged config is written to the agent's VM config path (for opencode2, `opencode.jsonc`, the last file
> opencode2 loads: `opencode.json` < `opencode.jsonc`), so it always wins the deep merge. The other
> files of the config-file family (for opencode2: `config.json`, `opencode.json`, …) are removed from the VM so a stale
> copy of any of them cannot shadow it. config.json is the v1 name opencode2 does not read any more; it stays a family
> name only so the launcher keeps cleaning it up and never mirrors or imports a host copy. Cleanup skips a main config or sibling covered by a configured bind mount,
> since the mounted path may refer to a host file; a path that only lands there through a symlink is skipped too.

### Settings the agent writes itself

agents-sandbox owns only the keys it writes into the agent's main config file (the merged snippets, or without
snippets the drop-in copy of your host file). Settings the agent saves there inside the VM — a model chosen with
`/model`, codex's folder trust, goose's telemetry answer — stay on the home volume across runs. On each start,
agents-sandbox sets every key it writes to its own value again — so a setting from a snippet, such as a
`permissions.deny` entry or codex's `sandbox_mode`, cannot be changed from inside the VM for good — and removes a key
it wrote last time but no longer writes. Every other key is left alone. When the file already holds the launcher's
values, it is not touched at all, so its formatting and comments survive. If the main config or its recorded base is
at or beneath a configured bind mount — lexically or only through a symlink — reconciliation leaves both untouched to
protect the mounted host files. Outside configured
bind mounts, a file that is not valid JSON, TOML, or YAML is replaced by the launcher's content. To make an in-VM setting portable across projects and machines, put
it in a snippet, or let [learn mode]({% link learn-your-setup.md %}) propose it.

See the [permissions example](#example-permissions) for a concrete snippet.

### Claude Code MCP servers

Claude Code reads its user-scope MCP servers from `mcpServers` in `~/.claude.json`. Put a `{"mcpServers": {...}}` file
at `claude/mcp.json` in any launcher config dir — `~/.config/agents-sandbox/claude/`,
`~/.config/agents-sandbox/<slug>/claude/`, or `.agents-sandbox/claude/`. Later scopes win whole server entries by name.
Each start merges the result into user-scope `mcpServers` of the VM's `~/.claude.json`, beside claude-code's state
defaults. The launcher owns only the server entries it writes, each as a whole: every other key and every server added
in the VM under another name stays, a changed entry is replaced whole, and a server dropped from `mcp.json` is removed
on the next start using a base recorded on the home volume. `mcp.json` is not mirrored to `~/.claude/mcp.json`. A
missing `mcp.json` is ignored. A valid JSON object without an `mcpServers` key, such as `{}`, contributes no entries
and is not a warning; a server it no longer supplies is removed unless another scope still supplies it. A `mcp.json`
that cannot be read or whose `mcpServers` value is not a JSON object is named in a warning. On such a start the servers
and the recorded base stay as they are: the launcher replaces or removes server entries only once every `mcp.json`
that exists was read and decoded, so a broken file cannot drop servers an earlier start wrote.
The VM file is written only when the result differs, preserving exact numbers; a `~/.claude.json` that cannot be read
or is not a JSON object is left alone with a warning. A change that a running Claude Code writes to `~/.claude.json` at
the very moment the launcher rewrites it can be lost (the launcher writes only when the merged file changed, whether a
server entry changed or a state default the launcher fills in was missing).

With `experimental.strict-config-transfer` on, "Learn from my host setup" imports the user- and local-scope MCP servers
of the host's `~/.claude.json` (local wins per name) into this per-slug `claude/mcp.json`. Header tokens
[become secrets]({% link learn-your-setup.md %}); servers with a member such as `headersHelper` or `oauth`, or with a
credential that has no host to scope it to, stay on the host with the reason. The import takes over only the admitted server fields and never copies the rest of the state
file. Without a terminal the `settings.json` settings still import and the servers are left out and reported.

To add a server by hand inside the sandbox instead, run
`claude mcp add --scope user --transport http <name> <url>`; servers under names the launcher does not own stay in the
file. Keep credentials out of `mcp.json` as for every file in these config directories — see
the warning in [Config snippet merge](#config-snippet-merge) — and reference them through the environment or
[Secrets]({% link configuration/secrets.md %}).

```json
{
  "mcpServers": {
    "docs": {
      "type": "http",
      "url": "https://mcp.example.com/mcp"
    }
  }
}
```

## Verbatim config directory mirror

Beyond the snippet merge, the `<agent>` config directories (`~/.config/agents-sandbox/<agent>/`,
`<group>/.agents-sandbox/<agent>/`, `~/.config/agents-sandbox/<slug>/<agent>/`, and `.agents-sandbox/<agent>/`) act as
a **1:1 verbatim mirror** of the agent's VM config directory. Every file and
subdirectory in them is copied verbatim into the VM, preserving its relative path (for opencode2: `tui.json`, `AGENTS.md`,
`agents/`, `commands/`, `themes/`, `plugins/`, `skills/`, `tools/`, …). This makes your whole agent setup available in
the VM without extra configuration.

Two families of files are *not* mirrored:

- Files matching the agent's snippet pattern (`opencode*.json*`, `settings*.json*`, `config*.toml`, …) are **deep-merged** (see [Config
  snippet merge](#config-snippet-merge)), never mirrored.
- The agent's config-file family (for opencode2: `config.json`, `opencode.json`, `opencode.jsonc`, …) is **reserved for
  the merged output** and never mirrored, so a mirror copy cannot shadow the merged snippet config. config.json is the
  v1 name opencode2 no longer reads; it stays in the family so a host copy is never mirrored and a stale VM copy is
  still removed.

Precedence when the same VM path is reachable from multiple sources:

`home:` > merged snippet config > verbatim mirror > drop-in provisioning

> **Note:** File modes — home mappings, the verbatim mirror, and the drop-in
> copy preserve ordinary Unix permission bits, including executable bits.
> Launcher scripts therefore remain directly executable in the VM.

The mirror is **always active**, independent of `provision-host-config`. Stale mirrored files (deleted from the host)
are left in place in the VM. Run `agents-sandbox config agent` to list the mirror files, each shown as its host source
path → VM path. Previously non-pattern files in `<agent>/` were silently ignored; they are now mirrored verbatim.

## Drop-in provisioning (opt-in)

Beyond the snippet merge, the launcher can **copy the active agent's config + credential files from the host into the
VM**, driven by a per-agent gitignore-style include-list manifest (provision rules). This is **off by default**: host
config, credentials included, is not dropped into the VM until you opt in with `provision-host-config: true`. With the
experimental learn gate on, a first run offers a guided path (off by default; enable it with
`AGENTS_SANDBOX_EXPERIMENTAL_LEARN_MODE=true` or `experimental.learn-mode: true`). `agents-sandbox run --learn` needs no
setting and derives a managed config from a real session without copying the host files in unasked.

The drop-in copy is scoped to the agent's settings and, for opencode2, its credential file. Runtime state is not copied:

- **opencode2** — `~/.config/opencode/**` (excluding `node_modules/`, `package*.json`, `.gitignore`, the top-level `config.json`,
  which is the v1 name opencode2 no longer reads, and `service.json`, which holds the password of an
  `opencode serve --service` on the host; every run tries to remove a stale copy of both from the VM unless a configured
  bind mount covers it or a `home:` entry provides it, and the config-dir mirror can provide `service.json` only) plus
  `~/.local/share/opencode/auth.json`.
  `node_modules/` is not copied because packages built on your machine do not run reliably in the Linux VM. When
  `~/.config/opencode/package.json` lists `dependencies`, `agents-sandbox run` warns that plugins importing them will
  not load; install them inside the VM as described in
  [Install Opencode Plugin Dependencies]({% link recipes/opencode-plugin-dependencies.md %}). `opencode2` reads
  credentials from its own database and ignores the copied `auth.json` in a new sandbox; see
  [GitHub Copilot with opencode2]({% link configuration/secrets.md %}#github-copilot-with-opencode2).
- **pi** — from `~/.pi/agent`: `settings.json`, `keybindings.json`, the instruction files (`AGENTS.md`,
  `AGENTS.override.md`, `CLAUDE.md`, `SYSTEM.md`, `APPEND_SYSTEM.md`), and the `extensions/`, `skills/`, `prompts/`,
  and `themes/` directories. `auth.json` (saved keys and `/login` credentials), `models.json` and `mcp.json` (which
  can hold literal keys and headers), `mcp-auth.json`, and sessions are not copied. Under
  [learn mode]({% link learn-your-setup.md %}), its strict import reads the reviewed rows of the `models.json` and
  `mcp.json` drop-ins beside the settings, and a learning session saves its `settings.json` changes into the per-slug
  config.
- **claude-code** — from `~/.claude`: `settings.json`, `CLAUDE.md`, and the `commands/`, `agents/`, and `skills/`
  directories (runtime state and the machine-managed `.credentials.json` are not copied). `settings.json` can hold keys
  and tokens in its `env` block, which are copied with it.
- **codex** — from `~/.codex`: `config.toml`, `AGENTS.md`, `AGENTS.override.md`, and the `skills/` directory
  (sessions, logs, and the `auth.json` login cache are not copied). `~/.codex/prompts/` is not copied either:
  Codex removed custom prompts in version 0.118.0 (openai/codex
  [#16115](https://github.com/openai/codex/pull/16115), March 2026), and 0.118.0 and newer read nothing in that
  directory. `config.toml` can hold a provider's
  `experimental_bearer_token` and MCP servers' `env` and `http_headers`, which are copied with it.
- **hermes** — `~/.hermes/config.yaml` (the rest of `~/.hermes` — `state.db`, `sessions/`, `memories/`, `skills/` — is
  runtime state and is not copied; credentials in `~/.hermes/.env` are never copied). `config.yaml` can hold a
  `model.api_key` and MCP servers' `env` and `headers`, which are copied with it.
- **oh-my-pi** — `~/.omp/agent/config.yml` or `config.yaml` (the rest of `~/.omp` — sessions, `agent.db`, the
  extracted native addon — is runtime state and is not copied; `models.yml` and `~/.omp/agent/.env` can hold literal
  provider keys and are never copied).
- **kimi-code** — `~/.kimi-code/tui.toml` and `~/.kimi-code/AGENTS.md` only. `config.toml` is not copied, because it
  keeps literal provider keys (`api_key`, `[providers.<id>.env]`) beside its settings; nor are `mcp.json` (MCP
  headers and env can hold tokens), the `credentials/` logins, or runtime state. Put Kimi settings in `config*.toml`
  snippets instead (see [Config snippet merge](#config-snippet-merge)).
- **qwen-code** — from `~/.qwen`: `QWEN.md`, `AGENTS.md`, and the `commands/`, `skills/`, `agents/`, and `workflows/`
  directories. `settings.json` is not copied, because `/auth` saves API keys into its `env` section beside the
  settings; nor are `.env` (environment variables, typically keys), the `oauth_creds.json` and `mcp-oauth-tokens.json`
  logins, `extensions/` (each extension keeps its settings, including secret ones, in a `.env`), or runtime state. Put Qwen settings in `settings*.json` snippets instead (see
  [Config snippet merge](#config-snippet-merge)).
- **goose** — from `~/.config/goose`: `permission.yaml`, the global context files `.goosehints` and `AGENTS.md`, and the
  `prompts/` and `recipes/` directories. `config.yaml` is not copied, because an extension's `envs` and `headers` can
  hold tokens beside its settings; nor are the `custom_providers/` definitions (an inline `api_key` and headers),
  `secrets.yaml` (where goose keeps secrets as plain text when there is no system keyring), `history.txt`, or runtime
  state. Put Goose settings in `config*.yaml` snippets instead (see [Config snippet merge](#config-snippet-merge)).
- **grok-build** — the global rules files in `~/.grok/` (`AGENTS.md`, `Agents.md`, `AGENT.md`, `CLAUDE.md`,
  `Claude.md`), `~/.grok/skills/`, `~/.grok/sandbox.toml`, and `~/.grok/workflows/` only. `config.toml` is not copied,
  because a model's `api_key` and MCP server headers can sit beside its settings; nor are the `auth.json` login,
  `hooks/` (they run host commands) and `plugins/` (they can bundle MCP configs), the cloud-synced `requirements.toml`
  and `managed_config.toml`, the trust stores, or runtime state. Put Grok settings in `config*.toml`
  snippets instead (see [Config snippet merge](#config-snippet-merge)).
- **mistral-vibe** — from `~/.vibe`: `AGENTS.md` and the `agents/`, `prompts/`, and `skills/` directories. `config.toml`
  is not copied, because MCP server and provider headers and an MCP server's `env` can hold tokens beside its settings;
  nor are `.env` (where Vibe stores an API key), `hooks.toml` (hooks run host commands), the trust store, or runtime
  state. Put Vibe settings in `config*.toml` snippets instead (see [Config snippet merge](#config-snippet-merge)).

Precedence: the merged snippet config and any `home:` mappings override the drop-in copy for the same VM path.

When snippets exist in any scope (a project's `.agents-sandbox/<agent>/` snippet alone is enough), the drop-in copy of
the config-file family is skipped entirely (see [Config snippet merge](#config-snippet-merge)) so host config cannot
override the merged snippets. For opencode2 that includes a host `opencode.json`, and for oh-my-pi a host `config.yml`
and `config.yaml`. Non-config files — e.g. plugins, custom commands, themes — are still copied.

To switch from your agent's own config to `agents-sandbox/<agent>` snippet provisioning, create snippet files in the
user, group, or project snippet directories (see [Config snippet merge](#config-snippet-merge)). Once a snippet matching the
agent's pattern exists, it wins over the host config for the merged config path.

To turn the drop-in copy on (config **and** credentials), set `provision-host-config: true` in the launcher config:

<!-- doc-example: config -->
```yaml
provision-host-config: true
```

With it on, the whole host-config copy runs (for opencode2: the drop-in `~/.config/opencode/**` copy and `auth.json`),
while the snippet
merge and `home:` mappings keep working. Leaving it off — the default — skips that copy entirely, so only the snippet
merge and `home:` mappings apply.

### Switching the drop-in copy off again

Turning provisioning off does not wipe an existing home volume. The credentials copied in while provisioning was on stay
in it: rotate them, or replace the volume. On each setup, the main config is reconciled unless it or
its recorded base is covered by a configured bind mount. Other files in its config-file family are removed unless they are
covered by a configured bind mount or targeted by your explicit `home:` mappings. Copied files outside that family may
remain because the launcher keeps no inventory of the full host copy. Instead, `run` and `shell` offer a new home volume when the recorded one may hold a copy.
That is every volume a run with provisioning on used, and every volume created by an earlier agents-sandbox version.

The launcher asks while the selected agent has no running VM in this project; another agent's VM does not matter. A new home volume, as [`volume reset`]({% link commands.md %})
creates it, holds nothing from the old one: no copied settings, no sessions, no logins, and no changes made in the
sandbox. Settings and instruction files you want to keep can be imported from the host first, or afterwards with
`agents-sandbox run --setup` ([experimental]({% link learn-your-setup.md %})); sessions and logins are not imported. For
an agent other than your configured default, add `--agent <name>` to these commands.

- If you confirm, a stopped VM of that agent is removed, with anything installed in it. The old volume is kept, with
  everything in it; `agents-sandbox volume remove <name>` removes it now. `agents-sandbox volume prune` removes only eligible volumes, by
  default no volume younger than seven days.
- If you decline, the launcher does not ask about that volume again. `agents-sandbox volume reset` replaces it later.

With a running VM of that agent, or one whose status cannot be read, without a terminal, with `--yes`, or while the volume has an
unreviewed learning session, the launcher only warns and does not replace the volume; the normal setup still runs. An answer is also dropped with a warning if
the project changed while the question was open, the project-VM lock is busy, or a removal fails before any VM was
removed or found already gone. If a VM was removed or found already gone before a later removal fails, the run stops
with an error naming the affected VMs and failed removal and telling you to run again; the old home volume remains.

### Authentication: file copy vs. env-secret

> **Warning:** when drop-in provisioning is on, the opencode `auth.json` credential file is copied into the VM. If you
> prefer to deliver credentials exclusively through the env-secret mechanism (which never writes them into the VM, see
> [Secrets]({% link configuration/secrets.md %})), leave `provision-host-config` off (the default) or exclude the
> credential file. The env-secret channel remains fully supported and unchanged; this does not replace it.

To keep provisioning on but exclude `auth.json` from the drop-in copy, place a `home:` entry that overrides the
provisioned path (see [Home provisioning & startup hooks]({% link configuration/home-provisioning.md %})), or remove the
credential file from the host before running. The launcher does not inject host secrets in any other way; the env-secret
mechanism is the supported channel for secrets you do not want on disk in the VM.

For pi, claude-code, codex, hermes, oh-my-pi, kimi-code, qwen-code, goose, grok-build, and mistral-vibe, the drop-in copy does
not include credential files. pi, claude-code, hermes, oh-my-pi, and goose authenticate with env secrets instead;
codex logs in inside the VM, and kimi-code, qwen-code, grok-build, and mistral-vibe do either:

- **pi** — per-provider env vars, e.g. `ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, `GEMINI_API_KEY` (see pi's docs for the
  full list). Put them in an `env.secret` / `env.secret.yaml` file.
- **claude-code** — `ANTHROPIC_AUTH_TOKEN`, `ANTHROPIC_API_KEY`, or `CLAUDE_CODE_OAUTH_TOKEN`. Claude's login
  stores are machine-managed and not hand-provisioned, so env vars are the supported channel here. Don't sign in to a
  Console account with `/login` inside the VM: claude-code keeps that login's OAuth tokens in plain text in
  `~/.config/anthropic/credentials/default.json` on the home volume. Declare a Console API key as an
  `ANTHROPIC_API_KEY` env secret for `api.anthropic.com` instead; `/logout` removes a login `/login` stored. claude-code
  asks once whether to use an `ANTHROPIC_API_KEY` from its environment, preselecting **No**, and remembers the answer in
  the home volume; agents-sandbox therefore pre-approves the `${ANTHROPIC_API_KEY}` placeholder in `~/.claude.json`
  (`customApiKeyResponses`): the placeholder is the only value that variable takes in the VM and no real key can match
  it, so an injected key is taken without asking. The approval is written only while `~/.claude.json` holds no
  `customApiKeyResponses` yet, so an answer you already stored there — a stored **No** included — stays as it is, and a
  key you set another way still asks.
- **codex** — the interactive Codex CLI reads its login from `~/.codex/auth.json`, not from an env var, so you log in
  once inside the VM (see [Codex login](#codex-login)). The host `auth.json` is not copied because a ChatGPT login
  rotates its refresh token, and a second copy using it would sign the host out.
- **hermes** — the provider key Hermes is configured to use (`OPENAI_API_KEY`, `ANTHROPIC_API_KEY`,
  `OPENROUTER_API_KEY`, …), supplied through `env.secret`. Hermes reads the process environment, so nothing needs to be
  written into its `.env`.
- **oh-my-pi** — per-provider env vars, e.g. `ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, `GEMINI_API_KEY`, supplied through
  `env.secret`. omp reads the process environment, so nothing needs to be written into `~/.omp/agent/.env`.
- **kimi-code** — Kimi does not read a provider key from the process environment on its own. Name the variable in a
  provider snippet with `api_key_env`, and supply it through `env.secret`; or run `/login` once inside the VM, whose
  login persists on the home volume (see [Kimi Code login](#kimi-code-login)).
- **qwen-code** — the provider's key variable (`DASHSCOPE_API_KEY`, `OPENAI_API_KEY`, …), supplied through
  `env.secret`, with the provider in a `settings*.json` snippet; or `/auth` once inside the VM (see
  [Qwen Code login](#qwen-code-login)).
- **goose** — the provider's key variable (`ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, …), supplied through `env.secret`,
  with the provider and model in a `config*.yaml` snippet (e.g. `GOOSE_PROVIDER: anthropic` and `GOOSE_MODEL: …`). Goose
  reads a secret from the process environment before its secret store, so nothing needs to be written into
  `secrets.yaml`. Keep goose's settings in the snippet, including `GOOSE_TELEMETRY_ENABLED: false` (or `true`):
  what `goose configure` or the first-run telemetry prompt writes into `config.yaml` stays in the VM (see
  [Settings the agent writes itself](#settings-the-agent-writes-itself)), but only for this project. A key that `goose configure` stores in `secrets.yaml` on the home volume does persist, but the `env.secret`
  route keeps it out of the VM.
- **grok-build** — `XAI_API_KEY`, supplied through `env.secret` for `api.x.ai`; Grok uses it when no login is active.
  Or sign in once inside the VM with `grok login --device-auth` (or `/login` in the TUI) and finish the sign-in on your
  host; the login is stored in `~/.grok/auth.json` on the home volume and never copied from the host.
- **mistral-vibe** — `MISTRAL_API_KEY`, supplied through `env.secret` for `api.mistral.ai`; Vibe reads it from the
  process environment first. Or run `/login` once inside the VM and enter a key, which Vibe saves to `~/.vibe/.env` on
  the home volume as plain text. The Mistral-account sign-in keeps its tokens only in an OS keyring, which the VM does
  not have, so it is not available in the sandbox.
- **opencode2** — `OPENCODE_API_KEY`.

### Codex login

The default `public` network profile already lets Codex reach OpenAI. With `profile: none`, add these hosts to
`network.egress-allow` (see [Networking]({% link configuration/networking.md %})); the network policy applies when the
VM is created, so restart the sandbox afterwards:

<!-- doc-example: config -->
```yaml
network:
  egress-allow:
    - auth.openai.com # ChatGPT login
    - chatgpt.com     # ChatGPT backend: workspace routing and the model API for ChatGPT logins
    - api.openai.com  # model API for API-key logins
```

Without `chatgpt.com`, a ChatGPT login completes in the browser but Codex then reports
`workspace routing discovery failed`.

**ChatGPT plan:** choose **Sign in with ChatGPT**. Codex opens the sign-in page in your host browser,
and agents-sandbox passes the browser's return to `http://127.0.0.1:1455/auth/callback` on to Codex in the sandbox (see
[Opening links]({% link configuration/opening-links.md %}#logging-in-to-an-agent)).

If that doesn't work, for example because port 1455 is in use on your computer or `open-links` is off, choose **Sign in
with Device Code** (or run `codex login --device-auth`), open the link on your host, and enter the one-time code. Device
code login is off by default: enable it in your ChatGPT security settings (personal account) or ask a workspace admin.
While it is off, Codex fails with `device code request failed with status 403 Forbidden`.

**API key:** declare `OPENAI_API_KEY` as an [env secret]({% link configuration/secrets.md %}) for `api.openai.com`, then
run `printenv OPENAI_API_KEY | codex login --with-api-key` in `agents-sandbox shell --agent codex`. The VM only sees the
secret's placeholder, so `auth.json` stores the placeholder and the network proxy replaces it on requests to
`api.openai.com`.

The login is stored in `~/.codex/auth.json` on the home volume, so you sign in once per project and agent.

**A custom provider:** point a `[model_providers.<id>]` entry at its endpoint with `env_key` naming the variable, and
declare that variable as an [env secret]({% link configuration/secrets.md %}) for the endpoint's host. Codex reads the
key from the variable, and the VM only sees its placeholder. Codex does not expand `${VAR}` in `config.toml`, so a
literal `experimental_bearer_token` cannot take a placeholder. When the first-run "Learn from my host setup" or learn
mode finds one, it moves the key into `env.secret.yaml` and rewrites the entry to `env_key` naming a variable derived
from the provider id (`corp` becomes `CORP_API_KEY`). With the strict transfer, the first-run import also
[offers to create the secret]({% link learn-your-setup.md %}#codex-config) for an `env_key` or an MCP server's
`bearer_token_env_var` nothing declares. With
[`experimental.strict-config-transfer`]({% link learn-your-setup.md %}#codex-config), a learning session saves only its
reviewed plain settings; provider entries and keys stay fixed, and changing either refuses the save. Learn mode still
offers a literal key as a secret, but set `env_key` in your own `config.toml`.

If you added keys to such a table inside the VM and then removed its snippet, your keys stay behind. Codex does not start
with a provider table that has no `name`, so delete the leftover `[model_providers.<id>]` table from
`~/.codex/config.toml`, for example in `agents-sandbox shell --agent codex`.

### Kimi Code login

**API key:** declare the key as an [env secret]({% link configuration/secrets.md %}) for the provider's API host, and
point a provider snippet at it with `api_key_env`. Kimi reads the variable on every request, and the VM only sees its
placeholder, which the network proxy replaces on requests to that host:

<!-- doc-example: secret -->
```yaml
# ~/.config/agents-sandbox/env.secret.yaml
MOONSHOT_API_KEY:
  value: sk-xxxxxxxx
  host: api.moonshot.ai
```

```toml
# ~/.config/agents-sandbox/kimi-code/config-provider.toml
default_model = "moonshot/kimi-k2"

[providers.moonshot]
type = "kimi"
base_url = "https://api.moonshot.ai/v1"
api_key_env = "MOONSHOT_API_KEY"

[models."moonshot/kimi-k2"]
provider = "moonshot"
model = "kimi-k2"
max_context_size = 262144
```

**Kimi Code plan:** run `/login` in the TUI (or `kimi login` in `agents-sandbox shell --agent kimi-code`) and finish the
device-code sign-in on your host. The login is stored in `~/.kimi-code/credentials/` on the home volume, so you sign in
once per project and agent; it is never copied from the host.

### Qwen Code login

**API key:** declare the key as an [env secret]({% link configuration/secrets.md %}) for the provider's API host, and
name it as the model's `envKey` in a settings snippet. Qwen reads the key from the process environment, which outranks the `env`
section of `settings.json`, so the VM only sees the placeholder, which the network proxy replaces on requests to that
host. Do not put the key into a snippet's `env` section: snippets are written into the VM as plain files.

<!-- doc-example: secret -->
```yaml
# ~/.config/agents-sandbox/env.secret.yaml
DASHSCOPE_API_KEY:
  value: sk-xxxxxxxx
  host: dashscope.aliyuncs.com
```

```json
// ~/.config/agents-sandbox/qwen-code/settings-provider.json
{
  "modelProviders": {
    "openai": [
      {
        "id": "qwen3-coder-plus",
        "name": "qwen3-coder-plus",
        "baseUrl": "https://dashscope.aliyuncs.com/compatible-mode/v1",
        "envKey": "DASHSCOPE_API_KEY"
      }
    ]
  },
  "security": { "auth": { "selectedType": "openai" } },
  "model": { "name": "qwen3-coder-plus" }
}
```

**In the VM:** run `/auth` in the TUI and pick a provider. A Qwen OAuth sign-in is saved into
`~/.qwen/oauth_creds.json` on the home volume, so you sign in once per project and agent; it is never copied from the
host. Qwen OAuth signs in through a browser. An API key entered through `/auth` is written to
`~/.qwen/settings.json` and stays there in plain text on the home volume (see
[Settings the agent writes itself](#settings-the-agent-writes-itself)). Use the `envKey` + `env.secret` snippet
instead, so the key reaches the VM only as an msb secret.

## Example: permissions

Opencode2 permissions are configured through opencode config snippets, which agents-sandbox merges (user-first, then
project). The snippet file name must match the agent's snippet pattern `opencode*.json*`; a file such as
`permission.json5` is not merged. This example denies reading `.env` and `.envrc` files.

**opencode2** uses the `permissions` rule list, in `.agents-sandbox/opencode2/`. Its default policy already allows
every action and only asks before reading `.env` files; your rules are appended after the defaults, and the last
matching rule wins. This example also allows directories outside the project and web search without asking, and lets
opencode2 pick a web search provider instead of prompting for one:

```json5
{
  // .agents-sandbox/opencode2/opencode-permissions.json5
  permissions: [
    { action: "external_directory", resource: "*", effect: "allow" },
    { action: "websearch", resource: "*", effect: "allow" },
    { action: "read", resource: "*.env", effect: "deny" },
    { action: "read", resource: "*.envrc", effect: "deny" },
  ],
  websearch: { provider: "random" },
}
```

opencode2 still reads the deprecated v1 `permission` object, but marks it deprecated. See the
[opencode v1 migration guide](https://opencode.ai/docs/migrate-v1/#permissions-and-tools).

> **Warning:** these rules are advisory for opencode's own Q&A tools. The `bash` tool executes arbitrary commands inside
> the VM and can read any file regardless of these deny rules, so they are not a security boundary — keep secrets out of
> the VM or rely on the [secret mechanism]({% link configuration/secrets.md %}) instead.

## Capability support matrix

Every agent attaches interactively in the VM and supports config snippet merge, host-config drop-in, and
version/upgrade checks. Beyond that base, coverage differs by agent:

- ✅ **Supported** — agents-sandbox implements it for this agent.
- ◐ **Supportable** — the agent exposes a surface agents-sandbox could use, but does not implement yet.
- ✖ **Unsupported** — the agent has no such surface.

| Capability | `opencode2` | `pi` | `claude-code` | `codex` | `hermes` | `oh-my-pi` | `kimi-code` | `qwen-code` | `goose` | `grok-build` | `mistral-vibe` |
|---|---|---|---|---|---|---|---|---|---|---|---|
| Interactive attach | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| Config snippet merge | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| Host-config drop-in | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| Version + upgrade check | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| Serve/attach daemon | ✅ | ✖ | ✖ | ◐ | ◐ | ◐ | ◐ | ◐ | ◐ | ◐ | ◐ |
| Worktree sessions | ✅ | ✖ | ✖ | ✖ | ✖ | ◐ | ✖ | ◐ | ✖ | ◐ | ◐ |
| Session alerts | ✅ | ✖ | ✅ | ✅ | ◐ | ◐ | ✅ | ✅ | ◐ | ✅ | ✅ |
| `notify-send` forwarding | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |

`codex` alerts on input and done only, because it reports no failed turn. See
[Notifications]({% link configuration/notifications.md %}#codex).

The ◐ entries name an upstream surface agents-sandbox has not wired up: `codex app-server` (a JSON-RPC daemon with a
turn/item event stream) for Codex, `hermes serve` / `hermes chat --format stream-json` for Hermes, and `omp --mode rpc` /
`omp acp` (stdio servers) and the `omp worktree` CLI for Oh My Pi, and `kimi web` (a REST and WebSocket server, marked
experimental upstream) for Kimi Code, `qwen serve` (HTTP with a server-sent event stream, marked experimental
upstream) and its managed session worktrees for Qwen Code, `goose serve` (HTTP and WebSocket with a `/status`
endpoint) for Goose, `grok agent stdio` (an ACP stdio server) and `grok --worktree` (sessions in git worktrees
under `~/.grok/worktrees/`) for Grok Build, and `vibe run-server` (headless runs over JSON-RPC on stdin and stdout,
hidden and marked experimental upstream), the headless `--output streaming` event stream, and `vibe --worktree`
(sessions in git worktrees under `~/.vibe/worktrees/`) for Mistral Vibe.

