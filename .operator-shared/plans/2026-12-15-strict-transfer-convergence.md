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
- Until the write-back PR lands, the switch covers the **seed only**. The docs and the changelog say so; the
  write-back of an opted-in user still goes through the heuristic.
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

The two branches name tests differently, so the port list is behavioural: for each #1174-only test in the Task 1–7
packages, decide whether #1173 already covers the behaviour, port it, or drop it (wildcard tests that
Step 3 makes moot). Candidate groups at #1174 `ce6ffe16`:

- [ ] `readback/transfer_credentials_test.go`: a known credential used as a key, a credential inside an array, a
  static credential outside a provider, a scalar-root credential or reference, embedded references at every value
  position, reference scope miss by direction, a declared host with a port, deduped repeated bindings.
- [ ] `readback/transfer_matrix_test.go`: `TestTransferMatrix`, `TestTransferLineBreakMatrix`,
  `TestTransferValueClassAndLineBreakMatrix`, the `{name,value}` array case. Port the matrix as the strict
  boundary's AC1 matrix.
- [ ] `readback/transfer_test.go`, `transfer_refusal_test.go`, `transfer_opencode2_test.go`: shape rules before the
  tier, control bytes in a static segment, value-free rendering naming the policy revision, the parser probe cases,
  cross-file spelling conflicts (holder naming, v2 preference).
- [ ] `readback/opencode2_policy_test.go`: display-name bounds, MCP name grammar, modalities, provider lists,
  websearch provider id, unknown model subfields, `apiKey` file/unterminated references, compaction buffer percent.
- [ ] `firstrun/seed_test.go`, `host_test.go`: one provider across two files, two providers deriving one name, the
  same spelling in both members, a refused unit leaving an older managed copy byte-unchanged, a fixed sibling
  refusing the unit, an unreadable member, an unsupported JSON5 sibling, a shared path offered once, the
  declare-offer edges.
- [ ] `learnpatterns`, `keypattern`: malformed-shape diagnostics, a non-YAML user config, scope read errors.

### Step 5: Review blockers

The review confirmed these on #1174; check each against #1173 with a failing test before fixing:

- [ ] A literal `apiKey` on `anthropic`/`openai`/`google` without `baseURL` seeds (covered by `DefaultHost`;
  keep a regression test after Step 3's provider table).
- [ ] The cross-file spelling check covers the compaction pair (`compaction.reserved`/`compaction.buffer`).
- [ ] An empty `apiKey` is not a static credential and never becomes an unbindable `${NAME}`.
- [ ] No prompt runs under the slug lock, and a pathless declarable refusal cannot loop.
- [ ] Each test passes in the uid-0 hermetic envelope (`make test-hermetic`).

### Step 6: Docs and finalize

- [ ] Spec: `specs/onboarding/learn-mode/config-transfer.md` states the opt-in switch, the seed-only scope, the
  heuristic as the default boundary, and the model-id rule from Step 3. Fold Tasks 1–7's settled clauses from the
  Task 0 record.
- [ ] User docs (`docs/learn-your-setup.md`, the config reference for the new key) and `changelog.d/1173.added.md`.
- [ ] `make check`, an adversarial review, the PR body; then the reviewer round per `guides/ai-code-review.md`.

## PR 2 — write-back, stacked on #1173

Built from this plan and the spec without reading #1174.

- [ ] Baseline: capture the provisioned managed effect before the agent runs, stored as a versioned sidecar in the
  learn state directory, cleared with the session record. A missing or unrecordable baseline refuses the write-back.
- [ ] `WriteBackPolicy` for opencode2: compare against the baseline, G4 held groups, D8 individual consent for a new
  provider or key that `Save all` cannot approve, per-slug delta only, dependent secrets before the config.
- [ ] `ManagedConfigFindings` takes the strict path under the same predicate as the seed; the switch now covers both
  directions, and the docs drop the seed-only note.
- [ ] A real-VM journey where the user changes the config after the baseline and the change is proposed and
  saved.
- [ ] Then compare against #1174's write-back tests (`transfer_writeback_test.go`, `managed_config_test.go`,
  `layers_test.go`, `managed_layers_test.go`, `learn/run_test.go`) for edge cases only; structure stays ours.

## Later — the default flip (not scheduled)

- Turn the switch on by default, retire the heuristic (Slice C Task 9 with the `harness-unsupported` report),
  deprecate the switch, and delete this plan, the Slice C plan, and the umbrella plan after folding their durable
  clauses into the spec.
