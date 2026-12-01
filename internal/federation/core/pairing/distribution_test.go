package pairing_test

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/pairing"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

var edgePT = model.DistributionSite{EdgeRole: true, SiteName: "edge-pt", CityName: "Lisbon", CountryCode: "PT"}

// TestUnitDistributionPairingReports pairs a source and an edge for
// distribution: each records what the other reported, whichever side
// issued, the source's default site name as its instance id. Pairing
// another use case afterwards keeps the report, and dropping distribution
// leaves the record as the other use case's.
func TestUnitDistributionPairingReports(t *testing.T) {
	for _, edgeIssues := range []bool{false, true} {
		net := newNetwork()
		src, edge := net.add(t, "https://src.example.com"), net.add(t, "https://edge.example.com")
		edge.svc.Site = edgePT
		if edgeIssues {
			pair(t, edge, src, model.UseDistribution)
		} else {
			pair(t, src, edge, model.UseDistribution)
		}
		if got := record(t, src, edge).Site(); got != edgePT {
			t.Fatalf("edge issues %t: source records %+v", edgeIssues, got)
		}
		if got, want := record(t, edge, src).Site(), (model.DistributionSite{SiteName: src.store.identity().InstanceID}); got != want {
			t.Fatalf("edge issues %t: edge records %+v", edgeIssues, got)
		}
		// Another use case paired later changes none of it, even though the
		// edge now reports something else.
		edge.svc.Site = model.DistributionSite{SiteName: "elsewhere"}
		pair(t, src, edge, model.UseFederatedRepo)
		if got := record(t, src, edge); got.Site() != edgePT || fmt.Sprint(got.UseCases) != "[distribution federated-repo/*]" {
			t.Fatalf("after federated-repo: %+v", got)
		}
		must(0, src.svc.Drop(t.Context(), edge.store.identity().InstanceID, model.UseDistribution))
		if got := record(t, src, edge); got.Has(model.UseDistribution) || got.Site() != edgePT {
			t.Fatalf("after dropping distribution: %+v", got)
		}
	}
}

// TestUnitDistributionMinorVersion refuses distribution with a 1.1 peer
// either way round, with the minor-version refusal, and pairs the use
// cases 1.1 serves.
func TestUnitDistributionMinorVersion(t *testing.T) {
	net := newNetwork()
	a, b := net.add(t, "https://a.example.com"), net.add(t, "https://b.example.com")
	// The issuer speaks 1.1: the redeemer refuses its answer and tells it
	// to drop the record.
	net.answer = func(ans pairing.Answer) pairing.Answer {
		ans.ProtocolVersion = "1.1"
		return ans
	}
	tok := must(a.svc.Issue(t.Context(), model.UseDistribution, a.base))
	refusal(t, b.svc.Redeem(t.Context(), model.UseDistribution, tok, b.base),
		"The issuing instance speaks peer protocol 1.1, which cannot pair distribution")
	if len(a.store.peers(t))+len(b.store.peers(t)) != 0 {
		t.Fatal("a refused 1.1 issuer left a record")
	}
	for _, use := range []model.UseCase{
		model.UseFederatedRepo, model.UseFederatedRepoRead, model.UseAccessFederation, model.UsePlatformFederation,
	} {
		if use == model.UseAccessFederation {
			continue // needs token keys, which TestUnitAccessFederation* cover with 1.1
		}
		pair(t, a, b, use)
	}
	net.answer = nil

	// The redeemer speaks 1.1: the issuer refuses it and the nonce stays.
	tok = must(a.svc.Issue(t.Context(), model.UseDistribution, a.base))
	parsed := must(pairing.Parse(tok))
	id := b.store.identity()
	req := pairing.Request{
		Nonce: parsed.Nonce, InstanceID: id.InstanceID, BaseURL: b.base, PublicKey: id.PublicKey,
		ProtocolVersion: "1.1", Distribution: &edgePT,
	}
	if _, err := a.svc.Accept(t.Context(), req, a.base); !errors.Is(err, pairing.ErrMinorVersion) {
		t.Fatalf("1.1 redeemer: %v", err)
	}
	req.ProtocolVersion = pairing.Version(id.ProtocolVersion)
	if _, err := a.svc.Accept(t.Context(), req, a.base); err != nil {
		t.Fatalf("the same nonce at 1.2: %v", err)
	}
}

// TestUnitDistributionInvalidReports refuses a redeem without a valid
// report, either way round, and leaves no record of distribution.
func TestUnitDistributionInvalidReports(t *testing.T) {
	net := newNetwork()
	a, b := net.add(t, "https://a.example.com"), net.add(t, "https://b.example.com")
	id := b.store.identity()
	for _, bad := range []*model.DistributionSite{nil, {}, {SiteName: "x", CountryCode: "uk"}} {
		parsed := must(pairing.Parse(must(a.svc.Issue(t.Context(), model.UseDistribution, a.base))))
		_, err := a.svc.Accept(t.Context(), pairing.Request{
			Nonce: parsed.Nonce, InstanceID: id.InstanceID, BaseURL: b.base, PublicKey: id.PublicKey,
			ProtocolVersion: pairing.Version(id.ProtocolVersion), Distribution: bad,
		}, a.base)
		if !errors.Is(err, pairing.ErrInvalidSite) || !errors.Is(err, kernel.ErrInvalid) {
			t.Fatalf("redeemer's report %+v: %v", bad, err)
		}
	}
	// The issuer answers without one.
	net.answer = func(ans pairing.Answer) pairing.Answer {
		ans.Distribution = nil
		return ans
	}
	tok := must(a.svc.Issue(t.Context(), model.UseDistribution, a.base))
	refusal(t, b.svc.Redeem(t.Context(), model.UseDistribution, tok, b.base),
		"The issuing instance did not report a valid distribution site")
	if len(a.store.peers(t))+len(b.store.peers(t)) != 0 {
		t.Fatal("a refused answer left a record")
	}
}

// TestUnitDistributionStatusRefresh: a status read carries the report both
// ways. The source's read of the edge records the edge's change, and only
// a change is written; an answer without a valid report keeps the record.
// When the source cannot reach the edge, the edge's own read of the source
// records it.
func TestUnitDistributionStatusRefresh(t *testing.T) {
	net := newNetwork()
	src, edge := net.add(t, "https://src.example.com"), net.add(t, "https://edge.example.com")
	edge.svc.Site = edgePT
	pair(t, src, edge, model.UseDistribution)
	src.svc.Prober = &statusRemote{net: net, from: src}

	edge.svc.Site.CityName = "Porto"
	must(0, src.svc.Probe(t.Context()))
	if got := record(t, src, edge).Site(); got.CityName != "Porto" || !got.EdgeRole {
		t.Fatalf("after a read: %+v", got)
	}
	// The edge read the source's report too, from the source's read.
	if got := record(t, edge, src).Site(); got.SiteName != src.store.identity().InstanceID {
		t.Fatalf("edge's record of the source: %+v", got)
	}
	// Unchanged: no write, so a failing one goes unseen.
	faulty := *src.svc
	faulty.Store = faultStore{src.store, map[string]bool{"SetDistributionSite": true}}
	must(0, faulty.Probe(t.Context()))
	edge.svc.Site.EdgeRole = false
	if err := faulty.Probe(t.Context()); !errors.Is(err, kernel.ErrStore) {
		t.Fatalf("a changed report's failing write: %v", err)
	}
	must(0, src.svc.Probe(t.Context()))
	if record(t, src, edge).EdgeRole {
		t.Fatal("the edge turned its role off and the source still records it")
	}

	// An invalid report is ignored.
	edge.svc.Site = model.DistributionSite{SiteName: "x", CountryCode: "ZZ"}
	must(0, src.svc.Probe(t.Context()))
	if got := record(t, src, edge); got.CountryCode != "PT" {
		t.Fatalf("an invalid report was recorded: %+v", got)
	}

	// Pulled: the edge reads the source, whose Describe records it.
	p := record(t, src, edge)
	p.Delivery = model.DeliveryPulled
	must(0, src.store.Peers().Put(t.Context(), p))
	edge.svc.Site = edgePT
	edge.svc.Prober = &statusRemote{net: net, from: edge}
	*src.clock = t0.Add(time.Minute)
	must(0, edge.svc.Probe(t.Context()))
	if got := record(t, src, edge); got.Site() != edgePT || !got.LastSeen.Equal(*src.clock) {
		t.Fatalf("after the pulled edge's read: %+v", got)
	}
	if _, err := faulty.Describe(t.Context(), record(t, src, edge),
		&model.DistributionSite{SiteName: "renamed"}, ""); !errors.Is(err, kernel.ErrStore) {
		t.Fatalf("describe's failing write: %v", err)
	}
	// A caller without distribution sends no report and gets none.
	st := must(src.svc.Describe(t.Context(), model.Peer{InstanceID: "jfrt@other"}, &edgePT, ""))
	if st.Distribution != nil {
		t.Fatalf("answered a caller without distribution %+v", st.Distribution)
	}
	// A probe that cannot read this instance's identity fails.
	noID := *src.svc
	noID.Store = faultStore{src.store, map[string]bool{"Instance": true}}
	if err := noID.Probe(t.Context()); err == nil {
		t.Fatal("a probe without an identity succeeded")
	}
}

// TestUnitDistributionPeers lists the peers paired for distribution that
// report the edge role, with their status, and this instance's own
// report; a peer that does not hold distribution or reports no edge role
// is none.
func TestUnitDistributionPeers(t *testing.T) {
	net := newNetwork()
	src := net.add(t, "https://src.example.com")
	edge, plain, federated := net.add(t, "https://edge.example.com"), net.add(t, "https://plain.example.com"),
		net.add(t, "https://fed.example.com")
	edge.svc.Site, federated.svc.Site = edgePT, edgePT
	src.svc.Site = model.DistributionSite{CityName: "Cardiff", CountryCode: "GB"}
	pair(t, src, edge, model.UseDistribution)
	pair(t, src, plain, model.UseDistribution)
	pair(t, src, federated, model.UseFederatedRepo)
	eid := edge.store.identity().InstanceID

	got := must(src.svc.Edges(t.Context()))
	want := api.DistributionPeer{
		InstanceID: eid, SiteName: "edge-pt", CityName: "Lisbon", CountryCode: "PT", EdgeRole: true,
		Status: api.JPDOnline, LastSeen: t0,
	}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("Edges = %+v", got)
	}
	if one := must(src.svc.Edge(t.Context(), eid)); one != want {
		t.Fatalf("Edge = %+v", one)
	}
	for _, id := range []string{plain.store.identity().InstanceID, federated.store.identity().InstanceID, "jfrt@none"} {
		if _, err := src.svc.Edge(t.Context(), id); !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("Edge(%s): %v", id, err)
		}
	}
	// A recorded PARTIAL stays: only a probe sees the failing use cases.
	p := must(src.store.Peers().Get(t.Context(), eid))
	p.Status = model.PeerPartial
	must(0, src.store.Peers().Put(t.Context(), p))
	if one := must(src.svc.Edge(t.Context(), eid)); one.Status != api.JPDStatus(model.PeerPartial) {
		t.Fatalf("partial edge: %+v", one)
	}
	// Past the stale window the edge reads OFFLINE.
	*src.clock = t0.Add(time.Hour)
	if one := must(src.svc.Edge(t.Context(), eid)); one.Status != api.JPDOffline {
		t.Fatalf("stale edge: %+v", one)
	}
	self := must(src.svc.Self(t.Context()))
	if self != (api.DistributionPeer{
		InstanceID: src.store.identity().InstanceID, SiteName: src.store.identity().InstanceID,
		CityName: "Cardiff", CountryCode: "GB", Status: api.JPDOnline,
	}) {
		t.Fatalf("Self = %+v", self)
	}
	// Unpaired, the edge is gone.
	must(0, src.svc.Unpair(t.Context(), model.UseDistribution, edge.base, false))
	if got := must(src.svc.Edges(t.Context())); len(got) != 0 {
		t.Fatalf("Edges after unpairing = %+v", got)
	}

	faulty := *src.svc
	faulty.Store = faultStore{src.store, map[string]bool{"List": true, "Get": true, "Instance": true}}
	if _, err := faulty.Edges(t.Context()); !errors.Is(err, kernel.ErrStore) {
		t.Errorf("Edges: %v", err)
	}
	if _, err := faulty.Edge(t.Context(), eid); !errors.Is(err, kernel.ErrStore) {
		t.Errorf("Edge: %v", err)
	}
	if _, err := faulty.Self(t.Context()); err == nil {
		t.Error("Self without an identity succeeded")
	}
}
