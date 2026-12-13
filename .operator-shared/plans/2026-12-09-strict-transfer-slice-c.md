# Strict Transfer Slice C Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Enable #849's strict transfer boundary for opencode2 at both entry points — the first-run host seed and the after-run write-back — with the reviewed policy table, the user-authorized path tier, G4/D8 write-back consent, and the per-run refusal report for every other harness.

**Architecture:** The Slice B transfer document (`configdecode.ParseTransfer`/`Encode`) is the only interpretation. A per-harness `TransferPolicy` authorizes every entry by decoded path; one walker in `readback` collects refusals, classifies and replaces credentials at their paths, checks dependencies, and applies the user path tier. A pinned `models.dev` catalogue supplies the provider/model/family/path domains, and `learn.safe-key-patterns` (user scopes only) supplies the tier. Both callers pass the provisioned merged effect for the write-back's G4/D8 decisions.

**Tech Stack:** Go 1.27, `github.com/tailscale/hujson` + `encoding/json/jsontext` + `go.yaml.in/yaml/v4` through `internal/configdecode`, an embedded generated `models.dev` catalogue, a dynamic-programming path matcher, the existing `envsecret`/`secretbinding`/`hostlock` writers.

**Spec:** `.operator-shared/specs/onboarding/learn-mode/config-transfer.md` (target contract) holds the opencode2
policy and decisions; the fixture inventory lives in the maintenance runbook,
`.operator-shared/guides/config-transfer-policy-maintenance.md`, and the probe evidence, snapshot provenance, and
heuristic-served harness record live in the Task 0 record, `.operator-shared/plans/2026-12-03-strict-transfer-task0.md` §1–§5. The umbrella plan `.operator-shared/plans/2026-11-28-strict-config-transfer.md` maps this plan to its Tasks 4, 4b, and 6–8.

## Global Constraints

- One strict interpretation: policy rows match decoded member names, so `"\u0061piKey"` is `apiKey`; policy rows never see raw spellings.
- References are lexed anywhere inside a decoded string value or member name, not only as a whole value: any `${…}`, `{env:…}`, `{file:…}`, or unterminated opener is a reference (the spec's G1).
- Every refusal is value-free: a reason code from the spec's refusal table, plus `unit-member-fixed` and the write-back-only `baseline-missing`/`baseline-unrecordable` defined here, and — for a path refusal — a rendered location. Never a parser excerpt, a scalar value, or an untrusted key's text.
- Refusal precedence is fixed (the spec's refusal section): `invalid-syntax`, `limit-exceeded`, `ambiguous-document` > `excluded-path`, `credential-unclassified`, `unauthorized-reference`, `credential-conflict`, `dependency-missing` > `writeback-changed`, `baseline-missing`, `baseline-unrecordable` > `value-outside-domain` > `unsupported-path` > `unit-member-fixed` > `unsupported-file`. `unsupported-format` stops before any walk; `harness-unsupported` is a per-run report string (`TransferResult.Automatic == false`), never a `TransferRefusalReason`, never ranked, and never returned in `Refusals`; it does not stop the tier-only walk.
- Both entry points call the same walker. Every harness without a policy gets the `harness-unsupported` report and runs tier-only; no heuristic fallback survives.
- opencode2's unit is the intersection of `agent.AsConfigMerger(profile).ConfigFileNames()` with the three files the harness merges: `config.json`, `opencode.json`, `opencode.jsonc` under `.config/opencode/` (O3). Three sets are named once and used throughout this plan: the **probe set** is `ConfigFileNames()` — the six names `config.json`, `opencode.json`, `opencode.jsonc`, `opencode.json5`, `opencode.yaml`, `opencode.yml` — so every name is probed and json5/yaml/yml each get a per-file `unsupported-file` report; the **unit** is that probe set intersected with `config.json`/`opencode.json`/`opencode.jsonc`; the **seed set** is the unit minus `config.json`. So `opencode.json` and `opencode.jsonc` are seeded, `config.json` is a unit member parsed and inspected but never seeded (the user tier and the declare offer do not run for it), and json5/yaml/yml are outside the unit. A `config.json` holding a fixed (`Compare`-not-`CompareNone`) path refuses the unit as `unit-member-fixed`; a benign one is reported as inspected-but-not-seeded and skipped, and the seed-set files still install. A json5/yaml/yml sibling is reported `unsupported-file` per file; it does not refuse the unit.
- The matcher has one normalization rule: `Compile` expands each literal segment through `NormalizeKeyPath`, and `Match` compares `NormalizeKeyPath`-normalized decoded paths. Under that rule a `*` consumes one normalized segment, not one raw path segment. The seed's declare offer still refuses a lossy identity (Task 7's `Pattern` rule) rather than writing a pattern that authorizes a raw spelling or sibling the user did not name.
- Scope decisions are the spec's O1–O8: O1 baseline, O2 per-slug delta, O3 unit, O4 paths-only tier with a seed-only declare offer, O5 options/plugins, O6 https-only credentials, O7 D8/G4 now, O8 v1 permission order.
- A credential never reaches a finding, a log, or disk except through `envsecret`; raw values stay in memory.
- The learn-mode gate (`experimental.learn-mode` / `AGENTS_SANDBOX_EXPERIMENTAL_LEARN_MODE`) stays default-off; nothing here is user-reachable until it is flipped.
- TOML has no transfer policy: it refuses `unsupported-format`. This is #1151's TOML deliverable; the codex policy follow-up owns a real TOML policy, which corrects #1151's "the TOML policy" scope wording.
- No network at run time: the catalogue is embedded and pinned. The generator runs only when the pinned file is refreshed.
- Bounds come from the read-back: 256 KiB `readback.MaxHashedBytes`, 64 depth, 100 000 nodes.
- Dependencies are installed before the config (`specs/onboarding/learn-mode/config-transfer.md` "Applying dependent writes"); `Save all` bypasses no safety condition; a declined secret skips its dependent config.
- Use `make fmt` and `make lint`; never `go fmt` or `go vet`. Focused loop: `go test -tags microsandbox_ffi_path ./internal/configdecode ./internal/keypattern ./internal/modelsdev ./internal/sandbox/readback ./internal/firstrun ./internal/sandbox/analyser ./internal/sandbox/learn`.

## Review Focus

- The seed set is the unit minus `config.json` — `opencode.json` and `opencode.jsonc`; `config.json` is a unit member that is parsed and inspected but never seeded, and neither the user tier nor the declare offer runs for it. When it holds a fixed group (a deny rule, a code selector, an endpoint) it refuses the whole unit as `unit-member-fixed`, so neither it nor `opencode.jsonc` installs. A benign `config.json` is reported as inspected-but-not-seeded and skipped. (Task 7)
- A harness with no reviewed policy still honours a user-declared path (tier-only), while the run reports that automatic transfer is unavailable; without a declared path it writes nothing. (Tasks 3, 9)
- Both spellings of a v1/v2 pair in one unit (`permission` + `permissions`, `plugin` + `plugins`, `snapshot` + `snapshots`, `compaction.reserved` + `compaction.buffer`) refuse as `ambiguous-document`; one spelling is normalized once for the G4 comparison. (Tasks 4, 8)
- A credential-shaped value under a non-credential path (a display name, a permission resource, a `baseURL` host label) must not pass because the path was authorized; the shape rules run before user-tier authorization. The exemptions are deliberate: a `StaticCredential` leaf and the member key at that same path are not used as literals — Task 5 replaces them — so the shape rules skip both. (Tasks 3, 4)
- `Save all` must not approve a D8 provider/key consent, and a declined or failed secret must leave its dependent config uninstalled. (Task 8)
- A first write-back against a verified empty managed baseline (learn mode's core case) admits an addition only through D8 individual consent, not as `writeback-changed` and not silently; a missing (`baseline-missing`) or unrecordable (`baseline-unrecordable`) baseline refuses the write-back instead of becoming first-write. (Task 8)

---

### Task 0: Slice A tail

The umbrella's Slice A tail is the still-open Task 1/3/5 safety work (`2026-11-28-strict-config-transfer.md:32-33`). Only the genuinely missing or partial items are here; verify the already-implemented cases stay green, do not re-add them: the numeric `apiKey` G2 fixture (present at `internal/sandbox/readback/sanitize_test.go:870,873`; only its missing enum case, `apiKey: "deny"`, is added here), duplicate `apiKey` including escaped spellings, Apply decline/remembered-decline/failing-write, preflight conflict, secret-succeeds/config-fails, activation conflict, existing-declaration reuse, static+exposed identity, and per-slug lock/revalidation are present.

**Files:**
- Modify: `internal/sandbox/readback/sanitize_test.go` (deny literal, #897 spellings)
- Modify: `internal/sandbox/readback/read_test.go` (source-order and cross-file identity)
- Modify: `internal/sandbox/readback/observation_test.go` (cross-file duplicate env-var name)
- Modify: `internal/sandbox/analyser/apply.go`, `internal/sandbox/analyser/apply_test.go` (`atomicwrite.ErrInstalled`)
- Modify: `internal/configdecode/transfer.go`, `internal/configdecode/transfer_test.go` (non-finite YAML floats)
- Test: `internal/sandbox/readback/sanitize_test.go`, `read_test.go`, `observation_test.go`, `internal/sandbox/analyser/apply_test.go`, `internal/configdecode/transfer_test.go`

**Interfaces:**
- Consumes: `atomicwrite.WriteFileMode`/`atomicwrite.ErrInstalled`; `configdecode.ParseTransfer`.
- Produces: no new API.

- [ ] **Step 1: Write the failing deny-literal and #897 spelling tests**

`internal/sandbox/readback/sanitize_test.go`. These are written against the shared shape-rule helpers the walker calls (the spelling table and the deny-effect predicate), not against `SanitizeConfig`, so they survive Task 9's deletion of `SanitizeConfig`; the document-level control goes through `readback.Transfer`. If they are instead written through `SanitizeConfig`, Task 9 retargets them onto that helper.
- `TestSanitizeConfigKeepsADenyEffectBesideADenyKey`: a permission mapping with `"deny": "allow"` beside `"git *": "deny"` never rewrites either effect; the accepted output keeps both, and the refusal alternative leaves an existing snippet unchanged. Include a non-conflicting accepted positive control.
- `TestSanitizeConfigRefusesUnprovenSecretSpellings`: a table over `accesstoken`, `clientsecret`, `secretkey`, `access_token=`, a quoted `-e` assignment (`-e "TOKEN=…"`), and case-variant `{name, value}` keys (`{"Name": "TOKEN", "Value": "…"}`) — each refuses with no value in the diagnostic, and a `{"name": "PORT", "value": "8080"}` non-secret control passes.
- Add G2's remaining enum fixture: `apiKey: "deny"` is a credential, not a permission effect, beside the existing numeric `apiKey: 1234`.

- [ ] **Step 2: Write the failing identity tests**

`internal/sandbox/readback/read_test.go`: `TestConflictedEnvVarsIsSourceOrderIndependent` — the same two conflicting credentials in either source order produce the same `credential-conflict`, never first/last resolution. `TestConflictedEnvVarsRefusesOneNameAcrossFiles` — two provider ids that normalize to one env-var name in different source files conflict; a same-name compatible duplicate stays accepted.
`internal/sandbox/readback/observation_test.go`: `TestConflictedEnvVarsSpansStaticAndExposedAcrossFiles` — a static credential and an exposed login key naming one env var with different values conflict across files; equal values with incompatible host scope still conflict.

- [ ] **Step 3: Write the failing applier and parser tests**

`internal/sandbox/analyser/apply_test.go`: `TestApplyReportsInstalledButNotDurable`: a secret write whose `atomicwrite.WriteFileMode` returns an error wrapping `atomicwrite.ErrInstalled` reports the file as installed but not durable, does not roll it back, does not install a dependent config, and does not claim the file was untouched. Add a second case where the managed-config write is the one that returns `ErrInstalled`; the finding reports installed-but-not-durable and the earlier secret remains.
`internal/configdecode/transfer_test.go`: `TestParseTransferRefusesNonFiniteYAMLFloats`: `.inf`, `-.inf`, and `.nan` in a YAML mapping value fail as `invalid-syntax` with no value in the error; a finite `1.5` and a JSON `Infinity`-free document still parse.

- [ ] **Step 4: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/readback ./internal/sandbox/analyser ./internal/configdecode -run 'TestSanitizeConfigKeepsADeny|TestSanitizeConfigRefusesUnproven|TestConflictedEnvVars|TestApplyReportsInstalled|TestParseTransferRefusesNonFinite' -v`
Expected: FAIL — the deny literal is replaced, the spellings pass, source order decides, `ErrInstalled` is treated as a plain failure, and `.inf`/`.nan` parse.

- [ ] **Step 5: Implement the fixes**

In `internal/sandbox/readback`, extend the shape-rule spelling table; never treat a permission effect as a secret candidate (the deny-literal case). Make the conflicting-binding check order-independent and file-spanning before a write is proposed.
In `internal/sandbox/analyser/apply.go`, replace each `err != nil` file-write check with `errors.Is(err, atomicwrite.ErrInstalled)`: on a match, record the path as installed-but-not-durable, keep going as the installed file dictates, never remove or rewrite it, and fail the finding without installing a dependent config.
In `internal/configdecode/transfer.go`, reject `math.IsInf`/`math.IsNaN` YAML floats in `ParseTransfer` as `invalid-syntax` before constructing the node.

- [ ] **Step 6: Run the tests to verify they pass**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/readback ./internal/sandbox/analyser ./internal/configdecode -count=2`
Expected: PASS.

- [ ] **Step 7: Add the cooperating-writer concurrency test**

`internal/sandbox/analyser/apply_test.go`: `TestApplyCoordinatesCooperatingWritersAcrossCheckouts`: two goroutines run `Apply` for the same repo slug from different checkout roots and different agent names, contending on one per-slug secret destination. Assert serialized writes, no lost update, one winner or a compatible merged result, and no raw value in either diagnostic. Run it with `-count=2`.

- [ ] **Step 8: Run the concurrency test and commit**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/analyser -run TestApplyCoordinatesCooperatingWritersAcrossCheckouts -count=2`
Expected: PASS.

```bash
git add internal/sandbox/readback internal/sandbox/analyser internal/configdecode
git commit -m "test(readback): close the Slice A safety tail (#849)"
```

---

### Task 1: Pinned models.dev catalogue

**Files:**
- Create: `internal/modelsdev/catalogue.go`
- Create: `internal/modelsdev/data/catalogue.json` (generated)
- Create: `internal/modelsdev/catalogue_test.go`
- Create: `internal/modelsdev/gen/main.go`, `internal/modelsdev/gen/extract.go`, `internal/modelsdev/gen/extract_test.go`
- Modify: `Makefile` (`modelsdev-catalogue` target)
- Test: `internal/modelsdev/catalogue_test.go`, `internal/modelsdev/gen/extract_test.go`

**Interfaces:**
- Consumes: nothing from earlier tasks.
- Produces:
  ```go
  type Catalogue struct {
      Source       string              `json:"source"`
      FetchedAt    time.Time           `json:"fetchedAt"`
      SourceSHA256 string              `json:"sourceSha256"`
      Providers    map[string]Provider `json:"providers"`
  }
  type Provider struct {
      NPM      string   `json:"npm"`
      APIHost  string   `json:"apiHost"`
      APIPath  string   `json:"apiPath"`
      Models   []string `json:"models"`
      Families []string `json:"families"`
  }
  func Parse(data []byte) (*Catalogue, error)
  func Pin() *Catalogue
  func (c *Catalogue) ProviderFor(id string) (Provider, bool)
  func (c *Catalogue) HasModel(provider, model string) bool
  func (c *Catalogue) HasFamily(family string) bool
  func (c *Catalogue) ProviderBasePath(provider string) (path string, ok bool)
  ```
- Produced by the generator (`package main` in `internal/modelsdev/gen`, with `Extract` and the generator in the same runnable package):
  ```go
  func Extract(raw []byte, sourceURL string, fetchedAt time.Time, sourceSHA256 string) ([]byte, error)
  ```

- [ ] **Step 1: Write the failing extractor tests**

`internal/modelsdev/gen/extract_test.go`, fixture JSON shaped like `models.dev/api.json` (`{"<id>": {"npm": "...", "api": "https://api.example.com/v1", "models": {"<model>": {"family": "..."}}}}`):

- `TestExtractKeepsOnlyPolicyFields`: output parses as a catalogue; the provider's `NPM`, `APIHost`, `APIPath`, model ids and families are kept; a price, a display name, and a limit in the fixture are absent from the output bytes.
- `TestExtractRejectsANonLoopbackHTTPAPIURL`: a provider whose `api` is a non-loopback `http://` URL, or is unparseable, fails with an error naming the provider id.
- `TestExtractAcceptsALoopbackHTTPAPIURL`: `http://localhost:1234/v1` yields `APIHost` `localhost:1234` and `APIPath` `/v1`; `http://127.0.0.1:1234` and `http://[::1]:1234` are accepted too.
- `TestExtractDropsATemplatedAPIURL`: a provider whose `api` is `https://${HOST}/v1`, or whose path carries `${TENANT}`, keeps the provider with its models, families, and `npm`, sets `APIHost`/`APIPath` empty, and does not fail the feed.
- `TestExtractIsDeterministic`: two runs over the same fixture produce identical bytes (providers and models sorted).
- `TestExtractRecordsProvenance`: the output's `source`, `fetchedAt`, and `sourceSha256` equal the arguments.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/modelsdev/gen -run TestExtract -v`
Expected: build failure, `undefined: Extract`.

- [ ] **Step 3: Implement `Extract` and the generator `main`**

`Extract` decodes the upstream document into `map[string]struct{NPM string; API string; Models map[string]struct{Family string}}`, validates each `api` (empty allowed), keeps `Host` and the cleaned `Path`, sorts ids, and marshals the `Catalogue` with two-space indentation. `api` validation accepts `https://` as today and `http://` only when the host is loopback (`net.ParseIP(host).IsLoopback()` for `127.0.0.1`/`::1`, or the host `localhost`); an unparseable URL and a non-loopback `http://` URL fail with the provider id named. models.dev publishes loopback `http://` endpoints for local model servers (e.g. `lmstudio`) and templated URLs, so a URL containing `{` or `}` is not parsed: it contributes no host and no path — the provider keeps its models, families, and `npm` with `APIHost`/`APIPath` empty — and does not fail the feed. This matches the Task 0 record D1 ("templated URLs contribute nothing"). `main` reads `-source` (default `https://models.dev/api.json`), `-out` (default `internal/modelsdev/data/catalogue.json`), fetches over HTTPS, hashes the body with SHA-256, calls `Extract` with `time.Now().UTC()`, and writes the file with `0o644`.

- [ ] **Step 4: Add the make target and generate the pinned file**

```make
modelsdev-catalogue:
	go run ./internal/modelsdev/gen -out internal/modelsdev/data/catalogue.json
```

Run it once, verify the file records the source URL, fetch time, and SHA-256, and commit it.

- [ ] **Step 5: Write the failing catalogue tests**

`internal/modelsdev/catalogue_test.go`:
- `TestParseRejectsMissingProvenance`: a document without `sourceSha256` or `fetchedAt` fails.
- `TestPinLoadsTheCheckedInCatalogue`: `Pin()` returns at least one provider, a non-zero `FetchedAt`, and a 64-hex `SourceSHA256`.
- `TestProviderLookups`: a known provider answers `ProviderFor`; `HasModel(provider, model)` is false for another provider's model; `HasFamily` follows the pinned families.
- `TestProviderBasePath`: an `https://host/v1` API yields `/v1`; a bare host yields `""`; an unknown provider reports `ok=false`.

- [ ] **Step 6: Run the tests to verify they fail**

Run: `go test ./internal/modelsdev -run 'TestParse|TestPin|TestProvider' -v`
Expected: build failure, `undefined: Parse`.

- [ ] **Step 7: Implement the catalogue and embed**

Embed `data/catalogue.json` with `//go:embed`, parse once in `sync.OnceValue`, panic only on a checked-in file that fails to parse (a build-time invariant), and implement the four lookups over the parsed maps.

- [ ] **Step 8: Run the tests to verify they pass**

Run: `go test ./internal/modelsdev ./internal/modelsdev/gen`
Expected: PASS.

- [ ] **Step 9: Commit**

```bash
git add internal/modelsdev Makefile
git commit -m "feat(modelsdev): pin the catalogue the transfer policies read (#849)"
```

---

### Task 2: Segment-glob key-path matcher

**Files:**
- Create: `internal/keypattern/pattern.go`
- Create: `internal/keypattern/pattern_test.go`

**Interfaces:**
- Consumes: nothing.
- Produces:
  ```go
  type Pattern struct{ /* unexported segments */ }
  func Compile(raw string) (Pattern, error)
  func (p Pattern) Match(path []string) bool
  func (p Pattern) String() string
  func NormalizeKeyPath(key string) []string
  ```

- [ ] **Step 1: Write the failing tests**

`internal/keypattern/pattern_test.go`:
- `TestCompileRejectsAPatternWithNoLiteralSegment`: `""`, `"**"`, `"*"`, `"*.**"` fail; `"mcp.*.command"` compiles.
- `TestCompileRejectsMalformedPattern`: `"a..b"`, `"a.***.b"`, `"**a"`, `"a/"` fail.
- `TestMatchLiteralAndOneSegmentWildcard`: `"mcp.*.command"` matches `["mcp","srv","command"]` and not `["mcp","srv","x","command"]`.
- `TestMatchDoubleStarAnyDepth`: `"agent.**.permission"` matches `["agent","build","permission"]` and `["agent","a","b","permission"]`, not `["build","permission"]`.
- `TestMatchIsWholePath`: `"mcp.*"` does not match `["mcp","srv","command"]`.
- `TestMatchNormalizesTheDecodedPath`: `"mcp.*.beginPath"` matches `["mcp","srv","beginPath"]` and `["mcp","srv","begin_path"]`, and `"provider.*.options.apiKey"` matches `["provider","x","options","apiKey"]`; the two raw spellings of one normalized segment match the same pattern.
- `TestNormalizeKeyPathSplitsCaseAndSeparators`: `"mcpServers"`, `"mcp_servers"`, `"mcp-servers"` all normalize to `["mcp","servers"]`; `"APIKey"` normalizes to `["apikey"]`.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/keypattern -v`
Expected: build failure, `undefined: Compile`.

- [ ] **Step 3: Implement the matcher**

Compile splits on `.`; a segment is literal, `*`, or `**`. Validation: a whole-segment `**` only, no empty segment, at least one non-wildcard segment. `Match` is a two-row dynamic program over pattern and path indexes (`*` consumes one normalized path segment, `**` consumes zero or more). There is one normalization rule: `Compile` expands every literal segment through `NormalizeKeyPath`, and `Match` compares the two-row program against `NormalizeKeyPath`-normalized decoded path segments. A literal segment like `apiKey` therefore compiles to the two segments `api`, `key`; a pattern is written over the normalized key path the contract documents. Because `*` consumes one normalized segment, `mcp.*.command` cannot match a server named `myServer` (normalized to `my`, `server`); the user pattern must spell the normalized path. `NormalizeKeyPath` splits on `.`, `_`, `-`, and camel-case boundaries, lowercasing each segment, and never splits a digit run from its neighbours. Because normalization collapses `srv.example` and `srv-example` (and `apiKey` with `api-key`), a pattern built from a decoded segment would authorize raw spellings the user never named; the seed's declare offer therefore refuses an entry whose identity normalization is lossy (Task 7's `Pattern` rule) rather than writing such a pattern. No grammar change.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./internal/keypattern -count=2`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/keypattern
git commit -m "feat(keypattern): add the user path-pattern matcher (#849)"
```

---

### Task 3: Transfer walker, decisions, and refusals

**Files:**
- Create: `internal/sandbox/readback/transfer.go`
- Create: `internal/sandbox/readback/transfer_refusal.go`
- Create: `internal/sandbox/readback/transfer_refusal_test.go`
- Create: `internal/sandbox/readback/transfer_test.go`
- Modify: `internal/sandbox/readback/sanitize.go` (delete the document path once the walker owns it; keep the file compiling for Task 8)

**Interfaces:**
- Consumes: `configdecode.ParseTransfer`/`Encode`; `keypattern.Pattern`.
- Produces:
  ```go
  type Direction int
  const (
      TransferSeed Direction = iota
      TransferWriteBack
  )

  // TransferRefusalReason is the walker's reason code. It is distinct from
  // configdecode.TransferReason, whose four parse codes map onto invalid-syntax,
  // limit-exceeded, ambiguous-document, and unsupported-format at this boundary.
  type TransferRefusalReason string
  const (
      ReasonUnsupportedFormat    TransferRefusalReason = "unsupported-format"
      ReasonInvalidSyntax        TransferRefusalReason = "invalid-syntax"
      ReasonAmbiguousDocument    TransferRefusalReason = "ambiguous-document"
      ReasonUnsupportedFile      TransferRefusalReason = "unsupported-file"
      ReasonUnsupportedPath      TransferRefusalReason = "unsupported-path"
      ReasonUnitMemberFixed      TransferRefusalReason = "unit-member-fixed"
      ReasonExcludedPath         TransferRefusalReason = "excluded-path"
      ReasonValueOutsideDomain   TransferRefusalReason = "value-outside-domain"
      ReasonCredentialUnclassified TransferRefusalReason = "credential-unclassified"
      ReasonCredentialConflict   TransferRefusalReason = "credential-conflict"
      ReasonDependencyMissing    TransferRefusalReason = "dependency-missing"
      ReasonUnauthorizedReference TransferRefusalReason = "unauthorized-reference"
      ReasonWriteBackChanged     TransferRefusalReason = "writeback-changed"
      ReasonBaselineMissing      TransferRefusalReason = "baseline-missing"
      ReasonBaselineUnrecordable TransferRefusalReason = "baseline-unrecordable"
      ReasonLimitExceeded        TransferRefusalReason = "limit-exceeded"
  )

  type Disposition int
  const (
      Allow Disposition = iota
      Refuse
      Unreviewed
      StaticCredential
      AuthorizedReference
  )

  type Decision struct {
      Disposition Disposition
      Reason      TransferRefusalReason
  }

  type PolicyContext struct {
      Direction       Direction
      Document        *configdecode.TransferDocument
      DeclaredEnvVars map[string][]string // env-var name -> hosts a declaration scopes
  }

  type CompareMode int
  const (
      CompareNone CompareMode = iota
      CompareExact            // the value must equal the baseline's
      CompareOrderedGroup     // the ordered group must equal the baseline's
  )

  type ConsentKind int
  const (
      ConsentProvider ConsentKind = iota
      ConsentAPIKey
  )
  type Consent struct {
      Kind     ConsentKind
      Provider string
      Host     string
      // EnvVar is the env-var name a ConsentAPIKey grants, so Apply can write
      // that secret declaration. A declared reference carries its own name
      // (${X_API_KEY} -> X_API_KEY); a literal carries the derived
      // <ID>_API_KEY. A ConsentProvider leaves it empty.
      EnvVar string
  }

  type TransferPolicy interface {
      Name() string
      // Revision identifies the reviewed policy separately from the input-file
      // digest (for example "opencode2/2026-12-03") and is rendered in refusal
      // diagnostics. The evidence version behind it is recorded in the policy's
      // package comment, not used as an acceptance check.
      Revision() string
      FileSupported(path string) bool
      DecidesContainer(path []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision
      Decides(path []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision
      Compare(path []string) CompareMode
      Consent(path []string, node *configdecode.TransferValue) (Consent, bool)
      // SpellingPairs names each v1/v2 pair so the unit pass can detect one
      // spelling in one member file and the other in a sibling.
      SpellingPairs() [][2]string
  }

  type TransferRequest struct {
      Path         string
      Content      []byte
      Agent        string
      Direction    Direction
      UserPatterns []keypattern.Pattern
      DeclaredEnvVars map[string][]string // name -> hosts a declaration scopes
      // AllCredentials is the known-credential set every caller supplies, so a
      // member key equal to a credential value classified from another source
      // file can be refused. The seed fills it from the read-back's static
      // credential set; the analyser fills it from ReadBack.Static.
      AllCredentials []Credential
      // InspectUnitMember parses a policy-unsupported unit member (config.json),
      // runs DecidesContainer/Decides/Compare over it, and never seeds it. A
      // fixed-group path refuses the unit as unit-member-fixed. It produces no
      // seedable content (Content is nil), applies no user tier and adds no
      // Approved location, and never yields a declare offer.
      InspectUnitMember bool
  }

  type TransferRefusal struct {
      Reason TransferRefusalReason
      // Location is already rendered for display: a statically named policy
      // segment or "<key N>". It never holds a decoded key or a value.
      Location []string
  }

  // CredentialReference is a declared, host-scope-checked reference the walker
  // accepted at a credential path (not a literal it replaced). It carries the
  // binding the write-back's D8 consent names.
  type CredentialReference struct {
      Path     []string // the provider.<id>.options.apiKey path
      Provider string
      EnvVar   string
      Hosts    []string
  }

  type TransferResult struct {
      Content      []byte
      // Original is the parsed document before any credential replacement. A
      // write-back compares credential paths against it, so a literal where
      // the managed config holds a reference is seen (D6a).
      Original     *configdecode.TransferDocument
      // Credentials holds the literal replacements (the candidate's
      // ${<ID>_API_KEY}); References holds the declared, host-scope-checked
      // references the walker accepted (the candidate's ${X_API_KEY}). Both
      // are candidate bindings the write-back's D8 consent must cover.
      Credentials  []Credential
      References   []CredentialReference
      Dependencies []string
      Refusals     []TransferRefusal
      // Approved holds the rendered locations the user tier admitted in place
      // of an unsupported-path refusal. It is read by RenderApproved in the
      // seed and write-back diagnostics. It never holds an excluded-path or
      // credential-* location: those are not overridable.
      Approved     [][]string
      // Automatic is false when the harness has no reviewed policy: the walk
      // ran tier-only, so only user-declared paths could be authorized.
      Automatic bool
  }

  func Transfer(req TransferRequest) TransferResult
  func PolicyFor(agentName string) (TransferPolicy, bool)
  // ReferenceForm names the reference forms referenceName recognises.
  type ReferenceForm int
  // referenceName reports the reference form and name when value contains a
  // reference anywhere inside a string, not only as a whole value. Task 3
  // creates it; Task 5 reuses it to collect dependencies and bindings.
  func referenceName(value string) (form ReferenceForm, name string, ok bool)
  // Render renders the per-file refusal. When policyRevision is non-empty it
  // names the reviewed policy revision once at the end.
  func Render(file string, direction Direction, refusals []TransferRefusal, policyRevision string) string
  // RenderApproved renders one "user-approved path <location>" line per
  // admitted location; it is a successful-transfer diagnostic, called only for
  // a successful transfer with a non-empty Approved, never beside a refusal.
  func RenderApproved(file string, approved [][]string) string
  // RenderBaseline renders a baseline-missing/baseline-unrecordable reason once
  // per agent; unlike Render it takes no file and no location.
  func RenderBaseline(agent string, reason TransferRefusalReason) string
  ```

- [ ] **Step 1: Write the failing walker tests**

`internal/sandbox/readback/transfer_test.go`, with a test policy fixture (a small allow/refuse predicate over paths that answers `Allow`/`Refuse`/`Unreviewed`/`StaticCredential`/`AuthorizedReference`, honours `DeclaredEnvVars` host scoping, returns a fixed `Revision()`, and returns an empty `SpellingPairs()`, so the disposition and negative-reference cases below can drive it):
- `TestTransferRunsTierOnlyForAHarnessWithoutAPolicy`: no policy plus one matching pattern approves that leaf and sets `Automatic == false`; a sibling unreviewed leaf still refuses `unsupported-path`.
- `TestTransferWithoutAPolicyAndNoPatternsRefusesEverything`: no policy and no patterns yields only `unsupported-path` refusals and no content.
- `TestTransferRefusesAnAmbiguousDocumentBeforeWalking`: duplicate-key JSON returns `ambiguous-document`, trailing data returns `invalid-syntax`, and neither yields unknown-path refusals.
- `TestTransferCollectsEveryRefusal`: two unreviewed paths yield two `unsupported-path` refusals, in document order.
- `TestTransferRendersDynamicKeysPerDocument`: unnamed keys render `<key 1>`, `<key 2>`, … in document order across the whole document, so a key under a later parent continues the numbering.
- `TestTransferRefusesAnUnknownEmptyContainer`: an empty object/array at an unnamed path refuses; at an allowed path it is allowed.
- `TestTransferAuthorizesAContainerWithItsChildren`: `mcp.srv` (an object) is admitted by `mcp.**` even though the policy marks the container unreviewed, and each child is still walked and must match the pattern too; with `mcp.*` alone the container `mcp.srv` matches and clears, but `mcp.srv.command` does not, so the document still refuses.
- `TestTransferAdmitsOnlyUnsupportedPathsForTheTier`: a credential-bearing refusal and a domain refusal stay refused with the tier present; only `unsupported-path` leaves are admitted and listed in `Approved`.
- `TestTransferRefusesASecretShapedValueUnderAUserPath`: `mcp.srv.command = ["curl", "-H", "Authorization: Bearer …"]` refuses even with `mcp.**` declared.
- `TestTransferRefusesASecretShapedKeyUnderAUserContainer`: `{"settings":{"apiKey":{}}}` with `settings` and `settings.apiKey` declared refuses as `excluded-path`; the empty object has no leaf, so the container's member keys must be shape-checked before it clears.
- `TestTransferRefusesAnUnterminatedOrUnauthorizedReference`: `${X` and `{file:...}` render `unauthorized-reference` where no row authorizes them.
- `TestTransferRefusesAnEmbeddedReference`: a reference inside an otherwise ordinary string refuses `unauthorized-reference` at its leaf — a display name `x-{env:OPENAI_API_KEY}`, a permission resource `git ${REF}`, a `baseURL` `https://{env:HOST}/v1`, a model id `vendor/{file:/etc/key}`, and a member key `{env:KEY}` — not only a whole-value reference.
- `TestTransferInspectsAUnitMemberWithoutSeedingIt`: `InspectUnitMember` parses a `config.json` carrying only `$schema` and reports no refusal, no seedable content (`Content` is nil), and no approved location; a user pattern matching a leaf inside it still adds nothing to `Approved`, so the seed cannot build a declare offer from an inspect-only member; the same call on a document holding `share` or a permission rule refuses `unit-member-fixed`; a non-fixed path still refuses `unsupported-path` or `unsupported-file` as its policy decision dictates.
- `TestRenderApprovedMarksOnlyUnsupportedPathOverrides`: an `Approved` location renders a `user-approved path <location>` line; an `excluded-path` or `credential-*` location never appears in `Approved` and `RenderApproved` never marks it; a refused transfer renders no approved line.
- `TestTransferRefusesAReferenceUnderAUserPath`: a well-formed `${ENVVAR}` under a declared `mcp.**` path stays `unauthorized-reference`; the tier never admits a reference (G1).
- `TestTransferExemptsThePolicyNamedKeyOfAnAuthorizedReference`: a `provider.x.options.apiKey` holding `${X_API_KEY}` whose declaration covers the provider host passes without `excluded-path`; the same member key holding an undeclared `${X}` or `{file:/etc/key}` still refuses, but only with the leaf's own `unauthorized-reference`, never `excluded-path`; a reference-shaped member key under a user-declared path that no policy names still refuses `unauthorized-reference`; and a secret-shaped member key on a path no policy names still refuses `excluded-path`.
- `TestTransferExemptsAStaticCredentialValueFromTheShapeRules`: a token-shaped literal at `provider.x.options.apiKey` — a policy `StaticCredential` — passes the walk without `excluded-path`; the same value at a display name and at a user-declared path still refuses `excluded-path`; and the literal the accepted location carries is the original value, so Task 5 replaces that value with `${X_API_KEY}`.
- `TestRefusalPrecedence`: refusals spanning every class render the highest class only, and the message never contains input text.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/readback -run 'TestTransfer|TestRefusal|TestRender' -v`
Expected: build failure, `undefined: Transfer`.

- [ ] **Step 3: Implement the walker and decisions**

`Transfer` resolves `PolicyFor(req.Agent)`. With a policy, it refuses a policy-unsupported file as `unsupported-file`, unless `InspectUnitMember` is set: then it requires `!FileSupported(req.Path)` to be a member of the harness's merged unit (the caller decides membership) and parses it in an inspect-only mode that never produces seedable content. Without one it runs tier-only: `Automatic` is false, the known formats are file-supported, every path is `Unreviewed`, and only a matching user pattern can authorize an entry. Either way it calls `configdecode.ParseTransfer` and walks the tree in document order. Every object member and container asks `DecidesContainer` then `Decides`; a `Refuse`/`Unreviewed` appends a refusal; `StaticCredential` records the location for Task 5; `AuthorizedReference` records the binding — the reference name, the provider path and id, and the hosts its declaration scopes — so the write-back's D8 consent (Task 8) reads the same binding a literal produces. In `InspectUnitMember` mode a path whose `Compare` is not `CompareNone` appends `unit-member-fixed` and refuses the unit; other refusals keep their own reason, the result is never installed, `Content` is nil, and neither the user tier nor the declare offer runs, so `Approved` stays empty. The tier is applied during the walk: an `Unreviewed` leaf becomes `Approved` when a pattern matches its normalized path, and an `Unreviewed` container is cleared only when a pattern matches the container's path — its member keys are checked first and its children are still walked, each authorized on its own. A leaf or member key that contains a reference anywhere — `${…}`, `{env:…}`, `{file:…}`, or an unterminated opening, in a whole value or embedded inside an ordinary string — stays `unauthorized-reference` even when a pattern matches; the tier admits paths, never references (G1). The shape rules (secret-shaped key or value, credential header or connection string, env/header table entry) run on every value leaf, every dynamic or unnamed member key, and the member keys of a cleared container, whether authorized by a reviewed policy or by the tier; a recognizable credential refuses as `excluded-path`. Two exemptions keep the authorized transform possible. First, a value leaf whose policy decision is `StaticCredential` is never shape-checked: Task 5 replaces it with its `${<ID>_API_KEY}` placeholder, so a literal that happens to look credential-shaped at `provider.<id>.options.apiKey` still reaches the replacement instead of being refused `excluded-path`. Second, the member key at that same path — one whose exact path the reviewed policy statically names — is never shape-checked either, because a reviewed policy is expected to name it and the leaf's own decision carries the reason. A value leaf at an `AuthorizedReference` path is a reference, not a static credential: it is not shape-checked as a literal but still needs its declaration and host scope, and a refused reference keeps its refusal reason — an undeclared `${X}`, a wrong host scope, or a `{file:…}` yields `unauthorized-reference`/`credential-conflict`, never `excluded-path`. `{file:…}` at `apiKey` therefore renders `unauthorized-reference`, matching the spec's refusal texts and Task 5. Every other value leaf — a display name, a permission resource, a user-declared path, any path no policy classifies as `StaticCredential` — is still shape-checked, so the same secret-shaped literal there refuses `excluded-path`, and a numeric or enum-looking `apiKey` the policy does not classify as `StaticCredential` refuses too. Every dynamic or unnamed member key, and every key at a path no policy names, is still shape-checked, so a secret-shaped key there refuses `excluded-path`; a reference at a path no policy authorizes refuses `unauthorized-reference`. A refusal's `Location` is rendered at the moment it is recorded — statically named segments stay literal, every other segment is `<key N>` from one document-level counter — so raw decoded key text never reaches `Render`, a log, or a finding. After the walk it collects `Dependencies` from every reference in the encoded content, introduced or pre-existing, and encodes only when `len(Refusals) == 0`.

- [ ] **Step 4: Implement the refusal rendering**

`transfer_refusal.go`: reason rank table, `Highest([]TransferRefusal) (TransferRefusal, bool)`, `Render(file string, direction Direction, refusals []TransferRefusal, policyRevision string) string` producing the spec's refusal texts. `unit-member-fixed` says the member is part of the merged unit but is not copied, and the fixed group it holds refuses the whole unit; it is distinct from `unsupported-file`, which is a file outside the transfer set. The precedence table carries every reason code, including the write-back-only `baseline-missing` and `baseline-unrecordable`, which sit in the same tier; `harness-unsupported` is not a reason code, so it is absent from the rank table and `Transfer` never returns it in `Refusals` — its report text lives beside `TransferResult.Automatic`. The two baseline codes are the baseline condition, not a path: they are session-level, carry no location, omit the `(at …)` clause, and are rendered once per agent rather than per config file, so they get their own `RenderBaseline(agent string, reason TransferRefusalReason) string` instead of going through the per-file `Render`. `baseline-missing` says the launch baseline was not recorded, no new managed version is installed, and the agent should be started again with learn mode to record one. `baseline-unrecordable` says nothing was recorded because the launch content held a credential that could not be replaced by a secret placeholder, no new managed version is installed, and the value should be moved into `env.secret.yaml` and the agent started again. `Render` receives only the file name, the direction, the already-rendered locations, and the policy revision; it never receives content, a raw key, or a value, and it names the revision once when one is supplied. `RenderApproved(file string, approved [][]string) string` renders one `user-approved path <location>` line per admitted location, one line per entry; it is a successful-transfer diagnostic called only after a successful transfer with a non-empty `Approved`, so it never sits beside a refusal and never marks `excluded-path` or a `credential-*` location.

- [ ] **Step 5: Run the tests to verify they pass**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/readback -run 'TestTransfer|TestRefusal' -count=2`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add internal/sandbox/readback/transfer.go internal/sandbox/readback/transfer_refusal.go \
  internal/sandbox/readback/transfer_test.go internal/sandbox/readback/transfer_refusal_test.go
git commit -m "feat(readback): add the strict transfer walker (#849)"
```

---

### Task 4: The opencode2 policy table

**Files:**
- Create: `internal/sandbox/readback/opencode2_policy.go`
- Create: `internal/sandbox/readback/opencode2_policy_test.go`
- Create: `internal/sandbox/readback/transfer_opencode2_test.go`

**Interfaces:**
- Consumes: `TransferPolicy`, `Decision`, `PolicyContext` (Task 3); `modelsdev.Catalogue` (Task 1); `keypattern.NormalizeKeyPath` (Task 2).
- Produces: `func opencode2TransferPolicy() TransferPolicy` and its `PolicyFor` registration. Predicates, one per non-trivial row: `providerIDOK`, `baseURLAllowed`, `npmMatchesProvider`, `modelReferenceOK`, `permissionRuleAllowed`, `mcpEntryAllowed`, `pluginSelectorAllowed`, `displayNameAllowed`. Each has the signature `func(path []string, value *configdecode.TransferValue, ctx *PolicyContext) Decision`.

- [ ] **Step 1: Write the failing policy tests**

`internal/sandbox/readback/opencode2_policy_test.go`, one test per row family, using catalogue fixtures and the Task 0 record §2 table. Each test asserts the decision for a positive value and for the boundary cases the Task 0 record names:
- `TestOpencode2SchemaRow`: both cited `$schema` URLs are allowed; a third URL is `value-outside-domain`.
- `TestOpencode2ProviderIDGrammar`: `^[a-z][a-z0-9.-]{0,63}$`; `302ai`, `a_b`, and a 65-character id refuse.
- `TestOpencode2NPMFollowsTheProvider`: the provider's snapshot `npm` and `@ai-sdk/openai-compatible` for an off-snapshot provider pass; another provider's `npm` refuses.
- `TestOpencode2BaseURLDomain`: empty/`/`/snapshot-path passes; userinfo, query, fragment, a non-snapshot path, and `http://` for a keyed provider refuse; loopback and host-gateway `http://` pass; every other `http://` refuses, keyed or keyless (O6).
- `TestOpencode2ModelReferenceDomain`: a provider id declared in the document or the snapshot passes; `a/b` as a provider id refuses; a model id outside both refuses.
- `TestOpencode2PermissionRules`: v2 action set minus `mcp.use`/`plugin.use`/`integration.connect`; v1 aliases `bash`/`write`/`patch`/`task`; effects `allow`/`ask`/`deny`; the bounded resource alphabet; `{`/`}`/`$` in a resource refuse; a v1 multi-member object is allowed and keeps order.
- `TestOpencode2FiniteDomains`: booleans, cost 0–1000, limits 0–100 000 000, modalities, interleaved, `share`, `default_agent`, `compaction.buffer`, `shell`; out-of-range values refuse.
- `TestOpencode2ExcludedPaths`: `provider.<id>.options.apiKey` is `StaticCredential`; `mcp.*.headers`, `mcp.*.oauth`, `mcp.*.environment`, model `headers`, and credential-named model `options` refuse as `excluded-path`; a numeric or enum-looking `apiKey` refuses.
- `TestOpencode2UnreviewedPaths`: any other `options` member, `plugins` selectors, local `mcp`, every remote `mcp.<name>` entry until the D7 path list exists, `agent`, `command`, `instructions`, and unknown top-level keys are `Unreviewed`.
- `TestOpencode2FileSet`: `opencode.json`/`opencode.jsonc` are supported; `config.json` is a unit member but not a supported seed file, so `Transfer` without `InspectUnitMember` reports it `unsupported-file` and the unit pass inspects it; `opencode.json5`, `opencode.yaml`, and `opencode.yml` are `unsupported-file` and are not refused by the unit; another `opencode*.json*` name is `unsupported-file`. `SpellingPairs()` returns the four v1/v2 pairs.
- `TestOpencode2V1V2PairsAreAmbiguous`: one document carrying both spellings of a pair refuses as `ambiguous-document`; `opencode2Spelling` reports the v2 spelling for the write-back comparison.
- `TestOpencode2ShapeRulesAddRefusals`: a token-shaped display name, a credential header inside a permission resource, and a secret-shaped `baseURL` host label each refuse, so a reviewed domain does not authorize a recognizable credential.
- `TestOpencode2G4AndConsentRows`: the `Compare` mapping covers exactly G4's groups (permissions as an ordered group; `npm`, `plugins`, `shell`, `baseURL`, `apiKey` references, every `mcp.*`, `share`, `default_agent`, `formatter`, `lsp`), and `Consent` reports `ConsentProvider` for a provider entry the baseline lacks, for a `model`, `small_model`, or `websearch.provider` that names a provider the baseline lacks (even when that provider is keyless and the candidate adds no `provider` entry or `apiKey`), and `ConsentAPIKey` for an `apiKey` it lacks — whether the candidate supplies that key as a literal (transformed to `${<ID>_API_KEY}`) or as a declared reference (`${X_API_KEY}`); `Consent` keys on the path, not the value form, so both produce the same individual consent. The policy's `Consent` fills only `Kind` and `Provider` — a `model`, `small_model`, or `websearch.provider` value supplies the targeted provider id, and a provider entry supplies its dynamic id — and leaves `Host` and `EnvVar` empty. The write-back comparison (Task 8 Step 5) fills `Host` from the merged endpoint (the provider's merged `baseURL` host when present, else the snapshot `api` host) and `EnvVar` from the candidate binding (the reference's name, or the literal's derived `<ID>_API_KEY`); the path decides *that* a key is consented, not which env var it binds. `websearch.provider` values `false` and `"random"` name no provider and produce no consent (O7).

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/readback -run 'TestOpencode2' -v`
Expected: build failure, `undefined: opencode2TransferPolicy`.

- [ ] **Step 3: Implement the policy**

`opencode2_policy.go` implements `TransferPolicy` with a switch on `path[0]` and delegated predicates. Its package comment records the evidence context: the policy rows were probed against opencode2 v2.2.5 and apply to the supported schema context, not to a version boundary; the current release must be re-probed (`opencode debug config`, `debug agents`) before the comment or a fixture claims it (the tree's current post-GA sample is 2.2.6). `Revision()` returns `"opencode2/2026-12-03"`, a reviewed revision identity separate from the input digest, and refusal diagnostics render it. The policy embeds the catalogue from `modelsdev.Pin()`. The two spellings normalize through one helper (`opencode2Spelling(path) (v2 []string, ok bool)`) so the G4 comparison uses v2 names and the unit pass can detect a pair split across files: `SpellingPairs() [][2]string` names each pair (`{"permission","permissions"}`, `{"plugin","plugins"}`, `{"snapshot","snapshots"}`, `{"compaction.reserved","compaction.buffer"}`), and a policy helper maps an existing key set to its v2 spelling. `Compare` and `Consent` are a second switch over the same paths: `CompareOrderedGroup` for `permission`/`permissions` and `agent.<name>.permission(s)`, `CompareExact` for the remaining G4 paths, `CompareNone` elsewhere; `Consent` reports `ConsentProvider` for a provider entry, for the `model`/`small_model`/`websearch.provider` provider-target rows (a whole-value read the write-back comparison turns into consent only when the baseline lacks that provider), and `ConsentAPIKey` for a credential path. Being part of the policy, this table is reviewed against the Task 0 record G4, not inferred in the analyser. Domain facts come from the Task 0 record §2; no predicate invents a host table.

- [ ] **Step 4: Add the whole-config fixtures**

`transfer_opencode2_test.go` carries the journey's `opencodeProviderDocument`, a quoted JSONC copy of the two `docs/configuration/agent.md` permission examples, the probe cases from the Task 0 record §1, and the refused real-config shape (local MCP only) as table cases through `Transfer`.

- [ ] **Step 5: Run the tests to verify they pass**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/readback -run 'TestOpencode2|TestTransferOpencode2' -count=2`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add internal/sandbox/readback/opencode2_policy.go internal/sandbox/readback/opencode2_policy_test.go \
  internal/sandbox/readback/transfer_opencode2_test.go
git commit -m "feat(readback): add the reviewed opencode2 transfer policy (#849)"
```

---

### Task 5: Credential replacement, references, and dependencies

**Files:**
- Create: `internal/sandbox/readback/transfer_credentials.go`
- Create: `internal/sandbox/readback/transfer_credentials_test.go`
- Modify: `internal/sandbox/readback/transfer.go`

**Interfaces:**
- Consumes: the walker's `StaticCredential`/`AuthorizedReference` locations (Task 3); `envsecret.PlaceholderFor`, `envsecret.SecretSpec`.
- Produces:
  ```go
  func credentialForNode(path []string, node *configdecode.TransferValue, provider string, hosts []string) Credential
  func replaceTransferNode(root *configdecode.TransferValue, path []string, placeholder string) bool
  func hostsForProvider(node *configdecode.TransferValue, provider string, catalogue *modelsdev.Catalogue) []string
  ```
  `referenceName` is created in Task 3 and reused here; Task 5 adds no second implementation. `TransferResult.References` (Task 3) gains no new function: Task 5 populates it.

- [ ] **Step 1: Write the failing tests**

`internal/sandbox/readback/transfer_credentials_test.go`:
- `TestTransferReplacesAStaticKeyAtItsLocation`: `provider.x.options.apiKey` becomes `${X_API_KEY}`, the returned credential carries `Path`, `Provider`, `EnvVar`, `Hosts`, and the member order is unchanged; the literal reaching replacement is the token-shaped value Task 3 exempts from the shape rules, so the walk accepts it and the replacement runs.
- `TestTransferRefusesAnEqualValueElsewhere`: the same value in a display name refuses the candidate rather than replacing it.
- `TestTransferRefusesAnUnresolvableProviderHost`: a provider with no `baseURL` and no snapshot `api` host refuses `credential-unclassified`.
- `TestTransferAcceptsADeclaredReferenceOnlyAtAPIKey`: `${X_API_KEY}`/`{env:X_API_KEY}` at `apiKey` pass when the declaration's hosts cover the provider host; at a display name they refuse `unauthorized-reference`.
- `TestTransferRefusesAFileReferenceAtAPIKey`: `{file:/etc/key}` refuses `unauthorized-reference`.
- `TestTransferRefusesAKnownCredentialUsedAsAKey`: a member key whose decoded text equals a value classified as a credential elsewhere (for example an MCP server named `opaquevalue123` where `provider.x.options.apiKey` holds the same value) refuses `credential-unclassified`, value-free, and no key is written. Add the cross-file case: a credential classified from another source file and supplied only through `TransferRequest.AllCredentials` is refused the same way, and the same key with no matching credential is walked normally.
- `TestTransferRefusesAnEmbeddedReferenceAtEveryValuePosition`: the display-name, permission-resource, `baseURL`, model-id, and member-key fixtures from Task 3 Step 1 each refuse `unauthorized-reference`; the same strings with the opener made inert (`env:HOME` without braces) remain ordinary literals.
- `TestTransferRefusesAReferenceWithAWiderOrNarrowerScope`: a declaration covering a different host refuses `credential-conflict` on the seed.
- `TestTransferSharesOneSecretAcrossProvidersOnOneHost`: two providers on one host may reuse one name and host scope.
- `TestTransferCollectsEveryReferenceAsADependency`: a pre-existing `${ENVVAR}` in the authorized content is listed, not only substituted names.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/readback -run 'TestTransfer' -v`
Expected: build failure, `undefined: replaceTransferNode`.

- [ ] **Step 3: Implement replacement, references, and dependencies**

The walker collects credential decisions and calls `replaceTransferNode` for each; identical records for one path coalesce, a conflicting record refuses. A leaf the walk exempted from the shape rules by its `StaticCredential` decision is exactly what replacement consumes; a value at any other path that the shape rules refused never reaches here. Each `StaticCredential` replacement appends a `Credential` to `TransferResult.Credentials`; each accepted `AuthorizedReference` location (its declaration and host scope already checked by D6a, unchanged) appends a `CredentialReference` to `TransferResult.References` carrying the provider id, the env-var name, and the hosts that cover it. The `References` entry is a candidate binding, not a literal: it is what the write-back's D8 consent names for a provider whose key the candidate binds by declaration rather than by a literal it transformed. `referenceName` (created in Task 3, reused here) scans every decoded string value and every member name for any occurrence of the three reference forms and an unterminated opener, not only a whole-value match, so an embedded `{env:HOME}` in a display name, a permission resource, a `baseURL`, a model id, or a member key is a reference; every other string is a literal. `hostsForProvider` returns the provider's `baseURL` host, else the snapshot `api` host. After replacement, every member key in the output is compared with every value in `TransferResult.Credentials` and in `TransferRequest.AllCredentials` (the caller-supplied known-credential set: the seed passes the read-back's static credentials, the analyser passes `ReadBack.Static`): a decoded key equal to a known credential value refuses `credential-unclassified` rather than being rewritten, because a key is identity, not a replaceable location. A pre-existing reference is checked by the same declaration and host-scope lookup as an introduced one (through `Dependencies`); recognising the reference form grants nothing. The dependency list is every reference in the encoded content, introduced or pre-existing, and it is the authoritative requirement list for both entry points: the seed's `admit` and the write-back's `RequiresEnvVars` consume `Dependencies`, not the credential list.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/readback -run 'TestTransfer' -count=2`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/readback/transfer_credentials.go internal/sandbox/readback/transfer_credentials_test.go \
  internal/sandbox/readback/transfer.go
git commit -m "feat(readback): replace credentials and resolve references in the transfer (#849)"
```

---

### Task 6: `learn.safe-key-patterns` user tier

**Files:**
- Create: `internal/learnpatterns/patterns.go`
- Create: `internal/learnpatterns/patterns_test.go`
- Test: `internal/learnpatterns/patterns_test.go`

**Interfaces:**
- Consumes: `keypattern.Compile` (Task 2); `configpaths.ConfigScopes`; `configdecode.FindFile`/`DecodeFile`; `viperconfig.WriteSettingAt`; `projectguard.Install` (test fixture).
- Produces:
  ```go
  type Diagnostic struct {
      Scope  string // "project", when the entry is ignored
      Entry  string // the raw pattern, never a value
      Reason string
  }
  type Set struct {
      Patterns    []keypattern.Pattern
      Diagnostics []Diagnostic
  }
  func Load(paths configpaths.ConfigPaths, slug, agentName string) Set
  func Append(paths configpaths.ConfigPaths, slug, agentName string, raw []string) error
  ```

- [ ] **Step 1: Write the failing tests**

`internal/learnpatterns/patterns_test.go`:
- `TestLoadReadsGenericAndPerSlugUserScopes`: a pattern in either user scope compiles; both are returned.
- `TestLoadRejectsAnInvalidPattern`: `"**"` produces a diagnostic and is not in `Patterns`.
- `TestLoadIgnoresAProjectEntryAndDiagnoses`: `Load` ignores a project-layer `learn.safe-key-patterns.opencode2: ["**"]` written to the project scope, returning no patterns and no error, and exactly one diagnostic naming the project scope; the per-slug user-scope invalid-pattern test remains for the same value in a user scope.
- `TestAppendWritesThePerSlugUserScope`: `Append` adds `learn.safe-key-patterns.<agent>` to the per-slug config file and does not duplicate an existing entry.
- `TestAppendRefusesANonYAMLUserConfig`: with an existing `config.jsonc` (or `config.json`) in the per-slug scope, `Append` returns a value-free error naming the config file and format and telling the user to declare the path in the per-slug `config.yaml`; it writes nothing and does not modify the JSON/JSONC file.
- `TestAppendRejectsAnUncompilablePattern`: `Append` with `"**"` returns an error naming the harness key and writes nothing; the error does not echo the raw pattern.

The project-entry coverage lives in `internal/learnpatterns/patterns_test.go`, not in `internal/viperconfig/load_test.go`: `viperconfig`'s tests are `package viperconfig`, and a test there cannot call `Load` because `learnpatterns` imports `viperconfig` for `WriteSettingAt` — an import cycle. The project-scope fixture writes the entry and then installs the project approval, because `configdecode.DecodeFile` reads through `projectguard`: compute the file's SHA-256 and call `restore := projectguard.Install([]string{paths.ProjectConfigDir()}, map[string]projectguard.Approval{absPath: {Digest: hexDigest}})` around the `Load` call, with `defer restore()`. An unapproved project read (`projectguard.ErrNotApproved`) is a shadowed-project diagnostic, not a hard failure: `Load` returns the same single project-scope diagnostic, because the tier ignores the project layer either way. Validation does not run on the merged config, which cannot tell the project layer it must ignore from a user layer; validating there would fail every launcher command on a project entry that the tier already drops.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/learnpatterns -run 'TestLoad|TestAppend' -v`
Expected: build failure, `undefined: Load`.

- [ ] **Step 3: Implement the tier store**

`Load` iterates `configpaths.ConfigScopes(paths, slug)`, reads each scope's `config.<ext>` through `configdecode.FindFile`/`DecodeFile`, and reads the nested `learn.safe-key-patterns.<agent>` list. A generic-user or per-slug-user entry compiles into `Patterns`; a project-scope entry is dropped with one diagnostic; an invalid user entry is dropped with a diagnostic naming the scope and the raw pattern, and never authorizes a path. A `projectguard.ErrNotApproved` on the project scope produces the same shadowed-project diagnostic, not a failure; a user-scope read error produces a scope-named diagnostic. `Append` compiles every raw pattern first, reads the per-slug scope's current list and its file format, and writes through `viperconfig.WriteSettingAt(scope.Dir, []string{"learn", "safe-key-patterns", agentName}, merged)`. `WriteSettingAt` edits YAML only, so when the per-slug config file is `config.json`/`config.jsonc` `Append` refuses before writing with a value-free error that names the file and format and tells the user to declare the path in that scope's `config.yaml` (which `Load` also reads). A pattern `Append` cannot compile is rejected before any write, with an error that names the harness key and omits the raw pattern.

- [ ] **Step 4: Validate the user scope, not the merged config**

Validation happens where the scope is known, not in `viperconfig`'s `NewResolver`/`validate`. `learnpatterns.Load` validates each user-scope entry and drops an invalid one with its diagnostic; `Append` rejects an uncompilable pattern before writing. The tests live in `learnpatterns` so they can call `Load` without the `viperconfig` ↔ `learnpatterns` import cycle; `viperconfig` itself does not validate `learn.safe-key-patterns`. In particular `validate.go` does not validate `learn.safe-key-patterns`: it runs on the merged viper config, which includes the project layer that `Load` must ignore, and it runs for every launcher command even when learn mode is off — so a project entry like `["**"]` must not fail launcher config loading. The consequence is that an invalid user entry is dropped with a diagnostic and never authorizes a path; it does not fail the whole launcher config for unrelated commands.

- [ ] **Step 5: Run the tests to verify they pass**

Run: `go test ./internal/learnpatterns -count=2`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add internal/learnpatterns
git commit -m "feat(learn): add the user-authorized path tier (#849)"
```

---

### Task 7: First-run seed through the strict transfer

**Files:**
- Modify: `internal/firstrun/host.go`, `internal/firstrun/host_test.go` (probe the unit member `config.json`)
- Modify: `internal/firstrun/seed.go`
- Modify: `internal/firstrun/seed_test.go`
- Modify: `cmd/agents-sandbox/commands_cli.go`
- Modify: `cmd/agents-sandbox/commands_cli_test.go` (the seed call site and its prompts)
- Test: `internal/firstrun/seed_test.go`, `internal/firstrun/host_test.go`, `cmd/agents-sandbox/commands_cli_test.go`

**Interfaces:**
- Consumes: `readback.Transfer` (Tasks 3–5); `learnpatterns.Load`/`Append` (Task 6); `agent.AsConfigMerger(profile).ConfigFileNames()`.
- Produces:
  ```go
  type DeclareOffer struct {
      Agent    string
      HostPath string
      // Paths are display-only: the declarable refusals' rendered locations,
      // e.g. ["mcp", "<key 1>"]. Use Pattern for the pattern to append.
      Paths   [][]string
      decoded [][]string // decoded key paths, parallel to Paths
  }
  // Pattern returns the dot-joined key pattern the Paths entry at index would
  // append; it comes from the decoded path (Paths can hold a "<key N>" that
  // cannot match the document), one segment per component via
  // keypattern.NormalizeKeyPath. ok is false for an out-of-range index, and for
  // any entry whose normalization is not the identity for every segment: each
  // decoded segment must be non-empty, not "*" or "**", and
  // NormalizeKeyPath(segment) must return exactly that same one-segment slice —
  // no splitting on ".", "_", or "-", no camel-case split, no case change.
  // The user tier matches the normalized key path, so "srv.example" and
  // "srv-example" share one normalized pattern; an offer built from a lossy
  // normalization would authorize a raw spelling the user never named, and it
  // cannot know the user meant both. A wildcard segment would do the same to a
  // sibling. The caller must not append such an entry.
  func (o DeclareOffer) Pattern(index int) (pattern string, ok bool)
  type SeedOptions struct {
      Patterns []keypattern.Pattern
      // Declare runs the point-of-refusal offer. nil means non-interactive: it
      // writes no pattern and does not re-walk. On acceptance, append
      // offer.Pattern(i) for each accepted entry, not offer.Paths, so the
      // re-walk matches the decoded paths.
      Declare func(DeclareOffer) (raw []string, accepted bool)
  }
  func SeedFromHost(f Facts, paths configpaths.ConfigPaths, hostHome string, opts SeedOptions) (SeedResult, error)
  ```
  `SeedResult` gains `InspectedOnly []string` (the unit members parsed but not seeded, i.e. a benign `config.json`); the harness report for a no-policy run travels in the seed's aggregated error, once, not as a second field; `cmd/agents-sandbox/commands_cli.go` reads `InspectedOnly` after `SeedFromHost`, prints the harness report from the returned error once, and renders the inspected-only skip once as a value-free line (the error is the one reporting point: the per-file refusal, the per-run unsupported-harness report, and the aggregate skip list; the slice is the benign inspect-only skip, not a refusal).

- [ ] **Step 1: Write the failing seed tests**

`internal/firstrun/seed_test.go`:
- `TestSeedTransfersTheOpencode2Unit`: an `opencode.jsonc` with a provider literal and a permission rule is installed with `${PROVIDER_API_KEY}` and the rule in source order; the secret is written to `env.secret.yaml`.
- `TestHostFilesProbeTheMergedUnitNotTheSnippetPattern`: `Facts.HostFiles` includes a host `config.json` beside `opencode.jsonc` because the probe uses the merger's `ConfigFileNames()` membership; `HostSourceHash` differs for a host holding a `config.json` from the same host without one, and an `opencode.json5` is listed for an `unsupported-file` report but is not a unit member.
- `TestSeedRefusesTheWholeUnit`: an `opencode.json` with a duplicate key and a valid `opencode.jsonc` beside it installs neither, and the error names the refused file.
- `TestSeedRefusesTheWholeUnitForConfigJSONWithAFixedGroup`: a host `config.json` holding a permission rule plus a valid `opencode.jsonc` installs neither, and the error names `config.json` as `unit-member-fixed` (O3). The member is parsed with `TransferRequest.InspectUnitMember`, never seeded.
- `TestSeedSkipsABenignConfigJSON`: a `config.json` holding only `$schema` is reported as inspected-but-not-seeded (`SeedResult.InspectedOnly` holds the path and the CLI renders the skip once) while `opencode.jsonc` installs; O3 refuses the unit only for a fixed-group member.
- `TestSeedReportsAnUnsupportedJSON5Sibling`: an `opencode.json5` beside a valid `opencode.jsonc` reports `unsupported-file` for the JSON5 file but still installs the unit; the JSON5 file is not a member.
- `TestSeedRefusesAV1V2PairSplitAcrossTheUnit`: `permission` in `opencode.json` and `permissions` in `opencode.jsonc` refuse the unit as `ambiguous-document`.
- `TestSeedRequiresAPreexistingReferenceDeclaration`: an `opencode.jsonc` whose only reference is a pre-existing `${EXISTING}` refuses until a compatible user-scope declaration exists; with one it installs and writes no new secret.
- `TestSeedOffersToDeclareOnlyUnsupportedPaths`: a local `mcp` server named `srv` yields a `DeclareOffer` whose `Paths[0]` is `mcp.<key 1>` (display) while `Pattern(0)` is `mcp.srv` (the decoded path); an `excluded-path` refusal yields no offer; a benign `config.json` holding one unreviewed path yields no offer and no `user-approved` line, because the inspect-only member never runs the tier or the offer.
- `TestSeedRefusesANormalizationAmbiguousOffer`: two servers keyed `srv.example` and `srv-example` both make `Pattern` return `ok == false` — normalization collapses both to the same segment sequence, so no pattern is written for either, and a value-free diagnostic is reported for each; a server named `srv` yields `mcp.srv` from `Pattern` in the same run.
- `TestSeedDoesNotOfferAWildcardSegment`: a server whose decoded segment is `**` (a key like `**`) yields an offer whose `Pattern(0)` reports `ok == false` — never a pattern that authorizes its siblings — and acceptance writes no pattern and reports a value-free diagnostic; the unrepresentable entry may still be rendered as `mcp.<key 1>`, but no pattern reaches `learnpatterns.Append`.
- `TestSeedWritesTheDeclaredPatternOnAcceptanceAndReWalks`: an accepting `Declare` gets `mcp.srv` — the decoded pattern, not the rendered `mcp.<key 1>` — appended to the per-slug scope, and the same run then installs the file.
- `TestSeedReportsARefusedAppendAndRePreparesWithoutThePattern`: a `learnpatterns.Append` that refuses (a per-slug `config.jsonc` it cannot edit) is reported value-free — no raw key, no pattern, no secret — and the re-prepare runs without the pattern, so the file is still walked once and the path stays refused rather than the run failing or silently installing unreviewed content.
- `TestSeedReportsAUserApprovedPath`: after the re-walk installs the file, the diagnostic names the `user-approved path mcp.srv`; the same run with an `excluded-path` refusal never produces that marker.

`cmd/agents-sandbox/commands_cli_test.go`: `TestCLISeedRunsTheDeclareOfferOnlyInteractively` — an interactive first run prompts once and a non-interactive run does not. `TestCLISeedPrintsTheUnsupportedHarnessReportOnce` — a no-policy harness prints one report line, carried in the seed's returned error, and no duplicate per-file skip. `TestCLISeedReportsTheInspectedUnitMember` — a benign `config.json` beside a seeded `opencode.jsonc` prints one inspected-but-not-seeded line from `SeedResult.InspectedOnly` and still reports the install.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/firstrun ./cmd/agents-sandbox -run 'TestSeed|TestHostFiles|TestCLISeed' -v`
Expected: build failure, `unknown field opts`.

- [ ] **Step 3: Replace sanitization with the transfer**

`prepareHostFile` calls `readback.Transfer` with `Direction: TransferSeed`, the resolved patterns, `AllCredentials` from the read-back's static credential set, and the declared env vars (from `envsecret` across user scopes). It stores `TransferResult` in `preparedFile`; `placeholderStaticValues` and the `readback.ClassifyConfigContent` pre-check are removed here (the transfer classifies). `seedCandidates` and `firstrun.Facts.HostFiles` treat the harness's unit as one unit. The probe set is `agent.AsConfigMerger(profile).ConfigFileNames()` (six names); the unit is that set intersected with the three names the harness merges (`config.json`, `opencode.json`, `opencode.jsonc`); the seed set is the unit minus `config.json`. `seedableHostFile` in `internal/firstrun/host.go` uses the probe set (not `agent.MergesSnippetName`), so a host `config.json` reaches `Facts.HostFiles` (and changes `HostSourceHash`, re-arming the first-run decision for such hosts) and an `opencode.json5` is listed for its `unsupported-file` report; installation uses the seed set, so `config.json` is never installed and json5/yaml/yml are not unit members. `config.json` is parsed with `InspectUnitMember: true`, its fixed (`Compare`-not-`CompareNone`) paths refuse the whole unit as `unit-member-fixed` (O3's "holding G4-class content"), and a benign `config.json` is reported through `SeedResult.InspectedOnly` as inspected-but-not-seeded and skipped while the seed-set files install; the user tier and the declare offer do not run for it. The unit pass also parses each member and refuses the unit as `ambiguous-document` when `SpellingPairs()` finds the v1 and v2 spellings of one pair split across files. `admit` decides every name in `TransferResult.Dependencies`, not the credential list, so a pre-existing reference needs its declaration like an introduced one. When any member refuses, `installHostFile` skips the whole unit with `Render(file, direction, refusals, policy.Revision())`. On a successful transfer with a non-empty `Approved`, the run prints `RenderApproved`. The declare offer runs after the prepare pass over seed-set files only: if every refusal for such a file is `unsupported-path`, build a `DeclareOffer` whose `Paths` holds the rendered locations for display and whose unexported `decoded` holds the corresponding decoded key paths, then call `opts.Declare`. On acceptance, build the appended patterns from `offer.Pattern(index)` over the accepted entries. Any `Pattern(index)` that reports `ok == false` — a normalization that is not the identity for every decoded segment (an empty, `*`, or `**` segment, or one `NormalizeKeyPath` would split or lowercase, so two raw spellings share the pattern) — is skipped rather than appended. The offer never writes a lossy or wildcard pattern that could authorize a raw spelling or sibling the user never named, and the run reports it as a value-free diagnostic (no raw key, no pattern). The appended pattern is built from each identity-normalized decoded path, so the re-walk matches the same normalized key path it matches against. Pass the appended patterns to `learnpatterns.Append`; a refused `Append` is reported value-free (no raw key, no pattern, no secret) and the same file is re-prepared once without the pattern, so the path stays refused instead of the run failing or installing unreviewed content.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test -tags microsandbox_ffi_path ./internal/firstrun ./cmd/agents-sandbox -run 'TestSeed|TestHostFiles|TestCLISeed' -count=2`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/firstrun cmd/agents-sandbox
git commit -m "feat(firstrun): seed opencode2 through the strict transfer (#849)"
```

---

### Task 8: After-run write-back baseline, delta, and consent

**Files:**
- Create: `internal/sandbox/readback/transfer_writeback.go`
- Create: `internal/sandbox/readback/transfer_writeback_test.go`
- Create: `internal/configmerge/layers.go`, `internal/configmerge/layers_test.go`
- Modify: `internal/configmerge/merge.go` (layered build with ownership)
- Modify: `internal/sandbox/reprovision/config_files.go`, `internal/sandbox/reprovision/main_config.go` (export the resolved managed-config layer set and `mainConfigContent`)
- Create: `internal/sandbox/analyser/managed_effect.go`, `internal/sandbox/analyser/managed_effect_test.go` (the `ManagedEffect` adapter; `reprovision` must not import `analyser`)
- Modify: `internal/sandbox/prepare/prepare.go` (expose the provisioned merged config)
- Modify: `internal/sandbox/session/run.go` (pass the provisioned snapshot to `learn.CaptureBaseline`)
- Modify: `internal/sandbox/learn/run.go` (capture and persist the baseline snapshot)
- Modify: `internal/sandbox/state/learn_session.go` (record the snapshot for replay)
- Modify: `internal/sandbox/state/schema.go`, `internal/sandbox/state/schema_test.go` (schema 7 with the pinned `learn.agent_config_path`/`learn.agent_config_state` fields)
- Modify: `cmd/agents-sandbox/commands_config.go` (replay passes the recorded snapshot)
- Modify: `internal/sandbox/analyser/managed_config.go`, `internal/sandbox/analyser/finding.go`, `internal/sandbox/analyser/apply.go`
- Modify: `internal/sandbox/learn/analyse.go`, `internal/sandbox/learn/prompt.go`, `internal/sandbox/learn/session_state.go` (clear the snapshot with the record)
- Modify: `internal/sandbox/learn/prompt_test.go` (retarget or delete the tests `PreserveForReplay` no longer owns)
- Modify: `.operator-shared/specs/state/state-model.md` (the additive `LearnSession` fields and the schema-7 entry)
- Test: `internal/configmerge/layers_test.go`, `transfer_writeback_test.go`, `analyser/managed_config_test.go`, `analyser/apply_test.go`, `analyser/managed_effect_test.go`, `learn/analyse_test.go`, `learn/run_test.go`, `learn/session_state_test.go`, `learn/prompt_test.go`, `state/schema_test.go`, `session/run_test.go`, `cmd/agents-sandbox/cli_config_test.go`

**Interfaces:**
- Consumes: `Transfer` (Tasks 3–5); `configmerge`; `reprovision.ResolveConfigSource` (primary vs legacy config dir); `learnpatterns.Load`.
- Produces:
  ```go
  // package configmerge
  type SnippetLayer struct {
      Dir           string
      CandidateName string // replaces (or adds) this file in the layer
      Candidate     []byte
  }
  // Ownership keys a decoded key path with ownedPathKey (length-prefixed per
  // segment, like readback.credentialPathKey) -> index of the layer that sets it.
  // A NUL join is ambiguous because a decoded key may contain U+0000.
  type Ownership map[string]int
  func ownedPathKey(path []string) string
  // OwnedPaths decodes an Ownership map back to decoded key paths in a
  // deterministic order, for a consumer that must report or re-key them
  // (ManagedEffect.Proposed's owned [][]string).
  func OwnedPaths(ownership Ownership) [][]string
  func BuildLayers(configPath, pattern string, layers []SnippetLayer) (MergedConfig, Ownership, error)

  // package reprovision
  type ManagedConfigLayers struct {
      ConfigPath  string
      Pattern     string
      // Layers holds the resolved generic, per-slug, and project (gated)
      // snippet layers. Only when no snippet exists does it also hold the host
      // drop-in fallback, at index 0 (the base). BuildLayers merges in slice
      // order and always appends the candidate layer above the rest: it
      // substitutes its per-slug file when a snippet exists, otherwise it sits
      // above the drop-in base.
      Layers      []configmerge.SnippetLayer
      // CandidateAt is the candidate layer's index: the per-slug index when a
      // snippet exists, otherwise the appended index above the drop-in base.
      CandidateAt int
      // DropInAt is 0 when no snippet exists and the host drop-in is the
      // baseline, else -1. Without it BuildLayers would treat every drop-in
      // key as removed.
      DropInAt    int
  }
  // ManagedConfigLayersFor takes the resolved paths: the project layer is
  // absent when paths were wrapped with configpaths.WithoutProjectLayer. The
  // provisioned drop-in (ConfigFiles.ProvisionedMainConfig) becomes a
  // SnippetLayer when no snippet exists.
  func ManagedConfigLayersFor(paths configpaths.ConfigPaths, agentName, configSlug string, provisionHostConfig bool) (ManagedConfigLayers, error)

  // package learn
  // AgentConfigSnapshot is the launcher content the run provisioned as the
  // agent's main config (merged snippets, or the host drop-in fallback),
  // captured before the agent could edit the VM home (O1). Content holds no raw
  // credential: classified literals are placeholders before it is persisted.
  type AgentConfigSnapshot struct {
      Path    string
      Content []byte
      // State records whether the content is present, verified empty,
      // missing (no record, including one written before the field existed),
      // or unrecordable (the capture refused to persist a credential it could
      // not replace, so nothing was stored).
      State   state.LearnBaselineState
  }

  // package state
  // LearnBaselineState records how the run-start managed config was captured.
  // The zero value means no baseline was recorded — a record written before this
  // field existed (a legacy or partially upgraded state), or one that carries an
  // explicit "capture never ran" marker — so it never reads as a verified empty
  // baseline. A crash inside capture leaves no record at all.
  type LearnBaselineState string
  const (
      LearnBaselineMissing      LearnBaselineState = ""            // zero value
      LearnBaselineEmpty        LearnBaselineState = "empty"
      LearnBaselinePresent      LearnBaselineState = "present"
      LearnBaselineUnrecordable LearnBaselineState = "unrecordable"
  )

  // Analysis gains AgentConfig AgentConfigSnapshot. learn.CaptureBaseline takes
  // the snapshot so it is persisted before attach; the live analysis reuses the
  // Run's in-memory copy.
  // state.LearnSession gains AgentConfigPath string and AgentConfigState
  // LearnBaselineState: the sanitized snapshot is stored as an owner-only file
  // beside the learn artefact and deleted with the record, not inlined in
  // state.yaml. A non-empty AgentConfigPath only accompanies
  // LearnBaselinePresent.

  // package readback
  // CompareManagedEffect compares the candidate's original document (before
  // credential replacement, for D6a), the proposed merged effect, and the
  // recorded baseline. patterns identify D9 paths the policy does not name.
  // baselineState tells a missing or unrecordable baseline (refuse) from a
  // verified empty one (O1 consent). credentials and references are the
  // candidate bindings (TransferResult.Credentials/.References): each carries
  // the env-var name and host scope D8 consent names.
  func CompareManagedEffect(
      baseline, candidateOriginal, proposed *configdecode.TransferDocument,
      baselineState state.LearnBaselineState,
      credentials []Credential,
      references []CredentialReference,
      policy TransferPolicy,
      patterns []keypattern.Pattern,
  ) ([]TransferRefusal, []Consent)

  // package analyser
  type ManagedEffect interface {
      // Baseline returns the recorded snapshot, not a rescan, and its recorded
      // state (missing, empty, present, or unrecordable).
      Baseline() (merged []byte, baselineState state.LearnBaselineState, err error)
      Proposed(name string, content []byte) (merged []byte, owned [][]string, err error)
  }
  // managedConfigEffect adapts the recorded baseline and the resolved layers to
  // ManagedEffect. It lives in analyser, which already imports readback and may
  // import reprovision; reprovision must not import analyser or readback
  // (readback imports reprovision for exposed_key.go).
  type managedConfigEffect struct {
      baseline    []byte
      baselineState state.LearnBaselineState
      layers      reprovision.ManagedConfigLayers
  }
  func newManagedConfigEffect(baseline []byte, baselineState state.LearnBaselineState, layers reprovision.ManagedConfigLayers) ManagedEffect
  type ManagedConfigFacts struct {
      // existing fields …
      Patterns []keypattern.Pattern
      // Effect is the managed comparison. Production always supplies one: the
      // baseline condition is carried by its state and refuses, so a missing or
      // refused baseline never falls back to a heuristic write. A nil Effect is
      // only a unit-test double for tests that do not exercise the comparison:
      // it bypasses the comparison. No production caller passes nil.
      Effect   ManagedEffect
  }
  ```
  `Finding` gains `RequiresIndividualConsent bool` (prompt even under `Save all`) and `requireConsent bool` (block the dependent write unless the batch granted its path). `applyBatch` gains `consent *batchConsent` — a pointer, because `applyFinding` receives `applyBatch` by value, so the consent finding's recorded outcome is visible to the main finding. `batchConsent` holds the batch's consent outcome:
  ```go
  // package analyser
  type batchConsent struct {
      grants   map[string]bool // path key -> accepted
      declines map[string]bool // path key -> declined or write-failed
  }
  ```
  A consent finding prompts even under `AcceptAll` when `RequiresIndividualConsent` is set: `applyFinding` evaluates that flag before the zero-plan `NotApplicable` return (an ordinary finding still returns early when it has no write). The consent finding records its outcome in `*batchConsent`, and the main finding's `requireConsent` reads that same batch state instead of re-prompting. A decline, remembered decline, or failing write marks the path declined and blocks the dependent write.

- [ ] **Step 1: Write the failing layer tests**

`internal/configmerge/layers_test.go`:
- `TestBuildLayersReportsTheOwningLayer`: generic sets `a`, per-slug overrides `b`, project sets `c`; `Ownership["a"]` is the generic index and `Ownership["c"]` the project index.
- `TestBuildLayersSubstitutesTheCandidate`: a candidate named like a per-slug snippet replaces that file's values in the merged content and owns its keys.
- `TestBuildLayersKeepsMemberOrder`: the merged permission object keeps source order across layers.
- `TestBuildLayersAddsAnAbsentCandidate`: a candidate name not on disk still merges into its layer.

- [ ] **Step 2: Write the failing write-back tests**

`internal/sandbox/readback/transfer_writeback_test.go`:
- `TestWriteBackRefusesAChangedPermissionGroup` (an added, removed, or reordered rule in the merged effect) and `TestWriteBackAcceptsAnIdenticalGroup`.
- `TestWriteBackAcceptsAnUnchangedEffectiveGroupFromAHigherLayer`: the candidate snippet differs textually, but the merged permission group equals the baseline's, so the write-back is allowed.
- `TestWriteBackDetectsAMergeOrderChange`: an unchanged candidate whose merge with a sibling reorders the group refuses `writeback-changed`.
- `TestWriteBackRefusesAChangedBaseURLOrMCPEntry`.
- `TestWriteBackHoldsAUserApprovedPathAtItsManagedValue`: an otherwise-unreviewed path the user declared, whose merged value differs from the baseline, is `writeback-changed`.
- `TestWriteBackRefusesARemovedUserApprovedPath`: a declared path present in the baseline and dropped from the candidate is `writeback-changed`.
- `TestWriteBackRefusesALiteralWhereTheBaselineHoldsAReference`: the candidate's `apiKey` is a literal and the baseline's is `${X_API_KEY}`; refused (D6a) even though replacement would produce the same placeholder.
- `TestWriteBackReportsANewProviderAsAConsent`: a new `provider.<id>` yields `ConsentProvider` (no `EnvVar`) whose `Host` is the merged endpoint — a candidate `provider.<id>.options.baseURL` host when present, overriding the snapshot `api` host, else the snapshot `api` host; a case where the snapshot has an `api` host but the candidate `baseURL` differs asserts the consent names the `baseURL` host; a new literal `apiKey` yields `ConsentAPIKey` derived from the candidate's credentials with `EnvVar == "<ID>_API_KEY"` and the merged endpoint host; `Save all` does not grant either.
- `TestWriteBackConsentsAModelTargetingANewProvider`: a candidate whose `model` (or `small_model`) names a provider absent from an empty baseline and absent from a present baseline yields one `ConsentProvider` with that provider id and no `EnvVar`; its `Host` is the merged endpoint — a candidate `provider.<id>.options.baseURL` host when present, overriding the snapshot `api` host, else the snapshot `api` host — and a case where the snapshot has an `api` host but the candidate `baseURL` differs asserts the consent names the `baseURL` host; a candidate that also adds that provider entry still yields one consent; `Save all` does not grant it. A keyless provider entry the candidate declares alongside the model does not add a second consent.
- `TestWriteBackDoesNotConsentAModelWithinTheBaseline`: a `model`/`small_model` naming a provider the baseline already holds yields no consent, and `websearch.provider` `false` and `"random"` yield none either.
- `TestWriteBackReportsANewAuthorizedReferenceAsAConsent`: an existing `provider.<id>` without `apiKey` in the baseline, whose candidate adds `apiKey: ${X_API_KEY}` with a compatible declaration and host scope, yields `ConsentAPIKey` — not `writeback-changed` and not silent acceptance — with the provider id, `EnvVar == "X_API_KEY"`, and the merged endpoint `Host`; `Save all` does not grant it. The path is new only because the baseline comparison lacks it, and a new declared reference is D8 consent exactly as a new literal is.
- `TestWriteBackRefusesAReferenceWhoseScopeMissesTheMergedEndpoint`: a table over both binding forms. Reference case — the candidate sets `provider.<id>.options.baseURL` to `a.example` and binds `apiKey: ${X_API_KEY}` scoped to `a.example`, while a higher project layer sets `baseURL` to `b.example`. Literal case — the candidate sets `baseURL` to `a.example` and binds `apiKey` as a literal, so Task 5 derives `<ID>_API_KEY` scoped to `a.example`, while the higher layer sets `baseURL` to `b.example`. In both, `Transfer` accepts the binding against the candidate's own `a.example`, but the proposed merged endpoint is `b.example`, which the binding's `Hosts` misses, so the result is `writeback-changed` with no `ConsentAPIKey`. A positive counterpart — the merged endpoint covered, so the consent carries the name and host — is covered by the extended `TestWriteBackReportsANewAuthorizedReferenceAsAConsent` for the reference and by `TestWriteBackReportsANewProviderAsAConsent` for the literal.
- `TestWriteBackFirstBaselineAdditionNeedsConsent`: a verified empty baseline (`LearnBaselineEmpty`) plus a provider addition yields consent, not `writeback-changed` (O1).
- `TestWriteBackComparesAgainstADropInOnlyBaseline`: no snippet exists, the host drop-in is the provisioned baseline at `ManagedConfigLayers.DropInAt == 0` with the candidate appended above it at `CandidateAt`; an unchanged candidate is accepted; a changed G4 key refuses `writeback-changed`; and a non-G4 candidate change (an ordinary allowed setting, or an unreviewed path the user authorized) is actually written to the per-slug delta rather than pruned as drop-in-owned.
- `TestWriteBackReportsAUserApprovedPath`: a declared but otherwise-unreviewed path the user authorized is held at its managed value and the successful write-back diagnostic carries the `user-approved path` marker; an `excluded-path`/`credential-*` candidate never does.
- `TestWriteBackWithoutAPolicyDoesNotBecomeUnrecordable`: a no-policy harness whose baseline content holds only shape-clean values records `LearnBaselinePresent`; the run reports `harness-unsupported` and refuses no baseline as `baseline-unrecordable`. A `LearnBaselineMissing` record still refuses `baseline-missing` after the report.
- `TestWriteBackRefusesAMissingBaseline`: a `LearnBaselineMissing` baseline yields one `baseline-missing` refusal with no consents and no delta, whatever the candidate adds; the rendered text omits the `(at …)` clause and names no file.
- `TestWriteBackRefusesAnUnrecordableBaseline`: a `LearnBaselineUnrecordable` baseline yields one `baseline-unrecordable` refusal with no consents and no delta.
- `TestWriteBackConsentsAMissingKeyAgainstAPresentBaseline`: against a `LearnBaselinePresent` baseline, a candidate that adds a provider or `apiKey` the baseline lacks still yields D8 consent, not `writeback-changed`.
- `TestWriteBackWritesOnlyThePerSlugDelta`: a key owned by the generic or project layer is absent from the written content; the finding text names the higher layer, not the value (O2).

`analyser/managed_config_test.go`: `TestManagedConfigUsesTheStrictTransfer`, `TestManagedConfigConsentFindingIsNeverAcceptedBySaveAll`, `TestManagedConfigNewAuthorizedReferenceNeedsConsent`, `TestManagedConfigPrunesAHigherLayerKey`, `TestManagedConfigPruneLeavesNoFinding`, `TestManagedConfigConsentFindingsPrecedeTheMainFinding`, `TestManagedConfigPreexistingReferenceRequiresDeclaration`, `TestManagedConfigRefusesTheUnitForConfigJSONWithAFixedGroup`, `TestManagedConfigInspectsABenignConfigJSON`. `TestManagedConfigNewAuthorizedReferenceNeedsConsent` drives the same new-`apiKey`-reference case through the analyser: it yields a `ConsentAPIKey` finding naming the reference's env var and the merged endpoint host, wording `Save all` cannot accept, ordered before the main finding exactly as the literal case is.
`TestManagedConfigRefusesTheUnitForConfigJSONWithAFixedGroup` drives a `config.json` holding a `share` value through the analyser's unit membership (not `snippetNameMatches`): no finding installs the unit, and the warning names `config.json` as `unit-member-fixed`. `TestManagedConfigInspectsABenignConfigJSON` reports the member as not written through `Logger.warnf` (one value-free warning per run) and still analyses the snippet.
`analyser/apply_test.go`: `TestApplyNeverAcceptsAConsentFindingUnderSaveAll`, `TestApplyPromptsADeclinedProviderConsentUnderSaveAll` (a `ConsentProvider` declined under normal review and under `Save all` writes no provider entry and blocks its dependent config), and `TestApplyReadsTheBatchConsentGrant` (an accepted consent grants only its own path; a sibling consent stays declined).
`learn/analyse_test.go`: `TestAnalysisUsesTheRecordedBaselineOnReplay`, `TestAnalysisPassesThePatterns`, `TestAnalysisRefusesAMissingBaseline`.
`session/run_test.go`: `TestRunLearnPassesTheProvisionedAgentConfigSnapshot`, `TestRunLearnSnapshotUsesTheHostDropInFallback`.
`learn/run_test.go` (`CaptureBaseline` lives in `learn/run.go`): `TestCaptureBaselineWritesNoCredentialLiteral` (the snapshot holds the placeholder, not the literal, and is `0o600`), `TestCaptureBaselineRecordsTheSnapshotBeforeAttach` (the initial session record carries `LearnBaselinePresent` and a `0o600` snapshot file before attach), `TestCaptureBaselineRecordsAVerifiedEmptyBaseline` (empty provided content records `LearnBaselineEmpty` with no snapshot file), `TestCaptureBaselineRecordsAnUnrecordableBaseline` (launcher content holding a credential the transform cannot replace records `LearnBaselineUnrecordable` and writes no snapshot file).
`learn/session_state_test.go` (`ClearSession` lives in `learn/session_state.go`): `TestClearingTheRecordDeletesTheSnapshot` (both the `config learn` consumption and `Finish`'s interactive "Not now" path delete the snapshot file with the artefact).
`learn/prompt_test.go`: since `PreserveForReplay` no longer owns snapshot persistence, `TestPreserveForReplayWritesNoCredentialLiteral`, `TestPreserveForReplayDropsAnUnclassifiableSecretBaseline`, and `TestConsumingTheRecordDeletesTheSnapshot` are retargeted or deleted — the first two move to the `CaptureBaseline` tests above, and the deletion moves to `learn/session_state_test.go`.
`cmd/agents-sandbox/cli_config_test.go`: `TestConfigLearnReplaysALegacySessionRefusingTheWriteBack` — a session record with the `AgentConfigState` field absent (the zero value) and no artefact replays, warns with `baseline-missing`, and writes nothing. Crash-before-teardown coverage stays in `TestCaptureBaselineRecordsTheSnapshotBeforeAttach`, since a crash inside capture leaves no record.

- [ ] **Step 3: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/configmerge ./internal/sandbox/readback ./internal/sandbox/analyser ./internal/sandbox/learn ./internal/sandbox/session ./internal/sandbox/state ./cmd/agents-sandbox -run 'TestBuildLayers|TestWriteBack|TestManagedConfig|TestManagedConfigNewAuthorizedReferenceNeedsConsent|TestApplyNeverAccepts|TestAnalysis|TestRunLearn|TestCaptureBaseline|TestClearingTheRecord|TestConfigLearnReplays|TestHomeStateSchemaFieldsArePinned' -v`
Expected: build failure, `undefined: BuildLayers`.

- [ ] **Step 4: Implement the layered merge and the recorded baseline**

`BuildLayers` reuses `scanSnippets`' per-file decode and merge order, substituting the candidate in its layer and recording the owning layer per decoded key path with `ownedPathKey` (length-prefixed, so `["a\x00b"]` and `["a","b"]` cannot collide). `reprovision.ManagedConfigLayersFor(paths configpaths.ConfigPaths, agentName, configSlug string, provisionHostConfig bool)` resolves the agent's snippet pattern and agent-config dirs through `ResolveConfigSource` (primary or legacy dir), not raw `ConfigScopes`; the caller passes the same `provisionHostConfig` the prepare path used, so a run with `provision-host-config: false` synthesises no drop-in layer (`DropInAt == -1`) over a config the VM never had; it takes the resolved paths, so the project layer is absent when they were wrapped with `configpaths.WithoutProjectLayer` (there is no `WithProjectLayer` boolean; the unwrapped form is `configpaths.WithProjectLayer(paths)`). When no snippet exists, the provisioned host drop-in (`ConfigFiles.ProvisionedMainConfig()`) becomes a `SnippetLayer` at index 0 (`DropInAt == 0`) and is the baseline the candidate is folded over, with the candidate layer appended above it at `CandidateAt`; without it `BuildLayers` would propose an empty effect and every baseline key would look removed. The baseline is not rescanned: `prepare.Session` exposes the launcher content `prepare` already computed — a new `(*reprovision.ConfigFiles).ProvisionedMainConfig()` returning `mainConfigContent()` (`internal/sandbox/reprovision/main_config.go`: merged snippets, or the host drop-in fallback when no snippet exists) with `MergedPath` — and `session.Run` hands it to `learn.CaptureBaseline` after prepare and before attach; the live run compares against it in memory.

`CaptureBaseline` persists the baseline before attach, so a crash before attach leaves a usable record. Empty provided content means the launcher produced no content, hence no snapshot: it records `AgentConfigState: LearnBaselineEmpty` with no `AgentConfigPath`. Non-empty content goes through the baseline transform: it replaces every path the policy classifies as a credential with its placeholder, then applies the transfer's shape rules to the whole document. With a policy, any secret-shaped literal that remains — a path the policy excludes (`mcp.*.headers`, `mcp.*.oauth`) — makes the snapshot unrecordable: it records `LearnBaselineUnrecordable` and writes no snapshot file, so no raw secret reaches disk. Without a policy (a tier-only harness) the transform has no path classification, so it applies only the shape rules: shape-clean content records `LearnBaselinePresent` (it is not `baseline-unrecordable` merely because no policy named its paths), and a shape-rule secret still records `LearnBaselineUnrecordable`. Otherwise it writes the sanitized snapshot `0o600` beside the learn artefact and records `AgentConfigState: LearnBaselinePresent` and `AgentConfigPath` in the initial session record. The baseline is never recorded as empty unless the content was empty.

`state.LearnSession` gains `AgentConfigPath`/`AgentConfigState`, which bumps `HomeStateSchema` to 7 in `internal/sandbox/state/schema.go` and adds the schema-7 field-set entry in `schema_test.go`; an older binary refuses a schema-7 document with its upgrade message rather than round-tripping the fields away. `learn.PreserveForReplay` now only saves the observation artefact: it neither records nor sanitizes the snapshot (it still records the observation artefact path).

Replay (`runConfigLearn`) gates on the recorded state, not on whether a snapshot path exists. `LearnBaselineEmpty` needs no snapshot file: it means first write-back (O1). `LearnBaselinePresent` requires a readable snapshot; a missing or unreadable file refuses as `baseline-missing`. The zero-value `LearnBaselineMissing` — a record written before the field existed (a legacy or partially upgraded state), or one marked as never having captured — refuses as `baseline-missing`, and `LearnBaselineUnrecordable` refuses as `baseline-unrecordable`. An empty `AgentConfigPath` does not by itself mean "no baseline"; the recorded state decides. Against a `Present` baseline, a missing provider or key still goes through D8 consent in the comparison, not `writeback-changed`. Clearing the record — both the `config learn` consumption and `Finish`'s interactive "Not now" path — deletes the snapshot file with the artefact. `analyser.managedConfigEffect` (constructed by `newManagedConfigEffect`) implements `ManagedEffect`: `Baseline` returns the snapshot and its state, `Proposed` folds the candidate into the current `reprovision.ManagedConfigLayers`. The adapter lives in `analyser`, not `reprovision`, because `readback` imports `reprovision` and `analyser` imports `readback`; `reprovision → analyser` would close an import cycle. `learn.analyse` loads the tier with `var loadPatterns = learnpatterns.Load` and passes both to `ManagedConfigFacts`.

- [ ] **Step 5: Implement G4, D8, and D9 over the merged effect**

`ManagedConfigFindings` runs the candidate through `Transfer` for authorization and replacement, then asks the effect for the proposed merged content (the candidate folded into its layer over generic/per-slug/project, and the drop-in when no snippet exists). The write-back's unit membership is the same intersection of `ConfigFileNames()` with `config.json`/`opencode.json`/`opencode.jsonc`, not `snippetNameMatches`: `config.json` is inspected with `InspectUnitMember`, a fixed group refuses the unit as `unit-member-fixed`, and a benign one is reported as not written through `Logger.warnf`. `CompareManagedEffect` parses the recorded baseline, the candidate's `Original` document, and the proposed merged document, and receives the candidate bindings (`TransferResult.Credentials` and `.References`). For every policy path whose `Compare` is not `CompareNone` it compares the normalized merged value or ordered group; a difference is `writeback-changed`. Credential paths compare the *candidate's original* value with the baseline, so a literal where the managed config holds a reference refuses (D6a). Every path matching a `patterns` entry is compared exactly, whether or not the policy names it, and in both directions, so a removed declared path also refuses (D9). With no policy there is no `Compare` table: the comparison runs the shape rules on the candidate and proposed content, emits no G4 refusals, and the run reports `harness-unsupported` separately (Task 9) — the tier-only walk still authorizes declared paths.

A candidate `apiKey` that the baseline does not already hold is a new binding, so before it can become a consent its scope must cover where the key will actually travel. `Transfer` checked each reference against the candidate's own provider endpoint host; the write-back must check the endpoint of the *merged* effect it is about to install. For each candidate binding at an `apiKey` path — a `Credential` (a literal Task 5 transformed to `${<ID>_API_KEY}`) or a `CredentialReference` (`${X_API_KEY}`) alike — resolve the endpoint from the proposed merged document: the merged `provider.<id>.options.baseURL` host when present, else the snapshot `api` host (`hostsForProvider` semantics). Task 5 derives a literal's `<ID>_API_KEY` declaration `Hosts` from the candidate's own provider endpoint, so it has the same exposure as a reference. The binding's `Hosts` must cover that host. If it does not, refuse `writeback-changed` — D6a on the write-back, which applies to the declaration Task 5 creates as much as to a pre-existing reference — even when the candidate's own `baseURL` would have matched, because a higher layer can set `baseURL` to a host the binding does not cover while the candidate's own `baseURL` is pruned from the written delta (Step 6). Only when the merged endpoint is covered and the baseline lacks that `apiKey` does the comparison emit `ConsentAPIKey`, carrying `Provider`, `EnvVar` (the reference's name, or the literal's derived `<ID>_API_KEY`), and the merged endpoint `Host`. A literal and a reference therefore both carry a usable env-var name, and the consent names the host the secret will reach, not the candidate's. `ConsentProvider` stays as it is and carries no `EnvVar`.

Every new provider a candidate *targets*, not only one it declares, is a D8 consent (O7). The comparison reads the candidate's `model`, `small_model`, and `websearch.provider`: split `model`/`small_model` at the first `/` to get the provider id, and treat `websearch.provider` `false` and `"random"` as naming no provider. If the named provider is absent from the baseline, emit one `ConsentProvider` with that provider id, no `EnvVar`, and — in `Host` — the merged endpoint host resolved from the proposed merged document: the merged `provider.<id>.options.baseURL` host when present, else the snapshot `api` host, the same resolution the `ConsentAPIKey` rule uses. Emit `Host` whenever either resolves, not only when the catalogue has an `api` host, because a new provider can declare its own `baseURL` on an empty baseline and the consent must name the host the traffic actually reaches (D8). If the candidate also adds that provider entry, the same `ConsentProvider` covers both — emit one, not a duplicate; a provider-entry consent and a model target for the same candidate provider coalesce into that one consent, resolved from the same merged endpoint — and a model that targets a provider already in the baseline adds no consent. This is D8/O7 consent for a data redirect, not `writeback-changed`: a keyless `provider.<id>` the candidate declares is a consent by the provider-entry rule, and a `model` pointing at a provider the baseline never held is the same redirect even when nothing keyed travels.

Against a `LearnBaselineEmpty` baseline, a missing provider entry or credential yields `ConsentProvider` (from the comparison) or `ConsentAPIKey` (from the candidate bindings under the merged-endpoint rule above), not `writeback-changed` (O1, D8). The baseline comparison decides whether the path is new; once it is, a literal transformed to `${<ID>_API_KEY}` and a declared reference `${X_API_KEY}` both go through the same individual D8 consent, so an agent cannot bind an existing secret to a provider without consent and neither form is `writeback-changed`. Against a `LearnBaselinePresent` baseline a missing provider or key goes through the same D8 consent, not `writeback-changed`. A `LearnBaselineMissing` baseline makes `CompareManagedEffect` return one `baseline-missing` refusal, and `LearnBaselineUnrecordable` one `baseline-unrecordable` refusal, each with no consents and no delta; that refusal precedence is fixed, so neither state reaches the endpoint or consent checks. `ManagedConfigFindings` renders it once per agent with `RenderBaseline` (no location, no `(at …)`) without a managed finding. In both cases no new managed version is installed. The `harness-unsupported` report (Task 9) is emitted once before any baseline refusal and never suppresses it: a missing or unrecordable baseline still refuses the write-back. For `baseline-missing`, the remedy is re-running with learn mode, which records a baseline; for `baseline-unrecordable`, the launch content holds a credential that must move into `env.secret.yaml` before a re-run can record one. On a successful write-back, `TransferResult.Approved` non-empty prints `RenderApproved` so a user-authorized path is marked as such.

- [ ] **Step 6: Prune the delta and order consent findings**

After a clean comparison, rebuild the managed content from the candidate restricted to paths whose `Ownership` index is `CandidateAt`; a candidate whose only changes belong to a higher layer produces no finding, and the finding text names the layer. Recompute `RequiresEnvVars` from the pruned content's dependency list. Emit each consent finding *before* the main finding in the returned slice, so `Apply` prompts and records the grant before it plans the dependent file. `applyFinding` evaluates `RequiresIndividualConsent` before the zero-plan `NotApplicable` return, so a consent finding with no machine write still prompts under `Save all`; its answer goes into `batch.consent.grants`/`declines` by path key, and the main finding's `requireConsent` reads that batch state. A declined consent blocks only its own dependent write; an accepted consent grants only its own path.

- [ ] **Step 7: Run the tests to verify they pass**

Run: `go test -tags microsandbox_ffi_path ./internal/configmerge ./internal/sandbox/readback ./internal/sandbox/analyser ./internal/sandbox/learn ./internal/sandbox/session ./internal/sandbox/state -count=2`
Expected: PASS.

- [ ] **Step 8: Commit**

```bash
git add internal/configmerge internal/sandbox/readback/transfer_writeback.go internal/sandbox/readback/transfer_writeback_test.go \
  internal/sandbox/reprovision internal/sandbox/prepare internal/sandbox/session internal/sandbox/state \
  internal/sandbox/analyser internal/sandbox/learn cmd/agents-sandbox .operator-shared/specs/state/state-model.md
git commit -m "feat(analyse): apply G4, per-slug delta, and D8 consent on write-back (#849)"
```

---

### Task 9: Retire the heuristic and report unsupported harnesses

**Files:**
- Modify: `internal/sandbox/readback/sanitize.go` (delete the transfer path and its helpers)
- Modify: `internal/sandbox/readback/sanitize_test.go`, `sanitize_matrix_test.go` (retarget the matrix; keep only what the read-back still owns)
- Modify: `internal/firstrun/seed.go` (harness report)
- Modify: `internal/sandbox/analyser/managed_config.go` (harness report)
- Test: `internal/sandbox/readback/sanitize_test.go`, `transfer_matrix_test.go`, `internal/firstrun/seed_test.go`, `internal/sandbox/analyser/managed_config_test.go`

**Interfaces:**
- Consumes: `readback.Transfer` and `TransferResult.Automatic` (Task 3); `Render`/`RenderBaseline` (Task 3).
- Produces: no new API. Deletes `SanitizeConfig`, `SanitizeParams`, `replaceCredentialValues`, `canReplaceCredentialPaths`, `replaceCredentialPaths`, `substituteCredentialValues`, `holdsUndeclaredSecretValue`, and `retainsCredentialValue`; keeps `looksLikeSecretValue`/`TextLeaksSecret` for the instruction seed and `ClassifyConfigContent`/`InlineCredentialsIn` for the read-back's credential findings.

- [ ] **Step 1: Write the failing retirement tests**

- `TestSeedReportsAnUnsupportedHarnessOnce`: seeding a harness without a policy and with no declared pattern writes no managed config, copies instruction files, and returns one aggregated error naming the harness and saying automatic transfer is not available, with no `TransferUnsupported` field and no per-file skip.
- `TestSeedTierOnlyStillTransfersADeclaredPath`: the same harness with a declared path seeds the authorized content, and the run still reports that automatic transfer is unavailable.
- `TestManagedConfigFindingsReportAnUnsupportedHarnessOnce`: one warning for the agent, no findings without a declared pattern; with a declared pattern, one warning and the authorized finding.
- `TestNoHeuristicTransferRemains`: a harness with no policy, no declared pattern, and a credential-bearing host config is never copied, even when every value would have been substitutable before.
- `TestTransferMatrix`: AC1's table-driven matrix, retargeted from the retired heuristic. It iterates the five dimensions programmatically in nested loops over fixture tables — format (JSON/JSONC/YAML/TOML-unsupported) × context (top-level scalar, nested table, env/headers table, `{name,value}` pair, args list, command string) × key class (secret-named, count-named, non-secret) × value class (native number, timestamp, boolean, null, list, map, reference, filesystem path, vendor-prefixed token, bare upper-case) × line break (LF, CR, CRLF, NEL, LS, PS) — so every one of the ~4,300 combinations is exercised without hand-enumerating cells and no dimension is excluded. Each cell asserts refuse/accept through `Transfer` with a positive control; unsupported cells (TOML) are explicit expected failures.
- `TestTransferValueClassAndLineBreakMatrix`: a named subtest over the value-class × line-break slice on one fixed format/context/key class, iterated programmatically so a failure names the slice; it adds no hand-written cells of its own.
- `TestTransferLineBreakMatrix`: the original CRLF/LF/no-trailing-newline cells through the new boundary, replacing the deleted sanitizer matrix cases.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/firstrun ./internal/sandbox/analyser ./internal/sandbox/readback -run 'TestSeedReports|TestSeedTierOnly|TestManagedConfigFindingsReport|TestNoHeuristic|TestTransferMatrix|TestTransferValueClass|TestTransferLineBreak' -v`
Expected: FAIL — the heuristic still copies the config, and the new matrix and line-break dimensions are not yet exercised through `Transfer`.

- [ ] **Step 3: Delete the heuristic and wire the report**

Remove the sanitizer's transfer path and its heuristic matrix; retarget the matrix and the line-break cases onto `Transfer` as `transfer_matrix_test.go` (AC1, iterated programmatically). The Task 0 deny-literal and #897 spelling tests already assert against the shared shape-rule helpers, so deleting `SanitizeConfig` leaves them green. Keep only the read-back-owned assertions in `sanitize_test.go`. In `SeedFromHost`, call `readback.Transfer` for every candidate whether or not a policy exists: a missing policy makes the walk tier-only (`Automatic == false`). Install what the walk authorized, and carry the harness report in the seed's one aggregated error when `Automatic` is false (no `TransferUnsupported` field; the report is rendered by `readback.RenderHarnessUnsupported`). In `ManagedConfigFindings`, do the same once before the loop: one warning for the agent, and findings only for content the tier authorized. A no-policy baseline is captured shape-clean as `LearnBaselinePresent` (Task 8), so the report is `harness-unsupported`, not `baseline-unrecordable`; the report never suppresses a `baseline-missing`/`baseline-unrecordable` refusal. Update the CLI warning to print the harness message once, not a per-file skip.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/readback ./internal/firstrun ./internal/sandbox/analyser ./internal/sandbox/learn ./cmd/agents-sandbox -count=2`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/readback internal/firstrun internal/sandbox/analyser cmd/agents-sandbox
git commit -m "feat(learn): retire the heuristic transfer and report unsupported harnesses (#849)"
```

---

### Task 10: Contract docs, compatibility evidence, and journey acceptance

**Files:**
- Modify: `.operator-shared/specs/onboarding/learn-mode/config-transfer.md` (fold the settled policy; remove the target-only status; amend the `config.json`, `user-approved`, AC1, native-indirection, and deferred-vs-now clauses)
- Modify: `.operator-shared/specs/onboarding/learn-mode/findings-and-apply.md`, `home-read-back.md`, `onboarding.md`, `learn-mode.md`, `.operator-shared/specs/configuration/config-file-decoding.md`
- Modify: `.operator-shared/plans/2026-12-03-strict-transfer-task0.md` (keep evidence; point at the spec)
- Modify: `.operator-shared/plans/2026-11-28-strict-config-transfer.md` (close the remaining tasks; delete the plan)
- Modify: `.operator-shared/catalog.md` (add the new guide; remove the deleted plan entries; update the Task 0 record entry)
- Modify: `README.md`, `docs/learn-your-setup.md`, `docs/configuration/agent.md`, `docs/configuration/secrets.md`
- Create: `.operator-shared/guides/config-transfer-policy-maintenance.md`
- Verify/amend: `changelog.d/1151.changed.md` (already exists at the top level; the presence gate globs `changelog.d/*.md` at depth 1)
- Modify: `test/msb/journeys/config_learn.go`, `uc4.go`, `assert_scope.go`, `steps_learn.go`
- Modify: `test/msb/journeys/JOURNEYS.md` (regenerate with `-args -update-catalogue`)
- Test: `test/msb/journeys` (learn-mode journeys)

**Interfaces:**
- Consumes: everything above.
- Produces: user- and maintainer-facing documentation, the breaking-change fragment, and passing learn-mode journeys.

- [ ] **Step 1: Fold the policy into the target contract**

Move the settled clauses from the Task 0 record into `config-transfer.md`: the opencode2 policy rows and their domains, G1–G4, O1–O8, the reason codes and precedence (including `unit-member-fixed` and the write-back-only `baseline-missing`/`baseline-unrecordable` codes and their texts; `harness-unsupported` is a per-run report, not a ranked refusal), the refusal texts, the policy revision identity, and the user-tier clauses. Amend the clauses the validation found unsound: the unit member `config.json` is inspect-only, parsed for fixed-group content, reported as not seeded when benign, and refuses the unit only for a fixed path (rewrite the "one complete unit" sentence and O3 accordingly); AC1 names the full value-class × line-break × format × context × key-class matrix owned by Task 9; the `user-approved` clause (`config-transfer.md:183-187`) states the marker is a successful-transfer diagnostic line, `user-approved path <location>`, one per admitted location, never beside a refusal and never for `excluded-path`/`credential-*`; the native-indirection clause is scoped to a future policy that declares it; and the deferred-vs-now paragraph splits "live now" (D8 consent + G4) from "deferred" (the per-candidate confirmation). Replace the precedence paragraph at `config-transfer.md:302-306` so it carries `unit-member-fixed` between `unsupported-path` and `unsupported-file`. Also fix the two diagnostics clauses: state the exact rendering (file, static policy prefix, `<key N>` for every unnamed segment), note that only the interactive declare offer carries the decoded path, and qualify "an unidentifiable refusal is unusable" as a known limitation whose next step is manual configuration rather than a wider diagnostic; and amend AC3 to the verified spelling set plus the Task 0 regressions. AC1 and AC5 are already reconciled by the spec revision; AC5's evidence is the reconciled spec, the sibling docs, and the top-level `changelog.d/1151.changed.md`, with the released `changelog.d/held/832.fixed.md` treated as historical. The record keeps only the probe evidence, the snapshot provenance, and a pointer to the spec. The spec's "Status and scope" is updated to state the implemented boundary and its stated limitations once the boundary lands; until then it says Slice C is in progress.

- [ ] **Step 2: Update the learn-mode specs and user docs**

Rewrite `findings-and-apply.md` as the strict boundary: the transfer unit (including the `config.json` member and `opencode.json5` report), refusal preservation, per-slug delta, consent, and the declared-path provenance. Name and replace every paragraph the strict boundary invalidates: `findings-and-apply.md:99-116` (snippet-pattern-only proposal and the reserved `config.json` example), `:118-124` (the sanitizer description), `:126-177` (the no-raw-sibling heuristic and the `<key N>` gap), `:179-185` (credential-store exclusion and the per-file cap, keeping the cap and changing the refusal reason), and `:193-205` (native indirection, now a future-policy clause). Update `home-read-back.md:63-79` (the `RefuseUndeclaredSecretKeys` claim is deleted on the transfer path; say which side remains heuristic), `onboarding.md:88-100` (the UC4 seed paragraph), and `config-file-decoding.md:125,146-147` (`SanitizeConfig` becomes `readback.Transfer`, with the two bounded normalizations and adjusted offsets). Update `README.md`, `docs/learn-your-setup.md`, `docs/configuration/agent.md`, and `docs/configuration/secrets.md` with the supported scope, intentional refusals, how to declare a path, comment removal, that only opencode2 transfers automatically until its policy siblings land, and that a declared path still transfers for a harness without a policy.

- [ ] **Step 3: Add the maintenance runbook**

`.operator-shared/guides/config-transfer-policy-maintenance.md`: evidence provenance, the probe procedure against a new harness binary (re-probe opencode2 v2.2.5 evidence against the current release, 2.2.6 at the time of writing), the models.dev snapshot refresh (`make modelsdev-catalogue`), what a snapshot update may and may not authorize, the policy revision identity, and the review checklist for a new policy row. Add its `Description`/`Read If` entry to `.operator-shared/catalog.md` in the same edit; `make check` runs `brain-check`, which fails every guide without a catalog entry.

- [ ] **Step 4: Add the breaking-change fragment**

`changelog.d/1151.changed.md` at the top level (it already exists; verify its text matches this step and amend it): automatic config transfer now applies only to opencode2; every other harness reports that automatic transfer is not available until its policy lands, though a path the user declares still transfers. Automatic transfer also refuses ambiguous JSON/YAML (duplicate key, trailing data, second YAML document, JSON5-only syntax), re-serializes JSON/YAML without comments, and no longer copies settings outside the reviewed policy. End the fragment with `(#849)`. Do not use `changelog.d/held/`: the 0.8.0 assembly (`23119b66`) moved prior learn fragments there, the presence gate (`ci/check-changelog.sh`) globs `changelog.d/*.md` at depth 1, and the held fragments are restored only at the gate flip. AC5's evidence is the reconciled spec, the sibling docs, and this top-level fragment; the released `changelog.d/held/832.fixed.md` is historical and is not edited. A correction to 832's wording, if wanted, is a separate release-note decision.

- [ ] **Step 5: Update the learn-mode journeys**

Restrict `uc4` and `config-learn-replay` to `opencode2`: both scopes currently include `ohMyPiAgentName`, and with no oh-my-pi policy the strict walker writes nothing, so `uc4Scope`'s seeded managed config and `configLearnScope`'s placeholder fail. Either drop the extra harness from those scopes, or add a declared pattern for it and assert the tier-only report instead of a seeded config. In `test/msb/journeys/steps_learn.go`, set `AgentConfigState: state.LearnBaselineEmpty` for a seeded record that means a verified empty baseline (the zero value is `LearnBaselineMissing` and would replay as `baseline-missing`). Regenerate `JOURNEYS.md` with `go test ./test/msb/journeys -run TestJourneyCatalogueIsCurrent -args -update-catalogue` after changing steps or harnesses. `config-learn-replay`: assert the first write-back on an empty baseline offers D8 consent and, when declined, writes nothing; when accepted, writes the per-slug provider snippet and its placeholder. Add a seed journey case that transfers the provider document, one that refuses a local MCP server and accepts the declare offer, and one that reports a user-approved path. Extend `ScopeWant` to assert provider consent and the `${ENVVAR}` placeholder, and add `StepAssertManagedConfigExcludesKey` for a pruned higher-layer key. No journey seeds the trusted higher project layer a prune needs, so that step stays unit-tested only (`managed_config_test.go`); the spec states the gap. Add `TestAfterRunReplayWithAStoppedVM` beside the existing learned-config replay tests in `test/msb/journeys` (a package and target `make test-msb-journeys` runs): a stopped or expired VM with an available home still analyses and applies, while a replaced or missing home keeps the existing refusal.

- [ ] **Step 6: Record the compatibility measurement and the whole-config acceptance**

Add the measured whole-config result to the spec's "Support and compatibility acceptance", itemising the per-harness retained/lost set, not only the journey and real-config cases: the journey provider document passes; the real opencode2 config in the Task 0 record §3 refused only its local MCP
server, but that measurement read structure only, so declaring the path is not verified to make it transfer; the 40/3
measurement remains unverified. Own the contract's whole-config feature acceptance paragraph (`config-transfer.md:357-360`): run the accepted whole config through seed, apply, provisioning, an actual provider request against an isolated fixture, and subsequent starts, and assert the effective permission rules and provider semantics. If a provider request or subsequent-start check cannot run in this VM, name it as an explicit host-only gap in the spec's compatibility paragraph before the umbrella plan is deleted.

- [ ] **Step 7: Close the umbrella plan and reconcile #1151**

Check off the remaining umbrella tasks this plan completes, leave the follow-up issues as the plan records them (rejected-import retry, per-harness policies, write-back integrity confirmation), and delete `.operator-shared/plans/2026-11-28-strict-config-transfer.md`, this plan, and their catalog entries once all tasks are checked. Remove the Task 0 record's catalog entry only if the spec has absorbed everything durable; otherwise keep it as the evidence record and update its catalog description to "evidence record; the policy lives in the spec". Reconcile #1151's acceptance text in the same pass: bullet 1 becomes "writes nothing automatically; a declared path still transfers", and bullet 4 records the top-level fragment (held fragments are restored only at the gate flip). Note that #1151's "the TOML policy" scope wording is corrected by this plan: TOML is `unsupported-format` and a real TOML policy belongs to the codex-policy follow-up.

- [ ] **Step 8: Run the gates**

Run: `make check`
Expected: PASS.

Run: `make test-msb-journeys JOURNEY=config-learn-replay`
Expected: PASS; then run the seed journeys the task added.

- [ ] **Step 9: Commit**

```bash
git add .operator-shared README.md docs changelog.d test/msb/journeys
git commit -m "docs(learn): document the strict transfer boundary (#849)"
```

---

## Completion map

| Requirement | Tasks |
|---|---|
| Slice A tail: deny literal, #897 spellings, identity/order, cooperating writers, `ErrInstalled`, non-finite floats | 0 |
| Policy table, pinned catalogue, provenance | 1, 4 |
| One strict interpretation and value-free refusals | 3, 4 |
| Credential transformation, references, dependencies | 5 |
| User-authorized path tier (scopes, declare offer, provenance) | 6, 7, 8 |
| Seed: unit of opencode2's merged files, `config.json` inspect-only, refusal preservation | 7 |
| Write-back: O1 baseline, O2 per-slug delta, G4, D8, D9, no-policy baseline | 8 |
| No weaker fallback; per-run unsupported-harness report | 9 |
| #849 AC1–AC5, docs, changelog, compatibility, whole-config acceptance, journeys | 10 |

## Follow-up issues (unchanged by this plan)

The umbrella records these as deferred by decision: the rejected host-import retry, per-harness policies (codex,
hermes, kimi-code, oh-my-pi, pi), and the general write-back integrity confirmation.
