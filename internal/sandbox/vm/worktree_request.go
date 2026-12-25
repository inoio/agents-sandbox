package vm

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/guesthelper"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/termio"
)

const (
	// maxRejectionBodyBytes bounds the body read for a rejection's reason.
	maxRejectionBodyBytes = 64 << 10
	// maxRejectionReasonRunes bounds the reason shown to the user.
	maxRejectionReasonRunes = 1000
)

// errUnreadableResponse reports helper output that is no complete HTTP response.
// It leaves out the parser's error, which can quote the response unescaped.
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

// requestWorktreeDaemon runs one of provider's requests and returns the response
// body, or a daemonRejectionError carrying the daemon's reason for a non-2xx status.
func requestWorktreeDaemon(
	ctx context.Context, sb msb.Sandbox, provider agent.WorktreeProvider, request guest.HTTPRequest,
) ([]byte, error) {
	raw, err := guesthelper.Do(ctx, sb, request)
	if err != nil {
		return nil, err
	}
	response, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(raw)), nil)
	if err != nil {
		return nil, errUnreadableResponse
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, daemonRejectionError{
			status: response.StatusCode,
			reason: rejectionReason(provider, response.Body),
		}
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, errUnreadableResponse
	}
	return body, nil
}

// rejectionReason returns the daemon's message from a rejection's body, or ""
// when the body is unreadable, oversized, or carries none.
func rejectionReason(provider agent.WorktreeProvider, body io.Reader) string {
	// gomutants:disable-next-line INTEGER_INCREMENT reason="any byte beyond the bound makes the body oversized"
	content, err := io.ReadAll(io.LimitReader(body, maxRejectionBodyBytes+1))
	if err != nil || len(content) > maxRejectionBodyBytes {
		return ""
	}
	return printableReason(provider.WorktreeParseError(string(content)))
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
