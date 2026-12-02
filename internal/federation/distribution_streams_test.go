package federation_test

import (
	"errors"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/federation"
	"github.com/weaveplatform/artifactweave/internal/federation/core/distfed"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
)

// distributionApplier is the releases module's applier, unused here.
type distributionApplier struct {
	releasesapi.DistributionApplier
}

// TestUnitOpenStreamsRegistersTheDistributionStream checks the DIST-04
// wiring: given the releases module's applier, OpenStreams registers the
// distribution stream kind, ranks its streams for dispatch and returns its
// transport, and RegisterWork queues the streams' retirement; a store
// without the registry refuses it.
func TestUnitOpenStreamsRegistersTheDistributionStream(t *testing.T) {
	store := inmem.New()
	blobs, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	queue, err := work.New(store, work.Options{})
	if err != nil {
		t.Fatal(err)
	}
	m, err := federation.New(federation.Deps{Store: store, Access: pushAccess()})
	if err != nil {
		t.Fatal(err)
	}
	if m.DistributionTransport() != nil || (*federation.Module)(nil).DistributionTransport() != nil {
		t.Fatal("a transport before OpenStreams")
	}
	e, err := m.OpenStreams(federation.StreamOptions{
		Blobs: blobs, Remote: noRemote{}, Queue: queue, Distribution: distributionApplier{},
	})
	if err != nil {
		t.Fatal(err)
	}
	stream := model.DistributionStream(1, "jfrt@edge")
	if _, ok := e.Kinds.For(stream); !ok {
		t.Fatal("the distribution stream kind is not registered")
	}
	if _, ok := m.DistributionTransport().(distfed.Transport); !ok {
		t.Fatalf("the transport is %T", m.DistributionTransport())
	}
	if err := store.DistributionStreams().Register(t.Context(), model.DistributionJob{
		Stream: stream, Peer: "jfrt@edge", Role: model.DistributionSource, Priority: releasesapi.PriorityHigh,
		State: model.DistributionOpen,
	}); err != nil {
		t.Fatal(err)
	}
	if e.Priority == nil || e.Priority(t.Context(), stream) != releasesapi.PriorityHigh || e.Priority(t.Context(), "repo:x") != 0 {
		t.Fatal("the engine does not rank distribution streams by their jobs")
	}
	if err := m.OpenPush(t.Context(), struct{ artifactsapi.TransferSource }{}, federation.PushOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := m.OpenPull(t.Context(), struct{ artifactsapi.PullSource }{}); err != nil {
		t.Fatal(err)
	}
	if err := m.RegisterWork(t.Context(), queue); err != nil {
		t.Fatal(err)
	}
	if _, err := store.WorkQueue().Get(t.Context(), distfed.RetireKind, "streams"); err != nil {
		t.Fatalf("retirement is not queued: %v", err)
	}
	if ran, err := queue.RunDue(t.Context(), distfed.RetireKind); err != nil || ran != 1 {
		t.Fatalf("retirement ran %d: %v", ran, err)
	}
	m.Close()

	narrow, err := federation.New(federation.Deps{Store: streamOnlyStore{store, store}, Access: pushAccess()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := narrow.OpenStreams(federation.StreamOptions{
		Blobs: blobs, Remote: noRemote{}, Queue: queue, Distribution: distributionApplier{},
	}); !errors.Is(err, kernel.ErrStore) {
		t.Fatalf("a store without the registry: %v", err)
	}
}
