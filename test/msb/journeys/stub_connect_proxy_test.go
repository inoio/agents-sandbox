package journeys

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"testing"
)

// askProxy sends one request line's method and target to the proxy and returns
// its status.
func askProxy(t *testing.T, proxy, method, target string) int {
	t.Helper()
	connection, err := new(net.Dialer).DialContext(context.Background(), "tcp", proxy)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = connection.Close() }()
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
	proxy, err := startConnectProxy(t, "127.0.0.1:1")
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
