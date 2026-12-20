package main

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func runSSEForTest(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(append([]string{"sse"}, args...), strings.NewReader(""), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestSSEStreamsChunksBeforeEOF(t *testing.T) {
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseServer := func() {
		releaseOnce.Do(func() { close(release) })
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("response writer does not implement http.Flusher")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: first\n\n")
		flusher.Flush()
		<-release
		_, _ = io.WriteString(w, "data: second\n\n")
		flusher.Flush()
	}))
	defer server.Close()
	defer releaseServer()

	stdout := newSignalingWriter()
	var stderr bytes.Buffer
	result := make(chan int, 1)
	go func() {
		result <- runSSE([]string{server.URL}, strings.NewReader(""), stdout, &stderr)
	}()

	firstChunkDeadline := time.After(2 * time.Second)
	for !strings.Contains(stdout.String(), "data: first\n\n") {
		select {
		case <-stdout.writes:
		case <-firstChunkDeadline:
			releaseServer()
			t.Fatalf("first chunk was not streamed before server closed; got %q", stdout.String())
		}
	}
	if got := stdout.String(); got != "data: first\n\n" {
		releaseServer()
		t.Fatalf("streamed prefix = %q, want first chunk before EOF", got)
	}

	releaseServer()
	select {
	case code := <-result:
		if code != exitOK {
			t.Fatalf("exit = %d, want %d; stderr = %q", code, exitOK, stderr.String())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("runSSE did not finish after the server closed the stream")
	}
	if got := stdout.String(); got != "data: first\n\ndata: second\n\n" {
		t.Fatalf("stdout = %q, want both chunks verbatim", got)
	}
	if stderr.String() != "" {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestSSEHeadersAndNoFailOnSuccess(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("ALL_PROXY", "http://127.0.0.1:1")
	t.Setenv("NO_PROXY", "")

	type recordedRequest struct {
		method  string
		headers http.Header
		body    string
	}
	recorded := make(chan recordedRequest, 1)
	const stream = "event: message\ndata: hello\n\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		recorded <- recordedRequest{
			method:  r.Method,
			headers: r.Header.Clone(),
			body:    string(body),
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, stream)
	}))
	defer server.Close()

	code, stdout, stderr := runSSEForTest(t,
		"--header", "Authorization: Bearer token",
		"--header", "X-Custom: one",
		"--header", "X-Custom: two",
		server.URL,
	)
	if code != exitOK {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitOK, stderr)
	}
	if stderr != "" {
		t.Fatalf("stderr = %q, want empty", stderr)
	}
	if stdout != stream {
		t.Fatalf("stdout = %q, want %q", stdout, stream)
	}
	got := <-recorded
	if got.method != http.MethodGet {
		t.Fatalf("method = %q, want %q", got.method, http.MethodGet)
	}
	if got.body != "" {
		t.Fatalf("request body = %q, want empty", got.body)
	}
	if values := got.headers.Values("X-Custom"); len(values) != 2 || values[0] != "one" || values[1] != "two" {
		t.Fatalf("X-Custom headers = %q, want [one two]", values)
	}
	if got.headers.Get("Authorization") != "Bearer token" {
		t.Fatalf("Authorization = %q, want Bearer token", got.headers.Get("Authorization"))
	}
	if got.headers.Get("Accept-Encoding") != "" {
		t.Fatalf("Accept-Encoding = %q, want empty", got.headers.Get("Accept-Encoding"))
	}
}

func TestSSENon2xxExits5WithoutStreamingBody(t *testing.T) {
	const secretToken = "secret-oauth-code"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, "unavailable body")
	}))
	defer server.Close()

	code, stdout, stderr := runSSEForTest(t, server.URL+"/stream?code="+secretToken)
	if code != exitHTTPStatus {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, exitHTTPStatus, stderr)
	}
	if stdout != "" {
		t.Fatalf("stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, "HTTP status 503") {
		t.Fatalf("stderr = %q, want HTTP status 503", stderr)
	}
	if strings.Contains(stderr, "unavailable body") || strings.Contains(stderr, secretToken) ||
		strings.Contains(stderr, server.URL) {
		t.Fatalf("stderr = %q leaked body or request URL", stderr)
	}
}

func TestSSETimeoutExits4WithoutLeakingURL(t *testing.T) {
	const secretToken = "secret-oauth-code"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("response writer does not implement http.Flusher")
			return
		}
		_, _ = io.WriteString(w, "data: partial\n\n")
		flusher.Flush()
		<-r.Context().Done()
	}))
	defer server.Close()

	code, _, stderr := runSSEForTest(t,
		"--timeout", "100ms",
		server.URL+"/stream?code="+secretToken,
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

func TestSSEConnectFailureExits3(t *testing.T) {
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

	code, stdout, stderr := runSSEForTest(t, "http://"+address+"/stream?code="+secretToken)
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

func TestSSEDoesNotFollowRedirectOrParseFrames(t *testing.T) {
	t.Run("redirect", func(t *testing.T) {
		var targetHits atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/target" {
				targetHits.Add(1)
				_, _ = io.WriteString(w, "data: target\n\n")
				return
			}
			w.Header().Set("Location", "/target")
			w.WriteHeader(http.StatusFound)
			_, _ = io.WriteString(w, "redirect body")
		}))
		defer server.Close()

		code, stdout, stderr := runSSEForTest(t, server.URL+"/start")
		if code != exitHTTPStatus {
			t.Fatalf("exit = %d, want %d; stderr = %q", code, exitHTTPStatus, stderr)
		}
		if stdout != "" {
			t.Fatalf("stdout = %q, want empty", stdout)
		}
		if hits := targetHits.Load(); hits != 0 {
			t.Fatalf("redirect target hits = %d, want 0", hits)
		}
		if !strings.Contains(stderr, "HTTP status 302") {
			t.Fatalf("stderr = %q, want HTTP status 302", stderr)
		}
		if strings.Contains(stderr, "redirect body") {
			t.Fatalf("stderr = %q leaked response body", stderr)
		}
	})

	t.Run("raw frames", func(t *testing.T) {
		const stream = "event: custom\nevent: overlapping\ndata: line one\ndata: line two\n:comment\n\nretry: 1000\n\n"
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, stream)
		}))
		defer server.Close()

		code, stdout, stderr := runSSEForTest(t, server.URL)
		if code != exitOK {
			t.Fatalf("exit = %d, want %d; stderr = %q", code, exitOK, stderr)
		}
		if stdout != stream {
			t.Fatalf("stdout = %q, want raw stream %q", stdout, stream)
		}
		if stderr != "" {
			t.Fatalf("stderr = %q, want empty", stderr)
		}
	})
}

func TestSSEWriteFailureExits1(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "data: body\n\n")
	}))
	defer server.Close()

	var stderr bytes.Buffer
	code := runSSE([]string{server.URL}, strings.NewReader(""), failingWriter{}, &stderr)
	if code != exitFailure {
		t.Fatalf("exit = %d, want %d", code, exitFailure)
	}
	if !strings.Contains(stderr.String(), "request failed") {
		t.Fatalf("stderr = %q, want request failed", stderr.String())
	}
}

func TestSSEFlagHelpAndParseErrorsWriteToStderr(t *testing.T) {
	t.Run("help prints usage without invalid request", func(t *testing.T) {
		code, stdout, stderr := runSSEForTest(t, "--help")
		if code != exitUsage {
			t.Fatalf("exit = %d, want %d", code, exitUsage)
		}
		if stdout != "" {
			t.Errorf("stdout = %q, want empty", stdout)
		}
		if !strings.Contains(stderr, "Usage of sse:") {
			t.Errorf("stderr = %q, want flag usage", stderr)
		}
		if strings.Contains(stderr, "invalid request") {
			t.Errorf("stderr = %q, help must not report an invalid request", stderr)
		}
	})

	t.Run("unknown flag reports the flag error and invalid request", func(t *testing.T) {
		code, stdout, stderr := runSSEForTest(t, "--bogus", "http://127.0.0.1:1/stream")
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

func TestSSERejectsInvalidArguments(t *testing.T) {
	const secretToken = "secret-oauth-code"
	validURL := "http://127.0.0.1:1/stream?code=" + secretToken
	tests := []struct {
		name string
		args []string
	}{
		{
			name: "header without colon and valid token name",
			args: []string{"--header", "X-NoColon", validURL},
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
			name: "non-http scheme",
			args: []string{"ftp://example.com/stream?code=" + secretToken},
		},
		{
			name: "missing host",
			args: []string{"http:///stream?code=" + secretToken},
		},
		{
			name: "malformed url",
			args: []string{"http://[::1/stream?code=" + secretToken},
		},
		{
			name: "missing url",
			args: []string{"--timeout", "1s"},
		},
		{
			name: "multiple urls",
			args: []string{validURL, validURL},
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
			code, stdout, stderr := runSSEForTest(t, tt.args...)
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

type signalingWriter struct {
	mu     sync.Mutex
	buffer bytes.Buffer
	writes chan struct{}
}

func newSignalingWriter() *signalingWriter {
	return &signalingWriter{writes: make(chan struct{}, 16)}
}

func (w *signalingWriter) Write(data []byte) (int, error) {
	w.mu.Lock()
	written, err := w.buffer.Write(data)
	w.mu.Unlock()
	select {
	case w.writes <- struct{}{}:
	default:
	}
	return written, err
}

func (w *signalingWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buffer.String()
}
