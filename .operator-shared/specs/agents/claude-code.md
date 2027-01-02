---
description: 'Contract for the claude-code profile - the pinned native install in the tool tree and the two image env switches (`DISABLE_AUTOUPDATER=1`, `DISABLE_INSTALLATION_CHECKS=1`) that turn claude''s self-updater and its own installation checks off, with the observed value semantics and the no-wrapper/no-install-method consequence.'
read_if: 'Changing the claude-code profile''s `ImageSpec.AgentEnv`, its `InstallCommand`, or its `StateDefaults`; a claude `/status` or `claude doctor` install warning appearing (or failing to disappear) in a runner VM; deciding whether claude may install or update itself in the sandbox.'
---

# claude-code

Claude-code ships a native binary; the image bakes the version `CLAUDE_CODE_VERSION` names into
`/opt/agents-sandbox/bin/claude`, and the launcher pins that version and resolves upgrades itself. Its state-file
pre-answers are the launcher's [agent state defaults](../configuration/agent-state-defaults.md); the contract below
covers the environment the runner image bakes for it.

## The runner image turns claude's self-updater and installation checks off

`ImageSpec.AgentEnv` bakes two final-stage `ENV` lines into the claude-code runner image:

- `DISABLE_AUTOUPDATER=1` — claude's own auto-updater is off, so the only claude in the VM is the one the image baked.
- `DISABLE_INSTALLATION_CHECKS=1` — claude skips its own installation checks. In claude-code 2.1.358 those checks
  name the `claude` command at `~/.local/bin/claude` (reported as `missing or broken` while the path is absent, the
  launcher's pinned binary lives in the tool tree) and read the state file's install method (reported as not
  matching the running install while the key is unset), and each points the user at `claude install`, which would
  download an unpinned claude into the pinned VM.

Verified in a real VM on claude-code 2.1.358:

- With the switch unset (or `0`), `claude doctor` reports both warnings (`Running native installation but config
  install method is 'unknown'` and `claude command at /home/dev/.local/bin/claude missing or broken`, each with a
  `Run claude install to …` fix); `/status`'s System diagnostics section shows the same two warnings, captured
  through a stripped process environment in a VM whose image env had the switch.
- With `1` (also `true`, `TRUE`, `yes` observed) — from the image env or the process environment — `claude doctor`
  ends in `No installation issues found.`, the full doctor text otherwise identical to the unset run apart from
  timing rows, and the TUI `/status` Settings tab carries no install rows. The launcher-side rows that depend on the
  checks (`Config install method: …` in doctor's header) still print, and setup, `/status`'s other sections,
  `claude --version`, and the home volume's state saw no other change between the runs.

Because the checks are off, the launcher records no `installMethod` state key and lays no `~/.local/bin/claude`
wrapper; anything that path or key holds in a VM home stays as the agent or the user left it. `claude install` and
`claude update` stay discouraged inside the sandbox — both download or move a claude the image did not pin. The
observing scope is claude-code 2.1.358; whether the switch gates the same checks on other versions is unverified.
