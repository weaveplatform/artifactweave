package upstream

import (
	"crypto/tls"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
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
	t.Run("queued before upstream write", func(t *testing.T) {
		set := f.Load(t)
		st := inmem.New()
		c := repo.Config{Key: "crl", Class: repo.Remote, URL: target.URL}
		opts := ResolverOptions{Revocation: set, RootCAsPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.Root.Cert.Raw})}
		saveRepo(t, st, c)
		client := clientFor(t, c, resolveFor(t, resolverFor(t, st, opts), c))
		res, err := client.Do(f.RevokeBeforeSend(t, set), remote.Request{Method: http.MethodGet, Path: "item"})
		if res != nil {
			_ = res.Body.Close()
		}
		if !errors.Is(err, remote.ErrSecurity) {
			t.Fatalf("upstream request bypassed replacement CRL: %v", err)
		}
	})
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
				ctx := t.Context()
				if proxy {
					ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
						if _, ok := info.Conn.(*tls.Conn); !ok {
							t.Errorf("proxy returned %T, want *tls.Conn", info.Conn)
						}
					}})
				}
				res, err := client.Do(ctx, remote.Request{Method: http.MethodGet, Path: "item"})
				if err != nil {
					return err
				}
				defer res.Body.Close()
				if proxy &&
					(res.TLS == nil || !res.TLS.HandshakeComplete || len(res.TLS.VerifiedChains) == 0 || !res.TLS.PeerCertificates[0].Equal(f.Leaf.Cert) || res.ProtoMajor != 1) {
					t.Error("missing verified HTTPS proxy state or unexpected upstream protocol")
				}
				_, err = io.Copy(io.Discard, res.Body)
				return err
			}
		}
	}
	revocationtest.Cases(t, f, "upstream", build(false))
	t.Run("HTTPS proxy", func(t *testing.T) { revocationtest.Cases(t, f, "upstream", build(true)) })
}
