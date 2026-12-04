package distfed_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/core/distfed"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
)

// TestUnitDistributionEdgeIdle: an edge cut off midway keeps the job while
// its stream is idle for less than the retention window. Past it, the
// source has lost the job, and the edge fails it with GeneralLost, which
// releases what it staged and appends its status; that status stays
// unanswered for another window and the edge forgets the stream with every
// record of it (#2136). Before #2136 the edge kept the staged job and its
// registration for ever.
func TestUnitDistributionEdgeIdle(t *testing.T) {
	w, src, edge := cluster(t)
	stream := src.open(1, edge, releasesapi.PriorityLow)
	src.appendEntry(stream, releasesapi.EntryManifest, releasesapi.ManifestEntry{V: 1, Name: "app", Version: "1"})
	w.settle(t)
	w.down[edge.id] = true
	src.appendEntry(stream, releasesapi.EntryComplete, releasesapi.CompleteEntry{V: 1})

	// Short of the window the edge keeps the job.
	w.advance(retention - time.Minute)
	w.tidy(t)
	if _, done, _ := edge.applier.Outcome(t.Context(), src.id, stream); done || !edge.applier.keeps(src.id, stream) {
		t.Fatal("the edge ended a job idle for less than the retention window")
	}

	// Past it, the source loses the job and the edge fails it.
	w.advance(2 * time.Minute)
	w.tidy(t)
	if got := src.sink.all(); len(got) != 1 || got[0].status.GeneralError != distfed.GeneralLost {
		t.Fatalf("source sink %+v", got)
	}
	st, done, err := edge.applier.Outcome(t.Context(), src.id, stream)
	if err != nil || !done || st.Status != releasesapi.StatusFailed || st.GeneralError != releasesapi.GeneralLost {
		t.Fatalf("edge outcome %+v %v %v", st, done, err)
	}
	if len(edge.jobs()) != 1 {
		t.Fatalf("edge streams %+v", edge.jobs())
	}

	// Its status unanswered for another window, the stream is forgotten.
	w.down[edge.id] = false
	w.advance(retention + time.Minute)
	w.settle(t)
	w.tidy(t)
	if len(edge.jobs()) != 0 || edge.applier.keeps(src.id, stream) {
		t.Fatalf("edge streams %+v", edge.jobs())
	}
	if c, err := edge.store.Outbox().Cursors(t.Context(), ""); err != nil || len(c) != 0 {
		t.Fatalf("edge cursors %+v %v", c, err)
	}
	if got := src.sink.all(); len(got) != 1 {
		t.Fatalf("source sink %+v", got)
	}
}

func TestUnitDistributionEdgeDropsStatusRefusedBySource(t *testing.T) {
	_, src, edge := cluster(t)
	ctx := t.Context()
	stream := src.open(1, edge, releasesapi.PriorityLow)
	src.appendEntry(stream, releasesapi.EntryManifest, releasesapi.ManifestEntry{V: 1})
	src.appendEntry(stream, releasesapi.EntryComplete, releasesapi.CompleteEntry{V: 1})
	if err := src.engine.Dispatch(ctx, edge.id, stream); err != nil {
		t.Fatal(err)
	}
	if outcome, done, err := edge.applier.Outcome(ctx, src.id, stream); err != nil || !done ||
		outcome.Status != releasesapi.StatusCompleted || len(edge.jobs()) != 1 {
		t.Fatalf("edge status is not queued: %+v, done %t, %v", outcome, done, err)
	}
	if err := src.store.DistributionStreams().Delete(ctx, stream); err != nil {
		t.Fatal(err)
	}
	before, err := edge.store.Peers().Get(ctx, src.id)
	if err != nil {
		t.Fatal(err)
	}
	if err := edge.engine.Dispatch(ctx, src.id, stream); err != nil {
		t.Fatalf("forgotten job was retried: %v", err)
	}
	if len(edge.jobs()) != 0 || edge.applier.keeps(src.id, stream) {
		t.Fatalf("edge kept the refused stream: %+v", edge.jobs())
	}
	after, err := edge.store.Peers().Get(ctx, src.id)
	if err != nil || after.Status != before.Status {
		t.Fatalf("stream refusal changed peer status from %s to %s: %v", before.Status, after.Status, err)
	}

	next := src.open(2, edge, releasesapi.PriorityLow)
	src.appendEntry(next, releasesapi.EntryManifest, releasesapi.ManifestEntry{V: 1})
	src.appendEntry(next, releasesapi.EntryComplete, releasesapi.CompleteEntry{V: 1})
	if err := src.engine.Dispatch(ctx, edge.id, next); err != nil {
		t.Fatal(err)
	}
	if err := edge.engine.Dispatch(ctx, src.id, next); err != nil {
		t.Fatal(err)
	}
	if got := src.sink.all(); len(got) != 1 || got[0].status.Status != releasesapi.StatusCompleted {
		t.Fatalf("the next job did not complete: %+v", got)
	}
}

// TestUnitDistributionEdgeIdleTouched: an entry, content arriving and the
// edge's own status each restart the idle bound, so a job whose content
// keeps arriving is never taken as lost; Idle overrides the window.
func TestUnitDistributionEdgeIdleTouched(t *testing.T) {
	w, src, edge := cluster(t)
	edge.kind.Idle = 10 * time.Minute
	edge.transport = distfed.Transport{Stream: edge.kind}
	edge.applier.transport = edge.transport
	stream := src.open(1, edge, releasesapi.PriorityLow)
	src.appendEntry(stream, releasesapi.EntryManifest, releasesapi.ManifestEntry{V: 1})
	w.settle(t)
	j := edge.jobs()[0]
	if !j.Touched.Equal(j.Created) {
		t.Fatalf("registered %+v", j)
	}
	w.advance(9 * time.Minute)
	if err := edge.kind.Publish(t.Context(), stream, "none", 1); err != nil {
		t.Fatal(err)
	}
	w.advance(9 * time.Minute)
	if err := edge.kind.Retire(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, done, _ := edge.applier.Outcome(t.Context(), src.id, stream); done {
		t.Fatal("content arriving did not restart the idle bound")
	}
	w.advance(2 * time.Minute)
	if err := edge.kind.Retire(t.Context()); err != nil {
		t.Fatal(err)
	}
	if st, done, _ := edge.applier.Outcome(t.Context(), src.id, stream); !done || st.GeneralError != releasesapi.GeneralLost {
		t.Fatalf("outcome %+v %v", st, done)
	}
	if got := edge.jobs()[0].Touched; !got.Equal(t0.Add(20 * time.Minute)) {
		t.Fatalf("the status entry did not touch the stream: %v", got)
	}
	// Answered, the stream closes and goes as any finished job's does.
	w.settle(t)
	w.tidy(t)
	if len(edge.jobs()) != 0 {
		t.Fatalf("edge streams %+v", edge.jobs())
	}
	if got := src.sink.all(); len(got) != 1 || got[0].status.GeneralError != releasesapi.GeneralLost {
		t.Fatalf("source sink %+v", got)
	}
}

// TestUnitDistributionRetryAfterPrune: the edge's first fetch of a job's
// content fails, the edge acknowledges the artifact entry regardless and
// the source prunes it. The retried fetch is still served while the job's
// stream is registered, and the job completes (#2164).
func TestUnitDistributionRetryAfterPrune(t *testing.T) {
	w, src, edge := cluster(t)
	stream := src.open(1, edge, releasesapi.PriorityLow)
	w.noFetch = true
	src.fill(stream, "content")
	w.settle(t)
	if _, acked := must2(src.transport.Progress(t.Context(), stream)); acked != 3 {
		t.Fatalf("acknowledged %d", acked)
	}
	if err := src.engine.Prune(t.Context()); err != nil {
		t.Fatal(err)
	}
	if held := must(src.store.Outbox().Read(t.Context(), src.id, stream, 0, 10)); len(held) != 0 {
		t.Fatalf("the source still holds %+v", held)
	}
	// The replay FED-06 offers, or the queue's next attempt.
	w.noFetch = false
	sum := sha256.Sum256([]byte("content"))
	if err := edge.engine.RetryFetch(t.Context(), stream, hex.EncodeToString(sum[:])); err != nil {
		t.Fatalf("the retried fetch: %v", err)
	}
	w.settle(t)
	st, done, err := edge.applier.Outcome(t.Context(), src.id, stream)
	if err != nil || !done || st.Status != releasesapi.StatusCompleted {
		t.Fatalf("edge outcome %+v %v %v", st, done, err)
	}
	if got := src.sink.all(); len(got) != 1 || got[0].status.Status != releasesapi.StatusCompleted {
		t.Fatalf("source sink %+v", got)
	}
}

// TestUnitDistributionReferencesClosed: past its pruned entries, a
// source's stream references a job's content only while the job is open:
// a cancelled job's is not served again (#2144), an edge's stream
// references none, and a failure to ask releases is returned.
func TestUnitDistributionReferencesClosed(t *testing.T) {
	w, src, edge := cluster(t)
	ctx := t.Context()
	stream := src.open(1, edge, releasesapi.PriorityLow)
	src.fill(stream, "content")
	w.settle(t)
	if err := src.engine.Prune(ctx); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("content"))
	sha := hex.EncodeToString(sum[:])
	if ok := must(src.kind.References(ctx, stream, sha)); !ok {
		t.Fatal("an open job's pruned content is not referenced")
	}
	if ok := must(src.kind.References(ctx, stream, "other")); ok {
		t.Fatal("content the job does not carry is referenced")
	}
	if ok := must(edge.kind.References(ctx, stream, sha)); ok {
		t.Fatal("the edge's stream references the content")
	}
	src.sink.failCarries = errBoom
	if _, err := src.kind.References(ctx, stream, sha); !errors.Is(err, errBoom) {
		t.Fatalf("a failed question: %v", err)
	}
	src.sink.failCarries = nil
	if err := src.transport.Cancel(ctx, stream); err != nil {
		t.Fatal(err)
	}
	if ok := must(src.kind.References(ctx, stream, sha)); ok {
		t.Fatal("a cancelled job's content is referenced")
	}
	unsunk := src.kind
	unsunk.Sink = nil
	if ok := must(unsunk.References(ctx, stream, sha)); ok {
		t.Fatal("referenced without releases")
	}
}

// TestUnitDistributionSourceSilent: a source whose job the edge
// acknowledged whole, but whose status never arrives, fails it with
// GeneralLost once twice the idle bound has passed since the last push,
// and not before; the edge's status was lost (#2164). Before #2164 the job
// read In progress for ever.
func TestUnitDistributionSourceSilent(t *testing.T) {
	w, src, edge := cluster(t)
	stream := src.open(1, edge, releasesapi.PriorityLow)
	w.noFetch = true
	src.fill(stream, "content")
	w.settle(t)
	w.down[edge.id] = true
	w.advance(2*retention - time.Minute)
	w.tidy(t)
	if got := src.sink.all(); len(got) != 0 || len(src.jobs()) != 1 {
		t.Fatalf("lost early: %+v %+v", got, src.jobs())
	}
	w.advance(2 * time.Minute)
	w.tidy(t)
	got := src.sink.all()
	if len(got) != 1 || got[0].status.GeneralError != distfed.GeneralLost {
		t.Fatalf("sink got %+v", got)
	}
	if len(src.jobs()) != 0 {
		t.Fatalf("source streams %+v", src.jobs())
	}
	// The reads the check makes fail the run, and an open job never sent
	// to is not silent.
	for _, name := range []string{"LastSeq", "Cursor"} {
		_, src, _, _ := delivered(t)
		k, _ := failing(src, name)
		wantErr(t, "Retire "+name, k.Retire(t.Context()))
	}
	w, src, edge = cluster(t)
	stream = src.open(2, edge, releasesapi.PriorityLow)
	w.down[edge.id] = true
	src.fill(stream, "content")
	w.advance(3 * retention)
	if err := src.kind.Retire(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := src.sink.all(); len(got) != 0 {
		t.Fatalf("a job never sent is silent: %+v", got)
	}
}

// TestUnitDistributionEdgeSweep: a job the applier keeps without its
// stream, or under a stream registered for another source, is discarded;
// a job whose stream is registered for its source stays (#2136).
func TestUnitDistributionEdgeSweep(t *testing.T) {
	w, src, edge := cluster(t)
	ctx := t.Context()
	stream := src.open(1, edge, releasesapi.PriorityLow)
	src.appendEntry(stream, releasesapi.EntryManifest, releasesapi.ManifestEntry{V: 1})
	w.settle(t)
	orphan := model.DistributionStream(2, edge.id)
	manifest := must(releasesapi.NewEntry(releasesapi.EntryManifest, releasesapi.ManifestEntry{V: 1}))
	for _, k := range [][2]string{{src.id, orphan}, {"jfrt@other", stream}} {
		if err := edge.applier.Apply(ctx, k[0], k[1], manifest, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := edge.kind.Retire(ctx); err != nil {
		t.Fatal(err)
	}
	if got := edge.applier.discarded; !slices.Equal(got, []string{stream, orphan}) {
		t.Fatalf("discarded %v", got)
	}
	if !edge.applier.keeps(src.id, stream) || edge.applier.keeps("jfrt@other", stream) {
		t.Fatal("the sweep discarded the wrong jobs")
	}
	// Nothing to sweep without an applier.
	bare := edge.kind
	bare.Applier = nil
	if err := bare.Retire(ctx); err != nil {
		t.Fatal(err)
	}
}
