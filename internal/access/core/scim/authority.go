package scim

import (
	"context"
	"errors"
	"fmt"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// identitiesArea is the system scope area every SCIM operation is admitted
// by (research 45 SR-02): system:identities:r, w or d.
const identitiesArea = "identities"

// Authority decides who may call SCIM. SCIM has no enable switch (P22
// ruling R1): an administrator, or a token whose system scope covers the
// identities area and the wanted action, and nobody else.
type Authority struct {
	Auth       accessapi.Authenticator
	Authorizer accessapi.Authorizer
}

// Check admits the request's caller for want before anything is disclosed.
// It answers kernel.ErrUnauthenticated without an authenticated principal
// and kernel.ErrForbidden for one the scope does not cover.
func (a Authority) Check(ctx context.Context, want kernel.ScopeActions) error {
	p, err := kernel.RequireAuthenticated(ctx)
	if err != nil {
		return err //nolint:wrapcheck // the kernel error carries its status
	}
	if err := a.bound(); err != nil {
		return err
	}
	d, ok := accessapi.DeciderFrom(ctx)
	if !ok {
		if d, err = a.Authorizer.For(ctx, p); err != nil {
			return fmt.Errorf("scim: permissions: %w", err)
		}
	}
	return admit(d, want)
}

// Recheck admits the caller again inside a write's transaction, after the
// administration guard: it reads the credential and the permissions as they
// are now, so a token revoked or a scope lost since admission is refused
// before anything is written. The request's decider is not consulted: it is
// the answer Check already gave.
func (a Authority) Recheck(ctx context.Context, want kernel.ScopeActions) error {
	p, err := kernel.RequireAuthenticated(ctx)
	if err != nil {
		return err //nolint:wrapcheck // the kernel error carries its status
	}
	if err := a.bound(); err != nil {
		return err
	}
	current, err := a.Auth.Current(ctx, p)
	if errors.Is(err, kernel.ErrNotFound) {
		// The token, or the user it names, was deleted since admission. The
		// answer is the one a deleted credential gets at the door; passed on
		// as it is, a handler would read it as its own resource missing and
		// answer 404 for a user that exists.
		return kernel.ErrBadCredentials
	}
	if err != nil {
		return fmt.Errorf("scim: current caller: %w", err)
	}
	d, err := a.Authorizer.For(ctx, current)
	if err != nil {
		return fmt.Errorf("scim: current permissions: %w", err)
	}
	return admit(d, want)
}

// bound refuses an Authority built without both bindings. Answering as if
// the caller were admitted would open the routes on a wiring mistake.
func (a Authority) bound() error {
	if a.Auth == nil || a.Authorizer == nil {
		return fmt.Errorf("scim: incomplete authority bindings: %w", kernel.ErrStore)
	}
	return nil
}

func admit(d accessapi.Decider, want kernel.ScopeActions) error {
	if d == nil || !d.System(identitiesArea, want) {
		return kernel.ErrForbidden
	}
	return nil
}
