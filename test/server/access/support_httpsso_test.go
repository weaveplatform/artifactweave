package access_test

import (
	"bytes"
	"context"
	"crypto/x509"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// The peers the HTTP SSO tests speak as (RFC 5737 documentation ranges).
var (
	trustedPeer   = netip.MustParseAddr("192.0.2.10")
	untrustedPeer = netip.MustParseAddr("198.51.100.7")
)

// peerListener is the test server's listener, which gives each accepted
// connection the peer address its client registered, so a test speaks as a
// trusted proxy or as anyone else over real TCP on loopback, on every OS.
// The server takes RemoteAddr from the connection, as it would from a real
// peer; nothing in a request names it.
type peerListener struct {
	net.Listener
	mu    sync.Mutex
	peers map[int]netip.Addr // a client's local port → the peer it speaks as
}

func newPeerListener(t *testing.T) *peerListener {
	t.Helper()
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return &peerListener{Listener: inner, peers: map[int]netip.Addr{}}
}

// Accept waits until the connection's client has registered its port,
// which it does as soon as its connect returns, and reports the address it
// registered as the peer.
func (l *peerListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err //nolint:wrapcheck // the listener's own
	}
	port := c.RemoteAddr().(*net.TCPAddr).Port //nolint:forcetypeassert // a TCP listener
	deadline := time.Now().Add(5 * time.Second)
	l.mu.Lock()
	defer l.mu.Unlock()
	for {
		if addr, ok := l.peers[port]; ok {
			delete(l.peers, port)
			return peerConn{Conn: c, remote: net.TCPAddrFromAddrPort(netip.AddrPortFrom(addr, uint16(port)))}, nil //nolint:gosec // a TCP port
		}
		if time.Now().After(deadline) {
			// Not one of ours: its real address, which no prefix trusts.
			return c, nil
		}
		l.mu.Unlock()
		time.Sleep(time.Millisecond)
		l.mu.Lock()
	}
}

// Client returns a client whose connections reach the server as addr. Each
// request opens its own connection, so no connection is ever shared with
// another client or reused under another address.
func (l *peerListener) Client(addr netip.Addr) *http.Client {
	var d net.Dialer
	return &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			c, err := d.DialContext(ctx, network, address)
			if err != nil {
				return nil, err //nolint:wrapcheck // the dialer's own
			}
			l.mu.Lock()
			l.peers[c.LocalAddr().(*net.TCPAddr).Port] = addr //nolint:forcetypeassert // a TCP dial
			l.mu.Unlock()
			return c, nil
		},
	}}
}

type peerConn struct {
	net.Conn
	remote net.Addr
}

func (c peerConn) RemoteAddr() net.Addr { return c.remote }

// logBuffer captures the router's log, the access log included.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p) //nolint:wrapcheck // a bytes.Buffer
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// proxyWorld is the router over an application runtime configured with
// http_sso.trusted_proxies, served on a peerListener, with a capturing
// access log and a generic remote repository, sso-remote, in front of a
// capturing upstream.
type proxyWorld struct {
	t        *testing.T
	rt       *harness.Runtime
	url      string
	peers    *peerListener
	log      *logBuffer
	upstream *fakeupstream.Server
	// adminToken is the administrator's access token. The tests never
	// authenticate the administrator with Basic unless they mean to, since
	// an internal password login rewrites the internal password switch.
	adminToken map[string]string
	trusted    *http.Client
	untrusted  *http.Client
}

// newProxyWorld opens the world on backend with trusted as
// http_sso.trusted_proxies, and ldapCA, when not nil, as the roots that
// verify ldaps:// directories. The administrator's password is "pw".
func newProxyWorld(t *testing.T, backend string, trusted []string, ldapCA *x509.CertPool) *proxyWorld {
	t.Helper()
	cfg := ldapWorldConfig(t, backend)
	cfg.HTTPSSO.TrustedProxies = trusted
	opts := harness.AppOptions()
	opts.LDAPRootCAs = ldapCA
	rt := harness.OpenApp(t, cfg, opts)
	t.Cleanup(func() { _ = rt.Close(context.Background()) })
	up := fakeupstream.New(t, fakeupstream.Options{})
	up.Set("/file.txt", fakeupstream.Resource{Body: []byte("from upstream")})
	if err := rt.Store.Repos().Create(t.Context(), *repo.Defaults(&repo.Config{
		Key: "sso-remote", Class: repo.Remote, PackageType: repo.Generic, URL: up.URL,
	})); err != nil {
		t.Fatal(err)
	}
	logs := &logBuffer{}
	h := harness.Router(harness.Config{
		Store: rt.Store, Auth: rt.Auth, Tokens: rt.Tokens, Blobs: rt.Blobs, Keys: rt.Keys, LDAP: rt.LDAP,
		RemoteSources: rt.Artifacts.RemoteSources(), RemoteHTTP: rt.Artifacts.RemoteHTTP(),
		VirtualCache: rt.Artifacts.VirtualCache(),
		HTTPSSO:      rt.HTTPSSO, HTTPSSOTrustedProxies: cfg.HTTPSSO.ParsedTrustedProxies(),
		Logger: slog.New(slog.NewTextHandler(logs, nil)),
	})
	peers := newPeerListener(t)
	srv := httptest.NewUnstartedServer(h)
	_ = srv.Listener.Close()
	srv.Listener = peers
	srv.Start()
	t.Cleanup(srv.Close)
	issued, err := rt.Tokens.Issue(t.Context(), token.Request{Username: "admin", ByAdmin: true})
	if err != nil {
		t.Fatal(err)
	}
	return &proxyWorld{
		t: t, rt: rt, url: srv.URL, peers: peers, log: logs, upstream: up,
		adminToken: bearerAuth(issued.AccessToken),
		trusted:    peers.Client(trustedPeer), untrusted: peers.Client(untrustedPeer),
	}
}

// answer is a response's status, body and the access log's user for it.
type answer struct {
	status int
	body   string
	user   string
}

// send makes one request through client, with headers under the keys as
// written, and finds the access log's user for it: the first request line
// for its path logged after the request was sent. Requests run one at a
// time, so that line is this request's.
func (w *proxyWorld) send(client *http.Client, method, path string, headers http.Header, body string) answer {
	w.t.Helper()
	req, err := http.NewRequestWithContext(w.t.Context(), method, w.url+path, strings.NewReader(body))
	if err != nil {
		w.t.Fatal(err)
	}
	for k, vs := range headers {
		req.Header[k] = vs // as written: the client sends a non-canonical key as it is
	}
	before := len(w.log.String())
	resp, err := client.Do(req)
	if err != nil {
		w.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return answer{status: resp.StatusCode, body: string(b), user: w.loggedUser(before, path)}
}

var loggedUser = regexp.MustCompile(` user=(\S+)`)

// loggedUser is the user the access log names on the first request line
// for path after offset, or "" for none.
func (w *proxyWorld) loggedUser(offset int, path string) string {
	w.t.Helper()
	path, _, _ = strings.Cut(path, "?")
	deadline := time.Now().Add(2 * time.Second)
	for {
		for _, line := range strings.Split(w.log.String()[offset:], "\n") {
			if strings.Contains(line, " msg=request ") && strings.Contains(line, " path="+path+" ") {
				if m := loggedUser.FindStringSubmatch(line); m != nil {
					return m[1]
				}
				return ""
			}
		}
		if time.Now().After(deadline) {
			w.t.Fatalf("no access log line for %s", path)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// whoami asks a protected route, which anonymous access off refuses, as
// client with headers, and answers the status and the logged user.
func (w *proxyWorld) whoami(client *http.Client, headers http.Header) answer {
	w.t.Helper()
	return w.send(client, http.MethodGet, "/artifactory/api/repositories", headers, "")
}
