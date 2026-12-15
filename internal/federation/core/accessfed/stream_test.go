package accessfed_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/accessfed"
	"github.com/weaveplatform/artifactweave/internal/federation/core/federated"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	streamsync "github.com/weaveplatform/artifactweave/internal/federation/core/sync"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
)

func group(name string) accessapi.IdentityChange {
	return accessapi.IdentityChange{
		Entity: accessapi.IdentityGroups, Key: name,
		Payload: accessapi.IdentityPayload{Group: &accessapi.FederatedGroup{Name: name}},
	}
}

func user(name string, groups ...string) accessapi.IdentityChange {
	return accessapi.IdentityChange{
		Entity: accessapi.IdentityUsers, Key: name,
		Payload: accessapi.IdentityPayload{User: &accessapi.FederatedUser{Name: name, Email: name + "@example.com", Groups: groups}},
	}
}

func permission(name string, groups ...string) accessapi.IdentityChange {
	grants := map[string]accessapi.Actions{}
	for _, g := range groups {
		grants[g] = 1
	}
	return accessapi.IdentityChange{
		Entity: accessapi.IdentityPermissions, Key: name,
		Payload: accessapi.IdentityPayload{Permission: &accessapi.FederatedPermission{
			Name: name,
			Resources: map[accessapi.ResourceType]accessapi.FederatedResource{
				"repo": {Actions: accessapi.FederatedGrants{Groups: grants}},
			},
		}},
	}
}

func token(id, subject string) accessapi.IdentityChange {
	return accessapi.IdentityChange{
		Entity: accessapi.IdentityTokens, Key: id,
		Payload: accessapi.IdentityPayload{Token: &accessapi.FederatedToken{ID: id, Subject: subject}},
	}
}

func project(key string, groups ...string) accessapi.IdentityChange {
	var members []accessapi.FederatedMember
	for _, g := range groups {
		members = append(members, accessapi.FederatedMember{Type: "group", Name: g})
	}
	return accessapi.IdentityChange{
		Entity: accessapi.IdentityProjects, Key: key,
		Payload: accessapi.IdentityPayload{Project: &accessapi.FederatedProject{Key: key, Members: members}},
	}
}

func environment(name string) accessapi.IdentityChange {
	return accessapi.IdentityChange{
		Entity: accessapi.IdentityEnvironments, Key: name,
		Payload: accessapi.IdentityPayload{Environment: &accessapi.FederatedEnvironment{Name: name}},
	}
}

func del(c accessapi.IdentityChange) accessapi.IdentityChange {
	return accessapi.IdentityChange{Entity: c.Entity, Key: c.Key, Operation: accessapi.IdentityDelete}
}

func all() []model.FederatedEntity { return model.FederatedEntities() }

// twoNodes is a source paired with a target.
func twoNodes(t *testing.T) (*world, *node, *node) {
	t.Helper()
	w := newWorld()
	src, dst := w.add(t), w.add(t)
	pair(t, src, dst)
	return w, src, dst
}

func keys(m map[string]string) []string { return slices.Sorted(maps.Keys(m)) }

func TestUnitAccessStreamConvergesEveryEntityType(t *testing.T) {
	w, src, dst := twoNodes(t)
	src.register(model.AccessFederationTarget{Name: "dr", PeerInstanceID: dst.id, Active: true, Entities: all()})
	w.settle(t)
	for _, c := range []accessapi.IdentityChange{
		environment("prod"), group("devs"), user("ana", "devs"), permission("p1", "devs"),
		token("tok-1", "ana"), project("proj", "devs"),
	} {
		src.write(c)
	}
	w.settle(t)
	for _, e := range accessapi.IdentityEntities() {
		got := dst.identity.has(e)
		if len(got) != 1 {
			t.Fatalf("%s on the target = %v, want one", e, got)
		}
		for k, origin := range got {
			if origin != src.id {
				t.Errorf("%s %s origin = %q, want the source", e, k, origin)
			}
		}
	}

	src.write(del(user("ana")))
	w.settle(t)
	if got := dst.identity.has(accessapi.IdentityUsers); len(got) != 0 {
		t.Errorf("users after the delete = %v, want none", got)
	}
	if h := dst.held(src.id); len(h) != 0 {
		t.Errorf("held = %+v, want none", h)
	}
}

func TestUnitAccessStreamWithholdsUnselectedTypesAndFilteredNames(t *testing.T) {
	w, src, dst := twoNodes(t)
	src.register(model.AccessFederationTarget{
		Name: "edge", PeerInstanceID: dst.id, Active: true,
		Entities:          []model.FederatedEntity{model.EntityUsers, model.EntityGroups, model.EntityPermissions, model.EntityProjects},
		GroupFilters:      model.PatternFilter{Include: []string{"dev*"}},
		PermissionFilters: model.PatternFilter{Exclude: []string{"secret*"}},
	})
	w.settle(t)
	for _, c := range []accessapi.IdentityChange{
		group("dev-a"), group("ops"), user("ana", "dev-a", "ops"), token("tok-1", "ana"),
		permission("p1", "dev-a", "ops"), permission("p2", "dev-a"), permission("secret-p"),
		project("proj", "dev-a", "ops"),
	} {
		src.write(c)
	}
	w.settle(t)
	if got := keys(dst.identity.has(accessapi.IdentityGroups)); !slices.Equal(got, []string{"dev-a"}) {
		t.Errorf("groups = %v, want [dev-a]", got)
	}
	if got := dst.identity.has(accessapi.IdentityTokens); len(got) != 0 {
		t.Errorf("tokens = %v, want none: the type is not selected", got)
	}
	// p1 also grants ops, which the target neither receives nor holds: it
	// fails to federate (held pending) rather than arriving narrowed (#2052).
	if got := keys(dst.identity.has(accessapi.IdentityPermissions)); !slices.Equal(got, []string{"p2"}) {
		t.Errorf("permissions = %v, want [p2]", got)
	}
	u, _ := dst.identity.get(accessapi.IdentityUsers, "ana")
	if u.Payload.User == nil || !slices.Equal(u.Payload.User.Groups, []string{"dev-a"}) {
		t.Errorf("ana = %+v, want only dev-a's membership", u.Payload.User)
	}
	proj, _ := dst.identity.get(accessapi.IdentityProjects, "proj")
	if m := proj.Payload.Project.Members; len(m) != 1 || m[0].Name != "dev-a" {
		t.Errorf("proj members = %+v, want only dev-a", m)
	}
	if h := dst.held(src.id); len(h) != 1 || h[0].Key != "p1" || h[0].Reason != model.HoldPending {
		t.Errorf("held = %+v, want p1 pending on ops", h)
	}

	// A full broadcast sends the same selection.
	dst2 := newIdentity()
	dst.identity.mu.Lock()
	dst.identity.entities = dst2.entities
	dst.identity.mu.Unlock()
	if _, err := dst.engine.FullSync(t.Context(), src.id, model.AccessStream, true); err != nil {
		t.Fatal(err)
	}
	w.settle(t)
	if got := keys(dst.identity.has(accessapi.IdentityGroups)); !slices.Equal(got, []string{"dev-a"}) {
		t.Errorf("groups after a broadcast = %v, want [dev-a]", got)
	}
	if got := dst.identity.has(accessapi.IdentityTokens); len(got) != 0 {
		t.Errorf("tokens after a broadcast = %v, want none", got)
	}
}

func TestUnitAccessStreamSendsPermissionsWholePastAGroupFilter(t *testing.T) {
	w, src, dst := twoNodes(t)
	// Each instance seeds readers and an Anything granting it (authn.seed).
	for _, n := range []*node{src, dst} {
		n.write(group("readers"))
		n.write(permission("Anything", "readers"))
	}
	src.write(group("dev-a"))
	src.write(group("ops"))
	src.write(permission("p1", "dev-a", "readers"))
	// The target has no ops of its own: ops-p fails to federate there.
	src.write(permission("ops-p", "ops"))
	src.register(model.AccessFederationTarget{
		Name: "edge", PeerInstanceID: dst.id, Active: true,
		Entities:     []model.FederatedEntity{model.EntityGroups, model.EntityPermissions},
		GroupFilters: model.PatternFilter{Include: []string{"dev*"}},
	})
	w.settle(t)

	// readers is filtered out but the target holds its own: Anything equals
	// the target's and p1 applies naming it, as 7.x federates a permission
	// whose groups the target defines.
	if h := dst.held(src.id); len(h) != 1 || h[0].Key != "ops-p" || h[0].Reason != model.HoldPending {
		t.Errorf("held = %+v, want only ops-p pending: sent narrowed, Anything was a conflict (#2052)", h)
	}
	if got := dst.identity.has(accessapi.IdentityPermissions); got["Anything"] != "" || got["p1"] != src.id {
		t.Errorf("permissions = %v, want Anything the target's own and p1 the source's", got)
	}
	p1, _ := dst.identity.get(accessapi.IdentityPermissions, "p1")
	if g := p1.Payload.Permission.Resources["repo"].Actions.Groups; len(g) != 2 {
		t.Errorf("p1 group grants = %v, want dev-a and readers", g)
	}
	if got := dst.identity.has(accessapi.IdentityGroups); len(got) != 2 || got["readers"] != "" || got["dev-a"] != src.id {
		t.Errorf("groups = %v, want dev-a the source's and readers the target's own: the filter keeps A's out", got)
	}

	// force_override replaces Anything with the source's whole one, so the
	// target's readers grant survives; narrowed, it was dropped.
	tg := src.target("edge")
	tg.ForceOverride = true
	if _, err := src.targets.Update(t.Context(), tg); err != nil {
		t.Fatal(err)
	}
	w.settle(t)
	if got := dst.identity.has(accessapi.IdentityPermissions); got["Anything"] != src.id {
		t.Errorf("Anything origin after force_override = %q, want the source", got["Anything"])
	}
	anything, _ := dst.identity.get(accessapi.IdentityPermissions, "Anything")
	if g := anything.Payload.Permission.Resources["repo"].Actions.Groups; len(g) != 1 || g["readers"] == 0 {
		t.Errorf("Anything group grants after force_override = %v, want readers kept", g)
	}
	if got := dst.identity.has(accessapi.IdentityGroups); got["readers"] != "" {
		t.Errorf("readers origin after force_override = %q, want the target's own", got["readers"])
	}
	if h := dst.held(src.id); len(h) != 1 || h[0].Key != "ops-p" || h[0].Reason != model.HoldPending || !h[0].Override {
		t.Errorf("held after force_override = %+v, want ops-p still pending, to override", h)
	}
}

func TestUnitAccessStreamBroadcastKeepsLocalAndReportsConflicts(t *testing.T) {
	w, src, dst := twoNodes(t)
	dst.write(group("local-only"))
	dst.write(accessapi.IdentityChange{
		Entity: accessapi.IdentityGroups, Key: "devs",
		Payload: accessapi.IdentityPayload{Group: &accessapi.FederatedGroup{Name: "devs", Description: "target's"}},
	})
	src.write(group("devs"))
	src.write(group("shared"))
	src.register(model.AccessFederationTarget{Name: "dr", PeerInstanceID: dst.id, Active: true, Entities: all()})
	w.settle(t)

	got := dst.identity.has(accessapi.IdentityGroups)
	if got["local-only"] != "" || got["devs"] != "" || got["shared"] != src.id {
		t.Errorf("groups = %v, want local-only and devs kept as the target's, shared the source's", got)
	}
	held := dst.held(src.id)
	if len(held) != 1 || held[0].Key != "devs" || held[0].Reason != model.HoldConflict {
		t.Fatalf("held = %+v, want devs reported as a conflict", held)
	}

	// force_override replaces it at the next broadcast.
	tg := src.target("dr")
	tg.ForceOverride = true
	if _, err := src.targets.Update(t.Context(), tg); err != nil {
		t.Fatal(err)
	}
	w.settle(t)
	got = dst.identity.has(accessapi.IdentityGroups)
	if got["devs"] != src.id || got["local-only"] != "" {
		t.Errorf("groups after force_override = %v, want devs the source's, local-only kept", got)
	}
	if h := dst.held(src.id); len(h) != 0 {
		t.Errorf("held after force_override = %+v, want none", h)
	}
}

// A target registered again with force_override while it still runs the
// earlier registration's full sync takes a new snapshot with the override
// (#2120): the snapshot it reads, or has read and is catching up after,
// was taken without it, so finishing that run kept the target's own group
// for good.
func TestUnitAccessStreamOverrideRequestedMidRunIsTaken(t *testing.T) {
	for _, on := range []string{"snapshot", "events"} {
		t.Run("while the run reads its "+on, func(t *testing.T) {
			w, src, dst := twoNodes(t)
			dst.write(accessapi.IdentityChange{
				Entity: accessapi.IdentityGroups, Key: "devs",
				Payload: accessapi.IdentityPayload{Group: &accessapi.FederatedGroup{Name: "devs", Description: "target's"}},
			})
			src.write(group("devs"))
			tg := src.register(model.AccessFederationTarget{Name: "dr", PeerInstanceID: dst.id, Active: true, Entities: all()})
			w.servedOn, w.served = on, func() {
				if err := src.targets.Delete(t.Context(), "dr"); err != nil {
					t.Error(err)
				}
				tg.ForceOverride = true
				src.register(tg)
				src.run(accessfed.BroadcastKind)
			}
			w.settle(t)

			if w.served != nil {
				t.Fatal("the run never read its " + on)
			}
			if got := dst.identity.has(accessapi.IdentityGroups); got["devs"] != src.id {
				t.Errorf("groups = %v, want devs the source's by force_override", got)
			}
			if h := dst.held(src.id); len(h) != 0 {
				t.Errorf("held = %+v, want none", h)
			}
		})
	}
}

func TestUnitAccessStreamHoldsChangesUntilTheirReferences(t *testing.T) {
	_, src, dst := twoNodes(t)
	ctx := t.Context()
	apply := func(seq int64, c accessapi.IdentityChange) {
		t.Helper()
		en := outbox.OutboxEntry{
			Origin: src.id, Stream: model.AccessStream, Seq: seq, EventType: accessfed.EventChange,
			Payload: must(jsonOf(c)),
		}
		if err := dst.store.Tx(ctx, func(ctx context.Context) error { return dst.kind.Apply(ctx, en, false) }); err != nil {
			t.Fatal(err)
		}
	}
	apply(1, token("tok-1", "ana"))
	apply(2, user("ana", "devs"))
	if h := dst.held(src.id); len(h) != 2 || h[0].Reason != model.HoldPending {
		t.Fatalf("held = %+v, want the token and the user pending", h)
	}
	apply(3, group("devs"))
	if h := dst.held(src.id); len(h) != 0 {
		t.Fatalf("held after the group = %+v, want none", h)
	}
	if _, ok := dst.identity.get(accessapi.IdentityTokens, "tok-1"); !ok {
		t.Error("the token was not applied once its user arrived")
	}
	// Unreadable and foreign entries are skipped.
	for _, en := range []outbox.OutboxEntry{
		{Origin: src.id, Stream: model.AccessStream, Seq: 4, EventType: accessfed.EventChange, Payload: []byte("{")},
		{Origin: src.id, Stream: model.AccessStream, Seq: 5, EventType: "other"},
		{
			Origin: src.id, Stream: model.AccessStream, Seq: 6, EventType: accessfed.EventChange,
			Payload: must(jsonOf(accessapi.IdentityChange{Entity: "nope", Key: "x"})),
		},
	} {
		if err := dst.kind.Apply(ctx, en, false); err != nil {
			t.Errorf("entry %d: %v", en.Seq, err)
		}
	}
	dst.identity.fail = errors.New("disk on fire")
	en := outbox.OutboxEntry{
		Origin: src.id, Stream: model.AccessStream, Seq: 7, EventType: accessfed.EventChange,
		Payload: must(jsonOf(group("g"))),
	}
	if err := dst.kind.Apply(ctx, en, false); err == nil {
		t.Error("a store failure was not returned")
	}
}

func TestUnitAccessStreamPausesAStaleTargetUntilABroadcast(t *testing.T) {
	w, src, dst := twoNodes(t)
	src.register(model.AccessFederationTarget{Name: "dr", PeerInstanceID: dst.id, Active: true, Entities: all()})
	w.settle(t)
	if out, err := src.targets.Broadcast(t.Context(), "dr"); err != nil || out != accessfed.BroadcastCurrent {
		t.Fatalf("broadcast with nothing behind = %v, %v; want current", out, err)
	}

	w.down[dst.id] = true
	src.advance(stale+time.Minute, false)
	// A disconnected target's wall clock still advances during the outage.
	dst.advance(stale+time.Minute, false)
	src.write(group("devs"))
	w.settle(t)
	if !src.target("dr").Paused() {
		t.Fatal("the target was not paused after the stale window")
	}
	delete(w.down, dst.id)
	src.advance(time.Minute, true)
	dst.advance(time.Minute, true)
	src.write(group("ops"))
	w.settle(t)
	if got := dst.identity.has(accessapi.IdentityGroups); len(got) != 0 {
		t.Fatalf("a paused target received %v", got)
	}

	out, err := src.targets.Broadcast(t.Context(), "dr")
	if err != nil || out != accessfed.BroadcastSent {
		t.Fatalf("broadcast = %v, %v; want sent", out, err)
	}
	w.settle(t)
	if got := keys(dst.identity.has(accessapi.IdentityGroups)); !slices.Equal(got, []string{"devs", "ops"}) {
		t.Errorf("groups after the broadcast = %v", got)
	}
	if src.target("dr").Paused() {
		t.Error("the broadcast did not end the pause")
	}
	if out, err := src.targets.Broadcast(t.Context(), "dr"); err != nil || out != accessfed.BroadcastCurrent {
		t.Errorf("second broadcast = %v, %v; want current", out, err)
	}
}

func TestUnitAccessStreamResumesAnIdlePausedTargetThatMissedNothing(t *testing.T) {
	w, src, dst := twoNodes(t)
	src.register(model.AccessFederationTarget{Name: "dr", PeerInstanceID: dst.id, Active: true, Entities: all()})
	w.settle(t)
	src.advance(stale+time.Minute, false)
	if paused, err := src.kind.Paused(t.Context(), model.AccessStream, dst.id); err != nil || !paused {
		t.Fatalf("paused = %v, %v", paused, err)
	}
	if out, err := src.targets.Broadcast(t.Context(), "dr"); err != nil || out != accessfed.BroadcastCurrent {
		t.Fatalf("broadcast = %v, %v; want current", out, err)
	}
	if src.target("dr").Paused() {
		t.Error("current did not end the pause")
	}
}

func TestUnitAccessStreamDeletesWhatTheSourceRemovedWhilePaused(t *testing.T) {
	w, src, dst := twoNodes(t)
	src.register(model.AccessFederationTarget{
		Name: "dr", PeerInstanceID: dst.id, Active: true,
		Entities: []model.FederatedEntity{model.EntityGroups}, GroupFilters: model.PatternFilter{Exclude: []string{"x-*"}},
	})
	src.write(group("gone"))
	src.write(group("kept"))
	w.settle(t)
	// A group the target took from the source before the filter excluded
	// it stays: the source stopped sending it, it did not delete it.
	if err := dst.identity.Apply(t.Context(), accessapi.IdentityApply{Origin: src.id, Change: group("x-old")}); err != nil {
		t.Fatal(err)
	}

	w.down[dst.id] = true
	src.advance(stale+time.Minute, false)
	dst.advance(stale+time.Minute, false)
	src.write(del(group("gone")))
	w.settle(t)
	delete(w.down, dst.id)
	if _, err := src.targets.Broadcast(t.Context(), "dr"); err != nil {
		t.Fatal(err)
	}
	w.settle(t)
	if got := keys(dst.identity.has(accessapi.IdentityGroups)); !slices.Equal(got, []string{"kept", "x-old"}) {
		t.Errorf("groups = %v, want [kept x-old]", got)
	}
}

func TestUnitAccessTargetsRegisterAndUpdate(t *testing.T) {
	w, src, dst := twoNodes(t)
	ctx := t.Context()
	other := w.add(t)
	for name, tg := range map[string]model.AccessFederationTarget{
		"no name":      {PeerInstanceID: dst.id},
		"unknown type": {Name: "a", PeerInstanceID: dst.id, Entities: []model.FederatedEntity{"ROBOTS"}},
		"repeated":     {Name: "a", PeerInstanceID: dst.id, Entities: []model.FederatedEntity{model.EntityUsers, model.EntityUsers}},
	} {
		if _, err := src.targets.Register(ctx, tg); !errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("%s: %v, want invalid", name, err)
		}
	}
	if _, err := src.targets.Register(ctx, model.AccessFederationTarget{Name: "a", PeerInstanceID: other.id}); !errors.Is(err, accessfed.ErrUnpaired) {
		t.Errorf("unpaired peer: %v", err)
	}
	got := src.register(model.AccessFederationTarget{Name: "a", PeerInstanceID: dst.id, Entities: all(), PausedAt: t0})
	if !got.Created.Equal(t0) || got.Paused() {
		t.Errorf("registered = %+v", got)
	}
	for _, tg := range []model.AccessFederationTarget{{Name: "a", PeerInstanceID: other.id}, {Name: "b", PeerInstanceID: dst.id}} {
		if _, err := src.targets.Register(ctx, tg); !errors.Is(err, kernel.ErrConflict) && !errors.Is(err, accessfed.ErrUnpaired) {
			t.Errorf("duplicate %+v: %v", tg, err)
		}
	}
	if _, err := src.targets.Register(ctx, model.AccessFederationTarget{Name: "b", PeerInstanceID: dst.id}); !errors.Is(err, kernel.ErrConflict) {
		t.Errorf("a second target of the peer: %v", err)
	}
	// Inactive registration queued nothing.
	if _, err := src.store.WorkQueue().Get(ctx, accessfed.BroadcastKind, "a"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("an inactive target's broadcast: %v", err)
	}
	if out, err := src.targets.Broadcast(ctx, "a"); err != nil || out != accessfed.BroadcastIneligible {
		t.Errorf("broadcast to an inactive target: %v, %v", out, err)
	}

	got.Active = true
	if _, err := src.targets.Update(ctx, got); err != nil {
		t.Fatal(err)
	}
	if _, err := src.store.WorkQueue().Get(ctx, accessfed.BroadcastKind, "a"); err != nil {
		t.Errorf("activation with a new selection queued no broadcast: %v", err)
	}
	moved := got
	moved.PeerInstanceID = other.id
	if _, err := src.targets.Update(ctx, moved); !errors.Is(err, kernel.ErrInvalid) {
		t.Errorf("moving the target: %v", err)
	}
	if _, err := src.targets.Update(ctx, model.AccessFederationTarget{Name: "zz", PeerInstanceID: dst.id}); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("updating a missing target: %v", err)
	}
	if list, err := src.targets.List(ctx); err != nil || len(list) != 1 {
		t.Errorf("list = %+v, %v", list, err)
	}
	if err := src.targets.Delete(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := src.targets.Get(ctx, "a"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("get after delete: %v", err)
	}
	// A broadcast queued for a removed target completes with nothing asked.
	w.settle(t)
	if _, err := src.store.WorkQueue().Get(ctx, accessfed.BroadcastKind, "a"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("the removed target's broadcast is still queued: %v", err)
	}
}

func TestUnitAccessTargetsBroadcastOutcomes(t *testing.T) {
	w, src, dst := twoNodes(t)
	ctx := t.Context()
	src.register(model.AccessFederationTarget{Name: "dr", PeerInstanceID: dst.id, Active: true, Entities: all()})
	if out, err := src.targets.Broadcast(ctx, "dr"); err != nil || out != accessfed.BroadcastQueued {
		t.Errorf("while the first is queued = %v, %v; want queued", out, err)
	}
	if _, err := src.targets.Broadcast(ctx, "nope"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("missing target: %v", err)
	}
	w.settle(t)

	// Delivery in flight: queued behind it.
	w.down[dst.id] = true
	src.write(group("devs"))
	if out, err := src.targets.Broadcast(ctx, "dr"); err != nil || out != accessfed.BroadcastQueued {
		t.Errorf("behind delivery = %v, %v; want queued", out, err)
	}
	w.settle(t)

	// Paused and unreachable: queued, and asked again.
	src.advance(stale+time.Minute, false)
	src.write(group("ops"))
	w.settle(t)
	if !src.target("dr").Paused() {
		t.Fatal("not paused")
	}
	if out, err := src.targets.Broadcast(ctx, "dr"); err != nil || out != accessfed.BroadcastQueued {
		t.Errorf("unreachable = %v, %v; want queued", out, err)
	}
	w.settle(t)
	it, err := src.store.WorkQueue().Get(ctx, accessfed.BroadcastKind, "dr")
	if err != nil {
		t.Fatalf("the unreachable target's broadcast is gone: %v", err)
	}
	_ = it

	// A refusal is returned, and parks the queued work.
	delete(w.down, dst.id)
	w.refuse = &federated.RemoteRefusal{Status: 403, Message: "no"}
	w.settle(t)
	var refusal *federated.RemoteRefusal
	if _, err := src.targets.Broadcast(ctx, "dr"); !errors.As(err, &refusal) {
		t.Errorf("refused broadcast: %v", err)
	}
	w.refuse = nil
	if out, err := src.targets.Broadcast(ctx, "dr"); err != nil || out != accessfed.BroadcastSent {
		t.Errorf("after the refusal = %v, %v; want sent", out, err)
	}

	// Unpaired since.
	if err := src.store.Peers().Delete(ctx, dst.id); err != nil {
		t.Fatal(err)
	}
	if _, err := src.targets.Broadcast(ctx, "dr"); !errors.Is(err, accessfed.ErrUnpaired) {
		t.Errorf("unpaired: %v", err)
	}
	if err := src.store.WorkQueue().Enqueue(ctx, accessfed.BroadcastKind, "dr", nil, t0); err != nil {
		t.Fatal(err)
	}
	w.settle(t)
}

func TestUnitAccessTargetsValidate(t *testing.T) {
	w, src, dst := twoNodes(t)
	ctx := t.Context()
	if err := src.targets.Validate(ctx, dst.id); err != nil {
		t.Errorf("validate = %v", err)
	}
	if err := src.targets.Validate(ctx, "nobody"); !errors.Is(err, accessfed.ErrUnpaired) {
		t.Errorf("unknown peer: %v", err)
	}
	w.down[dst.id] = true
	if err := src.targets.Validate(ctx, dst.id); !errors.Is(err, federated.ErrUnavailable) {
		t.Errorf("unreachable: %v", err)
	}
	delete(w.down, dst.id)
	// The peer no longer holds access-federation with the source.
	p := must(dst.store.Peers().Get(ctx, src.id))
	p.UseCases = []model.UseCase{model.UseDistribution}
	if err := dst.store.Peers().Put(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := src.targets.Validate(ctx, dst.id); !errors.Is(err, accessfed.ErrUnpaired) {
		t.Errorf("one-sided pairing: %v", err)
	}
	noStatus := src.targets
	noStatus.Status = nil
	if err := noStatus.Validate(ctx, dst.id); !errors.Is(err, kernel.ErrStore) {
		t.Errorf("no status reads: %v", err)
	}
	denied := src.targets
	denied.Authorize = func(context.Context) error { return kernel.ErrForbidden }
	if _, err := denied.List(ctx); !errors.Is(err, kernel.ErrForbidden) {
		t.Errorf("authorize: %v", err)
	}
}

func TestUnitAccessStreamKindAnswers(t *testing.T) {
	_, src, dst := twoNodes(t)
	ctx := t.Context()
	k := src.kind
	if k.Name() != "access" || !slices.Equal(k.UseCases(streamsync.Send), []model.UseCase{model.UseAccessFederation}) {
		t.Errorf("name %q, use cases %v", k.Name(), k.UseCases(streamsync.Send))
	}
	if s := must(k.Streams(ctx)); !slices.Equal(s, []string{model.AccessStream}) {
		t.Errorf("streams = %v", s)
	}
	if s := must(k.Subscribers(ctx, model.AccessStream)); !slices.Equal(s, []string{dst.id}) {
		t.Errorf("subscribers = %v", s)
	}
	if s := must(k.Subscribers(ctx, "other")); s != nil {
		t.Errorf("other subscribers = %v", s)
	}
	if r := must(k.Recipients(ctx, model.AccessStream)); len(r) != 0 {
		t.Errorf("recipients before a target = %v", r)
	}
	peer := must(src.store.Peers().Get(ctx, dst.id))
	if ok := must(k.AllowsStream(ctx, model.AccessStream, peer, streamsync.Send)); ok {
		t.Error("sends to a peer that is no target")
	}
	if ok := must(k.AllowsStream(ctx, model.AccessStream, peer, streamsync.Receive)); !ok {
		t.Error("refuses to receive from a paired peer")
	}
	if ok := must(k.AllowsStream(ctx, "other", peer, streamsync.Receive)); ok {
		t.Error("allows another stream")
	}
	// A change no target selects is not appended.
	if err := src.kind.IdentityChanged(ctx, token("t", "ana")); err != nil {
		t.Fatal(err)
	}
	if head := must(src.store.Outbox().LastSeq(ctx, src.id, model.AccessStream)); head != 0 {
		t.Errorf("head = %d, want nothing appended", head)
	}
	src.register(model.AccessFederationTarget{Name: "dr", PeerInstanceID: dst.id, Entities: all()})
	if r := must(k.Recipients(ctx, model.AccessStream)); !slices.Equal(r, []string{dst.id}) {
		t.Errorf("recipients = %v; an inactive target keeps its entries", r)
	}
	if ok := must(k.AllowsStream(ctx, model.AccessStream, peer, streamsync.Send)); ok {
		t.Error("sends to an inactive target")
	}
	if ok := must(k.References(ctx, model.AccessStream, "")); ok {
		t.Error("references content")
	}
	if err := k.Publish(ctx, model.AccessStream, "", 0); err != nil {
		t.Error(err)
	}
	if p := must(k.Pending(ctx, model.AccessStream, "")); p != nil {
		t.Errorf("pending = %v", p)
	}
	if ok := must(k.AuthoritativeSnapshot(ctx, model.AccessStream)); !ok {
		t.Error("not authoritative")
	}
	if p := must(k.Paused(ctx, model.AccessStream, "nobody")); p {
		t.Error("paused a peer that is no target")
	}
	idle := k
	idle.StaleAfter = 0
	src.advance(24*time.Hour, false)
	if p := must(idle.Paused(ctx, model.AccessStream, dst.id)); p {
		t.Error("paused without a stale window")
	}
	if items := must(k.SnapshotItems(ctx, src.id, "other", "", 10)); items != nil {
		t.Errorf("other stream items = %v", items)
	}
	if items := must(k.LocalItems(ctx, src.id, "other", "", 10)); items != nil {
		t.Errorf("other stream local items = %v", items)
	}
	for _, key := range []string{"bad", "0/robots/x", "9/users/x"} {
		if err := dst.kind.Discard(ctx, src.id, model.AccessStream, key); err != nil {
			t.Errorf("discard %q: %v", key, err)
		}
	}
	for _, en := range []model.SnapshotEntry{{Key: "!selection", Payload: []byte("{")}, {Key: "1/groups/x", Payload: []byte("{")}} {
		if err := dst.kind.Reconcile(ctx, src.id, model.AccessStream, en, true); err != nil {
			t.Errorf("reconcile %q: %v", en.Key, err)
		}
	}
	if err := dst.kind.Reconcile(ctx, src.id, "other", model.SnapshotEntry{Key: "x"}, true); err != nil {
		t.Error(err)
	}
}

func TestUnitAccessStreamSnapshotPages(t *testing.T) {
	_, src, dst := twoNodes(t)
	ctx := t.Context()
	for _, c := range []accessapi.IdentityChange{group("b"), group("a"), user("u1"), user("u2"), environment("e")} {
		src.write(c)
	}
	var got []string
	after := ""
	for {
		page := must(src.kind.SnapshotItems(ctx, src.id, model.AccessStream, after, 2))
		if len(page) == 0 {
			break
		}
		for _, it := range page {
			got = append(got, it.Key)
		}
		after = page[len(page)-1].Key
	}
	want := []string{"!selection", "0/environments/e", "1/groups/a", "1/groups/b", "2/users/u1", "2/users/u2"}
	if !slices.Equal(got, want) {
		t.Errorf("snapshot keys = %v, want %v", got, want)
	}
	// LocalItems lists only what came from the origin.
	for _, c := range []accessapi.IdentityChange{group("a"), user("u1")} {
		if err := dst.identity.Apply(ctx, accessapi.IdentityApply{Origin: src.id, Change: c}); err != nil {
			t.Fatal(err)
		}
	}
	dst.write(group("mine"))
	local := must(dst.kind.LocalItems(ctx, src.id, model.AccessStream, "", 1))
	if len(local) != 1 || local[0].Key != "1/groups/a" {
		t.Errorf("local page = %+v", local)
	}
	local = must(dst.kind.LocalItems(ctx, src.id, model.AccessStream, local[0].Key, 10))
	if len(local) != 1 || local[0].Key != "2/users/u1" {
		t.Errorf("local after = %+v", local)
	}
}

func TestUnitAccessResetNeedsBroadcast(t *testing.T) {
	w, src, dst := twoNodes(t)
	ctx := t.Context()
	target := model.AccessFederationTarget{Name: "dr", PeerInstanceID: dst.id, Active: true, Entities: all()}
	src.register(target)
	src.write(group("baseline"))
	w.settle(t)
	restore := errors.New("restore source backup")
	err := src.store.Tx(ctx, func(txctx context.Context) error {
		c := group("after-backup")
		c.Operation = accessapi.IdentityUpsert
		if err := src.kind.IdentityChanged(txctx, c); err != nil {
			return err
		}
		if err := src.engine.Dispatch(txctx, dst.id, model.AccessStream); err != nil {
			return err
		}
		return restore
	})
	if !errors.Is(err, restore) {
		t.Fatal(err)
	}
	hasLater := func() bool { _, ok := dst.identity.has(accessapi.IdentityGroups)["after-backup"]; return ok }
	if !hasLater() {
		t.Fatal("target did not receive the group before restore")
	}
	src.advance(time.Second, true)
	src.write(group("after-restore"))
	w.settle(t)
	peerCursor := func() outbox.PeerCursor { return must(src.store.Outbox().Cursor(ctx, dst.id, model.AccessStream)) }
	if peerCursor().DivergedAt.IsZero() {
		t.Fatal("source did not detect its restored history")
	}
	if err := src.targets.Delete(ctx, "dr"); err != nil {
		t.Fatal(err)
	}
	src.register(target)
	w.settle(t)
	if !hasLater() || !peerCursor().ResetRequestedAt.IsZero() {
		t.Fatal("registration authorized a destructive broadcast")
	}
	target.Entities = []model.FederatedEntity{model.EntityGroups}
	if _, err := src.targets.Update(ctx, target); err != nil {
		t.Fatal(err)
	}
	w.settle(t)
	if !hasLater() || !peerCursor().ResetRequestedAt.IsZero() {
		t.Fatal("selection update authorized a destructive broadcast")
	}
	if _, err := src.targets.Broadcast(ctx, "dr"); err != nil {
		t.Fatal(err)
	}
	w.settle(t)
	if c := peerCursor(); hasLater() || !c.DivergedAt.IsZero() || !c.ResetRequestedAt.IsZero() {
		t.Fatalf("operator broadcast left group or diverged cursor: %+v", c)
	}
}
