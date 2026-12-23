package federated

import (
	"context"
	"fmt"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// Configurations is the replication configuration a repository's lifetime
// boundaries refresh and reset before its members. It is declared here, with
// the two methods the lifecycle calls, so this package does not import the
// replication service that satisfies it.
type Configurations interface {
	RefreshRepository(ctx context.Context, key string) error
	ResetRepository(ctx context.Context, key string) error
}

// RepositoryLifecycle is the module's part in a repository's write
// (artifacts/api's RepositoryLifecycle and RepositoryAdmission): replication
// first, then the federated members. A member refusal is returned as the
// *RefusalError Membership made; the binding gives it the caller's envelope.
type RepositoryLifecycle struct {
	// Configurations builds the replication configuration when a method
	// runs, never when the lifecycle is built: the module is assembled
	// without touching its store, and building the service reads the
	// store's accessors.
	Configurations func() Configurations
	// Membership builds the membership service as the module stands when a
	// method runs, so one built before the stream engine opened still wakes
	// it. Its error means the store keeps no federated members.
	Membership   func() (Membership, error)
	Repositories artifactsapi.Repositories
	// Guard is the project guard; nil when the access module supplied no
	// projects contract, which ResetRepository refuses.
	Guard func(context.Context) error
}

// RefreshRepository refreshes replication and then a federated repository's
// members, queueing configSync when they changed; a repository no longer
// federated loses its members.
func (l RepositoryLifecycle) RefreshRepository(ctx context.Context, key string) error {
	if err := l.Configurations().RefreshRepository(ctx, key); err != nil {
		return err //nolint:wrapcheck // the service supplies repository refresh context
	}
	return l.reconcile(ctx, key)
}

// ResetRepository resets replication and drops the key's federated members,
// on a fresh create (CreatedRepository then stores the new ones) and before
// a delete.
func (l RepositoryLifecycle) ResetRepository(ctx context.Context, key string) error {
	if l.Guard == nil {
		return fmt.Errorf("replication repository guard is unavailable: %w", kernel.ErrStore)
	}
	if err := l.Configurations().ResetRepository(ctx, key); err != nil {
		return err //nolint:wrapcheck // service supplies lifetime context
	}
	if ms, err := l.Membership(); err == nil {
		return ms.Clear(ctx, key)
	}
	return nil
}

// AdmitRepository checks a federated repository's members before it is
// stored and rewrites them to their stored form (Membership.Admit).
func (l RepositoryLifecycle) AdmitRepository(ctx context.Context, c *repo.Config) error {
	ms, err := l.Membership()
	if err != nil {
		if c.Class != repo.Federated {
			return nil
		}
		return err
	}
	if err := ms.CheckLocalUpdate(ctx, *c, l.Repositories.Get); err != nil {
		return err
	}
	return ms.Admit(ctx, c)
}

// CreatedRepository stores a new federated repository's members and queues
// its configuration to each of them.
func (l RepositoryLifecycle) CreatedRepository(ctx context.Context, key string) error {
	return l.reconcile(ctx, key)
}

func (l RepositoryLifecycle) reconcile(ctx context.Context, key string) error {
	ms, err := l.Membership()
	if err != nil || l.Repositories == nil {
		// A store without membership holds no federated members to keep.
		return nil //nolint:nilerr // see above
	}
	c, err := l.Repositories.Get(ctx, key)
	if err != nil {
		return fmt.Errorf("read repository %s for its members: %w", key, err)
	}
	return ms.Reconcile(ctx, c, true)
}

// MembershipLifecycle is the membership part of the repository lifecycle
// over a store alone, for config apply and the bootstrap descriptor, which
// run without the modules: their federated repositories get the member
// checks and the membership table the repositories API gives, with
// configSync queued for the runtime to send. Get reads a stored repository
// in the caller's transaction.
type MembershipLifecycle struct {
	Membership Membership
	Get        func(context.Context, string) (repo.Config, error)
}

// ResetRepository drops the key's federated members.
func (l MembershipLifecycle) ResetRepository(ctx context.Context, key string) error {
	return l.Membership.Clear(ctx, key)
}

// RefreshRepository stores the repository's members as they now are and
// queues configSync when they changed.
func (l MembershipLifecycle) RefreshRepository(ctx context.Context, key string) error {
	return l.reconcile(ctx, key)
}

// AdmitRepository checks a federated repository's members before it is
// stored and rewrites them to their stored form.
func (l MembershipLifecycle) AdmitRepository(ctx context.Context, c *repo.Config) error {
	if err := l.Membership.CheckLocalUpdate(ctx, *c, l.Get); err != nil {
		return err
	}
	return l.Membership.Admit(ctx, c)
}

// CreatedRepository stores a new federated repository's members and queues
// its configuration to each of them.
func (l MembershipLifecycle) CreatedRepository(ctx context.Context, key string) error {
	return l.reconcile(ctx, key)
}

func (l MembershipLifecycle) reconcile(ctx context.Context, key string) error {
	c, err := l.Get(ctx, key)
	if err != nil {
		return fmt.Errorf("read repository %s for its members: %w", key, err)
	}
	return l.Membership.Reconcile(ctx, c, true)
}
