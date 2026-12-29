package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/prreview"
)

const prReviewRecordHelp = `devtool pr-review-record - post a review record at the current head.

Usage:
  devtool pr-review-record <PR> <SOURCE> <SHA> --body-file <FILE>

Post <FILE> as a COMMENTED review whose first line is the record marker
<!-- review-record source=<SOURCE> sha=<SHA> -->, so the review gate counts it
as a record at SHA. SOURCE is delegated or greptile; SHA is the full
40-character commit the review covers.

Options:
  --body-file FILE  Markdown body to post below the record marker.
  -h, --help        Show this help.

The record is only ever posted for the head GitHub reports: a SHA that is not
the PR's current headRefOid is refused, naming both commits. A PENDING review
by the account running the command is refused too, because GitHub keeps one
pending review per pull request; while it exists the record cannot be posted
and the account's replies in it stay hidden.

Exit status: 0 posted, 1 when a read fails, the head moved, a PENDING review is
in the way, or the post fails, 2 on a usage error.
`

func runPrReviewRecord(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	options, outcome, message := parsePrReviewRecordArgs(args)
	switch outcome {
	case prReviewParseHelp:
		fmt.Fprint(stdout, prReviewRecordHelp)
		return 0
	case prReviewParseError:
		fmt.Fprintf(stderr, "pr-review-record: %s\n", message)
		return 2
	case prReviewParseOK:
	}
	return prReviewRecord(ctx, options, prreview.DefaultDeps(), stdout, stderr)
}

func parsePrReviewRecordArgs(args []string) (prreview.RecordOptions, prReviewParseOutcome, string) {
	if len(args) > 0 && (args[0] == helpShort || args[0] == helpLong) {
		// gomutants:disable-next-line RETURN_ZERO reason="the explicit zero RecordOptions equals *new(prreview.RecordOptions)"
		return prreview.RecordOptions{PullRequest: 0, Source: "", SHA: "", BodyFile: ""}, prReviewParseHelp, ""
	}
	if len(args) < 3 {
		// gomutants:disable-next-line RETURN_ZERO reason="the explicit zero RecordOptions equals *new(prreview.RecordOptions)"
		return prreview.RecordOptions{PullRequest: 0, Source: "", SHA: "", BodyFile: ""},
			prReviewParseError, "expected <PR> <SOURCE> <SHA> --body-file <FILE>"
	}
	prText, source, sha := args[0], args[1], args[2]
	rest := args[3:]
	if len(rest) == 0 || rest[0] != "--body-file" {
		// gomutants:disable-next-line RETURN_ZERO reason="the explicit zero RecordOptions equals *new(prreview.RecordOptions)"
		return prreview.RecordOptions{PullRequest: 0, Source: "", SHA: "", BodyFile: ""},
			prReviewParseError, "--body-file is required"
	}
	if len(rest) < 2 {
		// gomutants:disable-next-line RETURN_ZERO reason="the explicit zero RecordOptions equals *new(prreview.RecordOptions)"
		return prreview.RecordOptions{PullRequest: 0, Source: "", SHA: "", BodyFile: ""},
			prReviewParseError, "--body-file needs a file"
	}
	bodyFile := rest[1]
	if len(rest) > 2 {
		// gomutants:disable-next-line RETURN_ZERO reason="the explicit zero RecordOptions equals *new(prreview.RecordOptions)"
		return prreview.RecordOptions{PullRequest: 0, Source: "", SHA: "", BodyFile: ""},
			prReviewParseError, "unexpected arguments: " + strings.Join(rest[2:], " ")
	}
	number, ok := parsePullRequestNumber(prText)
	if !ok {
		// gomutants:disable-next-line RETURN_ZERO reason="the explicit zero RecordOptions equals *new(prreview.RecordOptions)"
		return prreview.RecordOptions{PullRequest: 0, Source: "", SHA: "", BodyFile: ""},
			prReviewParseError, "expected a pull request number: " + prText
	}
	return prreview.RecordOptions{
		PullRequest: number,
		Source:      source,
		SHA:         sha,
		BodyFile:    bodyFile,
		// gomutants:disable-next-line RETURN_ZERO reason="prReviewParseOK is the zero prReviewParseOutcome"
	}, prReviewParseOK, ""
}
