package ldap_test

import (
	"testing"

	"github.com/go-chi/chi/v5"

	accessldap "github.com/weaveplatform/artifactweave/internal/access/adapters/ldap"
	coreldap "github.com/weaveplatform/artifactweave/internal/access/core/ldap"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation/revocationtest"
)

func TestUnitLDAPRevocation(t *testing.T) {
	revocationtest.Cases(t, revocationtest.New(t), "ldap", func(t *testing.T, f *revocationtest.Fixture, set *revocation.Set) func() error {
		srv := f.Server(t, chi.NewRouter())
		client := accessldap.Client{RootCAs: f.Roots, Revocation: set}
		// The directory test for a user-DN pattern opens one real LDAPS session.
		conn := coreldap.Connection{URL: "ldaps://" + srv.Listener.Addr().String()}
		return func() error { return client.Test(t.Context(), conn) }
	})
}
