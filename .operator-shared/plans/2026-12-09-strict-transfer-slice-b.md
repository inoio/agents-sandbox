# Strict Transfer Slice B Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Give the automatic config transfer one strict, duplicate-aware, order-preserving document so a credential can be classified and replaced at its exact location instead of by text search.

**Architecture:** `internal/configdecode` gains a transfer-only parser and serializer, separate from the ordinary loader. `ParseTransfer` builds an ordered tree with decoded member names and source offsets, refusing duplicates, extra documents, unsupported YAML forms, and bound overruns. `Encode` writes that tree back without comments. `readback.SanitizeConfig` uses the tree to refuse ambiguity and to replace only the classified credential node. Ordinary launcher loading keeps `titanous/json5` and map decoding.

**Tech Stack:** Go 1.27, `github.com/tailscale/hujson` (comment stripping), `github.com/go-json-experiment/json/jsontext` (tokens, encoder), `go.yaml.in/yaml/v4` (`Node`).

**Spec:** `.operator-shared/specs/onboarding/learn-mode/config-transfer.md`; parser and API decisions live in `.operator-shared/plans/2026-12-03-strict-transfer-task0.md` §1, §5, §6.

## Global Constraints

- One strict interpretation: policy rows match decoded member names, so `"\u0061piKey"` is `apiKey`.
- Bounds before parsing: caller's byte bound; depth 64; 100 000 nodes. `hujson` recurses without a limit, so the depth scan runs first.
- Errors are value-free: a reason code, a byte offset, and a decoded path. Never a parser excerpt or a scalar value.
- `configdecode.Decode` and ordinary loading are unchanged; TOML stays on the existing heuristic path until Slice C, which owns its policy.
- Member order is semantic and must survive parse and encode.
- Use `make fmt` and `make lint`; never `go fmt` or `go vet`. Focused tests: `go test -tags microsandbox_ffi_path ./internal/configdecode ./internal/sandbox/readback`.
- New dependencies: `github.com/tailscale/hujson@v0.0.0-20261128205455-cb690bbf4833` (untagged; any bump re-runs the grammar cases) and `github.com/go-json-experiment/json@v1.27.2`.

## Review Focus

- A 256 KiB file of nested `[` must be refused by the depth scan before `hujson` sees it; an under-counting scan is a fatal stack overflow, not an error.
- Duplicate keys written with different escapes (`"\u0061piKey"` beside `apiKey`) must refuse the document, not let the later member win.
- YAML aliases, anchors, custom tags, and non-`!!str` keys must refuse, because the current map decoder silently resolves them.
- A final `//` comment without a trailing newline must parse; hujson refuses it without the appended newline.
- An equal credential value at an unrelated setting must refuse the candidate, not be replaced document-wide.

---

### Task 1: Strict JSONC transfer document

**Files:**
- Create: `internal/configdecode/transfer.go`
- Test: `internal/configdecode/transfer_test.go`
- Modify: `go.mod`, `go.sum`

**Interfaces:**
- Consumes: `Format` and `FormatFor` from `decode.go`.
- Produces: `ParseTransfer(format Format, data []byte, maxBytes int) (*TransferDocument, error)`, `TransferDocument`, `TransferValue`, `TransferMember`, `TransferKind`, `TransferReason`, `TransferError`, `MaxTransferDepth`, `MaxTransferNodes`.

- [ ] **Step 1: Add the dependencies**

```bash
cd /workspace/fix--849-slice-b
go get github.com/tailscale/hujson@v0.0.0-20261128205455-cb690bbf4833 github.com/go-json-experiment/json@v1.27.2
go mod tidy
```

- [ ] **Step 2: Write the failing tests**

Assertions only; use `require`:

- `TestParseTransferRefusesADuplicateMember`: `{"apiKey":"a","apiKey":"b"}` and `{"\u0061piKey":"a","apiKey":"b"}` both return an error whose `TransferError.Reason` is `TransferAmbiguousDocument`.
- `TestParseTransferRefusesTrailingData`: `{"a":1}{}`, `{"a":1} x`, and an unterminated `/*` return `TransferInvalidSyntax`.
- `TestParseTransferRefusesJSON5OnlySyntax`: `{a:1}`, `{'a':1}`, `{a:0x10}` return `TransferInvalidSyntax`.
- `TestParseTransferStripsOneLeadingBOM`: `\xef\xbb\xbf{"a":1}` parses; two BOMs refuse.
- `TestParseTransferAcceptsAFinalLineCommentWithoutNewline`: `{"a":1}//x` parses.
- `TestParseTransferRefusesDepthAboveTheBound`: 65 nested `[` fail with `TransferLimitExceeded`; 64 parse.
- `TestParseTransferRefusesTooManyNodes`: 100 001 array elements fail with `TransferLimitExceeded`.
- `TestParseTransferRefusesOversizedInput`: `maxBytes` 8 with a 9-byte body fails with `TransferLimitExceeded`.
- `TestParseTransferPreservesMemberOrder`: `{"b":1,"a":2}` yields members `b`, `a` with offsets ascending.
- `TestParseTransferDecodesMemberNames`: `{"\u0061piKey":"a"}` yields one member keyed `apiKey`.
- `TestParseTransferReportsAScalarKind`: `{"s":"x","n":1,"b":true,"z":null,"o":{},"a":[]}` yields `TransferString`, `TransferNumber`, `TransferBool`, `TransferNull`, `TransferObject`, `TransferArray`.

- [ ] **Step 3: Run the tests to verify they fail**

Run: `go test ./internal/configdecode -run 'TestParseTransfer' -v`
Expected: build failure, `undefined: ParseTransfer`.

- [ ] **Step 4: Implement the transfer types and the JSON-family parser**

In `transfer.go`:

```go
type TransferReason string

const (
	TransferInvalidSyntax     TransferReason = "invalid-syntax"
	TransferAmbiguousDocument TransferReason = "ambiguous-document"
	TransferLimitExceeded     TransferReason = "limit-exceeded"
	TransferUnsupportedFormat TransferReason = "unsupported-format"
)

type TransferError struct {
	Reason TransferReason
	Offset int
	Path   []string
}

const (
	MaxTransferDepth = 64
	MaxTransferNodes = 100_000
)

type TransferKind int

const (
	TransferObject TransferKind = iota
	TransferArray
	TransferString
	TransferNumber
	TransferBool
	TransferNull
)

type TransferMember struct {
	Key       string
	KeyOffset int
	Value     *TransferValue
}

type TransferValue struct {
	Kind     TransferKind
	Scalar   string // decoded string, or canonical text for a number/bool/null
	Members  []TransferMember
	Elements []*TransferValue
	Offset   int
}

type TransferDocument struct {
	Format Format
	Root   *TransferValue
}
```

The JSON-family path, in order:

1. `len(data) > maxBytes` → `TransferLimitExceeded`.
2. Strip one leading UTF-8 BOM; append `\n`.
3. `transferDepth(data)`: scan bytes, skipping `"…"` strings (with `\` escapes) and `//`/`/* */` comments; track `{`/`[` depth; return the maximum. Above `MaxTransferDepth` → `TransferLimitExceeded`. The scan decides nothing else.
4. `hujson.Standardize(data)`; its error → `TransferInvalidSyntax`. Standardize replaces comments/trailing commas with spaces, so offsets stay put (minus the stripped BOM).
5. Build the tree with a `jsontext.Decoder` over the standardized bytes. `ReadToken` for delimiters; `Token.Kind()` for `'{'`, `'['`, `'"'`, `'0'`, `'t'`, `'f'`, `'n'`. For a string member name use `Token.String()`; keep a `map[string]struct{}` per object and refuse a decoded duplicate. Record `d.InputOffset()` per node. Count nodes; above `MaxTransferNodes` → `TransferLimitExceeded`.
6. After the root value, read one more token; anything but `io.EOF` → `TransferInvalidSyntax`.

`TransferError.Error()` renders only the reason and offset (and the path when non-empty) — no input bytes.

- [ ] **Step 5: Run the tests to verify they pass**

Run: `go test ./internal/configdecode -run 'TestParseTransfer' -v`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add go.mod go.sum internal/configdecode/transfer.go internal/configdecode/transfer_test.go
git commit -m "feat(configdecode): add the strict JSON transfer document (#849)"
```

---

### Task 2: YAML transfer document

**Files:**
- Modify: `internal/configdecode/transfer.go`
- Test: `internal/configdecode/transfer_test.go`

**Interfaces:**
- Consumes: Task 1's types and `ParseTransfer`.
- Produces: `ParseTransfer` support for `FormatYAML`; same refusal codes.

- [ ] **Step 1: Write the failing tests**

- `TestParseTransferRefusesADuplicateYAMLKey`: `a: 1\na: 2\n` → `TransferAmbiguousDocument`.
- `TestParseTransferRefusesANonStringYAMLKey`: `true: 1\n` and `1: 1\n` → `TransferAmbiguousDocument`.
- `TestParseTransferRefusesAYAMLAlias`: `a: &x 1\nb: *x\n` → `TransferAmbiguousDocument`.
- `TestParseTransferRefusesACustomYAMLTag`: `a: !secret x\n` → `TransferAmbiguousDocument`.
- `TestParseTransferRefusesASecondYAMLDocument`: `a: 1\n---\nb: 2\n` → `TransferInvalidSyntax`.
- `TestParseTransferPreservesYAMLMappingOrder`: `b: 1\na: 2\n` yields members `b`, `a`.
- `TestParseTransferMapsYAMLScalars`: `s: x`, `n: 1`, `b: true`, `z: null` map to the same kinds as JSON; a `!!str`-tagged scalar stays `TransferString`.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/configdecode -run 'TestParseTransfer.*YAML' -v`
Expected: the current `ParseTransfer` returns `TransferUnsupportedFormat`.

- [ ] **Step 3: Implement the YAML path**

Use `yaml.NewDecoder(bytes.NewReader(data))` into a `yaml.Node`; decode once, then decode again and require `io.EOF` (a second document refuses). Walk the node:

- `AliasNode` or a non-empty `Anchor` → `TransferAmbiguousDocument`.
- A tag outside `!!str`, `!!int`, `!!float`, `!!bool`, `!!null`, `!!map`, `!!seq` → `TransferAmbiguousDocument`.
- A mapping key that is not a scalar with `Tag == "!!str"` → `TransferAmbiguousDocument`; compare key text on `Value` for duplicates.
- `DocumentNode` unwraps to its single content node.
- Scalar kinds map as in JSON; the scalar text is the decoded `Value`.

`FormatTOML` keeps returning `TransferUnsupportedFormat`.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./internal/configdecode -run 'TestParseTransfer' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/configdecode/transfer.go internal/configdecode/transfer_test.go
git commit -m "feat(configdecode): parse the strict YAML transfer document (#849)"
```

---

### Task 3: Encode the checked tree

**Files:**
- Modify: `internal/configdecode/transfer.go`
- Test: `internal/configdecode/transfer_test.go`

**Interfaces:**
- Produces: `Encode(document *TransferDocument) ([]byte, error)`.

- [ ] **Step 1: Write the failing tests**

- `TestEncodePreservesObjectMemberOrder`: parse `{"b":1,"a":2}`, encode, assert `"b"` precedes `"a"` and the bytes parse to the same order.
- `TestEncodeDropsComments`: input with `//` and `/* */`; output contains neither and parses.
- `TestEncodeRoundTripsTheTree`: parse→encode→parse yields a deeply equal tree (kind, scalar, member keys/order, element order).
- `TestEncodeKeepsScalarSemantics`: `1`, `1.5`, `1e3`, `true`, `false`, `null` keep kind and value; a string `"1"` stays a string.
- `TestEncodeEscapesAString`: a value with `"`, `\`, and a newline round-trips.
- `TestEncodeWritesYAML`: a YAML document encodes as valid YAML with the same order.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/configdecode -run 'TestEncode' -v`
Expected: `undefined: Encode`.

- [ ] **Step 3: Implement `Encode`**

JSON family: write tokens with `jsontext.NewEncoder(&buf, jsontext.WithIndent("  "))` — `'{'`/`'}'` and `'['`/`']'`, `jsontext.String(key)`, `jsontext.String(value)` for strings, and `jsontext.Value` for canonical number/bool/null text. End with a newline. YAML: build a `yaml.Node` tree with `Kind`/`Tag`/`Value`/`Content` and `yaml.Marshal`.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./internal/configdecode -run 'TestEncode|TestParseTransfer' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/configdecode/transfer.go internal/configdecode/transfer_test.go
git commit -m "feat(configdecode): encode the checked transfer tree (#849)"
```

---

### Task 4: Refuse ambiguous documents in the sanitizer

**Files:**
- Modify: `internal/sandbox/readback/sanitize.go`
- Test: `internal/sandbox/readback/sanitize_test.go`

**Interfaces:**
- Consumes: `configdecode.ParseTransfer`.
- Produces: `holdsUndeclaredSecretValue` returns true for any transfer parse error in the JSON or YAML family.

- [ ] **Step 1: Write the failing tests**

- `TestSanitizeConfigRefusesADuplicateApiKey`: `{"apiKey":"sk-live-x","apiKey":"${OPENAI_API_KEY}"}` with `RefuseUndeclaredSecretKeys` returns `ok == false`; the escaped spelling `{"\u0061piKey":…,"apiKey":…}` too.
- `TestSanitizeConfigRefusesADuplicateYAMLKey`: `apiKey: sk-live-x\napiKey: ${OPENAI_API_KEY}\n` refuses.
- `TestSanitizeConfigRefusesTrailingJSONData`: a valid object followed by `{}` refuses.
- `TestSanitizeConfigAcceptsUnambiguousDocuments`: positive control for JSON, YAML, and TOML with a substitutable credential; all still return `ok == true` and the placeholder.
- `TestSanitizeConfigStillTransfersTOML`: a TOML document with no secret returns `ok == true` (TOML keeps the old path until Slice C).

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/readback -run 'TestSanitizeConfig.*(Duplicate|Trailing|Ambiguous|TOML)' -v`
Expected: the duplicate and trailing tests return `ok == true` today.

- [ ] **Step 3: Integrate the strict parse**

In `holdsUndeclaredSecretValue`, for `FormatJSON` and `FormatYAML`, call `configdecode.ParseTransfer(format, []byte(content), len(content))` and return true on any error. Keep the existing `configdecode.Decode` map walk for this task (it is replaced in Task 5); leave `FormatTOML` on the existing path with a comment naming Slice C as the owner of the TOML policy.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/readback -run 'TestSanitizeConfig' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/readback/sanitize.go internal/sandbox/readback/sanitize_test.go
git commit -m "fix(readback): refuse duplicate and ambiguous transfer documents (#849)"
```

---

### Task 5: Replace only the classified credential location

**Files:**
- Modify: `internal/sandbox/readback/read.go` (`Credential`, `walkProviderNode`, `entryCredentials`, `inlineKeyCredentials`)
- Modify: `internal/sandbox/readback/sanitize.go`
- Test: `internal/sandbox/readback/read_test.go`, `internal/sandbox/readback/sanitize_test.go`

**Interfaces:**
- Produces: `Credential.Path []string` — the decoded key path from the document root to the classified value, or empty when the credential was not classified from a config document (a dotenv, a login store, a text probe). `SanitizeConfig` replaces in place only when the format is JSON/YAML, `IndirectionKey == ""`, and every credential has a non-empty `Path`; otherwise it keeps the existing text substitution, so dotenv, command strings, and native-indirection harnesses are unchanged this slice.

- [ ] **Step 1: Write the failing tests**

- `TestReadRecordsTheCredentialPath`: `provider.openai.options.apiKey` yields `Path: []string{"provider","openai","options","apiKey"}`; a provider env key yields `Path: []string{"provider","openai","env","OPENAI_API_KEY"}`; a `.env`/login credential leaves `Path` nil.
- `TestSanitizeConfigReplacesTheClassifiedNodeInPlace`: a JSON config with `provider.x.options.apiKey` and the credential's `Path`; assert the apiKey becomes `${X_API_KEY}`, a sibling string with the same text stays unless the value-remains check refuses, and member order is unchanged.
- `TestSanitizeConfigReplacesOnlyTheClassifiedNode`: the same value in `note` and in the apiKey; assert `ok == false` and that the note is not silently rewritten (the value-remains check owns the refusal).
- `TestSanitizeConfigKeepsMemberOrderAfterReplacement`: replacement does not reorder members.
- `TestSanitizeConfigFallsBackToTextWithoutAPath`: a credential with no `Path` still substitutes by text in a JSON config (the pre-slice behavior).
- `TestSanitizeConfigFallsBackToNativeIndirection`: a non-empty `IndirectionKey` keeps the text path.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/readback -run 'TestSanitizeConfig(Replaces|KeepsMemberOrderAfterReplacement|FallsBack)|TestReadRecordsTheCredentialPath' -v`
Expected: `Credential.Path` does not exist.

- [ ] **Step 3: Implement the path and the replacement**

- Thread a decoded path through `walkProviderNode` to `visit(entry, provider, path)`. For a provider map at `provider.<id>`, the path is `["provider", "<id>"]`; an array element appends its decimal index. `entryCredentials` then appends the credential's own key, `options.<key>`, or `env.<key>`. Leave `Path` nil for every non-config classifier.
- In `SanitizeConfig`, after the existing raw scan and the undeclared-secret refusal, choose the replacement path: document replacement when `FormatYAML`/`FormatJSON`, `IndirectionKey == ""`, and all credentials have a `Path`; otherwise `substituteCredentialValues` as today. Document replacement parses once, sets the scalar at each path, and `Encode`s; a missing path or an encode failure returns `ok == false`.
- Keep the value-remains check on the encoded output.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/readback -count=2`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/readback
git commit -m "fix(readback): replace a credential only at its classified location (#849)"
```

### Task 6: Matrix and fuzz evidence

**Files:**
- Test: `internal/configdecode/transfer_test.go`
- Test: `internal/sandbox/readback/sanitize_matrix_test.go`

- [ ] **Step 1: Add the fuzz targets**

- `FuzzParseTransferNeverPanics`: arbitrary bytes, all three formats; only require no panic and a bounded run.
- `FuzzTransferDepthScanIsConservative`: for any input `hujson.Standardize` accepts, `transferDepth` must be at least the parsed tree's depth. Refuse inputs above the bound before parsing.
- `FuzzEncodeRoundTrips`: parse a fuzzed valid JSON document, encode, parse again, require deep equality.

Run each for at least 30 seconds: `go test ./internal/configdecode -run '^$' -fuzz FuzzParseTransferNeverPanics -fuzztime 30s`.

- [ ] **Step 2: Add the representation matrix**

`TestSanitizeConfigMatrix` in `sanitize_matrix_test.go`: rows for format (JSON, JSONC, YAML, TOML), context (top-level scalar, nested table, env/headers table, `{name,value}` pair, args list, command string), and key class (secret-named, count-named, non-secret), each with an opaque shape-free credential and a positive control. Mark unsupported cells explicitly (`t.Skip` with the reason is acceptable only for TOML until Slice C). Every non-skipped secret cell must refuse.

- [ ] **Step 3: Run the suite**

Run: `go test -tags microsandbox_ffi_path ./internal/configdecode ./internal/sandbox/readback -count=2`
Expected: PASS.

- [ ] **Step 4: Commit**

```bash
git add internal/configdecode/transfer_test.go internal/sandbox/readback/sanitize_matrix_test.go
git commit -m "test(readback): add the transfer matrix and parser fuzz targets (#849)"
```

---

## Out of scope

- The opencode2 policy table, the user-authorized path tier, and wiring both entry points (Slice C).
- A TOML transfer policy.
- The instruction/Markdown seed boundary.

## Handoff

#897 stays a draft until the Slice B implementation PR that lands Tasks 1–6 merges. That PR links it as
superseded and carries its bypass cases (reference prefix, URL path, shell punctuation, nested assignment,
secret-key spellings, case-variant name/value, duplicate keys). #849 closes only when Slice C enables the
boundary; Slice B does not close it.
