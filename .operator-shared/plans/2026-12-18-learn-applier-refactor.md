---
description: 'Plan for #1226 - the learn applier plans each finding once under the slug lock, typed writes replace the Write union, transfer authorization moves out of readback, analyser splits into analysis and apply, and the learn-mode spec and user page are cut back to the contract.'
read_if: 'Executing or resuming #1226; changing how the applier plans, locks, or prompts for a finding, the shape of analyser.Write, or the readback/analyser package seams.'
---

# Learn applier, seams and docs (#1226)

Source: `research/learn-mode-design-review.md` §3, §4, §6. Each step lands as its own PR; apart from 1a, no
behaviour changes, and the existing unit, flow and journey tests pass apart from moves.

## 1a. Plan once, under the lock held across the prompt

Decided 2026-12-18: the applier takes the per-slug `learn-apply.lock` before it plans a finding, plans it once, asks
with the lock held, and writes. The replan after acceptance only checks: a plan that refuses or differs (a checkout
or file outside the slug changed) skips the finding, so the accepted plan is what is written. Trade-off accepted: a
cooperating launcher of the same remote (another checkout's learn review or UC4 seed) waits while a prompt is open,
and says so. The managed-config comparison is still held only after the prompt, since a provisioning may change it
while the user answers.

## 1b. Typed writes

`Write` keeps `Scope` and `Text` and carries exactly one action: a config key (with its allow-list fields), a secret,
a file mode, a managed config, a home file, or a reference step. Each action has its own plan and execute; the
applier dispatches once instead of switching on optional fields. Test fixtures move to the new literals.

## 2. Package seams

Transfer authorization (`Transfer`, the policies, the walker, credential replacement, refusals, the write-back
comparison) moves out of `readback`, which keeps reading facts. `analyser` splits into analysis (findings) and apply
(planning, locks, writes, consent).

## 3. Docs

The learn-mode spec and `docs/learn-your-setup.md` state the implemented contract; history, deferred items and
acceptance notes go. The #1151 plans (`2026-11-28-strict-config-transfer.md`, `2026-12-03-strict-transfer-task0.md`,
`2026-12-09-strict-transfer-slice-c.md`, `2026-12-15-strict-transfer-convergence.md`) fold into the specs and are
deleted in this step too, since #1151 is closed. This plan is deleted when the last step lands.
