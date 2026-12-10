package upstream

import (
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation/revocationtest"
)

func TestUnitUpstreamRevocation(t *testing.T) {
	f := revocationtest.New(t)
	routes := chi.NewRouter()
	routes.Get("/item", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	target := f.Server(t, routes)
	build := func(proxy bool) revocationtest.Exchange {
		return func(t *testing.T, f *revocationtest.Fixture, s *revocation.Set) func() error {
			st := inmem.New()
			c := repo.Config{Key: "crl", Class: repo.Remote, URL: target.URL}
			opts := ResolverOptions{Revocation: s, RootCAsPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.Root.Cert.Raw})}
			if proxy {
				plain := httptest.NewServer(routes)
				t.Cleanup(plain.Close)
				c.URL = plain.URL
				c.Proxy = "relay"
				putProxy(t, st, "relay", proxyConfig(t, target.URL), "")
			}
			saveRepo(t, st, c)
			client := clientFor(t, c, resolveFor(t, resolverFor(t, st, opts), c))
			return func() error {
				res, err := client.Do(t.Context(), remote.Request{Method: http.MethodGet, Path: "item"})
				if err != nil {
					return err
				}
				defer res.Body.Close()
				_, err = io.Copy(io.Discard, res.Body)
				return err
			}
		}
	}
	revocationtest.Cases(t, f, "upstream", build(false))
	t.Run("HTTPS proxy", func(t *testing.T) { revocationtest.Cases(t, f, "upstream", build(true)) })
}
