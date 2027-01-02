package app

import (
	"context"
	"crypto/x509"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access"
	accesscrowd "github.com/weaveplatform/artifactweave/internal/access/adapters/crowd"
	nativeloginhttp "github.com/weaveplatform/artifactweave/internal/access/adapters/http/login"
	accesshttpsso "github.com/weaveplatform/artifactweave/internal/access/adapters/httpsso"
	accessldap "github.com/weaveplatform/artifactweave/internal/access/adapters/ldap"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/crowd"
	"github.com/weaveplatform/artifactweave/internal/access/core/federated"
	"github.com/weaveplatform/artifactweave/internal/access/core/ldap"
	"github.com/weaveplatform/artifactweave/internal/access/core/login"
	"github.com/weaveplatform/artifactweave/internal/access/core/project"
	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/artifacts"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/gc"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/multipart"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/registry"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/usage"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	debianhttp "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/debian/http"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/terraformbackend"
	"github.com/weaveplatform/artifactweave/internal/configuration/core/quota"
	"github.com/weaveplatform/artifactweave/internal/federation"
	"github.com/weaveplatform/artifactweave/internal/federation/core/pairing"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/mirror"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/session"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/logging"
	"github.com/weaveplatform/artifactweave/internal/platform/mail"
	"github.com/weaveplatform/artifactweave/internal/platform/observe"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
	pgdrv "github.com/weaveplatform/artifactweave/internal/platform/sql/postgres"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/platform/xzfile"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
)

// artifactMetricsScope is the instrumentation scope the artifacts module's own
// collectors register under. The runtime and database collectors share it, so
// changing it here alone would split one scope into two.
const artifactMetricsScope = "github.com/weaveplatform/artifactweave/internal/artifacts"

// repairEvery is how often a mirror's repair loop runs a pass; a variable
// so tests need not wait a minute for one.
var repairEvery = mirror.DefaultRepairInterval

// quotaCheckEvery is how often the global storage quota measures the blob
// volume without a write, to raise the limit warning a refused write cannot
// record and to rearm thresholds the volume fell back below; a variable so
// tests need not wait a minute for one.
var quotaCheckEvery = time.Minute

// registerDebianSnapshotWork registers the Debian snapshot handler with the
// work queue. It is a variable so tests can see the kit it is given.
var registerDebianSnapshotWork = debianhttp.RegisterDebianSnapshotWork

// Runtime is what serve holds open: the metadata store, the blob tiers, the
// work queue, the modules, and the background loops (mirror repair, GC and
// the work queue's workers). OpenRuntime opens it and Close releases it.
// Test support reads its exported fields to build a router over the stores
// and modules serve would use.
type Runtime struct {
	Revocation *revocation.Set
	// Telemetry collects the queue and module instruments for this runtime.
	Telemetry *observe.Telemetry
	// Keys is the master key's keyring, nil without a master key.
	Keys *crypt.Keyring
	// Logging owns this runtime's named loggers.
	Logging *logging.Control
	// Store is the metadata store, with its pending migrations applied.
	Store *appsql.Store
	// Auth authenticates requests against Store's users and Tokens.
	Auth *authn.Authenticator
	// Tokens issues and verifies access tokens.
	Tokens *token.Service
	// External publishes the external identity providers' sign-ins through
	// Auth; SignIn lists the approval page's browser sign-in providers per
	// request and SignInAdapters serve their callbacks. serve hands all
	// three to the router, and test support may build one over them.
	External       accessapi.ExternalIdentities
	SignIn         nativeloginhttp.Source
	SignInAdapters []nativeloginhttp.Adapter
	// LDAP is the directory client Auth's LDAP logins and the connection
	// test ask.
	LDAP ldap.Directory
	// HTTPSSO is the trusted-proxy boundary of HTTP SSO login, which the
	// router mounts and the access module invalidates after a settings
	// write (HSSO-02).
	HTTPSSO *accesshttpsso.Trust
	// crowd is the approval page's Crowd cookie sign-in, also listed in
	// SignIn and SignInAdapters; tests reach its settings and client here.
	crowd *accesscrowd.SignIn
	// Artifacts is the artifacts module, whose remote sources, remote
	// HTTP pool and registry sources serve hands the server.
	Artifacts *artifacts.Module
	// Federation owns configuration and the initialized bounded single-push driver.
	Federation *federation.Module
	// PeerRemote is the signed peer client pairing calls other instances
	// through; the router takes it as RouterConfig.PeerRemote.
	PeerRemote pairing.Remote
	// modules are the access, artifacts and configuration modules over
	// Store, Auth and Tokens; the server is given their APIs and the
	// artifacts module's remote sources beside them.
	modules    modules
	closeStore func() error
	// Blobs is the hot tier's blob store; coldBlobs is the cold tier's,
	// nil when cold_blob configures none.
	Blobs     blob.Store
	coldBlobs blob.Store
	location  usage.Location
	multipart *multipart.Service
	// Work runs derived work after the changes that need it (decision 0033).
	Work      *work.Queue
	scheduler *schedule.Service
	mirrors   []*mirror.Store
	admin     *mirrorAdmin
	stopLoops context.CancelFunc
	loops     sync.WaitGroup

	usageSampler *usage.Sampler
	gcOnPass     func(gc.Report, time.Duration, error)
}

// RuntimeOptions tune what OpenRuntime builds; the zero value is
// production. A zero field keeps the package default, which is
// production's everywhere but app's own tests (hash_test.go).
type RuntimeOptions struct {
	// PasswordHash is the Argon2id cost of the seeded admin password and
	// of the passwords the authenticator hashes. A lower cost than
	// production's is safe in tests: verification reads the cost from
	// each stored hash, so every password still checks, only sooner.
	PasswordHash authn.HashParams
	// TokenKeyBits is the RSA size of the access-token signing key the
	// first start creates.
	TokenKeyBits int
	// LDAPRootCAs verifies ldaps:// directories; nil is production's system
	// trust, which SSL_CERT_FILE and SSL_CERT_DIR extend on Linux. Tests
	// trust their directory container's own CA here.
	LDAPRootCAs *x509.CertPool
	// CrowdRootCAs verifies an https Crowd server_url; nil is the system
	// trust. Tests trust the Crowd model's own CA here.
	CrowdRootCAs *x509.CertPool
	// CrowdTimeout bounds each Crowd call; zero is the client's 10 s.
	CrowdTimeout time.Duration
	// CrowdNow is the Crowd cookie sign-in's revalidation clock; nil is
	// time.Now. A test that moves RouterConfig.NativeLoginNow sets both to
	// one clock, since the session service stamps LastValidated with its
	// own and the Crowd provider measures the interval from it.
	CrowdNow          func() time.Time
	crlReloadInterval time.Duration
	// PeerRootCAs verifies outbound peer HTTPS. A nil pool uses the system roots.
	PeerRootCAs *x509.CertPool
	// OAuthRootCAs verifies the OAuth sign-in providers' HTTPS (token,
	// userinfo, discovery, keys); nil is the system trust. Tests trust
	// their issuers' and models' own CAs here.
	OAuthRootCAs *x509.CertPool
	// FederationStreamClock lets a test instance advance its stream clock
	// independently of signed transport. Nil uses the engine's wall clock.
	FederationStreamClock func() time.Time
	// DistributionTransport, when set, wraps the distribution transport
	// the releases module sends through: a test instance's seam, so a
	// scenario can change what a source appends (QUA-01's altered
	// manifest) or drive the transport itself. Production passes none.
	DistributionTransport func(releasesapi.DistributionTransport) releasesapi.DistributionTransport
	// DistributionSink, when set, records the status entries edges return
	// to this instance as a source instead of the releases module's
	// distribution (DIST-05): a test instance's seam for driving the
	// transport without trackers. Production passes none.
	DistributionSink releasesapi.StatusSink
	// DistributionStuckAfter, when set, is how long a distribution job may
	// wait for its edge before the maintenance operations list it as stuck:
	// a test instance's seam, so a scenario partitions an edge for seconds
	// rather than the hour production waits. Production passes none.
	DistributionStuckAfter time.Duration
	// BundleUpdateWait, when set, is how long an update or a finalize of a
	// release bundle v2 draft waits for a draft another request is
	// changing before it answers 409: a test instance's seam, so a test
	// does not wait the 30 seconds production does. Production passes
	// none.
	BundleUpdateWait time.Duration
	// ScheduleClock, when set, is the clock of the shared scheduler and of
	// the workers' schedules: a test instance's seam, so a scenario moves
	// scheduled occurrences on without waiting for them. Production passes
	// none, which is time.Now.
	ScheduleClock func() time.Time
}

// withDefaults returns o with each zero field set to the package default.
func (o RuntimeOptions) withDefaults() RuntimeOptions {
	if o.PasswordHash == (authn.HashParams{}) {
		o.PasswordHash = authHash
	}
	if o.TokenKeyBits == 0 {
		o.TokenKeyBits = tokenKeyBits
	}
	return o
}

// prepareRuntimeStorage validates the blob destinations before creating
// directories or opening the metadata store and worker services.
func prepareRuntimeStorage(cfg config.Config) (*crypt.Keyring, error) {
	if err := cfg.ValidateBlobIsolation(); err != nil {
		return nil, fmt.Errorf("validate blob storage: %w", err)
	}
	if err := releaseBundleDirs(cfg); err != nil {
		return nil, err
	}
	keys, err := Keyring(cfg)
	if err != nil {
		return nil, err
	}
	return keys, prepareStoreDirectory(cfg)
}

// OpenRuntime opens the store (applying pending migrations), builds both
// blob tiers and the modules, and starts a repair loop for each mirror, the
// work queue's workers and the shared Quartz scheduler, which runs garbage
// collection on gcConfig's schedule, with the costs opts sets.
// On failure everything opened so far is closed again. The caller closes
// the runtime with Close.
func OpenRuntime(
	ctx context.Context,
	cfg config.Config,
	log *slog.Logger,
	opts RuntimeOptions,
) (*Runtime, error) {
	keys, err := prepareRuntimeStorage(cfg)
	if err != nil {
		return nil, err
	}
	return openRuntime(ctx, cfg, log, opts, keys)
}

func openRuntime(
	ctx context.Context,
	cfg config.Config,
	log *slog.Logger,
	opts RuntimeOptions,
	keys *crypt.Keyring,
) (*Runtime, error) {
	started := time.Now()
	opts = opts.withDefaults()
	logs := logging.New(log)
	log = logs.Logger("artifactweave")
	// The budget is the process's: every decode shares it, those of the
	// work queue's workers included, so it is set before they start.
	xzfile.SetBudget(int64(cfg.XZ.DictionaryBudget))
	settings := cfg.Artifacts()
	st, err := openStore(ctx, cfg, appsql.Options{Keyring: keys}, log)
	if err != nil {
		return nil, err
	}
	if err := seedPrincipals(ctx, cfg, st, opts.PasswordHash, log); err != nil {
		return nil, errors.Join(err, st.Close())
	}
	if err := startConfiguration(ctx, cfg, st, logs); err != nil {
		return nil, errors.Join(err, st.Close())
	}
	tokens, err := openRuntimeTokens(ctx, st, opts.TokenKeyBits)
	if err != nil {
		return nil, errors.Join(err, st.Close())
	}
	if err := announceClone(ctx, st, logs.Logger("artifactweave")); err != nil {
		return nil, errors.Join(err, st.Close())
	}
	telemetry, err := observe.New(observe.Options{Enabled: cfg.Metrics.Enabled, CollectInterval: cfg.Metrics.CollectInterval})
	if err != nil {
		return nil, errors.Join(err, st.Close())
	}
	closeTelemetryAndStore := func() error { return errors.Join(telemetry.Shutdown(ctx), st.Close()) }
	set, signerTrust, err := loadTrustFiles(cfg, telemetry.Meters(), log)
	if err != nil {
		return nil, errors.Join(err, closeTelemetryAndStore())
	}
	identity := st.Instance()
	// Logins reads the LDAP connections on every login, so a restart or a
	// settings change leaves no directory authority behind: nothing about
	// them is kept but logins remembered under the revision that accepted
	// them.
	directory := accessldap.Client{Revocation: set, RootCAs: opts.LDAPRootCAs}
	trusted := httpSSOTrusted(cfg)
	// The Crowd client keeps one outbound client per settings revision;
	// password logins and the approval page's cookie sign-in share it.
	crowdClient := &accesscrowd.Client{
		Revocation: set, RootCAs: opts.CrowdRootCAs, Timeout: opts.CrowdTimeout, Log: logs.Logger("artifactweave.access"),
	}
	authenticator, publisher, err := openAuthenticator(st, directory, crowdClient, tokens, opts.PasswordHash, cfg.Access(), cfg.MFA.Enabled,
		logs.Logger("artifactweave.access"), trusted)
	if err != nil {
		return nil, errors.Join(err, closeTelemetryAndStore())
	}
	crowdSignIn := &accesscrowd.SignIn{
		Settings: crowdLoginService(st), Server: crowdClient,
		NativeLoginEnabled: cfg.Access().NativeLoginEnabled, Origin: cfg.Access().NativeLoginOrigin,
		Now: opts.CrowdNow, Log: logs.Logger("artifactweave.access"),
	}
	// The settings read takes the administration guard on a cache miss, at
	// most once per DefaultSettingsTTL or after a write, before the request
	// is authenticated, as an LDAP login's Snapshot does.
	httpSSO := &accesshttpsso.Trust{
		Prefixes: cfg.HTTPSSO.ParsedTrustedProxies(), Settings: httpSSOService(st, trusted).Snapshot,
		Publisher: publisher, Groups: httpSSOGroups(st, directory),
	}
	// One set of sign-in adapters per process: SAML's request and replay
	// records must be the ones every router and the access module share.
	oauth := oauthSignIn(st, cfg.Access(), set, opts.OAuthRootCAs, logs.Logger("artifactweave.access"))
	signIns := newSignIn(st, cfg.Access(), directory, crowdSignIn, oauth, logs.Logger("artifactweave.access"))
	hotTier, coldTier := tiers(cfg, st)
	hot, err := hotTier.open(ctx, st, log)
	if err != nil {
		return nil, errors.Join(err, closeTelemetryAndStore())
	}
	cold, err := coldTier.open(ctx, st, log)
	if err != nil {
		return nil, errors.Join(err, closeTelemetryAndStore())
	}
	if telemetry.Enabled() {
		hot.meter(telemetry.Meters(), "hot")
		cold.meter(telemetry.Meters(), "cold")
	}
	// JFrog CLI multipart uploads stage their parts under the data directory
	// and append them to a hot-tier blob upload. Staging left by a crash
	// after its session was dropped is swept now; the collector reaps
	// sessions that go stale. The service and the collector are built before
	// the work queue, so before the modules, and take access's store-only
	// bindings, which bind what the access module's API does.
	parts := &multipart.Service{
		Store: st, Blobs: hot.store, Dir: filepath.Join(cfg.DataDir, "multipart"),
		Restrictions: access.RestrictionsOf(st),
	}
	if err := parts.Sweep(ctx); err != nil {
		log.Warn("multipart upload staging sweep failed", "error", err)
	}
	// Registry upload sessions append to hot-tier blob uploads, and their
	// finished uploads wait in the item tree until a manifest links them.
	// Expiry purges them through the item service, only ever from docker,
	// oci and helmoci repositories, whose format takes no settings.
	uploads := &registry.Service{Store: st, Blobs: hot.store, Formats: ecosystem.For}
	var sampler *usage.Sampler
	var gcOnPass func(gc.Report, time.Duration, error)
	if telemetry.Enabled() {
		meter := telemetry.Meters().Meter(artifactMetricsScope)
		observe.RegisterRuntime(meter, started)
		observe.RegisterDatabase(meter, func() sql.DBStats { return pgdrv.Stats(st.DB()) })
		sampler = usage.NewSampler(st, hotTier.location(), logs.Logger("artifactweave.artifacts"))
		gcOnPass = gc.NewPassRecorder(telemetry.Meters()) //nolint:contextcheck // The recorder's lifetime is independent of startup's context.
	}
	collector, err := gc.New(st, hot.store, gc.Options{
		Grace: settings.GCGrace,
		Reapers: map[string]func(context.Context, session.Upload) error{
			multipart.Backend: parts.Reap,
			registry.Backend:  uploads.Reap,
		},
		Expirers:           []func(context.Context, time.Time) (int, error){uploads.ExpireUploads},
		Tokens:             access.TokensOf(st, tokens),
		ScheduledColdPurge: scheduledColdPurge(st, cold.store, settings.GCGrace),
		OnPass:             gcOnPass,
	})
	if err != nil {
		return nil, errors.Join(err, closeTelemetryAndStore())
	}
	// Private reindex, smart remote and Maven queues share this store. Only
	// the runtime queue exports its Stats so a scrape observes them once.
	queue, err := work.New(st, work.Options{
		Meters:      telemetry.Meters(),
		Workers:     cfg.Work.Workers,
		Lease:       cfg.Work.Lease,
		MaxAttempts: cfg.Work.MaxAttempts,
		Log:         logs.Logger("artifactweave.work"),
	})
	if err != nil {
		return nil, errors.Join(err, closeTelemetryAndStore())
	}
	eventBus, instanceID, err := openEventBus(ctx, st, queue)
	if err != nil {
		return nil, errors.Join(err, closeTelemetryAndStore())
	}
	transport := &boundTransport{}
	mods, err := buildModules(ctx, cfg, moduleDeps{
		revocation:    set,
		evidenceTrust: signerTrust,
		meters:        telemetry.Meters(), telemetry: telemetry,
		store: st, keys: keys, instanceID: instanceID, auth: authenticator, tokens: tokens, external: publisher,
		signIn: signIns.providers(), blobs: hot.store, coldBlobs: cold.store, namespaceID: identity.NamespaceID,
		httpSSO: httpSSO, httpSSOTrusted: trusted,
		work: queue, transport: transport, events: eventBus, gc: collector, log: log, logging: logs,
		stuckAfter: opts.DistributionStuckAfter, scheduleClock: opts.ScheduleClock,
		bundleUpdateWait: opts.BundleUpdateWait,

		usageSampler: sampler,
	})
	if err != nil {
		return nil, errors.Join(err, closeTelemetryAndStore())
	}
	art := mods.artifacts
	mods.federation.EdgeReport(ctx, logs.Logger("artifactweave.federation"))
	// The formats' derived work runs through the artifacts module's item
	// service, with the format settings the server writes with, and its
	// kinds must be known before Run leases.
	if err := art.RegisterWork(ctx); err != nil {
		return nil, errors.Join(err, mods.closeSandbox(ctx), closeTelemetryAndStore())
	}
	if err := mods.events.RegisterWork(ctx); err != nil {
		return nil, errors.Join(err, mods.closeSandbox(ctx), closeTelemetryAndStore())
	}
	// Release bundle signing enqueues the copy of a signed version into its
	// storing repository, and the evidence module the judgement of a
	// document a federated member sent; their kinds must be known before
	// Run leases.
	if err := registerWork(queue, mods.retention.RegisterWork, mods.retention.RegisterRestoreWork,
		mods.releases.RegisterWork, mods.evidence.RegisterWork, mods.startWorkers(ctx)); err != nil {
		return nil, errors.Join(err, mods.closeSandbox(ctx), closeTelemetryAndStore())
	}
	scheduler := &schedule.Service{Store: st, Now: opts.ScheduleClock, Meters: telemetry.Meters()}
	scheduleHandlers, err := applicationSchedules(ctx, st, &mods, opts.ScheduleClock)
	if err != nil {
		return nil, errors.Join(err, mods.closeSandbox(ctx), closeTelemetryAndStore())
	}
	if err := scheduler.Register(queue, scheduleHandlers); err != nil {
		return nil, errors.Join(err, mods.closeSandbox(ctx), closeTelemetryAndStore())
	}
	if err := handleStorageWarnings(queue, st, mods, set); err != nil {
		return nil, errors.Join(err, mods.closeSandbox(ctx), closeTelemetryAndStore())
	}
	// The loops outlive startup's context and stop only through close, after
	// the HTTP server has drained.
	lctx, stop := context.WithCancel(context.WithoutCancel(ctx))
	rt := &Runtime{
		Revocation:     set,
		Telemetry:      telemetry,
		Keys:           keys,
		Logging:        logs,
		Store:          st,
		Auth:           authenticator,
		External:       publisher,
		SignIn:         signIns.providers(),
		SignInAdapters: signIns.adapters(),
		crowd:          crowdSignIn,
		LDAP:           directory,
		HTTPSSO:        httpSSO,
		Tokens:         tokens,
		Artifacts:      mods.artifacts,
		Federation:     mods.federation,
		modules:        mods,
		closeStore:     st.Close,
		Blobs:          hot.store,
		coldBlobs:      cold.store,
		location:       hotTier.location(),
		multipart:      parts,
		Work:           queue,
		scheduler:      scheduler,
		stopLoops:      stop,

		usageSampler: sampler,
		gcOnPass:     gcOnPass,
	}
	if err := art.OpenRemoteSources(ctx); err != nil {
		stop()
		return nil, errors.Join(err, mods.closeSandbox(ctx), closeTelemetryAndStore())
	}
	// The replication before-actions (HOOK-12) ask the gate the workers
	// module registered with artifacts, so one index serves every gate.
	if err := mods.federation.OpenPush(ctx, art.API().TransferSource, federation.PushOptions{
		Revocation:            set,
		AllowedPrivateOrigins: cfg.Remote.AllowedPrivateOrigins,
		Gate:                  art.Gate(), Log: logs.Logger("artifactweave.federation"),
	}); err != nil {
		stop()
		art.Close()
		return nil, errors.Join(err, mods.closeSandbox(ctx), closeTelemetryAndStore())
	}
	if err := mods.federation.OpenPull(ctx, art.API().PullSource); err != nil {
		stop()
		mods.federation.Close()
		art.Close()
		return nil, errors.Join(err, mods.closeSandbox(ctx), closeTelemetryAndStore())
	}
	if err := rt.openFederation(ctx, st, queue, federationOptions{
		allowedPrivate: cfg.Remote.AllowedPrivateOrigins, peerRoots: opts.PeerRootCAs, blobs: hot.store, retention: cfg.Federation.OutboxRetention,
		probeInterval: cfg.Federation.PeerProbeInterval, items: art.API().FederatedItems, feed: st, identityFeed: st,
		futureEventAllowance: cfg.Federation.FutureEventAllowance, streamClock: opts.FederationStreamClock,
		distribution: mods.releases.API().Distribution, distributionSink: distributionSink(opts, mods),
	}); err != nil {
		stop()
		mods.federation.Close()
		art.Close()
		return nil, errors.Join(err, mods.closeSandbox(ctx), closeTelemetryAndStore())
	}
	transport.bind(mods.federation.DistributionTransport(), opts.DistributionTransport)
	// A snapshot of a virtual repository walks its members as the package
	// handlers do (itemkit.Kit.Packages), so the work's kit needs the
	// store that walk reads; it keeps no merge, as a snapshot builds its
	// own copy (#1552).
	snapshots := newContentStore(st, mods.access.API().Projects)
	if err := registerDebianSnapshotWork(queue, itemkit.New(itemkit.Deps{
		Store: snapshots, Blobs: hot.store, Access: mods.access.API(), Work: queue,
		RemoteSources: art.RemoteSources(), FormatSettings: art.FormatSettings(),
		PackageOptions: pkgroute.Options{Store: snapshots}, Protector: art.Protector(),
	})); err != nil {
		stop()
		mods.federation.Close()
		art.Close()
		return nil, errors.Join(err, mods.closeSandbox(ctx), closeTelemetryAndStore())
	}
	rt.startMirrorRepair(lctx, hotTier.section, hot.mirror)
	rt.startMirrorRepair(lctx, coldTier.section, cold.mirror)
	rt.startCRLReload(lctx, set, opts.crlReloadInterval)
	if telemetry.Enabled() {
		mods.workers.StartMetrics(lctx, telemetry.CollectInterval())
	}
	// Stopping hands back the leases of runs it cuts short, so another node
	// or the next start picks them up at once.
	rt.loops.Go(func() { _ = queue.Run(lctx) })
	mods.notifications.Start(lctx)
	rt.loops.Go(func() { runSchedules(lctx, scheduler, log) })
	monitor := quota.Monitor{
		Admission: st.StorageQuota(), Tx: st, Guard: st.Projects().Guard, Log: logs.Logger("artifactweave.configuration"),
	}
	rt.loops.Go(func() { monitor.Run(lctx, quotaCheckEvery) })
	rt.startUsageSampler(lctx)
	return rt, nil
}

func (rt *Runtime) startMirrorRepair(ctx context.Context, name string, store *mirror.Store) {
	if store == nil {
		return
	}
	if rt.admin == nil {
		rt.admin = &mirrorAdmin{}
	}
	// A second optimize request can share a pass that is already queued.
	trigger := make(chan struct{}, 1)
	rt.admin.tiers = append(rt.admin.tiers, mirrorTier{name, store, trigger})
	rt.mirrors = append(rt.mirrors, store)
	rt.loops.Go(func() { _ = store.RunRepair(ctx, repairEvery, trigger) })
}

func (rt *Runtime) startUsageSampler(ctx context.Context) {
	if rt.usageSampler != nil {
		rt.loops.Go(func() { rt.usageSampler.Run(ctx, rt.Telemetry.CollectInterval()) })
	}
}

// handleStorageWarnings registers the delivery of both storage quotas
// warnings: a project's, to its administrators, and the global quotaConfig's,
// to the system's.
func handleStorageWarnings(queue *work.Queue, st *appsql.Store, mods modules, set *revocation.Set) error {
	warnings := project.WarningDelivery{Store: st, Queue: st.WorkQueue(), Mail: mods.configuration.API().Mail, Sender: mail.Sender{Revocation: set}}
	if err := queue.Handle(project.StorageWarningKind, warnings.Handle); err != nil {
		return fmt.Errorf("handle project storage warnings: %w", err)
	}
	disk := quota.Delivery{
		Store: st, Configs: st.Configs(), Settings: st.Settings(), Queue: st.WorkQueue(), Guard: st.Projects().Guard,
		Identity: mods.access.API().Identity, Mail: mods.configuration.API().Mail, Sender: mail.Sender{Revocation: set},
	}
	if err := queue.Handle(quota.WarningKind, disk.Handle); err != nil {
		return fmt.Errorf("handle global storage warnings: %w", err)
	}
	return nil
}

// formatSettings are the formats' options from cfg's artifacts settings,
// with keys, the master key's keyring, which is not configuration: the
// options the artifacts module builds for the server and its item service,
// for keys rotate, which builds no module, to reseal Terraform states with.
func formatSettings(cfg config.Config, keys *crypt.Keyring) ecosystem.Settings {
	formats := cfg.Artifacts().Formats
	formats.TerraformBackend = terraformbackend.Settings{Keys: keys}
	return formats
}

// Close stops the background loops, waits until ctx ends for mirror
// commits still running after their quorum (so they are recorded rather
// than left pending for the repair worker), closes the worker-host pool
// (in-flight executions get until ctx ends, then every helper is killed and
// reaped), stops the workers' fire-and-forget requests and outbound
// clients, and closes the store. It is called once, after the HTTP server
// over the runtime has drained; the error joins the mirrors', the pool's
// and the store's.
func (rt *Runtime) Close(ctx context.Context) error {
	rt.modules.configuration.Close()
	rt.modules.artifacts.Close()
	rt.stopLoops()
	rt.loops.Wait()
	rt.modules.notifications.Close()
	rt.modules.federation.Close()
	errs := make([]error, 0, len(rt.mirrors)+2)
	for _, m := range rt.mirrors {
		errs = append(errs, m.WaitIdle(ctx))
	}
	// After the HTTP server and the loops, which start executions, and
	// before the store: no worker-host helper outlives the server.
	errs = append(errs, rt.modules.closeSandbox(ctx))
	// After the pool: its draining executions may still call their context
	// (Runtime.Close requires that executions have ended).
	if rt.modules.workers != nil {
		rt.modules.workers.Close()
	}
	if rt.Telemetry != nil {
		errs = append(errs, rt.Telemetry.Shutdown(ctx))
	}
	if err := errors.Join(append(errs, rt.closeStore())...); err != nil {
		return fmt.Errorf("close: %w", err)
	}
	return nil
}

// startConfiguration applies the start's configuration after the principals
// are seeded. An edge creates artifactory-edge-uploads before the bootstrap
// descriptor saves any repository; what it may not hold stays stored and is
// only logged, so the role never stops a start (decision 0023).
func startConfiguration(ctx context.Context, cfg config.Config, st *appsql.Store, logs *logging.Control) error {
	if cfg.Distribution.EdgeRole {
		if err := artifacts.EnsureEdgeUploads(ctx, st, logs.Logger("artifactweave.artifacts")); err != nil {
			return err //nolint:wrapcheck // names the repository and the step
		}
	}
	return applyBootstrap(ctx, cfg, st, logs.Logger("artifactweave"))
}

func openRuntimeTokens(ctx context.Context, st *appsql.Store, keyBits int) (*token.Service, error) {
	tokens, err := openTokens(ctx, st, keyBits)
	if err != nil {
		return nil, err
	}
	if _, err := instance.EnsureNamespace(ctx, st.Instance()); err != nil {
		return nil, fmt.Errorf("initialize runtime namespace: %w", err)
	}
	return tokens, nil
}

// registerWork registers each module's work handlers on queue, stopping at
// the first refusal.
func registerWork(queue *work.Queue, register ...func(*work.Queue) error) error {
	for _, r := range register {
		if err := r(queue); err != nil {
			return err
		}
	}
	return nil
}

// applicationSchedules ensures the system schedules the modules own and
// collects every module's schedule handlers, refusing a kind two of them
// claim. The token expiry sweep's hourly schedule (HOOK-08) exists from
// the first start, on the scheduler's clock (now; nil is time.Now).
func applicationSchedules(
	ctx context.Context, st *appsql.Store, mods *modules, now func() time.Time,
) (map[string]schedule.Handler, error) {
	at := time.Now()
	if now != nil {
		at = now()
	}
	if err := mods.access.EnsureSchedules(ctx, st, at); err != nil {
		return nil, err //nolint:wrapcheck // the module's own context
	}
	// With mfa.enabled off every enrolment is deleted, as 7.x deletes them
	// when MFA is turned off (research 44, XR-17), so turning it on later
	// starts every user at ENROLL rather than reviving an old secret. It is
	// start-up work of the access module's, beside its schedules.
	if _, err := mods.access.ClearMFAWhenOff(ctx); err != nil {
		return nil, err //nolint:wrapcheck // the module's own context
	}
	if err := mods.access.UnassignMissingProjects(ctx); err != nil {
		return nil, err //nolint:wrapcheck // the module's own context
	}
	handlers := mods.retention.ScheduleHandlers()
	for _, owner := range []map[string]schedule.Handler{
		mods.federation.ScheduleHandlers(), mods.artifacts.ScheduleHandlers(), mods.releases.ScheduleHandlers(),
		mods.workers.ScheduleHandlers(), mods.access.ScheduleHandlers(),
	} {
		for kind, handler := range owner {
			if _, exists := handlers[kind]; exists {
				return nil, fmt.Errorf("duplicate application schedule handler: %w", kernel.ErrStore)
			}
			handlers[kind] = handler
		}
	}
	return handlers, nil
}

// crowdLoginService is the Crowd settings as a login reads them: Snapshot
// in its own guarded transaction, outside the Crowd I/O that follows.
func crowdLoginService(st *appsql.Store) crowd.Service {
	return crowd.Service{Configs: st.Configs(), Settings: st.Settings(), Tx: st, Guard: st.Projects().Guard}
}

// openAuthenticator builds the authenticator over st with the LDAP
// directories and the external identity providers, and the publisher of
// external sign-ins built after it, which takes the same Logins.
func openAuthenticator(
	st *appsql.Store,
	directory accessldap.Client,
	crowdServer crowd.Server,
	tokens *token.Service,
	hash authn.HashParams,
	native accessapi.Settings,
	mfa bool,
	log *slog.Logger,
	httpSSOTrusted func() int,
) (*authn.Authenticator, federated.Publisher, error) {
	// The external identity providers resolve through the registry on every
	// call, so a provider created at run time counts at once (ruling R17).
	external, err := externalLogins(st, native, httpSSOTrusted)
	if err != nil {
		return nil, federated.Publisher{}, err
	}
	logins := ldap.NewLogins(
		ldap.Service{Configs: st.Configs(), Settings: st.Settings(), Tx: st, Guard: st.Projects().Guard, ExternalEnabled: external.Enabled},
		directory, ldap.LoginOptions{Log: log, Users: st.Users(), Groups: st.Groups()},
	)
	// Crowd checks a password after every LDAP connection (ruling R11) and
	// publishes through the same external Logins.
	crowdLogins := crowd.NewLogins(crowdLoginService(st), crowdServer, external, crowd.LoginOptions{Log: log})
	authenticator, err := authn.NewAuthenticator(st.Users(), st.Settings(), authn.Options{
		Hash: hash, Tokens: tokens, Groups: st.Groups(), Failures: login.Failures{Store: st},
		APIRestrictions: st.APIRestrictions(),
		Directory:       logins, External: external, ExternalPasswords: crowdLogins, Tx: st, Guard: st.Projects().Guard,
		MFA: mfa,
		// scim.sign_in_provider reaches both gates here and in
		// externalLogins: the directories' as a switch, an external
		// provider's as Logins.Designated.
		ProvisionedViaDirectory: native.SCIMSignInProvider == config.SCIMSignInLDAP,
		SCIMSignInProvider:      native.SCIMSignInProvider, Log: log,
	})
	if err != nil {
		return nil, federated.Publisher{}, err //nolint:wrapcheck // the authenticator names its refusal
	}
	return authenticator, federated.Publisher{Logins: external, Auth: authenticator}, nil
}
