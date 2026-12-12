# Strict config transfer — Task 0 feasibility record

Working record for Task 0 of the [strict-transfer plan](2026-11-28-strict-config-transfer.md) (#849): the design
decisions for the strict transfer of opencode2 configs, the evidence behind them, a real config's measurement,
and the groundwork the implementation needs. §0 lists every decision and its status; the exit gate passed
2026-12-09. The settled policy is being folded into the [target contract](../specs/onboarding/learn-mode/config-transfer.md)
by Slice C Task 10; until that lands this record remains the only home of the opencode2 policy, after which it
keeps only the evidence.

## 0. Decision register

Every design decision in this record, with its status, so a review can confirm, change, or reject each one
independently. **Decided** means the maintainer chose it; **confirmed** means the maintainer accepted the
author's proposal; each row carries the date. Details and evidence sit in the referenced section.

| ID | Question | Status | Choice | Details |
|---|---|---|---|---|
| P | Strict parser chain | decided | hujson → jsontext (JSONC), yaml/v4 `Node`, TOML refused | §1 |
| P1 | How the JSONC chain is built | confirmed (2026-12-09) | hujson only strips comments; the tree comes from `jsontext` tokens with decoded names; pre-parse depth scan; leading BOM stripped | §1, §5 |
| D1 | `baseURL` path domain | decided | paths of the snapshot's provider `api` URLs | §2 |
| D2 | Provider and model ids | decided | in-document or the pinned models.dev snapshot | §2 |
| D3 | Permission patterns | decided | bounded alphabet on the seed; unchanged group on the write-back | §2 |
| D4 | Code selectors (`npm`, `plugins`, `shell`) | decided | constrained on the seed; unchanged on the write-back | §2 |
| D4a | `npm` tied to its provider | confirmed (2026-12-09) | the provider's own snapshot `npm` value, or `@ai-sdk/openai-compatible` for a custom id | §2 D4 |
| D5 | Finite settings and display names | decided | rows for closed domains; names accepted within a bound | §2 |
| D6 | Endpoints on the write-back | decided | `baseURL` and `mcp.*` unchanged | §2 |
| D6a | Credential binding of `apiKey` | confirmed (2026-12-09) | scope must cover the provider's endpoint host; managed reference unchanged | §2 D6a |
| D7 | Remote MCP on the seed | decided, list unwritten | an MCP path list with sources; unreviewed until written | §2 |
| D8 | New providers and keys on the write-back | decided | individual consent, outside "Save all" | §2 |
| D9 | User-authorized paths on the write-back | decided | held at their managed value | §2 |
| G1–G4 | References, credential paths, dynamic-key grammars, write-back integrity | confirmed (2026-12-09) | as stated | §2 |
| O1 | What is the write-back baseline, and what happens on the first write-back? | decided (2026-12-09) | the config the launcher provisioned at start; a first-write-back addition needs D8 consent | — |
| O2 | Where does the write-back write? | decided (2026-12-09) | compare the merged effect, write only the per-slug delta | — |
| O3 | Is the seed one unit across opencode2's merged files? | decided (2026-12-09) | yes: the three merged files are one transfer unit | — |
| O4 | What may the user tier authorize? | decided (2026-12-09) | paths only; the declare offer runs on the seed only | — |
| O5 | How strict are `options` members and `plugins`? | decided (2026-12-09) | exclude credential members only; the rest are unreviewed (tier) | — |
| O6 | May a credential go to an `http://` endpoint? | decided (2026-12-09) | no: https unless loopback or the host gateway | — |
| O7 | How do D8 and G4 fit the contract's deferral? | decided (2026-12-09) | D8/G4 apply now; keyless provider retargeting goes through D8 | — |
| O8 | Permission order in the launcher's snippet merge | decided (2026-12-09) | #1032 keeps member order; accept v1 `permission` objects | — |

### Decisions

- **O1 — write-back baseline (decided 2026-12-09: option a).** G4 compares against the merged config effect the
  launcher provisioned into the VM at run start. A G4-held addition on a first write-back (a run without a
  seeded config — learn mode's core case) needs D8's individual consent; it is not refused for lack of a
  prior snippet. The `config-learn-replay` journey's empty-baseline expectation is rewritten to assert that
  D8 path. This keeps G4's guarantee that the agent cannot change what it started with.
- **O2 — write target (decided 2026-12-09).** The comparison runs on the merged effect (generic-user,
  per-slug, and project layers); the write-back writes only the per-slug delta. A key owned by the project
  or generic layer is never written per-slug, so project-layer permissions and MCP entries cannot be moved
  into user scope past the project trust gate, and stale generic-user values are not pinned.
- **O3 — seed unit (decided 2026-12-09).** The files opencode2 merges — `config.json`, `opencode.json`,
  and `opencode.jsonc` — are one transfer unit. Three sets are named once: the **probe set** is
  `ConfigFileNames()` (six names, so `opencode.json5`/`opencode.yaml`/`opencode.yml` are probed and each gets
  a per-file `unsupported-file` report), the **unit** is that set intersected with `config.json`/
  `opencode.json`/`opencode.jsonc`, and the **seed set** is the unit minus `config.json`. The seed set is
  `opencode.json` and `opencode.jsonc`; `config.json` is a unit member that is parsed and inspected but never
  seeded, and neither the user tier nor the declare offer runs for it. A member holding fixed-group content
  refuses the unit (`unit-member-fixed`), so a transferred file cannot silently drop a deny rule held by a
  sibling; a benign `config.json` is reported as not seeded and skipped. A json5/yaml/yml sibling is reported
  `unsupported-file` and does not refuse the unit.
- **O4 — user tier scope (decided 2026-12-09).** The tier authorizes paths only. The value clauses in D1
  and D2 are dropped, and `value-outside-domain` is not declarable. The declare offer runs on the seed
  only; on the write-back D9 holds the path at its managed value, so offering it there would be misleading.
  The contract gains D9's clause and states the seed-only offer.
- **O5 — `options` and `plugins` (decided 2026-12-09).** Under `*.options` only `headers`, `apiKey`, and
  credential-named members are excluded; every other options member is unreviewed (tier plus shape rules),
  so `timeout` and reasoning settings can transfer once the user authorizes their path. `plugins` is
  unreviewed (tier), and exact semver pins are allowed. Credential-named members stay excluded because the
  options object passes to the SDK.
- **O6 — plaintext endpoints (decided 2026-12-09).** A provider with any `apiKey` form requires `https://`.
  `http://` passes only for a loopback host or the sandbox's host gateway, for local model servers;
  otherwise it refuses with `value-outside-domain`. The write-back is unaffected because D6 holds `baseURL`
  unchanged.
- **O7 — contract alignment (decided 2026-12-09).** The contract's deferral paragraph is amended: the
  general write-back integrity confirmation stays deferred, but D8's individual consent and G4's unchanged
  groups apply now. Task 6 gains the G4 and D8 items in Slice C. A `model`, `small_model`, or
  `websearch.provider` change that targets a provider outside the managed baseline goes through D8 even
  when it is keyless, because it still redirects repository content to a provider the user never configured.
- **O8 — permission order in the launcher's snippet merge (decided 2026-12-09).** The concern was #1000: the
  snippet merge sorted object keys, which reorders v1 `permission` objects in the VM and would make G4 see a
  reordering on every write-back. #1000 is fixed: #1032 keeps JSON object member order through the merge, with
  its own tests. So the transfer accepts a v1 `permission` object on the same terms as the v2 `permissions`
  array; the interim rule that refused any multi-member v1 object is dropped. Slice C keeps a regression test
  that a transferred multi-member `permission` object keeps its order through the snippet merge, so a later
  merge change cannot silently reintroduce the widening.

## 1. Parser decision (decided 2026-12-03)

**JSON family: `github.com/tailscale/hujson` → `Standardize` → `encoding/json/jsontext`.** hujson accepts
the JSONC subset, except a `//` comment that ends the file without a newline (it reports an unexpected EOF;
the transfer appends a newline first, which moves no offset); `Standardize` blank-fills comments and trailing commas with spaces, so line numbers
and byte offsets stay those of the input it receives; diagnostics add back the length of a stripped BOM (§5). `jsontext` (stdlib, importable without an experiment flag on the
pinned Go 1.27) then reads the standardized bytes as tokens, refuses duplicate member names, including escaped
spellings, and yields offsets and JSON Pointers. The ordered tree is built from those tokens, with member names
and strings decoded once (P1): hujson is the comment stripper only, so there is one interpretation of the
document and no second AST whose raw, undecoded names could drift from it. Transfer output is serialized from
the checked tree, without comments. `titanous/json5` stays for
ordinary launcher loading only. Options considered and rejected: a hand-written comment/trailing-comma lexer
(a second grammar the plan forbids) and strict JSON only (refuses every commented `opencode.jsonc`).

**YAML: `go.yaml.in/yaml/v4` `Node` API, no new dependency.** It keeps order, line/column, anchors, and aliases,
but does **not** report duplicate keys at node level, and `Unmarshal` silently ignores a second document. The
transfer walker therefore refuses duplicate keys, anchors/aliases, tags, and any document after the first itself.
A mapping key must be a scalar that resolves to `!!str`, so `true`, `1`, or `01` as a key refuses, and
duplicates are compared on the decoded string, not on `Node.Value` spellings.

**TOML: refused for transfer until a TOML harness (codex) gets a policy.** `pelletier/go-toml/v2` refuses
duplicates, but source positions exist only in its `unstable` AST package, and not on every node (a table
header's raw span is empty); choose that API when the codex policy is written, not before, and promise
locations only where the node carries one.

### Evidence (probed 2026-12-03)

opencode2 is opencode **v2.2.5** (the host build probed for this evidence; `internal/agent` resolves the latest release by default, and the tree's current post-GA fixture is 2.2.6, so re-probe the current release before reusing these results). Probes ran the binary in a network-less container with an isolated `HOME`
(`opencode debug config`, `opencode debug agents`); running it on the host collides with a user's managed
`opencode serve --service` port.

| Input in `opencode.jsonc` | opencode2 v2.2.5 | hujson + jsontext |
|---|---|---|
| `//` and `/* */` comments, trailing commas in objects and arrays | accepted | accepted |
| comment markers inside a string | accepted | accepted |
| unquoted key, single-quoted string, hex number | **whole file silently ignored** | refused |
| trailing data, a second top-level value, unterminated `/*` comment | **whole file silently ignored** | refused |
| a final `//` comment without a trailing newline (probed 2026-12-04) | accepted | hujson refuses it; the transfer appends a newline first |
| duplicate key, also as `a`-escaped spelling | accepted, **last wins** | refused |
| a leading UTF-8 BOM (probed 2026-12-04) | accepted | `Standardize` refuses it; the transfer strips one leading BOM first |

- opencode v2 reads `config.json`, `opencode.json`, and `opencode.jsonc` only, through `jsonc-parser` with
  `allowTrailingComma: true`, and drops the document on any parse error. With the BOM stripped, refusing
  JSON5-only syntax loses nothing opencode2 honoured among the probed inputs.
- **Permission order is semantic.** `opencode debug agents` lists object members as rules in source order
  (`{"*":"ask","git status":"allow","git *":"deny"}` → three `shell` rules in that order), and evaluation is
  `findLast` over matching rules: the last match wins. Reversing the members reverses the rules, so
  `git status` moves from `deny` (last match `git *`) to `ask` (last match `*`). A transfer through an
  unordered Go map can change an effective permission; the AST serializer preserves member order. The launcher's
  own snippet merge sorted object keys until #1032; it now keeps member order (O8).
- hujson has no tagged releases; pin its pseudo-version in `go.mod` (current pin: `v0.0.0-20261208193648-91791f591629`, BSD-3-Clause; the original 2026-12-03 probe used `v0.0.0-20261128205455-cb690bbf4833`). The §1 grammar cases were probed on the old pin and must be re-run after the bump before this evidence is reused.
- **Parser error text is not safe diagnostics.** hujson reports the offending literal (`invalid literal: <text>`)
  and jsontext the duplicate member name. Map parser failures to the contract's value-free reason codes and
  never pass the error string through.

## 2. opencode2 policy table

**Context.** Harness `opencode2`, reviewed against v2.2.5; this evidence applies to the supported schema context, not to a version boundary, and must be re-probed for the current release (the tree's fixture is 2.2.6). opencode v2 reads `config.json`, `opencode.json`, and `opencode.jsonc` under `.config/opencode/`. The probe set is `ConfigFileNames()` (six names), the unit is its intersection with `config.json`/`opencode.json`/`opencode.jsonc`, and the seed set is the unit minus `config.json`. So `config.json` is a unit member that is parsed and inspected but never seeded (a fixed group refuses the unit), while `opencode.json5`/`opencode.yaml`/`opencode.yml` are outside the unit and reported `unsupported-file` per file; the pattern also admits other `opencode*.json*` names, which are not config files opencode2 reads and are reported as not transferred, never copied silently. The write-back reads `.config/opencode/*` and applies the same unit rule.

**Forms.** A host config mixes the v1-compatible form and v2 spellings that opencode2 normalizes. Each row names
the spellings it covers. Probed equivalences: `permission` (v1) and `permissions` (v2) both become ordered rules;
`plugin` and `plugins` both become `plugins`; `snapshot` and `snapshots` both become `snapshots`;
`compaction.reserved` becomes `compaction.buffer`. A document carrying both spellings of one pair refuses as
`ambiguous-document`. The native-v2
provider form (`providers.<id>.settings`, `package`) is **not assessed** and refuses.

### How opencode2 v2.2.5 treats input (probed 2026-12-03, fresh home per case)

opencode2 drops what it cannot validate **per field or rule, silently**, and keeps the rest of the document. A
dropped field never shows up as an error a user would notice, so the transfer refuses such input instead of
carrying it along.

| Input | opencode2 |
|---|---|
| **`{env:HOME}` in a display name** | **expanded** (`name` became the home path): references resolve in any string |
| `permissions[].effect` outside `allow`/`ask`/`deny` | that rule dropped |
| `permissions[].action: "made_up"`, `"mcp.use"`, `"plugin.use"` | kept |
| extra member in a rule, unknown top-level key, unknown `provider.<id>` member, unknown model member | dropped |
| unknown `provider.<id>.options` member | **kept**: options pass through to the provider SDK |
| provider id `a/b`, `baseURL: "not a url"`, `websearch.provider: "bogus"` | kept |
| `npm: "file:../../evil"`, `plugins: ["file:///tmp/x.js"]`, `plugins: [{"package": "x"}]` | kept: selectors of code opencode loads |
| `shell: "/opt/whatever --token x"` | kept: `shell` names the program that runs commands |
| `default_agent: "no-such-agent"` | kept |
| `share: "bogus"` | dropped (`share` ∈ `manual`, `auto`, `disabled`) |
| `compaction.reserved: 123456789` or `"10%"` | kept (as `compaction.buffer`) |
| `formatter: {"x": {"command": ["y"]}}` | kept: the object form configures commands |
| `mcp.<name>.oauth.clientSecret`, `mcp.<name>.headers`, `options.apiKey` | redacted as `***` by `debug config` |
| `model` without `/`, `enabled_providers` not an array | dropped |
| an invalid document after a valid one, same home | `debug config` shows the **cached** last valid document |

**Action names (observed, not exhaustive).** The binary's permission checks use `browser`, `edit`, `execute`,
`external_directory`, `glob`, `grep`, `opencode_list_mcp_resources`, `opencode_read_mcp_resource`, `provider.use`,
`question`, `read`, `shell`, `skill`, `skill.use`, `subagent`, `tool.use`, `webfetch`, `websearch`; `mcp.use`,
`plugin.use`, and `integration.connect` appear near them and may belong to the separate `policies` vocabulary.
Unverified: that this is the complete set and that each name is read by a `permissions` check. v1 `permission`
keys translate as `write`/`patch` → `edit`, `bash` → `shell`, `task` → `subagent`; `made_up` passed through
verbatim (the only unknown key probed). v1-only names with no observed v2 action (`todowrite`, `list`,
  `codesearch`, `lsp`, `doom_loop`) therefore refuse; a config using them is a known refusal. Built-in agents: `build` and `plan` (visible primaries), `explore` and
`general` (subagents), `compaction`, `summary`, `title` (hidden).

### Global rules

- **G1 — references.** The transfer recognises exactly the contract's three forms, `${…}`, `{env:…}`, and
  `{file:…}`, anywhere inside a decoded string value or member name, not only as the whole string, because
  opencode2 expands a reference embedded in any string. A recognised reference refuses
  (`unauthorized-reference`) unless its row authorizes that form; only `provider.<id>.options.apiKey` does (see
  its row). An unterminated opening (`{env:`, `{file:`, or `${` without a closing `}`) refuses the same way,
  since the transfer cannot tell how the harness reads it; this extends the contract's lexer and is amended
  there when the clauses fold. A user-authorized path does not admit a reference either. Probed: `{env:HOME}` in a display name was expanded;
  `{file:` and `${` were not probed, and the rule assumes every string and every form. The permission pattern alphabet excludes `{`, `}`, and `$`.
- **G2 — credential-bearing paths admit no finite-domain row.** `options.apiKey`, MCP `headers`, and
  `oauth.clientSecret` (and the other excluded paths) never match a boolean, number, or enum rule: a numeric or enum-looking value there is a
  credential (fixtures: `apiKey: 1234`, `apiKey: "deny"`).
- **G3 — dynamic keys.** Each has a stated grammar and is a stated limitation (D2): a secret shaped like an
  allowed id passes. Provider id `^[a-z][a-z0-9.-]{0,63}$` (the snapshot's characters, anchored on a letter so
  the derived `<ID>_API_KEY` is a valid identifier; known refusal: the snapshot id `302ai`);
  two ids that derive the same `<ID>_API_KEY` refuse (`a-b`, `a.b`), checked across all candidate files and
  config layers, not one file at a time. Model id `^[A-Za-z0-9~][A-Za-z0-9._:@/~-]{0,127}$` (the snapshot's
  characters; some snapshot ids start with `~`). MCP server name `^[a-z0-9][a-z0-9_-]{0,63}$`.
- **G4 — write-back integrity (D3, D4, D6).** On the write-back, the permission rules (both spellings, as one
  ordered group), code selectors (`npm`, `plugins`, `shell`), `baseURL`, `apiKey` references (see D6), every
  `mcp.*` entry, the settings that widen what runs or leaves the VM (`share`, `default_agent`, `formatter`,
  `lsp`), and every user-authorized path (D9) must equal the managed config's current values; an addition,
  change, removal, or reordering refuses the candidate (`writeback-changed`). What the baseline is, and what
  happens on a first write-back without one, is O1. The ordered permission group includes `agent.<name>.permission`/`permissions` wherever the user tier
  admits `agent`. The comparison runs on the normalized merged effect (all candidate files and config layers,
  v1/v2 spellings folded), not on one snippet; the same merged effect is where a v1/v2 pair counts as
  `ambiguous-document`. New provider entries and keys follow D8, not this rule.

### Policy rows

| Path (spellings) | Accepted domain | Seed | Write-back |
|---|---|---|---|
| `$schema` | exactly `https://opencode.ai/config.json` or `https://v2.opencode.ai/config.json` (both cited in the schema evidence guide) | copy | copy |
| `provider.<id>` (v1) | G3 provider id | copy | existing managed providers; a new one through D8 |
| `provider.<id>.npm` | that provider's own snapshot `npm` value (D4a), or `@ai-sdk/openai-compatible` for a provider outside the snapshot | copy | unchanged (G4) |
| `provider.<id>.options.baseURL` | no userinfo, query, or fragment; path empty, `/`, or on the D1 list; `https` when the provider has any `apiKey` form, `http` only for a loopback host or the sandbox's host gateway (O6) | copy | unchanged (G4) |
| `provider.<id>.options.apiKey` | literal → classified static credential; the launcher placeholder `${NAME}` (a declaration binding, `envsecret.PlaceholderFor`) or a user reference `{env:NAME}` → valid only when `NAME` is a declared or applied dependency whose scope covers this provider (D6a); `{file:…}` and any other form refuse | literal → `${<ID>_API_KEY}` plus the secret declaration whose msb placeholder it is, at that AST location only | the managed reference unchanged (D6a); a new key only through D8 |
| `provider.<id>.options.setCacheKey` | boolean | copy | copy |
| any other `options` member | credential-named members excluded; the rest unreviewed (tier plus shape rules), since options pass to the SDK (O5) | unreviewed | unreviewed |
| `provider.<id>.name`, `provider.<id>.models.<m>.name` | display name: printable, at most 64 characters, G1 and the existing shape refusals (D5) | copy | copy |
| `provider.<id>.models.<m>` | G3 model id; members below only | copy | copy |
| `…models.<m>.{attachment, reasoning, tool_call}` | boolean | copy | copy |
| `…models.<m>.cost.{input, output, cache_read, cache_write, input_audio, output_audio, reasoning}` | number, 0 to 1000 (a fixed bound; the snapshot's maximum was 540 on 2026-12-03, and the snapshot keeps no prices) | copy | copy |
| `…models.<m>.limit.{context, output, input}` | integer, 0 to 100 000 000 | copy | copy |
| `…models.<m>.modalities.input[]` / `.output[]` | `text`, `image`, `audio`, `video`, `pdf` | copy | copy |
| `…models.<m>.family` | a family in the snapshot (as of 2026-12-03; regenerate with `make modelsdev-catalogue`) | copy | copy |
| `…models.<m>.interleaved` | `true`, or `{field}` with `field` ∈ `reasoning_content`, `reasoning_details` | copy | copy |
| `model`, `small_model` | `<provider>/<model>`, split at the first `/`; in-document or in the snapshot (D2) | copy | a provider in the managed baseline, else D8 (O7) |
| `enabled_providers`, `disabled_providers` | array of provider ids, in-document or in the snapshot | copy | copy |
| `websearch.provider` | `"random"`, `false`, or a provider id as above (unverified that websearch providers share the model-provider namespace) | copy | a provider in the managed baseline, else D8 (O7) |
| `permission` (v1), `permissions` (v2) | v2 rule: exactly `action`, `resource`, `effect`; v1: `{key: effect}` or `{key: {pattern: effect}}`; `effect` ∈ `allow`, `ask`, `deny`; v2 action from the observed names above except `mcp.use`, `plugin.use`, `integration.connect` (excluded until verified), or `*`; v1 key from the same names plus the aliases `bash`, `write`, `patch`, `task` and `*`; others refuse; `resource`/pattern from a bounded glob/command alphabet plus the shape refusals (D3) | copy, order preserved | unchanged group (G4) |
| `shell` | a shell name `bash`, `zsh`, `sh`, `fish`, `dash`, `ksh`, or `/bin/` or `/usr/bin/` plus one of them (a code selector, D4) | copy | unchanged (G4) |
| `share` | `manual`, `auto`, `disabled` | copy | unchanged (G4) |
| `default_agent` | `build` or `plan` | copy | unchanged (G4) |
| `compaction.{auto, prune}`, `snapshot`/`snapshots` | boolean only | copy | copy |
| `formatter`, `lsp` | boolean only (the object forms configure commands and refuse) | copy | unchanged (G4) |
| `compaction.reserved` (v1), `compaction.buffer` (v2) | integer 0 to 1 000 000, or `"N%"` with N from 1 to 99 | copy | copy |
| `mcp.<name>` remote (D7) | G3 name; members `type: "remote"`, `url`, `enabled` (boolean), `timeout` (integer milliseconds, 1 to 600 000; the schema's default is 5000) only; `url` is `http(s)`, no userinfo, query, or fragment, path on the MCP list; `headers` or `oauth` refuse the candidate (`excluded-path`) | unreviewed until the D7 list is written | unchanged (G4) |
| `plugin` (v1), `plugins` (v2) | unreviewed (tier); an array of npm registry package names (scoped allowed), exact semver pins allowed; no `file:`, `git+`, URL, path, range, or object form (D4, O5) | copy | unchanged (G4) |
| `mcp.<name>.headers`, `mcp.<name>.oauth`, `mcp.<name>.environment`, `provider.<id>.models.<m>.headers`, credential-named `provider.<id>.models.<m>.options` members | none: credential-bearing (model `options` pass to the SDK like provider `options`) | **excluded** | **excluded** |
| `mcp.<name>` local, `agent`, `command`, `instructions`, prompts, hooks, every other path | none | **unreviewed** | **unreviewed** |

**What the table does not hold yet.** The plan's table also asks for rationale and limitations, a positive
fixture, and negative cases per row. Rationale and limitations are the G and D rules each row names, plus the
stated limitations below; the positive fixtures are the probe cases (§1, §2) and the Fixtures below. Per-row
negative cases are not written yet: they are Task 1 and Slice C work, so the plan's table item stays open.

**Excluded vs unreviewed.** An *excluded* path is credential-bearing; the user-authorized tier (Task 4b) can never
admit it. An *unreviewed* path refuses automatically, but the user can authorize it, and the shape rules still
apply to what they authorize (a `--token x` in a local MCP `command` still refuses). Local MCP servers are
unreviewed.

Stated limitations besides G3: a bounded number under a non-credential path can still hold a short PIN, and a
display name or permission pattern can hold a token inside its allowed alphabet, and so can a host label of a
`baseURL` or MCP `url`; the shape refusals catch only recognizable ones.

### Decision details

- **D1 — `baseURL` path (2026-12-03): a fixed list.** The path is empty, `/`, or exactly the path of a provider
  `api` URL in the pinned models.dev snapshot (D2), on any host; templated URLs (`${…}`) contribute nothing. The
  snapshot counts are as of 2026-12-03; regenerate them with `make modelsdev-catalogue` (the 2026-12-12
  regeneration produced 330 providers / 397 families / 10 074 models). The path list is counted after removing a
  trailing slash, which the comparison also removes. Any other path refuses; the user tier authorizes paths,
  not values (O4). Stated limitation: a provider's own path can name a key-like segment
  (one entry is `/proxy/kloker-key/v1`); the list admits it because a catalogued provider publishes it.
- **D2 — provider and model ids (2026-12-03): a pinned snapshot.** A reference to a provider or model declared in
  the same document is checked exactly; a built-in id against the models.dev snapshot pinned in the repo; an id
  neither has refuses; the tier admits paths, not values (O4). Declared ids follow G3, a stated limitation.
- **D3 — permission `resource` (2026-12-03): seed yes, write-back no.** On the seed, a resource from the bounded
  alphabet plus the shape refusals passes; stated limitation: a token inside that alphabet is indistinguishable
  from a pattern. On the write-back the whole rule group must be unchanged (G4): under last-match-wins a removal
  or a reordering widens access as surely as a new rule.
- **D4 — code selectors (2026-12-03): unchanged on write-back.** `npm` must be a snapshot `npm` value (as of
  2026-12-03; regenerate with `make modelsdev-catalogue`) or `@ai-sdk/openai-compatible` for a provider outside
  the snapshot; `plugins` elements are npm registry names; `shell` names a standard shell. On the
  write-back all three must be unchanged (G4).
- **D4a — `npm` tied to its provider (confirmed 2026-12-09).** `npm` must equal that provider's own snapshot `npm` value,
  or `@ai-sdk/openai-compatible` for a provider id outside the snapshot, since any snapshot `npm` package would
  otherwise be accepted for any provider.
- **D5 — finite domains and display names (2026-12-03).** Rows for booleans, closed sets, and bounded numbers on
  non-credential paths; display names are accepted within a length bound, G1, and the shape refusals, with the
  stated limitation that a secret written as a display name passes.
- **D6 — endpoints on write-back (2026-12-03): unchanged.** `baseURL` and every `mcp.*` entry must be unchanged
  on the write-back (G4): a changed endpoint would redirect the provider's secret, a new MCP server adds a tool
  source to every later VM. `model`, `small_model`, `enabled_providers`, `disabled_providers`, and
  `websearch.provider` may change within their domains, since they cannot redirect a secret. They can redirect
  data, so a target provider outside the managed baseline needs D8 even when keyless (O7).
- **D6a — credential binding of `apiKey` (confirmed 2026-12-09).** It follows from D6: a provider's `apiKey` reference must name a secret whose host scope
  covers that provider's endpoint host (seed and write-back): the `baseURL` host, else the host of the
  provider's `api` URL in the snapshot; with neither, the credential refuses (`credential-unclassified`), never
  an any-host scope. On the write-back a managed reference must be unchanged; any different candidate value,
  a literal included, refuses with `writeback-changed` (a managed config never holds a literal: it is
  sanitized). A reference whose secret's host scope does not cover this provider's endpoint host refuses
  (`writeback-changed` on the write-back, `credential-conflict` on the seed); two providers on the same host may
  share one secret.
- **D7 — remote MCP on the seed (2026-12-03): an MCP path list.** The `url` path is empty, `/`, or on a small
  fixed list of MCP endpoint paths (candidates `/mcp`, `/sse`, `/v1/mcp`). The list is **not yet written**: each
  entry needs a cited source, and until it exists every remote MCP entry is unreviewed. Allowed members are
  `type`, `url`, `enabled`, and `timeout`; `headers` or `oauth` refuse the candidate (`excluded-path`), their
  credential classification being follow-up work.
- **D8 — new providers and keys on write-back (2026-12-03): individual consent.** A provider entry or an
  `apiKey` the managed config lacks may arise on the write-back only through a secret proposal the user
  accepts individually: it names the provider id and the target host, and "Save all" does not include it. A
  literal key there becomes the provider's own `${<ID>_API_KEY}`. `model`, `small_model`, and
  `websearch.provider` may point only at a provider already in the managed config or accepted in the same
  consent, whether or not it carries a key (O7). Stated residual: a user who consents to an agent-supplied key still redirects that provider's
  traffic to the key's account, and such a key can shadow a credential held outside the config (opencode's
  `auth.json`); the proposal says so.
- **D9 — user-authorized paths on write-back (2026-12-03): held fixed.** The user tier (Task 4b) authorizes
  paths on the seed and the write-back, but the interactive declare offer runs on the seed only (O4); on the
  write-back G4 holds every user-authorized path at its managed value, and
  `agent.<name>.permission(s)` joins the ordered permission group. The user can transfer host agents, prompts,
  or commands; the agent in the VM cannot change them.
### Fixtures

The journey's `opencodeProviderDocument` passes: its `/v1` path is on the D1 list and its model references are
in-document; this holds for the seed. On the write-back the `config-learn-replay` journey starts from an empty
baseline, so its outcome depends on O1. The two permission examples in `docs/configuration/agent.md` are launcher **snippets** in JSON5
syntax (unquoted keys), merged by the launcher, not transfer candidates; as `opencode.jsonc` content opencode2
would ignore them (§1), so they need a quoted JSONC copy as fixtures. Every probe case above becomes a policy
test fixture. The original 40/3 measurements remain unverified.

## 3. Whole-config measurement

### A real opencode2 config (2026-12-03)

Measured from key paths and value classes only, with the owner's consent: no value was read out, and dynamic
keys are masked as `<key>`. Because values were not read, this checks structure only; the value domains
(`baseURL` path, `npm`, `plugins` names, model ids, numeric bounds) remain unchecked.

| Paths | Under §2 |
|---|---|
| `$schema` | row exists |
| `provider.<key>.{npm, name}`, `.options.{baseURL, setCacheKey}` | rows exist; other `.options` members are unreviewed (O5) |
| `provider.<key>.models.<key>.{name, family, attachment, reasoning, tool_call, cost.*, limit.*, modalities.*, interleaved.field}` | rows exist |
| `disabled_providers[]` | row exists (snapshot ids) |
| `compaction.{auto, prune, reserved}`, `formatter`, `lsp`, `snapshot`, `share`, `shell`, `default_agent` | rows exist |
| `plugins[]` | unreviewed row exists (registry names, exact pins allowed; O5) |
| `mcp.<key>` local (`type`, `command[]`, `cwd`, `enabled`, `timeout`) | **refuse**: a command has no bounded policy |

**Result: refused whole.** Every path but the local MCP server has a row; that one entry refuses the file. This
is the exit-gate case: without the user-authorized path tier (Task 4b), this config cannot be transferred at
all. The local MCP server is an unreviewed path, so the tier can admit it (the shape rules still apply), and
Task 4b is a precondition of a usable boundary, not an extra.

Sibling files in the directory that do not match the snippet pattern are not seeded. The opt-in drop-in
(`provision-host-config: true`) copies the directory raw, including a credential-bearing sibling file; that is
outside #849's transfer boundary; the specific `service.json` leak was tracked in #992 and fixed in #1030.

## 4. Catalogue snapshot, provenance, and maintenance

- **Snapshot.** A launcher-owned file derived from `https://models.dev/api.json` holds only what the policies read:
  provider ids, model ids per provider, model families, each provider's `api` host and path, and its `npm` value; not
  prices, limits, or names. It records the fetch time and the source's SHA-256. A `make` target regenerates it; a refresh is an
  ordinary PR whose diff is reviewed. Nothing fetches the catalogue at run time.
- **Policy provenance.** Each harness policy names the harness version it was reviewed against (opencode2
  v2.2.5 evidence here; re-probe the current release, 2.2.6 in the tree at the time of writing) and the snapshot it reads. The probe cases of §1–§2 become fixtures of the policy tests, so a
  re-probe is a test run against the new binary, not a fresh investigation.
- **Maintenance checklist** (a harness version bump or a snapshot refresh):
  1. Read the upstream changelog for new, changed, or removed config fields and changed validation.
  2. Re-run the probe cases against the new binary in a network-less container with a fresh home per case
     (`opencode debug config`, `debug agents`); compare the grammar, per-field drop, and action-set results.
  3. Update the reviewed version only after 1–2; a new field or action is refused until a row is reviewed.
  4. A schema or catalogue update alone authorizes no new path: it can only widen an existing row's id domain.
  5. hujson is untagged, so `go get -u ./...` can move it to a newer pseudo-version: any hujson bump re-runs
     the §1 grammar cases before it merges. The pin is already ahead of the probed version (see §1), so those
     cases need their re-run before this evidence is reused.
- No update bot is required to close #849.

## 5. The strict transfer-document API

One entry point in `internal/configdecode`, separate from ordinary launcher loading (which keeps
`titanous/json5` and map decoding):

- `ParseTransfer(format, data)` returns an ordered document tree (object members in source order, array items,
  scalars with their JSON type) where every node carries its location (a path of member names and indexes,
  plus a byte offset for diagnostics), or a refusal with a reason code and that location. It enforces the size
  bound passed in by the caller (the read-back's 256 KiB `readback.MaxHashedBytes`; `configdecode` cannot import
  `readback`, which imports it), a depth bound of 64, and a node bound of 100 000. hujson's parser recurses
  without a depth limit: at the 256 KiB worst case (262 144 nested `[`) `hujson.Parse` peaks at about 439 MB
  RSS (measured in review: 50 000 → 112 MB, 100 000 → 221 MB, 200 000 → 438 MB), and stack exhaustion in Go is
  fatal, not a recoverable panic. Only a pre-parse bound protects the parse, so a bracket-depth scan that skips
  strings and comments refuses depth above 64 (`limit-exceeded`) before hujson sees the input. The scan is a
  bound only: it decides nothing about acceptance, which stays with hujson and jsontext, so it is not the
  second grammar §1 rejects. Because an under-count would reopen the recursion hole, a differential fuzz test
  requires that the scan never reports less depth than hujson's parsed tree.
- `Encode(document)` serializes the checked tree in the source format family, members in order, comments
  removed. Classification, policy authorization, and credential replacement all operate on the same tree; the
  original bytes are never emitted.
- JSON family: strip one leading UTF-8 BOM → append a newline → bracket-depth scan → `hujson.Standardize` (one hujson parse) →
  `jsontext` token read building the tree (duplicate refusal, decoded names). Policy rows match decoded member
  names only, so `"\u0061piKey"` is `apiKey` and refuses as `excluded-path`, never as an unknown path the user
  tier could admit. YAML: `Node` walk refusing duplicate
  keys, anchors/aliases, tags, and a second document. TOML: `unsupported-format` until a TOML policy exists.

## 6. Reason codes and refusal text

Reason codes (value-free; a location renders member names only where a policy row names them statically, and
dynamic keys and any key no row names, unknown top-level keys included, as `<key 1>`, `<key 2>`, … in document
order, numbered per document; an unreviewed entry renders at its first unnamed segment):

| Code | Meaning |
|---|---|
| `unsupported-format` | the file's format has no strict parser yet (TOML) |
| `invalid-syntax` | parse failure, including JSON5-only syntax, trailing data, a second document |
| `ambiguous-document` | duplicate keys (also escaped spellings), both spellings of a v1/v2 pair, YAML anchors/aliases/tags, a YAML key that does not resolve to `!!str` |
| `unsupported-file` | a file outside the transfer file set (instruction files such as `AGENTS.md` are a separate boundary) |
| `unsupported-path` | an unreviewed path (user-authorizable) |
| `unit-member-fixed` | a merged-unit member that is not seeded but holds a fixed-group (`Compare`-not-`CompareNone`) path, so the unit refuses |
| `excluded-path` | a credential-bearing path no tier can admit |
| `value-outside-domain` | a covered path whose value is outside the row's domain |
| `credential-unclassified` | a value under a credential-bearing path the classifier cannot turn into a reference |
| `credential-conflict` | conflicting credential identities (#959) |
| `dependency-missing` | a reference whose secret is not declared or applied (#959) |
| `unauthorized-reference` | a `{env:…}`, `{file:…}`, or `${…}` form, or an unterminated opening of one, where no row authorizes it (G1); `{file:…}` at `apiKey` included |
| `writeback-changed` | the write-back adds, changes, removes, or reorders a value G4 holds fixed |
| `baseline-missing` | the write-back has no recorded launch baseline (write-back only; session-level, no location) |
| `baseline-unrecordable` | the launch content could not be recorded as a baseline because a credential could not be replaced (write-back only; session-level, no location) |
| `limit-exceeded` | the size, depth, or node bound |

Refusal text, first run (no promise of a later automatic import):

> Did not copy `~/.config/opencode/opencode.jsonc` into this repo's agent config: it holds settings outside the
> reviewed transfer policy (first: `mcp.<key 1>`). Your host file is unchanged. Copy the settings you need
> into your user config's `opencode2/` directory, or allow the paths with `learn.safe-key-patterns`.

That text is for `unsupported-path` only. It points at the user scope, not the committed `.agents-sandbox/`
project directory. For `excluded-path` and `credential-unclassified` it instead says the file holds a
credential, that credentials reach the VM only as secrets (`env.secret.yaml`), and that no pattern can admit the
path; it never suggests copying the file. For `unauthorized-reference` it says the file uses a reference
(`{env:…}`, `{file:…}`, or `${…}`) at `<location>` that the policy does not authorize, and that the user can
remove it or move the value into a secret (`env.secret.yaml`); it never calls the value a credential and never
offers a pattern, since no user pattern admits a reference (G1). `learn.safe-key-patterns` is the Task 4b key;
the text ships with it.

For `harness-unsupported`: "…automatic config transfer is not available for codex." Every other code uses one
generic form: "Did not copy `<file>`: `<one-line meaning from the table>` (at `<location>`). Your host file is
unchanged." The after-run write-back uses the same shapes, naming the managed file and stating that it stays as
it was, and never suggests `learn.safe-key-patterns` (O4).

**Precedence.** Only `unsupported-format` stops before any walk. `harness-unsupported` is not a reason code: it is a per-run report carried beside the run and never ranked, while the tier-only walk still runs, so a user-declared path can transfer. Otherwise the walk
collects every refusal, not the first, and the rendered reason is the highest in this order: `invalid-syntax`, `limit-exceeded`, `ambiguous-document` > `excluded-path`, `credential-unclassified`,
`unauthorized-reference`, `credential-conflict`, `dependency-missing` > `writeback-changed`, `baseline-missing`, `baseline-unrecordable` >
`value-outside-domain` > `unsupported-path` > `unit-member-fixed` > `unsupported-file`. An offer to authorize a path (Task 6) needs
the complete set: it appears only when every refusal is `unsupported-path`.

## 7. Harnesses losing automatic transfer

Per the [schema evidence guide](../guides/harness-config-schema-evidence.md) (spot-checked against current `main`
for codex and hermes on 2026-12-03), the heuristic transfers config files today for `opencode`, `opencode2`, `pi`
(`settings.json`), `oh-my-pi` (`config.yml`), `codex` (`config.toml`), `hermes` (`config.yaml`), and, on the
write-back only, `kimi-code` (`config.toml`; its `mcp.json` is read back but not written back, since it does not
match the `config*.toml` snippet pattern). After #849 only `opencode2` transfers; the others get
`harness-unsupported`. opencode v1 shares opencode2's file paths but not its policy, so it refuses too. This is a
breaking default-behaviour change for the changelog; each harness's policy is a separate follow-up issue.

Credential and login stores (codex `auth.json`, hermes and mistral-vibe `.env`, the grok and qwen stores) are
value stores, not transfer candidates: the read-back records or classifies them and the seed never copies them
(`readback.SkipsInlineCredentials`). They stay outside this boundary.

## 8. Exit-gate summary

- **Gate passed 2026-12-09.** The maintainer confirmed P1, D4a, D6a, and G1–G4, and decided O1–O7 as recorded
  in §0; O8 was already decided once #1032 landed.
- The parser chain is settled (P, P1) and preserves what opencode2 honours among the probed inputs: its JSONC
  grammar, a leading BOM, and member order. Duplicate keys, which opencode2 resolves last-wins, are refused.
  The launcher's own merge keeps that order since #1032.
- A provider setup survives on the seed: the journey fixture passes, and a real config's provider, models, and
  finite settings have rows (structurally; their values were not read).
- Typical protection rules survive on the seed (D3); the docs' examples need a quoted JSONC copy as fixtures.
- The write-back compares against the provisioned merged effect (O1), writes the per-slug delta only (O2), holds
  the G4 groups fixed, and needs individual consent for new providers or keys (D8), keyless ones included (O7).
- The seed treats opencode2's three merged files as one unit (O3); the user tier authorizes paths only (O4).
- A real config with a local MCP server refuses whole: the boundary is usable only together with the
  user-authorized path tier (Task 4b).
- **Still open, and not gate-blocking:** per-row negative cases (Task 1 and Slice C), the compatibility
  measurement of further configs, and the policy fold into the target contract with the implementation (Task 8).
  This record remains the checked-in opencode2 policy until then.
