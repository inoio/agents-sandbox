---
description: 'TDD implementation plan for #786: merge image home changes into the home volume per file in one throwaway VM, with a manifest image file read without a VM.'
read_if: 'Executing #786: homemanifest codec/merge, guest `home-manifest`/`home-merge` verbs, Docker image manifest read, `ApplyHomeAction` keep sync.'
---

# Image home merge Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** On a `keep` home-volume decision, merge the image's `/home/dev` changes into the existing volume per file, silently.

**Architecture:** A shared stdlib-only `homemanifest` package defines the canonical manifest and the three-way merge; it compiles into the guest helper (inside the image) and into the launcher. The image build writes `/etc/agents-sandbox/home-manifest.json` with the guest helper; the launcher reads it via Docker container create + archive copy (no started container, no VM). `ApplyHomeAction` compares it with `HomeState.HomeManifest` and, when different, runs `home-merge` in one throwaway VM mounted with the existing volume.

**Tech Stack:** Go 1.27, stdlib `crypto/sha256`, `encoding/json`, `archive/tar`; existing `image`, `volume`, `docker`, `state`, `guestcmd` packages.

**Spec:** `.operator-shared/plans/2026-12-31-786-image-home-merge.md`

## Global Constraints

- Equal manifests: no VM, no volume access, no home walk, no hash, no home output.
- Manifest changes only on `keep` (default, configured, `ask` answer, non-interactive fallback); `migrate`/`reset` unchanged.
- No new config key or prompt. Conflicts: keep the user's entry and print one info line per path.
- `--dry-run-vm` records nothing and starts no merge VM.
- Manifest format version 1; reject unsafe paths (absolute, `..`, empty) on parse/merge.
- Guest helper builds standalone (`go.mod` module `agents-sandbox-guest`, stdlib only); the shared package source is embedded under `guestcmd/homemanifest`.

## Review Focus

- A merge is interrupted after copying some files: the next run must converge (ours == theirs is a no-op, not a conflict).
- A path changes type (file↔dir↔symlink): keep the user's entry and report a conflict, unless ours equals base.
- Existing volume has a file the image adds at the same path (pre-manifest state): keep it, do not overwrite, count it once.
- Image or state manifest is malformed or unsafe: fail closed, never touch the volume.
- Volume file stat matches base but content changed: treat as unchanged base (stat-first contract), and do not hash it.

---

### Task 1: Shared manifest codec and walk

**Files:**
- Create: `internal/sandbox/image/guestcmd/homemanifest/manifest.go`
- Test: `internal/sandbox/image/guestcmd/homemanifest/manifest_test.go`
- Modify: `internal/sandbox/image/embed.go`, `internal/sandbox/image/embed_test.go`

**Interfaces:**
- Produces `homemanifest.Version = 1`; `Kind` (`KindFile`, `KindDir`, `KindSymlink`); `Entry{Path, Kind, Mode, Size, MtimeUnixNano, Digest, Target}`; `Manifest{Version, Entries}`; `Walk(root) (Manifest, error)`; `Parse(data) (Manifest, error)`; `(Manifest).Encode() ([]byte, error)`; `(Manifest).Equal(Manifest) bool`.
- JSON: `{"v":1,"e":[{"p":..,"k":..,"m":..,"s":..,"t":..,"d":..,"l":..}]}`; fields omit empty; entries sorted by `Path`; `Path` is slash-separated relative to root; root itself excluded; mode is permission bits; file digest is lowercase hex sha256; symlink target is `Target`.

- [ ] **Step 1: Write failing tests** in `manifest_test.go`: `TestWalkRecordsFileDirSymlink` (temp tree with file, subdir, symlink; asserts exact entries/digest/size/mtime/mode/target), `TestEncodeIsCanonical` (entries in reverse -> sorted compact JSON, round-trips through `Parse`), `TestParseRejectsUnsafePath` (`../x`, `/x`, `a/../b`, duplicates, `v:2`), `TestEqualIgnoresOrdering`.
- [ ] **Step 2: Run** `go test ./internal/sandbox/image/guestcmd/homemanifest/` -> FAIL (package missing).
- [ ] **Step 3: Implement** `manifest.go`. `Walk` uses `os.Lstat` without following symlinks, walks directories recursively, records `Mode` from `info.Mode().Perm()`, regular-file `Size`, `MtimeUnixNano`, SHA-256; directories and symlinks have empty `Digest`. `Parse` validates version, kinds, path safety/cleanliness, duplicates, and required fields; `Encode` validates then sorts a copy and uses `json.Marshal` (no indent).
- [ ] **Step 4: Make the nested package available to the guest helper build** in `embed.go`: `guestHelperSourceFiles` walks `guestcmd` recursively (skip `_test.go`), returning paths like `guestcmd/homemanifest/manifest.go`; update `embed_test.go` to assert the shared file is in the synthetic context. Run `go test ./internal/sandbox/image/... -run 'TestGuestHelper|TestEmbed'`.
- [ ] **Step 5: Commit** `add shared home manifest codec`.

### Task 2: Three-way merge core and guest verbs

**Files:**
- Create: `internal/sandbox/image/guestcmd/homemanifest/merge.go`
- Create: `internal/sandbox/image/guestcmd/home_manifest.go`, `internal/sandbox/image/guestcmd/home_merge.go`
- Test: `internal/sandbox/image/guestcmd/homemanifest/merge_test.go`, `internal/sandbox/image/guestcmd/home_manifest_test.go`
- Modify: `internal/sandbox/image/guestcmd/main.go`

**Interfaces:**
- Produces in `homemanifest`: `MergeRequest{Base *Manifest, Theirs Manifest}` (JSON `base`, `theirs`), `MergeResult{Conflicts []string, Kept int}` (JSON `conflicts`, `kept`), `Merge(root string, req MergeRequest) (MergeResult, error)`.
- Guest verbs: `home-manifest <root>` prints `Encode(Walk(root))` to stdout; `home-merge <root>` reads `MergeRequest` JSON from stdin, prints `MergeResult` JSON to stdout. Exit code 2 on invalid args, 1 on failure.

- [ ] **Step 1: Write failing merge tests** covering every spec table row plus Review Focus: new file copied; user deletion preserved; image changed with ours==base updated; image removal with ours==base removed; both changed keeps ours and lists path once; user-changed untouched by image untouched; ours==theirs converges with no conflict; type conflict keeps ours; pre-manifest (`Base:nil`) copies absent, keeps existing and counts `Kept`; removes base directories only when left empty; malformed/untrusted path errors without changing the volume; stat-matching base file with mode `000` succeeds without hashing.
- [ ] **Step 2: Run** `go test ./internal/sandbox/image/guestcmd/homemanifest/` -> FAIL.
- [ ] **Step 3: Implement** `Merge` in `merge.go`: validate all paths first; walk `root` stat-first against `Base` (hash a regular file only when mode/size/mtime differ from base, or when no base entry); apply the table with `os.MkdirAll`/write-temp-rename/chmod/`os.Remove`/`os.RemoveAll` only for emptied base dirs, preserving symlinks; conflicts sorted. Pre-manifest uses existence only. Return a descriptive error on filesystem failure.
- [ ] **Step 4: Run** merge tests -> PASS.
- [ ] **Step 5: Write failing guest-verb tests** in `home_manifest_test.go` calling `runProgram("agents-sandbox-guest", []string{"home-manifest", dir}, ...)` and `home-merge` with stdin; assert stdout JSON and exit codes; update `main.go` usage only if needed.
- [ ] **Step 6: Implement** the two verbs and wire them in `runProgram` (`case "home-manifest":`, `case "home-merge":`), passing `stdin`/`stdout`/`stderr`. Verify `go test ./internal/sandbox/image/guestcmd/...` PASS.
- [ ] **Step 7: Commit** `add home manifest and merge guest verbs`.

### Task 3: Record and read the image manifest

**Files:**
- Create: `internal/sandbox/image/home_manifest.go`, `internal/sandbox/image/home_manifest_test.go`
- Modify: `internal/sandbox/image/dockerfile.go`, `internal/sandbox/image/dockerfile_test.go`
- Modify: `internal/sandbox/docker/docker.go`, `internal/sandbox/docker/dockertest/testmock.go`

**Interfaces:**
- Produces: `image.HomeManifestPath = "/etc/agents-sandbox/home-manifest.json"`; `var ErrNoHomeManifest = errors.New(...)`; `image.ReadHomeManifest(ctx, dclient docker.Client, imageRef string) (homemanifest.Manifest, error)`.
- Produces docker client method: `ReadImageFile(ctx context.Context, imageRef, path string) ([]byte, error)` (returns `docker.ErrNotFound`-wrapped error when missing).

- [ ] **Step 1: Write failing tests** in `home_manifest_test.go`: fake docker returns manifest bytes -> parsed manifest; missing file -> `errors.Is(err, ErrNoHomeManifest)`; malformed bytes -> error. In `dockerfile_test.go`: `TestRunnerImageWritesHomeManifest` asserts the block runs `/opt/agents-sandbox/libexec/agents-sandbox-guest home-manifest /home/dev > /etc/agents-sandbox/home-manifest.json` as root after the project body/helper and before `launcherToolsBlock`, restores `USER dev`, and `guestHelperLabelValue` names the new verbs; assert the helper label value matches new constant.
- [ ] **Step 2: Run** `go test ./internal/sandbox/image/... -run 'HomeManifest|RunnerImageWritesHomeManifest|GuestHelperLabel'` -> FAIL.
- [ ] **Step 3: Implement the build block** in `dockerfile.go`: add `homeManifestBlock()` (`USER root\nRUN set -e; ... home-manifest /home/dev > ...; chmod 0644 ...\nUSER dev\n`) and append it in `runnerStage` after `finalizationBlock()`, before `runtimeLibsBlock()`. Bump `guestHelperLabelValue` to include `home-manifest` (exact value `filesystem-unix-socket-json-array-count-home-manifest`), updating its doc comment and existing test expectations.
- [ ] **Step 4: Implement `ReadImageFile`** in `docker.go` using moby `ContainerCreate(Image: imageRef)`, deferred `ContainerRemove(Force: true)`, `CopyFromContainer(SourcePath: path)` (read tar entry matching base path; close body); map 404 to existing not-found error helper. Add the method to `docker.Client` and `dockertest.MockDockerClient` (`ReadImageFileFn`).
- [ ] **Step 5: Implement `ReadHomeManifest`** using `ReadImageFile`; parse via `homemanifest.Parse`; translate not-found to `ErrNoHomeManifest`; return wrapped parse errors.
- [ ] **Step 6: Run** tests -> PASS; `go test ./internal/sandbox/image/... ./internal/sandbox/docker/...`.
- [ ] **Step 7: Commit** `record the runner image home manifest`.

### Task 4: Merge on the keep path

**Files:**
- Create: `internal/sandbox/volume/merge.go`, `internal/sandbox/volume/merge_test.go`
- Modify: `internal/sandbox/state/state.go` (`HomeState.HomeManifest string \`yaml:"home_manifest,omitempty"\``), `internal/sandbox/state/state_test.go`
- Modify: `internal/sandbox/volume/volume.go` (`ApplyHomeAction` ActionKeep), `internal/sandbox/volume/prompt_test.go` or new behavior tests in `merge_test.go`

**Interfaces:**
- Consumes `image.ReadHomeManifest`, `homemanifest.*`, `withThrowawaySandbox`.
- Produces: `(vm *Manager) syncHomeManifestOnKeep(ctx, client, k, oldVolume, info, skipVM, ui) error`; `(vm *Manager) recordHomeImageAndManifest(k state.Key, digest, manifest string, ui termio.Logger) error`.
- State YAML gains `home_manifest: <canonical manifest JSON string>`; omitted when empty.

- [ ] **Step 1: Write failing tests**: state YAML round-trip preserves `HomeManifest`. `merge_test.go` using fake docker (manifest bytes) and fake msb: equal state/image manifest -> state digest updated, no sandbox created, no info output, no volume call; differing manifest -> one task sandbox with `homeMount` named volume, exec `agents-sandbox-guest home-merge /mnt/home` with base/theirs stdin, on success state digest+manifest updated and each conflict logged once; merge command failure -> error returned and state/volume unchanged; missing image manifest -> digest recorded, no sandbox, no error; pre-manifest empty state -> base omitted, one summary info line with kept count; `skipVM` -> no sandbox, no state write; malformed manifest -> error, no sandbox.
- [ ] **Step 2: Run** `go test ./internal/sandbox/volume/... -run 'Merge|HomeManifest'` -> FAIL.
- [ ] **Step 3: Add state field** and tests; run `go test ./internal/sandbox/state/`.
- [ ] **Step 4: Implement `syncHomeManifestOnKeep` and `mergeHomeVolume`** in `merge.go`: read state (`state.ReadState(k)`; missing state -> `RecordHomeImage` and return), read image manifest (`ErrNoHomeManifest` -> existing `RecordHomeImage` and return), encode `theirs`; `skipVM` returns without writing; equal string -> `recordHomeImageAndManifest` with no output; pre-manifest vs differing chooses `MergeRequest.Base`; `mergeHomeVolume` creates a throwaway sandbox with `purpose:"home merge"`, mounts `homeMount: Named(oldVolume)`, executes `guest.HelperPath` with `[]string{"home-merge", homeMount}` and `msb.ExecRequest{StdinBytes: requestJSON}`, rejects non-success and parses `MergeResult`; log conflicts with `ui.Infof("home file changed in both the image and the volume; kept your version: %s", path)`; pre-manifest logs `ui.Infof("merged the image's home into the volume; kept %d existing paths", result.Kept)`; only then call `recordHomeImageAndManifest`.
- [ ] **Step 5: Wire `ApplyHomeAction`**: in the `action == ActionKeep` branch call `syncHomeManifestOnKeep` before returning; replace the old `RecordHomeImage` call so `skipVM` and merge errors propagate. Keep migrate/reset branches unchanged except manifest recording in Task 5.
- [ ] **Step 6: Run** `go test ./internal/sandbox/volume/... ./internal/sandbox/prepare/...` -> PASS (update prompt tests that count info lines on equal/manifest path only if their fake image lacks a manifest: those still record digest silently).
- [ ] **Step 7: Commit** `merge image home changes on keep`.

### Task 5: Record manifest on fresh, reset, and migrate volumes; docs

**Files:**
- Modify: `internal/sandbox/volume/state.go` (`EnsureNewHome`), `internal/sandbox/volume/commit.go`, `internal/sandbox/volume/operations.go`, `internal/sandbox/volume/volume.go`
- Test: `internal/sandbox/volume/state_test.go`, `internal/sandbox/volume/operations_test.go`, `internal/sandbox/volume/volume_test.go`
- Modify: `docs/sandboxes.md` (§Changes to the image's home directory, §Volume lifecycle), `docs/configuration/launcher.md` (`home-volume.on-image-change` row)

**Interfaces:**
- `commitNewHomeVolume` gains a trailing `homeManifest string` parameter and sets `cur.HomeManifest = homeManifest`.
- Helper `(vm *Manager) imageManifestForRecord(ctx, digest string, ui termio.Logger) string` returns canonical manifest or empty on `ErrNoHomeManifest`/read error (warn read errors).

- [ ] **Step 1: Write failing tests**: `EnsureNewHome` records image manifest in new state (fake docker manifest bytes); `CmdMigrate`/`CmdReset` commit the image manifest; missing image manifest leaves `HomeManifest` empty; a volume operation with old image still succeeds. Existing tests that construct `commitNewHomeVolume` calls updated for the new arg.
- [ ] **Step 2: Run** `go test ./internal/sandbox/volume/...` -> FAIL.
- [ ] **Step 3: Implement** manifest parameter in `commitNewHomeVolume`; in `EnsureNewHome` set `hs.HomeManifest` from `imageManifestForRecord`; in `volumeOp` compute manifest once and pass to `commitNewHomeVolume`; `CmdMigrate`/`CmdReset` and `ApplyHomeAction` migrate/reset go through it.
- [ ] **Step 4: Run** volume tests -> PASS.
- [ ] **Step 5: Update docs** to state: on `keep`, image home changes merge per file silently (new files arrive, image-updated files the user untouched are updated, conflicts keep the user's version and name the path once); `reset`/`migrate` unchanged. Replace the "reset or transfer by hand" limitation.
- [ ] **Step 6: Run** `make check-docs` and `go test ./internal/sandbox/volume/... ./internal/sandbox/prepare/...`.
- [ ] **Step 7: Commit** `record image manifest for fresh and replacement volumes` and docs commit.

## Final verification

- [ ] `make check` after the last edit; clear `PKGS`.
- [ ] Add `changelog.d/<PR>.<type>.md` once the implementation PR number exists.
