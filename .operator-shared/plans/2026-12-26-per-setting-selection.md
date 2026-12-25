---
description: 'Design for choosing per setting what the strict import and the after-run save take over (#1458, #1459): dialogs, classification, security, PR steps, open questions.'
read_if: 'Working on #1458, #1459 or #1450; adding a classification to a `policyRow`; replacing the omission, declare, plugin or hook offers; a codex write-back policy.'
---

# Per-setting selection for the strict transfer

Covers the import of a host config (#1458) and the save after a session (#1459). Statements marked **unverified** were
not checked against the harness. Five points deviate from the issues or interpret them; they are the
[open questions](#open-questions), and the text assumes the recommended answers.

## The idea

The selection only ever **removes** settings from the candidate. What is left goes through today's strict walk
unchanged, and is written whole or not at all. The selection therefore needs no second authorization path, and a mistake
in a recommendation cannot let a credential through.

The one thing the dialog adds to a candidate exists already: consent to an unreviewed path (the declare offer).

## Import

One summary per config unit replaces the omission, declare and plugin questions, and later the hook question.

```
Import `~/.claude/settings.json` into the sandbox?

Take over:
   1  permissions.deny         Read(./.env), Bash(rm -rf *)      restricts the agent
   2  permissions.allow        Bash(npm test:*), Bash(git diff:*)
      model, theme, verbose, cleanupPeriodDays                   harmless
      ANTHROPIC_API_KEY        stored as a secret for api.anthropic.com

Leave out:
   3  permissions.defaultMode  bypassPermissions                 the agent then never asks
   4  statusLine               ~/bin/status.sh --short           runs a program
      apiKeyHelper                                               cannot be taken over: runs a program for a key

You decide:
   5  spinnerTips              false                             not reviewed
   6  fooPolicy                {"mode":"strict"}                 not reviewed

  a) Accept (default) - as listed; 5 and 6 are asked next
  c) Change           - enter the numbers to switch, such as `3 4`
  n) Import nothing
```

After `a`, each undecided setting is one question without a default:

```
`fooPolicy` = {"mode":"strict"}: agents-sandbox does not know this setting.
If it restricts the agent, leaving it out removes that restriction in the sandbox.
  t) Take over
  l) Leave out
```

- `c` reads numbers, switches those settings, and shows the summary again. No full-screen selection is needed;
  `termio.Prompter` has what it takes, except that `Select` needs a form without a default (Enter asks again).
- With more than five undecided settings, a first question offers to leave out all of them, listed by name. It is a
  separate answer, never part of `a`.
- Leaving out a restriction, or taking over what loosens or runs something, is repeated in one line before writing.
- When every setting is reviewed and recommended for taking over, there is no question, as today.
- The report afterwards names what was left out. The host file is never edited.
- Harmless settings collapse to their names in a list of more than ten. Everything else shows its whole value.

**What one setting is.** The smallest part that is safe to leave out alone, named by the policy:

| Part | Why not smaller |
|---|---|
| A provider entry with its endpoint and key | A key without its base URL would be scoped to the default host. Leaving out `ANTHROPIC_BASE_URL` alone would send a gateway key to `api.anthropic.com` |
| claude-code: each of the `allow`, `ask` and `deny` lists | Single rules are not worth a line each |
| opencode2: the whole permission block | Its order decides |
| Each MCP server, plugin and hook handler | As in the current offers |
| Any other setting | Its reviewed path; for an unreviewed table the topmost unreviewed path |

After the answers the reduced candidate is walked again. If something still refers to a part left out (a `model` of a
provider, a permission rule naming an MCP server), the dialog names both and returns to the summary.

**What cannot be chosen.** Credentials: they become secrets as today and are listed without a value. The separate
question before a host environment variable is read (secret offer) stays. A setting that must not be copied, such as
`apiKeyHelper`, can only be left out; if it is a reviewed restriction (a `deny` rule outside the accepted form), leaving
it out is asked on its own. A file that cannot be parsed, an ambiguous spelling, or a setting split across files refuses
the unit as today.

## Save after a session

The same summary, reached through "Review and save". It lists only what the session changed.

```
Save changes to codex's config? They apply to every later sandbox of this repository.
The agent can write this file, so check the values.

Save:
      model                    "gpt-5.5"  (was "gpt-5")
      model_reasoning_effort   "high"     (new)

Not saved unless you choose it:
   1  model_providers.acme     https://llm.acme.example/v1       new provider, key stored as ACME_API_KEY
   2  approval_policy          "never"  (was "on-request")       the agent then never asks

Cannot be saved:
      notify                   ["sh","-c","curl …"]              runs a program
      To keep it, add it to ~/.config/agents-sandbox/<repo>/codex/config.toml yourself.

  a) Accept (default)   c) Change   n) Save nothing
```

- "Save all" takes the "Save" group. Unreviewed settings are still asked, as are today's consents.
- A setting left out stays in the sandbox home and is not offered again until its value changes.
- The old value comes from the managed files when it still matches the baseline digest; otherwise the line says
  "changed".

Three groups, because the source is a file the agent writes:

| Group | Settings |
|---|---|
| Preselected | Reviewed and harmless |
| Selectable, off by default | New provider with its key; a model of a new provider; the reviewed MCP servers and plugins; an added `allow` rule, one line per rule; a mode that asks less; an unreviewed boolean or number |
| Never saved from here | Whatever runs a program (hooks, status line, MCP commands, `notify`, helpers); a changed endpoint of an existing provider; a removed or changed restriction; an unreviewed text, list or table |

An added restriction (`ask`, `deny`) is preselected.

## Classification

Each `policyRow` gets an effect, next to its decision, comparison and consent, so one definition covers all four:

```go
type settingEffect int

const (
	effectUndecided settingEffect = iota // no recommendation
	effectHarmless
	effectRestricts
	effectLoosens
	effectRuns
)
```

- The zero value asks. A row nobody classified, and a path without a row, never get a recommendation. A test requires an
  explicit effect on every row that admits a value.
- It may depend on the value: `defaultMode` restricts with `plan` and loosens with `bypassPermissions`. Such a row
  carries a function, as `consent` does.
- A short reason text goes with every effect except harmless.
- The recommendation follows from effect and direction in one function that all policies share. Policies hold no
  dialog text beyond the reason.

| Effect | Import | Save |
|---|---|---|
| Harmless | take over | save |
| Restricts | take over; leaving it out warns | save an added one; a removal is never saved |
| Loosens | leave out; reviewed `allow` rules and `acceptEdits` take over ([question 1](#open-questions)) | off by default |
| Runs a program | leave out | never |
| Undecided | ask | ask for a boolean or number, else never |

`OmittableEntries` becomes "the parts of this document", which every policy already computes for its servers.

## Restrictions agents-sandbox covers

A redundant restriction costs nothing in the VM, while a dropped one stays gone when a mount is added later: the import
runs once and does not look again. So it is recommended for **taking over**, with the note "not needed here: `~/.aws` is
not in the sandbox". Leaving it out is recommended only when keeping it breaks or hinders the agent in the VM, such as
a harness sandbox that cannot start there. Each such case is a reviewed row with its evidence. There are none in the
first version; whether codex's `workspace-write` works in the VM is **unverified** and is the first candidate.

Loosening a value (old and new shown) comes with the first case that needs it, not before.

## Network restrictions

| In the harness config | Offer | Exact? |
|---|---|---|
| A blocked host | Add it to `network.egress-deny` and leave the rule out | Stricter: applies to every program, and to the repository's other agents, since `agents.<agent>.network` has no deny list |
| Only listed hosts, or no network for commands | Take over the rule, and point to `run --learn`, which proposes a lock from the hosts actually used | No. The profile `none` with only those hosts would also cut off the model, the login and package downloads |
| A switch for a search the provider runs (codex `web_search`) | Take over | The VM network never sees it |

- The harness rule is recommended for leaving out only together with an accepted narrowing, or when the configured policy
  already blocks the host. Declining the narrowing keeps the rule.
- The narrowing is written to the per-slug config with the import and rolled back with it. The project config or an
  environment variable can override it; then the offer is not made and the rule is taken over.
- Which rules the harness enforces from inside the VM (claude-code `WebFetch(domain:…)`) is **unverified** and has to be
  shown before a row is added.

## Interaction with the existing mechanisms

- **Whole file or nothing** stays the rule for what is written: secrets first, then the reduced file, with today's
  rollback. Only what counts as "whole" changes.
- **Same content.** The dialog shows values, so consent covers them. The seed records a digest of each file at the
  question and refuses under the lock if a file changed. This replaces the fingerprints per entry. The save works on the
  bytes the analysis read and never reads the home again.
- **Declared patterns.** Taking over an unreviewed setting saves its pattern in `learn.safe-key-patterns`, as today,
  because the save needs it to hold the setting fixed. Once step 5 holds unchanged settings by digest, the dialog stops
  writing patterns; existing and hand-written ones keep working. A pattern answers the undecided question in later
  imports. It never answers for hooks or plugins.
- **Baseline.** Its format stays. A path whose digest equals the baseline is held without a question, reviewed or not;
  that is #1450. A changed path left out is held at the managed value and reported, also where #1450 would refuse: not
  saving it is as safe as refusing, and the other changes survive.
- **Writing a partial save.** With a managed snippet only selected leaves are patched in, so a setting left out keeps
  its managed value. A partly accepted `allow` list is the session's list reduced to baseline elements and chosen rules.
  Without a snippet the whole effect is written: additions left out are dropped, but the old value of a changed setting
  is unknown, since the baseline holds digests. That case refuses and names the file to create.
- **Remembered answers.** An import records nothing for settings left out; the managed copy lacks them. A save records
  each one left out as a `LearnDecline` over agent, path and value digest.
- **Without a terminal**, or with `--yes`: no selection. An import works if nothing needs a decision, else it is refused
  and names the settings. A save writes nothing.

Shown values are new: the specs forbid them in diagnostics today. The rule becomes: values appear only in the interactive
dialog, after the shape rules, never in a log, warning or refusal. A value that looks like a secret is shown as "hidden"
and cannot be taken over.

## Security of saving agent-writable content

A saved setting reaches every later VM of the repository, other clones included. The attacker is a prompt-injected agent
that prepares the config and waits for the user to press Enter.

| Attack | Answer |
|---|---|
| Hide a setting among many | Only reviewed harmless settings are preselected or collapsed. More than 20 selectable changes: none are offered, the file is named |
| Fake the dialog with control, bidi or line-break characters | Names and values are quoted and escaped; one that cannot be shown whole cannot be chosen |
| Use a setting we do not know that runs a command | Unreviewed texts, lists and tables are not selectable. A user who wants one adds it on the host |
| Persist code through a hook, MCP command or plugin | Never selectable; reviewed servers and exact plugin versions keep their consent |
| Redirect an existing key to another host | The endpoint of an existing provider is compared exactly and never saved |
| Combine two harmless answers | The effect after the selection (managed config plus chosen changes) is walked and compared again, not the session's file. Only settings equal to the baseline are exempt |
| Remove a `deny` rule | Held at the managed value, and reported |
| Change the file while the dialog is open | The content was read before; the baseline and the destination are checked again at commit, as today |
| Exploit habit | "Accept" can only save the first group |

What remains: an unreviewed boolean can loosen something under a harmless name. The user sees name and value and has to
answer that one question. An agent that encodes data in a reviewed value, such as a model name, is outside what this
boundary prevents, as today.

## codex

codex gets a `WriteBackPolicy` on the shared comparison, so the save code needs no codex branch. What it needs:

- Comparison and consent on the existing rows: `model_providers.<id>` as one part, `approval_policy`, `sandbox_mode`,
  and `web_search` as consents, sizes and display switches free.
- TOML in the patch code. The seed already encodes TOML; the per-slug file loses its comments, as JSON files do.
- State and `[hooks]` removed before comparing, as in the seed. Hook trust stays in the VM.
- A literal token becomes a secret and `env_key`, as in the seed. In the write-back direction this is new.
- The settings codex writes itself (`/model` and the like), recorded from a run of the reviewed release before the rows
  are written. That is the lesson of #1451.

`analyser.seedOnlyPolicy` and the "not saved" line go away with it.

## Steps

| # | Content | Size | Issue | Before |
|---|---|---|---|---|
| 1 | Effects on all rows, the parts of a document, the shared recommendation; no change in behaviour | M | #1458 | opt-in |
| 2 | Import summary in place of the omission, declare and plugin questions; file digest; `Select` without default | L | #1458 | opt-in |
| 3 | Hook handlers as lines of the summary, for claude-code; codex hooks keep their own question, since they are a separate file | M | #1458 | default |
| 4 | Network: blocked hosts to `egress-deny`; needs the evidence above | S | #1458 | default |
| 5 | Write-back holds unchanged and left-out settings instead of refusing | M, safety review | #1450 | default |
| 6 | claude-code rows for what it writes itself | S | #1451 | default |
| 7 | Save summary for opencode2 and claude-code, remembered answers | M | #1459 | default |
| 8 | codex write-back policy and TOML patch | L, safety review | #1459 | default |
| 9 | A journey per harness: change in the VM, select, save, next VM has it; an added hook is not saved | M | #1459 | default |

Order: #1452 (fixtures) first, then 1 and 2; 5 before 7, 7 before 8. If 2 exceeds about 600 lines without tests, the
plugin question moves to 3. #1448 shrinks to values that need a wider accepted range, and #1449 to the refusals that
remain (files that cannot be parsed, dependencies, runs without a terminal).

Not planned: a full-screen selection, choosing single `deny` rules, editing values in the dialog, a stored profile of
choices, and selection for harnesses without a policy.

## Open questions

1. **Are reviewed `allow` rules recommended on import?** #1458 says to leave out what loosens permissions. The rules are
   the user's own, they held on the host without a VM, and they import silently today; leaving them out makes the agent
   ask for every command. *Recommendation: take over `allow` rules and `acceptEdits`; leave out `bypassPermissions`,
   `auto`, `dontAsk` and codex `never`. When saving, always off by default.*
2. **Is a restriction agents-sandbox already covers recommended for leaving out?** #1458 says so.
   *Recommendation: no, take it over with a note, and leave it out only where it hinders the agent. A later mount would
   otherwise expose what the rule protected.*
3. **Is a list of allowed hosts translated at import?** #1458 wants the profile narrowed. *Recommendation: only blocked
   hosts; for allowed hosts point to `run --learn`, because an import does not know which hosts the agent needs.*
4. **Can an unreviewed text, list or table be saved from a session?** #1459 implies that everything shown can be chosen.
   *Recommendation: no, only booleans and numbers. It is the one place where the agent could get an unknown command
   confirmed.*
5. **May many undecided settings be left out with one answer?** The rule is that they are always asked.
   *Recommendation: yes, as a separate answer above five, with all names listed; never "take over all".*
