package channel

import (
	"errors"
	"io"
	"net"
	"sync"
)

const (
	clientToUpstream = iota
	upstreamToClient
)

// upgradeRelayGroup joins copy-warning callbacks for goproxy's 16-bit
// session number. A wrapped session number can identify several live relays, so
// every relay waits for the group's pending warnings to drain.
type upgradeRelayGroup struct {
	mu         sync.Mutex
	changed    *sync.Cond
	pending    int
	references int
}

func newUpgradeRelayGroup() *upgradeRelayGroup {
	//exhaustruct:ignore // the condition and counters start empty
	group := &upgradeRelayGroup{}
	group.changed = sync.NewCond(&group.mu)
	return group
}

func (g *upgradeRelayGroup) retain() {
	g.mu.Lock()
	g.references++
	g.mu.Unlock()
}

func (g *upgradeRelayGroup) release() {
	g.mu.Lock()
	g.references--
	g.changed.Broadcast()
	g.mu.Unlock()
}

func (g *upgradeRelayGroup) addPendingWarning() {
	g.mu.Lock()
	g.pending++
	g.mu.Unlock()
}

func (g *upgradeRelayGroup) cancelPendingWarning() {
	g.mu.Lock()
	if g.pending > 0 {
		g.pending--
	}
	g.changed.Broadcast()
	g.mu.Unlock()
}

func (g *upgradeRelayGroup) completePendingWarning() {
	g.cancelPendingWarning()
}

func (g *upgradeRelayGroup) waitForWarnings() {
	g.mu.Lock()
	for g.pending > 0 {
		g.changed.Wait()
	}
	g.mu.Unlock()
}

func (g *upgradeRelayGroup) idle() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.references == 0 && g.pending == 0
}

// upgradeRelay tracks the two io.Copy directions goproxy launches for an
// upgraded connection. A copy error becomes pending before it returns to goproxy, and the
// logger clears it when goproxy emits the corresponding warning.
type upgradeRelay struct {
	sessionID uint16
	logger    *proxyLog
	group     *upgradeRelayGroup

	mu       sync.Mutex
	client   net.Conn
	upstream io.ReadWriteCloser
	active   sync.WaitGroup
	pending  [2]bool
	stopping bool

	shutdownOnce sync.Once
	shutdownDone chan struct{}
}

func newUpgradeRelay(sessionID uint16, logger *proxyLog) *upgradeRelay {
	group := logger.registerUpgradeRelay(sessionID)
	//exhaustruct:ignore // endpoints and counters are bound as the upgrade passes through goproxy
	relay := &upgradeRelay{
		sessionID: sessionID, logger: logger, group: group, shutdownDone: make(chan struct{}),
	}
	return relay
}

func (r *upgradeRelay) setClient(connection net.Conn) {
	r.mu.Lock()
	r.client = connection
	r.mu.Unlock()
}

func (r *upgradeRelay) setUpstream(connection io.ReadWriteCloser) {
	r.mu.Lock()
	r.upstream = connection
	r.mu.Unlock()
}

func (r *upgradeRelay) beginIO() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopping {
		return false
	}
	r.active.Add(1)
	return true
}

func (r *upgradeRelay) finishIO(direction int, write bool, count, requested int, err error) {
	addWarning := false
	r.mu.Lock()
	switch {
	case errors.Is(err, net.ErrClosed):
		r.cancelPendingLocked(direction)
	case err != nil && (write || !errors.Is(err, io.EOF)):
		if !r.pending[direction] {
			r.pending[direction] = true
			addWarning = true
		}
	case write && err == nil && count < requested:
		if !r.pending[direction] {
			r.pending[direction] = true
			addWarning = true
		}
	}
	if addWarning {
		r.group.addPendingWarning()
	}
	r.mu.Unlock()
	r.active.Done()
}

// finishClientWrite ends a write to the client. A failed one is never awaited:
// goproxy also writes outside its copies, such as the close_notify of a TLS
// half-close, and warns about none of those failures. A closed connection
// draws no warning either, so it cancels one a read before it left pending.
func (r *upgradeRelay) finishClientWrite(err error) {
	if errors.Is(err, net.ErrClosed) {
		r.mu.Lock()
		r.cancelPendingLocked(upstreamToClient)
		r.mu.Unlock()
	}
	r.active.Done()
}

func (r *upgradeRelay) cancelPendingLocked(direction int) {
	if r.pending[direction] {
		r.pending[direction] = false
		r.group.cancelPendingWarning()
	}
}

func (r *upgradeRelay) shutdown() {
	r.shutdownOnce.Do(func() {
		r.mu.Lock()
		r.stopping = true
		client, upstream := r.client, r.upstream
		r.mu.Unlock()
		if client != nil {
			_ = client.Close()
		}
		if upstream != nil {
			_ = upstream.Close()
		}

		r.active.Wait()
		r.group.waitForWarnings()
		r.logger.unregisterUpgradeRelay(r.sessionID, r.group)
		close(r.shutdownDone)
	})
	<-r.shutdownDone
}

type trackedUpgradeBody struct {
	body  io.ReadWriteCloser
	relay *upgradeRelay
}

func (b trackedUpgradeBody) Read(buffer []byte) (int, error) {
	if !b.relay.beginIO() {
		return 0, net.ErrClosed
	}
	count, err := b.body.Read(buffer)
	b.relay.finishIO(upstreamToClient, false, count, len(buffer), err)
	return count, err
}

func (b trackedUpgradeBody) Write(buffer []byte) (int, error) {
	if !b.relay.beginIO() {
		return 0, net.ErrClosed
	}
	count, err := b.body.Write(buffer)
	b.relay.finishIO(clientToUpstream, true, count, len(buffer), err)
	return count, err
}

func (b trackedUpgradeBody) Close() error {
	b.relay.shutdown()
	return nil
}

// CloseWrite forwards the client's half-close upstream, so a protocol that
// answers after the client's stream ends still gets its reply relayed.
func (b trackedUpgradeBody) CloseWrite() error {
	if !b.relay.beginIO() {
		return net.ErrClosed
	}
	defer b.relay.active.Done()
	halfClosable, ok := b.body.(interface{ CloseWrite() error })
	if !ok {
		return errors.ErrUnsupported
	}
	return halfClosable.CloseWrite()
}
