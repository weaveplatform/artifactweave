package pairing

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// Errors of the pfed follower operations (decision 0025, "Platform
// federations"), which /pfed answers 404 and 409; what it answers 400 is a
// *Refusal.
var (
	// ErrNoFollower is a follower id no peer holds.
	ErrNoFollower = fmt.Errorf("no such follower: %w", kernel.ErrNotFound)
	// ErrFollowerExists is a follower id another peer holds.
	ErrFollowerExists = fmt.Errorf("follower id taken: %w", kernel.ErrConflict)
	// ErrAlreadyFollower is an instance that is a follower under another
	// id.
	ErrAlreadyFollower = fmt.Errorf("already a follower: %w", kernel.ErrConflict)
)

// reasonOtherInstance refuses an update's token from another instance: an
// update moves a follower or renews its trust, and never makes a follower
// id name a different instance, which federations would silently follow.
const reasonOtherInstance = "The pairing token was issued by an instance other than follower %s"

// The refusals of a follower's id and URL.
const (
	reasonNoFollowerID = "id is required"
	reasonFollowerID   = "id must be at most 255 characters, without '/', control characters or surrounding spaces"
	reasonFollowerURL  = "url must be an absolute http or https URL"
)

// maxFollowerID bounds a follower id, which travels in paths and in
// federations' connection groups.
const maxFollowerID = 255

// ValidFollower checks a follower's id and base URL as pfed takes them: an
// id that a path segment can carry, without surrounding space or control
// characters, and an absolute http(s) URL. Its *Refusal names the field
// that is not.
func ValidFollower(id, base string) error {
	switch {
	case id == "":
		return refuse(reasonNoFollowerID)
	case len(id) > maxFollowerID, strings.TrimSpace(id) != id, strings.ContainsRune(id, '/'),
		strings.ContainsFunc(id, unicode.IsControl):
		return refuse(reasonFollowerID)
	}
	if u, err := url.Parse(base); err != nil || !validBaseURL(base) || u.Host == "" {
		return refuse(reasonFollowerURL)
	}
	return nil
}

// AddFollower adds the instance at base as follower id (POST
// /pfed/api/v1/jpd): it redeems raw, a platform-federation pairing token
// the follower issued, calling the follower at base, and records it as a
// platform-federation peer holding id, all as Redeem does. self is this
// instance's base URL. ErrFollowerExists when id is taken, checked before
// the token is spent and again when the peer is recorded, and
// ErrAlreadyFollower when the instance is a follower under another id; an
// invalid id or URL, and an invalid, expired or used token, is a *Refusal.
func (s Service) AddFollower(ctx context.Context, id, base, raw, self string) error {
	if err := s.authorize(ctx); err != nil {
		return err
	}
	if err := ValidFollower(id, base); err != nil {
		return err
	}
	switch _, err := s.follower(ctx, id); {
	case err == nil:
		return fmt.Errorf("%w: %s", ErrFollowerExists, id)
	case !errors.Is(err, ErrNoFollower):
		return err
	}
	return s.redeemToken(ctx, model.UsePlatformFederation, raw, self, redemption{
		at: base,
		record: func(_ context.Context, prev model.Peer, existed bool, p *model.Peer) error {
			if existed && prev.FollowerID != "" {
				return fmt.Errorf("%w: the instance is follower %s", ErrAlreadyFollower, prev.FollowerID)
			}
			p.FollowerID = id
			return nil
		},
	})
}

// UpdateFollower moves follower id to base and renews its trust with raw,
// a fresh platform-federation pairing token from the same instance (PUT
// /pfed/api/v1/jpd/{id}): the recorded URL and key become the ones the
// follower answers with. ErrNoFollower when no peer holds id; a token
// from another instance is a *Refusal, given before it is spent.
func (s Service) UpdateFollower(ctx context.Context, id, base, raw, self string) error {
	if err := s.authorize(ctx); err != nil {
		return err
	}
	if err := ValidFollower(id, base); err != nil {
		return err
	}
	p, err := s.follower(ctx, id)
	if err != nil {
		return err
	}
	if tok, err := Parse(raw); err == nil && tok.InstanceID != p.InstanceID {
		return refuse(fmt.Sprintf(reasonOtherInstance, id))
	}
	return s.redeemToken(ctx, model.UsePlatformFederation, raw, self, redemption{
		at: base,
		record: func(_ context.Context, prev model.Peer, existed bool, _ *model.Peer) error {
			// Removed, or removed and added again under another id, while
			// the follower was called.
			if !existed || prev.FollowerID != id {
				return fmt.Errorf("%w: %s", ErrNoFollower, id)
			}
			return nil
		},
	})
}

// RemoveFollower ends follower id's platform-federation trust (DELETE
// /pfed/api/v1/jpd/{id}) and nothing else: a peer that holds other use
// cases stays paired for them, and one left with none is removed (Drop).
// Drop also takes the follower out of every federation that names it.
// The follower is told first, but a follower that cannot be told is
// removed all the same, since an administrator removes a follower most
// often when it is gone; its own record of this instance then stays until
// it unpairs. ErrNoFollower when no peer holds id.
func (s Service) RemoveFollower(ctx context.Context, id string) error {
	if err := s.authorize(ctx); err != nil {
		return err
	}
	p, err := s.follower(ctx, id)
	if err != nil {
		return err
	}
	if s.Remote != nil {
		if err := s.Remote.Unpair(ctx, p, model.UsePlatformFederation); errors.Is(err, ErrUnverified) {
			_ = s.Observe(context.WithoutCancel(ctx), p.InstanceID, true)
		}
	}
	return s.Drop(ctx, p.InstanceID, model.UsePlatformFederation)
}

// forgetFollower removes follower id from every platform federation's
// connection groups, inside Drop's transaction, so however a follower
// stops being one (pfed's delete, service_trust's unpair, or the follower
// unpairing) no federation names it afterwards. 7.x's deleteFollowerJpd
// says a deleted follower "will no longer participate in any federations"
// and declares no 409, and pfed has no operation that edits a federation's
// groups, so the removal takes it out of them rather than being refused.
// A federation left with no followers stays: 7.x documents no rule that
// removes it, and deleteFederation still can.
func (s Service) forgetFollower(ctx context.Context, id string) error {
	all, err := s.Store.Platform().Federations(ctx)
	if err != nil {
		return fmt.Errorf("list platform federations: %w", err)
	}
	for _, f := range all {
		changed := false
		for group, ids := range f.ConnectionGroups {
			kept := slices.DeleteFunc(slices.Clone(ids), func(t string) bool { return t == id })
			if len(kept) != len(ids) {
				f.ConnectionGroups[group], changed = kept, true
			}
		}
		if !changed {
			continue
		}
		if err := s.Store.Platform().PutFederation(ctx, f); err != nil {
			return fmt.Errorf("remove follower %s from platform federation %s: %w", id, f.ID, err)
		}
	}
	return nil
}

// follower is the peer holding follower id; ErrNoFollower when none does.
func (s Service) follower(ctx context.Context, id string) (model.Peer, error) {
	peers, err := s.Store.Peers().List(ctx, port.PeerFilter{UseCase: model.UsePlatformFederation})
	if err != nil {
		return model.Peer{}, fmt.Errorf("list follower peers: %w", err)
	}
	for _, p := range peers {
		if p.FollowerID == id {
			return p, nil
		}
	}
	return model.Peer{}, fmt.Errorf("%w: %s", ErrNoFollower, id)
}
