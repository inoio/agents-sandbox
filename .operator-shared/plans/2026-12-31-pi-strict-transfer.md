---
description: 'Plan for pi strict config transfer (#1461): verified pi 1.12.0 facts, settings-first PR, models.json, mcp.json, tokenizer, write-back, tests and decisions.'
read_if: 'Working on #1461 or pi strict transfer: pi settings.json rows, models.json/mcp.json, config-value grammar, built-in provider allowlist, local endpoints, write-back, strict-pi journeys.'
---

# Strict config transfer for pi, first impression first (#1461)

Issue #1461's acceptance is a short plan and a documented typical pi config that imports and saves under the strict
switch, covered by a journey. This plan makes the first **"Learn from my host setup"** import good on its own, then
adds the remaining pieces as small PRs. It supersedes the earlier pi strict-transfer plan and keeps its verified pi
claims. PR 1 is `settings.json` only; PR 2 goes straight to `models.json` (no recognition-only interim PR).

## Basis and verification

Read: #1461 and linked #1356, #1458, #1459, #1227, #1405, #249, #1499;
[config transfer](../specs/onboarding/learn-mode/config-transfer.md),
[home read-back](../specs/onboarding/learn-mode/home-read-back.md),
[secret offer](../specs/onboarding/learn-mode/secret-offer.md), [onboarding](../specs/onboarding/onboarding.md),
[per-setting selection](2026-12-26-per-setting-selection.md), and the transfer/analyser code on `main`.
#1356 header classification landed (#1463, #1469); read-back already classifies pi's `models.json`/`mcp.json` headers.
The transfer-side tokenizer and thin header rules use the tokenizer but not read-back's credential
heuristics.

pi claims below were checked against the published npm packages
`@earendil-works/pi-coding-agent@1.12.0`, `@earendil-works/pi-mcp@1.12.0`, and `@earendil-works/pi-ai@1.12.0`
(npm `latest` was 1.12.0 on 2026-12-31). No pi binary was installed and no VM was run for this plan; **unverified**
marks what needs a run. Before writing any reviewed enum/range row, read `schemas/settings.schema.json` from the pinned
`@earendil-works/pi-coding-agent@1.12.0` package rather than relying on docs.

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
  (`docs/models-configuration.md`, added in 1.11.0 per `CHANGELOG.md`). A `modelOverrides` entry carries the metadata
  names and `compat` of a chat model alone — no `baseUrl` and no `api` (read from `schemas/models.schema.json`), so an
  override moves no endpoint and `baseUrl` under one fixes out.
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
  (`auth-storage.js`). The launcher writes `${NAME}` through `envsecret.PlaceholderFor`; whether that placeholder
  reaches an upstream request in a VM is **unverified**. A mixed literal/reference value with a literal token piece
  stays refused.
- **Project trust** (`docs/security.md`, `dist/core/project-trust.js`, `dist/core/trust-manager.js`): project
  `.pi/settings.json` and `.pi/mcp.json` load only after trust; saved decisions live in `~/.pi/agent/trust.json`;
  `defaultProjectTrust` defaults to `ask` and may be `always` or `never`; `.pi` project entries override user entries
  (`docs/configuration.md`, `docs/mcp.md`). Context files load regardless of project trust.
- **pi's own runtime writes**: `SettingsManager` writes state and changed settings
  (`lastChangelogVersion` is recorded on a fresh interactive start, `interactive-mode.js getChangelogForDisplay`);
  `pi mcp add/remove` and `/mcp` change `mcp.json` (`docs/mcp.md`); `/login`, `/logout`, `pi auth` write `auth.json`;
  `models-store.json` is the refreshed catalog cache. `/model` and `/thinking` persist defaults only through their
  save-default action (`docs/models.md`); ordinary selection is session-only. Verified against the published 1.12.0
  source (#1799): every `settings.json` write runs through `SettingsManager`, and the keys it records without a user
  setting are the state keys below — the changelog version on every fresh start of a home without one (and again when
  the saved version is unreadable), `radiusIntroShown` once at the fullscreen intro, `extensionChangelogVersions` only
  for npm package extensions, `deviceId` on its first use, and `trackingId` generated on a first analytics opt-in. pi
  1.12.0 writes no `models.json` (its loader keeps an immutable snapshot) and changes `mcp.json` only through
  `pi mcp add`/`remove` and `/mcp` (`extensions/mcp/config.js editMcpServers`).
- **First-time analytics dialog** (`dist/cli/startup-ui.js`, `first-time-setup.js`): runs only for the official package
  with `PI_EXPERIMENTAL=1`, default agent dir, and no `settings.json`. It is not triggered by a normal seeded
  `settings.json`; **unverified** in a VM.
- **Built-in provider allowlist** is the sorted ids returned by `getBuiltinProviders()` in
  `@earendil-works/pi-ai@1.12.0` `dist/providers/all.js` (`anthropic`, `openai`, `openai-codex`, `google`,
  `openrouter`, `azure`, `amazon-bedrock`, `radius`, `opencode`, `zai`, `xiaomi`, and the token-plan variants), plus
  `google-ai-ultra` (exported separately because it needs its own client, explicitly included as built in). Pin the
  sorted list verbatim as a constant in `pi_policy.go` and test it against the pinned source. A provider id newer than
  the pinned pi release renders as leave-out-with-note, never refusal.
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
- Whether pi's published `settings.json` writer set holds in a live run — the source shows only `SettingsManager`
  writes it and never `models.json` (`mcp.json` only via `/mcp` and `pi mcp add`/`remove`), but a run still owes
  confirmation. PR 5's unit handling relies on it. Also what reprovisioning does to an in-VM edit.
- Project trust in `/workspace` with default `ask` and with an imported `trust` setting.
- The reviewed domains (enums, ranges, defaults) of grouped settings, built-in tool names, and share/external-
  destination settings. `sessionShareDestination` stays unpreselected until a run confirms its vocabulary cannot
  name an external publisher.
- Any pi 1.12.0 behavior that only a live binary or VM can show.

## First impression: what the user sees

The existing first-run menu is unchanged; "Learn from my host setup" is recommended when host config or instruction
files exist. The copy-off gate (#1525) still turns `provision-host-config` off first. Login credentials are not copied;
a user with only `~/.pi/agent/auth.json` still signs in inside the sandbox, as the docs already say. A host with only
`~/.pi/agent/models.json` sees no host-seed offer until PR 2, because `HostFiles` enumerates provision rules and raw
drop-in copy deliberately excludes `models.json`/`mcp.json`.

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

After the models and MCP PRs, the same flow adds the file's provider and MCP entries. The first impression there is
that a model endpoint and key are usable without a plaintext key in the VM, and an unreviewed server or command is
named instead of silently ignored:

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

PR 1 registers a strict policy for pi with no `WriteBackPolicy`. `analyser.ManagedConfigFindings` currently checks only
`WriteBackPolicyFor`, so a policy without it would fall through to the heuristic after-run writer. PR 1 adds a new
branch (below) that warns and returns no findings; no heuristic copy occurs and no baseline is recorded.

## PR 1 implementation: `settings.json` only

Files and behaviour:

- `internal/agent/pi.go`: add `ConfigUnit()` returning `Dir: ".pi/agent"`, `Files: []string{"settings.json"}`,
  `Managed: "settings.json"`, `ProviderKey: "providers"`, `CredentialStores: []string{".pi/agent/auth.json"}`. Keep
  `ConfigFileNames() == []string{"settings.json"}`, `ReadBackPaths()` (settings, models, mcp, auth), `ProvisionRules()`
  (raw drop-in excludes `models.json`/`mcp.json`/`auth.json`) and `InstructionPaths()` (no `extensions/`).
- `internal/sandbox/transfer/versions/versions.go`: add `"pi": "1.12.0"`.
- `internal/sandbox/transfer/pi_policy.go`: add `piPolicy` registered in `transferPolicies` under `"pi"`, implementing
  `TransferPolicy` and `stateDropper`: `Name() "pi"`, `HarnessVersion() versions.Reviewed["pi"]`, `FileSupported`/
  `UnitMember` from the pi `ConfigUnit`, `SpellingPairs()` nil, `Decides` from the row table, `Compare`/`StaticSegment`
  as the rows require, and `DropState` removing the state keys plus `$schema` from the settings document and returning
  the dropped state paths.
- Settings rows are one row table with effects, as in the other harnesses. State/metadata (`lastChangelogVersion`,
  `radiusIntroShown`, `extensionChangelogVersions`, `deviceId`, `trackingId`, `$schema`) is removed by `DropState` before
  the walk; state keys are reported in `DroppedState`.

| Group | Keys | Effect / handling |
|---|---|---|
| Harmless preferences | `theme`, `quietStartup`, `tuiMode`, `fullscreenExitOutput`, `fullscreenScrollbar`, `fullscreenCopyOnSelect`, `fullscreenWheelScrollLines`, `editorPaddingX`, `outputPad`, `autocompleteMaxVisible`, `showHardwareCursor`, `hideThinkingBlock`, `collapseChangelog`, `enableSkillCommands`, `treeFilterMode`, `doubleEscapeAction`, `steeringMode`, `followUpMode`, `transport`, `httpIdleTimeoutMs`, `websocketConnectTimeoutMs`, `cacheWarming`, `compaction.*`, `branchSummary.*`, `retry.*` reviewed values, `terminal.*`, `markdown.*`, `images.autoResize`, `notices.*`, `warnings.*`, `codemode.*`, `thinkingBudgets.*`, `enableAnalytics: false` | Preselected; reviewed enum/range/default domains verified against pinned `schemas/settings.schema.json` before writing the row; keys or values whose domain is unverified stay unreviewed, not preselected. Off-list words stay unreviewed (`unknownWordEffect`), wrong type refuses. A free-string value or a `compaction.modelOverrides` key that reads as one opaque token run (32 reference-free characters, like a hex key) is unreviewed with the value withheld, for `theme` and `markdown.codeBlockIndent` as `piReviewModelKey` lets for per-model keys. |
| Model selectors | `defaultProvider`, `defaultModel`, `enabledModels`, `defaultThinkingLevel`, `modelThinkingLevels` | Harmless. Every provider named by `defaultProvider`, a qualified `enabledModels` entry, `modelThinkingLevels` keys/entries, or a provider-qualified `defaultModel` must be in the pinned built-in allowlist above or in the provider file the unit imports (pi's PR 2 cross-file rule). pi resolves `defaultModel` as one exact id beside `defaultProvider` only (pi 1.12.0 `model-resolver.ts` `findInitialModel`: exact `(provider, id)` restore, none without `defaultProvider`, no fuzzy or glob path), so its plain term stays harmless and a glob term refuses; an `enabledModels` entry naming no provider asks — pi matches it against every provider it has, its catalog and its models.json together (`resolveModelScopeFromModels` picks the startup model from the first match). A selector naming a provider nobody reviews asks at every import with a warning that never repeats the raw value, which may be a token; a newer-pi id not in the pinned list is leave-out-with-note, never refusal. Model names pass the model-name check (no token-shaped value); `defaultThinkingLevel`/`modelThinkingLevels` values are verified against the schema/source before preselection; wrong type/format refuses. |
| Restrictions | `images.blockImages: true`, `defaultProjectTrust: never`, `defaultTools` with `-name`/`!` removals, `extensions` with `-builtin:<name>`/`-<path>`/`!pattern` | Preselected with `restricts the agent`; leaving one out warns that the restriction is missing. |
| Loosens | `defaultProjectTrust: always` (project extensions/packages load without asking), `enableAnalytics: true` | `loosens`, left out by default with reason. `defaultProjectTrust: ask` is the harmless default. |
| Tools and extensions | `defaultTools` built-in names (`read`, `bash`, `edit`, `write`, `grep`, `find`, `ls`, `powershell`, `codemode`, `tool_search`) as pi's docs spell them for that list (plain name, or behind the `+name` form the tools list carries; the docs reserve `+builtin:<name>` for `extensions`), and under `extensions` the `+builtin:<name>` form | Harmless; verify built-in tool names against the pinned pi source before preselection. A `defaultTools` entry that activates a tool pi's built-in extensions register inactive (`codemode`, `tool_search`, plain or `+prefix`) is `loosens`, left out by default with its reason: they widen what pi runs (`resolveDefaultTools`), while `+builtin:<name>` re-enables an extension pi already loads (its tool stays inactive until `defaultTools` names it). Unknown tool names and foreign extension paths are unreviewed or fixed left out. |
| Runs a program / loads code | `packages` (the whole list one part; the transfer's parts rule divides no arrays, and every entry is fixed left out either way), `extensions` foreign paths/plain entries, `externalEditor`, `shellPath`, `shellCommandPrefix`, `npmCommand`, `selfUpdateCommand` | Fixed left out/refused, never preselected or saved; PR 1 does not offer switch-on. The summary names the reason (install in the sandbox or use project config); a later optional PR can use the existing program-switch consent if needed. |
| Refused / fixed left out | `httpProxy` (redirects provider traffic and keys, may carry proxy credentials), `apiKeys` (legacy keys migrate to `auth.json`), `sessionDir`, `skills` array, `prompts`, `themes` (host paths; instruction seed already handles standard trees) | Listed without a number under Leave out with a specific reason; `apiKeys` is never copied as plaintext. |
| Legacy / unreviewed | `queueMode`, `websockets`, `showCacheMissNotices`, `retry.maxDelayMs`, object `skills`, `sessionShareDestination` (until its domain and external-publisher behaviour are verified; the transfer's shared shape rules refuse a bare-word value under the key, whose segments carry their Session marker, so the import lists it as excluded rather than asking), any key without a row | Unreviewed: `You decide` with warning and value withheld where it may be a credential; never preselected. |

- `internal/sandbox/analyser/managed_config.go`: add a new branch in `ManagedConfigFindings` (not a resurrected
  seed-only policy) for `f.StrictTransfer` when `transfer.PolicyFor(f.Agent)` exists and
  `transfer.WriteBackPolicyFor(f.Agent)` does not. If no changed config path is a policy unit member, return no
  findings; otherwise warn once with the exact text
  `Did not save changed %s: the strict transfer for %s does not save changes yet. Set them in your agents-sandbox config instead.`
  (changed member paths joined `", "`, then `f.Agent`) and return no findings. Never enter the heuristic loop. No
  baseline is recorded because baseline capture gates on `WriteBackPolicyFor`. The harness's own state is no change
  (#1799): the read-back hashes pi's settings state-free at both points — over the content without the keys in
  `readback.PiSettingsStateKeys`, which the pi walk's `DropState` shares — so pi's own state-only rewrite of the merged
  file (the generic, per-slug, project, and sibling sources the home starts with) is no change at all, and only a
  difference beyond pi's own state warns. A rewrite the settings parser cannot read keeps the plain digest, which
  warns as the digest change always does.
- `internal/firstrun/host.go` needs no PR 1 change: `settings.json` is already a provision rule; `models.json`/`mcp.json`
  join strict unit discovery in PR 2/4. A models-only host therefore has no host-seed offer until PR 2.

PR 1 tests and journey:

- `internal/agent/config_unit_test.go`: change `TestConfigUnitOfReportsAProfileWithoutAUnit` to an agent that still
  declares no unit; add `TestPiConfigUnitNamesItsSettingsFile` pinning the fields, `HomePaths`, `ManagedPath`,
  `ReadBackPaths` agreement and provision coverage.
- `internal/agent/pi_test.go`: pin `ConfigFileNames`, `ReadBackPaths`, `ProvisionRules` (drop-in still excludes
  models/mcp/auth) and `InstructionPaths` (no `extensions/`).
- `internal/sandbox/transfer/profile_contract_test.go`: change the no-unit panic fixture from pi to another agent;
  add the pi analogue of `TestOpencode2PolicyAndProfileSupportTheSameFiles` pinning
  `policy.UnitFiles() == unit.HomePaths()` and `policy.ManagedFile() == unit.ManagedPath()`.
- `internal/sandbox/transfer/pi_policy_test.go` (new; go-cmp for structural diffs, table/fixture style, no
  coverage/mutation-named files): `HarnessVersion() == "1.12.0"`; every settings row's effect/advice, state drop,
  `$schema` drop, unknown/unreviewed keys, refused keys, legacy keys, model-selector built-in/custom/newer-pi cases
  (custom left out with note, never refusal), model-name token check, and wrong types.
- `internal/sandbox/analyser/managed_config_test.go`: pi strict seed-only branch reports changed `settings.json`
  with the exact warning and returns no findings; unchanged config returns no warning; no heuristic copy occurs.
- `internal/sandbox/learn/managed_baseline_test.go` covers the baseline mechanics; the pi pin lives where the gate
  lives: `internal/sandbox/session/run_test.go` pins that `recordManagedBaseline` records no pi baseline under the
  strict switch, because the baseline gate is `WriteBackPolicyFor` and pi names no write-back policy.
- `internal/firstrun/host_test.go`, `seed_transfer_flow_test.go`, `seed_summary_flow_test.go`: pi settings-only
  `HostFiles`, summary, leave-out report, dropped-state report, existing managed copy, and no offer for a models-only
  host.
- `internal/firstrun/testdata/documented/pi/settings.json` plus an entry in `documented_configs_flow_test.go`.
- `cmd/agents-sandbox/cli_run_options_test.go`: first-run smoke for the pi settings seed (menu, summary, report).
- `test/msb/journeys/strict_pi_seed.go` (registered in `table.go` and `JOURNEYS.md`): host `settings.json` with
  reviewed settings and state/left-out keys; choose "Learn from my host setup", answer the copy gate and summary;
  assert the per-slug pi `settings.json` holds the imported settings, state is absent, packages/httpProxy are absent,
  and pi reaches the stub (stub `models.json` supplied through `home:` until PR 2). Add the left-out cases in PR 2/4.
- PR 1 refreshes the stale pi row in [harness config evidence](../guides/harness-config-schema-evidence.md) and adds
  its changelog fragment if behavior changed. It does not advertise pi strict transfer in user docs; user-facing docs
  follow in PR 5 once the series is complete.

## Loopback and host-gateway endpoints (PR 2, reused by PR 4)

- **Owner and seam.** `pi_policy.go` owns one host-kind classifier for `providers.<id>.baseUrl` and
  `mcpServers.<name>.url`; the shared host-shape helper may move into `endpoint_path.go`, but pi's acceptance rules
  and decisions live in the pi policy. Today `endpoint_path.go` has no loopback/gateway classification, and
  opencode2's `localEndpointHost` refuses credentials on local hosts; pi's rule is different and reviewed here.
- **Host kinds.** Host grammar is ASCII letters, digits, `.`, `-` (case-insensitive); reject wildcards, trailing dots,
  names below `.localhost`, and decimal/hex IP spellings that are not dotted-quad addresses. Classify a parsed URL as
  `remote` (plain DNS), `vm-loopback` (`localhost`, `127.0.0.0/8`, `::1`), or `host-gateway`
  (`host.microsandbox.internal`).
- **Remote.** `https` with a plain DNS name; no userinfo, query, fragment or non-reviewed path shape. A reviewed URL
  path is empty, `/`, a trailing-`/` one of those, or a path whose every segment is plain `A-Za-z0-9._~-` spelling and
  that carries no token-shaped segment (`mayHoldToken`); reviewed paths keep the endpoint preselected when the host is
  reviewed, other paths use the existing `unreviewedEndpoint` flow (host named, asked at every import, never
  preselected by a saved pattern, refused without a terminal), which pi's custom providers always hit for the host
  clause. `http:` to any host but the explicit gateway refuses
  (pi would send the conversation unencrypted). A literal `apiKey` becomes a host-scoped msb
  secret; a `${NAME}`/`$NAME` reference uses the declaration or existing secret offer. On an explicit port other than
  443, a literal or an undeclared reference refuses as `credential-endpoint-port` (the runtime substitutes only on
  443).
- **VM loopback.** `localhost`/`127.*`/`::1` points at the VM, not the host. Leave such `baseUrl`/`url` values out
  with a note naming the VM loopback and pointing at the explicit gateway spelling; never rewrite them to the host
  gateway. A provider credential whose only endpoint is such a URL refuses: no reviewed endpoint exists to scope or
  substitute it.
- **Host gateway.** Only an explicit `http://host.microsandbox.internal:<port>` (or `https`, no userinfo/query/
  fragment, empty or reviewed API path) is accepted as a reviewed endpoint, with a summary note that it requires
  `network.profile: [public, host]` (docs/configuration/networking.md; the note travels on the line's reason, so the
  line does not collapse). Never rewrite another host to it.
- **Local credentials.** On the host-gateway route only an exact reviewed dummy literal is accepted as plain text:
  `ollama`, taken from the Ollama example in pi 1.12.0 `docs/models.md` (`baseUrl`
  `http://localhost:11434/v1`, `apiKey` `"ollama"`; the plan's acceptance rewrites the endpoint to the explicit
  gateway spelling the user must make themselves). Never make it an msb secret. A real key, a `$NAME`/`${NAME}`
  reference, `$$`/`$!` escape, or a leading-`!` command on a local route refuses regardless of port. Never substitute
  a secret on the host gateway route.
- **`authHeader` scoping.** Pin the exact header pi uses from the pinned pi-ai source. With `authHeader: true` the key
  is sent as `Authorization: Bearer`; an `authHeader`-carried key needs an unlimited secret declaration (no
  `header_fields`), matching the contract's rule that a key sent in any header needs an unlimited declaration. A
  header-scoped declaration refuses and names the headers it must cover.
- **Safety review.** PR 2's safety review explicitly checks this surface: host classification and grammar, no rewrite,
  dummy literal and its source, local reference refusal regardless of port, remote port-443 rule, `authHeader`
  scoping, unreviewed endpoint handling, built-in provider off-host refusal, and rollback.

## Later PRs

### PR 2 — `models.json` custom provider core and pi tokenizer

- Share pi's config-value tokenizer with read-back: its implementation lives in read-back
  (`internal/sandbox/readback/pi_config_value.go`, exported as `ParsePiConfigValue`/`PiUnescape`) and the transfer uses
  it for `apiKey` (PR 2) and later `headers` values (PR 3). The transfer refuses a leading `!` before any other part of
  the decision (pi runs it as a shell command where it loads it, pi 1.12.0
  `dist/core/resolve-config-value.js`); it unescapes `$$`/`$!` when storing a literal credential and refuses a mixed
  literal/reference value whose literal piece is an opaque token run (32 reference-free characters);
  `$NAME`/`${NAME}` references (whole-value templates pi interpolates from the VM environment, whose expanded text is
  exactly the secret's placeholder for `EnvVar`) use the declarations or the existing secret offer: the seed creates a
  secret named `EnvVar` from the host variable of that name and the config keeps the reference as written. No
  read-back credential heuristic (short-value, name-based) is used on the transfer side.
- Add `.pi/agent/models.json` to the `ConfigUnit` (`Managed` stays `settings.json`; `ProviderKey: "providers"`;
  credential store `.pi/agent/auth.json`). `HostFiles` must enumerate strict unit members the drop-in `ProvisionRules`
  intentionally exclude (`models.json` here, `mcp.json` in PR 4): under the strict switch it reads each unit member the
  agent dir's rules do not select, with the same over-cap clamp as rule-selected members; a test pins that raw
  `provision-host-config: true` still does not copy `models.json` (pi's provision rules name it nowhere). `$schema`
  drops from the root through `DropState`. Keep explicit `ReadBackPaths` and `ProvisionRules`.
- Provider id grammar: `^[a-z][a-z0-9_-]{0,49}$` (every pi built-in spelling fits). Wrong spellings and ids with a
  token-shaped run refuse, as does a second id that derives the same `<ID>_API_KEY` (`ReasonCredentialConflict`). The
  id row decides the entry container; wrong kinds refuse.
- Rows: provider id, `name` (printable display name of at most 64 runes, opencode2's `displayNameAllowed`), `baseUrl`,
  `api`, `apiKey`, `authHeader`, chat model `id`/`name`/`api`/`input`/`cost` (members `input`/`output`/`cacheRead`/
  `cacheWrite`/`imageOutput` as numbers from 0; `cost.tiers` left out with a reason)/`contextWindow`/`maxTokens`
  (both positive numbers at most 2^53-1)/`reasoning`/`thinkingLevelMap` (identified by the seven level names pi reads;
  values are plain strings that are no opaque run, or null)/`promptCache` (`short`/`long` positive seconds)/
  `inputLimits` (`maxRequestBytes` and the `images` counts and the `resize` limits: positive integers,
  `jpegQuality` at most 100); apply the endpoint, secret, local and `authHeader` rules above. A `models` array is one
  setting part; an element typed `image` or `classifier` refuses it whole with a reason, and an element typed `chat` or
  typed nothing is a chat model.
  - **`api` vocabulary.** `api` (provider-level and chat-model-level, same row) admits pi-ai 1.12.0's
    `BUILTIN_APIS` (`dist/compat.js`) restricted to the chat APIs that run from a `baseUrl`+`apiKey` pair:
    `anthropic-messages`, `openai-completions`, `openai-responses`, `mistral-conversations`, `google-generative-ai`.
    Any other value is a word agents-sandbox has not reviewed: asked at every import, value withheld
    (`unknownWordEffect`), never copied silently; wrong kinds refuse.
  - **Built-in reroutes.** A built-in id keeps its built-in models unless `models` entries replace them; the transfer
    pins the built-in default `baseUrl` hosts it can know from pi-ai 1.12.0 (`dist/providers/*.js`, one sorted
    constant in `pi_policy.go`, tested against the id list). A `baseUrl` on such an id is reviewed only when its host
    equals the pinned default and its path is a reviewed API path; any other host on a built-in id refuses with or
    without `apiKey` (stored login/env credentials take precedence) and the refusal says to use a new provider id.
    A built-in id without a pinned default host (bedrock, azure, vertex, the cloudflare gateways, the openrouter- and
    typesafe-shaped ones, radius, opencode and opencode-go) refuses both the `baseUrl` and a credential, because the
    transfer cannot name the host the endpoint would move away from.
- `apiKey` decisions, per provider entry:
  - the endpoint host is the `baseUrl`'s host when the entry spells one the grammar admits, else the pinned default for
    a built-in id, else absent: a custom provider without a usable `baseUrl` refuses its credential (pi registers no
    such provider) with no secret offer;
  - a literal stores as an msb secret scoped to the endpoint host, unlimited (`KeyHeaders` nil): pi-ai carries
    `config.apiKey` in the API's own header (`x-api-key` for anthropic-messages, `Authorization` for the openai ones,
    pi 1.12.0 `withConfiguredAuth` and the per-API auth handling), so a key may travel in any header and needs a
    declaration without `header_fields`; a header-scoped declaration of the same name refuses and names the headers it
    must cover (`headerLimitMeaning`);
  - `authHeader: true` sends the resolved key as `Authorization: Bearer` (pi 1.12.0 `withConfiguredAuth`) beside the
    API's own header, so it changes nothing about the unlimited rule above; the entry's own credential row already
    decides whether `authHeader` has a key to resolve;
  - a whole-value `$NAME`/`${NAME}` reference is authorized only when a declaration reaches the endpoint host with an
    unlimited scope; undeclared, `missingSecret` refuses it (`ReasonDependencyMissing`) or the offer creates the secret
    from the host variable of that name, and the config keeps the reference as written;
  - on an explicit remote port other than 443 a literal or an undeclared reference refuses as `credential-endpoint-port`
    (the runtime substitutes only on 443, `uninterceptedPortEndpoint`);
  - loopback routes and the host gateway take the rules of the "Loopback and host-gateway endpoints" section: exactly
    the reviewed dummy literal `ollama` travels as plain text on an explicit host-gateway endpoint, and every other
    local credential refuses regardless of port.
- Cross-file checks use `UnitDocuments` for `defaultProvider`, `enabledModels`, `modelThinkingLevels` and
  provider-qualified `defaultModel` references: a provider id pi does not build in is accepted by a selector only when
  some unit document declares it under `providers` (the documents the walk sees carry each member's own left-outs), and
  a selector naming a provider nobody declares asks about it at every import, with a warning that names no raw value; a
  provider whose entry survives its file's left-outs, even as a bare entry, keeps its selectors: pi then treats an
  unresolvable selector as no startup model, exactly as it does on the host.
- Fixed out with reasons, so the file still imports without them: provider `compat`, provider `oauth` (`radius`),
  `imageModelOverrides`/`classifierModelOverrides`, per-model `compat`, chat-model `baseUrl`, `samplingParams`/
  `samplingParamsByThinkingLevel`, image and classifier `models` entries, and `cost.tiers`. Image/classifier entries
  refuse the whole `models` part, since an entry cannot be left out of an array by path.
- Tests: tokenizer grammar for every literal/reference/escape/command form; provider and model reroute cases with and
  without `apiKey`; `$schema` dropped; local gateway dummy literal, loopback leave-out, real key/reference refusal,
  port-443 refusal, `authHeader` scoping; cross-file selector cases; `HostFiles` includes models.json only under strict
  and raw provisioning does not copy it; extend `strict-pi-seed` with imported models, a `${VAR}` reference and secret
  offer, raw-value absence, Ollama-style dummy key, and left-out cases.

### PR 3 — `models.json` headers and plain overrides (built)

Header rules are in the [config transfer spec](../specs/onboarding/learn-mode/config-transfer.md#pi-provider-headers).
`modelOverrides` admits the chat model's metadata (`name`, `reasoning`, `input`, `cost`, `contextWindow`, `maxTokens`,
`thinkingLevelMap`, `promptCache`, `inputLimits`, plain `headers`).

Left out: credential headers on a single model or override (a `models` array element has no path a secret can be written
back to, and two levels would derive one secret name), `imageModelOverrides`/`classifierModelOverrides` (the models they
change are not reviewed), `compat` with its routing objects, `samplingParams*`, image/classifier model definitions,
per-model `baseUrl` (of a `models` entry and of a `modelOverrides` entry alike; pi 1.12.0's override schema carries no
`api` to fix out beside it), and `oauth: "radius"`.

### PR 4 — `mcp.json` remote HTTP (built)

- Add `.pi/agent/mcp.json` to the `ConfigUnit` and strict `HostFiles` discovery (raw provisioning still does not copy
  it). Reviewed server fields: `type` (`http`/`streamable-http`/absent), `url`, `headers`, `enabled`, `exposure`,
  `toolExposure`, `description`, `timeout`, `protocol`; server name grammar `^[A-Za-z0-9_-]+$`. URL rules reuse PR 2
  (HTTPS, no userinfo/query; host gateway/loopback forms as reviewed). HTTP header literals become header-scoped secrets
  in the plan's `MCP_<SERVER>_TOKEN`/`_API_KEY` spelling with a pair tag so folding server or header names keep apart
  (`header_fields`), `${NAME}` references use the secret offer; `Cookie`,
  `Set-Cookie`, `Proxy-Authorization`, `Host` are never copied; unsupported header shapes refuse.
- A server with `oauth.clientSecret`, `oauth.authServerMetadataUrl`, or `auth.provider` is left out (the secret goes
  to a metadata-selected or provider-credential endpoint). A plain remote server with only `url` imports; the user
  signs in inside the sandbox, `mcp-auth.json` never travels. Stdio servers (`command`/`args`/`cwd`/`env`) are fixed
  left out with the `runs a program` reason. `$schema` drops. Tests: header and URL cases, stdio, excluded
  OAuth/auth-provider servers, `HostFiles` includes mcp.json only under strict. Extend `strict-pi-seed` with one remote
  MCP server and a left-out stdio server. Safety review.

### PR 5 — `settings.json` write-back, save journey, and docs

- Add `WriteBackPolicy` for pi with `UnitFiles()` returning `piConfigUnit().HomePaths()` (all unit members:
  `settings.json`, `models.json`, `mcp.json`), matching `ConfigUnit` and pinned by
  `TestPiPolicyAndProfileSupportTheSameFiles` in `internal/sandbox/transfer/profile_contract_test.go` (the contract is
  `unit.HomePaths() == policy.UnitFiles()`, as for opencode2; `ReadUnit` reads `UnitFiles` only). `ManagedFile()` is
  `settings.json`, `ProviderEntry` is `["providers", id]`, and `Dependencies`/`Consent` follow the save rules.
- Do not exclude `models.json`/`mcp.json` from the unit: with them outside `UnitFiles`, `missingMembers` would treat a
  changed-but-present member as deleted and warn on every save. Instead, a changed compared endpoint/key/header in
  `models.json`/`mcp.json` refuses the save per the [config transfer spec](../specs/onboarding/learn-mode/config-transfer.md)
  (`writeback-changed`); an uncompared change in those files is left out with the existing `withoutOtherMembers`
  warning "Did not save %d changed setting(s) in `.pi/agent/...`: only settings in `settings.json` are saved. Set them
  there, or in your agents-sandbox config when it provides that file." and does not block saving reviewed settings.
- State is dropped from baseline and candidate; reviewed harmless settings and added restrictions are preselected;
  `defaultTools` additions, a `defaultProvider` change to a provider the baseline lacks, and a removed restriction need
  consent or refuse per the save rules; `defaultProjectTrust`, `enableAnalytics`, `httpProxy`, `packages`, extensions
  and shell settings are never saved; commands/proxies are named and left out; an unreviewed change is its own asked
  line, never `Save all`. Use the existing save-selection writer/validator, baseline lock and
  `WriteBackResult.CheckSaved`.
- Tests: save rules, state, fixed command/proxy/trust, unknown settings, unit contract with all three files, present
  `models.json`/`mcp.json` not treated as missing, uncompared change in `models.json`/`mcp.json` warns without blocking
  a settings save, changed endpoint/key refuses the save, state/baseline member handling, rollback.
- `strict-pi-save` journey in `test/msb/journeys`: run `--learn`, change a reviewed setting (prefer pi's real
  `/settings` or Ctrl+S `/thinking`/`/model` if a run confirms it writes `settings.json`; otherwise change the managed
  file in the guest and say so), choose Review and save, assert the selected setting is written, an unchosen/unreviewed
  setting and an uncompared changed `models.json`/`mcp.json` are not saved, a decline writes nothing, then reset the
  home volume and assert the saved setting survives.
- Docs in this final PR: update `docs/learn-your-setup.md`, `docs/learn-mode-flows.md`,
  `docs/configuration/agent.md`, the config-transfer and home-read-back specs where behavior changed, the harness
  evidence guide, and add the changelog fragment for the completed feature. No user-facing docs advertise pi strict
  transfer before this PR.

## PR cut and sizes

Rough sizes: S < 200, M 200–500 non-test lines; each includes tests and its docs/changelog.

| PR | Content | Size / risk |
|---|---|---|
| 1 | `settings.json` strict unit, row table, state/`$schema` drop, built-in provider allowlist, `versions.Reviewed["pi"]`, no-heuristic analyser branch, `strict-pi-seed` settings-only journey, fixtures. | M, low (no credential path) |
| 2 | `models.json` custom provider core + pi config-value tokenizer, endpoints/ports/local dummy literal, `HostFiles` strict discovery, cross-file selectors, extend journey. | M, safety review |
| 3 | `models.json` reviewed header tables and plain override maps; keep compat/routing/sampling/image/classifier/per-model URL/oauth radius out. | M, safety review |
| 4 | `mcp.json` remote HTTP servers, header credentials + secret offer, OAuth/metadata/auth-provider and stdio left out; extend journey. | M, safety review |
| 5 | `settings.json` write-back/save selection with all unit members, `strict-pi-save`, user docs and final changelog. | M, safety review |

PRs 1+2+4+5 deliver the issue's typical seed and save journey; PR 3 is separable and can land after PR 2 if the
documented typical fixture has no headers/overrides. No separate large docs PR: PR 5 completes the docs once the
series is complete.

## What to leave out

- `auth.json`, `mcp-auth.json`, `trust.json`, `models-store.json`, `sessions/`, `extensions/` code, `keybindings.json`
  (existing drop-in only).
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

## Decisions

1. **First increment cut.** Settings-only first; the next file PR is `models.json` directly (no recognition-only
   interim PR). A models.json-only host gets no host-seed offer until PR 2; no user docs advertise pi strict transfer
   before PR 5.
2. **Model selectors in PR 1.** Pinned built-in allowlist = `getBuiltinProviders()` at pi-ai 1.12.0 plus
   `google-ai-ultra`; the same built-in/custom rule applies to `defaultProvider`, `enabledModels`,
   `modelThinkingLevels` and provider-qualified `defaultModel`. A non-built-in/unpinned provider is left out with a
   note until PR 2; newer-pi ids are leave-out-with-note, never refusal. Pin `versions.Reviewed["pi"] = "1.12.0"` in
   PR 1 and keep `devtool reviewed-releases` in the policy maintenance checklist.
3. **No-heuristic fallback until write-back.** New branch in `analyser.ManagedConfigFindings` (not a reinstated
   seed-only policy): strict switch, existing policy and no `WriteBackPolicy` → warn with the exact PR 1 text and
   return no findings; no baseline recorded.
4. **Loopback and host gateway.** No rewrite; VM loopback left out with a note; explicit host gateway accepted only as
   a reviewed endpoint; exact local dummy literal `ollama` only, never a secret; local references refuse regardless of
   port; `authHeader` keys need an unlimited declaration.
5. **Built-in provider `baseUrl`.** Refuse any off-host `baseUrl` on a built-in id, suggesting a new provider id; a
   same-host URL keeps the built-in default reviewed.
6. **Programs on import.** Fixed left out/refused for `packages`, foreign `extensions`, shell settings,
   `externalEditor`, and stdio MCP; users add them inside the sandbox or in project config. The #1458 program-switch
   consent, if wanted, is its own later PR with a Dockerfile/program-missing check.
7. **MCP OAuth/server shape.** Import plain remote HTTP servers; leave out `oauth.clientSecret`,
   `oauth.authServerMetadataUrl`, `auth.provider`, and stdio command; `mcp-auth.json` never travels.
8. **Write-back unit.** Keep all unit members in `WriteBackPolicy.UnitFiles()` per the `ConfigUnit` contract; saving
   writes only `settings.json`. A `providers` or `mcpServers` table the session's `settings.json` holds that differs
   from the baseline's refuses the save (`writeback-changed`) ahead of its rows, so the changed key and header checks
   of those two files always decide; a table the baseline carries as `settings.json` keeps its row walk. Compared
   changes in `models.json`/`mcp.json` refuse the save; uncompared changes get
   the existing "only settings in `settings.json` are saved" warning without blocking reviewed settings.
9. **Save consent shape.** Save harmless preferences and added restrictions preselected, where a `defaultTools`
   change asks as one consent whenever its list does not spell the baseline's — a plain or `+name` entry that list
   does not hold, a reordering pi's in-order `+name` and `-name` fold answers differently, and removals appended
   against the baseline's empty list, which pi resolves to its empty start — while appends of `-` entries beside a
   held list, or a fresh removal-only list where the baseline records none, save themselves;
   ask individually when `defaultProvider` changes to a provider the baseline lacks, when a new model target/provider
   is introduced, or when an unreviewed setting is chosen; refuse removal of a restriction and widening
   `defaultProjectTrust`/`enableAnalytics`, where a trust word nobody reviewed beside the baseline-held value refuses
   too, since pi reads an unknown project-trust word as ask.
10. **Order.** pi follows the strict-default flip (#1227), as the readiness plan says.

## Open decision

- If the team wants a bespoke report for changed `models.json`/`mcp.json` instead of keeping them in the unit, that
  needs a spec amendment and baseline-member semantics (`MissingMember` vs present-but-not-saved); the recommended cut
  is decision 8.
