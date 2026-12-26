package journeys

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// interceptedPort is the port microsandbox terminates TLS on, and so the only
// one it substitutes a secret on.
const interceptedPort = "443"

// startConnectProxy serves an HTTP CONNECT proxy on loopback that answers every
// tunnel to port 443 with a connection to upstream, whatever destination was
// asked for, and refuses the others. A sandbox using it as its outbound proxy
// therefore reaches nothing but upstream. It returns the proxy's host:port.
func startConnectProxy(tb driver.TB, upstream string) (string, error) {
	tb.Helper()

	//testenv:allow the proxy is a real host-side listener the sandbox runtime dials
	listener, err := new(net.ListenConfig).Listen(
		context.Background(), "tcp", net.JoinHostPort(stubLoopback, "0"),
	)
	if err != nil {
		return "", fmt.Errorf("start the CONNECT proxy: %w", err)
	}
	server := &http.Server{
		Handler:           connectProxy{upstream: upstream},
		ReadHeaderTimeout: stubReadHeaderTimeout,
	}
	tb.Cleanup(func() { _ = server.Close() })
	go func() { _ = server.Serve(listener) }()
	return listener.Addr().String(), nil
}

// connectProxy tunnels CONNECT requests to one fixed upstream.
type connectProxy struct {
	upstream string
}

func (p connectProxy) ServeHTTP(response http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodConnect {
		http.Error(response, "stub proxy: only CONNECT", http.StatusMethodNotAllowed)
		return
	}
	if _, port, err := net.SplitHostPort(request.Host); err != nil || port != interceptedPort {
		http.Error(response, "stub proxy: only port "+interceptedPort, http.StatusForbidden)
		return
	}
	//testenv:allow the proxy dials the journey's own loopback stub
	upstream, err := new(net.Dialer).DialContext(request.Context(), "tcp", p.upstream)
	if err != nil {
		http.Error(response, "stub proxy: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer func() { _ = upstream.Close() }()
	client, buffered, err := http.NewResponseController(response).Hijack()
	if err != nil {
		http.Error(response, "stub proxy: "+err.Error(), http.StatusInternalServerError)
		return
	}
	defer func() { _ = client.Close() }()
	if _, err = io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	splice(client, buffered.Reader, upstream)
}

// splice copies both directions of a tunnel until one of them ends; fromClient
// reads what the client already sent beside what follows.
func splice(client net.Conn, fromClient io.Reader, upstream net.Conn) {
	done := make(chan struct{}, 2)
	forward := func(destination io.Writer, source io.Reader) {
		_, _ = io.Copy(destination, source)
		done <- struct{}{}
	}
	go forward(upstream, fromClient)
	go forward(client, upstream)
	<-done
}
