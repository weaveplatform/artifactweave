package distfed_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/core/distfed"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	streamsync "github.com/weaveplatform/artifactweave/internal/federation/core/sync"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
)

// The cases a restore from backup leaves a distribution stream in
// (DIST-RESET-01, #2414), with the real sync engine: a source restored
// while its edge's job was unfinished (case 1) or after it finished
// (case 2), and a restored edge (case 3). Each ends by itself, lost at the
// retention window or twice the idle bound, while the source's job reads as
// it did at the backup; UNLOCK_STUCK ends a diverged job sooner through
// Transport.Abandon.

// save copies what the fake applier holds, which no transaction covers.
func (a *applier) save() map[jobKey]*job {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make(map[jobKey]*job, len(a.jobs))
	for k, j := range a.jobs {
		c := *j
		c.waiting = maps.Clone(j.waiting)
		if j.outcome != nil {
			o := *j.outcome
			c.outcome = &o
		}
		out[k] = &c
	}
	return out
}

// restore runs sinceBackup on n in a transaction that rolls back, so n's
// database returns to the point before it, as restoring a backup taken
// then would, while its peers keep what they committed meanwhile. The
// fakes' state returns with it, and n restarts, so its first push to each
// peer checks the peer's position (REC-04).
func (w *world) restore(t *testing.T, n *node, sinceBackup func(context.Context) error) {
	t.Helper()
	jobs := n.applier.save()
	got := n.sink.all()
	rewind := errors.New("restore the backup")
	err := n.store.Tx(t.Context(), func(ctx context.Context) error {
		if err := sinceBackup(ctx); err != nil {
			return err
		}
		return rewind
	})
	if !errors.Is(err, rewind) {
		t.Fatal(err)
	}
	n.applier.mu.Lock()
	n.applier.jobs = jobs
	n.applier.mu.Unlock()
	n.sink.mu.Lock()
	n.sink.got = got
	n.sink.mu.Unlock()
	w.boot(n, n.kind.EdgeRole)
}

func entry(t *testing.T, typ string, payload any) releasesapi.Entry {
	t.Helper()
	return must(releasesapi.NewEntry(typ, payload))
}

func appendAll(ctx context.Context, n *node, stream string, entries ...releasesapi.Entry) error {
	for _, e := range entries {
		if err := n.transport.Append(ctx, stream, e); err != nil {
			return err
		}
	}
	return nil
}

// wantDiverged checks that sender's cursor and receiver's applied
// position on stream carry REC-04's message for a stream with no snapshot.
func wantDiverged(t *testing.T, sender, receiver *node, stream string) {
	t.Helper()
	const suffix = "; this stream cannot be resynchronised"
	c := must(sender.store.Outbox().Cursor(t.Context(), receiver.id, stream))
	m := must(receiver.store.Outbox().Applied(t.Context(), sender.id, stream))
	if c.DivergedAt.IsZero() || !strings.HasSuffix(c.LastError, suffix) ||
		m.DivergedAt.IsZero() || !strings.HasSuffix(m.DivergedMessage, suffix) {
		t.Fatalf("divergence of %s: cursor %+v, marker %+v", stream, c, m)
	}
}

// sinkGot checks the source's sink was handed exactly the one status.
func sinkGot(t *testing.T, src *node, stream, status, general string) {
	t.Helper()
	got := src.sink.all()
	if len(got) != 1 || got[0].stream != stream || got[0].status.Status != status || got[0].status.GeneralError != general {
		t.Fatalf("source sink %+v, want one %s %q", got, status, general)
	}
}

// gone checks that neither node registers stream or keeps a job, cursor
// or outbox record of it.
func gone(t *testing.T, src, edge *node, stream string) {
	t.Helper()
	forgotten(t, stream, src, edge)
	for _, n := range []*node{src, edge} {
		if len(n.jobs()) != 0 || n.applier.keeps(src.id, stream) {
			t.Fatalf("%s kept %+v", n.id, n.jobs())
		}
		if c, err := n.store.Outbox().Cursors(t.Context(), ""); err != nil || len(c) != 0 {
			t.Fatalf("%s cursors %+v %v", n.id, c, err)
		}
	}
}

// stillOpen reports whether the source still registers stream open.
func stillOpen(t *testing.T, src *node, stream string) bool {
	t.Helper()
	for _, j := range src.jobs() {
		if j.Stream == stream {
			return j.State == model.DistributionOpen
		}
	}
	return false
}

// restoredUnfinished is case 1: the source's backup holds the job's
// manifest only, and the edge received the rest of the job from the
// source since, without its content. Releases appends a job whole, so it
// reaches this only for a job of more entries than one push carries.
func restoredUnfinished(t *testing.T) (*world, *node, *node, string) {
	t.Helper()
	w, src, edge := cluster(t)
	stream := src.open(1, edge, releasesapi.PriorityLow)
	src.appendEntry(stream, releasesapi.EntryManifest, releasesapi.ManifestEntry{V: 1, Name: "app", Version: "1"})
	sha := src.put("content")
	w.noFetch = true
	w.restore(t, src, func(ctx context.Context) error {
		if err := appendAll(ctx, src, stream,
			entry(t, releasesapi.EntryArtifact, releasesapi.ArtifactEntry{V: 1, Repository: "libs", Path: "a", SHA256: sha, Size: 7}),
			entry(t, releasesapi.EntryComplete, releasesapi.CompleteEntry{V: 1, ArtifactCount: 1}),
		); err != nil {
			return err
		}
		return src.engine.Dispatch(ctx, edge.id, stream)
	})
	w.settle(t)
	wantDiverged(t, src, edge, stream)
	if _, done, _ := edge.applier.Outcome(t.Context(), src.id, stream); done {
		t.Fatal("the edge finished the job")
	}
	return w, src, edge, stream
}

// TestUnitRestoredSourceEdgeUnfinished is case 1: the restored source's
// first push finds the edge past its head and marks the stream diverged
// on both sides; nothing more is sent. The edge's job, idle for the
// retention window, fails with GeneralLost and the source, whose unsent
// entries expired with that window, fails its job the same way and both
// forget the stream.
func TestUnitRestoredSourceEdgeUnfinished(t *testing.T) {
	w, src, edge, stream := restoredUnfinished(t)
	if !must(src.transport.Diverged(t.Context(), stream)) {
		t.Fatal("Diverged reads false")
	}
	w.advance(retention - time.Minute)
	w.tidy(t)
	w.settle(t)
	if !stillOpen(t, src, stream) || len(src.sink.all()) != 0 {
		t.Fatalf("ended within the window: %+v %+v", src.jobs(), src.sink.all())
	}
	w.advance(2 * time.Minute)
	w.tidy(t)
	w.settle(t)
	w.tidy(t)
	sinkGot(t, src, stream, releasesapi.StatusFailed, distfed.GeneralLost)
	gone(t, src, edge, stream)
}

// restoredFinished is case 2: the source's backup holds the whole job,
// sent and, when ackedAtHead, acknowledged; since then the source aborted
// it, the edge applied the abort and the source took the edge's status.
// The restored source holds the job open without that status.
func restoredFinished(t *testing.T, ackedAtHead bool) (*world, *node, *node, string) {
	t.Helper()
	w, src, edge := cluster(t)
	stream := src.open(1, edge, releasesapi.PriorityLow)
	src.appendEntry(stream, releasesapi.EntryManifest, releasesapi.ManifestEntry{V: 1, Name: "app", Version: "1"})
	if ackedAtHead {
		w.noFetch = true
		sha := src.put("content")
		src.appendEntry(stream, releasesapi.EntryArtifact, releasesapi.ArtifactEntry{V: 1, Repository: "libs", Path: "a", SHA256: sha, Size: 7})
		src.appendEntry(stream, releasesapi.EntryComplete, releasesapi.CompleteEntry{V: 1, ArtifactCount: 1})
		if err := src.engine.Dispatch(t.Context(), edge.id, stream); err != nil {
			t.Fatal(err)
		}
	} else {
		if err := src.engine.Dispatch(t.Context(), edge.id, stream); err != nil {
			t.Fatal(err)
		}
		src.appendEntry(stream, releasesapi.EntryComplete, releasesapi.CompleteEntry{V: 1})
	}
	w.restore(t, src, func(ctx context.Context) error {
		if err := src.transport.Cancel(ctx, stream); err != nil {
			return err
		}
		if err := src.engine.Dispatch(ctx, edge.id, stream); err != nil {
			return err
		}
		return edge.engine.Dispatch(ctx, src.id, stream)
	})
	w.settle(t)
	wantDiverged(t, src, edge, stream)
	if st, done, _ := edge.applier.Outcome(t.Context(), src.id, stream); !done || st.GeneralError != releasesapi.GeneralAborted {
		t.Fatalf("edge outcome %+v, %v", st, done)
	}
	if !stillOpen(t, src, stream) || len(src.sink.all()) != 0 {
		t.Fatalf("restored source %+v %+v", src.jobs(), src.sink.all())
	}
	return w, src, edge, stream
}

// TestUnitRestoredSourceEdgeFinished is case 2: the edge does not report
// again, so the source's job stays open, reading as it did at the backup,
// until it is lost. With entries the edge never acknowledged to the
// restored source, they expire at the retention window and the job fails
// with GeneralLost then; with every entry acknowledged, the job fails once
// it has heard nothing for twice the idle bound (#2164). The proposal for
// #2414 read this case as never ending.
func TestUnitRestoredSourceEdgeFinished(t *testing.T) {
	for _, tc := range []struct {
		name        string
		ackedAtHead bool
		lostAfter   time.Duration
	}{
		{name: "acked_below_head", lostAfter: retention},
		{name: "acked_at_head", ackedAtHead: true, lostAfter: 2 * retention},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, src, edge, stream := restoredFinished(t, tc.ackedAtHead)
			if !must(src.transport.Diverged(t.Context(), stream)) {
				t.Fatal("Diverged reads false")
			}
			w.advance(tc.lostAfter - time.Minute)
			w.tidy(t)
			w.settle(t)
			if !stillOpen(t, src, stream) || len(src.sink.all()) != 0 {
				t.Fatalf("ended before %v: %+v %+v", tc.lostAfter, src.jobs(), src.sink.all())
			}
			w.advance(2 * time.Minute)
			w.tidy(t)
			w.settle(t)
			w.tidy(t)
			sinkGot(t, src, stream, releasesapi.StatusFailed, distfed.GeneralLost)
			gone(t, src, edge, stream)
		})
	}
}

// TestUnitRestoredSourceRefusesLateStatus is case 2 when the edge's check
// of its status position has not got through by the time the source finds
// the stream diverged (#2580): in the peers run the edge's check was cut
// off with the source down, and its retry reached the restored source
// after both sides had marked the divergence. The source lags on the
// edge's status entries, which the backup lacks, so the engine alone would
// take the abort status again, by a full sync or the edge's re-push, and
// end the job the backup holds open. The source refuses the edge's entries
// of a stream it has diverged on instead, which "carries nothing more"
// (decision 0023): its job stays open until it is lost or an operator ends
// it. The edge's restart stands for the check that never got through.
func TestUnitRestoredSourceRefusesLateStatus(t *testing.T) {
	w, src, edge, stream := restoredFinished(t, false)
	w.boot(edge, edge.kind.EdgeRole)
	if err := edge.engine.Dispatch(t.Context(), src.id, stream); err != nil {
		t.Fatal(err)
	}
	w.settle(t)
	if !stillOpen(t, src, stream) || len(src.sink.all()) != 0 {
		t.Fatalf("the diverged source took the edge's status: %+v %+v", src.jobs(), src.sink.all())
	}
	if !must(src.transport.Diverged(t.Context(), stream)) {
		t.Fatal("Diverged reads false")
	}
}

// TestUnitRestoredEdge is case 3: the edge's backup holds the job staged,
// and since then it completed and the source took its status. The
// restored edge completes the job again under a status entry of its own,
// which diverges from the one the source applied; the source's job is
// final already and changes no further, and both forget the stream.
func TestUnitRestoredEdge(t *testing.T) {
	w, src, edge := cluster(t)
	stream := src.open(1, edge, releasesapi.PriorityLow)
	src.fill(stream, "content")
	w.noFetch = true
	if err := src.engine.Dispatch(t.Context(), edge.id, stream); err != nil {
		t.Fatal(err)
	}
	w.restore(t, edge, func(ctx context.Context) error {
		w.noFetch = false
		sum := sha256.Sum256([]byte("content"))
		if err := edge.engine.RetryFetch(ctx, stream, hex.EncodeToString(sum[:])); err != nil {
			return err
		}
		return edge.engine.Dispatch(ctx, src.id, stream)
	})
	sinkGot(t, src, stream, releasesapi.StatusCompleted, "")
	// Releases closes the stream as it records the status.
	if err := src.transport.Close(t.Context(), stream); err != nil {
		t.Fatal(err)
	}
	w.settle(t)
	wantDiverged(t, edge, src, stream)
	// Read on the source through its applied position on the edge's
	// status, which releases ignores for a job already final.
	if !must(src.transport.Diverged(t.Context(), stream)) {
		t.Fatal("Diverged reads false")
	}
	w.advance(retention + time.Minute)
	w.tidy(t)
	w.settle(t)
	w.tidy(t)
	sinkGot(t, src, stream, releasesapi.StatusCompleted, "")
	gone(t, src, edge, stream)
}

// TestUnitAbandonDivergedStream: Abandon forgets the source's diverged
// stream at once, with every record of it, and appends nothing. A new job
// to the same edge then completes; the edge's own job of the abandoned
// stream fails at its idle bound and its status, refused by the source,
// reaches no sink, after which the edge forgets the stream too (#2414).
func TestUnitAbandonDivergedStream(t *testing.T) {
	w, src, edge, stream := restoredUnfinished(t)
	ctx := t.Context()
	head := must(src.store.Outbox().LastSeq(ctx, src.id, stream))
	if err := src.transport.Abandon(ctx, stream); err != nil {
		t.Fatal(err)
	}
	if len(src.jobs()) != 0 || must(src.transport.Diverged(ctx, stream)) {
		t.Fatalf("source kept %+v", src.jobs())
	}
	if _, err := src.store.Outbox().Cursor(ctx, edge.id, stream); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("source cursor: %v", err)
	}
	if got := must(src.store.Outbox().LastSeq(ctx, src.id, stream)); got != 0 || head == 0 {
		t.Fatalf("source head %d after abandoning at %d", got, head)
	}
	if got := edge.applier.applied(stream); len(got) != 3 {
		t.Fatalf("the edge was sent more after the abandon: %v", got)
	}

	next := src.open(2, edge, releasesapi.PriorityLow)
	w.noFetch = false
	src.fill(next, "next")
	w.settle(t)
	sinkGot(t, src, next, releasesapi.StatusCompleted, "")

	w.advance(retention + time.Minute)
	w.tidy(t)
	w.settle(t)
	w.tidy(t)
	if st, done, _ := edge.applier.Outcome(ctx, src.id, stream); done {
		t.Fatalf("the edge kept the abandoned job: %+v", st)
	}
	for _, j := range edge.jobs() {
		if j.Stream == stream {
			t.Fatalf("the edge kept the abandoned stream: %+v", j)
		}
	}
	sinkGot(t, src, next, releasesapi.StatusCompleted, "")
}

// TestUnitDivergedAndAbandonRefusals: Diverged reads false for a healthy
// stream, an edge's and one not registered; Abandon refuses an edge's
// stream and one not registered, changing nothing.
func TestUnitDivergedAndAbandonRefusals(t *testing.T) {
	w, src, edge := cluster(t)
	ctx := t.Context()
	stream := src.open(1, edge, releasesapi.PriorityLow)
	src.fill(stream, "content")
	w.settle(t)
	for _, n := range []*node{src, edge} {
		if must(n.transport.Diverged(ctx, stream)) || must(n.transport.Diverged(ctx, "distribution:9:none")) {
			t.Fatalf("%s reads a healthy stream diverged", n.id)
		}
	}
	if err := edge.transport.Abandon(ctx, stream); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("abandon an edge's stream: %v", err)
	}
	if err := src.transport.Abandon(ctx, "distribution:9:none"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("abandon an unknown stream: %v", err)
	}
	if len(edge.jobs()) != 1 || len(src.jobs()) != 1 {
		t.Fatalf("a refused abandon changed %+v %+v", src.jobs(), edge.jobs())
	}
}

// TestUnitDivergedAndAbandonStoreFaults: a store failure Diverged or
// Abandon meets is returned, never taken for an answer, and a failed
// Abandon forgets nothing. So is one the source meets reading its cursor
// before it receives the edge's entries.
func TestUnitDivergedAndAbandonStoreFaults(t *testing.T) {
	ctx := t.Context()
	_, src, edge, stream := delivered(t)
	for _, name := range []string{"Get", "Cursor", "Applied"} {
		_, tr := failing(src, name)
		_, err := tr.Diverged(ctx, stream)
		wantErr(t, "Diverged "+name, err)
	}
	k, _ := failing(src, "Cursor")
	_, err := k.AllowsStream(ctx, stream, must(src.store.Peers().Get(ctx, edge.id)), streamsync.Receive)
	wantErr(t, "AllowsStream Cursor", err)
	for _, name := range []string{"Get", "DeleteStream"} {
		_, tr := failing(src, name)
		wantErr(t, "Abandon "+name, tr.Abandon(ctx, stream))
	}
	if len(src.jobs()) != 1 {
		t.Fatalf("a failed abandon forgot %s", stream)
	}
}
