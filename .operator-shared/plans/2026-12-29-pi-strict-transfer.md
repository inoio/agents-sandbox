---
description: 'Plan for pi strict config transfer (#1461): config files and settings, what runs programs, the #1356 prerequisite, write-back, PR steps and open decisions.'
read_if: 'Working on #1461 or pi strict transfer: settings.json, models.json, mcp.json, auth.json, pi reference grammar, or the pi seed/save policy.'
---

# Strict config transfer for pi (#1461)

Part of #1227 and #1405. It adds a seed policy and a save policy for pi's config files, including per-setting selection
([import plan](2026-12-26-per-setting-selection.md), [save spec](../specs/onboarding/learn-mode/config-transfer.md)), and closes the gap
that pi is the most used harness without a reviewed policy (#249). Compared with the
codex/opencode2 policies in `internal/sandbox/transfer` ([config transfer](../specs/onboarding/learn-mode/config-transfer.md)).

Verified against the pi source at `earendil-works/pi` tag `v1.12.0` (npm registry latest is 1.12.0). No pi binary or
VM was run; **unverified** marks what needs a run.

## Prerequisite #1356: header classification

This is a prerequisite because pi's `models.json` and `mcp.json` can send a token under any header name, in an `env`
table or an OAuth client secret, so those files could not be read back or copied safely before they were classified.
It landed on main as #1463 (classification in `readback/pi_family.go` for pi and oh-my-pi `models.yml`, pi's
`models.json`/`mcp.json` `ReadBackPaths`, and the managed-config guard) and #1469 (pi learn facts and uc1, uc4,
config-learn, attribution journeys).

What remains for pi's strict transfer is the transfer-specific policy, using the tokenizer but not read-back's credential heuristics:

- Refuse a leading `!` before parsing; unescape `$$`/`$!` before storing a literal credential, or refuse it.
- Only explicitly reviewed plain headers are non-credentials. Every other literal header is a credential; admit it only
  for a known HTTPS host on port 443, otherwise refuse. Do not apply read-back's short-value heuristic.
- Refresh the stale pi row in [harness config evidence](../guides/harness-config-schema-evidence.md) (it still says
  `models.json`/`mcp.json` are excluded from read-back) and the readback contract in
  [home read-back](../specs/onboarding/learn-mode/home-read-back.md).

## Files under `~/.pi/agent/`

| File | Format and behaviour | Transfer |
|---|---|---|
| `settings.json` | Strict JSON (BOM stripped, no comments), open root (`additionalProperties: true`). | Copied and saved; the managed file. |
| `models.json` | JSON with comments (`stripJsonComments` + BOM), schema-validated; root `providers` is required. Pi reads provider config. | Copied by the strict seed; not saved in the first version. |
| `mcp.json` | Strict JSON (BOM stripped); `mcpServers` object, optional `autoEnableCodemode` and `$schema`. Pi keeps unknown fields at load; project `.pi/mcp.json` overrides user entries after trust. | Copied by the strict seed; not saved in the first version. |
| `auth.json` | Login store: `{type:"api_key", key?, env?}` and `{type:"oauth", refresh, access, expires}`. | Never transferred. Read-back records logins and proposes literal API keys. |
| `mcp-auth.json`, `trust.json`, `models-store.json`, `sessions/` | OAuth tokens, project-trust decisions, refreshed provider-cache state, sessions/logs. | Never transferred. |
| `keybindings.json`, instruction files, `extensions/`, `skills/`, `prompts/`, `themes/` | `keybindings.json` is drop-in-only: `InstructionPaths` excludes it, so it is absent when `provision-host-config` is off. `extensions/` is code and omitted by the instruction seed. | Existing drop-in/instruction paths; not part of the transfer unit. |

Not transferred: `auth.json` stays a value store; `mcp-auth.json`, `trust.json` and `models-store.json` are runtime
state. `extensions/` is already omitted by `InstructionPaths`; extensions are pi's only hook mechanism, so there is
no hook import (#1404 does not apply).

### Credential forms and reference grammar

All of `models.json` `apiKey` and header values, `mcp.json` header/env values and `oauth.clientSecret`, and `auth.json`
`api_key.key` use pi's `resolve-config-value.ts` grammar (verified in source):

- Literal value.
- `$NAME` and `${NAME}` interpolate the environment (also inside a larger value, e.g. `Bearer ${TOKEN}`).
- `$$` and `$!` produce a literal `$` and `!`.
- A leading `!` runs the rest as a shell command; pi runs it, so it is always refused.
- A bare `ACME_KEY` is a literal for pi (unlike oh-my-pi, which treats a bare name as a reference).

`auth.json` also has an `env` map for interpolation of its own key. The launcher writes `${NAME}` through
`envsecret.PlaceholderFor`; pi expands it from its environment, so whether the msb placeholder is what reaches an
upstream request (including `Authorization` and `x-api-key` substitution) is **unverified** in a VM. A literal
`models.json`/`mcp.json` credential becomes an msb secret after unescaping; a reference needs a declaration or the
existing host-environment secret offer (read the host variable once, with consent). A mixed literal/reference value with a
literal token piece stays refused.

## `settings.json`: plain, fixed or running a program

Effects follow the import classification (harmless takes over, restricts takes over, loosens leaves out by default,
runs a program leaves out and never saves). The root is open, so unknown keys are unreviewed and asked.

| Keys | Effect / handling |
|---|---|
| `packages` (string or object with `source`, `autoload`, resource filters), `extensions` path/`+`/plain entries | Packages and foreign extension paths load code: leave out, one entry per line, never save. `-builtin:<name>`, `-<path>` and `!pattern` only disable and restrict; take over. `+builtin:<name>` loads only pi's own code; allow. |
| `shellCommandPrefix`, `shellPath`, `npmCommand`, `selfUpdateCommand`, `externalEditor` | Runs a program/command: leave out, never save. |
| `httpProxy` | Redirects all provider traffic, keys included, and can carry proxy credentials: leave out, never save. |
| `defaultProjectTrust` | `always` loads project extensions/packages without asking: loosens, leave out. `ask` is the default/harmless; `never` restricts, take over. The launcher writes no trust file for pi. |
| `defaultTools` | A plain list replaces the set; `+`/`-` add or remove. Built-in names `read`, `bash`, `edit`, `write`, `grep`, `find`, `ls`, `powershell` are harmless; unknown names are unreviewed. |
| `images.blockImages` | `true` restricts; `false` is the default/harmless. |
| `enableAnalytics` | `true` opts into telemetry: loosens, leave out; `false` is the default/harmless. |
| `apiKeys` | Always leave out before pi migrates it into `auth.json`. |
| `queueMode`, `websockets`, `showCacheMissNotices`, `retry.maxDelayMs`, object `skills` | Legacy keys pi migrates on load or next save: leave unreviewed. |
| `defaultProvider`, `defaultModel`, `enabledModels`, `defaultThinkingLevel`, `modelThinkingLevels`, `theme`, `transport`, `steeringMode`, `followUpMode`, `compaction.*`, `branchSummary.*`, `retry.*` except `maxDelayMs`, `terminal.*`, `markdown.*`, `images.autoResize`, `warnings.*`, `notices.*`, `codemode.*`, `thinkingBudgets.*`, `tuiMode`, `fullscreen*`, `editorPaddingX`, `outputPad`, `autocompleteMaxVisible`, `showHardwareCursor`, `hideThinkingBlock`, `quietStartup`, `collapseChangelog`, `enableSkillCommands`, `doubleEscapeAction`, `treeFilterMode`, `cacheWarming`, `httpIdleTimeoutMs`, `websocketConnectTimeoutMs`, `sessionShareDestination` | Harmless plain settings with reviewed enums/ranges (`sessionShareDestination`: `auto`, `gist`, or `radius`; default `auto`) and model-name/token checks for model selectors; `defaultProvider`/`enabledModels` are checked against providers left in `models.json`. |
| `skills` (array), `prompts`, `themes`, `sessionDir` | Host paths: unreviewed, ask/leave out. |
| `lastChangelogVersion`, `radiusIntroShown`, `extensionChangelogVersions`, `deviceId`, `trackingId` | pi's own state: dropped like codex's `[projects]`/`[notice]`. |

## `models.json`: providers, keys and headers

| Path | Handling |
|---|---|
| `providers.<id>.name`, chat model `id`, `name`, `input`, `cost`, `contextWindow`, `maxTokens`, `reasoning`, `thinkingLevelMap`, `promptCache`, `inputLimits` | Plain metadata with reviewed types/ranges; image and classifier model definitions are unreviewed. |
| `providers.<id>.baseUrl` | Endpoint: `https` with a plain DNS name, or the reviewed loopback/host-gateway forms; no userinfo/query/fragment; reviewed API paths. |
| `providers.<id>.apiKey` | Literal becomes an msb secret scoped to the provider host. For loopback/host-gateway, only an exact reviewed dummy literal may pass as plain text; real keys and `$NAME`/`${NAME}` references refuse. |
| Provider, chat-model and override `headers` | Only explicitly reviewed plain headers pass; other literals are header-scoped credentials for a known HTTPS host on port 443, otherwise refused. |
| `providers.<id>.api`, `authHeader` | Reviewed API ids; `authHeader: true` sends the key as `Authorization: Bearer`, so keep it with the key binding. |
| `modelOverrides`, `imageModelOverrides`, `classifierModelOverrides` | PR 3b admits only reviewed plain metadata. `compat`, nested routing objects (`openRouterRouting`, `vercelGatewayRouting`, `chatTemplateKwargs`, `chatTemplateArgs`), `samplingParams*`, image/classifier model definitions and per-model `baseUrl` are unreviewed. |
| `providers.<id>.oauth: "radius"`, unknown fields | Unreviewed/refused; `oauth: "radius"` changes the login flow. |
| Built-in provider id with off-host provider or model `baseUrl` | Always refuse, with or without `apiKey`: a stored login/environment credential takes precedence over the configured key. |
| `$schema` | Drop from every file through `DropState` before merging the unit. |

## `mcp.json`: servers running programs or holding credentials

| Path | Handling |
|---|---|
| `mcpServers.<name>.command`, `args`, `cwd` (stdio) | Runs a program: leave out or declare; never save. |
| `mcpServers.<name>.env` (stdio) | Same credential forms; hostless (no URL), so offer to leave the server out or declare it rather than inventing a host scope. |
| `mcpServers.<name>.url` (HTTP) | Reuse opencode2's endpoint rules; URL userinfo/query and unreviewed hosts/paths refuse or ask. |
| `mcpServers.<name>.headers` (HTTP) | Explicitly reviewed plain headers pass; other literals become `MCP_<SERVER>_TOKEN`/`_API_KEY` header-scoped secrets for the known HTTPS host on port 443, otherwise refuse. `Cookie`, `Set-Cookie`, `Proxy-Authorization`, `Host` are never copied. |
| `mcpServers.<name>.oauth` | Leave out the server if it has `clientSecret` or `authServerMetadataUrl`: the secret goes to the metadata-selected token endpoint, and the metadata URL is trusted as configured. |
| `mcpServers.<name>.auth.provider` | Always leave out: it sends a stored provider credential to `url`. |
| `mcpServers.<name>.{type, protocol, enabled, exposure, toolExposure, description, timeout}`, `autoEnableCodemode` | Plain reviewed fields; `enabled: false`/`exposure: hidden` restrict, `direct` exposes tools to the model. Unknown fields kept by pi are unreviewed. |

## What pi writes itself (source-verified, runtime **unverified**)

- `settings.json` through `SettingsManager` (merged modified fields, unknown keys preserved, JSON re-indented): state
  `lastChangelogVersion`, `radiusIntroShown`, `extensionChangelogVersions`, `deviceId`, `trackingId`; `/model` persists
  `defaultProvider`/`defaultModel` only through Ctrl+S (and may extend a non-empty `enabledModels` scope). Ordinary
  selection and cycling are session-only. `/thinking` persists through its save-as-default action; first login may
  persist a selected model. `/settings` and interactive toggles write theme, terminal/display/TUI/fullscreen,
  compaction/retry, warnings/notices, `defaultProjectTrust`, `treeFilterMode`, `doubleEscapeAction`,
  `enableSkillCommands`, `transport`, `sessionShareDestination`, `httpIdleTimeoutMs`, `cacheWarming`,
  `hideThinkingBlock`, `enableAnalytics`+`trackingId`; config selector/package manager write `packages`,
  `extensions`, `skills`, `prompts`, `themes` (global, or `.pi/settings.json` for `--local`). Legacy keys are migrated
  on the next save.
- `mcp.json`: `pi mcp add/remove` (global; `.pi/mcp.json` with `--local`) and `/mcp` changes `enabled`, `exposure`,
  `toolExposure` in the defining file; a trusted project gets a `.pi/mcp.json` override; a Radius login adds an MCP
  server when none uses that login. It keeps unrelated content and re-indents.
- `auth.json` by `/login`, `/logout`, `pi auth`; `mcp-auth.json` by MCP OAuth; `trust.json` by project trust;
  `models-store.json` by the refreshed provider-catalog cache (`FileModelsStore`).

## Policy shape and selection

- `ConfigUnit` ends with `Dir: ".pi/agent"`, all three config files, `Managed: "settings.json"`, `ProviderKey:
  "providers"`, and `CredentialStores: [".pi/agent/auth.json"]`. PR 1 starts with `settings.json`; PR 3a adds
  `models.json`, and PR 4 adds `mcp.json`. Keep explicit `ReadBackPaths`, `ConfigFileNames: ["settings.json"]`, and
  `ProvisionRules` excluding models/MCP from raw drop-in copy so only the strict seed carries those files.
- Use one row table, not file-aware dispatch: the file namespaces do not share pi settings, and `MergeUnit` refuses
  actual overlaps. Drop `$schema` from each member through `DropState` before merging. Cross-file checks use
  `UnitDocuments` for `defaultProvider`/`enabledModels` references to providers left out of `models.json`.
- Provider/MCP rules reuse codex/opencode2 helpers where they fit: endpoint predicates, header-scoped secret bindings,
  secret offer from host env, `StaticCredential` replacement with `${NAME}`, and refusal of `!command`/commands.
  Effects use the existing row-effect mechanism; value functions for `defaultProjectTrust`, `defaultTools`,
  `extensions`, `images.blockImages`, `enableAnalytics`, and effect rows for MCP exposure/running programs.
- Comparison: codex has one TOML file and rewrites a provider token to `env_key` (no write-back yet); opencode2 merges
  JSON/JSONC files and has reviewed plugin/MCP lists. Pi seeds all three files but `WriteBackPolicy.UnitFiles()` is
  `settings.json` only; report changed `models.json`/`mcp.json` separately as not saved, outside `WriteBack`.
- Import selection already exists on main (row parts, effects, import summary). #1461 is the step after import
  selection and after save selection. Network rules: none for pi; it has no host allow/deny setting (the proxy is
  refused). Save follows the [config transfer spec](../specs/onboarding/learn-mode/config-transfer.md): harmless and added restrictions preselected;
  new provider/model/reviewed remote MCP off by default; commands, packages, extensions, `httpProxy`, changed endpoint,
  removed restriction never saved. Changed `models.json`/`mcp.json` are reported as not saved without blocking a settings save.

## PR-sized TDD steps

Sizes are estimates (S < 200, M 200-500, L > 500 non-test lines). Each PR starts with tests; VM flows add a journey.

| # | Content | Size | Needs |
|---|---|---|---|
| 1 | pi settings-only `ConfigUnit` and row policy; `settings.json` seed with effects and state drop; register policy. Tests: profile/unit, each settings row, state drop, unknown keys, settings-only seed. | M | #1356 (done) |
| 2 | Transfer parser shares only pi's tokenizer with read-back; refuse `!`, unescape or refuse `$$`/`$!`, no short-value exception, unknown literal headers require a known HTTPS host on port 443. Tests: every reference/escape/command form, short unknown-header token, secret offers. | S-M | 1 |
| 3a | Custom-provider `models.json`: `baseUrl`, `api`, `apiKey`, `authHeader`, plain chat metadata, endpoint/secret rules, built-in off-host `baseUrl` refusal, `$schema` drop, provider-reference checks. Tests: provider and model reroute cases with/without `apiKey`, `$schema` dropped from all three files, docs Ollama shape, rollback. | M, safety review | 1, 2 |
| 3b | Header rules and the three override maps; keep `compat`, image/classifier model definitions and per-model `baseUrl` unreviewed. Tests: headers/port/host cases, each override map, unknown fields. | M, safety review | 3a |
| 4 | `mcp.json`: HTTP endpoint/header rules, stdio leave-out/declare, server-name/timeout/exposure; leave out servers with `oauth.clientSecret`, `oauth.authServerMetadataUrl`, or `auth.provider`. Tests: header and URL cases, stdio, excluded OAuth/auth-provider servers. | M | 3a, 3b |
| 5 | `strict-pi-seed` journey and docs: approved local dummy key, remote `${TOKEN}` header/env, one MCP server, one package/command/proxy and `apiKeys` left out, state dropped; assert keybindings are not copied when host provisioning is off. Verify placeholder and header substitution in the VM. Update `docs/configuration/agent.md`, `docs/learn-your-setup.md`, `specs/onboarding/learn-mode/config-transfer.md`, harness evidence guide and changelog. | S-M | 3a, 3b, 4 |
| 6 | pi `WriteBackPolicy.UnitFiles()` is `settings.json` only; save reviewed settings and report changed `models.json`/`mcp.json` separately as not saved. Report the other files with a separate pi report; the codex `seedOnlyPolicy` path no longer exists. Tests: save rules, state, fixed command/proxy, unknown settings, and both other files changed in one session without blocking the settings save. | M, safety review | save-selection PRs 8 and 9 |
| 7 | Save journey: persist `defaultModel` with Ctrl+S or first login, plus theme/unknown setting; plain `/model` selection and cycling do not persist. Change `models.json`/`mcp.json` and report not saved; decline writes nothing. | S-M | 6 |

PR 1 registers the policy, which switches pi from heuristic to strict for users of the opt-in switch; until PRs 3a and 4
land, `models.json` and `mcp.json` remain untransferred, while unreviewed settings start to refuse.

## Maintainer decisions

1. **Dummy keys for local models.** Exact reviewed literals only (pi's documented Ollama example uses `ollama`), for
   loopback/host-gateway endpoints only, copied as plain text and never made an msb secret. Real keys and
   `$NAME`/`${NAME}` references on those endpoints refuse. `localhost` is the VM, not the host.
2. **Built-in provider proxying.** Not supported: an off-host `baseUrl` on a built-in id refuses and suggests a new
   provider id.
3. **Order.** pi follows the strict-default flip (#1227), as the readiness plan says.

## To verify with a run before writing rows or the journey

- Which keys pi 1.12.0 writes to `settings.json` on first start, `/model`, `/settings` and config selection (the
  source setters are known; the actual first-start/VM files were not run).
- Whether pi rewrites `mcp.json` or `models.json` by itself, and what reprovisioning does to an in-VM `pi mcp add` or
  `/mcp` change.
- `${NAME}`/`$NAME` resolution to the msb placeholder and substitution in `Authorization`/`x-api-key` headers and API
  keys in a VM.
- Project trust in `/workspace` with the default `ask` and with an imported `always`, including project `.pi/settings.json`
  and `.pi/mcp.json`.
- The reviewed `api` values and `authHeader` behaviour against the actual installed pi 1.12.0 build.
