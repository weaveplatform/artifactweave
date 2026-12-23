package accesshttp

import (
	"context"
	"errors"
	"fmt"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/crowd"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	accessgen "github.com/weaveplatform/artifactweave/internal/platform/gen/access"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// The Access Crowd settings (/access/api/v1/crowd, CRWD-01, research 05
// "Crowd settings"). Enabling Crowd signs its users in (CRWD-02), and an
// enabling write turns the internal password switch off while it was never
// written (crowd.Service).

// crowdTx runs fn for an administrator in one transaction under the
// administration guard, rechecking inside it that the caller is still an
// administrator, as ldapTx does. A read discloses server_url and
// application_name, so it rechecks too.
func (s AccessService) crowdTx(ctx context.Context, fn func(context.Context, crowd.Service) error) error {
	if err := httpkit.AdminOnly(ctx); err != nil {
		return err //nolint:wrapcheck // the auth error carries its status
	}
	st, err := s.content()
	if err != nil {
		return err
	}
	az, an := s.deps.API.Authorizer, s.deps.API.Authenticator
	if (az == nil) != (an == nil) {
		return fmt.Errorf("crowd: incomplete authority bindings: %w", kernel.ErrStore)
	}
	svc := crowd.Service{Configs: st.Configs(), Settings: st.Settings()}
	// Enabling Crowd may write the internal password switch off, which this
	// instance's logins then apply at once (ruling R16).
	defer s.forgetPolicies()
	return st.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // fn's errors are mapped by crowdError
		if err := st.Projects().Guard(ctx); err != nil {
			return fmt.Errorf("crowd: guard administration: %w", err)
		}
		if az != nil {
			p, _ := kernel.FromContext(ctx)
			current, err := an.Current(ctx, p)
			if err != nil {
				return fmt.Errorf("crowd: current caller: %w", err)
			}
			decider, err := az.For(ctx, current)
			if err != nil {
				return fmt.Errorf("crowd: current permissions: %w", err)
			}
			if decider == nil || !decider.IsAdmin() {
				return kernel.ErrForbidden
			}
		}
		return fn(ctx, svc)
	})
}

// crowdError maps the service's errors: a refusal is 400 with its message,
// authentication and authorization keep their statuses, and anything else is
// a 500 that names nothing internal.
func (s AccessService) crowdError(ctx context.Context, op string, err error) error {
	var ae *apierror.Error
	var invalid *accessapi.CrowdInvalid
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

// crowdWire is the settings as Access returns them: every field, so a client
// that compares what it sent with what it reads sees no difference, and never
// the application password.
func crowdWire(c accessapi.CrowdConfig) accessgen.CrowdConfiguration {
	return accessgen.CrowdConfiguration{
		EnableIntegration: &c.EnableIntegration, ServerUrl: &c.ServerURL, ApplicationName: &c.ApplicationName,
		SessionValidationInterval: &c.SessionValidationInterval, UseDefaultProxy: &c.UseDefaultProxy,
		AutoUserCreation: &c.AutoUserCreation, AllowUserToAccessProfile: &c.AllowUserToAccessProfile,
		CustomCookieTokenKey: &c.CustomCookieTokenKey, DirectAuthentication: &c.DirectAuthentication,
		OverrideAllGroupsUponLogin: &c.OverrideAllGroupsUponLogin,
	}
}

// GetCrowdConfiguration returns the Crowd settings (GET /access/api/v1/crowd),
// the defaults before any write.
func (s AccessService) GetCrowdConfiguration(
	ctx context.Context,
	_ accessgen.GetCrowdConfigurationRequestObject,
) (accessgen.GetCrowdConfigurationResponseObject, error) {
	var c accessapi.CrowdConfig
	if err := s.crowdTx(ctx, func(ctx context.Context, svc crowd.Service) error {
		var err error
		c, err = svc.Get(ctx)
		return err //nolint:wrapcheck // mapped by crowdError
	}); err != nil {
		return nil, s.crowdError(ctx, "get Crowd settings", err)
	}
	return accessgen.GetCrowdConfiguration200JSONResponse(crowdWire(c)), nil
}

// UpsertCrowdConfiguration replaces the Crowd settings (PUT
// /access/api/v1/crowd). A field the body omits takes its default; an omitted
// password is kept.
func (s AccessService) UpsertCrowdConfiguration(
	ctx context.Context,
	req accessgen.UpsertCrowdConfigurationRequestObject,
) (accessgen.UpsertCrowdConfigurationResponseObject, error) {
	if req.Body == nil {
		return nil, httpkit.BadRequestf("a body with the Crowd settings is required")
	}
	b := req.Body
	ch := accessapi.CrowdChange{
		EnableIntegration: b.EnableIntegration, ServerURL: b.ServerUrl, ApplicationName: b.ApplicationName,
		Password: b.Password, UseDefaultProxy: b.UseDefaultProxy, AutoUserCreation: b.AutoUserCreation,
		AllowUserToAccessProfile: b.AllowUserToAccessProfile, CustomCookieTokenKey: b.CustomCookieTokenKey,
		DirectAuthentication: b.DirectAuthentication, OverrideAllGroupsUponLogin: b.OverrideAllGroupsUponLogin,
		SessionValidationInterval: b.SessionValidationInterval,
	}
	var c accessapi.CrowdConfig
	if err := s.crowdTx(ctx, func(ctx context.Context, svc crowd.Service) error {
		var err error
		c, err = svc.Put(ctx, ch)
		return err //nolint:wrapcheck // mapped by crowdError
	}); err != nil {
		return nil, s.crowdError(ctx, "replace Crowd settings", err)
	}
	return accessgen.UpsertCrowdConfiguration200JSONResponse(crowdWire(c)), nil
}
