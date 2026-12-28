---
description: 'PR cut for saving a session''s config with per-setting selection (#1459), codex included: scope, files, tests, risk, dropped items and open decisions.'
read_if: 'Implementing #1459; changing `transfer.WriteBack`, `strictManagedConfigFindings` or the exit prompt''s config save; giving codex a `WriteBackPolicy`.'
---

# Save a session's config with per-setting selection (#1459)

Design: [per-setting selection](2026-12-26-per-setting-selection.md), steps 6 to 9. This plan cuts them smaller and
proposes to drop parts; the drops need the decisions at the end. #1227 is not part of it.

## On main

- Import: effects, parts, `ReviewImport`, summary dialog, programs (#1458). `opencode2` and `claude-code` write back;
  an unreviewed setting is left out and named (#1450), claude-code's own writes are reviewed, with a journey (#1451).
- Still refusing the whole save: a changed compared or user-declared setting, a removed `ask`/`deny` rule, a session
  `auto`/`bypassPermissions`.
- codex has no `WriteBackPolicy`: every `Compare` is `CompareNone`, and a change is only reported as not saved.

## Rules for every PR

- The proposal is the managed config plus changes from the bytes analysed, never the session file minus some.
- The unit of a choice is a part (`setting_part.go`), so a key never stays without its base URL.
- No credential is written as a value. A secret reaches the VM only through an `env.secret.yaml` entry (msb).
  Credential helpers are never offered.
- Without a terminal nothing is saved. `--learn` behaviour with the strict switch off is unchanged.
- Each behaviour PR: tests first, `docs/learn-your-setup.md`, the owning spec, a changelog fragment, safety review.

## PRs

### 1. A refused change withholds its setting, not the save (M)

- Scope: the refusals listed above become withheld, named lines; dependent changes go with them (a model of a withheld
  provider). Residue, split, missing baseline and secret refusals still refuse the unit. Without a snippet, anything
  withheld still refuses, since the whole effect is written.
- Files: `transfer/writeback.go`, `analyser/{managed_config_strict,unreviewed_settings}.go`,
  `specs/onboarding/learn-mode/config-transfer.md`.
- Tests: `writeback_test.go`, `claude_writeback_flow_test.go`, `managed_config_strict_test.go`: each refusal beside an
  ordinary change, the dependency cases, the snippet-less case; extend the `strict_writeback.go` journey.
- Risk: high. A withheld value must not reach the file through patching, a whole-effect write or an object leaf.

### 2. TOML managed files in the write-back (S, no behaviour change)

- Scope: parse, patch and encode by the managed file's format instead of assuming JSON (`jsonObjectWithinCap`,
  `perSlugConfig`, `provisionedWith`). `configdecode.Encode` already writes TOML. Comments are lost, as for JSON.
- Files: `analyser/managed_config_strict.go`.
- Tests: table tests over both formats; a TOML round trip (order, inline tables, arrays of tables, dates).
- Risk: medium. A lossy encode would silently change a user's per-slug file.

### 3. codex saves its harmless settings (L)

- Scope: `codexPolicy` implements `WriteBackPolicy`. Every setting whose effect is not harmless (`sandbox_mode`,
  `approval_policy`, `web_search`, `model_provider`, providers, `mcp_servers`, `notify`, `plugins`, `marketplaces`,
  `otel`, unclassified rows) is compared and so withheld by PR 1; restrictions follow with the dialog. State and
  `[hooks]` are removed from baseline and candidate alike. No provider and no credential is written.
- Files: `transfer/{codex_policy,writeback,unit_effect}.go`, `learn/managed_baseline.go`,
  `analyser/managed_config_unsaved.go`.
- Tests: `codex_policy_test.go`, a codex write-back flow test, `managed_baseline_test.go`; a new journey in which the
  session changes model and reasoning effort, saves, restarts and finds them.
- Risk: high. First run of the baseline machinery on TOML, and an unclassified row must not default to saved.
- Before coding: record what the reviewed codex release writes itself (`/model` and the like).

### 4. What a save would offer (M, no behaviour change)

- Scope: a save counterpart of `ReviewImport`: the changed parts with value, effect and one of preselected, off by
  default, or not saved from here (with reason); and a build from a chosen set, validated by `CheckSaved`. Preselected:
  harmless and added restrictions. Off: loosening (one line per added `allow` rule), a model moving provider. Not from
  here: programs, providers with a key, endpoint changes, removals, unknown settings.
- Files: `transfer/{import_review,import_line,writeback}.go` or a sibling `save_review.go`.
- Tests: unit tests per policy and effect; every row has a save state; secrets never appear in a line.
- Risk: medium. Effects were reviewed for import; a removal or an added `ask` inside an opencode2 ordered block can
  loosen.

### 5. Selection dialog for the save (L)

- Scope: "Review and save" shows the summary; numbers switch, `v` shows values, `a` saves the preselected set, "Save all"
  does the same without the dialog. No one-by-one questions: what is not chosen is not saved. A chosen loosening is
  repeated in one warning line. A secret is stored only if the part it comes from is saved, or the managed config already
  holds that provider with the same endpoint and reference. Choices feed the existing finding and commit checks; the
  dialog replaces today's consent question for the managed config. Declines stay per whole proposal.
- Files: `cmd/agents-sandbox/{import_summary,commands_cli}.go` (share the renderer, inject it into learn as the seed's
  `ChooseSettings` is), `learn/{analyse,prompt}.go`, `analyser/managed_config_strict.go`.
- Tests: dialog tests, `cli_*_test.go` for `config learn` and non-interactive runs, a journey per harness that selects an
  off-by-default change, restarts and finds it.
- Risk: high. Slug lock, baseline and layer digests must cover the built content; `config learn` replay takes the same
  path.

### 6. Unknown settings can be chosen (M, optional)

- Precondition: #1494. Today opencode2 `identities` of type `command` (prints a token) and claude-code `processWrapper`
  are merely unreviewed and would become choosable.
- Scope: an unknown part is off by default, never in "accept", asked a second time; value on request. Its path is
  authorized for one walk so the existing credential screening applies; a recognised secret makes it not choosable. No
  pattern is saved, so a later change is offered again.
- Files: the PR 4 and 5 files. Tests: secret shapes and key names inside unknown tables; known program paths stay out.
- Risk: high. A setting nobody read persists into every later VM of the repository.

Order: 1 and 2 are independent; 3 needs both; 4 needs 1; 5 needs 4; 6 needs 5. After 3, codex no longer loses its save
entirely, which is the part that blocks the default change most directly.

## Proposed drops

| Item | Instead |
|---|---|
| Saving hooks, `notify`, status line, MCP commands, their scripts, codex `hooks.json`, Dockerfile offer on save | "Not saved from here", with the line to add by hand |
| Saving a provider with a key or a changed endpoint through the selection, codex included | By hand; the secret offer names the declaration. opencode2's consented new provider stays as today |
| Saving removals | By hand in the managed file |
| Asking unknown settings one by one, "leave all out" above five | Off unless chosen |
| New rows or script detection to make more settings savable | Separate issues |

opencode2's consented new provider and reviewed MCP or plugin additions stay possible: PR 5 shows them as off-by-default
lines and keeps their provisioning check.

## Open decisions

1. Drop saving programs? Recommended: yes. #1459 and the design currently require it.
2. Drop saving changed endpoints and keyed providers? Recommended: yes. #1459 requires the endpoint change.
3. PR 6: build it, or leave unknown settings "not saved from here"? Recommended: leave out of the #1227 blockers.
4. Removals by hand only? Recommended: yes.
5. No snippet and no drop-in copy (codex set up only in the VM): may a save create the per-slug file from the chosen
   changes alone? Recommended: yes; with a drop-in, refuse and name the file, as today.

## Not verified

- Nothing was run; this rests on reading the code, the specs and the issues.
- What codex and opencode2 write into their config by themselves at the reviewed releases.
- That `encodeTransferTOML` round-trips what codex writes.
- Whether the PR 1 refusals can all be attributed to a part (a removal the digest baseline cannot name cannot; it stays
  a unit refusal).
- Whether a strict install without a host config leaves any per-slug snippet; decision 5 assumes it does not.
