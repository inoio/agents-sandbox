package channel

import (
	"net"
	"net/http"
	"sync"
	"sync/atomic"
)

// proxyConnections owns accepted connections and joins their close before the
// proxy freezes its observation. The join covers the MITM handshake callbacks,
// which run before goproxy closes the client connection, but not a handler that
// is still processing a request when the server closes its connection; such a
// handler can reach the recorder after the observation is frozen, and never
// changes it.
type proxyConnections struct {
	net.Listener

	mu       sync.Mutex
	stopping bool
	active   map[*proxyConnection]struct{}
	workers  sync.WaitGroup
}

type proxyConnection struct {
	net.Conn

	owner   *proxyConnections
	relayMu sync.RWMutex
	relay   *upgradeRelay
	once    sync.Once
	// handedOver is set once net/http has given the connection up to a hijacker.
	handedOver atomic.Bool
}

func (l *proxyConnections) Accept() (net.Conn, error) {
	connection, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopping {
		_ = connection.Close()
		return nil, net.ErrClosed
	}
	//exhaustruct:ignore // the connection's completion guard starts unused
	tracked := &proxyConnection{Conn: connection, owner: l}
	if l.active == nil {
		l.active = make(map[*proxyConnection]struct{})
	}
	l.active[tracked] = struct{}{}
	l.workers.Add(1)
	return tracked, nil
}

func (l *proxyConnections) abort() {
	l.mu.Lock()
	l.stopping = true
	connections := make([]*proxyConnection, 0, len(l.active))
	for connection := range l.active {
		connections = append(connections, connection)
	}
	listener := l.Listener
	l.mu.Unlock()
	_ = listener.Close()
	for _, connection := range connections {
		connection.abort()
	}
}

func (l *proxyConnections) wait() { l.workers.Wait() }

func (c *proxyConnection) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() {
		if relay := c.upgradeRelay(); relay != nil {
			relay.shutdown()
		}
		c.owner.mu.Lock()
		delete(c.owner.active, c)
		c.owner.mu.Unlock()
		c.owner.workers.Done()
	})
	return err
}

// trackHandOver follows the server's connection state.
func (c *proxyConnection) trackHandOver(state http.ConnState) {
	if state == http.StateHijacked {
		c.handedOver.Store(true)
	}
}

// ioRelay returns the relay that accounts for the next read or write, or nil.
// net/http's own I/O before the hand-over is never counted: goproxy emits no
// warning for its failures, so a relay would await one forever.
func (c *proxyConnection) ioRelay() *upgradeRelay {
	if !c.handedOver.Load() {
		return nil
	}
	return c.upgradeRelay()
}

func (c *proxyConnection) Read(buffer []byte) (int, error) {
	relay := c.ioRelay()
	if relay != nil && !relay.beginIO() {
		return 0, net.ErrClosed
	}
	count, err := c.Conn.Read(buffer)
	if relay != nil {
		relay.finishIO(clientToUpstream, false, count, len(buffer), err)
	}
	return count, err
}

func (c *proxyConnection) Write(buffer []byte) (int, error) {
	relay := c.ioRelay()
	if relay != nil && !relay.beginIO() {
		return 0, net.ErrClosed
	}
	count, err := c.Conn.Write(buffer)
	if relay != nil {
		relay.finishClientWrite(err)
	}
	return count, err
}

func (c *proxyConnection) setUpgradeRelay(relay *upgradeRelay) {
	c.relayMu.Lock()
	c.relay = relay
	c.relayMu.Unlock()
}

func (c *proxyConnection) upgradeRelay() *upgradeRelay {
	c.relayMu.RLock()
	defer c.relayMu.RUnlock()
	return c.relay
}

func (c *proxyConnection) abort() {
	if relay := c.upgradeRelay(); relay != nil {
		relay.shutdown()
		return
	}
	_ = c.Conn.Close()
}

func (l *proxyConnections) attachUpgrade(remoteAddress string, relay *upgradeRelay) bool {
	if remoteAddress == "" {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopping {
		return false
	}
	for connection := range l.active {
		if connection.RemoteAddr().String() != remoteAddress {
			continue
		}
		connection.setUpgradeRelay(relay)
		relay.setClient(connection.Conn)
		return true
	}
	return false
}
