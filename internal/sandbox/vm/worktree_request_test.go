package vm

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/sandbox/guesthelper/guesthelpertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
)

func requestWithResult(t *testing.T, result msb.ShellResult) (string, error) {
	t.Helper()
	sb := &sequencedResolveSandbox{results: []msb.ShellResult{result}}
	body, err := requestWorktreeDaemon(
		context.Background(), sb, &recordingWorktreeAgent{}, recordingCreateRequest,
	)
	return string(body), err
}

func rawResponse(raw string) msb.ShellResult {
	return msbtest.NewTestResult(true, 0, raw, "", nil)
}

func TestRequestWorktreeDaemonReturnsTheBodyOfASuccess(t *testing.T) {
	for name, result := range map[string]msb.ShellResult{
		"200": guesthelpertest.IncludedResponse(http.StatusOK, `[]`),
		"299": guesthelpertest.IncludedResponse(299, `[]`),
		"chunked": rawResponse(
			"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n2\r\n[]\r\n0\r\n\r\n"),
	} {
		t.Run(name, func(t *testing.T) {
			body, err := requestWithResult(t, result)
			if err != nil || body != `[]` {
				t.Errorf("body = %q, error = %v; want []", body, err)
			}
		})
	}
}

// TestRequestWorktreeDaemonReportsARejection pins what the user sees of a
// rejected request: the daemon's message on one printable line, or the status
// alone when the body carries no usable message.
func TestRequestWorktreeDaemonReportsARejection(t *testing.T) {
	message := func(text string) string { return `{"message":"` + text + `"}` }
	padded := func(size int) string { return message("full") + strings.Repeat(" ", size-len(message("full"))) }
	cases := []struct {
		name   string
		result msb.ShellResult
		want   string
	}{
		{"message", guesthelpertest.IncludedResponse(400, message("not a checkout")), "HTTP 400: not a checkout"},
		{"informational", rawResponse("HTTP/1.1 101 Switching Protocols\r\n\r\n"), "HTTP 101 Switching Protocols"},
		{"redirect", guesthelpertest.IncludedResponse(300, message("elsewhere")), "HTTP 300: elsewhere"},
		{
			"several lines",
			guesthelpertest.IncludedResponse(400, message(`Preparing worktree\n\n  hook: failed\r\n`)),
			"HTTP 400: Preparing worktree; hook: failed",
		},
		{
			"terminal escapes",
			guesthelpertest.IncludedResponse(400, message(`\u001b[31mred\u202e`)),
			`HTTP 400: \x1b[31mred\u202e`,
		},
		{
			"longest message",
			guesthelpertest.IncludedResponse(400, message(strings.Repeat("é", 1000))),
			"HTTP 400: " + strings.Repeat("é", 1000),
		},
		{
			"overlong message",
			guesthelpertest.IncludedResponse(400, message("é"+strings.Repeat("b", 994)+"fatal!")),
			"HTTP 400: …" + strings.Repeat("b", 994) + "fatal!",
		},
		{"no body", guesthelpertest.IncludedResponse(400, ""), "HTTP 400 Bad Request"},
		{"not JSON", guesthelpertest.IncludedResponse(502, "<html>"), "HTTP 502 Bad Gateway"},
		{"blank message", guesthelpertest.IncludedResponse(400, message(` \n`)), "HTTP 400 Bad Request"},
		{"unnamed status", guesthelpertest.IncludedResponse(499, ""), "HTTP 499"},
		{"largest body", guesthelpertest.IncludedResponse(400, padded(64<<10)), "HTTP 400: full"},
		{"oversized body", guesthelpertest.IncludedResponse(400, padded(64<<10+1)), "HTTP 400 Bad Request"},
		{
			"truncated body",
			rawResponse("HTTP/1.1 400 Bad Request\r\nContent-Length: 99\r\n\r\n" + message("cut")),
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
		"not HTTP":       "[]",
		"truncated body": "HTTP/1.1 200 OK\r\nContent-Length: 9\r\n\r\n[]",
	} {
		t.Run(name, func(t *testing.T) {
			body, err := requestWithResult(t, rawResponse(raw))
			if !errors.Is(err, errUnreadableResponse) || body != "" {
				t.Errorf("body = %q, error = %v; want %v", body, err, errUnreadableResponse)
			}
		})
	}
}
