---
description: 'First-impression plan for pi strict config transfer (#1461): verified pi 1.12.0 facts, smallest useful first import, later PR cut, example screens, files/settings, programs and consent, security risks, tests/journeys, and open decisions.'
read_if: 'Working on #1461 or pi strict transfer: first increment, settings.json, models.json, mcp.json, credentials, write-back, or pi journeys.'
---

# Strict config transfer for pi, first impression first (#1461)

Issue #1461's acceptance is a short plan and a documented typical pi config that imports and saves under the strict
switch, covered by a journey. This plan makes the first **"Learn from my host setup"** import good on its own, then adds
the remaining pieces as small PRs. It revises the PR cut in
[the 2026-12-29 plan](2026-12-29-pi-strict-transfer.md); that plan's detailed later-row inventory remains the reference.

## Basis and verification

Read: #1461 and linked #1356, #1458, #1459, #1227, #1405, #249, #1499;
[config transfer](../specs/onboarding/learn-mode/config-transfer.md),
[home read-back](../specs/onboarding/learn-mode/home-read-back.md),
[secret offer](../specs/onboarding/learn-mode/secret-offer.md), [onboarding](../specs/onboarding/onboarding.md),
[per-setting selection](2026-12-26-per-setting-selection.md), and the transfer/analyser code on `main`.

pi claims below were checked against the published npm packages
`@earendil-works/pi-coding-agent@1.12.0`, `@earendil-works/pi-mcp@1.12.0`, and
`@earendil-works/pi-ai@1.12.0` (npm `latest` was 1.12.0 on 2026-12-31). No pi binary was installed and no VM was run
for this plan; **unverified** marks what needs a run.

### Verified against pi 1.12.0 source

- **Files under `~/.pi/agent/`** (`docs/configuration.md`): `settings.json`, `models.json`, `mcp.json`, `auth.json`,
  `keybindings.json`, instruction files, `extensions/`, `skills/`, `prompts/`, `themes/`. Runtime state:
  `trust.json` (`dist/core/trust-manager.js`, `docs/security.md`), `mcp-auth.json` (`docs/mcp.md`),
  `models-store.json` (`dist/core/models-store.js`), `sessions/`. Project files are `.pi/settings.json`,
  `.pi/mcp.json`, `.pi/{extensions,skills,prompts,themes}`.
- **`settings.json`** is strict JSON after BOM stripping (`stripBom` + `JSON.parse` in
  `dist/core/settings-manager.js`), with an open root (`additionalProperties: true` in `schemas/settings.schema.json`).
  The shared JSON-family transfer parser (`hujson`) also accepts comments and trailing commas and writes clean JSON;
  that is more permissive than pi's loader for `settings.json`/`mcp.json` and matches `models.json`'s comment support.
  `SettingsManager.migrateSettings` migrates `queueMode`, `websockets`, `showCacheMissNotices`, object `skills`, and
  `retry.maxDelayMs` on load. `persistScopedSettings` merges only modified fields and re-indents, so unknown keys are
  preserved; a later save also writes the migrated form of legacy keys.
- **`models.json`** accepts JSON with comments and a BOM (`stripJsonComments(stripBom(...))`,
  `dist/core/model-config.js`) and validates a schema whose root requires `providers`
  (`schemas/models.schema.json`). Provider fields include `baseUrl`, `api`, `apiKey`, `headers`, `authHeader`,
  `compat`, `models`, and the three override maps; chat models have `id`, `name`, `input`, `cost`, `contextWindow`,
  `maxTokens`, `reasoning`, `samplingParams*`, `compat`; image and classifier models exist too
  (`docs/models-configuration.md`, added in 1.11.0 per `CHANGELOG.md`).
- **`mcp.json`** is strict JSON with optional `$schema` and `autoEnableCodemode`, plus `mcpServers` (`docs/mcp.md`,
  `dist/core/mcp-config-schema.js`). Servers are stdio (`command`, `args`, `env`, `cwd`) or HTTP (`url`, `headers`,
  `oauth`, `auth`, `type` http/streamable-http), with `enabled`, `exposure`, `toolExposure`, `description`, `timeout`,
  `protocol`. Unknown fields are kept at load time (`docs/mcp.md`, `dist/core/mcp-config-schema.js` comment). A project
  entry replaces the user entry of the same name; an entry without command/url/type overrides only enabled/exposure.
- **`auth.json`** is a login store, never transferred: `api_key` entries hold `key` and optional `env`, `oauth` entries
  hold `access`, `refresh`, `expires` (`dist/core/auth-storage.js`; `docs/providers.md`). `/login` writes it;
  `migrations.js` moves legacy `settings.json` `apiKeys` into it and deletes `apiKeys` when `auth.json` is absent.
- **Config-value grammar** (`dist/core/resolve-config-value.js`): a leading `!` runs the rest as a shell command;
  `$NAME` and `${NAME}` interpolate; `$$` and `$!` produce literal `$` and `!`; a bare name is a literal. Used for
  `apiKey` and headers (`docs/models.md`). `auth.json` passes `credential.env` as an env overlay for its key
  (`auth-storage.js`).
- **Project trust** (`docs/security.md`, `dist/core/project-trust.js`, `dist/core/trust-manager.js`): project
  `.pi/settings.json` and `.pi/mcp.json` load only after trust; saved decisions live in `~/.pi/agent/trust.json`;
  `defaultProjectTrust` defaults to `ask` and may be `always` or `never`; `.pi` project entries override user entries
  (`docs/configuration.md`, `docs/mcp.md`). Context files load regardless of project trust.
- **pi's own runtime writes**: `SettingsManager` writes state and changed settings
  (`lastChangelogVersion` is recorded on a fresh interactive start, `interactive-mode.js getChangelogForDisplay`);
  `pi mcp add/remove` and `/mcp` change `mcp.json` (`docs/mcp.md`); `/login`, `/logout`, `pi auth` write `auth.json`;
  `models-store.json` is the refreshed catalog cache. `/model` and `/thinking` persist defaults only through their
  save-default action (`docs/models.md`); ordinary selection is session-only.
- **First-time analytics dialog** (`dist/cli/startup-ui.js`, `first-time-setup.js`): runs only for the official package
  with `PI_EXPERIMENTAL=1`, default agent dir, and no `settings.json`. It is not triggered by a normal seeded
  `settings.json`; **unverified** in a VM.
- **Built-in providers** are the ids in `@earendil-works/pi-ai@1.12.0` `dist/providers/all.js` (`getBuiltinProviders()`
  and `builtinProviders()`, including `anthropic`, `openai`, `openai-codex`, `google`, `openrouter`, `azure`,
  `amazon-bedrock`, `radius`, `opencode`, `zai`, `xiaomi` and the token-plan variants; `google-ai-ultra` is exported
  separately because it needs its own client). This list is moving upstream; pin it with the policy version.
- **Programs that pi runs from config**: `packages` (npm/git/local sources; installed/loaded at startup,
  `docs/packages.md`), foreign `extensions` (TypeScript modules inside the pi process, `docs/extensions.md`),
  `externalEditor`, `shellPath`, `shellCommandPrefix`, `npmCommand`, `selfUpdateCommand` (`docs/settings.md`),
  MCP stdio `command`/`args` (`docs/mcp.md`), and any `!command` value. `extensions` entries `+builtin:<name>`,
  `-builtin:<name>`, `-<path>`, `!pattern` only load/disable pi's own code or restrict.
- **State keys**: `lastChangelogVersion`, `radiusIntroShown` (the 1.10.0 changelog says the intro no longer plays on
  startup), `extensionChangelogVersions`, `deviceId`, `trackingId` (`settings.schema.json`; the analytics dialog text
  says a tracking identifier is stored in `settings.json`).

### Unverified until a run

- The exact pi TUI flow after a seeded `settings.json` with no `auth.json` (login prompt, `/model` availability, and
  whether `/settings` or Ctrl+S writes the expected keys).
- Whether `${NAME}`/`$NAME` in `models.json`/`mcp.json` reaches the msb secret placeholder in the header or API key the
  provider/MCP client actually sends, including `Authorization` and `x-api-key`.
- Whether pi rewrites `models.json` or `mcp.json` by itself beyond `/mcp`/`pi mcp add/remove`, and what reprovisioning
  does to an in-VM edit.
- Project trust in `/workspace` with default `ask` and with an imported `trust` setting.
- Any pi 1.12.0 behavior that only a live binary or VM can show.

## First impression: what the user sees

The existing first-run menu is unchanged; "Learn from my host setup" is recommended when host config or instruction
files exist. The copy-off gate (#1525) still turns `provision-host-config` off first. Login credentials are not copied;
a user with only `~/.pi/agent/auth.json` still signs in inside the sandbox, as the docs already say.

For the first increment, a host `~/.pi/agent/settings.json` with preferences, a built-in-provider default model and a
few program/security keys produces one summary, one state report, and nothing written outside the per-slug scope:

```text
Import `/home/you/.pi/agent/settings.json` into the sandbox?

Take over:
    1  images.blockImages   true                                  restricts the agent
       harmless: 2 defaultProvider, 3 defaultModel, 4 defaultThinkingLevel, 5 defaultTools, 6 theme, 7 compaction.enabled

Leave out:
       packages             npm:@example/pi-tools@1.0.0           cannot be taken over: runs a program; install it in the sandbox
       httpProxy            http://proxy.example:8080             cannot be taken over: sends model requests and keys through a proxy
       apiKeys              legacy provider keys                 cannot be taken over: store keys as secrets, not in settings

You decide:
    8  experimentalFlags    true or false, line 14               not reviewed

  a) Accept (default) - as listed; 8 asked next
  c) Change - enter the numbers to switch
  v) Show values - unreviewed ones may contain a password or token
  n) Import nothing - leave the config on your host
```

After acceptance the report names what stayed behind:

```text
first-run setup: left out packages of your host config; it is not part of the import
first-run setup: left out httpProxy of your host config; it is not part of the import
first-run setup: left out what pi recorded about its own use on your host: lastChangelogVersion, radiusIntroShown, deviceId
```

After the models and MCP PRs, the same flow adds the file's provider and MCP entries. The first impression there is that
a model endpoint and key are usable without a plaintext key in the VM, and an unreviewed server or command is named
instead of silently ignored:

```text
Import `~/.pi/agent/settings.json`, `~/.pi/agent/models.json` and `~/.pi/agent/mcp.json` into the sandbox?

Take over:
    1  providers.corp.baseUrl https://llm.example.com/v1          harmless (unreviewed endpoint warning)
    2  providers.corp.apiKey  stored as a secret for llm.example.com
    3  mcpServers.docs        url https://mcp.example.com/mcp     harmless
```

A typical config with only the reviewed settings needs a single Enter at the summary. A value with a secret is never
printed; a missing env reference gets the existing secret-offer prompt (variable, host, header, never value). A restored
managed copy is kept and named, as for the other harnesses.

The first increment registers a strict policy for pi. On `main`, an agent with a strict policy but no write-back policy
would otherwise fall through to the heuristic after-run writer (`analyser.ManagedConfigFindings` checks
`WriteBackPolicyFor`). The first increment must keep the strict no-heuristic rule: either reinstate the seed-only
"Not saved" report for a policy without `WriteBackPolicy` (recommended) or implement a minimal no-save write-back
policy. Sessions that change pi config before the save PR say the change stays in the home volume and where to set it
instead; no heuristic copy occurs.

## Files, settings, and effects

### First increment (PR 1): `settings.json` only

The unit in PR 1 is `.pi/agent/settings.json`, the managed file (with `.pi/agent/auth.json` as the credential store);
`models.json` and `mcp.json` join the unit in PRs 3 and 4. `ReadBackPaths` stays as on `main` (all four files, with
`auth.json` a credential store). `ProvisionRules` keeps raw drop-in copy unchanged (no `models.json`, `mcp.json`,
`auth.json`; existing extension/skill/prompt/theme rules stay as they are).

Rows are one row table with effects, as in the other harnesses:

| Group | Keys | Effect / handling |
|---|---|---|
| State (dropped before the walk) | `lastChangelogVersion`, `radiusIntroShown`, `extensionChangelogVersions`, `deviceId`, `trackingId` | Removed and reported in the `DroppedState` line. |
| Harmless preferences | `$schema` (pi settings schema URL only), `theme`, `quietStartup`, `tuiMode`, `fullscreenExitOutput`, `fullscreenScrollbar`, `fullscreenCopyOnSelect`, `fullscreenWheelScrollLines`, `editorPaddingX`, `outputPad`, `autocompleteMaxVisible`, `showHardwareCursor`, `hideThinkingBlock`, `collapseChangelog`, `enableSkillCommands`, `treeFilterMode`, `doubleEscapeAction`, `steeringMode`, `followUpMode`, `sessionShareDestination`, `transport`, `httpIdleTimeoutMs`, `websocketConnectTimeoutMs`, `cacheWarming`, `compaction.*`, `branchSummary.*`, `retry.*` reviewed values, `terminal.*`, `markdown.*`, `images.autoResize`, `notices.*`, `warnings.*`, `codemode.*`, `thinkingBudgets.*`, `enableAnalytics: false` | Preselected; reviewed enum/range domains; unknown words stay unreviewed (`unknownWordEffect`), wrong type refuses. |
| Model selectors | `defaultProvider`, `defaultModel`, `enabledModels`, `defaultThinkingLevel`, `modelThinkingLevels` | Harmless. In PR 1, `defaultProvider` must be a pinned built-in pi-ai 1.12.0 id; a provider declared only in `models.json` is left out with a note until PR 3a. Model names must pass the model-name check (no token-shaped value). |
| Restrictions | `images.blockImages: true`, `defaultProjectTrust: never`, `defaultTools` with `-name`/`!` removals, `extensions` with `-builtin:<name>`/`-<path>`/`!pattern` | Preselected with `restricts the agent`; leaving one out warns that the restriction is missing. |
| Loosens | `defaultProjectTrust: always` (project extensions/packages load without asking), `enableAnalytics: true` | `loosens`, left out by default with reason. `defaultProjectTrust: ask` is the harmless default. |
| Tools and extensions | `defaultTools` built-in names (`read`, `bash`, `edit`, `write`, `grep`, `find`, `ls`, `powershell`, `codemode`, `tool_search`), `+builtin:<name>` | Harmless. Unknown tool names and foreign extension paths are unreviewed or fixed left out. |
| Runs a program / loads code | `packages` (each entry its own part), `extensions` foreign paths/plain entries, `externalEditor`, `shellPath`, `shellCommandPrefix`, `npmCommand`, `selfUpdateCommand` | Fixed left out/refused, never preselected or saved; PR 1 does not offer switch-on. The summary names the reason (install in the sandbox or use project config); a later optional PR can use the existing program-switch consent if needed. |
| Refused / fixed left out | `httpProxy` (redirects provider traffic and keys, may carry proxy credentials), `apiKeys` (legacy keys migrate to `auth.json`), `sessionDir`, `skills` array, `prompts`, `themes` (host paths; instruction seed already handles standard trees) | Listed without a number under Leave out with a specific reason; `apiKeys` is never copied as plaintext. |
| Legacy / unreviewed | `queueMode`, `websockets`, `showCacheMissNotices`, `retry.maxDelayMs`, object `skills`, any key without a row | Unreviewed: `You decide` with warning and value withheld where it may be a credential; never preselected. |

### Later PRs

- **PR 3a — `models.json` custom provider core.** Add `.pi/agent/models.json` to the unit (managed stays
  `settings.json`; `ProviderKey: "providers"`, credential store `.pi/agent/auth.json`). `HostFiles` must enumerate the
  strict unit members that the drop-in `ProvisionRules` intentionally exclude (`models.json` here, `mcp.json` in
  PR 4); a test pins that raw `provision-host-config: true` still does not copy them. Drop `$schema` from every
  member before merging (`DropState`). Rows: provider id (plain grammar), `name`, `baseUrl`, `api`, `apiKey`,
  `authHeader`, chat model `id`/`name`/`input`/`cost`/`contextWindow`/`maxTokens`/`reasoning`/`thinkingLevelMap`/
  `promptCache`/`inputLimits`; `modelOverrides` only if PR 3b is included early. `baseUrl`: `https` with a plain DNS
  name, or `http`/`https` on a loopback host or `host.microsandbox.internal`, no userinfo/query/fragment; reviewed
  paths preselected, other paths unreviewed endpoints asked at every import with the host named (existing
  `unreviewedEndpoint` mechanism). A literal `apiKey` becomes a host-scoped msb secret (or `${NAME}` reference with
  the existing secret offer); local loopback/host-gateway endpoints accept only an exact reviewed dummy literal
  (`ollama` style, plain text, no secret), never a real key or env reference. A built-in provider id with an off-host
  `baseUrl` is refused (stored login/env credentials take precedence); suggest a new provider id. Ports other than 443
  refuse a credential (`credential-endpoint-port`), as the runtime substitutes only on 443. `defaultProvider` and
  `enabledModels` in `settings.json` now also accept providers imported in `models.json`; a model selector whose
  provider is not built-in and is not imported is left out with the provider named.
- **PR 3b — model headers and plain overrides.** Provider/model/override `headers`: only explicitly reviewed plain
  headers pass; every other literal header is a credential binding scoped to a known `https` host on port 443 (or
  refused); no read-back short-value heuristic. `modelOverrides`/`imageModelOverrides`/`classifierModelOverrides`
  admit only reviewed plain metadata; keep `compat`, routing objects (`openRouterRouting`, `vercelGatewayRouting`,
  `chatTemplateKwargs`, `chatTemplateArgs`), `samplingParams*`, image/classifier model definitions, and per-model
  `baseUrl` unreviewed/refused. `oauth: "radius"` is left out.
- **PR 4 — `mcp.json` remote HTTP.** Add `.pi/agent/mcp.json` to the unit. Reviewed server fields: `type`
  (`http`/`streamable-http`/absent), `url`, `headers`, `enabled`, `exposure`, `toolExposure`, `description`,
  `timeout`, `protocol`; server name grammar `^[A-Za-z0-9_-]+$`. URL rules reuse PR 3a (HTTPS, no userinfo/query;
  local/loopback forms as reviewed); HTTP header literals become header-scoped secrets
  (e.g. `MCP_<SERVER>_TOKEN`/`_API_KEY`, `header_fields`), `${NAME}` references use the secret offer; `Cookie`,
  `Set-Cookie`, `Proxy-Authorization`, `Host` are never copied; unsupported header shapes refuse. A server with
  `oauth.clientSecret`, `oauth.authServerMetadataUrl`, or `auth.provider` is left out (the secret goes to a
  metadata-selected or provider-credential endpoint). A plain remote server with only `url` imports; the user signs in
  inside the sandbox, `mcp-auth.json` never travels. Stdio servers (`command`/`args`/`cwd`/`env`) are fixed left out
  in this PR with the `runs a program` reason. `$schema` drops.
- **PR 5 — save (`WriteBackPolicy`) for `settings.json`.** Add `WriteBackPolicy` with `UnitFiles` limited to
  `settings.json` (changed `models.json`/`mcp.json` are reported separately as not saved, never blocking a settings
  save). State is dropped from baseline and candidate; reviewed harmless settings and added restrictions are
  preselected; `defaultTools` additions, a `defaultProvider` change to a provider the baseline lacks, and a removed
  restriction need consent or refuse per the [save rules](../specs/onboarding/learn-mode/config-transfer.md);
  `defaultProjectTrust`, `enableAnalytics`, `httpProxy`, `packages`, extensions and shell settings are never saved;
  commands/proxies are named and left out; an unreviewed change is its own asked line, never `Save all`. Use the
  existing save-selection writer/validator and the strict baseline lock.

Never transferred at any step: `auth.json`, `mcp-auth.json`, `trust.json`, `models-store.json`, `sessions/`, the
`extensions/` code directory, `keybindings.json` (existing drop-in only), and `models.json`/`mcp.json` write-back.
The instruction seed (`AGENTS.md`, `CLAUDE.md`, `SYSTEM.md`, `APPEND_SYSTEM.md`, `prompts/`, `skills/`, existing
allowlist) stays separate; the strict/instruction seed omits `extensions/` code (the opt-in raw drop-in keeps its
current rules). pi has no hook mechanism analogous to claude-code/codex hooks (#1404 does not apply).

## Programs and consent

No host-configured program executes before the user's explicit consent. In PR 1 the summary marks `packages` and
foreign `extensions` as `runs a program` and leaves them out; taking them over is refused in this increment (a later
PR could offer the existing switch-on consent with a warning). `shellPath`, `shellCommandPrefix`, `npmCommand`,
`selfUpdateCommand` and `externalEditor` are fixed left out. In PR 4 stdio MCP servers are fixed left out; remote
HTTP servers need no program consent, and header/env secrets are stored as scoped secrets (shown in the summary) or,
for an undeclared env reference, created through the existing secret offer. Every `!command` in
`models.json`/`mcp.json` is refused before parsing/transfer; `auth.json` commands
are never read. `httpProxy` is refused because it routes model traffic and keys; it is not imported. Where a reviewed
program is later allowed by the existing import summary, it is never preselected, never part of Accept, and the footer
says it runs in the sandbox with access to `/workspace` and the sandbox's secrets.

## Security risks and mitigations

- **Credentials in pi files**: `models.json` `apiKey`/headers, `mcp.json` headers/env/oauth secret, `auth.json` keys.
  Mitigation: `auth.json` never copied; `!` commands refused; literal credentials become env secrets or refuse; header
  tokens become header-scoped secrets; `apiKeys` legacy key refused; screened values and residue checks apply to
  instructions/skills as on `main`.
- **Endpoint redirection**: an imported `baseUrl`/`url` decides where prompts and keys go; `httpProxy` redirects
  everything; built-in provider ids carry stored login precedence. Mitigation: reviewed endpoint rules, unreviewed
  endpoint opt-in with host shown, off-host built-in refusal, `httpProxy` refused, no plaintext HTTP credential except
  loopback/host gateway where no secret is substituted.
- **Program execution**: packages/extensions load code inside pi; shell settings and MCP stdio run programs; MCP
  `auth.provider`/`authServerMetadataUrl` can send stored credentials to an endpoint. Mitigation: left out/refused in
  the early PRs, explicit consent only if a later PR admits a program, never saved by write-back.
- **pi's own config mutations**: pi writes state keys, migrates legacy keys, `/mcp` changes JSON, and `/login` writes
  `auth.json`. Mitigation: drop state before merge and baseline; leave legacy keys unreviewed; never copy login stores;
  write-back compares the launcher-provisioned effect and reports not-saved members.
- **Project trust**: an imported `defaultProjectTrust: always` would load `.pi` extensions/packages from the workspace
  without asking. Mitigation: `always` loosens and is left out; `never` restricts and is taken over; `ask` is default;
  write-back fixes trust/restriction values and refuses widening/removal.
- **Local model servers**: host `localhost` is the VM's loopback, not the host's; `host.microsandbox.internal` needs
  the `host` network profile. Mitigation: do not silently rewrite; leave host-loopback base URLs out with a note,
  accept host-gateway URLs only as reviewed endpoints, allow only exact dummy literals there.
- **Write-back (prompt-injected session)**: a session could add packages, proxy, commands, or change endpoints/keys.
  Mitigation: fixed rows refuse changes; dangerous settings are never saved/reported; existing selection, baseline
  lock, `WriteBackResult.CheckSaved`, refusal, no heuristic fallback.

## Tests and journeys

- **Transfer unit/policy tests** (`internal/sandbox/transfer/pi_policy_test.go` plus parser/flow tests):
  every settings row's effect/advice, state drop, unreviewed/unknown, refused keys, model-selector built-in/custom
  cases, `$schema` drop, legacy keys, model provider/endpoint/header/port/local cases, `!`/`$`/`${}`/`$$`/`$!`/mixed
  values, secret offers and collisions, unit merge with no overlap and `$schema` dropped, write-back fixed/selected/
  refused/not-saved cases, rollback and undeclared references. Use go-cmp for structural diffs and the existing
  table/fixture style; no coverage/mutation-named test files.
- **Config profile/unit tests** (`internal/agent/pi_test.go`, `config_unit_test.go`): `ConfigUnit` agrees with
  `ReadBackPaths`, managed path, `ConfigFileNames`, and the pinned provision rules at each PR; PR 1 updates the test
  that currently asserts pi declares no unit.
- **First-run/CLI tests**: `internal/firstrun` seed flow for a pi typical config (summary, leave-out, dropped state,
  existing managed copy); `cmd/agents-sandbox` prompt/import-summary tests for the example screens; documented config
  fixtures under `internal/firstrun/testdata/documented/pi/` for settings, Ollama-style local provider, custom
  endpoint with key, remote MCP, and a program/proxy config, run through `documented_configs_flow_test`.
- **Journeys** (`test/msb/journeys`):
  - `strict-pi-seed` (pi, `LearnMode`, `host` network) added in PR 1: host `settings.json` with reviewed settings and
    state/left-out keys; choose "Learn from my host setup", answer the copy gate and summary; assert the per-slug
    `pi/settings.json` holds the imported settings, state is absent, packages/httpProxy are absent, and pi reaches the
    stub (stub `models.json` supplied through `home:` until PR 3a). PR 3a/4 extend it with imported `models.json` and
    `mcp.json`, a `${VAR}` header/env reference and secret offer, and the assertion that neither the scope nor the VM
    holds the raw value. Add a local Ollama-style dummy-key case and a stdio/proxy left-out case.
  - `strict-pi-save` in PR 5: run `--learn`, change a reviewed setting (prefer pi's real `/settings` or Ctrl+S
    `/thinking`/`/model` if the run confirms it writes `settings.json`; otherwise change the managed file in the guest
    and say so in the journey), choose Review and save, assert the selected setting is written, an unchosen/unreviewed
    and a changed `models.json`/`mcp.json` are not, a decline writes nothing, then reset the home volume and assert
    the saved setting survives. Register both in `JOURNEYS.md` and the learn journey spec.
- **Docs per PR**: add pi rows to `docs/learn-your-setup.md`, `docs/learn-mode-flows.md`, `docs/configuration/agent.md`,
  the config-transfer and home-read-back specs, refresh the pi row in
  [harness config evidence](../guides/harness-config-schema-evidence.md) (still says models/MCP excluded from
  read-back), add `pi` to `versions/versions.go` ("1.12.0"), and add a `changelog.d/<PR>.<type>.md` fragment.

## PR cut (rough sizes: S <200, M 200–500 non-test lines; each includes tests and docs)

| PR | Content | Size / risk |
|---|---|---|
| 1 | `settings.json` strict unit + row table + state drop + built-in provider selector allowlist; register `pi`; seed-only "Not saved" reporting with no heuristic fallback; `strict-pi-seed` (settings-only) and typical fixtures. | M, low (no credential path) |
| 2 | Shared pi config-value tokenizer with read-back (only the grammar, not read-back heuristics); refuse leading `!`; `$$`/`$!` unescape-or-refuse; tests. | S–M, medium |
| 3a | `models.json` custom provider core + model-selector cross-file checks + literal key secret / reference offer / local dummy literal / endpoint+port rules; `HostFiles` strict unit discovery without drop-in copy; extend journey. | M, safety review |
| 3b | `models.json` reviewed header tables and plain override maps; keep compat/routing/sampling/image/classifier/per-model URL/oauth radius out. | M, safety review |
| 4 | `mcp.json` remote HTTP servers, header credentials + secret offer, OAuth/metadata/auth-provider servers and stdio left out; extend journey. | M, safety review |
| 5 | `settings.json` write-back/save selection, state drop, fixed security/commands, report changed `models.json`/`mcp.json` as not saved; `strict-pi-save`. | M, safety review |

PR 1+3a+4+5 deliver the issue's typical seed and save journey; PR 3b is separable and can land after 3a if the
documented typical fixture has no headers/overrides. No separate large docs PR: each PR updates its docs and
changelog.

## What to leave out

- `auth.json`, `mcp-auth.json`, `trust.json`, `models-store.json`, `sessions/`, `extensions/` code, `keybindings.json`.
- Login transfer or login placeholder rewriting; pi sign-ins stay in the sandbox and exposed-key handling stays as it
  is on `main`.
- Host-configured code on import: `packages`, foreign extension paths, shell settings, `externalEditor`, stdio MCP
  servers, all `!command` values; these are left out or refused, not silently copied.
- `httpProxy`, `apiKeys`, legacy settings keys, `sessionDir`/skill/prompt/theme host paths.
- Model image/classifier entries, provider/model `compat`, routing objects, `samplingParams*`, per-model `baseUrl`,
  `oauth: "radius"`, MCP `oauth.clientSecret`/`authServerMetadataUrl`/`auth.provider`, and `models.json`/`mcp.json`
  write-back.
- Network profile translation for pi (pi has no reviewed host allow/deny setting; `httpProxy` is refused); no rewrite
  of host loopback endpoints; no host file edits.

## Open decisions for the maintainer (with recommendation)

1. **First increment cut.** Settings-only first vs settings+models together.
   **Recommend settings-only (PR 1):** no credential path, small, proves the menu → summary → report → journey; custom
   provider users are covered by PR 3a next. A user whose only host config is `models.json` will not see the host-seed
   offer until PR 3a because `HostFiles` only knows unit files; state that in PR 1 docs if we keep this cut.
2. **Model selectors in PR 1.** Built-in-only with a pinned pi-ai provider list (recommended) vs accept any plain
   provider name vs leave selectors out entirely. **Recommend the pinned built-in list and leave out custom-provider
   names with a clear note until PR 3a**; this prevents a broken default provider in the first import without
   importing credentials.
3. **No-heuristic fallback while pi has no write-back.** Reinstate the seed-only "Not saved" report in the analyser
   for any strict policy without `WriteBackPolicy` (recommended) vs implement a minimal no-save `WriteBackPolicy` in
   PR 1 vs accept heuristic write-back until PR 5. **Recommend the seed-only report**; accepting the heuristic would
   copy an unreviewed pi config back after a session under the strict switch.
4. **Host loopback endpoints.** Silently rewrite `localhost` to `host.microsandbox.internal` vs leave out/ask vs
   import literally. **Recommend no rewrite; leave host-loopback `baseUrl`/`url` out with a note that VM localhost is
   the VM and host gateway needs `network.profile: [public, host]`**, while accepting an explicit
   `http://host.microsandbox.internal:<port>` only as a reviewed/opt-in endpoint. Never substitute secrets on the host
   gateway route.
5. **Local dummy keys.** **Recommend exact reviewed literals only** (pi's documented `ollama` example, extended only
   with a source reference) for loopback/host-gateway endpoints, copied as plain text; real keys and `$NAME`/`${NAME}`
   references on local endpoints refuse.
6. **Built-in provider `baseUrl`.** **Recommend refuse any off-host `baseUrl` on a built-in id** (stored login/env
   credentials take precedence over a configured key), with a suggestion to use a new provider id; a same-host URL
   keeps the built-in default reviewed. This leaves regional docs examples such as `us.openrouter.ai` to a custom id
   until a later review.
7. **Programs on import.** **Recommend fixed left out/refused for `packages`, foreign `extensions`, shell settings,
   `externalEditor`, and stdio MCP in this plan**; users add them inside the sandbox or in project config. If the team
   wants the #1458 program-switch consent here, add it as its own later PR with a Dockerfile/program-missing check,
   not in PR 1.
8. **MCP OAuth/server shape.** **Recommend import plain remote HTTP servers (url plus reviewed fields), leave out any
   server with `oauth.clientSecret`, `oauth.authServerMetadataUrl`, `auth.provider`, or stdio command**, and let the
   user sign in inside the sandbox; `mcp-auth.json` never travels.
9. **Save consent for model/provider changes.** **Recommend saving harmless preferences and added restrictions
   preselected; ask individually when `defaultProvider` changes to a provider the baseline lacks, when a new model
   target/provider is introduced, or when an unreviewed setting is chosen; refuse removal of a restriction and changes
   to `defaultProjectTrust`/`enableAnalytics` that widen.** Keep `models.json`/`mcp.json` changes reported as not
   saved until a later write-back PR.
