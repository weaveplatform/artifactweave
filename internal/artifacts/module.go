package artifacts

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/gc"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/layout"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/pkgindex"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/projectsource"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/pull"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/reindexauth"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/smart"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/removal"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/repos"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/terraformstate"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/transfer"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/usage"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/virtual"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/cocoapods"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/docker"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/helm"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/maven"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/nuget"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/terraformbackend"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
)

// errNoStore refuses Deps without a store, which every service the module
// builds reads.
var errNoStore = errors.New("artifacts: Deps.Store is required")

// Store is the metadata store the module's services and remote wiring read
// and write: the item service's (item.Store), the repositories binding's
// (repos.Store), the remote policies' (remote.Store) and the credential
// resolver's (upstream.ResolverStore). The leases and settings that guard
// the remote policy key's first creation are the item service's. Every call
// joins the transaction its context carries.
type Store interface {
	item.Store
	repos.Store
	remote.Store
	upstream.ResolverStore
	InTx(context.Context) bool
	ArchivedItems() port.ArchivedItemStore
	ColdBlobs() port.BlobIndex
	// Builds holds the build runs BuildDocuments reads (HOOK-07).
	Builds() port.BuildStore
	// Schedules holds the garbage collector's Quartz schedule (gc.Policies).
	Schedules() schedule.Store
}

// Deps is what app passes New: what the module's services and its remote
// wiring use, all over one metadata store.
type Deps struct {
	Revocation *revocation.Set
	// Meters is where the module registers its metrics (decision 0016); nil registers none.
	Meters metric.MeterProvider
	// Store is the metadata store, which the item service, the
	// repositories binding and the remote wiring read and write. It is
	// required.
	Store Store
	// Blobs is the hot tier's blob store, which the item service and the
	// remote policies write.
	Blobs blob.Store
	// ColdBlobs is the optional storage tier for archive moves.
	ColdBlobs blob.Store
	// Keys is the master key's keyring, nil without a master key. The
	// Terraform backend format seals states with it, and the remote wiring
	// derives its policy key from it.
	Keys *crypt.Keyring
	// Access is the access module's API. The module root may not import
	// access core, so the authenticator reaches the module as the API's
	// Authenticator binding.
	Access accessapi.API
	// RepositoryLifecycle resets consumer configuration on a new/deleted key
	// in the repository's metadata transaction. It performs no remote I/O.
	RepositoryLifecycle artifactsapi.RepositoryLifecycle
	// Work is the work queue that the item service queues derived work on
	// and RegisterWork registers its kinds with.
	Work *work.Queue
	// GC is the garbage collector, whose passes ScheduleHandlers runs on
	// gcConfig's schedule. app builds it, because its reapers come from
	// app's multipart and registry upload services.
	GC *gc.Collector
	// UsageSampler and DataDir supply the storage snapshot and disk metrics.
	UsageSampler *usage.Sampler
	DataDir      string
	// Settings are the module's settings, from app/config's Artifacts.
	Settings Settings
	// Log receives the logs of the remote runtimes and of the scheduled
	// garbage collection passes; nil means slog.Default().
	Log *slog.Logger
	// PrepareNIMModelUpload prepares a NIM model remote's cache upload. It
	// lives in nimmodel's http package, which the module root may not import
	// (decision 0044, dependency rules: only an ecosystem's own subtree,
	// artifacts/adapters/http and app import an ecosystem http package), so
	// app passes it in. A NIM model remote calls it on every cached read, so
	// it must be set.
	PrepareNIMModelUpload func(source.Request, *item.CacheUpload)
	// EdgeRole is distribution.edge_role: the module's Repositories apply an
	// edge's refusals of remote and federated repositories (repos.OnEdge),
	// and its remote repositories that are not Smart Remotes refuse reads
	// that would ask their upstream (remote.Policy.EdgeRole). The module's
	// own item service makes the server's writes, so it takes no edge gate;
	// the HTTP item kit's does (decision 0023, "Edge role").
	EdgeRole bool
	// Releases reads the release bundle versions the AQL releases and
	// release_artifacts domains answer over. app builds this module before
	// the releases module, so it passes releases.BundlesOf, a store-only
	// reader. Nil leaves those domains refused with 400.
	Releases releasesapi.BundleReader
}

// Module is the artifacts module as app holds it: its API, the item service
// that runs the formats' derived work, and the remote runtimes that
// OpenRemoteSources opens. app calls its methods in OpenRuntime's order
// from one goroutine; the services they open are safe for concurrent use.
type Module struct {
	revocation            *revocation.Set
	meters                metric.MeterProvider
	store                 Store
	blobs                 blob.Store
	keys                  *crypt.Keyring
	access                accessapi.API
	work                  *work.Queue
	gc                    *gc.Collector
	log                   *slog.Logger
	prepareNIMModelUpload func(source.Request, *item.CacheUpload)
	edgeRole              bool
	releases              releasesapi.BundleReader
	allowedPrivateOrigins []string
	api                   artifactsapi.API
	// gate is the before-action gate RegisterGate stores; nil proceeds.
	gate artifactsapi.Gate
	// protector is what RegisterProtector stores; nil protects nothing.
	protector artifactsapi.ItemProtector
	// after is the after-action hook RegisterAfterHook stores; nil stages
	// nothing.
	after artifactsapi.AfterHook
	// remoteHooks are the remote Workers RegisterRemoteHooks stores; nil
	// runs none.
	remoteHooks artifactsapi.RemoteHooks
	// restores is the item service of archive restores, the one module
	// service that asks the gate (HOOK-03).
	restores *item.Service
	// items runs the formats' derived work, and the remote policies ingest
	// through it.
	items        *item.Service
	virtualCache *virtual.Cache
	// formats are the formats' options, which the server and the item
	// service share, so a write applies them whether a client or derived
	// work makes it.
	formats         ecosystem.Settings
	mavenEager      *maven.MavenEager
	smartRemote     *smart.Smart
	smartRegistry   *smart.Smart
	remoteHTTP      upstream.Pool
	remoteSources   *source.Service
	registryHTTP    upstream.RegistryPool
	registrySources *source.Service
	// projectHandler is the router project-scoped remotes read through
	// (SetProjectSourceHandler).
	projectHandler atomic.Pointer[http.Handler]
	// authority is the caller authority and the remote reads' fences, whose
	// methods New and OpenRemoteSources bind.
	authority *remote.Authority
	// projects admits and serves project-scoped remotes' reads.
	projects projectsource.Source
	// registryPath is the registry path grammar both Smart Remote runtimes
	// are given. Nil silently turns off property synchronisation for
	// registry requests and refuses every side effect a registry token
	// queued, with no error anywhere.
	registryPath func(string) (image, operation, reference string, err error)
}

// New binds the module's API over d (Repositories over the store and the
// access API's Keys and Projects, Layouts from the layout engine) and
// builds the item service and the formats' settings, with the keyring as
// the Terraform backend's keys. It does no I/O: the store, the network and
// the file system are reached only by the methods app calls later. It
// refuses only Deps without a store.
func New(d Deps) (*Module, error) {
	if d.Meters == nil {
		d.Meters = noop.NewMeterProvider()
	}
	if d.Store == nil {
		return nil, errNoStore
	}
	log := d.Log
	if log == nil {
		log = slog.Default()
	}
	cache := virtual.NewCache(virtual.CacheOptions{MaxEntries: d.Settings.VirtualCacheEntries, MaxBytes: d.Settings.VirtualCacheBytes, Log: log})
	formats := d.Settings.Formats
	formats.Helm.IndexChanged = func(ctx context.Context, key string) {
		if err := cache.MemberWritten(ctx, d.Store.Repos(), key, helm.IndexPath, false); err != nil {
			log.ErrorContext(ctx, "Helm virtual index invalidation failed", "member", key, "error", err)
		}
	}
	formats.TerraformBackend = terraformbackend.Settings{Keys: d.Keys}
	if d.UsageSampler != nil {
		registerCapacityMetrics(d.Meters, d.UsageSampler, &usage.Capacity{Root: d.DataDir})
	}
	m := &Module{
		meters: d.Meters, revocation: d.Revocation,
		store:                 d.Store,
		blobs:                 d.Blobs,
		keys:                  d.Keys,
		access:                d.Access,
		work:                  d.Work,
		gc:                    d.GC,
		log:                   log,
		prepareNIMModelUpload: d.PrepareNIMModelUpload,
		edgeRole:              d.EdgeRole,
		releases:              d.Releases,
		allowedPrivateOrigins: d.Settings.AllowedPrivateOrigins,
		api: artifactsapi.API{
			Lifetimes:    repos.NewRepositoryLifetimes(d.Store),
			Repositories: repos.NewRepositories(d.Store, d.Access.Keys, d.Access.Projects, d.RepositoryLifecycle),
			Layouts:      layout.Checker{},
			// The policy is read on every deletion, purge and schedule tick,
			// so the binding holds nothing a change could leave stale.
			StoragePolicies: gc.Policies{Store: d.Store},
		},
		formats:      formats,
		virtualCache: cache,
	}
	m.registerRemoteMetrics()
	// The share checks and the caller authority need each other, and
	// projectsource imports remote, so the root hands remote the share
	// checks as functions.
	shares := projectsource.Shares{Projects: d.Access.Projects, Store: d.Store}
	content := contentStore{Store: d.Store, projects: d.Access.Projects}
	m.authority = &remote.Authority{
		Access: d.Access, Store: d.Store,
		Narrow: shares.Narrow, CheckShare: shares.Check,
		StoreFault: upstream.StoreFault,
	}
	m.projects = projectsource.Source{
		Shares: shares, Caller: m.authority.SourceCaller, Handler: m.projectHandler.Load,
	}
	// The maxUniqueSnapshots cleanups wait for their timers, as 7.x's do.
	m.items = &item.Service{
		Store: d.Store, Blobs: d.Blobs, Formats: formats.For,
		Keys:             d.Access.Keys,
		ReindexAuthorize: reindexauth.New(d.Access.Authenticator, d.Access.Authorizer),
		Periodic: map[string]time.Duration{
			maven.KindSnapshots: d.Settings.MavenSnapshotCleanupInterval,
			nuget.KindSnapshots: d.Settings.NuGetSnapshotCleanupInterval,
		},
	}
	m.items.GuardAuthority = m.authority.Guard
	m.items.CacheOrigin = shares.Origin
	if d.Access.Projects != nil {
		m.items.ProjectIncarnation = d.Access.Projects.Incarnation
	}
	if d.EdgeRole {
		m.api.Repositories = repos.OnEdge(m.api.Repositories)
	}
	m.api.PackageIndex = pkgindex.NewReader(d.Store, formats.For, m.items)
	m.api.TransferSource = transfer.Source{
		Store: d.Store, Blobs: d.Blobs, Guard: m.authority.Guard, Current: m.currentTransferCaller,
	}
	m.api.ItemRemoval = removal.New(d.Store, m.items, removal.CurrentCaller(d.Access))
	m.api.ArchiveMover = item.NewArchiveMover(d.Store, m.items, d.ColdBlobs, d.Log)
	// An archive restore writes on a user's request, so its BEFORE_CREATE
	// workers run (HOOK-03): it has a service of its own that RegisterGate
	// gives the gate, while m.items, which makes the server's own writes,
	// never asks one.
	restores := *m.items
	m.restores = &restores
	m.api.ArchiveRestorer = item.NewArchiveRestorer(d.Store, m.restores, d.ColdBlobs, d.Access.Projects)
	m.api.ArchiveRestoreSource = item.NewArchiveRestoreSource(d.Store, d.Blobs, d.ColdBlobs)
	m.api.FederatedItems = federatedItems{store: d.Store, items: m.items}
	m.api.BundleItems = bundleItems{store: d.Store, items: m.items}
	m.api.ReleaseBundleRepositories = repos.NewReleaseBundleRepositories(d.Store, m.api.Repositories, d.Access.Projects)
	m.api.EvidenceFiles = evidenceFiles{store: content, items: m.items}
	m.api.LeadFiles = LeadFilesOver(content, d.Blobs, formats.For)
	queries := newBundleQueries(content, d.Access.Authorizer, d.Settings)
	m.api.BundleQueries = queries
	m.api.BundleSources = bundleSources{
		query: queries.query, store: content, blobs: d.Blobs, leads: m.api.LeadFiles, index: m.api.PackageIndex,
	}
	m.api.PropertyReader = propertyReader{store: d.Store}
	m.api.BuildDocuments = buildDocuments{store: d.Store}
	m.api.BuildSubjects = BuildSubjectsOver(d.Store, m.api.EvidenceFiles)
	// The services are read through the accessors on each call:
	// OpenRemoteSources opens them after this binding is made.
	pulls := pull.Runtime{
		Store: content, Remote: m.RemoteSources, Registry: m.RegistrySources,
		Guard: m.authority.Guard, Caller: m.authority.ContentCaller,
	}
	m.api.PullSource = pull.Public{Source: pull.Source{
		Content: m.items, InTx: m.store.InTx, Open: pulls.Open, Peer: m.openPullPeer, Read: pulls.Read,
	}}
	// Assigned only when present: a nil queue in the interface would be a
	// typed nil, which the item service would call instead of skipping.
	if d.Work != nil {
		m.items.Work = d.Work
	}
	return m, nil
}

// StoragePoliciesOf returns the StoragePolicies binding over st alone, for
// code that holds a store before any module exists, such as config apply and
// the bootstrap descriptor. It is the binding API().StoragePolicies holds.
func StoragePoliciesOf(st gc.PolicyStore) artifactsapi.StoragePolicies {
	return gc.Policies{Store: st}
}

// API returns the module's repository, layout, package-index, transfer-source and guarded-removal contracts,
// bound by New.
func (m *Module) API() artifactsapi.API { return m.api }

func (m *Module) currentTransferCaller(ctx context.Context) (accessapi.Decider, error) {
	_, decider, err := m.authority.ContentCaller(ctx)
	return decider, err //nolint:wrapcheck // the content caller names its own refusals
}

// VirtualCache is shared by protocol reads and member-write invalidation.
func (m *Module) VirtualCache() *virtual.Cache { return m.virtualCache }

// ReleaseBundles is Deps.Releases, which the router hands the AQL handler.
func (m *Module) ReleaseBundles() releasesapi.BundleReader { return m.releases }

// RegisterGate stores the before-action gate (HOOK-01) the download routes
// consult, and the write gates (HOOK-03) of archive restores ask;
// internal/app registers the workers module's once both modules exist.
// Nil, or no call, leaves every gated operation proceeding.
func (m *Module) RegisterGate(g artifactsapi.Gate) {
	m.gate = g
	if m.restores != nil {
		m.restores.Gate = g
	}
}

// Gate returns the registered gate, nil without one. app passes it to the
// item kit (itemkit.Deps.Gate).
func (m *Module) Gate() artifactsapi.Gate { return m.gate }

// RegisterProtector stores what says which files a live promotion of a
// release bundle v2 version holds, and sets it on the module's own item
// services: the one behind its ports (cleanup's removals, archive
// policies, the trash can) and the one of archive restores.
// internal/app registers the releases module's once both modules exist.
// Nil, or no call, protects nothing. The item services built for each
// request get it through the item kit (itemkit.Deps.Protector).
func (m *Module) RegisterProtector(p artifactsapi.ItemProtector) {
	m.protector = p
	if m.items != nil {
		m.items.Protector = p
	}
	if m.restores != nil {
		m.restores.Protector = p
	}
}

// Protector returns the registered protector, nil without one.
func (m *Module) Protector() artifactsapi.ItemProtector { return m.protector }

// RegisterAfterHook stores the after-action hook (HOOK-09) the download
// routes hand their outcomes to; internal/app registers the workers
// module's once both modules exist. Nil, or no call, stages nothing.
func (m *Module) RegisterAfterHook(h artifactsapi.AfterHook) { m.after = h }

// AfterHook returns the registered after-action hook, nil without one. app
// passes it to the item kit (itemkit.Deps.After).
func (m *Module) AfterHook() artifactsapi.AfterHook { return m.after }

// RegisterRemoteHooks stores the remote Workers (HOOK-10) that the remote
// policies run around their upstream exchanges; internal/app registers
// the workers module's once both modules exist, before OpenRemoteSources
// builds the policies. Nil, or no call, runs none.
func (m *Module) RegisterRemoteHooks(h artifactsapi.RemoteHooks) { m.remoteHooks = h }

// RemoteHooks returns the registered remote hooks, nil without them. app
// passes them to the item kit (itemkit.Deps.Remote), which hands the
// policies the downstream request they describe.
func (m *Module) RemoteHooks() artifactsapi.RemoteHooks { return m.remoteHooks }

// FormatSettings returns the formats' options that New built, which the
// server writes with and the Debian snapshot work takes.
func (m *Module) FormatSettings() ecosystem.Settings { return m.formats }

// GC returns the garbage collector from Deps, which the storage API runs on
// demand.
func (m *Module) GC() *gc.Collector { return m.gc }

// RemoteHTTP returns the remote repositories' connection pool, through
// which the router drops a deleted repository's connections. It is never
// nil: the pool is a field of the Module, which Close closes.
func (m *Module) RemoteHTTP() interface{ Remove(key string) } { return &m.remoteHTTP }

// RemoteSources returns the remote read service that OpenRemoteSources
// opened, which the generic and Maven-family routes read remote content
// through; nil before it.
func (m *Module) RemoteSources() *source.Service { return m.remoteSources }

// RegistrySources returns the authenticated remote read service of Docker,
// OCI and OCI Helm that OpenRemoteSources opened; nil before it.
func (m *Module) RegistrySources() *source.Service { return m.registrySources }

// RemoteStatus answers Smart Remote's administrator-only diagnostics for
// the path of the repository key, from the runtime that OpenRemoteSources
// started; it must not be called before then.
func (m *Module) RemoteStatus(ctx context.Context, key, path string) (smart.SmartStatus, error) {
	//nolint:wrapcheck // the diagnostics handler maps Smart Remote's own errors
	return m.smartRemote.Status(ctx, key, path)
}

// MavenEager returns the Maven eager-companion queue that OpenRemoteSources
// started, nil before it. Close stops it with the other remote runtimes.
func (m *Module) MavenEager() *maven.MavenEager { return m.mavenEager }

// RegisterWork registers the item service's derived work kinds and its cache
// maintenance with the work queue. app calls it once the queue is open and
// before the queue runs, because a kind with no handler waits (decision
// 0033); the cache maintenance writes its schedule, so it cannot run in New.
// It also creates the garbage collector's Quartz schedule at Artifactory's
// default when no descriptor has set one; an existing schedule is kept, so
// a restart adds none. It registers the Terraform backend's decryption and
// encryption (terraformbackend.KindDecrypt and KindEncrypt) too. The errors
// are the item service's, the
// state service's and the collector's, unwrapped.
func (m *Module) RegisterWork(ctx context.Context) error {
	if err := m.items.RegisterWork(m.work); err != nil {
		return err //nolint:wrapcheck // the item service names its own errors
	}
	if err := m.items.RegisterCacheMaintenance(ctx, m.work); err != nil {
		return err //nolint:wrapcheck // as above
	}
	states := &terraformstate.Service{Items: m.items, Keys: m.keys, Log: m.log}
	if err := states.RegisterWork(m.work); err != nil {
		return err //nolint:wrapcheck // the state service names its own errors
	}
	return gc.Policies{Store: m.store}.EnsureSchedule(ctx, time.Now()) //nolint:wrapcheck // the collector names its own errors
}

// ScheduleHandlers binds the garbage collector to its Quartz schedule
// (gc.ScheduleKind): each fire of gcConfig.cronExp runs one pass under the
// storage-gc lease, logged with logGC. app merges it with the other
// modules' handlers before the shared scheduler runs.
func (m *Module) ScheduleHandlers() map[string]schedule.Handler {
	return map[string]schedule.Handler{gc.ScheduleKind: m.gc.Scheduled(m.store, logGC(m.log))}
}

// Close stops the Maven eager-companion queue and both Smart Remote runtimes,
// then closes the remote and registry connection pools, in that order. It
// returns once their workers have settled; queued jobs stay in the work
// queue for the next start. A nil Module, or one whose OpenRemoteSources did
// not run, closes as a no-op.
func (m *Module) Close() {
	if m == nil {
		return
	}
	m.mavenEager.Close()
	m.smartRemote.Close()
	m.smartRegistry.Close()
	m.remoteHTTP.Close()
	m.registryHTTP.Close()
}

// logGC logs each scheduled garbage collection pass: one that reclaimed
// something at Info, a failed one at Warn, and idle or skipped ones at Debug.
func logGC(log *slog.Logger) func(gc.Report, error) {
	return func(r gc.Report, err error) {
		switch {
		case err != nil:
			log.Warn("garbage collection failed", "error", err)
		case r.Skipped:
			log.Debug("garbage collection skipped: another instance holds the lease")
		case r.TrashPurged+r.UploadsReaped+r.BlobsDeleted+r.OrphansDeleted == 0 &&
			r.TokensExpired == 0:
			log.Debug("garbage collection: nothing to do")
		default:
			log.Info("garbage collection",
				"trash_purged", r.TrashPurged, "uploads_reaped", r.UploadsReaped,
				"blobs_deleted", r.BlobsDeleted, "orphans_deleted", r.OrphansDeleted,
				"bytes_freed", r.BytesFreed, "kept", r.Kept, "tokens_expired", r.TokensExpired)
		}
	}
}

// OpenRemoteSources shares the module's transport pool and ingestion service.
// Protocol adapters remain opt-in; generic and Maven-family routes install this.
// It reads the remote policy key, persisting one on the first start without a
// master key, and starts the Maven eager-companion queue and both Smart Remote
// runtimes, which Close stops. app calls it after RegisterWork and before the
// work queue runs.
func (m *Module) OpenRemoteSources(ctx context.Context) error {
	key, err := m.remotePolicyKey(ctx)
	if err != nil {
		return err
	}
	accessAPI := m.access
	resolver, err := upstream.NewResolver(m.store, m.keys, upstream.ResolverOptions{
		Revocation:  m.revocation,
		RevisionKey: key, AllowedPrivateOrigins: m.allowedPrivateOrigins,
		Certificates: accessAPI.Keys, ProjectSource: m.projects.Transport,
	})
	if err != nil {
		return fmt.Errorf("remote resolver: %w", err)
	}
	resolve := func(ctx context.Context, c repo.Config) (model.SourceIdentity, error) {
		return m.authority.Identity(ctx, c, false)
	}
	revalidate := func(ctx context.Context, q source.Request, permit source.Permit) error {
		return m.authority.Revalidate(ctx, q, permit, false, false)
	}
	registryRevalidate := func(ctx context.Context, q source.Request, permit source.Permit) error {
		return m.authority.Revalidate(ctx, q, permit, true, false)
	}
	checkCurrent := func(registry bool) func(context.Context, remote.Store, source.Request, source.Permit, string) error {
		return m.authority.CheckCurrent(resolver.Options, registry)
	}
	policy := &remote.Policy{
		Recorder:     m.remoteHTTP.Recorder,
		Store:        m.store,
		Blobs:        m.blobs,
		Items:        m.items,
		Pool:         &m.remoteHTTP,
		Options:      resolver.Options,
		Key:          key,
		CheckCurrent: checkCurrent(false),
		GitFetch:     cocoapods.FetchCocoaPodsGit,
		MetadataChanged: func(ctx context.Context, c repo.Config, path string) {
			if c.PackageType == repo.Helm && path == helm.IndexPath {
				m.formats.Helm.IndexChanged(context.WithoutCancel(ctx), c.Key)
			}
		},
		ProjectResponse: nuget.ProjectEmptyFeed,
		EdgeRole:        m.edgeRole,
		Hooks:           m.remoteHooks,
		Log:             m.log,
	}
	registryPolicy := &remote.Policy{
		Recorder: m.registryHTTP.Recorder,
		Store:    m.store, Blobs: m.blobs, Items: m.items,
		Options: resolver.Options, CheckCurrent: checkCurrent(true), Key: key,
		GitFetch: cocoapods.FetchCocoaPodsGit, ProjectResponse: nuget.ProjectEmptyFeed,
		EdgeRole: m.edgeRole, Hooks: m.remoteHooks, Log: m.log,
	}
	policy.GuardAuthority = m.authority.Guard
	registryPolicy.GuardAuthority = m.authority.Guard
	content := &docker.RegistryContent{
		Policy: registryPolicy,
		Registries: &upstream.RegistryClients{
			Pool:    &m.registryHTTP,
			Options: resolver.RegistryOptions,
		},
	}
	content.Install()
	m.registryPath = docker.ParseRegistryPath
	m.registrySources = &source.Service{
		Resolve:    resolve,
		Revalidate: registryRevalidate,
		Project:    m.projects.Read,
		HTTP:       content,
		Cache:      content,
	}
	mavenBackend := &maven.MavenBackend{Policy: policy}
	policy.PrepareUpload = func(
		ctx context.Context, q source.Request, permit source.Permit,
		opts remote.Options, upload *item.CacheUpload,
	) error {
		if q.Repo.PackageType == repo.NIMModel {
			m.prepareNIMModelUpload(q, upload)
			return nil
		}
		return mavenBackend.PrepareUpload(ctx, q, permit, opts, upload)
	}
	service := &source.Service{
		Resolve:    resolve,
		Revalidate: revalidate,
		Project:    m.projects.Read,
		HTTP:       mavenBackend,
		Cache:      mavenBackend,
	}
	m.mavenEager, err = maven.NewMavenEager(
		ctx,
		service,
		policy,
		accessAPI.Authenticator,
		accessAPI.Authorizer,
		m.log,
	)
	if err != nil {
		return fmt.Errorf("remote maven companions: %w", err)
	}
	mavenBackend.Eager = m.mavenEager.Queue
	// The two Smart Remote work kinds below name the jobs already queued in
	// the store: renamed, those jobs would find no handler and wait forever
	// (decision 0033), so they stay byte for byte.
	m.smartRemote, err = smart.NewSmart(
		ctx,
		policy,
		&m.remoteHTTP,
		accessAPI.Authenticator,
		accessAPI.Authorizer,
		"remote.smart",
		m.registryPath,
		m.log,
	)
	if err != nil {
		return fmt.Errorf("remote smart runtime: %w", err)
	}
	m.smartRegistry, err = smart.NewSmart(
		ctx,
		registryPolicy,
		&m.remoteHTTP,
		accessAPI.Authenticator,
		accessAPI.Authorizer,
		"remote.smart.registry",
		m.registryPath,
		m.log,
	)
	if err != nil {
		return fmt.Errorf("remote smart runtime: %w", err)
	}
	m.remoteSources = service
	return nil
}

// remotePolicyKey is the key the remote cache identities derive from, read
// or minted by the remote core over the module's keyring and store.
func (m *Module) remotePolicyKey(ctx context.Context) ([]byte, error) {
	return remote.PolicyKey(ctx, m.keys, m.store) //nolint:wrapcheck // the remote core names its own errors
}

// CleanupExclusions serializes hosted responses and coordinated cleanup through
// the metadata store shared by every serving process.
func (m *Module) CleanupExclusions() artifactsapi.CleanupExclusions {
	if store, ok := m.store.(interface {
		CleanupExclusions() artifactsapi.CleanupExclusions
	}); ok {
		return store.CleanupExclusions()
	}
	return nil
}

// EnsureEdgeUploads creates artifactory-edge-uploads on an edge when no
// repository has its key, and logs each remote repository that is not a
// Smart Remote, which stays defined and is refused at use (repos
// .EnsureEdgeUploads, repos.ReportEdge). app calls it at start, before the
// bootstrap descriptor saves any repository configuration and before the
// work queue runs; the module need not be built yet. A failed read or
// create of the store is the only error: configuration an edge may not
// hold never stops the start (decision 0023, "Edge role").
func EnsureEdgeUploads(ctx context.Context, st interface{ Repos() port.RepoStore }, log *slog.Logger) error {
	if err := repos.EnsureEdgeUploads(ctx, st.Repos(), log); err != nil {
		return err //nolint:wrapcheck // names the repository
	}
	return repos.ReportEdge(ctx, st.Repos(), log) //nolint:wrapcheck // names what it lists
}

// Meters returns the provider shared by the module’s metric instruments.
func (m *Module) Meters() metric.MeterProvider { return m.meters }
