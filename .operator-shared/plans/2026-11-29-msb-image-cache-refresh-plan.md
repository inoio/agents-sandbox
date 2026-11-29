# Refresh the microsandbox image cache after an SDK/runtime crossing — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** After the launcher crosses an msb line, once force-re-load the launcher's runner images so the v0.8 sandbox-create path resolves them locally instead of pulling Docker Hub and failing `Not authorized`.

**Architecture:** A version marker in the private runtime home (`$MSB_HOME/.agents-sandbox/image-cache.version`) records the pinned SDK version whose runtime last refreshed the cache. The CLI preflight, for commands that can create a sandbox, calls `image.EnsureCacheFresh`, which — when the marker is stale or absent — takes a lock, walks the launcher-owned runner refs, and re-`Image.Load`s each from its Docker tag (or removes the entry when the Docker image is gone), then stamps the marker. Failures warn without aborting; the marker is written only on full success.

**Tech Stack:** Go 1.27, Cobra, the microsandbox Go SDK (`github.com/superradcompany/microsandbox/sdk/go` v0.8.3), moby client (`github.com/moby/moby/client` v0.6.3) with `github.com/containerd/errdefs` v1.0.0 for not-found classification, `internal/hostlock` for the lock.

**Spec:** `.operator-shared/plans/2026-11-29-msb-image-cache-refresh-design.md`

## Global Constraints

- Private home is unconditional: `configpaths.MSBHome()`. The marker and lock live at `<MSBHome>/.agents-sandbox/{image-cache.version,image-cache.lock}`.
- Do **not** change `HomeStateSchema` (5) or `RootStateSchema` (4); do not add a `RootState` or `HomeState` field.
- Never parse or edit the runtime's cache/manifest format; the repair is a re-load through the SDK seam only.
- Only launcher-owned refs are touched: filter with `naming.IsRunnerImageRef`.
- Do not hold a `HomeState`, root, or project-VM (`ensure-vm.lock`) lock across the work; use only `image-cache.lock`.
- Production entry points must be inert under test doubles: `image.EnsureCacheFresh` no-ops unless `msb.IsRealClient()`.
- Test placement per `AGENTS.md`: `foo.go` → `foo_test.go` in the same package (`package image`); doubles come from `internal/sandbox/msb/msbtest` and `internal/sandbox/docker/dockertest`; use `configpathstest.WithMockConfigPaths(t)` for the home.
- No new Go module. Host-only regression test carries the `msb` build tag and is excluded from `make check`.
- Run `make fmt` / `make lint` after edits; `make check` before finalizing.

## Review Focus

Five failure modes the spec implies but no single task's happy-path test would otherwise cover; each gets its test in the owning task:

1. A cached runner ref whose slug/agent can't be parsed (a legacy prefixed digest ref) is skipped, not fatal. (Task 3)
2. A **transient** `ImageInspect` error must keep the entry and leave the marker unwritten — never delete a valid image. (Tasks 3, 4)
3. A missing or corrupt marker is treated as stale and refreshed, never a crash. (Task 2)
4. Two cached refs for one Docker image are each handled, so no spelling is left stale. (Task 3)
5. Context cancellation mid-refresh leaves the marker unwritten (next run retries) and does not corrupt it. (Task 4)

---

### Task 1: Docker not-found classifier

**Files:**
- Create: `internal/sandbox/docker/errors.go`
- Test: `internal/sandbox/docker/errors_test.go`
- Modify: `go.mod` (move `github.com/containerd/errdefs` from indirect to direct; `go mod tidy`)

**Interfaces:**
- Produces: `func IsNotFound(err error) bool` in package `docker`.

- [ ] **Step 1: Write the failing test**

```go
package docker

import (
	"errors"
	"testing"

	cerrdefs "github.com/containerd/errdefs"
)

func TestIsNotFound(t *testing.T) {
	if IsNotFound(nil) {
		t.Error("nil must not be not-found")
	}
	if !IsNotFound(cerrdefs.NotFound(errors.New("missing"))) {
		t.Error("a containerd not-found error must classify as not-found")
	}
	// A plain error is unknown, not a removal licence: the mocks spell a missing
	// image as errors.New("No such image"), which must NOT be treated as proof.
	if IsNotFound(errors.New("No such image")) {
		t.Error("a plain error must not classify as not-found")
	}
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/sandbox/docker/ -run TestIsNotFound -v`
Expected: FAIL — `undefined: IsNotFound`.

- [ ] **Step 3: Implement**

`internal/sandbox/docker/errors.go`:

```go
package docker

import cerrdefs "github.com/containerd/errdefs"

// IsNotFound reports whether err is a Docker "not found" error. The moby client
// wraps HTTP 404 responses with containerd's errdefs, so this is the only
// reliable not-found signal; every other error (daemon restarting, permission,
// cancellation) is a transient failure the caller must not treat as absence.
func IsNotFound(err error) bool {
	return cerrdefs.IsNotFound(err)
}
```

Then `go mod tidy` (the import makes `containerd/errdefs` a direct dependency).

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/sandbox/docker/ -run TestIsNotFound -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/docker/errors.go internal/sandbox/docker/errors_test.go go.mod go.sum
git commit -m "feat(docker): classify a not-found image inspect error"
```

---

### Task 2: Cache marker and freshness gate

**Files:**
- Create: `internal/sandbox/image/cache_refresh.go`
- Test: `internal/sandbox/image/cache_refresh_test.go`

**Interfaces:**
- Produces (package `image`):
  - `const cacheMarkerName = "image-cache.version"`, `const cacheLockName = "image-cache.lock"`
  - `func cacheStateDir() string` — `<configpaths.MSBHome()>/.agents-sandbox`
  - `func cacheFresh(runtimeVersion string) bool` — true iff the marker exists and its trimmed content equals `runtimeVersion`; any error → false
  - `func writeCacheMarker(runtimeVersion string) error` — atomic write (use `internal/atomicwrite.WriteFile` if it fits, else `os.WriteFile` mode 0600)
  - `func acquireCacheLock() (func(), error)` — `hostlock.AcquireExclusive(cacheStateDir(), cacheLockName)`

- [ ] **Step 1: Write the failing tests**

```go
package image

import (
	"os"
	"path/filepath"
	"testing"

	configpathstest "github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
)

func TestCacheFresh(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if cacheFresh("0.8.3") {
		t.Error("an absent marker must be stale")
	}
	if err := writeCacheMarker("0.8.3"); err != nil {
		t.Fatalf("writeCacheMarker: %v", err)
	}
	if !cacheFresh("0.8.3") {
		t.Error("the recorded version must be fresh")
	}
	if cacheFresh("0.8.4") {
		t.Error("a different version must be stale")
	}
}

func TestCacheFreshTreatsGarbageAsStale(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	if err := os.MkdirAll(cacheStateDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cacheStateDir(), cacheMarkerName), []byte("  \n junk "), 0o600); err != nil {
		t.Fatal(err)
	}
	if cacheFresh("0.8.3") {
		t.Error("unparsable marker content must be refreshed, not trusted")
	}
}
```

- [ ] **Step 2: Run to verify it fails**

Run: `go test ./internal/sandbox/image/ -run 'TestCacheFresh' -v`
Expected: FAIL — `undefined: cacheFresh` / `cacheStateDir`.

- [ ] **Step 3: Implement the marker, gate, and lock**

Marker path: `filepath.Join(configpaths.MSBHome(), ".agents-sandbox")`. `cacheFresh` reads the file, trims, and compares; a missing file or any read error returns false (stale → refresh). `writeCacheMarker` creates the dir and writes `runtimeVersion+"\n"` mode 0600. `acquireCacheLock` wraps `hostlock.AcquireExclusive(cacheStateDir(), cacheLockName)`.

- [ ] **Step 4: Run to verify it passes**

Run: `go test ./internal/sandbox/image/ -run 'TestCacheFresh' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/image/cache_refresh.go internal/sandbox/image/cache_refresh_test.go
git commit -m "feat(image): add the image-cache version marker and lock"
```

---

### Task 3: The reload walk

**Files:**
- Modify: `internal/sandbox/image/cache_refresh.go`
- Test: `internal/sandbox/image/cache_refresh_test.go`

**Interfaces:**
- Consumes: Task 1's `docker.IsNotFound`.
- Produces (package `image`):
  - `type CacheRefreshReport struct { Reloaded, Removed, Failed []string }`
  - `type CacheRefreshUI interface { termio.Logger; termio.SpinnerFactory }`
  - `func runnerImageDockerTag(ref string) (string, bool)`
  - `func refreshRunnerImages(ctx context.Context, dclient docker.Client, mclient msb.ImageStore) (CacheRefreshReport, error)`

- [ ] **Step 1: Write the failing tests**

Cover, with `msbtest.MockImageStore` (`ImageListFn`, `ImageLoadFn`, `ImageRemoveFn`) and `dockertest.MockDockerClient` (`ImageInspectFn`, `ImageSaveFn`):

```go
// A runner ref maps to its Docker tag; a legacy prefixed ref does not map.
func TestRunnerImageDockerTag(t *testing.T) {
	if tag, ok := runnerImageDockerTag("myproj-1mjusbm3wikhb0:opencode.0123456789abcdef"); !ok ||
		tag != naming.DockerImageRef("myproj-1mjusbm3wikhb0", "opencode") {
		t.Fatalf("content ref mapped to (%q,%v)", tag, ok)
	}
	if tag, ok := runnerImageDockerTag("myproj-1mjusbm3wikhb0:opencode-latest"); !ok || tag == "" {
		t.Fatalf("name ref must map")
	}
	if _, ok := runnerImageDockerTag("agents-sandbox/runner-myproj:4e8oeqohbmalok"); ok {
		t.Error("a legacy prefixed digest ref must not map")
	}
}

// Docker present → save+load under the ref; two refs for one image are both reloaded.
func TestRefreshReloadsEachRef(t *testing.T) { /* ImageList returns two runner refs; assert ImageLoadFn called for each */ }

// Docker not-found → remove, not reload.
func TestRefreshRemovesWhenDockerImageGone(t *testing.T) { /* ImageInspectFn returns cerrdefs.NotFound(...); assert ImageRemoveFn(ref, true) */ }

// A transient inspect error keeps the entry and records a failure (no load, no remove).
func TestRefreshKeepOnTransientInspectError(t *testing.T) { /* ImageInspectFn returns errors.New("daemon down"); assert report.Failed has the ref, no load/remove */ }
```

- [ ] **Step 2: Run to verify it fails**

Run: `go test ./internal/sandbox/image/ -run 'TestRunnerImageDockerTag|TestRefresh' -v`
Expected: FAIL — undefined symbols.

- [ ] **Step 3: Implement**

`runnerImageDockerTag`: parse with `naming.ParseImageTag(ref)`; when `Slug == "" || Agent == ""` return `("", false)`; else `naming.DockerImageRef(info.Slug, info.Agent), true`.

`refreshRunnerImages`: `mclient.ImageList`; for each handle, take `ref := h.Reference()`; skip unless `naming.IsRunnerImageRef(ref)`; map with `runnerImageDockerTag`, skip unmapped; then:
- `dclient.ImageInspect(ctx, tag)` returns nil → `save, err := dclient.ImageSave(ctx, []string{tag})`; on error or `mclient.ImageLoad(ctx, ref, save)` error, append `ref` to `Failed`; else append to `Reloaded`; always `save.Close()`.
- `docker.IsNotFound(err)` → `mclient.ImageRemove(ctx, ref, true)`; error → `Failed`, else `Removed`.
- default → `Failed`.

Return the report and no error (per-image failures are data, not a function error). Use a spinner only in Task 4.

- [ ] **Step 4: Run to verify it passes**

Run: `go test ./internal/sandbox/image/ -run 'TestRunnerImageDockerTag|TestRefresh' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/image/cache_refresh.go internal/sandbox/image/cache_refresh_test.go
git commit -m "feat(image): reload launcher runner images from their Docker tags"
```

---

### Task 4: RefreshRunnerImages and EnsureCacheFresh

**Files:**
- Modify: `internal/sandbox/image/cache_refresh.go`
- Test: `internal/sandbox/image/cache_refresh_test.go`

**Interfaces:**
- Consumes: the marker/lock (Task 2) and `refreshRunnerImages` (Task 3).
- Produces (package `image`):
  - `func RefreshRunnerImages(ctx context.Context, dclient docker.Client, mclient msb.ImageStore, ui CacheRefreshUI, runtimeVersion string) (CacheRefreshReport, error)`
  - `func EnsureCacheFresh(ctx context.Context, ui CacheRefreshUI) (CacheRefreshReport, error)`

- [ ] **Step 1: Write the failing tests**

```go
// Marker current → no walk (ImageList not called), no notice, nil error.
func TestRefreshNoopWhenFresh(t *testing.T) { /* writeCacheMarker("0.8.3"); call with "0.8.3"; assert no ImageList */ }

// Stamp only on full success: a failed image leaves the marker unwritten.
func TestRefreshDoesNotStampOnFailure(t *testing.T) { /* one ref, transient inspect error; call; assert cacheFresh(...) is false */ }

// Walk succeeds → marker written with the version.
func TestRefreshStampsOnSuccess(t *testing.T) { /* one ref reloads; assert cacheFresh("0.8.3") true */ }

// Cancellation mid-walk leaves the marker unwritten.
func TestRefreshCancelledLeavesMarkerUnwritten(t *testing.T) { /* ImageLoadFn returns context.Canceled; assert marker unwritten */ }
```

- [ ] **Step 2: Run to verify it fails**

Run: `go test ./internal/sandbox/image/ -run 'TestRefresh(Noop|DoesNot|Stamps|Cancelled)' -v`
Expected: FAIL — undefined `RefreshRunnerImages`.

- [ ] **Step 3: Implement**

`RefreshRunnerImages`:
1. If `cacheFresh(runtimeVersion)` → return zero report, nil.
2. `release, err := acquireCacheLock()`; on error return it; `defer release()`.
3. Re-check `cacheFresh(runtimeVersion)` under the lock → return if now fresh.
4. `ui.Infof("refreshing the runner image cache for the microsandbox update")`; `spin := ui.Spinner("Refreshing runner image cache")`.
5. `report, err := refreshRunnerImages(ctx, dclient, mclient)`.
6. If `err != nil` or `len(report.Failed) > 0` → `spin.StopError(...)`, return the report and an error naming the failed refs (so the caller warns); never stamp.
7. `spin.Stop()`; `writeCacheMarker(runtimeVersion)`; return the report.

`EnsureCacheFresh`: `if !msb.IsRealClient() { return CacheRefreshReport{}, nil }`; else `RefreshRunnerImages(ctx, docker.Get(), msb.Get(), ui, msb.PinnedRuntimeVersion())`.

- [ ] **Step 4: Run to verify it passes**

Run: `go test ./internal/sandbox/image/ -run 'TestRefresh' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/image/cache_refresh.go internal/sandbox/image/cache_refresh_test.go
git commit -m "feat(image): refresh the msb image cache once per pinned SDK version"
```

---

### Task 5: CLI preflight hook

**Files:**
- Modify: `cmd/agents-sandbox/commands.go`
- Test: `cmd/agents-sandbox/commands_test.go` (new) or the nearest existing preflight test file

**Interfaces:**
- Consumes: `image.EnsureCacheFresh` (Task 4).
- Produces (package `main` in `cmd/agents-sandbox`): `var refreshImageCache = image.EnsureCacheFresh`, `func commandRefreshesImageCache(cmd *cobra.Command) bool`, `func runImageCacheRefresh(ctx context.Context, ui termio.Logger)`.

- [ ] **Step 1: Write the failing tests**

```go
func TestCommandRefreshesImageCache(t *testing.T) {
	for _, name := range []string{cmdRun, cmdShell, cmdMigrate, cmdReset, cmdEdit} {
		if !commandRefreshesImageCache(&cobra.Command{Use: name}) {
			t.Errorf("%s must refresh", name)
		}
	}
	for _, name := range []string{cmdList, cmdImage, cmdPrune, cmdDoctor} {
		if commandRefreshesImageCache(&cobra.Command{Use: name}) {
			t.Errorf("%s must not refresh", name)
		}
	}
}
```

Plus a preflight test that stubs `refreshImageCache` and asserts it is called (and a non-match command is not), following the `prepareMSBRuntime` stub pattern in `cli_test.go`.

- [ ] **Step 2: Run to verify it fails**

Run: `go test ./cmd/agents-sandbox/ -run 'TestCommandRefreshesImageCache' -v`
Expected: FAIL — undefined.

- [ ] **Step 3: Implement**

In `PersistentPreRunE`, after `prepareMSBRuntime(...)` succeeds (the non-preview branch), before `return nil`:

```go
if commandRefreshesImageCache(cmd) {
    runImageCacheRefresh(cmd.Context(), ui)
}
return nil
```

`commandRefreshesImageCache` switches on `cmd.Name()` over `cmdRun`, `cmdShell`, `cmdMigrate`, `cmdReset`, `cmdEdit` (the `sandbox run`/`shell` subcommands share those names). `runImageCacheRefresh` calls the seam and, on error, `ui.Warnf("could not refresh the runner image cache for the microsandbox update: %v", err)` — it never returns an error that aborts the command.

- [ ] **Step 4: Run to verify it passes**

Run: `go test ./cmd/agents-sandbox/ -run 'TestCommandRefreshesImageCache|TestPreflight' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/agents-sandbox/commands.go cmd/agents-sandbox/commands_test.go
git commit -m "feat(cli): refresh the msb image cache on sandbox-creating commands"
```

---

### Task 6: Doctor line

**Files:**
- Modify: `internal/sandbox/image/cache_refresh.go` (export the marker read)
- Modify: `internal/sandbox/doctor/doctor.go` (`checkMsb`)
- Test: `internal/sandbox/doctor/doctor_test.go`

**Interfaces:**
- Produces: `func CacheMarkerVersion() (string, bool)` in package `image` — the recorded version and whether the marker is present.

- [ ] **Step 1: Write the failing test**

Add a doctor test asserting the msb check block includes a line reporting the image-cache marker: present and equal to the pinned runtime → "image cache current"; absent or different → a line naming the recorded state. Use the existing `doctor_test.go` seams.

- [ ] **Step 2: Run to verify it fails**

Run: `go test ./internal/sandbox/doctor/ -run TestCheckMsb -v`
Expected: FAIL — the expected line is missing.

- [ ] **Step 3: Implement**

`CacheMarkerVersion` reads the marker and returns `(trimmed, true)` or `("", false)`. In `checkMsb`, compare it to `msb.PinnedRuntimeVersion()` and append a line: `image cache current for msb <version>` or `image cache written by msb <recorded|unknown>; it will refresh on the next sandbox-creating run`.

- [ ] **Step 4: Run to verify it passes**

Run: `go test ./internal/sandbox/doctor/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/image/cache_refresh.go internal/sandbox/doctor/doctor.go internal/sandbox/doctor/doctor_test.go
git commit -m "feat(doctor): report the msb image-cache marker"
```

---

### Task 7: Host-only regression test (msb tag)

**Files:**
- Create: `internal/sandbox/image/cache_refresh_msb_test.go`

**Interfaces:**
- Consumes: `RefreshRunnerImages` (Task 4), the real `docker.RealClient()` and the real msb client.

- [ ] **Step 1: Write the test**

Build-tag `//go:build msb`. Follow the real-runtime bootstrap in `internal/sandbox/msb/realstack_msb_test.go` (isolated `MSB_HOME` via `configpathstest.WithMockConfigPaths`, real runtime installed). Then:

1. `docker save` a tiny `FROM scratch` image built for the test, and `ImageLoad` it under a launcher-style ref, e.g. `myproj-1mjusbm3wikhb0:opencode2.0123456789abcdef`.
2. Strip `pull_auth` from the home's `cache/manifests/*.json` to reproduce a v0.7-written manifest (a file copy that removes the field, in the test's temp home only).
3. `CreateSandbox(<name>, WithImage(ref))` → assert the error string contains `Not authorized` (the resolution failure; it does not need KVM).
4. `RefreshRunnerImages(ctx, docker.RealClient(), msb.Get(), ui, msb.PinnedRuntimeVersion())`.
5. `CreateSandbox` again → assert the error does **not** contain `Not authorized` (without KVM it fails later at start, which is the expected "resolved" signal).

- [ ] **Step 2: Run on a host**

Run: `CGO_ENABLED=1 go test -tags msb ./internal/sandbox/image/ -run TestImageCacheCrossingRepro -v`
Expected: PASS. (Excluded from `make check`; requires docker and the microsandbox runtime.)

- [ ] **Step 3: Commit**

```bash
git add internal/sandbox/image/cache_refresh_msb_test.go
git commit -m "test(image): pin the v0.7→v0.8 cache-crossing reproduction"
```

---

### Task 8: Docs, spec, guide, changelog, upstream issue

**Files:**
- Create: `.operator-shared/specs/runner-image/image-cache-refresh.md`
- Modify: `docs/troubleshooting.md`, `.operator-shared/guides/dev-environment.md`, `.operator-shared/catalog.md`

- [ ] **Step 1: Write the spec**

`.operator-shared/specs/runner-image/image-cache-refresh.md` (frontmatter `description`/`read_if`): the crossing (v0.7 manifest lacks `pull_auth`, v0.8 pulls on a local ref), the marker/lock, the preflight hook and its command set, the iterate-refs and not-found-only-removal rules, inform-don't-prompt, the stamp-on-success rule, and the host-only test command. Add its catalog entry under `specs/runner-image/` and the plan/design entry alongside `plans/`.

- [ ] **Step 2: Update the user docs and the dev guide**

`docs/troubleshooting.md`: a subsection for the `registry error: Not authorized` symptom — it is automatic and one-time; how to force it by deleting `$MSB_HOME/.agents-sandbox/image-cache.version`. `.operator-shared/guides/dev-environment.md`: revise the "Reused journey cache" trap to say the launcher now refreshes automatically; the fresh-`MSB_REUSE_ROOT` workaround remains for a pre-fix binary or a manually seeded root.

- [ ] **Step 3: Changelog fragment**

`changelog.d/<PR-number>.fixed.md`: one paragraph — a launcher upgraded across an msb line now refreshes the runner-image cache once so locally built images resolve, instead of failing a sandbox create with a Docker Hub `Not authorized`.

- [ ] **Step 4: File the upstream issue**

```bash
gh issue create --repo superradcompany/microsandbox \
  --title "Local image manifests without pull_auth are pulled from the registry" \
  --body "An image cached by the v0.7 runtime has no pull_auth field in its cached manifest; the v0.8 create path treats the local reference as remote and pulls it (normalizing to docker.io/library/<name>), failing with 'Not authorized'. A local manifest missing pull_auth should be treated as local_archive."
```

- [ ] **Step 5: Run the gates and commit**

Run: `make fmt && make check`
Expected: PASS.

```bash
git add .operator-shared/specs/runner-image/image-cache-refresh.md docs/troubleshooting.md \
  .operator-shared/guides/dev-environment.md .operator-shared/catalog.md changelog.d/
git commit -m "docs: document the msb image-cache refresh"
```

---

## Self-Review Notes

- **Spec coverage:** the marker/lock (T2), the iterate-refs walk with not-found-only removal (T3), the compose + stamp-on-success (T4), the preflight hook and command set (T5), doctor (T6), the host repro (T7), docs/spec/changelog/upstream (T8) map one-to-one to the design's decisions and verification.
- **Type consistency:** `CacheRefreshReport`/`CacheRefreshUI`/`runnerImageDockerTag`/`refreshRunnerImages`/`RefreshRunnerImages`/`EnsureCacheFresh`/`cacheFresh`/`writeCacheMarker`/`acquireCacheLock`/`CacheMarkerVersion` are used with the same names and signatures across tasks.
- **Review Focus** lines each name their owning task above.
