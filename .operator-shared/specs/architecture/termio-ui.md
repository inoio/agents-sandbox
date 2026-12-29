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

## Deferred prompt backend

A `huh`-backed prompt backend (#119) is not implemented: there is no `termio.ParsePromptBackend`, no
`AGENTS_SANDBOX_PROMPT`, and no huh/bubbletea dependency in `go.mod`. Any future interactive backend must keep
a plain line/accessible path behind `termio.Prompter`; spinners, tables, and ambient output stay hand-rolled
because a renderer that assumes exclusive output ownership corrupts alongside concurrent subprocess output.

## Narrow role surfaces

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
| confirmation-only actions: `termio.ConfirmAction`, `image.RemoveImages`, `buildImageRemoveCmd`, `vm`'s task-sandbox removal, `cmd`'s `confirmPrune` | `termio.Confirmer` |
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
