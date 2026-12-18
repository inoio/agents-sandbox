---
description: 'TDD implementation plan for removing the opencode (v1) profile in 0.9.0: removed-name API, in-sandbox opencode alias, fixture migration, lifecycle targeting, quiescence removal, docs and changelog.'
read_if: 'Executing the 0.9.0 removal of the opencode (v1) profile; changing removed-profile errors, opencode2 install alias, stop/kill targeting, readback auth-store scoping, or auto-stop deprecations.'
---

# Removing the opencode (v1) profile — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Remove the deprecated `opencode` (v1) agent profile in 0.9.0 while keeping legacy opencode-keyed VMs stoppable, opencode2 fully usable under an in-sandbox `opencode` alias, and the deprecation policy respected for the retired session-quiescence config keys.

**Architecture:** Add a removed-profile metadata/API layer in `internal/agent` first, then add the opencode2 binary alias, migrate live-profile test fixtures to `opencode2`, and delete the v1 profile and its harnesses. Then wire removed-name errors and a name-only lifecycle resolver for `stop`/`kill`, remove the v1-only session-quiescence machinery and deprecate its two config keys, and finish with docs, specs, and changelog fragments.

**Tech Stack:** Go 1.27, Cobra/Viper, standard `testing`, `termiotest`, `msbtest`, and the repo's `make` gates.

**Spec:** `.operator-shared/plans/2026-12-18-remove-opencode-v1.md`

## Global Constraints

- Follow the spec's decisions: `opencode` is removed from the profile registry; only `stop`/`kill` accept it as a name-only legacy key target; opencode2 keeps its `opencode` launcher-config fallback; opencode2's image aliases `/opt/agents-sandbox/bin/opencode -> opencode2`; session quiescence is removed.
- `agent.Lookup("opencode")` must return not-ok after removal; `Names()` and `AdvertisedNames()` omit it.
- Profile-using commands reject `opencode` with an error naming removal `0.9.0` and replacement `opencode2`.
- Keep opencode2's guest paths (`~/.config/opencode/opencode.jsonc`, `~/.local/share/opencode/auth.json`, `.local/share/opencode/opencode.db`), config snippet pattern `opencode*.json*`, basic-auth `opencode:opencode`, and `OPENCODE_*` env vars unchanged.
- Do not alias the launcher agent name `opencode` to `opencode2`, and do not alias artifact/state keys; old keys stay `opencode` for stop/kill/purge, new keys stay `opencode2`.
- `auto-stop-on-active-sessions` and `auto-stop-max-session-retries` stay accepted and validated, become no-ops with a deprecation warning in `runoptions.Build`, and are eligible for removal in `0.10.0`.
- Before implementation, file the split-off issue referencing `#1042` P1-6 and assign it to yourself (the tracker forbids executing a removal directly from `#1042`). Filed as #1240.
- Use `go test -tags microsandbox_ffi_path` for targeted Go test runs; `make check` and `make compile-all` must pass before final handoff. Add changelog fragments only with the real PR number; the fragment contract has no `removed` type, so announce the removal in `changed` fragments.

## Review Focus

- Existing v1 VM/state with key `opencode`: `stop --agent opencode` / `kill --agent opencode` must target that legacy VM key, never the `opencode2` VM; `run`/`shell`/`build`/`config`/volume commands must reject it naming `opencode2`.
- A user with only the legacy launcher config dir `opencode/` (no `opencode2/` dir anywhere): opencode2 must still read it and warn with the updated text (no v1 agent claim, no “do not move” claim).
- A custom base shipping a v1 `opencode` command: agent adoption must still probe `opencode2` (not the alias), so the base is not misclassified as providing opencode2; PATH precedence lets the base's `opencode` win over the tool symlink.
- Deprecated auto-stop keys supplied via config or env: invalid values still fail validation; `true` / non-zero values still warn naming the key and 0.10.0, and no quiescence wait or `ReapPolicy` path runs.
- `.local/share/opencode/auth.json` in an opencode2 home: the path remains a credential-store path for inline-scan skipping, but `readback.Read(home, "opencode2", …)` must not report it as a login.

---

### Task 1: Removed-profile metadata API

**Files:**
- Create: `internal/agent/removed.go`
- Create: `internal/agent/removed_test.go`

**Interfaces:**
- Produces:
  - `type RemovedProfile struct { Replacement string; Removed string }`
  - `func RemovedProfileFor(name string) (RemovedProfile, bool)`
  - `func SelectionError(name string) error`
  - `func ResolveLifecycleName(name string) (string, error)`

- [ ] **Step 1: Write failing tests** in `internal/agent/removed_test.go`:

```go
package agent_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/agent"
)

func TestRemovedOpencodeProfile(t *testing.T) {
	got, ok := agent.RemovedProfileFor("opencode")
	if !ok || got != (agent.RemovedProfile{Replacement: "opencode2", Removed: "0.9.0"}) {
		t.Errorf("RemovedProfileFor(opencode) = %+v, %v; want {opencode2 0.9.0}, true", got, ok)
	}
	if _, ok := agent.RemovedProfileFor("pi"); ok {
		t.Error("RemovedProfileFor(pi) = ok, want false")
	}
}

func TestSelectionErrorNamesRemovedReplacement(t *testing.T) {
	err := agent.SelectionError("opencode")
	if err == nil || !strings.Contains(err.Error(), `agent "opencode" was removed in 0.9.0; use "opencode2" instead`) {
		t.Errorf("SelectionError(opencode) = %v", err)
	}
	err = agent.SelectionError("bogus")
	if err == nil || !strings.Contains(err.Error(), `unknown agent "bogus": must be one of `) ||
		!strings.Contains(err.Error(), strings.Join(agent.AdvertisedNames(), ", ")) {
		t.Errorf("SelectionError(bogus) = %v, want unknown with advertised names", err)
	}
}

func TestResolveLifecycleName(t *testing.T) {
	for _, tc := range []struct {
		in, want string
		wantErr  bool
	}{
		{"", agent.DefaultAgentName, false},
		{"pi", "pi", false},
		{"opencode", "opencode", false},
		{"bogus", "", true},
	} {
		got, err := agent.ResolveLifecycleName(tc.in)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("ResolveLifecycleName(%q) = %q, %v; want %q, err=%v", tc.in, got, err, tc.want, tc.wantErr)
		}
	}
	if slices.Contains(agent.AdvertisedNames(), "opencode") {
		t.Error("AdvertisedNames must not include removed opencode")
	}
}
```

- [ ] **Step 2: Run tests and confirm failure**

Run: `go test -tags microsandbox_ffi_path ./internal/agent -run 'TestRemovedOpencodeProfile|TestSelectionErrorNamesRemovedReplacement|TestResolveLifecycleName' -v`
Expected: FAIL because the symbols are not defined.

- [ ] **Step 3: Implement `internal/agent/removed.go`**

Use `opencode2Name` for the replacement, literal key `"opencode"`, and `DefaultAgentName`/`AdvertisedNames()` for the empty and unknown cases:

- `RemovedProfileFor` reads `removedProfiles[name]`.
- `SelectionError` returns `fmt.Errorf("agent %q was removed in %s; use %q instead", name, r.Removed, r.Replacement)` for removed names, else `fmt.Errorf("unknown agent %q: must be one of %s", name, strings.Join(AdvertisedNames(), ", "))`.
- `ResolveLifecycleName` maps `""` to `DefaultAgentName`, accepts `registry[name]` or `removedProfiles[name]`, else returns `SelectionError(name)`.
- Add the `opencode` -> `{Replacement: "opencode2", Removed: "0.9.0"}` entry now; the v1 profile remains registered until Task 4.

- [ ] **Step 4: Run tests and confirm pass**

Run: `go test -tags microsandbox_ffi_path ./internal/agent -run 'TestRemovedOpencodeProfile|TestSelectionErrorNamesRemovedReplacement|TestResolveLifecycleName' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/agent/removed.go internal/agent/removed_test.go
git commit -m "feat(agent): add removed-profile metadata and selection helpers"
```

---

### Task 2: opencode2 in-sandbox `opencode` alias

**Files:**
- Modify: `internal/agent/opencode2.go`
- Modify: `internal/agent/opencode2_test.go`
- Modify: `internal/sandbox/image/dockerfile_test.go`

**Interfaces:**
- Consumes: `opencode2Profile.ImageSpec()`.
- Produces: rendered opencode2 install command containing `ln -s opencode2 /opt/agents-sandbox/bin/opencode`; adoption still probes `opencode2`.

- [ ] **Step 1: Write failing tests**

Update `TestOpencode2ImageSpec` in `internal/agent/opencode2_test.go` to expect:

```go
wantInstall := `curl -fsSL https://opencode.ai/v2/install | bash -s -- --version "$OPENCODE2_VERSION" && cp /root/.opencode/bin/opencode /opt/agents-sandbox/bin/opencode2 && ln -s opencode2 /opt/agents-sandbox/bin/opencode`
```

Add to `internal/sandbox/image/dockerfile_test.go`:

```go
func TestRenderOpenCode2AliasesOpenCode(t *testing.T) {
	a, ok := agent.Lookup("opencode2")
	if !ok {
		t.Fatal("opencode2 agent not registered")
	}
	rendered := string(mustRender(t, a, nil, dockerOff))
	if !strings.Contains(rendered, "ln -s opencode2 /opt/agents-sandbox/bin/opencode") {
		t.Errorf("opencode2 image must alias opencode to opencode2; got:\n%s", rendered)
	}
	if !strings.Contains(rendered, `command -v opencode2`) {
		t.Errorf("agent adoption must still probe opencode2, not the opencode alias; got:\n%s", rendered)
	}
}
```

- [ ] **Step 2: Run tests and confirm failure**

Run: `go test -tags microsandbox_ffi_path ./internal/agent -run TestOpencode2ImageSpec -v`
Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/image -run TestRenderOpenCode2AliasesOpenCode -v`
Expected: both FAIL on the missing symlink/command.

- [ ] **Step 3: Add the symlink to `opencode2Profile.ImageSpec().InstallCommand`**

Append ` && ln -s opencode2 /opt/agents-sandbox/bin/opencode` to the existing install command. Keep `DaemonCommand`/`AttachCommand`/version probing on `opencode2`; do not change adoption detection.

- [ ] **Step 4: Run tests and confirm pass**

Run: `go test -tags microsandbox_ffi_path ./internal/agent -run TestOpencode2ImageSpec -v`
Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/image -run TestRenderOpenCode2AliasesOpenCode -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/agent/opencode2.go internal/agent/opencode2_test.go internal/sandbox/image/dockerfile_test.go
git commit -m "feat(opencode2): alias opencode command in the sandbox image"
```

---

### Task 3: Retarget live-profile fixtures to opencode2 (while v1 still exists)

This task is mechanical fixture migration so Task 4's removal leaves the suites green. Keep `opencode` literals where they are arbitrary state/artifact keys, legacy config-dir paths under test, or v1-specific tests that Task 4 deletes or rewrites.

**Files:**
- Modify: `internal/sandbox/image/*_test.go`
- Modify: `internal/sandbox/prepare/*_test.go`, `internal/sandbox/prepare/helpers_test.go`
- Modify: `internal/sandbox/session/*_test.go`, `internal/sandbox/session/helpers_test.go`
- Modify: `internal/sandbox/detached/*_test.go`, `internal/sandbox/detached/helpers_test.go`
- Modify: `internal/sandbox/vm/*_test.go`
- Modify: `internal/sandbox/reprovision/*_test.go`
- Modify: `cmd/agents-sandbox/*_test.go`
- Modify: `test/msb/driver/spec.go`, `test/msb/driver/images.go`, `test/msb/driver/root.go`, `test/msb/driver/*_test.go`

- [ ] **Step 1: Find live-profile lookups**

Run: `grep -rn 'agent.Lookup("opencode")\|Lookup("opencode")' cmd internal --include='*_test.go'`
Expected: list of test files still selecting the v1 profile.

- [ ] **Step 2: Migrate image, prepare, session, detached, vm, reprovision, and cmd fixtures**

Replace `agent.Lookup("opencode")` with `agent.Lookup("opencode2")` wherever a test needs a live profile. Update profile-specific expectations to opencode2: attach command `opencode2 --server http://127.0.0.1:4096 ...`, daemon binary `opencode2`, basic-auth `-u opencode:opencode`/mandatory-auth hint, version arg `OPENCODE2_VERSION`, install command with `/v2/install` and the `opencode` symlink, and VM/image names that derive from `a.Name()`.

In `internal/sandbox/prepare`, `internal/sandbox/session` (including `helpers_test.go`), `internal/sandbox/detached`, and `internal/sandbox/vm`, make the default test profile opencode2 (`RunOptions{Agent: "opencode2"}`, keys `Agent: "opencode2"`), and update assertions that assert v1's `--dir` attach form or optional basic auth to opencode2's positional-directory/mandatory-auth form. In `cmd/agents-sandbox` config tests, change live-profile fixtures to `opencode2` and its launcher namespace `opencode2/`, keeping guest paths `.config/opencode/` and the legacy `opencode/` fallback tests unchanged. In `readback` tests, change generic `Read(home, "opencode", …)` / `TakeManifest(home, "opencode")` calls to `"opencode2"` except the v1 auth-store scoping test, which Task 4 updates.

Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/image ./internal/sandbox/prepare ./internal/sandbox/session ./internal/sandbox/detached ./internal/sandbox/vm ./internal/sandbox/reprovision ./cmd/agents-sandbox`
Expected: PASS (while v1 is still registered).

- [ ] **Step 3: Switch the msb docker-storage/prebuild agent to opencode2**

In `test/msb/driver`, add `const dockerStorageAgentName = "opencode2"` and use it in `SuiteProjectAgents()` (`DockerStorageProject` pair), `DockerStorageShellArgs()`, and the docker-storage image/tag tests. Keep `opencodeAgentName = "opencode"` and `Specs["opencode"]` only until Task 4 deletes the v1 harness.

Update `test/msb/driver/images_test.go`, `root_test.go`, and any tag expectations for `DockerStorageProject` to opencode2. Run: `go test -tags microsandbox_ffi_path ./test/msb/driver`
Expected: PASS.

- [ ] **Step 4: Commit**

```bash
git add internal/sandbox cmd/agents-sandbox test/msb/driver
git commit -m "test: retarget live-profile fixtures to opencode2"
```

---

### Task 4: Delete the v1 profile, its harnesses, and wire removed-profile rejection

**Files:**
- Delete: `internal/agent/opencode.go`, `internal/agent/opencode_release.go`, `internal/agent/opencode_internal_test.go`, `internal/agent/opencode_release_test.go`, `internal/agent/opencode_test.go`
- Rename: `internal/agent/opencode_shared.go` -> `internal/agent/opencode_config.go` (remove v1-only helpers)
- Modify: `internal/agent/agent.go`, `internal/agent/opencode2.go`, `internal/agent/opencode2_test.go`, `internal/agent/agent_test.go`, `internal/agent/instructions_test.go`, `internal/agent/readback_test.go`, `internal/agent/resolved_test.go`, `internal/agent/capabilities_test.go`, `internal/agent/version_sources_contract_test.go`, `internal/agent/hermes_test.go`
- Modify: `cmd/agents-sandbox/commands.go`, `cmd/agents-sandbox/commands_config.go`, `cmd/agents-sandbox/commands_cli.go`, `cmd/agents-sandbox/cli_run_shell_test.go`, `cmd/agents-sandbox/cli_config_test.go`
- Modify: `internal/runoptions/runoptions.go`, `internal/runoptions/runoptions_test.go`
- Modify: `internal/sandbox/readback/read.go`, `internal/sandbox/readback/read_test.go`
- Delete: `test/msb/journeys/harness_opencode.go`, `test/msb/journeys/harness_opencode_test.go`
- Modify: `test/msb/driver/spec.go`, `test/msb/driver/images.go`, `test/msb/driver/*_test.go`, `test/msb/journeys/harness.go`, `core_session.go`, `login_journey.go`, `table.go`, `harness_test.go`, `table_test.go`, `steps_mcp_test.go`, `stub_openai_chat_test.go`, `JOURNEYS.md`

**Interfaces:**
- Consumes: `agent.SelectionError`, `agent.RemovedProfileFor` from Task 1.
- Produces: registry without `opencode`; opencode2 owns shared opencode config + event session helpers; removed `opencode` rejection errors name `opencode2` and `0.9.0`; `readback` keeps `.local/share/opencode/auth.json` as a credential-store path but classifies it as a login for no agent.

- [ ] **Step 1: Write/adjust failing tests**

In `internal/agent/agent_test.go` add/replace with:

```go
func TestOpencodeV1IsRemoved(t *testing.T) {
	if _, ok := agent.Lookup("opencode"); ok {
		t.Error("Lookup(\"opencode\") = ok, want removed")
	}
	if slices.Contains(agent.Names(), "opencode") || slices.Contains(agent.AdvertisedNames(), "opencode") {
		t.Errorf("Names/AdvertisedNames still list opencode: %v / %v", agent.Names(), agent.AdvertisedNames())
	}
	for _, name := range agent.Names() {
		a, _ := agent.Lookup(name)
		if _, deprecated := a.(agent.Deprecated); deprecated {
			t.Errorf("%s still implements Deprecated; no built-in profile is deprecated now", name)
		}
	}
}
```

In `cmd/agents-sandbox/cli_run_shell_test.go`, replace `TestResolveAgentAcceptsDeprecatedProfile` with:

```go
func TestResolveAgentRejectsRemovedOpencode(t *testing.T) {
	_, err := resolveAgent("opencode")
	if err == nil || !strings.Contains(err.Error(), `agent "opencode" was removed in 0.9.0; use "opencode2" instead`) {
		t.Fatalf("resolveAgent(opencode) = %v, want removed-profile error", err)
	}
}
```

In `internal/runoptions/runoptions_test.go`, replace `TestBuildWarnsWhenADeprecatedAgentIsSelected` with:

```go
func TestBuildRejectsRemovedOpencodeAgent(t *testing.T) {
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagAgent, "opencode"); err != nil {
		t.Fatal(err)
	}
	var r *viperconfig.Resolver
	_, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err == nil || !strings.Contains(err.Error(), `agent "opencode" was removed in 0.9.0; use "opencode2" instead`) {
		t.Fatalf("Build(agent=opencode) error = %v, want removed-profile error", err)
	}
}
```

Update `internal/sandbox/readback/read_test.go` `TestReadScopesSharedAuthStoreToOpenCode` to `TestReadDoesNotClassifySharedAuthStoreAsLogin`:

```go
func TestReadDoesNotClassifySharedAuthStoreAsLogin(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, ".local/share/opencode/auth.json", `{"openai":{"type":"api"}}`)
	rb, err := Read(home, "opencode2", Manifest{})
	require.NoError(t, err)
	require.Empty(t, rb.Login)
	require.True(t, IsCredentialStorePath(".local/share/opencode/auth.json"),
		"the path stays a credential store so inline scanning skips it")
}
```

- [ ] **Step 2: Implement registry/shared-code removal**

Remove `opencodeProfile` from `builtinRegistry`; move `sessionErrorEvent`, `sessionParent`, and `sessionRefs` from `opencode.go` into `opencode2.go`; rename `opencode_shared.go` to `opencode_config.go` and keep the shared opencode2 config/guest helpers (`opencodeConfigDirName`, `opencodeConfig`, `opencodeAutoupdateDisabled`, `daemonGuestTools`, `ConfigDirName`/`SnippetPattern`/`VMConfigPath`/`ConfigFileNames`/`ProvisionRules`/`RetiredProvisionPaths`/`ReadBackPaths`/`CredentialProbes`/`InstructionPaths`, `parseWorktreeDirectory`). Delete v1-only `opencodeCmdName` and `parseDaemonHealth`, and delete the v1 files listed above. Move the still-applicable shared tests from `opencode_test.go` into `opencode2_test.go` (provision-rule selection/no `service.json`, retired `service.json` path; other shared assertions already exist there). Drop `opencode` rows from `instructions_test.go`, `readback_test.go`, `resolved_test.go`, `version_sources_contract_test.go`; update `capabilities_test.go` to assert opencode2 implements `WorktreeProvider`/`DaemonProvider` and only opencode2 declares `GuestTools`; update `hermes_test.go`/`resolved_test.go` for the removed `SessionStatusProvider` checks only if Task 6 has not removed them yet (keep them compiling until Task 6).

- [ ] **Step 3: Wire removed-profile errors in CLI/runoptions**

Use `agent.SelectionError(name)`:

- `cmd/agents-sandbox/commands.go` `resolveAgent`: replace the manual unknown-agent error with `return nil, agent.SelectionError(name)`.
- `cmd/agents-sandbox/commands_config.go` `configAgentFor`: replace the manual error with `return nil, agent.SelectionError(name)`.
- `internal/runoptions/runoptions.go` `resolveAgentAndValidate`: when the name is not in `agent.Names()`, return `agent.SelectionError(opts.Agent)`.
- Update `cmd/agents-sandbox/commands_cli.go` help that lists daemon agents to `(opencode2)` and change `commands.go` root short/long from opencode-specific to a neutral "Run a coding agent inside an ephemeral microsandbox VM" (update any help test if it pins the old phrase).

- [ ] **Step 4: Scope readback auth store and remove msb v1 harnesses**

- In `internal/sandbox/readback/read.go`, keep the `.local/share/opencode/auth.json` rule for store-path detection but scope it to no live agent (`agents: []string{}`) and update its comment: opencode2 keeps credentials in SQLite and never imports auth.json, so the path is only skipped as a credential store. Update `TestIsCredentialStorePath` comment accordingly.
- In `test/msb/driver`, delete `opencodeAgentName` and `Specs["opencode"]`; keep docker-storage/prebuild on opencode2 from Task 3.
- In `test/msb/journeys`, delete the v1 harness files and remove `opencodeAgentName` from `Harnesses`, `coreSessionJourney`, `loginJourney`, `placedHarnesses`, and exemption maps; update `harness_test.go`, `table_test.go`, `steps_mcp_test.go` (use `opencode2AgentName` and opencode2's MCP login command expectation), `stub_openai_chat_test.go`; regenerate `JOURNEYS.md`:
  `go test -tags microsandbox_ffi_path ./test/msb/journeys/ -run TestJourneyCatalogueIsCurrent -args -update-catalogue`

- [ ] **Step 5: Run tests and confirm pass**

Run:
`go test -tags microsandbox_ffi_path ./internal/agent ./internal/runoptions ./internal/sandbox/readback ./cmd/agents-sandbox ./test/msb/driver ./test/msb/journeys`
Expected: PASS.
Run: `make compile-all`
Expected: exit 0 (compile errors from remaining `opencode` profile lookups are fixed here or in Task 3 before this commit).

- [ ] **Step 6: Commit**

```bash
git add -A internal/agent cmd/agents-sandbox internal/runoptions internal/sandbox/readback test/msb
git commit -m "feat(agent): remove the opencode v1 profile and its harnesses"
```

---

### Task 5: Name-only `stop`/`kill` for removed `opencode`

**Files:**
- Modify: `cmd/agents-sandbox/commands.go`
- Modify: `cmd/agents-sandbox/commands_cli.go`
- Modify: `cmd/agents-sandbox/cli_stop_kill_test.go`
- Modify: `internal/sandbox/vm/vm_control.go`
- Modify: `internal/sandbox/vm/vm_control_test.go`

**Interfaces:**
- Consumes: `agent.ResolveLifecycleName` from Task 1.
- Produces: `func resolveLifecycleAgentName(cmd *cobra.Command) (string, error)` in `cmd/agents-sandbox`; `StopProjectVM`/`KillProjectVM` accept live names and removed `opencode` and key `state.Key.Agent` by that resolved name.

- [ ] **Step 1: Write failing tests**

Add in `cmd/agents-sandbox/cli_stop_kill_test.go`:

```go
func TestStopKillAcceptRemovedOpencodeAgent(t *testing.T) {
	for _, cmdName := range []string{cmdStop, cmdKill} {
		t.Run(cmdName, func(t *testing.T) {
			initTestProjectDir(t)
			var looked string
			cmd, _ := setupStopKillConfig(t, []string{cmdName, "--agent", "opencode"}, func(m *msbtest.MockMsbClient) {
				m.GetSandboxFn = func(_ context.Context, name string) (sandboxmsb.SandboxHandle, error) {
					looked = name
					return &msbtest.MockSandboxHandle{Status_: sandboxmsb.SandboxStatusRunning}, nil
				}
			})
			if err := cmd.Execute(); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !strings.HasSuffix(looked, "-opencode") {
				t.Errorf("GetSandbox name = %q, want legacy -opencode suffix", looked)
			}
		})
	}
}
```

Add in `internal/sandbox/vm/vm_control_test.go` a test calling both exported commands with `"opencode"` and a running mock handle, asserting `DidStop`/`DidKill` and that the sandbox looked up has suffix `-opencode`, mirroring `TestStopAndKillProjectVMRunTheirAction`.

- [ ] **Step 2: Run tests and confirm failure**

Run: `go test -tags microsandbox_ffi_path ./cmd/agents-sandbox -run TestStopKillAcceptRemovedOpencodeAgent -v`
Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/vm -run TestStopAndKillProjectVMAcceptsRemovedOpencodeName -v`
Expected: FAIL because stop/kill resolve the profile and reject removed opencode.

- [ ] **Step 3: Implement lifecycle name resolution**

In `cmd/agents-sandbox/commands.go` add:

```go
func resolveLifecycleAgentName(cmd *cobra.Command) (string, error) {
	name, _ := cmd.Flags().GetString(flagAgent)
	if r := resolverFromContext(cmd.Context()); r != nil {
		name = r.Agent()
	}
	return agent.ResolveLifecycleName(name)
}
```

Change `projectVMControlRunE` in `commands_cli.go` to call `resolveLifecycleAgentName` instead of `resolveAgentFlag` and pass the resolved name to `apply`. In `vm_control.go`, replace `a, ok := agent.Lookup(agentName)` in `StopProjectVM` and `KillProjectVM` with `resolved, err := agent.ResolveLifecycleName(agentName)` and use `resolved` for `AdoptLegacyIdentity` and `state.Key.Agent`. Keep unknown names rejected and `--force` removing persisted state.

- [ ] **Step 4: Run tests and confirm pass**

Run: `go test -tags microsandbox_ffi_path ./cmd/agents-sandbox -run 'TestStopKill|TestResolveAgent' -v`
Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/vm -run 'TestStopAndKillProjectVM' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/agents-sandbox/commands.go cmd/agents-sandbox/commands_cli.go cmd/agents-sandbox/cli_stop_kill_test.go internal/sandbox/vm/vm_control.go internal/sandbox/vm/vm_control_test.go
git commit -m "feat(stop,kill): allow name-only targeting of removed opencode VMs"
```

---

### Task 6: Remove session quiescence and deprecate auto-stop keys

**Files:**
- Modify: `internal/agent/capabilities.go`, `internal/agent/resolved.go`, `internal/agent/resolved_test.go`, `internal/agent/capabilities_test.go`, `internal/agent/hermes_test.go`
- Modify: `internal/sandbox/session/reaper.go`, `run.go`, `reaper_test.go`, `run_test.go`, `helpers_test.go`, `main_test.go`, `directory_load_test.go`
- Modify: `internal/sandbox/options/options.go`, `options_test.go`
- Modify: `internal/runoptions/runoptions.go`, `runoptions_test.go`
- Modify: `internal/viperconfig/resolver_flow_test.go`, `validate_test.go` (keep validation tests)

**Interfaces:**
- Consumes: config fields `viperconfig.Config.AutoStopOnActiveSessions` / `AutoStopMaxSessionRetries` (kept).
- Produces: `agent.Resolved` without `SessionStatus`; `agent.SessionStatusProvider`/`AsSessionStatusProvider` deleted; `reapOnLastClient(ctx context.Context, k state.Key, sb msb.Sandbox, ui termio.UI) error`; `options.ReapPolicy`/`NewReapPolicy` deleted; `RunOptions.ReapPolicy` deleted; `runoptions.Build` warns when deprecated keys are non-zero/true.

- [ ] **Step 1: Write failing tests**

In `internal/runoptions/runoptions_test.go`, replace the `TestBuildDefaults` ReapPolicy assertion and the three auto-stop propagation tests with:

```go
func TestBuildNoLongerCarriesReapPolicy(t *testing.T) {
	ui := &termiotest.Mock{}
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{})
	opts, err := Build(r.Config(), newRunCommand(), ui)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if opts.IdleTimeout != 0 {
		t.Errorf("IdleTimeout = %v; want 0", opts.IdleTimeout)
	}
	if len(ui.WarnCalls) != 0 {
		t.Errorf("default config warned: %v", ui.WarnCalls)
	}
}

func TestBuildWarnsForDeprecatedAutoStopKeys(t *testing.T) {
	ui := &termiotest.Mock{}
	r := viperconfig.NewResolverWithConfig(viperconfig.Config{
		AutoStopOnActiveSessions:  true,
		AutoStopMaxSessionRetries: 5,
	})
	if _, err := Build(r.Config(), newRunCommand(), ui); err != nil {
		t.Fatalf("Build: %v", err)
	}
	joined := strings.Join(ui.WarnCalls, "\n")
	for _, want := range []string{"auto-stop-on-active-sessions", "auto-stop-max-session-retries", "0.10.0"} {
		if !strings.Contains(joined, want) {
			t.Errorf("warnings %q missing %q", joined, want)
		}
	}
}
```

In `internal/sandbox/session/reaper_test.go`, replace the v1 quiescence tests with a test that a resolved opencode2 agent on the last-client detach never polls session status or creates a spinner and still warns about running containers; keep the active-clients, nil-sandbox, and container-warning tests updated to the new `reapOnLastClient(ctx, k, sb, ui)` signature.

- [ ] **Step 2: Run tests and confirm failure**

Run: `go test -tags microsandbox_ffi_path ./internal/runoptions -run 'TestBuildNoLongerCarriesReapPolicy|TestBuildWarnsForDeprecatedAutoStopKeys' -v`
Run: `go test -tags microsandbox_ffi_path ./internal/sandbox/session -run TestReapOnLastClient -v`
Expected: FAIL (compile errors for removed fields or assertions on warnings/polling).

- [ ] **Step 3: Remove the capability and wait machinery**

- Delete `SessionStatusProvider`, `AsSessionStatusProvider` from `internal/agent/capabilities.go`; remove `SessionStatus` from `Resolved` and `Resolve`; remove related assertions from agent tests.
- In `internal/sandbox/session/reaper.go`, delete `SessionStatus`, `QuestionRequest`, retry-state/poll/decode/wait functions, `waitQuiescentPollInterval`, `defaultMaxSessionRetries`. Keep `keepVMAlive`, `keeperInterval`, `keeperMinInterval`, `keeperMaxInterval`, `warnRunningContainers`, `runningContainersProbeCmd`, `containerProbeTimeout`. Implement `reapOnLastClient` to return early when other clients are active; otherwise call `warnRunningContainers` when `sb != nil` and return nil. Update `withClientSession`, `runGuardedAttach`, `runServeOnlySession`, and `run.go` callers to drop `policy` and the reaper's unused `idleTimeout`/`agent` params while keeping `effectiveIdleTimeout` where VM/serve logic still uses it. Update `run_test.go`, `reaper_test.go`, `helpers_test.go`, `main_test.go`, `directory_load_test.go` (keep `keepVMAlive` tests).
- Delete `ReapPolicy`/`NewReapPolicy` and `RunOptions.ReapPolicy` in `internal/sandbox/options`; update `options_test.go`; update `viperconfig/resolver_flow_test.go` to stop calling `NewReapPolicy` (keep auto-stop config/validation tests).
- In `runoptions.Build`, remove `opts.ReapPolicy = options.NewReapPolicy(...)`; when `cfg != nil`, warn once for each deprecated key when set non-zero/true:

```go
if cfg.AutoStopOnActiveSessions {
	ui.Warnf("auto-stop-on-active-sessions is deprecated and has no effect; it is eligible for removal in 0.10.0")
}
if cfg.AutoStopMaxSessionRetries != 0 {
	ui.Warnf("auto-stop-max-session-retries is deprecated and has no effect; it is eligible for removal in 0.10.0")
}
```

Keep the config fields, mapstructure tags, env bindings, and `validateAutoStop` validation intact.

- [ ] **Step 4: Run tests and confirm pass**

Run:
`go test -tags microsandbox_ffi_path ./internal/agent ./internal/sandbox/session ./internal/sandbox/options ./internal/runoptions ./internal/viperconfig ./internal/sandbox/detached ./cmd/agents-sandbox`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/agent internal/sandbox/session internal/sandbox/options internal/runoptions internal/viperconfig
git commit -m "refactor(session): remove quiescence wait and deprecate auto-stop keys"
```

---

### Task 7: Align warning text, docs, specs, changelog, and final verification

**Files:**
- Modify: `internal/sandbox/reprovision/config_files.go`, `internal/sandbox/reprovision/config_files_test.go`
- Modify: `internal/sandbox/prepare/upgrade.go` (comment only)
- Modify: `README.md`
- Modify: `docs/configuration/agent.md`, `docs/deprecations.md`, `docs/configuration/launcher.md`, `docs/sandboxes.md`, `docs/runner-image.md`, `docs/install/uninstall.md`, `docs/install/upgrading.md`, `docs/configuration/notifications.md`, `docs/configuration/secrets.md`, `docs/branch-sessions.md`, `docs/recipes/connect-desktop.md`, `docs/recipes/opencode-plugin-dependencies.md`, `docs/commands.md`, `docs/tutorial.md`, `docs/manage-config.md`, `docs/how-it-works.md`, `docs/switch.md`, `docs/index.md`, `docs/troubleshooting.md`, `docs/learn-your-setup.md`, and any remaining stale mention found by search
- Modify: `.operator-shared/specs/agents/opencode2.md`, `specs/agents/notify.md`, `specs/conventions/deprecation-policy.md`, `specs/vm/idle-timeout.md`, `specs/vm/session-reaper.md`, `specs/configuration/config-value-validation.md`, `specs/configuration/main-config-ownership.md`, `specs/configuration/drop-in-provisioning.md`, `specs/runner-image/image-composition.md`, `specs/runner-image/image-build.md`, `specs/onboarding/learn-mode/home-read-back.md`, `specs/testing/msb/harness-smoke-tests.md`, `specs/testing/msb/msb-journeys-harnesses.md`, `specs/testing/msb/msb-journeys.md`, `specs/testing/release-surface-testing.md`
- Create: `changelog.d/<PR>.changed-1.md`, `changelog.d/<PR>.changed-2.md`, `changelog.d/<PR>.deprecated.md`
- Delete: `.operator-shared/plans/2026-12-18-remove-opencode-v1.md`, `.operator-shared/plans/2026-12-18-remove-opencode-v1-plan.md`
- Modify: `.operator-shared/catalog.md`

**Interfaces:**
- Consumes: all behavior from Tasks 1–6.
- Produces: updated legacy-fallback warning, synced docs/specs, final changelog fragments, and an empty catalog of completed removal plans.

- [ ] **Step 1: Update the fallback warning and its test**

In `internal/sandbox/reprovision/config_files.go`, replace the warning text's “which agent opencode also uses” and “copy (do not move) …” wording with a message that names the legacy dirs read, says a `%q` dir in any user/project scope switches all scopes, says to copy everything needed in one go into the `%q` namespace, notes a partial copy will not fall back for the rest, and notes the guest `~/.config/opencode` path is unchanged. Update `TestLoadConfigFilesFallsBackToLegacyDir` to assert the updated text (no `"agent opencode also uses"`, no `"do not move"`; still asserts legacy/primary paths and `"copy"`). Run:
`go test -tags microsandbox_ffi_path ./internal/sandbox/reprovision -run TestLoadConfigFilesFallsBackToLegacyDir -v`
Expected: PASS.

- [ ] **Step 2: Update user docs and deprecation docs**

Use `grep -rn 'opencode' docs --include='*.md' | grep -v opencode2` to find live-profile references; keep references to opencode2's guest paths, `opencode` auth username/env vars, product name, and legacy config-dir fallback. Apply:

- `README.md`: remove the deprecated `opencode` profile sentence; mention opencode2 is default and the `opencode` in-sandbox command aliases it.
- `docs/configuration/agent.md`: remove the deprecated-profile note and v1 profile framing; add the `opencode` in-sandbox command alias and updated legacy fallback note; remove the `opencode` column and `Session quiescence` row from the capability matrix; make opencode2 the subject of opencode paths/credentials/permissions examples while noting it reads the deprecated v1 `permission` object.
- `docs/deprecations.md` and `.operator-shared/specs/conventions/deprecation-policy.md`: remove the `opencode` v1 profile row; add rows for `auto-stop-on-active-sessions` and `auto-stop-max-session-retries` as no-op keys eligible in 0.10.0; document that removed profile `opencode` fails naming `opencode2` except `stop`/`kill` name-only targeting, and the in-sandbox `opencode` alias is opencode2.
- `docs/configuration/launcher.md` and other docs: replace live `opencode` agent examples with `opencode2`; mark `auto-stop-on-active-sessions`/`auto-stop-max-session-retries` as deprecated no-ops in the config table/text.
- `docs/sandboxes.md`: replace the quiescence table/wait prose with the current behavior: every agent stops via `auto-stop-timeout` after the last client detaches, the deprecated auto-stop keys have no effect, and the container-running warning remains; update sandbox naming examples to opencode2.
- `docs/runner-image.md`: remove v1 opencode install/tarball details; document opencode2's `/v2/install` and the `opencode` symlink alias; update agent examples from `opencode` to `opencode2`.
- `docs/branch-sessions.md`, `docs/configuration/notifications.md`, `docs/recipes/connect-desktop.md`, `docs/recipes/opencode-plugin-dependencies.md`, `docs/install/uninstall.md`, `docs/install/upgrading.md`, `docs/configuration/secrets.md`, and the remaining docs list: remove v1-only behavior notes (`--dir`, optional auth, instance semantics, v1 worktree branch) and point migration notes at `opencode2`/`sandbox remove --purge <slug>-opencode`.

- [ ] **Step 3: Update brain specs and delete folded plans**

Update the owning specs listed above: opencode2 profile contract (alias, kept fallback, no v1), notify contract (drop v1 event-stream section), session-reaper/idle-timeout contracts (no quiescence wait, deprecated keys accepted/no-op), config validation (keys remain validated while deprecated), drop-in/main-config/runner-image/onboarding/msb/release-surface references to the removed live v1 profile. Keep legitimate guest-path/legacy-fallback facts. Add the new plan obligations (name-only stop/kill, in-sandbox alias, deprecated keys) to the owning specs, then delete the design and implementation plan files and remove their entries from `.operator-shared/catalog.md`.

- [ ] **Step 4: Add changelog fragments and run docs checks**

Create fragments using the real PR number (rename to the PR number before pushing; if no PR number exists yet, use a temporary slug and rename in the same PR):

```markdown
<!-- changelog.d/<PR>.changed-1.md -->
Remove the deprecated `opencode` (v1) agent profile in 0.9.0. Use `opencode2`; `run`, `shell`, `build`, `config`, and volume commands reject `opencode` with an error naming the replacement, while `stop`/`kill --agent opencode` still target an existing opencode-keyed VM and `sandbox remove --purge <slug>-opencode` cleans its artifacts. The opencode2 image now also provides an `opencode` command alias inside the sandbox.
```

```markdown
<!-- changelog.d/<PR>.changed-2.md -->
The last-client reaper no longer waits for session quiescence; every agent stops via `auto-stop-timeout` after the last client detaches, and `auto-stop-on-active-sessions` / `auto-stop-max-session-retries` are now no-op deprecated keys.
```

```markdown
<!-- changelog.d/<PR>.deprecated.md -->
`auto-stop-on-active-sessions` and `auto-stop-max-session-retries` are deprecated no-ops and eligible for removal in 0.10.0.
```

Run: `make check-docs`
Expected: PASS (`brain-check` and `docs-linkcheck`).

- [ ] **Step 5: Run full verification**

Run: `make check`
Expected: all targets PASS (if formatting fails, run `make fmt` and re-run).
Run: `make compile-all`
Expected: exit 0 (including `integration` and `msb` tagged compilation).
Run: `make changelog-presence MODE=branch` after commits, or `make changelog-check` once the fragments exist.
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add -A README.md docs .operator-shared internal/sandbox/reprovision changelog.d
git commit -m "docs: document opencode v1 removal and remove completed plans"
```
