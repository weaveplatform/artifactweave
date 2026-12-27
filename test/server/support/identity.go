package support

import (
	"crypto/ed25519"
	"errors"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

// InstanceID is the instance identifier SeedIdentity gives a test store.
const InstanceID = "jfrt@01234567-89ab-4cde-8f01-23456789abcd"

// SeedIdentity gives st the identity InstanceID, complete as startup creates
// one, and leaves a store that already has it as it is.
//
// Call it before the first group or membership write, as startup does
// before serving requests: such a write stages group.changed, which creates
// a random identity in a store that has none. A store with another identity
// fails t, since its events and tokens would name two origins.
func SeedIdentity(t *testing.T, st instance.Store) {
	t.Helper()
	current, err := st.Instance().ID(t.Context())
	if err == nil {
		if current != InstanceID {
			t.Fatalf("the store was written before SeedIdentity: its identity is %s", current)
		}
		return
	}
	if !errors.Is(err, kernel.ErrNotFound) {
		t.Fatal(err)
	}
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Instance().Init(t.Context(), instance.InstanceIdentity{
		InstanceID: InstanceID, PublicKey: pub, PrivateKey: priv,
		NamespaceID: "archive-test-namespace", ProtocolVersion: instance.ProtocolVersion,
	}); err != nil {
		t.Fatal(err)
	}
}
