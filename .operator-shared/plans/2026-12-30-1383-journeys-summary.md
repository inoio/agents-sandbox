---
description: 'Implementation spec for #1383 slice 1: port scripts/journeys-summary.sh to devtool journeys-summary with one Go report model and parity tests.'
read_if: 'Implementing #1383 or devtool journeys-summary; msb-suite journeys report, test2json cells, Markdown/HTML/compact renderers.'
---

# Port `journeys-summary.sh` to `devtool journeys-summary` (#1383, slice 1)

Part of [#1380](https://github.com/inoio/agents-sandbox/issues/1380). This slice is self-contained: no new shared devtool
package is needed, and it can land independently of the other #1383 slices.

## Goal

Replace the three duplicated jq report definitions in `scripts/journeys-summary.sh` with one Go report model and three
renderers behind `devtool journeys-summary`. Remove the jq runtime dependency from the msb journeys report path.

## Contract

Command: `devtool journeys-summary [--markdown] [--html <path>] [--note <text>] [<stream>]`

- `<stream>` is a test2json file; when omitted read stdin. Read failure: stderr
  `journeys-summary: cannot read the stream: <path>`, exit 2.
- `--html` and `--note` require a value; at most one positional stream; unknown flag/extra argument is a usage error on
  stderr containing `usage:`, exit 2. `-h`/`--help` prints help to stdout and exits 0.
- stdout is the Markdown report when `--markdown` is given or stdout is a terminal
  (`golang.org/x/term.IsTerminal(int(os.Stdout.Fd()))`); otherwise the compact plain-text summary.
- `--html <path>` writes the self-contained HTML report (inline CSS, no `<script>`, `<link>`, or `src=` attributes) in
  addition to stdout. `--note` appears in all three formats.
- Output bytes must match the current script for the existing fixtures, except the HTML footer names
  `devtool journeys-summary` instead of the deleted script.
- Malformed JSON lines are a non-zero operational error with a diagnostic, not a usage error.
- Do not add the command to `cancellationAwareCommands`.

### Parsed report

Define the report model from the current jq logic:

- Cells are events whose `Test` is `TestHarnessJourneys/<journey>/<harness>` (exactly three `/`-segments). Group by
  `Test`, preserve first-appearance order, and use the last `pass`/`fail`/`skip` verdict; no verdict is `pending`.
- Cell detail is the last output event matching `journey "<name>": <rest>`, keeping `<rest>` whole (skip reasons may
  contain colons). Failure `step` is the text before the first `: ` of detail; for non-failure actions, detail.
- Duration formatting: null is `-`; `<1` is rounded milliseconds; `<60` rounded seconds; `<3600` is
  `<floor(seconds/60)>m <round(remainder)>s`; otherwise `<floor(seconds/3600)>h <floor(remaining minutes)>m`. Use Go
  `math.Round` (away from zero) and test boundaries.
- Body is the concatenation of `error`/`error-continue` outputs when present, else the last 12 log outputs, with Go
  file/line prefixes matching the current jq regex removed (`^    ([A-Za-z0-9_./-]+\.go:[0-9]+: )?`).
- Package verdict is the last top-level `Test == null` `pass`/`fail`; suite verdict is the last
  `Test == "TestHarnessJourneys"` `pass`/`fail`/`skip`; build output is all `build-output` events.
- `incomplete` is true when there is no package verdict, a cell is pending, or the package failed with no suite verdict
  and no build output.
- Suite action is `package.action`, else suite action, else `none`; suite body is the body over all non-cell events.
- Wall time is the last root `Test == "TestHarnessJourneys"` pass/fail elapsed, else the last package pass/fail elapsed,
  else null.
- Markdown escaping: `|` -> `\|`, newline -> space for table cells; use a quadruple-tilde code fence for failure bodies.
- HTML escaping must match jq `@html`: `&` `&amp;`, `<` `&lt;`, `>` `&gt;`, `"` `&quot;`, `'` `&apos;`. Use
  `html/template` or a custom escaper that emits those exact entities.
- Status labels: `✅ passed`, `❌ failed`, `⏭️ skipped`, `⚠️ no result`; warning prefix `⚠️ `; singular/plural `cell(s)`.

## Implementation shape

- Create `internal/devtool/journeys/`:
  - `stream.go` — test2json event decoding and report aggregation (`Parse(io.Reader) (Report, error)`).
  - `render.go` — `RenderMarkdown`, `RenderHTML`, `RenderSummary` over the same `Report`; shared status, totals,
    journeys, broken-cell and suite-failure helpers.
  - `*_test.go` — unit tests for parser/renderer boundaries: duration thresholds, escaping, event ordering, pending
    cells, outside-cell body, malformed stream, HTML standalone constraints.
- Create `cmd/devtool/journeys_summary.go` with the options parser, help text, TTY check, file/stdin read, HTML file write
  and exit statuses.
- Register `journeys-summary` in `cmd/devtool/main.go` (root help, missing-subcommand list, switch). No context
  cancellation entry.

## Tests and parity

- Convert every case in `test/scripts/journeys_summary_test.go` from `RunScript` to `RunDevtool`. Keep the fixture reads
  (test-cache inputs), expected Markdown/compact constants, HTML escaping/no-script checks, note propagation, stdin case
  and unreadable/usage cases. The pty TTY test must start `devtoolBinary(t)` with the same pty helper and
  `trackDevtoolInputs`.
- Add CLI help coverage (`journeys-summary --help` exits 0, root help names it) and a malformed-stream diagnostic test.
- `RunDevtool` plus `trackDevtoolInputs` is the parity oracle; do not retain the shell script as a fallback.

## Wiring and docs

- Delete `scripts/journeys-summary.sh` after parity passes.
- `.github/workflows/msb-suite.yml`: render step calls
  `./scripts/devtool.sh journeys-summary --markdown --html journeys-report.html journeys.json > journeys-summary.md`
  (the job already has `actions/setup-go`). Keep the step advisory (`continue-on-error`).
- `Makefile`: remove the obsolete `journeys-summary-jq-compat` target and `.PHONY` entry; update comments and keep
  `journeys-summary-test`.
- `internal/devtool/changed/changed.go`: remove the script target map entry; map the new Go files/tests to
  `journeys-summary-test` and preserve shell-free selection. Update `test/scripts/changed_targets_test.go` expected lists.
- Update references in `.operator-shared/specs/testing/msb/msb-journeys.md`,
  `.operator-shared/specs/ci/hosted-msb-workflows.md`, `.operator-shared/index/cmd.md`,
  `.operator-shared/index/tooling.md`, `.operator-shared/specs/ci/quality-gates.md` and
  `.operator-shared/specs/testing/shell-script-harnesses.md`.
- Add `changelog.d/<PR>.changed.md`.

## Acceptance

- `go test ./internal/devtool/journeys ./test/scripts -run 'TestJourneys|TestChangedTargets'`
- `make journeys-summary-test` and `make check`
- No tracked `scripts/journeys-summary.sh` and no jq requirement in the report path.

## Non-goals

- Changing report layout, cell semantics, or msb workflow advisory behavior.
- Porting `ci/event-base.sh` (it stays in bash; see the #1383 decision).
