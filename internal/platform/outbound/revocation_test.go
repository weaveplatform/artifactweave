package outbound

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation/revocationtest"
)

func TestUnitClientRevocation(t *testing.T) {
	f := revocationtest.New(t)
	routes := chi.NewRouter()
	routes.Get("/", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	target := f.Server(t, routes)
	base := parsed(t, target.URL)
	policy, err := NewPolicy([]string{target.URL}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, opts := range []ClientOptions{{Base: base, Policy: policy, Family: "peer"}, {Base: base, Policy: policy, Revocation: revocation.Off()}} {
		if c, err := NewClient(opts); c != nil || !errors.Is(err, ErrConfiguration) {
			t.Fatal(c, err)
		}
	}
	build := func(proxy *url.URL) revocationtest.Exchange {
		return func(t *testing.T, f *revocationtest.Fixture, s *revocation.Set) func() error {
			c, err := NewClient(ClientOptions{Base: base, Proxy: proxy, Policy: policy, Family: "peer", Revocation: s, RootCAs: f.Roots})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(c.Close)
			return func() error {
				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base.String(), nil)
				if err != nil {
					t.Fatal(err)
				}
				res, err := c.Do(req)
				if err != nil {
					return err
				}
				defer res.Body.Close()
				_, err = io.Copy(io.Discard, res.Body)
				return err
			}
		}
	}
	revocationtest.Cases(t, f, "peer", build(nil))
	t.Run("HTTPS proxy", func(t *testing.T) {
		// The proxy owns this fixed HTTP fixture. Only its TLS leg can
		// produce a revocation refusal. Nothing is forwarded off-process.
		origin := httptest.NewServer(routes)
		t.Cleanup(origin.Close)
		base = parsed(t, origin.URL)
		proxyRoutes := chi.NewRouter()
		proxyRoutes.Method(http.MethodConnect, "/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Host != base.Host {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			conn, rw, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			if err = conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Error(err)
				return
			}
			if _, err = rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
				t.Error(err)
				return
			}
			if err = rw.Flush(); err != nil {
				t.Error(err)
				return
			}
			for {
				req, err := http.ReadRequest(rw.Reader)
				if err != nil {
					return
				}
				req.Body.Close()
				if req.Method != http.MethodGet || req.Host != base.Host {
					t.Error("unexpected tunnel request")
					return
				}
				if _, err = rw.WriteString("HTTP/1.1 204 No Content\r\n\r\n"); err != nil {
					return
				}
				if err = rw.Flush(); err != nil {
					return
				}
			}
		}))
		proxy := parsed(t, f.Server(t, proxyRoutes).URL)
		policy, err = NewPolicy([]string{proxy.String(), base.String()}, nil)
		if err != nil {
			t.Fatal(err)
		}
		revocationtest.Cases(t, f, "peer", build(proxy))
	})
}

// Occupy the only connection with a streaming PUT. The waiting request has
// no GetBody, so moving it requires preserving ownership of the unread body.
func TestUnitQueuedRevocation(t *testing.T) {
	for _, name := range []string{"revoked", "unchanged trust", "original context canceled", "assigned before first write"} {
		t.Run(name, func(t *testing.T) {
			f := revocationtest.New(t)
			set := f.Load(t)
			var sent, active atomic.Int32
			started := make(chan struct{})
			h := chi.NewRouter()
			h.Put("/active", func(w http.ResponseWriter, r *http.Request) {
				if active.Add(1) != 1 {
					t.Error("partly sent upload replayed")
					return
				}
				b := make([]byte, 1)
				if _, err := io.ReadFull(r.Body, b); err != nil || string(b) != "a" {
					t.Error("missing upload prefix", err)
				}
				close(started)
				if rest, err := io.ReadAll(r.Body); err != nil || string(rest) != "bc" {
					t.Error("active exchange interrupted", err)
				}
				w.WriteHeader(http.StatusNoContent)
			})
			h.Put("/waiting", func(w http.ResponseWriter, r *http.Request) {
				sent.Add(1)
				if body, err := io.ReadAll(r.Body); err != nil || string(body) != "once" {
					t.Error("waiting body", string(body), err)
				}
				w.WriteHeader(http.StatusNoContent)
			})
			target := f.Server(t, h)
			base := parsed(t, target.URL)
			policy, err := NewPolicy([]string{target.URL}, nil)
			if err != nil {
				t.Fatal(err)
			}
			c, err := NewClient(ClientOptions{Base: base, Policy: policy, Family: "push", Revocation: set, RootCAs: f.Roots})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(c.Close)
			c.pool.(*changingTransport).active.tr.MaxConnsPerHost = 1
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			send := func(ctx context.Context, path string, body io.Reader) <-chan error {
				req, err := http.NewRequestWithContext(ctx, http.MethodPut, target.URL+path, body)
				if err != nil {
					t.Fatal(err)
				}
				done := make(chan error, 1)
				go func() {
					res, err := c.Do(req)
					if res != nil {
						_ = res.Body.Close()
					}
					done <- err
				}()
				return done
			}
			reader, writer := io.Pipe()
			defer writer.Close()
			var upload <-chan error
			if name != "assigned before first write" {
				upload = send(ctx, "/active", reader)
				if _, err := io.WriteString(writer, "a"); err != nil {
					t.Fatal(err)
				}
				select {
				case <-started:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			var revoked []*big.Int
			var want error
			var wantSent int32
			switch name {
			case "revoked", "assigned before first write":
				revoked = []*big.Int{f.Leaf.Cert.SerialNumber}
				want = ErrSecurity
			case "original context canceled":
				want = context.Canceled
			default:
				wantSent = 1
			}
			f.Lists(t, 2, nil, revoked, f.Now.Add(time.Hour))
			waitCtx, stop := context.WithCancel(ctx)
			defer stop()
			ready, release := make(chan struct{}), make(chan struct{})
			resume := sync.OnceFunc(func() { close(release) })
			defer resume()
			var attempts atomic.Int32
			trace := &httptrace.ClientTrace{GetConn: func(string) {
				n := attempts.Add(1)
				if n == 1 && upload != nil {
					close(ready)
				}
				if n == 2 && name == "original context canceled" {
					stop()
				}
			}}
			if upload == nil {
				trace.GotConn = func(httptrace.GotConnInfo) {
					if attempts.Load() == 1 {
						close(ready)
						<-release
					}
				}
			}
			queued := send(httptrace.WithClientTrace(waitCtx, trace), "/waiting", io.NopCloser(strings.NewReader("once")))
			select {
			case <-ready:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if changed, err := set.Reload(); !changed || err != nil {
				t.Fatal(changed, err)
			}
			resume()
			if err := <-queued; !errors.Is(err, want) || sent.Load() != wantSent || attempts.Load() != 2 {
				t.Fatalf("waiting request: err=%v, delivered=%d, attempts=%d", err, sent.Load(), attempts.Load())
			}
			if upload != nil {
				if _, err := io.WriteString(writer, "bc"); err != nil {
					t.Fatal(err)
				}
				if err := writer.Close(); err != nil {
					t.Fatal(err)
				}
				if err := <-upload; err != nil || active.Load() != 1 {
					t.Fatal("active upload", err, active.Load())
				}
			}
		})
	}
}

// A partial socket write pins only that first write. Moving the pool must
// take effect for the next request before the partial write can complete.
func TestUnitFirstWriteRevocation(t *testing.T) {
	f := revocationtest.New(t)
	set := f.Load(t)
	pool := RevocableTransport(&http.Transport{}, set).(*changingTransport)
	defer pool.CloseIdleConnections()
	old := pool.active
	// Hold a first write on each generation, so serial notification would
	// strand one of them whichever callback was selected first.
	h := chi.NewRouter()
	h.Get("/", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	target := f.Server(t, h)
	second := RevocableTransport(&http.Transport{TLSClientConfig: set.Apply(&tls.Config{RootCAs: f.Roots, MinVersion: tls.VersionTLS12}, "peer")}, set).(*changingTransport)
	defer second.CloseIdleConnections()
	send := func() error {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target.URL, nil)
		if err != nil {
			return err
		}
		res, err := second.RoundTrip(req)
		if res != nil {
			_ = res.Body.Close()
		}
		return err
	}
	if err := send(); err != nil {
		t.Fatal(err)
	}
	left, swapped, finish := holdFirstWrite(t, pool, "abc")
	_, otherSwapped, finishOther := holdFirstWrite(t, second, "xy")

	// A copy of a non-replayable body already buffered by net/http
	// must not confer permission to write stale bytes.
	buffered := &dispatch{pool: pool, generation: old}
	body := dispatchBody{io.NopCloser(strings.NewReader("payload")), buffered}
	if _, err := io.ReadAll(&body); err != nil {
		t.Fatal(err)
	}
	if err := body.Close(); err != nil {
		t.Fatal(err)
	}
	f.Lists(t, 2, nil, []*big.Int{f.Leaf.Cert.SerialNumber}, f.Now.Add(time.Hour))
	done := make(chan error, 1)
	go func() { _, err := set.Reload(); done <- err }()
	select {
	case <-swapped.Done():
	case err := <-done:
		t.Fatal("reload passed a partial first write", err)
	case <-time.After(5 * time.Second):
		t.Fatal("rotation waited to swap the pool")
	}
	select {
	case err := <-done:
		t.Fatal("reload passed a partial first write", err)
	default:
	}
	select {
	case <-otherSwapped.Done():
	case err := <-done:
		t.Fatal("reload passed the other first write", err)
	case <-time.After(5 * time.Second):
		t.Fatal("a first write prevented rotating the other pool")
	}
	if err := send(); !errors.Is(err, revocation.ErrRevoked) {
		t.Fatal("second pool reused revoked connection during fanout", err)
	}
	finishOther()
	stale := &dispatchConn{Conn: left}
	stale.next.Store(buffered)
	if n, err := stale.Write([]byte("payload")); n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatal("stale write after buffering", n, err)
	}
	finish()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func holdFirstWrite(t *testing.T, pool *changingTransport, payload string) (net.Conn, context.Context, func()) {
	t.Helper()
	left, right := net.Pipe()
	for _, conn := range []net.Conn{left, right} {
		t.Cleanup(func() { _ = conn.Close() })
		if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	conn := &dispatchConn{Conn: left}
	conn.next.Store(&dispatch{pool: pool, generation: pool.active})
	wrote := make(chan error, 1)
	go func() { _, err := conn.Write([]byte(payload)); wrote <- err }()
	buf := make([]byte, len(payload))
	if _, err := io.ReadFull(right, buf[:1]); err != nil {
		t.Fatal(err)
	}
	// Cancellation of a waiter observes the actual swap without polling.
	swapped, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	pool.mu.Lock()
	pool.pending[&dispatch{pool: pool, generation: pool.active, cancel: cancel}] = struct{}{}
	pool.mu.Unlock()
	return left, swapped, func() {
		t.Helper()
		if _, err := io.ReadFull(right, buf[1:]); err != nil || string(buf) != payload {
			t.Fatal("partial write", string(buf), err)
		}
		if err := <-wrote; err != nil {
			t.Fatal(err)
		}
	}
}

func TestUnitHTTP2HeaderQueueRevocation(t *testing.T) {
	f := revocationtest.New(t)
	set := f.Load(t)
	h := chi.NewRouter()
	h.Get("/warm", func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Error("wanted a multiplexed connection")
		}
		w.WriteHeader(http.StatusNoContent)
	})
	h.Get("/waiting", func(http.ResponseWriter, *http.Request) { t.Error("waiting stream used retired connection") })
	server := f.Server(t, h)
	pool := RevocableTransport(&http.Transport{
		ForceAttemptHTTP2: true,
		TLSClientConfig:   set.Apply(&tls.Config{MinVersion: tls.VersionTLS12, RootCAs: f.Roots}, "oidc"),
	}, set)
	defer pool.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	send := func(ctx context.Context, path string, trace *httptrace.ClientTrace) error {
		req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), http.MethodGet, server.URL+path, nil)
		if err != nil {
			return err
		}
		res, err := pool.RoundTrip(req)
		if res != nil {
			_ = res.Body.Close()
		}
		return err
	}
	var socket *dispatchConn
	if err := send(ctx, "/warm", &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
		socket = info.Conn.(*tls.Conn).NetConn().(*dispatchConn)
	}}); err != nil {
		t.Fatal(err)
	}

	// A header error after GotConn never calls WroteHeaders. The next
	// request must still be able to acquire the writer on this connection.
	var acquired atomic.Bool
	invalid, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { acquired.Store(true) },
	}), http.MethodGet, server.URL+"/waiting", nil)
	if err != nil {
		t.Fatal(err)
	}
	invalid.Header.Set("Connection", "invalid")
	if res, err := pool.RoundTrip(invalid); err == nil || !acquired.Load() {
		if res != nil {
			_ = res.Body.Close()
		}
		t.Fatal("expected HTTP/2 header error after acquiring a stream", err)
	}
	var fields atomic.Int32
	if err := send(ctx, "/warm", &httptrace.ClientTrace{WroteHeaderField: func(string, []string) {
		if len(socket.headers) != 0 {
			t.Error("caller hook held the header writer")
		}
		fields.Add(1)
	}}); err != nil || fields.Load() == 0 {
		t.Fatal("header slot after failed stream", err)
	}

	// Hold the same slot as a stream writing its headers without blocking
	// the other stream in a caller-supplied trace hook.
	select {
	case socket.headers <- struct{}{}:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	defer func() { <-socket.headers }()
	canceled, stop := context.WithCancel(ctx)
	defer stop()
	if err := send(canceled, "/waiting", &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { stop() }}); !errors.Is(err, context.Canceled) {
		t.Fatal("waiting HTTP/2 stream lost cancellation", err)
	}
	started := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		result <- send(ctx, "/waiting", &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
			if !info.Reused {
				t.Error("stream did not queue on the shared connection")
			}
			close(started)
		}})
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	f.Lists(t, 2, nil, []*big.Int{f.Leaf.Cert.SerialNumber}, f.Now.Add(time.Hour))
	if changed, err := set.Reload(); !changed || err != nil {
		t.Fatal(changed, err)
	}
	if err := <-result; !errors.Is(err, revocation.ErrRevoked) {
		t.Fatal("waiting stream", err)
	}
}
