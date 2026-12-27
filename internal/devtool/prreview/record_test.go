package prreview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

const unitRecordHead = "0123456789abcdef0123456789abcdef01234567"

type fakeRecordGH struct {
	head       string
	headErr    error
	login      string
	loginErr   error
	reviews    []map[string]any
	reviewsErr error
	postErr    error
	postedBody string
	calls      []string
}

func newFakeRecordGH() *fakeRecordGH {
	return &fakeRecordGH{
		head:    unitRecordHead,
		login:   "loop-bot",
		reviews: []map[string]any{},
	}
}

func (f *fakeRecordGH) runner() gh.Runner {
	return gh.RunnerFunc(func(_ context.Context, args ...string) (string, error) {
		joined := strings.Join(args, " ")
		f.calls = append(f.calls, joined)
		switch {
		case len(args) >= 2 && args[0] == "pr" && args[1] == "view":
			if f.headErr != nil {
				return "", f.headErr
			}
			return fmt.Sprintf(`{"headRefOid":%q}`, f.head), nil
		case len(args) >= 2 && args[0] == "api" && args[1] == "user":
			if f.loginErr != nil {
				return "", f.loginErr
			}
			return fmt.Sprintf(`{"login":%q}`, f.login), nil
		case len(args) >= 2 && args[0] == "api" && strings.Contains(joined, "/reviews"):
			if f.reviewsErr != nil {
				return "", f.reviewsErr
			}
			reviews := f.reviews
			if reviews == nil {
				reviews = []map[string]any{}
			}
			data, err := json.Marshal([][]map[string]any{reviews})
			if err != nil {
				return "", err
			}
			return string(data), nil
		case len(args) >= 2 && args[0] == "pr" && args[1] == "review":
			bodyPath := ""
			for index := 0; index+1 < len(args); index++ {
				if args[index] == "--body-file" {
					bodyPath = args[index+1]
				}
			}
			if bodyPath == "" {
				return "", fmt.Errorf("post without --body-file")
			}
			body, err := os.ReadFile(bodyPath)
			if err != nil {
				return "", err
			}
			f.postedBody = string(body)
			if f.postErr != nil {
				return "", f.postErr
			}
			return "", nil
		default:
			return "", fmt.Errorf("unexpected gh call: %s", joined)
		}
	})
}

func writeRecordBodyFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "body.md")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write body: %v", err)
	}
	return path
}

func runRecordForTest(
	t *testing.T,
	fake *fakeRecordGH,
	options RecordOptions,
) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Record(context.Background(), options, Deps{
		GH:         fake.runner(),
		Git:        nil,
		Clock:      fixedStateClock(),
		Sleeper:    nil,
		RepoRoot:   "",
		Classifier: nil,
	}, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestRecordPostsMarkerAndBody(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body string
	}{
		{"trailing newline body", "## Delegated review\n\nFindings.\n"},
		{"body without trailing newline", "No trailing newline"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := newFakeRecordGH()
			bodyFile := writeRecordBodyFile(t, tc.body)
			code, stdout, stderr := runRecordForTest(t, fake, RecordOptions{
				PullRequest: 42,
				Source:      "delegated",
				SHA:         unitRecordHead,
				BodyFile:    bodyFile,
			})
			if code != 0 {
				t.Fatalf("status = %d, want 0; stderr %s", code, stderr)
			}
			wantBody := "<!-- review-record source=delegated sha=" + unitRecordHead + " -->\n" + tc.body
			if fake.postedBody != wantBody {
				t.Errorf("posted body = %q, want %q", fake.postedBody, wantBody)
			}
			if !strings.Contains(stdout, "pr-review-record: PR #42: posted delegated record at "+unitRecordHead) {
				t.Errorf("stdout = %q, want posted line", stdout)
			}
			calls := strings.Join(fake.calls, "\n")
			headIndex := strings.Index(calls, "pr view 42 --json headRefOid")
			loginIndex := strings.Index(calls, "api user")
			reviewsIndex := strings.Index(calls, "api repos/{owner}/{repo}/pulls/42/reviews --paginate --slurp")
			postIndex := strings.Index(calls, "pr review 42 --comment --body-file ")
			if headIndex < 0 || loginIndex < 0 || reviewsIndex < 0 || postIndex < 0 {
				t.Fatalf("missing call:\n%s", calls)
			}
			if headIndex >= loginIndex || loginIndex >= reviewsIndex || reviewsIndex >= postIndex {
				t.Errorf("call order wrong:\n%s", calls)
			}
		})
	}
}

func TestRecordNormalizesUppercaseSHA(t *testing.T) {
	t.Parallel()
	fake := newFakeRecordGH()
	bodyFile := writeRecordBodyFile(t, "The findings.\n")
	code, stdout, stderr := runRecordForTest(t, fake, RecordOptions{
		PullRequest: 42,
		Source:      "greptile",
		SHA:         strings.ToUpper(unitRecordHead),
		BodyFile:    bodyFile,
	})
	if code != 0 {
		t.Fatalf("status = %d, want 0; stderr %s", code, stderr)
	}
	if !strings.Contains(fake.postedBody, "sha="+unitRecordHead) {
		t.Errorf("posted body = %q, want lowercase sha", fake.postedBody)
	}
	if !strings.Contains(stdout, "posted greptile record at "+unitRecordHead) {
		t.Errorf("stdout = %q, want lowercase sha", stdout)
	}
}

func TestRecordTrimsHeadAndLoginLineEndings(t *testing.T) {
	t.Parallel()
	t.Run("head line endings are trimmed before comparison", func(t *testing.T) {
		t.Parallel()
		fake := newFakeRecordGH()
		fake.head = unitRecordHead + "\r\n"
		bodyFile := writeRecordBodyFile(t, "The findings.\n")
		code, stdout, stderr := runRecordForTest(t, fake, RecordOptions{
			PullRequest: 42, Source: "delegated", SHA: unitRecordHead, BodyFile: bodyFile,
		})
		if code != 0 {
			t.Fatalf("status = %d, want 0; stderr %s", code, stderr)
		}
		if !strings.Contains(stdout, "posted delegated record at "+unitRecordHead) {
			t.Errorf("stdout = %q, want posted line", stdout)
		}
	})

	t.Run("login line endings are trimmed before matching a pending review", func(t *testing.T) {
		t.Parallel()
		fake := newFakeRecordGH()
		fake.login = "loop-bot\r\n"
		fake.reviews = []map[string]any{{
			"id":    123,
			"state": "PENDING",
			"user":  map[string]any{"login": "loop-bot"},
		}}
		bodyFile := writeRecordBodyFile(t, "The findings.\n")
		code, _, stderr := runRecordForTest(t, fake, RecordOptions{
			PullRequest: 42, Source: "delegated", SHA: unitRecordHead, BodyFile: bodyFile,
		})
		if code != 1 || !strings.Contains(stderr, "PENDING") {
			t.Fatalf("status = %d, stderr = %q, want pending review refusal", code, stderr)
		}
	})
}

func TestPendingReviewIDReturnsZeroWhenNoneMatches(t *testing.T) {
	t.Parallel()
	var review gh.Review
	review.ID = 8
	review.State = "COMMENTED"
	review.User.Login = "loop-bot"
	id, found := pendingReviewID([]gh.Review{review}, "loop-bot")
	if id != 0 || found {
		t.Fatalf("pendingReviewID = %d, %t; want 0, false", id, found)
	}
}

func TestCloseRecordFileReturnsTheCloseError(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "close-record-*")
	if err != nil {
		t.Fatalf("create temp: %v", err)
	}
	path := file.Name()
	if err := file.Close(); err != nil {
		t.Fatalf("first close: %v", err)
	}
	if err := closeRecordFile(file); err == nil {
		t.Fatal("closeRecordFile on an already closed file = nil, want an error")
	}
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove temp: %v", err)
	}
}

func TestRecordRefusals(t *testing.T) {
	t.Parallel()
	t.Run("refuses a sha that is not the current head", func(t *testing.T) {
		t.Parallel()
		fake := newFakeRecordGH()
		fake.head = "89abcdef89abcdef89abcdef89abcdef89abcdef"
		bodyFile := writeRecordBodyFile(t, "The findings.\n")
		code, _, stderr := runRecordForTest(t, fake, RecordOptions{
			PullRequest: 42, Source: "delegated", SHA: unitRecordHead, BodyFile: bodyFile,
		})
		if code != 1 {
			t.Fatalf("status = %d, want 1", code)
		}
		if !strings.Contains(stderr, unitRecordHead) || !strings.Contains(stderr, fake.head) {
			t.Errorf("stderr = %q, want both commits named", stderr)
		}
		if len(fake.calls) != 1 || !strings.Contains(strings.Join(fake.calls, "\n"), "pr view 42 --json headRefOid") {
			t.Errorf("calls = %v, want only head read", fake.calls)
		}
		if fake.postedBody != "" {
			t.Errorf("posted body = %q, want none", fake.postedBody)
		}
	})

	t.Run("refuses while the running account has a pending review", func(t *testing.T) {
		t.Parallel()
		fake := newFakeRecordGH()
		fake.reviews = []map[string]any{{
			"id":    123,
			"state": "PENDING",
			"user":  map[string]any{"login": "loop-bot"},
		}}
		bodyFile := writeRecordBodyFile(t, "The findings.\n")
		code, _, stderr := runRecordForTest(t, fake, RecordOptions{
			PullRequest: 42, Source: "delegated", SHA: unitRecordHead, BodyFile: bodyFile,
		})
		if code != 1 {
			t.Fatalf("status = %d, want 1", code)
		}
		for _, want := range []string{
			"PENDING", "loop-bot", "123", "submit it before posting a record",
			"gh api --method POST repos/{owner}/{repo}/pulls/42/reviews/123/events -f event=COMMENT",
		} {
			if !strings.Contains(stderr, want) {
				t.Errorf("stderr %q does not contain %q", stderr, want)
			}
		}
		if strings.Contains(stderr, "pullRequestReviewId") {
			t.Errorf("stderr names GraphQL recovery: %q", stderr)
		}
		if strings.Contains(strings.Join(fake.calls, "\n"), "pr review 42") {
			t.Errorf("posted despite pending review: %v", fake.calls)
		}
	})

	t.Run("a pending review by another account does not block", func(t *testing.T) {
		t.Parallel()
		fake := newFakeRecordGH()
		fake.reviews = []map[string]any{
			{"id": 7, "state": "PENDING", "user": map[string]any{"login": "someone-else"}},
			{"id": 8, "state": "COMMENTED", "user": map[string]any{"login": "loop-bot"}},
		}
		bodyFile := writeRecordBodyFile(t, "The findings.\n")
		code, _, stderr := runRecordForTest(t, fake, RecordOptions{
			PullRequest: 42, Source: "delegated", SHA: unitRecordHead, BodyFile: bodyFile,
		})
		if code != 0 {
			t.Fatalf("status = %d, want 0; stderr %s", code, stderr)
		}
		if !strings.Contains(strings.Join(fake.calls, "\n"), "pr review 42 --comment --body-file ") {
			t.Errorf("calls = %v, want post", fake.calls)
		}
	})
}

func TestRecordReadAndPostFailures(t *testing.T) {
	t.Parallel()
	bodyFile := writeRecordBodyFile(t, "The findings.\n")
	cases := []struct {
		name       string
		setup      func(*fakeRecordGH)
		wantErr    string
		wantStderr string
	}{
		{
			"head read failure",
			func(fake *fakeRecordGH) {
				fake.headErr = &gh.CommandError{Stderr: "HTTP 500\n", ExitCode: 1}
			},
			"could not read the head of PR #42",
			"HTTP 500",
		},
		{
			"account read failure",
			func(fake *fakeRecordGH) {
				fake.loginErr = &gh.CommandError{Stderr: "HTTP 500\n", ExitCode: 1}
			},
			"could not read the account running this script",
			"HTTP 500",
		},
		{
			"reviews read failure",
			func(fake *fakeRecordGH) {
				fake.reviewsErr = &gh.CommandError{Stderr: "HTTP 401: Bad credentials\n", ExitCode: 1}
			},
			"could not read the reviews on PR #42: HTTP 401: Bad credentials",
			"",
		},
		{
			"post failure",
			func(fake *fakeRecordGH) {
				fake.postErr = &gh.CommandError{Stderr: "HTTP 422: Unprocessable Entity\n", ExitCode: 1}
			},
			"could not post the record to PR #42",
			"Unprocessable Entity",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := newFakeRecordGH()
			tc.setup(fake)
			code, _, stderr := runRecordForTest(t, fake, RecordOptions{
				PullRequest: 42, Source: "delegated", SHA: unitRecordHead, BodyFile: bodyFile,
			})
			if code != 1 {
				t.Fatalf("status = %d, want 1", code)
			}
			if !strings.Contains(stderr, tc.wantErr) {
				t.Errorf("stderr %q does not contain %q", stderr, tc.wantErr)
			}
			if tc.wantStderr != "" && !strings.Contains(stderr, tc.wantStderr) {
				t.Errorf("stderr %q does not contain %q", stderr, tc.wantStderr)
			}
		})
	}
}

func TestRecordUsageValidation(t *testing.T) {
	t.Parallel()
	bodyFile := writeRecordBodyFile(t, "The findings.\n")
	emptyFile := writeRecordBodyFile(t, "")
	cases := []struct {
		name    string
		options RecordOptions
		wantErr string
	}{
		{
			"bad PR",
			RecordOptions{PullRequest: 0, Source: "delegated", SHA: unitRecordHead, BodyFile: bodyFile},
			"expected a pull request number",
		},
		{
			"unknown source",
			RecordOptions{PullRequest: 42, Source: "human", SHA: unitRecordHead, BodyFile: bodyFile},
			"expected a source of delegated or greptile",
		},
		{
			"short sha",
			RecordOptions{PullRequest: 42, Source: "delegated", SHA: "0123456", BodyFile: bodyFile},
			"expected a 40-character commit sha",
		},
		{
			"non-hex sha",
			RecordOptions{PullRequest: 42, Source: "delegated", SHA: strings.Repeat("g", 40), BodyFile: bodyFile},
			"expected a 40-character commit sha",
		},
		{
			"missing body file",
			RecordOptions{
				PullRequest: 42, Source: "delegated", SHA: unitRecordHead,
				BodyFile: filepath.Join(t.TempDir(), "nope"),
			},
			"body file does not exist",
		},
		{
			"empty body file",
			RecordOptions{PullRequest: 42, Source: "delegated", SHA: unitRecordHead, BodyFile: emptyFile},
			"body file is empty",
		},
		{
			"body path is not a regular file",
			RecordOptions{PullRequest: 42, Source: "delegated", SHA: unitRecordHead, BodyFile: t.TempDir()},
			"body file does not exist",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := newFakeRecordGH()
			code, _, stderr := runRecordForTest(t, fake, tc.options)
			if code != 2 {
				t.Fatalf("status = %d, want 2", code)
			}
			if !strings.HasPrefix(stderr, "pr-review-record: ") || !strings.Contains(stderr, tc.wantErr) {
				t.Errorf("stderr = %q, want prefix and %q", stderr, tc.wantErr)
			}
			if len(fake.calls) != 0 {
				t.Errorf("calls = %v, want none on usage error", fake.calls)
			}
		})
	}
}

func TestRecordAcceptsPullRequestOne(t *testing.T) {
	t.Parallel()
	fake := newFakeRecordGH()
	bodyFile := writeRecordBodyFile(t, "The findings.\n")
	code, _, stderr := runRecordForTest(t, fake, RecordOptions{
		PullRequest: 1, Source: "delegated", SHA: unitRecordHead, BodyFile: bodyFile,
	})
	if code != 0 {
		t.Fatalf("status = %d, want 0; stderr %s", code, stderr)
	}
}

func TestRecordBodyReadAndWriteFailures(t *testing.T) {
	bodyFile := writeRecordBodyFile(t, "The findings.\n")

	t.Run("body read failure", func(t *testing.T) {
		previous := readRecordBodyFile
		readRecordBodyFile = func(string) ([]byte, error) { return nil, errors.New("read failed") }
		t.Cleanup(func() { readRecordBodyFile = previous })
		code, _, stderr := runRecordForTest(t, newFakeRecordGH(), RecordOptions{
			PullRequest: 42, Source: "delegated", SHA: unitRecordHead, BodyFile: bodyFile,
		})
		if code != 1 || !strings.Contains(stderr, "could not read the body file") {
			t.Fatalf("status = %d stderr = %q", code, stderr)
		}
	})

	t.Run("temporary body creation failure", func(t *testing.T) {
		notDir := filepath.Join(t.TempDir(), "not-dir")
		if err := os.WriteFile(notDir, []byte("file"), 0o600); err != nil {
			t.Fatalf("write TMPDIR blocker: %v", err)
		}
		t.Setenv("TMPDIR", notDir)
		code, _, stderr := runRecordForTest(t, newFakeRecordGH(), RecordOptions{
			PullRequest: 42, Source: "delegated", SHA: unitRecordHead, BodyFile: bodyFile,
		})
		if code != 1 || !strings.Contains(stderr, "could not create a temporary body file") {
			t.Fatalf("status = %d stderr = %q", code, stderr)
		}
	})

	t.Run("body write failure", func(t *testing.T) {
		previous := createRecordTemp
		createdPath := ""
		createRecordTemp = func(string, string) (*os.File, error) {
			file, err := os.CreateTemp(t.TempDir(), "record-closed-*")
			if err != nil {
				return nil, err
			}
			createdPath = file.Name()
			if closeErr := file.Close(); closeErr != nil {
				return nil, closeErr
			}
			return file, nil
		}
		t.Cleanup(func() { createRecordTemp = previous })
		code, _, stderr := runRecordForTest(t, newFakeRecordGH(), RecordOptions{
			PullRequest: 42, Source: "delegated", SHA: unitRecordHead, BodyFile: bodyFile,
		})
		if code != 1 || !strings.Contains(stderr, "could not create a temporary body file") {
			t.Fatalf("status = %d stderr = %q", code, stderr)
		}
		if _, err := os.Stat(createdPath); !os.IsNotExist(err) {
			t.Errorf("temp body %s still exists: err = %v", createdPath, err)
		}
	})

	t.Run("body write failure with a successful close", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "read-only-body")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatalf("write temp body path: %v", err)
		}
		previous := createRecordTemp
		createRecordTemp = func(string, string) (*os.File, error) {
			return os.Open(path)
		}
		t.Cleanup(func() { createRecordTemp = previous })
		code, _, stderr := runRecordForTest(t, newFakeRecordGH(), RecordOptions{
			PullRequest: 42, Source: "delegated", SHA: unitRecordHead, BodyFile: bodyFile,
		})
		if code != 1 || !strings.Contains(stderr, "could not create a temporary body file") {
			t.Fatalf("status = %d stderr = %q", code, stderr)
		}
	})

	t.Run("body close failure", func(t *testing.T) {
		previousCreate := createRecordTemp
		createdPath := ""
		createRecordTemp = func(string, string) (*os.File, error) {
			file, err := os.CreateTemp(t.TempDir(), "record-close-*")
			if err != nil {
				return nil, err
			}
			createdPath = file.Name()
			return file, nil
		}
		t.Cleanup(func() { createRecordTemp = previousCreate })
		previous := closeRecordFile
		closeRecordFile = func(*os.File) error { return errors.New("close failed") }
		t.Cleanup(func() { closeRecordFile = previous })
		code, _, stderr := runRecordForTest(t, newFakeRecordGH(), RecordOptions{
			PullRequest: 42, Source: "delegated", SHA: unitRecordHead, BodyFile: bodyFile,
		})
		if code != 1 || !strings.Contains(stderr, "could not create a temporary body file") ||
			!strings.Contains(stderr, "close failed") {
			t.Fatalf("status = %d stderr = %q", code, stderr)
		}
		if _, err := os.Stat(createdPath); !os.IsNotExist(err) {
			t.Errorf("temp body %s still exists: err = %v", createdPath, err)
		}
	})
}

func TestRecordUsesDefaultDeps(t *testing.T) {
	binDir := t.TempDir()
	testutil.WriteExecutable(t, filepath.Join(binDir, "gh"), []byte(
		"#!/bin/sh\nprintf 'HTTP 500: fake gh\\n' >&2\nexit 1\n",
	))
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	bodyFile := writeRecordBodyFile(t, "The findings.\n")
	var stdout, stderr bytes.Buffer
	code := Record(context.Background(), RecordOptions{
		PullRequest: 42, Source: "delegated", SHA: unitRecordHead, BodyFile: bodyFile,
	}, Deps{}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "could not read the head of PR #42") {
		t.Fatalf("status = %d stderr = %q, want default gh failure to be reported", code, stderr.String())
	}
}
