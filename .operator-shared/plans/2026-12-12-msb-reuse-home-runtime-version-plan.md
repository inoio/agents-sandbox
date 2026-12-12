# Version-aware msb test runtime home — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make the msb-tagged tests' reused microsandbox home converge on the SDK-pinned runtime pair before the first test uses it, and name the runtime version when something is wrong.

**Architecture:** A single convergence function in `internal/sandbox/msb/msbtest/runtime` resolves the home pair, compares its reported version with `msbSdk.SDKVersion()`, and force-installs on a mismatch or an incomplete pair. `EnsureIsolatedRuntime` runs it once per process. `setMSBHome` clears the SDK's runtime/agentd/config overrides so the probed pair is the pair the SDK launches.

**Tech Stack:** Go 1.27, `github.com/Masterminds/semver/v3`, the microsandbox Go SDK (`ResolveRuntime`/`InstallRuntime`, `ResolvedRuntime.Origin`, `IsKind`), `//go:build msb` test support.

**Spec:** `.operator-shared/plans/2026-12-12-msb-reuse-home-runtime-version.md`

## Global Constraints

- The change lives in test support only: `internal/sandbox/msb/msbtest/runtime`, `internal/sandbox/msb/nested_virt_msb_test.go`, doc comments, brain docs, changelog.
- Compare versions by semver equality against `msbSdk.SDKVersion()` — never by string equality.
- Never unlink a `ResolvedRuntime` path. Delete only `<home>/bin/*` and `<home>/lib/libkrunfw*`, and only when resolution reported `ErrRuntimeIncomplete`.
- A resolved origin other than `Home`/`Installed` is an error, not a repair.
- `make test` never compiles the `msb` tag; the gates are `make fmt`, `make lint`, `make compile-all`, `make check`, `make changelog-presence MODE=branch`.
- Unit tests are `//go:build msb`, `package runtime`; restore every seam and env change with `t.Cleanup` (`-count>1` idempotence).
- No `//hostexec:allow` marker: this file is outside the production closure and the ambient gate's default build.

## Review Focus

- A `<home>/config.json` setting `paths.msb` (or `MSB_CONFIG_PATH`) must be refused with the override named; the outside binary must survive. Task 2.
- Exported `MSB_PATH`/`MSB_LIBKRUNFW_PATH`/`MSB_AGENTD_PATH`/`MSB_CONFIG_PATH` must be absent after `setMSBHome`, or the probe can pass while a foreign runtime runs. Task 3.
- A hanging or garbage `msb --version` must be bounded and end in a clear repair-or-fail, not a wedged suite. Tasks 1–2.
- A partial pair from an interrupted install must be cleared and reinstalled, not fail closed. Task 2.
- A matching reused home must pay one version exec and no download. Task 2.

---

### Task 1: Version probe and comparison

**Files:**
- Modify: `internal/sandbox/msb/msbtest/runtime/runtime_msb.go`
- Test: `internal/sandbox/msb/msbtest/runtime/runtime_msb_test.go`

**Interfaces:**
- Consumes: nothing new.
- Produces: `parseMSBVersion(output string) (string, error)`, `versionsEqual(installed, required string) (bool, error)`, `probeMSBVersion(ctx context.Context, path string) (string, error)`, and the seam `var probeRuntimeVersion = probeMSBVersion`.

- [ ] **Step 1: Write the failing tests**

```go
func TestParseMSBVersion(t *testing.T) {
	tests := []struct {
		name    string
		output  string
		want    string
		wantErr bool
	}{
		{name: "plain", output: "msb 0.8.5\n", want: "0.8.5"},
		{name: "v prefix", output: "msb v0.8.5", want: "v0.8.5"},
		{name: "wrong tool", output: "agents-sandbox 1.0.0", wantErr: true},
		{name: "garbage version", output: "msb not-a-version", wantErr: true},
		{name: "empty", output: "", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseMSBVersion(tt.output)
			if (err != nil) != tt.wantErr {
				t.Fatalf("parseMSBVersion(%q) error = %v, wantErr %v", tt.output, err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("parseMSBVersion(%q) = %q, want %q", tt.output, got, tt.want)
			}
		})
	}
}

func TestVersionsEqual(t *testing.T) {
	tests := []struct {
		name     string
		installed string
		required string
		want     bool
		wantErr  bool
	}{
		{name: "equal", installed: "0.8.5", required: "0.8.5", want: true},
		{name: "v prefix equal", installed: "v0.8.5", required: "0.8.5", want: true},
		{name: "older", installed: "0.8.4", required: "0.8.5", want: false},
		{name: "newer", installed: "0.8.6", required: "0.8.5", want: false},
		{name: "invalid", installed: "nope", required: "0.8.5", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := versionsEqual(tt.installed, tt.required)
			if (err != nil) != tt.wantErr {
				t.Fatalf("versionsEqual(%q, %q) error = %v, wantErr %v", tt.installed, tt.required, err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("versionsEqual(%q, %q) = %v, want %v", tt.installed, tt.required, got, tt.want)
			}
		})
	}
}
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test -tags msb -run 'TestParseMSBVersion|TestVersionsEqual' ./internal/sandbox/msb/msbtest/runtime/`
Expected: FAIL to compile — `undefined: parseMSBVersion`, `undefined: versionsEqual`.

- [ ] **Step 3: Implement the parser, comparison, and probe**

In `runtime_msb.go`, add `sync`, `os/exec`, `strings`, and `github.com/Masterminds/semver/v3` imports. Implement:

- `parseMSBVersion` trims the output, requires the `msb ` prefix (`strings.CutPrefix`), trims the remainder, validates it with `semver.NewVersion`, and returns the validated string.
- `versionsEqual` parses both with `semver.NewVersion` and returns `installed.Equal(required)`; a parse error is returned, wrapped with the offending value.
- `probeMSBVersion` runs `exec.CommandContext` with `--version` under a 10-second context derived from the caller's, returns `parseMSBVersion` of stdout, and wraps an exec error.
- Declare `var probeRuntimeVersion = probeMSBVersion` for the later seam.

- [ ] **Step 4: Run them to verify they pass**

Run: `go test -tags msb -run 'TestParseMSBVersion|TestVersionsEqual' ./internal/sandbox/msb/msbtest/runtime/`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/msb/msbtest/runtime/runtime_msb.go internal/sandbox/msb/msbtest/runtime/runtime_msb_test.go
git commit -m "test(msb): parse and compare the installed runtime version"
```

---

### Task 2: Converge the isolated home on the pinned pair

**Files:**
- Modify: `internal/sandbox/msb/msbtest/runtime/runtime_msb.go`
- Test: `internal/sandbox/msb/msbtest/runtime/runtime_msb_test.go`

**Interfaces:**
- Consumes: `parseMSBVersion`, `versionsEqual`, `probeRuntimeVersion` from Task 1.
- Produces: `convergeIsolatedRuntime(ctx context.Context, home string) (string, error)`, `removeHomeRuntimePair(home string) error`, `runtimePairIsHomeOwned(resolved msbSdk.ResolvedRuntime) bool`, and seams `var resolveRuntime = msbSdk.ResolveRuntime`, `var installRuntime = msbSdk.InstallRuntime`.

- [ ] **Step 1: Write the failing tests**

Add helpers and cases (fake home via `t.TempDir()`, seams restored with `t.Cleanup`):

```go
func writeRuntimePair(t *testing.T, home string) {
	t.Helper()
	for _, path := range []string{
		filepath.Join(home, "bin", "msb"),
		filepath.Join(home, "lib", "libkrunfw.so.5.6.1"),
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("fixture"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func homeRuntime(home string) msbSdk.ResolvedRuntime {
	return msbSdk.ResolvedRuntime{
		MSBPath:       filepath.Join(home, "bin", "msb"),
		LibkrunfwPath: filepath.Join(home, "lib", "libkrunfw.so.5.6.1"),
		Origin:        msbSdk.RuntimeOriginHome,
	}
}

func stubRuntimeSeams(t *testing.T, resolve func(msbSdk.RuntimeConfig) (msbSdk.ResolvedRuntime, error),
	probe func(context.Context, string) (string, error),
	install func(context.Context, msbSdk.RuntimeConfig, msbSdk.InstallOptions) (msbSdk.ResolvedRuntime, error)) {
	t.Helper()
	previousResolve, previousProbe, previousInstall := resolveRuntime, probeRuntimeVersion, installRuntime
	t.Cleanup(func() { resolveRuntime, probeRuntimeVersion, installRuntime = previousResolve, previousProbe, previousInstall })
	resolveRuntime, probeRuntimeVersion, installRuntime = resolve, probe, install
}
```

Cases (each with its own `t.Run` where practical):

1. **Matching pair**: resolve returns `homeRuntime(home)`, probe returns `msbSdk.SDKVersion()`; assert the version is returned and `install` is never called.
2. **Older complete pair**: probe returns `"0.8.4"`; the fake `install` records that both pair files still exist when it is called; assert `Force == true` and the pinned version is returned after install.
3. **Newer complete pair**: same as (2) with `"0.8.6"`.
4. **Unparseable version**: probe returns an error; assert install runs.
5. **Not installed**: resolve returns `&msbSdk.Error{Kind: msbSdk.ErrRuntimeNotInstalled}`; assert install runs.
6. **Incomplete pair**: resolve returns `ErrRuntimeIncomplete`; assert the fixture pair is gone when `install` is called.
7. **Foreign origin**: resolve returns `Origin: msbSdk.RuntimeOriginConfiguration`, `MSBPath` pointing at a file outside the home; assert the error names the path, install is never called, and the outside file still exists.
8. **Other resolve error**: assert it is returned and install is never called.
9. **Install error**: assert it is returned with the home named.
10. **Post-install mismatch**: install succeeds, probe still returns `"0.8.4"`; assert the error names home, `0.8.4`, and the pin.
11. **Probe error after install**: assert the error is returned.
12. `TestRemoveHomeRuntimePair`: populate `bin/msb`, `bin/msb.stage-1`, `lib/libkrunfw.so`, `lib/libkrunfw.so.5.6.1`, `lib/v0.8.5/libmsb.so`; after the call, `bin/` is empty, every `libkrunfw*` is gone, and `lib/v0.8.5/libmsb.so` survives.

- [ ] **Step 2: Run them to verify they fail**

Run: `go test -tags msb -run 'TestConvergeIsolatedRuntime|TestRemoveHomeRuntimePair' ./internal/sandbox/msb/msbtest/runtime/`
Expected: FAIL to compile — the new symbols are undefined.

- [ ] **Step 3: Implement convergence**

In `runtime_msb.go`:

- Add `const runtimeInstallTimeout = 15 * time.Minute` and import `time`.
- `convergeIsolatedRuntime`:
  1. `required := msbSdk.SDKVersion()`; `config := msbSdk.RuntimeConfig{Home: home}`.
  2. `resolved, err := resolveRuntime(config)`.
     - `err == nil`: if `!runtimePairIsHomeOwned(resolved)` return an error naming `resolved.MSBPath`, `resolved.Origin`, and the override (`MSB_CONFIG_PATH` or `<home>/config.json`'s `paths.msb`). Otherwise probe `resolved.MSBPath`; when the version parses and `versionsEqual` is true, return it. Otherwise fall through to install.
     - `msbSdk.IsKind(err, msbSdk.ErrRuntimeIncomplete)`: `removeHomeRuntimePair(home)`, then fall through.
     - `msbSdk.IsKind(err, msbSdk.ErrRuntimeNotInstalled)`: fall through without removing.
     - otherwise: return the resolve error.
  3. Install: `installCtx` bounded by `runtimeInstallTimeout`; `installRuntime(installCtx, config, msbSdk.InstallOptions{Force: true})`.
  4. Probe `installed.MSBPath` with the same bounded context; require `versionsEqual`; return the installed version or an error naming home, installed version (or probe error), and the pin.
- `runtimePairIsHomeOwned` returns true for `RuntimeOriginHome` and `RuntimeOriginInstalled` only.
- `removeHomeRuntimePair` removes every entry in `<home>/bin` and every `<home>/lib/libkrunfw*`, tolerating `os.IsNotExist` on both the directory read and each removal, and leaving everything else in `lib/` alone.

- [ ] **Step 4: Run them to verify they pass**

Run: `go test -tags msb -run 'TestConvergeIsolatedRuntime|TestRemoveHomeRuntimePair' ./internal/sandbox/msb/msbtest/runtime/`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/msb/msbtest/runtime/runtime_msb.go internal/sandbox/msb/msbtest/runtime/runtime_msb_test.go
git commit -m "fix(msb): converge the isolated test home on the pinned runtime"
```

---

### Task 3: Once-per-process convergence, `Version()`, and env determinism

**Files:**
- Modify: `internal/sandbox/msb/msbtest/runtime/runtime_msb.go`
- Test: `internal/sandbox/msb/msbtest/runtime/runtime_msb_test.go`

**Interfaces:**
- Consumes: `convergeIsolatedRuntime` from Task 2.
- Produces: `EnsureIsolatedRuntime(t *testing.T)` (same signature, now converging once and recording the result), `Version() string` (empty before convergence, the verified version after), and `setMSBHome` clearing the four overrides.

- [ ] **Step 1: Write the failing tests**

```go
func TestSetMSBHomeClearsRuntimeOverrides(t *testing.T) {
	for _, name := range []string{"MSB_PATH", "MSB_LIBKRUNFW_PATH", "MSB_AGENTD_PATH", "MSB_CONFIG_PATH"} {
		t.Setenv(name, "/somewhere/"+name)
	}
	previousHome := os.Getenv("MSB_HOME")
	previousStore := os.Getenv("MSB_SECRET_STORE")
	t.Cleanup(func() {
		_ = os.Setenv("MSB_HOME", previousHome)
		_ = os.Setenv("MSB_SECRET_STORE", previousStore)
	})

	setMSBHome(t.TempDir())

	for _, name := range []string{"MSB_PATH", "MSB_LIBKRUNFW_PATH", "MSB_AGENTD_PATH", "MSB_CONFIG_PATH"} {
		if value, ok := os.LookupEnv(name); ok {
			t.Errorf("%s = %q after setMSBHome, want it unset", name, value)
		}
	}
	if got := os.Getenv("MSB_HOME"); got == "" {
		t.Error("MSB_HOME is empty after setMSBHome")
	}
	if got := os.Getenv("MSB_SECRET_STORE"); got != "file" {
		t.Errorf("MSB_SECRET_STORE = %q, want file", got)
	}
}

func TestVersionBeforeConvergenceIsEmpty(t *testing.T) {
	previous := isolatedRuntimeVersion
	t.Cleanup(func() { isolatedRuntimeVersion = previous })
	isolatedRuntimeVersion = ""
	if got := Version(); got != "" {
		t.Errorf("Version() = %q before convergence, want empty", got)
	}
}
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test -tags msb -run 'TestSetMSBHomeClearsRuntimeOverrides|TestVersionBeforeConvergenceIsEmpty' ./internal/sandbox/msb/msbtest/runtime/`
Expected: FAIL — `Version` undefined and the overrides still set.

- [ ] **Step 3: Implement**

- Add `var isolatedRuntimeOverrides = []string{"MSB_PATH", "MSB_LIBKRUNFW_PATH", "MSB_AGENTD_PATH", "MSB_CONFIG_PATH"}` and unset each at the end of `setMSBHome`, panicking on error in the existing style.
- Add `var isolatedRuntimeVersion string`, `var isolatedRuntimeConvergenceErr error`, `var isolatedRuntimeConvergence sync.Once`.
- `EnsureIsolatedRuntime`: `isolatedRuntimeConvergence.Do(func() { isolatedRuntimeVersion, isolatedRuntimeConvergenceErr = convergeIsolatedRuntime(context.Background(), isolatedRuntimeHome) })`; `t.Fatalf` on `isolatedRuntimeConvergenceErr`; set `isolatedRuntimeReady = true`.
- `Version() string` returns `isolatedRuntimeVersion`.
- Add the `sync` import if Task 1 did not.

- [ ] **Step 4: Run them to verify they pass**

Run: `go test -tags msb -run 'TestSetMSBHomeClearsRuntimeOverrides|TestVersionBeforeConvergenceIsEmpty' ./internal/sandbox/msb/msbtest/runtime/`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/msb/msbtest/runtime/runtime_msb.go internal/sandbox/msb/msbtest/runtime/runtime_msb_test.go
git commit -m "fix(msb): converge the test runtime once and clear resolver overrides"
```

---

### Task 4: Report the runtime version, refresh stale doc comments

**Files:**
- Modify: `internal/sandbox/msb/nested_virt_msb_test.go`
- Modify: `internal/sandbox/msb/msbtest/runtime/runtime_msb.go` (doc comments)
- Modify: `internal/sandbox/msb/msbtest/runtime/runtime_env.go`
- Modify: `internal/sandbox/image/main_test.go`, `internal/sandbox/image/cache_refresh_msb_test.go`
- Modify: `internal/sandbox/readback/main_test.go`, `internal/sandbox/readback/readback_msb_test.go`

**Interfaces:**
- Consumes: `runtime.Version()` from Task 3.
- Produces: nothing new.

- [ ] **Step 1: Update the failure messages**

In `TestRealClientNestedVirtOpensGuestKVM`, include `runtime.Version()` in the `/dev/kvm` mode failure and the non-root-open failure, in the form `(microsandbox runtime %s)`.

- [ ] **Step 2: Correct every comment the change falsifies**

- `runtime_env.go`: the reuse comment no longer promises that a kept home skips reinstalling the pinned runtime; it skips image re-transfer and installs only when the pair differs.
- `runtime_msb.go`: `InstallIsolatedRuntimeHome` and `EnsureIsolatedRuntime` state that a reused home is version-checked and force-reinstalled on mismatch or an incomplete pair.
- The four `main_test.go`/`*_msb_test.go` comments repeating "skips reinstalling the runtime" say "skips the runtime download unless the pair differs".
- Leave the hostexec reasoning out.

- [ ] **Step 3: Verify compilation**

Run: `CGO_ENABLED=1 go test -tags msb -run '^$' ./internal/sandbox/msb/... ./internal/sandbox/image/... ./internal/sandbox/readback/...`
Expected: `[no tests to run]` for each package, no compile error.

- [ ] **Step 4: Commit**

```bash
git add internal/sandbox/msb/nested_virt_msb_test.go internal/sandbox/msb/msbtest/runtime/runtime_msb.go internal/sandbox/msb/msbtest/runtime/runtime_env.go internal/sandbox/image/main_test.go internal/sandbox/image/cache_refresh_msb_test.go internal/sandbox/readback/main_test.go internal/sandbox/readback/readback_msb_test.go
git commit -m "docs(msb): name the runtime version and drop stale reuse claims"
```

---

### Task 5: Fold the contract into the brain, add the changelog, run the gates

**Files:**
- Modify: `.operator-shared/specs/testing/test-isolation.md`
- Modify: `.operator-shared/catalog.md` (the `specs/testing/` entry)
- Modify: `.operator-shared/guides/dev-environment.md`
- Create: `changelog.d/<next>.fixed.md`
- Delete: `.operator-shared/plans/2026-12-12-msb-reuse-home-runtime-version.md`
- Delete: `.operator-shared/plans/2026-12-12-msb-reuse-home-runtime-version-plan.md`

**Interfaces:**
- Consumes: the implemented behaviour.
- Produces: the durable contract.

- [ ] **Step 1: Amend `specs/testing/test-isolation.md`**

In the isolated-runtime-home section, state: a reused home is version-checked against `msbSdk.SDKVersion()` before the first test; a mismatched complete pair is force-replaced by the SDK installer, an incomplete pair's stray files are removed first, and a resolved pair outside the home (a `paths.msb`/`MSB_CONFIG_PATH` override) is refused; the runtime database and image cache are untouched; `setMSBHome` clears `MSB_PATH`, `MSB_LIBKRUNFW_PATH`, `MSB_AGENTD_PATH`, and `MSB_CONFIG_PATH`; the installed binary, not a marker, is authoritative. Add the stale-runtime symptom to the file's `read_if` and keep the description accurate.

- [ ] **Step 2: Update the catalog and dev guide**

- Catalog `specs/testing/` Read If gains "an msb-tagged test behaves as if an older microsandbox runtime ran, or fails only on a reused `AGENTS_SANDBOX_MSB_TEST_HOME` home after an SDK bump".
- `guides/dev-environment.md`: the SDK-direct home's runtime now self-heals after a bump; its image cache still needs a fresh root for the documented v0.7 case.

- [ ] **Step 3: Changelog fragment**

Run: `scripts/new-changelog-fragment.sh fixed 'The `make test-msb` reused microsandbox home is checked against the SDK-pinned runtime and force-reinstalled when it differs, so an SDK bump no longer runs the previous runtime silently. (#1146)'`
Rename it to the real PR number when the PR exists.

- [ ] **Step 4: Delete the design and plan docs**

```bash
rm .operator-shared/plans/2026-12-12-msb-reuse-home-runtime-version.md .operator-shared/plans/2026-12-12-msb-reuse-home-runtime-version-plan.md
```
and remove the design's catalog entry in the same edit.

- [ ] **Step 5: Run the gates**

```bash
make fmt
make lint
make compile-all
make check
make changelog-presence MODE=branch
```
Expected: every target PASS; `brain-check: ok`.

- [ ] **Step 6: Live verification (KVM host or nested-virt dev VM)**

1. Install the pin, overwrite `<home>/bin/msb` with `#!/bin/sh` printing `msb 0.8.4`, keep `lib/libkrunfw*`, run `make test-msb`: repair line on stderr, download, pass, no manual `rm -rf`.
2. Delete `<home>/lib/libkrunfw*`, run `make test-msb`: partial pair repaired.
3. `make test-msb-cold`: installs the pin, no repair line.
4. Second `make test-msb` on the repaired home: no reinstall.

- [ ] **Step 7: Commit**

```bash
git add .operator-shared changelog.d
git commit -m "docs: record the version-aware msb test home"
```
