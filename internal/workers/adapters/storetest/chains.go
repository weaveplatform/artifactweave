package storetest

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// testWorkerChains covers the Chains (#2311): a create with members,
// properties and secrets reads back with the secrets' names alone; a
// worker is in one chain at most and its reads name it; a list is ordered
// by key and narrowed by project; an update from a stale revision is a
// conflict; ChainSecrets unseals the values; members join and leave under
// the chain; and a deleted chain frees its workers.
func testWorkerChains(t *testing.T, s port.Store) {
	ctx := context.Background()
	ws := s.Workers()
	for _, k := range []string{"a", "b", "c"} {
		storekit.Must(t, ws.Create(ctx, fxWorker(k, "GENERIC_EVENT")))
	}
	storekit.Must(t, ws.CreateChain(ctx, model.Chain{
		Key: "shared", ProjectKey: "p1", Description: "d", Members: []string{"b", "a"},
		Properties: map[string]string{"env": "prod"},
	}, map[string]string{"token": "s3cret", "empty": ""}))
	want := model.Chain{
		Key: "shared", ProjectKey: "p1", Description: "d", Members: []string{"a", "b"},
		Properties: map[string]string{"env": "prod"}, SecretKeys: []string{"empty", "token"},
	}
	storekit.Same(t, "Chain", want, storekit.Get[model.Chain](t)(ws.Chain(ctx, "shared")))
	storekit.Same(t, "MemberChain", want, storekit.Get[model.Chain](t)(ws.MemberChain(ctx, "a")))
	_, err := ws.MemberChain(ctx, "c")
	storekit.WantErr(t, err, kernel.ErrNotFound)
	_, err = ws.Chain(ctx, "nope")
	storekit.WantErr(t, err, kernel.ErrNotFound)
	// Asking for a missing chain inside a transaction leaves it to commit,
	// as Create Chain's probe of its key does.
	storekit.Must(t, s.Tx(ctx, func(ctx context.Context) error {
		if _, err := ws.Chain(ctx, "nope"); !errors.Is(err, kernel.ErrNotFound) {
			return fmt.Errorf("probe: %w", err)
		}
		return ws.CreateChain(ctx, model.Chain{Key: "probed", ProjectKey: "p1", Members: []string{"c"}}, nil)
	}))
	storekit.Must(t, ws.DeleteChain(ctx, "probed"))
	storekit.Same(t, "ChainSecrets", map[string]string{"token": "s3cret", "empty": ""},
		storekit.Get[map[string]string](t)(ws.ChainSecrets(ctx, "shared")))
	_, err = ws.ChainSecrets(ctx, "nope")
	storekit.WantErr(t, err, kernel.ErrNotFound)

	// Every read of a worker names its chain.
	storekit.Same(t, "Get's ChainKey", "shared", storekit.Get[model.Worker](t)(ws.Get(ctx, "a")).ChainKey)
	storekit.Same(t, "Get's ChainKey of no member", "", storekit.Get[model.Worker](t)(ws.Get(ctx, "c")).ChainKey)
	listed := storekit.Get[[]model.Worker](t)(ws.List(ctx, port.WorkerFilter{}))
	got := map[string]string{}
	for _, w := range listed {
		got[w.Key] = w.ChainKey
	}
	storekit.Same(t, "List's ChainKeys", map[string]string{"a": "shared", "b": "shared", "c": ""}, got)
	storekit.Must(t, s.Tx(ctx, func(ctx context.Context) error {
		w, err := ws.Lock(ctx, "b")
		storekit.Same(t, "Lock's ChainKey", "shared", w.ChainKey)
		if err != nil {
			return fmt.Errorf("lock: %w", err)
		}
		return nil
	}))
	// A write leaves membership alone.
	a := storekit.Get[model.Worker](t)(ws.Get(ctx, "a"))
	a.ChainKey = ""
	storekit.Must(t, ws.Update(ctx, a))
	storekit.Same(t, "ChainKey after Update", "shared", storekit.Get[model.Worker](t)(ws.Get(ctx, "a")).ChainKey)

	// A key that exists, and a worker in a chain, conflict.
	storekit.WantErr(t, ws.CreateChain(ctx, model.Chain{Key: "shared", ProjectKey: "p1", Members: []string{"c"}}, nil),
		kernel.ErrConflict)
	storekit.WantErr(t, ws.CreateChain(ctx, model.Chain{Key: "other", ProjectKey: "p2", Members: []string{"a"}}, nil),
		kernel.ErrConflict)
	storekit.Must(t, ws.CreateChain(ctx, model.Chain{Key: "other", ProjectKey: "p2", Members: []string{"c"}}, nil))
	storekit.WantErr(t, ws.AddChainMember(ctx, "other", "a"), kernel.ErrConflict)
	storekit.WantErr(t, ws.AddChainMember(ctx, "nope", "a"), kernel.ErrNotFound)
	names := func(list []model.Chain) []string {
		out := make([]string, 0, len(list))
		for _, c := range list {
			out = append(out, c.Key)
		}
		return out
	}
	storekit.Same(t, "Chains", []string{"other", "shared"}, names(storekit.Get[[]model.Chain](t)(ws.Chains(ctx, ""))))
	storekit.Same(t, "Chains of p2", []string{"other"}, names(storekit.Get[[]model.Chain](t)(ws.Chains(ctx, "p2"))))
	storekit.Same(t, "Chains of p3", []string{}, names(storekit.Get[[]model.Chain](t)(ws.Chains(ctx, "p3"))))
	other := storekit.Get[model.Chain](t)(ws.Chain(ctx, "other"))
	if other.Properties != nil || other.SecretKeys != nil {
		t.Fatalf("a chain without shared keys read back %v and %v, want nil", other.Properties, other.SecretKeys)
	}

	// An update replaces the description and properties and changes the
	// secrets named, once per revision.
	c := storekit.Get[model.Chain](t)(ws.Chain(ctx, "shared"))
	stale := c
	c.Description, c.Properties = "changed", map[string]string{"team": "build"}
	storekit.Must(t, ws.UpdateChain(ctx, c, map[string]string{"token": "rotated", "new": "n"}, []string{"empty"}))
	stale.Description = "lost"
	storekit.WantErr(t, ws.UpdateChain(ctx, stale, nil, nil), kernel.ErrConflict)
	storekit.WantErr(t, ws.UpdateChain(ctx, model.Chain{Key: "nope"}, nil, nil), kernel.ErrNotFound)
	want = model.Chain{
		Key: "shared", ProjectKey: "p1", Description: "changed", Members: []string{"a", "b"},
		Properties: map[string]string{"team": "build"}, SecretKeys: []string{"new", "token"}, Revision: c.Revision + 1,
	}
	storekit.Same(t, "Chain after update", want, storekit.Get[model.Chain](t)(ws.Chain(ctx, "shared")))
	storekit.Same(t, "ChainSecrets after update", map[string]string{"token": "rotated", "new": "n"},
		storekit.Get[map[string]string](t)(ws.ChainSecrets(ctx, "shared")))

	// Members leave and join; a non-member's removal is not found.
	storekit.Must(t, ws.RemoveChainMember(ctx, "shared", "a"))
	storekit.WantErr(t, ws.RemoveChainMember(ctx, "shared", "a"), kernel.ErrNotFound)
	storekit.WantErr(t, ws.RemoveChainMember(ctx, "other", "b"), kernel.ErrNotFound)
	storekit.WantErr(t, ws.RemoveChainMember(ctx, "nope", "b"), kernel.ErrNotFound)
	storekit.Same(t, "ChainKey after leaving", "", storekit.Get[model.Worker](t)(ws.Get(ctx, "a")).ChainKey)
	storekit.Must(t, ws.AddChainMember(ctx, "other", "a"))
	storekit.Same(t, "Members after joining", []string{"a", "c"},
		storekit.Get[model.Chain](t)(ws.Chain(ctx, "other")).Members)

	// A deleted chain frees its workers and takes its secrets.
	storekit.Must(t, ws.DeleteChain(ctx, "shared"))
	storekit.WantErr(t, ws.DeleteChain(ctx, "shared"), kernel.ErrNotFound)
	storekit.Same(t, "ChainKey after delete", "", storekit.Get[model.Worker](t)(ws.Get(ctx, "b")).ChainKey)
	storekit.Must(t, ws.CreateChain(ctx, model.Chain{Key: "shared", ProjectKey: "p1", Members: []string{"b"}}, nil))
	storekit.Same(t, "ChainSecrets of a recreated chain", map[string]string{},
		storekit.Get[map[string]string](t)(ws.ChainSecrets(ctx, "shared")))
}
