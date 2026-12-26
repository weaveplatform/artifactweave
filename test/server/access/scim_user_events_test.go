package access_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

// userEventsConsumer reads the module event stream in the lifecycle event
// tests. Nothing acknowledges past it, so every event stays readable.
const userEventsConsumer = "lifecycle-proof"

// userEvents reads w's user lifecycle events as they are staged.
type userEvents struct {
	t      *testing.T
	w      scimWorldT
	origin string
	read   int
}

// watchUserEvents registers the consumer; events staged before it are not
// read, which is why a test calls it before its first write.
func watchUserEvents(t *testing.T, w scimWorldT) *userEvents {
	t.Helper()
	origin, err := instance.EnsureID(t.Context(), w.rt.Store)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.rt.Store.Events().RegisterConsumer(t.Context(), origin, userEventsConsumer); err != nil {
		t.Fatal(err)
	}
	return &userEvents{t: t, w: w, origin: origin}
}

type userEvent struct {
	Topic, Key string
	Facts      api.UserLifecycleEvent
}

// take returns the events of the three user lifecycle topics staged since
// the last take. Other topics are passed over, not counted: a group write
// stages its own.
func (e *userEvents) take() []userEvent {
	e.t.Helper()
	events, _, err := e.w.rt.Store.Events().Next(e.t.Context(), e.origin, userEventsConsumer, kernel.MaxLimit)
	if err != nil {
		e.t.Fatal(err)
	}
	if len(events) == kernel.MaxLimit {
		e.t.Fatal("the event stream is longer than one read")
	}
	var out []userEvent
	for _, ev := range events[e.read:] {
		switch ev.Topic {
		case api.UserDeactivated, api.UserReactivated, api.UserDeleted:
		default:
			continue
		}
		got := userEvent{Topic: ev.Topic, Key: ev.Key}
		if err := json.Unmarshal(ev.Payload, &got.Facts); err != nil {
			e.t.Fatalf("%s payload: %v", ev.Topic, err)
		}
		out = append(out, got)
	}
	e.read = len(events)
	return out
}

// none requires that what staged no user lifecycle event.
func (e *userEvents) none(what string) {
	e.t.Helper()
	if got := e.take(); len(got) != 0 {
		e.t.Fatalf("%s staged %+v, want nothing", what, got)
	}
}

// one requires that what staged exactly one event, of topic, for user,
// written here by actor.
func (e *userEvents) one(what, topic, user, actor string) {
	e.t.Helper()
	got := e.take()
	if len(got) != 1 || got[0].Topic != topic || got[0].Key != user {
		e.t.Fatalf("%s staged %+v, want one %s for %s", what, got, topic, user)
	}
	f := got[0].Facts
	if f.User != user || f.Version != 1 || f.Outcome != "committed" || f.AppliedFrom != "" || f.Actor.Name != actor {
		e.t.Fatalf("%s staged the facts %+v, want them written here by %s", what, f, actor)
	}
}

// TestAccUserLifecycleEventsFromSCIM: a SCIM deactivation, reactivation and
// deletion each stage one event in the write's transaction, and a repeat
// stages none (research 45, SR-45 and SR-46).
func TestAccUserLifecycleEventsFromSCIM(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		const name, locked = "evt-scim", "evt-locked"
		ev := watchUserEvents(t, w)
		path := scimUsers + "/" + name
		scimOK(t, w.h, http.MethodPost, scimUsers, w.admin, scimUserBody(name, name+"@scim.example"), http.StatusCreated)
		ev.none("a create")

		scimOK(t, w.h, http.MethodPatch, path, w.admin, scimDeactivate, http.StatusOK)
		ev.one("active: false", api.UserDeactivated, name, "admin")
		scimOK(t, w.h, http.MethodPatch, path, w.admin, scimDeactivate, http.StatusOK)
		ev.none("a repeated active: false")
		scimOK(t, w.h, http.MethodPatch, path, w.admin, scimActivate, http.StatusOK)
		ev.one("active: true", api.UserReactivated, name, "admin")
		scimOK(t, w.h, http.MethodPatch, path, w.admin, scimActivate, http.StatusOK)
		ev.none("a repeated active: true")

		// active: true never unlocks (P22 owner decision 50), so it changes
		// nothing on a locked user and stages nothing.
		w.seedUser(t, accesstest.User{Name: locked, Status: accesstest.UserLocked})
		scimOK(t, w.h, http.MethodPatch, scimUsers+"/"+locked, w.admin, scimActivate, http.StatusOK)
		ev.none("active: true on a locked user")
		if got := w.stored(t, locked).Status; got != accesstest.UserLocked {
			t.Fatalf("the locked user is now %q", got)
		}

		scimOK(t, w.h, http.MethodDelete, path, w.admin, "", http.StatusNoContent)
		ev.one("a delete", api.UserDeleted, name, "admin")
		w.absent(t, name)
	})
}

// TestAccUserLifecycleEventsFromAccessAPI: the events come from the store,
// so a deletion through the Access API and through the legacy API stage
// the same event as SCIM's, naming the caller.
func TestAccUserLifecycleEventsFromAccessAPI(t *testing.T) {
	scimBackends(t, func(t *testing.T, w scimWorldT) {
		ev := watchUserEvents(t, w)
		for _, name := range []string{"evt-access", "evt-legacy"} {
			ldapCall(t, w.h, http.MethodPost, "/access/api/v2/users", w.admin,
				`{"username":"`+name+`","email":"`+name+`@example.com","password":"Evt-user-pass-1"}`, http.StatusCreated)
		}
		ev.none("two creates")
		ldapCall(t, w.h, http.MethodDelete, "/access/api/v2/users/evt-access", w.admin, "", http.StatusNoContent)
		ev.one("DELETE /access/api/v2/users/{name}", api.UserDeleted, "evt-access", "admin")
		ldapCall(t, w.h, http.MethodDelete, "/artifactory/api/security/users/evt-legacy", w.admin, "", http.StatusOK)
		ev.one("DELETE /artifactory/api/security/users/{name}", api.UserDeleted, "evt-legacy", "admin")
		w.absent(t, "evt-access")
		w.absent(t, "evt-legacy")
	})
}
