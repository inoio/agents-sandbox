package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/inoio/agents-sandbox/internal/devtool/prreview"
)

const prReviewResolveHelp = `devtool pr-review-resolve - reply to a pull request review thread and resolve it.

Usage:
  devtool pr-review-resolve <PR> <THREAD_ID> (--reply <TEXT> | --reply-file <PATH> | --print-fixing-commit)

Reads the thread's pull request and repository first and refuses a thread that
belongs to another pull request or repository, then posts the reply and resolves
the thread through the GraphQL API. A reply that lands in a PENDING review is
submitted when still pending, so it is not left hidden. After a successful
resolve it prints the thread's path and the last commit that touched it.

Options:
  --reply TEXT            Reply body on the command line.
  --reply-file PATH       Read the reply from a file (preferred for markdown).
  --print-fixing-commit   Verify the thread belongs to PR and print its path and
                          fixing commit without posting or resolving.
  -h, --help              Show this help.

Exit status: 0 on success, 1 when a read fails, the thread belongs elsewhere,
a mutation fails, or the owning review cannot be submitted, 2 on a usage error.
`

func runPrReviewResolve(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	options, outcome, message := parsePrReviewResolveArgs(args)
	switch outcome {
	case prReviewParseHelp:
		fmt.Fprint(stdout, prReviewResolveHelp)
		return 0
	case prReviewParseError:
		fmt.Fprintf(stderr, "pr-review-resolve: %s\n", message)
		return 2
	case prReviewParseOK:
	}
	return prReviewResolve(ctx, options, prreview.DefaultDeps(), stdout, stderr)
}

func parsePrReviewResolveArgs(args []string) (prreview.ResolveOptions, prReviewParseOutcome, string) {
	empty := prreview.ResolveOptions{PullRequest: 0, ThreadID: "", Reply: "", PrintFixingCommit: false}
	if len(args) > 0 && (args[0] == helpShort || args[0] == helpLong) {
		// gomutants:disable-next-line RETURN_ZERO reason="empty is the zero ResolveOptions, identical to *new(prreview.ResolveOptions)"
		return empty, prReviewParseHelp, ""
	}
	if len(args) < 2 {
		// gomutants:disable-next-line RETURN_ZERO reason="empty is the zero ResolveOptions, identical to *new(prreview.ResolveOptions)"
		return empty, prReviewParseError,
			"expected <PR> <THREAD_ID> (--reply <TEXT> | --reply-file <PATH> | --print-fixing-commit)"
	}
	prText, thread := args[0], args[1]
	rest := args[2:]
	if len(rest) == 0 {
		// gomutants:disable-next-line RETURN_ZERO reason="empty is the zero ResolveOptions, identical to *new(prreview.ResolveOptions)"
		return empty, prReviewParseError, "--reply, --reply-file, or --print-fixing-commit is required"
	}
	options := empty
	options.ThreadID = thread
	switch rest[0] {
	case "--reply":
		if len(rest) < 2 {
			// gomutants:disable-next-line RETURN_ZERO reason="empty is the zero ResolveOptions, identical to *new(prreview.ResolveOptions)"
			return empty, prReviewParseError, "--reply needs a text"
		}
		options.Reply = rest[1]
		rest = rest[2:]
	case "--reply-file":
		if len(rest) < 2 {
			// gomutants:disable-next-line RETURN_ZERO reason="empty is the zero ResolveOptions, identical to *new(prreview.ResolveOptions)"
			return empty, prReviewParseError, "--reply-file needs a path"
		}
		replyFile := rest[1]
		content, err := readReplyFile(replyFile)
		if err != nil {
			// gomutants:disable-next-line RETURN_ZERO reason="empty is the zero ResolveOptions, identical to *new(prreview.ResolveOptions)"
			return empty, prReviewParseError, "cannot read --reply-file " + replyFile
		}
		if content == "" {
			// gomutants:disable-next-line RETURN_ZERO reason="empty is the zero ResolveOptions, identical to *new(prreview.ResolveOptions)"
			return empty, prReviewParseError, "--reply-file " + replyFile + " is empty"
		}
		options.Reply = content
		rest = rest[2:]
	case "--print-fixing-commit":
		options.PrintFixingCommit = true
		rest = rest[1:]
	default:
		// gomutants:disable-next-line RETURN_ZERO reason="empty is the zero ResolveOptions, identical to *new(prreview.ResolveOptions)"
		return empty, prReviewParseError,
			"unknown option " + rest[0] + "; expected --reply, --reply-file, or --print-fixing-commit"
	}
	if len(rest) > 0 {
		// gomutants:disable-next-line RETURN_ZERO reason="empty is the zero ResolveOptions, identical to *new(prreview.ResolveOptions)"
		return empty, prReviewParseError,
			"unexpected argument " + rest[0] + "; pass only one of --reply, --reply-file, or --print-fixing-commit"
	}
	number, ok := parsePullRequestNumber(prText)
	if !ok {
		// gomutants:disable-next-line RETURN_ZERO reason="empty is the zero ResolveOptions, identical to *new(prreview.ResolveOptions)"
		return empty, prReviewParseError, "expected a pull request number: " + prText
	}
	if thread == "" {
		// gomutants:disable-next-line RETURN_ZERO reason="empty is the zero ResolveOptions, identical to *new(prreview.ResolveOptions)"
		return empty, prReviewParseError, "thread id must not be empty"
	}
	options.PullRequest = number
	// gomutants:disable-next-line RETURN_ZERO reason="prReviewParseOK is the zero prReviewParseOutcome"
	return options, prReviewParseOK, ""
}

var replyFileRead = os.ReadFile

func readReplyFile(path string) (string, error) {
	info, err := os.Stat(path) //nolint:gosec // G703: the reply file is an operator-supplied CLI path
	if err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("read reply file %s: not a readable file", path)
	}
	content, err := replyFileRead(path)
	if err != nil {
		return "", err
	}
	return string(content), nil
}
