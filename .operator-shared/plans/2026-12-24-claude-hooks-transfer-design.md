# Transferring claude-code hooks into the sandbox (#1374)

Status: proposed, not agreed. Nothing is implemented.

## Problem

The strict seed offers to leave `hooks` out or to copy it verbatim after a declaration. A verbatim copy often fails in
the VM: the script is not there, a tool is missing, or the command drives the host desktop. The user cannot tell which
of these applies from the dialog, which names a location and a refusal reason.

## What the VM offers

- The managed base has `jq`, `yq`, `python3`, `git`, `curl`, `rg`. It has no `notify-send` and no `osascript`.
- claude-code ships a native binary and does not require Node, so `npx` hooks need Node added to the image.
- The guest home is `/home/dev`, so `~/...` and `$HOME/...` paths resolve once the file is there. Absolute host paths
  do not.
- Hooks in the project's `.claude/settings.json` are on the `/workspace` bind and already reach the VM; this design
  covers the user-level file only.

## Survey

Commands from claude-code's hooks guide (read 2026-12-24); none has been run in a VM.

| Setup | Event | Needs | Expected in the VM |
|---|---|---|---|
| Formatter (`jq` + `npx prettier`) | `PostToolUse` | Node, formatter | after an image change |
| Protected-file guard script | `PreToolUse` | the script, `jq` | with the script |
| Static context (`echo`, `git log`) | `SessionStart` | nothing | yes |
| Env reload (`direnv export`) | `SessionStart`, `CwdChanged` | `direnv`, `.envrc` | after an image change |
| Command or config log (`jq >> ~/...`) | `PostToolUse`, `ConfigChange` | `jq` | yes, the log stays in the VM |
| Desktop notification | `Notification`, `Stop` | `osascript`, `notify-send` | no |
| `prompt` handler | any | nothing local | yes (model call) |
| `http`, `mcp_tool` handlers | any | a reachable host or configured server | not in the first step |

## Proposal

Classify each hook handler and show the result in the import dialog, so the user decides per hook with a reason.

| Class | Meaning | Dialog | Default |
|---|---|---|---|
| ready | every program and file it names is available | offer to import | import |
| needs file | script under `~/.claude/hooks/` | offer to import with the script, naming the file | ask |
| needs tool | a known program is missing from the managed base | offer to import, name the tool and the Dockerfile lines | leave out |
| host only | `osascript`, `notify-send`, `open`, `pbcopy`, ..., or a path outside `~/.claude/hooks/` | explain, do not offer | leave out |
| unknown | the command cannot be analysed | say so, offer as today | leave out |

- **Analysis is static**, on the host: the first word of each pipeline segment, against a list of what the managed base
  provides and a short list of host-only programs. It runs no hook and no shell. A shell construct it cannot follow makes
  the hook `unknown`; the dialog never claims a hook will work, only what it found. A custom base makes every tool
  answer "not checked".
- **Scripts** travel only from `~/.claude/hooks/`, as part of the claude-code `ConfigUnit`. No path rewriting.
  Consent is per hook and names the command and the file; the launcher does not judge script content.
- **Image**: the launcher prints the lines to add to the project's `.agents-sandbox/Dockerfile` and never edits it. The
  file is per checkout and often committed, and a `RUN` line is a supply-chain decision of the user. A small table maps
  known tools to install lines (`node`, `prettier`, `direnv`); other names are reported without a snippet.
- **A guard that cannot run protects nothing.** Per the hooks reference only exit code 2 blocks, so a `PreToolUse` hook
  with a missing script or tool fails open. A guard that is left out or lacks a tool is named as such in the dialog and
  in the import summary. To be confirmed by the journey.
- **Granularity** is one handler: the seed rebuilds the `hooks` table from the accepted handlers. This narrows the
  "whole entries only" clause of `specs/onboarding/learn-mode/entry-omission.md`; dropping a guard loses a restriction,
  hence the explicit naming above.

## Steps

1. Classification and dialog text, with no new files copied: inline `ready` hooks import, the rest is explained.
2. Scripts under `~/.claude/hooks/`, with write-back comparing hooks and scripts exactly.
3. Tool hints and Dockerfile lines.
4. Journeys for the formatter, the guard, and the session-start hook (#1369's journeys are the base).

## Out of scope

- Notifications for claude-code: a VM-to-host channel is its own issue (`notify` supports opencode2 only).
- `statusLine`: the same classification would fit, as a follow-up.
- Hooks from plugins.

## Open points

- Hooks in the frontmatter of copied skills and subagents: whether the instruction seed already carries them
  unreviewed needs checking.
- Whether step 1 alone is worth shipping.
