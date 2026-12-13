---
description: Design review of learn mode and its strict config-transfer boundary, prompted by the two parallel implementations (#1173 and #1174 of #1151) - value decomposition, package map, essential vs accidental complexity, a modularization plan, and simpler ways to deliver the same user outcome.
read_if: Planning learn mode's next increment or the 0.9.0-beta scope; deciding between #1173 and #1174; touching `internal/sandbox/readback`, `analyser`, `learn`, `firstrun` seed, `channel`, `configmerge`, `modelsdev`, `keypattern`, or `learnpatterns`; or asking why learn mode is large, single-harness, or gated.
---

# Learn mode: architecture and simplification review

Reviewed 2026-12-13 against `main` (`4b90c537`), PR #1173 (`a4aad5d9`, seed only), and PR #1174
(`ce6ffe16`, seed + write-back). The two PRs implement the same design from different directions; their
disagreement is a symptom of the design's size, not of either implementation's quality.

## The short answer

Learn mode's **core is sound and delivers real value**: a terminating proxy plus a home read-back produce
facts no curated provider table can, the applier's never-widen and secret-binding rules are careful, and
`config harden` is useful on its own. That core hides its complexity behind small interfaces
(`channel.Start`/`Stop`, `readback.Read`, `analyser.Apply`) and is the part worth keeping.

The **strict config-transfer boundary is over-scoped**. It replaces a 1.3k-line heuristic with roughly 5.6k
production lines, a 17.5k-line pinned catalogue, a ~1.3k-line policy per harness, a four-stage write-back
pipeline, and a global state-schema bump, to deliver automatic transfer for **one harness** while the
per-candidate confirmation that justifies the strictness is still deferred. Its user-visible payoff
is the smallest of learn mode's five proposal types, and 1174 *removes* the working transfer that the other
harnesses have today.

The implementation is careful; the design is not proportional. The right next move is to split the feature
gate (observation/analysis vs automatic config transfer), shrink the strict core before adding harnesses, and
decide whether the host seed needs per-key pre-authorization at all.

## 1. What learn mode actually offers

Ranked by delivered value per unit of cost, from the code and the journeys:

| Offer | Automation | Who benefits | Depends on strict transfer? |
|---|---|---|---|
| Static secret lifted out of the sandbox home into `env.secret.yaml`, replaced by a placeholder | Automatic finding; one accept | All harnesses with a read-back | No |
| Exposed API key moved out of a harness login store (codex `auth.json`, claude-code `primaryApiKey`) | One finding | codex, claude-code | No |
| `config harden` C1-C7 (secret scope, file mode, wildcard egress, committed secret, inline key) | Per-finding; no VM, no gate | All | No |
| Per-agent egress lock from observed destinations, plus `intercept-tls` | One accept; recreate | All observed sessions | No |
| Managed agent-config copy-back (seed and write-back) | Automatic per file | opencode2 only on #1174 | Yes |

The first three are harness- or config-generic and already work on `main`; the fourth is the observation
channel's unique product. The fifth is the only one governed by the reviewed per-key policy, and it is the
one that consumes most of the new code.

## 2. Where the code is

Production/test lines (hand-written; the 17,486-line `internal/modelsdev/data/catalogue.json` is excluded):

| Package | `main` prod/test | #1174 prod/test | Responsibility |
|---|---:|---:|---|
| `internal/sandbox/channel` | 2,123 / 5,590 | 2,123 / 5,590 | Terminating proxy, attribution, capture store |
| `internal/sandbox/readback` | 3,272 / 6,174 | 6,605 / 8,578 | Home facts **and** transfer authorization/transformation |
| `internal/sandbox/analyser` | 4,060 / 9,197 | 4,963 / 9,616 | Findings **and** the write applier |
| `internal/sandbox/learn` | 1,191 / 3,097 | 1,489 / 3,451 | Session lifecycle, owner lock, prompts, replay |
| `internal/firstrun` | 1,307 / 3,342 | 1,921 / 3,698 | First-run menu and host seed (now a second transfer engine) |
| `internal/keypattern` | - | 226 / 212 | User path-pattern DSL |
| `internal/learnpatterns` | - | 386 / 316 | `learn.safe-key-patterns` scope reader |
| `internal/modelsdev` | - | 369 / 544 | Pinned provider/model catalogue plus generator (and JSON) |
| **Learn-specific total** | **11,953 / 27,400** | **18,082 / 32,005** | |

That is **+51% production code and +4.6k test lines** before counting the catalogue. Most of the delta is
strict transfer:

- walker/policy/credentials/refusals/baseline `readback` ≈ 3.6k lines;
- write-back comparison + analyser strict path ≈ 1.7k;
- `configmerge` ownership, `reprovision` managed layers, `envsecret` declared vars ≈ 0.4k;
- support packages/catalogue/generator ≈ 1.0k.

The heuristic it replaces was about 1.3k lines (`sanitize.go` + `secretshape.go`; the latter survives in
reduced form for shape rules).

Package dependencies show the same drift:

- `analyser` imports 21 internal packages, including both fact sources, the write stack, project trust,
  viper and the CLI's config layer. It is the hub, and finding production and file application share it.
- `readback` imports `reprovision` and `state`/`volume`: the read-only fact reader depends on the writer and
  on runtime volume lookup (for one predicate and `HomeVolumePath`).
- `firstrun` and `analyser` each hardcode opencode2's three unit file names, while `TransferPolicy.FileSupported`
  already owns half of that fact.
- `state` mirrors `readback.ManifestEntry` as `state.LearnManifestEntry` to avoid an import cycle, and
  `learn` owns both converters.

The layering itself is acyclic and sensible: facts → findings → apply, with `learn` orchestrating and
`firstrun` onboarding. The problem is breadth and mislabeling, not tangled dependencies.

## 3. Is it implemented reasonably?

Yes, in the small. The code states contracts in comments, tests are dense (≈2.3x production), the
observation channel has a genuinely deep interface (`Start`/`Stop`/`Save`), the secret writer never persists
a value, and both PRs went through adversarial review and mutation sweeps. The strict walker is a single
`Transfer(request) result` seam used by both entry points, which is the right shape.

No, in the large:

- **One `Write` type with ten mutually exclusive optional fields** (`ConfigKey`, `ConfigValue`, `Remove`,
  `Secret`, `FileMode`, `ManagedConfig`, `HomeFile`, `Text`, `LoginHosts`, `AddEntries`, `InheritedEntries`,
  `Reference`, `Target`) and a fan of `plan*`/`execute*` functions. The applier plans every finding twice
  (once to prompt, once under the lock) and is 1,462 lines. This is a shape problem independent of the
  security rules.
- **A 9-method `TransferPolicy` interface** mixing three concerns: authorization (`Decides*`), write-back
  diffing (`Compare`, `Consent`, `SpellingPairs`), and diagnostics (`StaticSegment`). A seed-only policy
  must implement all of it.
- **The "table" is a call graph**: 72 functions, 49 `len(path) ==` checks, 15 path-position switches, and six
  independent traversals (`Decides`, `StaticSegment`, `Compare`, `Consent`, `opencode2Spelling`,
  `SpellingHolders`) that must be kept in sync by hand. Only ~90 lines are literal data.
- **The same three unit names, path encoder, member lookup and blocking-refusal filter are re-implemented in
  two to four packages**, with comments promising they match. Some already do not (the compaction spelling
  pair is missed by the cross-file scan).
- **The seed transaction is not atomic and neither PR fixes it cleanly**: #1174 installs a unit member by
  member and continues after a failure; #1173 rolls back with snapshots and reports what it could not undo,
  which is more correct but adds a second failure path. Review load concentrates here.
- **Spec and user docs have become change logs**: the learn spec is ~1.8k lines and the user page ~300,
  including the config-transfer contract's history, acceptance criteria, deferred items and 16 refusal codes.
  The implemented contract is hard to extract.

### What is genuinely reasonable

- The fact/transform split: `readback.Read` hides `os.Root` confinement, caps, SQLite probes and glob bounds
  behind one call; `channel` hides TLS termination, SNI leaves, tunnel attribution and upgrade relays.
- The never-widen network diff, additive allow-list resolution under the slug lock, login-host carry, decline
  memory by canonical evidence hash, and the owner flock are careful and well-tested.
- `configmerge.BuildLayers`/`Ownership` is a compact deep module; the managed-effect comparison over it is
  the right idea for "write only the delta".
- The write-back's individual consent for new providers/keys is a real control, and it is correctly immune
  to `Save all`.

## 4. Where the complexity lies

### Essential

- Reading an agent-controlled home safely: three credential shapes per harness, login stores as files or
  directories, SQLite WAL, caps, symlink/FIFO containment, unreadable sentinels.
- Terminating TLS and attributing a credential to a host and header without recording values; tunnel
  naming by gopsession; handshake-failure attribution; upgrade relays; bounded diagnostics.
- Scope precedence and binding compatibility: existing declaration reuse, host/header scope, project
  shadowing, activation guard, no-raw-sibling refusal.
- Crash-consistency of multi-file writes and locks, and ownership of the after-run.
- The seed/write-back trust difference: the host file is the user's; the guest file may be prompt-injected.

### Accidental or overbuilt

- Pre-authorizing every ordinary config key for a harness (the 1.3k-line policy, six traversals) rather than
  authorizing the security-relevant surfaces and reviewing the rest.
- Validating **model ids and API paths** against a full models.dev snapshot. Model ids are identifiers, not
  a security boundary; the provider→npm package mapping is the security-relevant part, and the API-path
  allowlist is a weak proxy for "in domain". ~92% of the catalogue is incidental.
- A segment-wildcard/camelCase-normalizing pattern DSL for the user tier, with identity-vs-normalization
  bypasses (`srv` matching `srv-other`, case-folded siblings).
- The `Write` union and double planning in the applier.
- Two implementations of the same merge decision (`configmerge.deepMerge` and `recordOwnership`), and four
  copies of path/member helpers.
- The global `HomeStateSchema` 6→7 bump for a gated feature's baseline: any user of the release, including
  one who never enables learn mode, gets a state document an older launcher refuses.
- The refusal taxonomy (16 reasons, rank map, meaning switch, advice switch) is four structures to update
  per new code, for a path most users never reach.

## 5. Can it deliver the intended value?

The intended promise is: *set the agent up in the sandbox, use it, and the launcher proposes what it needed;
you declare nothing.*

- **Observation and secrets: yes.** The proxy and read-back are implemented and exercised by real-VM
  journeys. A static key a user types inside the VM is lifted out; an exposed login key is moved; the
  network lock is derived from observed destinations. This is the differentiator and it does not depend on
  strict transfer.
- **Config transfer: only partly.** On #1174 automatic transfer exists for opencode2 only. `mcp.*` entries
  and `plugins` are explicitly unreviewed, so a typical real config with an MCP server **refuses whole**
  unless the user declares each path. The Task 0 record says this openly: the boundary is usable only
  together with the user-authorized tier. Every other harness reports `harness-unsupported` and transfers
  nothing automatically.
- **It refuses the most common real shape.** A literal `apiKey` on a built-in provider with no `baseURL`
  (`provider.anthropic.options.apiKey`) is refused `credential-unclassified` for `anthropic`, `openai` and
  `google` on #1174, because models.dev publishes no API host for them and #1174 has no reviewed default-host
  fallback. #1173 seeds the same document (its `modelsdev.DefaultHost` covers 11 SDKs). The user tier cannot
  admit it: the refusal is a credential refusal, not an unsupported path. Verified by driving
  `readback.Transfer` at both heads.
- **The first-run menu does not reflect that.** `HasHostSetup` only asks whether host files exist;
  `firstRunDefault` then recommends "Learn from my host setup" even when the agent has no policy and the seed
  will copy nothing. A codex user's recommended choice is a no-op seed followed by a learning session; the
  only path that still copies their config is "Configure it myself" (the raw drop-in, with its credential
  warning).
- **The flagship write-back is under-tested end-to-end.** UC1 deliberately asserts no managed config: the
  launcher provisions the stub config before `CaptureBaseline`, so the read-back never sees it change. The
  only positive write-back journey replays a session with a **synthetic empty baseline**, not a config the
  user or agent authored during the session. Unit and matrix tests cover the walker, but the product path
  "I added a provider in the VM and it was saved" has no journey.
- **The integrity guarantee is deferred.** The per-candidate confirmation that would make the policy
  meaningful on write-back is a follow-up; the contract calls the residual "known". Meanwhile `Compare`
  returns `CompareNone` for most of the table (model rows, names, cost/limit), so those paths are not even
  compared with the baseline. The current controls are: refuse unreviewed paths, hold G4 groups, and consent
  for new providers/keys.
- **The one-way door is wider than the feature.** The schema bump is stamped on every home-state write. A
  user who upgrades, never enables learn mode, then downgrades is refused. For an experimental, gated
  feature that is a poor trade.

So: the core value is delivered; the config-transfer value is narrow, single-harness, and not proven on its
main path. The approach can deliver the intended experience, but not for the audience the docs imply.

## 6. How to split and modularize

### 6.1 Feature gate: separate the mature core from config transfer

The two halves have different risk and coverage. Put automatic config transfer behind its own switch
(`experimental.learn-config-transfer`, or an opt-in on the after-run) so:

- `experimental.learn-mode` ships the observation channel, read-back, secrets, network lock and harden;
- config transfer can stay off by default while its policy coverage grows, without holding the core back;
- a user who only wants network/secrets does not get the seed refusal or the write-back machinery.

This is the highest-leverage split: it decouples the 0.9.0-beta core from the boundary that is still
single-harness. Implementation is small (two call sites: `ManagedConfigFindings` and `SeedFromHost`).

### 6.2 Package seams

```
cmd
 ├─► learn (session lifecycle, ownership, prompts, replay)
 │     └─► analysis (findings) ─┬─► readback (home facts)
 │                              ├─► channel (observation facts)
 │                              └─► transfer (authorization + transformation)
 │                                    └─► policies/opencode2 (data + predicates)
 ├─► apply (planning, locks, writes, consent)  ◄── analysis findings
 └─► firstrun (menu) ─► seed (host import) ─► transfer
```

- **Move authorization out of `readback`.** `readback` should read facts; `transfer` should own
  `Transfer`, `TransferPolicy`, the walker, credential replacement, refusals and baseline sanitization. The
  write-back comparison belongs there too (`transfer.CompareManagedEffect`). This stops the fact reader from
  growing to 6.6k lines and depending on `reprovision`/`state`/`volume`.
- **Split `analyser` into `analysis` and `apply`.** The applier already has one deep entry point
  (`Apply(findings, opts)`); making it a package stops the finding producers from importing `viperconfig`,
  `projecttrust`, `atomicwrite`, `resourceproposal` and the rest, and gives the write rules one home.
- **Split `firstrun/seed` into a subpackage** (or at least files): facts/menu vs unit classification vs
  install transaction vs declare offers. It is the hottest review area on both PRs; 1,041 lines in one file
  is where locality is lost.
- **Extract shared leaf helpers**: one key-path codec (`Encode`, `Append`, `Member`), one
  `BlockingRefusals`, one `HoldsRenewingLogin` predicate, one unit-membership source.
- **Avoid the `state`↔`readback` mirror** by moving the session manifest type into a leaf package both can
  import, or by keeping the baseline in a versioned sidecar in the learn state directory (also removes the
  global schema bump).

### 6.3 Interfaces

- **Split `TransferPolicy`** into `AuthorizationPolicy` (name, revision, files, decisions, static segments)
  and an optional `WriteBackPolicy` (compare, consent, spelling pairs). A new harness can ship seed support
  first; a seed caller cannot accidentally depend on write-back behavior.
- **Put the policy in `TransferRequest`** and delete the registry/`swapPolicyLookup` global. Policy
  resolution belongs to the caller (seed/write-back/learn), not to the walker.
- **Make the policy a row table + one walker.** A row is `{path template, type, domain, transform, compare,
  consent}`; literal segments are static, `*` is candidate-controlled; six dynamic predicates (`baseURL`,
  `npm`, model reference, family, cross-file spelling, provider-derived consent) stay named functions. The
  current `StaticSegment` already proves the template idea: its answer is determined by which path positions
  are ids. Estimate: ~500-650 lines instead of 1,288, with the existing 734-line policy test as the oracle.
- **Replace the `Write` union with typed writes** (`ConfigKeyWrite`, `SecretWrite`, `FileModeWrite`,
  `ManagedConfigWrite`, `HomeFileWrite`, `TextWrite`) and a `Plan`/`Execute` per type. The finding keeps the
  evidence and the list of writes; the applier dispatches once instead of switching on ten optional fields.

### 6.4 Data

- **Drop the model list from `modelsdev`; keep a small reviewed provider table.** The security-relevant
  fields are the provider's `npm` package and a default API host/path for built-in providers (the
  `default_hosts.go` idea, folded into the provider table). Treat model ids as bounded identifiers that may
  also be declared in the candidate. This deletes ~17k JSON lines and the generator while keeping the
  reviewed host table. Refusing a hostless literal key is **not** an acceptable replacement: it is exactly
  the shape #1174 fails on (`anthropic`/`openai`/`google`), and it is the common first-run config.
- **Reconsider the API-path allowlist.** The baseURL host is already unconstrained; the path is not the
  exfiltration boundary. Accepting a syntactically valid path without userinfo/query/fragment is simpler and
  loses little.
- **Simplify the user tier** to exact decoded paths plus an explicit subtree form, instead of segment
  wildcards with implicit camelCase normalization. Fewer bypasses, one mental model.

## 7. Can roughly the same be delivered more simply?

Yes, depending on which guarantee is non-negotiable.

### Option A - Ship the core, defer config transfer (recommended first step)

Gate config transfer separately and ship learn mode's observation/secrets/network/harden. Keep the existing
drop-in path for host config. Users still get the unique value (secret lift, lock, harden); the boundary gets
time to mature without gating the beta. Cost: no automatic config portability in the first release.
This is the smallest-risk path and needs no reversal of #849.

### Option B - Keep the strict model, shrink it

Same walker and fail-closed guarantee, but: row-table policy, optional write-back interface, no model
catalogue (a small reviewed provider/default-host table stays), shared helpers, typed writes. This is a
refactor of 1174, not a new
design; it cuts the strict core by roughly a third to a half and makes the next harness a table plus a
probe, not another 2k-line module. It still ships one harness at a time. Cost: refactor effort, no coverage
gain.

### Option C - Trust-split boundary (largest simplification, reverses one decision)

Use the **same** walker and credential handling, but authorize differently by direction:

- **Host seed:** the user chose the file, so show a whole-file diff (against the empty/managed baseline) with
  the classified credentials and proposed placeholders, and take one explicit consent. Keep the
  fail-closed shape rules (a credential-shaped value with no classification refuses) and structural
  replacement. No per-key allowlist, no catalogue.
- **Write-back:** keep the baseline, per-candidate consent, and the refusal of executable surfaces (MCP
  commands, hooks, plugins/packages, permission widening, provider npm/baseURL changes). Ordinary
  non-executable settings can be shown and consented rather than pre-authorized.

This restores the harness coverage the heuristic has today (every harness whose config the read-back already
understands), avoids the per-harness probing treadmill, and keeps the one guarantee that matters on the guest
side. It requires reversing #849's "unknown content
refuses; no treat-as-safe confirmation" decision for the host seed and landing the deferred write-back
confirmation. If the maintainer accepts that trade, this is the ~2k-line version of the feature. If not,
Option B is the honest ceiling.

### Option D - Modularize only

No behavior change: package splits, interface splits, shared helpers, catalogue trim. It makes the current
design maintainable but does not reduce its scope or its single-harness reach. This is the safe refactor to
do regardless of which option is chosen.

## 8. The two PRs

Both are careful implementations. Their comparison, as posted on the PRs, is broadly accurate:

- **#1173**: seed only (tasks 1-7), 43 files, ~7.3k non-catalogue additions, CI essentially green
  (`codecov/patch` is the outlier at the inspected head), 18 commits, smaller seed code, keeps the heuristic
  for non-policy harnesses, prompts before the lock and revalidates under it, installs the unit whole-or-none
  (with a persisted pattern write and a crash window of its own). 23 commits behind main; does not satisfy
  #1151's both-entry-points acceptance.
- **#1174**: tasks 0-10, 119 files, ~18.4k non-catalogue additions, 46 commits, current with main, adds
  write-back, retires the heuristic, adds journeys/docs; red CI at head (lint, deadcode, hermetic, changelog,
  codecov; mutation hits its 90-minute timeout, which is not a gate); 45 review threads; one harness.

The differing assessments are both right on their axis: #1173 is the better **seed** implementation;
#1174 is the only **complete** one. The synthesis is not "take one and port the other" but "decide the
scope first":

- **If the strict boundary is the beta gate and must land now:** use #1174 as the base (complete, current),
  adopt #1173's seed transaction semantics (prompt outside the lock + revalidate; whole-unit install;
  rollback/report) and its reviewed default-host table, fix the known defects before merge, and shrink the
  catalogue in the same effort or immediately after. This is a rewrite of the seed path, not a cherry-pick:
  the two branches share only ~42% of their new production lines, and the changed contracts (credential
  scope resolution, refusal paths, unit membership, consent shape) are exactly the ones a caller depends
  on. Do not rebase write-back onto #1173; that is the larger of the two ports.
- **If the core can ship first:** park both behind the gate, ship Option A, and reopen transfer as a
  smaller slice with the package split and the row-table policy. That avoids spending the remaining review
  budget perfecting a boundary whose user reach is one harness.

### Defects that should block a merge regardless

These were confirmed in #1174's head and are representative of the transaction/consent seam:

- A literal `apiKey` on `anthropic`/`openai`/`google` with no `baseURL` refuses `credential-unclassified`
  (models.dev has no API host; #1174 has no default-host table). #1173 covers it with `modelsdev.DefaultHost`.
  This is the most common first-run import, and no user tier can admit it. The seed journey cannot catch it
  because its stub provider always sets `options.baseURL`.
- `installAdmitted` continues after a failed member, so a "unit" can install half; `admit` failures are not
  part of `refusedUnit`, so a binding failure drops only its file while siblings install.
- The declare offer runs under the slug lock (prompt under lock), and a pathless declarable refusal can loop
  forever while holding it.
- A cross-file spelling conflict misses the compaction pair (`compaction.reserved`/`buffer`) because the
  holder is a dotted segment.
- An empty `apiKey` is classified as a static credential, becomes an unbindable `${NAME}`, and the secret
  writer then refuses it after earlier files' secrets were written (no rollback).
- `TestSeedOffersNothingWhenAMemberCouldNotBeRead` fails in the hermetic uid-0 envelope; `gosec G306` on the
  catalogue generator is the lint failure.

#1173's corresponding seed path is smaller and gets the lock/whole-unit behavior right, but has its own
rollback reporting and pattern-overreach fixes; it is not a drop-in replacement either.

## 9. Recommended sequence

1. **Decide the product cut:** is automatic config transfer part of the 0.9.0-beta promise, or is the core
   (observation, secrets, network, harden) the promise? Write the answer down; it decides everything below.
2. **Split the gate either way.** It costs little and lets the core ship independently.
3. **If the boundary ships:** take #1174, adopt #1173's seed semantics and default-host table, fix the
   blockers above, and do the package/interface split in the same PR or a stacked one. Remove the model
   catalogue before adding a second harness; keep a reviewed provider→npm/default-host table.
4. **If the core ships first:** land Option A, close #1173/#1174 as parked/superseded, and re-plan transfer
   with Option B or C as the design. Keep `config harden` as the visible win; add a real-VM journey for C7
   before adding another policy.
5. **In all cases:** add the missing end-to-end write-back journey (a config the user/agent changes *after*
   the baseline), move the learn baseline out of the global state schema if possible, and make the first-run
   menu stop recommending the host seed for harnesses without a policy.

## 10. Evidence notes

- Package/test counts: `wc -l` over the packages above at `main` and #1174 (`ce6ffe16`), excluding
  `*_test.go` for production and `internal/modelsdev/data/catalogue.json`.
- #1174's strict-specific additions: `readback/transfer*.go`, `opencode2_policy.go`,
  `analyser/managed_config_strict.go` + `managed_effect.go`, `configmerge/layers.go`,
  `reprovision/managed_layers.go`, `learn/agent_config.go`, `keypattern`, `learnpatterns`, `modelsdev`.
- Policy shape: `opencode2_policy.go` is 1,288 lines / 72 functions / ~90 lines of literal data; the
  `StaticSegment` template idea is verified against `opencode2ProviderStatic` and
  `opencode2PermissionRuleMember`.
- Catalogue composition: ~300-330 provider hosts/paths vs ~10k model ids and ~400 families; the model/family
  portion is ~92% of the JSON.
- Gate/coverage: `experimental.learn-mode` is default-off; `config harden` is not gated; `PolicyFor` has one
  entry (`opencode2`); the first-run default prefers the host seed whenever `HostFiles` is non-empty.
- Journeys: `uc1.go` deliberately asserts no managed config; `config_learn.go` replays with
  `state.LearnBaselineEmpty`; both are in `test/msb/journeys`.
- State: `HomeStateSchema = 7` on #1174 (6 on `main`), stamped by `marshalHomeState` on every write.

## Appendix: line counts (2026-12-13)

Definitions: **tracked** = `git ls-files` concatenated, excluding untracked/vendor; **prod** = Go files not
named `*_test.go`; **test** = `*_test.go`. Learn mode = the five dedicated packages below, plus the new
support packages on the PRs; shared integration files are listed separately and not summed. Strict transfer =
the config-transfer feature (walker, policy, write-back, seed wiring, support), excluding unrelated branch
churn.

### Whole repository

| | `main` | #1173 | #1174 |
|---|---:|---:|---:|
| Tracked files | 1,510 | 1,538 | 1,553 |
| Tracked lines | 368,889 | 394,280 | 400,219 |
| Go total | 314,648 | 322,651 | 329,571 |
| Go prod | 85,992 | 89,441 | 93,675 |
| Go test | 228,656 | 233,210 | 235,896 |
| Markdown | 38,778 | 38,640 | 37,648 |
| JSON | 0 | 17,521 | 17,486 |
| Shell | 6,523 | 6,523 | 6,611 |
| YAML/YML | 3,199 | 3,199 | 3,156 |

`main` by area (tracked lines): `internal/` 244,949; `test/` 47,471; `cmd/` 22,633; `.operator-shared/`
24,371; `docs/` 11,264; `scripts/` 4,273; `ci/` 3,025; `.agents/` 2,684; `.github/` 2,437.

### Learn mode

| Package | `main` prod/test | #1174 prod/test |
|---|---:|---:|
| `internal/sandbox/channel` | 2,123 / 5,590 | 2,123 / 5,590 |
| `internal/sandbox/readback` | 3,272 / 6,174 | 6,605 / 8,578 |
| `internal/sandbox/analyser` | 4,060 / 9,197 | 4,963 / 9,616 |
| `internal/sandbox/learn` | 1,191 / 3,097 | 1,489 / 3,451 |
| `internal/firstrun` | 1,307 / 3,342 | 1,921 / 3,698 |
| `internal/keypattern` | - | 226 / 212 |
| `internal/learnpatterns` | - | 386 / 316 |
| `internal/modelsdev` (incl. generator) | - | 369 / 544 |
| **Dedicated total** | **11,953 / 27,400** | **18,082 / 32,005** |

Not summed into the total (shared files, only parts are learn-specific): `internal/sandbox/secretbinding`
338 prod, `internal/sandbox/state/learn_session.go` 22, `internal/sandbox/session/run.go` 887,
`session/interrupt_guard.go` 154, `cmd/agents-sandbox/commands_config.go` 956, `commands_cli.go` 723,
`internal/sandbox/prepare/prepare.go` 1,076, `test/msb/journeys` 23,912 (all journeys), plus parts of
`reprovision`, `configmerge` and `envsecret`.

### Strict config transfer

| Bucket | #1173 | #1174 |
|---|---:|---:|
| New internal production files | 3,228 | 5,887 |
| Additions to existing production files | 252 | ~1,604 (plus ~947 unrelated branch churn) |
| New test files | 4,200 | 5,878 |
| Additions to existing test files | 405 | ~4,985 (plus ~2,300 unrelated churn) |
| Pinned `models.dev` catalogue JSON | 17,521 | 17,486 |
| Brain/docs/changelog | 123 | ~990 |
| **Whole PR diff** | **+25,736 / -345** | **+38,371 / -7,041** |

Net Go production growth: **+3,449** on #1173, **+7,683** on #1174 (strict-specific gross production
additions on #1174 are ~7,491: 5,887 new modules + ~1,604 existing-file wiring). The #1174 PR total also
carries ~0.6k production and ~2.3k test lines of unrelated msb-test-runtime/pruning/docker churn merged into
the branch. `test/msb/journeys/seed_strict_transfer.go` (151) is a journey definition, counted in neither
production nor test above.

Largest new production files on #1174: `opencode2_policy.go` 1,288; `transfer.go` 1,237;
`managed_config_strict.go` 832; `transfer_writeback.go` 549; `learnpatterns/patterns.go` 386;
`transfer_refusal.go` 240; `keypattern/pattern.go` 226; `transfer_credentials.go` 220;
`learn/agent_config.go` 176; `configmerge/layers.go` 165.
