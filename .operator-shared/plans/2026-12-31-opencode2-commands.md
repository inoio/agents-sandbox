---
description: 'Plan for #1407 (opencode2): runnable local MCP server commands in the strict import as PR 1, `cwd` and `environment` right after so the documented example imports whole, formatter entries as their own PR, per-command consent, the shared program check, and the scripts import for commands no shell reads as a later PR.'
read_if: 'Working on #1407 or #1458 step M: opencode2 `type: "local"` MCP entries, the `formatter` table, `cwd`/`environment` admission, the command offer, the per-profile `hookcheck` agent, or a local command an opt-in seed leaves out.'
---

# Runnable opencode2 commands in the strict import (#1407)

The issue asks for the last piece of the "learn from my host setup" first impression on opencode2: a user whose host
config starts local MCP servers and formats files gets those commands offered to run in the VM, one confirmation
each, and everything else is named with the reason. The series is four settings PRs: PR 1 reviews and offers local
MCP server commands; PR 2 admits `cwd` and `environment` so the documented `mcp-local.jsonc` example imports whole;
PR 3 does the same per entry for the `formatter` table; PR 4 imports the scripts of commands no shell reads. Each PR
updates the user docs only for behaviour it lands — a part a later PR still refuses stays named as refused, and no
PR advertises a later PR's step. Strict transfer stays opt-in (`experimental.learn-mode` +
`experimental.strict-config-transfer`); nothing here moves the default (#1227).

Before PR 1, a local MCP slot (`mcp.servers.<id>` or legacy `mcp.<id>`) was decided per entry in the import summary
only after the user authorized the entry (`mcpNameDecision`/`unreviewedRow`/`mcpServerEffect` in
`internal/sandbox/transfer/opencode2_policy.go`), and a `formatter` table refuses as a whole
(`{"formatter":{"x":{"command":["y"]}}}` walks `value-outside-domain`, per `opencode2_transfer_flow_test.go`; the
summary shows "your formatters do not run in the sandbox"). PR 1's fixture pin left the documented `mcp-local.jsonc`
at "asked" with `mcp.servers.everything.environment: value-outside-domain` and "leave out
mcp.servers.everything"; PR 2 flips it to the command question and imports the example whole.

The claude-code parts of #1374 (#1412, #1490) built the shared machinery this reuses: `ReviewHooks` in
`transfer/hooks.go` already reviews both the shell and the exec form (`hookcheck.Exec`), the hooks question selects
all/none/each, `hookcheck` greylists programs that must sit in the managed base image (`available`,
`runsOtherCode`, `hostDesktop`), and the Node-backed commands (script calls run by `node`) go through `NeedsNode`
+ the project Dockerfile offer (`SeedOptions.ImportNodeHooks`, `ImportNodeSettings`,
`cmd/agents-sandbox/hook_node.go`). Two facts shape the reuse:

- For the node family `hookcheck` admits nothing today. `hookcheck.Exec("node", …)` answers "`node` is not in the
  sandbox image" (`hookcheck_test.go` pins it), and `npx`/`npm` sit only on the advisory `absentPrograms` list — a
  command the check refuses is blocked, so PR 1's family extension is a real admission, not a reuse of a hooks rule:
  hooks admit `node` only for a copied script below the agent's scripts directory (`hookcheck.Agent.ScriptsDir`,
  `hookcheck.Agent.Script`), which opencode2 commands lack until PR 4.
- The seed builds its hook scripts (`internal/firstrun/seed.go`, `newRunHookScripts`) with the claude-code
  `hookcheck.Agent` no matter which agent it runs for (codex swaps that agent for its hooks only in the codex
  hooks path); the profile must own these facts (PR 1 wires the profile's agent, PR 4 turns the scripts directory
  into a per-profile fact), and #1458's [step M](2026-12-26-per-setting-selection.md#steps) names the scripts of
  commands no shell reads as the remaining piece. The strict-default hub lists #1407 as postponed with #1408, and
  the default switch [does not wait for it](2026-12-25-strict-default-readiness.md#criterion-for-the-default).

## Verified and unverified facts

Verified against the published sources (read 2026-12-31) and a real VM (opencode2 2.7.0 installed by the runner
image, 2027-01-01, the `strict-opencode2-commands` journey with temporary probes):

- Pinned review version `v2.2.5`, commit `9bbb8ce18c80f099e0e448775f59d965ead40a21` (the commit the repo's policy
  rows cite), checked out locally.
- Tag `v2.7.0`: `packages/schema/src/config/mcp.ts` and `config/formatter.ts` are byte-identical with the pinned
  schema; the top-level config schema adds `identities`/`automations` fields the pinned walk ignores.
- The published pages [MCP servers](https://opencode.ai/docs/mcp-servers) and
  [formatters](https://opencode.ai/docs/formatters) (read on 2026-12-31, current release) document the same shapes,
  and name one extra local field, `pool`, that neither pinned schema carries; the installed 2.7.0 runtime's
  `/openapi.json` `Mcp.LocalConfigEncoded` does carry `pool` as a boolean, while the reviewed shape still refuses
  it until the re-review admits it (`ci.yml`'s nightly `reviewed-releases` report and its `[Tracker] Strict transfer
  re-review` issue; see [CI pipeline](../specs/ci/ci-pipeline.md)).
- **Local server connection.** opencode2 connects local MCP servers at attach, before any prompt or tool use; the
  daemon's `/api/mcp` lists configured servers with their status, and the in-VM stderr log is
  `~/.local/share/opencode/log/opencode.log`. A `["sleep","60"]` command's process was running by the time the TUI
  was ready; its `/api/mcp` status stayed `pending` (it speaks no MCP), while an `echo keep` server failed with
  `Connection closed: MCP server process exited with code 0` and the log carried `WARN message="mcp connect failed"
  server=<name> status.status=failed status.error="..."` beside `WARN message="mcp transport error" server=<name>
  error="..."`. A failed formatter logs `INFO message="formatting file" file=... command="..."` and `ERROR
  message="failed to format file" file=... command="..." error="..."`.
- **Empty `command`.** The config accepts an entry whose `command` list is empty; `/api/mcp` reports
  `status: {status: "failed", error: "MCP server command is empty"}`, the log carries `WARN message="mcp connect
  failed" server=<name> status.status=failed status.error="MCP server command is empty"`, and no process spawns.
- **Documented `npx` server.** With `npx -y @modelcontextprotocol/server-everything` accepted and the node offer's
  project Dockerfile built (node 20.19.2, npm 9.2.0), opencode2 spawned the command but the server did not connect:
  `npx` exited 1 and `/api/mcp` reported `failed` with `npm ERR! code E403` on
  `GET https://registry.npmjs.org/@modelcontextprotocol%2fserver-everything`. The journey runs with `--network host`
  (only the host profile, which excludes public destinations) and its learning session turns TLS interception on, so
  the runtime denies the public registry in-tunnel with `403 Forbidden`
  (`{"code":"network_policy_denied","domain":"registry.npmjs.org","message":"Request blocked by network policy."}`).
  The journey keeps it out: the npm fetch is network-dependent, and its host-only network denies it. The registry
  itself is reachable from a VM with the default `public` profile in this environment (verified 2027-01-01:
  `npm view @modelcontextprotocol/server-everything version` returned `2.5.1`, and `npx -y` started the server).
- **`{env:NAME}` substitution.** It is expanded inside a `command` element from the daemon's process environment,
  not from the entry's `environment` table: with process env `PROBE_SECONDS=77` and table `PROBE_SECONDS=45`, the
  `command` word `{env:PROBE_SECONDS}` reached the process as `77`, and an absent process variable became an empty
  word. In `environment`, `{env:HOME}` expanded from the process environment, a literal value stayed literal,
  and an absent variable became the empty string with its key still set; the spawned process inherited the
  daemon's environment (`extendEnv: true`), including a value the launcher env file set. `${NAME}` is not
  expanded there: with process env `PROBE_VALUE=expanded-value` and table
  `{"EXPANDED_BRACE":"{env:PROBE_VALUE}","EXPANDED_DOLLAR":"${PROBE_VALUE}"}`, the spawned process saw
  `EXPANDED_BRACE=expanded-value` and `EXPANDED_DOLLAR=${PROBE_VALUE}` (verified 2027-01-01 against opencode2
  2.6.6; `debug config` showed the same expansion before spawn).

**What the agent does with these settings**

- **Local MCP server.** `mcp.servers.<name>` (native) or legacy `mcp.<name>` holds `{type:"local", command:
  string[], cwd?, environment?, disabled?, codemode?, timeout?, protocol?}` (`packages/schema/src/config/mcp.ts`,
  both tags). The legacy migration maps `enabled: false` to `disabled: true` and drops an entry that is only
  `{enabled: bool}` with an "omitted enabled-only legacy MCP entry" diagnostic (`config/normalize.ts`,
  `v1/config/migrate.ts`). At connect `packages/core/src/mcp/client.ts` splits `command` into `[argv0, ...args]` and
  spawns argv (`packages/core/src/mcp/stdio.ts`) with `cwd: path.resolve(directory, config.cwd) : directory` and
  `env: options.environment, extendEnv: true` — the declared `environment` merges *over* the VM's env, no shell
  reads the command, and `~` or `$HOME` inside an argv element is not substituted. **v2.7.0 adds `~` expansion for
  `cwd` only** (`resolveCwd` in its `stdio.ts`), which the pinned v2.2.5 source does not have. A special case sets
  `BUN_BE_BUN=1` when the command is literally `opencode`.
- **Formatter.** `formatter` is a boolean or a map of named entries `{command: string[], environment:
  Record<string, string>, extensions: string[], disabled?: boolean}` (`config/formatter.ts`, both tags; no
  `priority` field in v2). `config/plugin/formatter.ts` applies documents lowest- to highest-priority: a boolean
  resets, objects merge per named entry (`environment` merges over the built-in env). Built-ins register first;
  `disabled: true` removes the built-in of that name; extensions default to `entry.extensions ??
  builtIn?.extensions ?? []`; and `enabled = builtIn && !entry.command ? builtIn.enabled : (entry.command ?
  entry.command : false)` — an entry without a command of a known name keeps the built-in enabled and widens or
  narrows its **extensions**; of an unknown name it runs nothing. On a write, edit, or patch
  (`tool/plugin/write.ts`/`edit.ts`/`patch.ts`), `packages/core/src/formatter.ts` matches entries by the file's
  final extension (docs: case-sensitive, `.md`, no compound `.part.md` match), replaces `$FILE` in **every**
  element, and spawns argv from the workspace directory (`cwd: location.directory`, `extendEnv: true`); the first
  exit-0 formatter wins, a failing one is logged and skipped. The docs list the built-ins and their discovery
  conditions (`prettier` needs a project dependency and `npm.which("prettier")`, so the managed image, which lacks
  node, gives no built-in prettier).
- **Hooks and LSP.** opencode2's config has no `hooks` setting in v2 (pinned schema), so no hooks machinery applies;
  `lsp: true` is admitted today ("reads `lsp` and does nothing", v2.2.5). The v2.7.0 LSP schema grew a
  `command`-bearing `Server` entry like the formatter's — **unverified** whether a released build runs one; LSP
  stays out of this issue for the tracker.

## The policy rows (what the review decides)

New reviewed rows for opencode2, both spellings, worded so the [config transfer
spec](../specs/onboarding/learn-mode/config-transfer.md#reviewed-opencode-2-mcp-and-plugin-rows) can carry them
verbatim, one row group per PR:

| PR | Path | Reviewed shape | Seed | Write-back |
|---|---|---|---|---|
| 1 | `mcp.servers.<id>`, legacy `mcp.<id>`, any grammar-fitting name | Exactly `{type:"local", command:[plain strings]}` with a non-empty argv, optionally with the one turn-off boolean (`disabled`, or the v1 spelling `enabled`, which migrates to it). Other members refuse the part with today's reasons: `environment` shows `value-outside-domain` as today, `cwd` its walk refusal until PR 2 admits it, `codemode`, `timeout`, `protocol`, the docs' `pool`, anything else as today. | An entry holding a `command` goes through the commands offer, also when `disabled: true` rides (shown as imported switched off, with a warning that a config layer, such as a project config in the checkout, can switch it on); the answer covers the whole entry, a declined one is left out and named. With the server on, the entry runs a program (`mcpServerEffect` shape) and its command is the runnable candidate. An entry without a `command` member refuses (the reviewed shape requires the argv). | The unchanged group stays fixed; the first entry in an absent-or-empty slot needs consent naming the exact command; a competing integration still refuses; a session's changed `command` of an existing entry refuses. The consent is a new kind beside `ConsentMCP` whose `Integration` carries the exact command (quoted argv, no control characters printed raw); a command the screen cannot show whole or the import would withhold as credential-like refuses the save instead of asking on a shortened line, and a disabled entry's consent says it is switched off and another config layer can switch it on; `isIntegrationConsent`, `provisionIntegrations`, and `consentAt.conflict` gain the kind (analyser `managed_config_strict.go`, `writeback.go`). |
| 2 | `mcp.servers.<id>` (both spellings), `cwd` | A relative path that stays under the workspace (`path.Clean`; any `..` segment refuses, including bare `..` and a trailing `x/..`), or an absolute path under `/workspace`; `.` and an empty `cwd` behave as today's default. `~`, `$HOME`, `${NAME}` and any other reference, an absolute path outside `/workspace` (including `/tmp`), and a `..` escape refuse with "names a file outside the sandbox" on reason `value-outside-domain`. | The offer collects a `cwd` that leaves the workspace as a blocked entry with that reason (path containment in the transfer rows, beside the PR 1 argv rule, which keeps `/tmp` for arguments). | Unchanged group fixed; a changed `cwd` refuses with the same containment check. |
| 2 | `mcp.servers.<id>` (both spellings), `environment` | An object (every value a string) whose entries are judged with the env-table rule `secretshape.IsConfigEnvEntry` applies: empty values, filesystem-path values, and whole `{env:NAME}` values are admitted under any key, non-secret scalars under a key that names no stored secret, and values under a safe key name or non-secret-shaped suffix — including any name ending in `PATH` (`LD_LIBRARY_PATH`, `CLASSPATH`) and `_OPTIONS` (`NODE_OPTIONS`); a secret-shaped value (also a numeric one under a secret key) or a secret-shaped key with a literal secret refuses as `excluded-path` and is never copied or printed, as for any env table. The key-name gate applies only to plain scalars and safe-suffix values, so filesystem paths under `LD_PRELOAD` or `npm_config_script_shell` are admitted, and other `npm_config_*`/`LD_*` entries are admitted or refused by that rule. A whole `${NAME}` refuses as `unauthorized-reference` with a reason to write `{env:NAME}` because opencode2 sends it verbatim. Every admitted entry is named in the offer, the summary line and the consent. | A whole `{env:NAME}` value imports as written — the server expands it from the sandbox env at connect, so the offer names the variable instead of a value (`KEY from {env:KEY}`) — with today's note that imported commands see only the sandbox's environment, and it is no secret dependency (`ReferenceNamesExcept` keeps only a whole `{env:NAME}` out of `TransferResult.Dependencies` and the write-back's `RequiresEnvVars`); a `{file:…}` value, a `${NAME}` value, and any other reference form keep today's leaf `unauthorized-reference` refusals. The offer, the summary line (`ImportSetting.Shown`, suffix `(detail)`), and the consent (`ConsentMCPCommand.Integration`, suffix `(detail)`) carry `cwd: …; environment: …` through the existing `shownText` bound (200 runes, printable, no credential shape): a detail that cannot be shown whole blocks the offer entry or refuses the write-back instead of shortening it; a value that matches a credential of the config is withheld the same way as an argv word. | The unchanged table stays fixed; an added, changed, or removed entry refuses until consent names it like an addition to the entry's slot; the comparison is exact below. |
| 3 | `formatter.<key>`, one row per entry | An entry with a non-empty `command`: `{command:[plain strings]}`, optionally with `extensions:[strings]` and `disabled?: boolean`; `environment` refuses as for servers. An entry without `command`: `disabled: true` restricts; an unknown name is harmless (it runs nothing, docs "cannot run"); a known name refuses — it keeps the built-in enabled and changes which files (its extensions) the sandbox formats, so it widens what runs rather than resting. An empty `command` refuses (runtime runs nothing; the docs do not pin the shape). | An entry with a `command` is a runnable candidate (shown whole, with its `extensions`, and as switched off when `disabled` rides); the disabled one carries the "another config layer can switch it on" warning. A `disabled: true` entry without `command` restricts, with the per-entry version of today's warning about a formatter switched off that another config could switch on (`leftOutFormatters` becomes per entry). | `formatter.<key>` inherits the fixed exact comparison the `formatter` row carries today (`compareBelow`); the first entry added to an absent-or-empty `formatter` slot needs consent naming the command and slot; a competing integration refuses; a changed `command` refuses. The consent kind names the command with the same bounded rendering as PR 1. |
| 3 | `formatter` (boolean) | unchanged | `true` runs the built-ins (leave out advised), `false` restricts; the empty-table case imports as today. | unchanged. |

What the PRs handle explicitly:

- A local entry under a **reviewed** server's name (Context7, GitHub) must not fall through the reviewed-server
  block's inner rows, which name `command`/`cwd` as unevaluated paths — the entry-level decision dispatches on
  `type` (local → the local row above; otherwise today's reviewed decision) — PR 1, with a test.
- Per-entry formatter parts change `OmittableEntries` (the whole table is one entry today) and the policy rows
  contract list (`policy_rows_test.go`'s "formatter: fixed, exact below" row and the mcp rows) — PR 3.
- No `learn.safe-key-patterns` entry is saved for commands: the reviewed row authorizes the shape, the interactive
  answer is the consent to run, and the write-back holds the baseline digest. A saved `mcp.**` pattern neither
  preselects a command nor answers the question (the hooks precedent: "a saved hooks pattern is ignored by every
  seed, [the pattern] still saved, since the write-back needs it") — PR 1.
- The user tier stays as today for the shapes the reviewed rows do not cover: a user who authorizes a path
  themselves still decides those entries in the summary; no PR changes tier semantics, only the runnable set's
  consent question.

## Move what is claude-specific out of the shared path

The seed's `checkPrograms`/`checkCommand` (`internal/firstrun/seed_programs.go`) reads the agent: `agent.Programs`
is agent-independent (the shell parse against the common absent-programs list), `agent.Script` reserves the
scripts directory. The claude-code default moves into the profile: opencode2 gets a `hookcheck.Agent` with no
scripts directory and no agent variables, so `checkCommand` runs the shell-only parse, and the per-profile wiring
replaces the claude-only default.

## Runnable classification (reusing hookcheck)

The hooks reviews classify commands through `hookcheck.Command` (shell) and `hookcheck.Exec(program, arguments)`
(exec form) with one rule set: the program must sit in the managed base image's `available` list, must not be a
runner of other code (`runsOtherCode`), a desktop driver, a git alias, or an option that runs code; no word may
name a host path; `shownText` hides text that looks like a secret or does not fit. The opencode2 extension is a
per-agent variant in `hookcheck` beside `Exec` (hooks keep every current rule and reason), so:

- **Runnable**, imported and asked about: the variant's exec form returns no reason for the argv, **plus** the
  node family — an argv0 among `node`, `nodejs`, `npm`, `npx` (the family `nodePrograms` in
  `internal/firstrun/seed_programs.go` already names) is runnable
  with `NeedsNode`, and the Node question and Dockerfile offer decide. This admits what no hooks rule ever did:
  `npx -y <pkg>` downloads and runs an unpinned npm package when the server connects, and `node -e`, `npm run` run
  code the check does not read — the offer's per-kind wording names the install, and the needs lines stay advisory.
- **Path containment before the family.** The variant runs the host-path walk before it credits a node-family
  argv0, so a family command that names a host file blocks with "names a file outside the sandbox" instead of the
  program's image reason (`~/tools/fix.js` behind `node`: today `hookcheck.Exec` answers the image reason first,
  because a `CallExpr` node decides before the word walk reaches the argument). A relative argv word admits when
  it stays under the workspace after normalization: `path.Clean` against `/workspace` and a refusal on every `..`
  segment — including a bare `..` and a trailing `x/..`, which today's `hostPath` regex (`…\.\.?/`) misses — beside
  the absolute/`~`/`$HOME` and `://` rules it keeps. `./y`, a bare `journeys-formatted.txt`, and the absolute
  `/workspace` and `/tmp` shapes behave like today; a relative word is per-position raw text only, no expansion.
- **Blocked**, named with its reason on the offer: the variant returns a reason ("`deno` is not in the sandbox
  image", "runs other code"), the command cannot be shown whole, or a word names a path outside the workspace.
  An empty `command` list is not a runnable candidate and refuses the entry. Hooks keep every current rule.
- **Advisory** needs (never blocking): the common `absentPrograms` list via `hookcheck.Agent.Programs` (with
  `hookcheck.Agent.CommandNeeds` for variables), shown on the offer's per-command lines exactly as `hookOffer` lines
  do today; `CommandNeeds` itself returns no programs.

## User-visible behaviour

Interactive run under the existing gates (`run --learn`, or the setup menu, with `experimental.strict-config-transfer`
on, on a project the trust gate permits). Sequence per config file in PR 1: the commands offer prompts before the
lock beside the plugin and secret questions; then the import summary (no list of the parts the command question
decided; `coveredSettings` in `internal/firstrun/seed_summary.go` keys on the exact part paths the commands offer
decided instead of the top-level path it uses today, so a reviewed remote server or a harmless entry under the
same `mcp`/`formatter` key stays listed), and the fixed environment hint (`importedCommandEnvironmentHint`) still
appears in the summary.

The new question, in the shape of `selectRunnableHooks` (`cmd/agents-sandbox/commands_cli.go`), for a host config
holding the documented `mcp.servers.everything` entry and a blocked one:

```
~/.config/opencode/opencode.json holds commands for opencode2.

These cannot run in the sandbox and are left out:
  mcp.servers.fixall: deno fmt (deno is not in the sandbox image)
  mcp.servers.localfix: node ~/tools/fix.js (names a file outside the sandbox)

These can run there:
  mcp.servers.everything: npx -y @modelcontextprotocol/server-everything
    needs node, which the default sandbox image lacks – you are asked next whether to add it to .agents-sandbox/Dockerfile; an npm package installs there when the server connects

Import these commands? The agent runs them in the sandbox without asking; opencode2 starts an imported server
and connects to it when the server connects. They see only the sandbox's environment, not your host's variables.
  a) Import all - every command that can run there
  c) Choose     - decide command by command
  n) Import none - leave them on your host; the checks they perform are then missing in the sandbox
```

An entry line names its slot path (`mcp.servers.everything`), a disabled one is marked as imported switched off,
and the import summary shows the same command text as today's program settings, as argv with quoted words
(`command()` in `internal/sandbox/transfer/import_line.go`); the per-kind wording above is PR 1's server clause
("starts an imported server and connects to it"), and PR 3's formatter clause says it "runs on every file the
agent writes, edits, or patches before the write completes, and can rewrite the file". PR 2's clause names the
admitted `environment` entries and the imported `cwd` the command runs from.

`c` names each runnable entry once (hooks' `chooseEachHook` shape) with its needs lines, and shows no value that
may look like a credential nor a command that cannot be shown whole — the same withhold rules the summary line
applies. Choosing `none` on a non-empty runnable set is declining. After the selection, the node-needing entries
go on to the Node question (`SeedOptions.ImportNodeSettings`, the `cmd/agents-sandbox/hook_node.go` offer; the
lines for the image come from `image.NodeBlock`); "no" leaves them out with their tells — the same flow
[settings that run a program](../../docs/learn-your-setup.md#settings-that-run-a-program) already runs, with the
provisions a node need gets in the question as it has for hooks.

Every imported command keeps the "runs a program" effect: never preselected, never part of the summary's default,
repeated in the before-writing warning line. The declined and blocked entries are left out and named in the
left-out report; nothing re-asks them on a later start.

Non-terminal and `--yes` (which clears `IsInteractive` in termio): no command offer, the new selection callback
stays nil, and `refusalWithoutAsking` names the settings whose runnable commands were not consented — as today it
names every not-recommended setting — and refuses the whole unit ("…run `agents-sandbox run --agent <agent>
--setup` in one to choose setting by setting"). A command is never imported without a consent it was never shown
("A new arbitrary MCP command or prompt is not authorized by accepting a confirmation"). The new callback joins
`acceptEveryLaterOffer`'s neutralized offers too (`internal/firstrun/seed_transfer.go`), so a dry run or a
reopened setup never re-enters it.

A command the review blocks stays out with its reason: either today's summary line for a part whose reviewed
shape fails (`environment` inside an entry until PR 2, an unknown field such as `pool`), or a line on the offer.
The summary's whole-table formatter note (`"; your formatters do not run in the sandbox"` in
`cmd/agents-sandbox/import_summary.go`) narrows to the per-entry paths when PR 3 lands, so it names only entries
that truly cannot run.

After the import, the entries are managed config like any other; nothing re-asks on a later start (a second import
is the same limitation as today and I6's later work, out of scope).

## Files and settings

- Host files: the opencode2 unit members `~/.config/opencode/opencode.json` and `opencode.jsonc` under either the
  `opencode2/` or the legacy `opencode/` namespace (`ConfigSource` resolution unchanged).
- Reviewed settings: PR 1 reviews `mcp` under both spellings (native `mcp.servers.<id>`, legacy `mcp.<id>`) for the
  local shape; PR 2 adds the entry's `cwd`/`environment`; PR 3 reviews the `formatter` table's entries per key.
- Stay refused and named, not reviewed under this series: a reviewed remote server's `environment` and `cwd` (the
  local server entry's table and `cwd` are reviewed since PR 2), a formatter entry's `environment` through PR 3 and
  after, `codemode`, `timeout`, `protocol` on servers; unknown fields (including the docs' `pool`); the enabled-only
  legacy entries opencode2 itself drops; and the whole LSP table.

## Which programs run, and consent

| Program | Runs | Consent |
|---|---|---|
| An imported local MCP server's command | opencode2 in the VM spawns it when the server connects (`mcp/client.ts` spawn path — at attach or at the first tool use, **unverified**); argv, no shell, `extendEnv`. | Interactive per-command question; a session that later adds a *different* local server needs the save consent; a changed `command` refuses. |
| An imported formatter command (PR 3) | On every file the agent's write/edit/patch tools write, before the write completes (`formatter.ts`); argv, no shell, `$FILE` replaced. | Same. |
| The built-in formatters (PR 3) | Only where their discovery conditions hold (`formatter: true`). | Unchanged: import-review decision, no runnable offer. |
| Plugins | Existing per-entry plugin question. | unchanged. |
| `identities` entries | Credential helpers; never offered or saved. | unchanged (out of scope). |

No consent is stored in `learn.safe-key-patterns` for commands: the reviewed row authorizes the shape, the
interactive answer is the consent to run, and the write-back holds the baseline. This matches the hooks rules
"consent covers what was shown and selected" without a saved pattern.

## Security risks

- **Execution surface.** The commands run in the VM with `/workspace` rw, the home volume, the launcher's
  environment (with `${NAME}` placeholders the request proxy substitutes only for allowed hosts), and the default
  network profile — open until `network.egress` exists. No promise beyond the reviewed shape: the missing-needs
  warnings stay advisory, and the shape rules run over every decoded string of the unit, so a secret-shaped argv
  word or a secret-named entry refuses in every case. The node-family admission means an imported command may
  download and run an npm package when the server connects; the offer names the install, and the consent is the
  one answer that covers it. A command whose text holds a credential the shape set does not know is not caught —
  the same residual risk the claude-code docs tell users to read scripts themselves for; the script import of
  PR 4 hooks the hook-script screen to the same text.
- **Write-back.** A command the session adds in the VM must not reach the per-slug managed config silently: the
  consent kind (PR 1's and PR 3's new kinds) is bounded and names the command; the group is a fixed comparison and
  the first addition needs consent. Deletions and reordering refuse, as the spec's integration rules already state.
- **Disabled entries.** An imported `disabled: true` entry keeps the command in the managed config: a project
  config inside the checkout or another merged layer can switch it on, so the entry goes through the commands
  offer even when disabled and carries the switch-on warning (the `disabled` state itself is imported as well, per
  the setting-import rules).
- **Formatter entries without a command** (PR 3). An entry that keeps a known built-in enabled changes which files
  the sandbox formats; the row refuses it instead of importing it as harmless, so an import cannot quietly widen
  a formatter's reach. A `disabled: true` entry without a command restricts and is recommended with the
  another-config warning.
- **Environment values.** The admission follows the existing env-table rule, so every admitted entry is shown and
  consented to (or blocked/unshowable refused) in the offer, summary and write-back consent; a value that looks like
  a credential, or matches one of the config, refuses or is withheld and is never copied or printed. Names that
  change what runs follow that rule: any non-secret-shaped name ending in `PATH` (`PATH`, `LD_LIBRARY_PATH`,
  `CLASSPATH`) and the `_OPTIONS` suffix (`NODE_OPTIONS`) are admitted, and any filesystem-path value is admitted
  under any key (path-valued `LD_PRELOAD` or `npm_config_script_shell`), with the key-name gate applying only to
  plain scalars and safe-suffix values; other `npm_config_*`/`LD_*` entries are admitted or refused by that rule, a
  refused one as `excluded-path`. A whole `{env:NAME}` is copied as written and resolves from the sandbox environment,
  not a host secret; it alone is excluded from the seed's secret dependencies and write-back `RequiresEnvVars`.
  A `${NAME}` is not a sandbox reference because opencode2 sends it verbatim; it refuses with a reason to write
  `{env:NAME}`.
- **Version drift.** Local-entry facts are pinned to v2.2.5; v2.7.0 adds `cwd` `~` expansion in the runtime, and
  the docs list `pool`, which the pinned schema refuses. Every new field refuses with a reason until the re-review
  admits it.

## Tests

Per repo test rules — one file per unit, flow tests across several units through the exported seed entry, a journey
under `test/msb/journeys` (sizes in the PR table below). Each PR pins the fixture and flow expectations it changes
and leaves the rest at today's recorded values.

PR 1:

- `internal/sandbox/transfer/opencode2_policy_test.go`, `opencode2_transfer_flow_test.go`: the reviewed local shape
  admits exactly `{type:"local", command:[non-empty argv of plain strings]}` with the turn-off boolean; refusals per
  member (`environment` as today, `cwd` as today's walk refusal, `codemode`, `timeout`, `protocol`, unknown
  `pool`) and across spellings; a local entry under a reviewed server's name goes through the dispatch edge; a
  `disabled: true` entry is a runnable candidate shown as off; an empty or missing `command` refuses, and the
  shape requires the argv. Fixtures: a command-only local entry (imports after the offer), the documented
  `mcp-local.jsonc` (stays at PR 1's "leave out" outcome — `environment` refuses `value-outside-domain` and `cwd`
  stays in the user tier).
- `import_line_test.go` / `import_review_test.go` / effect tests (`setting_effect_test.go`, the opencode2 row
  tests): the command line shows argv whole (`npx -y @modelcontextprotocol/server-everything`); a command that
  cannot be shown whole yields no `Commands`; `ReferencesOmittedEntry` for a permission rule that names a left-out
  server.
- `internal/sandbox/hookcheck/runner_test.go` (the per-command variant the PR adds beside the hook checks;
  `hookcheck_test.go`'s hook cases stay exact): the node-family and workspace rules — an `npx`-leading argv is
  runnable with `NeedsNode`, `deno` blocks with the image reason,
  `node ~/tools/fix.js` blocks with "names a file outside the sandbox" (the path walk fires before the family), a
  workspace-relative `./tools/x.js` and a bare word stay runnable, and `..`, `x/..`, `a/../b`, an absolute outside
  path, and `~`/`$HOME` block; an empty argv is not runnable.
- `internal/firstrun/seed_commands_test.go` (new) + `seed_commands_flow_test.go`: the question before the lock, the
  dry run the hooks offer already runs, per-command selection, node through `ImportNodeSettings`,
  non-terminal/`--yes` behaviour, saved `mcp.**` patterns never preselect, the new callback absent from
  `acceptEveryLaterOffer`'s dry runs.
- `internal/firstrun/seed_programs_test.go` + `seed_summary_test.go`: the per-profile agent with no scripts
  directory (the claude-code fixtures keep theirs), the command-decided entries hidden from the summary, and the
  missing-program notes on the runnable lines.
- `cmd/agents-sandbox/cli_run_options_test.go` / `import_summary_test.go`: the question text (offer, blocked list,
  per-choice flow, per-kind clause), the covered summary.
- `policy_rows_contract_test.go` / `policy_rows_test.go` + `opencode2_policy_test.go` save cases: the fixed groups
  and the save-rule additions, and the write-back comparison mode for the new row.
- `internal/sandbox/analyser/managed_config_strict_test.go` (`describeConsents` wording, display bounds) and the
  analyser integration/provisioning cases for the new kind; `writeback_test.go` conflict slots.
- `internal/firstrun/documented_configs_flow_test.go`: the pinned `opencode2/mcp-local.jsonc` fixture keeps
  today's outcome (entry left out, `environment` named) and the `opencode2/formatter.jsonc` boolean keeps
  "decide formatter" — PR 1 changes neither fixture's expectation.

PR 2:

- `opencode2_policy_test.go` / `opencode2_transfer_flow_test.go`: the `cwd` row contract (`.`, `./x`, bare words and
  `/workspace` admit; `..`, `x/..`, a `..` escape, `~`, `$HOME`/`${HOME}`, an absolute path outside `/workspace`
  including `/tmp`, and a remote server's `cwd` stays user-tier) and the `environment` row contract (`LOG_LEVEL:
  "info"` imports, `MCP_API_KEY: "{env:MCP_API_KEY}"` imports as written and is not a secret dependency,
  `${…}` refuses with a reason to write `{env:NAME}` because opencode2 sends it verbatim, and only `{env:NAME}`
  is exempt from `Dependencies`/`RequiresEnvVars`, `PATH`/`NODE_OPTIONS`/path `LD_PRELOAD`/`npm_config_script_shell`
  import under the env rule, a token-shaped value, an opaque value and a non-string refuse as
  `excluded-path`/`value-outside-domain`, `{file:…}`/partial refs and a remote server's `environment` refuse as
  today); the documented fixture now imports whole and the pinned flow expectation flips (the command question's
  asks join the flow, and `acceptingEveryQuestion` answers `SelectCommands`).
- `opencode2_commands_test.go` / `seed_commands_test.go` / `seed_commands_flow_test.go` / `cli_run_options_test.go` /
  `import_line_test.go`: the offer line, per-command question, summary line and consent name the admitted `cwd` and
  `environment` entries; an unshowable detail is blocked/refused; a literal environment credential never enters the
  offer, summary or managed config, and a value matching a config credential is withheld.
- `writeback_test.go`: new local server additions name `cwd`/`environment` in the consent; added/changed/removed
  entries and changed `cwd` refuse (`writeback-changed`); a `cwd` escape refuses `value-outside-domain`; a credential
  or unshowable detail refuses and is never printed or written.
- `managed_config_strict_test.go`: the consent wording names the admitted environment entries and cwd; a local
  environment reference adds no `RequiresEnvVars`; the write-back conflicts cover the added/changed entry.
- `runner_test.go` unchanged from PR 1 (the `cwd` containment lives beside the local-server rows and moves no
  hookcheck rule); the `strict-opencode2-commands` journey extends its existing steps: the sleep entry carries `cwd`
  and `environment`, the offer names them, the managed scope holds them, and the spawned process runs with `/workspace`
  as cwd and `LOG_LEVEL=info` in its environment.

PR 3:

- `opencode2_policy_test.go` / `opencode2_transfer_flow_test.go`: the formatter entry row admits a non-empty
  `command` with `extensions`/`disabled` and refuses `environment` and an empty argv; an entry without `command` of
  a known built-in name refuses (widening), of an unknown name is harmless, and a `disabled: true` one restricts;
  the whole-table note's per-entry narrowing in `setting_part.go`'s effects; `OmittableEntries` names entries.
- `import_line_test.go` / `import_review_test.go` / `setting_effect_test.go`: the formatter entry lines (command,
  extensions, switched-off marker), the per-entry `leftOutFormatters` warning, `ReferencesOmittedEntry` unchanged.
- `cli_run_options_test.go` / `import_summary_test.go`: the per-kind formatter clause, the extensions shown, the
  narrowed summary note ("names only the entries that truly cannot run").
- `policy_rows_contract_test.go` / `policy_rows_test.go` + save cases: the per-entry comparison and consent kind
  (`describeConsents`), the conflict slot for `formatter.<key>`.
- `internal/firstrun/documented_configs_flow_test.go`: a fixture for the docs' formatter table (a command entry
  imports after the offer; a prettier-style override without `command` refuses; `formatter.jsonc` keeps today's
  outcome) — pinned in this PR.

Journey (`test/msb/journeys/strict_opencode2_commands.go`, modeled after `strict_claude_seed.go`), extended per PR:

1. PR 1: the import offers the entries; the journey accepts two commands, declines one, and the blocked entry is
   named with its reason on the question. The managed config holds only the accepted entries; the declined one and
   its path are absent from the per-slug snippet. The MCP entry is a runnable command that holds the process open
   (`["sleep","60"]`); opencode2 connects local servers at attach, so after the TUI is ready the journey asserts
   that `/api/mcp` lists exactly the accepted servers and that the VM runs the sleep process (`pgrep`). Verified
   2027-01-01 in `strict_opencode2_commands.go` on 2.7.0.
2. PR 1: a later `run` with the unchanged host file imports nothing (the import-once rule): the journey captures
   the per-slug scope before the second run, sees no command question, and asserts the scope unchanged. PR 2 adds
   no new step but extends the existing ones: the sleep entry carries `cwd: "."` and `environment` (`LOG_LEVEL` and a
   `{env:MCP_API_KEY}` reference), the offer line shows the detail, the managed scope holds both fields, and the spawned
   process's `/proc/<pid>/cwd` is `/workspace` with `LOG_LEVEL=info` in `/proc/<pid>/environ`. The documented-example
   import pins at the fixture and flow level too.
3. PR 3: the session's turn writes a text file; the imported formatter
   (`{"command":["cp","journeys-formatted.txt","$FILE"], "extensions":[".txt"]}`, in the base `available` list, no
   node) rewrites it; the journey reads the file's content from `/workspace`, the way `strict_claude_seed.go` reads
   its `claudeSeedFormattedContent`.

The JOURNEYS.md catalogue at the top of the file regenerates with `-args -update-catalogue`.

## PR-sized steps

Sizes are estimates (S < 200, M 200–500, L > 500 non-test lines). All land on main with strict transfer opt-in;
none is the default switch (#1227). Each PR updates `docs/learn-your-setup.md` and a `changelog.d/` fragment only
for the behaviour it lands.

| PR | Content | Size | Entries |
|---|---|---|---|
| 1 | The reviewed local MCP row and the dispatch edge, the per-profile `hookcheck` agent (no scripts directory), the node-family and workspace rules with path containment, the commands offer (runnable classification, per-kind wording, needs warnings, node through `ImportNodeSettings`), disabled entries through the offer, the per-part `coveredSettings`, the offer callback in `acceptEveryLaterOffer`, the write-back consent kind and analyser wording, `docs/learn-your-setup.md` ("opencode2 MCP servers and plugins", "Settings that run a program"), a `docs/learn-mode-flows.md` line, the [config transfer] additions (local row, consent, no saved pattern), the changelog fragment, and the journey. Covers the MCP acceptance bullet. Safety review. | L | #1407 |
| 2 | `cwd` and `environment` under the reviewed local shape (`cwd` contained in `/workspace`; environment entries by `secretshape.IsConfigEnvEntry`, whole `{env:NAME}` as written and excluded from secret dependencies, `${NAME}` refused with a reason to write `{env:NAME}`, `{file:…}` refused; literal credentials never printed), so the documented `mcp-local.jsonc` example imports whole; the flow and fixture expectations flip; the offer/summary/consent name what is admitted; write refusing tests; the journey's existing steps extended. | S–M | #1407 |
| 3 | The `formatter` entry row, per-entry parts (`OmittableEntries`, effects, `leftOutFormatters`), the per-kind formatter wording and extensions on the offer, entries without a command classified per the row (widening refuses), the narrowed whole-table note, the write-back consent kind and conflict slot for `formatter.<key>`, fixtures/tests, docs, the journey's formatter step, changelog. Covers the formatter acceptance bullet. | M | #1407 |
| 4 | Scripts for commands no shell reads — reuse the `hookScripts` screen for argv commands (the copy / screen / unsure-secret question exists in `hookScripts` + `check`), the scripts directory as a per-profile fact (PR 1's agent seam carries it), and the #1458 step-M piece for the MCP commands. | M | #1458 step M, #1407 reuse |
| 5 | Codex `notify` rides the same machinery in its own small PR. | S | reuse |
| 6+ | Optional extensions, one small PR each: `{env:NAME}` in `command` argv (declared-only, the screen claude-code's secret offer uses), `codemode`/`timeout`/`protocol` per their re-review, and claude-code's `mcpServers` entries made runnable once PR 4 shapes the shared offer. Each waits for the current-release evidence review. | S each | follow-ups |

## Maintainer decisions

1. **Consent without a terminal.** Interactively declined commands are left out and the rest imports, matching a
   declined hooks answer; `--yes` and a non-terminal run refuse the whole unit and name the settings holding
   unconsented commands, the exact behaviour today's non-interactive seed has for every not-recommended setting
   (recommended, no new mechanism). Alternative: a non-interactive run imports the rest with the commands left
   out — softer, and it diverges from the claude-code behaviour a user of both agents can compare.
2. **Per-command question vs summary-only.** One hooks-shaped question (all / none / each) before the summary
   (recommended); alternative: keep them in the import summary as `askAlways` lines with consent per line — which
   changes the summary shape for opencode2 more and drops the first-impression simplicity.
3. **Formatter per-entry parts vs. selecting inside the table** (PR 3). Per-entry parts (recommended: uniform with
   MCP entries and `ReferencesOmittedEntry` naming). Alternative: keep the whole table as one part and prune inside
   it with a `KeptHooks`-style transfer request, which couples the run-level consent to a pruned-table boundary.
4. **`environment` and `cwd` timing.** PR 1 refuses both with today's reasons; PR 2 admits them (recommended: the
   documented example then imports whole, and the `environment` rule reuses `secretshape`'s env-table machinery
   instead of a new shape set). PR 2 admits a whole `{env:NAME}` as written (the server expands it from the VM
   env, nothing secret travels) and refuses `${NAME}`, which opencode2 sends verbatim, with a reason to write
   `{env:NAME}`; alternatives — a declared-reference rule like the provider env names, whose host-covering check
   does not fit a local server's environment, or refusing references and leaving the documented example
   unimported — are declined.
5. **`disabled: true` (or `enabled: false`) on a local entry.** The entry holds a runnable candidate and goes
   through the commands offer even when disabled; declined, it is left out and named (recommended: another config
   layer, such as a project config in the checkout, can switch the command on, so harmless-without-consent would
   import a command the user never saw). Alternative: import the entry harmlessly and warn in the summary.
6. **Node offer reuse.** One node question decides the import group of the node-needing commands; "no" leaves them
   out with the needs lines (recommended, matches hooks). The runnable family stays `{node, nodejs, npm, npx}` —
   the widest change the series makes — because the documented server command is `npx -y …` and the offer names the
   npm install; the alternative (limit the family to a plain interpreter call of a workspace script) would refuse
   the documented command until a later PR.
7. **Claude-side reuse.** Keep the shared path agent-agnostic from the start (the seam change does); the claude-code
   `mcpServers` entries become runnable in a later small PR once PR 4 shapes the shared offer.
8. **Empty `command`.** Refuse (recommended) — the runtime accepts the entry but marks it failed (`MCP server
   command is empty`) and spawns no process, so the import refuses the entry with a reason; alternative: import
   it harmlessly.
9. **Scope vs #1408.** Keep LSP out, as the hub's postponed line does, until a re-review finds commands running on
   the current release line.
10. **Workspace-relative arguments.** Admit in PR 1 (recommended): for both settings the working directory is the
    workspace, a verified fact, and the checkout bind already exposes it to the VM, so a relative word adds no
    exposure the VM does not have. The containment normalizes (`path.Clean`) and refuses any `..` segment —
    including a bare `..` and a trailing `x/..`, which today's `hostPath` regex does not match — because a
    formatter runs from the file's own directory and the base is not static, so a `..` cannot be judged. Alternative:
    keep `hookcheck`'s conservative block and wait for the evidence review — the offerable formatter set then
    shrinks to node-inline commands and image programs.
11. **Formatter entries without a command.** Refuse the widening case (recommended; the checked facts — extensions
    defaulting to the built-in's, `enabled = builtIn && !entry.command ? …` — make it a change of what runs, not a
    rest). Alternative: classify it harmless and rely on the summary warning.
12. **Consent kinds and rendering.** A new kind per setting (local server command, formatter entry command) whose
    `Integration` holds the exact command text (quoted argv, no raw control characters) rendered through
    `describeConsents`. Consent is never asked on a shortened command: a command the screen cannot show whole, or
    that the import would withhold as credential-like, refuses the write-back as it is refused on import. A
    disabled entry's consent says it is switched off and another config layer can switch it on. Alternative:
    reuse `ConsentMCP`'s wording, which names a *remote* server and prints the raw string unbounded.
13. **`coveredSettings` granularity.** Key on the exact part paths the commands offer decided (recommended: a
    top-level key would hide reviewed remote servers and harmless entries under the same `mcp`/`formatter` key
    from the summary); alternative: leave the summary listing to the offer alone.

## To verify with a run before writing rows

- The opencode2 release as the runner image installs it (`internal/agent/opencode2_release.go` resolves through the
  update API's `latest` channel) against the pinned review facts — the 2027-01-01 run installed 2.7.0. If the
  release's `mcp`/`formatter` schema moved, the re-review runs first.
- The migration case on a real config: whether an enabled-only legacy entry the host actually holds is dropped
  from the merged config (the docs diagnostic says so; a fixture test in `documented_configs_flow_test.go` pins the
  naming) — still unverified.
- Whether opencode2 connects a local server at attach or at the first tool use — verified: at attach (see the
  facts above).
- The formatter entry env mechanics: what a built-in parent's `environment` merge does when the parent entry itself
  is absent from the host config (a fixture test, PR 3) — still unverified.
- What a `{env:NAME}` value in `environment` expands to when the variable is absent in the VM, and whether a
  launcher env-file value reaches the spawned server through `extendEnv` — verified: empty string with the key
  set, and the launcher env-file value reaches the serve process and is inherited through `extendEnv: true` (a
  secret-file value was not separately probed; see the facts above).
- The journey's concrete assertions — file contents, the in-VM process state, the catalogue entry — are what the
  PRs run and record; `strict_opencode2_commands.go` is PR 1's result.
