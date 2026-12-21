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
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// recordingOAuth is an OAuthSettings that counts reads.
type recordingOAuth struct {
	accessapi.OAuthSettings
	reads int
	err   error
}

func (r *recordingOAuth) Settings(context.Context) (accessapi.OAuthGeneral, []accessapi.OAuthProvider, error) {
	r.reads++
	return accessapi.OAuthGeneral{EnableIntegration: true}, []accessapi.OAuthProvider{
		{Name: "corp", Enabled: true, Type: "openId", ClientID: "id", APIURL: "https://a", AuthURL: "https://b", TokenURL: "https://c"},
		{Name: "g", Type: "google", Domain: "example.com"},
	}, r.err
}

func oauthService(o accessapi.OAuthSettings, d accessapi.Decider, withBindings bool) SecurityAPI {
	api := accessapi.API{OAuth: o}
	if withBindings {
		caller := kernel.Principal{Name: "admin", Admin: true}
		api.Authenticator = &accessapitest.Authenticator{
			CurrentFunc: func(context.Context, kernel.Principal) (kernel.Principal, error) { return caller, nil },
		}
		api.Authorizer = &accessapitest.Authorizer{
			DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) { return d, nil },
		}
	}
	return SecurityAPI{accessState{deps: Deps{Store: inmem.New(), API: api}}}
}

func oauthStatus(err error) int {
	var e *apierror.Error
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// TestUnitOAuthReadRechecksAdminInTransaction calls the handler directly with
// an administrator principal in its context, which is what the middleware
// leaves, so httpkit.AdminOnly passes without consulting the Authorizer. The
// Authorizer's one evaluation is then the in-transaction recheck in oauthTx:
// a decider that is no longer an administrator must be refused before the
// settings are read, though the request's principal still says Admin.
func TestUnitOAuthReadRechecksAdminInTransaction(t *testing.T) {
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})

	revoked := &recordingOAuth{}
	_, err := oauthService(revoked, &accessapitest.Decider{}, true).GetOAuthSettings(ctx, artgen.GetOAuthSettingsRequestObject{})
	if !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("a caller no longer an administrator: %v, want kernel.ErrForbidden", err)
	}
	if revoked.reads != 0 {
		t.Fatalf("the settings were read %d times before the recheck refused", revoked.reads)
	}

	current := &recordingOAuth{}
	got, err := oauthService(current, &accessapitest.Decider{Admin: true}, true).
		GetOAuthSettings(ctx, artgen.GetOAuthSettingsRequestObject{})
	if err != nil || current.reads != 1 {
		t.Fatalf("an administrator: %v after %d reads", err, current.reads)
	}
	body, ok := got.(artgen.GetOAuthSettings200JSONResponse)
	if !ok || !body.Enabled || len(body.Providers) != 2 {
		t.Fatalf("answer = %#v", got)
	}
	if body.Providers[0].Domain != nil || body.Providers[1].Domain == nil || *body.Providers[1].Domain != "example.com" {
		t.Fatalf("domain is set for google only: %#v", body.Providers)
	}
}

func TestUnitOAuthReadRefusals(t *testing.T) {
	admin := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
	req := artgen.GetOAuthSettingsRequestObject{}

	// The middleware's check: a caller who is not an administrator never
	// reaches the transaction.
	user := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "reader"})
	rec := &recordingOAuth{}
	if _, err := oauthService(rec, &accessapitest.Decider{Admin: true}, true).GetOAuthSettings(user, req); err == nil || rec.reads != 0 {
		t.Fatalf("a reader: %v after %d reads", err, rec.reads)
	}

	// No settings port, no store, and half-bound authority are server faults.
	if _, err := oauthService(nil, nil, false).GetOAuthSettings(admin, req); oauthStatus(err) != http.StatusNotImplemented {
		t.Fatalf("without a port: %v", err)
	}
	if _, err := (SecurityAPI{}).GetOAuthSettings(admin, req); oauthStatus(err) != http.StatusNotImplemented {
		t.Fatalf("without a store: %v", err)
	}
	half := oauthService(&recordingOAuth{}, nil, false)
	half.deps.API.Authorizer = &accessapitest.Authorizer{}
	if _, err := half.GetOAuthSettings(admin, req); oauthStatus(err) != http.StatusInternalServerError {
		t.Fatalf("half-bound authority: %v", err)
	}

	// Without authority bindings the settings are read under the guard alone.
	bare := &recordingOAuth{}
	if _, err := oauthService(bare, nil, false).GetOAuthSettings(admin, req); err != nil || bare.reads != 1 {
		t.Fatalf("unbound authority: %v after %d reads", err, bare.reads)
	}

	// Failures of the recheck's own reads and of the store are 500s that name
	// nothing internal.
	failing := oauthService(&recordingOAuth{}, &accessapitest.Decider{Admin: true}, true)
	failing.deps.API.Authenticator = &accessapitest.Authenticator{
		CurrentFunc: func(context.Context, kernel.Principal) (kernel.Principal, error) {
			return kernel.Principal{}, errors.New("disk on fire")
		},
	}
	if _, err := failing.GetOAuthSettings(admin, req); oauthStatus(err) != http.StatusInternalServerError {
		t.Fatalf("current caller failing: %v", err)
	}
	failing.deps.API.Authenticator = &accessapitest.Authenticator{}
	failing.deps.API.Authorizer = &accessapitest.Authorizer{
		DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) {
			return nil, errors.New("disk on fire")
		},
	}
	if _, err := failing.GetOAuthSettings(admin, req); oauthStatus(err) != http.StatusInternalServerError {
		t.Fatalf("evaluation failing: %v", err)
	}
	broken := &recordingOAuth{err: errors.New("disk on fire")}
	if _, err := oauthService(broken, &accessapitest.Decider{Admin: true}, true).GetOAuthSettings(admin, req); oauthStatus(err) != http.StatusInternalServerError {
		t.Fatalf("settings failing: %v", err)
	}
}
