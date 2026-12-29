package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
)

func runHTTPForTest(t *testing.T, stdin io.Reader, args ...string) (int, string, string) {
	t.Helper()
	if stdin == nil {
		stdin = strings.NewReader("")
	}
	var stdout, stderr bytes.Buffer
	code := runHTTP(args, stdin, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestHTTPDefaultPrintsBodyAndSendsMethodHeadersBody(t *testing.T) {
	type recordedRequest struct {
		method        string
		headers       http.Header
		body          string
		contentLength int64
	}
	recorded := make(chan recordedRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		recorded <- recordedRequest{
			method:        r.Method,
			headers:       r.Header.Clone(),
			body:          string(body),
			contentLength: r.ContentLength,
		}
		_, _ = w.Write([]byte("response body"))
	}))
	defer server.Close()

	code, stdout, stderr := runHTTPForTest(t, strings.NewReader("request body"),
		"--method", "POST",
		"--header", "X-Custom: one",
		"--header", "X-Custom: two",
		"--header", "Content-Type: text/plain",
		"--body-stdin",
		server.URL,
	)
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitOK, stderr)
	}
	if stderr != "" {
		t.Fatalf("stderr = %q, want empty", stderr)
	}
	if stdout != "response body" {
		t.Fatalf("stdout = %q, want %q", stdout, "response body")
	}

	got := <-recorded
	if got.method != http.MethodPost {
		t.Fatalf("method = %q, want %q", got.method, http.MethodPost)
	}
	if values := got.headers.Values("X-Custom"); len(values) != 2 || values[0] != "one" || values[1] != "two" {
		t.Fatalf("X-Custom headers = %q, want [one two]", values)
	}
	if got.headers.Get("Content-Type") != "text/plain" {
		t.Fatalf("Content-Type = %q, want text/plain", got.headers.Get("Content-Type"))
	}
	if got.body != "request body" {
		t.Fatalf("request body = %q, want %q", got.body, "request body")
	}
	if got.contentLength != int64(len("request body")) {
		t.Fatalf("ContentLength = %d, want %d", got.contentLength, len("request body"))
	}
}

func TestHTTPBodyStdinEmptySendsNoBody(t *testing.T) {
	type recordedRequest struct {
		body          string
		contentLength int64
	}
	recorded := make(chan recordedRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		recorded <- recordedRequest{body: string(body), contentLength: r.ContentLength}
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()

	code, stdout, stderr := runHTTPForTest(t, strings.NewReader(""),
		"--method", http.MethodPost,
		"--body-stdin",
		server.URL,
	)
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitOK, stderr)
	}
	if stdout != "ok" || stderr != "" {
		t.Fatalf("stdout = %q, stderr = %q, want ok and empty", stdout, stderr)
	}
	got := <-recorded
	if got.body != "" {
		t.Fatalf("request body = %q, want empty", got.body)
	}
	if got.contentLength != 0 {
		t.Fatalf("ContentLength = %d, want 0", got.contentLength)
	}
}

func TestHTTPDefaultIsGetWithoutBody(t *testing.T) {
	type recordedRequest struct {
		method string
		body   string
	}
	recorded := make(chan recordedRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		recorded <- recordedRequest{method: r.Method, body: string(body)}
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()

	code, stdout, stderr := runHTTPForTest(t, nil, server.URL)
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitOK, stderr)
	}
	if stdout != "ok" || stderr != "" {
		t.Fatalf("stdout = %q, stderr = %q, want ok and empty", stdout, stderr)
	}
	got := <-recorded
	if got.method != http.MethodGet || got.body != "" {
		t.Fatalf("method = %q, body = %q, want GET and empty body", got.method, got.body)
	}
}

func TestHTTPStatusNon2xxSucceedsWithoutFailFlag(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("not here"))
	}))
	defer server.Close()

	code, stdout, stderr := runHTTPForTest(t, nil, server.URL)
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitOK, stderr)
	}
	if stdout != "not here" {
		t.Fatalf("stdout = %q, want %q", stdout, "not here")
	}
	if stderr != "" {
		t.Fatalf("stderr = %q, want empty", stderr)
	}
}

func TestHTTPFailOnStatusBoundary(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		wantExit   int
		wantStdout string
		wantStderr string
	}{
		{name: "2xx passes", status: http.StatusOK, wantExit: exitOK, wantStdout: "body"},
		{
			name:       "3xx rejected",
			status:     http.StatusFound,
			wantExit:   exitHTTPStatus,
			wantStderr: "HTTP status 302",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte("body"))
			}))
			defer server.Close()

			code, stdout, stderr := runHTTPForTest(t, nil, "--fail-on-status", server.URL)
			if code != tt.wantExit {
				t.Fatalf("exit = %d, want %d; stderr = %q", code, tt.wantExit, stderr)
			}
			if stdout != tt.wantStdout {
				t.Fatalf("stdout = %q, want %q", stdout, tt.wantStdout)
			}
			if tt.wantStderr == "" {
				if stderr != "" {
					t.Fatalf("stderr = %q, want empty", stderr)
				}
			} else if !strings.Contains(stderr, tt.wantStderr) {
				t.Fatalf("stderr = %q, want %q", stderr, tt.wantStderr)
			}
		})
	}
}

func TestHTTPTLSConnectFailuresExit3WithoutLeakingURL(t *testing.T) {
	const secretToken = "secret-oauth-code"
	tests := []struct {
		name  string
		start func(t *testing.T) string
	}{
		{
			name: "certificate verification",
			start: func(t *testing.T) string {
				server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					_, _ = w.Write([]byte("ok"))
				}))
				t.Cleanup(server.Close)
				return server.URL
			},
		},
		{
			name: "non-TLS first record",
			start: func(t *testing.T) string {
				return startRawTLSResponseServer(t, []byte("garbage bytes here"))
			},
		},
		{
			name: "TLS alert during handshake",
			start: func(t *testing.T) string {
				// TLS alert record: alert, TLS 1.2, length 2, fatal, handshake_failure.
				return startRawTLSResponseServer(t, []byte{0x15, 0x03, 0x03, 0x00, 0x02, 0x02, 0x28})
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := tt.start(t) + "/callback?code=" + secretToken
			code, stdout, stderr := runHTTPForTest(t, nil, target)
			if code != exitConnect {
				t.Fatalf("exit = %d, want %d; stderr = %q", code, exitConnect, stderr)
			}
			if stdout != "" {
				t.Fatalf("stdout = %q, want empty", stdout)
			}
			if !strings.Contains(stderr, "could not connect") {
				t.Fatalf("stderr = %q, want could not connect", stderr)
			}
			if strings.Contains(stderr, secretToken) || strings.Contains(stderr, "127.0.0.1") {
				t.Fatalf("stderr = %q leaked request details", stderr)
			}
		})
	}
}

func startRawTLSResponseServer(t *testing.T, response []byte) string {
	t.Helper()
	listener, err := net.Listen(
		"tcp",
		"127.0.0.1:0",
	) //testenv:allow binds loopback to drive TLS handshake failure responses
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		connection, acceptErr := listener.Accept()
		if acceptErr != nil {
			return
		}
		defer func() { _ = connection.Close() }()
		_ = connection.SetDeadline(time.Now().Add(5 * time.Second))
		_, _ = connection.Read(make([]byte, 1024))
		_, _ = connection.Write(response)
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		<-done
	})
	return "https://" + listener.Addr().String()
}

func TestHTTPFailOnStatusSuppressesBodyAndExits5(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("unavailable body"))
	}))
	defer server.Close()

	code, stdout, stderr := runHTTPForTest(t, nil, "--fail-on-status", server.URL)
	if code != exitHTTPStatus {
		t.Fatalf("exit = %d, want %d", code, exitHTTPStatus)
	}
	if stdout != "" {
		t.Fatalf("stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, "HTTP status 503") {
		t.Fatalf("stderr = %q, want HTTP status 503", stderr)
	}
	if strings.Contains(stderr, "unavailable body") {
		t.Fatalf("stderr = %q leaked response body", stderr)
	}
}

func TestHTTPJSONArrayCountWritesOnlyTheArrayLength(t *testing.T) {
	tests := []struct {
		name     string
		body     string
		wantText string
	}{
		{
			name:     "container summaries",
			body:     `[{"Id":"a","Labels":{"secret":"value"}},{"Id":"b"}]`,
			wantText: "2\n",
		},
		{name: "empty array", body: `[]`, wantText: "0\n"},
		{name: "json whitespace around array", body: "\n\t[ ]\r\n", wantText: "0\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tt.body))
			}))
			defer server.Close()

			code, stdout, stderr := runHTTPForTest(t, nil, "--json-array-count", server.URL)
			if code != exitOK || stdout != tt.wantText || stderr != "" {
				t.Fatalf("runHTTP() = (%d, %q, %q), want (%d, %q, %q)",
					code, stdout, stderr, exitOK, tt.wantText, "")
			}
		})
	}
}

func TestHTTPJSONArrayCountRejectsNonArrayResponsesWithoutLeakingTheBody(t *testing.T) {
	const secretBody = `{"Id":"secret-container"}`
	for _, body := range []string{secretBody, `null`, `[{"Id":`, `not json`, "\v[{}]\v"} {
		t.Run(body, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(body))
			}))
			defer server.Close()

			code, stdout, stderr := runHTTPForTest(t, nil, "--json-array-count", server.URL)
			if code != exitFailure || stdout != "" || stderr != "invalid JSON array response\n" {
				t.Fatalf("runHTTP() = (%d, %q, %q), want (%d, %q, %q)",
					code, stdout, stderr, exitFailure, "", "invalid JSON array response\n")
			}
			if strings.Contains(stderr, "secret-container") {
				t.Fatalf("stderr = %q leaked the response body", stderr)
			}
		})
	}
}

func TestWriteJSONArrayCountPropagatesReadAndWriteErrors(t *testing.T) {
	readErr := errors.New("read boom")
	if err := writeJSONArrayCount(io.Discard, erroringReader{err: readErr}); !errors.Is(err, readErr) {
		t.Errorf("writeJSONArrayCount read error = %v, want %v", err, readErr)
	}
	writeErr := errors.New("write boom")
	if err := writeJSONArrayCount(fullErrorWriter{err: writeErr}, strings.NewReader(`[]`)); !errors.Is(err, writeErr) {
		t.Errorf("writeJSONArrayCount write error = %v, want %v", err, writeErr)
	}
}

func TestWriteJSONArrayCountResponseClassifiesErrors(t *testing.T) {
	readErr := errors.New("read boom")
	writeErr := errors.New("write boom")
	tests := []struct {
		name         string
		body         io.Reader
		writeFailure bool
		wantExit     int
		wantStdout   string
		wantStderr   string
	}{
		{
			name:       "success",
			body:       strings.NewReader(`[]`),
			wantExit:   exitOK,
			wantStdout: "0\n",
		},
		{
			name:       "invalid JSON array",
			body:       strings.NewReader(`null`),
			wantExit:   exitFailure,
			wantStderr: "invalid JSON array response\n",
		},
		{
			name:       "read error",
			body:       erroringReader{err: readErr},
			wantExit:   exitFailure,
			wantStderr: "request failed\n",
		},
		{
			name:       "read timeout",
			body:       erroringReader{err: context.DeadlineExceeded},
			wantExit:   exitTimeout,
			wantStderr: "timed out\n",
		},
		{
			name:         "write error",
			body:         strings.NewReader(`[]`),
			writeFailure: true,
			wantExit:     exitFailure,
			wantStderr:   "request failed\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout bytes.Buffer
			output := io.Writer(&stdout)
			if tt.writeFailure {
				output = fullErrorWriter{err: writeErr}
			}
			var stderr bytes.Buffer
			code := writeJSONArrayCountResponse(output, &stderr, tt.body)
			if code != tt.wantExit || stdout.String() != tt.wantStdout || stderr.String() != tt.wantStderr {
				t.Fatalf("writeJSONArrayCountResponse() = (%d, %q, %q), want (%d, %q, %q)",
					code, stdout.String(), stderr.String(), tt.wantExit, tt.wantStdout, tt.wantStderr)
			}
		})
	}
}

func TestHTTPJSONArrayCountAppliesFailOnStatusAndRejectsInclude(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`[{"Id":"a"}]`))
	}))
	defer server.Close()

	code, stdout, stderr := runHTTPForTest(t, nil, "--fail-on-status", "--json-array-count", server.URL)
	if code != exitHTTPStatus || stdout != "" || !strings.Contains(stderr, "HTTP status 503") {
		t.Fatalf("status failure = (%d, %q, %q), want exit %d and HTTP status 503",
			code, stdout, stderr, exitHTTPStatus)
	}

	code, stdout, stderr = runHTTPForTest(t, nil, "--include", "--json-array-count", server.URL)
	if code != exitUsage || stdout != "" || stderr != "invalid request\n" {
		t.Fatalf("include conflict = (%d, %q, %q), want usage error", code, stdout, stderr)
	}
}

func TestHTTPTimeoutExits4WithoutLeakingURL(t *testing.T) {
	const secretToken = "secret-oauth-code"
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer server.Close()

	code, stdout, stderr := runHTTPForTest(t, nil,
		"--timeout", "100ms",
		server.URL+"/callback?code="+secretToken,
	)
	if code != exitTimeout {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitTimeout, stderr)
	}
	if stdout != "" {
		t.Fatalf("stdout = %q, want empty", stdout)
	}
	if strings.Contains(stderr, secretToken) || strings.Contains(stderr, server.URL) {
		t.Fatalf("stderr = %q leaked request URL", stderr)
	}
	if !strings.Contains(stderr, "timed out") {
		t.Fatalf("stderr = %q, want timed out", stderr)
	}
}

func TestHTTPTimeoutDuringBodyReadExits4WithoutLeakingURL(t *testing.T) {
	const secretToken = "secret-oauth-code"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusOK)
		if flusher, ok := w.(http.Flusher); ok {
			_, _ = w.Write([]byte("partial"))
			flusher.Flush()
		}
		<-r.Context().Done()
	}))
	defer server.Close()

	code, _, stderr := runHTTPForTest(t, nil,
		"--timeout", "100ms",
		server.URL+"/callback?code="+secretToken,
	)
	if code != exitTimeout {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitTimeout, stderr)
	}
	if strings.Contains(stderr, secretToken) || strings.Contains(stderr, server.URL) {
		t.Fatalf("stderr = %q leaked request URL", stderr)
	}
	if !strings.Contains(stderr, "timed out") {
		t.Fatalf("stderr = %q, want timed out", stderr)
	}
}

func TestHTTPJSONArrayCountTimeoutDuringBodyReadExits4(t *testing.T) {
	const secretToken = "secret-oauth-code"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if flusher, ok := w.(http.Flusher); ok {
			_, _ = w.Write([]byte("[{"))
			flusher.Flush()
		}
		<-r.Context().Done()
	}))
	defer server.Close()

	code, stdout, stderr := runHTTPForTest(t, nil,
		"--json-array-count",
		"--timeout", "100ms",
		server.URL+"/callback?code="+secretToken,
	)
	if code != exitTimeout {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitTimeout, stderr)
	}
	if stdout != "" {
		t.Fatalf("stdout = %q, want empty", stdout)
	}
	if strings.Contains(stderr, secretToken) || strings.Contains(stderr, server.URL) {
		t.Fatalf("stderr = %q leaked request URL", stderr)
	}
	if !strings.Contains(stderr, "timed out") {
		t.Fatalf("stderr = %q, want timed out", stderr)
	}
}

func TestHTTPConnectFailureExits3WithoutLeakingURL(t *testing.T) {
	const secretToken = "secret-oauth-code"
	listener, err := net.Listen(
		"tcp",
		"127.0.0.1:0",
	) //testenv:allow binds loopback to get a refused port for the connect-failure test
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}
	target := "http://" + address + "/callback?code=" + secretToken

	code, stdout, stderr := runHTTPForTest(t, nil, target)
	if code != exitConnect {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitConnect, stderr)
	}
	if stdout != "" {
		t.Fatalf("stdout = %q, want empty", stdout)
	}
	if strings.Contains(stderr, secretToken) || strings.Contains(stderr, address) {
		t.Fatalf("stderr = %q leaked request URL", stderr)
	}
	if !strings.Contains(stderr, "could not connect") {
		t.Fatalf("stderr = %q, want could not connect", stderr)
	}
}

func shortUnixSocketPath(t *testing.T, name string) string {
	t.Helper()
	// A short /tmp directory keeps the socket path under the 103-byte Unix
	// socket limit on macOS, where t.TempDir() is too long for this test name.
	//nolint:usetesting // t.TempDir() is too long for the macOS Unix socket path limit
	dir, err := os.MkdirTemp("/tmp", "agents-sandbox-http-")
	if err != nil {
		t.Fatalf("create short temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, name)
}

func startUnixSocketHTTPServer(
	t *testing.T,
	handler http.Handler,
) string {
	t.Helper()
	socketPath := shortUnixSocketPath(t, "server.sock")
	//testenv:allow creates the local Unix socket the HTTP client dials
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	server := &http.Server{Handler: handler}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return socketPath
}

func TestHTTPUnixSocketReachesUnixSocketServer(t *testing.T) {
	const targetHost = "docker.invalid"
	receivedHost := make(chan string, 1)
	socketPath := startUnixSocketHTTPServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedHost <- r.Host
		_, _ = w.Write([]byte("OK"))
	}))

	code, stdout, stderr := runHTTPForTest(t, nil,
		"--unix-socket", socketPath,
		"--fail-on-status",
		"http://"+targetHost+"/_ping",
	)
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitOK, stderr)
	}
	if stdout != "OK" || stderr != "" {
		t.Fatalf("stdout = %q, stderr = %q, want OK and empty", stdout, stderr)
	}
	if host := <-receivedHost; host != targetHost {
		t.Fatalf("request Host = %q, want %q", host, targetHost)
	}
}

func TestHTTPUnixSocketMissingSocketExits3WithoutLeakingPath(t *testing.T) {
	socketPath := shortUnixSocketPath(t, "absent.sock")

	code, stdout, stderr := runHTTPForTest(t, nil,
		"--unix-socket", socketPath,
		"http://docker.invalid/info",
	)
	if code != exitConnect {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitConnect, stderr)
	}
	if stdout != "" {
		t.Fatalf("stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, "could not connect") {
		t.Fatalf("stderr = %q, want could not connect", stderr)
	}
	if strings.Contains(stderr, socketPath) || strings.Contains(stderr, "docker.invalid") {
		t.Fatalf("stderr = %q leaked the request or socket path", stderr)
	}
}

func TestHTTPUnixSocketTimeoutExits4(t *testing.T) {
	socketPath := startUnixSocketHTTPServer(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))

	code, stdout, stderr := runHTTPForTest(t, nil,
		"--unix-socket", socketPath,
		"--timeout", "100ms",
		"http://docker.invalid/_ping",
	)
	if code != exitTimeout {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitTimeout, stderr)
	}
	if stdout != "" {
		t.Fatalf("stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, "timed out") {
		t.Fatalf("stderr = %q, want timed out", stderr)
	}
}

func TestHTTPUnixSocketDoesNotFollowRedirect(t *testing.T) {
	var targetHits atomic.Int32
	socketPath := startUnixSocketHTTPServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/target" {
			targetHits.Add(1)
			_, _ = w.Write([]byte("target"))
			return
		}
		w.Header().Set("Location", "/target")
		w.WriteHeader(http.StatusFound)
		_, _ = w.Write([]byte("redirecting"))
	}))

	code, stdout, stderr := runHTTPForTest(t, nil,
		"--unix-socket", socketPath,
		"http://docker.invalid/start",
	)
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitOK, stderr)
	}
	if stdout != "redirecting" || stderr != "" {
		t.Fatalf("stdout = %q, stderr = %q, want redirecting and empty", stdout, stderr)
	}
	if targetHits.Load() != 0 {
		t.Fatal("client followed the redirect")
	}
}

func TestHTTPRejectsInvalidURLAndHeader(t *testing.T) {
	const secretToken = "secret-oauth-code"
	validURL := "http://127.0.0.1:1/callback?code=" + secretToken
	tests := []struct {
		name string
		args []string
	}{
		{
			name: "non-http scheme",
			args: []string{"ftp://example.com/callback?code=" + secretToken},
		},
		{
			name: "missing host",
			args: []string{"http:///callback?code=" + secretToken},
		},
		{
			name: "malformed url",
			args: []string{"http://[::1/callback?code=" + secretToken},
		},
		{
			name: "crlf in header value",
			args: []string{"--header", "X-Callback: " + secretToken + "\r\nInjected: yes", validURL},
		},
		{
			name: "crlf in header name",
			args: []string{"--header", "X-Bad\r\nInjected: yes", validURL},
		},
		{
			name: "malformed header without colon",
			args: []string{"--header", "Malformed " + secretToken, validURL},
		},
		{
			name: "header without colon and valid token name",
			args: []string{"--header", "X-NoColon", validURL},
		},
		{
			name: "unknown flag",
			args: []string{"--bogus", validURL},
		},
		{
			name: "missing url",
			args: []string{"--method", "GET"},
		},
		{
			name: "multiple urls",
			args: []string{validURL, validURL},
		},
		{
			name: "invalid method token",
			args: []string{"--method", "GET POST", validURL},
		},
		{
			name: "empty method token",
			args: []string{"--method", "", validURL},
		},
		{
			name: "negative timeout",
			args: []string{"--timeout", "-1s", validURL},
		},
		{
			name: "one-nanosecond negative timeout",
			args: []string{"--timeout", "-1ns", validURL},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, stdout, stderr := runHTTPForTest(t, nil, tt.args...)
			if code != exitUsage {
				t.Fatalf("exit = %d, want %d; stderr = %q", code, exitUsage, stderr)
			}
			if stdout != "" {
				t.Fatalf("stdout = %q, want empty", stdout)
			}
			if strings.Contains(stderr, secretToken) {
				t.Fatalf("stderr = %q leaked secret", stderr)
			}
		})
	}
}

func TestHTTPIgnoresProxyEnvironment(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("ALL_PROXY", "http://127.0.0.1:1")
	t.Setenv("NO_PROXY", "")
	t.Setenv("http_proxy", "http://127.0.0.1:1")
	t.Setenv("https_proxy", "http://127.0.0.1:1")
	t.Setenv("all_proxy", "http://127.0.0.1:1")
	t.Setenv("no_proxy", "")

	received := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		received <- struct{}{}
		_, _ = w.Write([]byte("direct"))
	}))
	defer server.Close()

	code, stdout, stderr := runHTTPForTest(t, nil, server.URL)
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitOK, stderr)
	}
	if stdout != "direct" {
		t.Fatalf("stdout = %q, want direct", stdout)
	}
	select {
	case <-received:
	default:
		t.Fatal("server did not receive request")
	}
}

func TestHTTPDoesNotFollowRedirect(t *testing.T) {
	var targetHits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/target" {
			targetHits.Add(1)
			_, _ = w.Write([]byte("target"))
			return
		}
		w.Header().Set("Location", "/target")
		w.WriteHeader(http.StatusFound)
		_, _ = w.Write([]byte("redirecting"))
	}))
	defer server.Close()

	code, stdout, stderr := runHTTPForTest(t, nil, server.URL+"/start")
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitOK, stderr)
	}
	if stdout != "redirecting" {
		t.Fatalf("stdout = %q, want redirecting", stdout)
	}
	if hits := targetHits.Load(); hits != 0 {
		t.Fatalf("redirect target hits = %d, want 0", hits)
	}
}

func TestHTTPPreservesEncodedBodyWithoutAutoGzip(t *testing.T) {
	var compressed bytes.Buffer
	gzipWriter := gzip.NewWriter(&compressed)
	if _, err := gzipWriter.Write([]byte("plain response")); err != nil {
		t.Fatalf("write gzip payload: %v", err)
	}
	if err := gzipWriter.Close(); err != nil {
		t.Fatalf("close gzip writer: %v", err)
	}
	encoded := compressed.Bytes()

	var sawAcceptEncoding atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept-Encoding") != "" {
			sawAcceptEncoding.Store(true)
		}
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write(encoded)
	}))
	defer server.Close()

	code, stdout, stderr := runHTTPForTest(t, nil, server.URL)
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitOK, stderr)
	}
	if sawAcceptEncoding.Load() {
		t.Fatal("request added Accept-Encoding header")
	}
	if !bytes.Equal([]byte(stdout), encoded) {
		t.Fatalf("stdout = %x, want exact gzip bytes %x", stdout, encoded)
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) {
	return 0, io.ErrClosedPipe
}

func TestHTTPWriteFailureExits1(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("body"))
	}))
	defer server.Close()

	var stderr bytes.Buffer
	code := runHTTP([]string{server.URL}, strings.NewReader(""), failingWriter{}, &stderr)
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d", code, exitFailure)
	}
	if !strings.Contains(stderr.String(), "request failed") {
		t.Fatalf("stderr = %q, want request failed", stderr.String())
	}
}

func TestHTTPTimeoutAllowsFastResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("fast"))
	}))
	defer server.Close()

	code, stdout, stderr := runHTTPForTest(t, nil, "--timeout", "5s", server.URL)
	if code != exitOK || stdout != "fast" || stderr != "" {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q, want success", code, stdout, stderr)
	}
}

func TestHTTPIncludeRoundTripsThroughReadResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "included body")
	}))
	defer server.Close()

	code, stdout, stderr := runHTTPForTest(t, nil, "--include", server.URL)
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitOK, stderr)
	}
	if stderr != "" {
		t.Fatalf("stderr = %q, want empty", stderr)
	}
	if !strings.HasPrefix(stdout, "HTTP/1.1 200 OK\r\n") {
		t.Fatalf("stdout = %q, want HTTP/1.1 status line", stdout)
	}
	if got := strings.Count(stdout, "\r\nContent-Length:"); got != 1 {
		t.Fatalf("Content-Length count = %d in %q, want 1", got, stdout)
	}
	response, body := readIncludedResponse(t, stdout, nil)
	if response.Proto != "HTTP/1.1" || response.StatusCode != http.StatusOK {
		t.Fatalf("status = %q %d, want HTTP/1.1 200", response.Proto, response.StatusCode)
	}
	if response.Header.Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want text/plain; charset=utf-8", response.Header.Get("Content-Type"))
	}
	if body != "included body" {
		t.Fatalf("body = %q, want %q", body, "included body")
	}
	if response.ContentLength != int64(len("included body")) {
		t.Fatalf("ContentLength = %d, want %d", response.ContentLength, len("included body"))
	}
}

func TestHTTPIncludeFramesUnknownLengthChunked(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("response writer does not implement http.Flusher")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher.Flush()
		_, _ = io.WriteString(w, "first chunk ")
		flusher.Flush()
		_, _ = io.WriteString(w, "second chunk")
		flusher.Flush()
	}))
	defer server.Close()

	code, stdout, stderr := runHTTPForTest(t, nil, "--include", server.URL)
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitOK, stderr)
	}
	if stderr != "" {
		t.Fatalf("stderr = %q, want empty", stderr)
	}
	if strings.Contains(stdout, "Content-Length:") {
		t.Fatalf("stdout = %q, want no Content-Length for unknown length", stdout)
	}
	if got := strings.Count(stdout, "Transfer-Encoding: chunked\r\n"); got != 1 {
		t.Fatalf("chunked Transfer-Encoding count = %d in %q, want 1", got, stdout)
	}
	if !strings.HasSuffix(stdout, "\r\n0\r\n\r\n") {
		t.Fatalf("stdout = %q, want chunked terminator", stdout)
	}
	response, body := readIncludedResponse(t, stdout, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.StatusCode, http.StatusOK)
	}
	if body != "first chunk second chunk" {
		t.Fatalf("body = %q, want %q", body, "first chunk second chunk")
	}
}

func TestHTTPIncludeKeepsDuplicateHeadersAndBlocksHopByHop(t *testing.T) {
	upstreamURL := startRawResponseServer(t, strings.Join([]string{
		"HTTP/1.1 200 OK",
		"Content-Type: text/plain",
		"X-Duplicate: first",
		"X-Duplicate: second",
		"Connection: keep-alive",
		"Keep-Alive: timeout=5",
		"Proxy-Connection: keep-alive",
		"Trailer: X-Trailer",
		"Upgrade: h2c",
		"Transfer-Encoding: chunked",
		"",
		"5",
		"hello",
		"0",
		"",
		"",
	}, "\r\n"))

	code, stdout, stderr := runHTTPForTest(t, nil, "--include", upstreamURL)
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitOK, stderr)
	}
	if stderr != "" {
		t.Fatalf("stderr = %q, want empty", stderr)
	}
	if strings.Count(stdout, "X-Duplicate: first\r\n") != 1 ||
		strings.Count(stdout, "X-Duplicate: second\r\n") != 1 {
		t.Fatalf("stdout = %q, want both duplicate headers once", stdout)
	}
	for _, blocked := range []string{"Connection:", "Keep-Alive:", "Proxy-Connection:", "Trailer:", "Upgrade:"} {
		if strings.Contains(stdout, "\r\n"+blocked) {
			t.Fatalf("stdout = %q, want %s removed", stdout, blocked)
		}
	}
	if got := strings.Count(stdout, "\r\nTransfer-Encoding:"); got != 1 {
		t.Fatalf("Transfer-Encoding count = %d in %q, want 1", got, stdout)
	}
	response, body := readIncludedResponse(t, stdout, nil)
	values := response.Header.Values("X-Duplicate")
	if len(values) != 2 || values[0] != "first" || values[1] != "second" {
		t.Fatalf("X-Duplicate headers = %q, want [first second]", values)
	}
	if body != "hello" {
		t.Fatalf("body = %q, want hello", body)
	}
}

func TestHTTPIncludePreservesRedirectStatusAndLocation(t *testing.T) {
	var targetHits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/target" {
			targetHits.Add(1)
			_, _ = io.WriteString(w, "target")
			return
		}
		w.Header().Set("Location", "https://example.com/next")
		w.Header().Set("X-Redirect", "kept")
		w.WriteHeader(http.StatusFound)
		_, _ = io.WriteString(w, "redirect body")
	}))
	defer server.Close()

	code, stdout, stderr := runHTTPForTest(t, nil, "--include", server.URL+"/start")
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitOK, stderr)
	}
	if stderr != "" {
		t.Fatalf("stderr = %q, want empty", stderr)
	}
	if hits := targetHits.Load(); hits != 0 {
		t.Fatalf("redirect target hits = %d, want 0", hits)
	}
	response, body := readIncludedResponse(t, stdout, nil)
	if response.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want %d", response.StatusCode, http.StatusFound)
	}
	if response.Header.Get("Location") != "https://example.com/next" {
		t.Fatalf("Location = %q, want https://example.com/next", response.Header.Get("Location"))
	}
	if response.Header.Get("X-Redirect") != "kept" {
		t.Fatalf("X-Redirect = %q, want kept", response.Header.Get("X-Redirect"))
	}
	if body != "redirect body" {
		t.Fatalf("body = %q, want redirect body", body)
	}
}

func TestHTTPIncludeHandlesNoBodyStatus(t *testing.T) {
	tests := []struct {
		name                  string
		status                int
		args                  func(serverURL string) []string
		response              string
		requestMethod         string
		preservedHeader       string
		expectedContentLength string
	}{
		{
			name:   "204",
			status: http.StatusNoContent,
			args: func(serverURL string) []string {
				return []string{"--include", serverURL}
			},
			response: strings.Join([]string{
				"HTTP/1.1 204 No Content",
				"Content-Length: 12",
				"X-Empty: yes",
				"",
				"",
			}, "\r\n"),
			preservedHeader: "X-Empty",
		},
		{
			name:   "304",
			status: http.StatusNotModified,
			args: func(serverURL string) []string {
				return []string{"--include", serverURL}
			},
			response: strings.Join([]string{
				"HTTP/1.1 304 Not Modified",
				"Content-Length: 12",
				"X-Empty: yes",
				"",
				"",
			}, "\r\n"),
			preservedHeader:       "X-Empty",
			expectedContentLength: "12",
		},
		{
			name:   "HEAD",
			status: http.StatusOK,
			args: func(serverURL string) []string {
				return []string{"--include", "--method", "HEAD", serverURL}
			},
			response: strings.Join([]string{
				"HTTP/1.1 200 OK",
				"Content-Length: 12",
				"X-Head: yes",
				"",
				"",
			}, "\r\n"),
			requestMethod:         http.MethodHead,
			preservedHeader:       "X-Head",
			expectedContentLength: "12",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			serverURL := startRawResponseServer(t, tt.response)

			code, stdout, stderr := runHTTPForTest(t, nil, tt.args(serverURL)...)
			if code != exitOK {
				t.Fatalf("exit = %d, want %d; stderr = %q", code, exitOK, stderr)
			}
			if stderr != "" {
				t.Fatalf("stderr = %q, want empty", stderr)
			}
			var request *http.Request
			if tt.requestMethod != "" {
				request = &http.Request{Method: tt.requestMethod}
			}
			response, body := readIncludedResponse(t, stdout, request)
			if response.StatusCode != tt.status {
				t.Fatalf("status = %d, want %d", response.StatusCode, tt.status)
			}
			if body != "" {
				t.Fatalf("body = %q, want empty", body)
			}
			if got := response.Header.Get(tt.preservedHeader); got != "yes" {
				t.Fatalf("%s = %q, want yes", tt.preservedHeader, got)
			}
			if got := response.Header.Get("Content-Length"); got != tt.expectedContentLength {
				t.Fatalf("Content-Length = %q, want %q", got, tt.expectedContentLength)
			}
			if tt.expectedContentLength == "" {
				if strings.Contains(stdout, "Content-Length:") {
					t.Fatalf("stdout = %q, want no Content-Length", stdout)
				}
			} else if got := strings.Count(stdout, "Content-Length: "+tt.expectedContentLength+"\r\n"); got != 1 {
				t.Fatalf("Content-Length count = %d in %q, want 1", got, stdout)
			}
		})
	}
}

func TestHTTPIncludeReportsTruncatedBody(t *testing.T) {
	upstreamURL := startRawResponseServer(t, strings.Join([]string{
		"HTTP/1.1 200 OK",
		"Content-Length: 12",
		"",
		"short",
	}, "\r\n"))

	code, stdout, stderr := runHTTPForTest(t, nil, "--include", upstreamURL)
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitFailure, stderr)
	}
	if !strings.Contains(stderr, "request failed") {
		t.Fatalf("stderr = %q, want request failed", stderr)
	}
	response, err := http.ReadResponse(bufio.NewReader(strings.NewReader(stdout)), nil)
	if err != nil {
		t.Fatalf("http.ReadResponse(%q): %v", stdout, err)
	}
	if _, err := io.ReadAll(response.Body); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("read truncated included body error = %v, want io.ErrUnexpectedEOF", err)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatalf("close included response body: %v", err)
	}
}

func readIncludedResponse(t *testing.T, raw string, request *http.Request) (*http.Response, string) {
	t.Helper()
	response, err := http.ReadResponse(bufio.NewReader(strings.NewReader(raw)), request)
	if err != nil {
		t.Fatalf("http.ReadResponse(%q): %v", raw, err)
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read included response body: %v", err)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatalf("close included response body: %v", err)
	}
	return response, string(body)
}

func startRawResponseServer(t *testing.T, rawResponse string) string {
	t.Helper()
	listener, err := net.Listen(
		"tcp",
		"127.0.0.1:0",
	) //testenv:allow binds loopback to drive the raw HTTP response framing tests
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		connection, acceptErr := listener.Accept()
		if acceptErr != nil {
			return
		}
		defer func() { _ = connection.Close() }()
		_ = connection.SetDeadline(time.Now().Add(5 * time.Second))
		if _, readErr := http.ReadRequest(bufio.NewReader(connection)); readErr != nil {
			return
		}
		_, _ = io.WriteString(connection, rawResponse)
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		<-done
	})
	return "http://" + listener.Addr().String()
}

func TestHTTPFlagHelpAndParseErrorsWriteToStderr(t *testing.T) {
	t.Run("help prints usage without invalid request", func(t *testing.T) {
		code, stdout, stderr := runHTTPForTest(t, nil, "--help")
		if code != exitUsage {
			t.Fatalf("exit = %d, want %d", code, exitUsage)
		}
		if stdout != "" {
			t.Errorf("stdout = %q, want empty", stdout)
		}
		if !strings.Contains(stderr, "Usage of http:") {
			t.Errorf("stderr = %q, want flag usage", stderr)
		}
		if strings.Contains(stderr, "invalid request") {
			t.Errorf("stderr = %q, help must not report an invalid request", stderr)
		}
	})

	t.Run("unknown flag reports the flag error and invalid request", func(t *testing.T) {
		code, stdout, stderr := runHTTPForTest(t, nil, "--bogus", "http://127.0.0.1:1/")
		if code != exitUsage {
			t.Fatalf("exit = %d, want %d", code, exitUsage)
		}
		if stdout != "" {
			t.Errorf("stdout = %q, want empty", stdout)
		}
		if !strings.Contains(stderr, "flag provided but not defined") {
			t.Errorf("stderr = %q, want the flag parse error", stderr)
		}
		if !strings.Contains(stderr, "invalid request") {
			t.Errorf("stderr = %q, want invalid request", stderr)
		}
	})
}

type erroringReader struct{ err error }

func (r erroringReader) Read([]byte) (int, error) { return 0, r.err }

type countingReader struct {
	reads int
	err   error
}

func (r *countingReader) Read([]byte) (int, error) {
	r.reads++
	return 0, r.err
}

func TestHTTPInvalidRequestDoesNotReadStdin(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{name: "invalid method", args: []string{"--method", "GET POST", "--body-stdin", "http://example.test/"}},
		{name: "empty method", args: []string{"--method", "", "--body-stdin", "http://example.test/"}},
		{name: "invalid url", args: []string{"--body-stdin", "ftp://example.test/"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reader := &countingReader{err: errors.New("stdin read failed")}
			code, stdout, stderr := runHTTPForTest(t, reader, tc.args...)
			if code != exitUsage {
				t.Fatalf("exit = %d, want %d; stderr = %q", code, exitUsage, stderr)
			}
			if reader.reads != 0 {
				t.Errorf("stdin reads = %d, want 0", reader.reads)
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want empty", stdout)
			}
			if !strings.Contains(stderr, "invalid request") {
				t.Errorf("stderr = %q, want invalid request", stderr)
			}
		})
	}
}

func TestSetGuestRequestBody(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		wantBody string
		wantNil  bool
	}{
		{name: "non-empty", body: "payload", wantBody: "payload"},
		{name: "empty", body: "", wantBody: "", wantNil: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			request := &http.Request{}
			setGuestRequestBody(request, []byte(tc.body))
			if request.ContentLength != int64(len(tc.body)) {
				t.Errorf("ContentLength = %d, want %d", request.ContentLength, len(tc.body))
			}
			if tc.wantNil && request.Body != http.NoBody {
				t.Errorf("Body = %v, want http.NoBody", request.Body)
			}
			if !tc.wantNil && request.Body == http.NoBody {
				t.Errorf("Body = http.NoBody, want replayable body")
			}
			body, err := io.ReadAll(request.Body)
			if err != nil {
				t.Fatalf("read Body: %v", err)
			}
			if string(body) != tc.wantBody {
				t.Errorf("Body = %q, want %q", body, tc.wantBody)
			}
			replay, err := request.GetBody()
			if err != nil {
				t.Fatalf("GetBody: %v", err)
			}
			if tc.wantNil && replay != http.NoBody {
				t.Errorf("GetBody = %v, want http.NoBody", replay)
			}
			replayed, err := io.ReadAll(replay)
			if err != nil {
				t.Fatalf("read GetBody: %v", err)
			}
			if string(replayed) != tc.wantBody {
				t.Errorf("GetBody body = %q, want %q", replayed, tc.wantBody)
			}
		})
	}
}

func TestHTTPBodyStdinReadFailureExits1(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()

	var stdout, stderr bytes.Buffer
	code := runHTTP(
		[]string{"--body-stdin", server.URL},
		erroringReader{err: errors.New("stdin read failed")},
		&stdout,
		&stderr,
	)
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitFailure, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
	if !strings.Contains(stderr.String(), "request failed") {
		t.Errorf("stderr = %q, want request failed", stderr.String())
	}
	if got := hits.Load(); got != 0 {
		t.Errorf("server hits = %d, want 0 (a stdin read failure must not send a request)", got)
	}
}

func TestIsFailedStatusBoundaries(t *testing.T) {
	cases := []struct {
		status int
		want   bool
	}{
		{99, true},
		{199, true},
		{200, false},
		{299, false},
		{300, true},
		{599, true},
	}
	for _, tc := range cases {
		if got := isFailedStatus(tc.status); got != tc.want {
			t.Errorf("isFailedStatus(%d) = %v, want %v", tc.status, got, tc.want)
		}
	}
}

func TestResponseStatusText(t *testing.T) {
	cases := []struct {
		name     string
		response *http.Response
		want     string
	}{
		{
			name:     "keeps the served reason phrase",
			response: &http.Response{StatusCode: http.StatusOK, Status: "200 Custom Reason"},
			want:     "Custom Reason",
		},
		{
			name:     "falls back when the status is only the code",
			response: &http.Response{StatusCode: http.StatusNotFound, Status: "404"},
			want:     "Not Found",
		},
		{
			name:     "falls back when the status is empty",
			response: &http.Response{StatusCode: http.StatusServiceUnavailable, Status: ""},
			want:     "Service Unavailable",
		},
		{
			name:     "keeps a status string without a numeric prefix",
			response: &http.Response{StatusCode: http.StatusOK, Status: "custom"},
			want:     "custom",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := responseStatusText(tc.response); got != tc.want {
				t.Errorf("responseStatusText(%+v) = %q, want %q", tc.response, got, tc.want)
			}
		})
	}
}

func TestResponseHasBody(t *testing.T) {
	cases := []struct {
		name       string
		method     string
		statusCode int
		want       bool
	}{
		{name: "get ok", method: http.MethodGet, statusCode: http.StatusOK, want: true},
		{name: "get informational", method: http.MethodGet, statusCode: 199, want: false},
		{name: "get no content", method: http.MethodGet, statusCode: http.StatusNoContent, want: false},
		{name: "get not modified", method: http.MethodGet, statusCode: http.StatusNotModified, want: false},
		{name: "get redirect", method: http.MethodGet, statusCode: http.StatusFound, want: true},
		{name: "head ok", method: http.MethodHead, statusCode: http.StatusOK, want: false},
		{name: "head informational", method: http.MethodHead, statusCode: 199, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := responseHasBody(tc.method, tc.statusCode); got != tc.want {
				t.Errorf("responseHasBody(%q, %d) = %v, want %v", tc.method, tc.statusCode, got, tc.want)
			}
		})
	}
}

func TestNoBodyContentLength(t *testing.T) {
	cases := []struct {
		name       string
		statusCode int
		header     http.Header
		length     int64
		wantLength int64
		wantOK     bool
	}{
		{
			name:       "no content reports no body length",
			statusCode: http.StatusNoContent,
			header:     http.Header{"Content-Length": {"12"}},
			length:     12,
			wantLength: 0,
		},
		{
			name:       "parses the header value",
			statusCode: http.StatusNotModified,
			header:     http.Header{"Content-Length": {"12"}},
			length:     -1,
			wantLength: 12,
			wantOK:     true,
		},
		{
			name:       "parses the maximum int64 header value",
			statusCode: http.StatusNotModified,
			header:     http.Header{"Content-Length": {"9223372036854775807"}},
			length:     -1,
			wantLength: 9223372036854775807,
			wantOK:     true,
		},
		{
			name:       "rejects a malformed header value",
			statusCode: http.StatusNotModified,
			header:     http.Header{"Content-Length": {"abc"}},
			length:     -1,
			wantLength: 0,
		},
		{
			name:       "rejects an overflowing header value",
			statusCode: http.StatusNotModified,
			header:     http.Header{"Content-Length": {"9223372036854775808"}},
			length:     -1,
			wantLength: 0,
		},
		{
			name:       "rejects a negative header value",
			statusCode: http.StatusNotModified,
			header:     http.Header{"Content-Length": {"-1"}},
			length:     -1,
			wantLength: 0,
		},
		{
			name:       "accepts a zero header value",
			statusCode: http.StatusNotModified,
			header:     http.Header{"Content-Length": {"0"}},
			length:     -1,
			wantLength: 0,
			wantOK:     true,
		},
		{
			name:       "trims whitespace in the header value",
			statusCode: http.StatusNotModified,
			header:     http.Header{"Content-Length": {" 12 "}},
			length:     -1,
			wantLength: 12,
			wantOK:     true,
		},
		{
			name:       "falls back to the response content length",
			statusCode: http.StatusNotModified,
			header:     http.Header{},
			length:     12,
			wantLength: 12,
			wantOK:     true,
		},
		{
			name:       "accepts zero response content length",
			statusCode: http.StatusNotModified,
			header:     http.Header{},
			length:     0,
			wantLength: 0,
			wantOK:     true,
		},
		{
			name:       "unknown response content length without a header",
			statusCode: http.StatusNotModified,
			header:     http.Header{},
			length:     -1,
			wantLength: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			response := &http.Response{StatusCode: tc.statusCode, Header: tc.header, ContentLength: tc.length}
			gotLength, gotOK := noBodyContentLength(response)
			if gotLength != tc.wantLength || gotOK != tc.wantOK {
				t.Errorf("noBodyContentLength = (%d, %v), want (%d, %v)",
					gotLength, gotOK, tc.wantLength, tc.wantOK)
			}
		})
	}
}

func TestWriteResponseHeadersOrdersOmitsHopByHopAndPropagatesWriteFailures(t *testing.T) {
	headers := http.Header{
		"Z-Beta":            {"first", "second"},
		"A-Alpha":           {"1"},
		"M-Middle":          {"2"},
		"Connection":        {"close"},
		"Keep-Alive":        {"timeout=5"},
		"Proxy-Connection":  {"keep-alive"},
		"Trailer":           {"X-Trailer"},
		"Transfer-Encoding": {"chunked"},
		"Upgrade":           {"h2c"},
	}
	const want = "A-Alpha: 1\r\nM-Middle: 2\r\nZ-Beta: first\r\nZ-Beta: second\r\n"
	for range 20 {
		var out bytes.Buffer
		if err := writeResponseHeaders(&out, headers, false); err != nil {
			t.Fatalf("writeResponseHeaders: %v", err)
		}
		if out.String() != want {
			t.Fatalf("writeResponseHeaders = %q, want %q", out.String(), want)
		}
	}

	contentLengthHeaders := http.Header{"Content-Length": {"12"}, "X-Test": {"yes"}}
	for _, tc := range []struct {
		name              string
		omitContentLength bool
		want              string
	}{
		{name: "keeps content length", omitContentLength: false, want: "Content-Length: 12\r\nX-Test: yes\r\n"},
		{name: "omits content length", omitContentLength: true, want: "X-Test: yes\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := writeResponseHeaders(&out, contentLengthHeaders, tc.omitContentLength); err != nil {
				t.Fatalf("writeResponseHeaders: %v", err)
			}
			if out.String() != tc.want {
				t.Errorf("writeResponseHeaders = %q, want %q", out.String(), tc.want)
			}
		})
	}

	writeFailure := errors.New("header write failed")
	writer := &failOnceWriter{failAt: 1, err: writeFailure}
	err := writeResponseHeaders(writer, http.Header{"A": {"1"}, "B": {"2"}}, false)
	if !errors.Is(err, writeFailure) {
		t.Errorf("writeResponseHeaders error = %v, want %v", err, writeFailure)
	}
}

func TestWriteResponseStringAndBytesErrorSemantics(t *testing.T) {
	writeFailure := errors.New("writer failure")
	operations := []struct {
		name  string
		write func(io.Writer) error
	}{
		{name: "string", write: func(w io.Writer) error { return writeResponseString(w, "payload") }},
		{name: "bytes", write: func(w io.Writer) error { return writeResponseBytes(w, []byte("payload")) }},
	}
	for _, operation := range operations {
		t.Run(operation.name, func(t *testing.T) {
			if err := operation.write(&failOnceWriter{failAt: 1, err: writeFailure}); !errors.Is(err, writeFailure) {
				t.Errorf("write with erroring writer = %v, want %v", err, writeFailure)
			}
			if err := operation.write(fullErrorWriter{err: writeFailure}); !errors.Is(err, writeFailure) {
				t.Errorf("write with full-count erroring writer = %v, want %v", err, writeFailure)
			}
			if err := operation.write(shortWriter{}); !errors.Is(err, io.ErrShortWrite) {
				t.Errorf("write with short writer = %v, want %v", err, io.ErrShortWrite)
			}
			var out bytes.Buffer
			if err := operation.write(&out); err != nil {
				t.Fatalf("write to buffer: %v", err)
			}
			if out.String() != "payload" {
				t.Errorf("written = %q, want payload", out.String())
			}
		})
	}
}

type failOnceWriter struct {
	failAt int
	err    error
	calls  int
	buf    bytes.Buffer
}

func (w *failOnceWriter) Write(p []byte) (int, error) {
	w.calls++
	if w.calls == w.failAt {
		return 0, w.err
	}
	return w.buf.Write(p)
}

type fullErrorWriter struct{ err error }

func (w fullErrorWriter) Write(p []byte) (int, error) { return len(p), w.err }

type shortWriter struct{}

func (shortWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	return len(p) - 1, nil
}

type recordingWriter struct {
	writes []int
	buf    bytes.Buffer
}

func (w *recordingWriter) Write(p []byte) (int, error) {
	w.writes = append(w.writes, len(p))
	return w.buf.Write(p)
}

type zeroReadThenReader struct {
	rest  io.Reader
	first bool
}

func (r *zeroReadThenReader) Read(p []byte) (int, error) {
	if !r.first {
		r.first = true
		return 0, nil
	}
	return r.rest.Read(p)
}

type dataThenErrorReader struct {
	data string
	err  error
}

func (r *dataThenErrorReader) Read(p []byte) (int, error) {
	if r.data == "" {
		return 0, r.err
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

func TestWriteIncludedResponsePropagatesWriteFailures(t *testing.T) {
	writeFailure := errors.New("response write failed")
	cases := []struct {
		name     string
		response *http.Response
		failAt   int
	}{
		{
			name: "status line",
			response: &http.Response{
				StatusCode:    http.StatusOK,
				Status:        "200 OK",
				Header:        http.Header{},
				ContentLength: 4,
				Body:          io.NopCloser(strings.NewReader("body")),
			},
			failAt: 1,
		},
		{
			name: "headers",
			response: &http.Response{
				StatusCode:    http.StatusOK,
				Status:        "200 OK",
				Header:        http.Header{"X-Test": {"yes"}},
				ContentLength: 4,
				Body:          io.NopCloser(strings.NewReader("body")),
			},
			failAt: 2,
		},
		{
			name: "no-body content length",
			response: &http.Response{
				StatusCode: http.StatusNotModified,
				Status:     "304 Not Modified",
				Header:     http.Header{"Content-Length": {"12"}},
				Body:       io.NopCloser(strings.NewReader("")),
			},
			failAt: 2,
		},
		{
			name: "content length",
			response: &http.Response{
				StatusCode:    http.StatusOK,
				Status:        "200 OK",
				Header:        http.Header{},
				ContentLength: 4,
				Body:          io.NopCloser(strings.NewReader("body")),
			},
			failAt: 2,
		},
		{
			name: "chunked transfer encoding",
			response: &http.Response{
				StatusCode:    http.StatusOK,
				Status:        "200 OK",
				Header:        http.Header{},
				ContentLength: -1,
				Body:          io.NopCloser(strings.NewReader("body")),
			},
			failAt: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			writer := &failOnceWriter{failAt: tc.failAt, err: writeFailure}
			err := writeIncludedResponse(writer, http.MethodGet, tc.response)
			if !errors.Is(err, writeFailure) {
				t.Errorf("writeIncludedResponse error = %v, want %v", err, writeFailure)
			}
		})
	}
}

func TestWriteIncludedResponseZeroContentLengthAndNoBodyNormalization(t *testing.T) {
	var zero bytes.Buffer
	response := &http.Response{
		StatusCode:    http.StatusOK,
		Status:        "200 OK",
		Header:        http.Header{},
		ContentLength: 0,
		Body:          io.NopCloser(strings.NewReader("")),
	}
	if err := writeIncludedResponse(&zero, http.MethodGet, response); err != nil {
		t.Fatalf("writeIncludedResponse zero length: %v", err)
	}
	if want := "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n"; zero.String() != want {
		t.Errorf("zero-length included response = %q, want %q", zero.String(), want)
	}

	var normalized bytes.Buffer
	response = &http.Response{
		StatusCode: http.StatusNotModified,
		Status:     "304 Not Modified",
		Header:     http.Header{"Content-Length": {"0012"}},
		Body:       io.NopCloser(strings.NewReader("")),
	}
	if err := writeIncludedResponse(&normalized, http.MethodGet, response); err != nil {
		t.Fatalf("writeIncludedResponse no-body normalization: %v", err)
	}
	if want := "HTTP/1.1 304 Not Modified\r\nContent-Length: 12\r\n\r\n"; normalized.String() != want {
		t.Errorf("normalized no-body response = %q, want %q", normalized.String(), want)
	}
}

func TestCopyChunkedResponseBodyFramesAndBufferSize(t *testing.T) {
	body := strings.Repeat("a", 40000)
	var framed bytes.Buffer
	if err := copyChunkedResponseBody(&framed, strings.NewReader(body)); err != nil {
		t.Fatalf("copyChunkedResponseBody: %v", err)
	}
	want := "8000\r\n" + body[:32768] + "\r\n1c40\r\n" + body[32768:] + "\r\n0\r\n\r\n"
	if framed.String() != want {
		t.Errorf("chunked framing = %d bytes, want %d bytes with a 32KiB first chunk",
			framed.Len(), len(want))
	}

	var oneByte bytes.Buffer
	if err := copyChunkedResponseBody(&oneByte, strings.NewReader("x")); err != nil {
		t.Fatalf("copyChunkedResponseBody one byte: %v", err)
	}
	if got, want := oneByte.String(), "1\r\nx\r\n0\r\n\r\n"; got != want {
		t.Errorf("one-byte chunked output = %q, want %q", got, want)
	}

	var zeroRead bytes.Buffer
	if err := copyChunkedResponseBody(&zeroRead, &zeroReadThenReader{rest: strings.NewReader("ab")}); err != nil {
		t.Fatalf("copyChunkedResponseBody zero read: %v", err)
	}
	if got, want := zeroRead.String(), "2\r\nab\r\n0\r\n\r\n"; got != want {
		t.Errorf("zero-read chunked output = %q, want %q", got, want)
	}

	writeFailure := errors.New("chunk write failed")
	for _, failAt := range []int{1, 2, 3} {
		writer := &failOnceWriter{failAt: failAt, err: writeFailure}
		err := copyChunkedResponseBody(writer, strings.NewReader("hello"))
		if !errors.Is(err, writeFailure) {
			t.Errorf("copyChunkedResponseBody failing write %d = %v, want %v", failAt, err, writeFailure)
		}
	}

	readFailure := errors.New("chunk source failed")
	var partial bytes.Buffer
	err := copyChunkedResponseBody(&partial, &dataThenErrorReader{data: "hi", err: readFailure})
	if !errors.Is(err, readFailure) {
		t.Errorf("copyChunkedResponseBody read failure = %v, want %v", err, readFailure)
	}
}

func TestCopyResponseBodyBufferSizeReadsAndErrorPaths(t *testing.T) {
	body := strings.Repeat("a", 40000)
	largeWriter := &recordingWriter{}
	if err := copyResponseBody(largeWriter, strings.NewReader(body)); err != nil {
		t.Fatalf("copyResponseBody large: %v", err)
	}
	if diff := cmp.Diff([]int{32768, 7232}, largeWriter.writes, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("copyResponseBody writes = %v, want [32768 7232] (-want +got):\n%s", largeWriter.writes, diff)
	}
	if largeWriter.buf.String() != body {
		t.Errorf("copyResponseBody copied %d bytes, want %d", largeWriter.buf.Len(), len(body))
	}

	var oneByte bytes.Buffer
	if err := copyResponseBody(&oneByte, strings.NewReader("x")); err != nil {
		t.Fatalf("copyResponseBody one byte: %v", err)
	}
	if oneByte.String() != "x" {
		t.Errorf("one-byte copy = %q, want x", oneByte.String())
	}

	zeroReadWriter := &recordingWriter{}
	if err := copyResponseBody(zeroReadWriter, &zeroReadThenReader{rest: strings.NewReader("ab")}); err != nil {
		t.Fatalf("copyResponseBody zero read: %v", err)
	}
	if zeroReadWriter.buf.String() != "ab" || cmp.Diff([]int{2}, zeroReadWriter.writes) != "" {
		t.Errorf("zero-read copy writes = %v content = %q, want [2] ab (-want +got):\n%s",
			zeroReadWriter.writes, zeroReadWriter.buf.String(), cmp.Diff([]int{2}, zeroReadWriter.writes))
	}

	writeFailure := errors.New("copy write failed")
	if err := copyResponseBody(
		fullErrorWriter{err: writeFailure},
		strings.NewReader("data"),
	); !errors.Is(
		err,
		writeFailure,
	) {
		t.Errorf("copyResponseBody write error = %v, want %v", err, writeFailure)
	}
	if err := copyResponseBody(shortWriter{}, strings.NewReader("data")); !errors.Is(err, io.ErrShortWrite) {
		t.Errorf("copyResponseBody short write = %v, want %v", err, io.ErrShortWrite)
	}

	readFailure := errors.New("copy source failed")
	var partial bytes.Buffer
	err := copyResponseBody(&partial, &dataThenErrorReader{data: "hi", err: readFailure})
	if !errors.Is(err, readFailure) {
		t.Errorf("copyResponseBody read failure = %v, want %v", err, readFailure)
	}
}

func TestValidTokenCharAndHeaderValueBoundaries(t *testing.T) {
	for _, value := range []string{
		"GET", "a", "z", "A", "Z", "0", "9", "!#$%&'*+-.^_`|~",
	} {
		if !validToken(value) {
			t.Errorf("validToken(%q) = false, want true", value)
		}
	}
	for _, value := range []string{"", "GET POST", "{", "[", ":", "/", "\x7f"} {
		if validToken(value) {
			t.Errorf("validToken(%q) = true, want false", value)
		}
	}

	charCases := []struct {
		char byte
		want bool
	}{
		{'a', true},
		{'z', true},
		{'{', false},
		{'A', true},
		{'Z', true},
		{'[', false},
		{'0', true},
		{'9', true},
		{':', false},
		{'/', false},
		{'!', true},
		{'~', true},
		{' ', false},
		{0x7f, false},
	}
	for _, tc := range charCases {
		if got := isTokenChar(tc.char); got != tc.want {
			t.Errorf("isTokenChar(%q) = %v, want %v", tc.char, got, tc.want)
		}
	}

	headerValueCases := []struct {
		name  string
		value string
		want  bool
	}{
		{name: "empty", value: "", want: true},
		{name: "tab", value: "a\tb", want: true},
		{name: "only tab", value: "\t", want: true},
		{name: "space", value: " ", want: true},
		{name: "nul", value: "a\x00b", want: false},
		{name: "unit separator", value: "\x1f", want: false},
		{name: "space boundary", value: "\x20", want: true},
		{name: "delete", value: "\x7f", want: false},
		{name: "tilde", value: "~", want: true},
		{name: "high byte", value: "\x80", want: true},
		{name: "tab then control", value: "\t\x1f", want: false},
	}
	for _, tc := range headerValueCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := validHeaderValue(tc.value); got != tc.want {
				t.Errorf("validHeaderValue(%q) = %v, want %v", tc.value, got, tc.want)
			}
		})
	}
}

func TestBuildRequestHeadersTrimsValuesAndRejectsMalformed(t *testing.T) {
	headers, err := buildRequestHeaders(headerValueList{
		"X-Trim: \t padded \t ",
		"X-Dup: one",
		"X-Dup: two",
	})
	if err != nil {
		t.Fatalf("buildRequestHeaders: %v", err)
	}
	if got := headers.Get("X-Trim"); got != "padded" {
		t.Errorf("X-Trim = %q, want %q", got, "padded")
	}
	if got, want := headers.Values("X-Dup"), []string{"one", "two"}; !slices.Equal(got, want) {
		t.Errorf("X-Dup = %q, want %q", got, want)
	}

	for _, raw := range []string{"NoColon", "Bad Name: value", "X-Test: bad\r\nvalue", ": value"} {
		if _, err := buildRequestHeaders(headerValueList{raw}); !errors.Is(err, errInvalidRequest) {
			t.Errorf("buildRequestHeaders(%q) error = %v, want %v", raw, err, errInvalidRequest)
		}
	}
}

func TestNewGuestRequestRejectsInvalidRequests(t *testing.T) {
	ctx := context.Background()
	headers := http.Header{"X-Test": {"hello"}}
	cases := []struct {
		name   string
		method string
		target string
	}{
		{name: "empty method", method: "", target: "http://example.test/"},
		{name: "invalid method token", method: "GET POST", target: "http://example.test/"},
		{name: "malformed url", method: http.MethodGet, target: "http://[::1"},
		{name: "unsupported scheme", method: http.MethodGet, target: "ftp://example.test/"},
		{name: "missing host", method: http.MethodGet, target: "http:///path"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			request, err := newGuestRequest(ctx, tc.method, tc.target, headers, nil)
			if err == nil || !errors.Is(err, errInvalidRequest) {
				t.Errorf("newGuestRequest error = %v, want %v", err, errInvalidRequest)
			}
			if request != nil {
				t.Errorf("newGuestRequest request = %v, want nil", request)
			}
		})
	}

	request, err := newGuestRequest(
		ctx,
		http.MethodPost,
		"HTTP://example.test/path",
		headers,
		strings.NewReader("body"),
	)
	if err != nil {
		t.Fatalf("newGuestRequest valid: %v", err)
	}
	if request.Method != http.MethodPost {
		t.Errorf("method = %q, want %q", request.Method, http.MethodPost)
	}
	if request.URL.Host != "example.test" {
		t.Errorf("host = %q, want example.test", request.URL.Host)
	}
	if got := request.Header.Get("X-Test"); got != "hello" {
		t.Errorf("X-Test = %q, want hello", got)
	}
}

type testNetError struct{ timeout bool }

func (e testNetError) Error() string   { return "net error" }
func (e testNetError) Timeout() bool   { return e.timeout }
func (e testNetError) Temporary() bool { return false }

type nonTimeoutError struct{ err error }

func (e nonTimeoutError) Error() string   { return "wrapper: " + e.err.Error() }
func (e nonTimeoutError) Timeout() bool   { return false }
func (e nonTimeoutError) Temporary() bool { return false }
func (e nonTimeoutError) Unwrap() error   { return e.err }

func TestRequestContextTimeoutBoundary(t *testing.T) {
	ctx, cancel := requestContext(0)
	cancel()
	if _, hasDeadline := ctx.Deadline(); hasDeadline {
		t.Error("requestContext(0) has a deadline, want none")
	}

	ctx, cancel = requestContext(time.Nanosecond)
	defer cancel()
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		t.Error("requestContext(1ns) has no deadline, want one")
	}
}

func TestIsTimeoutErrorAndIsConnectError(t *testing.T) {
	timeoutCases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{name: "bare deadline exceeded", err: context.DeadlineExceeded, want: true},
		{name: "wrapped deadline exceeded", err: fmt.Errorf("wrap: %w", context.DeadlineExceeded), want: true},
		{
			name: "deadline exceeded behind a non-timeout wrapper",
			err:  nonTimeoutError{err: context.DeadlineExceeded},
			want: true,
		},
		{name: "timeout net error", err: testNetError{timeout: true}, want: true},
		{name: "non-timeout net error", err: testNetError{timeout: false}, want: false},
		{name: "plain error", err: errors.New("plain"), want: false},
	}
	for _, tc := range timeoutCases {
		t.Run("timeout/"+tc.name, func(t *testing.T) {
			if got := isTimeoutError(tc.err); got != tc.want {
				t.Errorf("isTimeoutError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}

	connectCases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{name: "bare connection refused", err: syscall.ECONNREFUSED, want: true},
		{name: "wrapped connection refused", err: fmt.Errorf("wrap: %w", syscall.ECONNREFUSED), want: true},
		{name: "dns error", err: &net.DNSError{Err: "no such host"}, want: true},
		{name: "wrapped dns error", err: fmt.Errorf("wrap: %w", &net.DNSError{Err: "no such host"}), want: true},
		{name: "dial op error", err: &net.OpError{Op: "dial", Err: errors.New("dial failure")}, want: true},
		{
			name: "remote op error",
			err:  &net.OpError{Op: "remote error", Err: errors.New("remote failure")},
			want: true,
		},
		{name: "read op error", err: &net.OpError{Op: "read", Err: errors.New("read failure")}, want: false},
		{name: "tls record header error", err: tls.RecordHeaderError{Msg: "bad record"}, want: true},
		{
			name: "tls certificate verification error",
			err:  &tls.CertificateVerificationError{Err: errors.New("bad certificate")},
			want: true,
		},
		{name: "plain error", err: errors.New("plain"), want: false},
	}
	for _, tc := range connectCases {
		t.Run("connect/"+tc.name, func(t *testing.T) {
			if got := isConnectError(tc.err); got != tc.want {
				t.Errorf("isConnectError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
