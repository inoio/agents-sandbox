package gh

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"

	"github.com/inoio/agents-sandbox/internal/devtool/proc"
)

const apiSubcommand = "api"

// CommandError is a failed gh invocation carrying stderr and exit status.
type CommandError struct {
	Stderr   string
	ExitCode int
}

// Error returns the captured stderr, or a generic message when gh wrote none.
func (e *CommandError) Error() string {
	if message := strings.TrimSpace(e.Stderr); message != "" {
		return message
	}
	return fmt.Sprintf("gh exited with status %d", e.ExitCode)
}

const apiCommand = "api"

// Runner runs gh and returns its stdout without trailing newlines.
type Runner interface {
	Run(ctx context.Context, args ...string) (string, error)
}

// RunnerFunc adapts a function to Runner.
type RunnerFunc func(ctx context.Context, args ...string) (string, error)

// Run implements Runner.
//
//deadcode:ignore reason="test adapter for gh.Runner used by command test packages"
func (f RunnerFunc) Run(ctx context.Context, args ...string) (string, error) {
	return f(ctx, args...)
}

// Default returns the production gh runner.
func Default() Runner {
	return defaultRunner{}
}

type defaultRunner struct{}

var procRun = proc.Run

func (defaultRunner) Run(ctx context.Context, args ...string) (string, error) {
	output, err := procRun(ctx, append([]string{"gh"}, args...), proc.Options{Dir: "", Env: nil, Stdin: nil, Grace: 0})
	stdout := strings.TrimRight(output.Stdout, "\n")
	if commandErr, ok := errors.AsType[*proc.Error](err); ok {
		return stdout, &CommandError{Stderr: commandErr.Stderr, ExitCode: commandErr.ExitCode}
	}
	return stdout, err
}

// Stderr returns the stderr a failed gh invocation wrote.
func Stderr(err error) string {
	if commandErr, ok := errors.AsType[*CommandError](err); ok {
		return commandErr.Stderr
	}
	if procErr, ok := errors.AsType[*proc.Error](err); ok {
		return procErr.Stderr
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return string(exitErr.Stderr)
	}
	return ""
}

// ExitStatus maps a failed gh invocation to its exit status.
func ExitStatus(err error) int {
	if commandErr, ok := errors.AsType[*CommandError](err); ok {
		return max(commandErr.ExitCode, 1)
	}
	if procErr, ok := errors.AsType[*proc.Error](err); ok {
		return max(procErr.ExitCode, 1)
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return max(exitErr.ExitCode(), 1)
	}
	return 1
}

// Combined returns stdout and stderr joined as a shell `2>&1` capture would,
// along with the command error.
func Combined(ctx context.Context, runner Runner, args ...string) (string, error) {
	stdout, err := runner.Run(ctx, args...)
	stderr := Stderr(err)
	if stderr == "" {
		return stdout, err
	}
	if stdout == "" {
		return stderr, err
	}
	return stdout + "\n" + stderr, err
}

// RunJSON runs gh and decodes its stdout into target.
func RunJSON(ctx context.Context, runner Runner, target any, args ...string) error {
	output, err := runner.Run(ctx, args...)
	if err != nil {
		return err
	}
	if strings.TrimSpace(output) == "" {
		return errors.New("gh returned no JSON")
	}
	if err := json.Unmarshal([]byte(output), target); err != nil {
		return err
	}
	return nil
}

// APIPaginatedSlurp runs `gh api <path> --paginate --slurp` and flattens the
// outer page array into one slice.
func APIPaginatedSlurp[T any](ctx context.Context, runner Runner, path string, extra ...string) ([]T, error) {
	args := append([]string{apiSubcommand, path, "--paginate", "--slurp"}, extra...)
	output, err := runner.Run(ctx, args...)
	if err != nil {
		return nil, err
	}
	var pages [][]T
	if err := json.Unmarshal([]byte(output), &pages); err != nil {
		return nil, err
	}
	items := make([]T, 0)
	for _, page := range pages {
		items = append(items, page...)
	}
	return items, nil
}

// APIPaginatedRaw runs `gh api <path> --paginate` and flattens the concatenated
// JSON page arrays into one slice.
//
//deadcode:ignore reason="stacked follow-up #1508 wires this from the CodeRabbit sweep; remove the marker when it lands"
func APIPaginatedRaw[T any](ctx context.Context, runner Runner, path string, extra ...string) ([]T, error) {
	args := append([]string{apiSubcommand, path, "--paginate"}, extra...)
	output, err := runner.Run(ctx, args...)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(strings.NewReader(output))
	items := make([]T, 0)
	for {
		var page []T
		decodeErr := decoder.Decode(&page)
		if errors.Is(decodeErr, io.EOF) {
			break
		}
		if decodeErr != nil {
			return nil, decodeErr
		}
		items = append(items, page...)
	}
	return items, nil
}

// Variable is one GraphQL variable argument for `gh api graphql`.
type Variable struct {
	Name  string
	Value string
	Typed bool
}

// StringVar passes name=value as a GraphQL string variable (-f).
func StringVar(name, value string) Variable {
	return Variable{Name: name, Value: value, Typed: false}
}

// TypedVar passes name=value preserving gh's type inference (-F).
func TypedVar(name, value string) Variable {
	return Variable{Name: name, Value: value, Typed: true}
}

// GraphQL runs a GraphQL query with variables.
func GraphQL(ctx context.Context, runner Runner, query string, variables ...Variable) (string, error) {
	args := []string{apiSubcommand, "graphql", "-f", "query=" + query}
	for _, variable := range variables {
		flag := "-f"
		if variable.Typed {
			flag = "-F"
		}
		args = append(args, flag, variable.Name+"="+variable.Value)
	}
	return runner.Run(ctx, args...)
}

// GraphQLJSON runs a GraphQL query and decodes its response into target.
func GraphQLJSON(ctx context.Context, runner Runner, target any, query string, variables ...Variable) error {
	output, err := GraphQL(ctx, runner, query, variables...)
	if err != nil {
		return err
	}
	if strings.TrimSpace(output) == "" {
		return errors.New("gh returned no JSON")
	}
	if err := json.Unmarshal([]byte(output), target); err != nil {
		return err
	}
	return nil
}

// User is a GitHub account reference.
type User struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

// Label is a GitHub label.
type Label struct {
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
