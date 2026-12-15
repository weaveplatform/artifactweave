package federation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/accessfed"
	"github.com/weaveplatform/artifactweave/internal/federation/core/distfed"
	"github.com/weaveplatform/artifactweave/internal/federation/core/federated"
	"github.com/weaveplatform/artifactweave/internal/federation/core/pairing"
	streamsync "github.com/weaveplatform/artifactweave/internal/federation/core/sync"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
)

// TombstonePruneKind runs as often as the engine prunes: it removes the
// federated repositories' tombstones older than the outbox retention
// window. The kind string is persisted in work items, so it never changes.
const TombstonePruneKind = "federation.repo-tombstone-prune"

// StreamOptions are what the stream delivery engine needs beyond the
// module's store.
type StreamOptions struct {
	// Blobs holds the content entries refer to.
	Blobs blob.Store
	// Remote calls other instances: the signed peer client.
	Remote streamsync.Remote
	// Queue runs the engine's work.
	Queue *work.Queue
	// Retention is federation.outbox_retention; zero is seven days.
	Retention time.Duration
	// FutureEventAllowance is federation.future_event_allowance.
	FutureEventAllowance time.Duration
	// Now supplies the stream engine's clock before any work is registered.
	// Nil uses time.Now.
	Now func() time.Time
	// Items applies other members' changes to federated repositories (the
	// artifacts module's FederatedItems). With it OpenStreams registers the
	// repo:<key> stream kind; without it none is registered, for a test
	// that registers its own.
	Items artifactsapi.FederatedItems
	// Feed, when set, is given the repository stream as the store's item
	// feed, so every change to a federated repository is appended to its
	// stream in the change's transaction.
	Feed interface{ SetItemFeed(artifactsapi.ItemFeed) }
	// IdentityFeed, when set, registers the access stream kind (decision
	// 0025, AFED-03) over the access module's IdentityApplier, and is given
	// it as the store's identity feed, so every federable identity change
	// is appended to the access stream in the change's transaction.
	IdentityFeed interface{ SetIdentityFeed(accessapi.IdentityFeed) }
	// Distribution, when set, registers the distribution stream kind
	// (decision 0023, DIST-04) over the releases module's applier, and
	// DistributionTransport then returns its transport. DistributionSink
	// records the status entries edges return; without one they are
	// logged and skipped.
	Distribution     releasesapi.DistributionApplier
	DistributionSink releasesapi.StatusSink
	Log              *slog.Logger
}

// OpenStreams builds the stream delivery engine (decision 0021, Ordered
// outbox) over the module's store and, given Items, registers the
// repo:<key> stream kind of federated repositories (decision 0022) and
// makes it the item feed. RegisterWork then gives the queue its work.
// kernel.ErrStore when the store has no outbox, peer records, instance
// identity or conflict-rule stamps.
func (m *Module) OpenStreams(o StreamOptions) (*streamsync.Engine, error) {
	store, ok := m.deps.Store.(streamsync.Store)
	if !ok {
		return nil, fmt.Errorf("stream store unavailable: %w", kernel.ErrStore)
	}
	if o.Blobs == nil || o.Remote == nil || o.Queue == nil {
		return nil, fmt.Errorf("stream delivery needs blobs, a peer client and a queue: %w", kernel.ErrInvalid)
	}
	e := &streamsync.Engine{
		Store: store, Kinds: &streamsync.Registry{}, Blobs: o.Blobs, Remote: o.Remote,
		Queue: o.Queue, Retention: o.Retention, Log: o.Log,
		FutureEventAllowance: o.FutureEventAllowance, Now: o.Now,
	}
	// Each kind ranks its own streams; one set alone would overwrite
	// another's.
	priorities := map[string]func(context.Context, string) int{}
	if o.Items != nil {
		ms, err := m.deps.membership()
		if err != nil {
			return nil, err
		}
		k := federated.Stream{
			Store: ms.Store, Engine: e, Items: o.Items, Repositories: m.deps.Repositories,
			SelfBase: ms.SelfBase, Log: o.Log, EdgeRole: m.deps.Distribution.EdgeRole,
		}
		priorities[k.Name()] = federated.Priority(ms.Store.Settings())
		if err := e.Kinds.Register(k); err != nil {
			return nil, fmt.Errorf("register the repository stream: %w", err)
		}
		if o.Feed != nil {
			o.Feed.SetItemFeed(k)
		}
		m.deps.streams.mu.Lock()
		m.repoStream = &k
		m.deps.streams.mu.Unlock()
	}
	if o.IdentityFeed != nil {
		k, err := m.accessStream(e, o.Log)
		if err != nil {
			return nil, err
		}
		if err := e.Kinds.Register(k); err != nil {
			return nil, fmt.Errorf("register the access stream: %w", err)
		}
		o.IdentityFeed.SetIdentityFeed(k)
		m.deps.streams.mu.Lock()
		m.accessTargets = m.targets(k.Store, o.Log)
		m.deps.streams.mu.Unlock()
	}
	if o.Distribution != nil {
		store, ok := m.deps.Store.(distfed.Store)
		if !ok {
			return nil, fmt.Errorf("distribution stream store unavailable: %w", kernel.ErrStore)
		}
		k := distfed.Stream{
			Store: store, Engine: e, Applier: o.Distribution, Sink: o.DistributionSink,
			EdgeRole: m.deps.Distribution.EdgeRole, Log: o.Log,
		}
		if err := e.Kinds.Register(k); err != nil {
			return nil, fmt.Errorf("register the distribution stream: %w", err)
		}
		priorities[k.Name()] = distfed.Priority(store)
		m.deps.streams.mu.Lock()
		m.distStream = &k
		m.deps.streams.mu.Unlock()
	}
	e.Priority = composePriority(priorities)
	m.deps.streams.mu.Lock()
	defer m.deps.streams.mu.Unlock()
	m.deps.streams.e = e
	return e, nil
}

// composePriority is the engine's dispatch order over each kind's own
// (streamsync.KindOf): a stream of a kind without one ranks 0. Nil when
// no kind has one, as the engine then gives every stream the same.
func composePriority(byKind map[string]func(context.Context, string) int) func(context.Context, string) int {
	if len(byKind) == 0 {
		return nil
	}
	return func(ctx context.Context, stream string) int {
		if p := byKind[streamsync.KindOf(stream)]; p != nil {
			return p(ctx, stream)
		}
		return 0
	}
}

// DistributionTransport is the distribution streams' transport
// (releases/api's DistributionTransport), nil until OpenStreams has
// registered the distribution stream.
func (m *Module) DistributionTransport() releasesapi.DistributionTransport {
	if m == nil || m.deps.streams == nil {
		return nil
	}
	m.deps.streams.mu.Lock()
	defer m.deps.streams.mu.Unlock()
	if m.distStream == nil {
		return nil
	}
	return distfed.Transport{Stream: *m.distStream}
}

// accessStream is the access stream kind over the module's store, with
// the stale window of the peer status reads (OpenLiveness): a target
// unseen for two probe intervals is paused.
func (m *Module) accessStream(e *streamsync.Engine, log *slog.Logger) (accessfed.Stream, error) {
	store, ok := m.deps.Store.(accessfed.Store)
	if !ok {
		return accessfed.Stream{}, fmt.Errorf("access stream store unavailable: %w", kernel.ErrStore)
	}
	if m.deps.Access.IdentityApplier == nil {
		return accessfed.Stream{}, fmt.Errorf("the access stream needs the access module's identity applier: %w", kernel.ErrInvalid)
	}
	m.pushMu.Lock()
	interval := m.probeInterval
	m.pushMu.Unlock()
	k := accessfed.Stream{Store: store, Engine: e, Identity: m.deps.Access.IdentityApplier, Log: log}
	if interval > 0 {
		k.StaleAfter = pairing.StaleAfterProbes(interval)
	}
	return k, nil
}

// targets is the Access Federation target service over store, asking
// targets for broadcasts and reading their status through the transports
// OpenConfigSync and OpenLiveness gave the module. Its operations are
// administrator-only, checked as pairing is, since registering a target
// hands it the instance's identities.
func (m *Module) targets(store accessfed.Store, log *slog.Logger) *accessfed.Targets {
	m.pushMu.Lock()
	defer m.pushMu.Unlock()
	t := &accessfed.Targets{Store: store, Status: m.probeRemote, Log: log, Authorize: m.deps.pairingAdministrator}
	if m.configRemote != nil {
		t.Remote = m.configRemote
	}
	return t
}

// AccessFederation is the Access Federation target service (AFED-04's
// operations), nil until OpenStreams has registered the access stream.
func (m *Module) AccessFederation() *accessfed.Targets {
	if m == nil || m.deps.streams == nil {
		return nil
	}
	m.deps.streams.mu.Lock()
	defer m.deps.streams.mu.Unlock()
	return m.accessTargets
}

// Streams is the engine OpenStreams built, nil before it: the peer API's
// stream operations then keep their 501 stubs.
func (m *Module) Streams() *streamsync.Engine {
	if m == nil {
		return nil
	}
	return m.deps.streams.get()
}

// registerStreamWork gives the queue the engine's work when OpenStreams
// has built it, and the tombstone pruning when it registered the
// repository stream.
func (m *Module) registerStreamWork(ctx context.Context, queue *work.Queue) error {
	e := m.Streams()
	if e == nil {
		return nil
	}
	store, ok := m.deps.Store.(interface{ WorkQueue() work.WorkQueue })
	if !ok {
		return fmt.Errorf("stream work queue unavailable: %w", kernel.ErrStore)
	}
	if err := e.Register(ctx, queue, store.WorkQueue()); err != nil {
		return err //nolint:wrapcheck // Register names the kind it failed on
	}
	m.deps.streams.mu.Lock()
	k, targets, dist := m.repoStream, m.accessTargets, m.distStream
	m.deps.streams.mu.Unlock()
	if targets != nil {
		if err := queue.Handle(accessfed.BroadcastKind, targets.SendBroadcast); err != nil {
			return fmt.Errorf("register %s: %w", accessfed.BroadcastKind, err)
		}
	}
	if dist != nil {
		if err := every(ctx, queue, store.WorkQueue(), distfed.RetireKind, "streams", e.PruneEvery(), dist.Retire); err != nil {
			return err
		}
	}
	if k == nil {
		return nil
	}
	retention := e.Retention
	if retention <= 0 {
		retention = streamsync.DefaultRetention
	}
	return every(ctx, queue, store.WorkQueue(), TombstonePruneKind, "tombstones", e.PruneEvery(),
		func(ctx context.Context) error {
			_, err := k.PruneTombstones(ctx, time.Now(), retention)
			return err //nolint:wrapcheck // the stream names what failed
		})
}

// every runs run as kind's one item, key, every interval, and queues the
// item when it is not queued yet, so a restart adds none.
func every(
	ctx context.Context, queue *work.Queue, items work.WorkQueue, kind, key string, interval time.Duration,
	run func(context.Context) error,
) error {
	again := func(ctx context.Context) error {
		if err := items.Enqueue(ctx, kind, key, nil, time.Now()); err != nil {
			return fmt.Errorf("queue %s: %w", kind, err)
		}
		return nil
	}
	if err := queue.HandleEvery(kind, interval, func(ctx context.Context, _ work.WorkItem) error {
		if err := run(ctx); err != nil {
			return err
		}
		// The item is done once it returns; queueing the next keeps the
		// schedule going, as the engine's periodic work does.
		return again(ctx)
	}); err != nil {
		return fmt.Errorf("register %s: %w", kind, err)
	}
	if _, err := items.Get(ctx, kind, key); errors.Is(err, kernel.ErrNotFound) {
		return again(ctx)
	} else if err != nil {
		return fmt.Errorf("read %s: %w", kind, err)
	}
	return nil
}
