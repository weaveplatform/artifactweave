package accessfed

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/core/federated"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/pairing"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// BroadcastKind is the work that asks one target to take a full broadcast:
// to resynchronise the access stream from this instance's snapshot (the
// peer API's POST /streams/access/resync). Its key is the target's name.
// Registration queues it, as does an update that changes what the target
// selects, and a full broadcast that cannot be sent at once. The kind
// string is persisted in work items, so it never changes.
const BroadcastKind = "federation.access-broadcast"

// BroadcastOutcome is what a full broadcast answers (decision 0025).
type BroadcastOutcome int

// The outcomes, with the status AFED-04 answers each with.
const (
	// BroadcastQueued: the broadcast waits behind delivery already in
	// flight, or for the target to become reachable (202).
	BroadcastQueued BroadcastOutcome = iota + 1
	// BroadcastSent: the target was asked for the broadcast and accepted
	// (204).
	BroadcastSent
	// BroadcastCurrent: the target has acknowledged every entry and needs
	// nothing; a pause is ended (304).
	BroadcastCurrent
	// BroadcastIneligible: the target is inactive or selects no entity
	// type, so there is nothing to send (304, 7.x's "not eligible").
	BroadcastIneligible
)

// ErrUnpaired refuses a target whose peer is not paired for
// access-federation; it wraps kernel.ErrInvalid (400).
var ErrUnpaired = fmt.Errorf("the peer is not paired for access-federation: %w", kernel.ErrInvalid)

// Remote asks a target for a full broadcast through the signed peer client
// (adapters/peer's ConfigRemote): federated.ErrUnavailable when no verified
// answer came, *federated.RemoteRefusal for an answer other than 204.
type Remote interface {
	RequestResync(ctx context.Context, peer model.Peer, stream string, forced bool) error
}

// Targets is the Access Federation target service (decision 0025) that
// AFED-04's operations call: register, update, delete, read, validate and
// full broadcast. It authorizes nothing itself beyond Authorize; the
// operations are administrator-only.
type Targets struct {
	Store Store
	// Remote asks targets for broadcasts; without it a full broadcast is
	// always queued.
	Remote Remote
	// Status reads a peer's signed status for Validate.
	Status pairing.StatusRemote
	// Authorize, when set, runs before every operation.
	Authorize func(ctx context.Context) error
	Log       *slog.Logger
	Now       func() time.Time
}

func (s Targets) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

func (s Targets) log() *slog.Logger {
	if s.Log == nil {
		return slog.Default()
	}
	return s.Log
}

func (s Targets) authorize(ctx context.Context) error {
	if s.Authorize == nil {
		return nil
	}
	return s.Authorize(ctx)
}

func (s Targets) tx(ctx context.Context, fn func(context.Context) error) error {
	if err := s.authorize(ctx); err != nil {
		return err
	}
	return s.Store.Tx(ctx, fn) //nolint:wrapcheck // the callbacks name their failures
}

// readTx is tx for an operation that only reads.
func (s Targets) readTx(ctx context.Context, fn func(context.Context) error) error {
	if err := s.authorize(ctx); err != nil {
		return err
	}
	return s.Store.ReadTx(ctx, fn) //nolint:wrapcheck // the callbacks name their failures
}

// List returns every target ordered by name.
func (s Targets) List(ctx context.Context) ([]model.AccessFederationTarget, error) {
	var out []model.AccessFederationTarget
	err := s.readTx(ctx, func(ctx context.Context) error {
		var err error
		if out, err = s.Store.Platform().AccessTargets(ctx); err != nil {
			return fmt.Errorf("access federation targets: %w", err)
		}
		return nil
	})
	return out, err
}

// Get returns one target; kernel.ErrNotFound when there is none.
func (s Targets) Get(ctx context.Context, name string) (model.AccessFederationTarget, error) {
	var out model.AccessFederationTarget
	err := s.readTx(ctx, func(ctx context.Context) error {
		var err error
		out, err = s.Store.Platform().AccessTarget(ctx, name)
		if err != nil {
			return fmt.Errorf("access federation target %s: %w", name, err)
		}
		return nil
	})
	return out, err
}

// validTarget checks what a registration or update sets.
func validTarget(t model.AccessFederationTarget) error {
	if t.Name == "" || t.PeerInstanceID == "" {
		return fmt.Errorf("a target needs a name and a peer: %w", kernel.ErrInvalid)
	}
	seen := map[model.FederatedEntity]bool{}
	for _, e := range t.Entities {
		if !slices.Contains(model.FederatedEntities(), e) || seen[e] {
			return fmt.Errorf("entity type %q is unknown or repeated: %w", e, kernel.ErrInvalid)
		}
		seen[e] = true
	}
	return nil
}

// paired requires peer to be paired for access-federation.
func (s Targets) paired(ctx context.Context, peer string) (model.Peer, error) {
	p, err := s.Store.Peers().Get(ctx, peer)
	if errors.Is(err, kernel.ErrNotFound) || err == nil && !p.Has(model.UseAccessFederation) {
		return model.Peer{}, ErrUnpaired
	}
	if err != nil {
		return model.Peer{}, fmt.Errorf("read peer %s: %w", peer, err)
	}
	return p, nil
}

// Register stores t as a new target and, when it is active, queues its
// first full broadcast, so it starts from this instance's current state.
// ErrUnpaired for a peer not paired for access-federation;
// kernel.ErrConflict when a target of that name, or of that peer, exists;
// kernel.ErrInvalid for a target without a name or with an unknown entity
// type. Created is set now; the pause and broadcast fields start empty.
func (s Targets) Register(ctx context.Context, t model.AccessFederationTarget) (model.AccessFederationTarget, error) {
	if err := validTarget(t); err != nil {
		return model.AccessFederationTarget{}, err
	}
	t.Created, t.PausedAt, t.BroadcastAt = s.now(), time.Time{}, time.Time{}
	err := s.tx(ctx, func(ctx context.Context) error {
		if _, err := s.paired(ctx, t.PeerInstanceID); err != nil {
			return err
		}
		targets, err := s.Store.Platform().AccessTargets(ctx)
		if err != nil {
			return fmt.Errorf("access federation targets: %w", err)
		}
		for _, o := range targets {
			if o.Name == t.Name || o.PeerInstanceID == t.PeerInstanceID {
				return fmt.Errorf("access federation target %s: %w", o.Name, kernel.ErrConflict)
			}
		}
		if err := s.Store.Platform().PutAccessTarget(ctx, t); err != nil {
			return fmt.Errorf("register access federation target %s: %w", t.Name, err)
		}
		if t.Active {
			return s.queue(ctx, t.Name)
		}
		return nil
	})
	if err != nil {
		return model.AccessFederationTarget{}, err
	}
	return t, nil
}

// Update replaces what t.Name's target selects, whether it is active and
// its force_override. The peer cannot change (kernel.ErrInvalid); the
// pause stays as it is. A change of selection or override clears the last
// broadcast, so the target is not current until it takes the new
// selection's snapshot, and on an active target queues a full broadcast,
// so the target gets what it newly selects; entities it no longer selects
// stay on it.
// Reactivation sends what the target missed from its position.
// kernel.ErrNotFound when there is no such target.
func (s Targets) Update(ctx context.Context, t model.AccessFederationTarget) (model.AccessFederationTarget, error) {
	var out model.AccessFederationTarget
	err := s.tx(ctx, func(ctx context.Context) error {
		cur, err := s.Store.Platform().AccessTarget(ctx, t.Name)
		if err != nil {
			return fmt.Errorf("access federation target %s: %w", t.Name, err)
		}
		out, err = s.update(ctx, cur, t)
		return err
	})
	if err != nil {
		return model.AccessFederationTarget{}, err
	}
	return out, nil
}

// update replaces cur with t in the caller's transaction (Update).
func (s Targets) update(ctx context.Context, cur, t model.AccessFederationTarget) (model.AccessFederationTarget, error) {
	if err := validTarget(t); err != nil {
		return model.AccessFederationTarget{}, err
	}
	if cur.PeerInstanceID != t.PeerInstanceID {
		return model.AccessFederationTarget{}, fmt.Errorf("a target's peer cannot change: %w", kernel.ErrInvalid)
	}
	t.Created, t.PausedAt, t.BroadcastAt = cur.Created, cur.PausedAt, cur.BroadcastAt
	if !sameSelection(cur, t) {
		// The last broadcast was of the old selection. Kept, a full
		// broadcast would answer current as soon as the target accepted
		// the new one's request, before it took that snapshot.
		t.BroadcastAt = time.Time{}
	}
	if err := s.Store.Platform().PutAccessTarget(ctx, t); err != nil {
		return model.AccessFederationTarget{}, fmt.Errorf("update access federation target %s: %w", t.Name, err)
	}
	// A target first activated has had no broadcast yet.
	if t.Active && (!sameSelection(cur, t) || cur.BroadcastAt.IsZero()) {
		if err := s.queue(ctx, t.Name); err != nil {
			return model.AccessFederationTarget{}, err
		}
	}
	return t, nil
}

func sameSelection(a, b model.AccessFederationTarget) bool {
	sorted := func(es []model.FederatedEntity) []model.FederatedEntity {
		out := slices.Clone(es)
		slices.Sort(out)
		return out
	}
	return slices.Equal(sorted(a.Entities), sorted(b.Entities)) && a.ForceOverride == b.ForceOverride &&
		slices.Equal(a.GroupFilters.Include, b.GroupFilters.Include) &&
		slices.Equal(a.GroupFilters.Exclude, b.GroupFilters.Exclude) &&
		slices.Equal(a.PermissionFilters.Include, b.PermissionFilters.Include) &&
		slices.Equal(a.PermissionFilters.Exclude, b.PermissionFilters.Exclude)
}

// Delete removes a target: nothing more is sent to it, and what it holds
// stays there. kernel.ErrNotFound when there is none.
func (s Targets) Delete(ctx context.Context, name string) error {
	return s.tx(ctx, func(ctx context.Context) error {
		if err := s.Store.Platform().DeleteAccessTarget(ctx, name); err != nil {
			return fmt.Errorf("delete access federation target %s: %w", name, err)
		}
		return nil
	})
}

// Validate checks that peer can be a target: it is paired for
// access-federation here (ErrUnpaired otherwise), it answers a signed
// status read (federated.ErrUnavailable otherwise), and it holds
// access-federation with this instance as well (ErrUnpaired otherwise).
func (s Targets) Validate(ctx context.Context, peer string) error {
	var p model.Peer
	if err := s.readTx(ctx, func(ctx context.Context) error {
		var err error
		p, err = s.paired(ctx, peer)
		return err
	}); err != nil {
		return err
	}
	if s.Status == nil {
		return fmt.Errorf("no peer status reads: %w", kernel.ErrStore)
	}
	st, err := s.Status.Status(ctx, p, nil)
	if err != nil {
		return fmt.Errorf("%w: %w", federated.ErrUnavailable, err)
	}
	if !slices.Contains(st.UseCases, model.UseAccessFederation) {
		return fmt.Errorf("peer %s does not hold access-federation with this instance: %w", peer, ErrUnpaired)
	}
	return nil
}

// Broadcast runs a full broadcast to name's target (full_broadcast):
//   - a broadcast already queued, or delivery in flight to an active target
//     that is not paused, answers BroadcastQueued, behind it;
//   - a target that has acknowledged every entry since its last broadcast
//     answers BroadcastCurrent, and a pause ends, since it missed nothing;
//   - otherwise, a paused target or one never broadcast to is asked now
//     and answers BroadcastSent once it accepts, or BroadcastQueued when it
//     cannot be reached.
//
// An inactive target, or one that selects no entity type, answers
// BroadcastIneligible and nothing is asked. kernel.ErrNotFound when there
// is no such target; ErrUnpaired once its peer is no longer paired; the
// target's refusal as *federated.RemoteRefusal.
func (s Targets) Broadcast(ctx context.Context, name string) (BroadcastOutcome, error) {
	var (
		requested time.Time
		outcome   BroadcastOutcome
		peer      model.Peer
	)
	err := s.tx(ctx, func(ctx context.Context) error {
		t, err := s.Store.Platform().AccessTarget(ctx, name)
		if err != nil {
			return fmt.Errorf("access federation target %s: %w", name, err)
		}
		if !t.Active || len(t.Entities) == 0 {
			outcome = BroadcastIneligible
			return nil
		}
		if peer, err = s.paired(ctx, t.PeerInstanceID); err != nil {
			return err
		}
		queued, err := s.queued(ctx, name)
		if err != nil {
			return err
		}
		behind, err := s.behind(ctx, t.PeerInstanceID)
		if err != nil {
			return err
		}
		if queued || behind || t.BroadcastAt.IsZero() {
			requested = s.now().UTC().Truncate(time.Microsecond)
			if err := s.Store.Outbox().RequestCursorReset(ctx, peer.InstanceID, model.AccessStream, requested, true); err != nil {
				return fmt.Errorf("authorize full broadcast: %w", err)
			}
		}
		switch {
		case queued:
			outcome = BroadcastQueued
		case !behind && !t.BroadcastAt.IsZero():
			outcome = BroadcastCurrent
			if t.Paused() {
				// It missed nothing, so no snapshot is needed; the stale
				// window starts again from now.
				return s.Store.Platform().ResumeAccessTarget(ctx, name, s.now()) //nolint:wrapcheck // names the target
			}
		case behind && !t.Paused():
			outcome = BroadcastQueued
			return s.queue(ctx, name)
		}
		return nil
	})
	if err != nil || outcome != 0 {
		return outcome, err
	}
	if s.Remote != nil {
		err := s.Remote.RequestResync(ctx, peer, model.AccessStream, true)
		var refusal *federated.RemoteRefusal
		switch {
		case err == nil:
			return BroadcastSent, nil
		case errors.As(err, &refusal) && refusal.Status < http.StatusInternalServerError:
			if clearErr := s.Store.Outbox().CancelCursorReset(ctx, peer.InstanceID, model.AccessStream, requested); clearErr != nil {
				return 0, fmt.Errorf("cancel refused full broadcast: %w", clearErr)
			}
			return 0, fmt.Errorf("full broadcast to %s: %w", name, err)
		}
		s.log().WarnContext(ctx, "access federation target unavailable; its full broadcast is queued",
			"target", name, "error", err)
	}
	if err := s.Store.Tx(ctx, func(ctx context.Context) error { return s.queue(ctx, name) }); err != nil {
		return 0, err //nolint:wrapcheck // queue names the target
	}
	return BroadcastQueued, nil
}

// queue queues name's broadcast in the caller's transaction.
func (s Targets) queue(ctx context.Context, name string) error {
	if err := s.Store.WorkQueue().Enqueue(ctx, BroadcastKind, name, nil, s.now()); err != nil {
		return fmt.Errorf("queue a full broadcast to %s: %w", name, err)
	}
	return nil
}

// queued reports whether name's broadcast waits to be sent; a parked one,
// which the target refused, does not.
func (s Targets) queued(ctx context.Context, name string) (bool, error) {
	it, err := s.Store.WorkQueue().Get(ctx, BroadcastKind, name)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("full broadcast to %s: %w", name, err)
	}
	return it.State != work.WorkParked, nil
}

// behind reports whether peer has not acknowledged the access stream's
// last entry.
func (s Targets) behind(ctx context.Context, peer string) (bool, error) {
	id, err := instance.EnsureID(ctx, s.Store)
	if err != nil {
		return false, fmt.Errorf("stream origin: %w", err)
	}
	head, err := s.Store.Outbox().LastSeq(ctx, id, model.AccessStream)
	if err != nil {
		return false, fmt.Errorf("access stream head: %w", err)
	}
	c, err := s.Store.Outbox().Cursor(ctx, peer, model.AccessStream)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return head > 0, nil
	case err != nil:
		return false, fmt.Errorf("peer %s cursor on the access stream: %w", peer, err)
	}
	return !c.DivergedAt.IsZero() || c.AckedSeq < head, nil
}

// SendBroadcast is BroadcastKind's handler: it asks the target to take a
// full broadcast now. A target removed, deactivated or unpaired since
// completes with nothing asked; an unreachable one is asked again for as
// long as it stays a target (work.ErrUnsettled); its refusal is logged and
// parked (work.ErrPermanent).
func (s Targets) SendBroadcast(ctx context.Context, item work.WorkItem) error {
	t, err := s.Store.Platform().AccessTarget(ctx, item.Key)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("access federation target %s: %w", item.Key, err)
	}
	if !t.Active {
		return nil
	}
	p, err := s.paired(ctx, t.PeerInstanceID)
	if errors.Is(err, ErrUnpaired) {
		return nil
	}
	if err != nil {
		return err
	}
	if s.Remote == nil {
		return fmt.Errorf("%w: no peer client to broadcast to %s", work.ErrUnsettled, t.Name)
	}
	cursor, err := s.Store.Outbox().Cursor(ctx, p.InstanceID, model.AccessStream)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return fmt.Errorf("read broadcast authorization: %w", err)
	}
	err = s.Remote.RequestResync(ctx, p, model.AccessStream, true)
	var refusal *federated.RemoteRefusal
	switch {
	case err == nil:
		return nil
	case errors.As(err, &refusal) && refusal.Status < http.StatusInternalServerError:
		if clearErr := s.Store.Outbox().CancelCursorReset(ctx, p.InstanceID, model.AccessStream, cursor.ResetRequestedAt); clearErr != nil {
			return fmt.Errorf("cancel refused full broadcast: %w", clearErr)
		}
		s.log().ErrorContext(ctx, "access federation target refused a full broadcast",
			"target", t.Name, "status", refusal.Status, "message", refusal.Message)
		return fmt.Errorf("%w: full broadcast to %s: %w", work.ErrPermanent, t.Name, err)
	default:
		s.log().WarnContext(ctx, "access federation target unavailable; its full broadcast is asked again",
			"target", t.Name, "error", err)
		return fmt.Errorf("%w: full broadcast to %s: %w", work.ErrUnsettled, t.Name, err)
	}
}
