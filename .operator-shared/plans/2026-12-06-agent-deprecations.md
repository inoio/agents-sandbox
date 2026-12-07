---
description: TDD implementation plan for #1042 P1-8, P1-9, and P1-10 - drop the opencode2 pre-GA beta version comparator behind an `AcceptsVersion` guard, deprecate the `allow_any_host_dangerous` secret field, and make deprecated agent profiles hidden from the advertised lists while staying selectable.
read_if: Executing #1042 P1-8/P1-9/P1-10; touching `agent.AdvertisedNames`, `opencode2Profile.AcceptsVersion`/`NewerThan`, `opencode2_release.go`'s beta comparison, or the `allow_any_host_dangerous` warning and register row; or planning the later opencode v1 removal (P1-6).
---

# 0.9 agent deprecations Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Land the three non-removal items from #1042's P1 group: complete the opencode v1 deprecation so a deprecated profile is hidden from advertised lists but still selectable (P1-10), remove the opencode2 pre-GA beta version comparator while keeping cached pre-GA state safe (P1-8), and deprecate `allow_any_host_dangerous` with an eligible removal in 0.10.0 (P1-9).

**Architecture:** P1-10 splits the agent registry's two list meanings: `Names()` stays "every registered, selectable profile" for validation and internal iteration, and a new `AdvertisedNames()` excludes profiles implementing `agent.Deprecated` for user-facing lists and error messages. P1-8 deletes the numeric beta-build comparison and makes `NewerThan` plain semver; `opencode2Profile` instead implements `agent.VersionAcceptor`, rejecting a `0.0.0-beta-*`, so `checkAgentUpgrade` re-resolves a cached one before any comparison and defers a freshly fetched one (warn, no offer, window open). P1-9 adds one warning in `envsecret.BuildSecretsFromSpecs`, the single run-time path that turns specs into VM secrets, and records the deprecation in the register and docs without changing behavior.

**Tech Stack:** Go 1.27, module `github.com/inoio/agents-sandbox`, golangci-lint, Viper/Cobra.

**Spec:** Issue #1042 (P1-8, P1-9, P1-10) and `.operator-shared/specs/conventions/deprecation-policy.md`.

## Status

P1-10 shipped in #1050; P1-8 and P1-9 are implemented (P1-9 on its own branch); P1-6 is deferred to a
removal-time plan.

## Global Constraints

- **No opencode v1 removal in this plan.** P1-6's profile deletion and `ConfigDirAliases` removal are deliberately excluded: the deprecation only becomes removal-eligible after 0.8.0 ships it (commit `35689b34`). Write that removal plan at removal time, against the then-current `main`.
- **No removal of `allow_any_host_dangerous`.** P1-9 is a deprecation: the field keeps working exactly as today. Eligible removal is 0.10.0; a later plan owns it.
- `Names()` remains the selectable set. Internal callers that must see every registered profile — `internal/sandbox/reprovision.SlugHasUserInputs`, `internal/sandbox/secretbinding.agentConfigDirs`, `cmd/agents-sandbox.allAgentConfigDirNames` — keep using it. Only user-facing listings switch to `AdvertisedNames()`.
- A deprecated profile must stay resolvable by `run`, `shell`, `build`, `volume`, `stop`, `kill`, `config agent`, and the root command. `Lookup` and the validation predicate stay unchanged.
- `AcceptsVersion` is consulted for the **cached latest** version and for the **freshly fetched release** (`prepare.acceptsVersion`), never for the recorded current version. Rejecting every `0.0.0-beta-*` value is therefore sufficient: a rejected cache must force a re-resolution, and a rejected fresh release a deferral, never an error.
- Keep the opencode2 update-API resolution (`opencode2UpdateAPIURL`, `latestOpenCode2Version`) — P1-8 removes only the beta-build comparison.
- Format with `make fmt` (never `go fmt`); lint with `make lint` (never `go vet`); `make check` before finalizing.
- Two user-visible changes need changelog fragments: P1-8 uses `changelog.d/<PR-number>.changed.md`; P1-9 uses `changelog.d/<PR-number>.deprecated.md`. P1-10 makes the already-shipped deprecation's announced behavior true; it can share the P1-8 fragment or use its own `fixed` fragment.

## Review Focus

- **A removed comparator leaves a two-beta comparison reachable.** Pinned by Task 2's `TestOpencode2AcceptsVersionRejectsPreGABeta`, `TestResolveBuildVersionRefreshesACachedPreGABeta` (cached beta), `TestCheckAgentUpgradeIgnoresFreshReleaseTheProfileRejects` (fresh beta at the check) and `TestResolveBuildVersionDoesNotOfferAFreshRejectedRelease` (fresh beta through the flow: no offer, no prompt).
- **Hiding deprecated profiles also hides them from selection.** Pinned by Task 1's `TestLookupStillFindsDeprecatedProfile`, `TestResolveAgentAcceptsDeprecatedProfile`, and `TestBuildAcceptsDeprecatedProfile`.
- **An internal iteration switches to `AdvertisedNames` and loses the deprecated profile's config dirs.** Pinned by Task 1's `TestNamesStillIncludesDeprecatedProfile` and by leaving the reprovision/secretbinding/trust callers untouched.
- **The P1-9 warning changes behavior (drops the flag or the secret).** Pinned by Task 3's `TestBuildSecretsFromSpecsDangerousFlagStillSubstitutesEveryHost` and `TestBuildSecretsFromSpecsDangerousFlagWithHostsKeepsHosts`.
- **The warning fires for a safe host-only secret or is emitted more than once per secret.** Pinned by Task 3's `TestBuildSecretsFromSpecsNoWarningWithoutDangerousFlag` and `TestBuildSecretsFromSpecsWarnsOncePerDangerousSecret`.

---

### Task 1: Advertised names exclude deprecated profiles (P1-10)

**Satisfied by #1050** (merged as `a471c518`): `AdvertisedNames` and the three error-site switches are already
on `main`; do not re-implement them. This branch keeps only the two selection tests from Step 5
(`TestBuildAcceptsDeprecatedProfile`, `TestResolveAgentAcceptsDeprecatedProfile`).

**Files:**
- Modify: `internal/agent/agent.go`
- Modify: `internal/agent/agent_test.go`
- Modify: `internal/runoptions/runoptions.go`
- Modify: `internal/runoptions/runoptions_test.go`
- Modify: `cmd/agents-sandbox/commands.go`
- Modify: `cmd/agents-sandbox/commands_config.go`
- Test: `cmd/agents-sandbox/cli_run_shell_test.go` or the existing unknown-agent CLI test that exercises `resolveAgent`

**Interfaces:**
- Produces: `func AdvertisedNames() []string` in package `agent` — sorted canonical names of every registered profile that does not implement `agent.Deprecated`.
- Consumes: `registry`, `Deprecated` (both already exist).

- [x] **Step 1: Write the failing agent-list tests**

Append to `internal/agent/agent_test.go`:

```go
func TestAdvertisedNamesHidesDeprecatedProfiles(t *testing.T) {
	names := agent.AdvertisedNames()
	if slices.Contains(names, "opencode") {
		t.Errorf("AdvertisedNames() = %v, must not advertise the deprecated opencode profile", names)
	}
	for _, want := range []string{"opencode2", "pi"} {
		if !slices.Contains(names, want) {
			t.Errorf("AdvertisedNames() = %v, want %q", names, want)
		}
	}
	if !slices.IsSorted(names) {
		t.Errorf("AdvertisedNames() = %v, want sorted", names)
	}
}

func TestNamesStillIncludesDeprecatedProfile(t *testing.T) {
	if !slices.Contains(agent.Names(), "opencode") {
		t.Errorf("Names() = %v, want the deprecated opencode profile for selection and internal iteration", agent.Names())
	}
}

func TestLookupStillFindsDeprecatedProfile(t *testing.T) {
	if _, ok := agent.Lookup("opencode"); !ok {
		t.Error(`Lookup("opencode") = not-ok, want the deprecated profile selectable`)
	}
}
```

Add the `slices` import if it is not already present.

- [x] **Step 2: Run the tests and confirm they fail**

Run: `go test ./internal/agent -run 'TestAdvertisedNames|TestNamesStill|TestLookupStillFindsDeprecated' -count=1`
Expected: `TestAdvertisedNamesHidesDeprecatedProfiles` fails to compile (`agent.AdvertisedNames` undefined); the other two pass.

- [x] **Step 3: Implement `AdvertisedNames`**

In `internal/agent/agent.go`, below `Names`, add:

```go
// AdvertisedNames returns the canonical names shown in user-facing lists: every
// registered profile except a deprecated one. A deprecated profile stays
// selectable through Lookup and remains in Names for validation and internal
// iteration.
func AdvertisedNames() []string {
	names := make([]string, 0, len(registry))
	for name, a := range registry {
		if _, deprecated := a.(Deprecated); deprecated {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
```

- [x] **Step 4: Switch the user-facing messages to `AdvertisedNames`**

Keep every `slices.Contains(agent.Names(), name)` validation. Change only the two name lists in the error text:

- `internal/runoptions/runoptions.go` (`unknown agent %q: must be one of %s`)
- `cmd/agents-sandbox/commands.go` (`resolveAgent`)
- `cmd/agents-sandbox/commands_config.go` (its `unknown agent` error)

All three call `strings.Join(agent.AdvertisedNames(), ", ")`.

- [x] **Step 5: Write the failing selection tests**

In `internal/runoptions/runoptions_test.go`, follow the `TestBuildUnknownAgent` pattern (`newRunCommand`, set `FlagAgent`, `Build`):

```go
func TestBuildAcceptsDeprecatedProfile(t *testing.T) {
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagAgent, "opencode"); err != nil {
		t.Fatalf("set agent: %v", err)
	}
	var r *viperconfig.Resolver
	opts, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err != nil {
		t.Fatalf("Build with deprecated agent: %v", err)
	}
	if opts.Agent != "opencode" {
		t.Errorf("Agent = %q, want opencode", opts.Agent)
	}
}

func TestBuildUnknownAgentErrorDoesNotAdvertiseDeprecatedProfile(t *testing.T) {
	cmd := newRunCommand()
	if err := cmd.Flags().Set(FlagAgent, "bogus"); err != nil {
		t.Fatalf("set agent: %v", err)
	}
	var r *viperconfig.Resolver
	_, err := Build(r.Config(), cmd, &termiotest.Mock{})
	if err == nil {
		t.Fatal("expected an unknown-agent error")
	}
	for _, token := range strings.Split(err.Error(), ", ") {
		if strings.TrimSpace(token) == "opencode" {
			t.Errorf("error advertises the deprecated profile: %v", err)
		}
	}
}
```

Keep both assertions: the deprecated name resolves, and the error list omits the exact `opencode` token (not `opencode2`).

In `cmd/agents-sandbox/cli_run_shell_test.go`, add or extend a test around the existing unknown-agent case:

```go
func TestResolveAgentAcceptsDeprecatedProfile(t *testing.T) {
	if _, err := resolveAgent("opencode"); err != nil {
		t.Fatalf("resolveAgent(opencode) = %v, want the deprecated profile accepted", err)
	}
	_, err := resolveAgent("bogus")
	if err == nil {
		t.Fatal("expected an unknown-agent error")
	}
	for _, token := range strings.Split(err.Error(), ", ") {
		if strings.TrimSpace(token) == "opencode" {
			t.Errorf("error advertises the deprecated profile: %v", err)
		}
	}
}
```

Adjust the helper names to the test package's existing conventions.

- [x] **Step 6: Run the tests, then the package gates**

Run: `go test ./internal/agent ./internal/runoptions ./cmd/agents-sandbox -count=1`
Expected: PASS.

Run: `make lint` and fix any style findings.

- [x] **Step 7: Commit**

```bash
git add internal/agent/agent.go internal/agent/agent_test.go internal/runoptions/runoptions.go internal/runoptions/runoptions_test.go cmd/agents-sandbox/commands.go cmd/agents-sandbox/commands_config.go cmd/agents-sandbox/cli_run_shell_test.go
git commit -m "fix(agent): hide deprecated profiles from advertised lists"
```

---

### Task 2: Remove the opencode2 pre-GA beta comparator (P1-8)

**Files:**
- Modify: `internal/agent/opencode2_release.go`
- Modify: `internal/agent/opencode2_release_test.go`
- Modify: `internal/agent/opencode2.go`
- Modify: `internal/agent/opencode2_test.go`
- Modify: `internal/sandbox/prepare/upgrade_test.go`

**Interfaces:**
- Removes: `opencode2BetaBuildNumber`, `opencode2BetaPrefix` as a comparison input, and `newerOpenCode2Than`.
- Produces: `opencode2Profile.AcceptsVersion(version string) bool` — false for a v-prefixed or bare `0.0.0-beta-*` string, true otherwise.
- Changes: `opencode2Profile.NewerThan` delegates to `newerVersionThan`.

- [x] **Step 1: Write the failing agent tests**

Replace `TestOpencode2NewerThanBetaBuilds` and `TestOpencode2BetaBuildNumber` in `internal/agent/opencode2_release_test.go` with:

```go
func TestOpencode2AcceptsVersionRejectsPreGABeta(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	acceptor, ok := a.(agent.VersionAcceptor)
	if !ok {
		t.Fatal("opencode2 must implement agent.VersionAcceptor for cached pre-GA versions")
	}
	for _, tc := range []struct {
		version string
		want    bool
	}{
		{version: "2.2.6", want: true},
		{version: "v2.2.6", want: true},
		{version: "0.0.0-beta-18866", want: false},
		{version: "v0.0.0-beta-5", want: false},
		{version: "1.19.6", want: true},
		{version: "", want: true},
	} {
		if got := acceptor.AcceptsVersion(tc.version); got != tc.want {
			t.Errorf("AcceptsVersion(%q) = %v, want %v", tc.version, got, tc.want)
		}
	}
}

func TestOpencode2NewerThanUsesPlainSemver(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	checker, ok := agent.AsUpgradeChecker(a)
	if !ok {
		t.Fatal("opencode2 should implement UpgradeChecker")
	}
	for _, tc := range []struct {
		name string
		a, b string
		want bool
	}{
		{name: "newer release", a: "2.2.7", b: "2.2.6", want: true},
		{name: "older release", a: "2.2.6", b: "2.2.7", want: false},
		{name: "GA newer than beta", a: "2.2.6", b: "0.0.0-beta-18866", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := checker.NewerThan(tc.a, tc.b)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Errorf("NewerThan(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}
```

Delete the duplicate `TestOpencode2NewerThanBetaBuilds` from `internal/agent/opencode2_test.go` (around line 392); keep its `TestOpencode2NewerThanInvalidVersion`.

- [x] **Step 2: Run the tests and confirm they fail**

Run: `go test ./internal/agent -run 'TestOpencode2AcceptsVersion|TestOpencode2NewerThanUsesPlainSemver' -count=1`
Expected: FAIL — `opencode2Profile` has no `AcceptsVersion`, and `NewerThan` still orders beta builds numerically.

- [x] **Step 3: Replace the comparator with the guard**

In `internal/agent/opencode2_release.go`:

- Keep `opencode2UpdateAPIURL` and `latestOpenCode2Version`.
- Delete `opencode2BetaBuildNumber`, `newerOpenCode2Than`, and the `strconv` import. Keep the `opencode2BetaPrefix` constant and add:

```go
// isOpenCode2PreGABeta reports whether version is a pre-GA 0.0.0-beta-<build>
// snapshot. Resolution no longer yields this shape, but a cached latest or a
// project's recorded version can still be one.
func isOpenCode2PreGABeta(version string) bool {
	return strings.HasPrefix(strings.TrimPrefix(version, "v"), opencode2BetaPrefix)
}
```

In `internal/agent/opencode2.go`, replace `NewerThan` with `return newerVersionThan(a, b)`, and add next to it:

```go
// AcceptsVersion rejects a cached pre-GA beta so the upgrade check re-resolves
// it instead of comparing two 0.0.0-beta-<build> values as semver (whose
// prerelease identifiers compare lexically, not numerically).
func (opencode2Profile) AcceptsVersion(version string) bool {
	return !isOpenCode2PreGABeta(version)
}
```

- [x] **Step 4: Write the failing re-resolution test**

In `internal/sandbox/prepare/upgrade_test.go`, mirror `TestResolveBuildVersionRefreshesAnIncompatibleCachedVersion` for opencode2:

```go
// TestResolveBuildVersionRefreshesACachedPreGABeta pins the post-GA repair: a
// cached 0.0.0-beta-<build> latest is re-resolved instead of compared against
// the recorded beta, where plain semver orders the build numbers lexically.
func TestResolveBuildVersionRefreshesACachedPreGABeta(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seedAgentState(t, k, "0.0.0-beta-9999", state.AgentSourceTool)
	if err := seedRootState(state.RootState{Updates: state.Updates{Agents: map[string]state.AgentCheckState{
		"opencode2": {LastChecked: now(), LatestVersion: "0.0.0-beta-10000"},
	}}}); err != nil {
		t.Fatalf("seedRootState: %v", err)
	}

	origLatest := agentLatestVersion
	defer func() { agentLatestVersion = origLatest }()
	agentLatestVersion = func(_ context.Context, _ agent.Agent) (string, error) {
		return "2.2.6", nil
	}

	opts := options.RunOptions{Agent: "opencode2"}
	ui := &termiotest.Mock{IsInteractiveResult: true}

	got, upgraded, _, err := resolveBuildVersion(context.Background(), docker.Get(), k, resolvedOpencode2(t), ui, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "2.2.6" {
		t.Errorf("expected the refreshed 2.2.6 release, got %q", got)
	}
	if !upgraded {
		t.Error("expected the refreshed release to be offered")
	}
	root, err := state.ReadRootState()
	if err != nil {
		t.Fatalf("ReadRootState: %v", err)
	}
	if cached := root.AgentCheck("opencode2").LatestVersion; cached != "2.2.6" {
		t.Errorf("cached latest = %q, want the refresh to replace the beta", cached)
	}
}
```

Add a local `resolvedOpencode2(t)` helper beside `opencodeResolved` in `internal/sandbox/prepare/helpers_test.go`:

```go
func resolvedOpencode2(t *testing.T) agent.Resolved {
	t.Helper()
	a, ok := agent.Lookup("opencode2")
	if !ok {
		t.Fatal("opencode2 agent not registered")
	}
	return agent.Resolve(a)
}
```

- [x] **Step 5: Run the tests and confirm the new re-resolution test passes with the guard**

Run: `go test ./internal/agent ./internal/sandbox/prepare -run 'TestOpencode2|TestResolveBuildVersionRefreshes' -count=1`
Expected: PASS. If the re-resolution test passes **before** Step 3, the test is not exercising the guard; re-check that the seeded `LastChecked` is `now()` (not due) and the cached value is a beta.

- [x] **Step 6: Commit**

```bash
git add internal/agent/opencode2.go internal/agent/opencode2_release.go internal/agent/opencode2_release_test.go internal/agent/opencode2_test.go internal/sandbox/prepare/upgrade_test.go internal/sandbox/prepare/helpers_test.go
git commit -m "refactor(agent): drop the opencode2 pre-GA beta version comparator"
```

---

### Task 3: Deprecate `allow_any_host_dangerous` (P1-9)

**Implemented on its own branch** (`chore/1042-allow-any-host-deprecation`); not part of this branch's changes.

**Files:**
- Modify: `internal/sandbox/envsecret/secrets.go`
- Modify: `internal/sandbox/envsecret/secrets_test.go`
- Modify: `docs/configuration/secrets.md`
- Modify: `docs/deprecations.md`
- Modify: `.operator-shared/specs/conventions/deprecation-policy.md`
- Add: `changelog.d/<PR-number>.deprecated.md`

**Interfaces:**
- Changes: `BuildSecretsFromSpecs` warns once per spec whose `AllowAnyHostDangerous` is true; the returned `[]msb.SecretEntry` and every host/placeholder rule are unchanged.
- Produces: a register row in both the spec and the docs page: deprecated form `allow_any_host_dangerous` secret field, replacement "list `host`/`hosts` explicitly (`config harden` rewrites it)", eligible removal `0.10.0`.

- [x] **Step 1: Write the failing warning tests**

In `internal/sandbox/envsecret/secrets_test.go`, add:

```go
func TestBuildSecretsFromSpecsWarnsOnDangerousFlag(t *testing.T) {
	var ui termiotest.Mock
	secrets := BuildSecretsFromSpecs(map[string]SecretSpec{
		"DANGER": {Value: "v", AllowAnyHostDangerous: true},
	}, nil, &ui)
	if len(secrets) != 1 {
		t.Fatalf("expected the dangerous secret to stay provisioned, got %d", len(secrets))
	}
	warnings := strings.Join(ui.WarnCalls, "\n")
	for _, want := range []string{"DANGER", "allow_any_host_dangerous", "deprecated", "0.10.0"} {
		if !strings.Contains(warnings, want) {
			t.Errorf("warning %q missing %q", warnings, want)
		}
	}
}

func TestBuildSecretsFromSpecsWarnsOncePerDangerousSecret(t *testing.T) {
	var ui termiotest.Mock
	BuildSecretsFromSpecs(map[string]SecretSpec{
		"ONE":   {Value: "v", AllowAnyHostDangerous: true},
		"TWO":   {Value: "v", AllowAnyHostDangerous: true},
		"THREE": {Value: "v", Hosts: []string{"api.example"}},
	}, nil, &ui)
	if got := strings.Count(strings.Join(ui.WarnCalls, "\n"), "allow_any_host_dangerous"); got != 2 {
		t.Errorf("warnings = %d, want one per dangerous secret (2)", got)
	}
}

func TestBuildSecretsFromSpecsNoWarningWithoutDangerousFlag(t *testing.T) {
	var ui termiotest.Mock
	BuildSecretsFromSpecs(map[string]SecretSpec{
		"SAFE": {Value: "v", Hosts: []string{"api.example"}},
	}, nil, &ui)
	if len(ui.WarnCalls) != 0 {
		t.Errorf("WarnCalls = %v, want none", ui.WarnCalls)
	}
}
```

Use the existing `termiotest` import and `testUI` conventions in the file; if the file uses `testutil`/`termiotest.Mock` already, reuse the local name.

- [x] **Step 2: Run the tests and confirm they fail**

Run: `go test ./internal/sandbox/envsecret -run 'TestBuildSecretsFromSpecs.*Dangerous|TestBuildSecretsFromSpecsNoWarning' -count=1`
Expected: FAIL — no warning is emitted.

- [x] **Step 3: Emit the warning**

In `BuildSecretsFromSpecs`, inside the `for _, envVar := range envVars` loop, before the drop check:

```go
if spec.AllowAnyHostDangerous {
	ui.Warnf(
		"Secret '%s' sets allow_any_host_dangerous, deprecated and eligible for removal in 0.10.0; list its host or hosts explicitly ('agents-sandbox config harden' rewrites it).",
		envVar,
	)
}
```

Leave the `len(hosts) == 0 → "*"` branch and the `placeholderHostsFor` behavior untouched.

- [x] **Step 4: Run the tests**

Run: `go test ./internal/sandbox/envsecret -count=1`
Expected: PASS, including the existing `TestBuildSecretsFromSpecsAllowAnyHostDangerous*` behavior tests.

- [x] **Step 5: Record the deprecation**

Add to the register in `.operator-shared/specs/conventions/deprecation-policy.md` (below the opencode v1 row):

```markdown
| `allow_any_host_dangerous` secret field | list `host`/`hosts` explicitly (`config harden` rewrites it) | 0.10.0 |
```

Add the same row to `docs/deprecations.md`'s table. In `docs/configuration/secrets.md`, add a note after the YAML field paragraph:

```markdown
> **Deprecated:** `allow_any_host_dangerous` still works but is deprecated and eligible for removal in 0.10.0. List the
> hosts explicitly with `host`/`hosts`; `agents-sandbox config harden` rewrites a dangerous secret to its declared hosts.
```

Add `changelog.d/<PR-number>.deprecated.md`:

```markdown
The `allow_any_host_dangerous` secret field is deprecated and eligible for removal in 0.10.0. It still provisions a
secret for every host. List the hosts explicitly with `host`/`hosts`; `agents-sandbox config harden` rewrites a
dangerous secret to its declared hosts.
```

- [x] **Step 6: Commit**

```bash
git add internal/sandbox/envsecret/secrets.go internal/sandbox/envsecret/secrets_test.go docs/configuration/secrets.md docs/deprecations.md .operator-shared/specs/conventions/deprecation-policy.md changelog.d
git commit -m "feat(secrets): deprecate allow_any_host_dangerous"
```

---

### Task 4: Changelog, tracker, brain, and the full gate

**Files:**
- Add: `changelog.d/1053.changed.md` (P1-8); P1-10 needs no fragment because #1050 ships `changelog.d/1050.changed.md`
- Modify: `.operator-shared/catalog.md`
- Modify: issue #1042 (Decisions table only)

- [x] **Step 1: Add the P1-8 changelog fragment**

P1-8 (`changed`, PR #1053):

```markdown
Removed the opencode2 pre-GA beta version comparison. A cached `0.0.0-beta-<build>` latest is now re-resolved instead
of compared numerically, and a freshly fetched one is ignored (no upgrade offered, retried next run), so upgrades from
state recorded before opencode 2's GA still work (#1042).
```

- [x] **Step 2: Add the plan to the brain catalog**

In `.operator-shared/catalog.md`, under `### \`plans/\``, after the last entry, add:

```markdown
- `plans/2026-12-06-agent-deprecations.md`
  - Description: TDD plan for #1042 P1-8, P1-9, P1-10: P1-10 shipped in #1050 (advertised lists hide deprecated profiles); P1-8 removed the opencode2 pre-GA beta comparator behind an `AcceptsVersion` guard; P1-9 deprecates `allow_any_host_dangerous` (removal 0.10.0); P1-6 (opencode v1 removal) is deferred to a removal-time plan.
  - Read If: Executing or resuming the remaining #1042 agent-deprecation work, or planning the later opencode v1 removal.
```

- [x] **Step 3: Update the tracker decisions**

Edit #1042's Decisions table (via `gh issue edit`):

- P1-8: `done` once merged, with the PR number in Split-off; until then `accept`.
- P1-9: `accept — deprecation only; removal 0.10.0`.
- P1-10: `accept — folded into the P1-8/P1-10 PR` (the deprecation-completion fix).
- P1-6: `defer — deprecation shipped in 0.8.0; removal plan written when removing`.

Do not tick the P1-6 checklist item; the profile remains.

- [x] **Step 4: Run the full gate**

Run: `make check`
Expected: all targets PASS, including `docs`, `brain-check`, and the changed-target selection. If formatting fails, run `make fmt` and re-run.

- [x] **Step 5: Verify the behavior end to end**

Run:

```bash
go run ./cmd/agents-sandbox --dry-run --agent opencode
go run ./cmd/agents-sandbox --dry-run --agent bogus
```

Expected: the first resolves the deprecated profile and previews; the second fails with an `unknown agent` message that names `opencode2` but not the exact `opencode` token.

- [x] **Step 6: Commit and open the PRs**

Commit the changelog/brain/tracker edits, then open two PRs: Task 1+2 together (agent package + prepare test) and Task 3 separately (secrets deprecation). Both reference #1042 and name the item(s) they complete.

---

## Deferred: the opencode v1 removal (P1-6)

Not planned here. It becomes eligible only after 0.8.0 ships commit `35689b34`. When it is written, the extra work beyond deleting `internal/agent/opencode.go`, `opencode_release.go`, the v1 tests, and the v1 msb journey adapter is:

- move `sessionParent`, `sessionRefs`, `sessionErrorEvent`, and the v2 session-list parse into the opencode2 side;
- delete the `ConfigDirAliaser` capability and opencode2's legacy `~/.config/agents-sandbox/opencode` fallback, with register/changelog removal entries;
- add a retired-name resolver for `stop`/`kill` and the vm state operations so an existing v1 VM stays addressable while `run`/`config`/`build`/`copy` reject the name;
- remove the v1-only docs rows and examples, keeping every shared guest `~/.config/opencode` mention.
