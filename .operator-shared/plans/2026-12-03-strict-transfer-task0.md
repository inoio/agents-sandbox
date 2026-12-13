# Strict config transfer — evidence record

Evidence behind the opencode2 transfer policy (#849, Slice C). The policy itself — its rows, domains, global rules
G1–G4, scope decisions O1–O8, decision details D1–D9, reason codes, and refusal texts — lives in
[automatic config transfer](../specs/onboarding/learn-mode/config-transfer.md). This record keeps the probe evidence,
the catalogue provenance, and the measured whole-config result that the policy cites. The maintenance procedure is
[Maintaining an automatic config-transfer policy](../guides/config-transfer-policy-maintenance.md).

The feasibility gate passed 2026-12-09: the parser chain was settled, the maintainer confirmed P1, D4a, D6a, and
G1–G4, and decided O1–O7; O8 followed #1032.

## 1. Parser probe evidence

**JSON family: `github.com/tailscale/hujson` → `Standardize` → `encoding/json/jsontext`.** hujson accepts the JSONC
subset, except a `//` comment that ends the file without a newline (it reports an unexpected EOF; the transfer appends
a newline first, which moves no offset); `Standardize` blank-fills comments and trailing commas with spaces, so line
numbers and byte offsets stay those of the input it receives. `jsontext` then reads the standardized bytes as tokens,
refuses duplicate member names including escaped spellings, and yields offsets and JSON Pointers. The ordered tree is
built from those tokens with member names and strings decoded once, so there is one interpretation of the document.
Transfer output is serialized from the checked tree, without comments. `titanous/json5` stays for ordinary launcher
loading only.

**YAML: `go.yaml.in/yaml/v4` `Node` API.** It keeps order, line/column, anchors, and aliases, but does not report
duplicate keys at node level, and `Unmarshal` silently ignores a second document. The transfer walker therefore refuses
duplicate keys, anchors/aliases, tags, and any document after the first itself. A mapping key must be a scalar that
resolves to `!!str`, and duplicates are compared on the decoded string, not on `Node.Value` spellings.

**TOML: refused for transfer until a TOML harness gets a policy.** `pelletier/go-toml/v2` refuses duplicates, but
source positions exist only in its `unstable` AST package, and not on every node (a table header's raw span is empty);
choose that API when the codex policy is written, and promise locations only where the node carries one.

opencode2 is opencode **v2.2.5** (the host build probed; `internal/agent` resolves the latest release by default, and
the tree's current post-GA fixture is 2.2.6, so re-probe the current release before reusing these results). Probes ran
the binary in a network-less container with an isolated `HOME` (`opencode debug config`, `opencode debug agents`);
running it on the host collides with a user's managed `opencode serve --service` port.

| Input in `opencode.jsonc` | opencode2 v2.2.5 | hujson + jsontext |
|---|---|---|
| `//` and `/* */` comments, trailing commas in objects and arrays | accepted | accepted |
| comment markers inside a string | accepted | accepted |
| unquoted key, single-quoted string, hex number | **whole file silently ignored** | refused |
| trailing data, a second top-level value, unterminated `/*` comment | **whole file silently ignored** | refused |
| a final `//` comment without a trailing newline (probed 2026-12-04) | accepted | hujson refuses it; the transfer appends a newline first |
| duplicate key, also as an escaped spelling | accepted, **last wins** | refused |
| a leading UTF-8 BOM (probed 2026-12-04) | accepted | `Standardize` refuses it; the transfer strips one leading BOM first |

- opencode v2 reads `config.json`, `opencode.json`, and `opencode.jsonc` only, through `jsonc-parser` with
  `allowTrailingComma: true`, and drops the document on any parse error. With the BOM stripped, refusing JSON5-only
  syntax loses nothing opencode2 honoured among the probed inputs.
- **Permission order is semantic.** `opencode debug agents` lists object members as rules in source order
  (`{"*":"ask","git status":"allow","git *":"deny"}` → three `shell` rules in that order), and evaluation is
  `findLast` over matching rules. Reversing the members reverses the rules, so `git status` moves from `deny` (last
  match `git *`) to `ask` (last match `*`). A transfer through an unordered Go map can change an effective permission;
  the AST serializer preserves member order. The launcher's own snippet merge sorted object keys until #1032; it now
  keeps member order.
- hujson has no tagged releases; its pseudo-version is pinned in `go.mod` (current pin
  `v0.0.0-20261208193648-91791f591629`, BSD-3-Clause; the original 2026-12-03 probe used
  `v0.0.0-20261128205455-cb690bbf4833`). The §1 grammar cases were probed on the old pin and must be re-run after the
  bump before their evidence is reused.
- **Parser error text is not safe diagnostics.** hujson reports the offending literal and jsontext the duplicate member
  name. The transfer maps parser failures to value-free reason codes and never passes the error string through.

## 2. How opencode2 treats input (probed 2026-12-03, fresh home per case)

opencode2 drops what it cannot validate **per field or rule, silently**, and keeps the rest of the document. A dropped
field never shows up as an error a user would notice, so the transfer refuses such input instead of carrying it along.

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

**Forms and equivalences.** Probed: `permission` (v1) and `permissions` (v2) both become ordered rules; `plugin` and
`plugins` both become `plugins`; `snapshot` and `snapshots` both become `snapshots`; `compaction.reserved` becomes
`compaction.buffer`. A document carrying both spellings of one pair is ambiguous. The native-v2 provider form
(`providers.<id>.settings`, `package`) is not assessed.

**Action names (observed, not exhaustive).** `browser`, `edit`, `execute`, `external_directory`, `glob`, `grep`,
`opencode_list_mcp_resources`, `opencode_read_mcp_resource`, `provider.use`, `question`, `read`, `shell`, `skill`,
`skill.use`, `subagent`, `tool.use`, `webfetch`, `websearch`; `mcp.use`, `plugin.use`, and `integration.connect` appear
near them and may belong to the separate `policies` vocabulary. Unverified: that this is the complete set and that each
name is read by a `permissions` check. v1 `permission` keys translate as `write`/`patch` → `edit`, `bash` → `shell`,
`task` → `subagent`; `made_up` passed through verbatim (the only unknown key probed). Built-in agents: `build` and
`plan` (visible primaries), `explore` and `general` (subagents), `compaction`, `summary`, `title` (hidden).

**Shape and reference probes.** `{env:HOME}` inside a display name was expanded; `{file:` and `${` were not probed, and
the reference rule assumes every string and every form. A credential under `options.apiKey` is redacted by
`debug config`, which is why its classification is a policy decision rather than a harness read. `apiKey: 1234` and
`apiKey: "deny"` are both credential-shaped, not boolean or enum settings.

## 3. Whole-config measurement

### A real opencode2 config (2026-12-03)

Measured from key paths and value classes only, with the owner's consent: no value was read out, and dynamic keys are
masked as `<key>`. Because values were not read, this checks structure only; the value domains (`baseURL` path, `npm`,
`plugins` names, model ids, numeric bounds) remain unchecked.

| Paths | Under the policy |
|---|---|
| `$schema` | row exists |
| `provider.<key>.{npm, name}`, `.options.{baseURL, setCacheKey}` | rows exist; other `.options` members are unreviewed |
| `provider.<key>.models.<key>.{name, family, attachment, reasoning, tool_call, cost.*, limit.*, modalities.*, interleaved.field}` | rows exist |
| `disabled_providers[]` | row exists (snapshot ids) |
| `compaction.{auto, prune, reserved}`, `formatter`, `lsp`, `snapshot`, `share`, `shell`, `default_agent` | rows exist |
| `plugins[]` | npm registry names, exact pins allowed; unreviewed (tier) |
| `mcp.<key>` local (`type`, `command[]`, `cwd`, `enabled`, `timeout`) | **refuse**: a command has no bounded policy |

**Result: refused whole.** Every path but the local MCP server has a row; that one entry refuses the file. With the
user-authorized path tier the local MCP server is unreviewed, so the tier can admit it (the shape rules still apply).
That is why the tier is a precondition of a usable boundary, not an extra.

Sibling files in the directory that do not match the snippet pattern are not seeded. The opt-in drop-in
(`provision-host-config: true`) copies the directory raw, including a credential-bearing sibling file; that is outside
this transfer boundary; the specific `service.json` leak was tracked in #992 and fixed in #1030.

### Fixtures and journeys

The journey's `opencodeProviderDocument` passes on the seed: its `/v1` path is on the D1 list and its model references
are in-document. The `config-learn-replay` journey starts from an empty baseline, so its write-back relies on the D8
consent path. The two permission examples in `docs/configuration/agent.md` are launcher **snippets** in JSON5 syntax
(unquoted keys), merged by the launcher, not transfer candidates; as `opencode.jsonc` content opencode2 would ignore
them, so they need a quoted JSONC copy as fixtures. Every probe case above becomes a policy test fixture. The original
private 40/3 measurements remain unverified.

## 4. Catalogue snapshot and provenance

The launcher-owned `internal/modelsdev/data/catalogue.json` is derived from `https://models.dev/api.json` and holds only
what the policies read: provider ids, model ids per provider, model families, each provider's `api` host and path, and
its `npm` value; not prices, limits, or names. It records the fetch time and the source's SHA-256.
`make modelsdev-catalogue` regenerates it; a refresh is an ordinary PR whose diff is reviewed. Nothing fetches the
catalogue at run time. The 2026-12-12 regeneration produced 330 providers / 397 families / 10 074 models.

The policy names the harness version it was reviewed against (opencode2 v2.2.5) and the snapshot it reads. A schema or
catalogue update alone authorizes no new path; it can only widen an existing row's id domain. The refresh and re-probe
procedure is in [Maintaining an automatic config-transfer policy](../guides/config-transfer-policy-maintenance.md).

## 5. Harnesses the heuristic served

Per the [schema evidence guide](../guides/harness-config-schema-evidence.md) (spot-checked against current `main` for
codex and hermes on 2026-12-03), the heuristic transferred config files for `opencode`, `opencode2`, `pi`
(`settings.json`), `oh-my-pi` (`config.yml`), `codex` (`config.toml`), `hermes` (`config.yaml`), and, on the write-back
only, `kimi-code` (`config.toml`; its `mcp.json` is read back but not written back, since it does not match the
`config*.toml` snippet pattern). After the strict boundary only `opencode2` transfers; the others get
`harness-unsupported`. opencode v1 shares opencode2's file paths but not its policy, so it refuses too. This is the
breaking default-behaviour change the changelog records; each harness's policy is a separate follow-up issue.

Credential and login stores (codex `auth.json`, hermes and mistral-vibe `.env`, the grok and qwen stores) are value
stores, not transfer candidates: the read-back records or classifies them and the seed never copies them
(`readback.SkipsInlineCredentials`). They stay outside this boundary.
