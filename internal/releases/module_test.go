package releases

import (
	"context"
	"errors"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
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
	// Without access contracts the security operations and the authoriser
	// fall back: 501, and administrators alone.
	if s := distributionAPI.Security; s.Permissions != nil || s.Tokens != nil || s.Identity != nil {
		t.Fatalf("security without access = %+v", s)
	}
	if m.Authoriser().Permissions != nil {
		t.Fatal("authoriser without access has permissions")
	}

	tokens := &accessapitest.Tokens{}
	m, err = New(Deps{Store: nothingStore{}, Access: accessapi.API{Tokens: tokens}})
	if err != nil {
		t.Fatal(err)
	}
	if d, _ := m.HTTP(); d.Security.Tokens != tokens {
		t.Fatalf("security = %+v, want access's tokens", d.Security)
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
	// Without bundle content writes the Artifactory view answers 501; with
	// them it is served over the store and its work queue.
	if releaseBundles.View != nil {
		t.Fatal("the view served without bundle content writes")
	}
	m, err = New(Deps{Store: queueStore{}, BundleItems: noItems{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, r := m.HTTP(); r.View == nil || r.View.Items == nil || r.View.Store == nil {
		t.Fatalf("view not served: %+v", r.View)
	}
}

// queueStore is nothingStore with a work queue to hand out.
type queueStore struct{ nothingStore }

func (queueStore) WorkQueue() work.WorkQueue { return nil }

type noItems struct{ artifactsapi.BundleItems }

// TestUnitModuleSigningKeys: without BundleKeys the key operations answer
// 501 and without TrustedKeys there is no verifier; with them the key
// service and the verifier are access's.
func TestUnitModuleSigningKeys(t *testing.T) {
	m, err := New(Deps{Store: nothingStore{}})
	if err != nil {
		t.Fatal(err)
	}
	if d, _ := m.HTTP(); d.Keys != nil || m.Verifier() != nil {
		t.Fatalf("keys served without a store: %+v, %v", d.Keys, m.Verifier())
	}
	access := accesstest.New(t).API()
	m, err = New(Deps{Store: nothingStore{}, BundleKeys: access.BundleSigningKeys, TrustedKeys: access.TrustedKeys})
	if err != nil {
		t.Fatal(err)
	}
	d, _ := m.HTTP()
	if d.Keys == nil || d.Keys.Store != access.BundleSigningKeys || d.Keys.Propagator != nil {
		t.Fatalf("keys = %+v", d.Keys)
	}
	if m.Verifier() != access.TrustedKeys {
		t.Fatal("verifier is not access's trusted keys")
	}
}

type noQueries struct{}

func (noQueries) Resolve(context.Context, string) ([]artifactsapi.BundleItem, error) { return nil, nil }
