package peers_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/test/peers"
)

func TestAccAccessFederationSCIMLifecycleSQLite(t *testing.T) {
	t.Parallel()
	testAccessFederationSCIMLifecycle(t, peers.SQLite)
}

func TestAccAccessFederationSCIMLifecyclePostgres(t *testing.T) {
	t.Parallel()
	testAccessFederationSCIMLifecycle(t, peers.Postgres)
}

const (
	scimUsersPath  = "/access/api/v1/scim/v2/Users"
	scimGroupsPath = "/access/api/v1/scim/v2/Groups"
	scimPatchOp    = `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","path":"active","value":%t}]}`
)

// userTopics are the three user lifecycle topics.
var userTopics = []string{accessapi.UserDeactivated, accessapi.UserReactivated, accessapi.UserDeleted}

// scimLifecycle is a source, A, whose users and tokens federate to B.
type scimLifecycle struct {
	*accessWorld
	bid string
	// ownHead is B's access stream head once B's own writes of a subtest
	// are made; what B then applies must not move it.
	ownHead int64
}

// scim sends a SCIM request to in as its administrator and requires status.
func (w *scimLifecycle) scim(in *peers.Instance, method, path, body string, status int) {
	w.t.Helper()
	header := http.Header{}
	if body != "" {
		header.Set("Content-Type", "application/scim+json")
	}
	got, _, data := in.DoHeader(w.t, method, path, body, header)
	if got != status {
		w.t.Fatalf("SCIM %s %s on %s: %d %s, want %d", method, path, in.Name, got, data, status)
	}
}

// create creates name through SCIM on A.
func (w *scimLifecycle) create(name string) {
	w.t.Helper()
	w.scim(w.a, http.MethodPost, scimUsersPath, `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"userName":"`+name+
		`","externalId":"Ext-`+name+`","emails":[{"value":"`+name+`@scim.example","type":"work","primary":true}]}`, http.StatusCreated)
}

// provision creates name through SCIM on A and waits for it on B, which
// takes the identifier the SCIM client gave the user.
func (w *scimLifecycle) provision(name string) {
	w.t.Helper()
	w.create(name)
	w.await(w.b, "/access/api/v2/users/"+name, http.StatusOK)
	if u, _ := w.b.User(w.t, name); u.ExternalID != "Ext-"+name {
		w.t.Fatalf("B stores %s with the externalId %q", name, u.ExternalID)
	}
}

// setActive sends SCIM's active to A for name.
func (w *scimLifecycle) setActive(name string, active bool) {
	w.t.Helper()
	w.scim(w.a, http.MethodPatch, scimUsersPath+"/"+name, fmt.Sprintf(scimPatchOp, active), http.StatusOK)
}

// awaitStatus waits until B stores name with status.
func (w *scimLifecycle) awaitStatus(name string, status string) {
	w.t.Helper()
	eventually(w.t, w.b, name+" "+status, func() (bool, string) {
		u, ok := w.b.User(w.t, name)
		return ok && string(u.Status) == status, string(u.Status)
	})
}

// events are in's user lifecycle events for name, as "topic from origin".
func (w *scimLifecycle) events(in *peers.Instance, name string) []string {
	w.t.Helper()
	var out []string
	for _, e := range in.AccessEvents(w.t, userTopics...) {
		var facts accessapi.UserLifecycleEvent
		if err := json.Unmarshal(e.Payload, &facts); err != nil {
			w.t.Fatalf("%s's %s payload: %v", in.Name, e.Topic, err)
		}
		if e.Key != name {
			continue
		}
		if facts.User != name || facts.Version != 1 || facts.Outcome != "committed" {
			w.t.Fatalf("%s's %s for %s holds the facts %+v", in.Name, e.Topic, name, facts)
		}
		out = append(out, e.Topic+" from "+facts.AppliedFrom)
	}
	return out
}

// awaitEvents waits until in's events for name are exactly want.
func (w *scimLifecycle) awaitEvents(in *peers.Instance, name string, want ...string) {
	w.t.Helper()
	eventually(w.t, in, fmt.Sprintf("the events %q for %s", want, name), func() (bool, string) {
		got := w.events(in, name)
		return strings.Join(got, "|") == strings.Join(want, "|"), fmt.Sprintf("%q", got)
	})
}

// setGroup creates group through SCIM on A when create is set, and
// otherwise replaces it; either way its members become exactly members.
func (w *scimLifecycle) setGroup(group string, create bool, members ...string) {
	w.t.Helper()
	list := make([]string, len(members))
	for i, m := range members {
		list[i] = fmt.Sprintf(`{"value":%q,"display":%q}`, m, m)
	}
	body := fmt.Sprintf(`{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group"],"displayName":%q,"members":[%s]}`,
		group, strings.Join(list, ","))
	if create {
		w.scim(w.a, http.MethodPost, scimGroupsPath, body, http.StatusCreated)
		return
	}
	w.scim(w.a, http.MethodPut, scimGroupsPath+"/"+group, body, http.StatusOK)
}

// groupEvents are in's group.changed events for group, as
// "change +added -removed from origin".
func (w *scimLifecycle) groupEvents(in *peers.Instance, group string) []string {
	w.t.Helper()
	var out []string
	for _, e := range in.AccessEvents(w.t, accessapi.GroupChanged) {
		var facts accessapi.GroupChangedEvent
		if err := json.Unmarshal(e.Payload, &facts); err != nil {
			w.t.Fatalf("%s's %s payload: %v", in.Name, e.Topic, err)
		}
		if e.Key != group {
			continue
		}
		if facts.Group != group || facts.Version != 1 || facts.Outcome != "committed" || facts.Truncated ||
			facts.AddedCount != len(facts.Added) || facts.RemovedCount != len(facts.Removed) {
			w.t.Fatalf("%s's %s for %s holds the facts %+v", in.Name, e.Topic, group, facts)
		}
		out = append(out, fmt.Sprintf("%s +%v -%v from %s", facts.Change, facts.Added, facts.Removed, facts.AppliedFrom))
	}
	return out
}

// minted is a token B issued for a user, and proof that it works there.
func (w *scimLifecycle) mint(name string) issued {
	w.t.Helper()
	id, value := w.b.MintFor(w.t, name)
	tok := issued{ID: id, Value: value}
	if got := bearer(w.t, w.b, tok); got != http.StatusOK {
		w.t.Fatalf("B's token for %s answers %d on B before the change", name, got)
	}
	w.ownHead = w.b.AccessStreamHead(w.t)
	return tok
}

// refused requires that tok answers 401 on B and that B holds no record of
// it: a refusal alone could be the disabled user's, with the token kept to
// work again later.
func (w *scimLifecycle) refused(what string, tok issued) {
	w.t.Helper()
	if got := bearer(w.t, w.b, tok); got != http.StatusUnauthorized {
		w.t.Fatalf("%s: B's token answers %d on B, want 401", what, got)
	}
	if _, ok := w.b.Token(w.t, tok.ID); ok {
		w.t.Fatalf("%s: B still holds the token's record", what)
	}
}

// quiet requires that B's access stream head is where B's own writes left
// it: nothing B applied was published again.
func (w *scimLifecycle) quiet(what string) {
	w.t.Helper()
	if head := w.b.AccessStreamHead(w.t); head != w.ownHead {
		w.t.Fatalf("%s: B's access stream head moved from %d to %d", what, w.ownHead, head)
	}
}

// testAccessFederationSCIMLifecycle runs a SCIM deactivation and deletion
// on A through Access Federation to B (research 45, "Events and
// federation"): B's own tokens for the user go with the change it applies
// (P22 owner decision 48), B stages its own event naming A, a conflicting
// user on B is held and kept, and nothing B applied is published again.
// A SCIM membership change reaches B too: the group's grant holds for the
// member's next request there and stops with the removal, the token still
// authenticating, and B stages group.changed naming A.
// The subtests share the cluster and run in order; no-echo reads what the
// others left and proves nothing alone.
func testAccessFederationSCIMLifecycle(t *testing.T, driver peers.Driver) {
	c := peers.Start(t, peers.Options{Instances: 2, Driver: driver, PeerProbeInterval: convergeProbeInterval})
	w := &scimLifecycle{accessWorld: &accessWorld{t: t, c: c, a: c.Instances[0], b: c.Instances[1]}}
	w.aid, w.bid = w.a.Identity(t).InstanceID, w.b.Identity(t).InstanceID
	pw := &pairingWorld{t: t, a: w.a, b: w.b}
	pw.expect(w.b, http.MethodPut, stPairing+"access-federation", tokenBody(pw.token(w.a, stAccess+"access-federation")),
		http.StatusOK, `{"message":"Trust with service access-federation was established successfully"}`)
	if _, err := w.a.AccessFederation(t).Register(t.Context(), model.AccessFederationTarget{
		Name: "b", PeerInstanceID: w.bid, Active: true, Entities: model.FederatedEntities(),
	}); err != nil {
		t.Fatalf("register b: %v", err)
	}
	// B appends a change to its own access stream only while a target of
	// its own selects the entity type, so without one its head could never
	// move and no-echo would prove nothing. This target selects every type
	// and is inactive, so B appends what it publishes and sends none of it.
	if _, err := w.b.AccessFederation(t).Register(t.Context(), model.AccessFederationTarget{
		Name: "a", PeerInstanceID: w.aid, Active: false, Entities: model.FederatedEntities(),
	}); err != nil {
		t.Fatalf("register a on B: %v", err)
	}

	t.Run("deactivate", func(t *testing.T) {
		w.t = t
		const u = "scim-deactivated"
		w.provision(u)
		tok := w.mint(u)
		w.setActive(u, false)
		w.awaitStatus(u, "disabled")
		w.refused("after the deactivation", tok)
		w.awaitEvents(w.b, u, accessapi.UserDeactivated+" from "+w.aid)

		w.setActive(u, true)
		w.awaitStatus(u, "enabled")
		// Nothing was kept aside: the reactivation restores no token
		// (P22 ruling R5).
		w.refused("after the reactivation", tok)
		w.awaitEvents(w.b, u, accessapi.UserDeactivated+" from "+w.aid, accessapi.UserReactivated+" from "+w.aid)
		w.quiet("a deactivation and a reactivation applied")
	})

	t.Run("delete", func(t *testing.T) {
		w.t = t
		const u = "scim-deleted"
		w.provision(u)
		tok := w.mint(u)
		w.scim(w.a, http.MethodDelete, scimUsersPath+"/"+u, "", http.StatusNoContent)
		w.await(w.b, "/access/api/v2/users/"+u, http.StatusNotFound)
		w.refused("after the deletion", tok)
		w.awaitEvents(w.b, u, accessapi.UserDeleted+" from "+w.aid)
		w.quiet("a deletion applied")
	})

	// Not SCIM's: before this change a peer kept its own tokens for a user
	// the source deleted through any API, and they acted for the next user
	// of that name.
	t.Run("access-api-delete", func(t *testing.T) {
		w.t = t
		const u = "api-recreated"
		create := func(email string) {
			w.must(w.a, http.MethodPost, "/access/api/v2/users",
				`{"username":"`+u+`","email":"`+email+`","password":"Recreated-pass-1"}`, http.StatusCreated)
		}
		create("first@example.com")
		w.await(w.b, "/access/api/v2/users/"+u, http.StatusOK)
		tok := w.mint(u)
		w.must(w.a, http.MethodDelete, "/access/api/v2/users/"+u, "", http.StatusNoContent)
		create("second@example.com")
		eventually(t, w.b, "the user created again", func() (bool, string) {
			u, ok := w.b.User(t, u)
			return ok && u.Email == "second@example.com", u.Email
		})
		w.refused("for the new user of the old name", tok)
		w.awaitEvents(w.b, u, accessapi.UserDeleted+" from "+w.aid)
		w.quiet("a deletion and a creation applied")
	})

	t.Run("conflict", func(t *testing.T) {
		w.t = t
		const v = "both-have"
		w.must(w.b, http.MethodPost, "/access/api/v2/users",
			`{"username":"`+v+`","email":"own@b.example","password":"Both-have-pass-1"}`, http.StatusCreated)
		w.ownHead = w.b.AccessStreamHead(t)
		w.create(v)
		eventually(t, w.b, "the conflict held", func() (bool, string) {
			for _, h := range w.b.HeldIdentityChanges(t, w.aid) {
				if h.Entity == "users" && h.Key == v && h.Reason == model.HoldConflict {
					return true, ""
				}
			}
			return false, "none held"
		})
		// A's later changes to its own user of that name stay held too:
		// B's user is not disabled and not deleted by them.
		w.setActive(v, false)
		w.provision("after-the-conflict")
		if u, ok := w.b.User(t, v); !ok || u.Email != "own@b.example" || string(u.Status) != "enabled" {
			t.Fatalf("B's own user after A's changes = %+v, %v", u, ok)
		}
		if got := w.events(w.b, v); len(got) != 0 {
			t.Fatalf("B staged %q for a user it kept", got)
		}
		w.quiet("a conflict held")
	})

	// A membership change is the user's change on the stream, and B's
	// group.changed comes from what B's own store reports when it applies
	// it (research 45, SR-50; P22 owner decision 51).
	t.Run("membership", func(t *testing.T) {
		w.t = t
		const u, g, file = "scim-member", "scim-team", "/artifactory/team-libs/only-the-team.txt"
		w.provision(u)
		w.setGroup(g, true)
		w.await(w.b, "/access/api/v2/groups/"+g, http.StatusOK)

		// On B: a repository only the group may read. B's seeded Anything
		// permission gives the auto-join readers group, which every
		// provisioned user is in, read on every repository, so it goes.
		w.must(w.b, http.MethodPut, "/artifactory/api/repositories/team-libs", `{"rclass":"local","packageType":"generic"}`, http.StatusOK)
		w.must(w.b, http.MethodPut, file, "for the team", http.StatusCreated)
		w.must(w.b, http.MethodDelete, permissionsV2+"Anything", "", http.StatusOK)
		w.must(w.b, http.MethodPost, permissionsV2+"team-read",
			`{"name":"team-read","repo":{"repositories":["team-libs"],"actions":{"groups":{"`+g+`":["read"]}}}}`, http.StatusCreated)
		tok := w.mint(u)
		read := func() int {
			status, _, _ := w.b.DoHeader(t, http.MethodGet, file, "", http.Header{"Authorization": {"Bearer " + tok.Value}})
			return status
		}
		never := read()
		if never == http.StatusOK || never == http.StatusUnauthorized {
			t.Fatalf("outside the group the token reads %d on B", never)
		}

		w.setGroup(g, false, u)
		eventually(t, w.b, "the member's read", func() (bool, string) {
			got := read()
			return got == http.StatusOK, http.StatusText(got)
		})
		w.setGroup(g, false)
		eventually(t, w.b, "the removed member's refusal", func() (bool, string) {
			got := read()
			return got == never, http.StatusText(got)
		})
		// The token is refused the group's grant and nothing else: no
		// membership change deletes a token (P22 owner decision 45).
		if got := bearer(t, w.b, tok); got != http.StatusOK {
			t.Fatalf("after the removal B's token answers %d on B, want it to authenticate", got)
		}
		if _, ok := w.b.Token(t, tok.ID); !ok {
			t.Fatal("after the removal B no longer holds the token's record")
		}

		from := " from " + w.aid
		eventually(t, w.b, "the group's events", func() (bool, string) {
			got := strings.Join(w.groupEvents(w.b, g), "|")
			want := strings.Join([]string{
				accessapi.GroupChangeCreated + " +[] -[]" + from,
				accessapi.GroupChangeMembers + " +[" + u + "] -[]" + from,
				accessapi.GroupChangeMembers + " +[] -[" + u + "]" + from,
			}, "|")
			return got == want, got
		})
		// A gained nothing from what B applied: its events for the group
		// are its own three, and it holds no change from B.
		if got := w.groupEvents(w.a, g); len(got) != 3 {
			t.Errorf("A's events for %s = %q, want the three its own writes staged", g, got)
		}
		if held := w.a.HeldIdentityChanges(t, w.bid); len(held) != 0 {
			t.Errorf("A holds %d changes from B, which sends it none", len(held))
		}
		w.quiet("a membership added and removed")
	})

	t.Run("no-echo", func(t *testing.T) {
		w.t = t
		// A holds the events of its own writes and no other: B sent
		// nothing back, and nothing A staged names another instance.
		want := map[string][]string{
			"scim-deactivated": {accessapi.UserDeactivated + " from ", accessapi.UserReactivated + " from "},
			"scim-deleted":     {accessapi.UserDeleted + " from "},
			"api-recreated":    {accessapi.UserDeleted + " from "},
			"both-have":        {accessapi.UserDeactivated + " from "},
		}
		all := w.a.AccessEvents(t, userTopics...)
		total := 0
		for name, events := range want {
			if got := w.events(w.a, name); strings.Join(got, "|") != strings.Join(events, "|") {
				t.Errorf("A's events for %s = %q, want %q", name, got, events)
			}
			total += len(events)
		}
		if len(all) != total {
			t.Errorf("A holds %d user events, want the %d its own writes staged", len(all), total)
		}
		// Every group.changed A holds is of a write made on A.
		groups := w.a.AccessEvents(t, accessapi.GroupChanged)
		for _, e := range groups {
			var facts accessapi.GroupChangedEvent
			if err := json.Unmarshal(e.Payload, &facts); err != nil {
				t.Fatalf("A's %s payload: %v", e.Topic, err)
			}
			if facts.AppliedFrom != "" {
				t.Errorf("A's group.changed for %s names the source %q", e.Key, facts.AppliedFrom)
			}
		}
		if len(w.groupEvents(w.a, "scim-team")) == 0 {
			t.Error("A holds no group.changed for scim-team: the check above read nothing of the membership subtest")
		}
		if held := w.a.HeldIdentityChanges(t, w.bid); len(held) != 0 {
			t.Errorf("A holds %d changes from B, which sends it none", len(held))
		}
		w.quiet("everything B applied")
		if w.ownHead == 0 {
			t.Error("B's access stream never moved: its head proves no absence of an echo")
		}
	})
}
