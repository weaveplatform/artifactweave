package pairing_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

func (f faultStore) Platform() port.PlatformStore { return faultPlatform{f.store.Platform(), f.fail} }

type faultPlatform struct {
	port.PlatformStore
	fail map[string]bool
}

func (f faultPlatform) Federations(ctx context.Context) ([]model.PlatformFederation, error) {
	if f.fail["Federations"] {
		return nil, errStore
	}
	return f.PlatformStore.Federations(ctx)
}

func (f faultPlatform) PutFederation(ctx context.Context, fed model.PlatformFederation) error {
	if f.fail["PutFederation"] {
		return errStore
	}
	return f.PlatformStore.PutFederation(ctx, fed)
}

// groups reads every federation's source group, by federation id.
func groups(t *testing.T, n *node) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, f := range must(n.store.Platform().Federations(t.Context())) {
		out[f.ID] = f.ConnectionGroups["source-jpd"]
	}
	return out
}

// TestUnitRemovedFollowerLeavesFederations: however a follower stops being
// one, through pfed's delete or by unpairing, it leaves every federation
// that named it, in the transaction that removes it; a federation left
// with none stays, and one that never named it is untouched. A store
// failure removes nothing.
func TestUnitRemovedFollowerLeavesFederations(t *testing.T) {
	net := newNetwork()
	c := net.add(t, "https://controller.example.com")
	f1, f2 := net.add(t, "https://f1.example.com"), net.add(t, "https://f2.example.com")
	ctx := t.Context()
	for id, f := range map[string]*node{"one": f1, "two": f2} {
		if err := c.svc.AddFollower(ctx, id, f.base, followerToken(t, f), c.base); err != nil {
			t.Fatal(err)
		}
	}
	for _, fed := range []model.PlatformFederation{
		{ID: "fed-both", Name: "both", ConnectionGroups: map[string][]string{"source-jpd": {"one", "two"}}},
		{ID: "fed-two", Name: "two", ConnectionGroups: map[string][]string{"source-jpd": {"two"}}},
		{ID: "fed-one", Name: "one", ConnectionGroups: map[string][]string{"source-jpd": {"one"}}},
	} {
		if err := c.store.Platform().PutFederation(ctx, fed); err != nil {
			t.Fatal(err)
		}
	}
	before := groups(t, c)

	for _, fail := range []string{"Federations", "PutFederation"} {
		faulty := *c.svc
		faulty.Store = faultStore{c.store, map[string]bool{fail: true}}
		if err := faulty.RemoveFollower(ctx, "two"); !errors.Is(err, kernel.ErrStore) {
			t.Errorf("%s failing: %v", fail, err)
		}
		if p, _ := peerOf(t, c, f2); p.FollowerID != "two" {
			t.Errorf("%s failing removed the follower: %+v", fail, p)
		}
		if got := groups(t, c); !reflect.DeepEqual(got, before) {
			t.Errorf("%s failing changed the federations: %v", fail, got)
		}
	}

	if err := c.svc.RemoveFollower(ctx, "two"); err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{"fed-both": {"one"}, "fed-two": {}, "fed-one": {"one"}}
	if got := groups(t, c); !reflect.DeepEqual(got, want) {
		t.Fatalf("after removing two: %v, want %v", got, want)
	}

	// The follower unpairing its controller ends the same way.
	if err := f1.svc.Unpair(ctx, model.UsePlatformFederation, c.base, false); err != nil {
		t.Fatal(err)
	}
	want = map[string][]string{"fed-both": {}, "fed-two": {}, "fed-one": {}}
	if got := groups(t, c); !reflect.DeepEqual(got, want) {
		t.Fatalf("after one unpaired: %v, want %v", got, want)
	}
}
