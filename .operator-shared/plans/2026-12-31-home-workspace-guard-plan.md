# Sensitive Workspace Bind Guard Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Confirm interactively before `run`/`shell` binds a sensitive host directory at `/workspace`, with an
`ask | allow | deny` config key and a shared-git-dir check.

**Architecture:** A new leaf `internal/workspaceguard` package assesses `git.Identity` against protected host paths
and drives the confirmation/policy. `cmd/agents-sandbox` calls it in the root preflight after config resolution,
before runtime preparation. Config/validation live in `internal/viperconfig`.

**Tech Stack:** Go 1.27, Cobra, Viper, existing `termio` role interfaces and `configpaths` test seam.

**Spec:** [2026-12-31-home-workspace-guard.md](2026-12-31-home-workspace-guard.md)

## Global Constraints

- Default policy `ask`; interactive confirmation defaults to no; `--yes` and config `yes: true` never approve it.
- Non-interactive `ask` refuses; `--dry-run` only warns; `--dry-run-vm` obeys the policy.
- Config key `workspace.on-sensitive-bind`, values `ask | allow | deny`, env
  `AGENTS_SANDBOX_WORKSPACE_ON_SENSITIVE_BIND`, no CLI flag.
- All comparisons use resolved absolute paths; symlinks on both sides match.
- No content scanning, no recursive socket scan, no mount-point detection, Linux/macOS only.
- Run `make fmt` after batch edits; use `make test PKGS='<pkg>'` for scoped tests.

## Review Focus

- `--yes` / `yes: true` must not approve the prompt; only explicit `workspace.on-sensitive-bind: allow` proceeds
  non-interactively (Task 4).
- `--dry-run` must warn and continue without prompting or refusing, even when policy is `deny` (Task 3/4).
- Symlinked paths, relative env values, and nonexistent socket paths must match or safely not match (Task 2).
- `UserHomeDir` failure must omit only home-derived entries, keeping XDG/launcher/env checks (Task 2).
- Remembering `allow` must refuse a project config owner and an env override, and never rewrite a project file
  (Task 3).

---

### Task 1: Config key `workspace.on-sensitive-bind`

**Files:**
- Modify: `internal/viperconfig/config.go`, `internal/viperconfig/validate.go`, `internal/viperconfig/accessors.go`
- Test: `internal/viperconfig/validate_test.go`, `internal/viperconfig/config_test.go`, `internal/viperconfig/configkeys_test.go`

**Interfaces:**
- Produces:
  - `const KeyWorkspaceOnSensitiveBind = "workspace.on-sensitive-bind"`
  - `type WorkspaceConfig struct { OnSensitiveBind string `mapstructure:"on-sensitive-bind"` }`
  - `Config.Workspace WorkspaceConfig` (`mapstructure:"workspace"`)
  - `func (r *Resolver) WorkspaceOnSensitiveBind() string` returning `"ask"` for nil/empty, else the value.

- [ ] **Step 1: Write failing config/validation tests**

Add to `validate_test.go`:

```go
func TestValidateWorkspaceOnSensitiveBind(t *testing.T) {
	for _, value := range []string{"ask", "allow", "deny"} {
		v := viper.New()
		v.Set(KeyWorkspaceOnSensitiveBind, value)
		if err := validate(v); err != nil {
			t.Errorf("validate %s=%q: %v", KeyWorkspaceOnSensitiveBind, value, err)
		}
	}
	v := viper.New()
	v.Set(KeyWorkspaceOnSensitiveBind, "sometimes")
	err := validate(v)
	if err == nil || !strings.Contains(err.Error(), KeyWorkspaceOnSensitiveBind) {
		t.Fatalf("validate invalid value = %v, want error naming %s", err, KeyWorkspaceOnSensitiveBind)
	}
}
```

Add to `config_test.go` (using the existing mock-config helper pattern):

```go
func TestConfigWorkspaceOnSensitiveBindFromEnvAndFile(t *testing.T) {
	// User config file sets allow; AGENTS_SANDBOX_WORKSPACE_ON_SENSITIVE_BIND=deny wins.
	// Assert r.Config().Workspace.OnSensitiveBind == "deny".
}
func TestResolverWorkspaceOnSensitiveBindDefaultsToAsk(t *testing.T) {
	// nil resolver and empty config both return "ask".
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `make test PKGS='./internal/viperconfig'`
Expected: compile failure (key/type/accessor missing).

- [ ] **Step 3: Implement config, validation, and accessor**

Add the constant, struct, and field in `config.go`; add `validateWorkspace` to the check list in
`validateWithRemovedKeyCheck` (values `ask`, `allow`, `deny`, error naming the key like `validateImageRebuild`); add
the accessor in `accessors.go`. Confirm `TestEnvKeysCoverEveryEnvironmentVariable` still passes automatically because
keys derive from struct tags; update any golden key list if the test pins one.

- [ ] **Step 4: Run tests to verify they pass**

Run: `make test PKGS='./internal/viperconfig'`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/viperconfig
git commit -m "add workspace.on-sensitive-bind config key"
```

---

### Task 2: Pure sensitive-path assessment

**Files:**
- Create: `internal/workspaceguard/assess.go`, `internal/workspaceguard/assess_test.go`
- Modify: `internal/git/workspace.go`, `internal/git/workspace_test.go`

**Interfaces:**
- Produces:
  - `type Relation int` with `BroadRoot`, `SensitiveDirectory`, `SensitiveFile`
  - `type Finding struct { Path, Reason string }`
  - `type Assessment struct { BindRoot, SharedGitDir string; Findings []Finding }`
  - `func (a Assessment) Sensitive() bool`
  - `func Assess(identity git.Identity, paths configpaths.ConfigPaths, env func(string) string) Assessment`
  - `func git.HasCheckoutChild(dir string) bool`

- [ ] **Step 1: Write failing assessment tests**

Add table-driven `TestAssess` with cases covering every relation:

```go
// home broad root: BindRoot == home -> finding; BindRoot == home/project -> none.
// bind root ancestor of home (/home, /) -> finding; /tmp/project -> no temp finding.
// launcher dirs: BindRoot == UserConfigDir, BindRoot == parent(UserConfigDir), BindRoot inside UserDataDir -> findings.
// credential dirs: BindRoot == home/.ssh, BindRoot inside home/.kube -> finding.
// env files: KUBECONFIG with two files, one under BindRoot -> finding; non-unix DOCKER_HOST ignored;
//   unix:///run/sock with BindRoot == /run -> finding; SSH_AUTH_SOCK in /tmp/ssh-x/agent with BindRoot /tmp -> temp finding,
//   with BindRoot /tmp/ssh-x -> socket finding.
// symlink: symlinked bind root resolving to home -> finding; nonexistent env path inside BindRoot still reports.
// home error: paths.WithMockConfigPathsHomeError -> Assess does not fail; launcher-dir case still matches.
// sibling heuristic: non-repo BindRoot with child repo (.git) -> "contains other checkouts";
//   checkout BindRoot (CheckoutRoot != "") -> no sibling finding; plain empty dir -> none.
// shared git dir: OutsideWorktree with SharedGitDir == home -> no finding (inside home is normal);
//   SharedGitDir == home/.ssh -> finding named as shared git dir.
```

Add `TestHasCheckoutChild` in `internal/git/workspace_test.go`: child with `.git` dir, child with `.git` file, child
named bare git dir (`HEAD` + `config` with `core.bare = true`), no child → false.

- [ ] **Step 2: Run tests to verify they fail**

Run: `make test PKGS='./internal/workspaceguard ./internal/git'`
Expected: package `workspaceguard` missing; `HasCheckoutChild` undefined.

- [ ] **Step 3: Implement assessment**

In `internal/git/workspace.go`, add `HasCheckoutChild` using `os.ReadDir(dir)` (one level), `os.Stat` to accept a
symlinked child directory, `os.Lstat(child/.git)` or `isNamedBareGitDir(child)`.

In `assess.go` build the protected-source table per the design:

- Broad roots: resolved `UserHomeDir` (skip on error), `/`, `env("TMPDIR")`, `/tmp`, `/var/tmp`.
- Sensitive directories: `UserConfigDir`, `UserDataDir`, `UserStateDir`, `UserCacheDir`, `configpaths.MSBHome()`;
  their `filepath.Dir` parents as XDG bases; `env("XDG_RUNTIME_DIR")`, `env("GNUPGHOME")`, `env("DOCKER_CONFIG")`,
  `env("AZURE_CONFIG_DIR")`; home children `.ssh`, `.gnupg`, `.aws`, `.kube`, `.docker`, `.password-store`;
  home `Library` when `goos == "darwin"` (package var `var goos = runtime.GOOS` for tests).
- Sensitive files/sockets: `env("SSH_AUTH_SOCK")`; `env("DOCKER_HOST")` only when `url.Parse` succeeds with scheme
  `unix`; every non-empty entry of `filepath.SplitList(env("KUBECONFIG"))`; `env("AWS_SHARED_CREDENTIALS_FILE")`,
  `env("AWS_CONFIG_FILE")`, `env("AWS_WEB_IDENTITY_TOKEN_FILE")`, `env("GOOGLE_APPLICATION_CREDENTIALS")`,
  `env("GIT_CONFIG_GLOBAL")`.

Resolve each source with `resolvePath` (`filepath.Abs`, then `filepath.EvalSymlinks`; on error resolve the longest
existing prefix and rejoin the remainder). Deduplicate by resolved path keeping the first relation (broad roots
registered first). Matching: broad `within(source, BindRoot)`; directory `within(BindRoot, source) ||
within(source, BindRoot)`; file `within(source, BindRoot)`. `within(parent, child)` treats equality as true and
rejects `..` prefixes. For `OutsideWorktree`, test `SharedGitDir` resolved against the same table, prefixing findings'
reason with "outside-worktree shared git dir: ". When `identity.CheckoutRoot == ""` and
`git.HasCheckoutChild(BindRoot)`, append `Finding{Path: BindRoot, Reason: "contains other checkouts"}`.

- [ ] **Step 4: Run tests to verify they pass**

Run: `make test PKGS='./internal/workspaceguard ./internal/git'`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/git/workspace.go internal/git/workspace_test.go internal/workspaceguard
git commit -m "assess sensitive host paths for the workspace bind"
```

---

### Task 3: Policy, confirmation, and remembering

**Files:**
- Create: `internal/workspaceguard/guard.go`, `internal/workspaceguard/guard_test.go`

**Interfaces:**
- Consumes: `Assessment`, `Finding` from Task 2; `viperconfig.KeyWorkspaceOnSensitiveBind` from Task 1.
- Produces:
  - `type Policy string`; `const PolicyAsk Policy = "ask"`, `PolicyAllow = "allow"`, `PolicyDeny = "deny"`
  - `func ParsePolicy(string) Policy` (empty/unknown → `PolicyAsk`)
  - `var ErrConfirmationRequired = errors.New("sensitive workspace bind requires confirmation")`
  - `var ErrDeclined = fmt.Errorf("%w: sensitive workspace bind declined", termio.ErrCancelled)`
  - `type UI interface { termio.Logger; termio.Confirmer; IsInteractive() bool; Select(string, []termio.Choice, string) (string, error) }`
  - `type RememberFunc func(answer string) (string, error)`
  - `func Ensure(assessment Assessment, policy Policy, preview bool, ui UI, remember RememberFunc) error`
  - `func Remember(paths configpaths.ConfigPaths, configSlug, checkoutSlug, answer string) (string, error)`

- [ ] **Step 1: Write failing guard tests**

Use `termiotest.Mock`:

```go
func TestEnsureNoFindingsDoesNothing(t *testing.T) // no prompt, no info, nil
func TestEnsurePreviewWarnsOnly(t *testing.T) // preview=true, policy deny, SelectFn t.Fatal; WarnCalls contains paths; nil
func TestEnsureAllowPrintsInfoLine(t *testing.T) // policy allow; no prompt; InfoCalls[0] contains key, "allow", bind root, path; nil
func TestEnsureDenyRefuses(t *testing.T) // error names key and path; no prompt
func TestEnsureAskNonInteractiveRefuses(t *testing.T) // IsInteractiveResult=false; errors.Is(err, ErrConfirmationRequired); names remedy/key
func TestEnsureAskPromptDefaultIsNo(t *testing.T) // SelectFn asserts defaultKey "n", prompt contains bind root and each path; returns "n" -> errors.Is(err, termio.ErrCancelled)
func TestEnsureAskAcceptOffersRemember(t *testing.T) // Select returns "y"; ConfirmFn records prompt returns false -> nil, no remember; true -> remember called with "allow", Infof saved dir; remember error -> Warnf
func TestParsePolicy(t *testing.T) // "", "ask", "allow", "deny", "bogus" -> expected policy
func TestRememberRefusesProjectOwnedKey(t *testing.T) // write project config setting key; Remember error names key and project dir
func TestRememberWritesUserSlugConfig(t *testing.T) // with mock paths; Remember(..., "allow") writes workspace.on-sensitive-bind: allow and returns dir
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `make test PKGS='./internal/workspaceguard'`
Expected: `guard.go` build failure (undefined API).

- [ ] **Step 3: Implement `guard.go`**

Follow the design's behavior order: no findings → nil; preview → `ui.Warn` risk listing and nil; `deny` → wrapped error;
`allow` → one `ui.Infof` naming key/value/bind root/findings; `ask` → non-interactive returns wrapped
`ErrConfirmationRequired` naming the remedy (`run interactively`, `cd` to a project, or set the key), interactive asks
`ui.Select` with keys `y` (Continue) / `n` (Quit), default `n`, escaping every displayed path with
`termio.EscapeControl`; a non-`y` answer returns `ErrDeclined`. On `y`, when `remember != nil`, ask
`ui.Confirm("Save workspace.on-sensitive-bind: allow for this user? [y/N]", false)`; only then call
`remember("allow")`, warning on error or info-lining the saved dir.

`Remember` mirrors `prepare.rememberConfigAnswer`: check `viperconfig.LayerSettingOwner(paths, configSlug,
KeyWorkspaceOnSensitiveBind)`; if it equals `paths.ProjectConfigDir()`, return an error naming the key and owner; else
call `resourceproposal.PersistSetting(paths, configSlug, checkoutSlug, viperconfig.KeyWorkspaceOnSensitiveBind,
answer, false)`.

- [ ] **Step 4: Run tests to verify they pass**

Run: `make test PKGS='./internal/workspaceguard'`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/workspaceguard
git commit -m "confirm sensitive workspace binds and remember the answer"
```

---

### Task 4: Wire the guard into command preflight

**Files:**
- Modify: `cmd/agents-sandbox/commands.go`
- Test: Create `cmd/agents-sandbox/cli_workspace_guard_test.go`

**Interfaces:**
- Consumes: Task 1 accessor; Task 2 `Assess`; Task 3 `Ensure`, `Remember`.
- Produces:
  - `func commandBindsWorkspace(cmd *cobra.Command) bool` (no parent, or name `run`/`shell`)
  - `var assessWorkspaceBind = workspaceguard.Assess` (test seam if needed)

- [ ] **Step 1: Write failing preflight tests**

Add tests:

```go
func TestCommandBindsWorkspaceNamesRunAndShellCommands(t *testing.T) {
	// Walk buildRootCmd; want agents-sandbox, agents-sandbox run, agents-sandbox shell,
	// agents-sandbox sandbox run, agents-sandbox sandbox shell; build/config/stop excluded.
}
func TestWorkspaceGuardRefusesHomeBindBeforeRuntime(t *testing.T) {
	// mock paths; resolveIdentity returns Identity{BindRoot: home}; prepareMSBRuntime t.Fatal;
	// Execute root "run" with non-interactive UI -> errors.Is(err, workspaceguard.ErrConfirmationRequired).
}
func TestWorkspaceGuardDryRunWarnsWithoutPrompt(t *testing.T) {
	// resolveIdentity home; stub applyPreviewHome; SelectFn t.Fatal; Execute "run --dry-run" -> nil, WarnCalls mention home.
}
func TestWorkspaceGuardYesDoesNotApprove(t *testing.T) {
	// pass --yes; UI IsInteractiveResult false; Execute "run" -> ErrConfirmationRequired; prepare not reached.
}
func TestWorkspaceGuardDryRunVMObeysPolicy(t *testing.T) {
	// Execute "run --dry-run-vm" non-interactive with bind root home -> ErrConfirmationRequired before runtime prep.
}
func TestWorkspaceGuardConfiguredAllowProceedsWithInfo(t *testing.T) {
	// write workspace.on-sensitive-bind: allow to user config; prepareMSBRuntime returns sentinel;
	// Execute "run" -> sentinel error, InfoCalls contain key and allow, no prompt.
}
func TestWorkspaceGuardInteractiveAcceptRemembersAllow(t *testing.T) {
	// interactive UI; SelectFn returns "y"; ConfirmFn returns true; prepareMSBRuntime sentinel;
	// Execute "run" -> config file contains workspace: { on-sensitive-bind: allow } and InfoCalls list saved.
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `make test PKGS='./cmd/agents-sandbox'`
Expected: guard tests fail (missing helper/behavior); existing tests pass.

- [ ] **Step 3: Wire preflight**

In `runRootPreflight` after `applyCLISettings` and before `validateExplicitSetup`:

```go
if commandBindsWorkspace(cmd) {
	if err := ensureWorkspaceBind(cmd, ui, identity, projectPaths(), r); err != nil {
		return err
	}
}
```

Implement `ensureWorkspaceBind`: parse `r.WorkspaceOnSensitiveBind()` with `workspaceguard.ParsePolicy`, assess with
the passed `paths` (`projectPaths()`) and `os.Getenv`, call `workspaceguard.Ensure(assessment, policy,
runoptions.ResolveMode(cmd).Previews(), ui, rememberFunc)`, where `rememberFunc` calls
`workspaceguard.Remember(paths, effectiveConfigSlug(identity), identity.CheckoutSlug, answer)` (nil when preview). If
`commandBindsWorkspace` is false return nil. Note `validateExplicitSetup` and runtime prep come after the guard so
refusal precedes side effects.

- [ ] **Step 4: Run tests to verify they pass**

Run: `make test PKGS='./cmd/agents-sandbox'`
Expected: PASS. Also run `make test PKGS='./internal/workspaceguard ./internal/viperconfig ./internal/git'`.

- [ ] **Step 5: Commit**

```bash
git add cmd/agents-sandbox/commands.go cmd/agents-sandbox/cli_workspace_guard_test.go
git commit -m "confirm sensitive workspace binds in root preflight"
```

---

### Task 5: Docs, owning spec, changelog, and plan retirement

**Files:**
- Create: `.operator-shared/specs/worktrees/sensitive-bind-guard.md`, `changelog.d/<PR-number>.added.md`
- Modify: `docs/configuration/launcher.md`, `docs/how-it-works.md`, `.operator-shared/specs/catalog.md`,
  `.operator-shared/plans/catalog.md`
- Delete: `.operator-shared/plans/2026-12-31-home-workspace-guard.md` (fold durable clauses into the spec; delete both
  design and this implementation plan from `plans/catalog.md` once landed).

**Interfaces:**
- Consumes: behavior from Tasks 1–4.

- [ ] **Step 1: Write docs and spec**

Add `workspace.on-sensitive-bind` row to `docs/configuration/launcher.md` and its validation bullet (`ask`, `allow`,
`deny`). Add a short paragraph in `docs/how-it-works.md` under "What a run does" that launching from a sensitive host
directory (`$HOME`, launcher/XDG/credential dirs, temp roots, checkout parents, outside-worktree shared git dir) asks
for confirmation, default no, naming the key. Write the durable contract in
`.operator-shared/specs/worktrees/sensitive-bind-guard.md` (frontmatter description/read_if; present-tense contract:
protected-path predicate, policy values, prompt/non-interactive/`--yes`/preview behavior, placement, config key,
remembering, shared git dir). Update the worktrees entry in `.operator-shared/specs/catalog.md` to name the new spec.

- [ ] **Step 2: Verify docs/brain gates**

Run: `make check-docs`
Expected: PASS (after updating the catalog and deleting plan catalog entries).

- [ ] **Step 3: Add changelog fragment**

Create `changelog.d/<PR-number>.added.md` (use the PR number once opened) describing the confirmation and
`workspace.on-sensitive-bind` key.

- [ ] **Step 4: Commit, then full gate**

```bash
git add docs .operator-shared changelog.d
git commit -m "document sensitive workspace bind confirmation"
make check
```

Expected: PASS. Before the final PR push, delete the design/implementation plan files and their
`.operator-shared/plans/catalog.md` entries per the brain maintenance guide, and amend the commit.
