package instance

import "context"

// InstanceStore persists this instance's peer identity (decision 0021), a
// singleton created at first start. The private key is sealed.
type InstanceStore interface {
	// Init stores the identity; kernel.ErrConflict when one exists.
	Init(ctx context.Context, id InstanceIdentity) error
	// Get returns the identity; kernel.ErrNotFound before Init, which
	// EnsureInstance reads as a first start.
	Get(ctx context.Context) (InstanceIdentity, error)
	// ID reads only the public persisted identifier, without loading keys.
	ID(ctx context.Context) (string, error)
	// NamespaceID reads only the persisted cold-storage namespace.
	NamespaceID(ctx context.Context) (string, error)
	// SetNamespaceIfEmpty assigns the namespace to a legacy singleton. A
	// caller racing another initializer must read back the persisted value.
	SetNamespaceIfEmpty(ctx context.Context, id string) error
	// Update replaces the identity, ClonedFrom and ClonedAt included, for
	// key rotation and for `artifactweave instance clone`;
	// kernel.ErrNotFound before Init.
	Update(ctx context.Context, id InstanceIdentity) error
}
