# Strict transfer convergence plan (#1151)

> **For agentic workers:** this plan amends `plans/2026-12-09-strict-transfer-slice-c.md`. That plan stays the
> task reference for Tasks 1–7 (done on #1173); this plan replaces its Tasks 8–10 and its "no heuristic fallback"
> constraint. Steps use checkbox (`- [ ]`) syntax for tracking.

**Decision (2026-12-15).** #1151 was implemented twice in parallel: #1173 (Slice C Tasks 1–7, the strict seed) and
#1174 (Tasks 0–10, seed and write-back). The design review (`research/learn-mode-design-review.md`, PR #1177)
found the strict boundary over-scoped for its single-harness reach. The maintainer chose the review's Options A and
D, with #1173 as the base:

1. **#1173 is the base.** Rebase it, simplify it (Option D), port what #1174 does better for Tasks 1–7, add an
   opt-in switch, and land it.
2. **Strict transfer is opt-in.** `experimental.strict-config-transfer` (default off) selects the strict boundary
   for a harness with a reviewed policy. Off, every harness uses the heuristic boundary `main` has today. The
   heuristic is not retired in this work.
3. **Write-back is rebuilt, not ported.** A stacked PR implements the write-back on the simplified interfaces
   without reading #1174, then compares its tests and edge cases against #1174's. #1174 is closed once #1173 lands,
   with the list of what was taken from it.

## Global constraints

- The switch is nested in the learn gate: the first-run seed and the after-run analysis only run with
  `experimental.learn-mode` on, so the switch has no effect without it. There are three states, not four.
- The switch covers the seed and the after-run write-back, `config learn` included; the docs and the changelog
  say so.
- A harness without a policy uses the heuristic in both switch states. Retiring the heuristic (Slice C Task 9, the
  `harness-unsupported` report) waits for the release that turns the switch on by default; that release deprecates
  the switch under `specs/conventions/deprecation-policy.md`.
- No global state-schema bump for a gated feature: the write-back baseline lives in a versioned file in the learn
  state directory, not in `HomeStateSchema`.
- Behaviour that #1173 and #1174 already agree on is the oracle for the refactors: the existing tests must pass
  unchanged except where a simplification below changes a decision on purpose.
- Use `make fmt` and `make lint`; never `go fmt` or `go vet`. Focused loop:
  `go test -tags microsandbox_ffi_path ./internal/keypattern ./internal/learnpatterns ./internal/modelsdev/... ./internal/sandbox/readback ./internal/firstrun ./internal/sandbox/analyser ./internal/sandbox/learn ./cmd/agents-sandbox`.

## PR 1 — finalize #1173

### Step 1: Rebase onto `main`

- [x] Rebase `feat/1151-strict-transfer` onto `main` (201 commits behind; one Makefile `.PHONY` conflict). The
  focused loop passes.

### Step 2: The switch

- [x] Add `experimental.strict-config-transfer` (`ExperimentalConfig.StrictConfigTransfer`, env
  `AGENTS_SANDBOX_EXPERIMENTAL_STRICT_CONFIG_TRANSFER`), resolved once and passed to the seed; no global lookup in
  `readback`.
- [x] `SeedFromHost` takes the strict path only when the switch is on and the harness has a policy; otherwise it
  runs the heuristic path exactly as on `main`. The first-run facts that depend on the policy
  (`BuildFacts`' managed-config check, the unit-membership probe) follow the same predicate.
- [x] Tests: the switch's config/env/doctor surface in `cmd/agents-sandbox/cli_*_test.go`; opencode2 seeds through
  the heuristic with the switch off and through the strict walker with it on; a policy-less harness is unchanged in
  both states.

### Step 3: Simplify (Option D)

Each simplification is one commit with the existing tests as the oracle.

- [x] **Policy in the request.** `TransferRequest` carries the policy (nil walks tier-only); the walker no longer
  looks it up, and `readback.PolicyFor` stays only as the callers' lookup.
- [x] **Split the interface.** `TransferPolicy` keeps authorization and `Compare` (the seed reads the fixed groups
  to refuse a unit); the write-back-only `Consent` moves to an optional `WriteBackPolicy`.
- [x] **Row-table policy.** Rewrite `opencode2_policy.go` as a table of `{path template, type, domain}` rows plus
  one walker; literal segments are static, `*` is candidate-controlled, so `StaticSegment` derives from the table.
  The dynamic predicates (`baseURL`, `npm`, model reference, cross-file spelling) stay named functions.
- **The models.dev catalogue stays** (decided 2026-12-16, as both PRs have it): model and family ids keep the Task 0
  catalogue-membership rule, and `DefaultHost` keeps covering providers models.dev publishes no host for.
- [x] **Shared helpers.** Nothing to share on this base: #1173's `firstrun` asks the policy for unit membership and
  re-derives no file names or path codecs (the duplication the review found is #1174's analyser).
- [x] **User tier.** Reduce `learn.safe-key-patterns` to exact decoded paths plus an explicit subtree form
  (`a.b.**`); drop segment wildcards and the implicit camelCase normalization, which let `srv` match `srv-other`
  and case-folded siblings. Done before the key ships, so no deprecation is needed.

### Step 4: Port from #1174 (Tasks 1–7 only)

Each #1174-only behaviour in the Task 1–7 packages was run against the merged seed. Status:

- [x] **Ported as tests.**
  - The AC1 matrix (in `transfer_test.go`): format × line break × context × key class × value class,
    run through the user tier, since a reviewed `Allow` is authoritative and only the tier meets the shape
    rules; every cell matches #1174's documented outcome.
  - A control byte in a key, which renders as `<key N>`: a static segment is a row literal, so input cannot
    name one.
  - A refused unit leaving an older managed copy byte-unchanged.
  - The canonical `compaction.buffer` percent.
  - The 64/65-character MCP name bound.
  - A literal `apiKey` without `baseURL` binding to the SDK default host.
  - Malformed `learn.safe-key-patterns` shapes, a non-YAML per-slug config, and an append into a malformed
    file.
- [x] **Fixed.** A malformed tier shape loaded silently; it is now reported by key and refuses an append.
- [x] **Already covered.**
  - A known credential used as a key, a credential in an array, embedded references at every value position,
    a reference scope miss on the seed, deduped bindings, and `{name,value}` records.
  - Display-name bounds, MCP name grammar, unknown model subfields, the provider lists, and the websearch
    provider id.
  - File and unterminated `apiKey` references.
  - The cross-file spelling and name conflicts, an unreadable member, a snippet outside the unit, a shared
    path offered once, and the declare-offer edges.
- [x] **Decided differently, kept.**
  - A static credential outside a provider refuses as `excluded-path`, not `credential-unclassified`.
  - An unknown `modalities` key is unreviewed rather than outside the domain.
  - A reference declared for `localhost:1234` does not match: the runtime substitutes only on TLS port 443,
    so the key would never reach that endpoint.
  - One provider in two members refuses the unit.
  - Two provider ids that derive one env-var name share it only with an equal value and host; otherwise the
    unit is refused.
- [x] **Dropped.** The wildcard and normalization tests, which Step 3 made moot.

### Step 5: Review blockers

- [x] A literal `apiKey` on `anthropic`/`openai`/`google` without `baseURL` seeds through `DefaultHost`
  (regression test added).
- [x] The cross-file spelling check covers the compaction pair (`compaction.reserved`/`compaction.buffer`).
- [x] An empty `apiKey` is not a static credential.
- [x] No prompt runs under the slug lock, and a pathless declarable refusal cannot loop.
- [x] Each test passes in the uid-0 hermetic envelope (`make test-hermetic`).

### Step 6: Docs and finalize

- [x] Spec, user docs, and `changelog.d/1173.added.md` landed with #1173; the reviewer round ran on #1173 and
  #1206.

## PR 2 — write-back

Built from this plan and the spec; #1174's write-back was read only for its test names afterwards. The durable
contract is in the spec's [write-back comparison](../specs/onboarding/learn-mode/config-transfer.md#write-back-comparison).

### Decisions

- The baseline is a digest fingerprint of the unit the launcher provisions (its main-config content, merged
  snippets else the drop-in, plus any `home:`/mirror member it overwrites at every start), recorded before attach in `managed-baseline.json` beside the learn session. Digests keep host literals out of the
  state directory; fixed-path markers let a removal be caught without names. `baseline-unrecordable` is gone: a
  digest baseline can always be recorded.
- Members of the unit may not overlap, instead of modelling opencode2's cross-file merge order, which is not a
  reviewed fact.
- The write patches the changed leaves into the per-slug `opencode.jsonc` and leaves its other settings; it never
  removes another snippet. Without any snippet it writes the whole checked effect, which replaces the drop-in.
  A change another unit member holds is skipped with a warning: it would land in two members. The write refuses
  while the config sits in the legacy `opencode/` dir or a later per-slug snippet would shadow the file.
- A new session removes any earlier baseline; a continued one keeps it only while the provisioned effect is the
  same.
- Consents go on the single finding, marked `AlwaysAsk`, rather than as separate findings.
- With a snippet, a removed uncompared setting is not written back; without one, the written file replaces the
  drop-in and leaves it out. A removed compared setting refuses.

### Tasks

- [x] Baseline sidecar: fingerprint, write at `CaptureBaseline`, read, clear with the session.
- [x] Write-back comparison in `readback`: integrity, D9, consents, changes, value-free refusals.
- [x] Strict `ManagedConfigFindings`: per-slug patch, drop-in case, project-owned leaves, `AlwaysAsk` on a consent.
- [x] Switch wiring through `learn.Analysis`, the live after-run and `config learn`; docs, spec, changelog.
- [x] #1174's write-back tests compared by name: the edge cases they cover are covered here or decided
  differently above (a removed user-tier path is not written back, so it is not held).
- [x] A real-VM journey (`strict-config-write-back`): the user changes the config after the baseline, and Save all
  writes exactly that change.

## Later — the default flip (#1227, after #1224 and #1225)

- Turn the switch on by default, retire the heuristic (Slice C Task 9 with the `harness-unsupported` report),
  deprecate the switch, and delete this plan, the Slice C plan, and the umbrella plan after folding their durable
  clauses into the spec.
