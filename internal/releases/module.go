package releases

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"time"

	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	fedapi "github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/observe"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	releaseshttp "github.com/weaveplatform/artifactweave/internal/releases/adapters/http"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/authority"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev1"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev2"
	"github.com/weaveplatform/artifactweave/internal/releases/core/distribution"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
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
	// Meters is where the module registers its metrics (decision 0016); nil registers none.
	Meters    metric.MeterProvider
	Telemetry *observe.Telemetry
	Store     Store
	Access    accessapi.API
	// BundleQueries resolves a release bundle's AQL as its author. Without
	// it the version operations answer 501, as a router built without the
	// module does.
	BundleQueries artifactsapi.BundleQueries
	// BundleItems removes a deleted source version's folder from its
	// storing repository, on every delete path. Without it the Artifactory
	// bundle view answers 501, as a router built without the module does.
	// An edge also holds and places received content through it.
	BundleItems artifactsapi.BundleItems
	// BundleRepositories finds and creates the storing repositories of
	// release bundles v2 (decision 0046), the whole of what the module asks
	// about repositories of its own.
	BundleRepositories artifactsapi.ReleaseBundleRepositories
	// BundleSources reads the files a release bundle v2 is created from, as
	// its author. Without it, BundleItems, BundleRepositories or Work the
	// create and status operations answer 501.
	BundleSources artifactsapi.BundleSources
	// BundleKeys keeps the bundle signing keys. Without it the keys/pgp
	// operations answer 501.
	BundleKeys accessapi.BundleSigningKeys
	// Repositories and Work, with BundleItems, sign and store versions:
	// the storing repository's check, the queue the store work item joins
	// (RegisterWork registers its handler) and the copy into the
	// repository. Without Repositories or Work, signing answers 501. On an
	// edge the same three receive distributed versions: the target
	// repositories, the queue the completion of a received job runs on,
	// and the held content and its placement. Without all three
	// API().Distribution is nil.
	Repositories artifactsapi.Repositories
	Work         *work.Queue
	// TrustedKeys verifies bundle signatures (signing.Verifier) for an
	// edge's distribution and an import.
	TrustedKeys accessapi.TrustedKeys
	// DistributionPeers lists the edges, and TrustedKeyPush carries the
	// public halves of the bundle signing keys to them (KEY-04). Without
	// either, propagation finds no edge and reports FAILURE.
	DistributionPeers fedapi.DistributionPeers
	TrustedKeyPush    fedapi.TrustedKeyPush
	// Transport carries a source's jobs to its edges and an edge's status
	// entries back: app binds federation's distribution stream (DIST-04).
	// Without it, or without DistributionPeers, the distribution
	// operations answer 501, API().StatusSink is nil, and an edge's
	// outcome is recorded and read through DistributionApplier.Outcome
	// alone.
	Transport releasesapi.DistributionTransport
	// InstanceID is the instance's jfrt@<uuid> identity, from which the
	// Distribution service id is derived.
	InstanceID string
	// StuckAfter is how long a distribution job may wait for its edge
	// before it is stuck (distribution.Distributor.StuckAfter):
	// distribution.DefaultStuckAfter when zero, as in production. A test
	// instance shortens it so a partitioned edge shows as stuck.
	StuckAfter time.Duration
	// UpdateWait is how long an update or a finalize of a release bundle
	// v2 draft waits for a draft another request holds before it answers
	// 409 (bundlev2.Service.UpdateWait): bundlev2.DefaultUpdateWait when
	// zero, as in production. A test shortens it.
	UpdateWait time.Duration
	// StoragePolicies gives the trash can's retention, which is how long a
	// deleted release bundle v2 version stays restorable. Without it
	// deleted versions are never purged.
	StoragePolicies artifactsapi.StoragePolicies
	// Recorder stores the evidence of a promotion and removes it again, and
	// a deleted version's with it. Without it, and until RegisterRecorder,
	// promotions leave no evidence.
	Recorder evidenceapi.Recorder
	// BaseURL is the server's configured base URL, which the evidence of a
	// promotion names; nil is none.
	BaseURL func(context.Context) string
	// Now is the clock a release bundle v2 deletion and its purge read;
	// time.Now when nil, as in production. A test moves it past the
	// retention.
	Now func() time.Time
	// Blobs is the blob store an export reads artifact content from and
	// an import writes it to. ExportDir is where exports are written;
	// ImportDir, distribution.import_dir, the only place an import reads
	// from. The application creates both at start. Without Blobs, Work
	// and ExportDir the export operations answer 501; without Blobs,
	// ImportDir and what an edge receives with, the import operations do.
	Blobs     blob.Store
	ExportDir string
	ImportDir string
	Log       *slog.Logger
}

var errNoStore = errors.New("releases: Deps.Store is required")

// Module owns release bundles v1 and their distribution. Construction does no
// I/O and starts no worker.
type Module struct {
	metrics *releaseMetrics
	deps    Deps
	api     releasesapi.API
}

// Authoriser is the destination check distribution and its deletion run on
// the edges they selected: an administrator always, anyone else only on
// edges a Distribution permission covers.
func (m *Module) Authoriser() distribution.Authoriser {
	return distribution.Authoriser{Permissions: m.deps.Access.DestinationPermissions}
}

// authority returns the permission checks of release bundles v2 (decision
// 0046), over the access module's services: the Lifecycle operations of
// later tickets ask it, the writes inside their transaction.
func (m *Module) authority() authority.Authority {
	return authority.Authority{
		Authenticator: m.deps.Access.Authenticator,
		Authorizer:    m.deps.Access.Authorizer,
		Projects:      m.deps.Access.Projects,
	}
}

// New constructs the module without reading or writing its dependencies.
func New(ctx context.Context, d Deps) (*Module, error) {
	if d.Meters == nil {
		d.Meters = noop.NewMeterProvider()
	}
	if d.Store == nil {
		return nil, errNoStore
	}
	if d.Log == nil {
		d.Log = slog.New(slog.DiscardHandler)
	}
	m := &Module{deps: d}
	if d.Telemetry != nil && d.Telemetry.Enabled() {
		metrics, err := newReleaseMetrics(ctx, d.Meters)
		if err != nil {
			return nil, fmt.Errorf("register release metrics: %w", err)
		}
		m.metrics = metrics
	}
	if r := m.receiver(); r != nil {
		m.api.Distribution = r
	}
	if dist := m.distributor(); dist != nil {
		m.api.StatusSink = dist
	}
	if bundles := m.bundlesV2(); bundles != nil {
		m.api.Versions = versionReader{bundles}
	}
	return m, nil
}

// distributor is the source's distribution service, nil without the
// transport and the edges it needs.
func (m *Module) distributor() *distribution.Distributor {
	if m.deps.Transport == nil || m.deps.DistributionPeers == nil {
		return nil
	}
	d := &distribution.Distributor{
		Store: m.deps.Store, Peers: m.deps.DistributionPeers, Transport: m.deps.Transport,
		Authoriser: m.Authoriser(), InstanceID: m.deps.InstanceID, Log: m.deps.Log,
	}
	if m.metrics != nil {
		d.Requested = m.metrics.requested
	}
	// Set only when present: a nil Repositories in the interface field
	// would pass the service's nil check and fail on first use.
	if m.deps.Repositories != nil {
		d.Repositories = m.deps.Repositories
	}
	if m.deps.Work != nil {
		d.Work = m.deps.Work
	}
	// A remote delete's on_success delete takes the version delete path, so
	// a kept version stays and the stored folder goes with the record.
	versions := m.bundles()
	d.RemoveSource = func(ctx context.Context, name, version string) error {
		return versions.Delete(ctx, name, version, false)
	}
	// A dynamic distribution creates its version as a create with
	// sign_immediately would, so it answers 501 where signing does.
	if m.deps.BundleQueries != nil && versions.CanSign() {
		d.CreateSigned = func(ctx context.Context, name, version, projectKey string, spec model.BundleSpec, passphrase string) error {
			_, err := versions.Create(ctx, name, version, projectKey, bundlev1.Content{Spec: spec, Sign: true, Passphrase: passphrase})
			return err //nolint:wrapcheck // the create path's refusals answer as they would on create
		}
	}
	d.StuckAfter = m.deps.StuckAfter
	return d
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
	if dir := m.deps.ExportDir; dir != "" {
		r.ExportArchive = func(name, version string) string {
			return filepath.Join(dir, bundlev1.ExportFile(name, version))
		}
	}
	return r
}

// Bundles returns BundlesOf over the module's store, for a router assembled
// with the module but without the artifacts module's reader.
func (m *Module) Bundles() releasesapi.BundleReader { return BundlesOf(m.deps.Store) }

// API returns the module's published contracts.
func (m *Module) API() releasesapi.API { return m.api }

// HTTP returns the module's partial strict servers: the Distribution spec's
// operations, the Artifactory spec's release bundle operations and the
// Lifecycle spec's.
func (m *Module) HTTP() (*releaseshttp.DistributionAPI, *releaseshttp.ReleaseBundlesAPI, *releaseshttp.LifecycleAPI) {
	system := &distribution.System{Store: m.deps.Store, InstanceID: m.deps.InstanceID}
	security := releaseshttp.Security{
		Permissions: m.deps.Access.DestinationPermissions,
		Tokens:      m.deps.Access.Tokens,
		Identity:    m.deps.Access.Identity,
	}
	dist := &releaseshttp.DistributionAPI{System: system, Security: security, Telemetry: m.deps.Telemetry, Authorizer: m.deps.Access.Authorizer}
	if m.deps.BundleQueries != nil {
		dist.Bundles = m.bundles()
	}
	if m.deps.BundleKeys != nil {
		dist.Keys = m.Keys()
	}
	dist.Distributor = m.distributor()
	dist.Exports, dist.Imports = m.exporter(), m.importer()
	view := &releaseshttp.ReleaseBundlesAPI{Retention: m.retention(), Imports: m.importer()}
	if m.deps.BundleItems != nil {
		view.View = &bundlev1.View{
			Store: m.deps.Store, Work: m.deps.Store.WorkQueue(), Items: m.deps.BundleItems, ExportDir: m.deps.ExportDir,
		}
	}
	if view.View != nil && m.metrics != nil {
		view.View.Metrics = m.metrics
	}
	return dist, view, m.lifecycle()
}

// exporter is the export service, nil without the blob store, the queue
// and the export directory.
func (m *Module) exporter() *bundlev1.Exporter {
	if m.deps.Blobs == nil || m.deps.Work == nil || m.deps.ExportDir == "" {
		return nil
	}
	return &bundlev1.Exporter{
		Store: m.deps.Store, Dir: m.deps.ExportDir, Blobs: m.deps.Blobs, Work: m.deps.Work, Log: m.deps.Log,
	}
}

// importer is the import service, nil without the blob store, the import
// directory and the receive service an import completes through.
func (m *Module) importer() *bundlev1.Importer {
	r := m.receiver()
	if r == nil || m.deps.Blobs == nil || m.deps.ImportDir == "" {
		return nil
	}
	return &bundlev1.Importer{
		Store: m.deps.Store, Dir: m.deps.ImportDir, Blobs: m.deps.Blobs, Applier: r, Work: m.deps.Work,
		Log: m.deps.Log,
	}
}

// retention is the bundle retention service, which removes a deleted
// version's stored folder when the module holds BundleItems.
func (m *Module) retention() *retention.Service {
	svc := &retention.Service{Store: m.deps.Store, ExportDir: m.deps.ExportDir}
	if m.metrics != nil {
		svc.Metrics = m.metrics
	}
	// Set only when present: a nil pointer in the interface field would
	// pass the service's nil check and fail on first use.
	if m.deps.BundleItems != nil {
		svc.Items = m.deps.BundleItems
	}
	return svc
}

// ScheduleHandlers supplies the shared scheduler's bundle retention run,
// which deletes in the handler: each deletion is a transaction of its own,
// fenced by the occurrence's lease, so a large backlog drains over runs.
func (m *Module) ScheduleHandlers() map[string]schedule.Handler {
	svc := *m.retention()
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

// bundles is the version service, able to sign when the module holds the
// keys, the repositories and the queue, and to remove a deleted version's
// stored folder when it holds BundleItems.
func (m *Module) bundles() *bundlev1.Service {
	svc := &bundlev1.Service{Store: m.deps.Store, Queries: m.deps.BundleQueries, ExportDir: m.deps.ExportDir}
	if m.metrics != nil {
		svc.Metrics = m.metrics
	}
	// Each is set only when present: a nil pointer in an interface field
	// would pass CanSign and fail on first use.
	if m.deps.BundleKeys != nil {
		svc.Keys = signing.Keys{Store: m.deps.BundleKeys}
	}
	if m.deps.Repositories != nil {
		svc.Repositories = m.deps.Repositories
	}
	if m.deps.Work != nil {
		svc.Work = m.deps.Work
	}
	if m.deps.BundleItems != nil {
		svc.Items = m.deps.BundleItems
	}
	return svc
}

// RegisterWork registers the handler that stores signed versions
// (bundlev1.StoreKind), the one that copies the files of a release bundle v2
// version (bundlev2.SnapshotKind), when the module can receive the completion of
// received distribution jobs (distribution.ReceiveKind), and when it can
// export and import those (bundlev1.ExportKind, bundlev1.ImportKind),
// before the application starts the queue. It also registers the handler
// of a release bundle v2 delete (bundlev2.DeleteKind) and, with
// Deps.StoragePolicies, the hourly purge of deleted versions
// (bundlev2.PurgeKind), whose one item it queues, and the handler that
// places a promotion's files (lifecycle.PromoteKind) when the module has
// the stages and the repositories. It leases no work and starts no
// goroutine.
func (m *Module) RegisterWork(queue *work.Queue) error {
	if queue == nil || m.deps.BundleItems == nil {
		return fmt.Errorf("release bundle storing needs a work queue and BundleItems: %w", kernel.ErrStore)
	}
	storer := bundlev1.Storer{Store: m.deps.Store, Items: m.deps.BundleItems, Log: m.deps.Log}
	if err := queue.Handle(bundlev1.StoreKind, storer.Run); err != nil {
		return fmt.Errorf("register release bundle storing: %w", err)
	}
	if err := queue.Handle(bundlev2.SnapshotKind, m.snapshotter().Handle); err != nil {
		return fmt.Errorf("register release bundle v2 snapshots: %w", err)
	}
	if err := m.registerDeleteWork(queue); err != nil {
		return err
	}
	if err := m.registerPromotionWork(queue); err != nil {
		return err
	}
	if r := m.receiver(); r != nil {
		if err := queue.Handle(distribution.ReceiveKind, r.Run); err != nil {
			return fmt.Errorf("register release bundle receiving: %w", err)
		}
	}
	if e := m.exporter(); e != nil {
		if err := queue.Handle(bundlev1.ExportKind, e.Run); err != nil {
			return fmt.Errorf("register release bundle export: %w", err)
		}
	}
	if im := m.importer(); im != nil {
		if err := queue.Handle(bundlev1.ImportKind, im.Run); err != nil {
			return fmt.Errorf("register release bundle import: %w", err)
		}
	}
	if d := m.distributor(); d != nil {
		if err := queue.Handle(distribution.RemoveSourceKind, d.RunRemoveSource); err != nil {
			return fmt.Errorf("register distributed version removal: %w", err)
		}
	}
	return nil
}

// Keys returns the bundle signing key service over Deps.BundleKeys, which
// signs manifests too and propagates the keys to the edges through
// Deps.DistributionPeers and Deps.TrustedKeyPush.
func (m *Module) Keys() *signing.Keys {
	return &signing.Keys{Store: m.deps.BundleKeys, Propagator: signing.EdgePropagator{
		Keys: m.deps.BundleKeys, Edges: m.deps.DistributionPeers, Push: m.deps.TrustedKeyPush, Log: m.deps.Log,
	}}
}

// Verifier returns what checks a bundle signature against the trusted keys,
// nil without Deps.TrustedKeys, which signing.Check refuses.
func (m *Module) Verifier() signing.Verifier {
	if m.deps.TrustedKeys == nil {
		return nil
	}
	return m.deps.TrustedKeys
}

// Meters returns the provider shared by the module’s metric instruments.
func (m *Module) Meters() metric.MeterProvider { return m.deps.Meters }
