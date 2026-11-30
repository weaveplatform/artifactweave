package pairing

import (
	"context"
	"errors"
	"fmt"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/port"
)

// This file re-shares token keys after pairing (decision 0025,
// Constraints): pairing exchanges them once, and a rotation, or a restart
// that may follow one made while a peer was away, sends the new set to
// every access-federation peer with a signed PUT /token-keys.

// ShareTokenKeys sends this instance's current token keys to every peer
// holding access-federation that this instance can reach. It tries every
// peer and fails with the joined errors of those it could not reach, so
// the work queue retries; a peer recorded as model.DeliveryPulled cannot
// be reached and gets the keys at its next pairing.
func (s Service) ShareTokenKeys(ctx context.Context) error {
	if s.KeyRemote == nil || s.Keys == nil {
		return nil
	}
	peers, err := s.Store.Peers().List(ctx, port.PeerFilter{UseCase: model.UseAccessFederation})
	if err != nil {
		return fmt.Errorf("list access-federation peers: %w", err)
	}
	if len(peers) == 0 {
		return nil
	}
	keys, err := s.sharedKeys(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range peers {
		if !p.Pushes() {
			continue
		}
		if err := s.KeyRemote.ShareTokenKeys(ctx, p, keys); err != nil {
			errs = append(errs, fmt.Errorf("share token keys with %s: %w", p.InstanceID, err))
		}
	}
	return errors.Join(errs...)
}

// ReceiveTokenKeys replaces the token keys imported from caller, a
// verified peer (the peer API's PUT /token-keys). ErrNotAccessPeer refuses
// a caller that does not hold access-federation here, and
// ErrInvalidTokenKeys keys the access module cannot import.
func (s Service) ReceiveTokenKeys(ctx context.Context, caller model.Peer, keys []accessapi.TokenKey) error {
	if !caller.Has(model.UseAccessFederation) {
		return ErrNotAccessPeer
	}
	return s.importKeys(ctx, caller.InstanceID, keys)
}
