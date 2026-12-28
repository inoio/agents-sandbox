---
description: 'Hub for making learn mode and the strict config transfer the default: the criterion, the save and import strands with their PR order, and what each open issue belongs to.'
read_if: 'Working on #1227, #1459, #1461 or the host import; releasing or defaulting `experimental.learn-mode` or `experimental.strict-config-transfer`; switching `provision-host-config` off; choosing the next learn PR.'
---

# Making learn mode the default (#1227)

The [goal](../specs/onboarding/learn-mode.md#intent) is that `provision-host-config: false` is enough. Safe means that no
host credential is in the VM. Until the criterion below holds, the user activates learn mode: with
`experimental.learn-mode`, or for one run with `run --learn` or `run --setup`. The first-run menu without flags needs
the setting.

## Criterion for the default

For claude-code, codex and opencode2, with `provision-host-config` off and the strict transfer on:

1. **Set up.** The import takes over the host's settings, instruction files and skills, or names what it leaves out
   and how to add it. Logins are not imported: the user signs in inside the sandbox. I4, I5.
2. **Keep.** What a session sets up is there in a fresh home volume: models, preferences, unknown settings the user
   chose, a new provider with its key. Programs, codex's and claude-code's MCP servers, and a changed endpoint are named
   and added by hand. Save PRs 1 to 9 and 11, with a journey per harness.
3. **Safe.** No journey finds a host credential in the VM with a new home volume. Switching the host copy off offers one
   for an existing volume; a user who keeps the old one has been told what it may hold. I4, I5. Host cleanup through bind
   mounts is #1538.
4. **Current.** Policies are re-reviewed against the current releases (#1453), the docs match (#1456), and one release has
   shipped the strict transfer as opt-in, with the findings from it fixed.

Then the strict transfer becomes the default (#1227), and learn mode (#1528) after it or in the same release. pi (#1461) is the
first harness to follow, the others come later; until then they keep the heuristic transfer. Not needed: save PR 10,
I6, I7.

## Save strand (#1459)

The [save plan](2026-12-28-save-selection.md#prs) has the contents.

| PR | Size | Risk | Needs |
|---|---|---|---|
| 5 Managed file format | S | low | - |
| 6 codex saves plain settings | M | high | 5 |
| 7 Save chosen parts | M | medium | - |
| 8 Selection on save | M | high | 6, 7 |
| 9 Unknown settings as chosen lines | S | high | 8, #1494 |
| 11 New providers for codex and claude-code | M | high | 8 |
| 10 codex security settings | S | high | 8 |

## Import strand

| PR | Size | Risk | Needs |
|---|---|---|---|
| I4 (#1524) New home volume on switch-off | M | high | - |
| I5 (#1525) Offer to switch the host copy off | M | high | I4 |
| I6 (#1526) Import again after host edits | L | high | save 5 and 7 |
| I7 (#1527) Import for all repositories | M | high | after I6 |

**I4.** Switching the host copy off takes nothing back out of an existing home volume: the launcher keeps no record of
copied files and removes none, so today's per-start removal of host-named config files goes. At a start with the switch
off, on a volume that may have had the copy (state marks the volumes that never did), it says that the volume may hold
host credentials and, after the user confirms, starts with a new one, as `volume reset` does. A second confirmation
removes the old volume and names what goes with it: sessions, logins, changes made in the sandbox. `--yes` answers
neither. Non-interactive, and while the VM runs, it only warns and changes nothing.

**I5.** After an import with the switch on, one question offers to write `provision-host-config: false` to the
repository's config and applies it to this run, which leads into I4.

- It lists what only the raw copy supplies, from `ConfigFiles.Provisioned` after precedence, also for the
  repository's other agents, since the setting is not per agent. The default is yes only when that list is empty.
- A project config or the environment that sets `true` wins over that file, so it is named instead of written over.
- `config harden` offers the same switch-off today without checking for an import; it shows the same list.

**I6.** A managed copy blocks a second import today, so a user who saves a session first cannot import afterwards. The
import records what it took over. A later one lists the settings and files that changed on the host since, and patches
the chosen ones with the save strand's writer. What a session or the user changed in the managed copy is not
preselected. A start whose host config differs from the recorded import says so in one line.

**I7.** The summary offers "for all repositories" beside the default, this repository. Config, secrets, patterns and
instruction files then go to the user-wide directory, under a lock of its own. Existing files there are not replaced. The
question says that every repository gets them, secrets included, and that a repository's own config wins. Saves stay per
repository. For opencode2, a new user-wide `opencode2/` makes every scope stop reading the legacy `opencode/` directory, so
the choice is refused while the user config, any repository's directory in it, or this checkout still uses one. The question
says that other checkouts were not checked.
"For all repositories" means user-wide, with no group directory as a target (#1555). The question says that a group's
config wins over it, as a repository's own does.

## Order

- **Import before switching off.** A new home volume has none of the copied settings. Until I5, messages name both steps
  in this order.
- **Import before the first save**, until I6.
- Save 1, 2, 5 and I4 are independent. Run one PR per strand at a time: save 8 and I5 to I7 share the import
  dialog's files.
- The opt-in release needs save PR 1. Everything else can follow it.
- From slice 1 of the group scopes (#1554) until #1555, learn mode and seeding do not see group secrets, so a per-slug
  secret they write can override a group's without a warning. A release in that state, and the default switch (#1227),
  waits for #1555 or documents the gap.

Behaviour PRs follow the save plan's [rules](2026-12-28-save-selection.md#rules-for-every-pr); I4 to I7 need a safety review.

## Changing the defaults

- `experimental.strict-config-transfer: false` keeps working with a warning for one minor release
  ([deprecation policy](../specs/conventions/deprecation-policy.md)); then the heuristic goes for harnesses with a policy.
- A breaking-change fragment, which also says that a user with no managed config sees the setup menu once more, because
  claude's `settings.json` and codex's `hooks.json` enter the source hash. A session open across the upgrade has no
  baseline and does not save its config changes.
- The specs drop the per-run `harness-unsupported` message, which no production caller emits.

## Open issues

| Where | Issues |
|---|---|
| Save strand | #1459, #1520, #1494 (before save 9), #1423 (its third point, save 2) |
| Before the default | #1453, #1456, then #1227 |
| Watch | #1504: a sporadic 401 with imported keys, waiting for a microsandbox release |
| After the default | #1461 first, then the rest of #1405 and #1404 |
| Separate | #1538: host cleanup through bind mounts |
| Postponed | #1458 (its [remaining steps](2026-12-26-per-setting-selection.md#steps)), #790, #1477, #1493, #1424, #1500, #1349, #1434 (heuristic only), #1351, #1352, #1407, #1408 |
