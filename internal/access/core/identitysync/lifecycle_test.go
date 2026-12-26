package identitysync_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/identitysync"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// theirUser is the source's change that upserts name with status.
func theirUser(name string, status model.UserStatus) api.IdentityApply {
	return api.IdentityApply{Origin: peer, Change: api.IdentityChange{
		Entity: api.IdentityUsers, Key: name, Operation: api.IdentityUpsert,
		Payload: api.IdentityPayload{User: &api.FederatedUser{
			Name: name, Email: name + "@example.com", Status: string(status), Realm: model.RealmInternal,
		}},
	}}
}

// theirDelete is the source's change that deletes name.
func theirDelete(name string) api.IdentityApply {
	return api.IdentityApply{Origin: peer, Change: api.IdentityChange{
		Entity: api.IdentityUsers, Key: name, Operation: api.IdentityDelete,
	}}
}

// TestUnitApplyReportsAppliedFrom: the applier names the sender on the
// context its store writes carry, so a collector bound by an outer
// transaction, as the stager's is, holds the source's origin.
func TestUnitApplyReportsAppliedFrom(t *testing.T) {
	ctx := context.Background()
	dst := inmem.New()
	target := identitysync.Applier{Store: dst}
	must(t, target.Apply(ctx, theirUser("bob", model.UserEnabled)))
	must(t, target.Apply(ctx, theirUser("carol", model.UserEnabled)))
	must(t, target.Apply(ctx, theirUser("dora", model.UserEnabled)))

	reported := func(write func(context.Context) error) []port.UserLifecycle {
		t.Helper()
		c := &port.LifecycleChanges{}
		must(t, dst.Tx(ctx, func(ctx context.Context) error { return write(port.WithLifecycleChanges(ctx, c)) }))
		return c.Users()
	}
	got := reported(func(ctx context.Context) error {
		if err := target.Apply(ctx, theirUser("bob", model.UserDisabled)); err != nil {
			return err //nolint:wrapcheck // test
		}
		return target.Apply(ctx, theirDelete("carol")) //nolint:wrapcheck // test
	})
	want := []port.UserLifecycle{
		{User: "bob", From: model.UserEnabled, To: model.UserDisabled, AppliedFrom: peer},
		{User: "carol", Deleted: true, AppliedFrom: peer},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("Apply reported %+v, want %+v", got, want)
	}
	// A reconcile names the origin it reconciles.
	got = reported(func(ctx context.Context) error {
		_, err := target.Reconcile(ctx, api.IdentityReconcile{Origin: peer, Entity: api.IdentityUsers, Keep: []string{"bob"}})
		return err //nolint:wrapcheck // test
	})
	if want := []port.UserLifecycle{{User: "dora", Deleted: true, AppliedFrom: peer}}; !slices.Equal(got, want) {
		t.Fatalf("Reconcile reported %+v, want %+v", got, want)
	}
	// The origin is the sender's, not the stored owner's: an override by
	// another peer reports that peer.
	const other = "jfrt@peer-b"
	theirs := theirUser("bob", model.UserEnabled)
	theirs.Origin, theirs.Override = other, true
	got = reported(func(ctx context.Context) error { return target.Apply(ctx, theirs) })
	if want := []port.UserLifecycle{{User: "bob", From: model.UserDisabled, To: model.UserEnabled, AppliedFrom: other}}; !slices.Equal(got, want) {
		t.Fatalf("an override reported %+v, want %+v", got, want)
	}
}

// tokensOf lists the ids of the tokens whose subject names user.
func tokensOf(t *testing.T, db *inmem.Store, user string) []string {
	t.Helper()
	list, _, err := db.Tokens().List(context.Background(), port.TokenFilter{}, kernel.Page{})
	must(t, err)
	var ids []string
	for _, tok := range list {
		if sub, err := model.ParseSubject(tok.Subject); err == nil && model.SameUsername(sub.Name, user) {
			ids = append(ids, tok.ID)
		}
	}
	return ids
}

// peerWithTokens is a source holding bob with one token, copied to a target
// that then issues bob a token of its own, one for another spelling of the
// name, and carol one that must survive.
func peerWithTokens(t *testing.T) (src, dst *inmem.Store, source, target identitysync.Applier) {
	t.Helper()
	ctx := context.Background()
	src, _ = newStore(t)
	dst, _ = newStore(t)
	source, target = identitysync.Applier{Store: src}, identitysync.Applier{Store: dst}
	for _, name := range []string{"bob", "carol"} {
		must(t, src.Users().Create(ctx, model.User{Name: name, Status: model.UserEnabled, Created: clock}))
	}
	theirs, err := token.New(ctx, src, token.Options{Now: func() time.Time { return clock }, KeyBits: 1024})
	must(t, err)
	_, err = theirs.Issue(ctx, token.Request{Username: "bob", ByAdmin: true})
	must(t, err)
	copyAll(t, source, target, false)
	ours, err := token.New(ctx, dst, token.Options{Now: func() time.Time { return clock }, KeyBits: 1024})
	must(t, err)
	for _, name := range []string{"bob", "BOB", "carol"} {
		_, err = ours.Issue(ctx, token.Request{Username: name, ByAdmin: true})
		must(t, err)
	}
	if got := tokensOf(t, dst, "bob"); len(got) != 3 {
		t.Fatalf("the target holds %d tokens of bob before the change, want 3", len(got))
	}
	return src, dst, source, target
}

// TestUnitApplyDisableRevokesLocalTokens: a peer told that a user is
// disabled deletes the tokens it holds for that user, its own included
// (P22 owner decision 48), on the transition only.
func TestUnitApplyDisableRevokesLocalTokens(t *testing.T) {
	ctx := context.Background()
	_, dst, _, target := peerWithTokens(t)
	must(t, target.Apply(ctx, theirUser("bob", model.UserDisabled)))
	if got := tokensOf(t, dst, "bob"); len(got) != 0 {
		t.Fatalf("a disabled user keeps the tokens %q on the peer", got)
	}
	if got := tokensOf(t, dst, "carol"); len(got) != 1 {
		t.Fatalf("another user's tokens = %q, want one", got)
	}
	// A token an administrator mints for the disabled user afterwards is
	// the administrator's decision: a later change that keeps the user
	// disabled leaves it, and so does the reactivation.
	ours, err := token.New(ctx, dst, token.Options{Now: func() time.Time { return clock }, KeyBits: 1024})
	must(t, err)
	_, err = ours.Issue(ctx, token.Request{Username: "bob", ByAdmin: true})
	must(t, err)
	again := theirUser("bob", model.UserDisabled)
	again.Change.Payload.User.Email = "bob@new.example.com"
	must(t, target.Apply(ctx, again))
	must(t, target.Apply(ctx, theirUser("bob", model.UserEnabled)))
	if got := tokensOf(t, dst, "bob"); len(got) != 1 {
		t.Fatalf("tokens of bob after a repeat and a reactivation = %q, want the one minted since", got)
	}
}

// TestUnitApplyDeleteRevokesLocalTokens: a delete followed by a create of
// the same name leaves the new user none of the old one's tokens, issued
// here or by the source.
func TestUnitApplyDeleteRevokesLocalTokens(t *testing.T) {
	ctx := context.Background()
	_, dst, _, target := peerWithTokens(t)
	must(t, target.Apply(ctx, theirDelete("bob")))
	must(t, target.Apply(ctx, theirUser("bob", model.UserEnabled)))
	if _, err := dst.Users().Get(ctx, "bob"); err != nil {
		t.Fatalf("the user created again: %v", err)
	}
	if got := tokensOf(t, dst, "bob"); len(got) != 0 {
		t.Fatalf("the new user inherits the tokens %q", got)
	}
	if got := tokensOf(t, dst, "carol"); len(got) != 1 {
		t.Fatalf("another user's tokens = %q, want one", got)
	}
	// A reconcile that drops a user drops the tokens too.
	_, err := target.Reconcile(ctx, api.IdentityReconcile{Origin: peer, Entity: api.IdentityUsers, Keep: []string{"bob"}})
	must(t, err)
	if got := tokensOf(t, dst, "carol"); len(got) != 0 {
		t.Fatalf("a reconciled-away user keeps the tokens %q", got)
	}
}
