package accessfed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/port"
	streamsync "github.com/weaveplatform/artifactweave/internal/federation/core/sync"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// EventChange is the event type of an access stream entry: one identity
// change, an accessapi.IdentityChange as its payload. The string is on the
// wire and in every source's outbox, so it never changes.
const EventChange = "identity.change"

// Store is what the access stream and the target service read and write,
// in the transaction their context carries.
type Store interface {
	tx.Runner
	tx.ReadRunner
	Peers() port.PeerStore
	Platform() port.PlatformStore
	Outbox() outbox.OutboxStore
	WorkQueue() work.WorkQueue
	Instance() instance.InstanceStore
}

// Stream is the access stream kind (decision 0025, Access Federation):
// one stream, "access", that carries this instance's identity changes to
// its registered targets, each its own selection, and applies the
// changes its sources send it with the source as authority.
type Stream struct {
	Store  Store
	Engine *streamsync.Engine
	// Identity applies received changes and lists this instance's entities
	// (the access module's IdentityApplier).
	Identity accessapi.IdentityApplier
	// StaleAfter is the stale window: an active target unseen for longer
	// is paused until a full broadcast. Zero never pauses.
	StaleAfter time.Duration
	Log        *slog.Logger
	Now        func() time.Time
}

var (
	_ streamsync.Kind             = Stream{}
	_ streamsync.Pauser           = Stream{}
	_ streamsync.Recipients       = Stream{}
	_ streamsync.Selector         = Stream{}
	_ streamsync.SnapshotProvider = Stream{}
	_ streamsync.Reconciler       = Stream{}
	_ accessapi.IdentityFeed      = Stream{}
)

func (s Stream) log() *slog.Logger {
	if s.Log == nil {
		return slog.Default()
	}
	return s.Log
}

func (s Stream) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

// Name is the stream kind's name, which is also its one stream.
func (Stream) Name() string { return string(model.StreamAccess) }

// UseCases is access-federation, either way: which way a pair exchanges
// the stream is the source's registration of a target, not the trust.
func (Stream) UseCases(streamsync.Direction) []model.UseCase {
	return []model.UseCase{model.UseAccessFederation}
}

// Streams is the one access stream.
func (Stream) Streams(context.Context) ([]string, error) {
	return []string{model.AccessStream}, nil
}

// Subscribers are the peers paired for access-federation: each may be a
// source this instance receives from, and the registered targets among
// them are the Recipients it sends to.
func (s Stream) Subscribers(ctx context.Context, stream string) ([]string, error) {
	if stream != model.AccessStream {
		return nil, nil
	}
	peers, err := s.Store.Peers().List(ctx, port.PeerFilter{UseCase: model.UseAccessFederation})
	if err != nil {
		return nil, fmt.Errorf("access-federation peers: %w", err)
	}
	out := make([]string, 0, len(peers))
	for _, p := range peers {
		out = append(out, p.InstanceID)
	}
	return out, nil
}

// Recipients are the registered targets, active or not: an inactive target
// is sent nothing, but what it has not received is kept for it within the
// retention window, so a reactivated target catches up from its position.
func (s Stream) Recipients(ctx context.Context, stream string) ([]string, error) {
	if stream != model.AccessStream {
		return nil, nil
	}
	targets, err := s.Store.Platform().AccessTargets(ctx)
	if err != nil {
		return nil, fmt.Errorf("access federation targets: %w", err)
	}
	out := make([]string, 0, len(targets))
	for _, t := range targets {
		out = append(out, t.PeerInstanceID)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// AllowsStream sends the stream, events and snapshots alike, only to an
// active registered target, and receives it from any access-federation
// peer: a target does not know it is one until its source sends to it.
func (s Stream) AllowsStream(ctx context.Context, stream string, p model.Peer, d streamsync.Direction) (bool, error) {
	if stream != model.AccessStream {
		return false, nil
	}
	if d == streamsync.Receive {
		return true, nil
	}
	t, ok, err := s.target(ctx, p.InstanceID)
	return ok && t.Active, err
}

// target is the registered target of peer.
func (s Stream) target(ctx context.Context, peer string) (model.AccessFederationTarget, bool, error) {
	targets, err := s.Store.Platform().AccessTargets(ctx)
	if err != nil {
		return model.AccessFederationTarget{}, false, fmt.Errorf("access federation targets: %w", err)
	}
	for _, t := range targets {
		if t.PeerInstanceID == peer {
			return t, true, nil
		}
	}
	return model.AccessFederationTarget{}, false, nil
}

// Paused stops sending to a target that has stayed silent beyond the stale
// window, and keeps it stopped until a full broadcast's snapshot ends the
// pause (SnapshotTaken), however soon it answers again: what it missed
// while silent may already be pruned, and only the snapshot restores the
// source's state on it. Silent means no verified status answer (the peer
// record's last-seen time), no acknowledged push and no broadcast within
// the window, counted from its registration.
func (s Stream) Paused(ctx context.Context, stream, peer string) (bool, error) {
	t, ok, err := s.target(ctx, peer)
	if err != nil || !ok || stream != model.AccessStream {
		return false, err
	}
	if t.Paused() {
		return true, nil
	}
	if s.StaleAfter <= 0 {
		return false, nil
	}
	last := latest(t.Created, t.BroadcastAt)
	p, err := s.Store.Peers().Get(ctx, peer)
	switch {
	case err == nil:
		last = latest(last, p.LastSeen)
	case !errors.Is(err, kernel.ErrNotFound):
		return false, fmt.Errorf("read peer %s: %w", peer, err)
	}
	c, err := s.Store.Outbox().Cursor(ctx, peer, stream)
	switch {
	case err == nil:
		last = latest(last, c.LastSent)
	case !errors.Is(err, kernel.ErrNotFound):
		return false, fmt.Errorf("peer %s cursor on %s: %w", peer, stream, err)
	}
	now := s.now()
	if now.Sub(last) <= s.StaleAfter {
		return false, nil
	}
	if err := s.Store.Platform().PauseAccessTarget(ctx, t.Name, now); err != nil {
		return false, fmt.Errorf("pause access federation target %s: %w", t.Name, err)
	}
	s.log().WarnContext(ctx, "access federation target paused: silent beyond the stale window; a full broadcast resumes it",
		"target", t.Name, "peer", peer, "last_seen", last, "stale_after", s.StaleAfter)
	return true, nil
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// References is always false: identity changes carry no content.
func (Stream) References(context.Context, string, string) (bool, error) { return false, nil }

// Publish has nothing to publish: no entry waits for content.
func (Stream) Publish(context.Context, string, string, int64) error { return nil }

// Pending is always empty, as Publish.
func (Stream) Pending(context.Context, string, string) ([]int64, error) { return nil, nil }

// IdentityChanged is the producer (accessapi.IdentityFeed): inside the
// change's transaction it appends the change to the access stream when a
// registered target selects its entity type. Which targets receive it, and
// rewritten how, is decided as it is sent (SelectEntries), so a target's
// selection takes effect from its next dispatch.
func (s Stream) IdentityChanged(ctx context.Context, c accessapi.IdentityChange) error {
	targets, err := s.Store.Platform().AccessTargets(ctx)
	if err != nil {
		return fmt.Errorf("access federation targets: %w", err)
	}
	if !slices.ContainsFunc(targets, func(t model.AccessFederationTarget) bool { return selectorOfTarget(t).types[c.Entity] }) {
		return nil
	}
	payload, err := json.Marshal(c)
	if err != nil {
		return fmt.Errorf("encode %s %q: %w", c.Entity, c.Key, err)
	}
	if _, err := s.Engine.Append(ctx, outbox.OutboxEntry{
		Stream: model.AccessStream, EventType: EventChange, Payload: payload,
	}); err != nil {
		return err //nolint:wrapcheck // the engine names the stream
	}
	return nil
}

// Apply applies a source's change, never overriding: only a full
// broadcast to a target registered with force_override replaces the
// target's own entities. A change that names an entity not here yet is
// held and applied once a later change brings it; one that conflicts with
// an entity that is not the source's is held as a conflict, the target's
// entity kept and the conflict logged; an entry that cannot be read is
// skipped, as an unknown event type is, rather than stopping the stream.
func (s Stream) Apply(ctx context.Context, e outbox.OutboxEntry, _ bool) error {
	if e.Stream != model.AccessStream || e.EventType != EventChange {
		return nil
	}
	var w wireChange
	if err := json.Unmarshal(e.Payload, &w); err != nil {
		s.log().WarnContext(ctx, "access stream entry skipped: unreadable payload",
			"origin", e.Origin, "seq", e.Seq)
		return nil
	}
	return s.apply(ctx, e.Origin, w.IdentityChange, false)
}

// wireChange is an entry's or a snapshot item's payload: the change and,
// in a snapshot sent to a target registered with force_override, the
// override.
type wireChange struct {
	accessapi.IdentityChange
	Override bool `json:"override,omitempty"`
}

// apply applies c from origin and then the changes held from origin that
// it may have unblocked.
func (s Stream) apply(ctx context.Context, origin string, c accessapi.IdentityChange, override bool) error {
	err := s.Identity.Apply(ctx, accessapi.IdentityApply{Origin: origin, Change: c, Override: override})
	switch {
	case errors.Is(err, accessapi.ErrIdentityPending):
		return s.hold(ctx, origin, c, override, model.HoldPending, err)
	case errors.Is(err, accessapi.ErrIdentityConflict):
		s.log().WarnContext(ctx, "access federation conflict: the target keeps its own entity",
			"origin", origin, "entity", c.Entity, "key", c.Key)
		return s.hold(ctx, origin, c, override, model.HoldConflict, err)
	case errors.Is(err, kernel.ErrInvalid):
		s.log().WarnContext(ctx, "access stream change skipped: invalid",
			"origin", origin, "entity", c.Entity, "key", c.Key, "error", err)
	case err != nil:
		return fmt.Errorf("apply %s %q from %s: %w", c.Entity, c.Key, origin, err)
	}
	if err := s.release(ctx, origin, c.Entity, c.Key); err != nil {
		return err
	}
	return s.retry(ctx, origin)
}

func (s Stream) hold(
	ctx context.Context, origin string, c accessapi.IdentityChange, override bool, why model.HoldReason, cause error,
) error {
	b, err := json.Marshal(wireChange{IdentityChange: c, Override: override})
	if err != nil {
		return fmt.Errorf("encode %s %q: %w", c.Entity, c.Key, err)
	}
	if err := s.Store.Platform().HoldIdentityChange(ctx, model.HeldIdentityChange{
		Origin: origin, Entity: string(c.Entity), Key: c.Key, Reason: why, Override: override, Change: b,
		Message: cause.Error(), Held: s.now(),
	}); err != nil {
		return fmt.Errorf("hold %s %q from %s: %w", c.Entity, c.Key, origin, err)
	}
	return nil
}

func (s Stream) release(ctx context.Context, origin string, entity accessapi.IdentityEntity, key string) error {
	if err := s.Store.Platform().ReleaseIdentityChange(ctx, origin, string(entity), key); err != nil {
		return fmt.Errorf("release %s %q from %s: %w", entity, key, origin, err)
	}
	return nil
}

// retry applies origin's pending changes in dependency order until a pass
// applies none, so a chain of references held on each other settles at
// once. A conflict stays held as one; a change that is no longer valid is
// dropped.
func (s Stream) retry(ctx context.Context, origin string) error {
	for {
		held, err := s.Store.Platform().HeldIdentityChanges(ctx, origin)
		if err != nil {
			return fmt.Errorf("changes held from %s: %w", origin, err)
		}
		held = slices.DeleteFunc(held, func(h model.HeldIdentityChange) bool { return h.Reason != model.HoldPending })
		slices.SortStableFunc(held, func(a, b model.HeldIdentityChange) int {
			return entityIndex(accessapi.IdentityEntity(a.Entity)) - entityIndex(accessapi.IdentityEntity(b.Entity))
		})
		progress := false
		for _, h := range held {
			var w wireChange
			if err := json.Unmarshal(h.Change, &w); err != nil {
				return fmt.Errorf("held %s %q from %s: %w", h.Entity, h.Key, origin, err)
			}
			err := s.Identity.Apply(ctx, accessapi.IdentityApply{Origin: origin, Change: w.IdentityChange, Override: h.Override})
			switch {
			case errors.Is(err, accessapi.ErrIdentityPending):
				continue
			case errors.Is(err, accessapi.ErrIdentityConflict):
				if err := s.hold(ctx, origin, w.IdentityChange, h.Override, model.HoldConflict, err); err != nil {
					return err
				}
				continue
			case err != nil && !errors.Is(err, kernel.ErrInvalid):
				return fmt.Errorf("apply held %s %q from %s: %w", h.Entity, h.Key, origin, err)
			}
			if err := s.release(ctx, origin, w.Entity, w.Key); err != nil {
				return err
			}
			progress = true
		}
		if !progress {
			return nil
		}
	}
}
