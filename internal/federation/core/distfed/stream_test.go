package distfed_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/federation/core/distfed"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	streamsync "github.com/weaveplatform/artifactweave/internal/federation/core/sync"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
)

// cluster is a source paired for distribution with an edge.
func cluster(t *testing.T) (*world, *node, *node) {
	t.Helper()
	w := newWorld()
	src, edge := w.add(t, false), w.add(t, true)
	pair(t, src, edge)
	return w, src, edge
}

var (
	completed = []string{releasesapi.EntryManifest, releasesapi.EntryArtifact, releasesapi.EntryComplete}
	statusOK  = releasesapi.StatusEntry{V: 1, Status: releasesapi.StatusCompleted, TotalFiles: 1, DistributedFiles: 1}
)

// TestUnitDistributionDelivers: a job's entries reach its edge, which
// fetches the content from the source and returns its status, which the
// source's sink is handed once; nobody else is sent anything.
func TestUnitDistributionDelivers(t *testing.T) {
	w, src, edge := cluster(t)
	other := w.add(t, true)
	pair(t, src, other)
	stream := src.open(7, edge, releasesapi.PriorityMedium)
	if stream != model.DistributionStream(7, edge.id) {
		t.Fatalf("stream %q", stream)
	}
	if sent, acked := must2(src.transport.Progress(t.Context(), stream)); sent != 0 || acked != 0 {
		t.Fatalf("progress in queue: %d %d", sent, acked)
	}
	src.fill(stream, "content")
	w.settle(t)

	if got := edge.applier.applied(stream); !slices.Equal(got, completed) {
		t.Fatalf("edge applied %v", got)
	}
	if got := other.applier.applied(stream); len(got) != 0 {
		t.Fatalf("another edge applied %v", got)
	}
	if got := src.sink.all(); len(got) != 1 || !reflect.DeepEqual(got[0], received{edge.id, stream, statusOK}) {
		t.Fatalf("sink got %+v", got)
	}
	if w.fetches != 1 {
		t.Fatalf("%d fetches, want 1", w.fetches)
	}
	if sent, acked := must2(src.transport.Progress(t.Context(), stream)); sent != 3 || acked != 3 {
		t.Fatalf("progress: %d %d", sent, acked)
	}
	// The edge registered the stream as the source's, with its status entry
	// waiting for nothing.
	if got := edge.jobs(); len(got) != 1 || got[0].Peer != src.id || got[0].Role != model.DistributionEdge {
		t.Fatalf("edge streams %+v", got)
	}
	// A redelivery changes nothing: the sink is not handed it again.
	w.settle(t)
	if got := src.sink.all(); len(got) != 1 {
		t.Fatalf("sink got %+v after a second settle", got)
	}
}

func must2[A, B any](a A, b B, err error) (A, B) {
	if err != nil {
		panic(err)
	}
	return a, b
}

// TestUnitDistributionRefusesOthers: only the job's edge may exchange the
// stream and fetch its blobs: another distribution peer, a peer paired only
// for federated repositories and a distribution peer without the edge role
// are refused; and Open refuses an edge that is none.
func TestUnitDistributionRefusesOthers(t *testing.T) {
	w, src, edge := cluster(t)
	other, fed, plain := w.add(t, true), w.add(t, true), w.add(t, false)
	pair(t, src, other)
	pair(t, src, fed, model.UseFederatedRepo)
	pair(t, src, plain)
	stream := src.open(1, edge, releasesapi.PriorityLow)
	src.fill(stream, "secret")
	sha := src.put("secret")
	ctx := t.Context()
	for _, n := range []*node{other, fed, plain} {
		caller := must(src.store.Peers().Get(ctx, n.id))
		if _, _, err := src.engine.Blob(ctx, caller, sha); !errors.Is(err, streamsync.ErrNoStream) {
			t.Errorf("blob to %s: %v", n.id, err)
		}
		if _, err := src.engine.Events(ctx, caller, stream, outbox.StreamPosition{}, 10); err == nil {
			t.Errorf("events to %s", n.id)
		}
		if _, err := src.engine.Receive(ctx, caller, streamsync.Batch{
			Origin: n.id, Stream: stream, FromSeq: 1,
			Entries: []outbox.OutboxEntry{{Seq: 1, EventType: releasesapi.EntryStatus, Payload: []byte(`{"v":1}`)}},
		}); err == nil {
			t.Errorf("receive from %s", n.id)
		}
	}
	caller := must(src.store.Peers().Get(ctx, edge.id))
	rc, _, err := src.engine.Blob(ctx, caller, sha)
	if err != nil {
		t.Fatalf("blob to the edge: %v", err)
	}
	_ = rc.Close()

	if _, err := src.transport.Open(ctx, 2, plain.id, 0); !errors.Is(err, kernel.ErrInvalid) {
		t.Errorf("open to a peer without the edge role: %v", err)
	}
	if _, err := src.transport.Open(ctx, 2, fed.id, 0); !errors.Is(err, kernel.ErrInvalid) {
		t.Errorf("open to a federated-repo peer: %v", err)
	}
	if _, err := src.transport.Open(ctx, 2, "jfrt@nobody", 0); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("open to no peer: %v", err)
	}
	if _, err := src.transport.Open(ctx, 1, edge.id, 0); !errors.Is(err, kernel.ErrConflict) {
		t.Errorf("open twice: %v", err)
	}

	// An edge that turned its role off is sent nothing more.
	p := must(src.store.Peers().Get(ctx, edge.id))
	p.EdgeRole = false
	if err := src.store.Peers().Put(ctx, p); err != nil {
		t.Fatal(err)
	}
	w.settle(t)
	if got := edge.applier.applied(stream); len(got) != 0 {
		t.Fatalf("an edge without its role applied %v", got)
	}
}

// TestUnitDistributionEdgeAdmitsOneSource: an edge takes a job's first
// entry from any distribution peer, and the stream is that source's from
// then on; an instance that is not an edge takes none.
func TestUnitDistributionEdgeAdmitsOneSource(t *testing.T) {
	w, src, edge := cluster(t)
	second := w.add(t, false)
	pair(t, second, edge)
	notEdge := w.add(t, false)
	pair(t, src, notEdge)
	stream := model.DistributionStream(3, edge.id)
	ctx := t.Context()
	push := func(to, from *node, s string) error {
		caller := must(to.store.Peers().Get(ctx, from.id))
		_, err := to.engine.Receive(ctx, caller, streamsync.Batch{
			Origin: from.id, Stream: s, FromSeq: 1,
			Entries: []outbox.OutboxEntry{{Seq: 1, EventType: releasesapi.EntryManifest, Payload: []byte(`{"v":1}`)}},
		})
		return err
	}
	if err := push(edge, src, stream); err != nil {
		t.Fatal(err)
	}
	if err := push(edge, second, stream); !errors.Is(err, streamsync.ErrNoStream) {
		t.Fatalf("a second source: %v", err)
	}
	if err := push(notEdge, src, model.DistributionStream(3, notEdge.id)); !errors.Is(err, streamsync.ErrNoStream) {
		t.Fatalf("an instance that is not an edge: %v", err)
	}
	if err := push(edge, src, model.DistributionStream(3, src.id)); !errors.Is(err, streamsync.ErrNoStream) {
		t.Fatalf("a stream naming another edge: %v", err)
	}
	if subs := must(edge.kind.Subscribers(ctx, "distribution:x")); len(subs) != 0 {
		t.Fatalf("a malformed stream's subscribers %v", subs)
	}
	_ = w
}

// TestUnitDistributionSharedBlob: a second job naming content the edge
// already holds does not fetch it again.
func TestUnitDistributionSharedBlob(t *testing.T) {
	w, src, edge := cluster(t)
	first := src.open(1, edge, releasesapi.PriorityLow)
	src.fill(first, "shared")
	w.settle(t)
	second := src.open(2, edge, releasesapi.PriorityLow)
	src.fill(second, "shared")
	w.settle(t)
	if w.fetches != 1 {
		t.Fatalf("%d fetches, want 1", w.fetches)
	}
	if got := src.sink.all(); len(got) != 2 || got[1].stream != second || !reflect.DeepEqual(got[1].status, statusOK) {
		t.Fatalf("sink got %+v", got)
	}
}

// TestUnitDistributionLifetime: a finished job's stream stays listed, and
// its blob fetchable, until the source closes it and every entry is
// acknowledged and pruned; then both sides forget it.
func TestUnitDistributionLifetime(t *testing.T) {
	w, src, edge := cluster(t)
	stream := src.open(1, edge, releasesapi.PriorityLow)
	src.fill(stream, "content")
	w.settle(t)
	sha := src.put("content")
	ctx := t.Context()
	caller := must(src.store.Peers().Get(ctx, edge.id))
	fetchable := func(want bool) {
		t.Helper()
		rc, _, err := src.engine.Blob(ctx, caller, sha)
		if err == nil {
			_ = rc.Close()
		}
		if (err == nil) != want {
			t.Fatalf("blob fetchable %t: %v", want, err)
		}
	}
	// Entries not yet pruned keep their content fetchable.
	fetchable(true)

	// Open on the source: listed and kept, though pruned.
	w.tidy(t)
	if len(src.jobs()) != 1 {
		t.Fatalf("source streams %+v", src.jobs())
	}
	// The edge closed its stream once its status entry was acknowledged.
	if got := edge.jobs(); len(got) != 0 {
		t.Fatalf("edge streams %+v", got)
	}
	if got := edge.applier.discarded; !slices.Equal(got, []string{stream}) {
		t.Fatalf("edge discarded %v", got)
	}

	if err := src.transport.Close(ctx, stream); err != nil {
		t.Fatal(err)
	}
	if err := src.transport.Append(ctx, stream, must(releasesapi.NewEntry(releasesapi.EntryAbort, releasesapi.AbortEntry{V: 1}))); !errors.Is(err, kernel.ErrConflict) {
		t.Fatalf("append to a closed stream: %v", err)
	}
	w.tidy(t)
	if got := src.jobs(); len(got) != 0 {
		t.Fatalf("source streams %+v", got)
	}
	for _, n := range []*node{src, edge} {
		peer := edge.id
		if n == edge {
			peer = src.id
		}
		if _, err := n.store.Outbox().Cursor(ctx, peer, stream); !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("%s keeps a cursor: %v", n.id, err)
		}
	}
	fetchable(false)
	forgotten(t, stream, src, edge)
	if _, _, err := src.transport.Progress(ctx, stream); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("progress once forgotten: %v", err)
	}
}

// forgotten checks that no node keeps a record of stream in its outbox: no
// numbering of either origin, no applied position and no failed fetch
// (#2137).
func forgotten(t *testing.T, stream string, nodes ...*node) {
	t.Helper()
	ctx := t.Context()
	for _, n := range nodes {
		for _, origin := range nodes {
			if seq := must(n.store.Outbox().LastSeq(ctx, origin.id, stream)); seq != 0 {
				t.Errorf("%s keeps %s's numbering of %s at %d", n.id, origin.id, stream, seq)
			}
			if m := must(n.store.Outbox().Applied(ctx, origin.id, stream)); m.LastSeq != 0 {
				t.Errorf("%s keeps its applied position on %s's %s: %d", n.id, origin.id, stream, m.LastSeq)
			}
		}
		if f := must(n.store.Outbox().FailedFetches(ctx, stream)); len(f) != 0 {
			t.Errorf("%s keeps failed fetches of %s: %+v", n.id, stream, f)
		}
	}
}

// TestUnitDistributionClosedUnacknowledged: a closed stream whose edge has
// not acknowledged it stays listed, its content fetchable, until the edge
// is back and has it.
func TestUnitDistributionClosedUnacknowledged(t *testing.T) {
	w, src, edge := cluster(t)
	ctx := t.Context()
	w.down[edge.id] = true
	stream := src.open(1, edge, releasesapi.PriorityLow)
	src.fill(stream, "late")
	if err := src.transport.Close(ctx, stream); err != nil {
		t.Fatal(err)
	}
	w.settle(t)
	w.tidy(t)
	if len(src.jobs()) != 1 {
		t.Fatalf("source streams %+v", src.jobs())
	}
	caller := must(src.store.Peers().Get(ctx, edge.id))
	rc, _, err := src.engine.Blob(ctx, caller, src.put("late"))
	if err != nil {
		t.Fatalf("blob of a closed, unacknowledged stream: %v", err)
	}
	_ = rc.Close()
	w.down[edge.id] = false
	w.advance(streamsync.SweepInterval)
	w.settle(t)
	if got := edge.applier.applied(stream); !slices.Equal(got, completed) {
		t.Fatalf("edge applied %v", got)
	}
	w.tidy(t)
	if len(src.jobs())+len(edge.jobs()) != 0 {
		t.Fatalf("streams left: %+v %+v", src.jobs(), edge.jobs())
	}
}

// TestUnitDistributionCancelOffline: Cancel while the edge is offline
// withdraws what it had not acknowledged and delivers the abort once it is
// back; the edge, which had staged the manifest, discards and reports the
// job aborted.
func TestUnitDistributionCancelOffline(t *testing.T) {
	w, src, edge := cluster(t)
	stream := src.open(1, edge, releasesapi.PriorityHigh)
	src.appendEntry(stream, releasesapi.EntryManifest, releasesapi.ManifestEntry{V: 1})
	w.settle(t)
	w.down[edge.id] = true
	src.appendEntry(stream, releasesapi.EntryArtifact, releasesapi.ArtifactEntry{
		V: 1, Repository: "libs", Path: "a", SHA256: src.put("x"), Size: 1,
	})
	if err := src.transport.Cancel(t.Context(), stream); err != nil {
		t.Fatal(err)
	}
	if err := src.transport.Cancel(t.Context(), stream); err != nil {
		t.Fatalf("a second cancel: %v", err)
	}
	w.settle(t)
	if got := edge.applier.applied(stream); len(got) != 1 {
		t.Fatalf("the offline edge applied %v", got)
	}
	w.down[edge.id] = false
	w.advance(streamsync.SweepInterval)
	w.settle(t)
	want := []string{releasesapi.EntryManifest, releasesapi.EntryAbort}
	if got := edge.applier.applied(stream); !slices.Equal(got, want) {
		t.Fatalf("edge applied %v", got)
	}
	got := src.sink.all()
	if len(got) != 1 || got[0].status.Status != releasesapi.StatusFailed || got[0].status.GeneralError != releasesapi.GeneralAborted {
		t.Fatalf("sink got %+v", got)
	}
	w.tidy(t)
	if len(src.jobs())+len(edge.jobs()) != 0 {
		t.Fatalf("streams left: %+v %+v", src.jobs(), edge.jobs())
	}
}

// TestUnitDistributionCancelUnstarted: a job cancelled before its edge
// acknowledged any entry reaches the edge as the abort alone, each
// withdrawn entry moving its position on in place: it stages, fetches and
// places nothing, and reports the job aborted once. The source's entries
// no longer refer to the content.
func TestUnitDistributionCancelUnstarted(t *testing.T) {
	w, src, edge := cluster(t)
	ctx := t.Context()
	w.down[edge.id] = true
	stream := src.open(1, edge, releasesapi.PriorityMedium)
	src.fill(stream, "never sent")
	w.settle(t)
	if err := src.transport.Cancel(ctx, stream); err != nil {
		t.Fatal(err)
	}
	caller := must(src.store.Peers().Get(ctx, edge.id))
	if rc, _, err := src.engine.Blob(ctx, caller, src.put("never sent")); err == nil {
		_ = rc.Close()
		t.Fatal("a withdrawn entry's content is still fetchable")
	}
	w.down[edge.id] = false
	w.advance(streamsync.SweepInterval)
	w.settle(t)
	if got := edge.applier.applied(stream); !slices.Equal(got, []string{releasesapi.EntryAbort}) {
		t.Fatalf("edge applied %v", got)
	}
	if _, err := edge.blobs.Stat(ctx, src.put("never sent")); err == nil {
		t.Fatal("the edge fetched a withdrawn entry's content")
	}
	if sent, acked := must2(src.transport.Progress(ctx, stream)); acked != sent || acked != 4 {
		t.Fatalf("progress after the abort: %d %d", sent, acked)
	}
	got := src.sink.all()
	if len(got) != 1 || got[0].status.Status != releasesapi.StatusFailed || got[0].status.GeneralError != releasesapi.GeneralAborted {
		t.Fatalf("sink got %+v", got)
	}
	w.tidy(t)
	if len(src.jobs())+len(edge.jobs()) != 0 {
		t.Fatalf("streams left: %+v %+v", src.jobs(), edge.jobs())
	}
}

// TestUnitDistributionPriority: queued jobs dispatch high before medium
// before low, whatever order they were opened in.
func TestUnitDistributionPriority(t *testing.T) {
	w, src, edge := cluster(t)
	w.down[edge.id] = true
	var streams []string
	for i, p := range []int{releasesapi.PriorityLow, releasesapi.PriorityHigh, releasesapi.PriorityMedium} {
		s := src.open(int64(i+1), edge, p)
		src.appendEntry(s, releasesapi.EntryManifest, releasesapi.ManifestEntry{V: 1})
		streams = append(streams, s)
	}
	w.down[edge.id] = false
	src.run(streamsync.SendKind)
	// Each stream has one data push followed by its startup position check.
	want := []string{streams[1], streams[1], streams[2], streams[2], streams[0], streams[0]}
	if !slices.Equal(w.pushed, want) {
		t.Fatalf("pushed %v, want %v", w.pushed, want)
	}
	prio := distfed.Priority(src.store)
	for s, p := range map[string]int{streams[0]: 0, streams[1]: 2, streams[2]: 1, "distribution:9:x": 0} {
		if got := prio(t.Context(), s); got != p {
			t.Errorf("priority of %s: %d, want %d", s, got, p)
		}
	}
	// A priority outside the levels ranks as the nearest.
	high := src.open(9, edge, 7)
	low := src.open(10, edge, -3)
	if prio(t.Context(), high) != releasesapi.PriorityHigh || prio(t.Context(), low) != releasesapi.PriorityLow {
		t.Fatal("out-of-range priorities")
	}
}

// TestUnitDistributionStreamLost: an edge that stays away past the
// retention window is flagged for a full sync, which ends its open job
// Failed with GeneralLost, once, and the stream goes instead of retrying.
func TestUnitDistributionStreamLost(t *testing.T) {
	w, src, edge := cluster(t)
	stream := src.open(1, edge, releasesapi.PriorityLow)
	w.down[edge.id] = true
	src.fill(stream, "content")
	w.advance(retention + 1)
	w.tidy(t)
	got := src.sink.all()
	if len(got) != 1 || got[0].status.Status != releasesapi.StatusFailed || got[0].status.GeneralError != distfed.GeneralLost {
		t.Fatalf("sink got %+v", got)
	}
	if len(src.jobs()) != 0 {
		t.Fatalf("source streams %+v", src.jobs())
	}
	w.down[edge.id] = false
	w.advance(streamsync.SweepInterval)
	w.settle(t)
	w.tidy(t)
	if got := src.sink.all(); len(got) != 1 {
		t.Fatalf("sink got %+v", got)
	}
	if got := edge.applier.applied(stream); len(got) != 0 {
		t.Fatalf("edge applied %v", got)
	}
}

// TestUnitDistributionPeerGone: a source whose edge is no longer a
// distribution peer fails the open job as lost; an edge whose source went
// forgets the job; a closed job's stream goes without an outcome.
func TestUnitDistributionPeerGone(t *testing.T) {
	w, src, edge := cluster(t)
	ctx := t.Context()
	open := src.open(1, edge, releasesapi.PriorityLow)
	src.appendEntry(open, releasesapi.EntryManifest, releasesapi.ManifestEntry{V: 1})
	closed := src.open(2, edge, releasesapi.PriorityLow)
	if err := src.transport.Close(ctx, closed); err != nil {
		t.Fatal(err)
	}
	w.settle(t)
	if len(edge.jobs()) != 1 {
		t.Fatalf("edge streams %+v", edge.jobs())
	}
	for _, n := range []*node{src, edge} {
		peer := edge.id
		if n == edge {
			peer = src.id
		}
		if err := n.store.Peers().Delete(ctx, peer); err != nil {
			t.Fatal(err)
		}
	}
	w.tidy(t)
	got := src.sink.all()
	if len(got) != 1 || got[0].stream != open || got[0].status.GeneralError != distfed.GeneralLost {
		t.Fatalf("sink got %+v", got)
	}
	if len(src.jobs())+len(edge.jobs()) != 0 {
		t.Fatalf("streams left: %+v %+v", src.jobs(), edge.jobs())
	}
	if got := edge.applier.discarded; !slices.Equal(got, []string{open}) {
		t.Fatalf("edge discarded %v", got)
	}
}

// TestUnitDistributionStatusSkipped: on the source, a status entry that
// cannot be read, an entry of another type and any status without a sink
// are skipped, and the stream goes on.
func TestUnitDistributionStatusSkipped(t *testing.T) {
	_, src, edge := cluster(t)
	stream := src.open(1, edge, releasesapi.PriorityLow)
	ctx := t.Context()
	for _, en := range []outbox.OutboxEntry{
		{Stream: stream, Origin: edge.id, Seq: 1, EventType: releasesapi.EntryStatus, Payload: []byte(`{"v":2}`)},
		{Stream: stream, Origin: edge.id, Seq: 2, EventType: "distribution.later", Payload: []byte(`{}`)},
	} {
		if err := src.kind.Apply(ctx, en, true); err != nil {
			t.Fatal(err)
		}
	}
	if got := src.sink.all(); len(got) != 0 {
		t.Fatalf("sink got %+v", got)
	}
	unsunk := src.kind
	unsunk.Sink = nil
	ok := outbox.OutboxEntry{Stream: stream, Origin: edge.id, Seq: 3, EventType: releasesapi.EntryStatus, Payload: []byte(`{"v":1,"status":"Completed"}`)}
	if err := unsunk.Apply(ctx, ok, true); err != nil {
		t.Fatal(err)
	}
	src.sink.fail = errors.New("sink down")
	if err := src.kind.Apply(ctx, ok, true); err == nil {
		t.Fatal("a sink's failure is not the apply's")
	}
}

// TestUnitDistributionTransportRefusals: the transport's answers for
// streams it does not hold, and an edge's stream, which only the edge's
// own work closes.
func TestUnitDistributionTransportRefusals(t *testing.T) {
	w, src, edge := cluster(t)
	ctx := t.Context()
	none := model.DistributionStream(99, edge.id)
	e := must(releasesapi.NewEntry(releasesapi.EntryManifest, releasesapi.ManifestEntry{V: 1}))
	if err := src.transport.Append(ctx, none, e); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("append: %v", err)
	}
	if err := src.transport.Cancel(ctx, none); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("cancel: %v", err)
	}
	if err := src.transport.Close(ctx, none); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("close: %v", err)
	}
	if _, _, err := src.transport.Progress(ctx, none); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("progress: %v", err)
	}
	if err := src.transport.Wake(ctx, none); err != nil {
		t.Errorf("wake: %v", err)
	}
	stream := src.open(1, edge, 0)
	src.appendEntry(stream, releasesapi.EntryManifest, releasesapi.ManifestEntry{V: 1})
	w.settle(t)
	if err := edge.transport.Cancel(ctx, stream); !errors.Is(err, kernel.ErrInvalid) {
		t.Errorf("cancel on the edge: %v", err)
	}
	if got := must(edge.kind.Recipients(ctx, none)); len(got) != 0 {
		t.Errorf("recipients of no stream %v", got)
	}
	if ok := must(edge.kind.References(ctx, stream, src.put("none"))); ok {
		t.Error("the edge's stream references content")
	}
	if allowed := must(src.kind.AllowsStream(ctx, none, must(src.store.Peers().Get(ctx, edge.id)), streamsync.Send)); allowed {
		t.Error("a stream not registered is sent")
	}
	if got := src.kind.UseCases(streamsync.Send); !slices.Equal(got, []model.UseCase{model.UseDistribution}) {
		t.Errorf("use cases %v", got)
	}
	if err := src.kind.Publish(ctx, stream, src.put("none"), 4); err != nil {
		t.Error(err)
	}
	if sizes := must(src.kind.Pending(ctx, stream, src.put("none"))); len(sizes) != 0 {
		t.Errorf("pending %v", sizes)
	}
	_ = context.Background
}
