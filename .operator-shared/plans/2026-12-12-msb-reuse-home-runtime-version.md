---
description: Design for #1146 - make the msb-tagged tests' reused microsandbox home converge on the SDK-pinned runtime instead of silently exercising the previous runtime after an SDK bump.
read_if: Executing #1146; changing `msbtest/runtime.EnsureIsolatedRuntime`, the reused-home lifecycle, or `setMSBHome`; an msb-tagged test behaves as if an older microsandbox runtime ran, or fails only on a reused `AGENTS_SANDBOX_MSB_TEST_HOME` home after an SDK bump.
---

# Version-aware msb test runtime home (#1146)

This is a design record; the executing session breaks it into tasks. The durable clauses fold into
`specs/testing/test-isolation.md` when the work lands, and this file is deleted.

## Intent

`make test-msb` / `make test-msb-sdk` reuse a microsandbox home at `$(MSB_REUSE_ROOT)/msb`. After an SDK
bump that home keeps the runtime installed by the previous SDK, and `EnsureIsolatedRuntime` accepts it:
`msbSdk.EnsureRuntime` resolves first and installs only when the runtime is wholly absent. The
`internal/sandbox/msb` tests then exercise the previous runtime without saying so. Observed on 0.8.0
verification after the 0.8.5 bump: `TestRealClientNestedVirtOpensGuestKVM` saw `/dev/kvm` at `600 0 0`
(0.8.4's agentd) and failed with no hint that the runtime, not the code, was old.

The launcher already repairs its own private home (`runtime.repairRuntime`, invoked by `PrepareRuntime`),
which is why the startup smoke and journeys - they run the launcher binary - use the pinned runtime. The
SDK-direct test home has no equivalent. This design puts that convergence into the test-support helper, so
every msb-tagged package that calls `runtime.EnsureIsolatedRuntime` gets it.

## Goals

- A run whose `AGENTS_SANDBOX_MSB_TEST_HOME` holds a **runtime pair** (binary + firmware) from any other
  version re-installs the SDK-pinned pair before the first test uses it.
- A partial pair left by an interrupted install is repaired the same way instead of failing closed.
- The repair is announced, and a failure that motivated the issue names the runtime version.
- A fresh temp home is unchanged: first use installs the pinned pair; a matching reused home downloads
  nothing.

## Non-goals

- The reused home's runtime **database** and image cache. The database is forward-migrated: a home last used
  by a newer runtime can still fail under an older `msb` (`database schema is newer than this msb binary`,
  `guides/dev-environment.md`). Replacing the pair does not, and cannot, reverse that; only a fresh home
  recovers a downgrade. The v0.7->v0.8 image-cache staleness is likewise untouched.
- Changing the launcher's private-home repair, the launcher-based smoke/journeys roots, or the reuse lock
  semantics.
- Tolerating a runtime the tests did not install. A pair that does not report the pinned version after
  repair is a test failure, not a warning.

## Approaches

**A. Inspect the installed binary (chosen).** Resolve the pair, run `msb --version`, compare with the SDK
pin, and force-install on a mismatch. Authoritative - it reports what the SDK will actually launch - and it
repairs homes created before this change without new persisted state.

**B. Stamp the pin in the home.** Write a marker after install and invalidate on mismatch. Adds state that
can itself go stale (a hand-swapped binary, a copied marker) and makes the first run after the change pay an
unconditional reinstall. Rejected: more moving parts, less truth.

**C. Documentation only.** Put `rm -rf $(MSB_REUSE_ROOT)/msb` into the SDK-bump procedure. Rejected: the
failure is silent by construction; a doc cannot announce a stale runtime, and the next bump repeats it.

**D. Version-scoped home directory.** Keep a home per SDK version. Rejected: it abandons the multi-GB image
cache on every bump with no collector, worse than one runtime download.

The launcher's `runtime.repairRuntime` is not reused: it targets `PrivateHome()`, takes the launcher's
runtime lock, reports through `termio`, and carries launcher-specific `SkipRuntimeInstall` state, so it
cannot operate on an arbitrary test home. The duplication is deliberate and confined to this helper.

## Design

All changes are in `internal/sandbox/msb/msbtest/runtime` unless stated otherwise.

### Determinism

`setMSBHome` gains four unset calls beside its `MSB_HOME`/`MSB_SECRET_STORE` sets: `MSB_PATH`,
`MSB_LIBKRUNFW_PATH`, `MSB_AGENTD_PATH`, and `MSB_CONFIG_PATH`. The SDK resolver prefers all four ahead of
the home, so without this the version probe could inspect the home's binary while sandbox operations
launched a foreign one, deleting or reinstalling the wrong pair. `MSB_AGENTD_PATH` is the one override most
likely to reproduce this issue's symptom - an old agentd under a correctly pinned `msb` - and
`MSB_CONFIG_PATH` could redirect resolution to an unrelated config. (`runtime.ApplyHome` unsets only the
first two; for the launcher there is no test home to keep deterministic, and clearing the other two there is
a separate concern.)

A `<home>/config.json` that sets `paths.msb` survives even with the environment cleared. Such a pair is
detected by its `ResolvedRuntime.Origin` (anything other than `Home` or `Installed`) and refused, not
repaired: force-installing the home cannot change what resolution prefers, and deleting the resolved path
could destroy a developer's runtime outside the home.

### Converge

`convergeIsolatedRuntime(ctx, home) (string, error)` is the unit under test; `EnsureIsolatedRuntime` runs it
once per process under a `sync.Once` that retains the error and the verified version, then turns the error
into `t.Fatalf`. (Ten cheap probes per run would be harmless, but one convergence makes the contract "ready
before the first SDK call" and makes a failed repair fail every test instead of being retried.)

1. `resolved, err := resolveRuntime(msbSdk.RuntimeConfig{Home: home})` (seam over `msbSdk.ResolveRuntime`).
2. Resolution succeeded:
   - Origin other than `Home`/`Installed`: return an error naming the origin, the resolved paths, and the
     override (`MSB_CONFIG_PATH` or `config.json`'s `paths.msb`). No delete, no install.
   - Run `resolved.MSBPath --version` under `exec.CommandContext` with a short timeout. Parse with the
     launcher's rule: require the `msb ` prefix, then semver-parse the remainder, and compare with
     `msbSdk.SDKVersion()` by semver equality - not string equality, so a `v` prefix or build
     metadata cannot wedge a good pair.
   - Equal: return that version. This is the reused-matching and fresh-home path.
   - Different or unparseable: repair.
3. Resolution failed: `ErrRuntimeIncomplete` repairs, `ErrRuntimeNotInstalled` installs, any other error
   propagates unchanged (a permission or FFI failure must not be papered over).
4. Repair means: on the incomplete branch only, `removeHomeRuntimePair(home)` - remove every entry in
   `<home>/bin` and every `<home>/lib/libkrunfw*`, tolerating absence. Never remove
   `resolved.MSBPath`/`LibkrunfwPath`: they can be outside the home, and the SDK's own installer refuses a
   partial pair for exactly this case. On the complete-mismatch branch, delete nothing and let `Force` do
   its atomic backup-and-rename; a unlink outside the installer's lock would widen the crash window.
   Then `installRuntime(ctx, config, InstallOptions{Force: true})` under a bounded context (15 minutes),
   with the context deadline named in any error.
5. Verify the result: semver-equal to the pin and origin `Home`/`Installed`. A mismatch, unparseable output,
   or foreign origin is an error naming the home, the origin and resolved paths, the observed version or
   the parse/resolve error, and the pin.

The per-`lib/v<version>/` FFI cache under `<home>/lib` is not matched by the `libkrunfw*` glob and
survives.

### Announcing and reporting

- The repair emits one line to stderr (not `t.Logf`, which a passing run hides; `-v` is not the point):
  home, observed version - or the resolution error - and the pin. The issue's complaint is that nothing
  announces a stale runtime, and a successful repair must still say so.
- The package exposes `Version() string`, empty before convergence and the verified version after.
  `TestRealClientNestedVirtOpensGuestKVM` includes it in its `/dev/kvm` mode assertion (`... want "666 0 0"
  (microsandbox runtime <v>)`) and in the non-root-open assertion.

### Cost

A matching or fresh home pays one local `msb --version` exec per process (no download). A mismatched home
pays one runtime download, once per SDK bump. Both are under the reuse lock `InstallIsolatedRuntimeHome`
already holds for the run, so concurrent runs cannot repair the same home at once.

## Tests (TDD, `runtime_msb_test.go`, `package runtime`, `//go:build msb`)

The seam variables (`resolveRuntime`, `installRuntime`, `probeRuntimeVersion`) are restored with
`t.Cleanup` so the suite stays idempotent under `-count>1`; each case builds a fake home under `t.TempDir()`.

- matching version: no install, returns the pin.
- older version, complete pair: install receives `Force: true`, both pair files still exist when install is
  called (nothing was deleted), returns the pin.
- newer version, complete pair: same pair replacement (the database caveat is out of scope, not tested).
- unreadable/malformed `msb --version`: repair runs.
- missing `bin/` and `lib/`: resolution reports not-installed, install runs.
- `ErrRuntimeIncomplete`: stray pair removed before install.
- non-home origin with a file outside the home: error names the override, install is not called, the
  outside file survives.
- other resolve error: propagated, install not called.
- install error: propagated with the home named.
- post-install version still differs: error naming home, observed version and pin.
- `removeHomeRuntimePair` failure: error propagated.
- `Version()` is empty before convergence and the pin after.
- `setMSBHome` leaves the four override variables unset. The existing reuse tests that call
  `InstallIsolatedRuntimeHome` and set `MSB_HOME` via `t.Setenv` must also register restoration for the
  newly unset variables, or the unset leaks for the rest of the package.

## Verification

Gates first, because `make test` never compiles the `msb`-tagged file: `make fmt`, `make lint`,
`make compile-all`, `make check`, and `make changelog-presence MODE=branch`.

Then, on a KVM host or the nested-virt dev VM:

1. **Stale complete pair.** Install the pin, overwrite `<home>/bin/msb` with a `#!/bin/sh` stub printing
   `msb 0.8.4`, leave `lib/libkrunfw*` in place, run `make test-msb`. It must announce the repair, download
   the pinned pair, and pass - notably `TestRealClientNestedVirtOpensGuestKVM` without a manual `rm -rf`.
2. **Partial pair.** Delete `<home>/lib/libkrunfw*` from a home with a matching binary, then `make test-msb`.
   The stray pair is cleared and reinstalled.
3. **Cold home.** `make test-msb-cold` (or a fresh `AGENTS_SANDBOX_MSB_TEST_HOME`) installs the pin and
   passes with no repair line.
4. **Matching reused home.** A second `make test-msb` does not reinstall.

`make test-msb` exercises `./internal/sandbox/msb/...` only; `channel`, `image`, and `readback` also use the
helper but run in their own targets. `make compile-all` proves they still build, and their next real run
uses the same converged home.

## Documentation

- `specs/testing/test-isolation.md`: the body gains the convergence contract (pair only, either version,
  incomplete included, database/image cache untouched), the `setMSBHome` unset list with the
  probe-vs-launch reason, and why the installed binary - not a marker - is authoritative. Its frontmatter
  `read_if` gains the stale-runtime symptom, and the `specs/testing/` catalog entry follows.
- Doc comments that this change makes false: `runtime_env.go`'s "skips reinstalling the SDK-pinned runtime",
  and the same claim in `readback_msb_test.go`, `readback/main_test.go`, `image/main_test.go`, and
  `image/cache_refresh_msb_test.go`; `EnsureIsolatedRuntime`'s "installing it on first use"; and
  `InstallIsolatedRuntimeHome`'s reuse paragraph. `make check` will not catch these.
- `guides/dev-environment.md`: the SDK-direct home's runtime now heals on its own after a bump; only its
  image cache still needs a fresh root for the documented v0.7 cache case.
- `changelog.d/<PR>.fixed.md`: one bullet ending in `(#1146)`. The fragment is required even though the code
  is test support - the changelog gate exempts only `*_test.go`.
