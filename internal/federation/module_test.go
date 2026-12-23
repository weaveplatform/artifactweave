package federation_test

import (
	"testing"

	"github.com/weaveplatform/artifactweave/internal/federation"
)

func TestUnitFederationConstructionDoesNoIO(t *testing.T) {
	if m, err := federation.New(federation.Deps{}); m != nil || err == nil {
		t.Fatal("constructor accepted missing store")
	}
	m, err := federation.New(federation.Deps{Store: struct{ federation.Store }{}})
	if m == nil || err != nil {
		t.Fatal("constructor accessed dependencies", err)
	}
	// The composition root takes the lifecycle while it assembles the
	// modules, before any store is open: building it must not reach the
	// store either. This store panics on any call.
	if m.RepositoryLifecycle() == nil {
		t.Fatal("no repository lifecycle")
	}
}
