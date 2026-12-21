package descriptor

import (
	"context"

	configapi "github.com/weaveplatform/artifactweave/internal/configuration/api"
)

// planIdentity and applyIdentity run the security section's identity-provider
// parts in one fixed order: LDAP connections, LDAP group settings, then the
// Crowd settings and the SAML setting, which may name an LDAP group setting. They are one step of applyPlan so that each provider the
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
	return planSAML(ctx, d, p, res)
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
	return applySAML(ctx, d, p)
}
