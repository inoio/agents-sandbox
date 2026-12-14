# Started-VM Restart Path Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make `SetUpSandbox` apply a planned daemon restart only to a project VM that was
already running, so a VM this run booted runs its startup hooks, starts `dockerd`, and starts its
agent daemon fresh.

**Architecture:** One guard in `vm.SetUpSandbox`: the restart branch takes `restart && !boot.Booted()`.
The `restart` flag keeps its meaning — "an already-running daemon holds stale provisioned config" —
and gains a precondition the boot already records. Nothing in `prepare` changes; the flag stays
truthful about the plan, and the boot decides whether the plan's restart has anything to act on.

**Tech Stack:** Go 1.27, `go test`, the `msbtest` sandbox doubles, TDD.

**Spec:** Issue #1182 plus this plan's Design section; the durable clauses land in
`.operator-shared/specs/vm/reconfig-decision.md`, `.operator-shared/specs/vm/startup-hooks.md`, and
`.operator-shared/specs/vm/lifecycle.md`.

## Design

**What the issue claims, and what is true.** #1182 suspects that editing an agent config while the
project VM is stopped reaches `SetUpSandbox` with `restart=true`. It does not.
`prepare.readLiveProjectVM` reads the agent config files through `msb.SandboxHandle.Connect`, and
`Connect` refuses a sandbox that is not running (`realSandboxHandle.Connect`), so a stopped VM
yields `live.agentConfigFiles == nil`; `resolveReconfigDecision` computes
`reprovision.ChangedAgentConfigPaths` only when `len(live.agentConfigFiles) > 0`, so no agent-config
change and no `RestartDaemons`. `TestResolveReconfigDecisionAgentConfigChangeOnStoppedVM` already
pins that: provisioning writes the files after the boot and the fresh daemon reads them, so there
is nothing to apply.

**What is reachable.** `restart=true` together with `boot.Booted()` still happens in one window: the
VM was running when the plan read it (files readable, `RestartDaemons` set, `Restart: true`), then
it stopped or crashed before `ensure-vm` connected — including while the reconfig prompt waits on an
attached client's answer. `resolveExistingVM` then boots it (`VMBootStarted`), and the current
`if restart` branch returns before `runStartupHooks`, `detached.StartDockerdIfPresent`, and
`detached.EnsureDaemon(force=false)`. `restartDaemons` calls `EnsureDaemon(force=true)`, which skips
the health pre-check, so on a booted VM with no daemon it launches one and reports a restart, while
the hooks never ran and `dockerd` was never started.

**Decision: guard in `SetUpSandbox`.** `restart` is applied only when the VM was already running.
Alternatives considered: dropping the flag in `prepare` (same effect, but the rule leaves the function
that knows what a boot owes the VM, and the next caller re-earns the bug); carrying "was running when
read" in the plan and failing loudly on a mismatch (more structure for a race the guard already makes
harmless).

The measured consequence of taking the boot path instead: the plan's alone-apply warning still said
"restarting the agent daemon" although the run starts one. The set of files that reach the daemon is
the same, so the message stays as it is.

## Global Constraints

- Follow `AGENTS.md` code style: idiomatic Go, self-documenting identifiers, a comment that states the
  contract rather than the change history.
- Tests live in the file named after the unit; `SetUpSandbox`'s tests are in
  `internal/sandbox/vm/setup_sandbox_flow_test.go` (flows through the package's exported entry point).
- Format with `make fmt`, lint with `make lint`; never hand-format.
- Test commands in this plan pass `-tags microsandbox_ffi_path` (as `make test` does) so the SDK's
  native library stays out of the test binary.
- A production-code change carries a `changelog.d/<PR-number>.fixed.md` fragment: one bullet's text,
  no leading `- `, ending with `(#<number>)`.
- The brain is budget-checked: `make check-docs` runs `scripts/brain-check.sh`, which enforces the
  catalog-shape, frontmatter and size rules.

## Review Focus

- **A booted VM ignores `restart`.** A run whose plan said "restart the daemon" and then booted the VM
  must end with hooks that ran, `dockerd` up, and a healthy daemon — not with a skipped boot.
- **A connected VM still restarts.** `restart=true, boot=VMBootConnected` must keep calling
  `restartDaemons` (force), must not run hooks, and must not touch `dockerd`.
- **Provision failure on a connected VM preserves the running daemon.** `provisioned == false` still
  suppresses the restart, and now also leaves the boot path untouched.
- **No daemon is skipped on a boot.** The boot path's `EnsureDaemon` is the non-force call, so a
  healthy daemon is adopted and an absent one is started.
- **A stopped VM's agent-config edit is not a restart.** Nothing in `prepare` may start treating a
  failed live read as a change; the "no plan, files get written on boot" behaviour stays.

---

### Task 1: Take the restart path only for an already-running VM

**Files:**
- Modify: `internal/sandbox/vm/setup_sandbox.go` (`SetUpSandbox`, the `if restart` branch)
- Test: `internal/sandbox/vm/setup_sandbox_flow_test.go`

**Interfaces:**
- Consumes: `VMBoot.Booted()` (`internal/sandbox/vm/vm_lifecycle.go`), true for `VMBootStarted`
  and `VMBootCreated`; `restartDaemons(ctx, a, sb, serveOnly, ui, seams, readyTimeout)`;
  `detached.StartDockerdIfPresent`; `detached.EnsureDaemon(ctx, a, serveOnly, force, sb, ui, seams, readyTimeout)`.
- Produces: no new identifiers — `SetUpSandbox`'s signature is unchanged.

- [ ] **Step 1: Write the failing test**

Add to `internal/sandbox/vm/setup_sandbox_flow_test.go`:

```go
// TestSetUpSandboxStartsDaemonInsteadOfRestartingOnStartedVM pins that a
// restart decided for a VM that was running when the plan read it does not
// apply to a VM this run booted: the boot owes the VM its startup hooks,
// dockerd, and a fresh daemon start, and the restart path's forced relaunch
// would skip the health pre-check while never running either.
func TestSetUpSandboxStartsDaemonInsteadOfRestartingOnStartedVM(t *testing.T) {
	probes := 0
	seams := options.Seams{DaemonHealth: func(_ context.Context, _ msb.Sandbox, command string) (string, int, error) {
		if command != opencodeProvider(t).DaemonHealthCmd() {
			return "", 0, nil
		}
		probes++
		if probes == 1 {
			return "", 1, nil // a fresh boot has no daemon yet
		}
		return `{"healthy":true,"version":"test"}`, 0, nil
	}}
	seams.HookInteractive = func() bool { return false }

	var shellCalls []string
	calls := &[]msbtest.MockDetachedCall{}
	sb := &msbtest.MockSandbox{
		Name_:             "test-vm",
		FSValue_:          msbtest.NewTestFS(nil),
		ShellCalls:        &shellCalls,
		ExecDetachedCalls: calls,
		ShellOut: map[string]msb.ShellResult{
			dockerdBinaryCheckCmd: msbtest.NewTestResult(false, 1, "", "", nil),
		},
	}
	configpathstest.WithMockConfigPaths(t)
	ui := termiotest.NewTestMock(t)
	cfs := &reprovision.ConfigFiles{
		Hooks: []homeconfig.HookSpec{{Target: "/home/dev/.hello.sh", Source: "x", HasShebang: true}},
	}

	if _, err := SetUpSandbox(
		context.Background(),
		testVMKey(),
		sb,
		opencodeResolved(t),
		withTestReadiness(options.RunOptions{Agent: "opencode"}),
		seams,
		cfs,
		&ui,
		true, // the plan asked for a daemon restart
		VMBootStarted,
		"",
		mounts.WorkspaceMountPath,
	); err != nil {
		t.Fatalf("SetUpSandbox: %v", err)
	}

	if sb.ExecStreamCmd == "" {
		t.Error("expected the startup hook to run on a VM this run booted")
	}
	if !slices.Contains(shellCalls, dockerdBinaryCheckCmd) {
		t.Errorf("dockerd presence was not checked (shell calls %v): the boot path skipped Docker startup", shellCalls)
	}
	if probes == 0 {
		t.Error("expected a daemon health pre-check before starting; the restart path skips it")
	}
	if len(*calls) != 1 {
		t.Fatalf("detached calls = %+v, want one daemon start", *calls)
	}
	assertDetachedHelperLaunch(t, *calls, "opencode")
	if slices.ContainsFunc(ui.InfoCalls, func(call string) bool { return strings.Contains(call, "serve restarting") }) {
		t.Errorf("a VM this run booted reported a daemon restart: %v", ui.InfoCalls)
	}
}
```

- [ ] **Step 2: Run the test to verify it fails**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/vm/ -run TestSetUpSandboxStartsDaemonInsteadOfRestartingOnStartedVM -v`

Expected: FAIL — `expected the startup hook to run on a VM this run booted` (plus the dockerd and
pre-check failures), because the restart branch returned before the boot path.

- [ ] **Step 3: Guard the restart branch**

In `internal/sandbox/vm/setup_sandbox.go`, replace the `if restart {` branch with:

```go
	// A restart applies to a daemon that is already running on stale provisioned
	// config. A VM this run booted has no such daemon: it owes the boot path its
	// startup hooks, Docker, and a fresh daemon start that reads the config just
	// provisioned.
	if restart && !boot.Booted() {
		if provisioned {
			restartDaemons(ctx, a, sb, opts.ServeOnly, ui, seams, opts.DaemonReadyTimeout)
		}
		return ResolveTarget(ctx, a, sb, opts.Worktree, guestCWD, ui)
	}
```

Keep the block's body and position; only the condition and its comment change.

- [ ] **Step 4: Move the two tests that pinned the old premise to a connected VM**

Both call `SetUpSandbox` with `restart=true` and `VMBootStarted`, which now takes the boot path.
Change only the boot argument from `VMBootStarted` to `VMBootConnected`, keeping `restart=true`:

- `TestSetUpSandboxRestartsDaemonsOnReuseDecision` — the reused-VM case it names is a connecting run;
  its one-launch assertion stays.
- `TestSetUpSandboxSkipsRestartOnProvisionError` — the preserved-daemon-on-provision-error case needs a
  running daemon, which only the connected path has; its "no daemon commands" assertion stays.

- [ ] **Step 5: Run the package tests to verify they pass**

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/vm/`

Expected: PASS for the whole package, including the new test and the two moved ones. Then run
`go test -tags microsandbox_ffi_path ./internal/sandbox/prepare/ ./internal/sandbox/reconfig/` to
confirm the untouched decision code still passes.

- [ ] **Step 6: Format, lint, commit**

Run: `make fmt && make lint`

```bash
git add internal/sandbox/vm/setup_sandbox.go internal/sandbox/vm/setup_sandbox_flow_test.go
git commit -m "fix(vm): restart the agent daemon only on an already-running VM"
```

### Task 2: Fold the contract into the specs and add the changelog fragment

**Files:**
- Modify: `.operator-shared/specs/vm/reconfig-decision.md` (section "Agent-config changes restart only a daemon")
- Modify: `.operator-shared/specs/vm/startup-hooks.md` (the "Hooks do not run on the config-restart path" bullet)
- Modify: `.operator-shared/specs/vm/lifecycle.md` (the `setup-sandbox` paragraph)
- Create: `changelog.d/<PR-number>.fixed.md`
- Modify: `.operator-shared/catalog.md` only if this plan is still present when the work lands — it is
  deleted then (see Step 5).

**Interfaces:**
- Consumes: Task 1's guard (`restart && !boot.Booted()`) and the verified stopped-VM behaviour.
- Produces: nothing runnable; the spec clauses are the durable contract.

- [ ] **Step 1: State the restart precondition in the reconfig spec**

At the end of the "Agent-config changes restart only a daemon" section of
`.operator-shared/specs/vm/reconfig-decision.md`, add:

```markdown
The restart applies only to a VM that was already running when the decision was read: `SetUpSandbox`
takes the restart path for `restart && !boot.Booted()` alone, because a VM this run booted owes its
startup hooks, `dockerd`, and a fresh `EnsureDaemon` start. The window this closes is a plan read
against a running VM whose VM then stops or crashes before `ensure-vm` connects — including while
the reconfig prompt waits. A *stopped* VM never yields a live agent-config change at all:
`SandboxHandle.Connect` refuses a sandbox that is not running, so `live.agentConfigFiles` is empty
and `ChangedAgentConfigPaths` is never compared. Its edited config is not a change to apply:
provisioning writes the files after the boot and the fresh daemon reads them.
```

Extend the file's `description` and `read_if` frontmatter with the anchor that finds it again — add
`the restart-precondition on an already-running VM` to `description` and
`a startup hook or dockerd missing after a reconfig-driven daemon restart` to `read_if`, keeping each
value single-line, single-quoted, and within 200 / 320 bytes.

- [ ] **Step 2: Correct the hook contract's wording**

In `.operator-shared/specs/vm/startup-hooks.md`, replace the bullet

```markdown
- Hooks do not run on the config-restart path: `restartDaemons` restarts only the agent daemon
  (`detached.EnsureDaemon(force=true)`) on an already-booted VM and never re-runs hooks; it
  never touches dockerd.
```

with

```markdown
- Hooks do not run on the config-restart path: `restartDaemons` restarts only the agent daemon
  (`detached.EnsureDaemon(force=true)`) on a VM that was already running when the reconfiguration
  decision was read, and never re-runs hooks; it never touches dockerd. A VM this run booted is not
  on that path — its startup hooks, `dockerd`, and a fresh daemon start run as on any boot.
```

- [ ] **Step 3: Name the precondition in the lifecycle stage table**

In `.operator-shared/specs/vm/lifecycle.md`, in the `setup-sandbox` paragraph, replace "starts dockerd and the agent daemon (or restarts the daemon when the plan asked for it)" with "starts dockerd and the agent daemon (or restarts the daemon when the plan asked for it and the VM was already running)".

- [ ] **Step 4: Add the changelog fragment**

Create `changelog.d/<PR-number>.fixed.md` (the PR number from the opened PR) containing one line:

```markdown
A project VM this run booted now runs its startup hooks and starts Docker and the agent daemon fresh, instead of taking a daemon restart decided while the VM was still running and skipping both (#1182)
```

- [ ] **Step 5: Verify the brain and delete the plan**

Run: `make check-docs`

Expected: PASS (brain check and documentation links).

Then, because this plan's work is done, delete this file and its `plans/` entry from
`.operator-shared/catalog.md` in the same commit, and rerun `make check-docs`.

```bash
git add .operator-shared/specs/vm/reconfig-decision.md .operator-shared/specs/vm/startup-hooks.md \
  .operator-shared/specs/vm/lifecycle.md changelog.d/<PR-number>.fixed.md .operator-shared/catalog.md
git commit -m "docs(vm): record the restart-on-an-already-running-VM precondition"
```

- [ ] **Step 6: Run the full gate**

Run: `make check`

Expected: PASS, with `validate-fmt`, `lint`, `test`, the doc/script gates, and the brain check green,
plus `make changelog-presence MODE=branch` satisfied by the committed fragment.
