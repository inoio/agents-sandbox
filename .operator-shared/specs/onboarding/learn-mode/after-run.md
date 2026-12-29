---
description: 'Contract for who owns the learn-mode after-run - the invocation that started the session, the `learn-owner.lock` flock that proves a record has no live owner, `config learn` review ownership, and the next-run offer to continue a session a crashed launcher left behind.'
read_if: 'Working on learn-mode after-run ownership, the `learn-owner.lock` flock (`CaptureBaseline`, `ClaimSession`, `ErrSessionOwned`), `config learn` claiming a recorded session, or the next-run offer to continue or discard an unfinished session (`learn.OfferUnfinished`, `ReviewCommand`/`RelearnCommand`).'
---

# After-run ownership

The **invocation that started the learning session owns the after-run**: `run --learn` performs it at teardown, in
that process, with that terminal. It is not hooked to VM detach, the reaper, or the idle timeout, because a VM is
one-per-checkout with several attachable clients and the last-detach path runs with an often-cancelled context.

**Ownership is a flock, not the record.** `CaptureBaseline` takes `learn-owner.lock` in the key's lock dir (under the
never-deleted `locks/` tree, so removing the key's state cannot unlink a held lock) before it records the session, and
holds it until the run closes, after the after-run. The kernel drops it however the launcher ends, so a record beside a
free lock is proof its owner is gone. `config learn` claims it before reading a selected session for review and holds it
for the whole review; the unfinished-session offer reads under it but asks without it, and discard re-claims it and
discards only the inspected session. The first-run eligibility check reads a state snapshot. Home recovery and replacement
commits use the separate home-state lock to update the volume binding and retire records for a superseded home atomically.
A learning run waits briefly for the owner lock, so a brief holder does not refuse it, and is otherwise refused the session
(`ErrSessionOwned`): it takes no baseline, reviews nothing at its after-run, and neither records over nor clears the
owner's record. A run whose baseline failed for another reason gives the lock up at once and also leaves the record
alone, so an unfinished session it meant to continue stays reviewable. A run reports a continuation when its baseline
takes the session over, not at the question, since another launcher may consume the session in between; a replaced
session's saved capture is deleted only once the new record no longer names it. `config learn` reports a session
whose owner still runs instead of consuming it.

If the owning process is gone (killed harness, closed terminal), the session record stays in state and
`config learn` performs the same analysis later. It opens the volume by the review's recorded name and rechecks the
session and home binding after the lookup. A mismatched or unresolved home reference, or a confirmed missing volume,
defers the review to a normal run's [home-volume resolution](../../volumes/home-volume-recovery.md). The pre-run offer also leaves an unresolved
session alone. Only a session that describes the resolved home is eligible for replay or continuation.

## Kept sessions

The live after-run keeps this run's record and its capture on **Later**, on a finding whose write failed, and on a review
or Save all that accepted none and left a proposal newly declined or otherwise unresolved (a non-interactive terminal
included), when this run recorded a session and the same record remains after the prompt. If another operation retired or
replaced the record while the prompt was open, it says the session was discarded, deletes this run's capture, and
names no review command; otherwise it names `config learn --agent <agent>`. The exit prompt omits **Later** when this run recorded no session, and
end-of-input then selects the default **Review and save**. Findings skipped only because their unchanged declines were
saved earlier do not by themselves keep the session. A passive run saves an empty observation then, so the next run does
not take its session for an unfinished one. **Discard**, an accepted finding with no failed writes, and a session with
nothing to accept end it.
`config learn` is the last review and ends the session whatever is accepted.

A normal run does not offer a kept session. It provisions the home as every run does, so a setting the
launcher provisions is back at its value before the review and cannot be proposed, and the review also sees what that
run changed. A run's startup sweep removes captures older than 30 days.

## Unfinished sessions

**An unfinished session is offered at the next run.** A launcher that ended before its after-run lost the network
observation (it lives only in that process) unless the run was cancelled cleanly, while the baseline in the record still
covers the agent's home. Before the next full `run` of the same checkout and agent (with or without the learn-mode setting, not a
preview or serve-only run), the launcher asks whether to continue learning (default), not now, or discard it; without a terminal it
prints the two pick-up commands instead (`agents-sandbox --agent <agent> --learn`, and
`agents-sandbox config learn --agent <agent>`). Continuing turns the run into a learning run
that keeps the session's start and baseline, so its after-run covers the home changes of both runs; an explicit
`--learn` continues without asking. Only a session whose observation was lost is continued: one saved for review is left
to `config learn`. Baseline capture checks again under the owner lock: a first-run learning choice leaves any review
that appeared since the menu alone, and a continuation only takes over an unfinished session on the resolved home.
An explicit `--learn` may replace a saved review and names that replacement when it takes the baseline. Everything
is per `(checkout, agent)`: a session learned with one
agent is never offered to another, whose home and baseline differ. The offer looks under the checkout slug only: whether a
legacy slug's state is the checkout's to adopt is decided in prepare, so a pre-migration session is offered on the run
after its adoption.
`config learn` on a session whose observation was never saved, or whose capture has since been swept, says so and names
the `--learn` run that learns the network again; the review then covers the home only.
This is not a configurable dialog under `dialog-answers.md`: it appears only after a launcher ended mid-session, and
"discard" ends it.

If the run context is cancelled after the baseline is recorded, the active channel stops and saves its capture without
opening the interactive after-run prompt. Both after-run paths attach the capture under the home-state lock only if the
same review still applies. The owner can also restore it if the state file is missing, without binding a home volume,
or if recovery already restored the same home without a review and cleared the pending marker. A capture the
transaction refuses is deleted and the run says so; one it fails to write stays, and the error names it. An after-run
that does not review a session says why. The live after-run opens a recorded session for review only when its home is
resolved; a matching legacy recovery marker alone does not establish that binding.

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
writes are not rolled back. A successful review clears the inspected record under the home-state lock only if it still
describes the current home, then deletes its capture. A review on a non-interactive terminal analyses nothing and keeps
the session and its capture, naming the `config learn --agent` command that replays it interactively when the home is
resolved.
