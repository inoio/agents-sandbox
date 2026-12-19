package main

import (
	"bytes"
	"compress/gzip"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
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
	listener, err := net.Listen("tcp", "127.0.0.1:0")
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
