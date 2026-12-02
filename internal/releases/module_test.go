package releases

import (
	"context"
	"errors"
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
)

// nothingStore is a Store whose every call panics, because its embedded
// Store is nil: New over it succeeding shows construction does no I/O.
type nothingStore struct{ Store }

func TestUnitNewRefusesNilStoreAndDoesNoIO(t *testing.T) {
	if _, err := New(Deps{}); !errors.Is(err, errNoStore) {
		t.Fatalf("New without a store = %v", err)
	}
	m, err := New(Deps{Store: nothingStore{}, InstanceID: "jfrt@01234567-89ab-4cde-8f01-23456789abcd"})
	if err != nil {
		t.Fatal(err)
	}
	_ = m.API()
	distributionAPI, releaseBundles := m.HTTP()
	if distributionAPI == nil || distributionAPI.System == nil || releaseBundles == nil {
		t.Fatalf("HTTP() = %v, %v", distributionAPI, releaseBundles)
	}
	if got := distributionAPI.System.ServiceID(); got != "jfds@01234567-89ab-4cde-8f01-23456789abcd" {
		t.Fatalf("service id %q", got)
	}
	// Without bundle query resolution the versions answer 501; with it they
	// are served over the same store.
	if distributionAPI.Bundles != nil {
		t.Fatal("versions served without bundle query resolution")
	}
	m, err = New(Deps{Store: nothingStore{}, BundleQueries: noQueries{}})
	if err != nil {
		t.Fatal(err)
	}
	if d, _ := m.HTTP(); d.Bundles == nil || d.Bundles.Queries == nil {
		t.Fatalf("versions not served: %+v", d.Bundles)
	}
}

type noQueries struct{}

func (noQueries) Resolve(context.Context, string) ([]artifactsapi.BundleItem, error) { return nil, nil }
