// Package coderabbit implements the CodeRabbit allowance and request commands.
package coderabbit

import (
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/poll"
	"github.com/inoio/agents-sandbox/internal/devtool/prreview"
)

const (
	allowanceWindowSeconds = int64(3600)
	recentPageSize         = 100
	triggerLimit           = 2
	commentsListing        = "repos/{owner}/{repo}/issues/comments?sort=created&direction=desc"
	eventsListing          = "repos/{owner}/{repo}/issues/events"
	freeLine               = "coderabbit-allowance: free - request CodeRabbit"
	spentLineFormat        = "coderabbit-allowance: spent until %s (%s) - request Greptile with @greptileai or run a delegated round"
)

var pullURLPattern = regexp.MustCompile(`/pull/[0-9]+`)

// Deps bundles the external seams the CodeRabbit commands use.
type Deps struct {
	GH         gh.Runner
	Clock      poll.Clock
	Sleeper    poll.Sleeper
	RepoRoot   string
	Classifier prreview.Classifier
}

// DefaultDeps returns production seams.
func DefaultDeps() Deps {
	return Deps{
		GH:         gh.Default(),
		Clock:      poll.Real{},
		Sleeper:    poll.Real{},
		RepoRoot:   os.Getenv("DEVTOOL_REPO_ROOT"),
		Classifier: nil,
	}
}

func (deps Deps) withDefaults() Deps {
	if deps.GH == nil {
		deps.GH = gh.Default()
	}
	if deps.Clock == nil {
		deps.Clock = poll.Real{}
	}
	if deps.Sleeper == nil {
		deps.Sleeper = poll.Real{}
	}
	if deps.RepoRoot == "" {
		deps.RepoRoot = os.Getenv("DEVTOOL_REPO_ROOT")
	}
	return deps
}

// AllowanceResult is the outcome of this account's hourly CodeRabbit allowance.
type AllowanceResult struct {
	Free  bool
	Until time.Time
	URL   string
	Line  string
}

// Allowance evaluates this account's two-review hourly CodeRabbit allowance,
// writes the one-line verdict or failure diagnostic, and returns the parsed
// result with the documented exit status: 0 free, 3 spent, 1 read failure.
func Allowance(ctx context.Context, deps Deps, stdout, stderr io.Writer) (AllowanceResult, int) {
	deps = deps.withDefaults()
	result, err := evaluateAllowance(ctx, deps)
	if err != nil {
		fmt.Fprintf(stderr, "coderabbit-allowance: %s\n", err)
		// gomutants:disable-next-line RETURN_ZERO reason="AllowanceResult{} is the zero AllowanceResult, identical to *new(AllowanceResult)"
		return AllowanceResult{}, 1
	}
	fmt.Fprintln(stdout, result.Line)
	if result.Free {
		return result, 0
	}
	return result, 3
}

type trigger struct {
	at  time.Time
	url string
}

func evaluateAllowance(ctx context.Context, deps Deps) (AllowanceResult, error) {
	login, err := gh.AccountLogin(ctx, deps.GH)
	if err != nil {
		return AllowanceResult{}, fmt.Errorf("cannot read the gh account: %w", err)
	}
	login = strings.TrimRight(login, "\r\n")
	cutoff := deps.Clock.Now().Unix() - allowanceWindowSeconds
	comments, err := readRecent(
		ctx,
		deps.GH,
		commentsListing,
		cutoff,
		func(comment gh.IssueComment) string { return comment.CreatedAt },
	)
	if err != nil {
		return AllowanceResult{}, fmt.Errorf("cannot read the issue comments: %w", err)
	}
	events, err := readRecent(
		ctx,
		deps.GH,
		eventsListing,
		cutoff,
		func(event gh.IssueEvent) string { return event.CreatedAt },
	)
	if err != nil {
		return AllowanceResult{}, fmt.Errorf("cannot read the issue events: %w", err)
	}
	triggers, err := collectTriggers(comments, events, login, cutoff)
	if err != nil {
		return AllowanceResult{}, fmt.Errorf("cannot parse the comments and events: %w", err)
	}
	return allowanceFromTriggers(triggers), nil
}

// readRecent pages a newest-first listing from page 1 through the first page
// that is short or reaches past cutoff.
func readRecent[T any](
	ctx context.Context,
	runner gh.Runner,
	listing string,
	cutoff int64,
	createdAt func(T) string,
) ([]T, error) {
	separator := "?"
	if strings.Contains(listing, "?") {
		separator = "&"
	}
	var records []T
	for page := 1; ; page++ {
		var batch []T
		path := fmt.Sprintf("%s%sper_page=100&page=%d", listing, separator, page)
		if err := gh.RunJSON(ctx, runner, &batch, "api", path); err != nil {
			return nil, err
		}
		records = append(records, batch...)
		if len(batch) != recentPageSize || !pageReachesPastCutoff(batch, createdAt, cutoff) {
			break
		}
	}
	return records, nil
}

func pageReachesPastCutoff[T any](batch []T, createdAt func(T) string, cutoff int64) bool {
	if len(batch) == 0 {
		return false
	}
	minimum := int64(math.MaxInt64)
	for _, record := range batch {
		parsed, err := parseTimestamp(createdAt(record))
		if err != nil {
			return false
		}
		minimum = min(minimum, parsed.Unix())
	}
	return minimum >= cutoff
}

func collectTriggers(
	comments []gh.IssueComment,
	events []gh.IssueEvent,
	login string,
	cutoff int64,
) ([]trigger, error) {
	triggers := make([]trigger, 0, len(comments)+len(events))
	for _, comment := range comments {
		if comment.User.Login != login ||
			!pullURLPattern.MatchString(comment.HTMLURL) ||
			!prreview.IsCodeRabbitTrigger(comment.Body) {
			continue
		}
		at, err := parseTimestamp(comment.CreatedAt)
		if err != nil {
			return nil, err
		}
		if at.Unix() > cutoff {
			triggers = append(triggers, trigger{at: at, url: comment.HTMLURL})
		}
	}
	for _, event := range events {
		if event.Event != "labeled" ||
			event.Label.Name != "review-ready" ||
			event.Actor.Login != login ||
			event.Issue.PullRequest == nil {
			continue
		}
		at, err := parseTimestamp(event.CreatedAt)
		if err != nil {
			return nil, err
		}
		if at.Unix() > cutoff {
			triggers = append(triggers, trigger{at: at, url: event.Issue.HTMLURL})
		}
	}
	return triggers, nil
}

func allowanceFromTriggers(triggers []trigger) AllowanceResult {
	slices.SortStableFunc(triggers, func(left, right trigger) int {
		return left.at.Compare(right.at)
	})
	if len(triggers) < triggerLimit {
		return AllowanceResult{Free: true, Until: time.Time{}, URL: "", Line: freeLine}
	}
	blocking := triggers[len(triggers)-triggerLimit]
	until := blocking.at.Add(time.Hour).UTC()
	return AllowanceResult{
		Free:  false,
		Until: until,
		URL:   blocking.url,
		Line:  fmt.Sprintf(spentLineFormat, until.Format(time.RFC3339), blocking.url),
	}
}

func parseTimestamp(value string) (time.Time, error) {
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(parsed.Unix(), 0).UTC(), nil
}
