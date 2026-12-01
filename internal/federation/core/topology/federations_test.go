package topology_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	fedinmem "github.com/weaveplatform/artifactweave/internal/federation/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/port"
	"github.com/weaveplatform/artifactweave/internal/federation/core/topology"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

var errInjected = fmt.Errorf("injected: %w", kernel.ErrStore)

// fedStore is the in-memory federation store, with failures injected by
// method name.
type fedStore struct {
	*fedinmem.Store
	fail map[string]bool
}

func (s fedStore) Peers() port.PeerStore { return fedPeers{s.Store.Peers(), s.fail} }

func (s fedStore) Platform() port.PlatformStore { return fedPlatform{s.Store.Platform(), s.fail} }

type fedPeers struct {
	port.PeerStore
	fail map[string]bool
}

func (p fedPeers) List(ctx context.Context, f port.PeerFilter) ([]model.Peer, error) {
	if p.fail["List"] {
		return nil, errInjected
	}
	return p.PeerStore.List(ctx, f)
}

type fedPlatform struct {
	port.PlatformStore
	fail map[string]bool
}

func (p fedPlatform) Federations(ctx context.Context) ([]model.PlatformFederation, error) {
	if p.fail["Federations"] {
		return nil, errInjected
	}
	all, err := p.PlatformStore.Federations(ctx)
	if p.fail["Hide"] {
		// A concurrent create the service's own check cannot see.
		return nil, err
	}
	return all, err
}

func (p fedPlatform) Federation(ctx context.Context, id string) (model.PlatformFederation, error) {
	if p.fail["Federation"] {
		return model.PlatformFederation{}, errInjected
	}
	return p.PlatformStore.Federation(ctx, id)
}

func (p fedPlatform) PutFederation(ctx context.Context, f model.PlatformFederation) error {
	if p.fail["PutFederation"] {
		return errInjected
	}
	return p.PlatformStore.PutFederation(ctx, f)
}

func (p fedPlatform) DeleteFederation(ctx context.Context, id string) error {
	if p.fail["DeleteFederation"] {
		return errInjected
	}
	return p.PlatformStore.DeleteFederation(ctx, id)
}

// federations is the service over a store holding followers berlin and
// cardiff, and a platform-federation peer without a follower id: this
// instance's own controller.
func federations(t *testing.T) (topology.Federations, *fedinmem.Store) {
	t.Helper()
	st := fedinmem.New(memtx.New())
	for _, p := range []model.Peer{
		{InstanceID: "jfrt@b", FollowerID: "berlin", UseCases: []model.UseCase{model.UsePlatformFederation}},
		{InstanceID: "jfrt@c", FollowerID: "cardiff", UseCases: []model.UseCase{model.UsePlatformFederation}},
		{InstanceID: "jfrt@d", UseCases: []model.UseCase{model.UsePlatformFederation}},
		// A follower id on a peer no longer paired for platform-federation
		// names no follower.
		{InstanceID: "jfrt@e", FollowerID: "edinburgh", UseCases: []model.UseCase{model.UseFederatedRepo}},
	} {
		if err := st.Peers().Put(t.Context(), p); err != nil {
			t.Fatal(err)
		}
	}
	return topology.Federations{
		Store:     fedStore{Store: st},
		Authorize: func(context.Context) error { return nil },
	}, st
}

func newFederation(name string, targets ...string) topology.NewFederation {
	return topology.NewFederation{
		Name: name, Description: name + " sites",
		Groups:   map[string][]string{topology.SourceGroup: append([]string{}, targets...)},
		Entities: slices.Clone(topology.CurationEntities),
	}
}

// TestUnitCreateFederation: a federation of followers is stored as given
// under a generated id and read back, listed by name, and deleted; its
// name is unique until then.
func TestUnitCreateFederation(t *testing.T) {
	svc, _ := federations(t)
	ctx := t.Context()
	in := newFederation("zulu", "cardiff", "berlin")
	// Any order of the four types is the fixed list.
	in.Entities = []string{"xray.curationPolicy", "catalog.customLabels", "xray.curationPkgType", "xray.curationCondition"}
	zulu, err := svc.Create(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(zulu.ID, "fed-") || len(zulu.ID) != len("fed-")+16 || zulu.Name != "zulu" ||
		zulu.Description != "zulu sites" || !slices.Equal(zulu.ConnectionGroups[topology.SourceGroup], []string{"cardiff", "berlin"}) ||
		!slices.Equal(zulu.Entities, in.Entities) {
		t.Fatalf("created %+v", zulu)
	}
	// A federation of no followers is stored too: 7.x sets no minimum.
	alpha, err := svc.Create(ctx, newFederation("alpha"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := svc.Get(ctx, zulu.ID); err != nil || got.Name != "zulu" ||
		!slices.Equal(got.ConnectionGroups[topology.SourceGroup], []string{"cardiff", "berlin"}) {
		t.Errorf("Get = %+v, %v", got, err)
	}
	all, err := svc.List(ctx)
	if err != nil || len(all) != 2 || all[0].ID != alpha.ID || all[1].ID != zulu.ID {
		t.Errorf("List = %+v, %v", all, err)
	}
	if _, err := svc.Create(ctx, newFederation("zulu", "berlin")); !errors.Is(err, topology.ErrFederationExists) ||
		!errors.Is(err, kernel.ErrConflict) {
		t.Errorf("a taken name: %v", err)
	}
	if err := svc.Delete(ctx, zulu.ID); err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{svc.Delete(ctx, zulu.ID), func() error { _, err := svc.Get(ctx, zulu.ID); return err }()} {
		if !errors.Is(err, topology.ErrNoFederation) || !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("a deleted federation: %v", err)
		}
	}
	if _, err := svc.Create(ctx, newFederation("zulu", "berlin")); err != nil {
		t.Errorf("the name is not free after the delete: %v", err)
	}
}

// TestUnitCreateFederationRefusals: each malformed federation is refused
// with the reason pfed reports, and nothing is stored.
func TestUnitCreateFederationRefusals(t *testing.T) {
	svc, st := federations(t)
	with := func(f func(*topology.NewFederation)) topology.NewFederation {
		in := newFederation("x", "berlin")
		f(&in)
		return in
	}
	for _, c := range []struct {
		in     topology.NewFederation
		reason string
	}{
		{newFederation("", "berlin"), "name is required"},
		{newFederation("  ", "berlin"), "name is required"},
		{with(func(in *topology.NewFederation) { in.Groups = nil }), "connection_groups must contain exactly one key, source-jpd"},
		{
			with(func(in *topology.NewFederation) { in.Groups = map[string][]string{"eu": {"berlin"}} }),
			"connection_groups must contain exactly one key, source-jpd",
		},
		{
			with(func(in *topology.NewFederation) { in.Groups["eu"] = []string{"cardiff"} }),
			"connection_groups must contain exactly one key, source-jpd",
		},
		{
			with(func(in *topology.NewFederation) { in.Groups[topology.SourceGroup] = nil }),
			"connection_groups.source-jpd.target_jpd_ids is required",
		},
		{newFederation("x", "berlin", "cardiff", "berlin"), "target_jpd_ids lists follower JPD berlin more than once"},
		{newFederation("x", "berlin", "nowhere"), "No follower JPD has id nowhere"},
		{newFederation("x", ""), "No follower JPD has id "},
		{newFederation("x", "edinburgh"), "No follower JPD has id edinburgh"},
		{with(func(in *topology.NewFederation) { in.Entities = nil }), entitiesReason},
		{with(func(in *topology.NewFederation) { in.Entities = in.Entities[1:] }), entitiesReason},
		{
			with(func(in *topology.NewFederation) { in.Entities = append(in.Entities, "xray.curationPolicy") }),
			entitiesReason,
		},
		{
			with(func(in *topology.NewFederation) { in.Entities[0] = "users" }),
			entitiesReason,
		},
	} {
		_, err := svc.Create(t.Context(), c.in)
		var refusal *topology.FederationRefusal
		if !errors.As(err, &refusal) || refusal.Reason != c.reason || !errors.Is(err, kernel.ErrInvalid) ||
			!strings.Contains(err.Error(), c.reason) {
			t.Errorf("%+v: %v, want %q", c.in, err, c.reason)
		}
	}
	if all, err := st.Platform().Federations(t.Context()); err != nil || len(all) != 0 {
		t.Errorf("refused federations were stored: %+v, %v", all, err)
	}
}

const entitiesReason = "entities must list catalog.customLabels, xray.curationCondition, " +
	"xray.curationPkgType, xray.curationPolicy, each once"

// TestUnitFederationFaults: a refused caller learns nothing, before the
// body is read; a store failure is the store's error, and a name taken by
// a create the service could not see is still a taken name.
func TestUnitFederationFaults(t *testing.T) {
	svc, st := federations(t)
	ctx := t.Context()
	stored, err := svc.Create(ctx, newFederation("kept", "berlin"))
	if err != nil {
		t.Fatal(err)
	}

	refused := svc
	refused.Authorize = func(context.Context) error { return kernel.ErrForbidden }
	unset := svc
	unset.Authorize = nil
	for _, c := range []struct {
		svc  topology.Federations
		want error
	}{{refused, kernel.ErrForbidden}, {unset, kernel.ErrStore}} {
		_, createErr := c.svc.Create(ctx, topology.NewFederation{})
		_, listErr := c.svc.List(ctx)
		_, getErr := c.svc.Get(ctx, stored.ID)
		for i, err := range []error{createErr, listErr, getErr, c.svc.Delete(ctx, stored.ID)} {
			if !errors.Is(err, c.want) {
				t.Errorf("call %d: %v, want %v", i, err, c.want)
			}
		}
	}

	failing := func(method string) topology.Federations {
		f := svc
		f.Store = fedStore{Store: st, fail: map[string]bool{method: true}}
		return f
	}
	for _, method := range []string{"List", "Federations", "PutFederation"} {
		if _, err := failing(method).Create(ctx, newFederation("new", "berlin")); !errors.Is(err, kernel.ErrStore) {
			t.Errorf("Create with %s failing: %v", method, err)
		}
	}
	if _, err := failing("Federations").List(ctx); !errors.Is(err, kernel.ErrStore) {
		t.Errorf("List: %v", err)
	}
	if _, err := failing("Federation").Get(ctx, stored.ID); !errors.Is(err, kernel.ErrStore) {
		t.Errorf("Get: %v", err)
	}
	if err := failing("DeleteFederation").Delete(ctx, stored.ID); !errors.Is(err, kernel.ErrStore) {
		t.Errorf("Delete: %v", err)
	}
	if _, err := failing("Hide").Create(ctx, newFederation("kept", "cardiff")); !errors.Is(err, topology.ErrFederationExists) {
		t.Errorf("a name taken behind the service's check: %v", err)
	}

	// The id drawn first is taken, so another is drawn; a source that
	// fails is the error.
	repeat := svc
	taken := strings.TrimPrefix(stored.ID, "fed-")
	repeat.Rand = io.MultiReader(bytes.NewReader(mustHex(t, taken)), bytes.NewReader(bytes.Repeat([]byte{7}, 8)))
	again, err := repeat.Create(ctx, newFederation("again", "berlin"))
	if err != nil || again.ID != "fed-0707070707070707" {
		t.Errorf("a redrawn id: %+v, %v", again, err)
	}
	broken := svc
	broken.Rand = bytes.NewReader(nil)
	if _, err := broken.Create(ctx, newFederation("broken", "berlin")); err == nil {
		t.Error("an id drawn from an empty source")
	}
}

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	var out []byte
	if _, err := fmt.Sscanf(s, "%x", &out); err != nil {
		t.Fatal(err)
	}
	return out
}
