package token

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
)

// This file is the token-key half of Access Federation (decision 0025,
// Constraints): this instance's public keys as it shares them with peers,
// and the keys peers share with it.
//
// An imported key is a SigningKey row under federatedPrefix with no private
// key. load reads only keyPrefix rows, so an imported key can never become
// the active signing key. Its validity lives in a setting per peer, since a
// signing key row has no column for it.

const (
	federatedPrefix = "federated-token-"
	// federatedSetting prefixes the per-peer setting that maps each
	// imported kid to the time it stops verifying. One setting per peer,
	// so two peers importing at once never write the same row.
	federatedSetting = "token.federated_keys."
)

// kidPattern bounds a peer's kids: this instance's are 24 hex digits
// (newKID); a dash would make the alias ambiguous, since instance ids hold
// dashes and the alias splits at the last one.
var kidPattern = regexp.MustCompile(`^[0-9A-Za-z]{1,64}$`)

var errInvalidKeys = fmt.Errorf("token: invalid peer token keys: %w", kernel.ErrInvalid)

func federatedAlias(peer, kid string) string { return federatedPrefix + peer + "-" + kid }

// peerOfIssuer is the instance id behind an Access issuer, jfac@<id> for
// the instance jfrt@<id> (New), or "" when iss is no Access issuer.
func peerOfIssuer(iss string) string {
	id, ok := strings.CutPrefix(iss, "jfac@")
	if !ok || id == "" {
		return ""
	}
	return "jfrt@" + id
}

// OnRotate registers fn to run after each Rotate that stored a new key.
func (s *Service) OnRotate(fn func(context.Context)) {
	s.hooksMu.Lock()
	defer s.hooksMu.Unlock()
	s.rotated = append(s.rotated, fn)
}

func (s *Service) notifyRotated(ctx context.Context) {
	s.hooksMu.Lock()
	hooks := slices.Clone(s.rotated)
	s.hooksMu.Unlock()
	for _, fn := range hooks {
		fn(ctx)
	}
}

// SharedKeys returns this instance's public token keys that still verify,
// ordered by kid: the active key and every retired key not yet past the
// time it was retired until.
func (s *Service) SharedKeys(ctx context.Context) ([]accessapi.TokenKey, error) {
	state, err := s.state(ctx)
	if err != nil {
		return nil, err
	}
	all, err := s.st.Keys().SigningKeys(ctx)
	if err != nil {
		return nil, fmt.Errorf("token: signing keys: %w", err)
	}
	now := s.now()
	out := []accessapi.TokenKey{}
	for _, k := range all {
		kid, ok := strings.CutPrefix(k.Alias, keyPrefix)
		if !ok {
			continue
		}
		until, retired := state.Retired[kid]
		if retired && !until.IsZero() && !now.Before(until) {
			continue
		}
		pub, err := parsePublic(k.PublicKey)
		if err != nil {
			return nil, fmt.Errorf("token: key %s: %w", kid, err)
		}
		pemKey, err := encodePublic(pub)
		if err != nil {
			return nil, err
		}
		out = append(out, accessapi.TokenKey{Kid: kid, PublicKey: pemKey, ValidUntil: until})
	}
	return out, nil
}

// encodePublic is pub as a PKIX "PUBLIC KEY" PEM block. Shared and imported
// keys are re-encoded from the parsed key, so whatever else a PEM held,
// such as a private key block, is never stored or sent.
func encodePublic(pub *rsa.PublicKey) (string, error) {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return "", fmt.Errorf("token: encode key: %w", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})), nil
}

// ImportPeerKeys replaces the keys imported from peer with keys, in one
// transaction.
func (s *Service) ImportPeerKeys(ctx context.Context, peer string, keys []accessapi.TokenKey) error {
	if err := instance.ValidateInstanceID(peer); err != nil {
		return fmt.Errorf("%w: peer %q", errInvalidKeys, peer)
	}
	if len(keys) > accessapi.MaxPeerTokenKeys {
		return fmt.Errorf("%w: %d keys, at most %d", errInvalidKeys, len(keys), accessapi.MaxPeerTokenKeys)
	}
	validity := make(map[string]time.Time, len(keys))
	rows := make([]model.SigningKey, 0, len(keys))
	for _, k := range keys {
		if !kidPattern.MatchString(k.Kid) {
			return fmt.Errorf("%w: kid %q", errInvalidKeys, k.Kid)
		}
		if _, dup := validity[k.Kid]; dup {
			return fmt.Errorf("%w: kid %s twice", errInvalidKeys, k.Kid)
		}
		pub, err := parsePublic(k.PublicKey)
		if err != nil {
			return fmt.Errorf("%w: kid %s is not an RSA public key", errInvalidKeys, k.Kid)
		}
		pemKey, err := encodePublic(pub)
		if err != nil {
			return err
		}
		validity[k.Kid] = k.ValidUntil.UTC()
		rows = append(rows, model.SigningKey{Alias: federatedAlias(peer, k.Kid), PublicKey: pemKey})
	}
	//nolint:wrapcheck // fn wraps its own errors
	return s.st.Tx(ctx, func(ctx context.Context) error {
		if err := s.dropPeerKeys(ctx, peer, validity); err != nil {
			return err
		}
		for _, row := range rows {
			if err := s.st.Keys().PutSigningKey(ctx, row); err != nil {
				return fmt.Errorf("token: store peer key: %w", err)
			}
		}
		if len(rows) == 0 {
			return nil
		}
		if err := s.st.Settings().Put(ctx, federatedSetting+peer, validity); err != nil {
			return fmt.Errorf("token: peer key validity: %w", err)
		}
		return nil
	})
}

// PeerKeys returns the keys imported from peer, ordered by kid.
func (s *Service) PeerKeys(ctx context.Context, peer string) ([]accessapi.TokenKey, error) {
	validity, err := s.peerValidity(ctx, peer)
	if err != nil {
		return nil, err
	}
	all, err := s.st.Keys().SigningKeys(ctx)
	if err != nil {
		return nil, fmt.Errorf("token: signing keys: %w", err)
	}
	out := []accessapi.TokenKey{}
	for _, k := range all {
		kid, ok := strings.CutPrefix(k.Alias, federatedPrefix+peer+"-")
		if !ok || !kidPattern.MatchString(kid) {
			continue
		}
		until, known := validity[kid]
		if !known {
			continue
		}
		out = append(out, accessapi.TokenKey{Kid: kid, PublicKey: k.PublicKey, ValidUntil: until})
	}
	return out, nil
}

// DropPeerKeys removes every key imported from peer.
func (s *Service) DropPeerKeys(ctx context.Context, peer string) error {
	//nolint:wrapcheck // fn wraps its own errors
	return s.st.Tx(ctx, func(ctx context.Context) error { return s.dropPeerKeys(ctx, peer, nil) })
}

// dropPeerKeys removes peer's imported keys other than keep's, and its
// validity setting.
func (s *Service) dropPeerKeys(ctx context.Context, peer string, keep map[string]time.Time) error {
	all, err := s.st.Keys().SigningKeys(ctx)
	if err != nil {
		return fmt.Errorf("token: signing keys: %w", err)
	}
	for _, k := range all {
		kid, ok := strings.CutPrefix(k.Alias, federatedPrefix+peer+"-")
		if !ok || !kidPattern.MatchString(kid) {
			continue
		}
		if _, kept := keep[kid]; kept {
			continue
		}
		if err := s.st.Keys().DeleteSigningKey(ctx, k.Alias); err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return fmt.Errorf("token: drop peer key: %w", err)
		}
	}
	if err := s.st.Settings().Delete(ctx, federatedSetting+peer); err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return fmt.Errorf("token: drop peer key validity: %w", err)
	}
	return nil
}

func (s *Service) peerValidity(ctx context.Context, peer string) (map[string]time.Time, error) {
	var validity map[string]time.Time
	err := s.st.Settings().Get(ctx, federatedSetting+peer, &validity)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return nil, fmt.Errorf("token: peer key validity: %w", err)
	}
	return validity, nil
}

// peerKey returns the key peer shared under kid, read from the store on
// every call rather than cached: a key dropped by unpairing or replaced by
// a rotation on the peer must stop verifying on every node at once.
func (s *Service) peerKey(ctx context.Context, peer, kid string) (*rsa.PublicKey, error) {
	unknown := fmt.Errorf("%w: unknown key", authn.ErrInvalidToken)
	if !kidPattern.MatchString(kid) {
		return nil, unknown
	}
	validity, err := s.peerValidity(ctx, peer)
	if err != nil {
		return nil, err
	}
	until, ok := validity[kid]
	if !ok || !until.IsZero() && !s.now().Before(until) {
		return nil, unknown
	}
	k, err := s.st.Keys().SigningKey(ctx, federatedAlias(peer, kid))
	if errors.Is(err, kernel.ErrNotFound) {
		return nil, unknown
	}
	if err != nil {
		return nil, fmt.Errorf("token: peer key: %w", err)
	}
	pub, err := parsePublic(k.PublicKey)
	if err != nil {
		return nil, unknown
	}
	return pub, nil
}
