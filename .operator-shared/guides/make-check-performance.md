---
description: How the Go build cache is keyed for `make check`/`make verify`, which build-tag set each target compiles, and the rules that keep a check run from recompiling a variant the cache already holds.
read_if: Changing the Makefile's check/verify targets or their build flags (`GOFLAGS_TRIMPATH`, `NO_EMBEDDED_FFI_TAG`, the `compile-all`/`lint`/`deadcode` tags); diagnosing a `lint`/`test`/`compile-all` timing much higher than a warm rerun; deciding whether to add a tag set, reorder the heavy targets, or give a tag combination its own cache.
---

# Keeping `make check` fast

A check run is dominated by compiling package variants, so the only real lever is not compiling a variant twice. The Go build cache already deduplicates by content; the job is to stop the targets from asking for variants that differ for no reason.

## How the cache keys a variant

The action ID comes from the package's **resolved file set** and the build flags, not from the literal `-tags` string. Consequences:

- Adding a tag that selects no file anywhere in the import graph changes nothing: the entry is reused. A superset tag set therefore reuses everything a subset compiled, package by package.
- A tag that changes a **dependency's** files changes every importer. `microsandbox_ffi_path` swaps the SDK's `//go:embed` for a runtime path read, so the SDK and the whole sandbox import chain get new variants. That is why `test` (which uses it) and the `msb` suites (which deliberately do not) share almost nothing.
- `-trimpath` removes the checkout path from the compiled package, so the same source at a different absolute path hits the same entry. Without it, every worktree gets its own set. That is the only thing `GOFLAGS_TRIMPATH` buys: reuse **across checkouts**, not across runs in one checkout.
- Exception: the synthesized test main package (`pkg.test`) **is** keyed by the tag list. Adding even a bogus tag to a set rebuilds every test binary and link in it, even when no package archive changed. So test binaries cannot be shared between two tag sets; only package archives can.

Compare two tag sets directly:

```sh
GOFLAGS=-trimpath go list -export -test -f '{{.ImportPath}} {{.Export}}' -tags '<set>' ./... | sort
```

Identical paths in the second column are shared artifacts. Run it once per set and diff.

## Which target compiles which set

| Targets | Tags |
| --- | --- |
| `test`, `test-uncached`, `test-race`, `coverage`, `coverage-junit`, every `test/scripts` harness target, `test-scrubbed`/`test-hermetic` | `microsandbox_ffi_path` |
| `lint`, `lint-changed`, `compile-all` | `integration msb microsandbox_ffi_path` |
| `deadcode` matrix | `microsandbox_ffi_path`, `integration microsandbox_ffi_path`, `msb microsandbox_ffi_path`, `integration msb microsandbox_ffi_path` |
| `test-integration` | `integration microsandbox_ffi_path` |
| `test-msb*` family | `msb` (embedded FFI, deliberate) |
| `build`, `run`, `fmt`, `vulncheck`, `mutation` | none |

Inside `make check` that leaves two necessary variants: the unit set (A) and the tagged lint/compile set (B). They share every package whose file set the extra tags do not change. `-race` and `-cover` add their own variants on top, which is why `test-race`/`coverage` are not in `check`.

## Rules

1. Every check/verify target that compiles sets `GOFLAGS_TRIMPATH`. One untrimmed target is enough to keep a path-dependent variant alive.
2. Reuse an existing set when the target does not need different files. `compile-all` compiles the tagged suite, so it takes lint's set; giving it a set of its own recompiles most of the module.
3. Do not vary a dependency-swapping tag between targets. `microsandbox_ffi_path` belongs in every non-`msb` target; the `msb` family needs the embed and is the one deliberate exception.
4. Ordering the heavy targets does not help. `scripts/check.sh` runs them one at a time and the cache deduplicates by content, so whichever runs first pays for the union and the rest reuse it. Reordering the list only moves which timing row shows the cost.
5. Never give a tag combination its own `GOCACHE`. One cache holds all variants side by side; splitting it forces each cache to rebuild the shared bulk and multiplies disk use.
6. A new tag that only selects new repo files is cheap for everyone else (their file sets do not change). A new tag that changes a widely imported dependency is expensive; keep it in every set or in none.

## Diagnosing a slow run

`scripts/check.sh` prints wall time and the CPU seconds of the target's process tree. High CPU-seconds relative to wall means the target is compiling, not analysing or testing. Before acting on it:

- Re-run the target warm. A first run after a VM restart, a Go toolchain bump, or a change to `GOFLAGS` pays a one-time recompile of every variant; `GOCACHE` is `/var/tmp/go-build`, so it does not survive a VM reset.
- Bare `go test`, IDE builds, and `gopls` create **untrimmed** variants. `build`/`run` stay untrimmed on purpose (absolute debug paths), so their compiles never feed a check target.
- A `make check` that reports every heavy target at full-compile cost is usually cold, not regressed. Compare a single target's warm rerun before changing structure.

The cache is not the whole cost: the test run itself, golangci-lint's analysis, and linking test binaries are real work that no variant unification removes. See [test-runtime-cost](test-runtime-cost.md) for the test-phase split.
