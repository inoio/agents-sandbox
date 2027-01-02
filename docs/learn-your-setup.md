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

> **Experimental:** Learn mode is experimental. `agents-sandbox run --learn` and `agents-sandbox run --setup` turn it on
> for that run, even with `experimental.learn-mode: false` in your config, and `agents-sandbox config learn` and the
> offer to continue an unfinished session work without any setting. The first-run menu described in
> [Your first run](#your-first-run) is off by default. Enable it with `AGENTS_SANDBOX_EXPERIMENTAL_LEARN_MODE=true` or
> `experimental.learn-mode: true` in your config file.

For diagrams of the typical flows, with the planned steps marked, see
[How learn mode flows]({% link learn-mode-flows.md %}).

## Quick reference

| I want to ... | Run |
| --- | --- |
| Reopen the setup menu or retry a host import | `agents-sandbox run --setup` |
| Learn from a session | `agents-sandbox run --learn` |
| Review a session whose process is gone | `agents-sandbox config learn` |
| Audit your configuration without a session | `agents-sandbox config harden` |

A saved review remains available if agents-sandbox recovers the same sandbox home volume. If `config learn` reports
that the home is unresolved or missing, start a normal run for that agent to resolve it, then retry the review. The
pending session keeps the first-run setup menu from opening during recovery.

## Quick start: learn from your host setup

Use this path when the agent you want already runs on this machine and you want its host configuration in the sandbox.

One experimental setting, off by default, is all you need to set. `experimental.strict-config-transfer` makes the import
of opencode2, Claude Code, Codex, and pi follow a reviewed list of what may be copied instead of the default copy:

```console
export AGENTS_SANDBOX_EXPERIMENTAL_STRICT_CONFIG_TRANSFER=true
```

or `experimental.strict-config-transfer: true` in your
[configuration file]({% link configuration/launcher.md %}).

Then open the setup menu in an interactive terminal and choose **Learn from my host setup**:

```console
agents-sandbox run --setup --agent claude-code
```

Name the agent whose host setup you want, such as `opencode2`, `claude-code` or `codex`; without `--agent` and no
configured agent, `run` uses opencode2. `--setup` turns learn mode on for that run. To get the menu by itself on a first run in a checkout with no managed
config, also set `experimental.learn-mode: true`.

What you see:

1. Questions that come first: an offer to store a credential as a secret, which hooks to import, which plugins to keep,
   and an offer to add Node.js.
2. An import summary that groups the settings into **Take over**, **Leave out**, and **You decide**, then asks about
   each **You decide** setting ([Choosing what to import](#choosing-what-to-import)).
3. The learning session the import seeds. When you exit it, agents-sandbox reports what the session needed and asks
   what to save ([Learn from a session](#learn-from-a-session)).

Your host files are never edited. If the import refuses something, its report names the file and the reason, never a
value. Fix what it names and run `agents-sandbox run --setup` again;
[Troubleshooting a refused import](#troubleshooting-a-refused-import) lists the common reasons.

## What each agent imports and saves

The import and everything a learning session saves go to your per-slug user config
(`~/.config/agents-sandbox/<repo-slug>/`), shared by every clone of the repository. The import stores a credential it
recognises as a secret in the per-slug `env.secret.yaml`, and the config holds a reference to it rather than the
value. Logins are not imported — sign in inside the sandbox. When a host import succeeds without a key, the setup
output says before the session starts that no key was imported and codex may ask for a sign-in.

| Agent | The import copies | A learning session saves |
| --- | --- | --- |
| opencode2 | `opencode.json` and `opencode.jsonc` together or not at all; `config.json` is ignored | The settings the session changed in `opencode.jsonc`; a key the session added or changed becomes a secret |
| Claude Code | The reviewed rows of `~/.claude/settings.json`; the MCP servers of `~/.claude.json`, their header tokens as secrets; the hooks you choose; an `ANTHROPIC_API_KEY` or `ANTHROPIC_AUTH_TOKEN` becomes a secret | The settings the session changed in `settings.json` |
| Codex | `~/.codex/config.toml` whole or not at all; the hooks you choose from it and from `~/.codex/hooks.json` | What the session changed in the model and reasoning settings, `file_opener`, the reviewed TUI settings, and `features.shell_tool`; the security settings you switch on; and a new provider with its key |
| pi | The reviewed rows of `~/.pi/agent/settings.json`, the reviewed providers of `~/.pi/agent/models.json`, and the reviewed remote servers of `~/.pi/agent/mcp.json` | The settings the session changed in `settings.json`: the reviewed preferences and any added restriction, with a tools change that does not spell the baseline's tool list asked about first, and a selector changed to a provider the session introduced, asked about too; a changed provider endpoint, key or server URL refuses the whole save, and every other change in those two files is named per file and left out. A `providers` or `mcpServers` table the session wrote into `settings.json`, which pi reads from its other two files alone, refuses the save when it differs from what agents-sandbox provisioned. What pi records about itself (its changelog version, its `deviceId` and `trackingId`) is not a change |
| Every other agent | The default copy of the config files the agent's merge reads | A managed copy of each config file the session created or changed |

The reviewed rows apply when `experimental.strict-config-transfer` is `true`. With it off, and for every other agent,
the import uses the default copy. An import also copies the instruction files of the agents that declare them — a rules
file such as `CLAUDE.md` or `AGENTS.md`, and the agent, command, prompt, skill, and workflow trees — up to 200 files
and 2 MiB. The full save rules, including what refuses a save, are in [What it proposes](#what-it-proposes).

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
placeholders, never credentials it recognises. A file that still holds something that looks like a credential it
cannot replace (a header value, a URL with a password, a token in a command, or an unknown entry in an `env` or
`headers` table) is left out whole. When a recognised credential's value also stands in a setting, the interactive import
asks once per value whether to copy those listed occurrences as plain text, defaulting to No. Yes copies exactly those
occurrences for that value as plain text, not another value at the same path; No leaves the colliding setting and what depends on it out and says where to configure it
yourself in the per-slug agent config, with the secret in `env.secret.yaml` and a placeholder in the config. The
question shows the value in clear text; the summary, warnings, logs, refusals and non-interactive runs never show it,
only the colliding setting and where the secret comes from. Values shorter than eight characters are compared only as
whole values. A provider key whose value equals the provider name is no collision: when the provider is taken its own
location still becomes a placeholder and a note names the provider, and the name stays in the config in clear text
everywhere else it occurs, also when the provider is left out, leaving no residue. So is a file
automatic transfer cannot read unambiguously: one with a duplicate
key, trailing data, a second YAML document, or JSON5-only syntax. Ordinary config loading still accepts JSON5;
automatic transfer does not. When the copy replaces a credential at its location, it re-serializes the JSON or YAML
document: member and element order survive, but comments and the original formatting do not.

With `experimental.strict-config-transfer` set to `true` (off by default), the opencode2 copy follows a reviewed
transfer policy (checked against opencode2 v2.7.0). The setting covers the first-run copy and the configuration saved
after a learning session. claude-code and [codex](#codex-config) have policies of their own, and so does pi: its
save covers the settings of `~/.pi/agent/settings.json` and asks before it introduces a provider the session's
provider file does not already carry. Every other agent uses the default copy in both cases. `opencode.json` and
`opencode.jsonc` are copied together or not at all. `config.json` is not copied: opencode2 no longer reads it (verified
on v2.6.6), so the import ignores it even when it is malformed. Any other `opencode*` file is reported and not copied.

A provider may be written as `provider.<id>` with `options` and `npm`, or as `providers.<id>` with `settings` and
`package`; one provider written both ways is refused. In the second form, `settings.apiKey` and each name in `env` refer
to the provider's key, and a missing secret is offered. Header and body tables, `canonical`, `discovery`,
and other `settings` keys (such as `resourceName` or `region`) are unreviewed: you decide about them in the
[import summary](#choosing-what-to-import), and a credential in them is still refused.
The second form is copied only: a learning session saves no change under `providers`, nor a model of a provider listed
there. A changed or added native provider `settings.baseURL` still refuses the whole save against the launch baseline.
`identities` is left out and never saved: a `command` identity runs a program that prints a token, and an `oidc`
identity holds a client secret. The `identity` settings of a provider in either spelling or a remote MCP server, and any
header or key value carrying the `{identity:<id>}` placeholder, refuse all the same.

The reviewed permission action names include the ones opencode2 v2.7.0 adds (`artifact_publish`, `handoff`,
`generate_image`, `generate_video`, `machine_forward`, `opencode_api`, `opencode_list_mcp_events`, the
`opencode_session_*` actions and `opencode_watch_mcp_event`) in both `permissions` and `permission`.
`artifact_publish` and `handoff` are granted only when an `allow` rule names the action: without a rule naming
them, opencode2's default grants neither, and the import says so on their line. `automations: false`
switches automations off and is taken over; `automations: true` runs prompts, shell commands or code on timers or MCP
events and is left out unless you switch it on in the import summary, and a learning session never saves a change to
`automations`.

In either form, a model that is newer than the model list built into agents-sandbox is copied when the list knows its
provider. A `baseURL` on another host than the provider's, or with a path the list does not have, is
[yours to choose](#provider-endpoints). Under `provider`, a path that may hold a token (a known key shape, a long id or
a UUID) stays refused. Under `providers`, only a known key shape does, so an account id in a gateway path can be taken
over. A model the built-in list does not have is shown with its name; one that reads like a token is refused.

For claude-code the setting covers the first-run copy of `~/.claude/settings.json` and the settings a learning session
changes in it (see [What it proposes](#what-it-proposes)). The copy admits `model`, `theme`, `verbose`, `includeCoAuthoredBy`,
`cleanupPeriodDays`, `$schema` with the SchemaStore address, the `permissions` rule lists (`allow`, `ask`, `deny`) and
the `permissions.defaultMode` values `default`, `acceptEdits`, `plan` and `dontAsk`. `auto` and `bypassPermissions` are
listed with what they do and left out unless you switch them on; a learning session asks about a change to either,
naming the effect, with the line under **Leave out**. An `ANTHROPIC_API_KEY` or `ANTHROPIC_AUTH_TOKEN` in the `env` table becomes a
secret scoped to the endpoint's host and to the one header claude-code sends it in; the file then holds the
`${NAME}` placeholder. The host is `api.anthropic.com`, or the host of your `ANTHROPIC_BASE_URL` when that is a plain
`https` URL (a lowercase DNS name, no port, userinfo or query). A base URL on another host, such as a gateway's, or
with a path, is [yours to choose](#provider-endpoints). Any other base URL, or a path that may hold a token, leaves the
key refused. A
credential helper (`apiKeyHelper`, `awsAuthRefresh`, `awsCredentialExport`, `gcpAuthRefresh`, `otelHeadersHelper`,
`customHeadersHelper`, `proxyAuthHelper`, the `headersHelper` of an MCP server, or of a marketplace or plugin under
`extraKnownMarketplaces`) or `ANTHROPIC_CUSTOM_HEADERS` is left out, and so are codex's header helpers of MCP servers and
telemetry, in a profile too, and a profile provider's `auth` command. Those profile-scoped Codex settings refuse the
whole save. Other credential helpers are never saved: a changed one is named while the other settings are saved, unless
one of your saved patterns covers it, in which case the whole save is refused. `processWrapper` runs a program and is
treated the same way: never offered or saved, with the `runs a program` effect. What Claude Code saves itself is
taken over and saved: `editorMode`, `tui`, `effortLevel`, the effort level and auto-compact window per model in
`modelSettings`, `preferredNotifChannel`, and the on/off preferences such as `fastMode`, `autoCompactEnabled`,
`promptSuggestionEnabled`, `respectGitignore`, `awaySummaryEnabled`, `idleCompaction`, `precomputeCompactionEnabled` or
`spinnerTipsEnabled`.
`hooks`, `statusLine` and any other entry are yours to decide in the
[import summary](#choosing-what-to-import) — except the `mcpServers` table of `settings.json`: Claude Code does not read
servers from settings.json, so the import never offers it and lists it as not imported. The reviewed rows were checked
against claude-code 2.1.358 (the mutable settings reference and SchemaStore schema checked 2026-12-30; no immutable
2.1.358 schema snapshot is published).

The same switch imports the user-scope MCP servers of `~/.claude.json` (under `CLAUDE_CONFIG_DIR` when set; a relative
value resolves against the directory you start agents-sandbox in) and the local-scope servers of this checkout, local
winning per name. Only those two server tables leave the file. The import takes over each server as a summary line with
its scope and its command or URL, and writes the chosen servers to `claude/mcp.json` in the per-slug config, which the
launcher merges into the VM's `~/.claude.json`. A server with `type`, `command`, `args`, `env`, `url` or `headers` is
reviewed; a server with any other member such as `headersHelper` or `oauth` is left out and named. A command runs a
program and is not preselected. A remote `url` must be `https` with a literal DNS host, no userinfo, query or fragment.
A literal credential in `env`, `url` or `args` leaves the server out, as does a reference in `url`, `command`, `args` or
a `${VAR:-default}` or `{env:NAME}` in `env`; a whole `${NAME}` in `env` stays and resolves from the sandbox
environment. A reviewed plain header (`Accept`, `X-Title`, and the few like them) is copied as it is; one whose value is
a credential or reference leaves the server out. Every other header counts as a credential: a token, optionally after
`Bearer`, `Basic` or `Token`, becomes a secret such as `MCP_<SERVER>_TOKEN`, scoped to the server's host and that
header, and the copy holds `${NAME}`. A `${NAME}` you already use needs a secret of that name in `env.secret.yaml`; the
import offers to create it from your host environment. This needs an `https` URL with a DNS name on port 443; otherwise,
and for any other header value, the server is left out with the reason. A file that is unreadable, over its size bound
or not JSON imports no server and is named without its content. An existing `claude/mcp.json` is never overwritten.
Without a terminal the `settings.json` settings still import and the state-file servers are left out and listed as not
imported. The menu also offers "Learn from my host setup" when the only host config is such a server, and the recorded
decision's hash covers only the projected servers, so Claude Code's other state writes do not re-open the menu.

### Choosing what to import

This applies to opencode2, Claude Code and codex when `experimental.strict-config-transfer` is `true`. Before anything
is written, an interactive import shows one summary of the config, with every setting numbered:

```text
Import `/home/you/.claude/settings.json` into the sandbox?

Take over:
    1  permissions.deny         Read(./.env), Bash(rm -rf *)              restricts the agent
    2  permissions.allow        Bash(npm test:*), Bash(git diff:*)        the agent does this without asking
    3  env.ANTHROPIC_API_KEY    stored as a secret for api.anthropic.com
       harmless: 4 model, 5 theme, 6 verbose, 7 cleanupPeriodDays

Leave out:
    8  permissions.defaultMode  bypassPermissions                         the agent hardly ever asks; without it: auto mode, or asking where auto mode is not available
    9  statusLine               jq -r .model.display_name, line 13        runs a program, not reviewed
       apiKeyHelper             line 12                                   cannot be taken over: it holds a credential

You decide:
   10  spinnerTips              true or false, line 14                    not reviewed
   11  fooPolicy                a table with 1 entry: `a`, line 15        not reviewed

Taking over a setting that is `not reviewed` also saves its name to learn.safe-key-patterns for this repository.

A setting that runs a program runs in the sandbox without asking you, with access to /workspace and to the secrets the sandbox can use.

  a) Accept (default) - as listed; 10, 11 asked next
  c) Change - enter the numbers to switch
  v) Show values - unreviewed ones may contain a password or token
  n) Import nothing - leave the config on your host
```

- `a` takes over what is listed under "Take over". `c` asks for numbers, such as `1 5-7`, switches them and shows the
  summary again. `v` shows the values, with recognised secrets hidden; an unreviewed value may still hold a password or
  token. `n` imports nothing of the config.
- A setting under "You decide" has no recommendation. After `a` each is asked about, without a default. With more than
  five, a first question offers to leave all of them out.
- An unknown word where a reviewed setting lists its values, such as an opencode2 permission action or codex
  `sandbox_mode`, is not refused: it is under "You decide", asked at every import even when a saved
  `learn.safe-key-patterns` entry covers it, and its value is hidden on the line because it could be a secret. Known
  values keep their recommendation. Wrong types and references still refuse, and `$schema`, npm/package names, `shell`,
  model references, and credential, redirect and helper settings stay refused. In a permission block the choice is the
  whole block: taking it takes every rule, leaving it out drops them all.
- A setting without a number cannot be taken over, for example a credential helper or one that needs a secret you have
  not declared.
- A setting that cannot stay without one you leave out, such as `model_provider` without its provider, is left out with
  it, and the summary says so before you accept.
- A value that also stands in another setting as a credential is asked about after you accept, one question per value,
  defaulting to No and showing the value only there. Yes copies exactly the occurrences listed for that value as plain text. No leaves
  them out, rechecks what depends on them, asks again if removing them exposes another collision, and shows the hint for
  the per-slug agent config and `env.secret.yaml` with a `${NAME}` placeholder. Without a terminal the import refuses
  and names the colliding setting and secret source.
- Before the import writes, it repeats each choice that loosens the agent, runs a program, takes an unreviewed setting or
  endpoint, or drops a restriction.
- Line numbers are shown for JSON files; codex's `config.toml` gets none.
- The answer holds for the files as they were shown. If one changed while the summary was open, nothing is imported.
- A summary too long to read, over 200 lines or 16 KiB, refuses the import and names the file.

The [hook](#claude-code-hooks), [plugin](#opencode2-mcp-servers-and-plugins) and secret questions come first and are not
repeated in the summary. Your host files are never edited.

A setting that loosens the agent or runs a program is not preselected just because a saved `learn.safe-key-patterns`
entry allows it. Accepting one MCP server does not allow the others. The first-run setup, and so the import, needs a terminal.

### What was not imported

When the import finishes, one list shows the host-config parts that stay on your host, each with its reason; after your
session ends, it is shown again, because the session scrolled the setup away. It covers settings you left out or that
cannot be taken over (MCP servers and plugins among them), hooks, and skills:

```text
These parts of your host config were not imported:
  /home/you/.config/agents-sandbox/<repo-slug>/claude/settings.json
    apiKeyHelper: cannot be taken over: it holds a credential
    statusLine: you left it out (runs a program; agents-sandbox has not reviewed it)
    Stop hook: say drives the host desktop
To add one, edit the file it is listed under, unless its line already says how; for a skill or local plugin, copy it into the listed directory.
Keep keys in `env.secret.yaml`. To choose again, delete what this import wrote, then run `agents-sandbox run --agent claude-code --setup`.
```

Hooks are listed by event and reason, without their commands; several hooks of one event and one reason share a counted
line (`Notification hooks (2)`). Each file is the managed copy in the
[per-slug config]({% link configuration/launcher.md %}#per-slug-configuration). `<repo-slug>` is this checkout's repo
slug; `agents-sandbox config paths` prints the concrete directory. Create the file if it does not exist; the launcher
copies this directory into the VM, so a file you add there is what the agent uses. For a skill, the path the item is
listed under is the directory to copy the host skill into, and for a local plugin it is the `plugins/` directory to copy its file
into. A line that already says how to add its part stands for that instruction, and the footer's edit applies where a
line names none. A long list is cut off per file. The list is not saved to a file.

claude-code: with `experimental.strict-config-transfer` on, the import takes over the MCP servers of `~/.claude.json`
(or under `CLAUDE_CONFIG_DIR` when set) and writes them to the per-slug `claude/mcp.json`; servers left out there, and
with the strict switch off every server of that file, are listed here. With the strict switch off one line names each
server Claude Code holds there in user scope and the ones it holds for this checkout in local scope; a name that looks
like a secret is withheld, and such a server's line names no server. To add one in the sandbox, run
`claude mcp add --scope user --transport http <name> <url>` there, or put it in a launcher `claude/mcp.json` (see
[Claude Code MCP servers]({% link configuration/agent.md %}#claude-code-mcp-servers)).
With the strict switch on, an unreadable, over-bound or non-JSON file imports no server and adds only a line that says
it could not be read, with no content and no names. An import that reports an error adds no state-file line.

### Settings that run a program

A status line, a Claude Code `subagentStatusLine` or `fileSuggestion`, an MCP server's command or codex's `notify` is listed under "Leave out" and imported only when you switch
it on. The program runs in the sandbox without asking you again. Its line says what it will miss there, as far as the
command tells:

Imported commands see only the sandbox's environment; variables from your host are not copied. The summary shows one
fixed reminder when you choose to take over a command. It does not identify which variables a command uses or claim any
are missing. Define needed values in the launcher's `env` or secret files; see
[Secrets]({% link configuration/secrets.md %}).

- A program the default image lacks is named. For Node (`node`, `nodejs`, `npm`, `npx`) the import offers to add it, the same way
  as [for hooks](#claude-code-hooks): the offered Dockerfile carries the `# agents-sandbox:node` marker, which copies the
  Node 24 the launcher's tool stage builds into the image at its place. The copy downloads nothing, and no separate CA
  handling is needed in the project Dockerfile: the download happens in the tool stage, which trusts the configured build
  certificates (see [Runner Image]({% link runner-image.md %})). Answer no and the settings that need Node stay out. If
  the import asked you about Node for your hooks, that answer applies and you are not asked again.
- A file of your host, such as `~/bin/status.sh`, is not copied, and the command fails in the sandbox if the file is not
  there.
- A Claude Code `statusLine` that calls one script under `~/.claude/hooks/` takes that script with it, after the checks
  a hook script passes. A script that holds a secret, a credential of your settings or the value of a variable your
  config names is not copied, and the line says why. The check knows the values it can tell from your config by their
  name, flag or shape, not values under 8 bytes or in another encoding, so read a script for secrets before you take it
  over. When the per-repository agent config directory is usable, a symlink at any component of the managed script
  destination, including the final file, prevents the copy. agents-sandbox reports only that it did not copy the script
  because of the symlink. Otherwise, if the sandbox already has a file at that path from an earlier import, the project
  or a `home:` entry, the line says that the command runs it.
  Scripts of other settings are not
  copied.

The check reads the command only and does not run it, so a line without a note is no promise that it works. A command that
cannot be shown whole (over 200 characters, line breaks or other control characters) is not checked, no script is copied
for it, and the line says so; choose "Show values" to read it. A value over 4096 bytes is not shown there either, so
read it in the config file on your host. A recognised secret written into a command is
refused as anywhere else.

### Provider endpoints

This applies to opencode2, Claude Code and codex when `experimental.strict-config-transfer` is `true`.

A provider's base URL (opencode2's `baseURL`, claude-code's `ANTHROPIC_BASE_URL`, codex's `base_url`) decides where
your requests and the provider's key go. It is preselected only when both are reviewed:

- **The host** is the one agents-sandbox knows for that provider id: the API host models.dev records, or the default
  host of the provider's SDK, such as `api.anthropic.com` for `anthropic` and for claude-code. The port does not matter.
  A provider you named yourself has no known host, and neither has one whose host depends on your account or region,
  such as `azure` or `amazon-bedrock`. So a self-hosted gateway, a model server on your own machine and a per-resource
  Azure host are all unreviewed.
- **The path** is one of the usual API paths.

Otherwise the setting is under "You decide", and the question shows a warning that names the host. It is asked at every
import, also after you have taken it over once, and a saved `learn.safe-key-patterns` entry does not preselect it. An
import without a terminal is refused. A base URL whose host cannot be read, such as `https:/host`, is treated the same
way. For an existing provider, a learning session refuses the whole save when its base URL changes, even when the new
path is unreviewed. Import remains choice-driven for that path. A new opencode2 provider still requires consent.

### Claude Code hooks

This applies to Claude Code when `experimental.strict-config-transfer` is `true`.

On an interactive import the dialog sorts your `hooks` into those that can run in the sandbox and those that cannot, and
asks which of the first group to import, every time it imports: all of them, none, or hook by hook, with one yes or no
question each. Only the chosen hooks and their scripts are copied. A command counts as runnable when the programs it
calls are on a short list of shell builtins and tools of the [default runner
image]({% link runner-image.md %}#the-base-image-contract) and no word looks like a host path. `awk`, `sed`, `find`,
scripts and `git` commands other than reading ones are not on it, and a command written with `${…}` or an `args` entry
such as `text=Done` that reads as a credential assignment does not count, since the import would refuse it. `prompt` and
`agent` hooks run as well. This is a filter over the command's text, not a proof: it does not run the command, it
assumes the default base image, and it says nothing about what the command does, so read the list before you choose.

A command that only calls a script of yours under `~/.claude/hooks/`, such as `~/.claude/hooks/format.sh` or
`python3 $HOME/.claude/hooks/format.py`, is runnable too (through `sh`, `bash` or `python3`), and accepting copies that
script with the hook. A script the command executes itself needs a shebang for one of the three, such as `#!/bin/bash`
or `#!/usr/bin/env python3`. Python packages your script imports beyond the standard library are not installed for you.
The dialog does not show what the script contains.

A script stays out if it is missing, links out of the directory, is not a text file, is very large, or holds a
credential your settings name. A line the screen is unsure of — a word that could be a token behind a secret-named
`${VAR:+…` only after the first `;`, `|` or `&` in its operand with no secret-named assignment after it, or a command
substitution `$(…)` directly after the `-`, `:-`, `=` or `:=` of a key-like variable, quoted or not, such as
`${API_TOKEN:-$(cat secrets-v2/token)}` — does not keep the script out by
itself: the hook question names the line it starts on (`from line N`), and asks whether to copy the script anyway, with
`no` as the default and the line shown only on request. `no` leaves out the hook and its script, and the report names
the line; a question that fails decides like a `no`. A declined script stays out for every referrer, such as a status
line. A fallback of a key-like variable written with a backtick or with text before the `$(` keeps the script out
with no question.

A script whose check is certain — a known token shape, a literal under a secret-named name, a webhook URL, or a
`${…:+…}` find whose operand holds a word that could be a token before the first `;`, `|` or `&`, including an
assignment form such as `PASSWORD="${TOKEN:+on}abc123def"`, or holds one only after the cut when the rest assigns to
a secret-named variable (plain, `export` or `local`) — still keeps hook and script out, with no question; the
hooks question and the report name its line without showing its content when a single line holds the find, and name
no line when only the whole script matches. `--yes` and runs without a terminal never copy
a script the screen is unsure of. The status line's script copies without a question and keeps the plain screen, so a
`curl --tlsv1.2 …` or `cat secrets-v2/token` inside such a fallback passes there, and as an ordinary command anywhere.

If the per-repository agent config directory is usable, a symlink at any component of the managed script destination,
including the final file, prevents the copy. agents-sandbox reports only that it did not copy the script because of the
symlink. When the destination path has no symlink, an earlier managed copy with different content, or your project's
`.agents-sandbox` config or a `home:` entry supplying a different file at the script's path in the sandbox, also keeps
the host script out. For a script the command executes itself, a non-executable supplied file does too. A copied script
is checked at import; a file you add at that path later runs instead of the copy.
Other files in the directory are not copied, so a script that reads or sources a neighbour misses it. The copy goes one
way: what the agent changes in the sandbox never reaches your host.

Under each hook it offers, the dialog warns about what is likely to be missing in the sandbox, by name only:

- environment variables that the command or shell script reads and that neither your `env` and `env.secret.yaml` files
  nor the imported settings' `env` provide. Set them in your project's
  `.agents-sandbox/env`, secrets in `.agents-sandbox/env.secret.yaml` (see
  [Secrets]({% link configuration/secrets.md %}));
- common programs that a shell script calls and the default image lacks, such as `prettier`, `go` or `ssh`. Install
  them in your [project Dockerfile]({% link runner-image.md %}).

A warning never leaves a hook out. The check reads the text and covers common cases only: it does not follow imports,
sourced files or other programs, and it does not look into Python and Node scripts at all, so a hook without a warning
can still fail.

The default sandbox image has no Node.js. Hooks that call a Node script or a Node program (`node`, `nodejs`, `npm`,
`npx`) are listed with the others and marked; with agents whose image installs Node itself (`pi`) none is marked. If
your project has no `.agents-sandbox/Dockerfile` and you choose such a hook, the import asks whether to create one with
the `# agents-sandbox:node` marker, and records your answer as
[approval]({% link configuration/launcher.md %}#approving-project-config-changes) of that file. The file is part of your
project, so if you commit it, your team gets Node in the image too. The next build copies Node 24 from the
`agents-sandbox-node` tool stage into the image at the marker; with `--no-rebuild` the hooks fail until you rebuild. Answer
no and those hooks stay out, while the other chosen hooks are imported.

The launcher never changes a Dockerfile that exists. With one, and when you run the import from a subdirectory of the
checkout, the chosen Node hooks are imported without a question, and the launcher shows what installs Node. If you have
a Dockerfile and your image lacks Node, add the `# agents-sandbox:node` line to its final stage, before the steps that
need node, and rebuild. If you have none, the launcher shows the whole file, with its `FROM` line, and where to create
it. A Dockerfile an earlier version of the import wrote with a `RUN` install keeps building; replacing that block with
the marker line is how it takes the pinned release.
Without Node these hooks do not work, and a `PreToolUse` check among them does not block.

Left out are, with the reason shown: other scripts, programs the image lacks such as `deno`, host desktop tools such as
`osascript` or `afplay`, `http` and `mcp_tool` hooks, hooks with settings other than the command or prompt, `args`,
`timeout`, `statusMessage`, `if`, and `async`, hooks with an `if` on an event other than a tool event (Claude Code never
runs those), and anything too long to show or holding what looks like a secret or a webhook URL. Also a hook whose
script you left out at the unsure-line question stays out, with the line it starts on named in the report. The dialog shows an
`if` condition, a configured timeout, and whether a command runs in the background, where it cannot block. A `PreToolUse` check that is left
out, or that you do not choose, protects nothing in the sandbox. Choosing no hook leaves `hooks` out. Hooks in a project's `.claude/settings.json` are part of the workspace and
are not affected by any of this.

A `PreToolUse` check whose program is missing in the sandbox, whether imported, from a project's settings or from a copy
made unchanged, does not block by itself: Claude Code reports the failed hook and runs the tool anyway. The call is
blocked only if the hook still [exits with code 2](https://code.claude.com/docs/en/hooks) or denies it, for example
because the script handles the missing program that way, or if the hook sets `onFailure: "block"`. The dialog does not
offer hooks with `onFailure`; they reach the sandbox through a project's settings or an unchanged copy. A `statusLine`
can be imported in the [summary](#settings-that-run-a-program).

With `provision-host-config: true`, your host's `settings.json` reaches the sandbox unchanged, hooks and any secrets in
it included, whatever you chose, unless agents-sandbox provides a `settings.json` of its own. A refused import writes
none.

For a notification, use `notify-send` in the hook instead of `osascript`: the sandbox
[forwards it to your host]({% link configuration/notifications.md %}#notify-send-in-the-sandbox) while notifications are
on.

To add a hook that was left out, add an equivalent to the imported copy on your host,
`~/.config/agents-sandbox/<slug>/claude/settings.json`, and add missing tools to your
[project Dockerfile]({% link runner-image.md %}). A hook added only inside the sandbox is lost on the next run when its
event also has an imported hook, since that copy is applied again every run. If the import took no hook (none could
run, or you left `hooks` out), also list `hooks.**` under `learn.safe-key-patterns.claude-code` in the
[per-slug config]({% link configuration/launcher.md %}#per-slug-configuration); without it learn mode saves no setting
change from that file.

### Codex config

This applies to codex when `experimental.strict-config-transfer` is `true`. The first-run copy of `~/.codex/config.toml`
then follows a policy reviewed against codex 0.180.0, and the file is copied whole or not at all:

- Copied are the model and reasoning settings, size limits, `web_search`, `file_opener`, `approval_policy` with
  `on-request`, `cli_auth_credentials_store` and `mcp_oauth_credentials_store` with `file` or `auto`, the theme and
  a few display switches, and `model_providers` entries. `keyring` and `ephemeral` are yours to decide: the sandbox
  probably has no keyring, and an ephemeral login is lost. Comments are not copied.
- `sandbox_mode` imports `read-only` and `danger-full-access`. A host `workspace-write` value is left out, and the
  [import summary](#choosing-what-to-import) names it with its reason: codex's own sandbox is redundant, the VM is
  the boundary for codex's commands. Without it, codex keeps the launcher's default (`danger-full-access`), and
  codex with no sandbox of its own turns `web_search = "cached"` into live search.
- Of `features`, only these switches are copied: `shell_tool`, `view_image`, `sleep_tool`, `unified_exec`,
  `shell_snapshot`, `multi_agent`, `goals`, `fast_mode`, `ultrafast_mode`, `image_generation`, `mentions_v2`,
  `prevent_idle_sleep`, `enable_request_compression`, `unbounded_connection_retries` and
  `default_mode_request_user_input`. Any other one could reduce an approval prompt or load code, or has not been
  reviewed.
- What codex recorded about its own use (`[projects]`, `[notice]`, `[tui.model_availability_nux]`, `tui.screen_reader_detection_done`) is left out, and the
  import says so. Your `hooks` have [their own import](#codex-hooks).
- A remote MCP server with exactly a fixed `url` and `bearer_token_env_var` is reviewed and shown in the
  [import summary](#choosing-what-to-import) with its `url`, recommended for taking over; you can leave it out there.
  The `url` must be `https` with a plain host named literally (no variable or `${…}` expansion, userinfo, query or
  fragment); the variable must be declared as an [env secret]({% link configuration/secrets.md %}) for the URL's host,
  with no `header_fields` or one that includes `authorization`. An undeclared variable set on your host is offered as a
  secret like a provider's `env_key`, scoped to that host and the `authorization` header; a local host, the host
  gateway (`host.microsandbox.internal`), or a port other than 443 refuses. Every
  other MCP server (whatever its `url`), `notify`, `plugins`, `marketplaces` and `otel` is left out unless you switch it on in the
  [import summary](#choosing-what-to-import), which copies it unchanged. An MCP server's `http_headers`,
  `env_http_headers` and `env` stay refused.
- Any other setting, `approval_policy = "never"` included, is yours to decide in the summary. A non-string
  `approval_policy`, including a `granular` table, refuses the import.
- `approval_policy = "untrusted"` cannot be taken over: codex no longer accepts it and does not start with it.

A provider needs a `base_url` with `https` and a host name, or one that points to your own machine, and a path of
`/v1`, `/openai/v1`, `/api/v1` or none; you can take over another path in the summary. Its key is handled like this:

- A literal `experimental_bearer_token` becomes a secret in `env.secret.yaml` for the provider's host, limited to the
  `authorization` header, and the copy names it with `env_key`. This needs port 443.
- A provider on your own machine (`localhost`, a loopback address or `host.microsandbox.internal`) cannot have a key:
  the sandbox substitutes no secret there, so `experimental_bearer_token` and `env_key` refuse the file, even with a
  declared secret. Remove the key from the provider to import it.
- An `env_key` is kept when an `env.secret.yaml` in your user config declares that variable for the provider's host,
  with no `header_fields` or a list that includes `authorization`. A declaration in the project's
  `.agents-sandbox/env.secret.yaml` does not count.
- If nothing declares the variable and it is set on your host, an interactive import offers to create the secret from
  it. The prompt names the variable and the provider's host, never the value, and Enter accepts it. The secret goes into the
  `env.secret.yaml` your user config keeps for this project, is sent only to that host in the `authorization` header,
  and the sandbox sees a placeholder. The name must be upper-case words joined by `_`, such as `CORP_API_KEY`, and the
  provider must use port 443.
- Without that secret (you decline, there is no terminal, or the variable is unset) the provider is not copied: leave it
  out in the [import summary](#choosing-what-to-import), or the import refuses the file and names the variable and the
  host. Declare the secret in your user config, then import again with `--setup`.
- A hook that holds the value of a variable an `env_key` names is not imported.
- Azure's `query_params` imports when `api-version` is its only parameter, holding a calendar date, that date with
  `-preview`, or the word `preview`, for example `query_params = { api-version = "2025-04-01-preview" }`. Any other
  parameter or shape refuses, and the import names the parameter that refused.
- A provider with `http_headers`, `env_http_headers`, `auth`, `aws`, `requires_openai_auth = true` or
  `supports_websockets = true` is refused, and so are `openai_base_url` and `chatgpt_base_url`.

With `experimental.strict-config-transfer` on, agents-sandbox saves changed `model`, `review_model`,
`model_reasoning_effort`, `plan_mode_reasoning_effort`, `model_reasoning_summary`, `model_verbosity`,
`hide_agent_reasoning`, `show_raw_agent_reasoning`, `file_opener`, the reviewed TUI settings (`tui.theme`,
`tui.animations`, `tui.show_tooltips`, `tui.vim_mode_default`), and `features.shell_tool` from a Codex session, and the
reviewed security settings: `sandbox_mode` with its three values, `approval_policy = "on-request"` or `"never"`, and
`web_search` with its reviewed values. The security settings are offered as one choice and start under **Leave out** until
you switch them on, because they change each other's meaning; `approval_policy = "never"` names that codex then runs
commands without asking, and **Save all** does not take it. For the same reason, if agents-sandbox cannot save one of the changed
security settings, it saves none of them and names them. It names and leaves out size limits and other reviewed `features`. A
removed setting is not removed from your managed config.

A new provider — a `model_providers` entry whose id is absent from the start config and the current config snippets —
is asked as one choice with its `model_provider` and model; a literal token becomes the secret its `env_key` names,
limited to `authorization`, and requires port 443 as on import.
Every other reviewed setting is fixed. If the session changes or removes an existing `model_provider`, `model_providers`
entry, or another fixed setting, agents-sandbox saves nothing from that session. Removing `sandbox_mode`, `approval_policy` or
`web_search` refuses the whole save too, and so does `approval_policy = "untrusted"` or a non-string `approval_policy`,
such as a `granular` table. Other unrecognized `approval_policy` values are named and left out. The `profile` selector and the full
`profiles` table are fixed too, so any session change under them refuses the whole save. Profile `openai_base_url` and
`chatgpt_base_url`, provider `auth`, and MCP or telemetry header helpers also refuse the save. Settings agents-sandbox
has not reviewed are offered as asked lines in the save selection, like opencode2 and Claude Code; a setting that
cannot be chosen is named in a warning.

A saved model also needs the profile selector, the full profile table, the top-level provider setting, and the complete
provider table unchanged in the launcher config when you accept the save. If any of those changed since the session
started, the model stays out.

Codex's own `[projects]`, `[notice]`, `tui.model_availability_nux`,
`tui.screen_reader_detection_done`, and `[hooks]` records are not saved and do not block
other settings. The managed file keeps its own records. A successful save patches only the changed settings into the
per-slug user config for this repository; it never writes a project or group config file. If you typed a token into the
file inside the sandbox, learn mode still proposes to store it as a secret; name it with `env_key` in your own
`config.toml`, in place of the token.

A new provider's model also needs its `model_provider`; the choice covers both in one line, saved whole or not at all.
If `provision-host-config: true` copies your host `~/.codex/config.toml` into the sandbox and no agents-sandbox config
for Codex exists yet, learn mode does not save a new one because it would replace the copied file. In that case, import
the host config with `agents-sandbox run --agent codex --setup`, then set `provision-host-config: false`.

### Codex hooks

This applies to codex when `experimental.strict-config-transfer` is `true`. The import leaves the `hooks` of
`~/.codex/config.toml` out of the [config copy](#codex-config) and reviews those and the ones in `~/.codex/hooks.json` as described for
[Claude Code](#claude-code-hooks): you choose which of the hooks that can run in the sandbox to import, and get the same
warnings and the same offer to add Node.js. The chosen hooks go to `~/.config/agents-sandbox/<slug>/codex/hooks.json`,
and the scripts they call from `~/.codex/hooks/` to the `hooks/` directory beside it. Without a terminal, no hook is
imported. A hook you turned off on your host (`enabled = false` under `[hooks.state]`) is imported as an active one.

codex does not run an imported hook until you trust it. When it first starts in the sandbox it shows "Hooks need
review": choose "Trust all and continue", or review them one by one with `/hooks`. The trust stays in the home volume of the
sandbox, so codex asks again only for a new or changed hook, or in a new home volume. Neither your host's trust nor the
sandbox's is copied, and saving a learning session saves no hook change. The trust covers a hook's definition, not the
script it calls: if you import a changed script under the same command, codex runs it under the earlier trust.

With `provision-host-config: true`, your host's `config.toml` reaches the sandbox unchanged, hooks, trust and any
secrets in them included, whatever you chose, unless agents-sandbox provides a `config.toml` of its own. The import
writes none when your file holds only hooks and codex's own records, or is refused.

A hook whose command, matcher, status message or script holds a key, token or other secret value of your `config.toml`, such as an
`experimental_bearer_token`, an `http_headers` entry, a token among an MCP server's `args` or a password in a URL, is left
out. Values shorter than eight characters outside the provider and environment credentials are not compared, and neither is
an encoded form of a value. A value of upper-case letters, digits and underscores that starts with a letter is also
taken for a variable name, and not compared, when it is the value of a secret-named setting such as
`experimental_bearer_token`, or of a secret-named flag or `NAME=value` argument, even if it is a literal secret. Tokens of `~/.codex/auth.json` are not compared.

What differs from Claude Code:

- `prompt` and `agent` hooks are left out, since codex does not run them, and so is a hook on an event codex does not
  have, such as `Notification`.
- `onFailure` is accepted. With `"block"`, codex blocks the tool call when the check fails, for example because its
  program is missing, and the dialog marks the hook with "blocks when it fails". Without it, the tool call still runs
  unless the hook denies it or exits with code 2 and a message on stderr.
- A command with a shell expansion that carries its own text, such as `${NAME:-text}`, is left out.
- A script that a hook calls by its absolute path in your `~/.codex/hooks/` is called from `$HOME` in the copy.
- codex sets no `CLAUDE_…` variables, so the dialog warns about a hook that reads one.

A `hooks.json` that agents-sandbox already provides to codex is kept, and your host's hooks are then not imported. To choose
again later, delete the imported `hooks.json`, `config.toml` and `hooks/`, and run with `--setup`.

Deleting the imported files does not remove the hooks from the sandbox: `~/.codex/hooks.json`, `~/.codex/hooks/` and
codex's trust stay on the home volume, and the hooks keep running. To stop them, also delete `~/.codex/hooks.json` in the
sandbox, or reset the home volume.

### pi settings

This applies to pi when `experimental.strict-config-transfer` is `true`. The first-run copy follows a policy reviewed
against pi 1.12.0 (pi 1.12.0's own published schema and sources), file by file for `settings.json`,
`models.json`, and `mcp.json`, read together:

- Copied from `settings.json` are the preferences pi documents (theme, TUI and output chrome, timeouts, compaction,
  notices, markdown and codemode switches, and the thinking budgets), the model selectors it starts from, and
  restrictions: `images.blockImages: true`, `defaultProjectTrust: never`, a `defaultTools` list with `-tool` or
  `!pattern` removals, and `extensions` entries that only disable or exclude pi's own extensions. What pi records about
  its own use (`lastChangelogVersion`, the radius intro marker, its extension changelog versions, `deviceId`, and
  `trackingId`) and the `$schema` link are dropped, and the import says so.
- A selector names one provider pi builds in and the provider file imports: `defaultProvider`, a qualified `enabledModels`
  entry and the provider-qualified entries of a `defaultModel` pair or a `modelThinkingLevels` key are taken over or
  asked about, and a provider outside that set is never copied silently. Unqualified list entries ask, because pi
  resolves them against every provider it has.
- The provider file reviews provider entries (`name`, `baseUrl`, `api` over the chat APIs pi runs, `apiKey`, and
  headers), with the endpoint rules the [provider endpoints](#provider-endpoints) section describes for localhost and
  host-gateway routes, and the fields pi composes or routes around (`compat`, `oauth`, image model overrides, sampling
  tables, per-model `baseUrl`, `cost.tiers`) left out with their reason. An `apiKey` or credential header travels as a
  secret like any other provider key.
- The MCP file reviews remote HTTP servers with a plain `url` (`type` `http` or `streamable-http`), their `enabled`,
  `exposure`, `toolExposure`, `description`, `timeout` and `protocol` fields, and their headers; stdio servers are left
  out with the reason `runs a program`, and so are `oauth.clientSecret`, `auth.provider`, and pi's own auth metadata. A
  plain server imports; you sign in inside the sandbox.
- Host-side settings are never copied: `packages`, `httpProxy`, the legacy `apiKeys`, `sessionDir`, the shell
  settings, `externalEditor`, `npmCommand`, the `prompts` and `themes` trees, and a `skills` array of host paths.

pi's own settings and a learning session's save come from the same list: pi's own records drop from both sides
before the comparison. The reviewed preferences and any added restriction are preselected; introducing a provider the
baseline did not hold and switching pi's image blocking off start under **Leave out** until you switch them on, and a
tools change that does not spell the baseline's tool list — bringing a tool back or switching pi's inactive tools
on, replacing the narrowed set with a wider one, or reordering the `+name` and `-name` entries pi applies in order —
asks there too instead of installing the new start set unasked. Appending `-` entries to that list, or to the list
agents-sandbox recorded none of, saves itself, and against the baseline's empty list such appends ask instead, since
pi resolves the empty list to no tools and the removals against its default. Losing
a restriction, widening pi's project trust or analytics, or moving pi's project trust to a word agents-sandbox has
not reviewed while the save covers its value (pi would read the unknown word as its own default, ask) refuses the
whole save, and a changed endpoint, key or header of a provider or MCP server the launch baseline holds rejects the
save too, so no write-back copies a credential you typed in. A `providers` or `mcpServers` table the session wrote
into `settings.json`, which pi reads from its other two files alone, refuses the save when it differs from what
agents-sandbox provisioned, so the changed key and header checks of those two files always decide their own rows.
Every other change in `models.json` or `mcp.json`, such as a
provider's display name or a server's flag, is named per file with the *only settings in `settings.json` are saved*
warning and left out, beside the changes that do save.

### opencode2 MCP servers and plugins

The opencode2 copy can include the remote Context7 server (`https://mcp.context7.com/mcp`, with `type: "remote"`,
`oauth: false`, and no other server fields) under `mcp.servers.context7` or the legacy `mcp.context7`. It can also
include the remote GitHub server (`https://api.githubcopilot.com/mcp/` or its `/readonly` variant, with
`type: "remote"`, `oauth: false`, and an `Authorization` header as the only header) under `mcp.servers.github` or the
legacy `mcp.github`; the token is stored as a secret like any other MCP header token. It can
also include `@fro.bot/opencode-plugin@0.1.0` as the only entry in `plugins` or legacy `plugin`. The plugin runs
code inside OpenCode and provides session-history tools. Local commands, other endpoints, credential fields,
local plugins, and plugin options are outside these reviewed forms. A Context7 or GitHub entry
in another form is handled like any other MCP server: you decide about it in the import summary. Its environment is
refused, as is any `oauth` value other than `false`.

A token in a credential header of a remote server with an `https` URL is stored as a secret instead of being
copied. A header counts as a credential when it is `Authorization`, `X-API-Key`, or its name marks a key, token, or
secret (`PRIVATE-TOKEN`, `X-Auth-Token`, `Ocp-Apim-Subscription-Key`). A bare value, or one behind `Bearer`, `Basic`, or
`Token`, becomes `${MCP_<SERVER>_TOKEN}` with the scheme kept (`_API_KEY` for `X-API-Key`; otherwise the header's own
name), and the secret is sent only to the server's host, in that header.
The import summary names the host before you accept. The reviewed GitHub entry, and a remote server that a saved
`learn.safe-key-patterns` entry already covers, are recommended for taking over. The reviewed GitHub entry stores its
token, scoped to `api.githubcopilot.com` and the `Authorization` header, without a question. After the import,
agents-sandbox lists every header token it stored. A server
that both `opencode.json` and `opencode.jsonc` give a `type` or `url` refuses the import. A header that is no
credential, such as `X-Project`, is an ordinary setting of its server. Cookies, `Host`, and
`Proxy-Authorization` are never copied. Other schemes such as `Digest`, servers reached over plain HTTP or on your
own machine, and a value holding opencode2's `{identity:<id>}` placeholder are refused; the report names the server
and the header, never the value. It says to remove or correct the
header and, for a credential header on an eligible server, to declare the token in `env.secret.yaml` with its `host` and
`header_fields` and reference it as `{env:NAME}`.

A refusal in any member prevents the import of the whole config, including otherwise eligible settings in the same
or another file; instruction files are copied independently of a refusal. For example, a provider configured in two members
refuses the import because opencode2 merges those files. The report names refused paths and their reasons without
showing values. If a managed copy appears in the per-slug config while the seed runs, the seed leaves it as it is
and copies nothing. A failed copy removes what the seed wrote and puts your `env.secret.yaml` back as it was;
anything it cannot remove, or keeps because it changed in the meantime, is named in the report. If that failed copy had also
created the agent directory, the seed does not copy your instruction files and removes the directory if nothing is left in
it, so that it does not displace a legacy `opencode/` directory in another checkout. The report lists the files it
withheld; copying them in yourself creates the directory and has that effect.

An MCP server or your `formatter` table that cannot be copied is left out, and the rest is imported. Without the table
your formatters do not run in the sandbox, and the summary says so. If a setting that stays refers to a left-out server
(a permission such as `jira_*`), the summary names both, and the mention stays. A left-out entry is not offered again
later: it is part of your host config, not of the managed copy.

Plugins are decided one by one. When the `plugin` or `plugins` list holds more than the reviewed plugin and the
file would otherwise import, an interactive run asks about each entry, by name:

- A package name or `name@1.2.3` can be imported unchanged. agents-sandbox has not reviewed it, and opencode2 downloads
  and runs it in the sandbox. The reviewed plugin is kept without a question.
- A local path, an entry with options, or any other form cannot be imported; the question says why. For a local plugin,
  copy the plugin file or directory into
  `~/.config/agents-sandbox/<slug>/opencode2/plugins/`; that directory is copied into the sandbox, where opencode2 loads
  it. If the plugin imports npm packages, they must also be installed in the sandbox: see
  [Install Opencode Plugin Dependencies]({% link recipes/opencode-plugin-dependencies.md %}).
- An entry that is no package name or path, is very long, or looks like a secret is shown as `entry N` and cannot be
  imported.

An entry you add to the managed config by hand with options, or with a selector such as `name@latest`, makes learn mode
refuse to save changes to that file; a plain package name needs `plugins.**` (or `plugin.**` for the `plugin` list) in
`learn.safe-key-patterns`. The question about a plugin that cannot be imported defaults to going on without it, so Enter
leaves it out and the rest of the import goes on; answering `n`, like a prompt that fails, stops the import.

**A check a left-out plugin performs, such as before a tool call, is missing in the sandbox**; the question says so.
The entry stays in your host config. A list with a `-name` entry (which switches a plugin off) or an `{env:…}` or
`{file:…}` reference is not split: it refuses the import as before. Importing a plugin records `plugin.**` or
`plugins.**` in the per-slug `learn.safe-key-patterns.opencode2`, which lets learn mode hold the list fixed. The import
itself ignores such a pattern, also one you wrote yourself: every later interactive import asks about each plugin again,
and a non-interactive one refuses the config. For `@mohak34/opencode-notifier`, the question points to the
[session alerts]({% link configuration/notifications.md %}) agents-sandbox can raise itself once you turn them on.

The plugins you keep can be what refuses the import, for example when you keep one in `plugin` and one in `plugins`, or
one in each of two config files. The report then names them as one reason the import does not work; run it again and
leave them out.

A provider's literal `apiKey` becomes a secret scoped to the provider's endpoint host: the `baseURL` host, else the
host models.dev records, else the reviewed default host of providers such as `anthropic` or `openai`. With
`experimental.strict-config-transfer` on, a new secret is limited to
[authentication headers]({% link configuration/secrets.md %}#header-substitution-scope) when the key goes to the
provider's own host; a gateway, also under a listed provider id such as `openai`, gets an unlimited secret. A region- or
account-bound provider such as `azure` needs a `baseURL`. A credential for a remote `https` endpoint on a port other
than 443, such as `https://llm.example.com:8443`, refuses the import, for a provider and for an MCP server: the sandbox
inserts secrets only on port 443, so the credential would never authenticate. Write-back also refuses a new or changed
literal credential on such a port; only one unchanged from the baseline does not block another change. A reference to a
secret you already declared is still copied. A literal key for an `https://host.microsandbox.internal`
endpoint is not copied, because the sandbox does not substitute the secret on that route; reference a secret you
declare instead. A `{env:NAME}` reference copies only when a user `env.secret.yaml` or `env.secret` already declares
`NAME` for that host, read with the same precedence as at startup. In an interactive run, a missing `{env:NAME}`
secret whose host variable `NAME` is set is offered first: the prompt names each variable, its host, and any header limit,
never a value, and accepting stores the variable's value as a secret for this repository, sent only to that host. The
variable is read again when the import runs; one that is no longer set refuses the import. A non-interactive run, a
declined offer, and a variable that is unset or holds several lines, fewer than eight characters, padding whitespace, or control or invisible characters leave the reference undeclared, so the setting that holds it is left out of the import. The offer is made only if the import would succeed once you accept the later offers, so a file that also fails elsewhere gets no offer. Nothing is offered for a common name the sandbox or its tools use (`PATH`, `HOME`, `HTTPS_PROXY`, `GIT_*`, `DOCKER_*`, and similar), a name your project already declares, a name two references scope differently, a key for a plain-`http` or local host, or one for an endpoint on a port other than 443. A `${NAME}` reference also needs that declaration's
`placeholder` to be `${NAME}`, because opencode2 sends it verbatim. Such a declaration alone does not count as existing
configuration, so the first run still offers to learn from your host setup.

Both strict and heuristic imports refuse a name declared in either project `env.secret.yaml` or legacy `env.secret`,
even when a user scope already declares it. The import checks those files when the project layer is awaiting approval and
refuses when either file cannot be checked. Strict import refuses the whole transfer unit; heuristic import leaves the
affected config file unseeded.
The check covers a secret value the import would save, not a config that only references such a name.

A setting outside the policy that you take over in the [import summary](#choosing-what-to-import) is recorded, when
the copy goes ahead, under `learn.safe-key-patterns.<agent>` in the
[per-slug config]({% link configuration/launcher.md %}#per-slug-configuration). You can also add patterns there
yourself: the exact dot-separated keys, such as `theme`, with a final `.**` to cover a key and everything under it, such as
`mcp.my-server.**`. Keys are case-sensitive and there are no wildcards. A pattern without `.**` allows a single
value only, not a list or an object. Only a user config can allow paths; a project
config entry is ignored.

When neither project secret file declares a name, a project config can still mention it, such as `{env:NAME}` or `$NAME`.
A secret the import saves under that name applies to the project config too, so what it sends to the secret's hosts carries
the real value. The import still saves the secret and warns you, naming the files. If the project should not use it, rename
or remove the name in those files. Removing the secret from the per-slug `env.secret.yaml` instead leaves the imported
config with an unresolved placeholder.

The warning covers only the agent config in `.agents-sandbox` and the sources of its `home:` entries. Workspace files the
agent reads itself, such as `opencode.json`, `.mcp.json`, `.claude/settings.json`, or `.codex/config.toml`, are not
searched.

It also copies the agent's instruction files, such as `CLAUDE.md`, `AGENTS.md`, and the `skills/`, `commands/`, and
`prompts/` trees, up to 200 files and 2 MiB. Only Markdown is copied without asking. For a skill that also holds scripts
or other files, agents-sandbox lists its files and asks whether to copy it; the default is no. After a yes it copies the
whole skill with its file permissions, and the agent can run the scripts in the sandbox. It does not review them. A skill
with scripts is skipped when it holds a symlink or a dotfile such as `.env` or `.netrc`, and so is anything that changes
while setup asks.
`.git`, `node_modules`, `__pycache__`, and `.DS_Store` are never copied, so a script that needs installed packages needs
them installed again in the sandbox.

A file with a line such as `export OPENAI_API_KEY=...` is skipped, and a skill holding one is skipped whole. So is a
skill with a file other than Markdown that is not text, such as an image, because it cannot be checked for secrets. To
use a skipped skill, copy it yourself or use
[drop-in provisioning]({% link configuration/agent.md %}#drop-in-provisioning-opt-in). For opencode2, Claude Code, Codex, and pi, a file or
hook script is also left out when it holds the value of a host variable your config names (`{env:NAME}`, `${NAME}`,
Codex's `env_key` or `bearer_token_env_var`) or of a credential written in the config, and agents-sandbox names the file and the variable. Values
shorter than eight bytes and variables that hold the path of a directory are not searched. A symlink into your home, such as a dotfiles
checkout, is followed for Markdown files and for a skill's directory; one pointing outside it is skipped. If the path to
the per-repository agent config directory goes through a symlink, the host import is refused before its import
questions. Otherwise, a symlink at any component of a managed destination path, including the final file or skill
directory, prevents that copy. The report says only that agents-sandbox did not copy it because of the symlink. At a
symlink-free destination, a file or skill
with an existing managed copy is left in place and named. A Claude Code skill, subagent, or command can declare
`hooks`, `mcpServers`, `permissionMode`, or `allowed-tools` in the YAML block at its top. Such a file is copied unchanged and not
reviewed, and agents-sandbox names it. This is a one-time copy into the per-repository config
directory, and later edits on the host do not follow. A copy made to a symlink-free destination takes precedence over a
drop-in copy of the same file, so edit it there, or delete it to fall back to the drop-in. Editing the host files does
not bring the menu back.

"Configure it myself" is the only choice that turns on
[drop-in provisioning]({% link configuration/agent.md %}#drop-in-provisioning-opt-in), and it warns first.

The choice is recorded, so later runs start the agent directly. If no managed config layer exists, a change to your
host agent config can bring the menu back.

## Reopen the setup menu

To revisit setup or retry a refused host import after a launcher update, run `agents-sandbox run --setup` in an
interactive terminal. To select a specific agent, add `--agent <name>`. `--yes` cannot be combined with `--setup`:
setup asks questions that `--yes` does not answer.
Choose **Learn from my host setup** to check the current host files again, even if they have not changed.

Opening the menu keeps your existing launcher configuration. If a config import would overlap with managed agent config
(including config supplied by `home:`) or displace a legacy agent config directory, the menu names the conflict and
imports no config. A conflict detected later also prevents it.

The host import then still copies your instruction files and skills, also when your host has nothing else, and asks
again about each skill with scripts. If the path to the per-repository agent config directory goes through a symlink, the
host import is refused before its questions. Otherwise, a symlink at any component of a managed destination path,
including the final file or skill directory, prevents that copy; agents-sandbox reports only that it did not copy there
because of the symlink. At a symlink-free destination, it copies a file or skill as a whole only if no managed copy exists in your user
or project config, and names each one it leaves in place. A copy to a symlink-free destination can replace a file of the
same path that you or the agent created in the sandbox. Nothing is copied where that would displace a legacy agent config
directory. For opencode2, Claude Code, Codex, and pi,
nothing is copied while a config file of
yours on the host cannot be read, because it could not be checked for your secrets.

The import uses the same checks for secrets as the first-run import. **Learn by using it** offers changes for
review after the session. While `provision-host-config` is on, both learning choices ask first to switch it off for
this checkout, because learning derives its own config: a yes sets `provision-host-config: false` in the
per-repository config, and a no keeps learning off. A copy the project config or
`AGENTS_SANDBOX_PROVISION_HOST_CONFIG` sets is refused there without asking, since a written config value cannot
override either: run `agents-sandbox config harden`, or unset the variable, to switch it off. **Configure it
myself** asks whether to copy raw host config into the sandbox for this run; answering no disables raw
provisioning for this run even if you enabled it in your config.

A host import writes to the user config shared by all clones of the same repository. Setup checks the config layers
visible from the checkout where you run it. If the import creates the primary `opencode2/` directory, another clone
that still uses a project-local `opencode/` directory stops using that legacy directory. Its files remain in place.

Use `--setup` on a run that attaches to the agent. `--learn` starts a learning session directly and cannot be combined
with `--setup`. If the pending session's home is unresolved, start a normal run for that agent first. Review any session
that run preserves with `agents-sandbox config learn`, then reopen setup.

## Troubleshooting a refused import

The import report names each refused file or setting and the reason, never a value. A refusal no setting holds refuses
the whole transfer unit; one a setting holds leaves that setting out and imports the rest. The common reasons:

| The report names ... | What to do |
| --- | --- |
| A file that holds a credential the import cannot replace: a header value, a URL with a password, a token in a command, or an unknown entry in an `env` or `headers` table | Remove the credential from the host file |
| A file automatic transfer cannot read unambiguously: a duplicate key, trailing data, a second YAML document, or JSON5-only syntax | Fix the file so one reading is unambiguous |
| A secret the config needs but nothing declares | Declare the secret in the per-slug `env.secret.yaml` with its host and header |
| A symlink in the path to the per-slug agent config directory | Remove the symlink; the import is refused before its questions |

After the fix, run `agents-sandbox run --setup` again. It checks the host files against the current policy even when
the files have not changed since a refusal; a launcher update does not retry the import by itself.

## Learn from a session

Start the agent with `--learn`:

```console
agents-sandbox run --learn
```

During the session, agents-sandbox routes the sandbox's network traffic through a proxy it owns and reads the sandbox
home back afterwards. The proxy sees which destinations the session reached and which credential each request carried.
The observation proxy uses `http.Transport.Proxy` for a configured `http-connect` or `socks5` proxy, including its
credentials; without one, it dials HTTP(S) upstream directly. Plain `http://` requests go to an `http-connect` proxy in
absolute form, so a CONNECT-only proxy refuses them; they are never dialled directly. Raw non-HTTP CONNECT tunnels are
refused rather than dialled directly. Learning refuses to start with `socks4`. The read-back
finds the config files the session changed and the secrets in the sandbox home. The proxy verifies the upstream TLS
certificate; if a private CA intercepts your host's egress, see the
[Observation channel]({% link configuration/networking.md %}#observation-channel) settings.

Set up your agent as you normally would — sign in to a provider, add an API key, reach a private endpoint — and use it.
When you exit at an interactive terminal, agents-sandbox reports what it learned, including a line that names the
per-slug config dir the settings are saved in. If it recorded a learning session, it offers four choices:

| Choice | What it does |
| --- | --- |
| Review and save (the default) | Choose which changed strict agent-config lines to save; review other proposals one by one |
| Save all | Save proposals; learned key scopes and strict agent-config lines that need explicit consent still require a choice |
| Later | Write nothing and keep the session for [`config learn`](#review-a-session-later) |
| Discard | Write nothing and forget the session; the sandbox home stays as it is |

If agents-sandbox could not record the starting point, it omits **Later** because there is no session from this run to
keep. Ending the input (`Ctrl-D`) selects **Later** when a session was recorded; otherwise it selects **Review and save**.
With a recorded session, if you choose **Review and save** or **Save all** and accept nothing, a newly declined or
otherwise unresolved proposal keeps the session for `config learn`. A finding skipped only because its unchanged decline
was saved earlier does not keep the session by itself. A failed write also keeps the session so you can retry it. A run
without a recorded session keeps nothing for later.

For a strict managed agent config, the numbered selection replaces its yes/no question. **Accept** writes only the lines
under **Save**; **Change** switches the numbered lines; **Show values** shows the whole redacted values on request; and
**Save nothing** leaves the config unchanged. Lines that need explicit consent start under **Leave out**, including when
**Save all** opens the selection; **Save all** opens it when at least one changed line needs consent or is too large, or
is an unreviewed setting. An unreviewed setting is its own line with its name and type, and its line says the agent wrote
it; it starts under **Leave out** and **Save all** never selects it. A literal credential inside it, a credential helper,
or a setting that runs a program cannot be chosen. Recognized credentials stay hidden, also with **Show values**, and
their settings can still be selected when the full redacted value is safe to show. Agent-written text is escaped; a
setting whose full redacted value cannot be shown safely is not offered and is named, without its value, in a warning. A
selected setting that needs another line left out is left out with a note naming the needed line, and the selection is
shown again.

A changed value over 4096 bytes is listed by its name and size, such as `permissions.deny: 150 entries`, and starts under
**Leave out**. Switching that line on prints the whole escaped and redacted value, one entry per line, and asks a separate
question that defaults to No. **Accept** and **Save all** do not answer that question; without a terminal or at end of
input the value is not saved. A large value counts towards the selection only by its listed size, not its whole value. A
value over 64 KiB is not offered; the warning says it is too large and to add it to the [per-slug
config]({% link configuration/launcher.md %}#per-slug-configuration) by hand.

The selection has the same 200-line and 16 KiB bounds as import.

End of input at a large value's confirmation leaves that value out. End of input at the selection, or a prompt
error, ends that config's selection without writing it; findings already saved in this run keep
their writes. Without a terminal, in preview mode, or with `--yes`, learn mode writes nothing.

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
  service use. A tunnel still known only by IP is not added. The review numbers every entry the lock would add — the
  destinations the session used and the login hosts kept for the agent — and offers **Apply (accept all, default)**,
  **Modify (accept with exceptions, by number)** and **Skip**: Modify reads the numbers of the hosts to leave out, such
  as a telemetry host, so they stay out of the written list without editing the config afterwards. The entries you
  already allow and the denied destinations are listed apart. A short note under the list says only these destinations
  will be reachable, and that several providers can be learned by using them in one learn session. To learn another
  provider later, run a learn session with `--network public` (for example `agents-sandbox run --network public
  --learn`): the flag replaces the lock's `profile: none` for that run, so the provider is reachable, unless your `network.egress-deny` blocks it, and the
  proposal adds its destinations to the lock. A hostname entry
  works on plain HTTP, and on HTTPS connections the sandbox
  decrypts and re-encrypts to verify the host name, so the lock also sets the agent's `intercept-tls: on` unless it
  is already on or `disable-strict` is set. When the agent is signed in (claude-code, codex, opencode2, pi, kimi-code,
  qwen-code, or grok-build), the
  lock also keeps the host its sign-in renews its token at, even if this session did not renew it, so the agent does
  not lose access once its token expires. The review marks these as kept for the agent's login. A host your current
  policy does not let through is not added: a warning after the review names it, so you can allow it yourself or sign
  in again later; for a host your `network.egress-deny` blocks, it tells you to narrow that entry, and it names a
  host your `network.tls-bypass` keeps blocked while the sandbox decrypts and re-encrypts connections. Beside a
  proposed
  lock, the same warning names a sign-in whose renewal host learn mode does not know, which your policy then lets
  through only if it lists the host;
- a static secret for each credential it can attribute to a destination. In pi's `models.json` and `mcp.json` and in
  oh-my-pi's `models.yml`, this covers header values under any name, because a token can sit under a harmless one. A
  value of fewer than eight characters, or the headers `Accept`, `User-Agent`, `HTTP-Referer`, `X-Title` and a few
  like them, count as settings unless they look like a key. An MCP server's `oauth.clientSecret` in pi's `mcp.json` is
  never proposed, because the host it is sent to is only known from the server's metadata; add the secret yourself;
- a managed copy of each agent config file the session created or changed that the launcher merges, written to the same
  per-slug user config with each static secret value replaced by a placeholder. The value itself goes to
  `env.secret.yaml`; a file that holds only a sign-in, a credential the launcher cannot attribute to a destination, a
  value that looks like a credential it cannot replace, or a document automatic transfer cannot read unambiguously,
  stays in the sandbox. That last case covers a duplicate key, trailing data, a second YAML document, and JSON5-only
  syntax; ordinary config loading still accepts JSON5. A JSON or YAML copy is re-serialized when its credential is
  replaced: member and element order survive, comments do not.

  With `experimental.strict-config-transfer` on, opencode2's config is compared with what agents-sandbox provisioned
  when the session started, and only the settings the session added or changed in opencode2's `opencode.jsonc` are
  saved, into the per-slug `opencode.jsonc`. A setting an earlier session left in the sandbox home and that was not
  saved then counts as a change too. The file's other settings stay, but it is rewritten: comments and
  formatting are not kept.

  Nothing is saved if the session changed a setting the policy holds fixed, such as a reviewed MCP server or plugin,
  or a provider's `baseURL` or `apiKey`. A change of an opencode2 permission ruleset (`permissions` or `permission`),
  of `enabled_providers`/`disabled_providers`, or of `default_agent` is asked as one choice no matter whether it
  loosens or tightens. The question names every rule or provider the change adds or removes, shows the old value
  beside the new one for a rule the session gave another value, and says when it only reorders the rules; the names
  are the ones your agents-sandbox config held when the session started. A change whose lines cannot be shown
  whole, or one whose launch config no longer matches the provisioning of the session start, refuses the whole
  save. So does a change to a permission block that also holds an unreviewed setting, such as an unknown v1
  permission action, and a change your saved patterns cover. A consented permission list the session shortened is
  saved shorter, and the rule it dropped the question named: if another config snippet still sets that rule there,
  the write reports it and leaves the group out, so the rules beyond the per-slug config stay. A changed
  `baseURL` blocks the whole save even when its new path is unreviewed and
  would otherwise be left out. Nothing is saved if the session removed any MCP server or the plugin list, if the same setting appears in two of opencode2's config files, if your
  opencode2 config is still in the legacy `opencode` directory, if the session changed a provider or model and also edited
  another config file the launcher provides, such as an `opencode.json` from `home:`, or if another per-slug `opencode*` file merges after
  `opencode.jsonc`. A change that adds a provider, an API key, or a model switched to a provider you had not
  configured is asked about before it is saved. Moving `model` or `small_model` to another provider is asked about
  even when that provider is already configured: the question names the old and the new provider and says that
  prompts and code then go to the new one. A model change within the same provider is asked only when the provider is
  not in your start config. Consent for a provider or model target names the provider, not a host,
  because another snippet can supply its endpoint in the final merged config. API-key consent still names its checked
  host. Adding a reviewed MCP server (Context7 or GitHub) or Fro Bot plugin to a group that was absent or empty at the
  start and still is in your managed config and its snippets also requires consent.
  These additions require that there is no config sibling such as an `opencode.json` supplied by `home:`
  or eligible for direct host provisioning, even when direct host provisioning is off. Write-back also skips these
  additions, and still offers the session's other settings, if a launcher `env` or secret file sets `HOME`,
  `XDG_CONFIG_HOME`, `OPENCODE_CONFIG`, `OPENCODE_CONFIG_DIR`, or `OPENCODE_CONFIG_CONTENT`. In those cases, configure
  the integration manually in the config you use, or remove the override and start a fresh learning session. This
  check covers the current launcher scopes; it does not inspect OpenCode project or system config or a custom image's
  environment. If the launcher config no longer meets these conditions or the merged config changes while you're
  deciding, it saves nothing from the proposal. An empty native `mcp.servers` map counts as empty.
  The numbered selection lists changed settings with the same redaction as the [import summary](#choosing-what-to-import);
  stored credentials are noted, with their host shown only when it passes the import summary's display checks. The credential
  value is never shown. **Accept** saves the lines currently under **Save**, including lines the user switched on, and
  **Save all** opens the selection when one of its lines needs consent or is too large; those lines start under
  **Leave out**. A large value is listed by its size and confirmed separately.
  The saved config applies to future sandboxes for the repo, including other clones.
  A setting your project's agent config sets is left out, because the project
  config overrides it, and so is a change in opencode2's other config files, such as `opencode.json`. A
  change to OpenCode 2's `share` or `lsp` is named and left out because opencode2 ignores those settings. A setting the
  session removed is not removed from your config, but a list is saved as one value, so a list the
  session shortened is saved shorter. A change that saving would remove an entry your config already holds, anywhere
  inside the table, is not offered and is named in a warning. If agents-sandbox could not record the starting point,
  or a later start of
  the agent (with or without learn mode, or `agents-sandbox shell`) provisioned different agent config before the
  session's changes were saved, it saves nothing. When two config files set the same setting, the launch warning names
  only the top-level setting group, such as `provider` or `mcp`, and both files. It never prints a provider, server or
  agent id or another map key. For split spellings, it names each spelling with its file. The after-run message tells you
  to resolve the problem shown in the launch or provisioning warning before starting again with learn mode.

  For claude-code, with the same setting on, the session's `~/.claude/settings.json` is compared with what
  agents-sandbox provisioned, and the settings the session added or changed are saved into the per-slug `settings.json`,
  for example a `/model` or `/theme` choice. Rules the session added to `permissions.allow` widen
  what the agent does without asking, and a `permissions.defaultMode` other than `plan` can, so their selection lines
  start under **Leave out** until you switch them on; a rule added to `ask` or `deny` and the `plan` mode need no choice. A new provider — no API
  key, auth token or base URL in the start config or the current config snippets — is asked as one choice with its
  endpoint, key and model, and saves the key as a secret limited to its header. Nothing is saved if the session removed a rule from `ask` or `deny`, changed
  the API key, auth token or base URL when one was already configured (including a base URL whose path import leaves for
  you to choose), or set both an API key and an auth token.

  A changed setting is saved only while your agents-sandbox config snippets still hold it as they did when the session
  started. If you added, changed or removed it there since then, for example a `permissions.deny` rule or
  `permissions.defaultMode`, a warning names the setting and the other settings are still saved. Start a new learning
  session to change it. For Codex, a model or review model also stays out when its `model_provider` or configured provider
  entry no longer matches the launch baseline.

  For pi, with the same setting on, the session's `~/.pi/agent/settings.json` is compared with what agents-sandbox
  provisioned, and the reviewed settings the session changed are saved into the per-slug `settings.json`: pi's own
  preferences beside whatever restriction the session added, and a selector changed to a provider whose entry the
  session's `models.json` introduces is asked about first (the question names the provider, not a host, since the
  endpoint comes from its provider file). Switching pi's inactive tool on and switching its image blocking off are
  asked about in the same way, and so is a tools change that does not spell the baseline's tool list — bringing a
  tool back, switching pi's inactive tools on, replacing the narrowed set with a wider one, or reordering the
  `+name` and `-name` entries pi applies in order — while appending `-` entries to it, or to a list agents-sandbox
  recorded none of, saves itself. A change that removes a restriction, widens pi's project trust or its analytics, or
  changes the endpoint, key or header of a provider or MCP server the launch baseline holds refuses the whole save,
  and so does a `providers` or `mcpServers` table the session wrote into `settings.json` that differs from what
  agents-sandbox provisioned, since pi reads those tables from its other two files alone.
  The settings pi refuses on import — `packages`, foreign extensions, the proxy and shell settings, and what pi
  records about its own use — are named and left out beside a save, and the settings agents-sandbox has not reviewed
  are offered as their own asked lines. Every other change of `models.json` and `mcp.json`, such as a provider's
  display name or a server's flag, is named per file with the message *only settings in `settings.json` are saved*
  and left out, and does not block the reviewed settings.

  For opencode2 and Claude Code, a key the session added or changed in the agent's config is stored as a secret only with the selected setting
  that holds it: the selection line covers both, and a refused config or a line left out stores no key. A key of an opencode2 provider entry that the session left as it was provisioned is stored on its own. If an
  `.env` entry, a stored login or a secret you declared holds the same name with another value, host or header, neither
  the config nor its key is saved. A `.env` entry names no host, so one of the same name always blocks the save. Should writing the config fail after the key was stored, the warning names the secret;
  it stays on your host and a retry reuses it.

  For opencode2, Claude Code and Codex, a setting agents-sandbox has not reviewed, such as `enabledPlugins` or
  opencode2's `agents`, is offered as its own line in the save selection with its name and type, its value on request, and
  the note that the agent wrote it. It starts under **Leave out** and **Save all** never selects it. A setting with a
  literal credential inside it, a credential helper, or a setting that runs a program cannot be chosen. If your config
  already has one, it stays as you wrote it. If the session added or changed one, the other settings are still saved,
  except those that depend on it: a change to a provider with an unreviewed setting, a model of such a provider that the
  session added or changed, or a permission rule for an MCP server that is not saved. A selected unreviewed setting is
  saved with the config; a setting that cannot be offered is named in a warning so you can add it to your agents-sandbox
  config yourself.

  For a list whose element holds an unknown word, such as opencode2 `modalities` or a v1 per-resource map, a
  learning session does not offer the list as its own line: it holds or refuses that save, while import still
  offers the whole list. opencode2 `permissions`, `permission`, `enabled_providers` and `disabled_providers` are
  the exception: a change of any of them is one whole value behind its single consent question.

  A changed provider base URL is an exception: it refuses the whole save even when import would leave its path to your choice.

  If you have no agents-sandbox config for the agent yet, the changes go into a new file, unless it would replace
  config the sandbox gets without it, such as a file from a `home:` mapping. Then nothing is saved and the warning
  names the file to create yourself. With `provision-host-config: true` and a host config that is copied into the
  sandbox, nothing is saved either: import your host config with `agents-sandbox run --agent <agent> --setup`, then
  set `provision-host-config: false`.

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

While you answer a proposal that saves to the repository's per-slug config, another checkout or agent of the same
repository that wants to save there, or to set up a first run from your host config, waits and says so. Don't change
that config with `agents-sandbox config set` or by hand while a proposal is open: saving it writes what you were shown
and can overwrite your edit.

If agents-sandbox cannot attribute a secret to a destination, it leaves the secret in the sandbox home rather than
guessing where it is safe to send.

If your project config already defines a secret of the same name (in `.agents-sandbox/env.secret.yaml` or the legacy
`env.secret`), learn mode does not write it, even when a user scope declares that name, nor an agent config file that
references it: the per-slug config would hand the project's secret to every clone of the repository. The report names
the way out: move the secret into your
user config with `agents-sandbox config harden` (or by hand, for a legacy `env.secret` entry), then change the agent
config in a new learning session.

Learn mode, and seeding from your host setup, never overwrite a secret you already have. If your user config declares a
secret of the same name with a different value, placeholder, or hosts, or one limited to fewer header fields than
needed, the secret and the config that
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
so it drops the stored key. On its next start claude-code takes the key without asking: agents-sandbox pre-approves the
`${ANTHROPIC_API_KEY}` placeholder in `~/.claude.json` (`customApiKeyResponses`), because the placeholder is the only
value that variable takes in the VM and no real key can match it. The approval is written only while `~/.claude.json`
holds no `customApiKeyResponses` yet, so an answer you already stored there — a stored **No** included — stays as it
is, and a key you set another way still asks.

pi's `/login` stores a pasted API key in `~/.pi/agent/auth.json`, which names no endpoint. agents-sandbox doesn't guess
the provider's host. It learns the host from the session: when the session sent the key to exactly one host in one
header, learn mode proposes an env secret such as `OPENROUTER_API_KEY` scoped to that host and header. This proposal
is always asked, even under **Save all**, and it names the host, because accepting it lets the secret reach that host
from then on. After you accept it, start again once no other client is attached. Then, in the new VM, run
`/login openrouter` in pi, choose the API-key method, and enter `!printenv OPENROUTER_API_KEY` as the key, so pi reads
the secret instead of the stored key.

learn mode reports the key but doesn't move it when:

- The session sent it to more than one host or in more than one header: one of them may not be the provider.
- The session didn't use it, or the key changed during the session. `agents-sandbox config learn` also replays a
  session without the values the host learning needs. Start a learning run that uses the key instead.
- The key's name is already claimed differently, for example by a secret you declared for another host.

With `experimental.strict-config-transfer` on, learn mode stores a key without asking only for its provider's models.dev
host, for an endpoint in the config agents-sandbox provisioned when the session started (opencode2, Claude Code and
codex), and for opencode2 also for the reviewed Context7 and GitHub MCP servers. For any other host learn mode asks
whether to store the key for that host, naming the variable and host but never the value; the default is No. Yes
stores the key bound to that host. No, end of input, or a non-interactive run stores nothing, and the warning names the
variable and host and tells you to declare the secret for that host in
[`env.secret.yaml`]({% link configuration/secrets.md %}) yourself. **Save all** does not answer this question.

## Review a session later

A session stays recorded when you choose **Later**, when **Review and save** or **Save all** accepts nothing and leaves a
proposal newly declined or otherwise unresolved, when a change could not be written, or when the process that started it
is gone — you closed the terminal, or the launcher was killed. A finding skipped only because its unchanged decline was
saved earlier does not keep the session by itself. Review it with:

```console
agents-sandbox config learn
```

If several agents have sessions waiting in this checkout, agents-sandbox lists them. Choose one by passing its name:

```console
agents-sandbox config learn --agent codex
```

While the launcher that started the session still runs, for example in another terminal, `config learn` leaves the
session to it.

A `config learn` review ends the session, even if you accept nothing; a change that could not be written, or a
terminal that cannot ask, keeps it.

### Run the agent before you review

A normal run provisions the sandbox as every run does, so some of what the session changed can be gone before you
review it:

- In the agent's main config file, the settings the launcher writes (from your config snippets or a copied host config)
  go back to its values. Settings only the agent wrote stay.
- Other files the launcher provides are written again: the drop-in copy and the config mirror on every run, `home:`
  entries at the next VM start.
- With `provision-host-config` off (the default), a config or credential file the drop-in copy would take from your host
  is deleted.
- With strict config transfer on, if the config the launcher provisions changed since the session started, the run warns
  that the session's config changes will not be saved.

The review reads the sandbox home as it is then, so it also includes what later runs changed. A run removes network
observations older than 30 days; the review then covers the home only. `run --learn` before the review replaces the saved
session, and `run --setup` is refused until you have reviewed it.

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

Home replacement retires records for superseded volumes. If you keep a running VM that still mounts the review's home,
the record stays pending. If recovery is still pending when you exit, agents-sandbox skips the review prompt. Once a
normal run restores the session's home, you can open any saved review with `config learn`.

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
