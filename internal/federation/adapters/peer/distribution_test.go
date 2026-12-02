package peer_test

import (
	"context"
	"errors"
	"net/http"
	"testing"

	peeradapter "github.com/weaveplatform/artifactweave/internal/federation/adapters/peer"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/pairing"
)

// TestUnitDistributionOverSignedTransport pairs a source and an edge for
// distribution through their signed peer APIs (protocol 1.2). Each side
// records what the other reported of its own distribution settings, the
// edge's default site name as its instance id. A status read carries the
// report both ways: the source's read of the edge records the edge's
// change, and when the source cannot reach the edge, the edge's read of
// the source does.
func TestUnitDistributionOverSignedTransport(t *testing.T) {
	src, edge := newNode(t), newNode(t)
	connect(t, src, edge)
	edge.svc.Site = model.DistributionSite{EdgeRole: true, SiteName: "edge-pt", CityName: "Lisbon", CountryCode: "PT"}
	tok, err := src.svc.Issue(t.Context(), model.UseDistribution, src.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if err := edge.svc.Redeem(t.Context(), model.UseDistribution, tok, edge.srv.URL); err != nil {
		t.Fatal(err)
	}
	recordOfEdge := src.peers(t)[0]
	if recordOfEdge.Site() != edge.svc.Site || !recordOfEdge.Has(model.UseDistribution) {
		t.Fatalf("source's record of the edge: %+v", recordOfEdge)
	}
	if got, want := edge.peers(t)[0].Site(), (model.DistributionSite{SiteName: src.id(t).InstanceID}); got != want {
		t.Fatalf("edge's record of the source: %+v, want %+v", got, want)
	}

	// The edge restarts in Porto; the source's next read records it.
	edge.svc.Site.CityName = "Porto"
	src.svc.Prober = peeradapter.StatusRemote{Factory: src.remote.Factory}
	if err := src.svc.Probe(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := src.peers(t)[0]; got.CityName != "Porto" || !got.EdgeRole || got.DisplayName != "edge-pt" {
		t.Fatalf("after the source's read: %+v", got)
	}

	// The source cannot reach the edge, which pulls: the edge's own read of
	// the source carries its report.
	pulled := src.peers(t)[0]
	pulled.Delivery = model.DeliveryPulled
	if err := src.store.Peers().Put(t.Context(), pulled); err != nil {
		t.Fatal(err)
	}
	edge.svc.Site = model.DistributionSite{CityName: "Faro", CountryCode: "PT"}
	st, err := peeradapter.StatusRemote{Factory: edge.remote.Factory}.Status(t.Context(), edge.peers(t)[0],
		&model.DistributionSite{SiteName: edge.id(t).InstanceID, CityName: "Faro", CountryCode: "PT"})
	if err != nil {
		t.Fatal(err)
	}
	if st.Distribution == nil || st.Distribution.SiteName != src.id(t).InstanceID {
		t.Fatalf("the source's answer to a distribution peer: %+v", st.Distribution)
	}
	got := src.peers(t)[0]
	if want := (model.DistributionSite{SiteName: edge.id(t).InstanceID, CityName: "Faro", CountryCode: "PT"}); got.Site() != want ||
		got.DisplayName != "" {
		t.Fatalf("after the edge's read: %+v", got)
	}
}

// TestUnitDistributionRefusals: a redeemer speaking 1.1, or one sending no
// valid report, is refused distribution with 400 and leaves no record; a
// status answer without a report, as a 1.1 peer gives, decodes to none.
func TestUnitDistributionRefusals(t *testing.T) {
	a, b := newNode(t), newNode(t)
	connect(t, a, b)
	id := b.id(t)
	for name, req := range map[string]pairing.Request{
		"1.1": {
			InstanceID: id.InstanceID, BaseURL: b.srv.URL, PublicKey: id.PublicKey, ProtocolVersion: "1.1",
			Distribution: &model.DistributionSite{SiteName: "edge"},
		},
		"no report": {InstanceID: id.InstanceID, BaseURL: b.srv.URL, PublicKey: id.PublicKey, ProtocolVersion: "1.2"},
		"bad country": {
			InstanceID: id.InstanceID, BaseURL: b.srv.URL, PublicKey: id.PublicKey, ProtocolVersion: "1.2",
			Distribution: &model.DistributionSite{SiteName: "edge", CountryCode: "UK"},
		},
	} {
		tok, err := a.svc.Issue(t.Context(), model.UseDistribution, a.srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := pairing.Parse(tok)
		if err != nil {
			t.Fatal(err)
		}
		req.Nonce = parsed.Nonce
		var status *pairing.StatusError
		if _, err := b.remote.Pair(t.Context(), a.srv.URL, req); !errors.As(err, &status) || status.Status != http.StatusBadRequest {
			t.Fatalf("%s: %v", name, err)
		}
		if len(a.peers(t)) != 0 {
			t.Fatalf("%s: a refused redeem left a record", name)
		}
		// The refusal leaves the nonce unspent: the same token pairs once
		// the redeemer speaks 1.2 and reports its site.
		req.ProtocolVersion, req.Distribution = "1.2", &model.DistributionSite{SiteName: "edge"}
		ans, err := b.remote.Pair(t.Context(), a.srv.URL, req)
		if err != nil || ans.Distribution == nil || ans.Distribution.SiteName != a.id(t).InstanceID {
			t.Fatalf("%s retried: %+v %v", name, ans, err)
		}
		if err := a.svc.Drop(t.Context(), id.InstanceID, model.UseDistribution); err != nil {
			t.Fatal(err)
		}
	}

	// A 1.1 answer carries no report.
	n := newStatusNode(t, b, noReport{})
	connect(t, b, &instanceNode{srv: n.srv})
	st, err := peeradapter.StatusRemote{Factory: b.remote.Factory}.Status(t.Context(),
		model.Peer{InstanceID: n.id.InstanceID, BaseURL: n.srv.URL, PublicKey: n.id.PublicKey},
		&model.DistributionSite{SiteName: "edge"})
	if err != nil || st.Distribution != nil || st.ProtocolVersion != "1.1" {
		t.Fatalf("a 1.1 answer: %+v %v", st, err)
	}
}

// noReport answers a status read as a 1.1 peer does, with no
// distribution report, whatever the caller sent.
type noReport struct{}

func (noReport) Describe(_ context.Context, _ model.Peer, reported *model.DistributionSite, _ string) (pairing.PeerStatus, error) {
	if reported == nil || reported.SiteName != "edge" {
		return pairing.PeerStatus{}, errors.New("the caller's report did not arrive")
	}
	return pairing.PeerStatus{InstanceID: "jfrt@old", ProtocolVersion: "1.1", UseCases: []model.UseCase{}}, nil
}
