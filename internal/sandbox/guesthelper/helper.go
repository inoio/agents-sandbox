// Package guesthelper builds and executes direct argv calls to the static
// agents-sandbox guest helper inside a sandbox VM.
package guesthelper

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
)

// Sentinel errors classify guest helper failures. Helper exit codes map as
// follows: 3 to ErrConnect, 4 to ErrTimeout, 5 to ErrHTTPStatus, 2 to ErrUsage
// (which also matches ErrFailed), and 1 or any unknown code to ErrFailed.
var (
	ErrConnect       = errors.New("guest helper connect failed")
	ErrTimeout       = errors.New("guest helper timed out")
	ErrHTTPStatus    = errors.New("guest helper rejected HTTP status")
	ErrFailed        = errors.New("guest helper failed")
	ErrUsage         = fmt.Errorf("%w: usage error", ErrFailed)
	ErrHelperMissing = errors.New("guest helper missing")
)

const (
	// legacyCurlBinary is the pre-upgrade image's HTTP client. Every runner
	// image built before the guest helper existed verified curl in its final
	// stage, so a retained VM whose helper is absent can still run requests
	// through curl.
	//
	// Deprecated: eligible for removal in 0.10.0 with the rest of the
	// pre-helper retained-image fallback.
	legacyCurlBinary        = "curl"
	helperNotFoundExitCode  = 127
	curlExitCouldNotResolve = 6
	curlExitCouldNotConnect = 7
	curlExitHTTPError       = 22
	curlExitTimeout         = 28
	curlStatusMarker        = "agents-sandbox-http-status:"
	// curlStatusWriteOut captures the final HTTP status on stderr alongside the
	// body on stdout. curlDo fails closed when the marker is absent, such as on
	// a curl older than 7.63 without the %{stderr} write-out destination.
	curlStatusWriteOut = "%{stderr}" + curlStatusMarker + "%{http_code}"
	curlMaxHeaderBytes = 10 << 20
)

// Do runs an HTTP request through the guest helper and returns its response
// body. Error text carries only the helper's sanitized stderr, never the URL,
// request headers, or request body.
func Do(ctx context.Context, sb msb.Sandbox, req guest.HTTPRequest) ([]byte, error) {
	result, err := sb.Exec(ctx, guest.HelperPath, HTTPArgs(req), msb.ExecRequest{StdinBytes: req.Body})
	if err != nil {
		if guestHelperMissing(ctx, sb) {
			return curlDo(ctx, sb, req)
		}
		return nil, err
	}
	if result == nil {
		return nil, fmt.Errorf("%w (no result)", ErrFailed)
	}
	if result.ExitCode() == helperNotFoundExitCode && guestHelperMissing(ctx, sb) {
		return curlDo(ctx, sb, req)
	}
	if exitCode := result.ExitCode(); exitCode != guest.ExitOK {
		return nil, helperExitError(exitCode, result.Stderr())
	}
	return result.StdoutBytes(), nil
}

// OpenStream starts an SSE GET through the guest helper and returns the live
// stream handle.
func OpenStream(ctx context.Context, sb msb.Sandbox, req guest.HTTPRequest) (msb.StreamHandle, error) {
	handle, err := sb.ExecStream(ctx, guest.HelperPath, buildSSEArgs(req), msb.ExecRequest{})
	if err != nil {
		if guestHelperMissing(ctx, sb) {
			return curlOpenStream(ctx, sb, req)
		}
		return nil, err
	}
	return &fallbackStreamHandle{sandbox: sb, request: req, helper: handle, stream: nil}, nil
}

// guestHelperMissing reports whether the sandbox's image predates the guest
// helper. The helper binary's absence is checked through the sandbox filesystem
// only after the helper itself fails to start, so current images pay no extra
// round trip and an availability-check failure never masks the original error.
func guestHelperMissing(ctx context.Context, sb msb.SandboxExecutor) bool {
	exists, err := sb.FS().Exists(ctx, guest.HelperPath)
	return err == nil && !exists
}

// fallbackStreamHandle reads from the guest helper stream and, when the helper
// cannot start because the VM keeps a pre-upgrade image, reopens the same SSE
// request through curl. The swap happens on the first Recv because some runtimes
// report a missing command asynchronously as an ExecEventFailed event while
// others report a nonzero exit (such as 127) without starting it.
type fallbackStreamHandle struct {
	sandbox msb.Sandbox
	request guest.HTTPRequest
	helper  msb.StreamHandle
	stream  msb.StreamHandle
}

func (h *fallbackStreamHandle) Recv(ctx context.Context) (msb.StreamEvent, error) {
	if h.stream != nil {
		return h.stream.Recv(ctx)
	}
	if h.helper == nil {
		return msb.StreamEvent{}, errors.New("stream closed")
	}
	event, err := h.helper.Recv(ctx)
	if err != nil || !streamStartFailed(event) || !guestHelperMissing(ctx, h.sandbox) {
		return event, err
	}
	_ = h.helper.Close()
	h.helper = nil
	stream, openErr := curlOpenStream(ctx, h.sandbox, h.request)
	if openErr != nil {
		return msb.StreamEvent{}, openErr
	}
	h.stream = stream
	return h.stream.Recv(ctx)
}

func streamStartFailed(event msb.StreamEvent) bool {
	if event.Kind == msb.StreamEventFailed {
		return true
	}
	return event.Kind == msb.StreamEventExited && event.ExitCode != 0
}

func (h *fallbackStreamHandle) Close() error {
	if h.stream != nil {
		return h.stream.Close()
	}
	if h.helper != nil {
		return h.helper.Close()
	}
	return nil
}

func curlOpenStream(ctx context.Context, sb msb.Sandbox, req guest.HTTPRequest) (msb.StreamHandle, error) {
	stream, err := sb.ExecStream(ctx, legacyCurlBinary, curlSSEArgs(req), msb.ExecRequest{})
	if err != nil {
		return nil, err
	}
	return &curlStreamHandle{stream: stream, header: nil, headerRead: false, terminalErr: nil}, nil
}

// curlStreamHandle strips the HTTP response header curl emits with --include
// and rejects any non-2xx status before forwarding a body, matching the guest
// helper's sse verb.
type curlStreamHandle struct {
	stream      msb.StreamHandle
	header      []byte
	headerRead  bool
	terminalErr error
}

func (h *curlStreamHandle) Recv(ctx context.Context) (msb.StreamEvent, error) {
	for {
		if h.terminalErr != nil {
			return msb.StreamEvent{}, h.terminalErr
		}
		event, err := h.stream.Recv(ctx)
		if err != nil {
			return event, err
		}
		if event.Kind != msb.StreamEventStdout || h.headerRead {
			return event, nil
		}
		body, done, headerErr := h.feedHeaderData(event.Data)
		if headerErr != nil {
			h.terminalErr = headerErr
			return msb.StreamEvent{}, headerErr
		}
		if !done {
			continue
		}
		if len(body) > 0 {
			return msb.StreamEvent{Kind: msb.StreamEventStdout, Data: append([]byte(nil), body...)}, nil
		}
	}
}

// feedHeaderData consumes complete header blocks from h.header plus data until
// the final response status is known, discarding interim 1xx blocks. Only the
// unconsumed header bytes are capped; once the final header is found, the rest
// of data is body and is never subject to the header cap.
func (h *curlStreamHandle) feedHeaderData(data []byte) ([]byte, bool, error) {
	for {
		headerBlock, rest, found, tooLarge := splitHeader(h.header, data)
		if tooLarge {
			h.header = nil
			return nil, false, fmt.Errorf(
				"%w (curl response headers exceed %d bytes)",
				ErrFailed,
				curlMaxHeaderBytes,
			)
		}
		if !found {
			h.header = append(h.header, data...)
			return nil, false, nil
		}
		h.header = nil
		status, ok := curlResponseStatus(headerBlock)
		if !ok {
			return nil, false, fmt.Errorf("%w (curl response missing status line)", ErrHTTPStatus)
		}
		// 101 Switching Protocols ends the HTTP exchange; it is not an interim
		// block followed by a final response.
		if status >= http.StatusContinue && status < http.StatusOK &&
			status != http.StatusSwitchingProtocols {
			data = rest
			if len(data) == 0 {
				return nil, false, nil
			}
			continue
		}
		h.headerRead = true
		if status < http.StatusOK || status >= http.StatusMultipleChoices {
			return nil, false, fmt.Errorf("%w (curl HTTP status %d)", ErrHTTPStatus, status)
		}
		return rest, true, nil
	}
}

// splitHeader finds the next HTTP header terminator in prefix+data without
// joining a body suffix to the header buffer. It returns the header block,
// the body remainder, and whether the terminator was found. tooLarge is set
// only when the terminator cannot be reached within curlMaxHeaderBytes.
func splitHeader(prefix, data []byte) ([]byte, []byte, bool, bool) {
	const headerEnd = "\r\n\r\n"
	if len(prefix) > 0 && len(data) > 0 {
		tailLen := min(len(prefix), len(headerEnd)-1)
		headLen := min(len(data), len(headerEnd)-1)
		boundary := make([]byte, 0, tailLen+headLen)
		boundary = append(boundary, prefix[len(prefix)-tailLen:]...)
		boundary = append(boundary, data[:headLen]...)
		if pos := bytes.Index(boundary, []byte(headerEnd)); pos >= 0 {
			bytesInPrefix := tailLen - pos
			headerLen := len(prefix) - bytesInPrefix
			if headerLen > curlMaxHeaderBytes {
				return nil, nil, false, true
			}
			block := append([]byte(nil), prefix[:headerLen]...)
			return block, data[len(headerEnd)-bytesInPrefix:], true, false
		}
	}
	if index := bytes.Index(data, []byte(headerEnd)); index >= 0 {
		if len(prefix)+index > curlMaxHeaderBytes {
			return nil, nil, false, true
		}
		block := make([]byte, 0, len(prefix)+index)
		block = append(block, prefix...)
		block = append(block, data[:index]...)
		return block, data[index+len(headerEnd):], true, false
	}
	if len(prefix)+len(data) > curlMaxHeaderBytes {
		return nil, nil, false, true
	}
	return nil, nil, false, false
}

func (h *curlStreamHandle) Close() error { return h.stream.Close() }

func curlResponseStatus(headerBlock []byte) (int, bool) {
	statusLine, _, _ := bytes.Cut(headerBlock, []byte("\r\n"))
	fields := strings.Fields(string(statusLine))
	if len(fields) < 2 || !strings.HasPrefix(fields[0], "HTTP/") {
		return 0, false
	}
	status, err := strconv.Atoi(fields[1])
	if err != nil {
		return 0, false
	}
	return status, true
}

func curlDo(ctx context.Context, sb msb.Sandbox, req guest.HTTPRequest) ([]byte, error) {
	if req.JSONArrayCount {
		return nil, fmt.Errorf("%w (JSON array count requires the guest helper)", ErrFailed)
	}
	result, err := sb.Exec(ctx, legacyCurlBinary, curlHTTPArgs(req), msb.ExecRequest{StdinBytes: req.Body})
	if err != nil {
		return nil, err
	}
	if exitCode := result.ExitCode(); exitCode != 0 {
		return nil, curlExitError(exitCode)
	}
	if req.FailOnStatus {
		status, ok := curlHTTPStatus(result.Stderr())
		if !ok {
			return nil, fmt.Errorf("%w (curl response status unavailable)", ErrFailed)
		}
		if status < http.StatusOK || status >= http.StatusMultipleChoices {
			return nil, fmt.Errorf("%w (curl HTTP status %d)", ErrHTTPStatus, status)
		}
	}
	return result.StdoutBytes(), nil
}

func curlHTTPStatus(stderr string) (int, bool) {
	_, rest, found := strings.CutLast(stderr, curlStatusMarker)
	if !found {
		return 0, false
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return 0, false
	}
	status, err := strconv.Atoi(fields[0])
	if err != nil {
		return 0, false
	}
	return status, true
}

// HTTPArgs returns the direct helper argv for req, starting with the http verb
// and ending with the request URL. It never quotes or shells the arguments.
func HTTPArgs(req guest.HTTPRequest) []string {
	args := []string{"http"}
	if req.Method != "" {
		args = append(args, "--method", req.Method)
	}
	if req.UnixSocket != "" {
		args = append(args, "--unix-socket", req.UnixSocket)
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
	if req.JSONArrayCount {
		args = append(args, "--json-array-count")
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

// curlHTTPArgs mirrors the helper's http verb with direct curl argv. --raw pairs
// with --include so a chunked response keeps its framing matching its headers
// for the host's single HTTP decode, as the pre-helper opener required.
func curlHTTPArgs(req guest.HTTPRequest) []string {
	method := req.Method
	if method == "" {
		method = http.MethodGet
	}
	args := []string{"--silent", "--globoff", "--noproxy", "*", "--request", method}
	if req.UnixSocket != "" {
		args = append(args, "--unix-socket", req.UnixSocket)
	}
	args = appendHeaderArgs(args, req.Header)
	if req.Timeout > 0 {
		args = append(args, "--max-time", formatCurlTimeout(req.Timeout.Seconds()))
	}
	if req.FailOnStatus {
		args = append(args, "--fail", "--write-out", curlStatusWriteOut)
	}
	if req.Include {
		args = append(args, "--include", "--raw")
	}
	if req.Body != nil {
		args = append(args, "--data-binary", "@-")
	}
	return append(args, "--", req.URL)
}

// curlSSEArgs mirrors the helper's sse verb: GET only, unbuffered output, and
// --include so curlStreamHandle can reject any non-2xx response from its status
// line before forwarding a body.
func curlSSEArgs(req guest.HTTPRequest) []string {
	args := []string{"--silent", "--globoff", "--noproxy", "*", "--no-buffer", "--include"}
	args = appendHeaderArgs(args, req.Header)
	if req.Timeout > 0 {
		args = append(args, "--max-time", formatCurlTimeout(req.Timeout.Seconds()))
	}
	return append(args, "--", req.URL)
}

func formatCurlTimeout(seconds float64) string {
	return strconv.FormatFloat(seconds, 'f', -1, 64)
}

func appendHeaderArgs(args []string, header http.Header) []string {
	for _, name := range sortedHeaderNames(header) {
		for _, value := range header[name] {
			args = append(args, "--header", name+": "+value)
		}
	}
	return args
}

func sortedHeaderNames(header http.Header) []string {
	names := make([]string, 0, len(header))
	for name := range header {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func helperExitError(exitCode int, stderr string) error {
	sentinel := sentinelForExitCode(exitCode)
	reason := strings.TrimSpace(stderr)
	if reason == "" {
		return fmt.Errorf("%w (exit code %d)", sentinel, exitCode)
	}
	return fmt.Errorf("%w (exit code %d): %s", sentinel, exitCode, reason)
}

func curlExitError(exitCode int) error {
	return fmt.Errorf("%w (curl exit code %d)", sentinelForCurlExitCode(exitCode), exitCode)
}

func sentinelForExitCode(exitCode int) error {
	switch exitCode {
	case guest.ExitConnect:
		return ErrConnect
	case guest.ExitTimeout:
		return ErrTimeout
	case guest.ExitHTTPStatus:
		return ErrHTTPStatus
	case guest.ExitUsage:
		return ErrUsage
	default:
		return ErrFailed
	}
}

func sentinelForCurlExitCode(exitCode int) error {
	switch exitCode {
	case curlExitCouldNotResolve, curlExitCouldNotConnect:
		return ErrConnect
	case curlExitTimeout:
		return ErrTimeout
	case curlExitHTTPError:
		return ErrHTTPStatus
	default:
		return ErrFailed
	}
}
