# Strict config transfer — Task 0 feasibility record

Working record for Task 0 of the [strict-transfer plan](2026-11-28-strict-config-transfer.md) (#849). It holds
the parser decision and the harness evidence behind it; the policy table and the whole-config accept/refuse
results follow in later sections. Settled clauses move into the
[target contract](../specs/onboarding/learn-mode/config-transfer.md) when Slice B lands, and this record is then
deleted.

## 1. Parser decision (decided 2026-12-03)

**JSON family: `github.com/tailscale/hujson` → `Standardize` → `encoding/json/jsontext`.** hujson parses the
JSONC subset into an order-preserving AST; `jsontext` (stdlib, importable without an experiment flag on the
pinned Go 1.27) then refuses duplicate member names, including escaped spellings, and yields offsets and JSON
Pointers. Transfer output is serialized from the checked AST, without comments. `titanous/json5` stays for
ordinary launcher loading only. Options considered and rejected: a hand-written comment/trailing-comma lexer
(a second grammar the plan forbids) and strict JSON only (refuses every commented `opencode.jsonc`).

**YAML: `go.yaml.in/yaml/v4` `Node` API, no new dependency.** It keeps order, line/column, anchors, and aliases,
but does **not** report duplicate keys at node level, and `Unmarshal` silently ignores a second document. The
transfer walker therefore refuses duplicate keys, anchors/aliases, and any document after the first itself.

**TOML: refused for transfer until a TOML harness (codex) gets a policy.** `pelletier/go-toml/v2` refuses
duplicates, but source positions exist only in its `unstable` AST package; choose that API when the codex
policy is written, not before.

### Evidence (probed 2026-12-03)

opencode2 is opencode **v2.2.5** (the host build; `internal/agent` resolves the latest release by default, so
re-probe on a version bump). Probes ran the binary in a network-less container with an isolated `HOME`
(`opencode debug config`, `opencode debug agents`); running it on the host collides with a user's managed
`opencode serve --service` port.

| Input in `opencode.jsonc` | opencode2 v2.2.5 | hujson + jsontext |
|---|---|---|
| `//` and `/* */` comments, trailing commas in objects and arrays | accepted | accepted |
| comment markers inside a string | accepted | accepted |
| unquoted key, single-quoted string, hex number | **whole file silently ignored** | refused |
| trailing data, a second top-level value, unterminated comment | **whole file silently ignored** | refused |
| duplicate key, also as `a`-escaped spelling | accepted, **last wins** | refused |

- opencode v2 reads `config.json`, `opencode.json`, and `opencode.jsonc` only, through `jsonc-parser` with
  `allowTrailingComma: true`, and drops the document on any parse error. Refusing JSON5-only syntax therefore
  loses nothing opencode2 would have honoured.
- **Permission order is semantic.** `opencode debug agents` lists object members as rules in source order
  (`{"*":"ask","git status":"allow","git *":"deny"}` → three `shell` rules in that order), and evaluation is
  `findLast` over matching rules: the last match wins. Reversing the members reverses the rules, so
  `git status` moves from `deny` (last match `git *`) to `ask` (last match `*`). A transfer through an
  unordered Go map can change an effective permission; the AST serializer preserves member order.
- hujson has no tagged releases; pin its pseudo-version in `go.mod` (probed: `v0.0.0-20261128205455-cb690bbf4833`,
  BSD-3-Clause).
- **Parser error text is not safe diagnostics.** hujson reports the offending literal (`invalid literal: <text>`)
  and jsontext the duplicate member name. Map parser failures to the contract's value-free reason codes and
  never pass the error string through.

## 2. opencode2 policy table

**Context.** Harness `opencode2`, reviewed against v2.2.5. opencode v2 reads `config.json`, `opencode.json`, and
`opencode.jsonc` under `.config/opencode/`. The seed's snippet pattern `opencode*.json*` excludes `config.json`
(reported as not mergeable, not seeded; a known gap) and admits other `opencode*.json*` names, which are not
config files opencode2 reads: under the strict boundary such a file is reported as not transferred, never copied
silently. The write-back reads `.config/opencode/*` and applies the same rule.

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
verbatim (the only unknown key probed). Built-in agents: `build` and `plan` (visible primaries), `explore` and
`general` (subagents), `compaction`, `summary`, `title` (hidden).

### Global rules

- **G1 — references.** Any decoded string value or member name containing `{env:`, `{file:`, or `${` refuses
  unless its row authorizes that form; only `provider.<id>.options.apiKey` does (see its row). Probed:
  `{env:HOME}` in a display name was expanded; `{file:` and `${` were not probed, and the rule assumes every
  string and every form. The permission pattern alphabet excludes `{`, `}`, and `$`.
- **G2 — credential-bearing paths admit no finite-domain row.** `options.apiKey`, MCP `headers`, and
  `oauth.clientSecret` (and the other excluded paths) never match a boolean, number, or enum rule: a numeric or enum-looking value there is a
  credential (fixtures: `apiKey: 1234`, `apiKey: "deny"`).
- **G3 — dynamic keys.** Each has a stated grammar and is a stated limitation (D2): a secret shaped like an
  allowed id passes. Provider id `^[a-z][a-z0-9.-]{0,63}$` (the snapshot's characters, anchored on a letter so the derived
  `<ID>_API_KEY` is a valid identifier);
  two ids that derive the same `<ID>_API_KEY` refuse (`a-b`, `a.b`), checked across all candidate files and
  config layers, not one file at a time. Model id
  `^[A-Za-z0-9][A-Za-z0-9._:@/~-]{0,127}$` (the snapshot's characters). MCP server name `^[a-z0-9][a-z0-9_-]{0,63}$`.
- **G4 — write-back integrity (D3, D4, D6).** On the write-back, the permission rules (both spellings, as one
  ordered group), code selectors (`npm`, `plugins`, `shell`), `baseURL`, `apiKey` references (see D6), every
  `mcp.*` entry, the settings that widen what runs or leaves the VM (`share`, `default_agent`, `formatter`,
  `lsp`), and every user-authorized path (D9) must equal the managed config's current values; an addition,
  change, removal, or reordering refuses the candidate (`writeback-changed`). Without a managed baseline they
  refuse. The ordered permission group includes `agent.<name>.permission`/`permissions` wherever the user tier
  admits `agent`. The comparison runs on the normalized merged effect (all candidate files and config layers,
  v1/v2 spellings folded), not on one snippet; the same merged effect is where a v1/v2 pair counts as
  `ambiguous-document`. New provider entries and keys follow D8, not this rule.

### Policy rows

| Path (spellings) | Accepted domain | Seed | Write-back |
|---|---|---|---|
| `$schema` | exactly `https://opencode.ai/config.json` or `https://v2.opencode.ai/config.json` (both cited in the schema evidence guide) | copy | copy |
| `provider.<id>` (v1) | G3 provider id | copy | copy |
| `provider.<id>.npm` | a provider `npm` value in the snapshot (D4) | copy | unchanged (G4) |
| `provider.<id>.options.baseURL` | `http(s)`, no userinfo, query, or fragment; path empty, `/`, or on the D1 list | copy | unchanged (G4) |
| `provider.<id>.options.apiKey` | literal → classified static credential; the launcher placeholder `${NAME}` (a declaration binding, `envsecret.PlaceholderFor`) or a user reference `{env:NAME}` → valid only when `NAME` is a declared or applied dependency whose scope covers this provider (D6); `{file:…}` and any other form refuse | literal → `${<ID>_API_KEY}` plus the secret declaration whose msb placeholder it is, at that AST location only | the managed reference unchanged (D6); a new key only through D8 |
| `provider.<id>.options.setCacheKey` | boolean | copy | copy |
| any other `options` member | none: options pass through to the SDK, headers included | **excluded** | **excluded** |
| `provider.<id>.name`, `provider.<id>.models.<m>.name` | display name: printable, at most 64 characters, G1 and the existing shape refusals (D5) | copy | copy |
| `provider.<id>.models.<m>` | G3 model id; members below only | copy | copy |
| `…models.<m>.{attachment, reasoning, tool_call}` | boolean | copy | copy |
| `…models.<m>.cost.{input, output, cache_read, cache_write, input_audio, output_audio, reasoning}` | number, 0 to 1000 (snapshot max 540) | copy | copy |
| `…models.<m>.limit.{context, output, input}` | integer, 0 to 100 000 000 | copy | copy |
| `…models.<m>.modalities.input[]` / `.output[]` | `text`, `image`, `audio`, `video`, `pdf` | copy | copy |
| `…models.<m>.family` | a family in the snapshot (395 on 2026-12-03) | copy | copy |
| `…models.<m>.interleaved` | `true`, or `{field}` with `field` ∈ `reasoning_content`, `reasoning_details` | copy | copy |
| `model`, `small_model` | `<provider>/<model>`, split at the first `/`; in-document or in the snapshot (D2) | copy | copy |
| `enabled_providers`, `disabled_providers` | array of provider ids, in-document or in the snapshot | copy | copy |
| `websearch.provider` | `"random"`, `false`, or a provider id as above | copy | copy |
| `permission` (v1), `permissions` (v2) | v2 rule: exactly `action`, `resource`, `effect`; v1: `{key: effect}` or `{key: {pattern: effect}}`; `effect` ∈ `allow`, `ask`, `deny`; v2 action from the observed names above except `mcp.use`, `plugin.use`, `integration.connect` (excluded until verified), or `*`; v1 key from the same names plus the aliases `bash`, `write`, `patch`, `task` and `*`; others refuse; `resource`/pattern from a bounded glob/command alphabet plus the shape refusals (D3) | copy, order preserved | unchanged group (G4) |
| `shell` | a shell name `bash`, `zsh`, `sh`, `fish`, `dash`, `ksh`, or `/bin/` or `/usr/bin/` plus one of them (a code selector, D4) | copy | unchanged (G4) |
| `share` | `manual`, `auto`, `disabled` | copy | unchanged (G4) |
| `default_agent` | `build` or `plan` | copy | unchanged (G4) |
| `compaction.{auto, prune}`, `snapshot`/`snapshots` | boolean only | copy | copy |
| `formatter`, `lsp` | boolean only (the object forms configure commands and refuse) | copy | unchanged (G4) |
| `compaction.reserved` (v1), `compaction.buffer` (v2) | integer 0 to 1 000 000, or `"N%"` with N from 1 to 99 | copy | copy |
| `mcp.<name>` remote (D7) | G3 name; members `type: "remote"`, `url`, `enabled` (boolean), `timeout` (integer milliseconds, 1 to 600 000; the schema's default is 5000) only; `url` is `http(s)`, no userinfo, query, or fragment, path on the MCP list; `headers` or `oauth` refuse the candidate (`excluded-path`) | copy | unchanged (G4) |
| `plugin` (v1), `plugins` (v2) | array of npm registry package names (scoped allowed); no `file:`, `git+`, URL, path, version spec, or object form (D4) | copy | unchanged (G4) |
| `mcp.<name>.headers`, `mcp.<name>.oauth`, `mcp.<name>.environment`, `provider.<id>.models.<m>.options`, `provider.<id>.models.<m>.headers` | none: credential-bearing (model `options` pass to the SDK like provider `options`) | **excluded** | **excluded** |
| `mcp.<name>` local, `agent`, `command`, `instructions`, prompts, hooks, every other path | none | **unreviewed** | **unreviewed** |

**Excluded vs unreviewed.** An *excluded* path is credential-bearing; the user-authorized tier (Task 4b) can never
admit it. An *unreviewed* path refuses automatically, but the user can authorize it, and the shape rules still
apply to what they authorize (a `--token x` in a local MCP `command` still refuses). Local MCP servers are
unreviewed.

Stated limitations besides G3: a bounded number under a non-credential path can still hold a short PIN, and a
display name or permission pattern can hold a token inside its allowed alphabet, and so can a host label of a
`baseURL` or MCP `url`; the shape refusals catch only recognizable ones.

### Decided

- **D1 — `baseURL` path (2026-12-03): a fixed list.** The path is empty, `/`, or exactly the path of a provider
  `api` URL in the pinned models.dev snapshot (D2), on any host; templated URLs (`${…}`) contribute nothing. On
  2026-12-03 the snapshot held 326 providers with 32 distinct paths, 226 of them `/v1` (then `/api/v1` 14,
  `/openai/v1` 8, `/anthropic/v1`, `/inference/v1`, `/compatible-mode/v1` 4 each). Any other path refuses; the
  user-authorized tier (Task 4b) admits it. Stated limitation: a provider's own path can name a key-like segment
  (one entry is `/proxy/kloker-key/v1`); the list admits it because a catalogued provider publishes it.
- **D2 — provider and model ids (2026-12-03): a pinned snapshot.** A reference to a provider or model declared in
  the same document is checked exactly; a built-in id against the models.dev snapshot pinned in the repo; an id
  neither has refuses (or goes through the user tier). Declared ids follow G3, a stated limitation.
- **D3 — permission `resource` (2026-12-03): seed yes, write-back no.** On the seed, a resource from the bounded
  alphabet plus the shape refusals passes; stated limitation: a token inside that alphabet is indistinguishable
  from a pattern. On the write-back the whole rule group must be unchanged (G4): under last-match-wins a removal
  or a reordering widens access as surely as a new rule.
- **D4 — code selectors (2026-12-03): unchanged on write-back.** `npm` must be a snapshot `npm` value (8 distinct
  packages on 2026-12-03, 285 of 326 providers on `@ai-sdk/openai-compatible`); `plugins` elements are npm
  registry names; `shell` names a standard shell. On the write-back all three must be unchanged (G4).
- **D5 — finite domains and display names (2026-12-03).** Rows for booleans, closed sets, and bounded numbers on
  non-credential paths; display names are accepted within a length bound, G1, and the shape refusals, with the
  stated limitation that a secret written as a display name passes.
- **D6 — endpoints on write-back (2026-12-03): unchanged.** `baseURL` and every `mcp.*` entry must be unchanged
  on the write-back (G4): a changed endpoint would redirect the provider's secret, a new MCP server adds a tool
  source to every later VM. `model`, `small_model`, `enabled_providers`, `disabled_providers`, and
  `websearch.provider` may change within their domains, since they cannot redirect a secret. **Credential
  binding** follows from the same rule: a provider's `apiKey` reference must name a secret whose host scope
  covers that provider's endpoint host (seed and write-back): the `baseURL` host, else the host of the
  provider's `api` URL in the snapshot; with neither, the credential refuses (`credential-unclassified`), never
  an any-host scope. On the write-back a managed reference must be unchanged; any different candidate value,
  a literal included, refuses with `writeback-changed` (a managed config never holds a literal: it is
  sanitized). Pointing a provider at another provider's secret refuses (`writeback-changed` on the write-back,
  `credential-conflict` on the seed).
- **D8 — new providers and keys on write-back (2026-12-03): individual consent.** A provider entry or an
  `apiKey` the managed config lacks may arise on the write-back only through a secret proposal the user
  accepts individually: it names the provider id and the target host, and "Save all" does not include it. A
  literal key there becomes the provider's own `${<ID>_API_KEY}`. `model`, `small_model`, and
  `websearch.provider` may point only at a provider already in the managed config or accepted in the same
  consent. Stated residual: a user who consents to an agent-supplied key still redirects that provider's
  traffic to the key's account, and such a key can shadow a credential held outside the config (opencode's
  `auth.json`); the proposal says so.
- **D9 — user-authorized paths on write-back (2026-12-03): held fixed.** The user tier (Task 4b) applies to the
  seed and the write-back, but on the write-back G4 holds every user-authorized path at its managed value, and
  `agent.<name>.permission(s)` joins the ordered permission group. The user can transfer host agents, prompts,
  or commands; the agent in the VM cannot change them.
- **D7 — remote MCP on the seed (2026-12-03): an MCP path list.** The `url` path is empty, `/`, or on a small
  fixed list of MCP endpoint paths (candidates `/mcp`, `/sse`, `/v1/mcp`). The list is **not yet written**: each
  entry needs a cited source, and until it exists every remote MCP entry is unreviewed. Allowed members are
  `type`, `url`, `enabled`, and `timeout`; `headers` or `oauth` refuse the candidate (`excluded-path`), their
  credential classification being follow-up work.

### Fixtures

The journey's `opencodeProviderDocument` passes: its `/v1` path is on the D1 list and its model references are
in-document. The two permission examples in `docs/configuration/agent.md` are launcher **snippets** in JSON5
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
| `provider.<key>.{npm, name}`, `.options.{baseURL, setCacheKey}` | rows exist |
| `provider.<key>.models.<key>.{name, family, attachment, reasoning, tool_call, cost.*, limit.*, modalities.*, interleaved.field}` | rows exist |
| `disabled_providers[]` | row exists (snapshot ids) |
| `compaction.{auto, prune, reserved}`, `formatter`, `lsp`, `snapshot`, `share`, `shell`, `default_agent` | rows exist |
| `plugins[]` | row exists (registry names) |
| `mcp.<key>` local (`type`, `command[]`, `cwd`, `enabled`, `timeout`) | **refuse**: a command has no bounded policy |

**Result: refused whole.** Every path but the local MCP server has a row; that one entry refuses the file. This
is the exit-gate case: without the user-authorized path tier (Task 4b), this config cannot be transferred at
all. The local MCP server is an unreviewed path, so the tier can admit it (the shape rules still apply), and
Task 4b is a precondition of a usable boundary, not an extra.

Sibling files in the directory that do not match the snippet pattern are not seeded. The opt-in drop-in
(`provision-host-config: true`) copies the directory raw, including a credential-bearing sibling file; that is
outside #849's transfer boundary and tracked in #992.

## 4. Catalogue snapshot, provenance, and maintenance

- **Snapshot.** A launcher-owned file derived from `https://models.dev/api.json` holds only what the policies read:
  provider ids, model ids per provider, model families, each provider's `api` path, and its `npm` value; not
  prices, limits, or names. It records the fetch time and the source's SHA-256. A `make` target regenerates it; a refresh is an
  ordinary PR whose diff is reviewed. Nothing fetches the catalogue at run time.
- **Policy provenance.** Each harness policy names the harness version it was reviewed against (opencode2
  v2.2.5 here) and the snapshot it reads. The probe cases of §1–§2 become fixtures of the policy tests, so a
  re-probe is a test run against the new binary, not a fresh investigation.
- **Maintenance checklist** (a harness version bump or a snapshot refresh):
  1. Read the upstream changelog for new, changed, or removed config fields and changed validation.
  2. Re-run the probe cases against the new binary in a network-less container with a fresh home per case
     (`opencode debug config`, `debug agents`); compare the grammar, per-field drop, and action-set results.
  3. Update the reviewed version only after 1–2; a new field or action is refused until a row is reviewed.
  4. A schema or catalogue update alone authorizes no new path: it can only widen an existing row's id domain.
- No update bot is required to close #849.

## 5. The strict transfer-document API

One entry point in `internal/configdecode`, separate from ordinary launcher loading (which keeps
`titanous/json5` and map decoding):

- `ParseTransfer(format, data)` returns an ordered document tree (object members in source order, array items,
  scalars with their JSON type) where every node carries its location (a path of member names and indexes,
  plus a byte offset for diagnostics), or a refusal with a reason code and that location. It enforces the size
  bound already used by the read-back (`readback.MaxHashedBytes`, 256 KiB), a depth bound of 64, and a node bound
  of 100 000. hujson's parser recurses without a depth limit, so the depth bound is checked on the parsed tree;
  the size bound keeps the parse itself small.
- `Encode(document)` serializes the checked tree in the source format family, members in order, comments
  removed. Classification, policy authorization, and credential replacement all operate on the same tree; the
  original bytes are never emitted.
- JSON family: hujson parse → `Standardize` → `jsontext` duplicate check. YAML: `Node` walk refusing duplicate
  keys, anchors/aliases, tags, and a second document. TOML: `unsupported-format` until a TOML policy exists.

## 6. Reason codes and refusal text

Reason codes (value-free; a location renders member names only where a policy row names them statically, and
dynamic keys and any key no row names, unknown top-level keys included, as `<key 1>`, `<key 2>`, … in document
order, numbered per document; an unreviewed entry renders at its first unnamed segment):

| Code | Meaning |
|---|---|
| `harness-unsupported` | the harness has no reviewed transfer policy |
| `unsupported-format` | the file's format has no strict parser yet (TOML) |
| `invalid-syntax` | parse failure, including JSON5-only syntax, trailing data, a second document |
| `ambiguous-document` | duplicate keys (also escaped spellings), both spellings of a v1/v2 pair, YAML anchors/aliases/tags |
| `unsupported-file` | a file in the harness's config directory opencode2 does not read, or `config.json` (not seeded) |
| `unsupported-path` | an unreviewed path (user-authorizable) |
| `excluded-path` | a credential-bearing path no tier can admit |
| `value-outside-domain` | a covered path whose value is outside the row's domain |
| `credential-unclassified` | a value under a credential-bearing path the classifier cannot turn into a reference |
| `credential-conflict` | conflicting credential identities (#959) |
| `dependency-missing` | a reference whose secret is not declared or applied (#959) |
| `unauthorized-reference` | a `{env:…}`, `{file:…}`, or `${…}` form where no row authorizes it (G1) |
| `writeback-changed` | the write-back adds, changes, removes, or reorders a value G4 holds fixed |
| `limit-exceeded` | the size, depth, or node bound |

Refusal text, first run (no promise of a later automatic import):

> Did not copy `~/.config/opencode/opencode.jsonc` into this repo's agent config: it holds settings outside the
> reviewed transfer policy (first: `mcp.<key 1>`). Your host file is unchanged. Copy the settings you need
> into your user config's `opencode2/` directory, or allow the paths with `learn.safe-key-patterns`.

That text is for `unsupported-path` only. It points at the user scope, not the committed `.agents-sandbox/`
project directory. For `excluded-path`, `credential-unclassified`, and `unauthorized-reference` it instead says
the file holds a credential, that credentials reach the VM only as secrets (`env.secret.yaml`), and that no
pattern can admit the path; it never suggests copying the file. `learn.safe-key-patterns` is the Task 4b key;
the text ships with it.

For `harness-unsupported`: "…automatic config transfer is not available for codex." The after-run write-back uses
the same shape, naming the managed file and stating that it stays as it was.

## 7. Harnesses losing automatic transfer

Per the [schema evidence guide](../guides/harness-config-schema-evidence.md) (spot-checked against current `main`
for codex and hermes on 2026-12-03), the heuristic transfers config files today for `opencode`, `opencode2`, `pi`
(`settings.json`), `oh-my-pi` (`config.yml`), `codex` (`config.toml`), `hermes` (`config.yaml`), and, on the
write-back only, `kimi-code` (`config.toml`, `mcp.json`). After #849 only `opencode2` transfers; the others get
`harness-unsupported`. opencode v1 shares opencode2's file paths but not its policy, so it refuses too. This is a
breaking default-behaviour change for the changelog; each harness's policy is a separate follow-up issue.

Credential and login stores (codex `auth.json`, hermes and mistral-vibe `.env`, the grok and qwen stores) are
value stores, not transfer candidates: the read-back records or classifies them and the seed never copies them
(`readback.SkipsInlineCredentials`). They stay outside this boundary.

## 8. Exit-gate summary

- The parser chain is settled and preserves what opencode2 honours: its JSONC grammar and member order.
  Duplicate keys, which opencode2 resolves last-wins, are refused.
- A provider setup survives: the journey fixture passes, and a real config's provider, models, and finite
  settings have rows under D1–D7 (structurally; their values were not read).
- Typical protection rules survive on the seed (D3); the docs' examples need a quoted JSONC copy as fixtures.
- On the write-back, permissions, code selectors, endpoints, user-authorized paths, and the settings G4 lists
  cannot change (D3, D4, D6, D9); a new provider or key needs individual consent (D8).
- A real config with a local MCP server refuses whole. The boundary is usable only together with the
  user-authorized path tier (Task 4b), which this plan already ships with #849.
