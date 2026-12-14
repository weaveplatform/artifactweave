package runctx

import (
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation/revocationtest"
)

func TestUnitAxiosRevocation(t *testing.T) {
	revocationtest.WithSystemTrust(t, func(f *revocationtest.Fixture) {
		revocationtest.Cases(t, f, "worker", func(t *testing.T, f *revocationtest.Fixture, set *revocation.Set) func() error {
			routes := chi.NewRouter()
			routes.Get("/", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
			server := f.Server(t, routes)
			fixture := newFixture(t, func(d *Deps) { d.AllowList = []string{server.URL}; d.loopbackOK = true; d.Revocation = set })
			s := fixture.r.Services(Execution{Worker: worker()})
			return func() error { _, err := axiosGet(t, s, server.URL); return err }
		})
	})
}
