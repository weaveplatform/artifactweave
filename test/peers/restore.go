package peers

import (
	"testing"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
)

// AppliedMarker reads the receiver's committed position for one origin.
func (in *Instance) AppliedMarker(t testing.TB, origin, stream string) outbox.AppliedMarker {
	t.Helper()
	m, err := in.openStore(t).Outbox().Applied(t.Context(), origin, stream)
	if err != nil {
		t.Fatalf("read %s applied marker for %s: %v", in.Name, stream, err)
	}
	return m
}

// StreamCursor reads the sender's durable delivery state for one peer.
func (in *Instance) StreamCursor(t testing.TB, peer, stream string) outbox.PeerCursor {
	t.Helper()
	c, err := in.openStore(t).Outbox().Cursor(t.Context(), peer, stream)
	if err != nil {
		t.Fatalf("read %s cursor for %s: %v", in.Name, stream, err)
	}
	return c
}

// LatestRestoreRun reads the last full sync from this origin for this stream.
func (in *Instance) LatestRestoreRun(t testing.TB, origin, stream string) model.FullSyncRun {
	t.Helper()
	runs, _, err := in.openStore(t).Federation().FullSyncs(t.Context(), "", kernel.Page{})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range runs {
		if r.PeerInstanceID == origin && r.Stream == stream {
			return r
		}
	}
	return model.FullSyncRun{}
}

// HoldsStreamEntry reports whether the source still retains a particular checkpoint.
func (in *Instance) HoldsStreamEntry(t testing.TB, stream string, at outbox.StreamPosition) bool {
	t.Helper()
	entries, err := in.openStore(t).Outbox().Read(t.Context(), in.Identity(t).InstanceID, stream, at.Seq-1, 1)
	if err != nil {
		t.Fatal(err)
	}
	return len(entries) == 1 && entries[0].Seq == at.Seq && entries[0].ID == at.ID
}
