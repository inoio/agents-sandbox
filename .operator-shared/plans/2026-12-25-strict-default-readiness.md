---
description: 'Plan for preparing the strict config transfer to become the default (#1227): decisions, order of work, open decisions.'
read_if: 'Working on #1227 or #1447..#1456; releasing or defaulting `experimental.strict-config-transfer`; what harnesses without a policy do after the flip.'
---

# Preparing the strict transfer default (#1227)

Date: 2026-12-25

## Where it stands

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
- `bypassPermissions`, `auto` and `dontAsk` are offered in the import dialog with their effect named.
- One release ships the strict transfer as opt-in; a later one changes the default.

## Before the opt-in release

1. #1436 (PR #1446) and #1221 (PR #1442), so declarations do not change shape after users have them.
2. The `claude-code/` directory name in seed refusals (part of #1449); the launcher reads `claude/`.
3. #1452, fixtures of documented configs. First, because it measures the next two.
4. #1448, common values with no way through, and #1447, opencode2's native `providers` form.
5. The codex `env_key` secret offer (#1405; closes #873).
6. #1449, every refusal names the setting and a next step.

Then release, announce the switch, and collect refusals from real use.

## Before the default change

1. #1450: one unreviewed setting in a managed config written by the default copy blocks every later strict save
   (probed). This is the main risk for existing users. Needs a safety review.
2. #1451: claude-code's policy against a release. `/effort` and `/config` write settings that make the save refuse
   (probed), and no journey asserts the save.
3. #1454, an imported key authenticates. Today's journeys show scope and placeholder, not the upstream request.
4. #1455, the learn journeys with the switch on, after #1450 and #1451. The codex ones assert a saved provider config
   and are expected to fail (unverified).
5. #1453, policies re-reviewed close to the flip.
6. #1456, docs and stale specs, with the flip.

The flip itself is then small: default on, a deprecation entry per
[deprecation policy](../specs/conventions/deprecation-policy.md), a breaking-change fragment. The changelog also says
that a user with no managed config sees the setup menu once more, because claude's `settings.json` and codex's
`hooks.json` enter the source hash. A session open across the upgrade has no baseline and does not save its config
changes.

The specs promise a per-run `harness-unsupported` message that no production caller emits. With the heuristic kept for
those harnesses, the specs drop the promise.

## Open decisions

### Is it acceptable that codex saves no config after a session?

With the switch on, "Learn by using it" learns only secrets and network rules for codex. A provider or model configured
inside the VM stays in the home volume and is lost with it; the host copy never changes.

- Keep it, and say so in the setup menu text. No new write path.
- Build a strict TOML write-back before the flip. Sizeable work and a second boundary to review.

Recommendation: keep it for the flip and build the write-back if users ask.

### Whole file or nothing, or import the reviewed part?

Today one unreviewed value, or one declined question, loses the whole import.

- Keep whole-file and widen what can be left out: any unreviewed top-level setting not tied to permissions. A new
  `statusLine`-like key is dropped on request, the rest imports.
- Import reviewed settings only and list the rest. Fewer dead ends, but dropping a permission restriction the policy does
  not know silently loosens the setup.

Recommendation: the first.

## Also worth doing

Not required for either release: #1349 parts 1 and 3 (more frequent under the strict seed), the reporting of what was
written from #790, the "login needed" hint from #1352. Once #1436 lands, #1423 can be closed; #1431 (only the default
copy is left) and #1408 (the import already asks per plugin) can be closed or narrowed.
