package outbound

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
)

// ClientOptions is immutable trusted connection policy, never request metadata.
// Zero SocketTimeout permits no inactivity deadline; the owner supplies its
// configured default. Explicit proxy credentials are used only for CONNECT.
// NTLM, which requires Proxy, replaces the proxy URL's Basic userinfo: every
// new tunnel negotiates NTLMv2 on its own socket and never falls back to Basic.
type ClientOptions struct {
	Revocation    *revocation.Set
	Family        string
	Base          *url.URL
	Proxy         *url.URL
	NTLM          *NTLMProxy
	Policy        *Policy
	RootCAs       *x509.CertPool
	SocketTimeout time.Duration
	// NoRedirects hands every 3xx answer back to the caller, whatever the
	// method, instead of following a same-origin GET redirect or refusing a
	// write's with ErrRedirect. Webhook delivery records a redirect as the
	// receiver's final answer (DV-219).
	NoRedirects bool
}

// Client sends only to its configured origin and owns its idle connections.
// Active exchanges remain owned by their request contexts during Close.
type Client struct {
	revocation *revocation.Set
	family     string
	pool       Transport
	base       url.URL
	proxy      *url.URL
	ntlm       *NTLMProxy
	policy     *Policy
	roots      *x509.CertPool
	timeout    time.Duration
	noRedirect bool
	dialer     net.Dialer
	http       *http.Client
	transport  *http.Transport
	closed     atomic.Bool
}

// NewClient validates and snapshots options without DNS or network I/O.
func NewClient(options ClientOptions) (*Client, error) {
	if options.Revocation == nil || options.Family == "" || checkAuthority(options.Base) != nil || options.Policy == nil || options.SocketTimeout < 0 ||
		options.NTLM != nil && options.Proxy == nil {
		return nil, ErrConfiguration
	}
	c := &Client{
		revocation: options.Revocation, family: options.Family,
		base: *options.Base, ntlm: options.NTLM, policy: options.Policy, timeout: options.SocketTimeout,
		noRedirect: options.NoRedirects,
		dialer:     net.Dialer{Timeout: options.SocketTimeout, KeepAlive: 30 * time.Second},
	}
	if options.RootCAs != nil {
		c.roots = options.RootCAs.Clone()
	}
	if options.Proxy != nil {
		proxy := *options.Proxy
		proxy.User = nil
		if checkAuthority(&proxy) != nil || proxy.RawQuery != "" || proxy.Path != "" && proxy.Path != "/" {
			return nil, ErrConfiguration
		}
		if options.NTLM == nil {
			proxy.User = options.Proxy.User
		}
		c.proxy = &proxy
	}
	c.transport = &http.Transport{
		DialContext: c.dial, TLSClientConfig: c.revocation.Apply(&tls.Config{MinVersion: tls.VersionTLS12, RootCAs: c.roots}, c.family),
		MaxIdleConns: 32, MaxIdleConnsPerHost: 10, MaxConnsPerHost: 32, IdleConnTimeout: IdleConnTimeout(c.timeout),
		TLSHandshakeTimeout: c.timeout, ResponseHeaderTimeout: c.timeout, ExpectContinueTimeout: time.Second,
		DisableCompression: true, MaxResponseHeaderBytes: 1 << 20,
		// Per-socket inactivity deadlines cannot safely multiplex HTTP/2 streams.
		TLSNextProto: map[string]func(string, *tls.Conn) http.RoundTripper{},
	}
	c.pool = RevocableTransport(c.transport, c.revocation)
	c.http = &http.Client{Transport: checkedTransport{c}, CheckRedirect: c.redirect}
	return c, nil
}

// Do returns a caller-owned response body on success, regardless of status.
// It preserves only safe error classifications, never a url.Error's target.
func (c *Client) Do(req *http.Request) (*http.Response, error) {
	if req == nil {
		return nil, ErrRequest
	}
	if req.URL == nil {
		return nil, c.refuse(req, ErrRequest)
	}
	if c.closed.Load() {
		return nil, c.refuse(req, ErrClosed)
	}
	if checkAuthority(req.URL) != nil || Origin(req.URL) != Origin(&c.base) {
		return nil, c.refuse(req, ErrSecurity)
	}
	request := req.Clone(req.Context())
	request.Host = request.URL.Host
	request.Header.Del("Proxy-Authorization")
	mutating := request.Method != http.MethodGet && request.Method != http.MethodHead
	if mutating {
		// net/http treats an idempotency header plus GetBody as permission to
		// replay a write. Recovery belongs to the durable business driver.
		request.GetBody = nil
		request.Header.Del("Idempotency-Key")
		request.Header.Del("X-Idempotency-Key")
	}
	response, err := c.http.Do(request) //nolint:gosec // G704: fixed origin above; checkedTransport pins destination and proxy IPs.
	if err != nil {
		// net/http closes the response on redirect errors; every other error
		// returns no response. Returning that closed object would mislead owners.
		return nil, SafeError(err)
	}
	if mutating && !c.noRedirect && redirectStatus(response.StatusCode) {
		if err := response.Body.Close(); err != nil {
			return nil, errors.Join(ErrRedirect, SafeError(err))
		}
		return nil, ErrRedirect
	}
	response.Body = safeBody{response.Body}
	return response, nil
}

func redirectStatus(status int) bool {
	return status == http.StatusMovedPermanently || status == http.StatusFound || status == http.StatusSeeOther ||
		status == http.StatusTemporaryRedirect || status == http.StatusPermanentRedirect
}

type safeBody struct{ io.ReadCloser }

func (b safeBody) Read(body []byte) (int, error) {
	n, err := b.ReadCloser.Read(body)
	if err == nil {
		return n, nil
	}
	if errors.Is(err, io.EOF) {
		return n, io.EOF
	}
	return n, SafeError(err)
}

func (b safeBody) Close() error {
	if err := b.ReadCloser.Close(); err != nil {
		return SafeError(err)
	}
	return nil
}

func (c *Client) refuse(req *http.Request, refusal error) error {
	if req.Body != nil {
		if err := req.Body.Close(); err != nil {
			return errors.Join(refusal, SafeError(err))
		}
	}
	return refusal
}

func (c *Client) redirect(req *http.Request, via []*http.Request) error {
	if c.noRedirect {
		return http.ErrUseLastResponse
	}
	if len(via) == 0 || len(via) >= 10 || checkAuthority(req.URL) != nil || Origin(req.URL) != Origin(&c.base) {
		return ErrRedirect
	}
	if method := via[0].Method; method != http.MethodGet && method != http.MethodHead {
		return ErrRedirect
	}
	return nil
}

// Close prevents new requests and releases idle connections. The application
// cancels the contexts of active operations before waiting for their workers.
// An active request whose bodyless answer is being handed over when Close
// releases its connection fails with ErrConnection (IdleConnectionLost).
func (c *Client) Close() {
	c.closed.Store(true)
	c.pool.CloseIdleConnections()
}

type dialPlan struct {
	targets []string
	proxies []string
}

type (
	planKey          struct{}
	checkedTransport struct{ client *Client }
)

func (t checkedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	c := t.client
	if c.closed.Load() {
		return nil, c.refuse(req, ErrClosed)
	}
	lookupCtx := req.Context()
	if c.timeout > 0 {
		var cancel context.CancelFunc
		lookupCtx, cancel = context.WithTimeout(lookupCtx, c.timeout)
		defer cancel()
	}
	targets, err := c.policy.Addresses(lookupCtx, req.URL)
	if err != nil {
		return nil, c.refuse(req, SafeError(err))
	}
	plan := dialPlan{targets: targets}
	if c.proxy != nil {
		proxy := *c.proxy
		proxy.User = nil
		plan.proxies, err = c.policy.Addresses(lookupCtx, &proxy)
		if err != nil {
			return nil, c.refuse(req, SafeError(err))
		}
	}
	request := req.Clone(context.WithValue(req.Context(), planKey{}, plan))
	response, err := c.pool.RoundTrip(request)
	if err != nil {
		return nil, SafeError(err)
	}
	return response, nil
}

func (c *Client) dial(ctx context.Context, network, _ string) (net.Conn, error) {
	plan, ok := ctx.Value(planKey{}).(dialPlan)
	if !ok || len(plan.targets) == 0 {
		return nil, ErrSecurity
	}
	last := ErrConnection
	for _, target := range plan.targets {
		if err := ctx.Err(); err != nil {
			return nil, SafeError(err)
		}
		var conn net.Conn
		var err error
		if c.proxy != nil {
			conn, err = c.tunnel(ctx, network, target, plan.proxies)
		} else {
			conn, err = c.direct(ctx, network, target)
		}
		if err == nil {
			return conn, nil
		}
		last = SafeError(err)
		if !errors.Is(last, ErrConnection) {
			return nil, last
		}
	}
	return nil, last
}

func (c *Client) direct(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := c.dialer.DialContext(ctx, network, address)
	if err != nil {
		return nil, SafeError(err)
	}
	return SocketTimeoutConn(conn, c.timeout), nil
}

// SafeError discards network endpoint text while preserving actionable causes.
func SafeError(err error) error {
	var request *url.Error
	if errors.As(err, &request) {
		return SafeError(request.Err)
	}
	for _, known := range []error{context.Canceled, context.DeadlineExceeded, ErrSecurity, ErrRedirect, ErrClosed, ErrConfiguration, ErrConnection} {
		if errors.Is(err, known) {
			return known
		}
	}
	var certificate *tls.CertificateVerificationError
	if errors.As(err, &certificate) || errors.Is(err, revocation.ErrRevoked) || errors.Is(err, revocation.ErrStale) || errors.Is(err, revocation.ErrUnverified) {
		return ErrSecurity
	}
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		return context.DeadlineExceeded
	}
	var connection *net.OpError
	if errors.As(err, &connection) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		IdleConnectionLost(err) {
		return ErrConnection
	}
	return ErrRequest
}

// Transport is a connection pool that can shed its idle connections.
type Transport interface {
	http.RoundTripper
	CloseIdleConnections()
}

// RevocableTransport retires the entire connection pool on a trust change.
// OIDC may multiplex HTTP/2, so merely draining idle sockets is insufficient.
func RevocableTransport(base *http.Transport, s *revocation.Set) Transport {
	if !s.Enabled() {
		return base
	}
	p := &changingTransport{base: base, pending: make(map[*dispatch]struct{})}
	p.active = p.newGeneration()
	// Eviction can race a request that still holds the pool. Keep the
	// subscription until that last user goes away, without retaining routers
	// or old repository clients through the runtime's long-lived Set.
	ref := weak.Make(p)
	stop := s.OnChange(func() {
		if pool := ref.Value(); pool != nil {
			pool.rotate()
		}
	})
	runtime.AddCleanup(p, func(unsubscribe func()) { unsubscribe() }, stop)
	return p
}

type changingTransport struct {
	mu      sync.Mutex
	base    *http.Transport
	active  *poolGeneration
	pending map[*dispatch]struct{}
}

type poolGeneration struct {
	tr          *http.Transport
	retired     atomic.Bool
	firstWrites sync.WaitGroup
}

func (p *changingTransport) newGeneration() *poolGeneration {
	tr := p.base.Clone()
	dial := tr.DialContext
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	tr.DialContext = guardDial(dial)
	return &poolGeneration{tr: tr}
}

func (p *changingTransport) rotate() {
	p.mu.Lock()
	old := p.active
	old.retired.Store(true)
	p.active = p.newGeneration()
	for d := range p.pending {
		d.moved = true
		d.cancel()
		delete(p.pending, d)
	}
	p.mu.Unlock()
	old.tr.CloseIdleConnections()
	// No first write can register on old after the swap. Wait outside mu
	// so the current pool can serve requests while old headers flush.
	old.firstWrites.Wait()
}

func (p *changingTransport) CloseIdleConnections() {
	p.mu.Lock()
	tr := p.active.tr
	p.mu.Unlock()
	tr.CloseIdleConnections()
}

func (p *changingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	for {
		ctx, cancel := context.WithCancel(req.Context())
		d := &dispatch{pool: p, cancel: cancel}
		p.mu.Lock()
		g := p.active
		d.generation = g
		p.pending[d] = struct{}{}
		p.mu.Unlock()

		attempt := req.WithContext(d.trace(ctx))
		if req.Body != nil && req.Body != http.NoBody {
			attempt.Body = &dispatchBody{req.Body, d}
		}
		res, err := g.tr.RoundTrip(attempt)
		d.finishHeaders()
		claimed := d.claim()
		if err == nil {
			res.Body = &generationBody{ReadCloser: res.Body, pool: g, cancel: cancel}
			return res, nil
		}
		cancel()
		g.drain()
		if claimed {
			return nil, err //nolint:wrapcheck // Preserve the caller's transport error classification.
		}
		// Only retirements before dispatch reach here. Reuse the original
		// context and unread body, never GetBody or a fresh timeout.
	}
}

// HTTP/1 may assign a socket to a waiter just as the pool retires.
// Cancellation alone cannot stop net/http's concurrent write loop.
type dispatch struct {
	pool        *changingTransport
	generation  *poolGeneration
	cancel      context.CancelFunc
	moved       bool
	headerSlot  chan struct{}
	headerHooks []func()
}

// Once a body is read or closed it cannot move, even if net/http buffered
// the entire payload. Claiming the body does not authorize a socket write.
func (d *dispatch) claim() bool {
	d.pool.mu.Lock()
	defer d.pool.mu.Unlock()
	delete(d.pool.pending, d)
	return !d.moved
}

func (d *dispatch) beginWrite(slot chan struct{}) bool {
	d.pool.mu.Lock()
	defer d.pool.mu.Unlock()
	if d.generation != d.pool.active {
		return false
	}
	delete(d.pool.pending, d)
	d.headerSlot = slot
	d.generation.firstWrites.Add(1)
	return true
}

func (d *dispatch) trace(ctx context.Context) context.Context {
	// WithClientTrace composes caller hooks onto our private trace. Never
	// wait for a caller hook while holding a header slot or a write claim.
	trace := &httptrace.ClientTrace{}
	ctx = httptrace.WithClientTrace(ctx, trace)
	acquired, written, field := trace.GotConn, trace.WroteHeaders, trace.WroteHeaderField
	trace.GotConn = func(info httptrace.GotConnInfo) {
		d.finishHeaders()
		if acquired != nil {
			acquired(info)
		}
		d.gotConn(ctx, info.Conn)
	}
	trace.WroteHeaders = func() {
		d.finishHeaders()
		if written != nil {
			written()
		}
	}
	if field != nil {
		trace.WroteHeaderField = func(k string, values []string) {
			d.pool.mu.Lock()
			if d.headerSlot != nil {
				d.headerHooks = append(d.headerHooks, func() { field(k, values) })
				d.pool.mu.Unlock()
				return
			}
			d.pool.mu.Unlock()
			field(k, values)
		}
	}
	return ctx
}

func (d *dispatch) gotConn(ctx context.Context, conn net.Conn) {
	var h2 bool
	for {
		secure, ok := conn.(*tls.Conn)
		if !ok {
			break
		}
		h2 = h2 || secure.ConnectionState().NegotiatedProtocol == "h2"
		conn = secure.NetConn()
	}
	guarded, ok := conn.(*dispatchConn)
	if !ok {
		d.cancel()
		return
	}
	if !h2 {
		guarded.next.Store(d)
		return
	}
	// HTTP/2 reserves a stream before waiting on the connection's header
	// writer. Mirror that serialization so a waiting stream is still movable
	// and retirement only waits for the header block actually being sent.
	select {
	case <-ctx.Done():
	case guarded.headers <- struct{}{}:
		if !d.beginWrite(guarded.headers) {
			<-guarded.headers
			d.cancel()
		}
	}
}

// A request can fail before WroteHeaders, including during header encoding.
// The error path and trace callback may race, so release exactly once.
func (d *dispatch) finishHeaders() {
	d.pool.mu.Lock()
	slot, hooks := d.headerSlot, d.headerHooks
	d.headerSlot, d.headerHooks = nil, nil
	d.pool.mu.Unlock()
	if slot != nil {
		<-slot
		d.generation.firstWrites.Done()
		for _, hook := range hooks {
			hook()
		}
	}
}

type dispatchConn struct {
	net.Conn
	next    atomic.Pointer[dispatch]
	headers chan struct{}
}

// GuardTLSConn wraps the raw socket before a custom DialTLSContext performs
// its handshake. Returning the resulting *tls.Conn directly preserves the
// verified TLS state and ALPN that net/http reads from a custom dialer.
func GuardTLSConn(conn net.Conn) net.Conn {
	return &dispatchConn{Conn: conn, headers: make(chan struct{}, 1)}
}

type dialFunc func(context.Context, string, string) (net.Conn, error)

func guardDial(dial dialFunc) dialFunc {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return GuardTLSConn(conn), nil
	}
}

func (c *dispatchConn) Write(b []byte) (int, error) {
	// The body may already be buffered, or net/http may have assigned a
	// second socket after a failure. Neither permits a send on a retired pool.
	if d := c.next.Swap(nil); d != nil {
		if !d.beginWrite(nil) {
			return 0, context.Canceled
		}
		defer d.generation.firstWrites.Done()
	}
	return c.Conn.Write(b) //nolint:wrapcheck // net/http must see the original socket error.
}

// A transport closes even an unread body when canceled. Only the attempt
// that owns the stream may read or close it.
type dispatchBody struct {
	io.ReadCloser
	d *dispatch
}

func (b *dispatchBody) Read(p []byte) (int, error) {
	if !b.d.claim() {
		return 0, context.Canceled
	}
	return b.ReadCloser.Read(p) //nolint:wrapcheck // Preserve io.EOF.
}

func (b *dispatchBody) Close() error {
	if !b.d.claim() {
		return nil
	}
	return b.ReadCloser.Close() //nolint:wrapcheck // Preserve the request body's close error.
}

func (g *poolGeneration) drain() {
	if g.retired.Load() {
		g.tr.CloseIdleConnections()
	}
}

type generationBody struct {
	io.ReadCloser
	pool   *poolGeneration
	cancel context.CancelFunc
}

func (b *generationBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.cancel()
		b.pool.drain()
	}
	return n, err //nolint:wrapcheck // Body readers must receive io.EOF verbatim.
}

func (b *generationBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	b.pool.drain()
	return err //nolint:wrapcheck // Preserve the underlying body close error.
}
