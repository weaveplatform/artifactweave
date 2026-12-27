package federated_test

import (
	"context"
	"errors"
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/federated"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	streamsync "github.com/weaveplatform/artifactweave/internal/federation/core/sync"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// On an edge a federated repository that predates the role neither sends
// nor applies changes: a local change appends nothing, and its stream is
// refused in both directions, to a member with two-way trust too.
func TestUnitStreamEdgeSendsAndAppliesNothing(t *testing.T) {
	f := newStreamFixture(t)
	f.k.EdgeRole = true
	ctx := t.Context()
	if err := f.k.ItemChanged(ctx, artifactsapi.ItemChange{
		Repository: "fed", Path: "a.txt", Actual: kernel.Checksums{SHA256: sha1}, Size: 3,
	}); err != nil {
		t.Fatal(err)
	}
	if len(f.entries(t)) != 0 {
		t.Fatal("an edge appended a change")
	}
	for _, d := range []streamsync.Direction{streamsync.Send, streamsync.Receive} {
		if ok, err := f.k.AllowsStream(ctx, "repo:fed", caller(model.UseFederatedRepo), d); err != nil || ok {
			t.Fatalf("direction %v allowed: %v %v", d, ok, err)
		}
	}
	f.k.EdgeRole = false
	if ok, err := f.k.AllowsStream(ctx, "repo:fed", caller(model.UseFederatedRepo), streamsync.Send); err != nil || !ok {
		t.Fatalf("without the role: %v %v", ok, err)
	}
}

// On an edge migrate, reconnect and a member's configuration are refused
// with 7.x's message, and a caller who may not run the operations is
// refused as such first.
func TestUnitOperationsEdgeRefusesFederation(t *testing.T) {
	_, ops := fullSyncOps(t)
	ops.EdgeRole = true
	ctx := t.Context()
	refusal(t, ops.Migrate(ctx, "local"), artifactsapi.MsgEdgeFederation)
	refusal(t, ops.Reconnect(ctx), artifactsapi.MsgEdgeFederation)
	ops.Authorize = func(context.Context) error { return kernel.ErrForbidden }
	if err := ops.Reconnect(ctx); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("a caller who may not: %v", err)
	}

	s := newStore(t)
	rcv := federated.Receiver{Membership: membership(s), Repositories: newRepositories(), EdgeRole: true}
	refusal(t, apply(rcv, ctx, caller(model.UseFederatedRepo), "fed", sent(t, nil)), artifactsapi.MsgEdgeFederation)
	if _, err := rcv.Repositories.Get(ctx, "fed"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("an edge stored a member's configuration: %v", err)
	}
}
