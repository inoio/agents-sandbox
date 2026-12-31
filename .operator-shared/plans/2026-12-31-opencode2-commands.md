---
description: 'Plan for #1407 (opencode2): reviewing runnable local MCP server and formatter commands in the strict import, with per-command consent, needs warnings, the shared program check, and the script import for commands no shell reads as a later PR.'
read_if: 'Working on #1407 or #1458 step M: opencode2 `type: "local"` MCP entries or a `formatter` table in the strict import, the per-command consent question, or a local command an opt-in seed leaves out.'
---

# Runnable opencode2 commands in the strict import (#1407)

The issue asks for the last piece of the "learn from my host setup" first impression on opencode2: a user whose host
config starts local MCP servers and formats files gets those commands offered to run in the VM, one confirmation
each, and everything else is named with the reason. The plan states the smallest useful first increment and the
steps it leaves out. Strict transfer stays opt-in (`experimental.learn-mode` + `experimental.strict-config-transfer`);
nothing here moves the default (#1227). Today, a local MCP slot (`mcp.servers.<id>` or legacy `mcp.<id>`) is decided
per entry in the import summary only after the user authorizes the entry
(`mcpNameDecision`/`unreviewedRow`/`mcpServerEffect` in `internal/sandbox/transfer/opencode2_policy.go`), and a
`formatter` table refuses as a whole (`{"formatter":{"x":{"command":["y"]}}}` walks `value-outside-domain`, per
`opencode2_transfer_flow_test.go`; the summary shows "your formatters do not run in the sandbox"). The claude-code
parts of #1374 (#1412, #1490) built the shared machinery this reuses: `ReviewHooks` in `transfer/hooks.go` already
reviews both the shell and the exec form (`hookcheck.Exec`), the hooks question selects all/none/each, `hookcheck`
greylists programs that must sit in the managed base image (`available`, `runsOtherCode`, `hostDesktop`), and the
Node-backed commands (script calls run by `node`) go through `NeedsNode` + the project Dockerfile offer
(`SeedOptions.ImportNodeHooks`, `ImportNodeSettings`, `cmd/agents-sandbox/hook_node.go`). What stays claude-specific
in the shared path is the seed's `hookcheck` agent built as `ClaudeCode` (`internal/firstrun/seed.go`) no matter
the agent and the script directories (`.claude/hooks`, `.codex/hooks`), and #1458's [step
M](2026-12-26-per-setting-selection.md#steps) names the scripts of commands no shell reads as the remaining piece.
The strict-default hub lists #1407 as postponed with #1408, and the default switch
[does not wait for it](2026-12-25-strict-default-readiness.md#criterion-for-the-default).

## Verified and unverified facts

Verified against the published sources (read 2026-12-31); no VM was run in this session:

- Pinned review version `v2.2.5`, commit `9bbb8ce18c80f099e0e448775f59d965ead40a21` (the commit the repo's policy
  rows cite), checked out locally.
- Tag `v2.7.0`: `packages/schema/src/config/mcp.ts` and `config/formatter.ts` are byte-identical with the pinned
  schema; the top-level config schema adds `identities`/`automations` fields the pinned walk ignores.
- The published pages [MCP servers](https://opencode.ai/docs/mcp-servers) and
  [formatters](https://opencode.ai/docs/formatters) (read on 2026-12-31, current release) document the same shapes,
  and name one extra local field, `pool`, that neither pinned schema carries, so the reviewed shape refuses it
  until the re-review admits it (`ci.yml`'s nightly `reviewed-releases` report and its `[Tracker] Strict transfer
  re-review` issue; see [CI pipeline](../specs/ci/ci-pipeline.md)).

**Unverified** until a real run: whether opencode2 connects a local server at attach or at the first tool use;
which in-VM surfaces (`/api/mcp` status or the stderr debug log) a journey can assert against the release the
image installs; what the runtime does with an entry whose `command` list is empty; which upstream log line names a
failed formatter or MCP server; whether a `{env:NAME}` inside a `command` element is expanded (the docs name the
substitution for `environment` only).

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
  entry.command : false)` — a new entry without a command never runs (docs: "cannot run"), and an override of an
  unknown name runs nothing. On a write, edit, or patch (`tool/plugin/write.ts`/`edit.ts`/`patch.ts`),
  `packages/core/src/formatter.ts` matches entries by the file's final extension (docs: case-sensitive, `.md`, no
  compound `.part.md` match), replaces `$FILE` in **every** element, and spawns argv from the workspace directory
  (`cwd: location.directory`, `extendEnv: true`); the first exit-0 formatter wins, a failing one is logged and
  skipped. The docs list the built-ins and their discovery conditions (`prettier` needs a project dependency and
  `npm.which("prettier")`, so the managed image, which lacks node, gives no built-in prettier).
- **Hooks and LSP.** opencode2's config has no `hooks` setting in v2 (pinned schema), so no hooks machinery applies;
  `lsp: true` is admitted today ("reads `lsp` and does nothing", v2.2.5). The v2.7.0 LSP schema grew a
  `command`-bearing `Server` entry like the formatter's — **unverified** whether a released build runs one; LSP
  stays out of this issue for the tracker.

## The policy rows (what the review decides)

New reviewed rows for opencode2, both spellings, worded so the [config transfer
spec](../specs/onboarding/learn-mode/config-transfer.md#reviewed-opencode-2-mcp-and-plugin-rows) can carry them
verbatim:

| Path | Reviewed shape | Seed | Write-back |
|---|---|---|---|
| `mcp.servers.<id>`, legacy `mcp.<id>`, any grammar-fitting name | Exactly `{type:"local", command:[plain strings]}`, optionally with the one turn-off boolean (`disabled`, or the v1 spelling `enabled`, which migrates to it). Other members (`cwd`, `environment`, `codemode`, `timeout`, `protocol`, `pool`, anything else) refuse the part with today's reasons (`unsupportedSetting` → `value-outside-domain`, `excluded-path` on a secret-shaped entry). | `disabled: true` (or `enabled: false`) is harmless — the entry imports, opencode2 connects nothing. With the server on, the entry runs a program (`mcpServerEffect` shape) and its command is the runnable candidate. | Unchanged group stays fixed; the first entry in an absent-or-empty slot needs consent naming the exact command; a competing integration still refuses; a session's changed `command` of an existing entry refuses. Extend `mcpConsent` and the `mcp` save group to the local shape. |
| `formatter.<key>`, one row per entry | `{command:[plain strings]}` and optionally `extensions:[strings]` and `disabled?: boolean`. `environment` refuses as for servers. | Entry with a `command`: runs a program, shown whole (candidate for the runnable set). An entry without a `command` is harmless — it keeps the built-in's behaviour for a known name ("cannot run" for an unknown name). A `disabled: true` entry restricts, with the per-entry version of today's warning about a formatter switched off that another config could switch on (`leftOutFormatters` becomes per entry). | `formatter.<key>` inherits the fixed exact comparison the `formatter` row carries today (`compareBelow`); the session adds or removes an entry under the same consent class as MCP and plugin integrations, naming the command; a changed `command` refuses. |
| `formatter` (boolean) | unchanged | `true` runs the built-ins (leave out advised), `false` restricts; the empty-table case imports as today. | unchanged. |

What the PR has to handle explicitly:

- A local entry under a **reviewed** server's name (Context7, GitHub) must not fall through the reviewed-server
  block's segmentation, whose inner rows name `command`/`cwd` as unevaluated paths — the entry-level decision
  dispatches on `type` (local → reviewed local shape; otherwise today's reviewed decision). Stated edge case with a
  test.
- Per-entry parts change `OmittableEntries` (per entry, where today the whole table is one entry) and the policy
  rows contract list (`policy_rows_test.go`'s "formatter: fixed, exact below" row and the mcp rows).
- No `learn.safe-key-patterns` entry is saved for commands: the reviewed row authorizes the shape, the interactive
  answer is the consent to run, and the write-back holds the baseline digest. A saved `mcp.**` pattern neither
  preselects a command nor answers the question (the hooks precedent: "a saved hooks pattern is ignored by every
  seed, [the pattern] still saved, since the write-back needs it").
- The user tier stays as today for the shapes the reviewed rows do not cover: a user who authorizes a path
  themselves still decides those entries in the summary. PR 1 does not change tier semantics, only the runnable
  set's consent question.

## Move what is claude-specific out of the shared path

The seed builds its hook scripts (`internal/firstrun/seed.go`)
with the claude-code `hookcheck.Agent` no matter which agent it runs for, and codex swaps that agent for its hooks.
The program check for a settings entry (`checkPrograms`/`checkCommand` in `internal/firstrun/seed_programs.go`)
reads that agent: `agent.Programs(command)` is agent-independent (the shell parse against the common
absent-programs list), `agent.Script` reserves claude-code's `.claude/hooks` and codex's `.codex/hooks` directories.
The plan puts the profile in charge: opencode2 gets a `hookcheck.Agent` with no scripts directory, so `checkCommand`
runs the shell-only parse, and the per-profile wiring replaces the claude-only default. PR 2 turns the scripts
directory into a per-profile fact.

## Runnable classification (reusing hookcheck)

The hooks reviews show exactly how the shared machinery classifies commands ([hooks
review](../specs/onboarding/learn-mode/config-transfer.md#claude-code-settingsjson)): `hookcheck.Command` for a
shell command, `hookcheck.Exec(program, arguments)` for the exec form (one rule set: the program must sit in the
managed base image's `available` list, must not be a runner of other code (`runsOtherCode`), a desktop driver, a
git alias, or an option that runs code; no word may name a host path; `shownText` hides text that looks like a
secret or does not fit). For opencode2 commands:

- **Runnable**, imported and asked about: `hookcheck.Exec(argv0, argv[1:])` returns no reason, **plus** the
  node-backed family — the same treatment hooks give their node script calls (runnable + `HookOffer.NeedsNode`, the
  Node question and Dockerfile offer decide): argv0 in the node family is runnable with `NeedsNode`, which the
  settings import already asks for with the same flow.
- **Blocked**, named with its reason on the commands offer: `hookcheck.Exec` returns a reason ("`deno` is not in the
  sandbox image", "names a file outside the sandbox", "runs other code"), the command cannot be shown whole, or a
  host path is in the args.
- **Workspace-relative arguments.** `hookcheck.Exec` treats `./tools/format.js` as a host path today, because a
  hook's working directory is not a reviewed fact. For these two settings it is: `mcp/client.ts` resolves a local
  server's `cwd` from the workspace and the formatter runs from the workspace, both verified above, and PR 1
  refuses `config.cwd`. So a relative word that stays under the workspace (`./x`, bare `journeys-formatted.txt`)
  reads a file of the checkout, and the plan admits it; `~`, `$HOME`, an absolute outside path, and `../` above
  the workspace stay blocked with "names a file outside the sandbox". This is a per-agent extension beside the
  node family, not a hooks change: hooks keep the conservative rule.
- **Advisory** needs (never blocking): the common `absentPrograms` list via `hookcheck.Agent.CommandNeeds`, shown
  on the offer's per-command lines exactly as `hookOffer` lines do today.

`hookcheck.Exec` blocks the host-path shapes (`~/tools/fix.js` in an argument gets "names a file outside the
sandbox", test-pinned in `hookcheck_test.go`); the workspace-relative admission above is the one relaxation the
verified cwd makes safe.

## User-visible behaviour

Interactive run under the existing gates (`run --learn`, or the setup menu, with `experimental.strict-config-transfer`
on, on a project the trust gate permits). Sequence per config file: the offers prompt before the lock like the hooks
and plugin questions; the commands offer joins them; then the import summary (no list of the parts the command
question decided; `coveredSettings` in `internal/firstrun/seed_summary.go` extends to the covered opencode2 keys),
and the fixed environment hint still appears in the summary (the existing `importedCommandEnvironmentHint` note).

The new question, in the shape of `selectRunnableHooks` (`cmd/agents-sandbox/commands_cli.go`), for a host config
holding the documented `mcp.servers.everything` entry *without* `environment`, a `deno-markdown` formatter, and a
node formatter whose script path names a host file:

```
~/.config/opencode/opencode.json holds commands for opencode2.

These cannot run in the sandbox and are left out:
  formatter.deno-markdown: deno fmt $FILE (deno is not in the sandbox image)
  formatter.localfix: node ~/tools/fix.js (names a file outside the sandbox)

These can run there:
  mcp.servers.everything: npx -y @modelcontextprotocol/server-everything
    needs node, which the default sandbox image lacks
  formatter.projectfix: node ./tools/format.js $FILE
    needs node, which the default sandbox image lacks

Import these commands? The agent runs them in the sandbox without asking; they see only the sandbox's
environment, not your host's variables.
  a) Import all - every command that can run there
  c) Choose     - decide command by command
  n) Import none - leave them on your host; the checks they perform are then missing in the sandbox
```

A formatter line names its entry path (`formatter.projectfix`), which carries the `extensions` the entry uses in
the config; the import summary shows the same command text as today's program settings, as argv with quoted words
(`command()` in `internal/sandbox/transfer/import_line.go`).

`c` names each runnable entry once (hooks' `chooseEachHook` shape) with its needs lines, and shows no value that
may look like a credential nor a command that cannot be shown whole — the same withhold rules the summary line
applies. Choosing `none` on a non-empty runnable set is declining. After the selection, the
node-needing entries go on to the Node question (`SeedOptions.ImportNodeSettings`, the `cmd/agents-sandbox/
hook_node.go` offer; the lines for the image come from `image.NodeBlock`); "no" leaves them out with their tells —
the same flow [settings that run a program](../../docs/learn-your-setup.md#settings-that-run-a-program) already
runs, with the provisions a node need gets in the question as it has for hooks.

Every imported command keeps the "runs a program" effect: never preselected, never part of the summary's default,
repeated in the before-writing warning line. The declined and blocked entries are left out and named in the
left-out report; nothing re-asks them on a later start.

Non-terminal and `--yes` (which clears `IsInteractive` in termio): no command offer, `ChooseSettings` stays nil,
and `refusalWithoutAsking` names the runnable commands and refuses the whole unit ("…run `agents-sandbox run
--agent <agent> --setup` in one to choose setting by setting"), as today for any not-recommended setting. A command
is never imported without a consent it was never shown ("A new arbitrary MCP command or prompt is not authorized by
accepting a confirmation"). A disabled local entry takes no consent: no command runs, so it is recommended like
any harmless setting and a unit that holds nothing else not-recommended imports without a question.

A command the review blocks stays out with its reason: either today's summary line for a part whose reviewed
shape fails (`environment` inside an entry, an unknown field such as `pool`, a missing `command`), or a line on the
offer (a blocked program, a host path). The summary's formatter note (`"; your formatters do not run in the
sandbox"` in `cmd/agents-sandbox/import_summary.go`, matched by the whole-table path) is rewritten for the
per-entry paths, so it names only the entries that truly cannot run.

After the import, the entries are managed config like any other; nothing re-asks on a later start (a second import
is the same limitation as today and I6's later work, out of scope).

## Files and settings

- Host files: the opencode2 unit members `~/.config/opencode/opencode.json` and `opencode.jsonc` under either the
  `opencode2/` or the legacy `opencode/` namespace (`ConfigSource` resolution unchanged).
- Reviewed settings: `mcp` under both spellings (native `mcp.servers.<id>`, legacy `mcp.<id>`) and the `formatter`
  table's entries per key.
- Stay refused and named, not reviewed under this issue: `environment` (both settings), `cwd`, `codemode`,
  `timeout`, `protocol` on servers; `environment` on formatter entries; unknown fields (including the docs' `pool`);
  the enabled-only legacy entries opencode2 itself drops; and the whole LSP table.

## Which programs run, and consent

| Program | Runs | Consent |
|---|---|---|
| An imported local MCP server's command | opencode2 in the VM spawns it when the server connects (`mcp/client.ts` spawn path — at attach or at the first tool use, **unverified**); argv, no shell, `extendEnv`. | Interactive per-command question; a session that later adds a *different* local server needs the save consent. |
| An imported formatter command | On every file the agent's write/edit/patch tools write, before the write completes (`formatter.ts`); argv, no shell, `$FILE` replaced. | Same. |
| The built-in formatters | Only where their discovery conditions hold (`formatter: true`). | Unchanged: import-review decision, no runnable offer in this PR. |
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
  word or a secret-named entry refuses in every case. A command whose text holds a credential the shape set does
  not know is not caught — the same residual risk the claude-code docs tell users to read scripts themselves for;
  the script import of PR 2 hooks the hook-script screen to the same text.
- **Write-back.** A command the session adds in the VM must not reach the per-slug managed config silently: the
  group is a fixed comparison and the first addition needs consent. Deletions and reordering refuse, as the spec's
  integration rules already state.
- **Formatter inheritance.** An entry without `command` that overrides a known built-in keeps the built-in's
  `environment` (e.g. `BUN_BE_BUN`) and only widens the extension set — the plan classifies it as harmless but the
  docs say that it widens which files are formatted.
- **Version drift.** Local-entry facts are pinned to v2.2.5; v2.7.0 adds `cwd` `~` expansion in the runtime, and the
  docs list `pool`, which the pinned schema refuses. Every new field refuses with a reason until the re-review
  admits it.

## Tests

Per repo test rules — one file per unit, flow tests across several units through the exported seed entry, a journey
under `test/msb/journeys` (sizes in the PR table below).

- `internal/sandbox/transfer/opencode2_policy_test.go`, `opencode2_transfer_flow_test.go`: the reviewed local shape
  admits exactly `{type:"local", command:[non-empty argv of plain strings]}` with the turn-off boolean; refusals per
  member (`environment`, `cwd`, `codemode`, `timeout`, `protocol`, unknown `pool`) and across spellings; a local
  entry under a reviewed server's name goes through the dispatch edge; a formatter entry row admits
  command/extensions/disabled and refuses `environment`; an entry without a `command` of a known built-in name is
  harmless, of an unknown name cannot run ("cannot run"); a `disabled: true` entry restricts. Fixtures: the
  documented `mcp-local.jsonc` minus `environment` (imports), with it (named refusal, the rest imports after
  leaving the part out), the docs formatter table (a command entry imports; a prettier-style override without
  command imports harmless).
- `import_line_test.go` / `import_review_test.go` / effect tests (`setting_effect_test.go`, the opencode2 row
  tests): the command line shows argv whole (`npx -y @modelcontextprotocol/server-everything`); a command that
  cannot be shown whole yields no `Commands`; the formatter entry effects and `ReferencesOmittedEntry` for a
  permission rule that names a left-out server.
- `internal/firstrun/seed_commands_test.go` (new) + `seed_commands_flow_test.go`: the question before the lock, the
  dry run the hooks offer already runs (the install would then succeed), per-command selection, node through
  `ImportNodeSettings`, non-terminal/`--yes` behaviour, saved `mcp.**` patterns never preselect.
- `internal/firstrun/seed_programs_test.go` + `seed_summary_test.go`: the per-profile agent with the claude-code
  fixtures (the hook-agent seam), the covered parts hidden from the summary, the missing-program notes on the two
  runnable lines and the narrowed formatter note.
- `cmd/agents-sandbox/cli_run_options_test.go` / `import_summary_test.go`: the question text (offer, blocked list,
  per-choice flow, `Import these commands?`), the covered summary, the narrowed formatter note.
- `policy_rows_contract_test.go` / `policy_rows_test.go` + `opencode2_policy_test.go` save cases: the fixed groups
  and the save-rule additions (consent for the first addition, refusal for a changed `command`), and the
  write-back comparison mode for the new rows.
- `hookcheck_test.go`: the node-family extension and the workspace-relative rule (an `npx`-leading argv is runnable
  with `NeedsNode`, `deno` is blocked with the image reason, `~/tools/fix.js` blocks, `./tools/format.js` and a
  bare workspace-relative word stay runnable, `../` above the workspace blocks, an empty `command` list is not a
  runnable candidate) beside the claude-code cases that stay exact.
- `internal/firstrun/documented_configs_flow_test.go`: pinned fixtures for `mcp-local.jsonc` without
  `environment` (imports), with it (the entry is left out and named), and the docs' formatter table.
- Journey (`test/msb/journeys/strict_opencode2_commands.go`, modeled after `strict_claude_seed.go`): a real VM and
  a project home.
  1. The import offers the entries; the journey accepts two commands, declines one, and the blocked `deno-markdown`
     entry is named with its reason on the question.
  2. The managed config holds only the accepted entries; the declined one and its path are absent from the
     per-slug snippet.
  3. The session's turn writes a text file; the imported formatter (`{"command":["cp","journeys-formatted.txt",
     "$FILE"], "extensions":[".txt"]}`, in the base `available` list, no node) rewrites it; the journey then reads
     the file's content from `/workspace`, the way `strict_claude_seed.go` reads its
     `claudeSeedFormattedContent`.
  4. The MCP entry is a runnable command that holds the process open (`["sleep","60"]`); the journey asserts, over
     the sessions the journeys harness opens, that the process was spawned. Whether the server connects at attach
     or at the first tool use decides where the assertion waits; the strongest status surface on the installed
     release (what `/api/mcp` or the stderr debug log report) pins that, **unverified** until run.
  5. A later `run` with the unchanged host file imports nothing (the import-once rule).
  The JOURNEYS.md catalogue at the top of the file regenerates with `-args -update-catalogue`.

## PR-sized steps

Sizes are estimates (S < 200, M 200–500, L > 500 non-test lines). All land on main with strict transfer opt-in;
none is the default switch (#1227).

| PR | Content | Size | Entries |
|---|---|---|---|
| 1 | Reviewed local MCP + formatter entry rows and parts (the dispatch edge, per-entry formatter parts), the per-profile `hookcheck` agent, the node family and the workspace-relative rule, the commands offer (runnable classification, needs warnings, node through `ImportNodeSettings`), the covered summary, `docs/learn-your-setup.md` ("opencode2 MCP servers and plugins", "Settings that run a program"), a `docs/learn-mode-flows.md` line, the [config transfer] additions (reviewed rows, consent, no saved pattern), the changelog fragment, and the journey. Covers both acceptance bullets. Safety review. | L | #1407 |
| 2 | Scripts for commands no shell reads — reuse the `hookScripts` screen for argv commands (the copy / screen / unsure-secret question exists in `hookScripts` + `check`), a per-profile command-scripts dir concept where the copies land (the hookScripts `ScriptsDir` becomes a per-profile fact), and the #1458 step-M piece for the MCP commands. Codex `notify` rides the same machinery in its own small PR. | M | #1458 step M, #1407 reuse |
| 3 | Optional extensions, one small PR each: `{env:NAME}` in command argv or `environment` (declared-only, the screen claude-code's secret offer uses), relative `cwd` from the workspace (against the running release's `~`-expansion difference, a documented note), `codemode`/`timeout`/`protocol` per their re-review. Each waits for the current-release evidence review. | S-M each | follow-ups |

## Maintainer decisions

1. **Consent without a terminal.** Interactively declined commands are left out and the rest imports, matching a
   declined hooks answer; `--yes` and a non-terminal run refuse the whole unit and name the runnable commands, the
   exact behaviour today's non-interactive seed has for every not-recommended setting (recommended, no new
   mechanism). Alternative: a non-interactive run imports the rest with the commands left out — softer, and it
   diverges from the claude-code behaviour a user of both agents can compare.
2. **Per-command question vs summary-only.** One hooks-shaped question (all / none / each) before the summary
   (recommended); alternative: keep them in the import summary as `askAlways` lines with consent per line — which
   changes the summary shape for opencode2 more and drops the first-impression simplicity.
3. **Formatter per-entry parts vs. selecting inside the table.** Per-entry parts (recommended: uniform with MCP
   entries and `ReferencesOmittedEntry` naming). Alternative: keep the whole table as one part and prune inside it
   with a `KeptHooks`-style transfer request, which couples the run-level consent to a pruned-table boundary.
4. **`environment` and `cwd` under the reviewed local shape.** Refuse both in PR 1 with today's named reasons
   (recommended). PR 3 re-opens `environment` for declared-only references and `cwd` for relative-from-workspace,
   with the `~` caveat the running release carries. Alternative: refuse only `environment` and admit a relative
   `cwd` now — no evidence review yet.
5. **`disabled: true` (or `enabled: false`) on a local entry.** Admit and classify it harmless (recommended: the
   entry imports as-is, opencode2 connects nothing, and refusing it would lose an import that otherwise works).
   Alternative: refuse both and require a hand edit in the managed snippet.
6. **Node offer reuse.** One node question decides the import group of the node-needing commands; "no" leaves them
   out with the needs lines (recommended, matches hooks). Alternative: per-entry prompts.
7. **Claude-side reuse.** Keep the shared path agent-agnostic from the start (the seam change does); the claude-code
   `mcpServers` entries become runnable in a later small PR once PR 2 shapes the shared offer.
8. **Empty `command`.** Refuse (recommended) — upstream turns it into a command list that runs nothing, so the
   import refuses the entry with a reason; alternative: import it harmlessly.
9. **Scope vs #1408.** Keep LSP out, as the hub's postponed line does, until a re-review finds commands running on
   the current release line.
10. **Workspace-relative arguments.** Admit in PR 1 (recommended): for both settings the working directory is the
    workspace, a verified fact, and the checkout bind already exposes it to the VM, so a relative word adds no
    exposure the VM does not have. Alternative: keep `hookcheck`'s conservative block and wait for the evidence
    review — the offerable formatter set then shrinks to node-inline commands and image programs.

## To verify with a run before writing rows

- The opencode2 release as the runner image installs it (`internal/agent/opencode2_release.go` resolves through the
  update API's `latest` channel) against the pinned review facts — the standard `make test-msb` prerequisites
  (nested virt, a Docker daemon) let a dev VM start a real session and read the installed release's config
  surfaces. If the release's `mcp`/`formatter` schema moved, the re-review runs first.
- The migration case on a real config: whether an enabled-only legacy entry the host actually holds is dropped
  from the merged config (the docs diagnostic says so; a fixture test in `documented_configs_flow_test.go` pins the
  naming).
- Whether opencode2 connects a local server at attach or at the first tool use (the journey's assertion depends on
  it).
- The formatter entry env mechanics: what a built-in parent's `environment` merge does when the parent entry itself
  is absent from the host config (a fixture test).
- The journey's concrete assertions — file contents, the in-VM process state, the catalogue entry — are what PR 1
  runs and records; this plan names their shape, not their results.
