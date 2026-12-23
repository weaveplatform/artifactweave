package peers

import (
	"errors"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/federation/core/accessfed"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

// AccessFederation is the instance's Access Federation target service over
// its store, without the administrator check or a peer client: a scenario
// reads with it what the REST operations do not answer, such as whether a
// target is paused, and a full broadcast it asks for is queued for the
// running server to send.
func (in *Instance) AccessFederation(t testing.TB) *accessfed.Targets {
	t.Helper()
	return &accessfed.Targets{Store: in.openStore(t)}
}

// Queued reports whether the instance holds work of kind and key that is
// still to run, pending or leased; parked or finished work is not.
func (in *Instance) Queued(t testing.TB, kind, key string) bool {
	t.Helper()
	it, err := in.openStore(t).WorkQueue().Get(t.Context(), kind, key)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return false
	case err != nil:
		t.Fatal(err)
	}
	return it.State != work.WorkParked
}

// BetweenRuns reports that no run of the work of kind and key is in flight
// and that, if the work is still there, one has already ended: whatever a
// run began with before the scenario's last step has been sent or given up,
// and the next run reads the store afresh. A scenario that lifts a cut
// waits for this first, or a request still retrying against the cut could
// deliver what its run read before that step.
func (in *Instance) BetweenRuns(t testing.TB, kind, key string) bool {
	t.Helper()
	it, err := in.openStore(t).WorkQueue().Get(t.Context(), kind, key)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return true
	case err != nil:
		t.Fatal(err)
	}
	return it.State == work.WorkPending && it.Attempts > 0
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
