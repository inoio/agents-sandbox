---
description: 'Common save model for opencode2, claude-code and codex and its PR cut (#1459): row declarations, one secret rule, one write path, one dialog, open decisions.'
read_if: 'Implementing #1459 or #1518; changing `transfer.WriteBack`, `CompareMode`, `strictManagedConfigFindings` or the exit prompt''s config save; letting codex save; adding a harness policy.'
---

# Save a session's config the same way for every harness (#1459)

Design background: [per-setting selection](2026-12-26-per-setting-selection.md). This plan replaces its steps 6 to 9 and
deviates where the decisions at the end say so. #1227 is not part of it.

## What is shared today

| Concern | State |
|---|---|
| Rows, effects, parts | Shared: all three policies decide through a `rowTable`. opencode2 adds a catalogue, spelling pairs and several files |
| Import | Shared: `WalkUnit`, `ReviewImport`, one summary dialog |
| Comparison and write | Shared code (`WriteBack`, `strictManagedConfigFindings`), but JSON only, and codex has no `WriteBackPolicy` |
| What may be saved | Spread over six `CompareMode`s, six `ConsentKind`s with their own rules (`needsConsent`) and `importOnlySettings`. A row that says nothing is saved |
| Secrets | Import: the strict walk binds them. Save: the walk binds them too, but the secret written comes from the read-back's heuristic scan |
| Consent on save | One yes/no question for the whole proposal |

The second secret source causes three defects, checked with a throwaway test against `Analysis.Findings`:

- opencode2: a refused config still yields the finding that stores its key.
- opencode2: a new key for a catalogue provider without a `baseURL` is refused, because the scan finds no host.
- claude-code: an unchanged literal key without a snippet refuses every save, because `settings.json` is never scanned.
  The case #1518 describes did not occur: a key typed into `settings.json` yields no secret finding.

## The model

**One declaration per row**, beside `decide`, `effect` and `part`:

| Declaration | Meaning |
|---|---|
| none (default) | Not saved. A changed one is named, with the file to edit by hand |
| `saved` | Saved; preselected in the dialog |
| `asked` | Saved only when the user chooses it, never by "Save all" |

- Like an effect, it can depend on the value and on whether the part is new: an `allow` list that gains a rule is asked,
  a provider the baseline lacks is asked, its later endpoint change is not saved.
- It is stated, not derived from the effect: import rightly calls codex's `danger-full-access` harmless, a save must not.
- A table on the way to a declared setting needs none. Paths without a decision (unknown settings) are never saved.
- Two facts stay beside it: a part is `ordered` (opencode2's permission blocks), a list is recorded by element.

**The unit of a choice is the part** that import uses. A new part takes its own row's declaration, a changed one the
strictest of its changed leaves. A part that is not saved takes its dependents along, such as a model of that provider.

**The proposal is the managed config plus the chosen changes.** Nothing else is ever written, so an unsaved change or a
removal needs no refusal: the managed file keeps what it has. Still refusing the whole save: a file that does not parse, a
value or credential the walk refuses, overlapping or split files, residue, no baseline, a result failing `CheckSaved`.

**One secret rule.** The strict walk is the only source of a config file's secrets, on save as on import. The secret is
written in the same finding as its setting, before it. No setting saved, no secret stored.

**One format rule.** The managed file's name decides the format; `configdecode` already parses and encodes both. No
new codec.

**One dialog.** Import and save list `ImportSetting` lines and share the summary dialog, with other wording.

### What stays per harness

| Special case | Why it stays |
|---|---|
| Row tables and their decisions | They are the reviewed facts |
| Which provider a setting uses | opencode2 names it in the model, codex in `model_provider`, claude-code has one |
| codex's `experimental_bearer_token` becoming `env_key`, its own state | codex expands no placeholder and writes records into its config |
| opencode2's spelling pairs, several files, catalogue | Only opencode2 has them |
| MCP servers and plugins: opencode2 only | They need a reviewed list of servers and packages and a check of the next launch. Other harnesses have neither, so their rows stay undeclared. A later review adds rows, not code |

### What is not worth unifying

- Import removes parts from a host file, save adds changes to the managed config. They share parts, walk and dialog, not
  one engine: only the save has a baseline and an agent-written source.
- Policies as pure data: opencode2's catalogue and the optional roles would become a struct of function fields with the
  same content. A small shared base is enough (PR 10).
- Harnesses without a policy keep the heuristic path (#1227's decision).

### Result

| | opencode2 | claude-code | codex |
|---|---|---|---|
| Models, display, other harmless settings | saved | saved | saved |
| Permission, sandbox, approval and search settings | not saved (ordered blocks) | added `ask`/`deny` saved; new `allow` rules and reviewed modes asked | reviewed values asked |
| New provider or endpoint with its key | asked | asked | asked |
| Changed endpoint or key; unknown settings; programs; removals | by hand | by hand | by hand |
| Reviewed MCP servers and plugins | asked | by hand | by hand |

## Rules for every PR

- Automatic transfer carries a secret only as an msb secret. Credential helpers are never offered or saved.
- No terminal, preview and `--yes` write nothing. The strict switch off behaves as today.
- Behaviour PRs: tests first, a journey where a VM flow changes, `docs/learn-your-setup.md`, the owning spec, a changelog
  fragment, safety review. Refactors: no changed test expectation.

## PRs

1. **One way to write (M, removes code, risk medium).** Drop `wholeEffectWrite` with `refusesWholeEffect`,
   `refusesMissingMembers`, `HasConfiguredIntegrations` and the removal-only write. If the launcher provisioned no managed
   file, the save creates the per-slug file from the changes. If it provisioned one without a snippet (raw host copy), it
   saves nothing and names the file to create, since the new file would displace the copy.
   Files: `analyser/{managed_config_strict,unreviewed_settings}.go`, `transfer/writeback.go`. Tests: both cases; another
   member present; a baseline without a member list counts as provisioned.
2. **One secret source (M, risk high, settles #1518).** With a write-back policy, the read-back's claims from the config
   unit yield no finding; the managed-config finding carries the secret writes of `WriteBackResult.Credentials`. The
   applier skips `planSecretDependency` for a name the same finding writes, since `planLearnedSecret` judged it. A dotenv
   or login key with the same name keeps its own finding, and the second write is a reuse. A disagreeing claim stores
   neither secret nor config. The scope is the policy's binding, no longer observed traffic.
   Files: `analyser/{observation,managed_config_strict}.go`, `learn/analyse.go`, `learnapply/apply.go`. Tests: the
   opencode2 defects above; decline; "Save all"; config write failing after the secret, then a retry. Needs 1.
3. **Declarations on the rows (M, refactor, risk medium).** Replace `CompareMode` and `importOnlySettings` by the
   declaration, `ordered` and the element record; state it on every opencode2 and claude-code row that is saved today.
   `targetedProvider` becomes a policy method instead of reading a consent. Refusals and questions stay as they are.
   Files: `transfer/{policy_rows,transfer,writeback,unit_effect,effect_fingerprint,unreviewed}.go`, the policies.
   Tests: fingerprints of the fixtures stay byte-identical (recorded sessions stay valid); a table test pins every row.
4. **Leave out instead of refuse (M, risk high).** A changed part that is not saved, and a changed path under a user
   pattern, is named and left out with its dependents. Removals are mentioned in one line. A list that lost an `ask`/`deny`
   rule is left out whole, its additions included, and the message says so. A withheld value must not return through a
   parent object. Files: `transfer/{writeback,unreviewed}.go`, `analyser/unreviewed_settings.go`. Tests: each case beside
   an ordinary change; a removal inside a part; dependents; extend `strict_writeback.go`. Needs 1, 3.
5. **Managed file format (S, refactor, risk low).** `mergedSnippets`, `perSlugConfig`, `provisionedWith` and the patch use
   the managed file's format. Files: `analyser/managed_config_strict.go`. Tests: the existing JSON ones, and TOML through
   patch and provisioning. Values survive, comments and order do not.
6. **codex saves (M, risk high).** codex becomes a `WriteBackPolicy`; its state and `[hooks]` leave the baseline as they
   leave the walk. Saved: `model` and `review_model` while the provider stays, `model_reasoning_effort`,
   `plan_mode_reasoning_effort`, `model_reasoning_summary`, `model_verbosity`, `hide_agent_reasoning`,
   `show_raw_agent_reasoning`, `file_opener`, reviewed `tui.*`. The rest is named. Then delete `seedOnlyPolicy`,
   `reportUnsaved`, `namedByHand`. A left-out token keeps the `env_key` hint without its value.
   Files: `transfer/{codex_policy,unit_effect}.go`, `learn/managed_baseline.go`, `analyser/`. Tests: every row's
   declaration; state only in the baseline or session; a journey that saves, starts a fresh home and finds a value its
   snippet does not set. Before coding: record what the reviewed release writes itself. Needs 2, 3, 4, 5.
7. **Lines for a save (M, risk medium).** `ReviewSave` returns the changed parts as `ImportSetting` lines (renamed), with
   import's redaction. Today's question lists them. `ConsentKind`, `needsConsent` and `describeConsents` go; opencode2's
   MCP and plugin conflict and launch checks stay, tied to those parts. Files: `transfer/{import_review,import_line,
   writeback}.go`, `analyser/managed_config_strict.go`. Tests: secrets and long values never appear; an asked part always
   asks. Needs 4.
8. **One dialog for all three (L, risk high).** The import summary takes lines and wording from its caller; the save uses it
   in place of the question. "Save all" opens it only when an asked line exists. The choice filters the changes, and
   the finding is built from the bytes analysed. A decline is keyed on the full proposal. codex's reviewed `sandbox_mode`,
   `approval_policy`, `web_search` and `features` values become asked. Files: `cmd/agents-sandbox/{import_summary,
   commands_cli,commands_config}.go`, `learn/{analyse,prompt}.go`, `learnapply/apply.go`. Tests: dialog, `cli_*_test.go` for
   replay and no-write gates, one journey per harness. Needs 6, 7.
9. **New providers for codex and claude-code (M, risk high).** The provider part (claude-code: key, token and base URL
   together) becomes asked when the baseline lacks it, and moving a model to another provider is asked for all. The write-back
   reports a renamed member under its new name, else the patch does not find it. Tests: secret and setting land together,
   header limit, decline, a second key beside an existing one is not saved; journey. Needs 2, 6, 8.
10. **Shared policy base (S, refactor, risk low).** One embedded type holds the methods the three policies repeat (files,
    segments, table lookups; `DecidesContainer` equals `Decides` and goes). After it, a harness brings rows, its unit and its
    exceptions. Belongs before #1461 and does not block #1459. Needs 6.

1, 3 and 5 can start now, in any order.

## Open decisions

1. No saving of programs (hooks, `notify`, status line, MCP commands). Recommended: yes. #1459 and the design ask for it;
   record the change on the issue.
2. New providers with a key are saved by all three (PR 9); changed endpoints and keys by hand. Recommended: yes. #1459 asks
   for the endpoint change. Alternative: drop PR 9, and only opencode2 saves a new provider.
3. Unknown settings by hand. Recommended: yes. #1459 asks for them; they would also need #1494 first.
4. Removals are never saved and no longer refuse the save. Recommended: yes.
5. A raw host copy without a snippet saves nothing (PR 1); today its whole checked config is saved. Recommended: yes. Only
   the opt-in `provision-host-config` leads there.
6. MCP servers and plugins stay opencode2 only. Recommended: yes, until a second harness has a reviewed list.

## Not verified

- What codex, claude-code and opencode2 write into their config by themselves at the reviewed releases.
- That the TOML codec round-trips everything codex writes; dates and non-finite numbers already refuse.
- That no combination of a kept setting and a saved change weakens a restriction the session removed (PR 4's review).
- No VM was run; PR sizes are estimates from reading.
