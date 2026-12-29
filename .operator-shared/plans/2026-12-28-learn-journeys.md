---
description: 'Which learn-mode flows still have no msb journey, in the order to add them, and with which product step each one lands.'
read_if: 'Adding a learn-mode or config-transfer journey, or a PR that changes a learn-mode flow.'
---

# Learn-mode journeys still missing

The flows are those of `docs/learn-mode-flows.md` (PR #1544). A journey is added here only where unit and CLI tests
cannot show the outcome: what reaches the VM, what the next start does with saved config, and the real exit dialog.

| # | Journey | Asserts | Harnesses | Lands |
|---|---------|---------|-----------|-------|
| J1 | no host credential in the VM | after a strict import and a session, no planted host key or login value is in the home volume or the VM environment; one shared closing step on the import journeys | claude-code, codex, opencode2 | now; required by the default criterion of the readiness plan |
| J2 | save, then start again | what "Save all" wrote reaches the VM on the next run, on a new home volume | codex (remaining) | with save step 6 |
| J3 | Later, then `config learn` | the real session is reviewed and applied, replacing the seeded record of `config-learn-replay` on opencode2; Discard leaves nothing to review | opencode2 | opencode2 now |
| J4 | Review and save | one proposal accepted and one declined; only the accepted one is written | claude-code | claude-code now |
| J5 | `run --setup` | after a first-run decision, an ordinary run stays quiet; with host provisioning off, a later shell provisions the imported instruction files and yes-answered scripted skill to the VM, while the no-answered skill stays absent | claude-code (this PR), then codex and opencode2 | claude-code now |
| J6 | import, then switch off the host copy | the offered new volume holds no copied file and the imported config still works | opencode2 | with #1525; extends `host-copy-switch-off` |
| J7 | choose setting by setting | a chosen setting is saved, an unchosen and an unreviewed one are not | per harness | with save steps 7 to 9 |

Order: J1, J2, J5, then each with its product step. One journey per PR; J1 first, because the default criterion rests
on it.

The msb job did not run on #1536, which broke three journeys (#1545). The fix for #1545 also reports why; a
learn-mode change must run these journeys before it merges.
