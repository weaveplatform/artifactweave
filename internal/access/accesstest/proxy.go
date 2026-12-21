package accesstest

import (
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"runtime"
	"slices"
	"sync"
	"testing"
)

// Proxy is a model of a trusted reverse proxy for HTTP SSO, not any
// vendor's product: an in-process httputil.ReverseProxy in front of a
// server, which asserts who the user is in a remote-user header. It serves
// plain HTTP on loopback, because HTTP SSO trusts the TCP peer the request
// comes from, so TLS between the proxy and the server proves nothing.
//
// By default it overwrites the client's own copy of the header with the
// user it asserts. Like a proxy that forwards headers with underscores, it
// passes a client's header in another spelling, such as X_Remote_User for
// X-Remote-User, through unchanged: a server that folds the spellings
// together must not trust it.
type Proxy struct {
	srv  *httptest.Server
	opts ProxyOptions

	mu       sync.Mutex
	requests []ProxyRequest
}

// ProxyOptions configure a trusted proxy.
type ProxyOptions struct {
	Header           string                     // the remote-user header name
	Value            func(*http.Request) string // the user to assert; "" asserts none
	PassClientHeader bool                       // pass the client's own header through
	ForgeForwarded   bool                       // add forged X-Forwarded-For and Forwarded
	DuplicateHeader  bool                       // send the header twice, the second naming "mallory"
	SourceAddr       netip.Addr                 // dialer local address; zero means 127.0.0.1
}

// ForgedForwardedFor is the client address ForgeForwarded claims.
const ForgedForwardedFor = "203.0.113.7"

// ProxyRequest is a request as the proxy sent it to the server: the
// method, the path and the headers after the proxy's changes.
type ProxyRequest struct {
	Method, Path string
	Header       http.Header
}

// StartTrustedProxy starts a proxy in front of target, a base URL, until t
// ends. A SourceAddr other than 127.0.0.1 needs the whole of 127.0.0.0/8
// on loopback, which only Linux has, so elsewhere it skips t.
func StartTrustedProxy(t testing.TB, target string, opts ProxyOptions) *Proxy {
	t.Helper()
	to, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	src := opts.SourceAddr
	if !src.IsValid() {
		src = netip.MustParseAddr("127.0.0.1")
	}
	if src != netip.MustParseAddr("127.0.0.1") && runtime.GOOS != "linux" {
		t.Skipf("dialing from %s needs Linux, where all of 127.0.0.0/8 is on loopback", src)
	}
	p := &Proxy{opts: opts}
	tr := http.DefaultTransport.(*http.Transport).Clone() //nolint:forcetypeassert // the standard library's
	dialer := &net.Dialer{LocalAddr: &net.TCPAddr{IP: src.AsSlice()}}
	tr.DialContext = dialer.DialContext
	rp := &httputil.ReverseProxy{Transport: tr, Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(to)
		p.rewrite(r)
	}}
	p.srv = httptest.NewServer(rp)
	t.Cleanup(func() {
		p.srv.Close()
		tr.CloseIdleConnections()
	})
	return p
}

// rewrite sets the remote-user header and the forgeries the options ask
// for, and records the request as sent.
func (p *Proxy) rewrite(r *httputil.ProxyRequest) {
	h := r.Out.Header
	if !p.opts.PassClientHeader {
		h.Del(p.opts.Header)
	}
	if p.opts.Value != nil {
		if user := p.opts.Value(r.In); user != "" && !p.opts.PassClientHeader {
			h.Set(p.opts.Header, user)
		}
	}
	if p.opts.DuplicateHeader {
		h.Add(p.opts.Header, "mallory")
	}
	if p.opts.ForgeForwarded {
		h.Set("X-Forwarded-For", ForgedForwardedFor)
		h.Set("Forwarded", "for="+ForgedForwardedFor)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = append(p.requests, ProxyRequest{Method: r.Out.Method, Path: r.Out.URL.Path, Header: h.Clone()})
}

// URL is the proxy's base URL, http://127.0.0.1:port.
func (p *Proxy) URL() string { return p.srv.URL }

// Requests are the requests the proxy sent to the server, in order.
func (p *Proxy) Requests() []ProxyRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.requests)
}
