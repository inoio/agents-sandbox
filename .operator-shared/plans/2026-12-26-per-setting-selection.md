---
description: 'Design for choosing per setting what the strict import takes over (#1458): decisions, dialog, classification, network restrictions, remaining steps.'
read_if: 'Working on #1458; adding a classification to a `policyRow`; changing the import summary; offering a Dockerfile addition for an imported program; translating blocked hosts to `egress-deny`.'
---

# Per-setting selection for the strict import

Covers the import of a host config (#1458). Saving after a session is governed by the
[config transfer spec](../specs/onboarding/learn-mode/config-transfer.md).
Statements marked **unverified** were not checked against the harness.

## Decisions

- An import can take a command whose script is not copied: only when the user actively chooses it, with a warning, never
  preselected or part of "accept".
- `bypassPermissions`, claude-code `auto` and codex `never` are left out by default. The VM protects the host, not the
  workspace, the secrets the agent may use or the hosts it may reach.
- The user decides about every setting. Recommendations are preselected.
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

## Classification

Each `policyRow` has an effect next to its decision:

| Effect | Import |
|---|---|
| Harmless | take over |
| Restricts | take over |
| Loosens | leave out; reviewed `allow` rules and `acceptEdits` take over |
| Runs a program | leave out |
| Undecided (zero value) | ask |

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

Translating **blocked** hosts to `network.egress-deny` is decided, but is a step of its own ([steps](#steps)):

- The run options, network policy included, are built before the setup menu opens, and the policy takes effect when the
  VM is created. Writing the key in the menu would leave the importing run without the block.
- Existing deny entries have to survive, and a project config can replace the per-repository list.
- The harness rule is taken over in any case, so a block that is not yet effective or could not be written loses
  nothing.
- It is stricter than the original: it holds for every program and every agent of the repository, and the offer says so.
- Which rules the harness enforces from inside the VM (claude-code `WebFetch(domain:…)`) is **unverified**.

The step therefore blocks neither release.

## Steps

The import summary and the import of programs are done
([contract](../specs/onboarding/learn-mode/config-transfer.md#import-summary)). Neither of these is needed for the default:

- Scripts of commands no shell reads (MCP servers, codex `notify`). Variable detection is out of scope. M.
- Blocked hosts to `egress-deny`; needs the evidence above. L.

Not planned: a full-screen selection, choosing single rules on import, editing values in the dialog, a stored
profile of choices, hooks and plugins inside the import summary, and selection for harnesses without a policy.
