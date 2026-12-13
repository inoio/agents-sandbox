---
description: 'Verification of Greptile''s open-source program terms (reported 300→100 credits/month) and a survey of AI code-review alternatives that give free or subsidized support to open source projects.'
read_if: 'Evaluating Greptile''s open-source program, its credit change, or AI code-review alternatives for this repo''s PR review; comparing CodeRabbit vs Greptile; or replacing/adding a reviewer bot.'
---

# Greptile's open-source program and alternatives

Research note, compiled 29 Nov 2026. This repo runs two hosted AI reviewers as peers: Greptile, which comments
on pull requests as `greptile-apps[bot]`, and CodeRabbit via `.coderabbit.yaml` (adopted alongside Greptile -
see `guides/ai-code-review.md`), so a change to either vendor's free open-source terms is material here. The
maintainer-run `.agents/skills/correctness-review/` skill is a separate local review: it dispatches a
`reviewer-large` subagent, does not post to GitHub, and does not run Greptile.

## Verification of the Greptile claim

**Verdict: the "300 → 100 credits/month" framing is not supported by any Greptile primary
source.** Greptile runs an open-source program, but no page — pricing, open-source landing,
application, changelog, docs, blog, `llms.txt`, or the machine-readable `.md` endpoints — describes
it as a per-month credit allowance, and neither "300" nor "100" credits/month appears. The program
was historically advertised as "100% off" and is now "free code reviews" with no published credit
cap.

### What the primary sources say (fetched 29 Nov 2026)

- `greptile.com/open-source`: "Free code review for open source software… Greptile supports OSS
  projects with free code reviews." FAQ: "Is Greptile free for open-source projects? Yes." No figure.
- `greptile.com/pricing/open-source`: "Free AI code reviews for open source. Public GitHub or GitLab
  projects with an OSI-approved license qualify… Projects with 50+ stars are approved automatically."
- `greptile.com/pricing`: "[ OPEN SOURCE ] Free for OSS projects. Greptile is free for qualified
  non-commercial projects with an OSI-approved license."
- `greptile.com/docs/account/billing-seats` defines what a **paid** credit buys (Base 1, Plus 3,
  Apex 10, TREX 3) and Starter's 50/month, but says nothing about an OSS allowance.
- `greptile.com/changelog`: no Open Source program or billing entry in Nov 2026.

### Current OSS terms

- **Cost:** free ("100% off"); no monthly credit cap published.
- **Eligibility:** public GitHub/GitLab repo; OSI-approved license; at least 50 stars (auto-approved
  at 50+); a community project that is not part of a commercial product; applicant is the repo
  owner/admin.
- **Included:** all features — AI code reviews, Plus and Apex reviews, and TREX runtime testing
  (Apex is 10 credits on paid plans).
- **Apply:** `greptile.com/pricing/open-source`.

### Historical wording (Wayback Machine)

| Snapshot | URL | OSS wording | Credit figure |
|---|---|---|---|
| 2025-06-21 | `web.archive.org/web/20250621170233/https://www.greptile.com/pricing` | "100% off for Open Source" | none |
| 2025-10-21 | `.../20251021183941/.../pricing` | "100% off for Open Source" | none |
| 2025-12-20 | `.../20251220052513/.../pricing` | "100% off for Open Source" | none |
| 2026-04-27 | `.../20260427051039/.../pricing` | "Open source & startup discounts available" | none |
| 2026-05-22 | `.../20260522102515/.../pricing` | "Free for OSS projects … MIT, Apache, or GPL licenses" | none |
| 2026-06-28 | `.../20260628003937/.../pricing` | "Free for OSS projects … MIT or Apache licenses" | none |
| 2026-10-21 | `.../20261021201458/.../pricing` | "Free for OSS projects … an OSI-approved license" | none |
| 2026-11-14 | `.../20261114082820/.../open-source` | "Free code review for open source software" | none |

The published 2025→2026 change was in **license eligibility wording**, not a credit allowance. The
full-history pricing snapshots contain zero occurrences of "credit" for OSS.

### What actually changed in late 2026

- **OSS landing page redesign (~9 Nov 2026)** — headline unchanged: "Free AI code reviews" (logged by
  OpenPerks, `openperks.fru.dev/llms-full.txt`).
- **Pro pricing restructure (late Oct 2026)** — Pro dropped its $30/active-developer seat for pooled
  prepaid $1 credits; the startup offer moved from "50% off" to 500 free credits/month. Paid plan, not OSS.
- **Startup discount headcount cap (24 Nov 2026)** — added "20 or fewer employees"; 500 credits/month
  unchanged. Startup program, not OSS.

### Where "300" and "100" plausibly came from

Third-party *paid-plan* arithmetic, not the OSS program: Pro reviews at $1/credit ("100 reviews =
$100–$1,000"), a competitor's "100/200/300 credit" tiers, and Starter's "50 credits/month."

### Uncertain / caveats

- **Dashboard internals are not public.** An approved account could in principle show an allowance not
  published on the web; no public source confirms one, and the independent tracker
  `mvalentsev.github.io` (checked 23 Nov 2026) records the OSS allowance as "not published." If your
  Greptile dashboard shows "100 credits," that number is account-level, not the public program terms —
  check the dashboard and Greptile support directly.
- Pre-14-Nov `/open-source` archive snapshots are client-rendered shells, so an early figure on that
  one page cannot be fully excluded from the archive alone. The server-rendered pricing page never
  used a credit number for OSS.
- Community leads (not confirmation): r/codereview "unexpected $30 OSS billing" (Aug 2026), "Greptile -
  Buyer beware" (Oct 2026), and the Apr 2026 "Greptile's New Pricing Is Predatory" site/HN thread
  describe OSS users being moved onto **paid Pro billing** and a new 50-star requirement — a different
  issue from a 300→100 credit cut.
- No statement from Greptile addresses a 300→100 figure specifically; it is absent from their
  materials rather than contradicted by name.

## Alternatives for open source projects

## Method

Each claim below is tied to a vendor-owned page (pricing, docs, OSS-program page, or GitHub
Marketplace listing) retrieved 29 Nov 2026; secondary trackers are used only where a vendor page is
silent or contradictory. Unconfirmed items are marked **UNCONFIRMED**; stale pages are marked
**STALE**.

"Free for OSS" means three different things in this market, and they are not interchangeable:

- a genuine standing free plan for public repos (CodeRabbit, Sourcery, SonarQube, Codacy, DeepSource);
- an application-gated grant of top-tier features (Greptile, Qodo, Macroscope, Anthropic, OpenAI);
- a free *maintainer tool subscription* that is not itself a PR bot (Copilot Pro, Claude, Codex).

## Comparison

| Rank | Product | Free OSS offer | Meter / limits | Eligibility | Git hosts | Self-host / OSS |
|---|---|---|---|---|---|---|
| 1 | **CodeRabbit** | Full Team-tier features, unlimited public repos, forever | 1–10 PR reviews/dev/hour by star count; 100–300 files/review; chat 25/hr; <10-star repos need manual trigger | Public repo + GitHub/GitLab sign-in; no application | GitHub, GitLab, Bitbucket, Azure DevOps | Enterprise only |
| 2 | **Greptile** | All features free (Base/Plus/Apex + TREX runtime testing) | No published cap | Public GH/GL, 50+ stars, OSI license, non-commercial; application | GitHub, GitLab | Enterprise only |
| 3 | **Sourcery** | Full review on public repos, free forever | 150k diff-chars/PR; 250k/dev/7 days | Public repo, GH/GitLab; no application | GitHub, GitLab | Enterprise only |
| 4 | **Qodo (Code Review)** | Review + summaries + `/ask`, free (with Google) | No published quota — **UNCONFIRMED** | Public GitHub, 200+ stars, active; Marketplace install | GitHub only (free tier) | No (PR-Agent is the OSS route) |
| 5 | **SonarQube Cloud (OSS plan)** | Pro features + Gitar AI Code Review for OSS | Unlimited public analysis | Public OSI-licensed repo | GitHub, GitLab, Bitbucket, Azure DevOps | Community Build free (no AI CodeFix) |
| 6 | **DeepSource** | Open Source plan: unlimited public repos, 1,000 PR reviews/mo | AI Review is pay-as-you-go | Public repo | GitHub, GitLab, Bitbucket, Azure DevOps | Enterprise (BYOK) |
| 7 | **Codacy** | "Free forever for open-source projects" incl. AI Reviewer + merge gates | Allowance not published — **UNCONFIRMED** | Public repo; sign in | GitHub, GitLab, Bitbucket (cloud) | No |
| 8 | **Macroscope** | Free credits for qualified non-commercial OSS | Application-gated; Budget ~$0.025/KB | OSI license, non-commercial; application | GitHub only | Engine AGPL-3.0 (Enterprise) |
| 9 | **HeyDeer** | Public repos free up to fair use, no application | "Fair use" undefined — **UNCONFIRMED** | Public GitHub repo; sign in | GitHub only | No |
| — | **PR-Agent** | Fully free, self-hosted | None in software; pay model provider | Anyone | GitHub, GitLab, Bitbucket, Azure DevOps, Gitea | **Yes (MIT)** |
| — | **Kodus** | Community edition free forever, self-host or cloud, BYOK | ≤10 Kody Rules, 3 plugins; no PR cap | Anyone | GitHub, GitLab, Bitbucket, Azure DevOps, Forgejo/Gitea | **Yes (AGPLv3 core)** |
| — | **repowise** | Free deterministic Signals on every public repo, no application | Signals free; AI review paid (~$0.05–$0.15/PR) | Public repo, auto | GitHub | Engine AGPL-3.0 |
| — | **reviewdog / Danger** | Free | N/A — not AI | Anyone | Most forges | **Yes (MIT)** |
| 13 | **GitHub Copilot code review** | Free Copilot Pro for eligible maintainers | Reviews draw AI credits | Maintainer of "popular" repo (no published threshold) | GitHub | No |
| 14 | **GitHub CodeQL / GHAS** | Code scanning, secret scanning, dependency review, Copilot Autofix free on public repos | CodeQL free on public; AI Scan/Autofix use AI credits | Public repo, auto | GitHub | CodeQL CLI free on public repos |

### 1. CodeRabbit — best all-round OSS support

- URL: https://www.coderabbit.ai/oss · https://docs.coderabbit.ai/management/plans
- Offer: "Unlimited public repositories, no credit card required. Open-source projects receive Team
  features with no paid subscription required." Team is normally $48/dev/mo annually.
- Rate limits: OSS PR reviews are 1–10 per developer per hour depending on repo star count, 100–300
  files per review, 25 chat messages/hour. "Public repositories with less than 10 stars, CodeRabbit
  requires reviews to be triggered manually." OSS limits are scoped per repository, unlike paid.
- Eligibility: sign up with GitHub/GitLab and install on a public repo; no application, no star floor.
- Limitations: the hourly star-scaled throttle is the main constraint. Self-hosting only on Enterprise.
- Vendor claims: "$10.0M committed," "2.6M+ OSS PRs reviewed since Mar 2026."

### 2. Greptile — most generous feature grant, but gated

- URL: https://www.greptile.com/open-source · https://www.greptile.com/pricing
- Offer: "Greptile provides free AI code reviews for eligible non-commercial open-source projects,"
  and the grant is all features: "Qualifying repos receive free access to all Greptile features,
  including AI code reviews, Plus and Apex reviews, and TREX runtime testing." Apex normally costs 10
  credits ($10) each on Pro.
- Eligibility: "Public GitHub or GitLab repositories with at least 50 stars and an OSI-approved
  license can qualify. The repository must be a community project that is not part of a commercial
  product." Application at greptile.com/pricing/open-source; secondary trackers report 50+ stars are
  auto-approved.
- Limitations: 50-star floor + OSI license + non-commercial test. Closed-source; self-host Enterprise-only.

### 3. Sourcery — free forever, no application

- URL: https://sourcery.ai/pricing · https://docs.sourcery.ai/admin/plans
- Offer: "Sourcery is fully free to use on open source projects… works right away when working on a
  project that lives in a public repo." The Open Source plan lists the full review product.
- Meter: 150,000 diff characters per PR; 250,000 per developer per rolling 7 days. Exceeding just
  skips the review — "A rate limit never blocks a merge."
- Eligibility: public repo, GitHub/GitLab, no application. Used by Red Hat, the Linux Foundation, Poetry.

### 4. Qodo (Code Review) for Open Source

- URL: https://docs.qodo.ai/open-source-program · https://www.qodo.ai/solutions/open-source
- Offer: "Free AI-powered code review for eligible public open-source repositories on GitHub," with
  Google. Includes reviews, PR summaries, `/ask`. Rules and PR History are paid-only.
- Eligibility: public GitHub repo with 200+ stars (or an org repo with 200+), actively maintained.
- Limitations: highest star barrier in the field; GitHub only on the free tier; no published quota.

### 5. SonarQube Cloud (OSS plan)

- URL: https://www.sonarsource.com/plans-and-pricing · https://docs.sonarsource.com/sonarqube-cloud/administering-sonarcloud/managing-subscription/subscription-plans
- Offer: public OSI-licensed repos get SonarQube for OSS and Gitar AI Code Review for OSS "with the
  same features as the paid Pro plan"; unlimited public repos, branch and PR analysis.
- Limitation: primarily deterministic SAST/quality; the Gitar AI reviewer narrows the gap to LLM reviewers.
- Vendor announcement of the free OSS plan: 27 Jan 2026.

### 6. DeepSource

- URL: https://deepsource.com/pricing · https://docs.deepsource.com/docs/platform/reference/billing
- Offer: "Open Source — Free for all public repositories": unlimited public repos and members, 1,000 PR
  reviews/month, 1,000 formatter runs/month, 5,000+ rules. **AI Review and Autofix are pay-as-you-go.**
- Note: acquired by Harness 9 Sep 2026.

### 7. Codacy

- URL: https://www.codacy.com/pricing · https://www.codacy.com/ai-reviewer
- Offer: "Free forever for open-source projects," including AI Reviewer and merge gates, 49 languages.
- Limitation: no published numerical allowance — **UNCONFIRMED**. AI Reviewer skips PRs above "270,000
  tokens or a 1 MB diff."

### 8. Macroscope

- URL: https://macroscope.com/open-source · https://docs.macroscope.com/pricing
- Offer: "free Macroscope credits for qualified non-commercial open source projects," starting on
  Budget mode. Application + discretionary cap; GitHub only.

### 9. HeyDeer (2026 entrant)

- URL: https://heydeer.ai/pricing · https://heydeer.ai/docs/plans
- Offer: public repos reviewed "free up to a fair-use limit," no application; free plan 1,000 credits
  first month, 300/month after. Only GitHub. "Fair-use" ceiling undefined — **UNCONFIRMED**. Precision
  claims are self-published.

### Stale or defunct — do not rely on without direct confirmation

- **Korbit** (https://www.korbit.ai/pricing) displays "Korbit Max is free for all open source
  repositories," but Boost Security acquired Korbit on 6 May 2026 and by 11 Nov 2026 the signup/docs
  hosts did not resolve. **STALE.**
- **Bito** (bito.ai blog posts, Oct 2024 / updated Aug 2025) advertised a free AI Code Review Agent for
  OSS, extendable by emailing support; its current top-level pricing page headlines a different product
  ("Governor"). Effectively **UNCONFIRMED** as of Nov 2026.
- **Codiga** shut down May 2023 (acquired by Datadog); the analyzer lives on as
  `datadog-static-analyzer`.
- **Sweep** (the issue-to-PR bot) was deprecated; `sweep.dev` stopped resolving in autumn 2026.

### Self-hostable / open-source (unlimited free, bring your own model)

- **PR-Agent** — https://github.com/The-PR-Agent/pr-agent. MIT-licensed, community-owned after Qodo
  donated it. Commands `/describe`, `/review`, `/improve`, `/ask`; many git hosts; runs as GitHub Action,
  CLI, Docker, or webhook. You pay only your model provider. License history is muddled across pages —
  verify the repo's `LICENSE` before deploying.
- **Kodus** — https://kodus.io/pricing. AGPL core, "the open source alternative to CodeRabbit."
  Community plan free forever, self-host or cloud, BYOK, unlimited PRs; ≤10 Kody Rules, 3 plugins.
- **repowise** — https://repowise.dev/bot. Free deterministic "Signals" checks on every public repo,
  no account, no PR cap; the AI review is paid.
- **reviewdog** (MIT) and **Danger** — not AI; post linter/tool output on changed lines. Pair with an AI
  reviewer to keep deterministic checks off the token budget.
- **Qlty** (https://qlty.sh/pricing) — free plan 1,000 analysis minutes/month, 100 AI autofixes/month,
  free for community OSS. **CodeScene** (https://codescene.com/product/codescene-for-open-source) — free
  Community Edition for public repos.

### Adjacent maintainer programs (tool subscriptions, not repo bots)

- **Claude for Open Source** (Anthropic) — https://claude.com/contact-sales/claude-for-oss. "6 months of
  Claude Ultra" for maintainers meeting one of several thresholds; capped at 10,000 recipients; application.
- **Codex for Open Source** (OpenAI) — https://developers.openai.com/community/codex-for-oss. "Six months
  of ChatGPT Pro with Codex," API credits for review/maintainer automation, conditional Codex Security.
- **Anthropic OSS vuln scanning** (Oct 2026) — free periodic security scans + model-written reports, by
  application.

## CodeRabbit vs Greptile (head-to-head)

Compiled 29 Nov 2026 from the sources above plus independent comparison/benchmark coverage. Treat
every vendor benchmark as directional — each vendor runs its own and comes out on top.

### Review approach

- **CodeRabbit:** diff + PR walkthrough with 40+ bundled linters/SAST, repo instructions, and PR
  history; broad and configurable per repo. Issue planner (Linear/Jira/GitHub/GitLab), triage, test
  generation, pre-merge checks on higher tiers.
- **Greptile:** indexes the whole repository into a semantic graph and reviews each PR with full
  architectural context, plus multi-hop investigation (traces callers, shared modules, git history —
  v4, Mar 2026). Adds Apex/Plus depth tiers and TREX runtime testing, and routes agent-authored PRs to
  a different model ("model inversion"). Strongest on bugs that span files (callers, internal APIs).

### Open-source program (most relevant here)

| | CodeRabbit | Greptile |
|---|---|---|
| Cost | Free, full Team-tier features | Free, all features (incl. Apex + TREX) |
| Barrier | None — no application, no star floor | 50+ stars (auto-approved), OSI license, non-commercial, application |
| Public repos | Unlimited | Qualifying repos |
| Limits | 1–10 reviews/dev/hr scaled by stars; 100–300 files/review; <10-star repos trigger manually | No published cap |
| Git hosts | GitHub, GitLab, Bitbucket, Azure DevOps | GitHub, GitLab |

For this repo, CodeRabbit's OSS offer has no gate; Greptile's needs 50 OSI stars. Both are in use here as
peers: Greptile as the hosted PR reviewer (`greptile-apps[bot]`), CodeRabbit via `.coderabbit.yaml` - see
`guides/ai-code-review.md`. Separately, the `.agents/skills/correctness-review/` skill is a maintainer-run local
correctness review that dispatches `reviewer-large`; it neither posts to GitHub nor runs Greptile.

### Paid pricing

- **CodeRabbit** — per developer per month, seat-based: Essentials **$24 annual / $30 monthly**
  (5 reviews/dev/hr, ≤150 files), Team **$48 annual / $60 monthly** (8/hr, 300 files, triage + test
  gen). Past the hourly limit, optional usage-based reviews at **$0.25 per reviewed file**, with a
  monthly cap.
- **Greptile** — restructured late Oct 2026 away from seats to **prepaid credits at $1 each, no seat
  fees**; Base **1**, Plus **3**, Apex **10**, TREX run **3** credits. Free Starter: 1 active dev,
  50 credits/month, unlimited repos. Startup: 500 credits/month for 6 months (pre-Series A, <$2M
  revenue, ≤20 employees as of 24 Nov 2026).
- **Break-even:** at ~$1/standard review, Greptile undercuts a CodeRabbit seat for a developer opening
  fewer than ~24 PRs/month; heavy authors tip back to the seat model. One Apex review ≈ ten Base
  reviews ≈ two months of a CodeRabbit Team seat (annual). *(Whether Greptile's credits pool
  org-wide or are charged per PR author is reported inconsistently — treat as **UNCONFIRMED**.)*

### Accuracy and noise

The single most-cited independent tracker is **Martian's Code Review Bench**, and it puts them in a
near-tie: Greptile **61.9% F1** vs CodeRabbit **61.8%** (online, last-month view, checked 4 Oct 2026;
offline **51.2% vs 51.1%**). Vendor and other benchmarks diverge sharply:

| Source | Finding | Nature |
|---|---|---|
| Martian (online) | Greptile 61.9% F1 vs CodeRabbit 61.8% | Independent tracker; near-tie |
| Greptile's own bench (50 OSS PRs) | Greptile 82% catch vs CodeRabbit 44% | Vendor |
| Macroscope bench (118 bugs) | CodeRabbit 45.8% vs Greptile 23.6% (Greptile scored on only 72 bugs) | Vendor |
| Augment / Martian launch (Mar 2026) | CodeRabbit #1 F1 ~51%, precision ~49%, recall ~54 | Directional (vendor label) |
| Panto.ai comparison | Greptile ~11 false positives/run vs CodeRabbit ~2 | Third-party; benchmark-dependent |

The recurring, cross-source themes are consistent even where the numbers are not: **Greptile finds
more cross-file bugs but is noisier; CodeRabbit is lower-recall and much lower-noise.** Some runs show
Greptile as high-precision, so treat any single FP number as benchmark- and language-dependent. No
universally trusted independent benchmark exists yet.

### Pick by fit

- **CodeRabbit** — multi-forge teams (four git hosts), predictable per-developer cost, low noise/signal
  discipline, broad linter coverage, and the easiest free OSS entry. Best default.
- **Greptile** — large or legacy codebases where cross-file/cross-service bugs hide in the connections,
  usage-based billing where seats overcharge (uneven review distribution, few-PR developers), and where
  its all-features-free OSS grant applies (50+ OSI stars).

## Recommendation

For a repo that wants maximum free coverage without sending code anywhere unusual:

- **CodeRabbit** (breadth, no barrier) and **Greptile** (cross-file depth, 50+ OSI stars) are both in use
  in this repo as peers; see `guides/ai-code-review.md`. **Sourcery** remains an option as a third,
  no-barrier reviewer.
- Add free deterministic security gates: **SonarQube Cloud OSS** and/or **CodeQL/GHAS** on public repos,
  plus **repowise Signals**.
- If the project must keep code in-house: **PR-Agent** or **Kodus** + **reviewdog**.
- Apply separately to **Claude for Open Source** and **Codex for Open Source**.

## Caveats

- Vendor pricing changed repeatedly through 2026; re-read each page before committing.
- Unpublished numbers: Codacy OSS AI allowance, HeyDeer "fair use," Qodo OSS quota, Copilot's "popular"
  threshold.
- Vendor benchmarks (HeyDeer precision, Macroscope ranking) are self-published.
- Quality was not independently tested here; this ranks access terms and documented capability, not
  measured output.
