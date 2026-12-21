package accesshttp

import (
	"context"
	"errors"
	"fmt"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// GetOAuthSettings returns the OAuth SSO settings in one read, the read
// artifactory_oauth_settings refreshes from (jfrog/artifactory 12.11.14, which
// takes client_secret from state because 7.x returns a hash). artifactweave
// returns no form of the secret [I]. The settings are stored only: nothing
// signs in with them until OAUTH-02.
func (s SecurityAPI) GetOAuthSettings(
	ctx context.Context,
	_ artgen.GetOAuthSettingsRequestObject,
) (artgen.GetOAuthSettingsResponseObject, error) {
	var (
		general   accessapi.OAuthGeneral
		providers []accessapi.OAuthProvider
	)
	err := s.oauthTx(ctx, func(ctx context.Context, o accessapi.OAuthSettings) error {
		var err error
		general, providers, err = o.Settings(ctx)
		return err //nolint:wrapcheck // the service's errors are mapped below
	})
	switch {
	case err == nil:
	case isAuthFailure(err):
		return nil, err
	default:
		return nil, s.internalError(ctx, "get OAuth settings", err)
	}
	out := artgen.OAuthSettings{
		Enabled: general.EnableIntegration, PersistUsers: general.PersistUsers,
		AllowUserToAccessProfile: general.AllowUserToAccessProfile,
		Providers:                make([]artgen.OAuthProvider, 0, len(providers)),
	}
	for _, p := range providers {
		wire := artgen.OAuthProvider{
			Name: p.Name, Enabled: p.Enabled, ProviderType: artgen.OAuthProviderProviderType(p.Type),
			Id: p.ClientID, ApiUrl: p.APIURL, AuthUrl: p.AuthURL, TokenUrl: p.TokenURL,
		}
		if p.Domain != "" {
			domain := p.Domain
			wire.Domain = &domain
		}
		out.Providers = append(out.Providers, wire)
	}
	return artgen.GetOAuthSettings200JSONResponse(out), nil
}

// isAuthFailure reports an error that already carries its own status.
func isAuthFailure(err error) bool {
	var ae *apierror.Error
	return errors.As(err, &ae) || errors.Is(err, kernel.ErrForbidden) ||
		errors.Is(err, kernel.ErrUnauthenticated) || errors.Is(err, kernel.ErrAPIRestricted)
}

// oauthTx runs fn for an administrator in one transaction under the
// administration guard, rechecking inside it that the caller is still an
// administrator, as AccessService.ldapTx does: a token or a group change
// committed after the middleware's check must not reach the settings.
func (s SecurityAPI) oauthTx(ctx context.Context, fn func(context.Context, accessapi.OAuthSettings) error) error {
	if err := httpkit.AdminOnly(ctx); err != nil {
		return err //nolint:wrapcheck // the auth error carries its status
	}
	st, err := s.content()
	if err != nil {
		return err
	}
	oauth := s.deps.API.OAuth
	if oauth == nil {
		return apierror.ErrNotImplemented
	}
	az, an := s.deps.API.Authorizer, s.deps.API.Authenticator
	if (az == nil) != (an == nil) {
		return fmt.Errorf("oauth: incomplete authority bindings: %w", kernel.ErrStore)
	}
	return st.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // fn's errors are mapped by the caller
		if err := st.Projects().Guard(ctx); err != nil {
			return fmt.Errorf("oauth: guard administration: %w", err)
		}
		if az != nil {
			p, _ := kernel.FromContext(ctx)
			current, err := an.Current(ctx, p)
			if err != nil {
				return fmt.Errorf("oauth: current caller: %w", err)
			}
			decider, err := az.For(ctx, current)
			if err != nil {
				return fmt.Errorf("oauth: current permissions: %w", err)
			}
			if decider == nil || !decider.IsAdmin() {
				return kernel.ErrForbidden
			}
		}
		return fn(ctx, oauth)
	})
}
