package peers

import (
	"encoding/json"
	"errors"
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	streamsync "github.com/weaveplatform/artifactweave/internal/federation/core/sync"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// StreamDispatchSettled reports completion only after the worker retired
// the dispatch. A parked failure would also stop sending, but fails the test.
func (in *Instance) StreamDispatchSettled(t testing.TB, peer, stream string) bool {
	t.Helper()
	it, err := in.openStore(t).WorkQueue().Get(t.Context(), streamsync.SendKind, peer+" "+stream)
	if errors.Is(err, kernel.ErrNotFound) {
		return true
	}
	if err != nil {
		t.Fatal(err)
	}
	if it.State == work.WorkParked {
		t.Fatalf("%s parked dispatch to %s on %s", in.Name, peer, stream)
	}
	return false
}

// StreamHead reads the sender's committed checkpoint, even after pruning.
func (in *Instance) StreamHead(t testing.TB, stream string) outbox.StreamHead {
	t.Helper()
	h, err := in.openStore(t).Outbox().Head(t.Context(), in.Identity(t).InstanceID, stream)
	if err != nil {
		t.Fatalf("read %s stream head for %s: %v", in.Name, stream, err)
	}
	return h
}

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
	// The cursor is first written when the peer first acknowledges, so a
	// poll that starts sooner sees none: that is nothing acknowledged yet,
	// not a fault (a stop-all reset raced it on a slow runner).
	if errors.Is(err, kernel.ErrNotFound) {
		return outbox.PeerCursor{}
	}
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

// QueuedEventTime reads the saved HLC without returning the event's contents.
func (in *Instance) QueuedEventTime(t testing.TB, stream string, seq int64) outbox.HLC {
	t.Helper()
	entries, err := in.openStore(t).Outbox().Read(t.Context(), in.Identity(t).InstanceID, stream, seq-1, 1)
	if err != nil || len(entries) != 1 || entries[0].Seq != seq {
		t.Fatalf("expected a queued entry at %d: %v", seq, err)
	}
	return entries[0].Time
}

// DeploymentHistory reads the ordered checksums of committed file writes
// from the module events that Start retains for the whole scenario.
func (in *Instance) DeploymentHistory(t testing.TB, repo, path string) []string {
	t.Helper()
	origin := in.Identity(t).InstanceID
	events, _, err := in.openStore(t).Events().Next(t.Context(), origin, bundleEventsConsumer, kernel.MaxLimit)
	if err != nil || len(events) == kernel.MaxLimit {
		t.Fatalf("incomplete deployment history: %v", err)
	}
	var history []string
	for _, event := range events {
		if event.Topic != artifactsapi.ArtifactDeployed {
			continue
		}
		var deployed artifactsapi.ArtifactEvent
		if err := json.Unmarshal(event.Payload, &deployed); err != nil {
			t.Fatal("invalid deployment record")
		}
		if deployed.Item.Repository.Key == repo && deployed.Item.Path == path {
			history = append(history, deployed.SHA256)
		}
	}
	return history
}

// KnowsDistributionStream reports whether the instance still registers the
// distribution stream or keeps a cursor of peer on it.
func (in *Instance) KnowsDistributionStream(t testing.TB, peer, stream string) bool {
	t.Helper()
	st := in.openStore(t)
	_, err := st.DistributionStreams().Get(t.Context(), stream)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		t.Fatal(err)
	}
	registered := err == nil
	_, err = st.Outbox().Cursor(t.Context(), peer, stream)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		t.Fatal(err)
	}
	return registered || err == nil
}
