---
description: 'TDD implementation plan for #1383 slice 5: port scripts/new-changelog-fragment.sh to devtool new-changelog-fragment with race-safe no-clobber creation.'
read_if: 'Executing #1383 new-changelog-fragment: internal/devtool/changelog runner, cmd/devtool command, RunDevtool parity tests, wiring.'
---

# Port `new-changelog-fragment.sh` to `devtool new-changelog-fragment` — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Move changelog fragment creation into `devtool new-changelog-fragment`, preserving numbering, text normalization, repository-root placement, and race-safe refusal to overwrite an existing fragment.

**Architecture:** `internal/devtool/changelog` validates options, asks `gh` for the next number when omitted, resolves the repo root through `git.Runner`, writes a temp file, and publishes by `os.Link`; `cmd/devtool/new_changelog_fragment.go` handles help/count/current-directory and writers.

**Tech Stack:** Go stdlib (`context`, `errors`, `io`, `os`, `path/filepath`, `regexp`, `strconv`, `strings`), `internal/devtool/git`, `internal/devtool/gh`, existing `test/scripts` `RunDevtool` harness.

**Spec:** `.operator-shared/plans/2026-12-30-1383-new-changelog-fragment.md`

## Global Constraints

- Command: `devtool new-changelog-fragment <type> <description> [<number>]`; `<type>` is exactly `added`, `changed`, `deprecated`, `docs`, `fixed`.
- Wrong argument count or invalid type writes usage to stderr containing `usage:` and the five types, exit 2. `-h`/`--help` prints help to stdout exit 0 and is never accepted as a description value.
- Without `<number>`: `gh runner` call exact args `api repos/{owner}/{repo}/issues?state=all&sort=created&direction=desc&per_page=1 --jq 'if length == 0 then 0 else .[0].number end'`; response must match `^[0-9]+$` (trailing newline stripped by runner only); leading zeros accepted, parse base 10, add one. `gh` failure writes `gh.Stderr(err)` verbatim and returns `gh.ExitStatus(err)`; unusable response prints `new-changelog-fragment: unusable API response: <quoted-response>` exit 1 and creates nothing.
- Explicit `<number>` must match `^[1-9][0-9]*$`; otherwise `new-changelog-fragment: number must be a positive integer: <number>` exit 2, create nothing.
- Text: `description`, plus ` (#<number>)` unless description already ends with `\(#[0-9]+\)$`; write `text + "\n"` mode 0644.
- Repo root: `git rev-parse --show-toplevel` via shared runner from the current working directory; git failure propagates captured stderr and `git.ExitStatus(err)`.
- Destination `<root>/changelog.d/<number>.<type>.md`; print destination + newline on success; exit 0.
- No-clobber: pre-check destination existence (any entry) and print `new-changelog-fragment: already exists: <destination>` exit 1 before creating `changelog.d`; create dir 0755, temp file `.new-changelog-fragment.*` in it, write/chmod 0644, publish with `os.Link(temp,destination)`; EEXIST prints the same `already exists` exit 1 leaving existing intact; other write/link errors report the error and exit 1; always remove temp on every path; never rename-overwrite.
- Do not add to `cancellationAwareCommands`; CLI uses `context.Background()`, `git.DefaultRunner()`, `gh.Default()`.

## Review Focus

- Number derivation: leading-zero `0100` from API yields `101`; empty page `0` yields `1`; explicit `0`, `012`, negative, non-digits rejected exit 2 before any creation; gh response validation is exact after runner newline trimming; `%q`-equivalent quoting in the unusable-response diagnostic.
- Text reference regex behavior: preserve an existing `(#42)` suffix including multi-digit; append the chosen number otherwise.
- Filesystem race: seam `var makeDirectory = os.MkdirAll` is invoked after the initial existence check and before temp creation so a test can plant destination between them; `os.Link` must fail EEXIST and preserve planted content. Chmod exact 0644 and temp cleanup on success/failure.
- Git/gh error contract: git root failures propagate stderr/status; gh failures propagate stderr/status; invalid/gh-unusable paths create neither `changelog.d` nor a temp file.
- CLI validation/help, working-directory resolution error, and non-cancellation registration.

---

### Task 1: Fragment runner

**Files:**
- Create: `internal/devtool/changelog/fragment.go`
- Create: `internal/devtool/changelog/fragment_test.go`

**Interfaces:**
- Consumes: `internal/devtool/git` (`Runner`, `Stderr`, `ExitStatus`), `internal/devtool/gh` (`Runner`, `Stderr`, `ExitStatus`).
- Produces:
  - `type Options struct { Type, Description, Number, Repo string }` (`Repo` is the working directory in which `git rev-parse --show-toplevel` runs).
  - `func Run(ctx context.Context, gitRunner git.Runner, ghRunner gh.Runner, options Options, stdout, stderr io.Writer) int`
  - Unexported `makeDirectory = os.MkdirAll` seam and helpers for usage/number/text/destination/publish.

- [ ] **Step 1: Write failing tests with fake runners**

Use a fake git runner returning a temp repo root (and error cases) and fake gh returning scripted stdout/error. Cover: next number (`1052` → `1053`), leading-zero API response (`0100` → `101`), empty-page `0` → `1`, explicit number skips gh, existing reference preserved, appends reference when missing, all five types, invalid type usage contains `usage:` + all five types, invalid explicit numbers (`0`, `012`, `abc`, negative), unusable API response (`not-a-number`) quoting + exit 1 + no dir, gh failure stderr/status, git root failure stderr/status, subdirectory `Repo` root usage, existing destination refusal before dir creation, concurrent-planted destination via `makeDirectory` seam preserving content and returning exit 1, success/temp cleanup, failure temp cleanup, final file mode 0644, and destination stdout exact.

Do not run seam-mutating subtests in parallel; restore `makeDirectory` with `t.Cleanup`.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/devtool/changelog -run TestRun -v`
Expected: FAIL because the package does not exist.

- [ ] **Step 3: Implement `fragment.go`**

Validate type and explicit number first (before gh/git/filesystem). Fetch next number when omitted and validate/parse response. Build text. Run `gitRunner.Run(ctx, options.Repo, "rev-parse", "--show-toplevel")` and propagate errors with git stderr/status. Compute destination. Use `os.Lstat` for the exists pre-check (any entry), call `makeDirectory(filepath.Dir(destination), 0o755)`, `os.CreateTemp` with `.new-changelog-fragment.*`, write `text+"\n"`, close, `Chmod(0o644)`, then `os.Link`; classify `errors.Is(err, fs.ErrExist)` as already-exists, other errors as error exit 1. Defer temp removal on all paths. Print destination and return 0.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/devtool/changelog -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/devtool/changelog/fragment.go internal/devtool/changelog/fragment_test.go
git commit -m "add devtool changelog fragment runner"
```

---

### Task 2: Add `devtool new-changelog-fragment` and register it

**Files:**
- Create: `cmd/devtool/new_changelog_fragment.go`
- Create: `cmd/devtool/new_changelog_fragment_test.go`
- Modify: `cmd/devtool/main.go`
- Modify: `cmd/devtool/main_test.go`

**Interfaces:**
- Consumes: `changelog.Run`, `changelog.Options`, `git.DefaultRunner`, `gh.Default`, existing `workingDirectory`.
- Produces:
  - `const newChangelogFragmentHelp string`
  - `func runNewChangelogFragment(args []string, stdout, stderr io.Writer) int`
  - `var runChangelogFragment = changelog.Run` seam for CLI tests.

- [ ] **Step 1: Write CLI unit tests**

In `cmd/devtool/new_changelog_fragment_test.go`, stub the runner seam and `workingDirectory`: help exit 0 stdout; missing args, extra args, invalid type usage exit 2 with five types; `--help` not treated as description; options parse type/description/optional number/Repo from workingDirectory; working-directory failure exit 2; seam status/output forwarded. In `main_test.go`, update root help/missing-subcommand lists and add `new-changelog-fragment` to non-cancellation cases.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./cmd/devtool -run 'NewChangelogFragment|TestRunNoArgs|TestCommandHonorsCancellation' -v`
Expected: FAIL because command is unregistered.

- [ ] **Step 3: Implement wrapper and register it**

Handle help flags before positional handling; validate 2–3 positional args with usage stderr exit 2; resolve cwd via `workingDirectory` and call `runChangelogFragment(context.Background(), git.DefaultRunner(), gh.Default(), options, stdout, stderr)`. Add help constant and register in root help, missing-subcommand diagnostic, switch, seam; keep out of `cancellationAwareCommands`.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/devtool/changelog ./cmd/devtool -run 'Changelog|Fragment|TestRunNoArgs|TestCommandHonorsCancellation|TestHelp' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/devtool/new_changelog_fragment.go cmd/devtool/new_changelog_fragment_test.go cmd/devtool/main.go cmd/devtool/main_test.go
git commit -m "add devtool new-changelog-fragment command"
```

---

### Task 3: Convert parity tests to `RunDevtool`

**Files:**
- Modify: `test/scripts/new_changelog_fragment_test.go`

**Interfaces:**
- Consumes: `RunDevtool`, existing fake `gh` handler/env log, go-git repo fixtures.
- Produces: `runNewFragment` invoking `RunDevtool(t, repo, env, "new-changelog-fragment", args...)`.

- [ ] **Step 1: Convert harness and remove bash race wrapper**

Replace `RunScript` and script paths with `RunDevtool`; keep every existing assertion/fixture and the fake gh env/argv log. Delete the bash race-wrapper test and `writeRaceWrapper` (race is covered by package seam test). Add CLI help and missing/extra-argument usage cases.

- [ ] **Step 2: Run parity tests before deleting the script**

Run: `go test ./test/scripts -run TestNewChangelogFragment -count=1`
Expected: PASS.

- [ ] **Step 3: Commit**

```bash
git add test/scripts/new_changelog_fragment_test.go
git commit -m "run new-changelog-fragment parity through devtool"
```

---

### Task 4: Delete the script, update wiring/docs/changelog

**Files:**
- Delete: `scripts/new-changelog-fragment.sh`
- Modify: `internal/devtool/changed/changed.go`
- Modify: `test/scripts/changed_targets_test.go`
- Modify: `CONTRIBUTING.md`
- Modify: `changelog.d/README.md`
- Modify: `.operator-shared/guides/github-workflow.md`
- Modify: `.operator-shared/plans/2026-12-29-1605-shell-completion.md`
- Modify: `.operator-shared/index/cmd.md`
- Modify: `.operator-shared/index/tooling.md`
- Modify: `.operator-shared/specs/ci/quality-gates.md`
- Modify: `.operator-shared/specs/ci/changelog-fragments.md`
- Modify: `.operator-shared/specs/testing/shell-script-harnesses.md`
- Create: `changelog.d/1383.changed.md`

**Interfaces:**
- Consumes: green parity Task 3.
- Produces: no tracked script; target mapping selects `new-changelog-fragment-test` from new package/command/harness paths; docs reference `./scripts/devtool.sh new-changelog-fragment`.

- [ ] **Step 1: Wire targets and delete script**

Delete `scripts/new-changelog-fragment.sh`. Remove exact script entry in `changed.go`, add `newChangelogFragmentTest = "new-changelog-fragment-test"` and mapping for `internal/devtool/changelog/*`, `cmd/devtool/new_changelog_fragment.go`, `cmd/devtool/new_changelog_fragment_test.go` before generic devtool case. Update `test/scripts/changed_targets_test.go` remove script case/add package/command/test cases with expected sorted target lists.

- [ ] **Step 2: Update docs and changelog**

Replace `scripts/new-changelog-fragment.sh` references with `./scripts/devtool.sh new-changelog-fragment` in CONTRIBUTING, changelog.d/README, github-workflow guide, shell-completion plan. Update index cmd/tooling lists and package ownership (`changelog/`), changelog-fragments spec, quality-gates if needed, shell-script-harnesses migration status. Add `changelog.d/1383.changed.md`.

- [ ] **Step 3: Run final acceptance**

Run:
```bash
go test ./internal/devtool/changelog ./cmd/devtool ./test/scripts -run 'TestRun|TestNewChangelogFragment|TestChangedTargets' -count=1
make new-changelog-fragment-test
make check
```
Expected: all PASS; `git ls-files scripts/new-changelog-fragment.sh` is empty.

- [ ] **Step 4: Commit**

```bash
git add -A
git commit -m "port new-changelog-fragment to devtool and remove shell script"
```
