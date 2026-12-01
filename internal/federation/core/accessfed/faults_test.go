package accessfed_test

import (
	"context"
	"errors"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/accessfed"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/port"
	streamsync "github.com/weaveplatform/artifactweave/internal/federation/core/sync"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

var errBoom = errors.New("store down")

// faulty fails the one store method named by fail.
type faulty struct {
	store
	fail *string
}

func (f faulty) Platform() port.PlatformStore { return faultyPlatform{f.store.Platform(), f.fail} }
func (f faulty) Peers() port.PeerStore        { return faultyPeers{f.store.Peers(), f.fail} }
func (f faulty) Outbox() outbox.OutboxStore   { return faultyOutbox{f.store.Outbox(), f.fail} }
func (f faulty) WorkQueue() work.WorkQueue    { return faultyQueue{f.store.WorkQueue(), f.fail} }

type faultyPlatform struct {
	port.PlatformStore
	fail *string
}

func (p faultyPlatform) err(name string) error {
	if *p.fail == name {
		return errBoom
	}
	return nil
}

func (p faultyPlatform) AccessTargets(ctx context.Context) ([]model.AccessFederationTarget, error) {
	if err := p.err("AccessTargets"); err != nil {
		return nil, err
	}
	return p.PlatformStore.AccessTargets(ctx) //nolint:wrapcheck // the fault fixture
}

func (p faultyPlatform) AccessTarget(ctx context.Context, name string) (model.AccessFederationTarget, error) {
	if err := p.err("AccessTarget"); err != nil {
		return model.AccessFederationTarget{}, err
	}
	return p.PlatformStore.AccessTarget(ctx, name) //nolint:wrapcheck // the fault fixture
}

func (p faultyPlatform) PutAccessTarget(ctx context.Context, t model.AccessFederationTarget) error {
	if err := p.err("PutAccessTarget"); err != nil {
		return err
	}
	return p.PlatformStore.PutAccessTarget(ctx, t) //nolint:wrapcheck // the fault fixture
}

func (p faultyPlatform) DeleteAccessTarget(ctx context.Context, name string) error {
	if err := p.err("DeleteAccessTarget"); err != nil {
		return err
	}
	return p.PlatformStore.DeleteAccessTarget(ctx, name) //nolint:wrapcheck // the fault fixture
}

func (p faultyPlatform) PauseAccessTarget(ctx context.Context, name string, at time.Time) error {
	if err := p.err("PauseAccessTarget"); err != nil {
		return err
	}
	return p.PlatformStore.PauseAccessTarget(ctx, name, at) //nolint:wrapcheck // the fault fixture
}

func (p faultyPlatform) ResumeAccessTarget(ctx context.Context, name string, at time.Time) error {
	if err := p.err("ResumeAccessTarget"); err != nil {
		return err
	}
	return p.PlatformStore.ResumeAccessTarget(ctx, name, at) //nolint:wrapcheck // the fault fixture
}

func (p faultyPlatform) PutAccessSource(ctx context.Context, s model.AccessFederationSource) error {
	if err := p.err("PutAccessSource"); err != nil {
		return err
	}
	return p.PlatformStore.PutAccessSource(ctx, s) //nolint:wrapcheck // the fault fixture
}

func (p faultyPlatform) AccessSource(ctx context.Context, origin string) (model.AccessFederationSource, error) {
	if err := p.err("AccessSource"); err != nil {
		return model.AccessFederationSource{}, err
	}
	return p.PlatformStore.AccessSource(ctx, origin) //nolint:wrapcheck // the fault fixture
}

func (p faultyPlatform) HoldIdentityChange(ctx context.Context, h model.HeldIdentityChange) error {
	if err := p.err("HoldIdentityChange"); err != nil {
		return err
	}
	return p.PlatformStore.HoldIdentityChange(ctx, h) //nolint:wrapcheck // the fault fixture
}

func (p faultyPlatform) ReleaseIdentityChange(ctx context.Context, origin, entity, key string) error {
	if err := p.err("ReleaseIdentityChange"); err != nil {
		return err
	}
	return p.PlatformStore.ReleaseIdentityChange(ctx, origin, entity, key) //nolint:wrapcheck // the fault fixture
}

func (p faultyPlatform) HeldIdentityChanges(ctx context.Context, origin string) ([]model.HeldIdentityChange, error) {
	if err := p.err("HeldIdentityChanges"); err != nil {
		return nil, err
	}
	return p.PlatformStore.HeldIdentityChanges(ctx, origin) //nolint:wrapcheck // the fault fixture
}

type faultyPeers struct {
	port.PeerStore
	fail *string
}

func (p faultyPeers) Get(ctx context.Context, id string) (model.Peer, error) {
	if *p.fail == "Peers.Get" {
		return model.Peer{}, errBoom
	}
	return p.PeerStore.Get(ctx, id) //nolint:wrapcheck // the fault fixture
}

func (p faultyPeers) List(ctx context.Context, f port.PeerFilter) ([]model.Peer, error) {
	if *p.fail == "Peers.List" {
		return nil, errBoom
	}
	return p.PeerStore.List(ctx, f) //nolint:wrapcheck // the fault fixture
}

type faultyOutbox struct {
	outbox.OutboxStore
	fail *string
}

func (o faultyOutbox) Cursor(ctx context.Context, peer, stream string) (outbox.PeerCursor, error) {
	if *o.fail == "Cursor" {
		return outbox.PeerCursor{}, errBoom
	}
	return o.OutboxStore.Cursor(ctx, peer, stream) //nolint:wrapcheck // the fault fixture
}

func (o faultyOutbox) LastSeq(ctx context.Context, origin, stream string) (int64, error) {
	if *o.fail == "LastSeq" {
		return 0, errBoom
	}
	return o.OutboxStore.LastSeq(ctx, origin, stream) //nolint:wrapcheck // the fault fixture
}

type faultyQueue struct {
	work.WorkQueue
	fail *string
}

func (q faultyQueue) Enqueue(ctx context.Context, kind, key string, payload []byte, now time.Time) error {
	if *q.fail == "Enqueue" {
		return errBoom
	}
	return q.WorkQueue.Enqueue(ctx, kind, key, payload, now) //nolint:wrapcheck // the fault fixture
}

func (q faultyQueue) Get(ctx context.Context, kind, key string) (work.WorkItem, error) {
	if *q.fail == "WorkQueue.Get" {
		return work.WorkItem{}, errBoom
	}
	return q.WorkQueue.Get(ctx, kind, key) //nolint:wrapcheck // the fault fixture
}

// TestUnitAccessStreamReturnsStoreFailures checks that a failing store
// read or write fails the operation rather than being taken for "none".
func TestUnitAccessStreamReturnsStoreFailures(t *testing.T) {
	w, src, dst := twoNodes(t)
	src.register(model.AccessFederationTarget{Name: "dr", PeerInstanceID: dst.id, Active: true, Entities: all()})
	w.settle(t)
	src.write(group("devs"))
	ctx := t.Context()
	// A held pending change from src, so retry and LocalItems read held.
	if err := dst.store.Platform().HoldIdentityChange(ctx, model.HeldIdentityChange{
		Origin: src.id, Entity: "users", Key: "ana", Reason: model.HoldPending, Change: must(jsonOf(user("ana", "devs"))), Held: t0,
	}); err != nil {
		t.Fatal(err)
	}
	if err := dst.store.Platform().PutAccessSource(ctx, model.AccessFederationSource{Origin: src.id, Entities: all()}); err != nil {
		t.Fatal(err)
	}

	third := w.add(t)
	pair(t, src, third)
	var fail string
	s := src.kind
	s.Store = faulty{src.store, &fail}
	d := dst.kind
	d.Store = faulty{dst.store, &fail}
	tg := src.targets
	tg.Store = faulty{src.store, &fail}
	dstPeer := must(src.store.Peers().Get(ctx, dst.id))
	entry := func(c accessapi.IdentityChange) outbox.OutboxEntry {
		return outbox.OutboxEntry{Origin: src.id, Stream: model.AccessStream, Seq: 99, EventType: accessfed.EventChange, Payload: must(jsonOf(c))}
	}
	staleKind := s
	staleKind.Now = func() time.Time { return t0.Add(time.Hour) }

	cases := map[string][]func() error{
		"AccessTargets": {
			func() error { _, err := s.Recipients(ctx, model.AccessStream); return err },
			func() error { _, err := s.AllowsStream(ctx, model.AccessStream, dstPeer, streamsync.Send); return err },
			func() error { return s.IdentityChanged(ctx, group("x")) },
			func() error {
				_, err := s.SelectEntries(ctx, model.AccessStream, dst.id, nil)
				return err
			},
			func() error {
				_, err := tg.Register(ctx, model.AccessFederationTarget{Name: "n", PeerInstanceID: dst.id})
				return err
			},
			func() error { _, err := tg.List(ctx); return err },
		},
		"Peers.List": {
			func() error { _, err := s.Subscribers(ctx, model.AccessStream); return err },
			func() error { _, err := tg.Peer(ctx, dstPeer.BaseURL); return err },
			func() error { _, err := tg.URLs(ctx); return err },
		},
		"Peers.Get": {
			func() error { _, err := staleKind.Paused(ctx, model.AccessStream, dst.id); return err },
			func() error { _, err := tg.Broadcast(ctx, "dr"); return err },
			func() error { _, err := tg.Patch(ctx, "dr", accessfed.Patch{URL: &dstPeer.BaseURL}); return err },
		},
		"Cursor": {
			func() error { _, err := staleKind.Paused(ctx, model.AccessStream, dst.id); return err },
			func() error { _, err := tg.Broadcast(ctx, "dr"); return err },
		},
		"LastSeq":           {func() error { _, err := tg.Broadcast(ctx, "dr"); return err }},
		"WorkQueue.Get":     {func() error { _, err := tg.Broadcast(ctx, "dr"); return err }},
		"PauseAccessTarget": {func() error { _, err := staleKind.Paused(ctx, model.AccessStream, dst.id); return err }},
		"ResumeAccessTarget": {func() error {
			return s.SnapshotTaken(ctx, model.AccessStream, dst.id)
		}},
		"AccessTarget": {
			func() error { _, err := tg.Get(ctx, "dr"); return err },
			func() error { _, err := tg.Update(ctx, src.target("dr")); return err },
			func() error { _, err := tg.Patch(ctx, "dr", accessfed.Patch{}); return err },
			func() error { _, err := tg.Broadcast(ctx, "dr"); return err },
			func() error { return tg.SendBroadcast(ctx, work.WorkItem{Key: "dr"}) },
		},
		"PutAccessTarget": {
			func() error {
				_, err := tg.Register(ctx, model.AccessFederationTarget{Name: "n", PeerInstanceID: third.id})
				return err
			},
			func() error { _, err := tg.Update(ctx, src.target("dr")); return err },
			func() error { _, err := tg.Patch(ctx, "dr", accessfed.Patch{}); return err },
		},
		"DeleteAccessTarget": {func() error { return tg.Delete(ctx, "dr") }},
		"Enqueue": {func() error {
			cur := src.target("dr")
			cur.Entities = []model.FederatedEntity{model.EntityUsers}
			_, err := tg.Update(ctx, cur)
			return err
		}},
		"PutAccessSource": {func() error {
			return d.Reconcile(ctx, src.id, model.AccessStream, model.SnapshotEntry{Key: "!selection", Payload: []byte("{}")}, true)
		}},
		"AccessSource": {func() error { return d.Discard(ctx, src.id, model.AccessStream, "1/groups/devs") }},
		"ReleaseIdentityChange": {
			func() error { return d.Discard(ctx, src.id, model.AccessStream, "1/groups/devs") },
			func() error { return d.Apply(ctx, entry(group("g1")), false) },
		},
		"HoldIdentityChange": {func() error { return d.Apply(ctx, entry(user("bob", "nope")), false) }},
		"HeldIdentityChanges": {
			func() error { return d.Apply(ctx, entry(group("g2")), false) },
			func() error { _, err := d.LocalItems(ctx, src.id, model.AccessStream, "", 10); return err },
		},
	}
	for name, calls := range cases {
		fail = name
		for i, call := range calls {
			if err := call(); !errors.Is(err, errBoom) {
				t.Errorf("%s call %d: %v, want the store failure", name, i, err)
			}
		}
	}
	fail = ""

	// The identity store failing fails a removal rather than keeping it.
	dst.identity.fail = errBoom
	if err := d.Discard(ctx, src.id, model.AccessStream, "1/groups/devs"); !errors.Is(err, errBoom) {
		t.Errorf("discard: %v, want the identity store's failure", err)
	}
}
