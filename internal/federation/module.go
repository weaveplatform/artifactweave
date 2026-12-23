package federation

import (
	"errors"
	"log/slog"
	"sync"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/federation/adapters/pushhttp"
	"github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/accessfed"
	"github.com/weaveplatform/artifactweave/internal/federation/core/cleanup"
	"github.com/weaveplatform/artifactweave/internal/federation/core/distfed"
	"github.com/weaveplatform/artifactweave/internal/federation/core/federated"
	"github.com/weaveplatform/artifactweave/internal/federation/core/pairing"
	"github.com/weaveplatform/artifactweave/internal/federation/core/port"
	"github.com/weaveplatform/artifactweave/internal/federation/core/replication"
	streamsync "github.com/weaveplatform/artifactweave/internal/federation/core/sync"
	"github.com/weaveplatform/artifactweave/internal/federation/core/topology"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
)

// Store is federation's metadata plus the instance settings and proxy catalogue
// read by replication configuration. All methods share one unit of work.
type Store interface {
	port.ConfigurationStore
	Settings() settings.SettingsStore
	Configs() configdoc.ConfigStore
	Schedules() schedule.Store
}

// Deps supplies current authority and canonical repository configuration over
// the same guarded transaction. Zone is the server's schedule timezone.
type Deps struct {
	Store             Store
	Access            accessapi.API
	Ownership         artifactsapi.ProjectRepositoryLookup
	Lifetimes         artifactsapi.RepositoryLifetimes
	CleanupMetadata   artifactsapi.CleanupMetadata
	CleanupExclusions func() artifactsapi.CleanupExclusions
	Repositories      artifactsapi.Repositories
	Zone              string
	UserQueryLimit    int
	// BaseURL is the installation's configured base URL, which stands in
	// for the descriptor's urlBase as this instance's own federated member
	// base when neither urlBase nor federatedRepoUrlBase is set.
	BaseURL string
	// Distribution is this instance's distribution.* settings, which it
	// reports to the peers it holds distribution with (decision 0023,
	// "Edge role"); an empty SiteName reports the instance id.
	Distribution api.DistributionSite

	// streams is the stream delivery engine once OpenStreams has built it.
	// Deps is copied into every service the module hands out, which all
	// share this one pointer, so membership built before OpenStreams still
	// wakes the engine built after it.
	streams *streamRef
}

// streamRef holds the module's stream delivery engine.
type streamRef struct {
	mu sync.Mutex
	e  *streamsync.Engine
}

func (r *streamRef) get() *streamsync.Engine {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.e
}

var errNoStore = errors.New("federation: Deps.Store is required")

// Module owns single-target configuration. Transfer and execution are separate
// services; constructing this module starts no workers and makes no remote I/O.
type Module struct {
	deps            Deps
	pushMu          sync.Mutex
	push            *replication.Push
	pull            *replication.Pull
	pushConnections *pushhttp.Factory
	// repoStream is the repository stream kind OpenStreams registered,
	// whose tombstones RegisterWork prunes; deps.streams.mu guards it.
	repoStream *federated.Stream
	// accessTargets is the Access Federation target service OpenStreams
	// built with the access stream; deps.streams.mu guards it.
	accessTargets *accessfed.Targets
	// distStream is the distribution stream kind OpenStreams registered,
	// whose streams RegisterWork retires; deps.streams.mu guards it.
	distStream *distfed.Stream
	// configRemote and configLog are configSync's transport and log
	// (OpenConfigSync); pushMu guards them.
	configRemote federated.Remote
	configLog    *slog.Logger
	// probeRemote and probeInterval are the peer status reads' transport
	// and interval (OpenLiveness); pushMu guards them.
	probeRemote   pairing.StatusRemote
	probeInterval time.Duration
	// keyRemote and keyLog are token key sharing's transport and log
	// (OpenTokenKeySharing); pushMu guards them.
	keyRemote pairing.KeyRemote
	keyLog    *slog.Logger
	// trustedKeyRemote is the transport TrustedKeyPush sends bundle
	// signing keys through (OpenTrustedKeyPush); pushMu guards it.
	trustedKeyRemote pairing.TrustedKeyRemote
	closed           bool
	cleanup          *cleanup.Service
	cleanupRemote    cleanup.Remote
	// jpds is the JPD view, nil when the store has no peer records.
	jpds *topology.Service
}

// New constructs the module without reading or writing its dependencies.
func New(d Deps) (*Module, error) {
	if d.Store == nil {
		return nil, errNoStore
	}
	d.streams = &streamRef{}
	m := &Module{deps: d}
	if store, ok := d.Store.(cleanup.Store); ok && d.CleanupMetadata != nil {
		m.cleanup = &cleanup.Service{Store: store, Metadata: d.CleanupMetadata, OpenExclusions: d.CleanupExclusions, BaseURL: d.BaseURL, Remote: cleanupRemote{module: m}}
	}
	m.jpds = m.newJPDs()
	return m, nil
}

// Configurations supplies administration and the private configuration revision
// admission contract. It does not implement a transfer or dispatch a run.
func (m *Module) Configurations() replication.Service {
	return m.deps.configurations()
}

func (d Deps) configurations() replication.Service {
	s := replication.Service{
		Store: d.Store, Settings: d.Store.Settings(), Ownership: d.Ownership,
		Repositories: d.Repositories, Authorize: d.authority().CurrentPolicy, Zone: d.Zone,
		Schedules:      d.Store.Schedules(),
		UserQueryLimit: d.UserQueryLimit,
		EdgeRole:       d.Distribution.EdgeRole,
		ProxyExists:    replication.ProxyExists(d.Store),
	}
	if d.Access.Projects != nil {
		s.Guard = d.Access.Projects.Guard
	}
	return s
}

// RepositoryLifecycle resets targets/runs at repository lifetime boundaries and
// refreshes a pull source after a canonical update. Artifacts invokes it before
// content-event stream locks, under its shared transaction and project guard.
func (m *Module) RepositoryLifecycle() artifactsapi.RepositoryLifecycle {
	d := m.deps
	l := federated.RepositoryLifecycle{
		Configurations: func() federated.Configurations { return d.configurations() },
		Membership:     d.membership, Repositories: d.Repositories,
	}
	if d.Access.Projects != nil {
		l.Guard = d.Access.Projects.Guard
	}
	return repositoryLifecycle{rules: l}
}

// authority binds the replication authority rules to the module's
// dependencies.
func (d Deps) authority() replication.Authority {
	return replication.Authority{Store: d.Store, Access: d.Access, Ownership: d.Ownership, Lifetimes: d.Lifetimes}
}
