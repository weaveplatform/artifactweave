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
	scimUsersPath = "/access/api/v1/scim/v2/Users"
	scimPatchOp   = `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","path":"active","value":%t}]}`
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
		`","emails":[{"value":"`+name+`@scim.example","type":"work","primary":true}]}`, http.StatusCreated)
}

// provision creates name through SCIM on A and waits for it on B.
func (w *scimLifecycle) provision(name string) {
	w.t.Helper()
	w.create(name)
	w.await(w.b, "/access/api/v2/users/"+name, http.StatusOK)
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
		if held := w.a.HeldIdentityChanges(t, w.bid); len(held) != 0 {
			t.Errorf("A holds %d changes from B, which sends it none", len(held))
		}
		w.quiet("everything B applied")
		if w.ownHead == 0 {
			t.Error("B's access stream never moved: its head proves no absence of an echo")
		}
	})
}
