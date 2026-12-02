package token

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
)

// TestUnitBundleKeysLeaveTokenKeys: adding, defaulting, renaming and
// deleting release bundle signing keys (decision 0023) leaves every
// access-token-* and federated-token-* row as it was, and tokens issued
// before and after still verify, on this service and on a fresh one that
// loads the keys again.
func TestUnitBundleKeysLeaveTokenKeys(t *testing.T) {
	ctx := context.Background()
	c := &clock{t: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)}
	src, _ := instanceWorld(t, sourceID, c)
	s, db, _ := world(t)
	s.now = c.now
	if err := s.ImportPeerKeys(ctx, sourceID, shared(t, src)); err != nil {
		t.Fatal(err)
	}
	before, err := db.Keys().SigningKeys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var local, federated int
	for _, k := range before {
		switch {
		case strings.HasPrefix(k.Alias, keyPrefix):
			local++
		case strings.HasPrefix(k.Alias, federatedPrefix):
			federated++
		}
	}
	if local != 1 || federated != 1 || len(before) != 2 {
		t.Fatalf("token key rows %d local, %d federated of %d", local, federated, len(before))
	}
	early := issue(t, s, Request{})
	active := s.keys.active

	bs := db.BundleKeys()
	for _, k := range []model.BundleSigningKey{
		{Alias: "release", PublicKey: "public", Fingerprint: "f1", PrivateKey: "private", IsDefault: true},
		{Alias: before[0].Alias, PublicKey: "public", Fingerprint: "f2"},
	} {
		if err := bs.Create(ctx, k); err != nil {
			t.Fatal(err)
		}
	}
	for _, step := range []error{
		bs.SetDefault(ctx, before[0].Alias),
		bs.Rename(ctx, "release", "release-2"),
		bs.SetDefault(ctx, "release-2"),
		bs.Delete(ctx, before[0].Alias),
	} {
		if step != nil {
			t.Fatal(step)
		}
	}

	after, err := db.Keys().SigningKeys(ctx)
	if err != nil || !reflect.DeepEqual(after, before) {
		t.Fatalf("token key rows changed: %v", err)
	}
	if err := s.reload(ctx); err != nil {
		t.Fatal(err)
	}
	if s.keys.active != active {
		t.Fatalf("active token key %s, was %s", s.keys.active, active)
	}
	late := issue(t, s, Request{})
	fresh := newService(t, db, c)
	for name, svc := range map[string]*Service{"this service": s, "a fresh service": fresh} {
		for _, tok := range []Issued{early, late} {
			if _, err := svc.Verify(ctx, tok.AccessToken); err != nil {
				t.Errorf("%s: a token no longer verifies: %v", name, err)
			}
		}
	}
	if fresh.keys.active != active {
		t.Fatalf("a fresh service signs with %s, not %s", fresh.keys.active, active)
	}
}
