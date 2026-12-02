package federation_test

import (
	"context"
	"errors"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/federation"
	"github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/pairing"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

// trustedRemote records the peers pushed to.
type trustedRemote struct{ sent []string }

func (r *trustedRemote) ShareTrustedKeys(_ context.Context, p model.Peer, _ []api.PublicKey) error {
	r.sent = append(r.sent, p.InstanceID)
	return nil
}

// TestUnitTrustedKeyPush pushes through the module: before
// OpenTrustedKeyPush a push is unreachable, after it the remote carries
// it, and the pairing service the router builds receives keys through
// access's trusted keys. A store without peer records has no push.
func TestUnitTrustedKeyPush(t *testing.T) {
	store := inmem.New()
	if err := instance.EnsureInstance(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	edge := model.Peer{
		InstanceID: "jfrt@00000000-0000-4000-8000-000000000001", BaseURL: "https://edge.example.com",
		ProtocolVersion: instance.ProtocolVersion, UseCases: []model.UseCase{model.UseDistribution},
	}
	if err := store.Peers().Put(t.Context(), edge); err != nil {
		t.Fatal(err)
	}
	access := pushAccess()
	m, err := federation.New(federation.Deps{Store: store, Access: access})
	if err != nil {
		t.Fatal(err)
	}
	push := m.TrustedKeyPush()
	keys := []api.PublicKey{{Alias: "a", PublicKey: "k"}}
	if err := push.Push(t.Context(), edge.InstanceID, keys); !errors.Is(err, api.ErrPeerUnreachable) {
		t.Fatalf("before the transport opens: %v", err)
	}
	remote := &trustedRemote{}
	m.OpenTrustedKeyPush(remote)
	if err := push.Push(t.Context(), edge.InstanceID, keys); err != nil || len(remote.sent) != 1 {
		t.Fatalf("push = %v, sent %v", err, remote.sent)
	}
	svc, err := m.Pairing(nil)
	if err != nil {
		t.Fatal(err)
	}
	if svc.TrustedKeys != pairing.TrustedKeys(access.TrustedKeys) || svc.TrustedKeyRemote != remote {
		t.Fatalf("pairing service: %+v", svc)
	}

	bare, err := federation.New(federation.Deps{Store: struct{ federation.Store }{store}})
	if err != nil {
		t.Fatal(err)
	}
	if bare.TrustedKeyPush() != nil {
		t.Fatal("a store without peers pushes keys")
	}
}
