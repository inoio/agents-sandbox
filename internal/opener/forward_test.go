package opener

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// freePort returns a loopback port that is free right now.
func freePort(t *testing.T) int {
	t.Helper()
	//testenv:allow binds loopback to drive the real forwarder
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

// guestResponseFromRaw parses a test's HTTP/1.1 response string into the typed
// guest response the opener seam carries.
func guestResponseFromRaw(raw string) (GuestResponse, error) {
	response, err := http.ReadResponse(bufio.NewReader(bytes.NewReader([]byte(raw))), nil)
	if err != nil {
		return GuestResponse{}, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return GuestResponse{}, err
	}
	return GuestResponse{Status: response.StatusCode, Header: response.Header, Body: body}, nil
}

// recordingFetcher answers every in-guest fetch with response and records the
// requested URLs.
type recordingFetcher struct {
	mutex    sync.Mutex
	urls     []string
	response string
	err      error
}

func (f *recordingFetcher) fetch(_ context.Context, url string) (GuestResponse, error) {
	f.mutex.Lock()
	defer f.mutex.Unlock()
	f.urls = append(f.urls, url)
	if f.err != nil {
		return GuestResponse{}, f.err
	}
	return guestResponseFromRaw(f.response)
}

func (f *recordingFetcher) fetched() []string {
	f.mutex.Lock()
	defer f.mutex.Unlock()
	return append([]string(nil), f.urls...)
}

// noRedirectClient keeps redirects visible to the test instead of following them.
var noRedirectClient = &http.Client{
	Timeout:       5 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func TestForwarderReplaysCallbackInGuestAndRelaysResponse(t *testing.T) {
	port := freePort(t)
	fetcher := &recordingFetcher{
		response: "HTTP/1.1 302 Found\r\nLocation: https://platform.claude.com/oauth/code/success\r\nSet-Cookie: a=b\r\nContent-Length: 4\r\n\r\ndone",
	}
	forwarder := NewCallbackForwarder(fetcher.fetch)
	ctx := t.Context()
	if err := forwarder.Forward(ctx, LoopbackRedirect{Port: port, Path: "/callback"}); err != nil {
		t.Fatalf("Forward: %v", err)
	}

	response, err := noRedirectClient.Get(fmt.Sprintf("http://localhost:%d/callback?code=secret&state=s", port))
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()

	if response.StatusCode != http.StatusFound ||
		response.Header.Get("Location") != "https://platform.claude.com/oauth/code/success" {
		t.Fatalf("status %d, headers %v", response.StatusCode, response.Header)
	}
	if string(body) != "done" {
		t.Fatalf("body %q", body)
	}
	if response.Header.Get("Set-Cookie") != "" {
		t.Fatal("guest Set-Cookie must not reach the host's localhost cookies")
	}
	if response.Header.Get("Content-Security-Policy") != "sandbox; default-src 'none'" {
		t.Fatalf("guest page policy must block scripts and subresources: %v", response.Header)
	}
	want := fmt.Sprintf("http://127.0.0.1:%d/callback?code=secret&state=s", port)
	if got := fetcher.fetched(); len(got) != 1 || got[0] != want {
		t.Fatalf("fetched %q, want %q", got, want)
	}
	waitForPortRelease(t, port)
}

// TestForwarderRelaysChunkedGuestResponse covers a guest server that streams
// its page: the session adapter has already decoded the chunked body into the
// typed response, and the relay writes that body verbatim.
func TestForwarderRelaysChunkedGuestResponse(t *testing.T) {
	port := freePort(t)
	fetcher := &recordingFetcher{
		response: "HTTP/1.1 200 OK\r\nContent-Type: text/html\r\nTransfer-Encoding: chunked\r\n\r\n" +
			"6\r\n<p>ok \r\n5\r\nlogin\r\n0\r\n\r\n",
	}
	forwarder := NewCallbackForwarder(fetcher.fetch)
	if err := forwarder.Forward(t.Context(), LoopbackRedirect{Port: port, Path: "/callback"}); err != nil {
		t.Fatalf("Forward: %v", err)
	}
	response, err := noRedirectClient.Get(fmt.Sprintf("http://127.0.0.1:%d/callback?code=c", port))
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusOK || string(body) != "<p>ok login" ||
		response.Header.Get("Content-Type") != "text/html" {
		t.Fatalf("status %d, body %q, headers %v", response.StatusCode, body, response.Header)
	}
}

func TestForwarderRefusesPortTakenOnIPv6Loopback(t *testing.T) {
	//testenv:allow binds loopback to drive the real forwarder
	occupied, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Skip("no IPv6 loopback on this machine")
	}
	defer occupied.Close()
	port := occupied.Addr().(*net.TCPAddr).Port
	forwarder := NewCallbackForwarder((&recordingFetcher{}).fetch)
	if err := forwarder.Forward(t.Context(), LoopbackRedirect{Port: port, Path: "/"}); err == nil {
		t.Fatal("expected error when ::1 is taken")
	} else if !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("err = %v, want it to wrap EADDRINUSE", err)
	}
	waitForPortRelease(t, port)
}

func TestForwarderAnswersOtherPathsLocally(t *testing.T) {
	port := freePort(t)
	fetcher := &recordingFetcher{response: "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n"}
	forwarder := NewCallbackForwarder(fetcher.fetch)
	ctx := t.Context()
	if err := forwarder.Forward(ctx, LoopbackRedirect{Port: port, Path: "/callback"}); err != nil {
		t.Fatalf("Forward: %v", err)
	}

	for _, request := range []struct{ method, path string }{{http.MethodGet, "/favicon.ico"}, {http.MethodPost, "/callback"}} {
		httpRequest, _ := http.NewRequest(request.method, fmt.Sprintf("http://127.0.0.1:%d%s", port, request.path), nil)
		response, err := noRedirectClient.Do(httpRequest)
		if err != nil {
			t.Fatalf("%s %s: %v", request.method, request.path, err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusNotFound {
			t.Fatalf("%s %s: status %d, want 404", request.method, request.path, response.StatusCode)
		}
	}
	if got := fetcher.fetched(); len(got) != 0 {
		t.Fatalf("forwarded %q, want nothing", got)
	}
}

func TestForwarderReportsGuestFailureAsBadGateway(t *testing.T) {
	port := freePort(t)
	fetcher := &recordingFetcher{err: errors.New("guest helper connect failed")}
	forwarder := NewCallbackForwarder(fetcher.fetch)
	ctx := t.Context()
	if err := forwarder.Forward(ctx, LoopbackRedirect{Port: port, Path: "/cb"}); err != nil {
		t.Fatalf("Forward: %v", err)
	}
	response, err := noRedirectClient.Get(fmt.Sprintf("http://127.0.0.1:%d/cb?code=x", port))
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusBadGateway || strings.Contains(string(body), "code=x") {
		t.Fatalf("status %d, body %q", response.StatusCode, body)
	}
}

func TestForwarderRefusesPortInUseOnHost(t *testing.T) {
	//testenv:allow binds loopback to drive the real forwarder
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	forwarder := NewCallbackForwarder((&recordingFetcher{}).fetch)
	port := occupied.Addr().(*net.TCPAddr).Port
	err = forwarder.Forward(context.Background(), LoopbackRedirect{Port: port, Path: "/"})
	if err == nil {
		t.Fatal("expected error for a port in use")
	}
	if !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("err = %v, want it to wrap EADDRINUSE", err)
	}
}

func TestForwarderReusesActiveForwardForSamePort(t *testing.T) {
	port := freePort(t)
	forwarder := NewCallbackForwarder((&recordingFetcher{}).fetch)
	ctx := t.Context()
	redirect := LoopbackRedirect{Port: port, Path: "/callback"}
	if err := forwarder.Forward(ctx, redirect); err != nil {
		t.Fatalf("first Forward: %v", err)
	}
	if err := forwarder.Forward(ctx, redirect); err != nil {
		t.Fatalf("second Forward for a retried login: %v", err)
	}
}

// TestForwarderReusesActiveForwardWithFullExtendBuffer covers the non-blocking
// extend signal when a forward is reused faster than its lifetime goroutine
// drains the buffer: the reuse must not block. A forward whose lifetime
// goroutine has already exited (it stays in active until shutdown finishes) is
// the shape that fills the buffer.
func TestForwarderReusesActiveForwardWithFullExtendBuffer(t *testing.T) {
	port := freePort(t)
	forwarder := NewCallbackForwarder((&recordingFetcher{}).fetch)
	forwarder.active[port] = &activeForward{extend: make(chan struct{}, 1)}
	forwarder.active[port].extend <- struct{}{}

	if err := forwarder.Forward(t.Context(), LoopbackRedirect{Port: port, Path: "/callback"}); err != nil {
		t.Fatalf("Forward with a full extend buffer: %v", err)
	}
}

// TestForwarderServesReplacedCallbackPath covers a second login on the same
// port with a different path: it must replace the earlier forward's target, not
// keep serving the first path (which would 404 the new callback).
func TestForwarderServesReplacedCallbackPath(t *testing.T) {
	port := freePort(t)
	fetcher := &recordingFetcher{response: "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"}
	forwarder := NewCallbackForwarder(fetcher.fetch)
	ctx := t.Context()
	if err := forwarder.Forward(ctx, LoopbackRedirect{Port: port, Path: "/first"}); err != nil {
		t.Fatalf("first Forward: %v", err)
	}
	if err := forwarder.Forward(ctx, LoopbackRedirect{Port: port, Path: "/second"}); err != nil {
		t.Fatalf("second Forward: %v", err)
	}

	stale, err := noRedirectClient.Get(fmt.Sprintf("http://127.0.0.1:%d/first?code=c", port))
	if err != nil {
		t.Fatalf("GET first: %v", err)
	}
	stale.Body.Close()
	if stale.StatusCode != http.StatusNotFound {
		t.Fatalf("stale path status %d, want 404", stale.StatusCode)
	}

	fresh, err := noRedirectClient.Get(fmt.Sprintf("http://127.0.0.1:%d/second?code=c", port))
	if err != nil {
		t.Fatalf("GET second: %v", err)
	}
	body, _ := io.ReadAll(fresh.Body)
	fresh.Body.Close()
	if fresh.StatusCode != http.StatusOK || string(body) != "ok" {
		t.Fatalf("replaced path status %d, body %q", fresh.StatusCode, body)
	}
	want := fmt.Sprintf("http://127.0.0.1:%d/second?code=c", port)
	if got := fetcher.fetched(); len(got) != 1 || got[0] != want {
		t.Fatalf("fetched %q, want %q", got, want)
	}
	waitForPortRelease(t, port)
}

// TestForwarderKeepsReusedListenerWhenEarlierCallbackReturns covers a second
// login that reuses the listener while the first login's callback is still being
// replayed in the VM: the earlier callback's return must not close the listener
// the new login's browser still has to reach, or that callback would fail
// although the launcher reported success.
func TestForwarderKeepsReusedListenerWhenEarlierCallbackReturns(t *testing.T) {
	port := freePort(t)
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var mutex sync.Mutex
	calls := 0
	fetcher := func(_ context.Context, _ string) (GuestResponse, error) {
		mutex.Lock()
		calls++
		call := calls
		mutex.Unlock()
		if call == 1 {
			close(firstStarted)
			<-releaseFirst
		}
		response, err := guestResponseFromRaw("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
		return response, err
	}
	forwarder := NewCallbackForwarder(fetcher)
	ctx := t.Context()
	if err := forwarder.Forward(ctx, LoopbackRedirect{Port: port, Path: "/first"}); err != nil {
		t.Fatalf("first Forward: %v", err)
	}

	firstReturned := make(chan struct{})
	go func() {
		defer close(firstReturned)
		response, err := noRedirectClient.Get(fmt.Sprintf("http://127.0.0.1:%d/first?code=a", port))
		if err != nil {
			return
		}
		response.Body.Close()
	}()
	<-firstStarted

	// A new login reuses the listener on the same port with a new path while
	// the earlier callback is still occupying the first one.
	if err := forwarder.Forward(ctx, LoopbackRedirect{Port: port, Path: "/second"}); err != nil {
		t.Fatalf("second Forward: %v", err)
	}
	close(releaseFirst)
	<-firstReturned
	// Give the earlier callback's return time to close the reused listener
	// were it (wrongly) allowed to.
	time.Sleep(
		150 * time.Millisecond,
	) //testenv:allow a negative assertion: the returned callback's listener must stay open within the window

	response, err := noRedirectClient.Get(fmt.Sprintf("http://127.0.0.1:%d/second?code=b", port))
	if err != nil {
		t.Fatalf("GET new login callback after the earlier one returned: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusOK || string(body) != "ok" {
		t.Fatalf(
			"new login callback status %d, body %q; the earlier callback closed the reused listener",
			response.StatusCode,
			body,
		)
	}
	waitForPortRelease(t, port)
}

// fakeForwardTimer is a forwardTimer a test drives directly: reset signals on
// resetCh (so a test waits for a restart without real time) and records the
// duration it was reset to. It never fires on its own.
type fakeForwardTimer struct {
	resetCh chan struct{}
	mu      sync.Mutex
	last    time.Duration
}

func (t *fakeForwardTimer) channel() <-chan time.Time { return make(chan time.Time) }
func (t *fakeForwardTimer) stop()                     {}

func (t *fakeForwardTimer) reset(d time.Duration) {
	t.mu.Lock()
	t.last = d
	t.mu.Unlock()
	select {
	case t.resetCh <- struct{}{}:
	default:
	}
}

func (t *fakeForwardTimer) lastReset() time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.last
}

// TestForwarderRefreshesLifetimeOnReuse covers a login that replaces an
// abandoned one on the same port: the second login must get the full lifetime,
// not inherit the first's nearly expired deadline (which would close the
// listener while the new login is still underway). The timer is faked, so the
// restart is observed directly rather than by sleeping past the first deadline.
func TestForwarderRefreshesLifetimeOnReuse(t *testing.T) {
	port := freePort(t)
	fetcher := &recordingFetcher{response: "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"}
	forwarder := NewCallbackForwarder(fetcher.fetch)
	forwarder.lifetime = 400 * time.Millisecond

	timer := &fakeForwardTimer{resetCh: make(chan struct{}, 1)}
	origTimer := newForwardTimer
	newForwardTimer = func(time.Duration) forwardTimer { return timer }
	t.Cleanup(func() { newForwardTimer = origTimer })

	ctx := t.Context()
	if err := forwarder.Forward(ctx, LoopbackRedirect{Port: port, Path: "/first"}); err != nil {
		t.Fatalf("first Forward: %v", err)
	}
	// A later login reuses the forward and restarts its lifetime.
	if err := forwarder.Forward(ctx, LoopbackRedirect{Port: port, Path: "/second"}); err != nil {
		t.Fatalf("second Forward: %v", err)
	}
	select {
	case <-timer.resetCh:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("the reused forward did not restart the lifetime")
	}
	if got := timer.lastReset(); got != forwarder.lifetime {
		t.Errorf("lifetime restarted to %v, want the full %v", got, forwarder.lifetime)
	}
	response, err := noRedirectClient.Get(fmt.Sprintf("http://127.0.0.1:%d/second?code=c", port))
	if err != nil {
		t.Fatalf("GET after reuse: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusOK || string(body) != "ok" {
		t.Fatalf("status %d, body %q; the reused forward's deadline was not refreshed", response.StatusCode, body)
	}
	waitForPortRelease(t, port)
}

// TestForwarderBlocksUnsafeGuestRedirects guards the host-browser boundary: a
// guest callback must not redirect the browser to a local host or a
// non-web/relative target, which would reach another service on the host.
func TestForwarderBlocksUnsafeGuestRedirects(t *testing.T) {
	for _, location := range []string{
		"http://127.0.0.1:9999/admin",
		"http://localhost/admin",
		"http://[::1]:9999/",
		"http://2130706433/admin",
		"http://127.1/admin",
		"/relative",
		"javascript:alert(1)",
	} {
		t.Run(location, func(t *testing.T) {
			port := freePort(t)
			fetcher := &recordingFetcher{
				response: "HTTP/1.1 302 Found\r\nLocation: " + location + "\r\nContent-Length: 0\r\n\r\n",
			}
			forwarder := NewCallbackForwarder(fetcher.fetch)
			if err := forwarder.Forward(t.Context(), LoopbackRedirect{Port: port, Path: "/cb"}); err != nil {
				t.Fatalf("Forward: %v", err)
			}
			response, err := noRedirectClient.Get(fmt.Sprintf("http://127.0.0.1:%d/cb?code=c", port))
			if err != nil {
				t.Fatalf("GET: %v", err)
			}
			body, _ := io.ReadAll(response.Body)
			response.Body.Close()
			if response.StatusCode != http.StatusOK {
				t.Fatalf("status %d, want 200 local page", response.StatusCode)
			}
			if leaked := response.Header.Get("Location"); leaked != "" {
				t.Fatalf("blocked redirect leaked Location %q", leaked)
			}
			if got := response.Header.Get("Content-Security-Policy"); got != guestPagePolicy {
				t.Fatalf("Content-Security-Policy = %q, want %q", got, guestPagePolicy)
			}
			if got := response.Header.Get("X-Content-Type-Options"); got != "nosniff" {
				t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
			}
			if !strings.Contains(string(body), "blocked") {
				t.Fatalf("body %q, want a blocked-redirect notice", body)
			}
		})
	}
}

// TestForwarderBlocksWhenAnyGuestRedirectIsUnsafe covers a duplicated Location
// header: a safe first value must not let an unsafe second one through.
func TestForwarderBlocksWhenAnyGuestRedirectIsUnsafe(t *testing.T) {
	port := freePort(t)
	fetcher := &recordingFetcher{
		response: "HTTP/1.1 302 Found\r\n" +
			"Location: https://example.com/ok\r\n" +
			"Location: http://127.0.0.1:9/admin\r\n" +
			"Content-Length: 0\r\n\r\n",
	}
	forwarder := NewCallbackForwarder(fetcher.fetch)
	if err := forwarder.Forward(t.Context(), LoopbackRedirect{Port: port, Path: "/cb"}); err != nil {
		t.Fatalf("Forward: %v", err)
	}
	response, err := noRedirectClient.Get(fmt.Sprintf("http://127.0.0.1:%d/cb?code=c", port))
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusOK || response.Header.Get("Location") != "" {
		t.Fatalf("status %d, Location %q", response.StatusCode, response.Header.Get("Location"))
	}
	if !strings.Contains(string(body), "blocked") {
		t.Fatalf("body %q, want a blocked-redirect notice", body)
	}
}

func TestIsSafeRedirectLocation(t *testing.T) {
	for location, want := range map[string]bool{
		"https://platform.claude.com/oauth/code/success": true,
		"http://example.com/":                            true,
		"http://127.0.0.1:9999/x":                        false,
		"http://localhost/x":                             false,
		"http://[::1]:1/":                                false,
		"http://2130706433/x":                            false,
		"/relative":                                      false,
		"ftp://example.com/x":                            false,
		"":                                               false,
		"https://[::1":                                   false,
		"https://":                                       false,
	} {
		if got := isSafeRedirectLocation(location); got != want {
			t.Errorf("isSafeRedirectLocation(%q) = %v, want %v", location, got, want)
		}
	}
}

func TestForwarderClosesWhenContextEnds(t *testing.T) {
	port := freePort(t)
	forwarder := NewCallbackForwarder((&recordingFetcher{}).fetch)
	ctx, cancel := context.WithCancel(context.Background())
	if err := forwarder.Forward(ctx, LoopbackRedirect{Port: port, Path: "/callback"}); err != nil {
		t.Fatalf("Forward: %v", err)
	}
	cancel()
	waitForPortRelease(t, port)
}

func TestForwarderClosesAfterLifetime(t *testing.T) {
	port := freePort(t)
	forwarder := NewCallbackForwarder((&recordingFetcher{}).fetch)
	forwarder.lifetime = 20 * time.Millisecond
	if err := forwarder.Forward(context.Background(), LoopbackRedirect{Port: port, Path: "/callback"}); err != nil {
		t.Fatalf("Forward: %v", err)
	}
	waitForPortRelease(t, port)
}

// waitForPortRelease fails unless port becomes bindable again, which shows the
// forwarder stopped listening.
func waitForPortRelease(t *testing.T, port int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		//testenv:allow binds loopback to drive the real forwarder
		listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			listener.Close()
			return
		}
		time.Sleep(10 * time.Millisecond) //testenv:allow polls until the OS releases the port
	}
	t.Fatalf("port %d still in use", port)
}

func TestHostHandlerForwardsLoopbackRedirectThenOpens(t *testing.T) {
	port := freePort(t)
	var opened []string
	forwarder := NewCallbackForwarder((&recordingFetcher{}).fetch)
	handler := NewHostHandler(func(target string) error {
		opened = append(opened, target)
		return nil
	}, forwarder)
	ctx := t.Context()
	target := fmt.Sprintf(
		"https://claude.ai/oauth/authorize?redirect_uri=http%%3A%%2F%%2Flocalhost%%3A%d%%2Fcallback",
		port,
	)

	if err := handler(ctx, target); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if len(opened) != 1 || opened[0] != target {
		t.Fatalf("opened %q", opened)
	}
	//testenv:allow binds loopback to drive the real forwarder
	if listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
		listener.Close()
		t.Fatal("callback port is not being forwarded")
	}
}

func TestHostHandlerRefusesLoopbackRedirectWhenForwardFails(t *testing.T) {
	//testenv:allow binds loopback to drive the real forwarder
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	port := occupied.Addr().(*net.TCPAddr).Port
	handler := NewHostHandler(func(string) error {
		t.Fatal("must not open when the callback cannot be forwarded")
		return nil
	}, NewCallbackForwarder((&recordingFetcher{}).fetch))
	target := fmt.Sprintf("https://x.example/a?redirect_uri=http%%3A%%2F%%2F127.0.0.1%%3A%d%%2Fcb", port)
	err = handler(context.Background(), target)
	if !errors.Is(err, errLoopbackRedirect) {
		t.Fatalf("err = %v, want errLoopbackRedirect", err)
	}
	if !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("err = %v, want it to also carry the bind failure", err)
	}
}

// TestRelayResponseSetsSandboxHeaders covers the headers the relay adds to a
// guest page, which keep it from reaching another local service.
func TestRelayResponseSetsSandboxHeaders(t *testing.T) {
	recorder := httptest.NewRecorder()
	response := GuestResponse{
		Status: http.StatusOK,
		Header: http.Header{"Content-Type": []string{"text/html"}},
		Body:   []byte("hi"),
	}
	if _, err := relayResponse(recorder, response, 0); err != nil {
		t.Fatalf("relayResponse: %v", err)
	}
	if got := recorder.Header().Get("Content-Security-Policy"); got != guestPagePolicy {
		t.Fatalf("Content-Security-Policy = %q, want %q", got, guestPagePolicy)
	}
	if got := recorder.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if recorder.Code != http.StatusOK || recorder.Body.String() != "hi" {
		t.Fatalf("status %d, body %q", recorder.Code, recorder.Body.String())
	}
	if got := recorder.Header().Get("Content-Type"); got != "text/html" {
		t.Fatalf("Content-Type = %q, want text/html", got)
	}
}

// TestRelayResponseRejectsUnsafeRedirect covers the typed relay's redirect
// filter: a loopback Location is replaced with the local notice.
func TestRelayResponseRejectsUnsafeRedirect(t *testing.T) {
	recorder := httptest.NewRecorder()
	response := GuestResponse{
		Status: http.StatusFound,
		Header: http.Header{"Location": []string{"http://127.0.0.1:9999/admin"}},
	}
	followUpPath, err := relayResponse(recorder, response, 1455)
	if err != nil {
		t.Fatalf("relayResponse: %v", err)
	}
	if followUpPath != "" {
		t.Fatalf("followUpPath = %q, want empty", followUpPath)
	}
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d, want 200 local page", recorder.Code)
	}
	if leaked := recorder.Header().Get("Location"); leaked != "" {
		t.Fatalf("blocked redirect leaked Location %q", leaked)
	}
	if !strings.Contains(recorder.Body.String(), "blocked") {
		t.Fatalf("body %q, want a blocked-redirect notice", recorder.Body.String())
	}
}

// stubListenTCP makes binding ::1 fail with ipv6Err and binds everything else
// for real.
func stubListenTCP(t *testing.T, ipv6Err error) {
	t.Helper()
	original := listenTCP
	listenTCP = func(ctx context.Context, address string) (net.Listener, error) {
		if strings.HasPrefix(address, "[::1]") {
			return nil, ipv6Err
		}
		return original(ctx, address)
	}
	t.Cleanup(func() { listenTCP = original })
}

func TestForwarderWorksWithoutIPv6Loopback(t *testing.T) {
	stubListenTCP(t, errors.New("cannot assign requested address"))
	port := freePort(t)
	fetcher := &recordingFetcher{response: "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"}
	forwarder := NewCallbackForwarder(fetcher.fetch)
	if err := forwarder.Forward(t.Context(), LoopbackRedirect{Port: port, Path: "/"}); err != nil {
		t.Fatalf("Forward without IPv6: %v", err)
	}
	// The IPv4 listener must still serve: without it the host browser resolves
	// localhost to 127.0.0.1 and reaches nothing.
	response, err := noRedirectClient.Get(fmt.Sprintf("http://127.0.0.1:%d/?code=c", port))
	if err != nil {
		t.Fatalf("GET without IPv6: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusOK || string(body) != "ok" {
		t.Fatalf("status %d, body %q", response.StatusCode, body)
	}
}

func TestForwarderRebindsAfterLifetimeCloses(t *testing.T) {
	port := freePort(t)
	fetcher := &recordingFetcher{response: "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"}
	forwarder := NewCallbackForwarder(fetcher.fetch)
	forwarder.lifetime = 20 * time.Millisecond
	if err := forwarder.Forward(context.Background(), LoopbackRedirect{Port: port, Path: "/first"}); err != nil {
		t.Fatalf("first Forward: %v", err)
	}
	waitForPortRelease(t, port)

	// The closed forward must be dropped from active and release the mutex, or
	// the next login can neither bind the port nor proceed.
	done := make(chan error, 1)
	go func() {
		done <- forwarder.Forward(context.Background(), LoopbackRedirect{Port: port, Path: "/second"})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("second Forward: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Forward blocked: the closed forward did not release the mutex")
	}
	response, err := noRedirectClient.Get(fmt.Sprintf("http://127.0.0.1:%d/second?code=c", port))
	if err != nil {
		t.Fatalf("GET after rebind: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusOK || string(body) != "ok" {
		t.Fatalf("status %d, body %q; the port was not rebound", response.StatusCode, body)
	}
}

func TestForwarderReleasesIPv4WhenIPv6PortIsTaken(t *testing.T) {
	stubListenTCP(t, fmt.Errorf("listen: %w", syscall.EADDRINUSE))
	port := freePort(t)
	forwarder := NewCallbackForwarder((&recordingFetcher{}).fetch)
	if err := forwarder.Forward(t.Context(), LoopbackRedirect{Port: port, Path: "/"}); err == nil {
		t.Fatal("expected error when ::1 is taken")
	} else if !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("err = %v, want it to wrap EADDRINUSE", err)
	}
	waitForPortRelease(t, port)
}

// TestRetireKeepsAForwardExtendedAfterItsTimerFired covers the race between a
// retried login and an expiring forward: an extension that arrived while the
// lifetime goroutine was already retiring keeps the forward alive.
func TestRetireKeepsAForwardExtendedAfterItsTimerFired(t *testing.T) {
	port := freePort(t)
	forwarder := NewCallbackForwarder((&recordingFetcher{}).fetch)
	forwarder.lifetime = time.Hour
	// Register the forward directly instead of calling Forward: Forward starts
	// its own lifetime goroutine, which would race this test's retire call for
	// the extend signal below and could consume it, leaving retire to close the
	// forward. This test drives retire itself.
	forward := &activeForward{
		redirect: LoopbackRedirect{Port: port, Path: "/cb"},
		extend:   make(chan struct{}, 1),
	}
	forwarder.mutex.Lock()
	forwarder.active[port] = forward
	forwarder.mutex.Unlock()
	forward.extend <- struct{}{}

	timer := &fakeForwardTimer{resetCh: make(chan struct{}, 1)}
	if forwarder.retire(t.Context(), t.Context(), forward, &http.Server{}, port, timer) {
		t.Fatal("retire closed a forward that was extended")
	}
	select {
	case <-timer.resetCh:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("retire kept the forward but did not restart its lifetime timer")
	}
	if got := timer.lastReset(); got != forwarder.lifetime {
		t.Errorf("lifetime restarted to %v, want the full %v", got, forwarder.lifetime)
	}
	forwarder.mutex.Lock()
	_, stillActive := forwarder.active[port]
	forwarder.mutex.Unlock()
	if !stillActive {
		t.Fatal("extended forward was dropped from active")
	}
}

// TestRealForwardTimerResetRearms pins the production timer adapter's reset: a
// reset moves the timer's deadline onto its channel, so forwardLifetime's reuse
// refresh actually extends the wait rather than leaving the old deadline running.
func TestRealForwardTimerResetRearms(t *testing.T) {
	timer := newForwardTimer(time.Hour)
	defer timer.stop()
	timer.reset(time.Millisecond)
	select {
	case <-timer.channel():
	case <-time.After(200 * time.Millisecond):
		t.Fatal("reset did not re-arm the timer onto its channel")
	}
}

// pathFetcher answers each in-guest fetch by the request path and records the
// requested URLs.
type pathFetcher struct {
	mutex     sync.Mutex
	urls      []string
	responses map[string]string
}

func (f *pathFetcher) fetch(_ context.Context, guestURL string) (GuestResponse, error) {
	f.mutex.Lock()
	defer f.mutex.Unlock()
	f.urls = append(f.urls, guestURL)
	for path, response := range f.responses {
		if strings.Contains(guestURL, path+"?") {
			return guestResponseFromRaw(response)
		}
	}
	return guestResponseFromRaw("HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\n\r\n")
}

func (f *pathFetcher) fetched() []string {
	f.mutex.Lock()
	defer f.mutex.Unlock()
	return append([]string(nil), f.urls...)
}

func getWithoutRedirect(t *testing.T, address string) (*http.Response, string) {
	t.Helper()
	response, err := noRedirectClient.Get(address)
	if err != nil {
		t.Fatalf("GET %s: %v", address, err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	return response, string(body)
}

// TestForwarderFollowsGuestRedirectToItsOwnPort covers codex's login: its
// callback saves the tokens and redirects to /success on the same loopback
// port, and the login finishes only once that page is fetched. The redirect
// lands on the forwarder's own listener, so it is relayed and the follow-up
// request is replayed in the guest before the forward closes.
func TestForwarderFollowsGuestRedirectToItsOwnPort(t *testing.T) {
	port := freePort(t)
	successLocation := fmt.Sprintf("http://localhost:%d/success?id_token=t", port)
	fetcher := &pathFetcher{responses: map[string]string{
		"/auth/callback": "HTTP/1.1 302 Found\r\nLocation: " + successLocation + "\r\nContent-Length: 0\r\n\r\n",
		"/success":       "HTTP/1.1 200 OK\r\nContent-Type: text/html\r\nContent-Length: 9\r\n\r\nsigned in",
	}}
	forwarder := NewCallbackForwarder(fetcher.fetch)
	if err := forwarder.Forward(t.Context(), LoopbackRedirect{Port: port, Path: "/auth/callback"}); err != nil {
		t.Fatalf("Forward: %v", err)
	}

	response, _ := getWithoutRedirect(t, fmt.Sprintf("http://127.0.0.1:%d/auth/callback?code=c&state=s", port))
	if response.StatusCode != http.StatusFound || response.Header.Get("Location") != successLocation {
		t.Fatalf("callback: status %d, Location %q, want 302 to %q",
			response.StatusCode, response.Header.Get("Location"), successLocation)
	}

	response, body := getWithoutRedirect(t, successLocation)
	if response.StatusCode != http.StatusOK || body != "signed in" {
		t.Fatalf("success page: status %d, body %q", response.StatusCode, body)
	}
	want := []string{
		fmt.Sprintf("http://127.0.0.1:%d/auth/callback?code=c&state=s", port),
		fmt.Sprintf("http://127.0.0.1:%d/success?id_token=t", port),
	}
	if got := fetcher.fetched(); len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("fetched %q, want %q", got, want)
	}
	waitForPortRelease(t, port)
}

// TestForwarderServesOnlyTheRedirectedFollowUpPath guards that a same-port
// redirect opens exactly its own path: other paths stay local 404s.
func TestForwarderServesOnlyTheRedirectedFollowUpPath(t *testing.T) {
	port := freePort(t)
	fetcher := &pathFetcher{responses: map[string]string{
		"/cb": fmt.Sprintf(
			"HTTP/1.1 302 Found\r\nLocation: http://127.0.0.1:%d/success\r\nContent-Length: 0\r\n\r\n",
			port,
		),
	}}
	forwarder := NewCallbackForwarder(fetcher.fetch)
	if err := forwarder.Forward(t.Context(), LoopbackRedirect{Port: port, Path: "/cb"}); err != nil {
		t.Fatalf("Forward: %v", err)
	}
	getWithoutRedirect(t, fmt.Sprintf("http://127.0.0.1:%d/cb?code=c", port))

	response, _ := getWithoutRedirect(t, fmt.Sprintf("http://127.0.0.1:%d/admin", port))
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("unrelated path: status %d, want 404", response.StatusCode)
	}
	if got := fetcher.fetched(); len(got) != 1 {
		t.Fatalf("fetched %q, want only the callback", got)
	}
}

func TestOwnPortFollowUpPath(t *testing.T) {
	for _, tt := range []struct {
		location string
		wantPath string
		wantOK   bool
	}{
		{"http://localhost:1455/success?x=1", "/success", true},
		{"http://127.0.0.1:1455/success", "/success", true},
		{"http://[::1]:1455/", "/", true},
		{"http://localhost:1455", "/", true},
		{"https://localhost:1455/success", "", false},
		{"http://localhost:1456/success", "", false},
		{"http://localhost/success", "", false},
		{"http://example.com:1455/success", "", false},
		{"/success", "", false},
		{"http://[::1", "", false},
	} {
		path, ok := ownPortFollowUpPath(tt.location, 1455)
		if path != tt.wantPath || ok != tt.wantOK {
			t.Errorf("ownPortFollowUpPath(%q) = %q, %v, want %q, %v", tt.location, path, ok, tt.wantPath, tt.wantOK)
		}
	}
}
