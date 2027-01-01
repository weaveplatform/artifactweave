package releases

import (
	"context"
	"fmt"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev2"
)

// deleter removes release bundle v2 versions.
func (m *Module) deleter() bundlev2.Deleter {
	d := bundlev2.Deleter{
		Store: m.deps.Store, Items: m.deps.BundleItems, Evidence: m.deps.Recorder, Now: m.deps.Now, Log: m.deps.Log,
	}
	// Set only when present: a nil *work.Queue in the interface field would
	// fail on first use instead of reading as absent.
	if m.deps.Work != nil {
		d.Work = m.deps.Work
	}
	if m.deps.BundleItems != nil {
		d.Promotions = m.promotionRemover()
	}
	return d
}

// purger forgets the deleted versions the retention has run out for.
func (m *Module) purger() bundlev2.Purger {
	return bundlev2.Purger{
		Store: m.deps.Store, Items: m.deps.BundleItems, Policies: m.deps.StoragePolicies, Now: m.deps.Now,
	}
}

// PurgeDeletedBundles runs one pass of the purge of deleted release bundle
// v2 versions, as the queue does every bundlev2.PurgeInterval. Without
// Deps.BundleItems or Deps.StoragePolicies there is nothing it can purge,
// which is kernel.ErrStore.
func (m *Module) PurgeDeletedBundles(ctx context.Context) error {
	if m.deps.BundleItems == nil || m.deps.StoragePolicies == nil {
		return fmt.Errorf("the purge of deleted release bundles needs BundleItems and StoragePolicies: %w", kernel.ErrStore)
	}
	return m.purger().Run(ctx) //nolint:wrapcheck // the purger names what failed
}

// purgeKey is the key of the one item of bundlev2.PurgeKind.
const purgeKey = "purge"

// registerDeleteWork registers the handler of a delete that was not waited
// for and, when the module can purge, the periodic purge with its one item.
func (m *Module) registerDeleteWork(queue *work.Queue) error {
	// Built at each item: the recorder may be registered after the work is.
	if err := queue.Handle(bundlev2.DeleteKind, func(ctx context.Context, item work.WorkItem) error {
		d := m.deleter()
		// The handler runs on the queue it is registered on, which is where
		// a module built without Deps.Work still finishes what was queued.
		d.Work = queue
		return d.Run(ctx, item) //nolint:wrapcheck // the deleter names what failed
	}); err != nil {
		return fmt.Errorf("register release bundle v2 deletes: %w", err)
	}
	if m.deps.StoragePolicies == nil {
		return nil
	}
	purger := m.purger()
	if err := queue.HandleEvery(bundlev2.PurgeKind, bundlev2.PurgeInterval, func(ctx context.Context, _ work.WorkItem) error {
		if err := purger.Run(ctx); err != nil {
			return err //nolint:wrapcheck // the purger names what failed
		}
		// The item is done once this returns; queueing the next keeps the
		// schedule going.
		return queue.Enqueue(ctx, bundlev2.PurgeKind, purgeKey, nil) //nolint:wrapcheck // the queue names the item
	}); err != nil {
		return fmt.Errorf("register the purge of deleted release bundles: %w", err)
	}
	// An item that is already pending keeps its schedule, so a restart adds
	// none. Registration has no request to take a context from.
	if err := queue.Enqueue(context.Background(), bundlev2.PurgeKind, purgeKey, nil); err != nil {
		return fmt.Errorf("queue the purge of deleted release bundles: %w", err)
	}
	return nil
}

// RepositoryLifecycle returns what keeps the module's release bundle v2
// records in step with its storing repositories, for the artifacts module
// to call inside a repository change's transaction.
func (m *Module) RepositoryLifecycle() artifactsapi.RepositoryLifecycle {
	return RepositoryLifecycleOver(m.deps.Store, m.deps.Repositories, m.deps.BundleItems)
}

// RepositoryLifecycleOver is the module's RepositoryLifecycle over st alone,
// for config apply and the bootstrap descriptor, which change and delete
// repositories without the modules. repositories and items may be nil: the
// versions then keep their project, and no hold is released.
func RepositoryLifecycleOver(st Store, repositories bundlev2.RepositoryReader, items artifactsapi.BundleItems) artifactsapi.RepositoryLifecycle {
	return storingLifecycle{store: st, repositories: repositories, items: items}
}

type storingLifecycle struct {
	store        Store
	repositories bundlev2.RepositoryReader
	items        artifactsapi.BundleItems
}

// ResetRepository forgets everything kept of a storing repository that is
// deleted or created: bundlev2.ForgetRepository. Any other repository holds
// nothing of release bundles v2.
func (l storingLifecycle) ResetRepository(ctx context.Context, key string) error {
	if !artifactsapi.IsStoringRepositoryKey(key) {
		return nil
	}
	return bundlev2.ForgetRepository(ctx, l.store, l.items, key) //nolint:wrapcheck // names what failed
}

// RefreshRepository gives the versions of a storing repository the project
// it has now: bundlev2.FollowProject.
func (l storingLifecycle) RefreshRepository(ctx context.Context, key string) error {
	if l.repositories == nil || !artifactsapi.IsStoringRepositoryKey(key) {
		return nil
	}
	return bundlev2.FollowProject(ctx, l.store, l.repositories, key) //nolint:wrapcheck // names what failed
}
