# Guest login shell Implementation Plan

> **Status: implemented (PR #1029).** This file is the task record, not a resume point. Later review fixups made
> four steps diverge from the code as first planned: the session caches the **connected VM's** digest rather than
> the prepared `imageInfo.Digest`, `Resolve` rejects `nologin`/`false`/`true` through `usableLoginShell`, the
> volume-edit attach failure returns `editSessionPreservedError` instead of warning and continuing, and the
> volume-edit start check runs in a separate mount-free sandbox so a failed check aborts the edit. The current
> contract is `specs/runner-image/login-shell-path.md`.

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Run `run`, `shell`, and volume-edit attaches through the guest `dev` account's login shell instead of a hardcoded `/bin/bash`, resolving it once per runner-image digest and remembering it.

**Architecture:** A new leaf `internal/sandbox/loginshell` parses `/etc/passwd` through the sandbox filesystem and caches `{image_digest, shell}` in `HomeState.login_shell`. `prepare.Session` exposes the prepared image digest; the attach paths call `loginshell.Ensure` and pass the returned shell to `AttachWith`. `-l`/`-lc` and the profile.d PATH merge are unchanged.

**Tech Stack:** Go 1.27, `internal/sandbox/state` locked transactions, `internal/sandbox/msb` sandbox filesystem.

**Spec:** `.operator-shared/plans/2026-12-04-guest-login-shell-design.md`

## Global Constraints

- No new module dependencies; standard library only in the new package.
- The fallback shell is `/bin/sh`; the launcher must never pass an empty command to `AttachWith`.
- The resolved shell comes from the `dev` account for every attach user, including `--root`.
- The cache is valid only when its recorded image digest equals the run's image digest; an empty digest bypasses the cache entirely.
- `HomeStateSchema` 5 → 6; never edit an existing pinned field set in `schema_test.go`.
- User-facing docs follow `STYLEGUIDE.md`; specs live in `.operator-shared/`; changelog fragment is `changelog.d/1029.changed.md`.

## Review Focus

- `/etc/passwd` has no `dev` entry, an empty shell, a relative shell, or `nologin` → `Ensure` returns `/bin/sh`, never an empty or unusable command.
- The project has no state file (fresh project, throwaway volume-edit sandbox) → the shell resolves and the attach proceeds without creating a partial state document.
- The state document is unreadable or a write fails → resolution still returns a usable shell and the attach proceeds.
- The runner image changed but a shell for the old image is recorded → the old shell is not reused.
- `--root` runs with the same resolved shell, not root's own passwd entry.

---

### Task 1: State section `login_shell` and schema 6

**Files:**
- Modify: `internal/sandbox/state/state.go`
- Modify: `internal/sandbox/state/schema.go`
- Modify: `internal/sandbox/state/schema_test.go`
- Test: `internal/sandbox/state/state_test.go`
- Modify: `.operator-shared/specs/state/state-model.md`

**Interfaces:**
- Consumes: nothing.
- Produces:
  - `type LoginShellState struct { ImageDigest string; Shell string }` in package `state`, YAML keys `image_digest` and `shell`.
  - `HomeState.LoginShell *LoginShellState`, YAML key `login_shell`.

- [ ] **Step 1: Write the failing round-trip test**

Append to `internal/sandbox/state/state_test.go`:

```go
func TestHomeStateLoginShellRoundTrips(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := Key{Slug: "proj", Agent: "opencode"}
	if err := writeState(k, HomeState{
		HomeVolume: "vol",
		LoginShell: &LoginShellState{ImageDigest: "sha256:abc", Shell: "/usr/bin/zsh"},
	}); err != nil {
		t.Fatalf("writeState: %v", err)
	}

	got, err := ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if got.LoginShell == nil {
		t.Fatal("LoginShell = nil, want the recorded shell")
	}
	if *got.LoginShell != (LoginShellState{ImageDigest: "sha256:abc", Shell: "/usr/bin/zsh"}) {
		t.Errorf("LoginShell = %+v, want {sha256:abc /usr/bin/zsh}", *got.LoginShell)
	}
}
```

- [ ] **Step 2: Run it to verify it fails**

Run: `go test ./internal/sandbox/state -run TestHomeStateLoginShellRoundTrips`

Expected: compile failure, `undefined: LoginShellState`.

- [ ] **Step 3: Add the wire type and field, bump the schema**

In `internal/sandbox/state/state.go`, above `HomeState`:

```go
// LoginShellState records the login shell resolved for a runner image, so an
// unchanged image is not re-probed on every attach. The digest travels beside
// the shell because prepare updates HomeState.ImageDigest on an image change
// without touching this section.
type LoginShellState struct {
	ImageDigest string `yaml:"image_digest"`
	Shell       string `yaml:"shell"`
}
```

Add to `HomeState`, after `MountState`:

```go
	// LoginShell records the guest account's login shell for the runner image.
	LoginShell *LoginShellState `yaml:"login_shell,omitempty"`
```

In `internal/sandbox/state/schema.go`, set `HomeStateSchema = 6`.

- [ ] **Step 4: Run the round-trip test to verify it passes**

Run: `go test ./internal/sandbox/state -run TestHomeStateLoginShellRoundTrips`

Expected: PASS.

- [ ] **Step 5: Pin the new schema field set**

Run: `go test ./internal/sandbox/state -run TestHomeStateSchemaFieldsArePinned`

Expected: FAIL naming `HomeStateSchema = 6`.

In `internal/sandbox/state/schema_test.go`, add a `6:` entry to `homeStateSchemaFields` that is the existing `5:` slice plus `"login_shell"`, `"login_shell.image_digest"`, and `"login_shell.shell"`, kept sorted (the slice literal above shows the sorted order; insert the three paths in their sorted positions). Do not change the `5:` entry.

- [ ] **Step 6: Run the schema tests to verify they pass**

Run: `go test ./internal/sandbox/state`

Expected: PASS.

- [ ] **Step 7: Register the section with its owner**

In `.operator-shared/specs/state/state-model.md`, add a row to the Feature-owned sections table:

```markdown
| `home.login_shell` | `LoginShellState` | `internal/sandbox/loginshell` | `loginshell.Ensure` (read and best-effort record inside its own `WithHomeState`) |
```

- [ ] **Step 8: Commit**

```bash
git add internal/sandbox/state/state.go internal/sandbox/state/schema.go \
  internal/sandbox/state/schema_test.go internal/sandbox/state/state_test.go \
  .operator-shared/specs/state/state-model.md \
  .operator-shared/plans/2026-12-04-guest-login-shell-design.md
git commit -m "feat(state): record the guest login shell per runner image"
```

---

### Task 2: `loginshell` resolve-and-remember package

**Files:**
- Create: `internal/sandbox/loginshell/loginshell.go`
- Test: `internal/sandbox/loginshell/loginshell_test.go`
- Modify (test-only seeding helper is local to the new test file)

**Interfaces:**
- Consumes: `state.LoginShellState`, `state.WithHomeState`, `state.ReadState`.
- Produces:
  - `const DefaultShell = "/bin/sh"`
  - `type FileReader interface { ReadString(ctx context.Context, path string) (string, error) }`
  - `func Resolve(ctx context.Context, files FileReader, user string) (string, error)`
  - `func Ensure(ctx context.Context, k state.Key, files FileReader, imageDigest, user string, ui termio.Logger) string`

- [ ] **Step 1: Write the failing tests**

Create `internal/sandbox/loginshell/loginshell_test.go` with `package loginshell_test`:

```go
func TestResolveReadsTheUsersShell(t *testing.T) {
	fs := msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(
		"root:x:0:0:root:/root:/bin/bash\n" +
			"dev:x:1000:1000::/home/dev:/usr/bin/zsh\n",
	)})
	got, err := loginshell.Resolve(context.Background(), fs, "dev")
	if err != nil || got != "/usr/bin/zsh" {
		t.Fatalf("Resolve = (%q, %v), want /usr/bin/zsh", got, err)
	}
}

func TestResolveRejectsUnusableEntries(t *testing.T) {
	for name, passwd := range map[string]string{
		"missing user":   "root:x:0:0:root:/root:/bin/bash\n",
		"empty shell":    "dev:x:1000:1000::/home/dev:\n",
		"relative shell": "dev:x:1000:1000::/home/dev:sh\n",
		"malformed line": "dev:x:1000\n",
	} {
		t.Run(name, func(t *testing.T) {
			fs := msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(passwd)})
			if _, err := loginshell.Resolve(context.Background(), fs, "dev"); err == nil {
				t.Fatal("Resolve error = nil, want an unusable-entry error")
			}
		})
	}
}

func TestResolveReportsAReadFailure(t *testing.T) {
	fs := msbtest.NewTestFS(nil)
	fs.ReadErr = errors.New("boom")
	if _, err := loginshell.Resolve(context.Background(), fs, "dev"); err == nil {
		t.Fatal("Resolve error = nil, want the read failure")
	}
}

func TestEnsureResolvesAndRecordsOnAMiss(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	seedHome(t, k)
	fs := msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(
		"dev:x:1000:1000::/home/dev:/usr/bin/zsh\n",
	)})

	got := loginshell.Ensure(context.Background(), k, fs, "sha256:one", "dev", &termiotest.Mock{})
	if got != "/usr/bin/zsh" {
		t.Fatalf("Ensure = %q, want /usr/bin/zsh", got)
	}
	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := state.LoginShellState{ImageDigest: "sha256:one", Shell: "/usr/bin/zsh"}
	if hs.LoginShell == nil || *hs.LoginShell != want {
		t.Errorf("LoginShell = %+v, want %+v", hs.LoginShell, want)
	}
}

func TestEnsureReusesTheRecordedShellWithoutReading(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	seedHome(t, k)
	recordLoginShell(t, k, state.LoginShellState{ImageDigest: "sha256:one", Shell: "/bin/dash"})
	fs := msbtest.NewTestFS(nil)
	fs.ReadErr = errors.New("must not be read")

	if got := loginshell.Ensure(context.Background(), k, fs, "sha256:one", "dev", &termiotest.Mock{}); got != "/bin/dash" {
		t.Fatalf("Ensure = %q, want the recorded /bin/dash", got)
	}
}

func TestEnsureReResolvesForAChangedImage(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	seedHome(t, k)
	recordLoginShell(t, k, state.LoginShellState{ImageDigest: "sha256:old", Shell: "/bin/dash"})
	fs := msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(
		"dev:x:1000:1000::/home/dev:/usr/bin/bash\n",
	)})

	if got := loginshell.Ensure(context.Background(), k, fs, "sha256:new", "dev", &termiotest.Mock{}); got != "/usr/bin/bash" {
		t.Fatalf("Ensure = %q, want /usr/bin/bash", got)
	}
	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := state.LoginShellState{ImageDigest: "sha256:new", Shell: "/usr/bin/bash"}
	if hs.LoginShell == nil || *hs.LoginShell != want {
		t.Errorf("LoginShell = %+v, want %+v", hs.LoginShell, want)
	}
}

func TestEnsureResolvesWithoutCreatingState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	fs := msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(
		"dev:x:1000:1000::/home/dev:/usr/bin/zsh\n",
	)})

	if got := loginshell.Ensure(context.Background(), k, fs, "sha256:one", "dev", &termiotest.Mock{}); got != "/usr/bin/zsh" {
		t.Fatalf("Ensure = %q, want /usr/bin/zsh", got)
	}
	if _, err := state.ReadState(k); !errors.Is(err, state.ErrStateNotFound) {
		t.Fatalf("ReadState error = %v, want no state created", err)
	}
}

func TestEnsureFallsBackWhenResolutionFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	fs := msbtest.NewTestFS(nil)
	fs.ReadErr = errors.New("boom")

	if got := loginshell.Ensure(context.Background(), k, fs, "", "dev", &termiotest.Mock{}); got != loginshell.DefaultShell {
		t.Fatalf("Ensure = %q, want %q", got, loginshell.DefaultShell)
	}
	if _, err := state.ReadState(k); !errors.Is(err, state.ErrStateNotFound) {
		t.Fatalf("ReadState error = %v, want no state created", err)
	}
}

func TestEnsureSurvivesAnUnreadableState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	if err := os.MkdirAll(state.KeyDir(k), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(state.KeyDir(k), "state.yaml"), []byte("schema: 99\n"), 0o644); err != nil {
		t.Fatalf("seed corrupt state: %v", err)
	}
	fs := msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(
		"dev:x:1000:1000::/home/dev:/bin/sh\n",
	)})

	if got := loginshell.Ensure(context.Background(), k, fs, "sha256:one", "dev", &termiotest.Mock{}); got != "/bin/sh" {
		t.Fatalf("Ensure = %q, want the resolved /bin/sh", got)
	}
}

func TestEnsureSkipsTheCacheWithoutADigest(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	seedHome(t, k)
	recordLoginShell(t, k, state.LoginShellState{ImageDigest: "", Shell: "/bin/false"})
	fs := msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(
		"dev:x:1000:1000::/home/dev:/bin/sh\n",
	)})

	if got := loginshell.Ensure(context.Background(), k, fs, "", "dev", &termiotest.Mock{}); got != "/bin/sh" {
		t.Fatalf("Ensure = %q, want /bin/sh (empty digest bypasses the cache)", got)
	}
}

func seedHome(t *testing.T, k state.Key) {
	t.Helper()
	if err := state.RecoverHomeState(k, func(cur *state.HomeState, _ bool) (bool, error) {
		cur.HomeVolume = "vol"
		return true, nil
	}); err != nil {
		t.Fatalf("seed state: %v", err)
	}
}

func recordLoginShell(t *testing.T, k state.Key, recorded state.LoginShellState) {
	t.Helper()
	if err := state.WithHomeState(k, func(cur *state.HomeState, _ bool) (bool, error) {
		cur.LoginShell = &recorded
		return true, nil
	}); err != nil {
		t.Fatalf("record login shell: %v", err)
	}
}
```

Add imports: `context`, `errors`, `os`, `path/filepath`, `testing`; `configpathstest`, `msbtest`, `loginshell`, `state`, `termiotest`.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/sandbox/loginshell`

Expected: compile failure, `no required module provides package .../loginshell` or `undefined: loginshell.Resolve`.

- [ ] **Step 3: Implement the package**

Create `internal/sandbox/loginshell/loginshell.go`:

```go
// Package loginshell resolves the guest account's login shell and remembers it
// per runner-image digest, so an unchanged image is not re-probed on every
// attach.
package loginshell

// DefaultShell is used when the account's login shell cannot be resolved.
const DefaultShell = "/bin/sh"

const passwdPath = "/etc/passwd"

// FileReader is the sandbox filesystem subset the resolver needs.
type FileReader interface {
	ReadString(ctx context.Context, path string) (string, error)
}

// Resolve returns the login shell /etc/passwd records for user. It errors when
// the file cannot be read, the user is absent, or the shell is empty or not
// absolute.
func Resolve(ctx context.Context, files FileReader, user string) (string, error) { ... }

// Ensure returns the shell recorded for imageDigest, or resolves and records it.
// An empty digest bypasses the record. Resolution and recording failures fall
// back to DefaultShell / are logged and never fail the caller.
func Ensure(ctx context.Context, k state.Key, files FileReader, imageDigest, user string, ui termio.Logger) string { ... }
```

Implementation notes:
- `Resolve`: guard `files == nil`, read `passwdPath`, split lines on `\n`, split each on `:`, match
  `fields[0] == user` with `len(fields) >= 7`, take `fields[6]`, require `strings.HasPrefix(shell, "/")`, and reject a
  shell whose base name is `nologin`, `false`, or `true` so `Ensure` falls back to `DefaultShell`; return errors with
  `%s`/`%w` context.
- `Ensure`: if `imageDigest == ""`, skip lookup and recording. Otherwise read with `state.WithHomeState` (return `false` always) and accept only a non-nil record whose `ImageDigest` equals `imageDigest` and whose `Shell` is non-empty; a read error is `ui.Verbosef`. On a miss, call `Resolve`; on error, `ui.Verbosef("could not resolve the %s login shell: %v; using %s", ...)` and use `DefaultShell`. Record through `state.WithHomeState` with `if !exists { return false, nil }`, skip when the record is already equal, and `ui.Warnf("could not persist the guest login shell: %v (continuing)", err)` on failure.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./internal/sandbox/loginshell`

Expected: PASS.

- [ ] **Step 5: Run the linter on the new package**

Run: `golangci-lint run ./internal/sandbox/loginshell/...`

Expected: no findings.

- [ ] **Step 6: Commit**

```bash
git add internal/sandbox/loginshell
git commit -m "feat(loginshell): resolve and remember the guest login shell"
```

---

### Task 3: Session attach uses the resolved shell

**Files:**
- Modify: `internal/sandbox/prepare/prepare.go`
- Modify: `internal/sandbox/session/run.go`
- Test: `internal/sandbox/session/run_test.go`
- Test: `internal/sandbox/prepare/prepare_test.go`

**Interfaces:**
- Consumes: `loginshell.Ensure`, `prepare.Session.ImageDigest`.
- Produces:
  - `func (s *Session) ImageDigest() string`
  - `runAttach(ctx context.Context, k state.Key, sb msb.Sandbox, guestCWD, imageDigest string, ui termio.UI, opts options.RunOptions, shellArgs ...string) error`
  - `runGuardedAttach(..., guestCWD, imageDigest string, ui termio.UI, opts options.RunOptions, shellArgs ...string) error`
  - `attachUntilSignal(ctx, sb, guard, shell string, shellArgs []string, attachReq msb.AttachRequest) (int, bool, error)`

- [ ] **Step 1: Write the failing tests**

Append to `internal/sandbox/session/run_test.go`:

```go
func TestRunAttachUsesTheResolvedLoginShell(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{
		AttachCode: 0,
		FSValue_: msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(
			"dev:x:1000:1000::/home/dev:/usr/bin/zsh\n",
		)}),
	}

	err := runAttach(context.Background(), state.Key{Slug: "shelltest", Agent: "opencode"}, sb, "/workspace", "", ui,
		resolvedRunOptions(t, options.RunOptions{ReapPolicy: options.NewReapPolicy(false, 5)}), "-l")
	if err != nil {
		t.Fatalf("runAttach: %v", err)
	}
	if sb.AttachCmd != "/usr/bin/zsh" {
		t.Errorf("AttachCmd = %q, want /usr/bin/zsh", sb.AttachCmd)
	}
	if !slices.Equal(sb.AttachArgs, []string{"-l"}) {
		t.Errorf("AttachArgs = %v, want [-l]", sb.AttachArgs)
	}
}

func TestRunAttachUsesTheResolvedShellForRoot(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{
		AttachCode: 0,
		FSValue_: msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(
			"dev:x:1000:1000::/home/dev:/bin/dash\n" +
				"root:x:0:0:root:/root:/usr/sbin/nologin\n",
		)}),
	}

	err := runAttach(context.Background(), state.Key{Slug: "rootshell", Agent: "opencode"}, sb, "/workspace", "", ui,
		resolvedRunOptions(t, options.RunOptions{Root: true, ReapPolicy: options.NewReapPolicy(false, 5)}), "-l")
	if err != nil {
		t.Fatalf("runAttach: %v", err)
	}
	if sb.AttachCmd != "/bin/dash" {
		t.Errorf("AttachCmd = %q, want the dev account's /bin/dash", sb.AttachCmd)
	}
}

func TestRunAttachFallsBackToShWhenTheShellCannotBeResolved(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	fs := msbtest.NewTestFS(nil)
	fs.ReadErr = errors.New("boom")
	sb := &msbtest.MockSandbox{AttachCode: 0, FSValue_: fs}

	err := runAttach(context.Background(), state.Key{Slug: "shellfallback", Agent: "opencode"}, sb, "/workspace", "", ui,
		resolvedRunOptions(t, options.RunOptions{ReapPolicy: options.NewReapPolicy(false, 5)}), "-l")
	if err != nil {
		t.Fatalf("runAttach: %v", err)
	}
	if sb.AttachCmd != "/bin/sh" {
		t.Errorf("AttachCmd = %q, want /bin/sh", sb.AttachCmd)
	}
}
```

Ensure `slices` is imported (it likely is).

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/sandbox/session -run 'TestRunAttachUsesTheResolved|TestRunAttachFallsBack'`

Expected: compile failure from the extra `""` argument, or the tests report `AttachCmd = "/bin/bash"`.

- [ ] **Step 3: Thread the image digest through `prepare.Session`**

In `internal/sandbox/prepare/prepare.go`:
- Add `imageDigest string` to `Session` and a `ImageDigest()` accessor returning it.
- Change `newSession` to take `imageDigest string` after `sandboxTarget`, set the field.
- Pass the connected VM's digest from `PrepareSandbox`, through `connectedImageDigest(imageInfo.Digest, home.homeState.ImageDigest, plan.connectedImageRef, boot)`: a retained VM must record the digest it actually runs, not the image this run prepared, so the resolved shell is keyed to the running content.
- Update the `newSession` call in `internal/sandbox/prepare/prepare_test.go` with an empty digest argument.

- [ ] **Step 4: Use the resolved shell in `session/run.go`**

- `Run`: pass `ses.ImageDigest()` to `runGuardedAttach`.
- `Shell`: pass `ses.ImageDigest()` to `runAttach`.
- Change `runAttach`/`runGuardedAttach` signatures to take `guestCWD, imageDigest string` and rename `bashArgs` to `shellArgs`.
- In the `withClientSession` callback, after building `attachReq`, compute:

```go
loginShell := loginshell.Ensure(ctx, k, sb.FS(), imageDigest, guest.DefaultUser, ui)
```

and call `attachUntilSignal(ctx, sb, guard, loginShell, shellArgs, attachReq)`.
- Change `attachUntilSignal` to accept `shell string` and use `sb.AttachWith(attachCtx, shell, shellArgs, attachReq)`.
- Update the `Run` comment that says "Run as a login shell" to say the resolved `dev` login shell is used so `/etc/profile` and `~/.profile` are sourced.

- [ ] **Step 5: Update the existing `runAttach`/`runGuardedAttach` call sites**

Every direct test call in `internal/sandbox/session/*_test.go` gains `""` as the `imageDigest` argument after the guest CWD. Run `go test ./internal/sandbox/session` and fix each compile error the same way. Do not change their behavior otherwise.

- [ ] **Step 6: Run the session tests**

Run: `go test ./internal/sandbox/session ./internal/sandbox/prepare`

Expected: PASS.

- [ ] **Step 7: Commit**

```bash
git add internal/sandbox/prepare/prepare.go internal/sandbox/session/run.go \
  internal/sandbox/session/run_test.go internal/sandbox/prepare
git commit -m "feat(session): attach through the resolved guest login shell"
```

---

### Task 4: Volume-edit attach uses the resolved shell

**Files:**
- Modify: `internal/sandbox/volume/operations.go`
- Modify: `internal/sandbox/msb/msbtest/testmock.go` (record `Attach` arguments)
- Test: `internal/sandbox/volume/operations_test.go`

**Interfaces:**
- Consumes: `loginshell.Ensure`, `sb.FS()`.
- Produces: no new exported API; the edit attach calls `sb.Attach(ctx, <resolved shell>, "-l")`.

- [ ] **Step 1: Write the failing test**

Append to `internal/sandbox/volume/operations_test.go`:

```go
func TestCmdEdit_UsesResolvedLoginShell(t *testing.T) {
	mock, ui := setupVolumeOpsFixtures(t)
	slug := "testproj-editShell"
	seedHomeState(
		state.Key{Slug: slug, Agent: "opencode"},
		state.HomeState{HomeVolume: "old-vol", ImageDigest: "sha256:abc"},
	)
	sb := msbtest.NewMockSandbox(msbtest.SandboxOpts{
		FSValue: msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(
			"dev:x:1000:1000::/home/dev:/usr/bin/zsh\n",
		)}),
	})
	mock.CreateSandboxFn = func(_ context.Context, _ string, _ msb.SandboxSpec) (msb.Sandbox, error) {
		return sb, nil
	}
	mock.CreateVolumeFn = func(_ context.Context, name string, _ msb.VolumeSpec) (msb.VolumeHandle, error) {
		return &msbtest.MockVolumeHandle{Name_: name}, nil
	}

	err := CmdEdit(context.Background(), docker.Get(), state.Key{Slug: slug, Agent: "opencode"},
		"",
		image.ImageInfo{DockerTag: "img-tag", Ref: "img-tag", Digest: "sha256:abc"},
		false, false, ui,
	)
	if err != nil {
		t.Fatalf("CmdEdit: %v", err)
	}
	if sb.AttachCmd != "/usr/bin/zsh" {
		t.Errorf("AttachCmd = %q, want /usr/bin/zsh", sb.AttachCmd)
	}
	if !slices.Equal(sb.AttachArgs, []string{"-l"}) {
		t.Errorf("AttachArgs = %v, want [-l]", sb.AttachArgs)
	}
}
```

Add `slices` to the imports if absent.

- [ ] **Step 2: Run it to verify it fails**

Run: `go test ./internal/sandbox/volume -run TestCmdEdit_UsesResolvedLoginShell`

Expected: FAIL, `AttachCmd = ""` because `MockSandbox.Attach` does not record.

- [ ] **Step 3: Record `Attach` arguments in the mock**

In `internal/sandbox/msb/msbtest/testmock.go`, change `MockSandbox.Attach` to store `m.AttachCmd = command`, `m.AttachArgs = args`, matching `AttachWith`.

- [ ] **Step 4: Resolve the shell in `editVolumesInteractively`**

In `internal/sandbox/volume/operations.go`, replace the `/bin/bash` attach with:

```go
loginShell := loginshell.Ensure(ctx, k, sb.FS(), info.Digest, guest.DefaultUser, ui)
exitCode, err := sb.Attach(ctx, loginShell, "-l")
if err != nil {
	return &editSessionPreservedError{shell: loginShell, volume: newVolumeName, cause: err}
}
if exitCode != 0 {
	ui.Verbosef("shell %s exited with status %d", loginShell, exitCode)
}
```

Add imports `internal/sandbox/guest` and `internal/sandbox/loginshell`.

- [ ] **Step 5: Run the volume tests**

Run: `go test ./internal/sandbox/volume ./internal/sandbox/msb/msbtest`

Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add internal/sandbox/volume/operations.go internal/sandbox/volume/operations_test.go \
  internal/sandbox/msb/msbtest/testmock.go
git commit -m "feat(volume): open the edit session with the resolved login shell"
```

---

### Task 5: Docs, spec contract, and changelog

**Files:**
- Modify: `docs/runner-image.md`
- Modify: `docs/configuration/launcher.md`
- Modify: `.operator-shared/specs/runner-image/login-shell-path.md`
- Create: `changelog.d/1029.changed.md`

**Interfaces:**
- Consumes: the behavior from Tasks 1–4.
- Produces: no code.

- [ ] **Step 1: Update the user-facing custom-base contract**

In `docs/runner-image.md`:
- Replace the POSIX-shell bullet with text that says the `dev` user's login shell is set to the first of `bash`, `zsh`, `sh` found, falling back to `/bin/sh`, and that the launcher runs **that** shell for `run`, `shell`, and the volume-edit session, so a base providing only a POSIX shell works; the shell must be POSIX.
- At the login-shell/PATH paragraph that names `/bin/bash -l`, replace that phrase with "the resolved login shell".

In `docs/configuration/launcher.md`, in the custom-base paragraph, replace the `/bin/bash` parenthetical with "a POSIX login shell for the `dev` user (the launcher runs that shell for attach and volume-edit sessions)".

- [ ] **Step 2: Update the login-shell spec**

In `.operator-shared/specs/runner-image/login-shell-path.md`:
- In the Problem Statement, replace "attaches to the VM through a **login** shell (`/bin/bash -l`)" with the resolved `dev` login shell from `/etc/passwd`.
- Add one short paragraph: the shell is resolved through the sandbox filesystem and remembered in `HomeState.login_shell` per image digest, so an unchanged image is not re-probed; a base offering only `sh` is supported; the fallback is `/bin/sh`.

- [ ] **Step 3: Add the changelog fragment**

Create `changelog.d/1029.changed.md`:

```markdown
Custom bases that provide only a POSIX shell now work: `run`, `shell`, and the volume-edit session start
the `dev` user's login shell from `/etc/passwd` instead of a hardcoded `/bin/bash`. The resolved shell is
remembered per runner-image digest, so it is not re-probed on every attach (#263).
```

- [ ] **Step 4: Run the doc and changelog gates**

Run: `make check-local-changes`

Expected: PASS (or the changelog slug gate asks for the real PR number; then rename `1029` if the PR number differs and rerun).

- [ ] **Step 5: Commit**

```bash
git add docs/runner-image.md docs/configuration/launcher.md \
  .operator-shared/specs/runner-image/login-shell-path.md changelog.d/1029.changed.md
git commit -m "docs: describe the resolved guest login shell"
```

---

### Task 6: Full gate

- [ ] **Step 1: Run the full check**

Run: `make check`

Expected: PASS. If `validate-fmt` fails, run `make fmt` and commit the result.

- [ ] **Step 2: Verify the final tree is clean**

Run: `git status --short`

Expected: no output.
