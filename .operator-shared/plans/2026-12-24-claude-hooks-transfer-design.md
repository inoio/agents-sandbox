# Transferring claude-code hooks into the sandbox (#1374)

The first step (import what can run, explain the rest) is in `specs/onboarding/learn-mode/config-transfer.md`,
"Runnable hooks". Priority set by the maintainer: simple to use and robust; what is risky or uncertain is left to the
user, through docs or the agent in the sandbox.

## Survey

`hooks` of one `.claude/settings.json` per public GitHub repository found by code search (451 repositories, 2647
handlers, 2026-12-24). It is mostly project-level configuration, so it is a proxy for what users put in their home.

- Events by repository: `PreToolUse` 270, `PostToolUse` 249, `Stop` 227, `SessionStart` 203, `UserPromptSubmit` 170,
  `Notification` 121.
- Programs by repository: `node` 66, `python3` 65, `echo` 63, `bash` 62, `jq` 38, `grep` 33, `git` 33, `uv` 16.
- Desktop programs by repository: `afplay` 8, `powershell` 8, `notify-send` 7, `osascript` 6, `say` 4.
- Handler types: 2638 `command`, 5 `prompt`, 3 `agent`.

## Open steps

1. **Offer to edit the project Dockerfile** when hooks are left out for a missing tool (Node first): show the diff, ask,
   never edit without consent. To settle: the check must then read the image that will be built, not the default base.
2. **`notify-send` in the VM** forwards to the host notification over the spool transport of the link opener, so
   notification hooks written for Linux work unchanged. No `osascript` emulation: it takes arbitrary AppleScript; the
   docs tell macOS users to use `notify-send` in the sandbox hook.
3. **Scripts under `~/.claude/hooks/`** as part of the claude-code `ConfigUnit`, compared exactly on write-back.
4. **Journey** for the imported hooks, which also confirms that a `PreToolUse` check whose program is missing does not
   block (per the hooks reference only exit code 2 does).

## Unchecked

- Whether the instruction seed carries hooks in the frontmatter of skills and subagents unreviewed.
