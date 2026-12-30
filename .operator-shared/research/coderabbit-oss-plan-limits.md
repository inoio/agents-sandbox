---
description: 'What CodeRabbit publishes about its open-source plan''s star-based review thresholds, and the evidence that it publishes no star-to-limit mapping beyond the 1-10 band and the under-10-stars manual-trigger rule.'
read_if: 'Asking what a public repository''s CodeRabbit review allowance is, whether OSS limits scale with stars, or working on the CodeRabbit settings for this repo; for the configuration constraints that follow, see guides/ai-code-review.md.'
---

# CodeRabbit's OSS plan: star thresholds

Research note, compiled 11 Dec 2026. Question: what are the exact star thresholds behind the OSS plan's
"1-10 reviews per hour" and "100-300 files per review" ranges?

## Verdict

**CodeRabbit publishes no star-to-limit mapping.** The only star-derived rules in the documentation are:

1. Repositories with fewer than 10 stars *can* require a manual review trigger (the status comment's
   **Trigger review** button, `@coderabbitai review`, or `@coderabbitai full review`).
2. PR reviews are "1-10 per developer per hour", and that rate "varies by repository star count".
3. Files per review are "100-300", and that range "varies by project community and popularity".

No page states which star count yields 1, 5, 8, or 10 reviews, or 100 versus 300 files.

## What the primary sources say (fetched 11 Dec 2026)

- `docs.coderabbit.ai/management/plans#rate-limits` - the rate-limit table's OSS row:
  PR `1-10` with tooltip "OSS PR review rate limits vary by repository star count"; IDE `1`; CLI `3`;
  Files/review `100-300` with tooltip "OSS PR review file limits vary by project community and popularity";
  Chat `25`. The surrounding text says OSS PR limits are additionally scoped per repository and enforced per
  developer over rolling windows.
- Same page, below the table: "On hosted CodeRabbit, open-source reviews for repositories with fewer than
  10 stars can require a manual trigger." The earliest Wayback capture, 2026-05-02, has no star rule; the
  2026-09-09 and 2026-10-24 snapshots say "requires reviews to be triggered manually" below 10 stars - the
  current wording softens "requires" to "can require".
- Same page's footnote and naming: "Existing customers who are grandfathered from `Pro+` into `Team` retain
  their 10-review-per-hour allowance." The table also lists "Team (Previously called `Pro+`.)" at 8/hour. The
  footnote and the Team row first appear in the 2026-09-09 snapshot; the older captures carry no footnote and
  list the paid tiers as `Pro` and `Pro+`.
- `docs.coderabbit.ai/management/plans#plans` - the OSS card: "Open-source projects get the former Team
  plan's features on unlimited public repositories without a paid subscription or credit card. Review rate
  limits vary with the project's community and popularity." The 2026-06-13 snapshot's card instead reads
  "Open-source projects receive `Pro+` features with no paid subscription required."
- `coderabbit.ai/oss` FAQ - no thresholds; "No. You can enable free CodeRabbit Review on supported public
  repositories without an application." The OSS offer is described as "slop detection, triage, Change Stack,
  and Security reviews on pull requests by default", with "Discord support ... for large open source
  projects" (no definition of "large").
- `docs.coderabbit.ai/management/rate-limits` - the adaptive Fair Usage bands are tabulated for Essentials,
  Team, Advanced, and Enterprise only. OSS is not among them; its limits are "separate limits".
- `coderabbit.ai/pricing` - the OSS plan is not in the Essentials/Advanced/Enterprise comparison tables, so
  the paid plan's file/linked-repo/check columns do not describe it.

### Archived history

The Wayback Machine's earliest capture of the current plans page is 2026-05-02. Its OSS row then reads
Files/review `150`, PR `2`, IDE `2`, CLI `2`, Chat `25`, with no star wording. The 2026-06-13 capture moves
the OSS row to PR `1-10` with one tooltip ("OSS PR review rate limits vary by project community and
popularity."), IDE `1`, CLI `3`, Files/review `150`, Chat `25`, and lists `Pro+` rather than Team. The
2026-09-09 snapshot introduces the current table: the "star count" PR tooltip, the "OSS PR review file
limits vary by project community and popularity." tooltip on a `100-300` Files/review cell, the Team row,
and the grandfathering footnote, with OSS `1-10`, IDE `1`, CLI `3`, Files/review `100-300`, Chat `25`. The
2026-10-24 snapshot matches it. Earlier pricing captures (2024-2025) have no open-source section at all. The OSS page
captures (2026-03 through 2026-12) never state a threshold.

## Empirical check: what CodeRabbit's own comments report

CodeRabbit's PR summary comment can include a line such as
`**Included review availability:** Your plan provides up to 10 included reviews per hour; 7 remain after this review.`
That line states the applied cap, but it is rendered only for some runs/plans, so it is a sample rather than
a published rule.

Samples where the line appeared (11 Dec 2026):

| Repository | Stars | Plan in the comment | Reported cap |
|---|---|---|---|
| `nuxt/nuxt` | 61.0k | Pro Plus | 10/hour |
| `pnpm/pnpm` | 37.2k | Pro Plus | 10/hour |
| `mswjs/msw` | 18.4k | Advanced (trial) | 10/hour |
| `eslint/eslint` | 27.7k | Team (seat plan) | 8/hour |
| `armbian/build` | 5.6k | Advanced (trial) | 8/hour (adaptive refill) |

The observed caps line up with the plan named in each comment: the 8/hour values are the Team plan's
standard rate and Advanced's adaptive refill band, and the two "Pro Plus" comments reported 10/hour, at 37k
and 61k stars. "Pro Plus" is not by itself an OSS identification - a paid `Pro+` account grandfathered into
Team keeps the same 10/hour - and the comments name the account's plan, not the repository's public/private
status. These are public repositories' pull requests, and the CodeRabbit summary comment that carries the
sample line opened "Thanks for using CodeRabbit! It's free for OSS" (the `nuxt/nuxt` #37514 comment), but the
samples do not prove which subscription each account holds. They therefore do not establish an OSS
star-to-cap mapping, and they do not contradict the documented statement that the OSS PR rate varies with
repository star count. Every reported configuration sat at 10/hour (the OSS band's documented maximum) or
8/hour, so no sample shows the lower part of the 1-10 OSS band.

## Practical answer

There is no table to look up. The documented envelope for a public repository is:

- **PR reviews:** between 1 and 10 per developer per hour, per repository, rolling.
- **Files per review:** between 100 and 300, after path filters; more than 500 selected files is skipped.
- **IDE:** 1/hour; **CLI:** 3/hour; **PR chat:** 25/hour.
- **Under 10 stars:** reviews may need a manual trigger.

This repository's applied allowance is **2 reviews per PR author per hour** (observed 23 Dec 2026),
within that band; `scripts/devtool.sh coderabbit-allowance` and `scripts/devtool.sh request-coderabbit` enforce, and
`scripts/devtool.sh request-coderabbit-review` schedules, against the two-slot rolling window. On 29 Dec 2026 the
developer was observed to be the PR author, not the requester: a trigger on #1566 (author `Beehtrix`)
charged Beehtrix's pool and left `neurolabs`'s own review at `1 remain`; a trigger invalidated by a head move
spent no slot (two #1566 requests produced one review, leaving `1 remain`), while a request whose review had
not landed yet counted as pending until a move or no-review notice cleared it. The allowance anchors a
charged trigger at the matching CodeRabbit check run's `started_at` (falling back to the trigger time) and
looks back 24 hours for delayed starts.

To learn a specific repository's applied cap, read the "Included review availability" line in its CodeRabbit
summary comment, or the plan/usage view in the CodeRabbit app. Anything claiming a concrete star table (for
example "100 stars = 5/hour") is unsourced.

## Related

- `guides/ai-code-review.md` - this repo's CodeRabbit configuration and the reasons `max_security_risk` is
  unset. Note that the OSS page advertises "Security reviews on pull requests by default", while
  `max_security_risk` still requires a Security Architecture Review, documented as Advanced-and-above only;
  the two are different capabilities.
