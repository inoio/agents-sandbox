---
description: 'Contract for the opt-in mid-session memory supervisor that grows a project VM''s live memory target before the guest hits its limit — the growth threshold, the 5% proportional step, the auto-grow ceiling versus the boot maximum, the host-available guard, the enable and make-permanent offers, and the interaction with the post-attach OOM proposal.'
read_if: 'Working on mid-session memory auto-grow (the sample callback into the pressure watcher, the `SandboxResizer` role, the `autogrow` policy unit, the shared live-resize applier), the `memory-autogrow.enabled`/`memory-autogrow.max` config keys, the derived auto-grow ceiling, or the post-attach "enable auto-grow" and "make permanent" offers; or diagnosing a VM whose memory grew without the config changing, a growth that stopped at the ceiling, or a next-run memory decrease.'
---

# Mid-session memory auto-grow

## Intent

The launcher repairs a memory limit after it is hit: the in-session pressure watcher plus the
guest OOM line drive a "raise --memory?" proposal
(`specs/resources/resource-limit-proposal.md`). That is repair. A memory-heavy step inside a
session — a parallel test run, a `docker build`, a language server — can still OOM-kill a process
before the user ever sees the offer.

This contract adds the policy half of live resize: an **opt-in** supervisor that grows the VM's
live memory target during the session, with lead time and hysteresis, so the guest gets capacity
before it kills the work. It is the policy counterpart to the tracked convergence evidence
(#917); the repair proposal remains the fallback when the supervisor cannot act.

Each supervisor is **grow-only in the changes it submits** and **live**: it changes the guest's
`MemTotal`, never a saved launcher config value, and never submits a target below the basis it
verified with the live-limit reread. Another client, or the next launch's reconcile, can still
lower the live limit (§4, §8). Persisting a grown value is a separate, explicit answer after the
session.

## Goals

- Raise the live memory target before the guest reaches the point where it sizes an allocation
  against the limit.
- Bound every raise by an explicit auto-grow ceiling that is separate from the creation-time
  theoretical maximum.
- Never fight the repair path: one set of thresholds, one persistence path, no double offers.
- Be silent while the attach owns the terminal; report what happened after the session.
- Work in every window where the launcher keeps a resident process (attach and `--serve-only`).
- Be off by default, with the ceiling explained when the launcher enables it and documented for a
  user who enables it in config.

## Non-goals

- **Shrinking mid-session.** The runtime admission-checks a shrink against guest pressure, and an
  idle VM that could shrink is already stopped by the idle timeout. A grow is never undone by the
  supervisor; the next launch's reconcile lowers the VM back when a raise was not made permanent
  (see §8). The launcher resolves a memory value even when none is configured, so the next launch
  reconciles the growth down; only an explicitly empty `memory` stages nothing.
- **A resident sampler for a detached serve.** A serve the launcher does not hold has no process
  to sample; only the next-launch repair path covers it.
- **CPU and disk auto-grow.** CPU has no kill and no convergence evidence; disk growth is
  disk-specific and stays with the repair proposal. Memory only.
- **Changing the default `memory` or starting VMs small.** Lazy backing means an unused target is
  not squatted; a larger `MemTotal` only lets the guest cache more, which the kernel reclaims
  under pressure. The supervisor's value is that the ceiling can move without a restart, not that
  the VM starts lean.
- **A fleet reservation ledger.** The auto-grow ceiling plus a live host-available check are the
  budget (see "Host budget"). A launcher-global lease across project VMs is a possible later
  addition, not part of this contract.

## Anti-goals

- A silent, unrequested resource change. The supervisor runs only when the user enabled it.
- A false report: a step the runtime did not confirm as `applied` is never claimed as grown.
- A prompt storm. At most one enable offer and one make-permanent offer per session.
- Growing past the ceiling or past the VM's boot maximum, ever.

## What exists today

- `session.startPressureWatcher` samples `MetricsStream` (falling back to `Metrics` polling) for
  the lifetime of an attach and folds the worst headroom into a summary. It never modifies the
  VM, never writes to the terminal, and stops before the client lease is released.
- `pressure.Threshold` is `{Percent, FloorMiB, ReArmPercent}`; `UnderPressure` combines the first
  two with **OR**: `used ≥ Percent || free ≤ FloorMiB`. The repair path trips at `90 % / 1 GiB`.
- `vm.reconcileResourceConfig` applies a configured CPU/memory/root-disk change with
  `ModifyWithResizeTracking`, then waits for the accepted operations with
  `WaitForResizeOperations` and reports each resource's convergence. `Modify` updates the
  sandbox's persisted config, not only the guest.
- `resourceproposal` owns the post-attach and next-launch offers, the `HomeState` pressure marker,
  and `PersistSetting` (owner config layer, env/flag shadowing, project-trust approval).
- The live sandbox type is reachable as `msb.Sandbox`; it currently exposes no modification
  method. The persisted handle exposes the resize surface.
- `sysinfo.AvailableMemoryMiB` is the host's reclaimable free memory (unknown on macOS).

## Approaches considered

### Wiring

- **A — grow inside the watcher.** One goroutine samples and acts. Fewest moving parts, but mixes
  sampling, policy and the async convergence wait, and makes the repair summary awkward to test.
- **B — watcher samples, a supervisor acts.** The watcher gains a per-sample callback; a new
  `autogrow` unit owns the threshold, step, ceiling, in-flight guard and host check, and issues
  the resize on its own goroutine. *(chosen)*
- **C — a second independent poller.** Duplicate sampling and a second threshold to keep in sync.
  Rejected.

The resizer is a narrow `msb.SandboxResizer` role, not a widened `msb.Sandbox`, so existing mocks
and consumers are untouched. The modify → wait → confirm body is extracted from
`vm.reconcileResourceConfig` into a shared applier so reconcile and the supervisor cannot drift.

### Growth step

- **One jump to the ceiling on the first trip.** No thrash, one convergence per session; costs
  guest page-cache growth into all the spare headroom.
- **Proportional steps.** Closer to the actual need; several async converges and a real in-flight
  state machine.
- **Fixed-size steps.** Predictable, but arbitrary across VM sizes and the most convergence
  cycles.

Chosen: **proportional steps of 5 % of the current live limit**, with one grow in flight. The trip
conjunction is the only hysteresis: growth waits for the next sample, and a sample can trip again.
A step need not clear the trip. At an 8192 MiB limit with 7800 MiB used, the step leaves about
802 MiB free, so the next sample still satisfies `used ≥ 80 %` and `free ≤ 1 GiB` and another step
can follow. Each step grows the limit, so free memory rises by that step on every cycle.

### Auto-grow ceiling

- Required at enable time; the user owns the sum.
- **Derived default: `configured memory + 50 %`, rounded up to a whole GiB, clamped to the boot
  maximum; an optional explicit override.** *(chosen)*
- Default to the boot maximum (host RAM); the user keeps the fleet sane.

Chosen because enabling then costs one prompt, cannot silently claim the whole host, and the
user still sees and can override the number.

## Design

### 1. Enablement and config

Two keys, in a nested `memory-autogrow` config block (the `home-volume.on-image-change` shape, so
the derived key registry and env binding follow automatically):

- `memory-autogrow.enabled` (bool, default false) — the switch. `AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED`.
- `memory-autogrow.max` (size string, default empty) — an explicit ceiling.
  `AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX`.

No CLI flag. The proactive surface is the config file or the environment variable: there is no
`config set` command and no new flag. The prompted surface is the post-OOM offer (§7); the
docs explain the derived ceiling for a user who enables it in config. Enabling from the offer
writes `memory-autogrow.enabled: true` through the same owner-layer selection, env/flag shadowing
and project-trust approval as a raise; a shadowing source is explained instead of written.
`memory-autogrow.max` stays unset by default so the ceiling tracks `memory`; setting it pins the
ceiling.

### 2. Two ceilings

- **Boot maximum** — the VM's creation-time `max_memory`, read live from
  `cfg.MaxMemoryMiB`. It is the hard theoretical ceiling; no live resize can exceed it.
- **Auto-grow ceiling** — a launcher-side policy value, `min(boot maximum, explicit max or
  derived max)`, where derived is `roundUpGiB(1.5 × applied memory)`.

The applied memory is the value the run applied (`prepare.AppliedLimits`, including a raise
accepted while planning), never the live limit. Deriving from the live limit would ratchet the
ceiling up after every unpinned grow and defeat the budget. A `memory-autogrow.max` raise
accepted while planning also reaches that run's supervisor through the applied limits, so the
session that accepted it supervises against the new ceiling, not the value it superseded. The
ceiling is recomputed each run and can change without recreating the VM. A ceiling at or below the live limit means "no growth";
a VM already at its boot maximum is reported as such, not retried.

### 3. Sampling and trigger

The supervisor subscribes to the same samples as the pressure watcher: `MetricsStream` with the
fallback polling, the existing ~2 s interval, and the same stop bound. A sample that carries no
known limit (`MemoryLimitBytes == 0`) is ignored, never read as zero. Delivery to the supervisor
is non-blocking and latest-wins; the supervisor decides on its own goroutine.

Growth trips when `used ≥ 80 % of the limit` **and** `free ≤ 1 GiB` — equivalently
`free ≤ min(20 % of the limit, 1 GiB)`. Both clauses are derived from **one** operand pair:
`used = MemoryBytes` and `free = MemoryLimitBytes - MemoryBytes`. `MemoryAvailableBytes` is not
mixed into the conjunction: with a different basis (cache and buffers) the two forms of the rule
would disagree. This is the conjunction
`UnderPressure` does not express: the repair threshold is an OR, so for a 2 GiB VM it trips at
1 GiB free, while the growth rule waits for 400 MiB. `pressure` gains a conjunctive predicate
beside `UnderPressure`; the repair path keeps the OR form and its `90 % / 1 GiB` numbers
unchanged.

The supervisor does not act on `ReArmPercent`: a step that still leaves the sample under pressure
lets the next sample trip again, and one that clears the trip waits for the next crossing.

### 4. Step and apply

One step is `max(currentMiB / 20, 1 MiB)`, rounded up to a whole MiB and clamped to the ceiling.
"5 %" is 5 % of the current live limit, not of the ceiling, so a step scales with the VM and
cannot stall below the trip level when the ceiling is close.

At most one modify is in flight:

- The previous step must have converged (`applied`) before another is issued.
- The step goes through the extracted applier: `ModifyWithResizeTracking` with
  `ModificationPolicyNoRestart`, then `WaitForResizeOperations` under the existing convergence
  timeout. Only `applied` counts as grown; `accepted`/`converging` at the deadline,
  `guest-refused`, `failed`, a plan conflict, or a transport error stops the supervisor for the
  session and is reported after the session. It is never retried immediately.
- Samples arriving during the wait update the latest observation but do not queue a second
  growth; after the wait, the supervisor re-evaluates once against the newest sample. A sample
  whose limit is below the basis a confirmed step recorded was queued during the resize and is
  ignored; consecutive such samples mean another client shrank the VM, so the renewed basis is
  adopted and growth resumes from it.
- The supervisor records the highest target it confirmed applied, the last non-applied state if
  any, and whether it stopped at the ceiling.

A fast allocation burst can outrun 5 % steps and still OOM. The supervisor improves the odds; it
does not promise to prevent every kill, and the repair path covers the remainder.

**Teardown.** The supervisor stops with the watcher. A stop cancels the supervisor's context; a
step still in flight is recorded as `unconfirmed`, never as grown, and teardown blocks for at most
the supervisor's `stopTimeout`, not the convergence timeout. A step that confirms within that bound
is included. One that does not may still have applied — a modify
is not withdrawn by canceling the wait — but it is not claimed, not reported as grown, and not
offered for permanence; the next launch's config read sees the recorded value.

**Several clients.** One VM can have several attached clients, and each session runs its own
supervisor; there is no cross-client lease. Two supervisors issuing the same step target is
idempotent. Because the runtime admits a live decrease when the guest can release the memory, the
supervisor confirms the basis before the modify: it rereads the live limit immediately before the
change and skips the step when the reread is unknown or does not equal the sampled limit. A higher
reread is adopted as the new basis immediately, and a lower one once the samples agree; either way
the next coherent sample recomputes the target and the host check. An unknown reread is reported
after the session as a skipped step, so a run that never grows does not look healthy. The reread
and the modify are not atomic and the runtime has no conditional modify, so a growth another client
applies between the reread and the modify can still be replaced by a lower absolute target; the
remaining window is the time between the two calls, not the sample interval. A failure before the
runtime accepted any resize operation (`resize.IsStagingFailure`) does not end supervision when the
newest sample, or a fresh reread after the failure, already shows the live limit at or above the
attempted target: that other client's limit becomes the new basis and supervision continues, but it
is not recorded in `Steps` or `GrownToMiB`, since only a resize this supervisor confirmed applied
counts as its own growth. A wait/convergence failure, or any failure after an operation was
staged, ends supervision even when a newer figure shows the target: a matching limit does not
confirm the operation this call tracked. The make-permanent write re-reads the
configured memory first and skips when it is already at or above the target, so a slower client
cannot overwrite a higher value.

### 5. Host budget

The ceiling is the per-VM budget; the live host figure is a precondition on each step. Skip a
step when `AvailableMemoryMiB` is known and less than `step + hostReserve`, with a 1 GiB reserve.
The check is best-effort: it samples current free memory, not the sum of every VM's promise, and
backing is lazy, so it can race. It catches the case where the host is already exhausted at the
moment a VM asks for more. When the figure is unknown (macOS), no check is made and the ceiling
alone governs. A skipped step is recorded and reported once after the session; it does not
disable the supervisor for the session.

### 6. Scope and lifetime

Covered: the interactive attach (`runAttach`, shared by `Run` and `Shell`) and `--serve-only`,
which is a resident launcher process (`runServeOnly` blocks on its context and holds the activity
keeper). The serve-only path starts the watcher and the supervisor and, when it exits, stops them
and runs the same memory OOM log scan and enable offer as the attach's post-session stage, plus
the make-permanent offer. It does not run the headroom (witnessed-trip) offer, because it has no
abnormal-end classification, and its scan is OOM-only: a saved unanswered headroom hit another
client recorded is not offered. It does not run the disk probe. Not covered: a serve the
launcher does not hold.

The supervisor starts with the pressure watcher and stops with it, inside the attach or
serve-only closure, while the VM is alive and the terminal is still the launcher's. It writes nothing to the terminal
while running. If metrics are unavailable for the sandbox's life (`no verified live metrics
slot`), the supervisor never samples and is effectively off; the repair path already handles that
case. A nil sandbox (dry run) yields a no-op.

### 7. Post-session offers

The supervisor's outcome feeds the existing post-session stage, after the terminal reset on an
attach. Two entry points share it: the attach (where the OOM/headroom detection runs on an
abnormal end) and `--serve-only` (where the same memory log scan runs when the serve exits).
The headroom (witnessed-trip) offer stays attach-only. The offers:

- **Memory hit detected** (the repair path offers a raise): after the raise decision, offer to
  enable auto-grow when it is not already enabled. The offer explains the switch is opt-in, the
  ceiling it would get (for example "up to 6G: 50 % above the configured 4G, capped at the host
  maximum 32G"), and that a larger `MemTotal` does not by itself use host memory but the host must
  have room if the guest does. If the raise was accepted, the ceiling is derived from the raised
  value. If auto-grow is already enabled, no second offer is made. The enable ceiling is the live
  VM's maximum, which a growth can never exceed, so on a kept VM it can sit below the repair
  raise's cap: that raise may suggest the host's current RAM because a recreate would boot with it,
  while the enable offer must not promise growth past the VM's creation-time maximum.
- **Interrupted or already answered**: an interrupted attach skips the make-permanent offer, and an
  answered explicit-ceiling offer counts as answered whether it wrote `memory-autogrow.max` or was
  declined, so neither asks. Such a growth stays unpersisted.
- **OOM at the ceiling**: the ceiling's origin decides the write target. A derived ceiling moves
  with `memory`, so the offer raises `memory` (as the repair offer already does), which lifts the
  ceiling too. An explicit `memory-autogrow.max` is pinned, so raising `memory` would not lift it;
  the offer names the limit and writes the raised `memory-autogrow.max` instead, validated above
  the greater of the current ceiling and the live limit and at or below the boot maximum. When the
  boot maximum cannot exceed that bound — the explicit ceiling is at it, or the live VM already
  runs at it — the offer explains the ceiling cannot move and falls through to the recreate-based
  memory raise when the host cap allows one. Any other answer (decline, shadow explanation, or a
  write that could not be persisted) ends the ceiling offer: raising `memory` alone cannot lift a
  pinned ceiling, so neither a second memory prompt nor a make-permanent prompt follows. A higher
  ceiling another client already saved is returned as this run's effective ceiling but not reported
  as this prompt's write; it still answers the ceiling question, so the make-permanent prompt stays
  closed too.
- **No hit, but the supervisor grew**: after any non-interrupted attach end (clean or abnormal,
  like the disk probe) or a serve-only exit, offer "make this raise permanent?" with the highest
  confirmed target, even when another client shrank the VM mid-session and a later step confirmed
  a lower target from that basis. This is the same decision the repair offer makes after an OOM, applied to a
  raise that succeeded. Persisting uses the existing `memory` owner-layer and shadowing rules; a
  shadowing source is explained instead of written. Accepting writes `memory`, so the next
  launch's reconcile keeps the larger value; declining leaves the launcher config unchanged and
  the next launch reconciles the growth down (see §8).
- **Both**: if the abnormal-end repair offer already persisted a raise, the make-permanent
  question is answered and is not asked again.
- **Non-interactive**: no prompt, no enable, no persistence. The hit marker behaves as it does
  today, so a later interactive launch can offer the hit; a growth that was not made permanent is
  simply not persisted.

### 8. Persistence and the next launch

`Modify` updates the sandbox's persisted config as well as the guest, so a supervisor growth
survives in the VM record even if the launcher is killed. It does **not** change the launcher's
config. At the next launch, `buildModifyOptions` compares the configured memory against the VM's
recorded memory and stages a change whenever a memory value resolves. The launcher resolves one
even when the user never set it (`--memory` defaults to a concrete size), so declining or never
answering the make-permanent offer is reconciled down on the next launch. When the offer was
accepted, its `memory` matches the VM record, so nothing is staged and the growth persists. The
reconcile's decrease is admission-checked by the runtime against guest pressure (and refuses with
`memory_pressure` while work is active); a refusal is reported, leaving the VM at the larger size.
Only an explicitly empty `memory` (`--memory ""` or `memory: ""`) stages nothing, and then the
growth lasts until the VM is recreated or a memory value is set. This is the intended behaviour:
an ephemeral raise is not a config change.

### 9. Reporting

During the session the supervisor is silent. After the attach, at verbose level, report each
applied step (from → to), an unapplied host guard, any skip that did not stop supervision (host
reserve, unknown live limit), any stop (ceiling, non-applied state, error), and the final target.
The user-facing offers in §7 carry the numbers; there is no separate banner.

## Seams changed (summary)

- `msb`: a `SandboxResizer` role (`ModifyWithResizeTracking`, `WaitForResizeOperations`);
  `realSandbox` implements it against the same delegation seams as the persisted handle.
- `prepare`: `Session.Resizer` field (nil when the concrete sandbox cannot resize, e.g. dry run).
- `session`: the pressure watcher's per-sample callback; supervisor start/stop and its outcome in
  both the attach and serve-only paths; the enable and make-permanent offers.
- `autogrow` (new): threshold, step, ceiling and its origin, in-flight guard, host check, outcome
  record (including unconfirmed steps).
- `resize` (new, or an exported `vm` helper): the shared modify → wait → confirm applier.
- `pressure`: the conjunctive growth predicate beside `UnderPressure`.
- `resourceproposal`: the enable offer and the make-permanent offer, reusing
  `PersistSetting`/marker machinery; `PersistSetting` accepts a non-string value for the bool key.
- `viperconfig`: the `memory-autogrow` config block and its derived keys.

## Testing

- Unit: the conjunctive predicate (small and large limits, both operands from one basis, unknown
  limit); step math (5 %, minimum, rounding, ceiling clamp); ceiling derivation (derived, explicit,
  boot-max clamp, ceiling at/below live); one-grow-in-flight; stop on each non-applied convergence
  state; an in-flight step recorded `unconfirmed` at teardown, which waits only the supervisor's
  stop bound;
  host-reserve skip and unknown host; no-op when metrics are unavailable or the sandbox is nil.
- CLI (`cmd/agents-sandbox/cli_*_test.go` style, mocked seams): OOM offer also offers enable and
  computes the ceiling from an accepted raise; an explicit ceiling at its max offers the
  `memory-autogrow.max` write, a derived one the `memory` write, and a boot-max ceiling explains;
  an already-enabled project gets no enable offer; a grown session offers make-permanent; an OOM
  that already persisted a raise does not double-prompt; non-interactive records without
  prompting; declining leaves `memory` untouched; serve-only runs the OOM log scan and enable
  offer at exit as well as the make-permanent offer.
- Real VM (`msb` tag / KVM host), **deferred follow-up, not in this change**: a 5 % step is
  accepted and converges live without pausing the VM; the trigger fires before the guest reaches
  the limit; growth stops at the ceiling; a non-persisted growth is shrunk back at the next
  launch, while a persisted one is kept. The live-modify path it would exercise is already covered
  by the launch reconcile on real VMs, and the supervisor only reuses that applier.

## Staging

1. **Policy and wiring**: predicate, step, ceiling, resizer role, shared applier, supervisor,
   attach + serve-only lifecycle, reporting.
2. **Offers**: the OOM enable offer, the make-permanent offer, config writes, non-interactive
   handling.
3. **(Later, separate)**: a launcher-global growth pool, CPU/disk supervision, a detached-serve
   sampler.

## Open questions

- Whether `MemoryBytes` or a derived free figure tracks an allocation early enough on a KVM host.
  The predicate's two clauses already share one basis; the real-VM test decides whether the
  trigger leads the allocation, or whether the first delivery also needs a larger step.
- The 5 % step's convergence cost in a fast burst: whether several steps fit inside the lead
  time, or whether the first delivery should also allow a larger first step.
- The host reserve (1 GiB proposed) and whether it should scale with host size.
