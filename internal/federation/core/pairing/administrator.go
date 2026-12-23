package pairing

import (
	"context"
	"errors"
	"fmt"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// Administrator is the Authorize collaborator of the services that admit
// administrators only (Service, topology.Service, topology.Federations,
// federated.Operations, federated.Binaries). Access is the access module's
// contracts as the composition root supplied them.
type Administrator struct {
	Access accessapi.API
}

// Authorize refuses a caller who is not an administrator now:
// the principal's admin flag first, then the current credential and
// permissions, as 7.161.26's ServiceTrustResource allows ROLE_ADMIN only.
func (a Administrator) Authorize(ctx context.Context) error {
	p, err := kernel.RequireAdmin(ctx)
	if err != nil {
		return fmt.Errorf("pairing administrator: %w", err)
	}
	if a.Access.Projects == nil || a.Access.Authenticator == nil || a.Access.Authorizer == nil {
		return fmt.Errorf("pairing access contracts are unavailable: %w", kernel.ErrStore)
	}
	if err := a.Access.Projects.Guard(ctx); err != nil {
		return fmt.Errorf("guard pairing administration: %w", err)
	}
	p, err = a.Access.Authenticator.Current(ctx, p)
	if errors.Is(err, kernel.ErrNotFound) {
		return kernel.ErrBadCredentials
	}
	if err != nil {
		return fmt.Errorf("current pairing credential: %w", err)
	}
	decider, err := a.Access.Authorizer.For(ctx, p)
	if err != nil {
		return fmt.Errorf("current pairing permissions: %w", err)
	}
	if decider == nil || !decider.IsAdmin() {
		return kernel.ErrForbidden
	}
	return nil
}
