package api

import (
	"context"
	"time"
)

// BundleSigningKey is an OpenPGP key that signs release bundle manifests
// (decision 0023). PrivateKey and Passphrase come back unsealed, for
// signing, and never serialise: an answer built from this value cannot
// carry them. PrivateKey is "" for a key stored by its public half alone.
// Fingerprint is the primary key's fingerprint in lower-case hex, derived
// when the key is added.
type BundleSigningKey struct {
	Alias       string
	PublicKey   string
	Fingerprint string
	PrivateKey  string `json:"-"`
	Passphrase  string `json:"-"`
	IsDefault   bool
	Created     time.Time
}

// HasPassphrase reports whether a passphrase is stored for the key, which
// an answer may say without showing it.
func (k BundleSigningKey) HasPassphrase() bool { return k.Passphrase != "" }

// BundleSigningKeys keeps the release bundle signing keys, apart from the
// keys that sign access tokens: making a bundle key the default never
// touches a token key. The releases module reaches the keys only through
// it. Each call uses ctx for the store, so a call inside a store
// transaction takes part in it. Errors match kernel.ErrInvalid,
// kernel.ErrConflict or kernel.ErrNotFound as each method says, and their
// text never holds key material.
type BundleSigningKeys interface {
	// Add stores k.Alias with k.PublicKey, an armoured OpenPGP public key
	// holding one key, and k.PrivateKey and k.Passphrase when a private key
	// is given, which must unlock with the passphrase and match the public
	// half. It derives the fingerprint and returns the stored key. The key
	// becomes the default when k.IsDefault or when no other key is.
	// kernel.ErrInvalid for a blank alias or key material that does not
	// check, kernel.ErrConflict when the alias is taken.
	Add(ctx context.Context, k BundleSigningKey) (BundleSigningKey, error)
	// Get returns the key with alias; kernel.ErrNotFound when there is
	// none.
	Get(ctx context.Context, alias string) (BundleSigningKey, error)
	// List returns every key ordered by alias.
	List(ctx context.Context) ([]BundleSigningKey, error)
	// Default returns the default key; kernel.ErrNotFound when no key is
	// the default.
	Default(ctx context.Context) (BundleSigningKey, error)
	// SetDefault makes the key with alias the default and clears the flag
	// on every other bundle key; kernel.ErrNotFound when there is none.
	SetDefault(ctx context.Context, alias string) error
	// Rename moves the key at oldAlias to newAlias, keeping its material
	// and default flag. kernel.ErrInvalid for a blank newAlias,
	// kernel.ErrNotFound for an unknown oldAlias and kernel.ErrConflict
	// when newAlias is another key's.
	Rename(ctx context.Context, oldAlias, newAlias string) error
	// Delete removes the key with alias; kernel.ErrNotFound when there is
	// none. Deleting the default leaves no key the default.
	Delete(ctx context.Context, alias string) error
}
