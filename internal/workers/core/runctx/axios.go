package runctx

import (
	"cmp"
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/outbound"
)

// axiosConfig is the part of an axios request config the server reads; the
// helper builds it from every axios method's arguments.
type axiosConfig struct {
	Method  string          `json:"method"`
	URL     string          `json:"url"`
	Headers json.RawMessage `json:"headers"`
	Params  map[string]any  `json:"params"`
	Data    json.RawMessage `json:"data"`
	// Timeout is axios's timeout in milliseconds; zero is none. The
	// execution's deadline bounds the request either way.
	Timeout int64 `json:"timeout"`
}

// axios answers clients.axios: one request, sent from the server through
// platform/outbound, never from the helper. It resolves with the response
// whatever its status; the helper rejects as axios does.
func (s *Services) axios(ctx context.Context, args []json.RawMessage) (json.RawMessage, error) {
	req, flag, cancel, err := s.r.outboundRequest(ctx, args)
	if err != nil {
		return nil, err
	}
	defer cancel()
	res, err := s.r.send(req, flag)
	if err != nil {
		return nil, err
	}
	return marshal(res)
}

// forget answers the *AndForget methods: it checks the request as axios
// does, schedules it on the server-wide pool and returns at once with null.
// The request then runs for at most forgetTimeout; its outcome is logged at
// debug and is not part of the execution's result.
//
//nolint:contextcheck // the request outlives the call by design: it runs on the runtime's lifetime
func (s *Services) forget(ctx context.Context, args []json.RawMessage) (json.RawMessage, error) {
	r := s.r
	if r.life.Err() != nil {
		return nil, ErrForgetBusy
	}
	select {
	case r.forget <- struct{}{}:
	case <-ctx.Done():
		return nil, ErrForgetBusy
	case <-r.life.Done():
		return nil, ErrForgetBusy
	}
	fctx, cancel := context.WithTimeout(r.life, forgetTimeout)
	req, flag, cancelReq, err := r.outboundRequest(fctx, args)
	if err != nil {
		cancel()
		<-r.forget
		return nil, err
	}
	key := s.exec.Worker.Key
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		cancelReq()
		cancel()
		<-r.forget
		return nil, ErrForgetBusy
	}
	r.wg.Add(1)
	r.mu.Unlock()
	go func() {
		defer r.wg.Done()
		defer func() { <-r.forget }()
		defer cancel()
		defer cancelReq()
		host := req.URL.Hostname()
		res, err := r.send(req, flag)
		if err != nil {
			r.deps.Log.DebugContext(fctx, "worker fire-and-forget request failed", "worker", key, "host", host, "error", err)
			return
		}
		r.deps.Log.DebugContext(fctx, "worker fire-and-forget request sent", "worker", key, "host", host, "status", res.Status)
	}()
	return json.RawMessage("null"), nil
}

// outboundRequest checks and builds the request args describe. The URL
// must be http or https, on the allow-list, not this instance's origin and
// not loopback; resolve and outbound's policy check the addresses it
// resolves to when it is sent. A refusal sends nothing.
func (r *Runtime) outboundRequest(ctx context.Context, args []json.RawMessage) (
	*http.Request, *atomic.Bool, context.CancelFunc, error,
) {
	var c axiosConfig
	if len(args) == 0 || json.Unmarshal(args[0], &c) != nil {
		return nil, nil, nil, errBadConfig
	}
	u, err := url.Parse(c.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, nil, nil, ErrHostRefused
	}
	if r.refusedHost(u) {
		return nil, nil, nil, ErrHostRefused
	}
	ok, _ := r.allowed(u)
	if !ok {
		return nil, nil, nil, ErrHostRefused
	}
	if len(c.Params) > 0 {
		q := u.Query()
		for k, v := range c.Params {
			addParam(q, k, v)
		}
		u.RawQuery = q.Encode()
	}
	cancel := context.CancelFunc(func() {})
	if c.Timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, time.Duration(c.Timeout)*time.Millisecond)
	}
	flag := &atomic.Bool{}
	ctx = context.WithValue(ctx, refusedKey{}, flag)
	reader, contentType := body(c.Data)
	method := strings.ToUpper(cmp.Or(c.Method, http.MethodGet))
	req, err := http.NewRequestWithContext(ctx, method, u.String(), reader)
	if err != nil {
		cancel()
		return nil, nil, nil, ErrHostRefused
	}
	setHeaders(req, headers(c.Headers), contentType)
	return req, flag, cancel, nil
}

// refusedHost reports a URL axios never reaches, whatever the allow-list
// says: this instance's own origin, which a worker calls through
// platformHttp, and a loopback literal or localhost name. Names that
// resolve to loopback are refused by resolve when the request is sent.
func (r *Runtime) refusedHost(u *url.URL) bool {
	if r.base != nil && outbound.Origin(u) == outbound.Origin(r.base) {
		return true
	}
	if r.deps.loopbackOK {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

// addParam adds one axios params entry: an array as repeated key[] values,
// axios's default serialisation, any other value in its text.
func addParam(q url.Values, key string, v any) {
	switch v := v.(type) {
	case nil:
	case []any:
		for _, item := range v {
			addParam(q, key+"[]", item)
		}
	case string:
		q.Add(key, v)
	default:
		b, _ := json.Marshal(v)
		q.Add(key, string(b))
	}
}

// send sends req through the client of its origin and reads the response.
func (r *Runtime) send(req *http.Request, flag *atomic.Bool) (response, error) {
	_, private := r.allowed(req.URL)
	client, err := r.client(req.URL, private)
	if err != nil {
		return response{}, ErrHostRefused
	}
	res, err := client.Do(req)
	if err != nil {
		return response{}, sendError(err, flag)
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := readCapped(res.Body)
	if errors.Is(err, ErrResponseTooLarge) {
		return response{}, err
	}
	if err != nil {
		return response{}, sendError(err, flag)
	}
	return toResponse(res.StatusCode, res.Header, raw), nil
}

// sendError maps outbound's classified errors to a script's text, which
// never names an address.
func sendError(err error, flag *atomic.Bool) error {
	switch {
	case flag.Load(), errors.Is(err, outbound.ErrSecurity):
		return ErrHostRefused
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return ErrTimeout
	}
	return ErrNetwork
}

// client returns the outbound client of u's origin, built on first use.
// Each origin has its own policy, so an exact-origin grant reaches private
// addresses for that origin alone.
func (r *Runtime) client(u *url.URL, private bool) (*outbound.Client, error) {
	origin := outbound.Origin(u)
	return r.clients.get(origin, func() (*outbound.Client, error) {
		var grants []string
		if private || r.deps.loopbackOK {
			grants = []string{origin}
		}
		policy, err := outbound.NewPolicy(grants, r.resolve)
		if err != nil {
			return nil, fmt.Errorf("outbound policy for a worker: %w", err)
		}
		base := &url.URL{Scheme: strings.ToLower(u.Scheme), Host: u.Host}
		client, err := outbound.NewClient(outbound.ClientOptions{Revocation: r.deps.Revocation, Family: "worker", Base: base, Policy: policy, SocketTimeout: socketTimeout})
		if err != nil {
			return nil, fmt.Errorf("outbound client for a worker: %w", err)
		}
		return client, nil
	})
}

// clientCache keeps the most recently used outbound clients, one per
// origin, and closes the idle connections of those it evicts.
type clientCache struct {
	mu    sync.Mutex
	size  int
	order *list.List // front is the most recently used
	items map[string]*list.Element
}

type cachedClient struct {
	origin string
	client *outbound.Client
}

func newClientCache(size int) *clientCache {
	return &clientCache{size: size, order: list.New(), items: map[string]*list.Element{}}
}

func (c *clientCache) get(origin string, build func() (*outbound.Client, error)) (*outbound.Client, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[origin]; ok {
		c.order.MoveToFront(el)
		return el.Value.(*cachedClient).client, nil
	}
	client, err := build()
	if err != nil {
		return nil, err
	}
	c.items[origin] = c.order.PushFront(&cachedClient{origin: origin, client: client})
	if c.order.Len() > c.size {
		oldest := c.order.Back()
		c.order.Remove(oldest)
		evicted := oldest.Value.(*cachedClient)
		delete(c.items, evicted.origin)
		// Close refuses new requests and drops idle connections; a request
		// in flight on it finishes on its own context.
		evicted.client.Close()
	}
	return client, nil
}

func (c *clientCache) closeAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, el := range c.items {
		el.Value.(*cachedClient).client.Close()
	}
	c.items = map[string]*list.Element{}
	c.order.Init()
}
