package api

import (
	"context"
	"errors"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// PublicKey is the public half of a bundle signing key as it travels to a
// peer: the alias the peer trusts it under and the armoured key. It has no
// field for a private key or a passphrase, so nothing built from it can
// carry one across.
type PublicKey struct {
	Alias     string
	PublicKey string
}

// MaxPushedKeys bounds the keys one push carries. The peer spec states the
// same bound, and a receiver refuses a longer list.
const MaxPushedKeys = 64

// The reasons a push fails, which a propagation report names without the
// keys. Every error TrustedKeyPush.Push returns matches one of them, or
// kernel.ErrNotFound when the instance id is no distribution peer.
var (
	// ErrPeerUnreachable is a peer that gave no verified answer in the
	// peer client's time: down, partitioned, or recorded as one this
	// instance cannot call.
	ErrPeerUnreachable = errors.New("unreachable")
	// ErrPeerRefused is a peer that answered with any refusal but a
	// conflict, or whose answer did not verify.
	ErrPeerRefused = errors.New("refused")
	// ErrPeerConflict is a peer that trusts another key under one of the
	// aliases; it added none of the keys.
	ErrPeerConflict = fmt.Errorf("conflict: %w", kernel.ErrConflict)
)

// TrustedKeyPush sends public bundle signing keys to a peer paired for
// distribution, which adds them to the keys it trusts for verifying
// release bundle signatures (decision 0023, "Trusted keys"). Push makes
// one signed peer call, bounded by the peer client's timeout, so a caller
// never holds a store transaction across it (baseline rule 11).
type TrustedKeyPush interface {
	// Push sends 1 to MaxPushedKeys keys to the peer with peerInstanceID;
	// the peer adds all of them or none.
	Push(ctx context.Context, peerInstanceID string, keys []PublicKey) error
}
