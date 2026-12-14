package idtoken

import (
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation/revocationtest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

func TestUnitVerifierRevocation(t *testing.T) {
	revocationtest.WithSystemTrust(t, func(f *revocationtest.Fixture) {
		endpoint := func(proxy bool) revocationtest.Exchange {
			return func(t *testing.T, f *revocationtest.Fixture, s *revocation.Set) func() error {
				router := chi.NewRouter()
				router.Get("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
					if r.ProtoMajor != 2 {
						t.Error("expected HTTP/2 discovery transport")
					}
					fmt.Fprintf(w, `{"jwks_uri":"https://%s/keys"}`, r.Host)
				})
				router.Get("/keys", func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, `{"keys":[]}`) })
				dest := f.Server(t, router)
				v := New(Options{Revocation: s})
				return func() error { _, err := v.fetch(t.Context(), Provider{URL: dest.URL, UseProxy: proxy}); return err }
			}
		}
		t.Run("queued before HTTP2 stream", func(t *testing.T) {
			set := f.Load(t)
			h := chi.NewRouter()
			h.Get("/waiting", func(http.ResponseWriter, *http.Request) {
				t.Error("waiting stream reached a revoked endpoint")
			})
			server := f.Server(t, h)
			v := New(Options{Revocation: set})
			req := storekit.Get[*http.Request](t)(http.NewRequestWithContext(f.RevokeBeforeSend(t, set), http.MethodGet, server.URL+"/waiting", nil))
			res, err := v.direct.Do(req)
			if res != nil {
				_ = res.Body.Close()
			}
			if !errors.Is(err, revocation.ErrRevoked) {
				t.Fatalf("waiting stream bypassed replacement CRL: %v", err)
			}
		})
		t.Run("in-flight HTTP2 exchange", func(t *testing.T) {
			f.Lists(t, 1, nil, nil, f.Now.Add(time.Hour))
			set := f.Load(t)
			release := make(chan struct{})
			finish := sync.OnceFunc(func() { close(release) })
			h := chi.NewRouter()
			h.Get("/held", func(w http.ResponseWriter, r *http.Request) {
				if r.ProtoMajor != 2 {
					t.Error("expected a multiplexed connection")
				}
				w.WriteHeader(http.StatusOK)
				if err := http.NewResponseController(w).Flush(); err != nil {
					t.Error(err)
					return
				}
				select {
				case <-release:
					_, _ = io.WriteString(w, "complete")
				case <-r.Context().Done():
				}
			})
			server := f.Server(t, h)
			t.Cleanup(finish)
			v := New(Options{Revocation: set})
			get := func(path string) (*http.Response, error) {
				req := storekit.Get[*http.Request](t)(http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+path, nil))
				return v.direct.Do(req)
			}
			first := storekit.Get[*http.Response](t)(get("/held"))
			defer first.Body.Close()
			f.Lists(t, 2, nil, []*big.Int{f.Leaf.Cert.SerialNumber}, f.Now.Add(time.Hour))
			changed, err := set.Reload()
			if !changed || err != nil {
				t.Fatal(changed, err)
			}
			next, err := get("/new")
			if next != nil {
				next.Body.Close()
			}
			if !errors.Is(err, revocation.ErrRevoked) {
				t.Fatalf("new exchange: %v", err)
			}
			finish()
			if got := string(storekit.Get[[]byte](t)(io.ReadAll(first.Body))); got != "complete" {
				t.Fatalf("in-flight exchange: %q", got)
			}
		})
		revocationtest.Cases(t, f, "oidc", endpoint(false))
		t.Run("environment proxy transport", func(t *testing.T) { revocationtest.Cases(t, f, "oidc", endpoint(true)) })
	})
}
