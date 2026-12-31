package storetest

import (
	"testing"

	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// Factory returns a fresh, empty releases store and registers the store's
// cleanup with t.
type Factory func(t *testing.T) port.Store

// Run runs the releases contract on stores from newStore, one subtest per
// concern, each on a store of its own: Bundles, BundleRetention,
// RetentionConfig, AuditPage, RetentionCandidates, BundleExports,
// Distribution, DistributionWindows and MaintenanceTokens, and what an edge
// receives: Staging, StagedArtifacts and Receipts; and Events, the module
// event stream's commit and rollback with the write.
func Run(t *testing.T, newStore Factory) {
	t.Helper()
	runBundles(t, newStore)
	runLifecycle(t, newStore)
	runMaintenance(t, newStore)
	runReceive(t, newStore)
	runEvents(t, newStore)
}
