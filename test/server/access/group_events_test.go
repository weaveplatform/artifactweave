package access_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/pkg/containertest"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// groupEventsConsumer reads the module event stream in the group.changed
// tests. Nothing acknowledges past it, so every event stays readable.
const groupEventsConsumer = "group-events-proof"

// eventTap reads a runtime's module events as they are staged.
type eventTap struct {
	t      *testing.T
	rt     *harness.Runtime
	origin string
	read   int
}

// tapEvents registers the consumer and passes over whatever the stream
// retains already, so a test judges only what its own writes stage.
func tapEvents(t *testing.T, rt *harness.Runtime) *eventTap {
	t.Helper()
	origin, err := instance.EnsureID(t.Context(), rt.Store)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.Store.Events().RegisterConsumer(t.Context(), origin, groupEventsConsumer); err != nil {
		t.Fatal(err)
	}
	e := &eventTap{t: t, rt: rt, origin: origin}
	e.fresh()
	return e
}

// fresh returns the events staged since the last read, of every topic.
func (e *eventTap) fresh() []outbox.Event {
	e.t.Helper()
	events, _, err := e.rt.Store.Events().Next(e.t.Context(), e.origin, groupEventsConsumer, kernel.MaxLimit)
	if err != nil {
		e.t.Fatal(err)
	}
	if len(events) == kernel.MaxLimit {
		e.t.Fatal("the event stream is longer than one read")
	}
	out := events[e.read:]
	e.read = len(events)
	return out
}

// groupChanges are the group.changed payloads among events, in order, for
// the named groups or for every group when none is named. A user created
// through the identity service joins every auto-join group, the seeded
// readers included, and stages an event for each (P22 owner decision 51),
// which is why most tests name the groups they judge.
func groupChanges(t *testing.T, events []outbox.Event, groups ...string) []api.GroupChangedEvent {
	t.Helper()
	var out []api.GroupChangedEvent
	for _, ev := range events {
		if ev.Topic != api.GroupChanged {
			continue
		}
		var facts api.GroupChangedEvent
		if err := json.Unmarshal(ev.Payload, &facts); err != nil {
			t.Fatalf("%s payload: %v", ev.Topic, err)
		}
		if ev.Key != facts.Group || facts.Version != 1 || facts.Outcome != "committed" || facts.AppliedFrom != "" || facts.Truncated ||
			facts.AddedCount != len(facts.Added) || facts.RemovedCount != len(facts.Removed) {
			t.Fatalf("group.changed keyed %q carries %s", ev.Key, ev.Payload)
		}
		if len(groups) == 0 || slices.Contains(groups, facts.Group) {
			out = append(out, facts)
		}
	}
	return out
}

// groups reads the group.changed events staged since the last read.
func (e *eventTap) groups(names ...string) []api.GroupChangedEvent {
	e.t.Helper()
	return groupChanges(e.t, e.fresh(), names...)
}

// changed is one expected event.
func changed(group, change string, added, removed []string) api.GroupChangedEvent {
	return api.GroupChangedEvent{Group: group, Change: change, Added: added, Removed: removed}
}

// wantChanges requires that got is exactly want, in order: the group, the
// change and the members added and removed.
func wantChanges(t *testing.T, what string, got []api.GroupChangedEvent, want ...api.GroupChangedEvent) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s staged %d group.changed, want %d: %+v", what, len(got), len(want), got)
	}
	for i, g := range got {
		x := want[i]
		if g.Group != x.Group || g.Change != x.Change || !slices.Equal(g.Added, x.Added) || !slices.Equal(g.Removed, x.Removed) {
			t.Fatalf("%s staged %+v, want %+v", what, g, x)
		}
	}
}

// byAdmin requires that every event names the administrator as its actor.
func byAdmin(t *testing.T, what string, got []api.GroupChangedEvent) {
	t.Helper()
	for _, g := range got {
		if g.Actor.Name != "admin" || g.Actor.System {
			t.Fatalf("%s: the actor of %s is %+v, want the caller", what, g.Group, g.Actor)
		}
	}
}

// TestAccGroupChangedFromSCIM: each SCIM group write stages one
// group.changed in its transaction with the exact change and members, and
// an identical repeat stages none (research 45, SR-50 and SR-51).
func TestAccGroupChangedFromSCIM(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		const team = "ge-scim-team"
		a, b, c := "ge-scim-a", "ge-scim-b", "ge-scim-c"
		w.newUsers(t, a, b, c)
		tap := tapEvents(t, w.rt)
		path := scimGroupPath(team)
		step := func(what string, want ...api.GroupChangedEvent) {
			t.Helper()
			got := tap.groups(team)
			wantChanges(t, what, got, want...)
			byAdmin(t, what, got)
		}
		patch := func(what, ops string) {
			t.Helper()
			scimNoContent(t, what, scimCall(t, w.h, http.MethodPatch, path, w.admin, scimPatch(ops)))
		}
		add := `{"op":"add","path":"members","value":` + scimMembers(c) + `}`

		scimOK(t, w.h, http.MethodPost, scimGroups, w.admin, scimGroupBody(team, b, a), http.StatusCreated)
		step("a POST with members", changed(team, api.GroupChangeCreated, []string{a, b}, nil))
		patch("a PATCH add", add)
		step("a PATCH add", changed(team, api.GroupChangeMembers, []string{c}, nil))
		patch("the same PATCH add again", add)
		step("an identical PATCH add")
		patch("a PATCH remove", `{"op":"remove","path":"members[value eq \"`+a+`\"]"}`)
		step("a PATCH remove", changed(team, api.GroupChangeMembers, nil, []string{a}))
		scimOK(t, w.h, http.MethodPut, path, w.admin, scimGroupBody(team, a), http.StatusOK)
		step("a PUT replace", changed(team, api.GroupChangeMembers, []string{a}, []string{b, c}))
		scimOK(t, w.h, http.MethodPut, path, w.admin, scimGroupBody(team, a), http.StatusOK)
		step("an identical PUT")
		// An administrator may be a member of an ordinary group (P22 owner
		// decision 49), and joining one is a change like any other.
		patch("a PATCH add of an administrator", `{"op":"add","path":"members","value":`+scimMembers("admin")+`}`)
		step("adding an administrator to an ordinary group", changed(team, api.GroupChangeMembers, []string{"admin"}, nil))
		scimNoContent(t, "a DELETE", scimCall(t, w.h, http.MethodDelete, path, w.admin, ""))
		step("a DELETE", changed(team, api.GroupChangeDeleted, nil, []string{"admin", a}))
		w.noGroup(t, team)
	})
}

// TestAccGroupChangedFromAccessAPI: the Access API's group, member and
// user-groups writes stage the event, because the store reports it.
func TestAccGroupChangedFromAccessAPI(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		const team, other = "ge-access-team", "ge-access-other"
		a, b := "ge-access-a", "ge-access-b"
		w.newUsers(t, a, b)
		tap := tapEvents(t, w.rt)
		groups := "/access/api/v2/groups"
		step := func(what string, want ...api.GroupChangedEvent) {
			t.Helper()
			got := tap.groups(team, other)
			wantChanges(t, what, got, want...)
			byAdmin(t, what, got)
		}

		w.newGroup(t, team, "", a)
		step("POST /access/api/v2/groups", changed(team, api.GroupChangeCreated, []string{a}, nil))
		w.newGroup(t, other, "")
		step("POST /access/api/v2/groups without members", changed(other, api.GroupChangeCreated, nil, nil))
		ldapCall(t, w.h, http.MethodPatch, groups+"/"+team, w.admin, `{"description":"changed"}`, http.StatusOK)
		step("PATCH /access/api/v2/groups/{name}", changed(team, api.GroupChangeUpdated, nil, nil))
		ldapCall(t, w.h, http.MethodPatch, groups+"/"+team+"/members", w.admin, `{"add":["`+b+`"],"remove":["`+a+`"]}`, http.StatusOK)
		step("PATCH /access/api/v2/groups/{name}/members", changed(team, api.GroupChangeMembers, []string{b}, []string{a}))
		ldapCall(t, w.h, http.MethodPatch, "/access/api/v2/users/"+b+"/groups", w.admin,
			`{"add":["`+other+`"],"remove":["`+team+`"]}`, http.StatusOK)
		step("PATCH /access/api/v2/users/{name}/groups",
			changed(team, api.GroupChangeMembers, nil, []string{b}), changed(other, api.GroupChangeMembers, []string{b}, nil))
		ldapCall(t, w.h, http.MethodDelete, groups+"/"+other, w.admin, "", http.StatusNoContent)
		step("DELETE /access/api/v2/groups/{name}", changed(other, api.GroupChangeDeleted, nil, []string{b}))
		w.noGroup(t, other)
	})
}

// TestAccGroupChangedFromLegacyAPI: the legacy security API's group writes
// and a legacy user PUT with a groups list stage the event.
func TestAccGroupChangedFromLegacyAPI(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		const team = "ge-legacy-team"
		a, b, u := "ge-legacy-a", "ge-legacy-b", "ge-legacy-u"
		w.newUsers(t, a, b)
		tap := tapEvents(t, w.rt)
		path := secGroups + "/" + team
		step := func(what string, want ...api.GroupChangedEvent) {
			t.Helper()
			got := tap.groups(team)
			wantChanges(t, what, got, want...)
			byAdmin(t, what, got)
		}
		put := `{"name":"` + team + `","description":"first","userNames":["` + a + `"]}`

		ldapCall(t, w.h, http.MethodPut, path, w.admin, put, http.StatusCreated)
		step("PUT /artifactory/api/security/groups/{name}", changed(team, api.GroupChangeCreated, []string{a}, nil))
		ldapCall(t, w.h, http.MethodPut, path, w.admin, put, http.StatusCreated)
		step("an identical PUT")
		ldapCall(t, w.h, http.MethodPost, path, w.admin, `{"userNames":["`+b+`"]}`, http.StatusOK)
		step("POST /artifactory/api/security/groups/{name} with members", changed(team, api.GroupChangeMembers, []string{b}, []string{a}))
		ldapCall(t, w.h, http.MethodPost, path, w.admin, `{"description":"second"}`, http.StatusOK)
		step("POST /artifactory/api/security/groups/{name} with a field", changed(team, api.GroupChangeUpdated, nil, nil))
		ldapCall(t, w.h, http.MethodPut, "/artifactory/api/security/users/"+u, w.admin,
			`{"email":"`+u+`@example.com","password":"Legacy-user-pass-1","groups":["`+team+`"]}`, http.StatusCreated)
		step("a legacy user PUT with a groups list", changed(team, api.GroupChangeMembers, []string{u}, nil))
		ldapCall(t, w.h, http.MethodDelete, path, w.admin, "", http.StatusOK)
		step("DELETE /artifactory/api/security/groups/{name}", changed(team, api.GroupChangeDeleted, nil, []string{b, u}))
		w.noGroup(t, team)
	})
}

// TestAccGroupChangedFromSignInMapping: a Crowd sign-in that asserts a
// mapped group stages one event with the user added, and, with
// override_all_groups_upon_login on, a sign-in that no longer asserts it
// stages one with the user removed. The mapping writes the group store
// without the identity service, so only a report from the store covers it.
func TestAccGroupChangedFromSignInMapping(t *testing.T) {
	forBackends(t, func(t *testing.T, backend string) {
		w := openCrowdLogin(t, backend, false)
		if err := w.rt.Store.Users().Create(t.Context(), accesstest.User{Name: "erin", Realm: "crowd", Groups: []string{"crowd-users", "ops"}}); err != nil {
			t.Fatal(err)
		}
		w.model.AddUser("erin", crowdPasswords["erin"], "erin@crowd.example.test", true, "developers", "Ops")
		w.crowdSettings(nil)
		tap := tapEvents(t, w.rt)

		w.call(http.MethodGet, crowdFile, w.crowdUser("erin"), "", http.StatusOK)
		wantChanges(t, "a sign-in that asserts developers", tap.groups(),
			changed("developers", api.GroupChangeMembers, []string{"erin"}, nil))
		if got := w.user("erin").Groups; !slices.Equal(got, []string{"crowd-users", "developers", "ops"}) {
			t.Fatalf("erin after the first sign-in: %v", got)
		}

		// A settings write ends the remembered login, so the next request
		// asks Crowd again.
		w.model.AddUser("erin", crowdPasswords["erin"], "erin@crowd.example.test", true, "Ops")
		w.crowdSettings(map[string]any{"override_all_groups_upon_login": true})
		w.call(http.MethodGet, crowdFile, w.crowdUser("erin"), "", http.StatusOK)
		wantChanges(t, "a sign-in that no longer asserts developers", tap.groups(),
			changed("developers", api.GroupChangeMembers, nil, []string{"erin"}))
		if got := w.user("erin").Groups; !slices.Equal(got, []string{"crowd-users", "ops"}) {
			t.Fatalf("erin after the second sign-in: %v", got)
		}
	})
}

// TestAccGroupChangedFromAutoJoin: a user created by a first sign-in joins
// every auto-join group and stages one event for each.
func TestAccGroupChangedFromAutoJoin(t *testing.T) {
	forBackends(t, func(t *testing.T, backend string) {
		w := openCrowdLogin(t, backend, false)
		w.crowdSettings(nil)
		auto, err := w.rt.Store.Groups().AutoJoin(t.Context())
		if err != nil || !slices.Contains(auto, "readers") || !slices.Contains(auto, "crowd-users") {
			t.Fatalf("the auto-join groups are %v, %v", auto, err)
		}
		slices.Sort(auto)
		if _, err := w.rt.Store.Users().Get(t.Context(), "alice"); err == nil {
			t.Fatal("alice is stored before her first sign-in")
		}
		tap := tapEvents(t, w.rt)

		w.call(http.MethodGet, crowdFile, w.crowdUser("alice"), "", http.StatusOK)
		got := tap.groups(auto...)
		slices.SortFunc(got, func(x, y api.GroupChangedEvent) int { return strings.Compare(x.Group, y.Group) })
		want := make([]api.GroupChangedEvent, len(auto))
		for i, g := range auto {
			want[i] = changed(g, api.GroupChangeMembers, []string{"alice"}, nil)
		}
		wantChanges(t, "a first sign-in", got, want...)
		for _, g := range auto {
			if !slices.Contains(w.user("alice").Groups, g) {
				t.Fatalf("alice is not in the auto-join group %s", g)
			}
		}
	})
}

// TestAccGroupChangedFromLDAPSync runs against a real OpenLDAP directory:
// an LDAP group import stages the group's creation, a first LDAP login the
// membership it publishes, and a synchronisation after the directory drops
// the member its removal. The synchronisation writes the group store
// without the identity service.
func TestAccGroupChangedFromLDAPSync(t *testing.T) {
	ep := containertest.OpenLDAP(t)
	accesstest.SeedDirectory(t, ep)
	accesstest.SeedDirectoryGroups(t, ep)
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			ldapGroupEvents(t, ep, backend)
			// The next backend starts from the directory as seeded.
			accesstest.SetGroupMembers(t, ep, accesstest.Developers, accesstest.Developers.Members...)
		})
	}
}

func ldapGroupEvents(t *testing.T, ep containertest.LDAPEndpoint, backend string) {
	opts := harness.AppOptions()
	opts.LDAPRootCAs = ep.CA
	rt := harness.OpenApp(t, ldapWorldConfig(t, backend), opts)
	t.Cleanup(func() { _ = rt.Close(context.Background()) })
	h := ldapRouter(rt)
	admin := basic("admin", "pw")
	ldapCall(t, h, http.MethodPut, internalSwitch, admin, `{"enabled":true}`, http.StatusOK)
	ldapCall(t, h, http.MethodPost, "/access/api/v1/ldap/settings", admin,
		ldapBody(ep, "corp", ep.TLSURL(ep.BaseDN), nil), http.StatusCreated)
	ldapCall(t, h, http.MethodPost, ldapGroups+"/", admin, staticGroups, http.StatusCreated)
	all := searchGroups(t, h, admin, "", staticGroups)
	if all["Developers"].DN == "" {
		t.Fatalf("the directory search found %+v", all)
	}
	const group = "developers"
	tap := tapEvents(t, rt)

	ldapCall(t, h, http.MethodPost, ldapGroups+"/import", admin, `{"ldap_group_settings":`+staticGroups+
		`,"import_groups":[{"group_name":"Developers","group_dn":"`+all["Developers"].DN+
		`","description":"the developers","required_update":"DOES_NOT_EXIST"}]}`, http.StatusNoContent)
	stored, err := rt.Store.Groups().Get(t.Context(), group)
	if err != nil {
		t.Fatal(err)
	}
	wantChanges(t, "an LDAP group import", tap.groups(group), changed(group, api.GroupChangeCreated, stored.Members, nil))

	// Alice's first login publishes her directory membership.
	seedGroupAccess(t, rt)
	ldapCall(t, h, http.MethodPut, "/artifactory/libs-local/team.txt", admin, "team only", http.StatusCreated)
	alice := basic("alice", accesstest.Alice.Password)
	ldapCall(t, h, http.MethodGet, "/artifactory/libs-local/team.txt", alice, "", http.StatusOK)
	wantChanges(t, "a first LDAP login", tap.groups(group), changed(group, api.GroupChangeMembers, []string{"alice"}, nil))

	// Alice leaves the group in the directory, and the synchronisation
	// drops her.
	accesstest.SetGroupMembers(t, ep, accesstest.Developers, accesstest.Bob)
	ldapCall(t, h, http.MethodPost, ldapGroups+"/corp-groups/refresh?operation=UPDATE&username=alice", admin, "", http.StatusOK)
	wantChanges(t, "a synchronisation that drops a member", tap.groups(group), changed(group, api.GroupChangeMembers, nil, []string{"alice"}))
	ldapCall(t, h, http.MethodGet, "/artifactory/libs-local/team.txt", alice, "", http.StatusForbidden)
}

// TestAccGroupChangedOnUserDelete: deleting a user stages user.deleted and
// one group.changed for each group the user was in, in one transaction
// (P22 ruling R24; research 45, SR-54).
func TestAccGroupChangedOnUserDelete(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		const user, one, two = "ge-leaver", "ge-leaver-one", "ge-leaver-two"
		w.newUsers(t, user)
		w.newGroup(t, one, "", user)
		w.newGroup(t, two, "", user)
		held := w.stored(t, user).Groups
		if !slices.Contains(held, one) || !slices.Contains(held, two) {
			t.Fatalf("the user's groups are %v", held)
		}
		tap := tapEvents(t, w.rt)

		ldapCall(t, w.h, http.MethodDelete, "/access/api/v2/users/"+user, w.admin, "", http.StatusNoContent)
		events := tap.fresh()
		var deleted int
		for _, ev := range events {
			switch ev.Topic {
			case api.UserDeleted:
				if ev.Key != user {
					t.Fatalf("user.deleted for %q", ev.Key)
				}
				deleted++
			case api.UserDeactivated, api.UserReactivated:
				t.Fatalf("a deletion staged %s", ev.Topic)
			}
		}
		if deleted != 1 {
			t.Fatalf("the deletion staged %d user.deleted, want 1", deleted)
		}
		got := groupChanges(t, events)
		slices.SortFunc(got, func(x, y api.GroupChangedEvent) int { return strings.Compare(x.Group, y.Group) })
		slices.Sort(held)
		want := make([]api.GroupChangedEvent, len(held))
		for i, g := range held {
			want[i] = changed(g, api.GroupChangeMembers, nil, []string{user})
		}
		wantChanges(t, "deleting a user in "+one+" and "+two, got, want...)
		byAdmin(t, "deleting a user", got)
		w.absent(t, user)
	})
}

// TestAccGroupChangedNotOnFreshStart: a newly started runtime, before any
// request, holds no group.changed and no user lifecycle event, though the
// seed created the group readers and two users (P22 ruling R25). The first
// consumer of a stream nothing has pruned reads it from its first event.
func TestAccGroupChangedNotOnFreshStart(t *testing.T) {
	forBackends(t, func(t *testing.T, backend string) {
		rt := harness.OpenApp(t, ldapWorldConfig(t, backend), harness.AppOptions())
		t.Cleanup(func() { _ = rt.Close(context.Background()) })
		ctx := t.Context()
		origin, err := instance.EnsureID(ctx, rt.Store)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rt.Store.Events().RegisterConsumer(ctx, origin, groupEventsConsumer); err != nil {
			t.Fatal(err)
		}
		events, _, err := rt.Store.Events().Next(ctx, origin, groupEventsConsumer, kernel.MaxLimit)
		if err != nil {
			t.Fatal(err)
		}
		for _, ev := range events {
			switch ev.Topic {
			case api.GroupChanged, api.UserDeactivated, api.UserReactivated, api.UserDeleted:
				t.Errorf("a fresh start holds %s for %q: %s", ev.Topic, ev.Key, ev.Payload)
			}
		}
		if g, err := rt.Store.Groups().Get(ctx, "readers"); err != nil || !g.AutoJoin {
			t.Fatalf("readers = %+v, %v", g, err)
		}
		// The control: the same read sees the first group write after the
		// start, so the silence above is the seed's.
		if err := rt.Store.Groups().Create(ctx, accesstest.Group{Name: "after-the-start"}); err != nil {
			t.Fatal(err)
		}
		events, _, err = rt.Store.Events().Next(ctx, origin, groupEventsConsumer, kernel.MaxLimit)
		if err != nil {
			t.Fatal(err)
		}
		wantChanges(t, "the first group write after the start", groupChanges(t, events, "after-the-start"),
			changed("after-the-start", api.GroupChangeCreated, nil, nil))
	})
}
