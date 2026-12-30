---
description: 'TDD implementation plan for #1383 slice 2: port scripts/brain-check.sh to devtool brain-check with identical rules and diagnostics.'
read_if: 'Executing #1383 brain-check: internal/devtool/braincheck rules, cmd/devtool brain-check command, RunDevtool parity tests, Makefile and target wiring.'
---

# Port `brain-check.sh` to `devtool brain-check` — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Move the Operator brain structural checker from bash/awk/grep/find into Go behind `devtool brain-check`, preserving every rule, diagnostic and exit code while keeping the gate in `make check` and `make check-docs`.

**Architecture:** A stdlib-only `internal/devtool/braincheck` package walks `ROOT/.operator-shared`, discovers the root and linked sub-catalog files, runs the ordered structural checks returning diagnostic strings, and lets the thin `cmd/devtool` command resolve the root, print reports/size, and choose exit codes.

**Tech Stack:** Go stdlib (`filepath.WalkDir`, `os`, `regexp`, `strings`, `bytes`), existing `test/scripts` `RunDevtool` harness.

**Spec:** `.operator-shared/plans/2026-12-30-1383-brain-check.md`

## Global Constraints

- **Depends on open PR #1675 (`docs/brain-catalog-lazy`)**: rebase onto main after #1675 lands, or merge its head into this branch before finalizing; port the updated checker, not the pre-split script. #1675 adds linked sub-catalog checks, moves plans to `plans/catalog.md`, drops the root-catalog byte gate, and reports catalog size.
- Violation ordering is deterministic: check order 1–10, sorted full file paths, line order within a file.
- Diagnostics, violation count and exit codes match the current script; `report` lines go to stdout, the catalog-size report line goes to stdout after the checks and before the summary, the final `brain-check: <n> violation(s)` summary goes to stderr with exit 1, clean run prints `brain-check: ok` to stdout exit 0.
- `ROOT`: positional when given, else `DEVTOOL_REPO_ROOT` when set, else current working directory. `-h`/`--help` stdout exit 0; unknown flag or more than one positional is usage error exit 2.
- Do not add `brain-check` to `cancellationAwareCommands`.
- Do not change any structural rule, budget, or diagnostic wording, and do not touch `ci/event-base.sh`.

## Review Focus

- Frontmatter scanner edge cases: first line must be `---`, stop at next `---`, key at column 0, first occurrence, strip leading spaces/tabs; invalid key line must not arm continuation detection.
- Backticked references: dedupe and sort tokens per file, skip tokens containing `<`, `*` or space, strip `#fragment`, accept only the listed path prefixes ending `.md`, resolve against file dir then brain then repo root, and skip `plans/*`.
- Catalog parsing: discover all brain `catalog.md` files in sorted order; ignore entries containing `<` or `*`; match backticked paths prefixed `specs|guides|plans|index|research|adr`; trailing `/` requires a directory; every non-root catalog must be named by the root catalog; every `guides/*.md`, `plans/*.md`, `research/*.md`, and direct `specs/*/` subsystem has an exact entry across catalogs; messages use `<rel>` for sub-catalogs and `<subsystems>` as before. Catalog entry continuation detection skips blank lines, supports tabs/deep indentation and processes a final line with no newline.
- Budget boundaries: `index/index.md` max 3000 and `operator.md` max 2400 pass at the exact ceiling and fail at +1; root `catalog.md` is not gated, prints `brain-check: catalog.md is <N> bytes (reported, not gated)` and still reports `brain-check: ok`; each catalog file's Description max 200 bytes and Read If max 320 bytes (including sub-catalogs); missing injected file is a violation, not a panic; truncation uses the first 48 runes plus `…`.
- CLI root resolution precedence (`ROOT` argument over `DEVTOOL_REPO_ROOT` over cwd), unreadable/missing `.operator-shared`, merged stdout/stderr ordering in parity tests, and exit 2 only for usage errors.

---

### Task 1: Frontmatter scanner and validation

**Files:**
- Create: `internal/devtool/braincheck/frontmatter.go`
- Create: `internal/devtool/braincheck/frontmatter_test.go`

**Interfaces:**
- Consumes: stdlib only.
- Produces:
  - `func frontmatterValue(content, key string) string` — raw text after the first column-0 `key:` in frontmatter, leading spaces/tabs trimmed.
  - `func frontmatterKeyProblems(content string) []string` — diagnostics for `description`/`read_if` lines.

- [ ] **Step 1: Write table tests in `frontmatter_test.go`**

Cover: `---` first line requirement, stop at second `---`, first occurrence wins, key at column 0 only, leading spaces/tabs stripped, missing value on key line or non-space after `:` → `the value must follow the key on the same line`; unquoted/double-quoted/comment/block-scalar/colon/hash/anchor → `the value must be a single-quoted string on the key line`; `''` → `the value is empty`; valid `'It''s the demo.'` unescapes and passes; multiple spaces/tabs after the key pass; `#`/`: ` inside quotes pass; continuation line starting with space/tab after a valid key → `the value must be on the key line`; invalid key line does not arm continuation.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/devtool/braincheck -run TestFrontmatter -v`
Expected: FAIL because the package/functions do not exist.

- [ ] **Step 3: Implement `frontmatter.go`**

Port the `awk` rules line-for-line as specified: frontmatter starts only when line 1 is exactly `---` and ends at the next exact `---`; scan `description:`/`read_if:` prefixes, track whether the key line was valid to flag the next indented continuation line. Keep findings in line order.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/devtool/braincheck -run TestFrontmatter -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/devtool/braincheck/frontmatter.go internal/devtool/braincheck/frontmatter_test.go
git commit -m "add brain frontmatter validation"
```

---

### Task 2: Ordered structural checks

**Files:**
- Create: `internal/devtool/braincheck/braincheck.go`
- Create: `internal/devtool/braincheck/budget.go`
- Create: `internal/devtool/braincheck/braincheck_test.go`

**Interfaces:**
- Consumes: `frontmatterValue`, `frontmatterKeyProblems` from Task 1.
- Produces:
  - `func Check(root string) []string` — all violation messages (without the `brain-check: ` prefix), in deterministic order; a missing `<root>/.operator-shared` returns one message `<BRAIN>: no such directory`.
  - Rule helpers kept unexported in `braincheck.go`/`budget.go` and tested through `Check` plus unit tests for pure parsing helpers.

- [ ] **Step 1: Write failing rule tests**

In `braincheck_test.go` write a Go fixture builder equivalent to `newBrainCheckBrain` (valid index, specs/demo/contract.md, guides/demo.md, plans/demo-plan.md, catalog, README) and table tests per rule:

1. `check_frontmatter`: missing `description`/`read_if` in `index/**/*.md` and `specs/**/*.md` → `<rel>: missing <key>`.
2. `check_frontmatter_yaml`: all brain `*.md`, including plans/guides/operator/catalog.
3. `check_links`: relative Markdown destinations across all brain `*.md` in sorted file order; strip outer `<`/`>`, strip fragment, skip empty/http/https/mailto; report `<rel>: broken link <target>`.
4. `check_brain_references`: all brain `*.md` except `plans/*`; regex backticks containing `.md`; force `.md` suffix; resolve against file dir then `BRAIN` then `ROOT`; dedupe/sort per file; report `<rel>: missing reference <target>`.
5. `check_catalog`: extract backticked paths matching `(specs|guides|plans|index|research|adr)/[^`]*` from every discovered `catalog.md`; ignore `<`/`*`; directory/file existence; exact-entry checks for sorted `guides/*.md`, `plans/*.md`, `research/*.md`, direct `specs/*/`; every non-root `catalog.md` must appear as a root-catalog entry; messages `<rel>: <entry>: no such directory|no such file`, `<rel>: not linked from catalog.md`, and `catalog.md: <rel>: no catalog entry` / `catalog.md: <subsystem>: no catalog entry`.
6. `check_plan_citations`: scan `specs/` files in sorted order; every line containing `plans/` reports `<rel>: cites a plan (<line>:<text>)`.
7. `check_read_if_style`: every discovered catalog file's lines matching `^\s*- Read If: (Implementing|Reviewing|Resuming)` report `<rel>: Read If restates the description (<line>:<text>)`.
8. `check_partition_isolation`: all brain `*.md` except any `operator.md`; the private partition prefix (`.operator` followed by `/`) reports `<rel>: private partition reference (<line>:<text>)`.
9. `check_injected_budget`: only index/index.md 3000 and operator.md 2400; missing file is reported as `<rel>: missing injected file`; over ceiling reports `<rel>: <size> bytes exceeds the <max>-byte injected-surface budget`. Root catalog size is reported separately, not a violation.
10. `check_catalog_entry_budget`: across every discovered catalog file, Description 200 bytes and Read If 320 bytes; report with `<rel>`; continuation after optional blank lines; empty value; over-limit truncation first 48 runes plus `…`.

Add boundary tests for #1675's cases: catalog size over the old 22000-byte ceiling passes and reports size; linked sub-catalog entries satisfy coverage; missing path in a linked sub-catalog reports `<rel>: <entry>: no such directory`; an unlinked sub-catalog reports `<rel>: not linked from catalog.md`; sub-catalog entry limits report `<rel>: Description is N bytes...`; exact ceilings and +1 for index/operator/per-entry limits; continuation after blank line (empty/space-only/tab-only); missing injected file; multiple sorted files; quoted `''` escaping; unterminated final line; embedded `- Read If:` label measured from its own field; tabs after label; deep indentation; diagnostic order across multiple violations; missing root catalog does not panic.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/devtool/braincheck -v`
Expected: FAIL because checks are not implemented.

- [ ] **Step 3: Implement `braincheck.go` and `budget.go`**

Walk `<root>/.operator-shared` and sort full paths lexically for every rule's file set. Discover catalog files as every regular `catalog.md` under the brain, sorted by full path. Order checks exactly 1–10 and append each rule's messages in file/line/diagnostic order. Use line-preserving readers that also process a final line without newline. For the catalog entry fields, capture the line's leading indentation before `-`, apply the label regex `[ \t]`, find the next non-blank line, and check it begins with that indentation and contains non-whitespace; empty value and byte-size checks follow continuation detection, with `continue`/`next` semantics matching the script. Truncate with `[]rune(value)` to 48 runes when reporting over-limit values. Separate catalog-size reporting from `Check` so the CLI can print the report after violations and before the exit summary.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/devtool/braincheck -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/devtool/braincheck/braincheck.go internal/devtool/braincheck/budget.go internal/devtool/braincheck/braincheck_test.go
git commit -m "add brain structural checks in Go"
```

---

### Task 3: Add the `devtool brain-check` command and register it

**Files:**
- Create: `cmd/devtool/brain_check.go`
- Create: `cmd/devtool/brain_check_test.go`
- Modify: `cmd/devtool/main.go`
- Modify: `cmd/devtool/main_test.go` (help snapshots)

**Interfaces:**
- Consumes: `braincheck.Check`.
- Produces:
  - `const brainCheckHelp string`
  - `func runBrainCheck(args []string, stdout, stderr io.Writer, getenv func(string) string, getwd func() (string, error)) int`
  - Root resolution: positional argument, else `getenv("DEVTOOL_REPO_ROOT")` when non-empty, else `getwd()`.

- [ ] **Step 1: Write CLI unit tests**

In `cmd/devtool/brain_check_test.go`: clean fixture prints the catalog-size report line then `brain-check: ok\n` to stdout, empty stderr, exit 0; oversized root catalog passes with its size report (not gated); violation fixture prints `brain-check: <msg>` lines to stdout, `brain-check: <n> violation(s)` to stderr, exit 1; missing brain reports `<BRAIN>: no such directory` and counts one; `-h`/`--help` prints help to stdout exit 0; two positionals, unknown flag, and `-x` print usage error to stderr exit 2; `DEVTOOL_REPO_ROOT` is used when no positional is given and is overridden by a positional; cwd fallback is used when env is unset. In `main_test.go`, update root-help and missing-subcommand expectations to include `brain-check`; add a case asserting `brain-check` is not cancellation-aware.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./cmd/devtool -run BrainCheck -v`
Expected: FAIL because the command is not registered.

- [ ] **Step 3: Implement the command and register it**

Parse arguments: `-h`/`--help` only as the single argument prints help to stdout and returns 0; any argument starting `-` that is not help is an unknown-flag usage error (stderr containing `usage:`, exit 2); more than one non-flag positional is a usage error exit 2. Resolve root per the contract. Run the checks, write each `brain-check: <message>` line to stdout, write the catalog-size report line when the brain and root catalog exist, then if there are violations write `brain-check: <n> violation(s)` to stderr and return 1; otherwise write `brain-check: ok\n` to stdout and return 0. Register `brain-check` in root help, missing-subcommand list, and switch with `getenv` and the existing `workingDirectory` var; do not add to `cancellationAwareCommands`.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/devtool/braincheck ./cmd/devtool -run 'BrainCheck|TestHelp' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/devtool/brain_check.go cmd/devtool/brain_check_test.go cmd/devtool/main.go cmd/devtool/main_test.go
git commit -m "add devtool brain-check command"
```

---

### Task 4: Convert parity tests to `RunDevtool`

**Files:**
- Modify: `test/scripts/brain_check_test.go`

**Interfaces:**
- Consumes: `RunDevtool`, `ScriptResult`, `brainCheckOutput`, existing fixture builders and helpers.
- Produces: every existing case runs `devtool brain-check <root>`; `runBrainCheck` helper returns `RunDevtool(t, root, nil, "brain-check", root)`.

- [ ] **Step 1: Convert the harness**

Replace `RunScript(..., repositoryScript(t, "brain-check.sh"), root)` with `RunDevtool(t, root, nil, "brain-check", root)`. Keep `brainCheckOutput` merging stdout+stderr and every fixture and diagnostic assertion. Add or keep CLI help/extra-positional/unknown-flag/default-root coverage through `RunDevtool` where it exercises the real binary (for example `DEVTOOL_REPO_ROOT` env passed via `extraEnv`, and cwd mode with t.Chdir/worktree fixture).

- [ ] **Step 2: Run parity tests before deleting the script**

Run: `go test ./test/scripts -run TestBrainCheck -count=1`
Expected: PASS.

- [ ] **Step 3: Commit**

```bash
git add test/scripts/brain_check_test.go
git commit -m "run brain-check parity through devtool"
```

---

### Task 5: Delete the script and update wiring/docs

**Files:**
- Delete: `scripts/brain-check.sh`
- Modify: `Makefile`
- Modify: `internal/devtool/changed/changed.go`
- Modify: `test/scripts/changed_targets_test.go`
- Modify: `.operator-shared/guides/operator-brain-maintenance.md`
- Modify: `.operator-shared/index/cmd.md`
- Modify: `.operator-shared/index/tooling.md`
- Modify: `.operator-shared/specs/ci/quality-gates.md`
- Modify: `.operator-shared/specs/testing/shell-script-harnesses.md`
- Modify: `.operator-shared/plans/catalog.md` (after #1675; remove the brain-check plan entry when finalizing, and fold any durable clauses into the owning spec/guide per the updated maintenance guide)
- Create: `changelog.d/<PR>.changed.md`

**Interfaces:**
- Consumes: Task 4 green parity.
- Produces: `make brain-check` calls `./scripts/devtool.sh brain-check`; no tracked `scripts/brain-check.sh`; new package/tests wired in target mapping.

- [ ] **Step 1: Wire and remove the script**

Delete `scripts/brain-check.sh`. In `Makefile`, make `brain-check:` run `./scripts/devtool.sh brain-check` and keep `brain-check-test` unchanged. In `internal/devtool/changed/changed.go`, remove the `scripts/brain-check.sh` `exactTargetGroups` entry and add mapping for `cmd/devtool/brain_check.go`, `cmd/devtool/brain_check_test.go`, and `internal/devtool/braincheck/*` so the gate and `brain-check-test` are selected appropriately (update `test/scripts/changed_targets_test.go` expected lists for these cases and the script path removal). Ensure `.operator-shared/` changes still select `brain-check`.

- [ ] **Step 2: Update docs and changelog**

Update the listed docs: replace `scripts/brain-check.sh` with `./scripts/devtool.sh brain-check` / Go implementation, update `index/cmd.md` and `index/tooling.md` command/script lists, and keep the structural rule documentation intact. Add `changelog.d/<PR>.changed.md` after opening the PR.

- [ ] **Step 3: Run final acceptance**

Run:
```bash
go test ./internal/devtool/braincheck ./test/scripts -run 'TestBrainCheck|TestChangedTargets' -count=1
make brain-check
make brain-check-test
make check-docs
make check
```
Expected: all PASS; `git ls-files scripts/brain-check.sh` is empty. Note: this branch's catalog must stay within the 22,000-byte injected-surface budget; keep the catalog entry concise and trim verbose entries only if the gate reports an over-budget violation.

- [ ] **Step 4: Commit**

```bash
git add -A
git commit -m "port brain-check to devtool and remove shell script"
```
