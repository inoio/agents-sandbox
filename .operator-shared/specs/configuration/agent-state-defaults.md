---
description: 'Contract for the launcher-set keys in an agent''s own state file: the `StateDefaulter` capability and its fill-missing merge, claude-code''s workspace trust, and the `ANTHROPIC_API_KEY` placeholder approval claude-code''s key question gets.'
read_if: 'Changing `agent.StateDefaulter`/`StateDefault`/`agent.IfAbsent`, `reprovision.stateDefaultsFor`/`mergeStateDefaults`/`setKeys`/`materializeStateDefaults`, claude-code''s workspace-trust or `customApiKeyResponses` pre-approval; or diagnosing an agent''s question the launcher pre-answered (or one that came back).'
---

# Agent state defaults

Provisioning merges launcher-declared keys into each agent's own state file: `agent.StateDefaulter` declares them per
agent, `reprovision.stateDefaultsFor` resolves them to their VM paths, and
`reprovision.Provision`/`Materialize` merge each default into its state file.

- **A default fills a missing key only.** A value the agent or the user set is kept with the rest of the file — an
  explicit `false` like a refused trust; tables change key by key, an array is never rewritten. A state file that
  cannot be read, or that is not a JSON object, is left alone; the login and history in it are never replaced on a
  guess.
- **A whole value applies only while its key is missing** (`agent.IfAbsent`, a value in an `agent.StateDefault.Keys`
  table): it is set in one piece, never descended into, so a value the agent already stored at that key stays
  byte-for-byte, whatever it holds.
- **claude-code's `~/.claude.json` defaults.** `projects["/workspace"].hasTrustDialogAccepted: true` pre-answers the
  folder-trust question for the directory the user chose on the host, and the VM is the isolation boundary (#780). And
  `customApiKeyResponses.approved` gains the `${ANTHROPIC_API_KEY}` placeholder, declared as a whole value
  (`agent.IfAbsent`, #1773): claude-code asks once whether to use an API key from its environment and remembers the
  answer by the key's last 20 characters — the placeholder is 20 characters and the only value `ANTHROPIC_API_KEY`
  takes in the VM — so the recorded form for the injected value is the placeholder itself, and no real key can match
  it, so the approval needs no condition. While the file holds any `customApiKeyResponses` — a stored rejection, an
  approval of another key, an empty table — nothing is added: the answer, a stored "No" included, stays byte-for-byte,
  and only a state file without the object gains the pre-approval.
