package federation_test

import (
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/federation"
)

// TestUnitGridMonitoringNeedsTheIdentityApplier: Grid monitoring reads the
// access stream through the access module's identity applier, and is
// absent without it.
func TestUnitGridMonitoringNeedsTheIdentityApplier(t *testing.T) {
	if (*federation.Module)(nil).GridMonitoring() != nil {
		t.Fatal("monitoring on no module")
	}
	store := inmem.New()
	bare, err := federation.New(federation.Deps{Store: store, Access: pushAccess()})
	if err != nil {
		t.Fatal(err)
	}
	if bare.GridMonitoring() != nil {
		t.Fatal("monitoring without the identity applier")
	}
	access := pushAccess()
	access.IdentityApplier = identityApplier{}
	m, err := federation.New(federation.Deps{Store: store, Access: access})
	if err != nil {
		t.Fatal(err)
	}
	got := m.GridMonitoring()
	if got == nil || got.Store == nil || got.Access == nil || got.Grid.Store == nil {
		t.Fatalf("monitoring: %+v", got)
	}
}
