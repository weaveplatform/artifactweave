package federation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/core/pairing"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// PruneNoncesKind is the periodic work that clears expired pairing nonces,
// one item keyed "prune" that runs every PruneNoncesInterval. The kind
// string is persisted in work items, so it never changes.
const (
	PruneNoncesKind     = "federation.pairing-nonce-prune"
	PruneNoncesInterval = 10 * time.Minute
	// PeerProbeKind is the periodic read of every paired peer's status
	// (pairing.Service.Probe), one item keyed "probe" that runs every probe
	// interval (OpenLiveness). The queue leases it, so one node of a
	// cluster reads each peer per interval.
	PeerProbeKind = "federation.peer-probe"
	// ShareTokenKeysKind sends this instance's token keys to every
	// access-federation peer (pairing.Service.ShareTokenKeys), one item
	// keyed "share", queued at start and after each rotation and retried
	// with the queue's back-off while a peer cannot be reached.
	ShareTokenKeysKind = "federation.token-key-share"
)

// OpenLiveness gives the module the transport its periodic peer status
// reads go through, the signed peer client, and their interval
// (federation.peer_probe_interval; zero is
// pairing.DefaultProbeInterval). A peer then reads OFFLINE once unseen for
// two intervals. RegisterWork registers the reads; without OpenLiveness
// none run.
func (m *Module) OpenLiveness(remote pairing.StatusRemote, interval time.Duration) {
	if interval <= 0 {
		interval = pairing.DefaultProbeInterval
	}
	m.pushMu.Lock()
	defer m.pushMu.Unlock()
	m.probeRemote, m.probeInterval = remote, interval
}

// Pairing returns the pairing service (decision 0021) over the module's
// store, calling other instances through remote: the signed peer client.
// kernel.ErrStore when the store has no peer records, outbox or instance
// identity.
func (m *Module) Pairing(remote pairing.Remote) (*pairing.Service, error) {
	store, ok := m.deps.Store.(pairing.Store)
	if !ok {
		return nil, fmt.Errorf("pairing store unavailable: %w", kernel.ErrStore)
	}
	m.pushMu.Lock()
	prober, interval := m.probeRemote, m.probeInterval
	m.pushMu.Unlock()
	svc := &pairing.Service{
		Store: store, Remote: remote, Authorize: m.deps.pairingAdministrator, Prober: prober,
		Site: m.deps.Distribution,
	}
	if interval > 0 {
		svc.StaleAfter = pairing.StaleAfterProbes(interval)
	}
	svc.Keys = m.deps.Access.TokenKeys
	if keys, ok := remote.(pairing.KeyRemote); ok {
		svc.KeyRemote = keys
	}
	svc.TrustedKeys = m.deps.Access.TrustedKeys
	m.pushMu.Lock()
	svc.TrustedKeyRemote = m.trustedKeyRemote
	m.pushMu.Unlock()
	if keys, ok := remote.(pairing.TrustedKeyRemote); ok {
		svc.TrustedKeyRemote = keys
	}
	return svc, nil
}

// OpenTokenKeySharing gives the module the transport that re-shares this
// instance's token keys with its access-federation peers, the signed peer
// client. RegisterWork then registers the sharing, queues it once per
// start and after every signing key rotation; without it, keys travel at
// pairing only.
// log receives a rotation's failure to queue the sharing; nil is
// slog.Default().
func (m *Module) OpenTokenKeySharing(remote pairing.KeyRemote, log *slog.Logger) {
	if log == nil {
		log = slog.Default()
	}
	m.pushMu.Lock()
	defer m.pushMu.Unlock()
	m.keyRemote, m.keyLog = remote, log
}

// registerTokenKeyWork registers the token key sharing and queues it: at
// every start, since a rotation may have happened while a peer was away
// or on a node that stopped before sharing, and after each rotation.
func (m *Module) registerTokenKeyWork(ctx context.Context, queue *work.Queue, svc *pairing.Service) error {
	m.pushMu.Lock()
	remote, log := m.keyRemote, m.keyLog
	m.pushMu.Unlock()
	keys := m.deps.Access.TokenKeys
	if remote == nil || keys == nil {
		return nil
	}
	share := *svc
	share.KeyRemote = remote
	if err := queue.Handle(ShareTokenKeysKind, func(ctx context.Context, _ work.WorkItem) error {
		return share.ShareTokenKeys(ctx) //nolint:wrapcheck // ShareTokenKeys names the peer it failed on
	}); err != nil {
		return fmt.Errorf("register token key sharing: %w", err)
	}
	// EnqueueNow, not Enqueue: a share still backing off from an
	// unreachable peer would otherwise keep its old due time, and the new
	// key would wait behind it.
	keys.OnRotate(func(ctx context.Context) {
		if err := queue.EnqueueNow(ctx, ShareTokenKeysKind, "share", nil); err != nil {
			log.Warn("queue token key sharing after rotation", "error", err)
		}
	})
	if err := queue.EnqueueNow(ctx, ShareTokenKeysKind, "share", nil); err != nil {
		return fmt.Errorf("queue token key sharing: %w", err)
	}
	return nil
}

// pairingAdministrator refuses a caller who is not an administrator now:
// the principal's admin flag first, then the current credential and
// permissions, as 7.161.26's ServiceTrustResource allows ROLE_ADMIN only.
func (d Deps) pairingAdministrator(ctx context.Context) error {
	p, err := kernel.RequireAdmin(ctx)
	if err != nil {
		return fmt.Errorf("pairing administrator: %w", err)
	}
	if d.Access.Projects == nil || d.Access.Authenticator == nil || d.Access.Authorizer == nil {
		return fmt.Errorf("pairing access contracts are unavailable: %w", kernel.ErrStore)
	}
	if err := d.Access.Projects.Guard(ctx); err != nil {
		return fmt.Errorf("guard pairing administration: %w", err)
	}
	p, err = d.Access.Authenticator.Current(ctx, p)
	if errors.Is(err, kernel.ErrNotFound) {
		return kernel.ErrBadCredentials
	}
	if err != nil {
		return fmt.Errorf("current pairing credential: %w", err)
	}
	decider, err := d.Access.Authorizer.For(ctx, p)
	if err != nil {
		return fmt.Errorf("current pairing permissions: %w", err)
	}
	if decider == nil || !decider.IsAdmin() {
		return kernel.ErrForbidden
	}
	return nil
}

// registerPairingWork registers the periodic nonce pruning and queues its
// item when it is not queued yet, so a restart adds none.
func (m *Module) registerPairingWork(ctx context.Context, queue *work.Queue) error {
	svc, err := m.Pairing(nil)
	if err != nil {
		return err
	}
	store, ok := m.deps.Store.(interface{ WorkQueue() work.WorkQueue })
	if !ok {
		return fmt.Errorf("pairing work queue unavailable: %w", kernel.ErrStore)
	}
	enqueue := func(ctx context.Context) error {
		if err := store.WorkQueue().Enqueue(ctx, PruneNoncesKind, "prune", nil, time.Now()); err != nil {
			return fmt.Errorf("queue pairing nonce pruning: %w", err)
		}
		return nil
	}
	if err := queue.HandleEvery(PruneNoncesKind, PruneNoncesInterval, func(ctx context.Context, _ work.WorkItem) error {
		if _, err := svc.Prune(ctx); err != nil {
			return err //nolint:wrapcheck // Prune names its own error
		}
		// The item is done once it returns; queueing the next keeps the
		// schedule going.
		return enqueue(ctx)
	}); err != nil {
		return fmt.Errorf("register pairing nonce pruning: %w", err)
	}
	if _, err := store.WorkQueue().Get(ctx, PruneNoncesKind, "prune"); errors.Is(err, kernel.ErrNotFound) {
		if err := enqueue(ctx); err != nil {
			return err
		}
	} else if err != nil {
		return fmt.Errorf("read pairing nonce pruning: %w", err)
	}
	if err := m.registerTokenKeyWork(ctx, queue, svc); err != nil {
		return err
	}
	return m.registerProbeWork(ctx, queue, store.WorkQueue(), svc)
}

// registerProbeWork registers the periodic peer status reads once
// OpenLiveness has given the module their transport, and queues their item
// when it is not queued yet, so a restart adds none.
func (m *Module) registerProbeWork(ctx context.Context, queue *work.Queue, items work.WorkQueue, svc *pairing.Service) error {
	m.pushMu.Lock()
	interval := m.probeInterval
	m.pushMu.Unlock()
	if svc.Prober == nil {
		return nil
	}
	enqueue := func(ctx context.Context) error {
		if err := items.Enqueue(ctx, PeerProbeKind, "probe", nil, time.Now()); err != nil {
			return fmt.Errorf("queue peer status reads: %w", err)
		}
		return nil
	}
	if err := queue.HandleEvery(PeerProbeKind, interval, func(ctx context.Context, _ work.WorkItem) error {
		if err := svc.Probe(ctx); err != nil {
			return err //nolint:wrapcheck // Probe names the peer it failed on
		}
		return enqueue(ctx)
	}); err != nil {
		return fmt.Errorf("register peer status reads: %w", err)
	}
	if _, err := items.Get(ctx, PeerProbeKind, "probe"); errors.Is(err, kernel.ErrNotFound) {
		return enqueue(ctx)
	} else if err != nil {
		return fmt.Errorf("read peer status reads: %w", err)
	}
	return nil
}
