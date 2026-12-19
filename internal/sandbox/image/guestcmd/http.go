package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"
)

var errInvalidRequest = errors.New("invalid request")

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
	bodyStdin := flags.Bool("body-stdin", false, "read request body from stdin")
	failOnStatus := flags.Bool("fail-on-status", false, "treat non-2xx response status as failure")
	var headerValues headerValueList
	flags.Var(&headerValues, "header", "request header (repeatable)")

	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitUsage
		}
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
	if err = validateRequestURL(target); err != nil {
		return invalidHTTPRequest(stderr)
	}
	if *timeout < 0 {
		return invalidHTTPRequest(stderr)
	}
	if !validToken(*method) {
		return invalidHTTPRequest(stderr)
	}

	var bodyReader io.Reader
	if *bodyStdin {
		body, readErr := io.ReadAll(stdin)
		if readErr != nil {
			_, _ = fmt.Fprintln(stderr, "request failed")
			return exitFailure
		}
		bodyReader = bytes.NewReader(body)
	}

	ctx, cancel := requestContext(*timeout)
	defer cancel()

	request, err := http.NewRequestWithContext(ctx, *method, target, bodyReader)
	if err != nil {
		return invalidHTTPRequest(stderr)
	}
	for name, values := range headers {
		for _, value := range values {
			request.Header.Add(name, value)
		}
	}

	response, err := newHTTPClient().Do(request)
	if err != nil {
		return reportRequestError(stderr, err)
	}
	defer func() { _ = response.Body.Close() }()

	if *failOnStatus && (response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices) {
		_, _ = fmt.Fprintf(stderr, "HTTP status %d\n", response.StatusCode)
		return exitHTTPStatus
	}
	if err := copyResponseBody(stdout, response.Body); err != nil {
		return reportRequestError(stderr, err)
	}
	return exitOK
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

func validateRequestURL(rawURL string) error {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return errInvalidRequest
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
	default:
		return errInvalidRequest
	}
	if parsed.Host == "" {
		return errInvalidRequest
	}
	return nil
}

func requestContext(timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		return context.Background(), func() {}
	}
	return context.WithTimeout(context.Background(), timeout)
}

func newHTTPClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy:              nil,
			DisableCompression: true,
		},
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
	if opErr, ok := errors.AsType[*net.OpError](err); ok && opErr.Op == "dial" {
		return true
	}
	if _, ok := errors.AsType[tls.RecordHeaderError](err); ok {
		return true
	}
	_, ok := errors.AsType[*tls.CertificateVerificationError](err)
	return ok
}
