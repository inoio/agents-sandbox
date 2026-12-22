---
description: 'Contract for termio''s UI seam — the landed role-interface split (Logger/Output/Reporter/Confirmer/Prompter/SpinnerFactory/TerminalState/Streams) composed into termio.UI, role composites for multi-role domain operations, and Progress/BackgroundProgress for deferred image work — plus the deferred (not-on-main) design for a huh-backed prompt switch and the accessibility/non-TTY invariants.'
read_if: 'Changing a termio role interface, `termio.UI` or `New`, `termio.Progress`/`termio.BackgroundProgress`, which UI surface a caller depends on, a role composite, the termio test double (`internal/termio/termiotest`), interactive prompts or spinners, swapping in or scoping a UI library (huh, bubbletea, ...), or reasoning about mockability and non-TTY/accessibility behavior.'
---

# termio UI seam and backend contract

## The seam is the role interfaces; `termio.UI` is their union

`internal/termio/termio.go` defines the terminal surface as a set of narrow **role interfaces**. A caller
depends on the narrowest role(s) it uses rather than on the whole terminal, so an interface as wide as the
implementation no longer exists (the #362 finding: one 26-method `UI` forced a caller that only needs `Out`
to depend on prompts, spinners, tables, terminal state, and raw streams too).

| Role | Methods | Concern |
|------|---------|---------|
| `Logger` | `Info`/`Infof`, `Warn`/`Warnf`, `Error`/`Errorf`, `Verbose`/`Verbosef` | level-gated diagnostics to stderr |
| `Output` | `Out`/`Outf`, `Print`, `Header`, `NewTable` | unleveled stdout data lines and tables |
| `Reporter` | `Out`/`Outf`, `Warn`/`Warnf`, `Verbose`/`Verbosef` | write-only reporting for a background maintenance task |
| `Confirmer` | `Confirm` | yes/no confirmation of a destructive action |
| `Prompter` | embeds `Confirmer`; `HasTerminal`, `IsInteractive`, `Select`, `Input`, `Acknowledge`, `DiscardTypeAhead` | interactive prompts and their non-interactive fallbacks |
| `SpinnerFactory` | `Spinner`, `Spinnerf` | progress spinners |
| `TerminalState` | `SetLevel`, `SetAssumeYes`, `SetQuiet`, `Quiet` | CLI settings applied to the single printer |
| `Streams` | `StdOut`, `StdErr` | raw streams handed to subprocesses and other writers |
| `Progress` | embeds `Logger`, `SpinnerFactory` | image build/load and background-materialization logging plus progress spinners |

`UI` is `interface { Logger; Output; Prompter; SpinnerFactory; TerminalState; Streams }`. `Progress` composes
`Logger` + `SpinnerFactory` for the image build/load functions that need both diagnostics and spinners without terminal
ownership: `BuildImage`, `EnsureImageWithClient`, `EnsureLoaded`, `Build`, and their internal build/load helpers.
`PlanImage` takes `termio.Logger` (planning emits diagnostics but no spinners), `EnsureImage`/`EnsureImageWithClient`
take the `BuildUI`/`LoadUI` (`Logger` + `SpinnerFactory`) composition rather than `termio.UI`, and
`MaterializeBackgroundWithJobLock` takes a task `termio.Reporter` and adapts it through
`termio.BackgroundProgress` into a `Progress` for the build/load helpers. That adapter is single-writer: it records
`Info`/`Infof` as verbose output, maps warnings/errors to warnings, and returns immediate no-op spinners so background
work never writes spinner frames to the attached terminal. `New` returns
`UI` because the CLI wiring root threads one value through every command builder; a consumer that only logs
takes a `termio.Logger` in its signature, and so on. `Confirmer` is the narrow role for functions that only
ask a yes/no question; `Prompter` embeds it so its method set is unchanged. `Reporter` is the write-only
subset of `Output` (`Out`/`Outf`) and `Logger` (`Warn`/`Warnf`/`Verbose`/`Verbosef`) that a background
maintenance task may use (e.g. `pruning.AutoPrune`), so the task cannot prompt, spin, or write to the
terminal it cannot see; it is not part of the `UI` union.

**Mockability is preserved as long as new UI work stays behind these interfaces** - a backend swap changes
only how `Select`/`Input`/`Spinner` render internally; callers and tests keep driving a role interface. The
test double `Mock` lives outside the production import graph in `internal/termio/termiotest` (package
`termiotest`) and stays **one struct that implements every role**: `NewTestMock` returns `Mock`, and a caller
narrowed to `Logger` can still be handed the same `Mock` its test builds. Splitting `Mock` into per-role
doubles is deliberately not part of this change.

**Menus stay backend-agnostic.** An interactive menu - the first-run choices (`internal/firstrun.Prompt`) and the
learn-mode per-finding apply - drives `termio.Prompter.Select` and nothing below it, so swapping the prompt backend
changes only how `Select` renders. The `huh` backend (#119) is a separate UX upgrade, not a prerequisite for any menu.

One consequence falls out of the split:
- `Table` holds only the `Header`/`Out` methods it prints through (`termio.TableWriter`), not a full `UI`.
  `termio.NewTableFor(w TableWriter, headers []string)` is the constructor a UI or a test writer uses; the
  production printer's `NewTable` and the `termiotest.Mock` both go through it.

`autoPruneOutToVerboseRedirect` (`cmd/agents-sandbox/commands.go`) embeds `termio.Reporter` and
redirects `Out`/`Outf` to `Verbose`/`Verbosef`; `pruning.AutoPrune` accepts the write-only `Reporter`
role, so neither side needs `termio.UI`.

**Concurrency invariant:** callers may drive a UI from background goroutines while the main goroutine also
uses it (e.g. `session.startNotifyWatcher` logs from a watcher goroutine alongside `Run`). The `Mock`
therefore guards its recorded calls with a mutex; any new implementation of a role interface must tolerate
concurrent use.

## Deferred design (not on main)

The following is design for a prompt backend that is **not on `main`**: there is no `termio.ParsePromptBackend`, no
`AGENTS_SANDBOX_PROMPT`, and no `huh`/`bubbletea`/`charm` dependency in `go.mod`. It is retained here as the scoping
rationale for any future prompt-backend work and is subject to change when implemented.

### Decision: huh for prompts only; ambient output stays hand-rolled

- **`huh` is used only for interactive prompts** (`Select`/`Input`, arrow-key menus). The `huh` and `huh-accessible` values of
  `AGENTS_SANDBOX_PROMPT` select it.
- **Spinners, tables, and log/verbose output stay on the hand-rolled line writer.** They are *ambient*: they render while other
  code (Docker/apt streams, subprocess output) writes to the same terminal, so they must emit self-contained full-line writes.
- **The huh (bubbletea) spinner was prototyped and rejected.** See the corruption rationale below.
- Rule of thumb: a UI library that drives the terminal is safe only for **modal** interactions, where the app exclusively owns the
  terminal while blocked on the user. Never use it for ambient output that races with other writers.

### Prompt switch

`AGENTS_SANDBOX_PROMPT` (env only, parsed by `termio.ParsePromptBackend`) selects the **prompt** backend. Values: `line`
(default), `huh`, `huh-accessible`. `huh` and `huh-accessible` use charmbracelet/huh for `Select`/`Input`; `line` is the original
hand-rolled line prompts. Spinners and all other output are unaffected by this setting. Non-interactive invocations (piped input
or `--yes`) always return the default choice regardless of backend.

### Accessibility / non-interactivity is a huh-layer feature, not bubbletea

bubbletea has **no** accessibility or non-interactive/screen-reader mode. It only offers `WithoutRenderer()` (plain output, no
redraw), `WithInput(nil)` (disable input), and `WithWindowSize(...)` for non-interactive environments. huh implements
accessibility itself: `Form.WithAccessible`, plus a per-field `RunAccessible(w, r)`. In accessible mode huh **bypasses
bubbletea entirely** - `Form.Run` loops `field.RunAccessible(...)` and never builds a `tea.Program`.

Invariant: **every interactive termio backend must provide a plain line/accessible path that degrades to ordinary text.** The line
backend is that path; `huh-accessible` is huh's. A bubbletea-native component gets no free fallback and must ship its own
line/accessible branch behind the `Prompter` role interface. Prefer huh's accessible patterns (injected `io.Reader`/`io.Writer`, no event loop) as
the deterministic, testable path.

### bubbletea inline vs. window

bubbletea v2 is **inline by default**: the alternate screen ("window") is opt-in via `View.AltScreen`, so line-oriented output in
normal scrollback is the natural mode. The interactive `huh` prompts render inline (to stderr) and leave scrollback intact. Any
interactive backend that needs a real terminal must fall back to the line backend when output is not a TTY.

### Why the huh spinner was rejected (ambient output corruption)

bubbletea's renderer assumes it **exclusively owns the output stream**: it tracks the previous frame and redraws only changed
cells, relying on unchanged content (the title) remaining on screen. When other code writes to the same stderr concurrently, the
cursor is no longer where the renderer expects, so the diff corrupts - the title prints once and only the spinner glyph is
redrawn, glued to whatever line was written between ticks. The image build does exactly this: `docker_build.go` animates a spinner on
stderr while `scanBuildOutput` streams decoded Docker/apt lines through `ui.Verbose` to the same stderr.

The hand-rolled line spinner tolerates it because every frame re-emits a full, self-contained `\r\033[K<msg> <glyph>(elapsed)`
line and never depends on stale screen content (though it too has no lock against the concurrent writer).

Correct fixes would require output ownership (route concurrent output through the bubbletea program via `Program.Println`, or
serialise a single console writer). Given the cost and that spinners are ambient, the chosen solution is to keep spinners
hand-rolled. The underlying "no single console owner" weakness remains in the line spinner and is a known limitation if concurrent
output becomes a bigger problem.

## Rollout

**Narrowing rule:** a parameter exposes only the methods the function invokes directly or transitively through
its helpers. When one role is used, use that role directly; when several roles are used, compose only those
roles in the narrowest interface that names them, placed next to the function or exported when callers outside
the package need the contract. Full `termio.UI` stays for CLI wiring roots and genuinely multi-role aggregates
that need the union, never for a domain function that uses a subset. Do not redeclare a single-method interface
when a `termio` role exists: `Confirm`-only callers use `termio.Confirmer`. Narrow both the domain entry point
and the command builder that forwards to it, so the narrow type reaches the CLI wiring.

| Surface | Roles |
|---------|-------|
| CLI wiring root (`buildRootCmd`, `buildRunCmd`/`buildShellCmd`; the group builders composing children across the role subsets: `buildImageCmd`/`buildVolumeCmd`/`buildConfigCmd`, while `buildSandboxCmd` fans out to full-UI `buildRunCmd`/`buildShellCmd`) | `termio.UI` |
| `internal/sandbox/**` leaves, `image`/`vm`/`prepare`/`reprovision`/`envsecret`/`doctor`/`runoptions`, `notify`, the cmd tree/warnings, `buildUpgradeCmd`, `buildConfigProvisionCmd`, and `upgrade.Upgrade` | `termio.Logger` |
| confirmation-only actions: `termio.ConfirmAction`, `image.RemoveImages`, `buildImageRemoveCmd`, `vm`'s task-sandbox removal, `cmd`'s `confirmPrune` and `declareUnreviewedPaths` | `termio.Confirmer` |
| removal and confirmation flows reporting outcomes: `volume.RemoveVolumes`/`rememberHomeAction`/`confirmLoggerUI`/`volumeRemoveUI`, `vm.RemoveUI`/`RemoveSandbox` | `termio.Confirmer` + `termio.Logger` |
| select-only prompt choices (`reconfig.PromptA`/`PromptB`, `reconfig.SelectUI`; `learnapply.askApply`'s select-only role) | `Select`-only |
| interactive apply/approval prompts (`learnapply.ApplyUI`: `IsInteractive` + `Select` + `Acknowledge`; `projecttrust.Approve`'s `approvalUI`: `IsInteractive` + `Select`) | `IsInteractive` + `Select` (+ `Acknowledge` for apply) |
| prompt-only helpers: `resourceproposal.Ask`/`askRaise` (`resourceproposal.AskUI`: `IsInteractive` + `DiscardTypeAhead` + `Select` + `Input`); learn `interactive` and cmd's `validateExplicitSetup` (`IsInteractive`-only); learn `chosenExit` (`IsInteractive` + `DiscardTypeAhead` + `Select`) | minimal prompt composites |
| volume prompt composites: `homeActionUI` (`Logger` + `IsInteractive` + `Select` + `Confirm`), `askHomeActionUI` (`Select` + `Warnf`), `editConfirmUI` (`termio.Confirmer` + `DiscardTypeAhead`) | minimal prompt composites |
| targeted purge planning/execution (`cmd`'s `purgeUI`) | `termio.Confirmer` + `termio.Output` + `termio.Logger` |
| build/load/cache and throwaway-sandbox work: `image.LoadUI` (`EnsureLoaded`, `volume.withThrowawaySandbox`), `image.BuildUI` (build/ensure), `image.CacheRefreshUI`, `volume.OpsUI` and its prefill/copy/state paths, `vm.LifecycleUI` (`ProjectVMCreation.UI`, stop/kill), `prepare`'s `opsUI` | `termio.Logger` + `termio.SpinnerFactory` |
| edit volume operations (`volume.EditUI`: `OpsUI` + `termio.Confirmer` + `HasTerminal` + `DiscardTypeAhead`) | `termio.Logger` + `termio.SpinnerFactory` + `termio.Confirmer` + `HasTerminal` + `DiscardTypeAhead` |
| prepare's home flow (`prepare`'s `homeUI`) | `termio.Logger` + `termio.SpinnerFactory` + `termio.Prompter` |
| prompt-and-log domain flows: `runtimemigration.UI`, `options.RuntimeHomeMigrationUI` (`Seams.RuntimeHomeMigrationOffer`), `resourceproposal.UI`, `reconfig.UI`, `learn.PromptUI` (incl. `continueUnfinishedLearning`), `firstrun.PromptUI`, `upgrade`'s `promptUI`, `prepare`'s `promptUI`, `session`'s `promptUI`, cmd's `loggerPrompterUI` (`gateProjectConfig`, `offerRunLearning`, first-run setup) | `termio.Logger` + `termio.Prompter` |
| startup-hook streaming: `vm.SetUpSandbox`/`SetUpUI`, hook runners (`runDetachedHook` takes only `termio.Logger`), `prepare.setupSandboxStage`; cmd's `buildDockerfileCmd`/`dockerfileUI` | `termio.Logger` + `termio.Streams` |
| build command (`cmd`'s `buildUI`: `buildBuildCmd`) | `termio.Logger` + `termio.SpinnerFactory` + `termio.Streams` |
| attach path (`session.attachUI`) | `termio.Logger` + `termio.Prompter` + `termio.Streams` |
| session runners (`session.UI`: `Run`/`Shell`), prepare entry point (`prepare.UI`: `PrepareSandbox`) | `termio.Logger` + `termio.Prompter` + `termio.SpinnerFactory` + `termio.Streams` |
| prune report renderers (`pruning`'s `reportUI`), `cliout`'s `PrintList`, cmd's `outputLoggerUI` renderer and `terminalOutputLoggerUI` builders (`buildListCmd`, `buildCopyCmd`, `buildSandboxCompactCmd` resolve output mode via `Quiet()`; `buildConfigPathsCmd` gates layer printing on `Quiet()`) | `termio.Output` + `termio.Logger` (+ `termio.TerminalState` for the `terminalOutputLoggerUI` builders' `Quiet()` gate) |
| cmd inspectors and storage (`inspectUI`), `buildDFCmd`, `buildStorageCmd` | `termio.TerminalState` + `termio.Output` (+ `termio.Logger` + `termio.Confirmer` for prune surfaces) |
| cmd config learn/harden builders: `buildConfigLearnCmd` (`loggerPrompterUI`), `buildConfigHardenCmd` (`configHardenUI`) | `termio.Logger` + `termio.Prompter` (+ `termio.Output` for harden) |
| cmd config output/report helpers: `buildConfigAgentCmd`/`printConfigAgent` (`outputLoggerUI`), `printHardenPreview` (`termio.Output`), `printHardenSummary`/`printReview` (`termio.Logger`) | `termio.Output` + `termio.Logger` for agent config; single roles for the others |
| `internal/cliout`'s JSON/report writers, `view.Render*Inspect`, `buildVersionCmd`, `buildStateCmd`, `buildStateRepairCmd` | `termio.Output` |
| `applyCLISettings`, `resolvePruneOutputMode` | `termio.TerminalState` |
| `upgrade.Check`'s `Options` | `termio.UI` |

No `SpinnerFactory`-only consumer exists — every spinner consumer also logs, so those surfaces compose
`termio.Logger` + `termio.SpinnerFactory` (e.g. `image.LoadUI`/`BuildUI`/`CacheRefreshUI`, `volume.OpsUI`,
`vm.LifecycleUI`). No `Streams`-only consumer exists: stream consumers also log, so they compose
`termio.Logger` + `termio.Streams`, adding `termio.SpinnerFactory` for build work (`cmd`'s `buildUI`) and
`termio.Prompter` for the attach path (`session.attachUI`). `upgrade.Upgrade` takes `termio.Logger`;
only `upgrade.Check`'s `Options` still holds a `termio.UI`. `MaterializeBackgroundWithJobLock` adapts its task `termio.Reporter` through `termio.BackgroundProgress` into `termio.Progress` (`Logger` + `SpinnerFactory`) so a background build logs through the recorder and never spins on the attached terminal.

## Non-goals

- Swapping the hand-rolled renderer for a UI library (#20) and replacing handwritten mocks with a mock
  library (#21) are separate, adjacent efforts; neither is a prerequisite.
- Splitting the test `Mock` into per-role doubles.
- Consumer-defined interfaces: the roles live in `termio` and `UI` stays the union, so `New` and the CLI
  wiring keep threading one value.
