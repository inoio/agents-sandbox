# Strict Transfer Slice C Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Enable #849's strict transfer boundary for opencode2 at both entry points — the first-run host seed and the after-run write-back — with the reviewed policy table, the user-authorized path tier, G4/D8 write-back consent, and the per-run refusal report for every other harness.

**Architecture:** The Slice B transfer document (`configdecode.ParseTransfer`/`Encode`) is the only interpretation. A per-harness `TransferPolicy` authorizes every entry by decoded path; one walker in `readback` collects refusals, classifies and replaces credentials at their paths, checks dependencies, and applies the user path tier. A pinned `models.dev` catalogue supplies the provider/model/family/path domains, and `learn.safe-key-patterns` (user scopes only) supplies the tier. Both callers pass the provisioned merged effect for the write-back's G4/D8 decisions.

**Tech Stack:** Go 1.27, `github.com/tailscale/hujson` + `encoding/json/jsontext` + `go.yaml.in/yaml/v4` through `internal/configdecode`, an embedded generated `models.dev` catalogue, a dynamic-programming path matcher, the existing `envsecret`/`secretbinding`/`hostlock` writers.

**Spec:** `.operator-shared/specs/onboarding/learn-mode/config-transfer.md` (target contract); the opencode2 policy, decisions, and fixtures live in `.operator-shared/plans/2026-12-03-strict-transfer-task0.md` §0–§2, §5–§7. The umbrella plan `.operator-shared/plans/2026-11-28-strict-config-transfer.md` maps this plan to its Tasks 4, 4b, and 6–8.

## Global Constraints

- One strict interpretation: policy rows match decoded member names, so `"\u0061piKey"` is `apiKey`; policy rows never see raw spellings.
- Every refusal is value-free: a reason code from Task 0 §6, a byte offset, and a rendered location. Never a parser excerpt, a scalar value, or an untrusted key's text.
- Refusal precedence is fixed (Task 0 §6): `invalid-syntax`, `limit-exceeded`, `ambiguous-document` > `excluded-path`, `credential-unclassified`, `unauthorized-reference`, `credential-conflict`, `dependency-missing` > `writeback-changed` > `value-outside-domain` > `unsupported-path` > `unsupported-file`. `harness-unsupported` and `unsupported-format` stop before any walk.
- Both entry points call the same walker. Every harness without a policy gets `harness-unsupported`; no heuristic fallback survives.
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

- A `config.json` in the seed's unit is refused as `unsupported-file` and refuses the whole unit: neither it nor `opencode.jsonc` installs, so a deny rule it holds cannot be silently dropped. (Task 6)
- A harness with no reviewed policy still honours a user-declared path (tier-only), while the run reports that automatic transfer is unavailable; without a declared path it writes nothing. (Task 8)
- Both spellings of a v1/v2 pair in one unit (`permission` + `permissions`, `plugin` + `plugins`, `snapshot` + `snapshots`, `compaction.reserved` + `compaction.buffer`) refuse as `ambiguous-document`; one spelling is normalized once for the G4 comparison. (Tasks 3, 7)
- A credential-shaped value under a non-credential path (a display name, a permission resource, a `baseURL` host label) must not pass because the path was authorized; the shape rules run before path authorization. (Tasks 3, 4)
- `Save all` must not approve a D8 provider/key consent, and a declined or failed secret must leave its dependent config uninstalled. (Tasks 5, 7)
- A first write-back with no managed baseline (learn mode's core case) admits an addition only through D8 individual consent, not as `writeback-changed` and not silently. (Task 7)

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
- `TestExtractRejectsANonHTTPSAPIURL`: a provider whose `api` is `http://` or unparseable fails with an error naming the provider id.
- `TestExtractIsDeterministic`: two runs over the same fixture produce identical bytes (providers and models sorted).
- `TestExtractRecordsProvenance`: the output's `source`, `fetchedAt`, and `sourceSha256` equal the arguments.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/modelsdev/gen -run TestExtract -v`
Expected: build failure, `undefined: Extract`.

- [ ] **Step 3: Implement `Extract` and the generator `main`**

`Extract` decodes the upstream document into `map[string]struct{NPM string; API string; Models map[string]struct{Family string}}`, validates each `api` as an absolute `https` URL (empty allowed), keeps `Host` and the cleaned `Path`, sorts ids, and marshals the `Catalogue` with two-space indentation. `main` reads `-source` (default `https://models.dev/api.json`), `-out` (default `internal/modelsdev/data/catalogue.json`), fetches over HTTPS, hashes the body with SHA-256, calls `Extract` with `time.Now().UTC()`, and writes the file with `0o644`.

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

Run: `go test ./internal/modelsdev -run 'TestParse|TestPin|TestProvider|TestHas' -v`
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
- `TestNormalizeKeyPathSplitsCaseAndSeparators`: `"mcpServers"`, `"mcp_servers"`, `"mcp-servers"` all normalize to `["mcp","servers"]`; `"APIKey"` normalizes to `["apikey"]`.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/keypattern -v`
Expected: build failure, `undefined: Compile`.

- [ ] **Step 3: Implement the matcher**

Compile splits on `.`; a segment is literal, `*`, or `**`. Validation: a whole-segment `**` only, no empty segment, at least one non-wildcard segment. `Match` is a two-row dynamic program over pattern and path indexes (`*` consumes one path segment, `**` consumes zero or more). `NormalizeKeyPath` splits on `.`, `_`, `-`, and camel-case boundaries, lowercasing each segment, and never splits a digit run from its neighbours.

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
      Direction      Direction
      Document       *configdecode.TransferDocument
      DeclaredEnvVars map[string]Scope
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
      Reason   TransferReason
      Location []string
  }

  type TransferResult struct {
      Content      []byte
      Credentials  []Credential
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
  ```

- [ ] **Step 1: Write the failing walker tests**

`internal/sandbox/readback/transfer_test.go`, with a test policy fixture (a small allow/refuse predicate over paths):
- `TestTransferRunsTierOnlyForAHarnessWithoutAPolicy`: no policy plus one matching pattern approves that leaf and sets `Automatic == false`; a sibling unreviewed leaf still refuses `unsupported-path`.
- `TestTransferWithoutAPolicyAndNoPatternsRefusesEverything`: no policy and no patterns yields only `unsupported-path` refusals and no content.
- `TestTransferRefusesBeforeWalkingForASyntaxError`: duplicate-key JSON returns `invalid-syntax`/`ambiguous-document` and no unknown-path refusals.
- `TestTransferCollectsEveryRefusal`: two unreviewed paths yield two `unsupported-path` refusals, in document order.
- `TestTransferRendersDynamicKeysPerDocument`: unnamed keys render `<key 1>`, `<key 2>`, … in document order across the whole document, so a key under a later parent continues the numbering.
- `TestTransferRefusesAnUnknownEmptyContainer`: an empty object/array at an unnamed path refuses; at an allowed path it is allowed.
- `TestTransferAuthorizesAContainerWithItsChildren`: `mcp.srv` (an object) is admitted by `mcp.**` even though the policy marks the container unreviewed, and each child is still walked and must match the pattern too; `mcp.*` alone does not clear the container.
- `TestTransferAdmitsOnlyUnsupportedPathsForTheTier`: a credential-bearing refusal and a domain refusal stay refused with the tier present; only `unsupported-path` leaves are admitted and listed in `Approved`.
- `TestTransferRefusesASecretShapedValueUnderAUserPath`: `mcp.srv.command = ["curl", "-H", "Authorization: Bearer …"]` refuses even with `mcp.**` declared.
- `TestTransferRefusesAnUnsixTerminatedOrUnauthorizedReference`: `${X` and `{file:...}` render `unauthorized-reference` where no row authorizes them.
- `TestRefusalPrecedence`: refusals spanning every class render the highest class only, and the message never contains input text.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/readback -run 'TestTransfer|TestRefusal' -v`
Expected: build failure, `undefined: Transfer`.

- [ ] **Step 3: Implement the walker and decisions**

`Transfer` resolves `PolicyFor(req.Agent)`. With a policy, it refuses a policy-unsupported file as `unsupported-file`. Without one it runs tier-only: `Automatic` is false, the known formats are file-supported, every path is `Unreviewed`, and only a matching user pattern can authorize an entry. Either way it calls `configdecode.ParseTransfer` and walks the tree in document order. Every object member and container asks `DecidesContainer` then `Decides`; a `Refuse`/`Unreviewed` appends a refusal; `StaticCredential` records the location for Task 5; `AuthorizedReference` records the reference and its name. The tier is applied during the walk: an `Unreviewed` leaf becomes `Approved` when a pattern matches its path, and an `Unreviewed` container is cleared only when a pattern matches the container's path — its children are still walked and each must be authorized on its own. The shape rules (secret-shaped key or value, credential header or connection string, env/header table entry) run on every user-approved leaf before approval; a recognizable credential stays refused as `excluded-path`. One document-level counter numbers unnamed keys across the whole document. After the walk it collects `Dependencies` and encodes only when `len(Refusals) == 0`.

- [ ] **Step 4: Implement the refusal rendering**

`transfer_refusal.go`: reason rank table, `Highest([]TransferRefusal) (TransferRefusal, bool)`, `Render(file string, direction Direction, refusals []TransferRefusal) string` producing the Task 0 §6 texts. `Render` never receives content; its only inputs are the path, the direction, and the rendered locations.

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
- `TestOpencode2V1V2PairsAreAmbiguous`: a unit carrying both spellings of one pair refuses as `ambiguous-document`.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/readback -run 'TestOpencode2' -v`
Expected: build failure, `undefined: opencode2TransferPolicy`.

- [ ] **Step 3: Implement the policy**

`opencode2_policy.go` implements `TransferPolicy` with a switch on `path[0]` and delegated predicates. It embeds the reviewed version (`"v2.2.5"`) and the catalogue from `modelsdev.Pin()`. The two spellings normalize through one helper (`opencode2Spelling(path) (v2 []string, ok bool)`) so the walker can detect a both-spellings document and the G4 comparison uses v2 names. Domain facts come from Task 0 §2; no predicate invents a host table.

- [ ] **Step 4: Add the whole-config fixtures**

`transfer_opencode2_test.go` carries the journey's `opencodeProviderDocument`, a quoted JSONC copy of the two `docs/configuration/agent.md` permission examples, the probe cases from Task 0 §1, and the refused real-config shape (local MCP only) as table cases through `Transfer`.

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
  func referenceName(value string) (form ReferenceForm, name string, ok bool)
  func hostsForProvider(node *configdecode.TransferValue, provider string, catalogue *modelsdev.Catalogue) []string
  ```

- [ ] **Step 1: Write the failing tests**

`internal/sandbox/readback/transfer_credentials_test.go`:
- `TestTransferReplacesAStaticKeyAtItsLocation`: `provider.x.options.apiKey` becomes `${X_API_KEY}`, the returned credential carries `Path`, `Provider`, `EnvVar`, `Hosts`, and the member order is unchanged.
- `TestTransferRefusesAnEqualValueElsewhere`: the same value in a display name refuses the candidate rather than replacing it.
- `TestTransferRefusesAnUnresolvableProviderHost`: a provider with no `baseURL` and no snapshot `api` host refuses `credential-unclassified`.
- `TestTransferAcceptsADeclaredReferenceOnlyAtAPIKey`: `${X_API_KEY}`/`{env:X_API_KEY}` at `apiKey` pass when the declaration's hosts cover the provider host; at a display name they refuse `unauthorized-reference`.
- `TestTransferRefusesAFileReferenceAtAPIKey`: `{file:/etc/key}` refuses `unauthorized-reference`.
- `TestTransferRefusesAReferenceWithAWiderOrNarrowerScope`: a declaration covering a different host refuses `credential-conflict` on the seed.
- `TestTransferSharesOneSecretAcrossProvidersOnOneHost`: two providers on one host may reuse one name and host scope.
- `TestTransferCollectsEveryReferenceAsADependency`: a pre-existing `${ENVVAR}` in the authorized content is listed, not only substituted names.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/readback -run 'TestTransfer(Replaces|RefusesAnEqual|AcceptsADeclared|RefusesAFile|RefusesAReference|Shares|Collects)' -v`
Expected: build failure, `undefined: replaceTransferNode`.

- [ ] **Step 3: Implement replacement, references, and dependencies**

The walker collects credential decisions and calls `replaceTransferNode` for each; identical records for one path coalesce, a conflicting record refuses. `referenceName` lexes exactly `${…}`, `{env:…}`, `{file:…}`, and an unterminated opening; every other string is a literal. `hostsForProvider` returns the provider's `baseURL` host, else the snapshot `api` host. The dependency list is every reference in the encoded content, introduced or pre-existing.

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
- Modify: `internal/viperconfig/validate.go` (validate pattern entries on load)
- Test: `internal/learnpatterns/patterns_test.go`, `internal/viperconfig/validate_test.go`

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

- [ ] **Step 1: Write the failing tests**

`internal/learnpatterns/patterns_test.go`:
- `TestLoadReadsGenericAndPerSlugUserScopes`: a pattern in either user scope compiles; both are returned.
- `TestLoadRejectsAnInvalidPattern`: `"**"` produces a diagnostic and is not in `Patterns`.
- `TestLoadIgnoresAProjectEntryAndDiagnoses`: the project scope's entry never becomes a pattern; one diagnostic names the project scope.
- `TestAppendWritesThePerSlugUserScope`: `Append` adds `learn.safe-key-patterns.<agent>` to the per-slug config file and does not duplicate an existing entry.
- `TestAppendRejectsAnUncompilablePattern`: `Append` with `"**"` returns an error and writes nothing.

`internal/viperconfig/validate_test.go`: `TestValidateRefusesAnInvalidSafeKeyPattern` — a loaded config whose `learn.safe-key-patterns.opencode2` holds `"**"` fails validation with the key named and no pattern value echoed.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/learnpatterns ./internal/viperconfig -run 'TestLoad|TestAppend|TestValidateRefusesAnInvalidSafeKeyPattern' -v`
Expected: build failure, `undefined: Load`.

- [ ] **Step 3: Implement the tier store**

`Load` iterates `configpaths.ConfigScopes(paths, slug)`, reads each scope's `config.<ext>` through `configdecode.FindFile`/`DecodeFile`, and reads the nested `learn.safe-key-patterns.<agent>` list. A generic-user or per-slug-user entry compiles into `Patterns`; a project-scope entry is dropped with one diagnostic; an invalid entry is dropped with a diagnostic naming the scope and the raw pattern. `Append` compiles every raw pattern first, reads the per-slug scope's current list, appends the new ones without duplicates, and writes through `viperconfig.WriteSettingAt(scope.Dir, []string{"learn", "safe-key-patterns", agentName}, merged)`.

- [ ] **Step 4: Validate on load**

`validate.go` reads `learn.safe-key-patterns` (a map of harness name to list) and fails with `learn.safe-key-patterns.<harness>: <entry> is not a valid path pattern` for any entry `keypattern.Compile` rejects. The message never echoes a config value: only the key and the pattern text.

- [ ] **Step 5: Run the tests to verify they pass**

Run: `go test ./internal/learnpatterns ./internal/viperconfig -count=2`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add internal/learnpatterns internal/viperconfig/validate.go internal/viperconfig/validate_test.go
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
- Consumes: `readback.Transfer` (Tasks 3–5); `learnpatterns.Load`/`Append` (Task 6); `agent.ConfigFileNames`.
- Produces:
  ```go
  type DeclareOffer struct {
      Agent    string
      HostPath string
      Paths    [][]string // the declarable refusals, rendered locations
  }
  type SeedOptions struct {
      Patterns []keypattern.Pattern
      // Declare runs the point-of-refusal offer. nil means non-interactive: it
      // writes no pattern and does not re-walk.
      Declare func(DeclareOffer) (raw []string, accepted bool)
  }
  func SeedFromHost(f Facts, paths configpaths.ConfigPaths, hostHome string, opts SeedOptions) (SeedResult, error)
  ```
  `SeedResult` gains `TransferUnsupported bool`.

- [ ] **Step 1: Write the failing seed tests**

`internal/firstrun/seed_test.go`:
- `TestSeedTransfersTheOpencode2Unit`: an `opencode.jsonc` with a provider literal and a permission rule is installed with `${PROVIDER_API_KEY}` and the rule in source order; the secret is written to `env.secret.yaml`.
- `TestSeedRefusesTheWholeUnit`: an `opencode.json` with a duplicate key and a valid `opencode.jsonc` beside it installs neither, and the error names the refused file.
- `TestSeedRefusesTheWholeUnitForConfigJSON`: a host `config.json` with a deny rule plus a valid `opencode.jsonc` installs neither, and the error names `config.json` as `unsupported-file` (O3).
- `TestSeedOffersToDeclareOnlyUnsupportedPaths`: a local `mcp` server yields a `DeclareOffer` naming `mcp.<key 1>`; an `excluded-path` refusal yields no offer.
- `TestSeedWritesTheDeclaredPatternOnAcceptanceAndReWalks`: an accepting `Declare` gets the pattern appended to the per-slug scope, and the same run then installs the file.

`cmd/agents-sandbox/cli_cli_test.go`: `TestCLISeedRunsTheDeclareOfferOnlyInteractively` — an interactive first run prompts once and a non-interactive run does not.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/firstrun ./cmd/agents-sandbox -run 'TestSeed|TestCLISeed' -v`
Expected: build failure, `unknown field opts`.

- [ ] **Step 3: Replace sanitization with the transfer**

`prepareHostFile` calls `readback.Transfer` with `Direction: TransferSeed`, the resolved patterns, and the declared env vars (from `envsecret` across user scopes). It stores `TransferResult` in `preparedFile`; `placeholderStaticValues` and the `readback.ClassifyConfigContent` pre-check are removed here (the transfer classifies). `seedCandidates` keeps the file-set check through the policy and treats the harness's three merged names as one unit: `config.json` is a member even though the launcher merges no snippet by its name, so it is refused as `unsupported-file` and refuses the unit (O3); when any member refuses, `installHostFile` skips the whole unit with `Render`. The declare offer runs after the prepare pass: if every refusal for a file is `unsupported-path`, call `opts.Declare`; on acceptance `learnpatterns.Append` then re-prepare that file once.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test -tags microsandbox_ffi_path ./internal/firstrun ./cmd/agents-sandbox -run 'TestSeed|TestCLISeed' -count=2`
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
- Modify: `internal/configmerge/merge.go` (layered build with ownership)
- Create: `internal/configmerge/layers.go`, `internal/configmerge/layers_test.go`
- Modify: `internal/sandbox/reprovision/config_files.go` (export the managed-config layers)
- Modify: `internal/sandbox/analyser/managed_config.go`, `internal/sandbox/analyser/finding.go`, `internal/sandbox/analyser/apply.go`
- Modify: `internal/sandbox/learn/analyse.go`
- Test: `internal/configmerge/layers_test.go`, `transfer_writeback_test.go`, `analyser/managed_config_test.go`, `analyser/apply_test.go`, `learn/analyse_test.go`

**Interfaces:**
- Consumes: `Transfer` (Tasks 3–5); `configmerge`; `reprovision.LoadConfigFilesForHost` internals.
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
      Layers      []configmerge.SnippetLayer // generic, per-slug, project (gated)
      CandidateAt int                        // the per-slug layer index
  }
  func ManagedConfigLayerSet(agentName, configSlug string, paths configpaths.ConfigPaths) (ManagedConfigLayers, error)

  // package readback
  // CompareManagedEffect compares the two normalized merged effects, so a
  // change made by the merge itself is seen, not only a change in the snippet.
  func CompareManagedEffect(baseline, proposed *configdecode.TransferDocument, policy TransferPolicy) ([]TransferRefusal, []Consent)

  // package analyser
  type ManagedEffect interface {
      Baseline() (merged []byte, err error)
      Proposed(name string, content []byte) (merged []byte, owned [][]string, err error)
  }
  type ManagedConfigFacts struct {
      // existing fields …
      Patterns []keypattern.Pattern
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
- `TestWriteBackHoldsAUserApprovedPathAtItsManagedValue`: a user-authorized path whose merged value differs from the baseline is `writeback-changed`.
- `TestWriteBackReportsANewProviderAsAConsent`: a new `provider.<id>` yields `ConsentProvider`; a new literal `apiKey` yields `ConsentAPIKey` with the target host; `Save all` does not grant either.
- `TestWriteBackFirstBaselineAdditionNeedsConsent`: an empty baseline plus a provider addition yields consent, not `writeback-changed` (O1).
- `TestWriteBackWritesOnlyThePerSlugDelta`: a key owned by the generic or project layer is absent from the written content; the finding text names the higher layer, not the value (O2).

`analyser/managed_config_test.go`: `TestManagedConfigUsesTheStrictTransfer`, `TestManagedConfigConsentFindingIsNeverAcceptedBySaveAll`, `TestManagedConfigPrunesAHigherLayerKey`.
`analyser/apply_test.go`: `TestApplyNeverAcceptsAConsentFindingUnderSaveAll`.
`learn/analyse_test.go`: `TestAnalysisPassesTheManagedBaselineAndPatterns`.

- [ ] **Step 3: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/configmerge ./internal/sandbox/readback ./internal/sandbox/analyser ./internal/sandbox/learn -run 'TestBuildLayers|TestWriteBack|TestManagedConfig|TestApplyNeverAccepts|TestAnalysisPasses' -v`
Expected: build failure, `undefined: BuildLayers`.

- [ ] **Step 4: Implement the layered merge, the baseline, and the delta**

`BuildLayers` reuses `scanSnippets`' per-file decode and merge order, substituting the candidate in its layer and recording the owning layer per decoded key path. `reprovision.ManagedConfigLayerSet` resolves the agent's snippet pattern, `VMConfigPath`, and the generic/per-slug/project agent-config dirs from `ConfigScopes`; the project layer is absent when `WithProjectLayer` is off. `learn.analyse` builds the effect with a seam (`var managedEffect = reprovision.ManagedConfigLayerSet`) and passes it plus the tier patterns to `ManagedConfigFacts`.

- [ ] **Step 5: Implement G4, D8, and D9 over the merged effect**

`ManagedConfigFindings` runs the candidate through `Transfer` for authorization and replacement, then asks the effect for the proposed merged content (the candidate folded into its layer over generic/per-slug/project). `CompareManagedEffect` parses the baseline and the proposed merged document with `configdecode.ParseTransfer` and compares, for every policy path whose `Compare` is not `CompareNone`, the normalized value or ordered group; a difference is `writeback-changed`, unless the path's `Consent` reports a provider/key the baseline lacks, which appends a `Consent`. A user-approved path is compared the same way (D9). Comparing the merged documents means a snippet change that the merge neutralizes passes, and a reorder the merge introduces is caught. The file is skipped on any comparison refusal. Each consent becomes its own `Finding` with a per-provider managed snippet and `RequiresIndividualConsent: true`; the file's main finding lists the consent IDs it requires and is refused when any is not granted in the same batch (`requireConsent` in the apply batch, alongside `proposedSecrets`).

- [ ] **Step 6: Run the tests to verify they pass**

Run: `go test -tags microsandbox_ffi_path ./internal/configmerge ./internal/sandbox/readback ./internal/sandbox/analyser ./internal/sandbox/learn -count=2`
Expected: PASS.

- [ ] **Step 7: Commit**

```bash
git add internal/configmerge internal/sandbox/readback/transfer_writeback.go internal/sandbox/readback/transfer_writeback_test.go \
  internal/sandbox/reprovision internal/sandbox/analyser internal/sandbox/learn
git commit -m "feat(analyse): apply G4, per-slug delta, and D8 consent on write-back (#849)"
```

---

### Task 9: Retire the heuristic and report unsupported harnesses

**Files:**
- Modify: `internal/sandbox/readback/sanitize.go` (delete the transfer path and its helpers)
- Modify: `internal/sandbox/readback/sanitize_test.go`, `sanitize_matrix_test.go` (keep only what the read-back still owns)
- Modify: `internal/firstrun/seed.go` (harness report)
- Modify: `internal/sandbox/analyser/managed_config.go` (harness report)
- Test: `internal/sandbox/readback/sanitize_test.go`, `internal/firstrun/seed_test.go`, `internal/sandbox/analyser/managed_config_test.go`

**Interfaces:**
- Consumes: `readback.Transfer` and `TransferResult.Automatic` (Task 3); `Render` (Task 3).
- Produces: no new API. Deletes `SanitizeConfig`, `SanitizeParams`, `replaceCredentialValues`, `canReplaceCredentialPaths`, `replaceCredentialPaths`, `substituteCredentialValues`, `holdsUndeclaredSecretValue`, and `retainsCredentialValue`; keeps `looksLikeSecretValue`/`TextLeaksSecret` for the instruction seed and `ClassifyConfigContent`/`InlineCredentialsIn` for the read-back's credential findings.

- [ ] **Step 1: Write the failing retirement tests**

- `TestSeedReportsAnUnsupportedHarnessOnce`: seeding a harness without a policy and with no declared pattern writes no managed config, copies instruction files, and returns one `TransferUnsupported` flag; the caller's error names the harness and says automatic transfer is not available.
- `TestSeedTierOnlyStillTransfersADeclaredPath`: the same harness with a declared path seeds the authorized content, and the run still reports that automatic transfer is unavailable.
- `TestManagedConfigFindingsReportAnUnsupportedHarnessOnce`: one warning for the agent, no findings without a declared pattern; with a declared pattern, one warning and the authorized finding.
- `TestNoHeuristicTransferRemains`: a harness with no policy, no declared pattern, and a credential-bearing host config is never copied, even when every value would have been substitutable before.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/firstrun ./internal/sandbox/analyser ./internal/sandbox/readback -run 'TestSeedReports|TestSeedTierOnly|TestManagedConfigFindingsReport|TestNoHeuristic' -v`
Expected: FAIL — the heuristic still copies the config.

- [ ] **Step 3: Delete the heuristic and wire the report**

Remove the sanitizer's transfer path and its tests. In `SeedFromHost`, call `readback.Transfer` for every candidate whether or not a policy exists: a missing policy makes the walk tier-only (`Automatic == false`). Install what the walk authorized, and set `TransferUnsupported` with one error naming the harness when `Automatic` is false. In `ManagedConfigFindings`, do the same once before the loop: one warning for the agent, and findings only for content the tier authorized. Update the CLI warning to print the harness message once, not a per-file skip.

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

Move the settled clauses from the Task 0 record into `config-transfer.md`: the opencode2 policy rows and their domains, G1–G4, O1–O8, the reason codes and precedence, the refusal texts, and the user-tier clauses. The record keeps only the probe evidence, the snapshot provenance, and a pointer to the spec. The spec's "Status and scope" no longer calls itself a target-only contract; it states the implemented boundary and its stated limitations.

- [ ] **Step 2: Update the learn-mode specs and user docs**

Rewrite `findings-and-apply.md`'s sanitizer section as the strict boundary: transfer unit, refusal preservation, per-slug delta, consent, and the declared-path provenance. Update `home-read-back.md`'s "what is copied" claims and `onboarding.md`'s first-run outcome. Update `README.md`, `docs/learn-your-setup.md`, `docs/configuration/agent.md`, and `docs/configuration/secrets.md` with the supported scope, intentional refusals, how to declare a path, comment removal, that only opencode2 transfers automatically until its policy siblings land, and that a declared path still transfers for a harness without a policy.

- [ ] **Step 3: Add the maintenance runbook**

`.operator-shared/guides/config-transfer-policy-maintenance.md`: evidence provenance, the probe procedure against a new harness binary, the models.dev snapshot refresh (`make modelsdev-catalogue`), what a snapshot update may and may not authorize, and the review checklist for a new policy row.

- [ ] **Step 4: Add the breaking-change fragment**

`changelog.d/<PR>.changed.md`: automatic config transfer now applies only to opencode2; every other harness reports that transfer is not available until its policy lands. Automatic transfer also refuses ambiguous JSON/YAML (duplicate key, trailing data, second YAML document, JSON5-only syntax), re-serializes JSON/YAML without comments, and no longer copies settings outside the reviewed policy. End the fragment with `(#849)`.

- [ ] **Step 5: Update the learn-mode journeys**

`config-learn-replay`: assert the first write-back on an empty baseline offers D8 consent and, when declined, writes nothing; when accepted, writes the per-slug provider snippet and its placeholder. Add a seed journey case that transfers the provider document, and one that refuses a local MCP server and accepts the declare offer. Extend `ScopeWant` to assert provider consent and the `${ENVVAR}` placeholder, and add `StepAssertManagedConfigExcludesKey` for a pruned higher-layer key.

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
