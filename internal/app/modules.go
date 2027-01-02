package app

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"time"

	"go.opentelemetry.io/otel/metric"

	"github.com/weaveplatform/artifactweave/internal/access"
	nativeloginhttp "github.com/weaveplatform/artifactweave/internal/access/adapters/http/login"
	accesshttpsso "github.com/weaveplatform/artifactweave/internal/access/adapters/httpsso"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/artifacts"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/gc"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/pkgindex"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/repos"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/search"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/usage"
	nimmodelhttp "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/nimmodel/http"
	"github.com/weaveplatform/artifactweave/internal/configuration"
	"github.com/weaveplatform/artifactweave/internal/evidence"
	"github.com/weaveplatform/artifactweave/internal/federation"
	"github.com/weaveplatform/artifactweave/internal/federation/adapters/pushhttp"
	"github.com/weaveplatform/artifactweave/internal/notifications"
	"github.com/weaveplatform/artifactweave/internal/operations"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	"github.com/weaveplatform/artifactweave/internal/platform/events"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/logging"
	"github.com/weaveplatform/artifactweave/internal/platform/observe"
	"github.com/weaveplatform/artifactweave/internal/platform/outbound"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/releases"
	"github.com/weaveplatform/artifactweave/internal/retention"
	"github.com/weaveplatform/artifactweave/internal/workers"
	"github.com/weaveplatform/artifactweave/internal/workers/adapters/sandbox"
	workersapi "github.com/weaveplatform/artifactweave/internal/workers/api"
)

// modules are the modules app builds, which the runtime holds for serve and
// close.
type modules struct {
	operations    *operations.Module
	access        *access.Module
	artifacts     *artifacts.Module
	configuration *configuration.Module
	retention     *retention.Module
	federation    *federation.Module
	releases      *releases.Module
	events        *events.Bus
	notifications *notifications.Module
	workers       *workers.Module
	evidence      *evidence.Module
	// sandbox is the workers module's worker-host pool, which starts no
	// helper until workers are in use; closeSandbox stops it.
	sandbox *sandbox.Pool
}

// closeSandbox kills and reaps every worker-host helper, after letting
// in-flight executions finish until ctx ends. A runtime that failed before
// its modules were built has no pool.
func (m modules) closeSandbox(ctx context.Context) error {
	if m.sandbox == nil {
		return nil
	}
	if err := m.sandbox.Close(ctx); err != nil {
		return fmt.Errorf("workers sandbox: %w", err)
	}
	return nil
}

// startWorkers registers the workers history prune as periodic work,
// tells the worker-host pool whether an enabled worker is stored (the
// helpers start now only then, and from then on follow the saves and
// deletes) and reconciles the scheduled workers' schedules, before the
// platform scheduler dispatches.
func (m modules) startWorkers(ctx context.Context) func(*work.Queue) error {
	return func(q *work.Queue) error {
		if err := m.workers.RegisterWork(ctx, q); err != nil {
			return fmt.Errorf("workers: %w", err)
		}
		if err := m.workers.Activate(ctx); err != nil {
			return fmt.Errorf("workers: %w", err)
		}
		return m.workers.ReconcileSchedules(ctx) //nolint:wrapcheck // names the workers module
	}
}

// poolOptions maps the workers.* limits onto the worker-host pool's
// options.
func poolOptions(l workersapi.Limits, log *slog.Logger) sandbox.PoolOptions {
	return sandbox.PoolOptions{
		Hosts: l.Hosts, QueueTimeout: l.QueueTimeout, Timeout: l.Timeout, CallTimeout: l.CallTimeout,
		MemoryLimit: l.MemoryLimit, CPULimit: l.CPULimit, PayloadLimit: l.PayloadLimit,
		RecycleAfter: l.HostRecycleAfter, Log: log,
	}
}

// moduleStore is the metadata store the modules are built over: the store
// type each module's constructor declares.
type moduleStore interface {
	CleanupExclusions() artifactsapi.CleanupExclusions
	access.Store
	artifacts.Store
	configuration.Store
	notifications.Store
	work.Store
	retention.Store
	federation.Store
	releases.Store
	workers.Store
	evidence.Store
}

// moduleDeps is what OpenRuntime opens before the modules and buildModules
// builds them over.
type moduleDeps struct {
	revocation *revocation.Set
	// evidenceTrust holds the Sigstore trust roots of
	// evidence.trusted_root_file, nil when the key is unset, and the signer
	// rules of evidence.trusted_signers.
	evidenceTrust evidenceTrust
	meters        metric.MeterProvider
	telemetry     *observe.Telemetry
	store         moduleStore
	// keys is the master key's keyring, nil without a master key.
	keys *crypt.Keyring
	// instanceID is the instance's jfrt@<uuid> identity, which openTokens
	// established before the modules are built.
	instanceID string
	// auth and tokens are the authenticator and the token service that the
	// access module binds. Opening them reads the store and crypto/rand, so
	// OpenRuntime opens them at their places in the start-up order, before
	// the blob tiers.
	auth   *authn.Authenticator
	tokens *token.Service
	// external publishes external identity providers' sign-ins; nil
	// leaves the access module's API().External nil.
	external accessapi.ExternalIdentities
	// signIn lists the browser sign-in providers whose SSO sessions the
	// access module revalidates and signs out (signIn.providers).
	signIn      nativeloginhttp.Source
	blobs       blob.Store
	coldBlobs   blob.Store
	namespaceID func(context.Context) (string, error)
	work        *work.Queue
	// transport is the distribution transport the releases module appends
	// an edge's status entries through, bound once federation's streams
	// open; nil leaves the module without one.
	transport *boundTransport
	// events is the shared local bus. Consumers register during module
	// assembly; OpenRuntime registers durable cursors before starting Work.
	events *events.Bus
	// gc is the garbage collector over app's multipart and registry upload
	// services, whose loop the artifacts module runs.
	gc      *gc.Collector
	log     *slog.Logger
	logging *logging.Control
	// stuckAfter is RuntimeOptions.DistributionStuckAfter, zero in
	// production.
	stuckAfter time.Duration
	// bundleUpdateWait is RuntimeOptions.BundleUpdateWait, zero in
	// production.
	bundleUpdateWait time.Duration
	// scheduleClock is RuntimeOptions.ScheduleClock, nil in production.
	scheduleClock func() time.Time

	usageSampler *usage.Sampler

	// httpSSO is the trusted-proxy middleware a committed HTTP SSO
	// settings change invalidates, and httpSSOTrusted counts the trusted
	// proxies enabling HTTP SSO needs.
	httpSSO        *accesshttpsso.Trust
	httpSSOTrusted func() int
}

// buildModules builds the access, federation, artifacts, configuration,
// notifications, retention, releases, workers and evidence modules over d
// with cfg's settings, in that order, each over the APIs of the ones before it. The constructors do no I/O, so building them once the work
// queue is open moves none of OpenRuntime's I/O; a constructor's refusal is
// returned wrapped with its module's name.
func buildModules(ctx context.Context, cfg config.Config, d moduleDeps) (modules, error) {
	if d.logging == nil {
		d.logging = logging.New(d.log)
	}
	accessRepositories := &lateRepositories{}
	acc, err := access.New(access.Deps{
		Store: d.store, Authenticator: d.auth, Tokens: d.tokens, External: d.external,
		SSOProviders:          nativeloginhttp.Registered{Source: d.signIn, Log: d.logging.Logger("artifactweave.access")},
		HTTPSSOTrustedProxies: d.httpSSOTrusted, HTTPSSOChanged: d.httpSSO.Invalidate,
		NativeRepository:    nativeRepository(d.store),
		ProjectRepositories: repos.NewProjectRepositoryReader(d.store),
		Repositories:        accessRepositories,
		Settings:            cfg.Access(),
		Log:                 d.logging.Logger("artifactweave.access"),
	})
	if err != nil {
		return modules{}, fmt.Errorf("access: %w", err)
	}
	accessAPI := acc.API()
	// The federation and artifacts modules are built before the releases
	// module, whose ports are theirs, so its repository lifecycle is bound
	// once it exists.
	releasesLifecycle := &lateRepositoryLifecycle{}
	// As projectRepositories binds them in the router, without federation's
	// own lifecycle.
	projectBindings := repos.NewRepositories(d.store, accessAPI.Keys, accessAPI.Projects, releasesLifecycle)
	accessRepositories.Repositories = projectBindings
	fed, err := federation.New(federation.Deps{
		UserQueryLimit:    cfg.Search.UserQueryLimit,
		Lifetimes:         repos.NewRepositoryLifetimes(d.store),
		CleanupMetadata:   pkgindex.NewCleanupMetadata(d.store, accessAPI.Projects.Guard),
		CleanupExclusions: d.store.CleanupExclusions,
		Store:             d.store, Access: accessAPI, Ownership: repos.NewProjectRepositoryLookup(d.store),
		// A configuration received from a member may give a storing
		// repository another project, which its release bundles follow.
		// federation's own lifecycle stays out: these writes already do its
		// work.
		Repositories: projectBindings,
		BaseURL:      cfg.BaseURL,
		Distribution: cfg.DistributionSite(),
	})
	if err != nil {
		return modules{}, fmt.Errorf("federation: %w", err)
	}
	art, err := artifacts.New(artifacts.Deps{
		Revocation: d.revocation,
		Meters:     d.meters,
		Store:      d.store, Blobs: d.blobs, ColdBlobs: d.coldBlobs, Keys: d.keys, Access: accessAPI,
		RepositoryLifecycle: repositoryLifecycles{
			fed.RepositoryLifecycle(), configuration.RepositoryLifecycle(d.store), releasesLifecycle,
		},
		Work: d.work, GC: d.gc, Settings: cfg.Artifacts(), Log: d.logging.Logger("artifactweave.artifacts"),
		UsageSampler: d.usageSampler, DataDir: cfg.DataDir,
		// The artifacts module root may not import an ecosystem's http
		// package, where NIM's upload preparation lives; app may.
		PrepareNIMModelUpload: nimmodelhttp.PrepareUpload,
		EdgeRole:              cfg.Distribution.EdgeRole,
		// The releases module is built after this one, so the AQL release
		// domains read its store through the store-only reader.
		Releases: releases.BundlesOf(d.store),
	})
	if err != nil {
		return modules{}, fmt.Errorf("artifacts: %w", err)
	}
	artifactsAPI := art.API()
	conf, err := configuration.New(configuration.Deps{
		Store:           d.store,
		Repositories:    artifactsAPI.Repositories,
		Layouts:         artifactsAPI.Layouts,
		StoragePolicies: artifactsAPI.StoragePolicies,
		Access:          accessAPI,
		Settings:        cfg.Configuration(),
		Log:             d.logging.Logger("artifactweave.configuration"),
		Logging:         d.logging,
	})
	if err != nil {
		return modules{}, fmt.Errorf("configuration: %w", err)
	}
	notifyDeps := notifications.Deps{
		Store: d.store, Access: accessAPI, Repositories: artifactsAPI.Repositories, ServiceURL: cfg.BaseURL,
		InstanceID: d.instanceID, Instance: d.store, Delivery: notifications.Delivery(cfg.Webhooks),
		Revocation: d.revocation, Proxies: webhookProxies(d.store), Log: d.logging.Logger("artifactweave.notifications"),
	}
	if d.work != nil {
		// Only with the runtime's queue: the queue table is the store's.
		notifyDeps.Work = d.store
	}
	notify, err := notifications.New(notifyDeps)
	if err != nil {
		return modules{}, fmt.Errorf("notifications: %w", err)
	}
	ret, err := retention.New(
		retention.Deps{
			Store:            d.store,
			Access:           accessAPI,
			Repositories:     repos.NewProjectRepositoryLookup(d.store),
			PackageIndex:     artifactsAPI.PackageIndex,
			ArchiveItems:     search.ArchiveItemReader(d.store),
			ArchivedPackages: search.ArchivedPackageSearcher(d.store, time.Now),
			Federation:       fed.Cleanup(),
			ItemRemoval:      artifactsAPI.ItemRemoval,
			ArchiveMover:     artifactsAPI.ArchiveMover,
			ArchiveRestorer:  artifactsAPI.ArchiveRestorer,
			ColdBlobs:        d.coldBlobs,
			NamespaceID:      d.namespaceID,
		},
	)
	if err != nil {
		return modules{}, fmt.Errorf("retention: %w", err)
	}
	evd, err := evidence.New(evidence.Deps{
		Store: d.store, Access: accessAPI,
		Repositories: evidenceRepositories(d.store, accessAPI),
		Files:        artifactsAPI.EvidenceFiles, Packages: artifactsAPI.PackageIndex, EdgeRole: cfg.Distribution.EdgeRole,
		Leads: artifactsAPI.LeadFiles, Builds: artifactsAPI.BuildSubjects,
		TrustRoots: d.evidenceTrust.roots, TrustedSigners: d.evidenceTrust.signers,
		Log: d.logging.Logger("artifactweave.evidence"), Work: d.work,
	})
	if err != nil {
		return modules{}, fmt.Errorf("evidence: %w", err)
	}
	relDeps := releases.Deps{
		Meters: d.meters, Telemetry: d.telemetry,
		Store: d.store, Access: accessAPI, BundleQueries: artifactsAPI.BundleQueries,
		BundleItems: artifactsAPI.BundleItems, InstanceID: d.instanceID,
		BundleRepositories: artifactsAPI.ReleaseBundleRepositories,
		BundleSources:      artifactsAPI.BundleSources,
		BundleKeys:         accessAPI.BundleSigningKeys, TrustedKeys: accessAPI.TrustedKeys,
		DistributionPeers: fed.DistributionPeers(), TrustedKeyPush: fed.TrustedKeyPush(),
		Repositories: artifactsAPI.Repositories, Work: d.work, StuckAfter: d.stuckAfter,
		UpdateWait:      d.bundleUpdateWait,
		StoragePolicies: artifactsAPI.StoragePolicies,
		Recorder:        evd.API().Recorder, BaseURL: conf.API().WebServer.BaseURL,
		Blobs: d.blobs, ExportDir: cfg.DistributionExportDir(), ImportDir: cfg.DistributionImportDir(),
		Log: d.logging.Logger("artifactweave.releases"),
	}
	if d.transport != nil {
		// Only when set: a nil *boundTransport in the interface would pass
		// the module's nil test and fail every status entry.
		relDeps.Transport = d.transport
	}
	rel, err := releases.New(ctx, relDeps)
	if err != nil {
		return modules{}, fmt.Errorf("releases: %w", err)
	}
	releasesLifecycle.to = rel.RepositoryLifecycle()
	// Evidence is the releases module's dependency above, and it finds the
	// versions evidence can be about through this.
	evd.RegisterBundleVersions(rel.BundleVersions())
	limits := cfg.WorkerLimits()
	workersLog := d.logging.Logger("artifactweave.workers")
	// NewPool does no I/O and starts no helper, so building it here keeps
	// buildModules free of I/O.
	pool := sandbox.NewPool(poolOptions(limits, workersLog))
	wrk, err := workers.New(workers.Deps{
		Revocation: d.revocation,
		Meters:     d.meters,
		Store:      d.store, Compiler: sandbox.NewTranspiler(limits.SourceLimit), Authorizer: accessAPI.Authorizer,
		Projects: accessAPI.Projects, Limits: limits, Sandbox: pool, Log: workersLog,
		Tokens: accessAPI.Tokens, Identity: accessAPI.Identity, BaseURL: cfg.BaseURL, Now: d.scheduleClock,
		Work: d.work, Repositories: artifactsAPI.Repositories, Properties: artifactsAPI.PropertyReader,
		Builds: artifactsAPI.BuildDocuments,
	})
	if err != nil {
		return modules{}, fmt.Errorf("workers: %w", err)
	}
	// Before OpenRuntime's events.RegisterWork, which freezes the
	// subscriptions: a later Subscribe is refused.
	if d.events != nil {
		if err := wrk.Subscribe(d.events); err != nil {
			return modules{}, err //nolint:wrapcheck // names the workers module
		}
		if err := notify.Subscribe(d.events); err != nil {
			return modules{}, err //nolint:wrapcheck // names the notifications module
		}
		if err := evd.Subscribe(d.events); err != nil {
			return modules{}, err //nolint:wrapcheck // names the evidence module
		}
	}
	// The gate is artifacts' contract and workers' implementation, so it is
	// registered here, where both modules exist (decision 0044).
	art.RegisterGate(wrk.Gates())
	// Likewise the protection of promoted files: artifacts' contract, the
	// releases module's answer. Set only when there is one, so that the
	// item services keep a nil interface otherwise.
	if p := rel.Protector(); p != nil {
		art.RegisterProtector(p)
	}
	// And the after-download hook (HOOK-09): artifacts' contract, workers'
	// implementation.
	art.RegisterAfterHook(wrk.AfterHook())
	// And the remote hooks (HOOK-10), before OpenRemoteSources builds the
	// remote policies that run them.
	art.RegisterRemoteHooks(wrk.RemoteHooks())
	// Likewise the token gate (HOOK-08): access's contract, workers'
	// implementation.
	acc.RegisterTokenGate(wrk.TokenGate())
	ops := operations.New(operations.Deps{
		Telemetry: d.telemetry, Authorizer: accessAPI.Authorizer, Log: d.logging.Logger("artifactweave.operations"),
	})
	return modules{
		operations: ops,
		access:     acc, artifacts: art, configuration: conf, retention: ret, federation: fed, releases: rel,
		events: d.events, notifications: notify, workers: wrk, evidence: evd, sandbox: pool,
	}, nil
}

// tokenKeyBits is the access-token RSA key size OpenRuntime uses when its
// options set none; zero means the production size. Tests set a small one
// so every runtime they open stays cheap.
var tokenKeyBits int

// openTokens creates the instance identity when missing and the token
// service over it, which creates the first signing key of keyBits bits.
func openTokens(ctx context.Context, st token.Store, keyBits int) (*token.Service, error) {
	if err := instance.EnsureInstance(ctx, st); err != nil {
		return nil, err //nolint:wrapcheck // EnsureInstance's errors start "instance identity:"
	}
	tokens, err := token.New(ctx, st, token.Options{KeyBits: keyBits})
	if err != nil {
		return nil, fmt.Errorf("access tokens: %w", err)
	}
	return tokens, nil
}

// webhookProxies resolves a webhook handler's named proxy from the proxies
// the remotes and replication use (configdoc.ConfigProxy).
func webhookProxies(st interface{ Configs() configdoc.ConfigStore }) func(context.Context, string) (*url.URL, *outbound.NTLMProxy, error) {
	return func(ctx context.Context, key string) (*url.URL, *outbound.NTLMProxy, error) {
		return pushhttp.NamedProxy(ctx, st.Configs(), key) //nolint:wrapcheck // delivery records a safe class only
	}
}
