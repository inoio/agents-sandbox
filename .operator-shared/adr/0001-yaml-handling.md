---
description: 'Decision record for the config write path (`oneyaml.dev/go` over `goccy/go-yaml`), the YAML serialize library (`go.yaml.in/yaml/v4` for every path we own), and the 16 MiB cap on untrusted config/secret/snippet reads.'
read_if: 'Changing `viperconfig.WriteSetting`, the YAML edit path, or untrusted config/secret read bounds; touching `go.mod`''s YAML dependency or the `yaml/v3`↔`v4` choice; or evaluating oneyaml vs goccy.'
---

# YAML handling

Date: 2026-11-06.

Status: Accepted.

## Context

`viperconfig.WriteSetting` persists an accepted VM resource raise into the owning config layer by editing
the file in place. `TestWriteSettingPreservesFileBytes` pins byte-for-byte preservation of everything but
the edited value, and comments (including on the edited key) must survive; the edited layer can be
untrusted project config (`specs/configuration/project-config-trust.md`). The previous implementation hand-rolled the
edit: parse into a `yaml.Node` tree, splice the value text with a read-back check, fall back to a
node-tree re-encode with `copyComments`, plus a case-folded key match and an anchored-value refusal —
~430 lines in `setting_writer.go`.

The YAML parse/serialize library is `go.yaml.in/yaml/v3` (see *The YAML dependency* below). The questions
were whether a library could replace the hand-rolled editor, and whether the config parses are bounded on
untrusted input.

## Options

1. **Keep the hand-rolled editor.** No new dependency and the byte contract stays, at the cost of keeping
   ~430 lines of single-purpose splice code.
2. **Replace it with `github.com/goccy/go-yaml`.** Mature (2.2k★); its AST keeps comments and anchors and
   has a YAMLPath replace API.
3. **Replace it with `oneyaml.dev/go` (recursive-ai-oss/oneyaml-go).** A lossless `Document` whose
   `Set`/`Remove`/`Rename` change only the addressed value and keep every other byte and comment.

## Decision

**Option 3: adopt `oneyaml.dev/go` for the config write path.**

- `WriteSetting` parses with `oneyaml.Parse(data, oneyaml.Untrusted())` and writes `Document.Bytes()`
  atomically. The dotted key is matched case-insensitively (viper resolves keys case-insensitively) by
  walking `Root().Entries()` with `strings.EqualFold` and setting through the matched value node's
  `Node.Pointer()`; the library's pointer tokens match key text exactly, so the fold is the caller's job.
- An anchored value that an alias elsewhere references is still refused (`Node.Anchor()` /
  `Node.AliasName()`), preserving the previous `ensureReplaceableValue` contract.
- The **only** behaviour change is that a replaced value keeps its quote/block style (`"4G"` → `"6144M"`)
  instead of being re-rendered plain; the pinned expectations in `setting_writer_test.go` were updated.
- **Option 2 rejected.** goccy's emitter rebuilds text from tokens: it normalises inter-token whitespace
  (tab→space, `CRLF`→`LF`, trailing whitespace stripped) with no option to control it, and turns
  `key: # comment\n  value` into `key # comment: value`, which no longer parses as a mapping. It cannot
  meet the byte contract.
- The port was validated before adoption: `internal/viperconfig`, `internal/sandbox/resourceproposal` and
  `internal/configpaths` pass, `make lint` is clean, and the only failing tests in the full suite are two
  pre-existing `internal/sandbox/session` failures that also fail on the untouched baseline.
- `setting_writer.go` is ~295 lines (was ~432). A library cannot remove the surrounding atomic-write,
  symlink, file-mode and non-YAML-refusal logic.

### The YAML dependency

- Every YAML parse and serialize we own goes through `go.yaml.in/yaml/v4` (the maintained continuation of
  go-yaml); neither `gopkg.in/yaml.v3` nor `go.yaml.in/yaml/v3` is imported directly. `gopkg.in/yaml.v3`
  still resolves as an indirect *test* dependency of `go-git` via `gomega`, and viper v1.21.0 pulls
  `go.yaml.in/yaml/v3`, whose codec we no longer call (see the read-path note below), so both stay in
  `go.sum`; that is not a licence to import either.
- Two emitter defects drove the choice, both in the persist-a-value-then-cannot-read-it class the
  `FuzzParseState` stability invariant guards. `gopkg.in/yaml.v3` v3.0.1 corrupted a string with a single
  leading newline (`home_volume: |4-`, dropping the leading blank line); `go.yaml.in/yaml/v3` corrupted a
  string whose first content character is a tab (`agent_version: |` then an indent plus tab, with no block
  indentation indicator), emitting a block scalar it cannot itself re-parse. v4 emits the tab-bearing
  string quoted and round-trips.
- viper no longer parses the launcher config: `viperconfig.mergeDir` decodes the file through `configdecode`
  (`go.yaml.in/yaml/v4` + `json5`) and passes the resulting map to `viper.MergeConfigMap`, so viper's own codec — and
  the pinned `go.yaml.in/yaml/v3` it pulls — is no longer on our read path. `MergeConfigMap` still runs
  `insensitiviseMap`, so key folding is unchanged. Every read and write path we own is on v4.
- Both crashers are committed regression seeds under
  `internal/sandbox/state/testdata/fuzz/FuzzParseState/`, run under `make test`: `79cbe6941173cc3b`
  (`home_volume: >\n\n 0`) and `f51287d7a34b879e` / `95bcaa4bcca42f8c` (`agent_version: "\t\n"`).
- v4's map-key natural comparator overflows `int64` on long digit runs, so the same map can marshal
  in different key orders across runs (upstream yaml/go-yaml#562). State writers keep the library's
  ordering rather than carrying a custom marshaler; `FuzzParseState` canonicalizes mapping entry
  order before comparing the two marshaled forms, so the nightly job still checks value and style
  stability without flapping on this known upstream defect. Once the upstream fix ships, drop the
  canonicalization to restore the raw-byte invariant.

### Parse bounds — a shared input-size cap

A second decision was taken alongside the library choice: bound the untrusted reads by input size.

- **`internal/configread.ReadFile` caps every untrusted config, secret and snippet read at 16 MiB**
  (`MaxBytes`, `ErrTooLarge`). It is applied at `viperconfig.mergeDir` and its owner-scan read,
  `WriteSetting`'s own read, `homeconfig.ReadHomeFromConfigDir`, `envsecret.ParseSecretSpecYAML` /
  `ParseSecretSpecLegacy` / `BuildEnvMap`, and `configmerge`'s snippet scan. The `envsecret` readers warn when a
  *present* file exceeds the cap, so a dropped scope is visible; a missing optional file stays quiet.
- Rationale: the parsers bound *structure* (YAML depth 10000 and alias expansion; TOML depth 10000) but
  none bounds total input size, so the file read is where that is capped. The JSON family is parsed by
  `json5`, whose nesting depth is unbounded — the residual recorded next.
- **JSON5 is kept and now covers the whole JSON family**: `titanous/json5` parses `.json` as well as
  `.jsonc`/`.json5` since #531, and is bounded only by this size cap. It remains unbounded in
  nesting depth (no maintained guarded full-JSON5 decoder exists), so a large enough nesting bomb could
  still overflow the stack; the cap limits its size but does not eliminate it. This residual is accepted,
  and its scope now includes `.json`.
- Rejected: narrowing the accepted grammar to JSONC (a documented-behaviour change), and migrating the
  reads to `oneyaml` (would change owner-resolution key semantics).

## Consequences

- `oneyaml.Untrusted()` must be passed wherever this parse handles untrusted input; without it the input,
  scalar, and document counts are unbounded.
- Adopting the library accepts its maturity as a known risk (at adoption: single author, weeks old, no
  visible adoption, unsigned release). Its licence is dual Apache-2.0 OR MIT.
- An untrusted read path now shares one decoder, `internal/configdecode` (`go.yaml.in/yaml/v4` +
  `titanous/json5` + `go-toml/v2`), so `oneyaml` owns the write path and `configdecode` the read path.
  `go.yaml.in/yaml/v3` survives only as viper's own dependency, whose codec we no longer call.
- A future change to the write path must preserve the byte-and-comment contract or amend this ADR.
- Every untrusted config, secret and snippet read must go through `configread.ReadFile`; a new read site
  that calls `os.ReadFile` directly re-opens the unbounded-size vector.

### Non-goals

- **The owner scan (`LayerSettingOwner` → `mergeSettingLayer`) and the editor stay separate parsers; migrating the
  scan to oneyaml is not planned.** The scan is a read path with no byte contract, it parses three formats (oneyaml is
  a YAML document API, so it would not even unify them), and it resolves keys case-insensitively through a
  `map[string]any` walk that oneyaml's case-sensitive pointers would have to rebuild. Migrating it would add code and
  change owner-resolution semantics for no benefit. Since #531 the scan decodes through `configdecode` (yaml/v4 +
  json5) like the other read paths, so it and the `oneyaml` editor still do not share a parser: a YAML file the scan
  accepts but oneyaml rejects surfaces as a `WriteSetting` error from `PersistMemory` (an error path, never a shadowed
  write), and the scan's skip-unparseable-layer guard covers the reverse.

### Follow-ups

- `titanous/json5`'s unbounded nesting depth is mitigated only in size by the input cap; a nesting guard
  for JSON5 config remains open.
