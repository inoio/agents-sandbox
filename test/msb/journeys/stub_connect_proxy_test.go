package journeys

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// proxyAnswerTimeout bounds one exchange with the proxy.
const proxyAnswerTimeout = 10 * time.Second

// closedLoopbackAddress is a loopback address whose listener was just closed.
func closedLoopbackAddress(t *testing.T) string {
	t.Helper()
	//testenv:allow a listener opened only to learn a port nothing listens on
	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", net.JoinHostPort(stubLoopback, "0"))
	if err != nil {
		t.Fatal(err)
	}
	if err = listener.Close(); err != nil {
		t.Fatal(err)
	}
	return listener.Addr().String()
}

// askProxy sends one request line's method and target to the proxy and returns
// its status.
func askProxy(t *testing.T, proxy, method, target string) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), proxyAnswerTimeout)
	defer cancel()
	connection, err := new(net.Dialer).DialContext(ctx, "tcp", proxy)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = connection.Close() }()
	if err = connection.SetDeadline(time.Now().Add(proxyAnswerTimeout)); err != nil {
		t.Fatal(err)
	}
	if _, err = connection.Write(
		[]byte(method + " " + target + " HTTP/1.1\r\nHost: proxied\r\n\r\n"),
	); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(connection), &http.Request{Method: method})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	return response.StatusCode
}

func TestConnectProxyRefusesWhatItDoesNotLeadToTheStub(t *testing.T) {
	// Not parallel: the dial-failure case uses a port the test just released,
	// which another parallel test could acquire first.
	proxy, err := startConnectProxy(t, closedLoopbackAddress(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, refused := range []struct {
		method, target string
		status         int
	}{
		{http.MethodGet, "/", http.StatusMethodNotAllowed},
		{http.MethodConnect, "192.0.2.1:22", http.StatusForbidden},
		{http.MethodConnect, "192.0.2.1", http.StatusForbidden},
		// Nothing listens on the upstream.
		{http.MethodConnect, "192.0.2.1:443", http.StatusBadGateway},
	} {
		if status := askProxy(t, proxy, refused.method, refused.target); status != refused.status {
			t.Errorf("%s %s = %d, want %d", refused.method, refused.target, status, refused.status)
		}
	}
}

// loopbackUpstream accepts one connection, hands it to serve, and closes it.
func loopbackUpstream(t *testing.T, serve func(net.Conn)) string {
	t.Helper()
	//testenv:allow a loopback upstream for the proxy under test
	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", net.JoinHostPort(stubLoopback, "0"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		connection, err := listener.Accept()
		if err != nil {
			return
		}
		defer func() { _ = connection.Close() }()
		if connection.SetDeadline(time.Now().Add(proxyAnswerTimeout)) == nil {
			serve(connection)
		}
	}()
	return listener.Addr().String()
}

func TestConnectProxyCarriesBothDirectionsUntilOneEnds(t *testing.T) {
	t.Parallel()
	upstream := loopbackUpstream(t, func(connection net.Conn) {
		asked := make([]byte, len("ping"))
		if _, err := io.ReadFull(connection, asked); err == nil {
			_, _ = io.WriteString(connection, string(asked)+"-pong")
		}
	})
	proxy, err := startConnectProxy(t, upstream)
	if err != nil {
		t.Fatal(err)
	}
	connection, err := new(net.Dialer).DialContext(t.Context(), "tcp", proxy)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = connection.Close() }()
	if err = connection.SetDeadline(time.Now().Add(proxyAnswerTimeout)); err != nil {
		t.Fatal(err)
	}
	// The first bytes travel with the request, before the proxy has answered.
	_, err = connection.Write([]byte("CONNECT provider.invalid:443 HTTP/1.1\r\nHost: provider.invalid\r\n\r\nping"))
	if err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(connection)
	response, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", response.StatusCode)
	}
	// Reading to the end shows the proxy closes once the upstream has.
	answer, err := io.ReadAll(reader)
	if err != nil || string(answer) != "ping-pong" {
		t.Errorf("answer %q, %v", answer, err)
	}
}

func TestConnectProxyReportsAConnectionItCannotTakeOver(t *testing.T) {
	t.Parallel()
	upstream := loopbackUpstream(t, func(net.Conn) {})
	recorder := httptest.NewRecorder()
	connectProxy{upstream: upstream}.ServeHTTP(recorder,
		httptest.NewRequestWithContext(t.Context(), http.MethodConnect, "provider.invalid:443", nil))
	if recorder.Code != http.StatusInternalServerError {
		t.Errorf("status = %d", recorder.Code)
	}
}

// A stopped test leaves no proxy behind.
func TestConnectProxyStopsWithItsTest(t *testing.T) {
	// Not parallel: the test dials the ephemeral port the proxy just released,
	// which another parallel test could acquire first.
	tb := &recordingTB{}
	proxy, err := startConnectProxy(tb, closedLoopbackAddress(t))
	if err != nil {
		t.Fatal(err)
	}
	// An answered request shows the server is serving before it is stopped.
	if status := askProxy(t, proxy, http.MethodGet, "/"); status != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d", status)
	}
	for _, cleanup := range tb.cleanups {
		cleanup()
	}
	connection, err := new(net.Dialer).DialContext(t.Context(), "tcp", proxy)
	if err == nil {
		_ = connection.Close()
		t.Error("the proxy still accepts connections")
	}
}
