package peers

import (
	"testing"

	"github.com/weaveplatform/artifactweave/internal/federation/core/accessfed"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
)

// AccessFederation is the instance's Access Federation target service over
// its store, as AFED-04's operations will call it, until they exist: a
// scenario registers, updates and reads targets with it, and a full
// broadcast it asks for is queued for the running server to send.
func (in *Instance) AccessFederation(t testing.TB) *accessfed.Targets {
	t.Helper()
	return &accessfed.Targets{Store: in.openStore(t)}
}

// AccessStreamHead is the last sequence the instance appended to its access
// stream, 0 before its first: an applied change that was echoed would
// raise it.
func (in *Instance) AccessStreamHead(t testing.TB) int64 {
	t.Helper()
	st := in.openStore(t)
	id, err := st.Instance().ID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	seq, err := st.Outbox().LastSeq(t.Context(), id, model.AccessStream)
	if err != nil {
		t.Fatal(err)
	}
	return seq
}

// HeldIdentityChanges lists the identity changes the instance holds from
// origin: pending a reference, or kept out as a conflict.
func (in *Instance) HeldIdentityChanges(t testing.TB, origin string) []model.HeldIdentityChange {
	t.Helper()
	held, err := in.openStore(t).Platform().HeldIdentityChanges(t.Context(), origin)
	if err != nil {
		t.Fatal(err)
	}
	return held
}
