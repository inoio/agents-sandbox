# Strict Transfer Slice C Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

> **Amended 2026-12-15:** `plans/2026-12-15-strict-transfer-convergence.md` replaces Tasks 8–10 and the "no heuristic
> fallback" constraint; strict transfer is opt-in behind `experimental.strict-config-transfer`. It also replaces
> the pattern form of Tasks 2 and 6: `learn.safe-key-patterns` matches exact, case-sensitive decoded paths with an
> optional final `.**`; there are no wildcards, no `NormalizeKeyPath`, and no identity-normalization check.

**Goal:** Enable #849's strict transfer boundary for opencode2 at both entry points — the first-run host seed and the after-run write-back — with the reviewed policy table, the user-authorized path tier, G4/D8 write-back consent, and the per-run refusal report for every other harness.

**Architecture:** The Slice B transfer document (`configdecode.ParseTransfer`/`Encode`) is the only interpretation. A per-harness `TransferPolicy` authorizes every entry by decoded path; one walker in `readback` collects refusals, classifies and replaces credentials at their paths, checks dependencies, and applies the user path tier. A pinned `models.dev` catalogue supplies the provider/model/family/path domains, and `learn.safe-key-patterns` (user scopes only) supplies the tier. Both callers pass the provisioned merged effect for the write-back's G4/D8 decisions.

**Tech Stack:** Go 1.27, `github.com/tailscale/hujson` + `encoding/json/jsontext` + `go.yaml.in/yaml/v4` through `internal/configdecode`, an embedded generated `models.dev` catalogue, a dynamic-programming path matcher, the existing `envsecret`/`secretbinding`/`hostlock` writers.

**Spec:** `.operator-shared/specs/onboarding/learn-mode/config-transfer.md` (target contract); the opencode2 policy, decisions, and fixtures live in `.operator-shared/plans/2026-12-03-strict-transfer-task0.md` §0–§2, §5–§7. The umbrella plan `.operator-shared/plans/2026-11-28-strict-config-transfer.md` maps this plan to its Tasks 4, 4b, and 6–8.

## Global Constraints

- One strict interpretation: policy rows match decoded member names, so `"\u0061piKey"` is `apiKey`; policy rows never see raw spellings.
- Every refusal is value-free: a reason code from Task 0 §6, plus the write-back-only `baseline-missing`/`baseline-unrecordable` defined here, and — for a path refusal — a byte offset and a rendered location. Never a parser excerpt, a scalar value, or an untrusted key's text.
- Refusal precedence is fixed (Task 0 §6): `invalid-syntax`, `limit-exceeded`, `ambiguous-document` > `excluded-path`, `credential-unclassified`, `unauthorized-reference`, `credential-conflict`, `dependency-missing` > `writeback-changed`, `baseline-missing`, `baseline-unrecordable` > `value-outside-domain` > `unsupported-path` > `unsupported-file`. `unsupported-format` stops before any walk; `harness-unsupported` reports that automatic transfer is unavailable but does not stop the tier-only walk.
- Both entry points call the same walker. Every harness without a policy gets the `harness-unsupported` report and runs tier-only; no heuristic fallback survives.
- opencode2's file set is `config.json`, `opencode.json`, `opencode.jsonc` under `.config/opencode/`. The three are one transfer unit (O3); `config.json` is not seeded (`unsupported-file`).
- Scope decisions are those of Task 0 §0: O1 baseline, O2 per-slug delta, O3 unit, O4 paths-only tier with a seed-only declare offer, O5 options/plugins, O6 https-only credentials, O7 D8/G4 now, O8 v1 permission order.
- A credential never reaches a finding, a log, or disk except through `envsecret`; raw values stay in memory.
- The learn-mode gate (`experimental.learn-mode` / `AGENTS_SANDBOX_EXPERIMENTAL_LEARN_MODE`) stays default-off; nothing here is user-reachable until it is flipped.
- TOML has no transfer policy: `TransferUnsupportedFormat`.
- No network at run time: the catalogue is embedded and pinned. The generator runs only when the pinned file is refreshed.
- Bounds come from the read-back: 256 KiB `readback.MaxHashedBytes`, 64 depth, 100 000 nodes.
- Dependencies are installed before the config (`specs/onboarding/learn-mode/config-transfer.md` "Applying dependent writes"); `Save all` bypasses no safety condition; a declined secret skips its dependent config.
- Use `make fmt` and `make lint`; never `go fmt` or `go vet`. Focused loop: `go test -tags microsandbox_ffi_path ./internal/configdecode ./internal/keypattern ./internal/modelsdev ./internal/sandbox/readback ./internal/firstrun ./internal/sandbox/analyser ./internal/sandbox/learn`.

## Review Focus

- A `config.json` in the seed's unit is unseeded; when it holds a fixed group (a deny rule, a code selector, an endpoint) it refuses the whole unit, so neither it nor `opencode.jsonc` installs. A benign `config.json` is reported and skipped. (Task 7)
- A harness with no reviewed policy still honours a user-declared path (tier-only), while the run reports that automatic transfer is unavailable; without a declared path it writes nothing. (Tasks 3, 9)
- Both spellings of a v1/v2 pair in one unit (`permission` + `permissions`, `plugin` + `plugins`, `snapshot` + `snapshots`, `compaction.reserved` + `compaction.buffer`) refuse as `ambiguous-document`; one spelling is normalized once for the G4 comparison. (Tasks 4, 8)
- A credential-shaped value under a non-credential path (a display name, a permission resource, a `baseURL` host label) must not pass because the path was authorized; the shape rules run before user-tier authorization. The exemptions are deliberate: a `StaticCredential` leaf and the member key at that same path are not used as literals — Task 5 replaces them — so the shape rules skip both. (Tasks 3, 4)
- `Save all` must not approve a D8 provider/key consent, and a declined or failed secret must leave its dependent config uninstalled. (Task 8)
- A first write-back against a verified empty managed baseline (learn mode's core case) admits an addition only through D8 individual consent, not as `writeback-changed` and not silently; a missing (`baseline-missing`) or unrecordable (`baseline-unrecordable`) baseline refuses the write-back instead of becoming first-write. (Task 8)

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

- [x] **Step 1: Write the failing extractor tests**

`internal/modelsdev/gen/extract_test.go`, fixture JSON shaped like `models.dev/api.json` (`{"<id>": {"npm": "...", "api": "https://api.example.com/v1", "models": {"<model>": {"family": "..."}}}}`):

- `TestExtractKeepsOnlyPolicyFields`: output parses as a catalogue; the provider's `NPM`, `APIHost`, `APIPath`, model ids and families are kept; a price, a display name, and a limit in the fixture are absent from the output bytes.
- `TestExtractRejectsANonLoopbackHTTPAPIURL`: a provider whose `api` is a non-loopback `http://` URL, or is unparseable, fails with an error naming the provider id.
- `TestExtractAcceptsALoopbackHTTPAPIURL`: `http://localhost:1234/v1` yields `APIHost` `localhost:1234` and `APIPath` `/v1`; `http://127.0.0.1:1234` and `http://[::1]:1234` are accepted too.
- `TestExtractDropsATemplatedAPIURL`: a provider whose `api` is `https://${HOST}/v1`, or whose path carries `${TENANT}`, keeps the provider with its models, families, and `npm`, sets `APIHost`/`APIPath` empty, and does not fail the feed.
- `TestExtractIsDeterministic`: two runs over the same fixture produce identical bytes (providers and models sorted).
- `TestExtractRecordsProvenance`: the output's `source`, `fetchedAt`, and `sourceSha256` equal the arguments.

- [x] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/modelsdev/gen -run TestExtract -v`
Expected: build failure, `undefined: Extract`.

- [x] **Step 3: Implement `Extract` and the generator `main`**

`Extract` decodes the upstream document into `map[string]struct{NPM string; API string; Models map[string]struct{Family string}}`, validates each `api` (empty allowed), keeps `Host` and the cleaned `Path`, sorts ids, and marshals the `Catalogue` with two-space indentation. `api` validation accepts `https://` as today and `http://` only when the host is loopback (`net.ParseIP(host).IsLoopback()` for `127.0.0.1`/`::1`, or the host `localhost`); an unparseable URL and a non-loopback `http://` URL fail with the provider id named. models.dev publishes loopback `http://` endpoints for local model servers (e.g. `lmstudio`) and templated URLs, so a URL containing `{` or `}` is not parsed: it contributes no host and no path — the provider keeps its models, families, and `npm` with `APIHost`/`APIPath` empty — and does not fail the feed. This matches Task 0 D1 ("templated URLs contribute nothing"). `main` reads `-source` (default `https://models.dev/api.json`), `-out` (default `internal/modelsdev/data/catalogue.json`), fetches over HTTPS, hashes the body with SHA-256, calls `Extract` with `time.Now().UTC()`, and writes the file with `0o644`.

- [x] **Step 4: Add the make target and generate the pinned file**

```make
modelsdev-catalogue:
	go run ./internal/modelsdev/gen -out internal/modelsdev/data/catalogue.json
```

Run it once, verify the file records the source URL, fetch time, and SHA-256, and commit it.

- [x] **Step 5: Write the failing catalogue tests**

`internal/modelsdev/catalogue_test.go`:
- `TestParseRejectsMissingProvenance`: a document without `sourceSha256` or `fetchedAt` fails.
- `TestPinLoadsTheCheckedInCatalogue`: `Pin()` returns at least one provider, a non-zero `FetchedAt`, and a 64-hex `SourceSHA256`.
- `TestProviderLookups`: a known provider answers `ProviderFor`; `HasModel(provider, model)` is false for another provider's model; `HasFamily` follows the pinned families.
- `TestProviderBasePath`: an `https://host/v1` API yields `/v1`; a bare host yields `""`; an unknown provider reports `ok=false`.

- [x] **Step 6: Run the tests to verify they fail**

Run: `go test ./internal/modelsdev -run 'TestParse|TestPin|TestProvider' -v`
Expected: build failure, `undefined: Parse`.

- [x] **Step 7: Implement the catalogue and embed**

Embed `data/catalogue.json` with `//go:embed`, parse once in `sync.OnceValue`, panic only on a checked-in file that fails to parse (a build-time invariant), and implement the four lookups over the parsed maps.

- [x] **Step 8: Run the tests to verify they pass**

Run: `go test ./internal/modelsdev ./internal/modelsdev/gen`
Expected: PASS.

- [x] **Step 9: Commit**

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

- [x] **Step 1: Write the failing tests**

`internal/keypattern/pattern_test.go`:
- `TestCompileRejectsAPatternWithNoLiteralSegment`: `""`, `"**"`, `"*"`, `"*.**"` fail; `"mcp.*.command"` compiles.
- `TestCompileRejectsMalformedPattern`: `"a..b"`, `"a.***.b"`, `"**a"`, `"a/"` fail.
- `TestMatchLiteralAndOneSegmentWildcard`: `"mcp.*.command"` matches `["mcp","srv","command"]` and not `["mcp","srv","x","command"]`.
- `TestMatchDoubleStarAnyDepth`: `"agent.**.permission"` matches `["agent","build","permission"]` and `["agent","a","b","permission"]`, not `["build","permission"]`.
- `TestMatchIsWholePath`: `"mcp.*"` does not match `["mcp","srv","command"]`.
- `TestNormalizeKeyPathSplitsCaseAndSeparators`: `"mcpServers"`, `"mcp_servers"`, `"mcp-servers"` all normalize to `["mcp","servers"]`; `"APIKey"` normalizes to `["apikey"]`.

- [x] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/keypattern -v`
Expected: build failure, `undefined: Compile`.

- [x] **Step 3: Implement the matcher**

Compile splits on `.`; a segment is literal, `*`, or `**`, and each literal segment is normalized with `NormalizeKeyPath` (so `mcpServers.*` compiles to `mcp.servers.*` and matches the normalized path it is compared with). Validation: a whole-segment `**` only, no empty segment, at least one non-wildcard segment. `Match` is a two-row dynamic program over pattern and path indexes (`*` consumes one path segment, `**` consumes zero or more). `NormalizeKeyPath` splits on `.`, `_`, `-`, and camel-case boundaries, lowercasing each segment, and never splits a digit run from its neighbours. The user tier matches the normalized key path, so a decoded path whose normalization is not the identity cannot be offered exactly: `NormalizeKeyPath` collapses `srv.example` and `srv-example` to the same normalized path, and offering the normalized form would authorize either raw spelling. Task 7 refuses it rather than silently broadening the pattern. No grammar change.

- [x] **Step 4: Run the tests to verify they pass**

Run: `go test ./internal/keypattern -count=2`
Expected: PASS.

- [x] **Step 5: Commit**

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

  type TransferReason string
  const (
      ReasonHarnessUnsupported   TransferReason = "harness-unsupported"
      ReasonUnsupportedFormat    TransferReason = "unsupported-format"
      ReasonInvalidSyntax        TransferReason = "invalid-syntax"
      ReasonAmbiguousDocument    TransferReason = "ambiguous-document"
      ReasonUnsupportedFile      TransferReason = "unsupported-file"
      ReasonUnsupportedPath      TransferReason = "unsupported-path"
      ReasonExcludedPath         TransferReason = "excluded-path"
      ReasonValueOutsideDomain   TransferReason = "value-outside-domain"
      ReasonCredentialUnclassified TransferReason = "credential-unclassified"
      ReasonCredentialConflict   TransferReason = "credential-conflict"
      ReasonDependencyMissing    TransferReason = "dependency-missing"
      ReasonUnauthorizedReference TransferReason = "unauthorized-reference"
      ReasonWriteBackChanged     TransferReason = "writeback-changed"
      ReasonBaselineMissing      TransferReason = "baseline-missing"
      ReasonBaselineUnrecordable TransferReason = "baseline-unrecordable"
      ReasonLimitExceeded        TransferReason = "limit-exceeded"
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
      Reason      TransferReason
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
      HarnessVersion() string
      FileSupported(path string) bool
      DecidesContainer(path []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision
      Decides(path []string, node *configdecode.TransferValue, ctx *PolicyContext) Decision
      Compare(path []string) CompareMode
      Consent(path []string) (Consent, bool)
  }

  type TransferRequest struct {
      Path         string
      Content      []byte
      Agent        string
      Direction    Direction
      UserPatterns []keypattern.Pattern
      DeclaredEnvVars map[string][]string // name -> hosts a declaration scopes
  }

  type TransferRefusal struct {
      Reason TransferReason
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
      Declarable   [][]string
      Approved     [][]string
      // Automatic is false when the harness has no reviewed policy: the walk
      // ran tier-only, so only user-declared paths could be authorized.
      Automatic bool
  }

  func Transfer(req TransferRequest) TransferResult
  func PolicyFor(agentName string) (TransferPolicy, bool)
  // RenderBaseline renders a baseline-missing/baseline-unrecordable reason once
  // per agent; unlike Render it takes no file and no location.
  func RenderBaseline(agent string, reason TransferReason) string
  ```

- [x] **Step 1: Write the failing walker tests**

`internal/sandbox/readback/transfer_test.go`, with a test policy fixture (a small allow/refuse predicate over paths that answers `Allow`/`Refuse`/`Unreviewed`/`StaticCredential`/`AuthorizedReference` and honours `DeclaredEnvVars` host scoping, so the disposition and negative-reference cases below can drive it):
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
- `TestTransferRefusesAnUnsixTerminatedOrUnauthorizedReference`: `${X` and `{file:...}` render `unauthorized-reference` where no row authorizes them.
- `TestTransferRefusesAReferenceUnderAUserPath`: a well-formed `${ENVVAR}` under a declared `mcp.**` path stays `unauthorized-reference`; the tier never admits a reference (G1).
- `TestTransferExemptsThePolicyNamedKeyOfAnAuthorizedReference`: a `provider.x.options.apiKey` holding `${X_API_KEY}` whose declaration covers the provider host passes without `excluded-path`; the same member key holding an undeclared `${X}` or `{file:/etc/key}` still refuses, but only with the leaf's own `unauthorized-reference`, never `excluded-path`; a reference-shaped member key under a user-declared path that no policy names still refuses `unauthorized-reference`; and a secret-shaped member key on a path no policy names still refuses `excluded-path`.
- `TestTransferExemptsAStaticCredentialValueFromTheShapeRules`: a token-shaped literal at `provider.x.options.apiKey` — a policy `StaticCredential` — passes the walk without `excluded-path`; the same value at a display name and at a user-declared path still refuses `excluded-path`; and the literal the accepted location carries is the original value, so Task 5 replaces that value with `${X_API_KEY}`.
- `TestRefusalPrecedence`: refusals spanning every class render the highest class only, and the message never contains input text.

- [x] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/readback -run 'TestTransfer|TestRefusal' -v`
Expected: build failure, `undefined: Transfer`.

- [x] **Step 3: Implement the walker and decisions**

`Transfer` resolves `PolicyFor(req.Agent)`. With a policy, it refuses a policy-unsupported file as `unsupported-file`. Without one it runs tier-only: `Automatic` is false, the known formats are file-supported, every path is `Unreviewed`, and only a matching user pattern can authorize an entry. Either way it calls `configdecode.ParseTransfer` and walks the tree in document order. Every object member and container asks `DecidesContainer` then `Decides`; a `Refuse`/`Unreviewed` appends a refusal; `StaticCredential` records the location for Task 5; `AuthorizedReference` records the binding — the reference name, the provider path and id, and the hosts its declaration scopes — so the write-back's D8 consent (Task 8) reads the same binding a literal produces. The tier is applied during the walk: an `Unreviewed` leaf becomes `Approved` when a pattern matches its path, and an `Unreviewed` container is cleared only when a pattern matches the container's path — its member keys are checked first and its children are still walked, each authorized on its own. A leaf or member key that carries a reference (`${…}`, `{env:…}`, `{file:…}`, or an unterminated opening) stays `unauthorized-reference` even when a pattern matches; the tier admits paths, never references (G1). The shape rules (secret-shaped key or value, credential header or connection string, env/header table entry) run on every value leaf, every dynamic or unnamed member key, and the member keys of a cleared container, whether authorized by a reviewed policy or by the tier; a recognizable credential refuses as `excluded-path`. Two exemptions keep the authorized transform possible. First, a value leaf whose policy decision is `StaticCredential` is never shape-checked: Task 5 replaces it with its `${<ID>_API_KEY}` placeholder, so a literal that happens to look credential-shaped at `provider.<id>.options.apiKey` still reaches the replacement instead of being refused `excluded-path`. Second, the member key at that same path — one whose exact path the reviewed policy statically names — is never shape-checked either, because a reviewed policy is expected to name it and the leaf's own decision carries the reason. A value leaf at an `AuthorizedReference` path is a reference, not a static credential: it is not shape-checked as a literal but still needs its declaration and host scope, and a refused reference keeps its refusal reason — an undeclared `${X}`, a wrong host scope, or a `{file:…}` yields `unauthorized-reference`/`credential-conflict`, never `excluded-path`. `{file:…}` at `apiKey` therefore renders `unauthorized-reference`, matching Task 0 §6 and Task 5. Every other value leaf — a display name, a permission resource, a user-declared path, any path no policy classifies as `StaticCredential` — is still shape-checked, so the same secret-shaped literal there refuses `excluded-path`, and a numeric or enum-looking `apiKey` the policy does not classify as `StaticCredential` refuses too. Every dynamic or unnamed member key, and every key at a path no policy names, is still shape-checked, so a secret-shaped key there refuses `excluded-path`; a reference at a path no policy authorizes refuses `unauthorized-reference`. A refusal's `Location` is rendered at the moment it is recorded — statically named segments stay literal, every other segment is `<key N>` from one document-level counter — so raw decoded key text never reaches `Render`, a log, or a finding. After the walk it collects `Dependencies` from every reference in the encoded content, introduced or pre-existing, and encodes only when `len(Refusals) == 0`.

- [x] **Step 4: Implement the refusal rendering**

`transfer_refusal.go`: reason rank table, `Highest([]TransferRefusal) (TransferRefusal, bool)`, `Render(file string, direction Direction, refusals []TransferRefusal) string` producing the Task 0 §6 texts. The precedence table carries every reason code, including the write-back-only `baseline-missing` and `baseline-unrecordable`, which sit in the same tier. Both are the baseline condition, not a path: they are session-level, carry no location or byte offset, omit the `(at …)` clause, and are rendered once per agent rather than per config file, so they get their own `RenderBaseline(agent string, reason TransferReason) string` instead of going through the per-file `Render`. `baseline-missing` says the launch baseline was not recorded, no new managed version is installed, and the agent should be started again with learn mode to record one. `baseline-unrecordable` says nothing was recorded because the launch content held a credential that could not be replaced by a secret placeholder, no new managed version is installed, and the value should be moved into `env.secret.yaml` and the agent started again. `Render` receives only the file name, the direction, and the already-rendered locations; it never receives content, a raw key, or a value.

- [x] **Step 5: Run the tests to verify they pass**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/readback -run 'TestTransfer|TestRefusal' -count=2`
Expected: PASS.


**As built (deviations from the interface above):** `TransferPolicy` also has `StaticSegment(path []string) bool`, so the walker knows which member names a location may show; `TransferRefusal` carries an `Offset` (-1 when none); `Render` takes the harness name (`Render(file, agentName, direction, refusals)`) for the user-scope directory and the `harness-unsupported` text; an array's elements are decided at the array's own path, and the array is shape-checked as a whole (a flag and its credential argument); a member key no policy names is shape-checked as a stored-secret name (`looksLikeSecretShapedKey` and `namesAStoredSecret`, so a `maxTokens` count passes); and a non-object root refuses `value-outside-domain`, since no pattern could authorize it. A list row (modalities, a provider allow/deny list, `plugin`) admits only a flat array of reviewed items, and a name/value record that carries a value under a credential-shaped name refuses as a container. The `sanitize.go` document path stays until Task 9 retires the heuristic, since the seed and write-back still call it.

- [x] **Step 6: Commit**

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

- [x] **Step 1: Write the failing policy tests**

`internal/sandbox/readback/opencode2_policy_test.go`, one test per row family, using catalogue fixtures and the Task 0 §2 table. Each test asserts the decision for a positive value and for the boundary cases Task 0 names:
- `TestOpencode2SchemaRow`: both cited `$schema` URLs are allowed; a third URL is `value-outside-domain`.
- `TestOpencode2ProviderIDGrammar`: `^[a-z][a-z0-9.-]{0,63}$`; `302ai`, `a_b`, and a 65-character id refuse.
- `TestOpencode2NPMFollowsTheProvider`: the provider's snapshot `npm` and `@ai-sdk/openai-compatible` for an off-snapshot provider pass; another provider's `npm` refuses.
- `TestOpencode2BaseURLDomain`: empty/`/`/snapshot-path passes; userinfo, query, fragment, a non-snapshot path, and `http://` for a keyed provider refuse; loopback and host-gateway `http://` pass; a keyless provider may use `http://` on a list path.
- `TestOpencode2ModelReferenceDomain`: a provider id declared in the document or the snapshot passes; `a/b` as a provider id refuses; a model id outside both refuses.
- `TestOpencode2PermissionRules`: v2 action set minus `mcp.use`/`plugin.use`/`integration.connect`; v1 aliases `bash`/`write`/`patch`/`task`; effects `allow`/`ask`/`deny`; the bounded resource alphabet; `{`/`}`/`$` in a resource refuse; a v1 multi-member object is allowed and keeps order.
- `TestOpencode2FiniteDomains`: booleans, cost 0–1000, limits 0–100 000 000, modalities, interleaved, `share`, `default_agent`, `compaction.buffer`, `shell`; out-of-range values refuse.
- `TestOpencode2ExcludedPaths`: `provider.<id>.options.apiKey` is `StaticCredential`; `mcp.*.headers`, `mcp.*.oauth`, `mcp.*.environment`, model `headers`, and credential-named model `options` refuse as `excluded-path`; a numeric or enum-looking `apiKey` refuses.
- `TestOpencode2UnreviewedPaths`: any other `options` member, `plugins` selectors, local `mcp`, every remote `mcp.<name>` entry until the D7 path list exists, `agent`, `command`, `instructions`, and unknown top-level keys are `Unreviewed`.
- `TestOpencode2FileSet`: `opencode.json`/`opencode.jsonc` are supported; `config.json` is `unsupported-file`; another `opencode*.json*` name refuses.
- `TestOpencode2V1V2PairsAreAmbiguous`: one document carrying both spellings of a pair refuses as `ambiguous-document`; `opencode2Spelling` reports the v2 spelling for the write-back comparison.
- `TestOpencode2ShapeRulesAddRefusals`: a token-shaped display name, a credential header inside a permission resource, and a secret-shaped `baseURL` host label each refuse, so a reviewed domain does not authorize a recognizable credential.
- `TestOpencode2G4AndConsentRows`: the `Compare` mapping covers exactly G4's groups (permissions as an ordered group; `npm`, `plugins`, `shell`, `baseURL`, `apiKey` references, every `mcp.*`, `share`, `default_agent`, `formatter`, `lsp`), and `Consent` reports `ConsentProvider` for a provider entry the baseline lacks, for a `model`, `small_model`, or `websearch.provider` that names a provider the baseline lacks (even when that provider is keyless and the candidate adds no `provider` entry or `apiKey`), and `ConsentAPIKey` for an `apiKey` it lacks — whether the candidate supplies that key as a literal (transformed to `${<ID>_API_KEY}`) or as a declared reference (`${X_API_KEY}`); `Consent` keys on the path, not the value form, so both produce the same individual consent. The policy's `Consent` fills only `Kind`, `Provider`, and `Host` and leaves `EnvVar` empty — the path decides *that* a key is consented, not which env var it binds; the write-back comparison fills `EnvVar` from the candidate binding (the reference's name, or the literal's derived `<ID>_API_KEY`). A model-targeting consent carries the named provider id in `Provider` (Task 8 Step 5), no `EnvVar`, and the merged endpoint host — the provider's merged `baseURL` host when present, else the snapshot `api` host — and carries that host whenever either resolves; `websearch.provider` values `false` and `"random"` name no provider and produce no consent (O7).

- [x] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/readback -run 'TestOpencode2' -v`
Expected: build failure, `undefined: opencode2TransferPolicy`.

- [x] **Step 3: Implement the policy**

`opencode2_policy.go` implements `TransferPolicy` with a switch on `path[0]` and delegated predicates. It embeds the reviewed version (`"v2.2.5"`) and the catalogue from `modelsdev.Pin()`. The two spellings normalize through one helper (`opencode2Spelling(path) (v2 []string, ok bool)`) so the G4 comparison uses v2 names and the unit pass can detect a pair split across files: `SpellingPairs() [][2]string` names each pair, and a policy helper maps an existing key set to its v2 spelling. `Compare` and `Consent` are a second switch over the same paths: `CompareOrderedGroup` for `permission`/`permissions` and `agent.<name>.permission(s)`, `CompareExact` for the remaining G4 paths, `CompareNone` elsewhere; `Consent` reports `ConsentProvider` for a provider entry, for the `model`/`small_model`/`websearch.provider` provider-target rows (a whole-value read the write-back comparison turns into consent only when the baseline lacks that provider), and `ConsentAPIKey` for a credential path. Being part of the policy, this table is reviewed against Task 0 G4, not inferred in the analyser. Domain facts come from Task 0 §2; no predicate invents a host table.

- [x] **Step 4: Add the whole-config fixtures**

`transfer_opencode2_test.go` carries the journey's `opencodeProviderDocument`, a quoted JSONC copy of the two `docs/configuration/agent.md` permission examples, the probe cases from Task 0 §1, and the refused real-config shape (local MCP only) as table cases through `Transfer`.

- [x] **Step 5: Run the tests to verify they pass**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/readback -run 'TestOpencode2|TestTransferOpencode2' -count=2`
Expected: PASS.


**As built:** `Consent` takes the node and the `PolicyContext` (`Consent(path, node, ctx)`), since a model or websearch target names its provider in the value and the host comes from the document; Task 3's interface changed with it. A dynamic key under a reviewed path (a provider id, a v1 permission pattern) is judged by the policy, not by the stored-secret key-name rule, so a `"**/secrets/**": "deny"` rule transfers; it still refuses a reference or a secret-shaped value in the key. A string `apiKey` is a `StaticCredential` whatever it reads (`"deny"` included, G2); a number or boolean refuses `credential-unclassified`, as does a key whose provider has no endpoint host. Two provider ids that derive the same `<ID>_API_KEY` refuse `credential-conflict` within the document, counted once per document so the check stays linear; the cross-file and cross-layer check belongs to the unit pass. Tests inject a policy through `transferWith` instead of swapping the `PolicyFor` registry.

- [x] **Step 6: Commit**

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
  func referenceName(value string) (form ReferenceForm, name string, ok bool)
  func hostsForProvider(node *configdecode.TransferValue, provider string, catalogue *modelsdev.Catalogue) []string
  ```
  `TransferResult.References` (Task 3) gains no new function: Task 5 populates it.

- [x] **Step 1: Write the failing tests**

`internal/sandbox/readback/transfer_credentials_test.go`:
- `TestTransferReplacesAStaticKeyAtItsLocation`: `provider.x.options.apiKey` becomes `${X_API_KEY}`, the returned credential carries `Path`, `Provider`, `EnvVar`, `Hosts`, and the member order is unchanged; the literal reaching replacement is the token-shaped value Task 3 exempts from the shape rules, so the walk accepts it and the replacement runs.
- `TestTransferRefusesAnEqualValueElsewhere`: the same value in a display name refuses the candidate rather than replacing it.
- `TestTransferRefusesAnUnresolvableProviderHost`: a provider with no `baseURL` and no snapshot `api` host refuses `credential-unclassified`.
- `TestTransferAcceptsADeclaredReferenceOnlyAtAPIKey`: `${X_API_KEY}`/`{env:X_API_KEY}` at `apiKey` pass when the declaration's hosts cover the provider host; at a display name they refuse `unauthorized-reference`.
- `TestTransferRefusesAFileReferenceAtAPIKey`: `{file:/etc/key}` refuses `unauthorized-reference`.
- `TestTransferRefusesAReferenceWithAWiderOrNarrowerScope`: a declaration covering a different host refuses `credential-conflict` on the seed.
- `TestTransferSharesOneSecretAcrossProvidersOnOneHost`: two providers on one host may reuse one name and host scope.
- `TestTransferCollectsEveryReferenceAsADependency`: a pre-existing `${ENVVAR}` in the authorized content is listed, not only substituted names.

- [x] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/readback -run 'TestTransfer' -v`
Expected: build failure, `undefined: replaceTransferNode`.

- [x] **Step 3: Implement replacement, references, and dependencies**

The walker collects credential decisions and calls `replaceTransferNode` for each; identical records for one path coalesce, a conflicting record refuses. A leaf the walk exempted from the shape rules by its `StaticCredential` decision is exactly what replacement consumes; a value at any other path that the shape rules refused never reaches here. Each `StaticCredential` replacement appends a `Credential` to `TransferResult.Credentials`; each accepted `AuthorizedReference` location (its declaration and host scope already checked by D6a, unchanged) appends a `CredentialReference` to `TransferResult.References` carrying the provider id, the env-var name, and the hosts that cover it. The `References` entry is a candidate binding, not a literal: it is what the write-back's D8 consent names for a provider whose key the candidate binds by declaration rather than by a literal it transformed. `referenceName` lexes exactly `${…}`, `{env:…}`, `{file:…}`, and an unterminated opening; every other string is a literal. `hostsForProvider` returns the provider's `baseURL` host, else the snapshot `api` host. The dependency list is every reference in the encoded content, introduced or pre-existing, and it is the authoritative requirement list for both entry points: the seed's `admit` and the write-back's `RequiresEnvVars` consume `Dependencies`, not the credential list.

- [x] **Step 4: Run the tests to verify they pass**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/readback -run 'TestTransfer' -count=2`
Expected: PASS.


**As built:** the policy, not the walker, resolves a credential's binding: a `StaticCredential` or `AuthorizedReference` decision carries a `Binding` (`CredentialBinding{Provider, EnvVar, Hosts}`), so the walker stays harness-agnostic, and `credentialForNode` takes the walk's static location and the source. `hostsForProvider` is the opencode2 policy's endpoint-host lookup, taking the transfer document; it returns one host. A reference's `Hosts` are the declared scopes that cover the endpoint host. After replacement, a literal still present anywhere in the tree (a string or number value, or a member name) refuses the candidate `excluded-path`. `TransferResult.Original` is a deep copy taken before the replacement.

- [x] **Step 5: Commit**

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
- Consumes: `keypattern.Compile` (Task 2); `configpaths.ConfigScopes`; `configdecode.FindFile`/`DecodeFile`; `viperconfig.WriteSettingAt`.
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

- [x] **Step 1: Write the failing tests**

`internal/learnpatterns/patterns_test.go`:
- `TestLoadReadsGenericAndPerSlugUserScopes`: a pattern in either user scope compiles; both are returned.
- `TestLoadRejectsAnInvalidPattern`: `"**"` produces a diagnostic and is not in `Patterns`.
- `TestLoadIgnoresAProjectEntryAndDiagnoses`: `Load` ignores a project-layer `learn.safe-key-patterns.opencode2: ["**"]` written to the project scope, returning no patterns and no error, and exactly one diagnostic naming the project scope; the per-slug user-scope invalid-pattern test remains for the same value in a user scope.
- `TestAppendWritesThePerSlugUserScope`: `Append` adds `learn.safe-key-patterns.<agent>` to the per-slug config file and does not duplicate an existing entry.
- `TestAppendRejectsAnUncompilablePattern`: `Append` with `"**"` returns an error naming the harness key and writes nothing; the error does not echo the raw pattern.

The project-entry coverage lives in `internal/learnpatterns/patterns_test.go`, not in `internal/viperconfig/load_test.go`: `viperconfig`'s tests are `package viperconfig`, and a test there cannot call `Load` because `learnpatterns` imports `viperconfig` for `WriteSettingAt` — an import cycle. The `learnpatterns` test writes the project-scope entry through `configdecode`, the same read path `Load` uses. Validation does not run on the merged config, which cannot tell the project layer it must ignore from a user layer; validating there would fail every launcher command on a project entry that the tier already drops.

- [x] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/learnpatterns -run 'TestLoad|TestAppend' -v`
Expected: build failure, `undefined: Load`.

- [x] **Step 3: Implement the tier store**

`Load` iterates `configpaths.ConfigScopes(paths, slug)`, reads each scope's `config.<ext>` through `configdecode.FindFile`/`DecodeFile`, and reads the nested `learn.safe-key-patterns.<agent>` list. A generic-user or per-slug-user entry compiles into `Patterns`; a project-scope entry is dropped with one diagnostic; an invalid user entry is dropped with a diagnostic naming the scope and the raw pattern, and never authorizes a path. `Append` compiles every raw pattern first, reads the per-slug scope's current list, appends the new ones without duplicates, and writes through `viperconfig.WriteSettingAt(scope.Dir, []string{"learn", "safe-key-patterns", agentName}, merged)`. A pattern `Append` cannot compile is rejected before any write, with an error that names the harness key and omits the raw pattern.

- [x] **Step 4: Validate the user scope, not the merged config**

Validation happens where the scope is known, not in `viperconfig`'s `NewResolver`/`validate`. `learnpatterns.Load` validates each user-scope entry and drops an invalid one with its diagnostic; `Append` rejects an uncompilable pattern before writing. The tests live in `learnpatterns` so they can call `Load` without the `viperconfig` ↔ `learnpatterns` import cycle; `viperconfig` itself does not validate `learn.safe-key-patterns`. In particular `validate.go` does not validate `learn.safe-key-patterns`: it runs on the merged viper config, which includes the project layer that `Load` must ignore, and it runs for every launcher command even when learn mode is off — so a project entry like `["**"]` must not fail launcher config loading. The consequence is that an invalid user entry is dropped with a diagnostic and never authorizes a path; it does not fail the whole launcher config for unrelated commands.

- [x] **Step 5: Run the tests to verify they pass**

Run: `go test ./internal/learnpatterns -count=2`
Expected: PASS.


**As built:** a project-scope diagnostic carries no `Entry` (one diagnostic for the scope, not per pattern); an unreadable scope config yields a diagnostic for that scope and authorizes nothing from it; `Append` needs a slug and writes nothing when every pattern is already present.

- [x] **Step 6: Commit**

```bash
git add internal/learnpatterns
git commit -m "feat(learn): add the user-authorized path tier (#849)"
```

---

### Task 7: First-run seed through the strict transfer

**Files:**
- Modify: `internal/firstrun/seed.go`
- Modify: `internal/firstrun/seed_test.go`
- Modify: `cmd/agents-sandbox/commands_cli.go`
- Modify: `cmd/agents-sandbox/cli_*_test.go` (the seed call site and its prompts)
- Test: `internal/firstrun/seed_test.go`, `cmd/agents-sandbox/cli_cli_test.go`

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
  `SeedResult` gains `TransferUnsupported bool`.

- [x] **Step 1: Write the failing seed tests**

`internal/firstrun/seed_test.go`:
- `TestSeedTransfersTheOpencode2Unit`: an `opencode.jsonc` with a provider literal and a permission rule is installed with `${PROVIDER_API_KEY}` and the rule in source order; the secret is written to `env.secret.yaml`.
- `TestSeedRefusesTheWholeUnit`: an `opencode.json` with a duplicate key and a valid `opencode.jsonc` beside it installs neither, and the error names the refused file.
- `TestSeedRefusesTheWholeUnitForConfigJSONWithAFixedGroup`: a host `config.json` holding a permission rule plus a valid `opencode.jsonc` installs neither, and the error names `config.json` as `unsupported-file` (O3).
- `TestSeedSkipsABenignConfigJSON`: a `config.json` holding only `$schema` is reported as skipped while `opencode.jsonc` installs; O3 refuses the unit only for a fixed-group member.
- `TestSeedRefusesAV1V2PairSplitAcrossTheUnit`: `permission` in `opencode.json` and `permissions` in `opencode.jsonc` refuse the unit as `ambiguous-document`.
- `TestSeedRequiresAPreexistingReferenceDeclaration`: an `opencode.jsonc` whose only reference is a pre-existing `${EXISTING}` refuses until a compatible user-scope declaration exists; with one it installs and writes no new secret.
- `TestSeedOffersToDeclareOnlyUnsupportedPaths`: a local `mcp` server named `srv` yields a `DeclareOffer` whose `Paths[0]` is `mcp.<key 1>` (display) while `Pattern(0)` is `mcp.srv` (the decoded path); an `excluded-path` refusal yields no offer.
- `TestSeedRefusesANormalizationAmbiguousOffer`: two servers keyed `srv.example` and `srv-example` both make `Pattern` return `ok == false` — normalization collapses both to the same segment sequence, so no pattern is written for either, and a value-free diagnostic is reported for each; a server named `srv` yields `mcp.srv` from `Pattern` in the same run.
- `TestSeedDoesNotOfferAWildcardSegment`: a server whose decoded segment is `**` (a key like `**`) yields an offer whose `Pattern(0)` reports `ok == false` — never a pattern that authorizes its siblings — and acceptance writes no pattern and reports a value-free diagnostic; the unrepresentable entry may still be rendered as `mcp.<key 1>`, but no pattern reaches `learnpatterns.Append`.
- `TestSeedWritesTheDeclaredPatternOnAcceptanceAndReWalks`: an accepting `Declare` gets `mcp.srv` — the decoded pattern, not the rendered `mcp.<key 1>` — appended to the per-slug scope, and the same run then installs the file.

`cmd/agents-sandbox/cli_cli_test.go`: `TestCLISeedRunsTheDeclareOfferOnlyInteractively` — an interactive first run prompts once and a non-interactive run does not.

- [x] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/firstrun ./cmd/agents-sandbox -run 'TestSeed|TestCLISeed' -v`
Expected: build failure, `unknown field opts`.

- [x] **Step 3: Replace sanitization with the transfer**

`prepareHostFile` calls `readback.Transfer` with `Direction: TransferSeed`, the resolved patterns, and the declared env vars (from `envsecret` across user scopes). It stores `TransferResult` in `preparedFile`; `placeholderStaticValues` and the `readback.ClassifyConfigContent` pre-check are removed here (the transfer classifies). `seedCandidates` treats the harness's merged names as one unit. `config.json` is a member even though the launcher merges no snippet by its name: it is unseeded, and it refuses the unit only when it holds a path the policy marks `CompareExact`/`CompareOrderedGroup` (O3's "holding G4-class content"); a benign `config.json` is reported and skipped. The unit pass parses each member and refuses the unit as `ambiguous-document` when the v1 and v2 spellings of one pair are split across files. `admit` decides every name in `TransferResult.Dependencies`, not the credential list, so a pre-existing reference needs its declaration like an introduced one. When any member refuses, `installHostFile` skips the whole unit with `Render`. The declare offer runs after the prepare pass: if every refusal for a file is `unsupported-path`, build a `DeclareOffer` whose `Paths` holds the rendered locations for display and whose unexported `decoded` holds the corresponding decoded key paths, then call `opts.Declare`. On acceptance, build the appended patterns from `offer.Pattern(index)` over the accepted entries. Any `Pattern(index)` that reports `ok == false` — a normalization that is not the identity for every decoded segment (an empty, `*`, or `**` segment, or one `NormalizeKeyPath` would split or lowercase, so two raw spellings share the pattern) — is skipped rather than appended. The offer never writes a lossy or wildcard pattern that could authorize a raw spelling or sibling the user never named, and the run reports it as a value-free diagnostic (no raw key, no pattern). The appended pattern is built from each identity-normalized decoded path, so the re-walk matches the same key path it matches against. Pass the appended patterns to `learnpatterns.Append`, then re-prepare that file once.

- [x] **Step 4: Run the tests to verify they pass**

Run: `go test -tags microsandbox_ffi_path ./internal/firstrun ./cmd/agents-sandbox -run 'TestSeed|TestCLISeed' -count=2`
Expected: PASS.


**As built:** only a harness with a reviewed policy (opencode2) takes the strict path in Task 7; every other harness keeps the heuristic seed until Task 9 retires it. `TransferPolicy` gained `UnitMember` (the unit, `config.json` included) and `SpellingPairs` (the split-pair check), and `TransferResult.Declarable` is `[]DeclarablePath{Path, Container}`, parallel to the unsupported-path refusals. A refused container's offer pattern names its descendants (`mcp.srv.**`): the tier authorizes a container's children only through a pattern that matches them, so `mcp.srv` alone would leave the re-walk refusing. `Declare` returns the patterns it accepted; the seed appends only patterns the offer itself made. A snippet-pattern file outside the unit (`opencode-model.json`) is reported with the `unsupported-file` text and does not refuse the unit. The CLI loads the tier with `learnpatterns.Load`, warns per diagnostic, and offers the declare prompt only on an interactive terminal (`seedOptions` in `commands_cli.go`; the test is `TestRunFirstRunSeedRunsTheDeclareOfferInteractively` in `cli_run_options_test.go`, beside the other first-run seam tests). `Pattern.String`, `opencode2Spelling`, and `RenderBaseline` carry `//deadcode:ignore` markers until Task 8 wires them. The unit pass refuses a provider two members both declare (the harness merges them, so one member's `baseURL` would redirect the other's key) and a credential two members claim with different values or scopes, writes every secret before any managed copy, and removes the copies it wrote when a later one fails; a pattern accepted for one member applies to the later members' walks, and a pattern that could not be saved is reported. The declare offers run before the seed takes its slug lock (no lock is held across a prompt); under the lock the seed re-walks the unit with the accepted patterns and refuses the unit, saving nothing, when one of them allows a path its offer did not name (a pattern matches the normalized path, so `mcp.srv.**` also reaches `mcp.srv-other`). A literal one member replaced that recurs in another member's output refuses the unit `excluded-path`. `HostFiles` keeps every unit member, `config.json` and an over-cap member included, so the CLI seed sees what the unit pass refuses; an over-cap member hashes as a marker. The offer shows each path as the pattern it saves, and a key no pattern can spell (`a/b`) is not offered. An empty `apiKey` holds no credential and transfers as is; a catalogue host is compared without its port. A catalogued provider without an API host whose SDK addresses one fixed endpoint (`anthropic`, `openai`, `google`, and eight more) binds its key to the reviewed `modelsdev.DefaultHost` entry (D6a, amended 2026-12-13; a catalogue refresh must classify every new hostless provider, see Task 0 §4 item 6); a region- or account-bound provider (`azure`, `amazon-bedrock`, `google-vertex`) still refuses a literal key as `credential-unclassified` unless the document sets a `baseURL`.

- [x] **Step 5: Commit**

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
- Modify: `internal/sandbox/reprovision/config_files.go` (export the resolved managed-config layer set)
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
- Test: `internal/configmerge/layers_test.go`, `transfer_writeback_test.go`, `analyser/managed_config_test.go`, `analyser/apply_test.go`, `learn/analyse_test.go`, `learn/run_test.go`, `learn/session_state_test.go`, `learn/prompt_test.go`, `state/schema_test.go`, `session/run_test.go`, `cmd/agents-sandbox/cli_config_test.go`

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
  type Ownership map[string]int // NUL-joined decoded key path -> index of the layer that sets it
  func BuildLayers(configPath, pattern string, layers []SnippetLayer) (MergedConfig, Ownership, error)

  // package reprovision
  type ManagedConfigLayers struct {
      ConfigPath  string
      Pattern     string
      Layers      []configmerge.SnippetLayer // resolved generic, per-slug, project (gated)
      CandidateAt int                        // the per-slug layer index
  }
  func ManagedConfigLayersFor(agentName, configSlug string) (ManagedConfigLayers, error)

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
  `Finding` gains `RequiresIndividualConsent bool`; `applyFinding` prompts even under `AcceptAll` when it is set.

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
- `TestWriteBackRefusesAMissingBaseline`: a `LearnBaselineMissing` baseline yields one `baseline-missing` refusal with no consents and no delta, whatever the candidate adds; the rendered text omits the `(at …)` clause and names no file.
- `TestWriteBackRefusesAnUnrecordableBaseline`: a `LearnBaselineUnrecordable` baseline yields one `baseline-unrecordable` refusal with no consents and no delta.
- `TestWriteBackConsentsAMissingKeyAgainstAPresentBaseline`: against a `LearnBaselinePresent` baseline, a candidate that adds a provider or `apiKey` the baseline lacks still yields D8 consent, not `writeback-changed`.
- `TestWriteBackWritesOnlyThePerSlugDelta`: a key owned by the generic or project layer is absent from the written content; the finding text names the higher layer, not the value (O2).

`analyser/managed_config_test.go`: `TestManagedConfigUsesTheStrictTransfer`, `TestManagedConfigConsentFindingIsNeverAcceptedBySaveAll`, `TestManagedConfigNewAuthorizedReferenceNeedsConsent`, `TestManagedConfigPrunesAHigherLayerKey`, `TestManagedConfigPruneLeavesNoFinding`, `TestManagedConfigConsentFindingsPrecedeTheMainFinding`, `TestManagedConfigPreexistingReferenceRequiresDeclaration`. `TestManagedConfigNewAuthorizedReferenceNeedsConsent` drives the same new-`apiKey`-reference case through the analyser: it yields a `ConsentAPIKey` finding naming the reference's env var and the merged endpoint host, wording `Save all` cannot accept, ordered before the main finding exactly as the literal case is.
`analyser/apply_test.go`: `TestApplyNeverAcceptsAConsentFindingUnderSaveAll`.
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

`BuildLayers` reuses `scanSnippets`' per-file decode and merge order, substituting the candidate in its layer and recording the owning layer per decoded key path. `reprovision.ManagedConfigLayersFor` resolves the agent's snippet pattern and agent-config dirs through `ResolveConfigSource` (primary or legacy dir), not raw `ConfigScopes`; the project layer is absent when `WithProjectLayer` is off. The baseline is not rescanned: `prepare.Session` exposes the launcher content `prepare` already computed — a new `(*reprovision.ConfigFiles).ProvisionedMainConfig()` returning `mainConfigContent()` (merged snippets, or the host drop-in fallback when no snippet exists) with `MergedPath` — and `session.Run` hands it to `learn.CaptureBaseline` after prepare and before attach; the live run compares against it in memory.

`CaptureBaseline` persists the baseline before attach, so a crash before attach leaves a usable record. Empty provided content means the launcher produced no content, hence no snapshot: it records `AgentConfigState: LearnBaselineEmpty` with no `AgentConfigPath`. Non-empty content goes through the baseline transform: it replaces every path the policy classifies as a credential with its placeholder, then applies the transfer's shape rules to the whole document. Any secret-shaped literal that remains — a path the policy did not classify (a harness with no policy) or one it excludes (`mcp.*.headers`, `mcp.*.oauth`) — makes the snapshot unrecordable: it records `LearnBaselineUnrecordable` and writes no snapshot file, so no raw secret reaches disk. Otherwise it writes the sanitized snapshot `0o600` beside the learn artefact and records `AgentConfigState: LearnBaselinePresent` and `AgentConfigPath` in the initial session record. The baseline is never recorded as empty unless the content was empty.

`state.LearnSession` gains `AgentConfigPath`/`AgentConfigState`, which bumps `HomeStateSchema` to 7 in `internal/sandbox/state/schema.go` and adds the schema-7 field-set entry in `schema_test.go`; an older binary refuses a schema-7 document with its upgrade message rather than round-tripping the fields away. `learn.PreserveForReplay` now only saves the observation artefact: it neither records nor sanitizes the snapshot (it still records the observation artefact path).

Replay (`runConfigLearn`) gates on the recorded state, not on whether a snapshot path exists. `LearnBaselineEmpty` needs no snapshot file: it means first write-back (O1). `LearnBaselinePresent` requires a readable snapshot; a missing or unreadable file refuses as `baseline-missing`. The zero-value `LearnBaselineMissing` — a record written before the field existed (a legacy or partially upgraded state), or one marked as never having captured — refuses as `baseline-missing`, and `LearnBaselineUnrecordable` refuses as `baseline-unrecordable`. An empty `AgentConfigPath` does not by itself mean "no baseline"; the recorded state decides. Against a `Present` baseline, a missing provider or key still goes through D8 consent in the comparison, not `writeback-changed`. Clearing the record — both the `config learn` consumption and `Finish`'s interactive "Not now" path — deletes the snapshot file with the artefact. `reprovision.ManagedConfigEffect` implements `ManagedEffect`: `Baseline` returns the snapshot and its state, `Proposed` folds the candidate into the current layers. `learn.analyse` loads the tier with `var loadPatterns = learnpatterns.Load` and passes both to `ManagedConfigFacts`.

- [ ] **Step 5: Implement G4, D8, and D9 over the merged effect**

`ManagedConfigFindings` runs the candidate through `Transfer` for authorization and replacement, then asks the effect for the proposed merged content (the candidate folded into its layer over generic/per-slug/project). `CompareManagedEffect` parses the recorded baseline, the candidate's `Original` document, and the proposed merged document, and receives the candidate bindings (`TransferResult.Credentials` and `.References`). For every policy path whose `Compare` is not `CompareNone` it compares the normalized merged value or ordered group; a difference is `writeback-changed`. Credential paths compare the *candidate's original* value with the baseline, so a literal where the managed config holds a reference refuses (D6a). Every path matching a `patterns` entry is compared exactly, whether or not the policy names it, and in both directions, so a removed declared path also refuses (D9).

A candidate `apiKey` that the baseline does not already hold is a new binding, so before it can become a consent its scope must cover where the key will actually travel. `Transfer` checked each reference against the candidate's own provider endpoint host; the write-back must check the endpoint of the *merged* effect it is about to install. For each candidate binding at an `apiKey` path — a `Credential` (a literal Task 5 transformed to `${<ID>_API_KEY}`) or a `CredentialReference` (`${X_API_KEY}`) alike — resolve the endpoint from the proposed merged document: the merged `provider.<id>.options.baseURL` host when present, else the snapshot `api` host (`hostsForProvider` semantics). Task 5 derives a literal's `<ID>_API_KEY` declaration `Hosts` from the candidate's own provider endpoint, so it has the same exposure as a reference. The binding's `Hosts` must cover that host. If it does not, refuse `writeback-changed` — D6a on the write-back, which applies to the declaration Task 5 creates as much as to a pre-existing reference — even when the candidate's own `baseURL` would have matched, because a higher layer can set `baseURL` to a host the binding does not cover while the candidate's own `baseURL` is pruned from the written delta (Step 6). Only when the merged endpoint is covered and the baseline lacks that `apiKey` does the comparison emit `ConsentAPIKey`, carrying `Provider`, `EnvVar` (the reference's name, or the literal's derived `<ID>_API_KEY`), and the merged endpoint `Host`. A literal and a reference therefore both carry a usable env-var name, and the consent names the host the secret will reach, not the candidate's. `ConsentProvider` stays as it is and carries no `EnvVar`.

Every new provider a candidate *targets*, not only one it declares, is a D8 consent (O7). The comparison reads the candidate's `model`, `small_model`, and `websearch.provider`: split `model`/`small_model` at the first `/` to get the provider id, and treat `websearch.provider` `false` and `"random"` as naming no provider. If the named provider is absent from the baseline, emit one `ConsentProvider` with that provider id, no `EnvVar`, and — in `Host` — the merged endpoint host resolved from the proposed merged document: the merged `provider.<id>.options.baseURL` host when present, else the snapshot `api` host, the same resolution the `ConsentAPIKey` rule uses. Emit `Host` whenever either resolves, not only when the catalogue has an `api` host, because a new provider can declare its own `baseURL` on an empty baseline and the consent must name the host the traffic actually reaches (D8). If the candidate also adds that provider entry, the same `ConsentProvider` covers both — emit one, not a duplicate; a provider-entry consent and a model target for the same candidate provider coalesce into that one consent, resolved from the same merged endpoint — and a model that targets a provider already in the baseline adds no consent. This is D8/O7 consent for a data redirect, not `writeback-changed`: a keyless `provider.<id>` the candidate declares is a consent by the provider-entry rule, and a `model` pointing at a provider the baseline never held is the same redirect even when nothing keyed travels.

Against a `LearnBaselineEmpty` baseline, a missing provider entry or credential yields `ConsentProvider` (from the comparison) or `ConsentAPIKey` (from the candidate bindings under the merged-endpoint rule above), not `writeback-changed` (O1, D8). The baseline comparison decides whether the path is new; once it is, a literal transformed to `${<ID>_API_KEY}` and a declared reference `${X_API_KEY}` both go through the same individual D8 consent, so an agent cannot bind an existing secret to a provider without consent and neither form is `writeback-changed`. Against a `LearnBaselinePresent` baseline a missing provider or key goes through the same D8 consent, not `writeback-changed`. A `LearnBaselineMissing` baseline makes `CompareManagedEffect` return one `baseline-missing` refusal, and `LearnBaselineUnrecordable` one `baseline-unrecordable` refusal, each with no consents and no delta; that refusal precedence is fixed, so neither state reaches the endpoint or consent checks. `ManagedConfigFindings` renders it once per agent with `RenderBaseline` (no location, no `(at …)`) without a managed finding. In both cases no new managed version is installed. For `baseline-missing`, the remedy is re-running with learn mode, which records a baseline; for `baseline-unrecordable`, the launch content holds a credential that must move into `env.secret.yaml` before a re-run can record one.

- [ ] **Step 6: Prune the delta and order consent findings**

After a clean comparison, rebuild the managed content from the candidate restricted to paths whose `Ownership` index is `CandidateAt`; a candidate whose only changes belong to a higher layer produces no finding, and the finding text names the layer. Recompute `RequiresEnvVars` from the pruned content's dependency list. Emit each consent finding *before* the main finding in the returned slice, so `Apply` prompts and records the grant before it plans the dependent file; under `Save all` the consent finding still prompts (`RequiresIndividualConsent`), and the main finding's `requireConsent` reads the batch's grants.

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

- `TestSeedReportsAnUnsupportedHarnessOnce`: seeding a harness without a policy and with no declared pattern writes no managed config, copies instruction files, and returns one `TransferUnsupported` flag; the caller's error names the harness and says automatic transfer is not available.
- `TestSeedTierOnlyStillTransfersADeclaredPath`: the same harness with a declared path seeds the authorized content, and the run still reports that automatic transfer is unavailable.
- `TestManagedConfigFindingsReportAnUnsupportedHarnessOnce`: one warning for the agent, no findings without a declared pattern; with a declared pattern, one warning and the authorized finding.
- `TestNoHeuristicTransferRemains`: a harness with no policy, no declared pattern, and a credential-bearing host config is never copied, even when every value would have been substitutable before.
- `TestTransferMatrix`: AC1's table-driven matrix, retargeted from the retired heuristic: format (JSON/JSONC/YAML/TOML-unsupported) × context (top-level scalar, nested table, env/headers table, `{name,value}` pair, args list, command string) × key class (secret-named, count-named, non-secret), each cell asserting refuse/accept through `Transfer` with a positive control; unsupported cells are explicit.
- `TestTransferLineBreakMatrix`: the original CRLF/LF/no-trailing-newline cells through the new boundary, replacing the deleted sanitizer matrix cases.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/firstrun ./internal/sandbox/analyser ./internal/sandbox/readback -run 'TestSeedReports|TestSeedTierOnly|TestManagedConfigFindingsReport|TestNoHeuristic' -v`
Expected: FAIL — the heuristic still copies the config.

- [ ] **Step 3: Delete the heuristic and wire the report**

Remove the sanitizer's transfer path and its heuristic matrix; retarget the matrix and the line-break cases onto `Transfer` as `transfer_matrix_test.go` (AC1), keeping only the read-back-owned assertions in `sanitize_test.go`. In `SeedFromHost`, call `readback.Transfer` for every candidate whether or not a policy exists: a missing policy makes the walk tier-only (`Automatic == false`). Install what the walk authorized, and set `TransferUnsupported` with one error naming the harness when `Automatic` is false. In `ManagedConfigFindings`, do the same once before the loop: one warning for the agent, and findings only for content the tier authorized. Update the CLI warning to print the harness message once, not a per-file skip.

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
- Modify: `.operator-shared/specs/onboarding/learn-mode/config-transfer.md` (fold the settled policy; remove the target-only status)
- Modify: `.operator-shared/specs/onboarding/learn-mode/findings-and-apply.md`, `home-read-back.md`, `onboarding.md`
- Modify: `.operator-shared/plans/2026-12-03-strict-transfer-task0.md` (keep evidence; point at the spec)
- Modify: `.operator-shared/plans/2026-11-28-strict-config-transfer.md` (close the remaining tasks; delete the plan)
- Modify: `README.md`, `docs/learn-your-setup.md`, `docs/configuration/agent.md`, `docs/configuration/secrets.md`
- Create: `.operator-shared/guides/config-transfer-policy-maintenance.md`
- Create: `changelog.d/<PR>.changed.md`
- Modify: `test/msb/journeys/config_learn.go`, `assert_scope.go` (new assertions)
- Test: `test/msb/journeys` (learn-mode journeys)

**Interfaces:**
- Consumes: everything above.
- Produces: user- and maintainer-facing documentation, the breaking-change fragment, and passing learn-mode journeys.

- [ ] **Step 1: Fold the policy into the target contract**

Move the settled clauses from the Task 0 record into `config-transfer.md`: the opencode2 policy rows and their domains, G1–G4, O1–O8, the reason codes and precedence (including the write-back-only `baseline-missing` and `baseline-unrecordable` codes and their texts), the refusal texts, and the user-tier clauses. The record keeps only the probe evidence, the snapshot provenance, and a pointer to the spec. The spec's "Status and scope" no longer calls itself a target-only contract; it states the implemented boundary and its stated limitations.

- [ ] **Step 2: Update the learn-mode specs and user docs**

Rewrite `findings-and-apply.md`'s sanitizer section as the strict boundary: transfer unit, refusal preservation, per-slug delta, consent, and the declared-path provenance. Update `home-read-back.md`'s "what is copied" claims and `onboarding.md`'s first-run outcome. Update `README.md`, `docs/learn-your-setup.md`, `docs/configuration/agent.md`, and `docs/configuration/secrets.md` with the supported scope, intentional refusals, how to declare a path, comment removal, that only opencode2 transfers automatically until its policy siblings land, and that a declared path still transfers for a harness without a policy.

- [ ] **Step 3: Add the maintenance runbook**

`.operator-shared/guides/config-transfer-policy-maintenance.md`: evidence provenance, the probe procedure against a new harness binary, the models.dev snapshot refresh (`make modelsdev-catalogue`), what a snapshot update may and may not authorize, and the review checklist for a new policy row.

- [ ] **Step 4: Add the breaking-change fragment**

`changelog.d/<PR>.changed.md`: automatic config transfer now applies only to opencode2; every other harness reports that automatic transfer is not available until its policy lands, though a path the user declares still transfers. Automatic transfer also refuses ambiguous JSON/YAML (duplicate key, trailing data, second YAML document, JSON5-only syntax), re-serializes JSON/YAML without comments, and no longer copies settings outside the reviewed policy. End the fragment with `(#849)`.

- [ ] **Step 5: Update the learn-mode journeys**

`config-learn-replay`: assert the first write-back on an empty baseline offers D8 consent and, when declined, writes nothing; when accepted, writes the per-slug provider snippet and its placeholder. Add a seed journey case that transfers the provider document, and one that refuses a local MCP server and accepts the declare offer. Extend `ScopeWant` to assert provider consent and the `${ENVVAR}` placeholder, and add `StepAssertManagedConfigExcludesKey` for a pruned higher-layer key. Add `TestAfterRunReplayWithAStoppedVM` beside the existing learned-config replay tests: a stopped or expired VM with an available home still analyses and applies, while a replaced or missing home keeps the existing refusal.

- [ ] **Step 6: Record the compatibility measurement**

Add the measured whole-config result to the spec's "Support and compatibility acceptance": the journey provider document passes; the real opencode2 config in Task 0 §3 refuses only its local MCP server until the path is declared, then transfers; the 40/3 measurement remains unverified. State each limitation the check found.

- [ ] **Step 7: Close the umbrella plan**

Check off the remaining umbrella tasks this plan completes, leave the follow-up issues as the plan records them (rejected-import retry, per-harness policies, write-back integrity confirmation), and delete `.operator-shared/plans/2026-11-28-strict-config-transfer.md`, this plan, and their catalog entries once all tasks are checked. Remove the Task 0 record's catalog entry only if the spec has absorbed everything durable; otherwise keep it as the evidence record.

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
| Policy table, pinned catalogue, provenance | 1, 4 |
| One strict interpretation and value-free refusals | 3, 4 |
| Credential transformation, references, dependencies | 5 |
| User-authorized path tier (scopes, declare offer, provenance) | 6, 7 |
| Seed: unit of opencode2's merged files, refusal preservation | 7 |
| Write-back: O1 baseline, O2 per-slug delta, G4, D8, D9 | 8 |
| No weaker fallback; per-run unsupported-harness report | 9 |
| #849 AC1–AC5, docs, changelog, compatibility, journeys | 10 |

## Follow-up issues (unchanged by this plan)

The umbrella records these as deferred by decision: the rejected host-import retry, per-harness policies (codex,
hermes, kimi-code, oh-my-pi, pi), and the general write-back integrity confirmation.
