package federation_test

import (
	"context"
	"errors"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/federation"
	"github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/topology"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

// estate stands in for a later consumer of the JPD contract (P40's estate
// module, P26's OneModel): it sees the module only through api.Topology.
type estate struct{ topology api.Topology }

func (e estate) offline(ctx context.Context) ([]string, error) {
	jpds, err := e.topology.JPDs(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // the test reads the contract's error as is
	}
	var out []string
	for _, j := range jpds {
		if j.Status == api.JPDOffline {
			out = append(out, j.ID)
		}
	}
	return out, nil
}

// TestUnitTopologyContract binds the JPD view in the module's constructor:
// a consumer reads the local instance and the peers through api.Topology,
// with the stale window OpenLiveness sets, and the administrator listing
// refuses anyone else.
func TestUnitTopologyContract(t *testing.T) {
	store := inmem.New()
	if err := instance.EnsureInstance(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	local, err := store.Instance().ID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const peerID = "jfrt@00000000-0000-4000-8000-000000000002"
	if err := store.Peers().Put(t.Context(), model.Peer{
		InstanceID: peerID, BaseURL: "https://b.example", ProtocolVersion: instance.ProtocolVersion,
		UseCases: []model.UseCase{model.UseFederatedRepo}, Status: model.PeerOnline,
		LastSeen: time.Now().Add(-time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	access := pushAccess()
	access.Authorizer = &accessapitest.Authorizer{DecideFunc: func(context.Context, accessapi.Subject, bool) (accessapi.Decider, error) {
		return &accessapitest.Decider{Admin: true}, nil
	}}
	m, err := federation.New(federation.Deps{Store: store, Access: access, BaseURL: "https://local.example/"})
	if err != nil {
		t.Fatal(err)
	}
	consumer := estate{topology: m.Topology()}
	if offline, err := consumer.offline(t.Context()); err != nil || len(offline) != 0 {
		t.Fatalf("within the default window: offline %v, %v", offline, err)
	}
	self, err := m.Topology().JPD(t.Context(), local)
	if err != nil || !self.Local || self.URL != "https://local.example" {
		t.Fatalf("local JPD %+v, %v", self, err)
	}
	// Probing every ten seconds, a peer unseen for a minute is OFFLINE.
	m.OpenLiveness(nil, 10*time.Second)
	if offline, err := consumer.offline(t.Context()); err != nil || len(offline) != 1 || offline[0] != peerID {
		t.Fatalf("past a twenty-second window: offline %v, %v", offline, err)
	}

	admin := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
	if all, err := m.JPDs().List(admin, topology.Filter{}); err != nil || len(all) != 2 {
		t.Fatalf("administrator listing: %v, %v", all, err)
	}
	user := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "u"})
	if _, err := m.JPDs().List(user, topology.Filter{}); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("user listing: %v", err)
	}

	bare, err := federation.New(federation.Deps{Store: struct{ federation.Store }{}})
	if err != nil {
		t.Fatal(err)
	}
	if bare.Topology() != nil || bare.JPDs() != nil {
		t.Fatal("a store without peer records has a JPD view")
	}
}
