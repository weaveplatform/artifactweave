package accesshttp

import (
	"errors"
	"net/http"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	accessgen "github.com/weaveplatform/artifactweave/internal/platform/gen/access"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

func crowdStatus(err error) int {
	var e *apierror.Error
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// TestUnitCrowdSettingsRechecksCurrentAdministrator uses an authorizer whose
// answer inside the transaction is "not an administrator", as when a group
// change commits after the middleware's check: the request is refused 403 and
// nothing is written or read.
func TestUnitCrowdSettingsRechecksCurrentAdministrator(t *testing.T) {
	db := inmem.New()
	api := accessapi.API{Authenticator: &accessapitest.Authenticator{}, Authorizer: &accessapitest.Authorizer{}}
	s := AccessService{accessState{deps: Deps{Store: db, API: api}}}
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
	url := "https://crowd.example.com"

	if _, err := s.UpsertCrowdConfiguration(ctx, accessgen.UpsertCrowdConfigurationRequestObject{
		Body: &accessgen.CrowdConfiguration{ServerUrl: &url},
	}); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("a write by a demoted administrator: %v", err)
	}
	if _, err := db.Configs().Get(t.Context(), configdoc.ConfigCrowd, "default"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatal("a refused write stored the settings", err)
	}
	if _, err := s.GetCrowdConfiguration(ctx, accessgen.GetCrowdConfigurationRequestObject{}); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("a read by a demoted administrator: %v", err)
	}
}

// TestUnitCrowdSettingsRefusals covers the adapter's own answers: a missing
// body, a one-sided authority binding, a failing store and a failing guard.
func TestUnitCrowdSettingsRefusals(t *testing.T) {
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
	s := AccessService{accessState{deps: Deps{Store: inmem.New()}}}
	if _, err := s.UpsertCrowdConfiguration(ctx, accessgen.UpsertCrowdConfigurationRequestObject{}); crowdStatus(err) != http.StatusBadRequest {
		t.Fatalf("no body: %v", err)
	}
	// Without authority bindings the administrator the middleware let in is trusted.
	if _, err := s.GetCrowdConfiguration(ctx, accessgen.GetCrowdConfigurationRequestObject{}); err != nil {
		t.Fatalf("a trusted embedding: %v", err)
	}
	half := AccessService{accessState{deps: Deps{Store: inmem.New(), API: accessapi.API{Authorizer: &accessapitest.Authorizer{}}}}}
	if _, err := half.GetCrowdConfiguration(ctx, accessgen.GetCrowdConfigurationRequestObject{}); crowdStatus(err) != http.StatusInternalServerError {
		t.Fatalf("a one-sided authority binding: %v", err)
	}
	user := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "reader"})
	if _, err := s.GetCrowdConfiguration(user, accessgen.GetCrowdConfigurationRequestObject{}); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("a non-administrator: %v", err)
	}
	if got := crowdStatus(s.crowdError(ctx, "op", &accessapi.CrowdInvalid{Field: "server_url", Reason: "is bad"})); got != http.StatusBadRequest {
		t.Fatalf("a refusal answered %d", got)
	}
	if got := crowdStatus(s.crowdError(ctx, "op", errors.New("disk on fire"))); got != http.StatusInternalServerError {
		t.Fatalf("a store failure answered %d", got)
	}
	if err := s.crowdError(ctx, "op", kernel.ErrUnauthenticated); !errors.Is(err, kernel.ErrUnauthenticated) {
		t.Fatalf("authentication lost its status: %v", err)
	}
}
