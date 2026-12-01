package federated

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// topologyStore is a Store that also holds this instance's Grid
// topologies. It is asserted rather than required so the stores that only
// federate repositories keep working; with none, no topology exists and
// every link is refused as unknown.
type topologyStore interface {
	Platform() port.PlatformStore
}

// linked returns the Grid topology c's gridTopologyId names. An id that
// names no topology is the repositories API's 400, as a proxy that does
// not exist is; 7.x's message for it is not known [I].
func (m Membership) linked(ctx context.Context, c repo.Config) (model.Topology, error) {
	st, ok := m.Store.(topologyStore)
	if !ok {
		return model.Topology{}, refuse("Grid topology '%s' does not exist", c.GridTopologyID)
	}
	t, err := st.Platform().Topology(ctx, c.GridTopologyID)
	if errors.Is(err, kernel.ErrNotFound) {
		return model.Topology{}, refuse("Grid topology '%s' does not exist", c.GridTopologyID)
	}
	if err != nil {
		return model.Topology{}, fmt.Errorf("grid topology %s: %w", c.GridTopologyID, err)
	}
	return t, nil
}

// follow rewrites c's members to the sites of the topology it links.
func (m Membership) follow(ctx context.Context, c *repo.Config, self string) error {
	t, err := m.linked(ctx, *c)
	if err != nil {
		return err
	}
	peers, err := m.Store.Peers().List(ctx, port.PeerFilter{})
	if err != nil {
		return fmt.Errorf("grid topology %s sites: %w", c.GridTopologyID, err)
	}
	c.Members = fromTopology(*c, t, peers, self)
	return nil
}

// fromTopology is the member list of a repository linked to t: one member
// per site other than this instance, at the site's base URL with the
// repository's own key (decision 0025, "Topology-linked repositories";
// 7.161.26 GridTopologyService.getFederatedMembers, whose rules are closed
// [I]). The topology replaces the members the configuration lists, so
// a list that disagrees with the sites cannot keep a member the topology
// dropped. A listed member at a site's base keeps its mode and enabled
// flag, and this instance's own entry keeps its flags, so pausing a member
// or making this instance a receiver survives the derivation. A site in
// Pending Removal is no member: the administrator removed it, and keeping
// an unreachable member would only queue configSync that cannot land. A
// site without a peer record is this instance, or a JPD unpaired since,
// which can be no member either.
func fromTopology(c repo.Config, t model.Topology, peers []model.Peer, self string) []repo.Member {
	listed := map[string]repo.Member{}
	var own *repo.Member
	for _, mem := range c.Members {
		if model.IsSelfMember(mem.URL, c.Key, self) {
			if own == nil {
				own = &mem
			}
			continue
		}
		if base, _, err := model.ParseMemberURL(mem.URL); err == nil {
			listed[base] = mem
		}
	}
	out := make([]repo.Member, 0, len(t.Sites)+1)
	for _, site := range t.Sites {
		if site.PendingRemoval {
			continue
		}
		i := slices.IndexFunc(peers, func(p model.Peer) bool { return p.InstanceID == site.PeerInstanceID })
		if i < 0 {
			continue
		}
		base := repo.NormalizeMemberBase(peers[i].BaseURL)
		mem := repo.Member{URL: repo.MemberURL(base, c.Key), Enabled: repo.Flex(true)}
		if prev, ok := listed[base]; ok {
			mem.Mode, mem.Enabled = prev.Mode, prev.Enabled
		}
		out = append(out, mem)
	}
	if own != nil {
		out = append(out, *own)
	}
	return out
}
