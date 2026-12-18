package delivery

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/outbound"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
)

// The Event service's documented delivery defaults (system.yaml,
// event.webhooks): five tries in all, ten seconds apart, thirty seconds
// each [D].
const (
	DefaultRetryCount = 5
	DefaultRetryWait  = 10 * time.Second
	DefaultTimeout    = 30 * time.Second
)

// maxResponseBody is how much of a receiver's answer a troubleshooting
// record keeps [I].
const maxResponseBody = 4 << 10

// maxClients bounds the outbound clients kept, one per origin and proxy.
const maxClients = 64

// errNoRevocation is a transport built without the runtime's revocation
// set, which no outbound TLS client may do without.
var errNoRevocation = errors.New("webhook transport has no TLS revocation set")

// ErrProxy is a handler's proxy that is not configured or not usable.
var ErrProxy = errors.New("webhook proxy unavailable")

// ProxyResolver returns a named proxy's URL, with its credentials, and its
// NTLM identity when it has one. kernel.ErrNotFound for an unknown name.
type ProxyResolver func(ctx context.Context, key string) (*url.URL, *outbound.NTLMProxy, error)

// Response is what a receiver answered, its body cut to 4 KiB.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// Retryable reports whether the Event service retries an attempt that
// ended with r and err: when the request could not be sent, or the
// receiver answered 500 or above [D].
func Retryable(r *Response, err error) bool {
	if err != nil {
		return !errors.Is(err, ErrContent) && !errors.Is(err, ErrProxy) && !errors.Is(err, outbound.ErrSecurity)
	}
	return r.Status >= http.StatusInternalServerError
}

// Transport sends rendered requests through platform/outbound: DNS answers
// are checked, private targets are refused unless AllowPrivateTargets
// (event.security.blacklist.enabled false) [D], and no redirect is ever
// followed (DV-219).
type Transport struct {
	// Revocation is the runtime's TLS revocation set; required.
	Revocation          *revocation.Set
	Timeout             time.Duration
	AllowPrivateTargets bool
	Proxies             ProxyResolver
	// Lookup resolves host names; nil uses the system resolver.
	Lookup func(context.Context, string) ([]net.IPAddr, error)

	mu      sync.Mutex
	clients map[string]*outbound.Client
	order   []string
}

func (t *Transport) timeout() time.Duration {
	if t.Timeout > 0 {
		return t.Timeout
	}
	return DefaultTimeout
}

// Send performs one attempt. The timeout covers connecting, the request
// and reading the answer [D]. A response of any status is returned with a
// nil error.
func (t *Transport) Send(ctx context.Context, r Request) (*Response, error) {
	u, err := url.Parse(r.URL)
	if err != nil {
		return nil, fmt.Errorf("%w: the URL is not valid", ErrContent)
	}
	client, err := t.client(ctx, u, r.Proxy)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, t.timeout())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, r.Method, r.URL, bytes.NewReader(r.Body))
	if err != nil {
		return nil, fmt.Errorf("%w: the request could not be built", ErrContent)
	}
	req.Header = r.Header.Clone()
	res, err := client.Do(req)
	if err != nil {
		return nil, err //nolint:wrapcheck // outbound's safe classification is the record's error
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBody))
	if err != nil {
		return nil, err //nolint:wrapcheck // as above
	}
	return &Response{Status: res.StatusCode, Header: res.Header.Clone(), Body: body}, nil
}

// client returns the outbound client of u's origin through proxy, built on
// first use. A private target's origin is granted alone, so an allowed
// private receiver never opens the rest of the private network to a
// redirect: none is followed anyway.
func (t *Transport) client(ctx context.Context, u *url.URL, proxy string) (*outbound.Client, error) {
	base := &url.URL{Scheme: strings.ToLower(u.Scheme), Host: u.Host}
	var (
		proxyURL *url.URL
		ntlm     *outbound.NTLMProxy
	)
	if proxy != "" {
		if t.Proxies == nil {
			return nil, ErrProxy
		}
		var err error
		if proxyURL, ntlm, err = t.Proxies(ctx, proxy); err != nil || proxyURL == nil {
			return nil, ErrProxy
		}
	}
	key := outbound.Origin(base) + "\x00" + proxy
	t.mu.Lock()
	defer t.mu.Unlock()
	if c, ok := t.clients[key]; ok {
		return c, nil
	}
	var grants []string
	if t.AllowPrivateTargets {
		grants = []string{outbound.Origin(base)}
		if proxyURL != nil {
			grants = append(grants, outbound.Origin(proxyURL))
		}
	}
	policy, err := outbound.NewPolicy(grants, t.Lookup)
	if err != nil {
		return nil, fmt.Errorf("%w: the URL is not valid", ErrContent)
	}
	if t.Revocation == nil {
		return nil, errNoRevocation
	}
	c, err := outbound.NewClient(outbound.ClientOptions{
		Revocation: t.Revocation, Family: "webhook", Base: base, Proxy: proxyURL, NTLM: ntlm, Policy: policy,
		SocketTimeout: t.timeout(), NoRedirects: true,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: the URL is not valid", ErrContent)
	}
	if t.clients == nil {
		t.clients = map[string]*outbound.Client{}
	}
	t.clients[key] = c
	t.order = append(t.order, key)
	if len(t.order) > maxClients {
		oldest := t.order[0]
		t.order = t.order[1:]
		t.clients[oldest].Close()
		delete(t.clients, oldest)
	}
	return c, nil
}

// Close releases every client's idle connections.
func (t *Transport) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, c := range t.clients {
		c.Close()
	}
	t.clients, t.order = nil, nil
}
