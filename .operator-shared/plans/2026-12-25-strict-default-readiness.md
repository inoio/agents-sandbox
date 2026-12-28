---
description: 'Hub for making learn mode and the strict config transfer the default: the criterion, the save and import strands with their PR order, and what each open issue belongs to.'
read_if: 'Working on #1227, #1459, #1461 or the host import; releasing or defaulting `experimental.learn-mode` or `experimental.strict-config-transfer`; switching `provision-host-config` off; choosing the next learn PR.'
---

# Making learn mode the default (#1227)

The [goal](../specs/onboarding/learn-mode.md#intent) is that `provision-host-config: false` is enough. Safe means that no
host credential is in the VM. Until the criterion below holds, the user activates learn mode: with
`experimental.learn-mode`, or for one run with `run --learn` (I1). The first-run menu needs the setting.

## Criterion for the default

For claude-code, codex and opencode2, with `provision-host-config` off and the strict transfer on:

1. **Set up.** The import takes over the host's settings, instruction files and skills, or names what it leaves out
   and how to add it. Logins are not imported: the user signs in inside the sandbox. I1 to I5.
2. **Keep.** What a session sets up is there in a fresh home volume: models, preferences, unknown settings the user
   chose, a new provider with its key. Programs, codex's and claude-code's MCP servers, and a changed endpoint are named
   and added by hand. Save PRs 1 to 9 and 11, with a journey per harness.
3. **Safe.** No journey finds a host credential in the VM: in a new home volume, and after switching off a copy that I4
   recorded. For an older volume this cannot be proven; the user is told so and how to start with a new one. I4, I5.
4. **Current.** Policies are re-reviewed against the current releases (#1453), the docs match (#1456), and one release has
   shipped the strict transfer as opt-in, with the findings from it fixed.

Then the strict transfer becomes the default (#1227), and learn mode (#1528) after it or in the same release. pi (#1461) is the
first harness to follow, the others come later; until then they keep the heuristic transfer. Not needed: save PR 10,
I6, I7.

## Save strand (#1459)

The [save plan](2026-12-28-save-selection.md#prs) has the contents.

| PR | Size | Risk | Needs |
|---|---|---|---|
| 1 Keep rules added since the launch (#1520, in progress) | S | low | - |
| 2 One way to write | M | medium | - |
| 3 One secret source (#1518) | M | high | 2 |
| 4 Fixed by default | S | low | - |
| 5 Managed file format | S | low | - |
| 6 codex saves plain settings | M | high | 3, 4, 5 |
| 7 Save chosen parts | M | medium | 4 |
| 8 Selection on save | M | high | 6, 7 |
| 9 Unknown settings as chosen lines | S | high | 8, #1494 |
| 11 New providers for codex and claude-code | M | high | 8 |
| 10 codex security settings | S | high | 8 |

## Import strand

| PR | Size | Risk | Needs |
|---|---|---|---|
| I1 (#1521) `run --learn` activates learn mode | S | low | - |
| I2 (#1522) `--setup` copies instruction files | S | medium | - |
| I3 (#1523) Skills with scripts | M | high | I2 |
| I4 (#1524) Clean switch-off | M | high | - |
| I5 (#1525) Offer to switch the host copy off | M | high | I2, I3, I4 |
| I6 (#1526) Import again after host edits | L | high | save 5 and 7, I2 |
| I7 (#1527) Import for all repositories | M | high | I3; after I6 |

**I1.** `runoptions` refuses `--learn` without the setting today. The flag alone is enough for that run. `config learn` and
the offer to continue an unfinished session then also work without the setting when a session is recorded, else an
interrupted run could not be reviewed. `--setup`, the only way to a later import, keeps needing the setting; messages that
point to it say so.

**I2.** A reopened setup copies no instruction files today, and offers no import when the host has only those or the
config conflicts. It then copies each file or skill that has no managed copy, names the ones it keeps, and does so also
when the config conflicts with a managed one. A config that cannot be read still withholds them all, as on the first
run, since they cannot be checked for its credentials.

**I3.** A skill holding anything but Markdown is skipped whole today. It is offered with one yes or no per skill, default no,
that lists its files and says that its scripts run in the sandbox. Copied whole with its file modes, under the same
size limits and secret checks. A skill with a recognised secret or a link out of the home is still left out.

**I4.** With the switch off, every start deletes from the VM the config-format files that exist on the host, even if the
agent wrote them (pi's `keybindings.json`, opencode2's top-level files). A copied file since deleted on the host, and copied
instructions and skills, stay forever. Instead, the launcher records what the raw copy wrote, and switching off takes
that back once:

- Config and credential files get the main config's reconciliation (`configmerge.Reconcile`): every key the copy wrote
  goes, also one the agent changed, and the agent's own keys stay. A file that no longer parses cannot be reconciled and
  may hold a host credential, so it is removed and named.
- Instruction and skill files go if unchanged; changed ones are kept and named.
- A volume without a record gets today's removal once. That misses files since deleted on the host.

**I5.** After an import with the switch on, one question offers to write `provision-host-config: false` to the
repository's config and applies it to this run.

- It lists what only the raw copy supplies, from `ConfigFiles.Provisioned` after precedence, also for the
  repository's other agents, since the setting is not per agent. The default is yes only when that list is empty.
- A project config or the environment that sets `true` wins over that file, so it is named instead of written over.
- It promises only that the copy stops and that the recorded files are taken back. It says that this home volume may still
  hold host credentials, from a copy before I4 or stored elsewhere by the agent, and names the command for a new volume.
  Nothing resets the volume by itself. **To be confirmed:** telling the user is enough for older volumes.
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

## Order

- **Import before switching off.** Switching off first removes the copied settings from the VM's config at the next start.
  Until I5, messages name both steps in this order.
- **Import before the first save**, until I6.
- Save 1, 2, 4, 5 and I1, I2, I4 are independent. Run one PR per strand at a time: save 8 and I3, I5 to I7 share the
  import dialog's files, I2 and I3 the instruction copy.
- The opt-in release needs save PR 1. Everything else can follow it.

Behaviour PRs follow the save plan's [rules](2026-12-28-save-selection.md#rules-for-every-pr); I3 to I7 need a safety review.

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
| Save strand | #1459, #1520, #1518, #1494 (before save 9), #1423 (its third point, save 2) |
| Before the default | #1453, #1456, then #1227 |
| Watch | #1504: a sporadic 401 with imported keys, waiting for a microsandbox release |
| After the default | #1461 first, then the rest of #1405 and #1404 |
| Postponed | #1458 (its [remaining steps](2026-12-26-per-setting-selection.md#steps)), #790, #1477, #1493, #1424, #1500, #1349, #1434 (heuristic only), #1351, #1352, #1407, #1408 |
