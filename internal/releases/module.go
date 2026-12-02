package releases

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	releaseshttp "github.com/weaveplatform/artifactweave/internal/releases/adapters/http"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev1"
	"github.com/weaveplatform/artifactweave/internal/releases/core/distribution"
	"github.com/weaveplatform/artifactweave/internal/releases/core/retention"
	"github.com/weaveplatform/artifactweave/internal/releases/core/signing"
)

// Store is the releases metadata, the schedule positions and work queue
// bundle retention schedules through and whose store jobs the bundle view
// reads, and the instance settings that hold the Distribution settings.
// All methods share one unit of work.
type Store interface {
	retention.Store
	Settings() settings.SettingsStore
}

// Deps supplies the module's store, current access, the artifacts module's
// bundle query resolution and content writes, and the instance's identity.
// Access's DestinationPermissions and Tokens serve the Distribution
// permissions and tokens; without them those operations answer 501 and
// distribution stays an administrator's.
type Deps struct {
	Store  Store
	Access accessapi.API
	// BundleQueries resolves a release bundle's AQL as its author. Without
	// it the version operations answer 501, as a router built without the
	// module does.
	BundleQueries artifactsapi.BundleQueries
	// BundleItems removes a deleted source version's folder from its
	// storing repository. Without it the Artifactory bundle view answers
	// 501, as a router built without the module does. An edge also holds
	// and places received content through it.
	BundleItems artifactsapi.BundleItems
	// BundleKeys keeps the bundle signing keys. Without it the keys/pgp
	// operations answer 501.
	BundleKeys accessapi.BundleSigningKeys
	// TrustedKeys verifies bundle signatures (signing.Verifier) for an
	// edge's distribution and an import.
	TrustedKeys accessapi.TrustedKeys
	// Repositories, with BundleItems and Work, receive distributed
	// versions on an edge: the target repositories, the held content and
	// its placement, and the queue the completion of a received job runs
	// on (RegisterWork registers its handler). Without all three
	// API().Distribution is nil.
	Repositories artifactsapi.Repositories
	Work         *work.Queue
	// Transport carries an edge's status entries back to the source;
	// without it (until DIST-04 binds one) the outcome is recorded and
	// read through DistributionApplier.Outcome alone.
	Transport releasesapi.DistributionTransport
	// InstanceID is the instance's jfrt@<uuid> identity, from which the
	// Distribution service id is derived.
	InstanceID string
	Log        *slog.Logger
}

var errNoStore = errors.New("releases: Deps.Store is required")

// Module owns release bundles v1 and their distribution. Construction does no
// I/O and starts no worker.
type Module struct {
	deps Deps
	api  releasesapi.API
}

// Authoriser is the destination check distribution and its deletion run on
// the edges they selected: an administrator always, anyone else only on
// edges a Distribution permission covers.
func (m *Module) Authoriser() distribution.Authoriser {
	return distribution.Authoriser{Permissions: m.deps.Access.DestinationPermissions}
}

// New constructs the module without reading or writing its dependencies.
func New(d Deps) (*Module, error) {
	if d.Store == nil {
		return nil, errNoStore
	}
	if d.Log == nil {
		d.Log = slog.New(slog.DiscardHandler)
	}
	m := &Module{deps: d}
	if r := m.receiver(); r != nil {
		m.api.Distribution = r
	}
	return m, nil
}

// receiver is the edge's receive service, nil without what it needs.
func (m *Module) receiver() *distribution.Receiver {
	if m.deps.Repositories == nil || m.deps.BundleItems == nil || m.deps.Work == nil {
		return nil
	}
	r := &distribution.Receiver{
		Store: m.deps.Store, Items: m.deps.BundleItems, Repositories: m.deps.Repositories,
		Work: m.deps.Work, Transport: m.deps.Transport, Log: m.deps.Log,
	}
	// Set only when present: a nil TrustedKeys in the Verifier field would
	// pass signing.Check's nil test and fail on first use.
	if m.deps.TrustedKeys != nil {
		r.Keys = m.deps.TrustedKeys
	}
	return r
}

// RegisterWork registers the completion of received distribution jobs
// (distribution.ReceiveKind) before the application starts the queue. It
// leases no work and starts no goroutine; a module that cannot receive
// registers nothing.
func (m *Module) RegisterWork(queue *work.Queue) error {
	r := m.receiver()
	if r == nil {
		return nil
	}
	if queue == nil {
		return fmt.Errorf("release bundle receiving needs a work queue: %w", kernel.ErrStore)
	}
	if err := queue.Handle(distribution.ReceiveKind, r.Run); err != nil {
		return fmt.Errorf("register release bundle receiving: %w", err)
	}
	return nil
}

// API returns the module's published contracts.
func (m *Module) API() releasesapi.API { return m.api }

// HTTP returns the module's partial strict servers: the Distribution spec's
// and the Artifactory spec's release bundle operations.
func (m *Module) HTTP() (*releaseshttp.DistributionAPI, *releaseshttp.ReleaseBundlesAPI) {
	system := &distribution.System{Store: m.deps.Store, InstanceID: m.deps.InstanceID}
	security := releaseshttp.Security{
		Permissions: m.deps.Access.DestinationPermissions,
		Tokens:      m.deps.Access.Tokens,
		Identity:    m.deps.Access.Identity,
	}
	dist := &releaseshttp.DistributionAPI{System: system, Security: security}
	if m.deps.BundleQueries != nil {
		dist.Bundles = &bundlev1.Service{Store: m.deps.Store, Queries: m.deps.BundleQueries}
	}
	if m.deps.BundleKeys != nil {
		dist.Keys = m.Keys()
	}
	view := &releaseshttp.ReleaseBundlesAPI{Retention: &retention.Service{Store: m.deps.Store}}
	if m.deps.BundleItems != nil {
		view.View = &bundlev1.View{Store: m.deps.Store, Work: m.deps.Store.WorkQueue(), Items: m.deps.BundleItems}
	}
	return dist, view
}

// ScheduleHandlers supplies the shared scheduler's bundle retention run,
// which deletes in the handler: each deletion is a transaction of its own,
// fenced by the occurrence's lease, so a large backlog drains over runs.
func (m *Module) ScheduleHandlers() map[string]schedule.Handler {
	svc := retention.Service{Store: m.deps.Store}
	return map[string]schedule.Handler{retention.ScheduleKind: func(ctx context.Context, trigger schedule.Trigger) error {
		n, err := svc.ScheduledRun(ctx, trigger)
		if n > 0 {
			m.deps.Log.InfoContext(ctx, "bundle retention deleted versions", "deleted", n)
		}
		if err != nil {
			return fmt.Errorf("bundle retention run: %w", err)
		}
		return nil
	}}
}

// Keys returns the bundle signing key service over Deps.BundleKeys, which
// signs manifests too. No Propagator is bound until KEY-04.
func (m *Module) Keys() *signing.Keys { return &signing.Keys{Store: m.deps.BundleKeys} }

// Verifier returns what checks a bundle signature against the trusted keys,
// nil without Deps.TrustedKeys, which signing.Check refuses.
func (m *Module) Verifier() signing.Verifier {
	if m.deps.TrustedKeys == nil {
		return nil
	}
	return m.deps.TrustedKeys
}
