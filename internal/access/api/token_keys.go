package api

import (
	"context"
	"time"
)

// TokenKey is one public key that verifies access tokens: its kid, the JWT
// header value that names it, its RS256 public key as a PKIX "PUBLIC KEY"
// PEM block, and the time it stops verifying, zero for no limit. It never
// carries a private key.
type TokenKey struct {
	Kid        string
	PublicKey  string
	ValidUntil time.Time
}

// MaxPeerTokenKeys bounds the keys one peer can have imported, so a peer
// cannot fill the key store. An instance holds its active key and the
// retired keys its stored tokens still need, a handful in practice.
const MaxPeerTokenKeys = 64

// TokenKeys shares this instance's token keys with Access Federation peers
// and holds the keys peers share with it (decision 0025, Constraints).
// Imported keys live under their own alias, never sign, and verify a JWT
// only when the peer they came from issued it and a token record of that
// peer's origin exists here (model.Token.Origin): a key alone authorizes
// nothing. Each call uses ctx for the store, so a call inside a store
// transaction takes part in it.
type TokenKeys interface {
	// Shared returns this instance's public token keys that still verify:
	// the active key and every retired key some stored token still needs,
	// ordered by kid.
	Shared(ctx context.Context) ([]TokenKey, error)
	// Import replaces the keys imported from peer, an instance id, with
	// keys. An error wrapping kernel.ErrInvalid refuses a malformed set:
	// a bad kid, a duplicate kid, a PEM that is not an RSA public key, or
	// more than MaxPeerTokenKeys keys. An empty set drops the peer's keys.
	Import(ctx context.Context, peer string, keys []TokenKey) error
	// Imported returns the keys imported from peer, ordered by kid; none
	// when it shared none.
	Imported(ctx context.Context, peer string) ([]TokenKey, error)
	// Drop removes every key imported from peer; dropping none is no
	// error.
	Drop(ctx context.Context, peer string) error
	// OnRotate registers fn to run after each signing key rotation, once
	// the new key is stored, so the new set can be shared. fn gets the
	// rotation's context and must not block.
	OnRotate(fn func(ctx context.Context))
}
