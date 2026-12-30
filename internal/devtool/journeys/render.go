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
	case "pass":
		return "✅ passed"
	case "fail":
		return "❌ failed"
	case "skip":
		return "⏭️ skipped"
	default:
		return "⚠️ no result"
	}
}

func cssClass(action string) string {
	switch action {
	case "pass":
		return "pass"
	case "skip":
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
	counts := cellCounts{total: len(report.Cells)}
	for _, cell := range report.Cells {
		switch cell.Action {
		case "pass":
			counts.passed++
		case "fail":
			counts.failed++
		case "skip":
			counts.skipped++
		case "pending":
			counts.pending++
		}
	}
	return counts
}

func suiteFailure(report Report) bool {
	return report.Suite.Action == "fail" &&
		countCells(report).failed == 0 &&
		len(report.BuildOutput) == 0
}

func brokenCells(report Report) []Cell {
	var broken []Cell
	for _, cell := range report.Cells {
		if cell.Action == "fail" || cell.Action == "pending" {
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

// RenderMarkdown renders the long Markdown report.
func RenderMarkdown(report Report, note string) string {
	var builder strings.Builder
	write := func(value string) {
		builder.WriteString(value)
		builder.WriteByte('\n')
	}

	write("## Harness journeys\n")
	counts := countCells(report)
	var total string
	if counts.total == 0 {
		total = "**No journey cell ran**"
	} else {
		total = fmt.Sprintf("**%d %s: %d passed, %d failed, %d skipped",
			counts.total, countSuffix(counts.total), counts.passed, counts.failed, counts.skipped)
		if counts.pending > 0 {
			total += fmt.Sprintf(", %d with no result", counts.pending)
		}
		total += "**"
		if report.Wall != nil {
			total += " in " + report.WallText
		}
	}
	write(total + "\n")
	if note != "" {
		write("\n> ⚠️ " + note + "\n")
	}
	if report.Incomplete {
		write("\n> ⚠️ The suite did not report a complete result (an interrupted or timed-out run), so the report may be missing what came after.\n")
	}
	if len(report.BuildOutput) > 0 {
		write("\nThe suite did not build:\n\n~~~~\n" + strings.Join(report.BuildOutput, "") + "~~~~\n")
	}
	if suiteFailure(report) && len(report.Suite.Body) > 0 {
		write("\n### The run failed outside the cells\n\n<details>\n<summary>The package or the suite reported the failure, not a journey cell</summary>\n\n~~~~\n" + report.Suite.Body + "~~~~\n\n</details>")
	}
	for _, journey := range uniqueJourneys(report) {
		write("\n### " + journey + "\n\n| Harness | Result | Duration | Detail |\n| --- | --- | --- | --- |")
		for _, cell := range report.Cells {
			if cell.Journey != journey {
				continue
			}
			write("| " + cellEscape(cell.Harness) + " | " + statusText(cell.Action) + " | " + cell.Duration + " | " + cellEscape(cell.Step) + " |")
		}
	}
	broken := brokenCells(report)
	if len(broken) > 0 {
		write("\n### Failures\n")
	}
	for _, cell := range broken {
		label := "failed"
		if cell.Action == "pending" {
			label = "⚠️ no result"
		} else if cell.Step != "" {
			label = cellEscape(cell.Step)
		}
		write("\n<details>\n<summary><b>" + cellEscape(cell.Journey) + " / " + cellEscape(cell.Harness) + "</b> - " + label + "</summary>\n\n~~~~\n" + cell.Body + "~~~~\n\n</details>")
	}
	return builder.String()
}

// RenderHTML renders the self-contained HTML report.
func RenderHTML(report Report, note string) string {
	var builder strings.Builder
	write := func(value string) {
		builder.WriteString(value)
		builder.WriteByte('\n')
	}

	write("<!DOCTYPE html>\n<html lang=\"en\">\n<head>\n<meta charset=\"utf-8\">\n<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n<title>Harness journeys</title>\n<style>\n")
	write("body{margin:0 auto;max-width:64rem;padding:1.5rem;font:16px/1.5 system-ui,-apple-system,\"Segoe UI\",sans-serif;}\n")
	write("h1{font-size:1.5rem}h2{font-size:1.15rem;margin-top:2rem}\n")
	write("table{border-collapse:collapse;width:100%;margin:.5rem 0}\n")
	write("th,td{border:1px solid #d0d7de;padding:.35rem .6rem;text-align:left;vertical-align:top}\n")
	write("th{background:#f6f8fa}td.result{white-space:nowrap}\n")
	write("td.pass{color:#1a7f37}td.bad{color:#cf222e}td.skip{color:#59636e}\n")
	write("pre{overflow-x:auto;padding:.75rem;background:#f6f8fa;border:1px solid #d0d7de;border-radius:6px}\n")
	write("details{margin:.5rem 0 1rem}summary{cursor:pointer;font-weight:600}\n")
	write(".note{padding:.6rem .8rem;border-left:4px solid #d4a72c;background:#fff8c5}\n")
	write("footer{margin-top:2rem;color:#59636e;font-size:.85rem}\n")
	write("@media(prefers-color-scheme:dark){body{background:#0d1117;color:#e6edf3}th,td,pre{border-color:#30363d}th,pre{background:#161b22}td.pass{color:#3fb950}td.bad{color:#f85149}.note{background:#3b2e00;color:#e6edf3}}\n")
	write("</style>\n</head>\n<body>\n<h1>Harness journeys</h1>\n")

	counts := countCells(report)
	var total string
	if counts.total == 0 {
		total = "No journey cell ran"
	} else {
		total = fmt.Sprintf("%d %s: %d passed, %d failed, %d skipped",
			counts.total, countSuffix(counts.total), counts.passed, counts.failed, counts.skipped)
		if counts.pending > 0 {
			total += fmt.Sprintf(", %d with no result", counts.pending)
		}
	}
	wall := ""
	if report.Wall != nil {
		wall = " - " + report.WallText
	}
	write("<p>" + total + wall + "</p>\n")
	if note != "" {
		write("\n<p class=\"note\">⚠️ " + escapeHTML(note) + "</p>\n")
	}
	if report.Incomplete {
		write("\n<p class=\"note\">⚠️ The suite did not report a complete result (an interrupted or timed-out run), so the report may be missing what came after.</p>\n")
	}
	if len(report.BuildOutput) > 0 {
		write("\n<h2>The suite did not build</h2>\n<pre>" + escapeHTML(strings.Join(report.BuildOutput, "")) + "</pre>\n")
	}
	if suiteFailure(report) && len(report.Suite.Body) > 0 {
		write("\n<section>\n<h2>The run failed outside the cells</h2>\n<details>\n<summary>The package or the suite reported the failure, not a journey cell</summary>\n<pre>" + escapeHTML(report.Suite.Body) + "</pre>\n</details>\n</section>")
	}
	for _, journey := range uniqueJourneys(report) {
		write("\n<section>\n<h2>" + escapeHTML(journey) + "</h2>\n<table>\n<tr><th>Harness</th><th>Result</th><th>Duration</th><th>Detail</th></tr>")
		for _, cell := range report.Cells {
			if cell.Journey != journey {
				continue
			}
			write("<tr><td>" + escapeHTML(cell.Harness) + "</td><td class=\"result " + cssClass(cell.Action) + "\">" + statusText(cell.Action) + "</td><td>" + cell.Duration + "</td><td>" + escapeHTML(cell.Step) + "</td></tr>")
		}
		write("</table>\n</section>")
	}
	broken := brokenCells(report)
	if len(broken) > 0 {
		write("\n<section>\n<h2>Failures</h2>")
	}
	for _, cell := range broken {
		label := ""
		if cell.Action == "pending" {
			label = " - ⚠️ no result"
		} else if cell.Step != "" {
			label = " - " + escapeHTML(cell.Step)
		}
		write("<details>\n<summary>" + escapeHTML(cell.Journey) + " / " + escapeHTML(cell.Harness) + label + "</summary>\n<pre>" + escapeHTML(cell.Body) + "</pre>\n</details>")
	}
	if len(broken) > 0 {
		write("</section>")
	}
	write("\n<footer>Rendered from the suite's test2json stream by devtool journeys-summary.</footer>\n</body>\n</html>")
	return builder.String()
}

// RenderSummary renders the compact plain-text summary.
func RenderSummary(report Report, note string) string {
	var builder strings.Builder
	write := func(value string) {
		builder.WriteString(value)
		builder.WriteByte('\n')
	}

	counts := countCells(report)
	if counts.total == 0 {
		write("journeys: no journey cell ran")
	} else {
		line := fmt.Sprintf("journeys: %d %s: %d passed, %d failed, %d skipped",
			counts.total, countSuffix(counts.total), counts.passed, counts.failed, counts.skipped)
		if counts.pending > 0 {
			line += fmt.Sprintf(", %d no result", counts.pending)
		}
		if report.Wall != nil {
			line += " in " + report.WallText
		}
		write(line)
	}
	if note != "" {
		write("journeys: warning: " + note)
	}
	if report.Incomplete {
		write("journeys: warning: the suite did not report a complete result")
	}
	if len(report.BuildOutput) > 0 {
		write("journeys: the suite did not build:\n" + strings.TrimSuffix(strings.Join(report.BuildOutput, ""), "\n"))
	}
	if suiteFailure(report) && len(report.Suite.Body) > 0 {
		write("journeys: the run failed outside the cells")
	}
	for _, cell := range brokenCells(report) {
		switch {
		case cell.Action == "pending":
			write("journeys: no result " + cell.Journey + "/" + cell.Harness)
		case cell.Step == "":
			write("journeys: fail " + cell.Journey + "/" + cell.Harness)
		default:
			write("journeys: fail " + cell.Journey + "/" + cell.Harness + ": " + cell.Step)
		}
	}
	return builder.String()
}
