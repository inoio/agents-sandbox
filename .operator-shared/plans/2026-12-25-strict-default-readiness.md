---
description: 'Plan for preparing the strict config transfer to become the default (#1227): decisions and order of work.'
read_if: 'Working on #1227, #1447..#1456, #1458, #1459 or #1461; releasing or defaulting `experimental.strict-config-transfer`; what harnesses without a policy do after the flip.'
---

# Preparing the strict transfer default (#1227)

Date: 2026-12-25

## Where it stands

Design of the selection: [per-setting selection](2026-12-26-per-setting-selection.md).

The boundary is solid on safety. It is not ready to be the default: ordinary configs are refused with no way through,
refusals often name no next step, and no release contains the switch yet (absent from v0.8.0 and v0.8.3). While
`experimental.learn-mode` is off by default, the change reaches only users who opted into it, but the strict path must
meet the bar of a default first.

Policies exist for opencode2, claude-code and codex. Catalogue and policy rows drift with agent releases (#1453).

## Decisions

- Harnesses without a reviewed policy keep the heuristic transfer, so the heuristic code stays, and with it #1434 and
  #1441.
- `experimental.strict-config-transfer: false` keeps working with a warning for one minor release; then the heuristic is
  removed for harnesses that have a policy.
- `bypassPermissions` and `auto` are offered in the import dialog with their effect named, left out by default.
  `dontAsk` denies whatever would prompt, so it restricts and is taken over.
- The user chooses per setting what an import takes over, with recommendations accepted in one step (#1458). One
  unreviewed value no longer loses the whole import.
- codex saves a session's config through the strict transfer, with the same selection as the other harnesses (#1459).
- One release ships the strict transfer as opt-in; a later one changes the default.

## Before the opt-in release

1. Done: #1436 (PR #1446) and #1221 (PR #1442), so declarations do not change shape after users have them.
2. The `claude-code/` directory name in seed refusals (part of #1449); the launcher reads `claude/`.
3. #1452, fixtures of documented configs. First, because it measures the steps after it.
4. #1458, the import selection (steps 1 and 2 of its design). It comes before the next two because it takes over part of
   their scope.
5. #1448, common values with no way through, and #1447, opencode2's native `providers` form.
6. The codex `env_key` secret offer (#1405; closes #873).
7. #1449, every remaining refusal names the setting and a next step.

Then release, announce the switch, and collect refusals from real use.

## Before the default change

1. #1450: one unreviewed setting in a managed config written by the default copy blocks every later strict save
   (probed). This is the main risk for existing users. Needs a safety review.
2. #1451: claude-code's policy against a release. `/effort` and `/config` write settings that make the save refuse
   (probed), and no journey asserts the save.
3. #1458, settings that run a program, with the Dockerfile offer. Blocked hosts as `egress-deny` entries can come after
   the default change, since the harness rule is taken over in any case.
4. #1459, the save selection with unknown settings, then codex's write-back, then providers with their key, then
   settings that run a program. Needs #1450 and #1451, the program part also item 3. Every part needs a safety review.
5. #1454, an imported key authenticates. Today's journeys show scope and placeholder, not the upstream request.
6. #1455, the learn journeys with the switch on, after #1450, #1451 and #1459. The codex ones assert a saved provider
   config, so they need its write-back.
7. #1453, policies re-reviewed close to the flip.
8. #1456, docs and stale specs, with the flip.
9. #1423, the raw host copy: with `provision-host-config: true` a host file that agents-sandbox supplies nothing over
   reaches the VM past the policy. It is only warned about today.

The flip itself is then small: default on, a deprecation entry per
[deprecation policy](../specs/conventions/deprecation-policy.md), a breaking-change fragment. The changelog also says
that a user with no managed config sees the setup menu once more, because claude's `settings.json` and codex's
`hooks.json` enter the source hash. A session open across the upgrade has no baseline and does not save its config
changes.

The specs promise a per-run `harness-unsupported` message that no production caller emits. With the heuristic kept for
those harnesses, the specs drop the promise.

## Also worth doing

Not required for either release: #1461, a policy for pi, which keeps the heuristic until then; #1349 parts 1 and 3 (more
frequent under the strict seed), the reporting of what was written from #790, the "login needed" hint from #1352, the
third point of #1423 (a session offers settings of other scopes for saving). #1431 (only the default copy is left) and
#1408 (the import already asks per plugin) can be closed or narrowed.
