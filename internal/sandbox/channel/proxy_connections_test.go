package channel

import (
	"errors"
	"io"
	"net"
	"testing"
)

func TestProxyConnectionsAbortJoinsTheWorkerClose(t *testing.T) {
	//testenv:allow a fresh loopback socket exercises accepted connection teardown without external services
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	connections := &proxyConnections{Listener: listener}
	//testenv:allow the test dials its own freshly bound loopback listener
	client, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	worker, err := connections.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Close()
	connections.abort()
	if _, err := worker.Read(make([]byte, 1)); !errors.Is(err, net.ErrClosed) {
		t.Errorf("Read after abort = %v, want the worker socket closed", err)
	}
	if len(connections.active) != 1 {
		t.Fatalf("abort removed the worker before it completed: %+v", connections.active)
	}
	_ = worker.Close()
	_ = worker.Close()
	connections.wait()
	if len(connections.active) != 0 {
		t.Error("closed worker is still registered")
	}
	if _, err := connections.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Errorf("Accept after abort = %v, want the listener closed", err)
	}
}

type acceptedConnectionListener struct {
	net.Listener

	connection net.Conn
}

func (l acceptedConnectionListener) Accept() (net.Conn, error) { return l.connection, nil }

func TestProxyConnectionsRejectsAnAcceptRacingWithAbort(t *testing.T) {
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	connections := &proxyConnections{
		Listener: acceptedConnectionListener{connection: server}, stopping: true,
	}
	if connection, err := connections.Accept(); connection != nil || !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Accept = %v, %v, want a rejected connection", connection, err)
	}
	if _, err := client.Read(make([]byte, 1)); err == nil {
		t.Fatal("the rejected socket is still open")
	}
	connections.wait()
}

func assertProxyConnectionsRejectsUntrackableUpgradedConnections(t *testing.T) {
	t.Helper()
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()

	connections := &proxyConnections{active: make(map[*proxyConnection]struct{})}
	tracked := &proxyConnection{Conn: server, owner: connections}
	connections.active[tracked] = struct{}{}

	if connections.attachUpgrade("", nil) {
		t.Fatal("attachUpgrade accepted an empty remote address")
	}
	connections.stopping = true
	if connections.attachUpgrade(server.RemoteAddr().String(), nil) {
		t.Fatal("attachUpgrade accepted a connection after shutdown began")
	}
	connections.stopping = false
	if connections.attachUpgrade("different-remote", nil) {
		t.Fatal("attachUpgrade matched an unrelated remote address")
	}
}

func assertProxyConnectionRejectsIOAfterUpgradeRelayShutdown(t *testing.T) {
	t.Helper()
	client, peer := net.Pipe()
	defer peer.Close()

	relay := newUpgradeRelay(7, &proxyLog{})
	relay.setClient(client)
	connection := &proxyConnection{Conn: client}
	connection.setUpgradeRelay(relay)
	relay.shutdown()

	if _, err := connection.Read(make([]byte, 1)); !errors.Is(err, net.ErrClosed) {
		t.Errorf("Read after relay shutdown = %v, want net.ErrClosed", err)
	}
	if _, err := connection.Write([]byte("x")); !errors.Is(err, net.ErrClosed) {
		t.Errorf("Write after relay shutdown = %v, want net.ErrClosed", err)
	}
}

func TestProxyConnectionsRejectsUntrackableUpgradedConnections(t *testing.T) {
	assertProxyConnectionsRejectsUntrackableUpgradedConnections(t)
}

func TestProxyConnectionRejectsIOAfterUpgradeRelayShutdown(t *testing.T) {
	assertProxyConnectionRejectsIOAfterUpgradeRelayShutdown(t)
}

func TestProxyConnectionShutsDownItsRelay(t *testing.T) {
	for name, end := range map[string]func(*proxyConnection){
		"close": func(connection *proxyConnection) { _ = connection.Close() },
		"abort": func(connection *proxyConnection) { connection.abort() },
	} {
		t.Run(name, func(t *testing.T) {
			client, clientPeer := net.Pipe()
			defer clientPeer.Close()
			upstream, upstreamPeer := net.Pipe()
			defer upstreamPeer.Close()
			owner := &proxyConnections{active: map[*proxyConnection]struct{}{}}
			owner.workers.Add(1)
			connection := &proxyConnection{Conn: client, owner: owner}
			owner.active[connection] = struct{}{}
			relay := newUpgradeRelay(7, &proxyLog{})
			relay.setUpstream(upstream)
			connection.setUpgradeRelay(relay)

			end(connection)

			if _, err := upstreamPeer.Write([]byte("x")); !errors.Is(err, io.ErrClosedPipe) {
				t.Errorf("upstream write after %s = %v, want the relay's upstream closed", name, err)
			}
		})
	}
}
