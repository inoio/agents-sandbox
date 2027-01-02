// Package updateprs updates pull request branches from their bases, ordering a
// stack so each base pull request is updated before its dependents.
package updateprs

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/poll"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

const (
	discoveryLimit          = 100
	headWaitTimeout         = 2 * time.Minute
	headPollInterval        = 5 * time.Second
	pullRequestMetadataJSON = "number,headRefName,baseRefName,isCrossRepository"
)

// Options configures a run. An empty PullRequests discovers every open pull
// request authored by @me.
type Options struct {
	PullRequests []int
}

// Deps holds the external command runner and wait seams.
type Deps struct {
	GH      gh.Runner
	Clock   poll.Clock
	Sleeper poll.Sleeper
}

// DefaultDeps returns the production dependencies.
func DefaultDeps() Deps {
	return Deps{
		GH:      gh.Default(),
		Clock:   poll.Real{},
		Sleeper: poll.Real{},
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
	return deps
}

type pullRequest struct {
	Number            int    `json:"number"`
	HeadRefName       string `json:"headRefName"`
	BaseRefName       string `json:"baseRefName"`
	IsCrossRepository bool   `json:"isCrossRepository"`
}

// Run updates the selected pull requests and returns the process exit status.
func Run(ctx context.Context, options Options, deps Deps, stdout, stderr io.Writer) int {
	if err := ctx.Err(); err != nil {
		fmt.Fprintf(stderr, "update-prs: %v\n", err)
		return 1
	}
	deps = deps.withDefaults()
	pulls, code := selectPullRequests(ctx, options, deps, stderr)
	if code != 0 {
		return code
	}
	plan := planUpdates(pulls)
	failed := false
	blockedBy := make(map[int]int)
	for _, pull := range plan.ordered {
		if timedOutBase, blocked := blockedBy[pull.Number]; blocked {
			fmt.Fprintf(stdout, "PR #%d not updated\n", pull.Number)
			fmt.Fprintf(
				stderr,
				"update-prs: PR #%d not updated: upstream PR #%d head did not change in time\n",
				pull.Number,
				timedOutBase,
			)
			for _, dependent := range plan.dependents[pull.Number] {
				blockedBy[dependent] = timedOutBase
			}
			failed = true
			continue
		}
		hasDependents := len(plan.dependents[pull.Number]) > 0
		switch updatePullRequest(ctx, deps, pull.Number, hasDependents, stdout, stderr) {
		case updateSucceeded:
		case updateBaseHeadTimeout:
			failed = true
			for _, dependent := range plan.dependents[pull.Number] {
				blockedBy[dependent] = pull.Number
			}
		case updateFailed:
			failed = true
		}
	}
	if failed {
		return 1
	}
	return 0
}

func selectPullRequests(
	ctx context.Context,
	options Options,
	deps Deps,
	stderr io.Writer,
) ([]pullRequest, int) {
	if len(options.PullRequests) == 0 {
		return discoverPullRequests(ctx, deps, stderr)
	}
	numbers := slices.Clone(options.PullRequests)
	slices.Sort(numbers)
	numbers = slices.Compact(numbers)
	pulls := make([]pullRequest, 0, len(numbers))
	for _, number := range numbers {
		var pull pullRequest
		if err := gh.RunJSON(
			ctx,
			deps.GH,
			&pull,
			"pr",
			"view",
			strconv.Itoa(number),
			"--json",
			pullRequestMetadataJSON,
		); err != nil {
			writeGHStderr(stderr, err)
			fmt.Fprintf(
				stderr,
				"update-prs: PR #%d metadata lookup failed: %s\n",
				number,
				firstLineError(err),
			)
			return nil, 1
		}
		pulls = append(pulls, pull)
	}
	return pulls, 0
}

func discoverPullRequests(ctx context.Context, deps Deps, stderr io.Writer) ([]pullRequest, int) {
	var listed []pullRequest
	err := gh.RunJSON(
		ctx,
		deps.GH,
		&listed,
		"pr",
		"list",
		"--author",
		"@me",
		"--state",
		"open",
		"--limit",
		strconv.Itoa(discoveryLimit),
		"--json",
		pullRequestMetadataJSON,
	)
	if err != nil {
		writeGHStderr(stderr, err)
		fmt.Fprintf(stderr, "update-prs: gh pr list failed: %s\n", firstLineError(err))
		return nil, 1
	}
	if len(listed) >= discoveryLimit {
		fmt.Fprintf(
			stderr,
			"update-prs: gh pr list returned %d pull requests, the discovery limit; refusing a possibly truncated set (pass explicit pull request numbers instead)\n",
			len(listed),
		)
		return nil, 1
	}
	return listed, 0
}

type updateOutcome int

const (
	updateSucceeded updateOutcome = iota
	updateFailed
	updateBaseHeadTimeout
)

func updatePullRequest(
	ctx context.Context,
	deps Deps,
	number int,
	waitForDependents bool,
	stdout, stderr io.Writer,
) updateOutcome {
	previousHead := ""
	if waitForDependents {
		head, err := gh.PullRequestHead(ctx, deps.GH, number)
		if err != nil {
			fmt.Fprintf(stdout, "PR #%d failed\n", number)
			writeGHStderr(stderr, err)
			fmt.Fprintf(stderr, "update-prs: PR #%d head lookup failed: %s\n", number, firstLineError(err))
			return updateFailed
		}
		previousHead = head
	}
	output, err := deps.GH.Run(ctx, "pr", "update-branch", strconv.Itoa(number))
	if err == nil {
		if strings.Contains(output, "already up-to-date") {
			fmt.Fprintf(stdout, "PR #%d already up-to-date\n", number)
			return updateSucceeded
		}
		fmt.Fprintf(stdout, "PR #%d updated\n", number)
		if waitForDependents && !waitForHeadChange(ctx, deps, number, previousHead) {
			fmt.Fprintf(stderr, "update-prs: PR #%d head did not change in time\n", number)
			return updateBaseHeadTimeout
		}
		return updateSucceeded
	}
	combined := output + "\n" + proc.Stderr(err)
	if strings.Contains(strings.ToLower(combined), "conflict") {
		fmt.Fprintf(stdout, "PR #%d conflict\n", number)
		fmt.Fprintf(stderr, "update-prs: PR #%d cannot be updated due to conflicts\n", number)
		return updateFailed
	}
	fmt.Fprintf(stdout, "PR #%d failed\n", number)
	writeGHStderr(stderr, err)
	fmt.Fprintf(stderr, "update-prs: PR #%d update failed: %s\n", number, firstLineError(err))
	return updateFailed
}

func waitForHeadChange(ctx context.Context, deps Deps, number int, previousHead string) bool {
	deadline := poll.NewDeadline(deps.Clock, headWaitTimeout)
	for {
		head, err := gh.PullRequestHead(ctx, deps.GH, number)
		if err == nil && head != previousHead {
			return true
		}
		remaining := deadline.Remaining()
		if remaining <= 0 {
			return false
		}
		if err := deps.Sleeper.Sleep(ctx, min(headPollInterval, remaining)); err != nil {
			return false
		}
	}
}

type updatePlan struct {
	ordered    []pullRequest
	dependents map[int][]int
}

func planUpdates(pulls []pullRequest) updatePlan {
	headIndex := make(map[string]int, len(pulls))
	for index, pull := range pulls {
		if pull.IsCrossRepository {
			continue
		}
		headIndex[pull.HeadRefName] = index
	}
	dependents := make(map[int][]int, len(pulls))
	var ready []int
	for index, pull := range pulls {
		baseIndex, hasBase := headIndex[pull.BaseRefName]
		if !hasBase || baseIndex == index {
			ready = append(ready, index)
			continue
		}
		dependents[baseIndex] = append(dependents[baseIndex], index)
	}
	byNumber := func(indices []int) {
		slices.SortFunc(indices, func(left, right int) int {
			return cmp.Compare(pulls[left].Number, pulls[right].Number)
		})
	}
	placed := make([]bool, len(pulls))
	ordered := make([]pullRequest, 0, len(pulls))
	for len(ready) > 0 {
		byNumber(ready)
		index := ready[0]
		ready = ready[1:]
		placed[index] = true
		ordered = append(ordered, pulls[index])
		ready = append(ready, dependents[index]...)
	}
	var remaining []int
	for index := range pulls {
		if !placed[index] {
			remaining = append(remaining, index)
		}
	}
	byNumber(remaining)
	for _, index := range remaining {
		ordered = append(ordered, pulls[index])
	}
	dependentsByNumber := make(map[int][]int, len(dependents))
	for baseIndex, dependentIndexes := range dependents {
		numbers := make([]int, len(dependentIndexes))
		for position, dependentIndex := range dependentIndexes {
			numbers[position] = pulls[dependentIndex].Number
		}
		dependentsByNumber[pulls[baseIndex].Number] = numbers
	}
	return updatePlan{ordered: ordered, dependents: dependentsByNumber}
}

func orderPullRequests(pulls []pullRequest) []pullRequest {
	return planUpdates(pulls).ordered
}

func writeGHStderr(stderr io.Writer, err error) {
	text := proc.Stderr(err)
	if text == "" {
		return
	}
	if !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	fmt.Fprint(stderr, text)
}

func firstLineError(err error) string {
	text := strings.TrimSpace(proc.Stderr(err))
	if text == "" {
		text = err.Error()
	}
	line, _, _ := strings.Cut(text, "\n")
	return line
}
