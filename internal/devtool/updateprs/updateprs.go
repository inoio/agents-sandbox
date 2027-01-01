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

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

const discoveryLimit = 100

// Options configures a run. An empty PullRequests discovers every open pull
// request authored by @me.
type Options struct {
	PullRequests []int
}

// Deps holds the external command runner.
type Deps struct {
	GH gh.Runner
}

// DefaultDeps returns the production dependencies.
func DefaultDeps() Deps {
	return Deps{GH: gh.Default()}
}

type pullRequest struct {
	Number      int    `json:"number"`
	HeadRefName string `json:"headRefName"`
	BaseRefName string `json:"baseRefName"`
}

// Run updates the selected pull requests and returns the process exit status.
func Run(ctx context.Context, options Options, deps Deps, stdout, stderr io.Writer) int {
	if err := ctx.Err(); err != nil {
		fmt.Fprintf(stderr, "update-prs: %v\n", err)
		return 1
	}
	pulls, code := selectPullRequests(ctx, options, deps, stderr)
	if code != 0 {
		return code
	}
	failed := false
	for _, pull := range orderPullRequests(pulls) {
		if !updatePullRequest(ctx, deps, pull.Number, stdout, stderr) {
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
			"number,headRefName,baseRefName",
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
		pull.Number = number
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
		"number,headRefName,baseRefName",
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

func updatePullRequest(
	ctx context.Context,
	deps Deps,
	number int,
	stdout, stderr io.Writer,
) bool {
	output, err := deps.GH.Run(ctx, "pr", "update-branch", strconv.Itoa(number))
	if err == nil {
		if strings.Contains(output, "already up-to-date") {
			fmt.Fprintf(stdout, "PR #%d already up-to-date\n", number)
		} else {
			fmt.Fprintf(stdout, "PR #%d updated\n", number)
		}
		return true
	}
	combined := output + "\n" + proc.Stderr(err)
	if strings.Contains(strings.ToLower(combined), "conflict") {
		fmt.Fprintf(stdout, "PR #%d conflict\n", number)
		fmt.Fprintf(stderr, "update-prs: PR #%d cannot be updated due to conflicts\n", number)
		return false
	}
	fmt.Fprintf(stdout, "PR #%d failed\n", number)
	writeGHStderr(stderr, err)
	fmt.Fprintf(stderr, "update-prs: PR #%d update failed: %s\n", number, firstLineError(err))
	return false
}

func orderPullRequests(pulls []pullRequest) []pullRequest {
	headIndex := make(map[string]int, len(pulls))
	for index, pull := range pulls {
		headIndex[pull.HeadRefName] = index
	}
	baseOf := func(index int) (int, bool) {
		baseIndex, ok := headIndex[pulls[index].BaseRefName]
		if !ok || baseIndex == index {
			return 0, false
		}
		return baseIndex, true
	}
	dependents := make(map[int][]int, len(pulls))
	var ready []int
	for index := range pulls {
		baseIndex, hasBase := baseOf(index)
		if !hasBase {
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
		if placed[index] {
			continue
		}
		placed[index] = true
		ordered = append(ordered, pulls[index])
		for _, dependent := range dependents[index] {
			if !placed[dependent] {
				ready = append(ready, dependent)
			}
		}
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
	return ordered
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
