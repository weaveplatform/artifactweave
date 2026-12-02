package federation

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/federated"
	"github.com/weaveplatform/artifactweave/internal/federation/core/pairing"
	"github.com/weaveplatform/artifactweave/internal/federation/core/topology"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
)

// newJPDs builds the JPD view over the module's store, or nil when the
// store has no peer records or instance identity.
func (m *Module) newJPDs() *topology.Service {
	store, ok := m.deps.Store.(topology.Store)
	if !ok {
		return nil
	}
	d := m.deps
	return &topology.Service{
		Store: store,
		// The base URL a pairing token carries when federatedRepoUrlBase is
		// set, so the local JPD's URL is the one its peers hold for it.
		Self: func(ctx context.Context) (string, error) {
			return configdoc.FederatedBase(ctx, d.Store.Configs(), d.BaseURL) //nolint:wrapcheck // names the setting
		},
		Site:       d.Distribution,
		StaleAfter: m.staleAfter,
		Authorize:  d.pairingAdministrator,
		Linked:     d.linkedRepositories,
		Follow:     d.followTopology,
	}
}

// followTopology gives every federated repository linking topology key the
// members its sites now make, in the topology update's transaction, and
// queues configSync to them, as a member list changed through the
// repositories API is sent (decision 0025, "Topology-linked
// repositories"). A member it drops is forgotten by the stream engine
// (Membership.Dropped). A site its repositories cannot take as a member,
// such as a JPD not paired for federated-repo, refuses the update with the
// repository's reason.
func (d Deps) followTopology(ctx context.Context, key string) error {
	if d.Repositories == nil {
		return nil
	}
	ms, err := d.membership()
	if err != nil {
		// A store without membership holds no federated members to keep.
		return nil //nolint:nilerr // see above
	}
	all, err := d.Repositories.List(ctx, artifactsapi.RepoFilter{})
	if err != nil {
		return fmt.Errorf("list repositories: %w", err)
	}
	for _, c := range all {
		if c.GridTopologyID != key || c.Class != repo.Federated {
			continue
		}
		before := slices.Clone(c.Members)
		if err := ms.Admit(ctx, &c); err != nil {
			return followRefusal(c.Key, err)
		}
		if sameMemberList(before, c.Members) {
			continue
		}
		if err := d.Repositories.Update(ctx, c); err != nil {
			return fmt.Errorf("update repository %s: %w", c.Key, err)
		}
		if err := ms.Reconcile(ctx, c, true); err != nil {
			return followRefusal(c.Key, err)
		}
	}
	return nil
}

// followRefusal turns a membership refusal into the topology update's 400.
func followRefusal(repoKey string, err error) error {
	var refusal *federated.RefusalError
	if errors.As(err, &refusal) {
		return &topology.Error{Kind: kernel.ErrInvalid, Message: fmt.Sprintf(
			"Repository '%s' cannot take the topology's sites as members: %s", repoKey, refusal.Message)}
	}
	return err
}

// sameMemberList reports whether two stored member lists are equal, an
// unset enabled flag reading as true as it is stored.
func sameMemberList(a, b []repo.Member) bool {
	return slices.EqualFunc(a, b, func(x, y repo.Member) bool {
		return x.URL == y.URL && x.Mode == y.Mode &&
			(x.Enabled == nil || x.Enabled.Bool()) == (y.Enabled == nil || y.Enabled.Bool())
	})
}

// linkedRepositories returns the keys of the repositories whose
// gridTopologyId is key, read through artifacts/api, the owner of
// repository configuration (decision 0044). Without that contract no
// repository can link a topology.
func (d Deps) linkedRepositories(ctx context.Context, key string) ([]string, error) {
	if d.Repositories == nil {
		return nil, nil
	}
	all, err := d.Repositories.List(ctx, artifactsapi.RepoFilter{})
	if err != nil {
		return nil, fmt.Errorf("list repositories: %w", err)
	}
	var out []string
	for _, c := range all {
		if c.GridTopologyID == key {
			out = append(out, c.Key)
		}
	}
	return out, nil
}

// staleAfter is the pairing service's stale window (Pairing), read when a
// status is derived because OpenLiveness may set the interval after New.
func (m *Module) staleAfter() time.Duration {
	m.pushMu.Lock()
	interval := m.probeInterval
	m.pushMu.Unlock()
	if interval <= 0 {
		interval = pairing.DefaultProbeInterval
	}
	return pairing.StaleAfterProbes(interval)
}

// Topology is the JPD read contract other modules use (P26 OneModel, P40
// estate); nil when the store has no peer records.
func (m *Module) Topology() api.Topology {
	if m.jpds == nil {
		return nil
	}
	return m.jpds
}

// JPDs is the administrator's JPD listing that GET /grid/api/v1/jpds
// serves; nil when the store has no peer records.
func (m *Module) JPDs() *topology.Service { return m.jpds }
