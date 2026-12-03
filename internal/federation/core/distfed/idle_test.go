package distfed_test

import (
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
