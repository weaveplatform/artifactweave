package access

import (
	"context"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/ldap"
	"github.com/weaveplatform/artifactweave/internal/access/core/saml"
)

var _ accessapi.SAMLSettings = samlSettings{}

// samlSettings binds the descriptor's view of the SAML settings to the same
// core service the Access SAML API writes through, so both surfaces store one
// document per setting. The descriptor holds the transaction and the
// administration guard, so the calls only join ctx's.
type samlSettings struct {
	st Store
}

func (b samlSettings) svc() saml.Service {
	return saml.Service{
		Configs: b.st.Configs(),
		// An enabled setting writes a never-written internal password
		// switch off, in the descriptor's transaction (SAML-02).
		Settings: b.st.Settings(),
		// The group setting is read in ctx's transaction, the one the SAML
		// write already holds, so a group setting created earlier in the same
		// descriptor is seen and no second transaction opens.
		LDAPGroups: func(ctx context.Context, name string) (bool, error) {
			groups, err := ldap.Service{Configs: b.st.Configs()}.GroupSettings(ctx)
			if err != nil {
				return false, err //nolint:wrapcheck // the service's errors are the contract's
			}
			for _, g := range groups {
				if g.Name == name {
					return true, nil
				}
			}
			return false, nil
		},
	}
}

func (b samlSettings) Settings(ctx context.Context) ([]accessapi.SAMLSetting, error) {
	return b.svc().List(ctx) //nolint:wrapcheck // the service's errors are the contract's
}

func (b samlSettings) Plan(
	ctx context.Context,
	changes []accessapi.SAMLChange,
	groups []string,
) ([]accessapi.SAMLResult, error) {
	return b.svc().Plan(ctx, changes, groups) //nolint:wrapcheck // the service's errors are the contract's
}

func (b samlSettings) Apply(ctx context.Context, changes []accessapi.SAMLChange) ([]accessapi.SAMLResult, error) {
	return b.svc().Apply(ctx, changes) //nolint:wrapcheck // the service's errors are the contract's
}
