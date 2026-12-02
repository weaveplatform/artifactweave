package distribution

import (
	"context"
	"fmt"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// The destination actions distribution and its deletion ask for (decision
// 0023): distribute is Access's EXECUTE, as in every permission spelling,
// and delete its DELETE.
const (
	ActionDistribute = accessapi.ActionExecute
	ActionDelete     = accessapi.ActionDelete
)

// TokenDescription marks the access tokens the Distribution token operation
// issues, which its listing shows alone. A description rather than a token
// purpose: a purpose holds one token per user, seals a reference token and
// is lost on refresh, while a description is kept by every refresh.
const TokenDescription = "Distribution token"

// Authoriser decides whether a caller may distribute to, or delete from,
// the edges a distribution selected. Distribution and its deletion call
// Check once the rules have selected their targets and before anything is
// sent (baseline rule 10).
type Authoriser struct {
	// Permissions answers destination coverage. Nil admits administrators
	// alone, which is what distribution was before destination permissions.
	Permissions accessapi.DestinationPermissions
}

// Check refuses with kernel.ErrForbidden unless p holds action on every
// target, and with kernel.ErrUnauthenticated for an anonymous caller. An
// administrator always passes, and no target asks nothing.
func (a Authoriser) Check(
	ctx context.Context,
	p kernel.Principal,
	targets []model.DistributionTarget,
	action accessapi.Actions,
) error {
	if p.Anonymous || p.Name == "" {
		return kernel.ErrUnauthenticated
	}
	if p.Admin {
		return nil
	}
	if a.Permissions == nil {
		return kernel.ErrForbidden
	}
	for _, t := range targets {
		ok, err := a.Permissions.Covers(ctx, p, t.SiteName, t.CityName, t.CountryCode, action)
		if err != nil {
			return fmt.Errorf("destination permission of %s: %w", t.SiteName, err)
		}
		if !ok {
			return kernel.ErrForbidden
		}
	}
	return nil
}
