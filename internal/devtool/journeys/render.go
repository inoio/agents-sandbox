package journeys

import (
	"fmt"
	"strings"
)

var htmlEscaper = strings.NewReplacer(
	"&", "&amp;",
	"<", "&lt;",
	">", "&gt;",
	`"`, "&quot;",
	"'", "&apos;",
)

func escapeHTML(value string) string {
	return htmlEscaper.Replace(value)
}

func statusText(action string) string {
	switch action {
	case actionPass:
		return "✅ passed"
	case actionFail:
		return "❌ failed"
	case actionSkip:
		return "⏭️ skipped"
	default:
		return "⚠️ no result"
	}
}

func cssClass(action string) string {
	switch action {
	case actionPass:
		return "pass"
	case actionSkip:
		return "skip"
	default:
		return "bad"
	}
}

type cellCounts struct {
	total   int
	passed  int
	failed  int
	skipped int
	pending int
}

func countCells(report Report) cellCounts {
	counts := cellCounts{
		total: len(report.Cells), passed: 0, failed: 0, skipped: 0, pending: 0,
	}
	for _, cell := range report.Cells {
		switch cell.Action {
		case actionPass:
			counts.passed++
		case actionFail:
			counts.failed++
		case actionSkip:
			counts.skipped++
		case actionPending:
			counts.pending++
		}
	}
	return counts
}

func suiteFailure(report Report) bool {
	return report.Suite.Action == actionFail &&
		countCells(report).failed == 0 &&
		len(report.BuildOutput) == 0
}

func brokenCells(report Report) []Cell {
	var broken []Cell
	for _, cell := range report.Cells {
		if cell.Action == actionFail || cell.Action == actionPending {
			broken = append(broken, cell)
		}
	}
	return broken
}

func uniqueJourneys(report Report) []string {
	var journeys []string
	seen := map[string]bool{}
	for _, cell := range report.Cells {
		if seen[cell.Journey] {
			continue
		}
		seen[cell.Journey] = true
		journeys = append(journeys, cell.Journey)
	}
	return journeys
}

func cellEscape(value string) string {
	return strings.ReplaceAll(strings.ReplaceAll(value, "|", `\|`), "\n", " ")
}

func countSuffix(count int) string {
	if count == 1 {
		return "cell"
	}
	return "cells"
}

func appendOutput(builder *strings.Builder, value string) {
	builder.WriteString(value)
	builder.WriteByte('\n')
}

func markdownTotal(report Report) string {
	counts := countCells(report)
	if counts.total == 0 {
		return "**No journey cell ran**"
	}
	total := fmt.Sprintf("**%d %s: %d passed, %d failed, %d skipped",
		counts.total, countSuffix(counts.total), counts.passed, counts.failed, counts.skipped)
	if counts.pending > 0 {
		total += fmt.Sprintf(", %d with no result", counts.pending)
	}
	total += "**"
	if report.Wall != nil {
		total += " in " + report.WallText
	}
	return total
}

func hasBuildTimings(report Report) bool {
	return len(report.Builds) > 0 || report.FirstCell != ""
}

func writeMarkdownBuilds(builder *strings.Builder, report Report) {
	if !hasBuildTimings(report) {
		return
	}
	appendOutput(builder, "\n### Build timings")
	if report.FirstCell != "" {
		appendOutput(builder, "\nFirst journey cell started "+report.FirstCell+" after suite start.\n")
	}
	if len(report.Builds) > 0 {
		appendOutput(builder, "\n| Harness | Project | Duration |\n| --- | --- | --- |")
		for _, build := range report.Builds {
			appendOutput(
				builder,
				"| "+cellEscape(build.Agent)+" | "+cellEscape(build.Project)+" | "+cellEscape(build.Duration)+" |",
			)
		}
		appendOutput(builder, "")
	}
}

func writeMarkdownJourneys(builder *strings.Builder, report Report) {
	for _, journey := range uniqueJourneys(report) {
		appendOutput(
			builder,
			"\n### "+journey+"\n\n| Harness | Result | Duration | Detail |\n| --- | --- | --- | --- |",
		)
		for _, cell := range report.Cells {
			if cell.Journey != journey {
				continue
			}
			appendOutput(
				builder,
				"| "+cellEscape(cell.Harness)+" | "+statusText(cell.Action)+" | "+
					cell.Duration+" | "+cellEscape(cell.Step)+" |",
			)
		}
	}
}

func writeMarkdownFailures(builder *strings.Builder, report Report) {
	broken := brokenCells(report)
	if len(broken) > 0 {
		appendOutput(builder, "\n### Failures\n")
	}
	for _, cell := range broken {
		label := "failed"
		if cell.Action == actionPending {
			label = "⚠️ no result"
		} else if cell.Step != "" {
			label = cellEscape(cell.Step)
		}
		appendOutput(
			builder,
			"\n<details>\n<summary><b>"+cellEscape(cell.Journey)+" / "+
				cellEscape(cell.Harness)+"</b> - "+label+"</summary>\n\n~~~~\n"+
				cell.Body+"~~~~\n\n</details>",
		)
	}
}

// RenderMarkdown renders the long Markdown report.
func RenderMarkdown(report Report, note string) string {
	var builder strings.Builder

	appendOutput(&builder, "## Harness journeys\n")
	appendOutput(&builder, markdownTotal(report)+"\n")
	if note != "" {
		appendOutput(&builder, "\n> ⚠️ "+note+"\n")
	}
	if report.Incomplete {
		appendOutput(
			&builder,
			"\n> ⚠️ The suite did not report a complete result (an interrupted or timed-out run), so the report may be missing what came after.\n",
		)
	}
	if len(report.BuildOutput) > 0 {
		appendOutput(
			&builder,
			"\nThe suite did not build:\n\n~~~~\n"+strings.Join(report.BuildOutput, "")+"~~~~\n",
		)
	}
	if suiteFailure(report) && len(report.Suite.Body) > 0 {
		appendOutput(
			&builder,
			"\n### The run failed outside the cells\n\n<details>\n<summary>The package or the suite reported the failure, not a journey cell</summary>\n\n~~~~\n"+
				report.Suite.Body+"~~~~\n\n</details>",
		)
	}
	writeMarkdownBuilds(&builder, report)
	writeMarkdownJourneys(&builder, report)
	writeMarkdownFailures(&builder, report)
	return builder.String()
}

var htmlStyleLines = []string{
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
}

func writeHTMLStyles(builder *strings.Builder) {
	for _, line := range htmlStyleLines {
		appendOutput(builder, line)
	}
}

func htmlCountLine(report Report) string {
	counts := countCells(report)
	if counts.total == 0 {
		return "No journey cell ran"
	}
	line := fmt.Sprintf("%d %s: %d passed, %d failed, %d skipped",
		counts.total, countSuffix(counts.total), counts.passed, counts.failed, counts.skipped)
	if counts.pending > 0 {
		line += fmt.Sprintf(", %d with no result", counts.pending)
	}
	return line
}

func writeHTMLBuilds(builder *strings.Builder, report Report) {
	if !hasBuildTimings(report) {
		return
	}
	appendOutput(builder, "\n<section>\n<h2>Build timings</h2>")
	if report.FirstCell != "" {
		appendOutput(
			builder,
			"<p>First journey cell started "+escapeHTML(report.FirstCell)+" after suite start.</p>",
		)
	}
	if len(report.Builds) > 0 {
		appendOutput(builder, "<table>\n<tr><th>Harness</th><th>Project</th><th>Duration</th></tr>")
		for _, build := range report.Builds {
			appendOutput(
				builder,
				"<tr><td>"+escapeHTML(build.Agent)+"</td><td>"+escapeHTML(build.Project)+
					"</td><td>"+escapeHTML(build.Duration)+"</td></tr>",
			)
		}
		appendOutput(builder, "</table>")
	}
	appendOutput(builder, "</section>")
}

func writeHTMLJourneys(builder *strings.Builder, report Report) {
	for _, journey := range uniqueJourneys(report) {
		appendOutput(
			builder,
			"\n<section>\n<h2>"+escapeHTML(
				journey,
			)+"</h2>\n<table>\n<tr><th>Harness</th><th>Result</th><th>Duration</th><th>Detail</th></tr>",
		)
		for _, cell := range report.Cells {
			if cell.Journey != journey {
				continue
			}
			appendOutput(
				builder,
				"<tr><td>"+escapeHTML(cell.Harness)+"</td><td class=\"result "+
					cssClass(cell.Action)+"\">"+statusText(cell.Action)+"</td><td>"+
					cell.Duration+"</td><td>"+escapeHTML(cell.Step)+"</td></tr>",
			)
		}
		appendOutput(builder, "</table>\n</section>")
	}
}

func writeHTMLFailures(builder *strings.Builder, report Report) {
	broken := brokenCells(report)
	if len(broken) > 0 {
		appendOutput(builder, "\n<section>\n<h2>Failures</h2>")
	}
	for _, cell := range broken {
		label := ""
		if cell.Action == actionPending {
			label = " - ⚠️ no result"
		} else if cell.Step != "" {
			label = " - " + escapeHTML(cell.Step)
		}
		appendOutput(
			builder,
			"<details>\n<summary>"+escapeHTML(cell.Journey)+" / "+
				escapeHTML(cell.Harness)+label+"</summary>\n<pre>"+
				escapeHTML(cell.Body)+"</pre>\n</details>",
		)
	}
	if len(broken) > 0 {
		appendOutput(builder, "</section>")
	}
}

// RenderHTML renders the self-contained HTML report.
func RenderHTML(report Report, note string) string {
	var builder strings.Builder

	appendOutput(
		&builder,
		"<!DOCTYPE html>\n<html lang=\"en\">\n<head>\n<meta charset=\"utf-8\">\n<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n<title>Harness journeys</title>\n<style>\n",
	)
	writeHTMLStyles(&builder)
	appendOutput(&builder, "</style>\n</head>\n<body>\n<h1>Harness journeys</h1>\n")

	wall := ""
	if report.Wall != nil {
		wall = " - " + report.WallText
	}
	appendOutput(&builder, "<p>"+htmlCountLine(report)+wall+"</p>\n")
	if note != "" {
		appendOutput(&builder, "\n<p class=\"note\">⚠️ "+escapeHTML(note)+"</p>\n")
	}
	if report.Incomplete {
		appendOutput(
			&builder,
			"\n<p class=\"note\">⚠️ The suite did not report a complete result (an interrupted or timed-out run), so the report may be missing what came after.</p>\n",
		)
	}
	if len(report.BuildOutput) > 0 {
		appendOutput(
			&builder,
			"\n<h2>The suite did not build</h2>\n<pre>"+
				escapeHTML(strings.Join(report.BuildOutput, ""))+"</pre>\n",
		)
	}
	if suiteFailure(report) && len(report.Suite.Body) > 0 {
		appendOutput(
			&builder,
			"\n<section>\n<h2>The run failed outside the cells</h2>\n<details>\n<summary>The package or the suite reported the failure, not a journey cell</summary>\n<pre>"+
				escapeHTML(
					report.Suite.Body,
				)+"</pre>\n</details>\n</section>",
		)
	}
	writeHTMLBuilds(&builder, report)
	writeHTMLJourneys(&builder, report)
	writeHTMLFailures(&builder, report)
	appendOutput(
		&builder,
		"\n<footer>Rendered from the suite's test2json stream by devtool journeys-summary.</footer>\n</body>\n</html>",
	)
	return builder.String()
}

// RenderSummary renders the compact plain-text summary.
func RenderSummary(report Report, note string) string {
	var builder strings.Builder

	counts := countCells(report)
	if counts.total == 0 {
		appendOutput(&builder, "journeys: no journey cell ran")
	} else {
		line := fmt.Sprintf("journeys: %d %s: %d passed, %d failed, %d skipped",
			counts.total, countSuffix(counts.total), counts.passed, counts.failed, counts.skipped)
		if counts.pending > 0 {
			line += fmt.Sprintf(", %d no result", counts.pending)
		}
		if report.Wall != nil {
			line += " in " + report.WallText
		}
		appendOutput(&builder, line)
	}
	if note != "" {
		appendOutput(&builder, "journeys: warning: "+note)
	}
	if report.Incomplete {
		appendOutput(&builder, "journeys: warning: the suite did not report a complete result")
	}
	if len(report.BuildOutput) > 0 {
		appendOutput(
			&builder,
			"journeys: the suite did not build:\n"+
				strings.TrimSuffix(strings.Join(report.BuildOutput, ""), "\n"),
		)
	}
	if suiteFailure(report) && len(report.Suite.Body) > 0 {
		appendOutput(&builder, "journeys: the run failed outside the cells")
	}
	for _, build := range report.Builds {
		appendOutput(
			&builder,
			"journeys: build "+build.Agent+" image for project "+build.Project+" in "+build.Duration,
		)
	}
	if report.FirstCell != "" {
		appendOutput(&builder, "journeys: first cell "+report.FirstCell+" after suite start")
	}
	for _, cell := range brokenCells(report) {
		switch {
		case cell.Action == actionPending:
			appendOutput(&builder, "journeys: no result "+cell.Journey+"/"+cell.Harness)
		case cell.Step == "":
			appendOutput(&builder, "journeys: fail "+cell.Journey+"/"+cell.Harness)
		default:
			appendOutput(
				&builder,
				"journeys: fail "+cell.Journey+"/"+cell.Harness+": "+cell.Step,
			)
		}
	}
	return builder.String()
}
