---
description: 'Common save model for opencode2, claude-code and codex and its PR cut (#1459): row rules, one secret source, one write path, one selection.'
read_if: 'Implementing #1459 or #1518; changing `transfer.WriteBack`, `CompareMode`, `strictManagedConfigFindings` or the exit prompt''s config save; letting codex save; adding a harness policy.'
---

# Save a session's config the same way for every harness (#1459)

This is the save strand of the [readiness plan](2026-12-25-strict-default-readiness.md), which orders it against the import
strand and names what the default needs. The import's selection, whose dialog this reuses, is described in
[per-setting selection](2026-12-26-per-setting-selection.md).

## Decisions

- Programs (hooks, `notify`, status line, MCP commands) are not saved from a session; the user adds them by hand.
- All three harnesses save a new provider with its key. A changed endpoint or key of an existing provider is edited by hand.
- Unknown settings are offered one by one, never preselected.
- A changed or removed security setting blocks the whole save. Only reviewed independent settings are skipped alone. Such
  a session saves nothing until the user undoes the change.
- With `provision-host-config` on and no agents-sandbox file for the agent, nothing is saved. The message points to the
  import (`run --setup`) and to switching `provision-host-config` off afterwards, in this order.
- MCP servers and plugins are saved for opencode2 only, until a second harness has a reviewed list.

## What is shared today

| Concern | State |
|---|---|
| Rows, effects, parts | Shared: all three policies decide through a `rowTable` |
| Import | Shared: `WalkUnit`, `ReviewImport`, one summary dialog |
| Comparison and write | Shared (`WriteBack`, `strictManagedConfigFindings`), but JSON only, and codex has no `WriteBackPolicy` |
| What may be saved | On the row (`compare`, `consent`), but a row that says nothing is saved |
| Secrets | The strict walk binds them, yet a save writes the one the read-back's heuristic scan found |
| Consent on save | One yes/no question for the whole proposal |

Defects, checked with throwaway tests against `Analysis.Findings`:

- opencode2: a refused config still yields the finding that stores its key.
- opencode2: a new key for a catalogue provider without a `baseURL` is refused, because the scan finds no host.
- claude-code: an unchanged literal key without a snippet refuses every save, because `settings.json` is never scanned.
  The case #1518 describes did not occur: a key typed into `settings.json` yields no secret finding.
- A `deny` rule added to the host config since the launch is dropped when the session's list is saved: the patch replaces the
  whole list, and "Save all" does not ask.

## The model

**One rule per row**, beside `decide`, `effect` and `part`:

| Rule | A changed value |
|---|---|
| fixed (new default) | Refuses the whole save, as compared paths do today; so does its removal |
| left out | Is named and not saved; the rest is saved. Only for a setting reviewed as independent of every saved one |
| saved | Is saved; preselected in the selection |
| asked | Is saved only when the user chooses it, never by "Save all" |

- The rule is stated, not derived from the effect: import rightly calls codex's `danger-full-access` harmless.
- How a value is compared stays a separate fact: a list that may only grow, a value that may not disappear, an ordered block.
- Unreviewed settings and values stay left out and named, as since #1450, until PR 9 offers them as asked lines.
- Whole-save refusal stays for changed or removed security settings, user-declared paths, ordered blocks, and an existing
  provider's endpoint or key. `CheckSaved` proves that a result is authorized, not that it still restricts.

**The unit of a choice is a part**, as on import, except that opencode2's `mcp` is one part on save.

**The proposal is the managed config plus the chosen changes.** A change is written only while the launch config still holds
what the baseline recorded at that place.

**One secret source.** The strict walk alone supplies a config file's secrets, on save as on import. The secret is written
with its setting, before it. No setting chosen or authorized, no secret stored. Only a failed config write can leave the
accepted secret behind, in the host's secret file; it is reported and a retry reuses it.

**One format rule.** The managed file's name decides the format. `configdecode` already parses and encodes both.

**One selection.** Import and save share the setting lines, their redaction and the numbered switching. Each keeps its own
short dialog loop, since import alone has undecided settings, programs and hooks.

**The agent wrote what the dialog shows.** Text is escaped, and what cannot be shown whole cannot be chosen. Recognised
secrets stay hidden, also on request. Above a limit in lines and bytes nothing is offered. Logs and refusals carry no
values. The bytes shown are the ones saved.

### What stays per harness

| Special case | Why it stays |
|---|---|
| Row tables and their decisions | They are the reviewed facts |
| Which provider a setting uses | opencode2 names it in the model, codex in `model_provider`, claude-code has one |
| codex's token becoming `env_key`, its own state | codex expands no placeholder and writes records into its config |
| opencode2's spelling pairs, several files, catalogue | Only opencode2 has them |
| MCP servers and plugins: opencode2 only | They need a reviewed list and a check of the next launch, which no other harness has. This is the one exception to "no programs"; its first-addition, exact-match, conflict and launch checks stay |

Not worth unifying: the import and save engines (only a save has a baseline and an agent-written source), and policies as
pure data. A shared base type for the policies' repeated methods waits for the fourth harness (#1461).

### Result

| | opencode2 | claude-code | codex |
|---|---|---|---|
| Models, display, other harmless settings | saved | saved | saved |
| Permission, sandbox, approval, search | refuses | added `ask`/`deny` saved; new `allow` rules and reviewed modes asked | reviewed values asked |
| New provider or endpoint with its key | asked | asked | asked |
| Changed endpoint or key, removed restriction | refuses | refuses | refuses |
| Unknown settings | asked | asked | asked |
| Programs | by hand, except the next row | by hand | by hand |
| Reviewed MCP servers and plugins | asked | by hand | by hand |

## Rules for every PR

- Automatic transfer carries a secret only as an msb secret. Credential helpers are never offered or saved.
- No terminal, preview and `--yes` write nothing. The strict switch off behaves as today.
- Behaviour PRs: tests first, a journey where a VM flow changes, `docs/learn-your-setup.md`, the owning spec, a changelog
  fragment, safety review. Refactors: no changed refusal, prompt or test expectation.

## PRs

1. **Keep rules added since the launch (S, bug fix, risk low, #1520, in progress).** A changed list is saved only if the currently merged list
   still equals the baseline's, else it is named and the user starts a new session. Checked again at commit by the existing
   digests. Files: `analyser/managed_config_strict.go`. Tests: rule added in the per-slug file and in another snippet.
2. **One way to write (M, removes code, risk medium).** Drop `wholeEffectWrite` and its special cases. Without a snippet, the
   save creates the per-slug file from the changes only if nothing is displaced: the baseline names no managed file or copied
   sibling, and `reprovision.UnchangedHostConfig` lists none now, asked again before the write. Otherwise, also when the
   member record is missing, it saves nothing and names the file to create, or for a host config copied by
   `provision-host-config` the import and the switch-off, as decided above.
   Files: `analyser/{managed_config_strict,unreviewed_settings}.go`, `transfer/writeback.go`, `learnapply/apply.go`.
   Tests: empty start; raw main file; raw opencode2 sibling, also one appearing after the launch; the next start keeps all.
3. **One secret source (M, risk high, settles #1518).** The managed-config finding writes the secrets of the settings that
   survive in it (`strictWrite.credentials`), each with the value read at that setting, never looked up by name. The scan's
   write for a config file goes; its claim still counts for conflicts. A dotenv or login key of the same name is reused only
   if value, hosts, headers and reference form agree; otherwise neither secret nor config is written. The applier accepts a
   dependency declared on disk or planned by the same finding, compared exactly. If the config write fails, the secret stays
   and is reported; a retry reuses it.
   Files: `analyser/{observation,managed_config_strict}.go`, `learn/analyse.go`, `learnapply/apply.go`. Tests: the defects
   above, decline, "Save all", same name with equal and different values, failed write and retry. Needs 2.
4. **Fixed by default (S, refactor, risk low).** A deciding row without a rule is fixed; what is saved today says so. The
   comparison modes stay. Files: `transfer/{policy_rows,transfer}.go`, the policies. Tests: a table test pins every row;
   fingerprints stay byte-identical; a sidecar from before still replays.
5. **Managed file format (S, refactor, risk low).** Only reading and writing the managed file and the merged preview follow
   its format. Files: `analyser/managed_config_strict.go`. Tests: the JSON ones unchanged; TOML through the real merge with a
   second layer; a value TOML cannot hold leaves the file untouched. Comments and TOML table order may change; array order
   and the order of JSON permission rules may not.
6. **codex saves plain settings (M, risk high).** Saved: `model`, `review_model`, `model_reasoning_effort`,
   `plan_mode_reasoning_effort`, `model_reasoning_summary`, `model_verbosity`, `hide_agent_reasoning`,
   `show_raw_agent_reasoning`, `file_opener`, reviewed `tui.*`. Left out: sizes and reviewed `features` except `shell_tool`;
   also opencode2's `share` and `lsp`, which it ignores. All else is fixed, `model_provider` and providers included, so a
   model is saved only with an unchanged provider, which the launch config must still hold. State and `[hooks]` leave the
   baseline as they leave the walk; the managed file keeps its own. Then delete `seedOnlyPolicy`, `reportUnsaved`,
   `namedByHand`; a refused token keeps the `env_key` hint. Files: `transfer/{codex_policy,policy_rows,unit_effect}.go`,
   `learn/managed_baseline.go`, `analyser/`. Tests: every row; state on either side only; provider changed in session or on
   the host; a journey that saves and finds the value in a fresh home. Before coding: record what the reviewed release writes
   itself. Needs 3, 4, 5.
7. **Save chosen parts (M, no new prompt, risk medium).** The save takes a set of chosen parts, patches only those and
   validates the final result, in the live exit and in `config learn`. Today's question passes all of them and now lists the
   changed settings with import's redaction. Consents and integration checks stay. Files: `transfer/{writeback,setting_part,
   import_line}.go`, `analyser/managed_config_strict.go`. Tests: each subset; `mcp` as one part; no secret shown. Needs 4.
8. **Selection on save (M, risk high).** The numbered lines replace the question. "Accept" saves only the preselected ones, also
   when "Save all" opened the selection, which it does only for an asked line. End of input or an error saves nothing. A
   decline is keyed on the full proposal with each secret's name, hosts and headers. Files: in
   `cmd/agents-sandbox/` `{import_summary,commands_cli,commands_config}.go`, `learn/{analyse,prompt}.go`, `learnapply/apply.go`. Tests: dialog,
   `cli_*_test.go` for replay and no-write gates, one journey per harness. Needs 6, 7.
9. **Unknown settings as chosen lines (S, risk high).** Each unreviewed setting is its own line with name and type, its value
   on request, off by default, never taken by "Save all". The question says that the agent wrote it. A literal credential is never saved: such a setting cannot be chosen, nor can a
   credential helper or a known program. Files: `transfer/writeback.go`, the dialog's files. Tests: each harness, secrets
   inside unknown tables, "Save all". Needs 8 and #1494.
10. **codex security settings (S, risk high).** Asked: `sandbox_mode` with its three values, `approval_policy = "on-request"`,
   the reviewed `web_search` values, as one part, since they change each other's meaning. `never` and `granular` stay
   unreviewed, `untrusted` refuses. A removal still refuses. Tests: every value; the part whole or not at all. Needs 8.
11. **New providers for codex and claude-code (M, risk high).** Asked as one part: endpoint, key and the model that uses it.
    New means absent from the baseline and from the current launch config. For claude-code, any of key, token or base URL
    there makes it existing, and a second credential refuses. codex carries the path of the token and of its `env_key`
    through patch and checks. Moving a model to another existing provider is asked for opencode2 too. Tests: secret and
    setting are planned and written as one finding, header limit, decline, existing provider refuses; journey. Needs 8.

1, 2, 4 and 5 can start now.

## Not verified

- What the harnesses write into their config by themselves, above all whether codex stores approval or sandbox changes, which
  would then block its saves until PR 10.
- That the TOML codec round-trips everything codex writes; dates and non-finite numbers already refuse.
- No VM was run; PR sizes are estimates from reading.
