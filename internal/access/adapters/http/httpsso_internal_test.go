package accesshttp

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	accessgen "github.com/weaveplatform/artifactweave/internal/platform/gen/access"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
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
	changed := 0
	s := AccessService{accessState{deps: Deps{
		Store: db, API: api, HTTPSSOTrustedProxies: func() int { return 1 }, HTTPSSOChanged: func() { changed++ },
	}}}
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
	if all, err := db.Configs().List(t.Context(), configdoc.ConfigHTTPSSO); err != nil || len(all) != 0 || changed != 0 {
		t.Fatalf("a demoted administrator wrote %d documents (%d invalidations), %v", len(all), changed, err)
	}
	adminNow = true
	if err := write(); err != nil {
		t.Fatal(err)
	}
	if changed != 1 {
		t.Fatalf("a committed write invalidated the middleware %d times, want 1", changed)
	}
	var on bool
	if err := db.Settings().Get(t.Context(), settings.SettingBasicAuthEnabled, &on); err != nil || on {
		t.Fatalf("enabling with the switch unwritten left it on=%v, %v", on, err)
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
	// Without a trust list, enabling is refused with the field named.
	_, err := s.UpsertHttpSsoConfiguration(admin, accessgen.UpsertHttpSsoConfigurationRequestObject{
		Body: &accessgen.HttpSsoConfiguration{HttpSsoProxied: ptrTo(true)},
	})
	if errStatus(err) != http.StatusBadRequest || !strings.Contains(err.Error(), "http_sso_proxied: HTTP SSO needs http_sso.trusted_proxies") {
		t.Fatalf("enabling without a trust list: %v", err)
	}
}
