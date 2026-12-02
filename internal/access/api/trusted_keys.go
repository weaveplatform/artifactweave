package api

import (
	"context"
	"time"
)

// TrustedKey is a public key this instance trusts for verifying release
// bundle signatures (/artifactory/api/security/keys/trusted). Kid is
// server-assigned and opaque; Fingerprint, IssuedOn, IssuedBy and ValidUntil
// are read from the key when it is stored, ValidUntil zero when the key never
// expires. PublicKey is the key text exactly as it was sent.
type TrustedKey struct {
	Kid         string
	Alias       string
	PublicKey   string
	Fingerprint string
	IssuedOn    time.Time
	IssuedBy    string
	ValidUntil  time.Time
}

// TrustedKeys adds, lists and removes the trusted keys, and verifies a
// signature against them, so no other module parses keys. Each call uses ctx
// for the store it reads or writes, so a call inside a store transaction
// takes part in it.
type TrustedKeys interface {
	// Add validates publicKey, an armoured OpenPGP or a PEM RSA public key,
	// and stores it under alias. An error matching kernel.ErrInvalid when
	// the key is not one complete public key or the alias is blank, and
	// kernel.ErrConflict when the alias is taken.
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
	// without echoing the signature. An RSA trusted key verifies nothing.
	Verify(ctx context.Context, message, signature []byte) (TrustedKey, error)
}
