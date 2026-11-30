package federation_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/federation"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// rotatingKeys is the access module's token keys with the rotation
// callbacks kept, so the test can rotate.
type rotatingKeys struct {
	mu      sync.Mutex
	rotated []func(context.Context)
}

func (*rotatingKeys) Shared(context.Context) ([]accessapi.TokenKey, error) {
	return []accessapi.TokenKey{{Kid: "k", PublicKey: "pem"}}, nil
}
func (*rotatingKeys) Import(context.Context, string, []accessapi.TokenKey) error { return nil }
func (*rotatingKeys) Imported(context.Context, string) ([]accessapi.TokenKey, error) {
	return nil, nil
}
func (*rotatingKeys) Drop(context.Context, string) error { return nil }
func (k *rotatingKeys) OnRotate(fn func(context.Context)) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.rotated = append(k.rotated, fn)
}

func (k *rotatingKeys) rotate(ctx context.Context) {
	k.mu.Lock()
	hooks := k.rotated
	k.mu.Unlock()
	for _, fn := range hooks {
		fn(ctx)
	}
}

// keySends counts the key sets sent, failing while fail is set.
type keySends struct {
	sends int
	fail  error
}

func (r *keySends) ShareTokenKeys(context.Context, model.Peer, []accessapi.TokenKey) error {
	r.sends++
	return r.fail
}

// TestUnitTokenKeySharingWork queues the token key sharing at start and
// after a rotation once OpenTokenKeySharing has given the module a
// transport, and each run sends the keys to the access-federation peer; a
// failed send fails the run, so the queue retries it.
func TestUnitTokenKeySharingWork(t *testing.T) {
	store := inmem.New()
	if err := instance.EnsureInstance(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	if err := store.Peers().Put(t.Context(), model.Peer{
		InstanceID: "jfrt@00000000-0000-4000-8000-000000000001", BaseURL: "https://b.example.com",
		ProtocolVersion: instance.ProtocolVersion, UseCases: []model.UseCase{model.UseAccessFederation},
	}); err != nil {
		t.Fatal(err)
	}
	keys := &rotatingKeys{}
	remote := &keySends{}
	for i := range 2 {
		access := pushAccess()
		access.TokenKeys = keys
		m, err := federation.New(federation.Deps{Store: store, Access: access})
		if err != nil {
			t.Fatal(err)
		}
		if err := m.OpenPush(t.Context(), struct{ artifactsapi.TransferSource }{}, federation.PushOptions{}); err != nil {
			t.Fatal(err)
		}
		if err := m.OpenPull(t.Context(), struct{ artifactsapi.PullSource }{}); err != nil {
			t.Fatal(err)
		}
		if i > 0 {
			m.OpenTokenKeySharing(remote, nil)
		}
		queue, err := work.New(store, work.Options{})
		if err != nil {
			t.Fatal(err)
		}
		if err := m.RegisterWork(t.Context(), queue); err != nil {
			t.Fatal(err)
		}
		n, err := queue.RunDue(t.Context(), federation.ShareTokenKeysKind)
		if i == 0 {
			// Without a transport, keys travel at pairing only.
			if !errors.Is(err, work.ErrNoHandler) || len(keys.rotated) != 0 {
				t.Fatalf("without a transport: RunDue = %d, %v; %d callbacks", n, err, len(keys.rotated))
			}
			m.Close()
			continue
		}
		if err != nil || n != 1 || remote.sends != 1 {
			t.Fatalf("at start: RunDue = %d, %v; %d sends", n, err, remote.sends)
		}
		keys.rotate(t.Context())
		if n, err := queue.RunDue(t.Context(), federation.ShareTokenKeysKind); err != nil || n != 1 || remote.sends != 2 {
			t.Fatalf("after a rotation: RunDue = %d, %v; %d sends", n, err, remote.sends)
		}
		remote.fail = errors.New("peer away")
		keys.rotate(t.Context())
		if _, err := queue.RunDue(t.Context(), federation.ShareTokenKeysKind); err != nil || remote.sends != 3 {
			t.Fatalf("a failing share: %v; %d sends", err, remote.sends)
		}
		item, err := store.WorkQueue().Get(t.Context(), federation.ShareTokenKeysKind, "share")
		if err != nil || item.State != work.WorkPending || item.Attempts == 0 {
			t.Fatalf("the failed share is not kept for a retry: %+v, %v", item, err)
		}
		m.Close()
	}
}
