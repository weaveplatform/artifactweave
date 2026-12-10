package outbound

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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
