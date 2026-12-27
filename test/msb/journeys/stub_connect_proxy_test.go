package journeys

import (
	"bufio"
	"context"
	"net"
	"net/http"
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
		// Nothing listens on the upstream.
		{http.MethodConnect, "192.0.2.1:443", http.StatusBadGateway},
	} {
		if status := askProxy(t, proxy, refused.method, refused.target); status != refused.status {
			t.Errorf("%s %s = %d, want %d", refused.method, refused.target, status, refused.status)
		}
	}
}
