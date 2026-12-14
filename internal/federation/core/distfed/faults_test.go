package distfed_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/core/distfed"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/port"
	streamsync "github.com/weaveplatform/artifactweave/internal/federation/core/sync"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
)

var errBoom = errors.New("store down")

// faulty fails the one store method named by fail.
type faulty struct {
	store
	fail string
}

func (f faulty) err(name string) error {
	if f.fail == name {
		return errBoom
	}
	return nil
}

func (f faulty) DistributionStreams() port.DistributionStreamStore {
	return faultyStreams{f.store.DistributionStreams(), f}
}
func (f faulty) Outbox() outbox.OutboxStore      { return faultyOutbox{f.store.Outbox(), f} }
func (f faulty) Peers() port.PeerStore           { return faultyPeers{f.store.Peers(), f} }
func (f faulty) Resyncs() port.StreamResyncStore { return faultyResyncs{f.store.Resyncs(), f} }

type faultyStreams struct {
	port.DistributionStreamStore
	f faulty
}

func (s faultyStreams) Register(ctx context.Context, j model.DistributionJob) error {
	if err := s.f.err("Register"); err != nil {
		return err
	}
	return s.DistributionStreamStore.Register(ctx, j) //nolint:wrapcheck // the fault fixture
}

func (s faultyStreams) Get(ctx context.Context, stream string) (model.DistributionJob, error) {
	if err := s.f.err("Get"); err != nil {
		return model.DistributionJob{}, err
	}
	return s.DistributionStreamStore.Get(ctx, stream) //nolint:wrapcheck // the fault fixture
}

func (s faultyStreams) Lock(ctx context.Context, stream string) (model.DistributionJob, error) {
	if err := s.f.err("Get"); err != nil {
		return model.DistributionJob{}, err
	}
	return s.DistributionStreamStore.Lock(ctx, stream) //nolint:wrapcheck // the fault fixture
}

func (s faultyStreams) List(ctx context.Context) ([]model.DistributionJob, error) {
	if err := s.f.err("List"); err != nil {
		return nil, err
	}
	return s.DistributionStreamStore.List(ctx) //nolint:wrapcheck // the fault fixture
}

func (s faultyStreams) Close(ctx context.Context, stream string) error {
	if err := s.f.err("Close"); err != nil {
		return err
	}
	return s.DistributionStreamStore.Close(ctx, stream) //nolint:wrapcheck // the fault fixture
}

func (s faultyStreams) Touch(ctx context.Context, stream string, at time.Time) error {
	if err := s.f.err("Touch"); err != nil {
		return err
	}
	return s.DistributionStreamStore.Touch(ctx, stream, at) //nolint:wrapcheck // the fault fixture
}

func (s faultyStreams) Delete(ctx context.Context, stream string) error {
	if err := s.f.err("Delete"); err != nil {
		return err
	}
	return s.DistributionStreamStore.Delete(ctx, stream) //nolint:wrapcheck // the fault fixture
}

type faultyOutbox struct {
	outbox.OutboxStore
	f faulty
}

func (o faultyOutbox) Applied(ctx context.Context, origin, stream string) (outbox.AppliedMarker, error) {
	if err := o.f.err("Applied"); err != nil {
		return outbox.AppliedMarker{}, err
	}
	return o.OutboxStore.Applied(ctx, origin, stream) //nolint:wrapcheck // the fault fixture
}

func (o faultyOutbox) Read(ctx context.Context, origin, stream string, after int64, limit int) ([]outbox.OutboxEntry, error) {
	if err := o.f.err("Read"); err != nil {
		return nil, err
	}
	return o.OutboxStore.Read(ctx, origin, stream, after, limit) //nolint:wrapcheck // the fault fixture
}

func (o faultyOutbox) LastSeq(ctx context.Context, origin, stream string) (int64, error) {
	if err := o.f.err("LastSeq"); err != nil {
		return 0, err
	}
	return o.OutboxStore.LastSeq(ctx, origin, stream) //nolint:wrapcheck // the fault fixture
}

func (o faultyOutbox) Cursor(ctx context.Context, peer, stream string) (outbox.PeerCursor, error) {
	if err := o.f.err("Cursor"); err != nil {
		return outbox.PeerCursor{}, err
	}
	return o.OutboxStore.Cursor(ctx, peer, stream) //nolint:wrapcheck // the fault fixture
}

func (o faultyOutbox) Withhold(ctx context.Context, origin, stream string, after int64) (int64, error) {
	if err := o.f.err("Withhold"); err != nil {
		return 0, err
	}
	return o.OutboxStore.Withhold(ctx, origin, stream, after) //nolint:wrapcheck // the fault fixture
}

func (o faultyOutbox) DeleteStream(ctx context.Context, stream string) error {
	if err := o.f.err("DeleteStream"); err != nil {
		return err
	}
	return o.OutboxStore.DeleteStream(ctx, stream) //nolint:wrapcheck // the fault fixture
}

type faultyPeers struct {
	port.PeerStore
	f faulty
}

func (p faultyPeers) Get(ctx context.Context, id string) (model.Peer, error) {
	if err := p.f.err("PeerGet"); err != nil {
		return model.Peer{}, err
	}
	return p.PeerStore.Get(ctx, id) //nolint:wrapcheck // the fault fixture
}

func (p faultyPeers) List(ctx context.Context, f port.PeerFilter) ([]model.Peer, error) {
	if err := p.f.err("PeerList"); err != nil {
		return nil, err
	}
	return p.PeerStore.List(ctx, f) //nolint:wrapcheck // the fault fixture
}

type faultyResyncs struct {
	port.StreamResyncStore
	f faulty
}

func (r faultyResyncs) Get(ctx context.Context, origin, receiver, stream string) (model.StreamResync, error) {
	if err := r.f.err("ResyncGet"); err != nil {
		return model.StreamResync{}, err
	}
	return r.StreamResyncStore.Get(ctx, origin, receiver, stream) //nolint:wrapcheck // the fault fixture
}

// failing is n's kind and transport over a store that fails name.
func failing(n *node, name string) (distfed.Stream, distfed.Transport) {
	k := n.kind
	k.Store = faulty{store: n.store, fail: name}
	return k, distfed.Transport{Stream: k}
}

func wantErr(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, errBoom) {
		t.Errorf("%s: %v, want the store's failure", what, err)
	}
}

// delivered is a source and an edge with one job delivered and its status
// acknowledged.
func delivered(t *testing.T) (*world, *node, *node, string) {
	t.Helper()
	w, src, edge := cluster(t)
	stream := src.open(1, edge, releasesapi.PriorityLow)
	src.fill(stream, "content")
	w.settle(t)
	return w, src, edge, stream
}

// TestUnitDistributionStoreFaults: every store failure the kind, its
// transport and Retire meet is returned, never taken for an answer.
func TestUnitDistributionStoreFaults(t *testing.T) {
	ctx := t.Context()
	entry := must(releasesapi.NewEntry(releasesapi.EntryManifest, releasesapi.ManifestEntry{V: 1}))

	t.Run("registrations", func(t *testing.T) {
		_, src, edge, stream := delivered(t)
		k, tr := failing(src, "List")
		_, err := k.Streams(ctx)
		wantErr(t, "Streams", err)
		wantErr(t, "Retire", k.Retire(ctx))

		k, tr = failing(src, "Get")
		peer := must(src.store.Peers().Get(ctx, edge.id))
		_, err = k.Subscribers(ctx, stream)
		wantErr(t, "Subscribers", err)
		_, err = k.Recipients(ctx, stream)
		wantErr(t, "Recipients", err)
		_, err = k.AllowsStream(ctx, stream, peer, streamsync.Send)
		wantErr(t, "AllowsStream", err)
		wantErr(t, "Apply", k.Apply(ctx, outbox.OutboxEntry{Stream: stream, Origin: edge.id, EventType: releasesapi.EntryStatus}, true))
		wantErr(t, "Append", tr.Append(ctx, stream, entry))
		wantErr(t, "Cancel", tr.Cancel(ctx, stream))
		_, _, err = tr.Progress(ctx, stream)
		wantErr(t, "Progress", err)
		wantErr(t, "Retire", k.Retire(ctx))
		if p := distfed.Priority(k.Store)(ctx, stream); p != releasesapi.PriorityLow {
			t.Errorf("priority on a failed read %d", p)
		}

		k, tr = failing(src, "Register")
		_, err = tr.Open(ctx, 2, edge.id, 0)
		wantErr(t, "Open", err)
		ke, _ := failing(edge, "Register")
		wantErr(t, "Apply of a first entry", ke.Apply(ctx, outbox.OutboxEntry{
			Stream: model.DistributionStream(5, edge.id), Origin: src.id, EventType: releasesapi.EntryManifest,
		}, true))

		_, tr = failing(src, "Close")
		wantErr(t, "Close", tr.Close(ctx, stream))
		wantErr(t, "Cancel", tr.Cancel(ctx, stream))
		_ = k
	})

	t.Run("cancelled source", func(t *testing.T) {
		_, src, _, stream := cancelled(t)
		for _, name := range []string{"Applied", "LastSeq", "Cursor"} {
			k, _ := failing(src, name)
			wantErr(t, "Retire "+name, k.Retire(ctx))
		}
		if len(src.jobs()) != 1 {
			t.Fatalf("forgot %s on a failed read", stream)
		}
	})

	t.Run("source reads", func(t *testing.T) {
		_, src, edge, stream := delivered(t)
		k, tr := failing(src, "Read")
		_, err := k.References(ctx, stream, src.put("content"))
		wantErr(t, "References", err)
		k, tr = failing(src, "LastSeq")
		_, err = tr.Open(ctx, 2, edge.id, 0)
		wantErr(t, "Open", err)
		_, tr = failing(src, "Cursor")
		_, _, err = tr.Progress(ctx, stream)
		wantErr(t, "Progress", err)
		wantErr(t, "Cancel", tr.Cancel(ctx, stream))
		_, tr = failing(src, "Withhold")
		wantErr(t, "Cancel", tr.Cancel(ctx, stream))
		_, tr = failing(src, "Touch")
		wantErr(t, "Cancel", tr.Cancel(ctx, stream))
		_, tr = failing(src, "PeerGet")
		_, err = tr.Open(ctx, 2, edge.id, 0)
		wantErr(t, "Open", err)
		k, _ = failing(src, "PeerGet")
		wantErr(t, "Retire", k.Retire(ctx))
		k, _ = failing(src, "ResyncGet")
		wantErr(t, "Retire", k.Retire(ctx))
		ke, _ := failing(edge, "PeerList")
		_, err = ke.Subscribers(ctx, model.DistributionStream(8, edge.id))
		wantErr(t, "Subscribers of an awaited stream", err)
	})

	t.Run("edge retire", func(t *testing.T) {
		for _, name := range []string{"LastSeq", "Cursor", "Close"} {
			_, _, edge, _ := delivered(t)
			k, _ := failing(edge, name)
			wantErr(t, "Retire "+name, k.Retire(ctx))
		}
		for _, name := range []string{"Read", "Delete", "DeleteStream"} {
			_, _, edge, _ := delivered(t)
			if err := edge.kind.Retire(ctx); err != nil {
				t.Fatal(err)
			}
			if err := edge.engine.Prune(ctx); err != nil {
				t.Fatal(err)
			}
			k, _ := failing(edge, name)
			wantErr(t, "Retire "+name, k.Retire(ctx))
		}
		_, _, edge, _ := delivered(t)
		if err := edge.kind.Retire(ctx); err != nil {
			t.Fatal(err)
		}
		if err := edge.engine.Prune(ctx); err != nil {
			t.Fatal(err)
		}
		k := edge.kind
		k.Applier = failingApplier{applier: edge.applier}
		if err := k.Retire(ctx); err == nil {
			t.Error("Retire past a failed discard")
		}
	})

	t.Run("edge idle", func(t *testing.T) {
		// An edge with an unfinished job, idle past the window.
		idle := func(t *testing.T) (*node, *node, string) {
			t.Helper()
			w, src, edge := cluster(t)
			stream := src.open(1, edge, 0)
			src.appendEntry(stream, releasesapi.EntryManifest, releasesapi.ManifestEntry{V: 1})
			w.settle(t)
			w.advance(retention + time.Minute)
			return src, edge, stream
		}
		src, edge, stream := idle(t)
		k, tr := failing(edge, "Touch")
		wantErr(t, "Retire Touch", k.Retire(ctx))
		wantErr(t, "Publish Touch", k.Publish(ctx, stream, "none", 1))
		wantErr(t, "Apply Touch", k.Apply(ctx, outbox.OutboxEntry{
			Stream: stream, Origin: src.id, Seq: 2, EventType: releasesapi.EntryComplete,
		}, true))
		wantErr(t, "Append Touch", tr.Append(ctx, stream, entry))
		k = edge.kind
		k.Applier = failingApplier{applier: edge.applier}
		wantErr(t, "Retire with a failing Expire", k.Retire(ctx))
		k.Applier = failingApplier{applier: edge.applier, outcome: true}
		wantErr(t, "Retire with a failing Outcome", k.Retire(ctx))
		k.Applier = failingApplier{applier: edge.applier, publish: true}
		wantErr(t, "Publish with a failing applier", k.Publish(ctx, stream, "none", 1))
		k.Applier = failingApplier{applier: edge.applier, jobs: true}
		wantErr(t, "Retire with a failing Jobs", k.Retire(ctx))

		// The sweep's own read of a registration, and its discard.
		_, edge, _ = idle(t)
		if err := edge.applier.Apply(ctx, "jfrt@other", model.DistributionStream(3, edge.id), entry, true); err != nil {
			t.Fatal(err)
		}
		k, _ = failing(edge, "Get")
		wantErr(t, "Retire Get", k.Retire(ctx))
		k = edge.kind
		k.Applier = failingApplier{applier: edge.applier}
		wantErr(t, "Retire with a failing sweep Discard", k.Retire(ctx))
	})

	t.Run("lost", func(t *testing.T) {
		for _, name := range []string{"DeleteStream"} {
			_, src, edge := cluster(t)
			stream := src.open(1, edge, 0)
			src.appendEntry(stream, releasesapi.EntryManifest, releasesapi.ManifestEntry{V: 1})
			if err := src.store.Peers().Delete(ctx, edge.id); err != nil {
				t.Fatal(err)
			}
			k, _ := failing(src, name)
			wantErr(t, "Retire "+name, k.Retire(ctx))
		}
		_, src, edge := cluster(t)
		src.open(1, edge, 0)
		if err := src.store.Peers().Delete(ctx, edge.id); err != nil {
			t.Fatal(err)
		}
		src.sink.fail = errBoom
		wantErr(t, "Retire with a failing sink", src.kind.Retire(ctx))
	})
}

// failingApplier fails Discard and Expire, and Outcome, Publish and Jobs
// when asked to.
type failingApplier struct {
	*applier
	outcome, publish, jobs bool
}

func (failingApplier) Discard(context.Context, string, string) error { return errBoom }

func (failingApplier) Expire(context.Context, string, string) error { return errBoom }

func (a failingApplier) Outcome(ctx context.Context, origin, stream string) (releasesapi.StatusEntry, bool, error) {
	if a.outcome {
		return releasesapi.StatusEntry{}, false, errBoom
	}
	return a.applier.Outcome(ctx, origin, stream)
}

func (a failingApplier) Publish(ctx context.Context, stream, sha string, size int64) error {
	if a.publish {
		return errBoom
	}
	return a.applier.Publish(ctx, stream, sha, size)
}

func (a failingApplier) Jobs(ctx context.Context) ([]releasesapi.ReceivedJob, error) {
	if a.jobs {
		return nil, errBoom
	}
	return a.applier.Jobs(ctx)
}
