package caller

import (
	"context"
	"errors"
	"fmt"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

// Service refreshes a caller against the access module's current state. The
// module root builds one from its dependencies for every binding; a nil
// access contract is refused by Current, not at construction, so a server
// composed without access still starts.
type Service struct {
	Projects      accessapi.Projects
	Authenticator accessapi.Authenticator
	Authorizer    accessapi.Authorizer
	// Store opens the transaction RestoreCleanup reads authority in.
	Store tx.Runner
}

// Archive returns the signed-in caller's authority over archive policies.
func (s Service) Archive(ctx context.Context) (Policy, error) {
	p, err := kernel.RequireAuthenticated(ctx)
	if err != nil {
		return Policy{}, fmt.Errorf("archive caller: %w", err)
	}
	authority, err := s.Current(ctx, p)
	if err != nil {
		return Policy{}, err
	}
	return authority, nil
}

// Cleanup returns the signed-in caller's authority over cleanup policies.
func (s Service) Cleanup(ctx context.Context) (Policy, error) {
	p, err := kernel.RequireAuthenticated(ctx)
	if err != nil {
		return Policy{}, fmt.Errorf("cleanup caller: %w", err)
	}
	authority, err := s.Current(ctx, p)
	if err != nil {
		return Policy{}, err
	}
	return authority, nil
}

// RestoreCleanup returns ctx carrying the caller a cleanup run saved, as
// access evaluates that credential now.
func (s Service) RestoreCleanup(ctx context.Context, reference kernel.CredentialReference) (context.Context, error) {
	if err := model.ValidateCleanupCredential(reference); err != nil {
		return nil, fmt.Errorf("cleanup caller reference: %w", err)
	}
	var authority Policy
	err := s.Store.Tx(ctx, func(ctx context.Context) error {
		var err error
		authority, err = s.Current(ctx, reference.Principal())
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("restore cleanup caller authority: %w", err)
	}
	// Bind the original context: a page reader must not retain the closed
	// transaction used to restore it; joined mutation callers keep theirs.
	return accessapi.WithCaller(ctx, authority.principal, authority.decider), nil
}

// ArchiveRun returns the authority an archive run acts under: the signed-in
// caller's when reference is nil, otherwise the saved credential's.
func (s Service) ArchiveRun(ctx context.Context, reference *kernel.CredentialReference) (Policy, error) {
	p, err := archiveRunPrincipal(ctx, reference)
	if err != nil {
		return Policy{}, err
	}
	a, err := s.Current(ctx, p)
	if err != nil {
		return Policy{}, err
	}
	return a, nil
}

func archiveRunPrincipal(ctx context.Context, reference *kernel.CredentialReference) (kernel.Principal, error) {
	if reference == nil {
		p, err := kernel.RequireAuthenticated(ctx)
		if err != nil {
			return kernel.Principal{}, fmt.Errorf("archive run caller: %w", err)
		}
		return p, nil
	}
	if err := model.ValidateArchiveCredential(*reference); err != nil {
		return kernel.Principal{}, fmt.Errorf("restore archive run caller: %w", err)
	}
	return reference.Principal(), nil
}

// Current evaluates p under the project guard: the credential must still
// authenticate and still yield a decider.
func (s Service) Current(ctx context.Context, p kernel.Principal) (Policy, error) {
	if s.Projects == nil || s.Authenticator == nil || s.Authorizer == nil {
		return Policy{}, fmt.Errorf("retention access contracts are unavailable: %w", kernel.ErrStore)
	}
	if err := s.Projects.Guard(ctx); err != nil {
		return Policy{}, fmt.Errorf("guard retention administration: %w", err)
	}
	p, err := s.Authenticator.Current(ctx, p)
	if errors.Is(err, kernel.ErrNotFound) {
		return Policy{}, kernel.ErrBadCredentials
	}
	if err != nil {
		return Policy{}, fmt.Errorf("current retention credential: %w", err)
	}
	decider, err := s.Authorizer.For(ctx, p)
	if err != nil {
		return Policy{}, fmt.Errorf("current retention permissions: %w", err)
	}
	if decider == nil {
		return Policy{}, kernel.ErrForbidden
	}
	return Policy{principal: p, decider: decider, name: p.Name, credential: p.CredentialReference()}, nil
}
