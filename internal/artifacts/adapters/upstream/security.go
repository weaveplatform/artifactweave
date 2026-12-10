package upstream

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
	"github.com/weaveplatform/artifactweave/internal/platform/outbound"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
)

type sourceSecurity struct {
	revocation         *revocation.Set
	base               *url.URL
	config             repo.Config
	policy             *destinationPolicy
	proxy              *url.URL
	ntlm               *outbound.NTLMProxy
	roots              *x509.CertPool
	certificate        tls.Certificate
	proxyRedirectHosts map[string]bool
	proxyDomain        string
}

func (s *sourceSecurity) checkURL(ctx context.Context, u *url.URL) error {
	_, err := s.policy.addresses(ctx, u)
	return err
}

func transportHeaders(h http.Header) {
	for key := range h {
		switch http.CanonicalHeaderKey(key) {
		case "Accept", "Accept-Encoding", "Range", "If-Range", "If-None-Match", "If-Modified-Since":
		default:
			delete(h, key)
		}
	}
}

func (s *sourceSecurity) authorized(u *url.URL) bool {
	return remote.Origin(u) == remote.Origin(s.base) ||
		(enabled(s.config.AllowAnyHostAuth) && u.Scheme == "https")
}

func (s *sourceSecurity) prepare(req *http.Request) error {
	// Caller and previous-hop headers are untrusted. The jar adds only cookies
	// learned by this source instance after this hook, using domain/path/secure rules.
	for _, h := range s.config.CustomHTTPHeaders {
		req.Header.Del(h.Name)
	}
	transportHeaders(req.Header)
	if err := checkedURL(req.Context(), req.URL); err != nil {
		return err
	}
	if s.base.Scheme == "https" && req.URL.Scheme != "https" {
		return remote.ErrSecurity
	}
	if req.Context().Value(noCrossOriginAuthKey{}) == true &&
		remote.Origin(req.URL) != remote.Origin(s.base) {
		return nil
	}
	if s.authorized(req.URL) {
		for _, h := range s.config.CustomHTTPHeaders {
			req.Header.Set(h.Name, h.Value)
		}
		if enabled(s.config.EnableTokenAuthentication) {
			if s.config.Password != "" {
				req.Header.Set("Authorization", "Bearer "+s.config.Password)
			}
		} else if s.config.Username != "" || s.config.Password != "" {
			req.SetBasicAuth(s.config.Username, s.config.Password)
		}
	}
	return nil
}

type secureTransport struct {
	generation atomic.Uint64
	source     *sourceSecurity
	base       *http.Transport
	mu         sync.Mutex
	clients    map[string]*http.Transport
	forwarders map[*http.Transport]http.RoundTripper
}

func (s *sourceSecurity) transport(base *http.Transport) (http.RoundTripper, func()) {
	t := &secureTransport{source: s, base: base, clients: make(map[string]*http.Transport)}
	stop := s.revocation.OnChange(t.close)
	return t, func() { stop(); t.close() }
}

func (t *secureTransport) close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.generation.Add(1)
	for _, tr := range t.clients {
		tr.CloseIdleConnections()
	}
	t.clients = make(map[string]*http.Transport)
	t.forwarders = make(map[*http.Transport]http.RoundTripper)
	t.base.CloseIdleConnections()
}

func (t *secureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := t.roundTrip(req)
	if err != nil || !t.source.redirectedProxyAuth(req) ||
		res.StatusCode != http.StatusUnauthorized || !basicProxyRedirectChallenge(res.Header.Values("WWW-Authenticate")) {
		return res, err
	}
	// Do not drain an untrusted challenge body or replay a write. The retry is
	// one GET/HEAD, over newly checked/pinned addresses, with target auth only.
	if err := res.Body.Close(); err != nil {
		return nil, safeError(err)
	}
	retry := req.Clone(req.Context())
	password, _ := t.source.proxy.User.Password()
	retry.SetBasicAuth(t.source.proxyRedirectUsername(), password)
	return t.roundTrip(retry)
}

func (t *secureTransport) roundTrip(req *http.Request) (*http.Response, error) {
	addresses, err := t.source.policy.addresses(req.Context(), req.URL)
	if err != nil {
		return nil, err
	}
	var proxy *url.URL
	if t.source.proxy != nil {
		p := *t.source.proxy
		p.User = nil
		proxies, proxyErr := t.source.policy.addresses(req.Context(), &p)
		if proxyErr != nil {
			return nil, proxyErr
		}
		p.Host = proxies[0]
		p.User = t.source.proxy.User
		proxy = &p
	}
	// Use checked IPs as the physical URL authority, including HTTP proxy and
	// CONNECT requests. Otherwise the proxy could resolve an approved hostname a
	// second time to a forbidden address. Host and TLS SNI remain the logical host.
	for _, addr := range addresses {
		physical := req.Clone(req.Context())
		u := *req.URL
		u.Host = addr
		physical.URL = &u
		physical.Host = req.URL.Host
		noAuth := req.Context().Value(noCrossOriginAuthKey{}) == true &&
			remote.Origin(req.URL) != remote.Origin(t.source.base)
		// Eviction or credential rotation may close the pool after selection.
		// Keep its authentication wrapper with the selected transport in flight.
		tr, forward, generation := t.forAuthority(req.URL, proxy, noAuth)
		var res *http.Response
		var roundErr error
		if forward != nil {
			res, roundErr = forward.RoundTrip(physical)
		} else {
			res, roundErr = tr.RoundTrip(physical)
		}
		if t.source.revocation.Enabled() {
			drain := func() {
				if generation != t.generation.Load() {
					tr.CloseIdleConnections()
				}
			}
			if roundErr != nil {
				drain()
			} else {
				res.Body = &drainingBody{ReadCloser: res.Body, drain: drain}
			}
		}
		if errors.Is(roundErr, outbound.ErrSecurity) {
			roundErr = remote.ErrSecurity
		}
		if errors.Is(roundErr, outbound.ErrConnection) {
			roundErr = remote.ErrConnection
		}
		if roundErr == nil {
			res.Request = req
			return res, nil
		}
		err = safeError(roundErr)
		// GET/HEAD have no request bodies. Only connection failures can try another
		// approved DNS answer; security errors and responses are never retried.
		if !errors.Is(err, remote.ErrConnection) {
			break
		}
	}
	return nil, err
}

func (t *secureTransport) forAuthority(logical, proxy *url.URL, noAuth bool) (*http.Transport, http.RoundTripper, uint64) {
	key := remote.Origin(logical)
	if noAuth {
		key += "|no-auth"
	}
	if proxy != nil {
		key += "|" + proxy.Host
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if tr := t.clients[key]; tr != nil {
		return tr, t.forwarders[tr], t.generation.Load()
	}
	tr := t.base.Clone()
	tr.TLSClientConfig = t.source.revocation.Apply(&tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    t.source.roots,
		ServerName: logical.Hostname(),
	}, "upstream")
	if !noAuth && t.source.authorized(logical) && len(t.source.certificate.Certificate) > 0 {
		tr.TLSClientConfig.Certificates = []tls.Certificate{t.source.certificate}
	}
	tr.Proxy = nil
	if proxy != nil {
		if logical.Scheme == "http" && net.ParseIP(logical.Hostname()) == nil || t.source.ntlm != nil && logical.Scheme == "https" {
			// A forward proxy must replace Host with the absolute URI's authority.
			// CONNECT preserves virtual-host routing while pinning the checked IP.
			tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
				return t.tunnel(ctx, network, addr, proxy)
			}
		} else {
			physicalProxy := *proxy
			if t.source.ntlm != nil {
				physicalProxy.User = nil
			}
			tr.Proxy = http.ProxyURL(&physicalProxy)
			if proxy.Scheme == "https" {
				tr.DialTLSContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
					return t.dialProxy(ctx, network, proxy)
				}
			}
		}
	}
	if t.source.ntlm != nil && proxy != nil && logical.Scheme == "http" && net.ParseIP(logical.Hostname()) != nil {
		if t.forwarders == nil {
			t.forwarders = make(map[*http.Transport]http.RoundTripper)
		}
		t.forwarders[tr] = t.source.ntlm.ForwardTransport(tr)
	}
	// Metadata can name many public authorities. Bound retained connection pools;
	// an evicted pool's in-flight requests keep their own transport alive.
	if len(t.clients) >= 32 {
		for old, client := range t.clients {
			client.CloseIdleConnections()
			delete(t.clients, old)
			delete(t.forwarders, client)
			break
		}
	}
	t.clients[key] = tr
	return tr, t.forwarders[tr], t.generation.Load()
}

// After a rotation a request already using the old pool can finish. A
// second drain catches any sockets that became idle as its response ended.
type drainingBody struct {
	io.ReadCloser
	drain func()
}

func (b *drainingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.drain()
	}
	return n, err //nolint:wrapcheck // Preserve the HTTP body reader's io.EOF.
}

func (b *drainingBody) Close() error {
	err := b.ReadCloser.Close()
	b.drain()
	return err //nolint:wrapcheck // The upstream client classifies the body error.
}

// The proxy and destination use separate TLS identities. Repository client
// certificates never authenticate to the proxy.
func (t *secureTransport) dialProxy(
	ctx context.Context,
	network string,
	proxy *url.URL,
) (net.Conn, error) {
	conn, err := t.base.DialContext(ctx, network, proxy.Host)
	if err != nil {
		return nil, safeError(err)
	}
	if proxy.Scheme != "https" {
		return conn, nil
	}
	secure := tls.Client(
		conn,
		t.source.revocation.Apply(&tls.Config{
			MinVersion: tls.VersionTLS12,
			RootCAs:    t.source.roots,
			ServerName: t.source.proxy.Hostname(),
		}, "upstream"),
	)
	if err = secure.HandshakeContext(ctx); err != nil {
		_ = conn.Close()
		return nil, safeError(err)
	}
	return secure, nil
}

func (t *secureTransport) tunnel(
	ctx context.Context,
	network, addr string,
	proxy *url.URL,
) (net.Conn, error) {
	conn, err := t.dialProxy(ctx, network, proxy)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	success := false
	defer func() {
		if !success {
			_ = conn.Close()
		}
	}()
	req, err := http.NewRequestWithContext(ctx, http.MethodConnect, "http://"+addr, nil)
	if err != nil {
		return nil, remote.ErrSecurity
	}
	if t.source.ntlm != nil {
		tunnel, ntlmErr := t.source.ntlm.Connect(ctx, conn, addr, t.base.MaxResponseHeaderBytes)
		success = ntlmErr == nil
		if errors.Is(ntlmErr, outbound.ErrSecurity) {
			return nil, remote.ErrSecurity
		}
		if errors.Is(ntlmErr, outbound.ErrConnection) {
			return nil, remote.ErrConnection
		}
		if ntlmErr != nil {
			return nil, safeError(ntlmErr)
		}
		return tunnel, nil
	}
	if proxy.User != nil {
		password, _ := proxy.User.Password()
		req.SetBasicAuth(proxy.User.Username(), password)
		req.Header.Set("Proxy-Authorization", req.Header.Get("Authorization"))
		req.Header.Del("Authorization")
	}
	if err = req.Write(conn); err != nil {
		return nil, safeError(err)
	}
	// Bound the CONNECT response independently of artifact bytes. The reader's
	// remaining allowance is followed by the raw connection after headers.
	reader := bufio.NewReader(io.LimitReader(conn, t.base.MaxResponseHeaderBytes))
	// The CONNECT body is the caller-owned tunnel, not a response to drain.
	//nolint:bodyclose // the caller owns the tunnel connection, including its body
	res, err := http.ReadResponse(reader, req)
	if err != nil {
		return nil, safeError(err)
	}
	if res.StatusCode != http.StatusOK {
		if res.StatusCode == http.StatusProxyAuthRequired ||
			res.StatusCode == http.StatusForbidden {
			return nil, remote.ErrSecurity
		}
		return nil, remote.ErrConnection
	}
	success = true
	return &bufferedConn{Conn: conn, reader: io.MultiReader(reader, conn)}, nil
}

type bufferedConn struct {
	net.Conn
	reader io.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) {
	n, err := c.reader.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		return n, safeError(err)
	}
	if errors.Is(err, io.EOF) {
		return n, io.EOF
	}
	return n, nil
}
