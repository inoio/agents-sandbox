---
description: 'Domain inspect human renderers and JSON DTOs live in internal/view; cmd delegates inspect output and cliout stays domain-free.'
read_if: 'Moving `printInspect`/inspect renderers or `jsonVolumeInspect`/`jsonImageInspect`/`jsonSandboxInspect` out of `cmd/agents-sandbox`; changing inspect output rows, layer/mount blocks, or inspect JSON shape; deciding where inspect presentation belongs.'
---

# Inspect rendering in view

Domain inspect human renderers and JSON DTOs live in `internal/view`. Package `cmd/agents-sandbox`
keeps only Cobra command wiring and output-mode dispatch; `internal/cliout` stays domain-free.
This slice extends the CLI output boundary in `specs/architecture/package-boundaries.md`.

## View surface

- `internal/view` exports one human renderer for each domain detail, taking the terminal
  `termio.Output` role and the raw detail:
  - `RenderVolumeInspect(ui termio.Output, detail volume.VolumeDetail)`
  - `RenderImageInspect(ui termio.Output, detail image.ImageDetail)`
  - `RenderSandboxInspect(ui termio.Output, detail vm.SandboxDetail)`
- `internal/view` exports the inspect JSON DTO types and constructors, preserving current JSON tags
  and nesting:
  - `VolumeInspectJSON` and `NewVolumeInspectJSON(volume.VolumeDetail)`: `name`, `kind`, `path`,
    `quota`, `used`, `capacity`, `disk_format`, `disk_fstype`, `labels`, `created`.
  - `ImageInspectJSON` and `NewImageInspectJSON(image.ImageDetail)`: `reference`, `digest`,
    `architecture`, `os`, `size`, `created`, `env`, `cmd`, `entrypoint`, `working_dir`, `user`,
    `labels`, `stop_signal`, `layers` with `position`, `diff_id`, `blob_digest`, `media_type`,
    `compressed_size`, `erofs_size`.
  - `SandboxInspectJSON` and `NewSandboxInspectJSON(vm.SandboxDetail)`: `name`, `id`, `status`,
    `image`, `backend`, `created`, `updated`, `labels`, `mounts` with `guest_path`, `kind`,
    `source`, `readonly`, plus `memory`, `cpus`, `max_memory`, `max_cpus`.
  - Empty `env`/`cmd`/`entrypoint` marshal as `[]`; empty `layers` and `mounts` marshal as `[]`; nil
    maps stay maps; optional string slices never marshal as `null`.
- Human rendering preserves the existing aligned `key:  value` block, key order, and values:
  - volume rows: `name`, `kind`, `path`, `quota`, `used`, `capacity`, `disk format`, `disk fstype`,
    `labels`, `created`.
  - image rows: `reference`, `digest`, `architecture`, `os`, `size`, `created`, `working dir`,
    `user`, `stop signal`, `env`, `cmd`, `entrypoint`, `labels`; then, when layers exist,
    `layers (n):` followed by `  position  diff-id  blob-digest  compressed  erofs  media-type` rows
    using the existing column formatting.
  - sandbox rows: `name`, `id`, `status`, `image`, `backend`, `created`, `updated`, `memory`,
    `cpus`, `max memory`, `max cpus`, `labels`; then, when mounts exist, `mounts (n):` followed by
    `  guest-path  kind  source` rows with `  (read-only)` appended for read-only mounts.
- Shared presentation helpers moved with the renderers remain unexported in `internal/view`: key
  padding to the widest key, nil-pointer-to-`"-"` formatting, optional identity strings, MiB-to-byte
  humanizing, sorted label joining, string-slice joining with `"-"` fallback, and non-nil JSON
  string slices.
- Until `specs/architecture/presentation-raw-data.md` lands, renderers consume the current detail
  fields unchanged; afterward they format the raw fields there without changing any output.

## Command boundary

- `cmd/agents-sandbox/commands_inspect.go` keeps `buildInspectCmd` and the output-mode dispatch
  (identifier under quiet, JSON under `--format json`, human block otherwise). It calls
  `view.Render*Inspect` and `view.New*InspectJSON` instead of local renderers.
- `cmd/agents-sandbox/inspect_output.go` is deleted: no domain inspect DTO, human inspect block, or
  `humanize`-derived inspect formatting remains in `cmd`.
- `derefOr` stays in `cmd` for `storage_output.go`; storage rendering is not moved. `view` keeps its
  own unexported helpers for inspect formatting.
- `internal/view` does not need `internal/cliout`: mode resolution and JSON writing stay in `cmd`
  and `cliout`. `internal/cliout` remains domain-free, enforced by its existing boundary contract
  test.

## Tests

- `internal/view/inspect_test.go` covers exact key order and alignment, nil/optional values,
  layer and mount blocks, empty sections omitted, labels joining, MiB conversion, and the JSON DTO
  tags, nesting, empty arrays, and object values.
- Renderer assertions currently in `cmd/agents-sandbox/cli_inspect_render_test.go` move to
  `internal/view`; `cmd` keeps CLI tests for identifier/JSON/table dispatch and `--format` errors.
- Existing CLI inspect output tests stay unchanged and pass, proving no text or JSON change.

## Out of scope

Changing inspect output text, JSON field names or values, or table layout; moving storage, prune,
or compact rendering; or changing `cliout`'s domain-free surface.
