---
description: 'TDD implementation plan for #1383 slice 1: port scripts/journeys-summary.sh to devtool journeys-summary.'
read_if: 'Executing #1383 journeys-summary: internal/devtool/journeys parser/renderers, cmd/devtool journeys command, RunDevtool parity tests, workflow and target wiring.'
---

# Port `journeys-summary.sh` to `devtool journeys-summary` — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace the duplicated jq report definitions in `scripts/journeys-summary.sh` with one Go report model and three renderers behind `devtool journeys-summary`, removing the jq runtime dependency from the msb journeys report path.

**Architecture:** New stdlib-only package `internal/devtool/journeys` decodes test2json events into `Report`, then renders Markdown, HTML and compact summary from that single model. A thin `cmd/devtool` command parses options, chooses stdin/file and TTY output, and writes the optional HTML file.

**Tech Stack:** Go, `encoding/json`, `golang.org/x/term`, existing `test/scripts` `RunDevtool` harness.

**Spec:** `.operator-shared/plans/2026-12-30-1383-journeys-summary.md`

## Global Constraints

- Output bytes match the current script for existing fixtures, except the HTML footer names `devtool journeys-summary`.
- Malformed JSON lines are a non-zero operational error with a diagnostic, not a usage error.
- Do not add `journeys-summary` to `cancellationAwareCommands`.
- Delete `scripts/journeys-summary.sh` and `journeys-summary-jq-compat` only after parity passes.
- `ci/event-base.sh` is untouched.

## Review Focus

- A test2json output line over 64 KiB must parse; do not rely on `bufio.Scanner`'s default token limit.
- A malformed JSON line must exit non-zero with a diagnostic without looking like a usage error (keep exit 2 for usage only).
- Duration rounding boundaries: `nil` → `-`, sub-second ms, sub-minute seconds, minute/second split, hour/minute split, using `math.Round`.
- HTML escaping must emit jq `@html`'s exact entities, including `&apos;` for `'`, and never emit `<script`, `<link` or `src=`.
- Option edge cases: `--help` stdout/0, missing option values/unknown flags/extra arguments stderr/2, `--note ""`, stdin versus file, unreadable stream stderr/2, and HTML write failure non-zero.

---

### Task 1: Parse test2json streams into one report model

**Files:**
- Create: `internal/devtool/journeys/stream.go`
- Create: `internal/devtool/journeys/stream_test.go`

**Interfaces:**
- Consumes: stdlib only.
- Produces:
  - `type Report struct { Incomplete bool; BuildOutput []string; Suite Suite; Wall *float64; WallText string; Cells []Cell }`
  - `type Suite struct { Action string; Body string }`
  - `type Cell struct { Journey, Harness, Action, Duration, Detail, Step, Body string }`
  - `func Parse(reader io.Reader) (Report, error)`
  - `func formatDuration(elapsed *float64) string`

- [ ] **Step 1: Write `stream_test.go` with the aggregation boundaries**

Test `TestParseCells` with a literal JSONL stream asserting: cells are exactly `TestHarnessJourneys/<journey>/<harness>` (three `/` segments), first-appearance order, last pass/fail/skip verdict wins, missing verdict yields `pending`, detail is the last `journey "<name>": <rest>` output with colons kept in `<rest>`, failure `step` is text before first `: ` while non-failure `step` equals detail, body uses `error`/`error-continue` outputs when present else the last 12 log outputs with the `^    ([A-Za-z0-9_./-]+\.go:[0-9]+: )?` prefix removed.

Test `TestParseVerdictsAndWall` asserting: package verdict is last top-level `Test == null` pass/fail; suite verdict is last `Test == "TestHarnessJourneys"` pass/fail/skip; build output collects all `build-output` events; suite action falls back package → suite → `none`; suite body aggregates all non-cell events; wall is root suite pass/fail elapsed else package pass/fail elapsed else nil; `incomplete` is true for no package verdict, any pending cell, or package fail with no suite verdict and no build output.

Test `TestParseMalformedLine` asserting a malformed JSON line returns a non-nil error naming the line number/content context. Test `TestParseLongLine` with an output line over 64 KiB. Test `TestParseSkipsSiblingTests` (same package, outside-cell logs do not become cells).

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/devtool/journeys -run TestParse -v`
Expected: FAIL because package and `Parse` do not exist.

- [ ] **Step 3: Implement `stream.go`**

Decode events sequentially without a scanner token ceiling (for example `bufio.Reader.ReadString('\n')` or `json.Decoder`). Use `Test *string` to distinguish package events (`Test` absent/null) from test events, and `Elapsed *float64` to preserve null elapsed. Keep event fields `Action`, `Package`, `Test`, `Output`, `OutputType` with default `OutputType` `"log"`. Aggregate into `Report` exactly as the spec's Parsed report section describes; keep helpers for verdict, cell detail, body, prefix stripping and duration. `formatDuration` returns `"-"` for nil, `fmt.Sprintf("%.0fms", math.Round(v*1000))` under 1, rounded seconds under 60, `m` + rounded remainder seconds under 3600, else `h` + floor minutes.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/devtool/journeys -run TestParse -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/devtool/journeys/stream.go internal/devtool/journeys/stream_test.go
git commit -m "add journeys test2json report parser"
```

---

### Task 2: Render the three report formats

**Files:**
- Create: `internal/devtool/journeys/render.go`
- Create: `internal/devtool/journeys/render_test.go`

**Interfaces:**
- Consumes: `Report`, `Suite`, `Cell` and `formatDuration` from Task 1.
- Produces:
  - `func RenderMarkdown(report Report, note string) string`
  - `func RenderHTML(report Report, note string) string`
  - `func RenderSummary(report Report, note string) string`

- [ ] **Step 1: Write renderer unit tests**

Test `TestRenderMarkdownEscaping` asserting `|` becomes `\|`, newlines become spaces in table cells, failure bodies use a quadruple-tilde fence, status labels are `✅ passed`, `❌ failed`, `⏭️ skipped`, `⚠️ no result`, and singular/plural `cell(s)`.

Test `TestRenderHTMLStandaloneAndEscaping` asserting exact jq `@html` entities for `& < > " '` (`&amp; &lt; &gt; &quot; &apos;`), note escaping, no `<script`, `<link`, `src=`, and footer `Rendered from the suite's test2json stream by devtool journeys-summary.`

Test `TestRenderSummary` asserting compact count line, warning lines for non-empty note and incomplete, build output trimmed of one trailing newline, outside-cell failure line, and broken cell lines for pending/fail-with-step/fail-without-step.

Test `TestStatusHelpers` asserting zero cells, pending counts, and suite-failure predicate (suite fail, zero failed cells, empty build output).

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/devtool/journeys -run 'TestRender|TestStatus' -v`
Expected: FAIL because renderers do not exist.

- [ ] **Step 3: Implement `render.go`**

Port the Markdown, HTML and summary jq templates into Go strings with shared status/totals/journeys/broken-cell/suite-failure helpers. Preserve the script's exact whitespace and blank lines so fixture parity passes. Use an HTML escaper that emits the five jq entities exactly (custom escaper or `html/template` configured to match, not bare `html.EscapeString` if it differs on `'`). Build output and bodies are concatenated verbatim; Markdown failure body fence is `~~~~`.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/devtool/journeys -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/devtool/journeys/render.go internal/devtool/journeys/render_test.go
git commit -m "add journeys markdown, html and summary renderers"
```

---

### Task 3: Add the `devtool journeys-summary` command

**Files:**
- Create: `cmd/devtool/journeys_summary.go`
- Create: `cmd/devtool/journeys_summary_test.go`
- Modify: `cmd/devtool/main.go`
- Modify: `cmd/devtool/main_test.go`

**Interfaces:**
- Consumes: `journeys.Parse`, `RenderMarkdown`, `RenderHTML`, `RenderSummary`.
- Produces:
  - `type journeysSummaryOptions struct { Markdown bool; HTMLPath string; Note string; StreamPath string }`
  - `func parseJourneysSummaryArgs(args []string, stderr io.Writer) (journeysSummaryOptions, int)`
  - `func runJourneysSummary(args []string, stdin io.Reader, stdout, stderr io.Writer, stdoutIsTerminal bool) int`
  - `const journeysSummaryHelp string`

- [ ] **Step 1: Write CLI unit tests**

In `cmd/devtool/journeys_summary_test.go` test: default stdin compact output versus TTY/`--markdown` Markdown; `--html` writes file and still prints stdout; `--note` appears in all formats; unreadable file stderr `journeys-summary: cannot read the stream: <path>` exit 2; missing `--html`/`--note` value, unknown flag, extra positional each exit 2 with `usage:`; `--help`/`-h` stdout exit 0; malformed JSON exit 1 with diagnostic (not `usage:`); HTML write failure non-zero. In `cmd/devtool/main_test.go` assert root help and missing-subcommand list name `journeys-summary`, and `journeys-summary` is absent from cancellation-aware behavior.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./cmd/devtool -run JourneysSummary -v`
Expected: FAIL because the command is not registered.

- [ ] **Step 3: Implement the command**

Parse `[--markdown] [--html <path>] [--note <text>] [<stream>]` in order; `--help`/`-h` prints `journeysSummaryHelp` to stdout and returns 0; unknown flag/missing value/extra stream prints diagnostic plus usage line containing `usage:` to stderr and returns 2. Read named file (failure prints `journeys-summary: cannot read the stream: <path>` exit 2) or stdin. Parse; parse errors print a diagnostic and return non-zero (1). Choose Markdown when `--markdown` or `stdoutIsTerminal`, otherwise summary. Write HTML to `--html` path when set; write error returns 1. In `main.go`, add root help line, missing-subcommand list entry, and `case "journeys-summary"` that calls `runJourneysSummary(args[1:], os.Stdin, stdout, stderr, term.IsTerminal(int(os.Stdout.Fd())))`. Do not add it to `cancellationAwareCommands`. Note: `runContext` has no stdin parameter; use `os.Stdin` for this command or thread a reader only if needed.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/devtool/journeys ./cmd/devtool -run 'TestJourneys|TestHelp' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/devtool/journeys_summary.go cmd/devtool/journeys_summary_test.go cmd/devtool/main.go cmd/devtool/main_test.go
git commit -m "add devtool journeys-summary command"
```

---

### Task 4: Convert parity tests to `RunDevtool`

**Files:**
- Modify: `test/scripts/journeys_summary_test.go`

**Interfaces:**
- Consumes: `RunDevtool`, `trackDevtoolInputs`, `devtoolBinary`, `ScriptResult`, existing fixtures and report constants.
- Produces: parity coverage through the Go binary; `runJourneysSummaryTTY` starts `devtoolBinary(t)`.

- [ ] **Step 1: Convert assertions and add missing coverage**

Replace every `RunScript(..., script, args...)` with `RunDevtool(t, fixtures, nil, append([]string{"journeys-summary"}, args...)...)`. Remove the `script` variable. Keep fixture reads for cache inputs. In `runJourneysSummaryTTY`, invoke `devtoolBinary(t)` with `journeys-summary` args using the same environment isolation as `RunDevtool` (`overlayEnvironment(testutil.GitIsolationEnvironment(os.Environ()), isolatedConfigOverlay(nil))` plus `withRaceExitSleepDisabled`) and call `trackDevtoolInputs(t, repositoryRoot(t))`. Add CLI help coverage (`--help` stdout 0, root help names command) and a malformed-stream diagnostic case. Keep the HTML footer assertion updated to `devtool journeys-summary` (the fixture constants do not include footer; the existing substring `Rendered from the suite's test2json stream` still matches).

- [ ] **Step 2: Run parity tests before deleting the script**

Run: `go test ./test/scripts -run TestJourneysSummary -count=1`
Expected: PASS against the Go implementation and existing fixtures.

- [ ] **Step 3: Commit**

```bash
git add test/scripts/journeys_summary_test.go
git commit -m "run journeys-summary parity through devtool"
```

---

### Task 5: Remove the shell script and update wiring/docs

**Files:**
- Delete: `scripts/journeys-summary.sh`
- Modify: `.github/workflows/msb-suite.yml`
- Modify: `Makefile`
- Modify: `internal/devtool/changed/changed.go`
- Modify: `test/scripts/changed_targets_test.go`
- Modify: `.operator-shared/specs/testing/msb/msb-journeys.md`
- Modify: `.operator-shared/specs/ci/hosted-msb-workflows.md`
- Modify: `.operator-shared/index/cmd.md`
- Modify: `.operator-shared/index/tooling.md`
- Modify: `.operator-shared/specs/ci/quality-gates.md`
- Modify: `.operator-shared/specs/testing/shell-script-harnesses.md`
- Create: `changelog.d/<PR>.changed.md`

**Interfaces:**
- Consumes: Task 4 green parity.
- Produces: no tracked `scripts/journeys-summary.sh`; workflow and target map use the Go command.

- [ ] **Step 1: Delete the script and update callers**

Delete `scripts/journeys-summary.sh`. In `.github/workflows/msb-suite.yml` change the render step to `./scripts/devtool.sh journeys-summary --markdown --html journeys-report.html journeys.json > journeys-summary.md`, keeping `continue-on-error`. In `Makefile`, remove `journeys-summary-jq-compat` from `.PHONY` and its target/comment block; keep `journeys-summary-test` (it runs through `RunDevtool`).

- [ ] **Step 2: Update target selection mapping and expected tests**

In `internal/devtool/changed/changed.go` remove the `scripts/journeys-summary.sh` entry from `exactTargetGroups`; keep `test/scripts/journeys_summary_test.go` mapped to `journeys-summary-test`; add mapping so changes to `internal/devtool/journeys/*` and `cmd/devtool/journeys_summary.go`/`journeys_summary_test.go` select `journeys-summary-test` (alongside generic Go targets). Update `test/scripts/changed_targets_test.go` expected lists accordingly.

Run: `go test ./test/scripts -run TestChangedTargets -v`
Expected: PASS.

- [ ] **Step 3: Update docs and changelog**

Replace `scripts/journeys-summary.sh` and jq references in the listed docs with `./scripts/devtool.sh journeys-summary`, note the Go renderer, and remove the `journeys-summary-jq-compat` documentation. Add `changelog.d/<PR>.changed.md` describing the port (get `<PR>` from the opened PR number before committing).

- [ ] **Step 4: Run final acceptance**

Run:
```bash
go test ./internal/devtool/journeys ./test/scripts -run 'TestJourneys|TestChangedTargets' -count=1
make journeys-summary-test
make check
```
Expected: all PASS; `git ls-files scripts/journeys-summary.sh` is empty.

- [ ] **Step 5: Commit**

```bash
git add -A
git commit -m "port journeys-summary to devtool and remove jq dependency"
```
