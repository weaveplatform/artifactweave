package releases

import (
	"context"

	releaseshttp "github.com/weaveplatform/artifactweave/internal/releases/adapters/http"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev2"
)

// txProbe is the store's own answer to whether ctx carries a transaction.
// The module's ports do not have it; every store the application builds
// does.
type txProbe interface {
	InTx(ctx context.Context) bool
}

// signer signs release bundle v2 statements with the key pairs of the key
// pair API. Over a store without the probe it cannot refuse a Prepare
// inside a transaction, which no caller of this module makes.
func (m *Module) signer() bundlev2.Signer {
	s := bundlev2.Signer{Keys: m.deps.Access.Keys, Ensurer: m.deps.Access.KeypairEnsurer}
	if probe, ok := m.deps.Store.(txProbe); ok {
		s.InTx = probe.InTx
	}
	return s
}

// snapshotter copies a version's files into its folder.
func (m *Module) snapshotter() bundlev2.Snapshotter {
	return bundlev2.Snapshotter{Store: m.deps.Store, Items: m.deps.BundleItems, Log: m.deps.Log}
}

// bundlesV2 is the release bundle v2 service, nil without one of the ports
// a create needs: the key pairs, the artifacts module's source reads,
// content writes and storing repositories, and the work queue.
func (m *Module) bundlesV2() *bundlev2.Service {
	d := m.deps
	if d.Access.Keys == nil || d.BundleSources == nil || d.BundleItems == nil || d.BundleRepositories == nil || d.Work == nil {
		return nil
	}
	svc := &bundlev2.Service{
		Store: d.Store, Authority: m.authority(), Signer: m.signer(),
		Sources: d.BundleSources, Items: d.BundleItems, Storing: d.BundleRepositories,
		Work: d.Work, Snapshot: m.snapshotter(), Deleter: m.deleter(), InstanceID: d.InstanceID,
		UpdateWait: d.UpdateWait,
	}
	// Set only when present: a nil Repositories in the interface field
	// would pass the service's nil check and fail on first use.
	if d.Repositories != nil {
		svc.Repositories = d.Repositories
	}
	return svc
}

// lifecycle is the Lifecycle partial over what the module holds. A port the
// module was built without stays nil, and its operations answer 501.
func (m *Module) lifecycle() *releaseshttp.LifecycleAPI {
	return &releaseshttp.LifecycleAPI{
		Authority: m.authority(), Items: m.deps.BundleItems, Bundles: m.bundlesV2(), Promotions: m.promotions(),
	}
}
