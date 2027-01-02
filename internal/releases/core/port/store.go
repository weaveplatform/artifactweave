package port

import (
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
)

// Store is the part of the metadata store the releases module uses: release
// bundles, their distribution and what an edge receives, release bundle v2
// versions with their files, promotions and deleted versions, with the
// shared unit of work (tx.Runner) and, for what only reads, one state of
// them (tx.ReadRunner). Instance and Events are the platform's: the
// instance identity that names the origin of the module's events, and the
// module event stream they are staged on in the transaction of the write
// they describe (releases/core/events).
type Store interface {
	tx.Runner
	tx.ReadRunner
	Bundles() BundleStore
	Distribution() DistributionStore
	Received() ReceiveStore
	Versions() VersionStore
	VersionFiles() VersionFileStore
	Promotions() PromotionStore
	DeletedVersions() DeletedVersionStore
	Instance() instance.InstanceStore
	Events() outbox.EventStore
}
