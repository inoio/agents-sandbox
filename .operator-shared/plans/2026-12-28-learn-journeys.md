---
description: 'Which learn-mode flows still have no msb journey, in the order to add them, and with which product step each one lands.'
read_if: 'Adding a learn-mode or config-transfer journey, or a PR that changes a learn-mode flow.'
---

# Learn-mode journeys still missing

The flows are those of `docs/learn-mode-flows.md` (PR #1544). A journey is added here only where unit and CLI tests
cannot show the outcome: what reaches the VM, what the next start does with saved config, and the real exit dialog.

J1 (no host credential in the VM, #1558), J2 (save, then start again: `strict-claude-save`,
`strict-config-write-back`, `strict-codex-save`), J3 (`later-config-learn`, #1584), and J4 (`review-and-save`, #1585)
are done, as is J5 on claude-code (`run-setup-instructions`, #1581).

| # | Journey | Asserts | Harnesses | Lands |
|---|---------|---------|-----------|-------|
| J5 | `run --setup` | after a first-run decision, an ordinary run stays quiet; with host provisioning off, a later shell provisions the imported instruction files and yes-answered scripted skill to the VM, while the no-answered skill stays absent | codex, opencode2 | remaining after claude-code |
| J6 | import, then switch off the host copy | the offered new volume holds no copied file and the imported config still works | opencode2 | with #1525; extends `host-copy-switch-off` |
| J7 | choose setting by setting | a chosen setting is saved, an unchosen and an unreviewed one are not | per harness | with save steps 8 to 9 |

Order: J5 for the remaining harnesses, then each with its product step. One journey per PR.

The msb job did not run on #1536, which broke three journeys (#1545). The fix for #1545 also reports why; a
learn-mode change must run these journeys before it merges.
