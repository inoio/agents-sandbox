package vm

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
)

// worktreeHTTPResult builds a successful worktree curl result whose stdout is
// body followed by the HTTP status trailer curl writes out.
func worktreeHTTPResult(status int, body string) msb.ShellResult {
	return msbtest.NewTestResult(true, 0, body+"\n"+strconv.Itoa(status), "", nil)
}

// worktreeOKResult builds a successful 200 worktree curl result.
func worktreeOKResult(body string) msb.ShellResult {
	return worktreeHTTPResult(http.StatusOK, body)
}

func requestWithResult(t *testing.T, result msb.ShellResult) (string, error) {
	t.Helper()
	sb := &sequencedResolveSandbox{results: []msb.ShellResult{result}}
	body, err := requestWorktreeDaemon(
		context.Background(), sb, &recordingWorktreeAgent{}, "create",
	)
	return string(body), err
}

func TestRequestWorktreeDaemonReturnsTheBodyOfASuccess(t *testing.T) {
	for name, tc := range map[string]struct {
		result msb.ShellResult
		want   string
	}{
		"200":       {worktreeHTTPResult(http.StatusOK, `[]`), `[]`},
		"299":       {worktreeHTTPResult(299, `[]`), `[]`},
		"multiline": {worktreeHTTPResult(http.StatusOK, "{\n  \"a\": 1\n}"), "{\n  \"a\": 1\n}"},
		"trailing":  {worktreeHTTPResult(http.StatusOK, "[]\n"), "[]\n"},
		"no newline": {
			worktreeHTTPResult(http.StatusOK, `{"message":"ok"}`),
			`{"message":"ok"}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			body, err := requestWithResult(t, tc.result)
			if err != nil || body != tc.want {
				t.Errorf("body = %q, error = %v; want %q", body, err, tc.want)
			}
		})
	}
}

// TestRequestWorktreeDaemonReportsARejection pins what the user sees of a
// rejected request: the daemon's message on one printable line, or the status
// alone when the body carries no usable message.
func TestRequestWorktreeDaemonReportsARejection(t *testing.T) {
	message := func(text string) string { return `{"message":"` + text + `"}` }
	padded := func(size int) string {
		return message("full") + strings.Repeat(" ", size-len(message("full")))
	}
	cases := []struct {
		name   string
		result msb.ShellResult
		want   string
	}{
		{
			"message",
			worktreeHTTPResult(http.StatusBadRequest, message("not a checkout")),
			"HTTP 400: not a checkout",
		},
		{"informational", worktreeHTTPResult(101, ""), "HTTP 101 Switching Protocols"},
		{
			"redirect",
			worktreeHTTPResult(300, message("elsewhere")),
			"HTTP 300: elsewhere",
		},
		{
			"several lines",
			worktreeHTTPResult(http.StatusBadRequest, message(`Preparing worktree\n\n  hook: failed\r\n`)),
			"HTTP 400: Preparing worktree; hook: failed",
		},
		{
			"terminal escapes",
			worktreeHTTPResult(http.StatusBadRequest, message(`\u001b[31mred\u202e`)),
			`HTTP 400: \x1b[31mred\u202e`,
		},
		{
			"longest message",
			worktreeHTTPResult(http.StatusBadRequest, message(strings.Repeat("é", 1000))),
			"HTTP 400: " + strings.Repeat("é", 1000),
		},
		{
			"overlong message",
			worktreeHTTPResult(http.StatusBadRequest, message("é"+strings.Repeat("b", 994)+"fatal!")),
			"HTTP 400: …" + strings.Repeat("b", 994) + "fatal!",
		},
		{"no body", worktreeHTTPResult(http.StatusBadRequest, ""), "HTTP 400 Bad Request"},
		{"not JSON", worktreeHTTPResult(502, "<html>"), "HTTP 502 Bad Gateway"},
		{
			"blank message",
			worktreeHTTPResult(http.StatusBadRequest, message(` \n`)),
			"HTTP 400 Bad Request",
		},
		{"unnamed status", worktreeHTTPResult(499, ""), "HTTP 499"},
		{
			"largest body",
			worktreeHTTPResult(http.StatusBadRequest, padded(64<<10)),
			"HTTP 400: full",
		},
		{
			"oversized body",
			worktreeHTTPResult(http.StatusBadRequest, padded(64<<10+1)),
			"HTTP 400 Bad Request",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := requestWithResult(t, tc.result)
			if _, rejected := errors.AsType[daemonRejectionError](err); !rejected {
				t.Fatalf("error = %v, want a daemonRejectionError", err)
			}
			if err.Error() != tc.want {
				t.Errorf("error = %q, want %q", err, tc.want)
			}
		})
	}
}

func TestRequestWorktreeDaemonRefusesOutputThatIsNoCompleteResponse(t *testing.T) {
	for name, raw := range map[string]string{
		"no status":        "[]",
		"short status":     "[]\n20",
		"nonnumeric":       "[]\nabc",
		"status below 100": "[]\n099",
	} {
		t.Run(name, func(t *testing.T) {
			result := msbtest.NewTestResult(true, 0, raw, "", nil)
			body, err := requestWithResult(t, result)
			if !errors.Is(err, errUnreadableResponse) || body != "" {
				t.Errorf("body = %q, error = %v; want %v", body, err, errUnreadableResponse)
			}
		})
	}
}

func TestRequestWorktreeDaemonReportsANonZeroCommand(t *testing.T) {
	for name, tc := range map[string]struct {
		stderr string
		want   string
	}{
		"with stderr": {
			stderr: "curl: (7) connection refused",
			want:   "exit 7: curl: (7) connection refused",
		},
		"empty stderr": {want: "exit 7"},
	} {
		t.Run(name, func(t *testing.T) {
			result := msbtest.NewTestResult(false, curlExitCannotConnect, "", tc.stderr, nil)
			_, err := requestWithResult(t, result)
			var commandErr worktreeCommandError
			if !errors.As(err, &commandErr) || commandErr.exitCode != curlExitCannotConnect {
				t.Fatalf("error = %v, want a worktreeCommandError with exit %d", err, curlExitCannotConnect)
			}
			if err.Error() != tc.want {
				t.Errorf("error = %q, want %q", err, tc.want)
			}
		})
	}
}
