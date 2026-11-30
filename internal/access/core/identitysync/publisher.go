package identitysync

import (
	"context"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
)

// Publisher reports every federable change a root transaction makes to the
// IdentityFeed bound when the transaction began (api.IdentityFeed).
type Publisher struct {
	// Store reads each changed entity's state; it is the store whose root
	// transactions Middleware surrounds.
	Store port.Store
	// Feed returns the feed bound now, or nil.
	Feed func() api.IdentityFeed
}

// Middleware is a tx.Middleware. Without a feed it calls next and nothing
// else, so writes behave as they do without federation. With one, the
// stores report what next changes (port.IdentityChanged), and once next has
// succeeded each changed entity is read as it stands and published, still
// inside the transaction: a feed failure rolls the work back, and a
// rolled-back transaction publishes nothing because next's error returns
// first. Reading at the end publishes an entity several writes changed once,
// in its final state.
func (p Publisher) Middleware(ctx context.Context, next func(context.Context) error) error {
	var feed api.IdentityFeed
	if p.Feed != nil {
		feed = p.Feed()
	}
	if feed == nil {
		return next(ctx)
	}
	changes := &port.IdentityChanges{}
	if err := next(port.WithIdentityChanges(ctx, changes)); err != nil {
		return err
	}
	return Publish(ctx, p.Store, feed, changes.Refs())
}

// Publish reads each of refs from st and tells feed of it, deletes before
// upserts and each in dependency order (api.IdentityEntities).
func Publish(ctx context.Context, st port.Store, feed api.IdentityFeed, refs []port.IdentityRef) error {
	if len(refs) == 0 {
		return nil
	}
	changes := make([]api.IdentityChange, 0, len(refs))
	for _, ref := range refs {
		c, federable, err := State(ctx, st, ref)
		if err != nil {
			return fmt.Errorf("identity feed: %w", err)
		}
		if federable {
			changes = append(changes, c)
		}
	}
	sortForPublication(changes)
	for _, c := range changes {
		if err := feed.IdentityChanged(ctx, c); err != nil {
			return fmt.Errorf("identity feed: %s %s %q: %w", c.Operation, c.Entity, c.Key, err)
		}
	}
	return nil
}
