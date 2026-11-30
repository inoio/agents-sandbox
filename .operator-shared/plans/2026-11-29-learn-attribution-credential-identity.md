# Learn attribution: the artefact carries the credential identity (#955)

> **For agentic workers:** REQUIRED SUB-SKILL: use `subagent-driven-development` or `executing-plans` to
> implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Status:** Tasks 1–6 and 8 landed in #972; Tasks 0 and 7 are open. Where the code differs from the tasks below, the
specs are authoritative. Task 7's journey must configure a secret whose value the home also holds in plain text:
attribution is ignored when the two values differ or the secret does not allow the host, and the current journey
configures none.

**Deviation from Task 6:** attribution supersedes the config entry's hosts only with hosts the configured secret
allows. The reasons and the remaining gap are in `specs/onboarding/learn-mode/findings-and-apply.md`
(§Why attribution does not add hosts).

**Goal:** Make learn mode's fact 7 real: the observation artefact carries, per destination, *which configured
secret's credential* crossed (`Attribution.Credential` = the secret's env-var name) and whether the real value
or an unsubstituted placeholder crossed (`SawReal`/`SawPlaceholder`), so `analyser.credentialHosts`' attribution
branch is reachable and a learned secret is scoped to the destinations the session was **observed** sending it
to, not to the endpoint its config entry declares. The second half of #955 — a route where a learning session's
turn both completes and passes the proxy — gates only the end-to-end journey (Task 7) and is decided in Task 0.

**Architecture:** The launcher's terminating proxy (T2) already sees the runtime-substituted request, i.e. the
real credential. The launcher also already knows every configured secret (`envsecret.SecretSpec` →
`msb.SecretEntry`, carrying `EnvVar`/`Value`/`Placeholder`/`Substitution.HeaderFields`). The transport resolves
each credential-bearing header to its secret by **value containment** (the placeholder is embedded, so the
header is `Bearer <value>`, never equal to the value), and hands the recorder only
`(header name, env-var name, sawReal, sawPlaceholder)` — never a value, preserving invariant 3. The proxy is
started before `prepare` (the overlay is creation-only) but the secrets load *inside* `prepare`, so the observer
is two-phase: `SetCredentials` after `prepareSandbox` and before attach.

**Tech Stack:** Go 1.27; `github.com/elazarl/goproxy`; Cobra/Viper; microsandbox `msb`; testify. TDD.

**Spec:** `.operator-shared/specs/onboarding/learn-mode/observation-channel.md` (§the channel, §fact 7, the S4
paragraph at "The recorded `Attribution` carries the credential-bearing header names only"), supporting
`.operator-shared/specs/onboarding/learn-mode/findings-and-apply.md` (§Attribution and the network diff),
`.operator-shared/specs/network-and-secrets/interception-and-proxy.md` (T2 topology), and
`.operator-shared/specs/testing/msb-journeys.md` (§Attribution journey (v1 limitation)).

## Design decisions

- **The artefact carries the identity (chosen).** `credentialHosts` matches `entry.Credential == credential.EnvVar`
  today and is unreachable because nothing sets `Credential`; this plan populates it. The rejected alternative —
  leave `Credential` empty and match `credential.Field` (the config-entry header hint) against
  `entry.HeaderNames` in the analyser — needs no channel change but cannot disambiguate two secrets sharing a
  header field (no values in the analyser) and does not fulfil the field's documented contract
  (`observation.go:57-64`). It stays recorded as the fallback if a route for the journey never materialises and
  the artefact-level identity proves unbuildable.
- **Two-phase observer (forced).** The overlay must be applied before `prepare`; the secrets load in
  `prepare.ensureHomeStage` (`prepare.go:429`) and `options.RunOptions` carries none, so `learn.Begin` cannot
  receive them. `Observer` therefore gains `SetCredentials`, called after `prepareSandbox`.
- **Value containment, not equality (forced).** The placeholder is embedded in the config value and substituted
  in place, so an `authorization` header arrives as `Bearer <realvalue>` (`findings-and-apply.md:129`,
  `envsecret.PlaceholderFor` in `secrets.go:33`). Matching is `strings.Contains`.
- **Header-only coverage (v1).** `SecretSubstitution` also covers query and body; the channel's
  `credentialHeaderNames` covers headers only. Fact 7 holds for header-substituted credentials; query/body stay
  out of scope and are recorded as such.
- **Deterministic ambiguity.** Only a unique value match sets `EnvVar`; an ambiguous or value-less match records
  the header names without an identity, so the artefact is deterministic.

## Global Constraints

- Go 1.27; follow `.operator-shared/operator.md`, `AGENTS.md`, repo code style. TDD: failing test first.
- `make fmt`, `make lint`, `make check`; never `go fmt`/`go vet` by hand. `make mutation` on the changed packages
  is expected: every new branch (containment, placeholder, casing, ambiguity) and each new boolean needs a
  killing test.
- **Invariant 3 holds:** the recorder API takes header **names** and derived booleans only; no header value is
  ever passed to `recorder`/`Attribution`. The transport holds values in-process; the `channel` package is
  already treated as secret material (`observation-channel.md`).
- The artefact's on-disk shape only gains identity in already-declared fields (`Attribution.Credential` /
  `SawReal` / `SawPlaceholder`); no new JSON field, no schema bump.
- `msb`-tagged tests stay host-only; `make compile-all` compiles them on every PR. Real sandbox runs are a human
  accept.
- A behavior change updates docs and adds `changelog.d/<PR>.<type>.md`; a docs-only `.operator-shared/` change
  needs none (Task 8's changelog covers the code).

## Review Focus

1. **Two secrets, one destination.** Two configured credentials sharing a header field must stay two
   attribution entries on the same `(host, path)` (Task 1). A dedupe keyed on `(host, path)` collapses them.
2. **The embedded placeholder.** A request whose header is `Bearer <value>` must match; exact equality silently
   attributes nothing (Task 3).
3. **Header-field casing.** `Authorization` in config vs `authorization` observed (Task 3).
4. **Empty placeholder.** A secret with no explicit placeholder has a runtime-generated one the launcher does
   not know; it must not be read as a real value (Task 3).
5. **Supersede, not co-exist.** The analyser must take the observed host set when attribution exists and fall
   back to `Credential.Hosts` only when it does not (Task 6).

---

## Task 0: Route decision gate (blocks Task 7 only)

**Why:** Task 7 flips the opt-in `proxy-observes-the-stub` journey to a real acceptance. That needs a route
whose turn completes **and** traverses the proxy (the host gateway bypasses it; a denied/unresolvable name is
rejected before it). The launcher tasks (1–6, 8) are independent and land regardless.

**Files:**
- Modify: `.operator-shared/specs/testing/msb-journeys.md` (§"Provider for a journey" / §"Attribution journey
  (v1 limitation)")

- [ ] **Step 1: Decide.** On a KVM host, evaluate a candidate route: a hostname the policy admits (`none` +
  `egress-allow`) and the proxy can dial back to the host loopback — e.g. a resolvable name the runtime routes
  through the configured outbound proxy rather than the gateway. If none exists and it needs a runtime change,
  file/annotate an `upstream` issue (microsandbox: route host-gateway traffic through the outbound proxy, or
  expose a substitution log — the launcher-side shrink #2080 names).
- [ ] **Step 2: Record the outcome** in `msb-journeys.md`: the chosen route with its evidence, **or** the
  decision to leave `proxy-observes-the-stub` opt-in and defer Task 7 to the upstream work. Task 7 is skipped
  until this says a route works.
- [ ] **Step 3: Commit** (`docs(learn): record the proxy-spike route decision`).

## Task 1: Attribution identity in dedupe/sort (prerequisite bug fix)

**Files:**
- Modify: `internal/sandbox/channel/observation.go` (`recorder.attribute` merge key, `dedupeAttributions`,
  `compareAttribution`)
- Test: `internal/sandbox/channel/observation_test.go`

**Interfaces:**
- Consumes: `Attribution{Host, Path, Credential, HeaderNames, ...}`.
- Produces: two attributions with the same `(Host, Path)` and different `Credential` both survive; the same
  `(Host, Path, Credential)` merges (union `HeaderNames`); sort order is deterministic by
  `(Host, Path, Credential)`.

- [ ] **Step 1: Write failing tests.** Two attributions `{Host: h, Path: p, Credential: A}` and
  `{..., Credential: B}` are kept; two entries with the same credential merge their header names; the sort
  rejects input order.
- [ ] **Step 2: Run to verify failure.** `go test ./internal/sandbox/channel/ -run Attribution -v`.
- [ ] **Step 3: Implement.** Add `Credential` to the `attribute` merge match and to
  `dedupeAttributions`/`compareAttribution`. Keep `mergeHeaderNames` unchanged.
- [ ] **Step 4: Run to verify pass** + `make lint`.
- [ ] **Step 5: Commit** (`fix(channel): key attribution identity on the credential, not the destination`).

## Task 2: Observer gains a two-phase credential set

**Files:**
- Modify: `internal/sandbox/channel/session.go` (`Observer` interface, `observer`, `StartObservation`)
- Modify: `internal/sandbox/channel/proxy.go` (`Handle`, `proxyState`, `Start`)
- Test: `internal/sandbox/channel/session_test.go`, `internal/sandbox/channel/proxy_test.go`

**Interfaces:**
- Produces:
  ```go
  // CredentialIdentity is one configured secret's identity for attribution: the
  // env-var name it is scoped by, the request header fields it substitutes into,
  // and the value/placeholder the transport matches against. No caller stores a
  // header value; the transport compares in flight.
  type CredentialIdentity struct {
      EnvVar      string
      HeaderFields []string // lower-cased by the caller
      Value       string
      Placeholder string
  }
  ```
  `Observer` gains `SetCredentials([]CredentialIdentity)`; `Handle` gains the same. `StartObservation`'s
  signature is unchanged; `Start` is unchanged.
- **Implementation:** `proxyState` holds `credentials []CredentialIdentity` under its `mu`; `SetCredentials`
  replaces them. The transport reads a snapshot per request. `SetCredentials` before any request is the
  contract; a later call still takes effect but is not a supported ordering.

- [ ] **Step 1: Write failing tests.** `SetCredentials` then a request through the proxy yields an attribution
  carrying the env-var name (drives Task 3); `SetCredentials` on a stopped handle does not panic.
- [ ] **Step 2: Run to verify failure.**
- [ ] **Step 3: Implement** the type, the interface addition, the mutable state, and the no-op-on-tests doubles.
- [ ] **Step 4: Run to verify pass** + `make lint` (the `msb`-tagged channel test compiles).
- [ ] **Step 5: Commit** (`feat(channel): let a running observer receive credential identities`).

## Task 3: Resolve credential identity per request in the transport

**Files:**
- Modify: `internal/sandbox/channel/proxy.go` (`proxyState.observe` call site at ~:267, a new
  `resolveCredentials`, `observedCredentialHeaders` stays)
- Modify: `internal/sandbox/channel/observation.go` (`recorder.observe`/`attribute` take resolved credentials)
- Test: `internal/sandbox/channel/proxy_test.go`, `internal/sandbox/channel/observation_test.go`

**Interfaces:**
- Produces:
  ```go
  // observedCredential is what the transport resolved for one credential-bearing
  // header: the header NAME and, when a configured secret matched uniquely, its
  // env-var name and whether the real value or an unsubstituted placeholder
  // crossed. No header value reaches the recorder.
  type observedCredential struct {
      HeaderName     string
      EnvVar         string // "" when no configured secret matched uniquely
      SawReal        bool
      SawPlaceholder bool
  }
  ```
  `recorder.observe(host, ip, path, protocol string, port uint16, credentials []observedCredential) *Destination`;
  `recorder.attribute(host, path string, credentials []observedCredential)`.
- **Matching rule** (`resolveCredentials`): for each lower-cased credential-bearing header name with a value,
  collect the identities whose lower-cased `HeaderFields` contain it; among those, a unique `strings.Contains`
  hit on the (non-empty) `Placeholder` → `SawPlaceholder`; else a unique `strings.Contains` hit on the
  (non-empty) `Value` → `SawReal`; else no `EnvVar`. Empty `Value`/`Placeholder` never match.
- **Empty-placeholder contract:** a secret with no placeholder can still match by `Value` → `SawReal`; it never
  produces `SawPlaceholder`.

- [ ] **Step 1: Write failing tests.** `Bearer <value>` matches by containment; an unsubstituted
  `Bearer ${ENVVAR}` sets `SawPlaceholder`; `Authorization` in config vs `authorization` observed matches; an
  empty `Placeholder` with a `Value` match sets `SawReal` only; two identities sharing a header field with
  distinct values attribute each; a header with no configured identity records the name only.
- [ ] **Step 2: Run to verify failure.**
- [ ] **Step 3: Implement** the resolver and thread `[]observedCredential` through the recorder; keep the
  recorder value-free.
- [ ] **Step 4: Run to verify pass** + `make lint` + `make mutation` on `internal/sandbox/channel`.
- [ ] **Step 5: Commit** (`feat(channel): attribute a request's credential to its configured secret`).

## Task 4: Expose the run's secrets to the learn wiring

**Files:**
- Modify: `internal/sandbox/prepare/prepare.go` (a `Session` accessor for the loaded secret entries)
- Test: `internal/sandbox/prepare/*_test.go` (the accessor returns the loaded entries; empty when none)

**Interfaces:**
- Produces: `func (s *Session) Secrets() []msb.SecretEntry` (or a neutral projection) — the value
  `preparedHome.env.Secrets` carries. Nil/empty for a session built without secrets (`--dry-run-vm`, tests).

- [ ] **Step 1: Write the failing test.**
- [ ] **Step 2: Run to verify failure.**
- [ ] **Step 3: Implement** the accessor and store the entries on the `Session` during `ensureHomeStage`.
- [ ] **Step 4: Run to verify pass** + `make lint`.
- [ ] **Step 5: Commit** (`feat(prepare): expose the run's secret entries on the prepared session`).

## Task 5: Wire `SetCredentials` into the learn run

**Files:**
- Modify: `internal/sandbox/learn/run.go` (`Run` gains `SetCredentials`; projects `[]msb.SecretEntry` →
  `[]channel.CredentialIdentity`, lower-casing `HeaderFields`)
- Modify: `internal/sandbox/session/run.go` (`learnSession` interface gains `SetCredentials`; call it after
  `prepareSandbox` and before attach at **both** sites — `:273` and `:492`; the `learnBegin`/`learnPassive`
  seams and their test doubles)
- Test: `internal/sandbox/learn/run_test.go`, `internal/sandbox/session/run_test.go`

**Interfaces:**
- Consumes: `prepare.Session.Secrets()`, `Observer.SetCredentials`.
- Produces: `learn.Run.SetCredentials([]msb.SecretEntry)`; the session calls it with `ses.Secrets()` before the
  agent attaches, for a real (non-passive) learn run only.

- [ ] **Step 1: Write failing tests.** The session forwards the prepared secrets to a fake learn session, in
  order (prepare → set → attach); a passive run sets nothing; the projection lower-cases header fields.
- [ ] **Step 2: Run to verify failure.**
- [ ] **Step 3: Implement** the projection, the interface method, the two call sites, and the doubles.
- [ ] **Step 4: Run to verify pass** + `make lint`.
- [ ] **Step 5: Commit** (`feat(learn): hand the session's secrets to the observation channel`).

## Task 6: Reach and pin the analyser's attribution branch

**Files:**
- Modify: `internal/sandbox/analyser/observation.go` only if the merge needs it (`credentialHosts`',
  `secretFindings` host union)
- Test: `internal/sandbox/analyser/observation_test.go`

**Interfaces:**
- Consumes: `channel.Observation.Attribution` with a non-empty `Credential`.
- Produces: a static credential whose `EnvVar` matches an attribution entry is scoped to the **observed** hosts
  (`Succeeded: true`, `Channel: readback`), superseding `readback.Credential.Hosts`; with no attribution the
  fallback is unchanged.

- [ ] **Step 1: Write failing tests.** Supersede: an entry `{Credential: ENV, Host: observed.example}` plus a
  `readback.Credential{EnvVar: ENV, Hosts: [declared.example]}` yields `observed.example`; fallback with no
  attribution yields `declared.example`; two env-var names sharing an observed destination each scope to it.
- [ ] **Step 2: Run to verify failure** (the supersede case fails today).
- [ ] **Step 3: Implement** any merge adjustment; keep `credentialHosts`' precedence rule.
- [ ] **Step 4: Run to verify pass** + `make lint`.
- [ ] **Step 5: Commit** (`test(analyser): pin observation attribution over the config-entry fallback`).

## Task 7: Flip the proxy spike to a real acceptance (gated on Task 0)

**Files:**
- Modify: `test/msb/journeys/proxy_spike.go` (drop `StepRequireOptIn` when Task 0 chose a route)
- Modify: `test/msb/journeys/attribution.go`, `test/msb/journeys/JOURNEYS.md` (the strengthened assertion +
  regenerated catalogue)
- Test: `test/msb/journeys/*_test.go` (the untagged model/catalogue tests)

**Interfaces:**
- Consumes: a route (Task 0), the populated attribution (Tasks 3/5).
- Produces: `proxy-observes-the-stub` and `attribution-observed-pair` assert the saved observation names the
  stub's host and the learned credential is scoped to it from the observed pair.

- [ ] **Step 1: Implement** the assertion change; regenerate `JOURNEYS.md`.
- [ ] **Step 2: Verify compile.** `make compile-all && make test`.
- [ ] **Step 3: Human accept** on a KVM host: `make test-msb-journeys` (fresh `MSB_REUSE_ROOT`, see the
  dev-environment guide). Record the accept in the PR.
- [ ] **Step 4: Commit** (`test(msb): make the attribution journey a real acceptance`).

## Task 8: Docs, spec, changelog

**Files:**
- Modify: `.operator-shared/specs/onboarding/learn-mode/observation-channel.md` (the S4 paragraph becomes the
  matching rule: containment, casing, empty placeholder, ambiguity, header-only v1)
- Modify: `.operator-shared/specs/testing/msb-journeys.md` (§"Attribution journey (v1 limitation)" shrinks to
  what remains true)
- Modify: `.operator-shared/plans/2026-11-21-msb-journeys.md` if it still points here
- Create: `changelog.d/<PR>.changed.md`

- [ ] **Step 1: Update the specs** to state the rule the code now enforces; delete the "no credential identity"
  clause.
- [ ] **Step 2: Add the changelog fragment.**
- [ ] **Step 3: Verify.** `make brain-check && make docs-linkcheck`.
- [ ] **Step 4: Commit** (`docs(learn): the artefact carries the credential identity`).

---

## Self-Review

**Spec coverage:** identity in the artefact (T1–T3), the two-phase seam (T2/T4/T5), the analyser branch (T6),
the end-to-end acceptance (T0/T7), the docs (T8). **Type consistency:** `channel.CredentialIdentity`,
`observedCredential`, `Observer.SetCredentials`, `learn.Run.SetCredentials`, `prepare.Session.Secrets` are used
consistently. **Known risk:** the route (T0) may defer T7; #2080 (a runtime substitution log) could later
replace T2–T5 wholesale — recorded, not blocking.

**Explicitly out of scope:** query/body substitution attribution; a new artefact JSON field; the
analyser-only shortcut (recorded as the fallback).
