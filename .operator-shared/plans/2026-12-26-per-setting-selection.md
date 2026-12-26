---
description: 'Design for choosing per setting what the strict import and the after-run save take over (#1458, #1459): open questions, dialogs, classification, security, PR steps.'
read_if: 'Working on #1458, #1459 or #1450; adding a classification to a `policyRow`; replacing the omission or declare offer; offering a Dockerfile addition for an imported program; a codex write-back policy.'
---

# Per-setting selection for the strict transfer

Covers the import of a host config (#1458) and the save after a session (#1459). Statements marked **unverified** were
not checked against the harness. The text assumes the recommended answers to the open questions.

## Open questions

**1. Which "ask me less" settings does an import recommend?** Your own `allow` rules and `acceptEdits` are taken over:
they name what may run, or cover only file edits. The open part is the values that switch the question off altogether:

| Value | What the agent then does | Recommendation |
|---|---|---|
| claude-code `bypassPermissions` | Runs nearly everything without asking | leave out |
| codex `approval_policy = "never"` | Never asks. The launcher's default turns codex's own command sandbox off, so everything runs | leave out, unless the config also sets `sandbox_mode = "read-only"` |
| claude-code `auto` | A classifier decides instead of you | leave out, but see below |

Why leave them out although there is a VM: it protects the host. It does not protect the workspace, which is your real
checkout, nor the secrets the agent may use, nor the hosts it may reach. With `bypassPermissions`, a prompt-injected
agent can delete uncommitted work or push with your token, and nobody is asked. "Leave out" is only the default; one
key takes the value over.

`auto` is weaker ground: current claude-code releases start interactive sessions in `auto` when nothing is set
([permission modes](https://code.claude.com/docs/en/permission-modes)). Leaving it out therefore usually changes
nothing, and taking it over would be as good.

`dontAsk` is not in this group. It denies whatever would prompt, so it restricts and is taken over.

**2. Can a setting agents-sandbox does not know be saved from a session?** Example: the agent writes `hooks = true`
under codex's `[features]`. It looks like a harmless switch, but turns on code configured elsewhere;
`write_stdin_approval = false` may weaken a check. A number can be a credential. *Recommendation: no, whatever its type.*
The dialog names the setting and the host file to add it to. This is as strict as today.

**3. Is it enough, at first, to choose only where there is something to decide?** Example: `theme` and
`permissions.deny` are listed as taken over, without a number to switch them off. What can be chosen is in
[What can be chosen](#what-can-be-chosen). *Recommendation: yes.* Every removable setting needs its own check that
removing it widens nothing. #1458 asks for a choice for every setting; more can follow when somebody misses one.

**4. May the dialog describe an unknown value instead of showing it?** Example: `fooPolicy: a table with 1 entry,
line 14`. #1458 asks for the value. *Recommendation: describe it.* An unknown value can hold a password that no pattern
recognizes, and terminals get recorded and shared. Values of known settings are shown.

Decided: a restriction agents-sandbox already covers is taken over with a note; only blocked hosts are translated to
`network.egress-deny`; above five undecided settings, one separate answer leaves all of them out; a program missing in
the image leads to a Dockerfile offer on import.

## The idea

On import, the selection only **removes** settings from the candidate. What is left goes through today's strict walk
and is written whole or not at all, so a wrong recommendation cannot let a credential through. The dialog adds one
thing, which exists today: consent to an unreviewed path (the declare offer).

On save, the proposal is the managed config **plus the chosen reviewed changes**, not the session's file minus some.

## Import

One summary per config unit replaces the omission and the declare question. Hooks, plugins and the secret offer keep
their own questions.

```
Import `~/.claude/settings.json` into the sandbox?

Take over:
      permissions.deny         Read(./.env), Bash(rm -rf *)      restricts the agent
      permissions.allow        Bash(npm test:*), Bash(git diff:*)
      model, theme, verbose, cleanupPeriodDays                   harmless
      ANTHROPIC_API_KEY        stored as a secret for api.anthropic.com

Leave out:
   1  permissions.defaultMode  bypassPermissions                 the agent then hardly ever asks
   2  statusLine               line 9                            runs a program
      apiKeyHelper             line 3                            cannot be taken over: runs a program for a key

You decide:
   3  spinnerTips              false                             not reviewed
   4  fooPolicy                a table with 1 entry, line 14     not reviewed

  a) Accept (default) - as listed; 3 and 4 are asked next
  c) Change           - enter the numbers to switch, such as `1 2`
  n) Import nothing
```

After `a`, each undecided setting is one question without a default:

```
`fooPolicy` (~/.claude/settings.json, line 14): agents-sandbox does not know this setting.
If it restricts the agent, leaving it out removes that restriction in the sandbox.
  t) Take over
  l) Leave out
```

- `c` reads the numbers with `Prompter.Input`, switches those settings and shows the summary again. `Select` returns an
  empty default on Enter today; it needs a form that asks again.
- With more than five undecided settings, a first question offers to leave out all of them, listed by name. It is a
  separate answer, never part of `a`.
- Taking over what loosens or runs something is repeated in one line before writing.
- When everything is reviewed and recommended for taking over, there is no question, as today.
- Harmless settings collapse to their names. The whole summary, all groups included, is limited in lines and bytes;
  above the limit the import is refused and names the file.
- The report afterwards names what was left out. The host file is never edited.

### What can be chosen

"Can be listed" is not "is safe to remove". A policy names each removable part explicitly:

| Part | Note |
|---|---|
| What `OmittableEntries` names today | Its exceptions stay: opencode2's `formatter` table with a `disabled` entry is not removable, because another layer could switch that formatter on |
| An unreviewed setting | The topmost unreviewed path; taking it over needs the consent of today's declare offer |
| A value that switches questions off (`bypassPermissions`, `auto`, codex `never`) | Without the line the launcher's or the harness's default applies, and the dialog names it |

- `bypassPermissions` and `auto` are outside the accepted values today, so the import refuses them. Leaving them out
  comes with the summary; taking them over needs the wider value list of #1448.
- Everything else is taken over: harmless settings, restrictions, opencode2's ordered permission blocks (`permissions`,
  `permission` and those per agent), and a provider with its endpoint and key. Codex's `model_provider` belongs to
  `model`, since it decides where the requests go.
- Removal happens in **all** files of the unit before any reference is resolved. Otherwise a `model` could be accepted
  against a provider just removed from another file. If something still refers to a removed part, the dialog names both
  and returns to the summary.
- The answers hold for the files seen. If one changes or a new one appears before the lock, the import refuses.
- Credentials cannot be chosen. A file that cannot be parsed, an ambiguous spelling, or a setting split across files
  refuses the unit as today.

### Settings that run a program

If the user takes one over and the image lacks the program, the import offers to add it to
`.agents-sandbox/Dockerfile`, with the mechanism the hook import uses for Node (`cmd/agents-sandbox/hook_node.go`):

- Without a project Dockerfile the launcher shows the file and asks whether to create it, and records it as approved. On
  "no" the setting is left out.
- An existing Dockerfile is never edited. The setting is imported and the lines to add are shown.
- The launcher knows install lines only for programs in a reviewed table; today that is Node. For another program it
  names what is missing, as for hook scripts.
- A program is not enough if the setting calls a host script such as `~/bin/status.sh`. Scripts are copied only from the
  directories the hook import reads; for any other the line says "its script is not copied" and cannot be taken over.

On save this changes nothing: whatever runs a program is not saved from a session.

## Save after a session

The same summary, reached through "Review and save". It lists what differs from the launcher's configuration, which can
include an edit from an earlier session.

```
Save changes to codex's config? They apply to every later sandbox of this repository.
The agent can write this file, so check the values.

Save:
      model                    "gpt-5.5"  (was "gpt-5")
      model_reasoning_effort   "high"

Not saved unless you choose it:
   1  approval_policy          "on-request"  (was "untrusted")   the agent then asks less often

Not saved from here:
      notify                   runs a program, and the agent could have written it
      features.hooks           agents-sandbox does not know this setting
      model_providers.acme     base URL changed: your key would go to another host
      To keep one of them, add it yourself to ~/.config/agents-sandbox/<repo>/codex/config.toml.

  a) Accept (default)   c) Change   n) Save nothing
```

| Group | Settings |
|---|---|
| Save | Reviewed and harmless; an added restriction (`ask`, `deny`) |
| Not saved unless you choose it | A model that moves to another provider; an added `allow` rule, one line per rule; a changed permission mode |
| Not saved from here, with the reason per line | Whatever runs a program; a changed endpoint of an existing provider; a removed `ask` or `deny` rule; everything unreviewed |

- "Not saved from here" is a decision about the source, not a defect of the setting: the same line in a host file can be
  imported.
- "Save all" takes only the first group; the second is still asked.
- What is not saved stays in the sandbox home for now. The next start applies the launcher's settings again and can
  replace it; the dialog says so.
- A declined proposal is remembered as a whole, as today. Remembering single settings would also silence a value that
  returns in another context, such as with a different provider.
- **First version:** if the session added a provider with a key, an MCP server or a plugin, today's question about the
  whole proposal stays. Providers follow in step 8; servers and plugins keep their own consent.

## Classification

Each `policyRow` gets an effect next to its decision, comparison and consent, so one definition covers all four:

| Effect | Import | Save |
|---|---|---|
| Harmless | take over | save |
| Restricts | take over | save an added one; a removal is never saved |
| Loosens | leave out; reviewed `allow` rules and `acceptEdits` take over | off by default |
| Runs a program | leave out | never |
| Undecided (zero value) | ask | never |

- A row nobody classified, and a path without a row, get no recommendation. A test requires an explicit effect on every
  row that admits a value.
- The effect judges the change **including what applies without the setting**. Without `sandbox_mode`, codex gets the
  launcher's `danger-full-access`; without `defaultMode`, claude-code gets the harness's default, often `auto`. So
  `default`, `plan` and `dontAsk` restrict, and codex `never` depends on `sandbox_mode`.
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

Translating **blocked** hosts to `network.egress-deny` is decided, but is a step of its own (L):

- The run options, network policy included, are built before the setup menu opens, and the policy takes effect when the
  VM is created. Writing the key in the menu would leave the importing run without the block.
- Existing deny entries have to survive, and a project config can replace the per-repository list. If the block is not
  effective for the importing run, the harness rule stays.
- Two files are written, so a failure has to undo both or keep the harness rule.
- It is stricter than the original: it holds for every program and every agent of the repository, and the offer says so.
- Which rules the harness enforces from inside the VM (claude-code `WebFetch(domain:…)`) is **unverified**.

Until then nothing is lost, since the harness rule stays. The step therefore blocks neither release.

## How a save is built

Today `WriteBack` returns no result once a setting refuses, so "leave this one out" cannot be a filter behind it.

1. Start from the managed files as they are now. Unreviewed settings in them stay where they are and are never copied
   from the sandbox (#1450).
2. Add the chosen changes from the bytes the analysis read. The sandbox home is not read again.
3. Validate the result as a whole: references, the model's provider, both spellings, ordered groups. An unreviewed part
   that stays is exempt only from "is it reviewed", and only at its place in the managed file. If a chosen change refers
   to it, that change is not saved.
4. Check baseline and destination again at commit, as today.

Without a managed snippet the whole effect is written, and the old value of a changed setting is unknown because the
baseline holds digests. If anything would be left out there, the save refuses and names the file to create.

**Secrets belong to their provider.** Today the secrets found in the config are separate findings that "Save all" can
store, also when their provider is not saved. Once providers can be chosen, value, host, header and reference form come
from the same bytes as the provider line and are saved only with it. Other secret findings keep their own question.

**What the dialog shows.** The policy supplies the text for each line: the value for a reviewed setting within its
accepted values, true or false for a switch, otherwise name, type and line. For what is not saved, only name and reason.
An unsafe name becomes "entry N". Credentials found in the original files are hidden in every line, also when their own
setting was left out before. Everything is escaped; logs, warnings and refusals still carry no values.

**Without a terminal**, or with `--yes`, there is no selection. An import works if nothing needs a decision, else it is
refused and names the settings. A save writes nothing.

**Declared patterns** in `learn.safe-key-patterns` keep working, and taking over an unreviewed setting on import still
saves one, until the save no longer needs it (step 5).

## Security of saving agent-writable content

A saved setting reaches every later VM of the repository, other clones included. The attacker is a prompt-injected agent
that prepares the config and waits for Enter.

| Attack | Answer |
|---|---|
| Hide a setting among many | Only reviewed harmless settings and added restrictions are preselected. All groups count towards the display limit; above it nothing is offered |
| Fake the dialog with control, bidi or line-break characters | Text is escaped; what cannot be shown whole cannot be chosen |
| Use an unknown setting, a hook, an MCP command or a plugin to run code | Unknown settings and programs are never saved; reviewed servers and exact plugin versions keep today's consent and checks |
| Redirect an existing key to another host | A changed endpoint is never saved |
| Combine two harmless answers | The resulting config is validated as a whole, not each answer |
| Remove a `deny` rule | Stays at the managed value, and is reported |
| Change the file while the dialog is open | The content was read before; baseline and destination are checked again at commit |

An agent that encodes data in a reviewed value, such as a model name, is outside what this boundary prevents, as today.

## codex

codex gets a `WriteBackPolicy` on the shared comparison. First the reviewed settings without credentials:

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
| 1 | Effects and removable parts on the import rows, checked against the pinned releases; `dontAsk` accepted on import | M | #1458 | opt-in |
| 2 | Import summary for the omission and declare questions; removal across the whole unit; import journey | L | #1458 | opt-in |
| 3 | Programs: status line and Dockerfile offer | M | #1458 | default |
| 4 | claude-code rows for what it writes itself | S | #1451 | default |
| 5 | Save built from the managed config plus eligible changes | L, safety review | #1450 | default |
| 6 | Save summary for opencode2 and claude-code, reviewed settings without credentials, with an existing snippet; journey: save, restart, value is there; also "Save all", a declined provider key, and a refused edit beside an ordinary one | M | #1459 | default |
| 7 | codex save for reviewed settings without credentials; journey | L, safety review | #1459 | default |
| 8 | Providers with their key in the selection, codex included; journey | L, safety review | #1459 | default |
| 9 | Blocked hosts to `egress-deny`; needs the evidence above | L | #1458 | later |

#1452 (fixtures) comes first. #1448 shrinks to values that need a wider accepted range, `bypassPermissions` and `auto`
among them, and #1449 to the refusals that remain.

Not planned: a full-screen selection, choosing single `deny` rules, editing or loosening values in the dialog, a stored
profile of choices, hooks and plugins inside the summary, and selection for harnesses without a policy.
