package pairing

import (
	"context"
	"errors"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// This file is the edge listing distribution and key propagation read
// (api.DistributionPeers, decision 0023, "Edge role"): the peers paired
// for distribution whose own last report says edge_role true. The listing
// reads only what the edges reported; nothing here or anywhere else on
// this instance sets a peer's role or location.

var _ api.DistributionPeers = Service{}

// Edges returns every peer paired for distribution that last reported the
// edge role, ordered by instance id, with its status now.
func (s Service) Edges(ctx context.Context) ([]api.DistributionPeer, error) {
	peers, err := s.Store.Peers().List(ctx, port.PeerFilter{UseCase: model.UseDistribution})
	if err != nil {
		return nil, fmt.Errorf("list distribution peers: %w", err)
	}
	out := make([]api.DistributionPeer, 0, len(peers))
	for _, p := range peers {
		if p.EdgeRole {
			out = append(out, s.distributionPeer(p))
		}
	}
	return out, nil
}

// Edge returns one edge; kernel.ErrNotFound when instanceID is no peer, or
// one that does not hold distribution or did not report the edge role.
func (s Service) Edge(ctx context.Context, instanceID string) (api.DistributionPeer, error) {
	p, err := s.Store.Peers().Get(ctx, instanceID)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
	case err != nil:
		return api.DistributionPeer{}, fmt.Errorf("read distribution peer %s: %w", instanceID, err)
	case p.Has(model.UseDistribution) && p.EdgeRole:
		return s.distributionPeer(p), nil
	}
	return api.DistributionPeer{}, fmt.Errorf("edge %s: %w", instanceID, kernel.ErrNotFound)
}

// Self is this instance's own report, ONLINE since it is the one
// answering.
func (s Service) Self(ctx context.Context) (api.DistributionPeer, error) {
	id, err := s.identity(ctx)
	if err != nil {
		return api.DistributionPeer{}, err
	}
	r := s.report(id)
	return api.DistributionPeer{
		InstanceID: id.InstanceID, SiteName: r.SiteName, CityName: r.CityName, CountryCode: r.CountryCode,
		EdgeRole: r.EdgeRole, Status: api.JPDOnline,
	}, nil
}

// distributionPeer is p's report with its status derived now, as the JPD
// views derive it: a recorded PARTIAL stays, since only a probe observes
// failing use cases.
func (s Service) distributionPeer(p model.Peer) api.DistributionPeer {
	failing := 0
	if p.Status == model.PeerPartial {
		failing = 1
	}
	site := p.Site()
	return api.DistributionPeer{
		InstanceID: p.InstanceID, SiteName: site.SiteName, CityName: site.CityName,
		CountryCode: site.CountryCode, EdgeRole: site.EdgeRole,
		Status: api.JPDStatus(s.Status(p, failing)), LastSeen: p.LastSeen,
	}
}
