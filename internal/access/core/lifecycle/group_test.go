package lifecycle_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
)

type stagedGroup struct {
	Facts api.GroupChangedEvent
	Raw   string
}

// takeGroups returns the group.changed events staged since the last read,
// each checked for the facts every one carries. Events of other topics are
// passed over.
func (w *world) takeGroups() []stagedGroup {
	w.t.Helper()
	var out []stagedGroup
	for _, e := range w.fresh() {
		if e.Topic != api.GroupChanged {
			continue
		}
		s := stagedGroup{Raw: string(e.Payload)}
		if err := json.Unmarshal(e.Payload, &s.Facts); err != nil {
			w.t.Fatal(err)
		}
		if e.Key != s.Facts.Group || s.Facts.Version != 1 || s.Facts.Outcome != "committed" {
			w.t.Fatalf("group.changed keyed %q carries %s", e.Key, s.Raw)
		}
		out = append(out, s)
	}
	return out
}

// change is the facts of one expected event; the counts are the lists'.
func change(group, kind string, added, removed []string) api.GroupChangedEvent {
	return api.GroupChangedEvent{
		Group: group, Change: kind, Added: added, Removed: removed, AddedCount: len(added), RemovedCount: len(removed),
	}
}

// wantGroups requires exactly the events want since the last read, in
// order, none of them truncated.
func (w *world) wantGroups(what string, want ...api.GroupChangedEvent) {
	w.t.Helper()
	got := w.takeGroups()
	if len(got) != len(want) {
		w.t.Fatalf("%s staged %d group events, want %d: %+v", what, len(got), len(want), got)
	}
	for i, g := range got {
		f, x := g.Facts, want[i]
		if f.Group != x.Group || f.Change != x.Change || !slices.Equal(f.Added, x.Added) || !slices.Equal(f.Removed, x.Removed) ||
			f.AddedCount != x.AddedCount || f.RemovedCount != x.RemovedCount || f.Truncated || f.AppliedFrom != x.AppliedFrom {
			w.t.Fatalf("%s staged %s, want %+v", what, g.Raw, x)
		}
	}
}

func (w *world) tx(work func(ctx context.Context) error) {
	w.t.Helper()
	if err := w.db.Tx(w.t.Context(), work); err != nil {
		w.t.Fatal(err)
	}
}

// setGroups writes the user's groups through the user store, which changes
// memberships as the group store does.
func (w *world) setGroups(ctx context.Context, user string, groups ...string) error {
	u, err := w.db.Users().Get(ctx, user)
	if err != nil {
		return err //nolint:wrapcheck // test
	}
	u.Groups = groups
	return w.db.Users().Update(ctx, u) //nolint:wrapcheck // test
}

// TestUnitGroupChangedNetsPerTransaction: every group and membership write
// stages one group.changed with the net change of its root transaction
// (research 45, SR-50 and SR-52); an unchanged write and a rolled-back
// transaction stage nothing.
func TestUnitGroupChangedNetsPerTransaction(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	groups, users := w.db.Groups(), w.db.Users()
	for _, name := range []string{"a", "b", "c", "d"} {
		w.create(name, model.UserEnabled)
	}
	w.wantGroups("creating users in no group")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	g := model.Group{Name: "g", Description: "first", Members: []string{"b", "a"}}

	must(groups.Create(ctx, g))
	w.wantGroups("a create with members", change("g", api.GroupChangeCreated, []string{"a", "b"}, nil))
	must(groups.Update(ctx, g))
	w.wantGroups("an update that stores what is stored")
	g.Description = "second"
	must(groups.Update(ctx, g))
	w.wantGroups("an update of a field", change("g", api.GroupChangeUpdated, nil, nil))
	g.Members = []string{"a", "c"}
	must(groups.Update(ctx, g))
	w.wantGroups("an update of the members alone", change("g", api.GroupChangeMembers, []string{"c"}, []string{"b"}))
	g.Description, g.Members = "third", []string{"a", "b", "c"}
	must(groups.Update(ctx, g))
	w.wantGroups("an update of a field and the members", change("g", api.GroupChangeUpdated, []string{"b"}, nil))

	must(groups.AddMembers(ctx, "g", "c"))
	w.wantGroups("adding a member that is one")
	must(groups.RemoveMembers(ctx, "g", "d"))
	w.wantGroups("removing a user that is no member")
	must(groups.AddMembers(ctx, "g", "d", "c"))
	w.wantGroups("adding one new member and one old", change("g", api.GroupChangeMembers, []string{"d"}, nil))
	must(groups.RemoveMembers(ctx, "g", "d"))
	w.wantGroups("removing a member", change("g", api.GroupChangeMembers, nil, []string{"d"}))

	// A member added and removed, or removed and added, in one transaction
	// is in neither list, and with nothing else changed there is no event.
	w.tx(func(ctx context.Context) error {
		if err := groups.AddMembers(ctx, "g", "d"); err != nil {
			return err //nolint:wrapcheck // test
		}
		return groups.RemoveMembers(ctx, "g", "d") //nolint:wrapcheck // test
	})
	w.wantGroups("a member added and removed in one transaction")
	w.tx(func(ctx context.Context) error {
		if err := groups.RemoveMembers(ctx, "g", "a"); err != nil {
			return err //nolint:wrapcheck // test
		}
		if err := groups.AddMembers(ctx, "g", "a", "d"); err != nil {
			return err //nolint:wrapcheck // test
		}
		return groups.RemoveMembers(ctx, "g", "b") //nolint:wrapcheck // test
	})
	w.wantGroups("a member removed and added again beside two real changes", change("g", api.GroupChangeMembers, []string{"d"}, []string{"b"}))

	// Created and deleted cancels; created wins over updated.
	w.tx(func(ctx context.Context) error {
		if err := groups.Create(ctx, model.Group{Name: "h", Members: []string{"a"}}); err != nil {
			return err //nolint:wrapcheck // test
		}
		return groups.Delete(ctx, "h") //nolint:wrapcheck // test
	})
	w.wantGroups("a group created and deleted in one transaction")
	w.tx(func(ctx context.Context) error {
		if err := groups.Create(ctx, model.Group{Name: "h", Members: []string{"a"}}); err != nil {
			return err //nolint:wrapcheck // test
		}
		if err := groups.Update(ctx, model.Group{Name: "h", Description: "changed", Members: []string{"a", "b"}}); err != nil {
			return err //nolint:wrapcheck // test
		}
		return groups.RemoveMembers(ctx, "h", "a") //nolint:wrapcheck // test
	})
	w.wantGroups("a group created and then updated", change("h", api.GroupChangeCreated, []string{"b"}, nil))

	// Deleted wins over everything and lists the members the group had
	// before the transaction: g holds a, c and d.
	w.tx(func(ctx context.Context) error {
		if err := groups.Update(ctx, model.Group{Name: "g", Description: "fourth", Members: []string{"a", "b", "c", "d"}}); err != nil {
			return err //nolint:wrapcheck // test
		}
		return groups.Delete(ctx, "g") //nolint:wrapcheck // test
	})
	w.wantGroups("a group updated and then deleted", change("g", api.GroupChangeDeleted, nil, []string{"a", "c", "d"}))

	// Deleted and created again is one group that ended different.
	w.tx(func(ctx context.Context) error {
		if err := groups.Delete(ctx, "h"); err != nil {
			return err //nolint:wrapcheck // test
		}
		return groups.Create(ctx, model.Group{Name: "h", Members: []string{"c"}}) //nolint:wrapcheck // test
	})
	w.wantGroups("a group deleted and created again", change("h", api.GroupChangeUpdated, []string{"c"}, []string{"b"}))

	// A user write changes memberships too: h holds c.
	must(groups.Create(ctx, model.Group{Name: "k"}))
	w.wantGroups("a create without members", change("k", api.GroupChangeCreated, nil, nil))
	must(w.setGroups(ctx, "a", "h", "k"))
	w.wantGroups("a user update that joins two groups",
		change("h", api.GroupChangeMembers, []string{"a"}, nil), change("k", api.GroupChangeMembers, []string{"a"}, nil))
	must(w.setGroups(ctx, "a", "h", "k"))
	w.wantGroups("a user update that keeps the groups")
	must(w.setGroups(ctx, "a", "k"))
	w.wantGroups("a user update that leaves one group", change("h", api.GroupChangeMembers, nil, []string{"a"}))
	must(users.Create(ctx, model.User{Name: "e", Status: model.UserEnabled, Groups: []string{"k", "h"}}))
	w.wantGroups("a user created in two groups",
		change("h", api.GroupChangeMembers, []string{"e"}, nil), change("k", api.GroupChangeMembers, []string{"e"}, nil))
	must(users.Delete(ctx, "e"))
	w.wantGroups("a user in two groups deleted",
		change("h", api.GroupChangeMembers, nil, []string{"e"}), change("k", api.GroupChangeMembers, nil, []string{"e"}))

	// Two groups in one transaction: one event each, in the order first
	// reported; and a group whose two writes cancel has none beside them.
	w.tx(func(ctx context.Context) error {
		if err := groups.AddMembers(ctx, "k", "b"); err != nil {
			return err //nolint:wrapcheck // test
		}
		if err := groups.AddMembers(ctx, "h", "b"); err != nil {
			return err //nolint:wrapcheck // test
		}
		return groups.RemoveMembers(ctx, "h", "b") //nolint:wrapcheck // test
	})
	w.wantGroups("two groups in one transaction, one of them unchanged", change("k", api.GroupChangeMembers, []string{"b"}, nil))

	// An applied write names its source, on a context derived inside the
	// transaction and with no caller transaction.
	const peer = "jfrt@peer-a"
	applied := change("k", api.GroupChangeMembers, []string{"d"}, nil)
	applied.AppliedFrom = peer
	w.tx(func(ctx context.Context) error {
		return groups.AddMembers(port.WithAppliedFrom(ctx, peer), "k", "d") //nolint:wrapcheck // test
	})
	w.wantGroups("an applied member change", applied)
	applied = change("k", api.GroupChangeDeleted, nil, []string{"a", "b", "d"})
	applied.AppliedFrom = peer
	must(groups.Delete(port.WithAppliedFrom(ctx, peer), "k"))
	w.wantGroups("an applied delete with no caller transaction", applied)

	// A rolled-back transaction stages nothing and keeps the group.
	boom := errors.New("rolled back")
	err := w.db.Tx(ctx, func(ctx context.Context) error {
		if err := groups.AddMembers(ctx, "h", "a"); err != nil {
			return err //nolint:wrapcheck // test
		}
		if err := groups.Create(ctx, model.Group{Name: "m"}); err != nil {
			return err //nolint:wrapcheck // test
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("Tx = %v", err)
	}
	w.wantGroups("a rolled-back transaction")
	if h, err := groups.Get(ctx, "h"); err != nil || !slices.Equal(h.Members, []string{"c"}) {
		t.Fatalf("after the rollback h = %+v, %v", h, err)
	}
	if err := groups.Delete(ctx, "nobody"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("deleting a missing group = %v", err)
	}
	w.wantGroups("deleting a missing group")

	// The quiet marker is the seed's (P22 ruling R25): a write under it
	// stages nothing, of a group or of a user.
	quiet := port.QuietLifecycleChanges(ctx)
	must(groups.Create(quiet, model.Group{Name: "q", Members: []string{"a"}}))
	must(w.set(quiet, "a", model.UserDisabled))
	must(users.Delete(quiet, "a"))
	must(groups.Delete(quiet, "q"))
	if got := w.fresh(); len(got) != 0 {
		t.Fatalf("writes under the quiet marker staged %+v", got)
	}
}

// longNames returns n distinct user names of 200 characters, sorted.
func longNames(prefix string, n int) []string {
	out := make([]string, n)
	for i := range out {
		head := fmt.Sprintf("%s%05d-", prefix, i)
		out[i] = head + strings.Repeat("u", 200-len(head))
	}
	return out
}

// TestUnitGroupChangedStaysUnderOutboxBound: a group of 20,000 members with
// 200-character names is created, emptied, filled again and deleted, and
// each event stages, under three quarters of the outbox bound, with exact
// counts and Truncated set (research 45, SR-53). The lists keep their first
// names, Removed giving way before Added.
func TestUnitGroupChangedStaysUnderOutboxBound(t *testing.T) {
	const bound = outbox.MaxEventPayload * 3 / 4
	w := newWorld(t)
	ctx := t.Context()
	groups := w.db.Groups()
	names := longNames("m", 20000)
	others := longNames("n", 400)
	// One transaction: the users are a fixture, and a group-less create
	// stages nothing.
	w.tx(func(ctx context.Context) error {
		for _, n := range slices.Concat(names, others) {
			if err := w.db.Users().Create(ctx, model.User{Name: n, Status: model.UserEnabled}); err != nil {
				return err //nolint:wrapcheck // test
			}
		}
		return nil
	})
	if got := w.fresh(); len(got) != 0 {
		t.Fatalf("creating the users staged %d events", len(got))
	}
	// one requires a single truncated event with the true counts whose
	// lists are the first names of the full ones, and returns it.
	one := func(what, kind string, added, removed []string) api.GroupChangedEvent {
		t.Helper()
		got := w.takeGroups()
		if len(got) != 1 {
			t.Fatalf("%s staged %d group events, want 1", what, len(got))
		}
		f := got[0].Facts
		if f.Group != "big" || f.Change != kind || !f.Truncated || f.AddedCount != len(added) || f.RemovedCount != len(removed) {
			t.Fatalf("%s staged %s %s: truncated %v, counts %d and %d, want %d and %d",
				what, f.Group, f.Change, f.Truncated, f.AddedCount, f.RemovedCount, len(added), len(removed))
		}
		if len(got[0].Raw) > bound {
			t.Fatalf("%s staged %d bytes, over the %d kept free of the outbox bound", what, len(got[0].Raw), bound)
		}
		if len(f.Added) > len(added) || !slices.Equal(f.Added, added[:len(f.Added)]) ||
			len(f.Removed) > len(removed) || !slices.Equal(f.Removed, removed[:len(f.Removed)]) {
			t.Fatalf("%s: the lists are not the first names in order", what)
		}
		if len(f.Added)+len(f.Removed) == 0 {
			t.Fatalf("%s kept no name at all", what)
		}
		return f
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	must(groups.Create(ctx, model.Group{Name: "big", Members: names}))
	one("creating the group", api.GroupChangeCreated, names, nil)
	must(groups.Update(ctx, model.Group{Name: "big"}))
	one("emptying the group", api.GroupChangeMembers, nil, names)
	must(groups.AddMembers(ctx, "big", names...))
	one("filling the group", api.GroupChangeMembers, names, nil)
	must(groups.Delete(ctx, "big"))
	one("deleting the group", api.GroupChangeDeleted, nil, names)

	// Both lists over the bound together: Removed gives way first, so it
	// keeps a name only once Added is whole.
	must(groups.Create(ctx, model.Group{Name: "big", Members: names[:300]}))
	w.takeGroups()
	must(groups.Update(ctx, model.Group{Name: "big", Members: others[:300]}))
	f := one("replacing 300 members with 300 others", api.GroupChangeMembers, others[:300], names[:300])
	if len(f.Removed) != 0 || len(f.Added) == 0 {
		t.Fatalf("kept %d added and %d removed names, want Removed dropped before any of Added", len(f.Added), len(f.Removed))
	}
	must(groups.Update(ctx, model.Group{Name: "big", Members: names[:100]}))
	f = one("replacing 300 members with 100 others", api.GroupChangeMembers, names[:100], others[:300])
	if len(f.Added) != 100 || len(f.Removed) == 0 {
		t.Fatalf("kept %d added and %d removed names, want all 100 added and the first removed", len(f.Added), len(f.Removed))
	}

	// The control: a change that fits is whole and not truncated.
	must(groups.Update(ctx, model.Group{Name: "big", Members: names[:101]}))
	w.wantGroups("a change that fits", change("big", api.GroupChangeMembers, names[100:101], nil))
}

// TestUnitGroupChangedCarriesNoSecrets: the payload is the group name, the
// change, user names, counts, the actor and the applied origin, whatever
// the group and user rows hold.
func TestUnitGroupChangedCarriesNoSecrets(t *testing.T) {
	w := newWorld(t)
	ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "root", Admin: true, Realm: "internal"})
	if err := w.db.Users().Create(ctx, model.User{
		Name: "alice", Email: "alice@private-mail.example", Status: model.UserEnabled,
		PasswordHash: []byte("$argon2id$private-hash-fixture"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.db.Tokens().Create(ctx, model.Token{ID: "private-token-id-fixture", Subject: "jfac@x/users/alice"}); err != nil {
		t.Fatal(err)
	}
	g := model.Group{
		Name: "team", Description: "private-description-fixture", Realm: "ldap",
		RealmAttributes: "private-dn-fixture", ExternalID: "private-external-id-fixture", Members: []string{"alice"},
	}
	if err := w.db.Groups().Create(ctx, g); err != nil {
		t.Fatal(err)
	}
	g.Description, g.Members = "private-description-changed", nil
	if err := w.db.Groups().Update(ctx, g); err != nil {
		t.Fatal(err)
	}
	if err := w.db.Groups().AddMembers(port.WithAppliedFrom(ctx, "jfrt@peer-a"), "team", "alice"); err != nil {
		t.Fatal(err)
	}
	if err := w.db.Users().Delete(ctx, "alice"); err != nil {
		t.Fatal(err)
	}
	if err := w.db.Groups().Delete(ctx, "team"); err != nil {
		t.Fatal(err)
	}
	got := w.takeGroups()
	if len(got) != 5 {
		t.Fatalf("staged %+v", got)
	}
	for _, e := range got {
		for _, private := range []string{
			"private-mail", "private-hash", "private-token", "private-description", "private-dn", "private-external", "argon2",
			"email", "password", "description", "realm",
		} {
			if strings.Contains(e.Raw, private) {
				t.Errorf("the payload holds %q: %s", private, e.Raw)
			}
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(e.Raw), &fields); err != nil {
			t.Fatal(err)
		}
		for k := range fields {
			switch k {
			case "version", "outcome", "actor", "group", "change", "added", "removed", "added_count", "removed_count", "truncated", "applied_from":
			default:
				t.Errorf("the payload has the field %q: %s", k, e.Raw)
			}
		}
		if e.Facts.Actor.Name != "root" || e.Facts.Actor.System {
			t.Errorf("actor = %+v, want the caller", e.Facts.Actor)
		}
	}
}
