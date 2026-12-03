package port

import (
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
)

// Store is the part of the metadata store the releases module uses: release
// bundles, their distribution and what an edge receives, with the shared
// unit of work (tx.Runner). Instance and Events are the platform's: the
// instance identity that names the origin of the module's events, and the
// module event stream they are staged on in the transaction of the write
// they describe (releases/core/events).
type Store interface {
	tx.Runner
	Bundles() BundleStore
	Distribution() DistributionStore
	Received() ReceiveStore
	Instance() instance.InstanceStore
	Events() outbox.EventStore
}
