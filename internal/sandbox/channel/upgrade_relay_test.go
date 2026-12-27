package channel

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"
)

func TestUpgradeRelayJoinsContextCancellationWarning(t *testing.T) {
	logger := &proxyLog{}
	relay := newUpgradeRelay(7, logger)

	if !relay.beginIO() {
		t.Fatal("beginIO = false, want an active relay")
	}
	relay.finishIO(upstreamToClient, false, 0, 1, context.Canceled)

	relay.group.mu.Lock()
	pending := relay.group.pending
	relay.group.mu.Unlock()
	if pending != 1 {
		t.Fatalf("pending warnings = %d, want context cancellation to await goproxy's warning", pending)
	}
	logger.beginShutdown()
	logger.Printf(upgradeCopyWarning, int64(7), context.Canceled)
	relay.shutdown()
}

func TestUpgradeRelayCancelsClosedWriteWarning(t *testing.T) {
	logger := &proxyLog{}
	relay := newUpgradeRelay(7, logger)

	if !relay.beginIO() {
		t.Fatal("beginIO = false, want first active write")
	}
	relay.finishIO(clientToUpstream, true, 0, 1, errors.New("write failed"))
	if !relay.beginIO() {
		t.Fatal("beginIO = false, want second active write")
	}
	relay.finishIO(clientToUpstream, true, 0, 1, net.ErrClosed)

	relay.group.mu.Lock()
	pending := relay.group.pending
	relay.group.mu.Unlock()
	if pending != 0 {
		t.Fatalf("pending warnings = %d, want the closed write to cancel its warning", pending)
	}
	relay.shutdown()
}

// A read that fails while the closed client takes its last bytes draws no
// warning: goproxy reports only the write's error, and discards that one.
func TestUpgradeRelayCancelsAReadWarningWhenTheClientIsClosed(t *testing.T) {
	relay := newUpgradeRelay(7, &proxyLog{})
	if !relay.beginIO() {
		t.Fatal("beginIO = false, want an active read")
	}
	relay.finishIO(upstreamToClient, false, 1, 2, errors.New("read failed"))
	if !relay.beginIO() {
		t.Fatal("beginIO = false, want an active write")
	}
	relay.finishClientWrite(net.ErrClosed)

	relay.group.mu.Lock()
	pending := relay.group.pending
	relay.group.mu.Unlock()
	if pending != 0 {
		t.Fatalf("pending warnings = %d, want the closed client to cancel the read's warning", pending)
	}

	if !relay.beginIO() {
		t.Fatal("beginIO = false, want another active read")
	}
	relay.finishIO(upstreamToClient, false, 1, 2, errors.New("read failed"))
	relay.group.mu.Lock()
	pending = relay.group.pending
	relay.group.mu.Unlock()
	if pending != 1 {
		t.Fatalf("pending warnings = %d, want a later failure awaited again", pending)
	}
	relay.logger.Printf(upgradeCopyWarning, int64(7), errors.New("read failed"))
	relay.shutdown()
}

func TestUpgradeRelayTracksShortWritesUntilLogged(t *testing.T) {
	logger := &proxyLog{}
	relay := newUpgradeRelay(7, logger)

	if !relay.beginIO() {
		t.Fatal("beginIO = false, want an active write")
	}
	relay.finishIO(clientToUpstream, true, 1, 2, nil)
	relay.group.mu.Lock()
	pending := relay.group.pending
	relay.group.mu.Unlock()
	if pending != 1 {
		t.Fatalf("pending warnings = %d, want one warning for a short write", pending)
	}
	logger.Printf(upgradeCopyWarning, int64(7), errors.New("short write"))
	relay.shutdown()
}

func TestUpgradeRelayShutdownWaitsForActiveIO(t *testing.T) {
	client, peer := net.Pipe()
	defer peer.Close()
	relay := newUpgradeRelay(7, &proxyLog{})
	relay.setClient(client)
	if !relay.beginIO() {
		t.Fatal("beginIO = false, want an active connection operation")
	}

	// The deadline is set before shutdown closes the client: SetReadDeadline on a
	// net.Pipe returns io.ErrClosedPipe once either end is closed, so racing it
	// against the shutdown goroutine makes this test fail under load.
	if err := peer.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("SetReadDeadline: %v", err)
	}
	shutdownDone := make(chan struct{})
	go func() {
		relay.shutdown()
		close(shutdownDone)
	}()
	if _, err := peer.Read(make([]byte, 1)); err == nil {
		t.Fatal("peer read succeeded after relay shutdown closed the client")
	}
	relay.finishIO(clientToUpstream, false, 0, 1, net.ErrClosed)
	select {
	case <-shutdownDone:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown did not finish after active I/O completed")
	}
}

func TestTrackedUpgradeBodyCloseClosesItsRelay(t *testing.T) {
	upstream, peer := net.Pipe()
	defer peer.Close()
	relay := newUpgradeRelay(7, &proxyLog{})
	relay.setUpstream(upstream)
	body := trackedUpgradeBody{body: upstream, relay: relay}

	if err := body.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := body.Read(make([]byte, 1)); !errors.Is(err, net.ErrClosed) {
		t.Errorf("Read after Close = %v, want net.ErrClosed", err)
	}
	if _, err := body.Write([]byte("x")); !errors.Is(err, net.ErrClosed) {
		t.Errorf("Write after Close = %v, want net.ErrClosed", err)
	}
}

func TestTrackedUpgradeBodyForwardsTheClientHalfClose(t *testing.T) {
	//testenv:allow the test binds a loopback listener to observe a real TCP half-close
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	//testenv:allow the test dials its own loopback listener to observe a half-close
	upstream, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	peer, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	relay := newUpgradeRelay(7, &proxyLog{})
	relay.setUpstream(upstream)
	body := trackedUpgradeBody{body: upstream, relay: relay}
	defer body.Close()

	if err := body.CloseWrite(); err != nil {
		t.Fatalf("CloseWrite: %v", err)
	}
	_ = peer.SetReadDeadline(time.Now().Add(2 * time.Second))
	if count, err := peer.Read(make([]byte, 1)); count != 0 || !errors.Is(err, io.EOF) {
		t.Errorf("upstream read after CloseWrite = %d, %v, want EOF", count, err)
	}
}

func TestTrackedUpgradeBodyRefusesAHalfCloseItsUpstreamCannotDo(t *testing.T) {
	upstream, peer := net.Pipe()
	defer peer.Close()
	relay := newUpgradeRelay(7, &proxyLog{})
	relay.setUpstream(upstream)
	body := trackedUpgradeBody{body: upstream, relay: relay}
	defer body.Close()

	if err := body.CloseWrite(); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("CloseWrite = %v, want errors.ErrUnsupported so goproxy stops waiting on the reverse direction", err)
	}
}

func TestTrackedUpgradeBodyRefusesAHalfCloseAfterShutdown(t *testing.T) {
	upstream, peer := net.Pipe()
	defer peer.Close()
	relay := newUpgradeRelay(7, &proxyLog{})
	relay.setUpstream(upstream)
	body := trackedUpgradeBody{body: upstream, relay: relay}
	_ = body.Close()

	if err := body.CloseWrite(); !errors.Is(err, net.ErrClosed) {
		t.Errorf("CloseWrite after shutdown = %v, want net.ErrClosed", err)
	}
}

func TestUpgradeRelayShutdownUnregistersItsGroup(t *testing.T) {
	logger := &proxyLog{}
	relay := newUpgradeRelay(7, logger)

	relay.shutdown()

	logger.mu.Lock()
	defer logger.mu.Unlock()
	if group := logger.upgradeRelays[7]; group != nil {
		t.Error("a shut-down relay left its group registered")
	}
}
