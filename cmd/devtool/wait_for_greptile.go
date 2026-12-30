package main

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/prreview"
)

const waitForGreptileHelp = `devtool wait-for-greptile - wait for Greptile's summary comment at one head and print its adoption body.

Greptile answers a re-request by editing its existing <!-- greptile_summary -->
issue comment in place, so this polls the pull request's issue comments for the
summary posted by Greptile's bot whose footer names SHA and returns as soon as
it is present, never matching a summary of an earlier head or a comment by
another author. It prints the adoption body on stdout - the confidence score,
the full 40-character reviewed commit, and the comment with its marker removed
- and a one-line status on stderr. --body-file writes the same body to FILE.
--record posts it in-process through pr-review-record as a greptile record
(using a temporary body file when --body-file is absent).

Comments are re-read every --poll seconds (default 20, or
WAIT_FOR_GREPTILE_POLL_SECONDS); a failed read is retried on the next poll. The
single deadline TIMEOUT_SECONDS (default 900) is checked between reads, so one
synchronous gh read may run past it.

Usage:
  devtool wait-for-greptile <PR> <SHA> [TIMEOUT_SECONDS] [--body-file <FILE>] [--record] [--poll <SECONDS>]

Arguments:
  PR               Pull request number.
  SHA              Full 40-character commit SHA (case-insensitive).
  TIMEOUT_SECONDS  Give up after this many whole seconds (default: 900).

Options:
  --body-file FILE  Write the adoption body to FILE.
  --record          Post the adoption body as a greptile record.
  --poll SECONDS    Poll interval in positive whole seconds (default: 20, or
                    WAIT_FOR_GREPTILE_POLL_SECONDS).
  -h, --help        Show this help.

Environment:
  WAIT_FOR_GREPTILE_POLL_SECONDS  Default poll interval in positive whole
                                  seconds (default: 20).

Exit status: 0 found (and recorded when --record is given), 1 on timeout, a
failed read, or a failed record, 2 on a usage error.
`

func runWaitForGreptile(
	ctx context.Context,
	args []string,
	stdout, stderr io.Writer,
	getenv func(string) string,
) int {
	options, outcome, message := parseWaitForGreptileArgs(args, getenv)
	switch outcome {
	case prReviewParseHelp:
		fmt.Fprint(stdout, waitForGreptileHelp)
		return 0
	case prReviewParseError:
		fmt.Fprintf(stderr, "wait-for-greptile: %s\n", message)
		fmt.Fprint(stderr, waitForGreptileHelp)
		return 2
	case prReviewParseOK:
	}
	deps := prreview.DefaultDeps()
	deps.RepoRoot = getenv("DEVTOOL_REPO_ROOT")
	return waitForGreptile(ctx, options, prreview.Record, deps, stdout, stderr)
}

type waitForGreptileRawArgs struct {
	prText      string
	shaText     string
	timeoutText string
	pollText    string
	bodyFile    string
	record      bool
}

func parseWaitForGreptileArgs(
	args []string,
	getenv func(string) string,
) (prreview.WaitGreptileOptions, prReviewParseOutcome, string) {
	raw, outcome, message := parseWaitForGreptileRawArgs(args, getenv)
	if outcome != prReviewParseOK {
		return prreview.WaitGreptileOptions{}, outcome, message
	}
	return validateWaitForGreptileRawArgs(raw)
}

func parseWaitForGreptileRawArgs(
	args []string,
	getenv func(string) string,
) (waitForGreptileRawArgs, prReviewParseOutcome, string) {
	raw := waitForGreptileRawArgs{
		prText:      "",
		shaText:     "",
		timeoutText: "",
		pollText:    getenv("WAIT_FOR_GREPTILE_POLL_SECONDS"),
		bodyFile:    "",
		record:      false,
	}
	if raw.pollText == "" {
		raw.pollText = "20"
	}
	for index := 0; index < len(args); index++ {
		argument := args[index]
		switch {
		case argument == "--body-file":
			if index+1 >= len(args) {
				return waitForGreptileRawArgs{}, prReviewParseError, "--body-file needs a file"
			}
			index++
			raw.bodyFile = args[index]
		case argument == "--record":
			raw.record = true
		case argument == "--poll":
			if index+1 >= len(args) {
				return waitForGreptileRawArgs{}, prReviewParseError, "--poll needs a number of seconds"
			}
			index++
			raw.pollText = args[index]
		case argument == helpShort || argument == helpLong:
			return waitForGreptileRawArgs{}, prReviewParseHelp, ""
		case strings.HasPrefix(argument, "-"):
			return waitForGreptileRawArgs{}, prReviewParseError, "unknown option " + argument
		default:
			switch {
			case raw.prText == "":
				raw.prText = argument
			case raw.shaText == "":
				raw.shaText = argument
			case raw.timeoutText == "":
				raw.timeoutText = argument
			default:
				return waitForGreptileRawArgs{}, prReviewParseError, "unexpected argument " + argument
			}
		}
	}
	// gomutants:disable-next-line RETURN_ZERO reason="prReviewParseOK is the zero prReviewParseOutcome, identical to *new(prReviewParseOutcome)"
	return raw, prReviewParseOK, ""
}

func validateWaitForGreptileRawArgs(
	raw waitForGreptileRawArgs,
) (prreview.WaitGreptileOptions, prReviewParseOutcome, string) {
	empty := prreview.WaitGreptileOptions{
		PullRequest:  0,
		HeadSHA:      "",
		Timeout:      0,
		PollInterval: 0,
		BodyFile:     "",
		Record:       false,
	}
	if raw.prText == "" {
		// gomutants:disable-next-line RETURN_ZERO reason="empty is the zero WaitGreptileOptions; exhaustruct spells it out"
		return empty, prReviewParseError, expectedPullRequestNumber
	}
	if !isPositiveWholeNumber(raw.prText) {
		// gomutants:disable-next-line RETURN_ZERO reason="empty is the zero WaitGreptileOptions; exhaustruct spells it out"
		return empty, prReviewParseError, "expected a pull request number: " + raw.prText
	}
	pullRequest, err := strconv.Atoi(raw.prText)
	if err != nil {
		// gomutants:disable-next-line RETURN_ZERO reason="empty is the zero WaitGreptileOptions; exhaustruct spells it out"
		return empty, prReviewParseError, "expected a pull request number: " + raw.prText
	}
	if raw.shaText == "" {
		// gomutants:disable-next-line RETURN_ZERO reason="empty is the zero WaitGreptileOptions; exhaustruct spells it out"
		return empty, prReviewParseError, "expected a 40-character commit sha"
	}
	if !isHeadSHA(raw.shaText) {
		// gomutants:disable-next-line RETURN_ZERO reason="empty is the zero WaitGreptileOptions; exhaustruct spells it out"
		return empty, prReviewParseError, "expected a 40-character commit sha: " + raw.shaText
	}
	timeoutText := raw.timeoutText
	if timeoutText == "" {
		timeoutText = "900"
	}
	timeoutSeconds, ok := parseWholeSecondsAllowZero(timeoutText)
	if !ok {
		// gomutants:disable-next-line RETURN_ZERO reason="empty is the zero WaitGreptileOptions; exhaustruct spells it out"
		return empty, prReviewParseError, "expected a timeout in whole seconds: " + timeoutText
	}
	pollSeconds, ok := parsePositiveWholeSeconds(raw.pollText)
	if !ok {
		// gomutants:disable-next-line RETURN_ZERO reason="empty is the zero WaitGreptileOptions; exhaustruct spells it out"
		return empty, prReviewParseError, "expected a positive poll interval in seconds: " + raw.pollText
	}
	return prreview.WaitGreptileOptions{
		PullRequest:  pullRequest,
		HeadSHA:      strings.ToLower(raw.shaText),
		Timeout:      time.Duration(timeoutSeconds) * time.Second,
		PollInterval: time.Duration(pollSeconds) * time.Second,
		BodyFile:     raw.bodyFile,
		Record:       raw.record,
		// gomutants:disable-next-line RETURN_ZERO reason="prReviewParseOK is the zero prReviewParseOutcome, identical to *new(prReviewParseOutcome)"
	}, prReviewParseOK, ""
}
