---
description: 'PR cut for saving a session''s config with per-setting selection (#1459), codex included: scope, files, tests, risk, dropped items and open decisions.'
read_if: 'Implementing #1459; changing `transfer.WriteBack`, `strictManagedConfigFindings` or the exit prompt''s config save; giving codex a `WriteBackPolicy`.'
---

# Save a session's config with per-setting selection (#1459)

Design: [per-setting selection](2026-12-26-per-setting-selection.md), steps 6 to 9. This plan cuts them smaller,
deviates where noted and proposes drops that need the decisions at the end. #1227 is not part of it.

## On main

- Import: effects, parts, `ReviewImport`, summary dialog, programs (#1458). `opencode2` and `claude-code` write back;
  unreviewed settings are left out and named (#1450); claude-code's own writes are reviewed, with a journey (#1451).
- A changed compared or user-declared setting, a removed `ask`/`deny` rule or a session `auto`/`bypassPermissions`
  still refuses the whole save.
- A secret found in a session's config is a finding of its own: "Save all" stores it even when the config that used it
  is refused or declined. The applier checks config needs secret, not the reverse.
- codex has no `WriteBackPolicy`. Its "name `env_key` by hand" guidance is keyed to that (`seedOnlyPolicy`).

## Rules for every PR

- The proposal is the managed config plus changes from the bytes analysed, never the session file minus some.
- The unit of a choice is a part (`setting_part.go`); an array is one leaf, so a list is one choice.
- No credential is written as a value. Automatic transfer carries a secret only as an msb secret; the opt-in raw host
  copy (`provision-host-config`) is outside this boundary (#1423). Credential helpers are never offered.
- No terminal, preview and `--yes` write nothing. The strict switch off behaves as today.
- Each behaviour PR: tests first, `docs/learn-your-setup.md`, the owning spec, a changelog fragment, safety review.

## PRs

### 1. TOML managed files in the write-back (S, no behaviour change)

- Scope: `MergeUnit` and the comparison keep their internal form; patch, `mergedSnippets` (parses JSON today),
  `perSlugConfig`, `provisionedWith` and the bytes given to `CheckSaved` use the managed file's format.
- Files: `analyser/managed_config_strict.go`, `transfer/unit_effect.go`.
- Tests: both formats through patch and provisioning; values survive, order and layout do not. Dates and non-finite
  numbers already refuse.
- Risk: medium. A lossy encode would change a user's per-slug file.

### 2. A config secret is stored only with its setting (M)

- Scope: strict write-back agents. A secret taken from a config part is written by the same finding as that part,
  planned together as an exposed login key is, or stored when the managed config already holds that provider with the
  same endpoint and reference. Otherwise (refused, withheld, declined) nothing is stored and a value-free line says how
  to declare it. Login-store and observation findings are unchanged.
- Files: `analyser/{observation,managed_config_strict}.go`, `learn/analyse.go`, `learnapply/apply.go`.
- Tests: "Save all", decline, refused config and a failed second write, each asserted on the config and
  `env.secret.yaml`.
- Risk: high. Partial failure can leave a secret without its config; a retry must reuse it.

### 3. Listed refusals withhold their part (M)

- Recoverable, only where the path is nameable: a changed compared setting (claude-code key, token and base URL as one
  part; opencode2 endpoints, npm, provider lists, reviewed MCP and permission blocks); a changed user-declared path; an
  `ask`/`deny` list that lost an element; a session `auto`/`bypassPermissions`. Dependents go with it.
- Still refusing the unit: parse, split, overlap, residue, credential and value refusals, a missing baseline, and any
  removal the digest baseline cannot name (a removed list, `defaultMode` or held path).
- Structural paths travel apart from the redacted display names. The merged result is validated again. Without a
  snippet, anything withheld refuses: `wholeEffectWrite` writes the effect and recovers filtered paths.
- Files: `transfer/writeback.go`, `analyser/{managed_config_strict,unreviewed_settings}.go`, the transfer spec.
- Tests: each case beside an ordinary change; a withheld descendant of a saved parent; a dependent model; credential
  text repeated elsewhere; the snippet-less case; extend the `strict_writeback.go` journey.
- Risk: high.

### 4. Selection dialog, claude-code (L)

- Scope: a save counterpart of `ReviewImport` and the dialog in one PR, so no unused API lands. Each changed part is
  preselected, off by default, or not saved from here. Preselected: harmless settings and `ask`/`deny` additions that
  the final merge keeps. The changed `allow` list is one off-by-default line naming its additions (the design has one
  per rule). `a` and "Save all" save the preselected set, built from the chosen delta and validated again. Import
  redaction and display bounds apply, `v` and manual guidance included. The dialog replaces today's consent question.
  No one-by-one questions.
- Files: `transfer/{import_review,import_line,writeback}.go`, `cmd/agents-sandbox/{import_summary,commands_cli}.go`
  (inject the dialog as `ChooseSettings` is), `commands_config.go` (`config learn` replay), `learn/{analyse,prompt}.go`,
  `learnapply/apply.go`, `analyser/managed_config_strict.go`.
- Tests: dialog, `cli_*_test.go` for replay and no-write gates; a journey that checks the exact host patch, then starts
  a fresh home: the chosen setting is there, a declined one is not. A restart of the same home proves nothing.
- Risk: high. Locks and digests must cover the built content; declines stay per whole proposal.

### 5. Selection dialog, opencode2 (M)

- Scope: the same path. A model change is preselected only if the effective provider stays; today a move to a provider
  the baseline holds asks nothing. Ordered permission blocks stay fixed. New provider, reviewed MCP (the group, not
  each server) and plugin additions are off-by-default lines with their provisioning checks and secret (PR 2).
- Files: PR 4's transfer files, `opencode2_rows.go`. Tests: per effect and consent; a journey as in PR 4.
- Risk: high.

### 6. codex saves an allowlist of preferences (L)

- Scope: `codexPolicy` implements `WriteBackPolicy`. Saved: `model` and `review_model` while the effective provider
  stays, reasoning effort and summary, verbosity, reasoning display, `tui.*`, `file_opener`. Everything else is compared
  or set aside. Effects cannot drive this: import calls `danger-full-access`, `model_provider` and `cached` search
  harmless. State and `[hooks]` are removed for baseline capture, reconfirmation and comparison (`UnitEffect` keeps
  them today). Keep value-free `env_key` guidance; write no provider or secret.
- Files: `transfer/{codex_policy,writeback,unit_effect}.go`, `learn/managed_baseline.go`,
  `analyser/{observation,managed_config_unsaved}.go`.
- Tests: an unlisted path is never saved; flow and baseline tests; a journey through the dialog and a fresh home, with a
  fixture whose snippet does not already set the chosen value (`codexStubConfig` sets `model`).
- Risk: high. First run of the baseline machinery on TOML.
- Before coding: record what the reviewed codex release writes itself.

### 7. codex restrictions and loosening as choices (M)

- Scope: `sandbox_mode`, `approval_policy`, `web_search`, `features`: added restrictions preselected, judged against the
  value saved now and the merged result; loosening off by default.
- Files: `codex_policy.go`, the save review. Tests: each transition, with dependent pairs. Risk: high.

### 8. Unknown settings can be chosen (M, optional)

- Precondition: #1494, which also concerns the import's user tier. opencode2 `identities` of type `command` and
  claude-code `processWrapper` have no row and would become choosable.
- Scope: off by default, never in "accept", a second question, value on request; authorized for one walk so credential
  screening applies; no pattern saved. Risk: high.

Order: 1 and 2 are independent. 3 needs 2. 4 needs 3. 5 needs 4. 6 needs 1 and 4. 7 needs 6. 8 needs 5 and 6.

## Proposed drops

| Item | Instead |
|---|---|
| New saving of hooks, `notify`, status line, MCP commands, scripts, codex `hooks.json`, Dockerfile offer | A safe name, the destination file and value-free guidance |
| Endpoint changes and new keyed-provider support (codex, claude-code, existing providers) | By hand |
| Saving removals | By hand in the managed file |
| Asking unknown settings one by one, "leave all out" above five | Off unless chosen |

Kept: opencode2's consented new provider with its key, and the reviewed MCP and plugin additions (the plugin one loads
code). Removals: a snippet-less save persists an uncompared removal today, and stays so when nothing is left out; a
list or object replacement must not remove a restriction.

## Open decisions

1. Drop new program saving? Recommended: yes. #1459 and the design require it; record the change on the issue.
2. Drop endpoint changes and new keyed-provider support? Recommended: yes, keeping opencode2's existing new-provider
   save. #1459 requires the endpoint change; the readiness plan and #1455's codex journeys expect a saved provider.
3. Unknown settings (PR 8)? Recommended: not a #1227 blocker.
4. Removals by hand only, apart from the snippet-less behaviour above? Recommended: yes.
5. No snippet and nothing provisioned by the launcher (empty `BaselineMembers`): may a save create the per-slug file
   from the chosen changes, rechecked at commit? Recommended: yes. With a drop-in a new snippet would displace it: save
   the whole effect only when nothing is left out, else refuse and name the source.

## Not verified

- Nothing was run; this rests on reading the code, the specs and the issues.
- What codex and opencode2 write into their config by themselves at the reviewed releases.
- That the TOML codec round-trips everything codex writes.
- Which refusals carry a structural path as the code stands (PR 3 adds it).
