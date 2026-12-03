# Nested-virt usability Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make `nested-virt` actually usable once enabled: open the guest `/dev/kvm` to the sandbox user at boot, and make enabling nested-virt on an existing VM prompt to recreate instead of silently doing nothing.

**Architecture:** Two independent changes. (1) `reconfig.nestedVirtChange` becomes bidirectional: any known live value that differs from the desired one is a recreate trigger, so enable reuses the existing keep/quit-or-warn machinery. (2) `vm.SetUpSandbox` gains a single cross-platform boot step that runs `chmod 0666 /dev/kvm` as root when `opts.NestedVirt` is set, mirroring how the rootless Docker engine opens `/dev/net/tun`/`/dev/fuse`; the command runs in the guest, which is Linux on every host.

**Tech Stack:** Go 1.27. Cobra/Viper CLI, microsandbox SDK v0.8 (via the `internal/sandbox/msb` seam). Tests use `msbtest.MockSandbox` and `termiotest`.

**Spec:** `.operator-shared/plans/2026-12-03-nested-virt-usability-design.md`

## Global Constraints

- Unknown-values rule: a `nil` live `NestedVirt` never triggers a recreate (`specs/architecture/msb-seam.md`).
- The device step is one cross-platform file; the command runs in the guest, which is Linux on every host, so no `_darwin.go` no-op is needed.
- A missing `/dev/kvm` or a failed `chmod` is a **warning**, not fatal.
- The device step runs **only on boot** (`boot.Booted()`), never on a keep/attach to a running VM.
- Use `chmod 0666`, matching `dockerdRootlessPrepareCmd`; do not introduce a `kvm` group.
- Run through the repo toolchain only: `make fmt`, `make lint`, `make test`. Never `go vet` or `go fmt`.
- Production comments state the contract; leave issue/PR references to the changelog.

## Review Focus

- **`/dev/kvm` absent though the host advertised nesting** — the step warns and the run continues; an agent that does not use KVM must still attach.
- **The recreate an enable now triggers against an attached client** — it must go through the keep/quit prompt, and the recreate must preserve the home volume (the existing action rules), not silently destroy it.
- **A keep to an already-running nested VM** (`VMBootConnected`) — the device step must not run again and no recreate is triggered when desired equals live.
- **A failed `chmod` (device present, root step fails)** — one warning naming nested virtualization; setup continues.
- **A provider that reports `NestedVirt` as `nil`** — no recreate, no change entry, no spurious rebuild.

---

### Task 1: Symmetric nested-virt recreate

**Files:**
- Modify: `internal/sandbox/reconfig/plan.go:411-421`
- Test: `internal/sandbox/reconfig/plan_test.go:97-141`

**Interfaces:**
- Consumes: `msb.SandboxConfig.NestedVirt *bool`, `options.RunOptions.NestedVirt bool`, existing `changeLabelNestedVirt` const (`plan.go:33`), existing `Change` struct.
- Produces: `nestedVirtChange(cfg *msb.SandboxConfig, opts options.RunOptions) (Change, bool)` (signature unchanged), and a new unexported helper `nestedVirtState(on bool) string`.

- [ ] **Step 1: Write the failing test**

Replace `TestPlanReconfigNestedVirtOffTriggersRecreate` (`plan_test.go:97-141`) with a bidirectional table. The enable cases are the new expectations:

```go
// TestPlanReconfigNestedVirtChangeTriggersRecreate pins the nested-virt change
// path: any known live value that differs from the desired one recreates and
// reports the direction; an equal value or an unknown (nil) live value keeps.
func TestPlanReconfigNestedVirtChangeTriggersRecreate(t *testing.T) {
	on := true
	off := false
	cases := []struct {
		name         string
		live         *bool
		desired      bool
		wantRecreate bool
		wantOld      string
		wantNew      string
	}{
		{name: "live off, desired on recreates", live: &off, desired: true, wantRecreate: true, wantOld: "off", wantNew: "on"},
		{name: "live on, desired off recreates", live: &on, desired: false, wantRecreate: true, wantOld: "on", wantNew: "off"},
		{name: "live on, desired on keeps", live: &on, desired: true},
		{name: "live off, desired off keeps", live: &off, desired: false},
		{name: "live unknown, desired on keeps", live: nil, desired: true},
		{name: "live unknown, desired off keeps", live: nil, desired: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &msb.SandboxConfig{
				Image:      naming.RunnerImageRef(planSlug, "opencode"),
				NestedVirt: tc.live,
			}
			plan := PlanReconfig(cfg, planImage(), options.RunOptions{NestedVirt: tc.desired}, ChangeFlags{}, "")
			if plan.Recreate != tc.wantRecreate {
				t.Fatalf("PlanReconfig().Recreate = %v, want %v", plan.Recreate, tc.wantRecreate)
			}
			if !tc.wantRecreate {
				for _, c := range plan.Changes {
					if c.Label == "nested virtualization" {
						t.Errorf("changes = %+v, want no nested virtualization change", plan.Changes)
					}
				}
				return
			}
			found := false
			for _, c := range plan.Changes {
				if c.Label == "nested virtualization" && c.Old == tc.wantOld && c.New == tc.wantNew {
					found = true
				}
			}
			if !found {
				t.Errorf("changes = %+v, want nested virtualization %s → %s", plan.Changes, tc.wantOld, tc.wantNew)
			}
		})
	}
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/sandbox/reconfig/ -run TestPlanReconfigNestedVirtChangeTriggersRecreate -v`
Expected: FAIL on `live off, desired on recreates` (`Recreate = false, want true`) and on its missing change entry.

- [ ] **Step 3: Implement `nestedVirtChange` in `internal/sandbox/reconfig/plan.go`**

Replace the function at `plan.go:411-421` (keep the doc comment, updated) and add the helper:

```go
// nestedVirtChange reports a nested-virtualization setting that differs from the
// VM's. Both directions recreate, because the setting is applied at creation
// only. The live value is read back from the persisted config; nil means the
// provider left it unknown and never triggers (the unknown-values rule).
func nestedVirtChange(cfg *msb.SandboxConfig, opts options.RunOptions) (Change, bool) {
	if cfg.NestedVirt == nil || *cfg.NestedVirt == opts.NestedVirt {
		return Change{}, false
	}
	return Change{
		Label: changeLabelNestedVirt,
		Old:   nestedVirtState(*cfg.NestedVirt),
		New:   nestedVirtState(opts.NestedVirt),
	}, true
}

// nestedVirtState renders a nested-virtualization flag for display.
func nestedVirtState(on bool) string {
	if on {
		return "on"
	}
	return "off"
}
```

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/sandbox/reconfig/ -run TestPlanReconfigNestedVirtChangeTriggersRecreate -v`
Expected: PASS.

Run the whole package to catch neighbours that assumed the old asymmetry:
Run: `go test ./internal/sandbox/reconfig/...`
Expected: PASS. If another test pins "live off, desired on keeps", update it to the new expectation.

- [ ] **Step 5: Commit**

```bash
git add internal/sandbox/reconfig/plan.go internal/sandbox/reconfig/plan_test.go
git commit -m "fix(reconfig): recreate when nested-virtualization is enabled"
```

---

### Task 2: Open the guest KVM device on a nested-virt boot

> **Correction (landed):** the original plan split this into `nested_virt_linux.go` and a
> `nested_virt_darwin.go` no-op. That assumption was wrong — the guest is Linux on every host, and
> Apple Silicon's libkrun/Hypervisor.framework nesting still gives the guest a real `/dev/kvm`
> (EL2), not a host-side emulation — so the landed implementation is a single `nested_virt.go` and
> the step is wired before the `restart` return as well as before the hooks. The per-platform code
> blocks below are the superseded plan; the design doc
> (`2026-12-03-nested-virt-usability-design.md`) carries the current contract.

**Files:**
- Create: `internal/sandbox/vm/nested_virt.go`
- Modify: `internal/sandbox/vm/setup_sandbox.go` (`setup-sandbox` boot block)
- Test: `internal/sandbox/vm/nested_virt_test.go`
- Test: `internal/sandbox/vm/setup_sandbox_flow_test.go`

**Interfaces:**
- Consumes: `msb.Sandbox` (`Shell(ctx, command string, req msb.ExecRequest) (msb.ShellResult, error)`), `msb.ExecRequest{User: RootUser}`, `RootUser` and `DefaultSandboxUser` (`setup_sandbox.go:23-27`), `termio.Logger` (`Warnf`), `options.RunOptions.NestedVirt`, `VMBoot.Booted()`.
- Produces: `ensureGuestKVM(ctx context.Context, sb msb.Sandbox, ui termio.Logger)` and `nestedVirtPrepareCmd` in one file, for every platform.

- [ ] **Step 1: Write the failing tests**

`internal/sandbox/vm/nested_virt_linux_test.go`:

```go
//go:build linux

package vm

import (
	"context"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// TestEnsureGuestKVMOpensTheDeviceAsRoot pins that enabling nested-virt opens
// the boot-recreated /dev/kvm to the sandbox user the way the rootless Docker
// engine opens /dev/net/tun, and that a failure is a warning, not fatal.
func TestEnsureGuestKVMOpensTheDeviceAsRoot(t *testing.T) {
	t.Run("opens the device as root", func(t *testing.T) {
		ui := termiotest.NewTestMock(t)
		sb := &userRecordingSandbox{MockSandbox: &msbtest.MockSandbox{Name_: "vm"}}

		ensureGuestKVM(context.Background(), sb, &ui)

		if len(sb.commands) != 1 || sb.commands[0] != nestedVirtPrepareCmd {
			t.Fatalf("commands = %v, want [%s]", sb.commands, nestedVirtPrepareCmd)
		}
		if sb.users[0] != RootUser {
			t.Errorf("ran as %q, want %q", sb.users[0], RootUser)
		}
		if len(ui.WarnCalls) != 0 {
			t.Errorf("warnings = %v, want none", ui.WarnCalls)
		}
	})

	t.Run("a failed chmod warns", func(t *testing.T) {
		ui := termiotest.NewTestMock(t)
		sb := &msbtest.MockSandbox{Name_: "vm", ShellErr: context.DeadlineExceeded}

		ensureGuestKVM(context.Background(), sb, &ui)

		if len(ui.WarnCalls) != 1 || !strings.Contains(ui.WarnCalls[0], "nested virtualization") {
			t.Errorf("warnings = %v, want one naming nested virtualization", ui.WarnCalls)
		}
	})
}

// TestSetUpSandboxOpensKVMOnlyWhenNestedVirtIsEnabled pins the call-site gate:
// the device step runs on a boot with nested-virt on, and not without it.
func TestSetUpSandboxOpensKVMOnlyWhenNestedVirtIsEnabled(t *testing.T) {
	for _, tc := range []struct {
		name   string
		nested bool
		want   bool
	}{
		{name: "nested-virt on", nested: true, want: true},
		{name: "nested-virt off", nested: false, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			ui := termiotest.NewTestMock(t)
			sb := &userRecordingSandbox{MockSandbox: &msbtest.MockSandbox{Name_: "vm", FSValue_: msbtest.NewTestFS(nil)}}

			if _, err := SetUpSandbox(context.Background(), testVMKey(), sb, opencodeResolved(t),
				options.RunOptions{Agent: "opencode", NestedVirt: tc.nested}, healthyOpencodeDaemon(t),
				&reprovision.ConfigFiles{}, &ui, false, VMBootStarted, mounts.WorkspaceMountPath); err != nil {
				t.Fatalf("SetUpSandbox: %v", err)
			}

			got := slices.Contains(sb.commands, nestedVirtPrepareCmd)
			if got != tc.want {
				t.Errorf("ran %s = %v, want %v (commands: %v)", nestedVirtPrepareCmd, got, tc.want, sb.commands)
			}
		})
	}
}
```

Add the missing imports (`slices`, `configpathstest`, `reprovision`, `mounts`) to match the flow-test helpers already used in `setup_sandbox_flow_test.go`.

`internal/sandbox/vm/nested_virt_darwin_test.go`:

```go
//go:build darwin

package vm

import (
	"context"
	"testing"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// TestEnsureGuestKVMIsANoOpOnDarwin pins that nesting on Apple Silicon uses
// Hypervisor.framework and runs no in-guest device command.
func TestEnsureGuestKVMIsANoOpOnDarwin(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	sb := &msbtest.MockSandbox{Name_: "vm", ShellCalls: &[]string{}}

	ensureGuestKVM(context.Background(), sb, &ui)

	if len(*sb.ShellCalls) != 0 {
		t.Errorf("shell calls = %v, want none on darwin", *sb.ShellCalls)
	}
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/sandbox/vm/ -run 'TestEnsureGuestKVM|TestSetUpSandboxOpensKVM' -v`
Expected: FAIL to compile — `undefined: ensureGuestKVM`, `undefined: nestedVirtPrepareCmd`.

- [ ] **Step 3: Implement the platform steps**

`internal/sandbox/vm/nested_virt_linux.go`:

```go
//go:build linux

package vm

import (
	"context"
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// nestedVirtPrepareCmd opens the KVM device to the sandbox user. microsandbox
// creates /dev/kvm as 0600 root:root on every boot, and the in-VM runtime opens
// it as the sandbox user, so it is opened the way the rootless Docker engine's
// /dev/net/tun and /dev/fuse are (dockerdRootlessPrepareCmd).
const nestedVirtPrepareCmd = "chmod 0666 /dev/kvm"

// ensureGuestKVM opens the guest KVM device to the sandbox user when nested
// virtualization is enabled. A missing device or a failed chmod is a warning:
// creation already failed if the host cannot nest, and an agent may not use KVM.
func ensureGuestKVM(ctx context.Context, sb msb.Sandbox, ui termio.Logger) {
	out, err := sb.Shell(ctx, nestedVirtPrepareCmd, msb.ExecRequest{User: RootUser})
	if err != nil {
		ui.Warnf("could not open /dev/kvm for nested virtualization: %v", err)
		return
	}
	if !out.Success() {
		ui.Warnf("could not open /dev/kvm for nested virtualization: %s", strings.TrimSpace(out.Stderr()+out.Stdout()))
	}
}
```

`internal/sandbox/vm/nested_virt_darwin.go`:

```go
//go:build darwin

package vm

import (
	"context"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// ensureGuestKVM is a no-op on Apple Silicon, where nesting uses
// Hypervisor.framework and there is no in-guest device to open.
func ensureGuestKVM(_ context.Context, _ msb.Sandbox, _ termio.Logger) {}
```

- [ ] **Step 4: Wire the call site in `SetUpSandbox`**

In `internal/sandbox/vm/setup_sandbox.go`, inside the `if boot.Booted()` block (`:315-323`) and **before** `runStartupHooks` (a hook may itself need KVM):

```go
	if boot.Booted() {
		if opts.NestedVirt {
			ensureGuestKVM(ctx, sb, ui)
		}
		// Serve-only owns stdin with its stop watcher (serveOnlyContext), so a
		// hook prompt could not reach a reader; every other run may prompt when
		// the launcher has a terminal.
		interactive := hookInteractiveFor(seams) && !opts.ServeOnly
		if runStartupHooks(ctx, sb, cfs.Hooks, ui, interactive) {
			return "", &ExitError{Code: interruptedExitCode}
		}
	}
```

- [ ] **Step 5: Run tests to verify they pass**

Run: `go test ./internal/sandbox/vm/ -run 'TestEnsureGuestKVM|TestSetUpSandboxOpensKVM' -v`
Expected: PASS.

Run the whole package:
Run: `go test ./internal/sandbox/vm/...`
Expected: PASS.

- [ ] **Step 6: Verify the darwin build compiles**

Run: `GOOS=darwin GOARCH=arm64 go build ./internal/sandbox/vm/`
Expected: no output, exit 0.

- [ ] **Step 7: Commit**

```bash
git add internal/sandbox/vm/nested_virt_linux.go internal/sandbox/vm/nested_virt_darwin.go internal/sandbox/vm/setup_sandbox.go internal/sandbox/vm/nested_virt_linux_test.go internal/sandbox/vm/nested_virt_darwin_test.go
git commit -m "fix(vm): open /dev/kvm to the sandbox user when nested-virt is on"
```

---

### Task 3: Docs, specs, and changelog

**Files:**
- Modify: `docs/sandboxes.md` (nested-virt paragraph, `:323-332`)
- Modify: `docs/configuration/launcher.md` (`nested-virt` table row, `:150`)
- Modify: `docs/commands.md` (`--nested-virt` row, `:71`)
- Modify: `.operator-shared/specs/vm/reconfig-decision.md` (`:158-163`)
- Modify: `.operator-shared/specs/vm/lifecycle.md` (`setup-sandbox`, `:142-148`)
- Create: `changelog.d/<next-pr-number>.fixed.md`

**Interfaces:**
- Consumes: nothing at runtime; this task records the behaviour Tasks 1–2 implement.
- Produces: no code.

- [ ] **Step 1: Update the three user docs**

In each of `docs/sandboxes.md`, `docs/configuration/launcher.md`, `docs/commands.md`, replace the "enabling it on an existing VM takes effect at the next recreate (`agents-sandbox stop --agent opencode2 --force`, then `agents-sandbox run --agent opencode2 --nested-virt`, …)" instruction with: setting `nested-virt` on an existing VM that does not have it **prompts to recreate** (a keep/quit prompt when other clients are attached), or recreates with the usual warning when alone — symmetric with turning it off. Keep the "requires host nesting support; an unsupported host fails the create" sentence.

- [ ] **Step 2: Update the reconfig spec**

In `.operator-shared/specs/vm/reconfig-decision.md:158-163`, replace the sentence "Only a live true with a desired `NestedVirt` of false fires … while a desired true against a false or nil VM keeps the existing next-recreate behavior" with: `nestedVirtChange` fires on any **known** live value that differs from the desired one (enable or disable); a `nil` live value is unknown and never triggers.

- [ ] **Step 3: Note the device step in the lifecycle spec**

In `.operator-shared/specs/vm/lifecycle.md`'s `setup-sandbox` stage paragraph (`:142-148`), add one sentence: on a boot with nested virtualization enabled, the stage first opens the guest `/dev/kvm` to the sandbox user (a failure warns; applies on Linux and Apple Silicon hosts alike).

- [ ] **Step 4: Add the changelog fragment**

Find the next PR number and write `changelog.d/<n>.fixed.md` (one bullet, no leading `- `, with the issue reference if one exists; per `CONTRIBUTING.md` → Changelog & versioning):

```
Open the guest KVM device to the sandbox user when nested virtualization is enabled, and prompt to recreate when `nested-virt` is set on an existing VM instead of silently ignoring it.
```

- [ ] **Step 5: Verify the doc gates**

Run: `make docs-linkcheck shellcheck changelog-check`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add docs/sandboxes.md docs/configuration/launcher.md docs/commands.md .operator-shared/specs/vm/reconfig-decision.md .operator-shared/specs/vm/lifecycle.md changelog.d/
git commit -m "docs: nested-virt device access and recreate prompt"
```

---

### Task 4: Full gate

**Files:** none.

- [ ] **Step 1: Run the repo gate**

Run: `make check`
Expected: PASS. If it reports unformatted files, run `make fmt` and re-run.

- [ ] **Step 2: (Optional, host only) rerun the smoke suite**

Run: `make test-msb` on a KVM host (or the nested dogfood VM, with the CA-trusting `debian:trixie-slim` from `guides/dev-environment.md`). Expected: the smoke prebuild is unaffected by these changes; the launcher-level KVM wiring is exercised by a `nested-virt` run, not by this suite.

---

## Self-review notes

- **Spec coverage:** design `#1` (device access) → Task 2; `#2` (symmetric prompt) → Task 1; docs/spec/changelog → Task 3; constraints (nil no-trigger, Linux-only, warn-not-fatal, boot-only) → Tasks 1–2 tests.
- **Deferred (approach B)** — the post-boot usability probe/doctor line — is intentionally not planned here.
- **Follow-up not in this plan:** `TestRealHandleConfigPortsRoundTrip` hardcodes host port 4096, which collides with a co-located `opencode2` server when the suite runs inside a dev VM. Separate test-isolation change.
