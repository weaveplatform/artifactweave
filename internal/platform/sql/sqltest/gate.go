package sqltest

import (
	"context"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Gate is a TCP relay on a loopback port in front of a PostgreSQL server.
// Shut, it accepts a new connection and carries nothing, as a server too
// loaded to sign anyone in does, while the connections that it carries
// already go on. A test therefore needs no clock to tell an open connection
// from one that has to be made.
type Gate struct {
	// DSN is the DSN that NewGate took, with the relay as its host.
	DSN string

	network, server string
	listener        net.Listener
	served          sync.WaitGroup

	mu     sync.Mutex
	opened chan struct{} // closed while the gate is open
	conns  map[net.Conn]struct{}
	closed bool
	done   chan struct{} // closed with the gate
}

// NewGate returns an open gate in front of the server that dsn names. It
// closes when t ends.
func NewGate(t *testing.T, dsn string) *Gate {
	t.Helper()
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	var listen net.ListenConfig
	listener, err := listen.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr, _ := listener.Addr().(*net.TCPAddr)
	g := &Gate{
		DSN: throughGate(t, dsn, addr.Port), listener: listener,
		opened: make(chan struct{}), done: make(chan struct{}), conns: map[net.Conn]struct{}{},
	}
	g.network, g.server = pgconn.NetworkAddress(cfg.Host, cfg.Port)
	close(g.opened)
	t.Cleanup(g.Close)
	g.served.Go(func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			g.served.Go(func() { g.carry(t.Context(), conn) })
		}
	})
	return g
}

// throughGate returns dsn with its host and port replaced by the gate's.
func throughGate(t *testing.T, dsn string, port int) string {
	t.Helper()
	if !strings.HasPrefix(dsn, "postgres://") && !strings.HasPrefix(dsn, "postgresql://") {
		// pgx keeps the last of a repeated key.
		return dsn + " host=127.0.0.1 port=" + strconv.Itoa(port)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.Host = net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	return u.String()
}

// Shut makes connections accepted from now on hang until Open.
func (g *Gate) Shut() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.opened = make(chan struct{})
}

// Open carries the connections that hang, and new ones.
func (g *Gate) Open() {
	g.mu.Lock()
	defer g.mu.Unlock()
	close(g.opened)
}

// Close refuses new connections and breaks every other one, as a server that
// stops does.
func (g *Gate) Close() {
	_ = g.listener.Close()
	g.mu.Lock()
	if !g.closed {
		g.closed = true
		close(g.done)
	}
	for conn := range g.conns {
		_ = conn.Close()
	}
	g.mu.Unlock()
	g.served.Wait()
}

// track registers conn to be closed with the gate, and closes it at once when
// the gate has closed.
func (g *Gate) track(conn net.Conn) (opened <-chan struct{}, ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		_ = conn.Close()
		return nil, false
	}
	g.conns[conn] = struct{}{}
	return g.opened, true
}

func (g *Gate) drop(conn net.Conn) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.conns, conn)
	_ = conn.Close()
}

// carry joins client to the server once the gate is open.
func (g *Gate) carry(ctx context.Context, client net.Conn) {
	opened, ok := g.track(client)
	if !ok {
		return
	}
	defer g.drop(client)
	select {
	case <-opened:
	case <-g.done:
		return
	}
	var dialer net.Dialer
	server, err := dialer.DialContext(ctx, g.network, g.server)
	if err != nil {
		return
	}
	if _, ok := g.track(server); !ok {
		return
	}
	defer g.drop(server)
	g.served.Go(func() {
		_, _ = io.Copy(client, server)
		_ = client.Close()
	})
	_, _ = io.Copy(server, client)
}
