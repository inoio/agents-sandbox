package gh

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestAccountRepoAndHeadQueries(t *testing.T) {
	t.Run("account login", func(t *testing.T) {
		var gotArgs string
		runner := RunnerFunc(func(_ context.Context, args ...string) (string, error) {
			gotArgs = fmt.Sprint(args)
			return `{"login":"runner"}`, nil
		})
		login, err := AccountLogin(context.Background(), runner)
		if err != nil || login != "runner" {
			t.Fatalf("AccountLogin = %q, %v", login, err)
		}
		if gotArgs != "[api user]" {
			t.Fatalf("args = %s, want [api user]", gotArgs)
		}
	})

	t.Run("repository name", func(t *testing.T) {
		var gotArgs string
		runner := RunnerFunc(func(_ context.Context, args ...string) (string, error) {
			gotArgs = fmt.Sprint(args)
			return `{"nameWithOwner":"inoio/agents-sandbox"}`, nil
		})
		name, err := RepoNameWithOwner(context.Background(), runner)
		if err != nil || name != "inoio/agents-sandbox" {
			t.Fatalf("RepoNameWithOwner = %q, %v", name, err)
		}
		if gotArgs != "[repo view --json nameWithOwner]" {
			t.Fatalf("args = %s", gotArgs)
		}
	})

	t.Run("pull request head", func(t *testing.T) {
		var gotArgs string
		runner := RunnerFunc(func(_ context.Context, args ...string) (string, error) {
			gotArgs = fmt.Sprint(args)
			return `{"headRefOid":"abc123"}`, nil
		})
		head, err := PullRequestHead(context.Background(), runner, 7)
		if err != nil || head != "abc123" {
			t.Fatalf("PullRequestHead = %q, %v", head, err)
		}
		if gotArgs != "[pr view 7 --json headRefOid]" {
			t.Fatalf("args = %s", gotArgs)
		}
	})
}

func TestReviewsDecode(t *testing.T) {
	var gotArgs string
	runner := RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		gotArgs = fmt.Sprint(args)
		return `[[{"id":11,"user":{"login":"coderabbitai[bot]","type":"Bot"},"state":"COMMENTED","body":"finding","commit_id":"abc","submitted_at":"2026-01-02T03:04:05Z","html_url":"https://example/11"}]]`, nil
	})
	reviews, err := Reviews(context.Background(), runner, 7)
	if err != nil {
		t.Fatalf("Reviews: %v", err)
	}
	if len(reviews) != 1 {
		t.Fatalf("reviews = %+v, want one", reviews)
	}
	review := reviews[0]
	if review.ID != 11 || review.Login() != "coderabbitai[bot]" || review.State != "COMMENTED" ||
		review.Body != "finding" || review.CommitID != "abc" ||
		review.SubmittedAt != "2026-01-02T03:04:05Z" || review.HTMLURL == "" {
		t.Fatalf("review = %+v", review)
	}
	if gotArgs != "[api repos/{owner}/{repo}/pulls/7/reviews --paginate --slurp]" {
		t.Fatalf("args = %s", gotArgs)
	}
}

func TestIssueCollectionsDecode(t *testing.T) {
	runner := RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		call := fmt.Sprint(args)
		switch {
		case strings.Contains(call, "/issues/7/comments"):
			return `[[{"id":1,"user":{"login":"alice"},"body":"hi","created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z","html_url":"https://example/c1"}]]`, nil
		case strings.Contains(call, "/pulls/7/files"):
			return `[[{"filename":"a.go","previous_filename":"b.go"}]]`, nil
		case strings.Contains(call, "/issues/7/events"):
			return `[{"event":"labeled","label":{"name":"review-ready"},"actor":{"login":"alice"},"created_at":"2026-01-01T00:00:00Z","issue":{"html_url":"https://example/7","pull_request":{"url":"https://api/7"}}}]`, nil
		default:
			t.Fatalf("unexpected gh call: %s", call)
			return "", nil
		}
	})
	comments, err := IssueComments(context.Background(), runner, 7)
	if err != nil || len(comments) != 1 || comments[0].User.Login != "alice" || comments[0].Body != "hi" {
		t.Fatalf("IssueComments = %+v, %v", comments, err)
	}
	files, err := ChangedFiles(context.Background(), runner, 7)
	if err != nil || len(files) != 1 || files[0].Filename != "a.go" || files[0].PreviousFilename != "b.go" {
		t.Fatalf("ChangedFiles = %+v, %v", files, err)
	}
	events, err := APIPaginatedRaw[IssueEvent](
		context.Background(),
		runner,
		"repos/{owner}/{repo}/issues/7/events",
	)
	if err != nil || len(events) != 1 || events[0].Event != "labeled" ||
		events[0].Label.Name != "review-ready" || events[0].Actor.Login != "alice" ||
		events[0].Issue.HTMLURL != "https://example/7" || events[0].Issue.PullRequest == nil {
		t.Fatalf("IssueEvents = %+v, %v", events, err)
	}
}

func TestReviewLoginFallsBackToAuthor(t *testing.T) {
	var review Review
	if err := json.Unmarshal([]byte(`{"author":{"login":"bob"}}`), &review); err != nil {
		t.Fatalf("unmarshal review: %v", err)
	}
	if got := review.Login(); got != "bob" {
		t.Fatalf("Login = %q, want bob", got)
	}
}

func TestTypeQueriesPropagateErrors(t *testing.T) {
	wantErr := errors.New("gh failed")
	failing := RunnerFunc(func(context.Context, ...string) (string, error) {
		return "", wantErr
	})
	if _, err := AccountLogin(context.Background(), failing); !errors.Is(err, wantErr) {
		t.Fatalf("AccountLogin error = %v, want %v", err, wantErr)
	}
	if _, err := CollaboratorPermission(context.Background(), failing, "alice"); !errors.Is(err, wantErr) {
		t.Fatalf("CollaboratorPermission error = %v, want %v", err, wantErr)
	}
	if _, err := RepoNameWithOwner(context.Background(), failing); !errors.Is(err, wantErr) {
		t.Fatalf("RepoNameWithOwner error = %v, want %v", err, wantErr)
	}
	if _, err := PullRequestHead(context.Background(), failing, 7); !errors.Is(err, wantErr) {
		t.Fatalf("PullRequestHead error = %v, want %v", err, wantErr)
	}
}

func TestCollaboratorPermission(t *testing.T) {
	var gotArgs string
	runner := RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		gotArgs = fmt.Sprint(args)
		return `{"permission":"admin"}`, nil
	})
	permission, err := CollaboratorPermission(context.Background(), runner, "alice")
	if err != nil || permission != "admin" {
		t.Fatalf("CollaboratorPermission = %q, %v", permission, err)
	}
	if gotArgs != "[api repos/{owner}/{repo}/collaborators/alice/permission]" {
		t.Fatalf("args = %s", gotArgs)
	}
}
