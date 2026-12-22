package accesshttp

import (
	"context"
	"errors"
	"fmt"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/httpsso"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	accessgen "github.com/weaveplatform/artifactweave/internal/platform/gen/access"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// The Access HTTP SSO settings (/access/api/v1/httpsso, HSSO-01, research 05
// "HTTP SSO settings"), which HTTP SSO login reads (HSSO-02); the trusted
// reverse proxies are an application setting, not part of them.

// httpSSOTx runs fn for an administrator in one transaction under the
// administration guard, rechecking inside it that the caller is still an
// administrator, as ldapTx does: a token or group change committed after the
// middleware's check must not reach the settings. Reads recheck too.
func (s AccessService) httpSSOTx(ctx context.Context, fn func(context.Context, httpsso.Service) error) error {
	if err := httpkit.AdminOnly(ctx); err != nil {
		return err //nolint:wrapcheck // the auth error carries its status
	}
	st, err := s.content()
	if err != nil {
		return err
	}
	az, an := s.deps.API.Authorizer, s.deps.API.Authenticator
	if (az == nil) != (an == nil) {
		return fmt.Errorf("httpsso: incomplete authority bindings: %w", kernel.ErrStore)
	}
	svc := httpsso.Service{
		Configs: st.Configs(), Settings: st.Settings(), TrustedProxies: s.deps.HTTPSSOTrustedProxies,
	}
	return st.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // fn's errors are mapped by httpSSOError
		if err := st.Projects().Guard(ctx); err != nil {
			return fmt.Errorf("httpsso: guard administration: %w", err)
		}
		if az != nil {
			p, _ := kernel.FromContext(ctx)
			current, err := an.Current(ctx, p)
			if err != nil {
				return fmt.Errorf("httpsso: current caller: %w", err)
			}
			decider, err := az.For(ctx, current)
			if err != nil {
				return fmt.Errorf("httpsso: current permissions: %w", err)
			}
			if decider == nil || !decider.IsAdmin() {
				return kernel.ErrForbidden
			}
		}
		return fn(ctx, svc)
	})
}

// httpSSOError maps the service's errors: a refusal is 400 with its message
// (which starts with the field), authentication and authorization keep their
// statuses, and anything else is a 500 that names nothing internal.
func (s AccessService) httpSSOError(ctx context.Context, op string, err error) error {
	var ae *apierror.Error
	var invalid *accessapi.HTTPSSOInvalid
	switch {
	case errors.As(err, &ae), errors.Is(err, kernel.ErrForbidden),
		errors.Is(err, kernel.ErrUnauthenticated), errors.Is(err, kernel.ErrAPIRestricted):
		return err
	case errors.As(err, &invalid):
		return httpkit.BadRequestf("%s", invalid.Error())
	default:
		return s.internalError(ctx, op, err)
	}
}

// httpSSOWire is the settings as Access returns them: all five fields, so a
// client that compares what it sent with what it reads sees no difference.
func httpSSOWire(c accessapi.HTTPSSOConfig) accessgen.HttpSsoConfiguration {
	return accessgen.HttpSsoConfiguration{
		HttpSsoProxied: &c.Proxied, AutoCreateUser: &c.AutoCreateUser,
		AllowUserToAccessProfile:  &c.AllowUserToAccessProfile,
		RemoteUserRequestVariable: &c.RemoteUserRequestVariable, SyncLdapGroups: &c.SyncLDAPGroups,
	}
}

// GetHttpSsoConfiguration returns the settings, or the defaults before any
// write.
func (s AccessService) GetHttpSsoConfiguration(
	ctx context.Context,
	_ accessgen.GetHttpSsoConfigurationRequestObject,
) (accessgen.GetHttpSsoConfigurationResponseObject, error) {
	var c accessapi.HTTPSSOConfig
	if err := s.httpSSOTx(ctx, func(ctx context.Context, svc httpsso.Service) error {
		var err error
		c, err = svc.Get(ctx)
		return err //nolint:wrapcheck // mapped by httpSSOError
	}); err != nil {
		return nil, s.httpSSOError(ctx, "get HTTP SSO settings", err)
	}
	return accessgen.GetHttpSsoConfiguration200JSONResponse(httpSSOWire(c)), nil
}

// UpsertHttpSsoConfiguration replaces the settings: a field the body leaves
// out takes its default. http_sso_proxied true is refused while no proxy is
// trusted; enabling may write the internal password switch off, which this
// instance's logins then apply at once (ruling R16), and the trusted-proxy
// middleware reads the new settings on the very next request.
func (s AccessService) UpsertHttpSsoConfiguration(
	ctx context.Context,
	req accessgen.UpsertHttpSsoConfigurationRequestObject,
) (accessgen.UpsertHttpSsoConfigurationResponseObject, error) {
	if req.Body == nil {
		return nil, httpkit.BadRequestf("a body with the HTTP SSO settings is required")
	}
	b := req.Body
	ch := accessapi.HTTPSSOChange{
		Proxied: b.HttpSsoProxied, AutoCreateUser: b.AutoCreateUser,
		AllowUserToAccessProfile: b.AllowUserToAccessProfile, RemoteUserRequestVariable: b.RemoteUserRequestVariable,
		SyncLDAPGroups: b.SyncLdapGroups,
	}
	var c accessapi.HTTPSSOConfig
	defer s.forgetPolicies()
	if err := s.httpSSOTx(ctx, func(ctx context.Context, svc httpsso.Service) error {
		var err error
		c, err = svc.Put(ctx, ch)
		return err //nolint:wrapcheck // mapped by httpSSOError
	}); err != nil {
		return nil, s.httpSSOError(ctx, "set HTTP SSO settings", err)
	}
	if s.deps.HTTPSSOChanged != nil {
		s.deps.HTTPSSOChanged()
	}
	return accessgen.UpsertHttpSsoConfiguration200JSONResponse(httpSSOWire(c)), nil
}
