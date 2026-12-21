package descriptor

import (
	"context"

	configapi "github.com/weaveplatform/artifactweave/internal/configuration/api"
)

// planIdentity and applyIdentity run the security section's identity-provider
// parts in one fixed order: LDAP connections, LDAP group settings, the
// Crowd settings, the SAML setting, which may name an LDAP group setting,
// then the OAuth settings and the HTTP SSO settings. They are one step of applyPlan so that each provider the
// descriptor learns adds a line here, not a branch to applyPlan, whose
// complexity the linter bounds.
func planIdentity(ctx context.Context, d Deps, p *Patch, res *configapi.Result) error {
	if err := planLDAP(ctx, d, p, res); err != nil {
		return err
	}
	if err := planLDAPGroups(ctx, d, p, res); err != nil {
		return err
	}
	if err := planCrowd(ctx, d, p, res); err != nil {
		return err
	}
	if err := planSAML(ctx, d, p, res); err != nil {
		return err
	}
	if err := planOAuth(ctx, d, p, res); err != nil {
		return err
	}
	return planHTTPSSO(ctx, d, p, res)
}

func applyIdentity(ctx context.Context, d Deps, p *Patch) error {
	if err := applyLDAP(ctx, d, p); err != nil {
		return err
	}
	if err := applyLDAPGroups(ctx, d, p); err != nil {
		return err
	}
	if err := applyCrowd(ctx, d, p); err != nil {
		return err
	}
	if err := applySAML(ctx, d, p); err != nil {
		return err
	}
	if err := applyOAuth(ctx, d, p); err != nil {
		return err
	}
	return applyHTTPSSO(ctx, d, p)
}
