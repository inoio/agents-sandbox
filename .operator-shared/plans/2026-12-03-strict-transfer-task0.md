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
  `git status` moves from `deny` (last match `git *`) to `ask` (last match `*`). A transfer through an unordered Go map can change an
  effective permission; the AST serializer preserves member order.
- hujson has no tagged releases; pin its pseudo-version in `go.mod`.
- **Parser error text is not safe diagnostics.** hujson reports the offending literal (`invalid literal: <text>`)
  and jsontext the duplicate member name. Map parser failures to the contract's value-free reason codes and
  never pass the error string through.
