package token

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

// cloneOf replaces db's identity with a clone's, as the clone command does,
// and returns a service built over it.
func cloneOf(t *testing.T, db *inmem.Store, c *clock) *Service {
	t.Helper()
	ctx := context.Background()
	old, err := db.Instance().Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	next, err := instance.NewClone(old, c.now())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Instance().Update(ctx, next); err != nil {
		t.Fatal(err)
	}
	return newService(t, db, c)
}

// TestUnitPrepareClone: the clone drops every peer's token keys, rotates
// the signing key so its new tokens differ from the original's, keeps the
// tokens issued before the backup verifying, and owns them under both
// issuers.
func TestUnitPrepareClone(t *testing.T) {
	ctx := context.Background()
	c := &clock{t: time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)}
	src, _ := instanceWorld(t, sourceID, c)
	orig, db, _ := world(t)
	orig.now = c.now
	before := issue(t, orig, Request{})
	if err := orig.ImportPeerKeys(ctx, sourceID, shared(t, src)); err != nil {
		t.Fatal(err)
	}
	// A validity setting whose keys are already gone is a peer to forget too.
	if err := db.Settings().Put(ctx, federatedSetting+otherID, map[string]time.Time{}); err != nil {
		t.Fatal(err)
	}
	inherited := orig.keys.active

	clone := cloneOf(t, db, c)
	if got := clone.Subjects("alice"); !slices.Equal(got, []string{clone.Issuer() + "/users/alice", orig.Issuer() + "/users/alice"}) {
		t.Fatalf("clone subjects %q", got)
	}
	if got := orig.Subjects("alice"); !slices.Equal(got, []string{orig.Issuer() + "/users/alice"}) {
		t.Fatalf("original subjects %q", got)
	}
	rotated := 0
	clone.OnRotate(func(context.Context) { rotated++ })
	var r instance.CloneReport
	if err := clone.PrepareClone(ctx, &r); err != nil {
		t.Fatal(err)
	}
	if rotated != 0 {
		t.Fatal("a clone shared its new key with peers it does not have")
	}
	if clone.keys.active == inherited || clone.keys.active == "" {
		t.Fatalf("active key %s after the clone, inherited %s", clone.keys.active, inherited)
	}
	rows, err := db.Keys().SigningKeys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range rows {
		if strings.HasPrefix(k.Alias, federatedPrefix) {
			t.Fatalf("peer key %s kept", k.Alias)
		}
	}
	keys, err := db.Settings().Keys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		if strings.HasPrefix(k, federatedSetting) {
			t.Fatalf("peer key validity %s kept", k)
		}
	}
	if _, err := clone.Verify(ctx, before.AccessToken); err != nil {
		t.Fatalf("a token issued before the backup no longer verifies: %v", err)
	}
	after := issue(t, clone, Request{})
	if !strings.HasPrefix(after.Record.Subject, clone.Issuer()+"/") {
		t.Fatalf("a new token's subject %s", after.Record.Subject)
	}
	if n, ok := r.Counted(instance.CloneDiscarded, "token keys from peers"); !ok || n != 1 {
		t.Fatalf("peer keys counted %d %v", n, ok)
	}
	if n, ok := r.Counted(instance.CloneChanged, "token signing keys rotated"); !ok || n != 1 {
		t.Fatalf("rotation counted %d %v", n, ok)
	}
}

// TestUnitPrepareCloneFails: a store failure stops the clone's part.
func TestUnitPrepareCloneFails(t *testing.T) {
	c := &clock{t: time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)}
	for _, op := range []string{"keys.list", "settings.keys", "settings.delete", "keys.put"} {
		t.Run(op, func(t *testing.T) {
			_, db, _ := world(t)
			if err := db.Settings().Put(context.Background(), federatedSetting+otherID, map[string]time.Time{}); err != nil {
				t.Fatal(err)
			}
			clone := cloneOf(t, db, c)
			clone.st = &faultStore{Store: db, fail: map[string]bool{op: true}}
			var r instance.CloneReport
			if err := clone.PrepareClone(context.Background(), &r); !errors.Is(err, errBoom) {
				t.Fatalf("got %v", err)
			}
		})
	}
}
