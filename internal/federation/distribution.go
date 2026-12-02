package federation

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/federation/api"
)

// DistributionPeers lists the edges distribution and key propagation send
// to (decision 0023, "Edge role"), from what each peer paired for
// distribution last reported, and this instance's own report from
// Deps.Distribution. Each call reads through the pairing service as it
// stands then, so a listing taken before OpenLiveness still derives
// statuses with the probe interval's stale window. nil when the store has
// no peer records or instance identity.
func (m *Module) DistributionPeers() api.DistributionPeers {
	if _, err := m.Pairing(nil); err != nil {
		return nil
	}
	return distributionPeers{m: m}
}

type distributionPeers struct{ m *Module }

func (d distributionPeers) Edges(ctx context.Context) ([]api.DistributionPeer, error) {
	svc, _ := d.m.Pairing(nil) // DistributionPeers checked the store
	return svc.Edges(ctx)      //nolint:wrapcheck // the service names what it read
}

func (d distributionPeers) Edge(ctx context.Context, instanceID string) (api.DistributionPeer, error) {
	svc, _ := d.m.Pairing(nil)
	return svc.Edge(ctx, instanceID) //nolint:wrapcheck // the service names what it read
}

func (d distributionPeers) Self(ctx context.Context) (api.DistributionPeer, error) {
	svc, _ := d.m.Pairing(nil)
	return svc.Self(ctx) //nolint:wrapcheck // the service names what it read
}
