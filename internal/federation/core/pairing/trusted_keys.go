package pairing

import (
	"context"
	"errors"
	"fmt"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// This file carries bundle signing keys to the edges (decision 0023,
// "Trusted keys"; KEY-04): a source pushes the public halves to a peer it
// holds distribution with in a signed PUT /trusted-keys, and the receiver
// adds them to the keys it trusts for verifying bundle signatures.

// TrustedKeys is the receiver's trusted key store, the access module's
// accessapi.TrustedKeys.
type TrustedKeys interface {
	Ensure(ctx context.Context, alias, publicKey string) (accessapi.TrustedKey, bool, error)
}

// TrustedKeyRemote sends public keys to a distribution peer over the
// signed peer API (PUT /trusted-keys). The peer adapter implements it with
// the signing client; its errors are those of Remote.
type TrustedKeyRemote interface {
	ShareTrustedKeys(ctx context.Context, peer model.Peer, keys []api.PublicKey) error
}

var (
	// ErrNotDistributionPeer is 403: the caller does not hold distribution
	// with this instance.
	ErrNotDistributionPeer = fmt.Errorf("the peer does not hold distribution: %w", kernel.ErrForbidden)
	// ErrInvalidTrustedKeys is 400: no key or too many, a blank or
	// repeated alias, or a key that is not one complete public key.
	ErrInvalidTrustedKeys = fmt.Errorf("invalid trusted keys: %w", kernel.ErrInvalid)
)

// TrustedKeyConflictError is 409: Alias already holds another key here.
// It names the alias and never the key.
type TrustedKeyConflictError struct{ Alias string }

func (e *TrustedKeyConflictError) Error() string {
	return fmt.Sprintf("the alias %q holds another key", e.Alias)
}

func (e *TrustedKeyConflictError) Unwrap() error { return kernel.ErrConflict }

// ReceiveTrustedKeys adds keys from caller, a verified peer, to the keys
// this instance trusts. A key already trusted under its alias with the
// same fingerprint is kept, so a repeat changes nothing. The keys are
// added in one transaction: when one alias holds another key the error is
// a *TrustedKeyConflictError and none is added, so the edge's keys stay
// as they were.
func (s Service) ReceiveTrustedKeys(ctx context.Context, caller model.Peer, keys []api.PublicKey) error {
	if !caller.Has(model.UseDistribution) {
		return ErrNotDistributionPeer
	}
	if err := validTrustedKeys(keys); err != nil {
		return err
	}
	if s.TrustedKeys == nil {
		return fmt.Errorf("trusted keys unavailable: %w", kernel.ErrStore)
	}
	//nolint:wrapcheck // fn names the alias it failed on
	return s.Store.Tx(ctx, func(ctx context.Context) error {
		for _, k := range keys {
			_, _, err := s.TrustedKeys.Ensure(ctx, k.Alias, k.PublicKey)
			switch {
			case errors.Is(err, kernel.ErrConflict):
				return &TrustedKeyConflictError{Alias: k.Alias}
			case errors.Is(err, kernel.ErrInvalid):
				// The access module's text describes the key; only the
				// alias is repeated, so no refusal echoes key material.
				return fmt.Errorf("%w: the key under alias %q is not one complete public key", ErrInvalidTrustedKeys, k.Alias)
			case err != nil:
				return fmt.Errorf("trust key %q of %s: %w", k.Alias, caller.InstanceID, err)
			}
		}
		return nil
	})
}

func validTrustedKeys(keys []api.PublicKey) error {
	if len(keys) == 0 || len(keys) > api.MaxPushedKeys {
		return fmt.Errorf("%w: send 1 to %d keys", ErrInvalidTrustedKeys, api.MaxPushedKeys)
	}
	seen := make(map[string]bool, len(keys))
	for _, k := range keys {
		switch {
		case strings.TrimSpace(k.Alias) == "":
			return fmt.Errorf("%w: an alias is blank", ErrInvalidTrustedKeys)
		case seen[k.Alias]:
			return fmt.Errorf("%w: the alias %q repeats", ErrInvalidTrustedKeys, k.Alias)
		case strings.TrimSpace(k.PublicKey) == "":
			return fmt.Errorf("%w: the key under alias %q is blank", ErrInvalidTrustedKeys, k.Alias)
		}
		seen[k.Alias] = true
	}
	return nil
}

// PushTrustedKeys sends keys to the peer with instanceID, which must hold
// distribution with this instance (api.TrustedKeyPush). The peer record is
// read on its own, so no transaction spans the call (baseline rule 11).
// kernel.ErrNotFound when instanceID is no distribution peer; otherwise a
// failure matches api.ErrPeerUnreachable, api.ErrPeerRefused or
// api.ErrPeerConflict.
func (s Service) PushTrustedKeys(ctx context.Context, instanceID string, keys []api.PublicKey) error {
	p, err := s.Store.Peers().Get(ctx, instanceID)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return fmt.Errorf("distribution peer %s: %w", instanceID, kernel.ErrNotFound)
	case err != nil:
		return fmt.Errorf("read distribution peer %s: %w", instanceID, err)
	case !p.Has(model.UseDistribution):
		return fmt.Errorf("distribution peer %s: %w", instanceID, kernel.ErrNotFound)
	case s.TrustedKeyRemote == nil:
		return fmt.Errorf("push trusted keys to %s: no peer transport: %w", instanceID, api.ErrPeerUnreachable)
	case !p.Pushes():
		// The peer calls this instance and is never called: nothing
		// carries the keys to it.
		return fmt.Errorf("push trusted keys to %s: the peer is recorded as pulling: %w", instanceID, api.ErrPeerUnreachable)
	}
	err = s.TrustedKeyRemote.ShareTrustedKeys(ctx, p, keys)
	if err == nil {
		return nil
	}
	var status *StatusError
	switch {
	case errors.As(err, &status) && status.Status == 409:
		return fmt.Errorf("push trusted keys to %s: %w: %w", instanceID, api.ErrPeerConflict, err)
	case errors.As(err, &status), errors.Is(err, ErrUnverified):
		return fmt.Errorf("push trusted keys to %s: %w: %w", instanceID, api.ErrPeerRefused, err)
	default:
		return fmt.Errorf("push trusted keys to %s: %w: %w", instanceID, api.ErrPeerUnreachable, err)
	}
}
