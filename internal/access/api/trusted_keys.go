package api

import (
	"context"
	"crypto"
	"time"
)

// TrustedKey is a public key an administrator trusts
// (/artifactory/api/security/keys/trusted): an OpenPGP key, which verifies
// release bundle signatures, or an RSA, ECDSA or Ed25519 key, which evidence
// is signed with. Kid is server-assigned and opaque; Fingerprint, IssuedOn,
// IssuedBy and ValidUntil are read from the key when it is stored,
// ValidUntil zero when the key never expires. PublicKey is the key text
// exactly as it was sent. Type is GPG, RSA, ECDSA or Ed25519, read from the
// key text each time, and empty for a stored key that no longer parses.
type TrustedKey struct {
	Kid         string
	Alias       string
	PublicKey   string
	Fingerprint string
	IssuedOn    time.Time
	IssuedBy    string
	ValidUntil  time.Time
	Type        string
}

// TrustedKeys adds, lists, finds and removes the trusted keys, and verifies
// a release bundle signature against the OpenPGP ones, so no other module
// parses keys. Each call uses ctx for the store it reads or writes, so a
// call inside a store transaction takes part in it.
type TrustedKeys interface {
	// Add validates publicKey and stores it under alias: an armoured
	// OpenPGP public key, or one PEM public key that is RSA, ECDSA on P-256,
	// P-384 or P-521, or Ed25519. An error matching kernel.ErrInvalid when
	// the key is not one complete public key of those types or the alias is
	// blank, and kernel.ErrConflict when the alias is taken.
	Add(ctx context.Context, alias, publicKey string) (TrustedKey, error)
	// Ensure stores publicKey under alias unless alias already holds a key
	// of the same fingerprint, which it returns unchanged with false; true
	// when it stored the key. Another key under the alias matches
	// kernel.ErrConflict. Propagation repeats use it, so sending the same
	// key twice is not an error.
	Ensure(ctx context.Context, alias, publicKey string) (TrustedKey, bool, error)
	// List returns every trusted key ordered by kid.
	List(ctx context.Context) ([]TrustedKey, error)
	// Delete removes the key with kid; kernel.ErrNotFound when there is
	// none.
	Delete(ctx context.Context, kid string) error
	// Verify checks a detached, armoured OpenPGP signature over message
	// against every trusted OpenPGP key and returns the key that made it.
	// When nothing verifies (no trusted key, a bad signature, an expired
	// key) the error matches kernel.ErrInvalid and its text names why
	// without echoing the signature. An RSA, ECDSA or Ed25519 trusted key
	// verifies nothing here: a release bundle is trusted through OpenPGP
	// keys alone.
	Verify(ctx context.Context, message, signature []byte) (TrustedKey, error)
	// ByAlias returns the trusted key stored under exactly alias, compared
	// with regard to case, and the public key it holds. The public key is nil
	// for an OpenPGP key. kernel.ErrNotFound when no key has the alias.
	//
	// The public key is *rsa.PublicKey, *ecdsa.PublicKey or
	// ed25519.PublicKey. It is also nil, with an empty Type, for a stored
	// key that no longer parses, which therefore verifies nothing.
	ByAlias(ctx context.Context, alias string) (TrustedKey, crypto.PublicKey, error)
}
