package federation_test

import (
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/federation"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// TestUnitGridMonitoringNeedsTheAccessStream: Grid monitoring exists once
// OpenStreams has registered the access stream, and reads it through the
// module's JPD view and store.
func TestUnitGridMonitoringNeedsTheAccessStream(t *testing.T) {
	if (*federation.Module)(nil).GridMonitoring() != nil {
		t.Fatal("monitoring on no module")
	}
	store := inmem.New()
	access := pushAccess()
	access.IdentityApplier = identityApplier{}
	m, err := federation.New(federation.Deps{Store: store, Access: access})
	if err != nil {
		t.Fatal(err)
	}
	if m.GridMonitoring() != nil {
		t.Fatal("monitoring before OpenStreams")
	}
	blobs, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	queue, err := work.New(store, work.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.OpenStreams(federation.StreamOptions{
		Blobs: blobs, Remote: noRemote{}, Queue: queue, IdentityFeed: &identityFeed{},
	}); err != nil {
		t.Fatal(err)
	}
	got := m.GridMonitoring()
	if got == nil || got.Store == nil || got.Access == nil || got.Grid.Store == nil {
		t.Fatalf("monitoring after OpenStreams: %+v", got)
	}
}
