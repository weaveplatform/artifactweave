package accessfed

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/pairing"
	"github.com/weaveplatform/artifactweave/internal/federation/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// What a patch may not change; each wraps kernel.ErrInvalid (400).
var (
	ErrNameFixed = fmt.Errorf("a target's name cannot be changed: %w", kernel.ErrInvalid)
	ErrURLFixed  = fmt.Errorf("a target's url cannot be changed: %w", kernel.ErrInvalid)
)

// accessPath is what 7.90.5 onwards appends to a JPD's base URL to name its
// Access service as a federation target; the older
// <base>/artifactory/api/access form was dropped there (decision 0025).
const accessPath = "/access"

// AccessURL is the URL a target whose peer is reached at base is reported
// by: base/access.
func AccessURL(base string) string { return base + accessPath }

// peerBase is the peer base URL an Access URL names. A bare base URL names
// the same peer, so a URL copied from the peer list is accepted too.
func peerBase(url string) string {
	return pairing.PeerBaseURL(strings.TrimSuffix(strings.TrimRight(url, "/"), accessPath))
}

// Admit refuses a caller the operations refuse (Authorize), so an
// operation can refuse one before it reads a request body.
func (s Targets) Admit(ctx context.Context) error { return s.authorize(ctx) }

// Peer returns the peer paired for access-federation that url, an Access
// URL, names; ErrUnpaired when none is.
func (s Targets) Peer(ctx context.Context, url string) (model.Peer, error) {
	var out model.Peer
	err := s.readTx(ctx, func(ctx context.Context) error {
		peers, err := s.Store.Peers().List(ctx, port.PeerFilter{UseCase: model.UseAccessFederation})
		if err != nil {
			return fmt.Errorf("list access-federation peers: %w", err)
		}
		base := peerBase(url)
		for _, p := range peers {
			if base != "" && p.BaseURL == base {
				out = p
				return nil
			}
		}
		return ErrUnpaired
	})
	return out, err
}

// URLs returns the Access URL of every paired peer by instance ID, so a
// target is reported by its peer's URL; a target whose peer was removed
// since has none.
func (s Targets) URLs(ctx context.Context) (map[string]string, error) {
	out := map[string]string{}
	err := s.readTx(ctx, func(ctx context.Context) error {
		peers, err := s.Store.Peers().List(ctx, port.PeerFilter{})
		if err != nil {
			return fmt.Errorf("list peers: %w", err)
		}
		for _, p := range peers {
			out[p.InstanceID] = AccessURL(p.BaseURL)
		}
		return nil
	})
	return out, err
}

// Patch is a partial update of a target: each field set replaces the
// stored one. Name and URL may only repeat what is stored.
type Patch struct {
	Active            *bool
	Entities          *[]model.FederatedEntity
	GroupFilters      *model.PatternFilter
	PermissionFilters *model.PatternFilter
	Name              *string
	URL               *string
}

// Patch applies p to name's target in one transaction, with Update's
// rules: a change of selection on an active target queues a full
// broadcast, and force_override stays as registered. ErrNameFixed or
// ErrURLFixed when p names another name or peer; kernel.ErrNotFound when
// there is no such target.
func (s Targets) Patch(ctx context.Context, name string, p Patch) (model.AccessFederationTarget, error) {
	var out model.AccessFederationTarget
	err := s.tx(ctx, func(ctx context.Context) error {
		cur, err := s.Store.Platform().AccessTarget(ctx, name)
		if err != nil {
			return fmt.Errorf("access federation target %s: %w", name, err)
		}
		if p.Name != nil && *p.Name != cur.Name {
			return ErrNameFixed
		}
		if p.URL != nil {
			peer, err := s.Store.Peers().Get(ctx, cur.PeerInstanceID)
			if errors.Is(err, kernel.ErrNotFound) || err == nil && peerBase(*p.URL) != peer.BaseURL {
				return ErrURLFixed
			}
			if err != nil {
				return fmt.Errorf("read peer %s: %w", cur.PeerInstanceID, err)
			}
		}
		next := cur
		if p.Active != nil {
			next.Active = *p.Active
		}
		if p.Entities != nil {
			next.Entities = *p.Entities
		}
		if p.GroupFilters != nil {
			next.GroupFilters = *p.GroupFilters
		}
		if p.PermissionFilters != nil {
			next.PermissionFilters = *p.PermissionFilters
		}
		out, err = s.update(ctx, cur, next)
		return err
	})
	if err != nil {
		return model.AccessFederationTarget{}, err
	}
	return out, nil
}
