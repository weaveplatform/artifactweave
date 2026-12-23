package federation_test

import (
	"errors"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/federation"
	"github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

// TestUnitDistributionPeers reads the edges through the module: a peer
// paired for distribution that reported the edge role, with the status the
// probe interval's stale window derives, and this instance's own report
// from Deps.Distribution with the instance id for its default site name.
func TestUnitDistributionPeers(t *testing.T) {
	store := inmem.New()
	if err := instance.EnsureInstance(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	seen := time.Now().Add(-3 * time.Second)
	edge := model.Peer{
		InstanceID: "jfrt@00000000-0000-4000-8000-000000000001", BaseURL: "https://edge.example.com",
		ProtocolVersion: instance.ProtocolVersion, UseCases: []model.UseCase{model.UseDistribution},
		Status: model.PeerOnline, LastSeen: seen,
	}.WithSite(model.DistributionSite{EdgeRole: true, SiteName: "edge-pt", CountryCode: "PT"})
	if err := store.Peers().Put(t.Context(), edge); err != nil {
		t.Fatal(err)
	}
	m, err := federation.New(federation.Deps{
		Store: store, Access: pushAccess(), Distribution: api.DistributionSite{CityName: "Cardiff", CountryCode: "GB"},
	})
	if err != nil {
		t.Fatal(err)
	}
	peers := m.DistributionPeers()
	// Taken before OpenLiveness, the listing still uses its window: three
	// seconds unseen is OFFLINE with a one-second interval.
	m.OpenLiveness(&probeRemote{}, time.Second)
	edges, err := peers.Edges(t.Context())
	if err != nil || len(edges) != 1 || edges[0].InstanceID != edge.InstanceID || edges[0].SiteName != "edge-pt" ||
		edges[0].Status != api.JPDOffline {
		t.Fatalf("Edges = %+v, %v", edges, err)
	}
	if one, err := peers.Edge(t.Context(), edge.InstanceID); err != nil || one != edges[0] {
		t.Fatalf("Edge = %+v, %v", one, err)
	}
	if _, err := peers.Edge(t.Context(), "jfrt@none"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("Edge of no peer: %v", err)
	}
	id, err := store.Instance().Get(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	self, err := peers.Self(t.Context())
	if err != nil || self != (api.DistributionPeer{
		InstanceID: id.InstanceID, SiteName: id.InstanceID, CityName: "Cardiff", CountryCode: "GB",
		Status: api.JPDOnline,
	}) {
		t.Fatalf("Self = %+v, %v", self, err)
	}
	// The local JPD carries the same name and location (#2111).
	local, err := m.Topology().JPD(t.Context(), id.InstanceID)
	if err != nil || local.Name != self.SiteName ||
		local.Location != (api.JPDLocation{CityName: self.CityName, CountryCode: self.CountryCode}) {
		t.Fatalf("local JPD = %+v, %v, want Self's site %+v", local, err, self)
	}

	// A store without peer records has no listing.
	bare, err := federation.New(federation.Deps{Store: struct{ federation.Store }{store}})
	if err != nil {
		t.Fatal(err)
	}
	if bare.DistributionPeers() != nil {
		t.Fatal("a store without peers lists edges")
	}
}
