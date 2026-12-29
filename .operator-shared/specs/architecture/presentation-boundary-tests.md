---
description: 'Boundary contract tests pin raw domain presentation, domain-free view ownership, termio without sandbox status vocabulary, and narrow role surfaces.'
read_if: 'Adding or changing boundary contract tests for `internal/view`, `internal/termio`, `internal/cliout`, domain `humanize` imports, `StyleStatus`, raw list/inspect field types, or minimal role fakes; a presentation boundary regression.'
---

# Presentation boundary contract tests

The presentation contracts of `specs/architecture/presentation-raw-data.md`,
`specs/architecture/presentation-inspect.md`, and `specs/architecture/termio-role-narrowing.md` are
pinned by tests that read package imports and declarations, not comments or formatting behavior
they already cover elsewhere. Contract tests use `go/build` for imports and `go/parser`/`go/ast`
for declarations, and fail naming the offending package, import, or identifier.

## Domain and view contracts

`internal/view/boundary_contract_test.go` pins:

- The domain results and import prohibitions of
  [presentation-raw-data.md](presentation-raw-data.md) are pinned here for `internal/sandbox/image`,
  `internal/sandbox/vm`, and `internal/sandbox/volume`.
- Raw result fields keep their types through compile-time references: `image.Info.SizeBytes` is
  `*int64`, `image.Info.CreatedAt` is `time.Time`, `image.ImageDetail.SizeBytes` is `*int64`,
  `image.LayerInfo.CompressedSizeBytes` and `ErofsSizeBytes` are `*int64`; `vm.Info.CreatedAt`,
  `UpdatedAt`, and `SandboxDetail.CreatedAt`, `UpdatedAt` are `time.Time` and their status fields
  are `msb.SandboxStatus`; `volume.VolumeInfo.CreatedAt` and `VolumeDetail.CreatedAt` are
  `time.Time`.
- `view.RenderVolumeInspect`, `view.RenderImageInspect`, `view.RenderSandboxInspect`,
  `view.NewVolumeInspectJSON`, `view.NewImageInspectJSON`, and `view.NewSandboxInspectJSON` keep
  their exported signatures, so inspect presentation stays in `view` and is callable from `cmd`.

`internal/testutil/import_boundaries_contract_test.go` pins that no package outside
`cmd/agents-sandbox` imports `internal/view` in non-test source, sharing the cached module scan.

## Termio contracts

`internal/termio/boundary_contract_test.go` pins:

- Non-test source in `internal/termio` imports no `internal/sandbox` package, directly or through
  a domain leaf such as `internal/sandbox/msb`.
- Package `termio` declares no package-level identifier named `StyleStatus` or beginning with
  `Status`, and owns no sandbox status classification or styling. Generic ANSI helpers,
  `StripANSICodes`, and `EscapeControl` remain allowed.
- The domain status type and constants live in package `msb`, consumed by `internal/view`.

## Role and domain-free contracts

- `internal/cliout/boundary_contract_test.go` remains the domain-free guard: non-test source in
  `internal/cliout` imports no `internal/sandbox/...` package.
- Narrowed role surfaces keep compile-time guards: command builders are pinned in
  `cmd/agents-sandbox/roles_contract_test.go`, and domain entry points use minimal fakes that
  implement only the required role methods. Any widening to `termio.UI` or `termio.Prompter` fails
  test compilation.

## Test conventions and verification

- Contract tests live in `<topic>_contract_test.go` in the owning package, following the existing
  `internal/cliout` pattern; behavior assertions for row text and JSON values live in the unit
  tests of `internal/view` and `cmd`.
- Run the contract packages with
  `go test -tags microsandbox_ffi_path ./internal/view ./internal/termio ./internal/cliout ./internal/firstrun ./internal/projecttrust ./internal/upgrade ./internal/sandbox/image ./internal/sandbox/learn ./internal/sandbox/learnapply ./internal/sandbox/options ./internal/sandbox/prepare ./internal/sandbox/pruning ./internal/sandbox/reconfig ./internal/sandbox/resourceproposal ./internal/sandbox/runtimemigration ./internal/sandbox/session ./internal/sandbox/vm ./internal/sandbox/volume ./cmd/agents-sandbox`
  and the full gate with `make check`.

## Out of scope

Pinning CLI output strings in contract tests; enforcing presentation rules for
`internal/sandbox/pruning` or `cmd` storage rendering, which this issue does not move; or splitting
the terminal test double.
