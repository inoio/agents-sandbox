package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/journeys"
)

const journeysSummaryHelp = `devtool journeys-summary - render the harness-journey test2json stream as a report.

Usage:
  devtool journeys-summary [--markdown] [--html <path>] [--note <text>] [<stream>]

Arguments:
  <stream>       A line-delimited test2json file; read stdin when omitted.

Options:
  --markdown     Render the full Markdown report to stdout even when stdout is
                 not a terminal. A terminal gets Markdown by default; otherwise
                 stdout gets the compact plain-text summary.
  --html <path>  Also write the self-contained HTML report to this path.
  --note <text>  Add a warning note to every output format.
  -h, --help     Show this help.

Exit status: 0 on success; 1 on a malformed stream or an output write failure;
2 on a usage error or an unreadable stream.
`

type journeysSummaryOptions struct {
	Markdown   bool
	HTMLPath   string
	Note       string
	StreamPath string
}

func writeJourneysSummaryUsage(stderr io.Writer) {
	fmt.Fprintln(stderr, "usage: journeys-summary [--markdown] [--html <path>] [--note <text>] [<stream>]")
}

func parseJourneysSummaryArgs(args []string, stderr io.Writer) (journeysSummaryOptions, int) {
	var options journeysSummaryOptions
	for index := 0; index < len(args); index++ {
		argument := args[index]
		switch argument {
		case "-h", "--help":
			return options, 0
		case "--markdown":
			options.Markdown = true
		case "--html":
			if index+1 >= len(args) {
				fmt.Fprintln(stderr, "journeys-summary: --html needs a path")
				writeJourneysSummaryUsage(stderr)
				return options, 2
			}
			index++
			options.HTMLPath = args[index]
		case "--note":
			if index+1 >= len(args) {
				fmt.Fprintln(stderr, "journeys-summary: --note needs a note")
				writeJourneysSummaryUsage(stderr)
				return options, 2
			}
			index++
			options.Note = args[index]
		default:
			if strings.HasPrefix(argument, "-") {
				fmt.Fprintf(stderr, "journeys-summary: unknown flag: %s\n", argument)
				writeJourneysSummaryUsage(stderr)
				return options, 2
			}
			if options.StreamPath != "" {
				fmt.Fprintf(stderr, "journeys-summary: unexpected argument: %s\n", argument)
				writeJourneysSummaryUsage(stderr)
				return options, 2
			}
			options.StreamPath = argument
		}
	}
	return options, 0
}

func journeysSummaryHelpRequested(args []string) bool {
	for index := 0; index < len(args); index++ {
		switch args[index] {
		case "-h", "--help":
			return true
		case "--html", "--note":
			index++
		}
	}
	return false
}

func runJourneysSummary(
	args []string,
	stdin io.Reader,
	stdout, stderr io.Writer,
	stdoutIsTerminal bool,
) int {
	if journeysSummaryHelpRequested(args) {
		fmt.Fprint(stdout, journeysSummaryHelp)
		return 0
	}
	options, status := parseJourneysSummaryArgs(args, stderr)
	if status != 0 {
		return status
	}

	reader := stdin
	if options.StreamPath != "" {
		content, err := os.ReadFile(options.StreamPath)
		if err != nil {
			fmt.Fprintf(stderr, "journeys-summary: cannot read the stream: %s\n", options.StreamPath)
			return 2
		}
		reader = bytes.NewReader(content)
	}
	report, err := journeys.Parse(reader)
	if err != nil {
		fmt.Fprintf(stderr, "journeys-summary: cannot parse the stream: %v\n", err)
		return 1
	}

	var output string
	if options.Markdown || stdoutIsTerminal {
		output = journeys.RenderMarkdown(report, options.Note)
	} else {
		output = journeys.RenderSummary(report, options.Note)
	}
	if _, err := io.WriteString(stdout, output); err != nil {
		fmt.Fprintf(stderr, "journeys-summary: cannot write output: %v\n", err)
		return 1
	}
	if options.HTMLPath != "" {
		//nolint:gosec // G703: the HTML report path is an operator-supplied CLI path
		if err := os.WriteFile(options.HTMLPath, []byte(journeys.RenderHTML(report, options.Note)), 0o600); err != nil {
			fmt.Fprintf(stderr, "journeys-summary: cannot write the HTML report: %v\n", err)
			return 1
		}
	}
	return 0
}
