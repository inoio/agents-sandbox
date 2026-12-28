#!/usr/bin/env bash
#
# journeys-summary.sh - render the harness-journey test stream as a report.
#
# Usage:
#   journeys-summary.sh [--markdown] [--html <path>] [--note <text>] [<stream>]
#
# <stream> is the line-delimited test2json stream the journeys target writes
# (`gotestsum --jsonfile`, or `go test -json`), or stdin when omitted. Its cells
# are the suite's subtests, `TestHarnessJourneys/<journey>/<harness>`. The
# markdown report goes to stdout when stdout is a terminal or `--markdown` is
# given; otherwise a compact plain-text summary goes to stdout. With `--html`
# the full markdown is written as one self-contained HTML file (inline CSS, no
# scripts), so a single GitHub artifact renders in a browser without any second
# file.
#
# The failing step and the skip reason come from the runner's own log line
# (`journey "<name>": <step>: <err>`, runner.go): test2json marks the failure
# line with OutputType "error" and its continuation with "error-continue", and a
# line without that field is matched by shape instead, so a stream from an older
# Go still renders. The step is cut at the first ": " of that line, which the
# step table's names leave unambiguous. A failure body is fenced with four tildes, so
# the launcher output it quotes cannot close the fence with its own backticks.

set -euo pipefail

suite_root=TestHarnessJourneys

usage() {
  printf 'usage: %s [--markdown] [--html <path>] [--note <text>] [<stream>]\n' "$(basename "$0")" >&2
  exit 2
}

force_markdown=0
html_path=""
note=""
stream_path=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --html)
      [[ $# -ge 2 ]] || usage
      html_path=$2
      shift 2
      ;;
    --note)
      [[ $# -ge 2 ]] || usage
      note=$2
      shift 2
      ;;
    --markdown)
      force_markdown=1
      shift
      ;;
    -h|--help)
      usage
      ;;
    -*)
      printf '%s: unknown flag: %s\n' "$(basename "$0")" "$1" >&2
      usage
      ;;
    *)
      [[ -z "$stream_path" ]] || usage
      stream_path=$1
      shift
      ;;
  esac
done

stream="$stream_path"
if [[ -z "$stream" ]]; then
  stream="$(mktemp "${TMPDIR:-/tmp}/journeys-summary.XXXXXX")"
  trap 'rm -f "$stream"' EXIT
  cat >"$stream"
fi
if [[ ! -r "$stream" ]]; then
  printf '%s: cannot read the stream: %s\n' "$(basename "$0")" "$stream" >&2
  exit 2
fi

# A cell is a subtest two segments below the suite root; a parent subtest (the
# journey, the suite itself) carries a verdict too and must not be read as one.
# The detail is the cell's last `journey "<name>": <rest>` log line, whose rest
# carries the failing step and its error, or the skip reason — a skip reason is
# kept whole (its own text may hold a colon).
#
# The program runs on the CI runner's jq, not only on a dev host's: jq 1.7
# (ubuntu-24.04) parses `A // B as $x | …` and `A > B as $x | …` as `A // (B as
# $x | …)` and rejects a bare comparison as an object value (`{a: x > 0}`), so
# every `as` binding's value and every comparison inside an object is
# parenthesized. Both forms are no-ops on 1.8.
report="$(jq -s --arg root "$suite_root" '
  def verdicts: [.[] | select(.Action == "pass" or .Action == "fail" or .Action == "skip")];
  def verdict: verdicts | last // {};
  def rest: (.Output // "") | capture("journey \"(?<name>[^\"]*)\": (?<rest>.*)")? | .rest;
  def body:
    (. as $events
     | ($events
        | map(select((.OutputType // "log") == "error" or (.OutputType // "log") == "error-continue") | .Output))
     | if length > 0 then .
       else ($events | map(select(.Action == "output" and (.OutputType // "log") == "log") | .Output) | .[-12:])
       end
     | map(sub("^    ([A-Za-z0-9_./-]+\\.go:[0-9]+: )?"; ""))
     | join(""));
  def duration:
    if . == null then "-"
    elif . < 1 then "\((. * 1000) | round)ms"
    elif . < 60 then "\(. | round)s"
    elif . < 3600 then "\(. / 60 | floor)m \((. - ((. / 60 | floor) * 60)) | round)s"
    else "\(. / 3600 | floor)h \(((. - ((. / 3600 | floor) * 3600)) / 60) | floor)m"
    end;
  # A cell is a subtest two segments below the suite root. Everything else is
  # "outside": the suite root, a journey (one segment below it), the package, and
  # a sibling test in the same package — the target runs the other tests of that
  # package too when no JOURNEY/HARNESS narrows it, and a failing sibling must keep
  # its diagnostic. None of those is a cell, so they stay out of the cell count.
  def is_cell:
    (.Test != null)
    and (.Test | startswith($root + "/"))
    and (((.Test | split("/")) | length) == 3);
  def outside_cells: (is_cell | not);
  def package_verdict: [.[] | select(.Test == null and (.Action == "pass" or .Action == "fail"))];
  def root_verdict: [.[] | select(.Test == $root and (.Action == "pass" or .Action == "fail" or .Action == "skip"))];
  (([.[] | select(.Test == $root and (.Action == "pass" or .Action == "fail"))] | last | .Elapsed)
   // ([.[] | select(.Test == null and (.Action == "pass" or .Action == "fail"))] | last | .Elapsed)
   // null) as $wall
  | (
      [ to_entries[]
        | select(.value | is_cell)
        | {index: .key, event: .value} ]
      | group_by(.event.Test)
      | map(
          map(.event) as $events
          | ($events | verdict) as $cell
          | ($cell.Action // "pending") as $action
          | ($events | map(select(.Action == "output") | rest) | map(select(. != null)) | last) as $detail
          | {
              order: (map(.index) | min),
              journey: ($events[0].Test | split("/")[1]),
              harness: ($events[0].Test | split("/")[2]),
              action: $action,
              duration: (($cell.Elapsed // null) | duration),
              detail: ($detail // ""),
              step: (if $action == "fail" then ((($detail // "") | split(": ") | first) // "") else ($detail // "") end),
              body: ($events | body)
            }
        )
      | sort_by(.order)
    ) as $cells
  | (package_verdict | last) as $packageEvent
  | (root_verdict | last) as $suiteEvent
  | ([.[] | select(.Action == "build-output") | .Output]) as $build
  | {
      # A run is incomplete when the package never reported, a cell has no
      # verdict, or `go test` failed at the package while the suite never
      # reported its own verdict (a cleanup or timeout kill after the cells
      # passed). A build failure explains itself and is not an interrupted run.
      incomplete: (
        ($packageEvent == null)
        or (([$cells[] | select(.action == "pending")] | length) > 0)
        or (($build | length) == 0
            and ($packageEvent != null) and ($packageEvent.Action == "fail")
            and ($suiteEvent == null))
      ),
      buildOutput: $build,
      suite: {
        action: (($packageEvent.Action // $suiteEvent.Action) // "none"),
        body: ([.[] | select(outside_cells)] | body)
      },
      wall: $wall,
      wallText: ($wall | duration),
      cells: $cells
    }
' "$stream")"

markdown_report() {
  jq -r --arg note "$note" '
    . as $report
    | def status_text: if . == "pass" then "\u2705 passed"
                 elif . == "fail" then "\u274c failed"
                 elif . == "skip" then "\u23ed\ufe0f skipped"
                 else "\u26a0\ufe0f no result" end;
      def cell: gsub("\\|"; "\\|") | gsub("\n"; " ");
      def total:
        if ($report.cells | length) == 0 then "**No journey cell ran**"
        else
          ([$report.cells[] | select(.action == "pass")] | length) as $passed
          | ([$report.cells[] | select(.action == "fail")] | length) as $failed
          | ([$report.cells[] | select(.action == "skip")] | length) as $skipped
          | ([$report.cells[] | select(.action == "pending")] | length) as $pending
          | "**\($report.cells | length) cell\(if ($report.cells | length) == 1 then "" else "s" end): \($passed) passed, \($failed) failed, \($skipped) skipped"
            + (if $pending > 0 then ", \($pending) with no result" else "" end)
            + "**" + (if $report.wall == null then "" else " in \($report.wallText)" end)
        end;
      def broken: [$report.cells[] | select(.action == "fail" or .action == "pending")];
      def suite_failure:
        ($report.suite.action == "fail")
        and (([$report.cells[] | select(.action == "fail")] | length) == 0)
        and (($report.buildOutput | length) == 0);
      def journeys:
        [$report.cells[] | .journey]
        | reduce .[] as $journey ([]; if index($journey) then . else . + [$journey] end);
      "## Harness journeys\n",
      (total + "\n"),
      (if $note == "" then empty else "\n> \u26a0\ufe0f " + $note + "\n" end),
      (if $report.incomplete then
         "\n> \u26a0\ufe0f The suite did not report a complete result (an interrupted or timed-out run), so the report may be missing what came after.\n"
       else empty end),
      ($report.buildOutput | select(length > 0)
        | "\nThe suite did not build:\n\n~~~~\n" + join("") + "~~~~\n"),
      (if suite_failure and (($report.suite.body | length) > 0)
       then "\n### The run failed outside the cells\n\n<details>\n<summary>The package or the suite reported the failure, not a journey cell</summary>\n\n~~~~\n" + $report.suite.body + "~~~~\n\n</details>"
       else empty end),
      ( journeys
        | .[] as $journey
        | ( "\n### \($journey)\n\n| Harness | Result | Duration | Detail |\n| --- | --- | --- | --- |",
            ( $report.cells[]
              | select(.journey == $journey)
              | "| \(.harness | cell) | \(.action | status_text) | \(.duration) | \(.step | cell) |" ) )
      ),
      (broken | select(length > 0) | "\n### Failures\n"),
      (broken[] | "\n<details>\n<summary><b>\(.journey | cell) / \(.harness | cell)</b> - \(if .action == "pending" then "\u26a0\ufe0f no result" elif .step == "" then "failed" else (.step | cell) end)</summary>\n\n~~~~\n\(.body)~~~~\n\n</details>")
  ' <<<"$report"
}

html_report() {
  jq -r --arg note "$note" '
    . as $report
    | def status_text: if . == "pass" then "\u2705 passed"
                 elif . == "fail" then "\u274c failed"
                 elif . == "skip" then "\u23ed\ufe0f skipped"
                 else "\u26a0\ufe0f no result" end;
      def css_class: if . == "pass" then "pass" elif . == "skip" then "skip" else "bad" end;
      def broken: [$report.cells[] | select(.action == "fail" or .action == "pending")];
      def suite_failure:
        ($report.suite.action == "fail")
        and (([$report.cells[] | select(.action == "fail")] | length) == 0)
        and (($report.buildOutput | length) == 0);
      def total:
        if ($report.cells | length) == 0 then "No journey cell ran"
        else
          ([$report.cells[] | select(.action == "pass")] | length) as $passed
          | ([$report.cells[] | select(.action == "fail")] | length) as $failed
          | ([$report.cells[] | select(.action == "skip")] | length) as $skipped
          | ([$report.cells[] | select(.action == "pending")] | length) as $pending
          | "\($report.cells | length) cell\(if ($report.cells | length) == 1 then "" else "s" end): \($passed) passed, \($failed) failed, \($skipped) skipped"
            + (if $pending > 0 then ", \($pending) with no result" else "" end)
        end;
      def journeys:
        [$report.cells[] | .journey]
        | reduce .[] as $journey ([]; if index($journey) then . else . + [$journey] end);
      "<!DOCTYPE html>\n<html lang=\"en\">\n<head>\n<meta charset=\"utf-8\">\n<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n<title>Harness journeys</title>\n<style>\n",
      "body{margin:0 auto;max-width:64rem;padding:1.5rem;font:16px/1.5 system-ui,-apple-system,\"Segoe UI\",sans-serif;}\n",
      "h1{font-size:1.5rem}h2{font-size:1.15rem;margin-top:2rem}\n",
      "table{border-collapse:collapse;width:100%;margin:.5rem 0}\n",
      "th,td{border:1px solid #d0d7de;padding:.35rem .6rem;text-align:left;vertical-align:top}\n",
      "th{background:#f6f8fa}td.result{white-space:nowrap}\n",
      "td.pass{color:#1a7f37}td.bad{color:#cf222e}td.skip{color:#59636e}\n",
      "pre{overflow-x:auto;padding:.75rem;background:#f6f8fa;border:1px solid #d0d7de;border-radius:6px}\n",
      "details{margin:.5rem 0 1rem}summary{cursor:pointer;font-weight:600}\n",
      ".note{padding:.6rem .8rem;border-left:4px solid #d4a72c;background:#fff8c5}\n",
      "footer{margin-top:2rem;color:#59636e;font-size:.85rem}\n",
      "@media(prefers-color-scheme:dark){body{background:#0d1117;color:#e6edf3}th,td,pre{border-color:#30363d}th,pre{background:#161b22}td.pass{color:#3fb950}td.bad{color:#f85149}.note{background:#3b2e00;color:#e6edf3}}\n",
      "</style>\n</head>\n<body>\n<h1>Harness journeys</h1>\n",
      "<p>\(total)\(if $report.wall == null then "" else " - " + $report.wallText end)</p>\n",
      (if $note == "" then empty else "\n<p class=\"note\">\u26a0\ufe0f " + ($note | @html) + "</p>\n" end),
      (if $report.incomplete then
         "\n<p class=\"note\">\u26a0\ufe0f The suite did not report a complete result (an interrupted or timed-out run), so the report may be missing what came after.</p>\n"
       else empty end),
      ($report.buildOutput | select(length > 0)
        | "\n<h2>The suite did not build</h2>\n<pre>\(join("") | @html)</pre>\n"),
      (if suite_failure and (($report.suite.body | length) > 0)
       then "\n<section>\n<h2>The run failed outside the cells</h2>\n<details>\n<summary>The package or the suite reported the failure, not a journey cell</summary>\n<pre>" + ($report.suite.body | @html) + "</pre>\n</details>\n</section>"
       else empty end),
      ( journeys
        | .[] as $journey
        | ( "\n<section>\n<h2>\($journey | @html)</h2>\n<table>\n<tr><th>Harness</th><th>Result</th><th>Duration</th><th>Detail</th></tr>",
            ( $report.cells[]
              | select(.journey == $journey)
              | "<tr><td>\(.harness | @html)</td><td class=\"result \(.action | css_class)\">\(.action | status_text)</td><td>\(.duration)</td><td>\(.step | @html)</td></tr>" ),
            "</table>\n</section>" ) )
      ,
      (broken | select(length > 0) | "\n<section>\n<h2>Failures</h2>"),
      (broken[] | "<details>\n<summary>\(.journey | @html) / \(.harness | @html)\(if .action == "pending" then " - \u26a0\ufe0f no result" elif .step != "" then " - " + (.step | @html) else "" end)</summary>\n<pre>\(.body | @html)</pre>\n</details>"),
      (broken | select(length > 0) | "</section>"),
      "\n<footer>Rendered from the suite'\''s test2json stream by scripts/journeys-summary.sh.</footer>\n</body>\n</html>"
  ' <<<"$report"
}

summary_report() {
  jq -r --arg note "$note" '
    . as $report
    | def broken: [$report.cells[] | select(.action == "fail" or .action == "pending")];
      def count_line:
        if ($report.cells | length) == 0 then "journeys: no journey cell ran"
        else
          ([$report.cells[] | select(.action == "pass")] | length) as $passed
          | ([$report.cells[] | select(.action == "fail")] | length) as $failed
          | ([$report.cells[] | select(.action == "skip")] | length) as $skipped
          | ([$report.cells[] | select(.action == "pending")] | length) as $pending
          | "journeys: \($report.cells | length) cell\(if ($report.cells | length) == 1 then "" else "s" end): \($passed) passed, \($failed) failed, \($skipped) skipped"
            + (if $pending > 0 then ", \($pending) no result" else "" end)
            + (if $report.wall == null then "" else " in \($report.wallText)" end)
        end;
      def suite_failure:
        ($report.suite.action == "fail")
        and (([$report.cells[] | select(.action == "fail")] | length) == 0)
        and (($report.buildOutput | length) == 0);
    count_line,
    (if $note == "" then empty else "journeys: warning: " + $note end),
    (if $report.incomplete then "journeys: warning: the suite did not report a complete result" else empty end),
    ($report.buildOutput | select(length > 0)
      | "journeys: the suite did not build:\n" + (join("") | sub("\n$"; ""))),
    (if suite_failure and (($report.suite.body | length) > 0) then "journeys: the run failed outside the cells" else empty end),
    (broken[]
      | if .action == "pending" then "journeys: no result \(.journey)/\(.harness)"
        elif .step == "" then "journeys: fail \(.journey)/\(.harness)"
        else "journeys: fail \(.journey)/\(.harness): \(.step)" end)
  ' <<<"$report"
}

if (( force_markdown )) || [[ -t 1 ]]; then
  markdown_report
else
  summary_report
fi
if [[ -n "$html_path" ]]; then
  html_report >"$html_path"
fi
