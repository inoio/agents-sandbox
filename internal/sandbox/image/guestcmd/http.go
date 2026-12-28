package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var errInvalidRequest = errors.New("invalid request")

var errInvalidJSONArray = errors.New("invalid JSON array response")

type headerValueList []string

func (h *headerValueList) String() string {
	return ""
}

func (h *headerValueList) Set(value string) error {
	*h = append(*h, value)
	return nil
}

func runHTTP(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("http", flag.ContinueOnError)
	flags.SetOutput(stderr)

	method := flags.String("method", http.MethodGet, "HTTP method")
	timeout := flags.Duration("timeout", 0, "request timeout")
	unixSocket := flags.String("unix-socket", "", "connect over this Unix socket instead of TCP")
	bodyStdin := flags.Bool("body-stdin", false, "read request body from stdin")
	failOnStatus := flags.Bool("fail-on-status", false, "treat non-2xx response status as failure")
	include := flags.Bool("include", false, "write complete HTTP/1.1 response")
	jsonArrayCount := flags.Bool(
		"json-array-count",
		false,
		"write only the number of elements in a JSON array response",
	)
	var headerValues headerValueList
	flags.Var(&headerValues, "header", "request header (repeatable)")

	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitUsage
		}
		return invalidHTTPRequest(stderr)
	}
	if *include && *jsonArrayCount {
		return invalidHTTPRequest(stderr)
	}

	headers, err := buildRequestHeaders(headerValues)
	if err != nil {
		return invalidHTTPRequest(stderr)
	}
	if flags.NArg() != 1 {
		return invalidHTTPRequest(stderr)
	}
	target := flags.Arg(0)
	if *timeout < 0 {
		return invalidHTTPRequest(stderr)
	}

	request, err := newGuestRequest(context.Background(), *method, target, headers, nil)
	if err != nil {
		return invalidHTTPRequest(stderr)
	}

	if *bodyStdin {
		body, readErr := io.ReadAll(stdin)
		if readErr != nil {
			_, _ = fmt.Fprintln(stderr, "request failed")
			return exitFailure
		}
		setGuestRequestBody(request, body)
	}

	ctx, cancel := requestContext(*timeout)
	defer cancel()

	response, err := newHTTPClient(*unixSocket).Do(request.WithContext(ctx))
	if err != nil {
		return reportRequestError(stderr, err)
	}
	defer func() { _ = response.Body.Close() }()

	if *failOnStatus && isFailedStatus(response.StatusCode) {
		_, _ = fmt.Fprintf(stderr, "HTTP status %d\n", response.StatusCode)
		return exitHTTPStatus
	}
	if *jsonArrayCount {
		return writeJSONArrayCountResponse(stdout, stderr, response.Body)
	}
	if err := writeHTTPResponse(stdout, *method, *include, response); err != nil {
		return reportRequestError(stderr, err)
	}
	return exitOK
}

func writeJSONArrayCountResponse(stdout, stderr io.Writer, body io.Reader) int {
	if err := writeJSONArrayCount(stdout, body); err != nil {
		if errors.Is(err, errInvalidJSONArray) {
			_, _ = fmt.Fprintln(stderr, errInvalidJSONArray)
			return exitFailure
		}
		return reportRequestError(stderr, err)
	}
	return exitOK
}

// writeJSONArrayCount decodes a JSON array response and writes only its element
// count, so sensitive array elements never leave the guest.
func writeJSONArrayCount(destination io.Writer, source io.Reader) error {
	body, err := io.ReadAll(source)
	if err != nil {
		return err
	}
	trimmed := bytes.TrimSpace(body)
	if !bytes.HasPrefix(trimmed, []byte("[")) {
		return errInvalidJSONArray
	}
	var elements []json.RawMessage
	if err := json.Unmarshal(trimmed, &elements); err != nil {
		return errInvalidJSONArray
	}
	return writeResponseString(destination, strconv.Itoa(len(elements))+"\n")
}

func writeHTTPResponse(destination io.Writer, method string, include bool, response *http.Response) error {
	if include {
		return writeIncludedResponse(destination, method, response)
	}
	return copyResponseBody(destination, response.Body)
}

func writeIncludedResponse(destination io.Writer, method string, response *http.Response) error {
	hasBody := responseHasBody(method, response.StatusCode)
	var noBodyLength int64
	var emitNoBodyLength bool
	if !hasBody {
		noBodyLength, emitNoBodyLength = noBodyContentLength(response)
	}
	omitHeaderContentLength := hasBody || emitNoBodyLength || response.StatusCode == http.StatusNoContent

	statusLine := "HTTP/1.1 " + strconv.Itoa(response.StatusCode) + " " + responseStatusText(response) + "\r\n"
	if err := writeResponseString(destination, statusLine); err != nil {
		return err
	}
	if err := writeResponseHeaders(destination, response.Header, omitHeaderContentLength); err != nil {
		return err
	}
	if !hasBody {
		if emitNoBodyLength {
			if err := writeResponseString(
				destination,
				"Content-Length: "+strconv.FormatInt(noBodyLength, 10)+"\r\n",
			); err != nil {
				return err
			}
		}
		return writeResponseString(destination, "\r\n")
	}
	if response.ContentLength >= 0 {
		if err := writeResponseString(
			destination,
			"Content-Length: "+strconv.FormatInt(response.ContentLength, 10)+"\r\n\r\n",
		); err != nil {
			return err
		}
		return copyResponseBody(destination, response.Body)
	}
	if err := writeResponseString(destination, "Transfer-Encoding: chunked\r\n\r\n"); err != nil {
		return err
	}
	return copyChunkedResponseBody(destination, response.Body)
}

func isFailedStatus(statusCode int) bool {
	return statusCode < http.StatusOK || statusCode >= http.StatusMultipleChoices
}

func responseStatusText(response *http.Response) string {
	text := response.Status
	if _, rest, found := strings.Cut(response.Status, " "); found {
		text = rest
	} else if response.Status == strconv.Itoa(response.StatusCode) {
		text = ""
	}
	if text == "" {
		return http.StatusText(response.StatusCode)
	}
	return text
}

func responseHasBody(method string, statusCode int) bool {
	if method == http.MethodHead || statusCode < http.StatusOK {
		return false
	}
	return statusCode != http.StatusNoContent && statusCode != http.StatusNotModified
}

func noBodyContentLength(response *http.Response) (int64, bool) {
	if response.StatusCode == http.StatusNoContent {
		return 0, false
	}
	// net/http normalizes ContentLength to 0 for 304 while retaining the header.
	if raw := response.Header.Get("Content-Length"); raw != "" {
		if parsed, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); err == nil && parsed >= 0 {
			return parsed, true
		}
	}
	if response.ContentLength >= 0 {
		return response.ContentLength, true
	}
	return 0, false
}

func writeResponseHeaders(destination io.Writer, headers http.Header, omitContentLength bool) error {
	var names []string
	for name := range headers {
		if isHopByHopResponseHeader(name) {
			continue
		}
		if omitContentLength && http.CanonicalHeaderKey(name) == "Content-Length" {
			continue
		}
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		for _, value := range headers[name] {
			if err := writeResponseString(destination, name+": "+value+"\r\n"); err != nil {
				return err
			}
		}
	}
	return nil
}

func isHopByHopResponseHeader(name string) bool {
	switch http.CanonicalHeaderKey(name) {
	case "Transfer-Encoding", "Connection", "Keep-Alive", "Proxy-Connection", "Trailer", "Upgrade":
		return true
	default:
		return false
	}
}

func copyChunkedResponseBody(destination io.Writer, source io.Reader) error {
	buffer := make([]byte, 32*1024)
	for {
		read, readErr := source.Read(buffer)
		if read > 0 {
			if err := writeResponseString(destination, strconv.FormatInt(int64(read), 16)+"\r\n"); err != nil {
				return err
			}
			if err := writeResponseBytes(destination, buffer[:read]); err != nil {
				return err
			}
			if err := writeResponseString(destination, "\r\n"); err != nil {
				return err
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return writeResponseString(destination, "0\r\n\r\n")
			}
			return readErr
		}
	}
}

func writeResponseString(destination io.Writer, value string) error {
	written, err := io.WriteString(destination, value)
	if err != nil {
		return err
	}
	if written != len(value) {
		return io.ErrShortWrite
	}
	return nil
}

func writeResponseBytes(destination io.Writer, value []byte) error {
	written, err := destination.Write(value)
	if err != nil {
		return err
	}
	if written != len(value) {
		return io.ErrShortWrite
	}
	return nil
}

func invalidHTTPRequest(stderr io.Writer) int {
	_, _ = fmt.Fprintln(stderr, "invalid request")
	return exitUsage
}

func buildRequestHeaders(headerValues headerValueList) (http.Header, error) {
	headers := make(http.Header, len(headerValues))
	for _, raw := range headerValues {
		name, value, ok := strings.Cut(raw, ":")
		if !ok {
			return nil, errInvalidRequest
		}
		if !validToken(name) {
			return nil, errInvalidRequest
		}
		if !validHeaderValue(value) {
			return nil, errInvalidRequest
		}
		value = strings.Trim(value, " \t")
		headers.Add(name, value)
	}
	return headers, nil
}

func validToken(value string) bool {
	if value == "" {
		return false
	}
	for i := range len(value) {
		if !isTokenChar(value[i]) {
			return false
		}
	}
	return true
}

func isTokenChar(char byte) bool {
	switch {
	case char >= 'a' && char <= 'z':
		return true
	case char >= 'A' && char <= 'Z':
		return true
	case char >= '0' && char <= '9':
		return true
	}
	switch char {
	case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
		return true
	default:
		return false
	}
}

func validHeaderValue(value string) bool {
	for i := range len(value) {
		char := value[i]
		if char == '\t' {
			continue
		}
		if char < 0x20 || char == 0x7f {
			return false
		}
	}
	return true
}

func requestContext(timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		return context.Background(), func() {}
	}
	return context.WithTimeout(context.Background(), timeout)
}

func setGuestRequestBody(request *http.Request, body []byte) {
	request.ContentLength = int64(len(body))
	if len(body) == 0 {
		request.Body = http.NoBody
		request.GetBody = func() (io.ReadCloser, error) { return http.NoBody, nil }
		return
	}
	request.Body = io.NopCloser(bytes.NewReader(body))
	request.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(body)), nil
	}
}

func newGuestRequest(
	ctx context.Context,
	method, target string,
	headers http.Header,
	body io.Reader,
) (*http.Request, error) {
	if method == "" {
		return nil, errInvalidRequest
	}
	request, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, errInvalidRequest
	}
	switch strings.ToLower(request.URL.Scheme) {
	case "http", "https":
	default:
		return nil, errInvalidRequest
	}
	if request.URL.Host == "" {
		return nil, errInvalidRequest
	}
	for name, values := range headers {
		for _, value := range values {
			request.Header.Add(name, value)
		}
	}
	return request, nil
}

func newHTTPClient(unixSocket string) *http.Client {
	transport := &http.Transport{
		Proxy:              nil,
		DisableCompression: true,
	}
	if unixSocket != "" {
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", unixSocket)
		}
	}
	return &http.Client{
		Transport: transport,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func copyResponseBody(destination io.Writer, source io.Reader) error {
	buffer := make([]byte, 32*1024)
	for {
		read, readErr := source.Read(buffer)
		if read > 0 {
			written, writeErr := destination.Write(buffer[:read])
			if writeErr != nil {
				return writeErr
			}
			if written != read {
				return io.ErrShortWrite
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			return readErr
		}
	}
}

func reportRequestError(stderr io.Writer, err error) int {
	code := classifyHTTPError(err)
	switch code {
	case exitTimeout:
		_, _ = fmt.Fprintln(stderr, "timed out")
	case exitConnect:
		_, _ = fmt.Fprintln(stderr, "could not connect")
	default:
		_, _ = fmt.Fprintln(stderr, "request failed")
	}
	return code
}

func classifyHTTPError(err error) int {
	if isTimeoutError(err) {
		return exitTimeout
	}
	if isConnectError(err) {
		return exitConnect
	}
	return exitFailure
}

func isTimeoutError(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func isConnectError(err error) bool {
	if errors.Is(err, syscall.ECONNREFUSED) {
		return true
	}
	if _, ok := errors.AsType[*net.DNSError](err); ok {
		return true
	}
	if opErr, ok := errors.AsType[*net.OpError](err); ok &&
		(opErr.Op == "dial" || opErr.Op == "remote error") {
		return true
	}
	if _, ok := errors.AsType[tls.RecordHeaderError](err); ok {
		return true
	}
	_, ok := errors.AsType[*tls.CertificateVerificationError](err)
	return ok
}
