---
description: 'Plan for #1830: a learn-mode save asks about a loosened setting instead of refusing the whole save; PR cuts, removal naming without a baseline change, open decisions.'
read_if: 'Working on #1830: writeback-changed refusals for permission modes or rules, codex approval_policy/model_provider/profile, removed restrictions on save, or new write-back consent kinds.'
---

# Ask about a loosening on save instead of refusing (#1830)

## Rule

A loosening a session made is asked on write-back: its own line, default No, naming the effect, never answered by
`Save all`. A save is refused only for what one line cannot be judged by: programs, literal credentials, and a changed
endpoint or key of an existing provider; and for what a harness cannot load, here codex's top-level `profile`
(step 3). Telemetry switches get no exception. The first PR puts this into
[config transfer](../specs/onboarding/learn-mode/config-transfer.md).

The existing consent lines of the save selection already meet "asked" (`Consent`, `writeBackComparison.addConsent`,
`describeConsents`, asked parts start under `Leave out`). Additions and changes need only a consent on the row.

## Refused today (verified against `transfer`)

| Setting | Why it refuses | PR |
|---|---|---|
| claude `defaultMode` `auto`, `bypassPermissions` | `importOnlySettings` | 1 |
| codex `approval_policy = "never"` replacing a reviewed value | `unreviewedForSave` | 2 |
| codex `model_provider` (other than a new provider) | fixed exact row | 3 |
| claude `ask`/`deny` rule or list dropped, `defaultMode` removed | `CompareAppend` (`dropsElement`), `lacksFixed` | 4, 5 |
| codex `sandbox_mode`, `approval_policy`, `web_search` removed | `lacksFixed` | 4, 5 |
| opencode2 `permissions`, `permission`, `agent.*.permission(s)`, `enabled_providers`, `disabled_providers`, `default_agent` | `CompareOrderedGroup`, `CompareExact` | 6 |
| pi `defaultProjectTrust`, `enableAnalytics`, removed restrictions | #1831 | 7 |

Stays refused: credential helpers and programs (opencode2 `formatter`/`automations`/`plugin` changes, codex `notify`),
literal credentials, endpoint and key rows (including their removal, and claude's second credential), values the
harness rejects (`approval_policy = "untrusted"`), a top-level `profile` (its ask dropped out of step 3, see below),
changed `model_providers.<id>` entries and `profiles` tables, and paths held by a user pattern.

## Naming a removed rule: no baseline change

The baseline keeps digests only. The old value is still available: `strictManagedConfigFindings` already passes
`WriteBackRequest.Current`, the config the launcher provisions now (snippets merged with the per-slug file). A removed
element or member is found by looking in `Current` for the value whose `valueDigest` (or `pathDigest`) the baseline
records and the candidate lacks. A match is exact, so a line never names the wrong rule.

- **Host storage:** nothing new. The sidecar stays at version 2 and holds digests only.
- **Secrets:** nothing new is written. A shown value comes from the launcher's own config, passed the same walk at
  provisioning, and is escaped and length-bounded like other consent text. The shape rules are heuristic, as for an
  added `allow` rule today.
- **Limit:** no match when the launcher config changed since the session started, or the value came from a `home:` or
  copied host file rather than a snippet. Then the removal is left out and named by path where possible; if even the
  path cannot be recovered, the save refuses as today.

Rejected: storing names or values in the sidecar. A hand-written snippet can put a literal into a rule or key, which
the digest-only sidecar keeps out of the state directory, and a version bump would drop the baseline of every running
session.

## PRs

Each is useful alone, with tests first, a changelog fragment, and the spec and `docs/learn-your-setup.md` clauses it
changes.

1. **claude permission modes.** Delete claude's `importOnlySettings` (and the then unused `importOnlyPolicy` role);
   `claudeDefaultModeConsent` already asks for any mode but `plan`. `permissionModeMeaning` takes the wording of
   `claudeDefaultModeEffects`, so `bypassPermissions` is not described as "edits files without asking". Adds the rule
   to the spec.
2. **codex `never`.** `unreviewedForSave` no longer covers `never`, and `codexSecurityConsent` asks for it. The line
   says codex then runs commands without asking. Other unreviewed words behave as now. It stays inside the one
   security part.
3. **codex provider switch.** A consent on `model_provider` naming old and new target (reuses the
   `ConsentModelMove` wording). The old name is `Current`'s value
   when its digest matches the baseline, otherwise refuse as now; an absent `model_provider` is `openai`. The target
   is a built-in or an unchanged entry. A model changed in the same session joins the part, so neither saves alone;
   the existing launch-config checks for a saved model must admit the consented switch.
   A `profile` switch is not part of this step, dropped in PR #1848's review: codex 0.180.0 refuses to load any
   config that carries a top-level `profile` ("legacy `profile` config is no longer supported", verified in
   `core/src/config/mod.rs`), so a save that writes one could not start a session and the change keeps its refusal
   from "Refused today". The consent (`ConsentProfileMove`) and its ask went out of the branch again.
4. **A removal no longer refuses.** For `CompareAppend` lists and `CompareHeld` members: leave the removal out, keep
   the managed file's value, save everything else, and warn with the path. A list that dropped an element is left out
   whole. `lacksFixed` stays refusing for every other compare mode, which it learns by resolving the digest to a path
   in `Current`.
5. **Ask about the removal.** Resolve names from `Current` as above. One line per list naming the dropped rules, one
   per removed member. The removal is a part of its own, separate from additions to the same list: No writes the
   current rules plus the accepted additions, Yes writes the session's list. Arrays replace across snippets
   (`configmerge.deepMerge`), so the per-slug file can shorten a list; a removed member that another snippet sets
   cannot be removed, so report it as overridden (`changesKeptByProvisioning` must treat "absent in both" as kept).
   Includes a removed codex `model_provider`, which is a switch to `openai`.
6. **opencode2.** A consent on the permission rows and the provider lists: one question per group, showing rules or
   providers added, removed, or reordered, with the old side from `Current`. `changes` must stop at an asked group and
   write it whole (the v1 `permission` map is an object, which is patched leaf by leaf otherwise). `default_agent`
   gets the same consent. A removed whole key uses PR 5.
7. **pi**, after #1831: consents for `defaultProjectTrust` and `enableAnalytics`; removed restrictions through 4 and 5.

## Order and open PRs

- #1826 (claude MCP import) and #1829 (unknown claude mode) touch `claude_policy.go` and the spec, #1826 also
  `codex_policy.go` and `writeback.go`; #1831 (pi write-back) touches `effect_fingerprint.go`, `transfer.go` and the
  spec.
- PRs 1 to 4 and 6 can start now from `main`; expected conflicts are textual (spec, neighbouring hunks). PR 1 sits
  closest to #1829 (`claudeDefaultModeEffects` area), so rebase it once that merges.
- PR 5 follows 4 (and 3 for the removed `model_provider`). PR 7 waits for #1831.

## Open decisions

1. opencode2 permissions: one question for any change of the group, tightening included (proposed), or a
   classification per rule.
2. #1829 refuses an unknown claude mode word beside a saved one. Claude reads it as its default, which loosens. Keep
   it refused as a value nobody can judge (proposed), or ask.

## Decisions (2027-01-02)

- opencode2: one question for any change of `permissions`, tightening included.
- codex: only a `model_provider` switch asks. A changed or added `profile` and a changed or new `profiles` table stay
  refused, as do programs, literal credentials, and a changed endpoint or key of an existing provider. The `profile`
  switch left step 3 again: codex 0.180.0 refuses to load any config that carries a top-level `profile`
  ("legacy `profile` config is no longer supported", verified in `core/src/config/mod.rs`, reported in PR #1848's
  review), so a save that writes one could not start a session and the consent (`ConsentProfileMove`) was removed
  with the branch's step-3 work.
- claude-code: an unknown `defaultMode` word stays an asked line and gains the effect that claude-code reads it as its
  default mode.
