package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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
		method  string
		headers http.Header
		body    string
	}
	recorded := make(chan recordedRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		recorded <- recordedRequest{
			method:  r.Method,
			headers: r.Header.Clone(),
			body:    string(body),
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
			name: "negative timeout",
			args: []string{"--timeout", "-1s", validURL},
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
