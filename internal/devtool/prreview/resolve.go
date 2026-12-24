package prreview

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/git"
)

const threadScopeQuery = `query($id:ID!){node(id:$id){... on PullRequestReviewThread{pullRequest{number repository{nameWithOwner}} path}}}`

const addReplyMutation = `mutation($threadId:ID!,$body:String!){addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:$threadId,body:$body}){comment{id url}}}`

const replyReviewQuery = `query($id:ID!){node(id:$id){... on PullRequestReviewComment{pullRequestReview{id state}}}}`

const resolveThreadMutation = `mutation($threadId:ID!){resolveReviewThread(input:{threadId:$threadId}){thread{id isResolved}}}`

const submitReviewMutation = `mutation($id:ID!){submitPullRequestReview(input:{pullRequestReviewId:$id,event:COMMENT}){pullRequestReview{id state}}}`

// ResolveOptions are the resolved inputs for pr-review-resolve.
type ResolveOptions struct {
	PullRequest       int
	ThreadID          string
	Reply             string
	PrintFixingCommit bool
}

// Resolve replies to a review thread and resolves it, or prints the thread's
// fixing commit in read-only mode. It returns the script's exit status.
func Resolve(ctx context.Context, options ResolveOptions, deps Deps, stdout, stderr io.Writer) int {
	deps = deps.withDefaults()
	if options.PullRequest <= 0 {
		fmt.Fprintf(stderr, "pr-review-resolve: expected a pull request number: %d\n", options.PullRequest)
		return 2
	}
	if options.ThreadID == "" {
		fmt.Fprintln(stderr, "pr-review-resolve: thread id must not be empty")
		return 2
	}
	threadPath, code := verifyThreadOwnership(ctx, deps, options.PullRequest, options.ThreadID, stderr)
	if code != 0 {
		return code
	}
	if options.PrintFixingCommit {
		printFixingCommit(ctx, deps, threadPath, stdout)
		return 0
	}
	return resolveThread(ctx, deps, options, threadPath, stdout, stderr)
}

func verifyThreadOwnership(
	ctx context.Context,
	deps Deps,
	pr int,
	thread string,
	stderr io.Writer,
) (string, int) {
	var scope threadScopeResponse
	err := gh.GraphQLJSON(ctx, deps.GH, &scope, threadScopeQuery, gh.TypedVar("id", thread))
	if err != nil {
		writeGHStderr(stderr, err)
		fmt.Fprintf(
			stderr,
			"pr-review-resolve: PR #%d: could not read thread %s to verify it belongs to this pull request\n",
			pr,
			thread,
		)
		return "", 1
	}
	expectedRepo, err := gh.RepoNameWithOwner(ctx, deps.GH)
	if err != nil {
		writeGHStderr(stderr, err)
		fmt.Fprintf(
			stderr,
			"pr-review-resolve: could not read the repository to verify thread %s belongs to PR #%d\n",
			thread,
			pr,
		)
		return "", 1
	}
	owner, number, path := threadScopeDetails(scope)
	if owner != "" && owner == expectedRepo && number == strconv.Itoa(pr) {
		return path, 0
	}
	ownerDisplay := owner
	if ownerDisplay == "" {
		ownerDisplay = "an unknown repository"
	}
	numberDisplay := number
	if numberDisplay == "" {
		numberDisplay = "an unknown pull request"
	}
	fmt.Fprintf(
		stderr,
		"pr-review-resolve: thread %s belongs to %s#%s, not %s#%d; refusing the resolve\n",
		thread,
		ownerDisplay,
		numberDisplay,
		expectedRepo,
		pr,
	)
	return "", 1
}

type threadScopeResponse struct {
	Data struct {
		Node *struct {
			PullRequest *struct {
				Number     *int `json:"number"`
				Repository *struct {
					NameWithOwner *string `json:"nameWithOwner"`
				} `json:"repository"`
			} `json:"pullRequest"`
			Path string `json:"path"`
		} `json:"node"`
	} `json:"data"`
}

func threadScopeDetails(scope threadScopeResponse) (string, string, string) {
	node := scope.Data.Node
	if node == nil {
		return "", "", ""
	}
	path := node.Path
	if node.PullRequest == nil {
		return "", "", path
	}
	number := ""
	if node.PullRequest.Number != nil {
		number = strconv.Itoa(*node.PullRequest.Number)
	}
	owner := ""
	if node.PullRequest.Repository != nil && node.PullRequest.Repository.NameWithOwner != nil {
		owner = *node.PullRequest.Repository.NameWithOwner
	}
	return owner, number, path
}

func printFixingCommit(ctx context.Context, deps Deps, path string, stdout io.Writer) {
	displayPath := path
	if displayPath == "" {
		displayPath = "an unknown path"
	}
	fmt.Fprintf(stdout, "thread: %s\n", displayPath)
	commit := ""
	if path != "" {
		if value, err := git.LastCommitTouching(ctx, deps.Git, ".", path); err == nil {
			commit = strings.TrimSpace(value)
		}
	}
	if path != "" && commit != "" {
		fmt.Fprintf(stdout, "fixing commit: %s\n", commit)
		return
	}
	fmt.Fprintf(stdout, "fixing commit: (none for %s)\n", displayPath)
}

func resolveThread(
	ctx context.Context,
	deps Deps,
	options ResolveOptions,
	threadPath string,
	stdout, stderr io.Writer,
) int {
	reply, code := postThreadReply(ctx, deps, options, stderr)
	if code != 0 {
		return code
	}
	reviewID, reviewState, code := readReplyReviewOwner(ctx, deps, options, reply.ID, stderr)
	if code != 0 {
		return code
	}
	resolveResult, resolveFailed := resolveReviewThread(ctx, deps, options, stderr)
	if code := finishReviewSubmission(ctx, deps, options, reviewID, reviewState, stdout, stderr); code != 0 {
		return code
	}
	if resolveFailed {
		return 1
	}
	fmt.Fprintf(
		stdout,
		"pr-review-resolve: PR #%d thread %s: reply posted and thread resolved\n",
		options.PullRequest,
		options.ThreadID,
	)
	fmt.Fprintf(stdout, "reply: %s %s\n", reply.ID, reply.URL)
	fmt.Fprintf(
		stdout,
		"resolve: %s resolved=%t\n",
		resolveResult.Data.Resolve.Thread.ID,
		resolveResult.Data.Resolve.Thread.IsResolved,
	)
	printFixingCommit(ctx, deps, threadPath, stdout)
	return 0
}

type replyComment struct {
	ID  string `json:"id"`
	URL string `json:"url"`
}

type replyResponse struct {
	Data struct {
		AddReply struct {
			Comment replyComment `json:"comment"`
		} `json:"addPullRequestReviewThreadReply"`
	} `json:"data"`
}

func postThreadReply(
	ctx context.Context,
	deps Deps,
	options ResolveOptions,
	stderr io.Writer,
) (replyComment, int) {
	var response replyResponse
	err := gh.GraphQLJSON(
		ctx,
		deps.GH,
		&response,
		addReplyMutation,
		gh.TypedVar("threadId", options.ThreadID),
		gh.StringVar("body", options.Reply),
	)
	if err != nil {
		writeGHStderr(stderr, err)
		fmt.Fprintf(
			stderr,
			"pr-review-resolve: PR #%d: could not post the reply to thread %s\n",
			options.PullRequest,
			options.ThreadID,
		)
		return replyComment{}, 1
	}
	if response.Data.AddReply.Comment.ID == "" {
		fmt.Fprintf(
			stderr,
			"pr-review-resolve: PR #%d thread %s: posted the reply but could not read its id to submit the review that owns it; the reply stays hidden while a pending review owns it\n",
			options.PullRequest,
			options.ThreadID,
		)
		return replyComment{}, 1
	}
	return response.Data.AddReply.Comment, 0
}

type replyReviewResponse struct {
	Data struct {
		Node *struct {
			PullRequestReview *struct {
				ID    string `json:"id"`
				State string `json:"state"`
			} `json:"pullRequestReview"`
		} `json:"node"`
	} `json:"data"`
}

func readReplyReviewOwner(
	ctx context.Context,
	deps Deps,
	options ResolveOptions,
	replyID string,
	stderr io.Writer,
) (string, string, int) {
	var response replyReviewResponse
	err := gh.GraphQLJSON(ctx, deps.GH, &response, replyReviewQuery, gh.TypedVar("id", replyID))
	if err != nil {
		writeGHStderr(stderr, err)
	}
	reviewID := ""
	reviewState := ""
	if err == nil && response.Data.Node != nil && response.Data.Node.PullRequestReview != nil {
		reviewID = response.Data.Node.PullRequestReview.ID
		reviewState = response.Data.Node.PullRequestReview.State
	}
	if reviewID == "" {
		fmt.Fprintf(
			stderr,
			"pr-review-resolve: PR #%d thread %s: posted the reply but could not read the review that owns it; the reply stays hidden while a pending review owns it\n",
			options.PullRequest,
			options.ThreadID,
		)
		return "", "", 1
	}
	return reviewID, reviewState, 0
}

type resolveResponse struct {
	Data struct {
		Resolve struct {
			Thread struct {
				ID         string `json:"id"`
				IsResolved bool   `json:"isResolved"`
			} `json:"thread"`
		} `json:"resolveReviewThread"`
	} `json:"data"`
}

func resolveReviewThread(
	ctx context.Context,
	deps Deps,
	options ResolveOptions,
	stderr io.Writer,
) (resolveResponse, bool) {
	var response resolveResponse
	err := gh.GraphQLJSON(
		ctx,
		deps.GH,
		&response,
		resolveThreadMutation,
		gh.TypedVar("threadId", options.ThreadID),
	)
	if err != nil {
		writeGHStderr(stderr, err)
		fmt.Fprintf(
			stderr,
			"pr-review-resolve: PR #%d: posted the reply but could not resolve thread %s\n",
			options.PullRequest,
			options.ThreadID,
		)
		return resolveResponse{}, true
	}
	return response, false
}

func finishReviewSubmission(
	ctx context.Context,
	deps Deps,
	options ResolveOptions,
	reviewID, reviewState string,
	stdout, stderr io.Writer,
) int {
	if reviewState != reviewStatePending {
		fmt.Fprintf(stdout, "review: %s %s\n", reviewID, reviewState)
		return 0
	}
	if _, err := gh.GraphQL(ctx, deps.GH, submitReviewMutation, gh.TypedVar("id", reviewID)); err != nil {
		writeGHStderr(stderr, err)
		fmt.Fprintf(
			stderr,
			"pr-review-resolve: PR #%d thread %s: posted the reply but could not submit review %s that owns it; the reply exists but is hidden until that pending review is submitted\n",
			options.PullRequest,
			options.ThreadID,
			reviewID,
		)
		return 1
	}
	fmt.Fprintf(stdout, "review: submitted %s\n", reviewID)
	return 0
}
