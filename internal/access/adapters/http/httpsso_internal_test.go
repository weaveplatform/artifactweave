package accesshttp

import (
	"context"
	"errors"
	"net/http"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	accessgen "github.com/weaveplatform/artifactweave/internal/platform/gen/access"
)

// TestUnitHTTPSSOSettingsRechecksCurrentAdministrator: the middleware let an
// administrator in, but inside the transaction the authorizer no longer
// answers admin (a group change committed in between), so both operations
// answer 403 and nothing is written.
func TestUnitHTTPSSOSettingsRechecksCurrentAdministrator(t *testing.T) {
	db := inmem.New()
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
	adminNow := false
	api := accessapi.API{
		Authenticator: &accessapitest.Authenticator{},
		Authorizer: &accessapitest.Authorizer{DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) {
			return &accessapitest.Decider{Admin: adminNow}, nil
		}},
	}
	s := AccessService{accessState{deps: Deps{Store: db, API: api}}}
	body := &accessgen.HttpSsoConfiguration{HttpSsoProxied: ptrTo(true)}
	write := func() error {
		_, err := s.UpsertHttpSsoConfiguration(ctx, accessgen.UpsertHttpSsoConfigurationRequestObject{Body: body})
		return err
	}
	read := func() error {
		_, err := s.GetHttpSsoConfiguration(ctx, accessgen.GetHttpSsoConfigurationRequestObject{})
		return err
	}
	for name, op := range map[string]func() error{"put": write, "get": read} {
		if err := op(); !errors.Is(err, kernel.ErrForbidden) {
			t.Fatalf("%s by a demoted administrator: %v, want 403", name, err)
		}
	}
	if all, err := db.Configs().List(t.Context(), configdoc.ConfigHTTPSSO); err != nil || len(all) != 0 {
		t.Fatalf("a demoted administrator wrote %d documents, %v", len(all), err)
	}
	adminNow = true
	if err := write(); err != nil {
		t.Fatal(err)
	}
	if err := read(); err != nil {
		t.Fatal(err)
	}
	if all, _ := db.Configs().List(t.Context(), configdoc.ConfigHTTPSSO); len(all) != 1 {
		t.Fatal("the administrator's write was not stored")
	}
}

// TestUnitHTTPSSOSettingsAuthorityFailures: a failing current-caller check,
// a one-sided authority binding and a refused principal never reach the
// store, and an internal failure answers 500 naming nothing.
func TestUnitHTTPSSOSettingsAuthorityFailures(t *testing.T) {
	admin := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
	get := func(s AccessService, ctx context.Context) error {
		_, err := s.GetHttpSsoConfiguration(ctx, accessgen.GetHttpSsoConfigurationRequestObject{})
		return err
	}
	revoked := accessapi.API{
		Authenticator: &accessapitest.Authenticator{CurrentFunc: func(context.Context, kernel.Principal) (kernel.Principal, error) {
			return kernel.Principal{}, kernel.ErrBadCredentials
		}},
		Authorizer: &accessapitest.Authorizer{},
	}
	s := AccessService{accessState{deps: Deps{Store: inmem.New(), API: revoked}}}
	if err := get(s, admin); errStatus(err) != http.StatusUnauthorized {
		t.Fatalf("a revoked credential: %v", err)
	}
	oneSided := accessapi.API{Authorizer: &accessapitest.Authorizer{}}
	s = AccessService{accessState{deps: Deps{Store: inmem.New(), API: oneSided}}}
	if err := get(s, admin); errStatus(err) != http.StatusInternalServerError {
		t.Fatalf("a one-sided authority binding: %v", err)
	}
	s = AccessService{accessState{deps: Deps{Store: inmem.New()}}}
	user := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "reader"})
	if err := get(s, user); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("a non-administrator: %v", err)
	}
	if err := get(s, t.Context()); !errors.Is(err, kernel.ErrUnauthenticated) {
		t.Fatalf("an anonymous caller: %v", err)
	}
	if _, err := s.UpsertHttpSsoConfiguration(admin, accessgen.UpsertHttpSsoConfigurationRequestObject{}); errStatus(err) != http.StatusBadRequest {
		t.Fatalf("a PUT without a body: %v", err)
	}
}
