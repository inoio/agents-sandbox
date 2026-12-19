// Package guesthelper builds and executes direct argv calls to the static
// agents-sandbox guest helper inside a sandbox VM.
package guesthelper

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
)

// Sentinel errors classify guest helper failures. Helper exit codes map as
// follows: 3 to ErrConnect, 4 to ErrTimeout, 5 to ErrHTTPStatus, and 1, 2, or
// any unknown code to ErrFailed.
var (
	ErrConnect    = errors.New("guest helper connect failed")
	ErrTimeout    = errors.New("guest helper timed out")
	ErrHTTPStatus = errors.New("guest helper rejected HTTP status")
	ErrFailed     = errors.New("guest helper failed")
)

// Do runs an HTTP request through the guest helper and returns its response
// body. Error text carries only the helper's sanitized stderr, never the URL,
// request headers, or request body.
func Do(ctx context.Context, sb msb.Sandbox, req guest.HTTPRequest) ([]byte, error) {
	result, err := sb.Exec(ctx, guest.HelperPath, HTTPArgs(req), msb.ExecRequest{StdinBytes: req.Body})
	if err != nil {
		return nil, err
	}
	if exitCode := result.ExitCode(); exitCode != guest.ExitOK {
		return nil, helperExitError(exitCode, result.Stderr())
	}
	return result.StdoutBytes(), nil
}

// OpenStream starts an SSE GET through the guest helper and returns the live
// stream handle.
func OpenStream(ctx context.Context, sb msb.Sandbox, req guest.HTTPRequest) (msb.StreamHandle, error) {
	return sb.ExecStream(ctx, guest.HelperPath, buildSSEArgs(req), msb.ExecRequest{})
}

// HTTPArgs returns the direct helper argv for req, starting with the http verb
// and ending with the request URL. It never quotes or shells the arguments.
func HTTPArgs(req guest.HTTPRequest) []string {
	args := []string{"http"}
	if req.Method != "" {
		args = append(args, "--method", req.Method)
	}
	args = appendHeaderArgs(args, req.Header)
	if req.Timeout > 0 {
		args = append(args, "--timeout", req.Timeout.String())
	}
	if req.FailOnStatus {
		args = append(args, "--fail-on-status")
	}
	if req.Include {
		args = append(args, "--include")
	}
	if req.Body != nil {
		args = append(args, "--body-stdin")
	}
	return append(args, req.URL)
}

func buildSSEArgs(req guest.HTTPRequest) []string {
	args := []string{"sse"}
	args = appendHeaderArgs(args, req.Header)
	if req.Timeout > 0 {
		args = append(args, "--timeout", req.Timeout.String())
	}
	return append(args, req.URL)
}

func appendHeaderArgs(args []string, header http.Header) []string {
	names := make([]string, 0, len(header))
	for name := range header {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		for _, value := range header[name] {
			args = append(args, "--header", name+": "+value)
		}
	}
	return args
}

func helperExitError(exitCode int, stderr string) error {
	sentinel := sentinelForExitCode(exitCode)
	reason := strings.TrimSpace(stderr)
	if reason == "" {
		return fmt.Errorf("%w (exit code %d)", sentinel, exitCode)
	}
	return fmt.Errorf("%w (exit code %d): %s", sentinel, exitCode, reason)
}

func sentinelForExitCode(exitCode int) error {
	switch exitCode {
	case guest.ExitConnect:
		return ErrConnect
	case guest.ExitTimeout:
		return ErrTimeout
	case guest.ExitHTTPStatus:
		return ErrHTTPStatus
	default:
		return ErrFailed
	}
}
