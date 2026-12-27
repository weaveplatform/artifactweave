package authn

import (
	"context"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

// TestUnitSeedStagesNoLifecycleEvent: seeding a new installation reports no
// lifecycle change and stages no event, though it creates the group readers
// and two users (P22 ruling R25; research 45, SR-51).
func TestUnitSeedStagesNoLifecycleEvent(t *testing.T) {
	ctx := t.Context()
	db := inmem.New()
	hash, err := HashPassword("seed-fixture")
	if err != nil {
		t.Fatal(err)
	}
	// The collector is bound inside the transaction, where the stores read
	// it: one bound outside would be shadowed by the stager's own and stay
	// empty whatever the seed did.
	seen := &port.LifecycleChanges{}
	if err := db.Tx(ctx, func(ctx context.Context) error {
		return seed(port.WithLifecycleChanges(ctx, seen), db, newSeedRepositories(), hash, seedTime)
	}); err != nil {
		t.Fatal(err)
	}
	if g, u := seen.Groups(), seen.Users(); len(g)+len(u) != 0 {
		t.Fatalf("the seed reported the groups %+v and the users %+v", g, u)
	}
	if g, err := db.Groups().Get(ctx, ReadersGroup); err != nil || !g.AutoJoin {
		t.Fatalf("readers = %+v, %v", g, err)
	}
	// The control: the same collector hears the next group write, so the
	// silence above is the seed's.
	if err := db.Tx(ctx, func(ctx context.Context) error {
		return db.Groups().Create(port.WithLifecycleChanges(ctx, seen), model.Group{Name: "after-the-seed"})
	}); err != nil {
		t.Fatal(err)
	}
	if g := seen.Groups(); len(g) != 1 || g[0].Group != "after-the-seed" || g[0].Change != port.GroupCreated {
		t.Fatalf("a group created after the seed reported %+v", g)
	}

	// And through the entry point, on a store whose root transactions carry
	// the stager: the outbox holds nothing.
	fresh := inmem.New()
	origin, err := instance.EnsureID(ctx, fresh)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fresh.Events().RegisterConsumer(ctx, origin, "seed-proof"); err != nil {
		t.Fatal(err)
	}
	if seeded, err := SeedHashed(ctx, fresh, newSeedRepositories(), hash, seedTime); !seeded || err != nil {
		t.Fatalf("SeedHashed = %v, %v", seeded, err)
	}
	events, _, err := fresh.Events().Next(ctx, origin, "seed-proof", 100)
	if err != nil || len(events) != 0 {
		t.Fatalf("the seed staged %+v, %v", events, err)
	}
}
