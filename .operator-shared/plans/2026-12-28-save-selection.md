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
  is refused or declined.
- codex has no `WriteBackPolicy`; its "name `env_key` by hand" guidance is keyed to that (`seedOnlyPolicy`). UC4 runs
  codex with the strict switch off.

## Rules for every PR

- The proposal is the managed config plus changes from the bytes analysed, never the session file minus some.
- The unit of a choice is a part (`setting_part.go`); an array is one leaf, so a list is one choice.
- No credential is written as a value. Automatic transfer carries a secret only as an msb secret; the opt-in raw host
  copy (`provision-host-config`) is outside this boundary (#1423). Credential helpers are never offered.
- No terminal, preview and `--yes` write nothing. The strict switch off behaves as today.
- Each behaviour PR: tests first, `docs/learn-your-setup.md`, the owning spec, a changelog fragment, safety review.

## PRs

### 1. opencode2: a config secret is stored only with its setting (M)

- Scope: a secret whose only sources are the opencode2 config unit moves into the managed-config finding, secret write
  first. Refused, withheld or declined config stores nothing, and a value-free line says how to declare it.
- Applier: `planSecretDependency` accepts only `Reuse` today, and `planReferences` judges declarations on disk. Both
  must accept a `Write` planned by the same finding, and only then.
- A dotenv or `auth.json` claiming the same name with the same value and scope keeps the secret its own finding, as
  today, since it has a source besides the config. A disagreeing claim stays ambiguous: no secret, no config.
- claude-code keys stay their own findings: a session cannot change one in the saved config (compared exactly).
- Files: `analyser/{observation,managed_config_strict}.go`, `learn/analyse.go`, `learnapply/apply.go`.
- Tests: "Save all", decline and refused config, asserted on the config and `env.secret.yaml`; the re-plan after the
  prompt; a config write failing after the secret, then a retry that reuses it; both same-name cases.
- Risk: high.

### 2. Listed refusals withhold their part; save into an empty baseline (M)

- Recoverable, only where the path is nameable: a changed compared setting (claude-code key, token and base URL as one
  part; opencode2 endpoints, npm, provider lists, reviewed MCP and permission blocks); a changed user-declared path; an
  `ask`/`deny` list that lost an element, which also loses its additions, and the message says so; a session
  `auto`/`bypassPermissions`. Dependents go with their part.
- Still refusing the unit: parse, split, overlap, residue, credential and value refusals, a missing baseline, and any
  removal the digest baseline cannot name (a removed list, `defaultMode` or held path).
- Structural paths travel apart from the redacted display names. The merged result is validated again.
- Without a snippet the whole effect is written, so anything left out refuses. Exception (decision 5): the baseline
  effect holds no setting, there is no snippet and no missing member; then the per-slug file is created from what is
  left, rechecked at commit.
- Files: `transfer/writeback.go`, `analyser/{managed_config_strict,unreviewed_settings}.go`, the transfer spec.
- Tests: each case beside an ordinary change; a withheld descendant of a saved parent; a dependent model; credential
  text repeated elsewhere; snippet-less with empty and non-empty baseline; extend the `strict_writeback.go` journey.
- Risk: high. A withheld value must not return through a parent object or `wholeEffectWrite`.

### 3. The save question lists what it changes (S)

- Scope: the existing yes/no question names each changed setting with its value, using the import's redaction and
  bounds. A change that cannot be shown is named without a value. When it is asked stays as today.
- Files: `analyser/managed_config_strict.go`, `transfer/import_line.go`. Tests: secrets and long values never appear.
- Risk: medium.

### 4. TOML managed files in the write-back (S, no behaviour change)

- Scope: `MergeUnit` and the comparison keep their internal form; patch, `mergedSnippets` (parses JSON today),
  `perSlugConfig`, `provisionedWith` and the bytes given to `CheckSaved` use the managed file's format.
- Files: `analyser/managed_config_strict.go`, `transfer/unit_effect.go`.
- Tests: both formats through patch and provisioning; values survive, order and layout do not. Dates and non-finite
  numbers already refuse.
- Risk: medium.

### 5. codex saves an allowlist, yes or no (L)

- Scope: `codexPolicy` implements `WriteBackPolicy`. Saved: `model` and `review_model` while the effective provider
  stays, `model_reasoning_effort`, `plan_mode_reasoning_effort`, `model_reasoning_summary`, `model_verbosity`,
  `hide_agent_reasoning`, `show_raw_agent_reasoning`, `tui.animations`, `tui.show_tooltips`, `tui.vim_mode_default`,
  `tui.theme`, `file_opener`. No dialog.
- Fail closed: `rowTable.compareMode` answers `CompareNone`, which saves, for a row without a mode. codex must compare
  every row not marked saved; tables on the way to a saved key are only walked. Effects cannot drive this: import calls
  `danger-full-access`, `model_provider` and `cached` search harmless.
- Set by hand, and named so: `sandbox_mode`, `approval_policy`, `web_search`, `features`, providers, programs.
- State and `[hooks]` are removed for baseline capture, reconfirmation and comparison (`UnitEffect` keeps them today).
  Keep value-free `env_key` guidance; write no provider or secret.
- Files: `transfer/{codex_policy,policy_rows,writeback,unit_effect}.go`, `learn/managed_baseline.go`,
  `analyser/{observation,managed_config_unsaved}.go`.
- Tests: walk every codex row and assert saved or compared; flow and baseline tests; a journey that saves, starts a
  fresh home and finds the value, whose snippet does not already set it (`codexStubConfig` sets `model`).
- Risk: high. Before coding: record what the reviewed codex release writes itself.

### 6. Selection toggles, claude-code (L)

- Scope: a save counterpart of `ReviewImport` and the dialog together. Preselected: harmless settings and `ask`/`deny`
  additions the final merge keeps. The changed `allow` list is one off-by-default line naming its additions (the design
  has one per rule). `a` saves the preselected set. "Save all" opens the summary when an off-by-default line exists.
  Declines are keyed on the full proposal, not the chosen content, and checked before the dialog. The dialog replaces
  today's consent question.
- Files: `transfer/{import_review,writeback}.go`, `cmd/agents-sandbox/{import_summary,commands_cli,commands_config}.go`
  (dialog injected as `ChooseSettings` is; `config learn` replay), `learn/{analyse,prompt}.go`, `learnapply/apply.go`.
- Tests: dialog, `cli_*_test.go` for replay and no-write gates; a journey that checks the host patch and a fresh home.
- Risk: high.

### 7. Selection toggles, opencode2 (M)

- Scope: the same path. A model change is preselected only if the effective provider stays; today a move to a provider
  the baseline holds asks nothing. Ordered permission blocks stay fixed. New provider, reviewed MCP (the group) and
  plugin additions are off-by-default lines with their provisioning checks and secret (PR 1).
- Files: PR 6's transfer files, `opencode2_rows.go`. Tests: per effect and consent; a journey as in PR 6. Risk: high.

Order: 1 and 2 are independent and can start now. 3 needs 2. 4 is independent. 5 needs 2, 3, 4. 6 needs 3. 7 needs 1
and 6.

## Proposed drops

| Item | Instead |
|---|---|
| New saving of hooks, `notify`, status line, MCP commands, scripts, codex `hooks.json`, Dockerfile offer | A safe name, the destination file and value-free guidance |
| Endpoint changes and new keyed-provider support (codex, claude-code, existing providers) | By hand |
| codex approval, sandbox, search and feature choices; choosing unknown settings | Set by hand, named in the message |
| Saving removals | By hand in the managed file |

Kept: the reviewed MCP and plugin additions (the plugin one loads code). A snippet-less save persists an uncompared
removal today, and stays so when nothing is left out.

## Open decisions

1. Drop new program saving? Recommended: yes. #1459 and the design require it; record the change on the issue.
2. Drop endpoint changes and new keyed-provider support? Recommended: yes. #1459 requires the endpoint change.
   opencode2 saves a new keyed provider today: keep it (recommended), or stop saving it too, which reduces PR 1 to
   storing nothing and naming the declaration.
3. Drop codex approval choices and unknown settings? Recommended: yes. #1459 and the design require added
   restrictions preselected and unknown settings savable. Unknown ones would also need #1494 first.
4. Removals by hand only? Recommended: yes. A list that lost a rule also loses that save's additions.
5. Empty baseline effect, no snippet, no missing member: may a save create the per-slug file? Recommended: yes.

## Not verified

- Nothing was run; this rests on reading the code, the specs and the issues.
- What codex and opencode2 write into their config by themselves at the reviewed releases.
- That the TOML codec round-trips everything codex writes.
- Which refusals carry a structural path as the code stands (PR 2 adds it).
