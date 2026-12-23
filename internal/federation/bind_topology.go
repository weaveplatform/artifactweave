package federation

import (
	"context"
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/api"
	"github.com/weaveplatform/artifactweave/internal/federation/core/topology"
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
	linking := topology.Linking{Repositories: d.Repositories, Membership: d.membership}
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
		Linked:     linking.Linked,
		Follow:     linking.Follow,
	}
}

// staleAfter reads the probe interval when a status is derived, because
// OpenLiveness may set it after New.
func (m *Module) staleAfter() time.Duration {
	m.pushMu.Lock()
	defer m.pushMu.Unlock()
	return topology.StaleAfterInterval(m.probeInterval)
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
