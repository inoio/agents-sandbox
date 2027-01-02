---
description: 'Contract for the launcher-set keys in an agent''s own state file: the `StateDefaulter` capability and its fill-missing merge, claude-code''s onboarding and install state, workspace trust, the `ANTHROPIC_API_KEY` placeholder approval, and its launcher-owned `mcpServers` table with its recorded base.'
read_if: 'Changing `agent.StateDefaulter`/`StateDefault`/`agent.IfAbsent`/`agent.LauncherTable`, `reprovision.stateDefaultsFor`/`loadLauncherTable`/`mergeStateDefault`/`setKeys`/`setOwnedEntries`/`applyStateDefaults`/`recordOwnedBase`, claude-code''s `hasCompletedOnboarding`/`installMethod` pre-answers, workspace-trust or `customApiKeyResponses` pre-approval or `claude/mcp.json`; or diagnosing an agent''s question the launcher pre-answered (or one that came back), a lost or re-added MCP server, or a mirrored `claude/mcp.json`.'
---

# Agent state defaults

Provisioning merges launcher-declared keys into each agent's own state file: `agent.StateDefaulter` declares them per
agent, `reprovision.stateDefaultsFor` resolves them to their VM paths, and
`reprovision.Provision`/`Materialize` merge each default into its state file.

- **A default fills a missing key only.** A value the agent or the user set is kept with the rest of the file — an
  explicit `false` like a refused trust; tables change key by key, an array is never rewritten. A state file that
  cannot be read, or that cannot be decoded as a JSON object, is left alone; the login and history in it are never
  replaced on a guess.
- **A whole value applies only while its key is missing** (`agent.IfAbsent`, a value in an `agent.StateDefault.Keys`
  table): it is set in one piece, never descended into, so a value the agent already stored at that key stays
  byte-for-byte, whatever it holds.
- **A launcher-owned table merges whole entries and removes dropped ones** (`agent.LauncherTable`): the table at `Key`
  of the named launcher config-dir file is read from every scope in order, later scopes winning whole entries by name,
  and merged into `Key` of the state file. The launcher owns each named entry as a whole: a changed entry replaces the
  live value, every other key and every foreign entry stays, and the entries written are recorded as the base beside the
  state file (`mainConfigBasePath`), so an entry recorded in the base that the launcher no longer sets is removed. The
  file is not mirrored into the agent's VM config dir. A launcher file that exists but cannot be read, is empty or
  whitespace-only, holds input trailing its first JSON value, or whose `Key` value is present but not a JSON object, is
  skipped with a warning and holds the whole table's merge and its base off for that run: the base only tracks entries
  from a run whose every present launcher file was read and decoded, so a broken launcher file never removes an entry
  the launcher wrote before. A missing `Key` contributes no entries and is not a warning. Launcher file reads verify
  the project layer's approval like every other project input; a project file changed or missing since its approval
  holds the merge off like an unreadable one. A state file
  that cannot be read, holds input trailing its first JSON value, or is not a JSON object is left alone with a warning,
  base untouched; an empty state file is an empty object. A state file or its recorded base at or beneath a configured
  bind mount is left untouched, as the mounted main config is, so the base is never written through a mount. A write
  only happens when the merged document differs, by rename with mode 0600 and exact numbers preserved.
- **claude-code's `~/.claude.json` defaults.** `projects["/workspace"].hasTrustDialogAccepted: true` pre-answers the
  folder-trust question for the directory the user chose on the host, and the VM is the isolation boundary (#780). Its
  launcher-owned table is `mcpServers` from `claude/mcp.json` in the launcher config scopes.
  `hasCompletedOnboarding: true` marks claude-code's own setup done (claude-code records the same key when its setup
  completes; verified in a real VM on 2.1.358), so a fresh sandbox home does not re-run its text-style and security
  setup — the state-file key answers it where the launcher's state need not, because the file is a login store
  (never copied from the host) and only synthesized keys reach it.
  `installMethod: "native"` records what the image baked (claude-code's native build), so its own install
  diagnostics match its `/status` install row and stop directing the user to `claude install`, which would download
  an unpinned claude into the VM.
  `customApiKeyResponses.approved` gains the `${ANTHROPIC_API_KEY}` placeholder, declared as a whole value
  (`agent.IfAbsent`, #1773): claude-code asks once whether to use an API key from its environment and remembers the
  answer by the key's last 20 characters — the placeholder is 20 characters and the only value `ANTHROPIC_API_KEY`
  takes in the VM — so the recorded form for the injected value is the placeholder itself, and no real key can match
  it, so the approval needs no condition. While the file holds any `customApiKeyResponses` — a stored rejection, an
  approval of another key, an empty table — nothing is added: the answer, a stored "No" included, stays byte-for-byte,
  and only a state file without the object gains the pre-approval.
  Claude-code's own one-time offer to make auto mode the default permission mode still asks on a fresh home volume
  (2.1.285 shows it also when the user settings default to another mode, so an imported `acceptEdits` does not):
  neither of the state keys the launcher could declare suppresses it (`hasSeenAutoDefaultNotice`,
  `hasResetAutoModeOptInForDefaultOffer` offered anyway, verified in a real VM), so the launcher does not try; the
  offer appears once per home volume and claude-code records its own answer.
