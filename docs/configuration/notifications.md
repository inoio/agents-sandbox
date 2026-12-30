---
title: Notifications
description: "Get desktop or audio notifications when a sandboxed agent session needs input, finishes or fails."
layout: default
parent: Configuration
nav_order: 70
---

# Notifications

agents-sandbox can alert you when the agent session status changes (input needed, done, error) via desktop and/or
audio notifications. `opencode2`, `claude-code`, `codex`, `grok-build`, `kimi-code`, `mistral-vibe` and `qwen-code` raise these
alerts. Every agent can also notify you through [`notify-send` in the sandbox](#notify-send-in-the-sandbox).

The `notify:` block controls the channels and the triggers:

| Field                         | Type    | Description                                                                                              |
|-------------------------------|---------|----------------------------------------------------------------------------------------------------------|
| `desktop`                     | boolean | Show a desktop notification (`notify-send` on Linux, `osascript` on macOS). Default `false`.             |
| `audio`                       | string  | Audio channel: `system` (bundled sound via `afplay`/`paplay`/`pw-play`/`aplay`), `bell` (terminal BEL), or `off`. Default `off`. |
| `on-input`                    | boolean | Notify when the agent is waiting on user input. Default `true`.                                          |
| `on-done`                     | boolean | Notify when a top-level session is fully at rest. Default `true`.                                        |
| `on-error`                    | boolean | Notify on a session error. Default `true`.                                                               |
| `on-done-subagents-running`   | boolean | Let a done alert fire while a subagent (child) session is still live. Default `false`.                   |
| `on-done-commands-running`    | boolean | Let a done alert fire while a background command is still running. Default `false`.                      |

Notifications are inactive unless at least one channel is enabled (`desktop` true or `audio` not `off`). When inactive,
the trigger toggles have no effect.

The trigger defaults hold whether or not you set any `notify:` key: `on-input`, `on-done`, and `on-error` default to
**true**, so `--notify desktop` alone delivers every trigger. Only the two `on-done-*-running` reason toggles default to
`false`.

A done alert fires when its pending reasons are enabled. `on-done` gates the empty set (the session is fully at rest),
and each reason toggle gates its own reason. Under the defaults a done that still has live work stays silent — only the
genuinely-quiet done alerts. In `opencode2` it arrives as the session's later, real execution-succeeded event once the
tree is quiet; in `claude-code` it arrives when claude stops again with nothing left running. The same applies to `grok-build` while a subagent or
background command runs, and to `qwen-code` while a subagent runs: their done alerts stay silent unless you enable the
matching toggle.

A subagent (child) session carries a `parentID`. `opencode2` tracks the whole session tree: a child never notifies for
its own done or error, but its input request surfaces as the top-level session's input, since the tree is blocked on
you.

Alerts use a fixed `agents-sandbox:` title and the body `in session '<title>'` when the session title is known:

| Trigger | Title | Body |
|---------|-------|------|
| Input needed | `agents-sandbox: input requested` | `in session '<title>'` |
| Done | `agents-sandbox: agent done` | `in session '<title>'` |
| Error | `agents-sandbox: session error` | `in session '<title>'` |

A done with pending work appends its reasons, e.g. `agents-sandbox: agent done (2 subagents, 1 command running)`.
When the title is unknown, the body falls back to `The agent is waiting for your input.`, `The agent finished.`, or
`The session reported an error.`.

### claude-code

The runner image carries [managed hooks](https://code.claude.com/docs/en/settings) that report a finished turn, a failed
turn, and a request for your input (a permission prompt, a question, an MCP elicitation). Your own settings stay as they
are, and besides a channel nothing needs to be configured. A VM that predates the hooks reports nothing until it is
recreated from a rebuilt image. According to the Claude Code documentation,
[server-managed settings](https://code.claude.com/docs/en/server-managed-settings) of an organization replace such
files; there you get no alerts. The same triggers apply; a done alert that leaves a
background task running counts it as a subagent or a command. The alerts name no session.

Each alert is shown once, by one of the attached clients that has a channel on, with that client's channels and
triggers.

The hooks cannot see everything, so expect these:

- A `Stop` hook of yours that makes claude continue gives a done alert each time claude stops.
- A `claude -p` started inside the sandbox, by a script or by the agent, reports like your session does.
- A `PermissionRequest` hook of yours that answers for you does not stop the input alert.
- With a hook of yours that calls `notify-send` for one of these events, you are notified twice.

### codex

The runner image carries [hooks](https://learn.chatgpt.com/docs/hooks) in `/etc/codex/config.toml` that report a
finished turn and a request for your input (an approval or a question). Your own settings stay as they are, and besides
a channel nothing needs to be configured. A VM that predates the hooks reports nothing until it is recreated from a
rebuilt image. `codex` has hooks on by default from 0.124.0, which every version the sandbox can start (0.156.0 or
newer) includes.

There is no error alert: `codex` has no hook for a failed turn. A done alert does not count work that is still running,
and it names no session. Each alert is shown once, by one of the attached clients that has a channel on.

- With [auto-review](https://learn.chatgpt.com/docs/config-file/config-reference) (`approvals_reviewer = "auto_review"`),
  an approval raises the input alert although `codex` never asks you: the hook runs before the reviewer and is not told
  who reviews.
- `/review` raises no done alert: `codex` runs no `Stop` hook for it.
- A `codex exec` started inside the sandbox, by a script or by the agent, probably raises its own done alert.
- With a hook of yours that calls `notify-send` for one of these events, you are notified twice.

### grok-build

The runner image carries [hooks](https://docs.x.ai/build/features/hooks) in grok's system requirements file,
`/etc/grok/requirements.toml`, that report a finished turn, a failed turn, and a request for your input (an approval or
a question). They run beside your own hooks, and besides a channel nothing needs to be configured. A VM that predates
the hooks reports nothing until it is recreated from a rebuilt image. The file replaces one of that name from a custom
base or your Dockerfile.

A done alert counts the subagents and background commands that are still running, and it names no session. Each alert
is shown once, by one of the attached clients that has a channel on. An interrupted turn raises no alert.

- A `Stop` hook of yours that makes `grok-build` continue gives a done alert each time it stops.
- A `grok -p` started inside the sandbox, by a script or by the agent, reports like your session does.
- With a hook of yours that calls `notify-send` for one of these events, you are notified twice.

### kimi-code

The runner image carries hooks in kimi's managed configuration,
`/etc/kimi/code/config.d/50-agents-sandbox.toml`, that report a finished turn, a failed turn, and a request for your
input (an approval or a question). They run beside your own hooks, and besides a channel nothing needs to be configured.
A VM that predates the hooks reports nothing until it is recreated from a rebuilt image. You need `kimi-code` 2.9.0 or
newer: older versions do not read that directory.

An alert names no session, and a done alert does not count work that is still running. Each alert is shown once, by one
of the attached clients that has a channel on. An interrupted turn raises no alert.

- With `--auto` or in a `kimi -p` run, a question raises the input alert although `kimi-code` refuses it without asking
  you: the hook runs before that.
- A question that a subagent asks raises no alert. Its approvals do.
- A `Stop` hook of yours that makes `kimi-code` continue gives a done alert each time it stops.
- A `kimi -p` started inside the sandbox, by a script or by the agent, reports like your session does.
- With a hook of yours that calls `notify-send` for one of these events, you are notified twice.

### mistral-vibe

The runner image carries [managed hooks](https://docs.mistral.ai/vibe/code/cli/hooks) in
`/etc/mistral-vibe/hooks.d/` that report a finished turn, a failed turn, and a request for your input (an approval or a
question). Your own settings stay as they are, and besides a channel nothing needs to be configured. A VM that predates
the hooks reports nothing until it is recreated from a rebuilt image. You need `mistral-vibe` 3.2.4 or newer: older
versions do not read managed hooks.

A done alert does not count work that is still running, and it names no session. Each alert is shown once, by one of the
attached clients that has a channel on. With a hook of yours that calls `notify-send` for one of these events, you are
notified twice.

### qwen-code

The runner image carries [hooks](https://qwenlm.github.io/qwen-code-docs/en/users/features/hooks) in qwen's system
settings file, `/opt/agents-sandbox/qwen-code/system-settings.json`, that report a finished turn, a failed turn, and a
request for your input (an approval or a question). Your own settings and hooks stay as they are, and besides a channel
nothing needs to be configured. A VM that predates the hooks reports nothing until it is recreated from a rebuilt image.
You need `qwen-code` 0.24.1 or newer: older versions ignore hooks in the system settings.

A done alert counts the subagents that are still running, but not background commands, and it names no session. Each
alert is shown once, by one of the attached clients that has a channel on.

- `disableAllHooks` in your settings turns the alerts off too.
- A background subagent that would need an approval raises the input alert, although `qwen-code` denies the call without
  asking you: the hook runs before that.
- A `Stop` hook of yours that makes `qwen-code` continue gives a done alert each time it stops.
- A `qwen -p` started inside the sandbox, by a script or by the agent, reports like your session does.
- With a hook of yours that calls `notify-send` for one of these events, you are notified twice.

## notify-send in the sandbox

`notify-send "Summary" "Body"` inside the sandbox shows a notification on your host, so a hook or script written for
Linux works unchanged, also on a macOS host:

```json
{"hooks": {"Stop": [{"hooks": [{"type": "command", "command": "notify-send 'Claude Code' 'done'"}]}]}}
```

It uses the channels you turned on (`notify.desktop`, `notify.audio` or `--notify`); with none on, nothing is shown.
The trigger toggles do not apply. The title is prefixed with `agents-sandbox:`. Any process in the sandbox can send
one with any text, so treat it like the output of the sandbox, not as a statement of agents-sandbox. Options such as
`--urgency` or `--icon` are accepted and ignored, long texts are cut, and each attached `run` or `shell` drops more than
20 notifications a minute. `notify-send` in the sandbox succeeds whether or not anything is shown. A notification sent
while no `run` or `shell` is attached is lost, unless one attaches within 15 seconds.

When multiple clients (`run` instances) are attached to the same project VM,
notifications are delivered at most once per agent session: the first client
to observe a transition claims a shared per-project token, and other clients
skip it. A later transition for the same session notifies again.

Note: deduplication is best-effort. If a client's event stream drops and reconnects across a session's busy→done transition, it may retain a stale claim and that one transition may not notify; it self-corrects on the next transition for that session.

<!-- doc-example: config -->
```yaml
notify:
  desktop: true                      # notify-send (Linux) / osascript (macOS)
  audio: system                      # system | bell | off
  on-input: true                     # agent waiting on input
  on-done: true                      # a top-level session is fully at rest
  on-error: true                     # session error
  on-done-subagents-running: false   # alert a done while a subagent is live
  on-done-commands-running: false    # alert a done while a background command runs
```

The whole thing can be overridden with the `--notify` flag (`on`, `off`, `desktop`, or `audio`; both `--notify <mode>` and `--notify=<mode>` work, and bare `--notify` = `on`)
or the `AGENTS_SANDBOX_NOTIFY` environment variable. The override sets the **channels only**; it leaves the
`on-input`/`on-done`/`on-error` and `on-done-*-running` trigger toggles from the config file unchanged.
Precedence: **flag > env > config**.
