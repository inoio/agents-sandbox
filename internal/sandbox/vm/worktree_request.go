package vm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/termio"
)

const (
	// maxRejectionBodyBytes bounds the body read for a rejection's reason.
	maxRejectionBodyBytes = 64 << 10
	// maxRejectionReasonRunes bounds the reason shown to the user.
	maxRejectionReasonRunes = 1000

	// curlExitCannotConnect is curl's exit code for a failed connection, before
	// any request is sent.
	curlExitCannotConnect = 7
	// curlExitHTTPError is curl's exit code for an HTTP error status when -f is
	// in effect.
	curlExitHTTPError = 22
	// curlExitTimeout is curl's exit code for a timed-out request.
	curlExitTimeout = 28
)

// errUnreadableResponse reports command output that carries no complete HTTP
// status trailer. It leaves out parser detail, which can quote the response
// unescaped.
var errUnreadableResponse = errors.New("unreadable HTTP response from the daemon")

// daemonRejectionError is a request the daemon answered with a non-2xx status.
type daemonRejectionError struct {
	status int
	// reason is the daemon's own message, safe to print, or empty.
	reason string
}

func (r daemonRejectionError) Error() string {
	if r.reason == "" {
		return strings.TrimSpace(fmt.Sprintf("HTTP %d %s", r.status, http.StatusText(r.status)))
	}
	return fmt.Sprintf("HTTP %d: %s", r.status, r.reason)
}

// worktreeCommandError is a worktree curl command that exited non-zero.
type worktreeCommandError struct {
	exitCode int
	stderr   string
}

func (e worktreeCommandError) Error() string {
	stderr := strings.TrimSpace(e.stderr)
	if stderr == "" {
		return fmt.Sprintf("exit %d", e.exitCode)
	}
	return fmt.Sprintf("exit %d: %s", e.exitCode, stderr)
}

// requestWorktreeDaemon runs one of provider's commands and returns the response
// body, or a daemonRejectionError carrying the daemon's reason for a non-2xx status.
func requestWorktreeDaemon(
	ctx context.Context, sb msb.Sandbox, provider agent.WorktreeProvider, command string,
) ([]byte, error) {
	out, err := sb.Shell(ctx, command, msb.ExecRequest{})
	if err != nil {
		return nil, err
	}
	if !out.Success() {
		return nil, worktreeCommandError{exitCode: out.ExitCode(), stderr: out.Stderr()}
	}
	body, status, ok := splitWorktreeResponse(out.Stdout())
	if !ok {
		return nil, errUnreadableResponse
	}
	if status < http.StatusOK || status >= http.StatusMultipleChoices {
		return nil, daemonRejectionError{
			status: status,
			reason: rejectionReason(provider, body),
		}
	}
	return []byte(body), nil
}

// splitWorktreeResponse separates the response body from the HTTP status code
// curl writes out after it on its own line.
func splitWorktreeResponse(stdout string) (string, int, bool) {
	body, code, found := strings.CutLast(stdout, "\n")
	if !found || len(code) != 3 {
		return "", 0, false
	}
	status, err := strconv.Atoi(code)
	if err != nil || status < 100 {
		return "", 0, false
	}
	return body, status, true
}

// rejectionReason returns the daemon's message from a rejection's body, or ""
// when the body is oversized or carries none.
func rejectionReason(provider agent.WorktreeProvider, body string) string {
	if len(body) > maxRejectionBodyBytes {
		return ""
	}
	return printableReason(provider.WorktreeParseError(body))
}

// printableReason makes the daemon's untrusted message safe to print on one
// line. An overlong message keeps its end, because git names the fatal error
// last.
func printableReason(message string) string {
	var lines []string
	for line := range strings.Lines(message) {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	reason := []rune(strings.Join(lines, "; "))
	if overlong := len(reason) - maxRejectionReasonRunes; overlong > 0 {
		return "…" + termio.EscapeControl(string(reason[overlong:]))
	}
	return termio.EscapeControl(string(reason))
}
