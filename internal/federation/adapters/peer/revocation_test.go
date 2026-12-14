package peer_test

import (
	"io"
	"net/http"
	"testing"

	peeradapter "github.com/weaveplatform/artifactweave/internal/federation/adapters/peer"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation/revocationtest"
)

func TestUnitPeerClientRevocation(t *testing.T) {
	for _, name := range []string{"peer", "pairing"} {
		t.Run(name, func(t *testing.T) {
			revocationtest.Cases(t, revocationtest.New(t), "peer", func(t *testing.T, f *revocationtest.Fixture, s *revocation.Set) func() error {
				rm := newRemote(t)
				rm.ts = f.Server(t, rm.ts.Config.Handler)
				rm.peer.BaseURL = rm.ts.URL
				opts := peeradapter.ClientOptions{Revocation: s, RootCAs: f.Roots, Attempts: 1}
				if name == "pairing" {
					rm.handler = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }
					pairing := peeradapter.PairRemote{Factory: rm.factory(t, opts)}
					return func() error { return pairing.Unpair(t.Context(), rm.peer, model.UseFederatedRepo) }
				}
				c := rm.client(t, opts)
				return func() error {
					res, err := c.Do(statusRequest(t, rm))
					if err != nil {
						return err
					}
					defer res.Body.Close()
					_, err = io.Copy(io.Discard, res.Body)
					return err
				}
			})
		})
	}
}
