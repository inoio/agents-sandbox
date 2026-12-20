---
description: 'Plan for #1226 - the learn applier plans each finding once under the slug lock, typed writes replace the Write union, transfer authorization moves out of readback, analyser splits into analysis and apply, and the learn-mode spec and user page are cut back to the contract.'
read_if: 'Executing or resuming #1226; changing how the applier plans, locks, or prompts for a finding, the shape of analyser.Write, or the readback/analyser package seams.'
---

# Learn applier, seams and docs (#1226)

Source: `research/learn-mode-design-review.md` §3, §4, §6. Steps 1a (plan once under the lock, #1241) and 1b
(typed writes) have landed. Each remaining step lands as its own PR with no behaviour changes, and the existing unit,
flow and journey tests pass apart from moves.

## 2. Package seams

Landed together: `analyser` splits into analysis and `learnapply`; secret-shape detection moves into
`internal/sandbox/secretshape`; transfer authorization moves out of `readback` into `internal/sandbox/transfer`
(contract in `specs/architecture/package-boundaries.md`). The step needs no further work once its PR merges.

## 3. Docs

The learn-mode spec and `docs/learn-your-setup.md` state the implemented contract; history, deferred items and
acceptance notes go. The #1151 plans (`2026-11-28-strict-config-transfer.md`, `2026-12-03-strict-transfer-task0.md`,
`2026-12-09-strict-transfer-slice-c.md`, `2026-12-15-strict-transfer-convergence.md`) fold into the specs and are
deleted in this step too, since #1151 is closed. This plan is deleted when the last step lands.
