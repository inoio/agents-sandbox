---
description: 'Design for choosing per setting what the strict import and the after-run save take over (#1458, #1459): decisions, dialogs, classification, security, PR steps.'
read_if: 'Working on #1458, #1459 or #1450; adding a classification to a `policyRow`; replacing the omission or declare offer; offering a Dockerfile addition for an imported program; a codex write-back policy.'
---

# Per-setting selection for the strict transfer

Covers the import of a host config (#1458) and the save after a session (#1459). Statements marked **unverified** were
not checked against the harness. The text and both example dialogs show the state after step 9 and assume the
decisions below.

## Decisions

- A save can take a changed endpoint of a provider that has a key, and an import a command whose script is not copied:
  only when the user actively chooses it, with a warning, never preselected or part of "accept".
- `bypassPermissions`, claude-code `auto` and codex `never` are left out by default. The VM protects the host, not the
  workspace, the secrets the agent may use or the hosts it may reach.
- The user decides about every setting. Recommendations are preselected.
- A setting agents-sandbox does not know can be saved from a session: with a warning, never preselected, never part of
  "accept".
- A setting that runs a program (hooks, `notify`, the status line, MCP commands) can be saved from a session, with a
  warning, never preselected, the command shown in full, and a Dockerfile offer for a missing program.
- Credential helpers (`apiKeyHelper`, `awsAuthRefresh`, `awsCredentialExport`) are taken over neither on import nor on
  save: they produce a real key inside the VM. Whoever needs one can set it up in an agents-sandbox startup hook, and
  the key then exists in the VM.
- The value of an unknown setting is described, and shown on request. Recognised secrets stay hidden.
- Your own `allow` rules, `acceptEdits` and `dontAsk` (it denies whatever would prompt) are taken over. A restriction
  agents-sandbox already covers is taken over with a note. Only blocked hosts are translated to `network.egress-deny`.
  Above five undecided settings, one separate answer leaves all of them out. A program missing in the image leads to a
  Dockerfile offer on import too.

## The idea

On import, the selection only **removes** settings from the candidate. What is left goes through today's strict walk
and is written whole or not at all, so a wrong recommendation cannot let a credential through. The dialog adds one
thing, which exists today: consent to an unreviewed path (the declare offer).

On save, the proposal is the managed config **plus the chosen changes**, not the session's file minus some.

## Import

One summary per config unit replaces the omission and the declare question. Every setting has a number and can be
switched; only what the strict walk refuses in any case is listed without one, with the reason. Hooks, plugins and the
secret offer keep their own questions, which already ask entry by entry.

```
Import `~/.claude/settings.json` into the sandbox?

Take over:
   1  permissions.deny         Read(./.env), Bash(rm -rf *)      restricts the agent
   2  permissions.allow        Bash(npm test:*), Bash(git diff:*)
   3  env.ANTHROPIC_API_KEY    stored as a secret for api.anthropic.com
      harmless: 4 model, 5 theme, 6 verbose, 7 cleanupPeriodDays

Leave out:
   8  permissions.defaultMode  bypassPermissions                 the agent then hardly ever asks
   9  statusLine               jq -r .model.display_name         runs a program
      apiKeyHelper             line 3                            cannot be taken over: produces a key in the VM

You decide:
  10  spinnerTips              true or false, line 12            not reviewed
  11  fooPolicy                a table with 1 entry, line 14     not reviewed

  a) Accept (default) - as listed; 10 and 11 are asked next
  c) Change           - enter the numbers to switch, such as `1 5-7`
  v) Show values      - also of 4-7, 10 and 11 (10 and 11 may contain a password or token)
  n) Import nothing
```

After `a`, each setting still undecided is one question without a default:

```
`fooPolicy` (~/.claude/settings.json, line 14): agents-sandbox does not know this setting.
If it restricts the agent, leaving it out removes that restriction in the sandbox.
  t) Take over
  l) Leave out
  v) Show value (it may contain a password or token)
```

- `c` reads the numbers with `Prompter.Input`, switches those settings and shows the summary again; a switched
  undecided setting is not asked again. `Select` returns an empty default on Enter today; it needs a form that asks
  again.
- With more than five undecided settings, a first question offers to leave out all of them, listed by name. It is a
  separate answer, never part of `a`.
- A choice that loosens, runs something or drops a restriction is repeated in one line, with its warning, before
  writing.
- When everything is recommended for taking over, the summary still appears, so that every setting can be switched. One
  Enter accepts it.
- Only harmless settings collapse to their names. The whole summary is limited in lines and bytes; above the limit the
  import is refused and names the file.
- The report afterwards names what was left out. The host file is never edited.

### What one number stands for

Every setting can be left out, except where the result would be invalid. A number covers the smallest part that is valid
alone:

| Part | Note |
|---|---|
| A provider with its endpoint, key and unreviewed options | One number: a key without its base URL would be scoped to the default host. Left out, the key is not stored |
| claude-code `allow`, `ask` and `deny` lists | One number each |
| opencode2's ordered permission blocks (`permissions`, `permission`) | One number per block, since the order decides. Blocks per agent go with `agent`, which is unreviewed as a whole |
| An MCP server | One number each |
| An unreviewed setting | The topmost unreviewed path; taking it over needs the consent of today's declare offer |
| Any other setting | Its reviewed path |

Where leaving a part out can have the opposite effect, the user can still do it, and the line says why it matters:

| Left out | Warning |
|---|---|
| A restriction | It is then missing in the sandbox |
| opencode2 `formatter` with a `disabled` entry | Another layer that switches formatters on would run that one again |
| A plugin list with a disabling `-name` entry | A plugin switched off here can be on again |
| A part another setting mentions, such as an MCP server in a `jira_*` pattern | Names both; the mention stays |

- What the walk refuses in any case (`env.ANTHROPIC_CUSTOM_HEADERS`, `apiKeyHelper`, a provider's `headers` inside its
  part) is listed without a number, with the reason.
- A setting that needs a part to be valid goes with it: a `model` or `model_provider` of a provider cannot stay without
  that provider. The dialog names both and returns to the summary.
- Without a line that loosens or restricts, the launcher's or the harness's default applies, and the dialog names it
  ([import summary](../specs/onboarding/learn-mode/config-transfer.md#import-summary)).
- codex `never` is outside the accepted values and is taken over with the consent for an unreviewed setting.
- Removal happens in **all** files of the unit before any reference is resolved. Otherwise a `model` could be accepted
  against a provider just removed from another file.
- The answers hold for the files seen. If one changes or a new one appears before the lock, the import refuses.
- A credential is never copied as a plain value: it is stored as a secret or left out with its part. A file that cannot
  be parsed, an ambiguous spelling, or a setting split across files refuses the unit as today.

### Settings that run a program

If the user takes one over and the image lacks the program, the import offers to add it to
`.agents-sandbox/Dockerfile`, with the mechanism the hook import uses for Node (`cmd/agents-sandbox/hook_node.go`):

- Without a project Dockerfile the launcher shows the file and asks whether to create it, and records it as approved. On
  "no" the setting is left out.
- An existing Dockerfile is never edited. The setting is imported and the lines to add are shown.
- The launcher knows install lines only for programs in a reviewed table; today that is Node. For another program it
  names what is missing, as for hook scripts.
- A program is not enough if the setting calls a host script such as `~/bin/status.sh`. Scripts are copied only from the
  directories the hook import reads. For any other the line says "its script is not copied". The setting is left out
  unless the user switches it on, and the warning says that the command fails in the sandbox if the file is missing.

The save makes the same offer for a program the user chose to save.

## Save after a session

The same summary, reached through "Review and save". It lists what differs from the launcher's configuration, which can
include an edit from an earlier session.

```
Save changes to codex's config? They apply to every later sandbox of this repository.
The agent can write this file, so check the values.

Save:
   1  model                    "gpt-5.5"  (was "gpt-5")
   2  model_reasoning_effort   "high"

Not saved unless you choose it:
   3  approval_policy          "never"  (was "on-request")       the agent then never asks
   4  features.hooks           true or false, line 8             agents-sandbox does not know this setting
   5  notify                   ["terminal-notifier"]             runs a program
   6  model_providers.acme     api.acme.com -> llm.example.net   your key would go to the new host

Not saved from here:
      mcp_servers.jira         line 21                           holds a token as plain text
      To keep it, declare the token in env.secret.yaml and add the server yourself to
      ~/.config/agents-sandbox/<slug>/codex/config.toml.

  a) Accept (default)   c) Change   v) Show values   n) Save nothing
```

Choosing a program or an unknown setting asks once more:

```
Save `features.hooks`? agents-sandbox does not know it. The agent wrote it, and it would apply to every later
sandbox of this repository. It may run a program or weaken a check.
  s) Save   n) Do not save   v) Show value (it may contain a password or token)

Save `notify`? The agent wrote it. This command would run in every later sandbox of this repository, without
asking again:
  ["terminal-notifier"]
`terminal-notifier` is not in the image.
  s) Save   n) Do not save
```

| Group | Settings |
|---|---|
| Save (preselected) | Reviewed and harmless; an added restriction (`deny`, and `ask` outside ordered blocks) |
| Not saved unless you choose it | A model that moves to another provider; an added `allow` rule, one line per rule; a permission mode that asks less often; a removed `ask` or `deny` rule; a setting agents-sandbox does not know; whatever runs a program; a new provider with its key; a changed endpoint of an existing one |
| Not saved from here, with the reason per line | A credential helper; a recognised secret as a plain value, other than a provider's key; a command that cannot be shown whole |

- "Not saved from here" always says how to keep the setting by hand.
- "Accept" saves only the preselected group, and so does "Save all" in the exit question.
- Saving an unknown setting stores its value and declares no pattern, so a later change to it is offered again. A value
  or table holding a recognised secret cannot be chosen. A credential no rule recognizes would be stored as written,
  which the warning names.
- What is not saved stays in the sandbox home for now. The next start applies the launcher's settings again and can
  replace it; the dialog says so.
- A declined proposal is remembered as a whole, as today. Remembering single settings would also silence a value that
  returns in another context, such as with a different provider.
- **Until step 9** programs are "not saved from here", and **until step 8** a changed endpoint and a new codex provider.
  Each policy names the paths it knows to run a program, with or without a reviewed row (codex's `notify`, for
  example), and steps 6 to 8 refuse them before the unknown-setting consent.
- **From step 6** a provider's secret is stored only if the provider it comes from is saved by the same choice, or the
  managed config already holds it with that endpoint and reference.
- **Until step 8**, if an opencode2 session added a provider with a key, today's question about the whole proposal
  stays. Reviewed remote MCP servers and plugins keep that consent afterwards too. Saving a provider waits because
  secrets are saved today independently of the choice about their provider, and codex's rewrite of the token setting
  breaks patching ([codex](#codex)).

### Saving a program

The command is shown in full. One that cannot be shown whole, or that holds a recognised secret, cannot be chosen. What
the hook import would reject or warn about (a host path, a program or variable the sandbox lacks) is a warning here. A
missing program leads to the [Dockerfile offer](#settings-that-run-a-program).

The command may call a file, and where that file lives limits what saving it achieves:

| Script | What a save does |
|---|---|
| In the harness's hooks directory in the sandbox home | It is read once, with the config, and passes the hook import's checks before it is shown: resolved inside that directory, size-bounded, text, no recognised secret. The checked bytes are the ones shown on request and copied to the managed `hooks/`. A script that fails, or a managed script with other content, leaves the hook not choosable, and nothing is overwritten |
| Elsewhere in the sandbox home | **Cannot be carried**: the file exists only in this sandbox's home volume. The command can still be saved, and the warning says that other sandboxes of the repository may lack the file, so a guarding hook would not guard there |
| In `/workspace` | Nothing to copy. The warning says that the file can change after the save: consent covers the command, not the content |

The save reads no scripts today, and codex writes nothing back for hooks: saving them means comparing `[hooks]` and
`hooks.json` into the managed `codex/hooks.json`. Hook trust stays in the VM, so codex asks again in a new home.

## Classification

Each `policyRow` gets an effect next to its decision, comparison and consent, so one definition covers all four:

| Effect | Import | Save |
|---|---|---|
| Harmless | take over | save |
| Restricts | take over | save an added one; a removal is off by default |
| Loosens | leave out; reviewed `allow` rules and `acceptEdits` take over | off by default |
| Runs a program | leave out | off by default |
| Undecided (zero value) | ask | off by default |

- In opencode2's ordered blocks the last match wins, so an added `ask` can override a `deny`. On save a changed block
  is preselected only if the change is added `deny` rules.
- A row nobody classified, and a path without a row, get no recommendation. A test requires an explicit effect on every
  row that admits a value.
- The effect judges the change **including what applies without the setting**. Without `sandbox_mode`, codex gets the
  launcher's `danger-full-access`; without `defaultMode`, claude-code gets the harness's default, often `auto`
  ([permission modes](https://code.claude.com/docs/en/permission-modes)). So `default`, `plan` and `dontAsk` restrict,
  and codex `never` restricts only beside `sandbox_mode = "read-only"`.
- An effect can depend on other settings (codex `never` and `web_search` on `sandbox_mode`, an opencode2 permission block
  on a block in another file of the unit), so it holds only while those survive the selection. Step 2 judges each line
  against what would be written, across the whole unit, and recomputes after every switch: with
  `sandbox_mode = "read-only"` left out, `never` loosens.
- Every effect except harmless has a short reason. One function shared by all policies derives the recommendation.
- Rows are checked against the pinned harness release before they get an effect.

## Restrictions agents-sandbox covers

A redundant restriction costs nothing in the VM, while a dropped one stays gone when a mount is added later, because the
import runs once. So it is taken over with a note: "not needed here: `~/.aws` is not in the sandbox". Leaving one out is
recommended only where it hinders the agent in the VM, as a reviewed row with evidence. The first version has none;
whether codex's `workspace-write` works in the VM is **unverified** and the first candidate.

## Network restrictions

The first version takes network rules over like any other restriction. For a list of allowed hosts it points to
`run --learn`, which proposes a lock from the hosts actually used: the profile `none` with only the listed hosts would
also cut off the model, the login and package downloads.

Translating **blocked** hosts to `network.egress-deny` is decided, but is a step of its own ([step 10](#steps)):

- The run options, network policy included, are built before the setup menu opens, and the policy takes effect when the
  VM is created. Writing the key in the menu would leave the importing run without the block.
- Existing deny entries have to survive, and a project config can replace the per-repository list.
- The harness rule is taken over in any case, so a block that is not yet effective or could not be written loses
  nothing.
- It is stricter than the original: it holds for every program and every agent of the repository, and the offer says so.
- Which rules the harness enforces from inside the VM (claude-code `WebFetch(domain:…)`) is **unverified**.

The step therefore blocks neither release.

## How a save is built

Today `WriteBack` returns no result once a setting refuses, so "leave this one out" cannot be a filter behind it.

1. Start from the managed files as they are now. Unreviewed settings in them stay where they are and are never copied
   from the sandbox. Built with #1450, with step 3 for the automatic changes: contract in
   [config transfer](../specs/onboarding/learn-mode/config-transfer.md#write-back-comparison).
2. Add the chosen changes from the bytes the analysis read. The sandbox home is not read again. A chosen removal
   deletes the key, which today's patch does not do; if another snippet or a default still sets it, the line names what
   applies instead.
3. Validate the result as a whole: references, the model's provider, both spellings, ordered groups. An unreviewed part
   that stays or was chosen is exempt only from "is it reviewed", and only at its own place. If a reviewed change
   refers to an unreviewed part that was not chosen, that change is not saved.
4. Check baseline and destination again at commit, as today.

Without a managed snippet the whole effect is written, and the old value of a changed setting is unknown because the
baseline holds digests. If anything would be left out there, the save refuses and names the file to create.

**Secrets belong to their provider.** Today the secrets found in the config are separate findings that "Save all" can
store, also when their provider is not saved. Once providers can be chosen, value, host, header and reference form come
from the same bytes as the provider line and are saved only with it. Other secret findings keep their own question.
All writes of a provider and its secret are checked before the first one: a shadowed declaration, or a name another
provider uses for another host or header, makes the provider not choosable. If a write fails, the earlier ones are
restored.

**What the dialog shows.** The policy supplies the text for each line: the value for a reviewed setting within its
accepted values, a command in full, the hosts of a changed endpoint, otherwise name, type and line. On request it shows
the value of an unknown setting, with the note that it may contain credentials. For what cannot be chosen, only name,
line and reason. An unsafe
name becomes "entry N". Recognised secrets are hidden in every line and on request, also when their own setting was left
out before. Everything is escaped; logs, warnings and refusals still carry no values.

**Without a terminal**, or with `--yes`, there is no selection. An import works if everything is recommended for
taking over, else it is refused and names the settings. A save writes nothing.

**Declared patterns** in `learn.safe-key-patterns` keep working, and taking over an unreviewed setting on import still
saves one, until the save no longer needs it (step 6). One exception: a base URL on an unreviewed host or with an
unreviewed path is asked at every import and never preselected, since a pattern names the setting's path, not its value,
and so cannot tell the URL that was approved from another
([contract](../specs/onboarding/learn-mode/config-transfer.md#endpoints-nobody-reviewed)).

## Security of saving agent-writable content

A saved setting reaches every later VM of the repository, other clones included. The attacker is a prompt-injected agent
that prepares the config and waits for Enter.

| Attack | Answer |
|---|---|
| Hide a setting among many | Only reviewed harmless settings and added restrictions are preselected. All groups count towards the display limit; above it nothing is offered |
| Fake the dialog with control, bidi or line-break characters | Text is escaped; what cannot be shown whole cannot be chosen |
| Use an unknown setting to run code or weaken a check | Never preselected or part of "accept"; a second question names the risk. The user can still save it |
| Use a hook or an MCP command to run code | Never preselected or part of "accept"; a second question shows the whole command and says where it will run. The user can still save it |
| Use a plugin to run code | Exact plugin versions keep today's consent and checks |
| Change a script after its command was saved | Managed scripts are copied from the bytes shown; a script in `/workspace` can change, which the warning says |
| Redirect an existing key to another host | Not saved until step 8; then off by default, with old and new host named |
| Combine two harmless answers | The resulting config is validated as a whole, not each answer |
| Remove a `deny` rule | Off by default, with a warning |
| Change the file while the dialog is open | The content was read before; baseline and destination are checked again at commit |

An agent that encodes data in a reviewed value, such as a model name, is outside what this boundary prevents, as today.

## codex

codex gets a `WriteBackPolicy` on the shared comparison. First the reviewed and unknown settings without credentials:

- TOML in the merge and patch code, which assume JSON today. The per-repository file loses its comments, as JSON files
  do.
- State and `[hooks]` removed from the baseline as well as from the session's file; today only the walk removes them.
- The settings codex writes itself (`/model` and the like), recorded from a run of the reviewed release.

Providers come after that. Saving turns `experimental_bearer_token` into `env_key`, while the patch looks the changed
setting up under its old name in the new document and would not find it. That needs a mapping from the old to the new
path, and the key's limit to the `authorization` header has to come from the provider line. Until then a new provider is
"not saved from here", and the existing secret offer keeps naming the line to add.

## Steps

Each PR that changes behaviour brings its journey.

| # | Content | Size | Issue | Before |
|---|---|---|---|---|
| 1a | Done. Effects on the import rows, checked against the pinned releases (claude-code: its documentation); `dontAsk` accepted on import ([contract](../specs/onboarding/learn-mode/config-transfer.md#effect-of-a-setting)) | M | #1458 | opt-in |
| 1b | Done. Parts and the warnings for leaving one out, including the effect of an MCP server by whether its entry runs a program, and of an ordered permission block as a whole ([contract](../specs/onboarding/learn-mode/config-transfer.md#parts-of-a-config)) | M | #1458 | opt-in |
| 2a | Done. What the summary lists for one choice, and removal across the whole unit, without the dialog ([contract](../specs/onboarding/learn-mode/config-transfer.md#import-review)) | M | #1458 | opt-in |
| 2b-1 | Done. What each line of the summary shows: name, line, value, value on request, stored secrets and authorized paths ([contract](../specs/onboarding/learn-mode/config-transfer.md#import-review)) | S | #1458 | opt-in |
| 2b-2 | Done. Import summary dialog for the omission and declare questions, with the defaults that apply without a setting and the check that the files did not change; import journey ([contract](../specs/onboarding/learn-mode/config-transfer.md#import-summary)) | L | #1458 | opt-in |
| 3 | Done: import of programs, with notes, Node offer, the status line's script and a fixed environment reminder for imported commands ([contract](../specs/onboarding/learn-mode/config-transfer.md#import-summary)). Left: scripts of commands no shell reads (MCP servers, codex `notify`); variable detection is out of scope | M | #1458 | default |
| 4 | claude-code rows for what it writes itself | S | #1451 | default |
| 5 | Done with #1450: unreviewed settings left out, dependent changes withheld, result validated. Left for step 6: chosen changes and removals, which need the dialog, and refusals that still stop the whole save (a changed compared or user-declared setting, a credential helper) | L, safety review | #1450 | default |
| 6 | Save summary for opencode2 and claude-code, reviewed and unknown settings without credentials, with an existing snippet; journey: save, restart, value is there; also "Save all", a declined provider key, and a refused edit beside an ordinary one | M, safety review | #1459 | default |
| 7 | codex save for the same settings; journey | L, safety review | #1459 | default |
| 8 | Providers with their key and changed endpoints in the selection, codex included; journey | L, safety review | #1459 | default |
| 9 | Saving programs: hooks, `notify`, status line, MCP commands; scripts, codex `hooks.json`, Dockerfile offer; journey | L, safety review | #1459 | default |
| 10 | Blocked hosts to `egress-deny`; needs the evidence above | L | #1458 | later |

#1452 (fixtures) comes first. Step 2a needs steps 1a and 1b, 2b-1 needs 2a, and 2b-2 needs 2b-1. Step 6 needs 2b-2, 4 and 5, and steps 7 and 8 build on it; the codex
part of 8 needs 7. Step 9 needs 3, 6 and 7. #1448 is done; #1449 shrinks to the refusals that remain.

Not planned: a full-screen selection, choosing single rules on import, editing values in the dialog, a stored
profile of choices, hooks and plugins inside the import summary, and selection for harnesses without a policy.
