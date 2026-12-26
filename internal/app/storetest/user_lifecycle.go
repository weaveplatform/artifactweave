package storetest

import (
	"encoding/json"
	"testing"

	accapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

// testUserLifecycleStaged checks that the composite installs the lifecycle
// stager on its root transactions (access/core/lifecycle): a store write
// that disables a user, made with no caller transaction, stages one
// user.deactivated. The access contract's LifecycleReports cannot show
// this: it binds a collector of its own, so it passes with no stager at
// all.
func testUserLifecycleStaged(t *testing.T, s Store) {
	ctx := t.Context()
	origin, err := instance.EnsureID(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Events().RegisterConsumer(ctx, origin, "lifecycle-proof"); err != nil {
		t.Fatal(err)
	}
	u := model.User{Name: "alice", Status: model.UserEnabled}
	if err := s.Users().Create(ctx, u); err != nil {
		t.Fatal(err)
	}
	u.Status = model.UserDisabled
	if err := s.Users().Update(ctx, u); err != nil {
		t.Fatal(err)
	}
	events, _, err := s.Events().Next(ctx, origin, "lifecycle-proof", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Topic != accapi.UserDeactivated || events[0].Key != "alice" {
		t.Fatalf("a store write that disables a user staged %+v, want one %s", events, accapi.UserDeactivated)
	}
	var facts accapi.UserLifecycleEvent
	if err := json.Unmarshal(events[0].Payload, &facts); err != nil {
		t.Fatal(err)
	}
	if facts.User != "alice" || facts.Version != 1 || facts.Outcome != "committed" || facts.AppliedFrom != "" || !facts.Actor.System {
		t.Fatalf("facts = %+v", facts)
	}
}
