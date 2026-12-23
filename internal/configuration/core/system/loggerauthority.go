package system

import (
	"context"
	"errors"
	"fmt"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
)

// ProjectGuard is the access module's guard that serializes a current
// authority snapshot with the changes that could revoke it.
type ProjectGuard interface {
	Guard(ctx context.Context) error
}

// CurrentCredential re-reads the credential a request authenticated with.
type CurrentCredential interface {
	Current(ctx context.Context, p kernel.Principal) (kernel.Principal, error)
}

// CurrentPermissions evaluates a principal's permissions as they stand now.
type CurrentPermissions interface {
	For(ctx context.Context, p kernel.Principal) (accessapi.Decider, error)
}

// LoggerAuthority decides who may administer loggers: the request's
// administrator, confirmed against the current credential and permissions
// under the project guard. It is LoggerDeps.Authorize once the module root
// has bound the store and the access contracts to it; a nil contract leaves
// the authority unavailable rather than open.
type LoggerAuthority struct {
	Tx            tx.Runner
	Projects      ProjectGuard
	Authenticator CurrentCredential
	Authorizer    CurrentPermissions
}

// Administrator admits only a caller who is an administrator both in the
// request and in the store's current state.
func (a LoggerAuthority) Administrator(ctx context.Context) error {
	if _, err := kernel.RequireAdmin(ctx); err != nil {
		return fmt.Errorf("logger administrator: %w", err)
	}
	if a.Projects == nil || a.Authenticator == nil || a.Authorizer == nil {
		return fmt.Errorf("logger authority unavailable: %w", kernel.ErrStore)
	}
	err := a.Tx.Tx(ctx, func(ctx context.Context) error {
		if err := a.Projects.Guard(ctx); err != nil {
			return fmt.Errorf("guard logger administration: %w", err)
		}
		p, _ := kernel.FromContext(ctx)
		p, err := a.Authenticator.Current(ctx, p)
		if errors.Is(err, kernel.ErrNotFound) {
			return kernel.ErrBadCredentials
		}
		if err != nil {
			return fmt.Errorf("current logger credential: %w", err)
		}
		decider, err := a.Authorizer.For(ctx, p)
		if err != nil {
			return fmt.Errorf("current logger permissions: %w", err)
		}
		if decider == nil || !decider.IsAdmin() {
			return kernel.ErrForbidden
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("authorize logger administration: %w", err)
	}
	return nil
}
