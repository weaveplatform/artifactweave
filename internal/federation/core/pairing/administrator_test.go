package pairing_test

import (
	"context"
	"errors"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/federation/core/pairing"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// TestUnitPairingAdministrator admits a caller who is an administrator now,
// as 7.161.26's ServiceTrustResource admits ROLE_ADMIN alone.
func TestUnitPairingAdministrator(t *testing.T) {
	boom := errors.New("boom")
	admin := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
	for _, c := range []struct {
		name   string
		ctx    context.Context
		access func(*accessapi.API)
		want   error
	}{
		{"admin", admin, nil, nil},
		{"anonymous", t.Context(), nil, kernel.ErrUnauthenticated},
		{"user", kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "u"}), nil, kernel.ErrForbidden},
		{"no contracts", admin, func(a *accessapi.API) { a.Authorizer = nil }, kernel.ErrStore},
		{"guard", admin, func(a *accessapi.API) {
			a.Projects = &accessapitest.Projects{GuardFunc: func(context.Context) error { return boom }}
		}, boom},
		{"removed", admin, func(a *accessapi.API) {
			a.Authenticator = &accessapitest.Authenticator{CurrentFunc: func(context.Context, kernel.Principal) (kernel.Principal, error) {
				return kernel.Principal{}, kernel.ErrNotFound
			}}
		}, kernel.ErrBadCredentials},
		{"credential", admin, func(a *accessapi.API) {
			a.Authenticator = &accessapitest.Authenticator{CurrentFunc: func(context.Context, kernel.Principal) (kernel.Principal, error) {
				return kernel.Principal{}, boom
			}}
		}, boom},
		{"permissions", admin, func(a *accessapi.API) {
			a.Authorizer = &accessapitest.Authorizer{DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) {
				return nil, boom
			}}
		}, boom},
		{"demoted", admin, func(a *accessapi.API) {
			a.Authorizer = &accessapitest.Authorizer{DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) {
				return &accessapitest.Decider{}, nil
			}}
		}, kernel.ErrForbidden},
		{"no decider", admin, func(a *accessapi.API) {
			a.Authorizer = &accessapitest.Authorizer{DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) {
				return nil, nil
			}}
		}, kernel.ErrForbidden},
	} {
		t.Run(c.name, func(t *testing.T) {
			access := accessapi.API{Projects: &accessapitest.Projects{}, Authenticator: &accessapitest.Authenticator{}}
			access.Authorizer = &accessapitest.Authorizer{DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) {
				return &accessapitest.Decider{Admin: true}, nil
			}}
			if c.access != nil {
				c.access(&access)
			}
			if err := (pairing.Administrator{Access: access}).Authorize(c.ctx); !errors.Is(err, c.want) || c.want == nil && err != nil {
				t.Fatalf("Authorize = %v, want %v", err, c.want)
			}
		})
	}
}
