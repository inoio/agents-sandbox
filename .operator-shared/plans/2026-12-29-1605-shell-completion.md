---
description: 'TDD plan for #1605: Cobra-native argument and flag value completion in cmd/agents-sandbox.'
read_if: 'Executing #1605 shell completion work: completion.go, preflight isolation in buildRootCmd, dynamic value completers, or completion tests.'
---

# Shell completion implementation plan (#1605)

> **For agentic workers:** REQUIRED SUB-SKILL: Use `superpowers:subagent-driven-development` or
> `superpowers:executing-plans` to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Complete argument and flag values in the existing Cobra CLI using native completion hooks.

**Architecture:** One new `completion.go` in `cmd/agents-sandbox` registers completion functions over the built Cobra tree,
so root-implied `run`, `sandbox` aliases, and duplicated builders all get the same completer. The root preflight
short-circuits completion invocations. Dynamic completers reuse the existing agent registry and sandbox/volume/image/
prune listing APIs, returning no candidates on failure.

**Tech Stack:** Go, `github.com/spf13/cobra` v1.10.2, existing `internal/agent`, `internal/sandbox/{vm,volume,image,pruning}`.

**Spec:** `.operator-shared/specs/cli/shell-completion.md`

## Global Constraints

- Additive only: no change to command behavior, flag parsing, defaults, or validation.
- Completion callbacks are read-only, fast, and side-effect-free: no state mutation, network call, runtime provisioning,
  image build/cache refresh, prompt, or warning.
- Non-path value completers return `cobra.ShellCompDirectiveNoFileComp`; path completers use the directory/default
  directives from the spec.
- Completion entry points bypass root preflight: no identity resolution, trust gate, resolver, runtime prep, or cache
  refresh.
- Carapace is not added; no new dependency.
- Tests use existing doubles: `termiotest.NewTestMock`, `configpathstest.WithMockConfigPaths`, and
  `msbtest.WithMsbMock`.

## Review Focus

- Inherited persistent `--log-level` completes on nested commands (`run --log-level`, `sandbox run --log-level`).
- Comma-separated/repeated `--network` values exclude already-selected tokens and preserve the prefix.
- A backing listing failure during dynamic completion yields no candidates, no warning, and a successful command.
- A variadic positional already given (`volume remove v1 <TAB>`) is not suggested again.
- `copy` with a `vm:` first operand completes the second operand as a host path; a guest operand never suggests host
  files.

---

### Task 1: Completion plumbing, preflight isolation, enum flags

**Files:**
- Create: `cmd/agents-sandbox/completion.go`
- Create: `cmd/agents-sandbox/completion_test.go`
- Modify: `cmd/agents-sandbox/commands.go` (`buildRootCmd`)

**Interfaces:**
- Consumes: existing `buildRootCmd`, `cmdCompletion`, `flagFormat`, `flagNetwork`, `flagNotify`, `flagChannel`,
  `pFlagLogLevel`.
- Produces:
  - `func isCompletionCommand(cmd *cobra.Command) bool`
  - `func registerCompletionFunctions(rootCmd *cobra.Command)`
  - `func commandPath(cmd *cobra.Command) string` — command path without the root name, e.g. `"sandbox run"`.
  - `func completeFixed(values ...string) cobra.CompletionFunc`
  - `func completeCommaSeparatedFlag(flagName string, values []string) cobra.CompletionFunc`
  - test helpers in `completion_test.go`: `completionUI(t) *termiotest.Mock`, `runCompletion(t, args ...string)
    ([]string, cobra.ShellCompDirective)`, `assertCompletions(t, got []string, want ...string)`.

- [ ] **Step 1: Write the failing tests**

Create `cmd/agents-sandbox/completion_test.go` with the helpers:

- `runCompletion` builds `buildRootCmd(ui)`, sets args to
  `append([]string{cobra.ShellCompRequestCmd}, args...)`, calls `Execute()`, and parses `ui.StdOutBuffer`: every line
  except the last is a candidate; the last line is `:<int>` parsed into `cobra.ShellCompDirective`.
- `completionUI(t)` calls `configpathstest.WithMockConfigPaths(t)` once, returns a fresh `termiotest.NewTestMock(t)`
  pointer.
- `assertCompletions` compares sorted copies of got and want.

Add tests:

- `TestCompletionPreflightIsolation`:
  - subtest `__complete works outside a git checkout`: `t.Chdir(t.TempDir())`; stub `prepareMSBRuntime` to call
    `t.Fatal`; run `runCompletion(t, "--log-level", "")`; assert no error, candidates equal `error`, `warning`, `info`,
    `verbose`, directive `cobra.ShellCompDirectiveNoFileComp`, and `ui.WarnCalls` is empty.
  - subtests `completion bash` and `completion zsh`: same non-git cwd and stub; build root, set args
    `[]string{"completion", shell}`, `Execute()` must succeed, stdout must contain `cobra.ShellCompRequestCmd`, and
    `ui.WarnCalls` must be empty.
- `TestCompletionEnumFlags` table asserting candidates and `NoFileComp`:
  - `[]string{"--log-level", ""}` → `error`, `warning`, `info`, `verbose`;
  - `[]string{"run", "--log-level", ""}` and `[]string{"sandbox", "run", "--log-level", ""}` → same;
  - `[]string{"list", "--format", ""}` → `json`;
  - `[]string{"run", "--network", ""}` → `public`, `private`, `host`, `none`;
  - `[]string{"run", "--network", "public,pr"}` → `public,private`;
  - `[]string{"run", "--network", "public", "--network", ""}` → `private`, `host`, `none`;
  - `[]string{"run", "--notify", ""}` → `on`, `off`, `desktop`, `audio`;
  - `[]string{"upgrade", "--channel", ""}` → `stable`, `canary`.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./cmd/agents-sandbox -run 'TestCompletion(PreflightIsolation|EnumFlags)' -v`
Expected: FAIL — completion preflight errors in the non-git directory and enum completions are empty.

- [ ] **Step 3: Implement the completion foundation**

In `completion.go`:

- `isCompletionCommand` walks `cmd` and its parents and returns true when any command name is `cmdCompletion`,
  `cobra.ShellCompRequestCmd`, or `cobra.ShellCompNoDescRequestCmd`.
- `commandPath` joins `Name()` of `cmd` and its ancestors, excluding the root command.
- `registerCompletionFunctions` recursively visits `rootCmd` and every child; for each command it registers local flags
  with a helper that only registers when `cmd.LocalFlags().Lookup(name) != nil` (so inherited persistent flags are not
  registered twice). Register:
  - `pFlagLogLevel` → `completeFixed("error", "warning", "info", "verbose")`
  - `flagFormat` → `completeFixed("json")`
  - `flagNetwork` → `completeCommaSeparatedFlag(flagNetwork, []string{"public", "private", "host", "none"})`
  - `flagNotify` → `completeFixed("on", "off", "desktop", "audio")`
  - `flagChannel` → `completeFixed("stable", "canary")`
- `completeFixed` filters `values` by `strings.HasPrefix(value, toComplete)` and returns `NoFileComp`.
- `completeCommaSeparatedFlag`: split `toComplete` on the last comma; gather already-selected values from
  `cmd.Flags().GetStringSlice(flagName)` plus the tokens before the last comma; return `priorPrefix + value` for values
  not already selected whose prefix matches the partial last token; return `NoFileComp`.

In `commands.go`:

- At the start of `rootCmd.PersistentPreRunE`, return `nil` when `isCompletionCommand(cmd)`.
- Call `registerCompletionFunctions(rootCmd)` after the `rootCmd.AddCommand(...)` block and before `rootCmd.SetOut`.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test -tags microsandbox_ffi_path ./cmd/agents-sandbox -run 'TestCompletion(PreflightIsolation|EnumFlags)' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/agents-sandbox/completion.go cmd/agents-sandbox/completion_test.go cmd/agents-sandbox/commands.go
git commit -m "feat(cli): add completion plumbing and enum completers"
```

---

### Task 2: Agent profile completion

**Files:**
- Modify: `internal/agent/removed.go`
- Modify: `internal/agent/removed_test.go`
- Modify: `cmd/agents-sandbox/completion.go`
- Modify: `cmd/agents-sandbox/completion_test.go`

**Interfaces:**
- Consumes: `agent.Names()`, `agent.RemovedProfileFor`, `agent.ResolveLifecycleName`; Task 1's
  `registerCompletionFunctions`, `commandPath`, `runCompletion`, `assertCompletions`.
- Produces:
  - `func LifecycleNames() []string` in package `agent` — sorted union of `Names()` and removed profile names.
  - `func completeAgentProfiles(cmd *cobra.Command, args []string, toComplete string) ([]string,
    cobra.ShellCompDirective)`
  - `func completeLifecycleAgentProfiles(cmd *cobra.Command, args []string, toComplete string) ([]string,
    cobra.ShellCompDirective)`

- [ ] **Step 1: Write the failing tests**

In `internal/agent/removed_test.go`, add `TestLifecycleNames`: result is sorted, contains every name from
`agent.Names()`, contains `"opencode"` (the current removed profile), and has no duplicates.

In `completion_test.go`, add `TestCompletionAgentProfiles` table:
- every `--agent` call site completes `agent.Names()`: `run`, root-implied `run` (`--agent ""` as root root-level
  args), `sandbox run`, `shell`, `sandbox shell`, `build`, `image build`, `build dockerfile`, `image build dockerfile`,
  `config agent`, `config provision`, `config learn`, `volume migrate`, `volume reset`, `volume edit`, `copy`,
  `sandbox copy`;
- `stop`, `sandbox stop`, `kill`, `sandbox kill` complete `agent.LifecycleNames()` (includes removed `opencode`);
- positional `[]string{"config", "agent", ""}` and `[]string{"config", "provision", ""}` complete `agent.Names()`.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./internal/agent ./cmd/agents-sandbox -run 'Test(LifecycleNames|CompletionAgentProfiles)' -v`
Expected: FAIL — `LifecycleNames` is undefined and `--agent` completions are empty.

- [ ] **Step 3: Implement**

- In `internal/agent/removed.go`, add `LifecycleNames()`: copy `Names()`, append each `removedProfiles` key not already
  present, sort, return.
- In `completion.go`:
  - `completeAgentProfiles` returns sorted `agent.Names()` filtered by `toComplete` and excluding names in `args`, with
    `NoFileComp`.
  - `completeLifecycleAgentProfiles` does the same with `agent.LifecycleNames()`.
  - In the tree walk, when `cmd.LocalFlags().Lookup(flagAgent) != nil`, register `completeLifecycleAgentProfiles` if
    `cmd.Name()` is `cmdStop` or `cmdKill`, else `completeAgentProfiles`.
  - Set `cmd.ValidArgsFunction = completeAgentProfiles` for `commandPath(cmd)` `"config agent"` and
    `"config provision"`.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test -tags microsandbox_ffi_path ./internal/agent ./cmd/agents-sandbox -run 'Test(LifecycleNames|CompletionAgentProfiles)' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/agent/removed.go internal/agent/removed_test.go cmd/agents-sandbox/completion.go cmd/agents-sandbox/completion_test.go
git commit -m "feat(cli): complete agent profile names"
```

---

### Task 3: Sandbox, volume, and image name completion

**Files:**
- Modify: `cmd/agents-sandbox/completion.go`
- Modify: `cmd/agents-sandbox/completion_test.go`

**Interfaces:**
- Consumes: `sandbox.ListSandboxes` (`internal/sandbox/vm`), `volume.ListVolumes`, `image.ListImages`, `msbtest`;
  Task 1's registration/walk and test helpers.
- Produces:
  - `func completionContext(cmd *cobra.Command) context.Context`
  - `func completeSandboxNames(cmd *cobra.Command, args []string, toComplete string) ([]string,
    cobra.ShellCompDirective)`
  - `func completeVolumeNames(...)`, `func completeImageRefs(...)` with the same signature.

- [ ] **Step 1: Write the failing tests**

In `completion_test.go`, add `TestCompletionDynamicObjectNames`:
- Setup: `msbtest.WithMsbMock(t, mock)` with one project sandbox (`mkStoppedVM(purgeTestSlug)`), one valid home volume
  (`homeVol(homeVolumeNameFor(purgeTestSlug))`), and one runner image (`msbImg(purgeTestSlug+":"+purgeTestAgent+"-latest")`).
- Assert candidates and `NoFileComp`:
  - `sandbox inspect <TAB>`, `sandbox remove <TAB>`, `sandbox compact <TAB>` → sandbox name;
  - `volume inspect <TAB>`, `volume migrate <TAB>`, `volume reset <TAB>`, `volume edit <TAB>` → volume name;
  - `image inspect <TAB>`, `image remove <TAB>` → image reference.
- Assert variadic dedupe: `volume remove <volume-name> <TAB>` and `image remove <image-ref> <TAB>` do not return the
  already-typed value.
- Add `TestCompletionListingFailureIsBestEffort`: mock `ListSandboxesErr`/`ListVolumesErr`/`ListImagesErr` set to
  `errors.New("boom")`; run the matching completions; assert empty candidates, `NoFileComp`, no Execute error, and
  `ui.WarnCalls` empty.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./cmd/agents-sandbox -run 'TestCompletion(DynamicObjectNames|ListingFailureIsBestEffort)' -v`
Expected: FAIL — no candidates for the positional arguments.

- [ ] **Step 3: Implement**

- Add `completionContext`: return `cmd.Context()` unless nil, else `context.Background()`.
- Implement each completer by calling its existing listing API with `completionContext(cmd)`; on error return
  `nil, cobra.ShellCompDirectiveNoFileComp`; otherwise collect names, filter by `toComplete`, exclude values already in
  `args`, and return `NoFileComp`.
  - `completeSandboxNames` calls `sandbox.ListSandboxes(ctx, sandbox.ListOption{})` and uses `Info.Name`; the default
    listing hides task sandboxes like `list` does.
  - `completeVolumeNames` uses `VolumeInfo.Name`.
  - `completeImageRefs` uses `Info.Reference`.
- In the tree walk, set `ValidArgsFunction` by `commandPath(cmd)`:
  - `"sandbox inspect"`, `"sandbox remove"`, `"sandbox compact"` → `completeSandboxNames`;
  - `"volume inspect"`, `"volume remove"`, `"volume migrate"`, `"volume reset"`, `"volume edit"` → `completeVolumeNames`;
  - `"image inspect"`, `"image remove"` → `completeImageRefs`.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test -tags microsandbox_ffi_path ./cmd/agents-sandbox -run 'TestCompletion(DynamicObjectNames|ListingFailureIsBestEffort)' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/agents-sandbox/completion.go cmd/agents-sandbox/completion_test.go
git commit -m "feat(cli): complete sandbox, volume, and image names"
```

---

### Task 4: Project target completion

**Files:**
- Modify: `cmd/agents-sandbox/completion.go`
- Modify: `cmd/agents-sandbox/completion_test.go`

**Interfaces:**
- Consumes: `pruning.EnumerateCandidates`, `state.Key`, `naming.Prefix` format `slug` / `slug-agent`; Task 3's
  `completionContext`, `completeSandboxNames`.
- Produces:
  - `func completeProjectTargets(cmd *cobra.Command, args []string, toComplete string) ([]string,
    cobra.ShellCompDirective)`
  - `func completePruneTarget(...)` — returns project targets only when `--purge` is set, else nil/`NoFileComp`.
  - `func completeSandboxRemoveArg(...)` — project targets with `--purge`, else sandbox names.

- [ ] **Step 1: Write the failing tests**

In `completion_test.go`, add `TestCompletionProjectTargets`:
- With `configpathstest.WithMockConfigPaths(t)`, seed `seedHomeState(state.Key{Slug: purgeTestSlug, Agent:
  purgeTestAgent}, state.HomeState{HomeVolume: homeVolumeNameFor(purgeTestSlug)})` and an empty msb mock.
- Assert candidates contain `purgeTestSlug` and `purgeTestSlug+"-"+purgeTestAgent` for:
  - `[]string{"prune", "--purge="}` (flag-value form, routed to the `--purge` flag completer);
  - `[]string{"prune", "--purge", ""}` (positional target; `--purge` has `NoOptDefVal`, so space form is positional);
  - `[]string{"sandbox", "remove", "--purge", ""}`.
- Assert `[]string{"prune", ""}` without `--purge` returns no candidates (`NoFileComp`).
- Assert `[]string{"sandbox", "remove", ""}` still returns sandbox names (Task 3 behavior).
- Assert a `ListSandboxesErr` mock makes `[]string{"prune", "--purge="}` return no candidates and no warnings/errors.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./cmd/agents-sandbox -run TestCompletionProjectTargets -v`
Expected: FAIL — project target completions are empty.

- [ ] **Step 3: Implement**

- `completeProjectTargets` calls `pruning.EnumerateCandidates(completionContext(cmd), 0)`; on error return
  `nil, cobra.ShellCompDirectiveNoFileComp`. Collect each `Candidate.Slug` and `Slug+"-"+key.Agent` for non-empty
  `Keys[i].Agent`; dedupe, filter by `toComplete`, exclude values in `args`, return `NoFileComp`.
- `completePruneTarget`: if `cmd.Flags().Changed(flagPurge)` is false return `nil, NoFileComp`; else delegate to
  `completeProjectTargets`.
- `completeSandboxRemoveArg`: if `cmd.Flags().GetBool(flagPurge)` is true delegate to `completeProjectTargets`; else
  delegate to `completeSandboxNames`.
- In the walk:
  - `commandPath(cmd) == "prune"` → register local flag `flagPurge` with `completeProjectTargets` and set
    `ValidArgsFunction = completePruneTarget`;
  - `commandPath(cmd) == "sandbox remove"` → set `ValidArgsFunction = completeSandboxRemoveArg` (replaces the Task 3
    assignment).

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test -tags microsandbox_ffi_path ./cmd/agents-sandbox -run TestCompletionProjectTargets -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/agents-sandbox/completion.go cmd/agents-sandbox/completion_test.go
git commit -m "feat(cli): complete purge project targets"
```

---

### Task 5: Path value completion

**Files:**
- Modify: `cmd/agents-sandbox/completion.go`
- Modify: `cmd/agents-sandbox/completion_test.go`

**Interfaces:**
- Consumes: `flagTarget`, `flagDisk`, `copyVMOperandPrefix` (`copy_cli.go`), Task 1's helpers.
- Produces:
  - `func completeDirectoryValue(...) ([]string, cobra.ShellCompDirective)` returning nil with
    `cobra.ShellCompDirectiveFilterDirs`.
  - `func completeCopyOperand(cmd *cobra.Command, args []string, toComplete string) ([]string,
    cobra.ShellCompDirective)`.
  - `func completeCompactDisk(...) ([]string, cobra.ShellCompDirective)` returning `[]string{"/"}` with `NoFileComp`.

- [ ] **Step 1: Write the failing tests**

Add `TestCompletionPathValues`:
- `config provision --target <TAB>` → no candidates, directive `cobra.ShellCompDirectiveFilterDirs`.
- `copy <TAB>` → no candidates, directive `cobra.ShellCompDirectiveDefault` (host file completion).
- `copy existing-host-path <TAB>` → no candidates, directive `NoFileComp` (second operand must be `vm:`).
- `copy vm:/inside/sandbox <TAB>` → no candidates, directive `ShellCompDirectiveDefault` (second operand is host path).
- `copy vm: <TAB>` → no candidates, directive `NoFileComp`.
- `sandbox compact --disk <TAB>` → candidates `"/"`, directive `NoFileComp`.
- Add `sandbox copy` cases matching `copy`.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test -tags microsandbox_ffi_path ./cmd/agents-sandbox -run TestCompletionPathValues -v`
Expected: FAIL — path completions return default directives/empty results.

- [ ] **Step 3: Implement**

- Register on `commandPath(cmd) == "config provision"`: local flag `flagTarget` → `completeDirectoryValue`.
- Register on `commandPath(cmd) == "copy"` and `"sandbox copy"`: `ValidArgsFunction = completeCopyOperand`.
  - If `toComplete` starts with `copyVMOperandPrefix`, return `nil, NoFileComp`.
  - For the first operand (`len(args) == 0`), return `nil, ShellCompDirectiveDefault`.
  - For the second operand: if `strings.HasPrefix(args[0], copyVMOperandPrefix)` return
    `nil, ShellCompDirectiveDefault`; otherwise return `nil, ShellCompDirectiveNoFileComp`.
- Register on `commandPath(cmd) == "sandbox compact"`: local flag `flagDisk` → `completeCompactDisk` (returns `/`,
  `NoFileComp`).

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test -tags microsandbox_ffi_path ./cmd/agents-sandbox -run TestCompletionPathValues -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/agents-sandbox/completion.go cmd/agents-sandbox/completion_test.go
git commit -m "feat(cli): complete path-valued flags and operands"
```

---

### Task 6: Documentation, changelog, and full verification

**Files:**
- Modify: `docs/commands.md` (`### completion`)
- Create: `changelog.d/<PR-number>.added.md`

**Interfaces:**
- Consumes: all prior tasks' behavior; `./scripts/devtool.sh new-changelog-fragment`.
- Produces: user-facing documentation of dynamic value completion and the changelog fragment.

- [ ] **Step 1: Update the completion documentation**

Under `### completion` in `docs/commands.md`, after the existing console block, add: completion scripts also complete
argument and flag values — agent profiles, sandbox/volume/image names, project targets, enumerated flags, and path
values — and note that completion works from any directory without running project preflight.

- [ ] **Step 2: Run the full gate**

Run: `make check`
Expected: all targets PASS (formatting, lint, tests, doc gates, brain check). Run `make fmt` first if formatting is
reported.

- [ ] **Step 3: Add the changelog fragment**

After the PR exists, run:
`./scripts/devtool.sh new-changelog-fragment added "Add shell completion for command arguments and flag values" <PR-number>`
Then commit the fragment with the docs change.

- [ ] **Step 4: Commit**

```bash
git add docs/commands.md changelog.d/<PR-number>.added.md
git commit -m "docs(cli): document dynamic shell completion"
```

- [ ] **Step 5: Verify the branch gate**

Run: `make changelog-presence MODE=branch`
Expected: PASS with the PR-number fragment.
