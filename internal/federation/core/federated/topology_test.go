package federated_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/federation/core/federated"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// putTopology stores topology key on s with sites naming the given peers;
// a peer id prefixed with "-" is a site in Pending Removal.
func putTopology(t *testing.T, s store, key string, peers ...string) {
	t.Helper()
	top := model.Topology{Key: key, Name: key}
	for _, p := range peers {
		site := model.TopologySite{PeerInstanceID: p, SiteName: p}
		if p[0] == '-' {
			site.PeerInstanceID, site.SiteName, site.PendingRemoval = p[1:], p[1:], true
		}
		top.Sites = append(top.Sites, site)
	}
	if err := s.Platform().PutTopology(t.Context(), top); err != nil {
		t.Fatal(err)
	}
}

func linkedTo(topology string, urls ...string) repo.Config {
	c := fed("fed", urls...)
	c.GridTopologyID = topology
	return c
}

func TestUnitMembershipAdmitDerivesMembersFromTopology(t *testing.T) {
	s := newStore(t)
	ms := membership(s)
	// "self" has no peer record, as this instance's own site has none, and
	// "gone" was unpaired since: neither is a member. c is pending removal.
	putTopology(t, s, "grid", "self", "b", "-c", "gone")

	c := linkedTo("grid")
	if err := ms.Admit(t.Context(), &c); err != nil {
		t.Fatal(err)
	}
	if got, want := urls(c), []string{bBase + "/fed", "{self}/fed"}; !slices.Equal(got, want) {
		t.Fatalf("members = %v, want %v", got, want)
	}

	// The topology replaces listed members: C, listed, is not a site; B,
	// listed under another key and disabled, keeps its flag with the
	// repository's own key; this instance's entry keeps its flags.
	putTopology(t, s, "grid", "self", "b")
	c = linkedTo("grid", cBase+"/fed", selfBase+"/artifactory/fed")
	c.Members = append(c.Members, repo.Member{URL: bBase + "/other", Enabled: repo.Flex(false)})
	c.Members[1].Enabled = repo.Flex(false)
	if err := ms.Admit(t.Context(), &c); err != nil {
		t.Fatal(err)
	}
	if got, want := urls(c), []string{bBase + "/fed", "{self}/fed"}; !slices.Equal(got, want) {
		t.Fatalf("members = %v, want %v", got, want)
	}
	if c.Members[0].Enabled.Bool() || c.Members[1].Enabled.Bool() {
		t.Fatalf("flags lost: %+v", c.Members)
	}

	// Reconcile stores the derived peers and queues configSync to them.
	if err := ms.Reconcile(t.Context(), linkedTo("grid"), true); err != nil {
		t.Fatal(err)
	}
	if got := s.members(t, "fed"); len(got) != 1 || got[0].PeerInstanceID != "b" || got[0].RemoteRepoKey != "fed" {
		t.Fatalf("stored members %+v", got)
	}
	if got := s.queued(t); !slices.Equal(got, []string{"b/fed"}) {
		t.Fatalf("queued %v", got)
	}
}

func TestUnitMembershipAdmitRefusesUnknownTopology(t *testing.T) {
	s := newStore(t)
	ms := membership(s)
	putTopology(t, s, "grid", "self", "b")
	for _, class := range []repo.Class{repo.Federated, repo.Local, repo.Remote, repo.Virtual} {
		c := repo.Config{Key: "k", Class: class, GridTopologyID: "nowhere"}
		refusal(t, ms.Admit(t.Context(), &c), "Grid topology 'nowhere' does not exist")
	}
	// Another class linking a topology that exists passes untouched.
	local := repo.Config{Key: "l", Class: repo.Local, GridTopologyID: "grid"}
	if err := ms.Admit(t.Context(), &local); err != nil || local.Members != nil {
		t.Fatalf("local: %v %+v", err, local.Members)
	}
	// Without the link, nothing is checked.
	if err := ms.Admit(t.Context(), &repo.Config{Key: "v", Class: repo.Virtual}); err != nil {
		t.Fatal(err)
	}
	// A store that holds no topologies knows none.
	bare := federated.Membership{Store: plainStore{s}, BaseURL: selfBase}
	c := linkedTo("grid")
	refusal(t, bare.Admit(t.Context(), &c), "Grid topology 'grid' does not exist")
}

func TestUnitMembershipAdmitTopologyRefusals(t *testing.T) {
	s := newStore(t)
	// A site paired only to receive cannot be a two-way member.
	putTopology(t, s, "grid", "self", "r")
	c := linkedTo("grid")
	refusal(t, membership(s).Admit(t.Context(), &c), "is not a paired peer")

	// Members need a base URL to name this instance by.
	putTopology(t, s, "grid", "self", "b")
	c = linkedTo("grid")
	refusal(t, federated.Membership{Store: s}.Admit(t.Context(), &c), federated.MsgNoBaseURL)

	// Store failures are not refusals.
	for _, f := range []topologyFaults{{store: s, topology: kernel.ErrStore}, {store: s, peers: kernel.ErrStore}} {
		c = linkedTo("grid")
		var r *federated.RefusalError
		if err := (federated.Membership{Store: f, BaseURL: selfBase}).Admit(t.Context(), &c); !errors.Is(err, kernel.ErrStore) || errors.As(err, &r) {
			t.Fatalf("store failure: %v", err)
		}
	}
}

func TestUnitPayloadLeavesTheTopologyLinkOut(t *testing.T) {
	c := linkedTo("grid", bBase+"/fed")
	body, err := federated.Payload(c, selfBase)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := body["gridTopologyId"]; ok {
		t.Fatalf("payload carries the link: %v", body)
	}
}

// plainStore hides the topologies of the store it wraps.
type plainStore struct{ federated.Store }

// topologyFaults fails the topology read or the peer list.
type topologyFaults struct {
	store
	topology, peers error
}

func (f topologyFaults) Platform() port.PlatformStore {
	return failingTopology{PlatformStore: f.store.Platform(), err: f.topology}
}

func (f topologyFaults) Peers() port.PeerStore {
	return failingPeers{PeerStore: f.store.Peers(), err: f.peers}
}

type failingTopology struct {
	port.PlatformStore
	err error
}

func (f failingTopology) Topology(ctx context.Context, key string) (model.Topology, error) {
	if f.err != nil {
		return model.Topology{}, f.err
	}
	return f.PlatformStore.Topology(ctx, key) //nolint:wrapcheck // a test double
}

type failingPeers struct {
	port.PeerStore
	err error
}

func (f failingPeers) List(ctx context.Context, filter port.PeerFilter) ([]model.Peer, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.PeerStore.List(ctx, filter) //nolint:wrapcheck // a test double
}
