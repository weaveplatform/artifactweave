package replication

import (
	"context"
	"errors"
	"fmt"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
)

// Authority decides who may administer, read and run single replication,
// from current access state: it is the Authorize collaborator of Service
// (CurrentPolicy) and of StatusReader (CurrentStatusReader), and the Restore
// collaborator of Push, Pull, Coordinator and Worker (RestoreTransferCaller).
// The module root fills it from its dependencies; a nil access contract is
// refused by the method that needs it, as kernel.ErrStore.
type Authority struct {
	// Store opens RestoreTransferCaller's transaction. When it also reports
	// InTx, a call already inside a transaction is refused.
	Store interface {
		Tx(ctx context.Context, fn func(ctx context.Context) error) error
	}
	Access    accessapi.API
	Ownership artifactsapi.ProjectRepositoryLookup
	Lifetimes artifactsapi.RepositoryLifetimes
}

type policy struct{ decider accessapi.Decider }

func (p policy) Any() bool      { return p.decider.HasProjectAdministration() }
func (p policy) Platform() bool { return p.decider.ManagesProject("", accessapi.ProjectManage) }
func (p policy) Allows(project string, class repo.Class) bool {
	return p.decider.ManagesRepository(project, string(class), accessapi.RepositoryUpdate)
}

// CurrentPolicy is the authenticated caller's replication policy over the
// current credential and permissions, read under the project guard.
func (a Authority) CurrentPolicy(ctx context.Context) (Policy, error) {
	p, err := kernel.RequireAuthenticated(ctx)
	if err != nil {
		return nil, fmt.Errorf("replication caller: %w", err)
	}
	if a.Access.Projects == nil || a.Access.Authenticator == nil || a.Access.Authorizer == nil {
		return nil, fmt.Errorf("replication access contracts are unavailable: %w", kernel.ErrStore)
	}
	if err := a.Access.Projects.Guard(ctx); err != nil {
		return nil, fmt.Errorf("guard replication administration: %w", err)
	}
	p, err = a.Access.Authenticator.Current(ctx, p)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil, kernel.ErrBadCredentials
	}
	if err != nil {
		return nil, fmt.Errorf("current replication credential: %w", err)
	}
	decider, err := a.Access.Authorizer.For(ctx, p)
	if err != nil {
		return nil, fmt.Errorf("current replication permissions: %w", err)
	}
	if decider == nil {
		return nil, kernel.ErrForbidden
	}
	return policy{decider: decider}, nil
}

// CurrentStatusReader admits a caller who may now read root of repository
// key, and returns the repository's class and incarnation.
func (a Authority) CurrentStatusReader(ctx context.Context, key, root string) (repo.Class, string, error) {
	p, err := kernel.RequireAuthenticated(ctx)
	if err != nil {
		return "", "", fmt.Errorf("replication status caller: %w", err)
	}
	if a.Access.Projects == nil || a.Access.Authenticator == nil || a.Access.Authorizer == nil || a.Ownership == nil || a.Lifetimes == nil {
		return "", "", fmt.Errorf("replication status authority unavailable: %w", kernel.ErrStore)
	}
	if err := a.Access.Projects.Guard(ctx); err != nil {
		return "", "", fmt.Errorf("guard replication status: %w", err)
	}
	p, err = a.Access.Authenticator.Current(ctx, p)
	if errors.Is(err, kernel.ErrNotFound) {
		return "", "", kernel.ErrBadCredentials
	}
	if err != nil {
		return "", "", fmt.Errorf("current replication status credential: %w", err)
	}
	decider, err := a.Access.Authorizer.For(ctx, p)
	if err != nil {
		return "", "", fmt.Errorf("current replication status permissions: %w", err)
	}
	if decider == nil {
		return "", "", kernel.ErrForbidden
	}
	owner, err := a.Ownership.ProjectRepository(ctx, key)
	if err != nil {
		return "", "", fmt.Errorf("replication status repository: %w", err)
	}
	if !decider.AllowsAll(accessapi.ResourceArtifact, accessapi.Repo{Key: owner.Key, Class: string(owner.Class)}, root, accessapi.ActionRead) {
		return "", "", kernel.ErrForbidden
	}
	incarnation, err := a.Lifetimes.RepositoryIncarnation(ctx, owner.Key)
	if err != nil {
		return "", "", fmt.Errorf("replication status repository lifetime: %w", err)
	}
	return owner.Class, incarnation, nil
}

// RestoreTransferCaller rebuilds the caller a run was admitted for from its
// retained credential reference: the current credential and permissions,
// read in one guarded transaction, bound to a context outside it.
func (a Authority) RestoreTransferCaller(ctx context.Context, reference kernel.CredentialReference) (context.Context, error) {
	store, ok := a.Store.(interface{ InTx(context.Context) bool })
	if !ok || store.InTx(ctx) {
		return nil, fmt.Errorf("restore replication caller needs an external context: %w", kernel.ErrInvalid)
	}
	var principal kernel.Principal
	var decider accessapi.Decider
	err := a.Store.Tx(ctx, func(tx context.Context) error {
		if err := a.Access.Projects.Guard(tx); err != nil {
			return fmt.Errorf("guard replication caller: %w", err)
		}
		var err error
		principal = reference.Principal()
		if principal.Registry != nil {
			principal, err = a.Access.Authenticator.CurrentRegistry(tx, principal)
		} else {
			principal, err = a.Access.Authenticator.Current(tx, principal)
		}
		if errors.Is(err, kernel.ErrNotFound) {
			return kernel.ErrBadCredentials
		}
		if err != nil {
			return fmt.Errorf("current replication caller credential: %w", err)
		}
		if principal.Anonymous || principal.Name == "" {
			return kernel.ErrBadCredentials
		}
		decider, err = a.Access.Authorizer.For(tx, principal)
		if err != nil {
			return fmt.Errorf("current replication caller permissions: %w", err)
		}
		if decider == nil {
			return kernel.ErrForbidden
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("restore replication caller: %w", err)
	}
	// Never return the transaction context: the next action may be an HTTP
	// transfer. Artifacts refreshes current content authority at its own fences.
	bound := accessapi.WithCaller(ctx, principal, decider)
	if _, ok := accessapi.DeciderFrom(bound); !ok {
		return nil, kernel.ErrForbidden
	}
	return bound, nil
}

// ProxyExists is Service's ProxyExists over the proxy catalogue of store,
// read when a configuration names a proxy.
func ProxyExists(store interface{ Configs() configdoc.ConfigStore }) func(context.Context, string) error {
	return func(ctx context.Context, key string) error {
		_, err := store.Configs().Get(ctx, configdoc.ConfigProxy, key)
		if err != nil {
			return fmt.Errorf("replication proxy: %w", err)
		}
		return nil
	}
}
