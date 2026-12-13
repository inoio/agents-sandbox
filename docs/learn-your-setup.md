---
title: Letting agents-sandbox learn your setup
description: "Run a session that watches what your agent needed, then accept the config it proposes."
layout: default
parent: Get started
nav_order: 50
---

# Letting agents-sandbox learn your setup

Instead of declaring your providers, hosts, and secrets up front, you can let agents-sandbox learn them from one real
session: set up your agent inside the sandbox, use it for real work, and agents-sandbox proposes the configuration that
session needed.

> **Note:** A learning session observes your traffic to work out which services you reached and which keys carried the
> requests. It runs only when you ask for it, and it saves nothing without your acceptance.

> **Experimental:** Learn mode is experimental and off by default. Enable it with
> `AGENTS_SANDBOX_EXPERIMENTAL_LEARN_MODE=true` or `experimental.learn-mode: true` in your config file. While it is off,
> `agents-sandbox run --learn` and `agents-sandbox config learn` refuse, naming the toggle, and the first-run menu
> described in [Your first run](#your-first-run) is not shown. `agents-sandbox config harden` stays available without the
> toggle.

## Quick reference

| I want to ... | Run |
| --- | --- |
| Learn from a session | `agents-sandbox run --learn` |
| Review a session whose process is gone | `agents-sandbox config learn` |
| Audit your configuration without a session | `agents-sandbox config harden` |

## Your first run

On a first run in a checkout with no managed config — with the experimental learn gate on — agents-sandbox asks how to
set the sandbox up. It offers three choices:

| Choice | What it does |
| --- | --- |
| Learn by using it | Start a learning session (the recommended choice when no host config exists) |
| Learn from my host setup | Seed the sandbox from your host config, then start the same learning session (only offered when host config or instruction files exist, and recommended in that case) |
| Configure it myself | Configure the sandbox by hand; also offers to copy your host config and credentials into the VM, and warns before it turns that on |

Before the menu, agents-sandbox shows one consent sentence:

> Let agents-sandbox learn from this session: set up your providers here, use the agent normally, and when you exit it
> offers to save what it needed.

Either learning choice runs the session described on this page. "Learn from my host setup" copies your host config as
placeholders through the reviewed transfer policy, never credentials it recognises. Only `opencode2` transfers
automatically today: for any other agent the seed reports that automatic config transfer is not available and copies
nothing, though a path you declare yourself still transfers. A file is left out whole when it holds a setting outside
the reviewed policy, a credential-bearing path no declaration can admit, a reference the policy does not authorize, or
a document automatic transfer cannot read unambiguously: a duplicate key, trailing data, a second YAML document, or
JSON5-only syntax. Ordinary config loading still accepts JSON5; automatic transfer does not. TOML is not transferable
yet. When the copy replaces a credential at its location, it re-serializes the JSON or YAML document: member and
element order survive, but comments and the original formatting do not.

opencode2 merges `config.json`, `opencode.json`, and `opencode.jsonc` as one unit. `config.json` is inspected but never
copied: a fixed setting in it refuses the whole unit, and a benign one is reported as inspected only. At the seed, a
json5, yaml, or yml sibling is reported and skipped; the write-back reads only the three merged files, so it neither
reads nor reports such a sibling.

When the only refusal is a path outside the reviewed policy, the same prompt offers to add a `learn.safe-key-patterns`
entry for it in your user config and re-walk the file. You can also declare one yourself, in your generic-user or
per-slug user `config.yaml`, keyed by agent name:

```yaml
learn:
  safe-key-patterns:
    opencode2:
      - mcp.srv
```

Each entry is a structural path over the normalized key path: a literal segment, `*` for one segment, or `**` for any
depth, with at least one literal segment. Both are diagnosed and authorize nothing: a flat list
(`learn.safe-key-patterns: [mcp.srv]`) is not a mapping, and a project-scope entry (`.agents-sandbox/`) is ignored. A
credential-shaped value is refused even after you declare its path, and a value the policy bounds stays bounded.

It also copies the agent's instruction files, such as `CLAUDE.md`, `AGENTS.md`, and the `skills/`, `commands/`, and
`prompts/` trees, up to 200 files and 2 MiB. Only Markdown is copied: a skill with scripts or other assets is skipped
whole (use [drop-in provisioning]({% link configuration/agent.md %}#drop-in-provisioning-opt-in) or copy it yourself),
and so is a file with a line such as `export OPENAI_API_KEY=...`. A symlink into your home, such as a dotfiles
checkout, is followed; one pointing outside it is skipped. This is a one-time copy into the per-checkout config
directory, and later edits on the host do not follow. The copy is mirrored into the sandbox and takes precedence over a
drop-in copy of the same file, so edit it there, or delete it to fall back to the drop-in. Editing the host files does
not bring the menu back.

"Configure it myself" is the only choice that turns on
[drop-in provisioning]({% link configuration/agent.md %}#drop-in-provisioning-opt-in), and it warns first.

The choice is recorded, so later runs start the agent directly. It returns if you change your host agent config.

## Learn from a session

Start the agent with `--learn`:

```console
agents-sandbox run --learn
```

During the session, agents-sandbox routes the sandbox's network traffic through a proxy it owns and reads the sandbox
home back afterwards. The proxy sees which destinations the session reached and which credential each request carried.
The read-back finds the config files the session changed and the secrets in the sandbox home. The proxy verifies the
upstream TLS certificate; if a private CA intercepts your host's egress, see the
[Observation channel]({% link configuration/networking.md %}#observation-channel) settings.

Set up your agent as you normally would — sign in to a provider, add an API key, reach a private endpoint — and use it.
When you exit, agents-sandbox reports what it learned and offers three choices:

| Choice | What it does |
| --- | --- |
| Review and save | Ask about each proposed change in turn |
| Save all | Write every proposed change without asking |
| Not now | Write nothing |

If the proxy cannot complete a TLS handshake, the report names the host or IP when it can identify the tunnel. This
means the client may pin certificates, may not trust the sandbox CA, or may have another TLS problem; the proxy cannot
diagnose the exact cause. A tunnel whose every handshake failed is not counted as verified service use, but it stays in
the proposed allow list because a pinned client may work outside learn mode. If the proxy cannot tie a failure to one
tunnel, it reports the unattributed count instead of guessing. When the proxy logged problems, the report names its log
file under the launcher's state directory (`learn/proxy-logs/`). The log stores fixed warning summaries, not raw proxy
arguments, is capped at 1 MiB per session, and is removed after 30 days.

If agents-sandbox cannot read an agent's credential database, such as opencode2's, or a directory it watches holds too
many files to list, the report names it: agents-sandbox may have missed what the session changed there.

## What it proposes

Learn mode writes to your **per-slug user config** (`~/.config/agents-sandbox/<repo-slug>/`), keyed by the repository
so every clone of it shares the same settings. It proposes:

- an egress lock for the agent the session ran: an `egress-allow` set — the destinations the session successfully
  reached or whose named CONNECT tunnel the proxy accepted, added to the ones you already allow — with `profile: none`
  so nothing else is reachable. It is written to that agent's own
  [`agents.<agent>.network`]({% link configuration/networking.md %}#per-agent-network-settings) section, so the
  repository's other agents keep their policy and are not locked to hosts only this agent needs. A
  tunnel whose every TLS handshake failed stays in the set as a conservative fallback, but does not count as verified
  service use. A tunnel still known only by IP is not added. The review lists every destination, and the entries you
  already allow, before you apply it. Under the strict-hostname mode a hostname rule admits only an intercepted
  connection, so the lock also sets the agent's `intercept-tls: on` unless interception is already on or `disable-strict`
  is set. When the agent is signed in (claude-code, codex, opencode2, pi, kimi-code, qwen-code, or grok-build), the
  lock also keeps the host its sign-in renews its token at, even if this session did not renew it, so the agent does
  not lose access once its token expires. The review marks these as kept for the agent's login. A host your current
  policy does not let through is not added: a warning after the review names it, so you can allow it yourself or sign
  in again later; for a host your `network.egress-deny` blocks, it tells you to narrow that entry, and it names a
  host your `network.tls-bypass` keeps denied while interception is on. Beside a proposed
  lock, the same warning names a sign-in whose renewal host learn mode does not know, which your policy then lets
  through only if it lists the host;
- a static secret for each credential it can attribute to a destination;
- a managed copy of each agent config file the session created or changed that the launcher merges, written to the same
  per-slug user config with each static secret value replaced by a placeholder. Only `opencode2` has a reviewed transfer
  policy, so only it transfers automatically; another agent reports that automatic config transfer is not available,
  and transfers only a path you declared. The value itself goes to `env.secret.yaml`; a file that holds a setting
  outside the reviewed policy, a credential-bearing path, a value that looks like a credential it cannot replace, or a
  document automatic transfer cannot read unambiguously, stays in the sandbox. That last case covers a duplicate key,
  trailing data, a second YAML document, and JSON5-only syntax; ordinary config loading still accepts JSON5. Only the
  per-slug changes are written: a setting your project or generic-user config already owns is not copied. A JSON or
  YAML copy is re-serialized when its credential is replaced: member and element order survive, comments do not.

It never removes a setting you wrote or adds an unobserved destination other than a sign-in's renewal host your policy
already lets through: the proposed allow set is your current set plus destinations with a successful response or a
named CONNECT tunnel the proxy accepted, plus those renewal hosts, and a denied destination is reported but never
allowed. An accepted tunnel with failed TLS handshakes stays allowed but is not reported as verified
service use. The network policy applies when the sandbox is created, so a proposed change to it takes effect at the next
start, which may recreate the sandbox.

The allow list is added to, not replaced: when you save the proposal, agents-sandbox adds this session's hosts to the
agent's list as your config holds it at that moment, leaving out a host the agent's sandbox already allows. A lock
another checkout of the repository saved for the same agent while this session ran is kept: an entry only the earlier
policy had does not come back, and this session's hosts are added to it. A sign-in's renewal host is added only if that
policy still lets it through; otherwise the prompt and the summary name it.

If agents-sandbox cannot attribute a secret to a destination, it leaves the secret in the sandbox home rather than
guessing where it is safe to send.

A new provider entry or API key the session added to opencode2's config needs your individual approval, with the
provider and target host shown; "Save all" does not include it. A setting the write-back must hold unchanged (the
permission rules, code selectors, endpoints, MCP entries, and a path you declared yourself) refuses the file rather
than being rewritten. A path you declared transfers with a `user-approved path` line in the report, so you can see which
settings came from your own declaration rather than the reviewed policy.

If your project config already defines a secret of the same name (in `.agents-sandbox/env.secret.yaml` or the legacy
`env.secret`), learn mode does not write it, nor an agent config file that references it: the per-slug config would
hand the project's secret to every clone of the repository. The report names the way out: move the secret into your
user config with `agents-sandbox config harden` (or by hand, for a legacy `env.secret` entry), then change the agent
config in a new learning session.

Learn mode, and seeding from your host setup, never overwrite a secret you already have. If your user config declares a
secret of the same name with a different value, placeholder, hosts, or header fields, the secret and the config that
uses it are left out, and the report names the config directory that declares it. A declaration that already matches is used as it is. A secret is
also left out when an agent config or a provisioned home file in your user config already mentions its name without a
declaration, because writing the secret would switch that older reference on; remove the reference, or declare the
secret yourself, to let it through. The login store learn moves a plain-text key out of does not block the move over
its own field name, which is where the key lived: the refusal is about that field name as the target's spelling, not a
reference to the secret. This exception covers only the target spelled exactly `.codex/auth.json` in your `home:`
mapping. A differently spelled entry for the same VM path, such as `.codex/auth.json/`, is not the moved target, so the
store's bare field name no longer counts as the store itself and blocks the move; remove that entry from your `home:`
mapping before retrying, since declaring the secret would leave the plain-text store that entry still provisions in
place. If the moved target's provisioned source references the secret as `${OPENAI_API_KEY}`, the move is still blocked
until you remove the reference or declare the secret; the reference is the only thing that blocks it then. The move is
also refused when a `home:` mapping in your per-slug or project config already uses `.codex/auth.json`, or already
provisions the file the move would write, `home/codex-auth.json` — by its path or through a symlink or hard link to it:
remove that mapping, in addition to addressing any secret reference, before retrying. When two host config files name
the same secret with different values, the host seed copies neither file.

If an agent's own login stored an API key in plain text in the sandbox home, for example `codex login --with-api-key`
with a real key or an API key claude-code keeps as `primaryApiKey` in `~/.claude.json`, learn mode proposes to move it
out: the key becomes an env secret in your per-slug config, and codex's `~/.codex/auth.json` is provisioned from the
host with the secret's placeholder, replacing the plain-text key at the next start. A ChatGPT sign-in you make in the VM
later is left alone. If `~/.codex/auth.json` already holds a sign-in that codex renews, the launcher keeps that file at
startup, so the placeholder store is not written. The report then tells you to accept the secret and start again once
no other client is attached, so the next VM applies it; in that VM, set `OPENAI_API_KEY` in `~/.codex/auth.json` to the
output of `printenv OPENAI_API_KEY`, keep its other fields, and start again. The current VM may predate the secret, so
its `OPENAI_API_KEY` can still be empty; removing the field instead would leave nothing for the secret to replace. claude-code reads the key from the secret; run `/logout` in it once
so it drops the stored key. On its next start claude-code asks whether to use the `ANTHROPIC_API_KEY` it found: answer
**Yes**. Its preselected **No** leaves the secret unused.

## Review a session later

If the process that started the learning session is gone — you closed the terminal, or the launcher was killed —
agents-sandbox records the session so you can review it later:

```console
agents-sandbox config learn
```

If several agents have sessions waiting in this checkout, agents-sandbox lists them. Choose one by passing its name:

```console
agents-sandbox config learn --agent codex
```

While the launcher that started the session still runs, for example in another terminal, `config learn` leaves the
session to it.

### Continue an unfinished session

A launcher that ended before its after-run loses the network observation: it lives only in that process. What the agent
changed in its home since the session started can still be reviewed. The next time you start the same agent in the same
checkout, agents-sandbox tells you when the session started, that its network observation was lost, and how many files
in the agent's home changed since, and asks what to do:

- **Continue learning** (the default): this run becomes a learning run. Its after-run covers the agent's home changes
  since the earlier session started, and it observes the network afresh.
- **Not now**: the run starts normally, and you are asked again next time.
- **Discard it**: the unfinished session is forgotten.

Starting the run with `--learn` continues the session without asking. Without a terminal, agents-sandbox prints the
two commands instead:

```console
agents-sandbox --agent claude-code --learn
agents-sandbox config learn --agent claude-code
```

The first continues learning; the second reviews only the home changes, since the network observation is gone.

A session belongs to the agent that ran it: starting another agent in the same checkout does not offer it.

One `Ctrl-C` too many when you quit the agent does not end the launcher: it holds the first one back and still asks what
to save. Pressing `Ctrl-C` again quits without saving. While the launcher waits for your answer to a question, for
example whether to raise the memory limit, the first `Ctrl-C` quits.

If the run context is cancelled after the session baseline is captured, the observation is saved for `config learn`
without opening the interactive after-run prompt.

If the sandbox home has been recreated since, agents-sandbox reports that and discards the record rather than analysing
the new home against stale facts.

## Audit your configuration without a session

A learning session watches what your agent used; an audit needs no session at all. `config harden` reads the
configuration your next run would use and proposes the risky parts to tighten:

```console
agents-sandbox config harden
```

Use it when you want to check the configuration you already have — for example after copying a setup between
machines, or when you are not sure a secret or a network setting is scoped the way you intended. It reports what it
would change and asks about each change in turn, and it remembers a change you decline. It writes nothing
non-interactively or under `--dry-run`. See [Commands]({% link commands.md %}#config-harden) for exactly what it
audits.

## Non-interactive runs

A non-interactive run writes nothing. It prints one line naming `agents-sandbox run --learn`, so you know how to review
the proposals later.
