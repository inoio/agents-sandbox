package channel

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elazarl/goproxy"
)

// upgradeProtocols are the Upgrade tokens the relay tracks alike: goproxy
// relays every valid 101, not only a WebSocket's.

func TestStopWaitsForADirectUpgradeResetWarning(t *testing.T) {
	for _, protocol := range upgradeProtocols {
		t.Run(protocol, func(t *testing.T) { assertStopWaitsForADirectUpgradeResetWarning(t, protocol) })
	}
}

func assertStopWaitsForADirectUpgradeResetWarning(t *testing.T, protocol string) {
	t.Helper()
	upgraded := make(chan struct{})
	reset := make(chan struct{})
	var resetOnce sync.Once
	triggerReset := func() { resetOnce.Do(func() { close(reset) }) }
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		connection, buffered, err := writer.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		_, _ = buffered.WriteString(
			"HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + protocol + "\r\n\r\n",
		)
		_ = buffered.Flush()
		close(upgraded)
		<-reset
		if tcpConnection, ok := connection.(*net.TCPConn); ok {
			_ = tcpConnection.SetLinger(0)
		}
		_ = connection.Close()
	}))
	defer upstream.Close()
	defer triggerReset()
	logPath := filepath.Join(t.TempDir(), "proxy.log")
	handle, err := startUnconfiguredProxyForTest("127.0.0.1", false, func() (*os.File, error) {
		return os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stopWithin(t, handle)
	proxy := handle.state.server.Handler.(proxyHandler).Handler.(*goproxy.ProxyHttpServer)
	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblockLogger := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblockLogger()
	proxy.Logger = gatedCopyLogger{next: proxy.Logger, started: started, release: release, once: new(sync.Once)}

	//testenv:allow the test dials its own freshly bound loopback proxy
	client, err := net.DialTimeout("tcp", handle.Addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(5 * time.Second))
	_, err = io.WriteString(client, "GET "+upstream.URL+"/socket HTTP/1.1\r\nHost: "+
		strings.TrimPrefix(upstream.URL, "http://")+"\r\nConnection: Upgrade\r\nUpgrade: "+protocol+"\r\n\r\n")
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(client), nil)
	if err != nil || response.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade response = %v, %v", response, err)
	}
	select {
	case <-upgraded:
	case <-time.After(5 * time.Second):
		t.Fatal("upstream did not establish the upgrade")
	}
	triggerReset()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("upstream reset did not reach goproxy's relay warning")
	}

	stopped := make(chan Observation, 1)
	go func() { stopped <- handle.Stop() }()
	select {
	case observation := <-stopped:
		unblockLogger()
		t.Fatalf("Stop returned before the reset warning was recorded: %+v", observation)
	case <-time.After(50 * time.Millisecond):
	}
	unblockLogger()
	select {
	case observation := <-stopped:
		if observation.ProxyWarnings == 0 || observation.ProxyLog != logPath {
			t.Errorf("Stop observation = %+v, want the reset warning and its log", observation)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not finish after recording the reset warning")
	}
}

func TestDirectUpgradeRelaysTheReplyAfterTheClientHalfCloses(t *testing.T) {
	for _, protocol := range upgradeProtocols {
		t.Run(protocol, func(t *testing.T) { assertDirectUpgradeRelaysTheReplyAfterTheClientHalfCloses(t, protocol) })
	}
}

// assertDirectUpgradeRelaysTheReplyAfterTheClientHalfCloses drives an upstream
// that answers only once the client's stream ends, so the relay must forward
// the client's half-close and keep the reverse direction open.

func assertDirectUpgradeRelaysTheReplyAfterTheClientHalfCloses(t *testing.T, protocol string) {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		connection, buffered, err := writer.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer connection.Close()
		_, _ = buffered.WriteString(
			"HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + protocol + "\r\n\r\n",
		)
		_ = buffered.Flush()
		request, _ := io.ReadAll(buffered)
		_, _ = connection.Write(append([]byte("reply to "), request...))
	}))
	defer upstream.Close()
	handle, err := startUnconfiguredProxyForTest("127.0.0.1", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stopWithin(t, handle)
	//testenv:allow the test dials its own freshly bound loopback proxy
	connection, err := net.DialTimeout("tcp", handle.Addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(5 * time.Second))
	_, err = io.WriteString(connection, "GET "+upstream.URL+"/socket HTTP/1.1\r\nHost: "+
		strings.TrimPrefix(upstream.URL, "http://")+"\r\nConnection: Upgrade\r\nUpgrade: "+protocol+"\r\n\r\n")
	if err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(connection)
	response, err := http.ReadResponse(reader, nil)
	if err != nil || response.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade response = %v, %v", response, err)
	}
	if _, err := io.WriteString(connection, "ping"); err != nil {
		t.Fatal(err)
	}
	if err := connection.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}

	reply, err := io.ReadAll(reader)
	if err != nil || string(reply) != "reply to ping" {
		t.Errorf("reply after the client's half-close = %q, %v, want %q", reply, err, "reply to ping")
	}
}

func TestStopClosesADirectUpgrade(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		connection, buffered, err := writer.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer connection.Close()
		_, _ = buffered.WriteString(
			"HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n",
		)
		_ = buffered.Flush()
		_, _ = io.Copy(connection, buffered)
	}))
	defer upstream.Close()
	handle, err := startUnconfiguredProxyForTest("127.0.0.1", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	//testenv:allow the test dials its own loopback proxy to exercise a direct WebSocket upgrade
	connection, err := net.DialTimeout("tcp", handle.Addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(5 * time.Second))
	_, err = io.WriteString(connection, "GET "+upstream.URL+"/socket HTTP/1.1\r\nHost: "+
		strings.TrimPrefix(upstream.URL, "http://")+"\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
	if err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(connection)
	response, err := http.ReadResponse(reader, nil)
	if err != nil || response.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade response = %v, %v", response, err)
	}
	if _, err := io.WriteString(connection, "ping"); err != nil {
		t.Fatal(err)
	}
	echo := make([]byte, 4)
	if _, err := io.ReadFull(reader, echo); err != nil || string(echo) != "ping" {
		t.Fatalf("upgrade relay = %q, %v", echo, err)
	}
	assertHandedOver(t, handle)
	stopped := make(chan Observation, 1)
	go func() { stopped <- handle.Stop() }()
	select {
	case first := <-stopped:
		if second := handle.Stop(); !reflect.DeepEqual(first, second) {
			t.Errorf("Stop changed its WebSocket snapshot: first=%+v second=%+v", first, second)
		}
	case <-time.After(time.Second):
		t.Fatal("Stop did not join the direct WebSocket upgrade")
	}
}

// assertHandedOver checks that the server reports the hijack to the upgraded
// client connection, without which its relay counts none of its I/O.
func assertHandedOver(t *testing.T, handle Handle) {
	t.Helper()
	connections := handle.state.connections
	connections.mu.Lock()
	defer connections.mu.Unlock()
	if len(connections.active) != 1 {
		t.Fatalf("active connections = %d, want the upgraded one", len(connections.active))
	}
	for connection := range connections.active {
		if connection.ioRelay() == nil {
			t.Error("the upgraded connection's I/O is not counted toward its relay")
		}
	}
}

// stopWithin stops the proxy and fails the test, instead of hanging the
// package, when a relay keeps Stop from returning.
func stopWithin(t *testing.T, handle Handle) {
	t.Helper()
	stopped := make(chan struct{})
	go func() {
		handle.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Error("Stop did not return: an upgrade relay still waits for its I/O or for a goproxy warning")
	}
}

type gatedCopyLogger struct {
	next    goproxy.Logger
	started chan struct{}
	release <-chan struct{}
	once    *sync.Once
}

func (l gatedCopyLogger) Printf(format string, arguments ...any) {
	if format == upgradeCopyWarning {
		l.once.Do(func() {
			close(l.started)
			<-l.release
		})
	}
	l.next.Printf(format, arguments...)
}
