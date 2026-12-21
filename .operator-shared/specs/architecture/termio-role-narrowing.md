---
description: 'Domain operations accept the narrow terminal roles they use: Confirmer, single roles, and minimal role composites instead of full termio.UI or Prompter.'
read_if: 'Narrowing a `termio.UI`/`termio.Prompter` parameter; adding `termio.Confirmer`; changing `ConfirmAction`, `image.RemoveImages`, `volume.RemoveVolumes`, `vm.RemoveSandbox`, `image.EnsureLoaded`, or minimal test fakes; updating the termio role table.'
---

# Narrow terminal role surfaces

A domain operation accepts only the terminal methods it actually uses. Full `termio.UI` and full
`termio.Prompter` are wiring-level unions, not domain parameter defaults. This slice supersedes
the two-or-more-roles-keep-`UI` rule and the no-`SpinnerFactory`-consumer statement in
`specs/architecture/termio-ui.md`; when landed, those clauses and the rollout table are updated.

## Confirmer role

- `termio` adds the single-method role
  `Confirmer interface { Confirm(prompt string, defaultYes bool) (bool, error) }`.
- `termio.Prompter` embeds `Confirmer` instead of redeclaring `Confirm`, keeping its method set and
  existing implementations unchanged.
- `termio.ConfirmAction(ui Confirmer, prompt string) error` accepts the narrow role.
- The single union `termio.UI` remains the union of all roles; `termiotest.Mock` remains one struct
  implementing every role.

## Narrowing rule

- A parameter exposes only the methods the function invokes directly or transitively through its
  helpers. When one role is used, use that role directly; when several roles are used, compose only
  those roles in the narrowest interface that names them, placed next to the function or exported
  when callers outside the package need the contract. Full `termio.UI` stays for CLI wiring roots
  and genuinely multi-role aggregates that need the union, never for a domain function that uses a
  subset.
- Do not redeclare a single-method interface when a `termio` role exists; `Confirm`-only callers use
  `termio.Confirmer`.
- Narrow both the domain entry point and command builder that forwards to it, so the narrow type
  reaches the CLI wiring.

## Required narrow surfaces

- Confirmation-only: `image.RemoveImages` and `buildImageRemoveCmd` take `termio.Confirmer`.
- Confirmation plus level logging: `volume.removalUI` / `RemoveVolumes` and `cmd`'s
  `volumeRemoveUI` compose `termio.Confirmer` with `termio.Logger`; `vm.RemoveUI` and
  `RemoveSandbox` use that same composition. They no longer depend on `Prompter`.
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
- Behavior, prompts, and output stay unchanged; existing tests keep using `termiotest.Mock` where
  role width is not the subject under test.

## Out of scope

Splitting `termiotest.Mock` into per-role doubles; changing prompt backends, prompt text, or CLI
output; changing the CLI wiring root away from `termio.UI`.
