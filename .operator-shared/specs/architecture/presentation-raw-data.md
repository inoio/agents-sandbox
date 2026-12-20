---
description: 'Raw domain list/inspect values, view-owned human and JSON formatting, and sandbox-status styling outside termio.'
read_if: 'Changing `image.Info`/`ImageDetail`, `vm.Info`/`SandboxDetail`, `volume.VolumeInfo`/`VolumeDetail`, `FormatImageTime`/`FormatTime`/`FormatVolumeTime`, `humanize` imports in domain packages, `StyleStatus`, `msb.SandboxStatus`, or list/inspect JSON values.'
---

# Raw domain data and view-owned presentation

Domain list and inspect results carry raw values. `internal/view` owns every human string and
JSON DTO value derived from them, and owns sandbox-status classification and styling. This slice
refines the CLI output boundary in `specs/architecture/package-boundaries.md`.

## Raw domain results

- `image.Info` carries `Reference`, `Digest`, `SizeBytes *int64`, and `CreatedAt time.Time`.
  `image.LayerInfo` carries `CompressedSizeBytes *int64` and `ErofsSizeBytes *int64` alongside its
  identity fields. `image.ImageDetail` carries `SizeBytes *int64` and `CreatedAt time.Time`.
  `FormatImageTime`, `imageSize`, and `unknownSize` leave package `image`.
- `vm.Info` carries `Name`, `Status msb.SandboxStatus`, `Image`, `CreatedAt time.Time`,
  `UpdatedAt time.Time`, and `Labels`; no formatted time and no parallel raw-time fields remain.
  `vm.SandboxDetail` carries `Status msb.SandboxStatus`, `CreatedAt time.Time`, and
  `UpdatedAt time.Time`; memory MiB, CPU counts, and mounts are already raw. `FormatTime` leaves
  package `vm`.
- `volume.VolumeInfo` carries `CreatedAt time.Time`; quota MiB and capacity bytes are already raw.
  `volume.VolumeDetail` carries `CreatedAt time.Time`; used/capacity bytes, MiB quota, disk
  metadata, labels, and paths are already raw. `FormatVolumeTime` leaves package `volume`.
- Non-test source in `internal/sandbox/image`, `internal/sandbox/vm`, and `internal/sandbox/volume`
  imports neither `internal/humanize` nor `internal/view`.
- Sandbox status fields use the launcher-owned `msb.SandboxStatus` type and its `msb.SandboxStatus*`
  constants, never an untyped `string`.

## View formatting rules

`internal/view` derives every display string from raw fields and keeps existing output unchanged:

- Timestamps render as `YYYY-MM-DD HH:MM:SS` in the time's own location. The zero time renders
  `""` for image and sandbox surfaces and `"-"` for volume surfaces.
- Image sizes render `"unknown"` when the raw pointer is nil or negative, and
  `humanize.FormatBytes(uint64(*bytes))` otherwise (`*bytes == 0` renders `"0 B"`). This applies to
  list size, inspect size, and inspect layer compressed/erofs sizes.
- Volume list SIZE keeps its existing rules: disk shows capacity or `"-"`; other kinds show quota
  MiB converted to bytes or `"-"`. Volume inspect quota, used bytes, and capacity use the same
  humanized-or-`"-"` rules as before.
- Sandbox inspect memory and max memory convert MiB to humanized bytes; CPU counts render as
  decimal integers. Labels render as a stable sorted `k=v, k2=v2` list or `"-"`; list fields join
  with `", "` or render `"-"`; nil string slices marshal as `[]`, never `null`.
- List table headers, column order, and cell layout do not change. Digest truncation stays in table
  cells only; list JSON keeps the full digest. Inspect key/value row order, labels, layer/mount
  blocks, and alignment do not change.

JSON values keep their current representation even though domain fields are raw:

- Sandbox list JSON keeps `created` and `updated` as `time.Time` (RFC3339) and status as its string
  value; the table cell formats the raw timestamps.
- Image list JSON keeps `size` as the formatted size string (`"unknown"` when unknown) and `created`
  as the formatted timestamp string (empty for zero). Volume list JSON keeps `size` and formatted
  `created` (including `"-"` for zero).
- Inspect JSON keeps every current field name and value shape: volume `quota`, `used`, `capacity`,
  and `created` are display strings and `labels` is the raw map; image `size`, layer
  `compressed_size`/`erofs_size`, and `created` are display strings, while `env`, `cmd`, and
  `entrypoint` are `[]` when empty; sandbox `created` and `updated` are formatted strings,
  `memory` and `max_memory` are display strings, `cpus` and `max_cpus` are numbers, `labels` is the
  raw map, and `mounts` is `[]` when empty.

## Sandbox status styling

- Package `termio` defines no sandbox status constants and no status classification or styling;
  `StatusCreated` through `StatusCrashed` and `StyleStatus` leave `termio`.
- `internal/view` owns status styling for `msb.SandboxStatus`: running is green bold, stopped and
  created are dim, starting/paused/draining are yellow bold, crashed is red bold, and any other
  value renders unchanged and unstyled. Printer and table writer stripping of ANSI when color is
  disabled remains unchanged.
- `termio` keeps generic ANSI text helpers with no domain meaning: `termio.GreenBold`,
  `termio.YellowBold`, `termio.RedBold`, and `termio.Dim` each wrap text in the corresponding SGR
  style plus reset, alongside `StripANSICodes` and `EscapeControl`.

## Dependencies and tests

This slice may land after `specs/architecture/presentation-inspect.md` so the moved inspect
renderers consume raw fields; list conversion can land in the same change.

- Domain tests assert raw values and types (raw bytes pointers including nil, negative, and zero;
  `time.Time` values; `msb.SandboxStatus` constants) and no longer test formatting helpers.
- View tests cover every formatting rule above, including zero timestamps, nil/negative/zero image
  sizes, unknown status, sorted labels, and empty slices marshalling as JSON arrays.
- Existing CLI list and inspect output tests stay unchanged and pass, proving output text, table
  layout, and JSON values are preserved.

## Out of scope

Changing CLI output text, JSON field names or value formats, table layout, or prompt behavior.
Pruning and `cmd` storage-report formatting remain outside this slice.
