package storetest

import (
	"testing"

	accstoretest "github.com/weaveplatform/artifactweave/internal/access/adapters/storetest"
	accapi "github.com/weaveplatform/artifactweave/internal/access/api"
	accport "github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	artstoretest "github.com/weaveplatform/artifactweave/internal/artifacts/adapters/storetest"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	artport "github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	evstoretest "github.com/weaveplatform/artifactweave/internal/evidence/adapters/storetest"
	evport "github.com/weaveplatform/artifactweave/internal/evidence/core/port"
	fedstoretest "github.com/weaveplatform/artifactweave/internal/federation/adapters/storetest"
	fedport "github.com/weaveplatform/artifactweave/internal/federation/core/port"
	ntfstoretest "github.com/weaveplatform/artifactweave/internal/notifications/adapters/storetest"
	ntfport "github.com/weaveplatform/artifactweave/internal/notifications/core/port"
	platstoretest "github.com/weaveplatform/artifactweave/internal/platform/store/storetest"
	relstoretest "github.com/weaveplatform/artifactweave/internal/releases/adapters/storetest"
	relport "github.com/weaveplatform/artifactweave/internal/releases/core/port"
	retstoretest "github.com/weaveplatform/artifactweave/internal/retention/adapters/storetest"
	retport "github.com/weaveplatform/artifactweave/internal/retention/core/port"
	wrkstoretest "github.com/weaveplatform/artifactweave/internal/workers/adapters/storetest"
	wrkport "github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// Store is what the composite contract runs on: the platform's store and
// each module's port store, which together are every accessor of the
// composite stores, over the unit of work they share. Both composites are
// one; a store that leaves out an accessor any module's port declares is
// not.
type Store interface {
	platstoretest.Store
	artport.Store
	accport.Store
	ntfport.Store
	retport.Store
	fedport.Store
	relport.Store
	wrkport.Store
	evport.Store
	// SetIdentityFeed binds the access module's identity feed, which the
	// composite's root transactions publish to.
	SetIdentityFeed(accapi.IdentityFeed)
	// ItemFeed completes the store of the artifacts module's item service.
	ItemFeed() artapi.ItemFeed
}

var (
	_ Store = (*appsql.Store)(nil)
	_ Store = (*inmem.Store)(nil)
)

// Factory returns a fresh, empty store and registers its cleanup with t.
type Factory func(t *testing.T) Store

// Run executes the full contract, one subtest per concern, each on its own
// store.
func Run(t *testing.T, newStore Factory) {
	t.Helper()
	runCore(t, newStore)
	artstoretest.Run(t, func(t *testing.T) artport.Store { return newStore(t) })
	// A layout document lives in the platform's config store and fences the
	// artifacts module's remote sources, so this test needs a whole composite and
	// is not part of the artifacts contract.
	t.Run("RemoteLayoutFences", func(t *testing.T) { testRemoteLayoutFences(t, newStore(t)) })
	t.Run("CleanupPolicyGenerations", func(t *testing.T) { testCleanupPolicyGenerations(t, newStore(t)) })
	t.Run("CleanupPolicyConcurrentDisable", func(t *testing.T) { testCleanupPolicyConcurrentDisable(t, newStore(t)) })
	t.Run("CleanupRunAdmission", func(t *testing.T) { testCleanupRunAdmission(t, newStore(t)) })
	t.Run("CleanupRunConcurrentAdmission", func(t *testing.T) { testCleanupRunConcurrentAdmission(t, newStore(t)) })
	t.Run("CleanupRunProjectLifetime", func(t *testing.T) { testCleanupRunProjectLifetime(t, newStore(t)) })
	t.Run("IdentityFeed", func(t *testing.T) { testIdentityFeed(t, newStore(t)) })
	t.Run("UserLifecycleStaged", func(t *testing.T) { testUserLifecycleStaged(t, newStore(t)) })
	// The access module's cleanup runs inside the artifacts module's
	// repository delete, so only the composite holds both sides.
	t.Run("RepositoryPermissions", func(t *testing.T) { testRepositoryPermissions(t, newStore(t)) })
	// Only the composite's root transactions take the project guard.
	t.Run("TransfersToOneTarget", func(t *testing.T) { testTransfersToOneTarget(t, newStore) })
	t.Run("TransfersCrossed", func(t *testing.T) { testTransfersCrossed(t, newStore(t)) })
	accstoretest.Run(t, func(t *testing.T) accport.Store { return newStore(t) })
	ntfstoretest.Run(t, func(t *testing.T) ntfport.Store { return newStore(t) })
	retstoretest.Run(t, func(t *testing.T) retport.Store { return newStore(t) })
	fedstoretest.Run(t, func(t *testing.T) fedport.Store { return newStore(t) })
	platstoretest.RunWithoutWatches(
		t,
		func(t *testing.T) platstoretest.Store { return newStore(t) },
	)
	relstoretest.Run(t, func(t *testing.T) relport.Store { return newStore(t) })
	wrkstoretest.Run(t, func(t *testing.T) wrkport.Store { return newStore(t) })
	evstoretest.Run(t, func(t *testing.T) evport.Store { return newStore(t) })
	runBuildRowLock(t, newStore)
}
