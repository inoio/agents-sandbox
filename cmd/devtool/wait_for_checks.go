package main

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/checks"
)

const waitForChecksHelp = `devtool wait-for-checks - wait for a pull request's checks, retrying transient API failures until the timeout.

Polls gh pr checks and reads all checks instead of using gh pr checks --watch
or --required, so a transient API failure does not end the wait and required
contexts that have not reported yet still count. The expected contexts come
from the base branch's effective rulesets (GET repos/{owner}/{repo}/rules/
branches/<base>); a GitHub native-stack member resolves its base from the
stack's trunk base (pulls/<n>.stack.number -> stacks/<n>.base.ref) on every
poll. A required context with no reported check, or a pending bucket, retries
at --interval. A failed or unreadable checks/rules read retries
with exponential backoff starting at --interval, capped at 120 seconds, and
overridable with WAIT_FOR_CHECKS_MAX_BACKOFF until --timeout. Pending checks
never consume a retry budget, only the deadline does.

The verdict is scoped to the PR's required checks: a required fail or cancel
bucket ends the wait as red, and an advisory fail or cancel does not fail the
wait. The latest check per name wins, and a check without startedAt is treated
as newer than a dated one. With the default scope the wait also waits for
advisory checks to settle and names any advisory failures on the success line;
--required ignores advisory pending checks and output. An empty required set,
an unrecognized bucket in the payload, or a failed read is an error that
retries.

HEAD_SHA is the pushed commit being checked. The PR state, head, and base
branch (a native-stack member's trunk base, re-resolved each poll) are read
before every checks read and again before a pass or failure is reported; a
failed read retries with backoff, while a lagging headRefOid or a head or base
that moves during the wait is refused rather than certified. A PR that is not
OPEN (closed, merged, or another state) stops the wait with a diagnostic
instead of reading checks or reporting a pass. The success line names the
bound head: checks: all pass at <sha> (or checks: required checks pass at
<sha>).

Usage:
  devtool wait-for-checks <PR> <HEAD_SHA> [--required] [--timeout <SECONDS>] [--interval <SECONDS>]

Options:
  --required          Ignore advisory pending checks and advisory output.
  --timeout SECONDS   Give up after this many seconds (default: 3600).
  --interval SECONDS  Retry pending checks after this many seconds (default: 30).
  -h, --help          Show this help.

Environment:
  WAIT_FOR_CHECKS_MAX_BACKOFF  Cap for exponential retry backoff in positive whole
                               seconds (default: 120); raised to --interval when
                               --interval is larger.

Exit status: 0 when the required checks pass at HEAD_SHA; 1 when a required check
failed, the PR is not OPEN, the PR head or base could not be read, the head did
not match HEAD_SHA or moved, the base moved, the ruleset could not be read or
its required set was empty, or the wait ran out of time; 2 on a usage error.
`

type waitForChecksArgs struct {
	PullRequest     int
	HeadSHA         string
	RequiredOnly    bool
	TimeoutSeconds  int64
	IntervalSeconds int64
}

func runWaitForChecks(
	ctx context.Context,
	args []string,
	stdout, stderr io.Writer,
	getenv func(string) string,
) int {
	parsed, outcome, message := parseWaitForChecksArgs(args)
	switch outcome {
	case prReviewParseHelp:
		fmt.Fprint(stdout, waitForChecksHelp)
		return 0
	case prReviewParseError:
		fmt.Fprintf(stderr, "wait-for-checks: %s\n", message)
		fmt.Fprint(stderr, waitForChecksHelp)
		return 2
	case prReviewParseOK:
	}
	maxBackoffSeconds := int64(120)
	if raw := getenv("WAIT_FOR_CHECKS_MAX_BACKOFF"); raw != "" {
		value, ok := parsePositiveWholeSeconds(raw)
		if !ok {
			fmt.Fprintln(
				stderr,
				"wait-for-checks: WAIT_FOR_CHECKS_MAX_BACKOFF must be a positive whole number of seconds",
			)
			return 2
		}
		maxBackoffSeconds = value
	}
	// gomutants:disable-next-line CONDITIONALS_BOUNDARY reason="assigning an equal interval to maxBackoffSeconds is idempotent"
	if parsed.IntervalSeconds > maxBackoffSeconds {
		maxBackoffSeconds = parsed.IntervalSeconds
	}
	options := checks.Options{
		PullRequest:  parsed.PullRequest,
		HeadSHA:      parsed.HeadSHA,
		RequiredOnly: parsed.RequiredOnly,
		Timeout:      time.Duration(parsed.TimeoutSeconds) * time.Second,
		Interval:     time.Duration(parsed.IntervalSeconds) * time.Second,
		MaxBackoff:   time.Duration(maxBackoffSeconds) * time.Second,
	}
	return waitForChecks(ctx, options, checks.DefaultDeps(), stdout, stderr)
}

func parseWaitForChecksArgs(args []string) (waitForChecksArgs, prReviewParseOutcome, string) {
	parsed := waitForChecksArgs{
		PullRequest:     0,
		HeadSHA:         "",
		RequiredOnly:    false,
		TimeoutSeconds:  3600,
		IntervalSeconds: 30,
	}
	prText := ""
	headText := ""
	timeoutText := "3600"
	intervalText := "30"
	requiredSeen := false
	for index := 0; index < len(args); index++ {
		argument := args[index]
		switch {
		case argument == helpShort || argument == helpLong:
			return parsed, prReviewParseHelp, ""
		case argument == "--required":
			if requiredSeen {
				return parsed, prReviewParseError, "--required given more than once"
			}
			requiredSeen = true
			parsed.RequiredOnly = true
		case argument == "--timeout":
			index++
			if index >= len(args) {
				return parsed, prReviewParseError, "--timeout needs a number of seconds"
			}
			timeoutText = args[index]
		case argument == "--interval":
			index++
			if index >= len(args) {
				return parsed, prReviewParseError, "--interval needs a number of seconds"
			}
			intervalText = args[index]
		case strings.HasPrefix(argument, "-"):
			return parsed, prReviewParseError, "unknown option " + argument
		default:
			if message := assignWaitForChecksArgument(&prText, &headText, argument); message != "" {
				return parsed, prReviewParseError, message
			}
		}
	}
	return validateWaitForChecksArgs(parsed, prText, headText, timeoutText, intervalText)
}

func assignWaitForChecksArgument(prText, headText *string, argument string) string {
	switch {
	case *prText == "":
		*prText = argument
	case *headText == "":
		*headText = argument
	default:
		return "expected a pull request number and head SHA"
	}
	return ""
}

func validateWaitForChecksArgs(
	parsed waitForChecksArgs,
	prText, headText, timeoutText, intervalText string,
) (waitForChecksArgs, prReviewParseOutcome, string) {
	if !isPositiveWholeNumber(prText) {
		return parsed, prReviewParseError, "expected a pull request number, not '" + prText + "'"
	}
	number, err := strconv.Atoi(prText)
	if err != nil {
		return parsed, prReviewParseError, "expected a pull request number, not '" + prText + "'"
	}
	parsed.PullRequest = number
	if !isHeadSHA(headText) {
		return parsed, prReviewParseError, "expected a 40-character hex head SHA, not '" + headText + "'"
	}
	parsed.HeadSHA = strings.ToLower(headText)
	timeout, ok := parsePositiveWholeSeconds(timeoutText)
	if !ok {
		return parsed, prReviewParseError, "--timeout must be a positive number of seconds"
	}
	interval, ok := parsePositiveWholeSeconds(intervalText)
	if !ok {
		return parsed, prReviewParseError, "--interval must be a positive number of seconds"
	}
	parsed.TimeoutSeconds = timeout
	parsed.IntervalSeconds = interval
	// gomutants:disable-next-line RETURN_ZERO reason="prReviewParseOK is the zero prReviewParseOutcome"
	return parsed, prReviewParseOK, ""
}

func isPositiveWholeNumber(value string) bool {
	if value == "" || value[0] < '1' {
		return false
	}
	for index := range len(value) {
		if value[index] < '0' || value[index] > '9' {
			return false
		}
	}
	return true
}

func parsePositiveWholeSeconds(value string) (int64, bool) {
	if !isPositiveWholeNumber(value) {
		return 0, false
	}
	// ParseInt clamps an out-of-range value to the max int64, which maxSeconds rejects.
	// gomutants:disable-next-line INTEGER_DECREMENT reason="the maxSeconds bound fits in 33 bits, so a 63-bit parse limit rejects the same digit strings as 64-bit"
	parsed, _ := strconv.ParseInt(value, 10, 64)
	const maxSeconds = int64(time.Duration(1<<63-1) / time.Second)
	if parsed > maxSeconds {
		return 0, false
	}
	return parsed, true
}

func isHeadSHA(value string) bool {
	if len(value) != 40 {
		return false
	}
	for index := range len(value) {
		char := value[index]
		switch {
		case char >= '0' && char <= '9', char >= 'a' && char <= 'f', char >= 'A' && char <= 'F':
		default:
			return false
		}
	}
	return true
}
