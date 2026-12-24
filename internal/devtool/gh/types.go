package gh

import (
	"context"
	"fmt"
	"strconv"
)

// User is a GitHub account reference.
type User struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

// Label is a GitHub label.
type Label struct {
	Name string `json:"name"`
}

// PullRequest is the shared pull-request view shape.
type PullRequest struct {
	Number           int      `json:"number"`
	Title            string   `json:"title"`
	State            string   `json:"state"`
	HeadRefOid       string   `json:"headRefOid"`
	HeadRefName      string   `json:"headRefName"`
	BaseRefName      string   `json:"baseRefName"`
	BaseRefOid       string   `json:"baseRefOid"`
	ReviewDecision   string   `json:"reviewDecision"`
	Mergeable        string   `json:"mergeable"`
	MergeStateStatus string   `json:"mergeStateStatus"`
	ChangedFiles     int      `json:"changedFiles"`
	IsDraft          bool     `json:"isDraft"`
	IsInMergeQueue   bool     `json:"isInMergeQueue"`
	Author           User     `json:"author"`
	Labels           []Label  `json:"labels"`
	MergeCommit      *Commit  `json:"mergeCommit"`
	BaseRef          *BaseRef `json:"defaultBranchRef"`
}

// Commit is a commit reference.
type Commit struct {
	OID string `json:"oid"`
}

// BaseRef is a branch reference returned by `gh repo view`.
type BaseRef struct {
	Name string `json:"name"`
}

// Review is a pull-request review.
type Review struct {
	ID          int64  `json:"id"`
	User        User   `json:"user"`
	Author      User   `json:"author"`
	State       string `json:"state"`
	Body        string `json:"body"`
	CommitID    string `json:"commit_id"`
	SubmittedAt string `json:"submitted_at"`
	HTMLURL     string `json:"html_url"`
}

// Login returns the reviewer login from either REST or GraphQL shape.
func (r Review) Login() string {
	if r.User.Login != "" {
		return r.User.Login
	}
	return r.Author.Login
}

// IssueComment is a pull-request issue comment.
type IssueComment struct {
	ID        int64  `json:"id"`
	User      User   `json:"user"`
	Body      string `json:"body"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
	HTMLURL   string `json:"html_url"`
}

// IssueEvent is a pull-request timeline event.
type IssueEvent struct {
	Event     string `json:"event"`
	Label     Label  `json:"label"`
	Actor     User   `json:"actor"`
	CreatedAt string `json:"created_at"`
	Issue     struct {
		HTMLURL     string `json:"html_url"`
		PullRequest *struct {
			URL string `json:"url"`
		} `json:"pull_request"`
	} `json:"issue"`
}

// ChangedFile is one entry in a pull request's changed-file list.
type ChangedFile struct {
	Filename         string `json:"filename"`
	PreviousFilename string `json:"previous_filename"`
}

// AccountLogin returns the authenticated gh account login.
func AccountLogin(ctx context.Context, runner Runner) (string, error) {
	var account struct {
		Login string `json:"login"`
	}
	if err := RunJSON(ctx, runner, &account, apiCommand, "user"); err != nil {
		return "", err
	}
	return account.Login, nil
}

// CollaboratorPermission returns login's repository permission. A
// non-collaborator is an HTTP 404 failure the caller decides how to treat.
func CollaboratorPermission(ctx context.Context, runner Runner, login string) (string, error) {
	var result struct {
		Permission string `json:"permission"`
	}
	path := fmt.Sprintf("repos/{owner}/{repo}/collaborators/%s/permission", login)
	if err := RunJSON(ctx, runner, &result, apiCommand, path); err != nil {
		return "", err
	}
	return result.Permission, nil
}

// RepoNameWithOwner returns the current repository's owner/name.
func RepoNameWithOwner(ctx context.Context, runner Runner) (string, error) {
	var repo struct {
		NameWithOwner string `json:"nameWithOwner"`
	}
	if err := RunJSON(ctx, runner, &repo, "repo", "view", "--json", "nameWithOwner"); err != nil {
		return "", err
	}
	return repo.NameWithOwner, nil
}

// PullRequestHead returns the head commit GitHub reports for pr.
func PullRequestHead(ctx context.Context, runner Runner, pr int) (string, error) {
	var view struct {
		HeadRefOid string `json:"headRefOid"`
	}
	if err := RunJSON(ctx, runner, &view, "pr", "view", strconv.Itoa(pr), "--json", "headRefOid"); err != nil {
		return "", err
	}
	return view.HeadRefOid, nil
}

// IssueComments reads every issue comment on pr.
func IssueComments(ctx context.Context, runner Runner, pr int) ([]IssueComment, error) {
	return APIPaginatedSlurp[IssueComment](ctx, runner, fmt.Sprintf("repos/{owner}/{repo}/issues/%d/comments", pr))
}

// Reviews reads every review on pr.
func Reviews(ctx context.Context, runner Runner, pr int) ([]Review, error) {
	return APIPaginatedSlurp[Review](ctx, runner, fmt.Sprintf("repos/{owner}/{repo}/pulls/%d/reviews", pr))
}

// ChangedFiles reads every changed file on pr.
func ChangedFiles(ctx context.Context, runner Runner, pr int) ([]ChangedFile, error) {
	return APIPaginatedSlurp[ChangedFile](ctx, runner, fmt.Sprintf("repos/{owner}/{repo}/pulls/%d/files", pr))
}

// IssueEvents reads every timeline event on pr.
func IssueEvents(ctx context.Context, runner Runner, pr int) ([]IssueEvent, error) {
	return APIPaginatedRaw[IssueEvent](ctx, runner, fmt.Sprintf("repos/{owner}/{repo}/issues/%d/events", pr))
}
