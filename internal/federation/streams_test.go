package federation_test

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/federation"
	"github.com/weaveplatform/artifactweave/internal/federation/core/accessfed"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/port"
	streamsync "github.com/weaveplatform/artifactweave/internal/federation/core/sync"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

type noRemote struct{}

func (noRemote) Push(context.Context, model.Peer, streamsync.Batch) (outbox.StreamPosition, error) {
	return outbox.StreamPosition{}, nil
}

func (noRemote) Pull(context.Context, model.Peer, string, outbox.StreamPosition, int) (streamsync.Page, error) {
	return streamsync.Page{}, nil
}

func (noRemote) Snapshot(context.Context, model.Peer, string, string, outbox.StreamPosition, int) (streamsync.SnapshotPage, error) {
	return streamsync.SnapshotPage{}, nil
}

func (noRemote) FetchBlob(context.Context, model.Peer, string, func(io.Reader) error) error {
	return nil
}

// TestUnitOpenStreams builds the delivery engine with no stream kind,
// registers its work once the engine is open, and refuses a store or
// options it cannot deliver with.
func TestUnitOpenStreams(t *testing.T) {
	store := inmem.New()
	blobs, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m, err := federation.New(federation.Deps{Store: store, Access: pushAccess()})
	if err != nil {
		t.Fatal(err)
	}
	if m.Streams() != nil || (*federation.Module)(nil).Streams() != nil {
		t.Fatal("streams before OpenStreams")
	}
	queue, err := work.New(store, work.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.OpenStreams(federation.StreamOptions{Blobs: blobs, Queue: queue}); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("no remote: %v", err)
	}
	e, err := m.OpenStreams(federation.StreamOptions{Blobs: blobs, Remote: noRemote{}, Queue: queue})
	if err != nil {
		t.Fatal(err)
	}
	if m.Streams() != e || len(e.Kinds.Kinds()) != 0 {
		t.Fatal("the engine is not the module's, or has a kind")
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
	if _, err := store.WorkQueue().Get(t.Context(), streamsync.SweepKind, "streams"); err != nil {
		t.Fatalf("the sweep is not queued: %v", err)
	}
	m.Close()

	narrow, err := federation.New(federation.Deps{Store: narrowStore{store}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := narrow.OpenStreams(federation.StreamOptions{}); !errors.Is(err, kernel.ErrStore) {
		t.Fatalf("a store without an outbox: %v", err)
	}
}

// narrowStore is federation's store without the outbox and peer records.
type narrowStore struct{ federation.Store }

// identityFeed records the feed OpenStreams gives the store.
type identityFeed struct{ feed accessapi.IdentityFeed }

func (f *identityFeed) SetIdentityFeed(feed accessapi.IdentityFeed) { f.feed = feed }

// identityApplier is the access module's applier; the wiring never calls
// it.
type identityApplier struct{ accessapi.IdentityApplier }

// TestUnitOpenStreamsRegistersTheAccessStream checks the AFED-03 wiring:
// given an identity feed, OpenStreams registers the access stream kind,
// makes it the store's identity feed and builds the target service, whose
// broadcast work RegisterWork then handles; without the access module's
// applier it refuses.
func TestUnitOpenStreamsRegistersTheAccessStream(t *testing.T) {
	store := inmem.New()
	blobs, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	queue, err := work.New(store, work.Options{})
	if err != nil {
		t.Fatal(err)
	}
	opts := federation.StreamOptions{Blobs: blobs, Remote: noRemote{}, Queue: queue, IdentityFeed: &identityFeed{}}

	bare, err := federation.New(federation.Deps{Store: store, Access: pushAccess()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bare.OpenStreams(opts); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("no identity applier: %v", err)
	}
	if bare.AccessFederation() != nil || (*federation.Module)(nil).AccessFederation() != nil {
		t.Fatal("a target service without the access stream")
	}

	access := pushAccess()
	access.IdentityApplier = identityApplier{}
	access.Authorizer = &accessapitest.Authorizer{DecideFunc: func(_ context.Context, s accessapi.Subject, _ bool) (accessapi.Decider, error) {
		return &accessapitest.Decider{Admin: s.Name == "admin"}, nil
	}}
	m, err := federation.New(federation.Deps{Store: store, Access: access})
	if err != nil {
		t.Fatal(err)
	}
	if m.AccessFederation() != nil {
		t.Fatal("a target service before OpenStreams")
	}
	feed := &identityFeed{}
	opts.IdentityFeed = feed
	e, err := m.OpenStreams(opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := e.Kinds.For(model.AccessStream); !ok {
		t.Fatal("the access stream kind is not registered")
	}
	if _, ok := feed.feed.(accessfed.Stream); !ok {
		t.Fatalf("the identity feed is %T, want the access stream", feed.feed)
	}
	targets := m.AccessFederation()
	if targets == nil {
		t.Fatal("no target service")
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
	// A broadcast queued for a target that no longer exists completes.
	if err := store.WorkQueue().Enqueue(t.Context(), accessfed.BroadcastKind, "gone", nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	if ran, err := queue.RunDue(t.Context(), accessfed.BroadcastKind); err != nil || ran != 1 {
		t.Fatalf("broadcast work ran %d: %v", ran, err)
	}
	// The target service is the pairing administrator's alone.
	if _, err := targets.List(kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "u"})); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("a user lists targets: %v", err)
	}
	admin := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
	if list, err := targets.List(admin); err != nil || len(list) != 0 {
		t.Fatalf("targets = %v, %v", list, err)
	}
	m.Close()
}

// streamOnlyStore delivers streams but holds no platform records or work
// queue, so it cannot carry the access stream.
type streamOnlyStore struct {
	federation.Store
	s streamsync.Store
}

func (s streamOnlyStore) Peers() port.PeerStore            { return s.s.Peers() }
func (s streamOnlyStore) Outbox() outbox.OutboxStore       { return s.s.Outbox() }
func (s streamOnlyStore) Resyncs() port.StreamResyncStore  { return s.s.Resyncs() }
func (s streamOnlyStore) Snapshots() port.SnapshotStore    { return s.s.Snapshots() }
func (s streamOnlyStore) Federation() port.FederationStore { return s.s.Federation() }
func (s streamOnlyStore) Instance() instance.InstanceStore { return s.s.Instance() }

func TestUnitOpenStreamsRefusesTheAccessStreamWithoutItsStore(t *testing.T) {
	store := inmem.New()
	blobs, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	queue, err := work.New(store, work.Options{})
	if err != nil {
		t.Fatal(err)
	}
	access := pushAccess()
	access.IdentityApplier = identityApplier{}
	m, err := federation.New(federation.Deps{Store: streamOnlyStore{store, store}, Access: access})
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.OpenStreams(federation.StreamOptions{Blobs: blobs, Remote: noRemote{}, Queue: queue, IdentityFeed: &identityFeed{}})
	if !errors.Is(err, kernel.ErrStore) {
		t.Fatalf("a store without platform records: %v", err)
	}
}
