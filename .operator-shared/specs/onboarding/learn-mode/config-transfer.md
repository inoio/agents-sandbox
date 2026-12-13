---
description: "Contract for strict automatic agent-config transfer: whole-candidate authorization, one reviewed policy per harness, user-authorized paths, snapshot-bound credential transformation, collision refusal, effective secret dependencies, safe diagnostics, and unchanged existing configuration on refusal."
read_if: Changing readback.Transfer, SeedFromHost, ManagedConfigFindings, credential classification/identity, generated placeholders, or their apply/provisioning dependencies; defining harness/key-path policies or the user-authorized path tier; or diagnosing a rejected import, orphan placeholder, or setting changed by secret substitution.
---

# Automatic config transfer

## Status and scope

The strict boundary is implemented for one harness, `opencode2` (policy revision `opencode2/2026-12-03`); every
other harness runs the same walk with no policy, reports once per run that automatic transfer is not available, and
transfers only a path the user declared. The heuristic sanitizer that preceded it is deleted; the no-weaker-fallback
rule is in force. Learn mode itself stays gated off (`experimental.learn-mode` /
`AGENTS_SANDBOX_EXPERIMENTAL_LEARN_MODE`, the #947 gate), so the boundary gates 0.9.0-beta.1 rather than the gated
0.8.0 release.
The [decision](https://github.com/inoio/agents-sandbox/issues/849#issuecomment-7224012185) selects the original
structural proposal A; the [adversarial review](https://github.com/inoio/agents-sandbox/issues/849#issuecomment-7230222580)
adds transfer-wide identity and dependency requirements. Probe evidence, snapshot provenance, and the fixture
inventory for the policy are recorded in the
[maintenance runbook](../../../guides/config-transfer-policy-maintenance.md); this contract is the policy's home.

The contract covers the first-run host seed and the after-run managed-config write-back, including
`config learn`. Both use the same authorization and transformation boundary. A candidate is one complete
agent config file; files the harness itself merges are one transfer unit. Three sets bound the seed: the **probe
set** is the harness merger's `ConfigFileNames()` (opencode2: six names); the **unit** is its intersection with the
files the harness merges (`config.json`, `opencode.json`, `opencode.jsonc`); the **seed set** is the unit minus
`config.json`. Probe-set names outside the unit (`opencode.json5`, `opencode.yaml`, `opencode.yml`) each get a
per-file `unsupported-file` report without refusing the unit. A merged member the launcher cannot install
(opencode2's `config.json`) is parsed and inspected, never seeded; the user tier and the declare offer do not apply
to it, and it produces no installed content. A member holding a fixed-group path (one the write-back comparison
holds) refuses the whole unit as `unit-member-fixed`, not `unsupported-file`; any other blocking refusal, such as a
credential-bearing path or a value outside its domain, refuses the unit with its own reason. A benign member whose
only refusals are unreviewed paths is reported as not seeded while the seedable members install. Rejection of a candidate does not prevent
independent, valid candidates from being considered. Transfer is complete for the supported semantic
configuration (subject to the inspect-only member exception above), with authorized credential transformations and
non-semantic comment removal. There is no silent provider-only projection.

**Stated limitations of the implemented boundary.** The policy covers opencode2 only; a harness without a policy
receives no automatic transfer. `mcp.*` entries (local and remote) and `plugins` are unreviewed, so each needs a
declared path. No `{file:…}` reference is authorized, and no harness declares a native indirection. A short PIN
under a non-credential bounded number, a token inside an allowed display-name or permission-pattern alphabet, a
token in a `baseURL` host label, and an opaque shape-free credential under a user-authorized path can pass. A
diagnostic renders every unnamed segment as `<key N>`, so two sibling entries are not individually identified. The
write-back integrity confirmation, the retry of an already-recorded refused import, and policies for further
harnesses are follow-up issues, not part of this boundary. TOML refuses `unsupported-format`; a TOML policy belongs
to the codex-policy follow-up.

## Threat model per source

The two entry points read differently trusted input, so they protect different properties:

- **Host seed** reads the host setup the user selected, which can include generated or third-party content.
  The threat includes an accidental credential the classifier did not name crossing into the managed scope
  and the VM. Host provenance is no exemption from validation, and no config reference or command is
  executed on the host to decide whether the file is safe.
- **Write-back** reads files the sandboxed agent controls, possibly under prompt injection. Besides secrecy,
  the threat is *integrity and persistence*: a written-back managed snippet is provisioned into every later VM
  of the repo slug, including other clones and after a home reset. A setting the agent widened in the VM
  (permissions, MCP servers and their commands, hooks, plugins/packages, provider endpoints) must therefore
  not reach the host silently.

Treat any changed supported security-relevant group as sensitive, including removals and reordered rules,
not only apparent additions or widening. There is no general solver that proves one permission policy is
stricter than another. Compare against the merged effect the launcher provisioned, not the live agent-editable VM files;
an absent or ambiguous trusted comparison is sensitive. Use existing scope/merge order when identifying
the proposed managed effect, and write only the per-slug delta so a project- or generic-layer value is
never moved into user scope. Never remove omitted fields from that proposal merely to obtain approval.

**Live now.** Two write-back duties apply, independent of the deferred confirmation below. A new
provider entry, a new `apiKey`, or a new model target (a literal or a reference, keyed or keyless) needs the
individual D8 consent in the opencode2 policy, because a provider or model change can redirect data to a
provider the user never configured. The policy's write-back integrity group (G4) stays fixed against the
launcher-provisioned merged effect, keyed and keyless alike; a changed, added, removed, or reordered held
group refuses. `Save all` grants neither.

**Deferred to a follow-up issue.** The one per-candidate confirmation is the agreed target, tracked separately, and
carries no diagnostic, changelog, or release-note obligation now. Once it lands, `Save all` will stop keeping
accept-all semantics for changes inside the authorized policy. A write-back confirmation will summarize the
candidate's changes using fixed paths, policy-authorized non-secret literals, and indexed/redacted dynamic segments,
and cover the per-slug effect on other clones; an existing per-finding review will satisfy it. Under `Save all`, a
sensitive candidate will still ask once, with skip as the default, and unchanged ordinary settings will not cause
per-leaf prompts. If a safe comparison cannot be shown, the confirmation will say so rather than render raw
contents.

The integrity/persistence threat of an agent-widened setting inside the authorized policy remains a **known
residual**, not something this boundary claims to close. Structural authorization refuses unsupported content (an
arbitrary new MCP command or prompt is refused, not confirmed), and no credential crosses.

A confirmation, when it lands, occurs only after structural authorization and never overrides a refusal or
a missing secret dependency. A new arbitrary MCP command or prompt is not authorized by accepting a
confirmation. Host seed has no additional write-back-integrity confirmation beyond the first-run choice, but
obeys the same structural and secrecy checks.

## Authorization

**Every transferred entry is authorized by an explicit contextual policy or the whole candidate is refused.**
The one exception is a path the user has authorized themselves
(see [User-authorized paths](#user-authorized-paths)); user authorization does not bypass any other rule here.
Entries include mapping keys, container structure, and empty containers, not only non-empty string leaves.
Unknown paths, unsupported value types/forms, ambiguous syntax, and unestablished policy domains refuse.
A boolean, null, number, path, URL, short lowercase word, familiar key suffix, or reference-like prefix
does not bypass that decision.

**References are an explicit lexer, not a value shape.** The transfer scans every decoded string value and
every member name for an occurrence of `${…}`, `{env:…}`, or `{file:…}`, and for an unterminated opener of
any of them — not only a value that is wholly a reference. Any such occurrence refuses
(`unauthorized-reference`) unless the reviewed row for that path and form authorizes it, because the harness
can expand a reference inside an ordinary string. A leading-`!` command reference and a bare
environment-variable identifier (a provider's `env_key` value, kimi's `api_key_env`) are **not** references:
such a value is an ordinary string leaf, transferable only where a policy authorizes its key path. A harness
whose reviewed policy declares a native indirection would accept the bare name as an authorized transform
*output* matched against the declaration the transfer writes — not a general exemption. No harness declares one
today, so native indirection is a contract for a future policy, not a capability of this boundary. The
launcher-generated placeholder (`${ENVVAR}` in managed config, microsandbox's default `$MSB_<NAME>` guest value)
is a declaration binding, never a user reference. Recognising a reference form authorizes nothing on its own:
the declaration it names must exist and be compatible. The user-authorized tier never admits a reference: a
pattern authorizes a path, not a reference form.

A permitting rule states:

- the explicit harness/schema context and structural path, including any dynamic-key restrictions;
- accepted types and value domains, with supported reference/template semantics where applicable;
- the allowed transformation, its security rationale and limitations;
- positive whole-config evidence and adversarial boundary cases.

A filename shared by harness versions cannot select the policy. Unsupported harnesses and schema forms
have no weaker heuristic fallback. A `$schema` supplied by the candidate is not a trusted policy selector
and causes no network fetch. Existing shape detection may add refusals, never authorize content.
`unsupported-format` stops a candidate before the walk. `harness-unsupported` does not: it is a per-run
report that automatic transfer is unavailable, and the tier-only walk still runs so a user-authorized path
can transfer.

**Schema-assisted policies.** A pinned schema describes validity, not credential-freedom. A six-digit PIN
fits a bounded integer, and a credential can equal an enum member. Neither a type, bounds, nor finite
cardinality alone authorizes transfer. Each eligible path needs a reviewed configuration role and value
domain, such as a particular permission-effect enum or a documented token-count limit. Credential-bearing
paths remain subject to credential transformation/refusal even if their schema uses a bounded type.

Where a reliable schema exists, reviewed path families may share schema-derived validation to avoid a
hand-written validator per field. The checked-in policy records which paths/roles it authorizes; a newly
added schema property does not become permitted automatically. Conditional schema branches, dynamic keys,
and open objects have no permissive fallback. If no suitable schema exists, use a small reviewed policy
backed by versioned documentation and fixtures rather than making schema generation a prerequisite.

Schema-authorized literals do not establish user intent: a value identical to an allowed setting literal
cannot be distinguished from a credential by intent. This is a bounded supported transfer schema, not
prevention of arbitrary covert encoding by a malicious writer. That limitation does not authorize
unrestricted identifiers, prompts, commands, permission resources, package selectors, or endpoint paths.

## User-authorized paths

The strict boundary refuses a path no reviewed policy authorizes. That is the right default, but a user who
knows a path holds configuration should be able to authorize it themselves and take responsibility, rather
than wait for a policy revision. This is the one deliberate relaxation of pure strictness; every other rule
in this contract still applies to what it authorizes.

- **Scope.** A user authorizes a path per harness, in the generic-user and per-slug-user config scopes only.
  The project layer (`$PROJ/.agents-sandbox`) is ignored and reported as shadowed: the declaration is a
  trusted user-layer fact, never committed, and never through the project trust gate. No cross-harness
  pattern ships now; a manual cross-harness extension is a later, optional addition, and the interactive
  surface never writes one.
- **What it authorizes.** Unknown paths only. It is available for any harness, including one with no
  reviewed policies, and is orthogonal to the automatic opencode2-only transfer: it is the user's own
  authorization, not automatic support. It never overrides a path a reviewed policy marks as
  credential-bearing or excluded, and never overrides the shape rules. User authorization decides
  whether a path may transfer, never how: the one strict decoder, duplicate/ambiguity refusal, ordering
  preservation, structural credential identity, and collision preflight all still apply to content the user
  has authorized.
- **Path form.** The user writes a structural path pattern over the normalized key path (segments split on
  separators and camelCase): a literal segment, `*` (one segment), or `**` (any depth). A pattern with no
  literal segment (`**`, `*`, `**.*`) is rejected, so a user cannot authorize the whole document. The
  declare offer refuses to write a pattern for a decoded path whose normalization is not the identity for
  every segment, because the pattern would then authorize a raw spelling or a sibling the user did not name.
- **Shape rules first.** A recognizable credential is refused even under a user-authorized path: a
  secret-shaped key, a credential header, URL userinfo or a query secret, a `NAME=value` env or `-e`
  argument, a credential flag, a vendor-prefixed token (`sk-`/`sk_live_`, `ghp_`/`github_pat_`, `xox?-`,
  `AKIA`/`ASIA`, `glpat-`, `AIza`, `xai-`, `hf_`, `gsk_`, `npm_`, `pypi-`), a JWT, or a PEM private key.
  The user can therefore authorize only a value that already defeated every shape rule; the residual class
  is opaque, shape-free secrets. This mitigation bounds the regression to strictly less than the pre-#820
  behavior.
- **Structural proofs are not global.** A reference/placeholder, a filesystem path, a typed scalar, an empty
  string, a boolean, or null clears nothing on its own; a leaf is accepted only where a reviewed policy or a
  user pattern authorizes its path.
- **Paths, not values.** Authorization admits a path; it never admits an off-list value at a reviewed path,
  and a value-outside-domain refusal is not declarable. The interactive declare offer runs on the host seed
  only, and never on an inspect-only unit member. On the write-back the authorized path is held at its managed
  value, so the agent cannot use the tier to change what the user provisioned.
- **Provenance is marked.** An entry accepted by user authorization rather than a reviewed policy is marked
  by a successful-transfer diagnostic line, `user-approved path <location>`, one per admitted location. Only
  an overridden `unsupported-path` refusal can be admitted that way; the marker never accompanies
  `excluded-path` or any `credential-*` reason, because no user pattern overrides those. The marker appears in
  both seed and write-back diagnostics, is launcher-generated, and never comes from candidate content. The
  write-back renders it as `<file>: user-approved path <location>` once per admitted location.
- **Residual risk.** A user may authorize a path whose value is an opaque credential; that is a deliberate,
  user-owned weakening, gated by the shape rules above and recorded as user-approved.

## One candidate snapshot and one structural interpretation

Candidate bytes are read once under the read-back cap and then subjected to exactly two bounded
normalizations — one leading UTF-8 BOM is stripped and one trailing newline is appended — with offsets
adjusted back to the original bytes. Classification, endpoint attribution, policy authorization,
transformation, and the final output all refer to that immutable snapshot. The baseline
manifest detects changes; it is not evidence that the later candidate has already been authorized.
Sandbox-home reads retain the containment, regular-file, non-blocking, and bounded-read requirements in
[home read-back](home-read-back.md#reading-an-agent-controlled-home).

Duplicate mapping keys are rejected before reduction to a map loses an occurrence. Escaped duplicate
spellings count as duplicates. Relevant normalization collisions are checked separately; normalization
never silently combines identities. Additional documents, trailing input, unsupported native scalars,
and parser ambiguities cannot be ignored. Nesting/node and expansion work is bounded as well as input size;
unsupported aliases, tags, or syntax are refused rather than guessed.

The transfer decoder stays within the common [config-decoding boundary](../../configuration/config-file-decoding.md).
It may require a stricter, explicit API than ordinary config loading; no independently maintained
secret-scanning grammar may override parser interpretation. Unsupported syntax or formats remain refused.
The supported syntax set is documented and tested rather than presented as all JSON5/YAML/TOML by default.

Output is serialized from the authorized structure, not copied from the original text. Non-semantic
comments are omitted. No semantic setting is dropped to make a candidate pass. Decoding the serialized
output preserves the supported structure, scalar semantics, and ordered permission rules, except at
explicitly authorized credential locations. Serialization failure refuses the candidate.
Order preservation includes object/mapping members wherever a harness uses their order, not only arrays.
A duplicate-aware decoder that then loses meaningful member order is insufficient. Preserve that order
through the transfer document and serializer, or refuse a shape whose semantics cannot be preserved.

## The opencode2 policy

Policy revision `opencode2/2026-12-03`; reviewed against opencode2 v2.2.5 and the pinned models.dev snapshot. It
describes a supported schema context, not a version boundary; a newer harness release does not authorize content
this table does not.
opencode2 reads `config.json`, `opencode.json`, and `opencode.jsonc` under `.config/opencode/`, in that merge
order. The unit rule is above. A probe-set name outside the unit is reported `unsupported-file`; a name outside
the probe set is not a config file opencode2 reads and is not transferred.

**Forms.** A host config mixes the v1-compatible form and v2 spellings that opencode2 normalizes. Each row names
the spellings it covers. Probed equivalences: `permission` (v1) and `permissions` (v2) both become ordered rules;
`plugin` and `plugins` both become `plugins`; `snapshot` and `snapshots` both become `snapshots`;
`compaction.reserved` becomes `compaction.buffer`. A document carrying both spellings of one pair refuses as
`ambiguous-document`; the same pair split across two unit members refuses the unit too. The native-v2 provider
form (`providers.<id>.settings`, `package`) is not assessed and refuses.

### Global rules

- **G1 — references.** Exactly the contract's three forms, `${…}`, `{env:…}`, and `{file:…}`, anywhere inside a
  decoded string value or member name, not only as the whole string, because opencode2 expands a reference
  embedded in any string. A recognised reference refuses (`unauthorized-reference`) unless its row authorizes that
  form; only `provider.<id>.options.apiKey` does. An unterminated opening (`{env:`, `{file:`, or `${` without a
  closing `}`) refuses the same way. A user-authorized path does not admit a reference either. The permission
  pattern alphabet excludes `{`, `}`, and `$`.
- **G2 — credential-bearing paths admit no finite-domain row.** `options.apiKey`, MCP `headers`, `oauth`,
  `environment`, and every secret-shaped member never match a boolean, number, or enum rule: a numeric or
  enum-looking value there is a credential. `apiKey: 1234` is a credential; `apiKey: "deny"` refuses as a
  credential-like enum instead of becoming a password.
- **G3 — dynamic keys.** Each has a stated grammar and is a stated limitation: a secret shaped like an allowed id
  passes. Provider id `^[a-z][a-z0-9.-]{0,63}$` (anchored on a letter so the derived `<ID>_API_KEY` is a valid
  identifier; known refusal: the snapshot id `302ai`); two ids that derive the same `<ID>_API_KEY` refuse (`a-b`,
  `a.b`), checked across all candidate files and config layers. Model id `^[A-Za-z0-9~][A-Za-z0-9._:@/~-]{0,127}$`.
  MCP server name `^[a-z0-9][a-z0-9_-]{0,63}$`.
- **G4 — write-back integrity.** On the write-back the permission rules (both spellings, as one ordered group,
  including `agent.<name>.permission(s)`), the code selectors (`plugins`, `shell`), `provider.<id>.npm`,
  `provider.<id>.options.baseURL`, `provider.<id>.options.apiKey` (compared against the candidate's original
  value, so a literal where the baseline holds a reference refuses), every `mcp.*` entry, the settings that widen
  what runs or leaves the VM (`share`, `default_agent`, `formatter`, `lsp`), and every user-authorized path (D9)
  must equal the managed config's current values; an addition, change, removal, or reordering refuses the
  candidate (`writeback-changed`). The comparison runs on the normalized merged effect (all candidate files and
  config layers, v1/v2 spellings folded), not on one snippet. A provider entry the baseline never held is an
  addition covered by D8 instead of G4.

### Policy rows

| Path (spellings) | Accepted domain | Seed | Write-back |
|---|---|---|---|
| `$schema` | exactly `https://opencode.ai/config.json` or `https://v2.opencode.ai/config.json` | copy | copy |
| `provider.<id>` (v1) | G3 provider id | copy | an existing managed provider; a new one through D8 |
| `provider.<id>.npm` | that provider's own snapshot `npm` value (D4a), or `@ai-sdk/openai-compatible` for a provider outside the snapshot | copy | unchanged (G4) |
| `provider.<id>.options.baseURL` | no userinfo, query, or fragment; path empty, `/`, or on the D1 list; `https` when the provider has any `apiKey` form, `http` only for a loopback host or the sandbox's host gateway (O6) | copy | unchanged (G4) |
| `provider.<id>.options.apiKey` | literal → classified static credential, except an enum-looking literal (`true`, `false`, `null`, `allow`, `ask`, `deny`) which refuses as credential-like; the launcher placeholder `${NAME}` or a user reference `{env:NAME}` → valid only when `NAME` is a declared or applied dependency whose scope covers this provider (D6a); `{file:…}`, an unterminated opener, and any non-string refuse | literal → `${<ID>_API_KEY}` plus the secret declaration whose msb placeholder it is, at that AST location only | the managed reference unchanged (D6a); a new key only through D8 |
| `provider.<id>.options.setCacheKey` | boolean | copy | copy |
| any other `options` member | credential-named members excluded; the rest unreviewed (tier plus shape rules), since options pass to the SDK (O5) | unreviewed | unreviewed |
| `provider.<id>.name`, `provider.<id>.models.<m>.name` | display name: printable, at most 64 characters, G1 and the existing shape refusals (D5) | copy | copy |
| `provider.<id>.models.<m>` | G3 model id; members below only | copy | copy |
| `…models.<m>.{attachment, reasoning, tool_call}` | boolean | copy | copy |
| `…models.<m>.cost.{input, output, cache_read, cache_write, input_audio, output_audio, reasoning}` | number, 0 to 1000 (the snapshot's maximum was 540 on 2026-12-03, and the snapshot keeps no prices) | copy | copy |
| `…models.<m>.limit.{context, output, input}` | integer, 0 to 100 000 000 | copy | copy |
| `…models.<m>.modalities.input[]` / `.output[]` | `text`, `image`, `audio`, `video`, `pdf` | copy | copy |
| `…models.<m>.family` | a family in the pinned snapshot (regenerate with `make modelsdev-catalogue`) | copy | copy |
| `…models.<m>.interleaved` | `true`, or `{field}` with `field` ∈ `reasoning_content`, `reasoning_details` | copy | copy |
| `…models.<m>.headers`, credential-named `…models.<m>.options` members | none: credential-bearing | **excluded** | **excluded** |
| `model`, `small_model` | `<provider>/<model>`, split at the first `/`; provider and model in-document or in the snapshot (D2) | copy | a provider in the managed baseline, else D8 (O7) |
| `enabled_providers`, `disabled_providers` | array of provider ids, in-document or in the snapshot | copy | copy |
| `websearch.provider` | `"random"`, `false`, or a provider id as above | copy | a provider in the managed baseline, else D8 (O7) |
| `permission` (v1), `permissions` (v2) | v2 rule: exactly `action`, `resource`, `effect`; v1: `{key: effect}` or `{key: {pattern: effect}}`; `effect` ∈ `allow`, `ask`, `deny`; v2 action from the observed names below except `mcp.use`, `plugin.use`, `integration.connect` (excluded until verified), or `*`; v1 key from the same names plus the aliases `bash`, `write`, `patch`, `task`, and `*`; others refuse; `resource`/pattern from a bounded glob/command alphabet plus the shape refusals (D3) | copy, order preserved | unchanged group (G4) |
| `shell` | `bash`, `zsh`, `sh`, `fish`, `dash`, `ksh`, or `/bin/` or `/usr/bin/` plus one of them (D4) | copy | unchanged (G4) |
| `share` | `manual`, `auto`, `disabled` | copy | unchanged (G4) |
| `default_agent` | `build` or `plan` | copy | unchanged (G4) |
| `compaction.{auto, prune}`, `snapshot`/`snapshots` | boolean only | copy | copy |
| `formatter`, `lsp` | boolean only (the object forms configure commands and refuse) | copy | unchanged (G4) |
| `compaction.reserved` (v1), `compaction.buffer` (v2) | integer 0 to 1 000 000, or `"N%"` with N a canonical decimal from 1 to 99 | copy | copy |
| `plugin` (v1), `plugins` (v2) | an array of npm registry package names (scoped allowed), exact semver pins allowed; no `file:`, `git+`, URL, path, range, or object form (D4, O5) | unreviewed (tier); a non-npm form refuses | unchanged (G4) |
| `mcp.<name>` and every member below it (D7) | G3 name; credential-named members (`headers`, `oauth`, `environment`, `clientSecret`, secret-shaped keys) excluded; every other member unreviewed until the D7 URL list is written | unreviewed (tier) | unchanged (G4) |
| `agent`, `command`, `instructions`, prompts, hooks, every other path | none | **unreviewed** | **unreviewed** |

**Observed permission actions (v2.2.5, not exhaustive).** `browser`, `edit`, `execute`, `external_directory`,
`glob`, `grep`, `opencode_list_mcp_resources`, `opencode_read_mcp_resource`, `provider.use`, `question`, `read`,
`shell`, `skill`, `skill.use`, `subagent`, `tool.use`, `webfetch`, `websearch`, and `*`. `mcp.use`, `plugin.use`,
and `integration.connect` appear near them and may belong to a separate `policies` vocabulary, so they are
excluded until verified. v1 `permission` keys translate as `write`/`patch` → `edit`, `bash` → `shell`,
`task` → `subagent`; v1-only names with no observed v2 action (`todowrite`, `list`, `codesearch`, `lsp`,
`doom_loop`) refuse.

**Excluded vs unreviewed.** An *excluded* path is credential-bearing; the user-authorized tier can never admit it.
An *unreviewed* path refuses automatically, but the user can authorize it, and the shape rules still apply to what
they authorize (a `--token x` in a local MCP `command` still refuses).

Stated limitations besides G3: a bounded number under a non-credential path can still hold a short PIN; a display
name or permission pattern can hold a token inside its allowed alphabet, and so can a host label of a `baseURL` or
MCP `url`; the shape refusals catch only recognizable ones.

### Decision details

- **D1 — `baseURL` path: a fixed list.** The path is empty, `/`, or exactly the path of a provider `api` URL in the
  pinned models.dev snapshot (D2), on any host; templated URLs (`${…}`) contribute nothing. The path list is counted
  after removing a trailing slash, which the comparison also removes. Any other path refuses; the user tier
  authorizes paths, not values (O4). Stated limitation: a provider's own path can name a key-like segment (one entry
  is `/proxy/kloker-key/v1`); the list admits it because a catalogued provider publishes it.
- **D2 — provider and model ids: a pinned snapshot.** A reference to a provider or model declared in the same
  document is checked exactly; a built-in id against the models.dev snapshot pinned in the repo; an id neither has
  refuses; the tier admits paths, not values (O4). Declared ids follow G3, a stated limitation.
- **D3 — permission `resource`: seed yes, write-back no.** On the seed, a resource from the bounded alphabet plus
  the shape refusals passes; stated limitation: a token inside that alphabet is indistinguishable from a pattern. On
  the write-back the whole rule group must be unchanged (G4): under last-match-wins a removal or a reordering widens
  access as surely as a new rule.
- **D4 — code selectors: unchanged on write-back.** `npm` must be a snapshot `npm` value or
  `@ai-sdk/openai-compatible` for a provider outside the snapshot; `plugins` elements are npm registry names;
  `shell` names a standard shell. On the write-back all three must be unchanged (G4).
- **D4a — `npm` tied to its provider.** `npm` must equal that provider's own snapshot `npm` value, or
  `@ai-sdk/openai-compatible` for a provider id outside the snapshot, since any snapshot `npm` package would
  otherwise be accepted for any provider.
- **D5 — finite domains and display names.** Rows for booleans, closed sets, and bounded numbers on non-credential
  paths; display names are accepted within a length bound, G1, and the shape refusals, with the stated limitation
  that a secret written as a display name passes.
- **D6 — endpoints on write-back: unchanged.** `baseURL` and every `mcp.*` entry must be unchanged on the write-back
  (G4): a changed endpoint would redirect the provider's secret, a new MCP server adds a tool source to every later
  VM. `model`, `small_model`, `enabled_providers`, `disabled_providers`, and `websearch.provider` may change within
  their domains, since they cannot redirect a secret. They can redirect data, so a target provider outside the
  managed baseline needs D8 even when keyless (O7).
- **D6a — credential binding of `apiKey`.** A provider's `apiKey` reference must name a secret whose host scope
  covers that provider's endpoint host (seed and write-back): the `baseURL` host, else the host of the provider's
  `api` URL in the snapshot; with neither, the credential refuses (`credential-unclassified`), never an any-host
  scope. On the write-back a managed reference must be unchanged; any different candidate value, a literal
  included, refuses with `writeback-changed` (a managed config never holds a literal: it is sanitized). A
  reference whose secret's host scope does not cover this provider's endpoint host refuses (`writeback-changed` on
  the write-back, `credential-conflict` on the seed); two providers on the same host may share one secret.
- **D7 — remote MCP on the seed: an MCP path list, not yet written.** The `url` path is to be empty, `/`, or on a
  small fixed list of MCP endpoint paths (candidates `/mcp`, `/sse`, `/v1/mcp`). Each entry needs a cited source, so
  until the list exists every MCP entry — remote and local — is unreviewed and needs a declared path.
- **D8 — new providers and keys on write-back: individual consent.** A provider entry or an `apiKey` the managed
  config lacks may arise on the write-back only through a secret proposal the user accepts individually: it names
  the provider id and the target host, and `Save all` does not include it. A literal key there becomes the
  provider's own `${<ID>_API_KEY}`. `model`, `small_model`, and `websearch.provider` may point only at a provider
  already in the managed config or accepted in the same consent, whether or not it carries a key (O7). A first
  write-back against a verified empty baseline is this case, not `writeback-changed`. Stated residual: a user who
  consents to an agent-supplied key still redirects that provider's traffic to the key's account, and such a key
  can shadow a credential held outside the config (opencode's `auth.json`); the proposal says so.
- **D9 — user-authorized paths on write-back: held fixed.** The user tier authorizes paths on the seed and the
  write-back, but the interactive declare offer runs on the seed only (O4); on the write-back G4 holds every
  user-authorized path at its managed value, and `agent.<name>.permission(s)` joins the ordered permission group.
  The user can transfer host agents, prompts, or commands; the agent in the VM cannot change them.

### Scope decisions

- **O1 — write-back baseline.** G4 compares against the merged config effect the launcher provisioned into the VM
  at run start, recorded as the session baseline. Only a new provider entry, a new `apiKey`, or a
  `model`/`small_model`/`websearch.provider` target the baseline never held takes D8's individual consent instead of a refusal,
  including on a first write-back (a run without a seeded config — learn mode's core case). Every other G4-held
  addition — a permission, `plugins`, `shell`, `share`, or `mcp.*` entry — still refuses as `writeback-changed`.
  This keeps G4's guarantee that the agent cannot change what it started with.
- **O2 — write target.** The comparison runs on the merged effect (generic-user, per-slug, and project layers); the
  write-back writes only the per-slug delta. A key owned by the project or generic layer is never written per-slug,
  so project-layer permissions and MCP entries cannot be moved into user scope past the project trust gate, and
  stale generic-user values are not pinned. A candidate whose every change is already set by a higher layer writes
  nothing and says so.
- **O3 — seed unit.** The three files opencode2 merges are one transfer unit; `config.json` is parsed and inspected
  but never seeded, a fixed-group path in it refuses the unit (`unit-member-fixed`), and a benign one is reported as
  inspected but not seeded. Probe-set siblings outside the unit each get a per-file `unsupported-file` report at the
  seed and do not refuse the unit; the write-back handles the unit only, so it neither reads nor reports them.
- **O4 — user tier scope.** The tier authorizes paths only. The value clauses in D1 and D2 are dropped, and
  `value-outside-domain` is not declarable. The declare offer runs on the seed only; on the write-back D9 holds the
  path at its managed value.
- **O5 — `options` and `plugins`.** Under `*.options` only `headers`, `apiKey`, and credential-named members are
  excluded; every other options member is unreviewed (tier plus shape rules), so `timeout` and reasoning settings can
  transfer once the user authorizes their path. `plugins` is unreviewed (tier), and exact semver pins are allowed;
  a non-registry selector refuses. Credential-named members stay excluded because the options object passes to the
  SDK.
- **O6 — plaintext endpoints.** A provider with any `apiKey` form requires `https://`. `http://` passes only for a
  loopback host or the sandbox's host gateway, for local model servers; otherwise it refuses with
  `value-outside-domain`. The write-back is unaffected because D6 holds `baseURL` unchanged.
- **O7 — contract alignment.** The general write-back integrity confirmation stays deferred, but D8's individual
  consent and G4's unchanged groups apply now. A `model`, `small_model`, or `websearch.provider` change that targets
  a provider outside the managed baseline goes through D8 even when it is keyless, because it still redirects
  repository content to a provider the user never configured.
- **O8 — permission order in the launcher's snippet merge.** #1000 is fixed: #1032 keeps JSON object member order
  through the merge, with its own tests. The transfer therefore accepts a v1 `permission` object on the same terms
  as the v2 `permissions` array; the interim rule that refused any multi-member v1 object is dropped. A regression
  test keeps a transferred multi-member `permission` object's order through the snippet merge.

## Credential transformation and identity

A credential is never sent to a plaintext `http://` endpoint. The exception is a loopback host or the
sandbox's host gateway, for a local model server.

A classified credential carries its exact source location and endpoint association in memory.
Transformation changes only authorized credential locations. Equal text in another setting is not a
reason to replace it. A native-indirection rewrite that conflicts with a sibling setting is refused.
Every emitted member key is compared with every classified credential value available to the caller — the
candidate's own and the read-back's static set across files — so a credential classified from another source
file also refuses as a key; a match refuses value-free (`credential-unclassified`) rather than replacing
anything. The transfer request carries that all-credentials set for the comparison. Known raw credential
values remaining anywhere else in output cause refusal rather than document-wide replacement. If such a value
also equals an unrelated required setting literal, refusal is preferable to changing that setting. Renewing
login stores remain excluded.

An env-var name or generated placeholder is an output binding, not a credential identity. Different
credential values cannot share that binding. Source ids collapsed by normalization cannot silently
merge values or host scopes. Equality of values alone does not grant permission to union destinations:
reuse requires explicit, independently established compatible identity and scope. Otherwise the transfer
is refused with a non-value-bearing conflict reason.

An existing declaration is reused only when its value binding, placeholder, host/header scope, effective
precedence, and harness reference semantics are compatible. A broader existing scope, a different value,
an unresolved/shadowed declaration, or ambiguous duplicate names is a conflict, not permission to
overwrite, widen, or select a first/last credential. New declarations never set a dangerous-any-host flag.

Credential values stay in memory and the secret writer; they do not enter findings, logs, or persisted
dependency records. Dependency metadata identifies structural bindings, not raw values or persistent
value-derived fingerprints.

## Applying dependent writes

Authorization happens before candidate-related writes. On acceptance, required new secret declarations
are written before the managed config. A config is installed only when all references introduced by the
transfer have compatible declarations actually available, not merely proposed. Existing native references
also need an explicit context policy; recognizing reference syntax is insufficient.

Review mode preserves per-finding consent: refusing a required secret does not silently accept it through
the config. The dependent config is skipped with a safe explanation unless a compatible existing
declaration independently satisfies the dependency. Remembered declines, shadowing, and dependency
failures have the same effect. `Save all` changes prompting only and bypasses no safety condition.

Preflight checks all candidate/dependency conflicts before its first write. The availability check and
installation must not race with another cooperating transfer writing the same per-slug bindings; lock
scope follows the shared repo-slug destination, not only the checkout or agent. Locks are not held across
interactive prompts. Preflight is revalidated under the write lock; all participating automatic secret
mutation paths must honor the same coordination. Arbitrary external edits are not a transactional guarantee.

There is **no claim of crash-atomic multi-file installation**. If a new secret write succeeds and config
installation fails, the new secret may remain and the failure is reported; existing user declarations
are never automatically rolled back or deleted. No config is intentionally installed after a dependency
failure. Per-file installed-but-not-durable errors retain their meaning from the
[atomic-write contract](../../state/state-model.md#installed-write-marker); do not report an already
installed file as untouched or destructively roll it back.

Writing the secret before the config assumes the binding is new. A previously managed config can already
carry a placeholder for the same env-var name whose secret entry is absent or was removed; adding the
secret then changes that existing placeholder's behavior even though the config write never ran. Treat that
case as a binding conflict and refuse unless the existing declaration and the new one are independently
compatible. A leftover secret after a failed config install must not silently re-activate a placeholder in
an older managed snippet.

## Refusal, existing state, and diagnostics

A validation refusal writes neither a replacement nor an empty marker for that candidate, changes no
source file, and leaves its existing managed snippet unchanged. Refusal is distinct from intentional
removal: do not feed a missing/empty replacement into reconciliation, where omitted previously owned
keys have removal semantics. A stricter implementation does not retroactively certify existing managed
configs; auditing/remediation of those is explicit and must not silently delete user settings.

Diagnostics distinguish unsupported content, identified credentials, invalid syntax, and binding
conflicts. They use stable reasons and fixed policy paths, not raw values, untrusted key/file segments, or
parser excerpts. A location renders as the file, the static policy prefix, then `<key N>` for every segment
no policy names statically, numbered per document in document order; control characters never reach the
output. A per-file refusal opens `Did not copy \`<file>\`: <meaning>` (a write-back opens `Did not write back
\`<file>\`: …`), appends ` (at \`<location>\`)` when it names one, adds the reason's next step, and names the
policy revision once: `(policy opencode2/2026-12-03)`. The interactive declare offer carries the decoded path
and is how the user identifies a dynamic entry. Rendering every unnamed segment as `<key N>` is a known
limitation: with two sibling entries the user must infer which one to fix, and the refusal text's
manual-configuration next step is the remedy. Unsupported content is not falsely described as a confirmed
credential. Non-interactive and preview runs perform no proposal writes. Runtime expiry or a stopped VM does
not require a live harness for home read-back; missing/replaced home state retains the existing replay refusal
behavior.

The refusal texts are:

- `unsupported-path`: "it holds settings outside the reviewed transfer policy", plus "Your host file is
  unchanged. Copy the settings you need into your user config, or allow the paths with `learn.safe-key-patterns`."
- `excluded-path` / `credential-unclassified`: "it holds a credential outside the reviewed transfer policy" /
  "a credential-bearing value could not be classified", plus "Credentials reach the VM only as secrets
  (`env.secret.yaml`), and no path pattern can admit this one. Your host file is unchanged."
- `unauthorized-reference`: "it uses a reference the policy does not authorize", plus "Remove the reference or move
  the value into a secret (`env.secret.yaml`); no path pattern admits a reference. Your host file is unchanged."
- every other code: one one-line meaning from the reason table (below), then "Your host file is unchanged."
- a write-back refusal never names a path pattern and always adds "The managed file stays as it was."

Reason precedence is fixed, and an offer to authorize a path appears only when every refusal is
`unsupported-path`. Syntax, limit, and ambiguity reasons outrank credential and dependency reasons, which
outrank `writeback-changed` and the two baseline conditions, then `value-outside-domain`, `unsupported-path`,
`unit-member-fixed`, and `unsupported-file`. `unsupported-format` stops a candidate before the walk;
`harness-unsupported` is a per-run report, so the tier-only walk still runs.

| Code | Meaning |
|---|---|
| `unsupported-format` | the file's format has no strict parser (TOML) |
| `invalid-syntax` | parse failure, including JSON5-only syntax, trailing data, a second document |
| `ambiguous-document` | duplicate keys (also escaped spellings), both spellings of a v1/v2 pair, YAML anchors/aliases/tags, a YAML key that does not resolve to `!!str` |
| `unsupported-file` | a file outside the transfer file set |
| `unsupported-path` | an unreviewed path (user-authorizable) |
| `unit-member-fixed` | a merged-unit member that is not seeded but holds a fixed-group path, so the unit refuses |
| `excluded-path` | a credential-bearing path no tier can admit |
| `value-outside-domain` | a covered path whose value is outside the row's domain |
| `credential-unclassified` | a value under a credential-bearing path the classifier cannot turn into a reference |
| `credential-conflict` | conflicting credential identities (#959) |
| `dependency-missing` | a reference whose secret is not declared or applied (#959) |
| `unauthorized-reference` | a reference form, or an unterminated opening of one, where no row authorizes it (G1) |
| `writeback-changed` | the write-back adds, changes, removes, or reorders a value G4 holds fixed |
| `baseline-missing` | the write-back has no recorded launch baseline (write-back only; session-level, no location) |
| `baseline-unrecordable` | the launch content could not be recorded as a baseline because a credential could not be replaced (write-back only; session-level, no location) |
| `limit-exceeded` | the size, depth, or node bound |

The write-back adds the two session-level reasons. `baseline-missing` means the run-start managed config was
not recorded; `baseline-unrecordable` means it held a credential that could not be replaced by a secret
placeholder. Both are write-back-only, sit in the same precedence tier as `writeback-changed`, carry no
location or byte offset, and are rendered once per agent rather than per config file. `baseline-missing`
says the launch baseline was not recorded, no new managed version is installed, and the agent must be
started again with learn mode to record one. `baseline-unrecordable` says the launch content held a
credential that could not be replaced by a secret placeholder, no new managed version is installed, and the
value must move into `env.secret.yaml` before a re-run can record a baseline.

A refusal states its consequence and next step, per source. For the host seed: the file was not imported;
report which reviewed portions were withheld, without claiming to understand unknown contents or that
the harness cannot have another configuration source. Show the manual-configuration path; mention an
explicit retry only once the follow-up retry surface exists.
For write-back: no new managed version is installed, and this action does not change the home file.
Do not promise that version keeps working: the next start can reapply older launcher-owned values from
an existing managed snippet. The rejected changes are not made portable or reset-recoverable; an older
managed version may still be restored or used by other clones. A refusal never recommends raw host
provisioning or manual copying as if it were a checked import.

The managed config remains ordinary placeholder-bearing configuration and new secret files remain
private. Existing file-mode and scope/trust rules are not relaxed by transfer authorization.

## Support and compatibility acceptance

The strict boundary refuses a harness without policies, so enabling it ended automatic transfer for every
harness the heuristic had served. A harness gets policies for at least its provider entry and credential form before
a policy replaces that loss, or its loss of automatic transfer stays an explicit, documented release decision
reported per run. The heuristic is the path for no harness.

**Scope split.** This work ships the strict boundary with policies for the initial evidence harness, the
no-weaker-fallback rule, and the per-run report for every other harness. That loss of automatic transfer
for the remaining harnesses is a breaking default-behavior change called out in the changelog and release
notes. Adding policies for further harnesses is follow-up work, one harness at a time. Until a harness has
policies, a user can still transfer a specific path by authorizing it themselves
(see [User-authorized paths](#user-authorized-paths)) — a user-owned escape hatch, not automatic support.
The report names the harness: "automatic config transfer is not available for <harness>: it has no reviewed
transfer policy, so only a path you authorized yourself can transfer".

The initial evidence harness is `opencode2`, with v1-compatible and native-v2 forms assessed separately.
The repository provider journey and both documented permission examples are inputs to the assessment,
not an automatic grant for arbitrary values at similar paths. Finite enum support does not authorize
arbitrary resource patterns or dynamic keys. Endpoint-path and identifier domains need concrete reviewed
rules before they can be enabled; until then those candidates are refused.

The old accepted set is retained only where explicit policies justify it. Against the built-in profiles in
`internal/agent`, the boundary's per-harness outcome is:

| Harness | Before the strict boundary | After |
|---|---|---|
| `opencode2` | transferred | **retained**, automatic, under policy `opencode2/2026-12-03` |
| `opencode` | transferred | lost: no policy; its v1 spellings transfer only inside `opencode2`'s unit |
| `codex` | transferred (`config.toml`) | lost: no policy |
| `hermes` | transferred (`config.yaml`) | lost: no policy |
| `pi` | transferred (`settings.json`) | lost: no policy |
| `oh-my-pi` | transferred (`config.yml`) | lost: no policy |
| `kimi-code` | transferred on the write-back only (`config.toml`) | lost: no policy |
| `claude-code`, `goose`, `grok-build`, `qwen-code`, `mistral-vibe` | no automatic transfer | none: no policy |

Every harness outside the first row keeps the declared-path escape hatch: a path the user authorizes transfers, and
the run reports `harness-unsupported` that automatic transfer is unavailable. No harness runs the heuristic.

Compatibility evidence separates unit fixtures, documentation examples, and host-validated complete
setups. The private 40/3 measurements from #897 are not reproducible from the published summary alone.
Necessary refusals are documented. A meaningful supported whole config must work through seed, apply,
provisioning, a provider request, and subsequent starts; passing leaf tests alone is not feature acceptance.

The VM-resident whole-config evidence is the `opencode2` learn-mode journey set, which passes in
`make test-msb-journeys` in a real VM against the stub provider: `uc4-learn-from-host`,
`seed-transfers-provider-document`, `seed-declares-local-mcp`, `seed-reports-user-approved-path`,
`config-learn-replay`, and `config-learn-replay-declined`. They cover the seed rows and the `${ENVVAR}` placeholder
install, a local MCP server refused and then installed after the declare offer, the `user-approved path` marker, D8
provider consent on a verified empty baseline with the decline writing nothing, and the replay's scope cleanup.

The real opencode2 config's only refusal was its local MCP server (2026-12-03). That measurement read structure
only — key paths and value classes, no value — so declaring that particular path is not verified to make the whole
real config transfer, and the value domains (`baseURL` path, `npm`, `plugins` names, model ids, numeric bounds) stay
unchecked. The per-slug delta's prune of a key a trusted higher project layer owns is unit-only evidence:
`analyser`'s `managed_config_test.go` carries it, because no journey seeds such a project layer, so
`StepAssertManagedConfigExcludesKey` has no journey that could fire it. Declining every prompt cannot isolate the
per-finding gate — a declined secret's dependent config stays uninstalled — so that gate is the analyser's
`TestApplyPromptsADeclinedProviderConsentUnderSaveAll`.

A provider request against a real endpoint and a subsequent-start check of the installed config are an explicit
host-only gap: they are not part of the VM-resident test suite, and the 40/3 measurement stays unverified.

## Keeping support current and retrying an import

Support ships with agents-sandbox as reviewed policy revisions, identified separately from the input-file
digest. A revision id is a stable `harness/date` identifier — `opencode2/2026-12-03` is the initial one — so a
policy change is a new revision even when the harness version is unchanged. Each policy records the reviewed
harness version and evidence date behind that id; they are not used as an acceptance check. Each revision
records its harness/schema context, evidence version/source, and positive and negative fixtures. Optional
schema snapshots are pinned to immutable upstream revisions with provenance; configuration cannot select or
download another schema at run time. The maintainer procedure is
[Maintaining a transfer policy](../../../guides/config-transfer-policy-maintenance.md).

On a harness/schema update, compare it with the recorded support: distinguish new fields, changed value
domains, removals, and changed semantics at existing paths. Only reviewed policy changes widen support;
merging a schema snapshot alone does not. A newer harness release does not automatically authorize new
contents, nor is the version number alone a reason to reject a config using a still-established supported
schema context. An unestablished interpretation is refused. No schema-change bot is required; the
release/update checklist owns this review, and automation may prepare reviewable diffs.

A rejected host import has a documented explicit retry path even when its source bytes are unchanged,
including after a policy update or after independent files/instructions created a managed layer. A prior
rejection is not successful import, and is distinct from a user decline. A new applicable policy revision
must not leave it permanently suppressed by the source hash/managed-layer predicate. Ordinary launches
must not repeatedly nag or silently retry writes; keep retry explicit and preserve unrelated decisions.
Determine the minimal existing or additional retry surface before feature enablement rather than
recommending `config learn` as a host-import command when it only replays sandbox analysis.

**Deferred to a follow-up issue, with an ordering constraint.** Today a first-run choice records the
decision even when the seed refuses a file, so an unchanged host config stays suppressed. The full retry
path is follow-up work, but it **must land before or with the first follow-up that adds support for another
harness or widens a policy**: otherwise users refused under this boundary can never reach the import that a later
release would accept. Until then, the refusal message must not imply that a later update will import
the file automatically. The user-authorized tier's interactive surface (see
[User-authorized paths](#user-authorized-paths)) ships with this boundary and offers the retry at the point of
refusal, when the user authorizes the refused path and the file is re-walked; re-offering an already
recorded refusal later remains follow-up.

## Relationship to #849's acceptance criteria

#849 states five acceptance criteria. This contract meets or amends them as follows, so closure is auditable
rather than asserted:

- **AC1 (table-driven matrix test in `internal/sandbox/readback`).** The test generates its cell set from the
  five dimensions rather than hand-enumerating cells: value classes (native number, timestamp, boolean, null,
  list, map, reference, filesystem path, vendor-prefixed token, bare upper-case) × line breaks (LF, CR, CRLF,
  NEL, LS, PS) × format × context × key class. It asserts the fail-closed outcome per generated cell and marks
  unsupported cells explicitly. No dimension is excluded. `transfer_matrix_test.go` owns the full matrix against
  `readback.Transfer`; the removed heuristic's matrix is gone with it.
- **AC2 (no unprovable string leaf in output).** Met as a bounded supported-schema claim, not proof about
  arbitrary strings; the honest limitation for a literal that equals an allowed value is stated above.
- **AC3 (the listed bypass spellings red before, green after).** Every listed spelling has a
  red-before/green-after regression, together with the remaining Slice A safety tests: `accesstoken`,
  `clientsecret`, `secretkey`, `access_token=`, quoted `-e` assignments, and `{name,value}` case variants; the
  deny-literal case beside a deny permission; the enum-looking `apiKey` G2 fixtures; credential identity across
  sources; `atomicwrite.ErrInstalled`; and non-finite YAML floats.
- **AC4 (keep the whole previously accepted set green).** **Amended.** The decision supersedes it: the old
  accepted set is retained only where explicit policies justify it, and necessary refusals are documented.
  This criterion is not silently dropped; the compatibility assessment records the per-harness retained and
  lost set.
- **AC5 (over-refusals fixed or removed; spec and changelog describe the code).** Met by this contract, its
  sibling specs, and the top-level `changelog.d/1151.changed.md` fragment. The 0.8.0 release already moved
  `832.fixed.md` into `changelog.d/held/`, so it is historical and this work does not edit it.

The write-back integrity confirmation, the rejected-import retry, and policies for harnesses beyond the
initial evidence harness are **deferred to linked follow-up issues by decision**; closure rests on the core
(AC1–AC3, amended AC4, AC5, both entry points, refusal preserving existing state). The per-run report for
unsupported harnesses and the no-weaker-fallback rule stay in scope, since without them the strict switch
would silently drop transfer.

## Adjacent surfaces

- Explicit raw host provisioning and user-invoked file copy (`sandbox cp`, when available) are separate
  trust decisions, not sanitizer fallbacks or evidence of checked config transfer. This contract makes no
  claim to sanitize arbitrary manual copying, mounted workspace files, or instruction/Markdown seeding.
- Host environment defaults are a separate producer. They authorize no general env-table exception;
  tests isolate them rather than read host identity or locale.
- Runtime-home resolution in real read-back tests must name the same private microsandbox home as
  volume creation. Unknown runtime observations do not prove absence of configuration or credentials.
- VM lifetime bounds and future snapshot/fork features do not change this boundary. Home persistence
  is not export or reset recovery; reusable snapshots are not automatically credential-safe baselines.
