---
description: 'Contract for who owns the learn-mode after-run - the invocation that started the session, the `learn-owner.lock` flock that proves a record has no live owner, `config learn` review ownership, and the next-run offer to continue a session a crashed launcher left behind.'
read_if: 'Working on learn-mode after-run ownership, the `learn-owner.lock` flock (`CaptureBaseline`, `ClaimSession`, `ErrSessionOwned`), `config learn` claiming a recorded session, or the next-run offer to continue or discard an unfinished session (`learn.OfferUnfinished`, `DiscardSession`, `ReviewCommand`/`RelearnCommand`).'
---

# After-run ownership

The **invocation that started the learning session owns the after-run**: `run --learn` performs it at teardown, in
that process, with that terminal. It is not hooked to VM detach, the reaper, or the idle timeout, because a VM is
one-per-checkout with several attachable clients and the last-detach path runs with an often-cancelled context.

**Ownership is a flock, not the record.** `CaptureBaseline` takes `learn-owner.lock` in the key's lock dir (under the
never-deleted `locks/` tree, so removing the key's state cannot unlink a held lock) before it records the session, and
holds it until the run closes, after the after-run. The kernel drops it however the launcher ends, so a record beside a
free lock is proof its owner is gone. Every actor on the record holds the lock while it acts on it: after selecting an agent,
`config learn` claims it before reading the record for review and holds it for the whole review; the start-of-run question reads the session
under it but asks without it, and its discard re-claims it and discards only the session it inspected. A learning run
waits briefly for the lock, so a brief holder does not refuse it, and is otherwise refused the session
(`ErrSessionOwned`): it takes no baseline, reviews nothing at its after-run, and neither records over nor clears the
owner's record. A run whose baseline failed for another reason gives the lock up at once and also leaves the record
alone, so an unfinished session it meant to continue stays reviewable. A run reports a continuation when its baseline
takes the session over, not at the question, since another launcher may consume the session in between; a replaced
session's saved capture is deleted only once the new record no longer names it. `config learn` reports a session
whose owner still runs instead of consuming it.

If the owning process is gone (killed harness, closed terminal), the session record stays in state and
`config learn` performs the same analysis later. A recorded session whose home volume has since been recreated is
reported and discarded, not analysed.

**An unfinished session is offered at the next run.** A launcher that ended before its after-run lost the network
observation (it lives only in that process) unless the run was cancelled cleanly, while the baseline in the record still
covers the agent's home. Before the next full `run` of the same checkout and agent (learn mode enabled, not a preview or
serve-only run), the launcher asks whether to continue learning (default), not now, or discard it; without a terminal it
prints the two pick-up commands instead (`agents-sandbox --agent <agent> --learn`, and
`agents-sandbox config learn --agent <agent>`). Continuing turns the run into a learning run
that keeps the session's start and baseline, so its after-run covers the home changes of both runs; an explicit
`--learn` continues without asking. Only a session whose observation was lost is continued: one saved for review is left
to `config learn`, and a learning run whose baseline replaces it warns then, under the owner lock, so a session another
launcher saved after the question is covered too. Everything is per `(checkout, agent)`: a session learned with one
agent is never offered to another, whose home and baseline differ. The offer looks under the checkout slug only: whether a
legacy slug's state is the checkout's to adopt is decided in prepare, so a pre-migration session is offered on the run
after its adoption.
`config learn` on a session whose observation was never saved, or whose capture has since been swept, says so and names
the `--learn` run that learns the network again; the review then covers the home only.
This is not a configurable dialog under `dialog-answers.md`: it appears only after a launcher ended mid-session, and
"discard" ends it.

If the run context is cancelled after the baseline is recorded, an active channel is stopped and its final observation
and proxy-log reference are persisted for `config learn`, without opening the interactive after-run prompt.

From the end of the attach until the exit prompt, when the capture is saved, a learning session holds back one Ctrl-C: a surplus press meant
for the harness would otherwise end the launcher and lose the capture. It prints a notice, cuts the reaper's wait for
active sessions short, and the exit prompt follows. The next Ctrl-C ends the launcher, so a stuck teardown stays
abortable, and a Ctrl-C while a launcher prompt waits (a raise offer, the exit prompt) keeps its default meaning.
SIGTERM is not held back.

The record lives in the per-`(checkout, agent)` home state, holding the session's start time, the home volume it was
taken against, the capture's path, and the baseline manifest — paths and a digest, never a value (invariant 3). The
capture path identifies one session even when multiple sessions start in the same Unix second. The after-run is owned by
the process that started the session, so it runs before the record is cleared and the capture deleted.
`config learn --agent` selects that agent's record for the current checkout. Without the flag, discovery counts every
agent with a recorded session and replays the sole one, or requires an explicit choice if several agents have one; the
configured agent is the fallback only when no session is pending, so a sole pending session for another agent is
reviewed without `--agent`. The review then claims the owner lock and reports a session whose owner still runs instead
of consuming it. A finding whose write failed is not consumed: the record and its capture stay so the review can be
retried, and a retry reanalyses the session — it may prompt again, be declined, or fail again, and the earlier partial
writes are not rolled back. A review on a non-interactive terminal analyses nothing: a session whose home volume was
recreated is still reported and discarded, and a still-reviewable session is kept with its capture, the command naming
the `config learn --agent` command that replays it interactively.
