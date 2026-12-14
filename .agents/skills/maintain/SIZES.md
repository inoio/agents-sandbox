# Sizes

Size is an *effort* estimate: how much work the issue is. It is orthogonal to
category, state, and priority — a one-day fix can be `priority:critical`, and a
one-week feature `priority:low`.

Use only the labels that already exist on the repo:

| Label     | Meaning                | Typical shape                                            |
| --------- | ---------------------- | -------------------------------------------------------- |
| `size-xs` | Under half a day       | one condition or call site, with its test                |
| `size-s`  | About one day          | one unit or script, tests, a doc touch                   |
| `size-m`  | Two to four days       | a package change across its callers, tests, spec and docs |
| `size-l`  | Over a week            | several packages, a state or schema change, journeys     |
| `size-xl` | A tracker, not one job | an umbrella that must be decomposed before it has a size |

## Application rules

- **Propose with category, state and priority.** Size is part of the triage
  outcome, not a separate pass; it is applied only when the maintainer approves
  that row.
- **Size the named work, not the wish.** Estimate from the surfaces the issue
  names — packages, commands, scripts, specs, platform variants — and say which
  one drove the number.
- **At most one size.** Re-size only when the scope changed, and name what
  changed; the old label is removed rather than stacked.
- **Trackers are `size-xl`.** An umbrella keeps XL until it is decomposed; each
  split-off gets its own size.
- **Unset is a signal, not a default.** Leave size unset only when the scope is
  too unclear to estimate — the condition that also argues for `needs-info`.
- **A size is not a commitment.** It says how big the work is, not when it
  starts.

## Reading the rubric

Half a day is a localized change with a test. Over a week is work that touches
two or more packages plus a contract (a spec, a persisted schema, a CLI surface)
and the tests around all of them. `xs` and `s` dominate a healthy backlog, and
an `l` is worth questioning during triage: if its parts can land separately, it
is a tracker.
