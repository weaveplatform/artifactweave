package project

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/permission"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
)

// BindingStore is what the repository lifecycle's access part reads and
// writes: the project and permission stores and their unit of work. The
// application's composite store satisfies it.
type BindingStore interface {
	tx.Runner
	tx.ReadRunner
	Projects() port.ProjectStore
	Permissions() port.PermissionStore
}

// BindRepository publishes the binding of repository key to project with
// environments (decision 0013), under the project guard and in the caller's
// transaction. fresh skips reading a binding to keep, for a key just created.
// The guard's failure is the store's, unwrapped; the other steps name
// themselves.
func BindRepository(ctx context.Context, st BindingStore, key, project string, environments []string, fresh bool) error {
	return st.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // binding steps preserve their own error context
		if err := st.Projects().Guard(ctx); err != nil {
			return err //nolint:wrapcheck // preserve the shared guard failure
		}
		a := model.RepositoryAssignment{}
		if !fresh {
			var err error
			a, err = st.Projects().Assignment(ctx, key)
			if err != nil && !errors.Is(err, kernel.ErrNotFound) {
				return fmt.Errorf("read repository binding: %w", err)
			}
		}
		a.RepoKey, a.ProjectKey, a.Environments, a.Updated = key, project, slices.Clone(environments), time.Now().UTC()
		if err := st.Projects().PutAssignment(ctx, a); err != nil {
			return fmt.Errorf("publish repository binding: %w", err)
		}
		return nil
	})
}

// RemoveRepository is the access part of deleting repository key: its
// targets leave every permission unless removed is RemovedNone, and its
// project binding goes, under the project guard and in the caller's
// transaction.
func RemoveRepository(ctx context.Context, st BindingStore, key string, removed accessapi.RemovedRepository) error {
	return st.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // binding steps preserve their own error context
		if err := st.Projects().Guard(ctx); err != nil {
			return err //nolint:wrapcheck // preserve the shared guard failure
		}
		if removed != accessapi.RemovedNone {
			err := permission.ForgetRepository(ctx, st.Permissions(), key,
				removed == accessapi.RemovedReleaseBundles, time.Now().UTC())
			if err != nil {
				return fmt.Errorf("remove repository from permissions: %w", err)
			}
		}
		// A missing binding is valid for a repository predating this lifecycle.
		// Detect it before DeleteAssignment's nested transaction can mark the
		// enclosing SQL transaction for rollback. The guard keeps this read
		// and the removal in the same authority snapshot.
		if _, err := st.Projects().Assignment(ctx, key); err != nil {
			if errors.Is(err, kernel.ErrNotFound) {
				return nil
			}
			return fmt.Errorf("read repository binding: %w", err)
		}
		if err := st.Projects().DeleteAssignment(ctx, key); err != nil {
			return fmt.Errorf("remove repository binding: %w", err)
		}
		return nil
	})
}

// RepositoryShare is repository key's share with project, with the sharing
// revision read in the same transaction; kernel.ErrNotFound when the
// repository has no binding or does not share with project. The store's
// errors pass through unwrapped.
//
// That there is no share is an answer, which callers act on inside their own
// transaction, so it must not leave the function given to ReadTx as an error:
// an SQL store would fail the enclosing transaction for it (tx.ReadRunner).
func RepositoryShare(ctx context.Context, st BindingStore, key, project string) (accessapi.ProjectShare, error) {
	var (
		out     accessapi.ProjectShare
		missing error
	)
	err := st.ReadTx(ctx, func(ctx context.Context) error {
		a, err := st.Projects().Assignment(ctx, key)
		if errors.Is(err, kernel.ErrNotFound) {
			missing = err
			return nil
		}
		if err != nil {
			return err //nolint:wrapcheck // the store's errors are the contract's
		}
		share, ok := ShareOf(a, project)
		if !ok {
			missing = fmt.Errorf("repository %q is not shared with project %q: %w", key, project, kernel.ErrNotFound)
			return nil
		}
		authority, err := st.Projects().SharingAuthority(ctx, key)
		if err != nil {
			return err //nolint:wrapcheck // the store's errors are the contract's
		}
		share.Revision = string(authority.Revision)
		out = share
		return nil
	})
	if err == nil {
		err = missing
	}
	return out, err //nolint:wrapcheck // the store's errors are the contract's
}

// ShareOf is a's share with consumer, false when a does not share the
// repository with it. A target share's own time wins over the all-project
// share's, as the target was named [I].
func ShareOf(a model.RepositoryAssignment, consumer string) (accessapi.ProjectShare, bool) {
	at, named := a.SharedAt[consumer]
	if !named && !slices.Contains(a.SharedWith, consumer) {
		if !a.SharedWithAll {
			return accessapi.ProjectShare{}, false
		}
		at = a.SharedWithAllAt
	}
	return accessapi.ProjectShare{RepoKey: a.RepoKey, Mode: string(SharedMode(a)), SharedAt: at}, true
}
