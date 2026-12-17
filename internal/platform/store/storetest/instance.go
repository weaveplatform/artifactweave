package storetest

import (
	"context"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

// runInstance covers this instance's identity (decision 0021).
func runInstance(t *testing.T, newStore func(*testing.T) Store) {
	t.Run("Instance", func(t *testing.T) { testInstance(t, newStore(t)) })
	t.Run("ArchiveNamespace", func(t *testing.T) { testNamespace(t, newStore(t)) })
}

func testInstance(t *testing.T, s Store) {
	ctx := context.Background()
	is := s.Instance()
	_, err := is.Get(ctx)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	_, err = is.ID(ctx)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	pub, priv := peerKey(1)
	id := instance.InstanceIdentity{
		InstanceID: peerID(1), PublicKey: pub, PrivateKey: priv,
		NamespaceID: "ns-1", ProtocolVersion: instance.ProtocolVersion,
	}
	storekit.WantErr(t, is.Update(ctx, id), kernel.ErrNotFound)
	storekit.Must(t, is.Init(ctx, id))
	got := storekit.Get[instance.InstanceIdentity](t)(is.Get(ctx))
	storekit.Same(t, "Get", id, got)
	storekit.Same(t, "ID", id.InstanceID, storekit.Get[string](t)(is.ID(ctx)))

	// Returned keys are copies.
	got.PublicKey[0]++
	got.PrivateKey[0]++
	storekit.Same(
		t,
		"Get after mutating a copy",
		id,
		storekit.Get[instance.InstanceIdentity](t)(is.Get(ctx)),
	)

	second := id
	second.InstanceID = peerID(2)
	storekit.WantErr(t, is.Init(ctx, second), kernel.ErrConflict)

	// Key rotation, and an identity with no private key at all.
	pub2, priv2 := peerKey(2)
	rotated := instance.InstanceIdentity{
		InstanceID: peerID(
			2,
		),
		PublicKey:       pub2,
		PrivateKey:      priv2,
		NamespaceID:     "ns-2",
		ProtocolVersion: 2,
		// A clone records the identity it replaced and when (CLONE-01).
		ClonedFrom: peerID(1),
		ClonedAt:   time.UnixMicro(1_700_000_000_123_456).UTC(),
	}
	storekit.Must(t, is.Update(ctx, rotated))
	storekit.Same(t, "ID after Update", rotated.InstanceID, storekit.Get[string](t)(is.ID(ctx)))
	storekit.Same(
		t,
		"Get after Update",
		rotated,
		storekit.Get[instance.InstanceIdentity](t)(is.Get(ctx)),
	)
	bare := instance.InstanceIdentity{InstanceID: peerID(3)}
	storekit.Must(t, is.Update(ctx, bare))
	storekit.Same(
		t,
		"Get with no keys",
		bare,
		storekit.Get[instance.InstanceIdentity](t)(is.Get(ctx)),
	)
	failsCancelled(t, map[string]func(context.Context) error{
		"ID": func(ctx context.Context) error { _, err := is.ID(ctx); return err }, //nolint:wrapcheck // cancellation contract
		//nolint:wrapcheck // the case checks only that the call fails
		"Get":    func(ctx context.Context) error { _, err := is.Get(ctx); return err },
		"Init":   func(ctx context.Context) error { return is.Init(ctx, id) },
		"Update": func(ctx context.Context) error { return is.Update(ctx, id) },
	})
}

func testNamespace(t *testing.T, s Store) {
	ctx := t.Context()
	is := s.Instance()
	_, err := is.NamespaceID(ctx)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	pub, priv := peerKey(1)
	legacy := instance.InstanceIdentity{
		InstanceID: peerID(1), PublicKey: pub, PrivateKey: priv, ProtocolVersion: 2,
	}
	storekit.Must(t, is.Init(ctx, legacy))
	storekit.Same(t, "legacy namespace", "", storekit.Get[string](t)(is.NamespaceID(ctx)))

	type result struct {
		id  string
		err error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for range 2 {
		go func() {
			<-start
			id, err := instance.EnsureNamespace(ctx, is)
			results <- result{id: id, err: err}
		}()
	}
	close(start)
	first, second := <-results, <-results
	storekit.Must(t, first.err)
	storekit.Must(t, second.err)
	if first.id == "" || first.id != second.id {
		t.Fatalf("concurrent initializers returned %q and %q", first.id, second.id)
	}

	storekit.Must(t, is.SetNamespaceIfEmpty(ctx, "loser"))
	storekit.Same(t, "persisted namespace", first.id, storekit.Get[string](t)(is.NamespaceID(ctx)))
	legacy.NamespaceID = first.id
	storekit.Same(t, "identity after namespace initialization", legacy, storekit.Get[instance.InstanceIdentity](t)(is.Get(ctx)))
}
