package trusted

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	pgperrors "github.com/ProtonMail/go-crypto/openpgp/errors"
	"github.com/ProtonMail/go-crypto/openpgp/packet"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/keymaterial"
)

// Service adds, lists, finds, removes and verifies against the trusted keys
// of one key store. It holds no state of its own, so it is safe for concurrent use.
type Service struct {
	keys port.KeyStore
	now  func() time.Time
	rand io.Reader
}

// New returns the service over keys, with the system clock and randomness.
func New(keys port.KeyStore) *Service {
	return &Service{keys: keys, now: time.Now, rand: rand.Reader}
}

// Add validates key and stores it under alias with a new kid. A refused key
// or a blank alias is an Invalid; a taken alias matches kernel.ErrConflict.
func (s *Service) Add(ctx context.Context, alias, key string) (model.TrustedKey, error) {
	if strings.TrimSpace(alias) == "" {
		return model.TrustedKey{}, invalid("An alias is required")
	}
	k, _, err := parse(key)
	if err != nil {
		return model.TrustedKey{}, err
	}
	return s.create(ctx, alias, k)
}

func (s *Service) create(ctx context.Context, alias string, k model.TrustedKey) (model.TrustedKey, error) {
	k, err := s.withKid(alias, k)
	if err != nil {
		return model.TrustedKey{}, err
	}
	if err := s.keys.CreateTrustedKey(ctx, untyped(k)); err != nil {
		return model.TrustedKey{}, fmt.Errorf("store trusted key %q: %w", alias, err)
	}
	return k, nil
}

// withKid is k under alias with a new kid.
func (s *Service) withKid(alias string, k model.TrustedKey) (model.TrustedKey, error) {
	var id [16]byte
	if _, err := io.ReadFull(s.rand, id[:]); err != nil {
		return model.TrustedKey{}, fmt.Errorf("trusted key id: %w", err)
	}
	k.Kid, k.Alias = hex.EncodeToString(id[:]), alias
	return k, nil
}

// Ensure stores key under alias unless alias already holds a key of the same
// fingerprint, which it returns unchanged with false. Another key under the
// alias matches kernel.ErrConflict. Propagation repeats call it, so sending
// the same key twice is not an error.
func (s *Service) Ensure(ctx context.Context, alias, key string) (model.TrustedKey, bool, error) {
	if strings.TrimSpace(alias) == "" {
		return model.TrustedKey{}, false, invalid("An alias is required")
	}
	k, _, err := parse(key)
	if err != nil {
		return model.TrustedKey{}, false, err
	}
	k, err = s.withKid(alias, k)
	if err != nil {
		return model.TrustedKey{}, false, err
	}
	// One store call that never fails on a taken alias, not a read then a
	// create whose conflict is caught: inside a caller's PostgreSQL
	// transaction a concurrent Ensure's unique violation would abort it and
	// answer a store fault (#2130). Two passes cover the alias's key being
	// removed between the store's insert and its read.
	for range 2 {
		stored, added, err := s.keys.EnsureTrustedKey(ctx, untyped(k))
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			continue
		case err != nil:
			return model.TrustedKey{}, false, fmt.Errorf("store trusted key %q: %w", alias, err)
		case added:
			return typed(stored), true, nil
		case stored.Fingerprint != k.Fingerprint:
			return model.TrustedKey{}, false, fmt.Errorf(
				"trusted key alias %q holds another key: %w", alias, kernel.ErrConflict)
		}
		return typed(stored), false, nil
	}
	return model.TrustedKey{}, false, fmt.Errorf("trusted key alias %q: %w", alias, kernel.ErrConflict)
}

// List returns every trusted key ordered by kid.
func (s *Service) List(ctx context.Context) ([]model.TrustedKey, error) {
	keys, err := s.keys.TrustedKeys(ctx)
	if err != nil {
		return nil, fmt.Errorf("list trusted keys: %w", err)
	}
	for i := range keys {
		keys[i] = typed(keys[i])
	}
	return keys, nil
}

// ByAlias returns the trusted key stored under exactly alias, compared with
// regard to case, and the public key it holds: *rsa.PublicKey,
// *ecdsa.PublicKey or ed25519.PublicKey. The public key is nil for an
// OpenPGP key, and for a stored key that no longer parses, whose Type is
// empty. kernel.ErrNotFound when no key has the alias.
func (s *Service) ByAlias(ctx context.Context, alias string) (model.TrustedKey, crypto.PublicKey, error) {
	k, err := s.keys.TrustedKeyByAlias(ctx, alias)
	if err != nil {
		return model.TrustedKey{}, nil, fmt.Errorf("trusted key alias %q: %w", alias, err)
	}
	k = untyped(k)
	if strings.Contains(k.PublicKey, openPGPMarker) {
		k.Type = keymaterial.GPG
		return k, nil, nil
	}
	parsed, pub, err := parsePEM(k.PublicKey)
	if err != nil {
		// As in Verify: a key that no longer parses trusts nothing.
		return k, nil, nil
	}
	k.Type = parsed.Type
	return k, pub, nil
}

// Delete removes the trusted key with kid; kernel.ErrNotFound when there is
// none.
func (s *Service) Delete(ctx context.Context, kid string) error {
	if err := s.keys.DeleteTrustedKey(ctx, kid); err != nil {
		return fmt.Errorf("delete trusted key %q: %w", kid, err)
	}
	return nil
}

// Verify checks a detached, armoured OpenPGP signature over message against
// every trusted OpenPGP key and returns the key that made it. When nothing
// verifies, the Invalid names why without echoing the signature.
func (s *Service) Verify(ctx context.Context, message, signature []byte) (model.TrustedKey, error) {
	keys, err := s.List(ctx)
	if err != nil {
		return model.TrustedKey{}, err
	}
	var ring openpgp.EntityList
	byFingerprint := make(map[string]model.TrustedKey, len(keys))
	for _, k := range keys {
		// Only armour reaches the ring. A PEM key, whether RSA, ECDSA or
		// Ed25519, is trusted for evidence and never verifies a release
		// bundle; the type is read from the text, as List derived it.
		if k.Type != keymaterial.GPG || !strings.Contains(k.PublicKey, openPGPMarker) {
			continue
		}
		// Every stored key passed parse on the way in; one that no longer
		// parses trusts nothing rather than failing every verification.
		_, e, err := parse(k.PublicKey)
		if err != nil {
			continue
		}
		ring = append(ring, e)
		byFingerprint[hex.EncodeToString(e.PrimaryKey.Fingerprint)] = k
	}
	if len(ring) == 0 {
		return model.TrustedKey{}, invalid("No trusted OpenPGP key is stored")
	}
	signer, err := openpgp.CheckArmoredDetachedSignature(ring, bytes.NewReader(message),
		bytes.NewReader(signature), &packet.Config{Time: s.now})
	switch {
	case err == nil && signer != nil:
		return byFingerprint[hex.EncodeToString(signer.PrimaryKey.Fingerprint)], nil
	case errors.Is(err, pgperrors.ErrUnknownIssuer):
		return model.TrustedKey{}, invalid("The signature was not made by a trusted key")
	case errors.Is(err, pgperrors.ErrKeyExpired):
		return model.TrustedKey{}, invalid("The signing key has expired")
	case errors.Is(err, pgperrors.ErrSignatureExpired):
		return model.TrustedKey{}, invalid("The signature has expired")
	case errors.Is(err, pgperrors.ErrKeyRevoked):
		return model.TrustedKey{}, invalid("The signing key is revoked")
	default:
		return model.TrustedKey{}, invalid("The signature does not verify")
	}
}
