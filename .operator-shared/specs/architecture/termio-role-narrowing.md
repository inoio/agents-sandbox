---
description: 'Domain operations accept the narrow terminal roles they use: Confirmer, single roles, and minimal role composites instead of full termio.UI or Prompter.'
read_if: 'Narrowing a `termio.UI`/`termio.Prompter` parameter; adding `termio.Confirmer`; changing `ConfirmAction`, `image.RemoveImages`, `volume.RemoveVolumes`, `vm.RemoveSandbox`, `image.EnsureLoaded`, or minimal test fakes; updating the termio role table.'
---

# Narrow terminal role surfaces

A domain operation accepts only the terminal methods it actually uses. Full `termio.UI` and full
`termio.Prompter` are wiring-level unions, not domain parameter defaults. The landed role table,
narrowing rule, and rollout table live in `specs/architecture/termio-ui.md`; this slice replaced
the earlier two-or-more-roles-keep-`UI` rule and no-`SpinnerFactory`-consumer statement there.

## Confirmer role

- `termio` adds the single-method role
  `Confirmer interface { Confirm(prompt string, defaultYes bool) (bool, error) }`.
- `termio.Prompter` embeds `Confirmer` instead of redeclaring `Confirm`, keeping its method set and
  existing implementations unchanged.
- `termio.ConfirmAction(ui Confirmer, prompt string) error` accepts the narrow role.
- The single union `termio.UI` remains the union of all roles; `termiotest.Mock` remains one struct
  implementing every role.

## Narrowing rule

The normative narrowing rule is stated once in `specs/architecture/termio-ui.md`.

## Required narrow surfaces

- Confirmation-only: `image.RemoveImages`, `buildImageRemoveCmd`, and `cmd`'s
  `declareUnreviewedPaths` take `termio.Confirmer`.
- Confirmation plus level logging: `volume.confirmLoggerUI` / `RemoveVolumes` /
  `rememberHomeAction` and `cmd`'s `volumeRemoveUI` compose `termio.Confirmer` with
  `termio.Logger`; `vm.RemoveUI` and `RemoveSandbox` use that same composition. They no
  longer depend on `Prompter`.
- Prompt plus level logging: `firstrun.PromptUI`, `upgrade`'s `promptUI`, and `cmd`'s
  `loggerPrompterUI` (`gateProjectConfig`, `offerRunLearning`, first-run helpers) compose
  `termio.Logger` with `termio.Prompter`; `continueUnfinishedLearning` takes `learn.PromptUI`. The
  `options.Seams.RuntimeHomeMigrationOffer` seam takes the local
  `options.RuntimeHomeMigrationUI` (`termio.Logger` + `termio.Prompter`) instead of
  `runtimemigration.UI`, so `options` stays clear of `runtimemigration` and `state`.
- Select-only: `reconfig.PromptA`/`PromptB` take `reconfig.SelectUI`;
  `learnapply.askApply` takes its package-local select-only role.
- Prompt-only helpers: `resourceproposal.Ask`/`askRaise` take exported
  `resourceproposal.AskUI` (`IsInteractive` + `DiscardTypeAhead` + `Select` +
  `Input`); learn's `interactive` and cmd's `validateExplicitSetup` (`interactiveUI`)
  take an `IsInteractive`-only role and `chosenExit` takes its package-local
  composite (`IsInteractive` + `DiscardTypeAhead` + `Select`).
- Volume prompt composites: `volume.homeActionUI` takes `Logger` + `IsInteractive`
  + `Select` + `Confirm`; `askHomeAction` takes `askHomeActionUI` (`Select` +
  `Warnf`); `editConfirmUI` takes `termio.Confirmer` + `DiscardTypeAhead`;
  `volume.EditUI` composes `OpsUI` with `termio.Confirmer` + `HasTerminal` +
  `DiscardTypeAhead` instead of full `termio.Prompter`.
- Interactive apply and approval: `learnapply.ApplyOptions.UI` takes exported
  `learnapply.ApplyUI` (`IsInteractive` + `Select` + `Acknowledge`);
  `projecttrust.Approve` takes its package-local `approvalUI` (`IsInteractive` + `Select`).
- Logging plus spinner: `image.LoadUI` composes `termio.Logger` and `termio.SpinnerFactory`;
  `image.EnsureLoaded` takes `image.LoadUI`. `volume`'s throwaway-sandbox path narrows to the same
  two roles for its load/create/destroy work. Existing composite surfaces such as
  `image.CacheRefreshUI` stay minimal.
- Every remaining `termio.UI` or `termio.Prompter` parameter in `internal/sandbox/**` is audited and
  narrowed to the subset it calls (for example `Output` + `Logger` + `Prompter` roles, with
  confirmation-only portions using `Confirmer`); `termio.UI` remains only where the function
  genuinely forwards the full union to aggregates that need it.

## Tests

- The union `termiotest.Mock` does not prove a surface is narrow. Each narrowed surface is pinned by
  a minimal fake implementing only the required role methods or by a compile-time assignability
  assertion; widening it back to `termio.UI`/`Prompter` fails test compilation.
- `cmd/agents-sandbox/roles_contract_test.go` asserts narrowed command builders accept the minimal
  role types (including `func(termio.Confirmer) *cobra.Command` for image removal).
  `internal/sandbox/options/boundary_contract_test.go` follows the module-local import closure except
  through the deliberate `notify` edge, rejecting any new route from `options` to `state`.
- Behavior, prompts, and output stay unchanged; existing tests keep using `termiotest.Mock` where
  role width is not the subject under test.

## Out of scope

Splitting `termiotest.Mock` into per-role doubles; changing prompt backends, prompt text, or CLI
output; changing the CLI wiring root away from `termio.UI`.
