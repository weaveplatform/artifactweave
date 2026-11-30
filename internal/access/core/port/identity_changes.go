package port

import (
	"context"
	"sync"

	"github.com/weaveplatform/artifactweave/internal/access/api"
)

// IdentityRef names one federable entity (api.IdentityEntity).
type IdentityRef struct {
	Entity api.IdentityEntity
	Key    string
}

// IdentityChanges collects the federable entities one root transaction
// changed, each once, in the order first changed. The publisher of
// access/core/identitysync binds one to the root transaction's context
// (WithIdentityChanges) and publishes each entity's state just before the
// transaction's work ends, so several writes to one entity publish it once.
type IdentityChanges struct {
	mu   sync.Mutex
	seen map[IdentityRef]struct{}
	refs []IdentityRef
}

// Refs returns the changed entities in the order first changed.
func (c *IdentityChanges) Refs() []IdentityRef {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]IdentityRef(nil), c.refs...)
}

func (c *IdentityChanges) add(ref IdentityRef) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.seen[ref]; ok {
		return
	}
	if c.seen == nil {
		c.seen = make(map[IdentityRef]struct{})
	}
	c.seen[ref] = struct{}{}
	c.refs = append(c.refs, ref)
}

type (
	identityChangesKey struct{}
	identityQuietKey   struct{}
)

// WithIdentityChanges returns ctx collecting the identity changes the stores
// report into c.
func WithIdentityChanges(ctx context.Context, c *IdentityChanges) context.Context {
	return context.WithValue(ctx, identityChangesKey{}, c)
}

// QuietIdentityChanges returns ctx whose writes report no identity change:
// what the applier writes for another instance must not be published back
// to it.
func QuietIdentityChanges(ctx context.Context) context.Context {
	return context.WithValue(ctx, identityQuietKey{}, true)
}

// IdentityChanged reports that a write changed the entities of type entity
// with keys. The stores call it for every federable write, inside the
// write's transaction; it records nothing without a collector in ctx, which
// is the case whenever no IdentityFeed is bound.
func IdentityChanged(ctx context.Context, entity api.IdentityEntity, keys ...string) {
	if quiet, _ := ctx.Value(identityQuietKey{}).(bool); quiet {
		return
	}
	c, _ := ctx.Value(identityChangesKey{}).(*IdentityChanges)
	if c == nil {
		return
	}
	for _, k := range keys {
		c.add(IdentityRef{Entity: entity, Key: k})
	}
}

// OriginStore records which peer each entity applied from another instance
// came from (api.IdentityApplier). An entity without a record is this
// instance's own. The stores drop an entity's record when they delete the
// entity, so a later entity of the same key starts as this instance's own.
type OriginStore interface {
	// Put marks the entity as origin's.
	Put(ctx context.Context, ref IdentityRef, origin string) error
	// Get returns the entity's origin; kernel.ErrNotFound when it has none.
	Get(ctx context.Context, ref IdentityRef) (string, error)
	// Delete removes the entity's record; a missing record is not an error.
	Delete(ctx context.Context, ref IdentityRef) error
	// Keys returns, in key order, the keys of the entities of type entity
	// that came from origin.
	Keys(ctx context.Context, entity api.IdentityEntity, origin string) ([]string, error)
}
